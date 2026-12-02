package logstore_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// mixedLogDBDropAllTables 让 LOG_SQL_DSN 所指的日志库从空库开始：按生产方式
// 打开、删除全部数据表后关闭连接，测试里 InitLogDB 会重新打开它。
func mixedLogDBDropAllTables(t *testing.T) {
	t.Helper()
	handle, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err != nil {
		t.Fatalf("按生产方式打开日志库失败: %v", err)
	}
	defer func() {
		sqlDB, closeErr := handle.SQLDB()
		if closeErr != nil {
			t.Errorf("取日志库连接池失败: %v", closeErr)
			return
		}
		if closeErr := sqlDB.Close(); closeErr != nil {
			t.Errorf("关闭日志库连接失败: %v", closeErr)
		}
	}()
	storetest.DropAllTables(t, handle.DB)
}

// mixedLogRow 是写入日志库的一行日志；content 为「日志-序号」，用于辨认行。
type mixedLogRow struct {
	userId     int
	username   string
	group      string
	typ        int
	quota      int
	prompt     int
	completion int
}

// seedMixedLogs 以 map 行写入日志，created_at 取当前时刻，使最近一分钟的
// 实时统计也能命中这些行。行按写入顺序取得自增主键，查询结果按
// created_at desc, id desc 即写入顺序的逆序。
func seedMixedLogs(t *testing.T, rows []mixedLogRow) {
	t.Helper()
	now := time.Now().Unix()
	for i, row := range rows {
		err := dbstore.LOG_DB.Model(&logstore.Log{}).Create(map[string]any{
			"user_id":           row.userId,
			"username":          row.username,
			"created_at":        now,
			"type":              row.typ,
			"content":           fmt.Sprintf("日志-%02d", i+1),
			"quota":             row.quota,
			"prompt_tokens":     row.prompt,
			"completion_tokens": row.completion,
			"token_name":        "探针令牌",
			"channel_id":        1,
			"group":             row.group,
			"other":             "{}",
		}).Error
		if err != nil {
			t.Fatalf("写入第 %d 行日志失败: %v", i+1, err)
		}
	}
}

// mixedLogContents 取返回日志的 content 序列。
func mixedLogContents(logs []*logstore.Log) []string {
	out := make([]string, 0, len(logs))
	for _, item := range logs {
		out = append(out, item.Content)
	}
	return out
}

// 混合日志库用例的分组名与用户主键。
const (
	groupDefault = "default"
	groupVip     = "vip"
	groupChinese = "中文分组"
	userA        = 1
	userB        = 2
)

// mixedLogSeed 是混合日志库用例写入日志库的那批日志：两个用户在三个分组下的
// 消费日志，vip 分组另有一条错误日志。
var mixedLogSeed = []mixedLogRow{
	{userA, "用户甲", groupDefault, logstore.LogTypeConsume, 100, 1, 1},
	{userA, "用户甲", groupVip, logstore.LogTypeConsume, 11, 3, 1},
	{userA, "用户甲", groupVip, logstore.LogTypeConsume, 13, 5, 2},
	{userA, "用户甲", groupVip, logstore.LogTypeError, 0, 0, 0},
	{userA, "用户甲", groupChinese, logstore.LogTypeConsume, 7, 2, 0},
	{userB, "用户乙", groupVip, logstore.LogTypeConsume, 1000, 0, 0},
	{userB, "用户乙", groupChinese, logstore.LogTypeConsume, 5, 0, 0},
}

// TestLiveLogQueriesOnMixedLogDB 主库与日志库是不同家族的数据库时，按分组
// 过滤的日志列表与统计查询在日志库上正确执行：条件里的 group 列按日志库
// 自己的方言引用。
func TestLiveLogQueriesOnMixedLogDB(t *testing.T) {
	main := storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用，跳过主库与日志库异构的日志查询用例")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")
	storetest.RunAsMaster(t)
	mixedLogDBDropAllTables(t)

	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	if dbstore.LOG_DB == dbstore.DB {
		t.Fatal("LOG_SQL_DSN 已设置时日志库应是独立的连接")
	}
	t.Logf("主库 %s，日志库 %s", main.Kind, logTarget.Kind)
	seedMixedLogs(t, mixedLogSeed)

	assertLogQueriesFilterByGroup(t)
}

// assertLogQueriesFilterByGroup 断言按分组过滤的日志列表与统计查询在已写入
// mixedLogSeed 的日志库上正确执行。
func assertLogQueriesFilterByGroup(t *testing.T) {
	t.Helper()

	// GetAllLogs(logType, start, end, modelName, username, tokenName, startIdx, num, channel, group, ...)
	t.Run("GetAllLogs 按分组过滤", func(t *testing.T) {
		logs, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, 0, 0, "", "", "", 0, 100, 0, groupVip, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetAllLogs 失败: %v", err)
		}
		if want := []string{"日志-06", "日志-04", "日志-03", "日志-02"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("vip 分组的日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})
	t.Run("GetAllLogs 按中文分组过滤", func(t *testing.T) {
		logs, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, 0, 0, "", "", "", 0, 100, 0, groupChinese, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetAllLogs 失败: %v", err)
		}
		if want := []string{"日志-07", "日志-05"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("中文分组的日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})
	t.Run("GetAllLogs 分组加用户名", func(t *testing.T) {
		logs, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, 0, 0, "", "用户甲", "", 0, 100, 0, groupVip, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetAllLogs 失败: %v", err)
		}
		if want := []string{"日志-04", "日志-03", "日志-02"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("用户甲在 vip 分组的日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})
	t.Run("GetAllLogs 不按分组过滤", func(t *testing.T) {
		_, total, err := logstore.GetAllLogs(logstore.LogTypeUnknown, 0, 0, "", "", "", 0, 100, 0, "", "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetAllLogs 失败: %v", err)
		}
		if total != 7 {
			t.Fatalf("total = %d, want 7", total)
		}
	})
	t.Run("GetAllLogs 分组加类型", func(t *testing.T) {
		logs, total, err := logstore.GetAllLogs(logstore.LogTypeConsume, 0, 0, "", "", "", 0, 100, 0, groupVip, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetAllLogs 失败: %v", err)
		}
		if want := []string{"日志-06", "日志-03", "日志-02"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("vip 分组的消费日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})

	// GetUserLogs(userId, logType, start, end, modelName, tokenName, startIdx, num, group, ...)
	t.Run("GetUserLogs 按分组过滤", func(t *testing.T) {
		logs, total, err := logstore.GetUserLogs(userA, logstore.LogTypeUnknown, 0, 0, "", "", 0, 100, groupVip, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetUserLogs 失败: %v", err)
		}
		if want := []string{"日志-04", "日志-03", "日志-02"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("用户甲在 vip 分组的日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})
	t.Run("GetUserLogs 按中文分组过滤", func(t *testing.T) {
		logs, total, err := logstore.GetUserLogs(userB, logstore.LogTypeUnknown, 0, 0, "", "", 0, 100, groupChinese, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetUserLogs 失败: %v", err)
		}
		if want := []string{"日志-07"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("用户乙在中文分组的日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})
	t.Run("GetUserLogs 分组加消费类型", func(t *testing.T) {
		logs, total, err := logstore.GetUserLogs(userA, logstore.LogTypeConsume, 0, 0, "", "", 0, 100, groupVip, "", "", "", "", "", "")
		if err != nil {
			t.Fatalf("GetUserLogs 失败: %v", err)
		}
		if want := []string{"日志-03", "日志-02"}; !slices.Equal(mixedLogContents(logs), want) || total != int64(len(want)) {
			t.Fatalf("用户甲在 vip 分组的消费日志 = %q, total = %d, want %q", mixedLogContents(logs), total, want)
		}
	})

	t.Run("SumUsedQuota 按分组统计", func(t *testing.T) {
		stat, err := logstore.SumUsedQuota(logstore.LogTypeUnknown, 0, 0, logstore.LogStatFilter{Group: groupVip})
		if err != nil {
			t.Fatalf("SumUsedQuota 失败: %v", err)
		}
		// vip 分组：消费额度 11 + 13 + 1000，消费 3 次、出错 1 次，
		// 最近一分钟 3 次请求、3 + 1 + 5 + 2 个 token。
		if want := (logstore.Stat{Quota: 1024, Rpm: 3, Tpm: 11, SuccessCount: 3, FailCount: 1}); stat != want {
			t.Fatalf("vip 分组的统计 = %+v, want %+v", stat, want)
		}
	})
	t.Run("SumUsedQuota 按中文分组统计", func(t *testing.T) {
		stat, err := logstore.SumUsedQuota(logstore.LogTypeUnknown, 0, 0, logstore.LogStatFilter{Group: groupChinese})
		if err != nil {
			t.Fatalf("SumUsedQuota 失败: %v", err)
		}
		if want := (logstore.Stat{Quota: 12, Rpm: 2, Tpm: 2, SuccessCount: 2, FailCount: 0}); stat != want {
			t.Fatalf("中文分组的统计 = %+v, want %+v", stat, want)
		}
	})
	t.Run("SumUsedQuota 分组加用户名统计", func(t *testing.T) {
		stat, err := logstore.SumUsedQuota(logstore.LogTypeUnknown, 0, 0, logstore.LogStatFilter{Username: "用户甲", Group: groupVip})
		if err != nil {
			t.Fatalf("SumUsedQuota 失败: %v", err)
		}
		if want := (logstore.Stat{Quota: 24, Rpm: 2, Tpm: 11, SuccessCount: 2, FailCount: 1}); stat != want {
			t.Fatalf("用户甲在 vip 分组的统计 = %+v, want %+v", stat, want)
		}
	})
	t.Run("QueryRpmTpm 按分组统计", func(t *testing.T) {
		rpm, tpm, err := logstore.QueryRpmTpm(logstore.LogStatFilter{Group: groupVip})
		if err != nil {
			t.Fatalf("QueryRpmTpm 失败: %v", err)
		}
		if rpm != 3 || tpm != 11 {
			t.Fatalf("vip 分组的 rpm/tpm = %d/%d, want 3/11", rpm, tpm)
		}
	})
}

// logDBFamily 给出一种数据库在「主库与日志库异构」意义上的家族：PostgreSQL、
// openGauss 与金仓同属 PG 系，其余各自成一家。
func logDBFamily(kind storetest.Kind) string {
	switch kind {
	case storetest.KindPostgres, storetest.KindOpenGauss, storetest.KindKingbase:
		return "postgres"
	}
	return string(kind)
}

// TestLiveLogQueriesOnEveryMixedLogDB 每一种与主库不同家族的数据库作独立日志库时，
// 按分组过滤的日志列表与统计查询都正确执行：group 列的引用形式随日志库的类型
// 变化，这里把可用的日志库逐个接上，覆盖全部日志库类型。
func TestLiveLogQueriesOnEveryMixedLogDB(t *testing.T) {
	main := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	for _, peer := range storetest.Peers(t) {
		if logDBFamily(peer.Kind) == logDBFamily(main.Kind) {
			continue
		}
		t.Run(string(peer.Kind), func(t *testing.T) {
			peer.Apply(t, "LOG_SQL_DSN")
			// 上一个子测试留下的独立日志库连接先关掉，日志库由 InitLogDB 重新打开。
			if dbstore.LOG_DB != nil && dbstore.LOG_DB != dbstore.DB {
				sqlDB, err := dbstore.LOG_DB.SQLDB()
				if err != nil {
					t.Fatalf("取上一个日志库的连接池失败: %v", err)
				}
				if err := sqlDB.Close(); err != nil {
					t.Fatalf("关闭上一个日志库的连接失败: %v", err)
				}
				dbstore.LOG_DB = nil
			}
			mixedLogDBDropAllTables(t)
			if err := dbmigrate.InitLogDB(); err != nil {
				t.Fatalf("InitLogDB（日志库 %s）失败: %v", peer.Kind, err)
			}
			if dbstore.LOG_DB == dbstore.DB {
				t.Fatal("LOG_SQL_DSN 已设置时日志库应是独立的连接")
			}
			t.Logf("主库 %s，日志库 %s", main.Kind, peer.Kind)
			seedMixedLogs(t, mixedLogSeed)
			assertLogQueriesFilterByGroup(t)
		})
	}
}
