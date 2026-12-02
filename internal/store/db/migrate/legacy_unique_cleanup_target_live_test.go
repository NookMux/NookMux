package dbmigrate

import (
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
)

// seedLegacyIndexesOnDamengTarget 按达梦容得下的样子，在清理清单涉及的四列上各留一处旧版的痕迹，
// 模型声明的索引都在：
//   - uni_<表>_<列>：GORM 的 unique 标签在达梦上建出的是唯一约束，按约束建出。同一列上已有模型
//     的唯一索引时，达梦不容许再建第二个唯一索引；
//   - idx_<表>_<列>：建成普通索引。passkey_credentials.user_id 例外：模型在这一列上已有普通索引，
//     达梦不容许同一列上再建一个普通索引，这一处建成唯一索引。
func seedLegacyIndexesOnDamengTarget(t *testing.T, handle *gorm.DB) {
	t.Helper()

	models := make([]any, 0, len(legacyUniqueIndexes))
	for _, legacy := range legacyUniqueIndexes {
		models = append(models, legacy.model)
	}
	if err := handle.AutoMigrate(models...); err != nil {
		t.Fatalf("按当前模型建表失败: %v", err)
	}
	for _, legacy := range legacyUniqueIndexes {
		if err := handle.Exec(
			"ALTER TABLE " + legacy.table + " ADD CONSTRAINT " + legacy.uniqueIndex + " UNIQUE (" + legacy.column + ")",
		).Error; err != nil {
			t.Fatalf("建旧版唯一约束 %s 失败: %v", legacy.uniqueIndex, err)
		}
		createLegacyIndex(t, handle, legacy.table, legacy.column, legacy.plainIndex, legacy.table == "passkey_credentials")
	}
}

// assertLegacyIndexesRemainOnDameng 断言清理清单涉及的旧版痕迹在达梦目标库上原样留着：uni_ 开头的
// 仍是唯一约束，idx_ 开头的仍是索引。
func assertLegacyIndexesRemainOnDameng(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for _, legacy := range legacyUniqueIndexes {
		if !handle.Migrator().HasConstraint(legacy.model, legacy.uniqueIndex) {
			t.Errorf("旧版唯一约束 %s 不在了", legacy.uniqueIndex)
		}
		if !handle.Migrator().HasIndex(legacy.model, legacy.plainIndex) {
			t.Errorf("旧索引 %s 不在了", legacy.plainIndex)
		}
	}
}

// TestLivePremigrateTargetCleansLegacyUniqueIndexes 数据库预迁移的目标库里，清理清单涉及的四列上
// 留着旧版唯一索引时，建图步骤（autoMigrateTargetMainSchema）按目标库的方言各有结果，建图都成功，
// 模型声明的索引都在：
//   - PostgreSQL 系与 SQLite：建图之前按清单把旧索引全部清掉；
//   - MySQL：建图之前不执行清单，旧索引由 AutoMigrate 自己删除——它清掉同一列上名字多余的
//     唯一索引与名为 uni_<表>_<列> 的唯一约束；
//   - 达梦：建图之前不执行清单，AutoMigrate 也不动这些旧索引，它们原样留着。
//
// 清单在各方言上的取舍由 TestLegacyUniqueConstraintsFor 固定。
func TestLivePremigrateTargetCleansLegacyUniqueIndexes(t *testing.T) {
	storetest.Boot(t)
	target := openMainHandleForSeeding(t)
	handle := target.DB
	switch dialect := handle.Dialector.Name(); dialect {
	case infradb.DatabaseTypeMySQL:
		// 存量 MySQL 实例的样子：模型在这四列上的索引还没有，每一列上留着旧版 uniqueIndex 建出的
		// 唯一索引（idx_<表>_<列>）与 GORM 的 unique 标签建出的唯一约束（uni_<表>_<列>）。
		seedLegacyUniqueIndexesOnBootDB(t, handle)
		assertLegacyIndexState(t, handle, everyLegacyIndexName())

		if err := autoMigrateTargetMainSchema(target); err != nil {
			t.Fatalf("autoMigrateTargetMainSchema 失败: %v", err)
		}

		assertLegacyIndexState(t, handle, nil)
	case infradb.DatabaseTypeDM:
		seedLegacyIndexesOnDamengTarget(t, handle)
		assertLegacyIndexesRemainOnDameng(t, handle)

		if err := autoMigrateTargetMainSchema(target); err != nil {
			t.Fatalf("autoMigrateTargetMainSchema 失败: %v", err)
		}

		assertLegacyIndexesRemainOnDameng(t, handle)
	default:
		seedLegacyUniqueIndexes(t, handle)
		assertLegacyIndexState(t, handle, everyLegacyIndexName())

		if err := autoMigrateTargetMainSchema(target); err != nil {
			t.Fatalf("autoMigrateTargetMainSchema 失败: %v", err)
		}

		assertLegacyIndexState(t, handle, nil)
	}
	for _, legacy := range legacyUniqueIndexes {
		assertIndexesComplete(t, handle, legacy.model)
	}
}
