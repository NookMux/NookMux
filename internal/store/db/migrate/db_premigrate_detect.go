package dbmigrate

import (
	"strings"

	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// currentMainDBType 返回主库在 internal/infra/db 里的类型名；主库句柄未打开时报错。
func currentMainDBType() (string, error) {
	kind := dbstore.MainKind()
	if kind == "" {
		return "", i18n.NewError(i18n.MsgDBMigrateDetectMainTypeFail)
	}
	return dbstore.KindToDBType(kind), nil
}

// currentLogDBType 返回日志库在 internal/infra/db 里的类型名，取自日志库句柄自带的数据库
// 种类：日志库与主库同库时日志库句柄就是主库句柄，结果即主库的类型。日志库句柄未打开时
// 报错。
func currentLogDBType() (string, error) {
	if dbstore.LOG_DB == nil {
		return "", i18n.NewError(i18n.MsgDBMigrateDetectLogTypeFail)
	}
	return dbstore.KindToDBType(dbstore.LOG_DB.Kind()), nil
}

// migrateSources 是一次迁移的源库：主库与日志库的连接，以及各自按数据库种类识别出的类型名。同库判定按类型名
// 取连接标识（见 checkNotSameDB）。日志库与主库同库时日志库的连接就是主库的连接。
type migrateSources struct {
	main     *gorm.DB
	mainType string
	log      *gorm.DB
	logType  string
}

// currentMigrateSources 给出这个实例的源库。主库或日志库的句柄没有打开时返回错误。
func currentMigrateSources() (migrateSources, error) {
	mainType, err := currentMainDBType()
	if err != nil {
		return migrateSources{}, err
	}
	logType, err := currentLogDBType()
	if err != nil {
		return migrateSources{}, err
	}
	return migrateSources{
		main:     dbstore.DB.DB,
		mainType: mainType,
		log:      dbstore.LOG_DB.DB,
		logType:  logType,
	}, nil
}

// preMigratableTargets 是预迁移允许的目标数据库类型及展示名的有序清单
// （SQLite 仅可作为源）。金仓 KingbaseES 为 PG 兼容内核，与现有四库经
// GORM 通用拷贝链路互迁的列类型映射一致。校验集合与报错文案均由本清单
// 派生，保持单一真值。
var preMigratableTargets = []struct{ Type, Name string }{
	{db.DatabaseTypeMySQL, "MySQL"},
	{db.DatabaseTypePostgreSQL, "PostgreSQL"},
	{db.DatabaseTypeOpenGauss, "openGauss"},
	{db.DatabaseTypeDM, "DM"},
	{db.DatabaseTypeKingbase, "KingbaseES"},
}

var preMigratableTargetTypes = func() map[string]bool {
	types := make(map[string]bool, len(preMigratableTargets))
	for _, t := range preMigratableTargets {
		types[t.Type] = true
	}
	return types
}()

func preMigrateDBName(dbType string) string {
	if dbType == db.DatabaseTypeSQLite {
		return "SQLite"
	}
	for _, t := range preMigratableTargets {
		if t.Type == dbType {
			return t.Name
		}
	}
	return dbType
}

func preMigratableTargetNames() string {
	names := make([]string, 0, len(preMigratableTargets))
	for _, t := range preMigratableTargets {
		names = append(names, t.Name)
	}
	return strings.Join(names, " / ")
}

func validateDBPreMigrateDirection(sourceType string, targetType string) error {
	if sourceType == "" || targetType == "" {
		return i18n.NewError(i18n.MsgDBMigrateTypeEmpty)
	}
	if sourceType == targetType {
		return i18n.NewError(i18n.MsgDBMigrateTypesEqual)
	}
	if sourceType != db.DatabaseTypeSQLite && !preMigratableTargetTypes[sourceType] {
		return i18n.NewError(i18n.MsgDBMigratePreUnsupportedSrc)
	}
	if !preMigratableTargetTypes[targetType] {
		return i18n.NewError(i18n.MsgDBMigratePreOnlySupported, map[string]any{
			"Source": preMigrateDBName(sourceType),
			"Target": preMigratableTargetNames(),
		})
	}
	return nil
}
