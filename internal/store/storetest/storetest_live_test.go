package storetest

import (
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// storetestProbe 在库上留下待清理的表：自增主键、保留字列与中文文本，覆盖各库
// 清表时差异最大的几种对象。
type storetestProbe struct {
	Id    int    `gorm:"primaryKey"`
	Name  string `gorm:"type:varchar(64)"`
	Key   string `gorm:"column:key;type:varchar(32)"`
	Group string `gorm:"column:group;type:varchar(32)"`
}

func (storetestProbe) TableName() string { return "storetest_probes" }

// bootedState 是 Boot 之后各库对应的进程级状态，即 dbstore.ChooseDB 置位的结果；
// Boot 让日志库与主库同库，日志库类型停在初值。
var bootedState = map[Kind]processState{
	KindSQLite:    {usingSQLite: true, logSqlType: infradb.DatabaseTypeSQLite},
	KindMySQL:     {usingMySQL: true, logSqlType: infradb.DatabaseTypeSQLite},
	KindPostgres:  {usingPostgreSQL: true, logSqlType: infradb.DatabaseTypeSQLite},
	KindOpenGauss: {usingPostgreSQL: true, usingOpenGauss: true, logSqlType: infradb.DatabaseTypeSQLite},
	KindKingbase:  {usingPostgreSQL: true, usingKingbase: true, logSqlType: infradb.DatabaseTypeSQLite},
	KindDameng:    {usingDM: true, logSqlType: infradb.DatabaseTypeSQLite},
}

// quoted 给出给定进程级状态下保留字列的引用形式，口径同 dbstore.InitCol。
func quoted(state processState, column string) string {
	if state.usingPostgreSQL || state.usingDM {
		return "\"" + column + "\""
	}
	return "`" + column + "`"
}

// withFlagsOf 在 base 之上置上 another 的数据库类型旗标：ChooseDB 只置位、不复位。
func withFlagsOf(base, another processState) processState {
	return processState{
		usingSQLite:     base.usingSQLite || another.usingSQLite,
		usingMySQL:      base.usingMySQL || another.usingMySQL,
		usingPostgreSQL: base.usingPostgreSQL || another.usingPostgreSQL,
		usingOpenGauss:  base.usingOpenGauss || another.usingOpenGauss,
		usingKingbase:   base.usingKingbase || another.usingKingbase,
		usingDM:         base.usingDM || another.usingDM,
		logSqlType:      another.logSqlType,
	}
}

// openMain 按生产方式打开当前注入的主库（SQL_DSN），测试结束时关闭。
func openMain(t *testing.T) *dbstore.Handle {
	t.Helper()
	handle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开主库失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭主库连接失败: %v", err)
		}
	})
	return handle
}

// userTables 返回库里 SQLite 内部表以外的数据表。
func userTables(t *testing.T, handle *gorm.DB) []string {
	t.Helper()
	tables, err := handle.Migrator().GetTables()
	if err != nil {
		t.Fatalf("列出数据表失败: %v", err)
	}
	var user []string
	for _, table := range tables {
		if !strings.HasPrefix(table, "sqlite_") {
			user = append(user, table)
		}
	}
	return user
}

// insertProbe 写入一行含中文的探针数据，读回核对后返回自增主键。
func insertProbe(t *testing.T, handle *gorm.DB) int {
	t.Helper()
	row := &storetestProbe{Name: "探针-中文", Key: "probe", Group: "default"}
	if err := handle.Create(row).Error; err != nil {
		t.Fatalf("写入探针失败: %v", err)
	}
	var loaded storetestProbe
	if err := handle.First(&loaded, row.Id).Error; err != nil {
		t.Fatalf("读回探针失败: %v", err)
	}
	if loaded.Name != row.Name || loaded.Key != row.Key || loaded.Group != row.Group {
		t.Fatalf("读回的探针 = %+v, want %+v", loaded, *row)
	}
	return row.Id
}

// TestLiveDropAllTables 清空后的库与全新库一致：没有数据表，自增主键从 1 开始。
func TestLiveDropAllTables(t *testing.T) {
	Boot(t)
	db := openMain(t).DB
	if tables := userTables(t, db); len(tables) > 0 {
		t.Fatalf("Boot 之后库应为空，实际有表: %v", tables)
	}

	// 写入两行让自增计数前进，再清表。
	if err := db.Migrator().AutoMigrate(&storetestProbe{}); err != nil {
		t.Fatalf("建探针表失败: %v", err)
	}
	if first, second := insertProbe(t, db), insertProbe(t, db); first != 1 || second != 2 {
		t.Fatalf("探针主键 = %d, %d, want 1, 2", first, second)
	}
	DropAllTables(t, db)
	if tables := userTables(t, db); len(tables) > 0 {
		t.Fatalf("DropAllTables 之后库应为空，实际有表: %v", tables)
	}

	if err := db.Migrator().AutoMigrate(&storetestProbe{}); err != nil {
		t.Fatalf("重建探针表失败: %v", err)
	}
	if id := insertProbe(t, db); id != 1 {
		t.Fatalf("清空后重建的表自增主键 = %d, want 1", id)
	}
}

// TestLiveBootClosesPreviousHandles Boot 关闭上一个测试留在 dbstore.DB / LOG_DB
// 里的连接，不论两个句柄是否同一个、是否为空。
func TestLiveBootClosesPreviousHandles(t *testing.T) {
	// 未设置 NOOKMUX_TEST_KIND 时整个测试跳过。
	Current(t)

	tests := []struct {
		name string
		open func(*testing.T) (main, log *dbstore.Handle)
	}{
		{"主库与日志库是同一个句柄", func(t *testing.T) (*dbstore.Handle, *dbstore.Handle) {
			handle := openMain(t)
			return handle, handle
		}},
		{"主库与日志库各是一个句柄", func(t *testing.T) (*dbstore.Handle, *dbstore.Handle) {
			return openMain(t), openMain(t)
		}},
		{"日志库句柄为空", func(t *testing.T) (*dbstore.Handle, *dbstore.Handle) {
			return openMain(t), nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Boot(t)
			previousMain, previousLog := tt.open(t)
			dbstore.DB, dbstore.LOG_DB = previousMain, previousLog

			Boot(t)
			if dbstore.DB != nil || dbstore.LOG_DB != nil {
				t.Fatalf("Boot 之后 dbstore.DB / dbstore.LOG_DB = %p / %p, want 均为 nil", dbstore.DB, dbstore.LOG_DB)
			}
			for name, handle := range map[string]*dbstore.Handle{"主库": previousMain, "日志库": previousLog} {
				if handle == nil {
					continue
				}
				sqlDB, err := handle.SQLDB()
				if err != nil {
					t.Fatalf("取 %s 连接池失败: %v", name, err)
				}
				if err := sqlDB.Ping(); err == nil {
					t.Errorf("Boot 没有关闭上一个测试留下的%s连接", name)
				}
			}
			if tables := userTables(t, openMain(t).DB); len(tables) > 0 {
				t.Fatalf("Boot 之后库应为空，实际有表: %v", tables)
			}
		})
	}
}

// TestLiveBootRestoresProcessState Boot 之后的进程级状态与目标库对应，测试结束后
// 回到测试之前的取值，保留字列的引用形式随之复原，同一进程里的其它测试不受影响。
func TestLiveBootRestoresProcessState(t *testing.T) {
	target := Current(t)

	// 把测试之前的状态拨成目标库不会选中的样子，确认复原回到的是它。
	original := saveProcessState()
	t.Cleanup(func() {
		if err := original.restore(); err != nil {
			t.Errorf("storetest: 复原进程级状态失败: %v", err)
		}
	})
	prior := processState{logSqlType: infradb.DatabaseTypeMySQL}
	if target.Kind == KindSQLite {
		prior.usingPostgreSQL = true
	} else {
		prior.usingSQLite = true
	}
	if err := prior.restore(); err != nil {
		t.Fatalf("storetest: 拨动进程级状态失败: %v", err)
	}

	t.Run("Boot", func(t *testing.T) {
		Boot(t)
		want := withFlagsOf(prior, bootedState[target.Kind])
		if got := saveProcessState(); got != want {
			t.Fatalf("Boot 之后进程级状态 = %+v, want %+v", got, want)
		}
		if dbstore.CommonKeyCol != quoted(want, "key") || dbstore.LogGroupCol != quoted(want, "group") {
			t.Errorf("Boot 之后 key/group 列的引用形式 = %q / %q, want %q / %q", dbstore.CommonKeyCol, dbstore.LogGroupCol, quoted(want, "key"), quoted(want, "group"))
		}
	})

	if got := saveProcessState(); got != prior {
		t.Fatalf("测试结束后进程级状态 = %+v, want 回到 %+v", got, prior)
	}
	if dbstore.CommonKeyCol != quoted(prior, "key") || dbstore.LogGroupCol != quoted(prior, "group") {
		t.Errorf("测试结束后 key/group 列的引用形式 = %q / %q, want %q / %q", dbstore.CommonKeyCol, dbstore.LogGroupCol, quoted(prior, "key"), quoted(prior, "group"))
	}
	if dbstore.DB != nil || dbstore.LOG_DB != nil {
		t.Errorf("测试结束后 dbstore.DB / dbstore.LOG_DB = %p / %p, want 均为 nil", dbstore.DB, dbstore.LOG_DB)
	}
}
