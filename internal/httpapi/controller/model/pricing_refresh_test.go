package modelcontroller_test

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	modelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/model"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	pricingstore "github.com/NookMux/NookMux/internal/store/pricing"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
)

// 定价缓存按渠道开放的能力建立条目。pricingRefreshListedModel 是渠道开放了能力的模型，定价
// 缓存里有它的条目，描述取自模型元数据；pricingRefreshCreatedModel 是用例经接口新增、再删除的
// 模型，没有渠道开放它。
const (
	pricingRefreshListedModel  = "pricing-refresh-listed-model"
	pricingRefreshCreatedModel = "pricing-refresh-created-model"

	// pricingRefreshListedModel 的描述在用例开始时与经接口修改之后的取值。
	pricingRefreshOriginalDescription = "修改之前的描述"
	pricingRefreshUpdatedDescription  = "修改之后的描述"
)

// openModelPricingRefreshTestDB 用 SQLite 准备本文件断言用到的表：模型元数据、供应商、审计日志，
// 以及定价缓存读取的渠道与能力。
func openModelPricingRefreshTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &vendormetastore.Model{}, &vendormetastore.Vendor{},
		&channelstore.Channel{}, &channelstore.Ability{}, &auditstore.AuditLog{})
}

// seedPricingRefreshModels 以 map 行写入一个启用渠道、它对 pricingRefreshListedModel 的启用能力，
// 以及这个模型的元数据：启用、描述为 pricingRefreshOriginalDescription。
func seedPricingRefreshModels(t *testing.T) {
	t.Helper()

	now := common.GetTimestamp()
	insertPricingRefreshRows(t, &channelstore.Channel{}, []map[string]any{{
		"type": constant.ChannelTypeOpenAI, "key": "sk-pricing-refresh", "name": "pricing-refresh-channel",
		"status": common.ChannelStatusEnabled, "models": pricingRefreshListedModel,
		"group": "default", "priority": 0, "weight": 0, "created_time": now,
	}})
	var channelIDs []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", "pricing-refresh-channel").
		Pluck("id", &channelIDs).Error; err != nil {
		t.Fatalf("读回渠道 pricing-refresh-channel 的主键失败: %v", err)
	}
	if len(channelIDs) != 1 {
		t.Fatalf("渠道 pricing-refresh-channel 的主键 = %v, want 恰好一个", channelIDs)
	}
	insertPricingRefreshRows(t, &channelstore.Ability{}, []map[string]any{{
		"group": "default", "model": pricingRefreshListedModel, "channel_id": channelIDs[0],
		"enabled": true, "priority": 0, "weight": 0,
	}})
	insertPricingRefreshRows(t, &vendormetastore.Model{}, []map[string]any{{
		"model_name": pricingRefreshListedModel, "name_rule": vendormetastore.NameRuleExact, "status": 1,
		"description": pricingRefreshOriginalDescription, "created_time": now, "updated_time": now,
	}})
}

// insertPricingRefreshRows 把 rows 逐行以 map 行写入 model 所指的表。
func insertPricingRefreshRows(t *testing.T, model any, rows []map[string]any) {
	t.Helper()

	for i, row := range rows {
		if err := dbstore.DB.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
	}
}

// loadPricingRefreshModel 读回名为 modelName 的未软删除模型，模型不存在时 found 为 false。
func loadPricingRefreshModel(t *testing.T, modelName string) (vendormetastore.Model, bool) {
	t.Helper()

	var models []vendormetastore.Model
	if err := dbstore.DB.Where("model_name = ?", modelName).Find(&models).Error; err != nil {
		t.Fatalf("读回模型 %s 失败: %v", modelName, err)
	}
	if len(models) == 0 {
		return vendormetastore.Model{}, false
	}
	return models[0], true
}

// pricingRefreshModelID 返回名为 modelName 的未软删除模型的主键。
func pricingRefreshModelID(t *testing.T, modelName string) int {
	t.Helper()

	model, found := loadPricingRefreshModel(t, modelName)
	if !found {
		t.Fatalf("库里没有模型 %s", modelName)
	}
	return model.Id
}

// pricingCacheDescription 返回定价缓存里 modelName 的描述；缓存里没有这个模型时 found 为 false。
func pricingCacheDescription(modelName string) (description string, found bool) {
	for _, pricing := range pricingstore.GetPricing() {
		if pricing.ModelName == modelName {
			return pricing.Description, true
		}
	}
	return "", false
}

// createPricingRefreshModel 经新增接口写入名为 modelName 的模型。
func createPricingRefreshModel(t *testing.T, modelName string) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.CreateModelMeta, testsupport.Request{
		Method:  http.MethodPost,
		Pattern: "/api/models/",
		Target:  "/api/models/",
		Body:    "{\"model_name\":\"" + modelName + "\"}",
	})
}

// updatePricingRefreshDescription 经修改接口把模型 modelID 整行写回：名称仍为 modelName，启用，
// 描述改为 description。
func updatePricingRefreshDescription(t *testing.T, modelID int, modelName, description string) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.UpdateModelMeta, testsupport.Request{
		Method:  http.MethodPut,
		Pattern: "/api/models/",
		Target:  "/api/models/",
		Body:    "{\"id\":" + strconv.Itoa(modelID) + ",\"model_name\":\"" + modelName + "\",\"status\":1,\"description\":\"" + description + "\"}",
	})
}

// deletePricingRefreshModel 经删除接口删除主键为 modelID 的模型。
func deletePricingRefreshModel(t *testing.T, modelID int) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.DeleteModelMeta, testsupport.Request{
		Method:  http.MethodDelete,
		Pattern: "/api/models/:id",
		Target:  "/api/models/" + strconv.Itoa(modelID),
	})
}

// assertPricingRefreshFailureLogged 断言系统错误日志 logs 里记着：模型元数据的改动 action 已经
// 成功，主键为 modelID 的模型改动之后定价缓存没能重新计算，并带着故障注入的出错原因。
func assertPricingRefreshFailureLogged(t *testing.T, logs *bytes.Buffer, action string, modelID int) {
	t.Helper()

	for _, text := range []string{
		"model " + action + " (id " + strconv.Itoa(modelID) + ") succeeded but pricing cache was not refreshed",
		testsupport.FaultError.Error(),
	} {
		if !strings.Contains(logs.String(), text) {
			t.Errorf("%s 之后的系统错误日志 = %q, want 其中含有 %q", action, logs.String(), text)
		}
	}
}

// assertPricingCacheDescription 断言定价缓存里 pricingRefreshListedModel 的描述为 want。
func assertPricingCacheDescription(t *testing.T, scene, want string) {
	t.Helper()

	description, found := pricingCacheDescription(pricingRefreshListedModel)
	if !found || description != want {
		t.Errorf("%s时定价缓存里 %s 的描述 = %q（存在 %v）, want %q", scene, pricingRefreshListedModel, description, found, want)
	}
}

// assertModelChangeSurvivesPricingRefreshFailure 模型元数据的新增、修改、删除落库之后重新计算定价
// 缓存出错时，接口仍按成功返回，改动已经写进数据库；系统错误日志记下改动已经成功、定价缓存
// 没能重新计算，并带着出错原因。定价缓存保留重新计算之前的数据；数据库恢复之后，下一次改动
// 之后的重新计算把缓存换成与库里的数据一致。
func assertModelChangeSurvivesPricingRefreshFailure(t *testing.T) {
	t.Helper()

	seedPricingRefreshModels(t)
	if err := pricingstore.RefreshPricing(); err != nil {
		t.Fatalf("加载定价缓存出错: %v", err)
	}
	assertPricingCacheDescription(t, "首次加载", pricingRefreshOriginalDescription)
	logs := testsupport.CaptureSysError(t)

	// 新增：模型写进了库，定价缓存没有重新计算。
	stop := testsupport.FailReads(t, testsupport.TableOf("abilities"))
	testsupport.AssertAPISuccess(t, createPricingRefreshModel(t, pricingRefreshCreatedModel))
	stop()
	createdID := pricingRefreshModelID(t, pricingRefreshCreatedModel)
	assertPricingRefreshFailureLogged(t, logs, "creation", createdID)

	// 修改：描述写进了库，定价缓存里仍是修改之前的描述。
	listedID := pricingRefreshModelID(t, pricingRefreshListedModel)
	stop = testsupport.FailReads(t, testsupport.TableOf("abilities"))
	logs.Reset()
	testsupport.AssertAPISuccess(t, updatePricingRefreshDescription(t, listedID, pricingRefreshListedModel, pricingRefreshUpdatedDescription))
	stop()
	if model, found := loadPricingRefreshModel(t, pricingRefreshListedModel); !found || model.Description != pricingRefreshUpdatedDescription {
		t.Errorf("修改之后库里的模型 = %+v（存在 %v）, want 描述为 %s", model, found, pricingRefreshUpdatedDescription)
	}
	assertPricingCacheDescription(t, "修改之后重新计算出错时", pricingRefreshOriginalDescription)
	assertPricingRefreshFailureLogged(t, logs, "update", listedID)

	// 删除：模型从库里删掉了。
	stop = testsupport.FailReads(t, testsupport.TableOf("abilities"))
	logs.Reset()
	testsupport.AssertAPISuccess(t, deletePricingRefreshModel(t, createdID))
	stop()
	if _, found := loadPricingRefreshModel(t, pricingRefreshCreatedModel); found {
		t.Errorf("删除之后库里仍有模型 %s", pricingRefreshCreatedModel)
	}
	assertPricingRefreshFailureLogged(t, logs, "deletion", createdID)

	// 数据库恢复之后：改动之后的重新计算成功，没有系统错误日志，定价缓存换成库里的数据。
	logs.Reset()
	testsupport.AssertAPISuccess(t, createPricingRefreshModel(t, "pricing-refresh-recovered-model"))
	if text := logs.String(); text != "" {
		t.Errorf("数据库恢复之后新增模型的系统错误日志 = %q, want 为空", text)
	}
	assertPricingCacheDescription(t, "数据库恢复之后", pricingRefreshUpdatedDescription)
}

func TestModelChangeSurvivesPricingRefreshFailure(t *testing.T) {
	openModelPricingRefreshTestDB(t)
	assertModelChangeSurvivesPricingRefreshFailure(t)
}
