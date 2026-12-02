package dynamicratiocontroller_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	dynamicratiocontroller "github.com/NookMux/NookMux/internal/httpapi/controller/dynamic_ratio"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// dynamicRatioRefreshLog 是规则改动落库之后刷新缓存出错时，系统错误日志里标明这件事的文字。
const dynamicRatioRefreshLog = "succeeded but dynamic ratio cache was not refreshed"

// dynamicRatioRefreshLogPrefix 是系统错误日志里标明哪一次改动之后刷新出错的开头。
const dynamicRatioRefreshLogPrefix = "dynamic ratio rule "

// openDynamicRatioRefreshTestDB 用 SQLite 准备规则表与审计日志表，并清空动态倍率缓存。
func openDynamicRatioRefreshTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &channelstore.DynamicRatioRule{}, &auditstore.AuditLog{})
	emptyDynamicRatioCache(t)
}

// emptyDynamicRatioCache 清空动态倍率缓存，测试结束时再清一次。
func emptyDynamicRatioCache(t *testing.T) {
	t.Helper()

	channelstore.SetDynamicRatioRulesForTest(nil)
	t.Cleanup(func() { channelstore.SetDynamicRatioRulesForTest(nil) })
}

// createDynamicRatioRule 经新增接口写入 default 分组下启用、倍率为 ratio 的规则，返回规则主键。
func createDynamicRatioRule(t *testing.T, ratio float64) int64 {
	t.Helper()

	got := testsupport.Call(t, dynamicratiocontroller.CreateDynamicRatioRule, testsupport.Request{
		Method: http.MethodPost, Pattern: "/api/dynamic_ratio/rules/", Target: "/api/dynamic_ratio/rules/",
		Body: "{\"group\":\"default\",\"enable\":true,\"ratio\":" + strconv.FormatFloat(ratio, 'f', -1, 64) + "}",
	})
	testsupport.AssertAPISuccess(t, got)
	var rule channelstore.DynamicRatioRule
	testsupport.DecodeData(t, got, &rule)
	return rule.Id
}

// updateDynamicRatioRatio 经修改接口把规则 ruleID 整行写回：default 分组、启用，倍率改为 ratio。
func updateDynamicRatioRatio(t *testing.T, ruleID int64, ratio float64) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, dynamicratiocontroller.UpdateDynamicRatioRule, testsupport.Request{
		Method: http.MethodPut, Pattern: "/api/dynamic_ratio/rules/", Target: "/api/dynamic_ratio/rules/",
		Body: "{\"id\":" + strconv.FormatInt(ruleID, 10) + ",\"group\":\"default\",\"enable\":true,\"ratio\":" +
			strconv.FormatFloat(ratio, 'f', -1, 64) + "}",
	})
}

// reorderDynamicRatioRules 经重排接口按 ids 的先后重排优先级。
func reorderDynamicRatioRules(t *testing.T, ids ...int64) testsupport.APIResponse {
	t.Helper()

	encoded := make([]string, 0, len(ids))
	for _, id := range ids {
		encoded = append(encoded, strconv.FormatInt(id, 10))
	}
	return testsupport.Call(t, dynamicratiocontroller.ReorderDynamicRatioRules, testsupport.Request{
		Method: http.MethodPost, Pattern: "/api/dynamic_ratio/rules/reorder", Target: "/api/dynamic_ratio/rules/reorder",
		Body: "{\"ids\":[" + strings.Join(encoded, ",") + "]}",
	})
}

// deleteDynamicRatioRule 经删除接口删除主键为 ruleID 的规则。
func deleteDynamicRatioRule(t *testing.T, ruleID int64) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, dynamicratiocontroller.DeleteDynamicRatioRule, testsupport.Request{
		Method: http.MethodDelete, Pattern: "/api/dynamic_ratio/rules/:id", Target: "/api/dynamic_ratio/rules/" + strconv.FormatInt(ruleID, 10),
	})
}

// countDynamicRatioRules 返回库里的规则条数。
func countDynamicRatioRules(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&channelstore.DynamicRatioRule{}).Count(&count).Error; err != nil {
		t.Fatalf("统计规则失败: %v", err)
	}
	return count
}

// assertCachedDynamicRatios 断言动态倍率缓存里各规则的倍率依次为 ratios。
func assertCachedDynamicRatios(t *testing.T, scene string, ratios ...float64) {
	t.Helper()

	cached := channelstore.GetDynamicRatioRulesFromCache()
	if len(cached) != len(ratios) {
		t.Fatalf("%s时缓存里的规则数 = %d, want %d", scene, len(cached), len(ratios))
	}
	for i, ratio := range ratios {
		if cached[i].Ratio != ratio {
			t.Errorf("%s时缓存里第 %d 条规则的倍率 = %v, want %v", scene, i+1, cached[i].Ratio, ratio)
		}
	}
}

// assertDynamicRatioRefreshFailureLogged 断言系统错误日志 logs 里记着：change 所指的规则改动已经成功、
// 之后的缓存刷新没有成功，并带着故障注入的出错原因。
func assertDynamicRatioRefreshFailureLogged(t *testing.T, logs string, change string) {
	t.Helper()

	for _, text := range []string{dynamicRatioRefreshLogPrefix + change + " ", dynamicRatioRefreshLog, testsupport.FaultError.Error()} {
		if !strings.Contains(logs, text) {
			t.Errorf("%s之后的系统错误日志 = %q, want 其中含有 %q", change, logs, text)
		}
	}
}

// assertDynamicRatioChangeSurvivesRefreshFailure 规则的新增、修改、重排与删除落库之后刷新缓存出错时，
// 接口仍按成功返回，改动已经写进数据库；系统错误日志记下改动已经成功、缓存没能刷新，并带着出错
// 原因；缓存保留刷新之前的规则。数据库恢复之后，下一次改动之后的刷新把缓存换成与库里的数据一致。
func assertDynamicRatioChangeSurvivesRefreshFailure(t *testing.T) {
	t.Helper()

	keptID := createDynamicRatioRule(t, 1.5)
	if cached := channelstore.GetDynamicRatioRulesFromCache(); len(cached) != 1 {
		t.Fatalf("新增规则之后缓存里的规则数 = %d, want 1", len(cached))
	}
	logs := testsupport.CaptureSysError(t)

	// 新增：规则写进了库，缓存没有刷新。
	stop := testsupport.FailReads(t, testsupport.TableOf("dynamic_ratio_rules"))
	addedID := createDynamicRatioRule(t, 2)
	stop()
	if count := countDynamicRatioRules(t); count != 2 {
		t.Errorf("新增之后库里的规则数 = %d, want 2", count)
	}
	assertCachedDynamicRatios(t, "新增之后刷新出错时", 1.5)
	assertDynamicRatioRefreshFailureLogged(t, logs.String(), "creation (id "+strconv.FormatInt(addedID, 10)+")")

	// 修改：倍率写进了库，缓存里仍是修改之前的倍率。修改接口先读出改动之前的规则，刷新缓存是它对
	// 规则表的第二次读取。
	stop = testsupport.FailReads(t, testsupport.NthReadOf("dynamic_ratio_rules", 2))
	logs.Reset()
	testsupport.AssertAPISuccess(t, updateDynamicRatioRatio(t, keptID, 3))
	stop()
	assertCachedDynamicRatios(t, "修改之后刷新出错时", 1.5)
	assertDynamicRatioRefreshFailureLogged(t, logs.String(), "update (id "+strconv.FormatInt(keptID, 10)+")")

	// 重排：优先级写进了库，缓存没有刷新。
	stop = testsupport.FailReads(t, testsupport.TableOf("dynamic_ratio_rules"))
	logs.Reset()
	testsupport.AssertAPISuccess(t, reorderDynamicRatioRules(t, addedID, keptID))
	stop()
	assertCachedDynamicRatios(t, "重排之后刷新出错时", 1.5)
	assertDynamicRatioRefreshFailureLogged(t, logs.String(), "reorder")

	// 删除：规则从库里删掉了，缓存里仍在。
	stop = testsupport.FailReads(t, testsupport.TableOf("dynamic_ratio_rules"))
	logs.Reset()
	testsupport.AssertAPISuccess(t, deleteDynamicRatioRule(t, addedID))
	stop()
	if count := countDynamicRatioRules(t); count != 1 {
		t.Errorf("删除之后库里的规则数 = %d, want 1", count)
	}
	assertCachedDynamicRatios(t, "删除之后刷新出错时", 1.5)
	assertDynamicRatioRefreshFailureLogged(t, logs.String(), "deletion (id "+strconv.FormatInt(addedID, 10)+")")

	// 数据库恢复之后：改动之后的刷新成功，没有系统错误日志，缓存换成库里的数据。
	logs.Reset()
	testsupport.AssertAPISuccess(t, updateDynamicRatioRatio(t, keptID, 4))
	if text := logs.String(); text != "" {
		t.Errorf("数据库恢复之后修改规则的系统错误日志 = %q, want 为空", text)
	}
	assertCachedDynamicRatios(t, "数据库恢复之后", 4)
}

func TestDynamicRatioChangeSurvivesRefreshFailure(t *testing.T) {
	openDynamicRatioRefreshTestDB(t)
	assertDynamicRatioChangeSurvivesRefreshFailure(t)
}
