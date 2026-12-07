package channel_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	domainchannel "github.com/NookMux/NookMux/internal/domain/channel"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"
)

// seedPriorityProbeChannel 以 map 行写入 default 分组下提供 probeModel 的启用渠道及其能力，
// 优先级为 priority，返回渠道主键。
func seedPriorityProbeChannel(t *testing.T, name string, priority int64) int {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + name,
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"weight":       0,
		"priority":     priority,
		"models":       probeModel,
		"group":        "default",
		"base_url":     "http://127.0.0.1:1",
		"created_time": time.Now().Unix(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      "default",
		"model":      probeModel,
		"channel_id": ids[0],
		"enabled":    true,
		"priority":   priority,
		"weight":     0,
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 的能力失败: %v", name, err)
	}
	return ids[0]
}

// selectFromDefaultGroup 以 default 令牌分组、重试序号 retry 发起一次选渠道并返回结果；
// exclude 是上次失败的渠道，allowExcluded 为没有备用渠道时是否允许回到它。
func selectFromDefaultGroup(t *testing.T, retry, exclude int, allowExcluded bool) (*channelstore.Channel, error) {
	t.Helper()

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	selected, _, err := domainchannel.CacheGetRandomSatisfiedChannel(&domainchannel.RetryParam{
		Ctx:                          c,
		TokenGroup:                   "default",
		ModelName:                    probeModel,
		Retry:                        common.GetPointer(retry),
		RelayFormat:                  relayconstant.RelayFormatOpenAI,
		ExcludeChannelId:             exclude,
		AllowExcludedChannelFallback: allowExcluded,
	})
	return selected, err
}

// TestLiveCacheGetRandomSatisfiedChannelSelectsFromDatabase 内存缓存关闭时，选渠道按优先级
// 档位、同优先级排除与重试序号读取渠道能力表，条件里的 model 列在各库都能正确引用。
func TestLiveCacheGetRandomSatisfiedChannelSelectsFromDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	selectChannelsFromDatabase(t)

	high := seedPriorityProbeChannel(t, "channel-select-high", 10)
	low := seedPriorityProbeChannel(t, "channel-select-low", 0)

	for _, tt := range []struct {
		name    string
		retry   int
		exclude int
		want    int
	}{
		{"首次请求选中最高优先级的渠道", 0, 0, high},
		{"同优先级排除失败渠道后降到下一档优先级", 1, high, low},
		{"重试序号推进到下一档优先级", 2, 0, low},
	} {
		t.Run(tt.name, func(t *testing.T) {
			selected, err := selectFromDefaultGroup(t, tt.retry, tt.exclude, false)
			if err != nil || selected == nil || selected.Id != tt.want {
				t.Fatalf("重试序号 %d、排除渠道 %d 时选渠道: channel = %v, err = %v, want 渠道 %d", tt.retry, tt.exclude, selected, err, tt.want)
			}
		})
	}
}
