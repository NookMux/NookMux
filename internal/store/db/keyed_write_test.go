package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// openKeyedSQLite 打开一个本测试专属的临时文件 SQLite 库，建出按键写入测试的表，测试结束时关闭。
func openKeyedSQLite(t *testing.T) *dbstore.Handle {
	t.Helper()
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(keyedModels()...); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return handle
}

// keyedWriteCall 是一次按键写入调用：在给定的句柄上写入 rows。attempts 是失败发生在第二批时它发出的写入
// 语句条数（非达梦）与达梦上的条数。
type keyedWriteCall struct {
	name     string
	write    func(h *dbstore.Handle, rows *[]keyedRow) error
	attempts int
	// damengAttempts 是达梦上的条数：只插入语句出错后整批重做，共执行 3 次。
	damengAttempts int
}

var keyedWriteCalls = []keyedWriteCall{
	{"Upsert", func(h *dbstore.Handle, rows *[]keyedRow) error { return h.Upsert(rows, keyedSpec) }, 2, 2},
	{"InsertIgnore", func(h *dbstore.Handle, rows *[]keyedRow) error { return h.InsertIgnore(rows, keyedKey) }, 2, 4},
}

// assertKeyedUpsertBehavior 在 handle 上核对 Upsert 的基本行为。keyedRow、keyedCompositeRow、keyedSoftRow 的表须已建好。
func assertKeyedUpsertBehavior(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	assertRows := func(t *testing.T, want ...string) {
		t.Helper()
		if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
			t.Fatalf("表里的行 =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}

	t.Run("Key 没有既有行时插入整行", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		rows := []keyedRow{newKeyedRow("k2", "g2", "n2", "t2"), newKeyedRow("k1", "g1", "n1", "t1")}
		if err := handle.Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		// status 带默认值标签，调用方的零值落成默认值；created_at 取当前时间。
		assertRows(t,
			`k1 | group=g1 | name="n1" | note="t1" | remark=<NULL> | status=7 | created_at=已填`,
			`k2 | group=g2 | name="n2" | note="t2" | remark=<NULL> | status=7 | created_at=已填`,
		)
	})

	t.Run("单个模型的指针", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		row := newKeyedRow("solo", "g", "n", "t")
		if err := handle.Upsert(&row, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		assertRows(t, `solo | group=g | name="n" | note="t" | remark=<NULL> | status=7 | created_at=已填`)
	})

	t.Run("Key 已有既有行时只换 Overwrite 列", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		// 既有行的 status 是 3、created_at 为空，都不在覆盖范围里。
		insertKeyedRows(t, handle, map[string]any{"key": "k1", "group": "kept", "name": "old", "note": "old", "status": 3})
		rows := []keyedRow{newKeyedRow("k3", "g3", "n3", "t3"), newKeyedRow("k1", "changed", "new", "new")}
		if err := handle.Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		assertRows(t,
			`k1 | group=kept | name="new" | note="new" | remark=<NULL> | status=3 | created_at=<零值>`,
			`k3 | group=g3 | name="n3" | note="t3" | remark=<NULL> | status=7 | created_at=已填`,
		)
	})

	t.Run("覆盖值是 NULL", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		first := newKeyedRow("k1", "g", "n1", "t1")
		first.Remark = keyedName("r1")
		if err := handle.Upsert(&[]keyedRow{first}, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		if err := handle.Upsert(&[]keyedRow{newKeyedRow("k1", "ignored", "n2", "t2")}, keyedSpec); err != nil {
			t.Fatalf("以 NULL 覆盖的 Upsert 失败: %v", err)
		}
		assertRows(t, `k1 | group=g | name="n2" | note="t2" | remark=<NULL> | status=7 | created_at=已填`)
		third := newKeyedRow("k1", "ignored", "n3", "t3")
		third.Remark = keyedName("r3")
		if err := handle.Upsert(&[]keyedRow{third}, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		assertRows(t, `k1 | group=g | name="n3" | note="t3" | remark="r3" | status=7 | created_at=已填`)
	})

	t.Run("值相同的覆盖不改动行", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		rows := []keyedRow{newKeyedRow("k1", "g1", "n1", "t1"), newKeyedRow("k2", "g2", "n2", "t2")}
		if err := handle.Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		before := loadKeyedLines(t, handle)
		if err := handle.Upsert(&rows, keyedSpec); err != nil {
			t.Fatalf("值相同的 Upsert 失败: %v", err)
		}
		assertRows(t, before...)
	})

	t.Run("软删的行是既有行", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedSoftRow{})
		spec := dialect.UpsertSpec{Key: keyedKey, Overwrite: []string{"name"}}
		if err := handle.InsertIgnore(&[]keyedSoftRow{{Key: "k1", Name: keyedName("first")}}, keyedKey); err != nil {
			t.Fatalf("准备既有行失败: %v", err)
		}
		if err := handle.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "k1"}).Delete(&keyedSoftRow{}).Error; err != nil {
			t.Fatalf("软删 k1 失败: %v", err)
		}
		if err := handle.Upsert(&[]keyedSoftRow{{Key: "k1", Name: keyedName("again")}}, spec); err != nil {
			t.Fatalf("Upsert 软删的 key 失败: %v", err)
		}
		var rows []keyedSoftRow
		if err := handle.Unscoped().Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
			t.Fatalf("读 keyedSoftRow 的表失败: %v", err)
		}
		if len(rows) != 1 || rows[0].Name == nil || *rows[0].Name != "again" || !rows[0].DeletedAt.Valid {
			t.Fatalf("软删的行应被覆盖且仍是软删状态，实际 %+v", rows)
		}
	})

	t.Run("复合主键", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedCompositeRow{})
		// g1/m1 是既有行，enabled 不在覆盖范围内。
		insertModelRows(t, handle, &keyedCompositeRow{}, map[string]any{"group": "g1", "model": "m1", "text": "old", "enabled": true})
		rows := []keyedCompositeRow{{Group: "g1", Model: "m1", Text: "new"}, {Group: "g2", Model: "m1", Text: "c"}}
		if err := handle.Upsert(&rows, keyedCompositeSpec); err != nil {
			t.Fatalf("Upsert 失败: %v", err)
		}
		want := []string{"g1/m1=new enabled=true", "g2/m1=c enabled=false"}
		if got := keyedCompositeLines(t, handle); !slices.Equal(got, want) {
			t.Fatalf("表里的行 = %v, want %v", got, want)
		}
	})
}

// assertKeyedInsertIgnoreBehavior 在 handle 上核对 InsertIgnore 的基本行为。keyedRow、keyedCompositeRow、
// keyedSoftRow 的表须已建好。
func assertKeyedInsertIgnoreBehavior(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	t.Run("Key 已有既有行的行被跳过，既有行不被改写", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		rows := []keyedRow{newKeyedRow("k1", "g1", "n1", "t1"), newKeyedRow("k2", "g2", "n2", "t2"), newKeyedRow("k3", "g3", "n3", "t3")}
		if err := handle.InsertIgnore(&rows, keyedKey); err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		before := loadKeyedLines(t, handle)
		// 已有既有行的行与新行交错。
		again := []keyedRow{
			newKeyedRow("k3", "changed", "changed", "changed"), newKeyedRow("k4", "g4", "n4", "t4"),
			newKeyedRow("k2", "changed", "changed", "changed"), newKeyedRow("k5", "g5", "n5", "t5"),
			newKeyedRow("k1", "changed", "changed", "changed"),
		}
		if err := handle.InsertIgnore(&again, keyedKey); err != nil {
			t.Fatalf("第二次 InsertIgnore 失败: %v", err)
		}
		want := append(slices.Clone(before),
			`k4 | group=g4 | name="n4" | note="t4" | remark=<NULL> | status=7 | created_at=已填`,
			`k5 | group=g5 | name="n5" | note="t5" | remark=<NULL> | status=7 | created_at=已填`,
		)
		if got := loadKeyedLines(t, handle); !slices.Equal(got, want) {
			t.Fatalf("表里的行 =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	})

	t.Run("单个模型的指针", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedRow{})
		row := newKeyedRow("solo", "g", "n", "t")
		if err := handle.InsertIgnore(&row, keyedKey); err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		row.Note = "changed"
		if err := handle.InsertIgnore(&row, keyedKey); err != nil {
			t.Fatalf("第二次 InsertIgnore 失败: %v", err)
		}
		if got := loadKeyedLines(t, handle); !slices.Equal(got, []string{`solo | group=g | name="n" | note="t" | remark=<NULL> | status=7 | created_at=已填`}) {
			t.Fatalf("表里的行 = %q, want 第一次写入的值", got)
		}
	})

	t.Run("复合主键", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedCompositeRow{})
		first := []keyedCompositeRow{{Group: "g1", Model: "m1", Text: "a"}, {Group: "g1", Model: "m2", Text: "b"}, {Group: "g2", Model: "m1", Text: "c"}}
		if err := handle.InsertIgnore(&first, keyedCompositeKey); err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		second := []keyedCompositeRow{
			{Group: "g2", Model: "m1", Text: "X"}, {Group: "g1", Model: "m2", Text: "Y"}, {Group: "g2", Model: "m2", Text: "d"},
		}
		if err := handle.InsertIgnore(&second, keyedCompositeKey); err != nil {
			t.Fatalf("第二次 InsertIgnore 失败: %v", err)
		}
		want := []string{"g1/m1=a enabled=false", "g1/m2=b enabled=false", "g2/m1=c enabled=false", "g2/m2=d enabled=false"}
		if got := keyedCompositeLines(t, handle); !slices.Equal(got, want) {
			t.Fatalf("表里的行 = %v, want %v", got, want)
		}
	})

	t.Run("软删的行算在表里", func(t *testing.T) {
		clearKeyedTable(t, handle, &keyedSoftRow{})
		if err := handle.InsertIgnore(&[]keyedSoftRow{{Key: "k1", Name: keyedName("first")}}, keyedKey); err != nil {
			t.Fatalf("准备既有行失败: %v", err)
		}
		if err := handle.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "k1"}).Delete(&keyedSoftRow{}).Error; err != nil {
			t.Fatalf("软删 k1 失败: %v", err)
		}
		// k1 在唯一索引上已有这一行，被跳过；核对不走模型，连软删的行一起找得到，所以返回 nil。
		if err := handle.InsertIgnore(&[]keyedSoftRow{{Key: "k1", Name: keyedName("second")}, {Key: "k2", Name: keyedName("second")}}, keyedKey); err != nil {
			t.Fatalf("InsertIgnore 失败: %v", err)
		}
		var rows []keyedSoftRow
		if err := handle.Unscoped().Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
			t.Fatalf("读 keyedSoftRow 的表失败: %v", err)
		}
		if len(rows) != 2 || *rows[0].Name != "first" || !rows[0].DeletedAt.Valid || *rows[1].Name != "second" || rows[1].DeletedAt.Valid {
			t.Fatalf("表里的行不符：k1 应仍是软删的 first，k2 应是未删除的 second，实际 %+v", rows)
		}
	})
}

// TestUpsertWritesOrOverwritesByKey Upsert 按键写入或覆盖：Key 没有既有行时插入整行，已有既有行时只把
// Overwrite 列换成本次值，其余列保持既有值；单列 key、复合主键与软删的行各核对一遍。
func TestUpsertWritesOrOverwritesByKey(t *testing.T) {
	assertKeyedUpsertBehavior(t, openKeyedSQLite(t))
}

// TestInsertIgnoreSkipsExistingRows InsertIgnore 只插入 Key 上没有既有行的行，既有行不被改写。
func TestInsertIgnoreSkipsExistingRows(t *testing.T) {
	assertKeyedInsertIgnoreBehavior(t, openKeyedSQLite(t))
}

// TestUpsertTakesDefaultsAndNowLikeCreate 取值规则与 Create 相同：带默认值标签的零值字段落默认值，创建时间
// 取当前时间；两者都只落在库里的行上，调用方的行不被改写。
func TestUpsertTakesDefaultsAndNowLikeCreate(t *testing.T) {
	assertKeyedUpsertTakesDefaultsAndNowLikeCreate(t, openKeyedSQLite(t))
}

// assertKeyedUpsertTakesDefaultsAndNowLikeCreate 在 handle 上核对取值规则与 Create 相同：带默认值标签的零值
// 字段落默认值，创建时间取当前时间；两者都只落在库里的行上，调用方的行不被改写。keyedRow 的表须已建好。
func assertKeyedUpsertTakesDefaultsAndNowLikeCreate(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	rows := keyedRows(0, 3)
	before := time.Now().UTC()
	if err := handle.Upsert(&rows, keyedSpec); err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	after := time.Now().UTC()
	for i, row := range loadKeyedRows(t, handle) {
		if at := row.CreatedAt.UTC(); at.Before(before.Add(-time.Second)) || at.After(after.Add(time.Second)) {
			t.Errorf("第 %d 行的 created_at = %s，不在调用前后的一秒之内", i, at.Format(time.RFC3339Nano))
		}
	}
	if want := keyedRows(0, 3); !reflect.DeepEqual(rows, want) {
		t.Errorf("调用方的行被改写：\n got %+v\nwant %+v", rows, want)
	}
}

// assertKeyedWritesKeepCallerRows 调用前后 rows 逐字段相等：取值在副本上进行，默认值、创建时间与主键都不
// 写回调用方的行。keyedRow 的表须已建好。
func assertKeyedWritesKeepCallerRows(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	clearKeyedTable(t, handle, &keyedRow{})
	rows := keyedRows(0, 3)
	rows[1].Remark = keyedName("r")
	want := slices.Clone(rows)
	want[1].Remark = keyedName("r")
	if err := handle.Upsert(&rows, keyedSpec); err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("Upsert 之后 rows 被改写：\n got %+v\nwant %+v", rows, want)
	}
	if err := handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("InsertIgnore 失败: %v", err)
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("InsertIgnore 之后 rows 被改写：\n got %+v\nwant %+v", rows, want)
	}

	single := newKeyedRow("solo", "g", "n", "t")
	wantSingle := single
	if err := handle.Upsert(&single, keyedSpec); err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	if !reflect.DeepEqual(single, wantSingle) {
		t.Errorf("Upsert 之后单个模型被改写：\n got %+v\nwant %+v", single, wantSingle)
	}
}

// TestKeyedWritesKeepCallerRows Upsert 与 InsertIgnore 不修改调用方的内容。
func TestKeyedWritesKeepCallerRows(t *testing.T) {
	assertKeyedWritesKeepCallerRows(t, openKeyedSQLite(t))
}

// assertKeyedWritesSkipHooks Upsert 与 InsertIgnore 不经过 Create 回调链：模型的 BeforeSave、BeforeCreate、
// AfterCreate、AfterSave 与注册在创建之后的回调都不触发，钩子对行的改写也不出现。keyedHookRow 的表须已建好。
func assertKeyedWritesSkipHooks(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	clearKeyedTable(t, handle, &keyedHookRow{})
	keyedHookCalls.reset()
	const callback = "keyed_test:count_created"
	if err := handle.Callback().Create().After("gorm:create").Register(callback, func(*gorm.DB) {
		keyedHookCalls.callback++
	}); err != nil {
		t.Fatalf("注册创建回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Create().Remove(callback); err != nil {
			t.Errorf("移除创建回调失败: %v", err)
		}
	})
	assertNoHooks := func(t *testing.T) {
		t.Helper()
		if keyedHookCalls != (keyedHookCallsType{}) {
			t.Fatalf("钩子被触发：BeforeSave %d 次、BeforeCreate %d 次、AfterCreate %d 次、AfterSave %d 次、创建之后的回调 %d 次",
				keyedHookCalls.beforeSave, keyedHookCalls.beforeCreate, keyedHookCalls.afterCreate, keyedHookCalls.afterSave, keyedHookCalls.callback)
		}
	}

	rows := []keyedHookRow{{Key: "u1", Name: keyedName("n1"), Note: "t1"}, {Key: "u2", Name: keyedName("n2"), Note: "t2"}}
	if err := handle.Upsert(&rows, dialect.UpsertSpec{Key: keyedKey, Overwrite: []string{"note"}}); err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	assertNoHooks(t)
	if err := handle.InsertIgnore(&rows, keyedKey); err != nil {
		t.Fatalf("InsertIgnore 失败: %v", err)
	}
	assertNoHooks(t)
	var loaded []keyedHookRow
	if err := handle.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&loaded).Error; err != nil {
		t.Fatalf("读 keyedHookRow 的表失败: %v", err)
	}
	if len(loaded) != 2 || *loaded[0].Name != "n1" || loaded[0].Note != "t1" || *loaded[1].Name != "n2" || loaded[1].Note != "t2" {
		t.Errorf("库里的行带着钩子的改写，实际 %+v", loaded)
	}

	// 对照：Create 让每个钩子与回调各触发一次。
	created := []keyedHookRow{{Key: "c1", Name: keyedName("n"), Note: "t"}, {Key: "c2", Name: keyedName("n"), Note: "t"}}
	if err := handle.Create(&created).Error; err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	// Create 一次把两行写成一条语句，注册在创建之后的回调因此只触发一次。
	if keyedHookCalls != (keyedHookCallsType{2, 2, 2, 2, 1}) {
		t.Fatalf("Create 之后各钩子的触发次数 = %+v, want 钩子各 2 次、回调 1 次", keyedHookCalls)
	}
}

// TestKeyedWritesSkipHooks Upsert 与 InsertIgnore 不触发创建与保存的钩子，也不触发注册的创建回调。
func TestKeyedWritesSkipHooks(t *testing.T) {
	assertKeyedWritesSkipHooks(t, openKeyedSQLite(t))
}

// assertKeyedWritesReuseTransaction 在调用方的事务里调用时沿用该事务：提交之前外面看不到，调用方回滚则
// 什么都不留。keyedRow 的表须已建好。
func assertKeyedWritesReuseTransaction(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	clearKeyedTable(t, handle, &keyedRow{})
	errRollback := errors.New("调用方回滚")
	var inside, outside int64
	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Upsert(&[]keyedRow{newKeyedRow("k1", "g", "n", "t")}, keyedSpec); err != nil {
			return err
		}
		if err := tx.InsertIgnore(&[]keyedRow{newKeyedRow("k2", "g", "n", "t"), newKeyedRow("k1", "x", "x", "x")}, keyedKey); err != nil {
			return err
		}
		inside = countTable(t, tx, &keyedRow{})
		outside = countTable(t, handle, &keyedRow{})
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Transaction 的错误 = %v, want 调用方的错误", err)
	}
	if inside != 2 || outside != 0 {
		t.Errorf("事务里可见 %d 行、事务外可见 %d 行，want 2, 0", inside, outside)
	}
	if got := loadKeyedLines(t, handle); len(got) != 0 {
		t.Errorf("调用方回滚之后表里还有行：%q", got)
	}

	t.Run("上下文带进事务", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rows := keyedRows(0, 3)
		if err := handle.WithContext(ctx).Upsert(&rows, keyedSpec); err == nil {
			t.Fatal("上下文已取消的 Upsert 应报错")
		}
		if err := handle.WithContext(ctx).InsertIgnore(&rows, keyedKey); err == nil {
			t.Fatal("上下文已取消的 InsertIgnore 应报错")
		}
		if count := countTable(t, handle, &keyedRow{}); count != 0 {
			t.Errorf("上下文已取消的调用之后表里有 %d 行, want 0", count)
		}
	})
}

// TestKeyedWritesReuseTransaction 在调用方的事务里调用时沿用该事务；句柄上的上下文带进它自己开的事务。
func TestKeyedWritesReuseTransaction(t *testing.T) {
	assertKeyedWritesReuseTransaction(t, openKeyedSQLite(t))
}

// assertKeyedWritesRollbackOnFailure 超过一批的写入在第二批失败时：自己开事务的调用全部回滚，表里没有
// 任何一批的行；在调用方的事务里，失败那一批与其后各批没有写入。调用方的事务还能用（除 PostgreSQL 系之外的库），
// 调用方先前的写入与失败之前的批都还在；PostgreSQL 系上语句在数据库里出错会让调用方的事务被数据库中止，
// 调用方只能回滚，先前的写入也随之撤销。失败各做一遍「违反非空约束」与「从第二条写入语句起的故障注入」
// （注入的失败不触库，不中止事务）。keyedRow 的表须已建好。
func assertKeyedWritesRollbackOnFailure(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	dameng := handle.Kind() == dialect.Dameng
	size := keyedBatchSize(handle, keyedColumns)
	errAbort := errors.New("调用方的事务被数据库中止")
	// 三批：第二批的最后一行 name 为 NULL，写入时违反非空约束。
	failing := keyedRows(0, 2*size+5)
	failing[2*size-1].Name = nil
	firstBatch := keyedStoredLines(failing[:size])
	modes := []struct {
		name    string
		wantErr func(error) bool
	}{
		{"违反非空约束", func(err error) bool { return err != nil && !errors.Is(err, errKeyedFault) }},
		{"故障注入", func(err error) bool { return errors.Is(err, errKeyedFault) }},
	}
	for _, call := range keyedWriteCalls {
		attempts := call.attempts
		if dameng {
			attempts = call.damengAttempts
		}
		for _, mode := range modes {
			t.Run(call.name+"自己开事务、第二批"+mode.name, func(t *testing.T) {
				clearKeyedTable(t, handle, &keyedRow{})
				log := newKeyedStatementLog()
				scoped := handle.Session(&gorm.Session{Logger: log})
				if mode.name == "故障注入" {
					failKeyedWritesFrom(t, scoped, 2)
				}
				rows := slices.Clone(failing)
				if err := call.write(scoped, &rows); !mode.wantErr(err) {
					t.Fatalf("第二批失败时 %s 的错误 = %v", call.name, err)
				}
				if got := loadKeyedLines(t, handle); len(got) != 0 {
					t.Errorf("自己开事务的调用失败之后表里还有 %d 行：%q", len(got), got[:min(len(got), 3)])
				}
				if got := len(keyedWriteStatements(log.take())); got != attempts {
					t.Errorf("发出的写入语句 = %d 条, want %d 条", got, attempts)
				}
			})

			t.Run(call.name+"在调用方的事务里、第二批"+mode.name, func(t *testing.T) {
				clearKeyedTable(t, handle, &keyedRow{})
				log := newKeyedStatementLog()
				scoped := handle.Session(&gorm.Session{Logger: log})
				if mode.name == "故障注入" {
					failKeyedWritesFrom(t, scoped, 2)
				}
				rows := slices.Clone(failing)
				aborted := mode.name == "违反非空约束" && handle.Dialect.Family() == dialect.FamilyPostgreSQL
				err := scoped.Transaction(func(tx *dbstore.Handle) error {
					insertKeyedRows(t, tx, map[string]any{"key": "prior", "group": "g", "name": "n", "note": "t"})
					// 调用方自己那条 INSERT 不计入按键写入的语句。
					log.take()
					if err := call.write(tx, &rows); !mode.wantErr(err) {
						return fmt.Errorf("第二批失败时 %s 的错误 = %v", call.name, err)
					}
					if got := len(keyedWriteStatements(log.take())); got != attempts {
						t.Errorf("发出的写入语句 = %d 条, want %d 条", got, attempts)
					}
					if aborted {
						return errAbort
					}
					// 语句的错误只留在按键写入私有的实例上，调用方的事务句柄照常可用。
					insertKeyedRows(t, tx, map[string]any{"key": "after", "group": "g", "name": "n", "note": "t"})
					return nil
				})
				if aborted {
					if !errors.Is(err, errAbort) {
						t.Fatalf("调用方的事务的错误 = %v, want 调用方自己的错误", err)
					}
					if got := loadKeyedLines(t, handle); len(got) != 0 {
						t.Errorf("调用方回滚之后表里还有行：%q", got)
					}
					return
				}
				if err != nil {
					t.Fatalf("调用方的事务失败: %v", err)
				}
				// 表里按 key 升序依次是 after、第一批、prior：第二批与其后各批没有写入。
				got := loadKeyedRows(t, handle)
				if len(got) != size+2 || got[0].Key != "after" || got[len(got)-1].Key != "prior" ||
					!slices.Equal(keyedLines(got[1:len(got)-1]), firstBatch) {
					t.Errorf("提交之后表里的行不符：want after、第一批 %d 行、prior；实际 %d 行，首尾是 %q、%q",
						size, len(got), got[0].Key, got[len(got)-1].Key)
				}
			})
		}
	}
}

// TestKeyedWritesRollbackOnFailure 超过一批的写入中途失败时全部回滚；在调用方的事务里失败时先前的写入还在。
func TestKeyedWritesRollbackOnFailure(t *testing.T) {
	assertKeyedWritesRollbackOnFailure(t, openKeyedSQLite(t))
}

// keyedInvalid 是一条应当被按键写入在校验阶段拒绝的输入。
type keyedInvalid struct {
	name string
	rows any
	// key 是 Upsert 的 Key，insert 为真时是 InsertIgnore 的 key。
	key []string
	// overwrite 只给 Upsert 用，为空即 Overwrite 为空的用例。
	overwrite []string
	insert    bool
	want      string
	// dryRunOnly 为真的用例只在不触库的测试里跑：它的模型在各库建不出一致的表。
	dryRunOnly bool
}

// keyedInvalidCases 列出 kind 的库上应当被校验拒绝的输入：各库共有的规则，加上只在本库成立的规则。
// dryRun 为假时不含只在不触库的测试里跑的用例。
func keyedInvalidCases(kind dialect.Kind, dryRun bool) []keyedInvalid {
	const input = "rows 必须是模型或模型切片的非空指针"
	const notComplete = "不是模型 keyedRow 的全部主键列，也不是它某个完整唯一键的全部列"
	one := func(key string) any { return &[]keyedRow{{Key: key}} }
	note, group := []string{"note"}, []string{"group"}
	cases := []keyedInvalid{
		{"rows 为空", nil, keyedKey, note, false, input, false},
		{"rows 是切片而不是指针", []keyedRow{newKeyedRow("k1", "g", "n", "t")}, keyedKey, note, false, input, false},
		{"rows 是模型指针的切片", &[]*keyedRow{{Key: "k1"}}, keyedKey, note, false, "rows 不能是模型指针的切片", false},
		{"rows 是空切片", &[]keyedRow{}, keyedKey, note, false, gorm.ErrEmptySlice.Error(), false},
		{"Key 为空", one("k1"), nil, note, false, "Key 不能为空", false},
		{"Key 的列不存在", one("k1"), []string{"nope"}, note, false, `Key 的列 "nope" 不是模型 keyedRow 的列`, false},
		{"Key 不是完整的唯一键", one("k1"), note, group, false, "Key note " + notComplete, false},
		{"Key 多于唯一键的列", one("k1"), []string{"key", "note"}, group, false, "Key key, note " + notComplete, false},
		{"Key 的列重复", one("k1"), []string{"key", "key"}, note, false, "Key 的列 key 重复", false},
		{"Key 含自增主键", one("k1"), []string{"id"}, note, false, "Key 的列 id 是自增列，不能当 Key", false},
		{"Key 的列可空", &[]keyedNullableKeyRow{{Email: keyedName("a@example.com")}}, []string{"email"}, nil, false, "Key 的列 email 可空，不能当 Key", false},
		{"Key 是带 where 条件的部分唯一索引", &[]keyedPartialRow{{Key: "k1", Code: "c1"}}, []string{"code"}, []string{"status"}, false, "带 where 条件的部分唯一索引", false},
		{"Overwrite 为空", one("k1"), keyedKey, nil, false, "Overwrite 不能为空", false},
		{"Overwrite 的列不存在", one("k1"), keyedKey, []string{"nope"}, false, `Overwrite 的列 "nope" 不是模型 keyedRow 的列`, false},
		{"Overwrite 含 Key 的列", one("k1"), keyedKey, []string{"note", "key"}, false, "Overwrite 含 Key 的列 key", false},
		{"Overwrite 的列重复", one("k1"), keyedKey, []string{"note", "note"}, false, "Overwrite 的列 note 重复", false},
		{"同批 Key 重复", &[]keyedRow{newKeyedRow("k1", "g", "n", "t"), newKeyedRow("k2", "g", "n", "t"), newKeyedRow("k1", "g", "n", "t")},
			keyedKey, note, false, `同批里 Key 重复：第 1 行与第 3 行的 Key 都是 ("k1")`, false},
		{"自增主键取非零值", &[]keyedRow{{Id: 5, Key: "k1"}}, keyedKey, note, false, "第 1 行的自增主键 id 取了非零值 5", false},
		{"Key 的取值是表达式", &[]keyedDefaultKeyRow{{Seq: 5, Note: "a"}, {Note: "b"}}, []string{"seq"}, note, false, "第 2 行 Key 的列 seq 的取值是表达式，只能是值", true},
		{"Key 的取值是表达式（InsertIgnore）", &[]keyedDefaultKeyRow{{Seq: 5, Note: "a"}, {Note: "b"}}, []string{"seq"}, nil, true, "第 2 行 Key 的列 seq 的取值是表达式，只能是值", true},
		{"Overwrite 的取值是表达式", &[]keyedDefaultRow{{Code: "a", Alt: 3}, {Code: "b"}}, []string{"code"}, []string{"alt"}, false,
			"第 2 行 Overwrite 的列 alt 的取值是表达式，只能是值", false},
		{"Key 的列不在写入列里", &[]keyedDefaultKeyRow{{Note: "a"}}, []string{"seq"}, note, false, "Key 的列 seq 不在写入列里", true},
		{"Key 取值为 NULL", &[]keyedNotNullKeyRow{{Email: keyedName("a@example.com")}, {}}, []string{"email"}, nil, true, "第 2 行 Key 的列 email 取值为 NULL", false},
	}
	switch kind {
	case dialect.MySQL:
		cases = append(cases,
			keyedInvalid{"MySQL 上 Key 以外还有唯一索引", &[]keyedExtraUniqueRow{{Key: "k1", Code: "c1"}}, keyedKey, []string{"name"}, false,
				"MySQL 上表 dbstore_keyed_extra_unique_rows 除 Key key 外还有唯一键 uk_dbstore_keyed_extra_code（列 code）", false},
			keyedInvalid{"MySQL 上 Key 以外有带 unique 标签的列", &[]keyedTaggedRow{{Key: "k1", Code: "c1"}}, keyedKey, []string{"code"}, false,
				"MySQL 上表 dbstore_keyed_tagged_rows 除 Key key 外还有唯一键 uni_dbstore_keyed_tagged_rows_code（列 code）", false},
			keyedInvalid{"MySQL 上带 where 的部分唯一索引按全量唯一索引对待", &[]keyedPartialRow{{Key: "k1", Code: "c1"}}, keyedKey, []string{"code"}, false,
				"MySQL 上表 dbstore_keyed_partial_rows 除 Key key 外还有唯一键 uk_dbstore_keyed_partial_code（列 code）", false},
		)
	case dialect.Dameng:
		// 达梦的字符串比较不区分大小写、尾随空格视为相同。dbstore 打开达梦连接时校验实例大小写不敏感，
		// 大小写敏感的实例拒绝连接，真实库上的用例因此都落在大小写不敏感的实例上。
		for _, variant := range []struct {
			name string
			rows []keyedRow
		}{
			{"达梦上同批里大小写不同的键是重复的", []keyedRow{newKeyedRow("k1", "g", "n", "t"), newKeyedRow("K1", "g", "n", "t")}},
			{"达梦上同批里尾随空格不同的键是重复的", []keyedRow{newKeyedRow("k1", "g", "n", "t"), newKeyedRow("k1 ", "g", "n", "t")}},
		} {
			cases = append(cases,
				keyedInvalid{variant.name, &variant.rows, keyedKey, note, false, "同批里 Key 重复", false},
				keyedInvalid{variant.name + "（InsertIgnore）", &variant.rows, keyedKey, nil, true, "同批里 Key 重复", false},
			)
		}
	}
	if dryRun {
		return cases
	}
	live := cases[:0]
	for _, c := range cases {
		if !c.dryRunOnly {
			live = append(live, c)
		}
	}
	return live
}

// keyedRejects 在 handle 上调用一次被拒绝的输入，返回它的错误。
func (c keyedInvalid) run(handle *dbstore.Handle) error {
	if c.insert {
		return handle.InsertIgnore(c.rows, c.key)
	}
	return handle.Upsert(c.rows, dialect.UpsertSpec{Key: c.key, Overwrite: c.overwrite})
}

// TestKeyedWritesRejectInvalidInput 校验规则在触库之前报错：六种方言各自的 DryRun 会话上，被拒绝的输入返回
// 说明原因的错误，不发出任何语句。
func TestKeyedWritesRejectInvalidInput(t *testing.T) {
	for _, kind := range handleKinds {
		for _, c := range keyedInvalidCases(kind, true) {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				log := newKeyedStatementLog()
				err := c.run(openKeyedDryRun(t, kind, log))
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("错误 = %v, want 含 %q", err, c.want)
				}
				if statements := log.take(); len(statements) != 0 {
					t.Errorf("被拒绝的输入仍生成了语句：%q", keyedTexts(statements))
				}
			})
		}
	}
}

// TestKeyedStatementBaselines 按键写入自己发出的语句逐库与基线一致：InsertIgnore 的核对语句（只有 MySQL 带
// FOR UPDATE）与达梦上 Upsert 先按键锁住既有行的语句。
func TestKeyedStatementBaselines(t *testing.T) {
	for _, kind := range handleKinds {
		for _, c := range keyedStatementCases {
			if c.name == "upsert_lock_keys" && kind != dialect.Dameng {
				continue
			}
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				log := newKeyedStatementLog()
				// DryRun 会话下核对语句取不到行，返回 ErrDryRunModeUnsupported；语句文本已经生成。
				if err := c.run(openKeyedDryRun(t, kind, log)); err != nil && !errors.Is(err, gorm.ErrDryRunModeUnsupported) {
					t.Fatalf("生成语句失败: %v", err)
				}
				statements := log.take()
				statement, ok := c.pick(statements)
				if !ok {
					t.Fatalf("%s 上这次调用没有发出要比对的语句：%q", kind, keyedTexts(statements))
				}
				assertKeyedStatementBaseline(t, kind, c.name, statement.text)
			})
		}
	}
}

// keyedBatch 是记录到的一条按键写入语句：keys 是它各行的 Key，binds 是它的绑定参数个数。
type keyedBatch struct {
	keys  []string
	binds int
}

// keyedBatches 从一次按键写入发出的语句里取出各批按键写入语句。columns 是一行绑定值的个数，keyColumn 是
// Key 列在一行绑定值里的位置。
func keyedBatches(statements []keyedStatement, columns, keyColumn int) []keyedBatch {
	var batches []keyedBatch
	for _, statement := range keyedWriteStatements(statements) {
		if len(statement.vars)%columns != 0 {
			panic(fmt.Sprintf("语句绑定了 %d 个值，不是 %d 的整数倍：%s", len(statement.vars), columns, statement.text))
		}
		batch := keyedBatch{binds: len(keyedPlaceholder.FindAllString(statement.text, -1))}
		for i := keyColumn; i < len(statement.vars); i += columns {
			batch.keys = append(batch.keys, statement.vars[i].(string))
		}
		batches = append(batches, batch)
	}
	return batches
}

// keyedKeysOf 取出一批行的 Key。
func keyedKeysOf(rows []keyedRow) []string {
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys
}

// keyedStringsOf 取出一条语句绑定值里的全部字符串。
func keyedStringsOf(statement keyedStatement) []string {
	values := make([]string, 0, len(statement.vars))
	for _, value := range statement.vars {
		values = append(values, value.(string))
	}
	return values
}

// assertKeyedBatches 核对各批：Key 与 wantKeys 一一对应且顺序相同，除最后一批外每批取满 size，每条语句的
// 绑定参数等于行数乘列数、不超过 limit。
func assertKeyedBatches(t *testing.T, batches []keyedBatch, columns, size, limit int, wantKeys []string) {
	t.Helper()
	if len(batches) == 0 {
		t.Fatal("没有按键写入语句")
	}
	var got []string
	for i, batch := range batches {
		if batch.binds != len(batch.keys)*columns || batch.binds > limit {
			t.Errorf("第 %d 批绑定了 %d 个参数（%d 行），want %d 且不超过 %d", i+1, batch.binds, len(batch.keys), len(batch.keys)*columns, limit)
		}
		if len(batch.keys) == 0 || len(batch.keys) > size || (i < len(batches)-1 && len(batch.keys) != size) {
			t.Errorf("第 %d 批有 %d 行, want 每批 %d 行（最后一批可以少）", i+1, len(batch.keys), size)
		}
		got = append(got, batch.keys...)
	}
	if !slices.Equal(got, wantKeys) {
		at := 0
		for at < len(got) && at < len(wantKeys) && got[at] == wantKeys[at] {
			at++
		}
		t.Errorf("各批的 Key 与按 Key 升序切批的结果不同：共 %d 个, want %d 个，第 %d 个起不同", len(got), len(wantKeys), at+1)
	}
}

// keyedReversedRows 造 count 行 keyedRow，按 Key 降序排好。
func keyedReversedRows(from, count int) []keyedRow {
	rows := keyedRows(from, count)
	slices.Reverse(rows)
	return rows
}

// TestUpsertSortsAndBatches 按 Key 排序后切批：降序传入的行按 Key 升序进各批，批大小取 MaxInsertRows、方言的
// MaxInsertRows()、绑定参数上限 ÷ 列数三者的最小值，单条语句的绑定参数不超过上限。除达梦外的五种方言各在
// DryRun 会话上生成语句核对。
func TestUpsertSortsAndBatches(t *testing.T) {
	for _, kind := range handleKinds {
		if kind == dialect.Dameng {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			log := newKeyedStatementLog()
			handle := openKeyedDryRun(t, kind, log)
			limit := min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams())

			// keyedRow 7 列：金仓上由方言的行数上限（50 行）决定批大小，其余四库由包级的行数上限决定。
			rows := keyedReversedRows(0, 1100)
			if err := handle.Upsert(&rows, keyedSpec); err != nil {
				t.Fatalf("DryRun 会话上的 Upsert 失败: %v", err)
			}
			batches := keyedBatches(log.take(), keyedColumns, 0)
			assertKeyedBatches(t, batches, keyedColumns, keyedBatchSize(handle, keyedColumns), limit, keyedKeysOf(keyedRows(0, 1100)))
			switch size := len(batches[0].keys); kind {
			case dialect.Kingbase:
				if size != 50 {
					t.Errorf("金仓上 keyedRow 的批大小 = %d, want 50（方言的行数上限）", size)
				}
			default:
				if size != dbstore.MaxInsertRows {
					t.Errorf("%s 上 keyedRow 的批大小 = %d, want %d", kind, size, dbstore.MaxInsertRows)
				}
			}

			// keyedWideRow 61 列：由参数上限 ÷ 列数决定批大小。
			wide := keyedWideRows(0, 600)
			slices.Reverse(wide)
			if err := handle.Upsert(&wide, dialect.UpsertSpec{Key: keyedKey, Overwrite: []string{"c01"}}); err != nil {
				t.Fatalf("DryRun 会话上的 Upsert 失败: %v", err)
			}
			batches = keyedBatches(log.take(), keyedWideColumns, 0)
			assertKeyedBatches(t, batches, keyedWideColumns, keyedBatchSize(handle, keyedWideColumns), limit, keyedKeysOf(keyedRows(0, 600)))
			wantSize := 491
			if kind == dialect.Kingbase {
				wantSize = 49
			}
			if size := len(batches[0].keys); size != wantSize {
				t.Errorf("%s 上 keyedWideRow 的批大小 = %d, want %d", kind, size, wantSize)
			}
		})
	}
}

// TestInsertIgnoreVerifiesEachBatch InsertIgnore 每一批的语句之后核对这一批的 key：DryRun 会话上核对语句取不到行，
// 调用在第一批的核对处结束，此前已发出第一批的写入语句与它的核对语句，两条语句带的是同一批按 Key 升序的 key。
// 除达梦外的五种方言各核对一遍。
func TestInsertIgnoreVerifiesEachBatch(t *testing.T) {
	for _, kind := range handleKinds {
		if kind == dialect.Dameng {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			log := newKeyedStatementLog()
			handle := openKeyedDryRun(t, kind, log)
			rows := keyedReversedRows(0, 1100)
			if err := handle.InsertIgnore(&rows, keyedKey); !errors.Is(err, gorm.ErrDryRunModeUnsupported) {
				t.Fatalf("DryRun 会话上的 InsertIgnore 的错误 = %v, want ErrDryRunModeUnsupported", err)
			}
			statements := log.take()
			if len(statements) != 2 || !isKeyedWrite(statements[0].text) || !strings.HasPrefix(statements[1].text, "SELECT") {
				t.Fatalf("DryRun 会话上的 InsertIgnore 发出的语句 = %q, want 第一批的写入语句与核对语句", keyedTexts(statements))
			}
			size := keyedBatchSize(handle, keyedColumns)
			want := keyedKeysOf(keyedRows(0, size))
			if got := keyedBatches(statements[:1], keyedColumns, 0)[0].keys; !slices.Equal(got, want) {
				t.Errorf("第一批写入语句的 Key = %d 个, want %d 个、按 Key 升序", len(got), size)
			}
			if got := keyedStringsOf(statements[1]); !slices.Equal(got, want) {
				t.Errorf("第一批核对语句的 key = %d 个, want %d 个、与写入语句相同", len(got), size)
			}
		})
	}
}

// TestUpsertLocksKeysPerBatchDameng 达梦上 Upsert 每一批之前先按键锁住既有行。DryRun 会话上锁键语句取不到行，
// 调用在第一批的锁键处结束：锁键语句带的是第一批的 key，按 Key 升序，一批不超过达梦的 100 行。
func TestUpsertLocksKeysPerBatchDameng(t *testing.T) {
	log := newKeyedStatementLog()
	handle := openKeyedDryRun(t, dialect.Dameng, log)
	rows := keyedReversedRows(0, 250)
	if err := handle.Upsert(&rows, keyedSpec); !errors.Is(err, gorm.ErrDryRunModeUnsupported) {
		t.Fatalf("DryRun 会话上的 Upsert 的错误 = %v, want ErrDryRunModeUnsupported", err)
	}
	statements := log.take()
	if len(statements) != 1 || !strings.HasPrefix(statements[0].text, "SELECT") || !strings.Contains(statements[0].text, "FOR UPDATE") {
		t.Fatalf("DryRun 会话上的 Upsert 发出的语句 = %q, want 只有第一批的锁键语句", keyedTexts(statements))
	}
	if got, want := keyedStringsOf(statements[0]), keyedKeysOf(keyedRows(0, 100)); !slices.Equal(got, want) {
		t.Errorf("锁键语句的 Key = %d 个, want 第一批的 %d 个、按 Key 升序", len(got), len(want))
	}
}

// TestKeyedWriteValuesLeaveCallerStack 按键写入的绑定值不带着指向调用方栈的指针：调用方在短命的 goroutine 里
// 以切片字面量与临时值调用按键写入，这些值经 any 传入后在编译期就逃逸到堆，按键写入取值前还让 rows 逃逸一次；
// 绑定值在语句执行之后仍被持有一段时间（语句缓存、连接池都会这样持有参数），这期间频繁 GC，进程不出现
// found bad pointer in Go heap。
func TestKeyedWriteValuesLeaveCallerStack(t *testing.T) {
	handle := openKeyedSQLite(t)
	// 持有每一条写入语句的绑定值直到测试结束：它们取自 rows 的副本，副本里的指针指向调用方给的对象。
	var retained [][]any
	const callback = "keyed_test:retain_statement_vars"
	if err := handle.Callback().Raw().After("gorm:raw").Register(callback, func(tx *gorm.DB) {
		if isKeyedWrite(tx.Statement.SQL.String()) {
			retained = append(retained, tx.Statement.Vars)
		}
	}); err != nil {
		t.Fatalf("注册回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除回调失败: %v", err)
		}
	})
	previous := debug.SetGCPercent(20)
	t.Cleanup(func() { debug.SetGCPercent(previous) })

	for round := range 64 {
		done := make(chan error, 1)
		go func(round int) {
			// 切片字面量与临时值都写在这个 goroutine 里，经 any 传给按键写入时逃逸到堆。
			key := fmt.Sprintf("k%03d", round)
			name := "n" + key
			rows := []keyedRow{{Key: key, Group: "g", Name: &name, Note: "t"}}
			done <- handle.Upsert(&rows, keyedSpec)
		}(round)
		if err := <-done; err != nil {
			t.Fatalf("第 %d 轮 Upsert 失败: %v", round+1, err)
		}
		for range 3 {
			runtime.GC()
		}
	}
	runtime.KeepAlive(retained)
}

// TestKeyedWriteSentinels 两个哨兵错误用 errors.Is 判定，彼此不同，也都不是唯一键冲突。
func TestKeyedWriteSentinels(t *testing.T) {
	for _, sentinel := range []error{dbstore.ErrUpsertIncomplete, dbstore.ErrInsertIgnoreIncomplete} {
		if !errors.Is(fmt.Errorf("%w：第 2 批期望写入 500 行", sentinel), sentinel) {
			t.Errorf("%v 被包裹之后 errors.Is 判不出来", sentinel)
		}
		if dbstore.IsUniqueViolation(sentinel) {
			t.Errorf("IsUniqueViolation(%v) = true, want false", sentinel)
		}
	}
	if errors.Is(dbstore.ErrUpsertIncomplete, dbstore.ErrInsertIgnoreIncomplete) {
		t.Error("ErrUpsertIncomplete 与 ErrInsertIgnoreIncomplete 应是两个不同的错误")
	}
}
