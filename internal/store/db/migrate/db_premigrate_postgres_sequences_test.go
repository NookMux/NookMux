package dbmigrate

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件不连数据库，固定迁移作业末尾修复 PostgreSQL 系目标库自增序列的行为（resetPostgresOwnedSequences）：
//   - 列出并重置的只有应用表名清单 legacyAppTables 里在连接的当前模式中存在的表所拥有的序列，当前模式里不属于本应用的表
//     既不读取也不改动，别的模式里的序列不动（TestListPostgresOwnedSequencesListsGivenTablesOfSchema、
//     TestResetPostgresOwnedSequencesSetsSequencesToColumnMax）；
//   - 取最大值的查询与设置序列的语句里，限定名由模式名、表名与序列名各自加双引号拼成
//     （TestResetOnePostgresOwnedSequenceQuotesIdentifiers）；
//   - 连接的当前模式为空时返回错误，不设置任何序列（TestResetPostgresOwnedSequencesRejectsEmptyCurrentSchema）；
//   - 迁移作业里的这一步（resetPGFamilyTargetSequences）只对 PostgreSQL 系执行，出错时返回的错误与迁移记录里的信息
//     写明出错的序列与原因（TestResetPGFamilyTargetSequencesRunsOnlyOnPostgreSQLFamily、
//     TestResetPGFamilyTargetSequencesReportsFailures）。
//
// PostgreSQL 系的连接用内存 SQLite 库充当，见 openSequenceTestDB。

// sequenceTestDBSeq 给每个充当 PostgreSQL 系目标库的内存 SQLite 库一个不同的名字。
var sequenceTestDBSeq atomic.Int64

// issuedStatement 是在充当 PostgreSQL 系目标库的连接上下发的一条原生语句：语句文本（占位符未代入）与绑定参数。
type issuedStatement struct {
	SQL  string
	Vars []any
}

// sequenceRecorder 按先后记下一个充当 PostgreSQL 系目标库的连接上下发的原生语句（issuedStatement），记的是替代写法
// 生效之前的语句。
type sequenceRecorder struct {
	issued    []issuedStatement
	setvalErr error
}

// openSequenceTestDB 打开一个内存 SQLite 库充当 PostgreSQL 系的迁移目标库，currentSchema 是这个连接的当前模式（nil
// 表示当前模式为空）；返回连接与记下下发语句的 sequenceRecorder。连接上的两条 PostgreSQL 语句换成 SQLite 能执行的
// 写法：SELECT current_schema() 返回 currentSchema（SQLite 没有这个函数），SELECT setval(?::regclass, ?, ?) 不执行。
// 其余语句原样执行：列出序列的查询读 seedSequenceCatalog 建出的目录表，取最大值的查询读库里的表。连接池只留一条
// 连接，用例经 ATTACH 挂上的模式在之后的语句里可见。
func openSequenceTestDB(t *testing.T, currentSchema any) (*gorm.DB, *sequenceRecorder) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:sequence-test-%d?mode=memory&cache=shared", sequenceTestDBSeq.Add(1))), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取出 SQLite 的连接池失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	rec := &sequenceRecorder{}
	shim := func(tx *gorm.DB) {
		rec.issued = append(rec.issued, issuedStatement{SQL: tx.Statement.SQL.String(), Vars: slices.Clone(tx.Statement.Vars)})
		switch sql := tx.Statement.SQL.String(); {
		case strings.Contains(sql, "current_schema()"):
			tx.Statement.SQL.Reset()
			tx.Statement.SQL.WriteString("SELECT ?")
			tx.Statement.Vars = []any{currentSchema}
		case strings.HasPrefix(sql, "SELECT setval("):
			tx.Statement.SQL.Reset()
			tx.Statement.SQL.WriteString("SELECT 1")
			tx.Statement.Vars = nil
			if rec.setvalErr != nil {
				_ = tx.AddError(rec.setvalErr)
				rec.setvalErr = nil
			}
		}
	}
	// 取当前模式与取最大值经 Row 执行，设置序列经 Raw 执行：两条回调链各登记一次。
	const name = "test:postgres_family_shim"
	if err := db.Callback().Row().Before("gorm:row").Register(name, shim); err != nil {
		t.Fatalf("登记取当前模式的替代写法失败: %v", err)
	}
	if err := db.Callback().Raw().Before("gorm:raw").Register(name, shim); err != nil {
		t.Fatalf("登记设置序列的替代写法失败: %v", err)
	}
	return db, rec
}

// takeIssued 返回到目前为止下发的原生语句，并清空记录。
func (r *sequenceRecorder) takeIssued() []issuedStatement {
	issued := r.issued
	r.issued = nil
	return issued
}

// failNextSetval 让下一条设置序列的语句以 errTargetFault 失败。
func (r *sequenceRecorder) failNextSetval() {
	r.setvalErr = errTargetFault
}

// setvalCallText 是设置序列的语句文本，三个占位符依次绑定序列的限定名、设置成的值与序列是否已经取过值。
const setvalCallText = "SELECT setval(?::regclass, ?, ?)"

// setvalCall 是一次设置序列的调用：序列的限定名、设置成的值，以及序列是否已经取过值。
type setvalCall struct {
	Name     string
	Value    int64
	IsCalled bool
}

// setvalCalls 按先后给出 issued 里设置序列的调用。
func setvalCalls(t *testing.T, issued []issuedStatement) []setvalCall {
	t.Helper()

	var calls []setvalCall
	for _, stmt := range issued {
		if !strings.HasPrefix(stmt.SQL, "SELECT setval(") {
			continue
		}
		if stmt.SQL != setvalCallText || len(stmt.Vars) != 3 {
			t.Fatalf("设置序列的语句 = %q，绑定参数 = %v，want 语句 %q 与三个绑定参数", stmt.SQL, stmt.Vars, setvalCallText)
		}
		name, _ := stmt.Vars[0].(string)
		value, valueOK := stmt.Vars[1].(int64)
		isCalled, isCalledOK := stmt.Vars[2].(bool)
		if !valueOK || !isCalledOK {
			t.Fatalf("设置序列 %s 的绑定参数 = %v，want 限定名、int64 的值与是否取过值", name, stmt.Vars)
		}
		calls = append(calls, setvalCall{Name: name, Value: value, IsCalled: isCalled})
	}
	return calls
}

// requireSetvalCalls 断言 issued 里设置序列的调用与 want 逐项相同。
func requireSetvalCalls(t *testing.T, issued []issuedStatement, want ...setvalCall) {
	t.Helper()

	calls := setvalCalls(t, issued)
	if !slices.Equal(calls, want) {
		t.Errorf("设置序列的调用 = %v，want %v", calls, want)
	}
}

// maxStatements 按先后给出 issued 里取最大值的语句文本。
func maxStatements(issued []issuedStatement) []string {
	var stmts []string
	for _, stmt := range issued {
		if strings.HasPrefix(stmt.SQL, "SELECT MAX(") {
			stmts = append(stmts, stmt.SQL)
		}
	}
	return stmts
}

// requireMaxStatements 断言 issued 里取最大值的语句与 want 逐条相同。
func requireMaxStatements(t *testing.T, issued []issuedStatement, want ...string) {
	t.Helper()

	if got := maxStatements(issued); !slices.Equal(got, want) {
		t.Errorf("取最大值的语句 = %q，want %q", got, want)
	}
}

// requireListTables 断言 issued 里列出序列的语句（读 pg_depend 的那一条）只有一条，绑定的参数依次是模式 schema 与
// 清单上的表 tables。
func requireListTables(t *testing.T, issued []issuedStatement, schema string, tables ...string) {
	t.Helper()

	var lists []issuedStatement
	for _, stmt := range issued {
		if strings.Contains(stmt.SQL, "pg_depend") {
			lists = append(lists, stmt)
		}
	}
	if len(lists) != 1 {
		t.Fatalf("列出序列的语句 = %v，want 1 条", lists)
	}
	want := make([]any, 0, len(tables)+1)
	want = append(want, schema)
	for _, table := range tables {
		want = append(want, table)
	}
	if !slices.Equal(lists[0].Vars, want) {
		t.Errorf("列出序列的语句绑定的参数 = %v，want 模式 %s 与清单上的表 %v", lists[0].Vars, schema, tables)
	}
}

// seedSequenceCatalog 在 db 所连的 SQLite 库里建出列出序列的查询要读的四张目录表（pg_class、pg_namespace、pg_depend、
// pg_attribute），并给 seqs 里的每个序列写入它的行：序列与拥有它的表各是一行 pg_class，它们所在的模式是一行
// pg_namespace，序列对表列的拥有关系是一行 pg_depend，列是一行 pg_attribute。
func seedSequenceCatalog(t *testing.T, db *gorm.DB, seqs ...pgOwnedSequence) {
	t.Helper()

	col := func(name string) clause.Column { return clause.Column{Name: name} }
	for _, stmt := range []struct {
		sql  string
		vars []any
	}{
		{"CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT NOT NULL, ? INTEGER NOT NULL, ? TEXT NOT NULL)",
			[]any{clause.Table{Name: "pg_class"}, col("oid"), col("relname"), col("relnamespace"), col("relkind")}},
		{"CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT NOT NULL)",
			[]any{clause.Table{Name: "pg_namespace"}, col("oid"), col("nspname")}},
		{"CREATE TABLE ? (? INTEGER NOT NULL, ? INTEGER NOT NULL, ? INTEGER NOT NULL, ? TEXT NOT NULL)",
			[]any{clause.Table{Name: "pg_depend"}, col("objid"), col("refobjid"), col("refobjsubid"), col("deptype")}},
		{"CREATE TABLE ? (? INTEGER NOT NULL, ? INTEGER NOT NULL, ? TEXT NOT NULL)",
			[]any{clause.Table{Name: "pg_attribute"}, col("attrelid"), col("attnum"), col("attname")}},
	} {
		if err := db.Exec(stmt.sql, stmt.vars...).Error; err != nil {
			t.Fatalf("建出序列的目录表失败: %v", err)
		}
	}
	// insert 执行一条给目录表写入一行的语句，返回这一行的编号。
	insert := func(sql string, vars ...any) int64 {
		t.Helper()

		if err := db.Exec(sql, vars...).Error; err != nil {
			t.Fatalf("写入序列的目录表失败: %v", err)
		}
		var oid int64
		if err := db.Raw("SELECT last_insert_rowid()").Row().Scan(&oid); err != nil {
			t.Fatalf("读出刚写入的目录行的编号失败: %v", err)
		}
		return oid
	}
	class, namespace, depend, attribute := clause.Table{Name: "pg_class"}, clause.Table{Name: "pg_namespace"}, clause.Table{Name: "pg_depend"}, clause.Table{Name: "pg_attribute"}
	for _, seq := range seqs {
		schema := insert("INSERT INTO ? (?) VALUES (?)", namespace, col("nspname"), seq.SchemaName)
		sequence := insert("INSERT INTO ? (?, ?, ?) VALUES (?, ?, 'S')", class, col("relname"), col("relnamespace"), col("relkind"), seq.SequenceName, schema)
		table := insert("INSERT INTO ? (?, ?, ?) VALUES (?, ?, 'r')", class, col("relname"), col("relnamespace"), col("relkind"), seq.TableName, schema)
		insert("INSERT INTO ? (?, ?, ?, ?) VALUES (?, ?, 1, 'a')", depend, col("objid"), col("refobjid"), col("refobjsubid"), col("deptype"), sequence, table)
		insert("INSERT INTO ? (?, ?, ?) VALUES (?, 1, ?)", attribute, col("attrelid"), col("attnum"), col("attname"), table, seq.ColumnName)
	}
}

// execSequenceTestDB 在 db 所连的库上依次执行 statements。
func execSequenceTestDB(t *testing.T, db *gorm.DB, statements ...issuedStatement) {
	t.Helper()

	for _, stmt := range statements {
		if err := db.Exec(stmt.SQL, stmt.Vars...).Error; err != nil {
			t.Fatalf("执行 %q 失败: %v", stmt.SQL, err)
		}
	}
}

// requireSequenceList 断言列出的序列与 want 逐项相同（序列的限定名与它所属的表列）。
func requireSequenceList(t *testing.T, seqs []pgOwnedSequence, want ...pgOwnedSequence) {
	t.Helper()

	describe := func(seqs []pgOwnedSequence) []string {
		names := make([]string, 0, len(seqs))
		for _, seq := range seqs {
			names = append(names, seq.name()+" -> "+seq.owner())
		}
		return names
	}
	if len(seqs) != len(want) {
		t.Fatalf("列出的序列 = %v，want %v", describe(seqs), describe(want))
	}
	for i := range want {
		if seqs[i] != want[i] {
			t.Errorf("第 %d 个序列 = %s -> %s，want %s -> %s", i+1,
				seqs[i].name(), seqs[i].owner(), want[i].name(), want[i].owner())
		}
	}
}

// TestListPostgresOwnedSequencesListsGivenTablesOfSchema 列出序列的查询只给出给定模式里清单上的表所拥有的序列：表在
// 别的模式里的序列不列出（表名与清单上的表相同也不列出），表在给定的模式里而表名不在清单上的也不列出；查询绑定的
// 模式与表名就是给定的那一些。库里没有序列的目录表时查询出错。
func TestListPostgresOwnedSequencesListsGivenTablesOfSchema(t *testing.T) {
	db, issued := openSequenceTestDB(t, "main")
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "public", SequenceName: "b_seq", TableName: "b", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "other", SequenceName: "z_seq", TableName: "z", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "other", SequenceName: "a_seq", TableName: "a", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "a_seq", TableName: "a", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "stranger_seq", TableName: "stranger_table", ColumnName: "id"},
	)
	issued.takeIssued()

	seqs, err := listPostgresOwnedSequences(db, "public", []string{"a", "b"})

	if err != nil {
		t.Fatalf("列出模式 public 里清单上的表的序列失败: %v", err)
	}
	requireSequenceList(t, seqs,
		pgOwnedSequence{SchemaName: "public", SequenceName: "a_seq", TableName: "a", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "b_seq", TableName: "b", ColumnName: "id"},
	)
	requireListTables(t, issued.takeIssued(), "public", "a", "b")

	db, _ = openSequenceTestDB(t, "main")
	if _, err := listPostgresOwnedSequences(db, "public", []string{"a"}); err == nil {
		t.Error("列不出序列时应返回错误")
	}
}

// TestResetPostgresOwnedSequencesSetsSequencesToColumnMax 迁移作业的序列重置只处理应用表名清单 legacyAppTables 里在当前模式中
// 存在的表，清单就是列出序列的查询绑定的表：清单上的表 users（主键 3、7、5）的序列重置到列的最大值，清单上的空表
// tokens 的序列回到尚未取值的初始状态。当前模式里不属于本应用的表（stranger_table）与别的模式里的表（other_rows）
// 既不读取也不改动，它们在库里没有可读的表，读取会出错。
func TestResetPostgresOwnedSequencesSetsSequencesToColumnMax(t *testing.T) {
	db, issued := openSequenceTestDB(t, "main")
	id, name := clause.Column{Name: "id"}, clause.Column{Name: "name"}
	execSequenceTestDB(t, db,
		issuedStatement{SQL: "CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT)", Vars: []any{clause.Table{Name: "users"}, id, name}},
		issuedStatement{SQL: "INSERT INTO ? (?, ?) VALUES (3, 'a'), (7, 'b'), (5, 'c')", Vars: []any{clause.Table{Name: "users"}, id, name}},
		issuedStatement{SQL: "CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT)", Vars: []any{clause.Table{Name: "tokens"}, id, name}},
	)
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "main", SequenceName: "stranger_id_seq", TableName: "stranger_table", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "main", SequenceName: "tokens_id_seq", TableName: "tokens", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableName: "users", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "other", SequenceName: "other_rows_id_seq", TableName: "other_rows", ColumnName: "id"},
	)
	issued.takeIssued()

	updated, err := resetPostgresOwnedSequences(db)

	if err != nil {
		t.Fatalf("重置当前模式里的序列失败: %v", err)
	}
	if updated != 2 {
		t.Errorf("重置的序列数 = %d，want 2", updated)
	}
	got := issued.takeIssued()
	requireListTables(t, got, "main", legacyAppTables...)
	requireMaxStatements(t, got,
		`SELECT MAX("id") AS max_val FROM "main"."tokens"`,
		`SELECT MAX("id") AS max_val FROM "main"."users"`,
	)
	requireSetvalCalls(t, got,
		setvalCall{Name: `"main"."tokens_id_seq"`, Value: 1, IsCalled: false},
		setvalCall{Name: `"main"."users_id_seq"`, Value: 7, IsCalled: true},
	)
}

// TestResetOnePostgresOwnedSequenceQuotesIdentifiers 模式名、表名与序列名都需要双引号时（含空格、大写字母与双引号）
// 序列照常重置：取最大值的查询与设置序列的语句里，限定名由各部分各自加双引号拼成，名字里的双引号写成两个。
func TestResetOnePostgresOwnedSequenceQuotesIdentifiers(t *testing.T) {
	const (
		schema = `Mixed "Schema`
		table  = `Mixed "Table`
	)
	db, issued := openSequenceTestDB(t, schema)
	id, name := clause.Column{Name: "id"}, clause.Column{Name: "name"}
	execSequenceTestDB(t, db,
		issuedStatement{SQL: "ATTACH DATABASE ':memory:' AS ?", Vars: []any{clause.Table{Name: schema}}},
		issuedStatement{SQL: "CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT)", Vars: []any{clause.Table{Name: schema + "." + table}, id, name}},
		issuedStatement{SQL: "INSERT INTO ? (?, ?) VALUES (3, 'a'), (700, 'b')", Vars: []any{clause.Table{Name: schema + "." + table}, id, name}},
	)
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: schema, SequenceName: `Mixed "Seq`, TableName: table, ColumnName: "id"},
	)
	issued.takeIssued()

	seqs, err := listPostgresOwnedSequences(db, schema, []string{table})
	if err != nil {
		t.Fatalf("列出模式 %s 里表 %s 的序列失败: %v", schema, table, err)
	}
	if len(seqs) != 1 {
		t.Fatalf("列出的序列 = %v，want 1 个", seqs)
	}
	if err := resetOnePostgresOwnedSequence(db, seqs[0]); err != nil {
		t.Fatalf("重置序列失败: %v", err)
	}

	got := issued.takeIssued()
	requireMaxStatements(t, got, `SELECT MAX("id") AS max_val FROM "Mixed ""Schema"."Mixed ""Table"`)
	requireSetvalCalls(t, got, setvalCall{Name: `"Mixed ""Schema"."Mixed ""Seq"`, Value: 700, IsCalled: true})
}

// TestResetPostgresOwnedSequencesRejectsEmptyCurrentSchema 连接的当前模式为空时返回写明原因的错误，不读取任何表，
// 不设置任何序列。
func TestResetPostgresOwnedSequencesRejectsEmptyCurrentSchema(t *testing.T) {
	db, issued := openSequenceTestDB(t, nil)
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableName: "users", ColumnName: "id"},
	)
	issued.takeIssued()

	updated, err := resetPostgresOwnedSequences(db)

	if err == nil || !strings.Contains(err.Error(), "当前模式为空") {
		t.Fatalf("当前模式为空时应返回写明原因的错误，得到 %v", err)
	}
	if updated != 0 {
		t.Errorf("当前模式为空时重置的序列数 = %d，want 0", updated)
	}
	got := issued.takeIssued()
	requireMaxStatements(t, got)
	requireSetvalCalls(t, got)
}

// TestResetPGFamilyTargetSequencesRunsOnlyOnPostgreSQLFamily 目标库不属于 PostgreSQL 系时迁移作业里的这一步什么都不做：
// 不连接目标库、不改当前步骤、不记日志。
func TestResetPGFamilyTargetSequencesRunsOnlyOnPostgreSQLFamily(t *testing.T) {
	initGuardI18n(t)

	for _, targetType := range []string{infradb.DatabaseTypeSQLite, infradb.DatabaseTypeMySQL, infradb.DatabaseTypeDM} {
		job := newDBPreMigrateJob("", targetType, targetType, DBPreMigrateStartParams{IncludeLogs: true})

		if err := resetPGFamilyTargetSequences(job, targetType, nil, nil, true, true); err != nil {
			t.Errorf("目标库是 %s 时不重置序列，得到 %v", targetType, err)
		}
		snap := job.snapshot()
		if snap.CurrentStep != i18n.Translate(i18n.DefaultLang, i18n.MsgDBMigrateStepInit, nil) || len(snap.Logs) != 0 {
			t.Errorf("目标库是 %s 时当前步骤与日志应保持原样，得到步骤 %q、日志 %v", targetType, snap.CurrentStep, snap.Logs)
		}
	}
}

// requireFailureText 断言迁移作业一步出错时的信息完整：failure 的文本（默认语言）与它按 en 本地化的文本里都不出现
// <no value>，分别包含 zhParts 与 enParts。
func requireFailureText(t *testing.T, failure *i18n.Error, zhParts, enParts []string) {
	t.Helper()

	zh, en := failure.Error(), failure.TranslateLocalized(i18n.LangEn)
	for _, text := range []string{zh, en} {
		if strings.Contains(text, "<no value>") {
			t.Errorf("出错时的信息里不应出现 <no value>：%q", text)
		}
	}
	if !containsAll(zh, zhParts...) {
		t.Errorf("出错时的信息 %q 应包含 %q", zh, strings.Join(zhParts, " | "))
	}
	if !containsAll(en, enParts...) {
		t.Errorf("英文的出错信息 %q 应包含 %q", en, strings.Join(enParts, " | "))
	}
}

// TestResetPGFamilyTargetSequencesReportsFailures PostgreSQL 系目标库上的这一步出错时，返回的错误是「修复 PostgreSQL 系
// （主库）自增序列失败」，信息写明出错的序列与原因，中英文里都没有 <no value>，原因留在错误链上；迁移作业的当前步骤
// 停在这一步，记录里的失败信息与返回的文本相同，不记「已修复」的日志。独立的目标日志库出错同理。
func TestResetPGFamilyTargetSequencesReportsFailures(t *testing.T) {
	initGuardI18n(t)

	// openTarget 打开一个当前模式为 main 的目标库：库里有应用表 users（主键 3、7、5）与空的应用表 channels；序列的
	// 目录里有四个序列，按处理的先后依次是 main.channels_id_seq（属于 channels）、main.redemptions_id_seq（属于表
	// redemptions，库里没有这张表，取最大值会出错）、main.users_id_seq（属于 users）与 other.other_rows_id_seq
	// （表在别的模式里，不属于当前模式）。
	openTarget := func(t *testing.T) (*gorm.DB, *sequenceRecorder) {
		t.Helper()

		db, issued := openSequenceTestDB(t, "main")
		id, name := clause.Column{Name: "id"}, clause.Column{Name: "name"}
		execSequenceTestDB(t, db,
			issuedStatement{SQL: "CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT)", Vars: []any{clause.Table{Name: "users"}, id, name}},
			issuedStatement{SQL: "INSERT INTO ? (?, ?) VALUES (3, 'a'), (7, 'b'), (5, 'c')", Vars: []any{clause.Table{Name: "users"}, id, name}},
			issuedStatement{SQL: "CREATE TABLE ? (? INTEGER PRIMARY KEY AUTOINCREMENT, ? TEXT)", Vars: []any{clause.Table{Name: "channels"}, id, name}},
		)
		seedSequenceCatalog(t, db,
			pgOwnedSequence{SchemaName: "main", SequenceName: "channels_id_seq", TableName: "channels", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "main", SequenceName: "redemptions_id_seq", TableName: "redemptions", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableName: "users", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "other", SequenceName: "other_rows_id_seq", TableName: "other_rows", ColumnName: "id"},
		)
		return db, issued
	}

	for _, c := range []struct {
		name    string
		open    func(t *testing.T) (*gorm.DB, *sequenceRecorder)
		zhParts []string
		enParts []string
		cause   error
	}{
		{
			name: "当前模式为空",
			open: func(t *testing.T) (*gorm.DB, *sequenceRecorder) {
				return openSequenceTestDB(t, nil)
			},
			zhParts: []string{
				"修复 PostgreSQL 系（主库）自增序列失败：连接的 search_path 上没有存在的模式，当前模式为空",
			},
			enParts: []string{
				"Failed to fix PostgreSQL-family sequences on main database",
				"search_path",
			},
		},
		{
			name: "列不出序列",
			open: func(t *testing.T) (*gorm.DB, *sequenceRecorder) {
				return openSequenceTestDB(t, "main")
			},
			zhParts: []string{
				"修复 PostgreSQL 系（主库）自增序列失败：列出当前模式 main 里的自增序列失败：",
				"no such table: pg_class",
			},
			enParts: []string{
				"Failed to fix PostgreSQL-family sequences on main database",
				"Failed to list the sequences in the current schema main",
				"no such table: pg_class",
			},
		},
		{
			name: "取不到最大值",
			open: openTarget,
			zhParts: []string{
				"修复 PostgreSQL 系（主库）自增序列失败：",
				"重置自增序列 main.redemptions_id_seq（main.redemptions.id）失败：",
				"获取 main.redemptions.id 最大值失败：",
				"no such table: main.redemptions",
			},
			enParts: []string{
				"Failed to fix PostgreSQL-family sequences on main database",
				"Failed to reset sequence main.redemptions_id_seq (main.redemptions.id)",
				"Failed to query max value for main.redemptions.id",
				"no such table: main.redemptions",
			},
		},
		{
			name: "设置序列失败",
			open: func(t *testing.T) (*gorm.DB, *sequenceRecorder) {
				db, issued := openTarget(t)
				issued.failNextSetval()
				return db, issued
			},
			zhParts: []string{
				"重置自增序列 main.channels_id_seq（main.channels.id）失败：" + errTargetFault.Error(),
			},
			enParts: []string{
				"Failed to reset sequence main.channels_id_seq (main.channels.id): " + errTargetFault.Error(),
			},
			cause: errTargetFault,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, targetType := range []string{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeKingbase} {
				db, _ := c.open(t)
				job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, targetType, DBPreMigrateStartParams{IncludeLogs: true})

				err := resetPGFamilyTargetSequences(job, targetType, db, nil, false, true)

				requireFailureText(t, requireI18nError(t, err, i18n.MsgDBMigrateFixPGSeqMainFail), c.zhParts, c.enParts)
				if c.cause != nil && !errors.Is(err, c.cause) {
					t.Errorf("目标库是 %s 时错误链上应带着原因 %v", targetType, c.cause)
				}

				job.markFailed(err)
				snap := job.snapshot()
				if snap.Status != DBPreMigrateJobStatusFailed || snap.Error != err.Error() {
					t.Errorf("目标库是 %s 时迁移记录 = 状态 %s、信息 %q，want 状态 failed、信息与返回的文本相同",
						targetType, snap.Status, snap.Error)
				}
				if snap.CurrentStep != i18n.Translate(i18n.DefaultLang, i18n.MsgDBMigrateStepFixPGSequences, nil) {
					t.Errorf("目标库是 %s 时出错的当前步骤 = %q，want %q", targetType, snap.CurrentStep,
						i18n.Translate(i18n.DefaultLang, i18n.MsgDBMigrateStepFixPGSequences, nil))
				}
				for _, line := range snap.Logs {
					if strings.Contains(line, "自增序列已修复") {
						t.Errorf("目标库是 %s 时这一步出错，不应记「已修复」的日志：%q", targetType, line)
					}
				}
			}
		})
	}

	t.Run("出错的原因按作业的语言写进迁移记录", func(t *testing.T) {
		db, _ := openTarget(t)
		job := newDBSameTypeMigrateJob("", infradb.DatabaseTypePostgreSQL, DBSameTypeMigrateStartParams{Lang: i18n.LangEn})

		err := resetPGFamilyTargetSequences(job, infradb.DatabaseTypePostgreSQL, db, nil, false, true)

		job.markFailed(err)
		if snap := job.snapshot(); snap.Error != i18n.ResolveError(i18n.LangEn, err, "") || !strings.Contains(snap.Error, "main.redemptions_id_seq") {
			t.Errorf("英文作业的迁移记录 = %q，want 英文的信息并写明出错的序列", snap.Error)
		}
	})

	t.Run("独立的目标日志库出错", func(t *testing.T) {
		mainDB, _ := openSequenceTestDB(t, "main")
		seedSequenceCatalog(t, mainDB)
		logDB, logIssued := openTarget(t)
		logIssued.failNextSetval()
		job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, infradb.DatabaseTypePostgreSQL, DBPreMigrateStartParams{IncludeLogs: true})

		err := resetPGFamilyTargetSequences(job, infradb.DatabaseTypePostgreSQL, mainDB, logDB, true, true)

		requireFailureText(t, requireI18nError(t, err, i18n.MsgDBMigrateFixPGSeqLogFail),
			[]string{
				"修复 PostgreSQL 系（日志库）自增序列失败：",
				"重置自增序列 main.channels_id_seq（main.channels.id）失败：",
			},
			[]string{
				"Failed to fix PostgreSQL-family sequences on log database",
				"Failed to reset sequence main.channels_id_seq (main.channels.id)",
			})
		if snap := job.snapshot(); !strings.Contains(strings.Join(snap.Logs, "\n"), "目标主库自增序列已修复：0 个") {
			t.Errorf("目标主库的序列修复成功后应记日志，得到 %v", snap.Logs)
		}
	})
}
