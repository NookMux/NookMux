package dbstore

import (
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// kindDBTypes 是六种数据库的种类到 internal/infra/db 类型名的对照。
var kindDBTypes = map[dialect.Kind]string{
	dialect.SQLite:     infradb.DatabaseTypeSQLite,
	dialect.MySQL:      infradb.DatabaseTypeMySQL,
	dialect.PostgreSQL: infradb.DatabaseTypePostgreSQL,
	dialect.OpenGauss:  infradb.DatabaseTypeOpenGauss,
	dialect.Kingbase:   infradb.DatabaseTypeKingbase,
	dialect.Dameng:     infradb.DatabaseTypeDM,
}

// Open 按原始 DSN 打开一种数据库并返回句柄。DSN 归一在这里做：SQLite 补上驱动参数，
// MySQL 把 URL 形态换成驱动的 DSN 并固定连接参数。连接池参数由调用方设置。
// SQLite 的 DSN 是库文件路径（可带 ? 之后的驱动参数）。
func Open(kind dialect.Kind, dsn string) (*Handle, error) {
	var (
		gdb *gorm.DB
		err error
	)
	switch kind {
	case dialect.SQLite:
		gdb, err = openSQLite(dsn)
	case dialect.MySQL:
		gdb, err = openMySQL(dsn)
	case dialect.PostgreSQL:
		gdb, err = openPostgreSQL(dsn)
	case dialect.OpenGauss:
		gdb, err = openOpenGauss(dsn)
	case dialect.Kingbase:
		gdb, err = openKingbase(dsn)
	case dialect.Dameng:
		gdb, err = openDameng(dsn)
	default:
		return nil, fmt.Errorf("不支持的数据库种类 %q", string(kind))
	}
	if err != nil {
		return nil, err
	}
	return NewHandle(gdb, kind), nil
}

// MainKind 返回主库的种类，主库句柄未打开时返回空串。
func MainKind() dialect.Kind {
	if DB == nil {
		return ""
	}
	return DB.Kind()
}

// KindToDBType 把数据库种类换成 internal/infra/db 里的类型名。两者只在达梦上不同：
// 种类是 dameng，类型名是 dm。kind 不是六种数据库之一时 panic（编程错误）。
func KindToDBType(kind dialect.Kind) string {
	dbType, ok := kindDBTypes[kind]
	if !ok {
		panic(fmt.Sprintf("dbstore: 不支持的数据库种类 %q", string(kind)))
	}
	return dbType
}

// kindFromDBType 把 internal/infra/db 里的类型名换成数据库种类。
func kindFromDBType(dbType string) (dialect.Kind, error) {
	for kind, name := range kindDBTypes {
		if name == dbType {
			return kind, nil
		}
	}
	return "", fmt.Errorf("未登记的数据库类型: %s", dbType)
}

// ChooseDB 读取环境变量 envName 里的 DSN 并打开数据库，同时设置对应的数据库类型标记。
// 迁移编排（AutoMigrate 等）由 dbmigrate 包负责，本包只承载连接与句柄。
//
// DSN 为空时只有主库（isLog 为 false）退回 SQLite：日志库与主库同库时不打开独立的日志库。
// 每次打开连接后都按最新的数据库类型重算保留字列的引用形式；重算出错（日志库类型
// 未登记）时作为本函数的错误返回，启动流程随之失败。
func ChooseDB(envName string, isLog bool) (handle *Handle, err error) {
	defer func() {
		if colErr := InitCol(); err == nil {
			err = colErr
		}
	}()
	dsn := strings.TrimSpace(os.Getenv(envName))
	if dsn == "" {
		if isLog {
			return nil, fmt.Errorf("%s 为空：日志库与主库同库时不打开独立的日志库", envName)
		}
		common.SysLog("SQL_DSN not set, using SQLite as database")
		infradb.UsingSQLite = true
		return Open(dialect.SQLite, infradb.SQLitePath)
	}
	dbType, err := infradb.ParseDBTypeFromDSN(dsn)
	if err != nil {
		return nil, err
	}
	kind, err := kindFromDBType(dbType)
	if err != nil {
		return nil, err
	}
	switch kind {
	case dialect.PostgreSQL:
		common.SysLog("using PostgreSQL as database")
		if !isLog {
			infradb.UsingPostgreSQL = true
		} else {
			infradb.LogSqlType = infradb.DatabaseTypePostgreSQL
		}
	case dialect.OpenGauss:
		common.SysLog("using openGauss as database")
		logStmtCacheHint("openGauss")
		if !isLog {
			// openGauss 为 PG 兼容内核，方言行为归入 PostgreSQL 家族；
			// 需要区分具体产品处使用 UsingOpenGauss 判断。
			infradb.UsingPostgreSQL = true
			infradb.UsingOpenGauss = true
		} else {
			infradb.LogSqlType = infradb.DatabaseTypeOpenGauss
		}
	case dialect.MySQL:
		common.SysLog("using MySQL as database")
		// DSN 的转换在设置类型标记之前完成：转换出错时标记保持原值，与其余数据库的顺序一致。
		if _, err := mysqlDriverDSN(dsn); err != nil {
			return nil, err
		}
		if !isLog {
			infradb.UsingMySQL = true
		} else {
			infradb.LogSqlType = infradb.DatabaseTypeMySQL
		}
	case dialect.Dameng:
		common.SysLog("using DM (达梦) as database")
		if !isLog {
			infradb.UsingDM = true
		} else {
			infradb.LogSqlType = infradb.DatabaseTypeDM
		}
	case dialect.Kingbase:
		common.SysLog("using KingbaseES (金仓) as database")
		logStmtCacheHint("KingbaseES")
		if !isLog {
			// 金仓 KingbaseES 为 PG 兼容内核，方言行为归入 PostgreSQL 家族；
			// 需要区分具体产品处使用 UsingKingbase 判断。
			infradb.UsingPostgreSQL = true
			infradb.UsingKingbase = true
		} else {
			infradb.LogSqlType = infradb.DatabaseTypeKingbase
		}
	default:
		return nil, fmt.Errorf("未登记的数据库种类: %s", kind)
	}
	return Open(kind, dsn)
}

// logStmtCacheHint 对点查吞吐高度依赖语句缓存的方言（openGauss/金仓）输出
// 一次性配置提示：未显式设置 SQL_PREPARE_STMT 时建议开启，并成对提醒
// SQL_MAX_LIFETIME——默认 60 秒的连接轮换会周期性清空语句缓存（重连还
// 携带 openGauss 私有握手），开启缓存时应同步调大生命周期。
func logStmtCacheHint(product string) {
	if os.Getenv("SQL_PREPARE_STMT") != "" {
		return
	}
	common.SysLog(fmt.Sprintf("提示：%s 点查吞吐对语句缓存敏感（默认关闭时点查约慢 2.7 倍），生产部署建议设置 SQL_PREPARE_STMT=true；开启时建议同步调大 SQL_MAX_LIFETIME（如 1800），避免默认 60 秒连接轮换使语句缓存周期性失效", product))
}

// openSQLite 打开库文件 dsn 上的 SQLite 连接，驱动参数由 NormalizeSQLiteDsn 补齐。
func openSQLite(dsn string) (*gorm.DB, error) {
	sqliteDSN, err := infradb.NormalizeSQLiteDsn(dsn)
	if err != nil {
		return nil, err
	}
	return gorm.Open(sqlite.Open(sqliteDSN), newGormConfig())
}

// openPostgreSQL 按 DSN 打开 PostgreSQL 连接。PreferSimpleProtocol 关闭驱动隐式的
// 预编译语句。
func openPostgreSQL(dsn string) (*gorm.DB, error) {
	return gorm.Open(postgres.New(postgres.Config{
		DSN:                  dsn,
		PreferSimpleProtocol: true, // disables implicit prepared statement usage
	}), newGormConfig())
}

// openMySQL 按 mysql:// 形态的 DSN 打开 MySQL 连接，DSN 经 mysqlDriverDSN 换成驱动的形态。
func openMySQL(dsn string) (*gorm.DB, error) {
	driverDSN, err := mysqlDriverDSN(dsn)
	if err != nil {
		return nil, err
	}
	return gorm.Open(mysql.Open(driverDSN), newGormConfig())
}

// mysqlDriverDSN 把 mysql:// 形态的 DSN 换成驱动的 DSN，连接参数（parseTime、clientFoundRows）由
// NormalizeMySQLDsn 固定。ChooseDB 与 openMySQL 共用它。
func mysqlDriverDSN(dsn string) (string, error) {
	driverDSN, err := infradb.MySQLDsnFromURL(dsn)
	if err != nil {
		return "", err
	}
	return infradb.NormalizeMySQLDsn(driverDSN)
}

// newGormConfig 构建统一的 GORM 配置。
//
// 关键点：默认 logger 的 IgnoreRecordNotFoundError 为 false，会把
// gorm.ErrRecordNotFound 当作 SQL 错误日志打印。在本项目中，按 key/id 查
// token、user、channel 等实体时"记录不存在"是合法的业务路径（无效 key、
// 过期、扫描、缓存回填探测等都会命中），不应该污染运行日志。
//
// 这里显式打开 IgnoreRecordNotFoundError，仅屏蔽 not-found 类日志，
// 慢查询和真正的 SQL 错误仍会正常输出。
func newGormConfig() *gorm.Config {
	logLevel := gormlogger.Warn
	if common.DebugEnabled {
		logLevel = gormlogger.Info
	}
	return &gorm.Config{
		// Prepared statement caching improves hot SQL paths but retains driver and
		// GORM statement state while idle. Keep it opt-in for small deployments.
		PrepareStmt: common.GetEnvOrDefaultBool("SQL_PREPARE_STMT", false),
		Logger: gormlogger.New(
			log.New(gin.DefaultWriter, "\n", log.LstdFlags),
			gormlogger.Config{
				SlowThreshold:             200 * time.Millisecond,
				LogLevel:                  logLevel,
				IgnoreRecordNotFoundError: true,
				Colorful:                  true,
			},
		),
	}
}
