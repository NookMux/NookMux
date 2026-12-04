package dbmigrate

import dbschema "github.com/NookMux/NookMux/internal/store/db/schema"

// GoVersions 给出 dbmigrate 向执行器登记的全部 Go 迁移。调用方把它连同脚本目录交给 dbschema.NewPlan，由计划核对
// 每条轨道上的版本号从 1 起连续、每个版本恰有一种实现。
func GoVersions() []dbschema.GoVersion {
	return reconcileVersions()
}
