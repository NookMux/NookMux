package redemptionstore_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	redemptionstore "github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// openRedemptionErrorStore 用 SQLite 准备本文件断言用到的表。
func openRedemptionErrorStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &redemptionstore.Redemption{}, &userstore.User{}, &logstore.Log{})
}

// assertRedeemReportsLookupFailure 兑换时读出兑换码失败：兑换失败、不发放额度、兑换码保持
// 有效，系统日志记录数据库错误本身；读取正常时照常兑换。
func assertRedeemReportsLookupFailure(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "redeem-lookup-failure", nil)
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(1, 1, common.RedemptionCodeStatusEnabled, 0, nil))
	const key = "00000000000000000000000000000001"
	userQuota := func() int {
		t.Helper()

		var quotas []int
		if err := dbstore.DB.Model(&userstore.User{}).Where("id = ?", userID).Pluck("quota", &quotas).Error; err != nil {
			t.Fatalf("读回用户额度失败: %v", err)
		}
		if len(quotas) != 1 {
			t.Fatalf("用户 %d 的额度行 = %v, want 恰好一行", userID, quotas)
		}
		return quotas[0]
	}

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, testsupport.TableOf("redemptions"))
	_, err := redemptionstore.Redeem(key, userID)
	stop()
	if !errors.Is(err, redemptionstore.ErrRedeemFailed) {
		t.Fatalf("读出兑换码失败时错误 = %v, want ErrRedeemFailed", err)
	}
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("读出兑换码失败后系统日志没有记录数据库错误本身，日志: %s", logs.String())
	}
	if quota := userQuota(); quota != 0 {
		t.Errorf("读出兑换码失败后用户额度 = %d, want 0", quota)
	}

	if quota, err := redemptionstore.Redeem(key, userID); err != nil || quota != 100 {
		t.Fatalf("读取正常时兑换: 额度 %d, err %v, want 100, nil", quota, err)
	}
	if quota := userQuota(); quota != 100 {
		t.Errorf("读取正常时兑换后用户额度 = %d, want 100", quota)
	}
}

// assertRedemptionListsReportQueryFailure 兑换码列表与搜索的总数、当前页两条查询任一出错都
// 返回错误。
func assertRedemptionListsReportQueryFailure(t *testing.T) {
	t.Helper()

	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(1, 1, common.RedemptionCodeStatusEnabled, 0, nil))

	lists := []struct {
		name string
		call func() (int, error)
	}{
		{"GetAllRedemptions", func() (int, error) {
			redemptions, total, err := redemptionstore.GetAllRedemptions(0, 20)
			return len(redemptions) + int(total), err
		}},
		{"SearchRedemptions", func() (int, error) {
			redemptions, total, err := redemptionstore.SearchRedemptions("1", 0, 20)
			return len(redemptions) + int(total), err
		}},
	}
	for _, tc := range lists {
		t.Run(tc.name, func(t *testing.T) {
			// 读取正常时拿到 1 条记录，总数为 1。
			if got, err := tc.call(); err != nil || got != 2 {
				t.Fatalf("读取正常时 %s 返回 %d, %v, want 2, nil", tc.name, got, err)
			}

			// 总数与当前页依次是对 redemptions 表的第 1、2 次读取。
			for read := 1; read <= 2; read++ {
				stop := testsupport.FailReads(t, testsupport.NthReadOf("redemptions", read))
				_, err := tc.call()
				stop()
				if !errors.Is(err, testsupport.FaultError) {
					t.Errorf("第 %d 次读取出错时 %s 的错误 = %v, want 注入的数据库错误", read, tc.name, err)
				}
			}
		})
	}
}

func TestRedeemReportsLookupFailure(t *testing.T) {
	openRedemptionErrorStore(t)
	assertRedeemReportsLookupFailure(t)
}

func TestRedemptionListsReportQueryFailure(t *testing.T) {
	openRedemptionErrorStore(t)
	assertRedemptionListsReportQueryFailure(t)
}
