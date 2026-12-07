package dbschema

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm/clause"
)

// TestReadAppliedReturnsRowStates 是读取版本行的入口带出每一行的状态（SQLite）：执行完的版本是 done，开始执行而
// 没有执行完的版本是 running；系统表还没有 state 列时（阶段 2 的结构）读出的每一行都按 done 返回。
func TestReadAppliedReturnsRowStates(t *testing.T) {
	handle := openSQLiteHandle(t)
	var re recorder
	if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	pool, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	const interrupted = 9
	row := rowValue{version: interrupted, name: "interrupted", checksum: "sum", rollbackSafe: false, running: true}
	if err := insertVersionRow(context.Background(), pool, dialect.SQLite, TrackMain, row); err != nil {
		t.Fatalf("写入状态为 running 的版本行失败: %v", err)
	}
	states := func() map[int]string {
		t.Helper()
		applied, exists, err := ReadApplied(context.Background(), handle, TrackMain)
		if err != nil || !exists {
			t.Fatalf("读取 main 轨道的版本行：exists = %v, err = %v", exists, err)
		}
		got := make(map[int]string, len(applied))
		for _, r := range applied {
			got[r.Version] = r.State
		}
		return got
	}
	if got := states(); got[1] != StateDone || got[2] != StateDone || got[interrupted] != StateRunning {
		t.Errorf("读出的状态 = %v, want 版本 1、2 为 done，版本 %d 为 running", got, interrupted)
	}

	// 阶段 2 的系统表没有 state 列：读出的每一行都按 done 返回。
	installPhaseTwoSystemTable(t, handle, dialect.SQLite, samplePlan(t))
	if got := states(); len(got) != 2 || got[1] != StateDone || got[2] != StateDone {
		t.Errorf("系统表没有 state 列时读出的状态 = %v, want 版本 1、2 各一行并且都是 done", got)
	}
}

// systemTableKinds 是六个数据库的种类。
var systemTableKinds = []dialect.Kind{dialect.SQLite, dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}

// TestMigrationsTableStatements 核对六个数据库上建系统表与升级系统表的语句。建表语句里的表名、列名与主键约束名都是
// 小写并按数据库加引号，带状态列 state 与它的默认值 done；MySQL 上另带表选项。每个数据库上的升级语句恰好一条：
// 补上 state 列；MySQL 上是一条多子句的 ALTER TABLE，另把三个字符列逐个改成带排序规则 utf8mb4_0900_bin 的完整
// 定义，并写出表的默认字符集与排序规则。
func TestMigrationsTableStatements(t *testing.T) {
	for _, kind := range systemTableKinds {
		t.Run(string(kind), func(t *testing.T) {
			ddl := migrationsTableDDL(kind)
			stateType := "varchar(8)"
			switch kind {
			case dialect.SQLite:
				stateType = "text"
			case dialect.Dameng:
				stateType = "varchar(8 CHAR)"
			}
			for _, want := range []string{
				"CREATE TABLE " + quoteIdent(kind, MigrationsTable) + " (",
				quoteIdent(kind, "track") + " " + columnType(kind, "track") + " NOT NULL",
				quoteIdent(kind, "execution_ms") + " " + columnType(kind, "execution_ms") + " NOT NULL",
				quoteIdent(kind, stateColumn) + " " + stateType + " NOT NULL DEFAULT '" + StateDone + "'",
			} {
				if !strings.Contains(ddl, want) {
					t.Errorf("建表语句里没有 %q：\n%s", want, ddl)
				}
			}
			primaryKey := "PRIMARY KEY (" + quoteIdent(kind, "track") + ", " + quoteIdent(kind, "version") + ")"
			if kind == dialect.PostgreSQL || kind == dialect.OpenGauss || kind == dialect.Kingbase || kind == dialect.Dameng {
				primaryKey = "CONSTRAINT " + quoteIdent(kind, "pk_"+MigrationsTable) + " " + primaryKey
			}
			if !strings.Contains(ddl, primaryKey) {
				t.Errorf("建表语句里没有主键 %q：\n%s", primaryKey, ddl)
			}
			options := ""
			if kind == dialect.MySQL {
				options = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=" + mysqlMigrationsCollation
			}
			if !strings.HasSuffix(ddl, ")"+options) {
				t.Errorf("建表语句的结尾不对（表选项 %q）：%s", options, ddl)
			}

			state := quoteIdent(kind, stateColumn)
			upgrade := migrationsTableUpgrade(kind)
			want := "ALTER TABLE " + quoteIdent(kind, MigrationsTable) + " ADD COLUMN " + state + " " + stateType + " NOT NULL DEFAULT '" + StateDone + "'"
			if kind == dialect.MySQL {
				want = "ALTER TABLE `schema_migrations`\n" +
					"  ADD COLUMN `state` varchar(8) COLLATE utf8mb4_0900_bin NOT NULL DEFAULT 'done',\n" +
					"  MODIFY COLUMN `track` varchar(16) COLLATE utf8mb4_0900_bin NOT NULL,\n" +
					"  MODIFY COLUMN `name` varchar(255) COLLATE utf8mb4_0900_bin NOT NULL,\n" +
					"  MODIFY COLUMN `checksum` varchar(64) COLLATE utf8mb4_0900_bin NOT NULL,\n" +
					"  DEFAULT CHARACTER SET = utf8mb4 COLLATE = utf8mb4_0900_bin"
			}
			if upgrade != want {
				t.Errorf("升级语句 = %q, want %q", upgrade, want)
			}
			// 升级恰好是一条语句：里面没有分号，只出现一次 ALTER TABLE。
			if strings.Contains(upgrade, ";") || strings.Count(upgrade, "ALTER TABLE") != 1 {
				t.Errorf("升级系统表应当恰好是一条语句，得到 %q", upgrade)
			}

			// 语句里引用的名字都是小写。
			for _, name := range quotedNames(kind, ddl+" "+upgrade) {
				if name != strings.ToLower(name) {
					t.Errorf("%s 的语句里引用的名字 %q 不是小写", kind, name)
				}
			}
		})
	}
}

// quotedNames 取出 text 里按 kind 的引号风格引用的名字。
func quotedNames(kind dialect.Kind, text string) []string {
	pattern := "`([^`]*)`"
	if kind == dialect.PostgreSQL || kind == dialect.OpenGauss || kind == dialect.Kingbase || kind == dialect.Dameng {
		pattern = "\"([^\"]*)\""
	}
	var names []string
	for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		names = append(names, match[1])
	}
	return names
}

// TestEnsureMigrationsTable 是系统表的自升级：表不存在时建表；表存在而缺少 state 列时执行升级语句，六个数据库上升级
// 都恰好是一条语句；表已经是当前结构时不发出任何语句。升级语句出错、确认 state 列是否存在的查询出错时返回写明
// 步骤的错误，出错之后不再执行语句。
func TestEnsureMigrationsTable(t *testing.T) {
	for _, kind := range systemTableKinds {
		t.Run(string(kind), func(t *testing.T) {
			hasTable, hasColumn := guardPrefixes(kind)
			classify := func(step string, err error) error { return stepError(context.Background(), step, err) }
			// lead 是建立守卫时在达梦上读取当前模式名发出的查询在语句清单里占的条数。
			lead := 0
			if kind == dialect.Dameng {
				lead = 1
			}
			// systemStatements 给出这个用例里确认系统表、建系统表与升级系统表的语句。
			systemStatements := func(d *lockScriptDriver) []string { return d.statements()[lead:] }
			t.Run("表不存在时建表", func(t *testing.T) {
				logs := &logCollector{}
				d, guards, x := systemTableConn(t, kind)
				d.setAnswer(hasTable)
				if err := ensureMigrationsTable(context.Background(), x, guards, logs.logf, classify); err != nil {
					t.Fatalf("建系统表失败: %v", err)
				}
				if got := systemStatements(d); len(got) != 2 || got[1] != migrationsTableDDL(kind) {
					t.Errorf("执行的语句 = %q, want 确认表是否存在的查询之后只有建表语句", got)
				}
				if want := "迁移：建出系统表 " + MigrationsTable; !slices.Equal(logs.lines, []string{want}) {
					t.Errorf("进度日志 = %q, want %q", logs.lines, want)
				}
			})
			t.Run("表已是当前结构时不发出语句", func(t *testing.T) {
				logs := &logCollector{}
				d, guards, x := systemTableConn(t, kind)
				d.setAnswer(hasTable, int64(1))
				d.setAnswer(hasColumn, int64(1))
				if err := ensureMigrationsTable(context.Background(), x, guards, logs.logf, classify); err != nil {
					t.Fatalf("确认系统表失败: %v", err)
				}
				if got := systemStatements(d); len(got) != 2 || !strings.HasPrefix(got[0], hasTable) || !strings.HasPrefix(got[1], hasColumn) {
					t.Errorf("执行的语句 = %q, want 只有确认表与确认 state 列的两条查询", got)
				}
				if len(logs.lines) != 0 {
					t.Errorf("系统表已是当前结构时输出了进度日志 %q, want 没有", logs.lines)
				}
			})
			t.Run("表没有 state 列时升级", func(t *testing.T) {
				logs := &logCollector{}
				d, guards, x := systemTableConn(t, kind)
				d.setAnswer(hasTable, int64(1))
				d.setAnswer(hasColumn)
				if err := ensureMigrationsTable(context.Background(), x, guards, logs.logf, classify); err != nil {
					t.Fatalf("升级系统表失败: %v", err)
				}
				// 确认表存在、确认 state 列这两条查询之后只执行一条语句：升级系统表恰好是一条语句，MySQL 上也是。
				got := systemStatements(d)
				if want := []string{migrationsTableUpgrade(kind)}; len(got) != 3 || !slices.Equal(got[2:], want) {
					t.Fatalf("执行的语句 = %q, want 两条确认查询之后恰好是一条升级语句 %q", got, want)
				}
				wantLog := fmt.Sprintf("迁移：系统表 %s 还没有 %s 列，升级系统表", MigrationsTable, stateColumn)
				if !slices.Equal(logs.lines, []string{wantLog}) {
					t.Errorf("进度日志 = %q, want %q", logs.lines, wantLog)
				}
			})
			t.Run("升级语句出错", func(t *testing.T) {
				logs := &logCollector{}
				d, guards, x := systemTableConn(t, kind)
				d.setAnswer(hasTable, int64(1))
				d.setAnswer(hasColumn)
				injected := errors.New("模拟的升级失败")
				d.setFailure("ALTER TABLE", injected)
				err := ensureMigrationsTable(context.Background(), x, guards, logs.logf, classify)
				if !errors.Is(err, injected) || !strings.Contains(err.Error(), "升级系统表 "+MigrationsTable+"失败") {
					t.Fatalf("报错 = %v, want 写明升级系统表失败并包装注入的错误", err)
				}
				if got := systemStatements(d); len(got) != 3 {
					t.Errorf("第一条升级语句出错之后又执行了语句：%q", got)
				}
			})
			t.Run("确认 state 列是否存在的查询出错", func(t *testing.T) {
				logs := &logCollector{}
				d, guards, x := systemTableConn(t, kind)
				d.setAnswer(hasTable, int64(1))
				injected := errors.New("模拟的查询失败")
				d.setFailure(hasColumn, injected)
				err := ensureMigrationsTable(context.Background(), x, guards, logs.logf, classify)
				if !errors.Is(err, injected) || !strings.Contains(err.Error(), "确认系统表 "+MigrationsTable+" 有没有 "+stateColumn+" 列失败") {
					t.Fatalf("报错 = %v, want 写明确认 state 列失败并包装注入的错误", err)
				}
				if got := systemStatements(d); len(got) != 2 {
					t.Errorf("确认 state 列出错之后又执行了语句：%q", got)
				}
			})
		})
	}
}

// logCollector 收集执行器的进度日志。
type logCollector struct {
	lines []string
}

// logf 把一行进度日志写进收集器。
func (l *logCollector) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// guardPrefixes 给出 kind 这个数据库上确认表是否存在、确认列是否存在的守卫查询的开头。
func guardPrefixes(kind dialect.Kind) (hasTable, hasColumn string) {
	switch {
	case isPostgresFamily(kind), kind == dialect.MySQL:
		return "SELECT 1 FROM information_schema.tables", "SELECT 1 FROM information_schema.columns"
	case kind == dialect.Dameng:
		return "SELECT 1 FROM all_tables", "SELECT 1 FROM all_tab_columns"
	}
	return "SELECT 1 FROM sqlite_master", "SELECT 1 FROM pragma_table_info"
}

// systemTableConn 给出一条落在脚本驱动上的连接与在它上面求值的守卫，用来测试系统表的建立与升级。
func systemTableConn(t *testing.T, kind dialect.Kind) (*lockScriptDriver, *guardQueries, execer) {
	t.Helper()
	d := &lockScriptDriver{}
	pool := scriptedLockPool(t, d)
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	guards, err := newGuards(context.Background(), kind, conn)
	if err != nil {
		t.Fatalf("建立守卫失败: %v", err)
	}
	return d, guards, conn
}

// updateRowPrefix 给出 kind 这个数据库上执行器把 running 行改成 done 的语句的开头。
func updateRowPrefix(kind dialect.Kind) string {
	return "UPDATE " + quoteIdent(kind, MigrationsTable) + " SET " + quoteIdent(kind, stateColumn)
}

// versionRowStatements 从执行过的语句里取出写入或者改写版本表的语句。
func versionRowStatements(kind dialect.Kind, statements []string) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, statement := range statements {
			if strings.HasPrefix(statement, insertRowPrefix(kind)) || strings.HasPrefix(statement, updateRowPrefix(kind)) {
				if !yield(statement) {
					return
				}
			}
		}
	})
}

// applyScriptRecorded 在脚本驱动上以 kind 的身份执行结构 SQL 版本 v，rec 记录这个版本的版本行的状况。
func applyScriptRecorded(t *testing.T, kind dialect.Kind, v Version, d *lockScriptDriver, rec *versionRecord) error {
	t.Helper()
	pool := scriptedLockPool(t, d)
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r := &migrationRun{
		kind: kind, pool: pool, logf: nopLogf, plan: samplePlan(t),
		opts:   Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), StatementWait: 30 * time.Second},
		schema: "NMLX_TEST", sameDatabase: true, work: conn, runCtx: context.Background(),
	}
	return r.applyScript(TrackMain, v, time.Now(), rec)
}

// TestRunningRowStatements 是不向后兼容、又不能随一个事务回滚的结构脚本的版本行：MySQL 与达梦上在第一条语句之前
// 写入状态为 running 的版本行，执行完之后把这一行改成 done；执行失败时没有改成 done 的语句，running 行留在库里；
// 库里已经有这个版本的 running 行时（上一次执行没有完成）改写这一行，不另外插入；声明为 rollback_safe true 的脚本
// 只在执行完之后写入 done 的版本行。PostgreSQL 系上脚本与版本行在同一个事务里提交，不写 running 行；SQLite 上整次
// 迁移在一个写事务里，同样不写：版本行在脚本执行完之后写入，脚本执行失败时不写入任何版本行。
func TestRunningRowStatements(t *testing.T) {
	unsafe := "-- @rollback_safe false\n-- @statement\n" + dropGuarded + "\n"
	for _, kind := range []dialect.Kind{dialect.MySQL, dialect.Dameng} {
		hasTable, _ := guardPrefixes(kind)
		t.Run(string(kind), func(t *testing.T) {
			t.Run("第一次执行", func(t *testing.T) {
				d := &lockScriptDriver{}
				d.setAnswer(hasTable, int64(1))
				if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{}); err != nil {
					t.Fatalf("执行版本失败: %v", err)
				}
				got := d.statements()
				rows := versionRowStatements(kind, got)
				if len(rows) != 2 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) || !strings.HasPrefix(rows[1], updateRowPrefix(kind)) {
					t.Fatalf("版本表的语句 = %q, want 先写入 running 行、执行完之后把它改成 done", rows)
				}
				if at := slices.Index(got, "DROP TABLE t"); at != slices.Index(got, rows[0])+2 || slices.Index(got, rows[1]) != at+1 {
					t.Errorf("连接上执行的语句 = %q, want running 行在脚本的语句之前、done 的改写在它之后", got)
				}
			})
			t.Run("库里已有 running 行", func(t *testing.T) {
				d := &lockScriptDriver{}
				d.setAnswer(hasTable, int64(1))
				if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{resumed: true}); err != nil {
					t.Fatalf("执行版本失败: %v", err)
				}
				rows := versionRowStatements(kind, d.statements())
				if len(rows) != 2 || !strings.HasPrefix(rows[0], updateRowPrefix(kind)) || !strings.HasPrefix(rows[1], updateRowPrefix(kind)) {
					t.Errorf("版本表的语句 = %q, want 改写已有的 running 行两次、不另外插入", rows)
				}
			})
			t.Run("执行失败时 running 行留在库里", func(t *testing.T) {
				d := &lockScriptDriver{}
				d.setAnswer(hasTable, int64(1))
				injected := errors.New("模拟的删表失败")
				d.setFailure("DROP TABLE t", injected)
				if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{}); !errors.Is(err, injected) {
					t.Fatalf("报错 = %v, want 包装注入的错误", err)
				}
				if rows := versionRowStatements(kind, d.statements()); len(rows) != 1 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) {
					t.Errorf("版本表的语句 = %q, want 只有写入 running 行的语句", rows)
				}
			})
			t.Run("可回退的脚本不写 running 行", func(t *testing.T) {
				d := &lockScriptDriver{}
				d.setAnswer(hasTable, int64(1))
				// 可回退的脚本只做加法：建出一张表。
				const create = "CREATE TABLE IF NOT EXISTS t2 (id int)"
				if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, "-- @rollback_safe true\n-- @statement\n"+create+"\n"), d, &versionRecord{}); err != nil {
					t.Fatalf("执行版本失败: %v", err)
				}
				got := d.statements()
				if rows := versionRowStatements(kind, got); len(rows) != 1 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) || slices.Index(got, rows[0]) < slices.Index(got, create) {
					t.Errorf("连接上执行的语句 = %q, want 脚本的语句执行完之后只写入 done 的版本行", got)
				}
			})
		})
	}
	t.Run("PostgreSQL 系上脚本在事务里写版本行", func(t *testing.T) {
		for _, kind := range []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase} {
			d := &lockScriptDriver{}
			d.setAnswer("SELECT 1 FROM information_schema.tables", int64(1))
			if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{}); err != nil {
				t.Fatalf("%s 上执行版本失败: %v", kind, err)
			}
			got := d.statements()
			rows := versionRowStatements(kind, got)
			if len(rows) != 1 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) ||
				slices.Index(got, "BEGIN") > slices.Index(got, rows[0]) || slices.Index(got, rows[0]) > slices.Index(got, "COMMIT") {
				t.Errorf("%s 上连接上执行的语句 = %q, want 在 BEGIN 与 COMMIT 之间只写入 done 的版本行", kind, got)
			}
		}
	})
	t.Run("SQLite 上脚本不写 running 行", func(t *testing.T) {
		kind := dialect.SQLite
		hasTable, _ := guardPrefixes(kind)
		t.Run("第一次执行", func(t *testing.T) {
			d := &lockScriptDriver{}
			d.setAnswer(hasTable, int64(1))
			if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{}); err != nil {
				t.Fatalf("SQLite 上执行版本失败: %v", err)
			}
			got := d.statements()
			rows := versionRowStatements(kind, got)
			if len(rows) != 1 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) || slices.Index(got, rows[0]) < slices.Index(got, "DROP TABLE t") {
				t.Errorf("SQLite 上连接上执行的语句 = %q, want 脚本的语句执行完之后只写入一条版本行，之前不写 running 行", got)
			}
		})
		t.Run("执行失败时不写入版本行", func(t *testing.T) {
			d := &lockScriptDriver{}
			d.setAnswer(hasTable, int64(1))
			injected := errors.New("模拟的删表失败")
			d.setFailure("DROP TABLE t", injected)
			if err := applyScriptRecorded(t, kind, scriptVersion(t, kind, unsafe), d, &versionRecord{}); !errors.Is(err, injected) {
				t.Fatalf("报错 = %v, want 包装注入的错误", err)
			}
			if rows := versionRowStatements(kind, d.statements()); len(rows) != 0 {
				t.Errorf("SQLite 上版本表的语句 = %q, want 执行失败时不写入任何版本行", rows)
			}
		})
	})
}

// applyGoOnScriptedConnection 以 kind 的身份在脚本驱动上执行 Go 版本 v，rec 记录这个版本的版本行的状况。版本函数
// 拿到的句柄绑定在这条脚本连接上，它执行的语句同样被记录下来。
func applyGoOnScriptedConnection(t *testing.T, kind dialect.Kind, v GoVersion, d *lockScriptDriver, rec *versionRecord) error {
	t.Helper()
	pool := scriptedLockPool(t, d)
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r := &migrationRun{
		kind: kind, pool: pool, target: openSQLiteHandle(t), work: conn, runCtx: context.Background(), logf: nopLogf,
		opts:   Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), StatementWait: 30 * time.Second},
		schema: "NMLX_TEST", sameDatabase: true,
	}
	return r.applyGo(TrackMain, goVersionOf(v), time.Now(), rec)
}

// goVersionOf 把声明的 Go 版本写成执行器执行的版本。
func goVersionOf(g GoVersion) Version {
	return Version{Track: g.Track, Number: g.Number, Name: g.Name, Kind: g.Kind, RollbackSafe: g.RollbackSafe == RollbackSafeYes, Checksum: ChecksumPlaceholder, Run: g.Run}
}

// TestRunningRowOfGoVersions 是网络数据库上 Go 版本的 running 行：声明为 rollback_safe false 的分批数据版本在第一批
// 处理之前写入，版本开头的只读检查因而不是在 running 行之后做的，检查发现阻断项而失败时库里没有这个版本的行；
// 结构 Go 版本在函数执行之前写入；库里已有 running 行时改写这一行。可回退的 Go 版本不写 running 行。
func TestRunningRowOfGoVersions(t *testing.T) {
	kind := dialect.MySQL
	// goRead、goUpdate、goIndex 是版本函数发出的三条语句在脚本连接上的样子：表名、列名与索引名经 ? 传入，脚本句柄
	// 底下的 GORM 连接是 SQLite 的，名字带反引号。
	const (
		goRead   = "SELECT COUNT(*) FROM `t`"
		goUpdate = "UPDATE `t` SET `a` = 1"
		goIndex  = "CREATE INDEX `idx_t` ON `t` (`a`)"
	)
	// readThenBatch 先发出一条只读检查，再经 Batch 提交一批更新。
	readThenBatch := func(c Context) error {
		if err := c.DB().Exec("SELECT COUNT(*) FROM ?", clause.Table{Name: "t"}).Error; err != nil {
			return err
		}
		return c.Batch(func(c Context) error {
			return c.DB().Exec("UPDATE ? SET ? = 1", clause.Table{Name: "t"}, clause.Column{Name: "a"}).Error
		})
	}
	t.Run("分批的数据版本在第一批处理之前写入", func(t *testing.T) {
		d := &lockScriptDriver{}
		v := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeNo, Run: readThenBatch}
		if err := applyGoOnScriptedConnection(t, kind, v, d, &versionRecord{}); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		got := d.statements()
		at := func(statement string) int { return slices.Index(got, statement) }
		read, batch := at(goRead), at(goUpdate)
		if read < 0 || batch < 0 {
			t.Fatalf("版本函数的语句没有下发：%q", got)
		}
		if rows := versionRowStatements(kind, got); len(rows) != 2 {
			t.Fatalf("版本表的语句 = %q, want 写入 running 行与改成 done 两条", rows)
		} else if at(rows[0]) < read || at(rows[0]) > batch || at(rows[1]) < batch {
			t.Errorf("连接上执行的语句 = %q, want 只读检查、running 行、批次、done 依次排列", got)
		}
	})
	t.Run("只读检查阻断时不写版本行", func(t *testing.T) {
		d := &lockScriptDriver{}
		injected := errors.New("阻断：有令牌还在使用")
		v := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeNo, Run: func(c Context) error {
			return injected
		}}
		if err := applyGoOnScriptedConnection(t, kind, v, d, &versionRecord{}); !errors.Is(err, injected) {
			t.Fatalf("报错 = %v, want 包装注入的错误", err)
		}
		if rows := versionRowStatements(kind, d.statements()); len(rows) != 0 {
			t.Errorf("版本表的语句 = %q, want 没有写入这个版本的行", rows)
		}
	})
	t.Run("结构 Go 版本在函数执行之前写入", func(t *testing.T) {
		d := &lockScriptDriver{}
		v := GoVersion{Track: TrackMain, Number: 3, Name: "rebuild", Kind: KindSchemaGo, RollbackSafe: RollbackSafeNo, Run: func(c Context) error {
			return c.DB().Exec("CREATE INDEX ? ON ? (?)", clause.Column{Name: "idx_t"}, clause.Table{Name: "t"}, clause.Column{Name: "a"}).Error
		}}
		if err := applyGoOnScriptedConnection(t, kind, v, d, &versionRecord{}); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		got := d.statements()
		if rows := versionRowStatements(kind, got); len(rows) != 2 || slices.Index(got, rows[0]) > slices.Index(got, goIndex) {
			t.Errorf("连接上执行的语句 = %q, want running 行在版本函数的语句之前", got)
		}
	})
	t.Run("库里已有 running 行时改写这一行", func(t *testing.T) {
		d := &lockScriptDriver{}
		v := GoVersion{Track: TrackMain, Number: 3, Name: "rebuild", Kind: KindSchemaGo, RollbackSafe: RollbackSafeNo, Run: noopMigration}
		if err := applyGoOnScriptedConnection(t, kind, v, d, &versionRecord{resumed: true}); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		rows := versionRowStatements(kind, d.statements())
		if len(rows) != 2 || !strings.HasPrefix(rows[0], updateRowPrefix(kind)) || !strings.HasPrefix(rows[1], updateRowPrefix(kind)) {
			t.Errorf("版本表的语句 = %q, want 改写已有的 running 行两次、不另外插入", rows)
		}
	})
	t.Run("可回退的 Go 版本不写 running 行", func(t *testing.T) {
		d := &lockScriptDriver{}
		v := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, Run: readThenBatch}
		if err := applyGoOnScriptedConnection(t, kind, v, d, &versionRecord{}); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		if rows := versionRowStatements(kind, d.statements()); len(rows) != 1 || !strings.HasPrefix(rows[0], insertRowPrefix(kind)) {
			t.Errorf("版本表的语句 = %q, want 只在执行完之后写入 done 的版本行", rows)
		}
	})
}

// TestMissingVersionsTreatsRunningRowsAsNotApplied 核对版本行的状态在比对版本时的处理：状态为 running 的版本行按
// 尚未应用处理，MissingVersions 给出这个版本；done 的版本行不给出。基线行（版本 0）不论状态如何都不算
// 需要执行的版本。
func TestMissingVersionsTreatsRunningRowsAsNotApplied(t *testing.T) {
	versions := []Version{{Track: TrackMain, Number: 1}, {Track: TrackMain, Number: 2}, {Track: TrackMain, Number: 3}}
	applied := []Applied{
		{Version: BaselineVersion, Name: BaselineName, State: StateDone},
		{Version: 1, State: StateDone},
		{Version: 2, State: StateRunning},
	}
	// 版本 2 没有执行完，排在它后面的版本 3 还没有开始：两个都是尚未应用的版本。
	if missing := MissingVersions(versions, applied); !slices.Equal(describeVersionNumbers(missing), []int{2, 3}) {
		t.Errorf("尚未应用的版本 = %v, want [2 3]", describeVersionNumbers(missing))
	}
	if got := runningVersions(applied); len(got) != 1 || !got[2] {
		t.Errorf("状态为 running 的版本 = %v, want 只有版本 2", got)
	}
	// 状态为 done 的版本行不算尚未应用。
	applied[2].State = StateDone
	applied = append(applied, Applied{Version: 3, State: StateDone})
	if missing := MissingVersions(versions, applied); len(missing) != 0 {
		t.Errorf("全部执行完时尚未应用的版本 = %v, want 空", describeVersionNumbers(missing))
	}
	if got := runningVersions(applied); len(got) != 0 {
		t.Errorf("全部执行完时状态为 running 的版本 = %v, want 空", got)
	}
}

// describeVersionNumbers 写出一组版本的版本号。
func describeVersionNumbers(versions []Version) []int {
	numbers := make([]int, 0, len(versions))
	for _, v := range versions {
		numbers = append(numbers, v.Number)
	}
	return numbers
}
