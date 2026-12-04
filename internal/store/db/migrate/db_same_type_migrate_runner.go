package dbmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"strings"
)

func runDBSameTypeMigrateJob(job *DBSameTypeMigrateJob, params DBSameTypeMigrateStartParams) {
	ctx := context.Background()
	if err := runDBSameTypeMigrateJobWithContext(ctx, job, params); err != nil {
		job.markFailed(err)
		return
	}
	job.markSuccess()
}

func runDBSameTypeMigrateJobWithContext(ctx context.Context, job *DBSameTypeMigrateJob, params DBSameTypeMigrateStartParams) error {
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

	appendMigrateLog(job, i18n.MsgDBMigrateLogSameStart, map[string]any{"Source": job.SourceDBType, "Target": targetType})
	appendMigrateLog(job, i18n.MsgDBMigrateLogOptions, map[string]any{"IncludeLogs": params.IncludeLogs, "Force": params.Force})

	// ============ 第一阶段：打开并校验所有目标库（P2: 先校验再写数据） ============

	setMigrateStep(job, i18n.MsgDBMigrateStepValidateTargetConn)

	// 连接目标主库（仅连接，不建表）
	targetMainDB, err := openTargetMainDB(job, params, targetType)
	if err != nil {
		return err
	}
	defer func() { _ = closeTarget(targetMainDB) }()

	// 校验目标主库不是任何一个源库（连接级标识，不依赖 DSN 字符串）
	// 在改动目标库之前校验，带 Force 时不致清空源库
	if err := checkTargetMainDBNotSource(job, sources, targetMainDB.DB, targetType); err != nil {
		return err
	}

	// 校验通过后再确认目标库是空库，然后做全新安装（带 Force 时先清空）
	if err := prepareSameTypeTargetMainDBAfterCheck(ctx, job, targetMainDB, params); err != nil {
		return err
	}

	// 连接目标日志库（可选），同样先校验、确认空库，再做全新安装（带 Force 时先清空）
	targetLogDB, needCloseLogDB, err := openAndCheckTargetLogDB(ctx, job, sources, params, targetMainDB, targetType)
	if err != nil {
		return err
	}
	if needCloseLogDB {
		defer func() { _ = closeTarget(targetLogDB) }()
	}

	// ============ 第二阶段：所有校验通过，开始复制数据 ============

	if err := migrateSameTypeMainDBTables(ctx, job, dbstore.DB, targetMainDB, params); err != nil {
		return err
	}

	if params.IncludeLogs {
		if err := migrateSameTypeLogTable(ctx, job, dbstore.LOG_DB, targetLogDB, params); err != nil {
			return err
		}
	}

	// PostgreSQL 序列修复
	if err := resetPGFamilyTargetSequences(job, targetType, targetMainDB.DB, targetLogDB.DB, needCloseLogDB, params.IncludeLogs); err != nil {
		return err
	}

	setMigrateStep(job, i18n.MsgDBMigrateStepDone)
	appendMigrateLog(job, i18n.MsgDBMigrateLogSameDone)
	return nil
}

// checkNotSameDB 通过连接级数据库标识比较两个连接是否指向同一个库，是同一个库时返回 same_db
// 错误。srcType 与 dstType 是两个连接各自按 DSN 识别出的类型；targetLabelKey 与 sourceLabelKey
// 是错误信息里目标库与源库各自的名称键，比较同类的两个库时两者相同。同类型迁移与数据库预
// 迁移的每一个目标库都在打开之后、执行任何 DDL 之前经过这项校验。
//
// 源库为 SQLite 时不比较：SQLite 库是本地文件，只经 SQLite 驱动访问，目标是另一种数据库、经
// 另一种驱动打开，两者不可能是同一个库。
func checkNotSameDB(job migrateJobRecorder, src *gorm.DB, srcType string, dst *gorm.DB, dstType string, targetLabelKey, sourceLabelKey string) error {
	if srcType == infradb.DatabaseTypeSQLite {
		return nil
	}
	targetLabel := i18n.Translate(job.jobLang(), targetLabelKey, nil)
	sourceLabel := i18n.Translate(job.jobLang(), sourceLabelKey, nil)
	srcIdentityType, dstIdentityType := sameDBIdentityTypes(srcType, dstType)
	srcID, srcErr := dbstore.GetDBIdentity(src, srcIdentityType)
	dstID, dstErr := dbstore.GetDBIdentity(dst, dstIdentityType)
	if srcErr != nil || dstErr != nil {
		return i18n.NewError(i18n.MsgDBMigrateVerifySameDBFail, map[string]any{
			"TargetLabel": targetLabel,
			"SourceLabel": sourceLabel,
			"SourceErr":   srcErr,
			"TargetErr":   dstErr,
		})
	}
	// 源库身份复检：openGauss 的实例指纹取自 postmaster 启动时刻，若实例
	// 在两次探测之间重启/主备切换，前后源指纹会不一致——此时目标指纹同样
	// 取自新周期，"不同指纹"不再能证明是两个库，继续迁移可能覆盖正在服务
	// 的库；一律中止并要求重新发起。
	srcID2, srcErr2 := dbstore.GetDBIdentity(src, srcIdentityType)
	if srcErr2 != nil {
		return i18n.NewError(i18n.MsgDBMigrateRecheckSrcIDFail, map[string]any{
			"TargetLabel": targetLabel,
			"SourceLabel": sourceLabel,
		}).WithCause(srcErr2)
	}
	if srcID2 != srcID {
		return i18n.NewError(i18n.MsgDBMigrateSrcIDChanged, map[string]any{
			"TargetLabel": targetLabel,
			"SourceLabel": sourceLabel,
			"InitialID":   srcID.String(),
			"RecheckID":   srcID2.String(),
		})
	}
	if srcID == dstID {
		return i18n.NewError(i18n.MsgDBMigrateSameDB, map[string]any{
			"TargetLabel": targetLabel,
			"SourceLabel": sourceLabel,
			"SourceID":    srcID.String(),
			"TargetID":    dstID.String(),
		})
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogNotSameDB, map[string]any{
		"TargetLabel": targetLabel,
		"SourceLabel": sourceLabel,
		"SourceID":    srcID.String(),
		"TargetID":    dstID.String(),
	})
	return nil
}

// sameDatabase 报告同属 dbType 这一种数据库的两个连接 a、b 是不是指向同一个库：先按 dbType 取两个连接的标识
// 后比较，取法与 checkNotSameDB 相同；标识相同而 dbType 属于 PostgreSQL 系时再比较两个连接的当前模式
// （见 currentSchema）。同一个库用不同的 search_path 连接时当前模式不同，算作两个库：不带模式名建出的表各在
// 各自的当前模式里，一个连接上的建表、清表不涉及另一个模式。取不到任一侧的标识或当前模式时返回错误。
func sameDatabase(a *gorm.DB, b *gorm.DB, dbType string) (bool, error) {
	identityType, _ := sameDBIdentityTypes(dbType, dbType)
	aID, err := dbstore.GetDBIdentity(a, identityType)
	if err != nil {
		return false, err
	}
	bID, err := dbstore.GetDBIdentity(b, identityType)
	if err != nil {
		return false, err
	}
	if aID != bID {
		return false, nil
	}
	if !inPostgreSQLFamily(dbType) {
		return true, nil
	}
	aSchema, err := currentSchema(a)
	if err != nil {
		return false, err
	}
	bSchema, err := currentSchema(b)
	if err != nil {
		return false, err
	}
	return aSchema == bSchema, nil
}

// inPostgreSQLFamily 报告 dbType 是否属于 PostgreSQL 系：PostgreSQL、openGauss、金仓。
func inPostgreSQLFamily(dbType string) bool {
	return dbType == infradb.DatabaseTypePostgreSQL || dbType == infradb.DatabaseTypeKingbase || dbType == infradb.DatabaseTypeOpenGauss
}

// currentSchema 返回 PostgreSQL 系连接的当前模式名（current_schema()）：不带模式名建出的表都在这个模式里。search_path
// 上没有任何存在的模式时当前模式为空，这样的连接建不了表，按错误返回。
func currentSchema(db *gorm.DB) (string, error) {
	var name sql.NullString
	if err := db.Raw("SELECT current_schema()").Row().Scan(&name); err != nil {
		return "", fmt.Errorf("读取连接的当前模式失败: %w", err)
	}
	if !name.Valid || strings.TrimSpace(name.String) == "" {
		return "", errors.New("连接的 search_path 上没有存在的模式，当前模式为空")
	}
	return name.String, nil
}

// checkTargetMainDBNotSource 确认目标主库不是任何一个源库：它与源主库、与源日志库分别是两个库。日志库
// 独立部署时，把源日志库的连接串填成目标主库，带 Force 的清空删掉的就是正在使用的日志库，所以两个
// 源库都要比较。同类型迁移与数据库预迁移都在改动目标主库之前调用。
func checkTargetMainDBNotSource(job migrateJobRecorder, sources migrateSources, targetMainDB *gorm.DB, targetType string) error {
	if err := checkNotSameDB(job, sources.main, sources.mainType, targetMainDB, targetType,
		i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateMainLabel); err != nil {
		return err
	}
	return checkNotSameDB(job, sources.log, sources.logType, targetMainDB, targetType,
		i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateLogLabel)
}

// checkTargetLogDBNotSource 确认独立的目标日志库不是任何一个源库，比较的顺序同 checkTargetMainDBNotSource：
// 先与源日志库比较，再与源主库比较。
func checkTargetLogDBNotSource(job migrateJobRecorder, sources migrateSources, targetLogDB *gorm.DB, targetType string) error {
	if err := checkNotSameDB(job, sources.log, sources.logType, targetLogDB, targetType,
		i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateLogLabel); err != nil {
		return err
	}
	return checkNotSameDB(job, sources.main, sources.mainType, targetLogDB, targetType,
		i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateMainLabel)
}

// sameDBIdentityTypes 给出同库判定时两侧的连接标识各按哪种类型取得，依次对应 srcType 与 dstType。
// 两侧按同一种查询取得的标识才能相互比较：类型相同时各按这种类型取；两侧同属 PostgreSQL 系
// 而只有一侧是 openGauss 时都按 openGauss 取——openGauss 内核没有 system_identifier，它的实例
// 指纹要由它支持的那组查询取得，这组查询在 PostgreSQL 系的各个内核上都能执行。
func sameDBIdentityTypes(srcType, dstType string) (srcIdentityType string, dstIdentityType string) {
	if inPostgreSQLFamily(srcType) && inPostgreSQLFamily(dstType) &&
		(srcType == infradb.DatabaseTypeOpenGauss) != (dstType == infradb.DatabaseTypeOpenGauss) {
		return infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss
	}
	return srcType, dstType
}

// openTargetMainDB 连接目标主库（仅连接，不建表），返回它的句柄。
func openTargetMainDB(job *DBSameTypeMigrateJob, params DBSameTypeMigrateStartParams, targetType string) (*dbstore.Handle, error) {
	appendMigrateLog(job, i18n.MsgDBMigrateLogConnMain)
	targetMainDB, err := openDBByType(params.TargetDSN, targetType)
	if err != nil {
		return nil, i18n.NewError(i18n.MsgDBMigrateConnectTargetMainFail).WithCause(err)
	}
	return targetMainDB, nil
}

// prepareSameTypeTargetMainDBAfterCheck 让已确认不是源库的目标主库就绪：先确认它是空库（或已带
// Force），通过之后才改动目标库，全新安装执行的轨道按日志数据写入哪个库决定（见
// targetMainInstallTracks）。空库检查不通过时返回错误，此时目标库上没有发生任何 DDL。
func prepareSameTypeTargetMainDBAfterCheck(ctx context.Context, job *DBSameTypeMigrateJob, targetMainDB *dbstore.Handle, params DBSameTypeMigrateStartParams) error {
	appendMigrateLog(job, i18n.MsgDBMigrateLogSchemaMain)
	targetType := dbstore.KindToDBType(targetMainDB.Kind())
	tracks, err := targetMainInstallTracks(targetMainDB, targetType, params.TargetDSN, params.TargetLogDSN, params.IncludeLogs)
	if err != nil {
		return err
	}
	if err := readyTargetMainDB(ctx, targetMainDB, params.Force, tracks); err != nil {
		return err
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogMainReady)
	return nil
}

// openAndCheckTargetLogDB 给出日志数据的写入目标：不迁移日志、或日志目标库与目标主库是同一个库
// （连接串相同，或连接串写法不同但按连接标识与当前模式判断是同一个库）时，就是目标主库的句柄
// （needClose 为 false）；否则连接独立的日志目标库，先校验它不是任何一个源库，再确认它是空库并做
// 全新安装（带 Force 时先清空），返回它的句柄，由调用方关闭。
func openAndCheckTargetLogDB(ctx context.Context, job *DBSameTypeMigrateJob, sources migrateSources, params DBSameTypeMigrateStartParams, targetMainDB *dbstore.Handle, targetType string) (*dbstore.Handle, bool, error) {
	spec, includeLogs, err := resolveTargetLogSpec(params.TargetDSN, params.TargetLogDSN, params.IncludeLogs, targetType)
	if err != nil {
		return nil, false, err
	}
	if !includeLogs || spec.dsn == strings.TrimSpace(params.TargetDSN) {
		// 不拷贝日志，或日志目标库与目标主库是同一个库：日志随主库写入它，主库已校验通过
		return targetMainDB, false, nil
	}

	appendMigrateLog(job, i18n.MsgDBMigrateLogConnLog)
	targetLogDB, err := openTargetLogDB(spec.dsn, spec.dbType, targetMainDB, targetType)
	if err != nil {
		return nil, false, err
	}
	if targetLogDB == targetMainDB {
		// 连接串写法不同，指向的仍是目标主库这个库：日志随主库写入它，主库已校验通过
		return targetMainDB, false, nil
	}

	// 先校验它不是任何一个源库，再确认空库、做全新安装（带 Force 时先清空）
	if err := checkTargetLogDBNotSource(job, sources, targetLogDB.DB, targetType); err != nil {
		_ = closeTarget(targetLogDB)
		return nil, false, err
	}

	if err := readyTargetLogDB(ctx, targetLogDB, targetMainDB, params.Force); err != nil {
		_ = closeTarget(targetLogDB)
		return nil, false, err
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogLogReady)
	return targetLogDB, true, nil
}

func migrateSameTypeMainDBTables(ctx context.Context, job *DBSameTypeMigrateJob, src, dst *dbstore.Handle, params DBSameTypeMigrateStartParams) error {
	for _, step := range dbPreMigrateMainSteps {
		if err := runSameTypeCopyStep(ctx, job, step, src, dst, params); err != nil {
			return err
		}
	}
	return nil
}

func migrateSameTypeLogTable(ctx context.Context, job *DBSameTypeMigrateJob, src, dst *dbstore.Handle, params DBSameTypeMigrateStartParams) error {
	if src == nil {
		return i18n.NewError(i18n.MsgDBMigrateSourceLogDBEmpty)
	}
	if dst == nil {
		return i18n.NewError(i18n.MsgDBMigrateTargetLogDBEmpty)
	}
	return runSameTypeCopyStep(ctx, job, dbPreMigrateLogStep, src, dst, params)
}

// runSameTypeCopyStep 通过 dbPreMigrateStep 接口执行表复制，并将进度回调到同类型迁移的 job
func runSameTypeCopyStep(ctx context.Context, job *DBSameTypeMigrateJob, step dbPreMigrateStep, src, dst *dbstore.Handle, params DBSameTypeMigrateStartParams) error {
	setMigrateStep(job, i18n.MsgDBMigrateStepMigratingTable, map[string]any{"Table": step.Name()})
	appendMigrateLog(job, i18n.MsgDBMigrateLogTableStart, map[string]any{"Table": step.Name()})

	// 使用一个临时的 DBPreMigrateJob 来接收 step.Run 的进度回调
	tmpJob := newDBPreMigrateJob("", job.SourceDBType, job.TargetDBType, DBPreMigrateStartParams{Force: params.Force, Lang: job.jobLang()})
	if err := step.Run(ctx, tmpJob, src, dst, DBPreMigrateStartParams{Force: params.Force, Lang: job.jobLang()}); err != nil {
		appendMigrateLog(job, i18n.MsgDBMigrateLogTableFailed, map[string]any{
			"Table": step.Name(),
			"Error": i18n.ResolveError(job.jobLang(), err, ""),
		})
		return err
	}

	// 将临时 job 的进度同步到同类型迁移的 job
	snap := tmpJob.snapshot()
	for _, t := range snap.Tables {
		job.setTableProgress(t.Name, t.Copied, t.Total)
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogTableDone, map[string]any{"Table": step.Name()})
	return nil
}
