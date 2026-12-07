package usercontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	infralog "github.com/NookMux/NookMux/internal/infra/log"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 三项注册赠送的额度（额度单位）。新用户注册赠送随用户行写入，邀请码赠送发给新用户，
// 邀请奖励发给邀请人。registerInviterBalance 是邀请人在建号之前的余额：邀请奖励记入邀请
// 额度，不进余额。
const (
	registerRewardForNewUser = 5000
	registerRewardForInvitee = 3000
	registerRewardForInviter = 2000
	registerInviterBalance   = 111

	// registerInviteCode 是带邀请码注册用例使用的邀请码。
	registerInviteCode = "RRW1"
)

// useRegisterRewardQuotas 让三项注册赠送都非零，测试结束后复原。
func useRegisterRewardQuotas(t *testing.T) {
	t.Helper()

	previousNewUser, previousInvitee, previousInviter := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = registerRewardForNewUser, registerRewardForInvitee, registerRewardForInviter
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = previousNewUser, previousInvitee, previousInviter
	})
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

// registerWithInviteCode 返回以邀请码 affCode 注册 username 的请求。
func registerWithInviteCode(username, affCode string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/register",
		Body:   fmt.Sprintf("{\"username\":%q,\"password\":\"password-123\",\"aff_code\":%q}", username, affCode),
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

// assertInviterUntouched 断言邀请人 inviterID 没有拿到任何邀请奖励：余额、邀请计数、邀请剩余额度与
// 邀请历史额度都还是建号之前的值。
func assertInviterUntouched(t *testing.T, inviterID int) {
	t.Helper()

	inviter, found := testsupport.LoadUser(t, inviterID)
	if !found {
		t.Fatalf("邀请人（主键 %d）不在库里", inviterID)
	}
	assert.Equal(t, registerInviterBalance, inviter.Quota, "邀请人的余额不应变化")
	assert.Zero(t, inviter.AffCount, "邀请人的邀请计数不应增加")
	assert.Zero(t, inviter.AffQuota, "邀请人的邀请剩余额度不应增加")
	assert.Zero(t, inviter.AffHistoryQuota, "邀请人的邀请历史额度不应增加")
}

// registerRewardFailures 是带邀请码注册时事务里各个写入各自的失败情形：column 是这一笔写入落库时更新的
// 列，create 表示失败的是写入用户行的那条语句，context 是它失败时系统错误日志里带上说明的片段。
var registerRewardFailures = []struct {
	name    string
	column  string
	create  bool
	context string
}{
	{name: "用户行写不进库", create: true, context: "failed to insert user"},
	{name: "邀请码赠送写不进库", column: "quota", context: "发放邀请码赠送失败"},
	{name: "邀请奖励写不进库", column: "aff_count", context: "发放邀请奖励失败"},
}

// assertRegisterRollsBackWhenAnyWriteFails 带邀请码注册：用户行、邀请码赠送与邀请奖励在同一个事务里
// 写入，任一处写不进库时整体回滚。注册回应数据库错误并留下带原因的系统错误日志，不留下账号与赠送日志，
// 邀请人的邀请统计不变。故障排除后凭同一邀请码注册成功：三项赠送到账，账号归属到邀请人。
func assertRegisterRollsBackWhenAnyWriteFails(t *testing.T) {
	t.Helper()

	useRegisterRewardQuotas(t)
	testsupport.EnableRegistration(t)
	inviterID := testsupport.SeedUser(t, "reg-reward-inviter", map[string]any{
		"quota":    registerInviterBalance,
		"aff_code": registerInviteCode,
	})

	for i, tc := range registerRewardFailures {
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("reg-reward-fail-%d", i)
			logs := testsupport.CaptureSysError(t)
			logsBefore := countSystemLogs(t)

			var stop func()
			if tc.create {
				stop = testsupport.FailCreates(t, testsupport.TableOf("users"))
			} else {
				stop = testsupport.FailUpdates(t, updatingUserColumn(tc.column))
			}
			failed := testsupport.Call(t, usercontroller.Register, registerWithInviteCode(username, registerInviteCode))
			stop()
			testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
			logtest.AssertSysErrorContains(t, logs, tc.context)
			logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

			if count := testsupport.CountUsers(t, "username", username); count != 0 {
				t.Errorf("注册失败后仍留下了 %d 个名为 %s 的用户, want 0 个", count, username)
			}
			assertInviterUntouched(t, inviterID)
			if got := countSystemLogs(t); got != logsBefore {
				t.Errorf("注册失败后系统日志从 %d 条变为 %d 条, 赠送日志不应留下", logsBefore, got)
			}
		})
	}

	done := testsupport.Call(t, usercontroller.Register, registerWithInviteCode("reg-reward-ok", registerInviteCode))
	testsupport.AssertAPISuccess(t, done)
	inviteeID := testsupport.UserIDByUsername(t, "reg-reward-ok")
	invitee, _ := testsupport.LoadUser(t, inviteeID)
	assert.Equal(t, registerRewardForNewUser+registerRewardForInvitee, invitee.Quota, "新用户的余额是注册赠送与邀请码赠送之和")
	assert.Equal(t, inviterID, invitee.InviterId, "新用户归属到邀请人")
	inviter, _ := testsupport.LoadUser(t, inviterID)
	assert.Equal(t, registerInviterBalance, inviter.Quota, "邀请奖励不进邀请人的余额")
	assert.Equal(t, 1, inviter.AffCount, "邀请人记到一次邀请")
	assert.Equal(t, registerRewardForInviter, inviter.AffQuota, "邀请奖励记入邀请剩余额度")
	assert.Equal(t, registerRewardForInviter, inviter.AffHistoryQuota, "邀请奖励记入邀请历史额度")
	for _, logLine := range []struct {
		userID  int
		content string
	}{
		{inviteeID, fmt.Sprintf("新用户注册赠送 %s", infralog.LogQuota(registerRewardForNewUser))},
		{inviteeID, fmt.Sprintf("使用邀请码赠送 %s", infralog.LogQuota(registerRewardForInvitee))},
		{inviterID, fmt.Sprintf("邀请用户赠送 %s", infralog.LogQuota(registerRewardForInviter))},
	} {
		assert.Equal(t, int64(1), testsupport.CountUserLogs(t, logLine.userID, logLine.content), "注册成功后留下的赠送日志 %q", logLine.content)
	}
}

// 带邀请码注册时任一处写不进库即整体回滚，不留下账号；故障排除后注册成功，三项赠送到账。
func TestRegisterRollsBackWhenAnyWriteFails(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertRegisterRollsBackWhenAnyWriteFails(t)
}
