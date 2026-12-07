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
	"gorm.io/gorm/clause"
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

// mysqlSessionStatements 是 MySQL 上取出执行迁移语句的连接时依次发出的语句：设置两个等锁上限，读出连接号，读出
// 会话的 sql_mode 并把它设成含严格模式（等锁上限取 30 秒，等行锁的上限是 600 秒）。
var mysqlSessionStatements = []string{
	"SET SESSION lock_wait_timeout = 30",
	"SET SESSION innodb_lock_wait_timeout = 600",
	"SELECT CONNECTION_ID()",
	mysqlReadSQLMode,
	mysqlStrictSQLMode,
}

// mysqlRestoreStatements 是 MySQL 上迁移结束时在执行迁移语句的连接上依次执行的复原语句：两个等锁上限设回默认值，
// sql_mode 恢复成取出这条连接时读出的取值 sqlMode。
func mysqlRestoreStatements(sqlMode string) []string {
	return []string{"SET SESSION lock_wait_timeout = DEFAULT", "SET SESSION innodb_lock_wait_timeout = DEFAULT", mysqlRestoreSQLMode(sqlMode)}
}

// arrangeMySQLSession 让脚本驱动回答执行迁移语句的连接上 sql_mode 的取值是 sqlMode。
func arrangeMySQLSession(d *lockScriptDriver, sqlMode string) {
	d.setAnswer(mysqlReadSQLMode, sqlMode)
}

// mysqlRun 给出一个以 MySQL 身份在脚本驱动上执行的迁移，等锁上限 30 秒。
func mysqlRun(t *testing.T, d *lockScriptDriver) *migrationRun {
	t.Helper()
	return &migrationRun{kind: dialect.MySQL, pool: scriptedLockPool(t, d), logf: nopLogf, runCtx: context.Background(),
		opts: Options{StatementWait: 30 * time.Second}}
}

// TestMySQLSessionSettings 是 MySQL 上执行迁移语句的连接的 sql_mode：取出这条连接时读出并记住它的取值，再把它设成
// 含 STRICT_TRANS_TABLES；迁移结束时把它与两个等锁上限一起恢复（等锁上限设回默认值，sql_mode 恢复成记住的取值），
// 连接回到连接池。读出与设置的语句出错时按「取到迁移锁之后执行版本之前的步骤出错」归类：错误写明步骤并包装数据库的
// 错误，不是迁移锁被持有或丢失，出错之后不再执行语句，这条连接被丢弃。恢复的语句出错时同样丢弃这条连接，并返回写明
// 语句与原因的错误。
func TestMySQLSessionSettings(t *testing.T) {
	const nonStrict = "ONLY_FULL_GROUP_BY,NO_ZERO_IN_DATE"
	t.Run("设置与恢复", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeMySQLSession(d, nonStrict)
		r := mysqlRun(t, d)
		if err := r.pinWorkConn(); err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		if got := d.statements(); !slices.Equal(got, mysqlSessionStatements) {
			t.Fatalf("连接上执行的语句 = %q，want %q", got, mysqlSessionStatements)
		}
		if err := r.releaseWorkConn(); err != nil {
			t.Fatalf("归还执行迁移语句的连接失败: %v", err)
		}
		want := append(slices.Clone(mysqlSessionStatements), mysqlRestoreStatements(nonStrict)...)
		if got := d.statements(); !slices.Equal(got, want) {
			t.Errorf("连接上执行的语句 = %q，want %q", got, want)
		}
		if r.pool.Stats().InUse != 0 || d.closes() != 0 {
			t.Errorf("设置复原之后连接应回到连接池：在用的连接 = %d，驱动连接被关闭 %d 次", r.pool.Stats().InUse, d.closes())
		}
	})
	// 恢复语句里写出的是记住的取值：取值原样写在字符串字面量里，是空串时是空串的字面量。
	for _, c := range []struct{ name, sqlMode string }{
		{"取值里已经有严格模式", "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION"},
		{"取值是空串", ""},
		{"取值里有单引号", "a'b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			arrangeMySQLSession(d, c.sqlMode)
			r := mysqlRun(t, d)
			if err := r.pinWorkConn(); err != nil {
				t.Fatalf("取出执行迁移语句的连接失败: %v", err)
			}
			if err := r.releaseWorkConn(); err != nil {
				t.Fatalf("归还执行迁移语句的连接失败: %v", err)
			}
			if got := d.statements(); !slices.Equal(got[len(got)-3:], mysqlRestoreStatements(c.sqlMode)) {
				t.Errorf("连接上执行的最后三条语句 = %q, want %q", got[len(got)-3:], mysqlRestoreStatements(c.sqlMode))
			}
		})
	}
	boom := errors.New("模拟的数据库错误")
	cases := []struct {
		name    string
		arrange func(d *lockScriptDriver)
		// failed 是出错的语句，step 是错误里写明的步骤。
		failed, step string
	}{
		{"读出 sql_mode 出错", func(d *lockScriptDriver) {
			d.setFailure(mysqlReadSQLMode, boom)
		}, mysqlReadSQLMode, "读取执行迁移语句的连接的 sql_mode"},
		{"设置 sql_mode 出错", func(d *lockScriptDriver) {
			arrangeMySQLSession(d, nonStrict)
			d.setFailure(mysqlStrictSQLMode, boom)
		}, mysqlStrictSQLMode, "在执行迁移语句的连接上设置会话的 sql_mode（" + mysqlStrictSQLMode + "）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			c.arrange(d)
			r := mysqlRun(t, d)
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
	t.Run("恢复 sql_mode 出错", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeMySQLSession(d, nonStrict)
		r := mysqlRun(t, d)
		if err := r.pinWorkConn(); err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		restore := mysqlRestoreSQLMode(nonStrict)
		d.setFailure(restore, boom)
		err := r.releaseWorkConn()
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "复原执行迁移语句的连接上的设置（"+restore+"）失败") {
			t.Fatalf("报错 = %v, want 写明恢复的语句并包装数据库的错误", err)
		}
		assertWorkConnDiscarded(t, r, d)
	})
}

// TestMySQLSessionSettingsAcrossRun 是一次完整的迁移里 sql_mode 的设置与恢复的位置，以及设置失败时的结果：读出与
// 设置的语句在取到迁移锁之后、第一条针对系统表的语句之前发出；恢复的语句在全部版本执行完之后、释放迁移锁之前
// 发出。设置的语句出错时不执行任何版本，错误按「取到迁移锁之后执行版本之前的步骤出错」归类。
func TestMySQLSessionSettingsAcrossRun(t *testing.T) {
	const (
		takeLock    = "SELECT GET_LOCK("
		releaseLock = "SELECT RELEASE_LOCK("
		systemTable = "SELECT 1 FROM information_schema.tables"
	)
	// versionWrite 是写入版本行的语句的开头。
	versionWrite := "INSERT INTO " + quoteIdent(dialect.MySQL, MigrationsTable)
	// update 是版本函数发出的更新语句在脚本连接上的样子：表名与列名经 ? 传入，脚本句柄底下的 GORM 连接是
	// SQLite 的，名字带反引号。
	update := "UPDATE `t` SET `a` = 1"
	backfill := GoVersion{Track: TrackMain, Number: 1, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeNo,
		Run: func(c Context) error {
			return c.DB().Exec("UPDATE ? SET ? = 1", clause.Table{Name: "t"}, clause.Column{Name: "a"}).Error
		}}
	plan := &Plan{versions: map[dialect.Kind]map[Track][]Version{dialect.MySQL: {TrackMain: {goVersionOf(backfill)}}}}
	run := func(t *testing.T, d *lockScriptDriver) error {
		t.Helper()
		pool := scriptedLockPool(t, d)
		target := scriptedHandle(t, pool, dialect.MySQL)
		d.setAnswer(versionsQueryPrefix(dialect.MySQL))
		d.setAnswer(systemTable)
		opts := Options{Tracks: []Track{TrackMain}, LegacyAppTables: map[Track][]string{TrackMain: {"t"}}, StatementWait: 30 * time.Second, Logf: nopLogf}
		return Run(context.Background(), plan, target, opts)
	}
	// at 给出以 statement 开头的第一条语句在清单里的位置，没有时为 -1。
	at := func(statements []string, statement string) int {
		return slices.IndexFunc(statements, func(s string) bool { return strings.HasPrefix(s, statement) })
	}
	t.Run("设置与恢复的位置", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeMySQLSession(d, "")
		if err := run(t, d); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		got := d.statements()
		read, set, restore := at(got, mysqlReadSQLMode), at(got, mysqlStrictSQLMode), at(got, "SET SESSION sql_mode = ''")
		first, last, lock, unlock := at(got, systemTable), at(got, update), at(got, takeLock), at(got, releaseLock)
		if lock < 0 || read < 0 || set < 0 || restore < 0 || first < 0 || last < 0 || unlock < 0 {
			t.Fatalf("连接上执行的语句不全：%q", got)
		}
		if !(lock < read && read < set && set < first && first < last) {
			t.Errorf("读出与设置 sql_mode 的语句不在取到迁移锁之后、第一条针对系统表的语句之前：%q", got)
		}
		writes := slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, versionWrite) })
		if !writes || !(last < restore && restore < unlock) {
			t.Errorf("恢复 sql_mode 的语句不在全部版本执行完之后、释放迁移锁之前：%q", got)
		}
	})
	t.Run("设置 sql_mode 出错时不执行任何版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		arrangeMySQLSession(d, "")
		boom := errors.New("模拟的设置失败")
		d.setFailure(mysqlStrictSQLMode, boom)
		err := run(t, d)
		step := "在执行迁移语句的连接上设置会话的 sql_mode（" + mysqlStrictSQLMode + "）"
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), step+"失败") {
			t.Fatalf("报错 = %v，want 写明「%s失败」并包装数据库的错误", err, step)
		}
		for _, wrong := range []error{ErrLockHeld, ErrLockLost, ErrStatementBlocked} {
			if errors.Is(err, wrong) {
				t.Errorf("报错 %v 被归入了 %v", err, wrong)
			}
		}
		// 出错的设置语句之后只剩释放迁移锁的语句：没有针对系统表的语句，没有写入版本行，没有执行版本。
		got := d.statements()
		after := got[slices.Index(got, mysqlStrictSQLMode)+1:]
		if slices.ContainsFunc(after, func(s string) bool {
			return strings.HasPrefix(s, systemTable) || strings.HasPrefix(s, versionWrite) || s == update || strings.HasPrefix(s, mysqlReadSQLMode)
		}) || at(after, releaseLock) < 0 {
			t.Errorf("设置 sql_mode 出错之后执行的语句 = %q，want 只有释放迁移锁的语句", after)
		}
		// 设置没有完成的连接不回到连接池。
		if d.closes() != 1 {
			t.Errorf("驱动连接被关闭 %d 次, want 1 次：设置没有完成的连接不能回到连接池", d.closes())
		}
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
	// update 是版本函数发出的更新语句在脚本连接上的样子：表名与列名经 ? 传入，脚本句柄底下的 GORM 连接是
	// SQLite 的，名字带反引号。
	update := "UPDATE `t` SET `a` = 1"
	backfill := GoVersion{Track: TrackMain, Number: 1, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeNo,
		Run: func(c Context) error {
			return c.DB().Exec("UPDATE ? SET ? = 1", clause.Table{Name: "t"}, clause.Column{Name: "a"}).Error
		}}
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
