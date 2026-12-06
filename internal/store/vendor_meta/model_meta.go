package vendormetastore

import (
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
	"strings"
)

const (
	NameRuleExact = iota
	NameRulePrefix
	NameRuleContains
	NameRuleSuffix
)

type BoundChannel struct {
	Name string `json:"name"`
	Type int    `json:"type"`
}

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

func (mi *Model) Insert() error {
	now := common.GetTimestamp()
	mi.CreatedTime = now
	mi.UpdatedTime = now
	return dbstore.DB.CreateExact(mi)
}

func IsModelNameDuplicated(id int, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	var cnt int64
	err := dbstore.DB.Model(&Model{}).Where("? = ? AND ? <> ?", clause.Column{Name: "model_name"}, name, clause.Column{Name: "id"}, id).Count(&cnt).Error
	return cnt > 0, err
}

// Update 按主键把模型的全部数据列写成 mi 当前的取值，零值同样写入，更新时间取当前时刻；
// 模型不在库里或已软删除时不写入任何行。
func (mi *Model) Update() error {
	mi.UpdatedTime = common.GetTimestamp()
	return dbstore.DB.Model(&Model{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: mi.Id}).
		Select("model_name", "description", "icon", "tags", "vendor_id", "endpoints", "context_length", "max_output_tokens", "input_modalities", "output_modalities", "capabilities", "knowledge_cutoff", "release_date", "parameter_count", "status", "sync_official", "name_rule", "updated_time").
		Updates(mi).Error
}

// Delete 软删除模型，条件是主键等于 mi.Id。
func (mi *Model) Delete() error {
	return dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: mi.Id}).Delete(&Model{}).Error
}

func GetVendorModelCounts() (map[int64]int64, error) {
	var stats []struct {
		VendorID int64
		Count    int64
	}
	if err := dbstore.DB.Model(&Model{}).
		Select("? as ?, count(*) as ?", clause.Column{Name: "vendor_id"}, clause.Column{Name: "vendor_id"}, clause.Column{Name: "count"}).
		Group("vendor_id").
		Scan(&stats).Error; err != nil {
		return nil, err
	}
	m := make(map[int64]int64, len(stats))
	for _, s := range stats {
		m[s.VendorID] = s.Count
	}
	return m, nil
}

func GetAllModels(offset int, limit int) ([]*Model, error) {
	var models []*Model
	err := dbstore.DB.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Offset(offset).Limit(limit).Find(&models).Error
	return models, err
}

// GetModelByID 按主键取出模型，模型不存在或已软删除时返回 dbstore.ErrNotFound。
func GetModelByID(id int) (*Model, error) {
	var model Model
	if err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&model).Error; err != nil {
		return nil, err
	}
	return &model, nil
}

// GetModelByName 按模型名取出模型，没有这个名字的模型时返回 dbstore.ErrNotFound。
func GetModelByName(name string) (*Model, error) {
	var model Model
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: name}).First(&model).Error; err != nil {
		return nil, err
	}
	return &model, nil
}

// GetSyncableModelsByNames 取出名字在 names 里、且允许同步上游信息的模型（sync_official 非 0）。
// names 里重复的名称只查询一次；IN 列表按 dbstore.MaxInListItems 分块查询，names 为空时不触库。
func GetSyncableModelsByNames(names []string) ([]Model, error) {
	var models []Model
	for _, chunk := range lo.Chunk(lo.Uniq(names), dbstore.MaxInListItems) {
		var found []Model
		if err := dbstore.DB.Where("? IN ? AND ? <> ?", clause.Column{Name: "model_name"}, chunk, clause.Column{Name: "sync_official"}, 0).Find(&found).Error; err != nil {
			return nil, err
		}
		models = append(models, found...)
	}
	return models, nil
}

// ListEnabledModels 取出全部启用的模型（status 为 1）。
func ListEnabledModels() ([]Model, error) {
	var models []Model
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: 1}).Find(&models).Error
	return models, err
}

// CountAllModels 统计未删除的模型总数。
func CountAllModels() (int64, error) {
	var total int64
	err := dbstore.DB.Model(&Model{}).Count(&total).Error
	return total, err
}

// UpdateModelStatus 只把 id 所指模型的状态改成 status。
func UpdateModelStatus(id int, status int) error {
	return dbstore.DB.Model(&Model{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("status", status).Error
}

func MatchModelMeta(modelName string, models []Model) *Model {
	for i := range models {
		if models[i].NameRule == NameRuleExact && models[i].ModelName == modelName {
			return &models[i]
		}
	}
	for i := range models {
		if models[i].NameRule == NameRulePrefix && strings.HasPrefix(modelName, models[i].ModelName) {
			return &models[i]
		}
	}
	for i := range models {
		if models[i].NameRule == NameRuleContains && strings.Contains(modelName, models[i].ModelName) {
			return &models[i]
		}
	}
	for i := range models {
		if models[i].NameRule == NameRuleSuffix && strings.HasSuffix(modelName, models[i].ModelName) {
			return &models[i]
		}
	}
	return nil
}

// GetBoundChannelsByModelsMap 返回每个模型名对应的渠道：提供该模型且能力已启用的渠道，同一渠道
// 在同一模型下只出现一次。IN 列表按 dbstore.MaxInListItems 分块查询；modelNames 为空时不触库。
func GetBoundChannelsByModelsMap(modelNames []string) (map[string][]BoundChannel, error) {
	result := make(map[string][]BoundChannel)
	if len(modelNames) == 0 {
		return result, nil
	}
	type row struct {
		Model string
		Name  string
		Type  int
	}
	// model 是达梦的保留字：列 abilities.model 与它的别名都经 clause.Column 交给方言
	// 引用，不直接拼进语句。
	for _, chunk := range lo.Chunk(modelNames, dbstore.MaxInListItems) {
		var rows []row
		err := dbstore.DB.Table("channels").
			// 去重标记在 Select 时写入子句，所以 Distinct 先于 Select。
			Distinct().
			Select("? as ?, ? as ?, ? as ?",
				clause.Column{Table: "abilities", Name: "model"}, clause.Column{Name: "model"},
				clause.Column{Table: "channels", Name: "name"}, clause.Column{Name: "name"},
				clause.Column{Table: "channels", Name: "type"}, clause.Column{Name: "type"}).
			Joins("JOIN ? ON ? = ?", clause.Table{Name: "abilities"}, clause.Column{Table: "abilities", Name: "channel_id"}, clause.Column{Table: "channels", Name: "id"}).
			Where("? IN ? AND ? = ?",
				clause.Column{Table: "abilities", Name: "model"}, chunk, clause.Column{Table: "abilities", Name: "enabled"}, true).
			Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			result[r.Model] = append(result[r.Model], BoundChannel{Name: r.Name, Type: r.Type})
		}
	}
	return result, nil
}

func SearchModels(keyword string, vendor string, offset int, limit int) ([]*Model, int64, error) {
	var models []*Model
	db := dbstore.DB.Model(&Model{})
	if keyword != "" {
		like := "%" + dbstore.EscapeLike(keyword) + "%"
		db = db.Where("? LIKE ? ESCAPE '!' OR ? LIKE ? ESCAPE '!'", clause.Column{Name: "model_name"}, like, clause.Column{Name: "tags"}, like)
	}
	if vendor != "" {
		if vid, err := strconv.Atoi(vendor); err == nil {
			db = db.Where("? = ?", clause.Column{Table: "models", Name: "vendor_id"}, vid)
		} else {
			db = db.Joins("JOIN ? ON ? = ?", clause.Table{Name: "vendors"}, clause.Column{Table: "vendors", Name: "id"}, clause.Column{Table: "models", Name: "vendor_id"}).
				Where("? LIKE ? ESCAPE '!'", clause.Column{Table: "vendors", Name: "name"}, "%"+dbstore.EscapeLike(vendor)+"%")
		}
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := db.Order(clause.OrderByColumn{Column: clause.Column{Table: "models", Name: "id"}, Desc: true}).Offset(offset).Limit(limit).Find(&models).Error; err != nil {
		return nil, 0, err
	}
	return models, total, nil
}
