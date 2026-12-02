package channelstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/require"
)

// TestLiveInitDynamicRatioCacheReturnsLoadError 清空当前库并走生产启动路径建表，在真实数据库上复验
// 动态倍率缓存的加载：缓存里只有启用的规则；读库出错时返回带着出错原因的错误，缓存保持不变；数据库
// 恢复之后加载换上库里的新倍率。
func TestLiveInitDynamicRatioCacheReturnsLoadError(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	channelstore.SetDynamicRatioRulesForTest(nil)
	t.Cleanup(func() { channelstore.SetDynamicRatioRulesForTest(nil) })

	// liveEnabledRatio、liveUpdatedRatio 是 default 分组启用规则的倍率，先后取这两个值；liveDisabledRatio
	// 是同一条用例里停用规则的倍率。
	const liveEnabledRatio, liveUpdatedRatio, liveDisabledRatio = 1.5, 3, 2
	now := common.GetTimestamp()
	for i, row := range []map[string]any{
		{"group": "default", "enable": true, "ratio": liveEnabledRatio, "created_at": now, "updated_at": now},
		{"group": "vip", "enable": false, "ratio": liveDisabledRatio, "created_at": now, "updated_at": now},
	} {
		require.NoError(t, dbstore.DB.Model(&channelstore.DynamicRatioRule{}).Create(row).Error, "写入第 %d 条规则", i+1)
	}

	require.NoError(t, channelstore.InitDynamicRatioCache(), "首次加载动态倍率缓存")
	assertLiveDynamicRatioCache(t, "首次加载", liveEnabledRatio)

	require.NoError(t, dbstore.DB.Model(&channelstore.DynamicRatioRule{}).Where("enable = ?", true).
		Update("ratio", liveUpdatedRatio).Error, "更新启用规则的倍率")
	stop := testsupport.FailReads(t, testsupport.TableOf("dynamic_ratio_rules"))
	err := channelstore.InitDynamicRatioCache()
	stop()
	require.ErrorIs(t, err, testsupport.FaultError, "读库出错时 InitDynamicRatioCache 必须返回带着出错原因的错误")
	assertLiveDynamicRatioCache(t, "读库出错时", liveEnabledRatio)

	require.NoError(t, channelstore.InitDynamicRatioCache(), "数据库恢复后加载动态倍率缓存")
	assertLiveDynamicRatioCache(t, "数据库恢复之后", liveUpdatedRatio)
}

// assertLiveDynamicRatioCache 断言动态倍率缓存里只有一条规则，倍率为 want。
func assertLiveDynamicRatioCache(t *testing.T, scene string, want float64) {
	t.Helper()

	cached := channelstore.GetDynamicRatioRulesFromCache()
	if len(cached) != 1 || cached[0].Ratio != want {
		t.Errorf("%s时缓存里的规则 = %+v, want 只有一条倍率为 %v 的规则", scene, cached, want)
	}
}
