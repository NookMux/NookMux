package vendormetastore

import (
	"fmt"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// setupModelMetaTestDB 用内存 SQLite 建出模型元数据表，测试结束后复原 dbstore.DB。
func setupModelMetaTestDB(t *testing.T) {
	t.Helper()
	oldDB := dbstore.DB
	t.Cleanup(func() { dbstore.DB = oldDB })
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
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
	if err := db.AutoMigrate(&Model{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
}

// TestModelInsertKeepsZeroStatus 新建 status / sync_official 为 0 的模型元数据，
// 两个列落库都是 0，内存里的值不变。
func TestModelInsertKeepsZeroStatus(t *testing.T) {
	setupModelMetaTestDB(t)

	model := &Model{ModelName: "zero-status", Description: "d"}
	if err := model.Insert(); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	if model.Status != 0 || model.SyncOfficial != 0 {
		t.Errorf("内存里的模型被改写: status=%d sync_official=%d", model.Status, model.SyncOfficial)
	}
	var loaded Model
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: model.Id}).First(&loaded).Error; err != nil {
		t.Fatalf("读回模型失败: %v", err)
	}
	if loaded.Status != 0 || loaded.SyncOfficial != 0 {
		t.Errorf("读回的模型 status=%d sync_official=%d, want 0 / 0", loaded.Status, loaded.SyncOfficial)
	}
	if loaded.ContextLength != 0 || loaded.MaxOutputTokens != 0 || loaded.NameRule != 0 {
		t.Errorf("读回的模型里其余零值列被改写: %+v", loaded)
	}
	if loaded.ModelName != "zero-status" || loaded.Description != "d" ||
		loaded.CreatedTime != model.CreatedTime || loaded.UpdatedTime != model.UpdatedTime {
		t.Errorf("读回的模型与写入的不一致: %+v", loaded)
	}
}

// TestModelInsertKeepsGivenStatus 新建时给定的非零取值照常落库。
func TestModelInsertKeepsGivenStatus(t *testing.T) {
	setupModelMetaTestDB(t)

	model := &Model{ModelName: "official", Status: 2, SyncOfficial: 1}
	if err := model.Insert(); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	var loaded Model
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: model.Id}).First(&loaded).Error; err != nil {
		t.Fatalf("读回模型失败: %v", err)
	}
	if loaded.Status != 2 || loaded.SyncOfficial != 1 {
		t.Errorf("读回的模型 status=%d sync_official=%d, want 2 / 1", loaded.Status, loaded.SyncOfficial)
	}
}
