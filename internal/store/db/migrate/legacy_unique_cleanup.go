package dbmigrate

import (
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// legacyUniqueConstraint 记一处旧版 uniqueIndex 标签留下的痕迹：旧标签在列上建出的唯一索引。
// 标签换成复合或部分唯一索引、或换成普通索引之后，它要在这里清掉。
//
// 清理在每次 AutoMigrate 之前执行，原因有两个。GORM AutoMigrate 的 MigrateColumnUnique 查到列上
// 有 UNIQUE 约束而模型里 field.Unique 为 false 时，会对已不存在的约束名发出不带 IF EXISTS 的
// DROP CONSTRAINT（SQLSTATE 42704）。PostgreSQL 系与 SQLite 的 AutoMigrate 又不会删除模型之外的
// 唯一索引，旧索引留着就会继续按旧规则限制写入：软删除的记录占着名字，同名记录写不回去；
// passkey_credentials.user_id 上的旧索引让一个用户只能登记一把 Passkey。
//
// 清单里的名字只属于要清掉的旧索引，不与现行模型的任何索引同名。模型在这几列上声明的索引都在
// gorm 标签里写明名字（如 passkey_credentials.user_id 上按用户列出凭据的
// idx_passkey_credentials_by_user），不落在 GORM 默认命名的 idx_<表>_<列> 上：与清单里的名字
// 相同的模型索引，每次启动都会先被清理删掉、再由 AutoMigrate 建回来。
//
// 主库启动迁移与数据库预迁移的目标库建图共用下面这一份清单，每种方言只执行它支持的语句，
// 见 dbstore.CleanupLegacyUniqueConstraints。
type legacyUniqueConstraint struct {
	table   string
	column  string
	indexes []string
}

// legacyUniqueConstraints 是旧版唯一约束的清理清单。每一处给出表、列和要清掉的两个索引名：
// idx_<表>_<列> 是旧版 gorm:"uniqueIndex" 建出的唯一索引的名字，uni_<表>_<列> 是 GORM 给同一列上
// UNIQUE 约束起的名字；索引不论种类一并清掉。
var legacyUniqueConstraints = []legacyUniqueConstraint{
	// PrefillGroup：旧版 gorm:"uniqueIndex" → gorm:"uniqueIndex:uk_prefill_name,where:deleted_at IS NULL"。
	{table: "prefill_groups", column: "name", indexes: []string{"uni_prefill_groups_name", "idx_prefill_groups_name"}},
	// Model：旧版 gorm:"uniqueIndex" → gorm:"uniqueIndex:uk_model_name_delete_at,priority:1"。
	{table: "models", column: "model_name", indexes: []string{"uni_models_model_name", "idx_models_model_name"}},
	// Vendor：旧版 gorm:"uniqueIndex" → gorm:"uniqueIndex:uk_vendor_name_delete_at,priority:1"。
	{table: "vendors", column: "name", indexes: []string{"uni_vendors_name", "idx_vendors_name"}},
	// PasskeyCredential：user_id 由 gorm:"uniqueIndex" 改为 gorm:"index:idx_passkey_credentials_by_user"，
	// 一个用户可以登记多把 Passkey。
	{table: "passkey_credentials", column: "user_id", indexes: []string{"uni_passkey_credentials_user_id", "idx_passkey_credentials_user_id"}},
}

// legacyUniqueConstraintsFor 给出 dialect 的库在 AutoMigrate 之前要清理的旧约束，按库的方言名取舍
// （openGauss 复用 postgres 方言，方言名同为 postgres）。启动迁移按主库的方言名取舍，对账迁移按它所处理
// 的库取舍，数据库预迁移按目标库的方言名取舍。
//
// PostgreSQL 系与 SQLite 清理整份清单。MySQL 不执行这份清单：它的 AutoMigrate 会自己删掉列上多余的
// 唯一索引。达梦不执行这份清单：它没有对应的语句，对账迁移也不为它补这项清理。这几处索引的改动早于
// 达梦与金仓得到支持的时间，这两种数据库的存量实例上没有这些旧索引。
func legacyUniqueConstraintsFor(dialect string) []legacyUniqueConstraint {
	switch dialect {
	case infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeKingbase, infradb.DatabaseTypeSQLite:
		return legacyUniqueConstraints
	default:
		return nil
	}
}

// dropLegacyUniqueConstraints 按 legacy 的顺序清掉每一处的旧版 UNIQUE 约束与索引，任何一处出错都
// 原样返回，后面的条目不再处理。
func dropLegacyUniqueConstraints(handle *gorm.DB, legacy []legacyUniqueConstraint) error {
	for _, item := range legacy {
		if err := dbstore.CleanupLegacyUniqueConstraints(handle, item.table, item.column, item.indexes); err != nil {
			return err
		}
	}
	return nil
}
