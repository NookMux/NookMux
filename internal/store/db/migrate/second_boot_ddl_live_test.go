package dbmigrate

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/gin-gonic/gin"
)

// TestLiveInitDBSecondBootIssuesNoDDL 同一版本建出的库在主节点重启时既不发出 DDL，也不执行任何版本。第一次启动
// （全新库上是全新安装，存量夹具上是打基线之后升级）发出过脚本语句、执行过版本；第二次启动时：
//   - 执行器的语句观测入口（Options.ObserveStatement）没有收到任何脚本语句：全新库上的建表脚本只在第一次启动时
//     下发；
//   - 执行器的进度日志里没有全新库或存量库的判定，也没有任何版本的开始；
//   - GORM 的语句记录器收到的语句里没有 DDL：每次启动的处理只读出配置键、按条件更新与删除数据行。
//
// 日志库独立部署时启动是 InitDB 与 InitLogDB 两次调用：独立部署的日志库上，日志库轨道的版本 1 同样只在第一次
// 启动时执行，第二次启动的 InitLogDB 不执行任何版本。
func TestLiveInitDBSecondBootIssuesNoDDL(t *testing.T) {
	t.Run("全新库", func(t *testing.T) {
		storetest.Boot(t)
		storetest.RunAsMaster(t)
		first := recordBoot(t, InitDB)

		if len(first.observed) == 0 {
			t.Fatal("用例前提：全新库上的第一次启动应经执行器下发建表的脚本语句")
		}
		requireSysLog(t, first.sysLines, "判定为全新库")
		requireSysLog(t, first.sysLines, "版本 1（init）开始")
		assertSecondBootIssuesNoDDL(t, InitDB)
	})

	t.Run("存量库", func(t *testing.T) {
		// 存量夹具：按冻结的主库模型建出全部表，库里没有版本表。
		openLegacyStartupDB(t)
		first := recordBoot(t, InitDB)

		if len(first.observed) != 0 {
			t.Fatalf("存量库上的第一次启动不执行建表改表的初始脚本，执行器却下发了语句 %v", first.observed)
		}
		requireSysLog(t, first.sysLines, "判定为存量库")
		requireSysLog(t, first.sysLines, "版本 2（reconcile_legacy）开始")
		assertSecondBootIssuesNoDDL(t, InitDB)
	})

	t.Run("日志库独立部署", func(t *testing.T) {
		storetest.Boot(t)
		logTarget, ok := storetest.PickLogPeer(t)
		if !ok {
			t.Skip("独立部署的日志库需要另一种数据库可用")
		}
		logTarget.Apply(t, "LOG_SQL_DSN")
		storetest.RunAsMaster(t)
		clearLogDB(t)
		boot := func() error {
			if err := InitDB(); err != nil {
				return err
			}
			return InitLogDB()
		}

		first := recordBoot(t, boot)

		if len(scriptIndexes(first.observed, dbschema.TrackMain, 1)) == 0 {
			t.Fatal("用例前提：全新主库上的第一次启动应经执行器下发主库轨道版本 1 的脚本语句")
		}
		if len(scriptIndexes(first.observed, dbschema.TrackLog, 1)) == 0 {
			t.Fatal("用例前提：空的独立日志库上第一次启动的 InitLogDB 应经执行器下发日志库轨道版本 1 的脚本语句")
		}
		requireSysLog(t, first.sysLines, "迁移：log 轨道的版本 1（init）开始")
		assertSecondBootIssuesNoDDL(t, boot)
	})
}

// bootRecord 是一次主节点启动期间记下的三类痕迹：GORM 语句记录器收到的语句（主库句柄与独立的日志库句柄发出的
// 都在内）、系统日志行、执行器的语句观测入口收到的脚本语句。记录器的自检查询不在 statements 里。
type bootRecord struct {
	statements []string
	sysLines   []string
	observed   []dbschema.Statement
}

// recordBoot 执行一次主节点的启动（boot：日志库与主库同库时是 InitDB，日志库独立部署时是 InitDB 与 InitLogDB）并
// 记下 bootRecord 的三类痕迹。InitDB 与 InitLogDB 打开连接时读取调试开关与日志器的输出位置，所以两样都在启动之前
// 换好，启动结束后复原。
func recordBoot(t *testing.T, boot func() error) bootRecord {
	t.Helper()

	var record bootRecord
	previousObserver := startupStatementObserver
	startupStatementObserver = func(statement dbschema.Statement) { record.observed = append(record.observed, statement) }
	t.Cleanup(func() { startupStatementObserver = previousObserver })

	var buffer bytes.Buffer
	previousWriter, previousDebug := gin.DefaultWriter, common.DebugEnabled
	gin.DefaultWriter, common.DebugEnabled = &buffer, true
	defer func() {
		gin.DefaultWriter, common.DebugEnabled = previousWriter, previousDebug
	}()

	if err := boot(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}

	// 结果只取启动期间的输出：自检查询在取过结果之后才发出，不进结果。
	text := ansiEscape.ReplaceAllString(buffer.String(), "")
	record.statements = traceStatements(text)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[SYS] ") {
			record.sysLines = append(record.sysLines, line)
		}
	}

	// 日志器的级别与输出位置在打开连接时定下：启动结束后经这次启动留下的每一个句柄（主库句柄；日志库独立部署时
	// 还有 InitLogDB 打开的日志库句柄）各发一条带标记的查询，要求标记出现在启动之后的输出里，证明每个句柄发出的
	// 语句都进了上面的结果。标记不出现时句柄的日志器已被换掉或者输出位置不对，取到的语句不完整，判测试失败。
	resultEnd := buffer.Len()
	handles := []namedBootHandle{{handle: dbstore.DB, name: "主库"}}
	if !logDatabaseShared() {
		if dbstore.LOG_DB == nil {
			t.Fatalf("日志库独立部署时启动没有留下日志库句柄：boot 里要有 InitLogDB")
		}
		handles = append(handles, namedBootHandle{handle: dbstore.LOG_DB, name: "日志库"})
	}
	for _, named := range handles {
		marker := recorderCheckValue + "_" + named.name
		var value string
		if err := named.handle.Raw("SELECT ?", marker).Scan(&value).Error; err != nil {
			t.Fatalf("记录器自检失败: 经%s句柄发出自检查询出错: %v", named.name, err)
		}
		checked := ansiEscape.ReplaceAllString(buffer.String()[resultEnd:], "")
		if !strings.Contains(checked, marker) {
			t.Fatalf("记录器自检失败：经%s句柄发出的标记查询没有出现在输出里，日志器的输出位置或级别与预期不符，取到的语句不完整", named.name)
		}
	}
	return record
}

// namedBootHandle 是启动留下的一个句柄和它在错误信息里的称呼。
type namedBootHandle struct {
	handle *dbstore.Handle
	name   string
}

// recorderCheckValue 是记录器自检发出的查询里的标记的前缀，后面接句柄的称呼；自检之后的输出里必须能找到它。
const recorderCheckValue = "second_boot_ddl_recorder_check"

// requireSysLog 断言系统日志行 lines 里有一行含有 want。
func requireSysLog(t *testing.T, lines []string, want string) {
	t.Helper()

	for _, line := range lines {
		if strings.Contains(line, want) {
			return
		}
	}
	t.Errorf("启动的系统日志里没有含「%s」的行：%q", want, lines)
}

// closeMainPool 关闭上一次启动留在 dbstore.DB 里的连接池，再次 InitDB 会打开新的。
func closeMainPool(t *testing.T) {
	t.Helper()

	sqlDB, err := dbstore.DB.SQLDB()
	if err != nil {
		t.Fatalf("取主库连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭主库连接池失败: %v", err)
	}
}

// assertSecondBootIssuesNoDDL 关闭上一次启动留下的连接池模拟重启，再经 boot 启动一次（日志库与主库同库时是 InitDB，
// 日志库独立部署时是 InitDB 与 InitLogDB）并断言这次启动没有发出 DDL、没有执行任何版本，见
// TestLiveInitDBSecondBootIssuesNoDDL。
func assertSecondBootIssuesNoDDL(t *testing.T, boot func() error) {
	t.Helper()

	// 上一次启动留下的连接属于重启之前的那个进程，重启之后不复存在，第二次启动前关闭：主库的连接池，日志库独立
	// 部署时还有日志库的连接池。
	closeMainPool(t)
	if !logDatabaseShared() {
		closeLogPool(t)
	}
	second := recordBoot(t, boot)

	if len(second.observed) != 0 {
		t.Errorf("第二次启动时执行器下发了脚本语句 %v, want 没有语句", second.observed)
	}
	for _, line := range second.sysLines {
		// 执行器的进度日志都以「迁移：」开头；判定为存量库时紧接着还会记下没有对应数据版本的旧标记。
		if strings.Contains(line, "迁移：") || strings.Contains(line, "存量库里的旧标记") {
			t.Errorf("第二次启动时执行器写了进度日志，说明它执行或判定了版本：%s", line)
		}
	}
	// 主节点的启动至少经主库句柄读出一次旧标记，一条语句都没有记录到说明启动发出的语句没有全部进入记录，
	// 不能据此断言没有 DDL。
	if len(second.statements) == 0 {
		t.Fatal("没有记录到任何语句：启动发出的语句没有全部进入记录，取到的语句不可信")
	}
	if ddl := ddlStatements(t, second.statements); len(ddl) != 0 {
		t.Errorf("第二次启动发出了 %d 条 DDL:\n%s", len(ddl), strings.Join(ddl, "\n"))
	}
}

// ansiEscape 匹配日志器给输出着色用的终端控制序列。
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// traceLine 匹配追踪记录里语句所在的行：方括号里是耗时与影响行数，后面是语句。
var traceLine = regexp.MustCompile(`^\[[0-9.]+ms\] \[rows:[^\]]*\] `)

// recordHeader 匹配追踪记录的第一行：时间戳之后是发出语句的源码位置，慢查询与出错的记录在位置
// 之后带有标记。
var recordHeader = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d \S+:\d+`)

// traceStatements 从日志文本里取出每条追踪记录的语句。每条记录以调用位置一行开头，语句从下一行的
// 耗时与影响行数之后开始；语句自身跨行时，后面的行同属这一条记录，直到下一条记录、系统日志行
// （common.SysLog，以 [SYS] 开头）或文本末尾为止。一条语句的各行以单个空格相接。
func traceStatements(text string) []string {
	lines := strings.Split(text, "\n")
	var statements []string
	for i, line := range lines {
		start := traceLine.FindStringIndex(line)
		if start == nil {
			continue
		}
		parts := []string{line[start[1]:]}
		for j := i + 1; j < len(lines) && continuesStatement(lines, j); j++ {
			if lines[j] != "" {
				parts = append(parts, lines[j])
			}
		}
		statements = append(statements, strings.Join(parts, " "))
	}
	return statements
}

// continuesStatement 报告 lines[j] 是否承接上一行的追踪记录。系统日志行以 [SYS] 开头，下一条记录以
// 调用位置一行开头，此外的非空行都是语句的一部分。语句自身可以含空行：空行后面紧跟的是文本末尾、
// 另一个空行、系统日志行或下一条记录的开头时，它才是记录之间的分界。
func continuesStatement(lines []string, j int) bool {
	line := lines[j]
	if strings.HasPrefix(line, "[SYS] ") || recordHeader.MatchString(line) {
		return false
	}
	if line != "" {
		return true
	}
	if j+1 >= len(lines) {
		return false
	}
	next := lines[j+1]
	return next != "" && !strings.HasPrefix(next, "[SYS] ") && !recordHeader.MatchString(next)
}

// ddlKeywords 与 dataKeywords 是启动发出的语句按首词分的两类：前者是 DDL；后者是探测表结构与读写
// 数据用的语句。首词两类都不属于的语句让测试失败，由维护者判定它是不是 DDL 再归类，新的 DDL 写法
// 不会被悄悄漏在判定之外。
var (
	ddlKeywords  = []string{"ALTER", "CREATE", "DROP", "COMMENT", "TRUNCATE", "RENAME"}
	dataKeywords = []string{"SELECT", "WITH", "INSERT", "UPDATE", "DELETE"}
)

// ddlStatements 取出 statements 里的 DDL，去掉结尾的分号。
func ddlStatements(t *testing.T, statements []string) []string {
	t.Helper()
	var out []string
	for _, statement := range statements {
		statement = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(statement), ";"))
		first, _, _ := strings.Cut(statement, " ")
		keyword := strings.ToUpper(first)
		switch {
		case slices.Contains(ddlKeywords, keyword):
			out = append(out, statement)
		case !slices.Contains(dataKeywords, keyword):
			t.Fatalf("启动发出了未归类的语句，判定它是不是 DDL 后补进 ddlKeywords 或 dataKeywords: %s", statement)
		}
	}
	return out
}
