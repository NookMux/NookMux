package channelstore

import (
	"fmt"
	"slices"
	"testing"

	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/db"
)

// TestPreferAbilitiesByRequestFormatReadsChannelsInChunks 候选能力引用的渠道数超过单条语句 IN 列表的上限
// 时，渠道的类型分段读取：各段里的渠道合在一起参与按接口类型筛选。
func TestPreferAbilitiesByRequestFormatReadsChannelsInChunks(t *testing.T) {
	setupChannelCacheTestDB(t)

	// 渠道主键从 1 起连续编号，奇数是 OpenAI 渠道、偶数是 Anthropic 渠道；最后一个主键落在第二段里
	total := dbstore.MaxInListItems + 1
	rows := make([]Channel, 0, total)
	abilities := make([]Ability, 0, total)
	for id := 1; id <= total; id++ {
		channelType := constant.ChannelTypeAnthropic
		if id%2 == 1 {
			channelType = constant.ChannelTypeOpenAI
		}
		rows = append(rows, Channel{Id: id, Type: channelType, Key: fmt.Sprintf("sk-wire-%d", id), Name: fmt.Sprintf("wire-%d", id), Group: "default"})
		abilities = append(abilities, Ability{ChannelId: id})
	}
	if err := dbstore.DB.InsertBatches(&rows); err != nil {
		t.Fatalf("写入 %d 个渠道失败: %v", total, err)
	}

	matchedIDs := func(apiType int) []int {
		matched := preferAbilitiesByRequestFormat(abilities, apiType, "")
		ids := make([]int, 0, len(matched))
		for _, ability := range matched {
			ids = append(ids, ability.ChannelId)
		}
		slices.Sort(ids)
		return ids
	}

	// 奇数主键共 251 个，其中最后一个在第二段里；偶数主键共 250 个
	if got := matchedIDs(constant.APITypeOpenAI); len(got) != 251 || got[len(got)-1] != total {
		t.Errorf("按 OpenAI 接口类型筛到的能力对应的渠道数 = %d、最大主键 = %d, want 251、%d", len(got), got[len(got)-1], total)
	}
	if got := matchedIDs(constant.APITypeAnthropic); len(got) != 250 || got[0] != 2 || got[len(got)-1] != total-1 {
		t.Errorf("按 Anthropic 接口类型筛到的能力对应的渠道 = %d 个、主键范围 [%d, %d], want 250 个、[2, %d]", len(got), got[0], got[len(got)-1], total-1)
	}
}
