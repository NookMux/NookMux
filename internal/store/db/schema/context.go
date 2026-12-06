package dbschema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// errOuterTransaction 表示迁移专用的句柄不结束外层事务：SQLite 上的写事务只能由执行器提交或回滚。
var errOuterTransaction = errors.New("迁移专用的句柄不能结束外层写事务，事务只能由执行器提交或回滚")

// errNoConnectionPool 表示迁移专用的句柄取不到连接池。等锁的上限只设在执行迁移语句的那条连接上，单事务的
// 数据版本的语句都记在这条连接上的事务里，所以迁移的语句不能落到别的连接上。句柄的连接池经 GetDBConn 把它
// 交给 GORM：句柄上的 SQLDB 与 Connection，以及迁移器内部另取连接的做法（MySQL 迁移器的 DropTable），都得到
// 这个错误。
var errNoConnectionPool = errors.New("迁移专用的句柄不能另取连接，迁移的语句必须在执行器的专用连接上执行；不调用 Connection，不取连接池，MySQL 上删表用句柄的 Exec(\"DROP TABLE …\")，不用迁移器的 DropTable")

// connPool 是 GORM 句柄使用的连接池需要具备的能力：准备语句、执行语句、查询。
type connPool interface {
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// workPool 是执行迁移语句的连接本身，用作网络数据库上提交单元之外的那个句柄的连接池：句柄上的每条语句都落在
// 这条连接上并逐条自动提交。句柄上的 Transaction 经它的 BeginTx 在这条连接上开始事务，是真正的 BEGIN 到
// COMMIT；事务的连接池是 txPool，回调里的句柄同样取不到连接池。
type workPool struct {
	*sql.Conn
}

// GetDBConn 给出句柄背后的连接池：迁移专用的句柄没有可给的连接池，返回 errNoConnectionPool。
func (p *workPool) GetDBConn() (*sql.DB, error) {
	return nil, errNoConnectionPool
}

// BeginTx 在这条连接上开始一个事务，作为句柄上的 Transaction 的事务；事务的连接池是 txPool。返回类型是
// dbstore.ConnPool（等同 GORM 的连接池接口），GORM 因此把它交给 Transaction 的回调里的句柄。事务不带句柄的
// 上下文开始，理由与 beginTx 相同。
func (p *workPool) BeginTx(_ context.Context, opts *sql.TxOptions) (dbstore.ConnPool, error) {
	tx, err := p.Conn.BeginTx(context.Background(), opts)
	if err != nil {
		return nil, err
	}
	return &txPool{Tx: tx}, nil
}

// txPool 是执行迁移语句的连接上开着的某个事务（单事务的数据版本的事务、Batch 的事务、句柄上的 Transaction 开始
// 的事务），用作处在事务里的句柄的连接池：句柄上的每条语句都在这个事务里执行，句柄上的 Commit 与 Rollback
// 作用于这个事务。GORM 据它实现的 Commit 与 Rollback 把句柄上的 Transaction 当作嵌套事务、用保存点执行。
type txPool struct {
	*sql.Tx
}

// GetDBConn 给出句柄背后的连接池：迁移专用的句柄没有可给的连接池，返回 errNoConnectionPool。
func (p *txPool) GetDBConn() (*sql.DB, error) {
	return nil, errNoConnectionPool
}

// pinnedPool 是持有 SQLite 写锁的那条连接，用作 SQLite 上句柄的连接池：句柄上的每条语句都落在这条连接上。它实现
// Commit（空操作）与 Rollback（返回 errOuterTransaction）：GORM 据此把句柄上的 Transaction 当作嵌套事务、用
// 保存点执行，SQLite 迁移器删列、改列类型时要重建整张表，内部对 Transaction 的调用因此可以照常工作。
type pinnedPool struct {
	*sql.Conn
}

// GetDBConn 给出句柄背后的连接池：迁移专用的句柄没有可给的连接池，返回 errNoConnectionPool。
func (p *pinnedPool) GetDBConn() (*sql.DB, error) {
	return nil, errNoConnectionPool
}

// Commit 是空操作：外层事务的提交只由执行器完成。
func (p *pinnedPool) Commit() error {
	return nil
}

// Rollback 返回 errOuterTransaction：外层事务的回滚只由执行器完成。
func (p *pinnedPool) Rollback() error {
	return errOuterTransaction
}

// unit 是执行一个版本时语句所在的提交单元：ex 执行语句，q 查询单个值，finish 提交（commit 为 true）
// 或者回滚这个单元。
type unit struct {
	ex     execer
	q      queryer
	tx     *sql.Tx
	finish func(commit bool) error
}

// autocommitUnit 返回逐条自动提交的单元：语句都在执行迁移语句的那条连接上执行。SQLite 上这条连接处在
// 外层写事务里，MySQL 与达梦上的结构 SQL 版本的 DDL 本来就不随事务回滚。
func (r *migrationRun) autocommitUnit() *unit {
	return &unit{ex: r.work, q: r.work, finish: func(bool) error { return nil }}
}

// beginTx 在执行迁移语句的连接上开始一个事务，作为提交单元。事务不带执行器的上下文开始，执行器的上下文只
// 作用于事务里的语句：迁移锁丢失时正在执行的语句随取消而停止，事务由执行器在语句返回之后回滚，再在这条连接
// 上复原设置。事务若带着执行器的上下文开始，database/sql 会在上下文被取消时自行回滚事务，与执行器的回滚抢
// 同一条连接：执行器的回滚看到事务已经结束而什么都不发，收尾随即在连接上复原设置，而 database/sql 的回滚
// 还没有发完，PostgreSQL 系的连接仍处在被终止的事务里，复原的语句随之失败。
//
// PostgreSQL 与金仓在事务里用 SET LOCAL lock_timeout 设置等锁上限，openGauss 没有 lock_timeout，用 SET LOCAL
// statement_timeout（它同时也是每一条迁移语句的执行时限）；事务结束时设置随之失效。relaxedTimeout 为 true 的
// 事务属于 openGauss 上带 -- @statement_timeout 声明的版本：语句的时限是开始事务之前设到连接上的声明值
// （见 declareStatementTimeout），事务里不再设置事务级的时限，否则它会盖住声明的值。
func (r *migrationRun) beginTx(relaxedTimeout bool) (*unit, error) {
	tx, err := r.work.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, fmt.Errorf("在执行迁移语句的连接上开始事务失败: %w", err)
	}
	if isPostgresFamily(r.kind) && !relaxedTimeout {
		setting := "lock_timeout"
		if r.kind == dialect.OpenGauss {
			setting = "statement_timeout"
		}
		if _, err := tx.ExecContext(r.runCtx, fmt.Sprintf("SET LOCAL %s = %d", setting, r.opts.StatementWait.Milliseconds())); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("在事务里设置等锁上限失败: %w", err)
		}
	}
	return &unit{ex: tx, q: tx, tx: tx, finish: func(commit bool) error {
		if commit {
			return tx.Commit()
		}
		err := tx.Rollback()
		switch {
		case err == nil, errors.Is(err, sql.ErrTxDone), errors.Is(err, driver.ErrBadConn):
			// 事务已经结束：提交失败之后 database/sql 不再接受回滚；驱动报告连接不可再用时事务随连接一起
			// 结束，这条连接已经被 database/sql 丢弃。
			return nil
		default:
			// 事务可能还开在这条连接上：这条连接不回到连接池。
			r.discardWork()
			return fmt.Errorf("回滚事务失败: %w", err)
		}
	}}, nil
}

// newSavepoint 给出一个本次迁移内不重复的保存点名。
func (r *migrationRun) newSavepoint() string {
	return fmt.Sprintf("dbschema_sp%d", r.savepoints.Add(1))
}

// discardSavepoint 回滚到保存点并释放它。
func (r *migrationRun) discardSavepoint(name string) error {
	if _, err := r.work.ExecContext(r.runCtx, "ROLLBACK TO SAVEPOINT "+name); err != nil {
		return fmt.Errorf("回滚到保存点 %s 失败: %w", name, err)
	}
	if _, err := r.work.ExecContext(r.runCtx, "RELEASE SAVEPOINT "+name); err != nil {
		return fmt.Errorf("释放保存点 %s 失败: %w", name, err)
	}
	return nil
}

// savepointUnit 在外层事务里用一个保存点作为提交单元，fn 返回错误时回滚到保存点。
func (r *migrationRun) savepointUnit() (*unit, error) {
	name := r.newSavepoint()
	if _, err := r.work.ExecContext(r.runCtx, "SAVEPOINT "+name); err != nil {
		return nil, fmt.Errorf("建立保存点 %s 失败: %w", name, err)
	}
	return &unit{ex: r.work, q: r.work, finish: func(commit bool) error {
		if commit {
			if _, err := r.work.ExecContext(r.runCtx, "RELEASE SAVEPOINT "+name); err != nil {
				return fmt.Errorf("释放保存点 %s 失败: %w", name, err)
			}
			return nil
		}
		return r.discardSavepoint(name)
	}}, nil
}

// migrationContext 是执行器传给 Go 迁移的 Context。
type migrationContext struct {
	run    *migrationRun
	track  Track
	handle *dbstore.Handle
	// tx 非 nil 表示这个上下文处在版本的事务里（单事务的数据版本）：这时的 Batch 在同一个事务里用保存点。
	tx *sql.Tx
	// beforeBatch 非 nil 时，这个版本第一次调用 Batch 之前先调用它：执行器用它在不向后兼容的分批数据版本的第一批
	// 处理之前写入状态为 running 的版本行。调用一次之后不再调用。
	beforeBatch func() error
}

// DB 返回执行语句用的句柄。
func (c *migrationContext) DB() *dbstore.Handle {
	return c.handle
}

// MainDB 返回主库的句柄，供日志库轨道的迁移读主库。执行的目标就是主库时（Options.Tracks 含 TrackMain，日志库与
// 主库在同一个库上），它与 DB 返回的是同一个句柄：读主库落在执行迁移语句的那条连接上，不另取连接，读得到主库
// 轨道在这次迁移里建出的表与写入的行。日志库独立部署时它是调用方给出的主库句柄，没有给出时为 nil。
func (c *migrationContext) MainDB() *dbstore.Handle {
	if slices.Contains(c.run.opts.Tracks, TrackMain) {
		return c.handle
	}
	return c.run.opts.MainDB
}

// Kind 返回执行迁移的这个数据库的种类。
func (c *migrationContext) Kind() dialect.Kind {
	return c.run.kind
}

// Batch 让 fn 在一个提交单元里执行。PostgreSQL 系、MySQL、达梦上不在版本事务里时，这个单元是执行迁移语句
// 的连接上的一个事务；在版本事务里（单事务的数据版本）或者在 SQLite 上时，它是所在事务里的一个保存点。不向后
// 兼容的分批数据版本在第一次调用 Batch 时、执行 fn 之前写入状态为 running 的版本行（见 migrationRun 的 writeRunning）。
//
// 同一个执行器上同一时间只能有一个 Batch 在执行：Batch 的函数里再调用 Batch，或者在多个 goroutine 里并发
// 调用，都返回包装 ErrBatchReentered 的错误，不执行 fn。
func (c *migrationContext) Batch(fn func(Context) error) error {
	if !c.run.inBatch.CompareAndSwap(false, true) {
		return fmt.Errorf("%w：%s 轨道的迁移里已经有一个 Batch 还没有返回", ErrBatchReentered, c.track)
	}
	defer c.run.inBatch.Store(false)
	if c.beforeBatch != nil {
		before := c.beforeBatch
		c.beforeBatch = nil
		if err := before(); err != nil {
			return err
		}
	}
	if c.tx == nil && c.run.kind != dialect.SQLite {
		u, err := c.run.beginTx(false)
		if err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_ = u.finish(false)
			}
		}()
		if err := fn(&migrationContext{run: c.run, track: c.track, handle: c.run.bind(&txPool{Tx: u.tx}), tx: u.tx}); err != nil {
			return err
		}
		if err := u.finish(true); err != nil {
			return fmt.Errorf("提交轨道 %s 的一个批次失败: %w", c.track, err)
		}
		committed = true
		return nil
	}
	u, err := c.run.savepointUnit()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = u.finish(false)
		}
	}()
	if err := fn(&migrationContext{run: c.run, track: c.track, handle: c.handle, tx: c.tx}); err != nil {
		return err
	}
	committed = true
	return u.finish(true)
}

// blockerProbeInterval 是一个版本执行期间查询挡住迁移语句的会话的间隔。
const blockerProbeInterval = time.Second

// blockerWatch 记录一个版本执行期间查到的、挡住迁移语句的会话。
type blockerWatch struct {
	stop    chan struct{}
	done    chan struct{}
	blocker string
}

// watchBlockers 在一个版本执行期间每隔一秒查一次有没有别的会话挡住了正在执行的迁移语句，记下查到的会话。
// 返回的函数结束查询并给出最后查到的会话；没有查到时为空串。
func (r *migrationRun) watchBlockers() func() string {
	if r.kind == dialect.SQLite {
		return func() string { return "" }
	}
	w := &blockerWatch{stop: make(chan struct{}), done: make(chan struct{})}
	var once sync.Once
	go func() {
		defer close(w.done)
		ticker := time.NewTicker(blockerProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-w.stop:
				return
			case <-ticker.C:
			}
			if blocker := r.describeBlocker(); blocker != "" {
				w.blocker = blocker
			}
		}
	}()
	// 返回的函数可以调用多次：第一次调用结束查询，之后的调用直接给出最后查到的会话。
	return func() string {
		once.Do(func() { close(w.stop) })
		<-w.done
		return w.blocker
	}
}

// pgBlockers 找出挡住执行迁移语句的连接的语句与锁：这条连接在等的关系锁或事务 ID 锁，由持有同一对象上的
// 锁的会话挡住。返回会话号、application_name、客户端地址与会话状态。
const pgBlockers = "SELECT a.pid, a.application_name, COALESCE(host(a.client_addr), ''), a.state FROM pg_stat_activity a" +
	" WHERE a.pid IN (SELECT h.pid FROM pg_locks w JOIN pg_locks h ON" +
	" ((w.locktype = 'relation' AND h.locktype = 'relation' AND h.relation = w.relation) OR" +
	"  (w.locktype = 'transactionid' AND h.locktype = 'transactionid' AND h.transactionid = w.transactionid))" +
	" WHERE w.pid = $1 AND NOT w.granted AND h.granted AND h.pid <> $1)"

// mysqlMetadataBlockers 找出挡住执行迁移语句的连接的元数据锁的持有者：这条连接在某个对象上有等锁的元数据锁时，
// 同一个对象上持有元数据锁的其它会话都挡住了它。返回连接号与所持锁的类型。
const mysqlMetadataBlockers = "SELECT DISTINCT t.PROCESSLIST_ID, h.LOCK_TYPE FROM performance_schema.metadata_locks w" +
	" JOIN performance_schema.metadata_locks h ON h.OBJECT_TYPE = w.OBJECT_TYPE" +
	" AND h.OBJECT_SCHEMA <=> w.OBJECT_SCHEMA AND h.OBJECT_NAME <=> w.OBJECT_NAME" +
	" JOIN performance_schema.threads t ON t.THREAD_ID = h.OWNER_THREAD_ID" +
	" WHERE w.LOCK_STATUS = 'PENDING'" +
	" AND w.OWNER_THREAD_ID = (SELECT THREAD_ID FROM performance_schema.threads WHERE PROCESSLIST_ID = ?)" +
	" AND h.LOCK_STATUS = 'GRANTED' AND h.OWNER_THREAD_ID <> w.OWNER_THREAD_ID"

// mysqlDataLockBlockers 找出挡住执行迁移语句的连接的行锁的持有者：这条连接正在等的事务锁由持有一个冲突锁的
// 会话挡住。返回连接号。
const mysqlDataLockBlockers = "SELECT DISTINCT bt.PROCESSLIST_ID FROM performance_schema.data_lock_waits w" +
	" JOIN performance_schema.data_locks q ON q.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID" +
	" JOIN performance_schema.data_locks b ON b.ENGINE_LOCK_ID = w.BLOCKING_ENGINE_LOCK_ID" +
	" JOIN performance_schema.threads bt ON bt.THREAD_ID = b.THREAD_ID" +
	" WHERE q.LOCK_STATUS = 'WAITING'" +
	" AND q.THREAD_ID = (SELECT THREAD_ID FROM performance_schema.threads WHERE PROCESSLIST_ID = ?)"

// mysqlInnoDBBlockers 是 MySQL 8.0 及以前找出挡住执行迁移语句的连接的行锁的持有者的查询：MySQL 8.4 起没有
// information_schema.innodb_lock_waits 这张视图。返回连接号。
const mysqlInnoDBBlockers = "SELECT b.trx_mysql_thread_id FROM information_schema.innodb_lock_waits w" +
	" JOIN information_schema.innodb_trx r ON r.trx_id = w.blocking_trx_id" +
	" JOIN information_schema.innodb_trx q ON q.trx_id = w.requesting_trx_id" +
	" WHERE q.trx_mysql_thread_id = ?"

// describeBlocker 查出挡住执行迁移语句的那条连接的会话。PostgreSQL 系关联 pg_locks 与 pg_stat_activity。MySQL 上
// 迁移语句等得最多的是元数据锁（别的会话里没有结束的事务持有表上的锁，ALTER TABLE 就排在它后面），其次是行锁，
// 两类各有查询；这些查询要读 performance_schema 的锁视图，账号需要有它的 SELECT 权限（只拥有自己的库的权限的
// 账号读不到）。读不到时错误信息里只给版本号与语句。达梦不提供这个查询。
func (r *migrationRun) describeBlocker() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*blockerProbeInterval)
	defer cancel()
	switch {
	case isPostgresFamily(r.kind):
		conn, err := r.pool.Conn(ctx)
		if err != nil {
			return ""
		}
		defer conn.Close()
		holders := blockerRows(ctx, conn, pgBlockers, r.blockerPID, func(rows *sql.Rows) (string, error) {
			var pid int64
			var name, client, state string
			if err := rows.Scan(&pid, &name, &client, &state); err != nil {
				return "", err
			}
			return fmt.Sprintf("pid=%d application_name=%s client=%s state=%s", pid, name, client, state), nil
		})
		return joinBlockers(holders)
	case r.kind == dialect.MySQL:
		conn, err := r.pool.Conn(ctx)
		if err != nil {
			return ""
		}
		defer conn.Close()
		holders := blockerRows(ctx, conn, mysqlMetadataBlockers, r.connID, func(rows *sql.Rows) (string, error) {
			var id int64
			var lockType string
			if err := rows.Scan(&id, &lockType); err != nil {
				return "", err
			}
			return fmt.Sprintf("连接号 %d（元数据锁 %s）", id, lockType), nil
		})
		holders = append(holders, blockerRows(ctx, conn, mysqlDataLockBlockers, r.connID, mysqlConnection)...)
		if len(holders) == 0 {
			// MySQL 8.0 及以前的行锁等待从 InnoDB 的事务视图里查，它需要 PROCESS 权限。
			holders = blockerRows(ctx, conn, mysqlInnoDBBlockers, r.connID, mysqlConnection)
		}
		return joinBlockers(holders)
	}
	return ""
}

// blockerRows 在 conn 上执行找出挡住迁移语句的会话的查询 query，实参 id 是执行迁移语句的连接的会话号或连接号；
// describe 把结果集的一行读成对这个会话的描述。查询出错时返回 nil：没有权限读锁视图、视图在当前的数据库版本上
// 不存在，都只给版本号与语句。
func blockerRows(ctx context.Context, conn *sql.Conn, query string, id int64, describe func(*sql.Rows) (string, error)) []string {
	rows, err := conn.QueryContext(ctx, query, id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var holders []string
	for rows.Next() {
		holder, err := describe(rows)
		if err != nil {
			return nil
		}
		holders = append(holders, holder)
	}
	return holders
}

// mysqlConnection 把查询结果集里只有一个连接号的一行读成对这个连接的描述。
func mysqlConnection(rows *sql.Rows) (string, error) {
	var id int64
	if err := rows.Scan(&id); err != nil {
		return "", err
	}
	return fmt.Sprintf("连接号 %d", id), nil
}

// joinBlockers 把查到的会话拼成一句话。
func joinBlockers(holders []string) string {
	return strings.Join(holders, "；")
}
