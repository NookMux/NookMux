package vendormetastore

import (
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Vendor 用于存储供应商信息，供模型引用
// Name 唯一，用于在模型中关联
// Icon 采用 @lobehub/icons 的图标名，前端可直接渲染
// Status 预留字段，1 表示启用
// 本表同样遵循 3NF 设计范式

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

// Insert 创建新的供应商记录
func (v *Vendor) Insert() error {
	now := common.GetTimestamp()
	v.CreatedTime = now
	v.UpdatedTime = now
	return dbstore.DB.Create(v).Error
}

// IsVendorNameDuplicated 检查供应商名称是否重复（排除自身 ID）
func IsVendorNameDuplicated(id int, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	var cnt int64
	err := dbstore.DB.Model(&Vendor{}).Where("? = ? AND ? <> ?", clause.Column{Name: "name"}, name, clause.Column{Name: "id"}, id).Count(&cnt).Error
	return cnt > 0, err
}

// Update 按主键把供应商的全部数据列写成 v 当前的取值，零值同样写入，更新时间取当前时刻；
// 供应商不在库里或已软删除时不写入任何行。
func (v *Vendor) Update() error {
	v.UpdatedTime = common.GetTimestamp()
	return dbstore.DB.Model(&Vendor{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: v.Id}).
		Select("name", "description", "icon", "data_retention_days", "training_opt_out", "status", "updated_time").
		Updates(v).Error
}

// Delete 软删除供应商，条件是主键等于 v.Id。
func (v *Vendor) Delete() error {
	return dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: v.Id}).Delete(&Vendor{}).Error
}

// GetVendorByID 根据 ID 获取供应商
func GetVendorByID(id int) (*Vendor, error) {
	var v Vendor
	err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&v).Error
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// GetAllVendors 获取全部供应商（分页）
func GetAllVendors(offset int, limit int) ([]*Vendor, error) {
	var vendors []*Vendor
	err := dbstore.DB.Offset(offset).Limit(limit).Find(&vendors).Error
	return vendors, err
}

// GetVendorByName 按名称取出供应商，没有这个名称的供应商时返回 dbstore.ErrNotFound。
func GetVendorByName(name string) (*Vendor, error) {
	var v Vendor
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).First(&v).Error; err != nil {
		return nil, err
	}
	return &v, nil
}

// GetVendorsByIDs 按主键集合取出供应商。IN 列表按 dbstore.MaxInListItems 分块查询；
// ids 为空时不触库。
func GetVendorsByIDs(ids []int) ([]Vendor, error) {
	var vendors []Vendor
	for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
		var found []Vendor
		if err := dbstore.DB.Where("? IN ?", clause.Column{Name: "id"}, chunk).Find(&found).Error; err != nil {
			return nil, err
		}
		vendors = append(vendors, found...)
	}
	return vendors, nil
}

// CountAllVendors 统计未删除的供应商总数。
func CountAllVendors() (int64, error) {
	var total int64
	err := dbstore.DB.Model(&Vendor{}).Count(&total).Error
	return total, err
}

// SearchVendors 按关键字搜索供应商
func SearchVendors(keyword string, offset int, limit int) ([]*Vendor, int64, error) {
	db := dbstore.DB.Model(&Vendor{})
	if keyword != "" {
		like := "%" + dbstore.EscapeLike(keyword) + "%"
		db = db.Where("? LIKE ? ESCAPE '!'", clause.Column{Name: "name"}, like)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var vendors []*Vendor
	if err := db.Offset(offset).Limit(limit).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Find(&vendors).Error; err != nil {
		return nil, 0, err
	}
	return vendors, total, nil
}
