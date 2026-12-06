package dbstore

import (
	"errors"
	"fmt"
	"testing"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	"github.com/go-sql-driver/mysql"
	dm8 "github.com/godoes/gorm-dameng/dm8"
	"github.com/godoes/gorm-kingbase/gokb"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// TestIsUniqueViolation 按五个数据库的驱动错误类型与错误码判定唯一键冲突，其它错误
// 一律不是唯一键冲突。SQLite 的驱动错误只能由真实的数据库返回，见 TestLiveIsUniqueViolation。
func TestIsUniqueViolation(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"PostgreSQL 唯一键冲突", &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint"}, true},
		{"openGauss 唯一键冲突", &ogpq.Error{Code: "23505", Message: "duplicate key value violates unique constraint"}, true},
		{"金仓唯一键冲突", &gokb.Error{Code: "23505", Message: "duplicate key value violates unique constraint"}, true},
		{"达梦唯一键冲突", &dm8.DmError{ErrCode: -6602}, true},
		{"MySQL 唯一键冲突", &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}, true},
		{"被包裹的唯一键冲突", fmt.Errorf("写入指标桶失败: %w", &pgconn.PgError{Code: "23505"}), true},
		{"被包裹的 MySQL 唯一键冲突", fmt.Errorf("写入指标桶失败: %w", &mysql.MySQLError{Number: 1062}), true},
		{"被包裹的达梦唯一键冲突", fmt.Errorf("写入指标桶失败: %w", &dm8.DmError{ErrCode: -6602}), true},
		{"nil", nil, false},
		{"普通错误", errors.New("boom"), false},
		{"记录不存在", gorm.ErrRecordNotFound, false},
		{"PostgreSQL 非空约束冲突", &pgconn.PgError{Code: "23502"}, false},
		{"PostgreSQL 表不存在", &pgconn.PgError{Code: "42P01"}, false},
		{"PostgreSQL 外键约束冲突", &pgconn.PgError{Code: "23503"}, false},
		{"PostgreSQL 检查约束冲突", &pgconn.PgError{Code: "23514"}, false},
		{"PostgreSQL 序列化失败", &pgconn.PgError{Code: "40001"}, false},
		{"PostgreSQL 死锁", &pgconn.PgError{Code: "40P01"}, false},
		{"openGauss 非空约束冲突", &ogpq.Error{Code: "23502"}, false},
		{"金仓外键约束冲突", &gokb.Error{Code: "23503"}, false},
		{"MySQL 列不能为空", &mysql.MySQLError{Number: 1048}, false},
		{"MySQL 表不存在", &mysql.MySQLError{Number: 1146}, false},
		{"MySQL 死锁", &mysql.MySQLError{Number: 1213}, false},
		{"MySQL 锁等待超时", &mysql.MySQLError{Number: 1205}, false},
		{"MySQL 外键约束冲突", &mysql.MySQLError{Number: 1452}, false},
		{"MySQL 检查约束冲突", &mysql.MySQLError{Number: 3819}, false},
		{"达梦其它错误", &dm8.DmError{ErrCode: -6169}, false},
		{"达梦非空约束冲突", &dm8.DmError{ErrCode: -6609}, false},
		{"达梦表不存在", &dm8.DmError{ErrCode: -2106}, false},
	}
	for _, c := range cases {
		if got := IsUniqueViolation(c.err); got != c.want {
			t.Errorf("%s: IsUniqueViolation = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestIsLockWaitTimeout 按数据库种类与驱动的错误码判定「等锁达到上限」，其它错误一律不是。SQLite 的
// 驱动错误只能由真实的数据库返回，见 schema 包的真实库用例。
func TestIsLockWaitTimeout(t *testing.T) {
	cases := []struct {
		name string
		kind dialect.Kind
		err  error
		want bool
	}{
		{"PostgreSQL lock_timeout 到期", dialect.PostgreSQL, &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"}, true},
		{"金仓 lock_timeout 到期", dialect.Kingbase, &gokb.Error{Code: "55P03", Message: "由于锁超时取消语句"}, true},
		{"金仓上 pgx 类型的错误", dialect.Kingbase, &pgconn.PgError{Code: "55P03"}, true},
		{"openGauss statement_timeout 到期", dialect.OpenGauss, &ogpq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}, true},
		{"openGauss 等行锁到期", dialect.OpenGauss, &ogpq.Error{Code: "YY003", Message: "lock wait timeout"}, true},
		{"被包裹的 openGauss 等行锁到期", dialect.OpenGauss, fmt.Errorf("执行失败: %w", &ogpq.Error{Code: "YY003"}), true},
		{"MySQL 等锁到期", dialect.MySQL, &mysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}, true},
		{"达梦锁超时", dialect.Dameng, &dm8.DmError{ErrCode: -6407}, true},
		{"被包裹的 PostgreSQL 等锁到期", dialect.PostgreSQL, fmt.Errorf("执行main 轨道的版本 2 失败: %w", &pgconn.PgError{Code: "55P03"}), true},
		{"被包裹的 MySQL 等锁到期", dialect.MySQL, fmt.Errorf("执行失败: %w", &mysql.MySQLError{Number: 1205}), true},
		{"被包裹的达梦锁超时", dialect.Dameng, fmt.Errorf("执行失败: %w", &dm8.DmError{ErrCode: -6407}), true},
		{"nil", dialect.PostgreSQL, nil, false},
		{"普通错误", dialect.PostgreSQL, errors.New("boom"), false},
		{"记录不存在", dialect.MySQL, gorm.ErrRecordNotFound, false},
		{"PostgreSQL 上被取消的语句不算等锁到期", dialect.PostgreSQL, &pgconn.PgError{Code: "57014"}, false},
		{"openGauss 上的 55P03 不算等锁到期", dialect.OpenGauss, &ogpq.Error{Code: "55P03"}, false},
		{"PostgreSQL 上的 YY003 不算等锁到期", dialect.PostgreSQL, &pgconn.PgError{Code: "YY003"}, false},
		{"PostgreSQL 死锁", dialect.PostgreSQL, &pgconn.PgError{Code: "40P01"}, false},
		{"MySQL 死锁", dialect.MySQL, &mysql.MySQLError{Number: 1213}, false},
		{"MySQL 唯一键冲突", dialect.MySQL, &mysql.MySQLError{Number: 1062}, false},
		{"达梦非空约束冲突", dialect.Dameng, &dm8.DmError{ErrCode: -6609}, false},
		{"错误码对但数据库种类不对", dialect.MySQL, &pgconn.PgError{Code: "55P03"}, false},
		{"不是六种数据库之一", dialect.Kind("oracle"), &pgconn.PgError{Code: "55P03"}, false},
	}
	for _, c := range cases {
		if got := IsLockWaitTimeout(c.kind, c.err); got != c.want {
			t.Errorf("%s: IsLockWaitTimeout = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestIsRowLockWaitTimeout 只有 openGauss 上等行锁到达实例参数 update_lockwait_timeout 上限的错误（SQLSTATE YY003）
// 算等行锁到期：语句时限到期的 57014、别的数据库上同码的错误、被包装过的 YY003 各按此判定。
func TestIsRowLockWaitTimeout(t *testing.T) {
	rowLock := &ogpq.Error{Code: "YY003", Message: "lock wait timeout"}
	cases := []struct {
		name string
		kind dialect.Kind
		err  error
		want bool
	}{
		{"openGauss 等行锁到期", dialect.OpenGauss, rowLock, true},
		{"被包装的 openGauss 等行锁到期", dialect.OpenGauss, fmt.Errorf("执行失败: %w", rowLock), true},
		{"openGauss 语句时限到期", dialect.OpenGauss, &ogpq.Error{Code: "57014"}, false},
		{"PostgreSQL 上的同码错误", dialect.PostgreSQL, &pgconn.PgError{Code: "YY003"}, false},
		{"MySQL 等锁到期", dialect.MySQL, &mysql.MySQLError{Number: 1205}, false},
		{"没有错误", dialect.OpenGauss, nil, false},
	}
	for _, c := range cases {
		if got := IsRowLockWaitTimeout(c.kind, c.err); got != c.want {
			t.Errorf("%s: IsRowLockWaitTimeout = %v, want %v", c.name, got, c.want)
		}
	}
}
