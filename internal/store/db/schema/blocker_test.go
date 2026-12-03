package dbschema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// blockerCall 是脚本驱动的连接上执行过的一次查询。
type blockerCall struct {
	query string
	args  []driver.Value
}

// blockerScriptDriver 是不连数据库的驱动：它按语句的开头给出查询的结果集或报错，并记下执行过的全部查询。
type blockerScriptDriver struct {
	mu sync.Mutex
	// rows 按语句的开头给出查询的结果集，failures 按语句的开头给出查询的报错；一条语句匹配多个开头时取最长的
	// 那个。两者由用例在取出连接之前写好。
	rows     map[string][][]driver.Value
	failures map[string]error
	// calls 是执行过的全部查询。
	calls []blockerCall
}

// Open 实现 driver.Driver。
func (d *blockerScriptDriver) Open(string) (driver.Conn, error) {
	return &blockerScriptConn{d: d}, nil
}

// calls 返回执行过的全部查询，按执行的先后。
func (d *blockerScriptDriver) callsMade() []blockerCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// blockerScriptConn 是 blockerScriptDriver 的一条连接：只回答查询。
type blockerScriptConn struct {
	d *blockerScriptDriver
}

// Prepare 实现 driver.Conn。
func (c *blockerScriptConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("blockerScriptDriver 不支持 Prepare")
}

// Close 实现 driver.Conn。
func (c *blockerScriptConn) Close() error { return nil }

// Begin 实现 driver.Conn：查询挡住迁移语句的会话用的连接上不开事务。
func (c *blockerScriptConn) Begin() (driver.Tx, error) {
	return nil, errors.New("blockerScriptDriver 不支持事务")
}

// QueryContext 实现 driver.QueryerContext：按语句的开头给出结果集或报错，没有安排的查询报错。
func (c *blockerScriptConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	values := make([]driver.Value, len(args))
	for i, arg := range args {
		values[i] = arg.Value
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.calls = append(c.d.calls, blockerCall{query: query, args: values})
	prefixes := make([]string, 0, len(c.d.rows)+len(c.d.failures))
	for prefix := range c.d.rows {
		prefixes = append(prefixes, prefix)
	}
	for prefix := range c.d.failures {
		prefixes = append(prefixes, prefix)
	}
	slices.SortFunc(prefixes, func(a, b string) int { return len(b) - len(a) })
	for _, prefix := range prefixes {
		if !strings.HasPrefix(query, prefix) {
			continue
		}
		if err, ok := c.d.failures[prefix]; ok {
			return nil, err
		}
		return &scriptedRows{rows: c.d.rows[prefix]}, nil
	}
	return nil, fmt.Errorf("blockerScriptDriver 不认识的查询: %s", query)
}

// scriptedRows 是脚本驱动给出的结果集，可以没有行。
type scriptedRows struct {
	rows [][]driver.Value
	next int
}

// Columns 实现 driver.Rows：列名不被读取，按第一行的宽度给出占位的列名。
func (r *scriptedRows) Columns() []string {
	width := 1
	if len(r.rows) > 0 {
		width = len(r.rows[0])
	}
	return make([]string, width)
}

// Close 实现 driver.Rows。
func (r *scriptedRows) Close() error { return nil }

// Next 实现 driver.Rows。
func (r *scriptedRows) Next(dest []driver.Value) error {
	if r.next >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.next])
	r.next++
	return nil
}

// scriptedBlockerPool 给出连接全部落在 d 上的连接池。
func scriptedBlockerPool(t *testing.T, d *blockerScriptDriver) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("dbschema-blocker-script-%d", time.Now().UnixNano())
	sql.Register(name, d)
	pool, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("打开脚本驱动的连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// blockerCase 是 describeBlocker 的一个用例：脚本驱动的安排、期望的结果与期望发出的查询（按先后，只写开头）。
type blockerCase struct {
	name    string
	arrange func(d *blockerScriptDriver)
	want    string
	queries []string
}

// runBlockerCase 在 kind 这个数据库上执行 describeBlocker 的一个用例：会话标识是 4242，每条查询都带着它。
func runBlockerCase(t *testing.T, kind dialect.Kind, c blockerCase) {
	t.Helper()
	d := &blockerScriptDriver{rows: map[string][][]driver.Value{}, failures: map[string]error{}}
	c.arrange(d)
	// describeBlocker 每隔一秒查一次，查询之间连接回到连接池：连接池里最多一条连接，驱动只打开一条连接。
	pool := scriptedBlockerPool(t, d)
	pool.SetMaxOpenConns(1)
	r := &migrationRun{kind: kind, pool: pool, blockerPID: 4242, connID: 4242}
	if got := r.describeBlocker(); got != c.want {
		t.Errorf("describeBlocker() = %q, want %q", got, c.want)
	}
	calls := d.callsMade()
	if len(calls) != len(c.queries) {
		t.Fatalf("发出的查询 = %d 条, want %d 条：%+v", len(calls), len(c.queries), calls)
	}
	for i, call := range calls {
		if !strings.HasPrefix(call.query, c.queries[i]) {
			t.Errorf("第 %d 条查询 = %q, want 以 %q 开头", i+1, call.query, c.queries[i])
		}
		if !slices.Equal(call.args, []driver.Value{int64(4242)}) {
			t.Errorf("第 %d 条查询的实参 = %v, want [4242]：执行迁移语句的连接的会话标识", i+1, call.args)
		}
	}
}

// TestDescribeBlockerMySQL 是 MySQL 上查挡住执行迁移语句的连接的会话。查询先找等元数据锁时持有这个对象的元数据锁的会话，
// 再找等行锁时持有行锁的会话，两者都读不到 performance_schema 的锁视图时才从 InnoDB 的事务视图里查行锁；视图读不到
// （账号没有权限，或者视图在这个版本的 MySQL 上不存在）时结果里不带会话。每条查询的实参是执行迁移语句的连接的连接号。
func TestDescribeBlockerMySQL(t *testing.T) {
	const (
		metadata = "SELECT DISTINCT t.PROCESSLIST_ID, h.LOCK_TYPE FROM performance_schema.metadata_locks"
		dataLock = "SELECT DISTINCT bt.PROCESSLIST_ID FROM performance_schema.data_lock_waits"
		innodb   = "SELECT b.trx_mysql_thread_id FROM information_schema.innodb_lock_waits"
	)
	denied := errors.New("SELECT command denied to user")
	missing := errors.New("Unknown table 'INNODB_LOCK_WAITS' in information_schema")
	cases := []blockerCase{
		{"等元数据锁", func(d *blockerScriptDriver) {
			d.rows[metadata] = [][]driver.Value{{int64(99), "SHARED_READ"}}
			d.rows[dataLock] = nil
		}, "连接号 99（元数据锁 SHARED_READ）", []string{metadata, dataLock}},
		{"几个会话持有元数据锁", func(d *blockerScriptDriver) {
			d.rows[metadata] = [][]driver.Value{{int64(98), "SHARED_WRITE"}, {int64(99), "SHARED_UPGRADABLE"}}
			d.rows[dataLock] = nil
		}, "连接号 98（元数据锁 SHARED_WRITE）；连接号 99（元数据锁 SHARED_UPGRADABLE）", []string{metadata, dataLock}},
		{"等行锁", func(d *blockerScriptDriver) {
			d.rows[metadata] = nil
			d.rows[dataLock] = [][]driver.Value{{int64(5)}, {int64(6)}}
		}, "连接号 5；连接号 6", []string{metadata, dataLock}},
		{"没有被挡住", func(d *blockerScriptDriver) {
			d.rows[metadata], d.rows[dataLock], d.rows[innodb] = nil, nil, nil
		}, "", []string{metadata, dataLock, innodb}},
		{"账号只有 PROCESS 权限", func(d *blockerScriptDriver) {
			d.failures[metadata], d.failures[dataLock] = denied, denied
			d.rows[innodb] = [][]driver.Value{{int64(7)}}
		}, "连接号 7", []string{metadata, dataLock, innodb}},
		{"账号只有 PROCESS 权限、MySQL 8.4 没有 InnoDB 的锁等待视图", func(d *blockerScriptDriver) {
			d.failures[metadata], d.failures[dataLock], d.failures[innodb] = denied, denied, missing
		}, "", []string{metadata, dataLock, innodb}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { runBlockerCase(t, dialect.MySQL, c) })
	}
}

// TestDescribeBlockerPostgres 是 PostgreSQL 系上查挡住执行迁移语句的连接的会话：关联 pg_locks 与 pg_stat_activity，每个
// 会话写成会话号、application_name、客户端地址与状态。查询出错时结果里不带会话。
func TestDescribeBlockerPostgres(t *testing.T) {
	const holders = "SELECT a.pid, a.application_name"
	for _, kind := range []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase} {
		t.Run(string(kind), func(t *testing.T) {
			runBlockerCase(t, kind, blockerCase{"两个会话挡住它", func(d *blockerScriptDriver) {
				d.rows[holders] = [][]driver.Value{
					{int64(12), "nookmux-migration:host-a", "10.0.0.1", "idle in transaction"},
					{int64(13), "", "", "active"},
				}
			}, "pid=12 application_name=nookmux-migration:host-a client=10.0.0.1 state=idle in transaction；pid=13 application_name= client= state=active", []string{holders}})
		})
	}
	runBlockerCase(t, dialect.PostgreSQL, blockerCase{"查询出错", func(d *blockerScriptDriver) {
		d.failures[holders] = errors.New("模拟的查询失败")
	}, "", []string{holders}})
}
