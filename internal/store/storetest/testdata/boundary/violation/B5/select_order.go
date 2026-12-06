package sample

import "github.com/NookMux/NookMux/internal/store/db"

type row struct {
	ID        int
	Status    int
	ModelName string
}

// 一个字符串里写了几个列名、输出别名没有经 ? 传入、排序表达式里写了列名。
func selectAndOrder(h *dbstore.Handle) error {
	var rows []row
	if err := h.Model(&row{}).Select("model_name, COUNT(*)").Find(&rows).Error; err != nil { // want B5
		return err
	}
	if err := h.Model(&row{}).Select("id, status").Find(&rows).Error; err != nil { // want B5
		return err
	}
	if err := h.Model(&row{}).Select("COUNT(*) AS cnt").Find(&rows).Error; err != nil { // want B5
		return err
	}
	return h.Model(&row{}).Order("created_at desc, id").Find(&rows).Error // want B5
}
