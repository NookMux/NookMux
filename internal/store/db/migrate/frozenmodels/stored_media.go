// stored_media.go 是已存媒体模型 StoredMedia 与它用到的 LargeBlob 类型的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

import (
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// StoredMedia stores user-provided media bytes for the "multimodal auto convert
// to URL" feature (images and videos). These assets are intended for short-term
// tool access (e.g. image/video understanding MCP), and can be cleaned up via
// the existing log cleanup flow.
type StoredMedia struct {
	Id        string    `json:"id" gorm:"primaryKey;type:varchar(64)"`
	UserId    int       `json:"user_id" gorm:"index:idx_stored_media_user_type_sha,priority:1"`
	MediaType string    `json:"media_type" gorm:"type:varchar(16);index:idx_stored_media_user_type_sha,priority:2"`
	ChannelId int       `json:"channel_id"`
	CreatedAt int64     `json:"created_at" gorm:"bigint;index"`
	MimeType  string    `json:"mime_type" gorm:"type:varchar(255);default:''"`
	SizeBytes int       `json:"size_bytes" gorm:"default:0"`
	Sha256    string    `json:"sha256" gorm:"type:char(64);index:idx_stored_media_user_type_sha,priority:3"`
	Data      LargeBlob `json:"-" gorm:"not null"`
}

func (StoredMedia) TableName() string { return "stored_media" }

// LargeBlob is a cross-database "large binary" type.
//
// - MySQL:     LONGBLOB (up to 4GB)
// - PostgreSQL: BYTEA
// - SQLite:    BLOB
//
// This avoids MySQL's default BLOB (64KB) limitation for media storage while
// keeping the schema compatible across SQLite/MySQL/PostgreSQL.
type LargeBlob []byte

func (LargeBlob) GormDataType() string {
	return "large_blob"
}

func (LargeBlob) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	switch db.Dialector.Name() {
	case "mysql":
		return "LONGBLOB"
	case "postgres":
		return "BYTEA"
	case "sqlite":
		return "BLOB"
	default:
		return "BLOB"
	}
}
