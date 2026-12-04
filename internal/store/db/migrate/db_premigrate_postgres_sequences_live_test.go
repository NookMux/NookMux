package dbmigrate

import (
	"context"
	"fmt"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 本文件在真实数据库上验证迁移作业末尾修复自增序列的范围是目标库连接的当前模式（见 resetPGFamilyTargetSequences、
// resetPostgresOwnedSequences）：TestLiveMigrateJobResetsSequencesOfCurrentSchema 以普通账号把数据库预迁移与同类型迁移的
// 整个作业各执行一次。用例往当前库之外的数据库写入数据，由 NOOKMUX_TEST_CROSS_KINDS=1 打开；目标库的选择
// （guardRotateTarget）与 db_migrate_target_guard_live_test.go 共用。

// guardSequenceSchema 是目标库里另一个带自增序列的模式：与目标主库在同一个库里，不属于本应用。
const guardSequenceSchema = "nookmux_test_sequence_schema"

// guardSequenceTable 与 guardSequenceRowID 是 guardSequenceSchema 里那张带自增主键的表，以及带着显式主键写进去的那一行：
// 序列因此还停在初始状态，表里已有的主键却是 guardSequenceRowID。
const (
	guardSequenceTable = "other_app_table"
	guardSequenceRowID = 700
)

// guardSequenceInitialState 是刚建出的序列的状态：当前值是起始值，还没有取过值。
const guardSequenceInitialState = "1/false"

// guardSequenceTargetKinds 是 TestLiveMigrateJobResetsSequencesOfCurrentSchema 可以充当目标库的数据库：PostgreSQL 系的三种。
var guardSequenceTargetKinds = []storetest.Kind{storetest.KindPostgres, storetest.KindOpenGauss, storetest.KindKingbase}

// TestLiveMigrateJobResetsSequencesOfCurrentSchema PostgreSQL 系目标库上的整个迁移作业（数据库预迁移与同类型迁移各一次）
// 以普通账号执行成功，修复自增序列的范围是目标库连接的当前模式：
//   - 目标库所在的库里另有带自增序列的模式时（用例建出的 guardSequenceSchema；金仓上另有 sys_catalog、sys_hm 这样的系统
//     模式），迁移作业成功，作业日志里修复的序列数等于当前模式里各表拥有的序列数；
//   - 当前模式里各表的自增序列重置到对应列的最大值：迁移之后给每张带自增主键的表不带主键写入一行，写入成功，新行的
//     主键是原有最大值加一；
//   - 其它模式里的序列不动。
//
// 源库是当前库：主库的每张表写入三行、日志表写入两行，主键从 1 起。数据库预迁移面对的是空的目标库；同类型迁移的作业
// 接在它之后对同一个目标库执行（带 Force），它与数据库预迁移共用拷贝步骤与序列修复。同类型迁移的作业在这里直接调用
// 它的执行函数（源库与目标库种类相同的要求由入口 StartDBSameTypeMigrate 检查），源库与目标库的种类因此可以不同。
// 目标库取 PostgreSQL 系的三种库里当前库的下一种（见 guardRotateTarget），当前库不在其中时取 PostgreSQL：三种库各作为
// 当前库跑一遍时，各自充当一次目标库。
func TestLiveMigrateJobResetsSequencesOfCurrentSchema(t *testing.T) {
	requireCrossKinds(t)
	initGuardI18n(t)
	current := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	copyLiveEmptyTarget(t, dbstore.DB.DB)
	wantRows := guardSeedSourceRows(t, 3, 2)

	target, ok := guardRotateTarget(t, current, guardSequenceTargetKinds)
	if !ok {
		t.Skip("没有 PostgreSQL 系的库可以充当目标库")
	}
	sourceType := guardDBType(t, current)
	targetType := guardDBType(t, target)
	targetHandle := guardOpenTarget(t, target)
	guardCreateSequenceSchema(t, targetHandle)
	t.Logf("源库 %s，目标库 %s", current.Kind, target.Kind)
	models := map[string]any{}
	for _, model := range mainDBModels() {
		models[parseCopySchema(t, targetHandle.DB, model).Table] = model
	}

	t.Run("数据库预迁移", func(t *testing.T) {
		params := DBPreMigrateStartParams{TargetDSN: target.DSN, IncludeLogs: true}
		job := newDBPreMigrateJob("", sourceType, targetType, params)

		if err := runDBPreMigrateJobWithContext(context.Background(), job, params); err != nil {
			t.Fatalf("迁移任务失败: %v", err)
		}

		requireJobResetSequences(t, targetHandle, job.snapshot().Logs, models, wantRows)
	})

	t.Run("同类型迁移", func(t *testing.T) {
		params := DBSameTypeMigrateStartParams{TargetDSN: target.DSN, IncludeLogs: true, Force: true}
		job := newDBSameTypeMigrateJob("", sourceType, params)

		if err := runDBSameTypeMigrateJobWithContext(context.Background(), job, params); err != nil {
			t.Fatalf("迁移任务失败: %v", err)
		}

		requireJobResetSequences(t, targetHandle, job.snapshot().Logs, models, wantRows)
	})
}

// guardSeedSourceRows 给源库主库的每张表写入 count 行、日志表写入 logCount 行，主键从 1 起连续（日志库与主库是同一个库，
// 日志表是其中的一张）。返回每张表的行数。拷贝到目标库之后，自增序列不重置就停在初始值，不带主键写入的第一行与主键 1 重复。
func guardSeedSourceRows(t *testing.T, count int, logCount int) map[string]int64 {
	t.Helper()

	rowsByTable := map[string]int64{}
	for _, model := range mainDBModels() {
		rows := int64(count)
		if _, isLog := model.(*logstore.Log); isLog {
			rows = int64(logCount)
		}
		seedGuardRows(t, dbstore.DB.DB, model, int(rows))
		rowsByTable[parseCopySchema(t, dbstore.DB.DB, model).Table] = rows
	}
	return rowsByTable
}

// guardCreateSequenceSchema 在 handle 所连的库里建出另一个模式 guardSequenceSchema，模式里有一张带自增主键的表
// guardSequenceTable，并带着显式主键写入一行（主键 guardSequenceRowID）。测试结束时删除这个模式。
func guardCreateSequenceSchema(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	drop := func() error {
		return handle.Exec("DROP SCHEMA IF EXISTS " + guardSequenceSchema + " CASCADE").Error
	}
	if err := drop(); err != nil {
		t.Fatalf("删除模式 %s 失败: %v", guardSequenceSchema, err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Errorf("删除模式 %s 失败: %v", guardSequenceSchema, err)
		}
	})
	if err := handle.Exec("CREATE SCHEMA " + guardSequenceSchema).Error; err != nil {
		t.Fatalf("建模式 %s 失败: %v", guardSequenceSchema, err)
	}
	table := guardSequenceSchema + "." + guardSequenceTable
	if err := handle.Exec("CREATE TABLE " + table + " (id serial PRIMARY KEY, note text)").Error; err != nil {
		t.Fatalf("建表 %s 失败: %v", table, err)
	}
	if err := handle.Exec(fmt.Sprintf("INSERT INTO %s (id, note) VALUES (%d, 'kept')", table, guardSequenceRowID)).Error; err != nil {
		t.Fatalf("给表 %s 写入一行失败: %v", table, err)
	}
}

// guardRequireOtherSequenceUntouched 断言另一个模式 guardSequenceSchema 里的表与序列保持原样：表里只有带着显式主键写入的
// 那一行，序列还在初始状态。
func guardRequireOtherSequenceUntouched(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	table := guardSequenceSchema + "." + guardSequenceTable
	var rows int64
	if err := handle.DB.Raw("SELECT COUNT(*) FROM " + table).Row().Scan(&rows); err != nil {
		t.Fatalf("统计表 %s 的行数失败: %v", table, err)
	}
	if rows != 1 {
		t.Errorf("另一个模式里的表 %s 的行数 = %d，want 1", table, rows)
	}
	var state string
	sequence := table + "_id_seq"
	if err := handle.DB.Raw("SELECT last_value::text || '/' || is_called::text FROM " + sequence).Row().Scan(&state); err != nil {
		t.Fatalf("读取另一个模式里的序列 %s 的状态失败: %v", sequence, err)
	}
	if state != guardSequenceInitialState {
		t.Errorf("另一个模式里的序列 %s 的状态 = %q（当前值/是否取过值），want %q", sequence, state, guardSequenceInitialState)
	}
}

// requireJobResetSequences 断言迁移作业结束时目标库的序列已经修复：作业日志里写着修复的序列数，等于目标库当前模式里各表
// 拥有的序列数；其中每个序列所属的列是一张应用表的自增主键，表里的行数与源库相同（wantRows），不带主键再写入一行时
// 写入成功、新行的主键是原有最大值加一。另一个模式里的表与序列保持原样。models 按表名给出各表对应的模型。
func requireJobResetSequences(t *testing.T, target *dbstore.Handle, jobLogs []string, models map[string]any, wantRows map[string]int64) {
	t.Helper()

	schema, err := currentSchema(target.DB)
	if err != nil {
		t.Fatalf("读取目标库连接的当前模式失败: %v", err)
	}
	seqs, err := listPostgresOwnedSequences(target.DB, schema)
	if err != nil {
		t.Fatalf("列出目标库当前模式 %s 里的序列失败: %v", schema, err)
	}
	if len(seqs) == 0 {
		t.Fatal("用例前提不成立：目标库的当前模式里没有表拥有的序列")
	}
	if !strings.Contains(strings.Join(jobLogs, "\n"), fmt.Sprintf("目标主库自增序列已修复：%d 个", len(seqs))) {
		t.Errorf("迁移作业的日志应记下修复的序列数 %d，得到 %q", len(seqs), jobLogs)
	}
	for _, seq := range seqs {
		model, ok := models[seq.TableName]
		if !ok {
			t.Errorf("目标库当前模式里的序列 %s 属于表 %s，这张表不是本应用的表", seq.name(), seq.owner())
			continue
		}
		sch := parseCopySchema(t, target.DB, model)
		pk := sch.PrioritizedPrimaryField
		if pk == nil || pk.DBName != seq.ColumnName {
			t.Errorf("序列 %s 所属的列 %s 不是表 %s 的主键", seq.name(), seq.owner(), sch.Table)
			continue
		}
		want, ok := wantRows[sch.Table]
		if !ok {
			t.Errorf("表 %s 不在源库的主库表里", sch.Table)
			continue
		}
		if rows := targetRows(t, target.DB, model); rows != want {
			t.Errorf("迁移之后表 %s 的行数 = %d，want %d", sch.Table, rows, want)
			continue
		}
		row := copyLiveSeedRow(t, sch.Table, sch, 99, copyLiveRowValues)
		delete(row, pk.DBName)
		if err := target.Table(sch.Table).Create(&row).Error; err != nil {
			t.Errorf("迁移之后给表 %s 不带主键写入一行失败，自增序列没有重置到这一列的最大值: %v", sch.Table, err)
			continue
		}
		var maxID int64
		if err := target.Table(sch.Table).Unscoped().Select("MAX(" + target.Statement.Quote(pk.DBName) + ")").Row().Scan(&maxID); err != nil {
			t.Fatalf("读取表 %s 的最大主键失败: %v", sch.Table, err)
		}
		if maxID != want+1 {
			t.Errorf("迁移之后表 %s 不带主键写入一行后的最大主键 = %d，want %d（原有 %d 行的最大主键加一）", sch.Table, maxID, want+1, want)
		}
	}
	guardRequireOtherSequenceUntouched(t, target)
}
