package console_test

import (
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/config/console"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/pkg/jsonx"
)

// initConsoleTranslations 让校验提示走中文译文，而不是原样的消息 key。
func initConsoleTranslations(t *testing.T) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("加载界面语言失败: %v", err)
	}
}

// message 渲染消息 key 带参数 args 的中文译文，得到校验提示的期望值。
func message(t *testing.T, key string, args ...map[string]any) string {
	t.Helper()

	return i18n.Translate(i18n.DefaultLang, key, args...)
}

// jsonSetting 把配置值序列化成控制台内容配置项落库的 JSON 文本。
func jsonSetting(t *testing.T, value any) string {
	t.Helper()

	encoded, err := jsonx.Marshal(value)
	if err != nil {
		t.Fatalf("序列化控制台内容配置失败: %v", err)
	}
	return string(encoded)
}

// validate 以中文校验 settingType 这一项控制台内容配置。
func validate(settingType, settings string) error {
	return console.ValidateConsoleSettings(i18n.DefaultLang, settings, settingType)
}

// apiInfoEntry 返回一条接口地址：接口地址 url、线路描述 route、说明 description、配色 color。
func apiInfoEntry(url, route, description, color string) map[string]any {
	return map[string]any{"url": url, "route": route, "description": description, "color": color}
}

// validateApiInfo 以中文校验接口地址列表 entries。
func validateApiInfo(t *testing.T, entries ...map[string]any) error {
	t.Helper()

	return validate("ApiInfo", jsonSetting(t, entries))
}

// repeat 返回由 s 重复 n 次得到的文本。
func repeat(s string, n int) string {
	return strings.Repeat(s, n)
}

// assertRejected 断言以中文校验 settingType 这一项配置时被拒，提示与 key 带参数 args 的译文一致。
func assertRejected(t *testing.T, name, settingType, settings, key string, args map[string]any) {
	t.Helper()

	err := validate(settingType, settings)
	want := message(t, key, args)
	if err == nil || err.Error() != want {
		t.Errorf("%s：应被拒并提示 %q，返回：%v", name, want, err)
	}
}

// TestApiInfoColorAcceptsPaletteNamesAndHexValues 接口地址的配色是调色板内的名称或十六进制色值时通过校验。
func TestApiInfoColorAcceptsPaletteNamesAndHexValues(t *testing.T) {
	initConsoleTranslations(t)

	paletteNames := []string{
		"blue", "green", "cyan", "purple", "pink", "red", "orange", "amber", "yellow", "lime",
		"light-green", "teal", "light-blue", "indigo", "violet", "grey", "slate",
	}
	for _, color := range paletteNames {
		if err := validateApiInfo(t, apiInfoEntry("https://api.example.com/v1", "/v1", "接口地址", color)); err != nil {
			t.Errorf("调色板内的名称 %q 应通过校验，返回的错误：%v", color, err)
		}
	}

	hexValues := []string{
		"#fff",      // 3 位
		"#112233",   // 6 位
		"#1234",     // 4 位，带透明通道
		"#1a2b3c4d", // 8 位，带透明通道
		"#AbCdEf",   // 大小写均可
	}
	for _, color := range hexValues {
		if err := validateApiInfo(t, apiInfoEntry("https://api.example.com/v1", "/v1", "接口地址", color)); err != nil {
			t.Errorf("十六进制色值 %q 应通过校验，返回的错误：%v", color, err)
		}
	}
}

// TestApiInfoColorRejectsOtherValues 接口地址的配色既不是调色板内的名称、也不是十六进制色值时被拒，提示
// 颜色值不合法，配置里其它成员都合规也不例外。
func TestApiInfoColorRejectsOtherValues(t *testing.T) {
	initConsoleTranslations(t)

	invalidColors := []string{
		"不在调色板里的名称",
		"112233",             // 缺少 #
		"#",                  // 没有十六进制数字
		"#12345", "#1234567", // 位数不是 3、4、6、8
		"#gggggg", // 含非十六进制数字的字符
		"rgb(17, 34, 51)",
		"javascript:alert(1)",
		"#112233; background-image:url(https://evil.example)",
	}
	for _, color := range invalidColors {
		assertRejected(t, "配色 "+color, "ApiInfo",
			jsonSetting(t, []map[string]any{apiInfoEntry("https://api.example.com/v1", "/v1", "接口地址", color)}),
			i18n.MsgConsoleApiInfoColorInvalid, map[string]any{"Index": 1})
	}
}

// TestApiInfoKeepsRequiredFieldsAndLimits 接口地址的其余校验规则不变：四个成员都必填，最多 50 条，接口地址
// 不超过 500 字符，线路描述不超过 100 字符，说明不超过 200 字符。
func TestApiInfoKeepsRequiredFieldsAndLimits(t *testing.T) {
	initConsoleTranslations(t)

	t.Run("四个成员都必填", func(t *testing.T) {
		entry := apiInfoEntry("https://api.example.com/v1", "/v1", "接口地址", "blue")
		required := []struct {
			field string
			key   string
		}{
			{"url", i18n.MsgConsoleApiInfoMissingURL},
			{"route", i18n.MsgConsoleApiInfoMissingRoute},
			{"description", i18n.MsgConsoleApiInfoMissingDescription},
			{"color", i18n.MsgConsoleApiInfoMissingColor},
		}
		for _, item := range required {
			missing := map[string]any{}
			for field, value := range entry {
				if field != item.field {
					missing[field] = value
				}
			}
			assertRejected(t, "缺少 "+item.field, "ApiInfo", jsonSetting(t, []map[string]any{missing}), item.key, map[string]any{"Index": 1})
		}
	})

	const limit = 50
	makeEntries := func(count int) []map[string]any {
		entries := make([]map[string]any, count)
		for i := range entries {
			entries[i] = apiInfoEntry("https://api.example.com/v1", "/v1", "接口地址", "blue")
		}
		return entries
	}
	if err := validateApiInfo(t, makeEntries(limit)...); err != nil {
		t.Errorf("%d 条接口地址应通过校验，返回的错误：%v", limit, err)
	}
	assertRejected(t, "超过数量上限", "ApiInfo", jsonSetting(t, makeEntries(limit+1)), i18n.MsgConsoleApiInfoLimitExceeded, nil)

	tooLong := []struct {
		name  string
		entry map[string]any
		key   string
	}{
		{"接口地址超过 500 字符", apiInfoEntry("https://api.example.com/"+repeat("a", 500), "/v1", "接口地址", "blue"), i18n.MsgConsoleApiInfoURLTooLong},
		{"线路描述超过 100 字符", apiInfoEntry("https://api.example.com/v1", repeat("a", 101), "接口地址", "blue"), i18n.MsgConsoleApiInfoRouteTooLong},
		{"说明超过 200 字符", apiInfoEntry("https://api.example.com/v1", "/v1", repeat("a", 201), "blue"), i18n.MsgConsoleApiInfoDescriptionTooLong},
	}
	for _, item := range tooLong {
		assertRejected(t, item.name, "ApiInfo", jsonSetting(t, []map[string]any{item.entry}), item.key, map[string]any{"Index": 1})
	}
}

// TestApiInfoRequiresHTTPOrHTTPSURL 接口地址必须是 http 或 https 的地址：其它协议的地址被拒，提示 URL 格式不正确。
func TestApiInfoRequiresHTTPOrHTTPSURL(t *testing.T) {
	initConsoleTranslations(t)

	for _, url := range []string{"http://api.example.com/v1", "https://api.example.com", "https://127.0.0.1:8443/v1"} {
		if err := validateApiInfo(t, apiInfoEntry(url, "/v1", "接口地址", "blue")); err != nil {
			t.Errorf("接口地址 %q 应通过校验，返回的错误：%v", url, err)
		}
	}
	for _, url := range []string{"ftp://api.example.com/v1", "javascript:alert(1)", "api.example.com/v1", "https:///v1"} {
		assertRejected(t, "接口地址 "+url, "ApiInfo", jsonSetting(t, []map[string]any{apiInfoEntry(url, "/v1", "接口地址", "blue")}),
			i18n.MsgConsoleURLFormatInvalid, map[string]any{"Index": 1, "Type": message(t, i18n.MsgConsoleTypeApiInfo)})
	}
}

// uptimeKumaGroup 返回一个 Uptime Kuma 分组：分类名称 categoryName、地址 url、标识 slug。
func uptimeKumaGroup(categoryName, url, slug string) map[string]any {
	return map[string]any{"categoryName": categoryName, "url": url, "slug": slug}
}

// TestUptimeKumaGroupsKeepTheirRules Uptime Kuma 分组的校验规则不变：分类名称不重复，地址必须是 http 或 https，
// 标识只含字母、数字、下划线和连字符。
func TestUptimeKumaGroupsKeepTheirRules(t *testing.T) {
	initConsoleTranslations(t)

	groups := []map[string]any{
		uptimeKumaGroup("默认分组", "https://status.example.com", "live-slug"),
		uptimeKumaGroup("备用分组", "http://status.example.com", "backup_slug2"),
	}
	if err := validate("UptimeKumaGroups", jsonSetting(t, groups)); err != nil {
		t.Errorf("分类名称不重复的两个分组应通过校验，返回的错误：%v", err)
	}

	duplicated := []map[string]any{
		uptimeKumaGroup("默认分组", "https://status.example.com", "live-slug"),
		uptimeKumaGroup("默认分组", "https://status.example.com", "other-slug"),
	}
	assertRejected(t, "分类名称重复", "UptimeKumaGroups", jsonSetting(t, duplicated),
		i18n.MsgConsoleGroupCategoryNameDuplicate, map[string]any{"Index": 2})

	groupType := map[string]any{"Index": 1, "Type": message(t, i18n.MsgConsoleTypeGroup)}
	assertRejected(t, "地址不是 http 或 https", "UptimeKumaGroups",
		jsonSetting(t, []map[string]any{uptimeKumaGroup("默认分组", "javascript:alert(1)", "live-slug")}),
		i18n.MsgConsoleURLFormatInvalid, groupType)
	assertRejected(t, "标识带空格", "UptimeKumaGroups",
		jsonSetting(t, []map[string]any{uptimeKumaGroup("默认分组", "https://status.example.com", "live slug")}),
		i18n.MsgConsoleGroupSlugInvalid, map[string]any{"Index": 1})
}
