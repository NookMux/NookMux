package dbstore

import (
	"errors"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	"github.com/NookMux/NookMux/internal/store/dialect"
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

// 六个数据库在「等锁的语句等到上限」时给出的错误标识。
const (
	// SQLSTATE 55P03（lock_not_available）：PostgreSQL、金仓的 lock_timeout 到期。
	sqlStateLockTimeout = "55P03"
	// SQLSTATE 57014（query_canceled）：openGauss 没有 lock_timeout，等表锁与语句的时限由 statement_timeout 承担。
	sqlStateStatementTimeout = "57014"
	// SQLSTATE YY003：openGauss 上等行锁到达实例参数 update_lockwait_timeout 的上限。
	sqlStateOpenGaussRowLockTimeout = "YY003"
	// MySQL 的 ER_LOCK_WAIT_TIMEOUT：等元数据锁与等行锁到期是同一个错误码。
	mysqlErrLockWaitTimeout = 1205
	// 达梦的「锁超时」：DDL 等锁的 DDL_WAIT_TIME 与显式带等待秒数的锁请求到期都是它。
	dmErrLockTimeout = -6407
)

// IsRowLockWaitTimeout 判断 err 是否为 openGauss 上等行锁到达实例参数 update_lockwait_timeout 上限的错误
// （SQLSTATE YY003）。它属于 IsLockWaitTimeout 判定的等锁到期，上限的来源不同：等行锁的上限是实例参数，
// 不是连接上的 statement_timeout。kind 不是 openGauss、err 为 nil 或其它任何错误都返回 false。
func IsRowLockWaitTimeout(kind dialect.Kind, err error) bool {
	if kind != dialect.OpenGauss {
		return false
	}
	var ogErr *ogpq.Error
	return errors.As(err, &ogErr) && ogErr.Code == sqlStateOpenGaussRowLockTimeout
}

// IsLockWaitTimeout 判断 err 是否为数据库取消了一条「等锁达到上限」的语句，上限的来源按 kind 区分：
// PostgreSQL、金仓是 lock_timeout；openGauss 没有 lock_timeout，等表锁的上限是 statement_timeout，等行锁的上限是
// 实例参数 update_lockwait_timeout；
// MySQL 是 lock_wait_timeout 与 innodb_lock_wait_timeout；达梦是只管 DDL 的 DDL_WAIT_TIME；SQLite 是
// busy_timeout 到期时的 SQLITE_BUSY 与 SQLITE_LOCKED。
//
// 按驱动错误类型携带的错误码判定，被 %w 包裹过的错误同样能判定；kind 不是六种数据库之一、err 为 nil
// 或其它任何错误都返回 false。PostgreSQL 与金仓上的 57014 不算等锁到期：这两个库的等锁上限由 lock_timeout
// 承担，57014 在它们上表示语句被取消。
func IsLockWaitTimeout(kind dialect.Kind, err error) bool {
	switch kind {
	case dialect.SQLite:
		var liteErr *gosqlite.Error
		if errors.As(err, &liteErr) {
			switch liteErr.Code() {
			case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
				return true
			}
		}
	case dialect.MySQL:
		var myErr *mysql.MySQLError
		if errors.As(err, &myErr) {
			return myErr.Number == mysqlErrLockWaitTimeout
		}
	case dialect.Dameng:
		var dmErr *dm8.DmError
		if errors.As(err, &dmErr) {
			return dmErr.ErrCode == dmErrLockTimeout
		}
	case dialect.OpenGauss:
		var ogErr *ogpq.Error
		if errors.As(err, &ogErr) {
			return ogErr.Code == sqlStateStatementTimeout || ogErr.Code == sqlStateOpenGaussRowLockTimeout
		}
	case dialect.PostgreSQL, dialect.Kingbase:
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return pgErr.Code == sqlStateLockTimeout
		}
		var kbErr *gokb.Error
		if errors.As(err, &kbErr) {
			return kbErr.Code == sqlStateLockTimeout
		}
	}
	return false
}
