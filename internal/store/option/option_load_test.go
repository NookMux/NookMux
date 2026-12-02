package optionstore

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/manager"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/config/ratio"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件验证从数据库加载配置时的错误处理：读配置失败、加载过程中的迁移写入失败时，
// InitOptionMap 与 loadOptionsFromDatabase 返回带上下文与数据库错误本身的错误，定时同步
// 把错误记进 SysError 后在下一次同步重试；几项随加载执行的迁移在顺利时照常完成。

// errLoadFault 是故障注入让语句失败时返回的错误。
var errLoadFault = errors.New("注入的数据库错误")

var loadFaultSequence atomic.Int64

// openLoadTestDB 打开一个临时文件上的 SQLite 库，migrateOptions 为真时建出 options 表并写入
// given 列出的配置项（键 → 取值），让 dbstore.DB 指向它；测试结束后关闭并复原 dbstore.DB。
func openLoadTestDB(t *testing.T, migrateOptions bool, given map[string]string) *dbstore.Handle {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "options-load.db")), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	previous := dbstore.DB
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB = handle
	t.Cleanup(func() { dbstore.DB = previous })

	if !migrateOptions {
		return handle
	}
	if err := db.AutoMigrate(&Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
	for key, value := range given {
		if err := handle.Model(&Option{}).Create(map[string]any{"key": key, "value": value}).Error; err != nil {
			t.Fatalf("写入配置项 %s 失败: %v", key, err)
		}
	}
	return handle
}

// restoreLoadRuntimeState 把加载配置会改写的进程级状态在测试结束后复原：配置映射、自动重试
// 开关、价格表与倍率表、工具计费规则、免费模型预扣额度，以及 modules 列出的已注册配置模块。
func restoreLoadRuntimeState(t *testing.T, modules ...string) {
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
	for _, name := range modules {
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

// captureLoadSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureLoadSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// assertNoLoadSysError 断言被测的加载没有输出 SysError。
func assertNoLoadSysError(t *testing.T, logs *bytes.Buffer) {
	t.Helper()

	if logs.Len() > 0 {
		t.Errorf("不应输出 SysError，得到: %s", logs.String())
	}
}

// loadFaultSlot 是某一类写语句的故障注入挂载点。
type loadFaultSlot struct {
	before func(name string, fn func(*gorm.DB)) error
	remove func(name string) error
}

// injectLoadFault 让 handle 上 options 表里的 slot 类语句在执行前以 errLoadFault 失败，返回
// 撤销注入的函数，测试结束时也会撤销。
func injectLoadFault(t *testing.T, handle *dbstore.Handle, slot loadFaultSlot) (stop func()) {
	t.Helper()

	name := fmt.Sprintf("test:load_fault_%d", loadFaultSequence.Add(1))
	if err := slot.before(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			_ = tx.AddError(errLoadFault)
		}
	}); err != nil {
		t.Fatalf("注册故障注入失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("撤销故障注入失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// optionCreateSlot、optionUpdateSlot、optionDeleteSlot 给出 options 表上三类写语句的故障
// 注入挂载点。
func optionCreateSlot(handle *dbstore.Handle) loadFaultSlot {
	creates := handle.Callback().Create()
	return loadFaultSlot{before: creates.Before("gorm:create").Register, remove: creates.Remove}
}

func optionUpdateSlot(handle *dbstore.Handle) loadFaultSlot {
	updates := handle.Callback().Update()
	return loadFaultSlot{before: updates.Before("gorm:update").Register, remove: updates.Remove}
}

func optionDeleteSlot(handle *dbstore.Handle) loadFaultSlot {
	deletes := handle.Callback().Delete()
	return loadFaultSlot{before: deletes.Before("gorm:delete").Register, remove: deletes.Remove}
}

// storedOptionValues 读回 options 表的全部行，按键索引。
func storedOptionValues(t *testing.T, handle *dbstore.Handle) map[string]string {
	t.Helper()

	var rows []*Option
	if err := handle.Find(&rows).Error; err != nil {
		t.Fatalf("读回 options 表失败: %v", err)
	}
	got := make(map[string]string, len(rows))
	for _, row := range rows {
		got[row.Key] = row.Value
	}
	return got
}

// assertStoredOptions 断言 options 表里恰好是 want 列出的配置行（键 → 取值）。
func assertStoredOptions(t *testing.T, handle *dbstore.Handle, want map[string]string) {
	t.Helper()

	got := storedOptionValues(t, handle)
	for key, value := range want {
		if got[key] != value {
			t.Errorf("配置项 %s = %q, want %q", key, got[key], value)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("options 表里多出配置项 %s = %q", key, got[key])
		}
	}
}

// retryEnabledRowValue 是自动重试开关落库时的取值：库里没有这一行时按重试次数定下。
func retryEnabledRowValue() string {
	return fmt.Sprint(common.RetryTimes > 0)
}

// legacyToolBillingRulesJSON 是换成 conditions 格式之前的工具计费规则。
const legacyToolBillingRulesJSON = "[\n\t{\n\t\t\"id\": \"legacy_web_search_exact\",\n\t\t\"name\": \"Legacy Web Search Exact\",\n\t\t\"tool_type\": \"web_search\",\n\t\t\"billing_mode\": \"per_call\",\n\t\t\"price\": 0.02,\n\t\t\"model_filter\": \"gpt-4o\",\n\t\t\"provider\": \"openai\",\n\t\t\"enabled\": true\n\t}\n]"

// TestInitOptionMapReturnsReadError options 表读不出来时 InitOptionMap 返回带着数据库错误本身的
// 错误，不输出 SysError。
func TestInitOptionMapReturnsReadError(t *testing.T) {
	// 库里没有 options 表。
	openLoadTestDB(t, false, nil)
	restoreLoadRuntimeState(t)
	logs := captureLoadSysError(t)

	err := InitOptionMap()
	if err == nil || !strings.Contains(err.Error(), "读取配置失败") {
		t.Fatalf("读配置失败时应返回带上下文的错误，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "options") {
		t.Errorf("错误 %q 应带着数据库错误本身", err.Error())
	}
	assertNoLoadSysError(t, logs)
}

// requireLoadFault 断言 err 带着注入的数据库错误，并且提到了 mention 指出的配置项。
func requireLoadFault(t *testing.T, err error, mention string) {
	t.Helper()

	if !errors.Is(err, errLoadFault) {
		t.Fatalf("应返回带注入错误的错误，得到 %v", err)
	}
	if !strings.Contains(err.Error(), mention) {
		t.Errorf("错误 %q 应提到 %s", err.Error(), mention)
	}
}

// TestInitOptionMapReturnsWriteErrors 加载过程中的迁移写入失败时返回带着出错的配置项与数据库
// 错误本身的错误，不输出 SysError；出错之前的写入保留、出错的那一步没有做成。故障解除后
// 再加载一次，迁移全部完成。
func TestInitOptionMapReturnsWriteErrors(t *testing.T) {
	t.Run("持久化工具计费规则", func(t *testing.T) {
		handle := openLoadTestDB(t, true, map[string]string{"tool_billing_setting.rules": legacyToolBillingRulesJSON})
		restoreLoadRuntimeState(t, "tool_billing_setting")
		logs := captureLoadSysError(t)
		stop := injectLoadFault(t, handle, optionUpdateSlot(handle))

		requireLoadFault(t, InitOptionMap(), "tool_billing_setting.rules")
		if got := storedOptionValues(t, handle)["tool_billing_setting.rules"]; got != legacyToolBillingRulesJSON {
			t.Errorf("写入失败的工具计费规则被改成了 %q", got)
		}
		assertNoLoadSysError(t, logs)

		stop()
		if err := InitOptionMap(); err != nil {
			t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
		}
		migrated := storedOptionValues(t, handle)["tool_billing_setting.rules"]
		if migrated == legacyToolBillingRulesJSON || !strings.Contains(migrated, "conditions") {
			t.Errorf("故障解除后的工具计费规则没有换成 conditions 格式: %s", migrated)
		}
	})

	t.Run("创建免费模型预扣额度的配置行", func(t *testing.T) {
		const toggle = "quota_setting.enable_free_model_pre_consume"
		handle := openLoadTestDB(t, true, map[string]string{toggle: "false"})
		restoreLoadRuntimeState(t, "quota_setting")
		logs := captureLoadSysError(t)
		stop := injectLoadFault(t, handle, optionCreateSlot(handle))

		requireLoadFault(t, InitOptionMap(), "quota_setting.free_model_pre_consumed_quota")
		// 出错即停：旧开关的行还没有删除。
		assertStoredOptions(t, handle, map[string]string{toggle: "false"})
		assertNoLoadSysError(t, logs)

		stop()
		if err := InitOptionMap(); err != nil {
			t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
		}
		assertMigratedAfterQuotaToggle(t, handle)
	})

	t.Run("写入免费模型预扣额度", func(t *testing.T) {
		const (
			toggle = "quota_setting.enable_free_model_pre_consume"
			quota  = "quota_setting.free_model_pre_consumed_quota"
		)
		handle := openLoadTestDB(t, true, map[string]string{toggle: "false", quota: "900"})
		restoreLoadRuntimeState(t, "quota_setting")
		logs := captureLoadSysError(t)
		stop := injectLoadFault(t, handle, optionUpdateSlot(handle))

		requireLoadFault(t, InitOptionMap(), quota)
		assertStoredOptions(t, handle, map[string]string{toggle: "false", quota: "900"})
		assertNoLoadSysError(t, logs)

		stop()
		if err := InitOptionMap(); err != nil {
			t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
		}
		assertMigratedAfterQuotaToggle(t, handle)
	})

	t.Run("删除免费模型预扣开关", func(t *testing.T) {
		const toggle = "quota_setting.enable_free_model_pre_consume"
		handle := openLoadTestDB(t, true, map[string]string{toggle: "true"})
		restoreLoadRuntimeState(t, "quota_setting")
		logs := captureLoadSysError(t)
		stop := injectLoadFault(t, handle, optionDeleteSlot(handle))

		requireLoadFault(t, InitOptionMap(), toggle)
		assertStoredOptions(t, handle, map[string]string{toggle: "true"})
		assertNoLoadSysError(t, logs)

		stop()
		if err := InitOptionMap(); err != nil {
			t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
		}
		// 开关原来是开着的：没有额度配置行要写，只补上自动重试开关。
		assertStoredOptions(t, handle, map[string]string{"AutomaticRetryEnabled": retryEnabledRowValue()})
	})

	t.Run("写入自动重试开关", func(t *testing.T) {
		handle := openLoadTestDB(t, true, map[string]string{"Notice": "keep"})
		restoreLoadRuntimeState(t)
		logs := captureLoadSysError(t)
		stop := injectLoadFault(t, handle, optionCreateSlot(handle))

		requireLoadFault(t, InitOptionMap(), "AutomaticRetryEnabled")
		assertStoredOptions(t, handle, map[string]string{"Notice": "keep"})
		assertNoLoadSysError(t, logs)

		stop()
		if err := InitOptionMap(); err != nil {
			t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
		}
		assertStoredOptions(t, handle, map[string]string{
			"Notice":                "keep",
			"AutomaticRetryEnabled": retryEnabledRowValue(),
		})
	})

	// 数据看板迁移之前的状态：两行旧配置，自动重试开关已有配置行（这一行排在数据看板迁移
	// 之前处理，已有行时不再写入）。
	given := map[string]string{
		"DataExportEnabled": "false", "DataExportInterval": "1", "AutomaticRetryEnabled": "true",
	}
	// migratedDashboardRows 是旧值换算出的数据看板配置：三项指标开关全部关闭，刷新间隔是
	// 1 分钟换算的 60 秒。
	migratedDashboardRows := map[string]string{
		"dashboard_config.quota_data_enabled":          "false",
		"dashboard_config.user_analytics_enabled":      "false",
		"dashboard_config.rankings_enabled":            "false",
		"dashboard_config.quota_data_refresh_interval": "60",
		"dashboard_config.rankings_refresh_interval":   "60",
	}
	for _, tt := range []struct {
		name    string
		slot    func(*dbstore.Handle) loadFaultSlot
		mention string
		// after 是加载失败之后 options 表里应有的行。
		after map[string]string
	}{
		{
			name:    "写入数据看板配置",
			slot:    optionCreateSlot,
			mention: "dashboard_config.quota_data_enabled",
			// 出错即停：一行都没写，旧配置项的行也还没有删除。
			after: given,
		},
		{
			name:    "删除旧数据看板配置",
			slot:    optionDeleteSlot,
			mention: "DataExportEnabled",
			// 删除排在写入之后：换算出的数据看板配置都已落库，旧配置项的行也还在。
			after: joinedMaps(migratedDashboardRows, given),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handle := openLoadTestDB(t, true, given)
			restoreLoadRuntimeState(t, "dashboard_config")
			logs := captureLoadSysError(t)
			stop := injectLoadFault(t, handle, tt.slot(handle))

			requireLoadFault(t, InitOptionMap(), tt.mention)
			assertStoredOptions(t, handle, tt.after)
			assertNoLoadSysError(t, logs)

			stop()
			if err := InitOptionMap(); err != nil {
				t.Fatalf("故障解除后 InitOptionMap 失败: %v", err)
			}
			assertStoredOptions(t, handle, joinedMaps(migratedDashboardRows, map[string]string{
				"AutomaticRetryEnabled": "true",
			}))
		})
	}
}

// joinedMaps 把 overlays 逐个覆盖到 base 的副本上并返回副本。
func joinedMaps(base map[string]string, overlays ...map[string]string) map[string]string {
	joined := make(map[string]string, len(base))
	for key, value := range base {
		joined[key] = value
	}
	for _, overlay := range overlays {
		for key, value := range overlay {
			joined[key] = value
		}
	}
	return joined
}

// assertMigratedAfterQuotaToggle 免费模型预扣开关迁移完成之后 options 表里应有的行：开关的行
// 已删除，额度是 0；库里没有自动重试开关的行，加载时一并补上。
func assertMigratedAfterQuotaToggle(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	assertStoredOptions(t, handle, map[string]string{
		"quota_setting.free_model_pre_consumed_quota": "0",
		"AutomaticRetryEnabled":                       retryEnabledRowValue(),
	})
}

// TestInitOptionMapRunsLegacyMigrations 加载顺利时，随加载执行的几项迁移照常完成：工具计费
// 规则换成 conditions 格式并落库，免费模型预扣开关换成额度配置行，自动重试开关按重试次数
// 定下初始取值并落库，数据看板的旧配置换算成 dashboard_config 之后删除；已在新面板保存过的
// 字段以 dashboard_config 为准。
func TestInitOptionMapRunsLegacyMigrations(t *testing.T) {
	handle := openLoadTestDB(t, true, map[string]string{
		"tool_billing_setting.rules":                  legacyToolBillingRulesJSON,
		"quota_setting.enable_free_model_pre_consume": "false",
		"DataExportEnabled":                           "false",
		"DataExportInterval":                          "10",
		"DataExportDefaultTime":                       "hour",
		"dashboard_config.quota_data_enabled":         "true",
		"Notice":                                      "keep",
	})
	restoreLoadRuntimeState(t, "tool_billing_setting", "quota_setting", "dashboard_config")
	logs := captureLoadSysError(t)

	if err := InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}

	// 旧值 DataExportInterval 的单位是分钟，换算成秒；开关关闭时三项指标全部关闭，已在
	// 新面板保存过的 quota_data_enabled 保持 true。
	want := map[string]string{
		"dashboard_config.quota_data_enabled":          "true",
		"dashboard_config.user_analytics_enabled":      "false",
		"dashboard_config.rankings_enabled":            "false",
		"dashboard_config.quota_data_refresh_interval": "600",
		"dashboard_config.rankings_refresh_interval":   "600",
		"quota_setting.free_model_pre_consumed_quota":  "0",
		"AutomaticRetryEnabled":                        retryEnabledRowValue(),
		"Notice":                                       "keep",
	}
	stored := storedOptionValues(t, handle)
	migrated := stored["tool_billing_setting.rules"]
	if migrated == legacyToolBillingRulesJSON || !strings.Contains(migrated, "conditions") {
		t.Errorf("加载之后工具计费规则没有换成 conditions 格式: %s", migrated)
	}
	// 连同换算后的工具计费规则在内，options 表里恰好是这些行：旧配置项的行都已删除。
	want["tool_billing_setting.rules"] = migrated
	assertStoredOptions(t, handle, want)
	assertNoLoadSysError(t, logs)
}

// TestSyncOptionsRecordsLoadFailure 同步时读配置失败：错误记进 SysError，同步正常返回，下一次
// 同步照常加载；读得出来时不输出 SysError。
func TestSyncOptionsRecordsLoadFailure(t *testing.T) {
	handle := openLoadTestDB(t, true, map[string]string{"Notice": "keep"})
	restoreLoadRuntimeState(t)
	logs := captureLoadSysError(t)

	// 与生产启动顺序一致：先整体加载一次，之后定时同步。
	if err := InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}
	// 表还在时同步成功。
	syncOptions()
	assertNoLoadSysError(t, logs)

	if err := handle.Migrator().DropTable(&Option{}); err != nil {
		t.Fatalf("删除 options 表失败: %v", err)
	}
	syncOptions()
	if output := logs.String(); !strings.Contains(output, "failed to sync options from database") {
		t.Errorf("读配置失败时同步应把错误记进 SysError，得到: %q", output)
	}

	// 故障解除后，下一次同步照常加载。
	if err := handle.AutoMigrate(&Option{}); err != nil {
		t.Fatalf("重建 options 表失败: %v", err)
	}
	if err := handle.Model(&Option{}).Create(map[string]any{"key": "ModelRatio", "value": "{\"m\":1}"}).Error; err != nil {
		t.Fatalf("写入配置项失败: %v", err)
	}
	syncOptions()
	if _, ok := ratio.GetModelRatioCopy()["m"]; !ok {
		t.Error("故障解除后的同步没有加载配置")
	}
}
