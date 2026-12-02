package channelstore_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
)

const (
	// liveGroup、vipGroup 是能力所在的全局分组。
	liveGroup = "ability-live"
	vipGroup  = "ability-vip"
	// highModel 由高、低两个优先级的渠道共同提供，lowModel 只由低优先级渠道提供。
	highModel = "ability-high"
	lowModel  = "ability-low"
)

// seedTwoPriorityChannels 写入 liveGroup 下提供 highModel 的两个渠道：高优先级的 high 与
// 低优先级的 low，返回两者的主键。
func seedTwoPriorityChannels(t *testing.T) (high int, low int) {
	t.Helper()

	high = seedAbilityChannel(t, abilityChannelRow{name: "ability-high", groups: liveGroup, models: highModel, priority: 10, enabled: true})
	low = seedAbilityChannel(t, abilityChannelRow{name: "ability-low", groups: liveGroup, models: lowModel + "," + highModel, priority: 0, enabled: true})
	return high, low
}

// selectedChannelID 返回 group 下 model 按优先级序号 priorityIndex 选中的渠道主键，没有可用渠道时为 0。
func selectedChannelID(t *testing.T, group, model string, priorityIndex int) int {
	t.Helper()

	selected, err := channelstore.GetRandomSatisfiedChannel(group, model, priorityIndex, -1, 0)
	if err != nil {
		t.Fatalf("按优先级序号 %d 选渠道失败: %v", priorityIndex, err)
	}
	if selected == nil {
		return 0
	}
	return selected.Id
}

// assertSelectedChannel 断言一次选渠道的结果：无错误且选中主键为 want 的渠道。
func assertSelectedChannel(t *testing.T, label string, selected *channelstore.Channel, err error, want int) {
	t.Helper()

	if err != nil || selected == nil || selected.Id != want {
		t.Errorf("%s: channel = %v, err = %v, want 渠道 %d", label, selected, err, want)
	}
}

// groupEnabledModels 读取分组 group 下启用的模型，读取失败时判测试失败。
func groupEnabledModels(t *testing.T, group string) []string {
	t.Helper()

	models, err := channelstore.GetGroupEnabledModels(group)
	if err != nil {
		t.Fatalf("读取分组 %s 的启用模型失败: %v", group, err)
	}
	return models
}

// TestLiveEnabledModelsListEnabledAbilities 启用模型清单只含启用能力引用的模型：
// 全局清单跨分组去重，分组清单限定在该分组。
func TestLiveEnabledModelsListEnabledAbilities(t *testing.T) {
	bootChannelTestStore(t)

	seedAbilityChannel(t, abilityChannelRow{name: "models-high", groups: liveGroup, models: "models-a,models-b", priority: 10, enabled: true})
	seedAbilityChannel(t, abilityChannelRow{name: "models-low", groups: liveGroup + "," + vipGroup, models: "models-a", priority: 0, enabled: true})
	seedAbilityChannel(t, abilityChannelRow{name: "models-off", groups: liveGroup, models: "models-c", priority: 0, enabled: false})

	models, err := channelstore.GetEnabledModels()
	if err != nil {
		t.Fatalf("GetEnabledModels 失败: %v", err)
	}
	assertSortedStrings(t, models, []string{"models-a", "models-b"})

	assertSortedStrings(t, groupEnabledModels(t, liveGroup), []string{"models-a", "models-b"})
	assertSortedStrings(t, groupEnabledModels(t, vipGroup), []string{"models-a"})
	assertSortedStrings(t, groupEnabledModels(t, "ability-none"), nil)
}

// TestLiveChannelSelectionReadsAbilitiesByModelColumn 内存缓存关闭时，渠道选择按优先级、排除、
// 接口类型与归属判定读取渠道能力表：条件里的 model 列在各库都能正确引用。
func TestLiveChannelSelectionReadsAbilitiesByModelColumn(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, false)

	high, low := seedTwoPriorityChannels(t)

	if got := selectedChannelID(t, liveGroup, highModel, 0); got != high {
		t.Errorf("最高优先级选中的渠道 = %d, want %d", got, high)
	}
	if got := selectedChannelID(t, liveGroup, highModel, 1); got != low {
		t.Errorf("次高优先级选中的渠道 = %d, want %d", got, low)
	}
	// 排除高优先级渠道后同优先级没有候选，降到下一档优先级
	selected, err := channelstore.GetRandomSatisfiedChannelForRetry(liveGroup, highModel, 0, -1, high, false)
	assertSelectedChannel(t, "排除高优先级渠道后的重试选择", selected, err, low)

	selected, err = channelstore.GetChannelWithRelayFormat(liveGroup, highModel, 0, -1, "", 0)
	assertSelectedChannel(t, "GetChannelWithRelayFormat", selected, err, high)

	for _, tt := range []struct {
		retry int
		want  int
	}{{0, high}, {1, low}} {
		selected, err := channelstore.GetRandomSatisfiedChannelByAPIType(channelstore.RandomSatisfiedChannelByAPITypeParams{
			Group: liveGroup, ModelName: highModel, APIType: constant.APITypeOpenAI, Retry: tt.retry,
		})
		assertSelectedChannel(t, fmt.Sprintf("按接口类型以重试序号 %d 选渠道", tt.retry), selected, err, tt.want)
	}

	if !channelstore.IsChannelEnabledForGroupModel(liveGroup, highModel, high) {
		t.Errorf("渠道 %d 应在分组 %s 下启用模型 %s", high, liveGroup, highModel)
	}
	if !channelstore.IsChannelEnabledForGroupModel(liveGroup, highModel, low) {
		t.Errorf("渠道 %d 应在分组 %s 下启用模型 %s", low, liveGroup, highModel)
	}
	if channelstore.IsChannelEnabledForGroupModel(liveGroup, lowModel, high) {
		t.Errorf("渠道 %d 不提供模型 %s", high, lowModel)
	}
	if channelstore.IsChannelEnabledForGroupModel(vipGroup, highModel, low) {
		t.Errorf("渠道 %d 不在分组 %s 下", low, vipGroup)
	}
	if !channelstore.IsChannelEnabledForAnyGroupModel([]string{"ability-none", liveGroup}, highModel, low) {
		t.Errorf("渠道 %d 应在分组 %s 下启用模型 %s", low, liveGroup, highModel)
	}
	if got, err := channelstore.GetPriorityCount(liveGroup, highModel); err != nil || got != 2 {
		t.Errorf("优先级档数 = %d, err = %v, want 2", got, err)
	}
}

// TestLiveGetEnabledModelsReturnsReadError 读取渠道能力失败时，启用模型清单按错误返回。
func TestLiveGetEnabledModelsReturnsReadError(t *testing.T) {
	bootChannelTestStore(t)

	stop := failReads(t, tableReads("abilities"))
	models, err := channelstore.GetEnabledModels()
	stop()
	if !errors.Is(err, errReadFailed) || len(models) != 0 {
		t.Fatalf("读取渠道能力失败时 GetEnabledModels: models = %q, err = %v, want 空清单与 %v", models, err, errReadFailed)
	}
}

// TestLiveGetGroupEnabledModelsReturnsReadError 读取渠道能力失败时，分组启用模型清单按错误返回。
func TestLiveGetGroupEnabledModelsReturnsReadError(t *testing.T) {
	bootChannelTestStore(t)

	stop := failReads(t, tableReads("abilities"))
	models, err := channelstore.GetGroupEnabledModels(liveGroup)
	stop()
	if !errors.Is(err, errReadFailed) || len(models) != 0 {
		t.Fatalf("读取渠道能力失败时 GetGroupEnabledModels: models = %q, err = %v, want 空清单与 %v", models, err, errReadFailed)
	}
}

// TestLiveGetAllEnableAbilitiesReturnsReadError 读取渠道能力失败时，启用能力清单按错误返回。
func TestLiveGetAllEnableAbilitiesReturnsReadError(t *testing.T) {
	bootChannelTestStore(t)

	stop := failReads(t, tableReads("abilities"))
	abilities, err := channelstore.GetAllEnableAbilities()
	stop()
	if !errors.Is(err, errReadFailed) || len(abilities) != 0 {
		t.Fatalf("读取渠道能力失败时 GetAllEnableAbilities: abilities = %d 条, err = %v, want 空清单与 %v", len(abilities), err, errReadFailed)
	}
}

// TestLiveChannelSelectionReturnsPriorityCountError 排除渠道后的回退要先数优先级档数，统计失败时
// 选渠道按错误返回，不当作没有更低优先级。
func TestLiveChannelSelectionReturnsPriorityCountError(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, false)

	high, _ := seedTwoPriorityChannels(t)

	stop := failReads(t, tableCounts("abilities"))
	selected, err := channelstore.GetRandomSatisfiedChannelForRetry(liveGroup, highModel, 0, -1, high, false)
	stop()
	if !errors.Is(err, errReadFailed) || selected != nil {
		t.Fatalf("优先级档数统计失败时的重试选择: channel = %v, err = %v, want 空渠道与 %v", selected, err, errReadFailed)
	}
}

// TestLiveChannelSelectionReturnsFallbackQueryError 回退到下一档优先级的查询失败时，选渠道按错误
// 返回，不当作没有可用渠道。
func TestLiveChannelSelectionReturnsFallbackQueryError(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, false)

	high, _ := seedTwoPriorityChannels(t)

	// 对 abilities 的读取依次是：排除高优先级渠道的查询、优先级档数统计、下一档优先级的取值、
	// 回退查询；只让最后一次失败。
	stop := failReads(t, tableReadsFrom("abilities", 4))
	selected, err := channelstore.GetRandomSatisfiedChannelForRetry(liveGroup, highModel, 0, -1, high, false)
	stop()
	if !errors.Is(err, errReadFailed) || selected != nil {
		t.Fatalf("回退查询失败时的重试选择: channel = %v, err = %v, want 空渠道与 %v", selected, err, errReadFailed)
	}
}

// TestLiveGetPriorityCountReturnsCountError 内存缓存关闭时优先级档数统计失败，按错误返回。
func TestLiveGetPriorityCountReturnsCountError(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, false)

	seedTwoPriorityChannels(t)
	stop := failReads(t, tableCounts("abilities"))
	count, err := channelstore.GetPriorityCount(liveGroup, highModel)
	stop()
	if !errors.Is(err, errReadFailed) || count != 0 {
		t.Fatalf("统计失败时的优先级档数: count = %d, err = %v, want 0 与 %v", count, err, errReadFailed)
	}
}
