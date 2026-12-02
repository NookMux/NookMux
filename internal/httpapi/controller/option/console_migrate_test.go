package optioncontroller_test

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/config/manager"
	"github.com/NookMux/NookMux/internal/httpapi/controller/option"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// legacyConsoleKeys 是控制台配置迁移端点读取并删除的旧键。
var legacyConsoleKeys = []string{"ApiInfo", "Announcements", "FAQ", "UptimeKumaUrl", "UptimeKumaSlug"}

// legacyConsoleOptions 是迁移前的配置项：旧控制台键，以及一个不在迁移范围内、
// 迁移后必须原样保留的键。
var legacyConsoleOptions = map[string]string{
	"ApiInfo":        `[{"url":"https://api.example","route":"/v1","description":"接口地址","color":"#112233"}]`,
	"Announcements":  `[{"id":1,"content":"维护通知：周四凌晨升级","publishDate":"2026-11-20T08:00:00Z","type":"ongoing","extra":"预计两小时"}]`,
	"FAQ":            `[{"question":"如何获取密钥","answer":"在令牌页面创建"},{"title":"如何充值","content":"在钱包页面充值"},{"question":"","answer":"缺少问题"}]`,
	"UptimeKumaUrl":  "https://status.example",
	"UptimeKumaSlug": "live-slug",
	"SystemName":     "控制台迁移测试站",
}

// consoleMigratedKeys 是迁移端点写入的新键：已注册配置模块 console_setting 的四个字段。
var consoleMigratedKeys = []string{"console_setting.api_info", "console_setting.announcements", "console_setting.faq", "console_setting.uptime_kuma_groups"}

// withoutLegacyConsoleOptions 不含旧键，没有可迁移的内容。
var withoutLegacyConsoleOptions = map[string]string{
	"SystemName": "无旧键测试站",
}

// partialConsoleOptions 只含部分旧键：UptimeKumaSlug 缺失，FAQ 的值为空，
// ApiInfo 与 Announcements 的旧值带 emoji，公告正文是超长文本。
var partialConsoleOptions = map[string]string{
	"ApiInfo":       `[{"url":"https://api.example","route":"/v1","description":"接口地址🚀","color":"#112233"}]`,
	"Announcements": `[{"id":1,"content":"` + strings.Repeat("维护通知：周四凌晨升级。", 1500) + `🚀","publishDate":"2026-11-20T08:00:00Z","type":"default"}]`,
	"FAQ":           "",
	"UptimeKumaUrl": "https://status.example",
	"SystemName":    "部分旧键测试站",
}

// seedOptions 以 map 行写入配置项。
func seedOptions(t *testing.T, values map[string]string) {
	t.Helper()
	for key, value := range values {
		err := dbstore.DB.Model(&optionstore.Option{}).Create(map[string]any{
			"key":   key,
			"value": value,
		}).Error
		if err != nil {
			t.Fatalf("写入配置项 %s 失败: %v", key, err)
		}
	}
}

// optionValue 读回一个配置项的值，配置项不存在时 found 为 false。
func optionValue(t *testing.T, key string) (value string, found bool) {
	t.Helper()
	var rows []optionstore.Option
	err := dbstore.DB.Where(map[string]any{"key": key}).Find(&rows).Error
	if err != nil {
		t.Fatalf("读回配置项 %s 失败: %v", key, err)
	}
	if len(rows) > 1 {
		t.Fatalf("配置项 %s 有 %d 行，主键应唯一", key, len(rows))
	}
	if len(rows) == 0 {
		return "", false
	}
	return rows[0].Value, true
}

// callMigrateConsoleSetting 以测试上下文调用迁移端点，返回状态码与 success。
func callMigrateConsoleSetting(t *testing.T) (int, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	optioncontroller.MigrateConsoleSetting(c)
	var body struct {
		Success bool `json:"success"`
	}
	if err := jsonx.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v（状态码 %d，响应 %.200s）", err, recorder.Code, recorder.Body.String())
	}
	return recorder.Code, body.Success
}

// assertOptionValue 断言一个配置项存在且值与 want 完全相同。
func assertOptionValue(t *testing.T, key string, want string) {
	t.Helper()
	value, found := optionValue(t, key)
	if !found {
		t.Fatalf("迁移后缺少配置项 %s", key)
	}
	if value != want {
		t.Fatalf("配置项 %s = %q, want %q", key, value, want)
	}
}

// assertJSONValue 断言一个配置项存在且值与 wantJSON 是同一个 JSON 值。
func assertJSONValue(t *testing.T, key string, wantJSON string) {
	t.Helper()
	value, found := optionValue(t, key)
	if !found {
		t.Fatalf("迁移后缺少配置项 %s", key)
	}
	var got, want any
	if err := jsonx.Unmarshal([]byte(value), &got); err != nil {
		t.Fatalf("配置项 %s 的值不是 JSON：%v（%s）", key, err, value)
	}
	if err := jsonx.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("期望值不是 JSON：%v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("配置项 %s = %s, want %s", key, value, wantJSON)
	}
}

// assertLegacyKeysDeleted 断言旧键的行全部删除、迁移范围外的键原样保留。
func assertLegacyKeysDeleted(t *testing.T) {
	t.Helper()
	for _, key := range legacyConsoleKeys {
		if _, found := optionValue(t, key); found {
			t.Errorf("迁移后旧键 %s 仍在 options 表里", key)
		}
	}
	if value, found := optionValue(t, "SystemName"); !found || value != legacyConsoleOptions["SystemName"] {
		t.Errorf("迁移范围外的 SystemName = %q（存在 %v）, want 原样保留", value, found)
	}
}

// assertConsoleMigrateSucceeds 迁移端点把旧键搬到 console_setting.* 并删除旧键的行。
func assertConsoleMigrateSucceeds(t *testing.T) {
	t.Helper()
	status, success := callMigrateConsoleSetting(t)
	if status != http.StatusOK || !success {
		t.Fatalf("迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	assertConsoleMigratedValues(t)
}

// assertConsoleMigratedValues 断言迁移的结果：console_setting.* 的取值、旧键的行已删除、迁移
// 范围外的配置项原样保留。
func assertConsoleMigratedValues(t *testing.T) {
	t.Helper()
	assertJSONValue(t, "console_setting.api_info", legacyConsoleOptions["ApiInfo"])
	// 公告原样搬到新键。
	assertJSONValue(t, "console_setting.announcements", legacyConsoleOptions["Announcements"])
	// title/content 是旧字段名，迁移后统一为 question/answer；问题为空的条目丢弃。
	assertJSONValue(t, "console_setting.faq", `[{"question":"如何获取密钥","answer":"在令牌页面创建"},{"question":"如何充值","answer":"在钱包页面充值"}]`)
	assertJSONValue(t, "console_setting.uptime_kuma_groups", `[{"id":1,"categoryName":"old","url":"https://status.example","slug":"live-slug","description":""}]`)
	assertLegacyKeysDeleted(t)
	assertConsoleMigratedConfig(t, consoleMigratedKeys)
}

// assertConsoleMigratedConfig 断言迁移产物进了已注册的配置：written 列出的每个键都是已注册
// 配置模块导出的键，并且内存里的配置已经取到 options 表里的迁移结果。控制台内容设置页与
// 公开状态接口读的都是这份内存配置。
func assertConsoleMigratedConfig(t *testing.T, written []string) {
	t.Helper()
	registered := manager.GlobalConfig.ExportAllConfigs()
	for _, key := range written {
		value, found := optionValue(t, key)
		if !found {
			t.Fatalf("迁移后缺少配置项 %s", key)
		}
		loaded, ok := registered[key]
		if !ok {
			t.Errorf("迁移写入的 %s 不是已注册配置模块的键", key)
			continue
		}
		if loaded != value {
			t.Errorf("迁移之后内存配置里的 %s = %q, want 与 options 表一致 %q", key, loaded, value)
		}
	}
}

// assertConsoleMigrateReportsDeleteFailure 删除旧键的语句失败时迁移端点返回
// 500 而不是成功；排除故障后重试，迁移完成。
func assertConsoleMigrateReportsDeleteFailure(t *testing.T) {
	t.Helper()
	const callback = "test:fail_delete"
	// 回调经 tx.AddError 让删除语句失败；返回值是该语句累计的错误，由执行删除的一方取用。
	if err := dbstore.DB.Callback().Delete().Before("gorm:delete").Register(callback, func(tx *gorm.DB) {
		_ = tx.AddError(errors.New("注入的删除失败"))
	}); err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}

	if status, success := callMigrateConsoleSetting(t); status != http.StatusInternalServerError || success {
		t.Fatalf("删除失败时迁移端点返回 %d、success = %v, want 500、false", status, success)
	}
	if _, found := optionValue(t, "SystemName"); !found {
		t.Fatal("迁移范围外的 SystemName 不应受影响")
	}
	var left []string
	for _, key := range legacyConsoleKeys {
		if _, found := optionValue(t, key); found {
			left = append(left, key)
		}
	}
	if !slices.Equal(left, legacyConsoleKeys) {
		t.Errorf("删除失败后残留的旧键 = %q, want %q 全部仍在", left, legacyConsoleKeys)
	}

	if err := dbstore.DB.Callback().Delete().Remove(callback); err != nil {
		t.Fatalf("移除删除回调失败: %v", err)
	}
	if status, success := callMigrateConsoleSetting(t); status != http.StatusOK || !success {
		t.Fatalf("重试时迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	// 重试前已写入的 console_setting.* 保持原值，旧键被删除。
	assertJSONValue(t, "console_setting.announcements", legacyConsoleOptions["Announcements"])
	assertLegacyKeysDeleted(t)
}

// malformedConsoleOptionCase 是一个「旧值不合要求」的用例：broken 是出问题的旧键，
// values 是迁移前的配置项。
type malformedConsoleOptionCase struct {
	name   string
	broken string
	values map[string]string
}

// malformedConsoleOptionCases 覆盖四种换算不了的旧值：Announcements、FAQ、ApiInfo 各是
// 一段纯文本，ApiInfo 是 JSON 但不是接口地址列表。
var malformedConsoleOptionCases = []malformedConsoleOptionCase{
	{name: "Announcements 是纯文本", broken: "Announcements", values: withLegacyValue("Announcements", "维护通知：周四凌晨升级")},
	{name: "FAQ 是纯文本", broken: "FAQ", values: withLegacyValue("FAQ", "常见问题：如何获取密钥")},
	{name: "ApiInfo 是纯文本", broken: "ApiInfo", values: withLegacyValue("ApiInfo", "https://api.example")},
	{name: "ApiInfo 不是接口地址列表", broken: "ApiInfo", values: withLegacyValue("ApiInfo", `{"url":"https://api.example","route":"/v1"}`)},
}

// withLegacyValue 返回 legacyConsoleOptions 的一份副本，其中 key 的旧值换成 value。
func withLegacyValue(key string, value string) map[string]string {
	values := maps.Clone(legacyConsoleOptions)
	values[key] = value
	return values
}

// assertConsoleMigrateKeepsLegacyValuesWhenInvalid 旧值换算不了时迁移端点返回 500：全部
// 旧键的行原样保留，没有任何 console_setting.* 被写入，迁移范围外的配置项不受影响。出问题的
// 旧值修正之后重试，迁移完成。
func assertConsoleMigrateKeepsLegacyValuesWhenInvalid(t *testing.T, c malformedConsoleOptionCase) {
	t.Helper()

	if status, success := callMigrateConsoleSetting(t); status != http.StatusInternalServerError || success {
		t.Fatalf("旧值换算不了时迁移端点返回 %d、success = %v, want 500、false", status, success)
	}
	for key, want := range c.values {
		assertOptionValue(t, key, want)
	}
	for _, key := range consoleMigratedKeys {
		if _, found := optionValue(t, key); found {
			t.Errorf("旧值换算不了时不应写入 %s", key)
		}
	}

	// 排除故障：把出问题的旧值修正为可换算的值，重试后迁移完成。
	if err := optionstore.UpdateOption(c.broken, legacyConsoleOptions[c.broken]); err != nil {
		t.Fatalf("修正旧键 %s 的值失败: %v", c.broken, err)
	}
	if status, success := callMigrateConsoleSetting(t); status != http.StatusOK || !success {
		t.Fatalf("旧值修正后重试时迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	assertConsoleMigratedValues(t)
}

// setupConsoleMigrateTestDB 用 SQLite 准备迁移前的配置项。
func setupConsoleMigrateTestDB(t *testing.T) {
	t.Helper()
	setupConsoleMigrateTestDBWith(t, legacyConsoleOptions)
}

// setupConsoleMigrateTestDBWith 用 SQLite 建表并写入给定的配置项。
func setupConsoleMigrateTestDBWith(t *testing.T, values map[string]string) {
	t.Helper()
	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "console-migrate.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	if err := db.AutoMigrate(&optionstore.Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB, dbstore.LOG_DB = handle, handle
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭 SQLite 连接失败: %v", err)
			}
		}
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
	})
	seedOptions(t, values)
	if err := optionstore.InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}
}

// assertConsoleMigrateSucceedsWithoutLegacyKeys 没有旧键时迁移端点返回成功，
// 不写入 console_setting.*，迁移范围外的配置项原样保留。
func assertConsoleMigrateSucceedsWithoutLegacyKeys(t *testing.T) {
	t.Helper()
	for _, key := range consoleMigratedKeys {
		if _, found := optionValue(t, key); found {
			t.Fatalf("迁移前已存在 %s", key)
		}
	}
	status, success := callMigrateConsoleSetting(t)
	if status != http.StatusOK || !success {
		t.Fatalf("没有旧键时迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	for _, key := range consoleMigratedKeys {
		if _, found := optionValue(t, key); found {
			t.Errorf("没有旧键时不应写入 %s", key)
		}
	}
	assertOptionValue(t, "SystemName", withoutLegacyConsoleOptions["SystemName"])
}

// assertConsoleMigrateIsIdempotent 迁移成功后重复调用仍返回成功，结果不变。
func assertConsoleMigrateIsIdempotent(t *testing.T) {
	t.Helper()
	assertConsoleMigrateSucceeds(t)
	status, success := callMigrateConsoleSetting(t)
	if status != http.StatusOK || !success {
		t.Fatalf("重复调用时迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	assertJSONValue(t, "console_setting.api_info", legacyConsoleOptions["ApiInfo"])
	assertJSONValue(t, "console_setting.announcements", legacyConsoleOptions["Announcements"])
	assertLegacyKeysDeleted(t)
}

// assertConsoleMigratePartialLegacyKeys 只搬存在的旧键：值为空的旧键行同样被删除，
// 缺少 UptimeKumaSlug 时不生成监控分组，带 emoji 与超长文本的旧值原样搬到新键。
func assertConsoleMigratePartialLegacyKeys(t *testing.T) {
	t.Helper()
	if _, found := optionValue(t, "FAQ"); !found {
		t.Fatal("迁移前应存在值为空的 FAQ 行")
	}
	status, success := callMigrateConsoleSetting(t)
	if status != http.StatusOK || !success {
		t.Fatalf("只有部分旧键时迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	for _, key := range legacyConsoleKeys {
		if key == "UptimeKumaSlug" {
			continue
		}
		if _, found := optionValue(t, key); found {
			t.Errorf("迁移后旧键 %s 仍在 options 表里", key)
		}
	}
	for _, key := range []string{"console_setting.faq", "console_setting.uptime_kuma_groups"} {
		if _, found := optionValue(t, key); found {
			t.Errorf("旧键缺失或为空时不应写入 %s", key)
		}
	}
	assertJSONValue(t, "console_setting.api_info", partialConsoleOptions["ApiInfo"])
	assertJSONValue(t, "console_setting.announcements", partialConsoleOptions["Announcements"])
	assertOptionValue(t, "SystemName", partialConsoleOptions["SystemName"])
	assertConsoleMigratedConfig(t, []string{"console_setting.api_info", "console_setting.announcements"})
}

func TestMigrateConsoleSetting(t *testing.T) {
	setupConsoleMigrateTestDB(t)
	assertConsoleMigrateSucceeds(t)
}

func TestMigrateConsoleSettingReportsDeleteFailure(t *testing.T) {
	setupConsoleMigrateTestDB(t)
	assertConsoleMigrateReportsDeleteFailure(t)
}

// TestMigrateConsoleSettingWithoutLegacyKeys 没有旧键时迁移端点返回成功且不改动配置项。
func TestMigrateConsoleSettingWithoutLegacyKeys(t *testing.T) {
	setupConsoleMigrateTestDBWith(t, withoutLegacyConsoleOptions)
	assertConsoleMigrateSucceedsWithoutLegacyKeys(t)
}

// TestMigrateConsoleSettingIsIdempotent 迁移成功后重复调用结果不变。
func TestMigrateConsoleSettingIsIdempotent(t *testing.T) {
	setupConsoleMigrateTestDB(t)
	assertConsoleMigrateIsIdempotent(t)
}

// TestMigrateConsoleSettingPartialLegacyKeys 只存在部分旧键时只搬存在的旧键。
func TestMigrateConsoleSettingPartialLegacyKeys(t *testing.T) {
	setupConsoleMigrateTestDBWith(t, partialConsoleOptions)
	assertConsoleMigratePartialLegacyKeys(t)
}

// TestMigrateConsoleSettingKeepsLegacyValuesWhenInvalid 旧值换算不了时迁移中止，不改动任何
// 配置项；旧值修正后重试完成。
func TestMigrateConsoleSettingKeepsLegacyValuesWhenInvalid(t *testing.T) {
	for _, c := range malformedConsoleOptionCases {
		t.Run(c.name, func(t *testing.T) {
			setupConsoleMigrateTestDBWith(t, c.values)
			assertConsoleMigrateKeepsLegacyValuesWhenInvalid(t, c)
		})
	}
}
