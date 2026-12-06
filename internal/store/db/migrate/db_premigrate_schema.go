package dbmigrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// targetMainTracks 是日志数据写入目标主库所在的库时目标主库全新安装执行的轨道，主库轨道在前：主库轨道的版本 1 建出的
// 表里有 logs，日志库轨道随后在同一次安装里执行，它的版本行也记在目标主库的版本表里。
var targetMainTracks = []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}

// targetMainOnlyTracks 是日志数据写入另一个库时目标主库全新安装执行的轨道：只有主库轨道，目标主库的版本表里没有
// 日志库轨道的版本行。主库轨道的版本 1 建出的表里仍有 logs 表；日志库轨道在日志目标库上执行（见 readyTargetLogDB）。
var targetMainOnlyTracks = []dbschema.Track{dbschema.TrackMain}

// targetMainInstallTracks 给出目标主库全新安装执行的轨道：targetMainDB 是已连接的目标主库，targetType 是它按连接串
// 识别出的类型，其余参数取自迁移参数。不迁移日志，或者日志目标库与目标主库是同一个库（见 sameDatabase）时，日志
// 数据写入目标主库所在的库，执行 targetMainTracks；迁移日志而日志目标库是另一个库时执行 targetMainOnlyTracks。
// 判断时按迁移目标库的方式连接日志目标库，只取连接标识与当前模式，不改动任何库，判断完即关闭连接；日志目标库在
// 目标主库就绪之后另行连接并准备（见 openAndCheckTargetLogDB 与 prepareTargetLogDB）。
func targetMainInstallTracks(targetMainDB *dbstore.Handle, targetType string, targetDSN string, targetLogDSN string, includeLogs bool) ([]dbschema.Track, error) {
	spec, found, err := resolveTargetLogSpec(targetDSN, targetLogDSN, includeLogs, targetType)
	if err != nil {
		return nil, err
	}
	if !found || spec.dsn == strings.TrimSpace(targetDSN) {
		return targetMainTracks, nil
	}
	logDB, err := openTargetLogDB(spec.dsn, spec.dbType, targetMainDB, targetType)
	if err != nil {
		return nil, err
	}
	if logDB == targetMainDB {
		return targetMainTracks, nil
	}
	if err := closeTarget(logDB); err != nil {
		return nil, fmt.Errorf("关闭用来判断是否与目标主库同库的日志目标库连接失败: %w", err)
	}
	return targetMainOnlyTracks, nil
}

// targetTables 是目标库里属于本应用的表：系统表 schema_migrations 与应用表清单 legacyAppTables。目标主库与独立的
// 目标日志库按同一份清单清空。
var targetTables = slices.Concat([]string{dbschema.MigrationsTable}, legacyAppTables)

// legacyTablesDroppedOrRenamed 是对账迁移会删除或改名的旧表：旧表 minimax_voices（整表改名为 voices，见
// renameLegacyVoiceTable）与已下线 OAuth 的两张表（见 dbcleanup.DropRemovedOAuthStructure）。不带 Force 的空库检查把它们
// 算作目标主库里不能有数据的表（见 ensureTargetMainDBEmptyOrForce）：表里有数据时对账迁移会把这些数据改名带走或删除。
// 它们不属于本应用的表，带 Force 时不在清空之列（targetTables）。
var legacyTablesDroppedOrRenamed = slices.Concat([]string{legacyMinimaxVoicesTable}, dbcleanup.RemovedOAuthTables)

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
