package dbstore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestLiveHandleOnCrossKindLogDB 主库与日志库是不同种类的数据库时，日志库句柄带着自己的方言：
// 句柄走生产路径打开（ChooseDB 读 LOG_SQL_DSN），TimeBucket、Contains、NullsLast 在日志库上按它的
// 规则引用标识符并返回正确结果。
func TestLiveHandleOnCrossKindLogDB(t *testing.T) {
	main := storetest.Boot(t)
	mainDialect, err := dialect.For(main.Kind)
	if err != nil {
		t.Fatalf("取 %s 的方言失败: %v", main.Kind, err)
	}
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")

	logDB, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err != nil {
		t.Fatalf("按生产方式打开 %s 日志库失败: %v", logTarget.Kind, err)
	}
	t.Cleanup(func() {
		if err := logDB.Close(); err != nil {
			t.Errorf("关闭 %s 日志库连接失败: %v", logTarget.Kind, err)
		}
	})
	if logDB.Kind() != logTarget.Kind {
		t.Fatalf("日志库句柄的种类 = %s, want %s", logDB.Kind(), logTarget.Kind)
	}
	if logDB.Dialect.Family() == mainDialect.Family() {
		t.Fatalf("主库 %s 与日志库 %s 同属 %s 家族，本用例要求它们不同家族", main.Kind, logTarget.Kind, logDB.Dialect.Family())
	}

	// 日志库是别的测试也在用的库：从空库开始，结束时删掉本用例建的表。
	storetest.DropAllTables(t, logDB.DB)
	if err := logDB.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("在 %s 日志库上建测试表失败: %v", logTarget.Kind, err)
	}
	t.Cleanup(func() {
		if err := logDB.Migrator().DropTable(&handleRow{}); err != nil {
			t.Errorf("删除 %s 日志库上的测试表失败: %v", logTarget.Kind, err)
		}
	})

	assertHandleSpeaksDialect(t, "日志库", logDB, logTarget.Kind)
	assertTimeBucketOnHandle(t, logDB)
	assertContainsOnHandle(t, logDB)
	assertNullsLastOnHandle(t, logDB)
	assertStatementsMatchBaselines(t, logDB)
}
