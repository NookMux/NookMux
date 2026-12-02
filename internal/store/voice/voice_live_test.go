package voicestore_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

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
