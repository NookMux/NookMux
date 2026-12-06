package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"github.com/godoes/gorm-dameng"
	"github.com/godoes/gorm-kingbase"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// handleKinds 按固定顺序列出六种数据库。
var handleKinds = []dialect.Kind{dialect.SQLite, dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}

// handleRow 是句柄测试的模型：自增主键、三个保留字列 key / group / model、可空的字符串、整数、
// 布尔列、整数秒列 at、字节串列与软删除列。
type handleRow struct {
	Id        int64          `gorm:"primaryKey"`
	Key       string         `gorm:"column:key;type:varchar(64)"`
	Group     string         `gorm:"column:group;type:varchar(64)"`
	Model     string         `gorm:"column:model;type:varchar(64)"`
	Name      *string        `gorm:"column:name;type:varchar(255)"`
	At        int64          `gorm:"column:at"`
	Amount    *int64         `gorm:"column:amount"`
	Enabled   *bool          `gorm:"column:enabled"`
	Data      []byte         `gorm:"column:data"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (handleRow) TableName() string { return "dbstore_handle_rows" }

// dryRunPlaceholder 是不连库打开各方言时用的占位连接串：只指向本机一个不监听的端口，
// 不含任何真实账号。DryRun 下驱动不会发起连接。
const dryRunPlaceholder = "127.0.0.1:1"

// openDryRun 不连库地打开 kind 的 GORM 方言：语句只生成、不执行，用来比对语句文本。
func openDryRun(t *testing.T, kind dialect.Kind) *gorm.DB {
	t.Helper()
	var dialector gorm.Dialector
	switch kind {
	case dialect.SQLite:
		dialector = sqlite.Open("file::memory:?cache=shared")
	case dialect.MySQL:
		dialector = mysql.New(mysql.Config{DSN: "tcp(" + dryRunPlaceholder + ")/dry", SkipInitializeWithVersion: true})
	case dialect.PostgreSQL:
		dialector = postgres.New(postgres.Config{DSN: "host=127.0.0.1 port=1 dbname=dry sslmode=disable"})
	case dialect.OpenGauss:
		dialector = postgres.New(postgres.Config{DriverName: "opengauss", DSN: "host=127.0.0.1 port=1 dbname=dry sslmode=disable"})
	case dialect.Kingbase:
		dialector = kingbase.New(kingbase.Config{DSN: "host=127.0.0.1 port=1 dbname=dry sslmode=disable"})
	case dialect.Dameng:
		dialector = dameng.Open("dm://SYSDBA@" + dryRunPlaceholder)
	default:
		t.Fatalf("没有为 %s 准备不连库的打开方式", kind)
	}
	db, err := gorm.Open(dialector, &gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("不连库打开 %s 失败: %v", kind, err)
	}
	return db
}

// openDryRunHandle 不连库地打开 kind 的句柄，语句只生成、不执行。
func openDryRunHandle(t *testing.T, kind dialect.Kind) *dbstore.Handle {
	t.Helper()
	return dbstore.NewHandle(openDryRun(t, kind), kind)
}

// openSQLiteHandle 打开一个本测试专属的临时文件 SQLite 库并绑上方言，测试结束时关闭。
func openSQLiteHandle(t *testing.T) *dbstore.Handle {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "handle.db")), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接失败: %v", err)
		}
	})
	return handle
}

// intPtr 返回 n 的指针。
func intPtr(n int) *int { return &n }

// chainCase 是一条链式调用的两种写法：直接在 GORM 连接上拼，与在句柄上拼。
type chainCase struct {
	name string
	bare func(*gorm.DB) *gorm.DB
	wrap func(*dbstore.Handle) *dbstore.Handle
}

// chainCases 列出句柄遮蔽的每个链式方法，以及它们的组合。
func chainCases() []chainCase {
	return []chainCase{
		{"Model", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}) },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}) }},
		{"Table", func(db *gorm.DB) *gorm.DB { return db.Table("dbstore_handle_rows") },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Table("dbstore_handle_rows") }},
		{"Distinct", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Distinct("key") },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Distinct("key") }},
		{"Select", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).Select("?, COUNT(*) AS ?", clause.Column{Name: "group"}, clause.Column{Name: "total"})
		},
			func(h *dbstore.Handle) *dbstore.Handle {
				return h.Model(&handleRow{}).Select("?, COUNT(*) AS ?", clause.Column{Name: "group"}, clause.Column{Name: "total"})
			}},
		{"Omit", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Omit("data") },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Omit("data") }},
		{"Where", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"})
		},
			func(h *dbstore.Handle) *dbstore.Handle {
				return h.Model(&handleRow{}).Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"})
			}},
		{"Not", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Not("key = ?", "a") },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Not("key = ?", "a") }},
		{"Or", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Where("key = ?", "a").Or("key = ?", "b") },
			func(h *dbstore.Handle) *dbstore.Handle {
				return h.Model(&handleRow{}).Where("key = ?", "a").Or("key = ?", "b")
			}},
		{"Joins", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).Joins("JOIN ? ON ? = ?", clause.Table{Name: "dbstore_handle_peers"}, clause.Column{Table: "dbstore_handle_peers", Name: "id"}, clause.Column{Table: "dbstore_handle_rows", Name: "id"})
		}, func(h *dbstore.Handle) *dbstore.Handle {
			return h.Model(&handleRow{}).Joins("JOIN ? ON ? = ?", clause.Table{Name: "dbstore_handle_peers"}, clause.Column{Table: "dbstore_handle_peers", Name: "id"}, clause.Column{Table: "dbstore_handle_rows", Name: "id"})
		}},
		{"Having", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Having("COUNT(*) > ?", 1) },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Having("COUNT(*) > ?", 1) }},
		{"Order", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}, Desc: true})
		}, func(h *dbstore.Handle) *dbstore.Handle {
			return h.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}, Desc: true})
		}},
		{"Limit 与 Offset", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Limit(10).Offset(5) },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Limit(10).Offset(5) }},
		{"Unscoped", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Unscoped() },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Unscoped() }},
		{"Clauses", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).Clauses(clause.Limit{Limit: intPtr(2), Offset: 1})
		},
			func(h *dbstore.Handle) *dbstore.Handle {
				return h.Model(&handleRow{}).Clauses(clause.Limit{Limit: intPtr(2), Offset: 1})
			}},
		{"Group", func(db *gorm.DB) *gorm.DB { return db.Model(&handleRow{}).Group("key") },
			func(h *dbstore.Handle) *dbstore.Handle { return h.Model(&handleRow{}).Group("key") }},
		{"组合", func(db *gorm.DB) *gorm.DB {
			return db.Model(&handleRow{}).
				Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"}).
				Not("key = ?", "a").
				Select("?, COUNT(*) AS ?", clause.Column{Name: "model"}, clause.Column{Name: "total"}).
				Omit("data").
				Group("model").
				Having("COUNT(*) > ?", 1).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "model"}}).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "total"}, Desc: true}).
				Clauses(clause.Limit{Limit: intPtr(20), Offset: 3})
		}, func(h *dbstore.Handle) *dbstore.Handle {
			return h.Model(&handleRow{}).
				Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"}).
				Not("key = ?", "a").
				Select("?, COUNT(*) AS ?", clause.Column{Name: "model"}, clause.Column{Name: "total"}).
				Omit("data").
				Group("model").
				Having("COUNT(*) > ?", 1).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "model"}}).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "total"}, Desc: true}).
				Clauses(clause.Limit{Limit: intPtr(20), Offset: 3})
		}},
	}
}

// buildStatement 让 DryRun 会话上的查询生成语句，返回语句文本与绑定参数。
func buildStatement(t *testing.T, tx *gorm.DB) (string, []any) {
	t.Helper()
	result := tx.Find(&[]handleRow{})
	if result.Error != nil {
		t.Fatalf("生成语句失败: %v", result.Error)
	}
	sql := result.Statement.SQL.String()
	if sql == "" {
		t.Fatal("查询没有生成语句")
	}
	return sql, result.Statement.Vars
}

// TestHandleChainMatchesGORMStatement 句柄的链式方法与 GORM 同名方法生成的语句相同：同一个连接上
// 用同样的参数各拼一条查询，语句文本与绑定参数逐项相等。六种方言各拼一遍。
func TestHandleChainMatchesGORMStatement(t *testing.T) {
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		for _, c := range chainCases() {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				wantSQL, wantVars := buildStatement(t, c.bare(session))
				gotSQL, gotVars := buildStatement(t, c.wrap(handle).DB)
				if gotSQL != wantSQL {
					t.Errorf("句柄拼出的语句与 GORM 不同：\n got %s\nwant %s", gotSQL, wantSQL)
				}
				if !reflect.DeepEqual(gotVars, wantVars) {
					t.Errorf("句柄拼出的绑定参数与 GORM 不同：\n got %#v\nwant %#v", gotVars, wantVars)
				}
			})
		}
	}
}

// TestHandleChainKeepsDialect 每个链式方法返回的仍是句柄，带着同一个方言。
func TestHandleChainKeepsDialect(t *testing.T) {
	for _, kind := range handleKinds {
		handle := openDryRunHandle(t, kind)
		for _, c := range chainCases() {
			if got := c.wrap(handle); got.Dialect != handle.Dialect || got.Kind() != kind {
				t.Errorf("%s：%s 之后句柄的方言 = %s, want %s", kind, c.name, got.Kind(), kind)
			}
		}
		if got := handle.WithContext(context.Background()); got.Dialect != handle.Dialect {
			t.Errorf("%s：WithContext 之后句柄丢了方言", kind)
		}
	}
}

// TestHandleWithContextKeepsContext WithContext 给语句换上的上下文一路带到生成的语句里。
func TestHandleWithContextKeepsContext(t *testing.T) {
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "probe")
	for _, kind := range handleKinds {
		scoped := openDryRunHandle(t, kind).WithContext(ctx).Model(&handleRow{})
		if scoped.Statement.Context.Value(contextKey{}) != "probe" {
			t.Errorf("%s：WithContext 之后语句的上下文不是给定的那个", kind)
		}
	}
}

// TestHandleUnwrapsHandleUsedAsSubquery 句柄作子查询传给条件、表名与 Expr 时，生成的语句与
// 直接传 GORM 连接相同；GORM 连接上的子查询把列名经 ? 传入，与句柄给普通名字加引号的写法对应。
func TestHandleUnwrapsHandleUsedAsSubquery(t *testing.T) {
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		bareSub := session.Table("dbstore_handle_rows").Select("?", clause.Column{Name: "id"}).Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"})
		handleSub := handle.Table("dbstore_handle_rows").Select("id").Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: "g"})

		cases := []struct {
			name string
			bare func() (string, []any)
			wrap func() (string, []any)
		}{
			{"作 IN 的子查询", func() (string, []any) {
				return buildStatement(t, session.Model(&handleRow{}).Where("? IN (?)", clause.Column{Name: "at"}, bareSub))
			},
				func() (string, []any) {
					return buildStatement(t, handle.Model(&handleRow{}).Where("? IN (?)", clause.Column{Name: "at"}, handleSub).DB)
				}},
			{"作表名", func() (string, []any) {
				return buildStatement(t, session.Table("(?) AS ?", bareSub, clause.Table{Name: "peers"}))
			},
				func() (string, []any) {
					return buildStatement(t, handle.Table("(?) AS ?", handleSub, clause.Table{Name: "peers"}).DB)
				}},
			{"作比较条件的子查询", func() (string, []any) {
				return buildStatement(t, session.Table("dbstore_handle_rows").Where("? < (?)", clause.Column{Name: "at"}, bareSub))
			}, func() (string, []any) {
				return buildStatement(t, handle.Table("dbstore_handle_rows").Where("? < (?)", clause.Column{Name: "at"}, handleSub).DB)
			}},
			{"经 Expr 作 EXISTS 的子查询", func() (string, []any) {
				return buildStatement(t, session.Table("dbstore_handle_rows").Where(gorm.Expr("EXISTS (?)", bareSub)))
			}, func() (string, []any) {
				return buildStatement(t, handle.Table("dbstore_handle_rows").Where(dbstore.Expr("EXISTS (?)", handleSub)).DB)
			}},
		}
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				wantSQL, wantVars := c.bare()
				gotSQL, gotVars := c.wrap()
				if gotSQL != wantSQL {
					t.Errorf("句柄拼出的语句与 GORM 不同：\n got %s\nwant %s", gotSQL, wantSQL)
				}
				if !reflect.DeepEqual(gotVars, wantVars) {
					t.Errorf("句柄拼出的绑定参数与 GORM 不同：\n got %#v\nwant %#v", gotVars, wantVars)
				}
				if !strings.Contains(gotSQL, "SELECT") || strings.Count(gotSQL, "SELECT") < 2 {
					t.Errorf("语句里应当带着子查询：%s", gotSQL)
				}
			})
		}
	}
}

// TestHandleTransactionPassesBoundHandle Transaction 交给回调的是带同一方言的句柄；回调返回错误
// 即回滚，回调里的建表与写入都不留下。
func TestHandleTransactionPassesBoundHandle(t *testing.T) {
	handle := openSQLiteHandle(t)
	errRollback := errors.New("调用方回滚")
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if tx.Dialect != handle.Dialect || tx.Kind() != dialect.SQLite {
			t.Errorf("事务句柄的方言 = %s, want 与外层相同的 %s", tx.Kind(), handle.Kind())
		}
		if err := tx.AutoMigrate(&handleRow{}); err != nil {
			t.Fatalf("事务里建表失败: %v", err)
		}
		if err := tx.Model(&handleRow{}).Create(map[string]any{"key": "k"}).Error; err != nil {
			t.Fatalf("事务里写入失败: %v", err)
		}
		var count int64
		if err := tx.Model(&handleRow{}).Count(&count).Error; err != nil || count != 1 {
			t.Errorf("事务里的行数 = %d, %v, want 1, nil", count, err)
		}
		// 嵌套调用拿到的事务句柄同样带着方言。
		return tx.Transaction(func(inner *dbstore.Handle) error {
			if inner.Dialect != handle.Dialect {
				t.Errorf("嵌套事务句柄的方言 = %s, want %s", inner.Kind(), handle.Kind())
			}
			return errRollback
		})
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Transaction 的错误 = %v, want 调用方的错误", err)
	}
	if handle.Migrator().HasTable(&handleRow{}) {
		t.Error("回滚之后事务里建的表不应留下")
	}
}

// TestBindKeepsDialectOnDerivedConnection Bind 把句柄的方言带到 GORM 派生出的连接上，派生的句柄
// 照常链式调用。
func TestBindKeepsDialectOnDerivedConnection(t *testing.T) {
	handle := openSQLiteHandle(t)
	tx := handle.DB.Begin()
	t.Cleanup(func() { _ = tx.Rollback() })

	bound := handle.Bind(tx)
	if bound.DB != tx {
		t.Error("Bind 返回的句柄应当包着传入的连接")
	}
	if bound.Dialect != handle.Dialect {
		t.Errorf("Bind 返回的方言与句柄不同")
	}
	if got := bound.Model(&handleRow{}); got.Dialect != handle.Dialect {
		t.Error("Bind 返回的句柄经 Model 之后丢了方言")
	}
}

// TestBindRejectsConnectionOfOtherKind 把一种数据库的方言绑到另一种数据库的连接上时 panic，
// 信息点名两边各是哪种数据库；六种数据库两两组合都如此。
func TestBindRejectsConnectionOfOtherKind(t *testing.T) {
	for _, handleKind := range handleKinds {
		handle := openDryRunHandle(t, handleKind)
		for _, connectionKind := range handleKinds {
			if connectionKind == handleKind {
				continue
			}
			t.Run(string(handleKind)+"→"+string(connectionKind), func(t *testing.T) {
				defer func() {
					r := recover()
					if r == nil {
						t.Fatalf("把 %s 的方言绑到 %s 的连接上没有 panic", handleKind, connectionKind)
					}
					message, _ := r.(string)
					if !strings.Contains(message, string(handleKind)) || !strings.Contains(message, string(connectionKind)) {
						t.Errorf("panic 信息应点名两种数据库，得到 %q", r)
					}
				}()
				handle.Bind(openDryRun(t, connectionKind))
			})
		}
	}
}

// otherDialector 是六种受支持数据库之外的驱动，只用来验证句柄不接受陌生驱动的连接。
type otherDialector struct{}

func (otherDialector) Name() string                    { return "other" }
func (otherDialector) Initialize(*gorm.DB) error       { return nil }
func (otherDialector) Migrator(*gorm.DB) gorm.Migrator { return nil }
func (otherDialector) BindVarTo(writer clause.Writer, _ *gorm.Statement, _ any) {
	_ = writer.WriteByte('?')
}
func (otherDialector) QuoteTo(writer clause.Writer, str string)       { _, _ = writer.WriteString(str) }
func (otherDialector) Explain(sql string, _ ...any) string            { return sql }
func (otherDialector) DataTypeOf(*schema.Field) string                { return "" }
func (otherDialector) DefaultValueOf(*schema.Field) clause.Expression { return nil }

// TestBindRejectsUnsupportedDriver 连接来自六种受支持数据库之外的驱动时 panic。
func TestBindRejectsUnsupportedDriver(t *testing.T) {
	db, err := gorm.Open(otherDialector{}, &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("打开陌生驱动失败: %v", err)
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("把方言绑到陌生驱动的连接上没有 panic")
		}
		if message, _ := r.(string); !strings.Contains(message, "other") {
			t.Errorf("panic 信息应点名驱动的名字，得到 %q", r)
		}
	}()
	openSQLiteHandle(t).Bind(db)
}

// TestBindSurfacesWrongKindBoundByNewHandle NewHandle 不看驱动、按给定的种类绑方言；种类给错时，
// 句柄一派生连接（开事务、Transaction）就在 Bind 处暴露。
func TestBindSurfacesWrongKindBoundByNewHandle(t *testing.T) {
	db := openDryRun(t, dialect.SQLite)
	mislabeled := dbstore.NewHandle(db, dialect.MySQL)
	tx := db.Begin()
	t.Cleanup(func() { _ = tx.Rollback() })
	for name, bind := range map[string]func(){
		"Bind":        func() { mislabeled.Bind(tx) },
		"Transaction": func() { _ = mislabeled.Transaction(func(*dbstore.Handle) error { return nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("种类给错的句柄经 %s 派生连接时没有 panic", name)
				}
			}()
			bind()
		})
	}
}

// TestNewHandleRejectsUnknownKind 种类不是六种数据库之一时 NewHandle panic。
func TestNewHandleRejectsUnknownKind(t *testing.T) {
	db := openDryRun(t, dialect.SQLite)
	for _, kind := range []dialect.Kind{"", "dm", "SQLite", "oracle"} {
		func() {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("NewHandle(…, %q) 没有 panic", kind)
				}
				if message, _ := r.(string); !strings.Contains(message, string(kind)) {
					t.Errorf("panic 信息应点名种类，得到 %q", r)
				}
			}()
			dbstore.NewHandle(db, kind)
		}()
	}
}

// TestKindToDBType 种类与 internal/infra/db 类型名的对照：只有达梦两边写法不同；未登记的种类 panic。
func TestKindToDBType(t *testing.T) {
	want := map[dialect.Kind]string{
		dialect.SQLite:     infradb.DatabaseTypeSQLite,
		dialect.MySQL:      infradb.DatabaseTypeMySQL,
		dialect.PostgreSQL: infradb.DatabaseTypePostgreSQL,
		dialect.OpenGauss:  infradb.DatabaseTypeOpenGauss,
		dialect.Kingbase:   infradb.DatabaseTypeKingbase,
		dialect.Dameng:     infradb.DatabaseTypeDM,
	}
	for kind, dbType := range want {
		if got := dbstore.KindToDBType(kind); got != dbType {
			t.Errorf("KindToDBType(%s) = %q, want %q", kind, got, dbType)
		}
	}
	if got := dbstore.KindToDBType(dialect.Dameng); got == "dameng" {
		t.Error("达梦的类型名应是 dm，与种类 dameng 不同")
	}
	for _, kind := range []dialect.Kind{"", "dm", "oracle"} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("KindToDBType(%q) 没有 panic", kind)
				}
			}()
			dbstore.KindToDBType(kind)
		}()
	}
}

// TestMainKindFollowsHandle 主库种类取自主库句柄；句柄未打开时为空串。
func TestMainKindFollowsHandle(t *testing.T) {
	previous := dbstore.DB
	t.Cleanup(func() { dbstore.DB = previous })
	dbstore.DB = nil
	if got := dbstore.MainKind(); got != "" {
		t.Errorf("主库句柄未打开时 MainKind() = %q, want 空串", got)
	}
	for _, kind := range handleKinds {
		dbstore.DB = openDryRunHandle(t, kind)
		if got := dbstore.MainKind(); got != kind {
			t.Errorf("MainKind() = %s, want %s", got, kind)
		}
	}
}

// TestOpenRejectsUnknownKind Open 不认识的数据库种类时报错并点名它。
func TestOpenRejectsUnknownKind(t *testing.T) {
	_, err := dbstore.Open("oracle", "")
	if err == nil || !strings.Contains(err.Error(), "oracle") {
		t.Fatalf("Open 陌生种类的错误 = %v, want 点名 oracle", err)
	}
}

// TestHandleSQLDBAndClose SQLDB 取到句柄的连接池；Close 关掉它，之后再借连接即失败。
func TestHandleSQLDBAndClose(t *testing.T) {
	handle := openSQLiteHandle(t)
	sqlDB, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("SQLDB 失败: %v", err)
	}
	pool, err := handle.DB.DB()
	if err != nil || pool != sqlDB {
		t.Fatalf("SQLDB 返回的连接池与 GORM 连接的不是同一个：%v", err)
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	if err := sqlDB.Ping(); err == nil {
		t.Error("Close 之后连接池不应再借出连接")
	}
}

// statementRecorder 记录 GORM 输出的语句文本，占位符原样保留、不代入值。它按日志级别决定是否
// 取语句：级别低于 Info 时与生产日志器一样不记。GORM 每输出一条语句都先在取文本的回调里调用
// 日志器的 ParamsFilter，原始语句在那里取到。
type statementRecorder struct {
	gormlogger.Interface
	level gormlogger.LogLevel
	// statements 是共用的记录：LogMode 返回的副本与原记录器记在同一处。
	statements *[]string
}

// newStatementRecorder 建一个在 level 级别下取语句的记录器。
func newStatementRecorder(level gormlogger.LogLevel) *statementRecorder {
	var statements []string
	return &statementRecorder{Interface: gormlogger.Discard, level: level, statements: &statements}
}

func (r *statementRecorder) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
	cloned := *r
	cloned.level = level
	return &cloned
}

func (r *statementRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	if r.level >= gormlogger.Info {
		fc()
	}
}

func (r *statementRecorder) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	*r.statements = append(*r.statements, sql)
	return sql, nil
}

// take 返回到目前为止记录到的语句，并清空记录。
func (r *statementRecorder) take() []string {
	statements := *r.statements
	*r.statements = nil
	return statements
}

// openSQLiteRecorded 打开一个本测试专属的临时文件 SQLite 库，日志器记录发往数据库的每条语句，
// 测试结束时关闭。
func openSQLiteRecorded(t *testing.T) (*dbstore.Handle, *statementRecorder) {
	t.Helper()
	recorder := newStatementRecorder(gormlogger.Info)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "recorded.db")), &gorm.Config{Logger: recorder})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接失败: %v", err)
		}
	})
	return handle, recorder
}

// 语句文本的基线在 testdata/<库>/<用例>.sql，占位符原样保留、不代入值。基线不存在且设置了
// NOOKMUX_TEST_RECORD_BASELINE=1 时写入，只在确认过语句的有意变化之后才这样做。

// assertStatementBaseline 让 build 在 kind 的方言下生成一条查询，把语句文本与 testdata/<库>/<name>.sql
// 的基线比对。
func assertStatementBaseline(t *testing.T, kind dialect.Kind, name string, build func(h *dbstore.Handle) *gorm.DB) {
	t.Helper()
	recorder := newStatementRecorder(gormlogger.Info)
	handle := dbstore.NewHandle(openDryRun(t, kind).Session(&gorm.Session{DryRun: true, Logger: recorder}), kind)
	var rows []handleRow
	if err := build(handle).Find(&rows).Error; err != nil {
		t.Fatalf("%s：生成语句失败: %v", kind, err)
	}
	statements := recorder.take()
	if len(statements) != 1 {
		t.Fatalf("%s：记录到 %d 条语句，应为 1 条：%q", kind, len(statements), statements)
	}
	statement := statements[0]

	path := filepath.Join("testdata", string(kind), name+".sql")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) && os.Getenv("NOOKMUX_TEST_RECORD_BASELINE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("%s：建 testdata 目录失败: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(statement+"\n"), 0o644); err != nil {
			t.Fatalf("%s：写基线文件 %s 失败: %v", name, path, err)
		}
		t.Logf("已生成基线文件 %s", path)
		return
	}
	if err != nil {
		t.Fatalf("%s：读取基线 %s 失败: %v", name, path, err)
	}
	if string(raw) != statement+"\n" {
		t.Errorf("%s：%s 的语句文本与基线 %s 不一致，- 是基线、+ 是实际：\n%s", name, kind, path, diffLines(string(raw), statement+"\n"))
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

// TestGroupRejectsNonColumnArguments Group 只接受单个列名、clause.Column 与句柄 TimeBucket 的结果；
// 其它形态在返回的句柄上报错，错误沿链带下去，没有语句发往数据库。
func TestGroupRejectsNonColumnArguments(t *testing.T) {
	handle, recorder := openSQLiteRecorded(t)
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	recorder.take()

	rejected := []struct {
		name    string
		columns []any
		want    string
	}{
		{"逗号分隔的多列", []any{"key, group"}, "不是单个普通标识符"},
		{"带表名的列", []any{"dbstore_handle_rows.key"}, "不是单个普通标识符"},
		{"表达式", []any{"COUNT(*)"}, "不是单个普通标识符"},
		{"带别名的表达式", []any{"at - (at % 60) AS bucket"}, "不是单个普通标识符"},
		{"空串", []any{""}, "不是单个普通标识符"},
		{"合法的列里混着一个非法的", []any{"key", "count(*)"}, "不是单个普通标识符"},
		{"表达式子句", []any{clause.Expr{SQL: "COUNT(*)"}}, "Group 不接受 clause.Expr"},
		{"整数", []any{1}, "Group 不接受 int"},
		{"没有参数", nil, "Group 需要至少一个列"},
	}
	for _, c := range rejected {
		t.Run(c.name, func(t *testing.T) {
			err := handle.Model(&handleRow{}).Group(c.columns...).Where("key = ?", "a").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&[]handleRow{}).Error
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Group 的错误 = %v, want 含 %q", err, c.want)
			}
		})
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Errorf("被拒绝的 Group 仍向数据库发送了语句：%q", statements)
	}
	if err := handle.Model(&handleRow{}).Group("key").Find(&[]handleRow{}).Error; err != nil {
		t.Fatalf("合法的 Group 查询失败: %v", err)
	}
	if statements := recorder.take(); len(statements) != 1 || !strings.Contains(statements[0], "GROUP BY") {
		t.Errorf("合法的 Group 应向数据库发送一条带 GROUP BY 的语句，实际：%q", statements)
	}
}

// TestHandleDebugLogsStatements Debug 返回的仍是带方言的句柄，其后的每条语句都送到日志器；不开 Debug
// 时普通语句不记。
func TestHandleDebugLogsStatements(t *testing.T) {
	// 日志级别取生产默认的 Warn：低于 Info，语句不进日志。
	recorder := newStatementRecorder(gormlogger.Warn)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "debug.db")), &gorm.Config{Logger: recorder})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接失败: %v", err)
		}
	})
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Fatalf("日志级别为 Warn 时建表语句不应进日志，实际记录了 %q", statements)
	}

	var rows []handleRow
	if err := handle.Model(&handleRow{}).Find(&rows).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Fatalf("不开 Debug 时普通语句不应进日志，实际记录了 %q", statements)
	}

	debug := handle.Debug()
	if debug.Dialect != handle.Dialect {
		t.Errorf("Debug 之后句柄的方言 = %s, want %s", debug.Kind(), handle.Kind())
	}
	if err := debug.Model(&handleRow{}).Find(&rows).Error; err != nil {
		t.Fatalf("Debug 之后的查询失败: %v", err)
	}
	if statements := recorder.take(); len(statements) != 1 || !strings.Contains(statements[0], "SELECT") {
		t.Fatalf("Debug 之后语句应进日志，实际记录了 %q", statements)
	}

	// Debug 只影响它返回的句柄，原句柄照旧。
	if err := handle.Model(&handleRow{}).Find(&rows).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Fatalf("Debug 不应影响原句柄，实际记录了 %q", statements)
	}
}

// TestHandleSessionKeepsDialectAndAppliesConfig Session 返回的仍是带方言的句柄，会话设置照常生效。
func TestHandleSessionKeepsDialectAndAppliesConfig(t *testing.T) {
	handle := openSQLiteHandle(t)
	session := handle.Session(&gorm.Session{CreateBatchSize: 7, SkipDefaultTransaction: true})
	if session.Dialect != handle.Dialect {
		t.Errorf("Session 之后句柄的方言 = %s, want %s", session.Kind(), handle.Kind())
	}
	if session.DB.CreateBatchSize != 7 || !session.DB.SkipDefaultTransaction {
		t.Errorf("Session 的配置没有生效：CreateBatchSize = %d, SkipDefaultTransaction = %v", session.DB.CreateBatchSize, session.DB.SkipDefaultTransaction)
	}
	if handle.DB.CreateBatchSize != 0 {
		t.Errorf("Session 不应改动原句柄，原句柄的 CreateBatchSize = %d", handle.DB.CreateBatchSize)
	}
}

// createHandleRow 在 handle 上以 map 行给 handleRow 的表写入一行 key。
func createHandleRow(handle *dbstore.Handle, key string) error {
	return handle.Model(&handleRow{}).Create(map[string]any{"key": key}).Error
}

// handleRowKeys 返回 handleRow 的表里全部行的 key，按 key 升序。
func handleRowKeys(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return pluckColumn(t, handle.Model(&handleRow{}), "key")
}

// TestHandleNestedTransactionUndoesOnlyInnerWrites 嵌套的 Transaction：内层返回错误时只撤销内层的写入，
// 外层照常继续并提交；外层返回错误时，内层已经「提交」的写入一并撤销。
func TestHandleNestedTransactionUndoesOnlyInnerWrites(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	errInner := errors.New("内层回滚")
	errOuter := errors.New("外层回滚")

	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := createHandleRow(tx, "a"); err != nil {
			return err
		}
		err := tx.Transaction(func(inner *dbstore.Handle) error {
			if err := createHandleRow(inner, "b"); err != nil {
				return err
			}
			if got := handleRowKeys(t, inner); !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("内层事务里可见的行 = %q, want [a b]", got)
			}
			return errInner
		})
		if !errors.Is(err, errInner) {
			t.Fatalf("内层 Transaction 的错误 = %v, want 内层的错误", err)
		}
		if err := createHandleRow(tx, "c"); err != nil {
			return fmt.Errorf("内层回滚之后外层的写入失败: %w", err)
		}
		if got := handleRowKeys(t, tx); !slices.Equal(got, []string{"a", "c"}) {
			t.Errorf("内层回滚之后外层事务里可见的行 = %q, want [a c]", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("外层 Transaction 失败: %v", err)
	}
	if got, want := handleRowKeys(t, handle), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("提交之后表里的 key = %q, want %q", got, want)
	}

	err = handle.Transaction(func(tx *dbstore.Handle) error {
		if err := createHandleRow(tx, "d"); err != nil {
			return err
		}
		if err := tx.Transaction(func(inner *dbstore.Handle) error { return createHandleRow(inner, "e") }); err != nil {
			return err
		}
		return errOuter
	})
	if !errors.Is(err, errOuter) {
		t.Fatalf("外层 Transaction 的错误 = %v, want 外层的错误", err)
	}
	if got, want := handleRowKeys(t, handle), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("外层回滚之后表里的 key = %q, want %q（内层的写入一并撤销）", got, want)
	}
}
