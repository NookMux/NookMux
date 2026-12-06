package vendormetastore_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	prefillgroupstore "github.com/NookMux/NookMux/internal/store/prefill_group"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// setupModelMetaQueryTestDB 用内存 SQLite 建出模型、供应商、渠道与能力表，测试结束后复原 dbstore.DB。
func setupModelMetaQueryTestDB(t *testing.T) *dbstore.Handle {
	t.Helper()

	oldDB := dbstore.DB
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	if err := db.AutoMigrate(&vendormetastore.Model{}, &vendormetastore.Vendor{}, &channelstore.Channel{}, &channelstore.Ability{}); err != nil {
		t.Fatalf("建模型、供应商、渠道与能力表失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB = handle
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
	})
	return handle
}

// seedModelRow 以 map 行写入一个模型（启用的官方同步模型），overrides 覆盖同名列，返回主键。
func seedModelRow(t *testing.T, modelName string, overrides map[string]any) int {
	t.Helper()

	now := common.GetTimestamp()
	row := map[string]any{
		"model_name":    modelName,
		"status":        1,
		"sync_official": 1,
		"created_time":  now,
		"updated_time":  now,
	}
	for column, value := range overrides {
		row[column] = value
	}
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Create(row).Error; err != nil {
		t.Fatalf("写入模型 %s 失败: %v", modelName, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: modelName}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回模型 %s 的主键失败: %v", modelName, err)
	}
	require.Len(t, ids, 1, "模型 %s 的主键", modelName)
	return ids[0]
}

// modelNamesOf 返回 models 的模型名。
func modelNamesOf(models []*vendormetastore.Model) []string {
	names := make([]string, 0, len(models))
	for _, model := range models {
		names = append(names, model.ModelName)
	}
	return names
}

// vendorNamesOf 返回 vendors 的供应商名。
func vendorNamesOf(vendors []*vendormetastore.Vendor) []string {
	names := make([]string, 0, len(vendors))
	for _, vendor := range vendors {
		names = append(names, vendor.Name)
	}
	return names
}

// countReadsOf 记录 handle 上对 table 的读取语句条数（Find、First 等查询与 Scan），
// 返回读取当前条数的函数，测试结束后撤销记录。
func countReadsOf(t *testing.T, handle *dbstore.Handle, table string) func() int {
	t.Helper()

	var count int
	const callback = "test:count_reads"
	countRead := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			count++
		}
	}
	if err := handle.Callback().Query().After("gorm:query").Register(callback, countRead); err != nil {
		t.Fatalf("注册查询记录回调失败: %v", err)
	}
	if err := handle.Callback().Row().After("gorm:row").Register(callback, countRead); err != nil {
		t.Fatalf("注册行查询记录回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Query().Remove(callback); err != nil {
			t.Errorf("撤销查询记录回调失败: %v", err)
		}
		if err := handle.Callback().Row().Remove(callback); err != nil {
			t.Errorf("撤销行查询记录回调失败: %v", err)
		}
	})
	return func() int { return count }
}

// TestSearchModelsMatchesKeywordLiterally 模型搜索的关键字按字面匹配：关键字里的 %、_ 与 !
// 只匹配含有这个字面子串的模型；总数与返回的条目一致。
func TestSearchModelsMatchesKeywordLiterally(t *testing.T) {
	setupModelMetaQueryTestDB(t)
	seedModelRow(t, "plain-model", nil)
	seedModelRow(t, "percent%model", nil)
	seedModelRow(t, "under_score", nil)
	seedModelRow(t, "underXscore", nil)
	seedModelRow(t, "bang!model", nil)
	seedModelRow(t, "tagged", map[string]any{"tags": "vision,100%_good"})

	for _, tc := range []struct {
		keyword string
		want    []string
	}{
		{keyword: "model", want: []string{"plain-model", "percent%model", "bang!model"}},
		{keyword: "%", want: []string{"percent%model", "tagged"}},
		{keyword: "_", want: []string{"under_score", "tagged"}},
		{keyword: "!", want: []string{"bang!model"}},
		{keyword: "100%_good", want: []string{"tagged"}},
		{keyword: "under_score", want: []string{"under_score"}},
		{keyword: "nothing-matches", want: nil},
	} {
		models, total, err := vendormetastore.SearchModels(tc.keyword, "", 0, 100)
		require.NoError(t, err)
		assert.ElementsMatch(t, tc.want, modelNamesOf(models), "关键字 %q 命中的模型", tc.keyword)
		assert.Equal(t, int64(len(tc.want)), total, "关键字 %q 命中的总数", tc.keyword)
	}

	// 关键字为空时返回全部模型。
	models, total, err := vendormetastore.SearchModels("", "", 0, 100)
	require.NoError(t, err)
	assert.Len(t, models, 6)
	assert.Equal(t, int64(6), total)
}

// TestSearchModelsFiltersVendorByNameLiterally 供应商过滤条件不是数字时按供应商名称做字面
// 包含匹配，只返回名称含该子串的供应商名下的模型；是数字时按供应商主键过滤。
func TestSearchModelsFiltersVendorByNameLiterally(t *testing.T) {
	setupModelMetaQueryTestDB(t)
	percentID, crossID := seedVendor(t, "v%1"), seedVendor(t, "vX1")
	seedModelRow(t, "percent-model", map[string]any{"vendor_id": percentID})
	seedModelRow(t, "cross-model", map[string]any{"vendor_id": crossID})

	models, total, err := vendormetastore.SearchModels("", "%", 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"percent-model"}, modelNamesOf(models))
	assert.Equal(t, int64(1), total)

	models, total, err = vendormetastore.SearchModels("", "X", 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"cross-model"}, modelNamesOf(models))
	assert.Equal(t, int64(1), total)

	models, total, err = vendormetastore.SearchModels("", strconv.Itoa(crossID), 0, 100)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"cross-model"}, modelNamesOf(models))
	assert.Equal(t, int64(1), total)
}

// TestSearchVendorsMatchesKeywordLiterally 供应商搜索的关键字按字面匹配。
func TestSearchVendorsMatchesKeywordLiterally(t *testing.T) {
	setupModelMetaQueryTestDB(t)
	seedVendor(t, "alpha")
	seedVendor(t, "beta%gamma")
	seedVendor(t, "betaXgamma")
	seedVendor(t, "beta_gamma")

	for _, tc := range []struct {
		keyword string
		want    []string
	}{
		{keyword: "beta", want: []string{"beta%gamma", "betaXgamma", "beta_gamma"}},
		{keyword: "%", want: []string{"beta%gamma"}},
		{keyword: "_", want: []string{"beta_gamma"}},
		{keyword: "alpha", want: []string{"alpha"}},
	} {
		vendors, total, err := vendormetastore.SearchVendors(tc.keyword, 0, 100)
		require.NoError(t, err)
		assert.ElementsMatch(t, tc.want, vendorNamesOf(vendors), "关键字 %q 命中的供应商", tc.keyword)
		assert.Equal(t, int64(len(tc.want)), total, "关键字 %q 命中的总数", tc.keyword)
	}
}

// seedVendor 写入一个供应商，返回它的主键。
func seedVendor(t *testing.T, name string) int {
	t.Helper()

	vendor := &vendormetastore.Vendor{Name: name, Description: "供应商 " + name}
	require.NoError(t, vendor.Insert())
	return vendor.Id
}

// TestGetBoundChannelsByModelsMapQueriesInChunks 模型名超过 dbstore.MaxInListItems 时分成多条语句
// 查询，各块的结果合并，落在不同块里的模型都能取到绑定的渠道。
func TestGetBoundChannelsByModelsMapQueriesInChunks(t *testing.T) {
	handle := setupModelMetaQueryTestDB(t)
	alpha := seedBoundChannel(t, "alpha", 1)
	const count = 2*dbstore.MaxInListItems + 1
	names := make([]string, 0, count)
	for i := 0; i < count; i++ {
		names = append(names, "model-"+strconv.Itoa(i))
	}
	// 三个块各有一个模型绑定了渠道。
	for _, index := range []int{0, dbstore.MaxInListItems, count - 1} {
		seedBoundAbility(t, alpha, "default", names[index], true)
	}
	reads := countReadsOf(t, handle, "channels")

	channelsByModel, err := vendormetastore.GetBoundChannelsByModelsMap(names)

	require.NoError(t, err)
	assert.Equal(t, 3, reads(), "超过一块的模型名应分成三条语句查询")
	assert.Len(t, channelsByModel, 3)
	for _, index := range []int{0, dbstore.MaxInListItems, count - 1} {
		assert.Equal(t, []vendormetastore.BoundChannel{{Name: "alpha", Type: 1}}, channelsByModel[names[index]], "模型 %s 绑定的渠道", names[index])
	}
}

// TestGetVendorsByIDsQueriesInChunks 主键超过 dbstore.MaxInListItems 时分成多条语句查询，
// 各块的结果合并。
func TestGetVendorsByIDsQueriesInChunks(t *testing.T) {
	handle := setupModelMetaQueryTestDB(t)
	const count = 2*dbstore.MaxInListItems + 1
	vendors := make([]vendormetastore.Vendor, 0, count)
	ids := make([]int, 0, count)
	for i := 0; i < count; i++ {
		vendors = append(vendors, vendormetastore.Vendor{Name: "vendor-" + strconv.Itoa(i)})
		ids = append(ids, i+1)
	}
	require.NoError(t, handle.InsertBatches(&vendors))
	reads := countReadsOf(t, handle, "vendors")

	found, err := vendormetastore.GetVendorsByIDs(ids)

	require.NoError(t, err)
	assert.Equal(t, 3, reads(), "超过一块的主键应分成三条语句查询")
	assert.Len(t, found, count)

	// 主键列表为空时不触库。
	sqlDB, err := handle.SQLDB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	found, err = vendormetastore.GetVendorsByIDs(nil)
	require.NoError(t, err)
	assert.Empty(t, found)
	assert.Equal(t, 3, reads())
}

// TestGetSyncableModelsByNamesQueriesInChunks 模型名超过 dbstore.MaxInListItems 时分成多条语句
// 查询，各块的结果合并；关闭了官方同步的模型与不在名单里的模型名都不返回，重复的名称只返回一次。
func TestGetSyncableModelsByNamesQueriesInChunks(t *testing.T) {
	handle := setupModelMetaQueryTestDB(t)
	const count = 2*dbstore.MaxInListItems + 1
	models := make([]vendormetastore.Model, 0, count)
	names := make([]string, 0, count+1)
	for i := 0; i < count; i++ {
		name := "sync-" + strconv.Itoa(i)
		models = append(models, vendormetastore.Model{ModelName: name})
		names = append(names, name)
	}
	names = append(names, "absent", names[0])
	require.NoError(t, handle.InsertBatches(&models))
	// 每一块里都有一个模型关闭了官方同步。
	var closed []string
	for _, index := range []int{0, dbstore.MaxInListItems, count - 1} {
		closed = append(closed, models[index].ModelName)
	}
	require.NoError(t, handle.Model(&vendormetastore.Model{}).Where("? IN ?", clause.Column{Name: "model_name"}, closed).Update("sync_official", 0).Error)
	reads := countReadsOf(t, handle, "models")

	found, err := vendormetastore.GetSyncableModelsByNames(names)

	require.NoError(t, err)
	assert.Equal(t, 3, reads(), "超过一块的模型名应分成三条语句查询")
	require.Len(t, found, count-3)
	seen := make(map[string]int, len(found))
	for _, model := range found {
		assert.NotContains(t, closed, model.ModelName)
		assert.Equal(t, 1, model.SyncOfficial)
		seen[model.ModelName]++
	}
	for name, n := range seen {
		assert.Equal(t, 1, n, "模型 %s 只应返回一次", name)
	}
}

// TestDeleteByIDKeepsRowsWhenIDIsZero 按主键删除模型、供应商与预填充分组：主键为 0 时语句带主键条件 0，不删除任何
// 行也不报错；主键非 0 时软删除该行。
func TestDeleteByIDKeepsRowsWhenIDIsZero(t *testing.T) {
	handle := setupModelMetaQueryTestDB(t)
	require.NoError(t, handle.AutoMigrate(&prefillgroupstore.PrefillGroup{}))

	modelID := seedModelRow(t, "m-delete", nil)
	vendor := &vendormetastore.Vendor{Name: "v-delete"}
	require.NoError(t, dbstore.DB.Create(vendor).Error)
	require.NoError(t, dbstore.DB.Model(&prefillgroupstore.PrefillGroup{}).Create(map[string]any{
		"name": "g-delete", "type": "t", "items": "[]",
	}).Error)
	var groupID int
	require.NoError(t, dbstore.DB.Model(&prefillgroupstore.PrefillGroup{}).Select("id").Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: "g-delete"}).Scan(&groupID).Error)

	require.NoError(t, (&vendormetastore.Model{Id: 0}).Delete())
	require.NoError(t, (&vendormetastore.Vendor{Id: 0}).Delete())
	require.NoError(t, prefillgroupstore.DeletePrefillGroupByID(0))
	assert.Equal(t, int64(1), countRows(t, &vendormetastore.Model{}))
	assert.Equal(t, int64(1), countRows(t, &vendormetastore.Vendor{}))
	assert.Equal(t, int64(1), countRows(t, &prefillgroupstore.PrefillGroup{}))

	require.NoError(t, (&vendormetastore.Model{Id: modelID}).Delete())
	require.NoError(t, (&vendormetastore.Vendor{Id: vendor.Id}).Delete())
	require.NoError(t, prefillgroupstore.DeletePrefillGroupByID(groupID))
	assert.Equal(t, int64(0), countRows(t, &vendormetastore.Model{}))
	assert.Equal(t, int64(0), countRows(t, &vendormetastore.Vendor{}))
	assert.Equal(t, int64(0), countRows(t, &prefillgroupstore.PrefillGroup{}))
}

// countRows 数出 model 还没有被软删除的行数。
func countRows(t *testing.T, model any) int64 {
	t.Helper()
	var count int64
	require.NoError(t, dbstore.DB.Model(model).Count(&count).Error)
	return count
}
