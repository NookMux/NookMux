package voicestore_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	channelconstant "github.com/NookMux/NookMux/internal/domain/channel/constant"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"gorm.io/gorm"
)

// voiceDeleteBatchSize 是清理过期试听记录时每条语句删除的行数上限。
const voiceDeleteBatchSize = dbstore.DefaultDeleteBatchSize

// bootVoiceStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootVoiceStore(t *testing.T) {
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

// insertVoiceRow 以 map 行写入一条音色记录：类型为 voiceType，创建与更新时间都是 createdAt。
func insertVoiceRow(t *testing.T, voiceId, voiceType string, createdAt int64) {
	t.Helper()

	row := map[string]any{
		"type":          voiceType,
		"operator_id":   1,
		"operator_kind": "user",
		"voice_id":      voiceId,
		"created_at":    createdAt,
		"updated_at":    createdAt,
	}
	if err := dbstore.DB.Model(&voicestore.Voice{}).Create(row).Error; err != nil {
		t.Fatalf("写入音色 %s 失败: %v", voiceId, err)
	}
}

// remainingVoiceIds 返回库里全部音色的对外音色 ID，按字典序。
func remainingVoiceIds(t *testing.T) []string {
	t.Helper()

	var ids []string
	if err := dbstore.DB.Model(&voicestore.Voice{}).Order("voice_id").Pluck("voice_id", &ids).Error; err != nil {
		t.Fatalf("读取剩余音色失败: %v", err)
	}
	return ids
}

// TestLiveDeleteExpiredVoicePreviewsDeletesInBoundedBatches 过期试听记录的清理按主键分批
// 删除：每条语句最多动 voiceDeleteBatchSize 行，恰好满 cutoff 的试听记录与已创建的记录不受影响。
func TestLiveDeleteExpiredVoicePreviewsDeletesInBoundedBatches(t *testing.T) {
	bootVoiceStore(t)

	const expired = 2*voiceDeleteBatchSize + 50
	cutoff := time.Now().Unix() - 7*24*3600
	for i := 0; i < expired; i++ {
		insertVoiceRow(t, fmt.Sprintf("expired-%03d", i), voicestore.VoiceTypePreview, cutoff-1)
	}
	insertVoiceRow(t, "boundary-preview", voicestore.VoiceTypePreview, cutoff)
	insertVoiceRow(t, "created-old", voicestore.VoiceTypeCreated, cutoff-1)

	recorded := recordVoiceDeletes(t)

	deleted, err := voicestore.DeleteExpiredVoicePreviews(cutoff)
	if err != nil {
		t.Fatalf("DeleteExpiredVoicePreviews 失败: %v", err)
	}
	if deleted != expired {
		t.Errorf("删除的行数 = %d, want %d", deleted, expired)
	}
	if got, want := recorded.take(), []int64{voiceDeleteBatchSize, voiceDeleteBatchSize, 50}; !slices.Equal(got, want) {
		t.Errorf("各条 DELETE 语句影响的行数 = %v, want %v", got, want)
	}
	if got, want := remainingVoiceIds(t), []string{"boundary-preview", "created-old"}; !slices.Equal(got, want) {
		t.Errorf("剩余音色 = %q, want %q", got, want)
	}

	// 范围内已无可删的行：不发出任何删除语句。
	deleted, err = voicestore.DeleteExpiredVoicePreviews(cutoff)
	if err != nil || deleted != 0 {
		t.Fatalf("再次清理: deleted = %d, err = %v, want 0、无错误", deleted, err)
	}
	if got := recorded.take(); len(got) != 0 {
		t.Errorf("再次清理仍发出了 %d 条 DELETE 语句", len(got))
	}
}

// statementRows 按执行顺序记录同一张表上每条 DELETE 语句影响的行数。
type statementRows struct {
	mu   sync.Mutex
	rows []int64
}

// take 返回到目前为止记录到的各行数，并清空记录。
func (r *statementRows) take() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	rows := r.rows
	r.rows = nil
	return rows
}

// recordVoiceDeletes 记录 voices 表上每条 DELETE 语句影响的行数。
func recordVoiceDeletes(t *testing.T) *statementRows {
	t.Helper()

	recorded := &statementRows{}
	err := dbstore.DB.Callback().Delete().After("gorm:delete").Register("voicestore_test:record_voice_deletes", func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != "voices" {
			return
		}
		recorded.mu.Lock()
		recorded.rows = append(recorded.rows, tx.RowsAffected)
		recorded.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("注册 DELETE 语句记录回调失败: %v", err)
	}
	return recorded
}

// voiceIdsOf 取出音色记录的对外音色 ID。
func voiceIdsOf(items []*voicestore.Voice) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.VoiceId)
	}
	return ids
}

// TestLiveListVoicesMatchesVoiceIdLiterally 音色 ID 的模糊匹配按字面子串进行：过滤词里的 %、_ 与 !
// 都是普通字符，不当通配符或转义符用。
func TestLiveListVoicesMatchesVoiceIdLiterally(t *testing.T) {
	bootVoiceStore(t)

	for _, voiceId := range []string{"ab_cd", "abXcd", "a!b", "axb", "a%b"} {
		insertVoiceRow(t, voiceId, voicestore.VoiceTypeCreated, 1)
	}

	for _, tc := range []struct {
		label, keyword, want string
	}{
		{"过滤词里的 _", "ab_cd", "ab_cd"},
		{"过滤词里的 !", "a!b", "a!b"},
		{"过滤词里的 %", "a%b", "a%b"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			result, err := voicestore.ListVoices(voicestore.VoiceListParams{VoiceId: tc.keyword, Page: 1, PageSize: 10})
			if err != nil {
				t.Fatalf("ListVoices 失败: %v", err)
			}
			if got, want := voiceIdsOf(result.Items), []string{tc.want}; !slices.Equal(got, want) || result.Total != 1 {
				t.Errorf("按 %q 过滤: 总数 = %d、音色 = %q, want 1、%q", tc.keyword, result.Total, got, want)
			}
		})
	}
}

// TestLiveEnabledMiniMaxChannelForGroup 按分组取启用的 MiniMax 渠道：分组列表包含该分组、类型为
// MiniMax 且启用的渠道才是候选；分组下没有这样的渠道时返回 dbstore.ErrNotFound。
func TestLiveEnabledMiniMaxChannelForGroup(t *testing.T) {
	bootVoiceStore(t)

	seed := func(name string, channelType int, group string, status int) {
		t.Helper()
		if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
			"type":   channelType,
			"key":    "sk-" + name,
			"name":   name,
			"status": status,
			"models": "voice-channel-model",
			"group":  group,
		}).Error; err != nil {
			t.Fatalf("写入渠道 %s 失败: %v", name, err)
		}
	}
	// vip 分组里只有 voice-channel-enabled 同时满足类型与启用状态：voice-channel-disabled 已停用，
	// voice-channel-openai 类型不符；voice-channel-default 不在 vip 分组
	const enabledName = "voice-channel-enabled"
	seed(enabledName, channelconstant.ChannelTypeMiniMax, "default,vip", common.ChannelStatusEnabled)
	seed("voice-channel-disabled", channelconstant.ChannelTypeMiniMax, "vip", common.ChannelStatusManuallyDisabled)
	seed("voice-channel-openai", channelconstant.ChannelTypeOpenAI, "vip", common.ChannelStatusEnabled)
	seed("voice-channel-default", channelconstant.ChannelTypeMiniMax, "default", common.ChannelStatusEnabled)

	channel, err := voicestore.GetEnabledMiniMaxChannelForGroup("vip")
	if err != nil || channel == nil || channel.Name != enabledName {
		t.Errorf("vip 分组下启用的 MiniMax 渠道 = %+v, err = %v, want %s", channel, err, enabledName)
	}
	channel, err = voicestore.GetEnabledMiniMaxChannelForGroup("nobody")
	if !errors.Is(err, dbstore.ErrNotFound) || channel != nil {
		t.Errorf("分组 nobody 下取启用的 MiniMax 渠道: channel = %+v, err = %v, want nil 与 %v", channel, err, dbstore.ErrNotFound)
	}
}
