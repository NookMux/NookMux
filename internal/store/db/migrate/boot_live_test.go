package dbmigrate

import (
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// TestLiveBoot 在空库上走生产启动路径：InitDB 与 InitLogDB 建出全部主库表，
// 中文写入后原样读回，再次 InitDB 幂等。
func TestLiveBoot(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	if dbstore.LOG_DB != dbstore.DB {
		t.Fatal("LOG_SQL_DSN 为空时日志库应与主库同库")
	}

	migrator := dbstore.DB.Migrator()
	for _, model := range mainDBModels() {
		if !migrator.HasTable(model) {
			t.Errorf("InitDB 之后缺少表 %T", model)
		}
	}
	tables, err := migrator.GetTables()
	if err != nil {
		t.Fatalf("列出主库数据表失败: %v", err)
	}
	t.Logf("%s 库迁移完成，共 %d 张表", target.Kind, len(tables))

	// 空库上的第一行：主键为 1，中文原样读回。
	user := &userstore.User{Username: "冒烟用户", Password: "placeholder", DisplayName: "中文显示名"}
	if err := dbstore.DB.Create(user).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	if user.Id != 1 {
		t.Errorf("空库上首个用户的主键 = %d, want 1", user.Id)
	}
	var loaded userstore.User
	if err := dbstore.DB.First(&loaded, user.Id).Error; err != nil {
		t.Fatalf("读回用户失败: %v", err)
	}
	if loaded.Username != user.Username || loaded.DisplayName != user.DisplayName {
		t.Errorf("读回的用户名/显示名 = %q / %q, want %q / %q", loaded.Username, loaded.DisplayName, user.Username, user.DisplayName)
	}

	if err := InitDB(); err != nil {
		t.Fatalf("再次 InitDB（幂等）失败: %v", err)
	}
}

// TestLiveBootBlankLogDSN LOG_SQL_DSN 只含空白时按未设置处理：日志库与主库同库，保留字列在日志库上的
// 引用形式与主库的相同。
func TestLiveBootBlankLogDSN(t *testing.T) {
	storetest.Boot(t)
	t.Setenv("LOG_SQL_DSN", "   ")
	storetest.RunAsMaster(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	if dbstore.LOG_DB != dbstore.DB {
		t.Fatal("LOG_SQL_DSN 只含空白时日志库应与主库同库")
	}
	if dbstore.LogGroupCol != dbstore.CommonGroupCol {
		t.Errorf("日志库与主库同库时 LogGroupCol = %q, want 等于 CommonGroupCol %q", dbstore.LogGroupCol, dbstore.CommonGroupCol)
	}
}

// TestLiveBootSplitLog 主库与日志库是不同种类的数据库时，InitDB 迁移主库，
// InitLogDB 在独立的日志库上建出 logs 表。
func TestLiveBootSplitLog(t *testing.T) {
	main := storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")
	storetest.RunAsMaster(t)
	clearLogDB(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	if dbstore.LOG_DB == dbstore.DB {
		t.Fatal("LOG_SQL_DSN 已设置时日志库应是独立的连接")
	}
	tables, err := dbstore.LOG_DB.Migrator().GetTables()
	if err != nil {
		t.Fatalf("列出日志库数据表失败: %v", err)
	}
	if !slices.Equal(tables, []string{"logs"}) {
		t.Fatalf("日志库 %s 的数据表 = %v, want 仅 logs", logTarget.Kind, tables)
	}
	t.Logf("主库 %s，日志库 %s，日志库数据表 %v", main.Kind, logTarget.Kind, tables)
}

// clearLogDB 让 LOG_SQL_DSN 所指的日志库从空库开始。
func clearLogDB(t *testing.T) {
	t.Helper()
	handle, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err != nil {
		t.Fatalf("按生产方式打开日志库失败: %v", err)
	}
	t.Cleanup(func() {
		sqlDB, err := handle.SQLDB()
		if err != nil {
			t.Errorf("取日志库连接池失败: %v", err)
			return
		}
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭日志库连接失败: %v", err)
		}
	})
	storetest.DropAllTables(t, handle.DB)
}
