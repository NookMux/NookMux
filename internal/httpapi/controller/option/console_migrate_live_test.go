package optioncontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/db/migrate"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// consoleMigrateStore 清空当前库、走生产启动路径建表，写入迁移前的配置项，
// 再按生产启动顺序把配置载入内存。
func consoleMigrateStore(t *testing.T) {
	t.Helper()
	consoleMigrateStoreWith(t, legacyConsoleOptions)
}

// consoleMigrateStoreWith 清空当前库、走生产启动路径建表，写入给定的配置项，
// 再按生产启动顺序把配置载入内存。
func consoleMigrateStoreWith(t *testing.T, values map[string]string) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	seedOptions(t, values)
	if err := optionstore.InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}
}

// TestLiveMigrateConsoleSetting 控制台配置迁移在各库上把旧键搬到 console_setting.*
// 并删除旧键的行；删除语句里的 key 是保留字列。
func TestLiveMigrateConsoleSetting(t *testing.T) {
	consoleMigrateStore(t)
	assertConsoleMigrateSucceeds(t)
}

// TestLiveMigrateConsoleSettingReportsDeleteFailure 删除旧键的语句失败时，
// 迁移端点在各库上返回 500 而不是成功。
func TestLiveMigrateConsoleSettingReportsDeleteFailure(t *testing.T) {
	consoleMigrateStore(t)
	assertConsoleMigrateReportsDeleteFailure(t)
}

// TestLiveMigrateConsoleSettingWithoutLegacyKeys 没有旧键时迁移端点在各库上返回
// 成功，不写入 console_setting.* 也不改动其它配置项。
func TestLiveMigrateConsoleSettingWithoutLegacyKeys(t *testing.T) {
	consoleMigrateStoreWith(t, withoutLegacyConsoleOptions)
	assertConsoleMigrateSucceedsWithoutLegacyKeys(t)
}

// TestLiveMigrateConsoleSettingIsIdempotent 迁移成功后重复调用在各库上仍返回成功，
// 结果不变。
func TestLiveMigrateConsoleSettingIsIdempotent(t *testing.T) {
	consoleMigrateStore(t)
	assertConsoleMigrateIsIdempotent(t)
}

// TestLiveMigrateConsoleSettingKeepsLegacyValuesWhenInvalid 旧值换算不了时，迁移端点在各库上
// 返回 500：旧键原样保留、新键未被写入；出问题的旧值修正后重试完成。
func TestLiveMigrateConsoleSettingKeepsLegacyValuesWhenInvalid(t *testing.T) {
	for _, c := range malformedConsoleOptionCases {
		t.Run(c.name, func(t *testing.T) {
			consoleMigrateStoreWith(t, c.values)
			assertConsoleMigrateKeepsLegacyValuesWhenInvalid(t, c)
		})
	}
}

// TestLiveMigrateConsoleSettingPartialLegacyKeys 只存在部分旧键、且旧值含 emoji 与超长
// 文本时，迁移端点在各库上只搬存在的旧键：值为空的旧键行同样被删除，缺少
// UptimeKumaSlug 时不生成监控分组。
func TestLiveMigrateConsoleSettingPartialLegacyKeys(t *testing.T) {
	consoleMigrateStoreWith(t, partialConsoleOptions)
	assertConsoleMigratePartialLegacyKeys(t)
}

// TestLiveMigrateConsoleSettingClearsUptimeKumaCache 迁移在各库上写入监控分组后，Uptime Kuma
// 的运行状态快照失效，下一次读取按迁移写入的分组重新抓取。
func TestLiveMigrateConsoleSettingClearsUptimeKumaCache(t *testing.T) {
	assertConsoleMigrateClearsUptimeKumaCache(t, consoleMigrateStoreWith)
}
