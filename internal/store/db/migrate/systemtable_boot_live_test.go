package dbmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// installPhaseTwoSystemTable 把 handle 所连库里的系统表换成阶段 2 的结构（没有 state 列），并把 tracks 这几条轨道上
// 原有的版本行照原样写入。
func installPhaseTwoSystemTable(t *testing.T, handle *dbstore.Handle, tracks []dbschema.Track) {
	t.Helper()

	kind := handle.Kind()
	rows := make(map[dbschema.Track][]dbschema.Applied, len(tracks))
	for _, track := range tracks {
		applied, exists, err := dbschema.ReadApplied(context.Background(), handle, track)
		if err != nil || !exists {
			t.Fatalf("读取 %s 轨道的版本行失败: %v（版本表存在：%v）", track, err, exists)
		}
		rows[track] = applied
	}
	table := handle.Dialect.Quote(dbschema.MigrationsTable)
	if err := handle.Exec("DROP TABLE " + table).Error; err != nil {
		t.Fatalf("删除系统表失败: %v", err)
	}
	if err := handle.Exec(storetest.PhaseTwoMigrationsTableDDL(kind)).Error; err != nil {
		t.Fatalf("按阶段 2 的结构建出系统表失败: %v", err)
	}
	// rollback_safe 的绑定值：PostgreSQL 系是布尔值，其余数据库上是 1 或 0。
	var safe, unsafe any = 1, 0
	if handle.Dialect.Family() == dialect.FamilyPostgreSQL {
		safe, unsafe = true, false
	}
	now := time.Now().Unix()
	for _, track := range tracks {
		for _, row := range rows[track] {
			value := unsafe
			if row.RollbackSafe {
				value = safe
			}
			if err := handle.Exec("INSERT INTO "+table+
				" (track, version, name, checksum, rollback_safe, applied_at, execution_ms) VALUES (?, ?, ?, ?, ?, ?, ?)",
				string(track), row.Version, row.Name, row.Checksum, value, now, 0).Error; err != nil {
				t.Fatalf("往 %s 轨道写回版本 %d（%s）的版本行失败: %v", track, row.Version, row.Name, err)
			}
		}
	}
}

// TestLiveStartupUpgradesSystemTable 是启动路径上的系统表自升级（六个数据库）：库里的系统表还是阶段 2 的结构（没有
// state 列）时启动，执行器把它升级到当前的结构，原有的版本行都按 done 保留；这次启动不执行任何版本，不对应用表发出
// DDL。之后再启动一次：没有针对系统表的进度日志，不执行任何版本，也不发出 DDL。
func TestLiveStartupUpgradesSystemTable(t *testing.T) {
	tracks := []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	first := recordBoot(t, InitDB)
	if len(first.observed) == 0 {
		t.Fatal("用例前提：全新库上的第一次启动应经执行器下发建表的脚本语句")
	}

	installPhaseTwoSystemTable(t, dbstore.DB, tracks)
	want := make(map[dbschema.Track][]dbschema.Applied, len(tracks))
	for _, track := range tracks {
		rows, _, err := dbschema.ReadApplied(context.Background(), dbstore.DB, track)
		if err != nil {
			t.Fatalf("读取 %s 轨道的版本行失败: %v", track, err)
		}
		want[track] = rows
	}

	closeMainPool(t)
	upgrade := recordBoot(t, InitDB)
	requireSysLog(t, upgrade.sysLines, "迁移：系统表 "+dbschema.MigrationsTable+" 还没有 state 列，升级系统表")
	if len(upgrade.observed) != 0 {
		t.Errorf("系统表自升级的启动执行了版本，执行器下发了语句 %v", upgrade.observed)
	}
	for _, statement := range upgrade.statements {
		if isDDL(statement) {
			t.Errorf("系统表自升级的启动经句柄发出了 DDL：%s", statement)
		}
	}
	for _, line := range upgrade.sysLines {
		if strings.Contains(line, "迁移：") && !strings.Contains(line, "升级系统表") {
			t.Errorf("系统表自升级的启动写了其它进度日志，说明它执行或判定了版本：%s", line)
		}
	}
	for _, track := range tracks {
		rows, exists, err := dbschema.ReadApplied(context.Background(), dbstore.DB, track)
		if err != nil || !exists {
			t.Fatalf("升级之后读取 %s 轨道的版本行失败: %v（版本表存在：%v）", track, err, exists)
		}
		if !slices.Equal(rows, want[track]) {
			t.Errorf("升级之后 %s 轨道的版本行不对：\n 实际 %v\n 期望 %v", track, rows, want[track])
		}
	}

	assertSecondBootIssuesNoDDL(t, InitDB)
}
