package testsupport

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// FailAuthVersionBump 让失效既有会话的那一步（更新 users 表里用户的凭证版本号）写不进库，其余语句不受影响。
// 返回的函数撤销故障。
func FailAuthVersionBump(t testing.TB) (stop func()) {
	t.Helper()

	return FailUpdates(t, TableOf("users"))
}

// LoadAuthVersion 返回用户 userID 的凭证版本号。
func LoadAuthVersion(t testing.TB, userID int) int {
	t.Helper()

	var versions []int
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Pluck("auth_version", &versions).Error; err != nil {
		t.Fatalf("读回用户 %d 的凭证版本号失败: %v", userID, err)
	}
	if len(versions) != 1 {
		t.Fatalf("用户 %d 的凭证版本号 = %v, want 恰好一个", userID, versions)
	}
	return versions[0]
}
