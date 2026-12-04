package dbmigrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 本文件在真实库上验证已应用的脚本被改写之后启动被拒绝：库里记着某个 SQL 版本的校验和，程序里的同一个脚本
// 在入库之后被改写（版本号与名称不变、内容变了），主节点与从节点的启动都拒绝，错误里写明版本与原因。

// rewrittenNote 是改写脚本时追加在脚本末尾的一行注释：脚本里的语句不变，脚本的内容变了，它的 SHA-256 随之改变。
const rewrittenNote = "-- 改写过的脚本：这一行注释不改变脚本里的语句\n"

// startupScriptPath 给出 kind 库、track 轨道的版本 1 脚本在启动脚本目录里的路径（不含顶层目录 sql/）。
func startupScriptPath(t *testing.T, kind dialect.Kind, track dbschema.Track) string {
	t.Helper()
	return strings.TrimPrefix(initScriptPath(t, kind, string(track)), initScriptRoot+"/")
}

// rewrittenStartupScripts 给出把脚本 path 改写之后的启动脚本目录：path 的末尾追加一行注释，其余脚本不变。
func rewrittenStartupScripts(path string) func() (fs.FS, error) {
	return func() (fs.FS, error) {
		return startupScriptsOverlay(func(overlay fstest.MapFS) error {
			script, ok := overlay[path]
			if !ok {
				return fmt.Errorf("启动的脚本目录里没有脚本 %s", path)
			}
			script.Data = append(slices.Clone(script.Data), rewrittenNote...)
			return nil
		})
	}
}

// rewrittenChecksum 给出脚本 path 追加 rewrittenNote 之后的 SHA-256（十六进制）。
func rewrittenChecksum(t *testing.T, path string) string {
	t.Helper()

	raw, err := fs.ReadFile(dbschema.ScriptFS, initScriptRoot+"/"+path)
	if err != nil {
		t.Fatalf("读取脚本 %s 失败: %v", path, err)
	}
	sum := sha256.Sum256(append(raw, rewrittenNote...))
	return hex.EncodeToString(sum[:])
}

// TestLiveBootRejectsRewrittenScript 是库里已经应用的脚本在程序里被改写：主节点启动时经执行器核对出版本 1 的
// 校验和与库里的不一致，从节点启动时核对出同样的不一致，都终止启动。错误里写明出错的轨道、版本、库里的校验和与
// 程序里的校验和；被拒绝的启动没有下发任何脚本语句，库里的版本行不变。日志库独立部署时，日志库轨道上的改写
// 同样被拒绝。
func TestLiveBootRejectsRewrittenScript(t *testing.T) {
	target := storetest.Boot(t)
	kind := target.Kind
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("全新库上的启动失败: %v", err)
	}
	script := startupScriptPath(t, kind, dbschema.TrackMain)
	stored, rewritten := initScriptChecksum(t, kind, dbschema.TrackMain), rewrittenChecksum(t, script)
	if stored == rewritten {
		t.Fatal("用例前提：改写之后的脚本应当有不同的校验和")
	}

	t.Run("主节点启动被拒绝", func(t *testing.T) {
		closeMainPool(t)
		useStartupScripts(t, rewrittenStartupScripts(script))
		trace := traceStartup(t)

		err := InitDB()

		if !errors.Is(err, dbschema.ErrChecksumMismatch) {
			t.Fatalf("已应用的脚本被改写之后主节点启动返回 %v, want 包装 dbschema.ErrChecksumMismatch 的错误", err)
		}
		requireErrorContains(t, err, "迁移主库失败", "main 轨道", "版本 1（init）",
			"在库里的校验和是 "+stored, "在程序里是 "+rewritten)
		assertExecutedNothing(t, trace.statements(), trace.sysLines())
		assertTookMigrationLock(t, kind, trace.sysLines())
		if countLines(trace.sysLines(), "database migration finished") != 0 {
			t.Errorf("启动被拒绝之后仍写了「database migration finished」：%q", trace.sysLines())
		}
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, freshRows(dbschema.TrackMain))
		assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	})

	t.Run("从节点启动被拒绝", func(t *testing.T) {
		closeMainPool(t)
		useStartupScripts(t, rewrittenStartupScripts(script))
		bootAsSlave(t)

		err := InitDB()

		if !errors.Is(err, dbschema.ErrChecksumMismatch) {
			t.Fatalf("已应用的脚本被改写之后从节点启动返回 %v, want 包装 dbschema.ErrChecksumMismatch 的错误", err)
		}
		requireErrorContains(t, err, "从节点核对版本未通过", "main 轨道", "版本 1（init）",
			"在库里的校验和是 "+stored, "在程序里是 "+rewritten)
	})

	t.Run("日志库独立部署时日志库轨道的启动同样被拒绝", func(t *testing.T) {
		logTarget, ok := storetest.PickLogPeer(t)
		if !ok {
			t.Skip("没有与主库不同家族的其它数据库可用")
		}
		logTarget.Apply(t, "LOG_SQL_DSN")
		closeMainPool(t)
		if err := InitDB(); err != nil {
			t.Fatalf("日志库独立部署时主库的启动失败: %v", err)
		}
		clearLogDB(t)
		if err := InitLogDB(); err != nil {
			t.Fatalf("日志库独立部署时日志库轨道的启动失败: %v", err)
		}
		closeLogPool(t)

		logScript := startupScriptPath(t, logTarget.Kind, dbschema.TrackLog)
		logStored, logRewritten := initScriptChecksum(t, logTarget.Kind, dbschema.TrackLog), rewrittenChecksum(t, logScript)
		useStartupScripts(t, rewrittenStartupScripts(logScript))
		err := InitLogDB()
		if !errors.Is(err, dbschema.ErrChecksumMismatch) {
			t.Fatalf("日志库轨道的脚本被改写之后主节点启动返回 %v, want 包装 dbschema.ErrChecksumMismatch 的错误", err)
		}
		requireErrorContains(t, err, "迁移日志库失败", "log 轨道", "版本 1（init）",
			"在库里的校验和是 "+logStored, "在程序里是 "+logRewritten)
		closeLogPool(t)

		bootAsSlave(t)
		err = InitLogDB()
		if !errors.Is(err, dbschema.ErrChecksumMismatch) {
			t.Fatalf("日志库轨道的脚本被改写之后从节点启动返回 %v, want 包装 dbschema.ErrChecksumMismatch 的错误", err)
		}
		requireErrorContains(t, err, "从节点核对版本未通过", "log 轨道", "版本 1（init）")
		if strings.Contains(err.Error(), "main 轨道") {
			t.Errorf("日志库独立部署时 InitLogDB 只核对日志库轨道，错误里却提到主库轨道：%v", err)
		}
	})
}
