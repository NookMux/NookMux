package dbstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// legacyUniqueProbeRow 是清理旧版唯一约束与索引用例的模型：name 列带 UNIQUE 约束。
type legacyUniqueProbeRow struct {
	Id   int64  `gorm:"primaryKey"`
	Name string `gorm:"unique"`
}

func (legacyUniqueProbeRow) TableName() string { return "legacy_unique_probe_rows" }

// 清理用例涉及的四个索引都手工建出：legacyUniqueProbeUniqueIndex 与
// legacyUniqueProbePlainIndex 在清理清单里，其余两个不在。
const (
	legacyUniqueProbeUniqueIndex = "uni_legacy_unique_probe_rows_name"
	legacyUniqueProbePlainIndex  = "idx_legacy_unique_probe_name"
	legacyUniqueProbeKeepIndex   = "idx_legacy_unique_probe_keep"
	legacyUniqueProbeOtherIndex  = "idx_legacy_unique_probe_id"
)

var legacyUniqueProbeDBSeq atomic.Uint32

// openLegacyUniqueProbeTestDB 打开一个内存 SQLite 库，建出 name 列带唯一约束的表，
// 再建出清单内外的四个索引。
func openLegacyUniqueProbeTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:legacy_unique_probe_%d?mode=memory&cache=shared", legacyUniqueProbeDBSeq.Add(1))
	handle, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := handle.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := handle.AutoMigrate(&legacyUniqueProbeRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	table := clause.Table{Name: legacyUniqueProbeRow{}.TableName()}
	name, id := clause.Column{Name: "name"}, clause.Column{Name: "id"}
	for _, stmt := range []struct {
		sql  string
		vars []any
	}{
		{"CREATE UNIQUE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueProbeUniqueIndex}, table, name}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueProbePlainIndex}, table, name}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueProbeKeepIndex}, table, name}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueProbeOtherIndex}, table, id}},
	} {
		if err := handle.Exec(stmt.sql, stmt.vars...).Error; err != nil {
			t.Fatalf("建索引失败: %v", err)
		}
	}
	return handle
}

// legacyUniqueIndexes 把索引名按名字升序拼成一行，便于与实际清单比较。
func legacyUniqueIndexes(names ...string) string {
	slices.Sort(names)
	return strings.Join(names, ",")
}

// legacyUniqueProbeIndexes 返回表上现有的索引名，按名字升序。
func legacyUniqueProbeIndexes(t *testing.T, handle *gorm.DB) []string {
	t.Helper()
	var names []string
	if err := handle.Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name NOT LIKE 'sqlite_%' ORDER BY name", legacyUniqueProbeRow{}.TableName()).Scan(&names).Error; err != nil {
		t.Fatalf("读取索引清单失败: %v", err)
	}
	return names
}

// rejectLegacyUniqueStatements 让 SQL 文本同时含有所给出全部片段的语句在执行前以 injected
// 失败，返回撤销注入的函数。
func rejectLegacyUniqueStatements(t *testing.T, handle *gorm.DB, injected error, fragments ...string) func() {
	t.Helper()
	const callback = "legacy_unique_test:reject"
	if err := handle.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		sqlText := tx.Statement.SQL.String()
		matched := true
		for _, fragment := range fragments {
			if !strings.Contains(sqlText, fragment) {
				matched = false
			}
		}
		if matched {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("撤销故障注入回调失败: %v", err)
		}
	}
}

// TestCleanupLegacyUniqueConstraintsDropsListedIndexesOnSQLite SQLite 只删除清单里的索引：
// 没列出的索引与 name 列的唯一约束保持不变，重复执行不报错。
func TestCleanupLegacyUniqueConstraintsDropsListedIndexesOnSQLite(t *testing.T) {
	handle := openLegacyUniqueProbeTestDB(t)
	legacy := []string{legacyUniqueProbeUniqueIndex, legacyUniqueProbePlainIndex}

	if err := CleanupLegacyUniqueConstraints(handle, legacyUniqueProbeRow{}.TableName(), "name", legacy); err != nil {
		t.Fatalf("CleanupLegacyUniqueConstraints: %v", err)
	}
	if got, want := strings.Join(legacyUniqueProbeIndexes(t, handle), ","), legacyUniqueIndexes(legacyUniqueProbeKeepIndex, legacyUniqueProbeOtherIndex); got != want {
		t.Errorf("清理后的索引 = %s, want %s", got, want)
	}
	// name 列的唯一约束还在：重复的 name 仍被拒绝。
	if err := handle.Create(&legacyUniqueProbeRow{Name: "same"}).Error; err != nil {
		t.Fatalf("写入第一行失败: %v", err)
	}
	if err := handle.Create(&legacyUniqueProbeRow{Name: "same"}).Error; err == nil {
		t.Error("SQLite 不删除约束，name 列的唯一约束应继续生效")
	}

	if err := CleanupLegacyUniqueConstraints(handle, legacyUniqueProbeRow{}.TableName(), "name", legacy); err != nil {
		t.Fatalf("重复执行 CleanupLegacyUniqueConstraints: %v", err)
	}
}

// TestCleanupLegacyUniqueConstraintsReportsIndexDropFailure 删除某个索引失败时带着表名与
// 索引名返回该错误，清单里排在它后面的索引不再删除。
func TestCleanupLegacyUniqueConstraintsReportsIndexDropFailure(t *testing.T) {
	handle := openLegacyUniqueProbeTestDB(t)
	injected := errors.New("注入的删除索引失败")
	stop := rejectLegacyUniqueStatements(t, handle, injected, "DROP INDEX", legacyUniqueProbePlainIndex)
	defer stop()

	legacy := []string{legacyUniqueProbeUniqueIndex, legacyUniqueProbePlainIndex, legacyUniqueProbeKeepIndex}
	err := CleanupLegacyUniqueConstraints(handle, legacyUniqueProbeRow{}.TableName(), "name", legacy)
	if !errors.Is(err, injected) {
		t.Fatalf("删除索引失败时的错误 = %v, want %v", err, injected)
	}
	for _, want := range []string{legacyUniqueProbeRow{}.TableName(), legacyUniqueProbePlainIndex} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误 %q 里应带有 %q", err, want)
		}
	}
	// 清单里排在前面的索引已经删除；出错的索引与排在它后面的索引都还在。
	if got, want := strings.Join(legacyUniqueProbeIndexes(t, handle), ","), legacyUniqueIndexes(legacyUniqueProbeKeepIndex, legacyUniqueProbeOtherIndex, legacyUniqueProbePlainIndex); got != want {
		t.Errorf("出错后的索引 = %s, want %s", got, want)
	}
}

// TestCleanupLegacyUniqueConstraintsRejectsDialectWithoutStatements 没有对应语句的方言
// （MySQL、达梦）上直接返回错误，不执行任何语句。
func TestCleanupLegacyUniqueConstraintsRejectsDialectWithoutStatements(t *testing.T) {
	handle := openLegacyUniqueProbeTestDB(t)
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取 SQLite 连接池失败: %v", err)
	}
	// 只借用方言名，不连 MySQL 服务：语句不会被执行。
	named, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("以 mysql 方言打开失败: %v", err)
	}
	err = CleanupLegacyUniqueConstraints(named, legacyUniqueProbeRow{}.TableName(), "name", []string{legacyUniqueProbePlainIndex})
	if err == nil || !strings.Contains(err.Error(), "方言 mysql 没有对应的语句") {
		t.Errorf("mysql 方言上的错误 = %v, want 含「方言 mysql 没有对应的语句」", err)
	}
	if got, want := strings.Join(legacyUniqueProbeIndexes(t, handle), ","), legacyUniqueIndexes(legacyUniqueProbeKeepIndex, legacyUniqueProbeOtherIndex, legacyUniqueProbePlainIndex, legacyUniqueProbeUniqueIndex); got != want {
		t.Errorf("被拒绝后的索引 = %s, want %s", got, want)
	}
}
