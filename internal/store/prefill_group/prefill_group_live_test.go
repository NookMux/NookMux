package prefillgroupstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	prefillgroupstore "github.com/NookMux/NookMux/internal/store/prefill_group"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// itemsOf 把组的 items 列读成字符串集合。
func itemsOf(t *testing.T, items prefillgroupstore.JSONValue) []string {
	t.Helper()

	var names []string
	if err := jsonx.Unmarshal(items, &names); err != nil {
		t.Fatalf("解析组的 items %s 失败: %v", items, err)
	}
	return names
}

// TestLivePrefillGroupQueries 预填充分组在真实数据库上的读写：新建的组带创建与更新时间，按主键
// 取回时各列与写入的一致（items 以 JSON 文本保存），名称重复检查排除组自身，整行保存后零值
// 同样落库，按类型过滤的列表只含该类型，删除后按主键取不到。
func TestLivePrefillGroupQueries(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	before := common.GetTimestamp()
	group := &prefillgroupstore.PrefillGroup{
		Name:        "模型组",
		Type:        "model",
		Items:       prefillgroupstore.JSONValue(`["gpt-4o", "gpt-4.1"]`),
		Description: "常用模型",
	}
	require.NoError(t, group.Insert())
	require.Positive(t, group.Id)
	assert.GreaterOrEqual(t, group.CreatedTime, before)
	assert.Equal(t, group.CreatedTime, group.UpdatedTime)

	// 按主键取回：各列与写入的一致。
	found, err := prefillgroupstore.GetPrefillGroupByID(group.Id)
	require.NoError(t, err)
	assert.Equal(t, group.Name, found.Name)
	assert.Equal(t, group.Type, found.Type)
	assert.Equal(t, group.Description, found.Description)
	assert.ElementsMatch(t, []string{"gpt-4o", "gpt-4.1"}, itemsOf(t, found.Items))
	assert.Equal(t, group.CreatedTime, found.CreatedTime)

	// 不存在的主键取不到组。
	_, err = prefillgroupstore.GetPrefillGroupByID(group.Id + 1000)
	require.ErrorIs(t, err, dbstore.ErrNotFound)

	// 名称重复检查：同名的新组重复，组自己改名时不算重复。
	duplicated, err := prefillgroupstore.IsPrefillGroupNameDuplicated(0, group.Name)
	require.NoError(t, err)
	assert.True(t, duplicated)
	duplicated, err = prefillgroupstore.IsPrefillGroupNameDuplicated(group.Id, group.Name)
	require.NoError(t, err)
	assert.False(t, duplicated)

	// 整行保存：零值同样落库。
	group.Description = ""
	group.Items = prefillgroupstore.JSONValue(`["claude-sonnet-4"]`)
	require.NoError(t, group.Update())
	found, err = prefillgroupstore.GetPrefillGroupByID(group.Id)
	require.NoError(t, err)
	assert.Empty(t, found.Description)
	assert.ElementsMatch(t, []string{"claude-sonnet-4"}, itemsOf(t, found.Items))
	assert.Equal(t, group.CreatedTime, found.CreatedTime)
	assert.Equal(t, group.UpdatedTime, found.UpdatedTime)

	// 列表：不带类型返回全部组，带类型只返回该类型的组。
	other := &prefillgroupstore.PrefillGroup{Name: "标签组", Type: "tag", Items: prefillgroupstore.JSONValue(`["热门"]`)}
	require.NoError(t, other.Insert())
	groups, err := prefillgroupstore.GetAllPrefillGroups("")
	require.NoError(t, err)
	require.Len(t, groups, 2)
	names := make([]string, 0, len(groups))
	for _, item := range groups {
		names = append(names, item.Name)
	}
	assert.ElementsMatch(t, []string{"模型组", "标签组"}, names)
	groups, err = prefillgroupstore.GetAllPrefillGroups("model")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, group.Id, groups[0].Id)
	assert.ElementsMatch(t, []string{"claude-sonnet-4"}, itemsOf(t, groups[0].Items))

	// 删除之后按主键取不到，列表里也不再出现。
	require.NoError(t, prefillgroupstore.DeletePrefillGroupByID(group.Id))
	_, err = prefillgroupstore.GetPrefillGroupByID(group.Id)
	require.ErrorIs(t, err, dbstore.ErrNotFound)
	groups, err = prefillgroupstore.GetAllPrefillGroups("")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, other.Id, groups[0].Id)
}
