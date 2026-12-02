package userstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertResetUserPasswordByEmailOnlyWritesDatabase 按邮箱重置口令只写库：缓存失效操作出错时照常完成，
// 返回该用户的主键，口令更新、凭证版本号加一。
func assertResetUserPasswordByEmailOnlyWritesDatabase(t *testing.T) {
	t.Helper()

	const (
		email       = "reset-store@example.com"
		newPassword = "new-password-123"
	)
	userID := testsupport.SeedUser(t, "reset-store", map[string]any{"email": email})

	stop := testsupport.FailUserCacheInvalidation(t)
	resetID, err := userstore.ResetUserPasswordByEmail(email, newPassword)
	stop()
	require.NoError(t, err, "缓存失效操作出错时重置口令")
	assert.Equal(t, userID, resetID, "返回重置口令的用户主键")
	assertStoredPassword(t, userID, newPassword)
	assert.Equal(t, 2, loadAuthVersionIncludingDeleted(t, userID), "重置口令后凭证版本号加一")
}

// 按邮箱重置口令只写库：缓存失效操作出错时照常完成，返回该用户的主键。
func TestResetUserPasswordByEmailOnlyWritesDatabase(t *testing.T) {
	openUserErrorStore(t)
	assertResetUserPasswordByEmailOnlyWritesDatabase(t)
}
