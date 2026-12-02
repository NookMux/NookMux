package optioncontroller_test

import "testing"

// consoleMigrationAuditStore 清空当前库、走生产启动路径建表，写入迁移前的配置项 values，
// 打开审计并让它记录前后差异。
func consoleMigrationAuditStore(t *testing.T, values map[string]string) {
	t.Helper()
	consoleMigrateStoreWith(t, values)
	enableConsoleMigrationAudit(t)
}

// TestLiveMigrateConsoleSettingIsAudited 迁移成功后在各库上留下一条审计记录：before 是迁移前
// 的取值，after 是迁移写入的 console_setting.* 取值。
func TestLiveMigrateConsoleSettingIsAudited(t *testing.T) {
	assertConsoleMigrationIsAudited(t, consoleMigrationAuditStore)
}

// TestLiveMigrateConsoleSettingAuditNeedsChangedOptions 没有旧键时迁移在各库上不留审计记录；
// 迁移成功后重复调用不再增加审计记录。
func TestLiveMigrateConsoleSettingAuditNeedsChangedOptions(t *testing.T) {
	assertConsoleMigrationAuditNeedsChangedOptions(t, consoleMigrationAuditStore)
}

// TestLiveMigrateConsoleSettingAuditsOnlyCompletedMigration 中途失败而返回 500 的迁移在各库上
// 不留审计记录，排除故障后重试成功的那次留下。
func TestLiveMigrateConsoleSettingAuditsOnlyCompletedMigration(t *testing.T) {
	assertConsoleMigrationAuditsOnlyCompletedMigration(t, consoleMigrationAuditStore)
}
