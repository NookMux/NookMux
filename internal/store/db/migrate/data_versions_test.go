package dbmigrate

import (
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
	"gorm.io/gorm/clause"
)

// TestDataVersionsRegistration 数据版本的登记：七个数据版本的轨道、版本号、名称、种类、旧标记与
// rollback_safe 声明，以及登记的 Run 是各个数据版本自己的函数。名称与旧标记按完整的字面值核对：
// 存量库打基线时按旧标记的键名找到对应的数据版本，名称写进版本表之后不再改动。
func TestDataVersionsRegistration(t *testing.T) {
	// functionError 是在一个没有任何表的库上执行这个数据版本的函数时，错误信息开头的一段。三个读日志表的
	// 数据版本里，客户端请求头与客户端平台两个先读日志表的主键范围，在空库上的错误相同，它们的函数另按
	// 执行结果区分。
	versions := []struct {
		track         dbschema.Track
		number        int
		name          string
		legacyMarker  string
		functionError string
	}{
		{dbschema.TrackMain, 3, "normalize_emails", "data_migration.email_normalized.v2.done",
			"email normalization backfill failed: 读取表 users 的最小与最大主键失败:"},
		{dbschema.TrackMain, 4, "token_key_prefix", "data_migration.token_key_prefix.v1.done",
			"读取表 tokens 的最小与最大主键失败:"},
		{dbschema.TrackMain, 5, "remove_chat_playground_data", "data_migration.removed_chat_playground.v1.done",
			"remove obsolete option Chats failed:"},
		{dbschema.TrackMain, 6, "remove_multimodal_text_mode", "data_migration.removed_multimodal_text_mode.v1.done",
			"remove obsolete option global.third_party_multimodal_model_id failed:"},
		{dbschema.TrackLog, 3, "log_client_headers", "data_migration.log_client_headers.v1.done",
			"读取表 logs 的最小与最大主键失败:"},
		{dbschema.TrackLog, 4, "log_platforms", "data_migration.log_platform.v4.done",
			"读取表 logs 的最小与最大主键失败:"},
		{dbschema.TrackLog, 5, "log_channel_names", "data_migration.log_channel_names.v1.done",
			"backfillLogChannelNames: query channels failed:"},
	}

	registered := dataVersions()
	if len(registered) != len(versions) {
		t.Fatalf("数据版本的个数 = %d, want %d", len(registered), len(versions))
	}
	for i, want := range versions {
		got := registered[i]
		if got.Track != want.track || got.Number != want.number || got.Name != want.name || got.LegacyMarker != want.legacyMarker {
			t.Errorf("数据版本 %d 登记为 轨道 %s 的版本 %d（%s，旧标记 %s），want 轨道 %s 的版本 %d（%s，旧标记 %s）",
				i+1, got.Track, got.Number, got.Name, got.LegacyMarker, want.track, want.number, want.name, want.legacyMarker)
		}
		if got.Kind != dbschema.KindDataBatch {
			t.Errorf("数据版本 %s 的种类 = %q, want %q", want.name, got.Kind, dbschema.KindDataBatch)
		}
		if got.RollbackSafe != dbschema.RollbackSafeYes {
			t.Errorf("数据版本 %s 的 RollbackSafe = %d, want RollbackSafeYes：只回填或清理数据的版本向后兼容", want.name, got.RollbackSafe)
		}
		if got.LegacyOnly {
			t.Errorf("数据版本 %s 不应设 LegacyOnly：全新库上同样执行", want.name)
		}

		// 登记的 Run 在一个没有任何表的库上执行，出错的位置写明它是哪一个数据版本的函数。
		if got.Run == nil {
			t.Fatalf("数据版本 %s 没有登记迁移函数", want.name)
		}
		handle := openMemoryHandle(t)
		err := got.Run(newTestContext(handle, handle))
		if err == nil || !strings.HasPrefix(err.Error(), want.functionError) {
			t.Errorf("数据版本 %s 登记的函数返回 %v, want 以 %q 开头的错误", want.name, err, want.functionError)
		}
	}

	// 客户端请求头与客户端平台两个数据版本登记的 Run 各是自己的函数：同一条历史日志上，前者把 Other JSON 里的
	// 请求头写进专用列，后者只识别客户端平台。
	for _, tc := range []struct {
		name         string
		run          func(dbschema.Context) error
		wantOther    string
		wantPlatform string
	}{
		{"log_client_headers", dataVersionRun(t, "log_client_headers"), `{"model_ratio":1.5}`, ""},
		{"log_platforms", dataVersionRun(t, "log_platforms"), legacyHeaderOther, "claude-code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := openLogContext(t, true)
			// 历史日志的三个请求头还在 Other JSON 里，ua 列另有一个取值供客户端平台的识别使用。
			insertLogs(t, ctx.DB(), 1, 1, func(id int) logstore.Log {
				return logstore.Log{Id: id, UserId: 1, Type: logstore.LogTypeConsume, Other: legacyHeaderOther, Ua: "claude-cli/2.1.0 (external, cli)"}
			})
			requireNoError(t, tc.run(ctx))
			var row struct {
				Other    string `gorm:"column:other"`
				Platform string `gorm:"column:platform"`
			}
			if err := ctx.DB().Model(&logstore.Log{}).Select("?, ?", clause.Column{Name: "other"}, clause.Column{Name: "platform"}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}).Scan(&row).Error; err != nil {
				t.Fatalf("读回日志失败: %v", err)
			}
			if row.Other != tc.wantOther || row.Platform != tc.wantPlatform {
				t.Errorf("数据版本 %s 登记的函数执行之后日志的 Other = %s、platform = %q, want %s 与 %q",
					tc.name, row.Other, row.Platform, tc.wantOther, tc.wantPlatform)
			}
		})
	}
}

// dataVersionRun 给出名称为 name 的数据版本登记的迁移函数。
func dataVersionRun(t *testing.T, name string) func(dbschema.Context) error {
	t.Helper()

	for _, version := range dataVersions() {
		if version.Name == name {
			return version.Run
		}
	}
	t.Fatalf("没有名称为 %s 的数据版本", name)
	return nil
}

// TestGoVersionsRegistersDataVersionsOnce GoVersions 返回的登记里，七个数据版本各出现一次，同一条轨道上
// 没有版本号相同的两个版本。
func TestGoVersionsRegistersDataVersionsOnce(t *testing.T) {
	registered := GoVersions()
	for _, data := range dataVersions() {
		count := 0
		for _, version := range registered {
			if version.Track == data.Track && version.Number == data.Number {
				if version.Name != data.Name {
					t.Errorf("轨道 %s 的版本 %d 在 GoVersions 里是 %s，在数据版本的登记里是 %s", data.Track, data.Number, version.Name, data.Name)
				}
				count++
			}
		}
		if count != 1 {
			t.Errorf("数据版本 %s（轨道 %s 的版本 %d）在 GoVersions 里出现了 %d 次, want 1 次", data.Name, data.Track, data.Number, count)
		}
	}
	type versionKey struct {
		track  dbschema.Track
		number int
	}
	seen := map[versionKey]bool{}
	for _, version := range registered {
		key := versionKey{version.Track, version.Number}
		if seen[key] {
			t.Errorf("轨道 %s 的版本 %d 在 GoVersions 里登记了两次", version.Track, version.Number)
		}
		seen[key] = true
		if !slices.Contains([]dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}, version.Track) {
			t.Errorf("GoVersions 里版本 %d（%s）的轨道是 %q，不是 main 或 log", version.Number, version.Name, version.Track)
		}
	}
}
