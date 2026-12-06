package userstore_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/log"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 三项注册赠送的额度（额度单位）。新用户注册赠送随用户行写入，邀请码赠送发给新用户，
// 邀请奖励发给邀请人。
const (
	rewardForNewUser = 5000
	rewardForInvitee = 3000
	rewardForInviter = 2000

	// inviterBalance 是邀请人在建号之前的余额。邀请奖励记入邀请额度，不进余额。
	inviterBalance = 111

	// missingInviterID 是没有被任何用户占用的主键。
	missingInviterID = 1000000
)

// registrationPath 是一条会发放注册赠送的建号路径。
type registrationPath struct {
	// name 是路径名，也是它建出的用户名的前缀，各条路径在同一库里的用户互不重名。
	name string
	// password 是新用户的口令，OAuth 建号的用户没有口令。
	password string
	// create 建号并发放注册赠送，返回建号或发放时的错误。
	create func(user *userstore.User, inviterId int) error
}

// registrationPaths 是全部建号路径：密码注册经 Insert 建号；OAuth 建号由调用方持有事务，在事务里写入
// 用户行并发放注册赠送，提交之后写赠送日志。两条路径上用户行与注册赠送都在同一个事务里写入。
var registrationPaths = []registrationPath{
	{
		name:     "insert",
		password: "password123",
		create:   func(user *userstore.User, inviterId int) error { return user.Insert(inviterId) },
	},
	{
		name: "oauth",
		create: func(user *userstore.User, inviterId int) error {
			var rewards userstore.RegistrationRewards
			if err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
				if err := user.InsertWithTx(tx, inviterId); err != nil {
					return err
				}
				granted, err := user.GrantRegistrationRewardsTx(tx, inviterId)
				if err != nil {
					return err
				}
				rewards = granted
				return nil
			}); err != nil {
				return err
			}
			rewards.RecordLogs(user.Id, inviterId)
			return nil
		},
	},
}

// openInviteRewardStore 用 SQLite 准备本文件断言用到的表，使用日志与用户同库。
func openInviteRewardStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t)
}

// useInviteRewardQuotas 把三项注册赠送设为给定额度，测试结束后复原。
func useInviteRewardQuotas(t *testing.T, newUser, invitee, inviter int) {
	t.Helper()

	previousNewUser, previousInvitee, previousInviter := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = newUser, invitee, inviter
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = previousNewUser, previousInvitee, previousInviter
	})
}

// newRewardUser 构造一个待建号的用户。
func newRewardUser(path registrationPath, tag string) *userstore.User {
	username := path.name + "-new-" + tag
	return &userstore.User{Username: username, DisplayName: username, Password: path.password}
}

// seedRewardInviter 写入一个余额为 inviterBalance、尚无邀请记录的邀请人，返回主键。
func seedRewardInviter(t *testing.T, path registrationPath, tag string) int {
	t.Helper()

	return testsupport.SeedUser(t, path.name+"-inv-"+tag, map[string]any{"quota": inviterBalance})
}

// assertUserRewards 断言 role 所指用户的余额、邀请计数、邀请剩余额度与邀请历史额度。
func assertUserRewards(t *testing.T, role string, id int, quota int, affCount int, affQuota int, affHistory int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, id)
	if !found {
		t.Fatalf("%s（主键 %d）不在库里", role, id)
	}
	if user.Quota != quota || user.AffCount != affCount || user.AffQuota != affQuota || user.AffHistoryQuota != affHistory {
		t.Errorf("%s的余额/邀请计数/邀请剩余额度/邀请历史额度 = %d/%d/%d/%d, want %d/%d/%d/%d",
			role, user.Quota, user.AffCount, user.AffQuota, user.AffHistoryQuota, quota, affCount, affQuota, affHistory)
	}
}

// rewardLogs 是一次带邀请人的建号在三项赠送都到账时留下的系统日志，依次是新用户注册
// 赠送、邀请码赠送与邀请奖励，每条写成「用户主键:内容」。
func rewardLogs(inviteeID, inviterID int) []string {
	return []string{
		fmt.Sprintf("%d:新用户注册赠送 %s", inviteeID, log.LogQuota(rewardForNewUser)),
		fmt.Sprintf("%d:使用邀请码赠送 %s", inviteeID, log.LogQuota(rewardForInvitee)),
		fmt.Sprintf("%d:邀请用户赠送 %s", inviterID, log.LogQuota(rewardForInviter)),
	}
}

// systemLogsOf 返回给定用户的系统日志，每条写成「用户主键:内容」，按写入顺序。
func systemLogsOf(t *testing.T, userIDs ...int) []string {
	t.Helper()

	var logs []logstore.Log
	if err := dbstore.LOG_DB.Where("? IN ? AND ? = ?", clause.Column{Name: "user_id"}, userIDs, clause.Column{Name: "type"}, logstore.LogTypeSystem).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&logs).Error; err != nil {
		t.Fatalf("读取系统日志失败: %v", err)
	}
	lines := make([]string, 0, len(logs))
	for _, entry := range logs {
		lines = append(lines, fmt.Sprintf("%d:%s", entry.UserId, entry.Content))
	}
	return lines
}

// updatingUserColumn 返回对 users 表更新且 SET 含 column 的语句的判定。落库的赠送各是一条定向
// 更新：邀请码赠送写新用户的 quota，邀请奖励写邀请人的 aff_count 等邀请统计列。
func updatingUserColumn(column string) testsupport.StatementMatcher {
	return func(tx *gorm.DB) bool {
		sets, isColumnValues := tx.Statement.Dest.(map[string]interface{})
		_, updatesColumn := sets[column]
		return isColumnValues && updatesColumn && tx.Statement.Table == "users"
	}
}

// countSystemLogs 返回系统日志的总条数。
func countSystemLogs(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.LOG_DB.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: logstore.LogTypeSystem}).Count(&count).Error; err != nil {
		t.Fatalf("统计系统日志失败: %v", err)
	}
	return count
}

// countUserRows 返回 column 等于 value 的用户行数，已软删除的行计入。
func countUserRows(t *testing.T, column string, value any) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Unscoped().Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: column}, Value: value}).Count(&count).Error; err != nil {
		t.Fatalf("统计 %s = %v 的用户行失败: %v", column, value, err)
	}
	return count
}

// assertRegistrationLeftNothing 断言一次已经回滚的建号什么都没有留下：没有这个用户名的用户行，系统日志的
// 条数与建号之前 logsBefore 相同。
func assertRegistrationLeftNothing(t *testing.T, path registrationPath, user *userstore.User, logsBefore int64) {
	t.Helper()

	if count := countUserRows(t, "username", user.Username); count != 0 {
		t.Errorf("%s 建号失败后仍留下了 %d 行用户 %s, want 0 行", path.name, count, user.Username)
	}
	if got := countSystemLogs(t); got != logsBefore {
		t.Errorf("%s 建号失败后系统日志从 %d 条变为 %d 条, 赠送日志不应留下", path.name, logsBefore, got)
	}
}

// assertInviteRewardGranted 邀请码赠送与邀请奖励都发放成功：新用户的余额是注册赠送与
// 邀请码赠送之和，并记下邀请人；邀请人邀请计数加一，邀请奖励记入邀请剩余额度与邀请历史额度、余额
// 不变；三条赠送日志各归其主。
func assertInviteRewardGranted(t *testing.T, path registrationPath) {
	t.Helper()

	useInviteRewardQuotas(t, rewardForNewUser, rewardForInvitee, rewardForInviter)
	inviterID := seedRewardInviter(t, path, "granted")
	user := newRewardUser(path, "granted")
	if err := path.create(user, inviterID); err != nil {
		t.Fatalf("%s 建号失败: %v", path.name, err)
	}
	inviteeID := testsupport.UserIDByUsername(t, user.Username)

	assertUserRewards(t, "新用户", inviteeID, rewardForNewUser+rewardForInvitee, 0, 0, 0)
	if invitee, found := testsupport.LoadUser(t, inviteeID); !found || invitee.InviterId != inviterID {
		t.Errorf("新用户的邀请人 = %d（用户存在 %v）, want %d", invitee.InviterId, found, inviterID)
	}
	assertUserRewards(t, "邀请人", inviterID, inviterBalance, 1, rewardForInviter, rewardForInviter)
	if got, want := systemLogsOf(t, inviteeID, inviterID), rewardLogs(inviteeID, inviterID); !slices.Equal(got, want) {
		t.Errorf("系统日志 = %q, want %q", got, want)
	}
}

// assertInviteRewardSkippedWhenDisabled 三项注册赠送都为零时不发放也不写赠送日志：新用户
// 没有余额，邀请人的邀请计数不变。
func assertInviteRewardSkippedWhenDisabled(t *testing.T, path registrationPath) {
	t.Helper()

	useInviteRewardQuotas(t, 0, 0, 0)
	inviterID := seedRewardInviter(t, path, "disabled")
	user := newRewardUser(path, "disabled")
	if err := path.create(user, inviterID); err != nil {
		t.Fatalf("%s 建号失败: %v", path.name, err)
	}
	inviteeID := testsupport.UserIDByUsername(t, user.Username)

	assertUserRewards(t, "新用户", inviteeID, 0, 0, 0, 0)
	assertUserRewards(t, "邀请人", inviterID, inviterBalance, 0, 0, 0)
	if logs := systemLogsOf(t, inviteeID, inviterID); len(logs) != 0 {
		t.Errorf("注册赠送为零时写下了系统日志 %q", logs)
	}
}

// assertInviteRewardReportsMissingInviter 邀请奖励发放时邀请人已不在库里：建号返回「邀请人不存在」，整体回滚，
// 不留下账号与赠送日志。
func assertInviteRewardReportsMissingInviter(t *testing.T, path registrationPath) {
	t.Helper()

	if count := testsupport.CountUsers(t, "id", missingInviterID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingInviterID)
	}
	useInviteRewardQuotas(t, rewardForNewUser, rewardForInvitee, rewardForInviter)
	user := newRewardUser(path, "orphan")
	logsBefore := countSystemLogs(t)
	err := path.create(user, missingInviterID)
	var notFound *i18n.Error
	if !errors.As(err, &notFound) || notFound.Key != i18n.MsgUserInviterNotFound {
		t.Fatalf("%s 邀请人不存在时的错误 = %v, want %s", path.name, err, i18n.MsgUserInviterNotFound)
	}

	assertRegistrationLeftNothing(t, path, user, logsBefore)
}

// assertOnlyNewUserRewardWithoutInviter 不带邀请码注册时只发放新用户注册赠送：新用户的余额等于注册赠送，
// 不归属邀请人，只留下新用户注册赠送的日志。
func assertOnlyNewUserRewardWithoutInviter(t *testing.T, path registrationPath) {
	t.Helper()

	useInviteRewardQuotas(t, rewardForNewUser, rewardForInvitee, rewardForInviter)
	user := newRewardUser(path, "no-inviter")
	if err := path.create(user, 0); err != nil {
		t.Fatalf("%s 建号失败: %v", path.name, err)
	}
	inviteeID := testsupport.UserIDByUsername(t, user.Username)

	assertUserRewards(t, "新用户", inviteeID, rewardForNewUser, 0, 0, 0)
	if invitee, found := testsupport.LoadUser(t, inviteeID); !found || invitee.InviterId != 0 {
		t.Errorf("不带邀请码注册的新用户的邀请人 = %d（用户存在 %v）, want 0", invitee.InviterId, found)
	}
	if got, want := systemLogsOf(t, inviteeID), rewardLogs(inviteeID, 0)[:1]; !slices.Equal(got, want) {
		t.Errorf("系统日志 = %q, want %q", got, want)
	}
}

// rewardWriteFailures 是带邀请码建号时两笔落库赠送各自的失败情形：column 是该笔赠送落库时更新的列，
// context 是它失败时错误里带上的上下文。
var rewardWriteFailures = []struct {
	name    string
	tag     string
	column  string
	context string
}{
	{"邀请码赠送失败", "fail-invitee", "quota", "发放邀请码赠送失败"},
	{"邀请奖励失败", "fail-inviter", "aff_count", "发放邀请奖励失败"},
}

// assertInviteRewardStopsOnFailure 一笔赠送落库失败时建号返回带上下文的数据库错误，整体回滚：不留下账号、
// 赠送与赠送日志，邀请人的邀请统计不变。
func assertInviteRewardStopsOnFailure(t *testing.T, path registrationPath) {
	t.Helper()

	for _, tc := range rewardWriteFailures {
		t.Run(tc.name, func(t *testing.T) {
			useInviteRewardQuotas(t, rewardForNewUser, rewardForInvitee, rewardForInviter)
			inviterID := seedRewardInviter(t, path, tc.tag)
			user := newRewardUser(path, tc.tag)
			logsBefore := countSystemLogs(t)

			stop := testsupport.FailUpdates(t, updatingUserColumn(tc.column))
			err := path.create(user, inviterID)
			stop()
			if !errors.Is(err, testsupport.FaultError) {
				t.Fatalf("%s 的错误 = %v, want 注入的数据库错误", path.name, err)
			}
			if !strings.Contains(err.Error(), tc.context) {
				t.Errorf("%s 的错误 %q 没有带上下文 %q", path.name, err, tc.context)
			}

			assertRegistrationLeftNothing(t, path, user, logsBefore)
			assertUserRewards(t, "邀请人", inviterID, inviterBalance, 0, 0, 0)
		})
	}
}

// assertRegistrationStopsWhenUserRowCannotBeWritten 用户行写不进库时建号返回数据库错误：没有账号、
// 赠送与赠送日志留下，邀请人的邀请统计不变。
func assertRegistrationStopsWhenUserRowCannotBeWritten(t *testing.T, path registrationPath) {
	t.Helper()

	useInviteRewardQuotas(t, rewardForNewUser, rewardForInvitee, rewardForInviter)
	inviterID := seedRewardInviter(t, path, "fail-row")
	user := newRewardUser(path, "fail-row")
	logsBefore := countSystemLogs(t)

	stop := testsupport.FailCreates(t, testsupport.TableOf("users"))
	err := path.create(user, inviterID)
	stop()
	if !errors.Is(err, testsupport.FaultError) {
		t.Fatalf("%s 用户行写不进库时的错误 = %v, want 注入的数据库错误", path.name, err)
	}
	assertRegistrationLeftNothing(t, path, user, logsBefore)
	assertUserRewards(t, "邀请人", inviterID, inviterBalance, 0, 0, 0)
}

// registrationCases 是建号路径上的注册赠送用例。
var registrationCases = []struct {
	name   string
	assert func(t *testing.T, path registrationPath)
}{
	{name: "Granted", assert: assertInviteRewardGranted},
	{name: "OnlyNewUserRewardWithoutInviter", assert: assertOnlyNewUserRewardWithoutInviter},
	{name: "SkippedWhenDisabled", assert: assertInviteRewardSkippedWhenDisabled},
	{name: "ReportsMissingInviter", assert: assertInviteRewardReportsMissingInviter},
	{name: "StopsOnFailure", assert: assertInviteRewardStopsOnFailure},
	{name: "StopsWhenUserRowCannotBeWritten", assert: assertRegistrationStopsWhenUserRowCannotBeWritten},
}

// forEachRegistrationCase 对每条建号路径上的每个用例各运行一次子测试。
func forEachRegistrationCase(t *testing.T) {
	t.Helper()

	for _, path := range registrationPaths {
		for _, tc := range registrationCases {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				tc.assert(t, path)
			})
		}
	}
}

// TestUserRegistrationRewards 每条建号路径上的注册赠送：发放结果与日志一致；建号的任一处写不进库即整体回滚并返回错误。
func TestUserRegistrationRewards(t *testing.T) {
	openInviteRewardStore(t)
	forEachRegistrationCase(t)
}
