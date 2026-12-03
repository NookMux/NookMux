package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InsertIgnore 在六个真实数据库上的契约测试：核对语句、切批、核对不足、Key 以外的唯一键、达梦的并发。

// keyedBaseline 读出 testdata/<库>/<name>.sql 的基线文本。
func keyedBaseline(t *testing.T, kind dialect.Kind, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", string(kind), name+".sql"))
	if err != nil {
		t.Fatalf("%s：读取基线失败: %v", name, err)
	}
	return strings.TrimSuffix(string(raw), "\n")
}

// TestLiveInsertIgnoreVerifyStatement 真实库上 InsertIgnore 核对语句的文本与基线一致：只取 key 列，单列 key 用
// IN 列表，复合 key 写成 (k1 = ? AND k2 = ?) OR …；只有 MySQL 带 FOR UPDATE，SQLite 没有。
func TestLiveInsertIgnoreVerifyStatement(t *testing.T) {
	handle := openKeyedLive(t)
	kind := handle.Kind()
	for _, c := range keyedStatementCases {
		if c.name == "upsert_lock_keys" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			log := newKeyedStatementLog()
			if err := c.run(keyedScope(handle, log)); err != nil {
				t.Fatalf("InsertIgnore 失败: %v", err)
			}
			statements := log.take()
			statement, ok := c.pick(statements)
			if !ok {
				t.Fatalf("%s 上 InsertIgnore 没有发出核对语句：%q", kind, keyedTexts(statements))
			}
			text := statement.text
			assertKeyedStatementBaseline(t, kind, c.name, text)
			if locked := strings.HasSuffix(text, " FOR UPDATE"); locked != (kind == dialect.MySQL) {
				t.Errorf("核对语句带 FOR UPDATE = %v, %s 上应为 %v：%s", locked, kind, kind == dialect.MySQL, text)
			}
		})
	}
}

// TestLiveInsertIgnoreBatches 真实库上 InsertIgnore 的切批与逐批核对：600 行、每行 61 个参数的宽表按 Key 升序
// 切批，每批的写入语句之后紧接一条核对语句，带的是同一批的 key；单条语句的绑定参数不超过方言的上限（金仓
// 上是 3000，每批 49 行）。
func TestLiveInsertIgnoreBatches(t *testing.T) {
	handle := openKeyedLive(t)
	log := newKeyedStatementLog()
	rows := keyedWideRows(0, 600)
	if err := keyedScope(handle, log).InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("600 行宽表的 InsertIgnore 失败: %v", err)
	}
	statements := log.take()
	limit := min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams())
	batches := keyedBatches(statements, keyedWideColumns, 0)
	assertKeyedBatches(t, batches, keyedWideColumns, keyedBatchSize(handle, keyedWideColumns), limit, keyedKeysOf(keyedRows(0, 600)))
	if len(batches) == 0 {
		t.Fatal("没有写入语句")
	}
	// 除达梦外的五个库每批是「写入、核对」；达梦上前后各有一条保存点命令：「保存点、写入、核对、释放」。
	cycle := []string{"write", "select"}
	if handle.Kind() == dialect.Dameng {
		cycle = []string{"savepoint", "write", "select", "release"}
	}
	var want []string
	for range batches {
		want = append(want, cycle...)
	}
	if got := keyedSteps(statements); !slices.Equal(got, want) {
		t.Fatalf("语句的步骤 = %q, want 每批 %q", got, cycle)
	}
	verifyAt := slices.Index(cycle, "select")
	for i, batch := range batches {
		if got := keyedStringsOf(statements[len(cycle)*i+verifyAt]); !slices.Equal(got, batch.keys) {
			t.Errorf("第 %d 批核对语句的 key 与写入语句的不同：核对 %d 个、写入 %d 个", i+1, len(got), len(batch.keys))
		}
	}
	if handle.Kind() == dialect.Kingbase && len(batches[0].keys) != limit/keyedWideColumns {
		t.Errorf("金仓上宽表每批 %d 行, want %d 行", len(batches[0].keys), limit/keyedWideColumns)
	}
	if got := countTable(t, handle, &keyedWideRow{}); got != 600 {
		t.Errorf("表里有 %d 行, want 600 行", got)
	}
}

// keyedCompositeVerifyText 给出当前库上核对 keys 个复合 key 的语句文本。PostgreSQL 系的占位符按出现次序编号。
func keyedCompositeVerifyText(handle *dbstore.Handle, keys int) string {
	quote := handle.Dialect.Quote
	placeholder := func(i int) string {
		if handle.Dialect.Family() == dialect.FamilyPostgreSQL {
			return "$" + strconv.Itoa(i+1)
		}
		return "?"
	}
	parts := make([]string, keys)
	for i := range parts {
		parts[i] = "(" + quote("group") + " = " + placeholder(2*i) + " AND " + quote("model") + " = " + placeholder(2*i+1) + ")"
	}
	text := "SELECT " + quote("group") + "," + quote("model") + " FROM " + quote(keyedCompositeRow{}.TableName()) +
		" WHERE (" + strings.Join(parts, " OR ") + ")"
	if handle.Kind() == dialect.MySQL {
		text += " FOR UPDATE"
	}
	return text
}

// TestLiveInsertIgnoreCompositeKeyVerifySegments 复合 key 的核对语句每段不超过 50 个 key：120 行分三段核对，
// 各带 50、50、20 个按 Key 升序的 key，语句文本与两个 key 的基线同一种写法。
func TestLiveInsertIgnoreCompositeKeyVerifySegments(t *testing.T) {
	handle := openKeyedLive(t)
	if baseline := keyedBaseline(t, handle.Kind(), "insert_ignore_verify_composite"); baseline != keyedCompositeVerifyText(handle, 2) {
		t.Fatalf("基线的写法与核对语句的拼法不一致：\n基线 %s\n拼出 %s", baseline, keyedCompositeVerifyText(handle, 2))
	}
	rows := make([]keyedCompositeRow, 120)
	want := make([]string, 0, 2*len(rows))
	for i := range rows {
		rows[i] = keyedCompositeRow{Group: "g", Model: fmt.Sprintf("m%03d", i), Text: "t"}
		want = append(want, "g", rows[i].Model)
	}
	log := newKeyedStatementLog()
	if err := keyedScope(handle, log).InsertIgnore(&rows, keyedCompositeKey); err != nil {
		t.Fatalf("120 行复合 key 的 InsertIgnore 失败: %v", err)
	}
	var verifies []keyedStatement
	for _, statement := range log.take() {
		if keyedStep(statement.text) == "select" {
			verifies = append(verifies, statement)
		}
	}
	sizes := []int{50, 50, 20}
	if len(verifies) != len(sizes) {
		t.Fatalf("核对语句 = %d 条, want %d 条", len(verifies), len(sizes))
	}
	at := 0
	for i, verify := range verifies {
		if verify.text != keyedCompositeVerifyText(handle, sizes[i]) {
			t.Errorf("第 %d 段核对语句的文本不符：%s", i+1, verify.text)
		}
		if got := keyedStringsOf(verify); !slices.Equal(got, want[at:at+2*sizes[i]]) {
			t.Errorf("第 %d 段核对语句带的 key 不符：共 %d 个值, want %d 个、按 Key 升序", i+1, len(got), 2*sizes[i])
		}
		at += 2 * sizes[i]
	}
	if got := countTable(t, handle, &keyedCompositeRow{}); got != 120 {
		t.Errorf("表里有 %d 行, want 120 行", got)
	}
}

// TestLiveInsertIgnoreKeepsExistingRowsLockedOnMySQL InsertIgnore 返回之后批内 key 的既有行：MySQL 上被锁住直到
// 调用方的事务结束，另一事务更新这一行要等它提交；PostgreSQL、openGauss、金仓、达梦上另一事务照常更新。
// MySQL 上的锁由只插入语句取得，核对不增加锁；核对语句带 FOR UPDATE 是为了让核对成为当前读
// （TestLiveInsertIgnoreVerifyReadsCurrentRowsOnMySQL）。
func TestLiveInsertIgnoreKeepsExistingRowsLockedOnMySQL(t *testing.T) {
	kind := currentKind(t)
	if kind == dialect.SQLite {
		t.Skipf("SQLite 同一时刻只有一个写事务，另一个事务只能等；当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	insertKeyedRows(t, handle, map[string]any{"key": "k1", "group": "g", "name": "n", "note": "t"})
	holder := keyedBeginHeld(t, handle)
	rows := []keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g", "n2", "t2")}
	if err := holder.handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("调用方事务里的 InsertIgnore 失败: %v", err)
	}
	update := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		return handle.WithContext(ctx).Model(&keyedRow{}).
			Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "k1"}).UpdateColumn("group", "changed").Error
	}
	if err := update(); (err != nil) != (kind == dialect.MySQL) {
		t.Errorf("调用方的事务没有提交时另一事务更新批内 key 的既有行：错误 = %v，只有 MySQL 上应报错", err)
	}
	holder.end(t, true)
	if err := update(); err != nil {
		t.Fatalf("调用方的事务提交之后更新既有行失败: %v", err)
	}
	var groups []string
	if err := handle.Model(&keyedRow{}).Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "k1"}).
		Pluck("group", &groups).Error; err != nil {
		t.Fatalf("读 k1 的 group 失败: %v", err)
	}
	if !slices.Equal(groups, []string{"changed"}) {
		t.Errorf("提交之后 k1 的 group = %q, want [changed]", groups)
	}
}

// filterKeyedVerifyRows 让 handle 上每一条按行取数的语句（InsertIgnore 的核对语句就是）多带一个条件 cond：
// 核对因此一个 key 都取不到，或只取到一部分。返回的函数撤销注入，测试结束时也会撤销。
func filterKeyedVerifyRows(t *testing.T, handle *dbstore.Handle, cond clause.Expression) (stop func()) {
	t.Helper()
	const name = "keyed_test:filter_verify_rows"
	if err := handle.Callback().Row().Before("gorm:row").Register(name, func(tx *gorm.DB) {
		tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{cond}})
	}); err != nil {
		t.Fatalf("注册核对语句的故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := handle.Callback().Row().Remove(name); err != nil {
				t.Errorf("移除核对语句的故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// TestLiveInsertIgnoreIncompleteReportsMissingKeys 核对不等时返回 ErrInsertIgnoreIncomplete，带批号、期望行数、核对到
// 的行数与缺失的 key，IsUniqueViolation 为假；自己开事务的调用全部回滚。除达梦外的五个库不重做；达梦上重做
// 3 次后仍不等才返回。
func TestLiveInsertIgnoreIncompleteReportsMissingKeys(t *testing.T) {
	for _, c := range []struct {
		name   string
		cond   clause.Expression
		detail string
	}{
		{"一个 key 都核对不到", clause.Expr{SQL: "1 = 0"}, `核对到 0 行，缺 ("k0001") ("k0002") ("k0003")`},
		{"只核对到一部分", clause.Neq{Column: clause.Column{Name: "key"}, Value: "k0002"}, `核对到 2 行，缺 ("k0002")`},
	} {
		t.Run(c.name, func(t *testing.T) {
			handle := openKeyedLive(t)
			stop := filterKeyedVerifyRows(t, handle, c.cond)
			log := newKeyedStatementLog()
			rows := keyedRows(1, 3)
			err := keyedScope(handle, log).InsertIgnore(&rows, keyedKey)
			stop()
			if !errors.Is(err, dbstore.ErrInsertIgnoreIncomplete) || !strings.Contains(err.Error(), c.detail) {
				t.Fatalf("错误 = %v, want ErrInsertIgnoreIncomplete 且含 %q", err, c.detail)
			}
			if dbstore.IsUniqueViolation(err) {
				t.Errorf("IsUniqueViolation(%v) = true, want false", err)
			}
			if got := countTable(t, handle, &keyedRow{}); got != 0 {
				t.Errorf("失败的调用之后表里有 %d 行, want 0 行", got)
			}
			statements := log.take()
			if handle.Kind() == dialect.Dameng {
				assertKeyedOutline(t, statements, keyedRepeat("redone", keyedWriteAttempts), "核对不等的 InsertIgnore")
				return
			}
			if got := keyedSteps(statements); !slices.Equal(got, []string{"write", "select"}) {
				t.Errorf("语句的步骤 = %q, want 一条写入语句与一条核对语句", got)
			}
		})
	}
}

// TestLiveInsertIgnoreHitsAnotherUniqueKey 撞到 Key 以外的唯一键时：MySQL 与 openGauss 把这一行静默跳过，返回
// ErrInsertIgnoreIncomplete（IsUniqueViolation 为假）；SQLite、PostgreSQL、金仓、达梦返回驱动的唯一键冲突错误。
// 既有行不被改写，新行不落库。
func TestLiveInsertIgnoreHitsAnotherUniqueKey(t *testing.T) {
	handle := openKeyedLive(t)
	existing := []string{`k1 | code=c1 | name="old"`}
	insertModelRows(t, handle, &keyedExtraUniqueRow{}, map[string]any{"key": "k1", "code": "c1", "name": "old"})
	rows := []keyedExtraUniqueRow{{Key: "k2", Code: "c1", Name: keyedName("new")}}
	err := handle.InsertIgnore(&rows, keyedKey)
	switch handle.Kind() {
	case dialect.MySQL, dialect.OpenGauss:
		if !errors.Is(err, dbstore.ErrInsertIgnoreIncomplete) || dbstore.IsUniqueViolation(err) {
			t.Fatalf("错误 = %v, want ErrInsertIgnoreIncomplete 且不是唯一键冲突", err)
		}
	default:
		if !dbstore.IsUniqueViolation(err) {
			t.Fatalf("错误 = %v, want 唯一键冲突", err)
		}
	}
	if got := keyedExtraLines(t, handle); !slices.Equal(got, existing) {
		t.Errorf("表里的行 = %q, want %q", got, existing)
	}
}

// TestLiveInsertIgnoreCaseVariantKeys 同批里两个 key 只差大小写：MySQL 的默认排序规则把它们当成重复，只插入语句
// 只写入一行，核对不等，返回 ErrInsertIgnoreIncomplete，调用自己开的事务随之回滚；达梦上在校验阶段按重复报错，
// 不触库（达梦的字符串比较不区分大小写，所用实例大小写不敏感由打开连接时的校验保证）；SQLite、PostgreSQL、
// openGauss、金仓认为它们不同，插入两行。
func TestLiveInsertIgnoreCaseVariantKeys(t *testing.T) {
	handle := openKeyedLive(t)
	rows := []keyedRow{newKeyedRow("k1", "g", "lower", "lower"), newKeyedRow("K1", "g", "upper", "upper")}
	log := newKeyedStatementLog()
	err := keyedScope(handle, log).InsertIgnore(&rows, keyedKey)
	switch handle.Kind() {
	case dialect.Dameng:
		if err == nil || !strings.Contains(err.Error(), "同批里 Key 重复") {
			t.Fatalf("错误 = %v, want 同批里 Key 重复", err)
		}
		if statements := log.take(); len(statements) != 0 {
			t.Errorf("被拒绝的输入仍发出了语句：%q", keyedTexts(statements))
		}
		if got := countTable(t, handle, &keyedRow{}); got != 0 {
			t.Errorf("表里有 %d 行, want 0 行", got)
		}
	case dialect.MySQL:
		if !errors.Is(err, dbstore.ErrInsertIgnoreIncomplete) || dbstore.IsUniqueViolation(err) {
			t.Fatalf("错误 = %v, want ErrInsertIgnoreIncomplete 且不是唯一键冲突", err)
		}
		if got := countTable(t, handle, &keyedRow{}); got != 0 {
			t.Errorf("失败的调用之后表里有 %d 行, want 0 行", got)
		}
	default:
		if err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		got := keyedKeysOf(loadKeyedRows(t, handle))
		slices.Sort(got)
		if !slices.Equal(got, []string{"K1", "k1"}) {
			t.Errorf("表里的 key = %q, want [K1 k1]", got)
		}
	}
}

// TestLiveInsertIgnoreDamengBehindAnotherTransaction 达梦上只插入语句遇到挡路的事务：对方事务回滚时返回 nil 且
// 这一行的值是本次写入的；对方事务提交时返回 nil，既有行不被改写。挡路的事务用裸 GORM 事务、带超时的观察
// 窗口，由测试显式结束。
func TestLiveInsertIgnoreDamengBehindAnotherTransaction(t *testing.T) {
	keyedOnlyDameng(t)
	for _, c := range []struct {
		name   string
		commit bool
		want   []string
	}{
		{"只插入语句遇到对方事务回滚", false, keyedStoredLines([]keyedRow{newKeyedRow("k1", "g", "later", "later")})},
		{"只插入语句遇到对方事务提交", true, keyedCreatedLines([]keyedRow{newKeyedRow("k1", "g", "first", "first")})},
	} {
		t.Run(c.name, func(t *testing.T) {
			handle := openKeyedLive(t)
			holder := keyedBeginHeld(t, handle)
			if err := keyedCreateRow(holder.handle, "k1", "g", "first", "first"); err != nil {
				t.Fatalf("持有者写入 k1 失败: %v", err)
			}
			rows := []keyedRow{newKeyedRow("k1", "g", "later", "later")}
			out := keyedCallBehind(t, handle, holder, func() { holder.end(t, c.commit) }, func(h *dbstore.Handle) error {
				return h.InsertIgnore(&rows, keyedKey)
			})
			if out.err != nil {
				t.Fatalf("只插入语句返回错误: %v", out.err)
			}
			if got := loadKeyedLines(t, handle); !slices.Equal(got, c.want) {
				t.Errorf("表里的行 = %q, want %q", got, c.want)
			}
			outline := keyedAttemptOutline(out.statements)
			if len(outline) == 0 || outline[len(outline)-1] != "done" {
				t.Errorf("尝试序列 = %q, want 最后一次尝试核对通过", outline)
			}
		})
	}
}

// TestLiveInsertIgnoreDamengTwentyWritersSameBatch 达梦上 20 个连接同时 InsertIgnore 同一批新键：没有 -6403
// 死锁，每个返回值是 nil、唯一键冲突（-6602）或 ErrInsertIgnoreIncomplete，全部返回后这一批的行齐全。
func TestLiveInsertIgnoreDamengTwentyWritersSameBatch(t *testing.T) {
	keyedOnlyDameng(t)
	handle := openKeyedLive(t)
	rows := keyedRows(0, 5)
	errs := keyedRunConcurrent(handle, 20, func(h *dbstore.Handle, _ int) error {
		return h.InsertIgnore(&rows, keyedKey)
	})
	succeeded, unique, incomplete := 0, 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case dbstore.IsUniqueViolation(err):
			unique++
		case errors.Is(err, dbstore.ErrInsertIgnoreIncomplete):
			incomplete++
		default:
			t.Errorf("第 %d 个连接的错误 = %v", i+1, err)
		}
	}
	if succeeded == 0 {
		t.Errorf("没有一个连接成功：唯一键冲突 %d 次、核对不足 %d 次", unique, incomplete)
	}
	t.Logf("20 个连接：成功 %d 次、唯一键冲突 %d 次、核对不足 %d 次", succeeded, unique, incomplete)
	if got := keyedKeysOf(loadKeyedRows(t, handle)); !slices.Equal(got, keyedKeysOf(rows)) {
		t.Errorf("表里的 key = %q, want %q", got, keyedKeysOf(rows))
	}
}

// TestLiveInsertIgnoreDamengTwoConnectionsSameBatch 达梦上两个连接同时只插入同一批新键：后者等前者提交，语句报
// -6602 时整批重做，最后返回 nil 或唯一键冲突（IsUniqueViolation 为真）；表里的行是前者的，行数等于批里的行数
func TestLiveInsertIgnoreDamengTwoConnectionsSameBatch(t *testing.T) {
	keyedOnlyDameng(t)
	handle := openKeyedLive(t)
	rows := keyedRows(0, 3)
	holder := keyedBeginHeld(t, handle)
	for _, row := range rows {
		if err := keyedCreateRow(holder.handle, row.Key, row.Group, *row.Name, row.Note); err != nil {
			t.Fatalf("持有者写入 %s 失败: %v", row.Key, err)
		}
	}
	other := keyedRows(0, 3)
	for i := range other {
		other[i].Name = keyedName("other")
	}
	out := keyedCallBehind(t, handle, holder, func() { holder.end(t, true) }, func(h *dbstore.Handle) error {
		return h.InsertIgnore(&other, keyedKey)
	})
	if out.err != nil && !dbstore.IsUniqueViolation(out.err) {
		t.Fatalf("第二个连接的错误 = %v, want nil 或唯一键冲突", out.err)
	}
	if got := loadKeyedLines(t, handle); !slices.Equal(got, keyedCreatedLines(rows)) {
		t.Errorf("表里的行 = %q, want 持有者写入的 %q", got, keyedCreatedLines(rows))
	}
}

// TestLiveInsertIgnoreMySQLAllowsAnotherUniqueColumn MySQL 上 Key 以外带 unique 标签的列不妨碍 InsertIgnore：Key
// 各不相同的两行照常插入。
func TestLiveInsertIgnoreMySQLAllowsAnotherUniqueColumn(t *testing.T) {
	kind := currentKind(t)
	if kind != dialect.MySQL {
		t.Skipf("只适用于 MySQL，当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	rows := []keyedTaggedRow{{Key: "k1", Code: "c1"}, {Key: "k2", Code: "c2"}}
	if err := handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("InsertIgnore 失败: %v", err)
	}
	if got := countTable(t, handle, &keyedTaggedRow{}); got != 2 {
		t.Errorf("表里有 %d 行, want 2 行", got)
	}
}

// TestLiveInsertIgnoreVerifyReadsCurrentRowsOnMySQL 只适用于 MySQL。调用方的事务先做过一次普通读，
// 可重复读的快照就此建立；之后另一个连接写入 key 并提交。调用方事务里的 InsertIgnore 跳过这一行，
// 事后核对必须读到快照之后提交的这一行（当前读），返回 nil，既有行不被改写，其余行照常插入。
// 核对若是不带 FOR UPDATE 的普通读，它只看得到快照，会把这一行报成缺失。
func TestLiveInsertIgnoreVerifyReadsCurrentRowsOnMySQL(t *testing.T) {
	if kind := currentKind(t); kind != dialect.MySQL {
		t.Skipf("只适用于 MySQL，当前是 %s", kind)
	}
	handle := openKeyedLive(t)
	holder := keyedBeginHeld(t, handle)
	if got := countTable(t, holder.handle, &keyedRow{}); got != 0 {
		t.Fatalf("开始时表里有 %d 行, want 0 行", got)
	}
	first := map[string]any{"key": "k1", "group": "g", "name": "first", "note": "first"}
	insertKeyedRows(t, handle, first)
	if got := countTable(t, holder.handle, &keyedRow{}); got != 0 {
		t.Fatalf("调用方事务做过普通读之后，普通读看到的行数 = %d, want 0（快照里没有后来提交的行）", got)
	}

	rows := []keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")}
	if err := holder.handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("调用方事务里的 InsertIgnore 失败: %v", err)
	}
	holder.end(t, true)

	want := append(keyedCreatedLines([]keyedRow{newKeyedRow("k1", "g", "first", "first")}),
		keyedStoredLines([]keyedRow{newKeyedRow("k2", "g2", "n2", "t2")})...)
	if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
		t.Errorf("表里的行 = %q, want %q", got, want)
	}
}

// TestLiveInsertIgnoreDamengBehindAnotherTransactionWritesOtherRows 只适用于达梦。只插入语句的批里
// 有一行的 key 被另一个未提交的事务写入：对方提交时这一行不被改写、批里其余的行照常插入；对方回滚时
// 这一行由本次写入。调用返回 nil。
func TestLiveInsertIgnoreDamengBehindAnotherTransactionWritesOtherRows(t *testing.T) {
	keyedOnlyDameng(t)
	later := []keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")}
	for _, c := range []struct {
		name   string
		commit bool
		want   []string
	}{
		{"对方事务回滚", false, keyedStoredLines([]keyedRow{newKeyedRow("k1", "ignored", "ignored", "ignored"), newKeyedRow("k2", "g2", "n2", "t2")})},
		{"对方事务提交", true, append(keyedCreatedLines([]keyedRow{newKeyedRow("k1", "g", "first", "first")}), keyedStoredLines([]keyedRow{newKeyedRow("k2", "g2", "n2", "t2")})...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			handle := openKeyedLive(t)
			holder := keyedBeginHeld(t, handle)
			if err := keyedCreateRow(holder.handle, "k1", "g", "first", "first"); err != nil {
				t.Fatalf("持有者写入 k1 失败: %v", err)
			}
			out := keyedCallBehind(t, handle, holder, func() { holder.end(t, c.commit) }, func(h *dbstore.Handle) error {
				return h.InsertIgnore(&later, keyedKey)
			})
			if out.err != nil {
				t.Fatalf("只插入语句返回错误: %v", out.err)
			}
			if got := loadKeyedLines(t, handle); !slices.Equal(got, c.want) {
				t.Errorf("表里的行 = %q, want %q", got, c.want)
			}
		})
	}
}
