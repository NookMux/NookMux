package dbstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// legacyUniqueProbeRows 是查询约束名那条语句的假结果集：只有 constraint_name 一列，依次
// 给出 values 的各行，读完后返回 nextErr（nil 表示正常结束），关闭时返回 closeErr。
type legacyUniqueProbeRows struct {
	values   []driver.Value
	nextErr  error
	closeErr error
	closed   bool
}

func (r *legacyUniqueProbeRows) Columns() []string { return []string{"constraint_name"} }

func (r *legacyUniqueProbeRows) Next(dest []driver.Value) error {
	if len(r.values) == 0 {
		if r.nextErr != nil {
			return r.nextErr
		}
		return io.EOF
	}
	dest[0] = r.values[0]
	r.values = r.values[1:]
	return nil
}

func (r *legacyUniqueProbeRows) Close() error {
	r.closed = true
	return r.closeErr
}

// legacyUniqueProbeConnector 把假连接接到 database 上：取连接时一律给出这条连接。
type legacyUniqueProbeConnector struct{ conn legacyUniqueProbeConn }

func (c legacyUniqueProbeConnector) Connect(context.Context) (driver.Conn, error) {
	return c.conn, nil
}

func (legacyUniqueProbeConnector) Driver() driver.Driver { return legacyUniqueProbeDriver{} }

// legacyUniqueProbeDriver 是 legacyUniqueProbeConnector 的驱动名载体，连接只经 sql.OpenDB 建立。
type legacyUniqueProbeDriver struct{}

func (legacyUniqueProbeDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("legacy unique probe driver 的连接只经 sql.OpenDB 建立")
}

// legacyUniqueProbeConn 是只支持查询的假连接：查询一律返回 rows 这个假结果集。
type legacyUniqueProbeConn struct{ rows *legacyUniqueProbeRows }

func (legacyUniqueProbeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("legacy unique probe conn 不支持预编译")
}

func (legacyUniqueProbeConn) Close() error { return nil }

func (legacyUniqueProbeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("legacy unique probe conn 不支持事务")
}

func (c legacyUniqueProbeConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return c.rows, nil
}

// openLegacyUniqueProbeRows 把假结果集包成 *sql.Rows，连接池在测试结束时关闭。
func openLegacyUniqueProbeRows(t *testing.T, rows *legacyUniqueProbeRows) *sql.Rows {
	t.Helper()
	pool := sql.OpenDB(legacyUniqueProbeConnector{conn: legacyUniqueProbeConn{rows: rows}})
	t.Cleanup(func() { _ = pool.Close() })
	result, err := pool.QueryContext(context.Background(), "SELECT constraint_name")
	if err != nil {
		t.Fatalf("取假结果集失败: %v", err)
	}
	return result
}

// legacyUniqueProbePool 包住连接池：查询约束名的那条语句换成 open 给出的结果集，其余语句
// 照常交给连接池，并记下执行过的 DROP / ALTER TABLE 语句数。
type legacyUniqueProbePool struct {
	gorm.ConnPool
	open  func() *sql.Rows
	drops int
}

func (p *legacyUniqueProbePool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "constraint_column_usage") {
		return p.open(), nil
	}
	return p.ConnPool.QueryContext(ctx, query, args...)
}

func (p *legacyUniqueProbePool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "DROP ") || strings.HasPrefix(query, "ALTER TABLE ") {
		p.drops++
	}
	return p.ConnPool.ExecContext(ctx, query, args...)
}

// openLegacyUniqueProbePostgreSQLHandle 在 pool 上以 postgres 方言名打开句柄：清理函数按
// PostgreSQL 系走，删除语句落到 SQLite 连接池上。
func openLegacyUniqueProbePostgreSQLHandle(t *testing.T, pool *legacyUniqueProbePool) *gorm.DB {
	t.Helper()
	handle, err := gorm.Open(postgres.New(postgres.Config{Conn: pool.ConnPool, PreferSimpleProtocol: true}), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("以 postgres 方言打开失败: %v", err)
	}
	handle.Statement.ConnPool = pool
	return handle
}

// TestCleanupLegacyUniqueConstraintsStopsWhenConstraintsCannotBeRead 读约束名的结果集读不出来
// （某行的值读不出、读到一半出错、关闭出错）时，清理带着表名与列名返回该错误，一条删除
// 语句都不发，表上的索引原样保留，结果集已经关闭。
func TestCleanupLegacyUniqueConstraintsStopsWhenConstraintsCannotBeRead(t *testing.T) {
	iterationFailure := errors.New("注入的遍历出错")
	closeFailure := errors.New("注入的关闭出错")
	const unreadable = "converting NULL to string is unsupported"
	cases := []struct {
		name string
		// values 是结果集依次给出的约束名，nil 这一行读不出来。
		values []driver.Value
		// nextErr 是读到最后一个值之后的错误，closeErr 是关闭结果集时的错误。
		nextErr, closeErr error
		// want 列出错误里应认出的各项。
		want []string
	}{
		{
			name:   "某一行读不出来",
			values: []driver.Value{"uni_first", nil},
			want:   []string{"读取查询结果失败", unreadable},
		},
		{
			name:    "读到一半出错",
			values:  []driver.Value{"uni_first"},
			nextErr: iterationFailure,
			want:    []string{"遍历查询结果失败", iterationFailure.Error()},
		},
		{
			name:     "关闭出错",
			values:   []driver.Value{"uni_first"},
			closeErr: closeFailure,
			want:     []string{closeFailure.Error()},
		},
		{
			name:     "读不出来且关闭出错",
			values:   []driver.Value{"uni_first", nil},
			closeErr: closeFailure,
			want:     []string{"读取查询结果失败", unreadable, closeFailure.Error()},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			probe := &legacyUniqueProbeRows{values: c.values, nextErr: c.nextErr, closeErr: c.closeErr}
			sqliteHandle := openLegacyUniqueProbeTestDB(t)
			sqlDB, err := sqliteHandle.DB()
			if err != nil {
				t.Fatalf("取 SQLite 连接池失败: %v", err)
			}
			pool := &legacyUniqueProbePool{ConnPool: sqlDB, open: func() *sql.Rows {
				return openLegacyUniqueProbeRows(t, probe)
			}}
			handle := openLegacyUniqueProbePostgreSQLHandle(t, pool)
			legacy := []string{legacyUniqueProbeUniqueIndex, legacyUniqueProbePlainIndex}

			err = CleanupLegacyUniqueConstraints(handle, legacyUniqueProbeRow{}.TableName(), "name", legacy)
			if err == nil {
				t.Fatal("读约束名失败时 CleanupLegacyUniqueConstraints 应返回错误")
			}
			for _, want := range append([]string{legacyUniqueProbeRow{}.TableName(), "name", "UNIQUE 约束失败"}, c.want...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("错误 %q 里应带有 %q", err, want)
				}
			}
			if !probe.closed {
				t.Error("读约束名的结果集没有被关闭")
			}
			if pool.drops != 0 {
				t.Errorf("读约束名失败后仍执行了 %d 条删除语句", pool.drops)
			}
			got, want := strings.Join(legacyUniqueProbeIndexes(t, sqliteHandle), ","),
				legacyUniqueIndexes(legacyUniqueProbeKeepIndex, legacyUniqueProbeOtherIndex, legacyUniqueProbePlainIndex, legacyUniqueProbeUniqueIndex)
			if got != want {
				t.Errorf("读约束名失败后的索引 = %s, want %s", got, want)
			}
		})
	}
}
