package optionstore_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/manager"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/config/ratio"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/gin-gonic/gin"
)

// legacyLoadToolBillingRules 是换成 conditions 格式之前的工具计费规则。
const legacyLoadToolBillingRules = `[
	{
		"id": "legacy_web_search_exact",
		"name": "Legacy Web Search Exact",
		"tool_type": "web_search",
		"billing_mode": "per_call",
		"price": 0.02,
		"model_filter": "gpt-4o",
		"provider": "openai",
		"enabled": true
	}
]`

// legacyLoadGiven 是迁移之前的配置行：换成 conditions 格式之前的工具计费规则、已下线的
// 免费模型预扣开关、数据看板的三个旧配置项，以及一行不在迁移范围内的配置。
var legacyLoadGiven = map[string]string{
	"tool_billing_setting.rules":                  legacyLoadToolBillingRules,
	"quota_setting.enable_free_model_pre_consume": "false",
	"DataExportEnabled":                           "false",
	"DataExportInterval":                          "10",
	"DataExportDefaultTime":                       "hour",
	"dashboard_config.quota_data_enabled":         "true",
	"Notice":                                      "keep",
}

// legacyLoadRemoved 是迁移之后不再留在 options 表里的旧配置键。它们的行由
// optionstore.DeleteOptions 删除：免费模型预扣开关是一个键，数据看板的旧配置是三个键。
var legacyLoadRemoved = []string{
	"quota_setting.enable_free_model_pre_consume",
	"DataExportEnabled", "DataExportInterval", "DataExportDefaultTime",
}

// TestLiveInitOptionMapRunsLegacyMigrations 在真实数据库上加载配置时，随加载执行的迁移
// 照常完成：工具计费规则换成 conditions 格式并落库，免费模型预扣开关换成额度配置行，
// 自动重试开关按重试次数定下取值并落库，数据看板的旧配置换算成 dashboard_config，旧配置项
// 的行经 DeleteOptions 删除（一个键与三个键）；已在新面板保存过的字段以 dashboard_config
// 为准，迁移范围外的配置行不动，全程不输出 SysError。
func TestLiveInitOptionMapRunsLegacyMigrations(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	for key, value := range legacyLoadGiven {
		if err := dbstore.DB.Model(&optionstore.Option{}).Create(map[string]any{"key": key, "value": value}).Error; err != nil {
			t.Fatalf("写入配置项 %s 失败: %v", key, err)
		}
	}
	restoreLegacyLoadState(t)
	logs := captureLegacyLoadSysError(t)

	if err := optionstore.InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}

	// 旧值 DataExportInterval 的单位是分钟，换算成秒；开关关闭时三项指标全部关闭，已在
	// 新面板保存过的 quota_data_enabled 保持 true。库里没有自动重试开关的行，加载时按重试
	// 次数定下取值并补上。
	want := map[string]string{
		"dashboard_config.quota_data_enabled":          "true",
		"dashboard_config.user_analytics_enabled":      "false",
		"dashboard_config.rankings_enabled":            "false",
		"dashboard_config.quota_data_refresh_interval": "600",
		"dashboard_config.rankings_refresh_interval":   "600",
		"quota_setting.free_model_pre_consumed_quota":  "0",
		"AutomaticRetryEnabled":                        fmt.Sprint(common.RetryTimes > 0),
		"Notice":                                       "keep",
	}
	stored := storedLegacyLoadOptions(t)
	migrated := stored["tool_billing_setting.rules"]
	if migrated == legacyLoadToolBillingRules || !strings.Contains(migrated, "conditions") {
		t.Errorf("加载之后工具计费规则没有换成 conditions 格式: %s", migrated)
	}
	for key, value := range want {
		if stored[key] != value {
			t.Errorf("加载之后配置项 %s = %q, want %q", key, stored[key], value)
		}
	}
	for _, key := range legacyLoadRemoved {
		if _, ok := stored[key]; ok {
			t.Errorf("加载之后旧配置项 %s 仍在 options 表里", key)
		}
	}
	if output := logs.String(); output != "" {
		t.Errorf("加载不应输出 SysError，得到: %s", output)
	}
}

// storedLegacyLoadOptions 读回主库 options 表的全部行，按键索引。
func storedLegacyLoadOptions(t *testing.T) map[string]string {
	t.Helper()

	rows, err := optionstore.AllOption()
	if err != nil {
		t.Fatalf("读回 options 表失败: %v", err)
	}
	stored := make(map[string]string, len(rows))
	for _, row := range rows {
		stored[row.Key] = row.Value
	}
	return stored
}

// restoreLegacyLoadState 把加载配置会改写的进程级状态在测试结束后复原：配置映射、自动
// 重试开关、价格表与倍率表、工具计费规则、免费模型预扣额度，以及迁移会写到的配置模块
// 里已注册的那些（测试进程没有导入的模块没有注册，加载时不会被改写）。
func restoreLegacyLoadState(t *testing.T) {
	t.Helper()

	previousOptionMap, previousRetryEnabled := common.OptionMap, common.AutomaticRetryEnabled
	previousPrice, previousRatio := ratio.ModelPrice2JSONString(), ratio.ModelRatio2JSONString()
	previousRules := append([]operation.ToolBillingRule(nil), operation.GetToolBillingRules()...)
	previousFreeQuota := operation.GetQuotaSetting().FreeModelPreConsumedQuota
	type module struct {
		config any
		values map[string]string
	}
	var modulesBefore []module
	for _, name := range []string{"tool_billing_setting", "quota_setting", "dashboard_config"} {
		config := manager.GlobalConfig.Get(name)
		if config == nil {
			continue
		}
		values, err := manager.ConfigToMap(config)
		if err != nil {
			t.Fatalf("读取配置模块 %s 失败: %v", name, err)
		}
		modulesBefore = append(modulesBefore, module{config: config, values: values})
	}

	t.Cleanup(func() {
		if err := ratio.UpdateModelPriceByJSONString(previousPrice); err != nil {
			t.Errorf("复原价格表失败: %v", err)
		}
		if err := ratio.UpdateModelRatioByJSONString(previousRatio); err != nil {
			t.Errorf("复原倍率表失败: %v", err)
		}
		operation.UpdateToolBillingRules(previousRules)
		operation.GetQuotaSetting().FreeModelPreConsumedQuota = previousFreeQuota
		for _, before := range modulesBefore {
			if err := manager.UpdateConfigFromMap(before.config, before.values); err != nil {
				t.Errorf("复原配置模块失败: %v", err)
			}
		}
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptionMap
		common.OptionMapRWMutex.Unlock()
		common.AutomaticRetryEnabled = previousRetryEnabled
	})
}

// captureLegacyLoadSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureLegacyLoadSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}
