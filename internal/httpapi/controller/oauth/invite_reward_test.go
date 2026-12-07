package oauthcontroller_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	infraLog "github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/oauth"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 三项注册赠送的额度（额度单位）。新用户注册赠送随用户行写入，邀请码赠送发给新用户，
// 邀请奖励发给邀请人。oauthInviterBalance 是邀请人在建号之前的余额：邀请奖励记入邀请
// 额度，不进余额。
const (
	oauthRewardForNewUser = 5000
	oauthRewardForInvitee = 3000
	oauthRewardForInviter = 2000
	oauthInviterBalance   = 111
)

// useOAuthRewardQuotas 让三项注册赠送都非零，测试结束后复原。
func useOAuthRewardQuotas(t *testing.T) {
	t.Helper()

	previousNewUser, previousInvitee, previousInviter := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = oauthRewardForNewUser, oauthRewardForInvitee, oauthRewardForInviter
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = previousNewUser, previousInvitee, previousInviter
	})
}

// updatingColumn 返回对 table 更新且 SET 含 column 的语句的判定。落库的赠送各是一条定向
// 更新：邀请码赠送写新用户的 quota，邀请奖励写邀请人的 aff_count 等邀请统计列。
func updatingColumn(table, column string) testsupport.StatementMatcher {
	return func(tx *gorm.DB) bool {
		sets, isColumnValues := tx.Statement.Dest.(map[string]interface{})
		_, updatesColumn := sets[column]
		return isColumnValues && updatesColumn && tx.Statement.Table == table
	}
}

// seedRewardInviter 写入一个余额为 oauthInviterBalance、尚无邀请记录的邀请人，返回主键。
// tag 区分各用例的邀请码与用户名。
func seedRewardInviter(t *testing.T, tag string) (int, string) {
	t.Helper()

	affCode := "ORF-" + strings.ToUpper(tag)
	inviterID := testsupport.SeedUser(t, "rew-inv-"+tag, map[string]any{
		"quota":    oauthInviterBalance,
		"aff_code": affCode,
	})
	return inviterID, affCode
}

// assertRewardState 断言 role 所指用户的余额、邀请计数、邀请剩余额度与邀请历史额度。
func assertRewardState(t *testing.T, role string, id, quota, affCount, affQuota, affHistoryQuota int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, id)
	if !found {
		t.Fatalf("%s（主键 %d）不在库里", role, id)
	}
	if user.Quota != quota || user.AffCount != affCount || user.AffQuota != affQuota || user.AffHistoryQuota != affHistoryQuota {
		t.Errorf("%s的余额/邀请计数/邀请剩余额度/邀请历史额度 = %d/%d/%d/%d, want %d/%d/%d/%d",
			role, user.Quota, user.AffCount, user.AffQuota, user.AffHistoryQuota, quota, affCount, affQuota, affHistoryQuota)
	}
}

// grantedRewardLogs 返回三项注册赠送到账时留下的系统日志，按发放顺序是新用户注册赠送、邀请码
// 赠送与邀请奖励，每条写成「用户主键:内容」。
func grantedRewardLogs(inviteeID, inviterID int) []string {
	return []string{
		fmt.Sprintf("%d:新用户注册赠送 %s", inviteeID, infraLog.LogQuota(oauthRewardForNewUser)),
		fmt.Sprintf("%d:使用邀请码赠送 %s", inviteeID, infraLog.LogQuota(oauthRewardForInvitee)),
		fmt.Sprintf("%d:邀请用户赠送 %s", inviterID, infraLog.LogQuota(oauthRewardForInviter)),
	}
}

// rewardSystemLogs 返回给定用户的系统日志，每条写成「用户主键:内容」，按写入顺序。
func rewardSystemLogs(t *testing.T, userIDs ...int) []string {
	t.Helper()

	var logs []logstore.Log
	if err := dbstore.LOG_DB.Where("? IN ?", clause.Column{Name: "user_id"}, userIDs).
		Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: logstore.LogTypeSystem}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&logs).Error; err != nil {
		t.Fatalf("读取系统日志失败: %v", err)
	}
	lines := make([]string, 0, len(logs))
	for _, entry := range logs {
		lines = append(lines, fmt.Sprintf("%d:%s", entry.UserId, entry.Content))
	}
	return lines
}

// countUserRows 返回 users 表的总行数，已软删除的行计入。
func countUserRows(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Unscoped().Model(&userstore.User{}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户行数失败: %v", err)
	}
	return count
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

// oauthWriteFailures 是带邀请码的 OAuth 建号时事务里各个写入各自的失败情形：column 是这一笔写入落库时更新的列，
// create 表示失败的是写入用户行的那条语句，context 是赠送写不进库时系统错误日志里带上的说明。
var oauthWriteFailures = []struct {
	name    string
	tag     string
	column  string
	create  bool
	context string
}{
	{name: "用户行写不进库", tag: "row", create: true},
	{name: "第三方绑定写不进库", tag: "binding", column: "github_id"},
	{name: "邀请码赠送写不进库", tag: "invitee", column: "quota", context: "发放邀请码赠送失败"},
	{name: "邀请奖励写不进库", tag: "inviter", column: "aff_count", context: "发放邀请奖励失败"},
}

// assertOAuthLoginRollsBackWhenAnyWriteFails 带邀请码的 OAuth 登录建号：用户行、第三方绑定、邀请码赠送与邀请奖励在
// 同一个事务里写入，任一处写不进库即整体回滚。登录回应数据库错误并留下带原因的系统错误日志，不留下账号、
// 绑定与赠送日志，邀请人的邀请统计不变。故障排除后凭同一邀请码重试成功并登录到新账号：三项赠送到账，三条
// 赠送日志各归其主。
func assertOAuthLoginRollsBackWhenAnyWriteFails(t *testing.T) {
	t.Helper()

	useOAuthRewardQuotas(t)
	testsupport.EnableRegistration(t)

	for _, tc := range oauthWriteFailures {
		t.Run(tc.name, func(t *testing.T) {
			inviterID, affCode := seedRewardInviter(t, tc.tag)
			rowsBefore, logsBefore := countUserRows(t), countSystemLogs(t)
			uid := "rew-fail-" + tc.tag
			providerName := "reward-fail-" + tc.tag
			router := oauthLoginRouter(affCode)
			oauth.Register(providerName, &mergeProvider{providerUserID: uid})

			var stop func()
			if tc.create {
				stop = testsupport.FailCreates(t, testsupport.TableOf("users"))
			} else {
				stop = testsupport.FailUpdates(t, updatingColumn("users", tc.column))
			}
			logs := testsupport.CaptureSysError(t)
			response := performOAuthLogin(t, router, providerName)
			stop()
			testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)

			logText := logs.String()
			for _, want := range []string{"failed to create or merge oauth user: ", tc.context, testsupport.FaultError.Error()} {
				if !strings.Contains(logText, want) {
					t.Errorf("错误日志里没有 %q，实际为 %q", want, logText)
				}
			}
			if got := countUserRows(t); got != rowsBefore {
				t.Errorf("建号失败后用户行数从 %d 变为 %d, 不应留下账号与绑定", rowsBefore, got)
			}
			assertRewardState(t, "邀请人", inviterID, oauthInviterBalance, 0, 0, 0)
			if got := countSystemLogs(t); got != logsBefore {
				t.Errorf("建号失败后系统日志从 %d 条变为 %d 条, 赠送日志不应留下", logsBefore, got)
			}

			done := performOAuthLogin(t, router, providerName)
			testsupport.AssertAPISuccess(t, done)
			inviteeID := userIDByGitHubID(t, uid)
			var signedIn struct {
				ID int `json:"id"`
			}
			testsupport.DecodeData(t, done, &signedIn)
			if signedIn.ID != inviteeID {
				t.Errorf("重试成功后登录到的用户 = %d, want 新建的用户 %d", signedIn.ID, inviteeID)
			}
			assertRewardState(t, "新用户", inviteeID, oauthRewardForNewUser+oauthRewardForInvitee, 0, 0, 0)
			assertRewardState(t, "邀请人", inviterID, oauthInviterBalance, 1, oauthRewardForInviter, oauthRewardForInviter)
			if got, want := rewardSystemLogs(t, inviteeID, inviterID), grantedRewardLogs(inviteeID, inviterID); !slices.Equal(got, want) {
				t.Errorf("系统日志 = %q, want %q", got, want)
			}
		})
	}
}

// assertOAuthLoginGrantsRewards 赠送落库正常时，带邀请码的 OAuth 登录建号并发放全部三项
// 赠送：新用户的余额是注册赠送与邀请码赠送之和，邀请人的邀请计数加一、邀请奖励记入邀请
// 剩余额度与邀请历史额度；三条赠送日志各归其主，没有报错日志。
func assertOAuthLoginGrantsRewards(t *testing.T) {
	t.Helper()

	useOAuthRewardQuotas(t)
	testsupport.EnableRegistration(t)

	inviterID, affCode := seedRewardInviter(t, "granted")
	const providerUID = "rew-granted"
	router := oauthLoginRouter(affCode)
	oauth.Register("reward-granted", &mergeProvider{providerUserID: providerUID})

	sysError := testsupport.CaptureSysError(t)
	response := performOAuthLogin(t, router, "reward-granted")
	testsupport.AssertAPISuccess(t, response)
	inviteeID := userIDByGitHubID(t, providerUID)

	assertRewardState(t, "新用户", inviteeID, oauthRewardForNewUser+oauthRewardForInvitee, 0, 0, 0)
	assertRewardState(t, "邀请人", inviterID, oauthInviterBalance, 1, oauthRewardForInviter, oauthRewardForInviter)
	if got, want := rewardSystemLogs(t, inviteeID, inviterID), grantedRewardLogs(inviteeID, inviterID); !slices.Equal(got, want) {
		t.Errorf("系统日志 = %q, want %q", got, want)
	}
	if logText := sysError.String(); strings.Contains(logText, "failed to find or create oauth user") {
		t.Errorf("赠送全部到账时仍报了错：%q", logText)
	}
}

// TestOAuthLoginRollsBackWhenAnyWriteFails 覆盖带邀请码的 OAuth 建号：写入正常时三项赠送全部到账，
// 事务里任一处写不进库即整体回滚，故障排除后重试成功且赠送到账。
func TestOAuthLoginRollsBackWhenAnyWriteFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t)
	assertOAuthLoginGrantsRewards(t)
	assertOAuthLoginRollsBackWhenAnyWriteFails(t)
}
