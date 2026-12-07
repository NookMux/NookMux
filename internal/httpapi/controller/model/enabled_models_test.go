package modelcontroller_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	modelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/model"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// enabledModelsRequest 请求启用模型清单。
func enabledModelsRequest() testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/channel/models_enabled",
		Target:  "/api/channel/models_enabled",
	}
}

// seedAbilityOfModel 以 map 行写入一个渠道及它在 default 分组下对 model 的能力；enabled
// 同时决定渠道与能力是否启用。
func seedAbilityOfModel(t *testing.T, name, model string, enabled bool) {
	t.Helper()

	status := common.ChannelStatusManuallyDisabled
	if enabled {
		status = common.ChannelStatusEnabled
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + name,
		"name":         name,
		"status":       status,
		"models":       model,
		"group":        "default",
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      "default",
		"model":      model,
		"channel_id": ids[0],
		"enabled":    enabled,
		"priority":   0,
		"weight":     0,
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 对模型 %s 的能力失败: %v", name, model, err)
	}
}

// assertEnabledModelsRequestListsEnabledModels 启用模型清单是启用能力引用的模型，
// 停用渠道的模型不在其中。
func assertEnabledModelsRequestListsEnabledModels(t *testing.T) {
	t.Helper()

	seedAbilityOfModel(t, "enabled-models-b", "enabled-model-b", true)
	seedAbilityOfModel(t, "enabled-models-a", "enabled-model-a", true)
	seedAbilityOfModel(t, "enabled-models-off", "enabled-model-off", false)

	var models []string
	response := testsupport.Call(t, modelcontroller.EnabledListModels, enabledModelsRequest())
	testsupport.AssertAPISuccess(t, response)
	testsupport.DecodeData(t, response, &models)
	slices.Sort(models)
	if got, want := models, []string{"enabled-model-a", "enabled-model-b"}; !slices.Equal(got, want) {
		t.Errorf("启用模型清单 = %q, want %q", got, want)
	}
}

// assertEnabledModelsRequestStopsOnReadFailure 读取渠道能力失败时，启用模型清单接口以数据库
// 错误结束并记系统日志，不以空清单返回成功。
func assertEnabledModelsRequestStopsOnReadFailure(t *testing.T) {
	t.Helper()

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, testsupport.TableOf("abilities"))
	got := testsupport.Call(t, modelcontroller.EnabledListModels, enabledModelsRequest())
	stop()

	testsupport.AssertAPIFailure(t, got, i18n.MsgDatabaseError)
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("读取失败时的系统日志 = %q, want 含 %q", logs.String(), testsupport.FaultError.Error())
	}
}

func TestEnabledModelsRequestStopsOnReadFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertEnabledModelsRequestStopsOnReadFailure(t)
}
