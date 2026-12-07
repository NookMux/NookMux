package twofacontroller_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// enableTwoFA 以已登录用户 userID 的身份提交 code 启用 2FA。
func enableTwoFA(userID int, code string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/self/2fa/enable",
		Body:   codeBody(code),
		Values: map[string]any{"id": userID},
	}
}

// twoFAWriteEntries 列出读取 2FA 设置之后按验证码写入这条设置的入口：twoFAEntries 的三个，加上启用 2FA
// （只接受 TOTP）。
func twoFAWriteEntries() []twoFAEntry {
	return append(twoFAEntries(), twoFAEntry{
		name: "启用 2FA",
		tag:  "enable",
		call: func(t *testing.T, userID int, code string) testsupport.APIResponse {
			return testsupport.Call(t, twofacontroller.Enable2FA, enableTwoFA(userID, code))
		},
		failureLog: "enable twofa failed",
	})
}

// runTwoFAWriteCases 对每个写入入口、入口接受的每种验证码各跑一遍 check。
func runTwoFAWriteCases(t *testing.T, check func(t *testing.T, entry twoFAEntry, code twoFACode)) {
	t.Helper()

	for _, entry := range twoFAWriteEntries() {
		accepted := rightTwoFACodes
		if !entry.backupCode {
			accepted = rightTwoFACodes[:1]
		}
		for _, code := range accepted {
			t.Run(entry.name+"/"+code.name, func(t *testing.T) { check(t, entry, code) })
		}
	}
}

// assertTwoFAEntryLeavesRemovedSettingsDeleted 入口 entry 读取 2FA 设置之后，这条设置被别的请求删除（用户
// 禁用 2FA、管理员强制禁用）：提交正确的验证码也不把已删除的设置重新建出来，而是回应数据库错误并留下
// 系统错误日志，操作不生效，已有的备用码没有被核销。
func assertTwoFAEntryLeavesRemovedSettingsDeleted(t *testing.T, entry twoFAEntry, code twoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-gone-"+entry.tag+"-"+code.tag, nil)
	if entry.backupCode {
		seedBackupCode(t, userID)
	} else {
		testsupport.SeedTwoFA(t, userID, time.Time{})
	}
	if entry.tag == "enable" {
		// 启用 2FA 的入口面对尚未启用的设置
		require.NoError(t, dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).
			Updates(map[string]any{"is_enabled": false}).Error, "把 2FA 设置写成未启用")
	}
	logs := testsupport.CaptureSysError(t)

	// 入口读到的瞬间设置还在，读完即被删除
	removed := make(chan error, 1)
	stop := testsupport.AfterRead(t, testsupport.NthReadOf(twoFATable, 1), func() {
		removed <- dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Delete(&twofastore.TwoFA{}).Error
	})
	response := entry.call(t, userID, code.make(t))
	stop()
	require.NoError(t, <-removed, "入口读取 2FA 设置之后删除这条设置")

	testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, entry.failureLog)
	assert.Zero(t, countTwoFARows(t, userID), "已删除的 2FA 设置不应被重新建出来")
	if entry.backupCode {
		assert.Equal(t, 1, countUnusedBackupCodes(t, userID), "2FA 设置已删除，备用码不应被核销")
	}
}

// 入口读取 2FA 设置之后设置被删除：正确的验证码也不把已删除的设置重新建出来，回应数据库错误；
// 四个入口与各入口接受的验证码各一遍。
func TestTwoFAEntriesLeaveRemovedSettingsDeleted(t *testing.T) {
	openTwoFATestDB(t)
	runTwoFAWriteCases(t, assertTwoFAEntryLeavesRemovedSettingsDeleted)
}
