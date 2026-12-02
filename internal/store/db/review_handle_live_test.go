package dbstore_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

// TestLiveReviewInsertBatchesAppliesHandleClausesToEveryBatch 当前库上，在句柄上拼好的子句（OnConflict）对
// InsertBatches 的每一批都生效。
func TestLiveReviewInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T) {
	assertInsertBatchesAppliesHandleClausesToEveryBatch(t, openLiveHandle(t, &reviewConflictRow{}))
}

// TestLiveReviewInsertIgnoreVerifyReadsCurrentRowsOnMySQL 只适用于 MySQL。调用方的事务先做过一次普通读，
// 可重复读的快照就此建立；之后另一个连接写入 key 并提交。调用方事务里的 InsertIgnore 跳过这一行，
// 事后核对必须读到快照之后提交的这一行（当前读），返回 nil，既有行不被改写，其余行照常插入。
// 核对若是不带 FOR UPDATE 的普通读，它只看得到快照，会把这一行报成缺失。
func TestLiveReviewInsertIgnoreVerifyReadsCurrentRowsOnMySQL(t *testing.T) {
	if kind := currentKind(t); kind != dialect.MySQL {
		t.Skipf("只适用于 MySQL，当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	holder := keyedBeginHeld(t, handle)
	if got := countTable(t, holder.handle, &keyedRow{}); got != 0 {
		t.Fatalf("开始时表里有 %d 行, want 0 行", got)
	}
	first := map[string]any{"key": "k1", "group": "g", "name": "first", "note": "first"}
	insertKeyedRows(t, handle, first)
	if got := countTable(t, holder.handle, &keyedRow{}); got != 0 {
		t.Fatalf("调用方事务做过普通读之后，普通读看到的行数 = %d, want 0（快照里没有后来提交的行）", got)
	}

	rows := []keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")}
	if err := holder.handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("调用方事务里的 InsertIgnore 失败: %v", err)
	}
	holder.end(t, true)

	want := append(keyedCreatedLines([]keyedRow{newKeyedRow("k1", "g", "first", "first")}),
		keyedStoredLines([]keyedRow{newKeyedRow("k2", "g2", "n2", "t2")})...)
	if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
		t.Errorf("表里的行 = %q, want %q", got, want)
	}
}

// TestLiveReviewUpsertDamengRollbackToSavepointFailure 只适用于达梦。作废保存点时 ROLLBACK TO 自己出错：
// 立即返回，错误里同时带着让这一批作废的原因与回滚命令的错误；这一次尝试不再发出 RELEASE。
// 用故障注入制造：写入语句报告的受影响行数恒为 0（每一批都要作废重做），第一条 ROLLBACK TO 命令被注入错误。
func TestLiveReviewUpsertDamengRollbackToSavepointFailure(t *testing.T) {
	keyedOnlyDameng(t)
	errRollback := errors.New("review: 回滚到保存点被故障注入打断")
	inject := func(t *testing.T, handle *dbstore.Handle) {
		t.Helper()
		zeroKeyedAppliedBefore(t, handle, keyedWriteAttempts)
		const name = "review:fail_rollback_to"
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

// TestLiveReviewInsertIgnoreDamengBehindAnotherTransactionWritesOtherRows 只适用于达梦。只插入语句的批里
// 有一行的 key 被另一个未提交的事务写入：对方提交时这一行不被改写、批里其余的行照常插入；对方回滚时
// 这一行由本次写入。调用返回 nil。
func TestLiveReviewInsertIgnoreDamengBehindAnotherTransactionWritesOtherRows(t *testing.T) {
	keyedOnlyDameng(t)
	later := []keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")}
	for _, c := range []struct {
		name   string
		commit bool
		want   []string
	}{
		{"对方事务回滚", false, keyedStoredLines([]keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")})},
		{"对方事务提交", true, append(keyedCreatedLines([]keyedRow{newKeyedRow("k1", "g", "first", "first")}), keyedStoredLines([]keyedRow{newKeyedRow("k2", "g2", "n2", "t2")})...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			handle := openKeyedLive(t)
			holder := keyedBeginHeld(t, handle)
			if err := keyedCreateRow(holder.handle, "k1", "g", "first", "first"); err != nil {
				t.Fatalf("持有者写入 k1 失败: %v", err)
			}
			out := keyedCallBehind(t, handle, holder, func() { holder.end(t, c.commit) }, func(h *dbstore.Handle) error {
				return h.InsertIgnore(&later, keyedKey)
			})
			if out.err != nil {
				t.Fatalf("只插入语句返回错误: %v", out.err)
			}
			if got := loadKeyedLines(t, handle); !slices.Equal(got, c.want) {
				t.Errorf("表里的行 = %q, want %q", got, c.want)
			}
		})
	}
}

// TestLiveReviewUpsertDamengUnderPreparedStatements 只适用于达梦。SQL_PREPARE_STMT=true 下（连接经预编译语句层）重跑
// 出错与并发的用例：写入语句出错后作废保存点的命令照常发出并被检查；并发覆盖与「每一批都重做两次、共 900 个保存点」
// 都不因预编译语句层而出错或撞上保存点上限。
func TestLiveReviewUpsertDamengUnderPreparedStatements(t *testing.T) {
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
