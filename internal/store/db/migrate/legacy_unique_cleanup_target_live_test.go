package dbmigrate

import (
	"context"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
			"ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?)",
			clause.Table{Name: legacy.table}, clause.Column{Name: legacy.uniqueIndex}, clause.Column{Name: legacy.column},
		).Error; err != nil {
			t.Fatalf("建旧版唯一约束 %s 失败: %v", legacy.uniqueIndex, err)
		}
		createLegacyIndex(t, handle, legacy.table, legacy.column, legacy.plainIndex, legacy.table == "passkey_credentials")
	}
}

// assertLegacyIndexesRemainOnDameng 断言清理清单涉及的旧版痕迹都在达梦目标库上：uni_ 开头的
// 是唯一约束，idx_ 开头的仍是索引。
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

// openTargetWithLegacyUniqueIndexes 打开当前库充当迁移的目标库：清理清单涉及的四张表按当前模型建出，四个列上
// 按各方言存量实例的样子留下旧版唯一索引，表里没有数据。
func openTargetWithLegacyUniqueIndexes(t *testing.T) *dbstore.Handle {
	t.Helper()

	target := openMainHandleForSeeding(t)
	storetest.DropAllTables(t, target.DB)
	switch dialect := target.DB.Dialector.Name(); dialect {
	case infradb.DatabaseTypeMySQL:
		// 存量 MySQL 实例的样子：模型在这四列上的索引还没有，每一列上留着旧版 uniqueIndex 建出的唯一索引
		// （idx_<表>_<列>）与 GORM 的 unique 标签建出的唯一约束（uni_<表>_<列>）。
		seedLegacyUniqueIndexesOnBootDB(t, target.DB)
		assertLegacyIndexState(t, target.DB, everyLegacyIndexName())
	case infradb.DatabaseTypeDM:
		seedLegacyIndexesOnDamengTarget(t, target.DB)
		assertLegacyIndexesRemainOnDameng(t, target.DB)
	default:
		seedLegacyUniqueIndexes(t, target.DB)
		assertLegacyIndexState(t, target.DB, everyLegacyIndexName())
	}
	return target
}

// TestLivePremigrateTargetOnLegacyUniqueIndexes 迁移的目标库里，清理清单涉及的四列上留着旧版唯一索引时，目标主库
// 就绪步骤（readyTargetMainDB）按下面的规则处理：
//   - 带 Force：目标库里属于本应用的表删除后全新安装，旧索引不在，模型声明的索引都在，各库结果相同，版本表记录的是
//     全新库；
//   - 未带 Force 而表里没有数据：空库检查通过。库里有应用表，全新安装按存量库执行，留下基线行。
//
// 未带 Force 时旧索引由只对存量库执行的对账迁移按目标库的方言处理，处理之后模型声明的索引都在：
//   - PostgreSQL 系与 SQLite：对账迁移在 AutoMigrate 之前按清单把旧索引全部清掉；
//   - MySQL：对账迁移不执行清单，旧索引由 AutoMigrate 自己删除——它清掉同一列上名字多余的唯一索引与名为
//     uni_<表>_<列> 的唯一约束；
//   - 达梦：对账迁移不执行清单，AutoMigrate 也不动这些旧索引，它们原样留着。
//
// 清单在各方言上的取舍由 TestLegacyUniqueConstraintsFor 固定。
func TestLivePremigrateTargetOnLegacyUniqueIndexes(t *testing.T) {
	storetest.Boot(t)
	ctx := context.Background()
	dialectName := openMainHandleForSeeding(t).DB.Dialector.Name()

	t.Run("带 Force", func(t *testing.T) {
		target := openTargetWithLegacyUniqueIndexes(t)

		if err := readyTargetMainDB(ctx, target, true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyIndexesGone(t, target.DB)
		for _, legacy := range legacyUniqueIndexes {
			assertIndexesComplete(t, target.DB, legacy.model)
		}
		requireFreshTargetMain(t, target, target.Kind())
	})

	t.Run("未带 Force、表里没有数据", func(t *testing.T) {
		target := openTargetWithLegacyUniqueIndexes(t)

		if err := readyTargetMainDB(ctx, target, false, targetMainTracks); err != nil {
			t.Fatalf("表里没有数据的目标库应通过空库检查，得到 %v", err)
		}

		assertVersionRows(t, target, dbschema.TrackMain, target.Kind(),
			legacyRows(dbschema.TrackMain))
		if dialectName == infradb.DatabaseTypeDM {
			assertLegacyIndexesRemainOnDameng(t, target.DB)
		} else {
			assertLegacyIndexesGone(t, target.DB)
		}
		for _, legacy := range legacyUniqueIndexes {
			assertIndexesComplete(t, target.DB, legacy.model)
		}
	})
}

// assertLegacyIndexesGone 断言清理清单涉及的旧索引在 handle 上一个都不在，不论它建成的是索引还是唯一约束。
func assertLegacyIndexesGone(t *testing.T, handle *gorm.DB) {
	t.Helper()

	migrator := handle.Migrator()
	for _, legacy := range legacyUniqueIndexes {
		for _, name := range []string{legacy.uniqueIndex, legacy.plainIndex} {
			if migrator.HasIndex(legacy.model, name) || migrator.HasConstraint(legacy.model, name) {
				t.Errorf("旧索引 %s 仍在", name)
			}
		}
	}
}
