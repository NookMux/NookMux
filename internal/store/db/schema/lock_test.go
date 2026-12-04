package dbschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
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

// lockScriptDriver 是不连数据库的驱动：它回答各库取迁移锁与释放迁移锁的每一步执行的语句，记下连接上执行过的
// 全部语句（包括事务的提交与回滚）与驱动连接被关闭的次数。
type lockScriptDriver struct {
	// idleTimeout 决定 pg_settings 里有没有 idle_session_timeout 这个参数。
	idleTimeout bool
	// holders 是 pg_locks 里本会话持有迁移锁的行数。
	holders int64
	// idleBroken 让设置空闲超时的语句报错。
	idleBroken bool
	// keepAliveBroken 让保活语句报错。
	keepAliveBroken bool
	// mu 保护下面的字段：语句在 database/sql 的连接上执行，用例在取出或释放迁移锁的前后读写它们。
	mu sync.Mutex
	// answers 按语句的开头给出这条查询语句返回的一行，覆盖各库取锁与释放语句内置的回答；nil 的元素是 NULL。
	answers map[string][]driver.Value
	// failures 按语句的开头给出这条语句的报错。
	failures map[string]error
	// executed 是执行过的全部语句，closed 是驱动连接被关闭的次数。
	executed []string
	closed   int
	// cancellableBegins 是带着可以取消的上下文开始事务的次数。
	cancellableBegins int
}

// setAnswer 让以 prefix 开头的查询语句返回 values 这一行。
func (d *lockScriptDriver) setAnswer(prefix string, values ...driver.Value) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.answers == nil {
		d.answers = map[string][]driver.Value{}
	}
	d.answers[prefix] = values
}

// setFailure 让以 prefix 开头的语句报错 err。
func (d *lockScriptDriver) setFailure(prefix string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failures == nil {
		d.failures = map[string]error{}
	}
	d.failures[prefix] = err
}

// answer 给出用例为 query 安排的回答：answered 为 true 时已经安排过，err 非 nil 时 query 报错，否则返回 values 这一行。
func (d *lockScriptDriver) answer(query string) (values []driver.Value, err error, answered bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for prefix, values := range d.answers {
		if strings.HasPrefix(query, prefix) {
			return values, nil, true
		}
	}
	for prefix, err := range d.failures {
		if strings.HasPrefix(query, prefix) {
			return nil, err, true
		}
	}
	return nil, nil, false
}

// Open 实现 driver.Driver：每次打开一条新的脚本连接。
func (d *lockScriptDriver) Open(string) (driver.Conn, error) {
	return &lockScriptConn{d: d}, nil
}

// statements 返回连接上执行过的全部语句，按执行的先后。
func (d *lockScriptDriver) statements() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.executed)
}

// closes 返回驱动连接被关闭的次数：连接被丢弃时 database/sql 关闭它，归还连接池时不关闭。
func (d *lockScriptDriver) closes() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

// cancellableTxContexts 返回带着可以取消的上下文开始事务的次数。
func (d *lockScriptDriver) cancellableTxContexts() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancellableBegins
}

// record 记下一条执行过的语句。
func (d *lockScriptDriver) record(query string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.executed = append(d.executed, query)
}

// lockScriptConn 是 lockScriptDriver 的一条连接。
type lockScriptConn struct {
	d *lockScriptDriver
}

// Prepare 实现 driver.Conn：取迁移锁与释放迁移锁的步骤只用 Exec 与 Query。
func (c *lockScriptConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("lockScriptDriver 不支持 Prepare")
}

// Close 实现 driver.Conn，记下关闭的次数。
func (c *lockScriptConn) Close() error {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.closed++
	return nil
}

// Begin 实现 driver.Conn：开始一个事务，它的提交与回滚各记为一条语句，按用例的安排报错。
func (c *lockScriptConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

// BeginTx 实现 driver.ConnBeginTx：开始一个事务，并记下它的上下文是不是可以取消的。
func (c *lockScriptConn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.d.mu.Lock()
	if ctx.Done() != nil {
		c.d.cancellableBegins++
	}
	c.d.mu.Unlock()
	return &lockScriptTx{c: c}, nil
}

// lockScriptTx 是 lockScriptConn 上的一个事务。
type lockScriptTx struct {
	c *lockScriptConn
}

// finishTx 记下事务的结束语句，按用例的安排报错。
func (t *lockScriptTx) finishTx(statement string) error {
	t.c.d.record(statement)
	if _, err, answered := t.c.d.answer(statement); answered {
		return err
	}
	return nil
}

// Commit 实现 driver.Tx。
func (t *lockScriptTx) Commit() error { return t.finishTx("COMMIT") }

// Rollback 实现 driver.Tx。
func (t *lockScriptTx) Rollback() error { return t.finishTx("ROLLBACK") }

// ExecContext 实现 driver.ExecerContext：记下语句，按用例的安排报错；设置空闲超时的语句按 idleBroken 决定成败，
// 保活语句按 keepAliveBroken 决定成败。
func (c *lockScriptConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.record(query)
	if _, err, answered := c.d.answer(query); answered {
		if err != nil {
			return nil, err
		}
		return driver.ResultNoRows, nil
	}
	switch {
	case c.d.idleBroken && strings.HasPrefix(query, "SET idle_session_timeout"):
		return nil, errors.New("模拟的设置空闲超时失败")
	case c.d.keepAliveBroken && query == "SELECT 1":
		return nil, errors.New("模拟的保活语句失败")
	}
	return driver.ResultNoRows, nil
}

// QueryContext 实现 driver.QueryerContext：按用例的安排与语句给出取迁移锁、释放迁移锁各步骤读到的值。没有安排时
// 给出取锁成功、释放成功时各库的取值。
func (c *lockScriptConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.record(query)
	if values, err, answered := c.d.answer(query); answered {
		if err != nil {
			return nil, err
		}
		return &scriptRows{values: values}, nil
	}
	switch {
	case strings.HasPrefix(query, "SELECT pg_advisory_lock("):
		// 取锁语句返回一个空值列，执行器不读取它。
		return &scriptRows{values: []driver.Value{nil}}, nil
	case strings.HasPrefix(query, "SELECT pg_advisory_unlock("):
		return &scriptRows{values: []driver.Value{true}}, nil
	case query == "SELECT pg_backend_pid()":
		return &scriptRows{values: []driver.Value{int64(4242)}}, nil
	case strings.HasPrefix(query, "SELECT count(*) FROM pg_locks"):
		return &scriptRows{values: []driver.Value{c.d.holders}}, nil
	case strings.HasPrefix(query, "SELECT count(*) FROM pg_settings"):
		return &scriptRows{values: []driver.Value{boolInt(c.d.idleTimeout)}}, nil
	case query == "SELECT DATABASE()":
		return &scriptRows{values: []driver.Value{"nmlx_test"}}, nil
	case strings.HasPrefix(query, "SELECT GET_LOCK("):
		return &scriptRows{values: []driver.Value{int64(1)}}, nil
	case strings.HasPrefix(query, "SELECT IS_USED_LOCK("):
		return &scriptRows{values: []driver.Value{nil}}, nil
	case strings.HasPrefix(query, "SELECT CONNECTION_ID()"):
		return &scriptRows{values: []driver.Value{int64(77)}}, nil
	case strings.HasPrefix(query, "SELECT RELEASE_LOCK("):
		return &scriptRows{values: []driver.Value{int64(1)}}, nil
	case strings.HasPrefix(query, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"):
		return &scriptRows{values: []driver.Value{"NMLX_TEST"}}, nil
	case strings.HasPrefix(query, "SELECT SYS_CONTEXT('USERENV', 'SID')"):
		return &scriptRows{values: []driver.Value{"55"}}, nil
	case strings.HasPrefix(query, "SELECT DBMS_LOCK.REQUEST("):
		return &scriptRows{values: []driver.Value{int64(0)}}, nil
	case strings.HasPrefix(query, "SELECT DBMS_LOCK.RELEASE("):
		return &scriptRows{values: []driver.Value{int64(0)}}, nil
	}
	return nil, fmt.Errorf("lockScriptDriver 不认识的查询: %s", query)
}

// boolInt 把布尔值写成查询 count(*) 得到的整数。
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// scriptRows 是只有一行结果的查询结果集。
type scriptRows struct {
	values []driver.Value
	done   bool
}

// Columns 实现 driver.Rows：列名不被读取。
func (r *scriptRows) Columns() []string {
	return make([]string, len(r.values))
}

// Close 实现 driver.Rows。
func (r *scriptRows) Close() error { return nil }

// Next 实现 driver.Rows：给出唯一的一行，之后报告结果集结束。
func (r *scriptRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	copy(dest, r.values)
	r.done = true
	return nil
}

// scriptedLockPool 给出一个连接全部落在 lockScriptDriver 上的连接池。
func scriptedLockPool(t *testing.T, d *lockScriptDriver) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("dbschema-lock-script-%d", time.Now().UnixNano())
	sql.Register(name, d)
	pool, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("打开脚本驱动的连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// TestMySQLLockName 是 MySQL 迁移锁的名字：固定的名字加当前库名；整名超过 64 个字符时库名换成它的 SHA-256，
// 截到 64 个字符。
func TestMySQLLockName(t *testing.T) {
	if got, want := mysqlLockName("nmlx_test_p0"), "nookmux:schema_migration:nmlx_test_p0"; got != want {
		t.Errorf("mysqlLockName = %q, want %q", got, want)
	}
	long := strings.Repeat("d", 64)
	got := mysqlLockName(long)
	if len(got) != mysqlLockNameLimit || !strings.HasPrefix(got, mysqlLockPrefix) {
		t.Errorf("长库名的锁名 = %q（长度 %d）, want 以 %q 开头、长度 %d", got, len(got), mysqlLockPrefix, mysqlLockNameLimit)
	}
	sum := sha256.Sum256([]byte(long))
	if want := (mysqlLockPrefix + hex.EncodeToString(sum[:]))[:mysqlLockNameLimit]; got != want {
		t.Errorf("长库名的锁名 = %q, want %q", got, want)
	}
	if mysqlLockName(long) == mysqlLockName(strings.Repeat("e", 64)) {
		t.Errorf("不同的库名算出了同一个锁名")
	}
}

// TestLockKeysAreStable 是各库迁移锁标识的推导规则。滚动升级期间新旧两个版本的程序各取各的锁时迁移锁
// 就不起作用，所以推导规则一旦发布就不得改变：PostgreSQL 系的键是用途文本的 FNV-1a 散列取低 63 位，
// 达梦的键由用途文本与模式名推导、落在 2^29 到 2^30-1 之间。
func TestLockKeysAreStable(t *testing.T) {
	if pgAdvisoryKey != fnv64a(lockPurpose)&0x7FFFFFFFFFFFFFFF {
		t.Errorf("PostgreSQL 系的迁移锁键 = %d, want %d", pgAdvisoryKey, fnv64a(lockPurpose)&0x7FFFFFFFFFFFFFFF)
	}
	if pgAdvisoryKey == 0 {
		t.Errorf("PostgreSQL 系的迁移锁键是 0")
	}
	keys := []int64{damengLockKey("NMLX_TEST"), damengLockKey("NMLX_TEST_P0"), damengLockKey("SYSDBA")}
	for _, key := range keys {
		if key < 1<<29 || key >= 1<<30 {
			t.Errorf("达梦的迁移锁键 %d 不在 2^29 到 2^30-1 之间", key)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(keys)))) != len(keys) {
		t.Errorf("不同的模式名算出了相同的达梦迁移锁键：%v", keys)
	}
}

// TestMigrationApplicationName 是写进 PostgreSQL 系 application_name 的标识：带着主机名、进程号与启动时间，
// 总长不超过 63 个字符。
func TestMigrationApplicationName(t *testing.T) {
	started := time.Date(2026, 12, 3, 8, 9, 10, 0, time.FixedZone("CST", 8*3600))
	if name, want := migrationApplicationName("host-a", 4242, started), "nookmux-migration:host-a:4242:20261203T000910Z"; name != want {
		t.Errorf("application_name = %q, want %q", name, want)
	}
	for _, host := range []string{"a", strings.Repeat("h", 200), ""} {
		name := migrationApplicationName(host, 424242424, started)
		if len(name) > applicationNameLimit {
			t.Errorf("主机名长度 %d：application_name 的长度是 %d, want 不超过 %d", len(host), len(name), applicationNameLimit)
		}
		if !strings.HasSuffix(name, ":424242424:20261203T000910Z") {
			t.Errorf("主机名长度 %d：application_name = %q 里没有完整的进程号与启动时间", len(host), name)
		}
	}
	if migrationApplicationName("host-a", 4242, started) == migrationApplicationName("host-b", 4242, started) {
		t.Errorf("不同的主机名得到了相同的 application_name")
	}
}

// TestPostgresLockRestoresSettings 是 PostgreSQL 系取到迁移锁之后登记的复原语句：application_name 一经设置
// 就登记它的复原语句，有没有设置空闲超时都一样；Release 在释放语句之后按登记的顺序执行它们。设置空闲
// 超时失败时，取锁失败的收尾同样先释放锁、再执行登记过的复原语句。
func TestPostgresLockRestoresSettings(t *testing.T) {
	const applicationName = "nookmux-migration:test"
	unlock := fmt.Sprintf("SELECT pg_advisory_unlock(%d)", pgAdvisoryKey)
	cases := []struct {
		name        string
		kind        dialect.Kind
		idleTimeout bool
		wantLogs    []string
		wantResets  []string
	}{
		{"PostgreSQL 有 idle_session_timeout", dialect.PostgreSQL, true, nil,
			[]string{"RESET application_name", "RESET idle_session_timeout"}},
		{"PostgreSQL 没有 idle_session_timeout", dialect.PostgreSQL, false,
			[]string{"这个 PostgreSQL 没有 idle_session_timeout 参数"},
			[]string{"RESET application_name"}},
		{"openGauss", dialect.OpenGauss, true, nil,
			[]string{"RESET application_name", "RESET session_timeout"}},
		{"金仓", dialect.Kingbase, true, nil,
			[]string{"RESET application_name", "RESET client_idle_timeout"}},
	}
	settings := lockSettings{wait: time.Second, keepAlive: time.Hour, idle: 3 * time.Hour, applicationName: applicationName}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: c.idleTimeout, holders: 1}
			var logs []string
			logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
			lock, err := acquireMigrationLock(context.Background(), scriptedLockPool(t, d), c.kind, settings, logf, nil)
			if err != nil {
				t.Fatalf("取迁移锁失败: %v", err)
			}
			if !slices.Contains(d.statements(), "SET application_name = '"+applicationName+"'") {
				t.Errorf("取到锁之后没有设置 application_name：%q", d.statements())
			}
			if !slices.Equal(lock.resets, c.wantResets) {
				t.Errorf("取到锁之后登记的复原语句 = %q, want %q", lock.resets, c.wantResets)
			}
			for _, want := range c.wantLogs {
				if !slices.ContainsFunc(logs, func(line string) bool { return strings.Contains(line, want) }) {
					t.Errorf("日志里没有含 %q 的一行：%q", want, logs)
				}
			}
			if c.idleTimeout && slices.ContainsFunc(logs, func(line string) bool { return strings.Contains(line, "没有 idle_session_timeout 参数") }) {
				t.Errorf("有 idle_session_timeout 参数时仍然记了没有这个参数的日志：%q", logs)
			}
			if err := lock.Release(); err != nil {
				t.Fatalf("释放迁移锁失败: %v", err)
			}
			want := append([]string{unlock}, c.wantResets...)
			if got := d.statements(); !slices.Equal(tailOf(got, len(want)), want) {
				t.Errorf("Release 之前的最后几条语句 = %q, want %q", tailOf(got, len(want)), want)
			}
		})
	}

	t.Run("设置空闲超时失败", func(t *testing.T) {
		d := &lockScriptDriver{idleTimeout: true, holders: 1, idleBroken: true}
		_, err := acquireMigrationLock(context.Background(), scriptedLockPool(t, d), dialect.PostgreSQL, settings, nopLogf, nil)
		if err == nil || !strings.Contains(err.Error(), "设置持有迁移锁的连接的空闲超时失败") {
			t.Fatalf("设置空闲超时失败时报错 = %v, want 含「设置持有迁移锁的连接的空闲超时失败」", err)
		}
		// 空闲超时的复原语句在设置之前登记：设置失败时也执行它。
		want := []string{unlock, "RESET application_name", "RESET idle_session_timeout"}
		if got := d.statements(); !slices.Equal(tailOf(got, len(want)), want) {
			t.Errorf("取锁失败的收尾语句 = %q, want 以 %q 结束", got, want)
		}
	})
}

// tailOf 返回 statements 的最后 n 条；不足 n 条时返回全部。
func tailOf(statements []string, n int) []string {
	return statements[max(0, len(statements)-n):]
}

// TestLockKeepAliveFailureToleratesMissingCallback 是没有给出 onLost 时保活语句出错不会崩溃：出错的事实照样记下，
// Release 返回包装 ErrLockLost 的错误。
func TestLockKeepAliveFailureToleratesMissingCallback(t *testing.T) {
	d := &lockScriptDriver{idleTimeout: true, holders: 1, keepAliveBroken: true}
	settings := lockSettings{wait: time.Second, keepAlive: 20 * time.Millisecond, idle: 3 * time.Second, applicationName: "nookmux-migration:test"}
	lock, err := acquireMigrationLock(context.Background(), scriptedLockPool(t, d), dialect.PostgreSQL, settings, nopLogf, nil)
	if err != nil {
		t.Fatalf("取迁移锁失败: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for lock.lost() == nil {
		if time.Now().After(deadline) {
			t.Fatalf("保活语句出错之后 %v 内没有记下错误", 5*time.Second)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := lock.Release(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("保活语句出错之后 Release 的错误 = %v, want 包装 ErrLockLost", err)
	}
}

// TestLockKeepAliveFailureCallsLostOnce 是保活语句出错时 onLost 被调用一次：实参就是保活语句的错误，与 Release 的
// 报错里带出的是同一个错误。保活随即停止：之后的保活间隔里不再发保活语句，也不再调用 onLost，Release 时同样不再调用。
func TestLockKeepAliveFailureCallsLostOnce(t *testing.T) {
	const keepAlive = 20 * time.Millisecond
	d := &lockScriptDriver{idleTimeout: true, holders: 1, keepAliveBroken: true}
	settings := lockSettings{wait: time.Second, keepAlive: keepAlive, idle: 3 * time.Second, applicationName: "nookmux-migration:test"}
	var (
		mu   sync.Mutex
		lost []error
	)
	lock, err := acquireMigrationLock(context.Background(), scriptedLockPool(t, d), dialect.PostgreSQL, settings, nopLogf, func(err error) {
		mu.Lock()
		defer mu.Unlock()
		lost = append(lost, err)
	})
	if err != nil {
		t.Fatalf("取迁移锁失败: %v", err)
	}
	// 保活出错之后保活停止：再过十个保活间隔，onLost 的调用次数与保活语句的条数都不再增加。
	deadline := time.Now().Add(5 * time.Second)
	for lock.lost() == nil {
		if time.Now().After(deadline) {
			t.Fatalf("保活语句出错之后 %v 内没有记下错误", 5*time.Second)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(10 * keepAlive)
	released := lock.Release()
	if !errors.Is(released, ErrLockLost) {
		t.Fatalf("保活语句出错之后 Release 的错误 = %v, want 包装 ErrLockLost", released)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lost) != 1 {
		t.Fatalf("onLost 被调用 %d 次（%v）, want 1 次", len(lost), lost)
	}
	if want := lock.lost(); lost[0] != want || !strings.Contains(released.Error(), want.Error()) {
		t.Errorf("onLost 的实参 = %v, want 保活语句的错误 %v（Release 的报错 %v 里带出的是它）", lost[0], want, released)
	}
	keepAlives := 0
	for _, statement := range d.statements() {
		if statement == "SELECT 1" {
			keepAlives++
		}
	}
	if keepAlives != 1 {
		t.Errorf("持锁连接上执行了 %d 条保活语句, want 1 条：出错之后保活停止", keepAlives)
	}
}

// lockWaitSettings 是不连库的取锁用例共用的设置：等待上限 3 秒；保活间隔远长于用例的执行时间，用例执行期间不发保活语句。
func lockWaitSettings() lockSettings {
	return lockSettings{wait: 3 * time.Second, keepAlive: time.Hour, idle: 3 * time.Hour, applicationName: "nookmux-migration:test"}
}

// assertConnectionReleased 核对一次取锁或释放结束之后连接池里没有在用的连接：连接被丢弃时驱动连接被关闭一次，
// 归还连接池时不关闭。
func assertConnectionReleased(t *testing.T, pool *sql.DB, d *lockScriptDriver, discarded bool) {
	t.Helper()
	wantCloses := 0
	if discarded {
		wantCloses = 1
	}
	if inUse, closes := pool.Stats().InUse, d.closes(); inUse != 0 || closes != wantCloses {
		t.Errorf("连接池里在用的连接 = %d，驱动连接被关闭 %d 次, want 0 与 %d", inUse, closes, wantCloses)
	}
}

// TestPostgresLockRejectsForeignSession 是 PostgreSQL 系取到迁移锁之后核对持有者：pg_locks 里没有本会话持有这把锁的行
// （连接经过了事务级连接池）时，取锁以包装 ErrLockPooler 的错误结束，错误里写明原因，后面不附带收尾的报错；这时还没有
// 设置 application_name，收尾只执行释放语句并把连接归还连接池，同一条连接随后照常取锁。
func TestPostgresLockRejectsForeignSession(t *testing.T) {
	for _, kind := range []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase} {
		t.Run(string(kind), func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true}
			pool := scriptedLockPool(t, d)
			_, err := acquireMigrationLock(context.Background(), pool, kind, lockWaitSettings(), nopLogf, nil)
			if !errors.Is(err, ErrLockPooler) || !strings.Contains(err.Error(), "没有持有这把锁的行") {
				t.Fatalf("pg_locks 里没有本会话的持锁行时报错 = %v, want 包装 ErrLockPooler 并含「没有持有这把锁的行」", err)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Errorf("取锁失败的报错后面附带了收尾的报错：%v", err)
			}
			executed := d.statements()
			if !slices.Contains(executed, fmt.Sprintf("SELECT pg_advisory_unlock(%d)", pgAdvisoryKey)) {
				t.Errorf("取锁失败的收尾没有执行释放语句：%q", executed)
			}
			for _, statement := range executed {
				if strings.HasPrefix(statement, "SET application_name") {
					t.Errorf("持有者不是本会话时仍然设置了 application_name：%q", executed)
				}
			}
			assertConnectionReleased(t, pool, d, false)

			d.setAnswer("SELECT count(*) FROM pg_locks", int64(1))
			lock, err := acquireMigrationLock(context.Background(), pool, kind, lockWaitSettings(), nopLogf, nil)
			if err != nil {
				t.Fatalf("pg_locks 里有本会话的持锁行时取锁失败: %v", err)
			}
			if err := lock.Release(); err != nil {
				t.Fatalf("释放迁移锁失败: %v", err)
			}
			assertConnectionReleased(t, pool, d, false)
		})
	}
}

// TestPostgresLockUnlockReturnValues 是 PostgreSQL 系释放语句的返回值与出错：pg_advisory_unlock 返回 true 是已释放；
// 返回 false（锁已经不由本会话持有）或 NULL 时 Release 返回包装 ErrLockLost 的错误；释放语句出错时同样返回包装
// ErrLockLost 的错误。后两种情形下这条连接被丢弃，不带着锁回到连接池。
func TestPostgresLockUnlockReturnValues(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(d *lockScriptDriver)
		want    string
	}{
		{"返回 false", func(d *lockScriptDriver) { d.setAnswer("SELECT pg_advisory_unlock(", false) }, "释放语句报告这把锁已经不由本会话持有"},
		{"返回 NULL", func(d *lockScriptDriver) { d.setAnswer("SELECT pg_advisory_unlock(", nil) }, "释放语句报告这把锁已经不由本会话持有"},
		{"释放语句出错", func(d *lockScriptDriver) {
			d.setFailure("SELECT pg_advisory_unlock(", errors.New("连接断了"))
		}, "释放语句出错: 连接断了"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true, holders: 1}
			pool := scriptedLockPool(t, d)
			lock, err := acquireMigrationLock(context.Background(), pool, dialect.PostgreSQL, lockWaitSettings(), nopLogf, nil)
			if err != nil {
				t.Fatalf("取迁移锁失败: %v", err)
			}
			c.arrange(d)
			if err := lock.Release(); !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Release = %v, want 包装 ErrLockLost 并含 %q", err, c.want)
			}
			if !lock.discarded {
				t.Errorf("释放失败的连接没有被丢弃")
			}
			// 复原语句不再执行：这条连接要被丢弃。
			if slices.Contains(d.statements(), "RESET application_name") {
				t.Errorf("释放失败的连接上仍然执行了复原语句：%q", d.statements())
			}
			assertConnectionReleased(t, pool, d, true)
		})
	}
}

// TestMySQLLockReturnValues 是 MySQL 上取锁与释放语句返回值的处理。GET_LOCK 返回 1 是取到锁；返回 0 是等待到期，错误
// 包装 ErrLockHeld 并带出 IS_USED_LOCK 查到的持锁会话；返回 NULL 或其它取值都是错误。RELEASE_LOCK 返回 1 是已释放；
// 返回 0（锁不由本会话持有）或 NULL 时 Release 返回包装 ErrLockLost 的错误并丢弃这条连接。取锁失败与释放成功之后
// 连接归还连接池。
func TestMySQLLockReturnValues(t *testing.T) {
	const lockName = "nookmux:schema_migration:nmlx_test"
	unlock := "SELECT RELEASE_LOCK(?)"
	t.Run("取到锁之后释放", func(t *testing.T) {
		d := &lockScriptDriver{}
		pool := scriptedLockPool(t, d)
		lock, err := acquireMigrationLock(context.Background(), pool, dialect.MySQL, lockWaitSettings(), nopLogf, nil)
		if err != nil {
			t.Fatalf("取迁移锁失败: %v", err)
		}
		if got, want := lock.identity, "MySQL 锁名 "+lockName+"，连接号 77"; got != want {
			t.Errorf("锁的标识 = %q, want %q", got, want)
		}
		if err := lock.Release(); err != nil {
			t.Fatalf("释放迁移锁失败: %v", err)
		}
		// 取到锁之后把空闲超时设成保活间隔的 3 倍，释放之后设回默认值。
		want := []string{"SELECT CONNECTION_ID()", "SET SESSION wait_timeout = 10800", unlock, "SET SESSION wait_timeout = DEFAULT"}
		if got := tailOf(d.statements(), len(want)); !slices.Equal(got, want) {
			t.Errorf("取锁、持锁与释放的语句 = %q, want 以 %q 结束", d.statements(), want)
		}
		assertConnectionReleased(t, pool, d, false)
	})
	t.Run("等待到期", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer("SELECT GET_LOCK(", int64(0))
		d.setAnswer("SELECT IS_USED_LOCK(", int64(99))
		pool := scriptedLockPool(t, d)
		_, err := acquireMigrationLock(context.Background(), pool, dialect.MySQL, lockWaitSettings(), nopLogf, nil)
		if !errors.Is(err, ErrLockHeld) || !strings.Contains(err.Error(), "已等待 3 秒；持锁会话：连接号 99") {
			t.Fatalf("GET_LOCK 返回 0 时报错 = %v, want 包装 ErrLockHeld 并带出持锁会话「连接号 99」", err)
		}
		assertConnectionReleased(t, pool, d, false)
	})
	for _, c := range []struct {
		name string
		got  any
		want string
	}{
		{"返回 NULL", nil, "取迁移锁失败：GET_LOCK 返回了 NULL"},
		{"返回 2", int64(2), "取迁移锁失败：GET_LOCK 返回了 2"},
	} {
		t.Run("GET_LOCK "+c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			d.setAnswer("SELECT GET_LOCK(", c.got)
			pool := scriptedLockPool(t, d)
			_, err := acquireMigrationLock(context.Background(), pool, dialect.MySQL, lockWaitSettings(), nopLogf, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrLockHeld) {
				t.Fatalf("GET_LOCK %s 时报错 = %v, want 含 %q 的普通错误", c.name, err, c.want)
			}
			assertConnectionReleased(t, pool, d, false)
		})
	}
	for _, c := range []struct {
		name string
		got  any
	}{
		{"0", int64(0)},
		{"NULL", nil},
	} {
		t.Run("RELEASE_LOCK 返回 "+c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			pool := scriptedLockPool(t, d)
			lock, err := acquireMigrationLock(context.Background(), pool, dialect.MySQL, lockWaitSettings(), nopLogf, nil)
			if err != nil {
				t.Fatalf("取迁移锁失败: %v", err)
			}
			d.setAnswer("SELECT RELEASE_LOCK(", c.got)
			if err := lock.Release(); !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), "释放语句的返回值不是 1") {
				t.Fatalf("RELEASE_LOCK 返回 %s 时 Release = %v, want 包装 ErrLockLost 并含「释放语句的返回值不是 1」", c.name, err)
			}
			if !lock.discarded {
				t.Errorf("释放失败的连接没有被丢弃")
			}
			assertConnectionReleased(t, pool, d, true)
		})
	}
}

// TestDamengLockReturnValues 是达梦上 DBMS_LOCK.REQUEST 与 DBMS_LOCK.RELEASE 返回值的处理。REQUEST 返回 0 是取到锁；
// 返回 1 是等待到期，错误包装 ErrLockHeld 并带出到主节点日志里查找的提示；返回 4 是本会话已经持有这把锁，取锁报错
// 并关闭这条连接，错误后面不附带收尾的报错；其它取值都是错误。RELEASE 返回 0 是已释放，返回 4（锁不由本会话持有）
// 或其它取值时 Release 返回包装 ErrLockLost 的错误并丢弃这条连接。
func TestDamengLockReturnValues(t *testing.T) {
	key := damengLockKey("NMLX_TEST")
	request := "SELECT DBMS_LOCK.REQUEST(?, 6, ?) FROM DUAL"
	release := "SELECT DBMS_LOCK.RELEASE(?) FROM DUAL"
	t.Run("取到锁之后释放", func(t *testing.T) {
		d := &lockScriptDriver{}
		pool := scriptedLockPool(t, d)
		lock, err := acquireMigrationLock(context.Background(), pool, dialect.Dameng, lockWaitSettings(), nopLogf, nil)
		if err != nil {
			t.Fatalf("取迁移锁失败: %v", err)
		}
		if got, want := lock.identity, fmt.Sprintf("达梦键 %d，模式 NMLX_TEST，会话标识 55", key); got != want {
			t.Errorf("锁的标识 = %q, want %q", got, want)
		}
		if got := d.statements(); !slices.Contains(got, request) {
			t.Errorf("取锁的语句里没有 %q：%q", request, got)
		}
		if err := lock.Release(); err != nil {
			t.Fatalf("释放迁移锁失败: %v", err)
		}
		if got := d.statements(); !slices.Contains(got, release) {
			t.Errorf("释放的语句里没有 %q：%q", release, got)
		}
		assertConnectionReleased(t, pool, d, false)
	})
	t.Run("等待到期", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer("SELECT DBMS_LOCK.REQUEST(", int64(1))
		pool := scriptedLockPool(t, d)
		_, err := acquireMigrationLock(context.Background(), pool, dialect.Dameng, lockWaitSettings(), nopLogf, nil)
		if !errors.Is(err, ErrLockHeld) || !strings.Contains(err.Error(), "已等待 3 秒") || !strings.Contains(err.Error(), "达梦的咨询锁在数据字典里查不到") {
			t.Fatalf("REQUEST 返回 1 时报错 = %v, want 包装 ErrLockHeld、含等待时长与查找持锁会话的提示", err)
		}
		assertConnectionReleased(t, pool, d, false)
	})
	t.Run("本会话已经持有这把锁", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer("SELECT DBMS_LOCK.REQUEST(", int64(4))
		pool := scriptedLockPool(t, d)
		_, err := acquireMigrationLock(context.Background(), pool, dialect.Dameng, lockWaitSettings(), nopLogf, nil)
		if err == nil || !strings.Contains(err.Error(), "本会话已经持有这把迁移锁") || !strings.Contains(err.Error(), fmt.Sprintf("键 %d", key)) {
			t.Fatalf("REQUEST 返回 4 时报错 = %v, want 含「本会话已经持有这把迁移锁」与锁的键", err)
		}
		if strings.Contains(err.Error(), "\n") {
			t.Errorf("取锁失败的报错后面附带了收尾的报错：%v", err)
		}
		assertConnectionReleased(t, pool, d, true)
	})
	t.Run("其它取值", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer("SELECT DBMS_LOCK.REQUEST(", int64(3))
		pool := scriptedLockPool(t, d)
		_, err := acquireMigrationLock(context.Background(), pool, dialect.Dameng, lockWaitSettings(), nopLogf, nil)
		if err == nil || !strings.Contains(err.Error(), "DBMS_LOCK.REQUEST 返回了 3") {
			t.Fatalf("REQUEST 返回 3 时报错 = %v, want 含「DBMS_LOCK.REQUEST 返回了 3」", err)
		}
		assertConnectionReleased(t, pool, d, false)
	})
	for _, c := range []struct {
		name string
		got  int64
	}{
		{"4", 4},
		{"3", 3},
	} {
		t.Run("RELEASE 返回 "+c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			pool := scriptedLockPool(t, d)
			lock, err := acquireMigrationLock(context.Background(), pool, dialect.Dameng, lockWaitSettings(), nopLogf, nil)
			if err != nil {
				t.Fatalf("取迁移锁失败: %v", err)
			}
			d.setAnswer("SELECT DBMS_LOCK.RELEASE(", c.got)
			if err := lock.Release(); !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), fmt.Sprintf("释放语句的返回值是 %d", c.got)) {
				t.Fatalf("RELEASE 返回 %d 时 Release = %v, want 包装 ErrLockLost 并带出返回值", c.got, err)
			}
			if !lock.discarded {
				t.Errorf("释放失败的连接没有被丢弃")
			}
			assertConnectionReleased(t, pool, d, true)
		})
	}
}
