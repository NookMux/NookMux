// perfmetrics.go 是模型性能指标模型 PerfMetric 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

// PerfMetric 模型性能指标桶行。只存可增量累加的原始和，均值一律在查询层
// 做除法得出，保证多实例各自落库后在数据库端按唯一键合流不重不漏。
type PerfMetric struct {
	Id             int    `json:"id"`
	ModelName      string `json:"model_name" gorm:"size:128;uniqueIndex:uk_perf_model_group_bucket,priority:1"`
	Group          string `json:"group" gorm:"size:64;uniqueIndex:uk_perf_model_group_bucket,priority:2"`
	BucketStart    int64  `json:"bucket_start" gorm:"bigint;uniqueIndex:uk_perf_model_group_bucket,priority:3;index:idx_perf_bucket_ts"`
	RequestCount   int64  `json:"-" gorm:"default:0"`
	SuccessCount   int64  `json:"-" gorm:"default:0"`
	TotalLatencyMs int64  `json:"-" gorm:"default:0"`
	TotalFrtMs     int64  `json:"-" gorm:"default:0"`
	FrtCount       int64  `json:"-" gorm:"default:0"`
	OutputTokens   int64  `json:"-" gorm:"default:0"`
	GenerationMs   int64  `json:"-" gorm:"default:0"`
}

// perfMetricsTable 是指标桶表名；累加语句的 SET 子句引用列时带上它。
const perfMetricsTable = "perf_metrics"

func (PerfMetric) TableName() string {
	return perfMetricsTable
}
