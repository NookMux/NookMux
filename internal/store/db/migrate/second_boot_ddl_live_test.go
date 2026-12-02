package dbmigrate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// recordBaselineEnv 打开基线记录模式：该库还没有基线文件时，把本次取到的 DDL 写成基线。
const recordBaselineEnv = "NOOKMUX_TEST_RECORD_BASELINE"

// TestLiveInitDBSecondBootDDL 守住「同一版本建出的库在主节点重启时，主库启动迁移发出的 DDL」：Boot、
// InitDB 之后挂上语句记录器再跑一次 InitDB，取出的 DDL 与 testdata/second_boot_ddl_<库>.txt 里的基线
// 按多重集比对。模型标签、迁移步骤或方言引用的任何变化都会让这里变红，确认是有意为之之后再更新基线。
// 独立日志库上的 InitLogDB、从旧版本升级上来的库与带数据的库不在这条用例的范围内。
//
// 基线文件一条 DDL 一行，没有 DDL 的库是空文件。NOOKMUX_TEST_RECORD_BASELINE=1 时，该库还没有
// 基线文件就把本次取到的 DDL 写成基线；启动迁移有意变化后先删掉旧基线，再这样重新记录。
func TestLiveInitDBSecondBootDDL(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	// 第一次启动留下的连接属于重启之前的那个进程，重启之后不复存在，第二次启动前关闭。
	sqlDB, err := dbstore.DB.SQLDB()
	if err != nil {
		t.Fatalf("取出第一次启动的连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭第一次启动的连接池失败: %v", err)
	}

	statements := recordStatements(t, func() {
		if err := InitDB(); err != nil {
			t.Fatalf("再次 InitDB 失败: %v", err)
		}
	})
	if len(statements) == 0 {
		t.Fatal("没有记录到任何语句：日志器的输出位置或调试开关可能变了，取到的 DDL 不可信")
	}
	ddl := ddlStatements(t, statements)
	slices.Sort(ddl)
	t.Logf("SECOND_BOOT_DDL|%s|%d（共记录 %d 条语句）", target.Kind, len(ddl), len(statements))
	for _, statement := range ddl {
		t.Logf("SECOND_BOOT_DDL|%s|%s", target.Kind, statement)
	}

	path := filepath.Join("testdata", "second_boot_ddl_"+string(target.Kind)+".txt")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && os.Getenv(recordBaselineEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("建 testdata 目录失败: %v", err)
		}
		if err := os.WriteFile(path, []byte(baselineText(ddl)), 0o644); err != nil {
			t.Fatalf("写基线文件 %s 失败: %v", path, err)
		}
		t.Logf("已生成基线文件 %s（%d 条）", path, len(ddl))
		return
	}
	if err != nil {
		t.Fatalf("读取基线文件 %s 失败: %v（本次取到 %d 条 DDL）", path, err, len(ddl))
	}
	want := baselineStatements(raw)
	if !slices.Equal(ddl, want) {
		gone, extra := diffMultiset(want, ddl)
		t.Errorf("第二次启动的 DDL 与基线不一致：比基线多出 %d 条、缺少 %d 条\n\n多出:\n%s\n缺少:\n%s",
			len(extra), len(gone), strings.Join(extra, "\n"), strings.Join(gone, "\n"))
	}
}

// recordStatements 在 fn 执行期间收集 GORM 输出的每条语句。GORM 的日志器把语句写给 gin.DefaultWriter，
// 调试开关打开时每条语句都记；这两样都在 InitDB 打开连接时读取，所以在 fn 之前换好，fn 结束后复原。
// fn 期间写进 gin.DefaultWriter 的系统日志一并收进缓冲区，不输出。
//
// 日志器的级别与输出位置在打开连接时定下，连接若以更低的级别打开，缓冲区里只有慢查询与出错的语句。
// 所以 fn 返回后经它留下的主库句柄发一条语句，要求它出现在缓冲区里，证明取到的是全部语句；
// 这条语句是查询，不进基线。
func recordStatements(t *testing.T, fn func()) []string {
	t.Helper()
	var buf bytes.Buffer
	previousWriter, previousDebug := gin.DefaultWriter, common.DebugEnabled
	gin.DefaultWriter, common.DebugEnabled = &buf, true
	defer func() {
		gin.DefaultWriter, common.DebugEnabled = previousWriter, previousDebug
	}()
	fn()
	var marker string
	if err := dbstore.DB.Raw("SELECT ?", recorderCheckValue).Scan(&marker).Error; err != nil {
		t.Fatalf("记录器自检失败: %v", err)
	}
	if !strings.Contains(buf.String(), recorderCheckValue) {
		t.Fatal("记录器自检失败：日志器的输出位置或级别与预期不符，取到的语句不完整")
	}
	return traceStatements(ansiEscape.ReplaceAllString(buf.String(), ""))
}

// recorderCheckValue 是记录器自检发出的查询里的一个取值，缓冲区里必须能找到它。
const recorderCheckValue = "second_boot_ddl_recorder_check"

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

// ddlKeywords 与 dataKeywords 是启动迁移发出的语句按首词分的两类：前者是 DDL，进基线；后者是探测
// 表结构与回填数据用的语句，不进基线。首词两类都不属于的语句让测试失败，由维护者判定它是不是
// DDL 再归类，新的 DDL 写法不会被悄悄漏在基线之外。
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
			t.Fatalf("启动迁移发出了未归类的语句，判定它是不是 DDL 后补进 ddlKeywords 或 dataKeywords: %s", statement)
		}
	}
	return out
}

// baselineText 把排好序的语句写成基线文件的内容：一条一行；没有语句时文件为空。
func baselineText(statements []string) string {
	if len(statements) == 0 {
		return ""
	}
	return strings.Join(statements, "\n") + "\n"
}

// baselineStatements 读出基线文件里的语句：一行一条，排好序后返回；空文件是没有语句。
func baselineStatements(raw []byte) []string {
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil
	}
	statements := strings.Split(text, "\n")
	slices.Sort(statements)
	return statements
}

// diffMultiset 按多重集比较两个语句序列，返回只在 a 里和只在 b 里的语句，各自排好序。
func diffMultiset(a, b []string) (onlyA, onlyB []string) {
	count := map[string]int{}
	for _, statement := range a {
		count[statement]++
	}
	for _, statement := range b {
		count[statement]--
	}
	for statement, n := range count {
		switch {
		case n > 0:
			onlyA = append(onlyA, statement)
		case n < 0:
			onlyB = append(onlyB, statement)
		}
	}
	slices.Sort(onlyA)
	slices.Sort(onlyB)
	return onlyA, onlyB
}
