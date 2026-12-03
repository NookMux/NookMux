package dbschema

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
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
		if err := tx.Exec("INSERT INTO callback_rows (id) VALUES (1)").Error; err != nil {
			return err
		}
		if got := rows(); got != "" {
			t.Errorf("事务提交之前其它连接读到了事务里的语句写入的行：%s", got)
		}
		// 回调里的嵌套 Transaction 是保存点：返回错误的嵌套 Transaction 被回滚，外层照常提交。
		if err := tx.Transaction(func(inner *dbstore.Handle) error {
			checkMigrationHandle(t, inner, setting, "7123")
			if err := inner.Exec("INSERT INTO callback_rows (id) VALUES (2)").Error; err != nil {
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
		return errors.Join(tx.Exec("INSERT INTO callback_rows (id) VALUES (3)").Error, abort)
	}); !errors.Is(err, abort) {
		t.Fatalf("返回错误的 Transaction = %v, want 包装 %v", err, abort)
	}
	if got := rows(); got != "1" {
		t.Errorf("返回错误的 Transaction 之后 callback_rows 的行 = %q, want 1（事务被回滚）", got)
	}

	// Transaction 结束之后这条连接回到逐条自动提交。
	if err := bound.Exec("INSERT INTO callback_rows (id) VALUES (4)").Error; err != nil {
		t.Fatalf("Transaction 之后经句柄写入失败: %v", err)
	}
	if got := rows(); got != "1,4" {
		t.Errorf("Transaction 之后经句柄写入的行没有提交：callback_rows 的行 = %q, want 1,4", got)
	}

	if err := bound.Session(&gorm.Session{PrepareStmt: true}).Transaction(func(tx *dbstore.Handle) error {
		checkMigrationHandle(t, tx, setting, "7123")
		return tx.Exec("INSERT INTO callback_rows (id) VALUES (5)").Error
	}); err != nil {
		t.Fatalf("开启预处理语句的会话里的 Transaction 失败: %v", err)
	}
	if got := rows(); got != "1,4,5" {
		t.Errorf("开启预处理语句的会话里的 Transaction 提交之后 callback_rows 的行 = %q, want 1,4,5", got)
	}
}
