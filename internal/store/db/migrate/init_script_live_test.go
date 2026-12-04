package dbmigrate

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
)

// TestLiveInitScriptsBuildCanonicalStructure 守住版本 1 初始脚本建出的结构与启动建出的一致：先在空库上以主节点
// 身份执行 InitDB，读出应用表的结构作为规范结构（版本表 schema_migrations 是执行器的系统表，不在其中）；再在空库
// 上按顺序逐条执行内嵌的版本 1 脚本（主库轨道、日志库轨道各用一个空库），读出结构并与规范结构比较。日志库轨道
// 建出的只有 logs 表，与规范结构里的 logs 表比较。
//
// 比较的口径：表、列、索引的名字，列的类型、可空性、自增与主键，索引的唯一性、列的先后与条件，默认值取去掉
// 类型转换之后的值；不比较列的先后顺序。达梦上建表时没有写名字的主键约束与它背后的索引由实例命名，每次建表
// 的名字都不同，所以约束按「表、约束类型、列」识别，不按名字识别。
func TestLiveInitScriptsBuildCanonicalStructure(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	canonical := readAppStructure(t, dbstore.DB.DB, target.Kind)

	t.Run("主库轨道", func(t *testing.T) {
		assertInitStructure(t, canonical, buildByInitScript(t, target.Kind, initTrackMain))
	})
	t.Run("日志库轨道", func(t *testing.T) {
		got := buildByInitScript(t, target.Kind, initTrackLog)
		assertInitStructure(t, initLinesOfTable(canonical, "logs"), got)
	})
}

// buildByInitScript 在空库上按顺序逐条执行 kind 库、track 轨道的版本 1 脚本，返回建出的结构。
// 语句逐条单独执行：这里核对的是脚本建出的结构，放进事务、加锁都是执行器的职责。
func buildByInitScript(t *testing.T, kind dialect.Kind, track string) []string {
	t.Helper()
	storetest.Boot(t)
	g := storetest.MainDB(t)
	for i, statement := range initScriptStatements(t, kind, track) {
		if err := g.Exec(statement).Error; err != nil {
			t.Fatalf("%s 库上执行 %s 轨道版本 1 脚本的第 %d 条语句失败: %v\n语句: %s", kind, track, i+1, err, statement)
		}
	}
	return readInitStructure(t, g, kind)
}

// assertInitStructure 断言 got 与 want 逐项相同，不同时列出缺少的项（只在 want 里）与多出的项（只在 got 里）。
func assertInitStructure(t *testing.T, want, got []string) {
	t.Helper()
	missing, extra := diffInitLines(want, got)
	if len(missing) == 0 && len(extra) == 0 {
		return
	}
	t.Errorf("脚本建出的结构与规范结构不一致：缺少 %d 项，多出 %d 项\n缺少:\n%s\n多出:\n%s",
		len(missing), len(extra), strings.Join(missing, "\n"), strings.Join(extra, "\n"))
}

// diffInitLines 比较两组结构文本行，返回只在 want 里与只在 got 里的行，各自排好序。
func diffInitLines(want, got []string) (missing, extra []string) {
	count := map[string]int{}
	for _, line := range want {
		count[line]++
	}
	for _, line := range got {
		count[line]--
	}
	for line, n := range count {
		switch {
		case n > 0:
			missing = append(missing, line)
		case n < 0:
			extra = append(extra, line)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return missing, extra
}

// initLinesOfTable 取出 lines 里属于表 table 的行：表本身与它的列、索引、约束。
func initLinesOfTable(lines []string, table string) []string {
	prefixes := []string{"列 " + table + ".", "索引 " + table + ".", "约束 " + table + "."}
	var out []string
	for _, line := range lines {
		if line == "表 "+table || slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) }) {
			out = append(out, line)
		}
	}
	return out
}

// initNone 是结构文本行里表示「没有」的写法：没有默认值，或索引没有条件。
const initNone = "无"

// initTableLine 是一张表的结构文本行。
func initTableLine(table string) string {
	return "表 " + table
}

// initColumnLine 是一列的结构文本行，def 是 initDefault 给出的默认值写法。
func initColumnLine(table, name, typ string, nullable bool, def string, identity, primary bool) string {
	return fmt.Sprintf("列 %s.%s 类型=%s 可空=%t 默认值=%s 自增=%t 主键=%t", table, name, typ, nullable, def, identity, primary)
}

// initIndexLine 是一个索引的结构文本行，predicate 是部分索引的条件，没有条件时为空串。
func initIndexLine(table, name string, unique bool, columns []string, predicate string) string {
	if predicate == "" {
		predicate = initNone
	}
	return fmt.Sprintf("索引 %s.%s 唯一=%t 列=[%s] 条件=%s", table, name, unique, strings.Join(columns, ","), predicate)
}

// initConstraintLine 是一个约束的结构文本行，kind 是 PRIMARY KEY、UNIQUE 或 FOREIGN KEY。
func initConstraintLine(table, kind string, columns []string) string {
	return fmt.Sprintf("约束 %s.%s 列=[%s]", table, kind, strings.Join(columns, ","))
}

// initPGCast 匹配 PostgreSQL 系默认值文本里的类型转换：两个冒号之后是类型名，类型名可以带模式名，
// 可以是双引号括起来的标识符，也可以是 character varying 这类由两个词组成的写法。
var initPGCast = regexp.MustCompile(`::(?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:"[^"]*"|[A-Za-z_][A-Za-z0-9_]*(?:\s+(?:varying|precision))?)`)

// normalizeInitDefault 返回默认值去掉类型转换之后的值：PostgreSQL 系的默认值文本带「::类型」的转换，
// 同一个值随列的类型写成 text 或 character varying 等不同的类型，其余数据库按系统目录报告的文本。
func normalizeInitDefault(family dialect.Family, def string) string {
	if family != dialect.FamilyPostgreSQL {
		return def
	}
	return strings.TrimSpace(initPGCast.ReplaceAllString(def, ""))
}

// initRow 是系统目录查询返回的一行，列名统一成小写。
type initRow map[string]any

// text 返回 key 上取值的文本，取值为空值时返回空串。
func (r initRow) text(key string) string {
	switch v := r[key].(type) {
	case nil:
		return ""
	case []byte:
		return string(v)
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// defined 报告 key 上的取值不是空值。
func (r initRow) defined(key string) bool {
	return r[key] != nil
}

// truthy 报告 key 上的布尔取值：布尔按自身，整数与整数文本按是否为零。
func (r initRow) truthy(key string) bool {
	switch v := r[key].(type) {
	case nil:
		return false
	case bool:
		return v
	}
	n, err := strconv.ParseInt(strings.TrimSpace(r.text(key)), 10, 64)
	if err != nil {
		panic(fmt.Sprintf("系统目录的列 %s 的取值 %#v 不是布尔或整数", key, r[key]))
	}
	return n != 0
}

// initQuery 在 g 上执行一条读系统目录的查询，返回全部行。
func initQuery(t *testing.T, g *gorm.DB, what, sql string, args ...any) []initRow {
	t.Helper()
	raw := []map[string]any{}
	if err := g.Raw(sql, args...).Scan(&raw).Error; err != nil {
		t.Fatalf("%s失败: %v", what, err)
	}
	rows := make([]initRow, 0, len(raw))
	for _, r := range raw {
		row := make(initRow, len(r))
		for key, value := range r {
			row[strings.ToLower(key)] = value
		}
		rows = append(rows, row)
	}
	return rows
}

// initColumnLists 把带有 object（对象）与 col（列）两列的行归并成每个对象的列清单，列的先后保持行的先后。
func initColumnLists(rows []initRow) map[string][]string {
	lists := map[string][]string{}
	for _, row := range rows {
		object := row.text("object")
		lists[object] = append(lists[object], row.text("col"))
	}
	return lists
}

// initDefault 返回 row 上 key 这一列的默认值在结构文本行里的写法：没有默认值时是「无」，
// 否则是去掉类型转换之后的默认值。
func initDefault(family dialect.Family, row initRow, key string) string {
	if !row.defined(key) {
		return initNone
	}
	return normalizeInitDefault(family, row.text(key))
}

// initPredicate 取出建索引语句里 WHERE 之后的条件，没有 WHERE 时返回空串。
func initPredicate(ddl string) string {
	i := strings.Index(strings.ToUpper(ddl), " WHERE ")
	if i < 0 {
		return ""
	}
	return ddl[i+len(" WHERE "):]
}

// initFamily 返回 kind 所属的方言家族。
func initFamily(t *testing.T, kind dialect.Kind) dialect.Family {
	t.Helper()
	d, err := dialect.For(kind)
	if err != nil {
		t.Fatalf("数据库种类 %q 没有登记方言: %v", string(kind), err)
	}
	return d.Family()
}

// readInitStructure 读出 g 所连数据库的当前模式（SQLite 是整个库）里的全部表及其列、索引与约束，
// 返回排好序的结构文本行。
func readInitStructure(t *testing.T, g *gorm.DB, kind dialect.Kind) []string {
	t.Helper()
	family := initFamily(t, kind)
	var lines []string
	switch kind {
	case dialect.SQLite:
		lines = readInitSQLite(t, g)
	case dialect.MySQL:
		lines = readInitMySQL(t, g)
	case dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase:
		lines = readInitPostgreSQL(t, g, family)
	case dialect.Dameng:
		lines = readInitDameng(t, g)
	default:
		t.Fatalf("读取结构：没有登记数据库种类 %q", string(kind))
	}
	slices.Sort(lines)
	return lines
}

// readInitSQLite 读出 SQLite 库的结构。名称以 sqlite_ 开头的对象是 SQLite 自己的内部表，不属于结构。
func readInitSQLite(t *testing.T, g *gorm.DB) []string {
	t.Helper()
	const own = " AND name NOT LIKE 'sqlite!_%' ESCAPE '!'"
	var lines []string
	for _, row := range initQuery(t, g, "列出 SQLite 的数据表", "SELECT name FROM sqlite_master WHERE type = 'table'"+own) {
		lines = append(lines, initTableLine(row.text("name")))
	}
	ddl := map[string]string{}
	for _, row := range initQuery(t, g, "读取 SQLite 的建对象语句", "SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL"+own) {
		ddl[row.text("name")] = row.text("sql")
	}
	for _, row := range initQuery(t, g, "读取 SQLite 的列", `SELECT m.name AS table_name, p.name AS name, p.type AS type, p."notnull" AS not_null, p.dflt_value AS dflt, p.pk AS pk
		FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite!_%' ESCAPE '!' ORDER BY m.name, p.cid`) {
		table, name := row.text("table_name"), row.text("name")
		// AUTOINCREMENT 只能写在 INTEGER PRIMARY KEY 的列上：所在表的建表语句里有它、这一列又是主键时，这一列自增。
		identity := row.truthy("pk") && strings.Contains(ddl[table], "AUTOINCREMENT")
		lines = append(lines, initColumnLine(table, name, row.text("type"), !row.truthy("not_null"),
			initDefault(dialect.FamilySQLite, row, "dflt"), identity, row.truthy("pk")))
	}
	indexColumns := initColumnLists(initQuery(t, g, "读取 SQLite 索引的列", `SELECT il.name AS object, ii.name AS col
		FROM sqlite_master m JOIN pragma_index_list(m.name) il JOIN pragma_index_info(il.name) ii
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite!_%' ESCAPE '!' ORDER BY il.name, ii.seqno`))
	for _, row := range initQuery(t, g, "读取 SQLite 的索引", `SELECT m.name AS table_name, il.name AS name, il."unique" AS is_unique, il.origin AS origin
		FROM sqlite_master m JOIN pragma_index_list(m.name) il
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite!_%' ESCAPE '!'`) {
		table, name := row.text("table_name"), row.text("name")
		switch origin := row.text("origin"); origin {
		case "c":
			lines = append(lines, initIndexLine(table, name, row.truthy("is_unique"), indexColumns[name], initPredicate(ddl[name])))
		case "u":
			lines = append(lines, initConstraintLine(table, "UNIQUE", indexColumns[name]))
		case "pk":
			lines = append(lines, initConstraintLine(table, "PRIMARY KEY", indexColumns[name]))
		default:
			t.Fatalf("SQLite 索引 %s 的来源 origin 是没有登记的取值 %q", name, origin)
		}
	}
	return lines
}

// readInitMySQL 读出 MySQL 当前库的结构。索引与约束共用一个名字空间：主键、唯一约束与外键背后的索引
// 与约束同名，按约束识别；其余索引是普通的索引。
func readInitMySQL(t *testing.T, g *gorm.DB) []string {
	t.Helper()
	var lines []string
	for _, row := range initQuery(t, g, "列出 MySQL 的数据表", "SELECT TABLE_NAME AS table_name FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE'") {
		lines = append(lines, initTableLine(row.text("table_name")))
	}
	for _, row := range initQuery(t, g, "读取 MySQL 的列", `SELECT TABLE_NAME AS table_name, COLUMN_NAME AS name, COLUMN_TYPE AS type, IS_NULLABLE AS nullable, COLUMN_DEFAULT AS dflt, EXTRA AS extra, COLUMN_KEY AS column_key
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME, ORDINAL_POSITION`) {
		lines = append(lines, initColumnLine(row.text("table_name"), row.text("name"), row.text("type"), row.text("nullable") == "YES",
			initDefault(dialect.FamilyMySQL, row, "dflt"), strings.Contains(row.text("extra"), "auto_increment"), row.text("column_key") == "PRI"))
	}
	indexColumns := initColumnLists(initQuery(t, g, "读取 MySQL 索引的列", `SELECT CONCAT(TABLE_NAME, '.', INDEX_NAME) AS object, COLUMN_NAME AS col
		FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`))
	constraints := map[string]string{}
	for _, row := range initQuery(t, g, "读取 MySQL 的约束", "SELECT TABLE_NAME AS table_name, CONSTRAINT_NAME AS name, CONSTRAINT_TYPE AS kind FROM information_schema.TABLE_CONSTRAINTS WHERE TABLE_SCHEMA = DATABASE()") {
		constraints[row.text("table_name")+"."+row.text("name")] = row.text("kind")
	}
	for _, row := range initQuery(t, g, "读取 MySQL 的索引", "SELECT DISTINCT TABLE_NAME AS table_name, INDEX_NAME AS name, NON_UNIQUE AS non_unique FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE()") {
		table, name := row.text("table_name"), row.text("name")
		object := table + "." + name
		if kind, ok := constraints[object]; ok {
			lines = append(lines, initConstraintLine(table, kind, indexColumns[object]))
			continue
		}
		lines = append(lines, initIndexLine(table, name, !row.truthy("non_unique"), indexColumns[object], ""))
	}
	return lines
}

// readInitPostgreSQL 读出 PostgreSQL、openGauss、金仓当前模式的结构。列的类型取 format_type 的文本；
// 主键、唯一约束与外键约束各由一个索引支撑，按 pg_constraint 登记的对应关系把索引分成约束与普通的索引。
func readInitPostgreSQL(t *testing.T, g *gorm.DB, family dialect.Family) []string {
	t.Helper()
	var lines []string
	for _, row := range initQuery(t, g, "列出 PostgreSQL 系的数据表", "SELECT c.relname AS table_name FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = current_schema() AND c.relkind IN ('r','p')") {
		lines = append(lines, initTableLine(row.text("table_name")))
	}
	indexes := initQuery(t, g, "读取 PostgreSQL 系的索引", `SELECT t.relname AS table_name, i.relname AS name, x.indisunique AS is_unique, pg_get_expr(x.indpred, x.indrelid) AS predicate,
		(SELECT string_agg(a.attname, ',' ORDER BY k.ord) FROM unnest(x.indkey::smallint[]) WITH ORDINALITY AS k(attnum, ord)
			JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum) AS cols
		FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema() ORDER BY t.relname, i.relname`)
	constraints := map[string]string{}
	kinds := map[string]string{"p": "PRIMARY KEY", "u": "UNIQUE", "f": "FOREIGN KEY"}
	for _, row := range initQuery(t, g, "读取 PostgreSQL 系的约束", `SELECT c.relname AS table_name, ci.relname AS name, con.contype AS kind
		FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class ci ON ci.oid = con.conindid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()`) {
		kind, ok := kinds[row.text("kind")]
		if !ok {
			t.Fatalf("PostgreSQL 系的约束 %s 的类型 contype 是没有登记的取值 %q", row.text("name"), row.text("kind"))
		}
		constraints[row.text("table_name")+"."+row.text("name")] = kind
	}
	primary := map[string]bool{}
	for _, row := range indexes {
		if constraints[row.text("table_name")+"."+row.text("name")] == "PRIMARY KEY" {
			for _, column := range strings.Split(row.text("cols"), ",") {
				primary[row.text("table_name")+"."+column] = true
			}
		}
	}
	for _, row := range initQuery(t, g, "读取 PostgreSQL 系的列", `SELECT c.relname AS table_name, a.attname AS name, format_type(a.atttypid, a.atttypmod) AS type, a.attnotnull AS notnull, pg_get_expr(d.adbin, d.adrelid) AS dflt
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE n.nspname = current_schema() AND c.relkind IN ('r','p') AND a.attnum > 0 AND NOT a.attisdropped ORDER BY c.relname, a.attnum`) {
		table, name := row.text("table_name"), row.text("name")
		def := initDefault(family, row, "dflt")
		// bigserial 列的自增由序列的默认值表达。
		lines = append(lines, initColumnLine(table, name, row.text("type"), !row.truthy("notnull"), def,
			strings.Contains(def, "nextval("), primary[table+"."+name]))
	}
	for _, row := range indexes {
		table, name := row.text("table_name"), row.text("name")
		columns := strings.Split(row.text("cols"), ",")
		if kind, ok := constraints[table+"."+name]; ok {
			lines = append(lines, initConstraintLine(table, kind, columns))
			continue
		}
		lines = append(lines, initIndexLine(table, name, row.truthy("is_unique"), columns, row.text("predicate")))
	}
	return lines
}

// readInitDameng 读出达梦当前模式的结构。ALL_INDEXES 里每张表各有一行 INDEX_TYPE 为 CLUSTER 的记录，
// 它是表数据自己的聚集索引，不是索引对象，不读。列的类型由 DATA_TYPE、CHAR_USED、CHAR_LENGTH、
// DATA_PRECISION、DATA_SCALE 共同确定；自增列没有系统目录视图，从建表语句里的 IDENTITY 读出。
func readInitDameng(t *testing.T, g *gorm.DB) []string {
	t.Helper()
	schema := "SYS_CONTEXT('USERENV','CURRENT_SCHEMA')"
	var lines []string
	tables := make([]string, 0, 32)
	for _, row := range initQuery(t, g, "列出达梦的数据表", "SELECT TABLE_NAME AS \"table_name\" FROM ALL_TABLES WHERE OWNER = "+schema) {
		tables = append(tables, row.text("table_name"))
		lines = append(lines, initTableLine(row.text("table_name")))
	}
	indexColumns := initColumnLists(initQuery(t, g, "读取达梦索引的列", "SELECT TABLE_NAME || '.' || INDEX_NAME AS \"object\", COLUMN_NAME AS \"col\" FROM ALL_IND_COLUMNS WHERE TABLE_OWNER = "+schema+" ORDER BY TABLE_NAME, INDEX_NAME, COLUMN_POSITION"))
	constraints := map[string]string{}
	kinds := map[string]string{"P": "PRIMARY KEY", "U": "UNIQUE", "R": "FOREIGN KEY"}
	for _, row := range initQuery(t, g, "读取达梦的约束", "SELECT TABLE_NAME AS \"table_name\", CONSTRAINT_NAME AS \"name\", CONSTRAINT_TYPE AS \"kind\", INDEX_NAME AS \"index_name\" FROM ALL_CONSTRAINTS WHERE OWNER = "+schema) {
		kind, ok := kinds[row.text("kind")]
		if !ok {
			t.Fatalf("达梦的约束 %s 的类型 CONSTRAINT_TYPE 是没有登记的取值 %q", row.text("name"), row.text("kind"))
		}
		constraints[row.text("table_name")+"."+row.text("index_name")] = kind
	}
	primary := map[string]bool{}
	for object, kind := range constraints {
		if kind == "PRIMARY KEY" {
			for _, column := range indexColumns[object] {
				primary[object[:strings.IndexByte(object, '.')]+"."+column] = true
			}
		}
	}
	identity := map[string]bool{}
	for _, table := range tables {
		rows := initQuery(t, g, "读取达梦表 "+table+" 的建表语句", "SELECT DBMS_METADATA.GET_DDL('TABLE', ?, "+schema+") AS \"ddl\" FROM DUAL", table)
		if len(rows) != 1 {
			t.Fatalf("读取达梦表 %s 的建表语句：返回 %d 行，应为 1 行", table, len(rows))
		}
		for _, line := range strings.Split(rows[0].text("ddl"), "\n") {
			if fields := strings.Fields(line); strings.Contains(strings.ToUpper(line), "IDENTITY(") && len(fields) > 0 {
				identity[table+"."+strings.Trim(fields[0], "\"")] = true
			}
		}
	}
	for _, row := range initQuery(t, g, "读取达梦的列", "SELECT TABLE_NAME AS \"table_name\", COLUMN_NAME AS \"name\", DATA_TYPE AS \"data_type\", CHAR_USED AS \"char_used\", CHAR_LENGTH AS \"char_length\", DATA_PRECISION AS \"data_precision\", DATA_SCALE AS \"data_scale\", NULLABLE AS \"nullable\", DATA_DEFAULT AS \"dflt\" FROM ALL_TAB_COLUMNS WHERE OWNER = "+schema+" ORDER BY TABLE_NAME, COLUMN_ID") {
		table, name := row.text("table_name"), row.text("name")
		typ := fmt.Sprintf("%s(字符语义=%s,字符长度=%s,精度=%s,小数位=%s)", row.text("data_type"), row.text("char_used"),
			row.text("char_length"), row.text("data_precision"), row.text("data_scale"))
		def := initNone
		if row.defined("dflt") {
			def = strings.TrimSpace(row.text("dflt"))
		}
		lines = append(lines, initColumnLine(table, name, typ, row.text("nullable") == "Y", def, identity[table+"."+name], primary[table+"."+name]))
	}
	for _, row := range initQuery(t, g, "读取达梦的索引", "SELECT TABLE_NAME AS \"table_name\", INDEX_NAME AS \"name\", UNIQUENESS AS \"uniqueness\" FROM ALL_INDEXES WHERE TABLE_OWNER = "+schema+" AND INDEX_TYPE <> 'CLUSTER'") {
		table, name := row.text("table_name"), row.text("name")
		object := table + "." + name
		if kind, ok := constraints[object]; ok {
			lines = append(lines, initConstraintLine(table, kind, indexColumns[object]))
			continue
		}
		lines = append(lines, initIndexLine(table, name, row.text("uniqueness") == "UNIQUE", indexColumns[object], ""))
	}
	return lines
}
