package channelstore_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// tagValues 取出标签列表里的标签名。
func tagValues(tags []*string) []string {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		out = append(out, *tag)
	}
	return out
}

// listTags 读取渠道列表的一页标签并返回标签名，过滤条件的口径同 channelstore.ListChannelTags。
func listTags(t *testing.T, group string, statusFilter, typeFilter, offset, limit int) []string {
	t.Helper()

	tags, err := channelstore.ListChannelTags(group, statusFilter, typeFilter, offset, limit)
	if err != nil {
		t.Fatalf("ListChannelTags(%q, %d, %d, %d, %d) 失败: %v", group, statusFilter, typeFilter, offset, limit, err)
	}
	return tagValues(tags)
}

// countTags 返回渠道列表里不同标签的个数，过滤条件的口径同 channelstore.CountChannelTags。
func countTags(t *testing.T, group string, statusFilter, typeFilter int) int64 {
	t.Helper()

	total, err := channelstore.CountChannelTags(group, statusFilter, typeFilter)
	if err != nil {
		t.Fatalf("CountChannelTags(%q, %d, %d) 失败: %v", group, statusFilter, typeFilter, err)
	}
	return total
}

// countChannels 返回渠道列表里满足过滤条件的渠道总数，口径同 channelstore.CountChannels。
func countChannels(t *testing.T, group string, statusFilter, typeFilter int) int64 {
	t.Helper()

	total, err := channelstore.CountChannels(group, statusFilter, typeFilter)
	if err != nil {
		t.Fatalf("CountChannels(%q, %d, %d) 失败: %v", group, statusFilter, typeFilter, err)
	}
	return total
}

// listChannelNames 读取渠道列表的一页渠道并按返回顺序取出名称，口径同 channelstore.ListChannels。
func listChannelNames(t *testing.T, group string, statusFilter, typeFilter, offset, limit int, idSort bool) []string {
	t.Helper()

	channels, err := channelstore.ListChannels(group, statusFilter, typeFilter, offset, limit, idSort)
	if err != nil {
		t.Fatalf("ListChannels(%q, %d, %d, %d, %d, %v) 失败: %v", group, statusFilter, typeFilter, offset, limit, idSort, err)
	}
	if channels == nil {
		t.Errorf("ListChannels 返回了 nil 切片, want 空切片")
	}
	return channelNames(channels)
}

// typeCountsOf 返回渠道列表里各类型的渠道数，口径同 channelstore.ChannelTypeCounts。
func typeCountsOf(t *testing.T, group string, statusFilter int) map[int64]int64 {
	t.Helper()

	counts, err := channelstore.ChannelTypeCounts(group, statusFilter)
	if err != nil {
		t.Fatalf("ChannelTypeCounts(%q, %d) 失败: %v", group, statusFilter, err)
	}
	if counts == nil {
		t.Errorf("ChannelTypeCounts(%q, %d) 返回了 nil 映射, want 空映射", group, statusFilter)
	}
	return counts
}

// requireTypeCounts 断言 label 这一次类型统计的结果等于 want。
func requireTypeCounts(t *testing.T, label string, got, want map[int64]int64) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: 类型统计 = %v, want %v", label, got, want)
	}
}

// rankChannel 把渠道 channelID 的优先级与权重改成 priority 与 weight。
func rankChannel(t *testing.T, channelID int, priority, weight int) {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).
		Updates(map[string]any{"priority": priority, "weight": weight}).Error; err != nil {
		t.Fatalf("设置渠道 %d 的优先级与权重失败: %v", channelID, err)
	}
}

// statementSequence 给出进程内不重复的语句计数回调名。
var statementSequence atomic.Int64

// statementCounter 统计某张表上即将执行的语句数。
type statementCounter struct {
	table string
	seen  atomic.Int64
}

// take 返回到目前为止记录到的语句数，并清零。
func (c *statementCounter) take() int {
	return int(c.seen.Swap(0))
}

// recordStatements 统计 table 上执行的 kind 类语句（gorm:query、gorm:update、gorm:delete），返回的
// 计数器经 take 取数。作为子查询被拼进其它语句的空跑（DryRun）不算一次。
func recordStatements(t *testing.T, table, kind string) *statementCounter {
	t.Helper()

	counter := &statementCounter{table: table}
	var register func(name string, fn func(*gorm.DB)) error
	var remove func(name string) error
	switch callbacks := dbstore.DB.Callback(); kind {
	case "gorm:query":
		register, remove = callbacks.Query().Before(kind).Register, callbacks.Query().Remove
	case "gorm:update":
		register, remove = callbacks.Update().Before(kind).Register, callbacks.Update().Remove
	case "gorm:delete":
		register, remove = callbacks.Delete().Before(kind).Register, callbacks.Delete().Remove
	default:
		t.Fatalf("不支持的语句类型 %q", kind)
	}
	name := fmt.Sprintf("channelstore_test:count_%s_%d", kind, statementSequence.Add(1))
	if err := register(name, func(tx *gorm.DB) {
		if !tx.DryRun && tx.Statement.Table == table {
			counter.seen.Add(1)
		}
	}); err != nil {
		t.Fatalf("注册语句计数回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := remove(name); err != nil {
			t.Errorf("移除语句计数回调失败: %v", err)
		}
	})
	return counter
}

// TestLiveChannelListQueriesCoverFilters 渠道列表的标签页、标签下的渠道、渠道总数与类型统计在各库上
// 按分组、状态、类型过滤：标签页按标签名不分大小写升序并支持翻页，标签下的渠道按优先级、权重降序且
// 不读取密钥列，渠道页按主键倒序或按名称排序，类型统计不受类型过滤影响。
func TestLiveChannelListQueriesCoverFilters(t *testing.T) {
	bootChannelTestStore(t)

	const alpha, beta, gamma, delta, epsilon = "list-alpha", "list-beta", "list-gamma", "list-delta", "list-epsilon"
	ids := seedChannels(t, []channelRow{
		{name: alpha, key: "sk-list-alpha", group: "default", models: "list-model", tag: "Zulu", typ: constant.ChannelTypeOpenAI, status: common.ChannelStatusEnabled},
		{name: beta, key: "sk-list-beta", group: "vip", models: "list-model", tag: "alpha", typ: constant.ChannelTypeOpenAI, status: common.ChannelStatusEnabled},
		{name: gamma, key: "sk-list-gamma", group: "default,vip", models: "list-model", typ: constant.ChannelTypeAnthropic, status: common.ChannelStatusManuallyDisabled},
		{name: delta, key: "sk-list-delta", group: "default", models: "list-model", tag: "Mid", typ: constant.ChannelTypeAnthropic, status: common.ChannelStatusEnabled},
		{name: epsilon, key: "sk-list-epsilon", group: "vip", models: "list-model", tag: "alpha", typ: constant.ChannelTypeOpenAI, status: common.ChannelStatusAutoDisabled},
	})
	// 同一标签下的渠道按优先级、权重降序：epsilon 的优先级高于 beta
	rankChannel(t, ids[beta], 1, 0)
	rankChannel(t, ids[epsilon], 2, 0)

	openAI, anthropic := int64(constant.ChannelTypeOpenAI), int64(constant.ChannelTypeAnthropic)
	allCounts := map[int64]int64{openAI: 3, anthropic: 2}

	t.Run("标签页", func(t *testing.T) {
		// 标签名不分大小写升序：alpha、Mid、Zulu；无标签的渠道不计
		if got, want := listTags(t, "", -1, -1, 0, 10), []string{"alpha", "Mid", "Zulu"}; !slices.Equal(got, want) {
			t.Errorf("全部标签 = %q, want %q", got, want)
		}
		if got, want := listTags(t, "", -1, -1, 1, 1), []string{"Mid"}; !slices.Equal(got, want) {
			t.Errorf("第二页一个标签 = %q, want %q", got, want)
		}
		if got := listTags(t, "", -1, -1, 3, 1); len(got) != 0 {
			t.Errorf("超出范围的标签页 = %q, want 空", got)
		}
		if got, want := listTags(t, "vip", -1, -1, 0, 10), []string{"alpha"}; !slices.Equal(got, want) {
			t.Errorf("vip 分组的标签 = %q, want %q", got, want)
		}
		if got, want := listTags(t, "", common.ChannelStatusEnabled, -1, 0, 10), []string{"alpha", "Mid", "Zulu"}; !slices.Equal(got, want) {
			t.Errorf("启用渠道的标签 = %q, want %q", got, want)
		}
		if got, want := listTags(t, "", 0, -1, 0, 10), []string{"alpha"}; !slices.Equal(got, want) {
			t.Errorf("未启用渠道的标签 = %q, want %q", got, want)
		}
		if got, want := listTags(t, "", -1, int(anthropic), 0, 10), []string{"Mid"}; !slices.Equal(got, want) {
			t.Errorf("Anthropic 渠道的标签 = %q, want %q", got, want)
		}
	})

	t.Run("标签总数", func(t *testing.T) {
		for _, tc := range []struct {
			label                    string
			group                    string
			statusFilter, typeFilter int
			want                     int64
		}{
			{"全部", "", -1, -1, 3},
			{"vip 分组", "vip", -1, -1, 1},
			{"启用", "", common.ChannelStatusEnabled, -1, 3},
			{"未启用", "", 0, -1, 1},
			{"Anthropic", "", -1, int(anthropic), 1},
		} {
			if got := countTags(t, tc.group, tc.statusFilter, tc.typeFilter); got != tc.want {
				t.Errorf("%s渠道的标签个数 = %d, want %d", tc.label, got, tc.want)
			}
		}
	})

	t.Run("标签下的渠道", func(t *testing.T) {
		channels, err := channelstore.ListChannelsByTag("alpha", "", -1, -1)
		if err != nil {
			t.Fatalf("ListChannelsByTag 失败: %v", err)
		}
		assertChannelNames(t, channelNames(channels), []string{epsilon, beta})
		for _, item := range channels {
			if item.Key != "" {
				t.Errorf("标签下的渠道 %s 带回了密钥列, want 不读取密钥列", item.Name)
			}
		}

		channels, err = channelstore.ListChannelsByTag("alpha", "", common.ChannelStatusEnabled, -1)
		if err != nil {
			t.Fatalf("ListChannelsByTag 失败: %v", err)
		}
		assertChannelNames(t, channelNames(channels), []string{beta})

		channels, err = channelstore.ListChannelsByTag("Zulu", "vip", -1, -1)
		if err != nil {
			t.Fatalf("ListChannelsByTag 失败: %v", err)
		}
		assertChannelNames(t, channelNames(channels), []string{})
	})

	t.Run("渠道总数", func(t *testing.T) {
		for _, tc := range []struct {
			label                    string
			group                    string
			statusFilter, typeFilter int
			want                     int64
		}{
			{"全部", "", -1, -1, 5},
			{"vip 分组", "vip", -1, -1, 3},
			{"启用", "", common.ChannelStatusEnabled, -1, 3},
			{"未启用", "", 0, -1, 2},
			{"Anthropic", "", -1, int(anthropic), 2},
			{"vip 分组里启用的 OpenAI", "vip", common.ChannelStatusEnabled, int(openAI), 1},
		} {
			if got := countChannels(t, tc.group, tc.statusFilter, tc.typeFilter); got != tc.want {
				t.Errorf("%s渠道的总数 = %d, want %d", tc.label, got, tc.want)
			}
		}
	})

	t.Run("渠道页", func(t *testing.T) {
		// 主键倒序：epsilon、delta | gamma、beta | alpha，之后为空
		assertChannelNames(t, listChannelNames(t, "", -1, -1, 0, 2, true), []string{epsilon, delta})
		assertChannelNames(t, listChannelNames(t, "", -1, -1, 2, 2, true), []string{gamma, beta})
		assertChannelNames(t, listChannelNames(t, "", -1, -1, 4, 2, true), []string{alpha})
		assertChannelNames(t, listChannelNames(t, "", -1, -1, 6, 2, true), []string{})
		// 名称升序
		assertChannelNames(t, listChannelNames(t, "", -1, -1, 0, 3, false), []string{alpha, beta, delta})
		assertChannelNames(t, listChannelNames(t, "", common.ChannelStatusEnabled, -1, 0, 10, false), []string{alpha, beta, delta})
		assertChannelNames(t, listChannelNames(t, "vip", 0, -1, 0, 10, false), []string{epsilon, gamma})
		assertChannelNames(t, listChannelNames(t, "", -1, int(anthropic), 0, 10, false), []string{delta, gamma})

		channels, err := channelstore.ListChannels("", -1, -1, 0, 10, true)
		if err != nil {
			t.Fatalf("ListChannels 失败: %v", err)
		}
		for _, item := range channels {
			if item.Key != "" {
				t.Errorf("渠道页里的渠道 %s 带回了密钥列, want 不读取密钥列", item.Name)
			}
		}
	})

	t.Run("类型统计", func(t *testing.T) {
		requireTypeCounts(t, "全部渠道", typeCountsOf(t, "", -1), allCounts)
		requireTypeCounts(t, "vip 分组", typeCountsOf(t, "vip", -1), map[int64]int64{openAI: 2, anthropic: 1})
		requireTypeCounts(t, "启用渠道", typeCountsOf(t, "", common.ChannelStatusEnabled), map[int64]int64{openAI: 2, anthropic: 1})
		requireTypeCounts(t, "没有渠道的分组", typeCountsOf(t, "nobody", -1), map[int64]int64{})
	})
}

// TestLiveChannelSearchMatchesWildcardsLiterally 渠道搜索的模糊匹配按字面子串进行：关键字、分组、模型、
// 名称过滤与标签过滤里的 %、_ 与 ! 都是普通字符，不当通配符或转义符用。
func TestLiveChannelSearchMatchesWildcardsLiterally(t *testing.T) {
	bootChannelTestStore(t)

	const host = "http://127.0.0.1:1"
	enabled, openAI := common.ChannelStatusEnabled, constant.ChannelTypeOpenAI
	seedChannels(t, []channelRow{
		{name: "pct%tag", key: "sk-pct-literal", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "pctXtag", key: "sk-pct-other", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "under_score", key: "sk-underscore-literal", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "underXscore", key: "sk-underscore-other", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "bang!name", key: "sk-bang-literal", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "bangname", key: "sk-bang-other", group: "default", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "url-host", key: "sk-url-literal", group: "default", models: "wild-model", baseURL: "http://a_b.example/v1", typ: openAI, status: enabled},
		{name: "url-other", key: "sk-url-other", group: "default", models: "wild-model", baseURL: "http://axb.example/v1", typ: openAI, status: enabled},
		{name: "model-pct", key: "sk-model-literal", group: "default", models: "model%one", baseURL: host, typ: openAI, status: enabled},
		{name: "model-other", key: "sk-model-other", group: "default", models: "modelXone", baseURL: host, typ: openAI, status: enabled},
		{name: "tag-pct", key: "sk-tag-literal", group: "default", models: "wild-model", tag: "tag%one", baseURL: host, typ: openAI, status: enabled},
		{name: "tag-other", key: "sk-tag-other", group: "default", models: "wild-model", tag: "tagXone", baseURL: host, typ: openAI, status: enabled},
		{name: "group-pct", key: "sk-group-literal", group: "gro%up", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
		{name: "group-other", key: "sk-group-other", group: "groXup", models: "wild-model", baseURL: host, typ: openAI, status: enabled},
	})

	for _, tc := range []struct {
		label, keyword, group, model, nameFilter, tagFilter, want string
	}{
		{"关键字里的 %", "pct%tag", "", "", "", "", "pct%tag"},
		{"关键字里的 _", "under_score", "", "", "", "", "under_score"},
		{"关键字里的 !", "bang!name", "", "", "", "", "bang!name"},
		{"上游地址里的 _", "a_b.example", "", "", "", "", "url-host"},
		{"分组里的 %", "", "gro%up", "", "", "", "group-pct"},
		{"模型过滤里的 %", "", "", "model%one", "", "", "model-pct"},
		{"名称过滤里的 _", "", "", "", "under_score", "", "under_score"},
		{"标签过滤里的 %", "", "", "", "", "tag%one", "tag-pct"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			channels, err := channelstore.SearchChannels(tc.keyword, tc.group, tc.model, true, 0, tc.nameFilter, tc.tagFilter, 0, 100)
			if err != nil {
				t.Fatalf("SearchChannels 失败: %v", err)
			}
			assertChannelNames(t, channelNames(channels), []string{tc.want})
		})
	}

	if _, total, _, err := channelstore.SearchChannelsWithMeta("pct%tag", "", "", true, 0, "", "", -1, -1, 0, 100); err != nil || total != 1 {
		t.Errorf("关键字 pct%%tag 的搜索总数 = %d, err = %v, want 1、无错误", total, err)
	}
	tags, err := channelstore.SearchTags("", "", "", true, 0, "", "tag%one")
	if err != nil {
		t.Fatalf("SearchTags 失败: %v", err)
	}
	if got, want := tagValues(tags), []string{"tag%one"}; !slices.Equal(got, want) {
		t.Errorf("标签过滤 tag%%one 的标签 = %q, want %q", got, want)
	}
}

// TestLiveChannelInListsAreChunked 主键清单超过单条语句 IN 列表的上限时，按主键读取渠道、批量改标签与
// 批量删除都把清单分成多段、每段一条语句，结果与清单不超限时相同。
func TestLiveChannelInListsAreChunked(t *testing.T) {
	bootChannelTestStore(t)

	// 渠道数比 IN 列表的上限多一个：主键清单恰好分成两段
	total := dbstore.MaxInListItems + 1
	created := time.Now().Unix()
	rows := make([]channelstore.Channel, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, channelstore.Channel{
			Type:        constant.ChannelTypeOpenAI,
			Key:         fmt.Sprintf("sk-chunked-%d", i),
			Name:        fmt.Sprintf("chunked-%d", i),
			Status:      common.ChannelStatusEnabled,
			Models:      "chunked-model",
			Group:       "default",
			CreatedTime: created,
		})
	}
	if err := dbstore.DB.InsertBatches(&rows); err != nil {
		t.Fatalf("写入 %d 个渠道失败: %v", total, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Pluck("id", &ids).Error; err != nil || len(ids) != total {
		t.Fatalf("读回渠道主键: 个数 = %d, err = %v, want %d 个", len(ids), err, total)
	}
	const wantStatements = 2

	reads := recordStatements(t, "channels", "gorm:query")
	loaded, err := channelstore.GetChannelsByIds(ids)
	if err != nil {
		t.Fatalf("GetChannelsByIds 失败: %v", err)
	}
	if got := reads.take(); got != wantStatements {
		t.Errorf("按主键读取 %d 个渠道发出的语句数 = %d, want %d", total, got, wantStatements)
	}
	if len(loaded) != total {
		t.Errorf("按主键读取到的渠道数 = %d, want %d", len(loaded), total)
	}

	// 清单里只有第一个主键在库里，其余都不存在：更新与读回仍按清单分成两段，能力只为读回的渠道重建
	const firstMissingID = 9000000
	targets := make([]int, 0, total)
	targets = append(targets, ids[0])
	for i := 0; i < dbstore.MaxInListItems; i++ {
		targets = append(targets, firstMissingID+i)
	}
	updates := recordStatements(t, "channels", "gorm:update")
	reads = recordStatements(t, "channels", "gorm:query")
	tag := "chunked-tag"
	if err := channelstore.BatchSetChannelTag(targets, &tag); err != nil {
		t.Fatalf("BatchSetChannelTag 失败: %v", err)
	}
	if got := updates.take(); got != wantStatements {
		t.Errorf("批量设置 %d 个主键的标签发出的更新语句数 = %d, want %d", len(targets), got, wantStatements)
	}
	if got := reads.take(); got != wantStatements {
		t.Errorf("批量设置标签时读回渠道发出的语句数 = %d, want %d", got, wantStatements)
	}
	if got := storedChannelTag(t, ids[0]); got != tag {
		t.Errorf("批量设置标签后渠道 %d 的标签 = %q, want %q", ids[0], got, tag)
	}
	if got, want := storedAbilities(t, ids[0]), []string{"default|chunked-model|true|" + tag}; !slices.Equal(got, want) {
		t.Errorf("批量设置标签后渠道 %d 的能力 = %q, want %q", ids[0], got, want)
	}
	if channelExists(t, firstMissingID) {
		t.Errorf("批量设置标签把不在库里的主键 %d 写成了渠道", firstMissingID)
	}

	abilityDeletes := recordStatements(t, "abilities", "gorm:delete")
	channelDeletes := recordStatements(t, "channels", "gorm:delete")
	if err := channelstore.BatchDeleteChannels(ids); err != nil {
		t.Fatalf("BatchDeleteChannels 失败: %v", err)
	}
	if got := channelDeletes.take(); got != wantStatements {
		t.Errorf("批量删除 %d 个渠道发出的删除语句数 = %d, want %d", total, got, wantStatements)
	}
	if got := abilityDeletes.take(); got != wantStatements {
		t.Errorf("批量删除 %d 个渠道的能力发出的删除语句数 = %d, want %d", total, got, wantStatements)
	}
	if remaining, err := channelstore.CountAllChannels(); err != nil || remaining != 0 {
		t.Errorf("批量删除之后剩余的渠道数 = %d, err = %v, want 0、无错误", remaining, err)
	}
}

// TestLiveAddAbilitiesKeepsExistingRows 渠道能力行按主键只插入：库里已有同一分组、模型、渠道的能力行时
// 这一行保持原样，只补上缺少的能力行。
func TestLiveAddAbilitiesKeepsExistingRows(t *testing.T) {
	bootChannelTestStore(t)

	channel := &channelstore.Channel{
		Type:   constant.ChannelTypeOpenAI,
		Key:    "sk-keep-existing",
		Name:   "keep-existing",
		Status: common.ChannelStatusEnabled,
		Models: "keep-a,keep-b",
		Group:  "default,vip",
	}
	if err := dbstore.DB.Create(channel).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      "default",
		"model":      "keep-a",
		"channel_id": channel.Id,
		"enabled":    false,
		"priority":   7,
	}).Error; err != nil {
		t.Fatalf("写入已有的能力行失败: %v", err)
	}

	if err := channel.AddAbilities(); err != nil {
		t.Fatalf("AddAbilities 失败: %v", err)
	}

	if got, want := storedAbilities(t, channel.Id), []string{"default|keep-a|false|", "default|keep-b|true|", "vip|keep-a|true|", "vip|keep-b|true|"}; !slices.Equal(got, want) {
		t.Errorf("渠道的能力 = %q, want %q", got, want)
	}
	var priorities []int64
	if err := dbstore.DB.Model(&channelstore.Ability{}).
		Where("? = ? AND ? = ? AND ? = ?", clause.Column{Name: "channel_id"}, channel.Id, clause.Column{Name: "group"}, "default", clause.Column{Name: "model"}, "keep-a").
		Pluck("priority", &priorities).Error; err != nil {
		t.Fatalf("读回已有能力行的优先级失败: %v", err)
	}
	if got, want := priorities, []int64{7}; !slices.Equal(got, want) {
		t.Errorf("已有能力行的优先级 = %v, want 保持 %v", got, want)
	}
}

// TestLiveEnabledChannelByTypeInGroup 按类型与分组取启用的渠道：只在分组列表包含该分组、类型相符且启用
// 的渠道里选优先级最高的一条；没有这样的渠道时返回 dbstore.ErrNotFound。
func TestLiveEnabledChannelByTypeInGroup(t *testing.T) {
	bootChannelTestStore(t)

	seed := func(name string, channelType int, group string, status, priority int) {
		t.Helper()
		if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
			"type":     channelType,
			"key":      "sk-" + name,
			"name":     name,
			"status":   status,
			"models":   "type-group-model",
			"group":    group,
			"priority": priority,
		}).Error; err != nil {
			t.Fatalf("写入渠道 %s 失败: %v", name, err)
		}
	}
	const high = "type-group-high"
	seed(high, constant.ChannelTypeMiniMax, "default,vip", common.ChannelStatusEnabled, 5)
	seed("type-group-low", constant.ChannelTypeMiniMax, "vip", common.ChannelStatusEnabled, 1)
	// 已停用的渠道优先级最高，不在候选之内；OpenAI 渠道类型不符
	seed("type-group-disabled", constant.ChannelTypeMiniMax, "vip", common.ChannelStatusManuallyDisabled, 9)
	seed("type-group-openai", constant.ChannelTypeOpenAI, "vip", common.ChannelStatusEnabled, 99)

	for _, group := range []string{"vip", "default"} {
		channel, err := channelstore.GetEnabledChannelByTypeInGroup(constant.ChannelTypeMiniMax, group)
		if err != nil || channel == nil || channel.Name != high {
			t.Errorf("分组 %s 下启用的 MiniMax 渠道 = %+v, err = %v, want %s", group, channel, err, high)
		}
	}
	channel, err := channelstore.GetEnabledChannelByTypeInGroup(constant.ChannelTypeMiniMax, "nobody")
	if !errors.Is(err, dbstore.ErrNotFound) || channel != nil {
		t.Errorf("分组 nobody 下取启用的 MiniMax 渠道: channel = %+v, err = %v, want nil 与 %v", channel, err, dbstore.ErrNotFound)
	}
}
