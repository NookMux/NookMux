package dbstore_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	perfmetricsstore "github.com/NookMux/NookMux/internal/store/perfmetrics"
	"github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// batchRange 是分批删除用例划定的 bucket_start 区间；batchSize 是每条语句最多删除的行数。
const (
	batchRangeStart = int64(1_793_160_000)
	batchRangeEnd   = batchRangeStart + 249
	batchSize       = 100
)

// bootBatchDeleteStore 让本测试面对一个迁移完成的空库。
func bootBatchDeleteStore(t *testing.T) {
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
func insertRows(t *testing.T, handle *gorm.DB, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
	}
}

// bucketRows 返回 model_name = model 的 count 个指标桶行：bucket_start 从 start 起每行加 1 秒。
func bucketRows(model string, start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, map[string]any{
			"model_name":    model,
			"group":         "live",
			"bucket_start":  start + int64(i),
			"request_count": 1,
		})
	}
	return rows
}

// bucketStartRange 返回 [start, end] 内逐秒递增的桶起点。
func bucketStartRange(start, end int64) []int64 {
	starts := make([]int64, 0, end-start+1)
	for ts := start; ts <= end; ts++ {
		starts = append(starts, ts)
	}
	return starts
}

// bucketStarts 返回 model 的全部桶起点，按升序。
func bucketStarts(t *testing.T, model string) []int64 {
	t.Helper()
	var starts []int64
	require.NoError(t, dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).
		Where("model_name = ?", model).Order("bucket_start").Pluck("bucket_start", &starts).Error)
	return starts
}

// bucketScope 返回圈定 model 在 [start, end] 内各桶的查询；连接（事务句柄）随 handle 传入。
func bucketScope(handle *gorm.DB, model string, start, end int64) *gorm.DB {
	return handle.Model(&perfmetricsstore.PerfMetric{}).
		Where("model_name = ? AND bucket_start >= ? AND bucket_start <= ?", model, start, end)
}

// TestLiveDeleteInBatches 验证按主键分批删除在当前库上的行为：循环到范围内清空时
// 每条语句最多删 batchSize 行、范围外的行原样保留；只删一批时其余行不动；传入事务
// 句柄时各批都落在这个事务里，回滚后一行不少；复合主键的模型直接报错，不触库。
func TestLiveDeleteInBatches(t *testing.T) {
	bootBatchDeleteStore(t)
	rows := recordStatementRows(t, dbstore.DB, "perf_metrics")

	t.Run("循环到范围内清空", func(t *testing.T) {
		const inside, outside = "live-in-range", "live-out-of-range"
		insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(outside, batchRangeStart-25, 25))
		insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(inside, batchRangeStart, 250))
		insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(outside, batchRangeEnd+1, 25))

		deleted, err := dbstore.DeleteInBatches(bucketScope(dbstore.DB, inside, batchRangeStart, batchRangeEnd), batchSize)
		require.NoError(t, err)
		assert.Equal(t, int64(250), deleted)
		assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除 batchSize 行")
		assert.Empty(t, bucketStarts(t, inside), "范围内的行必须清空")

		want := append(bucketStartRange(batchRangeStart-25, batchRangeStart-1), bucketStartRange(batchRangeEnd+1, batchRangeEnd+25)...)
		assert.Equal(t, want, bucketStarts(t, outside), "范围外的行必须原样保留")
	})

	t.Run("只删一批", func(t *testing.T) {
		const model = "live-one-batch"
		insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(model, batchRangeStart, 250))

		deleted, err := dbstore.DeleteBatch(bucketScope(dbstore.DB, model, batchRangeStart, batchRangeEnd).Order("bucket_start asc"), batchSize)
		require.NoError(t, err)
		assert.Equal(t, int64(100), deleted)
		assert.Equal(t, []int64{100}, rows.take(), "只发一条删除语句")
		assert.Equal(t, bucketStartRange(batchRangeStart+100, batchRangeEnd), bucketStarts(t, model), "限定条数以外的行原样保留")
	})

	t.Run("事务回滚后一行不少", func(t *testing.T) {
		const model = "live-transaction"
		insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(model, batchRangeStart, 250))

		tx := dbstore.DB.Begin()
		require.NoError(t, tx.Error)
		t.Cleanup(func() { _ = tx.Rollback() })

		deleted, err := dbstore.DeleteInBatches(bucketScope(tx, model, batchRangeStart, batchRangeEnd), batchSize)
		require.NoError(t, err)
		assert.Equal(t, int64(250), deleted)
		assert.Equal(t, []int64{100, 100, 50}, rows.take())

		// 各批都落在这个事务里：事务内已经看不到这些行，事务外的连接仍然看得到。
		var inTransaction, outside int64
		require.NoError(t, tx.Model(&perfmetricsstore.PerfMetric{}).Where("model_name = ?", model).Count(&inTransaction).Error)
		require.NoError(t, dbstore.DB.Model(&perfmetricsstore.PerfMetric{}).Where("model_name = ?", model).Count(&outside).Error)
		assert.Zero(t, inTransaction)
		assert.Equal(t, int64(250), outside)

		require.NoError(t, tx.Rollback().Error)
		assert.Equal(t, bucketStartRange(batchRangeStart, batchRangeEnd), bucketStarts(t, model), "事务回滚后一行都没少")
	})

	t.Run("复合主键直接报错", func(t *testing.T) {
		insertRows(t, dbstore.DB, &channelstore.Ability{}, []map[string]any{
			{"group": "default", "model": "live-a", "channel_id": 1, "enabled": true},
			{"group": "default", "model": "live-b", "channel_id": 1, "enabled": true},
			{"group": "vip", "model": "live-a", "channel_id": 2, "enabled": true},
		})

		_, err := dbstore.DeleteInBatches(dbstore.DB.Model(&channelstore.Ability{}).Where("channel_id = ?", 1), batchSize)
		require.ErrorContains(t, err, "模型 Ability 的主键有 3 列")

		var remaining int64
		require.NoError(t, dbstore.DB.Model(&channelstore.Ability{}).Count(&remaining).Error)
		assert.Equal(t, int64(3), remaining, "报错的查询不触库")
	})
}

// TestLiveDeleteInBatchesConcurrent 两个会话同时清理同一范围：每一行只被删除一次，
// 两个会话返回的行数之和恰为范围内的行数，两边都不报错，每条语句仍不超过 batchSize 行。
func TestLiveDeleteInBatchesConcurrent(t *testing.T) {
	bootBatchDeleteStore(t)

	const model = "live-concurrent-delete"
	insertRows(t, dbstore.DB, &perfmetricsstore.PerfMetric{}, bucketRows(model, batchRangeStart, 250))
	rows := recordStatementRows(t, dbstore.DB, "perf_metrics")

	const cleaners = 2
	results := make([]int64, cleaners)
	errs := make([]error, cleaners)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range cleaners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = dbstore.DeleteInBatches(bucketScope(dbstore.DB, model, batchRangeStart, batchRangeEnd), batchSize)
		}()
	}
	close(start)
	wg.Wait()

	var total int64
	for i := range cleaners {
		if errs[i] != nil {
			t.Errorf("并发清理的第 %d 个会话出错: %v", i+1, errs[i])
		}
		total += results[i]
	}
	assert.Equal(t, int64(250), total, "两个会话删除的行数之和")
	assert.Empty(t, bucketStarts(t, model), "范围内的行必须清空")
	for _, n := range rows.take() {
		if n > batchSize {
			t.Errorf("并发清理中有一条语句删除了 %d 行，超过批大小 %d", n, batchSize)
		}
	}
}

// TestLiveDeleteInBatchesWithStringKeys 主键是字符串列时按主键删除：含中文、emoji、引号、
// 逗号、空白、反斜杠与百分号的主键原样绑定进主键列表，条件命中的行全部删除，其余行不动。
func TestLiveDeleteInBatchesWithStringKeys(t *testing.T) {
	bootBatchDeleteStore(t)

	keys := []string{
		"live-中文-图片",
		"live-emoji-😀",
		"live-quote-'-and-\"",
		"live-comma,a,b",
		"live-space id",
		"live-percent%s_",
		"live-back\\slash",
		"live-semi;colon",
		"live-paren)(s",
		"live-mixed-中文😀-end",
	}
	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	mediaRows := make([]map[string]any, 0, len(keys)+1)
	for i, id := range keys {
		mediaRows = append(mediaRows, map[string]any{
			"id":         id,
			"user_id":    1,
			"media_type": image,
			"channel_id": 1,
			"created_at": batchRangeStart + int64(i),
			"mime_type":  "application/octet-stream",
			"size_bytes": 4,
			"sha256":     fmt.Sprintf("%064x", i+1),
			"data":       []byte("live"),
		})
	}
	mediaRows = append(mediaRows, map[string]any{
		"id":         "live-中文-视频",
		"user_id":    1,
		"media_type": video,
		"channel_id": 1,
		"created_at": batchRangeStart,
		"mime_type":  "application/octet-stream",
		"size_bytes": 4,
		"sha256":     strings.Repeat("f", 64),
		"data":       []byte("live"),
	})
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows)
	rows := recordStatementRows(t, dbstore.DB, "stored_media")

	const keyBatchSize = 3
	deleted, err := dbstore.DeleteInBatches(dbstore.DB.Model(&storedmediastore.StoredMedia{}).Where("media_type = ?", image), keyBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(len(keys)), deleted, "条件命中的图片全部删除")
	assert.Equal(t, []int64{3, 3, 3, 1}, rows.take(), "每条语句最多删除 keyBatchSize 行")

	var remaining []string
	require.NoError(t, dbstore.DB.Model(&storedmediastore.StoredMedia{}).Order("id").Pluck("id", &remaining).Error)
	assert.Equal(t, []string{"live-中文-视频"}, remaining, "其它类型的媒体不受影响")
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
func recordStatementRows(t *testing.T, handle *gorm.DB, table string) *statementRows {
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
