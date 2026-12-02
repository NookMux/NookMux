package channelstore

import (
	"fmt"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// setupDynamicRatioRuleTestDB 用内存 SQLite 建出动态倍率规则表，测试结束后复原
// dbstore.DB。
func setupDynamicRatioRuleTestDB(t *testing.T) {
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
	if err := db.AutoMigrate(&DynamicRatioRule{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
}

// TestCreateDynamicRatioRuleKeepsEnableFalse 新建停用的规则：enable 落库为 false，
// 内存里的规则也保持停用。
func TestCreateDynamicRatioRuleKeepsEnableFalse(t *testing.T) {
	setupDynamicRatioRuleTestDB(t)

	rule := &DynamicRatioRule{Group: "default", Ratio: 1.5}
	if err := CreateDynamicRatioRule(rule); err != nil {
		t.Fatalf("CreateDynamicRatioRule: %v", err)
	}

	if rule.Enable {
		t.Errorf("内存里的规则被改成启用: %+v", *rule)
	}
	loaded, err := GetDynamicRatioRuleById(rule.Id)
	if err != nil {
		t.Fatalf("读回规则失败: %v", err)
	}
	if loaded.Id != rule.Id || loaded.Enable {
		t.Errorf("读回的规则 = %+v, want id=%d、enable=false", *loaded, rule.Id)
	}
	if loaded.Priority != 0 || loaded.Models != "" || loaded.Concurrency != nil {
		t.Errorf("读回的规则里其余零值列被改写: %+v", *loaded)
	}
	if loaded.Group != "default" || loaded.Ratio != 1.5 || loaded.CreatedAt != rule.CreatedAt || loaded.UpdatedAt != rule.UpdatedAt {
		t.Errorf("读回的规则与写入的不一致: %+v", *loaded)
	}
}

// TestCreateDynamicRatioRuleKeepsEnableTrue 新建启用的规则照常落库。
func TestCreateDynamicRatioRuleKeepsEnableTrue(t *testing.T) {
	setupDynamicRatioRuleTestDB(t)

	rule := &DynamicRatioRule{Enable: true, Group: "vip", Ratio: 2}
	if err := CreateDynamicRatioRule(rule); err != nil {
		t.Fatalf("CreateDynamicRatioRule: %v", err)
	}
	loaded, err := GetDynamicRatioRuleById(rule.Id)
	if err != nil {
		t.Fatalf("读回规则失败: %v", err)
	}
	if !loaded.Enable || loaded.Group != "vip" || loaded.Ratio != 2 {
		t.Errorf("读回的规则 = %+v", *loaded)
	}
}
