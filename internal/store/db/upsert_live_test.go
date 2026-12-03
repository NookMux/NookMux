package dbstore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Upsert 在六个真实数据库上的契约测试：发出的语句、并发、达梦的保存点与重做、出错后的事务。

// keyedUpsertCycle 是一批的步骤：先锁键、建立保存点、写入、释放保存点（达梦）。
func keyedUpsertCycle(dameng bool) []string {
	if !dameng {
		return []string{"write"}
	}
	return []string{"select", "savepoint", "write", "release"}
}

// TestLiveUpsertStatementSequence 真实库上 Upsert 写两批时发出的语句：降序传入的行按 Key 升序进各批。除达梦外
// 的五个库每批只有一条写入语句，不建保存点；达梦上每批先按键锁住既有行，再建立这一批自己的保存点、写入、
// 释放，锁键语句带的是这一批的 key，批与批之间保存点的序号递增。
func TestLiveUpsertStatementSequence(t *testing.T) {
	handle := openKeyedLive(t)
	log := newKeyedStatementLog()
	size := keyedBatchSize(handle, keyedColumns)
	rows := keyedReversedRows(0, size+5)
	if err := keyedScope(handle, log).Upsert(&rows, keyedSpec); err != nil {
		t.Fatalf("两批的 Upsert 失败: %v", err)
	}
	statements := log.take()
	batches := keyedBatches(statements, keyedColumns, 0)
	assertKeyedBatches(t, batches, keyedColumns, size, min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams()),
		keyedKeysOf(keyedRows(0, size+5)))
	if len(batches) != 2 {
		t.Fatalf("写入语句 = %d 条, want 2 条", len(batches))
	}
	dameng := handle.Kind() == dialect.Dameng
	var want []string
	for range 2 {
		want = append(want, keyedUpsertCycle(dameng)...)
	}
	if got := keyedSteps(statements); !slices.Equal(got, want) {
		t.Fatalf("语句的步骤 = %q, want %q", got, want)
	}
	if !dameng {
		if outline := keyedAttemptOutline(statements); len(outline) != 0 {
			t.Errorf("不建保存点的库上出现了保存点命令：%q", outline)
		}
	} else {
		last := 0
		for b, batch := range batches {
			lock, save, release := statements[4*b], statements[4*b+1], statements[4*b+3]
			if got := keyedStringsOf(lock); !slices.Equal(got, batch.keys) {
				t.Errorf("第 %d 批锁键语句的 key = %q, want 与写入语句相同的 %d 个、按 Key 升序", b+1, got, len(batch.keys))
			}
			saved := keyedSavepointCommand.FindStringSubmatch(save.text)
			released := keyedSavepointCommand.FindStringSubmatch(release.text)
			if saved == nil || released == nil || saved[1] != released[1] {
				t.Errorf("第 %d 批建立与释放的保存点不一致：%q / %q", b+1, save.text, release.text)
				continue
			}
			n, err := strconv.Atoi(strings.TrimPrefix(saved[1], "dbstore_sp"))
			if err != nil {
				t.Fatalf("保存点的名字 %q 不带序号: %v", saved[1], err)
			}
			if n <= last {
				t.Errorf("第 %d 批保存点的序号 %d 不大于上一批的 %d", b+1, n, last)
			}
			last = n
		}
	}
	if got := loadKeyedLines(t, handle); !slices.Equal(got, keyedStoredLines(keyedRows(0, size+5))) {
		t.Errorf("两批写完之后表里的行与按 Key 升序写入的结果不同：共 %d 行", len(got))
	}
}

// TestLiveUpsertConcurrentSameKey 并发覆盖：10 个 goroutine 各对同一个 Key 调用 10 次 Upsert（每次一行、一个
// 不同的值），新键起步与既有行起步各做一遍；每次调用各自开事务、带 30 秒的上下文，同时起跑，测试不重试。
// 除达梦外的五个库没有错误，表里这个 Key 只有一行、值是这 100 次写入的值之一；达梦只断言每个返回值是 nil 或
// ErrUpsertIncomplete，全部返回后这个 Key 只有一行、值是初始值或返回 nil 的某一次写入的值。
func TestLiveUpsertConcurrentSameKey(t *testing.T) {
	const writers, perWriter = 10, 10
	for _, start := range []struct {
		name     string
		existing bool
	}{{"新键起步", false}, {"既有行起步", true}} {
		t.Run(start.name, func(t *testing.T) {
			handle := openKeyedLive(t)
			const key = "k"
			const initial = "initial"
			if start.existing {
				if err := handle.Upsert(&[]keyedRow{newKeyedRow(key, "g", initial, initial)}, keyedSpec); err != nil {
					t.Fatalf("准备既有行失败: %v", err)
				}
			}
			values := make([]string, writers*perWriter)
			for i := range values {
				values[i] = fmt.Sprintf("w%02d-%02d", i/perWriter, i%perWriter)
			}
			errs := keyedRunConcurrentRepeated(handle, writers, perWriter, func(h *dbstore.Handle, i, n int) error {
				rows := []keyedRow{newKeyedRow(key, "g", values[i*perWriter+n], values[i*perWriter+n])}
				return h.Upsert(&rows, keyedSpec)
			})

			dameng := handle.Kind() == dialect.Dameng
			written, incomplete := []string{}, 0
			for i, err := range errs {
				switch {
				case err == nil:
					written = append(written, values[i])
				case dameng && errors.Is(err, dbstore.ErrUpsertIncomplete):
					incomplete++
				default:
					t.Errorf("第 %d 次调用的错误 = %v", i+1, err)
				}
			}
			if !dameng && len(written) != len(values) {
				t.Errorf("成功的调用 = %d 次, want %d 次", len(written), len(values))
			}
			stored := loadKeyedRows(t, handle)
			if len(stored) != 1 || stored[0].Key != key {
				t.Fatalf("表里 Key 为 %s 的行 = %d 行, want 1 行", key, len(stored))
			}
			allowed := written
			if start.existing {
				allowed = append(slices.Clone(written), initial)
			}
			if dameng {
				t.Logf("达梦：返回 nil %d 次，ErrUpsertIncomplete %d 次", len(written), incomplete)
			}
			if name := *stored[0].Name; !slices.Contains(allowed, name) {
				t.Errorf("最后留下的值 = %q, want 是返回 nil 的某一次写入的值（共 %d 次，ErrUpsertIncomplete %d 次）",
					name, len(written), incomplete)
			}
		})
	}
}

// TestLiveUpsertDamengBehindAnotherTransaction 达梦上两个事务交错：两个事务同时 Upsert 同一个新键时后者等
// 前者提交，返回 nil，行的 Overwrite 列是后者的值；同批里有一行被别的事务锁着时返回 nil，这一批每一行都是
// 本次写入的值。挡路的事务用裸 GORM 事务、带超时的观察窗口，由测试显式结束。
func TestLiveUpsertDamengBehindAnotherTransaction(t *testing.T) {
	keyedOnlyDameng(t)

	t.Run("两个事务同时写同一个新键", func(t *testing.T) {
		handle := openKeyedLive(t)
		holder := keyedBeginHeld(t, handle)
		if err := holder.handle.Upsert(&[]keyedRow{newKeyedRow("k1", "g-first", "first", "first")}, keyedSpec); err != nil {
			t.Fatalf("持有者写入新键 k1 失败: %v", err)
		}
		rows := []keyedRow{newKeyedRow("k1", "g-later", "later", "later"), newKeyedRow("k2", "g-later", "later", "later")}
		out := keyedCallBehind(t, handle, holder, func() { holder.end(t, true) }, func(h *dbstore.Handle) error {
			return h.Upsert(&rows, keyedSpec)
		})
		if out.err != nil {
			t.Fatalf("后者返回错误: %v", out.err)
		}
		// k1 是持有者写入的行：覆盖范围之外的 group 保持持有者的值；k2 由后者整行插入。
		want := keyedStoredLines([]keyedRow{newKeyedRow("k1", "g-first", "later", "later"), newKeyedRow("k2", "g-later", "later", "later")})
		if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
			t.Errorf("表里的行 =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		// 后者的语句在持有者提交之前发出，没有做满：整批重做之后做满。
		outline := keyedAttemptOutline(out.statements)
		if len(outline) < 2 || outline[len(outline)-1] != "done" || slices.Contains(outline[:len(outline)-1], "done") {
			t.Errorf("后者的尝试序列 = %q, want 至少重做一次后做满", outline)
		}
	})

	t.Run("同批里有一行被别的事务锁着", func(t *testing.T) {
		handle := openKeyedLive(t)
		if err := handle.Upsert(&[]keyedRow{
			newKeyedRow("l1", "g1", "old", "old"), newKeyedRow("l2", "g2", "old", "old"),
		}, keyedSpec); err != nil {
			t.Fatalf("准备两行既有行失败: %v", err)
		}
		holder := keyedBeginHeld(t, handle)
		// 持有者改了 l1 的 group 且不提交，这一行被它锁着；group 不在覆盖范围内。
		if err := holder.handle.Model(&keyedRow{}).
			Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "l1"}).
			UpdateColumn("group", "locked").Error; err != nil {
			t.Fatalf("持有者改 l1 失败: %v", err)
		}
		rows := []keyedRow{
			newKeyedRow("l1", "ignored", "new", "new"), newKeyedRow("l2", "ignored", "new", "new"), newKeyedRow("l3", "g3", "new", "new"),
		}
		out := keyedCallBehind(t, handle, holder, func() { holder.end(t, true) }, func(h *dbstore.Handle) error {
			return h.Upsert(&rows, keyedSpec)
		})
		if out.err != nil {
			t.Fatalf("同批里有一行被锁着的 Upsert 返回错误: %v", out.err)
		}
		want := keyedStoredLines([]keyedRow{
			newKeyedRow("l1", "locked", "new", "new"), newKeyedRow("l2", "g2", "new", "new"), newKeyedRow("l3", "g3", "new", "new"),
		})
		if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
			t.Errorf("表里的行 =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		// 先锁键的语句停在持有者的锁上，持有者提交之后一次做满。
		assertKeyedOutline(t, out.statements, []string{"done"}, "同批里有一行被锁着的 Upsert")
	})
}

// TestLiveUpsertDamengTwentyWritersBehindLock 达梦上确定性的并发：一个事务先把这一行锁住至少 2 秒再提交，20 个
// 连接各 Upsert 一次，全部返回 nil，值是其中某一次写入的值。
func TestLiveUpsertDamengTwentyWritersBehindLock(t *testing.T) {
	keyedOnlyDameng(t)
	handle := openKeyedLive(t)
	const key, writers = "k", 20
	if err := handle.Upsert(&[]keyedRow{newKeyedRow(key, "g", "initial", "initial")}, keyedSpec); err != nil {
		t.Fatalf("准备既有行失败: %v", err)
	}
	holder := keyedBeginHeld(t, handle)
	var locked []keyedRow
	if err := holder.handle.Model(&keyedRow{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).Find(&locked).Error; err != nil {
		t.Fatalf("持有者锁住这一行失败: %v", err)
	}
	if len(locked) != 1 {
		t.Fatalf("持有者锁到的行 = %d 行, want 1 行", len(locked))
	}
	lockedAt := time.Now()

	// 每个连接各用连接池里独占的一条连接，先记下它的会话编号：等锁的事务只数这 20 个会话里的，实例上
	// 别的会话（其它测试）里等锁的事务不计入。
	pinned := make([]*dbstore.Handle, writers)
	sessionIDs := make([]any, writers)
	sqlDB, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	for i := range writers {
		conn, err := sqlDB.Conn(context.Background())
		if err != nil {
			t.Fatalf("取第 %d 条独占连接失败: %v", i+1, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		var id int64
		if err := conn.QueryRowContext(context.Background(), "SELECT SESSID()").Scan(&id); err != nil {
			t.Fatalf("读第 %d 条连接的会话编号失败: %v", i+1, err)
		}
		sessionIDs[i] = id
		pinned[i] = keyedPinnedHandle(handle, conn)
	}

	errs := make([]error, writers)
	returned := make(chan struct{}, writers)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
			defer cancel()
			rows := []keyedRow{newKeyedRow(key, "g", fmt.Sprintf("w%02d", i), fmt.Sprintf("w%02d", i))}
			errs[i] = pinned[i].WithContext(ctx).Upsert(&rows, keyedSpec)
			returned <- struct{}{}
		}(i)
	}
	close(gate)
	// 20 个连接的事务都在等锁之后才结束持有者，并且至少锁满 2 秒。等同一行锁的事务在达梦上排成链，
	// V$TRXWAIT 里直接等待持有者的只有一个，所以按 V$TRX 里这 20 个会话的等锁事务数认。
	keyedPollUntil(t, handle, "SELECT COUNT(*) FROM V$TRX WHERE STATUS = 'LOCK_WAIT' AND SESS_ID IN ("+
		strings.TrimSuffix(strings.Repeat("?, ", writers), ", ")+")", writers, returned, sessionIDs...)
	if held := time.Since(lockedAt); held < 2*time.Second {
		time.Sleep(2*time.Second - held)
	}
	holder.end(t, true)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("第 %d 个连接的 Upsert 返回错误: %v", i+1, err)
		}
	}
	stored := loadKeyedRows(t, handle)
	if len(stored) != 1 || stored[0].Key != key {
		t.Fatalf("表里 Key 为 %s 的行 = %d 行, want 1 行", key, len(stored))
	}
	if name := *stored[0].Name; name == "initial" || len(name) != 3 {
		t.Errorf("最后留下的值 = %q, want 是 20 次写入的值之一", name)
	}
}

// keyedPinnedHandle 返回在 conn 这一条独占连接上执行语句的句柄：它与 handle 共用方言，句柄上的事务开在 conn 上。
// 根连接的 Statement 被所有链式调用共享，Session(NewDB) 之后仍是它；不带参数的 Clauses 只取出下一次链式调用
// 所在的实例，换连接只改这个新实例的 Statement。
func keyedPinnedHandle(handle *dbstore.Handle, conn *sql.Conn) *dbstore.Handle {
	pinned := handle.DB.Session(&gorm.Session{NewDB: true}).Clauses()
	pinned.Statement.ConnPool = conn
	return handle.Bind(pinned)
}

// keyedSingleRowDialect 把方言的单条语句行数上限换成 1：一批只有一行。
type keyedSingleRowDialect struct{ dialect.Dialect }

func (keyedSingleRowDialect) MaxInsertRows() int { return 1 }

// keyedSingleRowHandle 返回与 handle 共用连接池、每批只写一行的句柄。
func keyedSingleRowHandle(handle *dbstore.Handle) *dbstore.Handle {
	return &dbstore.Handle{DB: handle.DB, Dialect: keyedSingleRowDialect{handle.Dialect}}
}

// keyedAttemptSteps 给出达梦上一批在每一轮的尝试里各步骤的序列：作废的 rounds 轮都是「锁键、保存点、写入、
// 回滚到保存点、释放」，最后一轮「锁键、保存点、写入、释放」。
func keyedAttemptSteps(rounds int) []string {
	var steps []string
	for range rounds {
		steps = append(steps, "select", "savepoint", "write", "rollback", "release")
	}
	return append(steps, keyedUpsertCycle(true)...)
}

// keyedRepeatSteps 把 steps 重复 batches 次。
func keyedRepeatSteps(steps []string, batches int) []string {
	var want []string
	for range batches {
		want = append(want, steps...)
	}
	return want
}

// TestLiveUpsertDamengReleasesSavepointPerBatch 达梦上一个事务里 513 批（每批一行）不报 -2288：每批都释放自己的
// 保存点。对照组里同一事务只回滚到保存点而不释放，第 513 个保存点就报 -2288。
func TestLiveUpsertDamengReleasesSavepointPerBatch(t *testing.T) {
	keyedOnlyDameng(t)
	const batches = 513

	t.Run("对照：只回滚到保存点而不释放", func(t *testing.T) {
		handle := openKeyedLive(t)
		tx := handle.DB.Begin()
		defer func() { _ = tx.Rollback().Error }()
		failedAt, err := 0, error(nil)
		for i := range batches {
			failedAt = i + 1
			if err = tx.Exec(fmt.Sprintf("SAVEPOINT c%d", i)).Error; err != nil {
				break
			}
			if err = tx.Exec(fmt.Sprintf("ROLLBACK TO SAVEPOINT c%d", i)).Error; err != nil {
				break
			}
		}
		if failedAt != batches || err == nil {
			t.Fatalf("第 %d 个保存点处出错 %v, want 第 %d 个报错", failedAt, err, batches)
		}
		if got := keyedDamengCodes(err); !slices.Contains(got, keyedDamengSavepointLimit) {
			t.Errorf("第 %d 个保存点的错误码 = %v, want 含 %d（%v）", failedAt, got, keyedDamengSavepointLimit, err)
		}
	})

	t.Run("513 批每批一行", func(t *testing.T) {
		handle := openKeyedLive(t)
		log := newKeyedStatementLog()
		rows := keyedRows(0, batches)
		if err := keyedScope(keyedSingleRowHandle(handle), log).Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("一个事务里 %d 批的 Upsert 失败: %v", batches, err)
		}
		statements := log.take()
		if got := keyedSteps(statements); !slices.Equal(got, keyedRepeatSteps(keyedUpsertCycle(true), batches)) {
			t.Fatalf("语句的步骤不符：共 %d 条", len(got))
		}
		assertKeyedOutline(t, statements, keyedRepeat("done", batches), "513 批")
		names := make(map[string]bool, batches)
		for b := range batches {
			saved := keyedSavepointCommand.FindStringSubmatch(statements[4*b+1].text)
			released := keyedSavepointCommand.FindStringSubmatch(statements[4*b+3].text)
			if saved == nil || released == nil || saved[1] != released[1] || names[saved[1]] {
				t.Fatalf("第 %d 批的保存点命令 = %q / %q", b+1, statements[4*b+1].text, statements[4*b+3].text)
			}
			names[saved[1]] = true
		}
		if got := countTable(t, handle, &keyedRow{}); got != batches {
			t.Errorf("表里有 %d 行, want %d 行", got, batches)
		}
	})
}

// zeroKeyedAppliedBefore 让 handle 上每批按键写入语句的前 failures 次执行都报告 0 行（语句实际上已经执行）：
// 达梦上一批最多执行 3 次，语句按执行的先后每 3 次成一批。返回的函数撤销注入，测试结束时也会撤销。
func zeroKeyedAppliedBefore(t *testing.T, handle *dbstore.Handle, failures int) (stop func()) {
	t.Helper()
	var seen atomic.Int64
	const name = "keyed_test:zero_applied"
	if err := handle.Callback().Raw().After("gorm:raw").Register(name, func(tx *gorm.DB) {
		if !isKeyedWrite(tx.Statement.SQL.String()) {
			return
		}
		if attempt := (seen.Add(1)-1)%keyedWriteAttempts + 1; int(attempt) <= failures {
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := handle.Callback().Raw().Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// TestLiveUpsertDamengRedoReleasesSavepoint 达梦上重做不占着保存点：每一批的前两次执行都报告行数不足、第三次
// 才做满，300 批共 900 个保存点。作废的保存点若不释放，第 513 个就报 -2288。
func TestLiveUpsertDamengRedoReleasesSavepoint(t *testing.T) {
	keyedOnlyDameng(t)
	const batches = 300
	handle := openKeyedLive(t)
	stop := zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts-1)
	log := newKeyedStatementLog()
	rows := keyedRows(0, batches)
	err := keyedScope(keyedSingleRowHandle(handle), log).Upsert(&rows, keyedSpec)
	stop()
	if err != nil {
		t.Fatalf("每批都重做两次的 Upsert 失败: %v", err)
	}
	statements := log.take()
	if got := keyedSteps(statements); !slices.Equal(got, keyedRepeatSteps(keyedAttemptSteps(keyedWriteAttempts-1), batches)) {
		t.Fatalf("语句的步骤不符：共 %d 条", len(got))
	}
	var want []string
	for range batches {
		want = append(want, "redone", "redone", "done")
	}
	assertKeyedOutline(t, statements, want, "每批重做两次")
	if got := countTable(t, handle, &keyedRow{}); got != batches {
		t.Errorf("表里有 %d 行, want %d 行", got, batches)
	}
}

// TestLiveUpsertDamengIncompleteReportsBatch 达梦上一批重做 3 次后受影响行数仍不足：返回 ErrUpsertIncomplete，
// 带批号、期望行数与语句报告的受影响行数。自己开事务的调用全部回滚；在调用方的事务里调用方先前的写入还在，
// 调用方的事务句柄照常可用。
func TestLiveUpsertDamengIncompleteReportsBatch(t *testing.T) {
	keyedOnlyDameng(t)
	const detail = "第 1 批期望写入 2 行，语句报告的受影响行数是 0（它不等于落库行数）"

	t.Run("自己开事务", func(t *testing.T) {
		handle := openKeyedLive(t)
		stop := zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts)
		log := newKeyedStatementLog()
		rows := keyedRows(0, 2)
		err := keyedScope(handle, log).Upsert(&rows, keyedSpec)
		stop()
		if !errors.Is(err, dbstore.ErrUpsertIncomplete) || !strings.Contains(err.Error(), detail) {
			t.Fatalf("错误 = %v, want ErrUpsertIncomplete 且含 %q", err, detail)
		}
		if dbstore.IsUniqueViolation(err) {
			t.Errorf("IsUniqueViolation(%v) = true, want false", err)
		}
		if got := loadKeyedLines(t, handle); len(got) != 0 {
			t.Errorf("失败的调用之后表里还有 %d 行", len(got))
		}
		assertKeyedOutline(t, log.take(), keyedRepeat("redone", keyedWriteAttempts), "重做 3 次")
	})

	t.Run("在调用方的事务里", func(t *testing.T) {
		handle := openKeyedLive(t)
		stop := zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts)
		rows := keyedRows(0, 2)
		err := handle.Transaction(func(tx *dbstore.Handle) error {
			if err := keyedCreateRow(tx, "prior", "g", "n", "t"); err != nil {
				return err
			}
			if err := tx.Upsert(&rows, keyedSpec); !errors.Is(err, dbstore.ErrUpsertIncomplete) {
				return fmt.Errorf("重做 3 次后的错误 = %v, want ErrUpsertIncomplete", err)
			}
			// 语句的错误只留在按键写入私有的实例上，调用方的事务句柄照常可用。
			return keyedCreateRow(tx, "after", "g", "n", "t")
		})
		stop()
		if err != nil {
			t.Fatalf("调用方的事务失败: %v", err)
		}
		if got := keyedKeysOf(loadKeyedRows(t, handle)); !slices.Equal(got, []string{"after", "prior"}) {
			t.Errorf("提交之后表里的 key = %q, want [after prior]", got)
		}
	})
}

// TestLiveUpsertDeadlockVictim 两个事务各在自己的事务里先写一行、再写入一个新键且不提交，然后各自 Upsert 含
// 对方新键的两行批，互相等待：其中一个成为死锁牺牲者，它的 Upsert 返回能认出的死锁（MySQL 1213、达梦 -6403、
// PostgreSQL 系 40P01），不是保存点错误，它的事务被回滚；另一个事务的 Upsert 照常完成。两个事务都结束之后，表里
// 没有牺牲者事务的残留。甲的批先发出并确认停在乙的锁上，乙的批后发出。
func TestLiveUpsertDeadlockVictim(t *testing.T) {
	kind := currentKind(t)
	if kind == dialect.SQLite {
		t.Skipf("SQLite 同一时刻只有一个写事务，两个事务不会互相等待；当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	errSurvivor := errors.New("存活的事务由测试回滚")

	// 一侧：调用方的事务里先写一行，再写入自己的新键，把事务编号报给 trxID（只在达梦上非 nil），等到信号
	// 之后 Upsert 含对方新键的两行批。
	start := func(prior string, own []string, value string, wrote chan<- struct{}, trxID chan<- int64, goOn <-chan struct{}, returned chan<- struct{}, done chan<- error) {
		go func() {
			defer close(returned)
			ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
			defer cancel()
			done <- handle.WithContext(ctx).Transaction(func(tx *dbstore.Handle) error {
				if err := keyedCreateRow(tx, prior, "g", value, value); err != nil {
					return err
				}
				ownRows := make([]keyedRow, len(own))
				for i, key := range own {
					ownRows[i] = newKeyedRow(key, "g", value, value)
				}
				if err := tx.Upsert(&ownRows, keyedSpec); err != nil {
					return err
				}
				if trxID != nil {
					var id int64
					if err := tx.Raw("SELECT ID FROM V$TRX WHERE SESS_ID = SESSID()").Scan(&id).Error; err != nil {
						return err
					}
					trxID <- id
				}
				close(wrote)
				<-goOn
				if err := tx.Upsert(&[]keyedRow{
					newKeyedRow("a1", "x", value, value), newKeyedRow("b1", "x", value, value),
				}, keyedSpec); err != nil {
					return err
				}
				return errSurvivor
			})
		}()
	}
	aWrote, bWrote := make(chan struct{}), make(chan struct{})
	aGo, bGo := make(chan struct{}), make(chan struct{})
	aReturned, bReturned := make(chan struct{}), make(chan struct{})
	aDone, bDone := make(chan error, 1), make(chan error, 1)
	var bTrx chan int64
	if kind == dialect.Dameng {
		bTrx = make(chan int64, 1)
	}
	start("a0", []string{"a1", "a2", "a3", "a4"}, "fromA", aWrote, nil, aGo, aReturned, aDone)
	start("b0", []string{"b1"}, "fromB", bWrote, bTrx, bGo, bReturned, bDone)
	releaseA, releaseB := sync.OnceFunc(func() { close(aGo) }), sync.OnceFunc(func() { close(bGo) })
	gotA, gotB := false, false
	// 判测试失败时先放行两个事务、等它们走完，再结束测试。
	defer func() {
		releaseA()
		releaseB()
		if !gotA {
			<-aDone
		}
		if !gotB {
			<-bDone
		}
	}()
	<-aWrote
	<-bWrote
	holderTrx := int64(0)
	if bTrx != nil {
		select {
		case holderTrx = <-bTrx:
		case err := <-bDone:
			gotB = true
			releaseA()
			t.Fatalf("乙的事务提前结束: %v", err)
		}
	}
	releaseA()
	if !keyedWaitBlocked(t, handle, holderTrx, aReturned) {
		t.Fatalf("甲的第二批在乙发出第二批之前已经返回")
	}
	releaseB()
	errA, errB := <-aDone, <-bDone
	gotA, gotB = true, true

	var victim error
	switch {
	case keyedIsDeadlock(kind, errA) && errors.Is(errB, errSurvivor):
		victim = errA
	case keyedIsDeadlock(kind, errB) && errors.Is(errA, errSurvivor):
		victim = errB
	default:
		t.Fatalf("甲、乙两个事务的结果 = %v / %v, want 一个返回死锁、另一个存活到事务结束", errA, errB)
	}
	if errors.Is(victim, dbstore.ErrUpsertIncomplete) {
		t.Errorf("死锁被报成了 ErrUpsertIncomplete: %v", victim)
	}
	if kind == dialect.Dameng {
		if codes := keyedDamengCodes(victim); slices.Contains(codes, keyedDamengSavepointLimit) {
			t.Errorf("死锁被报成了保存点上限错误: %v（错误码 %v）", victim, codes)
		}
	}
	if got := loadKeyedLines(t, handle); len(got) != 0 {
		t.Errorf("两个事务都结束之后表里还有行：%q", got)
	}
}

// keyedUpsertCollide 是一次撞 Key 以外的唯一键的 Upsert：k2 是新 Key，code 与既有行 k1 的重复。
func keyedUpsertCollide(tx *dbstore.Handle) error {
	return tx.Upsert(&[]keyedExtraUniqueRow{{Key: "k2", Code: "c1", Name: keyedName("new")}},
		dialect.UpsertSpec{Key: keyedKey, Overwrite: []string{"name"}})
}

// TestLiveUpsertDamengStress 压测：达梦 20 个连接对同一个键各 Upsert 50 次、共 1000 次，每一次都返回 nil，
// 最后这个 Key 只有一行。默认跳过，设置 NOOKMUX_TEST_STRESS=1 时运行。
func TestLiveUpsertDamengStress(t *testing.T) {
	keyedOnlyDameng(t)
	if os.Getenv("NOOKMUX_TEST_STRESS") != "1" {
		t.Skip("压测用例默认跳过，设置 NOOKMUX_TEST_STRESS=1 时运行")
	}
	handle := openKeyedLive(t)
	const key, writers, perWriter = "k", 20, 50
	errs := keyedRunConcurrent(handle, writers, func(h *dbstore.Handle, i int) error {
		for j := range perWriter {
			value := fmt.Sprintf("w%02d-%02d", i, j)
			rows := []keyedRow{newKeyedRow(key, "g", value, value)}
			ctx, cancel := context.WithTimeout(context.Background(), keyedWriteTimeout)
			err := h.WithContext(ctx).Upsert(&rows, keyedSpec)
			cancel()
			if err != nil {
				return err
			}
		}
		return nil
	})
	for i, err := range errs {
		if err != nil {
			t.Errorf("第 %d 个连接的错误 = %v", i+1, err)
		}
	}
	stored := loadKeyedRows(t, handle)
	if len(stored) != 1 || stored[0].Key != key {
		t.Fatalf("表里 Key 为 %s 的行 = %d 行, want 1 行", key, len(stored))
	}
}

// TestLiveUpsertUniqueViolationInsideCallerTransaction 调用方的事务里先写一行，再让 Upsert 撞 Key 以外的唯一
// 键：返回唯一键冲突（IsUniqueViolation 为真）；调用方回滚时表里没有这次调用的残留。
func TestLiveUpsertUniqueViolationInsideCallerTransaction(t *testing.T) {
	kind := currentKind(t)
	if kind == dialect.MySQL {
		t.Skipf("MySQL 上表里有 Key 以外的唯一键时 Upsert 被校验拒绝；当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	const existing = `k1 | code=c1 | name="old"`
	insertModelRows(t, handle, &keyedExtraUniqueRow{}, map[string]any{"key": "k1", "code": "c1", "name": "old"})
	errRollback := errors.New("调用方回滚")
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := insertRowOf(tx, &keyedExtraUniqueRow{}, map[string]any{"key": "prior", "code": "p", "name": "prior"}); err != nil {
			return err
		}
		if err := keyedUpsertCollide(tx); !dbstore.IsUniqueViolation(err) {
			return fmt.Errorf("撞 Key 以外的唯一键的错误 = %v, want 唯一键冲突", err)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("调用方事务的错误 = %v, want 调用方自己的错误", err)
	}
	if got := keyedExtraLines(t, handle); !slices.Equal(got, []string{existing}) {
		t.Errorf("回滚之后表里的行 = %q, want %q", got, existing)
	}
}

// TestLiveUpsertErrorKeepsCallerTransactionUsable 语句出错之后调用方的事务还能用（SQLite、达梦）：先前的写入还在，
// 事务句柄照常可用，失败的那一批没有写入。
func TestLiveUpsertErrorKeepsCallerTransactionUsable(t *testing.T) {
	kind := currentKind(t)
	switch kind {
	case dialect.MySQL:
		t.Skipf("MySQL 上表里有 Key 以外的唯一键时 Upsert 被校验拒绝；当前是 %s", kind)
	case dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase:
		t.Skipf("PostgreSQL 系上出错的语句让调用方的事务被数据库中止，只能回滚（见下一个用例）；当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	insertModelRows(t, handle, &keyedExtraUniqueRow{}, map[string]any{"key": "k1", "code": "c1", "name": "old"})
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := insertRowOf(tx, &keyedExtraUniqueRow{}, map[string]any{"key": "prior", "code": "p", "name": "prior"}); err != nil {
			return err
		}
		if err := keyedUpsertCollide(tx); !dbstore.IsUniqueViolation(err) {
			return fmt.Errorf("撞 Key 以外的唯一键的错误 = %v, want 唯一键冲突", err)
		}
		// 失败的 Upsert 没有在调用方的事务句柄上留下错误。
		return insertRowOf(tx, &keyedExtraUniqueRow{}, map[string]any{"key": "after", "code": "a", "name": "after"})
	})
	if err != nil {
		t.Fatalf("调用方的事务失败: %v", err)
	}
	want := []string{`after | code=a | name="after"`, `k1 | code=c1 | name="old"`, `prior | code=p | name="prior"`}
	if got := keyedExtraLines(t, handle); !slices.Equal(got, want) {
		t.Errorf("提交之后表里的行 = %q, want %q", got, want)
	}
}

// TestLiveUpsertErrorAbortsCallerTransactionOnPostgreSQL PostgreSQL 系上出错的语句让调用方的事务被数据库中止：
// 之后调用方在这个事务里的语句一律报 25P02，调用方只能回滚，先前的写入也随之撤销。
func TestLiveUpsertErrorAbortsCallerTransactionOnPostgreSQL(t *testing.T) {
	kind := currentKind(t)
	if kind != dialect.PostgreSQL && kind != dialect.OpenGauss && kind != dialect.Kingbase {
		t.Skipf("只适用于 PostgreSQL 系，当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	existing := []string{`k1 | code=c1 | name="old"`}
	insertModelRows(t, handle, &keyedExtraUniqueRow{}, map[string]any{"key": "k1", "code": "c1", "name": "old"})
	var after error
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := insertRowOf(tx, &keyedExtraUniqueRow{}, map[string]any{"key": "prior", "code": "p", "name": "prior"}); err != nil {
			return err
		}
		if err := keyedUpsertCollide(tx); !dbstore.IsUniqueViolation(err) {
			return fmt.Errorf("撞 Key 以外的唯一键的错误 = %v, want 唯一键冲突", err)
		}
		after = insertRowOf(tx, &keyedExtraUniqueRow{}, map[string]any{"key": "after", "code": "a", "name": "after"})
		return after
	})
	if after == nil || !errors.Is(err, after) {
		t.Fatalf("Upsert 出错之后调用方的下一条语句的错误 = %v（事务的错误 %v）, want 25P02", after, err)
	}
	if state := keyedSQLState(kind, after); state != "25P02" {
		t.Errorf("Upsert 出错之后调用方的下一条语句的错误 = %v, want SQLSTATE 25P02", after)
	}
	if got := keyedExtraLines(t, handle); !slices.Equal(got, existing) {
		t.Errorf("回滚之后表里的行 = %q, want %q", got, existing)
	}
}

// insertRowOf 在 handle 上以 map 行给 model 的表写入一行，返回它的错误：在调用方事务的回调里用它。
// insertRowOf 在 handle 上以 map 行给 model 的表写入一行，返回它的错误：在调用方事务的回调里用它。
func insertRowOf(handle *dbstore.Handle, model any, row map[string]any) error {
	return handle.Model(model).Create(row).Error
}

// TestLiveUpsertDamengRollbackToSavepointFailure 只适用于达梦。作废保存点时 ROLLBACK TO 自己出错：
// 立即返回，错误里同时带着让这一批作废的原因与回滚命令的错误；这一次尝试不再发出 RELEASE。
// 用故障注入制造：写入语句报告的受影响行数恒为 0（每一批都要作废重做），第一条 ROLLBACK TO 命令被注入错误。
func TestLiveUpsertDamengRollbackToSavepointFailure(t *testing.T) {
	keyedOnlyDameng(t)
	errRollback := errors.New("dbstore_test: 回滚到保存点被故障注入打断")
	inject := func(t *testing.T, handle *dbstore.Handle) {
		t.Helper()
		zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts)
		const name = "dbstore_test:fail_rollback_to"
		if err := handle.Callback().Raw().Before("gorm:raw").Register(name, func(tx *gorm.DB) {
			if strings.HasPrefix(tx.Statement.SQL.String(), "ROLLBACK TO SAVEPOINT dbstore_sp") {
				_ = tx.AddError(errRollback)
			}
		}); err != nil {
			t.Fatalf("注册故障注入回调失败: %v", err)
		}
		t.Cleanup(func() {
			if err := handle.Callback().Raw().Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	rows := keyedRows(0, 2)

	t.Run("自己开事务", func(t *testing.T) {
		handle := openKeyedLive(t)
		inject(t, handle)
		log := newKeyedStatementLog()
		err := keyedScope(handle, log).Upsert(&rows, keyedSpec)
		if !errors.Is(err, dbstore.ErrUpsertIncomplete) || !errors.Is(err, errRollback) {
			t.Fatalf("错误 = %v, want 同时是 ErrUpsertIncomplete 与注入的回滚错误", err)
		}
		if got := loadKeyedLines(t, handle); len(got) != 0 {
			t.Errorf("失败的调用之后表里还有 %d 行", len(got))
		}
		if got, want := keyedSteps(log.take()), []string{"select", "savepoint", "write", "rollback"}; !slices.Equal(got, want) {
			t.Errorf("语句的步骤 = %q, want %q（回滚失败之后不再发出 RELEASE）", got, want)
		}
	})

	t.Run("在调用方的事务里", func(t *testing.T) {
		handle := openKeyedLive(t)
		inject(t, handle)
		var upsertErr error
		// 回滚到保存点失败之后这个事务不能再在这个连接上执行：调用方直接结束事务。
		err := handle.Transaction(func(tx *dbstore.Handle) error {
			if err := keyedCreateRow(tx, "prior", "g", "n", "t"); err != nil {
				return err
			}
			upsertErr = tx.Upsert(&rows, keyedSpec)
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("调用方事务的错误 = %v, want 调用方自己的错误", err)
		}
		if !errors.Is(upsertErr, dbstore.ErrUpsertIncomplete) || !errors.Is(upsertErr, errRollback) {
			t.Errorf("Upsert 的错误 = %v, want 同时是 ErrUpsertIncomplete 与注入的回滚错误", upsertErr)
		}
		if got := loadKeyedLines(t, handle); len(got) != 0 {
			t.Errorf("调用方回滚之后表里还有 %d 行", len(got))
		}
	})
}

// TestLiveUpsertDamengUnderPreparedStatements 只适用于达梦。SQL_PREPARE_STMT=true 下（连接经预编译语句层）重跑
// 出错与并发的用例：写入语句出错后作废保存点的命令照常发出并被检查；并发覆盖与「每一批都重做两次、共 900 个保存点」
// 都不因预编译语句层而出错或撞上保存点上限。
func TestLiveUpsertDamengUnderPreparedStatements(t *testing.T) {
	keyedOnlyDameng(t)
	t.Setenv("SQL_PREPARE_STMT", "true")
	handle := openKeyedLive(t)
	if !handle.DB.PrepareStmt {
		t.Fatal("SQL_PREPARE_STMT=true 下打开的句柄没有启用预编译语句层")
	}
	log := newKeyedStatementLog()

	t.Run("写入语句出错后作废保存点", func(t *testing.T) {
		stop := failKeyedWritesFrom(t, handle, 2)
		defer stop()
		rows := keyedRows(0, 2*keyedBatchSize(handle, keyedColumns)+5)
		if err := keyedScope(handle, log).Upsert(&rows, keyedSpec); !errors.Is(err, errKeyedFault) {
			t.Fatalf("第二批出错时 Upsert 的错误 = %v, want 故障注入的错误", err)
		}
		if got := loadKeyedLines(t, handle); len(got) != 0 {
			t.Errorf("失败的调用之后表里还有 %d 行", len(got))
		}
		assertKeyedOutline(t, log.take(), []string{"done", "redone"}, "第二批出错的 Upsert")
	})

	t.Run("每一批都重做两次", func(t *testing.T) {
		stop := zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts-1)
		rows := keyedRows(0, 300)
		if err := keyedScope(keyedSingleRowHandle(handle), log).Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("每批都重做两次的 Upsert 失败: %v", err)
		}
		stop()
		if got := countTable(t, handle, &keyedRow{}); got != 300 {
			t.Errorf("表里有 %d 行, want 300 行", got)
		}
	})

	t.Run("并发覆盖同一个键", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		const key, calls = "k", 20
		errs := keyedRunConcurrent(handle, calls, func(h *dbstore.Handle, i int) error {
			rows := []keyedRow{newKeyedRow(key, "g", fmt.Sprintf("w%02d", i), fmt.Sprintf("w%02d", i))}
			return h.Upsert(&rows, keyedSpec)
		})
		for i, err := range errs {
			if err != nil && !errors.Is(err, dbstore.ErrUpsertIncomplete) {
				t.Errorf("第 %d 次调用的错误 = %v, want nil 或 ErrUpsertIncomplete", i+1, err)
			}
		}
		if got := countTable(t, handle, &keyedRow{}); got != 1 {
			t.Errorf("表里 Key 为 %s 的行 = %d 行, want 1 行", key, got)
		}
	})
}
