package dbmigrate

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件不连数据库，固定 PostgreSQL 系目标库的自增序列重置：列出的只有给定模式里的表所拥有的序列，每个序列重置到对应列
// 的最大值，当前模式为空时返回错误；迁移作业里的这一步（resetPGFamilyTargetSequences）只对 PostgreSQL 系执行，出错时返回
// 的错误与迁移记录里的信息写明出错的序列与原因。PostgreSQL 系的连接用内存 SQLite 库充当，见 openSequenceTestDB。

// sequenceTestDBSeq 给每个充当 PostgreSQL 系目标库的内存 SQLite 库一个不同的名字。
var sequenceTestDBSeq atomic.Int64

// openSequenceTestDB 打开一个内存 SQLite 库充当 PostgreSQL 系的迁移目标库。连接上的两条 PostgreSQL 语句换成 SQLite 能
// 执行的写法：SELECT current_schema() 返回 currentSchema（nil 表示当前模式为空，SQLite 没有这个函数），
// SELECT setval(?::regclass, ?, ?) 的三个实参原样记进表 setval_calls(name, value, is_called)。其余语句原样执行：列出
// 序列的查询读 seedSequenceCatalog 建出的目录表，取最大值的查询读库里的表。
func openSequenceTestDB(t *testing.T, currentSchema any) *gorm.DB {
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
	if err := db.Exec("CREATE TABLE setval_calls (name TEXT NOT NULL, value INTEGER NOT NULL, is_called INTEGER NOT NULL)").Error; err != nil {
		t.Fatalf("建出记录 setval 的表失败: %v", err)
	}

	shim := func(tx *gorm.DB) {
		switch sql := tx.Statement.SQL.String(); {
		case strings.Contains(sql, "current_schema()"):
			tx.Statement.SQL.Reset()
			tx.Statement.SQL.WriteString("SELECT ?")
			tx.Statement.Vars = []any{currentSchema}
		case strings.HasPrefix(sql, "SELECT setval("):
			tx.Statement.SQL.Reset()
			tx.Statement.SQL.WriteString("INSERT INTO setval_calls (name, value, is_called) VALUES (?, ?, ?)")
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
	return db
}

// seedSequenceCatalog 在 db 所连的 SQLite 库里建出列出序列的查询要读的四张目录表（pg_class、pg_namespace、pg_depend、
// pg_attribute），并给 seqs 里的每个序列写入它的行：序列与拥有它的表各是一行 pg_class，它们所在的模式各是一行
// pg_namespace，序列对表列的拥有关系是一行 pg_depend，列是一行 pg_attribute。
func seedSequenceCatalog(t *testing.T, db *gorm.DB, seqs ...pgOwnedSequence) {
	t.Helper()

	for _, stmt := range []string{
		"CREATE TABLE pg_class (oid INTEGER PRIMARY KEY AUTOINCREMENT, relname TEXT NOT NULL, relnamespace INTEGER NOT NULL, relkind TEXT NOT NULL)",
		"CREATE TABLE pg_namespace (oid INTEGER PRIMARY KEY AUTOINCREMENT, nspname TEXT NOT NULL)",
		"CREATE TABLE pg_depend (objid INTEGER NOT NULL, refobjid INTEGER NOT NULL, refobjsubid INTEGER NOT NULL, deptype TEXT NOT NULL)",
		"CREATE TABLE pg_attribute (attrelid INTEGER NOT NULL, attnum INTEGER NOT NULL, attname TEXT NOT NULL)",
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("建出序列的目录表失败: %v", err)
		}
	}
	insert := func(table string, values string, args ...any) int64 {
		t.Helper()

		if err := db.Exec("INSERT INTO "+table+" "+values, args...).Error; err != nil {
			t.Fatalf("写入序列的目录表 %s 失败: %v", table, err)
		}
		var oid int64
		if err := db.Raw("SELECT last_insert_rowid()").Row().Scan(&oid); err != nil {
			t.Fatalf("读出刚写入的目录行的编号失败: %v", err)
		}
		return oid
	}
	for _, seq := range seqs {
		sequenceSchema := insert("pg_namespace", "(nspname) VALUES (?)", seq.SchemaName)
		sequence := insert("pg_class", "(relname, relnamespace, relkind) VALUES (?, ?, 'S')", seq.SequenceName, sequenceSchema)
		tableSchema := insert("pg_namespace", "(nspname) VALUES (?)", seq.TableSchema)
		table := insert("pg_class", "(relname, relnamespace, relkind) VALUES (?, ?, 'r')", seq.TableName, tableSchema)
		insert("pg_depend", "(objid, refobjid, refobjsubid, deptype) VALUES (?, ?, 1, 'a')", sequence, table)
		insert("pg_attribute", "(attrelid, attnum, attname) VALUES (?, 1, ?)", table, seq.ColumnName)
	}
}

// setvalCall 是一次设置序列的调用：序列的限定名、设置成的值，以及序列是否已经取过值。
type setvalCall struct {
	Name     string `gorm:"column:name"`
	Value    int64  `gorm:"column:value"`
	IsCalled bool   `gorm:"column:is_called"`
}

// recordedSetvalCalls 按先后读出 db 所连的库上设置序列的调用。
func recordedSetvalCalls(t *testing.T, db *gorm.DB) []setvalCall {
	t.Helper()

	var calls []setvalCall
	if err := db.Raw("SELECT name, value, is_called FROM setval_calls ORDER BY rowid").Scan(&calls).Error; err != nil {
		t.Fatalf("读出设置序列的调用失败: %v", err)
	}
	return calls
}

// execSequenceTestDB 在 db 所连的库上依次执行 statements。
func execSequenceTestDB(t *testing.T, db *gorm.DB, statements ...string) {
	t.Helper()

	for _, stmt := range statements {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("执行 %q 失败: %v", stmt, err)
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

// TestListPostgresOwnedSequencesListsTablesOfSchema 列出序列的查询只给出给定模式里的表所拥有的序列：表在别的模式里的
// 序列不列出，哪怕序列本身在给定的模式里；序列在别的模式里而表在给定的模式里的照常列出。库里没有序列的目录表时
// 查询出错。
func TestListPostgresOwnedSequencesListsTablesOfSchema(t *testing.T) {
	db := openSequenceTestDB(t, "main")
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "public", SequenceName: "b_seq", TableSchema: "public", TableName: "b", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "other", SequenceName: "z_seq", TableSchema: "other", TableName: "z", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "a_seq", TableSchema: "public", TableName: "a", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "other", SequenceName: "y_seq", TableSchema: "public", TableName: "y", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "x_seq", TableSchema: "other", TableName: "x", ColumnName: "id"},
	)

	seqs, err := listPostgresOwnedSequences(db, "public")

	if err != nil {
		t.Fatalf("列出模式 public 里的序列失败: %v", err)
	}
	requireSequenceList(t, seqs,
		pgOwnedSequence{SchemaName: "other", SequenceName: "y_seq", TableSchema: "public", TableName: "y", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "a_seq", TableSchema: "public", TableName: "a", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "public", SequenceName: "b_seq", TableSchema: "public", TableName: "b", ColumnName: "id"},
	)

	if _, err := listPostgresOwnedSequences(openSequenceTestDB(t, "main"), "public"); err == nil {
		t.Error("列不出序列时应返回错误")
	}
}

// TestResetPostgresOwnedSequencesSetsSequencesToColumnMax 当前模式里的每个序列都重置到对应列的最大值，列里没有数据时
// 序列回到尚未取值的初始状态；表在别的模式里的序列不动，取它的最大值会出错的表也不去读。
func TestResetPostgresOwnedSequencesSetsSequencesToColumnMax(t *testing.T) {
	db := openSequenceTestDB(t, "main")
	execSequenceTestDB(t, db,
		"CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)",
		"INSERT INTO users (id, name) VALUES (3, 'a'), (7, 'b'), (5, 'c')",
		"CREATE TABLE empty_table (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)",
	)
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableSchema: "main", TableName: "users", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "main", SequenceName: "empty_table_id_seq", TableSchema: "main", TableName: "empty_table", ColumnName: "id"},
		pgOwnedSequence{SchemaName: "main", SequenceName: "other_rows_id_seq", TableSchema: "other", TableName: "other_rows", ColumnName: "id"},
	)

	updated, err := resetPostgresOwnedSequences(db)

	if err != nil {
		t.Fatalf("重置当前模式里的序列失败: %v", err)
	}
	if updated != 2 {
		t.Errorf("重置的序列数 = %d，want 2", updated)
	}
	want := []setvalCall{
		{Name: "main.empty_table_id_seq", Value: 1, IsCalled: false},
		{Name: "main.users_id_seq", Value: 7, IsCalled: true},
	}
	calls := recordedSetvalCalls(t, db)
	if len(calls) != len(want) {
		t.Fatalf("设置序列的调用 = %v，want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("第 %d 次设置序列 = %+v，want %+v", i+1, calls[i], want[i])
		}
	}
}

// TestResetPostgresOwnedSequencesRejectsEmptyCurrentSchema 连接的当前模式为空时返回写明原因的错误，不设置任何序列。
func TestResetPostgresOwnedSequencesRejectsEmptyCurrentSchema(t *testing.T) {
	db := openSequenceTestDB(t, nil)
	seedSequenceCatalog(t, db,
		pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableSchema: "main", TableName: "users", ColumnName: "id"},
	)

	updated, err := resetPostgresOwnedSequences(db)

	if err == nil || !strings.Contains(err.Error(), "当前模式为空") {
		t.Fatalf("当前模式为空时应返回写明原因的错误，得到 %v", err)
	}
	if updated != 0 {
		t.Errorf("当前模式为空时重置的序列数 = %d，want 0", updated)
	}
	if calls := recordedSetvalCalls(t, db); len(calls) != 0 {
		t.Errorf("当前模式为空时不应设置序列，得到 %v", calls)
	}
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

	// openFailingTarget 打开一个当前模式为 main 的目标库，库里有表 users（主键 3、7、5）与四个序列：main.missing_id_seq
	// 的表 no_such_table 不存在，main.users_id_seq 属于 users，main.empty_table_id_seq 属于空表 empty_table，
	// other.other_rows_id_seq 的表在别的模式里。
	openTarget := func(t *testing.T) *gorm.DB {
		t.Helper()

		db := openSequenceTestDB(t, "main")
		execSequenceTestDB(t, db,
			"CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)",
			"INSERT INTO users (id, name) VALUES (3, 'a'), (7, 'b'), (5, 'c')",
			"CREATE TABLE empty_table (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)",
		)
		seedSequenceCatalog(t, db,
			pgOwnedSequence{SchemaName: "main", SequenceName: "empty_table_id_seq", TableSchema: "main", TableName: "empty_table", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "main", SequenceName: "missing_id_seq", TableSchema: "main", TableName: "no_such_table", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "main", SequenceName: "users_id_seq", TableSchema: "main", TableName: "users", ColumnName: "id"},
			pgOwnedSequence{SchemaName: "other", SequenceName: "other_rows_id_seq", TableSchema: "other", TableName: "other_rows", ColumnName: "id"},
		)
		return db
	}

	for _, c := range []struct {
		name     string
		open     func(t *testing.T) *gorm.DB
		zhParts  []string
		enParts  []string
		cause    error
		setvalOK bool
	}{
		{
			name: "当前模式为空",
			open: func(t *testing.T) *gorm.DB { return openSequenceTestDB(t, nil) },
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
			open: func(t *testing.T) *gorm.DB { return openSequenceTestDB(t, "main") },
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
			open: func(t *testing.T) *gorm.DB { return openTarget(t) },
			zhParts: []string{
				"修复 PostgreSQL 系（主库）自增序列失败：",
				"重置自增序列 main.missing_id_seq（main.no_such_table.id）失败：",
				"获取 main.no_such_table.id 最大值失败：",
				"no such table: main.no_such_table",
			},
			enParts: []string{
				"Failed to fix PostgreSQL-family sequences on main database",
				"Failed to reset sequence main.missing_id_seq (main.no_such_table.id)",
				"Failed to query max value for main.no_such_table.id",
				"no such table: main.no_such_table",
			},
		},
		{
			name: "设置序列失败",
			open: func(t *testing.T) *gorm.DB {
				db := openTarget(t)
				failFirstStatementContaining(t, db, "INSERT INTO setval_calls")
				return db
			},
			zhParts: []string{
				"重置自增序列 main.empty_table_id_seq（main.empty_table.id）失败：" + errTargetFault.Error(),
			},
			enParts: []string{
				"Failed to reset sequence main.empty_table_id_seq (main.empty_table.id): " + errTargetFault.Error(),
			},
			cause: errTargetFault,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, targetType := range []string{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeKingbase} {
				job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, targetType, DBPreMigrateStartParams{IncludeLogs: true})

				err := resetPGFamilyTargetSequences(job, targetType, c.open(t), nil, false, true)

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
		db := openTarget(t)
		job := newDBSameTypeMigrateJob("", infradb.DatabaseTypePostgreSQL, DBSameTypeMigrateStartParams{Lang: i18n.LangEn})

		err := resetPGFamilyTargetSequences(job, infradb.DatabaseTypePostgreSQL, db, nil, false, true)

		job.markFailed(err)
		if snap := job.snapshot(); snap.Error != i18n.ResolveError(i18n.LangEn, err, "") || !strings.Contains(snap.Error, "main.missing_id_seq") {
			t.Errorf("英文作业的迁移记录 = %q，want 英文的信息并写明出错的序列", snap.Error)
		}
	})

	t.Run("独立的目标日志库出错", func(t *testing.T) {
		mainDB := openSequenceTestDB(t, "main")
		seedSequenceCatalog(t, mainDB)
		logDB := openTarget(t)
		failFirstStatementContaining(t, logDB, "INSERT INTO setval_calls")
		job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, infradb.DatabaseTypePostgreSQL, DBPreMigrateStartParams{IncludeLogs: true})

		err := resetPGFamilyTargetSequences(job, infradb.DatabaseTypePostgreSQL, mainDB, logDB, true, true)

		requireFailureText(t, requireI18nError(t, err, i18n.MsgDBMigrateFixPGSeqLogFail),
			[]string{
				"修复 PostgreSQL 系（日志库）自增序列失败：",
				"重置自增序列 main.empty_table_id_seq（main.empty_table.id）失败：",
			},
			[]string{
				"Failed to fix PostgreSQL-family sequences on log database",
				"Failed to reset sequence main.empty_table_id_seq (main.empty_table.id)",
			})
		if snap := job.snapshot(); !strings.Contains(strings.Join(snap.Logs, "\n"), "目标主库自增序列已修复：0 个") {
			t.Errorf("目标主库的序列修复成功后应记日志，得到 %v", snap.Logs)
		}
	})
}
