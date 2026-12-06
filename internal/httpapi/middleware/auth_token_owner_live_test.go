package middleware

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// 令牌认证与只读令牌认证在当前库上把「令牌所属的用户已不存在」与「读取用户被数据库拒绝」分开回应：前者按无效令牌
// 回应，后者回应数据库错误并留下带原因的系统错误日志。用户不存在的情形是用户被软删除之后留下的令牌。
func TestLiveTokenAuthSeparatesMissingUserFromDatabaseError(t *testing.T) {
	bootSessionAuthStore(t)
	ownedTokenKey, orphanTokenKey := "live-token-owner-present", "live-token-owner-deleted"
	seedEnabledToken(t, testsupport.SeedUser(t, "live-token-owner-present", nil), ownedTokenKey)
	deletedID := testsupport.SeedUser(t, "live-token-owner-deleted", nil)
	seedEnabledToken(t, deletedID, orphanTokenKey)
	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: deletedID}).Update("deleted_at", time.Now()).Error, "软删除用户")

	for _, tc := range tokenAuthCases {
		t.Run(tc.name, func(t *testing.T) {
			assertTokenAuthSeparatesMissingUserFromDatabaseError(t, tc, ownedTokenKey, orphanTokenKey)
		})
	}
}
