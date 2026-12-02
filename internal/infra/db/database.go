package db

import "os"

const (
	DatabaseTypeMySQL      = "mysql"
	DatabaseTypeSQLite     = "sqlite"
	DatabaseTypePostgreSQL = "postgres"
	DatabaseTypeOpenGauss  = "opengauss"
	DatabaseTypeDM         = "dm"
	DatabaseTypeKingbase   = "kingbase"
)

var UsingSQLite = false
var UsingPostgreSQL = false
var UsingOpenGauss = false
var UsingDM = false
var UsingKingbase = false
var LogSqlType = DatabaseTypeSQLite // Default to SQLite for logging SQL queries
var UsingMySQL = false
var UsingClickHouse = false

// SQLitePath 是主库为 SQLite 时的库文件路径，可带 ? 之后的驱动参数，由 SQLITE_PATH
// 覆盖；打开连接时经 NormalizeSQLiteDsn 补齐连接参数。
var SQLitePath = "one-api.db"

// IntegerDivisionTruncates 报告当前主库的整数除法是否向零截断。
// PostgreSQL/SQLite/DM 截断（DM8 原生模式实测 7/2=3、-7/2=-3，向零截断）；
// MySQL、openGauss、金仓 KingbaseES 的整数除法返回非截断小数，依赖整除
// 截断语义的 SQL（如用量排行时间分桶）必须改用 FLOOR 显式截断。接入新库
// 时在此集中登记，消费点只读本谓词。
func IntegerDivisionTruncates() bool {
	return !UsingMySQL && !UsingOpenGauss && !UsingKingbase
}

// LogDBIntegerDivisionTruncates 报告日志库（LOG_DB）的整数除法是否向零截断。
// LOG_SQL_DSN 为空时日志库与主库同库，语义随主库；否则按 LogSqlType 判定，
// 口径与 IntegerDivisionTruncates 一致（MySQL/openGauss/金仓不截断）。
// 接入新库时与 IntegerDivisionTruncates 在此集中登记，消费点只读本谓词。
func LogDBIntegerDivisionTruncates() bool {
	if os.Getenv("LOG_SQL_DSN") == "" {
		return IntegerDivisionTruncates()
	}
	switch LogSqlType {
	case DatabaseTypeMySQL, DatabaseTypeOpenGauss, DatabaseTypeKingbase:
		return false
	}
	return true
}
