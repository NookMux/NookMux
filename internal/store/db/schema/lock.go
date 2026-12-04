package dbschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// 等待上限的默认值。等迁移锁的上限取 10 分钟：它只影响等待的那个副本，别的副本迁移结束之后等待的一方照常
// 迁移。迁移语句的等锁上限取 30 秒：一条正在等锁的 DDL 会让同一张表上的读写都排在它后面，所以取短值。
const (
	DefaultLockWait      = 10 * time.Minute
	DefaultStatementWait = 30 * time.Second
)

// 持锁期间保活：专用连接在迁移期间是空闲的，openGauss 默认在 10 分钟后结束空闲会话，所以每 30 秒执行
// 一次保活语句，并把持锁连接自己的空闲超时设成保活间隔的 3 倍：持锁进程失联后锁大约 90 秒后释放。
const (
	lockKeepAliveInterval = 30 * time.Second
	lockIdleFactor        = 3
)

// lockReleaseTimeout 是释放迁移锁与复原持锁连接上的会话设置的语句最多执行这么久：持锁连接失联时，这些
// 语句可能一直等不到响应。
const lockReleaseTimeout = 30 * time.Second

// lockPurpose 是推导各库迁移锁标识的固定文本。
const lockPurpose = "nookmux:schema_migration"

// mysqlLockPrefix 是 MySQL 迁移锁名字的前缀，后面接当前库名：MySQL 的命名锁作用于整个实例。
const mysqlLockPrefix = "nookmux:schema_migration:"

// mysqlLockNameLimit 是 MySQL 锁名的最大长度。
const mysqlLockNameLimit = 64

// pgAdvisoryKey 是 PostgreSQL、openGauss、金仓上迁移锁的固定键。这三个库的咨询锁作用于一个库，同实例上
// 别的库不受影响。
var pgAdvisoryKey = fnv64a(lockPurpose) & 0x7FFFFFFFFFFFFFFF

// fnv64a 返回 s 的 64 位 FNV-1a 散列值。
func fnv64a(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// mysqlLockName 给出 MySQL 上当前库的迁移锁名字：固定的名字加当前库名。整名超过 64 个字符时，库名换成
// 它的 SHA-256（十六进制），截到 64 个字符以内。
func mysqlLockName(database string) string {
	name := mysqlLockPrefix + database
	if len(name) <= mysqlLockNameLimit {
		return name
	}
	sum := sha256.Sum256([]byte(database))
	return (mysqlLockPrefix + hex.EncodeToString(sum[:]))[:mysqlLockNameLimit]
}

// damengLockKey 给出达梦上当前模式的迁移锁的键。达梦的咨询锁作用于整个实例，键取值在 0 到 2^30-1 之间，
// 由模式名的散列值映射到取值范围的上半段，避开别的软件常用的小整数。
func damengLockKey(schema string) int64 {
	const span = 1 << 29
	return span + int64(fnv64a(lockPurpose+":"+schema)%span)
}

// quoteName 把写入 SQL 字面量的标识规整成只含字母、数字、点、下划线、冒号与短横线的文本。
func quoteName(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == ':', r == '-':
			return r
		}
		return '_'
	}, name)
}

// logFunc 接收执行器的进度日志与提示日志。
type logFunc func(format string, args ...any)

// stepWaitLock 与 stepLockSettings 是取迁移锁的两个阶段在「调用方取消」的错误里的说明：等迁移锁是设置等待上限与执行
// 取锁语句，设置持有迁移锁的连接是取到锁之后确认持有者、设置会话参数。
const (
	stepWaitLock     = "等迁移锁"
	stepLockSettings = "设置持有迁移锁的连接"
)

// lockSettings 是取一次迁移锁用的设置。
type lockSettings struct {
	// wait 是取锁的等待上限。
	wait time.Duration
	// keepAlive 是保活语句的间隔。
	keepAlive time.Duration
	// idle 是持锁连接的空闲超时。
	idle time.Duration
	// applicationName 是取到锁之后写进 PostgreSQL 系 application_name 的标识，收尾时复原。
	applicationName string
}

// migrationLock 是在一条专用连接上持有的迁移锁。这条连接上只执行取锁、保活与释放语句；引导、迁移语句
// 与守卫查询都在别的连接上执行。
//
// 五种网络数据库用会话级咨询锁：PostgreSQL、openGauss、金仓用 pg_advisory_lock，MySQL 用 GET_LOCK，
// 达梦用 DBMS_LOCK.REQUEST。连接断开后锁自动释放。取锁、保活与释放必须落在同一个数据库会话上，所以
// 这条连接要直连数据库或者经过会话级连接池。
type migrationLock struct {
	kind      dialect.Kind
	conn      *sql.Conn
	keepAlive time.Duration
	logf      logFunc
	// identity 描述这把锁的标识，取到锁之后写进日志。
	identity string
	// mysqlName 是 MySQL 上的锁名，damengKey 是达梦上的键。
	mysqlName string
	damengKey int64
	// resets 是收尾时在持锁连接上执行的复原语句。
	resets []string
	// discarded 表示这条连接已经被丢弃：它已经关闭，不会再回到连接池。
	discarded bool
	// onLost 在保活语句出错时被调用一次，执行器用它取消正在执行的版本。
	onLost func(error)

	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	lostErr error
}

// acquireMigrationLock 从连接池取出一条专用连接，在它上面取迁移锁。settings.wait 是等待上限：到点时锁仍被
// 别的会话持有，返回包装了 ErrLockHeld 的错误，并尽量带出持锁会话；其它失败返回带上下文的错误。取到锁
// 之后在这条连接上设置保活用的空闲超时并启动保活：保活语句出错时调用 onLost（可以为 nil），之后 Release 返回
// 包装了 ErrLockLost 的错误。
//
// 取锁的任何一步出错时先看调用方的上下文：上下文已经结束（调用方在等迁移锁期间取消了上下文，或者调用方给定的
// 期限已到）时按调用方取消归类，错误包装上下文的错误，不按 ErrLockHeld 报告。上下文没有结束时按步骤出错的
// 原因报告。
//
// 失败时复原连接上的设置并把它归还连接池；带着锁或者带着无法复原的设置的连接直接丢弃，不回连接池。复原用
// 不带取消的上下文执行。
func acquireMigrationLock(ctx context.Context, pool *sql.DB, kind dialect.Kind, settings lockSettings, logf logFunc, onLost func(error)) (lock *migrationLock, err error) {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, stepError(ctx, "取出持有迁移锁的连接", err)
	}
	l := &migrationLock{
		kind: kind, conn: conn, keepAlive: settings.keepAlive, logf: logf, onLost: onLost,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	held := false
	defer func() {
		if err == nil {
			return
		}
		err = errors.Join(err, l.abandon(held))
	}()
	seconds := int64(math.Ceil(settings.wait.Seconds()))
	switch {
	case isPostgresFamily(kind):
		held, err = l.acquirePostgres(ctx, pool, settings)
	case kind == dialect.MySQL:
		held, err = l.acquireMySQL(ctx, pool, settings, seconds)
	case kind == dialect.Dameng:
		held, err = l.acquireDameng(ctx, pool, settings, seconds)
	default:
		err = fmt.Errorf("%s 上没有迁移锁的实现", kind)
	}
	if err != nil {
		return nil, err
	}
	l.startKeepAlive()
	logf("已取得迁移锁（%s）", l.identity)
	return l, nil
}

// exec 在持锁连接上执行一条语句。
func (l *migrationLock) exec(ctx context.Context, statement string) error {
	if _, err := l.conn.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("在持有迁移锁的连接上执行 %q 失败: %w", statement, err)
	}
	return nil
}

// discard 丢弃这条连接，不让带着锁或者带着无法复原的设置的连接回到连接池。
func (l *migrationLock) discard() {
	_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
	l.discarded = true
}

// restore 在持锁连接上用不带取消的上下文执行一条复原语句。调用方的上下文已经结束时不带着它执行复原语句：带着它
// 执行的复原语句同样被取消，连接上会留下已经设置的会话参数。驱动报告这条连接不可再用、或者这条连接已经被关闭时，
// 它上面的设置随连接一起消失：丢弃这条连接，复原不报错。
func (l *migrationLock) restore(statement string) error {
	ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
	defer cancel()
	_, err := l.conn.ExecContext(ctx, statement)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrConnDone), errors.Is(err, driver.ErrBadConn):
		l.discard()
		return nil
	default:
		l.discard()
		return fmt.Errorf("在持有迁移锁的连接上执行 %q 失败: %w", statement, err)
	}
}

// reset 执行持锁连接上的复原语句。
func (l *migrationLock) reset(ctx context.Context) error {
	for _, statement := range l.resets {
		if err := l.exec(ctx, statement); err != nil {
			return err
		}
	}
	l.resets = nil
	return nil
}

// abandon 在取锁失败时收拾这条连接：已经取到锁的先释放，然后复原设置并归还连接池；已经丢弃的连接已经关闭，
// 不需要收拾。
func (l *migrationLock) abandon(held bool) error {
	if l.discarded {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
	defer cancel()
	if held {
		if err := l.unlock(ctx); err != nil {
			l.discard()
			return err
		}
	}
	if err := l.reset(ctx); err != nil {
		l.discard()
		return err
	}
	// 驱动报告这条连接不可再用之后，database/sql 已经关闭它并且不让它回到连接池。
	if err := l.conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		return fmt.Errorf("归还持有迁移锁的连接失败: %w", err)
	}
	return nil
}

// acquirePostgres 是 PostgreSQL、openGauss、金仓上的取锁步骤，返回是否已经取到锁。
//
// 取锁之前设置等待上限：PostgreSQL 与金仓是 lock_timeout，openGauss 没有 lock_timeout，用 statement_timeout。
// 取锁语句只按它是否出错判断成败，不读取返回值。取到之后在同一条连接上查一次 pg_locks，确认这把锁的
// 持有者是本会话；然后把 application_name 设成调用方给的标识，把自己的空闲超时设成保活间隔的 3 倍。
// idle_session_timeout 从 PostgreSQL 14 起才有：参数不存在时不设置，并记一条日志。
//
// 取锁语句出错时先撤掉等待上限，再按取锁语句返回那一刻调用方的上下文归类：那一刻上下文已经结束时按调用方取消
// 归类，之后（撤掉等待上限期间）才结束的不改变归类；没有结束时，等待上限到点的错误按 ErrLockHeld 报告，撤掉等待
// 上限的报错与它并列返回。
func (l *migrationLock) acquirePostgres(ctx context.Context, pool *sql.DB, settings lockSettings) (bool, error) {
	var limit, undo string
	if l.kind == dialect.OpenGauss {
		limit = fmt.Sprintf("SET statement_timeout = %d", settings.wait.Milliseconds())
		undo = "RESET statement_timeout"
	} else {
		limit = fmt.Sprintf("SET lock_timeout = %d", settings.wait.Milliseconds())
		undo = "RESET lock_timeout"
	}
	if err := l.exec(ctx, limit); err != nil {
		return false, stepEnded(ctx, stepWaitLock, err)
	}
	rows, err := l.conn.QueryContext(ctx, fmt.Sprintf("SELECT pg_advisory_lock(%d)", pgAdvisoryKey))
	if err == nil {
		err = rows.Close()
	}
	if err != nil {
		// 取锁语句返回的那一刻调用方的上下文是否已经结束，决定这一步按谁归类。
		cause := ctx.Err()
		// 撤掉等待上限的报错与取锁语句的报错一起给出：调用方已经结束时写在按调用方取消归类的错误里；没有结束时，等待
		// 到期的错误（包装 ErrLockHeld）或者取锁失败的错误在前，撤掉等待上限的报错在后。
		var notes []string
		resetErr := l.restore(undo)
		if resetErr != nil {
			notes = []string{resetErr.Error()}
		}
		if ended := callerEndedAt(cause, stepWaitLock, err, notes...); ended != nil {
			return false, ended
		}
		failure := err
		switch {
		case dbstore.IsLockWaitTimeout(l.kind, err):
			failure = l.heldError(ctx, cause, pool, settings)
		case resetErr == nil:
			failure = fmt.Errorf("取迁移锁失败: %w", err)
		}
		if resetErr != nil {
			return false, errors.Join(failure, resetErr)
		}
		return false, failure
	}
	if err := l.exec(ctx, undo); err != nil {
		l.discard()
		return false, stepEnded(ctx, stepLockSettings, err)
	}
	var pid int64
	if err := l.conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		return true, stepError(ctx, "读取持有迁移锁的连接的会话号", err)
	}
	l.identity = fmt.Sprintf("键 %d，会话号 %d", pgAdvisoryKey, pid)

	var holders int
	err = l.conn.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid = %d AND objid = %d AND objsubid = 1 AND granted AND pid = pg_backend_pid()",
		pgAdvisoryKey>>32, pgAdvisoryKey&0xFFFFFFFF)).Scan(&holders)
	if err != nil || holders == 0 {
		if err == nil {
			err = errors.New("没有持有这把锁的行")
		}
		if ended := callerEnded(ctx, stepLockSettings, err); ended != nil {
			return true, ended
		}
		return true, fmt.Errorf("%w：%w", ErrLockPooler, err)
	}

	if err := l.exec(ctx, "SET application_name = '"+quoteName(settings.applicationName)+"'"); err != nil {
		return true, stepEnded(ctx, stepLockSettings, err)
	}
	// application_name 一经设置就登记它的复原语句：它是否复原不取决于下面有没有设置空闲超时。
	l.resets = append(l.resets, "RESET application_name")
	// session_timeout 与 client_idle_timeout 的单位是秒，idle_session_timeout 的单位是毫秒：取值一律带上单位。
	idleSeconds := int64(math.Ceil(settings.idle.Seconds()))
	var idleErr error
	switch l.kind {
	case dialect.OpenGauss:
		l.resets = append(l.resets, "RESET session_timeout")
		idleErr = l.exec(ctx, fmt.Sprintf("SET session_timeout = '%ds'", idleSeconds))
	case dialect.Kingbase:
		l.resets = append(l.resets, "RESET client_idle_timeout")
		idleErr = l.exec(ctx, fmt.Sprintf("SET client_idle_timeout = '%ds'", idleSeconds))
	default:
		var available int
		idleErr = l.conn.QueryRowContext(ctx, "SELECT count(*) FROM pg_settings WHERE name = 'idle_session_timeout'").Scan(&available)
		switch {
		case idleErr != nil:
		case available == 0:
			l.logf("这个 PostgreSQL 没有 idle_session_timeout 参数，持锁连接不设置空闲超时：持锁进程失联后迁移锁不会自动释放，保活仍然有效，需要由运维结束持锁会话")
		default:
			l.resets = append(l.resets, "RESET idle_session_timeout")
			idleErr = l.exec(ctx, fmt.Sprintf("SET idle_session_timeout = '%dms'", settings.idle.Milliseconds()))
		}
	}
	if idleErr != nil {
		return true, stepError(ctx, "设置持有迁移锁的连接的空闲超时", idleErr)
	}
	return true, nil
}

// acquireMySQL 是 MySQL 上的取锁步骤，返回是否已经取到锁。GET_LOCK 自带等待秒数：返回 1 表示取到，
// 0 表示等待到期，NULL 与其它取值都是错误。GET_LOCK 出错时先看调用方的上下文：上下文已经结束时按调用方取消归类。
// 调用方取消上下文不中断服务端的等待：留在服务端的 GET_LOCK 在取消之后自行结束，不耽误别的会话取锁。
func (l *migrationLock) acquireMySQL(ctx context.Context, pool *sql.DB, settings lockSettings, seconds int64) (bool, error) {
	var database sql.NullString
	if err := l.conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&database); err != nil {
		return false, stepError(ctx, "读取 MySQL 当前库名", err)
	}
	l.mysqlName = mysqlLockName(database.String)
	l.identity = "MySQL 锁名 " + l.mysqlName
	var got sql.NullInt64
	if err := l.conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", l.mysqlName, seconds).Scan(&got); err != nil {
		if ended := callerEnded(ctx, stepWaitLock, err); ended != nil {
			return false, ended
		}
		return false, fmt.Errorf("取迁移锁失败: %w", err)
	}
	switch {
	case !got.Valid:
		return false, fmt.Errorf("取迁移锁失败：GET_LOCK 返回了 NULL")
	case got.Int64 == 0:
		return false, l.heldError(ctx, ctx.Err(), pool, settings)
	case got.Int64 != 1:
		return false, fmt.Errorf("取迁移锁失败：GET_LOCK 返回了 %d", got.Int64)
	}
	var connID int64
	if err := l.conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&connID); err != nil {
		return true, stepError(ctx, "读取 MySQL 连接号", err)
	}
	l.identity += fmt.Sprintf("，连接号 %d", connID)
	l.resets = append(l.resets, "SET SESSION wait_timeout = DEFAULT")
	if err := l.exec(ctx, fmt.Sprintf("SET SESSION wait_timeout = %d", int64(math.Ceil(settings.idle.Seconds())))); err != nil {
		return true, stepError(ctx, "设置持有迁移锁的连接的空闲超时", err)
	}
	return true, nil
}

// acquireDameng 是达梦上的取锁步骤，返回是否已经取到锁。DBMS_LOCK.REQUEST 自带等待秒数：返回 0 表示取到，
// 1 表示等待到期，4 表示本会话已经持有这把锁，其它取值都是错误。调用方取消上下文不中断 DBMS_LOCK.REQUEST 的
// 等待：这条语句等到持锁的一方释放或者等待秒数到点才返回，返回时驱动报告这条连接不可再用；上下文已经结束时按
// 调用方取消归类。
func (l *migrationLock) acquireDameng(ctx context.Context, pool *sql.DB, settings lockSettings, seconds int64) (bool, error) {
	var schema string
	if err := l.conn.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL").Scan(&schema); err != nil {
		return false, stepError(ctx, "读取达梦当前模式名", err)
	}
	schema = strings.TrimSpace(schema)
	l.damengKey = damengLockKey(schema)
	var got int64
	if err := l.conn.QueryRowContext(ctx, "SELECT DBMS_LOCK.REQUEST(?, 6, ?) FROM DUAL", l.damengKey, seconds).Scan(&got); err != nil {
		if ended := callerEnded(ctx, stepWaitLock, err); ended != nil {
			return false, ended
		}
		return false, fmt.Errorf("取迁移锁失败: %w", err)
	}
	switch got {
	case 1:
		return false, l.heldError(ctx, ctx.Err(), pool, settings)
	case 4:
		l.discard()
		return false, fmt.Errorf("取迁移锁失败：本会话已经持有这把迁移锁（键 %d，模式 %s），这条连接已经关闭", l.damengKey, schema)
	case 0:
	default:
		return false, fmt.Errorf("取迁移锁失败：DBMS_LOCK.REQUEST 返回了 %d", got)
	}
	var sessionID string
	if err := l.conn.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV', 'SID') FROM DUAL").Scan(&sessionID); err != nil {
		return true, stepError(ctx, "读取达梦会话标识", err)
	}
	l.identity = fmt.Sprintf("达梦键 %d，模式 %s，会话标识 %s", l.damengKey, schema, sessionID)
	return true, nil
}

// heldError 给出等待到期时的错误，并尽量带出持锁会话。cause 是取锁语句返回那一刻调用方的上下文错误（那时还没有
// 结束时为 nil）：等待到期与调用方结束上下文同时发生时，那一刻上下文已经结束的按调用方取消归类。
func (l *migrationLock) heldError(ctx context.Context, cause error, pool *sql.DB, settings lockSettings) error {
	if ended := callerEndedAt(cause, stepWaitLock, nil); ended != nil {
		return ended
	}
	seconds := int64(math.Ceil(settings.wait.Seconds()))
	holder := l.describeHolder(ctx, pool)
	if holder == "" {
		return fmt.Errorf("%w，已等待 %d 秒", ErrLockHeld, seconds)
	}
	return fmt.Errorf("%w，已等待 %d 秒；持锁会话：%s", ErrLockHeld, seconds, holder)
}

// describeHolder 查出持有迁移锁的会话。PostgreSQL 系关联 pg_locks 与 pg_stat_activity，MySQL 用
// IS_USED_LOCK；达梦的咨询锁在数据字典里查不到，只给出到主节点日志里查找的提示。
func (l *migrationLock) describeHolder(ctx context.Context, pool *sql.DB) string {
	switch {
	case isPostgresFamily(l.kind):
		conn, err := pool.Conn(ctx)
		if err != nil {
			return fmt.Sprintf("查询失败（取出连接失败: %v）", err)
		}
		defer conn.Close()
		rows, err := conn.QueryContext(ctx,
			"SELECT a.pid, a.application_name, COALESCE(host(a.client_addr), ''), a.state FROM pg_locks l"+
				" JOIN pg_stat_activity a ON a.pid = l.pid"+
				" WHERE l.locktype = 'advisory' AND l.classid = $1 AND l.objid = $2 AND l.objsubid = 1 AND l.granted",
			pgAdvisoryKey>>32, pgAdvisoryKey&0xFFFFFFFF)
		if err != nil {
			return fmt.Sprintf("查询失败（%v）", err)
		}
		defer rows.Close()
		var holders []string
		for rows.Next() {
			var pid int64
			var name, client, state string
			if err := rows.Scan(&pid, &name, &client, &state); err != nil {
				return fmt.Sprintf("查询失败（%v）", err)
			}
			holders = append(holders, fmt.Sprintf("pid=%d application_name=%s client=%s state=%s", pid, name, client, state))
		}
		return strings.Join(holders, "；")
	case l.kind == dialect.MySQL:
		var connID sql.NullInt64
		if err := l.conn.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", l.mysqlName).Scan(&connID); err != nil {
			return fmt.Sprintf("查询失败（%v）", err)
		}
		if !connID.Valid {
			return ""
		}
		return fmt.Sprintf("连接号 %d", connID.Int64)
	}
	return "达梦的咨询锁在数据字典里查不到，到主节点的启动日志里查找「已取得迁移锁」；结束失联的副本时要结束它的全部数据库会话"
}

// keepAliveSQL 是持锁连接上的保活语句。
func (l *migrationLock) keepAliveSQL() string {
	if l.kind == dialect.Dameng {
		return "SELECT 1 FROM DUAL"
	}
	return "SELECT 1"
}

// startKeepAlive 启动保活：每 keepAlive 这么久在持锁连接上执行一次保活语句。保活语句出错时记下这个错误、
// 调用一次 onLost，然后停止保活。
func (l *migrationLock) startKeepAlive() {
	go func() {
		defer close(l.done)
		ticker := time.NewTicker(l.keepAlive)
		defer ticker.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), l.keepAlive)
			_, err := l.conn.ExecContext(ctx, l.keepAliveSQL())
			cancel()
			if err == nil {
				continue
			}
			l.mu.Lock()
			l.lostErr = err
			l.mu.Unlock()
			if l.onLost != nil {
				l.onLost(err)
			}
			return
		}
	}()
}

// lost 返回保活语句记录下的错误；保活没有出错时返回 nil。
func (l *migrationLock) lost() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lostErr
}

// unlock 执行释放语句并核对它的返回值。PostgreSQL 系释放成功为 true，锁不由本会话持有时为 false；MySQL
// 释放成功为 1，其余取值都不是成功；达梦释放成功为 0，锁不由本会话持有时为 4。
func (l *migrationLock) unlock(ctx context.Context) error {
	switch {
	case isPostgresFamily(l.kind):
		var released sql.NullBool
		err := l.conn.QueryRowContext(ctx, fmt.Sprintf("SELECT pg_advisory_unlock(%d)", pgAdvisoryKey)).Scan(&released)
		if err != nil {
			return fmt.Errorf("%w：释放语句出错: %v", ErrLockLost, err)
		}
		if !released.Valid || !released.Bool {
			return fmt.Errorf("%w：释放语句报告这把锁已经不由本会话持有", ErrLockLost)
		}
	case l.kind == dialect.MySQL:
		var released sql.NullInt64
		err := l.conn.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", l.mysqlName).Scan(&released)
		if err != nil {
			return fmt.Errorf("%w：释放语句出错: %v", ErrLockLost, err)
		}
		if !released.Valid || released.Int64 != 1 {
			return fmt.Errorf("%w：释放语句的返回值不是 1", ErrLockLost)
		}
	case l.kind == dialect.Dameng:
		var released int64
		err := l.conn.QueryRowContext(ctx, "SELECT DBMS_LOCK.RELEASE(?) FROM DUAL", l.damengKey).Scan(&released)
		if err != nil {
			return fmt.Errorf("%w：释放语句出错: %v", ErrLockLost, err)
		}
		if released != 0 {
			return fmt.Errorf("%w：释放语句的返回值是 %d", ErrLockLost, released)
		}
	}
	return nil
}

// Release 停止保活、释放迁移锁、复原持锁连接上的会话级设置，再把连接归还连接池。保活语句出过错、或者
// 释放语句的返回值不是「已释放」时，返回包装了 ErrLockLost 的错误并丢弃这条连接：锁在迁移期间已经丢失。
// 释放语句出错时同样丢弃这条连接，不让带着锁的连接回到连接池。
func (l *migrationLock) Release() error {
	close(l.stop)
	<-l.done
	ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
	defer cancel()
	if err := l.lost(); err != nil {
		l.discard()
		return fmt.Errorf("%w：保活语句出错：%v", ErrLockLost, err)
	}
	if err := l.unlock(ctx); err != nil {
		l.discard()
		return err
	}
	if err := l.reset(ctx); err != nil {
		l.discard()
		return err
	}
	if err := l.conn.Close(); err != nil {
		return fmt.Errorf("归还持有迁移锁的连接失败: %w", err)
	}
	return nil
}
