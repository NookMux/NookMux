package dbschema

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 提交单元之外的句柄的连接池与事务的连接池只参照 dbstore.ConnPool 声明事务接口，dbschema 不导入 GORM。它们满足 GORM
// 开始事务时要的接口与取连接池的接口：GORM 在句柄上的 Transaction 里调用 workPool 的 BeginTx，并把它的返回值交给
// 回调里的句柄；取连接池时两者都给出 errNoConnectionPool。
var (
	_ gorm.ConnPool         = (*workPool)(nil)
	_ gorm.ConnPoolBeginner = (*workPool)(nil)
	_ gorm.GetDBConnector   = (*workPool)(nil)
	_ gorm.ConnPool         = (*txPool)(nil)
	_ gorm.TxCommitter      = (*txPool)(nil)
	_ gorm.GetDBConnector   = (*txPool)(nil)
)

// TestWorkPoolTransactionKeepsCallbackOnConnection 是网络数据库上提交单元之外的句柄（连接池是 workPool）上的
// Transaction：事务在执行迁移语句的那条连接上开始，是真正的 BEGIN 到 COMMIT，返回错误即回滚。回调里的句柄同样取不到
// 连接池：SQLDB 与 Connection 立即返回 errNoConnectionPool，经它派生的会话仍在执行迁移语句的连接上执行，开启预处理
// 语句的会话里的 Transaction 也一样。
func TestWorkPoolTransactionKeepsCallbackOnConnection(t *testing.T) {
	handle, conn := openSQLiteConn(t)
	const setting = "PRAGMA busy_timeout"
	// 连接上的等锁上限是执行器设在执行迁移语句的连接上的值，连接池里其余连接上的值与它不同。
	exec(t, conn, "PRAGMA busy_timeout = 7123")
	if got := stringsOf(t, handle, setting); slices.Contains(got, "7123") {
		t.Fatalf("连接池里连接上的等锁上限 %q 与执行器设在专用连接上的值相同，分不出语句落在哪条连接上", got)
	}
	exec(t, conn, "CREATE TABLE callback_rows (id INTEGER PRIMARY KEY)")
	if _, ok := any(&workPool{}).(gorm.TxBeginner); ok {
		t.Fatalf("workPool 满足 GORM 的 TxBeginner：GORM 会让 BeginTx 返回 *sql.Tx，回调里的句柄就能取出连接池")
	}
	r := &migrationRun{target: handle, runCtx: context.Background()}
	bound := r.bind(&workPool{Conn: conn})
	checkMigrationHandle(t, bound, setting, "7123")
	// rows 从连接池里另取一条连接读出 callback_rows 的全部行：事务提交之前看不到事务里的语句写入的行。
	rows := func() string {
		return strings.Join(stringsOf(t, handle, "SELECT id FROM callback_rows ORDER BY id"), ",")
	}
	abort := errors.New("回调作废")

	if err := bound.Transaction(func(tx *dbstore.Handle) error {
		checkMigrationHandle(t, tx, setting, "7123")
		if err := tx.Exec("INSERT INTO ? (?) VALUES (1)", clause.Table{Name: "callback_rows"}, clause.Column{Name: "id"}).Error; err != nil {
			return err
		}
		if got := rows(); got != "" {
			t.Errorf("事务提交之前其它连接读到了事务里的语句写入的行：%s", got)
		}
		// 回调里的嵌套 Transaction 是保存点：返回错误的嵌套 Transaction 被回滚，外层照常提交。
		if err := tx.Transaction(func(inner *dbstore.Handle) error {
			checkMigrationHandle(t, inner, setting, "7123")
			if err := inner.Exec("INSERT INTO ? (?) VALUES (2)", clause.Table{Name: "callback_rows"}, clause.Column{Name: "id"}).Error; err != nil {
				return err
			}
			return abort
		}); !errors.Is(err, abort) {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("句柄上的 Transaction 失败: %v", err)
	}
	if got := rows(); got != "1" {
		t.Errorf("Transaction 提交之后 callback_rows 的行 = %q, want 1（嵌套的 Transaction 被回滚）", got)
	}

	if err := bound.Transaction(func(tx *dbstore.Handle) error {
		checkMigrationHandle(t, tx, setting, "7123")
		return errors.Join(tx.Exec("INSERT INTO ? (?) VALUES (3)", clause.Table{Name: "callback_rows"}, clause.Column{Name: "id"}).Error, abort)
	}); !errors.Is(err, abort) {
		t.Fatalf("返回错误的 Transaction = %v, want 包装 %v", err, abort)
	}
	if got := rows(); got != "1" {
		t.Errorf("返回错误的 Transaction 之后 callback_rows 的行 = %q, want 1（事务被回滚）", got)
	}

	// Transaction 结束之后这条连接回到逐条自动提交。
	if err := bound.Exec("INSERT INTO ? (?) VALUES (4)", clause.Table{Name: "callback_rows"}, clause.Column{Name: "id"}).Error; err != nil {
		t.Fatalf("Transaction 之后经句柄写入失败: %v", err)
	}
	if got := rows(); got != "1,4" {
		t.Errorf("Transaction 之后经句柄写入的行没有提交：callback_rows 的行 = %q, want 1,4", got)
	}

	if err := bound.Session(&gorm.Session{PrepareStmt: true}).Transaction(func(tx *dbstore.Handle) error {
		checkMigrationHandle(t, tx, setting, "7123")
		return tx.Exec("INSERT INTO ? (?) VALUES (5)", clause.Table{Name: "callback_rows"}, clause.Column{Name: "id"}).Error
	}); err != nil {
		t.Fatalf("开启预处理语句的会话里的 Transaction 失败: %v", err)
	}
	if got := rows(); got != "1,4,5" {
		t.Errorf("开启预处理语句的会话里的 Transaction 提交之后 callback_rows 的行 = %q, want 1,4,5", got)
	}
}

// TestTransactionsStartWithoutExecutorContext 是提交单元的事务不带执行器的上下文开始：执行器的上下文只作用于
// 事务里的语句，事务由执行器在语句返回之后提交或回滚。执行器自己的提交单元与句柄上的 Transaction 都是这样。
// database/sql 在事务自己的上下文被取消时会自行回滚事务，与执行器的回滚抢同一条连接。
func TestTransactionsStartWithoutExecutorContext(t *testing.T) {
	d := &lockScriptDriver{}
	conn, err := scriptedLockPool(t, d).Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &migrationRun{kind: dialect.MySQL, work: conn, runCtx: runCtx}
	u, err := r.beginTx(false)
	if err != nil {
		t.Fatalf("开始提交单元的事务失败: %v", err)
	}
	if err := u.finish(false); err != nil {
		t.Fatalf("回滚提交单元的事务失败: %v", err)
	}
	// 句柄上的 Transaction 经这个连接池在执行迁移语句的连接上开始事务，事务的连接池是 txPool。
	pool, err := (&workPool{Conn: conn}).BeginTx(runCtx, nil)
	if err != nil {
		t.Fatalf("在句柄的连接池上开始事务失败: %v", err)
	}
	tx, ok := pool.(*txPool)
	if !ok {
		t.Fatalf("句柄上的 Transaction 的事务连接池是 %T, want *txPool", pool)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交句柄上的 Transaction 失败: %v", err)
	}
	if got := d.cancellableTxContexts(); got != 0 {
		t.Errorf("带着可以取消的上下文开始事务 %d 次, want 0：事务会随执行器上下文的取消被 database/sql 自行回滚", got)
	}
}

// TestFinishUnitAfterTransactionEnded 是提交单元的事务不在这条连接上之后，结束提交单元的处理：
//   - 驱动报告连接不可再用：事务随连接一起结束，回滚不报错，这条连接已经被 database/sql 丢弃；
//   - 回滚因为别的原因失败：返回带原因的错误，执行迁移语句的连接被丢弃——事务可能还开在它上面，它不能回到连接池；
//   - 提交失败：事务已经结束，随后结束提交单元的回滚不报错，这条连接照常归还连接池。
func TestFinishUnitAfterTransactionEnded(t *testing.T) {
	rollbackFailure := errors.New("模拟的回滚失败")
	commitFailure := errors.New("模拟的提交失败")
	cases := []struct {
		name string
		// failing 是让它报错的事务语句，err 是它报的错误。
		failing string
		err     error
		// commitFirst 表示回滚之前先提交过一次。
		commitFirst bool
		// wantRollbackErr 是随后回滚的返回值应当包装的错误，nil 表示回滚不报错。
		wantRollbackErr error
		// discarded 表示执行迁移语句的连接被丢弃。
		discarded bool
	}{
		{"驱动报告连接不可再用", "ROLLBACK", driver.ErrBadConn, false, nil, true},
		{"回滚因为别的原因失败", "ROLLBACK", rollbackFailure, false, rollbackFailure, true},
		{"提交失败之后回滚", "COMMIT", commitFailure, true, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			pool := scriptedLockPool(t, d)
			conn, err := pool.Conn(context.Background())
			if err != nil {
				t.Fatalf("取出连接失败: %v", err)
			}
			r := &migrationRun{kind: dialect.MySQL, work: conn}
			u, err := r.beginTx(false)
			if err != nil {
				t.Fatalf("开始事务失败: %v", err)
			}
			d.setFailure(c.failing, c.err)
			if c.commitFirst {
				if err := u.finish(true); !errors.Is(err, c.err) {
					t.Fatalf("提交失败的返回值 = %v, want 包装 %v", err, c.err)
				}
			}
			err = u.finish(false)
			switch {
			case c.wantRollbackErr == nil && err != nil:
				t.Errorf("回滚的返回值 = %v, want nil", err)
			case c.wantRollbackErr != nil && (!errors.Is(err, c.wantRollbackErr) || !strings.Contains(err.Error(), "回滚事务失败")):
				t.Errorf("回滚的返回值 = %v, want 包装 %v 并写明回滚事务失败", err, c.wantRollbackErr)
			}
			if err := r.releaseWorkConn(); err != nil {
				t.Errorf("结束提交单元之后复原并归还连接报错: %v", err)
			}
			if c.failing == "ROLLBACK" && !slices.Contains(d.statements(), "ROLLBACK") {
				t.Errorf("没有在连接上执行回滚：%q", d.statements())
			}
			assertConnectionReleased(t, pool, d, c.discarded)
		})
	}
}
