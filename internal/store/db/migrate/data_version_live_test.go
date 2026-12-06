package dbmigrate

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// statementTimer 记录一个句柄上发出的每一条语句的耗时与写语句改动的行数。按行读取、查询、更新、删除、插入与
// 原生执行六类语句各在默认回调的前后挂一个回调，两个回调之间的时长记为这条语句的耗时。
type statementTimer struct {
	mu       sync.Mutex
	started  map[*gorm.DB]time.Time
	elapsed  map[string][]time.Duration
	affected int64
}

// newStatementTimer 在 handle 上开始记录语句耗时，测试结束后摘下回调。
func newStatementTimer(t *testing.T, handle *dbstore.Handle) *statementTimer {
	t.Helper()

	timer := &statementTimer{started: map[*gorm.DB]time.Time{}, elapsed: map[string][]time.Duration{}}
	callbacks := handle.Callback()
	hooks := []struct {
		kind   string
		before func(name string, fn func(*gorm.DB)) error
		after  func(name string, fn func(*gorm.DB)) error
		remove func(name string) error
	}{
		{"row", callbacks.Row().Before("gorm:row").Register, callbacks.Row().After("gorm:row").Register, callbacks.Row().Remove},
		{"query", callbacks.Query().Before("gorm:query").Register, callbacks.Query().After("gorm:query").Register, callbacks.Query().Remove},
		{"update", callbacks.Update().Before("gorm:update").Register, callbacks.Update().After("gorm:update").Register, callbacks.Update().Remove},
		{"delete", callbacks.Delete().Before("gorm:delete").Register, callbacks.Delete().After("gorm:delete").Register, callbacks.Delete().Remove},
		{"create", callbacks.Create().Before("gorm:create").Register, callbacks.Create().After("gorm:create").Register, callbacks.Create().Remove},
		{"raw", callbacks.Raw().Before("gorm:raw").Register, callbacks.Raw().After("gorm:raw").Register, callbacks.Raw().Remove},
	}
	for _, hook := range hooks {
		before := fmt.Sprintf("test:statement_timer_%d_%s", faultSequence.Add(1), hook.kind)
		after := before + "_after"
		if err := hook.before(before, timer.begin); err != nil {
			t.Fatalf("登记语句计时回调失败: %v", err)
		}
		if err := hook.after(after, func(tx *gorm.DB) { timer.end(hook.kind, tx) }); err != nil {
			t.Fatalf("登记语句计时回调失败: %v", err)
		}
		t.Cleanup(func() {
			if err := hook.remove(before); err != nil {
				t.Errorf("摘下语句计时回调失败: %v", err)
			}
			if err := hook.remove(after); err != nil {
				t.Errorf("摘下语句计时回调失败: %v", err)
			}
		})
	}
	return timer
}

// begin 记下一条语句开始执行的时刻。
func (s *statementTimer) begin(tx *gorm.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started[tx] = time.Now()
}

// end 记下一条 kind 类语句的耗时。
func (s *statementTimer) end(kind string, tx *gorm.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start, ok := s.started[tx]
	if !ok {
		return
	}
	delete(s.started, tx)
	s.elapsed[kind] = append(s.elapsed[kind], time.Since(start))
	if slices.Contains([]string{"update", "delete", "create", "raw"}, kind) {
		s.affected += tx.RowsAffected
	}
}

// reset 清空已经记录的语句。
func (s *statementTimer) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.elapsed)
	s.affected = 0
}

// rowsAffected 给出到目前为止记录到的写语句（更新、删除、插入与原生执行）改动的行数合计。
func (s *statementTimer) rowsAffected() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.affected
}

// String 给出记录到的语句的统计：各类语句的条数、最慢的一条语句的类别与耗时、全部语句的耗时合计。
func (s *statementTimer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	kinds := make([]string, 0, len(s.elapsed))
	for kind := range s.elapsed {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	if len(kinds) == 0 {
		return "没有发出语句"
	}
	var counts []string
	var total, slowest time.Duration
	var slowestKind string
	for _, kind := range kinds {
		counts = append(counts, fmt.Sprintf("%s %d 条", kind, len(s.elapsed[kind])))
		for _, elapsed := range s.elapsed[kind] {
			total += elapsed
			if elapsed > slowest {
				slowest, slowestKind = elapsed, kind
			}
		}
	}
	return fmt.Sprintf("语句 %s；最慢的一条是 %s 类语句，%s；语句耗时合计 %s",
		strings.Join(counts, "、"), slowestKind, slowest.Round(time.Millisecond), total.Round(time.Millisecond))
}

// batchTimer 给上下文的每一次 Batch 计时：batches 依次记下各个批次的耗时。
type batchTimer struct {
	dbschema.Context
	batches []time.Duration
}

// Batch 执行上下文的 Batch，并记下这一次调用的耗时。
func (c *batchTimer) Batch(fn func(dbschema.Context) error) error {
	start := time.Now()
	err := c.Context.Batch(fn)
	c.batches = append(c.batches, time.Since(start))
	return err
}

// String 给出批次的统计：批次的个数与最慢的一个批次的耗时。
func (c *batchTimer) String() string {
	if len(c.batches) == 0 {
		return "没有提交批次"
	}
	return fmt.Sprintf("批次 %d 个，最慢的一个批次 %s", len(c.batches), slices.Max(c.batches).Round(time.Millisecond))
}

const (
	// liveSecondRangeStart 是 TestLiveDataVersionsAcrossPrimaryKeyRanges 写入的第二段主键区间的起点。
	liveSecondRangeStart = primaryKeyWindow + 1
	// liveSecondRangeRows 是 TestLiveDataVersionsAcrossPrimaryKeyRanges 在第二段主键区间里写入的行数。
	liveSecondRangeRows = 1000
)

// liveLogChannelIDs 是 TestLiveDataVersionsAcrossPrimaryKeyRanges 写进日志的渠道主键，按日志主键除以 3 的余数取用：
// 前两个各落在渠道名回填一条更新语句的一个分块里，第三个是没有对应渠道的日志行用的主键。
var liveLogChannelIDs = []int{7, logChannelNameStatementChannels + 50, 999999}

// liveLogChannelID 给出主键为 id 的日志行写入时用的渠道主键。
func liveLogChannelID(id int) int {
	return liveLogChannelIDs[id%len(liveLogChannelIDs)]
}

// liveLegacyHeaderLog 报告主键为 id 的日志行是否带着还在 Other JSON 里的三个客户端请求头：每段主键区间的前
// liveSecondRangeRows 行带着，凑满一批。
func liveLegacyHeaderLog(id int) bool {
	return (id-1)%primaryKeyWindow < liveSecondRangeRows
}

// TestLiveDataVersionsAcrossPrimaryKeyRanges 七个数据版本在真实库上处理分布在多个主键区间、多个批次里的数据：
// 日志表的第一段主键区间是满的，第二段区间里另有待处理的行；有名字的渠道多于一条更新语句的渠道个数，渠道名
// 快照由多条语句写入。数据版本的函数经启动路径使用的上下文执行。执行之后待处理的数据全部处理完，再执行一次时
// 写语句没有改动任何一行。用例输出每个数据版本单条语句与单个批次的耗时。
func TestLiveDataVersionsAcrossPrimaryKeyRanges(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	seedLiveDataVersionRows(t)

	mainTimer := newStatementTimer(t, dbstore.DB)
	logTimer := mainTimer
	if dbstore.LOG_DB != dbstore.DB {
		logTimer = newStatementTimer(t, dbstore.LOG_DB)
	}
	mainCtx, logCtx := mainTestContext(), logTestContext()
	versions := []struct {
		name  string
		run   func(dbschema.Context) error
		ctx   dbschema.Context
		timer *statementTimer
	}{
		{"normalize_emails", normalizeEmails, mainCtx, mainTimer},
		{"token_key_prefix", prefixTokenKeys, mainCtx, mainTimer},
		{"remove_chat_playground_data", removeChatPlaygroundData, mainCtx, mainTimer},
		{"remove_multimodal_text_mode", removeMultimodalTextMode, mainCtx, mainTimer},
		{"log_client_headers", migrateLogClientHeaders, logCtx, logTimer},
		{"log_platforms", migrateLogPlatforms, logCtx, logTimer},
		{"log_channel_names", migrateLogChannelNames, logCtx, logTimer},
	}

	// execute 依次执行七个数据版本的函数，输出每个数据版本发出的语句与提交的批次的耗时。
	execute := func() {
		t.Helper()
		for _, version := range versions {
			version.timer.reset()
			timed := &batchTimer{Context: version.ctx}
			if err := version.run(timed); err != nil {
				t.Fatalf("数据版本 %s 执行失败: %v", version.name, err)
			}
			t.Logf("数据版本 %s：%s；%s", version.name, version.timer, timed)
		}
	}
	execute()
	assertLiveDataVersionRowsProcessed(t)

	// 再执行一次：待处理的数据已经全部处理完，写语句没有改动任何一行。
	for _, version := range versions {
		version.timer.reset()
		if err := version.run(version.ctx); err != nil {
			t.Fatalf("再次执行数据版本 %s 失败: %v", version.name, err)
		}
		if got := version.timer.rowsAffected(); got != 0 {
			t.Errorf("再次执行数据版本 %s 时写语句改动了 %d 行, want 0 行", version.name, got)
		}
	}
	assertLiveDataVersionRowsProcessed(t)
}

// seedLiveDataVersionRows 按升级之前的数据形态写入待处理的行，分布在两段主键区间里：第一段从主键 1 到
// primaryKeyWindow，第二段从 liveSecondRangeStart 起、共 liveSecondRangeRows 行。
func seedLiveDataVersionRows(t *testing.T) {
	t.Helper()

	ids := append(idsFrom(1, liveSecondRangeRows), idsFrom(liveSecondRangeStart, liveSecondRangeStart+liveSecondRangeRows-1)...)

	users := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		users = append(users, map[string]any{
			"id": id, "username": fmt.Sprintf("live-user-%05d", id), "password": "placeholder", "display_name": fmt.Sprintf("live-user-%05d", id),
			"email":   fmt.Sprintf("  User%05d@Example.COM  ", id),
			"setting": fmt.Sprintf("{\"sidebar_modules\":[\"chat\"],\"theme\":\"dark%05d\"}", id),
		})
	}
	insertWithIDs(t, dbstore.DB, "users", func(h *dbstore.Handle) error { return insertMapRowsIn(h, "users", users) })

	tokens := make([]tokenstore.Token, 0, len(ids))
	for _, id := range ids {
		tokens = append(tokens, tokenstore.Token{Id: id, UserId: 1, Key: fmt.Sprintf("Legacy%05dKeyWithoutPrefix0123456789AbCdEf", id), Name: "legacy", Status: 1, ExpiredTime: -1})
	}
	insertWithIDs(t, dbstore.DB, "tokens", func(h *dbstore.Handle) error { return h.InsertBatches(&tokens) })

	// 有名字的渠道比一条更新语句的渠道个数多；第二段区间里的渠道没有名字。
	channelIDs := append(idsFrom(1, logChannelNameStatementChannels+50), idsFrom(liveSecondRangeStart, liveSecondRangeStart+99)...)
	channels := make([]channelstore.Channel, 0, len(channelIDs))
	for _, id := range channelIDs {
		name := fmt.Sprintf("live-channel-%05d", id)
		if id >= liveSecondRangeStart {
			name = ""
		}
		channels = append(channels, channelstore.Channel{Id: id, Type: 1, Name: name, OtherSettings: fmt.Sprintf("{\"image_auto_convert_to_url\":true,\"keep\":%d}", id)})
	}
	insertWithIDs(t, dbstore.DB, "channels", func(h *dbstore.Handle) error { return h.InsertBatches(&channels) })

	logIDs := append(idsFrom(1, primaryKeyWindow), idsFrom(liveSecondRangeStart, liveSecondRangeStart+liveSecondRangeRows-1)...)
	logs := make([]logstore.Log, 0, len(logIDs))
	for _, id := range logIDs {
		other := ""
		if liveLegacyHeaderLog(id) {
			other = legacyHeaderOther
		}
		logs = append(logs, logstore.Log{Id: id, UserId: 1, Type: logstore.LogTypeConsume, CreatedAt: 1793160000, ChannelId: liveLogChannelID(id), Other: other})
	}
	insertWithIDs(t, dbstore.LOG_DB, "logs", func(h *dbstore.Handle) error { return h.InsertBatches(&logs) })
	// 快照为 NULL 的日志行同样回填。
	if err := dbstore.LOG_DB.Exec("UPDATE ? SET ? = NULL WHERE ? = ? OR ? = ?", clause.Table{Name: "logs"}, clause.Column{Name: "channel_name"}, clause.Column{Name: "id"}, 2, clause.Column{Name: "id"}, liveSecondRangeStart+1).Error; err != nil {
		t.Fatalf("把两条日志的渠道名快照置为 NULL 失败: %v", err)
	}
}

// insertWithIDs 把带着显式主键的行经 insert 写入 handle 上的 table 表。达梦上主键是自增列，带着显式取值写入之前要在
// 同一个事务里（同一条连接上）打开这张表的 IDENTITY_INSERT，写完关闭；其余数据库直接写入。
func insertWithIDs(t *testing.T, handle *dbstore.Handle, table string, insert func(*dbstore.Handle) error) {
	t.Helper()

	if handle.Kind() != dialect.Dameng {
		if err := insert(handle); err != nil {
			t.Fatalf("写入表 %s 失败: %v", table, err)
		}
		return
	}
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Exec("SET IDENTITY_INSERT ? ON", clause.Table{Name: table}).Error; err != nil {
			return err
		}
		if err := insert(tx); err != nil {
			return err
		}
		return tx.Exec("SET IDENTITY_INSERT ? OFF", clause.Table{Name: table}).Error
	})
	if err != nil {
		t.Fatalf("写入表 %s 失败: %v", table, err)
	}
}

// idsFrom 给出 first 到 last 的全部整数。
func idsFrom(first, last int) []int {
	ids := make([]int, 0, last-first+1)
	for id := first; id <= last; id++ {
		ids = append(ids, id)
	}
	return ids
}

// assertLiveDataVersionRowsProcessed 断言七个数据版本执行之后待处理的数据全部处理完：邮箱是规范形式、令牌 key 带前缀、
// 用户 setting 与渠道 settings 里的旧设置清掉、日志的三个请求头写进专用列、带着请求头的日志都有客户端平台、有
// 对应渠道的日志都有渠道名快照；没有对应渠道的日志行，渠道名快照保持为空。
func assertLiveDataVersionRowsProcessed(t *testing.T) {
	t.Helper()

	// pending 统计 handle 上 model 对应的表里满足条件的行数。
	pending := func(handle *dbstore.Handle, model any, query any, args ...any) int64 {
		t.Helper()
		var n int64
		if err := handle.Model(model).Where(query, args...).Count(&n).Error; err != nil {
			t.Fatalf("统计 %T 里满足 %s 的行失败: %v", model, query, err)
		}
		return n
	}

	var emails []struct {
		Id    int
		Email sql.NullString
	}
	if err := dbstore.DB.Model(&userstore.User{}).Select("?, ?", clause.Column{Name: "id"}, clause.Column{Name: "email"}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&emails).Error; err != nil {
		t.Fatalf("读回邮箱失败: %v", err)
	}
	if len(emails) != 2*liveSecondRangeRows {
		t.Fatalf("用户数 = %d, want %d", len(emails), 2*liveSecondRangeRows)
	}
	for _, row := range emails {
		if !row.Email.Valid || row.Email.String != fmt.Sprintf("user%05d@example.com", row.Id) {
			t.Errorf("用户 %d 的邮箱 = %v, want 规范形式", row.Id, row.Email)
		}
	}
	var tokens []struct {
		Id  int
		Key string
	}
	// key 是保留字列，经 clause.Column 交由主库句柄的方言引用。
	if err := dbstore.DB.Model(&tokenstore.Token{}).Select("?, ?", clause.Column{Name: "id"}, clause.Column{Name: "key"}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&tokens).Error; err != nil {
		t.Fatalf("读回令牌 key 失败: %v", err)
	}
	if len(tokens) != 2*liveSecondRangeRows {
		t.Fatalf("令牌数 = %d, want %d", len(tokens), 2*liveSecondRangeRows)
	}
	for _, row := range tokens {
		if row.Key != "sk-"+fmt.Sprintf("Legacy%05dKeyWithoutPrefix0123456789AbCdEf", row.Id) {
			t.Errorf("令牌 %d 的 key = %q, want 带默认前缀", row.Id, row.Key)
		}
	}
	if n := pending(dbstore.DB, &userstore.User{}, "? LIKE ?", clause.Column{Name: "setting"}, "%sidebar_modules%"); n != 0 {
		t.Errorf("setting 里仍带着 sidebar_modules 的用户 = %d 个, want 0 个", n)
	}
	if n := pending(dbstore.DB, &channelstore.Channel{}, "? LIKE ?", clause.Column{Name: "settings"}, "%\"image_auto_convert_to_url\":%"); n != 0 {
		t.Errorf("settings 里仍带着旧开关的渠道 = %d 个, want 0 个", n)
	}

	logs := dbstore.LOG_DB
	if n := pending(logs, &logstore.Log{}, "? LIKE ?", clause.Column{Name: "other"}, "%x_title%"); n != 0 {
		t.Errorf("Other 里仍带着客户端请求头的日志 = %d 条, want 0 条", n)
	}
	if n := pending(logs, &logstore.Log{}, "? <> '' AND ? = ''", clause.Column{Name: "ua"}, clause.Column{Name: "platform"}); n != 0 {
		t.Errorf("带着客户端请求头而 platform 仍为空的日志 = %d 条, want 0 条", n)
	}
	for _, channelID := range liveLogChannelIDs[:2] {
		if n := pending(logs, &logstore.Log{}, "? = ? AND (? = '' OR ? IS NULL)", clause.Column{Name: "channel_id"}, channelID, clause.Column{Name: "channel_name"}, clause.Column{Name: "channel_name"}); n != 0 {
			t.Errorf("渠道 %d 名下渠道名快照仍为空的日志 = %d 条, want 0 条", channelID, n)
		}
	}
	var deleted int64
	for _, id := range append(idsFrom(1, primaryKeyWindow), idsFrom(liveSecondRangeStart, liveSecondRangeStart+liveSecondRangeRows-1)...) {
		if liveLogChannelID(id) == liveLogChannelIDs[2] {
			deleted++
		}
	}
	if got := pending(logs, &logstore.Log{}, "? = ? AND (? = '' OR ? IS NULL)", clause.Column{Name: "channel_id"}, liveLogChannelIDs[2], clause.Column{Name: "channel_name"}, clause.Column{Name: "channel_name"}); got != deleted {
		t.Errorf("没有对应渠道的日志行里快照为空的 = %d 条, want %d 条", got, deleted)
	}
}
