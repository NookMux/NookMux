// vendor_meta.go 是厂商元数据模型（Model、Vendor）与 Model 的 gorm:"-" 字段引用的 BoundChannel 类型的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

import (
	"gorm.io/gorm"
)

type Model struct {
	Id               int            `json:"id"`
	ModelName        string         `json:"model_name" gorm:"size:128;not null;uniqueIndex:uk_model_name_delete_at,priority:1"`
	Description      string         `json:"description,omitempty" gorm:"type:text"`
	Icon             string         `json:"icon,omitempty" gorm:"type:varchar(128)"`
	Tags             string         `json:"tags,omitempty" gorm:"type:varchar(255)"`
	VendorID         int            `json:"vendor_id,omitempty" gorm:"index"`
	Endpoints        string         `json:"endpoints,omitempty" gorm:"type:text"`
	ContextLength    int            `json:"context_length,omitempty" gorm:"default:0"`
	MaxOutputTokens  int            `json:"max_output_tokens,omitempty" gorm:"default:0"`
	InputModalities  []string       `json:"input_modalities,omitempty" gorm:"serializer:json;type:text"`
	OutputModalities []string       `json:"output_modalities,omitempty" gorm:"serializer:json;type:text"`
	Capabilities     []string       `json:"capabilities,omitempty" gorm:"serializer:json;type:text"`
	KnowledgeCutoff  string         `json:"knowledge_cutoff,omitempty" gorm:"type:varchar(32)"`
	ReleaseDate      string         `json:"release_date,omitempty" gorm:"type:varchar(32)"`
	ParameterCount   string         `json:"parameter_count,omitempty" gorm:"type:varchar(64)"`
	Status           int            `json:"status" gorm:"default:1"`
	SyncOfficial     int            `json:"-" gorm:"default:1"`
	CreatedTime      int64          `json:"created_time" gorm:"bigint"`
	UpdatedTime      int64          `json:"updated_time" gorm:"bigint"`
	DeletedAt        gorm.DeletedAt `json:"-" gorm:"index;uniqueIndex:uk_model_name_delete_at,priority:2"`

	BoundChannels []BoundChannel `json:"bound_channels,omitempty" gorm:"-"`
	EnableGroups  []string       `json:"enable_groups,omitempty" gorm:"-"`
	QuotaTypes    []int          `json:"quota_types,omitempty" gorm:"-"`
	NameRule      int            `json:"name_rule" gorm:"default:0"`

	MatchedModels []string `json:"matched_models,omitempty" gorm:"-"`
	MatchedCount  int      `json:"matched_count,omitempty" gorm:"-"`
}

type Vendor struct {
	Id                int            `json:"id"`
	Name              string         `json:"name" gorm:"size:128;not null;uniqueIndex:uk_vendor_name_delete_at,priority:1"`
	Description       string         `json:"description,omitempty" gorm:"type:text"`
	Icon              string         `json:"icon,omitempty" gorm:"type:varchar(128)"`
	DataRetentionDays *int           `json:"data_retention_days,omitempty"`
	TrainingOptOut    *bool          `json:"training_opt_out,omitempty"`
	Status            int            `json:"status" gorm:"default:1"`
	CreatedTime       int64          `json:"created_time" gorm:"bigint"`
	UpdatedTime       int64          `json:"updated_time" gorm:"bigint"`
	DeletedAt         gorm.DeletedAt `json:"-" gorm:"index;uniqueIndex:uk_vendor_name_delete_at,priority:2"`
}

type BoundChannel struct {
	Name string `json:"name"`
	Type int    `json:"type"`
}
