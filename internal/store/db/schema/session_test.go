package dbschema

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// damengSessionStatements 是达梦上取出执行迁移语句的连接时依次发出的语句：读取当前模式名，读出等锁上限
// DDL_WAIT_TIME 并设置它，读出加列方式 ALTER_TABLE_OPT 并把它设成 3。
var damengSessionStatements = []string{
	"SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL",
	"SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME') FROM DUAL",
	"CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 30)",
	"SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT') FROM DUAL",
	"CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 3)",
}

// arrangeDamengSession 让脚本驱动回答两个会话级参数在连接上的取值：等锁上限是 10，加列方式是 alterOpt。
func arrangeDamengSession(d *lockScriptDriver, alterOpt string) {
	d.setAnswer(damengSessionStatements[1], " 10 ")
	d.setAnswer(damengSessionStatements[3], alterOpt)
}

// damengRun 给出一个以达梦身份在脚本驱动上执行的迁移，等锁上限 30 秒。
func damengRun(t *testing.T, d *lockScriptDriver) *migrationRun {
	t.Helper()
	return &migrationRun{kind: dialect.Dameng, pool: scriptedLockPool(t, d), logf: nopLogf, runCtx: context.Background(),
		opts: Options{StatementWait: 30 * time.Second}}
}

// assertWorkConnDiscarded 断言执行迁移语句的连接已经被丢弃：连接池里没有在用的连接，驱动连接被关闭了一次。
func assertWorkConnDiscarded(t *testing.T, r *migrationRun, d *lockScriptDriver) {
	t.Helper()
	if r.pool.Stats().InUse != 0 || d.closes() != 1 {
		t.Errorf("执行迁移语句的连接没有被丢弃：连接池里在用的连接 = %d，驱动连接被关闭 %d 次，执行的语句 = %q",
			r.pool.Stats().InUse, d.closes(), d.statements())
	}
}

// TestDamengSessionSettings 是达梦上执行迁移语句的连接上的会话级参数 ALTER_TABLE_OPT：取出这条连接时读出并记住
// 它的取值，再把它设成 3，让脚本里的加列只改数据字典；迁移结束时把它与等锁上限一起恢复成记住的取值（取值两边的
// 空白不计入恢复语句），连接回到连接池。读出与设置的语句出错时按「取到迁移锁之后执行版本之前的步骤出错」归类：
// 错误写明步骤并包装数据库的错误，不是迁移锁被持有或丢失，出错之后不再执行语句，这条连接被丢弃。恢复的语句出错时
// 同样丢弃这条连接，并返回写明语句与原因的错误。
func TestDamengSessionSettings(t *testing.T) {
	const (
		restoreWait  = "CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 10)"
		restoreAlter = "CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 0)"
	)
	t.Run("设置与恢复", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeDamengSession(d, "0")
		r := damengRun(t, d)
		if err := r.pinWorkConn(); err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		if got := d.statements(); !slices.Equal(got, damengSessionStatements) {
			t.Fatalf("连接上执行的语句 = %q，want %q", got, damengSessionStatements)
		}
		if err := r.releaseWorkConn(); err != nil {
			t.Fatalf("归还执行迁移语句的连接失败: %v", err)
		}
		want := append(slices.Clone(damengSessionStatements), restoreWait, restoreAlter)
		if got := d.statements(); !slices.Equal(got, want) {
			t.Errorf("连接上执行的语句 = %q，want %q", got, want)
		}
		if r.pool.Stats().InUse != 0 || d.closes() != 0 {
			t.Errorf("设置复原之后连接应回到连接池：在用的连接 = %d，驱动连接被关闭 %d 次", r.pool.Stats().InUse, d.closes())
		}
	})
	t.Run("记住的取值两边的空白不计入恢复语句", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeDamengSession(d, " 2 ")
		r := damengRun(t, d)
		if err := r.pinWorkConn(); err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		if err := r.releaseWorkConn(); err != nil {
			t.Fatalf("归还执行迁移语句的连接失败: %v", err)
		}
		if got := d.statements(); got[len(got)-1] != "CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 2)" {
			t.Errorf("连接上执行的最后一条语句 = %q, want 把加列方式恢复成 2", got[len(got)-1])
		}
	})
	boom := errors.New("模拟的数据库错误")
	cases := []struct {
		name    string
		arrange func(d *lockScriptDriver)
		// failed 是出错的语句，step 是错误里写明的步骤。
		failed, step string
	}{
		{"读出加列方式的取值出错", func(d *lockScriptDriver) {
			d.setAnswer(damengSessionStatements[1], "10")
			d.setFailure(damengSessionStatements[3], boom)
		}, damengSessionStatements[3], "读取达梦 ALTER_TABLE_OPT 的取值"},
		{"设置加列方式出错", func(d *lockScriptDriver) {
			arrangeDamengSession(d, "0")
			d.setFailure(damengSessionStatements[4], boom)
		}, damengSessionStatements[4], "在执行迁移语句的连接上设置会话级参数（" + damengSessionStatements[4] + "）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			c.arrange(d)
			r := damengRun(t, d)
			err := r.pinWorkConn()
			if !errors.Is(err, boom) || !strings.Contains(err.Error(), c.step+"失败") {
				t.Fatalf("报错 = %v，want 写明「%s失败」并包装数据库的错误", err, c.step)
			}
			for _, wrong := range []error{ErrLockHeld, ErrLockLost, ErrStatementBlocked} {
				if errors.Is(err, wrong) {
					t.Errorf("报错 %v 被归入了 %v", err, wrong)
				}
			}
			got := d.statements()
			if at := slices.Index(got, c.failed); at != len(got)-1 {
				t.Errorf("出错的语句之后又执行了语句：%q，出错的是 %q", got, c.failed)
			}
			assertWorkConnDiscarded(t, r, d)
		})
	}
	t.Run("恢复加列方式出错", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeDamengSession(d, "0")
		r := damengRun(t, d)
		if err := r.pinWorkConn(); err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		d.setFailure(restoreAlter, boom)
		err := r.releaseWorkConn()
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "复原执行迁移语句的连接上的设置（"+restoreAlter+"）失败") {
			t.Fatalf("报错 = %v，want 写明恢复的语句并包装数据库的错误", err)
		}
		assertWorkConnDiscarded(t, r, d)
	})
}

// scriptedHandle 给出一个连接全部落在 pool 上的 kind 种类的句柄：GORM 的连接取自一个 SQLite 库，句柄与它开出的
// 会话的连接池都换成 pool。
func scriptedHandle(t *testing.T, pool *sql.DB, kind dialect.Kind) *dbstore.Handle {
	t.Helper()
	g := openSQLiteHandle(t).DB
	g.ConnPool, g.Config.ConnPool, g.Statement.ConnPool = pool, pool, pool
	return dbstore.NewHandle(g, kind)
}

// TestDamengSessionSettingsAcrossRun 是一次完整的迁移里会话级参数的设置与恢复的位置：读出与设置的语句在取到
// 迁移锁之后、第一条针对系统表的语句之前发出；恢复的语句在全部版本执行完之后、释放迁移锁之前发出。
func TestDamengSessionSettingsAcrossRun(t *testing.T) {
	const (
		takeLock    = "SELECT DBMS_LOCK.REQUEST("
		releaseLock = "SELECT DBMS_LOCK.RELEASE("
		systemTable = "SELECT 1 FROM all_tables"
	)
	// versionWrite 是写入版本行的语句的开头。
	versionWrite := "INSERT INTO " + quoteIdent(dialect.Dameng, MigrationsTable)
	d := &lockScriptDriver{}
	arrangeDamengSession(d, "1")
	pool := scriptedLockPool(t, d)
	target := scriptedHandle(t, pool, dialect.Dameng)
	const update = "UPDATE t SET a = 1"
	backfill := GoVersion{Track: TrackMain, Number: 1, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeNo,
		Run: func(c Context) error { return c.DB().Exec(update).Error }}
	plan := &Plan{versions: map[dialect.Kind]map[Track][]Version{dialect.Dameng: {TrackMain: {goVersionOf(backfill)}}}}
	d.setAnswer(versionsQueryPrefix(dialect.Dameng))
	d.setAnswer(systemTable)
	opts := Options{Tracks: []Track{TrackMain}, LegacyAppTables: map[Track][]string{TrackMain: {"t"}}, StatementWait: 30 * time.Second, Logf: nopLogf}
	if err := Run(context.Background(), plan, target, opts); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	got := d.statements()
	// at 给出以 statement 开头的第一条语句在清单里的位置，没有时为 -1。
	at := func(statement string) int {
		return slices.IndexFunc(got, func(s string) bool { return strings.HasPrefix(s, statement) })
	}
	before, after := at(damengSessionStatements[1]), at(systemTable)
	if before < 0 || after < 0 || at(takeLock) < 0 || at(update) < 0 || at(releaseLock) < 0 {
		t.Fatalf("连接上执行的语句不全：%q", got)
	}
	if !(at(takeLock) < before && before < at(damengSessionStatements[4]) && at(damengSessionStatements[4]) < after) {
		t.Errorf("读出与设置会话级参数的语句不在取到迁移锁之后、第一条针对系统表的语句之前：%q", got)
	}
	var writes []int
	for i, statement := range got {
		if strings.HasPrefix(statement, versionWrite) {
			writes = append(writes, i)
		}
	}
	if len(writes) != 1 || !(writes[0] < at("CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 10)") &&
		at("CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 10)") < at("CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 1)") &&
		at("CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 1)") < at(releaseLock)) {
		t.Errorf("恢复会话级参数的语句不在全部版本执行完之后、释放迁移锁之前：%q", got)
	}
	if pool.Stats().InUse != 0 {
		t.Errorf("迁移结束之后连接池里还有 %d 条在用的连接", pool.Stats().InUse)
	}
}
