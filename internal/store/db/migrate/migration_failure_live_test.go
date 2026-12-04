package dbmigrate

import (
	"errors"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/topup"
	"gorm.io/gorm"
)

// 本文件在真实库上验证主节点的启动出错即停，存量夹具、故障注入与断言共用 migration_failure_test.go：
//   - 每个步骤依次出错时启动停在这一步（TestLiveStartupStopsAtFailingStep）：网络数据库上对账迁移按模型提交、数据
//     版本按批提交，出错之前提交了的留在库里，版本行与之一致；
//   - PostgreSQL 系上把渠道的 JSON 列、tokens.model_limits 改回 text 的 ALTER 被拒绝时，六库上存量邮箱写回失败时，
//     启动立即返回错误，出错的列与数据保持原样、排在后面的版本与每次启动的处理不执行；排除故障后重新启动，迁移
//     走完并完成转换。

// openLegacyStartupDB 按生产方式打开测试库并交给 dbstore.DB（日志库与主库同库），进程以主节点身份启动；随后
// 按冻结的主库模型建出全部表。库里没有版本表，是一个存量库：启动时经执行器打基线，再执行对账迁移与其余版本。
func openLegacyStartupDB(t *testing.T) *gorm.DB {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	handle := openMainHandleForSeeding(t)
	if err := handle.AutoMigrate(frozenmodels.Main()...); err != nil {
		t.Fatalf("按冻结的主库模型建表失败: %v", err)
	}
	useMainDB(t, handle)
	return handle.DB
}

// columnTypeOf 读回 tableName.columnName 在库里的数据类型。
func columnTypeOf(t *testing.T, handle *gorm.DB, tableName, columnName string) string {
	t.Helper()

	dataType, err := columnDataType(handle, tableName, columnName)
	if err != nil {
		t.Fatalf("读取 %s.%s 的类型失败: %v", tableName, columnName, err)
	}
	return dataType
}

// isJSONTypeFamily 报告列目录报出的类型是否属于 JSON 类型：类型名里带 json，或者以用户自定义类型报出。
func isJSONTypeFamily(dataType string) bool {
	lower := strings.ToLower(dataType)
	return strings.Contains(lower, "json") || lower == "user-defined"
}

// requireVersionRowsAfterInterruptedReconcile 断言一次在版本 2（对账迁移）里中断的启动留下的版本行：主库轨道
// 只有基线行与版本 1 的行，日志库轨道还没有处理。
func requireVersionRowsAfterInterruptedReconcile(t *testing.T) {
	t.Helper()

	kind := dbstore.DB.Kind()
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, []wantApplied{baselineVersionRow, initVersionRow})
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, nil)
}

// requireStartupCompleted 断言一次走完的启动留下的版本行：两条轨道都是存量库升级之后的版本行。
func requireStartupCompleted(t *testing.T) {
	t.Helper()

	kind := dbstore.DB.Kind()
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
}

// TestLiveStartupStopsAtFailingStep 在真实库上验证 TestStartupStopsAtFailingStep 的内容：启动里的各个步骤
// 依次出错时启动停在那一步，见 assertStartupStepsStopAtFailure。
func TestLiveStartupStopsAtFailingStep(t *testing.T) {
	handle := openLegacyStartupDB(t)
	seedStartupStepsPending(t, handle)

	assertStartupStepsStopAtFailure(t, handle)
}

// TestLiveStartupStopsWhenChannelColumnAlterFails PostgreSQL 系：存量实例的渠道 JSON 列是 json 与 jsonb（金仓把
// json 也存成 jsonb，列目录对两种类型都报 jsonb），改回 text 的 ALTER 被拒绝时启动立即返回该错误，循环里排在
// 后面的列与排在其后的版本、每次启动的处理都没有被执行（AutoMigrate 没有把缺的表建回来）；排除故障后重新启动，
// 迁移走完，两列都由对账迁移变回 text，可以写入空串。
func TestLiveStartupStopsWhenChannelColumnAlterFails(t *testing.T) {
	handle := openLegacyStartupDB(t)
	if !isPostgreSQLFamily(dbstore.DB) {
		t.Skip("把渠道的 JSON 列改回 text 只在 PostgreSQL 系的对账迁移里执行")
	}

	// 存量实例：渠道的两个 JSON 列分别是 json 与 jsonb，top_ups 表留给对账迁移里的 AutoMigrate 建回来。
	legacyColumns := []legacyColumnType{{name: "other", dataType: "json"}, {name: "setting", dataType: "jsonb"}}
	for _, column := range legacyColumns {
		replaceColumnType(t, handle, "channels", column)
		if dataType := columnTypeOf(t, handle, "channels", column.name); !isJSONTypeFamily(dataType) {
			t.Fatalf("用例前提：channels.%s 的类型 = %s, want JSON 类型", column.name, dataType)
		}
	}
	if err := handle.Migrator().DropTable(&topupstore.TopUp{}); err != nil {
		t.Fatalf("删除表 top_ups 失败: %v", err)
	}

	injected := errors.New("live test: 渠道列的类型转换被拒绝")
	errorLog := captureMigrateSysError(t)
	stop := rejectColumnAlter(t, handle, "channels", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("ALTER 被拒绝时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "把渠道的 JSON 列改回 text", "channels.other")
	// 出错即停：循环里的第一列转换失败，后面的列没有被处理，两列都还是 JSON 类型。
	for _, column := range legacyColumns {
		if dataType := columnTypeOf(t, handle, "channels", column.name); !isJSONTypeFamily(dataType) {
			t.Errorf("启动出错后 channels.%s 的类型 = %s, want 仍是 JSON 类型", column.name, dataType)
		}
	}
	if handle.Migrator().HasTable(&topupstore.TopUp{}) {
		t.Error("启动在改列类型这一步终止，没有走到 AutoMigrate")
	}
	requireVersionRowsAfterInterruptedReconcile(t)
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	if !handle.Migrator().HasTable(&topupstore.TopUp{}) {
		t.Error("排除故障后迁移走完，缺的表应被建回")
	}
	for _, column := range legacyColumns {
		if dataType := columnTypeOf(t, handle, "channels", column.name); !strings.EqualFold(dataType, "text") {
			t.Errorf("排除故障后重新启动，channels.%s 的类型 = %s, want text", column.name, dataType)
		}
	}
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)

	// 列改回 text 之后可以写入空串。
	const probeName = "alter-failure-probe"
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": probeName, "other": "", "setting": "",
	}).Error; err != nil {
		t.Errorf("列改回 text 之后写入空串失败: %v", err)
	}
}

// TestLiveStartupStopsWhenTokenModelLimitsAlterFails PostgreSQL 系：存量实例的 tokens.model_limits 还是
// varchar(1024)，改成 text 的 ALTER 被拒绝时启动立即返回该错误，列的类型没有变、排在其后的版本与每次启动的
// 处理都没有执行；排除故障后重新启动，迁移走完，列变成 text。
func TestLiveStartupStopsWhenTokenModelLimitsAlterFails(t *testing.T) {
	handle := openLegacyStartupDB(t)
	if !isPostgreSQLFamily(dbstore.DB) {
		t.Skip("把 tokens.model_limits 改成 text 只在 PostgreSQL 系的对账迁移里执行")
	}

	// 存量实例：tokens.model_limits 还是旧版的 varchar(1024)，top_ups 表留给对账迁移里的 AutoMigrate 建回来。
	const column = "model_limits"
	replaceColumnType(t, handle, "tokens", legacyColumnType{name: column, dataType: "varchar(1024)"})
	if dataType := columnTypeOf(t, handle, "tokens", column); strings.EqualFold(dataType, "text") {
		t.Fatalf("用例前提：tokens.%s 的类型 = %s, want 不是 text", column, dataType)
	}
	if err := handle.Migrator().DropTable(&topupstore.TopUp{}); err != nil {
		t.Fatalf("删除表 top_ups 失败: %v", err)
	}

	injected := errors.New("live test: tokens.model_limits 的类型转换被拒绝")
	errorLog := captureMigrateSysError(t)
	stop := rejectColumnAlter(t, handle, "tokens", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("ALTER 被拒绝时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "把 tokens.model_limits 改为 text", "tokens.model_limits")
	if dataType := columnTypeOf(t, handle, "tokens", column); strings.EqualFold(dataType, "text") {
		t.Errorf("启动出错后 tokens.%s 的类型 = %s, want 仍是旧版类型", column, dataType)
	}
	if handle.Migrator().HasTable(&topupstore.TopUp{}) {
		t.Error("启动在改列类型这一步终止，没有走到 AutoMigrate")
	}
	requireVersionRowsAfterInterruptedReconcile(t)
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	if !handle.Migrator().HasTable(&topupstore.TopUp{}) {
		t.Error("排除故障后迁移走完，缺的表应被建回")
	}
	if dataType := columnTypeOf(t, handle, "tokens", column); !strings.EqualFold(dataType, "text") {
		t.Errorf("排除故障后重新启动，tokens.%s 的类型 = %s, want text", column, dataType)
	}
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)
}

// TestLiveStartupStopsWhenEmailBackfillFails 存量邮箱写回失败时启动返回错误：邮箱保持原样，排在邮箱归一后面的
// 数据版本与每次启动的处理都没有执行，主库轨道没有邮箱归一的版本行，也不输出 SysError；排除故障后重新启动，
// 迁移走完：邮箱归一，聊天广场的配置行被删除，两条轨道的版本行是存量库升级之后的版本行。
func TestLiveStartupStopsWhenEmailBackfillFails(t *testing.T) {
	handle := openLegacyStartupDB(t)

	// 存量实例：一个邮箱还不是规范形式的用户，聊天广场的配置行还在。
	if err := handle.Model(&userstore.User{}).Create(map[string]any{
		"username": startupLegacyUser, "password": "placeholder", "email": startupLegacyEmail,
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	createStartupOptionRow(t, handle, startupChatOptionKey, "{}")

	injected := errors.New("live test: 邮箱写回被拒绝")
	errorLog := captureMigrateSysError(t)
	stop := failUpdatesOfTable(t, handle, "users", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("邮箱写回失败时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "email normalization backfill failed")
	if email := userStringColumnOf(t, handle, startupLegacyUser, "email"); email == nil || *email != startupLegacyEmail {
		t.Errorf("写回失败后邮箱 = %s, want 保持 %s", describeOptionalString(email), startupLegacyEmail)
	}
	if !optionRowExists(t, handle, startupChatOptionKey) {
		t.Error("启动在邮箱归一这一步终止，排在它后面的聊天广场清理不应删除配置行")
	}
	assertStartupVersionRowsAfterFailure(t, handle, emailBackfillStep)
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	if email := userStringColumnOf(t, handle, startupLegacyUser, "email"); email == nil || *email != "startup@example.com" {
		t.Errorf("排除故障后邮箱 = %s, want startup@example.com", describeOptionalString(email))
	}
	if optionRowExists(t, handle, startupChatOptionKey) {
		t.Error("排除故障后重新启动，聊天广场的配置行应当被删除")
	}
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)
}
