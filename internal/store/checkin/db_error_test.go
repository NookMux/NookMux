package checkinstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/store/checkin"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// openCheckinErrorStore 用 SQLite 准备本文件断言用到的表，打开签到并把奖励固定为 award。
func openCheckinErrorStore(t *testing.T, award int) {
	t.Helper()

	testsupport.OpenTestDB(t, &checkinstore.Checkin{}, &userstore.User{})
	setting := operation.GetCheckinSetting()
	previous := *setting
	setting.Enabled, setting.MinQuota, setting.MaxQuota = true, award, award
	t.Cleanup(func() { *setting = previous })
}

// assertCheckinStatsReportQueryFailure 签到统计的四项查询——本月记录、今天是否已签到、累计
// 签到次数、累计获得额度——任一出错都返回错误，不把出错当成没有记录。
func assertCheckinStatsReportQueryFailure(t *testing.T, award int) {
	t.Helper()

	id := insertUser(t, "stats-failure")
	if _, err := checkinstore.UserCheckin(id); err != nil {
		t.Fatalf("签到失败: %v", err)
	}
	month := time.Now().Format("2006-01")

	for read := 1; read <= 4; read++ {
		stop := testsupport.FailReads(t, testsupport.NthReadOf("checkins", read))
		stats, err := checkinstore.GetUserCheckinStats(id, month)
		stop()
		if stats != nil || !errors.Is(err, testsupport.FaultError) {
			t.Errorf("第 %d 次读取出错时签到统计 = %v, %v, want nil 与注入的数据库错误", read, stats, err)
		}
	}

	stats, err := checkinstore.GetUserCheckinStats(id, month)
	if err != nil {
		t.Fatalf("读取正常时签到统计失败: %v", err)
	}
	want := map[string]any{
		"total_quota":      int64(award),
		"total_checkins":   int64(1),
		"checkin_count":    1,
		"checked_in_today": true,
	}
	for key, value := range want {
		if stats[key] != value {
			t.Errorf("读取正常时签到统计 %s = %v, want %v", key, stats[key], value)
		}
	}
	if records, ok := stats["records"].([]checkinstore.CheckinRecord); !ok || len(records) != 1 {
		t.Errorf("读取正常时本月签到记录 = %v, want 一条", stats["records"])
	}
}

func TestCheckinStatsReportQueryFailure(t *testing.T) {
	const award = 5000
	openCheckinErrorStore(t, award)
	assertCheckinStatsReportQueryFailure(t, award)
}
