package dialect_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 方言层的六库契约测试只测语句本身：取值、按模型的校验、排序、切批、事务与重做都在 dbstore。
//
// 语句文本的基线在 testdata/<库>/<用例>.sql，占位符原样保留、不代入值。基线不存在且设置了
// NOOKMUX_TEST_RECORD_BASELINE=1 时写入，只在确认过语句的有意变化之后才这样做。

// contractRow 是契约测试的主模型：保留字列 key、group、model，各类型的可空列，长文本、字节串与
// JSON 列。Raw 紧跟在主键后面：INSERT 每行的第一个值紧跟左括号，字节串因此落在这一列上，
// 守住它整体绑定成一个参数。
type contractRow struct {
	ID     int64      `gorm:"primaryKey"`
	Raw    []byte     `gorm:"column:raw"`
	Key    string     `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dialect_contract_key"`
	Group  string     `gorm:"column:group;type:varchar(64)"`
	Model  string     `gorm:"column:model;type:varchar(64)"`
	Name   *string    `gorm:"column:name;type:varchar(255)"`
	Count  *int64     `gorm:"column:count"`
	Active *bool      `gorm:"column:active"`
	SeenAt *time.Time `gorm:"column:seen_at"`
	Text   string     `gorm:"column:text;type:text"`
	Tags   []string   `gorm:"column:tags;serializer:json;type:text"`
}

func (contractRow) TableName() string { return "dialect_contract_rows" }

// contractUniqueRow 在 Key（key）之外另有一个唯一键（model），用来测撞到 Key 以外的唯一键。
type contractUniqueRow struct {
	ID    int64  `gorm:"primaryKey"`
	Key   string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dialect_unique_key"`
	Model string `gorm:"column:model;type:varchar(64);not null;uniqueIndex:uk_dialect_unique_model"`
	Count *int64 `gorm:"column:count"`
}

func (contractUniqueRow) TableName() string { return "dialect_contract_unique_rows" }

// contractCompositeRow 是复合主键的模型。
type contractCompositeRow struct {
	Group string `gorm:"column:group;type:varchar(64);primaryKey"`
	Model string `gorm:"column:model;type:varchar(64);primaryKey"`
	Text  string `gorm:"column:text;type:text"`
}

func (contractCompositeRow) TableName() string { return "dialect_contract_composite_rows" }

var (
	seenAt          = time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)
	seenLater       = time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	longText        = strings.Repeat("x", 9000)
	chineseLongText = strings.Repeat("长", 3000)
)

// bindPlaceholder 匹配语句里的占位符：问号，或 PostgreSQL 系的 $n。
var bindPlaceholder = regexp.MustCompile(`\$[0-9]+|\?`)

func stringPtr(s string) *string { return &s }
func int64Ptr(n int64) *int64    { return &n }
func boolPtr(b bool) *bool       { return &b }

// freshRow 造一行用于首写的记录，可空列由 count 给定，其余取非 NULL 值。
func freshRow(key string, count *int64) contractRow {
	return contractRow{
		Raw:    []byte("raw-" + key),
		Key:    key,
		Group:  "g",
		Model:  "m-" + key,
		Name:   stringPtr("name-" + key),
		Count:  count,
		Active: boolPtr(true),
		SeenAt: &seenAt,
		Text:   "text-" + key,
		Tags:   []string{"t"},
	}
}

// overwriteRow 造一行在 Key 以外的每一列上都与 freshRow（同一个 key）不同的记录，name、text 取给定的值。
// 用作覆盖既有行的传入行时，覆盖范围外的列不得被改动；用作只插入语句里 Key 已存在的行时，既有行不得
// 被改写。
func overwriteRow(key string, name *string, text string) contractRow {
	return contractRow{
		Raw:    []byte("changed"),
		Key:    key,
		Group:  "changed",
		Model:  "changed",
		Name:   name,
		Count:  int64Ptr(99),
		Active: boolPtr(false),
		SeenAt: &seenLater,
		Text:   text,
		Tags:   []string{"changed"},
	}
}

// stringLabel、int64Label、boolLabel、timeLabel 把可空值渲染成文本，NULL 写作 <nil>。
func stringLabel(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func int64Label(n *int64) string {
	if n == nil {
		return "<nil>"
	}
	return fmt.Sprint(*n)
}

func boolLabel(b *bool) string {
	if b == nil {
		return "<nil>"
	}
	return fmt.Sprint(*b)
}

func timeLabel(t *time.Time) string {
	if t == nil {
		return "<nil>"
	}
	return t.UTC().Format(time.RFC3339)
}

// rawLabel 渲染字节串：前若干字节的十六进制；NULL 写作 <nil>，空串写作 <空>。
func rawLabel(raw []byte) string {
	switch {
	case raw == nil:
		return "<nil>"
	case len(raw) == 0:
		return "<空>"
	case len(raw) > 8:
		raw = raw[:8]
	}
	return fmt.Sprintf("%x…", raw)
}

// asStored 给出一行写入后再读回的样子：字节串的存取各库不同，读回的期望值按实测修正。GORM 的 Create
// 路径同样如此。
//   - nil 字节串在 SQLite 与 openGauss 上存成空 BLOB 而不是 NULL，其余四库存成 NULL；读回时只有 openGauss
//     给出非 nil 的空串。
//   - 非 nil 的空字节串只有金仓存成 NULL；SQLite 与金仓读回 nil 切片。
func (e *contractEnv) asStored(row contractRow) contractRow {
	switch {
	case row.Raw == nil && e.kind == dialect.OpenGauss:
		row.Raw = []byte{}
	case row.Raw != nil && len(row.Raw) == 0 && (e.kind == dialect.SQLite || e.kind == dialect.Kingbase):
		row.Raw = nil
	}
	return row
}

// textLabel 渲染文本列：短文本写原文，长文本只写字节数与首尾。
func textLabel(text string) string {
	if len(text) <= 40 {
		return text
	}
	return fmt.Sprintf("<%d 字节 %s…%s>", len(text), text[:6], text[len(text)-6:])
}

func tagsLabel(tags []string) string {
	if tags == nil {
		return "<nil>"
	}
	return "[" + strings.Join(tags, " ") + "]"
}

// describe 把一行渲染成便于逐行比对的文本。
func describe(r contractRow) string {
	return fmt.Sprintf("%s group=%s model=%s name=%s count=%s active=%s seen_at=%s raw=%s text=%s tags=%s",
		r.Key, r.Group, r.Model, stringLabel(r.Name), int64Label(r.Count), boolLabel(r.Active),
		timeLabel(r.SeenAt), rawLabel(r.Raw), textLabel(r.Text), tagsLabel(r.Tags))
}

func describeUnique(r contractUniqueRow) string {
	return fmt.Sprintf("%s model=%s count=%s", r.Key, r.Model, int64Label(r.Count))
}

func describeComposite(r contractCompositeRow) string {
	return fmt.Sprintf("%s/%s text=%s", r.Group, r.Model, textLabel(r.Text))
}

// mainDB 返回主库的 GORM 句柄：走 storetest.Boot 让测试面对一个空的目标库，再按生产方式打开它。
// 不执行启动迁移，测试需要的表自己建；测试结束时关闭句柄。
func mainDB(t *testing.T) *gorm.DB {
	t.Helper()
	storetest.Boot(t)
	db, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开主库失败: %v", err)
	}
	t.Cleanup(func() {
		pool, err := db.SQLDB()
		if err != nil {
			t.Errorf("取主库连接池失败: %v", err)
			return
		}
		if err := pool.Close(); err != nil {
			t.Errorf("关闭主库连接失败: %v", err)
		}
	})
	return db.DB
}

// contractEnv 是一轮契约测试的环境：主库的 GORM 句柄、它的方言与种类，三张测试表已建好。
type contractEnv struct {
	db   *gorm.DB
	d    dialect.Dialect
	kind dialect.Kind
}

func openContract(t *testing.T) *contractEnv {
	t.Helper()
	kind := dialect.Kind(storetest.Current(t).Kind)
	d, err := dialect.For(kind)
	if err != nil {
		t.Fatalf("dialect.For(%q) 失败: %v", kind, err)
	}
	db := mainDB(t)
	if err := db.AutoMigrate(&contractRow{}, &contractUniqueRow{}, &contractCompositeRow{}); err != nil {
		t.Fatalf("建测试表失败: %v", err)
	}
	return &contractEnv{db: db, d: d, kind: kind}
}

// clear 清空三张测试表。
func (e *contractEnv) clear(t *testing.T) {
	t.Helper()
	models := []any{&contractRow{}, &contractUniqueRow{}, &contractCompositeRow{}}
	for i, model := range models {
		if err := e.db.Where("1 = 1").Delete(model).Error; err != nil {
			t.Fatalf("清空第 %d 张测试表失败: %v", i+1, err)
		}
	}
}

// escapeSink 持有最近一次经 escapeToHeap 交来的值。
var escapeSink atomic.Pointer[any]

// escapeToHeap 把 v 原子地存进全局变量，编译器据此把 v 指向的存储和其中可达的值都分配在堆上。
func escapeToHeap(v any) { escapeSink.Store(&v) }

// createValues 取一批模型的表名、插入列与每一行的值，做法与 dbstore 相同。rows 是模型切片的
// 指针：先把切片逐元素复制成新的切片，再在一个新会话实例上新建 Statement，依次设 Model、Dest、
// ReflectValue（切片本身），解析后用 callbacks.ConvertToCreateValues 取值，取值的错误留在该会话实例上。
//
// 这里的复制与取值走反射，会把元素里的指针带进堆，而逃逸分析看不见这些操作。所以取值之前先让 rows
// 经 escapeToHeap 逃逸，调用方的切片和元素里的值才都在堆上；留在调用方 goroutine 的栈上时，那个
// goroutine 退出后堆里会留着指向已释放的栈的指针，GC 扫到时进程以 found bad pointer in Go heap 退出。
func createValues(t *testing.T, db *gorm.DB, rows any) (table string, columns []string, values [][]any) {
	t.Helper()
	escapeToHeap(rows)
	slice := reflect.ValueOf(rows).Elem()
	copied := reflect.MakeSlice(slice.Type(), slice.Len(), slice.Len())
	reflect.Copy(copied, slice)
	holder := reflect.New(slice.Type())
	holder.Elem().Set(copied)

	session := db.Session(&gorm.Session{NewDB: true})
	stmt := &gorm.Statement{
		DB:           session,
		Model:        holder.Interface(),
		Dest:         holder.Interface(),
		ReflectValue: copied,
	}
	if err := stmt.Parse(holder.Interface()); err != nil {
		t.Fatalf("解析模型失败: %v", err)
	}
	converted := callbacks.ConvertToCreateValues(stmt)
	if err := session.Error; err != nil {
		t.Fatalf("取值失败: %v", err)
	}

	columns = make([]string, 0, len(converted.Columns))
	for _, column := range converted.Columns {
		columns = append(columns, column.Name)
	}
	values = make([][]any, len(converted.Values))
	for i, row := range converted.Values {
		for _, value := range row {
			if expr, ok := value.(clause.Expr); ok {
				t.Fatalf("第 %d 行的取值是表达式 %q：契约测试的批里不出现 DEFAULT", i+1, expr.SQL)
			}
		}
		values[i] = row
	}
	return stmt.Schema.Table, columns, values
}

// upsertBatch 与 insertBatch 把一批模型拼成方言的入参。
func upsertBatch(t *testing.T, db *gorm.DB, rows any, spec dialect.UpsertSpec) dialect.UpsertBatch {
	table, columns, values := createValues(t, db, rows)
	return dialect.UpsertBatch{Table: table, Columns: columns, Rows: values, Spec: spec}
}

func insertBatch(t *testing.T, db *gorm.DB, rows any, key ...string) dialect.InsertBatch {
	table, columns, values := createValues(t, db, rows)
	return dialect.InsertBatch{Table: table, Columns: columns, Rows: values, Key: key}
}

// upsert 以 spec 写入一批 contractRow，返回 Upsert 给出的行数与错误。
func (e *contractEnv) upsert(t *testing.T, rows []contractRow, spec dialect.UpsertSpec) (int, error) {
	t.Helper()
	return e.d.Upsert(e.db, upsertBatch(t, e.db, &rows, spec))
}

// upsertOK 以 spec 写入一批 contractRow：出错或返回的行数不等于批里的行数即判测试失败。
func (e *contractEnv) upsertOK(t *testing.T, rows []contractRow, spec dialect.UpsertSpec) {
	t.Helper()
	applied, err := e.upsert(t, rows, spec)
	if err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	if applied != len(rows) {
		t.Fatalf("Upsert 返回 %d 行，这一批有 %d 行", applied, len(rows))
	}
}

// insertIgnore 插入一批行，key 是冲突目标。rows 是模型切片的指针。
func (e *contractEnv) insertIgnore(t *testing.T, rows any, key ...string) error {
	t.Helper()
	return e.d.InsertIgnore(e.db, insertBatch(t, e.db, rows, key...))
}

// insertIgnoreOK 插入一批行，出错即判测试失败。key 是冲突目标，rows 是模型切片的指针。
func (e *contractEnv) insertIgnoreOK(t *testing.T, rows any, key ...string) {
	t.Helper()
	if err := e.insertIgnore(t, rows, key...); err != nil {
		t.Fatalf("InsertIgnore 失败: %v", err)
	}
}

func (e *contractEnv) load(t *testing.T) []contractRow {
	t.Helper()
	var rows []contractRow
	if err := e.db.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读 dialect_contract_rows 失败: %v", err)
	}
	return rows
}

// loadUnique 读出 dialect_contract_unique_rows 的全部行，按 key 排序。
func (e *contractEnv) loadUnique(t *testing.T) []contractUniqueRow {
	t.Helper()
	var rows []contractUniqueRow
	if err := e.db.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读 dialect_contract_unique_rows 失败: %v", err)
	}
	return rows
}

// assertRows 断言表里的行（按 key 排序）与 want 逐行一致。
func (e *contractEnv) assertRows(t *testing.T, got []contractRow, want ...contractRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("表里有 %d 行，应为 %d 行", len(got), len(want))
	}
	for i := range want {
		if actual, expected := describe(got[i]), describe(e.asStored(want[i])); actual != expected {
			t.Errorf("第 %d 行不符:\n 实际: %s\n 期望: %s", i+1, actual, expected)
		}
	}
}

// TestLiveDialectUpsert 守住「按键写入或覆盖」的语句在各库上的行为。
func TestLiveDialectUpsert(t *testing.T) {
	e := openContract(t)
	overwrite := dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name", "text"}}

	t.Run("首写", func(t *testing.T) {
		e.clear(t)
		rows := []contractRow{
			{Raw: []byte{1, 2, 3}, Key: "k1", Group: "g1", Model: "m1", Name: stringPtr("甲"), Count: int64Ptr(5), Active: boolPtr(true), SeenAt: &seenAt, Text: "hello 中文", Tags: []string{"x", "y"}},
			{Key: "k2", Group: "g2", Model: "m2", Text: "short"},
			{Raw: append([]byte{0}, bytes.Repeat([]byte{0xff}, 299)...), Key: "k3", Group: "g1", Model: "m3", Name: stringPtr(""), Count: int64Ptr(0), Active: boolPtr(false), Text: "", Tags: []string{}},
			{Raw: []byte{}, Key: "k4", Group: "g4", Model: "m4", Text: "empty raw"},
		}
		e.upsertOK(t, rows, overwrite)
		e.assertRows(t, e.load(t), rows...)
	})

	t.Run("覆盖值为 NULL 与非 NULL", func(t *testing.T) {
		e.clear(t)
		e.upsertOK(t, []contractRow{freshRow("a", nil), freshRow("b", nil), freshRow("c", nil), freshRow("d", nil)}, overwrite)
		// name 与 text 上 NULL 与非 NULL 的四种组合都有；其余列带着不同的值，不得被改动。
		e.upsertOK(t, []contractRow{
			overwriteRow("a", nil, ""),
			overwriteRow("b", nil, "new-b"),
			overwriteRow("c", stringPtr("new-c"), ""),
			overwriteRow("d", stringPtr("new-d"), "new-d"),
		}, overwrite)
		a, b, c, d := freshRow("a", nil), freshRow("b", nil), freshRow("c", nil), freshRow("d", nil)
		a.Name, a.Text = nil, ""
		b.Name, b.Text = nil, "new-b"
		c.Name, c.Text = stringPtr("new-c"), ""
		d.Name, d.Text = stringPtr("new-d"), "new-d"
		e.assertRows(t, e.load(t), a, b, c, d)
	})

	t.Run("多行", func(t *testing.T) {
		e.clear(t)
		e.upsertOK(t, []contractRow{freshRow("a", int64Ptr(1)), freshRow("b", int64Ptr(2))}, overwrite)
		// 新行与既有行交错。
		e.upsertOK(t, []contractRow{
			freshRow("n1", int64Ptr(10)),
			overwriteRow("a", stringPtr("new-a"), "new-a"),
			freshRow("n2", int64Ptr(20)),
			overwriteRow("b", stringPtr("new-b"), "new-b"),
		}, overwrite)
		a, b := freshRow("a", int64Ptr(1)), freshRow("b", int64Ptr(2))
		a.Name, a.Text = stringPtr("new-a"), "new-a"
		b.Name, b.Text = stringPtr("new-b"), "new-b"
		e.assertRows(t, e.load(t), a, b, freshRow("n1", int64Ptr(10)), freshRow("n2", int64Ptr(20)))
	})

	t.Run("NULL 与非 NULL 混排，首行 NULL", func(t *testing.T) { overwriteMix(t, e, false) })
	t.Run("NULL 与非 NULL 混排，首行非 NULL", func(t *testing.T) { overwriteMix(t, e, true) })

	t.Run("长文本", func(t *testing.T) {
		e.clear(t)
		l1, l2, l3 := freshRow("l1", int64Ptr(1)), freshRow("l2", int64Ptr(2)), freshRow("l3", int64Ptr(3))
		l1.Text, l2.Text, l3.Text = chineseLongText, "short", longText
		e.upsertOK(t, []contractRow{l1, l2, l3}, overwrite)
		got := e.load(t)
		if len(got) != 3 || got[0].Text != chineseLongText || got[1].Text != "short" || got[2].Text != longText {
			t.Fatalf("首写后的长文本不符：%s | %s | %s", describe(got[0]), describe(got[1]), describe(got[2]))
		}
		// 作为覆盖值。
		e.upsertOK(t, []contractRow{
			overwriteRow("l1", stringPtr("new-l1"), longText),
			overwriteRow("l2", stringPtr("new-l2"), chineseLongText),
		}, overwrite)
		got = e.load(t)
		if got[0].Text != longText || got[1].Text != chineseLongText || got[2].Text != longText {
			t.Fatalf("覆盖后的长文本不符：%s | %s | %s", describe(got[0]), describe(got[1]), describe(got[2]))
		}
	})

	t.Run("1000 行一批", func(t *testing.T) {
		e.clear(t)
		rows := make([]contractRow, 1000)
		for i := range rows {
			rows[i] = freshRow(fmt.Sprintf("b%04d", i), int64Ptr(1))
		}
		e.upsertOK(t, rows, overwrite)
		for i := range rows {
			rows[i] = overwriteRow(rows[i].Key, stringPtr("new"), "new")
		}
		e.upsertOK(t, rows, overwrite)
		got := e.load(t)
		if len(got) != len(rows) {
			t.Fatalf("表里有 %d 行，应为 %d 行", len(got), len(rows))
		}
		for i, r := range got {
			if r.Key != fmt.Sprintf("b%04d", i) || stringLabel(r.Name) != "new" || r.Text != "new" || int64Label(r.Count) != "1" {
				t.Fatalf("第 %d 行不符: %s", i, describe(r))
			}
		}
	})

	t.Run("返回批里的行数", func(t *testing.T) {
		e.clear(t)
		rows := []contractRow{freshRow("c1", nil), freshRow("c2", nil), freshRow("c3", nil)}
		// 新插入。
		e.upsertOK(t, rows, overwrite)
		// 值相同的覆盖。
		e.upsertOK(t, rows, overwrite)
		// 命中并改值。
		e.upsertOK(t, []contractRow{
			overwriteRow("c1", nil, "x"),
			overwriteRow("c2", stringPtr("y"), ""),
			overwriteRow("c3", nil, "z"),
		}, overwrite)
		rows[0].Name, rows[0].Text = nil, "x"
		rows[1].Name, rows[1].Text = stringPtr("y"), ""
		rows[2].Name, rows[2].Text = nil, "z"
		e.assertRows(t, e.load(t), rows...)
	})

	t.Run("撞到 Key 以外的唯一键", func(t *testing.T) {
		e.clear(t)
		existing := []contractUniqueRow{{Key: "o1", Model: "dup", Count: int64Ptr(5)}}
		if err := e.db.Create(&existing).Error; err != nil {
			t.Fatalf("准备既有行失败: %v", err)
		}
		rows := []contractUniqueRow{{Key: "o2", Model: "dup", Count: int64Ptr(3)}}
		spec := dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"count"}}
		applied, err := e.d.Upsert(e.db, upsertBatch(t, e.db, &rows, spec))
		got := e.loadUnique(t)
		if e.kind == dialect.MySQL {
			// 已知差异：ON DUPLICATE KEY UPDATE 不认冲突目标，撞到 Key 以外的唯一键时改写被撞到的既有行，
			// 不报唯一键冲突。
			if err != nil {
				t.Fatalf("MySQL 不应报错，得到: %v", err)
			}
			if applied != 1 {
				t.Fatalf("MySQL 应返回批里的 1 行，实际 %d 行", applied)
			}
			if len(got) != 1 || describeUnique(got[0]) != "o1 model=dup count=3" {
				t.Fatalf("MySQL 应改写被撞到的既有行，实际: %v", got)
			}
			return
		}
		if err == nil || !dbstore.IsUniqueViolation(err) {
			t.Fatalf("撞到 Key 以外的唯一键应报唯一键冲突，得到: %v", err)
		}
		if applied != 0 {
			t.Fatalf("报错时应返回 0 行，实际 %d 行", applied)
		}
		if len(got) != 1 || describeUnique(got[0]) != "o1 model=dup count=5" {
			t.Fatalf("报错后既有行不得被改动，实际: %v", got)
		}
	})
}

// overwriteMix 把可空列（字符串、整数、布尔、时间、字节串、JSON）按 NULL 与非 NULL 混排写入：
// 先整行插入，再把各行的可空列整体换到另一行上。firstNonNull 决定批里第一行的可空列是否全为非 NULL。
func overwriteMix(t *testing.T, e *contractEnv, firstNonNull bool) {
	t.Helper()
	e.clear(t)
	allNull := contractRow{Key: "h0", Group: "g", Model: "m0", Text: "t0"}
	allSet := contractRow{Raw: []byte("r1"), Key: "h1", Group: "g", Model: "m1", Name: stringPtr("n1"), Count: int64Ptr(1), Active: boolPtr(true), SeenAt: &seenAt, Text: "t1", Tags: []string{"a"}}
	part := contractRow{Raw: []byte("r2"), Key: "h2", Group: "g", Model: "m2", Name: stringPtr("n2"), Active: boolPtr(false), Text: "t2"}
	zeroButSet := contractRow{Key: "h3", Group: "g", Model: "m3", Count: int64Ptr(0), SeenAt: &seenLater, Text: "t3", Tags: []string{}}

	insert := []contractRow{allNull, allSet, part, zeroButSet}
	if firstNonNull {
		insert = []contractRow{allSet, allNull, zeroButSet, part}
	}
	e.upsertOK(t, insert, dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name"}})
	e.assertRows(t, e.load(t), allNull, allSet, part, zeroButSet)

	// 覆盖：h0 换上 h1 的可空列，h1 换上 h0 的，h2 换上 h3 的，h3 换上 h2 的。传入行里不在
	// 覆盖范围内的 group、model 带着别的值，既有行的这两列不得被改动。
	all := dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"raw", "name", "count", "active", "seen_at", "text", "tags"}}
	targets := []contractRow{allNull, allSet, part, zeroButSet}
	var incoming, want []contractRow
	for i, from := range []contractRow{allSet, allNull, zeroButSet, part} {
		row := from
		row.Key, row.Group, row.Model = targets[i].Key, "changed", "changed"
		incoming = append(incoming, row)
		expect := row
		expect.Group, expect.Model = targets[i].Group, targets[i].Model
		want = append(want, expect)
	}
	e.upsertOK(t, incoming, all)
	e.assertRows(t, e.load(t), want...)
}

// TestLiveDialectInsertIgnore 守住「忽略重复的插入」的语句在各库上的行为。
func TestLiveDialectInsertIgnore(t *testing.T) {
	e := openContract(t)
	key := []string{"key"}

	t.Run("单行", func(t *testing.T) {
		e.clear(t)
		existing := freshRow("k1", int64Ptr(1))
		e.insertIgnoreOK(t, &[]contractRow{existing}, key...)
		e.insertIgnoreOK(t, &[]contractRow{overwriteRow("k1", stringPtr("changed"), "changed")}, key...)
		e.assertRows(t, e.load(t), existing)
	})

	t.Run("多行", func(t *testing.T) {
		e.clear(t)
		first := []contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", int64Ptr(2)), freshRow("k3", int64Ptr(3))}
		e.insertIgnoreOK(t, &first, key...)
		// Key 已存在的行与新的行交错。
		second := []contractRow{
			overwriteRow("k3", stringPtr("changed"), "changed"),
			freshRow("k4", int64Ptr(4)),
			overwriteRow("k2", stringPtr("changed"), "changed"),
			freshRow("k5", int64Ptr(5)),
		}
		e.insertIgnoreOK(t, &second, key...)
		e.assertRows(t, e.load(t), first[0], first[1], first[2], second[1], second[3])
	})

	t.Run("批内新行、重复行、新行", func(t *testing.T) {
		e.clear(t)
		existing := freshRow("k1", int64Ptr(1))
		e.insertIgnoreOK(t, &[]contractRow{existing}, key...)
		e.insertIgnoreOK(t, &[]contractRow{freshRow("n1", int64Ptr(1)), overwriteRow("k1", stringPtr("changed"), "changed"), freshRow("n2", int64Ptr(2))}, key...)
		e.assertRows(t, e.load(t), existing, freshRow("n1", int64Ptr(1)), freshRow("n2", int64Ptr(2)))
	})

	t.Run("长文本", func(t *testing.T) {
		e.clear(t)
		long := freshRow("l1", int64Ptr(1))
		long.Text = longText
		e.insertIgnoreOK(t, &[]contractRow{long}, key...)
		changed, other := freshRow("l1", int64Ptr(2)), freshRow("l2", int64Ptr(2))
		changed.Text, other.Text = chineseLongText, chineseLongText
		e.insertIgnoreOK(t, &[]contractRow{changed, other}, key...)
		got := e.load(t)
		if len(got) != 2 || got[0].Text != longText || got[1].Text != chineseLongText {
			t.Fatalf("长文本不符：%s | %s", describe(got[0]), describe(got[1]))
		}
	})

	t.Run("复合主键", func(t *testing.T) {
		e.clear(t)
		e.insertIgnoreOK(t, &[]contractCompositeRow{{Group: "g1", Model: "m1", Text: "a"}, {Group: "g1", Model: "m2", Text: "b"}}, "group", "model")
		e.insertIgnoreOK(t, &[]contractCompositeRow{
			{Group: "g1", Model: "m1", Text: "X"},
			{Group: "g1", Model: "m2", Text: "Y"},
			{Group: "g2", Model: "m1", Text: "c"},
		}, "group", "model")
		var got []contractCompositeRow
		if err := e.db.
			Order(clause.OrderByColumn{Column: clause.Column{Name: "group"}}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "model"}}).
			Find(&got).Error; err != nil {
			t.Fatalf("读 dialect_contract_composite_rows 失败: %v", err)
		}
		want := []string{"g1/m1 text=a", "g1/m2 text=b", "g2/m1 text=c"}
		if len(got) != len(want) {
			t.Fatalf("表里有 %d 行，应为 %d 行", len(got), len(want))
		}
		for i := range want {
			if gotText := describeComposite(got[i]); gotText != want[i] {
				t.Errorf("第 %d 行: %s，应为 %s", i+1, gotText, want[i])
			}
		}
	})

	t.Run("撞到 Key 以外的唯一键", func(t *testing.T) {
		e.clear(t)
		existing := []contractUniqueRow{{Key: "o1", Model: "dup", Count: int64Ptr(5)}}
		if err := e.db.Create(&existing).Error; err != nil {
			t.Fatalf("准备既有行失败: %v", err)
		}
		rows := []contractUniqueRow{{Key: "o2", Model: "dup", Count: int64Ptr(3)}}
		err := e.d.InsertIgnore(e.db, insertBatch(t, e.db, &rows, "key"))
		got := e.loadUnique(t)
		if e.kind == dialect.MySQL || e.kind == dialect.OpenGauss {
			// 已知差异：这一行被跳过而不报错。
			if err != nil {
				t.Fatalf("%s 不应报错，得到: %v", e.kind, err)
			}
		} else if err == nil || !dbstore.IsUniqueViolation(err) {
			t.Fatalf("撞到 Key 以外的唯一键应报唯一键冲突，得到: %v", err)
		}
		if len(got) != 1 || describeUnique(got[0]) != "o1 model=dup count=5" {
			t.Fatalf("既有行不得被改动、新行不得落库，实际: %v", got)
		}
	})
}

// heldTx 是一个开着的事务，用来挡住另一个事务的语句；测试结束时它若还没有提交就回滚。
type heldTx struct {
	tx       *gorm.DB
	finished bool
}

func beginHeld(t *testing.T, e *contractEnv) *heldTx {
	t.Helper()
	h := &heldTx{tx: e.db.Begin()}
	if h.tx.Error != nil {
		t.Fatalf("开启事务失败: %v", h.tx.Error)
	}
	t.Cleanup(func() {
		if !h.finished {
			h.tx.Rollback()
		}
	})
	return h
}

// upsertOutcome 是一次 Upsert 返回的行数与错误。
type upsertOutcome struct {
	applied int
	err     error
}

// damengTrxID 返回 tx 这个事务在达梦上的编号：事务已经写过数据，V$TRX 里恰有它一行。
func damengTrxID(t *testing.T, tx *gorm.DB) int64 {
	t.Helper()
	var ids []int64
	if err := tx.Raw("SELECT ID FROM V$TRX WHERE SESS_ID = SESSID()").Scan(&ids).Error; err != nil {
		t.Fatalf("取事务在达梦上的编号失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("V$TRX 里这个会话的事务应有 1 个，实际 %d 个", len(ids))
	}
	return ids[0]
}

// waitUntilBlockedBehind 等到有事务在等待 trxID 这个事务，返回是否等到了：每 200 毫秒查一次达梦的
// V$TRXWAIT，最长 15 秒。returned 关闭说明第二个事务的语句已经返回，它没有停在等待里，也就不再等。
func (e *contractEnv) waitUntilBlockedBehind(t *testing.T, trxID int64, returned <-chan struct{}) (blocked bool) {
	t.Helper()
	const interval, limit = 200 * time.Millisecond, 15 * time.Second
	deadline := time.Now().Add(limit)
	for {
		var waiting int64
		if err := e.db.Raw("SELECT COUNT(*) FROM V$TRXWAIT WHERE WAIT_FOR_ID = ?", trxID).Scan(&waiting).Error; err != nil {
			t.Fatalf("读 V$TRXWAIT 失败: %v", err)
		}
		if waiting > 0 {
			return true
		}
		select {
		case <-returned:
			return false
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 内没有事务在等待持有者的事务 %d", limit, trxID)
		}
	}
}

// upsertBehindHolder 在第二个事务里对一批行执行 Upsert，此时 holder 的事务挡着这一批。等第二个事务的
// 语句停在 holder 的锁上之后 holder 才提交，语句因此一定是在 holder 提交之前发出的。它的第一次执行
// 一经返回，结果就记入 first；随后在同一个事务里把同一批整批重做并提交，结果记入 redo。
func upsertBehindHolder(t *testing.T, e *contractEnv, spec dialect.UpsertSpec, holder *heldTx, rows []contractRow) (first, redo upsertOutcome) {
	t.Helper()
	batch := upsertBatch(t, e.db, &rows, spec)
	holderTrx := damengTrxID(t, holder.tx)
	started := make(chan struct{})
	returned := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	done := make(chan [2]upsertOutcome, 1)
	go func() {
		tx := e.db.Begin()
		if tx.Error != nil {
			done <- [2]upsertOutcome{{err: tx.Error}}
			return
		}
		close(started)
		var out [2]upsertOutcome
		out[0].applied, out[0].err = e.d.Upsert(tx, batch)
		close(returned)
		<-release
		if out[0].err == nil {
			out[1].applied, out[1].err = e.d.Upsert(tx, batch)
			if out[1].err == nil {
				out[1].err = tx.Commit().Error
			}
		}
		if out[0].err != nil || out[1].err != nil {
			tx.Rollback()
		}
		done <- out
	}()
	select {
	case <-started:
	case out := <-done:
		// 第二个事务没能开启，它的结果已经送出。
		t.Fatalf("开启第二个事务失败: %v", out[0].err)
	}
	// 从这里起判测试失败时先放行第二个事务，让它的 goroutine 走完。
	defer unblock()
	blocked := e.waitUntilBlockedBehind(t, holderTrx, returned)
	commitErr := holder.tx.Commit().Error
	holder.finished = true
	unblock()
	out := <-done
	if !blocked {
		t.Logf("第二个事务的语句在 holder 提交之前已经返回：返回 %d 行，错误 %v", out[0].applied, out[0].err)
	}
	if commitErr != nil {
		t.Fatalf("提交持有者的事务失败: %v", commitErr)
	}
	return out[0], out[1]
}

// rowsRecorder 记录 GORM 发出的最后一条语句报告的受影响行数。
type rowsRecorder struct {
	gormlogger.Interface
	rows int64
}

func (r *rowsRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	_, r.rows = fc()
}

// TestLiveDialectDamengApplied 守住达梦上语句报告的受影响行数：MERGE 在并发下不报错而少做，
// Upsert 返回的行数小于批里的行数，对方的事务提交之后同一个事务里整批重做返回批里的行数；
// 只插入的语句作用在已存在的行上时受影响行数是 0。
func TestLiveDialectDamengApplied(t *testing.T) {
	if kind := dialect.Kind(storetest.Current(t).Kind); kind != dialect.Dameng {
		t.Skipf("只适用于达梦，当前是 %s", kind)
	}
	e := openContract(t)
	overwrite := dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"text"}}

	t.Run("两个事务同时写同一个新键", func(t *testing.T) {
		e.clear(t)
		holder := beginHeld(t, e)
		// 持有者写入新键 k1，不提交。
		holderBatch := upsertBatch(t, e.db, &[]contractRow{freshRow("k1", nil)}, overwrite)
		if applied, err := e.d.Upsert(holder.tx, holderBatch); err != nil || applied != 1 {
			t.Fatalf("持有者写入 k1 失败: 返回 %d 行，错误 %v", applied, err)
		}
		once, redo := upsertBehindHolder(t, e, overwrite, holder, []contractRow{overwriteRow("k1", nil, "later"), overwriteRow("k2", nil, "later")})
		if once.err != nil || once.applied >= 2 {
			t.Fatalf("持有者提交之前发出的语句应不报错而返回的行数小于 2，实际返回 %d 行，错误 %v", once.applied, once.err)
		}
		if redo.err != nil || redo.applied != 2 {
			t.Fatalf("整批重做应返回批里的 2 行且不报错，实际返回 %d 行，错误 %v", redo.applied, redo.err)
		}
		// k1 是持有者写入的既有行，只换 text；k2 由重做整行插入，值取自传入的行。
		k1 := freshRow("k1", nil)
		k1.Text = "later"
		e.assertRows(t, e.load(t), k1, overwriteRow("k2", nil, "later"))
	})

	t.Run("同批里有一行被别的事务锁着", func(t *testing.T) {
		e.clear(t)
		e.upsertOK(t, []contractRow{freshRow("l1", nil), freshRow("l2", nil)}, overwrite)
		holder := beginHeld(t, e)
		// 持有者改了 l1 的 group 且不提交，这一行被它锁着；group 不在覆盖范围内。
		if err := holder.tx.Model(&contractRow{}).
			Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "l1"}).
			UpdateColumn("group", "locked").Error; err != nil {
			t.Fatalf("持有者改 l1 失败: %v", err)
		}
		once, redo := upsertBehindHolder(t, e, overwrite, holder, []contractRow{overwriteRow("l1", nil, "new"), overwriteRow("l2", nil, "new"), overwriteRow("l3", nil, "new")})
		if once.err != nil || once.applied >= 3 {
			t.Fatalf("持有者提交之前发出的语句应不报错而返回的行数小于 3，实际返回 %d 行，错误 %v", once.applied, once.err)
		}
		if redo.err != nil || redo.applied != 3 {
			t.Fatalf("整批重做应返回批里的 3 行且不报错，实际返回 %d 行，错误 %v", redo.applied, redo.err)
		}
		// l1、l2 是既有行，只换 text；l3 由重做整行插入，值取自传入的行。
		l1, l2 := freshRow("l1", nil), freshRow("l2", nil)
		l1.Group, l1.Text, l2.Text = "locked", "new", "new"
		e.assertRows(t, e.load(t), l1, l2, overwriteRow("l3", nil, "new"))
	})

	t.Run("只插入的语句作用在已存在的行上", func(t *testing.T) {
		e.clear(t)
		rows := []contractRow{freshRow("k1", nil)}
		e.insertIgnoreOK(t, &rows, "key")
		recorder := &rowsRecorder{Interface: gormlogger.Discard}
		batch := insertBatch(t, e.db, &rows, "key")
		if err := e.d.InsertIgnore(e.db.Session(&gorm.Session{Logger: recorder}), batch); err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		if recorder.rows != 0 {
			t.Fatalf("已存在行上的只插入语句报告受影响 %d 行，应为 0 行", recorder.rows)
		}
	})
}

// TestLiveDialectTruncate 守住清空表的语句：SQLite 发 DELETE FROM，其余发 TRUNCATE TABLE。
func TestLiveDialectTruncate(t *testing.T) {
	e := openContract(t)
	e.clear(t)
	if err := e.db.Create(&[]contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", int64Ptr(2))}).Error; err != nil {
		t.Fatalf("准备数据失败: %v", err)
	}
	if err := e.db.Create(&[]contractUniqueRow{{Key: "u1", Model: "m1", Count: int64Ptr(1)}}).Error; err != nil {
		t.Fatalf("准备数据失败: %v", err)
	}
	if err := e.db.Create(&[]contractCompositeRow{{Group: "g1", Model: "m1", Text: "a"}}).Error; err != nil {
		t.Fatalf("准备数据失败: %v", err)
	}
	for _, table := range []string{(&contractRow{}).TableName(), (&contractUniqueRow{}).TableName(), (&contractCompositeRow{}).TableName()} {
		if err := e.d.Truncate(e.db, table); err != nil {
			t.Fatalf("Truncate %s 失败: %v", table, err)
		}
	}
	models := []any{&contractRow{}, &contractUniqueRow{}, &contractCompositeRow{}}
	for i, model := range models {
		var n int64
		if err := e.db.Model(model).Count(&n).Error; err != nil {
			t.Fatalf("统计第 %d 张表失败: %v", i+1, err)
		}
		if n != 0 {
			t.Errorf("第 %d 张表清空后仍有 %d 行", i+1, n)
		}
	}
}

// TestLiveDialectQuote 守住各库的标识符引用：文本符合该库的规则，并且拼进语句后库能接受。
func TestLiveDialectQuote(t *testing.T) {
	e := openContract(t)
	e.clear(t)
	if err := e.db.Create(&[]contractRow{freshRow("k1", int64Ptr(1))}).Error; err != nil {
		t.Fatalf("准备数据失败: %v", err)
	}
	// 各库的引用符：反引号家族是反引号，双引号家族是双引号；内嵌的引用符写成两个。
	quote := `"`
	if e.kind == dialect.SQLite || e.kind == dialect.MySQL {
		quote = "`"
	}
	want := func(ident string) string {
		return quote + strings.ReplaceAll(ident, quote, quote+quote) + quote
	}
	for _, ident := range []string{"key", "group", "model", "a b", "t.c", "", `a"b`, "a`b"} {
		if got := e.d.Quote(ident); got != want(ident) {
			t.Errorf("Quote(%q) = %q，应为 %q", ident, got, want(ident))
		}
	}

	// 保留字列与表名用 Quote 的输出拼进语句，库必须认得。
	q := e.d.Quote
	query := "SELECT " + q("key") + ", " + q("group") + ", " + q("model") + " FROM " + q((&contractRow{}).TableName()) + " WHERE " + q("key") + " = ?"
	var got []contractRow
	if err := e.db.Raw(query, "k1").Scan(&got).Error; err != nil {
		t.Fatalf("用引用后的标识符查询失败: %v", err)
	}
	if len(got) != 1 || got[0].Key != "k1" || got[0].Group != "g" || got[0].Model != "m-k1" {
		t.Fatalf("用引用后的标识符查到的行不符: %+v", got)
	}

	// 内嵌引用符的标识符拼进语句，库必须把它当成一个标识符。
	embedded := q("a" + quote + "b")
	aliased := "SELECT COUNT(*) FROM (SELECT s." + embedded + " FROM (SELECT " + q("key") + " AS " + embedded + " FROM " + q((&contractRow{}).TableName()) + ") s) t"
	var n int64
	if err := e.db.Raw(aliased).Scan(&n).Error; err != nil {
		t.Fatalf("用内嵌引用符的标识符查询失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("用内嵌引用符的标识符查到 %d 行，应为 1 行", n)
	}
}

// TestLiveDialectStatementText 守住 Upsert 与 InsertIgnore 生成的语句文本：绑定值的个数等于
// 值的个数，文本与 testdata/<库>/<用例>.sql 的基线一致。
func TestLiveDialectStatementText(t *testing.T) {
	e := openContract(t)
	mainTable := (&contractRow{}).TableName()
	compositeKey := []string{"group", "model"}

	t.Run("upsert", func(t *testing.T) {
		rows := []contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", nil)}
		batch := upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name", "text"}})
		e.assertStatement(t, "upsert", len(batch.Rows)*len(batch.Columns), func(tx *gorm.DB) error {
			_, err := e.d.Upsert(tx, batch)
			return err
		})
	})
	t.Run("upsert_composite_key", func(t *testing.T) {
		rows := []contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", int64Ptr(2))}
		batch := upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: compositeKey, Overwrite: []string{"text"}})
		e.assertStatement(t, "upsert_composite_key", len(batch.Rows)*len(batch.Columns), func(tx *gorm.DB) error {
			_, err := e.d.Upsert(tx, batch)
			return err
		})
	})
	t.Run("insert_ignore", func(t *testing.T) {
		rows := []contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", int64Ptr(2))}
		batch := insertBatch(t, e.db, &rows, "key")
		e.assertStatement(t, "insert_ignore", len(batch.Rows)*len(batch.Columns), func(tx *gorm.DB) error {
			return e.d.InsertIgnore(tx, batch)
		})
	})
	t.Run("insert_ignore_composite_key", func(t *testing.T) {
		rows := []contractCompositeRow{{Group: "g1", Model: "m1", Text: "a"}, {Group: "g1", Model: "m2", Text: "中文"}}
		batch := insertBatch(t, e.db, &rows, compositeKey...)
		e.assertStatement(t, "insert_ignore_composite_key", len(batch.Rows)*len(batch.Columns), func(tx *gorm.DB) error {
			return e.d.InsertIgnore(tx, batch)
		})
	})
	t.Run("truncate", func(t *testing.T) {
		e.assertStatement(t, "truncate", 0, func(tx *gorm.DB) error {
			return e.d.Truncate(tx, mainTable)
		})
	})
}

// statementRecorder 记录 GORM 发出的语句文本，占位符原样保留、不代入值。GORM 每输出一条语句都先在
// 取文本的回调里调用日志器的 ParamsFilter，原始语句在那里取到。
type statementRecorder struct {
	gormlogger.Interface
	statements []string
}

func (r *statementRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	fc()
}

func (r *statementRecorder) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	r.statements = append(r.statements, sql)
	return sql, nil
}

// assertStatement 在 DryRun 会话上执行 run，断言它只发出一条语句、语句里的占位符恰有 placeholders 个，
// 再把语句文本与 testdata/<库>/<name>.sql 的基线比对。
func (e *contractEnv) assertStatement(t *testing.T, name string, placeholders int, run func(tx *gorm.DB) error) {
	t.Helper()
	recorder := &statementRecorder{Interface: gormlogger.Discard}
	if err := run(e.db.Session(&gorm.Session{DryRun: true, Logger: recorder})); err != nil {
		t.Fatalf("%s: 生成语句失败: %v", name, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("%s: 记录到 %d 条语句，应为 1 条：%q", name, len(recorder.statements), recorder.statements)
	}
	statement := recorder.statements[0]
	if n := len(bindPlaceholder.FindAllString(statement, -1)); n != placeholders {
		t.Errorf("%s: 语句里有 %d 个占位符，值有 %d 个：%s", name, n, placeholders, statement)
	}

	path := filepath.Join("testdata", string(e.kind), name+".sql")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) && os.Getenv("NOOKMUX_TEST_RECORD_BASELINE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("%s: 建 testdata 目录失败: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(statement+"\n"), 0o644); err != nil {
			t.Fatalf("%s: 写基线文件 %s 失败: %v", name, path, err)
		}
		t.Logf("已生成基线文件 %s", path)
		return
	}
	if err != nil {
		t.Fatalf("%s: 读取基线 %s 失败: %v", name, path, err)
	}
	if string(raw) != statement+"\n" {
		t.Errorf("%s: 语句文本与基线 %s 不一致，- 是基线、+ 是实际：\n%s", name, path, diffLines(string(raw), statement+"\n"))
	}
}

// diffLines 逐行比对两段多行文本，用 - 标出只在 want 里的行、+ 标出只在 got 里的行。
func diffLines(want, got string) string {
	a, b := strings.Split(strings.TrimRight(want, "\n"), "\n"), strings.Split(strings.TrimRight(got, "\n"), "\n")
	// common[i][j] 是 a[i:] 与 b[j:] 的最长公共子序列长度。
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}

	var out strings.Builder
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			i, j = i+1, j+1
		case common[i+1][j] >= common[i][j+1]:
			fmt.Fprintf(&out, "- %s\n", a[i])
			i++
		default:
			fmt.Fprintf(&out, "+ %s\n", b[j])
			j++
		}
	}
	for ; i < len(a); i++ {
		fmt.Fprintf(&out, "- %s\n", a[i])
	}
	for ; j < len(b); j++ {
		fmt.Fprintf(&out, "+ %s\n", b[j])
	}
	return out.String()
}

// TestLiveDialectTimeParam 守住时间参数经 GORM 句柄绑定：比较、聚合等通用写法不经过方言，
// 但各库都要接受绑定的时间值。
func TestLiveDialectTimeParam(t *testing.T) {
	e := openContract(t)
	e.clear(t)
	early, late, none := freshRow("k1", int64Ptr(1)), freshRow("k2", int64Ptr(2)), freshRow("k3", int64Ptr(3))
	early.SeenAt, late.SeenAt, none.SeenAt = &seenAt, &seenLater, nil
	if err := e.db.Create(&[]contractRow{early, late, none}).Error; err != nil {
		t.Fatalf("准备数据失败: %v", err)
	}
	var n int64
	if err := e.db.Model(&contractRow{}).Where("? <= ?", clause.Column{Name: "seen_at"}, seenAt).Count(&n).Error; err != nil {
		t.Fatalf("按时间参数查询失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("seen_at <= %s 的行数为 %d，应为 1", seenAt.Format(time.RFC3339), n)
	}
}
