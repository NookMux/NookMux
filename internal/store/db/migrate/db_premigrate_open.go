package dbmigrate

import (
	"strings"

	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// migrateTargetMaxOpenConns 迁移目标库连接池上限：拷贝按表串行、按批
// 事务写入，少量连接即可满足；收紧上限避免无界目标池叠加实例会话上限
// （金仓默认 max_connections=100、DM 受 MAX_SESSIONS 约束）在迁移期间挤占
// 线上会话。
const migrateTargetMaxOpenConns = 8

// migrateTargetKinds 把迁移目标库的类型名换成数据库种类。SQLite 只能作迁移的源，不在其中。
var migrateTargetKinds = map[string]dialect.Kind{
	db.DatabaseTypeMySQL:      dialect.MySQL,
	db.DatabaseTypePostgreSQL: dialect.PostgreSQL,
	db.DatabaseTypeOpenGauss:  dialect.OpenGauss,
	db.DatabaseTypeDM:         dialect.Dameng,
	db.DatabaseTypeKingbase:   dialect.Kingbase,
}

// openDBByType 按 DSN 打开迁移目标库（目标主库或独立的日志目标库）并返回句柄，
// DSN 的归一与 SQL 日志行为与主库一致；连接池上限收紧到 migrateTargetMaxOpenConns。
func openDBByType(dsn string, dbType string) (*dbstore.Handle, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, i18n.NewError(i18n.MsgDBMigrateTargetDSNRequired)
	}
	kind, ok := migrateTargetKinds[dbType]
	if !ok {
		return nil, i18n.NewError(i18n.MsgDBMigrateUnsupportedDBType)
	}
	target, err := dbstore.Open(kind, dsn)
	if err != nil {
		return nil, err
	}
	sqlDB, err := target.SQLDB()
	if err != nil {
		_ = target.Close()
		return nil, err
	}
	sqlDB.SetMaxOpenConns(migrateTargetMaxOpenConns)
	return target, nil
}

// closeTarget 关闭迁移目标库的连接池，空句柄不做任何事。
func closeTarget(target *dbstore.Handle) error {
	if target == nil {
		return nil
	}
	return target.Close()
}
