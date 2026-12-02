package dbmigrate

import (
	"slices"
	"strings"
	"testing"
)

// 一份自检用的日志文本：两条慢查询（语句跨三行；语句内部带空行）、一条普通查询后面紧跟系统日志、
// 一条建表语句后面隔着空行跟一条系统日志、末尾是一条不带尾随空行的写入语句。
const traceLog = "2026/12/02 18:27:01 /repo/internal/store/db/init.go:100 SLOW SQL >= 200ms\n" +
	"[1726.084ms] [rows:-] SELECT tc.constraint_name FROM information_schema.table_constraints tc\n" +
	"JOIN information_schema.constraint_column_usage ccu ON tc.constraint_name = ccu.constraint_name\n" +
	"WHERE tc.constraint_type = 'UNIQUE'\n" +
	"\n" +
	"2026/12/02 18:27:01 /repo/internal/store/db/init.go:104 SLOW SQL >= 200ms\n" +
	"[1512.010ms] [rows:2] ALTER TABLE \"t\"\n" +
	"\n" +
	"ADD COLUMN c int\n" +
	"\n" +
	"\n" +
	"2026/12/02 18:27:01 /repo/internal/store/db/init.go:120\n" +
	"[1.2ms] [rows:1] SELECT 1\n" +
	"[SYS] 2026/12/02 18:27:01 | database migration started \n" +
	"2026/12/02 18:27:03 /repo/internal/store/db/migrate/init.go:217\n" +
	"[223.028ms] [rows:0] CREATE TABLE \"channels\" (\"id\" bigserial,\"type\" bigint DEFAULT 0)\n" +
	"\n" +
	"[SYS] 2026/12/02 18:27:09 | chat playground cleanup: scanned 0 users, updated 0 users.setting in 74ms \n" +
	"2026/12/02 18:27:03 /repo/internal/store/db/migrate/init.go:220\n" +
	"[1.5ms] [rows:1] INSERT INTO \"t\" (\"a\") VALUES (1) RETURNING \"id\"\n"

func TestTraceStatementsReadsWholeStatements(t *testing.T) {
	want := []string{
		"SELECT tc.constraint_name FROM information_schema.table_constraints tc JOIN information_schema.constraint_column_usage ccu ON tc.constraint_name = ccu.constraint_name WHERE tc.constraint_type = 'UNIQUE'",
		"ALTER TABLE \"t\" ADD COLUMN c int",
		"SELECT 1",
		"CREATE TABLE \"channels\" (\"id\" bigserial,\"type\" bigint DEFAULT 0)",
		"INSERT INTO \"t\" (\"a\") VALUES (1) RETURNING \"id\"",
	}
	got := traceStatements(traceLog)
	if !slices.Equal(got, want) {
		t.Fatalf("解析出的语句与预期不一致\n得到:\n%s\n预期:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	ddl := ddlStatements(t, got)
	if want := []string{"ALTER TABLE \"t\" ADD COLUMN c int", "CREATE TABLE \"channels\" (\"id\" bigserial,\"type\" bigint DEFAULT 0)"}; !slices.Equal(ddl, want) {
		t.Fatalf("取出的 DDL 与预期不一致:\n%s", strings.Join(ddl, "\n"))
	}
}

// 语句另起一行时，耗时行的末尾是空的，语句从下一行开始。
func TestTraceStatementsReadsStatementOnNextLine(t *testing.T) {
	const log = "2026/12/02 18:27:03 /repo/internal/store/db/migrate/init.go:217\n" +
		"[223.028ms] [rows:0] \n" +
		"DROP INDEX IF EXISTS \"uni_models_model_name\"\n"
	ddl := ddlStatements(t, traceStatements(log))
	if want := []string{"DROP INDEX IF EXISTS \"uni_models_model_name\""}; !slices.Equal(ddl, want) {
		t.Fatalf("取出的 DDL 与预期不一致: %q", ddl)
	}
}
