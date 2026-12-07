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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/godoes/gorm-kingbase/gokb"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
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
	// answers 按语句的开头给出这条查询语句返回的行，覆盖各库取锁与释放语句内置的回答；nil 的元素是 NULL。
	answers map[string][][]driver.Value
	// failures 按语句的开头给出这条语句的报错。
	failures map[string]error
	// executed 是执行过的全部语句，closed 是驱动连接被关闭的次数。
	executed []string
	closed   int
	// cancellableBegins 是带着可以取消的上下文开始事务的次数。
	cancellableBegins int
	// cancelledExecutions 是上下文已经结束时被执行的语句条数。
	cancelledExecutions int
	// blockOn 非空时，以它开头的语句（blockArg 非空时还要求有一个绑定参数等于它）一直等到上下文结束才开始返回：
	// blockErr 非 nil 时返回它；blockAnswered 为 true 时照常回答用例安排的结果；其余情况返回上下文的错误。
	// release 非 nil 时，这条语句等到 release 被关闭才返回，模拟不随取消中断、在服务端继续等到结束的语句。
	// deadAfterCancel 为 true 时，被取消的语句返回之后这条驱动连接不可再用，模拟驱动在上下文被取消时关闭连接。
	blockOn         string
	blockArg        string
	blockErr        error
	blockAnswered   bool
	release         chan struct{}
	deadAfterCancel bool
	// entered 在被挡住的语句开始等待时收到一个信号。
	entered chan struct{}
	// onArrive 非 nil 时，每条语句进入驱动时先调用它一次，用来在一条语句执行期间改变用例的状态（例如结束调用方的上下文）。
	onArrive func(query string)
}

// setAnswer 让以 prefix 开头的查询语句返回 values 这一行；不给 values 时返回空的结果集。
func (d *lockScriptDriver) setAnswer(prefix string, values ...driver.Value) {
	d.setRows(prefix, values)
}

// setRows 让以 prefix 开头的查询语句按先后返回 rows 这些行。
func (d *lockScriptDriver) setRows(prefix string, rows ...[]driver.Value) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.answers == nil {
		d.answers = map[string][][]driver.Value{}
	}
	d.answers[prefix] = rows
}

// answerRows 给出 rows 这些行组成的结果集。
func answerRows(rows [][]driver.Value) *scriptRows {
	if len(rows) == 0 {
		return &scriptRows{}
	}
	return &scriptRows{values: rows[0], rest: rows[1:]}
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

// answer 给出用例为 query 安排的回答：answered 为 true 时已经安排过，err 非 nil 时 query 报错，否则返回 rows 这些行。
func (d *lockScriptDriver) answer(query string) (rows [][]driver.Value, err error, answered bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for prefix, rows := range d.answers {
		if strings.HasPrefix(query, prefix) {
			return rows, nil, true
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

// cancelledCalls 返回上下文已经结束时被执行的语句条数。
func (d *lockScriptDriver) cancelledCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancelledExecutions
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
	// dead 表示这条连接不可再用：上下文被取消时驱动关闭了它。
	dead bool
}

// arrive 是每条语句进入驱动时的处理：上下文已经结束时语句以上下文的错误出错并记下这一条；连接不可用时以
// driver.ErrBadConn 出错；被挡住的语句等到上下文结束（release 非 nil 时再等到它被关闭）才开始返回。返回的 error 非 nil
// 时这条语句以它出错；返回 nil 时语句照常执行，按用例的安排回答。
func (c *lockScriptConn) arrive(ctx context.Context, query string, args []driver.NamedValue) error {
	c.d.record(query)
	if c.d.onArrive != nil {
		c.d.onArrive(query)
	}
	if err := ctx.Err(); err != nil {
		c.d.mu.Lock()
		c.d.cancelledExecutions++
		c.d.mu.Unlock()
		return err
	}
	if c.dead {
		return driver.ErrBadConn
	}
	if !c.d.blocks(query, args) {
		return nil
	}
	select {
	case c.d.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	if c.d.release != nil {
		<-c.d.release
	}
	if c.d.deadAfterCancel {
		c.dead = true
	}
	if c.d.blockAnswered {
		return nil
	}
	if c.d.blockErr != nil {
		return c.d.blockErr
	}
	return ctx.Err()
}

// blocks 报告这条语句是不是用例安排的被挡住的语句：以 blockOn 开头，blockArg 非空时有一个绑定参数等于它。
func (d *lockScriptDriver) blocks(query string, args []driver.NamedValue) bool {
	if d.blockOn == "" || !strings.HasPrefix(query, d.blockOn) {
		return false
	}
	if d.blockArg == "" {
		return true
	}
	return slices.ContainsFunc(args, func(arg driver.NamedValue) bool { return arg.Value == d.blockArg })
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
func (c *lockScriptConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.arrive(ctx, query, args); err != nil {
		return nil, err
	}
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
func (c *lockScriptConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.arrive(ctx, query, args); err != nil {
		return nil, err
	}
	if rows, err, answered := c.d.answer(query); answered {
		if err != nil {
			return nil, err
		}
		return answerRows(rows), nil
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
	case strings.HasPrefix(query, mysqlReadSQLMode):
		return &scriptRows{values: []driver.Value{"STRICT_TRANS_TABLES"}}, nil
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

// scriptRows 是查询结果集：values 是第一行，rest 是后面的行；values 为 nil 时没有行。
type scriptRows struct {
	values []driver.Value
	rest   [][]driver.Value
	next   int
}

// Columns 实现 driver.Rows：列名不被读取。
func (r *scriptRows) Columns() []string {
	return make([]string, len(r.values))
}

// Close 实现 driver.Rows。
func (r *scriptRows) Close() error { return nil }

// Next 实现 driver.Rows：按先后给出各行，之后报告结果集结束。
func (r *scriptRows) Next(dest []driver.Value) error {
	if r.values == nil || r.next > len(r.rest) {
		return io.EOF
	}
	row := r.values
	if r.next > 0 {
		row = r.rest[r.next-1]
	}
	copy(dest, row)
	r.next++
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

// expiringContext 是可以由用例触发到期的上下文：到期之后 Done 关闭，Err 返回 context.DeadlineExceeded。
type expiringContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

// newExpiringContext 给出一个还没有到期的上下文。
func newExpiringContext() *expiringContext {
	return &expiringContext{Context: context.Background(), done: make(chan struct{})}
}

// Done 返回到期的信号。
func (c *expiringContext) Done() <-chan struct{} { return c.done }

// Err 在到期之后返回 context.DeadlineExceeded。
func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// expire 让上下文到期。
func (c *expiringContext) expire() { c.once.Do(func() { close(c.done) }) }

// callerEnd 是调用方结束这次迁移的一种情形：start 给出调用方的上下文与让它结束的函数，want 是上下文结束之后的错误，
// what 是「调用方取消」的错误里说明原因的那一句。
type callerEnd struct {
	name  string
	start func() (context.Context, func())
	want  error
	what  string
}

// callerEnds 是调用方结束这次迁移的两种情形。
var callerEnds = []callerEnd{
	{"调用方取消上下文", func() (context.Context, func()) {
		ctx, cancel := context.WithCancel(context.Background())
		return ctx, cancel
	}, context.Canceled, "这次迁移被调用方取消"},
	{"调用方给定的期限已到", func() (context.Context, func()) {
		ctx := newExpiringContext()
		return ctx, ctx.expire
	}, context.DeadlineExceeded, "调用方给定的期限已到，这次迁移被取消"},
}

// awaitBlocked 等到用例安排的被挡住的语句开始等待：5 秒之内没有等到时判测试失败。
func awaitBlocked(t *testing.T, d *lockScriptDriver) {
	t.Helper()
	select {
	case <-d.entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("被挡住的语句 5 秒之内没有开始执行：%q", d.statements())
	}
}

// awaitError 等待 done 给出的错误：5 秒之内没有返回时判测试失败。
func awaitError(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("取迁移锁在 5 秒之内没有返回")
		return nil
	}
}

// lockStatementPrefix 给出 kind 上取迁移锁的语句的开头。
func lockStatementPrefix(kind dialect.Kind) string {
	switch {
	case isPostgresFamily(kind):
		return "SELECT pg_advisory_lock("
	case kind == dialect.MySQL:
		return "SELECT GET_LOCK("
	}
	return "SELECT DBMS_LOCK.REQUEST("
}

// unlockStatementPrefix 给出 kind 上释放迁移锁的语句的开头。
func unlockStatementPrefix(kind dialect.Kind) string {
	switch {
	case isPostgresFamily(kind):
		return "SELECT pg_advisory_unlock("
	case kind == dialect.MySQL:
		return "SELECT RELEASE_LOCK("
	}
	return "SELECT DBMS_LOCK.RELEASE("
}

// inOrder 报告 executed 是否按 statements 给出的先后包含它们：每条都出现，并且前一条在下一条之前。
func inOrder(executed []string, statements ...string) bool {
	last := -1
	for _, statement := range statements {
		at := slices.Index(executed, statement)
		if at <= last {
			return false
		}
		last = at
	}
	return true
}

// hasPrefix 报告 executed 里有没有以 prefix 开头的语句。
func hasPrefix(executed []string, prefix string) bool {
	return slices.ContainsFunc(executed, func(statement string) bool { return strings.HasPrefix(statement, prefix) })
}

// assertCallerEnded 核对报错是调用方结束了这次迁移：包装 end.want，写明 step 这一步被取消以及 end.what，detail 是错误里
// 写出的数据库返回的错误（空串表示不写），不是 ErrLockHeld、ErrLockLost 或 ErrLockPooler，后面不附带收尾的报错。
// detail 以上下文错误的文本结尾时，数据库返回的错误包装了上下文的错误，错误的末尾没有重复写出它。
func assertCallerEnded(t *testing.T, err error, end callerEnd, step, detail string) {
	t.Helper()
	if !errors.Is(err, end.want) {
		t.Fatalf("报错 = %v, want 包装 %v", err, end.want)
	}
	for _, absent := range []error{ErrLockHeld, ErrLockLost, ErrLockPooler} {
		if errors.Is(err, absent) {
			t.Errorf("报错 %v 被归入了 %v", err, absent)
		}
	}
	want := step + "时" + end.what
	if detail != "" {
		want += "（" + detail + "）"
	}
	if !strings.HasSuffix(detail, end.want.Error()) {
		want += ": " + end.want.Error()
	}
	if err.Error() != want {
		t.Errorf("报错 = %q, want %q", err, want)
	}
}

// TestLockWaitCancelledByCaller 是等迁移锁期间调用方结束了这次迁移：调用方取消上下文，或者调用方给定的期限已到。
// 各库取锁语句被取消后的返回不同——PostgreSQL 的驱动返回上下文的错误并关闭连接，openGauss 返回驱动的取消错误并
// 关闭连接，金仓返回驱动的取消错误而会话照常可用，MySQL 的驱动返回上下文的错误并关闭网络连接，达梦的语句不随取消
// 返回、等到持锁的一方释放才以连接不可再用返回——取锁的报错一律包装上下文的错误，写明等迁移锁时被取消，不是
// ErrLockHeld，后面不附带收尾的报错。
//
// 没有取到锁的连接不执行释放语句。PostgreSQL 系在取锁语句出错之后撤掉等待上限：复原语句不带已经结束的上下文执行；
// 复原不了的连接被丢弃，会话照常可用的连接复原之后归还连接池。驱动报告连接不可再用（达梦）时 database/sql 已经
// 关闭这条连接；MySQL 的驱动在内部关闭网络连接，执行器归还这条连接时 database/sql 在复位会话时发现它不可再用，
// 不把它放回连接池（脚本驱动不复位会话，用例里这条连接照常归还）。
func TestLockWaitCancelledByCaller(t *testing.T) {
	// cancelled 是 openGauss 与金仓的驱动对被取消的语句返回的错误：它不带上下文的错误。
	cancelled := errors.New("canceling statement due to user request")
	cases := []struct {
		name string
		kind dialect.Kind
		// arrange 让取锁语句等到上下文结束，并决定它此后怎样返回。
		arrange func(d *lockScriptDriver)
		// detail 是错误里写出的数据库返回的错误，空串表示不写。
		detail string
		// discarded 表示这条连接不回连接池。
		discarded bool
	}{
		{"PostgreSQL", dialect.PostgreSQL, func(d *lockScriptDriver) {
			d.blockOn, d.deadAfterCancel = lockStatementPrefix(dialect.PostgreSQL), true
		}, "", true},
		{"openGauss", dialect.OpenGauss, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr, d.deadAfterCancel = lockStatementPrefix(dialect.OpenGauss), cancelled, true
		}, "数据库返回的错误：canceling statement due to user request", true},
		{"金仓", dialect.Kingbase, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr = lockStatementPrefix(dialect.Kingbase), cancelled
		}, "数据库返回的错误：canceling statement due to user request", false},
		{"MySQL", dialect.MySQL, func(d *lockScriptDriver) {
			d.blockOn, d.deadAfterCancel = lockStatementPrefix(dialect.MySQL), true
		}, "", false},
		{"达梦", dialect.Dameng, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr, d.release = lockStatementPrefix(dialect.Dameng), driver.ErrBadConn, make(chan struct{})
		}, "数据库返回的错误：driver: bad connection", true},
	}
	for _, c := range cases {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+end.name, func(t *testing.T) {
				d := &lockScriptDriver{idleTimeout: true, holders: 1, entered: make(chan struct{}, 1)}
				c.arrange(d)
				pool := scriptedLockPool(t, d)
				ctx, endCaller := end.start()
				defer endCaller()
				done := make(chan error, 1)
				go func() {
					_, err := acquireMigrationLock(ctx, pool, c.kind, lockWaitSettings(), nopLogf, nil)
					done <- err
				}()
				awaitBlocked(t, d)
				endCaller()
				if d.release != nil {
					// 达梦上被取消的取锁语句不随取消返回：持锁的一方释放之后才返回。
					select {
					case err := <-done:
						t.Fatalf("取锁语句随取消就返回了：%v", err)
					case <-time.After(300 * time.Millisecond):
					}
					close(d.release)
				}
				err := awaitError(t, done)
				assertCallerEnded(t, err, end, stepWaitLock, c.detail)

				executed := d.statements()
				if hasPrefix(executed, unlockStatementPrefix(c.kind)) || slices.Contains(executed, "SELECT 1") {
					t.Errorf("没有取到迁移锁，连接上却执行了释放语句或保活语句：%q", executed)
				}
				if n := d.cancelledCalls(); n != 0 {
					t.Errorf("上下文结束之后又在持锁连接上执行了 %d 条语句：%q", n, executed)
				}
				if isPostgresFamily(c.kind) {
					// 取锁之前设置的等待上限在取锁语句出错之后撤掉。
					limit, undo := "SET lock_timeout = 3000", "RESET lock_timeout"
					if c.kind == dialect.OpenGauss {
						limit, undo = "SET statement_timeout = 3000", "RESET statement_timeout"
					}
					if !inOrder(executed, limit, fmt.Sprintf("SELECT pg_advisory_lock(%d)", pgAdvisoryKey), undo) {
						t.Errorf("取锁的语句里没有按「设置等待上限、取锁、撤掉等待上限」的先后：%q", executed)
					}
				}
				assertConnectionReleased(t, pool, d, c.discarded)
			})
		}
	}
}

// TestLockWaitExpiryAfterCallerEnded 是等待迁移锁的上限到点与调用方结束上下文同时发生：取锁语句以等待到期返回（PostgreSQL
// 系是等锁到期的错误码，MySQL 的 GET_LOCK 返回 0，达梦的 DBMS_LOCK.REQUEST 返回 1）时调用方的上下文已经结束，取锁的
// 报错先按调用方取消归类，不按 ErrLockHeld 报告，也不查询持锁会话。上下文没有结束时报错是 ErrLockHeld（TestMySQLLockReturnValues
// 与 TestDamengLockReturnValues 的「等待到期」）。
func TestLockWaitExpiryAfterCallerEnded(t *testing.T) {
	for _, c := range []struct {
		name    string
		kind    dialect.Kind
		arrange func(d *lockScriptDriver)
		detail  string
	}{
		{"PostgreSQL", dialect.PostgreSQL, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr = lockStatementPrefix(dialect.PostgreSQL), &pgconn.PgError{Severity: "ERROR", Code: "55P03", Message: "canceling statement due to lock timeout"}
		}, "数据库返回的错误：ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"},
		{"openGauss", dialect.OpenGauss, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr = lockStatementPrefix(dialect.OpenGauss), &ogpq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}
		}, "数据库返回的错误：pq: canceling statement due to statement timeout"},
		{"金仓", dialect.Kingbase, func(d *lockScriptDriver) {
			d.blockOn, d.blockErr = lockStatementPrefix(dialect.Kingbase), &gokb.Error{Code: "55P03", Message: "由于锁超时，取消语句操作"}
		}, "数据库返回的错误：kb: 由于锁超时，取消语句操作"},
		{"MySQL", dialect.MySQL, func(d *lockScriptDriver) {
			d.blockOn, d.blockAnswered = lockStatementPrefix(dialect.MySQL), true
			d.setAnswer("SELECT GET_LOCK(", int64(0))
			d.setAnswer("SELECT IS_USED_LOCK(", int64(99))
		}, ""},
		{"达梦", dialect.Dameng, func(d *lockScriptDriver) {
			d.blockOn, d.blockAnswered = lockStatementPrefix(dialect.Dameng), true
			d.setAnswer("SELECT DBMS_LOCK.REQUEST(", int64(1))
		}, ""},
	} {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+end.name, func(t *testing.T) {
				d := &lockScriptDriver{idleTimeout: true, holders: 1, entered: make(chan struct{}, 1)}
				c.arrange(d)
				pool := scriptedLockPool(t, d)
				ctx, endCaller := end.start()
				defer endCaller()
				done := make(chan error, 1)
				go func() {
					_, err := acquireMigrationLock(ctx, pool, c.kind, lockWaitSettings(), nopLogf, nil)
					done <- err
				}()
				awaitBlocked(t, d)
				endCaller()
				assertCallerEnded(t, awaitError(t, done), end, stepWaitLock, c.detail)
				if executed := d.statements(); hasPrefix(executed, "SELECT IS_USED_LOCK(") {
					t.Errorf("调用方已经结束了这次迁移，仍然按等待到期查询了持锁会话：%q", executed)
				}
				assertConnectionReleased(t, pool, d, false)
			})
		}
	}
}

// TestLockWaitExpiryBeforeCallerEndsDuringUndo 是 PostgreSQL 系上取锁语句以等待到期返回之后、撤掉等待上限的语句执行期间
// 调用方才结束上下文：归类以取锁语句返回的那一刻为准，报错仍是包装 ErrLockHeld 的错误，不按调用方取消归类；调用方
// 的上下文已经结束，持锁会话不再查询，错误里写明查询失败；撤掉等待上限成功，连接归还连接池。
func TestLockWaitExpiryBeforeCallerEndsDuringUndo(t *testing.T) {
	for _, c := range []struct {
		name   string
		kind   dialect.Kind
		undo   string
		waited error
	}{
		{"PostgreSQL", dialect.PostgreSQL, "RESET lock_timeout", &pgconn.PgError{Severity: "ERROR", Code: "55P03", Message: "canceling statement due to lock timeout"}},
		{"openGauss", dialect.OpenGauss, "RESET statement_timeout", &ogpq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}},
		{"金仓", dialect.Kingbase, "RESET lock_timeout", &gokb.Error{Code: "55P03", Message: "由于锁超时，取消语句操作"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true, entered: make(chan struct{}, 1)}
			d.setFailure(lockStatementPrefix(c.kind), c.waited)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.onArrive = func(query string) {
				if strings.HasPrefix(query, c.undo) {
					cancel()
				}
			}
			pool := scriptedLockPool(t, d)

			_, err := acquireMigrationLock(ctx, pool, c.kind, lockWaitSettings(), nopLogf, nil)

			if !errors.Is(err, ErrLockHeld) || errors.Is(err, context.Canceled) {
				t.Fatalf("撤掉等待上限期间调用方才结束上下文时报错 = %v，包装 ErrLockHeld = %v，期望是等待到期的错误", err, errors.Is(err, ErrLockHeld))
			}
			if !strings.Contains(err.Error(), "另一个副本正在迁移") || strings.Contains(err.Error(), "被调用方取消") {
				t.Errorf("报错 = %q，期望写明另一个副本正在迁移，不写被调用方取消", err)
			}
			if executed := d.statements(); hasPrefix(executed, "SELECT a.pid, a.application_name") {
				t.Errorf("调用方的上下文已经结束，仍然查询了持锁会话：%q", executed)
			}
			assertConnectionReleased(t, pool, d, false)
		})
	}
}

// TestLockWaitUndoFailure 是 PostgreSQL 系取锁语句出错之后撤掉等待上限也出错（出错的原因不是连接不可再用）：
// 这条连接不回连接池。调用方没有结束上下文时报错并列给出两份错误，第二份都是撤掉等待上限的错误，第一份是取锁语句
// 出错的原因：取锁语句以其它的错误出错时是这条错误，等待到期时是包装 ErrLockHeld、带出持锁会话的错误。调用方已经结束
// 了上下文时报错按调用方取消归类，两份错误都写在说明里。
func TestLockWaitUndoFailure(t *testing.T) {
	const undoFailed = `在持有迁移锁的连接上执行 "RESET lock_timeout" 失败: 模拟的撤掉等待上限失败`
	const statementFailed = "模拟的取锁语句出错"
	const holder = "另一个副本正在迁移，已等待 3 秒；持锁会话：pid=99 application_name=nookmux-migration:holder client=10.0.0.8 state=active"
	arrange := func(d *lockScriptDriver) {
		d.setFailure("RESET lock_timeout", errors.New("模拟的撤掉等待上限失败"))
	}
	for _, c := range []struct {
		name string
		// arrangeLock 让取锁语句出错。
		arrangeLock func(d *lockScriptDriver)
		// first 是报错里的第一份错误，held 表示它包装 ErrLockHeld。
		first string
		held  bool
	}{
		{"取锁语句出错", func(d *lockScriptDriver) {
			d.setFailure("SELECT pg_advisory_lock(", errors.New(statementFailed))
		}, statementFailed, false},
		{"等待到期", func(d *lockScriptDriver) {
			d.setFailure("SELECT pg_advisory_lock(", &pgconn.PgError{Severity: "ERROR", Code: "55P03", Message: "canceling statement due to lock timeout"})
		}, holder, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true}
			c.arrangeLock(d)
			arrange(d)
			// 等待到期时执行器查询持锁会话，把它写进错误。
			d.setRows("SELECT a.pid, a.application_name", []driver.Value{int64(99), "nookmux-migration:holder", "10.0.0.8", "active"})
			pool := scriptedLockPool(t, d)
			_, err := acquireMigrationLock(context.Background(), pool, dialect.PostgreSQL, lockWaitSettings(), nopLogf, nil)
			if err == nil || err.Error() != c.first+"\n"+undoFailed {
				t.Fatalf("取锁语句与撤掉等待上限都出错时报错 = %q, want 并列给出两份错误 %q", err, c.first+"\n"+undoFailed)
			}
			if errors.Is(err, ErrLockHeld) != c.held || errors.Is(err, context.Canceled) {
				t.Errorf("调用方没有结束上下文，报错 = %v，包装 ErrLockHeld = %v, want %v", err, errors.Is(err, ErrLockHeld), c.held)
			}
			assertConnectionReleased(t, pool, d, true)
		})
	}
	for _, end := range callerEnds {
		t.Run("调用方结束了上下文，"+end.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true, entered: make(chan struct{}, 1), blockOn: lockStatementPrefix(dialect.Kingbase), blockErr: errors.New("模拟的取消")}
			arrange(d)
			pool := scriptedLockPool(t, d)
			ctx, endCaller := end.start()
			defer endCaller()
			done := make(chan error, 1)
			go func() {
				_, err := acquireMigrationLock(ctx, pool, dialect.Kingbase, lockWaitSettings(), nopLogf, nil)
				done <- err
			}()
			awaitBlocked(t, d)
			endCaller()
			assertCallerEnded(t, awaitError(t, done), end, stepWaitLock, undoFailed+"；数据库返回的错误：模拟的取消")
			assertConnectionReleased(t, pool, d, true)
		})
	}
}

// TestLockSetupCancelledByCaller 是取迁移锁期间取到锁之前与之后的语句被调用方取消打断（等待上限、当前库名、模式名、
// 撤掉等待上限、确认持有者、会话号与连接号、会话参数）：出错的语句按它所在的步骤归类，报错包装上下文的错误并写出
// 数据库返回的错误；收尾时的语句不带已经结束的上下文执行，带着锁的连接先释放迁移锁再把连接归还连接池，撤不掉
// 等待上限的连接带着锁被丢弃。
func TestLockSetupCancelledByCaller(t *testing.T) {
	cancelled := errors.New("interrupted")
	for _, c := range []struct {
		name    string
		kind    dialect.Kind
		blocked string
		// step 是被打断的语句所在的步骤，detail 是数据库返回的错误里带步骤说明的部分。
		step, detail string
		// discarded 表示收尾时这条连接被丢弃；beforeLock 表示被打断的语句在取锁语句之前。
		discarded, beforeLock bool
	}{
		{name: "PostgreSQL，设置等待上限", kind: dialect.PostgreSQL, blocked: "SET lock_timeout", step: stepWaitLock,
			detail: `在持有迁移锁的连接上执行 "SET lock_timeout = 3000" 失败: interrupted`, beforeLock: true},
		{name: "MySQL，读取当前库名", kind: dialect.MySQL, blocked: "SELECT DATABASE()", step: "读取 MySQL 当前库名", detail: "interrupted", beforeLock: true},
		{name: "达梦，读取模式名", kind: dialect.Dameng, blocked: "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')", step: "读取达梦当前模式名",
			detail: "interrupted", beforeLock: true},
		{name: "PostgreSQL，撤掉等待上限", kind: dialect.PostgreSQL, blocked: "RESET lock_timeout", step: stepLockSettings,
			detail: `在持有迁移锁的连接上执行 "RESET lock_timeout" 失败: interrupted`, discarded: true},
		{name: "PostgreSQL，确认持有者", kind: dialect.PostgreSQL, blocked: "SELECT count(*) FROM pg_locks", step: stepLockSettings, detail: "interrupted"},
		{name: "PostgreSQL，读取会话号", kind: dialect.PostgreSQL, blocked: "SELECT pg_backend_pid()", step: "读取持有迁移锁的连接的会话号", detail: "interrupted"},
		{name: "PostgreSQL，设置 application_name", kind: dialect.PostgreSQL, blocked: "SET application_name", step: stepLockSettings,
			detail: `在持有迁移锁的连接上执行 "SET application_name = 'nookmux-migration:test'" 失败: interrupted`},
		{name: "PostgreSQL，设置空闲超时", kind: dialect.PostgreSQL, blocked: "SET idle_session_timeout", step: "设置持有迁移锁的连接的空闲超时",
			detail: `在持有迁移锁的连接上执行 "SET idle_session_timeout = '10800000ms'" 失败: interrupted`},
		{name: "MySQL，读取连接号", kind: dialect.MySQL, blocked: "SELECT CONNECTION_ID()", step: "读取 MySQL 连接号", detail: "interrupted"},
		{name: "MySQL，设置空闲超时", kind: dialect.MySQL, blocked: "SET SESSION wait_timeout = 10800", step: "设置持有迁移锁的连接的空闲超时",
			detail: `在持有迁移锁的连接上执行 "SET SESSION wait_timeout = 10800" 失败: interrupted`},
		{name: "达梦，读取会话标识", kind: dialect.Dameng, blocked: "SELECT SYS_CONTEXT('USERENV', 'SID')", step: "读取达梦会话标识", detail: "interrupted"},
	} {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+end.name, func(t *testing.T) {
				d := &lockScriptDriver{idleTimeout: true, holders: 1, entered: make(chan struct{}, 1), blockOn: c.blocked, blockErr: cancelled}
				pool := scriptedLockPool(t, d)
				ctx, endCaller := end.start()
				defer endCaller()
				done := make(chan error, 1)
				go func() {
					_, err := acquireMigrationLock(ctx, pool, c.kind, lockWaitSettings(), nopLogf, nil)
					done <- err
				}()
				awaitBlocked(t, d)
				endCaller()
				assertCallerEnded(t, awaitError(t, done), end, c.step, "数据库返回的错误："+c.detail)

				executed := d.statements()
				firstOf := func(prefix string) int {
					return slices.IndexFunc(executed, func(statement string) bool { return strings.HasPrefix(statement, prefix) })
				}
				lock, blocked, unlock := firstOf(lockStatementPrefix(c.kind)), firstOf(c.blocked), firstOf(unlockStatementPrefix(c.kind))
				if c.beforeLock {
					// 取到锁之前被打断：没有执行取锁语句与释放语句。
					if lock >= 0 || unlock >= 0 {
						t.Errorf("取到锁之前就被打断，连接上却执行了取锁语句或者释放语句：%q", executed)
					}
				} else {
					if c.discarded {
						// 撤不掉等待上限的连接带着锁被丢弃：会话结束时锁随之释放，不执行释放语句。
						if unlock >= 0 {
							t.Errorf("带着锁被丢弃的连接上执行了释放语句：%q", executed)
						}
						unlock = len(executed)
					}
					if !(lock >= 0 && lock < blocked && blocked < unlock) {
						t.Errorf("取锁语句、被打断的语句与释放语句的先后不对：%q", executed)
					}
				}
				if n := d.cancelledCalls(); n != 0 {
					t.Errorf("上下文结束之后又在持锁连接上执行了 %d 条语句：%q", n, executed)
				}
				assertConnectionReleased(t, pool, d, c.discarded)
			})
		}
	}
}

// TestLockCancelledBeforeTakingConnection 是调用方的上下文在取迁移锁之前就已经结束：取出持锁连接这一步的报错按调用方
// 取消归类，连接池里没有取出连接，也没有执行任何语句。
func TestLockCancelledBeforeTakingConnection(t *testing.T) {
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			d := &lockScriptDriver{idleTimeout: true}
			pool := scriptedLockPool(t, d)
			ctx, endCaller := end.start()
			endCaller()
			_, err := acquireMigrationLock(ctx, pool, dialect.PostgreSQL, lockWaitSettings(), nopLogf, nil)
			assertCallerEnded(t, err, end, "取出持有迁移锁的连接", "")
			if executed := d.statements(); len(executed) != 0 {
				t.Errorf("上下文已经结束，仍然执行了语句：%q", executed)
			}
			assertConnectionReleased(t, pool, d, false)
		})
	}
}

// sqliteLockOptions 是 SQLite 上取写锁的用例用的选项：两条轨道都执行，等写锁的上限 1 秒。
func sqliteLockOptions() Options {
	return Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), LockWait: time.Second}
}

// TestSQLiteLockStepsCancelledByCaller 是 SQLite 上取写锁之前的步骤被调用方取消：取出持有写锁的连接、读取或者设置
// busy_timeout 与 foreign_keys 的语句被打断时，报错按调用方取消归类，写明被取消的步骤，包装上下文的错误，不是
// ErrLockHeld；这些步骤出错之后复原连接上的设置与归还连接不带已经结束的上下文执行。等写锁的语句不随调用方结束上下文中断，见
// TestSQLiteLockWaitOutlastsCallerEnd。
func TestSQLiteLockStepsCancelledByCaller(t *testing.T) {
	for _, end := range callerEnds {
		t.Run("取出持有写锁的连接，"+end.name, func(t *testing.T) {
			ctx, endCaller := end.start()
			endCaller()
			err := Run(ctx, samplePlan(t), openSQLiteHandle(t), sqliteLockOptions())
			assertCallerEnded(t, err, end, "取出持有 SQLite 写锁的连接", "")
		})
	}
	for _, c := range []struct {
		name, blocked, step string
	}{
		{"读取 busy_timeout", "PRAGMA busy_timeout", "读取 SQLite 连接的 busy_timeout"},
		{"读取 foreign_keys", "PRAGMA foreign_keys", "读取 SQLite 连接的 foreign_keys"},
		{"设置 busy_timeout", "PRAGMA busy_timeout = ", "设置 SQLite 连接的 busy_timeout"},
		{"设置 foreign_keys", "PRAGMA foreign_keys = OFF", "设置 SQLite 连接的 foreign_keys"},
	} {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+end.name, func(t *testing.T) {
				d := &lockScriptDriver{entered: make(chan struct{}, 1), blockOn: c.blocked, blockErr: errors.New("模拟的打断")}
				d.setAnswer("PRAGMA busy_timeout", int64(0))
				d.setAnswer("PRAGMA foreign_keys", int64(0))
				pool := scriptedLockPool(t, d)
				target := dbstore.NewHandle(&gorm.DB{Config: &gorm.Config{ConnPool: pool}}, dialect.SQLite)
				ctx, endCaller := end.start()
				defer endCaller()
				done := make(chan error, 1)
				go func() {
					done <- Run(ctx, samplePlan(t), target, sqliteLockOptions())
				}()
				awaitBlocked(t, d)
				endCaller()
				assertCallerEnded(t, awaitError(t, done), end, c.step, "数据库返回的错误：模拟的打断")
				if executed := d.statements(); d.cancelledCalls() != 0 {
					t.Errorf("上下文结束之后又执行了语句：%q", executed)
				}
				assertConnectionReleased(t, pool, d, false)
			})
		}
	}
}

// TestSQLiteLockWaitOutlastsCallerEnd 是 SQLite 上等写锁期间调用方结束了这次迁移（取消上下文，或者调用方给定的期限
// 已到）：取写锁的语句 BEGIN IMMEDIATE 在 busy_timeout 之内的等待不随调用方结束上下文中断，另一个连接持有写锁时执行器
// 一直等到等待上限到点、语句以 SQLITE_BUSY 返回才结束，报错是 ErrLockHeld、写明已等待的时长，不按调用方取消归类。
// 执行器返回之后持有写锁的连接归还了连接池，busy_timeout 复原成迁移之前的值；持有写锁的事务结束之后再执行迁移成功。
func TestSQLiteLockWaitOutlastsCallerEnd(t *testing.T) {
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "schema.db")
			handle, err := dbstore.Open(dialect.SQLite, path)
			if err != nil {
				t.Fatalf("打开 SQLite 库失败: %v", err)
			}
			t.Cleanup(func() { _ = handle.Close() })
			pool := livePool(t, handle)
			rival, err := dbstore.Open(dialect.SQLite, path)
			if err != nil {
				t.Fatalf("打开同一个 SQLite 库的另一个句柄失败: %v", err)
			}
			t.Cleanup(func() { _ = rival.Close() })
			holder := liveConn(t, livePool(t, rival))
			liveExec(t, holder, "BEGIN IMMEDIATE")

			opts := sqliteLockOptions()
			// busyTimeout 读出连接池里一条连接上的 busy_timeout，读完就把这条连接归还。
			busyTimeout := func() string {
				probe := liveConn(t, pool)
				defer func() { _ = probe.Close() }()
				return liveString(t, probe, "PRAGMA busy_timeout")
			}
			before := busyTimeout()
			ctx, endCaller := end.start()
			defer endCaller()
			started := time.Now()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, samplePlan(t), handle, opts) }()
			// 执行器取出连接、设置 busy_timeout 之后才开始等写锁：等它取出连接，再留出这两条语句的时间。
			for pool.Stats().InUse == 0 {
				if time.Since(started) > 5*time.Second {
					t.Fatalf("执行器 5 秒之内没有取出持有写锁的连接")
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			endCaller()
			var runErr error
			select {
			case runErr = <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("等待上限 %v，执行器 10 秒之内没有返回", opts.LockWait)
			}
			elapsed := time.Since(started)
			if !errors.Is(runErr, ErrLockHeld) || errors.Is(runErr, end.want) {
				t.Fatalf("等写锁期间调用方结束了这次迁移，执行器的错误 = %v, want 包装 ErrLockHeld 而不包装 %v", runErr, end.want)
			}
			// busy_timeout 的等待按 SQLite 的睡眠间隔计时，返回的时刻比等待上限略早。
			if earliest := opts.LockWait - 100*time.Millisecond; elapsed < earliest {
				t.Errorf("调用方在 %v 之前结束了这次迁移，等待上限 %v 还没有到，执行器 %v 就返回了：%v", earliest, opts.LockWait, elapsed, runErr)
			}
			if want := "另一个副本正在迁移，已等待 1 秒：另一个进程正在迁移这个库"; runErr.Error() != want {
				t.Errorf("报错 = %q, want %q", runErr, want)
			}
			if inUse := pool.Stats().InUse; inUse != 0 {
				t.Errorf("执行器返回之后连接池里还有 %d 条在用的连接", inUse)
			}
			liveExec(t, holder, "ROLLBACK")
			if after := busyTimeout(); after != before {
				t.Errorf("迁移结束之后连接上的 busy_timeout = %s，迁移之前是 %s", after, before)
			}
			if err := Run(context.Background(), samplePlan(t), handle, opts); err != nil {
				t.Fatalf("持有写锁的事务结束之后再执行迁移失败: %v", err)
			}
		})
	}
}
