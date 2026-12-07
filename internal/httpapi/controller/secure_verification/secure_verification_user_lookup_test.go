package secureverificationcontroller_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// usersTable 是用户表名，故障注入按它识别语句。
const usersTable = "users"

// assertUniversalVerifySeparatesUserLookupFailureFromMissingUser 通用安全验证读取当前用户：读取被数据库拒绝时回应
// 数据库错误并留下带原因的系统错误日志，不按用户信息获取失败回应；用户已不存在时回应用户信息获取失败，不回应
// 数据库错误。
func assertUniversalVerifySeparatesUserLookupFailureFromMissingUser(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-user-lookup", nil)
	logs := testsupport.CaptureSysError(t)
	const body = `{"method":"password","password":"any-password"}`

	stop := testsupport.FailReads(t, testsupport.TableOf(usersTable))
	failed := callWithSession(t, userID, http.MethodPost, "/verify", body, secureverificationcontroller.UniversalVerify)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "fill user by id failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

	missingID := testsupport.SeedUser(t, "verify-user-missing", nil)
	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: missingID}).Update("deleted_at", time.Now()).Error, "软删除用户")
	logs.Reset()
	missing := callWithSession(t, missingID, http.MethodPost, "/verify", body, secureverificationcontroller.UniversalVerify)
	testsupport.AssertAPIFailure(t, missing, i18n.MsgPasskeyUserInfoFailed)
	assert.NotContains(t, logs.String(), testsupport.FaultError.Error(), "用户不存在不是数据库错误")
}

// 通用安全验证读取当前用户被数据库拒绝时回应数据库错误；用户已不存在时回应用户信息获取失败。
func TestUniversalVerifySeparatesUserLookupFailureFromMissingUser(t *testing.T) {
	openSecureVerifyFlowTestDB(t)
	assertUniversalVerifySeparatesUserLookupFailureFromMissingUser(t)
}
