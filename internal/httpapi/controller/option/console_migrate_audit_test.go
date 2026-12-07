package optioncontroller_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm/clause"
)

// consoleMigrationAuditDescription 是控制台配置迁移的审计描述。
const consoleMigrationAuditDescription = "迁移旧控制台配置"

// consoleMigrationAuditSetup 准备一次迁移前的状态：写入配置项 values，打开审计并让它记录
// 前后差异。
type consoleMigrationAuditSetup func(t *testing.T, values map[string]string)

// enableConsoleMigrationAudit 打开审计并让它记录前后差异，测试结束后复原。审计记录由后台
// 任务写入：清理时先等它落库，再复原全局量。
func enableConsoleMigrationAudit(t *testing.T) {
	t.Helper()
	setting := operation.GetAuditSetting()
	previous := *setting
	setting.Enabled, setting.RecordDiff = true, true
	t.Cleanup(func() { *setting = previous })
	t.Cleanup(runtime.WaitRelayTasks)
}

// setupConsoleMigrationAuditTestDB 用 SQLite 写入迁移前的配置项 values，建出审计日志表，
// 打开审计。
func setupConsoleMigrationAuditTestDB(t *testing.T, values map[string]string) {
	t.Helper()
	setupConsoleMigrateTestDBWith(t, values)
	if err := dbstore.DB.AutoMigrate(&auditstore.AuditLog{}); err != nil {
		t.Fatalf("建审计日志表失败: %v", err)
	}
	enableConsoleMigrationAudit(t)
}

// consoleMigrationAuditLogs 等后台任务把审计记录写完，返回系统设置模块的审计记录，按主键
// 升序。
func consoleMigrationAuditLogs(t *testing.T) []auditstore.AuditLog {
	t.Helper()
	runtime.WaitRelayTasks()
	if !operation.IsAuditEnabled() || !operation.IsAuditRecordDiff() || !operation.IsAuditModuleEnabled(auditstore.AuditModuleOption) {
		t.Fatal("迁移之后审计应仍然打开、记录前后差异并覆盖系统设置模块，否则审计记录的有无说明不了迁移有没有被审计")
	}
	var logs []auditstore.AuditLog
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "module"}, Value: auditstore.AuditModuleOption}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&logs).Error; err != nil {
		t.Fatalf("读取审计记录失败: %v", err)
	}
	return logs
}

// consoleAuditValue 把一个配置项取值换成审计记录里的形态：JSON 文本按解析后的值比较，
// 其余文本原样比较。
func consoleAuditValue(text string) any {
	if len(text) > 0 && (text[0] == '{' || text[0] == '[') {
		var parsed any
		if err := jsonx.Unmarshal([]byte(text), &parsed); err == nil {
			return parsed
		}
	}
	return text
}

// assertConsoleAuditData 断言审计记录的一侧数据（JSON 文本）恰为 want。
func assertConsoleAuditData(t *testing.T, side string, data string, want map[string]any) {
	t.Helper()
	got := map[string]any{}
	if data != "" {
		if err := jsonx.Unmarshal([]byte(data), &got); err != nil {
			t.Fatalf("解析审计记录的 %s 失败: %v（%s）", side, err, data)
		}
	}
	for key, value := range got {
		if text, ok := value.(string); ok {
			got[key] = consoleAuditValue(text)
		}
	}
	if !reflect.DeepEqual(got, want) {
		encoded, err := jsonx.Marshal(want)
		if err != nil {
			t.Fatalf("序列化期望的 %s 失败: %v", side, err)
		}
		t.Errorf("审计记录的 %s = %s, want %s", side, data, encoded)
	}
}

// assertNoConsoleMigrationAudit 断言迁移没有留下审计记录。
func assertNoConsoleMigrationAudit(t *testing.T) {
	t.Helper()
	if logs := consoleMigrationAuditLogs(t); len(logs) != 0 {
		t.Errorf("没有配置被改动的迁移留下了 %d 条审计记录, want 0 条", len(logs))
	}
}

// assertConsoleMigrationAudited 断言迁移留下恰好一条控制台配置迁移的审计记录。
//
// given 是这次迁移开始前存在的配置项：其中的旧键连同迁移前的取值进 before，迁移后已从
// options 表删除，在 after 里为空。written 是这次迁移写入的 console_setting.* 配置项：迁移前已有
// 的取值进 before，没有则为空；迁移后的取值（读回自 options 表）进 after。
func assertConsoleMigrationAudited(t *testing.T, given map[string]string, written []string) {
	t.Helper()
	logs := consoleMigrationAuditLogs(t)
	if len(logs) != 1 {
		t.Fatalf("迁移留下的审计记录 = %d 条, want 1 条", len(logs))
	}
	log := logs[0]
	if log.Module != auditstore.AuditModuleOption || log.ActionType != auditstore.AuditActionUpdate ||
		log.Description != consoleMigrationAuditDescription {
		t.Errorf("审计记录的模块、操作、描述 = %q、%q、%q, want %q、%q、%q",
			log.Module, log.ActionType, log.Description,
			auditstore.AuditModuleOption, auditstore.AuditActionUpdate, consoleMigrationAuditDescription)
	}

	before := make(map[string]any, len(given))
	after := make(map[string]any, len(given))
	for key, value := range given {
		if slices.Contains(legacyConsoleKeys, key) {
			before[key] = consoleAuditValue(value)
			after[key] = nil
		}
	}
	for _, key := range written {
		if value, ok := given[key]; ok {
			before[key] = consoleAuditValue(value)
		} else {
			before[key] = nil
		}
		value, found := optionValue(t, key)
		if !found {
			t.Fatalf("迁移后缺少配置项 %s", key)
		}
		after[key] = consoleAuditValue(value)
	}
	assertConsoleAuditData(t, "before-data", log.BeforeData, before)
	assertConsoleAuditData(t, "after-data", log.AfterData, after)
}

// consoleMigrationAuditCase 是一个迁移成功的审计场景。
type consoleMigrationAuditCase struct {
	name string
	// given 是这次迁移开始前存在的配置项。
	given map[string]string
	// written 是这次迁移写入的 console_setting.* 配置项。
	written []string
	// migrate 执行迁移并断言迁移结果。
	migrate func(t *testing.T)
}

// consoleMigrationAuditCases 是迁移成功的审计场景。
var consoleMigrationAuditCases = []consoleMigrationAuditCase{
	{
		name:    "全部旧键",
		given:   legacyConsoleOptions,
		written: consoleMigratedKeys,
		migrate: assertConsoleMigrateSucceeds,
	},
	{
		// 旧键之外还有一个迁移前已在控制台内容设置里保存的公告列表，迁移用旧键的公告覆盖它。
		name: "覆盖迁移前已有的控制台配置",
		given: withLegacyValue("console_setting.announcements",
			`[{"id":9,"content":"迁移前在控制台内容设置里保存的公告","publishDate":"2026-11-25T08:00:00Z","type":"success"}]`),
		written: consoleMigratedKeys,
		migrate: assertConsoleMigrateSucceeds,
	},
	{
		name:    "只有部分旧键",
		given:   partialConsoleOptions,
		written: []string{"console_setting.api_info", "console_setting.announcements"},
		migrate: assertConsoleMigratePartialLegacyKeys,
	},
}

// clearedLegacyConsoleOptions 是删除旧键失败之后、重试之前的配置项：旧键的行都在，取值
// 已被清空。
func clearedLegacyConsoleOptions() map[string]string {
	values := make(map[string]string, len(legacyConsoleKeys))
	for _, key := range legacyConsoleKeys {
		values[key] = ""
	}
	return values
}

// assertConsoleMigrationIsAudited 迁移成功后留下一条审计记录：before 是迁移前的取值（旧键，
// 以及被覆盖的 console_setting.* 已有的取值），after 是迁移写入的 console_setting.* 取值。
func assertConsoleMigrationIsAudited(t *testing.T, setup consoleMigrationAuditSetup) {
	t.Helper()
	for _, c := range consoleMigrationAuditCases {
		t.Run(c.name, func(t *testing.T) {
			setup(t, c.given)
			c.migrate(t)
			assertConsoleMigrationAudited(t, c.given, c.written)
		})
	}
}

// assertConsoleMigrationAuditNeedsChangedOptions 没有旧键时迁移不改动配置，不留审计记录；
// 迁移成功后重复调用不再改动配置，审计记录仍只有一条。
func assertConsoleMigrationAuditNeedsChangedOptions(t *testing.T, setup consoleMigrationAuditSetup) {
	t.Helper()
	t.Run("没有旧键", func(t *testing.T) {
		setup(t, withoutLegacyConsoleOptions)
		assertConsoleMigrateSucceedsWithoutLegacyKeys(t)
		assertNoConsoleMigrationAudit(t)
	})
	t.Run("重复调用", func(t *testing.T) {
		setup(t, legacyConsoleOptions)
		assertConsoleMigrateIsIdempotent(t)
		assertConsoleMigrationAudited(t, legacyConsoleOptions, consoleMigratedKeys)
	})
}

// assertConsoleMigrationAuditsOnlyCompletedMigration 迁移中途失败而返回 500 的那次调用不留
// 审计记录；排除故障后重试成功，审计记录的 before 是成功那次迁移开始前的取值。
func assertConsoleMigrationAuditsOnlyCompletedMigration(t *testing.T, setup consoleMigrationAuditSetup) {
	t.Helper()
	t.Run("删除旧键失败后重试", func(t *testing.T) {
		setup(t, legacyConsoleOptions)
		assertConsoleMigrateReportsDeleteFailure(t)
		// 失败的那次已经写入 console_setting.* 并把旧键清空，重试只删除旧键的行。
		assertConsoleMigrationAudited(t, clearedLegacyConsoleOptions(), nil)
	})
	for _, c := range malformedConsoleOptionCases {
		t.Run("旧值修正后重试/"+c.name, func(t *testing.T) {
			setup(t, c.values)
			assertConsoleMigrateKeepsLegacyValuesWhenInvalid(t, c)
			// 换算不了的那次调用不触库；修正旧值之后是一次完整迁移。
			assertConsoleMigrationAudited(t, legacyConsoleOptions, consoleMigratedKeys)
		})
	}
}

// TestMigrateConsoleSettingIsAudited 迁移成功后留下一条审计记录：before 是迁移前的取值，
// after 是迁移写入的 console_setting.* 取值。
func TestMigrateConsoleSettingIsAudited(t *testing.T) {
	assertConsoleMigrationIsAudited(t, setupConsoleMigrationAuditTestDB)
}

// TestMigrateConsoleSettingAuditNeedsChangedOptions 没有旧键时迁移不留审计记录；迁移成功后
// 重复调用不再增加审计记录。
func TestMigrateConsoleSettingAuditNeedsChangedOptions(t *testing.T) {
	assertConsoleMigrationAuditNeedsChangedOptions(t, setupConsoleMigrationAuditTestDB)
}

// TestMigrateConsoleSettingAuditsOnlyCompletedMigration 中途失败而返回 500 的迁移不留审计
// 记录，排除故障后重试成功的那次留下。
func TestMigrateConsoleSettingAuditsOnlyCompletedMigration(t *testing.T) {
	assertConsoleMigrationAuditsOnlyCompletedMigration(t, setupConsoleMigrationAuditTestDB)
}
