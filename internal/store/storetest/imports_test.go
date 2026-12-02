package storetest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// allowedImportPrefixes 是允许导入的第三方前缀（以路径段为界）：GORM 核心及其子包。
var allowedImportPrefixes = []string{"gorm.io/gorm"}

// allowedImportPaths 是允许导入的仓库内包，只放行这四个包本身：internal/store/db
// 的子包（db/migrate、db/cleanup 等）不在依赖边界内。
var allowedImportPaths = []string{
	"github.com/NookMux/NookMux/internal/common",
	"github.com/NookMux/NookMux/internal/infra/db",
	"github.com/NookMux/NookMux/internal/store/db",
	"github.com/NookMux/NookMux/internal/store/dialect",
}

// importAllowed 判断一条 import 路径是否在依赖边界内：标准库、GORM 核心、
// internal/common、dbstore、方言包与 internal/infra/db。
func importAllowed(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	if !strings.Contains(first, ".") {
		return true
	}
	for _, prefix := range allowedImportPrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return slices.Contains(allowedImportPaths, path)
}

// TestImportAllowed 固定依赖边界的判定口径，尤其是各条「看似相近但不放行」的路径。
func TestImportAllowed(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"os", true},
		{"path/filepath", true},
		{"testing", true},
		{"gorm.io/gorm", true},
		{"gorm.io/gorm/clause", true},
		{"github.com/NookMux/NookMux/internal/common", true},
		{"github.com/NookMux/NookMux/internal/infra/db", true},
		{"github.com/NookMux/NookMux/internal/store/db", true},
		{"github.com/NookMux/NookMux/internal/store/dialect", true},

		{"gorm.io/driver/mysql", false},
		{"gorm.io/gormx", false},
		{"github.com/glebarez/sqlite", false},
		{"github.com/NookMux/NookMux/internal/infra/redis", false},
		{"github.com/NookMux/NookMux/internal/store/db/migrate", false},
		{"github.com/NookMux/NookMux/internal/store/db/cleanup", false},
		{"github.com/NookMux/NookMux/internal/store/user", false},
		{"github.com/NookMux/NookMux/internal/store/token", false},
		{"github.com/NookMux/NookMux/internal/store/dbx", false},
	}
	for _, tt := range tests {
		if got := importAllowed(tt.path); got != tt.want {
			t.Errorf("importAllowed(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

// TestImportsStayWithinBoundary 解析本包非测试源码的 import，断言都在依赖边界内。
// 本包被各资源包与 dbmigrate 的测试导入，反向依赖它们会形成导入环。
func TestImportsStayWithinBoundary(t *testing.T) {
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
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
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
			if !importAllowed(path) {
				t.Errorf("%s 导入了依赖边界之外的包 %q", name, path)
			}
		}
	}
	if parsed == 0 {
		t.Fatalf("包目录 %s 下没有解析到任何非测试源码", dir)
	}
}
