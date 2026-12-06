package topupstore_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/topup"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// topUpCallerIp 充值日志里调用方 IP 的测试取值（TEST-NET-2 保留网段）。
const topUpCallerIp = "198.51.100.7"

// bootTopUpTestStore 清空当前库、走生产启动路径建表（日志库与主库同库），
// 并把入账换算与缓存开关固定为测试取值，测试结束时复原。
func bootTopUpTestStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}

	previousQuotaPerUnit, previousRedis, previousMemoryCache := common.QuotaPerUnit, redis.RedisEnabled, common.MemoryCacheEnabled
	t.Cleanup(func() {
		common.QuotaPerUnit, redis.RedisEnabled, common.MemoryCacheEnabled = previousQuotaPerUnit, previousRedis, previousMemoryCache
	})
	// 入账额度 = 美元数 × 100，断言用整数。
	common.QuotaPerUnit = 100
	redis.RedisEnabled = false
	common.MemoryCacheEnabled = false
}

// seedTopUpUser 以 map 行写入一个用户并返回自增主键。
func seedTopUpUser(t *testing.T, username string) int {
	t.Helper()
	err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username":     username,
		"password":     "placeholder",
		"display_name": username,
		"role":         common.RoleCommonUser,
		"status":       common.UserStatusEnabled,
		"quota":        0,
		"auth_version": 1,
	}).Error
	if err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回用户 %s 的主键失败: %v", username, err)
	}
	if len(ids) != 1 {
		t.Fatalf("用户 %s 的主键 = %v, want 恰好一个", username, ids)
	}
	return ids[0]
}

// seedTopUpOrder 以 map 行写入一张订单。
func seedTopUpOrder(t *testing.T, userId int, tradeNo string, provider string, method string, money float64, amount int64, status string) {
	t.Helper()
	err := dbstore.DB.Model(&topupstore.TopUp{}).Create(map[string]any{
		"user_id":          userId,
		"amount":           amount,
		"money":            money,
		"trade_no":         tradeNo,
		"payment_method":   method,
		"payment_provider": provider,
		"create_time":      time.Now().Unix(),
		"status":           status,
	}).Error
	if err != nil {
		t.Fatalf("写入订单 %s 失败: %v", tradeNo, err)
	}
}

// topUpStatus 读回一张订单的状态；订单不存在时判测试失败。
func topUpStatus(t *testing.T, tradeNo string) string {
	t.Helper()
	order, err := topupstore.GetTopUpByTradeNo(tradeNo)
	if err != nil {
		t.Fatalf("查询订单 %s 失败: %v", tradeNo, err)
	}
	if order == nil {
		t.Fatalf("订单 %s 不存在", tradeNo)
	}
	return order.Status
}

// topUpUserQuota 读回用户额度。
func topUpUserQuota(t *testing.T, userId int) int {
	t.Helper()
	var quotas []int
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Pluck("quota", &quotas).Error; err != nil {
		t.Fatalf("读回用户 %d 的额度失败: %v", userId, err)
	}
	if len(quotas) != 1 {
		t.Fatalf("用户 %d 的额度行 = %v, want 恰好一行", userId, quotas)
	}
	return quotas[0]
}

// topUpTradeNos 返回一批订单的订单号，保持调用方给出的顺序。
func topUpTradeNos(orders []*topupstore.TopUp) []string {
	out := make([]string, 0, len(orders))
	for _, order := range orders {
		out = append(out, order.TradeNo)
	}
	return out
}

// TestLiveTopUpOrderByTradeNo 充值订单按订单号的查询：回调入账、管理员补单
// 与按订单号搜索在各库上按订单号定位到正确的行。
func TestLiveTopUpOrderByTradeNo(t *testing.T) {
	bootTopUpTestStore(t)

	userId := seedTopUpUser(t, "充值用户")
	const (
		tradePending  = "live-pending-stripe"
		tradeRecharge = "live-recharge-stripe"
		tradeEpay     = "live-epay-alipay"
		tradeManual   = "live-manual-alipay"
		tradeDone     = "live-manual-done"
		tradeExpired  = "live-manual-expired"
	)
	seedTopUpOrder(t, userId, tradePending, topupstore.PaymentProviderStripe, topupstore.PaymentMethodStripe, 9.99, 2, common.TopUpStatusPending)
	seedTopUpOrder(t, userId, tradeRecharge, topupstore.PaymentProviderStripe, topupstore.PaymentMethodStripe, 9.99, 2, common.TopUpStatusPending)
	seedTopUpOrder(t, userId, tradeEpay, topupstore.PaymentProviderEpay, "alipay", 9.99, 2, common.TopUpStatusPending)
	seedTopUpOrder(t, userId, tradeManual, topupstore.PaymentProviderEpay, "alipay", 9.99, 3, common.TopUpStatusPending)
	seedTopUpOrder(t, userId, tradeDone, topupstore.PaymentProviderEpay, "alipay", 9.99, 3, common.TopUpStatusSuccess)
	seedTopUpOrder(t, userId, tradeExpired, topupstore.PaymentProviderEpay, "alipay", 9.99, 3, common.TopUpStatusExpired)

	t.Run("UpdatePendingTopUpStatus 只翻转订单状态", func(t *testing.T) {
		if err := topupstore.UpdatePendingTopUpStatus(tradePending, topupstore.PaymentProviderStripe, common.TopUpStatusSuccess); err != nil {
			t.Fatalf("UpdatePendingTopUpStatus 失败: %v", err)
		}
		if got := topUpStatus(t, tradePending); got != common.TopUpStatusSuccess {
			t.Fatalf("订单状态 = %q, want %q", got, common.TopUpStatusSuccess)
		}
		if got := topUpUserQuota(t, userId); got != 0 {
			t.Fatalf("用户额度 = %d, want 0", got)
		}
		if err := topupstore.UpdatePendingTopUpStatus(tradePending, topupstore.PaymentProviderStripe, common.TopUpStatusSuccess); !errors.Is(err, topupstore.ErrTopUpStatusInvalid) {
			t.Fatalf("重复翻转的错误 = %v, want ErrTopUpStatusInvalid", err)
		}
		if err := topupstore.UpdatePendingTopUpStatus("live-missing", topupstore.PaymentProviderStripe, common.TopUpStatusSuccess); !errors.Is(err, topupstore.ErrTopUpNotFound) {
			t.Fatalf("订单不存在的错误 = %v, want ErrTopUpNotFound", err)
		}
	})

	t.Run("Recharge 按 Stripe 订单入账", func(t *testing.T) {
		if err := topupstore.Recharge(tradeRecharge, "cus_live", topUpCallerIp); err != nil {
			t.Fatalf("Recharge 失败: %v", err)
		}
		if got := topUpStatus(t, tradeRecharge); got != common.TopUpStatusSuccess {
			t.Fatalf("订单状态 = %q, want %q", got, common.TopUpStatusSuccess)
		}
		// 入账额度 = Money × 100。
		if got := topUpUserQuota(t, userId); got != 999 {
			t.Fatalf("用户额度 = %d, want 999", got)
		}
		var customers []string
		if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Pluck("stripe_customer", &customers).Error; err != nil {
			t.Fatalf("读回 stripe_customer 失败: %v", err)
		}
		if !slices.Equal(customers, []string{"cus_live"}) {
			t.Fatalf("stripe_customer = %q, want cus_live", customers)
		}
		if err := topupstore.Recharge(tradeRecharge, "cus_live", topUpCallerIp); !errors.Is(err, topupstore.ErrTopUpStatusInvalid) {
			t.Fatalf("重复入账的错误 = %v, want ErrTopUpStatusInvalid", err)
		}
		if err := topupstore.Recharge("live-missing", "cus_live", topUpCallerIp); !errors.Is(err, topupstore.ErrTopUpNotFound) {
			t.Fatalf("订单不存在的错误 = %v, want ErrTopUpNotFound", err)
		}
		if err := topupstore.Recharge(tradeEpay, "cus_live", topUpCallerIp); err == nil {
			t.Fatal("对易支付订单调用 Recharge 没有报错")
		}
	})

	t.Run("CompleteEpayTopUp 按易支付订单入账", func(t *testing.T) {
		if err := topupstore.CompleteEpayTopUp(tradeEpay, "alipay", "9.99", topUpCallerIp); err != nil {
			t.Fatalf("CompleteEpayTopUp 失败: %v", err)
		}
		if got := topUpStatus(t, tradeEpay); got != common.TopUpStatusSuccess {
			t.Fatalf("订单状态 = %q, want %q", got, common.TopUpStatusSuccess)
		}
		// 入账额度 = Amount × 100。
		if got := topUpUserQuota(t, userId); got != 1199 {
			t.Fatalf("用户额度 = %d, want 1199", got)
		}
		if err := topupstore.CompleteEpayTopUp(tradeEpay, "alipay", "9.99", topUpCallerIp); !errors.Is(err, topupstore.ErrTopUpStatusInvalid) {
			t.Fatalf("重复入账的错误 = %v, want ErrTopUpStatusInvalid", err)
		}
		if err := topupstore.CompleteEpayTopUp("live-missing", "alipay", "9.99", topUpCallerIp); !errors.Is(err, topupstore.ErrTopUpNotFound) {
			t.Fatalf("订单不存在的错误 = %v, want ErrTopUpNotFound", err)
		}
	})

	t.Run("ManualCompleteTopUp 补单且不重复入账", func(t *testing.T) {
		if err := topupstore.ManualCompleteTopUp(tradeManual, topUpCallerIp); err != nil {
			t.Fatalf("ManualCompleteTopUp 失败: %v", err)
		}
		if got := topUpStatus(t, tradeManual); got != common.TopUpStatusSuccess {
			t.Fatalf("订单状态 = %q, want %q", got, common.TopUpStatusSuccess)
		}
		if got := topUpUserQuota(t, userId); got != 1499 {
			t.Fatalf("用户额度 = %d, want 1499", got)
		}
		if err := topupstore.ManualCompleteTopUp(tradeManual, topUpCallerIp); err != nil {
			t.Fatalf("对已入账订单补单失败: %v", err)
		}
		if err := topupstore.ManualCompleteTopUp(tradeDone, topUpCallerIp); err != nil {
			t.Fatalf("对已成功订单补单失败: %v", err)
		}
		if got := topUpUserQuota(t, userId); got != 1499 {
			t.Fatalf("重复补单后用户额度 = %d, want 1499", got)
		}
		if err := topupstore.ManualCompleteTopUp(tradeExpired, topUpCallerIp); err == nil {
			t.Fatal("对已过期订单补单没有报错")
		}
		if err := topupstore.ManualCompleteTopUp("live-missing", topUpCallerIp); err == nil {
			t.Fatal("对不存在的订单补单没有报错")
		}
	})

	t.Run("入账成功的三张订单各记一条充值日志", func(t *testing.T) {
		var count int64
		if err := dbstore.LOG_DB.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: logstore.LogTypeTopup}).Count(&count).Error; err != nil {
			t.Fatalf("统计充值日志失败: %v", err)
		}
		if count != 3 {
			t.Fatalf("充值日志条数 = %d, want 3", count)
		}
	})

	pageInfo := func() *common.PageInfo { return &common.PageInfo{Page: 1, PageSize: 20} }
	t.Run("按订单号搜索", func(t *testing.T) {
		orders, total, err := topupstore.SearchUserTopUps(userId, "live-manual-%", pageInfo())
		if err != nil {
			t.Fatalf("SearchUserTopUps 失败: %v", err)
		}
		// id 倒序，即写入顺序的逆序。
		if want := []string{tradeExpired, tradeDone, tradeManual}; !slices.Equal(topUpTradeNos(orders), want) || total != int64(len(want)) {
			t.Fatalf("搜索结果 = %q, total = %d, want %q", topUpTradeNos(orders), total, want)
		}

		orders, total, err = topupstore.SearchUserTopUps(userId, "live-epay-alipay", pageInfo())
		if err != nil {
			t.Fatalf("SearchUserTopUps 失败: %v", err)
		}
		if want := []string{tradeEpay}; !slices.Equal(topUpTradeNos(orders), want) || total != int64(len(want)) {
			t.Fatalf("搜索结果 = %q, total = %d, want %q", topUpTradeNos(orders), total, want)
		}

		all, total, err := topupstore.SearchAllTopUps("live-recharge-%", pageInfo())
		if err != nil {
			t.Fatalf("SearchAllTopUps 失败: %v", err)
		}
		if want := []string{tradeRecharge}; !slices.Equal(topUpTradeNos(all), want) || total != int64(len(want)) {
			t.Fatalf("搜索结果 = %q, total = %d, want %q", topUpTradeNos(all), total, want)
		}
	})

	// % 在订单号里匹配任意长度的字符：夹在两段文字之间、或后面还跟着文字时都生效；下划线按字面比较。
	t.Run("订单号里 % 作为通配符仍然生效", func(t *testing.T) {
		orders, total, err := topupstore.SearchUserTopUps(userId, "live-%-alipay", pageInfo())
		if err != nil {
			t.Fatalf("SearchUserTopUps 失败: %v", err)
		}
		// 订单号 live-manual-alipay 与 live-epay-alipay；id 倒序，即写入顺序的逆序。
		if want := []string{tradeManual, tradeEpay}; !slices.Equal(topUpTradeNos(orders), want) || total != int64(len(want)) {
			t.Fatalf("搜索结果 = %q, total = %d, want %q", topUpTradeNos(orders), total, want)
		}

		// 订单号里没有下划线：下划线按字面比较时什么也匹配不到。
		orders, total, err = topupstore.SearchUserTopUps(userId, "live-manual-alipa_", pageInfo())
		if err != nil {
			t.Fatalf("SearchUserTopUps 失败: %v", err)
		}
		if len(orders) != 0 || total != 0 {
			t.Fatalf("下划线按字面比较的搜索结果 = %q, total = %d, want 空", topUpTradeNos(orders), total)
		}

		all, total, err := topupstore.SearchAllTopUps("live-re%ge%", pageInfo())
		if err != nil {
			t.Fatalf("SearchAllTopUps 失败: %v", err)
		}
		if want := []string{tradeRecharge}; !slices.Equal(topUpTradeNos(all), want) || total != int64(len(want)) {
			t.Fatalf("搜索结果 = %q, total = %d, want %q", topUpTradeNos(all), total, want)
		}
	})

	t.Run("订单列表", func(t *testing.T) {
		mine, total, err := topupstore.GetUserTopUps(userId, pageInfo())
		if err != nil {
			t.Fatalf("GetUserTopUps 失败: %v", err)
		}
		if want := []string{tradeExpired, tradeDone, tradeManual, tradeEpay, tradeRecharge, tradePending}; !slices.Equal(topUpTradeNos(mine), want) || total != int64(len(want)) {
			t.Fatalf("用户订单 = %q, total = %d, want %q", topUpTradeNos(mine), total, want)
		}
		all, total, err := topupstore.GetAllTopUps(pageInfo())
		if err != nil {
			t.Fatalf("GetAllTopUps 失败: %v", err)
		}
		if len(all) != 6 || total != 6 {
			t.Fatalf("全平台订单 = %d 条, total = %d, want 6", len(all), total)
		}
	})
}
