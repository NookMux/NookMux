package dbcleanup

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"gorm.io/gorm"
)

// CleanupRemovedQuotaDataCacheStats 删除经典数据看板下线后留在 quota_data 表里的三列
// input_tokens、cache_hit_tokens、cache_creation_tokens（daea77c5e）。正常启动的迁移与
// 数据库预迁移的目标库共用，两处都在 AutoMigrate 之前调用；每次都执行。
//
// handle 为 nil 时没有可用的数据库连接，不执行清理，返回错误。
func CleanupRemovedQuotaDataCacheStats(handle *gorm.DB) error {
	if handle == nil {
		return mainDatabaseNotConnected("removed quota_data cache columns cleanup")
	}
	return DropRemovedQuotaDataCacheColumns(handle, &usedatastore.QuotaData{})
}

// DropRemovedQuotaDataCacheColumns 删除经典数据看板下线后留在 quota_data 表里的三列
// input_tokens、cache_hit_tokens、cache_creation_tokens。quotaData 是 quota_data 表的模型，
// 删除旧列时按它定位表。db 是执行语句的连接：启动迁移与数据库预迁移的目标库建图给出
// 各自的句柄，对账迁移给出执行器传入的句柄；每一处都在 AutoMigrate 之前调用。
//
// 必须排在 AutoMigrate 之前：SQLite 上删列会重建表，表上的索引随旧表一起消失，要由
// 随后的 AutoMigrate 建齐。
//
// 幂等：列已经不在就是清理完毕的状态，由 HasColumn 判定并跳过——没有可清理的对象
// 不算错误，此外的失败一律返回错误，由调用方终止迁移。
func DropRemovedQuotaDataCacheColumns(db *gorm.DB, quotaData any) error {
	migrator := db.Migrator()
	for _, column := range []string{"input_tokens", "cache_hit_tokens", "cache_creation_tokens"} {
		if !migrator.HasColumn(quotaData, column) {
			continue
		}
		if err := migrator.DropColumn(quotaData, column); err != nil {
			return fmt.Errorf("drop column quota_data.%s failed: %w", column, err)
		}
		common.SysLog("dropped column quota_data." + column)
	}
	return nil
}
