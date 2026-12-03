package perfmetricsstore

import (
	"testing"
)

// TestGetPerfMetricBucketsAggregatesPerBucket 按模型与分组集合查询逐桶聚合：窗口内属于这些分组的桶各返回一行，别的
// 分组与窗口外的桶不计入，请求数是各桶之和。
func TestGetPerfMetricBucketsAggregatesPerBucket(t *testing.T) {
	resetPerfMetricsState(t)
	handle := openPerfMetricsTestDB(t)
	const hour = int64(1_699_999_200) // 整点
	rows := []*PerfMetric{
		{ModelName: "m", Group: "default", BucketStart: hour, RequestCount: 3, SuccessCount: 3},
		{ModelName: "m", Group: "default", BucketStart: hour + 60, RequestCount: 4, SuccessCount: 1},
		{ModelName: "m", Group: "other", BucketStart: hour, RequestCount: 100, SuccessCount: 100},
		{ModelName: "m", Group: "default", BucketStart: hour + 7200, RequestCount: 100, SuccessCount: 100},
	}
	if err := handle.Create(rows).Error; err != nil {
		t.Fatalf("写入准备数据失败: %v", err)
	}
	got, err := GetPerfMetricBuckets("m", []string{"default"}, hour, hour+3599)
	if err != nil {
		t.Fatalf("查询模型性能指标分桶失败: %v", err)
	}
	var requests int64
	for _, row := range got {
		requests += row.RequestCount
	}
	if len(got) != 2 || requests != 7 {
		t.Fatalf("查询模型性能指标分桶应为 2 个桶、共 7 次请求，实际: %+v", got)
	}
}
