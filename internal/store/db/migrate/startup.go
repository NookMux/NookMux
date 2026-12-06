package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
)

// replicaVersionWait 是从节点等待主节点完成迁移的上限：库里的版本落后于程序时，从节点每隔 replicaRecheckInterval 重读
// 一次版本行，等待超过这个上限仍然缺少版本就拒绝启动。它与执行器等迁移锁的上限（dbschema.DefaultLockWait）取同一个
// 值：主节点正在迁移时，等它结束最多也是这么久。
var replicaVersionWait = dbschema.DefaultLockWait

// replicaRecheckInterval 是从节点等待主节点完成迁移期间两次重读版本行之间的间隔。
var replicaRecheckInterval = 3 * time.Second

// startupLockWait 是主节点的启动迁移等迁移锁的上限，零值取执行器的默认值（dbschema.DefaultLockWait）。等待到期时
// 启动以包装 dbschema.ErrLockHeld 的错误终止。用例经它调短等待上限。
var startupLockWait time.Duration

// startupScriptFS 给出启动迁移与从节点核对构造计划所用的脚本目录：内嵌目录 sql/，其下按数据库种类与轨道分目录。
// 用例经它换成改写过的脚本目录，或者带有只供测试的版本的脚本目录。
var startupScriptFS = func() (fs.FS, error) { return fs.Sub(dbschema.ScriptFS, initScriptRoot) }

// startupStatementObserver 在启动迁移期间接在执行器的语句观测入口上，执行器每下发一条脚本语句调用它一次；为 nil 时
// 不观察。用例经它记录一次启动发出的全部脚本语句。
var startupStatementObserver func(dbschema.Statement)

// logDatabaseShared 报告日志库与主库是否是同一个库：LOG_SQL_DSN 去掉首尾空白后为空时同库，判空口径与 ChooseDB 相同。
func logDatabaseShared() bool {
	return strings.TrimSpace(os.Getenv("LOG_SQL_DSN")) == ""
}

// startupTracks 给出在主库上执行的轨道：日志库与主库同库时是主库轨道与日志库轨道，主库轨道在前，两条轨道在一次迁移里
// 依次执行；日志库独立部署时只有主库轨道。
func startupTracks() []dbschema.Track {
	if logDatabaseShared() {
		return []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}
	}
	return []dbschema.Track{dbschema.TrackMain}
}

// startupPlan 用 startupScriptFS 给出的脚本目录与 GoVersions 登记的 Go 迁移构造计划，启动迁移与从节点核对共用它。
func startupPlan() (*dbschema.Plan, error) {
	scripts, err := startupScriptFS()
	if err != nil {
		return nil, fmt.Errorf("取出启动迁移的脚本目录失败: %w", err)
	}
	plan, err := dbschema.NewPlan(scripts, GoVersions())
	if err != nil {
		return nil, fmt.Errorf("用内嵌的脚本目录与登记的 Go 迁移构造迁移计划失败: %w", err)
	}
	return plan, nil
}

// readStartupLegacyMarkers 读出主库 options 表里全部旧标记（data_migration.* 键）的键名。它是交给执行器的
// Options.ReadLegacyMarkers：执行器只在要给一条轨道写入基线行之前调用它，这时这个库没有版本行并且被判为存量库；
// 读出的标记决定存量库里哪些数据版本记为已应用，全新库与已有版本行的库不读。读取失败返回错误：读不到标记时不能按
// 没有标记处理，那会让已经做过的数据版本再执行一遍。
//
// db 是执行器给出的读主库用的句柄：迁移主库时它绑定在执行迁移语句的连接上，迁移独立的日志库时它是主库句柄，
// 日志库轨道打基线要用的标记同样从主库的 options 表读出。
//
// 读取经冻结的 Option 模型（frozenmodels）发出：它描述的是阶段 2 发布时的结构，options 表的键列在这时还没有改名。
// options 表不存在时返回空集合：这时 options 表由版本 1 的建表脚本建出，旧标记只可能出现在已经建出的表里。
func readStartupLegacyMarkers(ctx context.Context, db *dbstore.Handle) ([]string, error) {
	handle := db.WithContext(ctx)
	if !handle.Migrator().HasTable(&frozenmodels.Option{}) {
		return nil, nil
	}
	var keys []string
	if err := handle.Model(&frozenmodels.Option{}).Pluck("key", &keys).Error; err != nil {
		return nil, fmt.Errorf("读取主库 options 表的配置键失败: %w", err)
	}
	var markers []string
	// 前缀按读回的物理键名在 Go 侧判定：MySQL 与达梦比较字符串不区分大小写，交给 SQL 的 LIKE 会连带选中只差大小写的键。
	for _, key := range keys {
		if strings.HasPrefix(key, dbschema.LegacyMarkerPrefix) {
			markers = append(markers, key)
		}
	}
	return markers, nil
}

// logMigrationProgress 把执行器的进度日志写进启动日志。
func logMigrationProgress(format string, args ...any) {
	common.SysLog(fmt.Sprintf(format, args...))
}

// migrateStartupDatabase 是主节点对主库的启动迁移：经执行器执行 startupTracks 给出的轨道。全新库从版本 1 起执行；
// 存量库（库里已经有应用表而没有版本行）在读出主库 options 表里的旧标记之后打基线，再执行其余版本，只对存量库执行的
// 对账迁移也在其中。旧标记经 readStartupLegacyMarkers 交给执行器，只在给存量库打基线之前读取：读出的标记决定哪些
// 数据版本记为已应用，此后状态只记在版本表里，标记行留在 options 表里，不写入；全新库与已有版本行的库每次启动不读
// 旧标记。等迁移锁与迁移语句等锁的时限都取执行器的默认值（dbschema.DefaultLockWait 与 dbschema.DefaultStatementWait），
// 等迁移锁的时限经 startupLockWait 给出。主库连接尚未建立、构造计划与执行迁移（含读取旧标记）的失败都返回带上下文的
// 错误。
func migrateStartupDatabase(ctx context.Context) error {
	if dbstore.DB == nil {
		return errors.New("迁移主库失败: 主库连接尚未建立，没有可以执行启动迁移的主库句柄")
	}
	plan, err := startupPlan()
	if err != nil {
		return fmt.Errorf("迁移主库失败: %w", err)
	}
	err = dbschema.Run(ctx, plan, dbstore.DB, dbschema.Options{
		Tracks:            startupTracks(),
		LegacyAppTables:   legacyAppTablesByTrack,
		ReadLegacyMarkers: readStartupLegacyMarkers,
		LockWait:          startupLockWait,
		Logf:              logMigrationProgress,
		ObserveStatement:  startupStatementObserver,
	})
	if err != nil {
		return fmt.Errorf("迁移主库失败: %w", err)
	}
	return nil
}

// migrateStartupLog 是主节点对独立部署的日志库的启动迁移：经执行器只执行日志库轨道，主库句柄交给执行器，供日志库轨道
// 的数据版本读主库的渠道清单。日志库是存量库时打基线要用的旧标记同样从主库的 options 表读出，读取同样只在打基线之前
// 进行。等迁移锁的时限与迁移主库时相同。主库连接尚未建立时返回错误：没有主库句柄，日志库轨道的迁移不能执行。
func migrateStartupLog(ctx context.Context) error {
	if dbstore.DB == nil {
		return errors.New("迁移日志库失败: 主库连接尚未建立，日志库轨道的迁移要读主库")
	}
	plan, err := startupPlan()
	if err != nil {
		return fmt.Errorf("迁移日志库失败: %w", err)
	}
	err = dbschema.Run(ctx, plan, dbstore.LOG_DB, dbschema.Options{
		Tracks:            []dbschema.Track{dbschema.TrackLog},
		LegacyAppTables:   legacyAppTablesByTrack,
		ReadLegacyMarkers: readStartupLegacyMarkers,
		LockWait:          startupLockWait,
		MainDB:            dbstore.DB,
		Logf:              logMigrationProgress,
		ObserveStatement:  startupStatementObserver,
	})
	if err != nil {
		return fmt.Errorf("迁移日志库失败: %w", err)
	}
	return nil
}

// verifyStartupVersions 是从节点的启动核对：读出 target 库里 tracks 各条轨道的版本行，与程序里的版本比较。
//
//   - 程序里有而库里没有版本行的版本，以及库里版本行的状态为 running 的版本（主节点开始执行、还没有执行完）：
//     主节点可能还在迁移，每隔 replicaRecheckInterval 重读一次，每次重读都记一条日志，状态为 running 的版本在
//     日志里单独列出；等待超过 replicaVersionWait 仍然没有执行完时返回错误，错误里写明缺少的版本、正在执行的版本
//     与已经等待的时间。
//   - 没有这样的版本时，按 dbschema.VerifyApplied 核对版本号相同的版本名称是否相同、库里多出的版本是否都声明为
//     rollback_safe；版本 0 的基线行不参与比较。核对不通过即返回错误。
//
// 版本表还不存在时按缺少全部版本处理；版本表还没有 state 列时（阶段 2 建出的系统表，主节点还没有升级它）读出的
// 版本行都按已执行完处理。读版本行与构造迁移计划的失败同样返回错误：核对没有完成，从节点不得启动。
func verifyStartupVersions(ctx context.Context, target *dbstore.Handle, tracks []dbschema.Track) error {
	plan, err := startupPlan()
	if err != nil {
		return fmt.Errorf("从节点核对版本失败: %w", err)
	}
	kind := target.Kind()
	started := time.Now()
	for {
		applied, missing, running, err := readStartupVersions(ctx, plan, target, tracks)
		if err != nil {
			return fmt.Errorf("从节点核对版本失败: %w", err)
		}
		if len(missing) == 0 && len(running) == 0 {
			for _, track := range tracks {
				if err := dbschema.VerifyApplied(plan.Versions(kind, track), applied[track]); err != nil {
					return fmt.Errorf("从节点核对版本未通过，%s 轨道：%w", track, err)
				}
			}
			return nil
		}
		waited := time.Since(started)
		common.SysLog(fmt.Sprintf("从节点等待主节点完成迁移：库里%s，已等待 %s", describeWaiting(missing, running), waited.Round(time.Second)))
		if waited >= replicaVersionWait {
			return fmt.Errorf("从节点核对版本未通过：已等待 %s，库里%s",
				waited.Round(time.Second), describeWaiting(missing, running))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("从节点核对版本失败: %w", ctx.Err())
		case <-time.After(replicaRecheckInterval):
		}
	}
}

// readStartupVersions 读出 target 库里 tracks 各条轨道的版本行，返回各轨道的版本行、各条轨道上程序里有而库里没有版本行的
// 版本 missing 与库里版本行的状态为 running 的版本 running（都按给出的轨道先后、版本号从小到大）。版本表不存在时版本行
// 为空，程序里的版本全部算作缺少。
func readStartupVersions(ctx context.Context, plan *dbschema.Plan, target *dbstore.Handle, tracks []dbschema.Track) (applied map[dbschema.Track][]dbschema.Applied, missing, running []dbschema.Version, err error) {
	applied = make(map[dbschema.Track][]dbschema.Applied, len(tracks))
	kind := target.Kind()
	for _, track := range tracks {
		rows, _, err := dbschema.ReadApplied(ctx, target, track)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("读取 %s 轨道的版本行失败: %w", track, err)
		}
		applied[track] = rows
		runningNumbers := make(map[int]bool, len(rows))
		for _, row := range rows {
			if row.State == dbschema.StateRunning {
				runningNumbers[row.Version] = true
			}
		}
		for _, v := range dbschema.MissingVersions(plan.Versions(kind, track), rows) {
			if runningNumbers[v.Number] {
				running = append(running, v)
			} else {
				missing = append(missing, v)
			}
		}
	}
	return applied, missing, running, nil
}

// describeWaiting 写出从节点等待时库里还没有执行完的版本：没有版本行的版本写成「缺少…」，主节点正在执行（版本行的状态为
// running）的版本另写成「正在执行…」。
func describeWaiting(missing, running []dbschema.Version) string {
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "缺少"+describeVersions(missing))
	}
	if len(running) > 0 {
		parts = append(parts, "主节点正在执行"+describeVersions(running))
	}
	return strings.Join(parts, "，")
}

// describeVersions 写出一组版本，按轨道归并：main 轨道的版本 2（reconcile_legacy）、3（normalize_emails）。
func describeVersions(versions []dbschema.Version) string {
	var parts []string
	for i := 0; i < len(versions); {
		track := versions[i].Track
		j := i
		for j < len(versions) && versions[j].Track == track {
			j++
		}
		names := make([]string, 0, j-i)
		for _, v := range versions[i:j] {
			names = append(names, fmt.Sprintf("%d（%s）", v.Number, v.Name))
		}
		parts = append(parts, fmt.Sprintf(" %s 轨道的版本 %s", track, strings.Join(names, "、")))
		i = j
	}
	return strings.Join(parts, "与")
}
