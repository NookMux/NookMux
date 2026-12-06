package dbmigrate

import (
	"context"
	"fmt"
	"io/fs"
	"slices"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// initScriptRoot 是嵌入目录里脚本所在的子目录，其下按数据库种类与轨道分目录。
const initScriptRoot = "sql"

// legacyAppTables 是阶段 2 发布时主库轨道的版本 1 建出的全部应用表名（25 张，含 logs），固定不再增加。拷贝数据、
// 重置自增序列与带 Force 时清空迁移目标库按这份清单认定属于本应用的表。
//
// 判定一个还没有版本行的库是不是存量库按轨道取清单（legacyAppTablesByTrack）。清单取全部表而不只取其中几张：
// 旧版本程序留下的库不论缺了多少张表，只要这条轨道的清单里还有一张表就按存量库对账，由对账迁移补齐其余的表；
// 全新安装在逐条执行 DDL 的数据库上执行到一半之后，已经建出的表同样让它按存量库补齐。之后版本新增的表不进
// 清单：有那些表的库一定带着版本行，不再做这项判定。TestAppTablesCoverFrozenTables 核对冻结的主库模型与六个数据库
// 的版本 1 脚本建出的表都在清单里，并核对按轨道分出的两份清单。
var legacyAppTables = []string{
	"channels",
	"tickets",
	"ticket_entries",
	"tokens",
	"users",
	"passkey_credentials",
	"options",
	"redemptions",
	"abilities",
	"logs",
	"login_encryption_keys",
	"stored_media",
	"top_ups",
	"quota_data",
	"perf_metrics",
	"models",
	"vendors",
	"prefill_groups",
	"setups",
	"two_fas",
	"two_fa_backup_codes",
	"checkins",
	"dynamic_ratio_rules",
	"audit_logs",
	"voices",
}

// legacyLogTable 是日志库轨道的应用表：日志库轨道的版本 1 建出的表、日志库轨道的数据版本读写的表都是它。
const legacyLogTable = "logs"

// legacyAppTablesByTrack 按轨道给出判定全新库还是存量库所用的应用表名清单，交给执行器的 Options.LegacyAppTables：
// 每条轨道按自己负责的表判定。主库轨道是 legacyAppTables 里除日志表之外的表，日志表归日志库轨道，它的清单只有
// logs（日志库独立部署时日志库里只有这一张应用表）。日志库与主库同库时主库轨道的版本 1 也建出日志表，执行器让主库
// 轨道按两条轨道的清单的并集判定、日志库轨道沿用主库轨道的结论；独立的日志库只按日志库轨道的清单判定。
var legacyAppTablesByTrack = map[dbschema.Track][]string{
	dbschema.TrackMain: slices.DeleteFunc(slices.Clone(legacyAppTables), func(table string) bool { return table == legacyLogTable }),
	dbschema.TrackLog:  {legacyLogTable},
}

// FreshInstallOptions 是 InstallFresh 的参数。
type FreshInstallOptions struct {
	// Tracks 是要执行的轨道，按给出的先后处理：日志库与主库在同一个库上时依次给出主库轨道与日志库轨道，
	// 独立部署的日志库只给出日志库轨道。
	Tracks []dbschema.Track
	// MainDB 是主库的句柄，供日志库轨道的 Go 迁移经 Context 的 MainDB 读主库。只执行日志库轨道的独立日志库
	// 给出它所在实例的主库句柄；两条轨道都执行时不需要给出，Context 的 MainDB 就是 target 本身。
	MainDB *dbstore.Handle
}

// discardMigrateLog 丢弃执行器的进度日志。
func discardMigrateLog(string, ...any) {}

// InstallFresh 对一个空的数据库句柄 target 执行一次全新安装：用内嵌的脚本目录与 GoVersions 登记的 Go 迁移构造
// 计划，经执行器从版本 1 起执行 opts.Tracks 这几条轨道上的全部版本。只对存量库执行的版本不执行，直接记为已
// 应用；数据版本在空库上照常执行。日志库与主库同库（两条轨道都给出）时，日志库轨道的版本 1 不执行，logs 表
// 已经由主库轨道的版本 1 建出。执行器等迁移锁与等语句锁的时限取默认值，进度日志不输出。
//
// 返回之后版本表记录的是「全新库、全部已应用」：每条执行的轨道上都有全部版本的行，没有基线行。target 须是
// 一个空库：库里有这条轨道的应用表（legacyAppTablesByTrack）时，执行器按存量库处理它，留下基线行并执行只对存量库执行的版本，版本表
// 记录的就不是全新安装；要得到全新安装的结构，调用方先清空目标库（迁移目标库带 Force 时由 readyTargetMainDB
// 与 readyTargetLogDB 清空）。
//
// 出错时返回带上下文的错误：取出脚本目录、构造计划与执行迁移的失败都原样带出原因。
func InstallFresh(ctx context.Context, target *dbstore.Handle, opts FreshInstallOptions) error {
	scripts, err := fs.Sub(dbschema.ScriptFS, initScriptRoot)
	if err != nil {
		return fmt.Errorf("全新安装：取出内嵌的脚本目录失败: %w", err)
	}
	plan, err := dbschema.NewPlan(scripts, GoVersions())
	if err != nil {
		return fmt.Errorf("全新安装：用内嵌的脚本目录与登记的 Go 迁移构造迁移计划失败: %w", err)
	}
	if err := dbschema.Run(ctx, plan, target, dbschema.Options{
		Tracks:          opts.Tracks,
		LegacyAppTables: legacyAppTablesByTrack,
		MainDB:          opts.MainDB,
		Logf:            discardMigrateLog,
	}); err != nil {
		return fmt.Errorf("全新安装失败: %w", err)
	}
	return nil
}
