package storetest_test

// 热查询的语句快照。每个用例准备数据、调用仓储函数，把这次调用在当前库上实际发出的语句与
// testdata/snapshot/<库>/<用例>.sql 里的基线逐条比对，条数、先后或文本不同即失败并输出逐行差异。
// 基线守住的是这些查询的写法：条件与排序列、保留字列（group、key、model）的引用形式、LIKE 的 ESCAPE、
// 分页与聚合的形状，以及一次调用发出几条语句、按什么先后发出。
//
// 仓储查询有意变化之后基线会失败，确认变化无误之后这样重新录制：
//
//  1. 删掉受影响的基线文件。同一次改动通常改变六个库的语句，六个库的文件一起删。
//  2. 录制：
//     NOOKMUX_TEST_RECORD_BASELINE=1 bash scripts/live-db-test.sh all -count=1 -run '^TestLiveSQLSnapshot$' ./internal/store/storetest/
//     录制只写入还没有基线文件的用例。
//  3. 不带记录开关再跑一遍，确认比对通过；逐条看过新基线之后再提交。
//
// 基线文件一条语句一行，按发出的先后排列。语句文本取自 GORM 日志器的 Trace，绑定参数已按各库方言的
// 规则内联，语句内部的换行与连续空白折成一个空格。记录器自检用的查询不进基线；一个用例一条语句都没有
// 记录到时失败。
//
// 比对之前，每条语句先按六库通用的写法要求核对：空值合并只用 COALESCE（不出现 IFNULL、NVL、NVL2），
// 字符串拼接不用双竖线，LIKE 带 ESCAPE。不合要求的语句让用例失败，不写基线，也不比对。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/infra/redis"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
)

// recordBaselineEnv 打开基线录制模式：当前库的这个用例还没有基线文件时，把本次取到的语句写成基线。
const recordBaselineEnv = "NOOKMUX_TEST_RECORD_BASELINE"

// snapshotTime 是快照用例里数据与查询共用的时间原点：一个整点，与运行时刻无关。
const snapshotTime = int64(1_793_160_000)

// TestLiveSQLSnapshot 把 snapshotCases 里的热查询在当前库上发出的语句固定成基线。
func TestLiveSQLSnapshot(t *testing.T) {
	for _, c := range snapshotCases {
		t.Run(c.name, func(t *testing.T) {
			kind := bootSnapshotStore(t)
			data := &snapshotData{}
			c.seed(t, data)
			statements := storetest.RecordStatements(t, func() { c.query(t, data) })
			assertSnapshot(t, kind, c.name, statements)
		})
	}
}

// snapshotCase 是一个快照用例：seed 准备数据（不在记录范围内），query 调用被固定的仓储函数。
type snapshotCase struct {
	// name 是子测试名，也是基线文件名：testdata/snapshot/<库>/<name>.sql。
	name string
	seed func(t *testing.T, data *snapshotData)
	// query 调用被固定的仓储函数，它发出的每一条语句进入基线。
	query func(t *testing.T, data *snapshotData)
}

// snapshotCases 是全部快照用例。
var snapshotCases = []snapshotCase{
	// 渠道选择
	{name: "channel_select", seed: seedSnapshotChannels, query: queryChannelSelect},
	{name: "group_enabled_models", seed: seedSnapshotChannels, query: queryGroupEnabledModels},
	{name: "channel_enabled_abilities", seed: seedSnapshotChannels, query: queryChannelEnabledAbilities},
	// 令牌鉴权
	{name: "token_by_key", seed: seedSnapshotTokens, query: queryTokenByKey},
	{name: "tokens_by_group", seed: seedSnapshotTokens, query: queryTokensByGroup},
	// 渠道列表
	{name: "channel_list_page", seed: seedSnapshotChannels, query: queryChannelListPage},
	{name: "channel_list_search", seed: seedSnapshotChannels, query: queryChannelListSearch},
	{name: "channel_list_tag_mode", seed: seedSnapshotChannels, query: queryChannelListTagMode},
	// 日志与统计
	{name: "user_logs", seed: seedSnapshotLogs, query: queryUserLogs},
	{name: "admin_logs", seed: seedSnapshotLogs, query: queryAdminLogs},
	{name: "usage_by_model", seed: seedSnapshotQuotaData, query: queryUsageByModel},
	{name: "ranking_buckets", seed: seedSnapshotQuotaData, query: queryRankingBuckets},
	// 用户与额度
	{name: "user_by_id", seed: seedSnapshotUsers, query: queryUserById},
	{name: "root_user", seed: seedSnapshotUsers, query: queryRootUser},
	{name: "user_quota", seed: seedSnapshotUsers, query: queryUserQuota},
}

// snapshotData 是用例准备的数据里，调用仓储函数时要用的主键。
type snapshotData struct {
	channels map[string]int // 渠道名称 → 主键
	users    map[string]int // 用户名 → 主键
}

// bootSnapshotStore 清空当前库并走生产启动路径建表，日志库与主库同库；测试进程里没有 Redis，令牌与用户的
// 读取因此都走数据库，测试结束时复原开关。返回当前库的种类。
func bootSnapshotStore(t *testing.T) storetest.Kind {
	t.Helper()
	previousRedis := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() { redis.RedisEnabled = previousRedis })

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	return storetest.Current(t).Kind
}

// snapshotChannel 是快照用例里的一个渠道：它在 groups（逗号分隔）的每个分组下提供 models（逗号分隔）的每个模型。
type snapshotChannel struct {
	name     string
	key      string
	groups   string
	models   string
	typ      int
	status   int
	priority int64
	tag      string // 为空时不写标签列
}

// snapshotChannels 是渠道类用例的渠道，基础地址都是 snapshotBaseURL。
var snapshotChannels = []snapshotChannel{
	{"snap-alpha", "sk-snap-alpha", "default,vip", "gpt-4", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled, 10, "prod"},
	{"snap-beta", "sk-snap-beta", "default", "gpt-4", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled, 5, "prod"},
	{"snap-gamma", "sk-snap-gamma", "vip", "gpt-4,claude", constant.ChannelTypeAnthropic, common.ChannelStatusEnabled, 0, "beta"},
	{"snap-delta", "sk-snap-delta", "default", "claude", constant.ChannelTypeAnthropic, common.ChannelStatusManuallyDisabled, 0, ""},
	{"snap-epsilon", "sk-snap-epsilon", "vip", "gpt-4", constant.ChannelTypeAnthropic, common.ChannelStatusEnabled, 0, "beta"},
}

// snapshotBaseURL 是快照用例里渠道的基础地址，带 LIKE 通配符 _。
const snapshotBaseURL = "https://snapshot.example/v_1"

// seedSnapshotChannels 按 snapshotChannels 写入渠道与能力，并让渠道读取走数据库（关闭内存渠道缓存）。
func seedSnapshotChannels(t *testing.T, data *snapshotData) {
	t.Helper()
	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })

	data.channels = make(map[string]int, len(snapshotChannels))
	for _, channel := range snapshotChannels {
		values := map[string]any{
			"type":         channel.typ,
			"key":          channel.key,
			"name":         channel.name,
			"status":       channel.status,
			"models":       channel.models,
			"group":        channel.groups,
			"priority":     channel.priority,
			"weight":       0,
			"base_url":     snapshotBaseURL,
			"created_time": snapshotTime,
		}
		if channel.tag != "" {
			values["tag"] = channel.tag
		}
		insertRows(t, dbstore.DB, &channelstore.Channel{}, []map[string]any{values})
		data.channels[channel.name] = idOf(t, dbstore.DB, &channelstore.Channel{}, "name = ?", channel.name)

		enabled := channel.status == common.ChannelStatusEnabled
		for _, group := range strings.Split(channel.groups, ",") {
			for _, model := range strings.Split(channel.models, ",") {
				ability := map[string]any{
					"group":      group,
					"model":      model,
					"channel_id": data.channels[channel.name],
					"enabled":    enabled,
					"priority":   channel.priority,
					"weight":     0,
				}
				if channel.tag != "" {
					ability["tag"] = channel.tag
				}
				insertRows(t, dbstore.DB, &channelstore.Ability{}, []map[string]any{ability})
			}
		}
	}
}

// queryChannelSelect 渠道选择：按分组与模型取启用的渠道——首次选择取最高优先级，排除已失败渠道后的重试降到
// 下一档优先级。每个（分组, 模型）的候选在各优先级上只有一个渠道，选出的渠道不随机。
func queryChannelSelect(t *testing.T, data *snapshotData) {
	preferredAPIType, ok := common.ChannelType2APIType(constant.ChannelTypeOpenAI)
	if !ok {
		t.Fatalf("渠道类型 %d 没有对应的接口类型", constant.ChannelTypeOpenAI)
	}
	const group, model = "default", "gpt-4"
	first, err := channelstore.GetRandomSatisfiedChannelWithRelayFormatForRetry(group, model, 0, preferredAPIType, relayconstant.RelayFormatOpenAI, 0, false)
	if err != nil {
		t.Fatalf("首次选择渠道失败: %v", err)
	}
	if first == nil || first.Id != data.channels["snap-alpha"] {
		t.Fatalf("首次选择取到的渠道 = %+v, want snap-alpha", first)
	}
	retry, err := channelstore.GetRandomSatisfiedChannelWithRelayFormatForRetry(group, model, 0, preferredAPIType, relayconstant.RelayFormatOpenAI, first.Id, false)
	if err != nil {
		t.Fatalf("重试选择渠道失败: %v", err)
	}
	if retry == nil || retry.Id != data.channels["snap-beta"] {
		t.Fatalf("重试选择取到的渠道 = %+v, want snap-beta", retry)
	}
}

// queryGroupEnabledModels 渠道选择：取某分组下启用的模型（去重）。
func queryGroupEnabledModels(t *testing.T, _ *snapshotData) {
	models, err := channelstore.GetGroupEnabledModels("vip")
	if err != nil {
		t.Fatalf("GetGroupEnabledModels 失败: %v", err)
	}
	slices.Sort(models)
	if want := []string{"claude", "gpt-4"}; !slices.Equal(models, want) {
		t.Errorf("vip 分组下启用的模型 = %q, want %q", models, want)
	}
}

// queryChannelEnabledAbilities 渠道选择：取渠道的启用模型——全部启用的能力行，以及带上渠道类型的同一批能力。
func queryChannelEnabledAbilities(t *testing.T, _ *snapshotData) {
	abilities, err := channelstore.GetAllEnableAbilities()
	if err != nil {
		t.Fatalf("GetAllEnableAbilities 失败: %v", err)
	}
	if len(abilities) != 6 {
		t.Errorf("启用的能力行 = %d 条, want 6 条", len(abilities))
	}
	withChannels, err := channelstore.GetAllEnableAbilityWithChannels()
	if err != nil {
		t.Fatalf("GetAllEnableAbilityWithChannels 失败: %v", err)
	}
	if len(withChannels) != 6 {
		t.Errorf("带渠道类型的启用能力 = %d 条, want 6 条", len(withChannels))
	}
}

// snapshotToken 是快照用例里的一枚令牌。
type snapshotToken struct {
	name   string
	key    string
	group  string
	status int
}

// snapshotTokens 是令牌用例的令牌，属于用户 snap-owner，按写入顺序取得自增主键。
var snapshotTokens = []snapshotToken{
	{"snap-prod_100", "sk-snap-00000000000000000000000000000000000000000001", "default", common.TokenStatusEnabled},
	{"snap-prod_100x", "sk-snap-00000000000000000000000000000000000000000002", "default", common.TokenStatusEnabled},
	{"snap-prod_100y", "sk-snap-00000000000000000000000000000000000000000003", "vip", common.TokenStatusEnabled},
	{"snap-dev", "sk-snap-00000000000000000000000000000000000000000004", "default", common.TokenStatusDisabled},
}

// snapshotTokenKey 是 queryTokenByKey 取的那枚令牌（snap-prod_100）的密钥。
const snapshotTokenKey = "sk-snap-00000000000000000000000000000000000000000001"

// seedSnapshotTokens 写入用户 snap-owner 与 snapshotTokens。
func seedSnapshotTokens(t *testing.T, data *snapshotData) {
	t.Helper()
	data.users = map[string]int{"snap-owner": seedSnapshotUser(t, "snap-owner", common.RoleCommonUser)}
	for _, token := range snapshotTokens {
		insertRows(t, dbstore.DB, &tokenstore.Token{}, []map[string]any{{
			"user_id": data.users["snap-owner"],
			"key":     token.key,
			"name":    token.name,
			"status":  token.status,
			"group":   token.group,
		}})
	}
}

// queryTokenByKey 令牌鉴权：按 key 取令牌。
func queryTokenByKey(t *testing.T, _ *snapshotData) {
	token, err := tokenstore.GetTokenByKey(snapshotTokenKey, false)
	if err != nil {
		t.Fatalf("GetTokenByKey 失败: %v", err)
	}
	if token == nil || token.Name != "snap-prod_100" {
		t.Fatalf("按 key 取到的令牌 = %+v, want 名称为 snap-prod_100 的令牌", token)
	}
}

// queryTokensByGroup 令牌鉴权：按分组取可用的令牌——名称或密钥模糊匹配、分组 default、启用状态。关键字带用户
// 通配符 % 与需要转义的 _。
func queryTokensByGroup(t *testing.T, data *snapshotData) {
	tokens, total, err := tokenstore.SearchUserTokens(data.users["snap-owner"], "prod_100%", "sk-snap-%", "default", common.TokenStatusEnabled, true, 0, 10)
	if err != nil {
		t.Fatalf("SearchUserTokens 失败: %v", err)
	}
	names := make([]string, 0, len(tokens))
	for _, token := range tokens {
		names = append(names, token.Name)
	}
	if want := []string{"snap-prod_100x", "snap-prod_100"}; total != 2 || !slices.Equal(names, want) {
		t.Errorf("default 分组下启用的令牌 = %q（共 %d 枚）, want %q（共 2 枚）", names, total, want)
	}
}

// queryChannelListPage 渠道列表：分页列表——满足分组、状态、类型过滤的渠道总数与其中一页。
func queryChannelListPage(t *testing.T, _ *snapshotData) {
	total, err := channelstore.CountChannels("vip", common.ChannelStatusEnabled, constant.ChannelTypeAnthropic)
	if err != nil {
		t.Fatalf("CountChannels 失败: %v", err)
	}
	if total != 2 {
		t.Errorf("vip 分组下启用的 Anthropic 渠道 = %d 个, want 2 个", total)
	}
	channels, err := channelstore.ListChannels("vip", common.ChannelStatusEnabled, constant.ChannelTypeAnthropic, 1, 5, true)
	if err != nil {
		t.Fatalf("ListChannels 失败: %v", err)
	}
	names := make([]string, 0, len(channels))
	for _, channel := range channels {
		names = append(names, channel.Name)
	}
	if want := []string{"snap-gamma"}; !slices.Equal(names, want) {
		t.Errorf("渠道列表跳过第一个之后的一页 = %q, want %q", names, want)
	}
}

// queryChannelListSearch 渠道列表：带关键字与分组过滤的列表——关键字按主键、名称、密钥、基础地址匹配
// （这里按基础地址模糊匹配，关键字带 LIKE 通配符 _），另按模型、分组与标签过滤，一并取渠道总数与各类型的
// 数量。
func queryChannelListSearch(t *testing.T, _ *snapshotData) {
	channels, total, typeCounts, err := channelstore.SearchChannelsWithMeta("snapshot.example/v_1", "default", "gpt-4", true, 0, "", "prod", -1, -1, 0, 20)
	if err != nil {
		t.Fatalf("SearchChannelsWithMeta 失败: %v", err)
	}
	names := make([]string, 0, len(channels))
	for _, channel := range channels {
		names = append(names, channel.Name)
	}
	openAI := int64(constant.ChannelTypeOpenAI)
	if want := []string{"snap-beta", "snap-alpha"}; total != 2 || !slices.Equal(names, want) || len(typeCounts) != 1 || typeCounts[openAI] != 2 {
		t.Errorf("搜索结果 = %q（共 %d 个，各类型 %v）, want %q（共 2 个，OpenAI 2 个）", names, total, typeCounts, want)
	}
}

// queryChannelListTagMode 渠道列表的标签模式：标签页、标签总数、标签下的渠道。
func queryChannelListTagMode(t *testing.T, _ *snapshotData) {
	tags, err := channelstore.ListChannelTags("vip", -1, -1, 0, 10)
	if err != nil {
		t.Fatalf("ListChannelTags 失败: %v", err)
	}
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		names = append(names, *tag)
	}
	if want := []string{"beta", "prod"}; !slices.Equal(names, want) {
		t.Errorf("vip 分组的标签页 = %q, want %q", names, want)
	}
	total, err := channelstore.CountChannelTags("vip", -1, -1)
	if err != nil {
		t.Fatalf("CountChannelTags 失败: %v", err)
	}
	if total != 2 {
		t.Errorf("vip 分组的标签总数 = %d, want 2", total)
	}
	channels, err := channelstore.ListChannelsByTag("prod", "vip", -1, -1)
	if err != nil {
		t.Fatalf("ListChannelsByTag 失败: %v", err)
	}
	if len(channels) != 1 || channels[0].Name != "snap-alpha" || channels[0].Key != "" {
		t.Errorf("vip 分组标签 prod 下的渠道 = %+v, want 只有不带密钥列的 snap-alpha", channels)
	}
}

// seedSnapshotLogs 写入两个用户、它们的日志，以及日志列表为模型填充图标要读的一条模型元数据与一个供应商。
func seedSnapshotLogs(t *testing.T, data *snapshotData) {
	t.Helper()
	data.users = map[string]int{
		"snap-owner":  seedSnapshotUser(t, "snap-owner", common.RoleCommonUser),
		"snap-viewer": seedSnapshotUser(t, "snap-viewer", common.RoleCommonUser),
	}
	log := func(username string, user int, typ int, model, tokenName, group string) map[string]any {
		return map[string]any{
			"user_id":    user,
			"username":   username,
			"created_at": snapshotTime,
			"type":       typ,
			"content":    "snapshot seed",
			"model_name": model,
			"token_name": tokenName,
			"quota":      5,
			"channel_id": 7,
			"group":      group,
			"ip":         "127.0.0.1",
			"ua":         "curl/8.5.0",
			"platform":   "cli",
		}
	}
	owner, viewer := data.users["snap-owner"], data.users["snap-viewer"]
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, []map[string]any{
		log("snap-owner", owner, logstore.LogTypeConsume, "gpt-4", "snap-prod_100", "default"),
		log("snap-owner", owner, logstore.LogTypeConsume, "gpt-4o_mini", "snap-prod_100", "default"),
		log("snap-owner", owner, logstore.LogTypeConsume, "claude", "snap-prod_100", "default"),
		log("snap-owner", owner, logstore.LogTypeConsume, "gpt-4", "snap-dev", "default"),
		log("snap-owner", owner, logstore.LogTypeConsume, "gpt-4", "snap-prod_100", "vip"),
		log("snap-owner", owner, logstore.LogTypeError, "gpt-4", "snap-prod_100", "default"),
		log("snap-viewer", viewer, logstore.LogTypeConsume, "gpt-4", "snap-prod_100", "default"),
	})
	// 模型元数据里只有 gpt-4，它的图标取自供应商 1。
	insertRows(t, dbstore.DB, &vendormetastore.Model{}, []map[string]any{{
		"model_name": "gpt-4",
		"vendor_id":  1,
		"status":     1,
	}})
	insertRows(t, dbstore.DB, &vendormetastore.Vendor{}, []map[string]any{{
		"name":   "snap-vendor",
		"icon":   "snap-icon",
		"status": 1,
	}})
}

// queryUserLogs 日志与统计：用户日志列表——按类型、时间段、模型（模糊匹配，% 是用户通配符）、令牌名、分组、
// IP 与 UA（子串匹配）过滤，取总数与一页。
func queryUserLogs(t *testing.T, data *snapshotData) {
	logs, total, err := logstore.GetUserLogs(data.users["snap-owner"], logstore.LogTypeConsume, snapshotTime, snapshotTime+3600,
		"gpt%", "snap-prod_100", 0, 20, "default", "", "", "127.0.0.1", "curl/8.5", "", "")
	if err != nil {
		t.Fatalf("GetUserLogs 失败: %v", err)
	}
	if total != 2 || len(logs) != 2 {
		t.Errorf("用户日志 = %d 条（共 %d 条）, want 2 条", len(logs), total)
	}
}

// queryAdminLogs 日志与统计：管理端日志列表——按时间段、模型（子串匹配，关键字里的 _ 按字面匹配）、用户名、渠道与
// 分组过滤，取总数与一页。
func queryAdminLogs(t *testing.T, data *snapshotData) {
	logs, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, snapshotTime, snapshotTime+3600,
		"gpt-4o_mini", "snap-owner", "", 0, 20, 7, "default", "", "", "", "", "", "")
	if err != nil {
		t.Fatalf("GetAllLogs 失败: %v", err)
	}
	if total != 1 || len(logs) != 1 {
		t.Errorf("管理端日志 = %d 条（共 %d 条）, want 1 条", len(logs), total)
	}
}

// snapshotQuotaRows 是快照用例写入 quota_data 的聚合行：三个模型、两个平台，created_at 都在 snapshotTime 所在的小时内。
var snapshotQuotaRows = []struct {
	model, platform string
	createdAt       int64
}{
	{"gpt-4", "cli", snapshotTime},
	{"gpt-4", "web", snapshotTime + 600},
	{"gpt-4o", "cli", snapshotTime},
	{"claude", "web", snapshotTime},
}

// seedSnapshotQuotaData 按 snapshotQuotaRows 写入用户 snap-owner 的 quota_data。
func seedSnapshotQuotaData(t *testing.T, data *snapshotData) {
	t.Helper()
	data.users = map[string]int{"snap-owner": seedSnapshotUser(t, "snap-owner", common.RoleCommonUser)}
	rows := make([]map[string]any, 0, len(snapshotQuotaRows))
	for _, row := range snapshotQuotaRows {
		rows = append(rows, map[string]any{
			"user_id":    data.users["snap-owner"],
			"username":   "snap-owner",
			"model_name": row.model,
			"platform":   row.platform,
			"created_at": row.createdAt,
			"token_used": 100,
			"count":      1,
			"quota":      5,
			"fail_count": 0,
		})
	}
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, rows)
}

// queryUsageByModel 日志与统计：按模型的用量统计——某用户在时间段内按模型与时间的聚合。
func queryUsageByModel(t *testing.T, data *snapshotData) {
	rows, err := usedatastore.GetQuotaDataByUserId(data.users["snap-owner"], snapshotTime-3600, snapshotTime+7200)
	if err != nil {
		t.Fatalf("GetQuotaDataByUserId 失败: %v", err)
	}
	if len(rows) != 4 {
		t.Errorf("按模型与时间的用量 = %d 行, want 4 行", len(rows))
	}
}

// queryRankingBuckets 日志与统计：排行榜的分桶查询——按模型的天级桶（带时区偏移）与按平台的小时级桶。
func queryRankingBuckets(t *testing.T, _ *snapshotData) {
	quotaBuckets, err := usedatastore.GetRankingQuotaBuckets(snapshotTime-86400, snapshotTime+86400, 86400, 8*3600)
	if err != nil {
		t.Fatalf("GetRankingQuotaBuckets 失败: %v", err)
	}
	if len(quotaBuckets) != 3 {
		t.Errorf("按模型的分桶 = %d 行, want 3 行", len(quotaBuckets))
	}
	platformBuckets, err := usedatastore.GetRankingPlatformBuckets(snapshotTime-3600, snapshotTime+7200, 3600, 8*3600)
	if err != nil {
		t.Fatalf("GetRankingPlatformBuckets 失败: %v", err)
	}
	if len(platformBuckets) != 2 {
		t.Errorf("按平台的分桶 = %d 行, want 2 行", len(platformBuckets))
	}
}

// seedSnapshotUsers 写入一个普通用户与一个超级管理员。
func seedSnapshotUsers(t *testing.T, data *snapshotData) {
	t.Helper()
	data.users = map[string]int{
		"snap-owner": seedSnapshotUser(t, "snap-owner", common.RoleCommonUser),
		"snap-root":  seedSnapshotUser(t, "snap-root", common.RoleRootUser),
	}
}

// seedSnapshotUser 写入一个启用状态的用户，额度 5000、已用 300、请求 12 次，返回它的主键。
func seedSnapshotUser(t *testing.T, username string, role int) int {
	t.Helper()
	insertRows(t, dbstore.DB, &userstore.User{}, []map[string]any{{
		"username":      username,
		"password":      "placeholder",
		"display_name":  username,
		"role":          role,
		"status":        common.UserStatusEnabled,
		"auth_version":  1,
		"group":         "default",
		"quota":         5000,
		"used_quota":    300,
		"request_count": 12,
	}})
	return idOf(t, dbstore.DB, &userstore.User{}, "username = ?", username)
}

// queryUserById 用户与额度：按 id 取用户，不读取口令与访问令牌两列。
func queryUserById(t *testing.T, data *snapshotData) {
	user, err := userstore.GetUserById(data.users["snap-owner"], false)
	if err != nil {
		t.Fatalf("GetUserById 失败: %v", err)
	}
	if user.Username != "snap-owner" || user.Password != "" || user.AccessToken != nil {
		t.Errorf("按 id 取到的用户 = %+v, want 不带口令与访问令牌的 snap-owner", user)
	}
}

// queryRootUser 用户与额度：取 root 用户。
func queryRootUser(t *testing.T, _ *snapshotData) {
	user, err := userstore.GetRootUser()
	if err != nil {
		t.Fatalf("GetRootUser 失败: %v", err)
	}
	if user.Username != "snap-root" {
		t.Errorf("root 用户 = %q, want snap-root", user.Username)
	}
}

// queryUserQuota 用户与额度：读取用户的额度与已用额度。
func queryUserQuota(t *testing.T, data *snapshotData) {
	quota, err := userstore.GetUserQuota(data.users["snap-owner"], false)
	if err != nil {
		t.Fatalf("GetUserQuota 失败: %v", err)
	}
	used, err := userstore.GetUserUsedQuota(data.users["snap-owner"])
	if err != nil {
		t.Fatalf("GetUserUsedQuota 失败: %v", err)
	}
	if quota != 5000 || used != 300 {
		t.Errorf("用户的额度与已用额度 = %d、%d, want 5000、300", quota, used)
	}
}

// insertRows 把 rows 逐行以 map 行写入 handle 上 model 所指的表。不用结构体 Create：GORM 会把结构体里带
// default 标签的零值替换成默认值，写入的数据会失真。
func insertRows(t *testing.T, handle *dbstore.Handle, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i+1, err)
		}
	}
}

// idOf 返回 handle 上 model 所指的表里满足 condition 的那一行的主键；满足条件的不止一行或没有行时失败。
func idOf(t *testing.T, handle *dbstore.Handle, model any, condition string, arg any) int {
	t.Helper()
	var ids []int
	if err := handle.Model(model).Where(condition, arg).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读取 %T 里满足 %q 的主键失败: %v", model, condition, err)
	}
	if len(ids) != 1 {
		t.Fatalf("%T 里满足 %q 的主键 = %v, want 恰好一行", model, condition, ids)
	}
	return ids[0]
}

// assertSnapshot 把用例 name 在 kind 库上发出的 statements 与基线比对。
func assertSnapshot(t *testing.T, kind storetest.Kind, name string, statements []string) {
	t.Helper()
	t.Logf("SQL_SNAPSHOT|%s|%s|%d 条语句", kind, name, len(statements))
	if len(statements) == 0 {
		t.Fatalf("用例 %s 没有记录到任何语句", name)
	}
	for _, statement := range statements {
		if violations := ruleViolations(statement); len(violations) > 0 {
			t.Fatalf("用例 %s 发出了不符合六库通用写法要求的语句（%s），不写基线也不比对：%s", name, strings.Join(violations, "、"), statement)
		}
	}

	path := snapshotPath(kind, name)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && os.Getenv(recordBaselineEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("建基线目录失败: %v", err)
		}
		if err := os.WriteFile(path, []byte(baselineText(statements)), 0o644); err != nil {
			t.Fatalf("写基线文件 %s 失败: %v", path, err)
		}
		t.Logf("已生成基线文件 %s（%d 条语句）", path, len(statements))
		return
	}
	if err != nil {
		t.Fatalf("读取基线文件 %s 失败: %v（仓储查询有意变化后先删掉旧基线，再按文件头注释重新录制）", path, err)
	}
	if diff := diffStatements(baselineStatements(raw), statements); diff != "" {
		t.Errorf("用例 %s 发出的语句与基线 %s 不一致：\n%s", name, path, diff)
	}
}

// snapshotPath 返回 kind 库上用例 name 的基线文件路径。
func snapshotPath(kind storetest.Kind, name string) string {
	return filepath.Join("testdata", "snapshot", string(kind), name+".sql")
}

// baselineText 把语句写成基线文件的内容：一条一行，按先后排列。
func baselineText(statements []string) string {
	return strings.Join(statements, "\n") + "\n"
}

// baselineStatements 读出基线文件里的语句：一行一条，按文件里的先后排列。
func baselineStatements(raw []byte) []string {
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// diffStatements 比较基线里的语句与本次发出的语句，返回逐行差异：基线里去掉的行与本次多出的行各占一行，
// 带上它在该侧的行号。两边完全一致时返回空串。
func diffStatements(baseline, statements []string) string {
	n, m := len(baseline), len(statements)
	// common[i][j] 是 baseline[i:] 与 statements[j:] 的最长公共子序列长度。
	common := make([][]int, n+1)
	for i := range common {
		common[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if baseline[i] == statements[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var diff strings.Builder
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && baseline[i] == statements[j]:
			i, j = i+1, j+1
		case j == m || (i < n && common[i+1][j] >= common[i][j+1]):
			fmt.Fprintf(&diff, "- 基线第 %d 行: %s\n", i+1, baseline[i])
			i++
		default:
			fmt.Fprintf(&diff, "+ 本次第 %d 行: %s\n", j+1, statements[j])
			j++
		}
	}
	if diff.Len() == 0 {
		return ""
	}
	return fmt.Sprintf("基线 %d 条，本次 %d 条\n%s", n, m, strings.TrimSuffix(diff.String(), "\n"))
}

// quotedText 匹配语句里引号中的一段文本：字符串字面量，以及引用起来的标识符；段内重复的引号表示引号本身。
var quotedText = regexp.MustCompile(`'(?:[^']|'')*'|"([^"]|"")*"`)

var (
	// coalesceOnSomeDatabases 匹配 IFNULL、NVL、NVL2 的调用。
	coalesceOnSomeDatabases = regexp.MustCompile(`(?i)\b(?:IFNULL|NVL2?)\s*\(`)
	// likeOperator 匹配 LIKE 运算符。
	likeOperator = regexp.MustCompile(`(?i)\bLIKE\b`)
	// escapeClause 匹配 LIKE 的 ESCAPE 子句。
	escapeClause = regexp.MustCompile(`(?i)\bESCAPE\b`)
)

// ruleViolations 返回 statement 不符合六库通用写法要求的地方。核对时先去掉引号里的文本，字面量里的同样写法不算。
func ruleViolations(statement string) []string {
	bare := quotedText.ReplaceAllString(statement, "")
	var violations []string
	if coalesceOnSomeDatabases.MatchString(bare) {
		violations = append(violations, "空值合并用了 IFNULL、NVL 或 NVL2，六个库通用的写法是 COALESCE")
	}
	if strings.Contains(bare, "||") {
		violations = append(violations, "用双竖线拼接字符串，MySQL 里它是逻辑或")
	}
	// 每个 LIKE 都要带 ESCAPE：去掉引号里的文本之后，两种关键字出现的次数必须相等。
	if likes, escapes := len(likeOperator.FindAllStringIndex(bare, -1)), len(escapeClause.FindAllStringIndex(bare, -1)); likes != escapes {
		violations = append(violations, fmt.Sprintf("LIKE 出现 %d 次、ESCAPE 出现 %d 次，每个 LIKE 都要带 ESCAPE", likes, escapes))
	}
	return violations
}
