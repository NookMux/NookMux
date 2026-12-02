package dbstore

import (
	"path/filepath"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
)

// TestChooseDBRejectsUnknownDSNPrefix 验证非法前缀的 DSN 在建立连接前
// 即返回错误，不再兜底按 MySQL 处理。
func TestChooseDBRejectsUnknownDSNPrefix(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
	}{
		{name: "裸 MySQL 驱动 DSN", dsn: "user:password@tcp(127.0.0.1:3306)/nookmux"},
		{name: "local 前缀", dsn: "localhost"},
		{name: "MySQL URL 缺数据库名", dsn: "mysql://user:password@127.0.0.1:3306"},
		{name: "MySQL URL 口令含@", dsn: "mysql://user:p%40ss@127.0.0.1:3306/nookmux"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SQL_DSN", tt.dsn)
			_, err := ChooseDB("SQL_DSN", false)
			if err == nil {
				t.Fatalf("ChooseDB(SQL_DSN=%q) 期望报错，实际成功", tt.dsn)
			}
		})
	}
}

// TestChooseDBKeepsFlagsWhenMySQLDSNIsInvalid MySQL 的 DSN 形态不合法时 ChooseDB 返回错误，数据库类型
// 标记保持调用前的取值：DSN 的转换在设置类型标记之前完成。主库与日志库各核对一遍。
func TestChooseDBKeepsFlagsWhenMySQLDSNIsInvalid(t *testing.T) {
	// mysql:// 串没有数据库名。
	const invalid = "mysql://user:password@127.0.0.1:3306"
	setDBTypeState(t, flagsPostgres, infradb.DatabaseTypePostgreSQL)
	t.Setenv("SQL_DSN", invalid)
	t.Setenv("LOG_SQL_DSN", invalid)

	if _, err := ChooseDB("SQL_DSN", false); err == nil {
		t.Fatal("主库的 DSN 形态不合法时 ChooseDB 没有报错")
	}
	if infradb.UsingMySQL || !infradb.UsingPostgreSQL {
		t.Errorf("主库 DSN 转换失败之后 UsingMySQL = %v、UsingPostgreSQL = %v, want false、true", infradb.UsingMySQL, infradb.UsingPostgreSQL)
	}
	if _, err := ChooseDB("LOG_SQL_DSN", true); err == nil {
		t.Fatal("日志库的 DSN 形态不合法时 ChooseDB 没有报错")
	}
	if infradb.LogSqlType != infradb.DatabaseTypePostgreSQL {
		t.Errorf("日志库 DSN 转换失败之后 LogSqlType = %q, want 保持 %q", infradb.LogSqlType, infradb.DatabaseTypePostgreSQL)
	}
}

// TestChooseDBRejectsMySQLURLParseFailure 验证 mysql:// 前缀但结构非法的
// DSN 报错信息可定位问题。
func TestChooseDBRejectsMySQLURLParseFailure(t *testing.T) {
	t.Setenv("SQL_DSN", "mysql://user:password@127.0.0.1:3306")
	_, err := ChooseDB("SQL_DSN", false)
	if err == nil {
		t.Fatal("ChooseDB 期望报错，实际成功")
	}
	if !strings.Contains(err.Error(), "数据库名") {
		t.Fatalf("错误信息未指出缺失数据库名: %v", err)
	}
}

// TestChooseDBSQLiteAppliesConnectionParams 主库为 SQLite 时，ChooseDB 打开的连接带有
// 连接参数：SQLITE_PATH 没有参数时忙等超时是 30 秒，已有的驱动参数原样保留，显式
// 配置的 busy_timeout 生效。
func TestChooseDBSQLiteAppliesConnectionParams(t *testing.T) {
	tests := []struct {
		name          string
		query         string
		wantTimeoutMs int
		wantJournal   string
	}{
		{name: "没有参数", query: "", wantTimeoutMs: 30000, wantJournal: "delete"},
		{name: "已有参数", query: "?_pragma=journal_mode(WAL)", wantTimeoutMs: 30000, wantJournal: "wal"},
		{name: "显式配置忙等超时", query: "?_pragma=busy_timeout(1000)", wantTimeoutMs: 1000, wantJournal: "delete"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SQL_DSN", "")
			t.Setenv("LOG_SQL_DSN", "")
			previousPath, previousFlag := infradb.SQLitePath, infradb.UsingSQLite
			infradb.SQLitePath = filepath.Join(t.TempDir(), "test.db") + tt.query
			infradb.UsingSQLite = false
			t.Cleanup(func() { infradb.SQLitePath, infradb.UsingSQLite = previousPath, previousFlag })

			handle, err := ChooseDB("SQL_DSN", false)
			if err != nil {
				t.Fatalf("ChooseDB 打开 SQLite 主库失败: %v", err)
			}
			if !infradb.UsingSQLite {
				t.Error("ChooseDB 打开 SQLite 主库后没有置位 UsingSQLite")
			}
			sqlDB, err := handle.SQLDB()
			if err != nil {
				t.Fatalf("取连接池失败: %v", err)
			}
			t.Cleanup(func() {
				if err := sqlDB.Close(); err != nil {
					t.Errorf("关闭连接池失败: %v", err)
				}
			})

			var timeoutMs int
			if err := handle.Raw("PRAGMA busy_timeout").Scan(&timeoutMs).Error; err != nil {
				t.Fatalf("读取 busy_timeout 失败: %v", err)
			}
			if timeoutMs != tt.wantTimeoutMs {
				t.Errorf("PRAGMA busy_timeout = %d, want %d", timeoutMs, tt.wantTimeoutMs)
			}
			var journal string
			if err := handle.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil {
				t.Fatalf("读取 journal_mode 失败: %v", err)
			}
			if journal != tt.wantJournal {
				t.Errorf("PRAGMA journal_mode = %q, want %q", journal, tt.wantJournal)
			}
		})
	}
}

// TestChooseDBSQLiteRejectsTimeFormat SQLITE_PATH 带 _time_format 时打开主库失败：
// 驱动读到它就不再读取 _txlock，事务无法在 BEGIN 时取写锁，错误原样返回给启动流程。
func TestChooseDBSQLiteRejectsTimeFormat(t *testing.T) {
	t.Setenv("SQL_DSN", "")
	t.Setenv("LOG_SQL_DSN", "")
	previousPath, previousFlag := infradb.SQLitePath, infradb.UsingSQLite
	infradb.SQLitePath = filepath.Join(t.TempDir(), "test.db") + "?_time_format=sqlite"
	infradb.UsingSQLite = false
	t.Cleanup(func() { infradb.SQLitePath, infradb.UsingSQLite = previousPath, previousFlag })

	handle, err := ChooseDB("SQL_DSN", false)
	if err == nil {
		if sqlDB, dbErr := handle.SQLDB(); dbErr == nil {
			_ = sqlDB.Close()
		}
		t.Fatal("ChooseDB 打开带 _time_format 的 SQLite 主库没有报错")
	}
	if !strings.Contains(err.Error(), "_time_format") {
		t.Errorf("错误信息未指出 _time_format: %v", err)
	}
}
