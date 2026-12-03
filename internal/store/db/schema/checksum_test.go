package dbschema

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// TestOfficialScriptsMatchManifest 比对脚本目录 sql 里的全部脚本与它的校验和清单 checksums.txt。
func TestOfficialScriptsMatchManifest(t *testing.T) {
	if err := VerifyChecksumManifest(os.DirFS("sql"), officialManifest(t)); err != nil {
		t.Fatal(err)
	}
}

// officialManifest 读取脚本目录 sql 里的校验和清单。
func officialManifest(t *testing.T) []byte {
	t.Helper()
	manifest, err := os.ReadFile("sql/checksums.txt")
	if err != nil {
		t.Fatalf("读取校验和清单失败: %v", err)
	}
	return manifest
}

// TestSampleScriptsMatchManifest 核对测试数据目录里的示例脚本与它的校验和清单一致。
func TestSampleScriptsMatchManifest(t *testing.T) {
	manifest, err := os.ReadFile("testdata/scripts/checksums.txt")
	if err != nil {
		t.Fatalf("读取示例脚本的校验和清单失败: %v", err)
	}
	if err := VerifyChecksumManifest(os.DirFS("testdata/scripts"), manifest); err != nil {
		t.Fatal(err)
	}
}

// TestVerifyChecksumManifest 是校验和清单比对的正反样例：清单的格式、脚本没有登记、脚本被改写、清单里
// 登记的脚本不存在。
func TestVerifyChecksumManifest(t *testing.T) {
	const path = "sqlite/main/0001_init.sql"
	body := script("true", "CREATE TABLE t (a int)")
	changed := script("true", "CREATE TABLE t (a int, b int)")
	sum := checksumOf([]byte(body))
	line := sum + "  " + path + "\n"
	cases := []struct {
		name     string
		scripts  map[string]string
		manifest string
		want     string
	}{
		{"一致", map[string]string{path: body}, line, ""},
		{"清单带说明、空行与 CRLF 换行", map[string]string{path: body}, "# 校验和清单\n\n" + strings.ReplaceAll(line, "\n", "\r\n"), ""},
		{"两个脚本各自登记", map[string]string{path: body, "mysql/log/0001_init.sql": changed}, line + checksumOf([]byte(changed)) + "  mysql/log/0001_init.sql\n", ""},
		{"脚本没有登记", map[string]string{path: body}, "# 只有说明\n", "脚本 " + path + " 没有登记在校验和清单里"},
		{"脚本被改写", map[string]string{path: changed}, line, "与清单不一致"},
		{"清单里登记的脚本不存在", map[string]string{path: body}, line + strings.Repeat("1", 64) + "  mysql/main/0001_init.sql\n", "登记的脚本 mysql/main/0001_init.sql 不存在"},
		{"同一个脚本登记两次", map[string]string{path: body}, line + line, "登记了两次"},
		{"校验和不是 64 位十六进制", map[string]string{path: body}, "abc  " + path + "\n", "无法识别"},
		{"一行里只有一个字段", map[string]string{path: body}, sum + "\n", "无法识别"},
		{"清单里登记的路径不合法", map[string]string{path: body}, line + sum + "  mysql/init.sql\n", "脚本路径 mysql/init.sql 不符合"},
		{"多个问题逐条列出", map[string]string{"mysql/main/0001_init.sql": changed}, line, "没有登记在校验和清单里"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for p, content := range c.scripts {
				files[p] = &fstest.MapFile{Data: []byte(content)}
			}
			err := VerifyChecksumManifest(files, []byte(c.manifest))
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("清单被拒绝：%v", err)
			case c.want != "" && err == nil:
				t.Fatalf("清单被接受，期望报错 %q", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("报错 %q, want 含 %q", err, c.want)
			}
		})
	}
}

// TestVerifyChecksumManifestListsEveryProblem 核对清单比对把全部问题逐条列出。
func TestVerifyChecksumManifestListsEveryProblem(t *testing.T) {
	files := fstest.MapFS{
		"sqlite/main/0001_init.sql": &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE t (a int)"))},
		"mysql/main/0001_init.sql":  &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE u (a int)"))},
	}
	manifest := strings.Repeat("0", 64) + "  sqlite/main/0001_init.sql\n" + strings.Repeat("1", 64) + "  dameng/log/0001_init.sql\n"
	err := VerifyChecksumManifest(files, []byte(manifest))
	if err == nil {
		t.Fatalf("清单被接受")
	}
	for _, want := range []string{"sqlite/main/0001_init.sql 的 SHA-256 与清单不一致", "脚本 mysql/main/0001_init.sql 没有登记在校验和清单里", "登记的脚本 dameng/log/0001_init.sql 不存在"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("报错 %q 里没有 %q", err, want)
		}
	}
}
