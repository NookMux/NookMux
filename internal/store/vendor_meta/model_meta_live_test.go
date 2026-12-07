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
	"gorm.io/gorm/clause"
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
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil {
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

// TestLiveVendorMetaQueries 模型与供应商的仓储读写在真实数据库上的行为：按主键、按名称取出时各列
// 与写入的一致，没有这一行（含已软删除）时返回 dbstore.ErrNotFound；只更新状态时其余列不变；
// 整行保存后零值同样落库；可同步的模型、启用的模型、按主键集合取出的供应商与总数各自按条件
// 返回，空名单不触库；搜索的关键字按字面匹配。
func TestLiveVendorMetaQueries(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	alpha := seedVendor(t, "alpha-vendor")
	beta := seedVendor(t, "beta%vendor")
	enabled := seedModelRow(t, "enabled-model", map[string]any{"vendor_id": alpha, "icon": "icon-enabled", "tags": "chat"})
	manual := seedModelRow(t, "manual-model", map[string]any{"vendor_id": beta, "status": 2, "sync_official": 0})
	percent := seedModelRow(t, "percent%model", map[string]any{"vendor_id": alpha})

	// 按主键、按名称取出：各列与写入的一致。
	model, err := vendormetastore.GetModelByID(enabled)
	require.NoError(t, err)
	assert.Equal(t, "enabled-model", model.ModelName)
	assert.Equal(t, alpha, model.VendorID)
	assert.Equal(t, "icon-enabled", model.Icon)
	assert.Equal(t, "chat", model.Tags)
	assert.Equal(t, 1, model.Status)
	assert.Equal(t, 1, model.SyncOfficial)
	model, err = vendormetastore.GetModelByName("manual-model")
	require.NoError(t, err)
	assert.Equal(t, manual, model.Id)
	assert.Equal(t, 2, model.Status)
	assert.Equal(t, 0, model.SyncOfficial)

	// 不存在的主键与名称。
	_, err = vendormetastore.GetModelByID(percent + 1000)
	require.ErrorIs(t, err, dbstore.ErrNotFound)
	_, err = vendormetastore.GetModelByName("absent-model")
	require.ErrorIs(t, err, dbstore.ErrNotFound)

	// 只更新状态：其余列不变。
	require.NoError(t, vendormetastore.UpdateModelStatus(manual, 0))
	model, err = vendormetastore.GetModelByID(manual)
	require.NoError(t, err)
	assert.Equal(t, 0, model.Status)
	assert.Equal(t, 0, model.SyncOfficial)
	assert.Equal(t, beta, model.VendorID)

	// 整行更新：零值同样落库，创建时间保持不变。
	model, err = vendormetastore.GetModelByID(enabled)
	require.NoError(t, err)
	createdTime := model.CreatedTime
	model.Icon = ""
	model.Tags = "vision,chat"
	model.Status = 0
	model.SyncOfficial = 0
	require.NoError(t, model.Update())
	saved, err := vendormetastore.GetModelByID(enabled)
	require.NoError(t, err)
	assert.Empty(t, saved.Icon)
	assert.Equal(t, "vision,chat", saved.Tags)
	assert.Equal(t, 0, saved.Status)
	assert.Equal(t, 0, saved.SyncOfficial)
	assert.Equal(t, alpha, saved.VendorID)
	assert.Equal(t, createdTime, saved.CreatedTime)

	// 可同步的模型：名单里只有仍开启官方同步的模型返回。
	syncable, err := vendormetastore.GetSyncableModelsByNames([]string{"enabled-model", "manual-model", "percent%model", "absent-model"})
	require.NoError(t, err)
	require.Len(t, syncable, 1)
	assert.Equal(t, percent, syncable[0].Id)

	// 启用的模型。
	enabledModels, err := vendormetastore.ListEnabledModels()
	require.NoError(t, err)
	require.Len(t, enabledModels, 1)
	assert.Equal(t, percent, enabledModels[0].Id)

	// 总数。
	total, err := vendormetastore.CountAllModels()
	require.NoError(t, err)
	assert.Equal(t, int64(3), total)
	total, err = vendormetastore.CountAllVendors()
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)

	// 供应商：按名称、按主键集合。
	vendor, err := vendormetastore.GetVendorByName("beta%vendor")
	require.NoError(t, err)
	assert.Equal(t, beta, vendor.Id)
	_, err = vendormetastore.GetVendorByName("betaXvendor")
	require.ErrorIs(t, err, dbstore.ErrNotFound)
	vendors, err := vendormetastore.GetVendorsByIDs([]int{alpha, beta, beta + 1000})
	require.NoError(t, err)
	names := make([]string, 0, len(vendors))
	for _, item := range vendors {
		names = append(names, item.Name)
	}
	assert.ElementsMatch(t, []string{"alpha-vendor", "beta%vendor"}, names)

	// 搜索的关键字按字面匹配：% 不是通配符。
	models, total, err := vendormetastore.SearchModels("%", "", 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"percent%model"}, modelNamesOf(models))
	assert.Equal(t, int64(1), total)
	vendorRows, total, err := vendormetastore.SearchVendors("%", 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"beta%vendor"}, vendorNamesOf(vendorRows))
	assert.Equal(t, int64(1), total)
	models, total, err = vendormetastore.SearchModels("", "%", 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"manual-model"}, modelNamesOf(models))
	assert.Equal(t, int64(1), total)

	// 软删除之后取不到，总数随之减少。
	require.NoError(t, (&vendormetastore.Model{Id: percent}).Delete())
	_, err = vendormetastore.GetModelByName("percent%model")
	require.ErrorIs(t, err, dbstore.ErrNotFound)
	total, err = vendormetastore.CountAllModels()
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)

	// 名单为空时不触库。
	sqlDB, err := dbstore.DB.SQLDB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	vendors, err = vendormetastore.GetVendorsByIDs(nil)
	require.NoError(t, err)
	assert.Empty(t, vendors)
	syncable, err = vendormetastore.GetSyncableModelsByNames(nil)
	require.NoError(t, err)
	assert.Empty(t, syncable)
}
