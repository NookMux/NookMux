package channelcontroller

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/config/ratio"
	channelconstant "github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/httpclient"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// outcomeModel 是内置倍率表里有价格的模型，渠道测试能一路走到上游。
	outcomeModel = "gpt-4o"
	// outcomeUnpricedModel 没有配置倍率或价格，渠道测试在定价处结束。
	outcomeUnpricedModel = "channel-test-unpriced"
	// 写入渠道时响应时间与测试时间取这两个占位值，读回来即可分辨有没有被改写。
	outcomeResponseTime = 987654
	outcomeTestTime     = 1000000000
)

// openChannelTestOutcomeTestDB 用 SQLite 准备本文件断言用到的表。
func openChannelTestOutcomeTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t)
}

// seedOutcomeChannel 以 map 行写入一个开启自动禁用的渠道，响应时间与测试时间置为占位值，
// 返回渠道主键。
func seedOutcomeChannel(t *testing.T, name string, channelType int, status int, models string, baseURL string) int {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":          channelType,
		"key":           "sk-" + name,
		"name":          name,
		"status":        status,
		"weight":        0,
		"priority":      0,
		"auto_ban":      1,
		"models":        models,
		"group":         "default",
		"base_url":      baseURL,
		"response_time": outcomeResponseTime,
		"test_time":     outcomeTestTime,
		"created_time":  common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	return ids[0]
}

// loadOutcomeChannel 读回主键为 channelID 的渠道。
func loadOutcomeChannel(t *testing.T, channelID int) channelstore.Channel {
	t.Helper()

	var channels []channelstore.Channel
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Find(&channels).Error; err != nil {
		t.Fatalf("读回渠道 %d 失败: %v", channelID, err)
	}
	if len(channels) != 1 {
		t.Fatalf("主键为 %d 的渠道有 %d 个, want 恰好一个", channelID, len(channels))
	}
	return channels[0]
}

// assertOutcomeChannel 断言渠道当前的状态值，且响应时间与测试时间仍是指定的期望：keep 为 true
// 时仍是写入时的占位值，为 false 时已经不是占位值。
func assertOutcomeChannel(t *testing.T, channelID int, wantStatus int, keep bool) {
	t.Helper()

	got := loadOutcomeChannel(t, channelID)
	if got.Status != wantStatus {
		t.Errorf("渠道 %d 的状态 = %d, want %d", channelID, got.Status, wantStatus)
	}
	untouched := got.ResponseTime == outcomeResponseTime && got.TestTime == outcomeTestTime
	if keep != untouched {
		state := "已记为本次测试的结果"
		if keep {
			state = "仍是占位值"
		}
		t.Errorf("渠道 %d 的响应时间与测试时间 = (%d, %d), want %s (%d, %d)", channelID, got.ResponseTime, got.TestTime, state, outcomeResponseTime, outcomeTestTime)
	}
}

// assertSysErrorMentions 断言 SysError 的输出里出现了 want 的每一段文字。
func assertSysErrorMentions(t *testing.T, logs *bytes.Buffer, want ...string) {
	t.Helper()

	for _, text := range want {
		if !strings.Contains(logs.String(), text) {
			t.Errorf("SysError 未记录 %q，输出：%.600s", text, logs.String())
		}
	}
}

// enableChannelAutomation 打开渠道的自动禁用与自动启用，并让上游的 5xx 落入自动禁用的状态码
// 范围；测试结束后复原。
func enableChannelAutomation(t *testing.T) {
	t.Helper()

	previousDisable, previousEnable := common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled
	previousRanges := operation.AutomaticDisableStatusCodeRanges
	common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled = true, true
	operation.AutomaticDisableStatusCodeRanges = []operation.StatusCodeRange{{Start: 500, End: 599}}
	t.Cleanup(func() {
		common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled = previousDisable, previousEnable
		operation.AutomaticDisableStatusCodeRanges = previousRanges
	})
}

// requestSentResult 返回一个测试请求已发往上游的结果：newAPIError 为 nil 表示测试通过。
func requestSentResult(newAPIError *shared.NookMuxError) testResult {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	var localErr error
	if newAPIError != nil {
		localErr = newAPIError
	}
	return testResult{context: c, localErr: localErr, newAPIError: newAPIError, requestSent: true}
}

// upstreamError 是上游返回 500 时渠道测试得到的错误。
func upstreamError() *shared.NookMuxError {
	return shared.NewOpenAIError(errors.New("bad response status code 500"), shared.ErrorCodeBadResponse, http.StatusInternalServerError)
}

// assertSettleChannelTestLeavesUntestedChannelUntouched 请求发出之前就结束的测试不落到渠道上：状态、
// 响应时间与测试时间都不变，只留下含渠道号、名称与原因的系统日志。自动禁用与自动启用都开着、
// 结果带着会触发自动禁用的 500 错误、耗时超过响应时间上限，结果也一样。
func assertSettleChannelTestLeavesUntestedChannelUntouched(t *testing.T) {
	t.Helper()

	enableChannelAutomation(t)
	logs := testsupport.CaptureSysError(t)
	enabledID := seedOutcomeChannel(t, "untested-enabled", channelconstant.ChannelTypeOpenAI, common.ChannelStatusEnabled, outcomeModel, "http://127.0.0.1:1")
	autoDisabledID := seedOutcomeChannel(t, "untested-auto-disabled", channelconstant.ChannelTypeOpenAI, common.ChannelStatusAutoDisabled, outcomeModel, "http://127.0.0.1:1")
	enabled, autoDisabled := loadOutcomeChannel(t, enabledID), loadOutcomeChannel(t, autoDisabledID)
	// 500 落在自动禁用的状态码范围内；耗时超过上限 1000 毫秒
	priceError := shared.NewError(errors.New("price not set"), shared.ErrorCodeModelPriceError)

	settleChannelTest(&enabled, testResult{localErr: priceError, newAPIError: priceError}, outcomeResponseTime, "en", 1000)
	settleChannelTest(&autoDisabled, testResult{localErr: errors.New("group lookup failed")}, 5, "en", 1000)
	runtime.WaitRelayTasks()

	assertOutcomeChannel(t, enabledID, common.ChannelStatusEnabled, true)
	assertOutcomeChannel(t, autoDisabledID, common.ChannelStatusAutoDisabled, true)
	assertSysErrorMentions(t, logs,
		fmt.Sprintf("channel_id=%d", enabledID), "untested-enabled", "price not set",
		fmt.Sprintf("channel_id=%d", autoDisabledID), "untested-auto-disabled", "group lookup failed")
}

// assertSettleChannelTestDisablesChannelOnRequestError 请求发出之后失败的测试照旧按自动禁用规则处理：
// 启用的渠道被禁用，已经自动禁用的渠道保持禁用；两者的响应时间都记为这一次测试的结果。
func assertSettleChannelTestDisablesChannelOnRequestError(t *testing.T) {
	t.Helper()

	enableChannelAutomation(t)
	enabledID := seedOutcomeChannel(t, "request-error-enabled", channelconstant.ChannelTypeOpenAI, common.ChannelStatusEnabled, outcomeModel, "http://127.0.0.1:1")
	autoDisabledID := seedOutcomeChannel(t, "request-error-auto-disabled", channelconstant.ChannelTypeOpenAI, common.ChannelStatusAutoDisabled, outcomeModel, "http://127.0.0.1:1")
	enabled, autoDisabled := loadOutcomeChannel(t, enabledID), loadOutcomeChannel(t, autoDisabledID)

	settleChannelTest(&enabled, requestSentResult(upstreamError()), 800, "en", 1000)
	settleChannelTest(&autoDisabled, requestSentResult(upstreamError()), 800, "en", 1000)
	runtime.WaitRelayTasks()

	assertOutcomeChannel(t, enabledID, common.ChannelStatusAutoDisabled, false)
	assertOutcomeChannel(t, autoDisabledID, common.ChannelStatusAutoDisabled, false)
}

// assertSettleChannelTestEnablesChannelOnSuccess 请求发出之后通过的测试照旧按自动启用规则处理并记录
// 响应时间：自动禁用的渠道被启用，耗时写进响应时间。
func assertSettleChannelTestEnablesChannelOnSuccess(t *testing.T) {
	t.Helper()

	enableChannelAutomation(t)
	autoDisabledID := seedOutcomeChannel(t, "passed-auto-disabled", channelconstant.ChannelTypeOpenAI, common.ChannelStatusAutoDisabled, outcomeModel, "http://127.0.0.1:1")
	autoDisabled := loadOutcomeChannel(t, autoDisabledID)

	// 耗时 800 毫秒，没有超过 1000 毫秒的响应时间上限
	settleChannelTest(&autoDisabled, requestSentResult(nil), 800, "en", 1000)
	runtime.WaitRelayTasks()

	assertOutcomeChannel(t, autoDisabledID, common.ChannelStatusEnabled, false)
	if got := loadOutcomeChannel(t, autoDisabledID).ResponseTime; got != 800 {
		t.Errorf("渠道 %d 的响应时间 = %d, want 800", autoDisabledID, got)
	}
}

// channelTestFaults 返回的判定让两类对 users 表的读取失败：
//   - 第一次只读取分组列的语句。渠道按名称排序测试，它是第二个渠道的分组，这个渠道的测试
//     因此发不出请求；
//   - 第二次起按角色读取 root 用户的语句。第一次是解析测试发起人，之后的读取来自渠道启停之后
//     的通知：通知因此找不到收件人。通知一旦进入发送环节，内存限流会往协程池提交一个常驻的
//     清理任务，runtime.WaitRelayTasks 从此等不到头。
func channelTestFaults() testsupport.StatementMatcher {
	var groupLookups, rootLookups atomic.Int64
	return func(tx *gorm.DB) bool {
		if tx.Statement.Table != "users" {
			return false
		}
		if selectsOnly(tx, "group") {
			return groupLookups.Add(1) == 1
		}
		if !hasCondition(tx, "role") {
			return false
		}
		return rootLookups.Add(1) > 1
	}
}

// selectsOnly 报告即将执行的读取是否只选出名为 column 的一列。GORM 的选列有两种形态：写在语句的
// Selects 里（字符串，按调用方给的原样，列名可以带方言的引用符），或者已经构成 SELECT 子句的列清单；
// 两种形态都认。
func selectsOnly(tx *gorm.DB, column string) bool {
	if len(tx.Statement.Selects) > 0 {
		if len(tx.Statement.Selects) != 1 {
			return false
		}
		quoted := dbstore.DB.Dialect.Quote(column)
		return tx.Statement.Selects[0] == column || tx.Statement.Selects[0] == quoted
	}
	selectClause, ok := tx.Statement.Clauses["SELECT"]
	if !ok {
		return false
	}
	columns, ok := selectClause.Expression.(clause.Select)
	return ok && columns.Expression == nil && len(columns.Columns) == 1 && columns.Columns[0].Name == column
}

// hasCondition 报告即将执行的语句是否带有「column = ?」这样的等值条件。按列 column 取等值的 clause.Eq
// （列不带表名）直接判定；其余写法的条件——带占位符的文本（clause.Expr）、map 与结构体条件、带表名的
// 列——按语句所用方言渲染成 SQL 文本，与同一个条件的等值写法渲染出的文本比较。
func hasCondition(tx *gorm.DB, column string) bool {
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok {
		return false
	}
	expected := conditionText(tx, clause.Eq{Column: clause.Column{Name: column}, Value: 0})
	for _, expr := range where.Exprs {
		if equality, ok := expr.(clause.Eq); ok {
			if condition, ok := equality.Column.(clause.Column); ok && condition.Table == "" && condition.Name == column {
				return true
			}
		}
		if conditionText(tx, expr) == expected {
			return true
		}
	}
	return false
}

// conditionText 把条件 condition 按语句 tx 的方言渲染成 SQL 文本：绑定值的位置是方言的占位符，标识符
// 两边的引用符与语句表名的前缀去掉，同一个条件里的列名带不带引用符或表名，都得到同一段文本。
func conditionText(tx *gorm.DB, condition clause.Expression) string {
	probe := &gorm.DB{Config: &gorm.Config{Dialector: tx.Dialector}}
	statement := &gorm.Statement{DB: probe, Table: tx.Statement.Table}
	condition.Build(statement)
	text := strings.Map(func(r rune) rune {
		if r == '"' || r == '`' {
			return -1
		}
		return r
	}, statement.SQL.String())
	return strings.TrimPrefix(text, tx.Statement.Table+".")
}

// assertTestAllChannelsLeavesUntestedChannels 全量渠道测试遇到没能发出测试请求的渠道时，
// 不改它的状态、响应时间与测试时间，留下含渠道号、名称与原因的系统日志，其后的渠道照常测试。
func assertTestAllChannelsLeavesUntestedChannels(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.SeedUser(t, "channel-test-root", map[string]any{"role": common.RoleRootUser})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	enableChannelAutomation(t)
	ratio.InitRatioSettings()
	httpclient.InitHttpClient()

	// 渠道按名称排序依次测试：不支持测试的自动禁用渠道、读取分组失败的启用渠道、请求发往上游后失败的启用渠道
	unsupportedID := seedOutcomeChannel(t, "a-unsupported", channelconstant.ChannelTypeMidjourney, common.ChannelStatusAutoDisabled, outcomeModel, upstream.URL)
	lookupID := seedOutcomeChannel(t, "b-lookup-fails", channelconstant.ChannelTypeOpenAI, common.ChannelStatusEnabled, outcomeModel, upstream.URL)
	upstreamID := seedOutcomeChannel(t, "c-upstream-fails", channelconstant.ChannelTypeOpenAI, common.ChannelStatusEnabled, outcomeModel, upstream.URL)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, channelTestFaults())
	if err := testAllChannels(nil, false); err != nil {
		stop()
		t.Fatalf("发起全量渠道测试: %v", err)
	}
	runtime.WaitRelayTasks()
	stop()

	assertOutcomeChannel(t, unsupportedID, common.ChannelStatusAutoDisabled, true)
	assertOutcomeChannel(t, lookupID, common.ChannelStatusEnabled, true)
	// c 的请求发到了上游：上游返回 500，渠道被自动禁用，响应时间与测试时间记为这一次测试的结果
	assertOutcomeChannel(t, upstreamID, common.ChannelStatusAutoDisabled, false)
	assertSysErrorMentions(t, logs,
		fmt.Sprintf("channel_id=%d", unsupportedID), "a-unsupported",
		fmt.Sprintf("channel_id=%d", lookupID), "b-lookup-fails", testsupport.FaultError.Error())
}

// testChannelSwitchesRequest 以用户 userID 的身份、带上 query 请求测试渠道 channelID。
func testChannelSwitchesRequest(channelID, userID int, query string) testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/channel/test/:id",
		Target:  fmt.Sprintf("/api/channel/test/%d%s", channelID, query),
		Values:  map[string]any{"id": userID},
	}
}

// TestTestChannelRejectsUnparsableSwitches stream 与 tool 只接受能解析为布尔值的取值：解析不了时
// 按参数错误回应；取值合法或没有传时照常测试。
func TestTestChannelRejectsUnparsableSwitches(t *testing.T) {
	openChannelTestOutcomeTestDB(t)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "channel-test-operator", nil)
	channelID := seedOutcomeChannel(t, "switches", channelconstant.ChannelTypeOpenAI, common.ChannelStatusEnabled, outcomeUnpricedModel, "http://127.0.0.1:1")
	// 模型没有配置倍率或价格，照常执行的测试在定价处结束
	priceUnset := i18n.Translate(i18n.DefaultLang, i18n.MsgRelayModelPriceNotSet, map[string]any{"Model": outcomeUnpricedModel})

	for _, query := range []string{"", "?stream=true&tool=true", "?stream=false&tool=0"} {
		got := testsupport.Call(t, TestChannel, testChannelSwitchesRequest(channelID, userID, query))
		if got.Success || !strings.Contains(got.Message, priceUnset) {
			t.Errorf("query %q: success = %v, message = %q, want 测试照常执行并以 %q 结束", query, got.Success, got.Message, priceUnset)
		}
	}
	for _, query := range []string{"?stream=abc", "?tool=yes", "?stream=stream"} {
		got := testsupport.Call(t, TestChannel, testChannelSwitchesRequest(channelID, userID, query))
		if got.Success || got.Message != testsupport.MessageOf(t, i18n.MsgInvalidParams) {
			t.Errorf("query %q: success = %v, message = %q, want 参数错误", query, got.Success, got.Message)
		}
	}
}

func TestSettleChannelTestLeavesUntestedChannelUntouched(t *testing.T) {
	openChannelTestOutcomeTestDB(t)
	assertSettleChannelTestLeavesUntestedChannelUntouched(t)
}

func TestSettleChannelTestDisablesChannelOnRequestError(t *testing.T) {
	openChannelTestOutcomeTestDB(t)
	assertSettleChannelTestDisablesChannelOnRequestError(t)
}

func TestSettleChannelTestEnablesChannelOnSuccess(t *testing.T) {
	openChannelTestOutcomeTestDB(t)
	assertSettleChannelTestEnablesChannelOnSuccess(t)
}

func TestTestAllChannelsLeavesUntestedChannels(t *testing.T) {
	openChannelTestOutcomeTestDB(t)
	assertTestAllChannelsLeavesUntestedChannels(t)
}
