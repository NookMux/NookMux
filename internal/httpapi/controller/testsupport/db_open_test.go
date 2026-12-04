package testsupport

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// assertFreshInstall 断言 handle 所连的测试库由全新安装建出：两条轨道的版本行与程序里的版本逐个对应（版本号与
// 名称相同），没有基线行；tables 里的表都在。
func assertFreshInstall(t *testing.T, handle *dbstore.Handle, tables ...string) {
	t.Helper()

	scripts, err := fs.Sub(dbschema.ScriptFS, "sql")
	if err != nil {
		t.Fatalf("取出内嵌的脚本目录失败: %v", err)
	}
	plan, err := dbschema.NewPlan(scripts, dbmigrate.GoVersions())
	if err != nil {
		t.Fatalf("构造迁移计划失败: %v", err)
	}
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		applied, exists, err := dbschema.ReadApplied(context.Background(), handle, track)
		if err != nil {
			t.Fatalf("读取 %s 轨道的版本行失败: %v", track, err)
		}
		if !exists {
			t.Fatalf("测试库里没有版本表，%s 轨道没有版本行", track)
		}
		var want []string
		for _, v := range plan.Versions(dialect.SQLite, track) {
			want = append(want, v.Name)
		}
		var got []string
		for _, row := range applied {
			got = append(got, row.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s 轨道的版本行是 %v，want 全新安装之后与程序里的版本相同 %v", track, got, want)
		}
	}
	for _, table := range tables {
		if !handle.Migrator().HasTable(table) {
			t.Errorf("测试库里没有表 %s", table)
		}
	}
}

// TestOpenTestDBIsFreshInstall OpenTestDB 的测试库由全新安装建出：主库与日志库句柄是同一个 SQLite 句柄，两条
// 轨道的版本行与程序里的版本相同、没有基线行，主库轨道建出的表都在，不只是个别几张。
func TestOpenTestDBIsFreshInstall(t *testing.T) {
	OpenTestDB(t)

	if dbstore.DB == nil || dbstore.DB != dbstore.LOG_DB || dbstore.DB.Kind() != dialect.SQLite {
		t.Fatalf("OpenTestDB 之后主库与日志库句柄应是同一个 SQLite 句柄，得到主库 %p、日志库 %p", dbstore.DB, dbstore.LOG_DB)
	}
	assertFreshInstall(t, dbstore.DB,
		"channels", "users", "tokens", "abilities", "options", "logs", "quota_data", "login_encryption_keys", "voices", "perf_metrics")
}

// TestSetupSecureVerificationTestDBIsFreshInstall SetupSecureVerificationTestDB 的内存库同样由全新安装建出：执行器的
// 写事务在内存共享缓存库上照常提交，两条轨道的版本行与程序里的版本相同、没有基线行，用例用到的表都在。
func TestSetupSecureVerificationTestDBIsFreshInstall(t *testing.T) {
	SetupSecureVerificationTestDB(t)

	if dbstore.DB == nil || dbstore.DB != dbstore.LOG_DB || dbstore.DB.Kind() != dialect.SQLite {
		t.Fatalf("SetupSecureVerificationTestDB 之后主库与日志库句柄应是同一个 SQLite 句柄，得到主库 %p、日志库 %p", dbstore.DB, dbstore.LOG_DB)
	}
	assertFreshInstall(t, dbstore.DB, "users", "passkey_credentials", "two_fas", "two_fa_backup_codes", "logs")
}
