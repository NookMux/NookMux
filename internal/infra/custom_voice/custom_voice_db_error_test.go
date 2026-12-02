package customvoice

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	configmodel "github.com/NookMux/NookMux/internal/config/model"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
)

// customVoiceDBErrorSequence 给每次准备的流程分配一个序号：同一次运行里先后准备的流程，它们的
// 分组、用户、音色记录与渠道靠序号互不重名。
var customVoiceDBErrorSequence atomic.Int64

// customVoiceDBErrorGroupPrefix 等四项是用例里分组、用户、「试听中」音色记录与渠道的名字前缀，
// customVoiceBillingModel 是确认定制的扣费模型。
const (
	customVoiceDBErrorGroupPrefix = "custom-voice-db-error-group-"
	customVoiceDBErrorUserPrefix  = "custom-voice-db-error-user-"
	customVoiceDBErrorVoicePrefix = "voice-db-error-preview-"
	customVoiceDBErrorChannel     = "custom-voice-db-error-channel-"
	customVoiceBillingModel       = "custom-voice-billing-model"

	// customVoiceClosedUpstream 是一个没有服务监听的本机地址：不走上游的流程把渠道的上游地址指向
	// 它，流程即使意外走到上游调用，也只会连接失败，不会请求 MiniMax 的真实接口。
	customVoiceClosedUpstream = "http://127.0.0.1:1"

	// customVoiceUserQuota 是用户最初的余额。扣费模型按价格 1 定价，确认定制或带文本的试听一次
	// 扣 customVoiceCharge。
	customVoiceUserQuota = 1000000
	customVoiceCharge    = 500000
)

// customVoiceDBErrorFlow 是一次准备好的定制音色流程：用户 userID、他所在并开放渠道的分组 group、
// 他的一条「试听中」音色记录 voiceId，以及请求上下文。
type customVoiceDBErrorFlow struct {
	userID  int
	group   string
	voiceId string
	c       *gin.Context
}

// openCustomVoiceDBErrorTestDB 用 SQLite 准备定制音色流程读写的表：音色、渠道、用户与消费日志。
func openCustomVoiceDBErrorTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &voicestore.Voice{}, &channelstore.Channel{}, &userstore.User{}, &logstore.Log{})
}

// prepareCustomVoiceDBErrorFlow 打开定制音色，新建一个分组并把它指定为定制音色的分组，按价格 1 给
// 扣费模型定价，写入这个分组下一个启用、上游地址为 baseURL 的 MiniMax 渠道、一个余额为
// customVoiceUserQuota 的用户与他的一条「试听中」音色记录。数据库由调用方准备好；定制音色设置与
// 模型价格表在测试结束后复原。
func prepareCustomVoiceDBErrorFlow(t *testing.T, baseURL string) customVoiceDBErrorFlow {
	t.Helper()

	// 初始化 i18n，流程返回给用户的提示才是译文。
	testsupport.MessageOf(t, i18n.MsgCustomVoiceVoiceIdInvalid)
	sequence := customVoiceDBErrorSequence.Add(1)
	group := fmt.Sprintf("%s%d", customVoiceDBErrorGroupPrefix, sequence)

	settings := configmodel.GetMiniMaxSettings()
	previousSettings := *settings
	settings.CustomVoiceEnabled = true
	settings.CustomVoiceGroup = group
	settings.CustomVoiceBillingModelId = customVoiceBillingModel
	t.Cleanup(func() { *settings = previousSettings })

	previousPrice := ratio.ModelPrice2JSONString()
	price, err := jsonx.Marshal(map[string]float64{customVoiceBillingModel: 1})
	if err != nil {
		t.Fatalf("编码扣费模型的定价失败: %v", err)
	}
	if err := ratio.UpdateModelPriceByJSONString(string(price)); err != nil {
		t.Fatalf("给扣费模型定价失败: %v", err)
	}
	t.Cleanup(func() {
		if err := ratio.UpdateModelPriceByJSONString(previousPrice); err != nil {
			t.Errorf("复原模型价格表失败: %v", err)
		}
	})

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": constant.ChannelTypeMiniMax, "key": "sk-custom-voice-db-error", "name": fmt.Sprintf("%s%d", customVoiceDBErrorChannel, sequence),
		"status": common.ChannelStatusEnabled, "group": group, "priority": 0, "weight": 0, "base_url": baseURL,
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入 MiniMax 渠道失败: %v", err)
	}
	userID := testsupport.SeedUser(t, fmt.Sprintf("%s%d", customVoiceDBErrorUserPrefix, sequence), map[string]any{"quota": customVoiceUserQuota})
	flow := customVoiceDBErrorFlow{
		userID:  userID,
		group:   group,
		voiceId: fmt.Sprintf("%s%d", customVoiceDBErrorVoicePrefix, sequence),
	}
	now := common.GetTimestamp()
	if err := dbstore.DB.Model(&voicestore.Voice{}).Create(map[string]any{
		"type": voicestore.VoiceTypePreview, "voice_id": flow.voiceId,
		"operator_id": userID, "operator_kind": "user", "created_at": now, "updated_at": now,
	}).Error; err != nil {
		t.Fatalf("写入试听中的音色记录失败: %v", err)
	}

	flow.c, _ = gin.CreateTestContext(httptest.NewRecorder())
	flow.c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	return flow
}

// assertUpstreamIs 断言流程的分组下选中的 MiniMax 渠道，它的上游地址是 baseURL。
func (flow customVoiceDBErrorFlow) assertUpstreamIs(t *testing.T, baseURL string) {
	t.Helper()

	channel, err := voicestore.GetEnabledMiniMaxChannelForGroup(flow.group)
	if err != nil || channel == nil {
		t.Fatalf("读取分组 %s 下启用的 MiniMax 渠道: channel = %v, err = %v", flow.group, channel, err)
	}
	if channel.BaseURL == nil || strings.TrimRight(*channel.BaseURL, "/") != baseURL {
		t.Fatalf("分组 %s 下选中的渠道上游地址 = %v, want %s：用例只允许请求自己的假上游", flow.group, channel.BaseURL, baseURL)
	}
}

// customVoiceAudioFile 造出一个 1KB 的 mp3 上传文件头，供试听流程读取上传的音频。
func customVoiceAudioFile(t *testing.T) *multipart.FileHeader {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "preview.mp3")
	if err != nil {
		t.Fatalf("构造上传文件失败: %v", err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("a"), 1024)); err != nil {
		t.Fatalf("写入上传文件失败: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("结束上传文件失败: %v", err)
	}
	form, err := multipart.NewReader(&body, writer.Boundary()).ReadForm(1 << 20)
	if err != nil {
		t.Fatalf("解析上传文件失败: %v", err)
	}
	return form.File["file"][0]
}

// preview 以流程里的用户、试听模型 customVoiceBillingModel 为 voiceId 发起一次不带试听文本的试听：
// 不带试听文本时不产生试听扣费。
func (flow customVoiceDBErrorFlow) preview(fileHeader *multipart.FileHeader, voiceId string) error {
	_, err := CustomVoicePreview(flow.c, flow.userID, CustomVoicePreviewRequest{Model: customVoiceBillingModel, VoiceId: voiceId}, fileHeader)
	return err
}

// confirmFlows 列出都经「查询本用户的试听中记录」这一步的两条流程，依次为 voiceId 确认报价与
// 确认定制。
func (flow customVoiceDBErrorFlow) confirmFlows(voiceId string) []func() error {
	return []func() error{
		func() error {
			_, err := CustomVoiceConfirmQuote(flow.c, flow.userID, voiceId)
			return err
		},
		func() error {
			_, err := CustomVoiceConfirm(flow.c, flow.userID, voiceId)
			return err
		},
	}
}

// assertFlowFailure 断言一条流程中止时：返回给用户的提示是 message 的译文；failed 为 true 时系统
// 错误日志里有一行同时含 texts 里的每一段与故障注入的出错原因，为 false 时系统错误日志为空。
func assertFlowFailure(t *testing.T, scene string, err error, message string, logs string, failed bool, texts ...string) {
	t.Helper()

	if err == nil {
		t.Errorf("%s没有返回错误, want 提示 %q", scene, testsupport.MessageOf(t, message))
		return
	}
	if want := testsupport.MessageOf(t, message); err.Error() != want {
		t.Errorf("%s返回给用户的提示 = %q, want %q", scene, err.Error(), want)
	}
	if !failed {
		if logs != "" {
			t.Errorf("%s的系统错误日志 = %q, want 为空", scene, logs)
		}
		return
	}
	for _, text := range append(texts, testsupport.FaultError.Error()) {
		if !strings.Contains(logs, text) {
			t.Errorf("%s的系统错误日志 = %q, want 其中含有 %q", scene, logs, text)
		}
	}
}

// assertUserQuota 断言用户 userID 的余额为 want。
func assertUserQuota(t *testing.T, userID int, want int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	if !found || user.Quota != want {
		t.Errorf("用户 %d 的余额 = %d（存在 %v）, want %d", userID, user.Quota, found, want)
	}
}

// fakeMiniMaxUpstream 起一个充当 MiniMax 上游的服务：文件上传返回文件 ID，voice_clone 返回试听
// 音频地址。
func fakeMiniMaxUpstream(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/files/upload":
			_, _ = w.Write([]byte("{\"file\":{\"file_id\":\"file-1\"},\"base_resp\":{\"status_code\":0}}"))
		case "/voice_clone":
			_, _ = w.Write([]byte("{\"demo_audio\":\"https://example.com/demo.mp3\",\"base_resp\":{\"status_code\":0}}"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// assertCustomVoiceVoiceReadFailureIsReported 试听的查重、确认报价与确认定制查询音色记录时数据库
// 出错：流程中止，返回给用户的提示不变，系统错误日志记下出错的流程与出错的原因。音色记录不存在时
// 提示与查询出错相同，系统错误日志里没有记录。
func assertCustomVoiceVoiceReadFailureIsReported(t *testing.T) {
	t.Helper()

	flow := prepareCustomVoiceDBErrorFlow(t, customVoiceClosedUpstream)
	fileHeader := customVoiceAudioFile(t)
	logs := testsupport.CaptureSysError(t)

	// 各条流程清理过期试听记录时先读一次音色表，查询音色记录是音色表上的第二次读取。
	confirmFlows := flow.confirmFlows(flow.voiceId)
	for _, step := range []struct {
		scene   string
		message string
		run     func() error
	}{
		{scene: "试听查重时", message: i18n.MsgCustomVoiceVoiceCheckFailed, run: func() error {
			return flow.preview(fileHeader, "voice-duplicate-check")
		}},
		{scene: "确认报价时", message: i18n.MsgCustomVoiceVoiceIdInvalid, run: confirmFlows[0]},
		{scene: "确认定制时", message: i18n.MsgCustomVoiceVoiceIdInvalid, run: confirmFlows[1]},
	} {
		stop := testsupport.FailReads(t, testsupport.NthReadOf("voices", 2))
		logs.Reset()
		err := step.run()
		stop()
		assertFlowFailure(t, step.scene+"查询音色记录出错", err, step.message, logs.String(), true)
	}

	for i, run := range flow.confirmFlows(flow.voiceId + "-missing") {
		scene := []string{"确认报价时", "确认定制时"}[i]
		logs.Reset()
		assertFlowFailure(t, scene+"音色记录不存在", run(), i18n.MsgCustomVoiceVoiceIdInvalid, logs.String(), false)
	}
}

// assertCustomVoiceConfirmUpdateFailureIsReported 确认定制时更新音色记录出错：已扣的额度退还给
// 用户，返回给用户的提示不变，系统错误日志记下出错的原因；数据库恢复之后确认定制成功。
func assertCustomVoiceConfirmUpdateFailureIsReported(t *testing.T) {
	t.Helper()

	flow := prepareCustomVoiceDBErrorFlow(t, customVoiceClosedUpstream)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, testsupport.TableOf("voices"))
	_, err := CustomVoiceConfirm(flow.c, flow.userID, flow.voiceId)
	stop()
	assertFlowFailure(t, "确认定制时更新音色记录出错", err, i18n.MsgCustomVoiceActivateFailedRefunded, logs.String(), true, "custom voice confirm")
	assertUserQuota(t, flow.userID, customVoiceUserQuota)

	logs.Reset()
	if _, err := CustomVoiceConfirm(flow.c, flow.userID, flow.voiceId); err != nil {
		t.Fatalf("数据库恢复之后确认定制出错: %v", err)
	}
	assertUserQuota(t, flow.userID, customVoiceUserQuota-customVoiceCharge)
	if text := logs.String(); text != "" {
		t.Errorf("数据库恢复之后确认定制的系统错误日志 = %q, want 为空", text)
	}
}

// assertCustomVoiceChargeFailureIsReported 确认定制的扣费与试听的扣费在查询余额、扣减余额出错时
// 中止：返回给用户的提示不变，系统错误日志记下出错的原因，用户的余额不变。
func assertCustomVoiceChargeFailureIsReported(t *testing.T) {
	t.Helper()

	flow := prepareCustomVoiceDBErrorFlow(t, customVoiceClosedUpstream)
	logs := testsupport.CaptureSysError(t)

	// scene 是用例里的说法，loggedAs 是系统错误日志里标明这条流程的文字。
	charges := []struct {
		scene    string
		loggedAs string
		charge   func() (int, error)
	}{
		{scene: "确认定制扣费", loggedAs: "custom voice confirm", charge: func() (int, error) {
			return chargeModelOnce(flow.c, flow.userID, 0, customVoiceBillingModel, "default")
		}},
		{scene: "试听扣费", loggedAs: "custom voice preview", charge: func() (int, error) {
			return chargePreviewTTS(flow.c, flow.userID, 0, customVoiceBillingModel, "default", "试听文本")
		}},
	}
	steps := []struct {
		scene   string
		message string
		inject  func() (stop func())
	}{
		{scene: "查询余额出错", message: i18n.MsgCustomVoiceQuotaQueryFailed, inject: func() func() {
			return testsupport.FailReads(t, testsupport.TableOf("users"))
		}},
		{scene: "扣减余额出错", message: i18n.MsgCustomVoiceChargeFailed, inject: func() func() {
			return testsupport.FailUpdates(t, testsupport.TableOf("users"))
		}},
	}
	for _, charge := range charges {
		for _, step := range steps {
			logs.Reset()
			stop := step.inject()
			quota, err := charge.charge()
			stop()

			scene := charge.scene + step.scene
			assertFlowFailure(t, scene, err, step.message, logs.String(), true, charge.loggedAs)
			if quota != 0 {
				t.Errorf("%s时扣减的额度 = %d, want 0", scene, quota)
			}
		}
		assertUserQuota(t, flow.userID, customVoiceUserQuota)
	}
}

// assertCustomVoiceChannelLookupFailureIsReported 试听解析上游渠道时数据库出错：流程中止，返回给
// 用户的提示不变，系统错误日志记下出错的原因；分组下没有可用渠道时提示相同，系统错误日志里
// 没有记录。
func assertCustomVoiceChannelLookupFailureIsReported(t *testing.T) {
	t.Helper()

	flow := prepareCustomVoiceDBErrorFlow(t, customVoiceClosedUpstream)
	logs := testsupport.CaptureSysError(t)
	fileHeader := customVoiceAudioFile(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("channels"))
	err := flow.preview(fileHeader, "voice-channel-lookup")
	stop()
	assertFlowFailure(t, "试听解析上游渠道时数据库出错", err, i18n.MsgCustomVoiceChannelNotFound, logs.String(), true)

	configmodel.GetMiniMaxSettings().CustomVoiceGroup = "group-without-channel"
	logs.Reset()
	assertFlowFailure(t, "分组下没有可用渠道", flow.preview(fileHeader, "voice-channel-lookup"),
		i18n.MsgCustomVoiceChannelNotFound, logs.String(), false)
}

// assertCustomVoicePreviewSaveFailureIsReported 试听的上游调用都成功之后写入「试听中」记录出错：
// 流程中止，返回给用户的提示不变，系统错误日志记下出错的原因；数据库恢复之后试听成功，库里
// 多出这条「试听中」记录。上游是用例自己的假上游。
func assertCustomVoicePreviewSaveFailureIsReported(t *testing.T) {
	t.Helper()

	overrideCustomVoiceSSRFSettingForTest(t)
	upstream := fakeMiniMaxUpstream(t)
	flow := prepareCustomVoiceDBErrorFlow(t, upstream.URL)
	flow.assertUpstreamIs(t, upstream.URL)
	fileHeader := customVoiceAudioFile(t)
	logs := testsupport.CaptureSysError(t)

	const voiceId = "voice-save-failed"
	stop := testsupport.FailCreates(t, testsupport.TableOf("voices"))
	err := flow.preview(fileHeader, voiceId)
	stop()
	assertFlowFailure(t, "试听写入记录出错", err, i18n.MsgCustomVoiceSaveFailed, logs.String(), true, "custom voice preview")

	logs.Reset()
	if err := flow.preview(fileHeader, voiceId); err != nil {
		t.Fatalf("数据库恢复之后试听出错: %v", err)
	}
	if text := logs.String(); text != "" {
		t.Errorf("数据库恢复之后试听的系统错误日志 = %q, want 为空", text)
	}
	var records int64
	if err := dbstore.DB.Model(&voicestore.Voice{}).Where("voice_id = ?", voiceId).Count(&records).Error; err != nil {
		t.Fatalf("统计试听中的音色记录失败: %v", err)
	}
	if records != 1 {
		t.Errorf("数据库恢复之后库里音色 %s 的记录数 = %d, want 1", voiceId, records)
	}
}

func TestCustomVoiceVoiceReadFailureIsReported(t *testing.T) {
	openCustomVoiceDBErrorTestDB(t)
	assertCustomVoiceVoiceReadFailureIsReported(t)
}

func TestCustomVoiceConfirmUpdateFailureIsReported(t *testing.T) {
	openCustomVoiceDBErrorTestDB(t)
	assertCustomVoiceConfirmUpdateFailureIsReported(t)
}

func TestCustomVoiceChargeFailureIsReported(t *testing.T) {
	openCustomVoiceDBErrorTestDB(t)
	assertCustomVoiceChargeFailureIsReported(t)
}

func TestCustomVoiceChannelLookupFailureIsReported(t *testing.T) {
	openCustomVoiceDBErrorTestDB(t)
	assertCustomVoiceChannelLookupFailureIsReported(t)
}

func TestCustomVoicePreviewSaveFailureIsReported(t *testing.T) {
	openCustomVoiceDBErrorTestDB(t)
	assertCustomVoicePreviewSaveFailureIsReported(t)
}
