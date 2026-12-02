package optionstore

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// One-shot, versioned data-migration markers.
//
// Some startup data cleanups (e.g. sanitizing legacy JSON columns across all
// users/channels) are expensive and only need to run once. To avoid re-scanning
// large tables on every boot, we record a marker row in the options table after
// such a migration has fully completed. On subsequent startups the migration is
// skipped when the marker is present.
//
// Key shape: data_migration.<name>.v<n>.done
//   - <name>  identifies the logical migration
//   - v<n>    bumps when the migration logic itself changes; bumping the version
//     (which changes the key) forces a fresh run of the new logic.
//
// To force a re-run (e.g. after importing legacy data from an older release),
// delete the corresponding options row.

// IsDataMigrationDone 报告一次性迁移标记 marker 是否已经落在 options 表里。
//
// 直接读 options 表而不读 common.OptionMap：启动期的迁移在 InitOptionMap 填充内存配置之前
// 执行。读取失败返回带着标记名与数据库原因的错误，由调用方终止迁移——读取失败不代表这项
// 迁移没有做过，当作没做过而执行，会把只该完整跑一次的迁移再跑一遍。
func IsDataMigrationDone(marker string) (bool, error) {
	if dbstore.DB == nil {
		return false, fmt.Errorf("data migration marker %s: main database is not connected", marker)
	}
	var count int64
	if err := dbstore.DB.Model(&Option{}).Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: marker}).Count(&count).Error; err != nil {
		return false, fmt.Errorf("failed to read data migration marker %s: %w", marker, err)
	}
	return count > 0, nil
}

// MarkDataMigrationDone 把一次性迁移标记 marker 写进 options 表，标记已经在表里时不重复写。
//
// 写入失败返回带着标记名与数据库原因的错误，由调用方向上返回：调用它的一方此时已经做完了
// 这项迁移，迁移本身幂等，下次启动重跑是安全的。
func MarkDataMigrationDone(marker string) error {
	if dbstore.DB == nil {
		return fmt.Errorf("data migration marker %s: main database is not connected", marker)
	}
	opt := Option{Key: marker}
	if err := dbstore.DB.FirstOrCreate(&opt, Option{Key: marker}).Error; err != nil {
		return fmt.Errorf("failed to persist data migration marker %s: %w", marker, err)
	}
	if opt.Value == "true" {
		return nil
	}
	if err := dbstore.DB.Model(&Option{}).Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: marker}).Update("value", "true").Error; err != nil {
		return fmt.Errorf("failed to persist data migration marker %s: %w", marker, err)
	}
	return nil
}
