package dbschema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// Options 是执行一次迁移的参数。
type Options struct {
	// Tracks 是要在目标库上执行的轨道，按给出的先后处理。日志库与主库是同一个库时给出
	// []Track{TrackMain, TrackLog}，两条轨道在这一次调用里依次执行；日志库独立部署时对日志库的句柄只给出
	// []Track{TrackLog}。两条轨道都给出时 TrackMain 必须排在 TrackLog 前面。
	Tracks []Track
	// LegacyAppTables 按轨道给出判断全新库还是存量库所用的应用表名清单（主库轨道如 options、users、channels、tokens，
	// 日志库轨道只有 logs）。一个轨道还没有版本行时，这个库里该轨道清单中的表一张都没有就是全新库，否则是存量库。
	// 清单取阶段 2 建出的表，之后版本新增的表不进清单：带那些表的库一定带着版本行。日志库与主库在同一个库上时
	// 日志库轨道沿用主库轨道的结论。Tracks 里的每条轨道都要给出清单。
	LegacyAppTables map[Track][]string
	// ReadLegacyMarkers 读出主库 options 表里 data_migration.* 旧标记的键名。执行器只在要给一条轨道写入基线行之前调用
	// 它：这时这个库没有版本行并且被判为存量库，数据版本对应的标记在读出的键名里，它就被记为已应用；全新库与已有
	// 版本行的库不调用它。同一次迁移里两条轨道共用第一次读出的标记。读取失败时迁移以这个错误结束。
	// db 是读主库用的句柄，调用方只读不写：迁移的就是主库时它是执行迁移语句的连接上的句柄（SQLite 上在迁移的
	// 写事务里，读不到等待其它连接的锁），迁移独立的日志库时它是 MainDB。
	ReadLegacyMarkers func(ctx context.Context, db *dbstore.Handle) ([]string, error)
	// MainDB 是主库的句柄，供独立部署的日志库上日志库轨道的 Go 迁移经 Context 的 MainDB 只读主库。日志库与
	// 主库在同一个库上时（Tracks 含 TrackMain），Context 的 MainDB 给出的是执行迁移语句的专用句柄，不使用它。
	MainDB *dbstore.Handle
	// LockWait 是等迁移锁的上限，零值取 DefaultLockWait。到点时启动失败，错误包装 ErrLockHeld；调用方取消 ctx
	// 或者调用方给定的期限已到时迁移在等迁移锁期间被取消，错误包装 ctx 的错误（SQLite 上取写锁的等待不随取消
	// 中断，到点时的错误仍是 ErrLockHeld）。
	LockWait time.Duration
	// StatementWait 是迁移语句的等锁上限，零值取 DefaultStatementWait。
	StatementWait time.Duration
	// Logf 接收执行器的进度日志与提示日志；nil 时输出到标准库的日志器。
	Logf func(format string, args ...any)
	// ObserveStatement 在执行器下发每条脚本语句之前被调用一次，实参带轨道、版本号、语句序号与语句文本；没有设置
	// 时执行器不调用任何回调。只有脚本里的语句经过它：守卫查询、建系统表的语句、写入版本行的语句与 Go 迁移
	// 自己发出的语句都不经过它。渲染之后为空、没有下发的语句块也不调用它。
	ObserveStatement func(Statement)

	// keepAlive 是保活语句的间隔，零值取 30 秒。
	keepAlive time.Duration
	// idleTimeout 是持锁连接的空闲超时，零值取保活间隔的 3 倍。
	idleTimeout time.Duration
}

// applicationNameLimit 是 PostgreSQL 的 application_name 的最大长度。
const applicationNameLimit = 63

// mysqlRowLockWait 是 MySQL 上迁移的数据语句等行锁的上限。等元数据锁的 DDL 会让同一张表上的读写都排在它
// 后面，所以等元数据锁取较短的 StatementWait；数据语句等行锁期间同一张表上的读写照常进行，所以等行锁
// 取更长的上限。它取值与等迁移锁上限的默认值相同：被别的会话一直挡住时，持锁的迁移最多等这么久。
const mysqlRowLockWait = 10 * time.Minute

// mysqlReadSQLMode 读出 MySQL 上一条连接的会话级 sql_mode。
const mysqlReadSQLMode = "SELECT @@session.sql_mode"

// mysqlStrictSQLMode 让 MySQL 上一条连接的会话级 sql_mode 含 STRICT_TRANS_TABLES：取值里已经有时保持不变，没有时在
// 末尾追加这一项，取值是空串时结果只有这一项。执行迁移语句的连接上用它让改字符集、改类型的语句遇到坏值时整条语句
// 不生效并报错（见 migrationRun 的 pinWorkConn）。
const mysqlStrictSQLMode = "SET SESSION sql_mode = IF(FIND_IN_SET('STRICT_TRANS_TABLES', @@session.sql_mode), @@session.sql_mode, CONCAT_WS(',', NULLIF(@@session.sql_mode, ''), 'STRICT_TRANS_TABLES'))"

// migrationApplicationName 给出写进 PostgreSQL 系 application_name 的标识：程序名、主机名、进程号与启动时间，
// 总长不超过 63 个字符；放不下时缩短主机名（保留末尾）。等待方与运维凭它在数据库里找出持锁会话。
func migrationApplicationName(host string, pid int, started time.Time) string {
	head, tail := "nookmux-migration:", fmt.Sprintf(":%d:%s", pid, started.UTC().Format("20060102T150405Z"))
	if room := applicationNameLimit - len(head) - len(tail); room < len(host) {
		if room < 1 {
			return head[:applicationNameLimit]
		}
		host = host[len(host)-room:]
	}
	return head + host + tail
}

// validate 核对 Options 的取值并给零值的时限取默认值。
func (o *Options) validate() error {
	if len(o.Tracks) == 0 {
		return errors.New("dbschema: 至少给出一条要执行的轨道")
	}
	seen := make(map[Track]bool, len(o.Tracks))
	for _, track := range o.Tracks {
		if !slices.Contains(tracks, track) {
			return fmt.Errorf("dbschema: 轨道 %q 不是 main 或 log", string(track))
		}
		if seen[track] {
			return fmt.Errorf("dbschema: 轨道 %s 给出了两次", track)
		}
		seen[track] = true
	}
	if seen[TrackMain] && seen[TrackLog] && o.Tracks[0] != TrackMain {
		return errors.New("dbschema: 两条轨道都执行时 TrackMain 必须排在 TrackLog 前面")
	}
	for _, track := range o.Tracks {
		if len(o.LegacyAppTables[track]) == 0 {
			return fmt.Errorf("dbschema: 判断全新库还是存量库用的应用表名清单不能为空：没有给出 %s 轨道的清单", track)
		}
	}
	if o.LockWait <= 0 {
		o.LockWait = DefaultLockWait
	}
	if o.StatementWait <= 0 {
		o.StatementWait = DefaultStatementWait
	}
	if o.keepAlive <= 0 {
		o.keepAlive = lockKeepAliveInterval
	}
	if o.idleTimeout <= 0 {
		o.idleTimeout = lockIdleFactor * o.keepAlive
	}
	return nil
}

// Run 对目标库 target 执行一次迁移：plan 是程序里的全部版本，opts 见 Options。它按下面的步骤执行：
//
//  1. 取迁移锁：五个网络数据库上取会话级咨询锁，SQLite 上取写锁（显式的 BEGIN IMMEDIATE）。
//  2. 确认系统表 schema_migrations 处于当前的结构：不存在时建出它，存在而缺 state 列时升级它。
//  3. 对每条轨道读出版本行并与程序里的版本核对：校验和或名称不一致、库里多出不向后兼容的版本时拒绝
//     执行。轨道还没有版本行时判定它是全新库还是存量库，存量库只写版本表。
//     状态为 running 的版本行按尚未应用处理，这样的版本重新执行。
//  4. 求出尚未应用的版本，按版本号从小到大执行。每个版本执行成功之后才把它的版本行记为 done；不向后兼容而又不能
//     随一个事务回滚的版本在开始写入之前先写入状态为 running 的版本行。
//  5. 收尾：释放迁移锁，复原连接上的设置。
//
// 执行器不做任何自动修复。返回的错误里，等迁移锁到期的包装 ErrLockHeld，迁移锁在迁移期间丢失的包装
// ErrLockLost，迁移语句在等锁上限之内没有拿到锁的包装 ErrStatementBlocked，被拒绝的包装 ErrChecksumMismatch、
// ErrNameMismatch 或 ErrUnknownVersion。调用方取消 ctx 或者调用方给定的期限已到时，正在执行的那一步出错，错误包装
// ctx 的错误（context.Canceled 或 context.DeadlineExceeded）并写明被取消的步骤：等迁移锁期间被取消时不按
// ErrLockHeld 报告（SQLite 上取写锁的等待不随取消中断，到点时仍按 ErrLockHeld 报告）。
func Run(ctx context.Context, plan *Plan, target *dbstore.Handle, opts Options) error {
	if target == nil {
		return ErrNoHandle
	}
	if plan == nil {
		return errors.New("dbschema: 没有迁移计划")
	}
	if err := opts.validate(); err != nil {
		return err
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(format string, args ...any) { log.Printf("[dbschema] "+format, args...) }
	}
	r := &migrationRun{
		plan: plan, target: target, kind: target.Kind(), opts: opts, logf: logf,
		sameDatabase: slices.Contains(opts.Tracks, TrackMain) && slices.Contains(opts.Tracks, TrackLog),
	}
	if r.kind == dialect.SQLite {
		return r.runSQLite(ctx)
	}
	return r.runNetwork(ctx)
}

// migrationRun 是一次迁移的执行状态。
type migrationRun struct {
	plan   *Plan
	target *dbstore.Handle
	kind   dialect.Kind
	opts   Options
	logf   logFunc
	// sameDatabase 表示日志库轨道与主库轨道在同一个库上执行。
	sameDatabase bool
	// mainLegacy 记录主库轨道是不是存量库；同库执行时日志库轨道沿用这个结论。
	mainLegacy *bool

	// runCtx 是执行迁移语句的上下文：迁移锁丢失时它被取消。
	runCtx context.Context
	cancel context.CancelFunc
	lock   *migrationLock
	pool   *sql.DB
	// work 是执行迁移语句的连接：五个网络数据库上是从连接池取出的一条连接，SQLite 上是持有写锁的那条连接。
	work       *sql.Conn
	workResets []string
	// handle 是 Go 迁移在提交单元之外使用的句柄，首次取用时绑定在 work 上。
	handle *dbstore.Handle
	// noted 是同一次迁移里已经记过日志的、没有对应数据版本的旧标记。
	noted []string
	// markers 是这次迁移里读出的主库 options 表的旧标记键名，markersRead 为 true 表示已经读过（调用方没有给出读取
	// 函数时读出的标记为空）。
	markers     []string
	markersRead bool
	// inBatch 表示有一个 Batch 还没有返回。
	inBatch    atomic.Bool
	blockerPID int64
	connID     int64
	schema     string
	savepoints atomic.Int64
}

// runNetwork 在五个网络数据库上执行一次迁移：取迁移锁，固定一条执行迁移语句的连接并在它上面设置等锁
// 上限，执行各条轨道，最后复原连接上的设置并释放迁移锁。
func (r *migrationRun) runNetwork(ctx context.Context) (err error) {
	if r.pool, err = r.target.SQLDB(); err != nil {
		return fmt.Errorf("取出 %s 库的连接池失败: %w", r.kind, err)
	}
	if err := checkPoolSize(r.pool); err != nil {
		return err
	}
	r.runCtx, r.cancel = context.WithCancel(ctx)
	defer r.cancel()
	settings := lockSettings{
		wait:            r.opts.LockWait,
		keepAlive:       r.opts.keepAlive,
		idle:            r.opts.idleTimeout,
		applicationName: migrationApplicationName(hostName(), os.Getpid(), time.Now()),
	}
	lock, err := acquireMigrationLock(ctx, r.pool, r.kind, settings, r.logf, func(error) { r.cancel() })
	if err != nil {
		return err
	}
	r.lock = lock
	defer func() { err = errors.Join(err, lock.Release()) }()

	if err := r.pinWorkConn(); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.releaseWorkConn()) }()
	return r.migrate()
}

// hostName 返回本机的主机名。
func hostName() string {
	host, err := os.Hostname()
	if err != nil {
		return "unknown-host"
	}
	return host
}

// checkPoolSize 核对连接池能同时给出两条连接：迁移期间一条持有迁移锁，另一条执行迁移语句。连接池最多只允许
// 一条连接时返回错误：这时取到迁移锁之后再等第二条连接会一直等到调用方的上下文结束，期间别的副本也取不到
// 迁移锁。
func checkPoolSize(pool *sql.DB) error {
	if pool.Stats().MaxOpenConnections == 1 {
		return errors.New("目标库的连接池最多只允许 1 条连接，而执行迁移需要两条连接：一条持有迁移锁，另一条执行迁移语句")
	}
	return nil
}

// discardWork 丢弃执行迁移语句的连接，不让带着无法复原的设置的连接回到连接池。
func (r *migrationRun) discardWork() {
	_ = r.work.Raw(func(any) error { return driver.ErrBadConn })
}

// pinWorkConn 取出执行迁移语句的连接，在它上面设置本次迁移用到的会话级参数：等锁上限；达梦上的 ALTER_TABLE_OPT，
// 让脚本里的加列只改数据字典、不重建表；MySQL 上的 sql_mode，让会话含严格模式 STRICT_TRANS_TABLES（见
// mysqlStrictSQLMode），改字符集、改类型的语句遇到坏值时整条语句不生效并报错，而不是把值改成 ? 或者截到类型的
// 上限、只给出警告。ALTER_TABLE_OPT 与 sql_mode 是先读出并记住这条连接上的取值再设置，收尾时恢复成记住的取值
// （见 releaseWorkConn）。这些设置只对执行迁移语句的这一条连接生效，程序的其余连接保持服务器的设置。这是取到
// 迁移锁之后的第一个步骤，早于任何版本的语句：各条语句的出错经 stepFailure 归类，调用方取消了这次迁移时按调用方
// 取消报告。设置语句与恢复语句之后数据库给出的警告不算出错（例如 sql_mode 里严格模式与 NO_ZERO_DATE 等三个旧模式
// 只出现其一时，设置它的语句带着警告 3135 执行），只以语句是否报错判断成败。
func (r *migrationRun) pinWorkConn() error {
	conn, err := r.pool.Conn(r.runCtx)
	if err != nil {
		return r.stepFailure("取出执行迁移语句的连接", err)
	}
	r.work = conn
	// set 在连接上执行一条设置语句，what 说明设置的是什么，出错时写进错误。
	set := func(what, statement string) error {
		if _, err := conn.ExecContext(r.runCtx, statement); err != nil {
			return r.stepFailure(fmt.Sprintf("在执行迁移语句的连接上设置%s（%s）", what, statement), err)
		}
		return nil
	}
	const (
		lockWait   = "等锁上限"
		sessionPar = "会话级参数"
	)
	waitSeconds := int64(math.Ceil(r.opts.StatementWait.Seconds()))
	switch {
	case isPostgresFamily(r.kind):
		setting := "lock_timeout"
		if r.kind == dialect.OpenGauss {
			// openGauss 没有 lock_timeout，statement_timeout 同时是等锁上限与每条语句的执行时限。
			setting = "statement_timeout"
		}
		r.workResets = []string{"RESET " + setting}
		if err := set(lockWait, fmt.Sprintf("SET %s = %d", setting, r.opts.StatementWait.Milliseconds())); err != nil {
			r.discardWork()
			return err
		}
		if err := conn.QueryRowContext(r.runCtx, "SELECT pg_backend_pid()").Scan(&r.blockerPID); err != nil {
			r.discardWork()
			return r.stepFailure("读取执行迁移语句的连接的会话号", err)
		}
	case r.kind == dialect.MySQL:
		// 等元数据锁的上限是 StatementWait，等行锁的上限是较长的 mysqlRowLockWait；两个都是会话级设置，收尾时
		// 设回默认值。
		r.workResets = []string{"SET SESSION lock_wait_timeout = DEFAULT", "SET SESSION innodb_lock_wait_timeout = DEFAULT"}
		if err := set(lockWait, fmt.Sprintf("SET SESSION lock_wait_timeout = %d", waitSeconds)); err != nil {
			r.discardWork()
			return err
		}
		if err := set(lockWait, fmt.Sprintf("SET SESSION innodb_lock_wait_timeout = %d", int64(mysqlRowLockWait.Seconds()))); err != nil {
			r.discardWork()
			return err
		}
		if err := conn.QueryRowContext(r.runCtx, "SELECT CONNECTION_ID()").Scan(&r.connID); err != nil {
			r.discardWork()
			return r.stepFailure("读取执行迁移语句的 MySQL 连接号", err)
		}
		// 会话的 sql_mode 设成含严格模式，对全部脚本生效（见 mysqlStrictSQLMode）：先读出并记住这条连接上的取值，收尾时
		// 恢复成它。
		var sqlMode string
		if err := conn.QueryRowContext(r.runCtx, mysqlReadSQLMode).Scan(&sqlMode); err != nil {
			r.discardWork()
			return r.stepFailure("读取执行迁移语句的连接的 sql_mode", err)
		}
		r.workResets = append(r.workResets, mysqlRestoreSQLMode(sqlMode))
		if err := set("会话的 sql_mode", mysqlStrictSQLMode); err != nil {
			r.discardWork()
			return err
		}
	case r.kind == dialect.Dameng:
		var schema string
		if err := conn.QueryRowContext(r.runCtx, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL").Scan(&schema); err != nil {
			r.discardWork()
			return r.stepFailure("读取达梦当前模式名", err)
		}
		r.schema = strings.TrimSpace(schema)
		var original string
		if err := conn.QueryRowContext(r.runCtx, "SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME') FROM DUAL").Scan(&original); err != nil {
			r.discardWork()
			return r.stepFailure("读取达梦 DDL_WAIT_TIME 的取值", err)
		}
		r.workResets = []string{fmt.Sprintf("CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', %s)", strings.TrimSpace(original))}
		if err := set(lockWait, fmt.Sprintf("CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', %d)", waitSeconds)); err != nil {
			r.discardWork()
			return err
		}
		// 加列只改数据字典：会话级参数 ALTER_TABLE_OPT 取 3 时，带默认值的新列也可以快速加列，行不搬家、读写不等待。
		// 它只对设置它的这条连接生效，所以读出、设置与迁移语句在同一条连接上执行。
		var alterTableOpt string
		if err := conn.QueryRowContext(r.runCtx, "SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT') FROM DUAL").Scan(&alterTableOpt); err != nil {
			r.discardWork()
			return r.stepFailure("读取达梦 ALTER_TABLE_OPT 的取值", err)
		}
		r.workResets = append(r.workResets, fmt.Sprintf("CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', %s)", strings.TrimSpace(alterTableOpt)))
		if err := set(sessionPar, "CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 3)"); err != nil {
			r.discardWork()
			return err
		}
	}
	return nil
}

// mysqlRestoreSQLMode 给出把会话级 sql_mode 恢复成 sqlMode 的语句：取值写在字符串字面量里，取值里的单引号写成两个。
func mysqlRestoreSQLMode(sqlMode string) string {
	return "SET SESSION sql_mode = '" + strings.ReplaceAll(sqlMode, "'", "''") + "'"
}

// releaseWorkConn 复原执行迁移语句的连接上的设置，再把它归还连接池；设置复原不了时丢弃这条连接。迁移成功或
// 失败都走到这里，MySQL 上的 sql_mode 与达梦上的会话级参数都恢复成 pinWorkConn 记住的取值。这条连接已经关闭时
// （discardWork 丢弃过它，或者执行迁移语句时驱动报告它不可再用）它上面的设置随连接一起消失：不需要
// 复原，它也不会回到连接池。驱动也可能到复原的第一条语句才报告连接不可再用：openGauss 的驱动在上下文被取消
// 时关闭连接，正在执行的语句已经以取消报错，随后在这条连接上执行的语句才报告 driver.ErrBadConn。
func (r *migrationRun) releaseWorkConn() error {
	for _, statement := range r.workResets {
		_, err := r.work.ExecContext(context.Background(), statement)
		switch {
		case err == nil:
		case errors.Is(err, sql.ErrConnDone), errors.Is(err, driver.ErrBadConn):
			return nil
		default:
			r.discardWork()
			return fmt.Errorf("复原执行迁移语句的连接上的设置（%s）失败: %w", statement, err)
		}
	}
	if err := r.work.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		return fmt.Errorf("归还执行迁移语句的连接失败: %w", err)
	}
	return nil
}

// runSQLite 在 SQLite 上执行一次迁移。没有咨询锁，写事务本身就是锁：取出专用连接之后先设 busy_timeout，
// 记住迁移连接上外键检查的取值并关闭它，再显式执行 BEGIN IMMEDIATE；从建版本表起的全部步骤都在这个写事务里
// 执行，事务提交即释放写锁。执行器在这条连接上构造本次迁移专用的句柄，脚本语句、守卫查询与 Go 迁移拿到的
// 都是它。外键检查必须在事务开始之前关闭（PRAGMA foreign_keys 在事务里是空操作）：重建表的过程里有删除父表的
// 步骤，外键检查开着时删除父表相当于对旧表执行一遍删除，其它表里指向它的外键动作随之执行，已经搬进临时表的
// 自引用列被置空、带着外键子句的子表的行被连带删除，全程不报错。按连接生效的设置只在迁移连接上改变，业务连接
// 不受影响。提交或回滚之后、归还连接之前，把 busy_timeout 与 foreign_keys 设回迁移开始之前的值。
func (r *migrationRun) runSQLite(ctx context.Context) (err error) {
	if r.pool, err = r.target.SQLDB(); err != nil {
		return fmt.Errorf("取出 SQLite 库的连接池失败: %w", err)
	}
	conn, err := r.pool.Conn(ctx)
	if err != nil {
		return stepError(ctx, "取出持有 SQLite 写锁的连接", err)
	}
	var previous, previousForeignKeys int64
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&previous); err != nil {
		_ = conn.Close()
		return stepError(ctx, "读取 SQLite 连接的 busy_timeout", err)
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&previousForeignKeys); err != nil {
		_ = conn.Close()
		return stepError(ctx, "读取 SQLite 连接的 foreign_keys", err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", r.opts.LockWait.Milliseconds())); err != nil {
		_ = conn.Close()
		return stepError(ctx, "设置 SQLite 连接的 busy_timeout", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		_ = conn.Close()
		return stepError(ctx, "设置 SQLite 连接的 foreign_keys", err)
	}
	// 连接已经关闭时（执行迁移语句时驱动报告它不可再用）这些设置随连接一起消失，不需要复原。
	restore := func() {
		// foreign_keys 只在事务结束之后才能恢复：它在事务里是空操作。
		if _, resetErr := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA foreign_keys = %d", previousForeignKeys)); resetErr != nil && !errors.Is(resetErr, sql.ErrConnDone) {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, fmt.Errorf("复原 SQLite 连接的 foreign_keys 失败: %w", resetErr))
			return
		}
		if _, resetErr := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d", previous)); resetErr != nil && !errors.Is(resetErr, sql.ErrConnDone) {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, fmt.Errorf("复原 SQLite 连接的 busy_timeout 失败: %w", resetErr))
			return
		}
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, sql.ErrConnDone) {
			err = errors.Join(err, fmt.Errorf("归还持有 SQLite 写锁的连接失败: %w", closeErr))
		}
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		if dbstore.IsLockWaitTimeout(r.kind, err) {
			err = fmt.Errorf("%w，已等待 %d 秒：另一个进程正在迁移这个库", ErrLockHeld, int64(math.Ceil(r.opts.LockWait.Seconds())))
		} else {
			err = stepError(ctx, "取 SQLite 的写锁", err)
		}
		restore()
		return err
	}
	r.work = conn
	r.runCtx = ctx
	err = r.migrate()
	if err == nil {
		if _, commitErr := conn.ExecContext(ctx, "COMMIT"); commitErr != nil {
			err = fmt.Errorf("提交 SQLite 迁移事务失败: %w", commitErr)
		}
	}
	if err != nil {
		if _, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK"); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("回滚 SQLite 迁移事务也失败: %w", rollbackErr))
		}
	}
	restore()
	return err
}

// bind 返回语句只在 pool 上执行的句柄：它与目标库句柄共用方言，语句带本次迁移的上下文，并且关闭 GORM 的
// 默认事务。句柄的连接池与它的 GORM 配置里的连接池都是 pool：经句柄派生的会话（例如开启预处理语句的会话）
// 同样在 pool 上执行语句，不会回到目标库的连接池上。pool 一律以指针给出：GORM 判断连接池是不是事务的提交者
// 时对它调用 reflect.Value.IsNil，非指针的值会让它崩溃。
func (r *migrationRun) bind(pool connPool) *dbstore.Handle {
	bound := r.target.WithContext(r.runCtx)
	bound.Config.SkipDefaultTransaction = true
	bound.Config.ConnPool = pool
	bound.Statement.ConnPool = pool
	return bound
}

// trackHandle 返回 Go 迁移在提交单元之外使用的句柄。迁移的全部语句与 Go 迁移都落在执行迁移语句的那条连接
// work 上，这个句柄也绑定在它上面：五个网络数据库上句柄的连接池是这条连接本身（workPool），语句逐条自动提交，
// 句柄上的 Transaction 是真正的 BEGIN 到 COMMIT；SQLite 上这条连接处在外层写事务里，句柄的连接池是 pinnedPool。
func (r *migrationRun) trackHandle() *dbstore.Handle {
	if r.handle == nil {
		if r.kind == dialect.SQLite {
			r.handle = r.bind(&pinnedPool{Conn: r.work})
		} else {
			r.handle = r.bind(&workPool{Conn: r.work})
		}
	}
	return r.handle
}

// observe 在下发一条脚本语句之前调用 Options.ObserveStatement。
func (r *migrationRun) observe(track Track, v Version, index int, text string) {
	if r.opts.ObserveStatement != nil {
		r.opts.ObserveStatement(Statement{Track: track, Version: v.Number, Index: index, Text: text})
	}
}

// migrate 是取到锁之后的步骤：确认系统表处于当前的结构，依次处理各条轨道。
func (r *migrationRun) migrate() error {
	auto := r.autocommitUnit()
	guards := &guardQueries{kind: r.kind, q: auto.q, ctx: r.runCtx, schema: r.schema}
	if err := ensureMigrationsTable(r.runCtx, auto.ex, guards, r.logf, r.stepFailure); err != nil {
		return err
	}
	for _, track := range r.opts.Tracks {
		if err := r.processTrack(track); err != nil {
			return err
		}
	}
	return nil
}

// processTrack 处理一条轨道：读出并核对版本行，判定全新库还是存量库，然后执行尚未应用的版本。状态为 running 的版本行
// 按尚未应用处理：这样的版本开始执行过而没有执行完，重新执行时从它的第一条语句或者第一批处理开始，执行完之后把这一行
// 改成 done。
func (r *migrationRun) processTrack(track Track) error {
	versions := r.plan.Versions(r.kind, track)
	applied, err := r.readApplied(track)
	if err != nil {
		return err
	}
	if err := VerifyApplied(versions, applied); err != nil {
		return fmt.Errorf("%s 轨道：%w", track, err)
	}
	legacy := hasBaseline(applied)
	if len(applied) == 0 {
		switch {
		case track == TrackLog && r.sameDatabase:
			// 日志库与主库同库：两条轨道共用主库轨道的结论。
			legacy = *r.mainLegacy
		default:
			legacy, err = r.judgeLegacy(track)
			if err != nil {
				return r.stepFailure(fmt.Sprintf("判定 %s 轨道是全新库还是存量库", track), err)
			}
		}
		if legacy {
			r.logf("迁移：%s 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表", track)
			markers, err := r.legacyMarkers()
			if err != nil {
				return r.stepFailure("读取存量库里 data_migration.* 旧标记", err)
			}
			r.noteUnmatchedMarkers(markers)
			if err := r.writeBaseline(track, versions, markers); err != nil {
				return err
			}
			// 基线行与版本 1 的行已经写入，它们属于已应用的版本。
			if applied, err = r.readApplied(track); err != nil {
				return err
			}
		} else {
			r.logf("迁移：%s 轨道还没有版本行，判定为全新库：从版本 1 起执行", track)
		}
	}
	if track == TrackMain {
		r.mainLegacy = &legacy
	}
	running := runningVersions(applied)
	for _, v := range MissingVersions(versions, applied) {
		switch {
		case v.LegacyOnly && !legacy:
			if err := r.recordApplied(track, v, running[v.Number], "它只对存量库执行"); err != nil {
				return err
			}
		case v.Kind == KindSchemaSQL && !v.Script.appliesTo(r.kind):
			// 脚本声明了 -- @only 而这个数据库不在其中：不执行脚本，照常写入版本行。
			if err := r.recordApplied(track, v, running[v.Number], "脚本声明了 -- @only，不对 "+string(r.kind)+" 数据库执行"); err != nil {
				return err
			}
		case track == TrackLog && r.sameDatabase && !legacy && v.Number == 1:
			// 主库轨道的版本 1 已经建了 logs 表，日志库轨道的版本 1 不执行。
			if err := r.recordApplied(track, v, running[v.Number], "日志库与主库同库，表已经由主库轨道的版本 1 建出"); err != nil {
				return err
			}
		default:
			if err := r.apply(track, v, running[v.Number]); err != nil {
				return err
			}
		}
	}
	return nil
}

// readApplied 在执行迁移语句的连接上读出一条轨道的全部版本行，按版本号从小到大，带上每一行的状态。这是取到迁移锁
// 之后、执行版本之前的步骤：出错经 stepFailure 归类。
func (r *migrationRun) readApplied(track Track) ([]Applied, error) {
	step := fmt.Sprintf("读取轨道 %s 的版本行", track)
	applied, err := queryApplied(r.runCtx, r.work, r.kind, track, true)
	if err != nil {
		return nil, r.stepFailure(step, err)
	}
	return applied, nil
}

// judgeLegacy 按这条轨道的应用表判断目标库是全新库还是存量库：出错时返回守卫查询的错误，由调用方归类。
func (r *migrationRun) judgeLegacy(track Track) (bool, error) {
	guards := &guardQueries{kind: r.kind, q: r.work, ctx: r.runCtx, schema: r.schema}
	return judgeLegacy(r.appTables(track), guards.HasTable)
}

// appTables 给出判定一条轨道是全新库还是存量库所用的应用表名清单（Options.LegacyAppTables 里这条轨道的清单）。日志库
// 与主库同库时主库轨道的版本 1 也建出日志表，主库轨道按两条轨道的清单的并集判定，日志库轨道沿用它的结论（见
// processTrack）；独立的日志库只按日志库轨道的清单判定。
func (r *migrationRun) appTables(track Track) []string {
	if track != TrackMain || !r.sameDatabase {
		return r.opts.LegacyAppTables[track]
	}
	return slices.Concat(r.opts.LegacyAppTables[TrackMain], r.opts.LegacyAppTables[TrackLog])
}

// legacyMarkers 给出主库 options 表里的旧标记键名，只有给存量库打基线时用到。这次迁移里第一次用到它时调用 Options 的
// ReadLegacyMarkers 读出并记住，之后（同库的日志库轨道打基线时）沿用读出的标记；调用方没有给出读取函数时标记为空。
// 读取失败时返回错误，这时不写入任何版本行。
func (r *migrationRun) legacyMarkers() ([]string, error) {
	if !r.markersRead {
		var markers []string
		if r.opts.ReadLegacyMarkers != nil {
			var err error
			if markers, err = r.opts.ReadLegacyMarkers(r.runCtx, r.markerSource()); err != nil {
				return nil, err
			}
		}
		r.markers, r.markersRead = markers, true
	}
	return r.markers, nil
}

// markerSource 给出读旧标记用的主库句柄：迁移的就是主库时（没有给出另一个主库句柄）它绑定在执行迁移语句的连接上，
// 与迁移语句在同一个连接、SQLite 上在同一个事务里；迁移独立的日志库时它是 Options 的 MainDB。
func (r *migrationRun) markerSource() *dbstore.Handle {
	if r.opts.MainDB == nil || r.opts.MainDB == r.target {
		return r.trackHandle()
	}
	return r.opts.MainDB.WithContext(r.runCtx)
}

// noteUnmatchedMarkers 对 markers 里没有对应数据版本的旧标记各记一条日志。标记是主库 options 表里的全部标记，对应
// 的数据版本可能在任意一条轨道上，所以按这个库上两条轨道的全部版本核对；每个键只记一次。
func (r *migrationRun) noteUnmatchedMarkers(markers []string) {
	for _, marker := range unmatchedMarkers(r.plan.allVersions(r.kind), markers) {
		if slices.Contains(r.noted, marker) {
			continue
		}
		r.noted = append(r.noted, marker)
		r.logf("存量库里的旧标记 %s 没有对应的数据版本：它不参与映射，标记行留在 options 表里，不做处理", marker)
	}
}

// writeBaseline 给存量库写版本表：版本 0 的基线行、版本 1 的行，以及旧标记对应的每个数据版本各一行。SQLite 上它们是
// 外层写事务的一部分；网络数据库上这些行在一个事务里提交。
func (r *migrationRun) writeBaseline(track Track, versions []Version, markers []string) error {
	rows, err := baselineRows(track, versions, markers, time.Now())
	if err != nil {
		return err
	}
	return r.inRecordUnit(func(x execer) error {
		for _, row := range rows {
			if err := insertVersionRow(r.runCtx, x, r.kind, track, row); err != nil {
				return r.stepFailure(versionRowStep(track, row), err)
			}
		}
		return nil
	}, "基线行")
}

// inRecordUnit 在一个提交单元里执行 fn，what 说明写入的内容。
func (r *migrationRun) inRecordUnit(fn func(execer) error, what string) error {
	if r.kind == dialect.SQLite {
		return fn(r.work)
	}
	u, err := r.beginTx(false)
	if err != nil {
		if ended := r.stepEnded("写入"+what, err); ended != nil {
			return ended
		}
		return err
	}
	if err := fn(u.ex); err != nil {
		return errors.Join(err, u.finish(false))
	}
	if err := u.finish(true); err != nil {
		return fmt.Errorf("提交%s失败: %w", what, err)
	}
	return nil
}

// recordApplied 把一个没有执行、直接记为已应用的版本写成状态为 done 的版本行，execution_ms 记 0；库里已经有这个
// 版本的 running 行时把这一行改成 done。reason 写进进度日志。
func (r *migrationRun) recordApplied(track Track, v Version, resumed bool, reason string) error {
	row := versionRow(v, time.Now())
	rec := &versionRecord{resumed: resumed}
	if err := rec.done(r.runCtx, r.work, r.kind, track, row); err != nil {
		return r.stepFailure(versionRowStep(track, row), err)
	}
	r.logf("迁移：%s 轨道的版本 %d（%s）不执行，直接记为已应用（%s）", track, v.Number, v.Name, reason)
	return nil
}

// versionRecord 记录执行一个版本时它的版本行的状况。resumed 为 true 表示开始执行之前库里已经有这个版本状态为 running
// 的版本行（上一次执行没有完成）；wroteRunning 为 true 表示这次执行写入了 running 行。两者任一为真时，版本执行完之后
// 把这一行改成 done，不再插入一行。
type versionRecord struct {
	resumed      bool
	wroteRunning bool
}

// hasRunning 报告库里有没有这个版本的 running 行。
func (rec *versionRecord) hasRunning() bool {
	return rec.resumed || rec.wroteRunning
}

// done 写入执行成功的版本的版本行 row：库里已有这个版本的 running 行时把这一行改成 done，否则插入这一行。
// 出错时返回数据库的错误，由调用方归类。
func (rec *versionRecord) done(ctx context.Context, x execer, kind dialect.Kind, track Track, row rowValue) error {
	if rec.hasRunning() {
		return updateVersionRow(ctx, x, kind, track, row)
	}
	return insertVersionRow(ctx, x, kind, track, row)
}

// writeRunning 为开始执行的版本 v 写入状态为 running 的版本行。声明为 rollback_safe false、又不能随一个事务回滚的版本
// 在它的第一条语句或者第一批处理之前写入这一行（哪些版本写入见 applyScript 与 applyGo）：上一版程序读到它，就知道
// 库里有一个不向后兼容的版本开始执行，拒绝启动。行里记下版本的名称、校验和与 rollback_safe，应用时间取这次执行的
// 开始时间，耗时为 0。库里已经有上一次执行留下的 running 行时改写这一行，不重复插入。网络数据库上这条语句自动提交。
// SQLite 上的版本随整次迁移的写事务回滚，不写 running 行。
func (r *migrationRun) writeRunning(track Track, v Version, rec *versionRecord, started time.Time) error {
	row := rowValue{version: v.Number, name: v.Name, checksum: v.Checksum, rollbackSafe: v.RollbackSafe, running: true, appliedAt: started.Unix()}
	var err error
	if rec.resumed {
		err = updateVersionRow(r.runCtx, r.work, r.kind, track, row)
	} else {
		err = insertVersionRow(r.runCtx, r.work, r.kind, track, row)
	}
	if err != nil {
		err = fmt.Errorf("为%s 轨道的版本 %d（%s）写入状态为 running 的版本行失败: %w", track, v.Number, v.Name, err)
		return r.statementFailure(track, v, 0, "", err, "")
	}
	rec.wroteRunning = true
	r.logf("迁移：%s 轨道的版本 %d（%s）不向后兼容，开始写入之前写入状态为 running 的版本行", track, v.Number, v.Name)
	return nil
}

// apply 执行一个版本，成功之后把它的版本行写成 done，并写进度日志。resumed 为 true 表示库里已经有这个版本状态为
// running 的版本行。执行失败时 running 行留在库里，随错误一起返回。
func (r *migrationRun) apply(track Track, v Version, resumed bool) error {
	started := time.Now()
	rec := &versionRecord{resumed: resumed}
	r.logf("迁移：%s 轨道的版本 %d（%s）开始", track, v.Number, v.Name)
	var err error
	switch v.Kind {
	case KindSchemaSQL:
		err = r.applyScript(track, v, started, rec)
	case KindSchemaGo, KindDataBatch:
		err = r.applyGo(track, v, started, rec)
	case KindDataTx:
		err = r.applyDataTx(track, v, started, rec)
	default:
		err = fmt.Errorf("轨道 %s 的版本 %d（%s）的种类 %q 无效", track, v.Number, v.Name, v.Kind)
	}
	if err != nil {
		if rec.hasRunning() {
			r.logf("迁移：%s 轨道的版本 %d（%s）没有执行完，它的版本行保持为 running：重新启动时从头重新执行", track, v.Number, v.Name)
		}
		return err
	}
	r.logf("迁移：%s 轨道的版本 %d（%s）结束，耗时 %d 毫秒", track, v.Number, v.Name, time.Since(started).Milliseconds())
	return nil
}

// versionRow 给出一个执行成功的版本的版本行。
func versionRow(v Version, started time.Time) rowValue {
	return rowValue{
		version: v.Number, name: v.Name, checksum: v.Checksum, rollbackSafe: v.RollbackSafe,
		appliedAt: time.Now().Unix(), executionMs: time.Since(started).Milliseconds(),
	}
}

// applyScript 执行一个结构 SQL 版本。
//
// PostgreSQL、openGauss、金仓、SQLite 上，一个版本的全部语句与记录它的版本行在同一个事务里执行（SQLite
// 上是外层写事务），出错即回滚，不写 running 行。MySQL 与达梦的 DDL 不随事务回滚，所以逐条执行，版本行在这个
// 版本全部执行完之后写入；声明为 rollback_safe false 的脚本在第一条语句之前先写入状态为 running 的版本行。
// 守卫在每条语句执行之前求值，渲染之后只剩空白或注释的语句不下发。求值守卫的查询与语句本身
// 出错时按同一个规则归类：迁移锁丢失、调用方结束了这次迁移时先按这两种情形归类，其余出错写明求值守卫失败。
//
// 脚本的 -- @statement_timeout 与 -- @foreign_key_checks 声明在开始执行之前落到执行迁移语句的连接上，这个版本
// 结束之后恢复（见 declareStatementTimeout 与 declareForeignKeyChecks）。
func (r *migrationRun) applyScript(track Track, v Version, started time.Time, rec *versionRecord) (err error) {
	transactional := isPostgresFamily(r.kind)
	// openGauss 上带 -- @statement_timeout 的版本：语句的时限是会话级设置，在开始这个版本的事务之前设到执行
	// 迁移语句的连接上（见 declareStatementTimeout）。
	relaxedTimeout := r.kind == dialect.OpenGauss && v.Script.StatementTimeout > 0
	var restoreTimeout func() error
	if relaxedTimeout {
		if restoreTimeout, err = r.declareStatementTimeout(track, v); err != nil {
			return err
		}
		// 连接上的设置在事务结束之后恢复：下面登记的收尾先结束事务。
		defer func() { err = errors.Join(err, restoreTimeout()) }()
	}
	u := r.autocommitUnit()
	if transactional {
		if u, err = r.beginTx(relaxedTimeout); err != nil {
			return r.statementFailure(track, v, 0, "", err, "")
		}
	}
	committed := false
	defer func() {
		if !committed {
			_ = u.finish(false)
		}
	}()
	var restoreChecks func() error
	if restoreChecks, err = r.declareForeignKeyChecks(u, track, v); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restoreChecks()) }()

	// MySQL 与达梦上脚本的语句逐条自动提交：声明为 rollback_safe false 的脚本在第一条语句之前写入 running 行（见
	// writeRunning）。PostgreSQL 系上脚本与版本行在同一个事务里提交，失败时一起回滚；SQLite 上整次迁移在一个写
	// 事务里，脚本、版本行与它前面的版本一起回滚。这两种情形都不写 running 行。
	if r.kind != dialect.SQLite && !transactional && !v.RollbackSafe {
		if err := r.writeRunning(track, v, rec, started); err != nil {
			return err
		}
	}

	guards := &guardQueries{kind: r.kind, q: u.q, ctx: r.runCtx, schema: r.schema}
	stop := r.watchBlockers()
	defer stop()
	for i := range v.Script.Statements() {
		text, err := v.Script.render(i, guards)
		if err != nil {
			where := fmt.Sprintf("%s 轨道的版本 %d（%s）的第 %d 条语句", track, v.Number, v.Name, i+1)
			if ended := r.stepEnded("执行"+where, err); ended != nil {
				return ended
			}
			return fmt.Errorf("%s求值守卫失败: %w", where, err)
		}
		if text == "" {
			continue
		}
		r.observe(track, v, i+1, text)
		if _, err := u.ex.ExecContext(r.runCtx, text); err != nil {
			return r.statementFailure(track, v, i+1, text, err, stop())
		}
	}
	if err := rec.done(r.runCtx, u.ex, r.kind, track, versionRow(v, started)); err != nil {
		return r.statementFailure(track, v, 0, "", err, stop())
	}
	if transactional {
		if err := u.finish(true); err != nil {
			return r.statementFailure(track, v, 0, "", err, stop())
		}
	}
	committed = true
	return nil
}

// declareStatementTimeout 按脚本的 -- @statement_timeout 声明放宽 openGauss 上每条语句的时限：在执行迁移语句的
// 连接上执行 SET statement_timeout，写一条启动日志，返回在这个版本结束之后把时限恢复成 StatementWait 的函数。
// 设置是会话级的，在版本的事务开始之前执行；这个版本的事务里不再设置事务级的时限（见 beginTx）。设置出错时
// 按迁移锁丢失、调用方取消归类，其余情况写明步骤。
func (r *migrationRun) declareStatementTimeout(track Track, v Version) (func() error, error) {
	step := fmt.Sprintf("执行%s 轨道的版本 %d（%s）之前按脚本的声明放宽语句时限", track, v.Number, v.Name)
	if _, err := r.work.ExecContext(r.runCtx, fmt.Sprintf("SET statement_timeout = %d", v.Script.StatementTimeout.Milliseconds())); err != nil {
		if ended := r.stepEnded(step, err); ended != nil {
			return nil, ended
		}
		return nil, fmt.Errorf("%s失败: %w", step, err)
	}
	r.logf("迁移：%s 轨道的版本 %d（%s）按脚本的声明把每条语句的时限放宽为 %s", track, v.Number, v.Name, v.Script.StatementTimeout)
	restore := fmt.Sprintf("SET statement_timeout = %d", r.opts.StatementWait.Milliseconds())
	return func() error { return r.restoreSetting("语句时限", restore) }, nil
}

// declareForeignKeyChecks 按脚本的 -- @foreign_key_checks off 声明关闭 MySQL 上版本 u 所在连接的外键检查：先读出并
// 记住 foreign_key_checks 的当前值，再把它关闭，返回在这个版本结束之后把外键检查恢复成记住的值的函数。MySQL 的
// 结构 SQL 版本逐条自动提交，u 的连接就是执行迁移语句的连接。没有这个声明的脚本返回不做事的函数。设置出错时
// 按迁移锁丢失、调用方取消归类，其余情况写明步骤。
func (r *migrationRun) declareForeignKeyChecks(u *unit, track Track, v Version) (func() error, error) {
	if r.kind != dialect.MySQL || !v.Script.ForeignKeyChecksOff {
		return func() error { return nil }, nil
	}
	step := fmt.Sprintf("执行%s 轨道的版本 %d（%s）之前按脚本的声明关闭外键检查", track, v.Number, v.Name)
	var previous int64
	if err := u.q.QueryRowContext(r.runCtx, "SELECT @@session.foreign_key_checks").Scan(&previous); err != nil {
		if ended := r.stepEnded(step, err); ended != nil {
			return nil, ended
		}
		return nil, fmt.Errorf("%s失败: %w", step, err)
	}
	if _, err := u.ex.ExecContext(r.runCtx, "SET SESSION foreign_key_checks = 0"); err != nil {
		if ended := r.stepEnded(step, err); ended != nil {
			return nil, ended
		}
		return nil, fmt.Errorf("%s失败: %w", step, err)
	}
	restore := fmt.Sprintf("SET SESSION foreign_key_checks = %d", previous)
	return func() error { return r.restoreSetting("外键检查", restore) }, nil
}

// restoreSetting 在执行迁移语句的连接上执行复原设置的语句 statement，what 说明这项设置。连接已经关闭时设置随连接
// 一起消失，不需要复原；复原不了时丢弃这条连接，不让带着没有复原的设置的连接回到连接池。
func (r *migrationRun) restoreSetting(what, statement string) error {
	_, err := r.work.ExecContext(context.Background(), statement)
	switch {
	case err == nil, errors.Is(err, sql.ErrConnDone), errors.Is(err, driver.ErrBadConn):
		return nil
	}
	r.discardWork()
	return fmt.Errorf("按脚本的声明改变的%s在版本结束之后没有恢复成执行之前的取值（%s）失败: %w", what, statement, err)
}

// applyGo 执行一个结构 Go 版本或者分批提交的数据版本：函数在提交单元之外拿到的句柄逐条自动提交，它经 Context 的
// Batch 提交的每个单元在 Batch 返回时都已经提交。版本行在函数返回之后写入。
//
// 网络数据库上声明为 rollback_safe false 的版本写入 running 行（见 writeRunning），SQLite 上不写。结构 Go 版本的语句
// 不随事务回滚，开始执行之前写入。分批的数据版本在第一批处理之前写入：版本开头的只读检查在第一批之前完成，检查
// 发现阻断项而失败时库里没有这个版本的行，库与版本开始之前相同，上一版程序仍能启动。
func (r *migrationRun) applyGo(track Track, v Version, started time.Time, rec *versionRecord) error {
	stop := r.watchBlockers()
	c := &migrationContext{run: r, track: track, handle: r.trackHandle()}
	if r.kind != dialect.SQLite && !v.RollbackSafe {
		if v.Kind == KindSchemaGo {
			if err := r.writeRunning(track, v, rec, started); err != nil {
				return err
			}
		} else {
			c.beforeBatch = func() error { return r.writeRunning(track, v, rec, started) }
		}
	}
	err := v.Run(c)
	blocker := stop()
	if err != nil {
		return r.statementFailure(track, v, 0, "", err, blocker)
	}
	if err := rec.done(r.runCtx, r.work, r.kind, track, versionRow(v, started)); err != nil {
		return r.statementFailure(track, v, 0, "", err, blocker)
	}
	return nil
}

// applyDataTx 执行单事务的数据版本：函数发出的全部数据语句与版本行在同一个事务里提交，出错回滚，下次
// 从头执行，所以不写 running 行。SQLite 上整个迁移在一个写事务里执行，这个版本是它里面的一个保存点。
func (r *migrationRun) applyDataTx(track Track, v Version, started time.Time, rec *versionRecord) error {
	u := r.autocommitUnit()
	if r.kind == dialect.SQLite {
		var err error
		if u, err = r.savepointUnit(); err != nil {
			return r.statementFailure(track, v, 0, "", err, "")
		}
	} else {
		var err error
		if u, err = r.beginTx(false); err != nil {
			return r.statementFailure(track, v, 0, "", err, "")
		}
	}
	committed := false
	defer func() {
		if !committed {
			_ = u.finish(false)
		}
	}()
	stop := r.watchBlockers()
	handle := r.trackHandle()
	if u.tx != nil {
		handle = r.bind(&txPool{Tx: u.tx})
	}
	c := &migrationContext{run: r, track: track, handle: handle, tx: u.tx}
	err := v.Run(c)
	blocker := stop()
	if err != nil {
		return r.statementFailure(track, v, 0, "", err, blocker)
	}
	if err := rec.done(r.runCtx, u.ex, r.kind, track, versionRow(v, started)); err != nil {
		return r.statementFailure(track, v, 0, "", err, blocker)
	}
	if err := u.finish(true); err != nil {
		return r.statementFailure(track, v, 0, "", err, blocker)
	}
	committed = true
	return nil
}

// statementFailure 把执行一个版本时的出错归类：迁移锁丢失、调用方取消了这次迁移、迁移语句等锁到期，或者带位置
// 信息的普通错误。index 是出错语句在脚本里的序号，text 是它的文本；Go 迁移上、开始版本的事务与写入版本行
// 出错时两者为空。blocker 是执行期间查到的挡住迁移语句的会话，没有查到时为空串。
//
// 判断等锁到期之前先看执行器的上下文：上下文已经结束时，出错的语句是被取消打断的，按调用方取消归类，不按
// 数据库的错误码归类。openGauss 上被取消的语句与等锁到期的语句是同一个错误码（SQLSTATE 57014），只按错误码
// 判断时，调用方取消的语句会被报成迁移语句被其它会话挡住。迁移锁丢失时取消上下文的是执行器自己，这一种按
// 迁移锁丢失归类，先于调用方取消判断。
func (r *migrationRun) statementFailure(track Track, v Version, index int, text string, err error, blocker string) error {
	where := fmt.Sprintf("%s 轨道的版本 %d（%s）", track, v.Number, v.Name)
	if index > 0 {
		where += fmt.Sprintf("的第 %d 条语句", index)
	}
	var notes []string
	if index > 0 {
		notes = []string{"语句：" + preview(text)}
	}
	if ended := r.stepEnded("执行"+where, err, notes...); ended != nil {
		return ended
	}
	if dbstore.IsLockWaitTimeout(r.kind, err) {
		what := fmt.Sprintf("语句在 %s 的等锁上限之内没有拿到锁", r.opts.StatementWait)
		switch r.kind {
		case dialect.OpenGauss:
			switch {
			case dbstore.IsRowLockWaitTimeout(r.kind, err):
				// 等行锁的上限是实例参数 update_lockwait_timeout，与连接上的语句时限无关。
				what = "语句等行锁到达了实例参数 update_lockwait_timeout 的上限"
			default:
				// 带语句时限声明的版本里，语句的时限是声明的值。
				limit := r.opts.StatementWait
				if v.Script != nil && v.Script.StatementTimeout > 0 {
					limit = v.Script.StatementTimeout
				}
				what = fmt.Sprintf("语句超过 %s 没有完成（可能被其它会话的锁挡住）", limit)
			}
		case dialect.MySQL:
			// 等元数据锁与等行锁到期的错误码相同，两个上限都写出来。
			what = fmt.Sprintf("语句在等锁上限之内没有拿到锁（等元数据锁 %s，等行锁 %s）", r.opts.StatementWait, mysqlRowLockWait)
		}
		blocked := fmt.Errorf("%w：%s，%s", ErrStatementBlocked, where, what)
		if text != "" {
			blocked = fmt.Errorf("%w；语句：%s", blocked, preview(text))
		}
		if blocker != "" {
			blocked = fmt.Errorf("%w；挡住它的会话：%s", blocked, blocker)
		}
		return blocked
	}
	if index > 0 {
		return fmt.Errorf("执行%s失败（语句：%s）: %w", where, preview(text), err)
	}
	return fmt.Errorf("执行%s失败: %w", where, err)
}

// stepFailure 把取到迁移锁之后、执行版本之前的一个步骤的出错归类：step 说明这个步骤，err 是这个步骤里出错的语句
// 返回的错误。迁移锁丢失时按迁移锁丢失归类，调用方取消了这次迁移时按调用方取消归类，其余情况错误写明步骤并包装 err。
func (r *migrationRun) stepFailure(step string, err error) error {
	if ended := r.stepEnded(step, err); ended != nil {
		return ended
	}
	return fmt.Errorf("%s失败: %w", step, err)
}

// stepEnded 给出步骤 step 被打断时的错误，err 是这个步骤的出错，notes 是写在错误里的其它细节（出错语句的文本）。
// 迁移锁丢失时取消上下文的是执行器自己，这一种按迁移锁丢失归类，先于调用方取消判断；调用方的上下文已经结束时按
// 调用方取消归类。两种情形都没有时返回 nil。
func (r *migrationRun) stepEnded(step string, err error, notes ...string) error {
	if lost := r.lockLost(); lost != nil {
		return fmt.Errorf("%w：%s时保活语句出错（%v），迁移已经中止", ErrLockLost, step, lost)
	}
	return callerEnded(r.runCtx, step, err, notes...)
}

// lockLost 给出保活语句记录下的错误：迁移锁在迁移期间丢失。执行器还没有持有迁移锁（取锁之前出错的步骤）、或者
// 保活没有出错时返回 nil。
func (r *migrationRun) lockLost() error {
	if r.lock == nil {
		return nil
	}
	return r.lock.lost()
}

// stepError 给出一个步骤出错时的错误：step 说明这个步骤，err 是这个步骤里出错的语句返回的错误。调用方的上下文已经
// 结束时按调用方取消归类，否则错误写明步骤并包装 err。
func stepError(ctx context.Context, step string, err error) error {
	if ended := callerEnded(ctx, step, err); ended != nil {
		return ended
	}
	return fmt.Errorf("%s失败: %w", step, err)
}

// stepEnded 与 stepError 的归类相同，用在 err 已经写明步骤的场合：调用方的上下文没有结束时原样返回 err。
func stepEnded(ctx context.Context, step string, err error) error {
	if ended := callerEnded(ctx, step, err); ended != nil {
		return ended
	}
	return err
}

// callerEnded 在调用方的上下文 ctx 已经结束时给出按调用方取消归类的错误：step 说明被取消的步骤，err 是被打断的步骤
// 返回的错误（没有出错的语句时为 nil），notes 是写在错误里的其它细节。上下文没有结束时返回 nil。
func callerEnded(ctx context.Context, step string, err error, notes ...string) error {
	return callerEndedAt(ctx.Err(), step, err, notes...)
}

// callerEndedAt 给出调用方在 cause 这一刻已经结束这次迁移时的错误：cause 是那一刻的上下文错误，为 nil 时返回 nil。
// 出错的语句与归类之间还隔着别的步骤（例如复原连接上的设置）时，调用方把语句返回时的 ctx.Err() 记下来传进来，
// 归类以那一刻为准。
func callerEndedAt(cause error, step string, err error, notes ...string) error {
	if cause == nil {
		return nil
	}
	return callerCancelled(step, err, cause, notes...)
}

// callerCancelled 给出调用方结束了这次迁移时的错误：step 说明被取消的步骤，err 是数据库对被打断的步骤返回的错误
// （没有时为 nil），cause 是上下文的错误，notes 是写在错误里的其它细节（出错语句的文本）。错误包装 cause：调用方
// 取消上下文时是 context.Canceled，调用方给定的期限已到时是 context.DeadlineExceeded。
//
// 数据库返回的错误不带上下文错误之外的内容时不写出（见 errorDetail），其余情况写出它的文本。它不包装上下文的错误时
// 写在说明里，错误以上下文的错误结尾。它包装了上下文的错误时（Go 迁移给上下文错误加上了说明，或者 PostgreSQL 的驱动
// 在期限已到时返回「timeout: context deadline exceeded」），返回的错误包装这个数据库返回的错误，上下文的错误在文本里
// 只出现一次：数据库返回的错误的文本里有它时说明里只写数据库返回的错误；没有时（自定义的错误类型）补在说明的后面。
func callerCancelled(step string, err, cause error, notes ...string) error {
	what := "这次迁移被调用方取消"
	if errors.Is(cause, context.DeadlineExceeded) {
		what = "调用方给定的期限已到，这次迁移被取消"
	}
	detail := errorDetail(err, cause)
	if detail != "" {
		if errors.Is(err, cause) {
			leading := ""
			if len(notes) > 0 {
				leading = strings.Join(notes, "；") + "；"
			}
			if strings.Contains(err.Error(), cause.Error()) {
				return fmt.Errorf("%s时%s（%s数据库返回的错误：%w）", step, what, leading, err)
			}
			return fmt.Errorf("%s时%s（%s数据库返回的错误：%v）: %w", step, what, leading, err, cause)
		}
		notes = append(slices.Clone(notes), detail)
	}
	note := ""
	if len(notes) > 0 {
		note = "（" + strings.Join(notes, "；") + "）"
	}
	return fmt.Errorf("%s时%s%s: %w", step, what, note, cause)
}

// errorDetail 给出要写进「调用方取消」的错误里的数据库错误。err 不带上下文错误 cause 之外的内容时返回空串：它就是
// 上下文的错误，或者两者的文本相同，错误的末尾已经写着它。其余情况给出「数据库返回的错误：」与错误的文本：驱动给
// 取消加上的说明（例如 openGauss 的「canceling statement due to user request」）、Go 迁移给上下文错误加上的说明，都从
// 这里带出来。
func errorDetail(err, cause error) string {
	if err == nil || err == cause || err.Error() == cause.Error() {
		return ""
	}
	return "数据库返回的错误：" + err.Error()
}
