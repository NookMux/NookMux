package dbstore_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// legacyUniqueLiveTable 是清理旧版唯一约束与索引用例专用的表：name、code 两列。
const legacyUniqueLiveTable = "legacy_unique_probe"

// 用例表上的约束与索引。uni_legacy_unique_probe_name 既是唯一约束的名字（它的底层索引
// 同名），也在清理清单里；idx_legacy_unique_probe_name 是清单里的普通索引；
// idx_legacy_unique_probe_keep 不在清单里。
const (
	legacyUniqueLiveConstraint      = "uni_legacy_unique_probe_name"
	legacyUniqueLiveComposite       = "uq_legacy_unique_probe_name_code"
	legacyUniqueLiveOtherConstraint = "uq_legacy_unique_probe_code"
	legacyUniqueLivePlainIndex      = "idx_legacy_unique_probe_name"
	legacyUniqueLiveKeptIndex       = "idx_legacy_unique_probe_keep"
)

// legacyUniqueLiveIndexes 是清理清单：旧版唯一索引与同名普通索引。
var legacyUniqueLiveIndexes = []string{legacyUniqueLiveConstraint, legacyUniqueLivePlainIndex}

// openLegacyUniqueLiveHandle 清空当前库，按生产方式打开它，建出带旧版唯一约束与索引的用例
// 表。清理旧版唯一约束与索引只在 PostgreSQL 系执行，其余库上跳过。测试结束时删除用例表
// 并关闭连接。
func openLegacyUniqueLiveHandle(t *testing.T) *gorm.DB {
	t.Helper()
	target := storetest.Current(t)
	switch target.Kind {
	case storetest.KindPostgres, storetest.KindOpenGauss, storetest.KindKingbase:
	default:
		t.Skipf("清理旧版唯一约束与索引只在 PostgreSQL 系执行，当前库是 %s", target.Kind)
	}
	storetest.Boot(t)
	handle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开 %s 主库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Exec("DROP TABLE IF EXISTS ?", clause.Table{Name: legacyUniqueLiveTable}).Error; err != nil {
			t.Errorf("删除用例表失败: %v", err)
		}
		if sqlDB, err := handle.SQLDB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭 %s 主库连接失败: %v", target.Kind, err)
			}
		}
	})
	table := clause.Table{Name: legacyUniqueLiveTable}
	id, name, code := clause.Column{Name: "id"}, clause.Column{Name: "name"}, clause.Column{Name: "code"}
	for _, stmt := range []struct {
		sql  string
		vars []any
	}{
		{"CREATE TABLE ? (? int PRIMARY KEY, ? varchar(64), ? varchar(64))", []any{table, id, name, code}},
		{"ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?)", []any{table, clause.Column{Name: legacyUniqueLiveConstraint}, name}},
		{"ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?, ?)", []any{table, clause.Column{Name: legacyUniqueLiveComposite}, name, code}},
		{"ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?)", []any{table, clause.Column{Name: legacyUniqueLiveOtherConstraint}, code}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueLivePlainIndex}, table, name}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: legacyUniqueLiveKeptIndex}, table, name}},
	} {
		if err := handle.Exec(stmt.sql, stmt.vars...).Error; err != nil {
			t.Fatalf("建用例表失败（%s）: %v", stmt.sql, err)
		}
	}
	return handle.DB
}

// legacyUniqueLiveConstraintExists 报告用例表上是否存在名为 name 的约束。
func legacyUniqueLiveConstraintExists(t *testing.T, handle *gorm.DB, name string) bool {
	t.Helper()
	var count int64
	err := handle.Raw(
		"SELECT count(*) FROM information_schema.table_constraints WHERE lower(table_name) = lower(?) AND lower(constraint_name) = lower(?)",
		legacyUniqueLiveTable, name,
	).Row().Scan(&count)
	require.NoError(t, err)
	return count > 0
}

// legacyUniqueLiveIndexExists 报告用例表上是否存在名为 name 的索引。
func legacyUniqueLiveIndexExists(t *testing.T, handle *gorm.DB, name string) bool {
	t.Helper()
	var count int64
	err := handle.Raw(
		"SELECT count(*) FROM pg_indexes WHERE lower(tablename) = lower(?) AND lower(indexname) = lower(?)",
		legacyUniqueLiveTable, name,
	).Row().Scan(&count)
	require.NoError(t, err)
	return count > 0
}

// rejectLegacyUniqueLiveExec 让 SQL 文本同时含有所给出全部片段的语句（Exec）在执行前以
// injected 失败，返回撤销注入的函数。
func rejectLegacyUniqueLiveExec(t *testing.T, handle *gorm.DB, injected error, fragments ...string) func() {
	t.Helper()
	raw := handle.Callback().Raw()
	return rejectLegacyUniqueLiveStatements(t,
		func(name string, fn func(*gorm.DB)) error { return raw.Before("gorm:raw").Register(name, fn) },
		raw.Remove,
		injected, fragments...,
	)
}

// rejectLegacyUniqueLiveQuery 让 SQL 文本同时含有所给出全部片段的查询（Raw().Rows()）在
// 执行前以 injected 失败，返回撤销注入的函数。
func rejectLegacyUniqueLiveQuery(t *testing.T, handle *gorm.DB, injected error, fragments ...string) func() {
	t.Helper()
	row := handle.Callback().Row()
	return rejectLegacyUniqueLiveStatements(t,
		func(name string, fn func(*gorm.DB)) error { return row.Before("gorm:row").Register(name, fn) },
		row.Remove,
		injected, fragments...,
	)
}

// rejectLegacyUniqueLiveStatements 经 register 挂一个回调：语句的 SQL 文本同时含有所给出
// 全部片段时，执行前即以 injected 失败。返回的函数经 remove 撤销该回调。
func rejectLegacyUniqueLiveStatements(t *testing.T, register func(string, func(*gorm.DB)) error, remove func(string) error, injected error, fragments ...string) func() {
	t.Helper()
	const callback = "live_test:reject_legacy_unique_statement"
	if err := register(callback, func(tx *gorm.DB) {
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
	var once sync.Once
	return func() {
		once.Do(func() {
			if err := remove(callback); err != nil {
				t.Errorf("撤销故障注入回调失败: %v", err)
			}
		})
	}
}

// assertLegacyUniqueLiveIntact 断言用例表上的约束与索引都还在。
func assertLegacyUniqueLiveIntact(t *testing.T, handle *gorm.DB) {
	t.Helper()
	for _, name := range []string{legacyUniqueLiveConstraint, legacyUniqueLiveComposite, legacyUniqueLiveOtherConstraint} {
		assert.True(t, legacyUniqueLiveConstraintExists(t, handle, name), "约束 %s 应保持原样", name)
	}
	for _, name := range []string{legacyUniqueLiveConstraint, legacyUniqueLivePlainIndex, legacyUniqueLiveKeptIndex} {
		assert.True(t, legacyUniqueLiveIndexExists(t, handle, name), "索引 %s 应保持原样", name)
	}
}

// assertLegacyUniqueLiveCleaned 断言清理的最终状态：name 列上的唯一约束与清单里的索引都
// 已删除，别的列上的唯一约束与没列出的索引保持不变。
func assertLegacyUniqueLiveCleaned(t *testing.T, handle *gorm.DB) {
	t.Helper()
	for _, name := range []string{legacyUniqueLiveConstraint, legacyUniqueLiveComposite} {
		assert.False(t, legacyUniqueLiveConstraintExists(t, handle, name), "约束 %s 应已删除", name)
	}
	assert.True(t, legacyUniqueLiveConstraintExists(t, handle, legacyUniqueLiveOtherConstraint), "不在 name 列上的约束 %s 不应被删除", legacyUniqueLiveOtherConstraint)
	for _, name := range []string{legacyUniqueLiveConstraint, legacyUniqueLivePlainIndex} {
		assert.False(t, legacyUniqueLiveIndexExists(t, handle, name), "索引 %s 应已删除", name)
	}
	assert.True(t, legacyUniqueLiveIndexExists(t, handle, legacyUniqueLiveKeptIndex), "没列出的索引 %s 不应被删除", legacyUniqueLiveKeptIndex)
}

// TestLiveCleanupLegacyUniqueConstraints PostgreSQL 系上删除 name 列上的全部 UNIQUE 约束
// （含与别的列组成的复合约束）以及清单里的索引，别的列上的约束与没列出的索引不动；
// 重复执行不报错。
func TestLiveCleanupLegacyUniqueConstraints(t *testing.T) {
	handle := openLegacyUniqueLiveHandle(t)
	assertLegacyUniqueLiveIntact(t, handle)

	require.NoError(t, dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes))
	assertLegacyUniqueLiveCleaned(t, handle)

	require.NoError(t, dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes))
	assertLegacyUniqueLiveCleaned(t, handle)
}

// TestLiveCleanupLegacyUniqueConstraintsStopsAtFailure 任一语句出错都带着表名返回该错误，
// 后面的语句不再执行；排除故障后重试，清理完成。
func TestLiveCleanupLegacyUniqueConstraintsStopsAtFailure(t *testing.T) {
	t.Run("查询约束出错", func(t *testing.T) {
		handle := openLegacyUniqueLiveHandle(t)
		injected := errors.New("live test: 查询约束被拒绝")
		// 只拦下清理函数自己的那条查询（它联了 constraint_column_usage 视图）。
		stop := rejectLegacyUniqueLiveQuery(t, handle, injected, "constraint_column_usage")
		defer stop()

		err := dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes)
		require.ErrorIs(t, err, injected)
		assertLegacyUniqueLiveIntact(t, handle)

		stop()
		require.NoError(t, dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes))
		assertLegacyUniqueLiveCleaned(t, handle)
	})

	t.Run("删除约束出错", func(t *testing.T) {
		handle := openLegacyUniqueLiveHandle(t)
		injected := errors.New("live test: 删除约束被拒绝")
		stop := rejectLegacyUniqueLiveExec(t, handle, injected, "ALTER TABLE", legacyUniqueLiveComposite)
		defer stop()

		err := dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes)
		require.ErrorIs(t, err, injected)
		assert.Contains(t, err.Error(), legacyUniqueLiveTable, "错误里应带有表名")
		assert.Contains(t, err.Error(), legacyUniqueLiveComposite, "错误里应带有约束名")
		// 出错的约束保持原样。清单里的索引排在全部约束之后，此时都还在。
		assert.True(t, legacyUniqueLiveConstraintExists(t, handle, legacyUniqueLiveComposite), "出错的约束应保持原样")
		for _, name := range []string{legacyUniqueLivePlainIndex, legacyUniqueLiveKeptIndex} {
			assert.True(t, legacyUniqueLiveIndexExists(t, handle, name), "索引 %s 不应被删除", name)
		}

		stop()
		require.NoError(t, dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes))
		assertLegacyUniqueLiveCleaned(t, handle)
	})

	t.Run("删除索引出错", func(t *testing.T) {
		handle := openLegacyUniqueLiveHandle(t)
		injected := errors.New("live test: 删除索引被拒绝")
		stop := rejectLegacyUniqueLiveExec(t, handle, injected, "DROP INDEX", legacyUniqueLivePlainIndex)
		defer stop()

		err := dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes)
		require.ErrorIs(t, err, injected)
		assert.Contains(t, err.Error(), legacyUniqueLiveTable, "错误里应带有表名")
		assert.Contains(t, err.Error(), legacyUniqueLivePlainIndex, "错误里应带上索引名")
		// 约束都已删除，清单里排在前面的索引已删除；出错的索引与没列出的索引保持原样。
		assert.False(t, legacyUniqueLiveConstraintExists(t, handle, legacyUniqueLiveComposite), "约束应已删除")
		assert.False(t, legacyUniqueLiveIndexExists(t, handle, legacyUniqueLiveConstraint), "排在出错的索引之前的索引应已删除")
		assert.True(t, legacyUniqueLiveIndexExists(t, handle, legacyUniqueLivePlainIndex), "出错的索引应保持原样")
		assert.True(t, legacyUniqueLiveIndexExists(t, handle, legacyUniqueLiveKeptIndex), "没列出的索引不应被删除")

		stop()
		require.NoError(t, dbstore.CleanupLegacyUniqueConstraints(handle, legacyUniqueLiveTable, "name", legacyUniqueLiveIndexes))
		assertLegacyUniqueLiveCleaned(t, handle)
	})
}
