package dbmigrate

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
)

// autoMigrateTargetMainSchema 按目标库句柄的方言准备迁移目标主库的表结构。
func autoMigrateTargetMainSchema(target *dbstore.Handle) error {
	// 同 cleanupLegacyUniqueIndexes 的说明，pre-migrate 路径也需要清理：target 是迁移目标库的
	// 句柄，清理清单按它自己的方言取舍，而不是当前源库的全局旗标（openGauss 目标复用 postgres
	// 方言，方言名同为 postgres）。任何一张表清理出错都终止迁移，不带着旧约束执行 AutoMigrate。
	if err := dropLegacyUniqueConstraints(target.DB, legacyUniqueConstraintsFor(target.Dialector.Name())); err != nil {
		return err
	}
	if target.Kind() == dialect.Dameng {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(target.DB, mainDBModels()); err != nil {
			return err
		}
	}
	// 已下线功能的旧列在 AutoMigrate 之前删除：SQLite 上删列会重建表，表上的索引随旧表
	// 一起消失，由随后的 AutoMigrate 建齐。
	if err := dbcleanup.CleanupRemovedQuotaDataCacheStats(target.DB); err != nil {
		return err
	}
	return target.AutoMigrate(mainDBModels()...)
}

// autoMigrateTargetLogSchema 按目标库句柄的方言准备独立的日志目标库的表结构。
func autoMigrateTargetLogSchema(target *dbstore.Handle) error {
	if target.Kind() == dialect.Dameng {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(target.DB, []any{&logstore.Log{}}); err != nil {
			return err
		}
	}
	return target.AutoMigrate(&logstore.Log{})
}
