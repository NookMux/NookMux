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
