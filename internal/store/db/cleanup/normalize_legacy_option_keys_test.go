package dbcleanup

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件验证在用配置键的小写旧写法归到规范键（NormalizeLegacyOptionKeys）。SQLite 默认区分
// key 的大小写，代表 SQLite 与 PG 系；把 key 列建成 COLLATE NOCASE 的表代表不区分 key
// 大小写的库（MySQL 的默认排序规则、达梦 CASE_SENSITIVE=N），两种写法在那里是同一个
// 主键值。

// openCaseInsensitiveOptionsTestDB 打开一个内存 SQLite 库并建出 options 表，key 列按
// NOCASE 比较：仅大小写不同的两个键是同一个主键值。
func openCaseInsensitiveOptionsTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, false)
	if err := handle.Exec("CREATE TABLE ? (? text COLLATE NOCASE PRIMARY KEY, ? text)", clause.Table{Name: "options"}, clause.Column{Name: "key"}, clause.Column{Name: "value"}).Error; err != nil {
		t.Fatalf("建出不区分 key 大小写的 options 表失败: %v", err)
	}
	return handle
}

// otherCaseRatioOptionKeys 是在用键 ModelPrice、ModelRatio 的其它大小写写法：代码从未以
// 这些写法写过配置，不属于要归一的旧写法。
var otherCaseRatioOptionKeys = []string{"MODELPRICE", "Modelprice", "modelprice", "MODELRATIO"}

// assertOptionRowsExact 断言 options 表里恰好是 want 列出的配置行（键 → 取值），没有别的行。
func assertOptionRowsExact(t *testing.T, want map[string]string) {
	t.Helper()

	got := loadOptionRows(t)
	if !maps.Equal(got, want) {
		t.Errorf("options 表的行 = %v, want %v", got, want)
	}
}

// createOptionRows 以 map 行写入 give 列出的配置项，取值写成 value:<键>。
func createOptionRows(t *testing.T, handle *gorm.DB, keys ...string) {
	t.Helper()

	for _, key := range keys {
		createOptionRow(t, handle, key)
	}
}

// whereEqualsOptionKey 判定一条语句的条件是 options 表里 key 等于 key 的那一行：写成 key 列的
// 等值比较，或者写成只含这一个键的 IN 列表（optionstore.DeleteOptions 按键删除的写法）。
func whereEqualsOptionKey(tx *gorm.DB, key string) bool {
	if tx.Statement.Table != "options" {
		return false
	}
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(where.Exprs) != 1 {
		return false
	}
	switch condition := where.Exprs[0].(type) {
	case clause.Eq:
		return condition.Value == key
	case clause.IN:
		return len(condition.Values) == 1 && condition.Values[0] == key
	}
	return false
}

// failUpdates 让 match 命中的更新语句在执行前失败，其余语句不受影响。
func failUpdates(t *testing.T, handle *gorm.DB, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	updates := handle.Callback().Update()
	return injectFault(t, callbackSlot{add: updates.Before("gorm:update").Register, remove: updates.Remove}, match)
}

// normalizedRatioOptionRows 是小写旧写法的两行归到规范键之后的配置行，取值是写入时的
// value:<原键名>。
var normalizedRatioOptionRows = map[string]string{
	"ModelPrice": "value:modelPrice", "ModelRatio": "value:modelRatio", "Notice": "value:Notice",
}

// TestNormalizeLegacyOptionKeysRenamesLowercaseRow 区分大小写的库上只有小写旧写法的行时，
// 这一行改成规范键，取值不变；再次执行不发出任何写语句。
func TestNormalizeLegacyOptionKeysRenamesLowercaseRow(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	createOptionRows(t, handle, "modelPrice", "modelRatio", "Notice")
	logs := captureSysError(t)

	if err := NormalizeLegacyOptionKeys(); err != nil {
		t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
	}
	assertOptionRowsExact(t, normalizedRatioOptionRows)

	writes := countWrites(t, handle)
	if err := NormalizeLegacyOptionKeys(); err != nil {
		t.Fatalf("再次 NormalizeLegacyOptionKeys 失败: %v", err)
	}
	if got := writes(); got != 0 {
		t.Errorf("没有旧写法的行时发出了 %d 条写语句, want 0", got)
	}
	assertOptionRowsExact(t, normalizedRatioOptionRows)
	assertNoSysError(t, logs)
}

// TestNormalizeLegacyOptionKeysRemovesLowercaseRowBesideCanonical 区分大小写的库上规范键的行
// 与小写旧写法的行并存时，小写的那一行删除，规范键的行连同取值不动。
func TestNormalizeLegacyOptionKeysRemovesLowercaseRowBesideCanonical(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	createOptionRows(t, handle, "modelPrice", "ModelPrice", "modelRatio", "ModelRatio", "Notice")
	logs := captureSysError(t)

	if err := NormalizeLegacyOptionKeys(); err != nil {
		t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
	}
	assertOptionRowsExact(t, map[string]string{
		"ModelPrice": "value:ModelPrice", "ModelRatio": "value:ModelRatio", "Notice": "value:Notice",
	})
	assertNoSysError(t, logs)
}

// TestNormalizeLegacyOptionKeysKeepsRowsWithoutLowercaseSpelling 没有 key 的库、只有规范键的
// 库、只带着其它大小写写法的库都不改动：不报错、不发出任何写语句。
func TestNormalizeLegacyOptionKeysKeepsRowsWithoutLowercaseSpelling(t *testing.T) {
	for _, tt := range []struct {
		name string
		rows []string
	}{
		{name: "没有 key 的库"},
		{name: "只有规范键", rows: []string{"ModelPrice", "ModelRatio", "Notice"}},
		{name: "只有其它大小写写法", rows: append(slices.Clone(otherCaseRatioOptionKeys), "Notice")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handle := openOptionsTestDB(t, true)
			createOptionRows(t, handle, tt.rows...)
			want := loadOptionRows(t)
			logs := captureSysError(t)
			writes := countWrites(t, handle)

			if err := NormalizeLegacyOptionKeys(); err != nil {
				t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
			}
			if got := writes(); got != 0 {
				t.Errorf("发出了 %d 条写语句, want 0", got)
			}
			assertOptionRowsExact(t, want)
			assertNoSysError(t, logs)
		})
	}
}

// TestNormalizeLegacyOptionKeysOnCaseInsensitiveKeys 不区分 key 大小写的库上两种写法是同一个
// 主键值：以小写旧写法存着的那一行改成规范键，取值不变，表里仍然只有一行；本来就以规范键
// 存着的那一行不动。
func TestNormalizeLegacyOptionKeysOnCaseInsensitiveKeys(t *testing.T) {
	t.Run("小写旧写法的行", func(t *testing.T) {
		handle := openCaseInsensitiveOptionsTestDB(t)
		createOptionRows(t, handle, "modelPrice", "modelRatio", "Notice")

		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
		}
		assertOptionRowsExact(t, normalizedRatioOptionRows)
	})

	t.Run("规范键的行", func(t *testing.T) {
		handle := openCaseInsensitiveOptionsTestDB(t)
		createOptionRows(t, handle, "ModelPrice", "ModelRatio", "Notice")
		writes := countWrites(t, handle)

		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
		}
		if got := writes(); got != 0 {
			t.Errorf("发出了 %d 条写语句, want 0", got)
		}
		assertOptionRowsExact(t, map[string]string{
			"ModelPrice": "value:ModelPrice", "ModelRatio": "value:ModelRatio", "Notice": "value:Notice",
		})
	})
}

// TestNormalizeLegacyOptionKeysReturnsErrors 读行、改名、删除失败时都返回错误并带着数据库
// 错误本身与出错的配置键，出错的那一行保持原样；出错之后排在后面的键不再处理。成功路径
// 与失败路径都不输出 SysError。
func TestNormalizeLegacyOptionKeysReturnsErrors(t *testing.T) {
	t.Run("读行失败", func(t *testing.T) {
		// 库里没有 options 表。
		openOptionsTestDB(t, false)
		logs := captureSysError(t)

		err := NormalizeLegacyOptionKeys()
		if err == nil || !strings.Contains(err.Error(), "ModelPrice") {
			t.Fatalf("读行失败时应返回提到 ModelPrice 的错误，得到 %v", err)
		}
		assertNoSysError(t, logs)
	})

	t.Run("改名失败", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRows(t, handle, "modelPrice", "modelRatio")
		logs := captureSysError(t)
		stop := failUpdates(t, handle, func(tx *gorm.DB) bool { return whereEqualsOptionKey(tx, "modelPrice") })

		requireFaultError(t, NormalizeLegacyOptionKeys(), "modelPrice")
		// 出错即停：改名失败的那一行与排在它后面的键都保持原样。
		assertOptionRowsExact(t, map[string]string{"modelPrice": "value:modelPrice", "modelRatio": "value:modelRatio"})
		assertNoSysError(t, logs)

		stop()
		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("故障解除后 NormalizeLegacyOptionKeys 失败: %v", err)
		}
		assertOptionRowsExact(t, map[string]string{"ModelPrice": "value:modelPrice", "ModelRatio": "value:modelRatio"})
	})

	t.Run("删除失败", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRows(t, handle, "modelPrice", "ModelPrice")
		logs := captureSysError(t)
		stop := failDeletes(t, handle, func(tx *gorm.DB) bool { return whereEqualsOptionKey(tx, "modelPrice") })

		requireFaultError(t, NormalizeLegacyOptionKeys(), "modelPrice")
		assertOptionRowsExact(t, map[string]string{"modelPrice": "value:modelPrice", "ModelPrice": "value:ModelPrice"})
		assertNoSysError(t, logs)

		stop()
		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("故障解除后 NormalizeLegacyOptionKeys 失败: %v", err)
		}
		assertOptionRowsExact(t, map[string]string{"ModelPrice": "value:ModelPrice"})
	})
}
