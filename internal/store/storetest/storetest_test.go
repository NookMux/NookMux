package storetest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// fakeDSNs 是各库的假 DSN，只用于校验环境变量解析：不含账号，也不会用来连接数据库。
var fakeDSNs = map[Kind]string{
	KindMySQL:     "mysql://db.invalid/test",
	KindPostgres:  "postgres://db.invalid/test",
	KindOpenGauss: "opengauss://db.invalid/test",
	KindKingbase:  "kingbase://db.invalid/test",
	KindDameng:    "dm://db.invalid",
}

// unsetEnv 移除环境变量，测试结束时复原。
func unsetEnv(t *testing.T, name string) {
	t.Helper()
	value, set := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatalf("移除环境变量 %s 失败: %v", name, err)
	}
	t.Cleanup(func() {
		var err error
		if set {
			err = os.Setenv(name, value)
		} else {
			err = os.Unsetenv(name)
		}
		if err != nil {
			t.Errorf("复原环境变量 %s 失败: %v", name, err)
		}
	})
}

// resetEnv 清掉 storetest 读取的全部环境变量，使断言不受运行进程自带环境的影响。
func resetEnv(t *testing.T) {
	t.Helper()
	unsetEnv(t, kindEnv)
	unsetEnv(t, dsnEnv)
	for _, kind := range kinds {
		unsetEnv(t, dsnEnvName(kind))
	}
}

// setKind 把进程设定为连接 kind 库。
func setKind(t *testing.T, kind Kind) {
	t.Helper()
	t.Setenv(kindEnv, string(kind))
	t.Setenv(dsnEnv, fakeDSNs[kind])
}

// setPeers 为 set 中的数据库写入假 DSN。
func setPeers(t *testing.T, set ...Kind) {
	t.Helper()
	for _, kind := range set {
		t.Setenv(dsnEnvName(kind), fakeDSNs[kind])
	}
}

// peerKinds 提取返回顺序里的数据库种类。
func peerKinds(peers []Target) []Kind {
	kindsOf := make([]Kind, 0, len(peers))
	for _, peer := range peers {
		kindsOf = append(kindsOf, peer.Kind)
	}
	return kindsOf
}

func TestKindsAreRegistered(t *testing.T) {
	want := []Kind{KindSQLite, KindMySQL, KindPostgres, KindOpenGauss, KindKingbase, KindDameng}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	pgFamily := []Kind{}
	for _, kind := range kinds {
		family, err := kindFamily(kind)
		if err != nil {
			t.Fatalf("kindFamily(%s) 失败: %v", kind, err)
		}
		if kind == KindSQLite {
			if family != dialect.FamilySQLite {
				t.Errorf("%s 的家族 = %s，want %s", kind, family, dialect.FamilySQLite)
			}
			continue
		}
		if family == dialect.FamilySQLite {
			t.Errorf("%s 不应归入 SQLite 家族", kind)
		}
		dbType, err := infradb.ParseDBTypeFromDSN(fakeDSNs[kind])
		if err != nil || dbType != dbstore.KindToDBType(kind) {
			t.Errorf("%s 的假 DSN 识别为 %q（err=%v），种类对应的类型是 %q", kind, dbType, err, dbstore.KindToDBType(kind))
		}
		if family == dialect.FamilyPostgreSQL {
			pgFamily = append(pgFamily, kind)
		}
	}
	if want := []Kind{KindPostgres, KindOpenGauss, KindKingbase}; !slices.Equal(pgFamily, want) {
		t.Errorf("PG 系 = %v, want %v", pgFamily, want)
	}
}

func TestParseKind(t *testing.T) {
	for _, kind := range kinds {
		got, err := parseKind(string(kind))
		if err != nil || got != kind {
			t.Errorf("parseKind(%q) = %q, %v, want %q, nil", kind, got, err, kind)
		}
	}
	for _, raw := range []string{"", "sqlite ", " SQLite", "SQLite", "pg", "postgresql", "dm", "oracle"} {
		if got, err := parseKind(raw); err == nil {
			t.Errorf("parseKind(%q) = %q, nil, want error", raw, got)
		}
	}
}

func TestValidateDSN(t *testing.T) {
	tests := []struct {
		name    string
		kind    Kind
		dsn     string
		wantErr bool
	}{
		{"SQLite 空串", KindSQLite, "", false},
		{"SQLite 仅空白", KindSQLite, "  ", false},
		{"SQLite 带内容", KindSQLite, "/tmp/test.db", true},
		{"MySQL", KindMySQL, "mysql://db.invalid/test", false},
		{"PostgreSQL", KindPostgres, "postgres://db.invalid/test", false},
		{"PostgreSQL 别名前缀", KindPostgres, "postgresql://db.invalid/test", false},
		{"openGauss", KindOpenGauss, "opengauss://db.invalid/test", false},
		{"金仓", KindKingbase, "kingbase://db.invalid/test", false},
		{"达梦", KindDameng, "dm://db.invalid", false},
		{"DSN 缺失", KindMySQL, "", true},
		{"DSN 仅空白", KindMySQL, "  ", true},
		{"DSN 与种类不符", KindMySQL, "postgres://db.invalid/test", true},
		{"PG 系之间前缀不符", KindOpenGauss, "postgres://db.invalid/test", true},
		{"前缀未知", KindDameng, "oracle://db.invalid", true},
		{"非 URL 形式", KindMySQL, "user@tcp(db.invalid)/test", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDSN(tt.kind, "NOOKMUX_TEST_DSN", tt.dsn)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateDSN(%s, %q) err = %v, wantErr %v", tt.kind, tt.dsn, err, tt.wantErr)
			}
		})
	}
}

func TestValidateDSNDoesNotEchoDSN(t *testing.T) {
	const marker = "not-a-real-secret"
	for _, tt := range []struct {
		kind Kind
		dsn  string
	}{
		{KindMySQL, "postgres://user:" + marker + "@db.invalid/test"},
		{KindDameng, "oracle://user:" + marker + "@db.invalid"},
		{KindSQLite, "/tmp/" + marker + ".db"},
	} {
		err := validateDSN(tt.kind, "NOOKMUX_TEST_DSN", tt.dsn)
		if err == nil {
			t.Fatalf("validateDSN(%s, …) 应报错", tt.kind)
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("validateDSN(%s) 的报错回显了 DSN: %v", tt.kind, err)
		}
	}
}

func TestCurrentFromEnv(t *testing.T) {
	resetEnv(t)

	if _, found, err := currentFromEnv(); found || err != nil {
		t.Fatalf("未设置 NOOKMUX_TEST_KIND 时 found/err = %v/%v, want false/nil", found, err)
	}

	t.Setenv(kindEnv, "oracle")
	if _, _, err := currentFromEnv(); err == nil || !strings.Contains(err.Error(), "oracle") {
		t.Fatalf("种类未知时应报错并点名取值，err = %v", err)
	}

	t.Setenv(kindEnv, string(KindMySQL))
	if _, _, err := currentFromEnv(); err == nil || !strings.Contains(err.Error(), dsnEnv) {
		t.Fatalf("DSN 缺失时应报错并点名环境变量，err = %v", err)
	}

	t.Setenv(dsnEnv, fakeDSNs[KindMySQL])
	target, found, err := currentFromEnv()
	if !found || err != nil || target != (Target{Kind: KindMySQL, DSN: fakeDSNs[KindMySQL]}) {
		t.Fatalf("currentFromEnv() = %+v, %v, %v", target, found, err)
	}
}

func TestCurrentUsesPerTestSQLiteFile(t *testing.T) {
	resetEnv(t)
	t.Setenv(kindEnv, string(KindSQLite))
	previous := infradb.SQLitePath
	t.Cleanup(func() { infradb.SQLitePath = previous })

	target := Current(t)
	if target.Kind != KindSQLite {
		t.Fatalf("Current().Kind = %s, want sqlite", target.Kind)
	}
	if !strings.HasSuffix(target.DSN, "/test.db"+sqliteQuery(previous)) {
		t.Errorf("SQLite DSN = %q，应以 /test.db 加生产默认值的查询参数 %q 结尾", target.DSN, sqliteQuery(previous))
	}
	if filepath.Dir(target.DSN) == filepath.Dir(previous) {
		t.Errorf("SQLite DSN = %q，库文件应在本测试的临时目录下", target.DSN)
	}
	if _, err := os.Stat(strings.TrimSuffix(target.DSN, sqliteQuery(previous))); err == nil {
		t.Errorf("库文件 %q 不应在连接之前就存在", target.DSN)
	}

	target.Apply(t, "SQL_DSN")
	if os.Getenv("SQL_DSN") != "" || infradb.SQLitePath != target.DSN {
		t.Errorf("Apply 之后 SQL_DSN = %q，infradb.SQLitePath = %q，want 空串与 %q", os.Getenv("SQL_DSN"), infradb.SQLitePath, target.DSN)
	}
}

func TestTargetApply(t *testing.T) {
	const envName = "STORETEST_TARGET_DSN"
	t.Setenv(envName, "sentinel")
	previous := infradb.SQLitePath

	t.Run("服务型数据库写入 DSN", func(t *testing.T) {
		Target{Kind: KindKingbase, DSN: fakeDSNs[KindKingbase]}.Apply(t, envName)
		if got := os.Getenv(envName); got != fakeDSNs[KindKingbase] {
			t.Errorf("%s = %q, want %q", envName, got, fakeDSNs[KindKingbase])
		}
		if infradb.SQLitePath != previous {
			t.Errorf("非 SQLite 目标不应改动 infradb.SQLitePath")
		}
	})
	if got := os.Getenv(envName); got != "sentinel" {
		t.Errorf("子测试结束后 %s = %q, want 复原为 sentinel", envName, got)
	}

	t.Run("SQLite 写入空串并切换库文件", func(t *testing.T) {
		target := Target{Kind: KindSQLite, DSN: filepath.Join(t.TempDir(), "test.db")}
		target.Apply(t, envName)
		if os.Getenv(envName) != "" || infradb.SQLitePath != target.DSN {
			t.Errorf("Apply 之后 %s = %q，infradb.SQLitePath = %q，want 空串与 %q", envName, os.Getenv(envName), infradb.SQLitePath, target.DSN)
		}
	})
	if infradb.SQLitePath != previous {
		t.Errorf("子测试结束后 infradb.SQLitePath = %q, want 复原为 %q", infradb.SQLitePath, previous)
	}
}

func TestPeers(t *testing.T) {
	tests := []struct {
		name    string
		current Kind
		set     []Kind
		empty   Kind // 已导出但取值为空串的库
		want    []Kind
	}{
		{
			name:    "当前库是 MySQL",
			current: KindMySQL,
			set:     []Kind{KindMySQL, KindPostgres, KindOpenGauss, KindKingbase, KindDameng},
			want:    []Kind{KindPostgres, KindOpenGauss, KindKingbase, KindDameng},
		},
		{
			name:    "当前库在固定顺序末尾",
			current: KindDameng,
			set:     []Kind{KindDameng, KindPostgres, KindMySQL},
			want:    []Kind{KindMySQL, KindPostgres},
		},
		{
			name:    "空串视为未设置",
			current: KindPostgres,
			set:     []Kind{KindKingbase, KindMySQL},
			empty:   KindDameng,
			want:    []Kind{KindMySQL, KindKingbase},
		},
		{
			name:    "没有任何其它库",
			current: KindMySQL,
			set:     []Kind{KindMySQL},
			want:    nil,
		},
		{
			name:    "当前库是 SQLite 时服务型数据库全部可选",
			current: KindSQLite,
			set:     []Kind{KindMySQL, KindPostgres, KindOpenGauss, KindKingbase, KindDameng},
			want:    []Kind{KindMySQL, KindPostgres, KindOpenGauss, KindKingbase, KindDameng},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetEnv(t)
			t.Setenv(kindEnv, string(tt.current))
			t.Setenv(dsnEnv, fakeDSNs[tt.current])
			setPeers(t, tt.set...)
			if tt.empty != "" {
				t.Setenv(dsnEnvName(tt.empty), "")
			}

			peers := Peers(t)
			if got := peerKinds(peers); !slices.Equal(got, tt.want) {
				t.Fatalf("Peers() = %v, want %v", got, tt.want)
			}
			for _, peer := range peers {
				if peer.DSN != fakeDSNs[peer.Kind] {
					t.Errorf("Peers() 里 %s 的 DSN = %q, want %q", peer.Kind, peer.DSN, fakeDSNs[peer.Kind])
				}
			}
		})
	}
}

func TestPeersRejectMismatchedDSN(t *testing.T) {
	resetEnv(t)
	t.Setenv(kindEnv, string(KindMySQL))
	t.Setenv(dsnEnv, fakeDSNs[KindMySQL])
	t.Setenv(dsnEnvName(KindPostgres), fakeDSNs[KindKingbase])

	peers, err := peersFromEnv(KindMySQL)
	if err == nil || !strings.Contains(err.Error(), dsnEnvName(KindPostgres)) {
		t.Fatalf("其它库的 DSN 与种类不符时应报错并点名环境变量，err = %v", err)
	}
	if peers != nil {
		t.Errorf("报错时不应返回部分结果，得到 %v", peers)
	}
}

func TestPickLogPeer(t *testing.T) {
	tests := []struct {
		name    string
		current Kind
		set     []Kind
		want    Kind
		wantOK  bool
	}{
		{"PG 系配 MySQL", KindPostgres, []Kind{KindMySQL}, KindMySQL, true},
		{"openGauss 配 MySQL", KindOpenGauss, []Kind{KindMySQL, KindKingbase}, KindMySQL, true},
		{"金仓配 MySQL", KindKingbase, []Kind{KindMySQL, KindPostgres}, KindMySQL, true},
		{"PG 系没有 MySQL 可配", KindPostgres, []Kind{KindOpenGauss, KindKingbase}, "", false},
		{"MySQL 配 PG 系里固定顺序最前的库", KindMySQL, []Kind{KindKingbase, KindPostgres, KindOpenGauss}, KindPostgres, true},
		{"MySQL 只有金仓可用", KindMySQL, []Kind{KindKingbase}, KindKingbase, true},
		{"MySQL 没有其它库可用", KindMySQL, nil, "", false},
		{"SQLite 优先配 MySQL", KindSQLite, []Kind{KindPostgres, KindMySQL}, KindMySQL, true},
		{"SQLite 没有 MySQL 时配 PG 系", KindSQLite, []Kind{KindKingbase, KindOpenGauss}, KindOpenGauss, true},
		{"达梦优先配 MySQL", KindDameng, []Kind{KindPostgres, KindMySQL}, KindMySQL, true},
		{"达梦没有 MySQL 时配 PG 系", KindDameng, []Kind{KindPostgres}, KindPostgres, true},
		{"只有当前库自己", KindDameng, []Kind{KindDameng}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetEnv(t)
			setKind(t, tt.current)
			setPeers(t, tt.set...)

			peer, ok := PickLogPeer(t)
			if ok != tt.wantOK || peer.Kind != tt.want {
				t.Fatalf("PickLogPeer() = %+v, %v, want %s, %v", peer, ok, tt.want, tt.wantOK)
			}
			if ok && peer.DSN != fakeDSNs[peer.Kind] {
				t.Errorf("PickLogPeer() 的 DSN = %q, want %q", peer.DSN, fakeDSNs[peer.Kind])
			}
		})
	}
}
