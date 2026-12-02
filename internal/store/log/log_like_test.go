package logstore_test

import (
	"testing"
)

// TestLogLikeFiltersMatchLiterally 日志列表与统计的 LIKE 筛选在 SQLite 上按字面匹配。
func TestLogLikeFiltersMatchLiterally(t *testing.T) {
	setupLogQueryTestDB(t)

	assertLogLikeFiltersMatchLiterally(t)
}
