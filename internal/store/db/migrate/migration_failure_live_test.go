package dbmigrate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上验证启动迁移出错即停，故障注入与断言共用 migration_failure_test.go：
//   - PostgreSQL 系上把渠道的 JSON-like 列、tokens.model_limits 改回 TEXT 的 ALTER 被拒绝时，
//     六库上存量邮箱写回失败时，migrateDB 立即返回错误，出错的列与数据保持原样、排在后面的
//     步骤（包括 AutoMigrate）不执行；排除故障后重跑，迁移走完并完成转换；
//   - AutoMigrate 前后的各个步骤逐个出错（TestLiveMigrateDBStopsAtFailingStep）。

// markerRemovedChatPlaygroundKey 是聊天广场下线清理的一次性迁移标记，这一步排在邮箱
// 回填之后。
const markerRemovedChatPlaygroundKey = "data_migration.removed_chat_playground.v1.done"

// rejectColumnAlter 让启动迁移里改 table 列类型的 ALTER 语句都带着 injected 失败，返回
// 解除注入的函数。
func rejectColumnAlter(t *testing.T, table string, injected error) func() {
	t.Helper()

	const callback = "live_test:reject_column_alter"
	fragment := "ALTER TABLE " + table + " ALTER COLUMN"
	if err := dbstore.DB.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), fragment) {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册语句回调失败: %v", err)
	}
	return func() {
		if err := dbstore.DB.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除语句回调失败: %v", err)
		}
	}
}

// dropTableForAutoMigrate 删掉一张表：迁移走到 AutoMigrate 时会把它建回来，用来判断
// 迁移有没有走到 AutoMigrate。
func dropTableForAutoMigrate(t *testing.T, model any) {
	t.Helper()

	if err := dbstore.DB.Migrator().DropTable(model); err != nil {
		t.Fatalf("删除表失败: %v", err)
	}
	if dbstore.DB.Migrator().HasTable(model) {
		t.Fatalf("删除之后 %T 仍然存在", model)
	}
}

// columnTypeOf 读回 tableName.columnName 在库里的数据类型。
func columnTypeOf(t *testing.T, tableName, columnName string) string {
	t.Helper()

	dataType, err := columnDataType(dbstore.DB.DB, tableName, columnName)
	if err != nil {
		t.Fatalf("读取 %s.%s 的类型失败: %v", tableName, columnName, err)
	}
	return dataType
}

// isJSONTypeFamily 报告列目录报出的类型是否属于 JSON 类型：类型名里带 json，或者以
// 用户自定义类型报出。
func isJSONTypeFamily(dataType string) bool {
	lower := strings.ToLower(dataType)
	return strings.Contains(lower, "json") || lower == "user-defined"
}

// requireMigrationMarker 断言 marker 这条一次性迁移标记在主库里存在。
func requireMigrationMarker(t *testing.T, marker string) {
	t.Helper()

	done, err := optionstore.IsDataMigrationDone(marker)
	if err != nil {
		t.Fatalf("读取标记 %s 失败: %v", marker, err)
	}
	if !done {
		t.Fatalf("用例前提：标记 %s 应存在", marker)
	}
}

// removeMigrationMarker 删掉 marker 这条一次性迁移标记，要求这一行存在。
func removeMigrationMarker(t *testing.T, marker string) {
	t.Helper()

	result := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: marker}).Delete(&optionstore.Option{})
	if result.Error != nil {
		t.Fatalf("删除标记 %s 失败: %v", marker, result.Error)
	}
	if result.RowsAffected != 1 {
		t.Fatalf("删除标记 %s 的 RowsAffected = %d, want 1", marker, result.RowsAffected)
	}
}

// legacyColumnType 是一个要恢复成旧版类型的列：列名与旧版的数据类型。
type legacyColumnType struct {
	name     string
	dataType string
}

// replaceColumnType 把 tableName.columnName 换成 dataType 的可空列，等价于存量实例里这一列
// 还是旧版类型。
func replaceColumnType(t *testing.T, tableName string, column legacyColumnType) {
	t.Helper()

	if err := dbstore.DB.Exec(fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", tableName, column.name)).Error; err != nil {
		t.Fatalf("删除 %s.%s 失败: %v", tableName, column.name, err)
	}
	if err := dbstore.DB.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tableName, column.name, column.dataType)).Error; err != nil {
		t.Fatalf("把 %s.%s 加回成 %s 失败: %v", tableName, column.name, column.dataType, err)
	}
}

// TestLiveMigrateDBStopsWhenChannelColumnAlterFails PostgreSQL 系：存量实例的渠道 JSON-like
// 列是 json 与 jsonb（金仓把 json 也存成 jsonb，列目录对两种类型都报 jsonb），改回 TEXT 的
// ALTER 被拒绝时迁移立即返回该错误，循环里排在后面的列与排在其后的步骤都没有被处理
// （AutoMigrate 不会把缺的表建回来）；排除故障后重跑，两列都由这一步变回 TEXT，可以写入
// 空串。
func TestLiveMigrateDBStopsWhenChannelColumnAlterFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if !infradb.UsingPostgreSQL {
		t.Skip("启动迁移里把渠道的 JSON-like 列改回 TEXT 只在 PostgreSQL 系执行")
	}

	// 存量实例：渠道的两个 JSON-like 列分别是 json 与 jsonb。
	legacyColumns := []legacyColumnType{{name: "other", dataType: "json"}, {name: "setting", dataType: "jsonb"}}
	for _, column := range legacyColumns {
		replaceColumnType(t, "channels", column)
		if dataType := columnTypeOf(t, "channels", column.name); !isJSONTypeFamily(dataType) {
			t.Fatalf("用例前提：channels.%s 的类型 = %s, want JSON 类型", column.name, dataType)
		}
	}
	dropTableForAutoMigrate(t, &voicestore.Voice{})

	injected := errors.New("live test: 渠道列的类型转换被拒绝")
	stop := rejectColumnAlter(t, "channels", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("ALTER 被拒绝时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "channels.other")
	// 出错即停：循环里的第一列转换失败，后面的列没有被处理，两列都还是 JSON 类型。
	for _, column := range legacyColumns {
		if dataType := columnTypeOf(t, "channels", column.name); !isJSONTypeFamily(dataType) {
			t.Errorf("迁移出错后 channels.%s 的类型 = %s, want 仍是 JSON 类型", column.name, dataType)
		}
	}
	if dbstore.DB.Migrator().HasTable(&voicestore.Voice{}) {
		t.Error("迁移在改列类型这一步终止，没有走到 AutoMigrate")
	}

	stop()
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	if !dbstore.DB.Migrator().HasTable(&voicestore.Voice{}) {
		t.Error("排除故障后迁移走完，缺的表应被建回")
	}
	for _, column := range legacyColumns {
		if dataType := columnTypeOf(t, "channels", column.name); !strings.EqualFold(dataType, "text") {
			t.Errorf("排除故障后重跑，channels.%s 的类型 = %s, want text", column.name, dataType)
		}
	}
	// 列改回 TEXT 之后可以写入空串。
	const probeName = "alter-failure-probe"
	t.Cleanup(func() {
		if err := dbstore.DB.Where("name = ?", probeName).Delete(&channelstore.Channel{}).Error; err != nil {
			t.Errorf("清理渠道 %s 失败: %v", probeName, err)
		}
	})
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": probeName, "other": "", "setting": "",
	}).Error; err != nil {
		t.Errorf("列改回 TEXT 之后写入空串失败: %v", err)
	}
}

// TestLiveMigrateDBStopsWhenTokenModelLimitsAlterFails PostgreSQL 系：存量实例的
// tokens.model_limits 还是 varchar(1024)，改成 text 的 ALTER 被拒绝时迁移立即返回该错误，
// 列的类型没有变、排在其后的步骤都没有执行；排除故障后重跑，列变成 text。
func TestLiveMigrateDBStopsWhenTokenModelLimitsAlterFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if !infradb.UsingPostgreSQL {
		t.Skip("启动迁移里把 tokens.model_limits 改成 text 只在 PostgreSQL 系执行")
	}

	// 存量实例：tokens.model_limits 还是旧版的 varchar(1024)。
	const column = "model_limits"
	replaceColumnType(t, "tokens", legacyColumnType{name: column, dataType: "varchar(1024)"})
	if dataType := columnTypeOf(t, "tokens", column); strings.EqualFold(dataType, "text") {
		t.Fatalf("用例前提：tokens.%s 的类型 = %s, want 不是 text", column, dataType)
	}
	dropTableForAutoMigrate(t, &voicestore.Voice{})

	injected := errors.New("live test: tokens.model_limits 的类型转换被拒绝")
	stop := rejectColumnAlter(t, "tokens", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("ALTER 被拒绝时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "tokens.model_limits")
	if dataType := columnTypeOf(t, "tokens", column); strings.EqualFold(dataType, "text") {
		t.Errorf("迁移出错后 tokens.%s 的类型 = %s, want 仍是旧版类型", column, dataType)
	}
	if dbstore.DB.Migrator().HasTable(&voicestore.Voice{}) {
		t.Error("迁移在改列类型这一步终止，没有走到 AutoMigrate")
	}

	stop()
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	if !dbstore.DB.Migrator().HasTable(&voicestore.Voice{}) {
		t.Error("排除故障后迁移走完，缺的表应被建回")
	}
	if dataType := columnTypeOf(t, "tokens", column); !strings.EqualFold(dataType, "text") {
		t.Errorf("排除故障后重跑，tokens.%s 的类型 = %s, want text", column, dataType)
	}
}

// TestLiveMigrateDBStopsWhenEmailBackfillFails 存量邮箱写回失败时启动迁移返回错误：邮箱
// 保持原样、不留下标记，排在回填后面的步骤（聊天广场清理）没有执行，也不输出 SysError；
// 排除故障后重跑，迁移走完，邮箱归一、标记落下、聊天广场的配置行被删除。
func TestLiveMigrateDBStopsWhenEmailBackfillFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	// 存量实例：一个邮箱还是非规范形式的用户，邮箱回填与聊天广场清理都还没有做过，
	// 聊天广场的配置行还在。
	const username = "pending-normalize"
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": username, "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	const chatOptionKey = "Chats"
	if err := dbstore.DB.Create(&optionstore.Option{Key: chatOptionKey, Value: "{}"}).Error; err != nil {
		t.Fatalf("写入聊天广场的配置行失败: %v", err)
	}
	requireMigrationMarker(t, emailNormalizeBackfillMarker)
	removeMigrationMarker(t, emailNormalizeBackfillMarker)
	requireMigrationMarker(t, markerRemovedChatPlaygroundKey)
	removeMigrationMarker(t, markerRemovedChatPlaygroundKey)

	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 邮箱写回被拒绝")
	stop := failUpdatesOfTable(t, dbstore.DB.DB, "users", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("邮箱写回失败时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "email normalization backfill failed")
	if got := userEmailOf(t, username); got == nil || *got != "Foo@Example.com" {
		t.Errorf("写回失败后邮箱 = %s, want 保持 Foo@Example.com", describeOptionalString(got))
	}
	if optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Error("邮箱回填没有跑完却留下了标记")
	}
	if !optionRowExists(t, dbstore.DB.DB, chatOptionKey) {
		t.Error("迁移在邮箱回填这一步终止，排在它后面的聊天广场清理不应删除配置行")
	}
	if optionRowExists(t, dbstore.DB.DB, markerRemovedChatPlaygroundKey) {
		t.Error("迁移在邮箱回填这一步终止，聊天广场清理不应留下标记")
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	if got := userEmailOf(t, username); got == nil || *got != "foo@example.com" {
		t.Errorf("排除故障后邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if !optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Error("排除故障后重跑没有留下邮箱回填的标记")
	}
	if optionRowExists(t, dbstore.DB.DB, chatOptionKey) {
		t.Error("排除故障后重跑，聊天广场的配置行应当被删除")
	}
}

// TestLiveMigrateDBStopsAtFailingStep 在真实库上验证 TestMigrateDBStopsAtFailingStep 的内容：启动
// 迁移里 AutoMigrate 前后的各个步骤依次出错时 migrateDB 停在出错的那一步，见
// assertStartupStepsStopAtFailure。待迁移的状态（seedStartupStepsPending）恢复在一个已经按生产启动
// 路径（InitDB）建好表的库里。
func TestLiveMigrateDBStopsAtFailingStep(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	seedStartupStepsPending(t, dbstore.DB.DB)

	assertStartupStepsStopAtFailure(t, dbstore.DB.DB)
}
