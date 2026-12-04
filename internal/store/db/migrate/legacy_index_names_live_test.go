package dbmigrate

import (
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
)

// TestLiveLegacyCleanupAfterBootKeepsCurrentIndexes 主节点走一遍生产启动路径之后，再执行一次旧版唯一
// 约束清理：主库建表清单里的每张表上，现行模型声明的索引全部还在，各表的索引清单与清理前一致。
// 旧约束清单里的名字只属于要清掉的旧索引，不与现行模型的任何索引同名，启动之后的再次清理不会
// 删掉模型声明的索引。
func TestLiveLegacyCleanupAfterBootKeepsCurrentIndexes(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}

	models := mainDBModels()
	before := indexLists(t, dbstore.DB.DB, models)
	requireCurrentIndexes(t, dbstore.DB.DB, models, before)

	if err := dropLegacyUniqueIndexes(dbstore.DB); err != nil {
		t.Fatalf("启动之后再次执行旧约束清理失败: %v", err)
	}

	after := indexLists(t, dbstore.DB.DB, models)
	for table, want := range before {
		if !slices.Equal(after[table], want) {
			t.Errorf("再次清理之后表 %s 的索引 = %v，与清理前的 %v 不一致", table, after[table], want)
		}
	}
	requireCurrentIndexes(t, dbstore.DB.DB, models, after)
}

// requireCurrentIndexes 断言 handle 上 models 声明的索引全部在各自表的索引清单 lists 里。
func requireCurrentIndexes(t *testing.T, handle *gorm.DB, models []any, lists map[string][]string) {
	t.Helper()

	for _, model := range models {
		table := parseCopySchema(t, handle, model).Table
		for _, name := range modelIndexNames(t, handle, model) {
			if !slices.Contains(lists[table], name) {
				t.Errorf("%s 库的表 %s 上缺少模型声明的索引 %s，现有索引：%v", handle.Dialector.Name(), table, name, lists[table])
			}
		}
	}
}

// indexLists 给出 handle 上 models 对应的各表的索引名，按表名归集、每张表内按名字升序。
func indexLists(t *testing.T, handle *gorm.DB, models []any) map[string][]string {
	t.Helper()

	lists := make(map[string][]string)
	for _, model := range models {
		table := parseCopySchema(t, handle, model).Table
		if _, done := lists[table]; done {
			continue
		}
		indexes, err := handle.Migrator().GetIndexes(table)
		if err != nil {
			t.Fatalf("列出表 %s 的索引失败: %v", table, err)
		}
		names := make([]string, 0, len(indexes))
		for _, index := range indexes {
			names = append(names, index.Name())
		}
		slices.Sort(names)
		lists[table] = names
	}
	return lists
}
