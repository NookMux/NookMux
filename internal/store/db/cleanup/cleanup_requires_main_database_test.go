package dbcleanup

import (
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// withoutMainDatabase 让 dbstore.DB 处于主库连接尚未建立的状态，测试结束后复原。
func withoutMainDatabase(t *testing.T) {
	t.Helper()

	previous := dbstore.DB
	dbstore.DB = nil
	t.Cleanup(func() { dbstore.DB = previous })
}

// TestCleanupRequiresMainDatabase 主库连接尚未建立时，各项启动期清理都返回写明主库未连接的
// 错误：清理没有执行，不能报告成清理完成。
func TestCleanupRequiresMainDatabase(t *testing.T) {
	withoutMainDatabase(t)

	cleanups := []struct {
		name string
		call func() error
	}{
		{"CleanupRemovedOptions", CleanupRemovedOptions},
		{"CleanupRemovedOAuth", CleanupRemovedOAuth},
		{"CleanupRemovedChatPlaygroundData", CleanupRemovedChatPlaygroundData},
		{"CleanupRemovedMultimodalTextMode", CleanupRemovedMultimodalTextMode},
		{"CleanupRemovedTokenSetting", CleanupRemovedTokenSetting},
		{"NormalizeLegacyOptionKeys", NormalizeLegacyOptionKeys},
		{"CleanupRemovedQuotaDataCacheStats", func() error {
			return CleanupRemovedQuotaDataCacheStats(nil)
		}},
	}
	for _, tc := range cleanups {
		err := tc.call()
		if err == nil {
			t.Errorf("没有主库连接时 %s 没有返回错误", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), "main database is not connected") {
			t.Errorf("没有主库连接时 %s 返回 %q, want 写明主库未连接的错误", tc.name, err)
		}
	}
}
