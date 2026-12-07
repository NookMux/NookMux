package channelcontroller_test

import (
	"net/http"
	"strings"
	"testing"

	channelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/channel"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm/clause"
)

// tagEditRequest 请求按标签 tag 编辑渠道，把模型列表改成 models。
func tagEditRequest(t *testing.T, tag string, models string) testsupport.Request {
	t.Helper()

	body, err := jsonx.Marshal(map[string]string{"tag": tag, "models": models})
	if err != nil {
		t.Fatalf("编码按标签编辑渠道的请求体失败: %v", err)
	}
	return testsupport.Request{
		Method:  http.MethodPut,
		Pattern: "/api/channel/tag",
		Target:  "/api/channel/tag",
		Body:    string(body),
	}
}

// storedChannelModels 读回渠道 channelID 的模型列表。
func storedChannelModels(t *testing.T, channelID int) string {
	t.Helper()

	var row struct {
		Models string
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Select("models").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 的模型列表失败: %v", channelID, err)
	}
	return row.Models
}

// cachedChannelModels 返回内存渠道缓存里渠道 channelID 的模型列表。
func cachedChannelModels(t *testing.T, channelID int) string {
	t.Helper()

	cached, err := channelstore.CacheGetChannel(channelID)
	if err != nil {
		t.Fatalf("读取缓存里的渠道 %d 失败: %v", channelID, err)
	}
	return cached.Models
}

// countChannelAbilities 返回渠道 channelID 的能力行数。
func countChannelAbilities(t *testing.T, channelID int) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&channelstore.Ability{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelID}).Count(&count).Error; err != nil {
		t.Fatalf("统计渠道 %d 的能力行失败: %v", channelID, err)
	}
	return count
}

// seedTaggedChannelWithAbility 以 map 行写入 default 分组下启用、标签为 tag、提供 models 的渠道及其
// 能力行，返回渠道主键。
func seedTaggedChannelWithAbility(t *testing.T, name, tag, models string) int {
	t.Helper()

	channelID := seedChannel(t, name, models, map[string]any{"tag": tag})
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      "default",
		"model":      models,
		"channel_id": channelID,
		"enabled":    true,
		"priority":   0,
		"weight":     0,
		"tag":        tag,
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 对模型 %s 的能力失败: %v", name, models, err)
	}
	return channelID
}

// assertTagEditRefreshesCacheOnlyAfterSuccess 按标签编辑渠道：渠道能力重建失败时请求以数据库错误结束，
// 渠道行与内存渠道缓存都保持编辑前的内容；编辑成功之后渠道能力按新值重建，缓存里才是新值。
func assertTagEditRefreshesCacheOnlyAfterSuccess(t *testing.T) {
	t.Helper()

	useChannelMemoryCache(t)
	const tag, oldModels, newModels = "tag-edit", "tag-edit-old", "tag-edit-new"
	channelID := seedTaggedChannelWithAbility(t, "tag-edit-target", tag, oldModels)
	if err := channelstore.InitChannelCache(); err != nil {
		t.Fatalf("重建渠道缓存失败: %v", err)
	}

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailDeletes(t, testsupport.TableOf("abilities"))
	got := testsupport.Call(t, channelcontroller.EditTagChannels, tagEditRequest(t, tag, newModels))
	stop()

	testsupport.AssertAPIFailure(t, got, i18n.MsgDatabaseError)
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("渠道能力重建失败时的系统日志 = %q, want 含 %q", logs.String(), testsupport.FaultError.Error())
	}
	if got := storedChannelModels(t, channelID); got != oldModels {
		t.Errorf("重建失败后渠道的模型列表 = %q, want 保持 %q", got, oldModels)
	}
	if got := cachedChannelModels(t, channelID); got != oldModels {
		t.Errorf("重建失败后缓存里的模型列表 = %q, want 保持 %q", got, oldModels)
	}

	got = testsupport.Call(t, channelcontroller.EditTagChannels, tagEditRequest(t, tag, newModels))
	testsupport.AssertAPISuccess(t, got)
	if got := storedChannelModels(t, channelID); got != newModels {
		t.Errorf("编辑成功后渠道的模型列表 = %q, want %q", got, newModels)
	}
	if got := cachedChannelModels(t, channelID); got != newModels {
		t.Errorf("编辑成功后缓存里的模型列表 = %q, want %q", got, newModels)
	}
	if got, want := countChannelAbilities(t, channelID), int64(1); got != want {
		t.Errorf("编辑成功后渠道的能力行数 = %d, want %d", got, want)
	}
}

func TestTagEditRefreshesCacheOnlyAfterSuccess(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertTagEditRefreshesCacheOnlyAfterSuccess(t)
}
