package db

const (
	DatabaseTypeMySQL      = "mysql"
	DatabaseTypeSQLite     = "sqlite"
	DatabaseTypePostgreSQL = "postgres"
	DatabaseTypeOpenGauss  = "opengauss"
	DatabaseTypeDM         = "dm"
	DatabaseTypeKingbase   = "kingbase"
)

// SQLitePath 是主库为 SQLite 时的库文件路径，可带 ? 之后的驱动参数，由 SQLITE_PATH
// 覆盖；打开连接时经 NormalizeSQLiteDsn 补齐连接参数。
var SQLitePath = "one-api.db"
