// Package logtest 为断言系统日志的内容与级别提供测试辅助，仅供 _test.go 文件导入。
//
// common.SysLog 与 common.SysError 分别写 gin.DefaultWriter 与 gin.DefaultErrorWriter，本包在
// 测试期间替换这两个 writer 来截取输出，自身不导入 common。本包的非测试源码只依赖标准库
// 与 gin：存储层、基础设施层、领域层、中继层与 HTTP 边界层的包内测试都要导入它，反向依赖
// 其中任何一层都会形成导入环。
package logtest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// CaptureSysWriters 把 common.SysLog 与 common.SysError 的输出分别接到返回的两个缓冲区，测试结束后复原。
func CaptureSysWriters(t testing.TB) (regular *bytes.Buffer, failures *bytes.Buffer) {
	t.Helper()

	previousWriter, previousErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	regular, failures = &bytes.Buffer{}, &bytes.Buffer{}
	gin.DefaultWriter, gin.DefaultErrorWriter = regular, failures
	t.Cleanup(func() { gin.DefaultWriter, gin.DefaultErrorWriter = previousWriter, previousErrorWriter })
	return regular, failures
}

// AssertFailureLoggedAsError 断言一条失败原因只记在系统错误日志里：系统错误日志里有一行同时含 wants 里的每一段，
// 普通日志里没有含 wants 里第一段的行。
func AssertFailureLoggedAsError(t testing.TB, regular, failures *bytes.Buffer, wants ...string) {
	t.Helper()

	if !hasLineWithAll(failures.String(), wants) {
		t.Errorf("失败原因应记入系统错误日志，want 有一行同时含 %q，得到: %q", wants, failures.String())
	}
	if len(wants) > 0 && strings.Contains(regular.String(), wants[0]) {
		t.Errorf("失败原因不应记在普通日志里，普通日志: %q", regular.String())
	}
}

// AssertKeptOnRegularLog 断言一条说明只记在普通日志里：普通日志里有一行同时含 wants 里的每一段，
// 系统错误日志里没有含 wants 里第一段的行。
func AssertKeptOnRegularLog(t testing.TB, regular, failures *bytes.Buffer, wants ...string) {
	t.Helper()

	if !hasLineWithAll(regular.String(), wants) {
		t.Errorf("说明应记在普通日志里，want 有一行同时含 %q，得到: %q", wants, regular.String())
	}
	if len(wants) > 0 && strings.Contains(failures.String(), wants[0]) {
		t.Errorf("说明不应记在系统错误日志里，系统错误日志: %q", failures.String())
	}
}

// AssertSysErrorContains 断言系统错误日志 logs 里含有 contain。
func AssertSysErrorContains(t testing.TB, logs *bytes.Buffer, contain string) {
	t.Helper()

	if !strings.Contains(logs.String(), contain) {
		t.Errorf("没有留下含 %q 的系统错误日志，日志：%s", contain, logs.String())
	}
}

// hasLineWithAll 报告 logs 里是否有一行同时含 wants 里的每一段。
func hasLineWithAll(logs string, wants []string) bool {
	for _, line := range strings.Split(logs, "\n") {
		matched := true
		for _, want := range wants {
			matched = matched && strings.Contains(line, want)
		}
		if matched {
			return true
		}
	}
	return false
}
