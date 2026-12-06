package dbschema

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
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

// guardQueries 在一条固定的连接（或事务）上求值十个守卫函数。按当前库或当前模式过滤：PostgreSQL 系查
// information_schema、pg_indexes 与系统目录，MySQL 查 information_schema 且 table_schema = DATABASE()，
// 达梦查 ALL_* 视图并限定 OWNER 为当前模式，SQLite 查 sqlite_master 与 pragma_table_info、pragma_index_list。
// 语句里出现的表名、列名、索引名与约束名都经绑定参数传入，比较时按原样精确比较：SQLite 例外，它的标识符
// 不区分大小写，按 NOCASE 比较；达梦的表名、列名、索引名与约束名按小写原样比较，属主按字典视图里的写法
// （大写的模式名）比较，字典视图与它们的列名不带引号。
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

// placeholders 给出 kind 这个数据库上 n 个绑定参数占位符，用 separator 连接，序号从 1 起。
func placeholders(kind dialect.Kind, n int, separator string) string {
	return numberedPlaceholders(kind, 1, n, separator)
}

// numberedPlaceholders 给出 kind 这个数据库上 n 个绑定参数占位符，用 separator 连接，序号从 start 起。
func numberedPlaceholders(kind dialect.Kind, start, n int, separator string) string {
	parts := make([]string, n)
	for i := range parts {
		if isPostgresFamily(kind) {
			parts[i] = "$" + fmt.Sprint(start+i)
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
		query = "SELECT 1 FROM all_tables WHERE owner = ? AND table_name = ?"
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
		query = "SELECT 1 FROM all_tab_columns WHERE owner = ? AND table_name = ? AND column_name = ?"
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
		query = "SELECT 1 FROM all_indexes WHERE owner = ? AND table_name = ? AND index_name = ?"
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
		"SELECT data_type, char_length, data_precision, data_scale FROM all_tab_columns WHERE owner = ? AND table_name = ? AND column_name = ?",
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

// HasConstraint 报告表 table 上有没有名为 name 的约束（主键、唯一、检查、外键）。表或约束不存在时返回 false，
// 不报错。
func (g *guardQueries) HasConstraint(table, name string) (bool, error) {
	what := "表 " + table + " 的约束 " + name + " 是否存在"
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT 1 FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace" +
			" WHERE n.nspname = current_schema() AND c.relname = " + placeholders(g.kind, 2, " AND con.conname = ")
		args = []any{table, name}
	case g.kind == dialect.MySQL:
		// 检查约束与外键都在 information_schema.table_constraints 里；唯一约束与检查约束可以同名，只取一行。
		query = "SELECT 1 FROM information_schema.table_constraints WHERE table_schema = DATABASE() AND table_name = ? AND constraint_name = ? LIMIT 1"
		args = []any{table, name}
	case g.kind == dialect.Dameng:
		query = "SELECT 1 FROM all_constraints WHERE owner = ? AND table_name = ? AND constraint_name = ?"
		args = []any{g.schema, table, name}
	default:
		return false, fmt.Errorf("守卫函数 hasConstraint 不能在 %s 上求值", g.kind)
	}
	return g.exists(what, query, args...)
}

// columnAttribute 读出表 table 里列 column 的可空性与默认值。表或列不存在时 found 为 false。nullable 是列是否允许
// 为空；def 是数据字典里默认值的原文，没有默认值时 Valid 为 false。
func (g *guardQueries) columnAttribute(table, column string) (found, nullable bool, def sql.NullString, err error) {
	what := "表 " + table + " 的列 " + column + " 的可空性与默认值"
	query := ""
	var args []any
	// nullableValue 是所取的这一列表示「允许为空」的取值：三个网络数据库的字典里是 YES 或 Y，SQLite 的 pragma_table_info
	// 取的是 notnull，允许为空的列是 0。
	nullableValue := ""
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT is_nullable, column_default FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = " + placeholders(g.kind, 2, " AND column_name = ")
		args = []any{table, column}
		nullableValue = "YES"
	case g.kind == dialect.MySQL:
		query = "SELECT is_nullable, column_default FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?"
		args = []any{table, column}
		nullableValue = "YES"
	case g.kind == dialect.Dameng:
		query = "SELECT nullable, data_default FROM all_tab_columns WHERE owner = ? AND table_name = ? AND column_name = ?"
		args = []any{g.schema, table, column}
		nullableValue = "Y"
	case g.kind == dialect.SQLite:
		query = "SELECT \"notnull\", dflt_value FROM pragma_table_info(?) WHERE name = ? COLLATE NOCASE"
		args = []any{table, column}
		nullableValue = "0"
	default:
		return false, false, sql.NullString{}, fmt.Errorf("不支持的数据库种类 %q", string(g.kind))
	}
	var flag sql.NullString
	err = g.q.QueryRowContext(g.ctx, query, args...).Scan(&flag, &def)
	if err == sql.ErrNoRows {
		return false, false, sql.NullString{}, nil
	}
	if err != nil {
		return false, false, sql.NullString{}, fmt.Errorf("查询%s失败: %w", what, err)
	}
	return true, flag.String == nullableValue, def, nil
}

// ColumnNullable 报告表 table 的列 column 是否允许为空。表或列不存在时返回 false，不报错。
func (g *guardQueries) ColumnNullable(table, column string) (bool, error) {
	found, nullable, _, err := g.columnAttribute(table, column)
	if err != nil {
		return false, err
	}
	return found && nullable, nil
}

// ColumnDefault 返回表 table 里列 column 的默认值，返回之前统一形式（见 normalizeDefault）。列没有默认值、表或列
// 不存在时返回空串。
func (g *guardQueries) ColumnDefault(table, column string) (string, error) {
	_, _, def, err := g.columnAttribute(table, column)
	if err != nil {
		return "", err
	}
	return normalizeDefault(g.kind, def), nil
}

// pgCastSuffix 匹配 PostgreSQL 系默认值末尾的类型转换：两个冒号后面是类型名，类型名可以带模式名
// （'done'::character varying、'[]'::pg_catalog.jsonb）。
var pgCastSuffix = regexp.MustCompile(`^(.*)::[A-Za-z_][A-Za-z0-9_. ]*$`)

// emptyDefault 是默认值为空串时 ColumnDefault 的返回值：空串的字面量保留引号。
const emptyDefault = "''"

// normalizeDefault 把数据字典里读出的默认值 def 统一成可以与脚本里的字面量比较的形式。kind 是读取它的数据库：
// 没有默认值时返回空字符串，默认值是 NULL 的列同样算作没有默认值：SQLite 与 PostgreSQL 系上写成 DEFAULT NULL 的列，
// 达梦上用 MODIFY … DEFAULT NULL 去掉默认值之后字典里留下的文本 NULL。MySQL 的数据字典里字符串默认值不带引号，文本
// NULL 是默认值为字符串 NULL 的列，不这样处理。其余情况去掉首尾空白、转成小写，PostgreSQL 系去掉末尾的类型转换，
// 去掉字符串两边的引号（'done' 得到 done）。默认值是空串时返回 emptyDefault：去掉引号之后它与「没有默认值」的
// 返回值分不开，而去默认值的守卫靠两者不同来判断列上还有没有默认值。
func normalizeDefault(kind dialect.Kind, def sql.NullString) string {
	if !def.Valid {
		return ""
	}
	text := strings.TrimSpace(def.String)
	if text == "" {
		// 字典里是空串而不是空值：这是默认值为空串的列。
		return emptyDefault
	}
	text = strings.ToLower(text)
	if isPostgresFamily(kind) {
		text = pgCastSuffix.ReplaceAllString(text, "$1")
	}
	// 不带引号的 NULL 是默认值 NULL，带引号的 'NULL' 是默认值为字符串 NULL。
	if kind != dialect.MySQL && text == "null" {
		return ""
	}
	if len(text) > 2 && text[0] == '\'' && text[len(text)-1] == '\'' {
		text = text[1 : len(text)-1]
	}
	return text
}

// ColumnCollation 返回表 table 里字符列 column 的排序规则，一律小写（MySQL 是 information_schema.columns 的
// collation_name，如 utf8mb4_0900_bin）。其它数据库上排序规则由库统一决定、不逐列设置，一律返回空串；列不存在
// 或者不是字符列时也返回空串。
func (g *guardQueries) ColumnCollation(table, column string) (string, error) {
	if g.kind != dialect.MySQL {
		return "", nil
	}
	var name sql.NullString
	err := g.q.QueryRowContext(g.ctx,
		"SELECT collation_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?",
		table, column).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询表 %s 的列 %s 的排序规则失败: %w", table, column, err)
	}
	return strings.ToLower(name.String), nil
}

// PrimaryKeyName 返回表 table 的主键约束现在的名字，表没有主键约束或者表不存在时为空串。MySQL 的主键固定叫
// PRIMARY、SQLite 的主键没有名字，这两个数据库上返回错误：它们的脚本里不使用这个函数。
func (g *guardQueries) PrimaryKeyName(table string) (string, error) {
	what := "表 " + table + " 的主键约束名"
	query := ""
	var args []any
	switch {
	case isPostgresFamily(g.kind):
		query = "SELECT con.conname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace" +
			" WHERE n.nspname = current_schema() AND c.relname = " + placeholders(g.kind, 1, "") + " AND con.contype = 'p'"
		args = []any{table}
	case g.kind == dialect.Dameng:
		query = "SELECT constraint_name FROM all_constraints WHERE owner = ? AND table_name = ? AND constraint_type = 'P'"
		args = []any{g.schema, table}
	default:
		return "", fmt.Errorf("守卫函数 primaryKeyName 不能在 %s 上求值", g.kind)
	}
	var name sql.NullString
	err := g.q.QueryRowContext(g.ctx, query, args...).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询%s失败: %w", what, err)
	}
	return name.String, nil
}

// HasSequence 报告当前模式里有没有名为 name 的序列。PostgreSQL、openGauss、金仓查系统目录 pg_class：openGauss 上
// 序列的 relkind 是 z，其余两个是 S。MySQL、SQLite、达梦的自增主键不用序列，这三个数据库上返回错误。
func (g *guardQueries) HasSequence(name string) (bool, error) {
	if !isPostgresFamily(g.kind) {
		return false, fmt.Errorf("守卫函数 hasSequence 不能在 %s 上求值", g.kind)
	}
	return g.exists("序列 "+name+" 是否存在",
		"SELECT 1 FROM pg_class s JOIN pg_namespace n ON n.oid = s.relnamespace WHERE n.nspname = current_schema() AND s.relname = "+placeholders(g.kind, 1, "")+" AND s.relkind IN ('S', 'z')",
		name)
}

// parseGuardFuncs 返回解析模板时登记的守卫函数：解析只要求函数名存在，取值在执行时由 funcs 给出。
func parseGuardFuncs() template.FuncMap {
	return template.FuncMap{
		"hasTable":        func(string) bool { return false },
		"hasColumn":       func(string, string) bool { return false },
		"hasIndex":        func(string, string) bool { return false },
		"columnType":      func(string, string) string { return "" },
		"hasConstraint":   func(string, string) bool { return false },
		"columnNullable":  func(string, string) bool { return false },
		"columnDefault":   func(string, string) string { return "" },
		"columnCollation": func(string, string) string { return "" },
		"primaryKeyName":  func(string) string { return "" },
		"hasSequence":     func(string) bool { return false },
	}
}

// funcs 返回模板执行时的守卫函数表，十个函数都在本对象的连接上求值。
func (g *guardQueries) funcs() template.FuncMap {
	return template.FuncMap{
		"hasTable":        g.HasTable,
		"hasColumn":       g.HasColumn,
		"hasIndex":        g.HasIndex,
		"columnType":      g.columnType,
		"hasConstraint":   g.HasConstraint,
		"columnNullable":  g.ColumnNullable,
		"columnDefault":   g.ColumnDefault,
		"columnCollation": g.ColumnCollation,
		"primaryKeyName":  g.PrimaryKeyName,
		"hasSequence":     g.HasSequence,
	}
}
