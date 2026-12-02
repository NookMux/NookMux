package oauthcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/gin-gonic/gin"
)

// bootOAuthStageFailureStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootOAuthStageFailureStore(t *testing.T) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails(t *testing.T) {
	bootOAuthStageFailureStore(t)
	assertOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails(t)
}

func TestLiveOAuthLoginKeepsRegistrationDisabledResponse(t *testing.T) {
	bootOAuthStageFailureStore(t)
	assertOAuthLoginKeepsRegistrationDisabledResponse(t)
}

func TestLiveOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails(t *testing.T) {
	bootOAuthStageFailureStore(t)
	assertOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails(t)
}

func TestLiveOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails(t *testing.T) {
	bootOAuthStageFailureStore(t)
	assertOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails(t)
}
