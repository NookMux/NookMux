package dialect_test

// 按键写入语句在六个真实数据库上的用例，沿用 contract_live_test.go 的模型与环境，只测语句与绑定本身：值只经绑定落到各库
// （TestLiveDialectValueBinding），批的边缘形态（TestLiveDialectBatchEdges）。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	"github.com/godoes/gorm-kingbase/gokb"
	"github.com/jackc/pgx/v5/pgconn"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// valueMarker 是只出现在值里的记号：语句文本里不得出现它。
const valueMarker = "VALUEMARK"

// stmtRecorder 记录会话上发出的每条语句：占位符原样保留的文本与它报告的受影响行数。
type stmtRecorder struct {
	gormlogger.Interface
	statements []string
	rows       []int64
}

func (r *stmtRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, rows := fc()
	r.statements = append(r.statements, sql)
	r.rows = append(r.rows, rows)
}

func (r *stmtRecorder) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	return sql, nil
}

// runRecorded 在带上记录器的会话上执行 run，返回发出的语句文本、每条语句的受影响行数与 run 的错误。
func runRecorded(db *gorm.DB, run func(tx *gorm.DB) error) (stmts []string, rows []int64, err error) {
	rec := &stmtRecorder{Interface: gormlogger.Discard}
	err = run(db.Session(&gorm.Session{Logger: rec}))
	return rec.statements, rec.rows, err
}

// handBuiltColumns 是手工拼的批的列：contractRow 除自增主键以外的全部列。
var handBuiltColumns = []string{"raw", "key", "group", "model", "name", "count", "active", "seen_at", "text", "tags"}

// handBuiltAt 是手工拼的批里的时间值。
var handBuiltAt = time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)

// handBuiltBatch 手工拼一批值（不经模型取值），四行各一种形态：
// 可空列全是 typed nil（字节串是 []byte(nil)）、全是 untyped nil、全是非 NULL 的值类型、全是值类型的零值。
func handBuiltBatch(suffix string) dialect.UpsertBatch {
	return dialect.UpsertBatch{
		Table:   (&contractRow{}).TableName(),
		Columns: handBuiltColumns,
		Rows: [][]any{
			{[]byte(nil), "r1-" + suffix, "g", "m", (*string)(nil), (*int64)(nil), (*bool)(nil), (*time.Time)(nil), valueMarker + "-text1", nil},
			{nil, "r2-" + suffix, "g", "m", nil, nil, nil, nil, valueMarker + "-text2", nil},
			{[]byte(valueMarker + "-bytes"), "r3-" + suffix, "g", "m", valueMarker + "-name3", int64(987654321), true, handBuiltAt, strings.Repeat(valueMarker+"-long", 3), "[\"" + valueMarker + "-json3\"]"},
			{[]byte{}, "r4-" + suffix, "g", "m", "", int64(0), false, handBuiltAt, "", "[]"},
		},
		Spec: dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name", "text", "tags"}},
	}
}

// nullFlags 是一行里各可空列是否为 NULL（1 是，0 否），由 SQL 判定。
type nullFlags struct {
	Raw, Name, Count, Active, SeenAt, Tags int
}

// assertNoValueInText 断言语句文本里不含 needles 里的任何一个。
func assertNoValueInText(t *testing.T, statement string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if strings.Contains(statement, n) {
			t.Errorf("语句文本里出现了值 %q: %s", n, statement)
		}
	}
}

// sqlStateOf 取出 err 的错误链上 PostgreSQL 系驱动错误的 SQLSTATE；没有时返回空串。
func sqlStateOf(kind dialect.Kind, err error) string {
	switch kind {
	case dialect.PostgreSQL:
		var e *pgconn.PgError
		if errors.As(err, &e) {
			return string(e.Code)
		}
	case dialect.OpenGauss:
		var e *ogpq.Error
		if errors.As(err, &e) {
			return string(e.Code)
		}
	case dialect.Kingbase:
		var e *gokb.Error
		if errors.As(err, &e) {
			return string(e.Code)
		}
	}
	return ""
}

// assertNothingApplied 断言出错的调用返回 0 行，表里没有行。
func assertNothingApplied(t *testing.T, applied int, rows []contractRow) {
	t.Helper()
	if applied != 0 {
		t.Errorf("出错时应返回 0 行，实际 %d 行", applied)
	}
	for _, r := range rows {
		t.Errorf("出错后表里不应有行，实际有：%s", describe(r))
	}
}

// TestLiveDialectValueBinding 守住值只经绑定落到各库：按唯一键写入或覆盖与只插入两种语句里，
// []byte、nil、typed nil、time.Time、bool、整数、字符串都按原值落库，语句文本里没有任何值；
// DryRun 取到的文本与实际发出的文本一致。
func TestLiveDialectValueBinding(t *testing.T) {
	e := openContract(t)
	table := (&contractRow{}).TableName()
	og, kb, lite := e.kind == dialect.OpenGauss, e.kind == dialect.Kingbase, e.kind == dialect.SQLite

	nulls := func(key string) nullFlags {
		t.Helper()
		// isNull 给出一列是否为 NULL 的判断表达式：1 表示为 NULL，否则为 0。
		isNull := func(column string) clause.Expression {
			return dbstore.Expr("CASE WHEN ? IS NULL THEN 1 ELSE 0 END", clause.Column{Name: column})
		}
		aliased := func(column string) clause.Expression {
			return dbstore.Expr("? AS ?", isNull(column), clause.Column{Name: column})
		}
		var got nullFlags
		err := e.db.Raw("SELECT ?, ?, ?, ?, ?, ? FROM ? WHERE ? = ?",
			aliased("raw"), aliased("name"), aliased("count"), aliased("active"), aliased("seen_at"), aliased("tags"),
			clause.Table{Name: table}, clause.Column{Name: "key"}, key).Scan(&got).Error
		if err != nil {
			t.Fatalf("判 %s 的 NULL 失败: %v", key, err)
		}
		return got
	}
	// 按库的存取差异：
	//   - []byte(nil)：SQLite 与 openGauss 存成空串（raw IS NULL 为假），其余四库存成 NULL；
	//     经模型读回时 NULL 与空串都是 nil 切片，只有 openGauss 读回非 nil 的空串。
	//   - 非 nil 的空字节串：金仓存成 NULL，其余五库存成空串；SQLite 经模型读回是 nil 切片。
	typedNilRawIsNull := !lite && !og
	rawOfTypedNil, rawOfEmpty := []byte(nil), []byte{}
	if og {
		rawOfTypedNil = []byte{}
	}
	if kb || lite {
		rawOfEmpty = nil
	}
	// expect 给出四行首写后的期望；overwritten 为真时覆盖范围内的三列是第二组值。
	expect := func(suffix string, overwritten bool) []contractRow {
		rows := []contractRow{
			{Raw: rawOfTypedNil, Key: "r1-" + suffix, Group: "g", Model: "m", Text: valueMarker + "-text1"},
			{Key: "r2-" + suffix, Group: "g", Model: "m", Text: valueMarker + "-text2"},
			{Raw: []byte(valueMarker + "-bytes"), Key: "r3-" + suffix, Group: "g", Model: "m", Name: stringPtr(valueMarker + "-name3"), Count: int64Ptr(987654321),
				Active: boolPtr(true), SeenAt: &handBuiltAt, Text: strings.Repeat(valueMarker+"-long", 3), Tags: []string{valueMarker + "-json3"}},
			{Raw: rawOfEmpty, Key: "r4-" + suffix, Group: "g", Model: "m", Name: stringPtr(""), Count: int64Ptr(0), Active: boolPtr(false), SeenAt: &handBuiltAt,
				Text: "", Tags: []string{}},
		}
		if overwritten {
			for i := range rows {
				rows[i].Name, rows[i].Text, rows[i].Tags = stringPtr(valueMarker+"-new"), valueMarker+"-newtext", []string{valueMarker + "-newjson"}
			}
		}
		return rows
	}
	// assertState 断言四行的读回值与 NULL 判定都等于期望。
	assertState := func(suffix string, overwritten bool) {
		t.Helper()
		want := expect(suffix, overwritten)
		got := e.load(t)
		if len(got) != len(want) {
			t.Fatalf("表里有 %d 行，应为 %d 行", len(got), len(want))
		}
		for i := range want {
			if actual, expected := describe(got[i]), describe(want[i]); actual != expected {
				t.Errorf("第 %d 行不符:\n 实际: %s\n 期望: %s", i+1, actual, expected)
			}
		}
		typedNil := nullFlags{Count: 1, Active: 1, SeenAt: 1}
		if typedNilRawIsNull {
			typedNil.Raw = 1
		}
		if !overwritten {
			typedNil.Name, typedNil.Tags = 1, 1
		}
		untypedNil := nullFlags{Raw: 1, Count: 1, Active: 1, SeenAt: 1}
		if !overwritten {
			untypedNil.Name, untypedNil.Tags = 1, 1
		}
		empty := nullFlags{}
		if kb {
			empty.Raw = 1
		}
		for key, want := range map[string]nullFlags{
			"r1-" + suffix: typedNil,
			"r2-" + suffix: untypedNil,
			"r3-" + suffix: {},
			"r4-" + suffix: empty,
		} {
			if got := nulls(key); got != want {
				t.Errorf("%s 的 NULL 判定是 %+v，应为 %+v", key, got, want)
			}
		}
	}

	batch := handBuiltBatch("a")
	marks := []string{valueMarker, "987654321", "r1-a", "r2-a", "r3-a", "r4-a", "2026-12"}
	stmts, _, err := runRecorded(e.db, func(tx *gorm.DB) error {
		_, err := e.d.Upsert(tx, batch)
		return err
	})
	if err != nil {
		t.Fatalf("首写失败: %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("首写应发出 1 条语句，实际 %d 条", len(stmts))
	}
	assertNoValueInText(t, stmts[0], marks...)
	assertState("a", false)

	// 覆盖：覆盖范围内的三列换成另一组值；覆盖范围外的列（含 raw）保持首写的值。
	again := handBuiltBatch("a")
	for _, row := range again.Rows {
		row[4], row[8], row[9] = valueMarker+"-new", valueMarker+"-newtext", "[\""+valueMarker+"-newjson\"]"
	}
	stmts, _, err = runRecorded(e.db, func(tx *gorm.DB) error {
		_, err := e.d.Upsert(tx, again)
		return err
	})
	if err != nil {
		t.Fatalf("覆盖失败: %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("覆盖应发出 1 条语句，实际 %d 条", len(stmts))
	}
	assertNoValueInText(t, stmts[0], marks...)
	assertState("a", true)

	// 只插入：首写整批；再发一批 Key 相同、其余列全都不同的行，既有行一行都不变。
	e.clear(t)
	insert := handBuiltBatch("c")
	ibatch := dialect.InsertBatch{Table: insert.Table, Columns: insert.Columns, Rows: insert.Rows, Key: []string{"key"}}
	cMarks := []string{valueMarker, "987654321", "r1-c", "r2-c", "r3-c", "r4-c", "2026-12"}
	stmts, _, err = runRecorded(e.db, func(tx *gorm.DB) error {
		return e.d.InsertIgnore(tx, ibatch)
	})
	if err != nil {
		t.Fatalf("只插入失败: %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("只插入应发出 1 条语句，实际 %d 条", len(stmts))
	}
	assertNoValueInText(t, stmts[0], cMarks...)
	assertState("c", false)
	ignored := handBuiltBatch("c")
	for _, row := range ignored.Rows {
		row[0], row[2], row[3], row[5], row[6], row[7] = []byte("changed"), "changed", "changed", int64(-1), true, handBuiltAt.Add(time.Hour)
		row[4], row[8], row[9] = "changed", "changed", "changed"
	}
	stmts, _, err = runRecorded(e.db, func(tx *gorm.DB) error {
		return e.d.InsertIgnore(tx, dialect.InsertBatch{Table: ignored.Table, Columns: ignored.Columns, Rows: ignored.Rows, Key: []string{"key"}})
	})
	if err != nil || len(stmts) != 1 {
		t.Fatalf("已存在行上的只插入：发出 %d 条语句，错误 %v", len(stmts), err)
	}
	assertState("c", false)

	// DryRun 文本与实际发出的文本一致。
	e.clear(t)
	rows := []contractRow{freshRow("k1", int64Ptr(1)), freshRow("k2", nil)}
	up := upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name", "text"}})
	ign := insertBatch(t, e.db, &rows, "key")
	runs := []struct {
		name string
		run  func(tx *gorm.DB) error
	}{
		{"upsert", func(tx *gorm.DB) error {
			_, err := e.d.Upsert(tx, up)
			return err
		}},
		{"insert_ignore", func(tx *gorm.DB) error {
			return e.d.InsertIgnore(tx, ign)
		}},
		{"truncate", func(tx *gorm.DB) error {
			return e.d.Truncate(tx, table)
		}},
	}
	for _, c := range runs {
		execStmts, _, execErr := runRecorded(e.db, c.run)
		dryStmts, _, dryErr := runRecorded(e.db.Session(&gorm.Session{DryRun: true}), c.run)
		if execErr != nil || dryErr != nil {
			t.Fatalf("%s: 执行的错误 %v，DryRun 的错误 %v", c.name, execErr, dryErr)
		}
		if len(execStmts) != 1 || len(dryStmts) != 1 {
			t.Fatalf("%s: 执行发出 %d 条，DryRun 发出 %d 条，应各为 1 条", c.name, len(execStmts), len(dryStmts))
		}
		if execStmts[0] != dryStmts[0] {
			t.Fatalf("%s: 实际发出的文本与 DryRun 文本不一致\n 实际: %s\n DryRun: %s", c.name, execStmts[0], dryStmts[0])
		}
	}
}

// TestLiveDialectBatchEdges 守住批的边缘形态。只看批自身就能判定的——Overwrite 含 Key 列、Key 与
// Overwrite 里的重复列、列重复与空列名、取值是表达式——方言层在碰到数据库之前报错，六库一致。要看表结构
// 或批里的值才能判定的——批内 Key 重复、Key 不是唯一键——方言层事先拦不住，各库的结局不同，按库断言返回
// 的错误、按键写入或覆盖语句返回的行数与表里留下的行。
func TestLiveDialectBatchEdges(t *testing.T) {
	e := openContract(t)
	overwrite := dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"name", "text"}}

	// rejected 断言一批在碰到数据库之前被方言层拒绝：返回 0 行与包含 want 的错误，没有发出语句，表里没有行。
	rejected := func(t *testing.T, name, want string, run func(tx *gorm.DB) (int, error)) {
		t.Helper()
		e.clear(t)
		var applied int
		stmts, _, err := runRecorded(e.db, func(tx *gorm.DB) error {
			var err error
			applied, err = run(tx)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: 应报包含 %q 的错误，实际返回 %d 行，错误 %v", name, want, applied, err)
		}
		if applied != 0 {
			t.Errorf("%s: 出错时应返回 0 行，实际 %d 行", name, applied)
		}
		if len(stmts) != 0 {
			t.Errorf("%s: 不应发出语句，实际发出 %d 条：%q", name, len(stmts), stmts)
		}
		if got := e.load(t); len(got) != 0 {
			t.Errorf("%s: 表里不应有行，实际 %d 行", name, len(got))
		}
	}

	t.Run("批内 Key 重复的 Upsert", func(t *testing.T) {
		e.clear(t)
		first, second := freshRow("d1", int64Ptr(1)), freshRow("d1", int64Ptr(2))
		first.Text, second.Text = "first", "second"
		applied, err := e.upsert(t, []contractRow{first, second}, overwrite)
		switch e.kind {
		case dialect.SQLite, dialect.MySQL:
			// 同一条语句里后一行覆盖前一行写入的行：返回 nil 与批里的行数，表里只有 d1 一行，覆盖列是后一行的值。
			if err != nil {
				t.Fatalf("%s 应返回 nil，实际错误 %v", e.kind, err)
			}
			if applied != 2 {
				t.Errorf("%s 应返回批里的行数 2，实际返回 %d 行", e.kind, applied)
			}
			want := first
			want.Text = second.Text
			e.assertRows(t, e.load(t), want)
		case dialect.Dameng:
			// 两行对既有数据都不匹配、都要插入，第二行撞上第一行的键：返回唯一键冲突，表里没有行。
			if !dbstore.IsUniqueViolation(err) {
				t.Fatalf("应返回唯一键冲突，实际返回 %d 行，错误 %v", applied, err)
			}
			assertNothingApplied(t, applied, e.load(t))
		default:
			// PostgreSQL 系不允许一条语句把同一行改两次：SQLSTATE 21000，表里没有行。
			if got := sqlStateOf(e.kind, err); got != "21000" {
				t.Fatalf("%s 应报 SQLSTATE 21000，实际 %q（返回 %d 行，错误 %v）", e.kind, got, applied, err)
			}
			assertNothingApplied(t, applied, e.load(t))
		}
	})

	t.Run("批内 Key 重复的只插入", func(t *testing.T) {
		e.clear(t)
		first, second := freshRow("d1", int64Ptr(1)), freshRow("d1", int64Ptr(2))
		first.Text, second.Text = "first", "second"
		err := e.insertIgnore(t, &[]contractRow{first, second}, "key")
		if e.kind == dialect.Dameng {
			// 两行对既有数据都不匹配、都要插入，第二行撞上第一行的键：返回唯一键冲突，表里没有行。
			if !dbstore.IsUniqueViolation(err) {
				t.Fatalf("应返回唯一键冲突，实际错误 %v", err)
			}
			for _, r := range e.load(t) {
				t.Errorf("出错后表里不应有行，实际有：%s", describe(r))
			}
			return
		}
		// 同键的第二行被跳过：返回 nil，表里只有 d1 一行，是第一行的值。
		if err != nil {
			t.Fatalf("%s 应返回 nil，实际错误 %v", e.kind, err)
		}
		e.assertRows(t, e.load(t), first)
	})

	t.Run("Overwrite 含 Key 列", func(t *testing.T) {
		rejected(t, "Overwrite 含 Key 列", `覆盖列 "key" 同时是唯一键 Key 的列`, func(tx *gorm.DB) (int, error) {
			rows := []contractRow{overwriteRow("k1", stringPtr("new"), "new"), freshRow("n1", int64Ptr(1))}
			return e.d.Upsert(tx, upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"key", "text"}}))
		})
	})

	t.Run("Key 不是唯一键", func(t *testing.T) {
		e.clear(t)
		rows := []contractRow{freshRow("u1", nil), freshRow("u2", nil)}
		rows[0].Group, rows[1].Group = "same", "same"
		e.upsertOK(t, rows, overwrite)
		applied, err := e.upsert(t, []contractRow{{Group: "same", Text: "X"}}, dialect.UpsertSpec{Key: []string{"group"}, Overwrite: []string{"text"}})
		switch e.kind {
		case dialect.MySQL:
			// group 上没有唯一索引，这一行不与任何行冲突、按插入处理：返回 nil 与批里的行数，多出一行 key 为空串的
			// 行；既有的两行不变。
			if err != nil {
				t.Fatalf("MySQL 应返回 nil，实际错误 %v", err)
			}
			if applied != 1 {
				t.Errorf("MySQL 应返回批里的行数 1，实际返回 %d 行", applied)
			}
			want := append([]contractRow{{Group: "same", Text: "X"}}, rows...)
			e.assertRows(t, e.load(t), want...)
		case dialect.Dameng:
			// MERGE 把 Key 命中的两行都改了，落库行数超过批里的行数，方言层报错；语句已经执行，两行都已改写。
			if err == nil || !strings.Contains(err.Error(), "MERGE 落库 2 行，超过这一批的 1 行") {
				t.Fatalf("达梦应报落库行数超过批里的行数，实际落库 %d 行，错误 %v", applied, err)
			}
			if applied != 0 {
				t.Errorf("出错时应返回 0 行，实际 %d 行", applied)
			}
			want := []contractRow{rows[0], rows[1]}
			want[0].Text, want[1].Text = "X", "X"
			e.assertRows(t, e.load(t), want...)
		default:
			// SQLite 与 PostgreSQL 系的数据库要求 Key 对应一个唯一约束，没有就拒绝这条语句：返回 0 行，既有的两行不变。
			if err == nil || applied != 0 {
				t.Fatalf("%s 应报错并返回 0 行，实际返回 %d 行，错误 %v", e.kind, applied, err)
			}
			if e.kind == dialect.SQLite {
				if !strings.Contains(err.Error(), "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint") {
					t.Fatalf("SQLite 应报 ON CONFLICT 子句没有匹配的唯一约束，实际 %v", err)
				}
			} else if got := sqlStateOf(e.kind, err); got != "42P10" {
				t.Fatalf("%s 应报 SQLSTATE 42P10，实际 %q（错误 %v）", e.kind, got, err)
			}
			e.assertRows(t, e.load(t), rows...)
		}
	})

	t.Run("Key 与 Overwrite 里的重复列", func(t *testing.T) {
		rows := []contractRow{freshRow("k1", int64Ptr(1))}
		rejected(t, "Key=[key key]", `列 "key" 在 Key 里重复`, func(tx *gorm.DB) (int, error) {
			return e.d.Upsert(tx, upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: []string{"key", "key"}, Overwrite: []string{"text"}}))
		})
		rejected(t, "Overwrite=[text text]", `列 "text" 在 Overwrite 里重复`, func(tx *gorm.DB) (int, error) {
			return e.d.Upsert(tx, upsertBatch(t, e.db, &rows, dialect.UpsertSpec{Key: []string{"key"}, Overwrite: []string{"text", "text"}}))
		})
	})

	t.Run("列重复与空列名", func(t *testing.T) {
		table := (&contractRow{}).TableName()
		insert := func(columns ...string) func(tx *gorm.DB) (int, error) {
			return func(tx *gorm.DB) (int, error) {
				return 0, e.d.InsertIgnore(tx, dialect.InsertBatch{Table: table, Columns: columns, Rows: [][]any{make([]any, len(columns))}, Key: []string{"key"}})
			}
		}
		rejected(t, "列重复", `列 "key" 在批里出现了多次`, insert("key", "text", "key"))
		rejected(t, "空列名", "第 2 个列名是空的", insert("key", ""))
	})

	t.Run("取值是表达式的批", func(t *testing.T) {
		// 批里一部分行带着自增主键的显式值时，GORM 给其余行在主键列上取的值是 DEFAULT 表达式。
		withID := []contractRow{freshRow("k1", int64Ptr(1))}
		withID[0].ID = 7
		batch := upsertBatch(t, e.db, &withID, overwrite)
		if last := batch.Columns[len(batch.Columns)-1]; last != "id" {
			t.Fatalf("批的最后一列应为 id，实际 %s", last)
		}
		plain := append([]any{}, batch.Rows[0]...)
		for i, column := range batch.Columns {
			if column == "key" {
				plain[i] = "k2"
			} else if column == "id" {
				plain[i] = clause.Expr{SQL: "DEFAULT"}
			}
		}
		batch.Rows = [][]any{batch.Rows[0], plain}
		const want = "第 2 行第 11 列的取值是表达式，只能绑定值"
		rejected(t, "Upsert", want, func(tx *gorm.DB) (int, error) {
			return e.d.Upsert(tx, batch)
		})
		rejected(t, "InsertIgnore", want, func(tx *gorm.DB) (int, error) {
			return 0, e.d.InsertIgnore(tx, dialect.InsertBatch{Table: batch.Table, Columns: batch.Columns, Rows: batch.Rows, Key: []string{"key"}})
		})
	})

	t.Run("带 schema 的表名", func(t *testing.T) {
		// Quote 把 a.b 当成一个标识符引用，带 schema 的表名在六个库上都找不到表。
		table := (&contractRow{}).TableName()
		owner := ""
		probe := "SELECT current_schema()"
		switch e.kind {
		case dialect.SQLite:
			owner = "main"
		case dialect.MySQL:
			probe = "SELECT DATABASE()"
		case dialect.Dameng:
			probe = "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL"
		}
		if owner == "" {
			if err := e.db.Raw(probe).Scan(&owner).Error; err != nil {
				t.Fatalf("取当前 schema 失败: %v", err)
			}
		}
		quote, qualified := e.d.Quote("")[0:1], owner+"."+table
		if got := e.d.Quote(qualified); got != quote+qualified+quote {
			t.Errorf("Quote(%q) = %q，应为 %q", qualified, got, quote+qualified+quote)
		}
		err := e.d.Truncate(e.db, qualified)
		if err == nil {
			t.Errorf("%s: Quote 把 %q 引用成 %s，带 schema 的表名本应找不到表", e.kind, qualified, e.d.Quote(qualified))
		}
	})
}
