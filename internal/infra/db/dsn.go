package db

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// ParseDBTypeFromDSN 按 DSN 前缀识别数据库类型，供主库/日志库初始化与
// 数据库迁移链路共用。
//
// 仅接受 URL 形式的 DSN：postgres://（含官方别名 postgresql://）、
// opengauss://（openGauss 官方 connector 原生支持的 URL scheme）、mysql://
// 与 dm://（达梦官方 Go 驱动原生支持的 URL scheme）、kingbase://（金仓
// Gokb 驱动原生支持的 URL scheme），其余前缀一律报错，
// 不按 "非 postgres 即 MySQL" 兜底猜测；SQLite 不通过 DSN 前缀表达，
// 由调用方在 DSN 为空时启用。
func ParseDBTypeFromDSN(dsn string) (string, error) {
	dsn = strings.TrimSpace(dsn)
	switch {
	case dsn == "":
		return "", errors.New("DSN 不能为空")
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		return DatabaseTypePostgreSQL, nil
	case strings.HasPrefix(dsn, "opengauss://"):
		return DatabaseTypeOpenGauss, nil
	case strings.HasPrefix(dsn, "mysql://"):
		return DatabaseTypeMySQL, nil
	case strings.HasPrefix(dsn, "dm://"):
		return DatabaseTypeDM, nil
	case strings.HasPrefix(dsn, "kingbase://"):
		return DatabaseTypeKingbase, nil
	default:
		return "", errors.New("无法识别的 DSN：仅支持 postgres://、postgresql://、opengauss://、mysql://、dm:// 与 kingbase:// 前缀")
	}
}

// MySQLDsnFromURL 将 mysql:// URL 形式的 DSN 转换为 go-sql-driver/mysql
// 识别的标准 DSN 格式：
//
//	mysql://user:password@host:3306/dbname?charset=utf8mb4
//	-> user:password@tcp(host:3306)/dbname?charset=utf8mb4
//
// userinfo 按解码后的字面值拼接：用户名不得包含 ':' 或 '@'、口令不得包含
// '@'，这些字符在驱动的 user:pass@tcp(...) 结构中无法表达，直接报错而非
// 产生错误连接。转换结果交给 NormalizeMySQLDsn 固定连接参数。
func MySQLDsnFromURL(dsnURL string) (string, error) {
	u, err := url.Parse(dsnURL)
	if err != nil {
		return "", fmt.Errorf("MySQL DSN 解析失败: %v", err)
	}
	if u.User == nil {
		return "", errors.New("MySQL DSN 缺少用户名，正确格式为 mysql://user:password@host:3306/dbname")
	}
	username := u.User.Username()
	password, hasPassword := u.User.Password()
	if strings.ContainsAny(username, ":@") {
		return "", errors.New("MySQL DSN 用户名包含非法字符 ':' 或 '@'")
	}
	if strings.Contains(password, "@") {
		return "", errors.New("MySQL DSN 口令包含非法字符 '@'，无法转换为驱动 DSN")
	}
	if u.Host == "" {
		return "", errors.New("MySQL DSN 缺少主机地址，正确格式为 mysql://user:password@host:3306/dbname")
	}
	authPart := username
	if hasPassword {
		authPart += ":" + password
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if dbName == "" {
		return "", errors.New("MySQL DSN 缺少数据库名，正确格式为 mysql://user:password@host:3306/dbname")
	}
	if strings.Contains(dbName, "/") {
		return "", errors.New("MySQL DSN 数据库名不能包含 '/'")
	}
	dsn := fmt.Sprintf("%s@tcp(%s)/%s", authPart, u.Host, dbName)
	if u.RawQuery != "" {
		dsn += "?" + u.RawQuery
	}
	return dsn, nil
}

// NormalizeMySQLDsn 固定驱动 DSN 的两项连接参数，DSN 里已有的同名取值被覆盖：
//
//   - parseTime=true：把时间列扫描成 time.Time 需要；
//   - clientFoundRows=true：UPDATE 的 RowsAffected 是条件命中的行数，与其余五库
//     一致。调用方据 0 判定「条件未命中」，新值与原值相同的更新同样算命中。
//
// DSN 的解析与拼装都交给驱动（ParseDSN / FormatDSN）。
func NormalizeMySQLDsn(dsn string) (string, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("MySQL DSN 解析失败: %v", err)
	}
	cfg.ParseTime = true
	cfg.ClientFoundRows = true
	return cfg.FormatDSN(), nil
}

// maskedDsnPassword 是驱动 DSN 里的口令被遮蔽后写回的占位文本。
const maskedDsnPassword = "***"

// MaskMySQLDsnPassword 把 go-sql-driver 形态 MySQL DSN 里的口令换成 ***，用户名、地址、库名
// 与连接参数保持原样，供审计与日志输出连接串时使用。DSN 无法按驱动语义解析、或其中没有口令时
// 原样返回。
func MaskMySQLDsnPassword(dsn string) string {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil || cfg.Passwd == "" {
		return dsn
	}
	cfg.Passwd = maskedDsnPassword
	return cfg.FormatDSN()
}

// SQLite 驱动 DSN 的连接参数，含义见 NormalizeSQLiteDsn。
const (
	sqliteBusyTimeoutMs = 30000
	sqliteTxLock        = "immediate"
)

// NormalizeSQLiteDsn 为 SQLite 驱动 DSN 补上连接参数。驱动 DSN 是库文件路径，
// 之后的查询串是驱动参数：
//
//   - _pragma=busy_timeout(30000)：取锁时的忙等上限。驱动只认 _pragma 写法，
//     自带的默认值是 5000 毫秒；
//   - _txlock=immediate：事务在 BEGIN 时就取写锁。读后写事务若等到第一条写语句
//     才取写锁，与另一个同样持着读锁的事务相遇时不经忙等直接报 database is
//     locked；写锁在 BEGIN 时取得，后来者走忙等，依次执行。
//
// 默认值写在查询串最前面，查询串里原有的驱动参数原样保留在后面。驱动按出现
// 顺序执行 _pragma，后面的同名 pragma 覆盖前面的，SQLITE_PATH 里显式配置的
// busy_timeout 得以生效；_txlock 驱动只取第一个值，SQLITE_PATH 里的 _txlock
// 不改变事务模式。
//
// 查询串带非空的 _time_format 时返回错误：驱动读到它就结束参数处理，不再读取
// _txlock，事务无法在 BEGIN 时取写锁。
func NormalizeSQLiteDsn(dsn string) (string, error) {
	defaults := fmt.Sprintf("_pragma=busy_timeout(%d)&_txlock=%s", sqliteBusyTimeoutMs, sqliteTxLock)
	index := strings.IndexByte(dsn, '?')
	if index < 0 {
		return dsn + "?" + defaults, nil
	}
	query, err := url.ParseQuery(dsn[index+1:])
	if err != nil {
		return "", fmt.Errorf("SQLite DSN 的查询串解析失败: %v", err)
	}
	if query.Get("_time_format") != "" {
		return "", errors.New("SQLite DSN 不支持 _time_format：驱动读取它之后不再读取 _txlock，事务无法在 BEGIN 时取写锁")
	}
	if index == len(dsn)-1 {
		return dsn + defaults, nil
	}
	return dsn[:index+1] + defaults + "&" + dsn[index+1:], nil
}
