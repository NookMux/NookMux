package dbschema

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// TestLiveReadTableStructure 在六个数据库上读出两张带主键、唯一约束、检查约束、外键、函数索引与部分索引的表的结构，
// 与按数据库种类写出的期望逐项相同：列的类型、可空性、默认值（写成 DEFAULT NULL 的列没有默认值）与排序规则，索引的
// 唯一性、键与条件（表达式在最前面与在中间的索引，键的先后与建索引时写的相同），约束的名字、种类、列、表达式、引用与
// 删除规则（MySQL 上唯一索引、外键各与一个检查约束同名时各归各的约束），以及自增序列的名字。读不存在的表返回错误。
func TestLiveReadTableStructure(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	integer := "INT"
	if isPostgresFamily(kind) {
		integer = "SERIAL"
	}
	statements := []string{
		"DROP TABLE IF EXISTS zz_child",
		"DROP TABLE IF EXISTS zz_parent",
		"CREATE TABLE zz_parent (id INT, name VARCHAR(64), CONSTRAINT zz_pk_parent PRIMARY KEY (id), CONSTRAINT zz_uq_parent UNIQUE (name))",
		"CREATE TABLE zz_child (id " + integer + ", parent_id INT, name VARCHAR(64), flag INT," +
			" extra VARCHAR(64) DEFAULT 'x', blank VARCHAR(64) DEFAULT NULL," +
			" CONSTRAINT zz_pk_child PRIMARY KEY (id), CONSTRAINT zz_uq_child UNIQUE (name)," +
			" CONSTRAINT zz_ck_child CHECK (flag IN (0, 1))," +
			" CONSTRAINT zz_fk_child FOREIGN KEY (parent_id) REFERENCES zz_parent (id) ON DELETE SET NULL)",
		"CREATE INDEX zz_idx_two ON zz_child (name, flag)",
	}
	lowerIndex := "LOWER(name)"
	switch {
	case kind == dialect.MySQL:
		statements = append(statements,
			"ALTER TABLE zz_child ADD COLUMN name_upper VARCHAR(64) GENERATED ALWAYS AS (UPPER(name)) VIRTUAL",
			"CREATE UNIQUE INDEX zz_idx_upper ON zz_child (name_upper)",
			// 唯一索引、外键各与一个检查约束同名。
			"CREATE UNIQUE INDEX zz_ck_child ON zz_child (flag)",
			"ALTER TABLE zz_child ADD CONSTRAINT zz_fk_child CHECK (name IS NOT NULL)")
		lowerIndex = "(LOWER(name))"
	case isPostgresFamily(kind), kind == dialect.SQLite:
		statements = append(statements, "CREATE INDEX zz_idx_flag ON zz_child (flag) WHERE flag = 1")
	}
	statements = append(statements, "CREATE INDEX zz_idx_lower ON zz_child ("+lowerIndex+")")
	// 表达式在最前面与在中间的索引。
	statements = append(statements,
		"CREATE INDEX zz_idx_expr_first ON zz_child ("+lowerIndex+", flag)",
		"CREATE INDEX zz_idx_expr_middle ON zz_child (flag, "+lowerIndex+", name)")
	for _, statement := range statements {
		liveExec(t, conn, statement)
	}

	// MySQL 上没有写出排序规则的字符列取库的默认排序规则。
	mysqlCollation := ""
	if kind == dialect.MySQL {
		mysqlCollation = strings.ToLower(liveString(t, conn,
			"SELECT DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = DATABASE()"))
		if mysqlCollation == "" {
			t.Fatalf("读不出库的默认排序规则")
		}
	}
	want := TableStructure{}
	switch {
	case isPostgresFamily(kind):
		varchar := "character varying(64)"
		if kind == dialect.Kingbase {
			varchar = "character varying(64 char)"
		}
		want = TableStructure{
			Columns: []ColumnStructure{
				{Name: "id", Type: "integer", Default: "nextval('zz_child_id_seq'::regclass)"},
				{Name: "parent_id", Type: "integer", Nullable: true},
				{Name: "name", Type: varchar, Nullable: true},
				{Name: "flag", Type: "integer", Nullable: true},
				{Name: "extra", Type: varchar, Nullable: true, Default: "x"},
				// 写成 DEFAULT NULL 的列没有默认值。
				{Name: "blank", Type: varchar, Nullable: true},
			},
			Indexes: []IndexStructure{
				{Name: "zz_idx_expr_first", Keys: []string{"lower(name::text)", "flag"}},
				{Name: "zz_idx_expr_middle", Keys: []string{"flag", "lower(name::text)", "name"}},
				{Name: "zz_idx_flag", Keys: []string{"flag"}, Condition: "(flag = 1)"},
				{Name: "zz_idx_lower", Keys: []string{"lower(name::text)"}},
				{Name: "zz_idx_two", Keys: []string{"name", "flag"}},
			},
			Constraints: []ConstraintStructure{
				{Name: "zz_pk_child", Kind: ConstraintPrimary, Columns: []string{"id"}},
				{Name: "zz_uq_child", Kind: ConstraintUnique, Columns: []string{"name"}},
				{Name: "zz_ck_child", Kind: ConstraintCheck, Check: "(flag = ANY (ARRAY[0, 1]))"},
				{Name: "zz_fk_child", Kind: ConstraintForeign, Columns: []string{"parent_id"}, ReferencedTable: "zz_parent",
					ReferencedColumns: []string{"id"}, OnDelete: "set null"},
			},
			SequenceName: "zz_child_id_seq",
		}
	case kind == dialect.MySQL:
		collation := mysqlCollation
		varchar := ColumnStructure{Type: "varchar(64)", Nullable: true, Collation: collation}
		want = TableStructure{
			Columns: []ColumnStructure{
				{Name: "id", Type: "int"},
				{Name: "parent_id", Type: "int", Nullable: true},
				{Name: "name", Type: varchar.Type, Nullable: true, Collation: collation},
				{Name: "flag", Type: "int", Nullable: true},
				{Name: "extra", Type: varchar.Type, Nullable: true, Default: "x", Collation: collation},
				{Name: "blank", Type: varchar.Type, Nullable: true, Collation: collation},
				{Name: "name_upper", Type: varchar.Type, Nullable: true, Collation: collation, Generated: true},
			},
			Indexes: []IndexStructure{
				{Name: "zz_idx_expr_first", Keys: []string{"lower(`name`)", "flag"}},
				{Name: "zz_idx_expr_middle", Keys: []string{"flag", "lower(`name`)", "name"}},
				{Name: "zz_idx_lower", Keys: []string{"lower(`name`)"}},
				{Name: "zz_idx_two", Keys: []string{"name", "flag"}},
			},
			Constraints: []ConstraintStructure{
				{Name: "PRIMARY", Kind: ConstraintPrimary, Columns: []string{"id"}},
				// 唯一索引、外键各与一个检查约束同名：索引的键、外键的列与检查约束的表达式各归各的约束。
				{Name: "zz_ck_child", Kind: ConstraintUnique, Columns: []string{"flag"}},
				{Name: "zz_idx_upper", Kind: ConstraintUnique, Columns: []string{"name_upper"}},
				{Name: "zz_uq_child", Kind: ConstraintUnique, Columns: []string{"name"}},
				{Name: "zz_ck_child", Kind: ConstraintCheck, Check: "(`flag` in (0,1))"},
				{Name: "zz_fk_child", Kind: ConstraintCheck, Check: "(`name` is not null)"},
				{Name: "zz_fk_child", Kind: ConstraintForeign, Columns: []string{"parent_id"}, ReferencedTable: "zz_parent",
					ReferencedColumns: []string{"id"}, OnDelete: "set null"},
			},
		}
	case kind == dialect.Dameng:
		want = TableStructure{
			Columns: []ColumnStructure{
				{Name: "id", Type: "int"},
				{Name: "parent_id", Type: "int", Nullable: true},
				{Name: "name", Type: "varchar(64)", Nullable: true},
				{Name: "flag", Type: "int", Nullable: true},
				{Name: "extra", Type: "varchar(64)", Nullable: true, Default: "x"},
				// 写成 DEFAULT NULL 的列没有默认值。
				{Name: "blank", Type: "varchar(64)", Nullable: true},
			},
			Indexes: []IndexStructure{
				{Name: "zz_idx_expr_first", Keys: []string{"LOWER(name)", "flag"}},
				{Name: "zz_idx_expr_middle", Keys: []string{"flag", "LOWER(name)", "name"}},
				{Name: "zz_idx_lower", Keys: []string{"LOWER(name)"}},
				{Name: "zz_idx_two", Keys: []string{"name", "flag"}},
			},
			Constraints: []ConstraintStructure{
				{Name: "zz_pk_child", Kind: ConstraintPrimary, Columns: []string{"id"}},
				{Name: "zz_uq_child", Kind: ConstraintUnique, Columns: []string{"name"}},
				{Name: "zz_ck_child", Kind: ConstraintCheck, Check: "flag IN (0, 1)"},
				{Name: "zz_fk_child", Kind: ConstraintForeign, Columns: []string{"parent_id"}, ReferencedTable: "zz_parent",
					ReferencedColumns: []string{"id"}, OnDelete: "set null"},
			},
		}
	case kind == dialect.SQLite:
		want = TableStructure{
			Columns: []ColumnStructure{
				// 主键列不是 INTEGER PRIMARY KEY 时，SQLite 不要求它非空。
				{Name: "id", Type: "int", Nullable: true},
				{Name: "parent_id", Type: "int", Nullable: true},
				{Name: "name", Type: "varchar(64)", Nullable: true},
				{Name: "flag", Type: "int", Nullable: true},
				{Name: "extra", Type: "varchar(64)", Nullable: true, Default: "x"},
				// 写成 DEFAULT NULL 的列没有默认值。
				{Name: "blank", Type: "varchar(64)", Nullable: true},
			},
			Indexes: []IndexStructure{
				{Name: "zz_idx_expr_first", Keys: []string{"LOWER(name)", "flag"}},
				{Name: "zz_idx_expr_middle", Keys: []string{"flag", "LOWER(name)", "name"}},
				{Name: "zz_idx_flag", Keys: []string{"flag"}, Condition: "flag = 1"},
				{Name: "zz_idx_lower", Keys: []string{"LOWER(name)"}},
				{Name: "zz_idx_two", Keys: []string{"name", "flag"}},
			},
			Constraints: []ConstraintStructure{
				{Kind: ConstraintPrimary, Columns: []string{"id"}},
				{Kind: ConstraintUnique, Columns: []string{"name"}},
				{Name: "zz_ck_child", Kind: ConstraintCheck, Check: "flag IN (0, 1)"},
				// SQLite 不保存主键、唯一约束与外键的名字。
				{Kind: ConstraintForeign, Columns: []string{"parent_id"}, ReferencedTable: "zz_parent",
					ReferencedColumns: []string{"id"}, OnDelete: "set null"},
			},
		}
	}
	assertStructure(t, kind, handle, "zz_child", want)

	// 另一张表：没有自增序列、没有索引。
	want = TableStructure{
		Constraints: []ConstraintStructure{
			{Name: primaryName(kind), Kind: ConstraintPrimary, Columns: []string{"id"}},
			{Name: uniqueName(kind, "zz_uq_parent"), Kind: ConstraintUnique, Columns: []string{"name"}},
		},
	}
	switch {
	case isPostgresFamily(kind):
		varchar := "character varying(64)"
		if kind == dialect.Kingbase {
			varchar = "character varying(64 char)"
		}
		want.Columns = []ColumnStructure{{Name: "id", Type: "integer"}, {Name: "name", Type: varchar, Nullable: true}}
	case kind == dialect.MySQL:
		want.Columns = []ColumnStructure{{Name: "id", Type: "int"}, {Name: "name", Type: "varchar(64)", Nullable: true, Collation: mysqlCollation}}
	case kind == dialect.Dameng:
		want.Columns = []ColumnStructure{{Name: "id", Type: "int"}, {Name: "name", Type: "varchar(64)", Nullable: true}}
	case kind == dialect.SQLite:
		want.Columns = []ColumnStructure{{Name: "id", Type: "int", Nullable: true}, {Name: "name", Type: "varchar(64)", Nullable: true}}
	}
	assertStructure(t, kind, handle, "zz_parent", want)

	if _, err := ReadTableStructure(context.Background(), handle, "zz_absent"); err == nil || !strings.Contains(err.Error(), "当前模式里没有表 zz_absent") {
		t.Errorf("读不存在的表的报错 = %v, want 写明当前模式里没有这张表", err)
	}
}

// assertStructure 断言读出的结构与 want 逐项相同，不同时写出两边。
func assertStructure(t *testing.T, kind dialect.Kind, handle *dbstore.Handle, table string, want TableStructure) {
	t.Helper()
	got, err := ReadTableStructure(context.Background(), handle, table)
	if err != nil {
		t.Fatalf("读取表 %s 的结构失败: %v", table, err)
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Errorf("%s 上表 %s 的结构不对：\n得到 %s\n期望 %s", kind, table, gotJSON, wantJSON)
	}
}

// primaryName 给出建表语句里命名为 zz_pk_parent 的主键约束在 kind 这个数据库上读出的名字：MySQL 的主键固定叫
// PRIMARY，SQLite 不保存主键约束的名字。
func primaryName(kind dialect.Kind) string {
	switch kind {
	case dialect.MySQL:
		return "PRIMARY"
	case dialect.SQLite:
		return ""
	}
	return "zz_pk_parent"
}

// uniqueName 给出建表语句里命名为 name 的唯一约束在 kind 这个数据库上读出的名字：SQLite 不保存唯一约束的名字。
func uniqueName(kind dialect.Kind, name string) string {
	if kind == dialect.SQLite {
		return ""
	}
	return name
}
