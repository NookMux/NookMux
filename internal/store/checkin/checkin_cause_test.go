package checkinstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	checkinstore "github.com/NookMux/NookMux/internal/store/checkin"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// insertTodayCheckin 以 map 行直接写入用户当天的签到记录，代表另一个请求抢先完成的签到。
func insertTodayCheckin(t *testing.T, userID int) {
	t.Helper()

	row := map[string]any{
		"user_id":       userID,
		"checkin_date":  time.Now().Format("2006-01-02"),
		"quota_awarded": 1,
		"created_at":    time.Now().Unix(),
	}
	if err := dbstore.DB.Model(&checkinstore.Checkin{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %d 当天的签到记录失败: %v", userID, err)
	}
}

// assertCheckinErrorsCarryCause 签到落库出错时返回的错误既保留签到自己的错误类别，又带着出错
// 的原因：写入签到记录出错返回 ErrCheckinFailed，更新额度出错返回 ErrCheckinUpdateQuotaFailed，
// 两者的错误链里都能找到注入的数据库错误；并发重复签到时写入撞上唯一索引，错误链里的原因是
// 唯一约束被违反。三种情况下签到都不留下痕迹：没有多出来的签到记录，余额不变。
func assertCheckinErrorsCarryCause(t *testing.T) {
	t.Helper()

	t.Run("写入签到记录出错", func(t *testing.T) {
		userID := insertUser(t, "checkin-create-failure")
		stop := testsupport.FailCreates(t, testsupport.TableOf("checkins"))
		defer stop()

		if _, err := checkinstore.UserCheckin(userID); !errors.Is(err, checkinstore.ErrCheckinFailed) || !errors.Is(err, testsupport.FaultError) {
			t.Errorf("写入签到记录出错时返回 %v, want 同时包含 ErrCheckinFailed 与出错原因的错误", err)
		}
		if count := checkinCount(t, userID); count != 0 {
			t.Errorf("写入签到记录出错之后留下了 %d 条签到记录, want 0", count)
		}
		if quota := userQuota(t, userID); quota != 0 {
			t.Errorf("写入签到记录出错之后余额 = %d, want 0", quota)
		}
	})

	t.Run("更新额度出错", func(t *testing.T) {
		userID := insertUser(t, "checkin-quota-failure")
		stop := testsupport.FailUpdates(t, testsupport.TableOf("users"))
		defer stop()

		if _, err := checkinstore.UserCheckin(userID); !errors.Is(err, checkinstore.ErrCheckinUpdateQuotaFailed) || !errors.Is(err, testsupport.FaultError) {
			t.Errorf("更新额度出错时返回 %v, want 同时包含 ErrCheckinUpdateQuotaFailed 与出错原因的错误", err)
		}
		if count := checkinCount(t, userID); count != 0 {
			t.Errorf("更新额度出错之后留下了 %d 条签到记录, want 0", count)
		}
		if quota := userQuota(t, userID); quota != 0 {
			t.Errorf("更新额度出错之后余额 = %d, want 0", quota)
		}
	})

	t.Run("并发重复签到", func(t *testing.T) {
		userID := insertUser(t, "checkin-duplicate")
		// 签到前的检查读出「今天还没有签到记录」之后，另一个请求抢先写入了当天的签到记录。
		stop := testsupport.AfterRead(t, testsupport.NthReadOf("checkins", 1), func() {
			insertTodayCheckin(t, userID)
		})
		defer stop()

		if _, err := checkinstore.UserCheckin(userID); !errors.Is(err, checkinstore.ErrCheckinFailed) || !dbstore.IsUniqueViolation(err) {
			t.Errorf("并发重复签到时返回 %v, want 同时包含 ErrCheckinFailed 与唯一约束被违反的错误", err)
		}
		if count := checkinCount(t, userID); count != 1 {
			t.Errorf("并发重复签到之后留下了 %d 条签到记录, want 只留下抢先写入的 1 条", count)
		}
		if quota := userQuota(t, userID); quota != 0 {
			t.Errorf("并发重复签到之后余额 = %d, want 0（撞上唯一索引的签到不发放额度）", quota)
		}
	})
}

// assertCheckinCacheSyncFailureIsLogged 签到发放额度后同步用户缓存出错时，错误记入系统错误
// 日志并带着原因。
func assertCheckinCacheSyncFailureIsLogged(t *testing.T) {
	t.Helper()

	logs := testsupport.CaptureSysError(t)
	testsupport.FailUserCacheInvalidation(t)
	userID := insertUser(t, "checkin-cache-failure")

	if _, err := checkinstore.UserCheckin(userID); err != nil {
		t.Fatalf("签到失败: %v", err)
	}
	runtime.WaitRelayTasks()

	if text := logs.String(); !strings.Contains(text, testsupport.ClosedRedisClientError) {
		t.Errorf("同步用户缓存出错时的系统错误日志 = %q, want 带着出错原因 %q", text, testsupport.ClosedRedisClientError)
	}
}

func TestCheckinErrorsCarryCause(t *testing.T) {
	const award = 5000
	openCheckinErrorStore(t, award)
	assertCheckinErrorsCarryCause(t)
}

func TestCheckinCacheSyncFailureIsLogged(t *testing.T) {
	const award = 5000
	openCheckinErrorStore(t, award)
	assertCheckinCacheSyncFailureIsLogged(t)
}
