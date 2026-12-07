package perfmetricsstore

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// openPerfMetricsTestDB 用临时文件上的 SQLite 库替换主库句柄，只建 perf_metrics 表；测试结束时
// 关闭连接并复原句柄。
func openPerfMetricsTestDB(t *testing.T) *dbstore.Handle {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "perf_metrics.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := db.AutoMigrate(&PerfMetric{}); err != nil {
		t.Fatalf("建 perf_metrics 表失败: %v", err)
	}
	previous := dbstore.DB
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = previous
	})
	return dbstore.DB
}

// perfStatement 是 perf_metrics 表上、事务里的一条语句：种类（查询、累加、插入）、所在的连接池，
// 以及它是否出错。
type perfStatement struct {
	kind   string
	pool   any
	failed bool
}

// perfStatementLog 按执行顺序记录 perf_metrics 表上事务里的语句。
type perfStatementLog struct {
	mu         sync.Mutex
	statements []perfStatement
}

// take 返回到目前为止记录到的语句，并清空记录。
func (l *perfStatementLog) take() []perfStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	statements := l.statements
	l.statements = nil
	return statements
}

// recordPerfStatements 在 handle 上记录 perf_metrics 表上处于事务里的查询、累加与插入语句：同一
// 事务里的语句共用同一个连接池（*sql.Tx）。事务之外的语句不记录。
func recordPerfStatements(t *testing.T, handle *dbstore.Handle) *perfStatementLog {
	t.Helper()

	log := &perfStatementLog{}
	record := func(kind string) func(tx *gorm.DB) {
		return func(tx *gorm.DB) {
			if _, inTransaction := tx.Statement.ConnPool.(*sql.Tx); !inTransaction || tx.Statement.Table != perfMetricsTable {
				return
			}
			log.mu.Lock()
			defer log.mu.Unlock()
			log.statements = append(log.statements, perfStatement{kind: kind, pool: tx.Statement.ConnPool, failed: tx.Error != nil})
		}
	}
	const callback = "test:record_perf_statements"
	for _, registration := range []struct {
		kind string
		add  func(name string, fn func(*gorm.DB)) error
	}{
		{"query", handle.Callback().Query().After("gorm:query").Register},
		{"update", handle.Callback().Update().After("gorm:update").Register},
		{"create", handle.Callback().Create().After("gorm:create").Register},
	} {
		if err := registration.add(callback+":"+registration.kind, record(registration.kind)); err != nil {
			t.Fatalf("注册 %s 语句记录回调失败: %v", registration.kind, err)
		}
	}
	return log
}

// assertKinds 断言 statements 依次是 kinds 列出的语句。
func assertKinds(t *testing.T, statements []perfStatement, kinds ...string) {
	t.Helper()

	if len(statements) != len(kinds) {
		t.Fatalf("事务里的语句 = %v, want %v 种语句 %v", describeStatements(statements), len(kinds), kinds)
	}
	for i, kind := range kinds {
		if statements[i].kind != kind {
			t.Fatalf("事务里的语句 = %v, want 依次是 %v", describeStatements(statements), kinds)
		}
	}
}

// describeStatements 把记录到的语句写成「种类（是否出错）」的列表。
func describeStatements(statements []perfStatement) []string {
	described := make([]string, 0, len(statements))
	for _, statement := range statements {
		described = append(described, statement.kind+map[bool]string{true: "（出错）", false: ""}[statement.failed])
	}
	return described
}

// loadPerfBucket 读回 k 所指的指标桶行。
func loadPerfBucket(t *testing.T, k bucketKey) BucketAgg {
	t.Helper()

	var rows []BucketAgg
	if err := dbstore.DB.Table(perfMetricsTable).
		Where(dbstore.Expr("? = ? AND ? = ? AND ? = ?", clause.Column{Name: "model_name"}, k.model, clause.Column{Name: "group"}, k.group,
			clause.Column{Name: "bucket_start"}, k.bucketStart)).
		Find(&rows).Error; err != nil {
		t.Fatalf("读回指标桶失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("指标桶 (model=%s group=%s bucket=%d) 有 %d 行, want 1 行", k.model, k.group, k.bucketStart, len(rows))
	}
	return rows[0]
}

// TestUpsertPerfMetricWritesEachRoundInOneTransaction 一桶计数的一轮落库在一个事务里完成：先查
// 桶行在不在，桶行不存在就插入，桶行已存在就累加，同一轮的两条语句在同一个事务里；桶行里
// 存的是各轮计数之和。
func TestUpsertPerfMetricWritesEachRoundInOneTransaction(t *testing.T) {
	handle := openPerfMetricsTestDB(t)
	log := recordPerfStatements(t, handle)
	k := bucketKey{model: "tx-model", group: "default", bucketStart: 100}

	if err := upsertPerfMetric(k, bucketCounters{requestCount: 2, successCount: 1, totalLatencyMs: 20, outputTokens: 7}); err != nil {
		t.Fatalf("桶行不存在时落库失败: %v", err)
	}
	statements := log.take()
	assertKinds(t, statements, "query", "create")
	if statements[0].pool != statements[1].pool || statements[0].failed || statements[1].failed {
		t.Fatalf("桶行不存在时的语句 = %v（连接池 %p、%p）, want 同一个事务里的一条查询与一条插入", describeStatements(statements), statements[0].pool, statements[1].pool)
	}
	if bucket := loadPerfBucket(t, k); bucket.RequestCount != 2 || bucket.SuccessCount != 1 || bucket.TotalLatencyMs != 20 || bucket.OutputTokens != 7 {
		t.Errorf("插入之后的指标桶 = %+v, want 请求数 2、成功数 1、延迟 20、输出 token 7", bucket)
	}

	if err := upsertPerfMetric(k, bucketCounters{requestCount: 3, successCount: 3, totalLatencyMs: 30}); err != nil {
		t.Fatalf("桶行已存在时落库失败: %v", err)
	}
	statements = log.take()
	assertKinds(t, statements, "query", "update")
	if statements[0].pool != statements[1].pool || statements[0].failed || statements[1].failed {
		t.Fatalf("桶行已存在时的语句 = %v（连接池 %p、%p）, want 同一个事务里的一条查询与一条累加", describeStatements(statements), statements[0].pool, statements[1].pool)
	}
	if bucket := loadPerfBucket(t, k); bucket.RequestCount != 5 || bucket.SuccessCount != 4 || bucket.TotalLatencyMs != 50 || bucket.OutputTokens != 7 {
		t.Errorf("累加之后的指标桶 = %+v, want 请求数 5、成功数 4、延迟 50、输出 token 7", bucket)
	}
}

// TestUpsertPerfMetricStartsNewRoundOutsideTransactionAfterInsertConflict 落库事务查到桶行不存在
// 之后、插入之前，同一个桶的行出现了：本次插入撞上唯一键，这一轮的事务回滚，在事务之外另起
// 一轮，这一轮落库成功。
//
// SQLite 的事务从第一条语句起持有写锁，另一个连接在本事务结束之前插不进同一个桶，所以这里在
// 查询之后把这个桶的行放进本事务来触发唯一键冲突；事务回滚时这一行一并撤销，第二轮查到桶行
// 不存在，重新插入。
func TestUpsertPerfMetricStartsNewRoundOutsideTransactionAfterInsertConflict(t *testing.T) {
	handle := openPerfMetricsTestDB(t)
	log := recordPerfStatements(t, handle)
	k := bucketKey{model: "conflict-model", group: "default", bucketStart: 100}

	// 落库事务里的第一次查询读完之后，往这个事务里放入同一个桶的行。
	const hook = "test:put_bucket_after_query"
	armed := true
	if err := handle.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if !armed || tx.Error != nil || tx.Statement.Table != perfMetricsTable {
			return
		}
		armed = false
		row := map[string]any{"model_name": k.model, "group": k.group, "bucket_start": k.bucketStart, "request_count": 1}
		if err := tx.Session(&gorm.Session{NewDB: true}).Exec(
			"INSERT INTO ? (?, ?, ?, ?) VALUES (?, ?, ?, ?)",
			clause.Table{Name: perfMetricsTable}, clause.Column{Name: "model_name"}, clause.Column{Name: "group"},
			clause.Column{Name: "bucket_start"}, clause.Column{Name: "request_count"},
			row["model_name"], row["group"], row["bucket_start"], row["request_count"],
		).Error; err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("注册查询后回调失败: %v", err)
	}

	if err := upsertPerfMetric(k, bucketCounters{requestCount: 2, successCount: 2}); err != nil {
		t.Fatalf("插入撞上唯一键之后落库失败: %v", err)
	}

	statements := log.take()
	assertKinds(t, statements, "query", "create", "query", "create")
	if !statements[1].failed {
		t.Errorf("第一轮的插入 = %v, want 撞上唯一键而出错", describeStatements(statements))
	}
	if statements[0].pool != statements[1].pool {
		t.Errorf("第一轮的查询与插入不在同一个事务里（连接池 %p、%p）", statements[0].pool, statements[1].pool)
	}
	if statements[1].pool == statements[2].pool {
		t.Errorf("撞上唯一键后的重试没有另起事务（连接池 %p）", statements[1].pool)
	}
	if statements[2].pool != statements[3].pool || statements[3].failed {
		t.Errorf("第二轮的语句 = %v（连接池 %p、%p）, want 同一个事务里的一条查询与一条插入", describeStatements(statements), statements[2].pool, statements[3].pool)
	}
	if bucket := loadPerfBucket(t, k); bucket.RequestCount != 2 || bucket.SuccessCount != 2 {
		t.Errorf("落库之后的指标桶 = %+v, want 请求数 2、成功数 2", bucket)
	}
}
