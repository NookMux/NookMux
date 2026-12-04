package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
	"gorm.io/gorm"
)

func runDBPreMigrateJob(job *DBPreMigrateJob, params DBPreMigrateStartParams) {
	ctx := context.Background()
	if err := runDBPreMigrateJobWithContext(ctx, job, params); err != nil {
		job.markFailed(err)
		return
	}
	job.markSuccess()
}

func runDBPreMigrateJobWithContext(ctx context.Context, job *DBPreMigrateJob, params DBPreMigrateStartParams) error {
	if job == nil {
		return errors.New("job 不能为空")
	}

	targetType, err := infradb.ParseDBTypeFromDSN(params.TargetDSN)
	if err != nil {
		return err
	}
	sources, err := currentMigrateSources()
	if err != nil {
		return err
	}

	logDBPreMigrateStart(job, targetType, params)

	// 目标库通过检查之前不改动它：每一个目标库（主库、独立的日志库）打开之后，先确认它
	// 不是任何一个源库、是空库（或已带 Force），两项都通过才清空（带 Force 时）并做全新安装。
	targetMainDB, err := prepareTargetMainDB(ctx, job, sources, params, targetType)
	if err != nil {
		return err
	}
	defer func() { _ = closeTarget(targetMainDB) }()

	if err := migrateMainDBTables(ctx, job, dbstore.DB, targetMainDB, params); err != nil {
		return err
	}

	targetLogDB, needCloseLogDB, err := prepareTargetLogDB(ctx, job, sources, params, targetMainDB, targetType)
	if err != nil {
		return err
	}
	if needCloseLogDB {
		defer func() { _ = closeTarget(targetLogDB) }()
	}
	if params.IncludeLogs {
		if err := migrateLogTable(ctx, job, dbstore.LOG_DB, targetLogDB, params); err != nil {
			return err
		}
	}

	if err := resetPGFamilyTargetSequences(job, targetType, targetMainDB.DB, targetLogDB.DB, needCloseLogDB, params.IncludeLogs); err != nil {
		return err
	}

	setMigrateStep(job, i18n.MsgDBMigrateStepDone)
	appendMigrateLog(job, i18n.MsgDBMigrateLogPreDone)
	return nil
}

func logDBPreMigrateStart(job *DBPreMigrateJob, targetType string, params DBPreMigrateStartParams) {
	appendMigrateLog(job, i18n.MsgDBMigrateLogPreStart, map[string]any{"Source": job.SourceDBType, "Target": targetType})
	appendMigrateLog(job, i18n.MsgDBMigrateLogOptions, map[string]any{"IncludeLogs": params.IncludeLogs, "Force": params.Force})
}

// prepareTargetMainDB 打开数据库预迁移的目标主库，让它按 prepareOpenedTargetMainDB 的顺序具备迁移条件，全新安装
// 执行的轨道按日志数据写入哪个库决定（见 targetMainInstallTracks）。返回它的句柄。
func prepareTargetMainDB(ctx context.Context, job *DBPreMigrateJob, sources migrateSources, params DBPreMigrateStartParams, targetType string) (*dbstore.Handle, error) {
	targetMainDB, err := openDBByType(params.TargetDSN, targetType)
	if err != nil {
		return nil, i18n.NewError(i18n.MsgDBMigrateConnectTargetMainFail).WithCause(err)
	}
	tracks, err := targetMainInstallTracks(targetMainDB, targetType, params.TargetDSN, params.TargetLogDSN, params.IncludeLogs)
	if err != nil {
		_ = closeTarget(targetMainDB)
		return nil, err
	}
	if err := prepareOpenedTargetMainDB(ctx, job, sources, targetMainDB, targetType, params.Force, tracks); err != nil {
		_ = closeTarget(targetMainDB)
		return nil, err
	}
	return targetMainDB, nil
}

// prepareOpenedTargetMainDB 让已连接的目标主库具备迁移条件：先确认它不是任何一个源库（见
// checkTargetMainDBNotSource）、是空库（或已带 Force），两项都通过之后才改动目标库，对它执行全新安装的 tracks
// 这几条轨道（取 targetMainTracks 或 targetMainOnlyTracks，见 targetMainInstallTracks）。任何一项不通过都返回错误，
// 此时目标库上没有发生任何 DDL。
func prepareOpenedTargetMainDB(ctx context.Context, job *DBPreMigrateJob, sources migrateSources, targetMainDB *dbstore.Handle, targetType string, force bool, tracks []dbschema.Track) error {
	if err := checkTargetMainDBNotSource(job, sources, targetMainDB.DB, targetType); err != nil {
		return err
	}
	return readyTargetMainDB(ctx, targetMainDB, force, tracks)
}

// migrateJobRecorder 抽象预迁移与同类型迁移 job 的进度记录能力，使两个
// runner 共享同一份 PostgreSQL 系序列重置与本地化日志实现。
type migrateJobRecorder interface {
	setStep(step string)
	appendLog(line string)
	jobLang() string
}

func langOrDefault(lang string) string {
	if strings.TrimSpace(lang) == "" {
		return i18n.DefaultLang
	}
	return lang
}

func setMigrateStep(job migrateJobRecorder, key string, args ...map[string]any) {
	if job == nil {
		return
	}
	var p map[string]any
	if len(args) > 0 {
		p = args[0]
	}
	job.setStep(i18n.Translate(job.jobLang(), key, p))
}

func appendMigrateLog(job migrateJobRecorder, key string, args ...map[string]any) {
	if job == nil {
		return
	}
	p := map[string]any{"Time": time.Now().Format(time.RFC3339)}
	if len(args) > 0 {
		for k, v := range args[0] {
			p[k] = v
		}
	}
	job.appendLog(i18n.Translate(job.jobLang(), key, p))
}

// resetPGFamilyTargetSequences 对 PostgreSQL 系（PostgreSQL、openGauss、金仓）的目标库执行自增序列重置：这些库的序列
// 不随显式主键插值前进，拷贝迁移后必须修复，否则迁移完成后首次自增写入主键冲突；MySQL AUTO_INCREMENT 与 DM IDENTITY
// 自动跟随显式插值，无需处理。重置的是目标库连接的当前模式里属于本应用的表所拥有的序列（见 resetPostgresOwnedSequences），
// 目标主库与独立的目标日志库各按自己连接的当前模式重置。这一步出错时返回的错误写明出错的序列与原因。预迁移与
// 同类型迁移两条链路共用本实现。
func resetPGFamilyTargetSequences(job migrateJobRecorder, targetType string, mainDB *gorm.DB, logDB *gorm.DB, logDBNeedClose bool, includeLogs bool) error {
	if !inPostgreSQLFamily(targetType) {
		return nil
	}

	setMigrateStep(job, i18n.MsgDBMigrateStepFixPGSequences)
	updated, err := resetPostgresOwnedSequences(mainDB)
	if err != nil {
		return i18n.NewError(i18n.MsgDBMigrateFixPGSeqMainFail).WithCause(err)
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogPGSeqMainDone, map[string]any{"Count": updated})

	if includeLogs && logDBNeedClose {
		updated, err := resetPostgresOwnedSequences(logDB)
		if err != nil {
			return i18n.NewError(i18n.MsgDBMigrateFixPGSeqLogFail).WithCause(err)
		}
		appendMigrateLog(job, i18n.MsgDBMigrateLogPGSeqLogDone, map[string]any{"Count": updated})
	}
	return nil
}

// readyTargetMainDB 让已确认不是任何一个源库的目标主库就绪：先确认它是空库（已带 Force 时不检查），通过之后
// 才改动目标库——带 Force 时先删掉目标库里属于本应用的表（dropTargetTables），再对它执行全新安装
// （dbmigrate.InstallFresh，执行 tracks 里的轨道）。空库检查不通过时返回错误，此时目标库上没有发生任何 DDL。
// 全新安装之后目标主库的结构由内嵌的版本 1 脚本建出，版本表记录的是全新库、全部已应用，与随后拷贝进来的数据
// 一致。同类型迁移与数据库预迁移共用。
func readyTargetMainDB(ctx context.Context, target *dbstore.Handle, force bool, tracks []dbschema.Track) error {
	if err := ensureTargetMainDBEmptyOrForce(ctx, target.DB, force); err != nil {
		return err
	}
	if force {
		if err := dropTargetTables(target); err != nil {
			return i18n.NewError(i18n.MsgDBMigrateSchemaTargetMainFail).WithCause(err)
		}
	}
	if err := InstallFresh(ctx, target, FreshInstallOptions{Tracks: tracks}); err != nil {
		return i18n.NewError(i18n.MsgDBMigrateSchemaTargetMainFail).WithCause(err)
	}
	return nil
}

// readyTargetLogDB 让已确认不是任何一个源库的独立日志目标库就绪，顺序同 readyTargetMainDB：空库检查通过
// 之后，带 Force 时先删掉目标库里属于本应用的表，再对它执行全新安装的日志库轨道；mainDB 是这个实例的目标
// 主库的句柄，供日志库轨道的 Go 迁移经 Context 的 MainDB 读主库。
func readyTargetLogDB(ctx context.Context, target *dbstore.Handle, mainDB *dbstore.Handle, force bool) error {
	if err := ensureTargetLogDBEmptyOrForce(ctx, target.DB, force); err != nil {
		return err
	}
	if force {
		if err := dropTargetTables(target); err != nil {
			return i18n.NewError(i18n.MsgDBMigrateSchemaTargetLogFail).WithCause(err)
		}
	}
	options := FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackLog}, MainDB: mainDB}
	if err := InstallFresh(ctx, target, options); err != nil {
		return i18n.NewError(i18n.MsgDBMigrateSchemaTargetLogFail).WithCause(err)
	}
	return nil
}

// ensureTargetMainDBEmptyOrForce 要求目标主库是空库：主库建表清单里的每张表（含与
// 主库同库的日志表）和对账迁移会删除或改名的旧表（legacyTablesDroppedOrRenamed）都没有数据，尚未建出的表不算。
// 旧表里有数据时报目标主库不为空，错误里列出的非空表包含这些旧表。带 Force 时不检查，目标库由就绪步骤清空后全新
// 安装，拷贝每张表时再清空一次；旧表不属于本应用的表，不被清空。
func ensureTargetMainDBEmptyOrForce(ctx context.Context, target *gorm.DB, force bool) error {
	return requireEmptyDB(ctx, target, mainDBModels(), legacyTablesDroppedOrRenamed, force,
		i18n.MsgDBMigrateCheckEmptyMainFail, i18n.MsgDBMigrateTargetMainNotEmpty)
}

// ensureTargetLogDBEmptyOrForce 要求独立的日志目标库是空库：日志表里没有数据。带 Force 时不检查。
func ensureTargetLogDBEmptyOrForce(ctx context.Context, target *gorm.DB, force bool) error {
	return requireEmptyDB(ctx, target, []any{&logstore.Log{}}, nil, force,
		i18n.MsgDBMigrateCheckEmptyLogFail, i18n.MsgDBMigrateTargetLogNotEmpty)
}

// requireEmptyDB 在非 Force 时要求 target 里 models 对应的表与 tables 列出的表都没有数据，否则返回列出非空表名的
// notEmpty 错误；检查本身出错时返回 checkFail 错误。
func requireEmptyDB(ctx context.Context, target *gorm.DB, models []any, tables []string, force bool, checkFail string, notEmpty string) error {
	if force {
		return nil
	}
	modelTables, err := modelTableNames(target, models)
	if err != nil {
		return i18n.NewError(checkFail).WithCause(err)
	}
	nonEmpty, err := nonEmptyTables(ctx, target, slices.Concat(modelTables, tables))
	if err != nil {
		return i18n.NewError(checkFail).WithCause(err)
	}
	if len(nonEmpty) > 0 {
		return i18n.NewError(notEmpty, map[string]any{"Tables": strings.Join(nonEmpty, ", ")})
	}
	return nil
}

// modelTableNames 把 models 解析成表名，顺序与 models 相同。
func modelTableNames(target *gorm.DB, models []any) ([]string, error) {
	if target == nil {
		return nil, errors.New("db 不能为空")
	}
	tables := make([]string, 0, len(models))
	for _, model := range models {
		stmt := &gorm.Statement{DB: target}
		if err := stmt.Parse(model); err != nil {
			return nil, fmt.Errorf("解析模型 %T 失败: %w", model, err)
		}
		tables = append(tables, stmt.Schema.Table)
	}
	return tables, nil
}

// nonEmptyTables 按 tables 的顺序返回有数据的表名，软删行也算数据。空库检查在目标库被改动之前
// 执行，目标库里尚未建出的表没有数据，不在返回之列。
func nonEmptyTables(ctx context.Context, target *gorm.DB, tables []string) ([]string, error) {
	if target == nil {
		return nil, errors.New("db 不能为空")
	}
	existing, err := target.Migrator().GetTables()
	if err != nil {
		return nil, fmt.Errorf("列出目标库的数据表失败: %w", err)
	}
	var nonEmpty []string
	for _, table := range tables {
		if !slices.Contains(existing, table) {
			continue
		}
		has, err := hasAnyRow(ctx, target, table)
		if err != nil {
			return nil, fmt.Errorf("检查表 %s 是否为空失败: %w", table, err)
		}
		if has {
			nonEmpty = append(nonEmpty, table)
		}
	}
	return nonEmpty, nil
}

// prepareTargetLogDB 给出日志表的迁移目标：不拷贝日志、或目标日志库与目标主库是同一个库（连接串相同，
// 或连接串写法不同但按连接标识与当前模式判断是同一个库）时，它就是目标主库的句柄（needClose 为 false，不予关闭，
// 由调用方管理）；目标日志库是独立的库时打开它，并让它按 prepareOpenedTargetLogDB 的顺序具备迁移
// 条件，返回它的句柄，由调用方关闭。
func prepareTargetLogDB(ctx context.Context, job *DBPreMigrateJob, sources migrateSources, params DBPreMigrateStartParams, targetMainDB *dbstore.Handle, targetType string) (*dbstore.Handle, bool, error) {
	spec, includeLogs, err := resolveTargetLogSpec(params.TargetDSN, params.TargetLogDSN, params.IncludeLogs, targetType)
	if err != nil {
		return nil, false, err
	}
	if !includeLogs || spec.dsn == strings.TrimSpace(params.TargetDSN) {
		return targetMainDB, false, nil
	}

	targetLogDB, err := openTargetLogDB(spec.dsn, spec.dbType, targetMainDB, targetType)
	if err != nil {
		return nil, false, err
	}
	if targetLogDB == targetMainDB {
		return targetMainDB, false, nil
	}

	appendMigrateLog(job, i18n.MsgDBMigrateLogSeparateLog)
	if err := prepareOpenedTargetLogDB(ctx, job, sources, targetLogDB, spec.dbType, targetMainDB, params.Force); err != nil {
		_ = closeTarget(targetLogDB)
		return nil, false, err
	}
	return targetLogDB, true, nil
}

// prepareOpenedTargetLogDB 让已连接的独立日志目标库具备迁移条件：先确认它不是任何一个源库（见
// checkTargetLogDBNotSource），再确认它是空库（或已带 Force），两项都通过之后才改动目标库。任何一项
// 不通过都返回错误，此时目标库上没有发生任何 DDL。mainDB 是目标主库的句柄，供目标日志库全新安装时
// 日志库轨道的 Go 迁移读主库。
func prepareOpenedTargetLogDB(ctx context.Context, job *DBPreMigrateJob, sources migrateSources, targetLogDB *dbstore.Handle, targetType string, mainDB *dbstore.Handle, force bool) error {
	if err := checkTargetLogDBNotSource(job, sources, targetLogDB.DB, targetType); err != nil {
		return err
	}
	return readyTargetLogDB(ctx, targetLogDB, mainDB, force)
}

func migrateMainDBTables(ctx context.Context, job *DBPreMigrateJob, src, dst *dbstore.Handle, params DBPreMigrateStartParams) error {
	for _, step := range dbPreMigrateMainSteps {
		if err := step.Run(ctx, job, src, dst, params); err != nil {
			return err
		}
	}
	return nil
}

// migrateLogTable 把日志表从日志库句柄 src 拷贝到日志目标库句柄 dst。
func migrateLogTable(ctx context.Context, job *DBPreMigrateJob, src, dst *dbstore.Handle, params DBPreMigrateStartParams) error {
	if src == nil {
		return i18n.NewError(i18n.MsgDBMigrateSourceLogDBEmpty)
	}
	if dst == nil {
		return i18n.NewError(i18n.MsgDBMigrateTargetLogDBEmpty)
	}
	return dbPreMigrateLogStep.Run(ctx, job, src, dst, params)
}

// hasAnyRow 判断一张表是否有数据，软删行也算。
func hasAnyRow(ctx context.Context, db *gorm.DB, table string) (bool, error) {
	rows, err := db.WithContext(ctx).Table(table).Select("1").Limit(1).Rows()
	if err != nil {
		return false, err
	}
	defer rows.Close()
	has := rows.Next()
	return has, rows.Err()
}
