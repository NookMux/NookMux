package dbcleanup

import (
	"strings"
	"testing"
)

// lowercaseRatioOptionKeys 是在用键 ModelPrice、ModelRatio 的小写旧键名（379dbc5da 之前
// 的写法）：在不区分 key 大小写的库上，它们就是那两行在用配置。
var lowercaseRatioOptionKeys = []string{"modelPrice", "modelRatio"}

// TestCleanupRemovedOptionsWritesNothingWithoutRemovedKeys options 表里没有废弃键时清理不
// 报错，重复执行两次都不发出任何写语句，表里的行一行不变，也不输出 SysError。
func TestCleanupRemovedOptionsWritesNothingWithoutRemovedKeys(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	live := append(liveOptionKeys(t), lowercaseRatioOptionKeys...)
	for _, key := range live {
		createOptionRow(t, handle, key)
	}
	logs := captureSysError(t)
	writes := countWrites(t, handle)

	for range 2 {
		if err := CleanupRemovedOptions(); err != nil {
			t.Fatalf("CleanupRemovedOptions 失败: %v", err)
		}
	}
	if got := writes(); got != 0 {
		t.Errorf("没有废弃键时清理发出了 %d 条写语句, want 0", got)
	}
	assertOptionRows(t, live)
	assertNoSysError(t, logs)
}

// TestRemovedOptionKeysHaveNoCaseVariantOfLiveKeys 清单里的键与前缀不能命中任何在用键的
// 大小写变体：MySQL 与达梦比较字符串不区分大小写，在这样的库里只差大小写的两个键是
// 同一个主键值，在用配置的行可能就以清单里的写法存着。
func TestRemovedOptionKeysHaveNoCaseVariantOfLiveKeys(t *testing.T) {
	for _, live := range append(liveOptionKeys(t), lowercaseRatioOptionKeys...) {
		for _, removed := range removedOptionKeys {
			if strings.EqualFold(live, removed) {
				t.Errorf("废弃键 %s 与在用键 %s 只差大小写", removed, live)
			}
		}
		for _, prefix := range removedOptionPrefixes {
			if len(live) >= len(prefix) && strings.EqualFold(live[:len(prefix)], prefix) {
				t.Errorf("废弃前缀 %s 命中在用键 %s（不区分大小写）", prefix, live)
			}
		}
	}
}
