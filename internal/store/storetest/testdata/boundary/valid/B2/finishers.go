package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

type row struct {
	ID   int
	Name string
}

// 设计放行的 GORM 收尾方法：句柄没有遮蔽它们，资源包在句柄上直接调用，返回的 GORM 连接只用来取
// Error 与 RowsAffected。
func finishers(h *dbstore.Handle) error {
	var (
		list   []row
		one    row
		names  []string
		total  int64
		amount float64
	)
	if err := h.Create(&row{Name: "a"}).Error; err != nil {
		return err
	}
	if err := h.Save(&row{ID: 1, Name: "b"}).Error; err != nil {
		return err
	}
	if err := h.Where("id = ?", 1).Delete(&row{}).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Where("id = ?", 1).Update("name", "c").Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Where("id = ?", 1).Updates(map[string]any{"name": "d"}).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Where("id = ?", 1).UpdateColumn("name", "e").Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Where("id = ?", 1).UpdateColumns(map[string]any{"name": "f"}).Error; err != nil {
		return err
	}
	if err := h.Where("id = ?", 1).First(&one).Error; err != nil {
		return err
	}
	if err := h.Take(&one).Error; err != nil {
		return err
	}
	if err := h.Last(&one).Error; err != nil {
		return err
	}
	if err := h.Find(&list).Error; err != nil {
		return err
	}
	if err := h.Where(row{Name: "g"}).FirstOrInit(&one).Error; err != nil {
		return err
	}
	if err := h.Where(row{Name: "h"}).FirstOrCreate(&one).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Select("COALESCE(SUM(id), 0)").Scan(&amount).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Pluck("name", &names).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Count(&total).Error; err != nil {
		return err
	}
	result := h.Where("id > ?", 0).Find(&list)
	return result.Error
}

// RowsAffected 是设计放行的 GORM 字段：从收尾方法返回的连接上读取。
func affected(h *dbstore.Handle) int64 {
	result := h.Where("id > ?", 0).Find(&[]row{})
	return result.RowsAffected
}
