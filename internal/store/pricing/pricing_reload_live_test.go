package pricingstore_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	pricingstore "github.com/NookMux/NookMux/internal/store/pricing"
	"github.com/NookMux/NookMux/internal/store/storetest"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// livePricingModel 是带元数据的启用模型，liveDefaultVendorModel 是没有元数据的启用模型，定价按名称
// 把它归到默认供应商 OpenAI。
const (
	livePricingModel       = "live-meta-model"
	liveDefaultVendorModel = "live-gpt-model"
	liveDefaultVendorName  = "OpenAI"
)

// TestLivePricingCacheKeepsDataWhenLoadFails 在真实库上加载定价缓存：带元数据的模型带着描述与
// 供应商，没有元数据的模型归到为它建立的默认供应商；渠道能力、模型元数据、供应商任一读取不出时
// RefreshPricing 返回带着出错原因的错误，缓存保持不变；数据库恢复后重新加载换上库里的新数据。
func TestLivePricingCacheKeepsDataWhenLoadFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	vendorID := seedLivePricing(t)

	require.NoError(t, pricingstore.RefreshPricing(), "首次加载定价缓存")
	assertLivePricing(t, vendorID, "首次加载", "带元数据的模型")

	// 库里的描述改掉之后，读取出错的那次加载不能把缓存换成库里的新数据。
	setLivePricingDescription(t, "更新后的描述")
	for _, table := range []string{"abilities", "models", "vendors"} {
		stop := testsupport.FailReads(t, testsupport.TableOf(table))
		err := pricingstore.RefreshPricing()
		stop()

		require.ErrorIs(t, err, testsupport.FaultError, "读取 %s 出错时 RefreshPricing 必须返回带着出错原因的错误", table)
		assertLivePricing(t, vendorID, "读取 "+table+" 出错时", "带元数据的模型")
	}

	require.NoError(t, pricingstore.RefreshPricing(), "数据库恢复后加载定价缓存")
	assertLivePricing(t, vendorID, "数据库恢复后", "更新后的描述")
}

// seedLivePricing 以 map 行写入一个启用的渠道、它开放的两个模型的能力、供应商 LiveVendor，以及
// livePricingModel 的元数据（描述、图标与供应商）。返回供应商主键。
func seedLivePricing(t *testing.T) int {
	t.Helper()

	insertLiveRows(t, &channelstore.Channel{}, []map[string]any{{
		"type": constant.ChannelTypeOpenAI, "key": "sk-pricing-live", "name": "pricing-live-channel",
		"status": common.ChannelStatusEnabled, "models": livePricingModel + "," + liveDefaultVendorModel,
		"group": "default", "priority": 0, "weight": 0, "created_time": time.Now().Unix(),
	}})
	var channelIDs []int
	require.NoError(t, dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "pricing-live-channel"}).
		Pluck("id", &channelIDs).Error, "读回渠道主键")
	require.Len(t, channelIDs, 1, "渠道 pricing-live-channel 的主键")

	abilities := make([]map[string]any, 0, 2)
	for _, model := range []string{livePricingModel, liveDefaultVendorModel} {
		abilities = append(abilities, map[string]any{
			"group": "default", "model": model, "channel_id": channelIDs[0], "enabled": true, "priority": 0, "weight": 0,
		})
	}
	insertLiveRows(t, &channelstore.Ability{}, abilities)

	insertLiveRows(t, &vendormetastore.Vendor{}, []map[string]any{{
		"name": "LiveVendor", "icon": "LiveVendor.Icon", "status": 1,
	}})
	var vendorIDs []int
	require.NoError(t, dbstore.DB.Model(&vendormetastore.Vendor{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "LiveVendor"}).
		Pluck("id", &vendorIDs).Error, "读回供应商主键")
	require.Len(t, vendorIDs, 1, "供应商 LiveVendor 的主键")

	insertLiveRows(t, &vendormetastore.Model{}, []map[string]any{{
		"model_name": livePricingModel, "name_rule": vendormetastore.NameRuleExact, "status": 1,
		"description": "带元数据的模型", "icon": "live-icon", "vendor_id": vendorIDs[0],
	}})
	return vendorIDs[0]
}

// insertLiveRows 把 rows 逐行以 map 行写入 model 所指的表。
func insertLiveRows(t *testing.T, model any, rows []map[string]any) {
	t.Helper()

	for i, row := range rows {
		if err := dbstore.DB.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
	}
}

// setLivePricingDescription 更新库里 livePricingModel 的描述。
func setLivePricingDescription(t *testing.T, description string) {
	t.Helper()

	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: livePricingModel}).
		Update("description", description).Error; err != nil {
		t.Fatalf("更新模型 %s 的描述失败: %v", livePricingModel, err)
	}
}

// assertLivePricing 断言定价缓存里 livePricingModel 的描述为 wantDescription、图标与供应商是写入的数据，
// liveDefaultVendorModel 归到供应商列表里的默认供应商 OpenAI。
func assertLivePricing(t *testing.T, vendorID int, scene, wantDescription string) {
	t.Helper()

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
		t.Fatalf("%s时定价里没有 %s", scene, livePricingModel)
	}
	if metaModel.Description != wantDescription || metaModel.Icon != "live-icon" || metaModel.VendorID != vendorID {
		t.Errorf("%s时 %s 的描述 / 图标 / 供应商 = %q / %q / %d, want %s / live-icon / %d",
			scene, livePricingModel, metaModel.Description, metaModel.Icon, metaModel.VendorID, wantDescription, vendorID)
	}

	vendors := pricingstore.GetVendors()
	var openAIVendorID int
	for _, vendor := range vendors {
		if vendor.Name == liveDefaultVendorName {
			openAIVendorID = vendor.ID
		}
	}
	if openAIVendorID == 0 {
		t.Fatalf("%s时供应商列表里没有默认供应商 %s: %+v", scene, liveDefaultVendorName, vendors)
	}
	if defaultVendorModel == nil || defaultVendorModel.VendorID != openAIVendorID {
		t.Errorf("%s时 %s 归到的供应商 = %+v, want 默认供应商 %s（主键 %d）", scene, liveDefaultVendorModel, defaultVendorModel, liveDefaultVendorName, openAIVendorID)
	}
}
