package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

type model struct {
	ID int
}

// GORM 的导出方法里，句柄没有声明、设计也没有放行的名字不得作为选择器出现：AutoMigrate、Migrator 与
// Callback 改动表结构与查询流程，不由资源包进行。
func schemaAndCallbacks(h *dbstore.Handle) error {
	if err := h.AutoMigrate(&model{}); err != nil { // want B2
		return err
	}
	_ = h.Migrator() // want B2
	_ = h.Callback() // want B2
	return nil
}

// Association 与 InstanceSet 属于 GORM 的关联操作与实例级设置；其余导出方法的结果同样不再带方言。
func members(h *dbstore.Handle, rows *[]model) {
	_, _ = h.Association("Tags")           // want B2
	_, _ = h.InstanceSet("k", 1)           // want B2
	_, _ = h.InstanceGet("k")              // want B2
	_ = h.AddError(nil)                    // want B2
	_ = h.Use(nil)                         // want B2
	_ = h.SetupJoinTable(model{}, "", nil) // want B2
	_, _ = h.ScanRows(nil, rows)           // want B2
	_ = h.Apply(nil)                       // want B2
	_ = h.AfterInitialize(nil)             // want B2
	_ = h.Explain("SELECT 1")              // want B2
	_, _ = h.Initialize(nil)               // want B2
}

// AllowGlobalUpdate 等配置字段随句柄内嵌的 GORM 配置提升到句柄上，读写它们同样绕过句柄。
func embeddedConfig(h *dbstore.Handle) {
	_ = h.AllowGlobalUpdate      // want B2
	_ = h.SkipDefaultTransaction // want B2
	_ = h.Logger                 // want B2
	_ = h.DryRun                 // want B2
	_ = h.CreateBatchSize        // want B2
}
