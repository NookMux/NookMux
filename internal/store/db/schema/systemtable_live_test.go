package dbschema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// installPhaseTwoSystemTable 把 handle 所连库里的系统表换成阶段 2 的结构，并写入三行版本行：主库轨道的版本 1 与
// 版本 2、日志库轨道的版本 1。plan 给出这些版本在 kind 上的名称与校验和。
func installPhaseTwoSystemTable(t *testing.T, handle *dbstore.Handle, kind dialect.Kind, plan *Plan) {
	t.Helper()
	pool := livePool(t, handle)
	conn := liveConn(t, pool)
	defer conn.Close()
	liveExec(t, conn, "DROP TABLE "+quoteIdent(kind, MigrationsTable))
	liveExec(t, conn, storetest.PhaseTwoMigrationsTableDDL(kind))
	now := time.Now().Unix()
	for _, track := range bothTracks() {
		for _, v := range plan.Versions(kind, track) {
			if v.Number > 2 {
				continue
			}
			liveExec(t, conn, "INSERT INTO "+quoteIdent(kind, MigrationsTable)+
				" (track, version, name, checksum, rollback_safe, applied_at, execution_ms) VALUES ("+placeholders(kind, 7, ", ")+")",
				string(track), v.Number, v.Name, v.Checksum, rollbackSafeValue(kind, v.RollbackSafe), now, 0)
		}
	}
}

// mysqlSessionDDL 给出 pool 里各条连接的会话计数器 Com_create_table、Com_alter_table 与 Com_drop_table 之和：在这些连接
// 上每执行一条建表、改表或删表语句，计数增加。连接池最多两条连接时它们就是迁移用到的两条连接。
func mysqlSessionDDL(t *testing.T, pool *sql.DB) int64 {
	t.Helper()
	first, second := liveConn(t, pool), liveConn(t, pool)
	defer first.Close()
	defer second.Close()
	var total int64
	for _, conn := range []*sql.Conn{first, second} {
		for _, counter := range []string{"Com_create_table", "Com_alter_table", "Com_drop_table"} {
			var name string
			var value sql.NullString
			if err := conn.QueryRowContext(context.Background(), "SHOW SESSION STATUS LIKE '"+counter+"'").Scan(&name, &value); err != nil {
				t.Fatalf("读取会话计数器 %s 失败: %v", counter, err)
			}
			if !value.Valid {
				continue
			}
			n, err := strconv.ParseInt(value.String, 10, 64)
			if err != nil {
				t.Fatalf("会话计数器 %s 的取值 %q 不是整数: %v", counter, value.String, err)
			}
			total += n
		}
	}
	return total
}

// systemTableStamp 给出系统表的一枚印记：在这张表上执行过 DDL 之后印记一定不同。证据按数据库取：SQLite 是表的建表
// 语句；PostgreSQL 系是表在 pg_class 里的行的版本号；MySQL 是迁移用的两条连接的会话 DDL 计数；达梦是表在数据字典里
// 的最后 DDL 时间（精确到秒，取印记之前先等到当前时间越过它，见 damengSettleDDLTime）。
func systemTableStamp(t *testing.T, pool *sql.DB, kind dialect.Kind) string {
	t.Helper()
	if kind == dialect.MySQL {
		return strconv.FormatInt(mysqlSessionDDL(t, pool), 10)
	}
	conn := liveConn(t, pool)
	defer conn.Close()
	switch {
	case kind == dialect.SQLite:
		return liveString(t, conn, "SELECT sql FROM sqlite_master WHERE name = ?", MigrationsTable)
	case isPostgresFamily(kind):
		return liveString(t, conn, "SELECT xmin::text FROM pg_class WHERE relname = "+placeholders(kind, 1, "")+" AND relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())", MigrationsTable)
	case kind == dialect.Dameng:
		owner := liveString(t, conn, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL")
		return liveString(t, conn, "SELECT TO_CHAR(LAST_DDL_TIME, 'YYYY-MM-DD HH24:MI:SS') FROM ALL_OBJECTS WHERE OWNER = ? AND OBJECT_NAME = ? AND OBJECT_TYPE = 'TABLE'", owner, MigrationsTable)
	}
	t.Fatalf("没有 %s 上的系统表印记", kind)
	return ""
}

// damengSettleDDLTime 在达梦上等到当前时间越过系统表的最后 DDL 时间：此后在系统表上执行 DDL，这个时间一定改变。
func damengSettleDDLTime(t *testing.T, pool *sql.DB, kind dialect.Kind) {
	t.Helper()
	if kind != dialect.Dameng {
		return
	}
	stamp := systemTableStamp(t, pool, kind)
	conn := liveConn(t, pool)
	defer conn.Close()
	for liveString(t, conn, "SELECT TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') FROM DUAL") <= stamp {
		time.Sleep(200 * time.Millisecond)
	}
}

// liveVersionStates 读出系统表里每一行的轨道、版本号与状态，写成 "轨道:版本号:状态"，按轨道与版本号排序。
func liveVersionStates(t *testing.T, pool *sql.DB, kind dialect.Kind) []string {
	t.Helper()
	conn := liveConn(t, pool)
	defer conn.Close()
	rows, err := conn.QueryContext(context.Background(), "SELECT track, version, state FROM "+quoteIdent(kind, MigrationsTable)+" ORDER BY track, version")
	if err != nil {
		t.Fatalf("读取版本行的状态失败: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var track, state string
		var version int
		if err := rows.Scan(&track, &version, &state); err != nil {
			t.Fatalf("读取版本行的状态失败: %v", err)
		}
		out = append(out, fmt.Sprintf("%s:%d:%s", track, version, state))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取版本行的状态失败: %v", err)
	}
	return out
}

// liveColumnNames 读出 table 的各个列的名字，按定义的先后。
func liveColumnNames(t *testing.T, handle *dbstore.Handle, table string) []string {
	t.Helper()
	structure, err := ReadTableStructure(context.Background(), handle, table)
	if err != nil {
		t.Fatalf("读出表 %s 的结构失败: %v", table, err)
	}
	names := make([]string, 0, len(structure.Columns))
	for _, column := range structure.Columns {
		names = append(names, column.Name)
	}
	return names
}

// runningRowsOnHandle 给出经 db 读到的 track 轨道上状态为 running 的版本行的行数。db 是迁移专用的句柄时，读到的是
// 执行器的专用连接上已经提交的行。
func runningRowsOnHandle(t *testing.T, db *dbstore.Handle, track Track) int64 {
	t.Helper()
	var rows int64
	if err := db.Table(MigrationsTable).
		Where(clause.Eq{Column: clause.Column{Name: "track"}, Value: string(track)}).
		Where(clause.Eq{Column: clause.Column{Name: stateColumn}, Value: StateRunning}).Count(&rows).Error; err != nil {
		t.Fatalf("读取 %s 轨道状态为 running 的版本行失败: %v", track, err)
	}
	return rows
}

// mysqlMigrationsCollations 读出 MySQL 上系统表的排序规则与它各个字符列的排序规则，写成 "表:排序规则" 与
// "列:排序规则"，排序之后给出。
func mysqlMigrationsCollations(t *testing.T, conn *sql.Conn) []string {
	t.Helper()
	out := []string{"表:" + liveString(t, conn, "SELECT table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?", MigrationsTable)}
	rows, err := conn.QueryContext(context.Background(), "SELECT column_name, collation_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND collation_name IS NOT NULL ORDER BY ordinal_position", MigrationsTable)
	if err != nil {
		t.Fatalf("读取系统表各个字符列的排序规则失败: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var column, collation string
		if err := rows.Scan(&column, &collation); err != nil {
			t.Fatalf("读取系统表各个字符列的排序规则失败: %v", err)
		}
		out = append(out, column+":"+collation)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取系统表各个字符列的排序规则失败: %v", err)
	}
	slices.Sort(out)
	return out
}

// TestLiveSystemTableUpgrade 是系统表的自升级：库里的系统表还是阶段 2 的结构（没有 state 列）并带着版本行时，读取
// 版本行的入口把每一行都按 done 返回，不报列不存在；启动迁移时执行器给系统表补上 state 列，原有的行都是 done，表名
// 与列名都是小写，MySQL 上系统表由一条多子句的 ALTER TABLE 升级，表与每个字符列的排序规则是 utf8mb4_0900_bin，
// 这次启动不执行任何版本；之后再启动一次，没有针对系统表的 DDL。六个数据库上各做一次。
func TestLiveSystemTableUpgrade(t *testing.T) {
	handle, kind := openLive(t)
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	pool.SetMaxIdleConns(2)
	plan := samplePlan(t)
	if err := Run(context.Background(), plan, handle, liveOptions(handle)); err != nil {
		t.Fatalf("在全新的库上执行迁移失败: %v", err)
	}
	installPhaseTwoSystemTable(t, handle, kind, plan)

	// 没有 state 列的系统表：读出的每一行都按 done 返回。
	wantRows := []string{"log:1:" + StateDone, "main:1:" + StateDone, "main:2:" + StateDone}
	for _, track := range bothTracks() {
		applied, exists, err := ReadApplied(context.Background(), handle, track)
		if err != nil || !exists {
			t.Fatalf("读取 %s 轨道的版本行：exists = %v, err = %v", track, exists, err)
		}
		for _, row := range applied {
			if row.State != StateDone {
				t.Errorf("系统表没有 state 列时读到的版本行 %d（%s）的状态 = %q, want %s", row.Version, row.Name, row.State, StateDone)
			}
		}
	}
	if got := liveColumnNames(t, handle, MigrationsTable); slices.Contains(got, stateColumn) {
		t.Fatalf("用例前提：换上阶段 2 的系统表之后它还有 %s 列：%v", stateColumn, got)
	}

	// 第一次启动：系统表自升级，不执行任何版本。
	damengSettleDDLTime(t, pool, kind)
	before := systemTableStamp(t, pool, kind)
	var logs, statements []string
	opts := liveOptions(handle)
	opts.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	opts.ObserveStatement = func(s Statement) { statements = append(statements, s.Text) }
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("系统表是阶段 2 的结构时执行迁移失败: %v", err)
	}
	if after := systemTableStamp(t, pool, kind); after == before {
		t.Errorf("第一次启动没有改动系统表：印记前后都是 %q", before)
	}
	// MySQL 上升级系统表恰好是一条多子句的 ALTER TABLE：这次启动在迁移用的两条连接上只多出一次改表，没有建表与删表。
	if kind == dialect.MySQL {
		// MySQL 上系统表的印记是迁移用的两条连接上建表、改表、删表语句的条数之和。
		digits := func(stamp string) int64 {
			n, err := strconv.ParseInt(stamp, 10, 64)
			if err != nil {
				t.Fatalf("MySQL 上的系统表印记 %q 不是整数: %v", stamp, err)
			}
			return n
		}
		if delta := digits(systemTableStamp(t, pool, kind)) - digits(before); delta != 1 {
			t.Errorf("第一次启动在迁移用的两条连接上执行的建表、改表、删表语句共 %d 条, want 1 条", delta)
		}
	}
	if want := "迁移：系统表 " + MigrationsTable + " 还没有 " + stateColumn + " 列，升级系统表"; !hasLineWith(logs, want) {
		t.Errorf("进度日志里没有以 %q 开头的一行；日志：%q", want, logs)
	}
	if len(statements) != 0 {
		t.Errorf("系统表自升级的启动执行了版本，下发的语句：%q", statements)
	}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, wantRows) {
		t.Errorf("升级之后版本行的状态 = %v, want %v", got, wantRows)
	}
	wantColumns := []string{"track", "version", "name", "checksum", "rollback_safe", "applied_at", "execution_ms", stateColumn}
	if got := liveColumnNames(t, handle, MigrationsTable); !slices.Equal(got, wantColumns) {
		t.Errorf("升级之后系统表的列 = %v, want %v", got, wantColumns)
	}
	if kind == dialect.MySQL {
		want := []string{"表:" + mysqlMigrationsCollation}
		// 四个字符列：原有的 track、name、checksum 与补上的 state。
		for _, column := range append(slices.Clone(mysqlMigrationsCharColumns), stateColumn) {
			want = append(want, column+":"+mysqlMigrationsCollation)
		}
		slices.Sort(want)
		got := func() []string {
			conn := liveConn(t, pool)
			defer conn.Close()
			return mysqlMigrationsCollations(t, conn)
		}()
		if !slices.Equal(got, want) {
			t.Errorf("升级之后系统表的排序规则 = %q, want %q", got, want)
		}
	}

	// 第二次启动：没有针对系统表的 DDL，也不执行任何版本。
	damengSettleDDLTime(t, pool, kind)
	before = systemTableStamp(t, pool, kind)
	logs, statements = nil, nil
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("系统表升级之后再次执行迁移失败: %v", err)
	}
	if after := systemTableStamp(t, pool, kind); after != before {
		t.Errorf("第二次启动在系统表上执行了 DDL：印记从 %q 变成 %q", before, after)
	}
	if want := "迁移：系统表 " + MigrationsTable; hasLineWith(logs, want) || hasLineWith(logs, "迁移：建出系统表") {
		t.Errorf("第二次启动输出了针对系统表的进度日志：%q", logs)
	}
	if len(statements) != 0 {
		t.Errorf("第二次启动执行了版本，下发的语句：%q", statements)
	}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, wantRows) {
		t.Errorf("第二次启动之后版本行的状态 = %v, want %v", got, wantRows)
	}
}

// hasLineWith 报告 lines 里有没有以 prefix 开头的一行。
func hasLineWith(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// addedColumns 是 interruptibleScript 里三条加列语句的文本。
var addedColumns = []string{
	"ALTER TABLE sample_tokens ADD COLUMN r1 varchar(16)",
	"ALTER TABLE sample_tokens ADD COLUMN r2 varchar(16)",
	"ALTER TABLE sample_tokens ADD COLUMN r3 varchar(16)",
}

// oldIndexName 是示例表 sample_tokens 上版本 1 建出的索引，interruptibleScript 的最后一条语句删除它。
const oldIndexName = "sample_tokens_old_idx"

// interruptibleScript 是结构版本 sample_guarded 的另一份脚本，kind 是读取它的数据库：三条给 sample_tokens 加列的语句
// 与一条删除索引 sample_tokens_old_idx 的语句，各处在守卫之内。删除索引的语句让这个脚本不向后兼容，它声明为
// rollback_safe false。在逐条执行语句的数据库上执行到一半之后重新执行时，已经生效的语句由守卫跳过。
func interruptibleScript(kind dialect.Kind) string {
	dropIndex := "DROP INDEX " + oldIndexName
	if kind == dialect.MySQL {
		dropIndex = "ALTER TABLE sample_tokens DROP INDEX " + oldIndexName
	}
	script := "-- @rollback_safe false\n"
	for _, column := range []string{"r1", "r2", "r3"} {
		script += fmt.Sprintf("-- @statement\n{{- if not (hasColumn %q %q)}}\nALTER TABLE sample_tokens ADD COLUMN %s varchar(16)\n{{- end }}\n", "sample_tokens", column, column)
	}
	return script + fmt.Sprintf("-- @statement\n{{- if hasIndex %q %q}}\n%s\n{{- end }}\n", "sample_tokens", oldIndexName, dropIndex)
}

// interruptiblePlan 给出示例脚本的计划，其中主库轨道的版本 sample_guarded 在各个目录里的脚本都换成
// interruptibleScript：kind 这个数据库读取的可能是自己目录里的那一份，也可能是回退到的方言家族目录里的那一份，
// 每个目录里的那一份按这个目录的数据库种类写（种类目录名就是数据库种类）。
func interruptiblePlan(t *testing.T, kind dialect.Kind) *Plan {
	t.Helper()
	const guarded = "0002_sample_guarded.sql"
	scripts := scriptsWith(t, "postgres/main/"+guarded, interruptibleScript(kind)).(fstest.MapFS)
	for file, script := range scripts {
		if path.Base(file) == guarded {
			script.Data = []byte(interruptibleScript(dialect.Kind(strings.SplitN(file, "/", 2)[0])))
		}
	}
	return planFrom(t, scripts)
}

// planUpToVersionOne 给出只登记到主库轨道版本 1 的计划，相当于只认识版本 1 的上一版程序。
func planUpToVersionOne(t *testing.T) *Plan {
	t.Helper()
	scripts := scriptsWith(t, "sqlite/main/0002_sample_guarded.sql", interruptibleScript(dialect.SQLite)).(fstest.MapFS)
	for name := range scripts {
		if path.Base(name) == "0002_sample_guarded.sql" {
			delete(scripts, name)
		}
	}
	return planFrom(t, scripts)
}

// TestLiveRunningRowAfterInterruptedScript 是不向后兼容的结构脚本执行到一半时中断之后的再次启动（版本 sample_guarded
// 换成 interruptibleScript）。MySQL 与达梦上脚本的语句逐条生效：前三条语句执行成功之后中断，库里有这个版本状态为
// running 的版本行；只登记到前一个版本的程序（上一版程序）读到它时拒绝启动，错误写明版本号与名称；完整的计划接着
// 从第一条语句重新执行，已经生效的三条语句由守卫跳过，库里这一行改成 done，结构等于完整执行的结果。PostgreSQL 系上
// 脚本在一个事务里执行，中断时整版回滚，库里没有这个版本的行；再次
// 启动时这个版本从头执行。SQLite 上整次迁移随取消回滚，由不连库的用例覆盖。
func TestLiveRunningRowAfterInterruptedScript(t *testing.T) {
	if kind := storetest.Current(t).Kind; kind == dialect.SQLite {
		t.Skip("SQLite 上整次迁移在一个写事务里，取消时的回滚由不连库的用例覆盖")
	}
	handle, kind := openLive(t)
	pool := livePool(t, handle)
	plan := interruptiblePlan(t, kind)
	var statements []Statement
	opts := liveOptions(handle)
	// 轮到版本 2 的第四条语句时调用方取消这次迁移：前三条语句已经执行成功。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts.ObserveStatement = func(s Statement) {
		if s.Track == TrackMain && s.Version == 2 && s.Index == 4 {
			cancel()
		}
	}
	if err := Run(ctx, plan, handle, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("在版本 2 的第四条语句之前取消，报错 = %v, want 包装 context.Canceled", err)
	}
	columns := liveColumnNames(t, handle, "sample_tokens")
	hasOldIndex := func() bool {
		structure, err := ReadTableStructure(context.Background(), handle, "sample_tokens")
		if err != nil {
			t.Fatalf("读出表 sample_tokens 的结构失败: %v", err)
		}
		return slices.ContainsFunc(structure.Indexes, func(index IndexStructure) bool { return index.Name == oldIndexName })
	}
	inPlace := kind == dialect.MySQL || kind == dialect.Dameng
	wantInterrupted := []string{"main:1:done"}
	if inPlace {
		wantInterrupted = []string{"main:1:done", "main:2:running"}
		for _, column := range []string{"r1", "r2", "r3"} {
			if !slices.Contains(columns, column) {
				t.Errorf("用例前提：中断之后表 sample_tokens 应当有列 %s，列 = %v", column, columns)
			}
		}
		if !hasOldIndex() {
			t.Fatalf("用例前提：第四条语句没有执行，索引 %s 应当还在", oldIndexName)
		}
	} else if slices.Contains(columns, "r1") {
		t.Errorf("中断之后回滚了的版本仍然留下了列：%v", columns)
	}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, wantInterrupted) {
		t.Fatalf("中断之后版本行的状态 = %v, want %v", got, wantInterrupted)
	}
	if inPlace {
		// 上一版程序：只登记到版本 1 的计划读到不向后兼容的版本 2，拒绝启动。
		err := Run(context.Background(), planUpToVersionOne(t), handle, liveOptions(handle))
		if !errors.Is(err, ErrUnknownVersion) || !strings.Contains(err.Error(), "版本 2（sample_guarded）") {
			t.Fatalf("只登记到版本 1 的计划对着有 running 行的库启动，报错 = %v, want 包装 ErrUnknownVersion 并写明版本号与名称", err)
		}
		if got := liveVersionStates(t, pool, kind); !slices.Equal(got, wantInterrupted) {
			t.Errorf("上一版程序启动失败之后版本行的状态 = %v, want 与启动之前相同", got)
		}
	}

	// 再次启动：完整的计划接着把这个版本执行完。
	statements = nil
	opts.ObserveStatement = func(s Statement) { statements = append(statements, s) }
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("中断之后再次执行迁移失败: %v", err)
	}
	var sent []string
	for _, s := range statements {
		if s.Track == TrackMain && s.Version == 2 {
			sent = append(sent, s.Text)
		}
	}
	want := slices.Clone(addedColumns)
	if inPlace {
		want = nil
	}
	if kind == dialect.MySQL {
		want = append(want, "ALTER TABLE sample_tokens DROP INDEX "+oldIndexName)
	} else {
		want = append(want, "DROP INDEX "+oldIndexName)
	}
	if !slices.Equal(sent, want) {
		t.Errorf("再次启动时为版本 2 下发的语句 = %q, want %q", sent, want)
	}
	wantRows := []string{"log:1:done", "main:1:done", "main:2:done"}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, wantRows) {
		t.Errorf("再次启动之后版本行的状态 = %v, want %v", got, wantRows)
	}
	columns = liveColumnNames(t, handle, "sample_tokens")
	for _, column := range []string{"r1", "r2", "r3"} {
		if !slices.Contains(columns, column) {
			t.Errorf("再次启动之后表 sample_tokens 没有列 %s：%v", column, columns)
		}
	}
	if hasOldIndex() {
		t.Errorf("再次启动之后索引 %s 还在", oldIndexName)
	}
}

// TestLiveRunningRowOfBatchVersion 是不向后兼容的分批数据版本执行到一半时取消之后的再次启动（PostgreSQL 系、MySQL 与
// 达梦；SQLite 上整次迁移随取消回滚，由不连库的用例覆盖）：第一批提交之后取消，库里有这个版本状态为 running 的版本
// 行，第一批的改动已经提交；再次启动时版本从头执行，批次从第一批重新开始，结果正确，这一行改成 done。
func TestLiveRunningRowOfBatchVersion(t *testing.T) {
	handle, kind := openLive(t)
	if kind == dialect.SQLite {
		t.Skip("SQLite 上整次迁移在一个写事务里，取消时全部回滚，不写 running 行")
	}
	pool := livePool(t, handle)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// backfill 分三批给 sample_tokens 写入 id 为 101、102、103 的行；第一批同时清掉上一次执行留下的这三行。afterFirst
	// 在第一批提交之后调用。
	var afterFirst func()
	backfill := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeNo,
		Run: func(c Context) error {
			for i, id := range []int{101, 102, 103} {
				if err := c.Batch(func(c Context) error {
					if i == 0 {
						if err := c.DB().Exec("DELETE FROM ? WHERE ? BETWEEN 101 AND 103", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}).Error; err != nil {
							return err
						}
					}
					return c.DB().Exec("INSERT INTO ? (?, ?) VALUES (?, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, id).Error
				}); err != nil {
					return err
				}
				if i == 0 && afterFirst != nil {
					afterFirst()
				}
			}
			return nil
		}}
	plan := samplePlan(t, backfill)
	afterFirst = cancel
	if err := Run(ctx, plan, handle, liveOptions(handle)); !errors.Is(err, context.Canceled) {
		t.Fatalf("第一批之后取消，报错 = %v, want 包装 context.Canceled", err)
	}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, []string{"main:1:done", "main:2:done", "main:3:running"}) {
		t.Fatalf("取消之后版本行的状态 = %v, want 版本 1、2 为 done，版本 3 为 running", got)
	}
	conn := liveConn(t, pool)
	if got := liveStrings(t, conn, "SELECT id FROM sample_tokens WHERE id BETWEEN 101 AND 103 ORDER BY id"); !slices.Equal(got, []string{"101"}) {
		t.Fatalf("取消之后 sample_tokens 里回填的行 = %v, want 只有第一批写入的 101", got)
	}

	// 再次启动：版本从头执行，三批各执行一次。
	afterFirst = nil
	if err := Run(context.Background(), plan, handle, liveOptions(handle)); err != nil {
		t.Fatalf("取消之后再次执行迁移失败: %v", err)
	}
	if got := liveVersionStates(t, pool, kind); !slices.Equal(got, []string{"log:1:done", "main:1:done", "main:2:done", "main:3:done"}) {
		t.Errorf("再次启动之后版本行的状态 = %v, want 全部为 done", got)
	}
	if got := liveStrings(t, conn, "SELECT id FROM sample_tokens WHERE id BETWEEN 101 AND 103 ORDER BY id"); !slices.Equal(got, []string{"101", "102", "103"}) {
		t.Errorf("再次启动之后 sample_tokens 里回填的行 = %v, want 101、102、103 各一行", got)
	}
}

// TestLiveRollbackSafeVersionsLeaveNoRunningRow 是声明为 rollback_safe true 的版本不写 running 行（六个数据库）：可回退的
// 结构脚本与可回退的 Go 数据版本执行的过程中，系统表里没有状态为 running 的版本行，执行完之后也没有。PostgreSQL 系上
// 不向后兼容的结构脚本同样不写 running 行；MySQL 与达梦上它在第一条语句之前写入 running 行。
func TestLiveRollbackSafeVersionsLeaveNoRunningRow(t *testing.T) {
	handle, kind := openLive(t)
	pool := livePool(t, handle)
	conn := liveConn(t, pool)
	// runningRows 经另一条连接读系统表里状态为 running 的版本行；表还不存在时按零行计（事务型数据库上整次迁移
	// 还没有提交）。
	runningRows := func() int {
		rows, err := conn.QueryContext(context.Background(), "SELECT version FROM "+quoteIdent(kind, MigrationsTable)+" WHERE track = "+placeholders(kind, 2, " AND state = "), string(TrackMain), StateRunning)
		if err != nil {
			t.Fatalf("读取状态为 running 的版本行失败: %v", err)
		}
		defer rows.Close()
		var versions []string
		for rows.Next() {
			var version string
			if err := rows.Scan(&version); err != nil {
				t.Fatalf("读取状态为 running 的版本行失败: %v", err)
			}
			versions = append(versions, version)
		}
		return len(versions)
	}
	var during []string
	plan := samplePlan(t,
		GoVersion{Track: TrackMain, Number: 3, Name: "tx", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
			during = append(during, "单事务的数据版本执行中:"+strconv.FormatInt(runningRowsOnHandle(t, c.DB(), TrackMain), 10))
			return nil
		}},
		GoVersion{Track: TrackMain, Number: 4, Name: "batch", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
			return c.Batch(func(c Context) error {
				during = append(during, "分批的数据版本执行中:"+strconv.FormatInt(runningRowsOnHandle(t, c.DB(), TrackMain), 10))
				return nil
			})
		}},
	)
	opts := liveOptions(handle)
	opts.ObserveStatement = func(s Statement) {
		if s.Track != TrackMain {
			return
		}
		if kind != dialect.SQLite {
			during = append(during, fmt.Sprintf("版本 %d 的语句之前:%d", s.Version, runningRows()))
		}
	}
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	// 主库轨道的版本 1 声明为 true，版本 2 声明为 false。
	var want []string
	// 主库轨道的版本 1 声明为 true，版本 2 声明为 false；每条语句下发之前各读一次。
	for range plan.Versions(kind, TrackMain)[0].Script.Statements() {
		want = append(want, "版本 1 的语句之前:0")
	}
	for range plan.Versions(kind, TrackMain)[1].Script.Statements() {
		want = append(want, fmt.Sprintf("版本 2 的语句之前:%d", boolInt(kind == dialect.MySQL || kind == dialect.Dameng)))
	}
	if kind == dialect.SQLite {
		want = nil
	}
	want = append(want, "单事务的数据版本执行中:0", "分批的数据版本执行中:0")
	if !slices.Equal(during, want) {
		t.Errorf("执行过程中状态为 running 的版本行 = %q, want %q", during, want)
	}
	if got := liveVersionStates(t, pool, kind); slices.ContainsFunc(got, func(line string) bool { return strings.HasSuffix(line, ":"+StateRunning) }) {
		t.Errorf("执行完之后仍有状态为 running 的版本行：%v", got)
	}
}

// damengSessionParameter 读出 conn 这条连接上 name 这个会话级参数的取值。
func damengSessionParameter(t *testing.T, conn *sql.Conn, name string) string {
	t.Helper()
	return liveString(t, conn, "SELECT SF_GET_SESSION_PARA_VALUE('"+name+"') FROM DUAL")
}

// TestLiveDamengAddColumnKeepsRowsInPlace 是达梦上的会话级参数 ALTER_TABLE_OPT：执行迁移语句的连接上它取 3，脚本里的加列
// 只改数据字典。20 万行的表上加一个带默认值的列之后各行不搬家（ROWID 不变），已有的行读到默认值。实例参数是 0 时，
// 同样的加列在迁移之外执行会重建表（对照），行的 ROWID 改变。迁移结束之后，连接池里两条连接上的参数都恢复成原来的
// 取值；迁移中途失败时同样恢复。
func TestLiveDamengAddColumnKeepsRowsInPlace(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.Dameng {
		t.Skip("只有达梦上加列由会话级参数 ALTER_TABLE_OPT 决定是否重建表")
	}
	pool := livePool(t, handle)
	// 本用例全程占着一条连接（建表、写入与读 ROWID 都在它上面做）；执行器取到迁移锁之后占着两条连接执行迁移，
	// 迁移结束后它们留在连接池里，pooled 读出的就是这两条。
	pool.SetMaxOpenConns(3)
	pool.SetMaxIdleConns(3)
	conn := liveConn(t, pool)
	const (
		rows     = 200000
		table    = "zz_big"
		control  = "zz_big_control"
		noteText = "x"
	)
	// 默认建出的表是簇表，它的 ROWID 是逻辑位置，行搬家之后也不变。这里建堆表：会话级参数 LIST_TABLE 取 1 时建出的
	// 表是堆表，它的 ROWID 是行的物理位置，行搬家之后一定改变。
	liveExec(t, conn, "CALL SF_SET_SESSION_PARA_VALUE('LIST_TABLE', 1)")
	for _, name := range []string{table, control} {
		liveExec(t, conn, "CREATE TABLE "+name+" (id BIGINT PRIMARY KEY, val VARCHAR(32))")
	}
	for low := 1; low <= rows; low += 1000 {
		var values strings.Builder
		for id := low; id < low+1000; id++ {
			fmt.Fprintf(&values, "(%d,'v%d'),", id, id)
		}
		for _, name := range []string{table, control} {
			liveExec(t, conn, "INSERT INTO "+name+" VALUES "+strings.TrimSuffix(values.String(), ","))
		}
	}
	rowids := func(name string) []string {
		return liveStrings(t, conn, "SELECT id || ':' || ROWID FROM "+name+" WHERE id IN (1, 50000, 100000, 200000) ORDER BY id")
	}
	before, controlBefore := rowids(table), rowids(control)
	if len(before) != 4 || len(controlBefore) != 4 {
		t.Fatalf("用例前提：两张表里应当各读到四行的 ROWID：%q %q", before, controlBefore)
	}
	original := damengSessionParameter(t, conn, "ALTER_TABLE_OPT")

	// addColumn 是给 zz_big 加列的脚本版本；probe 在迁移过程中读出执行迁移语句的连接上的参数取值；failing 让迁移失败。
	const addColumn = "-- @rollback_safe true\n-- @statement\n{{- if not (hasColumn \"zz_big\" \"note\")}}\nALTER TABLE zz_big ADD COLUMN note varchar(16) DEFAULT 'x'\n{{- end }}\n"
	var during string
	probe := GoVersion{Track: TrackMain, Number: 3, Name: "probe", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
		if err := c.DB().Raw("SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT') FROM ?", clause.Table{Name: "DUAL"}).Scan(&during).Error; err != nil {
			return err
		}
		return nil
	}}
	plan, err := NewPlan(scriptsWith(t, "dameng/main/0002_sample_guarded.sql", addColumn), []GoVersion{probe})
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	started := time.Now()
	if err := Run(context.Background(), plan, handle, liveOptions(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if during != "3" {
		t.Errorf("迁移过程中执行迁移语句的连接上 ALTER_TABLE_OPT = %q, want 3", during)
	}
	if got := rowids(table); !slices.Equal(got, before) {
		t.Errorf("迁移中的加列让表 %s 的行搬了家：加列前 %q，加列后 %q（迁移用时 %s）", table, before, got, time.Since(started).Round(time.Millisecond))
	}
	if got := liveString(t, conn, "SELECT COUNT(*) FROM "+table+" WHERE note = '"+noteText+"'"); got != strconv.Itoa(rows) {
		t.Errorf("加列之后表 %s 里读到默认值的行数 = %s, want %d", table, got, rows)
	}

	// 对照：实例参数是 0 时，迁移之外的加列重建表，行的 ROWID 改变。
	if original == "0" {
		liveExec(t, conn, "ALTER TABLE "+control+" ADD COLUMN note varchar(16) DEFAULT '"+noteText+"'")
		if got := rowids(control); slices.Equal(got, controlBefore) {
			t.Errorf("对照：实例参数 ALTER_TABLE_OPT 为 0 时迁移之外的加列没有重建表 %s，本用例分辨不出行是否搬家：%q", control, got)
		}
	}

	// 迁移结束之后连接池里两条连接上的参数都恢复成原来的取值；迁移中途失败时同样恢复。
	pooled := func() []string {
		first, second := liveConn(t, pool), liveConn(t, pool)
		defer first.Close()
		defer second.Close()
		settings := []string{damengSessionParameter(t, first, "ALTER_TABLE_OPT"), damengSessionParameter(t, second, "ALTER_TABLE_OPT")}
		slices.Sort(settings)
		return settings
	}
	if got := pooled(); !slices.Equal(got, []string{original, original}) {
		t.Errorf("迁移结束之后连接上的 ALTER_TABLE_OPT = %q, want 两条连接都是 %q", got, original)
	}
	boom := errors.New("模拟的迁移失败")
	failing := GoVersion{Track: TrackMain, Number: 4, Name: "failing", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
		if err := c.DB().Raw("SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT') FROM ?", clause.Table{Name: "DUAL"}).Scan(&during).Error; err != nil {
			return err
		}
		return boom
	}}
	failingPlan, err := NewPlan(scriptsWith(t, "dameng/main/0002_sample_guarded.sql", addColumn), []GoVersion{probe, failing})
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	if err := Run(context.Background(), failingPlan, handle, liveOptions(handle)); !errors.Is(err, boom) {
		t.Fatalf("让迁移中途失败：报错 = %v, want 包装注入的错误", err)
	}
	if during != "3" {
		t.Errorf("失败的迁移里执行迁移语句的连接上 ALTER_TABLE_OPT = %q, want 3", during)
	}
	if got := pooled(); !slices.Equal(got, []string{original, original}) {
		t.Errorf("迁移失败之后连接上的 ALTER_TABLE_OPT = %q, want 两条连接都是 %q", got, original)
	}
}
