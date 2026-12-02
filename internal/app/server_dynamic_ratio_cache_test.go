package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// dynamicRatioStartupRatio 是启动用例写进规则表的启用规则的倍率。
const dynamicRatioStartupRatio = 1.5

// emptyDynamicRatioCache 清空动态倍率缓存，测试结束时再清一次。
func emptyDynamicRatioCache(t *testing.T) {
	t.Helper()

	channelstore.SetDynamicRatioRulesForTest(nil)
	t.Cleanup(func() { channelstore.SetDynamicRatioRulesForTest(nil) })
}

// seedDynamicRatioRule 以 map 行写入 default 分组下启用、倍率为 dynamicRatioStartupRatio 的一条规则。
func seedDynamicRatioRule(t *testing.T) {
	t.Helper()

	row := map[string]any{"group": "default", "enable": true, "ratio": dynamicRatioStartupRatio, "created_at": common.GetTimestamp(), "updated_at": common.GetTimestamp()}
	if err := dbstore.DB.Model(&channelstore.DynamicRatioRule{}).Create(row).Error; err != nil {
		t.Fatalf("写入动态倍率规则失败: %v", err)
	}
}

// cachedDynamicRatios 返回动态倍率缓存里各规则的倍率。
func cachedDynamicRatios() []float64 {
	cached := channelstore.GetDynamicRatioRulesFromCache()
	ratios := make([]float64, 0, len(cached))
	for _, rule := range cached {
		ratios = append(ratios, rule.Ratio)
	}
	return ratios
}

// assertLoadDynamicRatioCacheReturnsReadError 启动时加载动态倍率缓存：读取规则出错时，带着出错原因的错误
// 返回给启动流程，缓存保持为空；数据库恢复之后缓存里是库里启用的规则。
func assertLoadDynamicRatioCacheReturnsReadError(t *testing.T) {
	t.Helper()

	seedDynamicRatioRule(t)
	stop := failChannelCacheReads(t, "dynamic_ratio_rules")
	err := loadDynamicRatioCache()
	stop()
	if err == nil {
		t.Fatalf("读取规则出错时加载动态倍率缓存没有返回错误")
	}
	for _, text := range []string{"failed to init dynamic ratio cache", errChannelCacheReadFailed.Error()} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("读取规则出错时加载动态倍率缓存返回的错误 = %q, want 其中含有 %q", err.Error(), text)
		}
	}
	if !errors.Is(err, errChannelCacheReadFailed) {
		t.Errorf("读取规则出错时加载动态倍率缓存返回的错误 = %v, want 带着出错原因 %v", err, errChannelCacheReadFailed)
	}
	if ratios := cachedDynamicRatios(); len(ratios) != 0 {
		t.Errorf("读取规则出错时动态倍率缓存里的规则倍率 = %v, want 为空", ratios)
	}

	if err := loadDynamicRatioCache(); err != nil {
		t.Fatalf("数据库恢复之后加载动态倍率缓存出错: %v", err)
	}
	if ratios := cachedDynamicRatios(); len(ratios) != 1 || ratios[0] != dynamicRatioStartupRatio {
		t.Errorf("数据库恢复之后动态倍率缓存里的规则倍率 = %v, want [%v]", ratios, dynamicRatioStartupRatio)
	}
}

func TestLoadDynamicRatioCacheReturnsReadError(t *testing.T) {
	openAppTestDB(t, &channelstore.DynamicRatioRule{})
	emptyDynamicRatioCache(t)
	assertLoadDynamicRatioCacheReturnsReadError(t)
}
