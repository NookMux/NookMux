package dbmigrate

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上验证数据版本经启动路径由执行器执行（TestLiveDataVersionsRunOnceOnStartup），以及数据版本执行到
// 一半时启动失败之后的再次启动（TestLiveDataVersionRunsFullyAfterFailedStartup）：
//   - 存量库里没有旧标记时，七个数据版本（主库轨道的版本 3 到 6、日志库轨道的版本 3 到 5）各执行一次；再次启动
//     不再执行任何版本；
//   - 存量库里带着全部旧标记时数据版本不执行，打基线时直接记为已应用；主节点每次启动在迁移之前读出一次旧标记，
//     读出的标记只在打基线时用来决定哪些数据版本记为已应用，标记行留在 options 表里，不写入；
//     表里还有没有对应数据版本的旧标记时，迁移每判定出一条存量库轨道就为它记一条日志，同一次迁移里每个键只记
//     一条；
//   - 数据版本执行到一半时启动失败：已经提交的批次保留，这个版本没有版本行；再次启动时它从头完整执行一次。
// 日志库与主库同库、日志库独立部署两种部署各验证一遍。

// orphanLegacyMarker 是旧版本程序留下、没有对应数据版本的旧标记。
const orphanLegacyMarker = "data_migration.email_normalized.v1.done"

// removedStartupOptionKeys 是启动时数据版本会删掉的配置行：聊天广场的三个配置键，与第三方多模态转文本的第一个配置键。
var removedStartupOptionKeys = slices.Concat(removedChatPlaygroundOptionKeys, removedThirdPartyMultimodalOptionKeys[:1])

// legacyMarkerKeys 给出七个数据版本各自对应的旧标记键，先后与 dataVersions 相同。
func legacyMarkerKeys() []string {
	keys := make([]string, 0, len(dataVersions()))
	for _, version := range dataVersions() {
		keys = append(keys, version.LegacyMarker)
	}
	return keys
}

// startupDataVersionSeed 记下写入的待处理数据里断言时要按主键读回的两行：渠道与带着旧请求头的历史日志。
type startupDataVersionSeed struct {
	channelID   int
	legacyLogID int
}

// seedStartupDataVersionWork 在升级之前的存量库上写入七个数据版本各自要处理的数据：main 是主库句柄，logs 是日志
// 句柄（日志库与主库同库时是同一个句柄）。
//   - normalize_emails：用户 startupLegacyUser 的邮箱还不是规范形式；
//   - token_key_prefix：一把不带密钥前缀的令牌；
//   - remove_chat_playground_data：聊天广场的三个配置行，setting 里带着 sidebar_modules 的用户 startupSidebarUser；
//   - remove_multimodal_text_mode：第三方多模态转文本的一个配置行，设置里留着图片自动转地址开关的渠道 startupChannelName；
//   - log_client_headers 与 log_platforms：三个请求头还在 Other JSON 里的一条历史日志；
//   - log_channel_names：渠道名为空的两条历史日志，渠道是主库的渠道 startupChannelName。
func seedStartupDataVersionWork(t *testing.T, main, logs *dbstore.Handle) startupDataVersionSeed {
	t.Helper()

	insertLegacyRow(t, main.DB, "users", map[string]any{
		"username": startupLegacyUser, "password": "placeholder", "email": startupLegacyEmail,
	})
	if err := main.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id": 1, "key": startupLegacyTokenKey, "name": "legacy", "status": 1,
		"expired_time": -1, "created_time": 1793160000, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入不带前缀的令牌失败: %v", err)
	}
	insertLegacyRow(t, main.DB, "users", map[string]any{
		"username": startupSidebarUser, "password": "placeholder",
		"setting": `{"sidebar_modules":["chat"],"theme":"dark"}`,
	})
	if err := main.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": startupChannelName, "settings": `{"image_auto_convert_to_url":true}`,
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	var channelIDs []int
	if err := main.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: startupChannelName}).Pluck("id", &channelIDs).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", startupChannelName, err)
	}
	if len(channelIDs) != 1 {
		t.Fatalf("名为 %s 的渠道有 %d 个, want 1", startupChannelName, len(channelIDs))
	}
	for _, key := range removedStartupOptionKeys {
		createStartupOptionRow(t, main.DB, key, `{"startup-data-version":1}`)
	}

	seed := startupDataVersionSeed{channelID: channelIDs[0], legacyLogID: seedLegacyHeaderLog(t, logs.DB)}
	for _, createdAt := range []int64{1793160001, 1793160002} {
		seedChannelNameLog(t, logs.DB, seed.channelID, createdAt)
	}
	return seed
}

// seedLegacyMarkers 往主库 options 表写入七个数据版本对应的旧标记，以及一个没有对应数据版本的旧标记。
func seedLegacyMarkers(t *testing.T, main *dbstore.Handle) {
	t.Helper()

	for _, key := range append(legacyMarkerKeys(), orphanLegacyMarker) {
		createStartupOptionRow(t, main.DB, key, "true")
	}
}

// assertDataVersionWorkDone 断言七个数据版本要处理的数据都已经处理完：邮箱是规范形式，令牌 key 带密钥前缀，用户
// setting 与渠道 settings 里的旧设置清掉，待删除的配置行不在了；历史日志的三个请求头写进专用列、识别出客户端平台，
// 两条日志有了渠道名快照。
func assertDataVersionWorkDone(t *testing.T, main, logs *dbstore.Handle, seed startupDataVersionSeed) {
	t.Helper()

	if email := userStringColumnOf(t, main.DB, startupLegacyUser, "email"); email == nil || *email != "startup@example.com" {
		t.Errorf("数据版本 normalize_emails 执行之后用户 %s 的邮箱 = %v, want startup@example.com", startupLegacyUser, email)
	}
	if got := startupTokenKey(t, main.DB); got != "sk-"+startupLegacyTokenKey {
		t.Errorf("数据版本 token_key_prefix 执行之后令牌的 key = %q, want %q", got, "sk-"+startupLegacyTokenKey)
	}
	if setting := userStringColumnOf(t, main.DB, startupSidebarUser, "setting"); setting == nil ||
		strings.Contains(*setting, "sidebar_modules") || !strings.Contains(*setting, `"theme":"dark"`) {
		t.Errorf("数据版本 remove_chat_playground_data 执行之后用户 %s 的 setting = %v, want 去掉 sidebar_modules、其余键保留",
			startupSidebarUser, setting)
	}
	// 图片自动转地址的模式归一到只剩 MCP URL 模式：开关 image_auto_convert_to_url 不在了。
	settings := channelSettingsMap(t, main)
	if _, kept := settings["image_auto_convert_to_url"]; kept {
		t.Errorf("数据版本 remove_multimodal_text_mode 执行之后渠道 %s 的设置 = %v, want 不再带着开关 image_auto_convert_to_url",
			startupChannelName, settings)
	}
	if settings["image_auto_convert_to_url_mode"] != "mcp" {
		t.Errorf("数据版本 remove_multimodal_text_mode 执行之后渠道 %s 的设置 = %v, want image_auto_convert_to_url_mode 为 mcp",
			startupChannelName, settings)
	}
	assertRemovedOptionKeys(t, main, false)

	assertHeaderLogBackfilled(t, logs.DB, seed.legacyLogID)
	if got := countChannelNameSnapshots(t, logs.DB, seed.channelID, startupChannelName); got != 2 {
		t.Errorf("数据版本 log_channel_names 执行之后渠道名快照为 %q 的日志 = %d 条, want 2 条", startupChannelName, got)
	}
}

// assertDataVersionWorkUntouched 断言七个数据版本要处理的数据原样不动：数据版本没有执行过。
func assertDataVersionWorkUntouched(t *testing.T, main, logs *dbstore.Handle, seed startupDataVersionSeed) {
	t.Helper()

	if email := userStringColumnOf(t, main.DB, startupLegacyUser, "email"); email == nil || *email != startupLegacyEmail {
		t.Errorf("数据版本没有执行，用户 %s 的邮箱 = %v, want 原样 %s", startupLegacyUser, email, startupLegacyEmail)
	}
	if got := startupTokenKey(t, main.DB); got != startupLegacyTokenKey {
		t.Errorf("数据版本没有执行，令牌的 key = %q, want 原样 %q", got, startupLegacyTokenKey)
	}
	if setting := userStringColumnOf(t, main.DB, startupSidebarUser, "setting"); setting == nil || !strings.Contains(*setting, "sidebar_modules") {
		t.Errorf("数据版本没有执行，用户 %s 的 setting = %v, want 仍带着 sidebar_modules", startupSidebarUser, setting)
	}
	if settings := channelSettingsMap(t, main); settings["image_auto_convert_to_url"] != true {
		t.Errorf("数据版本没有执行，渠道 %s 的设置 = %v, want 仍带着开关 image_auto_convert_to_url", startupChannelName, settings)
	}
	assertRemovedOptionKeys(t, main, true)

	assertHeaderLogUntouched(t, logs.DB, seed.legacyLogID)
	if got := countChannelNameSnapshots(t, logs.DB, seed.channelID, ""); got != 2 {
		t.Errorf("数据版本没有执行，渠道名快照为空的日志 = %d 条, want 2 条", got)
	}
}

// channelSettingsMap 读回名为 startupChannelName 的渠道的设置，按 JSON 对象解析。
func channelSettingsMap(t *testing.T, main *dbstore.Handle) map[string]any {
	t.Helper()

	settings := channelSettingsOf(t, main.DB)
	parsed := map[string]any{}
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		t.Fatalf("渠道 %s 的设置 %q 不是 JSON 对象: %v", startupChannelName, settings, err)
	}
	return parsed
}

// assertRemovedOptionKeys 断言数据版本要删除的配置行在 main 的 options 表里存在（present 为 true）或不存在。
func assertRemovedOptionKeys(t *testing.T, main *dbstore.Handle, present bool) {
	t.Helper()

	stored := storedOptionKeys(t, main.DB)
	for _, key := range removedStartupOptionKeys {
		if stored[key] != present {
			action := "已经删掉"
			if present {
				action = "保留"
			}
			t.Errorf("options 表里的配置行 %s 存在 = %v, want 数据版本%s它", key, stored[key], action)
		}
	}
}

// assertMarkerRowsKept 断言七个数据版本对应的旧标记与没有对应数据版本的旧标记都还在 main 的 options 表里。
func assertMarkerRowsKept(t *testing.T, main *dbstore.Handle) {
	t.Helper()

	stored := storedOptionKeys(t, main.DB)
	for _, key := range append(legacyMarkerKeys(), orphanLegacyMarker) {
		if !stored[key] {
			t.Errorf("启动之后 options 表里的旧标记 %s 不在了", key)
		}
	}
}

// assertDataVersionProgress 断言一段启动的系统日志里数据版本的执行情况：tracks 各条轨道上的数据版本，有旧标记时
// 一次都没有开始，没有旧标记时各开始一次；对没有对应数据版本的旧标记 orphanLegacyMarker 写了 orphanNotes 条日志，
// 其它旧标记没有日志。
func assertDataVersionProgress(t *testing.T, lines []string, tracks []dbschema.Track, markers bool, orphanNotes int) {
	t.Helper()

	for _, version := range dataVersions() {
		if !slices.Contains(tracks, version.Track) {
			continue
		}
		want := 1
		if markers {
			want = 0
		}
		if got := countLines(lines, versionStartLine(version)); got != want {
			t.Errorf("数据版本 %s 轨道的版本 %d（%s）开始了 %d 次, want %d 次；系统日志：%q", version.Track, version.Number, version.Name, got, want, lines)
		}
	}
	if got := countLines(lines, "存量库里的旧标记 "+orphanLegacyMarker+" 没有对应的数据版本"); got != orphanNotes {
		t.Errorf("没有对应数据版本的旧标记 %s 的日志 = %d 条, want %d 条；系统日志：%q", orphanLegacyMarker, got, orphanNotes, lines)
	}
	for _, line := range lines {
		if strings.Contains(line, "存量库里的旧标记") && !strings.Contains(line, orphanLegacyMarker) {
			t.Errorf("有对应数据版本的旧标记不应记日志，系统日志里有：%s", line)
		}
	}
}

// TestLiveDataVersionsRunOnceOnStartup 是存量库（不带版本表）里留着七个数据版本各自要处理的数据。存量库里没有
// 旧标记时，主节点启动经执行器把七个数据版本各执行一次，待处理的数据全部处理完，两条轨道留下存量库升级之后的
// 版本行；再次启动不执行任何版本。存量库里带着全部旧标记时，数据版本不执行，待处理的数据原样不动，版本行同样
// 齐全（打基线时直接记为已应用），标记行留在 options 表里。
func TestLiveDataVersionsRunOnceOnStartup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		markers bool
	}{
		{name: "存量库里没有旧标记"},
		{name: "存量库里带着全部旧标记", markers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("日志库与主库同库", func(t *testing.T) {
				openLegacyStartupDB(t)
				seed := seedStartupDataVersionWork(t, dbstore.DB, dbstore.DB)
				if tc.markers {
					seedLegacyMarkers(t, dbstore.DB)
				}
				closeMainPool(t)
				boot := bootAsMasterWithTrace(t)
				if err := InitDB(); err != nil {
					t.Fatalf("存量库上的启动失败: %v", err)
				}
				if err := InitLogDB(); err != nil {
					t.Fatalf("日志库与主库同库时 InitLogDB 失败: %v", err)
				}
				kind := dbstore.DB.Kind()
				logs := boot.sysLines()

				// 两条轨道都在这一次启动里判定为存量库，旧标记的日志每个键只记一条。
				orphanNotes := 0
				if tc.markers {
					orphanNotes = 1
				}
				assertDataVersionProgress(t, logs, []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}, tc.markers, orphanNotes)
				assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
				assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
				if tc.markers {
					assertDataVersionWorkUntouched(t, dbstore.DB, dbstore.DB, seed)
					assertMarkerRowsKept(t, dbstore.DB)
				} else {
					assertDataVersionWorkDone(t, dbstore.DB, dbstore.DB, seed)
				}

				assertSecondBootIssuesNoDDL(t, InitDB)
				if err := InitLogDB(); err != nil {
					t.Fatalf("日志库与主库同库时第二次 InitLogDB 失败: %v", err)
				}
				if tc.markers {
					assertDataVersionWorkUntouched(t, dbstore.DB, dbstore.LOG_DB, seed)
					assertMarkerRowsKept(t, dbstore.DB)
				} else {
					assertDataVersionWorkDone(t, dbstore.DB, dbstore.LOG_DB, seed)
				}
			})

			t.Run("日志库独立部署", func(t *testing.T) {
				logTarget, ok := storetest.PickLogPeer(t)
				if !ok {
					t.Skip("没有与主库不同家族的其它数据库可用")
				}
				// 日志库独立部署的存量库：主库是旧版本程序建出的库，日志库只有旧版本程序建出的 logs 表。
				// LOG_SQL_DSN 在 openLegacyStartupDB 之后写入：它里面的 storetest.Boot 把 LOG_SQL_DSN 置空。
				openLegacyStartupDB(t)
				logTarget.Apply(t, "LOG_SQL_DSN")
				logHandle, _, ok := openLogPeerHandle(t)
				if !ok {
					t.Skip("没有其它种类的数据库可以充当独立部署的日志库")
				}
				if err := logHandle.DB.AutoMigrate(frozenmodels.LogModels()...); err != nil {
					t.Fatalf("按冻结结构建出旧日志库的 logs 表失败: %v", err)
				}
				seed := seedStartupDataVersionWork(t, dbstore.DB, logHandle)
				if tc.markers {
					seedLegacyMarkers(t, dbstore.DB)
				}
				closeMainPool(t)
				storetest.RunAsMaster(t)
				boot := traceStartup(t)

				if err := InitDB(); err != nil {
					t.Fatalf("存量主库上的启动失败: %v", err)
				}
				// 主库轨道这一次迁移判定主库为存量库。
				orphanNotes := 0
				if tc.markers {
					orphanNotes = 1
				}
				assertDataVersionProgress(t, boot.sysLines(), []dbschema.Track{dbschema.TrackMain}, tc.markers, orphanNotes)

				if err := InitLogDB(); err != nil {
					t.Fatalf("日志库独立部署时存量日志库上的启动失败: %v", err)
				}
				// 日志库轨道的迁移另外判定日志库为存量库，没有对应数据版本的旧标记再记一条日志。
				if tc.markers {
					orphanNotes = 2
				}
				assertDataVersionProgress(t, boot.sysLines(), []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}, tc.markers, orphanNotes)
				assertVersionRows(t, dbstore.DB, dbschema.TrackMain, dbstore.DB.Kind(), legacyRows(dbschema.TrackMain))
				assertVersionRows(t, dbstore.LOG_DB, dbschema.TrackLog, dbstore.LOG_DB.Kind(), legacyRows(dbschema.TrackLog))
				if tc.markers {
					assertDataVersionWorkUntouched(t, dbstore.DB, dbstore.LOG_DB, seed)
					assertMarkerRowsKept(t, dbstore.DB)
				} else {
					assertDataVersionWorkDone(t, dbstore.DB, dbstore.LOG_DB, seed)
				}

				// 再次启动：主库与日志库都不执行任何版本。
				closeMainPool(t)
				closeLogPool(t)
				second := traceStartup(t)
				if err := InitDB(); err != nil {
					t.Fatalf("存量主库上的第二次启动失败: %v", err)
				}
				if err := InitLogDB(); err != nil {
					t.Fatalf("存量日志库上的第二次启动失败: %v", err)
				}
				if lines := migrationProgressLines(second.sysLines()); len(lines) != 0 {
					t.Errorf("第二次启动时执行器写了进度日志，说明它执行或判定了版本：%q", lines)
				}
			})
		})
	}
}

// bootAsMasterWithTrace 让本进程以主节点身份启动并记录启动期间的系统日志，返回记录。调用之前主库已经准备好。
func bootAsMasterWithTrace(t *testing.T) *startupTrace {
	t.Helper()

	storetest.RunAsMaster(t)
	return traceStartup(t)
}

// failSecondEmailWriteback 让 handle 上数据版本 normalize_emails 写回邮箱的第二条更新语句在执行之前以
// errFaultInjected 失败，其余语句不受影响，返回撤销注入的函数。
func failSecondEmailWriteback(t *testing.T, handle *dbstore.Handle) (stop func()) {
	t.Helper()

	var seen atomic.Int64
	updates := handle.Callback().Update()
	return injectFault(t, callbackSlot{add: updates.Before("gorm:update").Register, remove: updates.Remove}, func(tx *gorm.DB) bool {
		columns, isMap := tx.Statement.Dest.(map[string]interface{})
		_, writesEmail := columns["email"]
		if tx.Statement.Table != "users" || !isMap || !writesEmail {
			return false
		}
		return seen.Add(1) == 2
	})
}

// TestLiveDataVersionRunsFullyAfterFailedStartup 是数据版本执行到一半时启动失败：主库轨道的版本 3（normalize_emails）
// 要归一的邮箱分布在两段主键区间里，各占一个提交单元，第二段区间里的写回出错。启动返回带着这个版本的错误，
// 它没有版本行，排在它后面的版本都不执行。已经提交的批次留在库里：SQLite 上整个迁移在一个写事务里，随失败
// 一起回滚。排除故障之后经启动路径再次启动，这个版本从头执行一次，两段区间里的邮箱全部归一，两条轨道的版本行
// 补齐。
func TestLiveDataVersionRunsFullyAfterFailedStartup(t *testing.T) {
	openLegacyStartupDB(t)
	kind := dbstore.DB.Kind()
	// 两个用户的邮箱都还不是规范形式，主键分别在第一段与第二段主键区间里。
	const (
		firstUser  = "failed-startup-first"
		secondUser = "failed-startup-second"
		firstMail  = "First@Example.com"
		secondMail = "Second@Example.com"
	)
	rows := []map[string]any{
		{"id": 5, "username": firstUser, "password": "placeholder", "display_name": firstUser, "email": firstMail},
		{"id": liveSecondRangeStart + 5, "username": secondUser, "password": "placeholder", "display_name": secondUser, "email": secondMail},
	}
	insertWithIDs(t, dbstore.DB, "users", func(h *dbstore.Handle) error { return insertMapRowsIn(h, "users", rows) })
	// emailOf 读回用户 username 现在的邮箱；每次调用都从 dbstore.DB 读，再次启动之后它指向新的连接池。
	emailOf := func(username string) string {
		t.Helper()
		email := userStringColumnOf(t, dbstore.DB.DB, username, "email")
		if email == nil {
			t.Fatalf("用户 %s 的邮箱是 NULL", username)
		}
		return *email
	}

	stop := failSecondEmailWriteback(t, dbstore.DB)
	errorLog := captureMigrateSysError(t)
	failed := traceStartup(t)

	err := runStartupMigration()

	if !errors.Is(err, errFaultInjected) {
		t.Fatalf("数据版本写回失败时启动返回 %v, want 包装注入错误的错误", err)
	}
	requireErrorContains(t, err, "迁移主库失败", "main 轨道", "版本 3（normalize_emails）", "email normalization backfill failed")
	assertNoSysError(t, errorLog)
	// 出错的数据版本开始过一次，排在它后面的数据版本都没有开始。
	assertDataVersionStarts(t, "启动失败时", failed.sysLines(), map[string]int{"normalize_emails": 1})

	// 出错的数据版本没有版本行，日志库轨道还没有处理。
	if kind == dialect.SQLite {
		assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	} else {
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, []wantApplied{baselineVersionRow, initVersionRow, reconcileRow})
		assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, nil)
	}
	// 第一段主键区间里的写回已经提交，SQLite 上随整个迁移回滚；第二段区间里的写回没有发生。
	wantFirst := strings.ToLower(firstMail)
	if kind == dialect.SQLite {
		wantFirst = firstMail
	}
	if got := emailOf(firstUser); got != wantFirst {
		t.Errorf("启动失败之后用户 %s 的邮箱 = %q, want %q", firstUser, got, wantFirst)
	}
	if got := emailOf(secondUser); got != secondMail {
		t.Errorf("启动失败之后用户 %s 的邮箱 = %q, want 还没有归一的 %q", secondUser, got, secondMail)
	}

	// 排除故障之后经启动路径再次启动：出错的数据版本从头完整执行一次，其余数据版本各执行一次。
	stop()
	closeMainPool(t)
	restart := bootAsMasterWithTrace(t)
	if err := InitDB(); err != nil {
		t.Fatalf("数据版本执行失败之后再次启动失败: %v", err)
	}
	starts := make(map[string]int, len(dataVersions()))
	for _, version := range dataVersions() {
		starts[version.Name] = 1
	}
	assertDataVersionStarts(t, "再次启动时", restart.sysLines(), starts)
	for _, user := range []struct{ username, mail string }{{firstUser, firstMail}, {secondUser, secondMail}} {
		if got, want := emailOf(user.username), strings.ToLower(user.mail); got != want {
			t.Errorf("再次启动之后用户 %s 的邮箱 = %q, want 归一之后的 %q", user.username, got, want)
		}
	}
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
	assertNoSysError(t, errorLog)
}

// assertDataVersionStarts 断言一段启动的系统日志里各数据版本开始的次数：want 按名称给出各开始几次的版本，其余
// 数据版本一次都没有开始。when 说明这段日志来自哪一次启动。
func assertDataVersionStarts(t *testing.T, when string, lines []string, want map[string]int) {
	t.Helper()

	for _, version := range dataVersions() {
		if got := countLines(lines, versionStartLine(version)); got != want[version.Name] {
			t.Errorf("%s数据版本 %s 轨道的版本 %d（%s）开始了 %d 次, want %d 次", when,
				version.Track, version.Number, version.Name, got, want[version.Name])
		}
	}
}
