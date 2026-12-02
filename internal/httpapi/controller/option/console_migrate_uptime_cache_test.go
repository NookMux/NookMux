package optioncontroller_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	uptimekumacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/uptime_kuma"
	"github.com/gin-gonic/gin"
)

// uptimeStatusServer 是一个记下请求次数的 Uptime Kuma 假服务端。它对每个请求都返回空对象：
// 抓取方读不到任何监控，但每次抓取都会打到它。
type uptimeStatusServer struct {
	url  string
	hits atomic.Int64
}

// newUptimeStatusServer 起一个假服务端，测试结束时关闭。
func newUptimeStatusServer(t *testing.T) *uptimeStatusServer {
	t.Helper()

	server := &uptimeStatusServer{}
	handle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		server.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	server.url = handle.URL
	t.Cleanup(handle.Close)
	return server
}

// fetchUptimeKumaStatus 以监控状态接口的处理函数读一次运行状态。快照还在有效期以内时
// 它由缓存应答，不会抓取任何服务端。
func fetchUptimeKumaStatus(t *testing.T) {
	t.Helper()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	uptimekumacontroller.GetUptimeKumaStatus(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("读取 Uptime Kuma 运行状态返回 %d: %s", recorder.Code, recorder.Body.String())
	}
}

// uptimeKumaGroupsJSON 是只有一个监控分组的配置：分组名 old，服务端 url，页面路径 slug。
func uptimeKumaGroupsJSON(url string) string {
	return fmt.Sprintf(`[{"id":1,"categoryName":"old","url":%q,"slug":"live-slug","description":""}]`, url)
}

// assertConsoleMigrateClearsUptimeKumaCache 迁移写入监控分组之后，Uptime Kuma 的运行状态快照
// 随之失效：迁移前读到的快照不会被继续拿来应答，下一次读取按迁移写入的分组重新抓取。
func assertConsoleMigrateClearsUptimeKumaCache(t *testing.T, setup func(t *testing.T, values map[string]string)) {
	t.Helper()

	current, legacy := newUptimeStatusServer(t), newUptimeStatusServer(t)
	t.Cleanup(uptimekumacontroller.ClearUptimeKumaCache)
	values := maps.Clone(legacyConsoleOptions)
	// 迁移前已在控制台内容设置里保存的监控分组指向 current；旧键 UptimeKumaUrl 指向 legacy，
	// 迁移用旧键生成的分组覆盖它。
	values["console_setting.uptime_kuma_groups"] = `[{"id":1,"categoryName":"current","url":"` + current.url + `","slug":"current-slug","description":""}]`
	values["UptimeKumaUrl"] = legacy.url
	setup(t, values)

	uptimekumacontroller.ClearUptimeKumaCache()
	fetchUptimeKumaStatus(t)
	if current.hits.Load() == 0 {
		t.Fatal("迁移前读取运行状态没有抓取迁移前保存的监控分组")
	}
	if got := legacy.hits.Load(); got != 0 {
		t.Fatalf("迁移前读取运行状态抓取了 %d 次尚未写入的监控分组", got)
	}
	hitsBefore := current.hits.Load()

	if status, success := callMigrateConsoleSetting(t); status != http.StatusOK || !success {
		t.Fatalf("迁移端点返回 %d、success = %v, want 200、true", status, success)
	}
	assertJSONValue(t, "console_setting.uptime_kuma_groups", uptimeKumaGroupsJSON(legacy.url))

	// 快照的有效期不短于 30 秒，这次读取落在它以内：缓存没有随迁移失效的话仍由它应答。
	fetchUptimeKumaStatus(t)
	if got := current.hits.Load() - hitsBefore; got != 0 {
		t.Errorf("迁移之后读取运行状态又抓取了迁移前的监控分组 %d 次", got)
	}
	if got := legacy.hits.Load(); got == 0 {
		t.Error("迁移之后读取运行状态仍由迁移前的快照应答，没有抓取迁移写入的监控分组")
	}
}

// TestMigrateConsoleSettingClearsUptimeKumaCache 迁移写入监控分组后运行状态快照失效，
// 下一次读取按迁移写入的分组重新抓取。
func TestMigrateConsoleSettingClearsUptimeKumaCache(t *testing.T) {
	assertConsoleMigrateClearsUptimeKumaCache(t, setupConsoleMigrateTestDBWith)
}
