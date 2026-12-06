// Package dialect 承载六种数据库里写法互不相同的 SQL 能力，每种数据库一个文件。
// 六种数据库写法相同的能力不进本包，由 dbstore 的统一写法助手承担。
package dialect

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Kind 是受支持的数据库种类。
type Kind string

// 六种数据库。
const (
	SQLite     Kind = "sqlite"
	MySQL      Kind = "mysql"
	PostgreSQL Kind = "postgres"
	OpenGauss  Kind = "opengauss"
	Kingbase   Kind = "kingbase"
	Dameng     Kind = "dameng"
)

// Family 是 SQL 方言家族。同一家族成员共有的写法差异在这里统一处理。
type Family string

// 四个方言家族。
const (
	FamilySQLite     Family = "sqlite"
	FamilyMySQL      Family = "mysql"
	FamilyPostgreSQL Family = "postgres"
	FamilyDameng     Family = "dameng"
)

// Dialect 是一种数据库里「六库写法不同」的能力集合。
type Dialect interface {
	Kind() Kind
	Family() Family
	// Quote 返回按本库规则引用的标识符：ident 是不带 schema 的单个标识符，内嵌的引用符写成两个
	// （反引号家族是反引号，双引号家族是双引号）。
	Quote(ident string) string
	// Upsert 按唯一键写入或覆盖一批行：只发一条语句，不切批、不开事务、不重试。
	// 第一个返回值是驱动报告的受影响行数：做满时等于批里的行数（命中并更新的与新插入的都算，值没有变化的
	// 更新也算）；达梦没做满时它小于批里的行数，但不等于落库行数，只用来触发调用方的整批重做，由达梦实现
	// 如实返回；其余实现直接返回批里的行数。
	//
	// Upsert 与 InsertIgnore 的前提由调用方保证，方言层既不读表结构，也不比较批里的值：
	//   - Key 是表上的完整唯一键（主键或完整的唯一索引），它的一组取值在表里至多命中一行；
	//   - 批内 Key 不重复；
	//   - Upsert 在 MySQL 上只用于除 Key 外没有别的唯一索引的表：ON DUPLICATE KEY UPDATE 不认冲突目标，
	//     撞到别的唯一键时改写被撞到的既有行而不报错。
	// 前提不成立时各库的行为并不一致，有的库不报错。
	Upsert(tx *gorm.DB, batch UpsertBatch) (applied int, err error)
	// InsertIgnore 插入一批行，唯一键上已有取值的行被跳过：只发一条语句，不切批、不开事务、不重试、不重做。
	InsertIgnore(tx *gorm.DB, batch InsertBatch) error
	// Truncate 清空一张表。在把 TRUNCATE 当作 DDL 的数据库上它不可回滚，调用方不得放进事务。
	Truncate(tx *gorm.DB, table string) error
	// MaxInsertRows 是单条插入语句允许的最大行数。达梦的 MERGE 在机器满载时 500 行一批要 1.3–32 秒、
	// 100 行 0.1–0.4 秒，所以它比其余五个库小；金仓的驱动重写占位符的用时随语句的长度超线性增长，上限是 50 行。
	MaxInsertRows() int
	// MaxBindParams 是单条语句允许的最大绑定参数个数。金仓的驱动重写占位符的耗时随语句文本长度的平方增长，
	// 所以它比其余五个库小。
	MaxBindParams() int
}

// UpsertSpec 描述一次「按唯一键写入或覆盖」：Key 定位既有行，Overwrite 里的列取本次写入值，
// 其余列保持既有值。Upsert 不做累加；累加用普通 UPDATE。Overwrite 必填，且不含 Key 的列。
type UpsertSpec struct {
	Key       []string
	Overwrite []string
}

// UpsertBatch 是已取好值、待按唯一键写入或覆盖的一批行：Columns 与 Rows 里每一行逐列对应。
//
// 方言层只校验批自身，不成立就在碰到数据库之前报错：表名、列、行都不为空；列名非空且不重复；每行的值数
// 等于列数，每个值都是可绑定的值，不是表达式；Key 与 Overwrite 都是这一批的列，各自不重复；Overwrite
// 不含 Key 的列。
type UpsertBatch struct {
	Table   string
	Columns []string
	Rows    [][]any
	Spec    UpsertSpec
}

// InsertBatch 是已取好值、待插入的一批行，Key 是冲突目标。方言层校验批自身的规则同 UpsertBatch，其中
// Key 必须是这一批的列且不重复。
type InsertBatch struct {
	Table   string
	Columns []string
	Rows    [][]any
	Key     []string
}

// doubleQuote 是双引号字符。引用标识符时用它拼出 SQL 文本。
const doubleQuote = "\""

// backtickQuote 返回用反引号引用的标识符：内嵌的反引号写成两个。SQLite 与 MySQL 的 Quote 用它。
func backtickQuote(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}

// For 返回 kind 对应的方言。
func For(kind Kind) (Dialect, error) {
	switch kind {
	case SQLite:
		return sqliteDialect{}, nil
	case MySQL:
		return mysqlDialect{}, nil
	case PostgreSQL:
		return postgresDialect{}, nil
	case OpenGauss:
		return openGaussDialect{}, nil
	case Kingbase:
		return kingbaseDialect{}, nil
	case Dameng:
		return damengDialect{}, nil
	}
	return nil, fmt.Errorf("不支持的数据库种类 %q", string(kind))
}

// checkInsert 校验待插入的一批行自身是否成立，返回列名到下标的映射。
func checkInsert(batch InsertBatch) (map[string]int, error) {
	index, err := checkBatch(batch.Table, batch.Columns, batch.Rows)
	if err != nil {
		return nil, err
	}
	if len(batch.Key) == 0 {
		return nil, errors.New("dialect: 插入批缺少冲突目标 Key")
	}
	return index, requireColumns(index, "Key", batch.Key)
}

// checkUpsert 校验待按唯一键写入或覆盖的一批行自身是否成立，返回列名到下标的映射。
func checkUpsert(batch UpsertBatch) (map[string]int, error) {
	index, err := checkBatch(batch.Table, batch.Columns, batch.Rows)
	if err != nil {
		return nil, err
	}
	switch {
	case len(batch.Spec.Key) == 0:
		return nil, errors.New("dialect: 写入批缺少唯一键 Key")
	case len(batch.Spec.Overwrite) == 0:
		return nil, errors.New("dialect: 写入批没有要覆盖的列 Overwrite")
	}
	if err := requireColumns(index, "Key", batch.Spec.Key); err != nil {
		return nil, err
	}
	if err := requireColumns(index, "Overwrite", batch.Spec.Overwrite); err != nil {
		return nil, err
	}
	for _, column := range batch.Spec.Overwrite {
		if slices.Contains(batch.Spec.Key, column) {
			return nil, fmt.Errorf("dialect: 覆盖列 %q 同时是唯一键 Key 的列", column)
		}
	}
	return index, nil
}

// checkBatch 校验一批行自身是否成立，返回列名到下标的映射：表名、列、行都不为空；列名非空且不重复；
// 每行的值数等于列数，每个值都是可绑定的值。
func checkBatch(table string, columns []string, rows [][]any) (map[string]int, error) {
	switch {
	case table == "":
		return nil, errors.New("dialect: 批缺少表名")
	case len(columns) == 0:
		return nil, errors.New("dialect: 批没有列")
	case len(rows) == 0:
		return nil, errors.New("dialect: 批没有行")
	}
	index := make(map[string]int, len(columns))
	for i, column := range columns {
		if column == "" {
			return nil, fmt.Errorf("dialect: 批的第 %d 个列名是空的", i+1)
		}
		if _, ok := index[column]; ok {
			return nil, fmt.Errorf("dialect: 列 %q 在批里出现了多次", column)
		}
		index[column] = i
	}
	for i, row := range rows {
		if len(row) != len(columns) {
			return nil, fmt.Errorf("dialect: 第 %d 行有 %d 个值，列有 %d 个", i+1, len(row), len(columns))
		}
		for j, value := range row {
			if isExpression(value) {
				return nil, fmt.Errorf("dialect: 第 %d 行第 %d 列的取值是表达式，只能绑定值", i+1, j+1)
			}
		}
	}
	return index, nil
}

// isExpression 报告取值会不会被 GORM 写进语句文本，而不是绑定成一个参数：实现了 clause.Expression 的值
// （如 DEFAULT 表达式）原样写出，clause.Column 与 clause.Table 被引用成标识符。nil 不是表达式。
func isExpression(value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case clause.Expression, clause.Column, clause.Table:
		return true
	}
	return false
}

// requireColumns 校验 label 这一组里的每个列名都是这一批的列，且组内没有重复的列名。
func requireColumns(index map[string]int, label string, names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := index[name]; !ok {
			return fmt.Errorf("dialect: 列 %q 不在这一批的列里", name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("dialect: 列 %q 在 %s 里重复", name, label)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// exec 执行一条语句，返回它报告的受影响行数与它的错误：sql 里的每个 ? 依次绑定 vars 里的一个值。
// DryRun 会话只生成语句，不执行。
//
// 值经 Statement.AddVar 逐个绑定，与 Create 的 clause.Values 是同一条路径，占位符的形态由
// tx 的驱动决定，字节串整体绑定成一个参数。值不直接作为 tx.Exec 的参数递交：GORM 构建表达式时
// 把紧跟左括号的切片值展开成逗号分隔的多个参数、空切片当作 NULL，INSERT 每行第一列的字节串
// 会被拆散。
func exec(tx *gorm.DB, sql string, vars []any) (int64, error) {
	if placeholders := strings.Count(sql, "?"); placeholders != len(vars) {
		return 0, fmt.Errorf("dialect: 语句有 %d 个占位符，值有 %d 个", placeholders, len(vars))
	}
	result := tx.Exec("?", boundSQL{sql: sql, vars: vars})
	return result.RowsAffected, result.Error
}

// boundSQL 是拼好的一条语句：sql 里的 ? 依次对应 vars 里的值。
type boundSQL struct {
	sql  string
	vars []any
}

// Build 把语句写进 GORM 的 Statement：文本原样写出，每个 ? 的位置由 Statement.AddVar 绑定一个值。
func (b boundSQL) Build(builder clause.Builder) {
	rest := b.sql
	for _, value := range b.vars {
		i := strings.IndexByte(rest, '?')
		_, _ = builder.WriteString(rest[:i])
		builder.AddVar(builder, value)
		rest = rest[i+1:]
	}
	_, _ = builder.WriteString(rest)
}

// insertValues 写出 INSERT INTO 表 (列) VALUES (…), (…)：表名与列名经方言引用，每个值占一个
// 占位符。返回按行序排好的绑定值。
func insertValues(sb *strings.Builder, d Dialect, table string, columns []string, rows [][]any) []any {
	vars := make([]any, 0, len(rows)*len(columns))
	sb.WriteString("INSERT INTO ")
	sb.WriteString(d.Quote(table))
	sb.WriteString(" (")
	writeQuoted(sb, d, columns)
	sb.WriteString(") VALUES ")
	for r, row := range rows {
		if r > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("(")
		for i, value := range row {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteByte('?')
			vars = append(vars, value)
		}
		sb.WriteString(")")
	}
	return vars
}

// writeQuoted 写出以逗号分隔、经方言引用的列名。
func writeQuoted(sb *strings.Builder, d Dialect, names []string) {
	for i, name := range names {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(d.Quote(name))
	}
}

// execBatch 执行一条语句并返回批里的行数：调用它的语句成功时这一批的每一行都已落库。
func execBatch(tx *gorm.DB, sql string, vars []any, rows int) (int, error) {
	if _, err := exec(tx, sql, vars); err != nil {
		return 0, err
	}
	return rows, nil
}

// upsertOnConflict 执行 SQLite 与 PostgreSQL 系的「按键写入或覆盖」语句：
// INSERT … ON CONFLICT (key) DO UPDATE SET 列 = excluded.列 …。Overwrite 列取本次值，本次值来自
// excluded。返回批里的行数。
func upsertOnConflict(tx *gorm.DB, d Dialect, batch UpsertBatch) (int, error) {
	if _, err := checkUpsert(batch); err != nil {
		return 0, err
	}
	var sb strings.Builder
	vars := insertValues(&sb, d, batch.Table, batch.Columns, batch.Rows)
	sb.WriteString(" ON CONFLICT (")
	writeQuoted(&sb, d, batch.Spec.Key)
	sb.WriteString(") DO UPDATE SET ")
	sets := make([]string, 0, len(batch.Spec.Overwrite))
	for _, column := range batch.Spec.Overwrite {
		sets = append(sets, d.Quote(column)+" = excluded."+d.Quote(column))
	}
	sb.WriteString(strings.Join(sets, ", "))
	return execBatch(tx, sb.String(), vars, len(batch.Rows))
}

// insertIgnoreOnConflict 执行 SQLite 与 PostgreSQL 系的「忽略重复」语句：
// INSERT … ON CONFLICT (key) DO NOTHING。
func insertIgnoreOnConflict(tx *gorm.DB, d Dialect, batch InsertBatch) error {
	if _, err := checkInsert(batch); err != nil {
		return err
	}
	var sb strings.Builder
	vars := insertValues(&sb, d, batch.Table, batch.Columns, batch.Rows)
	sb.WriteString(" ON CONFLICT (")
	writeQuoted(&sb, d, batch.Key)
	sb.WriteString(") DO NOTHING")
	_, err := exec(tx, sb.String(), vars)
	return err
}
