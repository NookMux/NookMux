package dbschema

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// migrationsTableDDL 给出每个数据库种类上建系统表 schema_migrations 的语句。各库的列类型按本库的写法给出：
// rollback_safe 在 PostgreSQL 系与 SQLite 上是 BOOLEAN，MySQL 上是 TINYINT(1)，达梦上是 BIT。
var migrationsTableDDL = map[dialect.Kind]string{
	dialect.SQLite: `CREATE TABLE schema_migrations (
	track TEXT NOT NULL,
	version INTEGER NOT NULL,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	rollback_safe BOOLEAN NOT NULL,
	applied_at INTEGER NOT NULL,
	execution_ms INTEGER NOT NULL,
	PRIMARY KEY (track, version)
)`,
	dialect.MySQL: `CREATE TABLE schema_migrations (
	track VARCHAR(16) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum VARCHAR(64) NOT NULL,
	rollback_safe TINYINT(1) NOT NULL,
	applied_at BIGINT NOT NULL,
	execution_ms BIGINT NOT NULL,
	PRIMARY KEY (track, version)
)`,
	dialect.PostgreSQL: `CREATE TABLE schema_migrations (
	track VARCHAR(16) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum VARCHAR(64) NOT NULL,
	rollback_safe BOOLEAN NOT NULL,
	applied_at BIGINT NOT NULL,
	execution_ms BIGINT NOT NULL,
	PRIMARY KEY (track, version)
)`,
	dialect.OpenGauss: `CREATE TABLE schema_migrations (
	track VARCHAR(16) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum VARCHAR(64) NOT NULL,
	rollback_safe BOOLEAN NOT NULL,
	applied_at BIGINT NOT NULL,
	execution_ms BIGINT NOT NULL,
	PRIMARY KEY (track, version)
)`,
	dialect.Kingbase: `CREATE TABLE schema_migrations (
	track VARCHAR(16) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum VARCHAR(64) NOT NULL,
	rollback_safe BOOLEAN NOT NULL,
	applied_at BIGINT NOT NULL,
	execution_ms BIGINT NOT NULL,
	PRIMARY KEY (track, version)
)`,
	dialect.Dameng: `CREATE TABLE schema_migrations (
	track VARCHAR(16) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum VARCHAR(64) NOT NULL,
	rollback_safe BIT NOT NULL,
	applied_at BIGINT NOT NULL,
	execution_ms BIGINT NOT NULL,
	PRIMARY KEY (track, version)
)`,
}

// ensureMigrationsTable 确认系统表不存在时才建出它。调用方已经持有迁移锁，并发启动的副本不会同时建表。failed 把
// 一个步骤的出错写成错误：第一个实参说明这个步骤（确认系统表是否存在，或者建系统表），第二个实参是这个步骤里出错的
// 语句返回的错误。
func ensureMigrationsTable(ctx context.Context, x execer, guards *guardQueries, failed func(step string, err error) error) error {
	exists, err := guards.HasTable(MigrationsTable)
	if err != nil {
		return failed("确认系统表 "+MigrationsTable+" 是否存在", err)
	}
	if exists {
		return nil
	}
	if _, err := x.ExecContext(ctx, migrationsTableDDL[guards.kind]); err != nil {
		return failed("建系统表 "+MigrationsTable, err)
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

// insertRow 把一行版本记录写进版本表，出错时错误写明是哪一行。
func insertRow(ctx context.Context, x execer, kind dialect.Kind, track Track, row rowValue) error {
	if err := insertVersionRow(ctx, x, kind, track, row); err != nil {
		return fmt.Errorf("%s失败: %w", versionRowStep(track, row), err)
	}
	return nil
}

// insertVersionRow 执行写入一行版本记录的语句，返回数据库的错误。
func insertVersionRow(ctx context.Context, x execer, kind dialect.Kind, track Track, row rowValue) error {
	_, err := x.ExecContext(ctx,
		"INSERT INTO "+MigrationsTable+" (track, version, name, checksum, rollback_safe, applied_at, execution_ms) VALUES ("+
			placeholders(kind, 7, ", ")+")",
		string(track), row.version, row.name, row.checksum, rollbackSafeValue(kind, row.rollbackSafe), row.appliedAt, row.executionMs)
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

// ReadApplied 读出 target 库里 track 这条轨道的全部版本行，按版本号从小到大。版本表还不存在时 exists
// 为 false、applied 为空。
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
	rows, err := conn.QueryContext(ctx,
		"SELECT version, name, checksum, rollback_safe FROM "+MigrationsTable+" WHERE track = "+placeholders(kind, 1, "")+" ORDER BY version",
		string(track))
	if err != nil {
		return nil, true, fmt.Errorf("读取轨道 %s 的版本行失败: %w", track, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			row  Applied
			safe boolValue
		)
		if err := rows.Scan(&row.Version, &row.Name, &row.Checksum, &safe); err != nil {
			return nil, true, fmt.Errorf("读取轨道 %s 的版本行失败: %w", track, err)
		}
		row.RollbackSafe = bool(safe)
		applied = append(applied, row)
	}
	if err := rows.Err(); err != nil {
		return nil, true, fmt.Errorf("读取轨道 %s 的版本行失败: %w", track, err)
	}
	return applied, true, nil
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
