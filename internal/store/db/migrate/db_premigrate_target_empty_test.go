package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// openTargetEmptyTestDB 打开一个内存 SQLite 库，按生产路径的建表步骤建好主库或日志库的表。
func openTargetEmptyTestDB(t *testing.T, role string, migrate func(*dbstore.Handle) error) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s-%s?mode=memory&cache=shared", t.Name(), role)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := migrate(copyTestHandle(db)); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return db
}

// insertTargetRows 用 map行给表写入数据。
func insertTargetRows(t *testing.T, db *gorm.DB, table string, rows ...map[string]any) {
	t.Helper()
	for _, row := range rows {
		if err := db.Table(table).Create(&row).Error; err != nil {
			t.Fatalf("写入表 %s 失败: %v", table, err)
		}
	}
}

// requireNotEmptyError 断言 err 是 key 指定的「目标库非空」错误，列出的非空表名正好是
// tables，中英文信息里都带着这些表名。
func requireNotEmptyError(t *testing.T, err error, key string, tables ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("应报 %s 对应的目标库非空错误", key)
	}
	var notEmpty *i18n.Error
	if !errors.As(err, &notEmpty) || notEmpty.Key != key {
		t.Fatalf("应报 %s，得到 %v", key, err)
	}
	listed, _ := notEmpty.Params["Tables"].(string)
	got := strings.Split(listed, ", ")
	slices.Sort(got)
	slices.Sort(tables)
	if !slices.Equal(got, tables) {
		t.Errorf("错误列出的非空表 = %q, want %q", listed, strings.Join(tables, ", "))
	}
	if err := i18n.Init(); err != nil {
		t.Fatalf("i18n.Init 失败: %v", err)
	}
	for lang, label := range map[string]string{i18n.LangZh: "中文", i18n.LangEn: "英文"} {
		message := notEmpty.TranslateLocalized(lang)
		if !containsAll(message, tables...) {
			t.Errorf("%s错误信息应列出全部非空表: %q", label, message)
		}
	}
}

// TestEnsureTargetMainDBEmptyCoversEveryTable 非 Force 时目标主库建表清单里的任何一张表
// 有数据都判为非空：不在少数几张常用表里的表、只有软删行的表、与主库同库的日志表
// 都算，错误里列出全部非空表。Force 时不检查。
func TestEnsureTargetMainDBEmptyCoversEveryTable(t *testing.T) {
	target := openTargetEmptyTestDB(t, "main", autoMigrateTargetMainSchema)
	ctx := context.Background()
	if err := ensureTargetMainDBEmptyOrForce(ctx, target, false); err != nil {
		t.Fatalf("刚建好的目标库应为空库: %v", err)
	}

	deleted := time.Date(2023, 1, 2, 3, 4, 5, 0, time.UTC)
	insertTargetRows(t, target, "login_encryption_keys", map[string]any{"id": 1, "slot": "active", "private_key_pem": "pem"})
	insertTargetRows(t, target, "two_fas", map[string]any{"id": 1, "user_id": 1, "secret": "s", "deleted_at": deleted})
	insertTargetRows(t, target, "logs", map[string]any{"id": 1})

	err := ensureTargetMainDBEmptyOrForce(ctx, target, false)
	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "two_fas", "login_encryption_keys", "logs")
	if err := ensureTargetMainDBEmptyOrForce(ctx, target, true); err != nil {
		t.Errorf("Force 时不检查目标库是否为空，得到 %v", err)
	}
}

// TestEnsureTargetLogDBEmptyCountsEveryRow 独立的日志目标库有数据即判为非空，Force 时
// 不检查。
func TestEnsureTargetLogDBEmptyCountsEveryRow(t *testing.T) {
	target := openTargetEmptyTestDB(t, "log", autoMigrateTargetLogSchema)
	ctx := context.Background()
	if err := ensureTargetLogDBEmptyOrForce(ctx, target, false); err != nil {
		t.Fatalf("刚建好的日志目标库应为空库: %v", err)
	}

	insertTargetRows(t, target, "logs", map[string]any{"id": 1})
	err := ensureTargetLogDBEmptyOrForce(ctx, target, false)
	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetLogNotEmpty, "logs")
	if err := ensureTargetLogDBEmptyOrForce(ctx, target, true); err != nil {
		t.Errorf("Force 时不检查日志目标库是否为空，得到 %v", err)
	}
}
