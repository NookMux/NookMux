package oauthcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/gin-gonic/gin"
)

// TestLiveOAuthLoginRollsBackWhenAnyWriteFails 在真实数据库上覆盖 TestOAuthLoginRollsBackWhenAnyWriteFails。
func TestLiveOAuthLoginRollsBackWhenAnyWriteFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginGrantsRewards(t)
	assertOAuthLoginRollsBackWhenAnyWriteFails(t)
}
