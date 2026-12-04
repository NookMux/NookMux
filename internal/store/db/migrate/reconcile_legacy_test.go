package dbmigrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"reflect"
	"testing"

	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// reconcileKinds 列出执行器支持的六个数据库种类。
var reconcileKinds = []dialect.Kind{dialect.SQLite, dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng}

// describeGoVersion 给出一个登记的 Go 迁移除迁移函数以外的字段，只用于失败信息。
func describeGoVersion(v dbschema.GoVersion) string {
	return fmt.Sprintf("轨道 %s，版本 %d，名称 %s，种类 %s，rollback_safe=%d，只对存量库执行=%t，旧标记 %q，有迁移函数=%t",
		v.Track, v.Number, v.Name, v.Kind, v.RollbackSafe, v.LegacyOnly, v.LegacyMarker, v.Run != nil)
}

// TestReconcileVersionsAreRegistered 核对对账迁移这组登记：两条轨道的版本 2 reconcile_legacy，是只对存量库执行的结构
// 版本，声明 rollback_safe，迁移函数就是对账迁移本身。
func TestReconcileVersionsAreRegistered(t *testing.T) {
	// 版本号与名称写进存量库与全新库的版本表，登记之后不能再改。
	if reconcileLegacyVersion != 2 || reconcileLegacyName != "reconcile_legacy" {
		t.Errorf("对账迁移登记为版本 %d（%s），期望两条轨道的版本 2（reconcile_legacy）", reconcileLegacyVersion, reconcileLegacyName)
	}
	want := []struct {
		track dbschema.Track
		run   func(dbschema.Context) error
	}{
		{track: dbschema.TrackMain, run: reconcileLegacyMain},
		{track: dbschema.TrackLog, run: reconcileLegacyLog},
	}
	got := reconcileVersions()
	if len(got) != len(want) {
		t.Fatalf("对账迁移登记了 %d 个版本，期望 %d 个", len(got), len(want))
	}
	for i, w := range want {
		v := got[i]
		if v.Run == nil || reflect.ValueOf(v.Run).Pointer() != reflect.ValueOf(w.run).Pointer() || v.Track != w.track ||
			v.Number != reconcileLegacyVersion || v.Name != reconcileLegacyName || v.Kind != dbschema.KindSchemaGo ||
			v.RollbackSafe != dbschema.RollbackSafeYes || !v.LegacyOnly || v.LegacyMarker != "" {
			t.Errorf("第 %d 个对账迁移登记为（%s），期望轨道 %s 的版本 %d（%s）：结构版本，声明 rollback_safe，只对存量库执行，迁移函数是对账迁移本身",
				i, describeGoVersion(v), w.track, reconcileLegacyVersion, reconcileLegacyName)
		}
	}
}

// TestGoVersionsBuildPlanWithInitScripts 核对 dbmigrate 登记的全部 Go 迁移与版本 1 脚本合并成一个计划：六个数据库、
// 两条轨道上，版本 1 是脚本 init（校验和是脚本内容的 SHA-256，声明 rollback_safe，在全新库上执行），版本 2 是 Go
// 迁移 reconcile_legacy（校验和是占位值，只对存量库执行，声明 rollback_safe）。
func TestGoVersionsBuildPlanWithInitScripts(t *testing.T) {
	scripts, err := fs.Sub(dbschema.ScriptFS, initScriptRoot)
	if err != nil {
		t.Fatalf("取出内嵌的脚本目录失败: %v", err)
	}
	plan, err := dbschema.NewPlan(scripts, GoVersions())
	if err != nil {
		t.Fatalf("用登记的 Go 迁移与版本 1 脚本构造计划失败: %v", err)
	}
	for _, kind := range reconcileKinds {
		for _, track := range []struct {
			track dbschema.Track
			dir   string
		}{{dbschema.TrackMain, initTrackMain}, {dbschema.TrackLog, initTrackLog}} {
			versions := plan.Versions(kind, track.track)
			if len(versions) < reconcileLegacyVersion {
				t.Fatalf("%s 库的 %s 轨道只有 %d 个版本，至少应有 %d 个", kind, track.track, len(versions), reconcileLegacyVersion)
			}
			raw, err := fs.ReadFile(dbschema.ScriptFS, initScriptPath(t, kind, track.dir))
			if err != nil {
				t.Fatalf("读取 %s 库 %s 轨道的版本 1 脚本失败: %v", kind, track.track, err)
			}
			sum := sha256.Sum256(raw)
			init, reconcile := versions[0], versions[reconcileLegacyVersion-1]
			if init.Number != 1 || init.Name != "init" || init.Kind != dbschema.KindSchemaSQL || !init.RollbackSafe ||
				init.LegacyOnly || init.Checksum != hex.EncodeToString(sum[:]) || init.Run != nil || init.Script == nil {
				t.Errorf("%s 库 %s 轨道的版本 1 =（%s），期望名称 init 的结构脚本，校验和是脚本内容的 SHA-256，声明 rollback_safe",
					kind, track.track, describeVersion(init))
			}
			if reconcile.Number != reconcileLegacyVersion || reconcile.Name != reconcileLegacyName || reconcile.Kind != dbschema.KindSchemaGo ||
				!reconcile.RollbackSafe || !reconcile.LegacyOnly || reconcile.Checksum != dbschema.ChecksumPlaceholder ||
				reconcile.Run == nil || reconcile.Script != nil {
				t.Errorf("%s 库 %s 轨道的版本 %d =（%s），期望对账迁移 %s：Go 实现的结构版本，校验和是占位值，声明 rollback_safe，只对存量库执行",
					kind, track.track, reconcileLegacyVersion, describeVersion(reconcile), reconcileLegacyName)
			}
		}
	}
}

// describeVersion 给出计划里一个版本的字段，只用于失败信息。
func describeVersion(v dbschema.Version) string {
	return fmt.Sprintf("版本 %d，名称 %s，种类 %s，rollback_safe=%t，只对存量库执行=%t，校验和 %s，旧标记 %q，有迁移函数=%t，有脚本=%t",
		v.Number, v.Name, v.Kind, v.RollbackSafe, v.LegacyOnly, v.Checksum, v.LegacyMarker, v.Run != nil, v.Script != nil)
}
