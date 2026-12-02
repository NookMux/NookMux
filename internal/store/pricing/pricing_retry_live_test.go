package pricingstore_test

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	pricingstore "github.com/NookMux/NookMux/internal/store/pricing"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// livePricingReloadFailureLog 是读到过期缓存的请求重新加载失败时，系统错误日志里标明这件事的文字。
const livePricingReloadFailureLog = "failed to reload pricing cache"

// countLivePricingReads 统计定价重新加载读取 table 的次数，返回的函数取出当前计数。须在注入读取
// 故障之前调用：计数回调排在故障回调前面，被故障拦下的读取同样计入。
func countLivePricingReads(t *testing.T, table string) func() int64 {
	t.Helper()

	var reads atomic.Int64
	callback := "pricing_live_test:count_reads:" + table
	err := dbstore.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			reads.Add(1)
		}
	})
	if err != nil {
		t.Fatalf("注册读取计数回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := dbstore.DB.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除读取计数回调失败: %v", err)
		}
	})
	return reads.Load
}

// readExpiredLivePricing 模拟一组读到过期缓存的请求：依次读定价、供应商与模型的启用分组。
func readExpiredLivePricing() {
	pricingstore.GetPricing()
	pricingstore.GetVendors()
	pricingstore.GetModelEnableGroups(livePricingModel)
}

// assertLivePricingReloadFailuresLogged 断言系统错误日志 logs 里恰好有 want 条重新加载失败的记录，
// 每条都带着故障注入的出错原因。
func assertLivePricingReloadFailuresLogged(t *testing.T, logs string, want int) {
	t.Helper()

	if got := strings.Count(logs, livePricingReloadFailureLog); got != want || want > 0 && !strings.Contains(logs, testsupport.FaultError.Error()) {
		t.Errorf("系统错误日志里的重新加载失败记录 = %d 条, want %d 条且带着出错原因 %q: %.300s",
			got, want, testsupport.FaultError, logs)
	}
}

// assertLivePricingReads 断言 scene 时定价重新加载读取模型元数据的次数累计为 want。
func assertLivePricingReads(t *testing.T, scene string, reads, want int64) {
	t.Helper()

	if reads != want {
		t.Errorf("%s时定价重新加载读库累计 %d 次, want %d 次", scene, reads, want)
	}
}

// TestLiveGetPricingBacksOffAfterReloadFails 在真实库上复验定价缓存到期后重新加载失败时的重试间隔：
// 失败的那一次保留原有缓存，系统错误日志记下它并带着出错原因；此后的重试间隔之内，读到过期
// 缓存的请求不再读库、不再记日志；间隔过后恢复到期重试，数据库恢复后换上库里的新数据。
func TestLiveGetPricingBacksOffAfterReloadFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	// 同一个进程里前面的用例让重新加载失败过，先把缓存与重试间隔的记录清掉。
	pricingstore.ResetPricingCache(t)
	vendorID := seedLivePricing(t)
	logs := testsupport.CaptureSysError(t)
	require.NoError(t, pricingstore.RefreshPricing(), "首次加载定价缓存")
	setLivePricingDescription(t, "更新后的描述")
	modelReads := countLivePricingReads(t, "models")

	// 缓存到期后的第一组请求：只有第一次读到过期缓存的请求重新加载，读供应商出错，缓存保持不变。
	stop := testsupport.FailReads(t, testsupport.TableOf("vendors"))
	pricingstore.ExpirePricingCache()
	logs.Reset()
	readExpiredLivePricing()
	assertLivePricing(t, vendorID, "缓存到期后重新加载失败时", "带元数据的模型")
	assertLivePricingReads(t, "重新加载失败的那一组请求", modelReads(), 1)
	assertLivePricingReloadFailuresLogged(t, logs.String(), 1)

	// 重试间隔之内：请求不再重新加载，沿用保留的缓存，没有新的日志。
	for i := 0; i < 20; i++ {
		readExpiredLivePricing()
	}
	assertLivePricingReads(t, "重试间隔之内", modelReads(), 1)
	assertLivePricingReloadFailuresLogged(t, logs.String(), 1)

	// 间隔过后恢复到期重试：数据库仍出错，再记一条日志。
	pricingstore.ElapsePricingReloadRetry()
	readExpiredLivePricing()
	assertLivePricingReads(t, "间隔过后恢复到期重试", modelReads(), 2)
	assertLivePricingReloadFailuresLogged(t, logs.String(), 2)

	// 数据库恢复：重试间隔之内仍不读库；间隔过后的到期重新加载换上库里的新数据，没有新的日志。
	stop()
	readExpiredLivePricing()
	assertLivePricingReads(t, "数据库恢复之后、重试间隔之内", modelReads(), 2)
	pricingstore.ElapsePricingReloadRetry()
	readExpiredLivePricing()
	assertLivePricingReads(t, "数据库恢复之后、间隔过后", modelReads(), 3)
	assertLivePricing(t, vendorID, "数据库恢复之后、间隔过后", "更新后的描述")
	assertLivePricingReloadFailuresLogged(t, logs.String(), 2)
}
