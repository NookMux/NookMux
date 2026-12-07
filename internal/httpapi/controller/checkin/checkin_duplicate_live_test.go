package checkincontroller_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	checkinstore "github.com/NookMux/NookMux/internal/store/checkin"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// bootCheckinControllerStore 清空当前库并走生产启动路径建出主库表与日志库表，日志库与主库同库；
// 打开签到并把奖励固定为 award。
func bootCheckinControllerStore(t *testing.T, award int) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	setting := operation.GetCheckinSetting()
	previous := *setting
	setting.Enabled, setting.MinQuota, setting.MaxQuota = true, award, award
	t.Cleanup(func() { *setting = previous })
}

// insertTodayCheckinRecord 以 map 行直接写入用户 userID 当天的签到记录，代表另一个请求抢先完成的
// 签到。
func insertTodayCheckinRecord(t *testing.T, userID int) {
	t.Helper()

	row := map[string]any{
		"user_id": userID, "checkin_date": time.Now().Format("2006-01-02"),
		"quota_awarded": 1, "created_at": time.Now().Unix(),
	}
	if err := dbstore.DB.Model(&checkinstore.Checkin{}).Create(row).Error; err != nil {
		t.Errorf("写入用户 %d 当天的签到记录失败: %v", userID, err)
	}
}

// countCheckinRecords 返回用户 userID 名下的签到记录条数。
func countCheckinRecords(t *testing.T, userID int) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&checkinstore.Checkin{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 的签到记录失败: %v", userID, err)
	}
	return count
}

// countCheckinUserLogs 返回日志库里用户 userID 名下的操作日志条数。
func countCheckinUserLogs(t *testing.T, userID int) int64 {
	t.Helper()

	var count int64
	if err := dbstore.LOG_DB.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 的操作日志失败: %v", userID, err)
	}
	return count
}

// TestLiveDuplicateCheckinTellsAlreadyChecked 在真实库上并发重复签到：签到前的检查之后另一个请求
// 抢先写入了当天的签到记录，本次写入撞上签到记录的唯一索引。接口按失败回应，提示与当天已签到
// 相同，不产生系统错误日志；用户名下只留下抢先写入的那一条签到记录，余额不变，也没有签到的
// 操作日志。
func TestLiveDuplicateCheckinTellsAlreadyChecked(t *testing.T) {
	const award = 5000
	bootCheckinControllerStore(t, award)
	logs := testsupport.CaptureSysError(t)
	userID := insertCheckinUser(t, "checkin-duplicate-live")
	stop := testsupport.AfterRead(t, testsupport.NthReadOf("checkins", 1), func() {
		insertTodayCheckinRecord(t, userID)
	})

	testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinAlreadyChecked)
	stop()
	assertNoSysError(t, logs, "并发重复签到")

	if count := countCheckinRecords(t, userID); count != 1 {
		t.Errorf("并发重复签到之后用户名下有 %d 条签到记录, want 只留下抢先写入的 1 条", count)
	}
	var quotas []int
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Pluck("quota", &quotas).Error; err != nil {
		t.Fatalf("读回用户 %d 的余额失败: %v", userID, err)
	}
	if len(quotas) != 1 || quotas[0] != 0 {
		t.Errorf("并发重复签到之后余额 = %v, want 0（撞上唯一索引的签到不发放额度）", quotas)
	}
	if count := countCheckinUserLogs(t, userID); count != 0 {
		t.Errorf("并发重复签到之后用户名下有 %d 条操作日志, want 0", count)
	}

	// 当天已经签到之后再签到：提示相同，同样不产生系统错误日志。
	testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinAlreadyChecked)
	assertNoSysError(t, logs, "当天已签到")
}
