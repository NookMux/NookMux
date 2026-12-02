package vendormetastore_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// setupBoundChannelsTestDB 用内存 SQLite 建出渠道与能力表，测试结束后复原 dbstore.DB。
func setupBoundChannelsTestDB(t *testing.T) *dbstore.Handle {
	t.Helper()
	oldDB := dbstore.DB
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	if err := db.AutoMigrate(&channelstore.Channel{}, &channelstore.Ability{}); err != nil {
		t.Fatalf("建渠道与能力表失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB = handle
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
	})
	return handle
}

// captureBoundChannelsStatement 记下 GetBoundChannelsByModelsMap 发出的查询语句（参数仍为
// 占位符），测试结束后撤销。
func captureBoundChannelsStatement(t *testing.T, handle *dbstore.Handle) *string {
	t.Helper()
	statement := ""
	const callback = "test:capture_bound_channels_statement"
	if err := handle.Callback().Row().After("gorm:row").Register(callback, func(tx *gorm.DB) {
		statement = tx.Statement.SQL.String()
	}); err != nil {
		t.Fatalf("注册语句捕获回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Row().Remove(callback); err != nil {
			t.Errorf("撤销语句捕获回调失败: %v", err)
		}
	})
	return &statement
}

// TestGetBoundChannelsByModelsMapDeduplicatesAndQuotesModelColumn 查询语句带 DISTINCT，
// abilities.model 在选择列表与条件里都由方言引用：同一渠道在同一模型下有多条启用的能力
// 时只返回一次。
func TestGetBoundChannelsByModelsMapDeduplicatesAndQuotesModelColumn(t *testing.T) {
	handle := setupBoundChannelsTestDB(t)
	// alpha 在两个分组下各有一条 gpt-4 的启用能力；claude 只有一条。
	alpha := seedBoundChannel(t, "alpha", 1)
	beta := seedBoundChannel(t, "beta", 14)
	seedBoundAbility(t, alpha, "default", "gpt-4", true)
	seedBoundAbility(t, alpha, "vip", "gpt-4", true)
	seedBoundAbility(t, alpha, "default", "claude", true)
	seedBoundAbility(t, beta, "default", "gpt-4", true)
	// 捕获要晚于造数据：只记下被测查询发出的那一条语句。
	statement := captureBoundChannelsStatement(t, handle)

	channelsByModel, err := vendormetastore.GetBoundChannelsByModelsMap([]string{"gpt-4", "claude"})
	require.NoError(t, err)
	assert.Equal(t, map[string][]vendormetastore.BoundChannel{
		"gpt-4":  {{Name: "alpha", Type: 1}, {Name: "beta", Type: 14}},
		"claude": {{Name: "alpha", Type: 1}},
	}, channelsByModel)

	// 去重与列引用都写在语句上：选择列表以 DISTINCT 开头，model 列在选择列表与条件里
	// 都带着表名被引用，语句里没有裸写的 abilities.model。
	assert.True(t, strings.HasPrefix(*statement, "SELECT DISTINCT `abilities`.`model`"), "查询语句 = %q", *statement)
	assert.Contains(t, *statement, "`abilities`.`model` IN", "查询语句 = %q", *statement)
	assert.NotContains(t, *statement, "abilities.model", "查询语句 = %q", *statement)
}
