package dbmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 本文件在真实库上验证迁移进程在版本执行到一半时退出之后的启动（MySQL 与达梦）：这两个数据库上结构版本的语句
// 逐条生效，版本行在版本的全部语句执行完之后才写入。
//   - 全新安装在版本 1 执行到一半时进程退出：再次启动时这个库被判为存量库，留下基线行，对账之后的结构与全新
//     安装相同，四个主库数据版本与三个日志回填各执行一次；
//   - 结构版本的第 k 条语句执行成功之后进程退出：再次启动时从第一条语句重新执行，已经生效的语句由语句自带的
//     IF NOT EXISTS 或守卫跳过，结构与版本行正确。
//
// 让进程退出的办法是在真实的子进程里走生产启动路径：子进程的语句观测入口在轮到第 k+1 条语句时（第 k 条语句
// 已经执行成功）立即退出，库连接随进程一起断开。入口是 TestLiveBootHelperProcess（boot_process_live_test.go）。

// 只供测试的结构版本 boot_probe：主库轨道的版本 7，排在主库轨道已有的全部 Go 迁移之后。
const (
	probeVersionNumber = 7
	probeVersionName   = "boot_probe"
	probeScriptName    = "0007_boot_probe.sql"
	probeTable         = "boot_probe"
	probeColumn        = "note"
	probeIndex         = "idx_boot_probe_note"
)

// probeScript 是结构版本 boot_probe 的脚本，三条语句：建表、加列、建索引。建表语句带 IF NOT EXISTS，加列与建索引
// 处在守卫之内：版本执行到一半之后重新执行时，已经生效的语句不再生效一次。这份脚本在四个方言家族的目录里各
// 放一份，六个数据库读到的都是它。
const probeScript = "-- @rollback_safe true\n" +
	"\n" +
	"-- 建表：CREATE TABLE IF NOT EXISTS，表已经存在时不产生作用。\n" +
	"-- @statement\n" +
	"CREATE TABLE IF NOT EXISTS boot_probe (id INTEGER PRIMARY KEY)\n" +
	"\n" +
	"-- 加列：整条语句处在守卫之内，列已经存在时不下发。\n" +
	"-- @statement\n" +
	"{{- if not (hasColumn \"boot_probe\" \"note\")}}\n" +
	"ALTER TABLE boot_probe ADD COLUMN note varchar(32)\n" +
	"{{- end }}\n" +
	"\n" +
	"-- 建索引：整条语句处在守卫之内，索引已经存在时不下发。\n" +
	"-- @statement\n" +
	"{{- if not (hasIndex \"boot_probe\" \"idx_boot_probe_note\")}}\n" +
	"CREATE INDEX idx_boot_probe_note ON boot_probe (note)\n" +
	"{{- end }}\n"

// startupScriptsOverlay 把内嵌脚本目录里的全部文件读进一个内存文件系统，再让 extend 增补或改写其中的脚本。
func startupScriptsOverlay(extend func(overlay fstest.MapFS) error) (fs.FS, error) {
	scripts, err := fs.Sub(dbschema.ScriptFS, initScriptRoot)
	if err != nil {
		return nil, err
	}
	overlay := fstest.MapFS{}
	err = fs.WalkDir(scripts, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(scripts, path)
		if err != nil {
			return err
		}
		overlay[path] = &fstest.MapFile{Data: data}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := extend(overlay); err != nil {
		return nil, err
	}
	return overlay, nil
}

// startupScriptsWith 给出带上 added 里各份脚本的启动脚本目录：added 的键是主库轨道目录下的脚本文件名，同一份脚本放进
// 四个方言家族的目录里。
func startupScriptsWith(added map[string]string) (fs.FS, error) {
	return startupScriptsOverlay(func(overlay fstest.MapFS) error {
		for _, dir := range []string{"sqlite", "mysql", "dameng", "postgres"} {
			for name, script := range added {
				overlay[dir+"/"+initTrackMain+"/"+name] = &fstest.MapFile{Data: []byte(script)}
			}
		}
		return nil
	})
}

// startupScriptsWithProbe 给出带上只供测试的结构版本 boot_probe 的启动脚本目录。
func startupScriptsWithProbe() (fs.FS, error) {
	return startupScriptsWith(map[string]string{probeScriptName: probeScript})
}

// startupScriptsWithLockProbe 给出带上结构版本 boot_probe 与 lock_probe 的启动脚本目录。
func startupScriptsWithLockProbe() (fs.FS, error) {
	return startupScriptsWith(map[string]string{probeScriptName: probeScript, lockProbeScriptName: lockProbeScript})
}

// useStartupScripts 让本进程之后的启动迁移与从节点核对用 scripts 给出的脚本目录构造计划，测试结束后复原。
func useStartupScripts(t *testing.T, scripts func() (fs.FS, error)) {
	t.Helper()

	previous := startupScriptFS
	startupScriptFS = scripts
	t.Cleanup(func() { startupScriptFS = previous })
}

// probeRow 是结构版本 boot_probe 的版本行；lockProbeRow 是结构版本 lock_probe 的版本行。校验和是各自脚本的 SHA-256。
var (
	probeRow     = wantApplied{version: probeVersionNumber, name: probeVersionName, checksum: scriptChecksum(probeScript)}
	lockProbeRow = wantApplied{version: lockProbeVersionNumber, name: lockProbeVersionName, checksum: scriptChecksum(lockProbeScript)}
)

// scriptChecksum 给出一份脚本的 SHA-256（十六进制）。
func scriptChecksum(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

// assertExitedAfter 等子进程结束，断言它在 point 这条语句执行成功之后退出：退出码是 bootHelperExitCode，输出里
// 有写明这条语句的 EXITED-AFTER 行，它下发的最后一条语句就是这条语句。
func assertExitedAfter(t *testing.T, child *bootChild, point scriptPoint) {
	t.Helper()

	if code := child.wait(t, 5*time.Minute); code != bootHelperExitCode {
		child.report()
		t.Fatalf("子进程以退出码 %d 结束, want 在第 %d 条语句执行成功之后退出（退出码 %d）", code, point.index, bootHelperExitCode)
	}
	child.awaitLine(t, "子进程退出的位置", "EXITED-AFTER\t"+point.String(), 0)
	statements := child.statements()
	if len(statements) == 0 {
		t.Fatalf("子进程没有下发任何语句")
	}
	last := statements[len(statements)-1]
	if last.Track != point.track || last.Version != point.version || last.Index != point.index {
		t.Errorf("子进程下发的最后一条语句是 %s 轨道的版本 %d 的第 %d 条, want %s", last.Track, last.Version, last.Index, point)
	}
}

// 只供测试的结构版本 lock_probe：主库轨道的版本 8，排在 boot_probe 之后。它给应用表 channels 加列、建索引，两条语句
// 都处在守卫之内。另一个会话持有 channels 的元数据锁时，加列语句在服务端等这把锁。
const (
	lockProbeVersionNumber = 8
	lockProbeVersionName   = "lock_probe"
	lockProbeScriptName    = "0008_lock_probe.sql"
	lockProbeTable         = "channels"
	lockProbeColumn        = "lock_probe"
	lockProbeIndex         = "idx_channels_lock_probe"
)

// lockProbeScript 是结构版本 lock_probe 的脚本。
const lockProbeScript = "-- @rollback_safe true\n" +
	"\n" +
	"-- 加列：整条语句处在守卫之内，列已经存在时不下发。\n" +
	"-- @statement\n" +
	"{{- if not (hasColumn \"channels\" \"lock_probe\")}}\n" +
	"ALTER TABLE channels ADD COLUMN lock_probe varchar(32)\n" +
	"{{- end }}\n" +
	"\n" +
	"-- 建索引：整条语句处在守卫之内，索引已经存在时不下发。\n" +
	"-- @statement\n" +
	"{{- if not (hasIndex \"channels\" \"idx_channels_lock_probe\")}}\n" +
	"CREATE INDEX idx_channels_lock_probe ON channels (lock_probe)\n" +
	"{{- end }}\n"

// probeStructureLines 读出表 boot_probe 的结构文本行。
func probeStructureLines(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return initLinesOfTable(readInitStructure(t, handle.DB, handle.Kind()), probeTable)
}

// hasProbeColumn 与 hasProbeIndex 报告表 boot_probe 上有没有列 note 与索引 idx_boot_probe_note。
func hasProbeColumn(lines []string) bool {
	return fixtureHasLine(lines, "列 "+probeTable+"."+probeColumn+" ")
}
func hasProbeIndex(lines []string) bool {
	return fixtureHasLine(lines, fixtureIndexPrefix(probeTable, probeIndex))
}

// assertNoVersionRows 断言 handle 所连的库里已经有版本表，两条轨道都还没有版本行。
func assertNoVersionRows(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		rows, exists, err := dbschema.ReadApplied(context.Background(), handle, track)
		if err != nil {
			t.Fatalf("读取 %s 轨道的版本行失败: %v", track, err)
		}
		if !exists {
			t.Errorf("%s 轨道还没有版本表", track)
		}
		if len(rows) != 0 {
			t.Errorf("%s 轨道已经有版本行 %v, want 没有版本行", track, rows)
		}
	}
}

// TestLiveBootResumesAfterProcessExit 是 MySQL 与达梦上迁移进程在版本执行到一半时退出，再次启动之后的结构
// 与版本行正确。其它数据库上结构版本在一个事务里执行，进程退出时整版回滚，这一情形由执行器的用例覆盖。
func TestLiveBootResumesAfterProcessExit(t *testing.T) {
	if kind := storetest.Current(t).Kind; kind != dialect.MySQL && kind != dialect.Dameng {
		t.Skip("只有 MySQL 与达梦上结构版本的语句逐条生效，进程在版本执行到一半时退出才留下执行了一半的结构")
	}
	canonical := canonicalMainStructure(t)

	t.Run("全新安装在版本 1 执行到一半时进程退出", func(t *testing.T) {
		target := storetest.Boot(t)
		point := scriptPoint{track: dbschema.TrackMain, version: 1, index: 3}
		assertExitedAfter(t, startBootChild(t, target, bootChildOptions{exitAfter: &point}), point)

		handle := openBootHandle(t, target)
		kind := handle.Kind()
		assertNoVersionRows(t, handle)
		// 进程退出时版本 1 的前三条语句已经建出了前面的应用表，后面的表还没有建出。
		structure := readInitStructure(t, handle.DB, kind)
		if !fixtureHasLine(structure, initTableLine("channels")) {
			t.Errorf("用例前提：版本 1 执行到一半时退出的库里应当已经有表 channels：%q", structure)
		}
		for _, table := range []string{"users", "audit_logs"} {
			if fixtureHasLine(structure, initTableLine(table)) {
				t.Errorf("用例前提：版本 1 只执行了前三条语句，库里不应有表 %s", table)
			}
		}

		storetest.RunAsMaster(t)
		trace := traceStartup(t)
		if err := InitDB(); err != nil {
			t.Fatalf("全新安装执行到一半之后再次启动失败: %v", err)
		}
		logs := trace.sysLines()
		for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
			if countLines(logs, fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为存量库", track)) != 1 {
				t.Errorf("再次启动应把 %s 轨道判定为存量库，系统日志：%q", track, logs)
			}
		}
		// 四个主库数据版本与三个日志回填各执行一次。
		for _, version := range dataVersions() {
			if got := countLines(logs, versionStartLine(version)); got != 1 {
				t.Errorf("再次启动时数据版本 %s 轨道的版本 %d（%s）开始了 %d 次, want 1 次", version.Track, version.Number, version.Name, got)
			}
		}
		if len(trace.statements()) != 0 {
			t.Errorf("存量库不执行建表改表的初始脚本，执行器却下发了语句 %v", trace.statements())
		}
		assertVersionRows(t, handle, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
		assertVersionRows(t, handle, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
		assertSameStructure(t, "对账之后的结构与全新安装的结构", canonical, readAppStructure(t, handle.DB, kind))
	})

	t.Run("结构版本执行到一半时进程退出", func(t *testing.T) {
		// 参照：结构版本完整执行一次之后表 boot_probe 的结构。
		var reference []string
		t.Run("完整执行一次", func(t *testing.T) {
			target := storetest.Boot(t)
			useStartupScripts(t, startupScriptsWithProbe)
			storetest.RunAsMaster(t)
			trace := traceStartup(t)
			if err := InitDB(); err != nil {
				t.Fatalf("带着结构版本 boot_probe 的启动失败: %v", err)
			}
			if got := scriptIndexes(trace.statements(), dbschema.TrackMain, probeVersionNumber); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("全新库上的启动为结构版本 boot_probe 下发的语句序号 = %v, want [1 2 3]", got)
			}
			handle := openBootHandle(t, target)
			kind := handle.Kind()
			assertVersionRows(t, handle, dbschema.TrackMain, kind, append(freshRows(dbschema.TrackMain), probeRow))
			assertVersionRows(t, handle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
			reference = probeStructureLines(t, handle)
			if !hasProbeColumn(reference) || !hasProbeIndex(reference) {
				t.Fatalf("用例前提：完整执行之后表 %s 应当有列 %s 与索引 %s，读出的结构 %q", probeTable, probeColumn, probeIndex, reference)
			}
			assertAppStructureWithoutProbe(t, handle, canonical)

			// 已有版本行之后再启动一次：不为这个版本下发任何语句。
			closeMainPool(t)
			second := traceStartup(t)
			if err := InitDB(); err != nil {
				t.Fatalf("结构版本已有版本行之后再次启动失败: %v", err)
			}
			if got := scriptIndexes(second.statements(), dbschema.TrackMain, probeVersionNumber); len(got) != 0 {
				t.Errorf("结构版本已有版本行，再次启动仍为它下发了语句 %v", got)
			}
			assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, append(freshRows(dbschema.TrackMain), probeRow))
		})
		if reference == nil {
			t.Fatal("没有取得结构版本完整执行之后的结构")
		}

		// 第 k 条语句执行成功之后进程退出：k 为 1 时表已建出、列还没有加；k 为 2 时列已经加上、索引还没有建。
		for _, k := range []int{1, 2} {
			t.Run(fmt.Sprintf("第 %d 条语句执行成功之后退出", k), func(t *testing.T) {
				target := storetest.Boot(t)
				useStartupScripts(t, startupScriptsWithProbe)
				point := scriptPoint{track: dbschema.TrackMain, version: probeVersionNumber, index: k}
				assertExitedAfter(t, startBootChild(t, target, bootChildOptions{exitAfter: &point, scripts: bootScriptsProbe}), point)

				handle := openBootHandle(t, target)
				kind := handle.Kind()
				// 结构版本还没有版本行，它前面的版本都已有版本行；日志库轨道排在主库轨道之后，还没有版本行。
				assertVersionRows(t, handle, dbschema.TrackMain, kind, freshRows(dbschema.TrackMain))
				assertVersionRows(t, handle, dbschema.TrackLog, kind, nil)
				lines := probeStructureLines(t, handle)
				if !fixtureHasLine(lines, initTableLine(probeTable)) || hasProbeColumn(lines) != (k >= 2) || hasProbeIndex(lines) {
					t.Fatalf("用例前提：第 %d 条语句之后退出的表 %s 的结构 = %q", k, probeTable, lines)
				}

				storetest.RunAsMaster(t)
				trace := traceStartup(t)
				if err := InitDB(); err != nil {
					t.Fatalf("结构版本执行到一半之后再次启动失败: %v", err)
				}
				// 从第一条语句重新执行：建表语句靠 IF NOT EXISTS 不产生作用，已经生效的加列由守卫跳过、不下发。
				var want []int
				if k == 1 {
					want = []int{1, 2, 3}
				} else {
					want = []int{1, 3}
				}
				if got := scriptIndexes(trace.statements(), dbschema.TrackMain, probeVersionNumber); !slices.Equal(got, want) {
					t.Errorf("再次启动时为结构版本 boot_probe 下发的语句序号 = %v, want %v", got, want)
				}
				if got := countLines(trace.sysLines(), fmt.Sprintf("迁移：main 轨道的版本 %d（%s）开始", probeVersionNumber, probeVersionName)); got != 1 {
					t.Errorf("再次启动时结构版本 boot_probe 开始了 %d 次, want 1 次", got)
				}
				assertVersionRows(t, handle, dbschema.TrackMain, kind, append(freshRows(dbschema.TrackMain), probeRow))
				assertVersionRows(t, handle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
				assertSameStructure(t, "再次启动之后表 boot_probe 的结构与完整执行之后的结构", reference, probeStructureLines(t, handle))
				assertAppStructureWithoutProbe(t, handle, canonical)
			})
		}
	})
}

// assertAppStructureWithoutProbe 断言 handle 所连的库里，除测试用的表 boot_probe 与系统表之外的结构与全新安装相同。
func assertAppStructureWithoutProbe(t *testing.T, handle *dbstore.Handle, canonical []string) {
	t.Helper()

	structure := withoutInitTable(readInitStructure(t, handle.DB, handle.Kind()), probeTable)
	assertSameStructure(t, "应用表的结构与全新安装的结构", canonical, withoutInitTable(structure, dbschema.MigrationsTable))
}
