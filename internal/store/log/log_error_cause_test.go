package logstore_test

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	logstore "github.com/NookMux/NookMux/internal/store/log"
)

// TestLogQueriesErrorsCarryCause 日志的列表与统计查询由多条读取组成，任一条出错的返回错误都带着
// 出错的原因：用户日志列表与令牌日志列表各有总数、当前页两条读取，用量统计依次有额度、
// RPM/TPM、成功次数、失败次数四条读取，实时 RPM/TPM 有一条读取。
func TestLogQueriesErrorsCarryCause(t *testing.T) {
	testsupport.OpenTestDB(t, &logstore.Log{})

	queries := []struct {
		name  string
		reads int
		call  func() error
	}{
		{"GetUserLogs", 2, func() error {
			_, _, err := logstore.GetUserLogs(1, logstore.LogTypeUnknown, 0, 0, "", "", 0, 10, "", "", "", "", "", "", "")
			return err
		}},
		{"GetLogsByTokenId", 2, func() error {
			_, _, err := logstore.GetLogsByTokenId(logstore.GetLogsByTokenIdParams{TokenId: 1, Num: 10})
			return err
		}},
		{"SumUsedQuota", 4, func() error {
			_, err := logstore.SumUsedQuota(logstore.LogTypeUnknown, 0, 0, logstore.LogStatFilter{})
			return err
		}},
		{"QueryRpmTpm", 1, func() error {
			_, _, err := logstore.QueryRpmTpm(logstore.LogStatFilter{})
			return err
		}},
	}
	for _, q := range queries {
		for read := 1; read <= q.reads; read++ {
			stop := testsupport.FailReads(t, testsupport.NthReadOf("logs", read))
			err := q.call()
			stop()
			if !errors.Is(err, testsupport.FaultError) {
				t.Errorf("%s 的第 %d 次读取出错时返回 %v, want 带着注入的数据库错误的错误", q.name, read, err)
			}
		}
		if err := q.call(); err != nil {
			t.Fatalf("读取正常时 %s 失败: %v", q.name, err)
		}
	}
}
