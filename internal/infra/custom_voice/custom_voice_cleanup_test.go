package customvoice

import (
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	configmodel "github.com/NookMux/NookMux/internal/config/model"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"
)

// expiredCustomVoicePreview 是一条超过试听保留时长的「试听中」音色记录：清理过期试听记录时要
// 删除的行。
const expiredCustomVoicePreview = "expired-custom-voice-preview"

// prepareCustomVoiceCleanupFlow 为走到「清理过期试听记录」这一步做准备：用 SQLite 准备音色表与
// 渠道表，打开定制音色并指定分组与扣费模型，写入分组下的一个启用 MiniMax 渠道与一条过期的
// 「试听中」音色记录。返回的请求上下文供试听、确认报价与确认定制三条流程使用。
func prepareCustomVoiceCleanupFlow(t *testing.T) *gin.Context {
	t.Helper()

	testsupport.OpenTestDB(t)
	expiredAt := time.Now().Add(-customVoicePreviewTTL - time.Hour).Unix()
	if err := dbstore.DB.Model(&voicestore.Voice{}).Create(map[string]any{
		"type": voicestore.VoiceTypePreview, "voice_id": expiredCustomVoicePreview,
		"operator_id": 7, "operator_kind": "user", "created_at": expiredAt, "updated_at": expiredAt,
	}).Error; err != nil {
		t.Fatalf("写入过期的试听音色记录失败: %v", err)
	}

	settings := configmodel.GetMiniMaxSettings()
	previous := *settings
	settings.CustomVoiceEnabled = true
	settings.CustomVoiceGroup = "default"
	settings.CustomVoiceBillingModelId = "tts-billing"
	t.Cleanup(func() { *settings = previous })

	row := map[string]any{
		"type": constant.ChannelTypeMiniMax, "key": "sk-custom-voice-cleanup", "name": "custom-voice-cleanup-channel",
		"status": common.ChannelStatusEnabled, "group": "default", "priority": 0, "weight": 0,
		"created_time": common.GetTimestamp(),
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(row).Error; err != nil {
		t.Fatalf("写入 MiniMax 渠道失败: %v", err)
	}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	return c
}

// customVoiceFlow 是定制音色里先清理过期试听记录、清理成功才继续的一条流程；scene 是系统
// 错误日志里标明出错流程的文字。
type customVoiceFlow struct {
	scene string
	run   func(c *gin.Context) error
}

// customVoiceCleanupFlows 列出先清理过期试听记录的三条流程：试听，以及都经确认准备这一步的
// 确认报价与确认定制。
func customVoiceCleanupFlows() []customVoiceFlow {
	fileHeader := &multipart.FileHeader{Filename: "preview.mp3", Size: 1024}
	return []customVoiceFlow{
		{scene: "custom voice preview", run: func(c *gin.Context) error {
			_, err := CustomVoicePreview(c, 7, CustomVoicePreviewRequest{VoiceId: "voice-cleanup-preview"}, fileHeader)
			return err
		}},
		{scene: "custom voice confirm", run: func(c *gin.Context) error {
			_, err := CustomVoiceConfirmQuote(c, 7, "voice-cleanup-quote")
			return err
		}},
		{scene: "custom voice confirm", run: func(c *gin.Context) error {
			_, err := CustomVoiceConfirm(c, 7, "voice-cleanup-confirm")
			return err
		}},
	}
}

// countExpiredCustomVoicePreviews 返回库里超过试听保留时长的「试听中」音色记录条数。
func countExpiredCustomVoicePreviews(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&voicestore.Voice{}).Where(clause.Eq{Column: clause.Column{Name: "voice_id"}, Value: expiredCustomVoicePreview}).
		Count(&count).Error; err != nil {
		t.Fatalf("统计过期的试听音色记录失败: %v", err)
	}
	return count
}

// TestCustomVoiceCleanupFailureIsReported 清理过期试听记录出错时，试听、确认报价与确认定制都在
// 这一步中止：返回给用户的提示是音色校验失败的译文，系统错误日志记下出错的流程与出错的
// 原因；清理这一步返回的错误保留出错的原因。清理不再出错时，过期的试听记录被删除。
func TestCustomVoiceCleanupFailureIsReported(t *testing.T) {
	c := prepareCustomVoiceCleanupFlow(t)
	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailDeletes(t, testsupport.TableOf("voices"))
	wantMessage := testsupport.MessageOf(t, i18n.MsgCustomVoiceVoiceCheckFailed)

	for _, flow := range customVoiceCleanupFlows() {
		logs.Reset()
		err := flow.run(c)
		if err == nil {
			t.Errorf("清理过期试听记录出错时%s没有返回错误, want 音色校验失败的提示", flow.scene)
			continue
		}
		if err.Error() != wantMessage {
			t.Errorf("清理过期试听记录出错时%s返回给用户的提示 = %q, want %q", flow.scene, err.Error(), wantMessage)
		}
		for _, text := range []string{flow.scene, "failed to delete expired voice previews", testsupport.FaultError.Error()} {
			if !strings.Contains(logs.String(), text) {
				t.Errorf("清理过期试听记录出错时%s的系统错误日志 = %q, want 其中含有 %q", flow.scene, logs.String(), text)
			}
		}
	}

	if err := cleanupExpiredCustomVoicePreviews(); !errors.Is(err, testsupport.FaultError) {
		t.Errorf("清理过期试听记录出错时返回的错误 = %v, want 带着出错原因 %v", err, testsupport.FaultError)
	}
	stop()

	if err := cleanupExpiredCustomVoicePreviews(); err != nil {
		t.Fatalf("数据库恢复之后清理过期试听记录出错: %v", err)
	}
	if count := countExpiredCustomVoicePreviews(t); count != 0 {
		t.Errorf("数据库恢复之后库里仍有 %d 条过期的试听音色记录, want 0", count)
	}
}
