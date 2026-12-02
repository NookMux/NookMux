package dbstore

import (
	"errors"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	gosqlite "github.com/glebarez/go-sqlite"
	"github.com/go-sql-driver/mysql"
	dm8 "github.com/godoes/gorm-dameng/dm8"
	"github.com/godoes/gorm-kingbase/gokb"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	// ErrNotFound 表示按条件没有查到记录，等同 GORM 的 ErrRecordNotFound。存储层查不到时
	// 返回它，调用方用 errors.Is 判定「确实没有」，与查询出错的其它错误区分开。
	ErrNotFound = gorm.ErrRecordNotFound
	// ErrMissingWhereClause 表示没有条件的更新或删除被拒绝，等同 GORM 的 ErrMissingWhereClause。
	ErrMissingWhereClause   = gorm.ErrMissingWhereClause
	ErrDatabase             = errors.New("database error")
	ErrInvalidCredentials   = errors.New("invalid credentials")
	ErrUserEmptyCredentials = errors.New("empty credentials")
	ErrTokenNotProvided     = errors.New("token not provided")
	ErrTokenInvalid         = errors.New("token invalid")
	// ErrUpsertIncomplete 表示达梦上一批按键写入重做 3 次后语句报告的受影响行数仍不足，这一批没有写全。
	// 它和死锁一样按冲突处理：调用方结束当前事务，自行决定是否重试整个事务。
	ErrUpsertIncomplete = errors.New("upsert: 重做 3 次后落库行数仍不足")
	// ErrInsertIgnoreIncomplete 表示一批只插入的行里仍有 key 不在表里：达梦上重做 3 次后仍如此，或者
	// MySQL 与 openGauss 把撞到 Key 以外唯一键的行静默跳过了。处理方式同 ErrUpsertIncomplete。
	// 遇到撞到 Key 以外唯一键的行时，其余四个数据库返回驱动的唯一键冲突错误。
	ErrInsertIgnoreIncomplete = errors.New("insert ignore: 重做 3 次后仍有 key 的行不在表里")
)

// 六个数据库因唯一约束（含主键）被违反而拒绝写入时，驱动错误里的错误码。
const (
	// SQLSTATE 23505（unique_violation），PostgreSQL、openGauss、金仓共用。
	sqlStateUniqueViolation = "23505"
	// MySQL 的 ER_DUP_ENTRY，唯一键与主键重复是同一个错误码。
	mysqlErrDuplicateEntry = 1062
	// 达梦的「违反表唯一性约束条件」，唯一索引与主键重复是同一个错误码。
	dmErrUniqueViolation = -6602
)

// IsUniqueViolation 判断 err 是否为数据库因唯一约束（含主键）被违反而拒绝写入。
// 六个数据库返回的驱动错误类型各不相同，这里按 errors.As 识别它们携带的错误码，
// 被 %w 包裹过的错误同样能判定；nil 与其它任何错误都返回 false。
// 调用方据此在写入撞唯一键时改走另一条路径，其它数据库错误不得按唯一键冲突处理。
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == sqlStateUniqueViolation
	}

	var ogErr *ogpq.Error
	if errors.As(err, &ogErr) {
		return ogErr.Code == sqlStateUniqueViolation
	}

	var kbErr *gokb.Error
	if errors.As(err, &kbErr) {
		return kbErr.Code == sqlStateUniqueViolation
	}

	var dmErr *dm8.DmError
	if errors.As(err, &dmErr) {
		return dmErr.ErrCode == dmErrUniqueViolation
	}

	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		return myErr.Number == mysqlErrDuplicateEntry
	}

	var liteErr *gosqlite.Error
	if errors.As(err, &liteErr) {
		switch liteErr.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return true
		}
	}
	return false
}
