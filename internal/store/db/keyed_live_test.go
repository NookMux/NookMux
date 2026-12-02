package dbstore_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	"github.com/go-sql-driver/mysql"
	dm8 "github.com/godoes/gorm-dameng/dm8"
	"github.com/godoes/gorm-kingbase/gokb"
	"github.com/jackc/pgx/v5/pgconn"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

// 按键写入（Upsert 与 InsertIgnore）在六个真实数据库上共用的助手，以及两个方法共有的行为测试。

const (
	// keyedDeadlockMySQL 是 MySQL 的死锁错误号（ER_LOCK_DEADLOCK）。
	keyedDeadlockMySQL = 1213
	// keyedDeadlockDameng 是达梦的死锁错误码。
	keyedDeadlockDameng = -6403
	// keyedDeadlockSQLState 是 PostgreSQL、openGauss、金仓共用的死锁 SQLSTATE（deadlock_detected）。
	keyedDeadlockSQLState = "40P01"
	// keyedDamengSavepointLimit 是达梦报「超出保存点上限」的错误码：一个事务里未释放的保存点最多 512 个。
	keyedDamengSavepointLimit = -2288
	// keyedWriteTimeout 是可能被别的连接挡住的按键写入调用的上下文超时。
	keyedWriteTimeout = 30 * time.Second
	// keyedWriteAttempts 是达梦上一批最多执行的次数，含首次。
	keyedWriteAttempts = 3
)

// openKeyedLive 打开当前种类库的句柄，建出按键写入测试的全部表并清空它们。
func openKeyedLive(t *testing.T) *dbstore.Handle {
	t.Helper()
	handle := openLiveHandle(t, keyedModels()...)
	clearKeyedTables(t, handle)
	return handle
}

// clearKeyedTables 清空按键写入测试用到的全部表，连软删的行一起。
func clearKeyedTables(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	for _, model := range keyedModels() {
		clearKeyedTable(t, handle, model)
	}
}

// assertKeyedTablesEmpty 断言按键写入测试用到的全部表里没有行。
func assertKeyedTablesEmpty(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	for _, model := range keyedModels() {
		if count := countTable(t, handle, model); count != 0 {
			t.Errorf("表 %T 里有 %d 行, want 0 行", model, count)
		}
	}
}

// keyedScope 返回 handle 的一个会话，它发出的每条语句都记进 log。
func keyedScope(handle *dbstore.Handle, log *keyedStatementLog) *dbstore.Handle {
	return handle.Session(&gorm.Session{Logger: log})
}

// keyedOnlyDameng 让测试只适用于达梦。
func keyedOnlyDameng(t *testing.T) {
	t.Helper()
	if kind := currentKind(t); kind != dialect.Dameng {
		t.Skipf("只适用于达梦，当前是 %s", kind)
	}
}

// keyedStep 给出一条语句在按键写入的协议里是哪一步：按 key 取行（先锁键或核对）、建立保存点、写入、
// 回滚到保存点、释放保存点。都不是时返回「其它:」加语句文本。
func keyedStep(text string) string {
	switch {
	case strings.HasPrefix(text, "SELECT"):
		return "select"
	case strings.HasPrefix(text, "SAVEPOINT "):
		return "savepoint"
	case strings.HasPrefix(text, "RELEASE SAVEPOINT "):
		return "release"
	case strings.HasPrefix(text, "ROLLBACK TO SAVEPOINT "):
		return "rollback"
	case isKeyedWrite(text):
		return "write"
	}
	return "其它:" + text
}

// keyedSavepointCommand 匹配一条保存点命令，捕获保存点的名字。
var keyedSavepointCommand = regexp.MustCompile(`^(?:SAVEPOINT|RELEASE SAVEPOINT|ROLLBACK TO SAVEPOINT) (dbstore_sp[0-9]+)$`)

// keyedSteps 把一批语句各自的步骤按顺序列出。
func keyedSteps(statements []keyedStatement) []string {
	steps := make([]string, len(statements))
	for i, statement := range statements {
		steps[i] = keyedStep(statement.text)
	}
	return steps
}

// keyedAttemptOutline 把一次按键写入发出的语句按达梦的尝试归并：从建立保存点到释放保存点是一次尝试，
// 中间回滚过保存点的记作 redone，否则记作 done。其余步骤不计入。
func keyedAttemptOutline(statements []keyedStatement) []string {
	var outline []string
	started, redone := false, false
	for _, statement := range statements {
		switch keyedStep(statement.text) {
		case "savepoint":
			started, redone = true, false
		case "rollback":
			redone = true
		case "release":
			switch {
			case !started:
				outline = append(outline, "没有保存点的释放")
			case redone:
				outline = append(outline, "redone")
			default:
				outline = append(outline, "done")
			}
			started = false
		}
	}
	if started {
		outline = append(outline, "未结束的尝试")
	}
	return outline
}

// keyedIsDeadlock 判断 err 是不是 kind 这个库报的死锁。
func keyedIsDeadlock(kind dialect.Kind, err error) bool {
	if err == nil {
		return false
	}
	switch kind {
	case dialect.MySQL:
		var e *mysql.MySQLError
		return errors.As(err, &e) && e.Number == keyedDeadlockMySQL
	case dialect.Dameng:
		var e *dm8.DmError
		return errors.As(err, &e) && e.ErrCode == keyedDeadlockDameng
	case dialect.PostgreSQL:
		var e *pgconn.PgError
		return errors.As(err, &e) && e.Code == keyedDeadlockSQLState
	case dialect.OpenGauss:
		var e *ogpq.Error
		return errors.As(err, &e) && e.Code == keyedDeadlockSQLState
	case dialect.Kingbase:
		var e *gokb.Error
		return errors.As(err, &e) && e.Code == keyedDeadlockSQLState
	}
	return false
}

// keyedSQLState 取出 err 的错误链上第一个 PostgreSQL 系驱动错误的 SQLSTATE；没有时返回空串。
func keyedSQLState(kind dialect.Kind, err error) string {
	switch kind {
	case dialect.PostgreSQL:
		var e *pgconn.PgError
		if errors.As(err, &e) {
			return string(e.Code)
		}
	case dialect.OpenGauss:
		var e *ogpq.Error
		if errors.As(err, &e) {
			return string(e.Code)
		}
	case dialect.Kingbase:
		var e *gokb.Error
		if errors.As(err, &e) {
			return string(e.Code)
		}
	}
	return ""
}

// keyedDamengCodes 取出 err 的错误链上每一个达梦错误的错误码，从外到内。
func keyedDamengCodes(err error) []int32 {
	var codes []int32
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if dmErr, ok := e.(*dm8.DmError); ok {
			codes = append(codes, dmErr.ErrCode)
		}
		switch x := e.(type) {
		case interface{ Unwrap() error }:
			walk(x.Unwrap())
		case interface{ Unwrap() []error }:
			for _, child := range x.Unwrap() {
				walk(child)
			}
		}
	}
	walk(err)
	return codes
}

// keyedHeld 是一个开着的事务，用来挡住另一个连接的语句：handle 是绑定在它上面的句柄。测试结束时它若还
// 没有结束就回滚。
type keyedHeld struct {
	handle   *dbstore.Handle
	tx       *gorm.DB
	finished bool
}

// keyedBeginHeld 在 handle 的连接池上开启一个事务。
func keyedBeginHeld(t *testing.T, handle *dbstore.Handle) *keyedHeld {
	t.Helper()
	h := &keyedHeld{tx: handle.DB.Begin()}
	if h.tx.Error != nil {
		t.Fatalf("开启事务失败: %v", h.tx.Error)
	}
	h.handle = handle.Bind(h.tx)
	t.Cleanup(func() {
		if !h.finished {
			_ = h.tx.Rollback().Error
		}
	})
	return h
}

// end 提交（commit 为真）或回滚这个事务。
func (h *keyedHeld) end(t *testing.T, commit bool) {
	t.Helper()
	var err error
	if commit {
		err = h.tx.Commit().Error
	} else {
		err = h.tx.Rollback().Error
	}
	h.finished = true
	if err != nil {
		t.Fatalf("结束挡路的事务失败: %v", err)
	}
}

// keyedDamengTrxID 返回 tx 这个事务在达梦上的编号：事务已经写过数据，V$TRX 里恰有它一行。
func keyedDamengTrxID(t *testing.T, tx *gorm.DB) int64 {
	t.Helper()
	var ids []int64
	if err := tx.Raw("SELECT ID FROM V$TRX WHERE SESS_ID = SESSID()").Scan(&ids).Error; err != nil {
		t.Fatalf("取事务在达梦上的编号失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("V$TRX 里这个会话的事务应有 1 个，实际 %d 个", len(ids))
	}
	return ids[0]
}

// keyedPollUntil 每 100 毫秒执行一次 query，等到结果不小于 want 返回 true；returned 先关闭返回 false；
// 15 秒内两者都没有发生时判测试失败。
func keyedPollUntil(t *testing.T, handle *dbstore.Handle, query string, want int64, returned <-chan struct{}, args ...any) bool {
	t.Helper()
	const interval, limit = 100 * time.Millisecond, 15 * time.Second
	deadline := time.Now().Add(limit)
	for {
		var count int64
		if err := handle.Raw(query, args...).Scan(&count).Error; err != nil {
			t.Fatalf("读锁等待失败: %v", err)
		}
		if count >= want {
			return true
		}
		select {
		case <-returned:
			return false
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 内没有等到 %d 个等待", limit, want)
		}
	}
}

// keyedWaitBlocked 等到 handle 的连接池里有一条语句停在 holderTrx 这个未提交事务的锁上，返回是否等到了；
// returned 关闭说明那条语句已经返回，不再等。达梦按 V$TRXWAIT 认等待 holderTrx 的语句，PostgreSQL 系按
// pg_locks 里没有获准的锁认；MySQL 的测试账号读不到锁等待视图，按时间窗口判：语句发出 1 秒后仍没有返回
// 就算它停在锁上。
func keyedWaitBlocked(t *testing.T, handle *dbstore.Handle, holderTrx int64, returned <-chan struct{}) bool {
	t.Helper()
	switch handle.Kind() {
	case dialect.Dameng:
		return keyedPollUntil(t, handle, "SELECT COUNT(*) FROM V$TRXWAIT WHERE WAIT_FOR_ID = ?", 1, returned, holderTrx)
	case dialect.MySQL:
		select {
		case <-returned:
			return false
		case <-time.After(time.Second):
			return true
		}
	case dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase:
		return keyedPollUntil(t, handle, "SELECT COUNT(*) FROM pg_locks WHERE NOT granted", 1, returned)
	}
	t.Fatalf("没有为 %s 准备观察锁等待的办法", handle.Kind())
	return false
}

// keyedOutcome 是第二个连接上一次调用的结果：它的错误与它发出的语句。
type keyedOutcome struct {
	err        error
	statements []keyedStatement
}

// keyedCallBehind 在第二个连接上执行 call（带着 30 秒超时），holder 是挡着它的事务。等到 call 停在 holder
// 的锁上之后调用 release 结束 holder（提交或回滚），返回 call 的结果。call 在 release 之前就返回时不在这里
// 判失败，结果照常返回，由调用方断言。
func keyedCallBehind(t *testing.T, handle *dbstore.Handle, holder *keyedHeld, release func(), call func(h *dbstore.Handle) error) keyedOutcome {
	t.Helper()
	holderTrx := keyedDamengTrxID(t, holder.tx)
	log := newKeyedStatementLog()
	returned := make(chan struct{})
	done := make(chan keyedOutcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
		defer cancel()
		err := call(keyedScope(handle.WithContext(ctx), log))
		close(returned)
		done <- keyedOutcome{err: err, statements: log.take()}
	}()
	var once sync.Once
	unblock := func() { once.Do(release) }
	collected := false
	// 判测试失败时先结束 holder、等第二个连接走完，再结束测试。
	defer func() {
		unblock()
		if !collected {
			<-done
		}
	}()
	if !keyedWaitBlocked(t, handle, holderTrx, returned) {
		t.Logf("第二个连接的调用在 holder 结束之前已经返回")
	}
	unblock()
	out := <-done
	collected = true
	return out
}

// keyedRunConcurrent 同时起 calls 个 goroutine，每个都等到起跑信号之后在 handle 的一个带 30 秒超时的会话上
// 调用一次 call，下标是它的序号。全部返回后按序号返回每次调用的错误。
func keyedRunConcurrent(handle *dbstore.Handle, calls int, call func(h *dbstore.Handle, i int) error) []error {
	errs := make([]error, calls)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range calls {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
			defer cancel()
			errs[i] = call(handle.WithContext(ctx), i)
		}(i)
	}
	close(gate)
	wg.Wait()
	return errs
}

// keyedRunConcurrentRepeated 同时起 writers 个 goroutine，每个都等到起跑信号之后，在 handle 的一个会话上顺序调用
// call calls 次，每次调用各带一个 30 秒超时的上下文；下标是 goroutine 的序号与这是它的第几次调用（从 0 计）。
// goroutine 的 calls 次调用依次进行，一次调用出错不影响它前后的调用。全部返回后按
// 「序号 × calls + 第几次调用」的顺序返回每次调用的错误。
func keyedRunConcurrentRepeated(handle *dbstore.Handle, writers, calls int, call func(h *dbstore.Handle, writer, n int) error) []error {
	errs := make([]error, writers*calls)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			for n := range calls {
				ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
				errs[i*calls+n] = call(handle.WithContext(ctx), i, n)
				cancel()
			}
		}(i)
	}
	close(gate)
	wg.Wait()
	return errs
}

// assertKeyedRejectsInvalidInput 在真实库上核对校验规则：被拒绝的输入返回说明原因的错误，不发语句，全部表
// 保持为空。insert 为假时跑 Upsert 的用例，为真时跑 InsertIgnore 的用例。
func assertKeyedRejectsInvalidInput(t *testing.T, handle *dbstore.Handle, insert bool) {
	t.Helper()
	for _, c := range keyedInvalidCases(handle.Kind(), false) {
		if c.insert != insert {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			log := newKeyedStatementLog()
			err := c.run(keyedScope(handle, log))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误 = %v, want 含 %q", err, c.want)
			}
			if statements := log.take(); len(statements) != 0 {
				t.Errorf("被拒绝的输入仍发出了语句：%q", keyedTexts(statements))
			}
			assertKeyedTablesEmpty(t, handle)
		})
	}
}

// keyedRepeat 造 n 个 result 组成的序列。
func keyedRepeat(result string, n int) []string {
	outline := make([]string, n)
	for i := range outline {
		outline[i] = result
	}
	return outline
}

// assertKeyedOutline 核对一次按键写入的尝试序列恰为 want。
func assertKeyedOutline(t *testing.T, statements []keyedStatement, want []string, what string) {
	t.Helper()
	if outline := keyedAttemptOutline(statements); !slices.Equal(outline, want) {
		t.Errorf("%s的尝试序列 = %q, want %q（语句：%q）", what, outline, want, keyedTexts(statements))
	}
}

// TestLiveUpsertWritesOrOverwritesByKey Upsert 在真实库上按键写入或覆盖：Key 没有既有行时插入整行，有时只换
// Overwrite 的列；值相同的覆盖不改动行，软删的行是既有行。
func TestLiveUpsertWritesOrOverwritesByKey(t *testing.T) {
	assertKeyedUpsertBehavior(t, openKeyedLive(t))
}

// TestLiveInsertIgnoreSkipsExistingRows InsertIgnore 在真实库上只插入 Key 上没有既有行的行，既有行不被改写。
func TestLiveInsertIgnoreSkipsExistingRows(t *testing.T) {
	assertKeyedInsertIgnoreBehavior(t, openKeyedLive(t))
}

// TestLiveUpsertTakesDefaultsAndNowLikeCreate 真实库上带默认值标签的零值字段落默认值，创建时间取当前时间。
func TestLiveUpsertTakesDefaultsAndNowLikeCreate(t *testing.T) {
	assertKeyedUpsertTakesDefaultsAndNowLikeCreate(t, openKeyedLive(t))
}

// TestLiveKeyedWritesKeepCallerRows 真实库上 Upsert 与 InsertIgnore 不修改调用方的内容。
func TestLiveKeyedWritesKeepCallerRows(t *testing.T) {
	assertKeyedWritesKeepCallerRows(t, openKeyedLive(t))
}

// TestLiveKeyedWritesSkipHooks 真实库上 Upsert 与 InsertIgnore 不触发创建与保存的钩子，也不触发注册的创建回调。
func TestLiveKeyedWritesSkipHooks(t *testing.T) {
	assertKeyedWritesSkipHooks(t, openKeyedLive(t))
}

// TestLiveKeyedWritesReuseTransaction 真实库上在调用方的事务里调用时沿用该事务；句柄上的上下文带进事务。
func TestLiveKeyedWritesReuseTransaction(t *testing.T) {
	assertKeyedWritesReuseTransaction(t, openKeyedLive(t))
}

// TestLiveKeyedWritesRollbackOnFailure 真实库上超过一批的写入中途失败时全部回滚，含故障注入；在调用方的事务里
// 失败时先前的写入还在。
func TestLiveKeyedWritesRollbackOnFailure(t *testing.T) {
	assertKeyedWritesRollbackOnFailure(t, openKeyedLive(t))
}

// TestLiveUpsertRejectsInvalidInput 真实库上 Upsert 的校验规则逐条报错，不触库。
func TestLiveUpsertRejectsInvalidInput(t *testing.T) {
	assertKeyedRejectsInvalidInput(t, openKeyedLive(t), false)
}

// TestLiveInsertIgnoreRejectsInvalidInput 真实库上 InsertIgnore 的校验规则逐条报错，不触库。
func TestLiveInsertIgnoreRejectsInvalidInput(t *testing.T) {
	assertKeyedRejectsInvalidInput(t, openKeyedLive(t), true)
}
