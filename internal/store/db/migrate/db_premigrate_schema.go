package dbmigrate

import (
	"fmt"
	"slices"

	"github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// targetMainTracks 是目标主库全新安装时执行的轨道，主库轨道在前。目标主库上依次执行主库轨道与日志库轨道：
// 主库轨道的版本 1 建出的表里有 logs，日志库与主库是同一个库时日志表就在这里；目标日志库是独立的库时，它另行
// 执行日志库轨道（见 readyTargetLogDB），目标主库上多出的日志库轨道版本行不影响它。
var targetMainTracks = []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}

// targetTables 是目标库里属于本应用的表：系统表 schema_migrations 与应用表清单 appTables。目标主库与独立的
// 目标日志库按同一份清单清空。
var targetTables = slices.Concat([]string{dbschema.MigrationsTable}, appTables)

// dropTargetTables 删除 target 里属于本应用的表（targetTables），不属于本应用的表与视图保持不动；依赖被删除
// 的应用表的视图与外键不一定保留，PostgreSQL 系上它们随 DROP TABLE … CASCADE 一并删除。带 Force 的目标库在
// 全新安装之前经它清空：应用表或版本表留在库里时，执行器会把目标库判为存量库、留下基线行，或者按已有的版本行
// 跳过建表，得到的都不是全新安装。
func dropTargetTables(target *dbstore.Handle) error {
	migrator := target.Migrator()
	existing, err := migrator.GetTables()
	if err != nil {
		return fmt.Errorf("列出目标库里的表失败: %w", err)
	}
	for _, table := range targetTables {
		if !slices.Contains(existing, table) {
			continue
		}
		if err := migrator.DropTable(table); err != nil {
			return fmt.Errorf("删除目标库里的表 %s 失败: %w", table, err)
		}
	}
	return nil
}
