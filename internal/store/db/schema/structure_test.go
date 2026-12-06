package dbschema

import (
	"context"
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// TestReadTableStructureOnSQLite 在内存 SQLite 上读出几张表的结构：列的类型、可空性与默认值（写成 DEFAULT NULL 的列没有
// 默认值）；主键（INTEGER PRIMARY KEY 的主键没有背后的索引，多列主键的 WITHOUT ROWID 表的主键由背后的索引给出）；有名字的
// 与没有名字的唯一约束；表级的与列级定义的检查约束，名字与表达式取建表语句的原文，字符串里的逗号不影响读出；没有名字的
// 外键与它的删除规则；普通索引、表达式索引、部分索引与它们的条件。读不存在的表返回写明原因的错误。
func TestReadTableStructureOnSQLite(t *testing.T) {
	handle := openSQLiteHandle(t)
	for _, statement := range []string{
		"CREATE TABLE parent (id INTEGER PRIMARY KEY, code TEXT NOT NULL UNIQUE, note TEXT DEFAULT 'none')",
		"CREATE TABLE child (" +
			"id INTEGER PRIMARY KEY, a INTEGER NOT NULL, b TEXT, c REAL DEFAULT 1.5, parent_id INTEGER REFERENCES parent (id) ON DELETE CASCADE, blank TEXT DEFAULT NULL," +
			" CONSTRAINT uq_child UNIQUE (a, parent_id), CONSTRAINT ck_named CHECK (b <> 'x,y'), CHECK (a > 0)," +
			" CONSTRAINT ck_column CHECK (a < 1000))",
		"CREATE INDEX idx_expr ON child (lower(b), a)",
		"CREATE UNIQUE INDEX idx_partial ON child (a) WHERE b IS NOT NULL",
		"CREATE INDEX idx_quoted ON child (`a`)",
		"CREATE TABLE kv (k TEXT, v INTEGER, PRIMARY KEY (k, v)) WITHOUT ROWID",
	} {
		if err := handle.Exec(statement).Error; err != nil {
			t.Fatalf("建表失败：%v\n语句 %s", err, statement)
		}
	}
	cases := []struct {
		table string
		want  TableStructure
	}{
		{"child", TableStructure{
			Columns: []ColumnStructure{
				{Name: "id", Type: "integer", Nullable: true},
				{Name: "a", Type: "integer"},
				{Name: "b", Type: "text", Nullable: true},
				{Name: "c", Type: "real", Nullable: true, Default: "1.5"},
				{Name: "parent_id", Type: "integer", Nullable: true},
				// 写成 DEFAULT NULL 的列没有默认值。
				{Name: "blank", Type: "text", Nullable: true},
			},
			Indexes: []IndexStructure{
				{Name: "idx_expr", Keys: []string{"lower(b)", "a"}},
				{Name: "idx_partial", Unique: true, Keys: []string{"a"}, Condition: "b IS NOT NULL"},
				{Name: "idx_quoted", Keys: []string{"a"}},
			},
			Constraints: []ConstraintStructure{
				{Name: "", Kind: ConstraintPrimary, Columns: []string{"id"}},
				{Kind: ConstraintUnique, Columns: []string{"a", "parent_id"}},
				{Name: "", Kind: ConstraintCheck, Check: "a > 0"},
				{Name: "ck_column", Kind: ConstraintCheck, Check: "a < 1000"},
				{Name: "ck_named", Kind: ConstraintCheck, Check: "b <> 'x,y'"},
				{Name: "", Kind: ConstraintForeign, Columns: []string{"parent_id"}, ReferencedTable: "parent",
					ReferencedColumns: []string{"id"}, OnDelete: "cascade"},
			},
		}},
		{"parent", TableStructure{
			Columns: []ColumnStructure{
				{Name: "id", Type: "integer", Nullable: true},
				{Name: "code", Type: "text"},
				{Name: "note", Type: "text", Nullable: true, Default: "none"},
			},
			Constraints: []ConstraintStructure{
				{Name: "", Kind: ConstraintPrimary, Columns: []string{"id"}},
				{Name: "", Kind: ConstraintUnique, Columns: []string{"code"}},
			},
		}},
		{"kv", TableStructure{
			Columns: []ColumnStructure{
				// WITHOUT ROWID 表的主键列不允许为空。
				{Name: "k", Type: "text"},
				{Name: "v", Type: "integer"},
			},
			Constraints: []ConstraintStructure{
				{Name: "", Kind: ConstraintPrimary, Columns: []string{"k", "v"}},
			},
		}},
	}
	for _, c := range cases {
		t.Run(c.table, func(t *testing.T) {
			got, err := ReadTableStructure(context.Background(), handle, c.table)
			if err != nil {
				t.Fatalf("读取表 %s 的结构失败: %v", c.table, err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("表 %s 的结构不对：\n得到 %+v\n期望 %+v", c.table, got, c.want)
			}
		})
	}

	if _, err := ReadTableStructure(context.Background(), handle, "absent"); err == nil || !strings.Contains(err.Error(), "当前模式里没有表 absent") {
		t.Errorf("读不存在的表的报错 = %v, want 写明当前模式里没有这张表", err)
	}
}

// TestIndexesAndConstraintsFromDictionaryRows 用脚本驱动给出的数据字典的行核对读取索引与约束时的两处归类：MySQL 上
// 唯一索引、外键各与一个检查约束同名时，索引的键、外键的列与引用、检查约束的表达式各归各的约束，只是与检查约束同名
// 的普通索引仍按索引读出；达梦上表达式与普通列同在的索引，键按 column_position 排出先后，
// 表达式两边的空白去掉。
func TestIndexesAndConstraintsFromDictionaryRows(t *testing.T) {
	ctx := context.Background()
	// reader 给出连接全部落在 d 上的读取器。
	reader := func(t *testing.T, kind dialect.Kind, d *blockerScriptDriver) *structureReader {
		t.Helper()
		conn, err := scriptedBlockerPool(t, d).Conn(ctx)
		if err != nil {
			t.Fatalf("取出脚本驱动的连接失败: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return &structureReader{ctx: ctx, kind: kind, q: conn, schema: "SCH", table: "t"}
	}

	t.Run("MySQL 上同名的唯一索引、外键与检查约束", func(t *testing.T) {
		d := &blockerScriptDriver{rows: map[string][][]driver.Value{
			"SELECT constraint_name, constraint_type FROM information_schema.table_constraints": {
				{"PRIMARY", "PRIMARY KEY"},
				{"zz_dup", "CHECK"}, {"zz_dup", "UNIQUE"},
				{"zz_fk", "CHECK"}, {"zz_fk", "FOREIGN KEY"},
				{"zz_plain", "CHECK"},
			},
			"SELECT index_name, non_unique = 0, COALESCE(column_name, expression)": {
				{"PRIMARY", int64(1), "id"},
				{"zz_dup", int64(1), "b"},
				{"zz_fk", int64(0), "p"},
				{"zz_plain", int64(0), "a"},
			},
			"SELECT constraint_name, column_name, referenced_table_name, referenced_column_name": {
				{"zz_fk", "p", "parent", "id"},
			},
			"SELECT constraint_name, delete_rule FROM information_schema.referential_constraints": {
				{"zz_fk", "CASCADE"},
			},
			"SELECT tc.constraint_name, cc.check_clause": {
				{"zz_dup", "(`c` >= 0)"}, {"zz_fk", "(`c` < 100)"}, {"zz_plain", "(`c` <> 0)"},
			},
		}, failures: map[string]error{}}
		indexes, constraints, err := reader(t, dialect.MySQL, d).mysqlIndexesAndConstraints()
		if err != nil {
			t.Fatalf("读取失败: %v", err)
		}
		wantIndexes := []IndexStructure{{Name: "zz_plain", Keys: []string{"a"}}}
		wantConstraints := []ConstraintStructure{
			{Name: "PRIMARY", Kind: ConstraintPrimary, Columns: []string{"id"}},
			{Name: "zz_dup", Kind: ConstraintCheck, Check: "(`c` >= 0)"},
			{Name: "zz_dup", Kind: ConstraintUnique, Columns: []string{"b"}},
			{Name: "zz_fk", Kind: ConstraintCheck, Check: "(`c` < 100)"},
			{Name: "zz_fk", Kind: ConstraintForeign, Columns: []string{"p"}, ReferencedTable: "parent", ReferencedColumns: []string{"id"},
				OnDelete: "cascade"},
			{Name: "zz_plain", Kind: ConstraintCheck, Check: "(`c` <> 0)"},
		}
		if !reflect.DeepEqual(indexes, wantIndexes) {
			t.Errorf("读出的索引不对：\n得到 %+v\n期望 %+v", indexes, wantIndexes)
		}
		if !reflect.DeepEqual(constraints, wantConstraints) {
			t.Errorf("读出的约束不对：\n得到 %+v\n期望 %+v", constraints, wantConstraints)
		}
	})

	t.Run("达梦上表达式与普通列同在的索引", func(t *testing.T) {
		d := &blockerScriptDriver{rows: map[string][][]driver.Value{
			"SELECT constraint_name, constraint_type, search_condition, delete_rule FROM all_constraints": {
				{"SYS_PK", "P", nil, nil},
			},
			"SELECT constraint_name, column_name FROM all_cons_columns": {
				{"SYS_PK", "id"},
			},
			"SELECT c.constraint_name, rc.table_name, cc.column_name FROM all_constraints c": {},
			"SELECT index_name, CASE WHEN uniqueness = 'UNIQUE' THEN 1 ELSE 0 END AS is_unique FROM all_indexes": {
				{"zz_first", int64(1)}, {"zz_middle", int64(0)},
			},
			"SELECT index_name, column_position, column_name FROM all_ind_columns": {
				{"zz_first", int64(1), " LOWER(a) "}, {"zz_first", int64(2), "b"},
				{"zz_middle", int64(1), "b"}, {"zz_middle", int64(2), "LOWER(a)"}, {"zz_middle", int64(3), "c"},
			},
		}, failures: map[string]error{}}
		indexes, constraints, err := reader(t, dialect.Dameng, d).damengIndexesAndConstraints()
		if err != nil {
			t.Fatalf("读取失败: %v", err)
		}
		wantIndexes := []IndexStructure{
			{Name: "zz_first", Unique: true, Keys: []string{"LOWER(a)", "b"}},
			{Name: "zz_middle", Keys: []string{"b", "LOWER(a)", "c"}},
		}
		wantConstraints := []ConstraintStructure{{Name: "SYS_PK", Kind: ConstraintPrimary, Columns: []string{"id"}}}
		if !reflect.DeepEqual(indexes, wantIndexes) {
			t.Errorf("读出的索引不对：\n得到 %+v\n期望 %+v", indexes, wantIndexes)
		}
		if !reflect.DeepEqual(constraints, wantConstraints) {
			t.Errorf("读出的约束不对：\n得到 %+v\n期望 %+v", constraints, wantConstraints)
		}
	})
}
