package dbstore_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"
)

// assertHandleSpeaksDialect 断言句柄带着 kind 的方言：种类与家族都来自方言包，TimeBucket 按它的规则
// 引用列。
func assertHandleSpeaksDialect(t *testing.T, label string, handle *dbstore.Handle, kind dialect.Kind) {
	t.Helper()
	want, err := dialect.For(kind)
	if err != nil {
		t.Fatalf("取 %s 的方言失败: %v", kind, err)
	}
	if handle == nil {
		t.Fatalf("%s句柄未打开", label)
	}
	if handle.Kind() != want.Kind() || handle.Dialect.Family() != want.Family() {
		t.Errorf("%s句柄的方言 = %s（%s 家族）, want %s（%s 家族）", label, handle.Kind(), handle.Dialect.Family(), want.Kind(), want.Family())
	}
	column := clause.Column{Name: "created_at"}
	if got, expected := handle.TimeBucket(column, 3600, 0).Name, want.Quote("created_at")+" - (("+want.Quote("created_at")+" + 0) % 3600)"; got != expected {
		t.Errorf("%s句柄的 TimeBucket = %s, want %s", label, got, expected)
	}
}

// TestLiveInitDBHandlesCarryDialect 生产启动路径打开的句柄带着方言：InitDB 之后主库句柄的种类与
// NOOKMUX_TEST_KIND 一致；LOG_SQL_DSN 为空时 InitLogDB 让日志库句柄就是主库句柄。
func TestLiveInitDBHandlesCarryDialect(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	assertHandleSpeaksDialect(t, "InitDB 之后的主库", dbstore.DB, target.Kind)
	if got := dbstore.MainKind(); got != target.Kind {
		t.Errorf("InitDB 之后 MainKind() = %s, want %s", got, target.Kind)
	}

	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	if dbstore.LOG_DB != dbstore.DB {
		t.Fatalf("LOG_SQL_DSN 为空时日志库句柄 %p 应就是主库句柄 %p", dbstore.LOG_DB, dbstore.DB)
	}
	assertHandleSpeaksDialect(t, "InitLogDB 之后的日志库", dbstore.LOG_DB, target.Kind)

	// 两个句柄都连着可用的库。
	var users, logs int64
	if err := dbstore.DB.Model(&userstore.User{}).Count(&users).Error; err != nil {
		t.Fatalf("主库查询失败: %v", err)
	}
	if err := dbstore.LOG_DB.Model(&logstore.Log{}).Count(&logs).Error; err != nil {
		t.Fatalf("日志库查询失败: %v", err)
	}
}

// TestLiveInitLogDBHandleCarriesLogDialect 日志库独立于主库时，两个句柄各带自己的方言：主库句柄的种类
// 是 NOOKMUX_TEST_KIND，日志库句柄的种类是 LOG_SQL_DSN 所指的库。
func TestLiveInitLogDBHandleCarriesLogDialect(t *testing.T) {
	main := storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")

	// 让日志库从空库开始，与迁移目标一致。
	logDB, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err != nil {
		t.Fatalf("按生产方式打开 %s 日志库失败: %v", logTarget.Kind, err)
	}
	storetest.DropAllTables(t, logDB.DB)
	if err := logDB.Close(); err != nil {
		t.Fatalf("关闭 %s 日志库连接失败: %v", logTarget.Kind, err)
	}

	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}

	assertHandleSpeaksDialect(t, "主库", dbstore.DB, main.Kind)
	assertHandleSpeaksDialect(t, "独立的日志库", dbstore.LOG_DB, logTarget.Kind)
	if dbstore.LOG_DB == dbstore.DB {
		t.Fatal("LOG_SQL_DSN 已设置时日志库句柄应是独立的连接")
	}
	var users, logs int64
	if err := dbstore.DB.Model(&userstore.User{}).Count(&users).Error; err != nil {
		t.Fatalf("主库查询失败: %v", err)
	}
	if err := dbstore.LOG_DB.Model(&logstore.Log{}).Count(&logs).Error; err != nil {
		t.Fatalf("日志库查询失败: %v", err)
	}
	tables, err := dbstore.LOG_DB.Migrator().GetTables()
	if err != nil {
		t.Fatalf("列出日志库数据表失败: %v", err)
	}
	slices.Sort(tables)
	if !slices.Equal(tables, []string{"logs", dbschema.MigrationsTable}) {
		t.Errorf("日志库 %s 的数据表 = %v, want logs 与 %s", logTarget.Kind, tables, dbschema.MigrationsTable)
	}
}

// TestLiveInitDBDebugWrap 启动路径按 DebugEnabled 给句柄包上 SQL 日志：开着时每条语句都写进日志，
// 关着时普通语句不写。
func TestLiveInitDBDebugWrap(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("DebugEnabled=%v", enabled), func(t *testing.T) {
			storetest.Boot(t)
			storetest.RunAsMaster(t)
			previousDebug, previousWriter := common.DebugEnabled, gin.DefaultWriter
			var out bytes.Buffer
			common.DebugEnabled, gin.DefaultWriter = enabled, &out
			t.Cleanup(func() { common.DebugEnabled, gin.DefaultWriter = previousDebug, previousWriter })

			if err := dbmigrate.InitDB(); err != nil {
				t.Fatalf("InitDB 失败: %v", err)
			}
			if err := dbmigrate.InitLogDB(); err != nil {
				t.Fatalf("InitLogDB 失败: %v", err)
			}

			// 探针只出现在这一条查询里；日志内容不回显，它可能带着别处的连接信息。
			const probe = "nookmux_debug_probe"
			var one int
			if err := dbstore.DB.Raw("SELECT 1 AS ?", clause.Column{Name: probe}).Scan(&one).Error; err != nil || one != 1 {
				t.Fatalf("探针查询失败: %d, %v", one, err)
			}
			if err := dbstore.LOG_DB.Raw("SELECT 1 AS ?", clause.Column{Name: probe}).Scan(&one).Error; err != nil || one != 1 {
				t.Fatalf("日志库上的探针查询失败: %d, %v", one, err)
			}
			if logged := strings.Contains(out.String(), probe); logged != enabled {
				t.Errorf("DebugEnabled=%v 时探针语句进日志 = %v", enabled, logged)
			}
		})
	}
}

// TestLiveOpenEveryAvailableKind 进程内可用的每种数据库都经 dbstore.Open 打开：DSN 取环境变量里的原始
// 形态，各库的归一在 Open 里完成，打开后的句柄带着这种数据库的方言，连接可用。
func TestLiveOpenEveryAvailableKind(t *testing.T) {
	storetest.Boot(t)
	targets := append([]storetest.Target{storetest.Current(t)}, storetest.Peers(t)...)
	if len(targets) < 2 {
		t.Log("只提供了当前这一种数据库，其余种类未经 Open 打开")
	}
	for _, target := range targets {
		t.Run(string(target.Kind), func(t *testing.T) {
			handle, err := dbstore.Open(target.Kind, target.DSN)
			if err != nil {
				t.Fatalf("Open %s 失败: %v", target.Kind, err)
			}
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Errorf("关闭 %s 连接失败: %v", target.Kind, err)
				}
			})
			assertHandleSpeaksDialect(t, "Open 打开的", handle, target.Kind)
			sqlDB, err := handle.SQLDB()
			if err != nil {
				t.Fatalf("取 %s 的连接池失败: %v", target.Kind, err)
			}
			if err := sqlDB.Ping(); err != nil {
				t.Errorf("%s 的连接不可用: %v", target.Kind, err)
			}
		})
	}
}
