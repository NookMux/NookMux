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
// 必须排在 AutoMigrate 之前：SQLite 上删列会重建表，表上的索引随旧表一起消失，要由
// 随后的 AutoMigrate 建齐。
//
// 幂等：列已经不在就是清理完毕的状态，由 HasColumn 判定并跳过——没有可清理的对象
// 不算错误，此外的失败一律返回错误，由调用方终止迁移。handle 为 nil 时没有可用的数据库
// 连接，不执行清理，返回错误。
func CleanupRemovedQuotaDataCacheStats(handle *gorm.DB) error {
	if handle == nil {
		return mainDatabaseNotConnected("removed quota_data cache columns cleanup")
	}

	migrator := handle.Migrator()
	for _, column := range []string{"input_tokens", "cache_hit_tokens", "cache_creation_tokens"} {
		if !migrator.HasColumn(&usedatastore.QuotaData{}, column) {
			continue
		}
		if err := migrator.DropColumn(&usedatastore.QuotaData{}, column); err != nil {
			return fmt.Errorf("drop column quota_data.%s failed: %w", column, err)
		}
		common.SysLog("dropped column quota_data." + column)
	}
	return nil
}
