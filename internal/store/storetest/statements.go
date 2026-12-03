package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	gormlogger "gorm.io/gorm/logger"
)

// RecordStatements 在 fn 执行期间收集主库与日志库句柄（dbstore.DB、dbstore.LOG_DB）发出的每一条
// 语句，按发出的先后返回。
//
// 语句文本取自 GORM 日志器的 Trace：绑定参数按句柄方言的规则内联进语句，与日志器打印的语句相同；
// 每条语句规整成一行，内部的换行与连续空白折成一个空格。经连接池直接发出、不经过 GORM 的语句不在
// 收集范围内。
//
// 收集期间两个句柄上的日志器换成记录器，fn 返回后复原。记录器把收到的日志原样转给句柄原来的日志器，
// 收集本身与原日志器的级别、输出位置无关。
//
// 正向自检：fn 返回后，经当时的主库、日志库句柄各发一条带唯一标记的查询，标记必须出现在收集结果里，
// 否则判测试失败——fn 返回时句柄已经不是收集开始时的那一个，或它的日志器已被换掉，fn 发出的语句可能
// 没有全部收集到，收集结果不能使用。自检发现的是 fn 返回时仍未复原的替换；fn 期间换掉又复原的情况
// 发现不了。自检发出的查询不进返回值。
func RecordStatements(t testing.TB, fn func()) []string {
	t.Helper()
	statements, err := collectStatements(fn)
	if err != nil {
		t.Fatalf("storetest: 收集语句失败: %v", err)
	}
	return statements
}

// recorderMarkerPrefix 是自检查询里标记的前缀，后面接进程内的序号。
const recorderMarkerPrefix = "nookmux_storetest_recorder_check_"

// recorderMarkerSeq 给每次收集分配一个进程内不重复的标记。
var recorderMarkerSeq atomic.Int64

// errNoHandle 表示主库与日志库句柄都没有打开。
var errNoHandle = errors.New("主库与日志库句柄都没有打开")

// errRecorderCheck 表示记录器的正向自检没有通过：收集到的语句不完整。
var errRecorderCheck = errors.New("记录器自检失败")

// namedHandle 是一个已打开的句柄和它在错误信息里的称呼。
type namedHandle struct {
	handle *dbstore.Handle
	name   string
}

// openHandles 列出此刻已打开的主库与日志库句柄，两者是同一个句柄时只列一次。
func openHandles() []namedHandle {
	var handles []namedHandle
	if dbstore.DB != nil {
		handles = append(handles, namedHandle{handle: dbstore.DB, name: "主库"})
	}
	if dbstore.LOG_DB != nil && dbstore.LOG_DB != dbstore.DB {
		handles = append(handles, namedHandle{handle: dbstore.LOG_DB, name: "日志库"})
	}
	return handles
}

// collectStatements 是 RecordStatements 的主体，自检不过时返回错误。
func collectStatements(fn func()) ([]string, error) {
	handles := openHandles()
	if len(handles) == 0 {
		return nil, fmt.Errorf("%w，没有可以收集语句的句柄：先调用 Boot，再走 dbmigrate.InitDB / dbmigrate.InitLogDB", errNoHandle)
	}

	// 记录器挂在句柄共享的配置上，句柄此后派生出的每一条语句都经过它；收集结束后换回原来的日志器。
	collector := &statementCollector{}
	for _, named := range handles {
		previous := named.handle.Logger
		named.handle.Logger = &statementRecorder{Interface: previous, collector: collector}
		defer func() { named.handle.Logger = previous }()
	}

	fn()

	marker := fmt.Sprintf("%s%d", recorderMarkerPrefix, recorderMarkerSeq.Add(1))
	current := openHandles()
	if len(current) == 0 {
		return nil, fmt.Errorf("%w：两个句柄在收集期间都被关闭，自检无法进行", errNoHandle)
	}
	for _, named := range current {
		var value string
		if err := named.handle.Raw("SELECT ?", marker).Scan(&value).Error; err != nil {
			return nil, fmt.Errorf("记录器自检的查询经%s句柄执行失败: %w", named.name, err)
		}
		recorder, attached := named.handle.Logger.(*statementRecorder)
		if !attached || recorder.collector != collector || !collector.hasMarker(recorder, marker) {
			return nil, fmt.Errorf("%w：经%s句柄发出的标记查询没有进入收集结果。这个句柄在收集期间被换成了新打开的连接，或者它的日志器被换掉了，收集到的语句不完整", errRecorderCheck, named.name)
		}
	}
	return collector.statements(), nil
}

// statementCollector 汇总一次收集里各个记录器收到的语句，按收到的先后排列。
type statementCollector struct {
	mu       sync.Mutex
	recorded []recordedStatement
}

// recordedStatement 是一条已经规整成单行的语句和记下它的记录器。
type recordedStatement struct {
	text     string
	recorder *statementRecorder
}

// add 记下 recorder 收到的一条语句。
func (c *statementCollector) add(recorder *statementRecorder, sql string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recorded = append(c.recorded, recordedStatement{text: normalizeStatement(sql), recorder: recorder})
}

// hasMarker 报告 recorder 记下的语句里是否有含 marker 的。
func (c *statementCollector) hasMarker(recorder *statementRecorder, marker string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, recorded := range c.recorded {
		if recorded.recorder == recorder && strings.Contains(recorded.text, marker) {
			return true
		}
	}
	return false
}

// statements 返回收集到的全部语句，记录器自检发出的查询不在其中。
func (c *statementCollector) statements() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var statements []string
	for _, recorded := range c.recorded {
		if !isRecorderCheck(recorded.text) {
			statements = append(statements, recorded.text)
		}
	}
	return statements
}

// isRecorderCheck 判断一条语句是不是记录器的自检查询。
func isRecorderCheck(statement string) bool {
	return strings.Contains(statement, recorderMarkerPrefix)
}

// statementRecorder 是收集期间挂在句柄上的日志器：Trace 收到的每条语句交给 collector，收到的日志
// 原样转给句柄原来的日志器（内嵌的 Interface）。LogMode 返回记录器自身，句柄在收集期间派生出的会话
// （例如 Debug）仍然带着记录器。
type statementRecorder struct {
	gormlogger.Interface
	collector *statementCollector
}

// LogMode 返回记录器自身：记录器不受日志级别影响，每一条语句都记。
func (r *statementRecorder) LogMode(gormlogger.LogLevel) gormlogger.Interface {
	return r
}

// Trace 记下语句文本，再把这次追踪原样转给原来的日志器。
func (r *statementRecorder) Trace(ctx context.Context, begin time.Time, fc func() (sql string, rowsAffected int64), err error) {
	if sql, _ := fc(); sql != "" {
		r.collector.add(r, sql)
	}
	r.Interface.Trace(ctx, begin, fc, err)
}

// normalizeStatement 把一条语句规整成一行：去掉首尾空白，内部的换行与连续空白折成一个空格。
func normalizeStatement(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}
