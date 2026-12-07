package storedmediastore

import (
	"context"
	"errors"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
	"gorm.io/gorm/clause"
	"strings"
)

// StoredMediaListItem is a lightweight row used by the multimodal file management UI.
// It intentionally does NOT include the binary payload.
type StoredMediaListItem struct {
	MediaType string `json:"media_type" gorm:"column:media_type"` // image | video
	Id        string `json:"id" gorm:"column:id"`
	UserId    int    `json:"user_id" gorm:"column:user_id"`
	ChannelId int    `json:"channel_id" gorm:"column:channel_id"`
	CreatedAt int64  `json:"created_at" gorm:"column:created_at"`
	MimeType  string `json:"mime_type" gorm:"column:mime_type"`
	SizeBytes int    `json:"size_bytes" gorm:"column:size_bytes"`
	Sha256    string `json:"sha256" gorm:"column:sha256"`
}

func GetAllStoredMedia(ctx context.Context, startTimestamp, endTimestamp int64, startIdx, pageSize int) ([]StoredMediaListItem, int64, error) {
	return queryStoredMedia(ctx, 0, startTimestamp, endTimestamp, startIdx, pageSize)
}

func GetUserStoredMedia(ctx context.Context, userId int, startTimestamp, endTimestamp int64, startIdx, pageSize int) ([]StoredMediaListItem, int64, error) {
	if userId <= 0 {
		return nil, 0, errors.New("user_id is required")
	}
	return queryStoredMedia(ctx, userId, startTimestamp, endTimestamp, startIdx, pageSize)
}

func queryStoredMedia(ctx context.Context, userId int, startTimestamp, endTimestamp int64, startIdx, pageSize int) ([]StoredMediaListItem, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if startIdx < 0 {
		startIdx = 0
	}
	if pageSize <= 0 {
		pageSize = 10
	}

	tx := dbstore.DB.WithContext(ctx).Model(&StoredMedia{})
	if userId > 0 {
		tx = tx.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId})
	}
	if startTimestamp > 0 {
		tx = tx.Where("? >= ?", clause.Column{Name: "created_at"}, startTimestamp)
	}
	if endTimestamp > 0 {
		tx = tx.Where("? <= ?", clause.Column{Name: "created_at"}, endTimestamp)
	}

	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var items []StoredMediaListItem
	if err := tx.
		Select("media_type", "id", "user_id", "channel_id", "created_at", "mime_type", "size_bytes", "sha256").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).
		Limit(pageSize).
		Offset(startIdx).
		Find(&items).Error; err != nil {
		return nil, 0, err
	}

	return items, total, nil
}

// MediaConvertStats 图片/视频转URL的统计结果
type MediaConvertStats struct {
	ImageCount int64 `json:"image_count"`
	VideoCount int64 `json:"video_count"`
}

// GetMediaConvertStatsByUserId 按用户和时间范围统计转URL数量
func GetMediaConvertStatsByUserId(userId int, startTime, endTime int64) (MediaConvertStats, error) {
	var stats MediaConvertStats
	query := dbstore.DB.Model(&StoredMedia{}).Where("? = ? AND ? >= ? AND ? <= ?",
		clause.Column{Name: "user_id"}, userId, clause.Column{Name: "created_at"}, startTime, clause.Column{Name: "created_at"}, endTime)
	err := countMediaConvert(&stats, query)
	return stats, err
}

// GetAllMediaConvertStats 按时间范围统计所有用户的转URL数量
func GetAllMediaConvertStats(startTime, endTime int64) (MediaConvertStats, error) {
	var stats MediaConvertStats
	query := dbstore.DB.Model(&StoredMedia{}).Where("? >= ? AND ? <= ?", clause.Column{Name: "created_at"}, startTime, clause.Column{Name: "created_at"}, endTime)
	err := countMediaConvert(&stats, query)
	return stats, err
}

// countMediaConvert 按 query 限定的范围统计各类媒体的转URL数量，结果写入 stats。
func countMediaConvert(stats *MediaConvertStats, query *dbstore.Handle) error {
	var rows []struct {
		MediaType string
		Cnt       int64
	}
	if err := query.
		Select("?, count(1) as ?", clause.Column{Name: "media_type"}, clause.Column{Name: "cnt"}).
		Group("media_type").
		Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		switch r.MediaType {
		case MediaTypeImage:
			stats.ImageCount = r.Cnt
		case MediaTypeVideo:
			stats.VideoCount = r.Cnt
		}
	}
	return nil
}

// 媒体类型判别值，对应 media_type 列。
const (
	MediaTypeImage = "image"
	MediaTypeVideo = "video"
)

// ValidMediaType 校验外部输入的 media_type（路径参数、批量请求体）。
func ValidMediaType(mediaType string) bool {
	return mediaType == MediaTypeImage || mediaType == MediaTypeVideo
}

// StoredMedia stores user-provided media bytes for the "multimodal auto convert
// to URL" feature (images and videos). These assets are intended for short-term
// tool access (e.g. image/video understanding MCP), and can be cleaned up via
// the existing log cleanup flow.
type StoredMedia struct {
	Id        string    `json:"id" gorm:"primaryKey;type:varchar(64)"`
	UserId    int       `json:"user_id" gorm:"index:idx_stored_media_user_type_sha,priority:1"`
	MediaType string    `json:"media_type" gorm:"type:varchar(16);index:idx_stored_media_user_type_sha,priority:2"`
	ChannelId int       `json:"channel_id"`
	CreatedAt int64     `json:"created_at" gorm:"bigint;index"`
	MimeType  string    `json:"mime_type" gorm:"type:varchar(255);default:''"`
	SizeBytes int       `json:"size_bytes" gorm:"default:0"`
	Sha256    string    `json:"sha256" gorm:"type:char(64);index:idx_stored_media_user_type_sha,priority:3"`
	Data      LargeBlob `json:"-" gorm:"not null"`
}

func (StoredMedia) TableName() string { return "stored_media" }

func (m *StoredMedia) Insert(ctx context.Context) error {
	if m == nil {
		return errors.New("stored media is nil")
	}
	if !ValidMediaType(m.MediaType) {
		return errors.New("stored media type is invalid: " + m.MediaType)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.Id == "" {
		m.Id = common.GetUUID()
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = common.GetTimestamp()
	}
	return dbstore.DB.WithContext(ctx).Create(m).Error
}

func GetStoredMediaByID(ctx context.Context, id string) (*StoredMedia, error) {
	m, err := getStoredMedia(ctx, id, false)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// GetStoredMediaMetaByID 按 id 查询元数据（不含 data 大字段），用于权限校验与详情展示。
func GetStoredMediaMetaByID(ctx context.Context, id string) (*StoredMedia, error) {
	m, err := getStoredMedia(ctx, id, true)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func getStoredMedia(ctx context.Context, id string, metaOnly bool) (*StoredMedia, error) {
	if id == "" {
		return nil, errors.New("id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	query := dbstore.DB.WithContext(ctx).Model(&StoredMedia{})
	if metaOnly {
		query = query.Select("id", "user_id", "media_type", "channel_id", "created_at", "mime_type", "size_bytes", "sha256")
	}
	var m StoredMedia
	if err := query.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&m).Error; err != nil {
		return nil, err
	}
	return &m, nil
}

// GetStoredMediaByUserAndSha 按用户和媒体类型做跨请求去重：同类型同内容复用最早的记录。
func GetStoredMediaByUserAndSha(ctx context.Context, userId int, mediaType string, sha256 string) (*StoredMedia, error) {
	if userId <= 0 {
		return nil, errors.New("user_id is required")
	}
	if !ValidMediaType(mediaType) {
		return nil, errors.New("media type is invalid: " + mediaType)
	}
	sha256 = strings.TrimSpace(sha256)
	if sha256 == "" {
		return nil, errors.New("sha256 is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var m StoredMedia
	if err := dbstore.DB.WithContext(ctx).
		Where("? = ? AND ? = ? AND ? = ?", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "media_type"}, mediaType, clause.Column{Name: "sha256"}, sha256).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).
		First(&m).Error; err != nil {
		return nil, err
	}
	return &m, nil
}

// DeleteStoredMediaByIDs 删除 ids 所指的媒体，userId 大于 0 时只删除属于该用户的媒体，返回删除的
// 行数。ids 按 dbstore.MaxInListItems 分块，每块一条 DELETE 语句、各自提交；中途出错时返回
// 已删除的行数与错误。
func DeleteStoredMediaByIDs(ctx context.Context, ids []string, userId int) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var deleted int64
	for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
		query := dbstore.DB.WithContext(ctx).Where("? IN ?", clause.Column{Name: "id"}, chunk)
		if userId > 0 {
			query = query.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId})
		}
		result := query.Delete(&StoredMedia{})
		if result.Error != nil {
			return deleted, result.Error
		}
		deleted += result.RowsAffected
	}
	return deleted, nil
}

// DeleteStoredMediaInRange 删除指定类型、created_at 在 [startTimestamp, endTimestamp]
// 区间内的媒体，返回删除的行数。startTimestamp 为 0 表示不限下界，endTimestamp 为 0 表示
// 不限上界；两者都为 0 时没有删除范围，返回 dbstore.ErrMissingWhereClause。
// limit 是每条语句最多删除的行数（小于等于 0 时取 100）：按主键分批、循环到
// 区间内的媒体清空为止，各批自行提交；中途出错时返回已删除的行数与错误。
func DeleteStoredMediaInRange(ctx context.Context, mediaType string, startTimestamp, endTimestamp int64, limit int) (int64, error) {
	if !ValidMediaType(mediaType) {
		return 0, errors.New("media type is invalid: " + mediaType)
	}
	if startTimestamp <= 0 && endTimestamp <= 0 {
		return 0, dbstore.ErrMissingWhereClause
	}
	if limit <= 0 {
		limit = 100
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tx := dbstore.DB.WithContext(ctx).Model(&StoredMedia{}).Where(clause.Eq{Column: clause.Column{Name: "media_type"}, Value: mediaType})
	if startTimestamp > 0 {
		tx = tx.Where("? >= ?", clause.Column{Name: "created_at"}, startTimestamp)
	}
	if endTimestamp > 0 {
		tx = tx.Where("? <= ?", clause.Column{Name: "created_at"}, endTimestamp)
	}
	return tx.DeleteInBatches(limit)
}

// EnsureStoredMediaPoolLimit 对指定媒体类型执行存储池字节上限：超出时按
// created_at、id 升序删除最旧的记录，直至总字节数回到上限内，返回删除的行数。
// batchSize 是每条语句最多删除的行数（小于等于 0 时取 100）：每轮按主键删除最旧的
// 一批，各批自行提交。某一轮没有删掉任何行时结束并返回已删除的行数；中途出错时
// 同样返回已删除的行数与错误。
func EnsureStoredMediaPoolLimit(ctx context.Context, mediaType string, maxBytes int64, batchSize int) (int64, error) {
	if !ValidMediaType(mediaType) {
		return 0, errors.New("media type is invalid: " + mediaType)
	}
	if maxBytes <= 0 {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = 100
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var deleted int64 = 0

	for {
		if ctx.Err() != nil {
			return deleted, ctx.Err()
		}

		var totalBytes int64
		if err := dbstore.DB.WithContext(ctx).Model(&StoredMedia{}).
			Where(clause.Eq{Column: clause.Column{Name: "media_type"}, Value: mediaType}).
			Select("coalesce(sum(?),0)", clause.Column{Name: "size_bytes"}).Scan(&totalBytes).Error; err != nil {
			return deleted, err
		}
		if totalBytes <= maxBytes {
			return deleted, nil
		}

		// 每轮删掉最旧的一批，再回到循环开头重新统计总字节数。
		oldest := dbstore.DB.WithContext(ctx).Model(&StoredMedia{}).
			Where(clause.Eq{Column: clause.Column{Name: "media_type"}, Value: mediaType}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}})
		affected, err := oldest.DeleteBatch(batchSize)
		if err != nil {
			return deleted, err
		}
		if affected == 0 {
			return deleted, nil
		}
		deleted += affected
	}
}
