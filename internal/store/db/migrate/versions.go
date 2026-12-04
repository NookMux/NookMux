package dbmigrate

import (
	"slices"

	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// GoVersions 给出 dbmigrate 向执行器登记的全部 Go 迁移：两条轨道的对账迁移在前，数据版本在后。调用方把它连同
// 脚本目录交给 dbschema.NewPlan，由计划核对每条轨道上的版本号从 1 起连续、每个版本恰有一种实现。
func GoVersions() []dbschema.GoVersion {
	return slices.Concat(reconcileVersions(), dataVersions())
}
