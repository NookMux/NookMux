package dbmigrate

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	osexec "os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/gin-gonic/gin"
)

// 本文件在真实库上验证多个副本同时启动时迁移串行执行：没有版本表的库上两个进程同时启动，两边都启动成功、迁移只
// 执行一次；后到的副本在等待上限之内等到迁移锁之后启动成功，等待上限很短时得到写明等待时长的错误。两个进程都是
// 真实的测试进程，各自走生产启动路径 InitDB：子进程的入口是 TestLiveBootHelperProcess。
//
//   - 并发：全部六个数据库都用两个进程（SQLite 的迁移锁是库文件上的写事务，只在进程之间才有争用）。
//   - 中途退出：MySQL 与达梦上结构版本的语句逐条生效，进程在版本执行到一半时退出留下的结构由下一次启动接着处理
//     （TestLiveBootResumesAfterProcessExit）；
//   - 迁移锁丢失：MySQL 上持锁连接被结束之后，留在服务端等元数据锁的语句与立刻重启的一次执行相撞
//     （TestLiveMySQLRestartRightAfterMigrationLockLost）。

// 子进程入口 TestLiveBootHelperProcess 读取的环境变量。
const (
	// bootHelperEnv 非空时本进程是跨进程启动的用例起出的子进程。
	bootHelperEnv = "NOOKMUX_BOOT_HELPER"
	// bootHelperKind 是子进程连接的数据库种类。
	bootHelperKind = "NOOKMUX_BOOT_HELPER_KIND"
	// bootHelperSQLitePath 是 SQLite 主库的库文件（主库为 SQLite 时 SQL_DSN 为空，库文件取这个值）。
	bootHelperSQLitePath = "NOOKMUX_BOOT_HELPER_SQLITE_PATH"
	// bootHelperHold 是子进程持有迁移锁停留的语句（轨道:版本:语句序号）：执行器下发这条语句之前，子进程向标准
	// 输出打印一行 HELD，等到标准输入上读到一行之后继续。
	bootHelperHold = "NOOKMUX_BOOT_HELPER_HOLD"
	// bootHelperExitAfter 是让子进程退出的语句（轨道:版本:语句序号）：这条语句执行成功之后子进程立即退出。
	bootHelperExitAfter = "NOOKMUX_BOOT_HELPER_EXIT_AFTER"
	// bootHelperLockWait 是子进程等迁移锁的上限（毫秒），为空时取执行器的默认值。
	bootHelperLockWait = "NOOKMUX_BOOT_HELPER_LOCK_WAIT_MS"
	// bootHelperScripts 是子进程的启动迁移带上的只供测试的脚本目录，取值为 bootScriptsProbe、bootScriptsLockProbe 或
	// bootScriptsUnsafeProbe。
	bootHelperScripts = "NOOKMUX_BOOT_HELPER_SCRIPTS"
)

// 只供测试的脚本目录：probe 带上结构版本 boot_probe；lock-probe 带上 boot_probe 与 lock_probe；unsafe-probe 带上
// boot_probe、lock_probe 与 boot_unsafe_probe。
const (
	bootScriptsProbe       = "probe"
	bootScriptsLockProbe   = "lock-probe"
	bootScriptsUnsafeProbe = "unsafe-probe"
)

// 子进程的退出码：启动成功为 0；启动以错误终止为 bootHelperFailureCode；在指定的语句之后退出为
// bootHelperExitCode。
const (
	bootHelperFailureCode = 3
	bootHelperExitCode    = 91
)

// scriptPoint 是脚本里的一条语句所在的位置：轨道、版本号与语句序号。
type scriptPoint struct {
	track   dbschema.Track
	version int
	index   int
}

// String 给出环境变量里的写法：轨道:版本:语句序号。
func (p scriptPoint) String() string {
	return fmt.Sprintf("%s:%d:%d", p.track, p.version, p.index)
}

// parseScriptPoint 解析轨道:版本:语句序号的写法；text 为空时返回 nil。
func parseScriptPoint(text string) *scriptPoint {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, ":")
	if len(parts) != 3 {
		return &scriptPoint{track: dbschema.Track(parts[0]), version: -1}
	}
	version, _ := strconv.Atoi(parts[1])
	index, _ := strconv.Atoi(parts[2])
	return &scriptPoint{track: dbschema.Track(parts[0]), version: version, index: index}
}

// TestLiveBootHelperProcess 是跨进程启动的用例起出的子进程的入口。子进程以主节点身份对当前测试库走一遍生产
// 启动路径（InitDB，LOG_SQL_DSN 非空时接着 InitLogDB），并把这次启动的痕迹写到标准输出，每行一条：
//
//	HELD                    执行器即将下发 bootHelperHold 指定的语句，此时子进程持有迁移锁，等标准输入上的一行
//	STMT\t<轨道>:<版本>:<序号>  执行器下发了一条脚本语句（执行之前）
//	SYS\t<日志>               启动期间的一条系统日志
//	EXITED-AFTER\t<位置>    bootHelperExitAfter 指定的语句执行成功，子进程随即以 bootHelperExitCode 退出；指定的语句之后
//	                        必须还有脚本语句：观测入口只在语句下发之前被调用，它是最后一条语句时没有时机退出
//	BOOT-OK / BOOT-ERR\t<错误>  启动的结果，随后以 0 或 bootHelperFailureCode 退出
func TestLiveBootHelperProcess(t *testing.T) {
	if os.Getenv(bootHelperEnv) != "1" {
		t.Skip("这个用例只由跨进程启动的用例起出的子进程执行")
	}
	gin.DefaultWriter = &bootHelperLogWriter{}
	common.IsMasterNode = true
	switch os.Getenv(bootHelperScripts) {
	case bootScriptsProbe:
		startupScriptFS = startupScriptsWithProbe
	case bootScriptsLockProbe:
		startupScriptFS = startupScriptsWithLockProbe
	case bootScriptsUnsafeProbe:
		startupScriptFS = startupScriptsWithUnsafeProbe
	}
	if ms := os.Getenv(bootHelperLockWait); ms != "" {
		n, err := strconv.Atoi(ms)
		if err != nil {
			fmt.Printf("HELPER-FAILED 无法解析等迁移锁的上限 %q: %v\n", ms, err)
			os.Exit(2)
		}
		startupLockWait = time.Duration(n) * time.Millisecond
	}
	if os.Getenv(bootHelperKind) == string(dialect.SQLite) {
		infradb.SQLitePath = os.Getenv(bootHelperSQLitePath)
	}
	hold, exitAfter := parseScriptPoint(os.Getenv(bootHelperHold)), parseScriptPoint(os.Getenv(bootHelperExitAfter))
	stdin := bufio.NewReader(os.Stdin)
	startupStatementObserver = func(statement dbschema.Statement) {
		point := scriptPoint{track: statement.Track, version: statement.Version, index: statement.Index}
		// 观测入口在一条语句下发之前被调用：轮到指定的语句的下一条语句，说明指定的语句已经执行成功，子进程在下发
		// 这条语句之前退出。
		if exitAfter != nil && point.track == exitAfter.track && point.version == exitAfter.version && point.index == exitAfter.index+1 {
			fmt.Printf("EXITED-AFTER\t%s\n", exitAfter)
			os.Exit(bootHelperExitCode)
		}
		fmt.Printf("STMT\t%s\n", point)
		if hold != nil && point == *hold {
			fmt.Println("HELD")
			_, _ = stdin.ReadString('\n')
		}
	}

	fmt.Println("STARTED")
	err := InitDB()
	if err == nil && strings.TrimSpace(os.Getenv("LOG_SQL_DSN")) != "" {
		err = InitLogDB()
	}
	if err != nil {
		fmt.Printf("BOOT-ERR\t%v\n", err)
		os.Exit(bootHelperFailureCode)
	}
	fmt.Println("BOOT-OK")
	os.Exit(0)
}

// bootHelperLogWriter 把子进程的系统日志转写到标准输出：系统日志行（以 [SYS] 开头）去掉前缀与时间戳之后以
// SYS 与一个制表符开头写出，其余输出（GORM 的日志）丢弃。
type bootHelperLogWriter struct {
	mu  sync.Mutex
	buf []byte
}

// Write 把 p 里完整的行转写出去，不完整的行留到下一次。
func (w *bootHelperLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		end := bytes.IndexByte(w.buf, '\n')
		if end < 0 {
			break
		}
		line := string(w.buf[:end])
		w.buf = w.buf[end+1:]
		if message, ok := strings.CutPrefix(line, "[SYS] "); ok {
			if _, message, ok = strings.Cut(message, " | "); ok {
				fmt.Printf("SYS\t%s\n", message)
			}
		}
	}
	return len(p), nil
}

// bootChildOptions 是起出一个启动子进程的参数。
type bootChildOptions struct {
	// hold 非空时子进程在执行器下发这条语句之前持有迁移锁停留，直到 bootChild.release 放行。
	hold *scriptPoint
	// exitAfter 非空时子进程在这条语句执行成功之后退出；它必须不是所在版本的最后一条语句。
	exitAfter *scriptPoint
	// lockWait 是子进程等迁移锁的上限，零值取执行器的默认值。
	lockWait time.Duration
	// scripts 给出子进程的启动迁移带上的只供测试的脚本目录（bootScriptsProbe、bootScriptsLockProbe 或 bootScriptsUnsafeProbe），为空时用
	// 内嵌的脚本目录。
	scripts string
}

// bootChild 是一个正在运行的启动子进程：它的输出按到达的先后记在 lines 里，exited 给出它的结束状态。退出状态
// 在子进程的输出读完之后才送到 exited，读到退出状态的调用方看到的一定是完整的输出。
type bootChild struct {
	t     *testing.T
	cmd   *osexec.Cmd
	stdin io.WriteCloser
	// mu 保护 lines。
	mu     sync.Mutex
	lines  []bootChildLine
	exited chan error
	// outputDone 在读取子进程输出的协程读完之后关闭。
	outputDone chan struct{}
	// stderr 收集子进程的标准错误，子进程失败时写进测试日志。
	stderr syncBuffer
}

// bootChildLine 是子进程输出的一行与它到达的时刻。
type bootChildLine struct {
	text string
	at   time.Time
}

// startBootChild 起出一个子进程，对 target（storetest.Boot 的返回值，已经注入主库）以主节点身份启动。子进程继承
// 本进程的 LOG_SQL_DSN，主库的连接串显式传入。测试结束时仍在运行的子进程被结束。
func startBootChild(t *testing.T, target storetest.Target, opts bootChildOptions) *bootChild {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("读取当前目录失败: %v", err)
	}
	child := &bootChild{t: t, exited: make(chan error, 1), outputDone: make(chan struct{})}
	child.cmd = osexec.Command(os.Args[0], "-test.run=^TestLiveBootHelperProcess$")
	child.cmd.Dir = dir
	child.cmd.Env = append(os.Environ(),
		bootHelperEnv+"=1",
		bootHelperKind+"="+string(target.Kind),
		"LOG_SQL_DSN="+strings.TrimSpace(os.Getenv("LOG_SQL_DSN")),
	)
	if target.Kind == dialect.SQLite {
		child.cmd.Env = append(child.cmd.Env, "SQL_DSN=", bootHelperSQLitePath+"="+target.DSN)
	} else {
		child.cmd.Env = append(child.cmd.Env, "SQL_DSN="+target.DSN)
	}
	if opts.hold != nil {
		child.cmd.Env = append(child.cmd.Env, bootHelperHold+"="+opts.hold.String())
	}
	if opts.exitAfter != nil {
		child.cmd.Env = append(child.cmd.Env, bootHelperExitAfter+"="+opts.exitAfter.String())
	}
	if opts.lockWait > 0 {
		child.cmd.Env = append(child.cmd.Env, bootHelperLockWait+"="+strconv.FormatInt(opts.lockWait.Milliseconds(), 10))
	}
	if opts.scripts != "" {
		child.cmd.Env = append(child.cmd.Env, bootHelperScripts+"="+opts.scripts)
	}
	child.stdin, err = child.cmd.StdinPipe()
	if err != nil {
		t.Fatalf("取出子进程的标准输入失败: %v", err)
	}
	output, err := child.cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("取出子进程的输出失败: %v", err)
	}
	child.cmd.Stderr = &child.stderr
	if err := child.cmd.Start(); err != nil {
		t.Fatalf("起出子进程失败: %v", err)
	}
	t.Cleanup(func() {
		if child.done() {
			return
		}
		_ = child.cmd.Process.Kill()
		<-child.exited
	})
	go func() {
		defer close(child.outputDone)
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			child.addLine(scanner.Text())
		}
	}()
	go func() {
		// 子进程退出之后先等读取输出的协程读完，再取它的退出状态：exec.Cmd.Wait 在进程退出时关闭输出的读取端，
		// 先于读取调用它会丢掉那时还没有读走的输出。之后的断言（例如子进程退出之前写出的 BOOT-ERR 行）因此都
		// 落在完整的输出上。
		<-child.outputDone
		child.exited <- child.cmd.Wait()
	}()
	return child
}

// addLine 记下子进程输出的一行。
func (c *bootChild) addLine(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, bootChildLine{text: text, at: time.Now()})
}

// snapshot 给出子进程到目前为止的全部输出。
func (c *bootChild) snapshot() []bootChildLine {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lines)
}

// done 报告子进程是否已经结束，可以重复调用；已经结束时它的输出已经全部读到。退出状态留在 exited 里，
// 之后调用 wait 与 awaitLine 的调用方照常取到它。
func (c *bootChild) done() bool {
	select {
	case err := <-c.exited:
		c.exited <- err
		return true
	default:
		return false
	}
}

// report 把子进程到目前为止的输出写进测试日志。
func (c *bootChild) report() {
	c.t.Helper()
	for _, line := range c.snapshot() {
		c.t.Logf("子进程输出：%s", line.text)
	}
	if text := strings.TrimSpace(c.stderr.String()); text != "" {
		c.t.Logf("子进程的标准错误：\n%s", text)
	}
}

// syncBuffer 是可以并发写入的缓冲区：exec 包在另一个协程里写子进程的标准错误，用例在测试协程里读它。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write 把 p 追加到缓冲区。
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String 给出缓冲区里已有的内容。
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// awaitLine 等到子进程输出以 prefix 开头的一行并返回它；子进程先结束、或者超过 timeout 时判测试失败。子进程
// 先结束时写进测试日志的是它的完整输出。
func (c *bootChild) awaitLine(t *testing.T, what, prefix string, timeout time.Duration) bootChildLine {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for {
		for _, line := range c.snapshot() {
			if strings.HasPrefix(line.text, prefix) {
				return line
			}
		}
		select {
		case err := <-c.exited:
			c.exited <- err
			c.report()
			t.Fatalf("等待子进程输出「%s」时子进程已经结束：%v", what, err)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			c.report()
			t.Fatalf("等待子进程输出「%s」超过 %s", what, timeout)
		}
	}
}

// release 放行停留中的子进程，记下放行的时刻。
func (c *bootChild) release(t *testing.T) time.Time {
	t.Helper()

	if _, err := io.WriteString(c.stdin, "release\n"); err != nil {
		t.Fatalf("放行子进程失败: %v", err)
	}
	return time.Now()
}

// wait 等子进程结束并返回它的退出码；超过 timeout 时判测试失败。返回时子进程的输出已经全部读到。
func (c *bootChild) wait(t *testing.T, timeout time.Duration) int {
	t.Helper()

	select {
	case err := <-c.exited:
		c.exited <- err
		if code, ok := err.(*osexec.ExitError); ok {
			return code.ExitCode()
		}
		if err == nil {
			return 0
		}
		c.report()
		t.Fatalf("等待子进程结束失败: %v", err)
	case <-time.After(timeout):
		c.report()
		t.Fatalf("子进程在 %s 之内没有结束", timeout)
	}
	return -1
}

// statements 给出子进程的启动经执行器下发的脚本语句，按下发先后。
func (c *bootChild) statements() []dbschema.Statement {
	var out []dbschema.Statement
	for _, line := range c.snapshot() {
		if point := parseScriptPoint(strings.TrimPrefix(line.text, "STMT\t")); strings.HasPrefix(line.text, "STMT\t") && point != nil {
			out = append(out, dbschema.Statement{Track: point.track, Version: point.version, Index: point.index})
		}
	}
	return out
}

// sysLines 给出子进程启动期间的系统日志，按先后。
func (c *bootChild) sysLines() []string {
	var out []string
	for _, line := range c.snapshot() {
		if message, ok := strings.CutPrefix(line.text, "SYS\t"); ok {
			out = append(out, message)
		}
	}
	return out
}

// bootError 给出子进程的启动错误：退出码是 bootHelperFailureCode、输出里有一行 BOOT-ERR 时返回它写出的错误。
func (c *bootChild) bootError(t *testing.T) string {
	t.Helper()

	var message string
	for _, line := range c.snapshot() {
		if text, ok := strings.CutPrefix(line.text, "BOOT-ERR\t"); ok {
			message = text
		}
	}
	if message == "" {
		c.report()
		t.Fatal("子进程以启动失败结束，却没有输出 BOOT-ERR 行")
	}
	return message
}

// migrationProgressLines 取出系统日志里执行器的进度日志：判定全新库或存量库、每个版本的开始与直接记为已应用、
// 没有对应数据版本的旧标记。它们都以「迁移：」或「存量库里的旧标记」开头；取到迁移锁与保活的提示不在其中。
func migrationProgressLines(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		return !strings.HasPrefix(line, "迁移：") && !strings.HasPrefix(line, "存量库里的旧标记")
	})
}

// startupTrace 记下一次进程内启动留下的两类痕迹：系统日志（common.SysLog）与执行器的语句观测入口收到的脚本语句。
type startupTrace struct {
	mu           sync.Mutex
	partial      []byte
	lines        []string
	observedStmt []dbschema.Statement
}

// traceStartup 开始记录之后的一次启动，测试结束后复原日志的输出位置与语句观测入口。
func traceStartup(t *testing.T) *startupTrace {
	t.Helper()

	trace := &startupTrace{}
	previousWriter, previousObserver := gin.DefaultWriter, startupStatementObserver
	gin.DefaultWriter = trace
	startupStatementObserver = func(statement dbschema.Statement) {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.observedStmt = append(trace.observedStmt, statement)
	}
	t.Cleanup(func() { gin.DefaultWriter, startupStatementObserver = previousWriter, previousObserver })
	return trace
}

// Write 记下系统日志行（以 [SYS] 开头，去掉前缀与时间戳），其余输出丢弃。
func (tr *startupTrace) Write(p []byte) (int, error) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.partial = append(tr.partial, p...)
	for {
		end := bytes.IndexByte(tr.partial, '\n')
		if end < 0 {
			break
		}
		line := string(tr.partial[:end])
		tr.partial = tr.partial[end+1:]
		if message, ok := strings.CutPrefix(line, "[SYS] "); ok {
			if _, message, ok = strings.Cut(message, " | "); ok {
				tr.lines = append(tr.lines, message)
			}
		}
	}
	return len(p), nil
}

// sysLines 给出启动期间的系统日志，按先后。
func (tr *startupTrace) sysLines() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.lines)
}

// statements 给出启动期间执行器下发的脚本语句，按下发先后。
func (tr *startupTrace) statements() []dbschema.Statement {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.observedStmt)
}

// openBootHandle 打开 target（storetest.Boot 的返回值）的句柄，供用例在启动之外读出库里的版本行与结构；测试结束时
// 关闭。SQLite 的库文件取 target.DSN：storetest.Current 每次调用都给 SQLite 另建一个临时的库文件，启动过的库
// 只有 Boot 的返回值指得出来。
func openBootHandle(t *testing.T, target storetest.Target) *dbstore.Handle {
	t.Helper()

	handle, err := dbstore.Open(target.Kind, target.DSN)
	if err != nil {
		t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 %s 库的句柄失败: %v", target.Kind, err)
		}
	})
	return handle
}

// lockWaiterProbe 给出在这个库上查出「有会话正在等迁移锁」的查询：PostgreSQL 系是 pg_locks 里尚未取得的咨询锁，
// MySQL 是等用户级锁的会话。达梦的咨询锁在数据字典里查不到，SQLite 的写锁没有可查的会话，这两个库上没有查询。
func lockWaiterProbe(kind dialect.Kind) (string, bool) {
	switch {
	case dbstore.NewHandle(nil, kind).Dialect.Family() == dialect.FamilyPostgreSQL:
		return "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted", true
	case kind == dialect.MySQL:
		return "SELECT count(*) FROM information_schema.PROCESSLIST WHERE STATE = 'User lock'", true
	}
	return "", false
}

// awaitLockWaiter 等到后到的副本确实在等迁移锁：能查到等待方的库上等到查询结果大于 0，查不到的库上等到它
// 启动满 3 秒。since 是后到的副本开始启动的时刻。
func awaitLockWaiter(t *testing.T, kind dialect.Kind, handle *dbstore.Handle, since time.Time) {
	t.Helper()

	const leastWait = 3 * time.Second
	deadline := time.Now().Add(60 * time.Second)
	for {
		probe, observable := lockWaiterProbe(kind)
		waiting := 0
		if observable {
			if err := handle.Raw(probe).Scan(&waiting).Error; err != nil {
				t.Fatalf("查询正在等迁移锁的会话失败: %v", err)
			}
		}
		if (waiting > 0 || !observable) && time.Since(since) >= leastWait {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("后到的副本启动 %s 之后仍然没有在等迁移锁（等锁的会话数 %d）", time.Since(since).Round(time.Second), waiting)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// scriptIndexes 取出 statements 里 track 轨道 version 这个版本被下发的语句序号，保持先后。
func scriptIndexes(statements []dbschema.Statement, track dbschema.Track, version int) []int {
	var out []int
	for _, statement := range statements {
		if statement.Track == track && statement.Version == version {
			out = append(out, statement.Index)
		}
	}
	return out
}

// countLines 统计 lines 里含有 want 的行数。
func countLines(lines []string, want string) int {
	return len(slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !strings.Contains(line, want) }))
}

// versionStartLine 给出执行器开始执行某个版本时写的进度日志。
func versionStartLine(version dbschema.GoVersion) string {
	return fmt.Sprintf("迁移：%s 轨道的版本 %d（%s）开始", version.Track, version.Number, version.Name)
}

// assertBootedFresh 打开 target（storetest.Boot 的返回值），断言它的结构与全新安装相同，两条轨道的版本行是全新
// 安装的版本行。
func assertBootedFresh(t *testing.T, target storetest.Target, canonical []string) {
	t.Helper()

	handle := openBootHandle(t, target)
	assertSameStructure(t, "启动之后的结构与全新安装的结构", canonical, readAppStructure(t, handle.DB, handle.Kind()))
	assertVersionRows(t, handle, dbschema.TrackMain, handle.Kind(), freshRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, handle.Kind(), freshRows(dbschema.TrackLog))
}

// assertExecutedNothing 断言一次启动没有执行任何版本：执行器没有下发脚本语句，也没有判定全新库或存量库、开始
// 任何版本或者记下旧标记。
func assertExecutedNothing(t *testing.T, statements []dbschema.Statement, sysLines []string) {
	t.Helper()

	if len(statements) != 0 {
		t.Errorf("启动执行了脚本语句 %v, want 没有语句", statements)
	}
	if progress := migrationProgressLines(sysLines); len(progress) != 0 {
		t.Errorf("启动写了执行器的进度日志，说明它判定或执行了版本：%q", progress)
	}
}

// assertTookMigrationLock 断言网络数据库上的一次启动恰好取到一次迁移锁：系统日志里恰有一条「已取得迁移锁」。
// SQLite 的迁移锁是写事务，没有对应的日志。
func assertTookMigrationLock(t *testing.T, kind dialect.Kind, sysLines []string) {
	t.Helper()

	if kind != dialect.SQLite && countLines(sysLines, "已取得迁移锁") != 1 {
		t.Errorf("启动的系统日志里应当恰有一条「已取得迁移锁」：%q", sysLines)
	}
}

// TestLiveConcurrentBootsSerializeMigration 是没有版本表的库上两个进程同时启动，两个进程都是真实的进程，各自走
// 生产启动路径 InitDB：
//   - 两个进程同时启动时都启动成功，迁移只执行一次：版本 1 的每条语句只由其中一个进程下发一次，每个数据版本
//     只开始一次；启动之后结构与全新安装相同，版本行是全新安装的版本行。
//   - 一个进程的迁移进行期间另一个进程启动：后到的进程等到迁移锁之后启动成功，它取到迁移锁的时刻不早于持锁
//     的进程放行的时刻，没有执行任何版本。PostgreSQL 系与 MySQL 上从库里查得到它正在等迁移锁。
//   - 等迁移锁的上限很短时，后到的进程在等锁到期之后以「另一个副本正在迁移，已等待 N 秒」的错误终止启动，
//     没有执行任何版本，这时持锁的进程仍在迁移；持锁的进程完成迁移之后再启动一次，同样不执行任何版本。
func TestLiveConcurrentBootsSerializeMigration(t *testing.T) {
	canonical := canonicalMainStructure(t)

	t.Run("两个进程同时启动、迁移只执行一次", func(t *testing.T) {
		target := storetest.Boot(t)
		first := startBootChild(t, target, bootChildOptions{})
		second := startBootChild(t, target, bootChildOptions{})
		for _, child := range []*bootChild{first, second} {
			if code := child.wait(t, 5*time.Minute); code != 0 {
				child.report()
				t.Errorf("同时启动的进程以退出码 %d 结束，启动错误：%s", code, child.bootError(t))
			}
		}

		// 日志库与主库同库：主库轨道的版本 1 建出了 logs 表，日志库轨道的版本 1 不下发。
		want := idsFrom(1, len(initScriptStatements(t, target.Kind, initTrackMain)))
		issued := append(scriptIndexes(first.statements(), dbschema.TrackMain, 1), scriptIndexes(second.statements(), dbschema.TrackMain, 1)...)
		if !slices.Equal(issued, want) {
			t.Errorf("两个进程下发的版本 1 语句序号合计 = %v, want 每条语句各下发一次 %v", issued, want)
		}
		for _, statement := range append(first.statements(), second.statements()...) {
			if statement.Track != dbschema.TrackMain || statement.Version != 1 {
				t.Errorf("全新库上的启动下发了版本 1 之外的脚本语句：%s 轨道的版本 %d 的第 %d 条", statement.Track, statement.Version, statement.Index)
			}
		}
		logs := append(first.sysLines(), second.sysLines()...)
		for _, version := range dataVersions() {
			if got := countLines(logs, versionStartLine(version)); got != 1 {
				t.Errorf("两个进程的启动里数据版本 %s 轨道的版本 %d（%s）开始了 %d 次, want 1 次", version.Track, version.Number, version.Name, got)
			}
		}
		for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
			if got := countLines(logs, fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为全新库", track)); got != 1 {
				t.Errorf("两个进程的启动里「%s 轨道判定为全新库」出现了 %d 次, want 1 次", track, got)
			}
			if got := countLines(logs, fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为存量库", track)); got != 0 {
				t.Errorf("没有版本表的空库被判定为存量库：%d 次", got)
			}
		}
		assertBootedFresh(t, target, canonical)
	})

	t.Run("后到的副本等到迁移锁之后启动成功", func(t *testing.T) {
		target := storetest.Boot(t)
		observer := openBootHandle(t, target)
		holder := startBootChild(t, target, bootChildOptions{hold: &scriptPoint{track: dbschema.TrackMain, version: 1, index: 1}})
		holder.awaitLine(t, "持锁的进程开始迁移", "HELD", 60*time.Second)

		waiter := startBootChild(t, target, bootChildOptions{})
		startedAt := waiter.awaitLine(t, "后到的进程开始启动", "STARTED", 60*time.Second).at
		awaitLockWaiter(t, target.Kind, observer, startedAt)
		if waiter.done() {
			waiter.report()
			t.Fatal("持锁的进程还在迁移，后到的进程已经结束：它没有等迁移锁")
		}
		releasedAt := holder.release(t)

		if code := waiter.wait(t, 5*time.Minute); code != 0 {
			waiter.report()
			t.Fatalf("后到的进程以退出码 %d 结束，启动错误：%s", code, waiter.bootError(t))
		}
		if finishedAt := time.Now(); finishedAt.Before(releasedAt) {
			t.Errorf("后到的进程在 %v 结束启动，早于持锁的进程放行的时刻 %v", finishedAt, releasedAt)
		}
		if target.Kind != dialect.SQLite {
			acquired := waiter.awaitLine(t, "后到的进程取到迁移锁", "SYS\t已取得迁移锁", 0)
			if acquired.at.Before(releasedAt) {
				t.Errorf("后到的进程在 %v 取到迁移锁，早于持锁的进程放行的时刻 %v", acquired.at, releasedAt)
			}
		}
		if code := holder.wait(t, 5*time.Minute); code != 0 {
			holder.report()
			t.Fatalf("持锁的进程以退出码 %d 结束，启动错误：%s", code, holder.bootError(t))
		}
		assertExecutedNothing(t, waiter.statements(), waiter.sysLines())
		assertTookMigrationLock(t, target.Kind, waiter.sysLines())
		want := idsFrom(1, len(initScriptStatements(t, target.Kind, initTrackMain)))
		if got := scriptIndexes(holder.statements(), dbschema.TrackMain, 1); !slices.Equal(got, want) {
			t.Errorf("持锁的进程下发的版本 1 语句序号 = %v, want %v", got, want)
		}
		assertBootedFresh(t, target, canonical)
	})

	t.Run("等待上限很短时后到的副本启动失败", func(t *testing.T) {
		target := storetest.Boot(t)
		holder := startBootChild(t, target, bootChildOptions{hold: &scriptPoint{track: dbschema.TrackMain, version: 1, index: 1}})
		holder.awaitLine(t, "持锁的进程开始迁移", "HELD", 60*time.Second)

		const lockWait = 2 * time.Second
		waiter := startBootChild(t, target, bootChildOptions{lockWait: lockWait})
		if code := waiter.wait(t, 2*time.Minute); code != bootHelperFailureCode {
			waiter.report()
			t.Fatalf("等迁移锁的上限 %s 时后到的进程以退出码 %d 结束, want %d", lockWait, code, bootHelperFailureCode)
		}
		if holder.done() {
			holder.report()
			t.Fatal("持锁的进程在后到的进程等锁到期之前已经结束")
		}
		message := waiter.bootError(t)
		requireErrorContains(t, errors.New(message), "迁移主库失败",
			fmt.Sprintf("另一个副本正在迁移，已等待 %d 秒", int64(math.Ceil(lockWait.Seconds()))))
		if countLines(waiter.sysLines(), "已取得迁移锁") != 0 {
			t.Errorf("后到的进程没有取到迁移锁，日志里却有「已取得迁移锁」：%q", waiter.sysLines())
		}
		assertExecutedNothing(t, waiter.statements(), waiter.sysLines())

		holder.release(t)
		if code := holder.wait(t, 5*time.Minute); code != 0 {
			holder.report()
			t.Fatalf("持锁的进程以退出码 %d 结束，启动错误：%s", code, holder.bootError(t))
		}

		// 启动失败的后到的副本没有改动库：主节点完成迁移之后再启动一次，不执行任何版本。
		storetest.RunAsMaster(t)
		trace := traceStartup(t)
		if err := InitDB(); err != nil {
			t.Fatalf("持锁的进程完成迁移之后再次启动失败: %v", err)
		}
		assertExecutedNothing(t, trace.statements(), trace.sysLines())
		assertTookMigrationLock(t, target.Kind, trace.sysLines())
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, dbstore.DB.Kind(), freshRows(dbschema.TrackMain))
		assertVersionRows(t, dbstore.DB, dbschema.TrackLog, dbstore.DB.Kind(), freshRows(dbschema.TrackLog))
	})
}
