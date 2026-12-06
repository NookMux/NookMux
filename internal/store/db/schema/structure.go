package dbschema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// 约束的种类，是 ConstraintStructure.Kind 的取值。
const (
	ConstraintPrimary = "primary key"
	ConstraintUnique  = "unique"
	ConstraintCheck   = "check"
	ConstraintForeign = "foreign key"
)

// TableStructure 是一张表的结构，由 ReadTableStructure 读出。各项给出的是拆开的属性，不是数据库给出的定义原文：
// 同一个结构在 PostgreSQL、openGauss、金仓上由 pg_get_indexdef、pg_get_constraintdef 给出的文本互不相同，比较时
// 逐项比较属性。
type TableStructure struct {
	// Columns 是表的列，按定义的先后排列。
	Columns []ColumnStructure
	// Indexes 是表上的索引，按索引名排序。主键约束与唯一约束背后的索引按约束读出（见 Constraints），不在这里。
	Indexes []IndexStructure
	// Constraints 是表上的约束，按主键、唯一、检查、外键的先后排列，同类的按名字排序。
	Constraints []ConstraintStructure
	// SequenceName 是表的自增主键所用的序列名（PostgreSQL、openGauss、金仓）；没有时为空字符串。MySQL、SQLite 与
	// 达梦的自增主键不用序列，恒为空字符串。
	SequenceName string
}

// ColumnStructure 是表的一列。
type ColumnStructure struct {
	// Name 是列名。
	Name string
	// Type 是列的类型，一律小写：MySQL 是 column_type（varchar(64)、tinyint(1)），PostgreSQL 系是 format_type 的文本
	// （character varying(64)、integer），达梦是 data_type 加字符长度或精度与小数位（varchar(64)、decimal(10,2)），
	// SQLite 是建表时声明的类型原文。写法与守卫函数 columnType 相同。
	Type string
	// Nullable 报告这一列是否允许为空。
	Nullable bool
	// Default 是这一列的默认值，写法与守卫函数 columnDefault 相同（见 normalizeDefault）；没有默认值时为空字符串。
	Default string
	// Collation 是字符列的排序规则，一律小写；只在 MySQL 上读出，其余数据库上以及不是字符列时为空字符串。
	Collation string
	// Generated 报告这一列是不是生成列；只在 MySQL 上读出，其余数据库上恒为 false。
	Generated bool
}

// IndexStructure 是表上的一个索引。
type IndexStructure struct {
	// Name 是索引名。
	Name string
	// Unique 报告这个索引是不是唯一索引。
	Unique bool
	// Keys 是索引的键，按键的先后排列：普通列给出列名，表达式给出数据库对它的写法（PostgreSQL 系是 pg_get_indexdef
	// 对这一项的文本，MySQL 是 information_schema.statistics 的 expression，SQLite 是建索引语句里的原文，达梦是
	// all_ind_expressions 的 column_expression）。
	Keys []string
	// Condition 是部分索引的条件，数据库给出的原文；不是部分索引时为空字符串。MySQL 与达梦没有部分索引。
	Condition string
}

// ConstraintStructure 是表上的一个约束。
type ConstraintStructure struct {
	// Name 是约束名。SQLite 的主键、检查约束与没有起名的外键没有名字，这时为空字符串。
	Name string
	// Kind 是约束的种类：ConstraintPrimary、ConstraintUnique、ConstraintCheck 或 ConstraintForeign。
	Kind string
	// Columns 是主键约束、唯一约束与外键约束在这一张表上的列，按定义的先后排列。
	Columns []string
	// Check 是检查约束的表达式，数据库给出的原文；不是检查约束时为空字符串。
	Check string
	// ReferencedTable 是外键约束引用的表；引用的表不在当前模式里时带有模式名。不是外键约束时为空字符串。
	ReferencedTable string
	// ReferencedColumns 是外键约束引用的列，按定义的先后排列；不是外键约束时为空。
	ReferencedColumns []string
	// OnDelete 是外键约束在删除被引用的行时的规则：no action、restrict、cascade、set null 或 set default。
	// 不是外键约束时为空字符串。
	OnDelete string
}

// ReadTableStructure 读出 db 所连数据库的当前模式（SQLite 是整个库）里表 table 的结构：列、索引、约束与自增序列
// 的名字，各项的内容见 TableStructure。它只读数据库自身的信息，不取迁移锁、不改动任何对象；table 是应用表的名字，
// 按原样精确匹配。
//
// 主键约束与唯一约束背后的索引按约束读出，不列入索引：PostgreSQL 系按 pg_constraint 的登记识别，MySQL 上它们与约束
// 同名，SQLite 上是 origin 为 u 与 pk 的索引，达梦上是由实例命名的索引（generated 为 Y，其中也有每张表自身的聚集
// 索引与外键约束自动建立的索引）。读出的索引只有用户建立的索引。
//
// 表里读不出任何列时返回错误：当前模式里没有这张表。读数据库自身信息出错时返回写明出错步骤的错误。
func ReadTableStructure(ctx context.Context, db *dbstore.Handle, table string) (TableStructure, error) {
	kind := db.Kind()
	pool, err := db.SQLDB()
	if err != nil {
		return TableStructure{}, fmt.Errorf("读取表 %s 的结构失败，取出 %s 库的连接池出错: %w", table, kind, err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return TableStructure{}, fmt.Errorf("读取表 %s 的结构失败，取出连接出错: %w", table, err)
	}
	defer conn.Close()
	guards, err := newGuards(ctx, kind, conn)
	if err != nil {
		return TableStructure{}, fmt.Errorf("读取表 %s 的结构失败: %w", table, err)
	}
	r := &structureReader{ctx: ctx, kind: kind, q: conn, schema: guards.schema, table: table}
	structure, err := r.read()
	if err != nil {
		return TableStructure{}, fmt.Errorf("读取表 %s 的结构失败: %w", table, err)
	}
	return structure, nil
}

// structureReader 在一条连接上读出一张表的结构。达梦的字典视图按模式过滤，schema 是这条连接的当前模式名，按它在
// 字典视图里的写法比较（见 newGuards）。
type structureReader struct {
	ctx    context.Context
	kind   dialect.Kind
	q      queryer
	schema string
	table  string
}

// read 按数据库种类读出表的结构。各步只读数据库自身的信息：系统对象的名字按各个库上存储的原样书写，应用表的名字
// 经绑定参数传入、按原样精确比较。
func (r *structureReader) read() (TableStructure, error) {
	structure := TableStructure{}
	var err error
	if structure.Columns, err = r.columns(); err != nil {
		return TableStructure{}, err
	}
	if len(structure.Columns) == 0 {
		return TableStructure{}, fmt.Errorf("当前模式里没有表 %s", r.table)
	}
	if structure.Indexes, structure.Constraints, err = r.indexesAndConstraints(); err != nil {
		return TableStructure{}, err
	}
	if structure.SequenceName, err = r.sequenceName(); err != nil {
		return TableStructure{}, err
	}
	return structure, nil
}

// query 执行一条读取结构用的查询，step 说明读的是什么；出错时返回写明步骤的错误。
func (r *structureReader) query(step, query string, args ...any) (*sql.Rows, error) {
	rows, err := r.q.QueryContext(r.ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("读取%s失败: %w", step, err)
	}
	return rows, nil
}

// rowError 把遍历查询结果时的出错写成写明步骤的错误。
func rowError(step string, err error) error {
	return fmt.Errorf("读取%s失败: %w", step, err)
}

// splitList 把数据库用逗号连起来的一列名字拆开，空值得到空的切片。
func splitList(joined sql.NullString) []string {
	if !joined.Valid || joined.String == "" {
		return nil
	}
	return strings.Split(joined.String, ",")
}

// columns 读出表的全部列，按定义的先后排列。
func (r *structureReader) columns() ([]ColumnStructure, error) {
	switch {
	case isPostgresFamily(r.kind):
		return r.postgresColumns()
	case r.kind == dialect.MySQL:
		return r.mysqlColumns()
	case r.kind == dialect.Dameng:
		return r.damengColumns()
	case r.kind == dialect.SQLite:
		return r.sqliteColumns()
	}
	return nil, fmt.Errorf("不支持的数据库种类 %q", string(r.kind))
}

// postgresColumns 读出 PostgreSQL、openGauss、金仓上表的列：类型取 format_type 的文本，可空性取 pg_attribute 的
// attnotnull，默认值取 pg_attrdef 里的表达式。
func (r *structureReader) postgresColumns() ([]ColumnStructure, error) {
	step := "表 " + r.table + " 的列"
	rows, err := r.query(step,
		"SELECT a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull, pg_get_expr(d.adbin, d.adrelid)"+
			" FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace"+
			" LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum"+
			" WHERE n.nspname = current_schema() AND c.relname = "+placeholders(r.kind, 1, "")+
			" AND c.relkind IN ('r', 'p') AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum", r.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []ColumnStructure
	for rows.Next() {
		var (
			name     sql.NullString
			typ      sql.NullString
			nullable sql.NullBool
			def      sql.NullString
		)
		if err := rows.Scan(&name, &typ, &nullable, &def); err != nil {
			return nil, rowError(step, err)
		}
		columns = append(columns, ColumnStructure{
			Name: name.String, Type: strings.ToLower(typ.String), Nullable: nullable.Bool, Default: normalizeDefault(r.kind, def),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, rowError(step, err)
	}
	return columns, nil
}

// mysqlColumns 读出 MySQL 上表的列：类型取 column_type，排序规则取 collation_name，extra 含 GENERATED 的列是生成列。
func (r *structureReader) mysqlColumns() ([]ColumnStructure, error) {
	step := "表 " + r.table + " 的列"
	rows, err := r.query(step,
		"SELECT column_name, column_type, is_nullable = 'YES', column_default, collation_name, extra LIKE '%GENERATED%'"+
			" FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? ORDER BY ordinal_position", r.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []ColumnStructure
	for rows.Next() {
		var (
			name      sql.NullString
			typ       sql.NullString
			nullable  sql.NullBool
			def       sql.NullString
			collation sql.NullString
			generated sql.NullBool
		)
		if err := rows.Scan(&name, &typ, &nullable, &def, &collation, &generated); err != nil {
			return nil, rowError(step, err)
		}
		columns = append(columns, ColumnStructure{
			Name: name.String, Type: strings.ToLower(typ.String), Nullable: nullable.Bool, Default: normalizeDefault(r.kind, def),
			Collation: strings.ToLower(collation.String), Generated: generated.Bool,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, rowError(step, err)
	}
	return columns, nil
}

// damengColumns 读出达梦上表的列：类型由 data_type、字符长度、精度与小数位拼出（见 damengTypeName）。
func (r *structureReader) damengColumns() ([]ColumnStructure, error) {
	step := "表 " + r.table + " 的列"
	rows, err := r.query(step,
		"SELECT column_name, data_type, char_length, data_precision, data_scale, nullable, data_default"+
			" FROM all_tab_columns WHERE owner = ? AND table_name = ? ORDER BY column_id", r.schema, r.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []ColumnStructure
	for rows.Next() {
		var (
			name       sql.NullString
			dataType   sql.NullString
			charLength sql.Null[int64]
			precision  sql.Null[int64]
			scale      sql.Null[int64]
			nullable   sql.NullString
			def        sql.NullString
		)
		if err := rows.Scan(&name, &dataType, &charLength, &precision, &scale, &nullable, &def); err != nil {
			return nil, rowError(step, err)
		}
		columns = append(columns, ColumnStructure{
			Name: name.String, Type: damengTypeName(dataType.String, charLength, precision, scale),
			Nullable: strings.TrimSpace(nullable.String) == "Y", Default: normalizeDefault(r.kind, def),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, rowError(step, err)
	}
	return columns, nil
}

// sqliteColumns 读出 SQLite 上表的列：类型是建表时声明的类型原文（小写），可空性、默认值取 pragma_table_info。
func (r *structureReader) sqliteColumns() ([]ColumnStructure, error) {
	step := "表 " + r.table + " 的列"
	rows, err := r.query(step, "SELECT name, type, \"notnull\", dflt_value FROM pragma_table_info(?) ORDER BY cid", r.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []ColumnStructure
	for rows.Next() {
		var (
			name    sql.NullString
			typ     sql.NullString
			notNull sql.NullBool
			def     sql.NullString
		)
		if err := rows.Scan(&name, &typ, &notNull, &def); err != nil {
			return nil, rowError(step, err)
		}
		columns = append(columns, ColumnStructure{
			Name: name.String, Type: strings.ToLower(typ.String), Nullable: !notNull.Bool, Default: normalizeDefault(r.kind, def),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, rowError(step, err)
	}
	return columns, nil
}

// damengTypeName 由达梦数据字典里一列的 data_type、字符长度、精度与小数位拼出类型名，一律小写：字符类型带字符长度
// （varchar(64)），DECIMAL、NUMERIC 与 NUMBER 带精度与小数位（decimal(10,2)），其余类型只有类型名。
func damengTypeName(dataType string, charLength, precision, scale sql.Null[int64]) string {
	name := dataType
	switch dataType {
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
	return strings.ToLower(name)
}

// indexesAndConstraints 读出表的索引与约束：约束背后的索引归入约束，不列入索引。返回的索引按索引名排序，约束按
// 主键、唯一、检查、外键的先后排列，同类的按名字排序。
func (r *structureReader) indexesAndConstraints() ([]IndexStructure, []ConstraintStructure, error) {
	var (
		indexes     []IndexStructure
		constraints []ConstraintStructure
		err         error
	)
	switch {
	case isPostgresFamily(r.kind):
		indexes, constraints, err = r.postgresIndexesAndConstraints()
	case r.kind == dialect.MySQL:
		indexes, constraints, err = r.mysqlIndexesAndConstraints()
	case r.kind == dialect.Dameng:
		indexes, constraints, err = r.damengIndexesAndConstraints()
	case r.kind == dialect.SQLite:
		indexes, constraints, err = r.sqliteIndexesAndConstraints()
	default:
		return nil, nil, fmt.Errorf("不支持的数据库种类 %q", string(r.kind))
	}
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(constraints, func(a, b ConstraintStructure) int {
		if a.Kind != b.Kind {
			return constraintKindOrder(a.Kind) - constraintKindOrder(b.Kind)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return indexes, constraints, nil
}

// constraintKindOrder 给出约束种类在返回结果里的先后：主键在前，其次是唯一、检查、外键。
func constraintKindOrder(kind string) int {
	switch kind {
	case ConstraintPrimary:
		return 0
	case ConstraintUnique:
		return 1
	case ConstraintCheck:
		return 2
	}
	return 3
}

// appendKey 把 key 追加到 indexes 里名为 name 的索引的末尾，这个索引还没有出现时新建它。
func appendKey(indexes []IndexStructure, index IndexStructure, key string) []IndexStructure {
	if n := len(indexes); n > 0 && indexes[n-1].Name == index.Name {
		indexes[n-1].Keys = append(indexes[n-1].Keys, key)
		return indexes
	}
	index.Keys = []string{key}
	return append(indexes, index)
}

// postgresIndexesAndConstraints 读出 PostgreSQL、openGauss、金仓上表的索引与约束。主键、唯一与外键约束各由一个索引
// 支撑（pg_constraint 的 conindid），按这项登记把索引分成约束与普通的索引。NOT NULL 约束登记在列的可空性里
// （PostgreSQL 15 起它在 pg_constraint 里另有类型为 n 的一行），不当作约束读出。
func (r *structureReader) postgresIndexesAndConstraints() ([]IndexStructure, []ConstraintStructure, error) {
	step := "表 " + r.table + " 的约束"
	rows, err := r.query(step,
		"SELECT con.conname, con.contype, ci.relname,"+
			" (SELECT string_agg(a.attname, ',' ORDER BY k.ord) FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)"+
			"   JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum),"+
			" CASE WHEN con.contype = 'c' THEN pg_get_expr(con.conbin, con.conrelid) END,"+
			" CASE WHEN fn.nspname = current_schema() THEN fr.relname ELSE fn.nspname || '.' || fr.relname END,"+
			" (SELECT string_agg(a.attname, ',' ORDER BY k.ord) FROM unnest(con.confkey) WITH ORDINALITY AS k(attnum, ord)"+
			"   JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.attnum),"+
			" con.confdeltype::text"+
			" FROM pg_constraint con"+
			" JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace"+
			" LEFT JOIN pg_class ci ON ci.oid = con.conindid"+
			" LEFT JOIN pg_class fr ON fr.oid = con.confrelid LEFT JOIN pg_namespace fn ON fn.oid = fr.relnamespace"+
			" WHERE n.nspname = current_schema() AND c.relname = "+placeholders(r.kind, 1, "")+
			" AND con.contype IN ('p', 'u', 'f', 'c') ORDER BY con.conname", r.table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var (
		constraints   []ConstraintStructure
		backingIndex  = map[string]bool{}
		kindNames     = map[string]string{"p": ConstraintPrimary, "u": ConstraintUnique, "f": ConstraintForeign, "c": ConstraintCheck}
		deleteActions = map[string]string{"a": "no action", "r": "restrict", "c": "cascade", "n": "set null", "d": "set default"}
	)
	for rows.Next() {
		var (
			name, kind, backing             sql.NullString
			columns, check, referencedTable sql.NullString
			referencedColumns, onDelete     sql.NullString
		)
		if err := rows.Scan(&name, &kind, &backing, &columns, &check, &referencedTable, &referencedColumns, &onDelete); err != nil {
			return nil, nil, rowError(step, err)
		}
		if kindNames[kind.String] == "" {
			return nil, nil, fmt.Errorf("表 %s 的约束 %s 的类型 contype 是没有登记的取值 %q", r.table, name.String, kind.String)
		}
		constraint := ConstraintStructure{Name: name.String, Kind: kindNames[kind.String]}
		if kind.String != "c" {
			constraint.Columns = splitList(columns)
		}
		switch kind.String {
		case "f":
			constraint.ReferencedTable = referencedTable.String
			constraint.ReferencedColumns = splitList(referencedColumns)
			constraint.OnDelete = deleteActions[onDelete.String]
			if constraint.OnDelete == "" {
				return nil, nil, fmt.Errorf("表 %s 的外键约束 %s 的删除规则 confdeltype 是没有登记的取值 %q", r.table, name.String, onDelete.String)
			}
		case "c":
			constraint.Check = strings.TrimSpace(check.String)
		}
		if backing.Valid {
			backingIndex[backing.String] = true
		}
		constraints = append(constraints, constraint)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	step = "表 " + r.table + " 的索引"
	rows, err = r.query(step,
		"SELECT i.relname, x.indisunique, COALESCE(pg_get_expr(x.indpred, x.indrelid), ''), a.attname,"+
			" pg_get_indexdef(x.indexrelid, k.ord::int, true)"+
			" FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid"+
			" JOIN pg_namespace n ON n.oid = t.relnamespace"+
			" JOIN unnest(x.indkey::smallint[]) WITH ORDINALITY AS k(attnum, ord) ON k.ord <= x.indnatts"+
			" LEFT JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum"+
			" WHERE n.nspname = current_schema() AND t.relname = "+placeholders(r.kind, 1, "")+
			" ORDER BY i.relname, k.ord", r.table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var indexes []IndexStructure
	for rows.Next() {
		var (
			name              sql.NullString
			unique            sql.NullBool
			condition, column sql.NullString
			part              sql.NullString
		)
		if err := rows.Scan(&name, &unique, &condition, &column, &part); err != nil {
			return nil, nil, rowError(step, err)
		}
		if backingIndex[name.String] {
			continue
		}
		key := part.String
		if column.Valid {
			key = column.String
		}
		indexes = appendKey(indexes, IndexStructure{Name: name.String, Unique: unique.Bool, Condition: condition.String}, key)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, rowError(step, err)
	}
	return indexes, constraints, nil
}

// sequenceName 读出表的自增主键所用的序列名；PostgreSQL、openGauss、金仓之外没有序列。
func (r *structureReader) sequenceName() (string, error) {
	if !isPostgresFamily(r.kind) {
		return "", nil
	}
	// pg_depend 里依赖类型为 a 的行是 serial 列拥有的序列，为 i 的行是 identity 列的序列；序列与表在同一个模式里。
	step := "表 " + r.table + " 的序列"
	rows, err := r.query(step,
		"SELECT s.relname FROM pg_class s"+
			" JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a', 'i')"+
			" JOIN pg_class t ON t.oid = d.refobjid JOIN pg_namespace n ON n.oid = t.relnamespace"+
			" WHERE s.relkind IN ('S', 'z') AND n.nspname = current_schema() AND t.relname = "+placeholders(r.kind, 1, "")+
			" ORDER BY s.relname", r.table)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			return "", rowError(step, err)
		}
		names = append(names, name.String)
	}
	if err := rows.Err(); err != nil {
		return "", rowError(step, err)
	}
	switch len(names) {
	case 0:
		return "", nil
	case 1:
		return names[0], nil
	}
	return "", fmt.Errorf("表 %s 有 %d 个被表拥有的序列（%s），只能有一个自增主键", r.table, len(names), strings.Join(names, "、"))
}

// constraintKey 是 MySQL 上一个约束的名字与种类（Kind 的取值）：唯一索引、外键都可以与检查约束同名，约束按两者一起识别。
type constraintKey struct{ name, kind string }

// mysqlIndexesAndConstraints 读出 MySQL 上表的索引与约束。索引与约束共用一个名字空间：主键、唯一约束背后的索引与
// 约束同名，按约束识别；外键所依赖的索引与外键同名时同样按约束识别；其余的索引是普通的索引。主键与唯一约束的列取
// information_schema.statistics 里对应索引的键，外键的列、引用的表与列取 information_schema.key_column_usage。
// 唯一索引、外键都可以与检查约束同名，约束按名字与种类一起识别：检查约束的列不从索引取，索引的键只记到主键约束与
// 唯一约束上，外键的列与检查约束的表达式各记到同名的两种约束里属于它的那一个上。
func (r *structureReader) mysqlIndexesAndConstraints() ([]IndexStructure, []ConstraintStructure, error) {
	step := "表 " + r.table + " 的约束"
	rows, err := r.query(step,
		"SELECT constraint_name, constraint_type FROM information_schema.table_constraints"+
			" WHERE table_schema = DATABASE() AND table_name = ? ORDER BY constraint_name", r.table)
	if err != nil {
		return nil, nil, err
	}
	var (
		constraints []ConstraintStructure
		// byKind 按名字与种类（Kind 的取值）给出约束在 constraints 里的下标。
		byKind    = map[constraintKey]int{}
		kindNames = map[string]string{
			"PRIMARY KEY": ConstraintPrimary, "UNIQUE": ConstraintUnique, "FOREIGN KEY": ConstraintForeign, "CHECK": ConstraintCheck,
		}
	)
	for rows.Next() {
		var name, kind sql.NullString
		if err := rows.Scan(&name, &kind); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		if kindNames[kind.String] == "" {
			rows.Close()
			return nil, nil, fmt.Errorf("表 %s 的约束 %s 的类型 constraint_type 是没有登记的取值 %q", r.table, name.String, kind.String)
		}
		constraints = append(constraints, ConstraintStructure{Name: name.String, Kind: kindNames[kind.String]})
		byKind[constraintKey{name.String, kindNames[kind.String]}] = len(constraints) - 1
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// keyConstraint 给出名为 name 的主键约束或唯一约束，它的列取同名索引的键；没有时 ok 为 false。
	keyConstraint := func(name string) (*ConstraintStructure, bool) {
		for _, kind := range []string{ConstraintPrimary, ConstraintUnique} {
			if i, ok := byKind[constraintKey{name, kind}]; ok {
				return &constraints[i], true
			}
		}
		return nil, false
	}

	// 索引的键，按索引名与键的先后排列；约束背后的索引的键记到它的约束上。
	step = "表 " + r.table + " 的索引"
	rows, err = r.query(step,
		"SELECT index_name, non_unique = 0, COALESCE(column_name, expression)"+
			" FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ?"+
			" ORDER BY index_name, seq_in_index", r.table)
	if err != nil {
		return nil, nil, err
	}
	var indexes []IndexStructure
	for rows.Next() {
		var (
			name   sql.NullString
			unique sql.NullBool
			key    sql.NullString
		)
		if err := rows.Scan(&name, &unique, &key); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		// 主键与唯一约束的列就是索引的键；检查约束不从索引取列。外键所依赖的索引与外键同名时按约束识别，
		// 外键的列另取 key_column_usage。
		if c, ok := keyConstraint(name.String); ok {
			c.Columns = append(c.Columns, key.String)
			continue
		}
		if _, ok := byKind[constraintKey{name.String, ConstraintForeign}]; ok {
			continue
		}
		indexes = appendKey(indexes, IndexStructure{Name: name.String, Unique: unique.Bool}, key.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 外键在这一张表上的列、引用的表与引用的列。
	step = "表 " + r.table + " 的外键"
	rows, err = r.query(step,
		"SELECT constraint_name, column_name, referenced_table_name, referenced_column_name"+
			" FROM information_schema.key_column_usage WHERE table_schema = DATABASE() AND table_name = ?"+
			" AND referenced_table_name IS NOT NULL ORDER BY constraint_name, ordinal_position", r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var name, column, table, referencedColumn sql.NullString
		if err := rows.Scan(&name, &column, &table, &referencedColumn); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		constraint := &constraints[byKind[constraintKey{name.String, ConstraintForeign}]]
		constraint.Columns = append(constraint.Columns, column.String)
		constraint.ReferencedTable = table.String
		constraint.ReferencedColumns = append(constraint.ReferencedColumns, referencedColumn.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 外键的删除规则。
	rows, err = r.query(step,
		"SELECT constraint_name, delete_rule FROM information_schema.referential_constraints"+
			" WHERE constraint_schema = DATABASE() AND table_name = ?", r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var name, rule sql.NullString
		if err := rows.Scan(&name, &rule); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		constraints[byKind[constraintKey{name.String, ConstraintForeign}]].OnDelete = strings.ToLower(rule.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 检查约束的表达式。
	step = "表 " + r.table + " 的检查约束"
	rows, err = r.query(step,
		"SELECT tc.constraint_name, cc.check_clause FROM information_schema.table_constraints tc"+
			" JOIN information_schema.check_constraints cc ON cc.constraint_schema = tc.constraint_schema AND cc.constraint_name = tc.constraint_name"+
			" WHERE tc.table_schema = DATABASE() AND tc.table_name = ? AND tc.constraint_type = 'CHECK'", r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var name, clause sql.NullString
		if err := rows.Scan(&name, &clause); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		constraints[byKind[constraintKey{name.String, ConstraintCheck}]].Check = strings.TrimSpace(clause.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()
	return indexes, constraints, nil
}

// damengIndexesAndConstraints 读出达梦上表的索引与约束。索引只读用户建立并命名的（all_indexes 的 generated 为 N）：
// 由实例命名的索引（generated 为 Y）不读，它们的名字随实例与建表次数变化，同一句建表语句在两个实例上得到不同的
// 名字。由实例命名的索引有：表自身的聚集索引（在 all_ind_columns 里没有行，簇表上 index_type 是 CLUSTER、堆表上是
// FLAT）、主键约束与唯一约束背后的索引（这两类约束按约束读出，它们的列取 all_cons_columns）、外键约束自动建立的索引、
// 函数索引在内部的虚拟列索引。函数索引在 all_ind_columns 里的行 column_position 是 -1，不是索引的键。索引的键按项
// 在索引里的位置读出：普通列取 all_ind_columns 里 column_position 大于 0 的行，表达式取 all_ind_expressions 的行；
// 表达式与普通列同在的索引里，两类行在字典里各占自己的 column_position，键的先后与建索引时写的相同。
//
// all_cons_columns 里检查约束也占一行（position 为空），检查约束的列不读，表达式取 search_condition。外键约束的
// index_name 指向被引用的表上的索引，不指向本表上的索引，所以不按它识别约束背后的索引。
func (r *structureReader) damengIndexesAndConstraints() ([]IndexStructure, []ConstraintStructure, error) {
	step := "表 " + r.table + " 的约束"
	rows, err := r.query(step,
		"SELECT constraint_name, constraint_type, search_condition, delete_rule"+
			" FROM all_constraints WHERE owner = ? AND table_name = ? ORDER BY constraint_name", r.schema, r.table)
	if err != nil {
		return nil, nil, err
	}
	var (
		constraints []ConstraintStructure
		byName      = map[string]int{}
		kindNames   = map[string]string{"P": ConstraintPrimary, "U": ConstraintUnique, "R": ConstraintForeign, "C": ConstraintCheck}
	)
	for rows.Next() {
		var name, kind, condition, onDelete sql.NullString
		if err := rows.Scan(&name, &kind, &condition, &onDelete); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		if kindNames[kind.String] == "" {
			rows.Close()
			return nil, nil, fmt.Errorf("表 %s 的约束 %s 的类型 constraint_type 是没有登记的取值 %q", r.table, name.String, kind.String)
		}
		constraints = append(constraints, ConstraintStructure{Name: name.String, Kind: kindNames[kind.String]})
		c := &constraints[len(constraints)-1]
		byName[name.String] = len(constraints) - 1
		switch kind.String {
		case "C":
			c.Check = strings.TrimSpace(condition.String)
		case "R":
			c.OnDelete = strings.ToLower(strings.TrimSpace(onDelete.String))
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 主键、唯一与外键约束在这一张表上的列。
	step = "表 " + r.table + " 的约束列"
	rows, err = r.query(step,
		"SELECT constraint_name, column_name FROM all_cons_columns WHERE owner = ? AND table_name = ?"+
			" ORDER BY constraint_name, position", r.schema, r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var name, column sql.NullString
		if err := rows.Scan(&name, &column); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		if c := &constraints[byName[name.String]]; c.Kind != ConstraintCheck {
			c.Columns = append(c.Columns, column.String)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 外键引用的表与列：经被引用的约束（对方表的主键约束或唯一约束）读出。
	step = "表 " + r.table + " 的外键引用"
	rows, err = r.query(step,
		"SELECT c.constraint_name, rc.table_name, cc.column_name FROM all_constraints c"+
			" JOIN all_constraints rc ON rc.owner = c.owner AND rc.constraint_name = c.r_constraint_name"+
			" JOIN all_cons_columns cc ON cc.owner = rc.owner AND cc.constraint_name = rc.constraint_name"+
			" WHERE c.owner = ? AND c.table_name = ? AND c.constraint_type = 'R'"+
			" ORDER BY c.constraint_name, cc.position", r.schema, r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var name, table, column sql.NullString
		if err := rows.Scan(&name, &table, &column); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		c := &constraints[byName[name.String]]
		c.ReferencedTable = table.String
		c.ReferencedColumns = append(c.ReferencedColumns, column.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	step = "表 " + r.table + " 的索引"
	rows, err = r.query(step,
		"SELECT index_name, CASE WHEN uniqueness = 'UNIQUE' THEN 1 ELSE 0 END AS is_unique FROM all_indexes"+
			" WHERE owner = ? AND table_name = ? AND generated = 'N' ORDER BY index_name", r.schema, r.table)
	if err != nil {
		return nil, nil, err
	}
	var indexes []IndexStructure
	for rows.Next() {
		var (
			name   sql.NullString
			unique sql.NullBool
		)
		if err := rows.Scan(&name, &unique); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		indexes = append(indexes, IndexStructure{Name: name.String, Unique: unique.Bool})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 索引的键：普通列与表达式在两个视图里各占自己的 column_position，按它排在一起。
	step = "表 " + r.table + " 的索引的键"
	rows, err = r.query(step,
		"SELECT index_name, column_position, column_name FROM all_ind_columns WHERE table_owner = ? AND table_name = ? AND column_position > 0"+
			" UNION ALL SELECT index_name, column_position, column_expression FROM all_ind_expressions WHERE table_owner = ? AND table_name = ?"+
			" ORDER BY index_name, column_position", r.schema, r.table, r.schema, r.table)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var (
			name     sql.NullString
			position sql.NullInt64
			column   sql.NullString
		)
		if err := rows.Scan(&name, &position, &column); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		if i := indexOfIndex(indexes, name.String); i >= 0 {
			indexes[i].Keys = append(indexes[i].Keys, strings.TrimSpace(column.String))
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()
	for _, index := range indexes {
		if len(index.Keys) == 0 {
			return nil, nil, fmt.Errorf("表 %s 的索引 %s 读不出任何键", r.table, index.Name)
		}
	}
	return indexes, constraints, nil
}

// indexOfIndex 给出名为 name 的索引在 indexes 里的下标，没有时为 -1。
func indexOfIndex(indexes []IndexStructure, name string) int {
	for i := range indexes {
		if indexes[i].Name == name {
			return i
		}
	}
	return -1
}

// sqliteIndexesAndConstraints 读出 SQLite 上表的索引与约束。索引按 pragma_index_list 读出：origin 为 c 的是用户建立的
// 索引，为 u 的是唯一约束背后的索引，为 pk 的是主键背后的索引（主键不是单个 INTEGER PRIMARY KEY 列的表都有，
// WITHOUT ROWID 表的主键也在其中），后两类按约束读出。SQLite 不保存唯一约束与主键约束的名字，读出的这两类约束的
// 名字为空。主键列是单个 INTEGER PRIMARY KEY 的表没有背后的索引，它的主键的列取 pragma_table_info 的 pk；外键取
// pragma_foreign_key_list，同样没有名字；检查约束只能从建表语句里读出，名字与表达式取语句原文，没有写出名字的检查
// 约束名字为空。表达式索引的部分在 pragma_index_info 里的名字为空，表达式取建索引语句里的原文；部分索引的条件同样
// 取建索引语句里的原文。
func (r *structureReader) sqliteIndexesAndConstraints() ([]IndexStructure, []ConstraintStructure, error) {
	step := "表 " + r.table + " 的索引"
	rows, err := r.query(step, "SELECT il.name, il.\"unique\", il.origin FROM pragma_index_list(?) AS il ORDER BY il.name", r.table)
	if err != nil {
		return nil, nil, err
	}
	var (
		indexes     []IndexStructure
		constraints []ConstraintStructure
		// backed 是 constraints 里的约束背后的索引名，与 constraints 的下标对应。
		backed []string
	)
	for rows.Next() {
		var name, origin sql.NullString
		var unique sql.NullBool
		if err := rows.Scan(&name, &unique, &origin); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		switch origin.String {
		case "c":
			indexes = append(indexes, IndexStructure{Name: name.String, Unique: unique.Bool})
		case "u":
			constraints = append(constraints, ConstraintStructure{Kind: ConstraintUnique})
			backed = append(backed, name.String)
		case "pk":
			constraints = append(constraints, ConstraintStructure{Kind: ConstraintPrimary})
			backed = append(backed, name.String)
		default:
			rows.Close()
			return nil, nil, fmt.Errorf("表 %s 的索引 %s 的来源 origin 是没有登记的取值 %q", r.table, name.String, origin.String)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()
	for i := range indexes {
		keys, condition, err := r.sqliteIndexKeys(indexes[i].Name)
		if err != nil {
			return nil, nil, err
		}
		indexes[i].Keys, indexes[i].Condition = keys, condition
	}
	for i, indexName := range backed {
		keys, _, err := r.sqliteIndexKeys(indexName)
		if err != nil {
			return nil, nil, err
		}
		constraints[i].Columns = keys
	}

	// 主键：WITHOUT ROWID 表的主键已经由 origin 为 pk 的索引给出，普通表的主键在这里给出。
	if !slices.ContainsFunc(constraints, func(c ConstraintStructure) bool { return c.Kind == ConstraintPrimary }) {
		step = "表 " + r.table + " 的主键"
		rows, err = r.query(step, "SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk", r.table)
		if err != nil {
			return nil, nil, err
		}
		var primary []string
		for rows.Next() {
			var name sql.NullString
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return nil, nil, rowError(step, err)
			}
			primary = append(primary, name.String)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		rows.Close()
		if len(primary) > 0 {
			constraints = append(constraints, ConstraintStructure{Kind: ConstraintPrimary, Columns: primary})
		}
	}

	// 外键：pragma_foreign_key_list 的 id 是一个外键在列表里的编号，多列的外键各占一行。
	step = "表 " + r.table + " 的外键"
	rows, err = r.query(step,
		"SELECT id, \"table\", \"from\", \"to\", on_delete FROM pragma_foreign_key_list(?) ORDER BY id, seq", r.table)
	if err != nil {
		return nil, nil, err
	}
	foreign := map[int64]int{}
	for rows.Next() {
		var (
			id                        sql.NullInt64
			table, from, to, onDelete sql.NullString
		)
		if err := rows.Scan(&id, &table, &from, &to, &onDelete); err != nil {
			rows.Close()
			return nil, nil, rowError(step, err)
		}
		index, seen := foreign[id.Int64]
		if !seen {
			constraints = append(constraints, ConstraintStructure{Kind: ConstraintForeign, ReferencedTable: table.String,
				OnDelete: strings.ToLower(onDelete.String)})
			index = len(constraints) - 1
			foreign[id.Int64] = index
		}
		c := &constraints[index]
		c.Columns = append(c.Columns, from.String)
		c.ReferencedColumns = append(c.ReferencedColumns, to.String)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, rowError(step, err)
	}
	rows.Close()

	// 检查约束。
	step = "表 " + r.table + " 的建表语句"
	var createTable sql.NullString
	if err := r.q.QueryRowContext(r.ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ? COLLATE NOCASE", r.table).
		Scan(&createTable); err != nil {
		return nil, nil, rowError(step, err)
	}
	checks, err := sqliteCheckConstraints(createTable.String)
	if err != nil {
		return nil, nil, fmt.Errorf("从表 %s 的建表语句里读出检查约束失败: %w", r.table, err)
	}
	constraints = append(constraints, checks...)
	return indexes, constraints, nil
}

// sqliteIndexKeys 读出名为 name 的索引的键与条件：普通列取 pragma_index_info 的 name，表达式索引的部分名字为空，
// 表达式取建索引语句里的原文；条件取建索引语句里 WHERE 之后的原文。
func (r *structureReader) sqliteIndexKeys(name string) (keys []string, condition string, err error) {
	step := "索引 " + name + " 的键"
	rows, err := r.query(step, "SELECT name FROM pragma_index_info(?) ORDER BY seqno", name)
	if err != nil {
		return nil, "", err
	}
	var columns []sql.NullString
	for rows.Next() {
		var column sql.NullString
		if err := rows.Scan(&column); err != nil {
			rows.Close()
			return nil, "", rowError(step, err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, "", rowError(step, err)
	}
	rows.Close()

	// 唯一约束背后的索引由 SQLite 建立，没有建索引语句，它的键都是普通列。
	step = "索引 " + name + " 的建索引语句"
	var create sql.NullString
	err = r.q.QueryRowContext(r.ctx, "SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ? COLLATE NOCASE", name).Scan(&create)
	if err == nil && !create.Valid {
		err = sql.ErrNoRows
	}
	if err == sql.ErrNoRows {
		for _, column := range columns {
			if !column.Valid {
				return nil, "", fmt.Errorf("索引 %s 没有建索引语句，而它的键里有表达式", name)
			}
			keys = append(keys, column.String)
		}
		return keys, "", nil
	}
	if err != nil {
		return nil, "", rowError(step, err)
	}
	parts, condition, err := sqliteIndexStatement(create.String)
	if err != nil {
		return nil, "", fmt.Errorf("索引 %s 的建索引语句读不出索引的项: %w", name, err)
	}
	if len(parts) != len(columns) {
		return nil, "", fmt.Errorf("索引 %s：建索引语句里有 %d 项，pragma_index_info 读出 %d 项", name, len(parts), len(columns))
	}
	for i, column := range columns {
		if column.Valid {
			keys = append(keys, column.String)
			continue
		}
		keys = append(keys, parts[i])
	}
	return keys, condition, nil
}

// sqliteIndexStatement 从建索引语句里取出索引各项的原文与 WHERE 之后的条件。它只按括号、字符串、带引号的名字与注释
// 的层次切分，不解释语句：第一个括号里的列表是索引的项，其后顶层的 WHERE 引出条件。
func sqliteIndexStatement(statement string) (parts []string, condition string, err error) {
	body, rest, err := sqliteParenthesized(statement)
	if err != nil {
		return nil, "", err
	}
	if parts, err = sqliteSplitTopLevel(body); err != nil {
		return nil, "", err
	}
	rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ";"))
	if rest == "" {
		return parts, "", nil
	}
	if !sqliteHasKeyword(rest, "where") {
		return nil, "", fmt.Errorf("索引的项之后是不认识的内容 %q", rest)
	}
	return parts, strings.TrimSpace(rest[len("where"):]), nil
}

// sqliteParenthesized 取出 text 里第一个顶层的左括号到与它配对的右括号之间的内容，以及右括号之后的余文；字符串、
// 带引号的名字与注释里的括号不算。建索引语句里索引名与表名都写在括号之外，第一个括号里就是索引的项。
func sqliteParenthesized(text string) (body string, rest string, err error) {
	start, depth := -1, 0
	for i := 0; i < len(text); {
		switch text[i] {
		case '\'', '"', '`':
			end, ok := sqliteSkipQuoted(text, i)
			if !ok {
				return "", "", fmt.Errorf("第 %d 个字符起的引号没有配对", i+1)
			}
			i = end
			continue
		case '[':
			if end := strings.IndexByte(text[i+1:], ']'); end >= 0 {
				i += end + 2
				continue
			}
		case '-':
			if strings.HasPrefix(text[i:], "--") {
				if end := strings.IndexByte(text[i:], '\n'); end >= 0 {
					i += end + 1
					continue
				}
				i = len(text)
				continue
			}
		case '/':
			if strings.HasPrefix(text[i:], "/*") {
				if end := strings.Index(text[i:], "*/"); end >= 0 {
					i += end + 2
					continue
				}
				i = len(text)
				continue
			}
		case '(':
			if depth == 0 {
				if start >= 0 {
					return text[start+1 : i], text[i+1:], nil
				}
				start = i
			}
			depth++
		case ')':
			if depth == 0 {
				return "", "", fmt.Errorf("第 %d 个字符的右括号没有配对", i+1)
			}
			depth--
			if depth == 0 {
				return text[start+1 : i], text[i+1:], nil
			}
		}
		i++
	}
	return "", "", errors.New("语句里没有括号括起来的内容")
}

// sqliteSkipQuoted 给出 text 里从 i 起的引号（单引号、双引号或反引号）到与它配对的引号之后的位置；引号里连续两个
// 同样的引号表示引号本身。
func sqliteSkipQuoted(text string, i int) (int, bool) {
	quote := text[i]
	for j := i + 1; j < len(text); j++ {
		if text[j] != quote {
			continue
		}
		if j+1 < len(text) && text[j+1] == quote {
			j++
			continue
		}
		return j + 1, true
	}
	return 0, false
}

// sqliteSplitTopLevel 把括号里的定义按顶层的逗号拆成各项，字符串、带引号的名字、注释与括号里的逗号不拆。
func sqliteSplitTopLevel(body string) ([]string, error) {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(body); {
		switch body[i] {
		case '\'', '"', '`':
			end, ok := sqliteSkipQuoted(body, i)
			if !ok {
				return nil, fmt.Errorf("第 %d 个字符起的引号没有配对", i+1)
			}
			i = end
			continue
		case '[':
			if end := strings.IndexByte(body[i+1:], ']'); end >= 0 {
				i += end + 2
				continue
			}
		case '-':
			if strings.HasPrefix(body[i:], "--") {
				if end := strings.IndexByte(body[i:], '\n'); end >= 0 {
					i += end + 1
					continue
				}
				i = len(body)
				continue
			}
		case '/':
			if strings.HasPrefix(body[i:], "/*") {
				if end := strings.Index(body[i:], "*/"); end >= 0 {
					i += end + 2
					continue
				}
				i = len(body)
				continue
			}
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(body[start:i]))
				start = i + 1
			}
		}
		i++
	}
	if last := strings.TrimSpace(body[start:]); last != "" {
		parts = append(parts, last)
	}
	return parts, nil
}

// sqliteCheckConstraints 从建表语句里读出检查约束：表级定义里的 CONSTRAINT 名字 CHECK (…) 与 CHECK (…)，以及列定义
// 里的 CHECK (…)。表达式取括号里的原文；没有写出名字的检查约束名字为空。
func sqliteCheckConstraints(createTable string) ([]ConstraintStructure, error) {
	body, _, err := sqliteParenthesized(createTable)
	if err != nil {
		return nil, err
	}
	parts, err := sqliteSplitTopLevel(body)
	if err != nil {
		return nil, err
	}
	var checks []ConstraintStructure
	for _, part := range parts {
		definition := strings.TrimSpace(part)
		// 关键字只在字符串、带引号的名字与注释之外找。
		masked := sqliteMask(definition)
		var name string
		if at := sqliteFindKeyword(masked, "constraint"); at >= 0 {
			end, word, err := sqliteWordEnd(definition, at+len("constraint"))
			if err != nil {
				return nil, err
			}
			name = word
			// 名字之后的部分：定义与遮掉字符串之后的文本按同样的位置切齐，关键字在遮掉的文本上找，表达式取原文。
			definition, masked = definition[end:], masked[end:]
		}
		at := sqliteFindKeywordFollowedByParen(masked, "check")
		if at < 0 {
			continue
		}
		expression, _, err := sqliteParenthesized(definition[at+len("check"):])
		if err != nil {
			return nil, fmt.Errorf("检查约束 %s 的表达式取不出来: %w", name, err)
		}
		checks = append(checks, ConstraintStructure{Name: name, Kind: ConstraintCheck, Check: strings.TrimSpace(expression)})
	}
	return checks, nil
}

// sqliteMask 把 text 里的字符串、带引号的名字与注释换成等长的空白：返回的文本只在括号与不带引号的词上与原文不同，
// 在它上面找关键字不会找到字符串里的词。
func sqliteMask(text string) string {
	masked := []byte(text)
	for i := 0; i < len(text); {
		var until int
		switch {
		case text[i] == '\'' || text[i] == '"' || text[i] == '`':
			end, ok := sqliteSkipQuoted(text, i)
			until = len(text)
			if ok {
				until = end
			}
		case text[i] == '[':
			until = len(text)
			if end := strings.IndexByte(text[i+1:], ']'); end >= 0 {
				until = i + end + 2
			}
		case strings.HasPrefix(text[i:], "--"):
			until = len(text)
			if end := strings.IndexByte(text[i:], '\n'); end >= 0 {
				until = i + end
			}
		case strings.HasPrefix(text[i:], "/*"):
			until = len(text)
			if end := strings.Index(text[i:], "*/"); end >= 0 {
				until = i + end + 2
			}
		default:
			i++
			continue
		}
		for ; i < until; i++ {
			masked[i] = ' '
		}
	}
	return string(masked)
}

// sqliteFindKeyword 给出 text 里第一个关键字 word 的位置：它前后都不是不带引号的名字里能出现的字符。没有时为 -1。
func sqliteFindKeyword(text, word string) int {
	for i := 0; i+len(word) <= len(text); i++ {
		if (i == 0 || !isSQLiteWordByte(text[i-1])) && strings.EqualFold(text[i:i+len(word)], word) &&
			(i+len(word) == len(text) || !isSQLiteWordByte(text[i+len(word)])) {
			return i
		}
	}
	return -1
}

// sqliteWordEnd 取出 text 里从 from 起的第一个词：带引号的名字取出引号里的内容，其余取到下一个空白。返回这个词与
// 它之后的位置；from 起只有空白时返回错误。
func sqliteWordEnd(text string, from int) (end int, word string, err error) {
	for from < len(text) && isSQLiteSpace(text[from]) {
		from++
	}
	if from >= len(text) {
		return 0, "", errors.New("CONSTRAINT 之后没有名字")
	}
	if strings.ContainsRune("`\"'", rune(text[from])) || text[from] == '[' {
		end, ok := sqliteSkipQuoted(text, from)
		if !ok {
			return 0, "", errors.New("CONSTRAINT 之后的引号没有配对")
		}
		return end, text[from+1 : end-1], nil
	}
	end = from
	for end < len(text) && !isSQLiteSpace(text[end]) {
		end++
	}
	return end, text[from:end], nil
}

// sqliteHasKeyword 报告 text 是不是以关键字 word 开头，关键字后面是空白或者到头。
func sqliteHasKeyword(text, word string) bool {
	if len(text) < len(word) || !strings.EqualFold(text[:len(word)], word) {
		return false
	}
	return len(text) == len(word) || isSQLiteSpace(text[len(word)])
}

// sqliteFindKeywordFollowedByParen 给出 text 里第一个后面紧跟左括号的关键字 word 的位置，没有时为 -1。
func sqliteFindKeywordFollowedByParen(text, word string) int {
	for i := 0; i+len(word) <= len(text); i++ {
		if (i == 0 || !isSQLiteWordByte(text[i-1])) && strings.EqualFold(text[i:i+len(word)], word) &&
			(i+len(word) == len(text) || !isSQLiteWordByte(text[i+len(word)])) {
			j := i + len(word)
			for ; j < len(text) && isSQLiteSpace(text[j]); j++ {
			}
			if j < len(text) && text[j] == '(' {
				return i
			}
		}
	}
	return -1
}

// isSQLiteSpace 报告 c 是不是空白。
func isSQLiteSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// isSQLiteWordByte 报告 c 能不能出现在不带引号的名字里。
func isSQLiteWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}
