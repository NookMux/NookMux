package dbstore_test

import (
	"errors"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// insertIgnoreTimeKeyRow 的 Key 是一个时间列：非空、带唯一索引，符合 InsertIgnore 对 Key 的要求。列是微秒精度的时间列。
type insertIgnoreTimeKeyRow struct {
	Id   int64     `gorm:"primaryKey"`
	Code string    `gorm:"column:code;type:varchar(32);not null"`
	At   time.Time `gorm:"column:at;type:timestamp(6);not null;uniqueIndex:uk_insert_ignore_time_key_at"`
	Note string    `gorm:"column:note;type:varchar(64)"`
}

func (insertIgnoreTimeKeyRow) TableName() string { return "dbstore_insert_ignore_time_key_rows" }

// insertIgnoreTextTimeKeyRow 与 insertIgnoreTimeKeyRow 是同一张表，只是时间列的声明类型不带精度。SQLite 的驱动只把声明类型
// 恰为 timestamp 的文本列读成时间，所以 SQLite 上的表用它建。
type insertIgnoreTextTimeKeyRow struct {
	Id   int64     `gorm:"primaryKey"`
	Code string    `gorm:"column:code;type:varchar(32);not null"`
	At   time.Time `gorm:"column:at;type:timestamp;not null;uniqueIndex:uk_insert_ignore_time_key_at"`
	Note string    `gorm:"column:note;type:varchar(64)"`
}

func (insertIgnoreTextTimeKeyRow) TableName() string { return "dbstore_insert_ignore_time_key_rows" }

// TestLiveInsertIgnoreTimeKey Key 含时间列时时间键按微秒写入与核对：取值带着微秒以下的尾数（这里是
// 纳秒）时，写入的值截到微秒，事后核对认得出这个 key。两种取值各一行：一行截到微秒，一行带纳秒尾数；期望
// 两行都在表里、返回 nil。
func TestLiveInsertIgnoreTimeKey(t *testing.T) {
	model := any(&insertIgnoreTimeKeyRow{})
	if currentKind(t) == dialect.SQLite {
		model = &insertIgnoreTextTimeKeyRow{}
	}
	handle := openLiveHandle(t, model)
	base := time.Now().Truncate(time.Microsecond)
	rows := []insertIgnoreTimeKeyRow{
		{Code: "micro", At: base, Note: "n1"},
		{Code: "nano", At: base.Add(time.Second + 123456789*time.Nanosecond), Note: "n2"},
	}
	err := handle.InsertIgnore(&rows, []string{"at"})
	var count int64
	if err := handle.Model(model).Count(&count).Error; err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if err != nil {
		t.Errorf("两行都符合 Key 的要求，InsertIgnore 却返回 %v（是否 ErrInsertIgnoreIncomplete: %v）；表里 %d 行，want 2 行",
			err, errors.Is(err, dbstore.ErrInsertIgnoreIncomplete), count)
	} else if count != 2 {
		t.Errorf("InsertIgnore 返回 nil，表里却只有 %d 行，want 2 行", count)
	}
}
