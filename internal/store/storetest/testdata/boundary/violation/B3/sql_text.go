package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// stackedStatements 是带分号的包级字符串常量：包级常量同样是 SQL 文本，受文本规则约束。
const stackedStatements = "id = ?; SELECT 1"

// 文本规则：引用符、分号、LIKE 与 ESCAPE 不成对、只在部分数据库上可用的写法、裸的保留字列名。
func texts(h *dbstore.Handle, name, keyword string) error {
	var count int64
	err := h.Where("`group` = ?", 1).Count(&count).Error // want B3 B3
	if err != nil {
		return err
	}
	err = h.Where("name = \"x\"").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("id = ?; DELETE FROM rows").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where(stackedStatements, 1).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("id = 1; group = 2").Count(&count).Error // want B3 B3
	if err != nil {
		return err
	}
	err = h.Order("id DESC; DELETE FROM rows").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("name LIKE ?", keyword).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("IFNULL(age, 0) > 1").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("NVL(age, 0) > 1").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("NVL2(age, 1, 0) = 1").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("first_name || last_name = ?", name).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Order("age NULLS LAST").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Order("age NULLS FIRST").Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("group = ?", 1).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Where("tokens.key = ?", keyword).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	if err := h.Where("models.model = ?", name).Count(&count).Error; err != nil { // want B3
		return err
	}
	_ = dbstore.Expr("PRIMARY KEY (a)")                  // want B3
	_ = dbstore.Expr("1 = 1; DELETE FROM rows")          // want B3
	_ = clause.Expr{SQL: "1 = 1; DELETE FROM rows"}      // want B3
	_ = clause.NamedExpr{SQL: "1 = 1; DELETE FROM rows"} // want B3
}

// LIKE 与 ESCAPE 成对、保留字带表名前缀以外的列名拼在后面，都符合文本规则。
func compliant(h *dbstore.Handle, keyword string) error {
	var count int64
	if err := h.Where("name LIKE ? ESCAPE '!'", keyword).Count(&count).Error; err != nil {
		return err
	}
	if err := h.Where("model_name LIKE ? ESCAPE '!' AND key_hash = ?", keyword, 1).Count(&count).Error; err != nil {
		return err
	}
	if err := h.Where("id IN (SELECT uid FROM t GROUP BY uid) AND status = ?", 1).Count(&count).Error; err != nil {
		return err
	}
	return h.Order("model_group DESC").Count(&count).Error
}
