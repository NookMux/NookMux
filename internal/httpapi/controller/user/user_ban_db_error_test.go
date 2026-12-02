package usercontroller

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
)

// TestGeneratePlaceholderUsernameStopsOnQueryFailure 生成占位用户名时的用户名占用查询出错，
// 返回查询的错误；查询正常时给出未被占用的用户名。
func TestGeneratePlaceholderUsernameStopsOnQueryFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{})

	req := &BanIdentifierRequest{Type: banTypeGitHubId, Value: "583231"}
	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	_, err := generatePlaceholderUsername(req, nil)
	stop()
	if !errors.Is(err, testsupport.FaultError) {
		t.Fatalf("占用查询出错时 generatePlaceholderUsername 的错误 = %v, want 注入的数据库错误", err)
	}

	username, err := generatePlaceholderUsername(req, nil)
	if err != nil {
		t.Fatalf("查询正常时 generatePlaceholderUsername 失败: %v", err)
	}
	if !strings.HasPrefix(username, "gh_583231") {
		t.Fatalf("查询正常时用户名 = %q, want 以 gh_583231 开头", username)
	}
}
