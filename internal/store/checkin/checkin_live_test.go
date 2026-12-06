package checkinstore_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/store/checkin"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// bootCheckin 清空当前库、按生产启动路径建出全部主库表，打开签到并把奖励固定为
// award，奖励确定下来，余额与记录才好逐项核对。
func bootCheckin(t *testing.T, award int) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	setting := operation.GetCheckinSetting()
	previous := *setting
	setting.Enabled, setting.MinQuota, setting.MaxQuota = true, award, award
	t.Cleanup(func() { *setting = previous })
}

// insertUser 以 map 行写入一个用户并返回主键。不用结构体 Create：GORM 会把结构体里
// 带 default 标签的零值替换成默认值，写入的数据会失真。
func insertUser(t *testing.T, username string) int {
	t.Helper()
	row := map[string]any{"username": username, "password": "placeholder", "display_name": username, "quota": 0}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	var id int
	if err := dbstore.DB.Model(&userstore.User{}).Select("id").
		Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Row().Scan(&id); err != nil {
		t.Fatalf("读回用户 %s 的主键失败: %v", username, err)
	}
	return id
}

// userQuota 读回用户余额。
func userQuota(t *testing.T, id int) int {
	t.Helper()
	var quota int
	if err := dbstore.DB.Model(&userstore.User{}).Select("quota").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Row().Scan(&quota); err != nil {
		t.Fatalf("读回用户 %d 的余额失败: %v", id, err)
	}
	return quota
}

// checkinCount 数出用户今天的签到记录。
func checkinCount(t *testing.T, id int) int64 {
	t.Helper()
	var count int64
	if err := dbstore.DB.Model(&checkinstore.Checkin{}).
		Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: id}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 的签到记录失败: %v", id, err)
	}
	return count
}

// TestLiveCheckinAwardsQuotaOnce 签到成功后余额恰好增加一次奖励，当天再签被拒。
func TestLiveCheckinAwardsQuotaOnce(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	id := insertUser(t, "checkin-once")

	record, err := checkinstore.UserCheckin(id)
	if err != nil {
		t.Fatalf("签到失败: %v", err)
	}
	if record.QuotaAwarded != award {
		t.Errorf("签到奖励 = %d, want %d", record.QuotaAwarded, award)
	}
	if _, err := checkinstore.UserCheckin(id); !errors.Is(err, checkinstore.ErrAlreadyCheckedInToday) {
		t.Fatalf("当天再次签到应报已签到，实际: %v", err)
	}
	if quota := userQuota(t, id); quota != award {
		t.Errorf("签到之后余额 = %d, want %d", quota, award)
	}
	if count := checkinCount(t, id); count != 1 {
		t.Errorf("签到记录数 = %d, want 1", count)
	}
}

// TestLiveCheckinConcurrentAwardsOnce 同一用户并发签到多次：恰好一次成功，余额只
// 增加一次奖励，只留下一条签到记录。
func TestLiveCheckinConcurrentAwardsOnce(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	id := insertUser(t, "checkin-concurrent")

	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := checkinstore.UserCheckin(id)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	// 输家要么在签到前的检查里发现当天已签到，要么撞上签到记录的唯一索引。
	succeeded := 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, checkinstore.ErrCheckinFailed), errors.Is(err, checkinstore.ErrAlreadyCheckedInToday):
		default:
			t.Errorf("并发签到出现了预期之外的错误: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d 次并发签到成功了 %d 次, want 1", workers, succeeded)
	}
	if quota := userQuota(t, id); quota != award {
		t.Errorf("并发签到之后余额 = %d, want %d", quota, award)
	}
	if count := checkinCount(t, id); count != 1 {
		t.Errorf("并发签到之后签到记录数 = %d, want 1", count)
	}
}

// TestLiveCheckinQuotaFailureLeavesNoRecord 额度发放失败时签到整体不成立：不留下
// 签到记录，余额不变，当天可以重新签到。删除语句与更新语句一并注入失败：签到记录
// 只能随事务回滚消失，不能依赖签到之后的另一条删除语句。
func TestLiveCheckinQuotaFailureLeavesNoRecord(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	id := insertUser(t, "checkin-failure")

	// 更新语句与删除语句一律失败。
	const failUpdate, failDelete = "live_test:fail_update", "live_test:fail_delete"
	injected := errors.New("注入的失败")
	if err := dbstore.DB.Callback().Update().Before("gorm:update").
		Register(failUpdate, func(tx *gorm.DB) { _ = tx.AddError(injected) }); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	if err := dbstore.DB.Callback().Delete().Before("gorm:delete").
		Register(failDelete, func(tx *gorm.DB) { _ = tx.AddError(injected) }); err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}
	// 回调只在第一次调用时移除：测试中途移除一次让数据库恢复可写，测试结束时
	// 的清理不再重复移除。
	failureArmed := true
	removeFailure := func() {
		if !failureArmed {
			return
		}
		failureArmed = false
		if err := dbstore.DB.Callback().Update().Remove(failUpdate); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
		if err := dbstore.DB.Callback().Delete().Remove(failDelete); err != nil {
			t.Errorf("移除删除回调失败: %v", err)
		}
	}
	t.Cleanup(removeFailure)

	if _, err := checkinstore.UserCheckin(id); !errors.Is(err, checkinstore.ErrCheckinUpdateQuotaFailed) {
		t.Fatalf("额度发放失败时签到应报更新额度失败，实际: %v", err)
	}
	if count := checkinCount(t, id); count != 0 {
		t.Errorf("额度发放失败之后仍留下 %d 条签到记录, want 0", count)
	}
	if quota := userQuota(t, id); quota != 0 {
		t.Errorf("额度发放失败之后余额 = %d, want 0", quota)
	}

	// 失败的签到没有留下痕迹：数据库恢复可写之后，当天仍能签到并只发放一次奖励。
	removeFailure()
	if _, err := checkinstore.UserCheckin(id); err != nil {
		t.Fatalf("额度发放失败之后再次签到报错: %v", err)
	}
	if count := checkinCount(t, id); count != 1 {
		t.Errorf("再次签到之后签到记录数 = %d, want 1", count)
	}
	if quota := userQuota(t, id); quota != award {
		t.Errorf("再次签到之后余额 = %d, want %d", quota, award)
	}
}
