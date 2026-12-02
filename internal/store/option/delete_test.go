package optionstore

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// setupDeleteOptionsTestDB 用内存 SQLite 建出 options 表并写入 given 列出的配置项，
// 测试结束后复原 dbstore.DB。
func setupDeleteOptionsTestDB(t *testing.T, given ...string) *dbstore.Handle {
	t.Helper()
	oldDB := dbstore.DB
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(&Option{}); err != nil {
		t.Fatalf("migrate option table: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB = handle
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
	})
	for _, key := range given {
		if err := handle.Create(&Option{Key: key, Value: "value of " + key}).Error; err != nil {
			t.Fatalf("写入配置项 %s 失败: %v", key, err)
		}
	}
	return handle
}

// remainingOptionKeys 返回 options 表里现存的配置项，按 key 升序。
func remainingOptionKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	// key 是保留字列，排序与取列都经 GORM 引用。
	if err := dbstore.DB.Model(&Option{}).Order(clause.Column{Name: "key"}).Pluck("key", &keys).Error; err != nil {
		t.Fatalf("读取配置项清单失败: %v", err)
	}
	return keys
}

// TestDeleteOptionsRemovesOnlyListedKeys 只删除列出的配置项，不存在的键不影响结果。
func TestDeleteOptionsRemovesOnlyListedKeys(t *testing.T) {
	setupDeleteOptionsTestDB(t, "keep", "legacy-b", "legacy-a")

	deleted, err := DeleteOptions([]string{"legacy-a", "missing", "legacy-b"})
	if err != nil {
		t.Fatalf("DeleteOptions: %v", err)
	}
	if deleted != 2 {
		t.Errorf("删除的行数 = %d, want 2", deleted)
	}
	if got, want := fmt.Sprint(remainingOptionKeys(t)), "[keep]"; got != want {
		t.Errorf("删除后现存的配置项 = %s, want %s", got, want)
	}
}

// TestDeleteOptionsReportsDeleteFailure 删除语句出错时原样返回错误与零行。
func TestDeleteOptionsReportsDeleteFailure(t *testing.T) {
	handle := setupDeleteOptionsTestDB(t, "legacy")
	injected := errors.New("注入的删除失败")
	const callback = "test:fail_delete"
	if err := handle.Callback().Delete().Before("gorm:delete").Register(callback, func(tx *gorm.DB) {
		_ = tx.AddError(injected)
	}); err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}

	deleted, err := DeleteOptions([]string{"legacy"})
	if !errors.Is(err, injected) {
		t.Fatalf("删除失败时的错误 = %v, want %v", err, injected)
	}
	if deleted != 0 {
		t.Errorf("删除失败时返回的行数 = %d, want 0", deleted)
	}
	if got, want := fmt.Sprint(remainingOptionKeys(t)), "[legacy]"; got != want {
		t.Errorf("删除失败后现存的配置项 = %s, want %s", got, want)
	}
}

// TestDeleteOptionsWithoutKeysSkipsDatabase 没有要删除的键时不触库：连接池关闭后照样返回。
func TestDeleteOptionsWithoutKeysSkipsDatabase(t *testing.T) {
	handle := setupDeleteOptionsTestDB(t, "keep")

	sqlDB, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取内存库连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭内存库连接池失败: %v", err)
	}

	deleted, err := DeleteOptions(nil)
	if err != nil || deleted != 0 {
		t.Fatalf("没有要删除的键时 DeleteOptions = (%d, %v), want (0, nil)", deleted, err)
	}
}

// TestDeleteOptionsChunksKeys 要删的键超过 dbstore.MaxInListItems 时分成多条语句删除，
// 各块删除的行数累加为返回值。
func TestDeleteOptionsChunksKeys(t *testing.T) {
	handle := setupDeleteOptionsTestDB(t)
	const count = 2*dbstore.MaxInListItems + 1
	keys := make([]string, 0, count+1)
	rows := make([]Option, 0, count+1)
	for i := 0; i < count; i++ {
		key := "legacy-" + strconv.Itoa(i)
		keys = append(keys, key)
		rows = append(rows, Option{Key: key, Value: "old"})
	}
	rows = append(rows, Option{Key: "keep", Value: "kept"})
	require.NoError(t, handle.InsertBatches(&rows))

	var deletes atomic.Int64
	const callback = "test:count_option_deletes"
	if err := handle.Callback().Delete().Before("gorm:delete").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			deletes.Add(1)
		}
	}); err != nil {
		t.Fatalf("注册删除语句计数回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Delete().Remove(callback); err != nil {
			t.Errorf("移除删除语句计数回调失败: %v", err)
		}
	})

	deleted, err := DeleteOptions(keys)

	require.NoError(t, err)
	assert.Equal(t, int64(count), deleted)
	assert.Equal(t, int64(3), deletes.Load(), "超过一块的键应分成三条语句删除")
	if got, want := fmt.Sprint(remainingOptionKeys(t)), "[keep]"; got != want {
		t.Errorf("删除后现存的配置项 = %s, want %s", got, want)
	}
}
