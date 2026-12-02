package vendormetastore_test

import (
	"sort"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// boundChannel 是一个启用的渠道：名称与类型。以 map 行写入，返回渠道主键。
func seedBoundChannel(t *testing.T, name string, channelType int) int {
	t.Helper()

	channelValues := map[string]any{
		"type":         channelType,
		"key":          "sk-" + name,
		"name":         name,
		"status":       1,
		"models":       "placeholder",
		"group":        "default",
		"priority":     0,
		"weight":       0,
		"base_url":     "http://127.0.0.1:1",
		"created_time": int64(1_793_160_000),
	}
	result := dbstore.DB.Model(&channelstore.Channel{}).Create(channelValues)
	if result.Error != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, result.Error)
	}
	// map 行不带主键：按名称读回自增主键。
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", name, err)
	}
	require.Len(t, ids, 1, "渠道 %s 的主键", name)
	return ids[0]
}

// seedBoundAbility 以 map 行写入一条能力：渠道 channelId 在分组 group 下提供模型 model，
// enabled 为 false 时能力停用。
func seedBoundAbility(t *testing.T, channelId int, group, model string, enabled bool) {
	t.Helper()

	abilityValues := map[string]any{
		"group":      group,
		"model":      model,
		"channel_id": channelId,
		"enabled":    enabled,
		"priority":   0,
		"weight":     0,
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(abilityValues).Error; err != nil {
		t.Fatalf("写入渠道 %d 在分组 %s 下模型 %s 的能力失败: %v", channelId, group, model, err)
	}
}

// TestLiveGetBoundChannelsByModelsMap 按模型名取绑定的渠道：每个模型对应用启用的能力所在
// 的渠道，同一渠道在同一模型下去重，能力被停用的渠道与不在查询列表里的模型都不出现。
// abilities.model 的 model 是达梦的保留字，列名由各方言引用。
func TestLiveGetBoundChannelsByModelsMap(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	// gpt-4：alpha 在两个分组下各有一条启用的能力（去重后一个渠道），beta 一条，gamma 的
	// 能力停用。claude：只有 beta，alpha 的能力停用。nobody：没有任何能力。不在查询
	// 列表里的模型不返回。
	alpha := seedBoundChannel(t, "alpha", 1)
	beta := seedBoundChannel(t, "beta", 14)
	gamma := seedBoundChannel(t, "gamma", 3)
	delta := seedBoundChannel(t, "delta", 24)
	seedBoundAbility(t, alpha, "default", "gpt-4", true)
	seedBoundAbility(t, alpha, "vip", "gpt-4", true)
	seedBoundAbility(t, alpha, "default", "claude", false)
	seedBoundAbility(t, beta, "default", "gpt-4", true)
	seedBoundAbility(t, beta, "default", "claude", true)
	seedBoundAbility(t, gamma, "default", "gpt-4", false)
	seedBoundAbility(t, delta, "default", "unqueried", true)

	channelsByModel, err := vendormetastore.GetBoundChannelsByModelsMap([]string{"gpt-4", "claude", "nobody"})
	require.NoError(t, err)
	assert.Len(t, channelsByModel, 2, "只有存在启用能力的模型才有条目")

	want := map[string][]vendormetastore.BoundChannel{
		"gpt-4":  {{Name: "alpha", Type: 1}, {Name: "beta", Type: 14}},
		"claude": {{Name: "beta", Type: 14}},
	}
	for model, wantChannels := range want {
		got := channelsByModel[model]
		sort.Slice(got, func(i, j int) bool { return got[i].Name < got[j].Name })
		assert.Equal(t, wantChannels, got, "模型 %s 绑定的渠道", model)
	}

	// 关闭连接池后查询空列表仍返回空结果：没有可查的模型时不触库。
	sqlDB, err := dbstore.DB.SQLDB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	empty, err := vendormetastore.GetBoundChannelsByModelsMap(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}
