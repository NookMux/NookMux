package userstore_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	redemptionstore "github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/NookMux/NookMux/internal/store/storetest"
	topupstore "github.com/NookMux/NookMux/internal/store/topup"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// lockProbeBusyTimeoutMs 是锁探针测试里取锁时的忙等上限（毫秒）。读取若开事务取写锁，
// 等过这么久就报 database is locked，不必等满默认的 30 秒。
const lockProbeBusyTimeoutMs = 200

// bootUserErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootUserErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// bootLockProbeStore 让主库取锁时的忙等上限为 lockProbeBusyTimeoutMs 毫秒，其余同
// bootUserErrorStore。忙等上限写进 infradb.SQLitePath 的连接参数，测试结束后复原；启动后
// 读回 PRAGMA busy_timeout，确认库确实按这个上限运行。
func bootLockProbeStore(t *testing.T) {
	t.Helper()

	previous := infradb.SQLitePath
	infradb.SQLitePath = "lock-probe.db?_pragma=busy_timeout(" + strconv.Itoa(lockProbeBusyTimeoutMs) + ")"
	t.Cleanup(func() { infradb.SQLitePath = previous })
	bootUserErrorStore(t)

	var busyTimeout int
	if err := dbstore.DB.Raw("PRAGMA busy_timeout").Scan(&busyTimeout).Error; err != nil {
		t.Fatalf("读取 busy_timeout 失败: %v", err)
	}
	if busyTimeout != lockProbeBusyTimeoutMs {
		t.Fatalf("PRAGMA busy_timeout = %d, want %d", busyTimeout, lockProbeBusyTimeoutMs)
	}
}

func TestLiveUserFillReportsQueryFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertUserFillReportsQueryFailure(t)
}

func TestLiveUserIdentityTakenReportsQueryFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertUserIdentityTakenReportsQueryFailure(t)
}

func TestLiveUserUpdateStopsOnLoadFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertUserUpdateStopsOnLoadFailure(t)
}

func TestLiveUserRootLookups(t *testing.T) {
	bootUserErrorStore(t)
	assertUserRootLookups(t)
}

func TestLiveUserRootLookupsWithoutRoot(t *testing.T) {
	bootUserErrorStore(t)
	assertUserRootLookupsWithoutRoot(t)
}

func TestLiveUserRootLookupsReportQueryFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertUserRootLookupsReportQueryFailure(t)
}

func TestLiveUserListsReportQueryFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertUserListsReportQueryFailure(t)
}

// listResult 是一次列表读取的结果：当前页的条数与总数。
type listResult struct {
	items int
	total int
}

// TestLiveListReadsDoNotTakeWriteLock SQLite 上一个连接的事务持有写锁期间，用户、充值订单
// 与兑换码的列表读取照常完成并读到已提交的数据：这些读取不开事务、不取写锁，不排在
// 进行中的写事务后面。
func TestLiveListReadsDoNotTakeWriteLock(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindSQLite {
		t.Skip("只测量 SQLite 上的锁")
	}
	bootLockProbeStore(t)

	const committedQuota = 1
	userID := testsupport.SeedUser(t, "lock-probe", map[string]any{"quota": committedQuota, "display_name": "锁探针"})
	const tradeNo = "lock-probe-order"
	if err := dbstore.DB.Model(&topupstore.TopUp{}).Create(map[string]any{
		"user_id":          userID,
		"amount":           2,
		"money":            9.99,
		"trade_no":         tradeNo,
		"payment_method":   topupstore.PaymentMethodStripe,
		"payment_provider": topupstore.PaymentProviderStripe,
		"create_time":      time.Now().Unix(),
		"status":           common.TopUpStatusPending,
	}).Error; err != nil {
		t.Fatalf("写入订单失败: %v", err)
	}
	if err := dbstore.DB.Model(&redemptionstore.Redemption{}).Create(map[string]any{
		"user_id":      userID,
		"key":          "lock-probe-redemption-0000000000001",
		"status":       common.RedemptionCodeStatusEnabled,
		"name":         "锁探针",
		"quota":        100,
		"created_time": time.Now().Unix(),
	}).Error; err != nil {
		t.Fatalf("写入兑换码失败: %v", err)
	}

	sqlDB, err := dbstore.DB.SQLDB()
	if err != nil {
		t.Fatalf("取主库连接池失败: %v", err)
	}
	ctx := context.Background()
	holder, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("取持锁连接失败: %v", err)
	}
	defer holder.Close()
	lockTx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("开启持锁事务失败: %v", err)
	}
	// 断言失败时测试提前结束，持锁的事务在这里收尾；正常路径上随后已回滚。
	t.Cleanup(func() { _ = lockTx.Rollback() })
	// 事务在 BEGIN 时取写锁，这次写入让锁一直持有到事务结束。
	if _, err := lockTx.ExecContext(ctx, "UPDATE users SET quota = quota + 1 WHERE id = ?", userID); err != nil {
		t.Fatalf("持锁事务写入失败: %v", err)
	}

	pageInfo := func() *common.PageInfo { return &common.PageInfo{Page: 1, PageSize: 20} }
	oneRow := listResult{items: 1, total: 1}
	reads := []struct {
		name string
		want listResult
		call func() (listResult, error)
	}{
		{"GetAllUsers", oneRow, func() (listResult, error) {
			users, total, err := userstore.GetAllUsers(pageInfo())
			for _, user := range users {
				if user.Quota != committedQuota {
					t.Errorf("GetAllUsers 读到的余额 = %d, want 已提交的 %d", user.Quota, committedQuota)
				}
			}
			return listResult{len(users), int(total)}, err
		}},
		{"SearchUsers", oneRow, func() (listResult, error) {
			users, total, err := userstore.SearchUsers("lock-probe", "", "", 0, 20)
			return listResult{len(users), int(total)}, err
		}},
		{"SearchUsersAdvanced", oneRow, func() (listResult, error) {
			users, total, err := userstore.SearchUsersAdvanced("", "", "", "", "", "", "", "", 0, 20)
			return listResult{len(users), int(total)}, err
		}},
		{"GetAllTopUps", oneRow, func() (listResult, error) {
			orders, total, err := topupstore.GetAllTopUps(pageInfo())
			return listResult{len(orders), int(total)}, err
		}},
		{"GetUserTopUps", oneRow, func() (listResult, error) {
			orders, total, err := topupstore.GetUserTopUps(userID, pageInfo())
			return listResult{len(orders), int(total)}, err
		}},
		{"SearchAllTopUps", oneRow, func() (listResult, error) {
			orders, total, err := topupstore.SearchAllTopUps(tradeNo, pageInfo())
			return listResult{len(orders), int(total)}, err
		}},
		{"SearchUserTopUps", oneRow, func() (listResult, error) {
			orders, total, err := topupstore.SearchUserTopUps(userID, tradeNo, pageInfo())
			return listResult{len(orders), int(total)}, err
		}},
		{"GetAllRedemptions", oneRow, func() (listResult, error) {
			redemptions, total, err := redemptionstore.GetAllRedemptions(0, 20)
			return listResult{len(redemptions), int(total)}, err
		}},
		{"SearchRedemptions", oneRow, func() (listResult, error) {
			redemptions, total, err := redemptionstore.SearchRedemptions("锁", 0, 20)
			return listResult{len(redemptions), int(total)}, err
		}},
	}
	for _, read := range reads {
		start := time.Now()
		got, err := read.call()
		elapsed := time.Since(start)
		if err != nil {
			t.Errorf("%s 在写锁被占用时报错: %v（用时 %v）", read.name, err, elapsed.Round(time.Millisecond))
			continue
		}
		if got != read.want {
			t.Errorf("%s 在写锁被占用时返回 %d 条、总数 %d, want %d 条、总数 %d", read.name, got.items, got.total, read.want.items, read.want.total)
		}
		if elapsed > 2*time.Second {
			t.Errorf("%s 在写锁被占用时用了 %v，读取不应等写锁释放", read.name, elapsed.Round(time.Millisecond))
		}
	}

	if err := lockTx.Rollback(); err != nil {
		t.Fatalf("回滚持锁事务失败: %v", err)
	}
	if user, found := testsupport.LoadUser(t, userID); !found || user.Quota != committedQuota {
		t.Errorf("持锁事务回滚后余额 = %d（用户存在 %v）, want %d", user.Quota, found, committedQuota)
	}
}
