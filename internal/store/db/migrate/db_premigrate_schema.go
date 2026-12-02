package dbmigrate

import (
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	"github.com/NookMux/NookMux/internal/store/log"
	"gorm.io/gorm"
)

func autoMigrateTargetMainSchema(db *gorm.DB) error {
	// 同 cleanupLegacyUniqueIndexes 的说明，pre-migrate 路径也需要清理；
	// 此处 db 是迁移目标库连接，必须按目标方言门控，而不是当前源库的全局旗标
	//（openGauss 目标复用 postgres 方言，Dialector.Name 同为 "postgres"）。
	// 任何一张表清理出错都终止迁移，不带着旧约束执行 AutoMigrate。
	if err := dropLegacyUniqueConstraints(db, legacyUniqueConstraintsFor(db.Dialector.Name())); err != nil {
		return err
	}
	if db.Dialector.Name() == infradb.DatabaseTypeDM {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(db, mainDBModels()); err != nil {
			return err
		}
	}
	// 已下线功能的旧列在 AutoMigrate 之前删除：SQLite 上删列会重建表，表上的索引随旧表
	// 一起消失，由随后的 AutoMigrate 建齐。
	if err := dbcleanup.CleanupRemovedQuotaDataCacheStats(db); err != nil {
		return err
	}
	return db.AutoMigrate(mainDBModels()...)
}

func autoMigrateTargetLogSchema(db *gorm.DB) error {
	if db.Dialector.Name() == infradb.DatabaseTypeDM {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(db, []any{&logstore.Log{}}); err != nil {
			return err
		}
	}
	return db.AutoMigrate(&logstore.Log{})
}
