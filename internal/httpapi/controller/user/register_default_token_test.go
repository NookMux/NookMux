package usercontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"gorm.io/gorm/clause"
)

// registerWithoutInviteCode 返回以 username 注册、不带邀请码的请求。
func registerWithoutInviteCode(username string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/register",
		Body:   fmt.Sprintf("{\"username\":%q,\"password\":\"password-123\"}", username),
	}
}

// assertRegisterCreatesDefaultTokenForNewUser 打开默认令牌时注册：建号事务提交之后不回读用户行，默认令牌经建号
// 返回的用户归属到新账号。注册对 users 表只有查重那一次读取，此后的读取出错不影响注册。
func assertRegisterCreatesDefaultTokenForNewUser(t *testing.T) {
	t.Helper()

	previousDefaultToken := shared.GenerateDefaultToken
	shared.GenerateDefaultToken = true
	t.Cleanup(func() { shared.GenerateDefaultToken = previousDefaultToken })
	testsupport.EnableRegistration(t)
	const username = "reg-default-token"

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	done := testsupport.Call(t, usercontroller.Register, registerWithoutInviteCode(username))
	stop()

	testsupport.AssertAPISuccess(t, done)
	if logText := logs.String(); logText != "" {
		t.Errorf("注册成功却留下了系统日志：%q", logText)
	}
	userID := testsupport.UserIDByUsername(t, username)
	var tokens []tokenstore.Token
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Find(&tokens).Error; err != nil {
		t.Fatalf("读取用户 %d 的令牌失败: %v", userID, err)
	}
	if len(tokens) != 1 {
		t.Fatalf("新账号名下的令牌 = %d 把, want 仅默认令牌一把", len(tokens))
	}
	if token := tokens[0]; token.Name != username+"的初始令牌" || !token.UnlimitedQuota {
		t.Errorf("默认令牌 = {%q, 无限额度 %t}, want {%q, 无限额度 true}", token.Name, token.UnlimitedQuota, username+"的初始令牌")
	}
}

// 打开默认令牌时注册：建号事务提交之后不回读用户行，默认令牌归属到新账号。
func TestRegisterCreatesDefaultTokenForNewUser(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertRegisterCreatesDefaultTokenForNewUser(t)
}
