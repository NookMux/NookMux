package channelstore_test

import (
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// bootChannelTestStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootChannelTestStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// channelRow 是搜索用例里的一个渠道；tag 为空时写入 NULL。
type channelRow struct {
	name    string
	key     string
	group   string
	models  string
	tag     string
	baseURL string
	typ     int
	status  int
}

// seedChannels 以 map 行写入渠道，返回名称到自增主键的映射。
func seedChannels(t *testing.T, rows []channelRow) map[string]int {
	t.Helper()
	ids := make(map[string]int, len(rows))
	for _, row := range rows {
		values := map[string]any{
			"type":         row.typ,
			"key":          row.key,
			"name":         row.name,
			"status":       row.status,
			"models":       row.models,
			"group":        row.group,
			"base_url":     row.baseURL,
			"created_time": time.Now().Unix(),
		}
		if row.tag != "" {
			values["tag"] = row.tag
		}
		if err := dbstore.DB.Model(&channelstore.Channel{}).Create(values).Error; err != nil {
			t.Fatalf("写入渠道 %s 失败: %v", row.name, err)
		}
		var matched []int
		if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: row.name}).Pluck("id", &matched).Error; err != nil {
			t.Fatalf("读回渠道 %s 的主键失败: %v", row.name, err)
		}
		if len(matched) != 1 {
			t.Fatalf("渠道 %s 的主键 = %v, want 恰好一个", row.name, matched)
		}
		ids[row.name] = matched[0]
	}
	return ids
}

// channelNames 按返回顺序取出渠道名称。
func channelNames(channels []*channelstore.Channel) []string {
	out := make([]string, 0, len(channels))
	for _, item := range channels {
		out = append(out, item.Name)
	}
	return out
}

// sortedTagStrings 取出标签并排序，供不保证顺序的标签列表比较。
func sortedTagStrings(tags []*string) []string {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		out = append(out, *tag)
	}
	sort.Strings(out)
	return out
}

// assertChannelNames 断言返回的渠道名称序列与期望一致。
func assertChannelNames(t *testing.T, got []string, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("渠道名称 = %q, want %q", got, want)
	}
}

// TestLiveChannelSearch 渠道搜索、标签聚合与按标签取渠道在各库上返回正确
// 结果：条件里的 key、group 列按主库方言引用，其余列直接写列名。
func TestLiveChannelSearch(t *testing.T) {
	bootChannelTestStore(t)

	const (
		alpha = "live-alpha"
		beta  = "live-beta"
		gamma = "live-gamma"
		delta = "live-delta"
		other = "other-name"
	)
	ids := seedChannels(t, []channelRow{
		{alpha, "sk-live-alpha", "default", "gpt-4", "prod", "https://alpha.example/v1", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{beta, "sk-live-beta", "vip", "gpt-4,claude", "prod", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{gamma, "sk-live-gamma", "中文分组", "claude", "cn", "https://gamma.example", constant.ChannelTypeAnthropic, common.ChannelStatusAutoDisabled},
		{delta, "sk-live-delta", "default,vip", "claude", "", "https://delta.example", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{other, "sk-live-other", "vip", "gpt-4", "prod", "", constant.ChannelTypeAnthropic, common.ChannelStatusEnabled},
	})

	// SearchChannels(keyword, group, model, idSort, idFilter, nameFilter, tagFilter, offset, limit)
	searchNames := func(t *testing.T, keyword, group, model string, idSort bool, idFilter int, nameFilter, tagFilter string) []string {
		t.Helper()
		channels, err := channelstore.SearchChannels(keyword, group, model, idSort, idFilter, nameFilter, tagFilter, 0, 100)
		if err != nil {
			t.Fatalf("SearchChannels 失败: %v", err)
		}
		return channelNames(channels)
	}

	t.Run("SearchChannels 按名称模糊匹配", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "live", "", "", true, 0, "", ""), []string{delta, gamma, beta, alpha})
	})
	t.Run("SearchChannels 按密钥精确匹配", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "sk-live-beta", "", "", true, 0, "", ""), []string{beta})
	})
	t.Run("SearchChannels 按上游地址模糊匹配", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "delta.example", "", "", true, 0, "", ""), []string{delta})
	})
	t.Run("SearchChannels 加模型过滤", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "live", "", "claude", true, 0, "", ""), []string{delta, gamma, beta})
	})
	t.Run("SearchChannels 加分组过滤", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "live", "vip", "", true, 0, "", ""), []string{delta, beta})
		assertChannelNames(t, searchNames(t, "live", "default", "", true, 0, "", ""), []string{delta, alpha})
		assertChannelNames(t, searchNames(t, "live", "中文分组", "", true, 0, "", ""), []string{gamma})
	})
	t.Run("SearchChannels 加标签与主键过滤", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "live", "", "", true, 0, "", "prod"), []string{beta, alpha})
		assertChannelNames(t, searchNames(t, "live", "", "", true, ids[gamma], "", ""), []string{gamma})
	})
	t.Run("SearchChannels 不带关键字", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "", "", "", true, 0, "", ""), []string{other, delta, gamma, beta, alpha})
	})
	t.Run("SearchChannels 按名称排序", func(t *testing.T) {
		assertChannelNames(t, searchNames(t, "", "", "", false, 0, "", ""), []string{alpha, beta, delta, gamma, other})
	})
	t.Run("SearchChannels 翻页", func(t *testing.T) {
		// 不带关键字、id 倒序、每页两条：other、delta | gamma、beta | alpha，之后为空
		for i, want := range [][]string{{other, delta}, {gamma, beta}, {alpha}, {}} {
			channels, err := channelstore.SearchChannels("", "", "", true, 0, "", "", 2*i, 2)
			if err != nil {
				t.Fatalf("SearchChannels（第 %d 页）失败: %v", i+1, err)
			}
			assertChannelNames(t, channelNames(channels), want)
		}
	})

	// SearchChannelsWithMeta(keyword, group, model, idSort, idFilter, nameFilter, tagFilter, statusFilter, typeFilter, offset, limit)
	t.Run("SearchChannelsWithMeta 聚合", func(t *testing.T) {
		_, total, typeCounts, err := channelstore.SearchChannelsWithMeta("live", "", "", true, 0, "", "", -1, -1, 0, 100)
		if err != nil {
			t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
		}
		if total != 4 {
			t.Errorf("total = %d, want 4", total)
		}
		if len(typeCounts) != 2 || typeCounts[int64(constant.ChannelTypeOpenAI)] != 3 || typeCounts[int64(constant.ChannelTypeAnthropic)] != 1 {
			t.Errorf("typeCounts = %v, want OpenAI=3、Anthropic=1", typeCounts)
		}
	})
	t.Run("SearchChannelsWithMeta 加状态与类型", func(t *testing.T) {
		items, total, typeCounts, err := channelstore.SearchChannelsWithMeta("live", "", "", true, 0, "", "", common.ChannelStatusEnabled, int(constant.ChannelTypeOpenAI), 0, 100)
		if err != nil {
			t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
		}
		assertChannelNames(t, channelNames(items), []string{delta, beta, alpha})
		if total != 3 {
			t.Errorf("total = %d, want 3", total)
		}
		// typeCounts 在类型过滤之前统计，只反映状态过滤：Anthropic 渠道已禁用。
		if len(typeCounts) != 1 || typeCounts[int64(constant.ChannelTypeOpenAI)] != 3 {
			t.Errorf("typeCounts = %v, want 仅 OpenAI=3", typeCounts)
		}

		// 启用状态下没有 Anthropic 渠道。
		items, total, _, err = channelstore.SearchChannelsWithMeta("live", "", "", true, 0, "", "", common.ChannelStatusEnabled, int(constant.ChannelTypeAnthropic), 0, 100)
		if err != nil {
			t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
		}
		assertChannelNames(t, channelNames(items), []string{})
		if total != 0 {
			t.Errorf("total = %d, want 0", total)
		}
	})
	t.Run("SearchChannelsWithMeta 加分组", func(t *testing.T) {
		items, total, typeCounts, err := channelstore.SearchChannelsWithMeta("live", "vip", "", true, 0, "", "", -1, -1, 0, 100)
		if err != nil {
			t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
		}
		assertChannelNames(t, channelNames(items), []string{delta, beta})
		if total != 2 {
			t.Errorf("total = %d, want 2", total)
		}
		if len(typeCounts) != 1 || typeCounts[int64(constant.ChannelTypeOpenAI)] != 2 {
			t.Errorf("typeCounts = %v, want 仅 OpenAI=2", typeCounts)
		}
	})

	// SearchTags(keyword, group, model, idSort, idFilter, nameFilter, tagFilter)
	searchTags := func(t *testing.T, keyword, group, tagFilter string) []string {
		t.Helper()
		tags, err := channelstore.SearchTags(keyword, group, "", true, 0, "", tagFilter)
		if err != nil {
			t.Fatalf("SearchTags 失败: %v", err)
		}
		return sortedTagStrings(tags)
	}
	t.Run("SearchTags", func(t *testing.T) {
		if got, want := searchTags(t, "live", "", ""), []string{"cn", "prod"}; !slices.Equal(got, want) {
			t.Errorf("标签 = %q, want %q", got, want)
		}
		if got, want := searchTags(t, "live", "vip", ""), []string{"prod"}; !slices.Equal(got, want) {
			t.Errorf("vip 分组的标签 = %q, want %q", got, want)
		}
		if got, want := searchTags(t, "live", "中文分组", ""), []string{"cn"}; !slices.Equal(got, want) {
			t.Errorf("中文分组的标签 = %q, want %q", got, want)
		}
		if got, want := searchTags(t, "", "default", ""), []string{"prod"}; !slices.Equal(got, want) {
			t.Errorf("default 分组的标签 = %q, want %q", got, want)
		}
	})

	byTagNames := func(t *testing.T, tag, group string) []string {
		t.Helper()
		channels, err := channelstore.GetChannelsByTagWithGroup(tag, group, false, false)
		if err != nil {
			t.Fatalf("GetChannelsByTagWithGroup 失败: %v", err)
		}
		names := channelNames(channels)
		sort.Strings(names)
		return names
	}
	t.Run("GetChannelsByTagWithGroup", func(t *testing.T) {
		if got, want := byTagNames(t, "prod", "vip"), []string{beta, other}; !slices.Equal(got, want) {
			t.Errorf("prod 标签下 vip 分组的渠道 = %q, want %q", got, want)
		}
		if got, want := byTagNames(t, "prod", "default"), []string{alpha}; !slices.Equal(got, want) {
			t.Errorf("prod 标签下 default 分组的渠道 = %q, want %q", got, want)
		}
		if got, want := byTagNames(t, "cn", ""), []string{gamma}; !slices.Equal(got, want) {
			t.Errorf("cn 标签的渠道 = %q, want %q", got, want)
		}
	})

	t.Run("GetPaginatedChannelTags", func(t *testing.T) {
		tags, err := channelstore.ListChannelTags("", -1, -1, 0, 10)
		if err != nil {
			t.Fatalf("ListChannelTags 失败: %v", err)
		}
		if got, want := sortedTagStrings(tags), []string{"cn", "prod"}; !slices.Equal(got, want) {
			t.Errorf("标签 = %q, want %q", got, want)
		}
	})
}

// TestLiveChannelSearchPagination 渠道搜索的分页在 SQL 层完成：各页首尾相接、
// 不重叠也不遗漏，超出范围的一页为空，总数不随页码变化。
func TestLiveChannelSearchPagination(t *testing.T) {
	bootChannelTestStore(t)

	const (
		alpha = "page-alpha"
		beta  = "page-beta"
		gamma = "page-gamma"
		delta = "page-delta"
		other = "other-name"
	)
	seedChannels(t, []channelRow{
		{alpha, "sk-page-alpha", "default", "gpt-4", "", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{beta, "sk-page-beta", "vip", "gpt-4", "", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{gamma, "sk-page-gamma", "default", "gpt-4", "", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{delta, "sk-page-delta", "vip", "gpt-4", "", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{other, "sk-page-other", "vip", "gpt-4", "", "", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
	})

	// 不带关键字、id 倒序：other、delta、gamma、beta、alpha，每页两条。
	for i, want := range [][]string{{other, delta}, {gamma, beta}, {alpha}, {}} {
		channels, err := channelstore.SearchChannels("", "", "", true, 0, "", "", 2*i, 2)
		if err != nil {
			t.Fatalf("SearchChannels（第 %d 页）失败: %v", i+1, err)
		}
		assertChannelNames(t, channelNames(channels), want)
	}

	// 关键字 page- 命中四个渠道，id 倒序为 delta、gamma、beta、alpha；第二页两条。
	items, total, _, err := channelstore.SearchChannelsWithMeta("page-", "", "", true, 0, "", "", -1, -1, 1, 2)
	if err != nil {
		t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
	}
	assertChannelNames(t, channelNames(items), []string{gamma, beta})
	if total != 4 {
		t.Fatalf("total = %d, want 4", total)
	}
}
