package dbmigrate

import (
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// legacyRemovedColumnProbes 逐项列出已下线功能留在主库表里的旧列。
var legacyRemovedColumnProbes = []struct {
	model  any
	column string
}{
	{&userstore.User{}, "discord_id"},
	{&userstore.User{}, "telegram_id"},
	{&usedatastore.QuotaData{}, "input_tokens"},
	{&usedatastore.QuotaData{}, "cache_hit_tokens"},
	{&usedatastore.QuotaData{}, "cache_creation_tokens"},
}

// TestLiveBootKeepsIndexesWhenDroppingRemovedColumns 旧版本的库（users 多 discord_id、
// telegram_id 两列，quota_data 多三列缓存统计）走一遍生产启动路径（InitDB）之后，旧列已删除，
// users 与 quota_data 的索引与模型声明的一致，users 的 username、access_token、aff_code 唯一
// 约束生效，两张表里那一行的其余数据原样保留。删列排在 AutoMigrate 之前：SQLite 上删列会
// 重建表，表上的索引随旧表一起消失，要由 AutoMigrate 建齐。再次 InitDB 之后结果相同。
func TestLiveBootKeepsIndexesWhenDroppingRemovedColumns(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	seedRemovedLegacySchema(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	assertRemovedColumnsDroppedBeforeIndexes(t, dbstore.DB.DB)
	// 唯一约束在各库上生效：这是迁移之后的那段运行里的第一次写入。
	assertUserUniqueColumnsEnforced(t, dbstore.DB.DB)
	assertLegacyUserKept(t, dbstore.DB.DB)
	assertLegacyQuotaDataRowKept(t, dbstore.DB.DB)

	if err := InitDB(); err != nil {
		t.Fatalf("再次 InitDB 失败: %v", err)
	}
	assertRemovedColumnsDroppedBeforeIndexes(t, dbstore.DB.DB)
}

// TestLiveMigrateDBDropsRemovedColumnsAfterColumnProbe 迁移器在 AutoMigrate 之前读过的列信息
// 不会留到 AutoMigrate：同一个连接上先用 HasColumn、ColumnTypes 读到旧列，走启动迁移
// （migrateDB）之后同一连接上读到的是删列之后的列，与模型声明的列一致。
func TestLiveMigrateDBDropsRemovedColumnsAfterColumnProbe(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	seedRemovedLegacySchema(t)
	target := openMainHandleForSeeding(t)
	useMainDB(t, target)
	handle := target.DB

	// 迁移之前：迁移器读到旧列。
	for _, probe := range legacyRemovedColumnProbes {
		if !handle.Migrator().HasColumn(probe.model, probe.column) {
			t.Fatalf("用例前提：%T 的列 %s 应存在", probe.model, probe.column)
		}
		if !hasColumnName(columnNames(t, handle, probe.model), probe.column) {
			t.Fatalf("用例前提：ColumnTypes 应读到 %T 的列 %s", probe.model, probe.column)
		}
	}

	if err := migrateDB(); err != nil {
		t.Fatalf("migrateDB 失败: %v", err)
	}

	// 迁移之后：同一连接上的迁移器读到的是新结构。
	for _, probe := range legacyRemovedColumnProbes {
		if handle.Migrator().HasColumn(probe.model, probe.column) {
			t.Errorf("迁移之后 HasColumn 仍报告 %T 的列 %s 存在", probe.model, probe.column)
		}
		if hasColumnName(columnNames(t, handle, probe.model), probe.column) {
			t.Errorf("迁移之后 ColumnTypes 仍读到 %T 的列 %s", probe.model, probe.column)
		}
	}
	assertColumnsMatchModel(t, handle, &userstore.User{})
	assertColumnsMatchModel(t, handle, &usedatastore.QuotaData{})
	assertRemovedColumnsDroppedBeforeIndexes(t, handle)
	assertUserUniqueColumnsEnforced(t, handle)
	assertLegacyUserKept(t, handle)
	assertLegacyQuotaDataRowKept(t, handle)
}

// useMainDB 让 handle 充当 dbstore.DB（日志库与主库同库），测试结束后复原。
func useMainDB(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	dbstore.DB, dbstore.LOG_DB = handle, handle
	t.Cleanup(func() {
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
	})
}

// columnNames 给出 handle 上 model 对应的表现有的列名。
func columnNames(t *testing.T, handle *gorm.DB, model any) []string {
	t.Helper()

	columns, err := handle.Migrator().ColumnTypes(model)
	if err != nil {
		t.Fatalf("读取 %T 的列失败: %v", model, err)
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, column.Name())
	}
	return names
}

// hasColumnName 报告 names 里是否有 name。列名的大小写写法随库不同，比较不分大小写。
func hasColumnName(names []string, name string) bool {
	for _, candidate := range names {
		if strings.EqualFold(candidate, name) {
			return true
		}
	}
	return false
}

// assertColumnsMatchModel 断言 handle 上 model 对应的表的列与模型声明的完全一致：模型声明的
// 列都在，表里也没有模型之外的列。
func assertColumnsMatchModel(t *testing.T, handle *gorm.DB, model any) {
	t.Helper()

	stmt := &gorm.Statement{DB: handle}
	if err := stmt.Parse(model); err != nil {
		t.Fatalf("解析模型 %T 失败: %v", model, err)
	}
	names := columnNames(t, handle, model)
	for _, declared := range stmt.Schema.DBNames {
		if !hasColumnName(names, declared) {
			t.Errorf("%T 声明的列 %s 不在表里", model, declared)
		}
	}
	for _, name := range names {
		if !hasColumnName(stmt.Schema.DBNames, name) {
			t.Errorf("%T 对应的表里多出模型之外的列 %s", model, name)
		}
	}
}
