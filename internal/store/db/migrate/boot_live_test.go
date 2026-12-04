package dbmigrate

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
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

// TestLiveBootBlankLogDSN LOG_SQL_DSN 只含空白时按未设置处理：日志库与主库同库。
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
}

// TestLiveBootSplitLog 主库与日志库是不同种类的数据库时，InitDB 迁移主库，InitLogDB 在独立的日志库上执行日志库
// 轨道：建出 logs 表与版本表 schema_migrations。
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
	slices.Sort(tables)
	if !slices.Equal(tables, []string{"logs", dbschema.MigrationsTable}) {
		t.Fatalf("日志库 %s 的数据表 = %v, want logs 与 %s", logTarget.Kind, tables, dbschema.MigrationsTable)
	}
	t.Logf("主库 %s，日志库 %s，日志库数据表 %v", main.Kind, logTarget.Kind, tables)
}

// bootAsSlave 让本测试进程以从节点身份启动，测试结束后复原。
func bootAsSlave(t *testing.T) {
	t.Helper()

	previous := common.IsMasterNode
	common.IsMasterNode = false
	t.Cleanup(func() { common.IsMasterNode = previous })
}

// closeLogPool 关闭上一次启动留在 dbstore.LOG_DB 里的连接池，再次 InitLogDB 会打开新的。
func closeLogPool(t *testing.T) {
	t.Helper()

	sqlDB, err := dbstore.LOG_DB.SQLDB()
	if err != nil {
		t.Fatalf("取日志库连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭日志库连接池失败: %v", err)
	}
}

// TestLiveInitDBAsSlaveVerifiesVersions 从节点不迁移，启动时只核对库里的版本。主节点还没有迁移过时从节点等待，
// 超过等待上限仍然缺少版本就返回写明缺少的版本与已经等待的时间的错误；主节点迁移完成之后从节点核对通过。
func TestLiveInitDBAsSlaveVerifiesVersions(t *testing.T) {
	storetest.Boot(t)
	bootAsSlave(t)
	shortenReplicaWait(t, 300*time.Millisecond, 20*time.Millisecond)

	err := InitDB()

	requireErrorContains(t, err, "从节点核对版本未通过：已等待", "main 轨道的版本 1（init）")
	closeMainPool(t)

	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点 InitDB 失败: %v", err)
	}
	closeMainPool(t)

	bootAsSlave(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点迁移完成之后从节点 InitDB 失败: %v", err)
	}
}

// TestLiveInitLogDBAsSlaveVerifiesLogTrack 日志库独立部署时从节点在 InitLogDB 里核对日志库轨道：日志库缺少版本时
// 等到上限之后返回只写明日志库轨道缺少的版本的错误；主节点把日志库迁移完之后从节点核对通过。
func TestLiveInitLogDBAsSlaveVerifiesLogTrack(t *testing.T) {
	storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")
	storetest.RunAsMaster(t)
	clearLogDB(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点 InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("主节点 InitLogDB 失败: %v", err)
	}

	// 日志库轨道缺少数据版本的行。
	deleteLogDataVersionRows(t)
	shortenReplicaWait(t, 300*time.Millisecond, 20*time.Millisecond)
	bootAsSlave(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主库版本齐全时从节点 InitDB 失败: %v", err)
	}

	err := InitLogDB()

	requireErrorContains(t, err, "从节点核对版本未通过：已等待",
		"log 轨道的版本 3（log_client_headers）、4（log_platforms）、5（log_channel_names）")
	if strings.Contains(err.Error(), "main 轨道") {
		t.Errorf("日志库独立部署时 InitLogDB 只核对日志库轨道，错误里却提到主库轨道：%v", err)
	}
	closeLogPool(t)

	common.IsMasterNode = true
	if err := InitLogDB(); err != nil {
		t.Fatalf("主节点把日志库轨道迁移完失败: %v", err)
	}
	closeLogPool(t)

	bootAsSlave(t)
	if err := InitLogDB(); err != nil {
		t.Fatalf("日志库轨道版本齐全时从节点 InitLogDB 失败: %v", err)
	}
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
