package tokencontroller_test

import (
	crand "crypto/rand"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	tokencontroller "github.com/NookMux/NookMux/internal/httpapi/controller/token"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// errRandomSourceUnavailable 是不可用的随机数来源读取时返回的错误。
var errRandomSourceUnavailable = errors.New("随机数来源不可用")

// randomSourceUnavailable 是读取即出错的随机数来源。
type randomSourceUnavailable struct{}

func (randomSourceUnavailable) Read([]byte) (int, error) {
	return 0, errRandomSourceUnavailable
}

// useUnavailableRandomSource 让令牌密钥生成时取不到随机数，测试结束后复原。
// 切换与复原前都先排空后台任务，后台协程不会读到换进换出的随机数来源。
func useUnavailableRandomSource(t *testing.T) {
	t.Helper()

	runtime.WaitRelayTasks()
	previous := crand.Reader
	crand.Reader = randomSourceUnavailable{}
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		crand.Reader = previous
	})
}

// 新增令牌时生成令牌密钥失败：回应生成令牌失败，系统错误日志带原因，不写入令牌。
func TestAddTokenLogsKeyGenerationFailureAsError(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &tokenstore.Token{})
	userID := testsupport.SeedUser(t, "token-key-owner", nil)
	add := testsupport.Request{
		Method:  http.MethodPost,
		Pattern: "/api/token/",
		Target:  "/api/token/",
		Body:    `{"name":"key-generation-failure","remain_quota":1000}`,
		Values:  map[string]any{"id": userID},
	}
	useUnavailableRandomSource(t)
	logs := testsupport.CaptureSysError(t)

	got := testsupport.Call(t, tokencontroller.AddToken, add)

	testsupport.AssertAPIFailure(t, got, i18n.MsgTokenGenerateFailed)
	if want := "failed to generate token key: " + errRandomSourceUnavailable.Error(); !strings.Contains(logs.String(), want) {
		t.Errorf("系统错误日志 = %q, want 含 %q", logs.String(), want)
	}
	var count int64
	if err := dbstore.DB.Model(&tokenstore.Token{}).Count(&count).Error; err != nil {
		t.Fatalf("统计令牌失败: %v", err)
	}
	if count != 0 {
		t.Errorf("生成令牌密钥失败后仍写入 %d 个令牌, want 0 个", count)
	}
}
