package usedatastore_test

import (
	"context"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"gorm.io/gorm/clause"
)

// quotaDataHour 是准备数据所在的整点；各查询的区间是它开始的一个小时。
const quotaDataHour = int64(1_699_999_200)

// seedQuotaDataQueries 建好内存 SQLite 并写入准备数据，返回查询区间的起点与终点。用量聚合行：alice 在 m1 模型上
// 同一个小时的两个平台各一行、另一个小时一行，bob 一行；日志行：alice 在 m1 模型上区间内三条（两条消费、一条失败）、
// 区间外一条。
func seedQuotaDataQueries(t *testing.T) (start, end int64) {
	t.Helper()
	setupQuotaDataTestDB(t)
	hour := quotaDataHour
	quotaRows := []*usedatastore.QuotaData{
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour, Count: 2, FailCount: 1, Quota: 20, TokenUsed: 200},
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "cursor", CreatedAt: hour, Count: 3, FailCount: 2, Quota: 30, TokenUsed: 300},
		{UserID: 2, Username: "bob", ModelName: "m2", Platform: "", CreatedAt: hour, Count: 5, FailCount: 0, Quota: 50, TokenUsed: 500},
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "", CreatedAt: hour + 7200, Count: 7, FailCount: 0, Quota: 70, TokenUsed: 700},
	}
	logRows := []*logstore.Log{
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 100, Type: 2, Quota: 10, PromptTokens: 5, CompletionTokens: 7},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 200, Type: 2, Quota: 15, PromptTokens: 1, CompletionTokens: 2},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 300, Type: 5},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour - 10, Type: 2, Quota: 999, PromptTokens: 999, CompletionTokens: 999},
	}
	for _, rows := range []any{quotaRows, logRows} {
		if err := dbstore.DB.Create(rows).Error; err != nil {
			t.Fatalf("写入准备数据失败: %v", err)
		}
	}
	return hour, hour + 3599
}

// assertAggregatedHour 断言 got 只有 alice 在 quotaDataHour 这个小时里 m1 模型上的一行聚合值。
func assertAggregatedHour(t *testing.T, got []*usedatastore.QuotaData) {
	t.Helper()
	if len(got) != 1 || got[0].ModelName != "m1" || got[0].CreatedAt != quotaDataHour || got[0].Count != 5 || got[0].FailCount != 3 || got[0].Quota != 50 || got[0].TokenUsed != 500 {
		t.Fatalf("alice 在这个小时里的用量聚合应为 1 行（5 次请求、3 次失败、额度 50、令牌 500），实际: %+v", got)
	}
}

// TestGetQuotaDataByUsernameAggregatesPerModelAndHour 按用户名查询用量聚合：同一模型、同一小时里各平台的行聚成一行，
// 次数、失败次数、额度与令牌数各自求和；别的模型与区间外的行不计入。
func TestGetQuotaDataByUsernameAggregatesPerModelAndHour(t *testing.T) {
	start, end := seedQuotaDataQueries(t)
	got, err := usedatastore.GetQuotaDataByUsername("alice", start, end)
	if err != nil {
		t.Fatalf("按用户名查询用量聚合失败: %v", err)
	}
	assertAggregatedHour(t, got)
}

// TestGetQuotaDataByUserIdAggregatesPerModelAndHour 按用户 ID 查询用量聚合：同一模型、同一小时里各平台的行聚成一行，
// 次数、失败次数、额度与令牌数各自求和；别的用户、别的模型与区间外的行不计入。
func TestGetQuotaDataByUserIdAggregatesPerModelAndHour(t *testing.T) {
	start, end := seedQuotaDataQueries(t)
	got, err := usedatastore.GetQuotaDataByUserId(1, start, end)
	if err != nil {
		t.Fatalf("按用户 ID 查询用量聚合失败: %v", err)
	}
	assertAggregatedHour(t, got)
}

// TestGetQuotaDataGroupByUserSumsPerUser 按用户汇总用量：每个用户一行，次数是这个用户在区间内各行的和。
func TestGetQuotaDataGroupByUserSumsPerUser(t *testing.T) {
	start, end := seedQuotaDataQueries(t)
	got, err := usedatastore.GetQuotaDataGroupByUser(start, end)
	if err != nil {
		t.Fatalf("按用户汇总用量失败: %v", err)
	}
	byUser := map[string]int{}
	for _, row := range got {
		byUser[row.Username] += row.Count
	}
	if len(byUser) != 2 || byUser["alice"] != 5 || byUser["bob"] != 5 {
		t.Fatalf("按用户汇总用量应为 alice 5 次、bob 5 次，实际: %+v", got)
	}
}

// TestDeleteQuotaDataInRangeDeletesOnlyRowsInsideRange 按区间删除用量聚合行：只删创建时间落在区间里的行，区间外的行保留。
func TestDeleteQuotaDataInRangeDeletesOnlyRowsInsideRange(t *testing.T) {
	seedQuotaDataQueries(t)
	deleted, err := usedatastore.DeleteQuotaDataInRange(context.Background(), quotaDataHour+7200, quotaDataHour+7200, 10)
	if err != nil || deleted != 1 {
		t.Fatalf("删除另一个小时里的用量聚合行: 删除 %d 行，错误 %v，应删除 1 行", deleted, err)
	}
	var remaining int64
	if err := dbstore.DB.Model(&usedatastore.QuotaData{}).Count(&remaining).Error; err != nil {
		t.Fatalf("统计用量聚合行失败: %v", err)
	}
	if remaining != 3 {
		t.Errorf("删除之后表里有 %d 行用量聚合，应为 3 行", remaining)
	}
}

// TestRecalculateQuotaDataAggregatesLogsInRange 从日志重新聚合用量：区间内每个用户、模型、小时聚成一行，次数、失败次数、
// 额度与令牌数取自区间内的日志；区间外的日志不计入。
func TestRecalculateQuotaDataAggregatesLogsInRange(t *testing.T) {
	start, end := seedQuotaDataQueries(t)
	trackTokens, byModel, byUser := usedatastore.GetQuotaDataTrackingConfig()
	t.Cleanup(func() { usedatastore.SyncQuotaDataTrackingConfig(trackTokens, byModel, byUser) })
	usedatastore.SyncQuotaDataTrackingConfig(true, true, true)
	if err := usedatastore.RecalculateQuotaData(start, end); err != nil {
		t.Fatalf("从日志重新聚合用量失败: %v", err)
	}
	var rows []*usedatastore.QuotaData
	if err := dbstore.DB.Where("? >= ? AND ? <= ?", clause.Column{Name: "created_at"}, start, clause.Column{Name: "created_at"}, end).Find(&rows).Error; err != nil {
		t.Fatalf("读回重新聚合的用量失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("重新聚合后区间内应有 1 行用量聚合，得到 %d 行: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.UserID != 1 || row.Username != "alice" || row.ModelName != "m1" || row.CreatedAt != quotaDataHour || row.Count != 2 || row.FailCount != 1 || row.Quota != 25 || row.TokenUsed != 15 {
		t.Fatalf("重新聚合的结果应为 alice 在 m1 模型上 2 次请求、1 次失败、额度 25、令牌 15，实际: %+v", row)
	}
}
