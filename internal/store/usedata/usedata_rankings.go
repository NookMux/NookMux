package usedatastore

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type RankingQuotaTotal struct {
	ModelName   string `json:"model_name"`
	TotalTokens int64  `json:"total_tokens"`
}

type RankingQuotaBucket struct {
	ModelName string `json:"model_name"`
	Bucket    int64  `json:"bucket"`
	Tokens    int64  `json:"tokens"`
}

type RankingPlatformTotal struct {
	Platform    string `json:"platform"`
	TotalTokens int64  `json:"total_tokens"`
}

type RankingPlatformBucket struct {
	Platform string `json:"platform"`
	Bucket   int64  `json:"bucket"`
	Tokens   int64  `json:"tokens"`
}

func GetRankingQuotaTotals(startTime int64, endTime int64) ([]RankingQuotaTotal, error) {
	var rows []RankingQuotaTotal
	query := dbstore.DB.Table("quota_data").
		Select("model_name, sum(token_used) as total_tokens").
		Where("? <> ''", clause.Column{Name: "model_name"}).
		Group("model_name").
		Having("sum(token_used) > 0").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "total_tokens"}, Desc: true})
	query = applyRankingQuotaTimeRange(query, startTime, endTime)
	err := query.Find(&rows).Error
	return rows, err
}

// GetRankingQuotaBuckets 按模型和时间段聚合 token 用量。
// bucketSize 为桶大小（秒）；dayOffset 为天级桶在 Unix 纪元上的偏移（秒），
// 用于把 86400 桶边界从 UTC 对齐到指定时区的自然日（如 +8 时区传 8*3600）。
func GetRankingQuotaBuckets(startTime int64, endTime int64, bucketSize int64, dayOffset int64) ([]RankingQuotaBucket, error) {
	if bucketSize <= 0 {
		bucketSize = 3600
	}
	bucket := dbstore.DB.TimeBucket(clause.Column{Name: "created_at"}, bucketSize, dayOffset)
	var buckets []RankingQuotaBucket
	query := dbstore.DB.Table("quota_data").
		Select("model_name, ? as bucket, sum(token_used) as tokens", bucket).
		Where("? <> ''", clause.Column{Name: "model_name"})
	query = applyRankingQuotaTimeRange(query, startTime, endTime)
	if err := query.
		Group("model_name", bucket).
		Having("sum(token_used) > 0").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "bucket"}}).
		Find(&buckets).Error; err != nil {
		return nil, err
	}
	return buckets, nil
}

func applyRankingQuotaTimeRange(query *dbstore.Handle, startTime int64, endTime int64) *dbstore.Handle {
	if startTime > 0 {
		query = query.Where("created_at >= ?", startTime)
	}
	if endTime > 0 {
		query = query.Where("created_at <= ?", endTime)
	}
	return query
}

// GetRankingPlatformTotals 按客户端平台聚合 token 用量，供热门 Agent 排行使用。
// 空串 platform 为未识别流量，不参与排行。
func GetRankingPlatformTotals(startTime int64, endTime int64) ([]RankingPlatformTotal, error) {
	var rows []RankingPlatformTotal
	query := dbstore.DB.Table("quota_data").
		Select("platform, sum(token_used) as total_tokens").
		Where("? <> ''", clause.Column{Name: "platform"}).
		Group("platform").
		Having("sum(token_used) > 0").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "total_tokens"}, Desc: true})
	query = applyRankingQuotaTimeRange(query, startTime, endTime)
	err := query.Find(&rows).Error
	return rows, err
}

// GetRankingPlatformBuckets 按客户端平台和时间段聚合 token 用量，
// bucketSize 与 dayOffset 语义同 GetRankingQuotaBuckets。
func GetRankingPlatformBuckets(startTime int64, endTime int64, bucketSize int64, dayOffset int64) ([]RankingPlatformBucket, error) {
	if bucketSize <= 0 {
		bucketSize = 3600
	}
	bucket := dbstore.DB.TimeBucket(clause.Column{Name: "created_at"}, bucketSize, dayOffset)
	var buckets []RankingPlatformBucket
	query := dbstore.DB.Table("quota_data").
		Select("platform, ? as bucket, sum(token_used) as tokens", bucket).
		Where("? <> ''", clause.Column{Name: "platform"})
	query = applyRankingQuotaTimeRange(query, startTime, endTime)
	if err := query.
		Group("platform", bucket).
		Having("sum(token_used) > 0").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "bucket"}}).
		Find(&buckets).Error; err != nil {
		return nil, err
	}
	return buckets, nil
}
