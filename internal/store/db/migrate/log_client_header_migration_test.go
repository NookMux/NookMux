package dbmigrate

import (
	"strings"
	"testing"
)

// 本文件验证数据版本 log_client_headers 从 Other JSON 提取三个客户端请求头的纯函数 extractBackfillUpdates：有值的
// 请求头进入更新，三个键从 Other JSON 里移除，其余的键原样保留。数据版本函数本身的行为见 data_version_test.go。

func TestExtractBackfillUpdatesMigratesAndCleansOther(t *testing.T) {
	other := `{"ua":"MyClient/1.0","x_title":"","http_referer":"https://example.test/path","keep":"yes"}`
	updates := extractBackfillUpdates(other)

	if got := updates["ua"]; got != "MyClient/1.0" {
		t.Fatalf("updates[ua] = %v, want MyClient/1.0", got)
	}
	if got := updates["http_referer"]; got != "https://example.test/path" {
		t.Fatalf("updates[http_referer] = %v, want https://example.test/path", got)
	}
	// Empty x_title should not be copied to the dedicated column.
	if _, ok := updates["x_title"]; ok {
		t.Fatalf("updates should not include empty x_title, got %v", updates)
	}
	// The rewritten `other` JSON must drop all three header keys but keep others.
	rewritten, ok := updates["other"].(string)
	if !ok {
		t.Fatalf("updates should include rewritten other JSON, got %v", updates)
	}
	for _, key := range []string{"ua", "x_title", "http_referer"} {
		if strings.Contains(rewritten, key) {
			t.Fatalf("rewritten other still contains %q: %s", key, rewritten)
		}
	}
	if !strings.Contains(rewritten, `"keep":"yes"`) {
		t.Fatalf("rewritten other dropped unrelated key: %s", rewritten)
	}

	// Re-running on the rewritten other must be a no-op (idempotent).
	secondUpdates := extractBackfillUpdates(rewritten)
	if len(secondUpdates) != 0 {
		t.Fatalf("second pass should produce no updates, got %v", secondUpdates)
	}
}

func TestExtractBackfillUpdatesReturnsEmptyObjectAfterFullMigration(t *testing.T) {
	// When the only contents are header keys, the rewritten other must be "{}"
	// rather than the literal "null".
	updates := extractBackfillUpdates(`{"ua":"OnlyUA/1.0"}`)
	if got := updates["ua"]; got != "OnlyUA/1.0" {
		t.Fatalf("updates[ua] = %v, want OnlyUA/1.0", got)
	}
	rewritten, ok := updates["other"].(string)
	if !ok {
		t.Fatalf("updates should include rewritten other JSON, got %v", updates)
	}
	if rewritten != "{}" {
		t.Fatalf("rewritten other for emptied map = %q, want {}", rewritten)
	}
}
