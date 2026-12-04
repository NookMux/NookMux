package channelstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// 本文件是 channelstore 的包内测试：它调用不导出的 syncDynamicRatioCache，建不出外部测试包。控制器的
// testsupport 导入 dbmigrate，而 dbmigrate 依赖本包，包内测试导入它会形成导入环，所以库在这里自开——用内存
// SQLite 按模型建出动态倍率规则表（setupDynamicRatioRuleTestDB），读库故障与系统错误日志由同包的辅助函数注入
// 与截取。同样的行为在真实数据库上由 dynamic_ratio_cache_live_test.go 复验。

// dynamicRatioFirstRatio、dynamicRatioUpdatedRatio 是用例写入 default 分组启用规则的倍率，先后取这两个值；
// dynamicRatioDisabledRatio 是同一条用例里停用规则的倍率。
const (
	dynamicRatioFirstRatio    = 1.5
	dynamicRatioUpdatedRatio  = 3
	dynamicRatioDisabledRatio = 2
)

// resetDynamicRatioCache 清空动态倍率缓存，测试结束时再清一次，别的测试不会读到本测试的缓存。
func resetDynamicRatioCache(t *testing.T) {
	t.Helper()

	SetDynamicRatioRulesForTest(nil)
	t.Cleanup(func() { SetDynamicRatioRulesForTest(nil) })
}

// seedDynamicRatioRules 以 map 行写入两条规则：default 分组、倍率 dynamicRatioFirstRatio 的启用规则，
// 与 vip 分组、倍率 dynamicRatioDisabledRatio 的停用规则。
func seedDynamicRatioRules(t *testing.T) {
	t.Helper()

	now := common.GetTimestamp()

	for i, row := range []map[string]any{
		{"group": "default", "enable": true, "ratio": dynamicRatioFirstRatio, "created_at": now, "updated_at": now},
		{"group": "vip", "enable": false, "ratio": dynamicRatioDisabledRatio, "created_at": now, "updated_at": now},
	} {
		if err := dbstore.DB.Model(&DynamicRatioRule{}).Create(row).Error; err != nil {
			t.Fatalf("写入第 %d 条规则失败: %v", i+1, err)
		}
	}
}

// setEnabledDynamicRatioRatio 把启用规则的倍率改成 ratio。
func setEnabledDynamicRatioRatio(t *testing.T, ratio float64) {
	t.Helper()

	if err := dbstore.DB.Model(&DynamicRatioRule{}).Where("enable = ?", true).Update("ratio", ratio).Error; err != nil {
		t.Fatalf("把启用规则的倍率改成 %v 失败: %v", ratio, err)
	}
}

// assertDynamicRatioCacheHolds 断言动态倍率缓存里各规则的倍率依次为 ratios。
func assertDynamicRatioCacheHolds(t *testing.T, scene string, ratios ...float64) {
	t.Helper()

	cached := GetDynamicRatioRulesFromCache()
	if len(cached) != len(ratios) {
		t.Fatalf("%s时缓存里的规则数 = %d, want %d", scene, len(cached), len(ratios))
	}
	for i, ratio := range ratios {
		if cached[i].Ratio != ratio {
			t.Errorf("%s时缓存里第 %d 条规则的倍率 = %v, want %v", scene, i+1, cached[i].Ratio, ratio)
		}
	}
}

// failDynamicRatioRuleReads 让 handle 上对 dynamic_ratio_rules 表的读取在执行前即以 injected 失败，返回解除
// 注入的函数。
func failDynamicRatioRuleReads(t *testing.T, handle *dbstore.Handle, injected error) func() {
	t.Helper()

	const callback = "test:fail_dynamic_ratio_rule_reads"
	if err := handle.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "dynamic_ratio_rules" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册读取回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除读取回调失败: %v", err)
		}
	}
}

// assertNoSysError 断言系统错误日志 logs 为空。
func assertNoSysError(t *testing.T, scene string, logs string) {
	t.Helper()

	if logs != "" {
		t.Errorf("%s时的系统错误日志 = %q, want 为空", scene, logs)
	}
}

// TestInitDynamicRatioCacheReturnsLoadError 按数据库加载动态倍率缓存：缓存里只有启用的规则；读库出错时
// 返回带着出错原因的错误，缓存保持不变，存储层自己不记系统错误日志；数据库恢复之后加载换上库里的新倍率。
func TestInitDynamicRatioCacheReturnsLoadError(t *testing.T) {
	setupDynamicRatioRuleTestDB(t)
	resetDynamicRatioCache(t)
	logs := captureChannelSysError(t)
	seedDynamicRatioRules(t)

	if err := InitDynamicRatioCache(); err != nil {
		t.Fatalf("首次加载动态倍率缓存出错: %v", err)
	}
	assertDynamicRatioCacheHolds(t, "首次加载", dynamicRatioFirstRatio)

	// 库里的倍率改掉之后，读库出错的那次加载不能把缓存换成库里的新倍率。
	setEnabledDynamicRatioRatio(t, dynamicRatioUpdatedRatio)
	injected := errors.New("注入的数据库错误")
	stop := failDynamicRatioRuleReads(t, dbstore.DB, injected)
	err := InitDynamicRatioCache()
	stop()
	if !errors.Is(err, injected) {
		t.Errorf("读库出错时 InitDynamicRatioCache 返回的错误 = %v, want 带着出错原因 %v", err, injected)
	}
	assertDynamicRatioCacheHolds(t, "读库出错时", dynamicRatioFirstRatio)
	assertNoSysError(t, "InitDynamicRatioCache 返回错误期间", logs.String())

	if err := InitDynamicRatioCache(); err != nil {
		t.Fatalf("数据库恢复之后加载动态倍率缓存出错: %v", err)
	}
	assertDynamicRatioCacheHolds(t, "数据库恢复之后", dynamicRatioUpdatedRatio)
}

// TestSyncDynamicRatioCacheLogsFailure 定时同步动态倍率缓存的每一次同步：读库出错时缓存保持不变，
// 错误带着出错原因记入系统错误日志；数据库恢复之后的同步换上库里的新倍率，没有系统错误日志。
func TestSyncDynamicRatioCacheLogsFailure(t *testing.T) {
	setupDynamicRatioRuleTestDB(t)
	resetDynamicRatioCache(t)
	logs := captureChannelSysError(t)
	seedDynamicRatioRules(t)
	if err := InitDynamicRatioCache(); err != nil {
		t.Fatalf("首次加载动态倍率缓存出错: %v", err)
	}

	setEnabledDynamicRatioRatio(t, dynamicRatioUpdatedRatio)
	injected := errors.New("注入的数据库错误")
	stop := failDynamicRatioRuleReads(t, dbstore.DB, injected)
	logs.Reset()
	syncDynamicRatioCache()
	stop()
	assertDynamicRatioCacheHolds(t, "同步时读库出错", dynamicRatioFirstRatio)
	if text := logs.String(); !strings.Contains(text, injected.Error()) {
		t.Errorf("同步时读库出错的系统错误日志 = %q, want 带着出错原因 %q", text, injected)
	}

	logs.Reset()
	syncDynamicRatioCache()
	assertDynamicRatioCacheHolds(t, "数据库恢复之后同步", dynamicRatioUpdatedRatio)
	assertNoSysError(t, "数据库恢复之后同步", logs.String())
}
