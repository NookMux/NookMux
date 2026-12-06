package middleware

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// bootSessionAuthStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootSessionAuthStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveSessionAuthSeparatesMissingUserFromDatabaseError(t *testing.T) {
	bootSessionAuthStore(t)
	assertSessionAuthKeepsSessionWhenRevalidationReadFails(t, testsupport.SeedUser(t, "live-session-revalidate", nil))

	missingID := testsupport.SeedUser(t, "live-session-missing", nil)
	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: missingID}).Update("deleted_at", time.Now()).Error, "软删除用户")
	assertSessionAuthClearsSessionWhenUserIsMissing(t, missingID)
}

func TestLiveUserAuthSeparatesAccessTokenDatabaseErrorFromInvalidToken(t *testing.T) {
	bootSessionAuthStore(t)
	const accessToken = "live-access-token"
	userID := testsupport.SeedUser(t, "live-access-token-owner", map[string]any{
		"role": common.RoleRootUser, "access_token": accessToken,
	})
	assertUserAuthSeparatesAccessTokenDatabaseErrorFromInvalidToken(t, userID, accessToken)
}

func TestLiveTokenAuthSeparatesDatabaseErrorFromInvalidCredentials(t *testing.T) {
	bootSessionAuthStore(t)
	const tokenKey = "live-token-lookup"
	seedEnabledToken(t, testsupport.SeedUser(t, "live-token-owner", nil), tokenKey)
	assertTokenAuthReadOnlySeparatesDatabaseErrorFromInvalidToken(t, tokenKey)
	assertTokenAuthReportsDatabaseErrorWhenAdminCheckFails(t, tokenKey)
}
