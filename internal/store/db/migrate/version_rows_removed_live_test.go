package dbmigrate

import (
	"fmt"
	"testing"

	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上固定「被删掉的表不由启动重建」与它的运维办法：版本行齐全的库里删掉一张应用表之后，再次启动不执行
// 任何版本，这张表不会被建回来；删掉两条轨道的全部版本行之后重启，库里已有应用表而没有版本行，按存量库打基线，对账
// 迁移把表补齐，结构与全新安装相同。

// droppedTable 是用例里删掉的那张应用表。
const droppedTable = "top_ups"

// TestLiveDroppedTableRebuiltAfterVersionRowsRemoved 是版本行齐全的库里删掉了一张应用表。再次启动时没有需要执行的
// 版本，启动不发出任何语句，这张表仍然不在；删掉两条轨道的全部版本行之后重启，两条轨道都被判定为存量库，对账迁移
// 执行一次把表补齐，七个数据版本重新执行一次，结构与全新安装相同，版本行是存量库升级之后的版本行。
func TestLiveDroppedTableRebuiltAfterVersionRowsRemoved(t *testing.T) {
	canonical := canonicalMainStructure(t)
	target := storetest.Boot(t)
	bootAsMaster(t)
	handle := openBootHandle(t, target)
	kind := handle.Kind()
	if err := handle.Exec("DROP TABLE ?", clause.Table{Name: droppedTable}).Error; err != nil {
		t.Fatalf("删除表 %s 失败: %v", droppedTable, err)
	}
	closeMainPool(t)

	second := bootAsMasterWithTrace(t)
	if err := InitDB(); err != nil {
		t.Fatalf("删掉一张应用表之后的启动失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("删掉一张应用表之后 InitLogDB 失败: %v", err)
	}
	assertExecutedNothing(t, second.statements(), second.sysLines())
	if handle.Migrator().HasTable(droppedTable) {
		t.Errorf("版本行齐全的库里删掉的表 %s 被再次启动建了回来", droppedTable)
	}

	// 删掉两条轨道的全部版本行之后重启。
	closeMainPool(t)
	if err := handle.Exec("DELETE FROM ?", clause.Table{Name: dbschema.MigrationsTable}).Error; err != nil {
		t.Fatalf("删除版本表的全部版本行失败: %v", err)
	}
	rebuilt := bootAsMasterWithTrace(t)
	if err := InitDB(); err != nil {
		t.Fatalf("删掉全部版本行之后的启动失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("删掉全部版本行之后 InitLogDB 失败: %v", err)
	}
	logs := rebuilt.sysLines()
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		if got := countLines(logs, fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为存量库", track)); got != 1 {
			t.Errorf("删掉全部版本行之后启动应把 %s 轨道判定为存量库，这样的日志 = %d 条, want 1 条；系统日志：%q", track, got, logs)
		}
		if got := countLines(logs, fmt.Sprintf("迁移：%s 轨道的版本 2（%s）开始", track, reconcileLegacyName)); got != 1 {
			t.Errorf("删掉全部版本行之后启动时 %s 轨道的对账迁移开始了 %d 次, want 1 次", track, got)
		}
	}
	for _, version := range dataVersions() {
		if got := countLines(logs, versionStartLine(version)); got != 1 {
			t.Errorf("删掉全部版本行之后启动时数据版本 %s 轨道的版本 %d（%s）开始了 %d 次, want 1 次",
				version.Track, version.Number, version.Name, got)
		}
	}
	if !handle.Migrator().HasTable(droppedTable) {
		t.Errorf("删掉全部版本行之后启动没有把表 %s 建回来", droppedTable)
	}
	assertVersionRows(t, handle, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
	assertSameStructure(t, "补齐之后的结构与全新安装的结构", canonical, readAppStructure(t, handle.DB, kind))
}
