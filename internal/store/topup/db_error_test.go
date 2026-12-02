package topupstore_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/redis"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	topupstore "github.com/NookMux/NookMux/internal/store/topup"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// fixTopUpErrorSettings 把入账换算与缓存开关固定为测试取值，测试结束时复原：入账额度
// = 美元数 × 100，断言用整数。
func fixTopUpErrorSettings(t *testing.T) {
	t.Helper()

	previousQuotaPerUnit, previousRedis, previousMemoryCache := common.QuotaPerUnit, redis.RedisEnabled, common.MemoryCacheEnabled
	t.Cleanup(func() {
		common.QuotaPerUnit, redis.RedisEnabled, common.MemoryCacheEnabled = previousQuotaPerUnit, previousRedis, previousMemoryCache
	})
	common.QuotaPerUnit = 100
	redis.RedisEnabled = false
	common.MemoryCacheEnabled = false
}

// openTopUpErrorStore 用 SQLite 准备本文件断言用到的表，并固定入账换算与缓存开关。
func openTopUpErrorStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &topupstore.TopUp{}, &userstore.User{}, &logstore.Log{})
	fixTopUpErrorSettings(t)
}

// assertTopUpCompletionStopsOnOrderLoadFailure 标记订单状态、易支付入账与管理员补单都要先
// 加锁读出订单：读出订单失败时返回数据库错误，不按「订单不存在」处理，订单状态与用户
// 额度都不变；读取正常时照常执行。
func assertTopUpCompletionStopsOnOrderLoadFailure(t *testing.T) {
	t.Helper()

	userID := seedTopUpUser(t, "订单读取失败")

	steps := []struct {
		name       string
		provider   string
		method     string
		amount     int64
		wantStatus string
		complete   func(tradeNo string) error
	}{
		{"UpdatePendingTopUpStatus", topupstore.PaymentProviderStripe, topupstore.PaymentMethodStripe, 2, common.TopUpStatusFailed,
			func(tradeNo string) error {
				return topupstore.UpdatePendingTopUpStatus(tradeNo, topupstore.PaymentProviderStripe, common.TopUpStatusFailed)
			}},
		{"CompleteEpayTopUp", topupstore.PaymentProviderEpay, "alipay", 2, common.TopUpStatusSuccess,
			func(tradeNo string) error {
				return topupstore.CompleteEpayTopUp(tradeNo, "alipay", "9.99", topUpCallerIp)
			}},
		{"ManualCompleteTopUp", topupstore.PaymentProviderEpay, "alipay", 3, common.TopUpStatusSuccess,
			func(tradeNo string) error {
				return topupstore.ManualCompleteTopUp(tradeNo, topUpCallerIp)
			}},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			tradeNo := "order-load-" + step.name
			seedTopUpOrder(t, userID, tradeNo, step.provider, step.method, 9.99, step.amount, common.TopUpStatusPending)
			quotaBefore := topUpUserQuota(t, userID)

			stop := testsupport.FailReads(t, testsupport.TableOf("top_ups"))
			err := step.complete(tradeNo)
			stop()
			if !errors.Is(err, testsupport.FaultError) {
				t.Errorf("读出订单失败时错误 = %v, want 注入的数据库错误（被报成订单不存在: %v）", err, errors.Is(err, topupstore.ErrTopUpNotFound))
			}
			if got := topUpStatus(t, tradeNo); got != common.TopUpStatusPending {
				t.Errorf("读出订单失败后订单状态 = %q, want 仍是 %q", got, common.TopUpStatusPending)
			}
			if got := topUpUserQuota(t, userID); got != quotaBefore {
				t.Errorf("读出订单失败后用户额度 = %d, want %d", got, quotaBefore)
			}

			if err := step.complete(tradeNo); err != nil {
				t.Fatalf("读取正常时执行失败: %v", err)
			}
			if got := topUpStatus(t, tradeNo); got != step.wantStatus {
				t.Errorf("读取正常时订单状态 = %q, want %q", got, step.wantStatus)
			}
		})
	}
}

// assertTopUpByIdReportsQueryFailure 按主键查询订单：读取正常时返回订单，查询出错时返回
// 错误，订单不存在时返回未找到。
func assertTopUpByIdReportsQueryFailure(t *testing.T) {
	t.Helper()

	userID := seedTopUpUser(t, "订单主键查询")
	const tradeNo = "topup-by-id"
	seedTopUpOrder(t, userID, tradeNo, topupstore.PaymentProviderStripe, topupstore.PaymentMethodStripe, 9.99, 2, common.TopUpStatusPending)
	byTradeNo, err := topupstore.GetTopUpByTradeNo(tradeNo)
	if err != nil || byTradeNo == nil {
		t.Fatalf("按订单号读回订单失败: %v", err)
	}
	id := byTradeNo.Id
	const missingOffset = 1000000

	order, err := topupstore.GetTopUpById(id)
	if err != nil || order == nil || order.TradeNo != tradeNo {
		t.Fatalf("读取正常时 GetTopUpById = %v, %v, want 订单 %s", order, err, tradeNo)
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("top_ups"))
	order, err = topupstore.GetTopUpById(id)
	stop()
	if order != nil || !errors.Is(err, testsupport.FaultError) {
		t.Errorf("查询出错时 GetTopUpById = %v, %v, want nil 与注入的数据库错误", order, err)
	}

	if order, err = topupstore.GetTopUpById(id + missingOffset); order != nil || !errors.Is(err, dbstore.ErrNotFound) {
		t.Errorf("订单不存在时 GetTopUpById = %v, %v, want nil 与未找到", order, err)
	}
}

// assertTopUpListsReportQueryFailure 充值订单列表与搜索的总数、当前页两条查询任一出错都
// 返回带着出错原因的错误，搜索另把原因记入系统日志。
func assertTopUpListsReportQueryFailure(t *testing.T) {
	t.Helper()

	logs := testsupport.CaptureSysError(t)
	userID := seedTopUpUser(t, "订单列表")
	const tradeNo = "list-by-keyword"
	seedTopUpOrder(t, userID, tradeNo, topupstore.PaymentProviderEpay, "alipay", 9.99, 2, common.TopUpStatusPending)
	pageInfo := func() *common.PageInfo { return &common.PageInfo{Page: 1, PageSize: 20} }

	lists := []struct {
		name   string
		search bool
		call   func() (int, error)
	}{
		{"GetAllTopUps", false, func() (int, error) {
			orders, total, err := topupstore.GetAllTopUps(pageInfo())
			return len(orders) + int(total), err
		}},
		{"GetUserTopUps", false, func() (int, error) {
			orders, total, err := topupstore.GetUserTopUps(userID, pageInfo())
			return len(orders) + int(total), err
		}},
		{"SearchAllTopUps", true, func() (int, error) {
			orders, total, err := topupstore.SearchAllTopUps(tradeNo, pageInfo())
			return len(orders) + int(total), err
		}},
		{"SearchUserTopUps", true, func() (int, error) {
			orders, total, err := topupstore.SearchUserTopUps(userID, tradeNo, pageInfo())
			return len(orders) + int(total), err
		}},
	}
	for _, tc := range lists {
		t.Run(tc.name, func(t *testing.T) {
			// 读取正常时拿到 1 条记录，总数为 1。
			if got, err := tc.call(); err != nil || got != 2 {
				t.Fatalf("读取正常时 %s 返回 %d, %v, want 2, nil", tc.name, got, err)
			}

			// 总数与当前页依次是对 top_ups 表的第 1、2 次读取。
			for read := 1; read <= 2; read++ {
				logs.Reset()
				stop := testsupport.FailReads(t, testsupport.NthReadOf("top_ups", read))
				_, err := tc.call()
				stop()
				if err == nil {
					t.Errorf("第 %d 次读取出错时 %s 没有报错", read, tc.name)
					continue
				}
				if !errors.Is(err, testsupport.FaultError) {
					t.Errorf("第 %d 次读取出错时 %s 的错误 = %v, want 带着注入的数据库错误的错误", read, tc.name, err)
				}
				if tc.search && !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
					t.Errorf("第 %d 次读取出错时 %s 的系统日志没有记录出错原因，日志: %s", read, tc.name, logs.String())
				}
			}
		})
	}
}

func TestTopUpCompletionStopsOnOrderLoadFailure(t *testing.T) {
	openTopUpErrorStore(t)
	assertTopUpCompletionStopsOnOrderLoadFailure(t)
}

func TestTopUpByIdReportsQueryFailure(t *testing.T) {
	openTopUpErrorStore(t)
	assertTopUpByIdReportsQueryFailure(t)
}

func TestTopUpListsReportQueryFailure(t *testing.T) {
	openTopUpErrorStore(t)
	assertTopUpListsReportQueryFailure(t)
}
