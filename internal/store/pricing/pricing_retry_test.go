package pricingstore

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// pricingReloadFailureLog 是定价缓存重新加载失败时，系统错误日志里标明这件事的文字。
const pricingReloadFailureLog = "failed to reload pricing cache"

// countPricingReads 统计定价重新加载读取 table 的次数，返回的函数取出当前计数。Find 走查询回调、
// Scan 走行查询回调，两处一并挂载。须在注入读取故障之前调用：计数回调排在故障回调前面，被故障
// 拦下的读取同样计入。
func countPricingReads(t *testing.T, table string) func() int64 {
	t.Helper()

	var reads atomic.Int64
	callback := "pricing_test:count_reads:" + table
	count := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			reads.Add(1)
		}
	}
	slots := []struct {
		register func(name string, fn func(*gorm.DB)) error
		remove   func(name string) error
	}{
		{register: dbstore.DB.Callback().Query().Before("gorm:query").Register, remove: dbstore.DB.Callback().Query().Remove},
		{register: dbstore.DB.Callback().Row().Before("gorm:row").Register, remove: dbstore.DB.Callback().Row().Remove},
	}
	for _, slot := range slots {
		if err := slot.register(callback, count); err != nil {
			t.Fatalf("注册读取计数回调失败: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, slot := range slots {
			if err := slot.remove(callback); err != nil {
				t.Errorf("移除读取计数回调失败: %v", err)
			}
		}
	})
	return reads.Load
}

// elapsePricingReloadRetry 让最近一次重新加载失败的时刻越过重试间隔：此后读到为空或过期缓存的请求
// 会重新按数据库加载。
func elapsePricingReloadRetry() {
	updatePricingLock.Lock()
	pricingCacheLock.Lock()
	lastPricingReloadFailureTime = time.Now().Add(-pricingReloadRetryInterval - time.Second)
	pricingCacheLock.Unlock()
	updatePricingLock.Unlock()
}

// assertPricingReloadFailureLogged 断言系统错误日志 logs 里恰好有 want 条重新加载失败的记录，每条
// 都带着故障注入的出错原因。
func assertPricingReloadFailureLogged(t *testing.T, logs *bytes.Buffer, want int) {
	t.Helper()

	if text := logs.String(); strings.Count(text, pricingReloadFailureLog) != want || want > 0 && !strings.Contains(text, testsupport.FaultError.Error()) {
		t.Errorf("系统错误日志里的重新加载失败记录 = %d 条, want %d 条且带着出错原因 %q: %.300s",
			strings.Count(text, pricingReloadFailureLog), want, testsupport.FaultError, text)
	}
}

// readPricingCache 模拟一组读取定价缓存的请求：依次读定价、供应商与模型的启用分组。
func readPricingCache() {
	GetPricing()
	GetVendors()
	GetModelEnableGroups("meta-model")
}

// setPricingDescription 把库里 meta-model 的描述改成 description。
func setPricingDescription(t *testing.T, description string) {
	t.Helper()

	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: "meta-model"}).
		Update("description", description).Error; err != nil {
		t.Fatalf("更新模型描述失败: %v", err)
	}
}

// assertPricingDescription 断言定价缓存里 meta-model 的描述为 want。
func assertPricingDescription(t *testing.T, scene, want string) {
	t.Helper()

	pricing, _ := cachedPricing()
	if p := findPricing(pricing, "meta-model"); p == nil || p.Description != want {
		t.Errorf("%s时定价缓存里 meta-model 的描述 = %+v, want %q", scene, p, want)
	}
}

// TestGetPricingBacksOffAfterReloadFails 定价缓存到期后重新加载失败时，返回的仍是原有的缓存，系统
// 错误日志只记下这一次失败并带着出错原因；此后的重试间隔之内，读到过期缓存的请求沿用保留的缓存，
// 不再读库、不再记日志；间隔过后恢复到期重试；数据库恢复后，到期的重新加载换上库里的新数据，
// 之后的到期重新加载不再受重试间隔影响。
func TestGetPricingBacksOffAfterReloadFails(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	vendorID := seedPricingStore(t)
	if err := RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}
	setPricingDescription(t, "更新后的描述")
	abilityReads := countPricingReads(t, "abilities")

	// 缓存到期后的第一组请求：只有第一次读到过期缓存的请求重新加载，读供应商出错，缓存保持不变。
	stop := testsupport.FailReads(t, testsupport.TableOf("vendors"))
	expirePricingCache()
	logs.Reset()
	readPricingCache()
	if reads := abilityReads(); reads != 1 {
		t.Errorf("重新加载失败的那一组请求读库 %d 次, want 1 次", reads)
	}
	assertMetaModel(t, GetPricing(), vendorID, "缓存到期后重新加载失败时")
	assertPricingReloadFailureLogged(t, logs, 1)

	// 重试间隔之内：请求不再重新加载，沿用保留的缓存，没有新的日志。
	for i := 0; i < 20; i++ {
		readPricingCache()
	}
	if reads := abilityReads(); reads != 1 {
		t.Errorf("重试间隔之内读到过期缓存的请求又读库了，共 %d 次, want 仍是 1 次", reads)
	}
	assertPricingDescription(t, "重试间隔之内", "带元数据的模型")
	assertPricingReloadFailureLogged(t, logs, 1)

	// 间隔过后恢复到期重试：数据库仍出错，再记一条日志，并从这一刻起重新计算重试间隔。
	elapsePricingReloadRetry()
	readPricingCache()
	if reads := abilityReads(); reads != 2 {
		t.Errorf("间隔过后恢复到期重试，读库共 %d 次, want 2 次", reads)
	}
	assertPricingReloadFailureLogged(t, logs, 2)
	for i := 0; i < 20; i++ {
		readPricingCache()
	}
	if reads := abilityReads(); reads != 2 {
		t.Errorf("再次失败后的重试间隔之内读到过期缓存的请求又读库了，共 %d 次, want 仍是 2 次", reads)
	}
	assertPricingReloadFailureLogged(t, logs, 2)

	// 数据库恢复：重试间隔之内仍不读库，间隔过后的到期重新加载换上库里的新数据，没有新的日志。
	stop()
	readPricingCache()
	if reads := abilityReads(); reads != 2 {
		t.Errorf("数据库恢复之后、重试间隔之内的请求读库了，共 %d 次, want 仍是 2 次", reads)
	}
	assertPricingDescription(t, "数据库恢复之后、重试间隔之内", "带元数据的模型")
	elapsePricingReloadRetry()
	readPricingCache()
	if reads := abilityReads(); reads != 3 {
		t.Errorf("数据库恢复之后、间隔过后的请求读库共 %d 次, want 3 次", reads)
	}
	assertPricingDescription(t, "数据库恢复之后、间隔过后", "更新后的描述")
	assertPricingReloadFailureLogged(t, logs, 2)

	// 重新加载成功之后，下一次到期立即重新加载。
	setPricingDescription(t, "再次更新后的描述")
	expirePricingCache()
	readPricingCache()
	if reads := abilityReads(); reads != 4 {
		t.Errorf("重新加载成功之后缓存再次到期，读库共 %d 次, want 4 次", reads)
	}
	assertPricingDescription(t, "重新加载成功之后缓存再次到期", "再次更新后的描述")
	assertPricingReloadFailureLogged(t, logs, 2)
}

// firstAbilityModel 是实例上第一条启用的渠道能力开放的模型。
const firstAbilityModel = "first-ability-model"

// seedFirstEnabledAbility 写入一个启用的渠道和它开放 firstAbilityModel 的能力行。
func seedFirstEnabledAbility(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": "first-ability-channel", "key": "sk-first-ability", "status": 1,
		"models": firstAbilityModel, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	var channelID int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Select("id").Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "first-ability-channel"}).Row().Scan(&channelID); err != nil {
		t.Fatalf("读回渠道主键失败: %v", err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group": "default", "model": firstAbilityModel, "channel_id": channelID, "enabled": true,
	}).Error; err != nil {
		t.Fatalf("写入渠道能力失败: %v", err)
	}
}

// TestGetPricingReloadsEmptyCache 定价缓存为空时（库里还没有启用的渠道能力）每一次请求都按数据库重新
// 加载，不等缓存到期：库里出现第一条启用的渠道能力之后，下一次 GetPricing 就返回它的模型；缓存不为空
// 之后沿用到期判定。缓存为空时重新加载失败同样开始一个重试间隔：间隔之内的请求不读库、不记日志，
// 间隔过后恢复重试。
func TestGetPricingReloadsEmptyCache(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	abilityReads := countPricingReads(t, "abilities")

	// 库里没有启用的渠道能力：加载成功，缓存为空。
	if err := RefreshPricing(); err != nil {
		t.Fatalf("库内没有启用的渠道能力时加载定价缓存出错: %v", err)
	}
	assertCacheEmpty(t, "库内没有启用的渠道能力时")

	// 缓存为空：之后的每一次请求都重新加载，读到的仍是空的缓存。
	for i := 0; i < 3; i++ {
		if pricing := GetPricing(); len(pricing) != 0 {
			t.Fatalf("库内没有启用的渠道能力时 GetPricing 返回的定价 = %v, want 为空", pricingModelNames(pricing))
		}
	}
	if reads := abilityReads(); reads != 4 {
		t.Errorf("加载成功之后缓存为空，RefreshPricing 与三次 GetPricing 读渠道能力累计 %d 次, want 4 次", reads)
	}
	if text := logs.String(); text != "" {
		t.Errorf("缓存为空且加载成功时的系统错误日志 = %q, want 为空", text)
	}

	// 缓存为空时重新加载失败：返回的仍是空的缓存，系统错误日志记下这一次失败。
	stop := testsupport.FailReads(t, testsupport.TableOf("vendors"))
	logs.Reset()
	readPricingCache()
	if reads := abilityReads(); reads != 5 {
		t.Errorf("缓存为空时重新加载失败的那一组请求读库累计 %d 次, want 5 次", reads)
	}
	assertCacheEmpty(t, "缓存为空时重新加载失败")
	assertPricingReloadFailureLogged(t, logs, 1)

	// 重试间隔之内：请求不再重新加载，没有新的日志。
	for i := 0; i < 20; i++ {
		readPricingCache()
	}
	if reads := abilityReads(); reads != 5 {
		t.Errorf("缓存为空时重试间隔之内读到缓存的请求又读库了，共 %d 次, want 仍是 5 次", reads)
	}
	assertPricingReloadFailureLogged(t, logs, 1)

	// 间隔过后恢复重试：数据库仍出错，再记一条日志，并从这一刻起重新计算重试间隔。
	elapsePricingReloadRetry()
	readPricingCache()
	if reads := abilityReads(); reads != 6 {
		t.Errorf("缓存为空时间隔过后恢复重试，读库共 %d 次, want 6 次", reads)
	}
	assertPricingReloadFailureLogged(t, logs, 2)

	// 数据库恢复，库里出现第一条启用的渠道能力：重试间隔之内不读库，定价仍为空。
	stop()
	seedFirstEnabledAbility(t)
	if pricing := GetPricing(); len(pricing) != 0 {
		t.Fatalf("重试间隔之内 GetPricing 返回的定价 = %v, want 为空", pricingModelNames(pricing))
	}
	if reads := abilityReads(); reads != 6 {
		t.Errorf("数据库恢复之后、重试间隔之内的请求读库了，共 %d 次, want 仍是 6 次", reads)
	}

	// 间隔过后：下一次 GetPricing 重新加载，立刻返回新启用的渠道能力，没有新的日志。
	elapsePricingReloadRetry()
	pricing := GetPricing()
	if reads := abilityReads(); reads != 7 {
		t.Errorf("间隔过后的 GetPricing 读库共 %d 次, want 7 次", reads)
	}
	if names := pricingModelNames(pricing); !slices.Equal(names, []string{firstAbilityModel}) {
		t.Errorf("库里出现第一条启用的渠道能力之后 GetPricing 返回的定价 = %v, want 只有 %s", names, firstAbilityModel)
	}
	assertPricingReloadFailureLogged(t, logs, 2)

	// 缓存不为空之后沿用到期判定：缓存没有到期时请求不读库。
	GetPricing()
	if reads := abilityReads(); reads != 7 {
		t.Errorf("缓存不为空且没有到期时 GetPricing 读库了，共 %d 次, want 仍是 7 次", reads)
	}
}

// TestRefreshPricingFailureStartsRetryInterval RefreshPricing 重新加载失败时同样开始一个重试间隔：
// 返回带着出错原因的错误，间隔之内读到过期缓存的请求不再重新加载，也没有系统错误日志；间隔
// 过后恢复到期重试。
func TestRefreshPricingFailureStartsRetryInterval(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	vendorID := seedPricingStore(t)
	if err := RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}
	abilityReads := countPricingReads(t, "abilities")
	expirePricingCache()

	stop := testsupport.FailReads(t, testsupport.TableOf("abilities"))
	err := RefreshPricing()
	stop()
	if !errors.Is(err, testsupport.FaultError) {
		t.Fatalf("读渠道能力出错时 RefreshPricing 返回的错误 = %v, want 带着出错原因 %v", err, testsupport.FaultError)
	}
	assertCacheLoaded(t, vendorID, "RefreshPricing 重新加载失败时")

	readPricingCache()
	if reads := abilityReads(); reads != 1 {
		t.Errorf("重试间隔之内读到过期缓存的请求读库共 %d 次, want 仍是 RefreshPricing 的 1 次", reads)
	}
	if text := logs.String(); text != "" {
		t.Errorf("重试间隔之内的系统错误日志 = %q, want 为空", text)
	}

	elapsePricingReloadRetry()
	readPricingCache()
	if reads := abilityReads(); reads != 2 {
		t.Errorf("间隔过后读到过期缓存的请求读库共 %d 次, want 2 次", reads)
	}
	if text := logs.String(); text != "" {
		t.Errorf("间隔过后重新加载成功的系统错误日志 = %q, want 为空", text)
	}
}
