package testsupport

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// FaultError 是故障注入让语句失败时返回的错误。
var FaultError = errors.New("注入的数据库错误")

// freshInstallTestDBTracks 是测试库全新安装时执行的轨道：日志库与主库在同一个库上，主库轨道在前。
var freshInstallTestDBTracks = []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}

// openTestSQLite 按生产方式打开库文件 path 上的 SQLite 库，返回它的 GORM 连接：连接参数由 dbstore.Open 补齐，
// 与生产一致——取锁时忙等，事务在 BEGIN 时就取写锁，并发的事务依次执行而不报 database is locked；日志沿用
// GORM 的默认设置，不写进系统日志的输出端。
func openTestSQLite(t testing.TB, path string) *gorm.DB {
	t.Helper()

	handle, err := dbstore.Open(dialect.SQLite, path)
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	return handle.DB.Session(&gorm.Session{Logger: gormlogger.Default})
}

// freshInstallTestDB 让空的 SQLite 库 db 走一次全新安装（dbmigrate.InstallFresh，主库轨道与日志库轨道都执行），
// 返回它的句柄：库里的表由内嵌的版本 1 脚本建出，与生产上全新安装出 SQLite 库时执行的是同一组脚本，另有记录
// 已应用版本的系统表 schema_migrations。需要真实模型结构的测试都经它建库，不按模型清单各自 AutoMigrate。
func freshInstallTestDB(t testing.TB, db *gorm.DB) *dbstore.Handle {
	t.Helper()

	handle := dbstore.NewHandle(db, dialect.SQLite)
	if err := dbmigrate.InstallFresh(context.Background(), handle, dbmigrate.FreshInstallOptions{Tracks: freshInstallTestDBTracks}); err != nil {
		t.Fatalf("全新安装 SQLite 测试库失败: %v", err)
	}
	return handle
}

// OpenTestDB 用临时文件上的 SQLite 库替换主库与日志库句柄（两者是同一个句柄，与日志库未单独配置时
// 的生产状态一致），库里的表由全新安装建出（见 freshInstallTestDB）。
// 替换句柄前排空后台任务，之前用例留下的后台协程不会再用到被替换下去的句柄；
// 测试结束时排空后台任务、关闭连接，并复原各句柄。
func OpenTestDB(t testing.TB) {
	t.Helper()

	runtime.WaitRelayTasks()
	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	db := openTestSQLite(t, filepath.Join(t.TempDir(), "test.db"))
	// 日志库没有单独配置时，生产里的两个句柄是同一个指针。
	handle := freshInstallTestDB(t, db)
	dbstore.DB, dbstore.LOG_DB = handle, handle
	disableCache(t)

	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
	})
}

// StatementMatcher 判断一条语句是否属于故障注入的目标。
type StatementMatcher func(*gorm.DB) bool

// FaultOption 调整一次故障注入或读取后回调的作用范围。
type FaultOption func(*faultScope)

// faultScope 是一次故障注入或读取后回调的作用范围。
type faultScope struct {
	// includeDryRun 为 true 时，作为子查询被拼进其它语句的空跑（DryRun）同样在作用范围内。
	includeDryRun bool
}

// IncludingDryRun 让注入或回调也作用于作为子查询被拼进其它语句的空跑（DryRun）。子查询被注入命中
// 后拼不出 SQL，外层语句里对应的位置是空的：按子查询筛选的行查不出来，不容许空列表的库上外层
// 语句以语法错误失败。
func IncludingDryRun() FaultOption {
	return func(scope *faultScope) { scope.includeDryRun = true }
}

// inScope 报告 tx 是否落在 scope 的作用范围内。GORM 把子查询拼进外层语句时，让子查询以空跑
// （DryRun）走同一套查询回调生成 SQL：空跑出来的语句并不执行，默认不在作用范围内——让它失败
// 只会让外层语句拼出空的括号，以语法错误失败，而不是得到注入的结果；它也不该占用按次计数的
// 判定（NthReadOf、ReadsFrom）里的一次。确实要作用于子查询时用 IncludingDryRun。
func (scope *faultScope) inScope(tx *gorm.DB) bool {
	return scope.includeDryRun || !tx.DryRun
}

var faultSequence atomic.Int64

// callbackSlot 是某一类语句（读取、更新、创建）的回调挂载点。
type callbackSlot struct {
	add    func(name string, fn func(*gorm.DB)) error
	remove func(name string) error
}

// injectFault 让 match 命中的语句在执行前即以 FaultError 失败，返回的函数撤销注入。
// 注册前先排空此前的后台任务，它们的语句不会被误伤。
func injectFault(t testing.TB, slot callbackSlot, match StatementMatcher, opts ...FaultOption) (stop func()) {
	t.Helper()

	scope := newFaultScope(opts)
	runtime.WaitRelayTasks()
	name := fmt.Sprintf("testsupport:fault_%d", faultSequence.Add(1))
	if err := slot.add(name, func(tx *gorm.DB) {
		if scope.inScope(tx) && match(tx) {
			_ = tx.AddError(FaultError)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// newFaultScope 按 opts 给出故障注入或读取后回调的作用范围。
func newFaultScope(opts []FaultOption) *faultScope {
	scope := &faultScope{}
	for _, opt := range opts {
		opt(scope)
	}
	return scope
}

// FailReads 让 match 命中的读取语句失败，写入语句不受影响。Find、First、Count 走
// 查询回调，Scan 走行查询回调，两处一并挂载、共用同一个 match。
func FailReads(t testing.TB, match StatementMatcher, opts ...FaultOption) (stop func()) {
	t.Helper()

	queries := dbstore.DB.Callback().Query()
	stopQueries := injectFault(t, callbackSlot{
		add:    queries.Before("gorm:query").Register,
		remove: queries.Remove,
	}, match, opts...)
	rows := dbstore.DB.Callback().Row()
	stopRows := injectFault(t, callbackSlot{
		add:    rows.Before("gorm:row").Register,
		remove: rows.Remove,
	}, match, opts...)
	return func() {
		stopQueries()
		stopRows()
	}
}

// FailUpdates 让 match 命中的更新语句失败，其余语句不受影响。
func FailUpdates(t testing.TB, match StatementMatcher, opts ...FaultOption) (stop func()) {
	t.Helper()

	updates := dbstore.DB.Callback().Update()
	return injectFault(t, callbackSlot{
		add:    updates.Before("gorm:update").Register,
		remove: updates.Remove,
	}, match, opts...)
}

// FailCreates 让 match 命中的创建语句失败，其余语句不受影响。
func FailCreates(t testing.TB, match StatementMatcher, opts ...FaultOption) (stop func()) {
	t.Helper()

	creates := dbstore.DB.Callback().Create()
	return injectFault(t, callbackSlot{
		add:    creates.Before("gorm:create").Register,
		remove: creates.Remove,
	}, match, opts...)
}

// FailDeletes 让 match 命中的删除语句失败，其余语句不受影响。
func FailDeletes(t testing.TB, match StatementMatcher, opts ...FaultOption) (stop func()) {
	t.Helper()

	deletes := dbstore.DB.Callback().Delete()
	return injectFault(t, callbackSlot{
		add:    deletes.Before("gorm:delete").Register,
		remove: deletes.Remove,
	}, match, opts...)
}

// TableOf 返回作用于 table 的语句的判定。
func TableOf(table string) StatementMatcher {
	return func(tx *gorm.DB) bool {
		return tx.Statement.Table == table
	}
}

// NthReadOf 返回对 table 的第 nth 次读取（从 1 计）的判定。
func NthReadOf(table string, nth int) StatementMatcher {
	var seen atomic.Int64
	return func(tx *gorm.DB) bool {
		if tx.Statement.Table != table {
			return false
		}
		return seen.Add(1) == int64(nth)
	}
}

// ReadsFrom 返回对 table 的第 from 次及之后读取（从 1 计）的判定。
func ReadsFrom(table string, from int) StatementMatcher {
	var seen atomic.Int64
	return func(tx *gorm.DB) bool {
		if tx.Statement.Table != table {
			return false
		}
		return seen.Add(1) >= int64(from)
	}
}

// CountOf 返回对 table 做 count(*) 的读取的判定。
func CountOf(table string) StatementMatcher {
	return func(tx *gorm.DB) bool {
		_, isCount := tx.Statement.Dest.(*int64)
		return isCount && tx.Statement.Table == table
	}
}
