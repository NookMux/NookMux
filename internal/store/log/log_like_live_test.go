package logstore_test

import (
	"fmt"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// likeFilterLogRows 是 LIKE 筛选用例写入日志库的日志。content 是「日志-序号」，用于辨认行；
// 各行的模型名、IP、User-Agent、X-Title、Referer 里，带特殊字符（_、%、!）的值与另一个只差
// 这个字符的值成对出现，特殊字符一旦被当成通配符或转义序列，筛选结果就会多出一行或换一行。
func likeFilterLogRows() []map[string]any {
	base := int64(1_700_000_000)
	row := func(index int, modelName, ip, ua, xTitle, httpReferer string, quota int) map[string]any {
		return map[string]any{
			"user_id":           1,
			"username":          "like",
			"created_at":        base + int64(index),
			"type":              logstore.LogTypeConsume,
			"content":           fmt.Sprintf("日志-%d", index),
			"model_name":        modelName,
			"quota":             quota,
			"prompt_tokens":     1,
			"completion_tokens": 1,
			"ip":                ip,
			"ua":                ua,
			"x_title":           xTitle,
			"http_referer":      httpReferer,
			"token_name":        "探针令牌",
			"channel_id":        1,
			"group":             "default",
			"other":             "{}",
		}
	}
	return []map[string]any{
		row(1, "gpt-4_1", "10.0.0.1_x", "Agent/1.0_x", "50%off", "https://a!b.example/", 1),
		row(2, "gpt-4x1", "10.0.0.1Ax", "Agent/1.0Ax", "50 off", "https://ab.example/", 10),
		row(3, "50%gpt", "172.16.0.1", "Other/2.0", "plain", "https://plain.example/", 100),
		row(4, "gpt!4", "192.168.0.1", "Third/3.0", "simple", "https://simple.example/", 1000),
		row(5, "501gpt", "10.1.0.1", "Fifth/5.0", "plain", "https://fifth.example/", 10000),
	}
}

// adminLogContents 返回管理端日志列表在给定筛选条件下的 content 序列；modelName 为空时不按模型名筛选。
func adminLogContents(t *testing.T, modelName, ip, ua, xTitle, httpReferer string) []string {
	t.Helper()

	logs, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, 0, 0, modelName, "", "", 0, 100, 0, "", "", "", ip, ua, xTitle, httpReferer)
	require.NoError(t, err)
	require.Len(t, logs, int(total), "total 必须等于返回的条数")
	return mixedLogContents(logs)
}

// assertLogLikeFiltersMatchLiterally 断言日志列表与统计里的 LIKE 筛选按字面匹配：模型名整值相等，
// IP、User-Agent、X-Title、Referer 包含字面子串；筛选词里的 _、%、! 都是普通字符。
func assertLogLikeFiltersMatchLiterally(t *testing.T) {
	t.Helper()

	storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, likeFilterLogRows())
	all := []string{"日志-5", "日志-4", "日志-3", "日志-2", "日志-1"}

	assert.Equal(t, all, adminLogContents(t, "", "", "", "", ""), "不带筛选条件时返回全部日志")

	for _, tc := range []struct {
		name      string
		modelName string
		want      string
	}{
		{"下划线", "gpt-4_1", "日志-1"},
		{"百分号", "50%gpt", "日志-3"},
		{"转义字符", "gpt!4", "日志-4"},
	} {
		assert.Equal(t, []string{tc.want}, adminLogContents(t, tc.modelName, "", "", "", ""),
			"按模型名筛选：模型名里的%s是普通字符", tc.name)
	}

	for _, tc := range []struct {
		name        string
		ip          string
		ua          string
		xTitle      string
		httpReferer string
	}{
		{"IP", "10.0.0.1_x", "", "", ""},
		{"User-Agent", "", "1.0_x", "", ""},
		{"X-Title", "", "", "50%off", ""},
		{"Referer", "", "", "", "a!b"},
	} {
		assert.Equal(t, []string{"日志-1"}, adminLogContents(t, "", tc.ip, tc.ua, tc.xTitle, tc.httpReferer),
			"按%s筛选：筛选词里的特殊字符是普通字符", tc.name)

		logs, _, err := logstore.GetUserLogs(1, logstore.LogTypeUnknown, 0, 0, "", "", 0, 100, "", "", "", tc.ip, tc.ua, tc.xTitle, tc.httpReferer)
		require.NoError(t, err)
		assert.Equal(t, []string{"日志-1"}, mixedLogContents(logs), "用户日志列表按%s筛选", tc.name)

		stat, err := logstore.SumUsedQuota(logstore.LogTypeUnknown, 0, 0, logstore.LogStatFilter{
			Ip: tc.ip, Ua: tc.ua, XTitle: tc.xTitle, HttpReferer: tc.httpReferer,
		})
		require.NoError(t, err)
		assert.Equal(t, 1, stat.Quota, "用量统计按%s筛选后只剩日志-1", tc.name)
		assert.Equal(t, 1, stat.SuccessCount, "用量统计按%s筛选后的成功次数", tc.name)
	}
}

// TestLiveLogLikeFiltersMatchLiterally 日志列表与统计的 LIKE 筛选在当前库上按字面匹配。
func TestLiveLogLikeFiltersMatchLiterally(t *testing.T) {
	bootLogStore(t)

	assertLogLikeFiltersMatchLiterally(t)
}
