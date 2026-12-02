package storedmediastore_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	storedmediastore "github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// mediaRange 是媒体清理用例的时间区间；mediaBatchSize 是每条语句删除的行数上限；
// mediaBytes 是每条媒体占用的字节数。
const (
	mediaRangeStart = int64(1_700_000_000)
	mediaRangeEnd   = mediaRangeStart + 249
	mediaBatchSize  = 100
	mediaBytes      = 100
)

// bootStoredMediaStore 让本测试面对一个迁移完成的空库。
func bootStoredMediaStore(t *testing.T) {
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

// mediaId 是 created_at 为 createdAt 的指定类型媒体的 id。
func mediaId(mediaType string, createdAt int64) string {
	return fmt.Sprintf("live-%s-%d", mediaType, createdAt)
}

// mediaIds 返回 [start, end] 内逐秒递增的 created_at 对应的媒体 id。
func mediaIds(mediaType string, start, end int64) []string {
	ids := make([]string, 0, end-start+1)
	for createdAt := start; createdAt <= end; createdAt++ {
		ids = append(ids, mediaId(mediaType, createdAt))
	}
	return ids
}

// mediaRows 返回 count 条指定类型的媒体：created_at 从 start 起每条加 1 秒，每条 mediaBytes 字节。
func mediaRows(mediaType string, start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		createdAt := start + int64(i)
		rows = append(rows, map[string]any{
			"id":         mediaId(mediaType, createdAt),
			"user_id":    1,
			"media_type": mediaType,
			"channel_id": 1,
			"created_at": createdAt,
			"mime_type":  "application/octet-stream",
			"size_bytes": mediaBytes,
			"sha256":     fmt.Sprintf("%064x", createdAt),
			"data":       []byte("live"),
		})
	}
	return rows
}

// storedMediaIds 返回指定类型的媒体 id，按 created_at、id 升序。
func storedMediaIds(t *testing.T, mediaType string) []string {
	t.Helper()
	var ids []string
	require.NoError(t, dbstore.DB.Model(&storedmediastore.StoredMedia{}).
		Where("media_type = ?", mediaType).Order("created_at, id").Pluck("id", &ids).Error)
	return ids
}

// TestLiveDeleteStoredMediaInRangeDeletesInBoundedBatches 验证区间清理按主键分批进行：
// 每条语句最多删除 limit 行，只删指定类型且落在区间内的媒体，其余媒体原样保留。
func TestLiveDeleteStoredMediaInRangeDeletesInBoundedBatches(t *testing.T) {
	bootStoredMediaStore(t)

	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart-25, 25))
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart, 250))
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeEnd+1, 25))
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart, 30))

	rows := recordStatementRows(t, dbstore.DB, "stored_media")

	deleted, err := storedmediastore.DeleteStoredMediaInRange(context.Background(), image, mediaRangeStart, mediaRangeEnd, mediaBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除 limit 行")

	wantImages := append(mediaIds(image, mediaRangeStart-25, mediaRangeStart-1), mediaIds(image, mediaRangeEnd+1, mediaRangeEnd+25)...)
	assert.Equal(t, wantImages, storedMediaIds(t, image), "区间外的图片必须原样保留")
	assert.Len(t, storedMediaIds(t, video), 30, "其它类型的媒体不受影响")
}

// TestLiveEnsureStoredMediaPoolLimitEvictsOldestInBoundedBatches 验证存储池上限按批淘汰：
// 每轮只删最旧的一批，删后复核总字节数，回到上限内即停；其余媒体不受影响。
func TestLiveEnsureStoredMediaPoolLimitEvictsOldestInBoundedBatches(t *testing.T) {
	bootStoredMediaStore(t)

	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart, 250))
	insertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart, 10))

	rows := recordStatementRows(t, dbstore.DB, "stored_media")

	// 250 张图片共 25000 字节：删两批后剩 50 张共 5000 字节，首次回到上限内。
	deleted, err := storedmediastore.EnsureStoredMediaPoolLimit(context.Background(), image, 12000, mediaBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(200), deleted)
	assert.Equal(t, []int64{100, 100}, rows.take(), "每条语句最多删除 batchSize 行")
	assert.Equal(t, mediaIds(image, mediaRangeEnd-49, mediaRangeEnd), storedMediaIds(t, image), "被淘汰的是最旧的图片")
	assert.Len(t, storedMediaIds(t, video), 10, "其它类型的媒体不受影响")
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
