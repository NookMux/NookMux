package dbschema

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// 版本行的状态是系统表 state 列的取值。StateDone 是执行完的版本：版本 0 的基线行、执行成功的版本与不执行而直接
// 记为已应用的版本；StateRunning 是开始执行、还没有执行完的版本（见 migrationRun 的 writeRunning）。
const (
	StateDone    = "done"
	StateRunning = "running"
)

// stateColumn 是系统表里记录版本行状态的列名。
const stateColumn = "state"

// systemColumn 是系统表的一个列：name 是列名，各类数据库上的类型分四栏给出（PostgreSQL、openGauss、金仓共用
// 一栏）。系统表不带检查约束，每一列都是 NOT NULL；状态列另带默认值 StateDone。
type systemColumn struct {
	name   string
	pg     string
	mysql  string
	sqlite string
	dameng string
}

// systemColumns 按建表语句里的先后顺序给出系统表里记录版本本身的列，状态列排在它们之后（见 migrationsTableDDL）。
// applied_at 是整数秒（Unix 秒）。
var systemColumns = []systemColumn{
	{name: "track", pg: "varchar(16)", mysql: "varchar(16)", sqlite: "text", dameng: "varchar(16 CHAR)"},
	{name: "version", pg: "bigint", mysql: "bigint", sqlite: "integer", dameng: "bigint"},
	{name: "name", pg: "varchar(255)", mysql: "varchar(255)", sqlite: "text", dameng: "varchar(255 CHAR)"},
	{name: "checksum", pg: "varchar(64)", mysql: "varchar(64)", sqlite: "text", dameng: "varchar(64 CHAR)"},
	{name: "rollback_safe", pg: "boolean", mysql: "tinyint(1)", sqlite: "boolean", dameng: "bit"},
	{name: "applied_at", pg: "bigint", mysql: "bigint", sqlite: "integer", dameng: "bigint"},
	{name: "execution_ms", pg: "bigint", mysql: "bigint", sqlite: "integer", dameng: "bigint"},
}

// typeFor 给出这一列在 kind 这个数据库上的类型。
func (c systemColumn) typeFor(kind dialect.Kind) string {
	switch {
	case isPostgresFamily(kind):
		return c.pg
	case kind == dialect.MySQL:
		return c.mysql
	case kind == dialect.SQLite:
		return c.sqlite
	default:
		return c.dameng
	}
}

// columnType 给出系统表里名为 name 的列在 kind 这个数据库上的类型。
func columnType(kind dialect.Kind, name string) string {
	for _, c := range systemColumns {
		if c.name == name {
			return c.typeFor(kind)
		}
	}
	panic(fmt.Sprintf("dbschema: 系统表 %s 没有列 %s", MigrationsTable, name))
}

// stateColumnType 给出状态列在 kind 这个数据库上的类型。
func stateColumnType(kind dialect.Kind) string {
	switch {
	case isPostgresFamily(kind), kind == dialect.MySQL:
		return "varchar(8)"
	case kind == dialect.SQLite:
		return "text"
	default:
		return "varchar(8 CHAR)"
	}
}

// quoteIdent 给出 name 在 kind 这个数据库上加引号的写法：MySQL 与 SQLite 用反引号，其余四个用双引号。系统表的
// 建表语句、升级语句与读写语句里的标识符一律经它引用，名字写成小写。
func quoteIdent(kind dialect.Kind, name string) string {
	d, err := dialect.For(kind)
	if err != nil {
		panic(fmt.Sprintf("dbschema: 不支持的数据库种类 %q", string(kind)))
	}
	return d.Quote(name)
}

// mysqlMigrationsCollation 是 MySQL 上系统表与它的字符列的排序规则：系统表里记着版本名称与校验和，按字节比较。
const mysqlMigrationsCollation = "utf8mb4_0900_bin"

// mysqlMigrationsCharColumns 是 MySQL 上系统表的三个字符列，升级系统表时把它们的排序规则改成
// mysqlMigrationsCollation。
var mysqlMigrationsCharColumns = []string{"track", "name", "checksum"}

// migrationsTableDDL 给出 kind 这个数据库上建系统表的语句。表名、列名与主键约束名都是小写并按数据库加引号；
// 主键约束在 PostgreSQL 系与达梦上命名为 pk_schema_migrations，在 MySQL 与 SQLite 上由数据库命名。
func migrationsTableDDL(kind dialect.Kind) string {
	lines := make([]string, 0, len(systemColumns)+2)
	for _, c := range systemColumns {
		lines = append(lines, quoteIdent(kind, c.name)+" "+c.typeFor(kind)+" NOT NULL")
	}
	lines = append(lines, quoteIdent(kind, stateColumn)+" "+stateColumnType(kind)+" NOT NULL DEFAULT '"+StateDone+"'")
	track, version := quoteIdent(kind, "track"), quoteIdent(kind, "version")
	if kind == dialect.MySQL || kind == dialect.SQLite {
		lines = append(lines, "PRIMARY KEY ("+track+", "+version+")")
	} else {
		lines = append(lines, "CONSTRAINT "+quoteIdent(kind, "pk_"+MigrationsTable)+" PRIMARY KEY ("+track+", "+version+")")
	}
	options := ""
	if kind == dialect.MySQL {
		options = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=" + mysqlMigrationsCollation
	}
	return "CREATE TABLE " + quoteIdent(kind, MigrationsTable) + " (\n" + strings.Join(lines, ",\n") + "\n)" + options
}

// migrationsTableUpgrade 给出 kind 这个数据库上把系统表升级到当前结构的语句，按执行的先后排列。它只在表里没有
// state 列时执行：补上 state 列，已有的列保持建表时的类型；MySQL 上另把三个字符列逐个改成带排序规则的完整定义并
// 写出表选项，不用 CONVERT TO CHARACTER SET（它会把 TEXT 改成 MEDIUMTEXT）。
func migrationsTableUpgrade(kind dialect.Kind) []string {
	table, state := quoteIdent(kind, MigrationsTable), quoteIdent(kind, stateColumn)
	defaultValue := " NOT NULL DEFAULT '" + StateDone + "'"
	switch kind {
	case dialect.MySQL:
		var columns []string
		for _, name := range mysqlMigrationsCharColumns {
			columns = append(columns, "MODIFY COLUMN "+quoteIdent(kind, name)+" "+columnType(kind, name)+" COLLATE "+mysqlMigrationsCollation+" NOT NULL")
		}
		return []string{
			"ALTER TABLE " + table + " ADD COLUMN " + state + " varchar(8) COLLATE " + mysqlMigrationsCollation + defaultValue,
			"ALTER TABLE " + table + "\n  " + strings.Join(columns, ",\n  ") + ",\n  DEFAULT CHARACTER SET = utf8mb4 COLLATE = " + mysqlMigrationsCollation,
		}
	case dialect.SQLite:
		return []string{"ALTER TABLE " + table + " ADD COLUMN " + state + " text" + defaultValue}
	case dialect.Dameng:
		return []string{"ALTER TABLE " + table + " ADD COLUMN " + state + " varchar(8 CHAR)" + defaultValue}
	default:
		return []string{"ALTER TABLE " + table + " ADD COLUMN " + state + " varchar(8)" + defaultValue}
	}
}

// ensureMigrationsTable 让系统表处于当前的结构：表不存在时按 migrationsTableDDL 建出它；表存在而没有 state 列
// 时执行 migrationsTableUpgrade，把已有的系统表升级到当前的结构（已有的行得到状态 done）。表已经有 state 列时
// 不发出任何语句，第二次启动起不再有针对系统表的 DDL。调用方已经持有迁移锁，并发启动的副本不会同时建表或升级。
// logf 输出进度日志：建出系统表与升级系统表时各输出一行。failed 把一个步骤的出错写成错误：第一个实参说明这个
// 步骤，第二个实参是这个步骤里出错的语句返回的错误。
func ensureMigrationsTable(ctx context.Context, x execer, guards *guardQueries, logf logFunc, failed func(step string, err error) error) error {
	exists, err := guards.HasTable(MigrationsTable)
	if err != nil {
		return failed("确认系统表 "+MigrationsTable+" 是否存在", err)
	}
	if !exists {
		if _, err := x.ExecContext(ctx, migrationsTableDDL(guards.kind)); err != nil {
			return failed("建系统表 "+MigrationsTable, err)
		}
		logf("迁移：建出系统表 %s", MigrationsTable)
		return nil
	}
	hasState, err := guards.HasColumn(MigrationsTable, stateColumn)
	if err != nil {
		return failed("确认系统表 "+MigrationsTable+" 有没有 "+stateColumn+" 列", err)
	}
	if hasState {
		return nil
	}
	upgrade := migrationsTableUpgrade(guards.kind)
	logf("迁移：系统表 %s 还没有 %s 列，升级系统表（%d 条语句）", MigrationsTable, stateColumn, len(upgrade))
	for i, statement := range upgrade {
		if _, err := x.ExecContext(ctx, statement); err != nil {
			return failed(fmt.Sprintf("升级系统表 %s 的第 %d 条语句", MigrationsTable, i+1), err)
		}
	}
	return nil
}

// rowValue 是要写进版本表的一行。
type rowValue struct {
	version      int
	name         string
	checksum     string
	rollbackSafe bool
	appliedAt    int64
	executionMs  int64
	// running 为 true 时这一行是开始执行时写入的状态为 running 的版本行；为 false 时写入的版本行的状态是 done。
	running bool
}

// state 给出写入这一行时的状态。
func (row rowValue) state() string {
	if row.running {
		return StateRunning
	}
	return StateDone
}

// rollbackSafeValue 给出 rollback_safe 写入版本表时的绑定值：PostgreSQL 系的列是 boolean，绑定布尔值；
// 其余数据库上绑定 1 或 0。
func rollbackSafeValue(kind dialect.Kind, safe bool) any {
	if isPostgresFamily(kind) {
		return safe
	}
	if safe {
		return int64(1)
	}
	return int64(0)
}

// versionRowStep 给出写入一行版本记录这个步骤的说明。
func versionRowStep(track Track, row rowValue) string {
	return fmt.Sprintf("写入轨道 %s 的版本 %d（%s）的版本行", track, row.version, row.name)
}

// insertVersionRow 执行写入一行版本记录的语句，返回数据库的错误。这一行以 row.state 记下的状态写入。
func insertVersionRow(ctx context.Context, x execer, kind dialect.Kind, track Track, row rowValue) error {
	names := make([]string, 0, len(systemColumns)+1)
	for _, c := range systemColumns {
		names = append(names, quoteIdent(kind, c.name))
	}
	names = append(names, quoteIdent(kind, stateColumn))
	_, err := x.ExecContext(ctx,
		"INSERT INTO "+quoteIdent(kind, MigrationsTable)+" ("+strings.Join(names, ", ")+") VALUES ("+placeholders(kind, len(names), ", ")+")",
		string(track), row.version, row.name, row.checksum, rollbackSafeValue(kind, row.rollbackSafe), row.appliedAt, row.executionMs, row.state())
	return err
}

// updateVersionRow 执行改写库里已有的一行版本记录的语句：状态取 row 的状态，并写入应用时间与耗时，返回数据库的错误。
// 它用于库里已经有这个版本的 running 行的场合：版本重新开始执行时改写开始时间，执行完时把状态改成 done。
func updateVersionRow(ctx context.Context, x execer, kind dialect.Kind, track Track, row rowValue) error {
	set := ""
	for i, name := range []string{stateColumn, "applied_at", "execution_ms"} {
		if i > 0 {
			set += ", "
		}
		set += quoteIdent(kind, name) + " = " + numberedPlaceholders(kind, i+1, 1, "")
	}
	_, err := x.ExecContext(ctx,
		"UPDATE "+quoteIdent(kind, MigrationsTable)+" SET "+set+
			" WHERE "+quoteIdent(kind, "track")+" = "+numberedPlaceholders(kind, 4, 1, "")+
			" AND "+quoteIdent(kind, "version")+" = "+numberedPlaceholders(kind, 5, 1, ""),
		row.state(), row.appliedAt, row.executionMs, string(track), row.version)
	return err
}

// boolValue 从 rollback_safe 列读出布尔值。各库的驱动给出的类型不同：PostgreSQL 系是布尔值，SQLite 与
// 达梦是整数或字节串，MySQL 是整数或布尔值；0 是 false，其余取值是 true。
type boolValue bool

// Scan 按 sql.Scanner 的约定读取 rollback_safe 列。
func (b *boolValue) Scan(value any) error {
	switch v := value.(type) {
	case bool:
		*b = boolValue(v)
	case []byte:
		if len(v) != 1 || (v[0] != '0' && v[0] != '1') {
			return fmt.Errorf("rollback_safe 列的取值 %q 不是布尔值", v)
		}
		*b = v[0] == '1'
	case string:
		if v != "0" && v != "1" {
			return fmt.Errorf("rollback_safe 列的取值 %q 不是布尔值", v)
		}
		*b = v == "1"
	default:
		// 整数的宽度随驱动不同：达梦的 BIT 列是 int8，MySQL 是 int64。
		number := reflect.ValueOf(value)
		switch number.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			*b = number.Int() != 0
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			*b = number.Uint() != 0
		case reflect.Float32, reflect.Float64:
			*b = number.Float() != 0
		default:
			return fmt.Errorf("rollback_safe 列的取值 %v（类型 %T）不是布尔值", value, value)
		}
	}
	return nil
}

// ReadApplied 读出 target 库里 track 这条轨道的全部版本行，按版本号从小到大，每一行的 State 是它在库里的状态。
// 版本表还没有 state 列时（阶段 2 建出的系统表还没有经主节点升级）读出的行都按 StateDone 返回。版本表还不存在时
// exists 为 false、applied 为空。它不取迁移锁、不改动系统表：只读命令与还没有轮到自己升级的从节点都用它。
func ReadApplied(ctx context.Context, target *dbstore.Handle, track Track) (applied []Applied, exists bool, err error) {
	kind := target.Kind()
	sqlDB, err := target.SQLDB()
	if err != nil {
		return nil, false, fmt.Errorf("取出 %s 库的连接池失败: %w", kind, err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("取出读取版本表的连接失败: %w", err)
	}
	defer conn.Close()
	guards, err := newGuards(ctx, kind, conn)
	if err != nil {
		return nil, false, err
	}
	if exists, err = guards.HasTable(MigrationsTable); err != nil {
		return nil, false, fmt.Errorf("确认系统表 %s 是否存在失败: %w", MigrationsTable, err)
	}
	if !exists {
		return nil, false, nil
	}
	hasState, err := guards.HasColumn(MigrationsTable, stateColumn)
	if err != nil {
		return nil, true, fmt.Errorf("确认系统表 %s 有没有 %s 列失败: %w", MigrationsTable, stateColumn, err)
	}
	if applied, err = queryApplied(ctx, conn, kind, track, hasState); err != nil {
		return nil, true, fmt.Errorf("读取轨道 %s 的版本行失败: %w", track, err)
	}
	return applied, true, nil
}

// queryApplied 在 q 上读出一条轨道的全部版本行，按版本号从小到大。hasState 报告系统表有没有 state 列：有这一列时
// 读出每一行的状态，没有时读出的行都按 StateDone 返回。
func queryApplied(ctx context.Context, q queryer, kind dialect.Kind, track Track, hasState bool) ([]Applied, error) {
	columns := []string{"version", "name", "checksum", "rollback_safe"}
	for i, name := range columns {
		columns[i] = quoteIdent(kind, name)
	}
	query := "SELECT " + strings.Join(columns, ", ")
	if hasState {
		query += ", " + quoteIdent(kind, stateColumn)
	}
	query += " FROM " + quoteIdent(kind, MigrationsTable) +
		" WHERE " + quoteIdent(kind, "track") + " = " + placeholders(kind, 1, "") +
		" ORDER BY " + quoteIdent(kind, "version")
	rows, err := q.QueryContext(ctx, query, string(track))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var applied []Applied
	for rows.Next() {
		var (
			row  Applied
			safe boolValue
			st   sql.NullString
		)
		scan := []any{&row.Version, &row.Name, &row.Checksum, &safe}
		if hasState {
			scan = append(scan, &st)
		}
		if err := rows.Scan(scan...); err != nil {
			return nil, err
		}
		row.RollbackSafe = bool(safe)
		row.State = StateDone
		if hasState {
			row.State = strings.TrimSpace(st.String)
		}
		applied = append(applied, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return applied, nil
}

// newGuards 在 q 上建立求值守卫函数的对象。达梦的元数据视图按模式过滤，所以先读出这条连接的当前模式名。
func newGuards(ctx context.Context, kind dialect.Kind, q rowQueryer) (*guardQueries, error) {
	guards := &guardQueries{kind: kind, q: q, ctx: ctx}
	if kind != dialect.Dameng {
		return guards, nil
	}
	var name string
	if err := q.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL").Scan(&name); err != nil {
		return nil, fmt.Errorf("读取达梦当前模式名失败: %w", err)
	}
	guards.schema = strings.TrimSpace(name)
	return guards, nil
}
