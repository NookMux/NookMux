package storedmediastore_test

import (
	"context"
	"fmt"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	storedmediastore "github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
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
		Where(clause.Eq{Column: clause.Column{Name: "media_type"}, Value: mediaType}).Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Pluck("id", &ids).Error)
	return ids
}

// TestLiveDeleteStoredMediaInRangeDeletesInBoundedBatches 验证区间清理按主键分批进行：
// 每条语句最多删除 limit 行，只删指定类型且落在区间内的媒体，其余媒体原样保留。
func TestLiveDeleteStoredMediaInRangeDeletesInBoundedBatches(t *testing.T) {
	bootStoredMediaStore(t)

	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart-25, 25))
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart, 250))
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeEnd+1, 25))
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart, 30))

	rows := storetest.RecordStatementRows(t, dbstore.DB, "stored_media")

	deleted, err := storedmediastore.DeleteStoredMediaInRange(context.Background(), image, mediaRangeStart, mediaRangeEnd, mediaBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.Take(), "每条语句最多删除 limit 行")

	wantImages := append(mediaIds(image, mediaRangeStart-25, mediaRangeStart-1), mediaIds(image, mediaRangeEnd+1, mediaRangeEnd+25)...)
	assert.Equal(t, wantImages, storedMediaIds(t, image), "区间外的图片必须原样保留")
	assert.Len(t, storedMediaIds(t, video), 30, "其它类型的媒体不受影响")
}

// TestLiveEnsureStoredMediaPoolLimitEvictsOldestInBoundedBatches 验证存储池上限按批淘汰：
// 每轮只删最旧的一批，删后复核总字节数，回到上限内即停；其余媒体不受影响。
func TestLiveEnsureStoredMediaPoolLimitEvictsOldestInBoundedBatches(t *testing.T) {
	bootStoredMediaStore(t)

	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart, 250))
	storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart, 10))

	rows := storetest.RecordStatementRows(t, dbstore.DB, "stored_media")

	// 250 张图片共 25000 字节：删两批后剩 50 张共 5000 字节，首次回到上限内。
	deleted, err := storedmediastore.EnsureStoredMediaPoolLimit(context.Background(), image, 12000, mediaBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(200), deleted)
	assert.Equal(t, []int64{100, 100}, rows.Take(), "每条语句最多删除 batchSize 行")
	assert.Equal(t, mediaIds(image, mediaRangeEnd-49, mediaRangeEnd), storedMediaIds(t, image), "被淘汰的是最旧的图片")
	assert.Len(t, storedMediaIds(t, video), 10, "其它类型的媒体不受影响")
}
