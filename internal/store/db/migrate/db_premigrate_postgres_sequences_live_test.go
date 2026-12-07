package dbmigrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// 本文件在真实数据库上验证迁移作业末尾修复自增序列的范围是目标库连接的当前模式里属于本应用的表（见
// resetPGFamilyTargetSequences、resetPostgresOwnedSequences）：TestLiveMigrateJobResetsSequencesOfCurrentSchema 以普通账号
// 把数据库预迁移与同类型迁移的整个作业各执行一次。用例往当前库之外的数据库写入数据，由 NOOKMUX_TEST_CROSS_KINDS=1 打开；
// 目标库的选择（guardRotateTarget）与 db_migrate_target_guard_live_test.go 共用。

// guardSequenceSchema 是目标库里另一个带自增序列的模式：和目标主库在同一个库里，不属于本应用。
const guardSequenceSchema = "nookmux_test_sequence_schema"

// guardSequenceTable 与 guardSequenceRowID 是 guardSequenceSchema 里那张带自增主键的表，以及带着显式主键写进去的那一行：
// 序列因此还停在初始状态，表里已有的主键却是 guardSequenceRowID。
const (
	guardSequenceTable = "other_app_table"
	guardSequenceRowID = 700
)

// guardFreshSequenceState 是刚建出的序列的状态（当前值/是否取过值）：当前值是起始值，还没有取过值。
const guardFreshSequenceState = "1/false"

// guardForeignTable 是目标库当前模式里另一张不属于本应用的表：名字里有空格与大写字母，写出它的名字要加双引号。
const guardForeignTable = "NookMux Test Foreign Table"

// guardForeignRowID 是带着显式主键写进 guardForeignTable 的那一行的主键。
const guardForeignRowID = 700

// guardSequenceTargetKinds 是 TestLiveMigrateJobResetsSequencesOfCurrentSchema 可以充当目标库的数据库：PostgreSQL 系的三种。
var guardSequenceTargetKinds = []storetest.Kind{storetest.KindPostgres, storetest.KindOpenGauss, storetest.KindKingbase}

// TestLiveMigrateJobResetsSequencesOfCurrentSchema PostgreSQL 系目标库上的整个迁移作业（数据库预迁移与同类型迁移各一次）
// 以普通账号执行成功，修复自增序列的范围是目标库连接的当前模式里属于本应用的表：
//   - 应用表清单里带自增主键的表，它们的序列逐个重置到对应列的最大值：迁移之后给每张表不带主键写入一行，写入成功，
//     新行的主键是原有最大值加一；作业日志里修复的序列数等于这些序列的个数；
//   - 当前模式里另有一张名字要加双引号、不属于本应用的表（guardForeignTable）时作业不受影响：迁移账号读不了这张表，
//     作业成功说明没有读它，它的序列也没有被改动，表里的行保持原样；
//   - 目标库所在的库里另有带自增序列的模式时（用例建出的 guardSequenceSchema；金仓上另有 sys_catalog、sys_hm 这样的
//     系统模式），那个模式里的表与序列保持原样。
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
	guardCreateForeignTable(t, targetHandle)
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

	guardRequireForeignTableUntouched(t, targetHandle)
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
		return handle.Exec("DROP SCHEMA IF EXISTS ? CASCADE", clause.Column{Name: guardSequenceSchema}).Error
	}
	if err := drop(); err != nil {
		t.Fatalf("删除模式 %s 失败: %v", guardSequenceSchema, err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Errorf("删除模式 %s 失败: %v", guardSequenceSchema, err)
		}
	})
	if err := handle.Exec("CREATE SCHEMA ?", clause.Column{Name: guardSequenceSchema}).Error; err != nil {
		t.Fatalf("建模式 %s 失败: %v", guardSequenceSchema, err)
	}
	table := guardSequenceSchema + "." + guardSequenceTable
	if err := handle.Exec("CREATE TABLE ? (? serial PRIMARY KEY, ? text)", clause.Table{Name: table}, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("建表 %s 失败: %v", table, err)
	}
	if err := handle.Exec("INSERT INTO ? (?, ?) VALUES (?, 'kept')", clause.Table{Name: table}, clause.Column{Name: "id"}, clause.Column{Name: "note"}, guardSequenceRowID).Error; err != nil {
		t.Fatalf("给表 %s 写入一行失败: %v", table, err)
	}
}

// guardRequireOtherSequenceUntouched 断言另一个模式 guardSequenceSchema 里的表与序列保持原样：表里只有带着显式主键写入的
// 那一行，序列还在初始状态。
func guardRequireOtherSequenceUntouched(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	table := guardSequenceSchema + "." + guardSequenceTable
	var rows int64
	if err := handle.DB.Raw("SELECT COUNT(*) FROM ?", clause.Table{Name: table}).Row().Scan(&rows); err != nil {
		t.Fatalf("统计表 %s 的行数失败: %v", table, err)
	}
	if rows != 1 {
		t.Errorf("另一个模式里的表 %s 的行数 = %d，want 1", table, rows)
	}
	sequence := table + "_id_seq"
	if state := guardSequenceState(t, handle, sequence); state != guardFreshSequenceState {
		t.Errorf("另一个模式里的序列 %s 的状态 = %q（当前值/是否取过值），want %q", sequence, state, guardFreshSequenceState)
	}
}

// guardCurrentUser 给出 handle 所连连接的账号。
func guardCurrentUser(t *testing.T, handle *dbstore.Handle) string {
	t.Helper()

	var user string
	if err := handle.DB.Raw("SELECT current_user::text").Row().Scan(&user); err != nil {
		t.Fatalf("读出连接的账号失败: %v", err)
	}
	return user
}

// guardSequenceState 读出序列 sequence 的状态，写成「当前值/是否取过值」。
func guardSequenceState(t *testing.T, handle *dbstore.Handle, sequence string) string {
	t.Helper()

	var state string
	if err := handle.DB.Raw("SELECT ?::text || '/' || ?::text FROM ?", clause.Column{Name: "last_value"}, clause.Column{Name: "is_called"}, clause.Table{Name: sequence}).Row().Scan(&state); err != nil {
		t.Fatalf("读取序列 %s 的状态失败: %v", sequence, err)
	}
	return state
}

// guardForeignSequence 是表 guardForeignTable 的自增主键所用的序列：按 bigserial 的命名规则跟着表名走。
func guardForeignSequence() string {
	return guardForeignTable + "_id_seq"
}

// guardCreateForeignTable 在 handle 所连连接的当前模式里建出不属于本应用的表 guardForeignTable（带自增主键），带着显式
// 主键写入一行（主键 guardForeignRowID），再收回迁移账号（这个连接的账号）对它的 SELECT 权限：此后迁移作业读取这张表
// 会出错，作业成功就说明没有读它。测试结束时发还这项权限。
func guardCreateForeignTable(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	table := clause.Table{Name: guardForeignTable}
	if err := handle.Exec("DROP TABLE IF EXISTS ?", table).Error; err != nil {
		t.Fatalf("删除当前模式里的表 %s 失败: %v", guardForeignTable, err)
	}
	if err := handle.Exec("CREATE TABLE ? (? bigserial PRIMARY KEY, ? text)", table, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("在当前模式里建出表 %s 失败: %v", guardForeignTable, err)
	}
	if err := handle.Exec("INSERT INTO ? (?, ?) VALUES (?, 'kept')", table, clause.Column{Name: "id"}, clause.Column{Name: "note"}, guardForeignRowID).Error; err != nil {
		t.Fatalf("给表 %s 写入一行失败: %v", guardForeignTable, err)
	}
	user := guardCurrentUser(t, handle)
	account := clause.Column{Name: user}
	t.Cleanup(func() {
		if err := handle.Exec("GRANT SELECT ON TABLE ? TO ?", table, account).Error; err != nil {
			t.Errorf("发还账号 %s 对表 %s 的 SELECT 权限失败: %v", user, guardForeignTable, err)
		}
	})
	if err := handle.Exec("REVOKE SELECT ON TABLE ? FROM ?", table, account).Error; err != nil {
		t.Fatalf("收回账号 %s 对表 %s 的 SELECT 权限失败: %v", user, guardForeignTable, err)
	}
	var rows int64
	if err := handle.DB.Raw("SELECT COUNT(*) FROM ?", table).Row().Scan(&rows); err == nil {
		t.Fatalf("用例前提不成立：收回 SELECT 权限之后账号 %s 仍读得到表 %s", user, guardForeignTable)
	}
}

// guardRequireForeignTableUntouched 发还迁移账号对 guardForeignTable 的 SELECT 权限，并断言这张表与它的序列保持原样：
// 表里只有带着显式主键写入的那一行，序列还在初始状态。
func guardRequireForeignTableUntouched(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	table := clause.Table{Name: guardForeignTable}
	if err := handle.Exec("GRANT SELECT ON TABLE ? TO ?", table, clause.Column{Name: guardCurrentUser(t, handle)}).Error; err != nil {
		t.Fatalf("发还对表 %s 的 SELECT 权限失败: %v", guardForeignTable, err)
	}
	var rows int64
	if err := handle.DB.Raw("SELECT COUNT(*) FROM ?", table).Row().Scan(&rows); err != nil {
		t.Fatalf("统计表 %s 的行数失败: %v", guardForeignTable, err)
	}
	if rows != 1 {
		t.Errorf("当前模式里不属于本应用的表 %s 的行数 = %d，want 1", guardForeignTable, rows)
	}
	guardRequireForeignSequenceUntouched(t, handle)
}

// guardRequireForeignSequenceUntouched 断言当前模式里不属于本应用的表 guardForeignTable 的序列还在初始状态。迁移账号
// 读不了这张表，作业读取它时会以出错告终，所以作业成功时没有读取过这张表。
func guardRequireForeignSequenceUntouched(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	if state := guardSequenceState(t, handle, guardForeignSequence()); state != guardFreshSequenceState {
		t.Errorf("表 %s 的序列的状态 = %q（当前值/是否取过值），want %q", guardForeignTable, state, guardFreshSequenceState)
	}
}

// liveOwnedSequencesOfCurrentSchema 列出 handle 所连连接的当前模式里各表所拥有的序列，只按表所在的模式过滤、不按表名
// 过滤：结果里既有本应用的表拥有的序列，也有当前模式里不属于本应用的表拥有的序列。relkind 取 'S'（PostgreSQL 与金仓的
// 序列）与 'z'（openGauss 的序列）。
func liveOwnedSequencesOfCurrentSchema(t *testing.T, handle *dbstore.Handle) []pgOwnedSequence {
	t.Helper()

	schema, err := currentSchema(handle.DB)
	if err != nil {
		t.Fatalf("读取目标库连接的当前模式失败: %v", err)
	}
	const q = "SELECT tn.nspname AS schema_name, s.relname AS sequence_name, t.relname AS table_name, a.attname AS column_name" +
		" FROM pg_class s JOIN pg_depend d ON d.objid = s.oid JOIN pg_class t ON t.oid = d.refobjid" +
		" JOIN pg_namespace tn ON tn.oid = t.relnamespace" +
		" JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid" +
		" WHERE s.relkind IN ('S', 'z') AND d.deptype = 'a' AND tn.nspname = ? ORDER BY t.relname, a.attname"
	var seqs []pgOwnedSequence
	if err := handle.DB.Raw(q, schema).Scan(&seqs).Error; err != nil {
		t.Fatalf("列出目标库当前模式 %s 里的序列失败: %v", schema, err)
	}
	return seqs
}

// requireJobResetSequences 断言迁移作业结束时目标库的序列已经修复，修复的范围是当前模式里属于本应用的表：
//   - 核对对象是应用表清单里带自增主键的表。目标库当前模式里主库模型的表（本应用的表）所拥有的序列，每一条都属于
//     一张这样的表的自增主键，这张表在应用表名清单 legacyAppTables 里；主库模型的表带自增主键而 legacyAppTables 没有列出它时这里
//     失败，迁移作业不会重置它的序列。逐个核对序列已经重置（requireSequenceReset）：表里的行数与源库相同（wantRows），
//     不带主键再写入一行时写入成功、新行的主键是原有最大值加一；
//   - 作业日志里写着修复的序列数，等于这些序列的条数；
//   - 当前模式里不属于本应用的表（guardForeignTable）与另一个模式里的表（guardSequenceSchema 里的表）所拥有的序列
//     保持原样。
//
// models 按表名给出主库模型的表对应的模型。
func requireJobResetSequences(t *testing.T, target *dbstore.Handle, jobLogs []string, models map[string]any, wantRows map[string]int64) {
	t.Helper()

	var fixed []pgOwnedSequence
	for _, seq := range liveOwnedSequencesOfCurrentSchema(t, target) {
		if seq.TableName == guardForeignTable {
			continue
		}
		model, ok := models[seq.TableName]
		if !ok {
			t.Errorf("目标库当前模式里的序列 %s 属于表 %s，这张表不是本应用的表", seq.name(), seq.owner())
			continue
		}
		if !slices.Contains(legacyAppTables, seq.TableName) {
			t.Errorf("表 %s 带自增主键，应用表名清单 legacyAppTables 里没有列出它，迁移作业不会重置序列 %s", seq.TableName, seq.name())
		}
		want, ok := wantRows[seq.TableName]
		if !ok {
			t.Errorf("表 %s 不在源库的主库表里", seq.TableName)
			continue
		}
		requireSequenceReset(t, target, seq, model, want)
		fixed = append(fixed, seq)
	}
	if len(fixed) == 0 {
		t.Fatal("用例前提不成立：目标库的当前模式里没有本应用的表拥有的序列")
	}
	t.Logf("目标库当前模式里属于本应用的表拥有 %d 个序列", len(fixed))
	if !strings.Contains(strings.Join(jobLogs, "\n"), fmt.Sprintf("目标主库自增序列已修复：%d 个", len(fixed))) {
		t.Errorf("迁移作业的日志应记下修复的序列数 %d，得到 %q", len(fixed), jobLogs)
	}
	guardRequireForeignSequenceUntouched(t, target)
	guardRequireOtherSequenceUntouched(t, target)
}

// requireSequenceReset 断言 seq 所属的列是 model 对应的表的自增主键，序列已经重置到这一列的最大值：表里的行数与源库
// 相同（want），不带主键再写入一行时写入成功，新行的主键是原有最大值加一。
func requireSequenceReset(t *testing.T, target *dbstore.Handle, seq pgOwnedSequence, model any, want int64) {
	t.Helper()

	sch := parseCopySchema(t, target.DB, model)
	pk := sch.PrioritizedPrimaryField
	if pk == nil || pk.DBName != seq.ColumnName {
		t.Errorf("序列 %s 所属的列 %s 不是表 %s 的主键", seq.name(), seq.owner(), sch.Table)
		return
	}
	if rows := targetRows(t, target.DB, model); rows != want {
		t.Errorf("迁移之后表 %s 的行数 = %d，want %d", sch.Table, rows, want)
		return
	}
	row := copyLiveSeedRow(t, sch.Table, sch, 99, copyLiveRowValues)
	delete(row, pk.DBName)
	if err := target.Table(sch.Table).Create(&row).Error; err != nil {
		t.Errorf("迁移之后给表 %s 不带主键写入一行失败，自增序列没有重置到这一列的最大值: %v", sch.Table, err)
		return
	}
	var maxID int64
	if err := target.Table(sch.Table).Unscoped().Select("MAX(?)", clause.Column{Name: pk.DBName}).Row().Scan(&maxID); err != nil {
		t.Fatalf("读取表 %s 的最大主键失败: %v", sch.Table, err)
	}
	if maxID != want+1 {
		t.Errorf("迁移之后表 %s 不带主键写入一行后的最大主键 = %d，want %d（原有 %d 行的最大主键加一）", sch.Table, maxID, want+1, want)
	}
}
