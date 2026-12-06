package pricingstore

import (
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm/clause"
)

// reloadedDescription 是并发用例写进库里的模型描述。重新加载之后定价缓存里 meta-model 的描述
// 就是它，读取方据此认出已经换上重新加载得到的那一份缓存。
const reloadedDescription = "并发重新加载之后的描述"

// TestPricingCacheConcurrentReadAndReload 读取与重新加载并发进行：一组协程反复读取定价相关的
// 全部缓存，另一组协程交替走「缓存到期后经 GetPricing 重新加载」与「直接重新加载」两条路径。
// 读取方每次读到的各项缓存都与 seedPricingStore 写入的数据对得上，重新加载期间没有出错。
// 本用例带竞争检测器运行（go test -race）。
func TestPricingCacheConcurrentReadAndReload(t *testing.T) {
	openPricingStore(t)
	logs := testsupport.CaptureSysError(t)
	vendorID := seedPricingStore(t)
	if err := RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}
	// seedPricingStore 的渠道让 meta-model 支持的端点类型数，以及全局端点映射里的端点数。
	wantModelEndpoints := len(GetModelSupportEndpointTypes("meta-model"))
	wantEndpointInfos := len(GetSupportedEndpointMap())
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: "meta-model"}).
		Update("description", reloadedDescription).Error; err != nil {
		t.Fatalf("更新模型描述失败: %v", err)
	}

	// 重新加载的协程。
	const reloaders, rounds = 2, 30
	var reloaderGroup sync.WaitGroup
	for i := 0; i < reloaders; i++ {
		reloaderGroup.Add(1)
		go func(i int) {
			defer reloaderGroup.Done()
			for round := 0; round < rounds; round++ {
				if (i+round)%2 == 0 {
					expirePricingCache()
					GetPricing()
					continue
				}
				if err := RefreshPricing(); err != nil {
					t.Errorf("并发重新加载出错: %v", err)
					return
				}
			}
		}(i)
	}
	reloaded := make(chan struct{})
	go func() {
		reloaderGroup.Wait()
		close(reloaded)
	}()

	// 读取的协程：至少读 minReads 遍，重新加载全部结束之前一直读。
	const readers, minReads = 4, 200
	var readerGroup sync.WaitGroup
	for i := 0; i < readers; i++ {
		readerGroup.Add(1)
		go func() {
			defer readerGroup.Done()
			for read := 0; ; read++ {
				if read >= minReads {
					select {
					case <-reloaded:
						return
					default:
					}
				}
				if !assertPricingCacheReadable(t, vendorID, wantModelEndpoints, wantEndpointInfos) {
					return
				}
			}
		}()
	}
	reloaderGroup.Wait()
	readerGroup.Wait()

	if text := logs.String(); text != "" {
		t.Errorf("并发读取与重新加载期间的系统错误日志 = %q, want 为空", text)
	}
	// 重新加载确实换上了库里的新数据：最后一份缓存里 meta-model 的描述是写进库里的那一条。
	if p := findPricing(GetPricing(), "meta-model"); p == nil || p.Description != reloadedDescription {
		t.Errorf("并发重新加载之后 meta-model 的定价 = %+v, want 描述为 %s", p, reloadedDescription)
	}
	assertVendorsLoaded(t, GetVendors(), "并发读取与重新加载之后")
}

// assertPricingCacheReadable 读一遍定价相关的全部缓存，核对各项与 seedPricingStore 写入的数据
// 对得上：定价里有 meta-model（描述是写入前或重新加载之后的两条之一）而没有已停用的
// hidden-model，供应商里有 MetaVendor 与 OpenAI，meta-model 的端点类型数、启用分组与计费类型
// 符合写入的数据，全局端点映射的端点数不变。核对不上时记入用例并返回 false。
func assertPricingCacheReadable(t *testing.T, vendorID, wantModelEndpoints, wantEndpointInfos int) bool {
	t.Helper()

	pricing := GetPricing()
	meta := findPricing(pricing, "meta-model")
	if meta == nil || (meta.Description != "带元数据的模型" && meta.Description != reloadedDescription) ||
		meta.Icon != "meta-icon" || meta.VendorID != vendorID {
		t.Errorf("并发读取时 meta-model 的定价 = %+v, want 描述为写入的两条之一、图标 meta-icon、供应商 %d", meta, vendorID)
		return false
	}
	if findPricing(pricing, "hidden-model") != nil {
		t.Errorf("并发读取时定价里出现了已停用的 hidden-model: %v", pricingModelNames(pricing))
		return false
	}

	vendors := make(map[string]bool, 4)
	for _, vendor := range GetVendors() {
		vendors[vendor.Name] = true
	}
	if !vendors["MetaVendor"] || !vendors["OpenAI"] {
		t.Errorf("并发读取时供应商 = %+v, want 其中有 MetaVendor 与 OpenAI", GetVendors())
		return false
	}

	if got := len(GetModelSupportEndpointTypes("meta-model")); got != wantModelEndpoints {
		t.Errorf("并发读取时 meta-model 支持的端点类型数 = %d, want %d", got, wantModelEndpoints)
		return false
	}
	if groups := GetModelEnableGroups("meta-model"); len(groups) != 1 || groups[0] != "default" {
		t.Errorf("并发读取时 meta-model 的启用分组 = %v, want [default]", groups)
		return false
	}
	if got := len(GetModelQuotaTypes("meta-model")); got != 1 {
		t.Errorf("并发读取时 meta-model 的计费类型 = %d 种, want 1 种", got)
		return false
	}
	if got := len(GetSupportedEndpointMap()); got != wantEndpointInfos {
		t.Errorf("并发读取时全局端点映射里有 %d 个端点, want %d 个", got, wantEndpointInfos)
		return false
	}
	return true
}
