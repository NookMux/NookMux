package logtest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// allowedExternalImport 是本包非测试源码唯一允许导入的非标准库包：系统日志的两个 writer 是 gin 的全局变量。
const allowedExternalImport = "github.com/gin-gonic/gin"

// TestImportsStayLeafy 本包的非测试源码只导入标准库与 gin。本包被各层的测试导入，反向依赖
// 其中任何一层都会形成导入环。
func TestImportsStayLeafy(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("取不到本测试的源码路径")
	}
	dir := filepath.Dir(thisFile)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取包目录 %s 失败: %v", dir, err)
	}

	parsed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("解析 %s 的 import 失败: %v", name, err)
			continue
		}
		parsed++
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Errorf("解析 %s 的 import 路径 %s 失败: %v", name, imp.Path.Value, err)
				continue
			}
			if first, _, _ := strings.Cut(path, "/"); !strings.Contains(first, ".") {
				continue
			}
			if path != allowedExternalImport {
				t.Errorf("%s 导入了标准库与 gin 之外的包 %q", name, path)
			}
		}
	}
	if parsed == 0 {
		t.Fatalf("包目录 %s 下没有解析到任何非测试源码", dir)
	}
}
