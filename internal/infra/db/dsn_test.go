package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

func TestParseDBTypeFromDSN(t *testing.T) {
	tests := []struct {
		name    string
		dsn     string
		want    string
		wantErr bool
	}{
		{name: "postgres URL", dsn: "postgres://user:pass@127.0.0.1:5432/nookmux", want: DatabaseTypePostgreSQL},
		{name: "postgresql 官方别名", dsn: "postgresql://user:pass@127.0.0.1:5432/nookmux", want: DatabaseTypePostgreSQL},
		{name: "opengauss URL", dsn: "opengauss://user:pass@127.0.0.1:5432/nookmux", want: DatabaseTypeOpenGauss},
		{name: "opengauss URL 口令含特殊字符", dsn: "opengauss://user:p%2B%3A%3Fss@127.0.0.1:5432/nookmux?sslmode=disable", want: DatabaseTypeOpenGauss},
		{name: "mysql URL", dsn: "mysql://user:pass@127.0.0.1:3306/nookmux", want: DatabaseTypeMySQL},
		{name: "dm URL", dsn: "dm://user:pass@127.0.0.1:5236?schema=NOOKMUX", want: DatabaseTypeDM},
		{name: "dm URL 口令含@", dsn: "dm://user:p@ss@127.0.0.1:5236?schema=NOOKMUX", want: DatabaseTypeDM},
		{name: "kingbase URL", dsn: "kingbase://user:pass@127.0.0.1:54321/nookmux", want: DatabaseTypeKingbase},
		{name: "kingbase URL 口令 percent-encode", dsn: "kingbase://user:p%40ss@127.0.0.1:54321/nookmux?sslmode=disable", want: DatabaseTypeKingbase},
		{name: "允许首尾空白", dsn: "  mysql://user:pass@127.0.0.1:3306/nookmux\n", want: DatabaseTypeMySQL},
		{name: "裸 MySQL 驱动 DSN 非法", dsn: "user:pass@tcp(127.0.0.1:3306)/nookmux", wantErr: true},
		{name: "local 前缀非法", dsn: "local", wantErr: true},
		{name: "空串", dsn: "", wantErr: true},
		{name: "纯空白", dsn: "   ", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseDBTypeFromDSN(tt.dsn)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseDBTypeFromDSN(%q) 期望报错，实际返回 %q", tt.dsn, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDBTypeFromDSN(%q) 报错: %v", tt.dsn, err)
			}
			if got != tt.want {
				t.Fatalf("ParseDBTypeFromDSN(%q) = %q, 期望 %q", tt.dsn, got, tt.want)
			}
		})
	}
}

func TestMySQLDsnFromURL(t *testing.T) {
	tests := []struct {
		name    string
		dsnURL  string
		want    string
		wantErr bool
	}{
		{
			name:   "完整形态",
			dsnURL: "mysql://user:password@127.0.0.1:3306/nookmux",
			want:   "user:password@tcp(127.0.0.1:3306)/nookmux",
		},
		{
			name:   "无端口",
			dsnURL: "mysql://user:password@db-host/nookmux",
			want:   "user:password@tcp(db-host)/nookmux",
		},
		{
			name:   "无口令",
			dsnURL: "mysql://user@127.0.0.1:3306/nookmux",
			want:   "user@tcp(127.0.0.1:3306)/nookmux",
		},
		{
			name:   "保留查询参数",
			dsnURL: "mysql://user:password@127.0.0.1:3306/nookmux?charset=utf8mb4&parseTime=true",
			want:   "user:password@tcp(127.0.0.1:3306)/nookmux?charset=utf8mb4&parseTime=true",
		},
		{
			name:   "口令中的冒号 URL 解码",
			dsnURL: "mysql://user:p%3Ass@127.0.0.1:3306/nookmux",
			want:   "user:p:ss@tcp(127.0.0.1:3306)/nookmux",
		},
		{name: "缺少用户名", dsnURL: "mysql://127.0.0.1:3306/nookmux", wantErr: true},
		{name: "缺少主机", dsnURL: "mysql://user:password@/nookmux", wantErr: true},
		{name: "缺少数据库名", dsnURL: "mysql://user:password@127.0.0.1:3306", wantErr: true},
		{name: "数据库名含斜杠", dsnURL: "mysql://user:password@127.0.0.1:3306/a/b", wantErr: true},
		{name: "用户名含@", dsnURL: "mysql://u%40ser:password@127.0.0.1:3306/nookmux", wantErr: true},
		{name: "口令含@", dsnURL: "mysql://user:p%40ss@127.0.0.1:3306/nookmux", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := MySQLDsnFromURL(tt.dsnURL)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("MySQLDsnFromURL(%q) 期望报错，实际返回 %q", tt.dsnURL, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("MySQLDsnFromURL(%q) 报错: %v", tt.dsnURL, err)
			}
			if got != tt.want {
				t.Fatalf("MySQLDsnFromURL(%q) = %q, 期望 %q", tt.dsnURL, got, tt.want)
			}
		})
	}
}

// TestMySQLDsnFromURLDriverRoundTrip 验证转换结果经 NormalizeMySQLDsn 固定连接
// 参数后，可被 go-sql-driver 正确解析回等价的连接配置。
func TestMySQLDsnFromURLDriverRoundTrip(t *testing.T) {
	driverDSN, err := MySQLDsnFromURL("mysql://user:password@127.0.0.1:3306/nookmux?charset=utf8mb4")
	if err != nil {
		t.Fatalf("MySQLDsnFromURL 报错: %v", err)
	}
	driverDSN, err = NormalizeMySQLDsn(driverDSN)
	if err != nil {
		t.Fatalf("NormalizeMySQLDsn 报错: %v", err)
	}
	cfg, err := mysql.ParseDSN(driverDSN)
	if err != nil {
		t.Fatalf("驱动解析转换结果失败: %v", err)
	}
	if cfg.User != "user" || cfg.Passwd != "password" {
		t.Fatalf("驱动解析 userinfo = %q:%q, 期望 user:password", cfg.User, cfg.Passwd)
	}
	if cfg.Addr != "127.0.0.1:3306" {
		t.Fatalf("驱动解析 addr = %q, 期望 127.0.0.1:3306", cfg.Addr)
	}
	if cfg.DBName != "nookmux" {
		t.Fatalf("驱动解析 dbname = %q, 期望 nookmux", cfg.DBName)
	}
	if !strings.Contains(driverDSN, "charset=utf8mb4") {
		t.Fatalf("归一结果 %q 丢失了 charset=utf8mb4", driverDSN)
	}
	if !cfg.ParseTime || !cfg.ClientFoundRows {
		t.Fatalf("驱动解析 parseTime = %v, clientFoundRows = %v, 期望均为 true", cfg.ParseTime, cfg.ClientFoundRows)
	}
}

// TestNormalizeMySQLDsn parseTime 与 clientFoundRows 固定为 true：没有时补上，
// 显式写成 false 时覆盖，用户名、口令、地址、库名与其余参数原样保留。
func TestNormalizeMySQLDsn(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
	}{
		{name: "无参数", dsn: "user@tcp(host)/db"},
		{name: "已有其他参数", dsn: "user@tcp(host)/db?charset=utf8mb4"},
		{name: "两项都已为 true", dsn: "user@tcp(host)/db?parseTime=true&clientFoundRows=true"},
		{name: "两项显式为 false", dsn: "user@tcp(host)/db?parseTime=false&clientFoundRows=false"},
		{name: "口令形似连接参数", dsn: "user:parseTime=false&clientFoundRows=false@tcp(host)/db"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeMySQLDsn(tt.dsn)
			if err != nil {
				t.Fatalf("NormalizeMySQLDsn(%q) 报错: %v", tt.dsn, err)
			}
			parsed, err := mysql.ParseDSN(got)
			if err != nil {
				t.Fatalf("驱动解析归一结果 %q 失败: %v", got, err)
			}
			if !parsed.ParseTime || !parsed.ClientFoundRows {
				t.Errorf("归一结果 %q 的 parseTime = %v, clientFoundRows = %v, 期望均为 true", got, parsed.ParseTime, parsed.ClientFoundRows)
			}

			// 除两项标志之外，归一结果与输入解析出同一份连接配置。
			want, err := mysql.ParseDSN(tt.dsn)
			if err != nil {
				t.Fatalf("驱动解析输入 %q 失败: %v", tt.dsn, err)
			}
			want.ParseTime, want.ClientFoundRows = true, true
			if !reflect.DeepEqual(parsed, want) {
				t.Errorf("归一结果 %q 解析出的连接配置 = %+v, 期望 %+v", got, parsed, want)
			}
		})
	}
}

// TestNormalizeMySQLDsnRejectsInvalidDSN 驱动无法解析的 DSN 原样报错，不产生连接串。
func TestNormalizeMySQLDsnRejectsInvalidDSN(t *testing.T) {
	got, err := NormalizeMySQLDsn("no-slash")
	if err == nil {
		t.Fatalf("NormalizeMySQLDsn 期望报错，实际返回 %q", got)
	}
	if got != "" {
		t.Errorf("报错时返回 %q, 期望空串", got)
	}
}

// TestNormalizeSQLiteDsn 连接参数写在查询串最前面，已有的驱动参数原样保留。
func TestNormalizeSQLiteDsn(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{name: "只有库文件路径", dsn: "one-api.db", want: "one-api.db?_pragma=busy_timeout(30000)&_txlock=immediate"},
		{name: "内存库", dsn: ":memory:", want: ":memory:?_pragma=busy_timeout(30000)&_txlock=immediate"},
		{name: "查询串为空", dsn: "one-api.db?", want: "one-api.db?_pragma=busy_timeout(30000)&_txlock=immediate"},
		{
			name: "已有驱动参数",
			dsn:  "data/one-api.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(1000)",
			want: "data/one-api.db?_pragma=busy_timeout(30000)&_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(1000)",
		},
		{
			name: "file URI",
			dsn:  "file:data/one-api.db?mode=rwc",
			want: "file:data/one-api.db?_pragma=busy_timeout(30000)&_txlock=immediate&mode=rwc",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeSQLiteDsn(tt.dsn)
			if err != nil {
				t.Fatalf("NormalizeSQLiteDsn(%q) 报错: %v", tt.dsn, err)
			}
			if got != tt.want {
				t.Fatalf("NormalizeSQLiteDsn(%q) = %q, 期望 %q", tt.dsn, got, tt.want)
			}
		})
	}
}

// TestNormalizeSQLiteDsnRejectsTimeFormat 查询串带非空的 _time_format 时报错且不产生
// 连接串：驱动读到它就结束参数处理，不再读取 _txlock。
func TestNormalizeSQLiteDsnRejectsTimeFormat(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
	}{
		{name: "只有 _time_format", dsn: "one-api.db?_time_format=sqlite"},
		{name: "与其它驱动参数并存", dsn: "one-api.db?_pragma=journal_mode(WAL)&_txlock=deferred&_time_format=sqlite"},
		{name: "file URI", dsn: "file:data/one-api.db?mode=rwc&_time_format=sqlite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeSQLiteDsn(tt.dsn)
			if err == nil {
				t.Fatalf("NormalizeSQLiteDsn(%q) 期望报错，实际返回 %q", tt.dsn, got)
			}
			if got != "" {
				t.Errorf("报错时返回 %q, 期望空串", got)
			}
		})
	}

	// 取值为空时驱动不进入 _time_format 分支，照常归一。
	got, err := NormalizeSQLiteDsn("one-api.db?_time_format=")
	if err != nil {
		t.Fatalf("NormalizeSQLiteDsn 带空值的 _time_format 报错: %v", err)
	}
	if want := "one-api.db?_pragma=busy_timeout(30000)&_txlock=immediate&_time_format="; got != want {
		t.Errorf("NormalizeSQLiteDsn 带空值的 _time_format = %q, 期望 %q", got, want)
	}
}

// TestNormalizeSQLiteDsnRejectsMalformedQuery 查询串无法解析时原样报错，不产生连接串。
func TestNormalizeSQLiteDsnRejectsMalformedQuery(t *testing.T) {
	got, err := NormalizeSQLiteDsn("one-api.db?_pragma=busy_timeout(%zz)")
	if err == nil {
		t.Fatalf("NormalizeSQLiteDsn 期望报错，实际返回 %q", got)
	}
	if got != "" {
		t.Errorf("报错时返回 %q, 期望空串", got)
	}
}

// TestNormalizeSQLiteDsnTransactionsTakeWriteLockAtBegin 事务在 BEGIN 时就取写锁：一个
// 连接开着事务时，另一个连接的 BEGIN 等到忙等超时后报 database is locked，持锁事务
// 结束后恢复可用。SQLITE_PATH 里写 _txlock=deferred 不改变事务模式，显式配置的
// busy_timeout 则生效（这里压到 200 毫秒，让等待尽快结束）。
func TestNormalizeSQLiteDsnTransactionsTakeWriteLockAtBegin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db") + "?_pragma=busy_timeout(200)&_txlock=deferred"
	dsn, err := NormalizeSQLiteDsn(path)
	if err != nil {
		t.Fatalf("NormalizeSQLiteDsn(%q) 报错: %v", path, err)
	}
	handle, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 %q 失败: %v", path, err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭连接池失败: %v", err)
		}
	})
	holding, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("取持锁连接失败: %v", err)
	}
	defer holding.Close()
	waiting, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("取等待连接失败: %v", err)
	}
	defer waiting.Close()

	holdingTx, err := holding.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启持锁事务失败: %v", err)
	}
	if waitingTx, err := waiting.BeginTx(context.Background(), nil); err == nil {
		_ = waitingTx.Rollback()
		t.Fatal("持锁事务开着时另一个连接的 BEGIN 没有等待，事务没有在 BEGIN 时取写锁")
	}
	if err := holdingTx.Rollback(); err != nil {
		t.Fatalf("回滚持锁事务失败: %v", err)
	}

	waitingTx, err := waiting.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("持锁事务结束后 BEGIN 仍失败: %v", err)
	}
	if err := waitingTx.Rollback(); err != nil {
		t.Fatalf("回滚等待事务失败: %v", err)
	}
}

// TestNormalizeSQLiteDsnDriverParams 用驱动实际建立连接，确认连接参数被驱动识别、
// DSN 里原有的参数仍然有效：每个连接的 busy_timeout 都是 30 秒；显式配置的同名
// pragma 排在默认值之后，得以覆盖默认值；file URI 的 URI 参数夹在默认值之后，
// 内存共享库照常打开。
func TestNormalizeSQLiteDsnDriverParams(t *testing.T) {
	busyTimeouts := func(t *testing.T, dsn string) []int {
		t.Helper()
		normalized, err := NormalizeSQLiteDsn(dsn)
		if err != nil {
			t.Fatalf("NormalizeSQLiteDsn(%q) 报错: %v", dsn, err)
		}
		handle, err := gorm.Open(sqlite.Open(normalized), &gorm.Config{})
		if err != nil {
			t.Fatalf("打开 %q 失败: %v", dsn, err)
		}
		sqlDB, err := handle.DB()
		if err != nil {
			t.Fatalf("取连接池失败: %v", err)
		}
		t.Cleanup(func() {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭连接池失败: %v", err)
			}
		})

		// 同时占住两个连接，读到的才是两条连接各自的取值。
		first, err := sqlDB.Conn(context.Background())
		if err != nil {
			t.Fatalf("取第一个连接失败: %v", err)
		}
		defer first.Close()
		second, err := sqlDB.Conn(context.Background())
		if err != nil {
			t.Fatalf("取第二个连接失败: %v", err)
		}
		defer second.Close()

		var timeouts []int
		for _, conn := range []*sql.Conn{first, second} {
			var timeoutMs int
			if err := conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&timeoutMs); err != nil {
				t.Fatalf("读取 busy_timeout 失败: %v", err)
			}
			timeouts = append(timeouts, timeoutMs)
		}
		return timeouts
	}

	t.Run("默认值", func(t *testing.T) {
		got := busyTimeouts(t, ":memory:")
		if !reflect.DeepEqual(got, []int{30000, 30000}) {
			t.Errorf("两个连接的 PRAGMA busy_timeout = %v, 期望 [30000 30000]", got)
		}
	})
	t.Run("显式配置覆盖默认值", func(t *testing.T) {
		got := busyTimeouts(t, ":memory:?_pragma=busy_timeout(1000)")
		if !reflect.DeepEqual(got, []int{1000, 1000}) {
			t.Errorf("两个连接的 PRAGMA busy_timeout = %v, 期望 [1000 1000]", got)
		}
	})
	t.Run("file URI 的内存共享库", func(t *testing.T) {
		got := busyTimeouts(t, "file:"+t.Name()+"?mode=memory&cache=shared")
		if !reflect.DeepEqual(got, []int{30000, 30000}) {
			t.Errorf("两个连接的 PRAGMA busy_timeout = %v, 期望 [30000 30000]", got)
		}
	})
}

func TestMaskMySQLDsnPassword(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{name: "口令换成占位文本", dsn: "user:secret@tcp(127.0.0.1:3306)/nookmux?parseTime=true", want: "user:***@tcp(127.0.0.1:3306)/nookmux?parseTime=true"},
		{name: "没有口令时原样返回", dsn: "user@tcp(127.0.0.1:3306)/nookmux", want: "user@tcp(127.0.0.1:3306)/nookmux"},
		{name: "无法解析时原样返回", dsn: "not a dsn", want: "not a dsn"},
		{name: "空串原样返回", dsn: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaskMySQLDsnPassword(tt.dsn); got != tt.want {
				t.Fatalf("MaskMySQLDsnPassword(%q) = %q, want %q", tt.dsn, got, tt.want)
			}
		})
	}
}
