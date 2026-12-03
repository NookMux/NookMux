package storedmediastore_test

import (
	"context"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	storedmediastore "github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveDeleteStoredMediaInRangeHonorsOpenBounds 验证媒体的区间清理按开区间理解取值为 0 的
// 端点：只给出下界时不限上界，只给出上界时不限下界，两端都给出时只删区间内的媒体，三种
// 情况都只动指定类型的媒体；两端都不给出时没有删除范围，返回 dbstore.ErrMissingWhereClause，
// 并且不发出任何删除语句。
func TestLiveDeleteStoredMediaInRangeHonorsOpenBounds(t *testing.T) {
	const (
		size      = 10
		rangeEnd  = mediaRangeStart + size - 1
		videoSize = 5
	)
	image, video := storedmediastore.MediaTypeImage, storedmediastore.MediaTypeVideo
	before := mediaIds(image, mediaRangeStart-size, mediaRangeStart-1)
	inside := mediaIds(image, mediaRangeStart, rangeEnd)
	after := mediaIds(image, rangeEnd+1, rangeEnd+size)

	cases := []struct {
		name           string
		start          int64
		end            int64
		wantDeleted    int64
		wantRemaining  []string
		wantMissingKey bool
	}{
		{name: "只有下界", start: mediaRangeStart, end: 0, wantDeleted: 20, wantRemaining: before},
		{name: "只有上界", start: 0, end: rangeEnd, wantDeleted: 20, wantRemaining: after},
		{name: "两端都有", start: mediaRangeStart, end: rangeEnd, wantDeleted: 10, wantRemaining: append(append([]string{}, before...), after...)},
		{name: "两端都没有", start: 0, end: 0, wantRemaining: append(append(append([]string{}, before...), inside...), after...), wantMissingKey: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bootStoredMediaStore(t)
			storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart-size, size))
			storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, mediaRangeStart, size))
			storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(image, rangeEnd+1, size))
			storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart-size, videoSize))
			storetest.InsertRows(t, dbstore.DB, &storedmediastore.StoredMedia{}, mediaRows(video, mediaRangeStart, videoSize))
			rows := storetest.RecordStatementRows(t, dbstore.DB, "stored_media")

			deleted, err := storedmediastore.DeleteStoredMediaInRange(context.Background(), image, tc.start, tc.end, mediaBatchSize)
			if tc.wantMissingKey {
				require.ErrorIs(t, err, dbstore.ErrMissingWhereClause, "两端都不给出时必须拒绝没有范围的删除")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantDeleted, deleted, "删除的媒体行数")
			assert.Equal(t, tc.wantRemaining, storedMediaIds(t, image), "留下的图片")
			assert.Len(t, storedMediaIds(t, video), 2*videoSize, "其它类型的媒体不受影响")
			if tc.wantMissingKey {
				assert.Empty(t, rows.Take(), "没有删除范围时不发出任何删除语句")
			}
		})
	}
}
