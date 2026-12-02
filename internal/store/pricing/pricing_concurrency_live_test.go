package pricingstore_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	pricingstore "github.com/NookMux/NookMux/internal/store/pricing"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// livePricingReadError 读一遍定价相关的全部缓存，核对各项与 seedLivePricing 写入的数据对得上：
// livePricingModel 带着写入的描述、图标与供应商，归在 default 分组、恰有一种计费类型，它支持的
// 端点类型数与全局端点映射的端点数同首次加载之后；供应商恰为 LiveVendor 与默认供应商 OpenAI，
// liveDefaultVendorModel 归到 OpenAI。核对不上时返回说明出处的错误。
func livePricingReadError(vendorID, wantModelEndpoints, wantEndpointInfos int) error {
	pricing := pricingstore.GetPricing()
	var metaModel, defaultVendorModel *pricingstore.Pricing
	for i := range pricing {
		switch pricing[i].ModelName {
		case livePricingModel:
			metaModel = &pricing[i]
		case liveDefaultVendorModel:
			defaultVendorModel = &pricing[i]
		}
	}
	if metaModel == nil {
		names := make([]string, 0, len(pricing))
		for _, p := range pricing {
			names = append(names, p.ModelName)
		}
		return fmt.Errorf("定价里没有 %s: %v", livePricingModel, names)
	}
	if metaModel.Description != "带元数据的模型" || metaModel.Icon != "live-icon" || metaModel.VendorID != vendorID {
		return fmt.Errorf("%s 的描述 / 图标 / 供应商 = %q / %q / %d, want 带元数据的模型 / live-icon / %d",
			livePricingModel, metaModel.Description, metaModel.Icon, metaModel.VendorID, vendorID)
	}
	if groups := pricingstore.GetModelEnableGroups(livePricingModel); len(groups) != 1 || groups[0] != "default" {
		return fmt.Errorf("%s 的启用分组 = %v, want [default]", livePricingModel, groups)
	}
	if got := len(pricingstore.GetModelQuotaTypes(livePricingModel)); got != 1 {
		return fmt.Errorf("%s 的计费类型 = %d 种, want 1 种", livePricingModel, got)
	}
	if got := len(pricingstore.GetModelSupportEndpointTypes(livePricingModel)); got != wantModelEndpoints {
		return fmt.Errorf("%s 支持的端点类型数 = %d, want %d", livePricingModel, got, wantModelEndpoints)
	}
	if got := len(pricingstore.GetSupportedEndpointMap()); got != wantEndpointInfos {
		return fmt.Errorf("全局端点映射里有 %d 个端点, want %d 个", got, wantEndpointInfos)
	}

	vendors := pricingstore.GetVendors()
	openAIVendorID := 0
	for _, vendor := range vendors {
		if vendor.Name == liveDefaultVendorName {
			openAIVendorID = vendor.ID
		}
	}
	if len(vendors) != 2 || openAIVendorID == 0 {
		return fmt.Errorf("供应商 = %+v, want 只有 LiveVendor 与 %s", vendors, liveDefaultVendorName)
	}
	if defaultVendorModel == nil || defaultVendorModel.VendorID != openAIVendorID {
		return fmt.Errorf("%s 归到的供应商 = %+v, want 默认供应商 %s（主键 %d）",
			liveDefaultVendorModel, defaultVendorModel, liveDefaultVendorName, openAIVendorID)
	}
	return nil
}

// TestLivePricingCacheConcurrentReadAndReload 在真实库上并发读取定价缓存与重新加载：一组协程
// 反复重新加载，另一组协程在读到重新加载结束之前一直读取定价相关的全部缓存。读取方每次读到的
// 各项缓存都与写入的数据对得上，重新加载期间没有出错。
func TestLivePricingCacheConcurrentReadAndReload(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	vendorID := seedLivePricing(t)
	logs := testsupport.CaptureSysError(t)
	if err := pricingstore.RefreshPricing(); err != nil {
		t.Fatalf("首次加载定价缓存出错: %v", err)
	}
	// livePricingModel 支持的端点类型数，以及全局端点映射里的端点数。
	wantModelEndpoints := len(pricingstore.GetModelSupportEndpointTypes(livePricingModel))
	wantEndpointInfos := len(pricingstore.GetSupportedEndpointMap())

	// 重新加载的协程。
	const reloaders, rounds = 2, 10
	var reloaderGroup sync.WaitGroup
	for i := 0; i < reloaders; i++ {
		reloaderGroup.Add(1)
		go func() {
			defer reloaderGroup.Done()
			for round := 0; round < rounds; round++ {
				if err := pricingstore.RefreshPricing(); err != nil {
					t.Errorf("并发重新加载出错: %v", err)
					return
				}
			}
		}()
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
				if err := livePricingReadError(vendorID, wantModelEndpoints, wantEndpointInfos); err != nil {
					t.Errorf("并发读取时定价缓存对不上写入的数据: %v", err)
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
	assertLivePricing(t, vendorID, "并发读取与重新加载之后", "带元数据的模型")
}
