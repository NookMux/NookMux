package misccontroller_test

import (
	"net/http"
	"testing"

	misccontroller "github.com/NookMux/NookMux/internal/httpapi/controller/misc"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// assertEmailOccupationCheckFailureReturnsDatabaseError 发送邮箱验证码与发送密码重置邮件前的
// 邮箱占用查询出错时，接口返回数据库错误：不登记验证码、不发信；查询正常时已注册的邮箱
// 被拒绝接收验证码，密码重置邮件的请求照常受理。
func assertEmailOccupationCheckFailureReturnsDatabaseError(t *testing.T) {
	t.Helper()

	const email = "misc-occupation@example.com"
	testsupport.SeedUser(t, "misc-occupation", map[string]any{"email": email})
	verification := testsupport.Request{Method: http.MethodGet, Target: "/api/verification?email=" + email}
	reset := testsupport.Request{Method: http.MethodGet, Target: "/api/reset_password?email=" + email}

	// 占用查询是各接口对 users 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	verificationFailed := testsupport.Call(t, misccontroller.SendEmailVerification, verification)
	stop()
	testsupport.AssertAPIFailure(t, verificationFailed, i18n.MsgDatabaseError)

	stop = testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	resetFailed := testsupport.Call(t, misccontroller.SendPasswordResetEmail, reset)
	stop()
	testsupport.AssertAPIFailure(t, resetFailed, i18n.MsgDatabaseError)

	testsupport.AssertAPIFailure(t, testsupport.Call(t, misccontroller.SendEmailVerification, verification), i18n.MsgMiscEmailTaken)
	testsupport.AssertAPISuccess(t, testsupport.Call(t, misccontroller.SendPasswordResetEmail, reset))
}

func TestEmailOccupationCheckFailureReturnsDatabaseError(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &logstore.Log{})
	assertEmailOccupationCheckFailureReturnsDatabaseError(t)
}
