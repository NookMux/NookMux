package perfmetricsstore_test

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	perfmetricsstore "github.com/NookMux/NookMux/internal/store/perfmetrics"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// 并发累加用例的规模：20 个写入方各累加 incrementsPerWriter 次。
//
// incrementsPerWriter 取 10，让 SQLite 上排队等写锁的时间远低于 busy_timeout（30 秒）。
// SQLite 的忙等不是先来先得：刚提交的一方紧接着取回写锁，把剩下的落库连续做完，其余各方
// 按忙等间隔（最长 100 毫秒）轮询，排在后面的要等前面各方依次做完才轮到自己。每个写入方
// 落库 10 次时最后轮到的一方只等几秒；写入次数再增多，等待随之成倍变长，等满 busy_timeout
// 的一方会得到 SQLITE_BUSY。
const (
	concurrentWriters   = 20
	incrementsPerWriter = 10
	concurrentBucket    = int64(1_793_160_000)
	concurrentModel     = "live-concurrent"
	concurrentGroup     = "vip"
)

// bootPerfMetricsStore 让本测试面对一个迁移完成的空库。
func bootPerfMetricsStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// insertRows 把 rows 逐行以 map 行写入 model 所指的表。不用结构体 Create：GORM 会把
// 结构体里带 default 标签的零值替换成默认值，写入的数据会失真。也不走 CreateInBatches：
// 模型带默认值列、数据库支持 RETURNING 时，它把回填的主键行追加进批次切片，覆盖调用方
// 切片里下一批的数据。
func insertRows(t *testing.T, handle *dbstore.Handle, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
	}
}

// perfMetricRows 返回 count 个指标桶行：model_name 由序号区分，bucket_start 从 start 起
// 每个加 1 秒。
func perfMetricRows(start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, map[string]any{
			"model_name":    fmt.Sprintf("live-model-%d", start+int64(i)),
			"group":         "live",
			"bucket_start":  start + int64(i),
			"request_count": 1,
		})
	}
	return rows
}

// bucketStarts 返回全部桶的 bucket_start，按升序。
func bucketStarts(t *testing.T) []int64 {
	t.Helper()
	var starts []int64
	require.NoError(t, dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).Order("bucket_start").Pluck("bucket_start", &starts).Error)
	return starts
}

// bucketStartRange 返回 [start, end] 内逐秒递增的桶起点。
func bucketStartRange(start, end int64) []int64 {
	starts := make([]int64, 0, end-start+1)
	for ts := start; ts <= end; ts++ {
		starts = append(starts, ts)
	}
	return starts
}

// requestCountOf 返回 model 全部分组的 request_count 之和。
func requestCountOf(t *testing.T, model string) int64 {
	t.Helper()
	var total int64
	require.NoError(t, dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).
		Where("model_name = ?", model).Select("coalesce(sum(request_count), 0)").Scan(&total).Error)
	return total
}

// TestLiveDeletePerfMetricsBeforeDeletesInBoundedBatches 验证保留期清理按主键分批进行：
// 每条语句最多删除 limit 行，截止时刻之前的桶全部删除，其余桶原样保留。
func TestLiveDeletePerfMetricsBeforeDeletesInBoundedBatches(t *testing.T) {
	bootPerfMetricsStore(t)

	const cutoff = int64(1_793_160_000)
	insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, perfMetricRows(cutoff-250, 250))
	insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, perfMetricRows(cutoff, 25))

	rows := recordStatementRows(t, dbstore.DB, "perf_metrics")

	deleted, err := perfmetricsstore.DeletePerfMetricsBefore(cutoff, 100)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除 limit 行")
	assert.Equal(t, bucketStartRange(cutoff, cutoff+24), bucketStarts(t), "截止时刻之后的桶必须原样保留")
}

// TestLivePerfMetricsConcurrentFlushAccumulatesExactly 验证多副本同时写同一个
// (model_name, group, bucket_start) 时增量不丢不重：20 个写入方各累加 incrementsPerWriter
// 次，最终恰好是两者的乘积，且每次落库都成功、没有增量滞留在内存热桶里。
//
// 第一轮让 20 个写入方的首写同时到达：此时桶行还不存在，是并发落库会相撞的时刻——只有一方
// 插入成功，其余各方撞上唯一键后回到累加，20 个增量必须全部落库。SQLite 的落库事务从
// BEGIN 起持有写锁，同一时刻只有一个写入方能走到插入这一步。写入屏障的静默窗口在负载
// 高时会提前放行，放行时到齐的写入方不足就没有形成并发；这种情况照常核对结果，并在
// 日志里说明。
func TestLivePerfMetricsConcurrentFlushAccumulatesExactly(t *testing.T) {
	bootPerfMetricsStore(t)
	sysErrors := captureSysErrors(t)

	record := func() {
		perfmetricsstore.Record(concurrentModel, concurrentGroup, time.Unix(concurrentBucket, 0), perfmetricsstore.Sample{Success: true, LatencyMs: 1})
		perfmetricsstore.FlushPerfMetrics()
	}
	barrier := newCreateBarrier("perf_metrics", concurrentWriters, 3*time.Second).install(t, dbstore.DB)

	var writers sync.WaitGroup
	for range concurrentWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			record()
		}()
	}
	waitWriters(t, &writers)
	if arrived := barrier.arrivedWhenReleased(); arrived < concurrentWriters {
		t.Logf("写入屏障放行时到齐 %d 个写入方（预期 %d）：静默窗口内没有等齐，本次没有形成预期的首写并发", arrived, concurrentWriters)
	}

	if got := requestCountOf(t, concurrentModel); got != concurrentWriters {
		t.Errorf("首轮并发首写后 request_count = %d, want %d（%s）", got, concurrentWriters, sysErrors.head())
	}

	for range concurrentWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := 1; i < incrementsPerWriter; i++ {
				record()
			}
		}()
	}
	waitWriters(t, &writers)

	want := int64(concurrentWriters * incrementsPerWriter)
	if got := requestCountOf(t, concurrentModel); got != want {
		t.Errorf("并发累加后 request_count = %d, want %d（%s）", got, want, sysErrors.head())
	}
	var rows int64
	require.NoError(t, dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).Where("model_name = ?", concurrentModel).Count(&rows).Error)
	assert.Equal(t, int64(1), rows, "同一个桶只能有一行")

	buckets, err := perfmetricsstore.GetPerfMetricBuckets(concurrentModel, []string{concurrentGroup}, concurrentBucket, concurrentBucket)
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	assert.Equal(t, want, buckets[0].RequestCount, "内存热桶里不应滞留增量")
	assert.Equal(t, want, buckets[0].SuccessCount)
	assert.Empty(t, sysErrors.text(), "落库过程中不应有失败")
}

// everyCounterBucket 是逐列累加用例的桶起点，对齐默认的 3600 秒桶宽。
const everyCounterBucket = int64(1_793_163_600)

// TestLivePerfMetricsFlushAccumulatesEveryCounter 落库把一桶的七个计数逐列累加到已有行上：
// 行由另一个副本写入（流式与非流式样本混合），本进程的流式、非流式样本各落库一次后，
// 每一列都恰好等于两边之和，内存热桶里没有滞留。
func TestLivePerfMetricsFlushAccumulatesEveryCounter(t *testing.T) {
	bootPerfMetricsStore(t)

	const model = "live-every-counter"
	insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, []map[string]any{{
		"model_name": model, "group": "live", "bucket_start": everyCounterBucket,
		"request_count": 3, "success_count": 2, "total_latency_ms": 30, "total_frt_ms": 12,
		"frt_count": 4, "output_tokens": 300, "generation_ms": 5000,
	}})

	perfmetricsstore.Record(model, "live", time.Unix(everyCounterBucket, 0), perfmetricsstore.Sample{
		Success: true, LatencyMs: 11, FirstTokenMs: 3, OutputTokens: 5, GenerationMs: 7,
	})
	perfmetricsstore.FlushPerfMetrics()
	perfmetricsstore.Record(model, "live", time.Unix(everyCounterBucket, 0), perfmetricsstore.Sample{
		Success: false, LatencyMs: 13, FirstTokenMs: -1,
	})
	perfmetricsstore.FlushPerfMetrics()

	want := perfmetricsstore.BucketAgg{
		ModelName: model, Group: "live", BucketStart: everyCounterBucket,
		RequestCount: 5, SuccessCount: 3, TotalLatencyMs: 54, TotalFrtMs: 15, FrtCount: 5, OutputTokens: 305, GenerationMs: 5007,
	}
	buckets, err := perfmetricsstore.GetPerfMetricBuckets(model, []string{"live"}, everyCounterBucket, everyCounterBucket)
	require.NoError(t, err)
	assert.Equal(t, []perfmetricsstore.BucketAgg{want}, buckets, "七个计数都逐列累加到已有行上，热桶里没有滞留")
}

// TestLiveDeletePerfMetricsBeforeDeletesFullDefaultBatch 保留期清理按默认的每批 500 行删除：
// 一条语句的主键列表带 500 个值，各库都能执行；limit 不大于 0 时取这个默认值。
func TestLiveDeletePerfMetricsBeforeDeletesFullDefaultBatch(t *testing.T) {
	bootPerfMetricsStore(t)

	const cutoff = int64(1_793_160_000)
	insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, perfMetricRows(cutoff-520, 520))
	rows := recordStatementRows(t, dbstore.DB, "perf_metrics")

	deleted, err := perfmetricsstore.DeletePerfMetricsBefore(cutoff, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(520), deleted)
	assert.Equal(t, []int64{500, 20}, rows.take(), "每条语句最多删除 500 行")
	assert.Empty(t, bucketStarts(t), "截止时刻之前的桶全部删除")
}

// writerWaitLimit 是等待并发写入方结束的时限，超过它仍未结束即判测试失败。
const writerWaitLimit = 2 * time.Minute

// waitWriters 等待全部写入方结束。超过 writerWaitLimit 仍未结束时照样等到它们全部返回才判
// 测试失败：还在运行的写入方会继续写库，干扰同一进程里后面的用例，不能带着它们提前结束。
func waitWriters(t *testing.T, writers *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		writers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(writerWaitLimit):
		<-done
		t.Fatalf("等待并发写入方结束超过 %v", writerWaitLimit)
	}
}

// createBarrier 让接下来至多 parties 条针对 table 的 INSERT 在执行前互相等待：
// parties 条全部到齐，或距上一条到达已超过 quietFor（不再有写入方到达）时一起放行。
type createBarrier struct {
	table    string
	parties  int
	quietFor time.Duration

	mu sync.Mutex
	// arrived 是到目前为止到达的写入方数量，arrivedAtRelease 是屏障放行那一刻的到齐数量。
	arrived          int
	arrivedAtRelease int
	released         bool
	quietTimer       *time.Timer
	release          chan struct{}
}

func newCreateBarrier(table string, parties int, quietFor time.Duration) *createBarrier {
	return &createBarrier{table: table, parties: parties, quietFor: quietFor, release: make(chan struct{})}
}

// install 把屏障挂在 handle 的 INSERT 执行之前。
func (b *createBarrier) install(t *testing.T, handle *dbstore.Handle) *createBarrier {
	t.Helper()
	err := handle.Callback().Create().Before("gorm:create").Register("live_test:create_barrier", func(tx *gorm.DB) {
		if tx.Statement.Table == b.table {
			<-b.arrive()
		}
	})
	require.NoError(t, err)
	return b
}

// arrivedWhenReleased 返回屏障放行时到齐的写入方数量。
func (b *createBarrier) arrivedWhenReleased() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.arrivedAtRelease
}

// arrive 登记一次到达，返回放行信号：parties 条全部到齐或确认不再有新到达后关闭。
func (b *createBarrier) arrive() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.arrived++
	if !b.released {
		if b.arrived >= b.parties {
			b.releaseLocked()
		} else {
			if b.quietTimer != nil {
				b.quietTimer.Stop()
			}
			b.quietTimer = time.AfterFunc(b.quietFor, b.releaseAll)
		}
	}
	return b.release
}

func (b *createBarrier) releaseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.releaseLocked()
}

func (b *createBarrier) releaseLocked() {
	if !b.released {
		b.released = true
		b.arrivedAtRelease = b.arrived
		if b.quietTimer != nil {
			b.quietTimer.Stop()
		}
		close(b.release)
	}
}

// captureSysErrors 把 common.SysError 的输出接到缓冲区上，测试结束后复原。
func captureSysErrors(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = buf
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return buf
}

// syncBuffer 是可并发写入的缓冲区。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// text 返回到目前为止写入的全部内容。
func (b *syncBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// head 返回第一行输出，供失败信息引用；没有输出时返回占位说明。
func (b *syncBuffer) head() string {
	text := b.text()
	if text == "" {
		return "没有系统错误输出"
	}
	if idx := bytes.IndexByte([]byte(text), '\n'); idx >= 0 {
		return text[:idx]
	}
	return text
}

// statementRows 按执行顺序记录同一张表上每条 DELETE / UPDATE 语句影响的行数。
type statementRows struct {
	mu   sync.Mutex
	rows []int64
}

// take 返回到目前为止记录到的各行数，并清空记录。
func (r *statementRows) take() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.rows
	r.rows = nil
	return rows
}

// recordStatementRows 在 handle 上记录针对 table 的每条 DELETE / UPDATE 语句影响的行数，
// 供断言单条语句影响的行数不超过批大小（软删除模型的删除是一条 UPDATE）。
func recordStatementRows(t *testing.T, handle *dbstore.Handle, table string) *statementRows {
	t.Helper()
	recorded := &statementRows{}
	record := func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != table {
			return
		}
		recorded.mu.Lock()
		recorded.rows = append(recorded.rows, tx.RowsAffected)
		recorded.mu.Unlock()
	}
	const callback = "live_test:record_statement_rows"
	if err := handle.Callback().Delete().After("gorm:delete").Register(callback, record); err != nil {
		t.Fatalf("注册 DELETE 语句记录回调失败: %v", err)
	}
	if err := handle.Callback().Update().After("gorm:update").Register(callback, record); err != nil {
		t.Fatalf("注册 UPDATE 语句记录回调失败: %v", err)
	}
	return recorded
}
