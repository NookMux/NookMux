package pricingstore

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm/clause"
)

// openPricingStore 用 SQLite 准备定价缓存用到的表，并在测试结束时把定价相关的缓存复原为空。
func openPricingStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t)
	resetPricingCache(t)
}

// resetPricingCache 把定价相关的全部缓存清空，测试结束时再清一次，别的测试不会读到本测试的缓存。
func resetPricingCache(t *testing.T) {
	t.Helper()

	clear := func() {
		updatePricingLock.Lock()
		pricingCacheLock.Lock()
		pricingMap, vendorsList, supportedEndpointMap = nil, nil, nil
		modelSupportEndpointTypes = map[string][]constant.EndpointType{}
		modelEnableGroups, modelQuotaTypeMap = map[string][]string{}, map[string]int{}
		lastGetPricingTime = time.Time{}
		lastPricingReloadFailureTime = time.Time{}
		pricingCacheLock.Unlock()
		updatePricingLock.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// seedPricingStore 写入一个启用的渠道与它开放的三个模型。meta-model 带着元数据：描述、图标与
// 供应商 MetaVendor，状态为启用；hidden-model 的元数据状态为停用，不出现在定价里；
// gpt-no-meta 没有元数据，定价按名称把它归到默认供应商 OpenAI。
func seedPricingStore(t *testing.T) (vendorID int) {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": "pricing-channel", "key": "sk-pricing", "status": 1,
		"models": "meta-model,hidden-model", "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	var channelID int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Select("id").Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "pricing-channel"}).Row().Scan(&channelID); err != nil {
		t.Fatalf("读回渠道主键失败: %v", err)
	}
	for _, model := range []string{"meta-model", "hidden-model", "gpt-no-meta"} {
		if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
			"group": "default", "model": model, "channel_id": channelID, "enabled": true,
		}).Error; err != nil {
			t.Fatalf("写入模型 %s 的能力失败: %v", model, err)
		}
	}

	if err := dbstore.DB.Model(&vendormetastore.Vendor{}).Create(map[string]any{
		"name": "MetaVendor", "icon": "MetaVendor.Icon", "status": 1,
	}).Error; err != nil {
		t.Fatalf("写入供应商失败: %v", err)
	}
	if err := dbstore.DB.Model(&vendormetastore.Vendor{}).Select("id").Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "MetaVendor"}).Row().Scan(&vendorID); err != nil {
		t.Fatalf("读回供应商主键失败: %v", err)
	}
	for model, row := range map[string]map[string]any{
		"meta-model":   {"model_name": "meta-model", "name_rule": vendormetastore.NameRuleExact, "status": 1, "description": "带元数据的模型", "icon": "meta-icon", "vendor_id": vendorID},
		"hidden-model": {"model_name": "hidden-model", "name_rule": vendormetastore.NameRuleExact, "status": 2, "description": "已停用的模型"},
	} {
		if err := dbstore.DB.Model(&vendormetastore.Model{}).Create(row).Error; err != nil {
			t.Fatalf("写入模型 %s 的元数据失败: %v", model, err)
		}
	}
	return vendorID
}

// findPricing 在 pricing 里找出名为 name 的定价，没有时返回 nil。
func findPricing(pricing []Pricing, name string) *Pricing {
	for i := range pricing {
		if pricing[i].ModelName == name {
			return &pricing[i]
		}
	}
	return nil
}

// assertMetaModel 断言 pricing 里的 meta-model 带着 seedPricingStore 写入的描述、图标与供应商，
// 定价里没有已停用的 hidden-model。
func assertMetaModel(t *testing.T, pricing []Pricing, vendorID int, scene string) {
	t.Helper()

	p := findPricing(pricing, "meta-model")
	if p == nil {
		t.Fatalf("%s时定价里的模型 = %v, want 其中有 meta-model", scene, pricingModelNames(pricing))
	}
	if p.Description != "带元数据的模型" || p.Icon != "meta-icon" || p.VendorID != vendorID {
		t.Errorf("%s时 meta-model 的描述 / 图标 / 供应商 = %q / %q / %d, want 带元数据的模型 / meta-icon / %d", scene, p.Description, p.Icon, p.VendorID, vendorID)
	}
	if findPricing(pricing, "hidden-model") != nil {
		t.Errorf("%s时定价里出现了已停用的 hidden-model: %v", scene, pricingModelNames(pricing))
	}
}

// assertVendorsLoaded 断言 vendors 是 seedPricingStore 写入的供应商，加上为 gpt-no-meta 建立的默认供应商
// OpenAI（带默认图标）。
func assertVendorsLoaded(t *testing.T, vendors []PricingVendor, scene string) {
	t.Helper()

	byName := make(map[string]PricingVendor, len(vendors))
	for _, vendor := range vendors {
		byName[vendor.Name] = vendor
	}
	if vendor, ok := byName["MetaVendor"]; !ok || vendor.Icon != "MetaVendor.Icon" {
		t.Errorf("%s时供应商 = %+v, want 其中有带图标的 MetaVendor", scene, vendors)
	}
	if vendor, ok := byName["OpenAI"]; !ok || vendor.Icon != "OpenAI" {
		t.Errorf("%s时供应商 = %+v, want 其中有带默认图标的 OpenAI", scene, vendors)
	}
	if len(byName) != 2 {
		t.Errorf("%s时供应商 = %+v, want 只有 MetaVendor 与 OpenAI", scene, vendors)
	}
}

// assertCacheLoaded 断言当前缓存是 seedPricingStore 对应的数据：定价里有 meta-model（带着元数据）与
// gpt-no-meta（归到 OpenAI），没有已停用的 hidden-model；供应商是 MetaVendor 与 OpenAI。
func assertCacheLoaded(t *testing.T, vendorID int, scene string) {
	t.Helper()

	pricing, vendors := cachedPricing()
	if p := findPricing(pricing, "gpt-no-meta"); p == nil || p.VendorID != openAIVendorID(vendors) {
		t.Errorf("%s时 gpt-no-meta 的供应商 = %+v, want 默认供应商 OpenAI", scene, p)
	}
	assertMetaModel(t, pricing, vendorID, scene)
	assertVendorsLoaded(t, vendors, scene)
}

// cachedPricing 返回当前缓存里的定价与供应商的副本，不触发重新加载。
func cachedPricing() ([]Pricing, []PricingVendor) {
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	return append([]Pricing(nil), pricingMap...), append([]PricingVendor(nil), vendorsList...)
}

// openAIVendorID 返回 vendors 里 OpenAI 的主键。
func openAIVendorID(vendors []PricingVendor) int {
	for _, vendor := range vendors {
		if vendor.Name == "OpenAI" {
			return vendor.ID
		}
	}
	return 0
}

// pricingModelNames 返回定价里各模型的名字。
func pricingModelNames(pricing []Pricing) []string {
	names := make([]string, 0, len(pricing))
	for _, p := range pricing {
		names = append(names, p.ModelName)
	}
	return names
}

// assertCacheEmpty 断言定价相关的各项缓存都还是空的。
func assertCacheEmpty(t *testing.T, scene string) {
	t.Helper()

	pricing, vendors := cachedPricing()
	pricingCacheLock.RLock()
	endpoints, modelEndpoints := len(supportedEndpointMap), len(modelSupportEndpointTypes)
	pricingCacheLock.RUnlock()
	if len(pricing) != 0 || len(vendors) != 0 || endpoints != 0 || modelEndpoints != 0 {
		t.Errorf("%s时缓存里的定价 / 供应商 / 端点 = %v / %+v / %d / %d, want 都为空", scene, pricingModelNames(pricing), vendors, endpoints, modelEndpoints)
	}
}

// assertSysErrorCarriesCause 断言系统错误日志 logs 里带着故障注入的出错原因。
func assertSysErrorCarriesCause(t *testing.T, logs *bytes.Buffer, scene string) {
	t.Helper()

	if text := logs.String(); !strings.Contains(text, testsupport.FaultError.Error()) {
		t.Errorf("%s时的系统错误日志 = %q, want 带着出错原因 %q", scene, text, testsupport.FaultError)
	}
}

// expirePricingCache 让定价缓存到期，下一次 GetPricing 会先按数据库重新加载。
func expirePricingCache() {
	updatePricingLock.Lock()
	pricingCacheLock.Lock()
	lastGetPricingTime = time.Time{}
	pricingCacheLock.Unlock()
	updatePricingLock.Unlock()
}

// TestRefreshPricingKeepsCacheWhenLoadFails RefreshPricing 重新计算定价缓存时，渠道能力、模型
// 元数据、供应商三项读取任一出错，都保留原有的缓存，并把带着出错原因的错误返回给调用方，
// 存储层自己不记系统错误日志；数据库恢复之后下一次重新计算换上新的数据。
func TestRefreshPricingKeepsCacheWhenLoadFails(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	vendorID := seedPricingStore(t)
	if err := RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}
	assertCacheLoaded(t, vendorID, "首次加载")

	for _, table := range []string{"abilities", "models", "vendors"} {
		stop := testsupport.FailReads(t, testsupport.TableOf(table))
		err := RefreshPricing()
		stop()

		if !errors.Is(err, testsupport.FaultError) {
			t.Errorf("读取 %s 出错时 RefreshPricing 返回的错误 = %v, want 带着出错原因 %v", table, err, testsupport.FaultError)
		}
		assertCacheLoaded(t, vendorID, "读取 "+table+" 出错时")
	}
	if text := logs.String(); text != "" {
		t.Errorf("RefreshPricing 返回错误期间存储层写下的系统错误日志 = %q, want 为空", text)
	}

	// 数据库恢复之后，重新计算换上库里的新数据。
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: "meta-model"}).
		Update("description", "更新后的描述").Error; err != nil {
		t.Fatalf("更新模型描述失败: %v", err)
	}
	if err := RefreshPricing(); err != nil {
		t.Fatalf("数据库恢复之后 RefreshPricing 出错: %v", err)
	}
	pricing, _ := cachedPricing()
	if p := findPricing(pricing, "meta-model"); p == nil || p.Description != "更新后的描述" {
		t.Errorf("数据库恢复之后 meta-model 的定价 = %+v, want 描述为 更新后的描述", p)
	}
}

// TestRefreshPricingReturnsLoadErrors 启动时加载定价缓存：渠道能力、模型元数据、供应商任一读取不出，
// 或者默认供应商建立不起来时，RefreshPricing 返回带着出错原因的错误，不留下任何一项缓存；
// 数据库恢复之后加载成功。
func TestRefreshPricingReturnsLoadErrors(t *testing.T) {
	openPricingStore(t)
	vendorID := seedPricingStore(t)

	for _, step := range []struct {
		name  string
		table string
		write bool
	}{
		{name: "渠道能力读取失败", table: "abilities"},
		{name: "模型元数据读取失败", table: "models"},
		{name: "供应商读取失败", table: "vendors"},
		{name: "默认供应商建立失败", table: "vendors", write: true},
	} {
		var stop func()
		if step.write {
			stop = testsupport.FailCreates(t, testsupport.TableOf(step.table))
		} else {
			stop = testsupport.FailReads(t, testsupport.TableOf(step.table))
		}
		err := RefreshPricing()
		stop()

		if !errors.Is(err, testsupport.FaultError) {
			t.Errorf("%s时 RefreshPricing 返回的错误 = %v, want 带着出错原因 %v", step.name, err, testsupport.FaultError)
		}
		assertCacheEmpty(t, step.name)
	}

	if err := RefreshPricing(); err != nil {
		t.Fatalf("数据库恢复后 RefreshPricing 出错: %v", err)
	}
	assertCacheLoaded(t, vendorID, "数据库恢复后")
}

// TestGetPricingKeepsCacheWhenReloadFails 定价缓存到期之后，GetPricing 与 GetVendors 触发的重新加载
// 失败时，返回的仍是原有的缓存，错误记入系统错误日志并带着出错原因。
func TestGetPricingKeepsCacheWhenReloadFails(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	vendorID := seedPricingStore(t)
	if err := RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("vendors"))
	expirePricingCache()
	logs.Reset()
	pricing, vendors := GetPricing(), GetVendors()
	stop()

	assertMetaModel(t, pricing, vendorID, "缓存到期后重新加载失败时")
	assertVendorsLoaded(t, vendors, "缓存到期后重新加载失败时")
	assertSysErrorCarriesCause(t, logs, "缓存到期后重新加载失败时")
}
