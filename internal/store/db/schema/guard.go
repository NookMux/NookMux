package dbschema

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"text/template"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// rowQueryer 是能执行一条只返回单个值的查询的对象：执行迁移语句的连接或它上面的事务。
type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// queryer 是能查询的对象：执行迁移语句的连接或它上面的事务。
type queryer interface {
	rowQueryer
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// execer 是能在一条连接或事务上执行语句的对象：执行迁移语句的连接或它上面的事务。
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// guardQueries 在一条固定的连接（或事务）上求值四个守卫函数。按当前库或当前模式过滤：PostgreSQL 系查
// information_schema、pg_indexes 与系统目录，MySQL 查 information_schema 且 table_schema = DATABASE()，
// 达梦查 ALL_* 视图并限定 OWNER 为当前模式，名字按不区分大小写比较（不带引号的名字在大小写敏感的实例上
// 存成大写），SQLite 查 sqlite_master 与 pragma_table_info、pragma_index_list。
type guardQueries struct {
	kind dialect.Kind
	q    rowQueryer
	// ctx 是本次迁移的上下文：迁移锁丢失时它被取消，正在执行的守卫查询随之停止。
	ctx context.Context
	// schema 是达梦连接的当前模式名，其余数据库上为空。
	schema string
}

// isPostgresFamily 报告 kind 是否属于 PostgreSQL 方言家族（PostgreSQL、openGauss、金仓）。
func isPostgresFamily(kind dialect.Kind) bool {
	d, err := dialect.For(kind)
	return err == nil && d.Family() == dialect.FamilyPostgreSQL
}

// placeholders 给出 kind 这个数据库上 n 个绑定参数占位符，用 separator 连接。
func placeholders(kind dialect.Kind, n int, separator string) string {
	parts := make([]string, n)
	for i := range parts {
		if isPostgresFamily(kind) {
			parts[i] = "$" + fmt.Sprint(i+1)
		} else {
			parts[i] = "?"
		}
	}
	return strings.Join(parts, separator)
}

// exists 执行一条存在性查询，查到一行即返回 true，没有行返回 false。
func (g *guardQueries) exists(what string, query string, args ...any) (bool, error) {
	var one int
	err := g.q.QueryRowContext(g.ctx, query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查询%s失败: %w", what, err)
	}
	return true, nil
}

// HasTable 报告当前库（达梦上是当前模式）里有没有名为 table 的表。只认基表，视图不算。
func (g *guardQueries) HasTable(table string) (bool, error) {
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT 1 FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = " + placeholders(g.kind, 1, "") + " AND table_type = 'BASE TABLE'"
		args = []any{table}
	case g.kind == dialect.MySQL:
		query = "SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ? AND table_type = 'BASE TABLE'"
		args = []any{table}
	case g.kind == dialect.Dameng:
		query = "SELECT 1 FROM all_tables WHERE owner = ? AND upper(table_name) = upper(?)"
		args = []any{g.schema, table}
	case g.kind == dialect.SQLite:
		query = "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ? COLLATE NOCASE"
		args = []any{table}
	default:
		return false, fmt.Errorf("不支持的数据库种类 %q", string(g.kind))
	}
	return g.exists("表 "+table+" 是否存在", query, args...)
}

// HasColumn 报告表 table 里有没有名为 column 的列。表或列不存在时返回 false，不报错。列名按整个名字
// 比较：表里另有以 column 结尾的列不算。
func (g *guardQueries) HasColumn(table, column string) (bool, error) {
	what := "表 " + table + " 的列 " + column + " 是否存在"
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = " + placeholders(g.kind, 2, " AND column_name = ")
		args = []any{table, column}
	case g.kind == dialect.MySQL:
		query = "SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?"
		args = []any{table, column}
	case g.kind == dialect.Dameng:
		query = "SELECT 1 FROM all_tab_columns WHERE owner = ? AND upper(table_name) = upper(?) AND upper(column_name) = upper(?)"
		args = []any{g.schema, table, column}
	case g.kind == dialect.SQLite:
		query = "SELECT 1 FROM pragma_table_info(?) WHERE name = ? COLLATE NOCASE"
		args = []any{table, column}
	default:
		return false, fmt.Errorf("不支持的数据库种类 %q", string(g.kind))
	}
	return g.exists(what, query, args...)
}

// HasIndex 报告表 table 上有没有名为 index 的索引。
func (g *guardQueries) HasIndex(table, index string) (bool, error) {
	what := "表 " + table + " 的索引 " + index + " 是否存在"
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND tablename = " + placeholders(g.kind, 2, " AND indexname = ")
		args = []any{table, index}
	case g.kind == dialect.MySQL:
		query = "SELECT 1 FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ? LIMIT 1"
		args = []any{table, index}
	case g.kind == dialect.Dameng:
		query = "SELECT 1 FROM all_indexes WHERE owner = ? AND upper(table_name) = upper(?) AND upper(index_name) = upper(?)"
		args = []any{g.schema, table, index}
	case g.kind == dialect.SQLite:
		query = "SELECT 1 FROM pragma_index_list(?) WHERE name = ? COLLATE NOCASE"
		args = []any{table, index}
	default:
		return false, fmt.Errorf("不支持的数据库种类 %q", string(g.kind))
	}
	return g.exists(what, query, args...)
}

// columnType 返回表 table 里列 column 的类型名，一律小写：MySQL 是 information_schema 的 column_type
// （如 varchar(64)、int、tinyint(1)）；PostgreSQL 系是系统目录 format_type 的结果（如 character varying(64)、
// integer、text）；达梦是 ALL_TAB_COLUMNS 的 data_type，字符类型带字符长度、DECIMAL 带精度与小数位
// （如 varchar(64)、decimal(10,2)）；SQLite 是建表时声明的类型原文。表或列不存在时返回空串。
func (g *guardQueries) columnType(table, column string) (string, error) {
	what := "表 " + table + " 的列 " + column + " 的类型"
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a" +
			" JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace" +
			" WHERE n.nspname = current_schema() AND c.relname = " + placeholders(g.kind, 2, " AND a.attname = ") +
			" AND a.attnum > 0 AND NOT a.attisdropped"
		args = []any{table, column}
	case g.kind == dialect.MySQL:
		query = "SELECT column_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?"
		args = []any{table, column}
	case g.kind == dialect.Dameng:
		return g.damengColumnType(table, column)
	case g.kind == dialect.SQLite:
		query = "SELECT lower(type) FROM pragma_table_info(?) WHERE name = ? COLLATE NOCASE"
		args = []any{table, column}
	default:
		return "", fmt.Errorf("不支持的数据库种类 %q", string(g.kind))
	}
	var name sql.NullString
	err := g.q.QueryRowContext(g.ctx, query, args...).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询%s失败: %w", what, err)
	}
	return strings.ToLower(name.String), nil
}

// damengColumnType 读出达梦上一列的 data_type、字符长度、精度与小数位，拼出类型名。
func (g *guardQueries) damengColumnType(table, column string) (string, error) {
	var (
		dataType   sql.NullString
		charLength sql.Null[int64]
		precision  sql.Null[int64]
		scale      sql.Null[int64]
	)
	err := g.q.QueryRowContext(g.ctx,
		"SELECT data_type, char_length, data_precision, data_scale FROM all_tab_columns WHERE owner = ? AND upper(table_name) = upper(?) AND upper(column_name) = upper(?)",
		g.schema, table, column).Scan(&dataType, &charLength, &precision, &scale)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询表 %s 的列 %s 的类型失败: %w", table, column, err)
	}
	name := dataType.String
	switch dataType.String {
	case "CHAR", "VARCHAR":
		if charLength.Valid {
			name += "(" + fmt.Sprint(charLength.V) + ")"
		}
	case "DECIMAL", "NUMERIC", "NUMBER":
		if precision.Valid {
			name += "(" + fmt.Sprint(precision.V)
			if scale.Valid {
				name += "," + fmt.Sprint(scale.V)
			}
			name += ")"
		}
	}
	return strings.ToLower(name), nil
}

// parseGuardFuncs 返回解析模板时登记的守卫函数：解析只要求函数名存在，取值在执行时由 funcs 给出。
func parseGuardFuncs() template.FuncMap {
	return template.FuncMap{
		"hasTable":   func(string) bool { return false },
		"hasColumn":  func(string, string) bool { return false },
		"hasIndex":   func(string, string) bool { return false },
		"columnType": func(string, string) string { return "" },
	}
}

// funcs 返回模板执行时的守卫函数表，四个函数都在本对象的连接上求值。
func (g *guardQueries) funcs() template.FuncMap {
	return template.FuncMap{
		"hasTable":   g.HasTable,
		"hasColumn":  g.HasColumn,
		"hasIndex":   g.HasIndex,
		"columnType": g.columnType,
	}
}
