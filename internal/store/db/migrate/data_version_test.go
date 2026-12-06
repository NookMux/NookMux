package dbmigrate

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件是七个数据版本的函数（接收 dbschema.Context 的核心函数）的用例，用测试里实现的 Context 执行：待处理的
// 行为空时正常返回并且不提交任何批次；待处理的行占一批、占多批时全部处理；一批出错时返回带着出错位置的错误，
// 出错的这一批回滚，排在它前面的批次已经提交。数据版本的函数只经上下文取句柄：用例执行期间 dbstore.DB 与
// dbstore.LOG_DB 指向一个没有任何表的库。

// testContext 是测试里实现的 dbschema.Context：DB 是一个内存 SQLite 句柄，Batch 用句柄的 Transaction 实现，
// MainDB 是数据版本读主库用的句柄。batches 记录 Batch 的调用次数。
type testContext struct {
	handle  *dbstore.Handle
	main    *dbstore.Handle
	batches *atomic.Int64
}

// newTestContext 给出在 handle 上执行数据版本的上下文，main 供数据版本读主库。
func newTestContext(handle, main *dbstore.Handle) *testContext {
	return &testContext{handle: handle, main: main, batches: &atomic.Int64{}}
}

// DB 返回执行语句的句柄。
func (c *testContext) DB() *dbstore.Handle {
	return c.handle
}

// Batch 让 fn 在句柄的一个事务里执行，fn 收到的上下文的 DB 是事务句柄。
func (c *testContext) Batch(fn func(dbschema.Context) error) error {
	c.batches.Add(1)
	return c.handle.Transaction(func(tx *dbstore.Handle) error {
		return fn(&testContext{handle: tx, main: c.main, batches: c.batches})
	})
}

// MainDB 返回数据版本读主库用的句柄。
func (c *testContext) MainDB() *dbstore.Handle {
	return c.main
}

// Kind 返回句柄所连数据库的种类。
func (c *testContext) Kind() dialect.Kind {
	return c.handle.Kind()
}

// openMemoryHandle 打开一个内存 SQLite 库，按 models 建表，测试结束后关闭。
func openMemoryHandle(t *testing.T, models ...any) *dbstore.Handle {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开内存 SQLite 库失败: %v", err)
	}
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return handle
}

// pointGlobalsAwayFromData 让 dbstore.DB 与 dbstore.LOG_DB 在测试期间指向一个没有任何表的库：数据版本的函数
// 只经上下文取句柄，用到全局句柄时语句会报表不存在。测试结束后复原。
func pointGlobalsAwayFromData(t *testing.T) {
	t.Helper()

	empty := openMemoryHandle(t)
	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	dbstore.DB, dbstore.LOG_DB = empty, empty
	t.Cleanup(func() { dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB })
}

// mainTestContext 给出在主库句柄上执行主库轨道的数据版本的上下文：数据版本读主库也用主库句柄。
func mainTestContext() *testContext {
	return newTestContext(dbstore.DB, dbstore.DB)
}

// logTestContext 给出在日志库句柄上执行日志库轨道的数据版本的上下文：数据版本读主库用主库句柄。
func logTestContext() *testContext {
	return newTestContext(dbstore.LOG_DB, dbstore.DB)
}

// requireBatches 断言 ctx 上 Batch 一共被调用了 want 次。
func requireBatches(t *testing.T, ctx *testContext, want int64) {
	t.Helper()

	if got := ctx.batches.Load(); got != want {
		t.Errorf("Batch 的调用次数 = %d, want %d", got, want)
	}
}

// failNthUpdateOfTable 让 handle 上对 table 的第 nth 条更新语句（从 1 计）以 errFaultInjected 失败，返回解除
// 注入的函数。
func failNthUpdateOfTable(t *testing.T, handle *dbstore.Handle, table string, nth int64) (stop func()) {
	t.Helper()

	var seen atomic.Int64
	updates := handle.Callback().Update()
	return injectFault(t, callbackSlot{add: updates.Before("gorm:update").Register, remove: updates.Remove}, func(tx *gorm.DB) bool {
		if tx.Statement.Table != table {
			return false
		}
		return seen.Add(1) == nth
	})
}

// failRowQueries 让 handle 上经 Row 执行的读取语句以 errFaultInjected 失败，返回解除注入的函数。
func failRowQueries(t *testing.T, handle *dbstore.Handle) (stop func()) {
	t.Helper()

	rows := handle.Callback().Row()
	return injectFault(t, callbackSlot{add: rows.Before("gorm:row").Register, remove: rows.Remove}, func(*gorm.DB) bool {
		return true
	})
}

// columnOfTable 读回 table 里 column 这一列的全部取值，按 columnFrom 列排序。
func columnOfTable(t *testing.T, handle *dbstore.Handle, table, column, orderColumn string) []string {
	t.Helper()

	var values []string
	if err := handle.Table(table).Order(clause.OrderByColumn{Column: clause.Column{Name: orderColumn}}).Pluck(column, &values).Error; err != nil {
		t.Fatalf("读回表 %s 的 %s 失败: %v", table, column, err)
	}
	return values
}

// legacyHeaderOther 是早期日志存放在 Other JSON 里的三个客户端请求头。
const legacyHeaderOther = `{"ua":"claude-cli/2.1.0 (external, cli)","x_title":"LegacyTitle","http_referer":"https://legacy.test/refer","model_ratio":1.5}`

// openLogContext 建出只有 logs 表的日志库句柄与在它上面执行数据版本的上下文，sameDatabase 为 true 时主库就是
// 这个库，否则 main 是另一个库。
func openLogContext(t *testing.T, sameDatabase bool, mainModels ...any) (*testContext, *dbstore.Handle) {
	t.Helper()

	logs := openMemoryHandle(t, &logstore.Log{})
	var main *dbstore.Handle
	if sameDatabase {
		if err := logs.AutoMigrate(mainModels...); err != nil {
			t.Fatalf("在日志库上建主库的表失败: %v", err)
		}
		main = logs
	} else if len(mainModels) > 0 {
		main = openMemoryHandle(t, mainModels...)
	} else {
		main = openMemoryHandle(t)
	}
	return newTestContext(logs, main), main
}

// insertLogs 在 handle 上写入 count 条历史日志，主键从 firstID 起连续。
func insertLogs(t *testing.T, handle *dbstore.Handle, firstID, count int, row func(id int) logstore.Log) {
	t.Helper()

	rows := make([]logstore.Log, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, row(firstID+i))
	}
	if err := handle.InsertBatches(&rows); err != nil {
		t.Fatalf("写入日志失败: %v", err)
	}
}

// insertMapRows 以 map 行把 rows 写到 handle 上的 table 表里，每 200 行一条插入语句，整批写在一个事务里。
func insertMapRows(t *testing.T, handle *dbstore.Handle, table string, rows []map[string]any) {
	t.Helper()

	if err := insertMapRowsIn(handle, table, rows); err != nil {
		t.Fatalf("写入表 %s 的 %d 行失败: %v", table, len(rows), err)
	}
}

// insertMapRowsIn 以 map 行把 rows 写到 handle 上的 table 表里，每 200 行一条插入语句，整批写在一个事务里。
func insertMapRowsIn(handle *dbstore.Handle, table string, rows []map[string]any) error {
	if len(rows) == 0 {
		return nil
	}
	return handle.Transaction(func(tx *dbstore.Handle) error {
		for start := 0; start < len(rows); start += 200 {
			chunk := rows[start:min(start+200, len(rows))]
			if err := tx.Table(table).Create(&chunk).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// requireNoError 断言 err 为空。
func requireNoError(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("数据版本的函数返回错误: %v", err)
	}
}

// requireFaultContext 断言 err 带着注入的数据库错误，错误信息里含有 wants 里的每一段。
func requireFaultContext(t *testing.T, err error, wants ...string) {
	t.Helper()

	if !errors.Is(err, errFaultInjected) {
		t.Fatalf("数据版本的函数返回 %v, want 包装注入错误的错误", err)
	}
	requireErrorContains(t, err, wants...)
}

// TestDataVersionScansPrimaryKeyRanges forEachIDRange 按至多 10000 个主键的区间遍历一张表：表里没有行时不调用
// 函数；行分布在相距很远的主键上时，每个区间都不超过宽度，下一段从下一段有行的主键开始，中间没有行的主键不成段，
// 最后一个区间截止在最大主键；区间函数出错即停止；读取主键范围、读取下一段的起点出错时返回写明表名的错误。
func TestDataVersionScansPrimaryKeyRanges(t *testing.T) {
	t.Run("空表", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		calls := 0
		requireNoError(t, forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			calls++
			return nil
		}))
		if calls != 0 {
			t.Errorf("空表上区间函数被调用了 %d 次, want 0", calls)
		}
	})

	t.Run("跨多个区间", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		// 两行相距 15000 个主键：第一段至多 10000 个主键，到主键 10004 为止；第二段从下一行所在的主键 15005 开始，
		// 截止在最大主键。
		insertLogs(t, ctx.DB(), 5, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		insertLogs(t, ctx.DB(), 15005, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		var ranges [][2]int
		requireNoError(t, forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			ranges = append(ranges, [2]int{low, high})
			return nil
		}))
		want := [][2]int{{4, primaryKeyWindow + 4}, {15004, 15005}}
		if !slices.Equal(ranges, want) {
			t.Errorf("主键区间 = %v, want %v", ranges, want)
		}
	})

	t.Run("中间没有行的主键不成段", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		// 两行相距 10 个区间：只遍历两行各自所在的两个区间。
		far := 10*primaryKeyWindow + 5
		insertLogs(t, ctx.DB(), 5, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		insertLogs(t, ctx.DB(), far, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		var ranges [][2]int
		requireNoError(t, forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			ranges = append(ranges, [2]int{low, high})
			return nil
		}))
		want := [][2]int{{4, primaryKeyWindow + 4}, {far - 1, far}}
		if !slices.Equal(ranges, want) {
			t.Errorf("主键区间 = %v, want %v", ranges, want)
		}
	})

	t.Run("读取下一段的起点出错时返回带表名的错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 5, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		insertLogs(t, ctx.DB(), 15005, 1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		calls := 0
		err := forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			calls++
			// 第一段处理完之后，读取下一段起点的语句失败。
			failRowQueries(t, ctx.DB())
			return nil
		})
		if calls != 1 {
			t.Errorf("区间函数被调用了 %d 次, want 1", calls)
		}
		requireFaultContext(t, err, "读取表 logs 里主键大于 10004 的最小主键失败")
	})

	t.Run("区间函数出错即停止", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, 2*primaryKeyWindow+1, func(id int) logstore.Log { return logstore.Log{Id: id} })
		injected := errors.New("注入的区间处理失败")
		calls := 0
		err := forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			calls++
			if calls == 2 {
				return injected
			}
			return nil
		})
		if !errors.Is(err, injected) || calls != 2 {
			t.Errorf("第二个区间出错时返回 %v（调用了 %d 个区间）, want 停在第二个区间", err, calls)
		}
	})

	t.Run("读取主键范围出错时返回带表名的错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		stop := failRowQueries(t, ctx.DB())

		err := forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			t.Errorf("主键范围没有读出时调用了区间函数 (%d, %d]", low, high)
			return nil
		})

		requireFaultContext(t, err, "读取表 logs 的最小与最大主键失败")
		requireBatches(t, ctx, 0)
		stop()
	})
}

// TestNormalizeEmailsDataVersion 数据版本 normalize_emails：待归一的邮箱为空、占一批、占多批时都正常完成；
// 后一批写回出错时返回带着位置的错误，前一批已经提交。
func TestNormalizeEmailsDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	openUsers := func(t *testing.T, emails ...string) *testContext {
		t.Helper()
		handle := openMemoryHandle(t, &userstore.User{})
		rows := make([]map[string]any, 0, len(emails))
		for i, email := range emails {
			rows = append(rows, map[string]any{"username": fmt.Sprintf("user-%04d", i), "password": "placeholder", "email": email})
		}
		insertMapRows(t, handle, "users", rows)
		return newTestContext(handle, handle)
	}
	mixedCase := func(count int) []string {
		emails := make([]string, 0, count)
		for i := 0; i < count; i++ {
			emails = append(emails, fmt.Sprintf("User%04d@Example.com", i))
		}
		return emails
	}
	normalized := func(count int) []string {
		emails := make([]string, 0, count)
		for i := 0; i < count; i++ {
			emails = append(emails, fmt.Sprintf("user%04d@example.com", i))
		}
		return emails
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx := openUsers(t)
		requireNoError(t, normalizeEmails(ctx))
		requireBatches(t, ctx, 0)
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx := openUsers(t, "Foo@Example.com", "  Bar@Example.COM  ", "plain@example.com", "")
		requireNoError(t, normalizeEmails(ctx))
		if got, want := columnOfTable(t, ctx.DB(), "users", "email", "id"), []string{"foo@example.com", "bar@example.com", "plain@example.com", ""}; !slices.Equal(got, want) {
			t.Errorf("归一之后的邮箱 = %q, want %q", got, want)
		}
		requireBatches(t, ctx, 1)
	})

	t.Run("分多批", func(t *testing.T) {
		emails := mixedCase(emailNormalizeBatchSize + 3)
		ctx := openUsers(t, emails...)
		requireNoError(t, normalizeEmails(ctx))
		if got, want := columnOfTable(t, ctx.DB(), "users", "email", "id"), normalized(len(emails)); !slices.Equal(got, want) {
			t.Errorf("两批的邮箱没有全部归一：%d 个邮箱里 %d 个不是规范形式", len(got), countNotIn(got, want))
		}
		requireBatches(t, ctx, 2)
		// 重跑：规范形式再归一不变，不提交任何批次。
		requireNoError(t, normalizeEmails(ctx))
		requireBatches(t, ctx, 2)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		emails := mixedCase(emailNormalizeBatchSize + 3)
		ctx := openUsers(t, emails...)
		// 第二批的第三条更新出错：这一批里排在它前面的两条已经执行，都要随批次回滚。
		stop := failNthUpdateOfTable(t, ctx.DB(), "users", emailNormalizeBatchSize+3)

		err := normalizeEmails(ctx)

		requireFaultContext(t, err, "email normalization backfill failed")
		got := columnOfTable(t, ctx.DB(), "users", "email", "id")
		if !slices.Equal(got[:emailNormalizeBatchSize], normalized(emailNormalizeBatchSize)) {
			t.Error("后一批出错时，前一批已经提交的邮箱应当保持归一后的形式")
		}
		if !slices.Equal(got[emailNormalizeBatchSize:], emails[emailNormalizeBatchSize:]) {
			t.Errorf("出错的这一批应当整体回滚，邮箱 = %q, want 原样 %q", got[emailNormalizeBatchSize:], emails[emailNormalizeBatchSize:])
		}
		requireBatches(t, ctx, 2)

		// 解除故障之后从头执行，只处理还没归一的行。
		stop()
		requireNoError(t, normalizeEmails(ctx))
		if got, want := columnOfTable(t, ctx.DB(), "users", "email", "id"), normalized(len(emails)); !slices.Equal(got, want) {
			t.Error("解除故障之后重跑，邮箱没有全部归一")
		}
		requireBatches(t, ctx, 3)
	})
}

// countNotIn 返回 got 里不在 want 中的元素个数。
func countNotIn(got, want []string) int {
	count := 0
	for _, g := range got {
		if !slices.Contains(want, g) {
			count++
		}
	}
	return count
}

// TestPrefixTokenKeysDataVersion 数据版本 token_key_prefix：不带前缀的 key 补上 sk-，已带前缀的不动；待处理的行
// 为空、占一批、占多批时都正常完成；后一批更新出错时返回带着出错令牌主键的错误，前一批已经提交。
func TestPrefixTokenKeysDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	legacyKey := func(i int) string { return fmt.Sprintf("Legacy%04dKeyWithoutPrefix0123456789AbCdEf", i) }
	openTokens := func(t *testing.T, keys ...string) *testContext {
		t.Helper()
		handle := openMemoryHandle(t, &tokenstore.Token{})
		rows := make([]tokenstore.Token, 0, len(keys))
		for _, key := range keys {
			rows = append(rows, tokenstore.Token{UserId: 1, Key: key, Name: "t", Status: 1, ExpiredTime: -1})
		}
		if len(rows) > 0 {
			if err := handle.InsertBatches(&rows); err != nil {
				t.Fatalf("写入令牌失败: %v", err)
			}
		}
		return newTestContext(handle, handle)
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx := openTokens(t, "sk-"+legacyKey(0))
		requireNoError(t, prefixTokenKeys(ctx))
		requireBatches(t, ctx, 0)
		if got := tokenKeys(t, ctx); !slices.Equal(got, []string{"sk-" + legacyKey(0)}) {
			t.Errorf("已带前缀的 key 被改成了 %q", got)
		}
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx := openTokens(t, legacyKey(1), "sk-"+legacyKey(2), legacyKey(3))
		requireNoError(t, prefixTokenKeys(ctx))
		if got, want := tokenKeys(t, ctx), []string{"sk-" + legacyKey(1), "sk-" + legacyKey(2), "sk-" + legacyKey(3)}; !slices.Equal(got, want) {
			t.Errorf("补前缀之后的 key = %q, want %q", got, want)
		}
		requireBatches(t, ctx, 1)
	})

	t.Run("分多批", func(t *testing.T) {
		keys := make([]string, 0, tokenKeyPrefixBatchSize+3)
		for i := 0; i < tokenKeyPrefixBatchSize+3; i++ {
			keys = append(keys, legacyKey(i))
		}
		ctx := openTokens(t, keys...)
		requireNoError(t, prefixTokenKeys(ctx))
		if got := tokenKeys(t, ctx); len(got) != len(keys) {
			t.Fatalf("令牌数 = %d, want %d", len(got), len(keys))
		} else {
			for i, key := range got {
				if key != "sk-"+keys[i] {
					t.Errorf("第 %d 把令牌的 key = %q, want %q", i+1, key, "sk-"+keys[i])
					break
				}
			}
		}
		requireBatches(t, ctx, 2)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		keys := make([]string, 0, tokenKeyPrefixBatchSize+3)
		for i := 0; i < tokenKeyPrefixBatchSize+3; i++ {
			keys = append(keys, legacyKey(i))
		}
		ctx := openTokens(t, keys...)
		// 第二批的第三条更新出错：这一批里排在它前面的两条已经执行，都要随批次回滚。
		stop := failNthUpdateOfTable(t, ctx.DB(), "tokens", tokenKeyPrefixBatchSize+3)

		err := prefixTokenKeys(ctx)

		requireFaultContext(t, err, "migrateTokenKeyPrefixes: update id="+fmt.Sprint(tokenKeyPrefixBatchSize+3))
		got := tokenKeys(t, ctx)
		if !slices.Equal(got[:tokenKeyPrefixBatchSize], prefixed(keys[:tokenKeyPrefixBatchSize])) {
			t.Error("后一批出错时，前一批已经提交的 key 应当保持补上前缀")
		}
		if !slices.Equal(got[tokenKeyPrefixBatchSize:], keys[tokenKeyPrefixBatchSize:]) {
			t.Error("出错的这一批应当整体回滚，key 保持原样")
		}
		requireBatches(t, ctx, 2)

		stop()
		requireNoError(t, prefixTokenKeys(ctx))
		if got := tokenKeys(t, ctx); !slices.Equal(got, prefixed(keys)) {
			t.Error("解除故障之后重跑，key 没有全部补上前缀")
		}
		requireBatches(t, ctx, 3)
	})
}

// tokenKeys 读回 ctx 的句柄所连库里全部令牌的 key，按主键排序。
func tokenKeys(t *testing.T, ctx *testContext) []string {
	t.Helper()

	var rows []tokenstore.Token
	if err := ctx.DB().Model(&tokenstore.Token{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读回令牌失败: %v", err)
	}
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys
}

// optionRowsOf 读回 handle 所连库里 options 表的全部行。
func optionRowsOf(t *testing.T, handle *dbstore.Handle) map[string]string {
	t.Helper()

	var rows []optionstore.Option
	if err := handle.Model(&optionstore.Option{}).Order("key").Find(&rows).Error; err != nil {
		t.Fatalf("读回 options 表失败: %v", err)
	}
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	return values
}

// prefixed 给出 keys 里每个 key 补上默认前缀之后的取值。
func prefixed(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, "sk-"+key)
	}
	return out
}

// TestMigrateLogClientHeadersDataVersion 数据版本 log_client_headers：Other JSON 里的三个客户端请求头写入专用
// 列并从 Other 里移除；待处理的行占一批、占多批时全部处理；后一批更新出错时返回带着出错日志主键的错误，
// 前一批已经提交。
func TestMigrateLogClientHeadersDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	legacyLog := func(id int) logstore.Log {
		return logstore.Log{Id: id, UserId: 1, Type: logstore.LogTypeConsume, Other: legacyHeaderOther}
	}
	headersOf := func(t *testing.T, ctx *testContext) (ua, others []string) {
		t.Helper()
		var rows []struct {
			Ua    string `gorm:"column:ua"`
			Other string `gorm:"column:other"`
		}
		if err := ctx.DB().Model(&logstore.Log{}).Select("?, ?", clause.Column{Name: "ua"}, clause.Column{Name: "other"}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&rows).Error; err != nil {
			t.Fatalf("读回日志失败: %v", err)
		}
		for _, row := range rows {
			ua, others = append(ua, row.Ua), append(others, row.Other)
		}
		return ua, others
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		requireNoError(t, migrateLogClientHeaders(ctx))
		requireBatches(t, ctx, 0)
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, 2, legacyLog)
		requireNoError(t, migrateLogClientHeaders(ctx))
		ua, others := headersOf(t, ctx)
		if want := []string{"claude-cli/2.1.0 (external, cli)", "claude-cli/2.1.0 (external, cli)"}; !slices.Equal(ua, want) {
			t.Errorf("回填之后的 ua = %q, want %q", ua, want)
		}
		if want := []string{`{"model_ratio":1.5}`, `{"model_ratio":1.5}`}; !slices.Equal(others, want) {
			t.Errorf("回填之后的 Other JSON = %q, want %q", others, want)
		}
		requireBatches(t, ctx, 1)
		// 重跑：三个请求头已经不在 Other 里，不提交任何批次。
		requireNoError(t, migrateLogClientHeaders(ctx))
		requireBatches(t, ctx, 1)
	})

	t.Run("分多批", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, logBackfillBatchSize+3, legacyLog)
		requireNoError(t, migrateLogClientHeaders(ctx))
		ua, _ := headersOf(t, ctx)
		if got := countNotIn(ua, []string{"claude-cli/2.1.0 (external, cli)"}); got != 0 {
			t.Errorf("两批的日志里有 %d 条没有回填 ua", got)
		}
		requireBatches(t, ctx, 2)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, logBackfillBatchSize+3, legacyLog)
		// 第二批的第三条更新出错：这一批里排在它前面的两条已经执行，都要随批次回滚。
		stop := failNthUpdateOfTable(t, ctx.DB(), "logs", logBackfillBatchSize+3)

		err := migrateLogClientHeaders(ctx)

		requireFaultContext(t, err, "backfillLogClientHeaderColumns", "update id="+fmt.Sprint(logBackfillBatchSize+3))
		ua, _ := headersOf(t, ctx)
		if got := countNotIn(ua[:logBackfillBatchSize], []string{"claude-cli/2.1.0 (external, cli)"}); got != 0 {
			t.Error("后一批出错时，前一批已经提交的日志应当保持回填后的状态")
		}
		if got := countNotIn(ua[logBackfillBatchSize:], []string{""}); got != 0 {
			t.Error("出错的这一批应当整体回滚，日志的 ua 保持为空")
		}
		requireBatches(t, ctx, 2)

		stop()
		requireNoError(t, migrateLogClientHeaders(ctx))
		ua, _ = headersOf(t, ctx)
		if got := countNotIn(ua, []string{"claude-cli/2.1.0 (external, cli)"}); got != 0 {
			t.Error("解除故障之后重跑，日志没有全部回填")
		}
		requireBatches(t, ctx, 3)
	})
}

// TestMigrateLogPlatformsDataVersion 数据版本 log_platforms：按三个请求头识别客户端平台，只处理 platform 为空的
// 行；待处理的行占一批、占多批时全部处理；后一批更新出错时返回带着出错平台名的错误，前一批已经提交。
func TestMigrateLogPlatformsDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	platformLog := func(id int) logstore.Log {
		return logstore.Log{Id: id, UserId: 1, Type: logstore.LogTypeConsume, Ua: "claude-cli/2.1.0 (external, cli)", XTitle: "-", HttpReferer: "-"}
	}
	platforms := func(t *testing.T, ctx *testContext) []string {
		t.Helper()
		return columnOfTable(t, ctx.DB(), "logs", "platform", "id")
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		requireNoError(t, migrateLogPlatforms(ctx))
		requireBatches(t, ctx, 0)
		// 已有平台的行与识别不出平台的行都不处理。
		insertLogs(t, ctx.DB(), 1, 2, func(id int) logstore.Log {
			row := platformLog(id)
			if id == 1 {
				row.Platform = "opencode"
			} else {
				row.Ua = "-"
			}
			return row
		})
		requireNoError(t, migrateLogPlatforms(ctx))
		if got := platforms(t, ctx); !slices.Equal(got, []string{"opencode", ""}) {
			t.Errorf("平台 = %q, want [opencode ]", got)
		}
		requireBatches(t, ctx, 0)
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, 3, platformLog)
		requireNoError(t, migrateLogPlatforms(ctx))
		if got := platforms(t, ctx); !slices.Equal(got, []string{"claude-code", "claude-code", "claude-code"}) {
			t.Errorf("回填之后的 platform = %q, want 三条都是 claude-code", got)
		}
		requireBatches(t, ctx, 1)
	})

	t.Run("分多批", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		insertLogs(t, ctx.DB(), 1, logBackfillBatchSize+3, platformLog)
		requireNoError(t, migrateLogPlatforms(ctx))
		if got := platforms(t, ctx); countNotIn(got, []string{"claude-code"}) != 0 {
			t.Errorf("两批的日志里有 %d 条没有识别出平台", countNotIn(got, []string{"claude-code"}))
		}
		requireBatches(t, ctx, 2)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, true)
		// 第二批有 600 行：同批识别结果属于同一个平台，按 500 个主键一块整组更新，这一批发出两条更新语句。
		insertLogs(t, ctx.DB(), 1, logBackfillBatchSize+600, platformLog)
		// 第二批的第二条更新出错：这一批的第一条更新已经执行，要随批次回滚。
		stop := failNthUpdateOfTable(t, ctx.DB(), "logs", 4)

		err := migrateLogPlatforms(ctx)

		requireFaultContext(t, err, "backfillLogPlatforms", "update platform=claude-code")
		got := platforms(t, ctx)
		if n := countNotIn(got[:logBackfillBatchSize], []string{"claude-code"}); n != 0 {
			t.Errorf("后一批出错时，前一批已经提交的日志应当保持已识别的平台，%d 条不是", n)
		}
		if n := countNotIn(got[logBackfillBatchSize:], []string{""}); n != 0 {
			t.Errorf("出错的这一批应当整体回滚，platform 保持为空，%d 条不是", n)
		}
		requireBatches(t, ctx, 2)

		stop()
		requireNoError(t, migrateLogPlatforms(ctx))
		if n := countNotIn(platforms(t, ctx), []string{"claude-code"}); n != 0 {
			t.Error("解除故障之后重跑，日志没有全部识别出平台")
		}
		requireBatches(t, ctx, 3)
	})
}

// TestMigrateLogChannelNamesDataVersion 数据版本 log_channel_names：渠道清单经 MainDB 读主库，渠道名写入该渠道名下
// 快照为空串或 NULL 的日志行；已有的快照、已删除渠道的日志、渠道名为空的渠道对应的日志保持不动。更新按日志表的
// 主键区间进行，每个区间一个批次；后一个区间出错时返回带上下文的错误，前一个区间已经提交。
func TestMigrateLogChannelNamesDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	seedChannels := func(t *testing.T, main *dbstore.Handle) {
		t.Helper()
		channels := []channelstore.Channel{
			{Id: 7, Name: "主渠道"},
			{Id: 8, Name: ""},
			{Id: 300, Name: "备用渠道"},
		}
		if err := main.Create(&channels).Error; err != nil {
			t.Fatalf("写入渠道失败: %v", err)
		}
	}
	channelNames := func(t *testing.T, ctx *testContext) map[int]string {
		t.Helper()
		var rows []struct {
			Id          int    `gorm:"column:id"`
			ChannelId   int    `gorm:"column:channel_id"`
			ChannelName string `gorm:"column:channel_name"`
		}
		if err := ctx.DB().Model(&logstore.Log{}).Select("?, ?, ?", clause.Column{Name: "id"}, clause.Column{Name: "channel_id"}, clause.Column{Name: "channel_name"}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&rows).Error; err != nil {
			t.Fatalf("读回日志失败: %v", err)
		}
		names := make(map[int]string, len(rows))
		for _, row := range rows {
			names[row.Id] = row.ChannelName
		}
		return names
	}
	logOf := func(id, channelID int, name string) logstore.Log {
		return logstore.Log{Id: id, UserId: 1, Type: logstore.LogTypeConsume, ChannelId: channelID, ChannelName: name}
	}

	for _, tc := range []struct {
		name         string
		sameDatabase bool
	}{
		{"日志库与主库同库", true},
		{"日志库独立于主库", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, main := openLogContext(t, tc.sameDatabase, &channelstore.Channel{})
			seedChannels(t, main)
			// 日志分布在两个主键区间里：快照为空的、快照为 NULL 的行要回填，已有快照的行、渠道已删除的行、
			// 渠道名为空的渠道的行保持不动。
			insertLogs(t, ctx.DB(), 1, 5, func(id int) logstore.Log {
				switch id {
				case 1:
					return logOf(id, 7, "")
				case 2:
					return logOf(id, 7, "已有快照")
				case 3:
					return logOf(id, 999, "")
				case 4:
					return logOf(id, 8, "")
				default:
					return logOf(id, 300, "")
				}
			})
			insertLogs(t, ctx.DB(), primaryKeyWindow+5, 2, func(id int) logstore.Log { return logOf(id, 7, "") })
			if err := ctx.DB().Exec("UPDATE ? SET ? = NULL WHERE ? = ?", clause.Table{Name: "logs"}, clause.Column{Name: "channel_name"}, clause.Column{Name: "id"}, primaryKeyWindow+6).Error; err != nil {
				t.Fatalf("把快照置为 NULL 失败: %v", err)
			}

			requireNoError(t, migrateLogChannelNames(ctx))

			want := map[int]string{1: "主渠道", 2: "已有快照", 3: "", 4: "", 5: "备用渠道", primaryKeyWindow + 5: "主渠道", primaryKeyWindow + 6: "主渠道"}
			if got := channelNames(t, ctx); !maps.Equal(got, want) {
				t.Errorf("回填之后的渠道名快照 = %v, want %v", got, want)
			}
			// 日志落在两个主键区间里，每个区间提交一个批次。
			requireBatches(t, ctx, 2)
			// 重跑：快照已经写入，不再改动任何行。
			requireNoError(t, migrateLogChannelNames(ctx))
			if got := channelNames(t, ctx); !maps.Equal(got, want) {
				t.Errorf("重跑之后渠道名快照 = %v, want %v", got, want)
			}
		})
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx, main := openLogContext(t, true, &channelstore.Channel{})
		seedChannels(t, main)
		requireNoError(t, migrateLogChannelNames(ctx))
		requireBatches(t, ctx, 0)

		empty, emptyMain := openLogContext(t, true, &channelstore.Channel{})
		if err := emptyMain.Create(&channelstore.Channel{Id: 9, Name: ""}).Error; err != nil {
			t.Fatalf("写入渠道失败: %v", err)
		}
		requireNoError(t, migrateLogChannelNames(empty))
		requireBatches(t, empty, 0)
	})

	t.Run("没有主库句柄时返回错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, false)
		err := migrateLogChannelNames(&testContext{handle: ctx.DB(), main: nil, batches: ctx.batches})
		requireErrorContains(t, err, "backfillLogChannelNames: main database is not connected")
		requireBatches(t, ctx, 0)
	})

	t.Run("读渠道清单出错时返回带上下文的错误", func(t *testing.T) {
		ctx, _ := openLogContext(t, false)
		injected := errors.New("注入的读渠道清单失败")
		stop := failQueriesOfTable(t, ctx.MainDB().DB, "channels", injected)

		err := migrateLogChannelNames(ctx)

		if !errors.Is(err, injected) || !strings.Contains(err.Error(), "backfillLogChannelNames: query channels failed") {
			t.Errorf("读渠道清单失败时返回 %v, want 带着出错位置的错误", err)
		}
		requireBatches(t, ctx, 0)
		stop()
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		ctx, main := openLogContext(t, true, &channelstore.Channel{})
		seedChannels(t, main)
		insertLogs(t, ctx.DB(), 1, 3, func(id int) logstore.Log { return logOf(id, 7, "") })
		insertLogs(t, ctx.DB(), primaryKeyWindow+5, 2, func(id int) logstore.Log { return logOf(id, 7, "") })
		// 每个区间一条更新语句：第二条语句属于后一个区间所在的批次。
		stop := failNthUpdateOfTable(t, ctx.DB(), "logs", 2)

		err := migrateLogChannelNames(ctx)

		requireFaultContext(t, err, "backfillLogChannelNames: update")
		if got, want := channelNames(t, ctx), map[int]string{1: "主渠道", 2: "主渠道", 3: "主渠道", primaryKeyWindow + 5: "", primaryKeyWindow + 6: ""}; !maps.Equal(got, want) {
			t.Errorf("后一个区间出错时快照 = %v, want %v", got, want)
		}

		stop()
		requireNoError(t, migrateLogChannelNames(ctx))
		for id, name := range channelNames(t, ctx) {
			if name != "主渠道" {
				t.Errorf("解除故障之后重跑，日志 %d 的快照 = %q, want 主渠道", id, name)
			}
		}
	})
}

// TestRemoveChatPlaygroundDataVersion 数据版本 remove_chat_playground_data：聊天广场的三个配置行逐个经一个批次
// 删除，用户 setting 里的 sidebar_modules 按批清掉；待处理的用户占一批、占多批时全部处理；后一批更新出错时
// 返回带上下文的错误，前一批已经提交。
func TestRemoveChatPlaygroundDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	withSidebar := func(i int) string { return fmt.Sprintf(`{"sidebar_modules":["chat"],"theme":"dark%d"}`, i) }
	withoutSidebar := func(i int) string { return fmt.Sprintf(`{"theme":"dark%d"}`, i) }
	openContext := func(t *testing.T, settings ...string) *testContext {
		t.Helper()
		handle := openMemoryHandle(t, &userstore.User{}, &optionstore.Option{})
		rows := make([]map[string]any, 0, len(settings))
		for i, setting := range settings {
			rows = append(rows, map[string]any{"username": fmt.Sprintf("user-%04d", i), "password": "placeholder", "setting": setting})
		}
		insertMapRows(t, handle, "users", rows)
		return newTestContext(handle, handle)
	}
	settings := func(t *testing.T, ctx *testContext) []string {
		t.Helper()
		return columnOfTable(t, ctx.DB(), "users", "setting", "id")
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx := openContext(t, withoutSidebar(0), "{}")
		requireNoError(t, removeChatPlaygroundData(ctx))
		if got := settings(t, ctx); !slices.Equal(got, []string{withoutSidebar(0), "{}"}) {
			t.Errorf("没有 sidebar_modules 的 setting 被改成了 %q", got)
		}
		// 配置行不在时三个删除各提交一个批次，没有用户要更新。
		requireBatches(t, ctx, 3)
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx := openContext(t, withSidebar(0), withoutSidebar(1), withSidebar(2))
		createOptionRows(t, ctx.DB().DB, "Chats", "ChatLink", "ChatLink2", "Notice")
		requireNoError(t, removeChatPlaygroundData(ctx))
		if got, want := settings(t, ctx), []string{`{"theme":"dark0"}`, withoutSidebar(1), `{"theme":"dark2"}`}; !slices.Equal(got, want) {
			t.Errorf("清理之后的 setting = %q, want %q", got, want)
		}
		if got, want := optionRowsOf(t, ctx.DB()), map[string]string{"Notice": "value:Notice"}; !maps.Equal(got, want) {
			t.Errorf("清理之后的配置行 = %v, want %v", got, want)
		}
		requireBatches(t, ctx, 4)
	})

	t.Run("分多批", func(t *testing.T) {
		values := make([]string, 0, rowCleanupBatchSize+3)
		for i := 0; i < rowCleanupBatchSize+3; i++ {
			values = append(values, withSidebar(i))
		}
		ctx := openContext(t, values...)
		requireNoError(t, removeChatPlaygroundData(ctx))
		if n := countWithSubstring(settings(t, ctx), "sidebar_modules"); n != 0 {
			t.Errorf("两批的用户里有 %d 个的 setting 仍带着 sidebar_modules", n)
		}
		requireBatches(t, ctx, 5)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		values := make([]string, 0, rowCleanupBatchSize+3)
		for i := 0; i < rowCleanupBatchSize+3; i++ {
			values = append(values, withSidebar(i))
		}
		ctx := openContext(t, values...)
		stop := failNthUpdateOfTable(t, ctx.DB(), "users", rowCleanupBatchSize+1)

		err := removeChatPlaygroundData(ctx)

		requireFaultContext(t, err, fmt.Sprintf("chat playground cleanup: update user %d setting failed", rowCleanupBatchSize+1))
		got := settings(t, ctx)
		if n := countWithSubstring(got[:rowCleanupBatchSize], "sidebar_modules"); n != 0 {
			t.Errorf("后一批出错时，前一批已经提交的 %d 个用户里仍有 %d 个带着 sidebar_modules", rowCleanupBatchSize, n)
		}
		if n := 3 - countWithSubstring(got[rowCleanupBatchSize:], "sidebar_modules"); n != 0 {
			t.Errorf("出错的这一批应当整体回滚，%d 个用户的 setting 被改动了", n)
		}
		requireBatches(t, ctx, 5)

		stop()
		requireNoError(t, removeChatPlaygroundData(ctx))
		if n := countWithSubstring(settings(t, ctx), "sidebar_modules"); n != 0 {
			t.Error("解除故障之后重跑，仍有用户的 setting 带着 sidebar_modules")
		}
		// 重跑时三个配置行的删除各提交一个批次，剩下的一批用户再提交一个批次。
		requireBatches(t, ctx, 9)
	})

	t.Run("读取用户出错时返回带位置的错误", func(t *testing.T) {
		ctx := openContext(t, withSidebar(0), withoutSidebar(1))
		stop := failQueriesOfTable(t, ctx.DB().DB, "users", errFaultInjected)

		err := removeChatPlaygroundData(ctx)

		// 两个用户的主键是 1 与 2，第一个区间截止在最大主键。
		requireFaultContext(t, err, "chat playground cleanup: query users with id in (0, 2] failed")
		stop()
		if got := settings(t, ctx); !slices.Equal(got, []string{withSidebar(0), withoutSidebar(1)}) {
			t.Errorf("读取失败时用户的 setting 被改成了 %q", got)
		}
	})
}

// countWithSubstring 返回 values 里含有 substring 的元素个数。
func countWithSubstring(values []string, substring string) int {
	count := 0
	for _, value := range values {
		if strings.Contains(value, substring) {
			count++
		}
	}
	return count
}

// TestRemoveMultimodalTextModeDataVersion 数据版本 remove_multimodal_text_mode：第三方多模态转文本的七个配置行逐个
// 经一个批次删除，渠道 settings 里的旧开关归一到 MCP URL 模式；待处理的渠道占一批、占多批时全部处理；后一批
// 更新出错时返回带上下文的错误，前一批已经提交。
func TestRemoveMultimodalTextModeDataVersion(t *testing.T) {
	pointGlobalsAwayFromData(t)

	legacySettings := func(i int) string { return fmt.Sprintf(`{"image_auto_convert_to_url":true,"keep":%d}`, i) }
	// requireNormalized 断言 settings 是第 i 个渠道归一之后的取值：旧开关换成了 MCP URL 模式，其余键保留。
	requireNormalized := func(t *testing.T, settings string, i int) {
		t.Helper()
		if !strings.Contains(settings, `"image_auto_convert_to_url_mode":"mcp"`) || !strings.Contains(settings, fmt.Sprintf(`"keep":%d`, i)) ||
			strings.Contains(settings, `"image_auto_convert_to_url":`) {
			t.Errorf("归一之后的 settings = %s, want 旧开关换成 MCP URL 模式、保留 keep:%d", settings, i)
		}
	}
	openContext := func(t *testing.T, settings ...string) *testContext {
		t.Helper()
		handle := openMemoryHandle(t, &channelstore.Channel{}, &optionstore.Option{})
		rows := make([]channelstore.Channel, 0, len(settings))
		for _, setting := range settings {
			rows = append(rows, channelstore.Channel{Type: 1, Name: "channel", OtherSettings: setting})
		}
		if len(rows) > 0 {
			if err := handle.InsertBatches(&rows); err != nil {
				t.Fatalf("写入渠道失败: %v", err)
			}
		}
		return newTestContext(handle, handle)
	}
	settingsOf := func(t *testing.T, ctx *testContext) []string {
		t.Helper()
		return columnOfTable(t, ctx.DB(), "channels", "settings", "id")
	}

	t.Run("待处理行为空", func(t *testing.T) {
		ctx := openContext(t, `{"keep":1}`)
		requireNoError(t, removeMultimodalTextMode(ctx))
		if got := settingsOf(t, ctx); !slices.Equal(got, []string{`{"keep":1}`}) {
			t.Errorf("没有图片自动转地址设置的渠道被改成了 %q", got)
		}
		// 配置行不在时七个删除各提交一个批次，没有渠道要更新。
		requireBatches(t, ctx, 7)
	})

	t.Run("处理一批", func(t *testing.T) {
		ctx := openContext(t, legacySettings(0), legacySettings(1))
		createOptionRows(t, ctx.DB().DB, append(slices.Clone(removedThirdPartyMultimodalOptionKeys), "Notice")...)
		requireNoError(t, removeMultimodalTextMode(ctx))
		for i, settings := range settingsOf(t, ctx) {
			requireNormalized(t, settings, i)
		}
		if got, want := optionRowsOf(t, ctx.DB()), map[string]string{"Notice": "value:Notice"}; !maps.Equal(got, want) {
			t.Errorf("清理之后的配置行 = %v, want %v", got, want)
		}
		requireBatches(t, ctx, 8)
	})

	t.Run("分多批", func(t *testing.T) {
		values := make([]string, 0, rowCleanupBatchSize+3)
		for i := 0; i < rowCleanupBatchSize+3; i++ {
			values = append(values, legacySettings(i))
		}
		ctx := openContext(t, values...)
		requireNoError(t, removeMultimodalTextMode(ctx))
		if n := countWithSubstring(settingsOf(t, ctx), `"image_auto_convert_to_url":`); n != 0 {
			t.Errorf("两批的渠道里有 %d 个的 settings 仍带着旧开关", n)
		}
		requireBatches(t, ctx, 9)
	})

	t.Run("一批出错时返回带上下文的错误", func(t *testing.T) {
		values := make([]string, 0, rowCleanupBatchSize+3)
		for i := 0; i < rowCleanupBatchSize+3; i++ {
			values = append(values, legacySettings(i))
		}
		ctx := openContext(t, values...)
		stop := failNthUpdateOfTable(t, ctx.DB(), "channels", rowCleanupBatchSize+1)

		err := removeMultimodalTextMode(ctx)

		requireFaultContext(t, err, "channel multimodal cleanup failed", fmt.Sprintf("update channel %d settings failed", rowCleanupBatchSize+1))
		got := settingsOf(t, ctx)
		if n := countWithSubstring(got[:rowCleanupBatchSize], `"image_auto_convert_to_url":`); n != 0 {
			t.Errorf("后一批出错时，前一批已经提交的 %d 个渠道里有 %d 个仍带着旧开关", rowCleanupBatchSize, n)
		}
		if n := countWithSubstring(got[rowCleanupBatchSize:], `"image_auto_convert_to_url":`); n != 3 {
			t.Errorf("出错的这一批应当整体回滚，带着旧开关的渠道 = %d 个, want 3 个", n)
		}
		requireBatches(t, ctx, 9)

		stop()
		requireNoError(t, removeMultimodalTextMode(ctx))
		if n := countWithSubstring(settingsOf(t, ctx), `"image_auto_convert_to_url":`); n != 0 {
			t.Error("解除故障之后重跑，仍有渠道的 settings 带着旧开关")
		}
		// 重跑时七个配置行的删除各提交一个批次，剩下的一批渠道再提交一个批次。
		requireBatches(t, ctx, 17)
	})
}
