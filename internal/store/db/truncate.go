package dbstore

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

// Truncate 清空模型 model 对应的表：SQLite 发 DELETE FROM，其余发 TRUNCATE TABLE。
// 在事务句柄上调用、且该库把 TRUNCATE 当作 DDL（MySQL、达梦）时返回错误，不执行：
// DDL 会隐式提交，放进事务会连同事务里已有的写入一起提交。model 为空或解析不了时报错。
func (h *Handle) Truncate(model any) error {
	family := h.Dialect.Family()
	if _, inTransaction := h.Statement.ConnPool.(gorm.TxCommitter); inTransaction &&
		(family == dialect.FamilyMySQL || family == dialect.FamilyDameng) {
		return fmt.Errorf("%s 上 TRUNCATE TABLE 是 DDL，会隐式提交事务，不能在事务里清空表", h.Kind())
	}
	if model == nil {
		return errors.New("Truncate 需要一个模型")
	}
	stmt := &gorm.Statement{DB: h.DB}
	if err := stmt.Parse(model); err != nil {
		return fmt.Errorf("解析模型失败: %w", err)
	}
	return h.Dialect.Truncate(h.DB, stmt.Schema.Table)
}
