package optioncontroller_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/config/console"
	"github.com/NookMux/NookMux/internal/config/manager"
	optioncontroller "github.com/NookMux/NookMux/internal/httpapi/controller/option"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
)

// 本文件验证系统设置接口对控制台内容配置（console_setting.*）的写入校验：控制台内容设置页
// 保存的取值原样通过，不是设置页会写出的取值——JSON 解析不了、缺少必填成员、枚举之外的
// 取值（接口地址的配色还可以是十六进制色值）、超出条数上限——被拒绝，不写入配置项。合法取值的形态以设置页实际发送的内容为准：
// 接口地址、系统公告、常见问题、Uptime Kuma 分组各是一个 JSON 数组文本，使用日志字段可见性
// 是一个以字段标识为键的 JSON 对象文本。

// consoleSettingsPageColors 是控制台内容设置页给接口地址列出的全部配色。
var consoleSettingsPageColors = []string{
	"blue", "green", "cyan", "purple", "pink", "red", "orange", "amber",
	"yellow", "lime", "teal", "indigo", "violet", "slate",
}

// setupConsoleSettingValidationDB 准备一个只有 options 与审计日志两张表的库，并在测试结束后
// 等后台的审计写入结束、复原控制台内容配置。
func setupConsoleSettingValidationDB(t *testing.T) {
	t.Helper()

	setupConsoleMigrateTestDBWith(t, nil)
	if err := dbstore.DB.AutoMigrate(&auditstore.AuditLog{}); err != nil {
		t.Fatalf("建审计日志表失败: %v", err)
	}
	previous := *console.GetConsoleSetting()
	t.Cleanup(runtime.WaitRelayTasks)
	t.Cleanup(func() { *console.GetConsoleSetting() = previous })
}

// callUpdateOption 以系统设置接口的请求形态提交一项配置：请求体是 {key, value}，界面语言为
// 中文。返回状态码、success 与 message。
func callUpdateOption(t *testing.T, key string, value any) (int, bool, string) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("加载界面语言失败: %v", err)
	}
	body, err := jsonx.Marshal(map[string]any{"key": key, "value": value})
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/option/", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Accept-Language", "zh")
	optioncontroller.UpdateOption(c)

	var response struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := jsonx.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析响应失败: %v（状态码 %d，响应 %.200s）", err, recorder.Code, recorder.Body.String())
	}
	return recorder.Code, response.Success, response.Message
}

// submittedValue 把提交的取值换成接口落库的文本：字符串原样，布尔写成 true 或 false。
func submittedValue(t *testing.T, value any) string {
	t.Helper()

	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	}
	t.Fatalf("提交的取值 %v 不是接口接受的类型", value)
	return ""
}

// jsonText 把 value 序列化成一行 JSON 文本。
func jsonText(t *testing.T, value any) string {
	t.Helper()

	encoded, err := jsonx.Marshal(value)
	if err != nil {
		t.Fatalf("序列化 %v 失败: %v", value, err)
	}
	return string(encoded)
}

// consoleSettingsPageValues 给出控制台内容设置页各项保存时发送的取值：接口地址的列表给每一种
// 配色各留一条，系统公告给每一种类型各留一条（附带或不附带补充说明），常见问题、Uptime Kuma
// 分组与使用日志字段可见性各是一份完整的配置；列表类配置另有清空之后的空数组。
func consoleSettingsPageValues(t *testing.T) map[string]string {
	t.Helper()

	apiInfo := make([]map[string]any, 0, len(consoleSettingsPageColors))
	for i, color := range consoleSettingsPageColors {
		apiInfo = append(apiInfo, map[string]any{
			"id": i + 1, "url": "https://api.example.com/v1", "route": "线路 " + color, "description": "接口地址", "color": color,
		})
	}
	announcements := make([]map[string]any, 0, 6)
	for i, kind := range []string{"default", "ongoing", "success", "warning", "error"} {
		announcements = append(announcements, map[string]any{
			"id": i + 1, "content": "维护通知：周四凌晨升级", "publishDate": "2026-12-02T08:00:00.000Z", "type": kind,
		})
	}
	announcements = append(announcements, map[string]any{
		"id": 6, "content": "新模型上线", "publishDate": "2026-12-03T08:00:00.000Z", "type": "success", "extra": "详见定价页",
	})
	fields := make(map[string]console.UsageLogFieldVisibleConfig, len(console.UsageLogFieldsDefaults()))
	for _, field := range console.UsageLogFieldsDefaults() {
		fields[field.Key] = console.UsageLogFieldVisibleConfig{Admin: field.Admin, User: field.User}
	}

	return map[string]string{
		"console_setting.api_info":           jsonText(t, apiInfo),
		"console_setting.announcements":      jsonText(t, announcements),
		"console_setting.faq":                jsonText(t, []map[string]any{{"id": 1, "question": "如何获取密钥", "answer": "在令牌页面创建"}}),
		"console_setting.uptime_kuma_groups": jsonText(t, []map[string]any{{"id": 1, "categoryName": "默认分组", "url": "https://status.example.com", "slug": "live-slug"}}),
		"console_setting.usage_log_fields":   jsonText(t, fields),
	}
}

// TestUpdateOptionAcceptsConsoleSettingsFromSettingsPage 控制台内容设置页保存的取值通过校验并写入
// 配置项，内存里的配置随之更新：各项的完整取值、接口地址配色为十六进制色值的存量数据、列表类配置
// 清空后的空数组、使用日志字段可见性未配置时的空串，以及详情弹窗的两个总开关。
func TestUpdateOptionAcceptsConsoleSettingsFromSettingsPage(t *testing.T) {
	values := consoleSettingsPageValues(t)
	submissions := []struct {
		name  string
		key   string
		value any
	}{
		{"接口地址", "console_setting.api_info", values["console_setting.api_info"]},
		{"接口地址清空", "console_setting.api_info", "[]"},
		{"接口地址配色是十六进制色值", "console_setting.api_info", "[{\"id\":1,\"url\":\"https://api.example.com/v1\",\"route\":\"线路\",\"description\":\"接口地址\",\"color\":\"#112233\"}]"},
		{"系统公告", "console_setting.announcements", values["console_setting.announcements"]},
		{"系统公告清空", "console_setting.announcements", "[]"},
		{"常见问题", "console_setting.faq", values["console_setting.faq"]},
		{"常见问题清空", "console_setting.faq", "[]"},
		{"Uptime Kuma 分组", "console_setting.uptime_kuma_groups", values["console_setting.uptime_kuma_groups"]},
		{"Uptime Kuma 分组清空", "console_setting.uptime_kuma_groups", "[]"},
		{"使用日志字段可见性", "console_setting.usage_log_fields", values["console_setting.usage_log_fields"]},
		{"使用日志字段可见性未配置", "console_setting.usage_log_fields", ""},
		{"管理员详情总开关", "console_setting.usage_log_fields_admin_enabled", false},
		{"普通用户详情总开关", "console_setting.usage_log_fields_user_enabled", true},
	}
	for _, item := range submissions {
		t.Run(item.name, func(t *testing.T) {
			setupConsoleSettingValidationDB(t)

			status, success, message := callUpdateOption(t, item.key, item.value)

			if status != http.StatusOK || !success {
				t.Fatalf("提交 %s 的合法取值：状态码 %d、success = %v、message = %q, want 200、true", item.key, status, success, message)
			}
			value := submittedValue(t, item.value)
			if stored, found := optionValue(t, item.key); !found || stored != value {
				t.Errorf("提交之后配置项 %s = %q（存在 %v）, want %q", item.key, stored, found, value)
			}
			if loaded := manager.GlobalConfig.ExportAllConfigs()[item.key]; loaded != value {
				t.Errorf("提交之后内存配置里的 %s = %q, want %q", item.key, loaded, value)
			}
		})
	}
}

// TestUpdateOptionRejectsConsoleSettingsOutsideSettingsPage 不是设置页会写出的取值被拒绝：接口
// 返回 success 为 false 并说明原因，配置项不写入。
func TestUpdateOptionRejectsConsoleSettingsOutsideSettingsPage(t *testing.T) {
	tooManyApiInfo := make([]map[string]any, 0, 51)
	for i := 0; i < 51; i++ {
		tooManyApiInfo = append(tooManyApiInfo, map[string]any{
			"url": "https://api.example.com", "route": "/v1", "description": "接口地址", "color": "blue",
		})
	}
	for _, tc := range []struct {
		name    string
		key     string
		value   string
		message string
	}{
		{"接口地址不是 JSON 数组", "console_setting.api_info", `{"url":"https://api.example.com"}`, "格式错误"},
		{"接口地址缺少线路描述", "console_setting.api_info", `[{"url":"https://api.example.com","description":"接口地址","color":"blue"}]`, "缺少线路描述字段"},
		{"接口地址的配色位数不对", "console_setting.api_info", `[{"url":"https://api.example.com","route":"/v1","description":"接口地址","color":"#12345"}]`, "颜色值不合法"},
		{"接口地址的配色缺少井号", "console_setting.api_info", `[{"url":"https://api.example.com","route":"/v1","description":"接口地址","color":"112233"}]`, "颜色值不合法"},
		{"接口地址的 URL 不是 http 或 https", "console_setting.api_info", `[{"url":"javascript:alert(1)","route":"/v1","description":"接口地址","color":"blue"}]`, "URL"},
		{"接口地址超过 50 条", "console_setting.api_info", jsonText(t, tooManyApiInfo), "数量不能超过 50 个"},
		{"系统公告缺少发布日期", "console_setting.announcements", `[{"id":1,"content":"维护通知"}]`, "缺少发布日期字段"},
		{"系统公告的发布日期不是 ISO 8601", "console_setting.announcements", `[{"id":1,"content":"维护通知","publishDate":"2026-12-02 08:00:00"}]`, "发布日期格式错误"},
		{"常见问题缺少答案", "console_setting.faq", `[{"id":1,"question":"如何获取密钥"}]`, "缺少答案字段"},
		{"监控分组的 Slug 带空格", "console_setting.uptime_kuma_groups", `[{"id":1,"categoryName":"默认分组","url":"https://status.example.com","slug":"live slug"}]`, "Slug 只能包含字母、数字、下划线和连字符"},
		{"监控分组的分类名称重复", "console_setting.uptime_kuma_groups", `[{"id":1,"categoryName":"默认分组","url":"https://status.example.com","slug":"live-slug"},{"id":2,"categoryName":"默认分组","url":"https://status.example.com","slug":"other-slug"}]`, "分类名称与其他分组重复"},
		{"使用日志字段配置不是 JSON 对象", "console_setting.usage_log_fields", `[]`, "使用日志字段配置格式错误"},
		{"使用日志字段配置里有未知的字段", "console_setting.usage_log_fields", `{"not_a_field":{"admin":true,"user":true}}`, "未知的字段标识：not_a_field"},
		{"使用日志字段配置缺少 user", "console_setting.usage_log_fields", `{"request_id":{"admin":true}}`, "字段 request_id 缺少 user 配置"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupConsoleSettingValidationDB(t)

			status, success, message := callUpdateOption(t, tc.key, tc.value)

			if status != http.StatusOK || success {
				t.Fatalf("提交非法取值：状态码 %d、success = %v, want 200、false（message = %q）", status, success, message)
			}
			if !strings.Contains(message, tc.message) {
				t.Errorf("拒绝原因 %q 里没有 %q", message, tc.message)
			}
			if _, found := optionValue(t, tc.key); found {
				t.Errorf("被拒绝的取值不应写入配置项 %s", tc.key)
			}
		})
	}
}
