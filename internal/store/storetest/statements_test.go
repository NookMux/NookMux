package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	gormlogger "gorm.io/gorm/logger"
)

// spyLogger 记下转交给它的日志调用，代替句柄原来的日志器。
type spyLogger struct {
	gormlogger.Interface
	traces int
	infos  int
}

func (s *spyLogger) Trace(context.Context, time.Time, func() (string, int64), error) {
	s.traces++
}

func (s *spyLogger) Info(context.Context, string, ...interface{}) {
	s.infos++
}

// explained 是记录器的 fc 参数：返回语句文本与影响行数。
func explained(sql string) func() (string, int64) {
	return func() (string, int64) { return sql, 1 }
}

// TestStatementRecorderRecordsEveryStatement 记录器不看日志级别：Trace 收到的每条语句都记下并规整成一行，
// 出错的语句同样记下；日志级别调用返回记录器自身，日志原样转给原来的日志器。
func TestStatementRecorderRecordsEveryStatement(t *testing.T) {
	previous := &spyLogger{}
	collector := &statementCollector{}
	recorder := &statementRecorder{Interface: previous, collector: collector}

	for level := gormlogger.Silent; level <= gormlogger.Info; level++ {
		if got := recorder.LogMode(level); got != recorder {
			t.Fatalf("LogMode(%d) 返回了 %T, want 记录器自身", level, got)
		}
	}
	begin := time.Now()
	recorder.Trace(context.Background(), begin, explained("SELECT  ?,\n   1"), nil)
	recorder.Trace(context.Background(), begin, explained("UPDATE t\n SET a = 2 WHERE id = 1"), errors.New("注入的错误"))
	recorder.Trace(context.Background(), begin, func() (string, int64) { return "", 0 }, nil)
	recorder.Info(context.Background(), "info %d", 1)

	if want := []string{"SELECT ?, 1", "UPDATE t SET a = 2 WHERE id = 1"}; !slices.Equal(collector.statements(), want) {
		t.Fatalf("收集到的语句 = %q, want %q", collector.statements(), want)
	}
	if previous.traces != 3 || previous.infos != 1 {
		t.Errorf("转给原来的日志器的调用：Trace %d 次、Info %d 次, want 3 次、1 次", previous.traces, previous.infos)
	}
}

// TestStatementCollectorSeparatesRecorders statements 返回全部记录器的语句并按先后排列，自检查询不在其中；
// hasMarker 只看指定记录器记下的语句。
func TestStatementCollectorSeparatesRecorders(t *testing.T) {
	collector := &statementCollector{}
	main := &statementRecorder{collector: collector}
	log := &statementRecorder{collector: collector}
	collector.add(main, "SELECT 1")
	collector.add(log, "SELECT 2")
	collector.add(main, "SELECT 'nookmux_storetest_recorder_check_7'")
	collector.add(log, "SELECT 3")

	if want := []string{"SELECT 1", "SELECT 2", "SELECT 3"}; !slices.Equal(collector.statements(), want) {
		t.Fatalf("statements() = %q, want %q", collector.statements(), want)
	}
	if !collector.hasMarker(main, "nookmux_storetest_recorder_check_7") {
		t.Error("主库记录器记下了自检查询，hasMarker 却返回 false")
	}
	if collector.hasMarker(log, "nookmux_storetest_recorder_check_7") {
		t.Error("自检查询不是日志库记录器记下的，hasMarker 却返回 true")
	}
	if collector.hasMarker(log, "nookmux_storetest_recorder_check_8") {
		t.Error("日志库记录器没有记下含这个标记的语句，hasMarker 却返回 true")
	}
}

// TestNormalizeStatement 规整后的语句占一行：去掉首尾空白，内部的换行、制表符与连续空白折成一个空格。
func TestNormalizeStatement(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want string
	}{
		{"没有多余空白", "SELECT 1", "SELECT 1"},
		{"首尾空白", "  SELECT 1 \n", "SELECT 1"},
		{"换行与缩进", "SELECT a,\n       b\n  FROM t", "SELECT a, b FROM t"},
		{"制表符与连续空格", "SELECT\t\t a   FROM    t", "SELECT a FROM t"},
		{"语句内部的空行", "SELECT a\n\nFROM t", "SELECT a FROM t"},
		{"不换行的空白符", "SELECT\u00a0a\u3000FROM t", "SELECT a FROM t"},
	}
	for _, tt := range tests {
		if got := normalizeStatement(tt.sql); got != tt.want {
			t.Errorf("%s: normalizeStatement(%q) = %q, want %q", tt.name, tt.sql, got, tt.want)
		}
	}
}

// TestOpenHandlesListsOpenHandlesOnce 已打开的主库与日志库句柄都列出，同一个句柄只列一次，未打开的不列。
func TestOpenHandlesListsOpenHandlesOnce(t *testing.T) {
	main, logHandle := &dbstore.Handle{}, &dbstore.Handle{}
	previousMain, previousLog := dbstore.DB, dbstore.LOG_DB
	t.Cleanup(func() { dbstore.DB, dbstore.LOG_DB = previousMain, previousLog })

	tests := []struct {
		name            string
		main, logHandle *dbstore.Handle
		want            []string
	}{
		{"都没有打开", nil, nil, nil},
		{"只有主库", main, nil, []string{"主库"}},
		{"日志库与主库是同一个句柄", main, main, []string{"主库"}},
		{"日志库与主库各是一个句柄", main, logHandle, []string{"主库", "日志库"}},
	}
	for _, tt := range tests {
		dbstore.DB, dbstore.LOG_DB = tt.main, tt.logHandle
		var got []string
		for _, named := range openHandles() {
			got = append(got, named.name)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: openHandles() = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestCollectStatementsNeedsOpenHandle 主库与日志库句柄都没有打开时收集失败，fn 不执行。
func TestCollectStatementsNeedsOpenHandle(t *testing.T) {
	previousMain, previousLog := dbstore.DB, dbstore.LOG_DB
	dbstore.DB, dbstore.LOG_DB = nil, nil
	t.Cleanup(func() { dbstore.DB, dbstore.LOG_DB = previousMain, previousLog })

	called := false
	statements, err := collectStatements(func() { called = true })
	if !errors.Is(err, errNoHandle) {
		t.Fatalf("collectStatements 的错误 = %v, want 包含 errNoHandle", err)
	}
	if statements != nil || called {
		t.Errorf("collectStatements 返回 %q、fn 被调用 = %v, want nil、false", statements, called)
	}
}
