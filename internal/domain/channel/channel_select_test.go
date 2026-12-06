package channel_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config"
	domainchannel "github.com/NookMux/NookMux/internal/domain/channel"
	channelconstant "github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// probeModel 是探针渠道在各分组下提供的模型。
	probeModel = "channel-select-probe"
	// probeUserGroup 是探针用户的分组，它同时是自动分组里的第二个分组。
	probeUserGroup = "channel-select-probe-user"
)

// errAbilityReadFailed 是故障注入让渠道能力查询失败时返回的错误。
var errAbilityReadFailed = errors.New("注入的渠道能力查询错误")

// openChannelSelectTestDB 用临时文件上的 SQLite 库替换主库与日志库句柄，建出渠道与能力表；
// 测试结束时关闭连接并复原各句柄。
func openChannelSelectTestDB(t *testing.T) {
	t.Helper()

	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channel-select.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := db.AutoMigrate(&channelstore.Channel{}, &channelstore.Ability{}); err != nil {
		t.Fatalf("迁移 SQLite 测试库失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB, dbstore.LOG_DB = handle, handle

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
	})
}

// selectChannelsFromDatabase 让渠道选择走数据库查询，测试结束时复原内存缓存开关。
func selectChannelsFromDatabase(t *testing.T) {
	t.Helper()

	previousMemoryCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = previousMemoryCache })
}

// useAutoGroups 把自动分组设为 groups，测试结束后复原。
func useAutoGroups(t *testing.T, groups ...string) {
	t.Helper()

	previous := config.AutoGroups2JsonString()
	encoded, err := jsonx.Marshal(groups)
	if err != nil {
		t.Fatalf("编码自动分组 %v 失败: %v", groups, err)
	}
	if err := config.UpdateAutoGroupsByJsonString(string(encoded)); err != nil {
		t.Fatalf("设置自动分组 %v 失败: %v", groups, err)
	}
	t.Cleanup(func() {
		if err := config.UpdateAutoGroupsByJsonString(previous); err != nil {
			t.Errorf("复原自动分组失败: %v", err)
		}
	})
}

// seedProbeChannel 以 map 行写入一个启用的渠道及其在 group 下提供 probeModel 的能力，返回渠道主键。
func seedProbeChannel(t *testing.T, name, group string) int {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         channelconstant.ChannelTypeOpenAI,
		"key":          "sk-channel-select-probe",
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"weight":       0,
		"priority":     0,
		"auto_ban":     1,
		"models":       probeModel,
		"group":        group,
		"base_url":     "http://127.0.0.1:1",
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      group,
		"model":      probeModel,
		"channel_id": ids[0],
		"enabled":    true,
		"priority":   0,
		"weight":     0,
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 的能力失败: %v", name, err)
	}
	return ids[0]
}

// newProbeRetryParam 构造 auto 令牌分组下的首次选渠道参数，用户分组为 probeUserGroup。
func newProbeRetryParam(model string) *domainchannel.RetryParam {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	httpapi.SetContextKey(c, common.ContextKeyUserGroup, probeUserGroup)
	return &domainchannel.RetryParam{
		Ctx:         c,
		TokenGroup:  "auto",
		ModelName:   model,
		Retry:       common.GetPointer(0),
		RelayFormat: relayconstant.RelayFormatOpenAI,
	}
}

// failAbilityReads 让对 abilities 表的读取在执行前即以 errAbilityReadFailed 失败，
// 返回的函数撤销注入，测试结束时也会撤销。
func failAbilityReads(t *testing.T) (stop func()) {
	t.Helper()

	queries := dbstore.DB.Callback().Query()
	name := "channeltest:fail_ability_reads"
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" {
			_ = tx.AddError(errAbilityReadFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once atomic.Bool
	stop = func() {
		if once.CompareAndSwap(false, true) {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		}
	}
	t.Cleanup(stop)
	return stop
}

// assertAutoGroupSelectionReturnsStoreError auto 分组逐组选渠道时，渠道查询失败按错误返回：
// 不被当成「该分组无可用渠道」而跳到下一个分组，也不改动跨分组重试的进度。
// 分组确实没有可用渠道的模型照常返回空渠道。
func assertAutoGroupSelectionReturnsStoreError(t *testing.T) {
	t.Helper()

	defaultChannelID := seedProbeChannel(t, "channel-select-default", "default")
	seedProbeChannel(t, "channel-select-probe", probeUserGroup)

	// 两个分组都没有该模型的渠道：返回空渠道，不带错误
	channel, group, err := domainchannel.CacheGetRandomSatisfiedChannel(newProbeRetryParam("channel-select-missing"))
	if channel != nil || err != nil || group != "auto" {
		t.Fatalf("各分组都没有该模型的渠道: channel = %v, group = %q, err = %v, want 空渠道、auto、无错误", channel, group, err)
	}

	// 第一个分组有渠道：选中它
	channel, group, err = domainchannel.CacheGetRandomSatisfiedChannel(newProbeRetryParam(probeModel))
	if err != nil || channel == nil || channel.Id != defaultChannelID || group != "default" {
		t.Fatalf("auto 选渠道: channel = %v, group = %q, err = %v, want 分组 default 的渠道 %d", channel, group, err, defaultChannelID)
	}

	// 渠道查询失败：返回查询错误与空渠道，跨分组重试的进度保持原样
	stop := failAbilityReads(t)
	param := newProbeRetryParam(probeModel)
	channel, group, err = domainchannel.CacheGetRandomSatisfiedChannel(param)
	if !errors.Is(err, errAbilityReadFailed) || channel != nil {
		t.Fatalf("渠道查询失败时选渠道: channel = %v, err = %v, want 空渠道与查询错误 %v", channel, err, errAbilityReadFailed)
	}
	if want := "auto"; group != want {
		t.Errorf("渠道查询失败时返回的分组 = %q, want %q", group, want)
	}
	if _, exists := httpapi.GetContextKey(param.Ctx, common.ContextKeyAutoGroupIndex); exists {
		t.Errorf("渠道查询失败后仍推进了 auto 分组的进度")
	}

	// 故障排除后照常选中渠道
	stop()
	channel, group, err = domainchannel.CacheGetRandomSatisfiedChannel(newProbeRetryParam(probeModel))
	if err != nil || channel == nil || channel.Id != defaultChannelID || group != "default" {
		t.Fatalf("故障排除后 auto 选渠道: channel = %v, group = %q, err = %v, want 分组 default 的渠道 %d", channel, group, err, defaultChannelID)
	}
}

func TestCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	openChannelSelectTestDB(t)
	selectChannelsFromDatabase(t)
	useAutoGroups(t, "default", probeUserGroup)
	assertAutoGroupSelectionReturnsStoreError(t)
}

// failAbilityReadsFrom 让对 abilities 表的第 from 次（从 1 计）及之后的读取在执行前以
// errAbilityReadFailed 失败，返回的函数撤销注入，测试结束时也会撤销。作为子查询被拼进
// 其它语句的空跑（DryRun）不算一次读取：让它失败只会让外层语句拼出空的括号。
func failAbilityReadsFrom(t *testing.T, from int64) (stop func()) {
	t.Helper()

	var seen atomic.Int64
	queries := dbstore.DB.Callback().Query()
	name := "channeltest:fail_ability_reads_from"
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" && !tx.DryRun && seen.Add(1) >= from {
			_ = tx.AddError(errAbilityReadFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once atomic.Bool
	stop = func() {
		if once.CompareAndSwap(false, true) {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		}
	}
	t.Cleanup(stop)
	return stop
}

// assertAutoGroupSelectionReturnsStoreErrorOfLaterGroup 前面的分组确实没有可用渠道、轮到后面的分组
// 才查询失败：同样按查询错误返回，跨分组重试的进度停在发生错误的分组上。
func assertAutoGroupSelectionReturnsStoreErrorOfLaterGroup(t *testing.T) {
	t.Helper()

	selectChannelsFromDatabase(t)
	useAutoGroups(t, "default", probeUserGroup)
	laterChannelID := seedProbeChannel(t, "channel-select-later", probeUserGroup)

	// 只有第二个分组提供该模型：第一个分组查询成功但没有渠道
	channel, group, err := domainchannel.CacheGetRandomSatisfiedChannel(newProbeRetryParam(probeModel))
	if err != nil || channel == nil || channel.Id != laterChannelID || group != probeUserGroup {
		t.Fatalf("auto 选到后一个分组: channel = %v, group = %q, err = %v, want 分组 %s 的渠道 %d", channel, group, err, probeUserGroup, laterChannelID)
	}

	// 第二个分组的查询失败：返回空渠道与查询错误
	stop := failAbilityReadsFrom(t, 2)
	param := newProbeRetryParam(probeModel)
	channel, group, err = domainchannel.CacheGetRandomSatisfiedChannel(param)
	stop()
	if !errors.Is(err, errAbilityReadFailed) || channel != nil {
		t.Fatalf("后一个分组查询失败时选渠道: channel = %v, err = %v, want 空渠道与查询错误 %v", channel, err, errAbilityReadFailed)
	}
	if want := "auto"; group != want {
		t.Errorf("后一个分组查询失败时返回的分组 = %q, want %q", group, want)
	}
	// 进度停在发生错误的分组：下一次从它继续，不再重复扫描没有渠道的分组
	if got, exists := httpapi.GetContextKey(param.Ctx, common.ContextKeyAutoGroupIndex); !exists || got != 1 {
		t.Errorf("后一个分组查询失败后的 auto 分组进度 = %v (exists = %v), want 1", got, exists)
	}
}

func TestCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreErrorOfLaterGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	openChannelSelectTestDB(t)
	assertAutoGroupSelectionReturnsStoreErrorOfLaterGroup(t)
}
