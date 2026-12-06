package dbstore

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
	gormschema "gorm.io/gorm/schema"
)

// keyRuleRow 的唯一键覆盖四种来源：主键、整列上的唯一索引、unique 标签、带 where 条件的部分唯一索引；
// id 是整数主键，GORM 把它当成自增列。
type keyRuleRow struct {
	Id     int64  `gorm:"primaryKey"`
	Key    string `gorm:"column:key;not null;uniqueIndex:uk_key_rule_key"`
	Email  string `gorm:"column:email;not null;unique"`
	Code   string `gorm:"column:code;not null;uniqueIndex:uk_key_rule_code,where:status = 1"`
	Status int
}

// keyRuleNoPrimaryKeyRow 没有主键，唯一的唯一键是 code 上的唯一索引。
type keyRuleNoPrimaryKeyRow struct {
	Code string `gorm:"column:code;not null;uniqueIndex:uk_key_rule_nopk_code"`
	Note string
}

// keyRuleExpressionRow 的唯一索引一个建在表达式上，另一个带前缀长度。
type keyRuleExpressionRow struct {
	Id    int64  `gorm:"primaryKey"`
	Login string `gorm:"column:login;not null;uniqueIndex:uk_key_rule_login,expression:lower(login)"`
	Name  string `gorm:"column:name;not null;uniqueIndex:uk_key_rule_name,length:4"`
}

// keyRuleDB 打开一个内存 SQLite 库。
func keyRuleDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("打开内存 SQLite 失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// keyRuleSchema 解析 model 的 schema。
func keyRuleSchema(t *testing.T, model any) *gormschema.Schema {
	t.Helper()
	stmt := &gorm.Statement{DB: keyRuleDB(t)}
	if err := stmt.Parse(model); err != nil {
		t.Fatalf("解析模型失败: %v", err)
	}
	return stmt.Schema
}

// keyRuleSame 比较两个规范形态的取值，字节串按内容比。
func keyRuleSame(a, b any) bool {
	x, aBytes := a.([]byte)
	y, bBytes := b.([]byte)
	if aBytes || bBytes {
		return aBytes && bBytes && bytes.Equal(x, y)
	}
	return a == b
}

// keyRuleSign 把比较结果归成 -1、0、1。
func keyRuleSign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// TestCompareKeys Key 的比较规则：NULL 最小；[]byte 按字节序；时间按先后；多列按 Key 的顺序逐列比。
func TestCompareKeys(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)
	cases := []struct {
		name string
		a, b []any
		want int
	}{
		{"NULL 最小", []any{nil}, []any{int64(0)}, -1},
		{"NULL 小于空串", []any{nil}, []any{""}, -1},
		{"两个 NULL 相等", []any{nil}, []any{nil}, 0},
		{"布尔 false 小于 true", []any{false}, []any{true}, -1},
		{"整数按大小", []any{int64(-1)}, []any{int64(1)}, -1},
		{"无符号整数按大小", []any{uint64(1 << 63)}, []any{uint64(1<<63 + 1)}, -1},
		{"浮点数按大小", []any{1.5}, []any{2.5}, -1},
		{"时间按先后", []any{at}, []any{at.Add(time.Second)}, -1},
		{"同一时刻的两个时间相等", []any{at}, []any{at.In(time.FixedZone("东八区", 8*3600))}, 0},
		{"字符串按字典序", []any{"a"}, []any{"b"}, -1},
		{"只差大小写的字符串不相等", []any{"K1"}, []any{"k1"}, -1},
		{"字节串按字节序", []any{[]byte{1, 2}}, []any{[]byte{1, 3}}, -1},
		{"字节串是前缀时较短的在前", []any{[]byte{1}}, []any{[]byte{1, 0}}, -1},
		{"取值类别不同时按类别序", []any{true}, []any{[]byte{}}, -1},
		{"首列相同比下一列", []any{"a", int64(1)}, []any{"a", int64(2)}, -1},
		{"首列不同时以首列为准", []any{"a", int64(9)}, []any{"b", int64(1)}, -1},
		{"多列里 NULL 同样最小", []any{"a", nil}, []any{"a", int64(0)}, -1},
	}
	for _, c := range cases {
		if got := keyRuleSign(compareKeys(c.a, c.b)); got != c.want {
			t.Errorf("%s：比较 = %d, want %d", c.name, got, c.want)
		}
		if got := keyRuleSign(compareKeys(c.b, c.a)); got != -c.want {
			t.Errorf("%s：反过来比较 = %d, want %d", c.name, got, -c.want)
		}
	}
}

// TestKeyCode Key 的文本形态与比较规则一致：相等的 Key 文本相同、不同的 Key 文本不同；达梦的比较规则把
// 只差大小写或尾随空格的字符串看成同一个键，时间按微秒比较。
func TestKeyCode(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)
	sameInstant := time.Date(2026, 12, 1, 18, 20, 30, 0, time.FixedZone("东八区", 8*3600))
	cases := []struct {
		name string
		a, b []any
		fold bool
		same bool
	}{
		{"相等的 Key 文本相同", []any{"a", int64(1)}, []any{"a", int64(1)}, false, true},
		{"列的边界不歧义", []any{"ab", "c"}, []any{"a", "bc"}, false, false},
		{"NULL 与空串不同", []any{nil}, []any{""}, false, false},
		{"整数与同文本的字符串不同", []any{int64(1)}, []any{"1"}, false, false},
		{"布尔与同文本的字符串不同", []any{true}, []any{"true"}, false, false},
		{"同一时刻的两个时间相同", []any{at}, []any{sameInstant}, false, true},
		{"只差微秒以下尾数的两个时间是同一个键", []any{at.Add(123456789 * time.Nanosecond)}, []any{at.Add(123456 * time.Microsecond)}, false, true},
		{"差一微秒的两个时间不同", []any{at}, []any{at.Add(time.Microsecond)}, false, false},
		{"字节串带长度前缀", []any{[]byte("ab")}, []any{[]byte("abc")}, false, false},
		{"只差大小写的字符串", []any{"e001"}, []any{"E001"}, false, false},
		{"只差尾随空格的字符串", []any{"e001"}, []any{"e001 "}, false, false},
		{"达梦上只差大小写的字符串是同一个键", []any{"e001"}, []any{"E001"}, true, true},
		{"达梦上只差尾随空格的字符串是同一个键", []any{"e001"}, []any{"e001 "}, true, true},
		{"达梦上多列里逐列折叠", []any{"A", int64(1)}, []any{"a ", int64(1)}, true, true},
		{"达梦上整数与同文本的字符串仍是不同的键", []any{int64(1)}, []any{"1"}, true, false},
	}
	// 生产代码交出的是规范形态（见 normalizeKeyValue）的 Key，这里同样先换成规范形态。
	normalized := func(key []any) []any {
		t.Helper()
		result := make([]any, len(key))
		for i, value := range key {
			var err error
			if result[i], err = normalizeKeyValue(value); err != nil {
				t.Fatalf("Key 的取值 %#v 无法比较: %v", value, err)
			}
		}
		return result
	}
	for _, c := range cases {
		if same := keyCode(normalized(c.a), c.fold) == keyCode(normalized(c.b), c.fold); same != c.same {
			t.Errorf("%s：两个 Key 的文本是否相同 = %v, want %v", c.name, same, c.same)
		}
	}
}

// keyedValuer 是交给驱动一个固定值的 driver.Valuer。
type keyedValuer struct {
	value any
	err   error
}

func (v keyedValuer) Value() (driver.Value, error) { return v.value, v.err }

// TestNormalizeKeyValue Key 列取值的规范形态：指针取其指向的值，driver.Valuer 取它交给驱动的值，
// 空指针与空字节串是 NULL，时间截到微秒；不支持的类型报错。
func TestNormalizeKeyValue(t *testing.T) {
	five, three := 5, 3
	double := &three
	at := time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)
	valuerErr := errors.New("取值失败")
	cases := []struct {
		name  string
		value any
		want  any
	}{
		{"空接口", nil, nil},
		{"空指针", (*string)(nil), nil},
		{"指针", &five, int64(5)},
		{"指针的指针", &double, int64(3)},
		{"布尔", true, true},
		{"带符号整数统一成 int64", int8(-4), int64(-4)},
		{"int 统一成 int64", 12, int64(12)},
		{"无符号整数统一成 uint64", uint8(9), uint64(9)},
		{"浮点数统一成 float64", float32(1.5), 1.5},
		{"字符串", "k", "k"},
		{"时间", at, at},
		{"时间截到微秒", at.Add(123456789 * time.Nanosecond), at.Add(123456 * time.Microsecond)},
		{"空字节串是 NULL", []byte(nil), nil},
		{"非空字节串", []byte{1, 2}, []byte{1, 2}},
		{"driver.Valuer 取它交给驱动的值", keyedValuer{value: int64(7)}, int64(7)},
		{"值为 NULL 的 driver.Valuer", keyedValuer{value: nil}, nil},
	}
	for _, c := range cases {
		got, err := normalizeKeyValue(c.value)
		if err != nil {
			t.Errorf("%s：报错 %v", c.name, err)
			continue
		}
		if !keyRuleSame(got, c.want) {
			t.Errorf("%s：规范形态 = %#v, want %#v", c.name, got, c.want)
		}
	}
	// 字节数组不能绑定成参数，与切片不同，同样报错。
	for _, value := range []any{struct{}{}, map[string]any{}, []string{"a"}, [2]byte{3, 4}} {
		if _, err := normalizeKeyValue(value); err == nil {
			t.Errorf("%T：不支持的类型应报错", value)
		}
	}
	if _, err := normalizeKeyValue(keyedValuer{err: valuerErr}); !errors.Is(err, valuerErr) {
		t.Errorf("出错的 driver.Valuer 的错误 = %v, want 它自己的错误", err)
	}
}

// TestKeyedWriteValues 值的判定：实现了 clause.Expression 的取值与 clause.Column、clause.Table 是表达式；
// 绑定后是 NULL 的取值有空接口、空指针、值为 NULL 的 driver.Valuer 与空字节串。
func TestKeyedWriteValues(t *testing.T) {
	for _, value := range []any{clause.Expr{SQL: "DEFAULT"}, clause.Column{Name: "id"}, clause.Table{Name: "t"}} {
		if !isExpressionValue(value) {
			t.Errorf("%T 应是表达式", value)
		}
	}
	for _, value := range []any{nil, "k", int64(1), []byte{1}, (*string)(nil), keyedValuer{value: nil}} {
		if isExpressionValue(value) {
			t.Errorf("%#v 不是表达式", value)
		}
	}
	for _, value := range []any{nil, (*string)(nil), []byte(nil), keyedValuer{value: nil}} {
		if !isNullValue(value) {
			t.Errorf("%#v 绑定后应是 NULL", value)
		}
	}
	for _, value := range []any{"", int64(0), false, []byte{}, keyedValuer{value: int64(0)}} {
		if isNullValue(value) {
			t.Errorf("%#v 绑定后不是 NULL", value)
		}
	}
	// 无法比较的取值不该被当成 NULL 放过去。
	if isNullValue(struct{}{}) {
		t.Error("不支持类型的取值不应判成 NULL")
	}
}

// TestSameColumnSet 两组列名作为集合相等：与顺序无关，列数不同或有多余的列都不相等。
func TestSameColumnSet(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
		want bool
	}{
		{"顺序无关", []string{"b", "a"}, []string{"a", "b"}, true},
		{"完全相同", []string{"a"}, []string{"a"}, true},
		{"都为空", nil, []string{}, true},
		{"多一列", []string{"a"}, []string{"a", "b"}, false},
		{"列不同", []string{"a"}, []string{"b"}, false},
		{"重复的列不算相同", []string{"a", "a"}, []string{"a", "b"}, false},
	}
	for _, c := range cases {
		if got := sameColumnSet(c.a, c.b); got != c.want {
			t.Errorf("%s：sameColumnSet = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestFormatMissingKeys 缺失的 key 最多列出 20 个，超出时写明总数。
func TestFormatMissingKeys(t *testing.T) {
	rows := func(n int) []keyedRow {
		result := make([]keyedRow, n)
		for i := range result {
			result[i] = keyedRow{key: []any{fmt.Sprintf("k%02d", i)}}
		}
		return result
	}
	if got, want := formatMissingKeys(rows(2)), `("k00") ("k01")`; got != want {
		t.Errorf("缺 2 个 key 的文本 = %q, want %q", got, want)
	}
	if got := formatMissingKeys(nil); got != "" {
		t.Errorf("不缺 key 时的文本 = %q, want 空串", got)
	}
	got := formatMissingKeys(rows(25))
	if !strings.HasSuffix(got, `等 25 个`) || strings.Contains(got, "k20") || strings.Count(got, `("k`) != 20 {
		t.Errorf("缺 25 个 key 的文本 = %q, want 列出前 20 个并写明「等 25 个」", got)
	}
}

// TestNewSavepointNamesDiffer 保存点的名字带序号，调用之间不重复。
func TestNewSavepointNamesDiffer(t *testing.T) {
	seen := make(map[string]bool)
	for range 1000 {
		name := newSavepointName()
		if !strings.HasPrefix(name, "dbstore_sp") {
			t.Fatalf("保存点名字 = %q, want 以 dbstore_sp 起头", name)
		}
		if seen[name] {
			t.Fatalf("保存点名字 %q 重复出现", name)
		}
		seen[name] = true
	}
}

// TestUniqueKeysOfCachesPerModel 唯一键按模型类型缓存：同一个模型的两次调用拿到同一份结果，即使两次的
// schema 分属不同的连接。
func TestUniqueKeysOfCachesPerModel(t *testing.T) {
	first := uniqueKeysOf(keyRuleSchema(t, &keyRuleNoPrimaryKeyRow{}))
	second := uniqueKeysOf(keyRuleSchema(t, &keyRuleNoPrimaryKeyRow{}))
	if len(first) != 1 || len(second) != 1 || &first[0] != &second[0] {
		t.Errorf("同一个模型的两次调用拿到的唯一键 = %+v / %+v, want 同一份缓存结果", first, second)
	}
}

// TestSchemaUniqueKeys 模型的全部唯一键来自三处：主键、Class 为 UNIQUE 的索引、unique 标签；带 where 条件的
// 与带表达式、前缀长度的索引带着各自的标记。
func TestSchemaUniqueKeys(t *testing.T) {
	keys := schemaUniqueKeys(keyRuleSchema(t, &keyRuleRow{}))
	if len(keys) != 4 {
		t.Fatalf("keyRuleRow 的唯一键 = %+v, want 4 个", keys)
	}
	want := map[string]uniqueKey{
		"主键":                      {name: "主键", columns: []string{"id"}, primary: true},
		"uk_key_rule_key":         {name: "uk_key_rule_key", columns: []string{"key"}},
		"uk_key_rule_code":        {name: "uk_key_rule_code", columns: []string{"code"}, where: true},
		"uni_key_rule_rows_email": {name: "uni_key_rule_rows_email", columns: []string{"email"}},
	}
	for _, uk := range keys {
		expected, ok := want[uk.name]
		if !ok {
			t.Errorf("多出没有预料到的唯一键 %+v", uk)
			continue
		}
		if !sameColumnSet(uk.columns, expected.columns) || uk.primary != expected.primary || uk.where != expected.where ||
			uk.expression != expected.expression {
			t.Errorf("唯一键 %s = %+v, want %+v", uk.name, uk, expected)
		}
		delete(want, uk.name)
	}
	for name := range want {
		t.Errorf("没有解析出唯一键 %s", name)
	}

	if keys := schemaUniqueKeys(keyRuleSchema(t, &keyRuleNoPrimaryKeyRow{})); len(keys) != 1 || keys[0].primary ||
		!sameColumnSet(keys[0].columns, []string{"code"}) {
		t.Errorf("没有主键的模型的唯一键 = %+v, want 只有 code 上的唯一索引", keys)
	}

	marked := map[string]bool{}
	for _, uk := range schemaUniqueKeys(keyRuleSchema(t, &keyRuleExpressionRow{})) {
		marked[uk.name] = uk.expression
	}
	if !marked["uk_key_rule_login"] || !marked["uk_key_rule_name"] {
		t.Errorf("带表达式与前缀长度的唯一索引应带着标记：%v", marked)
	}
}

// TestResolveKeyFields Key 必须是全部主键列或某个完整唯一键的全部列，且每一列非空、不是自增列。
func TestResolveKeyFields(t *testing.T) {
	sch := keyRuleSchema(t, &keyRuleRow{})
	for _, key := range []string{"key", "email"} {
		if _, err := resolveKeyFields(sch, []string{key}); err != nil {
			t.Errorf("Key 取 %s 的错误 = %v, want 不报错", key, err)
		}
	}
	if _, err := resolveKeyFields(sch, []string{"id"}); err == nil || !strings.Contains(err.Error(), "是自增列，不能当 Key") {
		t.Errorf("整数主键当 Key 的错误 = %v, want 指出是自增列", err)
	}
	complete := "不是模型 keyRuleRow 的全部主键列，也不是它某个完整唯一键的全部列"
	for _, c := range []struct {
		name string
		key  []string
		want string
	}{
		{"Key 为空", nil, "Key 不能为空"},
		{"带 where 条件的部分唯一索引", []string{"code"}, "带 where 条件的部分唯一索引 uk_key_rule_code"},
		{"列不存在", []string{"nope"}, `Key 的列 "nope" 不是模型 keyRuleRow 的列`},
		{"列重复", []string{"key", "key"}, "Key 的列 key 重复"},
		{"多于唯一键的列", []string{"key", "email"}, "Key key, email " + complete},
		{"不在任何唯一键里的列", []string{"status"}, "Key 的列 status 可空，不能当 Key"},
	} {
		if _, err := resolveKeyFields(sch, c.key); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：错误 = %v, want 含 %q", c.name, err, c.want)
		}
	}

	// 没有主键的模型按它的唯一索引判。
	noPrimary := keyRuleSchema(t, &keyRuleNoPrimaryKeyRow{})
	if _, err := resolveKeyFields(noPrimary, []string{"code"}); err != nil {
		t.Errorf("没有主键的模型上 Key 取它的唯一索引：错误 = %v", err)
	}
	if _, err := resolveKeyFields(noPrimary, []string{"note"}); err == nil || !strings.Contains(err.Error(), "可空，不能当 Key") {
		t.Errorf("没有主键的模型上 Key 取普通列的错误 = %v, want 指出可空", err)
	}

	expression := keyRuleSchema(t, &keyRuleExpressionRow{})
	for column := range map[string]bool{"login": true, "name": true} {
		want := fmt.Sprintf("Key %s 对应的唯一索引 uk_key_rule_%s 带表达式或前缀长度，不是整列上的唯一键", column, column)
		if _, err := resolveKeyFields(expression, []string{column}); err == nil || err.Error() != want {
			t.Errorf("Key 取 %s 的错误 = %v, want %q", column, err, want)
		}
	}
}

// TestSelectKeysReadsWhileLocking 带 FOR UPDATE 取行时同样读回 key：MySQL 的核对与达梦的先锁键是同一个语句形态，
// 读回的 key 与表里的行对应，表里没有的 key 不在其中。
func TestSelectKeysReadsWhileLocking(t *testing.T) {
	db := keyRuleDB(t)
	if err := db.AutoMigrate(&keyRuleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("开启事务失败: %v", tx.Error)
	}
	t.Cleanup(func() { _ = tx.Rollback().Error })
	if err := tx.Create(&[]keyRuleRow{{Key: "b", Email: "b@example.com", Code: "1"}, {Key: "a", Email: "a@example.com", Code: "2"}}).Error; err != nil {
		t.Fatalf("写入两行失败: %v", err)
	}
	sch := keyRuleSchema(t, &keyRuleRow{})
	w := &keyedWrite{
		table: sch.Table, schema: sch, key: []string{"key"},
		keyFields: []*gormschema.Field{sch.FieldsByDBName["key"]}, keyIndex: []int{0},
	}
	rows := []keyedRow{{values: []any{"c"}}, {values: []any{"b"}}, {values: []any{"a"}}}
	for _, lock := range []bool{false, true} {
		keys, err := (&batchRunner{write: w, private: privateSession(tx)}).selectKeys(rows, lock)
		if err != nil {
			t.Fatalf("带锁 = %v 的取行失败: %v", lock, err)
		}
		if len(keys) != 2 || keys[0][0] == keys[1][0] {
			t.Fatalf("带锁 = %v 时取回的 key = %v, want a 与 b 各一次", lock, keys)
		}
		for _, key := range keys {
			if key[0] != "a" && key[0] != "b" {
				t.Errorf("带锁 = %v 时取回了表里没有的 key %v", lock, key)
			}
		}
	}
}

// timeKeyRow 的 Key 是一个非空的时间列，带唯一索引。
type timeKeyRow struct {
	Id int64     `gorm:"primaryKey"`
	At time.Time `gorm:"column:at;not null;uniqueIndex:uk_time_key_at"`
}

func (timeKeyRow) TableName() string { return "dbstore_time_key_rows" }

// TestNewKeyedWriteTruncatesTimeKeys 时间键截到微秒后绑定：Key 的时间取值带微秒以下的尾数时，绑定值与规范形态
// 都是截到微秒的时间，调用方的行不被改写。
func TestNewKeyedWriteTruncatesTimeKeys(t *testing.T) {
	db := keyRuleDB(t)
	if err := db.AutoMigrate(&timeKeyRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	d, err := dialect.For(dialect.SQLite)
	if err != nil {
		t.Fatalf("取 SQLite 方言失败: %v", err)
	}
	at := time.Date(2026, 12, 1, 10, 20, 30, 123456789, time.UTC)
	rows := []timeKeyRow{{At: at}}
	w, err := newKeyedWrite(db, d, &rows, []string{"at"}, false)
	if err != nil {
		t.Fatalf("解析按键写入失败: %v", err)
	}
	bound, ok := w.rows[0].values[w.keyIndex[0]].(time.Time)
	if !ok || bound.Nanosecond() != 123456000 {
		t.Errorf("Key 的时间取值绑定为 %v, want 截到微秒的 %v", w.rows[0].values[w.keyIndex[0]], at.Truncate(time.Microsecond))
	}
	if code, want := w.rows[0].code, keyCode([]any{at.Truncate(time.Microsecond)}, false); code != want {
		t.Errorf("Key 的文本形态 = %q, want 截到微秒的时间的形态 %q", code, want)
	}
	if !rows[0].At.Equal(at) {
		t.Errorf("调用方的行被改写：At = %v, want %v", rows[0].At, at)
	}
}

// TestPrivateSessionStartsWithoutError 私有实例与事务共用连接和上下文，Error 清成 nil；事务句柄自己的错误
// 不受影响，也不妨碍私有实例发语句；语句的错误只留在那一次执行派生出的实例上。
func TestPrivateSessionStartsWithoutError(t *testing.T) {
	db := keyRuleDB(t)
	if err := db.AutoMigrate(&keyRuleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("开启事务失败: %v", tx.Error)
	}
	t.Cleanup(func() { _ = tx.Rollback().Error })
	sticky := errors.New("事务句柄上已有的错误")
	_ = tx.AddError(sticky)

	private := privateSession(tx)
	if private.Error != nil {
		t.Errorf("私有实例的 Error = %v, want nil", private.Error)
	}
	if private.Statement.ConnPool != tx.Statement.ConnPool {
		t.Error("私有实例没有与事务共用连接")
	}
	if private.Statement.Context != tx.Statement.Context {
		t.Error("私有实例没有带上事务的上下文")
	}
	if !errors.Is(tx.Error, sticky) {
		t.Errorf("事务句柄的错误 = %v, want 仍是它自己的错误", tx.Error)
	}
	if err := tx.Exec("SELECT 1").Error; !errors.Is(err, sticky) {
		t.Errorf("带着错误的事务句柄上发语句的错误 = %v, want 被跳过并返回原来的错误", err)
	}
	if err := private.Exec("SELECT 1").Error; err != nil {
		t.Errorf("私有实例上发语句失败: %v", err)
	}
	if err := private.Exec("INSERT INTO ? (?) VALUES (1)", clause.Table{Name: "no_such_table"}, clause.Column{Name: "id"}).Error; err == nil {
		t.Fatal("写入不存在的表应报错")
	}
	if private.Error != nil {
		t.Errorf("出错的语句留在了私有实例上：%v", private.Error)
	}
	if err := private.Exec("SELECT 1").Error; err != nil {
		t.Errorf("出错的语句之后私有实例上的语句失败: %v", err)
	}
}
