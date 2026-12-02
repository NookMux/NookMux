package dbstore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// initColQuote 给出某种数据库引用标识符的引号：PostgreSQL、openGauss、金仓、
// 达梦用双引号，SQLite 与 MySQL 用反引号。
func initColQuote(kind storetest.Kind) string {
	switch kind {
	case storetest.KindSQLite, storetest.KindMySQL:
		return "`"
	}
	return "\""
}

// TestLiveInitColFollowsDatabaseTypes 保留字列的引用形式与实际连接的数据库
// 对应：主库的 group、key 列随主库；日志库独立于主库时 group 列只随日志库
// 的类型，不受主库影响。
func TestLiveInitColFollowsDatabaseTypes(t *testing.T) {
	main := storetest.Boot(t)

	mainQuote := initColQuote(main.Kind)
	if dbstore.CommonGroupCol != mainQuote+"group"+mainQuote || dbstore.CommonKeyCol != mainQuote+"key"+mainQuote {
		t.Errorf("主库 %s：group/key 列的引用形式 = %q / %q, want %q / %q", main.Kind, dbstore.CommonGroupCol, dbstore.CommonKeyCol, mainQuote+"group"+mainQuote, mainQuote+"key"+mainQuote)
	}
	// Boot 之后 LOG_SQL_DSN 为空，日志库与主库同库。
	if dbstore.LogGroupCol != dbstore.CommonGroupCol {
		t.Errorf("日志库与主库同库时 LogGroupCol = %q, want 等于 CommonGroupCol %q", dbstore.LogGroupCol, dbstore.CommonGroupCol)
	}

	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Log("没有其它数据库可用，未覆盖日志库独立于主库的组合")
	}
	for _, peer := range peers {
		t.Run(string(peer.Kind), func(t *testing.T) {
			peer.Apply(t, "LOG_SQL_DSN")
			handle, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
			if err != nil {
				t.Fatalf("按生产方式打开 %s 日志库失败: %v", peer.Kind, err)
			}
			sqlDB, err := handle.SQLDB()
			if err != nil {
				t.Fatalf("取日志库连接池失败: %v", err)
			}
			t.Cleanup(func() {
				if err := sqlDB.Close(); err != nil {
					t.Errorf("关闭日志库连接失败: %v", err)
				}
			})

			logQuote := initColQuote(peer.Kind)
			if dbstore.LogGroupCol != logQuote+"group"+logQuote {
				t.Errorf("主库 %s、日志库 %s：LogGroupCol = %q, want %q", main.Kind, peer.Kind, dbstore.LogGroupCol, logQuote+"group"+logQuote)
			}
			if dbstore.CommonGroupCol != mainQuote+"group"+mainQuote || dbstore.CommonKeyCol != mainQuote+"key"+mainQuote {
				t.Errorf("打开日志库 %s 之后主库 group/key 列的引用形式 = %q / %q, want %q / %q", peer.Kind, dbstore.CommonGroupCol, dbstore.CommonKeyCol, mainQuote+"group"+mainQuote, mainQuote+"key"+mainQuote)
			}
		})
	}
}
