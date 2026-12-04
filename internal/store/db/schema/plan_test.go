package dbschema

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// noopMigration 是登记给测试用的空迁移函数。
func noopMigration(Context) error { return nil }

// samplePlan 用测试数据目录里的示例脚本与 goVersions 构造一个计划；构造失败时判测试失败。
func samplePlan(t *testing.T, goVersions ...GoVersion) *Plan {
	t.Helper()
	plan, err := NewPlan(os.DirFS("testdata/scripts"), goVersions)
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	return plan
}

// describe 把一条轨道上的版本写成 "编号:名称:种类" 的清单。
func describe(versions []Version) []string {
	out := make([]string, len(versions))
	for i, v := range versions {
		out[i] = fmt.Sprintf("%d:%s:%s", v.Number, v.Name, v.Kind)
	}
	return out
}

// sampleMain 是测试数据目录里 main 轨道上两个 SQL 版本的清单。
var sampleMain = []string{"1:sample_init:schema_sql", "2:sample_guarded:schema_sql"}

// sampleLog 是测试数据目录里 log 轨道上 SQL 版本的清单。
var sampleLog = []string{"1:sample_init:schema_sql"}

// TestNewPlanMergesSQLAndGo 核对 NewPlan 把脚本与 Go 迁移合并成每个数据库种类、每条轨道上的版本序列。
func TestNewPlanMergesSQLAndGo(t *testing.T) {
	plan := samplePlan(t,
		GoVersion{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, LegacyOnly: true, Run: noopMigration},
		GoVersion{Track: TrackMain, Number: 4, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: noopMigration},
		GoVersion{Track: TrackLog, Number: 2, Name: "log_backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeNo, Run: noopMigration},
	)
	wantMain := append(slices.Clone(sampleMain), "3:reconcile:schema_go", "4:backfill:data_batch")
	wantLog := append(slices.Clone(sampleLog), "2:log_backfill:data_tx")
	for _, kind := range allKinds {
		if got := describe(plan.Versions(kind, TrackMain)); !slices.Equal(got, wantMain) {
			t.Errorf("%s 库的 main 轨道：%v, want %v", kind, got, wantMain)
		}
		if got := describe(plan.Versions(kind, TrackLog)); !slices.Equal(got, wantLog) {
			t.Errorf("%s 库的 log 轨道：%v, want %v", kind, got, wantLog)
		}
		main := plan.Versions(kind, TrackMain)
		for _, v := range main[:2] {
			if v.Script == nil || v.Run != nil || v.Checksum != v.Script.Checksum || v.LegacyOnly || v.LegacyMarker != "" {
				t.Errorf("%s 库 main 轨道的版本 %d：SQL 版本的字段不对：%+v", kind, v.Number, v)
			}
		}
		reconcile, backfill := main[2], main[3]
		if reconcile.Run == nil || reconcile.Script != nil || reconcile.Checksum != ChecksumPlaceholder || !reconcile.LegacyOnly || reconcile.LegacyMarker != "" {
			t.Errorf("%s 库 main 轨道的版本 3：%+v", kind, reconcile)
		}
		if backfill.Run == nil || backfill.Checksum != ChecksumPlaceholder || backfill.LegacyMarker != "data_migration.backfill" || backfill.LegacyOnly {
			t.Errorf("%s 库 main 轨道的版本 4：%+v", kind, backfill)
		}
	}
	if got := plan.Versions(dialect.SQLite, TrackLog)[1].RollbackSafe; got {
		t.Errorf("log 轨道的版本 2 声明的是 RollbackSafeNo，计划里是 %v", got)
	}
}

// TestNewPlanRejectsRegistrations 是登记 Go 迁移时的反例：字段缺失、取值无效、版本号重复或不连续、
// 与脚本重复。rollback_safe 没有声明时错误包装 ErrRollbackSafeUnset。
func TestNewPlanRejectsRegistrations(t *testing.T) {
	base := GoVersion{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, Run: noopMigration}
	with := func(change func(*GoVersion)) []GoVersion {
		v := base
		change(&v)
		return []GoVersion{v}
	}
	data := func(v *GoVersion) { v.Kind = KindDataBatch }
	cases := []struct {
		name     string
		versions []GoVersion
		want     string
		is       error
	}{
		{"轨道无效", with(func(v *GoVersion) { v.Track = "other" }), "不是 main 或 log", nil},
		{"版本号是 0", with(func(v *GoVersion) { v.Number = 0 }), "版本号从 1 起", nil},
		{"名称有大写字母", with(func(v *GoVersion) { v.Name = "Reconcile" }), "名称只能由", nil},
		{"名称以数字开头", with(func(v *GoVersion) { v.Name = "1reconcile" }), "名称只能由", nil},
		{"名称带短横线", with(func(v *GoVersion) { v.Name = "reconcile-legacy" }), "名称只能由", nil},
		{"没有迁移函数", with(func(v *GoVersion) { v.Run = nil }), "没有迁移函数", nil},
		{"种类是结构 SQL", with(func(v *GoVersion) { v.Kind = KindSchemaSQL }), "Go 迁移的种类只能是", nil},
		{"种类无效", with(func(v *GoVersion) { v.Kind = "data" }), "版本种类", nil},
		{"rollback_safe 没有声明", with(func(v *GoVersion) { v.RollbackSafe = RollbackSafeUnset }), "取 RollbackSafeYes 或 RollbackSafeNo", ErrRollbackSafeUnset},
		{"结构 Go 版本带旧标记", with(func(v *GoVersion) { v.LegacyMarker = "data_migration.x" }), "只有数据版本可以有旧标记", nil},
		{"旧标记不是完整的键名", with(func(v *GoVersion) { data(v); v.LegacyMarker = "backfill" }), "不是完整的 data_migration.* 键名", nil},
		{"旧标记只有前缀", with(func(v *GoVersion) { data(v); v.LegacyMarker = "data_migration." }), "不是完整的 data_migration.* 键名", nil},
		{"两个版本对应同一个旧标记", []GoVersion{
			{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: noopMigration},
			{Track: TrackLog, Number: 2, Name: "log_backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: noopMigration},
		}, "已经对应", nil},
		{"版本号重复", []GoVersion{base, {Track: TrackMain, Number: 3, Name: "other", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, Run: noopMigration}}, "版本号重复", nil},
		{"与 SQL 脚本是同一个版本", with(func(v *GoVersion) { v.Number = 2 }), "有两种实现", nil},
		{"版本号不连续", with(func(v *GoVersion) { v.Number = 4 }), "版本号不连续：期望版本 3，实际是版本 4", nil},
		{"log 轨道缺少版本 1", with(func(v *GoVersion) { v.Track = TrackLog; v.Number = 4 }), "的轨道 log 的版本号不连续：期望版本 2，实际是版本 4", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewPlan(os.DirFS("testdata/scripts"), c.versions)
			switch {
			case err == nil:
				t.Fatalf("登记被接受，期望报错 %q", c.want)
			case c.is != nil && !errors.Is(err, c.is):
				t.Fatalf("报错 %v, want 包装 %v", err, c.is)
			case !strings.Contains(err.Error(), c.want):
				t.Fatalf("报错 %q, want 含 %q", err, c.want)
			}
		})
	}
}

// TestNewPlanRejectsScriptGaps 是只有脚本时版本号也必须连续：跳号与缺少版本 1 都是错误。
func TestNewPlanRejectsScriptGaps(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"main 轨道跳号", map[string]string{
			"sqlite/main/0001_init.sql":  script("true", "CREATE TABLE a (x int)"),
			"sqlite/main/0003_later.sql": script("true", "CREATE TABLE IF NOT EXISTS b (x int)"),
		}, "sqlite 库的轨道 main 的版本号不连续：期望版本 2，实际是版本 3"},
		{"log 轨道缺少版本 1", map[string]string{
			"mysql/log/0002_later.sql": script("true", "CREATE TABLE IF NOT EXISTS b (x int)"),
		}, "mysql 库的轨道 log 的版本号不连续：期望版本 1，实际是版本 2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for p, body := range c.files {
				files[p] = &fstest.MapFile{Data: []byte(body)}
			}
			_, err := NewPlan(files, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("报错 %v, want 含 %q", err, c.want)
			}
		})
	}
}

// TestNewPlanRejectsKindNameMismatch 是种类目录里的脚本覆盖家族目录里的脚本时，同一个版本号在各个
// 数据库上的名称必须相同；回退到家族目录的那一份不算另一种名称。
func TestNewPlanRejectsKindNameMismatch(t *testing.T) {
	good := fstest.MapFS{
		"postgres/main/0001_init.sql": &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE a (x int)"))},
		"kingbase/main/0001_init.sql": &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE a (x int, y int)"))},
	}
	if _, err := NewPlan(good, nil); err != nil {
		t.Fatalf("同名覆盖被拒绝：%v", err)
	}
	bad := fstest.MapFS{
		"postgres/main/0001_init.sql":   &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE a (x int)"))},
		"kingbase/main/0001_init.sql":   &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE a (x int)"))},
		"opengauss/main/0001_other.sql": &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE a (x int)"))},
	}
	_, err := NewPlan(bad, nil)
	if err == nil || !strings.Contains(err.Error(), "名称不同") {
		t.Fatalf("不同名的覆盖：报错 %v, want 含「名称不同」", err)
	}
}

// TestVerifyApplied 核对版本行与程序里的版本的比较：校验和、名称、库里多出的版本，基线行不参与比较。
func TestVerifyApplied(t *testing.T) {
	versions := samplePlan(t).Versions(dialect.PostgreSQL, TrackMain)
	init, guarded := versions[0], versions[1]
	matching := []Applied{
		{Version: init.Number, Name: init.Name, Checksum: init.Checksum, RollbackSafe: true},
		{Version: guarded.Number, Name: guarded.Name, Checksum: guarded.Checksum, RollbackSafe: false},
	}
	baseline := Applied{Version: BaselineVersion, Name: BaselineName, Checksum: ChecksumPlaceholder, RollbackSafe: true}
	zero := strings.Repeat("0", 64)
	cases := []struct {
		name    string
		applied []Applied
		want    string
		is      error
	}{
		{"一致", matching, "", nil},
		{"基线行不参与比较", append(slices.Clone(matching), baseline), "", nil},
		{"校验和不一致", []Applied{matching[0], {Version: 2, Name: guarded.Name, Checksum: zero, RollbackSafe: false}}, zero + "，在程序里是 " + guarded.Checksum, ErrChecksumMismatch},
		{"名称不一致", []Applied{matching[0], {Version: 2, Name: "renamed", Checksum: guarded.Checksum, RollbackSafe: false}}, "在库里是 renamed，在程序里是 sample_guarded", ErrNameMismatch},
		{"多出向后兼容的版本", append(slices.Clone(matching), Applied{Version: 7, Name: "later", Checksum: ChecksumPlaceholder, RollbackSafe: true}), "", nil},
		{"多出不向后兼容的版本", append(slices.Clone(matching), Applied{Version: 7, Name: "later", Checksum: ChecksumPlaceholder, RollbackSafe: false}), "版本 7（later）没有声明为 rollback_safe", ErrUnknownVersion},
		{"多出不向后兼容的版本与基线行", append(slices.Clone(matching), baseline, Applied{Version: 7, Name: "later", RollbackSafe: false}), "版本 7（later）没有声明为 rollback_safe", ErrUnknownVersion},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := VerifyApplied(versions, c.applied)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("版本行被拒绝：%v", err)
			case c.want != "" && err == nil:
				t.Fatalf("版本行被接受，期望报错 %q", c.want)
			case c.want != "" && (!strings.Contains(err.Error(), c.want) || !errors.Is(err, c.is)):
				t.Fatalf("报错 %v, want 含 %q 并包装 %v", err, c.want, c.is)
			}
		})
	}
}

// TestJudgeLegacy 核对全新库与存量库的判定：应用表清单里任何一张表存在就是存量库。
func TestJudgeLegacy(t *testing.T) {
	existing := map[string]bool{"options": true}
	lookup := func(table string) (bool, error) { return existing[table], nil }
	if legacy, err := judgeLegacy([]string{"options", "users"}, lookup); err != nil || !legacy {
		t.Errorf("options 表存在：legacy = %v, err = %v, want true", legacy, err)
	}
	if legacy, err := judgeLegacy([]string{"users", "channels"}, lookup); err != nil || legacy {
		t.Errorf("清单里的表都不存在：legacy = %v, err = %v, want false", legacy, err)
	}
	if legacy, err := judgeLegacy(nil, lookup); err != nil || legacy {
		t.Errorf("清单为空：legacy = %v, err = %v, want false", legacy, err)
	}
	_, err := judgeLegacy([]string{"users"}, func(string) (bool, error) { return false, errors.New("查询失败") })
	if err == nil || !strings.Contains(err.Error(), "确认应用表 users 是否存在失败") {
		t.Errorf("查询出错时没有报错：%v", err)
	}
}

// TestBaselineRows 核对存量库打基线时要写的版本行：基线行、版本 1 的行与旧标记对应的数据版本的行。
func TestBaselineRows(t *testing.T) {
	plan := samplePlan(t,
		GoVersion{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, LegacyOnly: true, Run: noopMigration},
		GoVersion{Track: TrackMain, Number: 4, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: noopMigration},
		GoVersion{Track: TrackMain, Number: 5, Name: "tidy", Kind: KindDataTx, RollbackSafe: RollbackSafeNo, Run: noopMigration},
	)
	versions := plan.Versions(dialect.SQLite, TrackMain)
	now := time.Unix(1_700_000_000, 0)
	summary := func(rows []rowValue) []string {
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = fmt.Sprintf("%d:%s:%s:%v:%d", row.version, row.name, row.checksum, row.rollbackSafe, row.appliedAt)
		}
		return out
	}
	init := versions[0]
	want := []string{
		fmt.Sprintf("0:baseline:%s:true:%d", ChecksumPlaceholder, now.Unix()),
		fmt.Sprintf("1:%s:%s:true:%d", init.Name, init.Checksum, now.Unix()),
	}
	for _, c := range []struct {
		name    string
		markers []string
		want    []string
	}{
		{"没有任何标记", nil, want},
		{"标记对应别的版本", []string{"data_migration.other"}, want},
		{"标记对应版本 4", []string{"data_migration.other", "data_migration.backfill"}, append(slices.Clone(want), fmt.Sprintf("4:backfill:%s:true:%d", ChecksumPlaceholder, now.Unix()))},
	} {
		rows, err := baselineRows(TrackMain, versions, c.markers, now)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if got := summary(rows); !slices.Equal(got, c.want) {
			t.Errorf("%s：%v, want %v", c.name, got, c.want)
		}
	}
	if _, err := baselineRows(TrackMain, nil, nil, now); err == nil {
		t.Errorf("没有版本 1 的轨道应当报错")
	}
}

// TestMissingVersions 核对一条轨道上程序里有、版本表里没有行的版本：全新库、存量库（带基线行与旧标记对应的
// 版本行）、库里多出版本、只有一部分版本行的情形，结果都按版本号从小到大给出，基线行与多出的版本不在结果里。
func TestMissingVersions(t *testing.T) {
	plan := samplePlan(t,
		GoVersion{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, LegacyOnly: true, Run: noopMigration},
		GoVersion{Track: TrackMain, Number: 4, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: noopMigration},
		GoVersion{Track: TrackMain, Number: 5, Name: "tidy", Kind: KindDataTx, RollbackSafe: RollbackSafeNo, LegacyMarker: "data_migration.tidy", Run: noopMigration},
	)
	versions := plan.Versions(dialect.SQLite, TrackMain)
	baseline := Applied{Version: BaselineVersion, Name: BaselineName, Checksum: ChecksumPlaceholder, RollbackSafe: true}
	applied := func(numbers ...int) []Applied {
		rows := make([]Applied, 0, len(numbers))
		for _, number := range numbers {
			v := versions[number-1]
			rows = append(rows, Applied{Version: v.Number, Name: v.Name, Checksum: v.Checksum, RollbackSafe: v.RollbackSafe})
		}
		return rows
	}
	withBaseline := func(rows ...Applied) []Applied {
		return append([]Applied{baseline}, rows...)
	}
	extra := Applied{Version: 7, Name: "later", Checksum: ChecksumPlaceholder, RollbackSafe: true}
	cases := []struct {
		name    string
		applied []Applied
		want    []string
	}{
		{"全新库没有任何版本行", nil, []string{"1:sample_init:schema_sql", "2:sample_guarded:schema_sql", "3:reconcile:schema_go", "4:backfill:data_batch", "5:tidy:data_tx"}},
		{"存量库有基线行、版本 1 与全部旧标记对应的版本行", withBaseline(applied(1, 4, 5)...), []string{"2:sample_guarded:schema_sql", "3:reconcile:schema_go"}},
		{"存量库有基线行、版本 1 与一部分旧标记对应的版本行", withBaseline(applied(1, 4)...), []string{"2:sample_guarded:schema_sql", "3:reconcile:schema_go", "5:tidy:data_tx"}},
		{"存量库有基线行与版本 1、没有任何旧标记对应的版本行", withBaseline(applied(1)...), []string{"2:sample_guarded:schema_sql", "3:reconcile:schema_go", "4:backfill:data_batch", "5:tidy:data_tx"}},
		{"库里多出版本", append(applied(1, 2), extra), []string{"3:reconcile:schema_go", "4:backfill:data_batch", "5:tidy:data_tx"}},
		{"库里多出版本、程序里的版本全部已应用", append(withBaseline(applied(1, 2, 3, 4, 5)...), extra), nil},
		{"只有一部分版本行", applied(2), []string{"1:sample_init:schema_sql", "3:reconcile:schema_go", "4:backfill:data_batch", "5:tidy:data_tx"}},
		{"只有基线行", withBaseline(), describe(versions)},
		{"版本行的先后是乱的", applied(4, 1), []string{"2:sample_guarded:schema_sql", "3:reconcile:schema_go", "5:tidy:data_tx"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := MissingVersions(versions, c.applied)
			if c.want == nil && got == nil {
				return
			}
			if !slices.Equal(describe(got), c.want) {
				t.Errorf("缺少的版本 = %v, want %v", describe(got), c.want)
			}
		})
	}
}

// TestHasBaseline 核对基线行的识别：一条轨道的版本行里有版本 0 的行时，这个库是存量库。
func TestHasBaseline(t *testing.T) {
	if !hasBaseline([]Applied{{Version: BaselineVersion}, {Version: 1}}) || hasBaseline([]Applied{{Version: 1}}) || hasBaseline(nil) {
		t.Errorf("hasBaseline 的取值不对：只有版本行里有版本 0 时为 true")
	}
}
