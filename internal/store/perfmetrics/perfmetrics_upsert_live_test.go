package perfmetricsstore_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	perfmetricsstore "github.com/NookMux/NookMux/internal/store/perfmetrics"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// transactionStatement 是 perf_metrics 表上、事务里的一条语句：种类（查询、累加、插入）、所在的
// 连接池，以及它是否出错。
type transactionStatement struct {
	kind   string
	pool   any
	failed bool
}

// transactionStatementLog 按执行顺序记录 perf_metrics 表上事务里的语句。
type transactionStatementLog struct {
	mu         sync.Mutex
	statements []transactionStatement
}

// take 返回到目前为止记录到的语句，并清空记录。
func (l *transactionStatementLog) take() []transactionStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	statements := l.statements
	l.statements = nil
	return statements
}

// kinds 返回 statements 各条语句的种类。
func kinds(statements []transactionStatement) []string {
	result := make([]string, 0, len(statements))
	for _, statement := range statements {
		result = append(result, statement.kind)
	}
	return result
}

// recordPerfTransactions 在主库上记录 perf_metrics 表上处于事务里的查询、累加与插入语句：同一
// 事务里的语句共用同一个连接池（*sql.Tx）。事务之外的语句不记录。
func recordPerfTransactions(t *testing.T) *transactionStatementLog {
	t.Helper()

	log := &transactionStatementLog{}
	record := func(kind string) func(tx *gorm.DB) {
		return func(tx *gorm.DB) {
			if _, inTransaction := tx.Statement.ConnPool.(*sql.Tx); !inTransaction || tx.Statement.Table != "perf_metrics" {
				return
			}
			log.mu.Lock()
			defer log.mu.Unlock()
			log.statements = append(log.statements, transactionStatement{kind: kind, pool: tx.Statement.ConnPool, failed: tx.Error != nil})
		}
	}
	const callback = "live_test:record_perf_transactions"
	for _, registration := range []struct {
		kind string
		add  func(name string, fn func(*gorm.DB)) error
	}{
		{"query", dbstore.DB.Callback().Query().After("gorm:query").Register},
		{"update", dbstore.DB.Callback().Update().After("gorm:update").Register},
		{"create", dbstore.DB.Callback().Create().After("gorm:create").Register},
	} {
		require.NoError(t, registration.add(callback+":"+registration.kind, record(registration.kind)))
	}
	return log
}

// writeOnOwnConnection 在主库连接池的另一条连接上执行一条不改动任何行的写语句：它要拿到数据库
// 的写锁才会执行。
func writeOnOwnConnection() error {
	sqlDB, err := dbstore.DB.SQLDB()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.ExecContext(ctx, "UPDATE perf_metrics SET request_count = request_count + 1 WHERE id = -1")
	return err
}

// TestLivePerfMetricsFlushHoldsWriteLockFromFirstStatement SQLite 上的一轮落库从第一条语句起持有
// 写锁：落库事务查完桶行、还没有写入的时候，另一个连接上的写语句要等这一轮结束才执行完毕。
// 只在 SQLite 上测量，其余数据库按行加锁，不排斥其它连接上的写入。
func TestLivePerfMetricsFlushHoldsWriteLockFromFirstStatement(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindSQLite {
		t.Skip("只测量 SQLite 上的写锁")
	}
	bootPerfMetricsStore(t)

	// 另一条连接上的写语句在 writeFinished 关闭时结束，结果写在 writeErr 里。
	writeFinished := make(chan struct{})
	var writeErr error
	const pause = "live_test:pause_after_perf_metrics_query"
	paused := false
	require.NoError(t, dbstore.DB.Callback().Query().After("gorm:query").Register(pause, func(tx *gorm.DB) {
		if paused || tx.Error != nil || tx.Statement.Table != "perf_metrics" {
			return
		}
		paused = true
		go func() {
			defer close(writeFinished)
			writeErr = writeOnOwnConnection()
		}()
		select {
		case <-writeFinished:
			t.Error("落库事务还没写入时，另一条连接上的写语句没有等待就执行完了")
		case <-time.After(500 * time.Millisecond):
		}
	}))
	t.Cleanup(func() { require.NoError(t, dbstore.DB.Callback().Query().Remove(pause)) })

	const model = "live-write-lock"
	perfmetricsstore.Record(model, "live", time.Unix(concurrentBucket, 0), perfmetricsstore.Sample{Success: true})
	perfmetricsstore.FlushPerfMetrics()

	select {
	case <-writeFinished:
	case <-time.After(30 * time.Second):
		t.Fatal("落库结束之后，另一条连接上的写语句仍没有执行完")
	}
	if writeErr != nil {
		t.Fatalf("落库结束之后另一条连接上的写语句失败: %v", writeErr)
	}
	if !paused {
		t.Fatal("落库没有经过查询桶行这一步")
	}
	buckets, err := perfmetricsstore.GetPerfMetricBuckets(model, []string{"live"}, concurrentBucket, concurrentBucket)
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	assert.Equal(t, int64(1), buckets[0].RequestCount)
}

// TestLivePerfMetricsFlushRestartsOutsideTransactionAfterInsertConflict 落库事务查到桶行不存在
// 之后、插入之前，另一个连接插入了同一个桶并提交：本次插入撞上唯一键，这一轮的事务回滚，
// 在事务之外另起一轮，查到桶行后累加上去。落库成功，没有系统错误日志。
func TestLivePerfMetricsFlushRestartsOutsideTransactionAfterInsertConflict(t *testing.T) {
	if storetest.Current(t).Kind == storetest.KindSQLite {
		t.Skip("SQLite 的事务从第一条语句起持有写锁，落库事务提交之前另一个连接插不进同一个桶")
	}
	bootPerfMetricsStore(t)
	sysErrors := captureSysErrors(t)
	log := recordPerfTransactions(t)

	const model = "live-insert-conflict"
	// 落库事务里的第一次查询读完之后，经连接池的另一条连接插入同一个桶并提交。
	const hook = "live_test:insert_competing_bucket"
	inserted := false
	require.NoError(t, dbstore.DB.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if inserted || tx.Error != nil || tx.Statement.Table != "perf_metrics" {
			return
		}
		inserted = true
		err := dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).Create(map[string]any{
			"model_name": model, "group": "live", "bucket_start": concurrentBucket, "request_count": 3,
		}).Error
		if err != nil {
			_ = tx.AddError(err)
		}
	}))
	t.Cleanup(func() { require.NoError(t, dbstore.DB.Callback().Query().Remove(hook)) })

	perfmetricsstore.Record(model, "live", time.Unix(concurrentBucket, 0), perfmetricsstore.Sample{Success: true, LatencyMs: 10})
	perfmetricsstore.FlushPerfMetrics()

	buckets, err := perfmetricsstore.GetPerfMetricBuckets(model, []string{"live"}, concurrentBucket, concurrentBucket)
	require.NoError(t, err)
	require.Len(t, buckets, 1, "同一个桶只能有一行")
	assert.Equal(t, int64(4), buckets[0].RequestCount, "另一个连接插入的 3 次请求与本次落库的 1 次请求都累加在这一行上")
	assert.Equal(t, int64(1), buckets[0].SuccessCount)
	assert.Equal(t, int64(10), buckets[0].TotalLatencyMs)
	assert.Empty(t, sysErrors.text(), "落库过程中不应有失败")

	statements := log.take()
	assert.Equal(t, []string{"query", "create", "query", "update"}, kinds(statements), "第一轮查询后插入，第二轮查询后累加")
	if len(statements) != 4 {
		t.Fatal("落库没有经过两轮、每轮两条语句")
	}
	if !statements[1].failed {
		t.Error("第一轮的插入没有出错, want 撞上唯一键")
	}
	if statements[0].pool != statements[1].pool {
		t.Error("第一轮的查询与插入不在同一个事务里")
	}
	if statements[1].pool == statements[2].pool {
		t.Error("撞上唯一键后的重试没有另起一个事务")
	}
	if statements[2].pool != statements[3].pool {
		t.Error("第二轮的查询与累加不在同一个事务里")
	}
}
