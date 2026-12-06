package dbmigrate

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// openFreshInstallSQLite 打开一个临时文件上的空 SQLite 库，返回它的句柄，测试结束时关闭。
func openFreshInstallSQLite(t *testing.T) *dbstore.Handle {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fresh-install.db")), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 库失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return dbstore.NewHandle(db, dialect.SQLite)
}

// autoMigratedSQLiteStructure 在一个临时 SQLite 库上对 models 执行 AutoMigrate，返回读出的结构。
func autoMigratedSQLiteStructure(t *testing.T, models ...any) []string {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "auto-migrate.db")), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 库失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("AutoMigrate 失败: %v", err)
	}
	return readInitStructure(t, db, dialect.SQLite)
}

// freshInstallTracks 给出两条轨道都执行时的参数，与日志库未单独配置时的部署一致。
func freshInstallTracks() FreshInstallOptions {
	return FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}}
}

// TestInstallFreshSameDatabase 是日志库与主库同库的全新安装：空的 SQLite 库上执行两条轨道的全部版本之后，结构与
// 对主库模型执行 AutoMigrate 建出的结构逐项一致，另有记录已应用版本的版本表；两条轨道上版本 1 的脚本与全部 Go
// 迁移（对账迁移与数据版本）都记为已应用，没有基线行。紧接着再执行一次时不报错，结构与版本行都不变。
func TestInstallFreshSameDatabase(t *testing.T) {
	handle := openFreshInstallSQLite(t)

	if err := InstallFresh(context.Background(), handle, freshInstallTracks()); err != nil {
		t.Fatalf("全新安装失败: %v", err)
	}

	want := autoMigratedSQLiteStructure(t, mainDBModels()...)
	assertSameStructure(t, "全新安装的结构与对主库模型执行 AutoMigrate 的结构", want, readAppStructure(t, handle.DB, dialect.SQLite))
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, handle, track, dialect.SQLite, freshRows(track))
	}

	before := readInitStructure(t, handle.DB, dialect.SQLite)
	if err := InstallFresh(context.Background(), handle, freshInstallTracks()); err != nil {
		t.Fatalf("在全新安装得到的库上再次执行全新安装失败: %v", err)
	}
	assertSameStructure(t, "再次执行前后的结构", before, readInitStructure(t, handle.DB, dialect.SQLite))
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, handle, track, dialect.SQLite, freshRows(track))
	}
}

// TestInstallFreshIndependentLog 是日志库独立部署的全新安装：主库执行主库轨道，日志库只执行日志库轨道，两个库的
// 结构分别与对主库模型、对 logs 模型执行 AutoMigrate 的结构逐项一致。日志库轨道在独立的日志库上执行版本 1 建出
// logs 表，主库上没有日志库轨道的版本行。
func TestInstallFreshIndependentLog(t *testing.T) {
	main := openFreshInstallSQLite(t)
	if err := InstallFresh(context.Background(), main, FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackMain}}); err != nil {
		t.Fatalf("主库全新安装失败: %v", err)
	}
	log := openFreshInstallSQLite(t)
	logOptions := FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackLog}, MainDB: main}
	if err := InstallFresh(context.Background(), log, logOptions); err != nil {
		t.Fatalf("日志库全新安装失败: %v", err)
	}

	assertSameStructure(t, "主库全新安装的结构与对主库模型执行 AutoMigrate 的结构",
		autoMigratedSQLiteStructure(t, mainDBModels()...), readAppStructure(t, main.DB, dialect.SQLite))
	assertSameStructure(t, "日志库全新安装的结构与对 logs 模型执行 AutoMigrate 的结构",
		autoMigratedSQLiteStructure(t, &logstore.Log{}), readAppStructure(t, log.DB, dialect.SQLite))
	assertVersionRows(t, main, dbschema.TrackMain, dialect.SQLite, freshRows(dbschema.TrackMain))
	assertVersionRows(t, log, dbschema.TrackLog, dialect.SQLite, freshRows(dbschema.TrackLog))
}

// TestInstallFreshMainTrackOnly 只执行主库轨道时，日志库轨道没有版本行；logs 表已经由主库轨道的版本 1 建出。
// 之后在同一库上补执行两条轨道，日志库轨道沿用主库轨道的结论，记为全新库：版本 1 不执行，直接记为已应用。
func TestInstallFreshMainTrackOnly(t *testing.T) {
	handle := openFreshInstallSQLite(t)
	if err := InstallFresh(context.Background(), handle, FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackMain}}); err != nil {
		t.Fatalf("主库轨道全新安装失败: %v", err)
	}
	assertVersionRows(t, handle, dbschema.TrackMain, dialect.SQLite, freshRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, dialect.SQLite, nil)
	if !handle.Migrator().HasTable(&logstore.Log{}) {
		t.Fatalf("只执行主库轨道之后没有 logs 表")
	}

	if err := InstallFresh(context.Background(), handle, freshInstallTracks()); err != nil {
		t.Fatalf("补执行两条轨道失败: %v", err)
	}
	assertVersionRows(t, handle, dbschema.TrackLog, dialect.SQLite, freshRows(dbschema.TrackLog))
}

// TestInstallFreshOnDatabaseWithAppTables 库里已经有应用表而没有版本行时，全新安装的入口不把它当作空库：
// 执行器按存量库处理，留下版本 0 的基线行，版本 1 不执行。要得到全新安装的结构，调用方须先清空目标库。
func TestInstallFreshOnDatabaseWithAppTables(t *testing.T) {
	handle := openFreshInstallSQLite(t)
	if err := handle.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
		t.Fatalf("按旧结构建表失败: %v", err)
	}

	if err := InstallFresh(context.Background(), handle, freshInstallTracks()); err != nil {
		t.Fatalf("在带着应用表的库上执行全新安装失败: %v", err)
	}

	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, handle, track, dialect.SQLite, legacyRows(track))
	}
}

// TestInstallFreshReturnsErrors 全新安装的入口在参数不合法时返回带上下文的错误，原因保持在错误链里。
func TestInstallFreshReturnsErrors(t *testing.T) {
	cases := []struct {
		name string
		run  func() error
		want []string
		// noHandle 表示这一处错误包装执行器的 ErrNoHandle。
		noHandle bool
	}{
		{
			name:     "没有数据库句柄",
			run:      func() error { return InstallFresh(context.Background(), nil, freshInstallTracks()) },
			want:     []string{"全新安装失败", dbschema.ErrNoHandle.Error()},
			noHandle: true,
		},
		{
			name: "没有给出轨道",
			run: func() error {
				return InstallFresh(context.Background(), openFreshInstallSQLite(t), FreshInstallOptions{})
			},
			want: []string{"全新安装失败", "至少给出一条要执行的轨道"},
		},
		{
			name: "日志库轨道排在主库轨道前面",
			run: func() error {
				return InstallFresh(context.Background(), openFreshInstallSQLite(t),
					FreshInstallOptions{Tracks: []dbschema.Track{dbschema.TrackLog, dbschema.TrackMain}})
			},
			want: []string{"全新安装失败", "TrackMain 必须排在 TrackLog 前面"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.run()
			if err == nil {
				t.Fatalf("应返回错误")
			}
			requireErrorContains(t, err, c.want...)
			if errors.Is(err, dbschema.ErrNoHandle) != c.noHandle {
				t.Errorf("错误是否包装 %v = %t，期望 %t（错误：%v）", dbschema.ErrNoHandle, errors.Is(err, dbschema.ErrNoHandle), c.noHandle, err)
			}
		})
	}
}

// TestAppTablesCoverFrozenTables 核对判定全新库还是存量库所用的应用表名清单：冻结的主库模型对应的表、六个数据库
// 的版本 1 脚本（主库轨道与日志库轨道）建出的表都在清单里，清单里也没有这两处之外的表名；按轨道分出的两份清单
// 里，主库轨道是这份清单里除日志表之外的表，日志库轨道只有日志表。
func TestAppTablesCoverFrozenTables(t *testing.T) {
	listed := make(map[string]bool, len(legacyAppTables))
	for _, table := range legacyAppTables {
		if listed[table] {
			t.Errorf("应用表名清单 legacyAppTables 里 %s 出现了两次", table)
		}
		listed[table] = true
	}

	var built []string
	cache := &sync.Map{}
	for _, model := range frozenmodels.Main() {
		sch, err := schema.Parse(model, cache, schema.NamingStrategy{})
		if err != nil {
			t.Fatalf("解析冻结的模型 %T 失败: %v", model, err)
		}
		built = append(built, sch.Table)
	}
	for _, kind := range reconcileKinds {
		for _, track := range []string{initTrackMain, initTrackLog} {
			for _, statement := range initScriptStatements(t, kind, track) {
				if name, ok := strings.CutPrefix(statement, "CREATE TABLE "); ok {
					built = append(built, unquoteInitName(t, name))
				}
			}
		}
	}
	slices.Sort(built)
	for _, table := range slices.Compact(built) {
		if !listed[table] {
			t.Errorf("冻结的主库模型与版本 1 脚本建出的表 %s 不在应用表名清单 legacyAppTables 里", table)
		}
	}
	for _, table := range legacyAppTables {
		if !slices.Contains(built, table) {
			t.Errorf("应用表名清单 legacyAppTables 里的 %s 既不是冻结的主库模型对应的表，也不是版本 1 脚本建出的表", table)
		}
	}
	if got := legacyAppTablesByTrack[dbschema.TrackMain]; len(got) != len(legacyAppTables)-1 || slices.Contains(got, legacyLogTable) {
		t.Errorf("主库轨道的应用表名清单 = %q, want legacyAppTables 里除 %s 之外的表", got, legacyLogTable)
	}
	if got := legacyAppTablesByTrack[dbschema.TrackLog]; !slices.Equal(got, []string{legacyLogTable}) {
		t.Errorf("日志库轨道的应用表名清单 = %q, want 只有 %s", got, legacyLogTable)
	}
}

// unquoteInitName 去掉版本 1 脚本里表名两侧的引用符（反引号或双引号），取到右括号或空白之前的名字。
func unquoteInitName(t *testing.T, name string) string {
	t.Helper()

	if len(name) < 2 || (name[0] != '`' && name[0] != '"') {
		t.Fatalf("版本 1 脚本里的表名 %q 没有带引用符", name)
	}
	end := strings.IndexAny(name[1:], name[0:1]+" \t(")
	if end < 1 {
		t.Fatalf("版本 1 脚本里的表名 %q 没有结束", name)
	}
	return name[1 : end+1]
}
