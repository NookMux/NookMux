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

// targetLogSpec 是迁移参数给出的日志目标库：连接串与按它识别出的类型。
type targetLogSpec struct {
	dsn    string
	dbType string
}

// resolveTargetLogSpec 读出迁移参数里的日志目标库。不迁移日志时 found 为 false：日志表只是目标主库里的一张应用表，
// 没有单独的日志目标库。迁移日志时取日志目标库的连接串，没有给出时它与目标主库相同；日志目标库的类型必须与目标
// 主库（targetType）相同，连接串无法识别或类型不同都返回错误。
func resolveTargetLogSpec(targetDSN string, targetLogDSN string, includeLogs bool, targetType string) (spec targetLogSpec, found bool, err error) {
	if !includeLogs {
		return targetLogSpec{}, false, nil
	}
	dsn := strings.TrimSpace(targetLogDSN)
	if dsn == "" {
		dsn = strings.TrimSpace(targetDSN)
	}
	dbType, err := db.ParseDBTypeFromDSN(dsn)
	if err != nil {
		return targetLogSpec{}, false, err
	}
	if dbType != targetType {
		return targetLogSpec{}, false, i18n.NewError(i18n.MsgDBMigrateTargetLogTypeMismatch)
	}
	return targetLogSpec{dsn: dsn, dbType: dbType}, true, nil
}

// openTargetLogDB 按连接串 targetLogDSN 打开日志目标库，它与目标主库是不是同一个库由 sameDatabase 判定。是同一个库
// 时日志随主库写入这个库：关闭刚打开的连接，返回目标主库的句柄 mainDB；是两个库时返回新打开的句柄，它是独立的日志
// 目标库。连接失败、取不到连接标识或当前模式都返回错误。
func openTargetLogDB(targetLogDSN string, logType string, mainDB *dbstore.Handle, targetType string) (*dbstore.Handle, error) {
	targetLogDB, err := openDBByType(targetLogDSN, logType)
	if err != nil {
		return nil, i18n.NewError(i18n.MsgDBMigrateConnectTargetLogFail).WithCause(err)
	}
	same, err := sameDatabase(targetLogDB.DB, mainDB.DB, targetType)
	if err != nil {
		_ = closeTarget(targetLogDB)
		return nil, i18n.NewError(i18n.MsgDBMigrateVerifyTargetLogFail).WithCause(err)
	}
	if same {
		_ = closeTarget(targetLogDB)
		return mainDB, nil
	}
	return targetLogDB, nil
}

// closeTarget 关闭迁移目标库的连接池，空句柄不做任何事。
func closeTarget(target *dbstore.Handle) error {
	if target == nil {
		return nil
	}
	return target.Close()
}
