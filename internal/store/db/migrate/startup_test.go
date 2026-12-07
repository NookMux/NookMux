package dbmigrate

import (
	"bytes"
	"context"
	"errors"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"gorm.io/gorm/clause"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 本文件是主节点的启动迁移与从节点的启动核对在内存 SQLite 上的用例：
//   - 全新库上启动执行两条轨道的全部版本，版本行是全新安装的版本行；
//   - 存量库里的旧标记决定哪些数据版本记为已应用：有标记的不执行，没有标记的执行；没有对应数据版本的旧标记
//     不参与映射，记一条日志；有版本行的数据版本在之后的启动里不再执行，删掉它的版本行之后重新执行；
//   - 读旧标记失败时启动返回错误，没有写入任何版本行；旧标记只在给存量库打基线之前读取；
//   - 主库连接尚未建立时，对主库的启动迁移返回错误，不解引用空句柄；
//   - 日志库与主库同库还是独立部署决定主库上执行的轨道；
//   - 从节点的核对：版本齐全时通过；版本表不存在按缺少全部版本处理；有缺少的版本时重读等待，主节点迁移完成
//     之后通过，超过等待上限仍然缺少时返回错误；名称对不上、库里多出不声明 rollback_safe 的版本、读版本行
//     失败都返回错误。

// startupLogBuffer 是可以并发写入的日志缓冲区：系统日志由后台任务写出，核对在另一个协程里执行时，用例
// 同时在读它。
type startupLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write 把 p 追加到缓冲区。
func (b *startupLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String 给出缓冲区里的全部日志。
func (b *startupLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureStartupLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。切换与复原前都先排空后台任务，
// 后台协程不会写到换进换出的写入端。
func captureStartupLog(t *testing.T) *startupLogBuffer {
	t.Helper()

	runtime.WaitRelayTasks()
	buffer := &startupLogBuffer{}
	previous := gin.DefaultWriter
	gin.DefaultWriter = buffer
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		gin.DefaultWriter = previous
	})
	return buffer
}

// startupLogLines 排空后台任务之后给出 logs 里的日志行。
func startupLogLines(t *testing.T, logs *startupLogBuffer) []string {
	t.Helper()

	runtime.WaitRelayTasks()
	return strings.Split(logs.String(), "\n")
}

// waitForStartupLog 等到 logs 里出现含有 want 的日志行，超过上限时判测试失败。
func waitForStartupLog(t *testing.T, logs *startupLogBuffer, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if slices.ContainsFunc(startupLogLines(t, logs), func(line string) bool { return strings.Contains(line, want) }) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待含有「%s」的日志超时，已有的日志：%q", want, startupLogLines(t, logs))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// shortenReplicaWait 把从节点等待主节点的上限与重读间隔调短，测试结束后复原。
func shortenReplicaWait(t *testing.T, wait, interval time.Duration) {
	t.Helper()

	previousWait, previousInterval := replicaVersionWait, replicaRecheckInterval
	replicaVersionWait, replicaRecheckInterval = wait, interval
	t.Cleanup(func() { replicaVersionWait, replicaRecheckInterval = previousWait, previousInterval })
}

// deleteVersionRow 删掉 track 轨道上版本号 version 的版本行，让这个版本在下次迁移时重新执行。
func deleteVersionRow(t *testing.T, handle *gorm.DB, track dbschema.Track, version int) {
	t.Helper()

	result := handle.Exec("DELETE FROM ? WHERE ? = ? AND ? = ?", clause.Table{Name: dbschema.MigrationsTable}, clause.Column{Name: "track"}, string(track), clause.Column{Name: "version"}, version)
	if result.Error != nil {
		t.Fatalf("删除 %s 轨道上版本 %d 的版本行失败: %v", track, version, result.Error)
	}
	if result.RowsAffected != 1 {
		t.Fatalf("删除 %s 轨道上版本 %d 的版本行改动了 %d 行, want 1", track, version, result.RowsAffected)
	}
}

// openUpToDateStartupDB 在空库上走一遍主节点的启动迁移，得到一个版本齐全的库（日志库与主库同库）。
func openUpToDateStartupDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openStartupFailureTestDB(t, false)
	t.Setenv("LOG_SQL_DSN", "")
	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动迁移失败: %v", err)
	}
	return handle
}

// TestStartupAppliesFreshInstall 空库上主节点的启动迁移是一次全新安装：两条轨道的全部版本都已应用，没有基线行，
// 主库的每张表都建了出来；日志库轨道的版本 1 不执行，logs 表已由主库轨道的版本 1 建出。紧接着再启动一次时
// 执行器没有下发任何脚本语句。
func TestStartupAppliesFreshInstall(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	t.Setenv("LOG_SQL_DSN", "")
	var observed []dbschema.Statement
	previous := startupStatementObserver
	startupStatementObserver = func(statement dbschema.Statement) { observed = append(observed, statement) }
	t.Cleanup(func() { startupStatementObserver = previous })
	logs := captureStartupLog(t)

	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动迁移失败: %v", err)
	}

	migrator := handle.Migrator()
	for _, model := range mainDBModels() {
		if !migrator.HasTable(model) {
			t.Errorf("启动之后缺少表 %T", model)
		}
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, freshRows(dbschema.TrackMain))
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackLog, dialect.SQLite, freshRows(dbschema.TrackLog))
	if len(observed) == 0 {
		t.Error("全新库上的启动应经执行器下发建表的脚本语句")
	}
	for _, want := range []string{
		"迁移：main 轨道还没有版本行，判定为全新库：从版本 1 起执行",
		"迁移：main 轨道的版本 1（init）开始",
		"迁移：log 轨道还没有版本行，判定为全新库：从版本 1 起执行",
	} {
		if !slices.ContainsFunc(startupLogLines(t, logs), func(line string) bool { return strings.Contains(line, want) }) {
			t.Errorf("启动的系统日志里没有含「%s」的行：%q", want, startupLogLines(t, logs))
		}
	}

	observed = nil
	if err := runStartupMigration(); err != nil {
		t.Fatalf("紧接着再次启动失败: %v", err)
	}
	if len(observed) != 0 {
		t.Errorf("紧接着再次启动时执行器下发了脚本语句 %v, want 没有语句", observed)
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, freshRows(dbschema.TrackMain))
}

// TestStartupTracksFollowLogDatabaseDeployment 在主库上执行的轨道由日志库的部署方式决定：日志库与主库同库时是
// 主库轨道与日志库轨道，主库轨道在前；日志库独立部署时只有主库轨道。
func TestStartupTracksFollowLogDatabaseDeployment(t *testing.T) {
	t.Run("日志库与主库同库", func(t *testing.T) {
		t.Setenv("LOG_SQL_DSN", "  ")

		if !logDatabaseShared() {
			t.Fatal("LOG_SQL_DSN 只含空白时应按日志库与主库同库处理")
		}
		want := []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog}
		if got := startupTracks(); !slices.Equal(got, want) {
			t.Errorf("同库时在主库上执行的轨道 = %v, want %v", got, want)
		}
	})

	t.Run("日志库独立部署", func(t *testing.T) {
		t.Setenv("LOG_SQL_DSN", "postgres://127.0.0.1:1/logs")

		if logDatabaseShared() {
			t.Fatal("LOG_SQL_DSN 已设置时应按日志库独立部署处理")
		}
		want := []dbschema.Track{dbschema.TrackMain}
		if got := startupTracks(); !slices.Equal(got, want) {
			t.Errorf("日志库独立部署时在主库上执行的轨道 = %v, want %v", got, want)
		}
	})
}

// TestReadStartupLegacyMarkers 读旧标记的三种情形：options 表还不存在时是空集合；表里有各种各样的键时只取出
// data_migration.* 的键（前缀按读回的键名逐字比较，只差大小写的键不算）；读取失败时返回带着原因的错误。
func TestReadStartupLegacyMarkers(t *testing.T) {
	ctx := context.Background()
	t.Run("options 表还不存在", func(t *testing.T) {
		openStartupFailureTestDB(t, false)

		markers, err := readStartupLegacyMarkers(ctx, dbstore.DB)
		if err != nil {
			t.Fatalf("options 表还不存在时读取旧标记返回错误: %v", err)
		}
		if len(markers) != 0 {
			t.Errorf("options 表还不存在时旧标记 = %v, want 空集合", markers)
		}
	})

	t.Run("只取出旧标记", func(t *testing.T) {
		handle := openStartupFailureTestDB(t, false)
		if err := handle.AutoMigrate(&frozenmodels.Option{}); err != nil {
			t.Fatalf("建 options 表失败: %v", err)
		}
		for _, key := range []string{
			emailNormalizeBackfillMarker, "ModelPrice", "Chats", legacyEmailNormalizeMarker, "DataMigrationNotes",
			"Data_Migration.looks_like_a_marker", "data_migrationer.similar_prefix",
		} {
			createStartupOptionRow(t, handle, key, "true")
		}

		markers, err := readStartupLegacyMarkers(ctx, dbstore.DB)

		if err != nil {
			t.Fatalf("读取旧标记失败: %v", err)
		}
		// 标记是一个集合，读出的先后没有约定。
		want := []string{emailNormalizeBackfillMarker, legacyEmailNormalizeMarker}
		slices.Sort(markers)
		slices.Sort(want)
		if !slices.Equal(markers, want) {
			t.Errorf("旧标记 = %v, want %v", markers, want)
		}
	})

	t.Run("读取失败", func(t *testing.T) {
		handle := openStartupFailureTestDB(t, true)
		injected := errors.New("注入的配置键读取失败")
		stop := failQueriesOfTable(t, handle, "options", injected)
		defer stop()

		markers, err := readStartupLegacyMarkers(ctx, dbstore.DB)

		if !errors.Is(err, injected) {
			t.Fatalf("读取失败时 readStartupLegacyMarkers 返回 %v, want 包装 %v 的错误", err, injected)
		}
		requireErrorContains(t, err, "读取主库 options 表的配置键失败")
		if markers != nil {
			t.Errorf("读取失败时旧标记 = %v, want nil", markers)
		}
	})
}

// TestStartupStopsWhenLegacyMarkerReadFails 存量库的 options 表读不出来时启动返回错误：旧标记决定存量库里哪些数据
// 版本记为已应用，读不到标记不能按没有标记处理。读取旧标记发生在写入任何版本行与执行任何版本之前；SQLite 上整个
// 迁移在一个写事务里，这时连同建出的系统表一起回滚，库里没有版本表。错误里写明读取旧标记这个步骤，也不输出
// SysError。排除故障之后启动成功，得到存量库的版本行。
func TestStartupStopsWhenLegacyMarkerReadFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的配置键读取失败")
	stop := failQueriesOfTable(t, handle, "options", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("读旧标记失败时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "迁移主库失败", "读取存量库里 data_migration.* 旧标记", "读取主库 options 表的配置键失败")
	assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
}

// TestStartupMapsLegacyMarkersToVersionRows 存量库的 options 表里留着旧版本程序写的一次性迁移标记。启动时给存量库
// 打基线：有标记的数据版本记为已应用、不执行，没有标记的数据版本各执行一次，没有对应数据版本的旧标记不参与
// 映射、记一条日志并留在 options 表里。有版本行的数据版本在之后的启动里不再执行；删掉它的版本行之后重新执行。
func TestStartupMapsLegacyMarkersToVersionRows(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	// 待处理的数据：邮箱、令牌 key、聊天广场的配置行、日志的三个请求头与客户端平台。
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": "marked", "password": "placeholder", "email": "Marked@Example.com",
	})
	if err := handle.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id": 1, "key": startupLegacyTokenKey, "name": "legacy", "status": 1,
		"expired_time": -1, "created_time": 1793160000, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入不带前缀的令牌失败: %v", err)
	}
	logID := seedLegacyHeaderLog(t, handle)
	for key, value := range map[string]string{
		"Chats": "{}", emailNormalizeBackfillMarker: "true", logPlatformBackfillMarker: "true", legacyEmailNormalizeMarker: "true",
	} {
		createStartupOptionRow(t, handle, key, value)
	}
	logs := captureStartupLog(t)

	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动迁移失败: %v", err)
	}

	// 有标记的数据版本记为已应用：邮箱没有归一，客户端平台没有识别。
	if email := userStringColumnOf(t, handle, "marked", "email"); email == nil || *email != "Marked@Example.com" {
		t.Errorf("有旧标记的数据版本 normalize_emails 不应执行，邮箱 = %s", describeOptionalString(email))
	}
	if row := loadLogBackfillColumns(t, handle, logID); row.Platform != "" {
		t.Errorf("有旧标记的数据版本 log_platforms 不应执行，platform = %q", row.Platform)
	}
	// 没有标记的数据版本各执行一次。
	if got := startupTokenKey(t, handle); got != "sk-"+startupLegacyTokenKey {
		t.Errorf("没有旧标记的数据版本 token_key_prefix 应执行，令牌 key = %q", got)
	}
	if optionRowExists(t, handle, "Chats") {
		t.Error("没有旧标记的数据版本 remove_chat_playground_data 应执行，配置行 Chats 应被删除")
	}
	if row := loadLogBackfillColumns(t, handle, logID); row.Ua != "claude-cli/2.1.0 (external, cli)" {
		t.Errorf("没有旧标记的数据版本 log_client_headers 应执行，ua = %q", row.Ua)
	}
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, copyTestHandle(handle), track, dialect.SQLite, legacyRows(track))
	}
	if !slices.ContainsFunc(startupLogLines(t, logs), func(line string) bool {
		return strings.Contains(line, "存量库里的旧标记 "+legacyEmailNormalizeMarker+" 没有对应的数据版本")
	}) {
		t.Errorf("没有对应数据版本的旧标记应记一条日志，得到：%q", startupLogLines(t, logs))
	}
	for _, marker := range []string{emailNormalizeBackfillMarker, logPlatformBackfillMarker, legacyEmailNormalizeMarker} {
		if !optionRowExists(t, handle, marker) {
			t.Errorf("旧标记 %s 应留在 options 表里", marker)
		}
	}

	// 之后的启动：normalize_emails 已有版本行，之后出现的非规范邮箱不再被归一。
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": "later", "password": "placeholder", "email": "Later@Example.com",
	})
	if err := runStartupMigration(); err != nil {
		t.Fatalf("第二次启动失败: %v", err)
	}
	if email := userStringColumnOf(t, handle, "later", "email"); email == nil || *email != "Later@Example.com" {
		t.Errorf("已有版本行的数据版本不应再执行，邮箱 = %s", describeOptionalString(email))
	}

	// 删掉 normalize_emails 的版本行：下次启动重新执行这个数据版本。
	deleteVersionRow(t, handle, dbschema.TrackMain, 3)
	if err := runStartupMigration(); err != nil {
		t.Fatalf("删掉版本行之后启动失败: %v", err)
	}
	for _, username := range []string{"marked", "later"} {
		want := strings.ToLower(username) + "@example.com"
		if email := userStringColumnOf(t, handle, username, "email"); email == nil || *email != want {
			t.Errorf("删掉版本行之后重新执行数据版本，用户 %s 的邮箱 = %s, want %s", username, describeOptionalString(email), want)
		}
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
}

// TestMigrateStartupLogRequiresMainDatabase 主库连接尚未建立时，对独立日志库的迁移返回错误：日志库轨道的数据
// 版本要读主库的渠道清单。
func TestMigrateStartupLogRequiresMainDatabase(t *testing.T) {
	previous := dbstore.DB
	dbstore.DB = nil
	t.Cleanup(func() { dbstore.DB = previous })

	err := migrateStartupLog(context.Background())

	requireErrorContains(t, err, "迁移日志库失败", "主库连接尚未建立")
}

// TestMigrateStartupDatabaseRequiresMainDatabase 主库连接尚未建立时，对主库的启动迁移返回写明原因的错误：读旧标记与
// 迁移都要经主库句柄执行，这时什么都不执行。
func TestMigrateStartupDatabaseRequiresMainDatabase(t *testing.T) {
	previous := dbstore.DB
	dbstore.DB = nil
	t.Cleanup(func() { dbstore.DB = previous })

	err := migrateStartupDatabase(context.Background())

	requireErrorContains(t, err, "迁移主库失败", "主库连接尚未建立")
}

// TestVerifyStartupVersionsPassesOnUpToDateDatabase 版本齐全的库上从节点的核对通过：同库部署时一次核对两条轨道，
// 日志库独立部署时只核对日志库轨道。
func TestVerifyStartupVersionsPassesOnUpToDateDatabase(t *testing.T) {
	openUpToDateStartupDB(t)
	t.Setenv("LOG_SQL_DSN", "")

	if err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks()); err != nil {
		t.Fatalf("版本齐全的库上核对失败: %v", err)
	}
	if err := verifyStartupVersions(context.Background(), dbstore.DB, []dbschema.Track{dbschema.TrackLog}); err != nil {
		t.Fatalf("只核对日志库轨道失败: %v", err)
	}
}

// TestVerifyStartupVersionsPassesOnLegacyDatabase 存量库升级之后带着基线行，从节点的核对通过：基线行不参与比较。
func TestVerifyStartupVersionsPassesOnLegacyDatabase(t *testing.T) {
	openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动迁移失败: %v", err)
	}

	if err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks()); err != nil {
		t.Fatalf("存量库升级之后的库上核对失败: %v", err)
	}
}

// TestVerifyStartupVersionsTreatsMissingVersionTableAsAllMissing 库里还没有版本表时按缺少全部版本处理：主节点一直没有
// 迁移，从节点等到上限之后返回错误，错误里写明两条轨道缺少的全部版本与已经等待的时间；等待期间每次重读都记
// 一条日志。
func TestVerifyStartupVersionsTreatsMissingVersionTableAsAllMissing(t *testing.T) {
	openStartupFailureTestDB(t, false)
	t.Setenv("LOG_SQL_DSN", "")
	shortenReplicaWait(t, 60*time.Millisecond, 10*time.Millisecond)
	logs := captureStartupLog(t)

	err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())

	requireErrorContains(t, err, "从节点核对版本未通过：已等待",
		"main 轨道的版本 1（init）、2（reconcile_legacy）、3（normalize_emails）、4（token_key_prefix）、"+
			"5（remove_chat_playground_data）、6（remove_multimodal_text_mode）",
		"log 轨道的版本 1（init）、2（reconcile_legacy）、3（log_client_headers）、4（log_platforms）、5（log_channel_names）")
	waiting := slices.Compact(slices.DeleteFunc(slices.Clone(startupLogLines(t, logs)), func(line string) bool {
		return !strings.Contains(line, "从节点等待主节点完成迁移")
	}))
	if len(waiting) == 0 {
		t.Fatalf("等待期间应记下等待的日志，得到：%q", startupLogLines(t, logs))
	}
}

// TestVerifyStartupVersionsFailsAfterWaitLimit 主节点迁移到一半时库里缺少后面的版本：从节点重读等待，超过等待上限
// 仍然缺少就返回错误，错误里写明缺少的版本与已经等待的时间。
func TestVerifyStartupVersionsFailsAfterWaitLimit(t *testing.T) {
	handle := openUpToDateStartupDB(t)
	deleteVersionRow(t, handle, dbschema.TrackMain, 4)
	shortenReplicaWait(t, 80*time.Millisecond, 10*time.Millisecond)
	logs := captureStartupLog(t)

	err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())

	requireErrorContains(t, err, "从节点核对版本未通过：已等待", "main 轨道的版本 4（token_key_prefix）")
	if strings.Contains(err.Error(), "版本 3") || strings.Contains(err.Error(), "版本 5") {
		t.Errorf("错误里只应写明缺少的版本，得到 %q", err)
	}
	if !slices.ContainsFunc(startupLogLines(t, logs), func(line string) bool {
		return strings.Contains(line, "从节点等待主节点完成迁移：库里缺少 main 轨道的版本 4（token_key_prefix）")
	}) {
		t.Errorf("等待期间每次重读都应记一条写明缺少的版本的日志，得到：%q", startupLogLines(t, logs))
	}
}

// TestVerifyStartupVersionsPassesOnceMasterFinishes 从节点等待期间主节点完成了迁移：从节点下一次重读时版本已经
// 齐全，核对通过。
func TestVerifyStartupVersionsPassesOnceMasterFinishes(t *testing.T) {
	handle := openUpToDateStartupDB(t)
	// 主节点迁移到一半：主库轨道后两个版本还没有写入版本行。
	deleteVersionRow(t, handle, dbschema.TrackMain, 5)
	deleteVersionRow(t, handle, dbschema.TrackMain, 6)
	shortenReplicaWait(t, 10*time.Second, 10*time.Millisecond)
	logs := captureStartupLog(t)

	done := make(chan error, 1)
	go func() { done <- verifyStartupVersions(context.Background(), dbstore.DB, startupTracks()) }()

	// 从节点至少重读过一次之后，主节点才完成剩下的版本。
	waitForStartupLog(t, logs, "从节点等待主节点完成迁移")
	if err := migrateStartupDatabase(context.Background()); err != nil {
		t.Fatalf("主节点完成剩下的版本失败: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("主节点迁移完成之后从节点的核对应通过，得到 %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("主节点迁移完成之后从节点没有结束等待")
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, freshRows(dbschema.TrackMain))
}

// TestVerifyStartupVersionsStopsWhenContextCancelled 等待期间上下文结束时从节点停止等待并返回错误。
func TestVerifyStartupVersionsStopsWhenContextCancelled(t *testing.T) {
	handle := openUpToDateStartupDB(t)
	deleteVersionRow(t, handle, dbschema.TrackMain, 4)
	shortenReplicaWait(t, time.Minute, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := captureStartupLog(t)

	done := make(chan error, 1)
	go func() { done <- verifyStartupVersions(ctx, dbstore.DB, startupTracks()) }()
	waitForStartupLog(t, logs, "从节点等待主节点完成迁移")
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("上下文结束时核对返回 %v, want 包装 context.Canceled 的错误", err)
		}
		requireErrorContains(t, err, "从节点核对版本失败")
	case <-time.After(10 * time.Second):
		t.Fatal("上下文结束后从节点没有停止等待")
	}
}

// TestVerifyStartupVersionsRejectsNameMismatch 库里某个版本号上的名称与程序里的不同：数据版本不同而版本号相同，
// 从节点拒绝启动，错误里写明两边相差的版本。
func TestVerifyStartupVersionsRejectsNameMismatch(t *testing.T) {
	handle := openUpToDateStartupDB(t)
	t.Setenv("LOG_SQL_DSN", "")
	if err := handle.Exec("UPDATE ? SET ? = ? WHERE ? = ? AND ? = ?",
		clause.Table{Name: dbschema.MigrationsTable}, clause.Column{Name: "name"}, "renamed",
		clause.Column{Name: "track"}, string(dbschema.TrackMain), clause.Column{Name: "version"}, 3).Error; err != nil {
		t.Fatalf("改写版本行的名称失败: %v", err)
	}

	err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())

	if !errors.Is(err, dbschema.ErrNameMismatch) {
		t.Fatalf("名称对不上时核对返回 %v, want 包装 dbschema.ErrNameMismatch 的错误", err)
	}
	requireErrorContains(t, err, "从节点核对版本未通过，main 轨道", "版本 3", "normalize_emails")
}

// TestVerifyStartupVersionsRejectsUnknownVersion 库里多出程序里没有的版本：它没有声明为 rollback_safe 时从节点拒绝
// 启动；声明为 rollback_safe 时允许，核对通过。
func TestVerifyStartupVersionsRejectsUnknownVersion(t *testing.T) {
	insertUnknown := func(t *testing.T, handle *gorm.DB, rollbackSafe int) {
		t.Helper()
		err := handle.Exec("INSERT INTO ? (?, ?, ?, ?, ?, ?, ?) VALUES (?, ?, ?, ?, ?, 0, 0)",
			clause.Table{Name: dbschema.MigrationsTable},
			clause.Column{Name: "track"}, clause.Column{Name: "version"}, clause.Column{Name: "name"}, clause.Column{Name: "checksum"},
			clause.Column{Name: "rollback_safe"}, clause.Column{Name: "applied_at"}, clause.Column{Name: "execution_ms"},
			string(dbschema.TrackMain), 99, "future_version", dbschema.ChecksumPlaceholder, rollbackSafe).Error
		if err != nil {
			t.Fatalf("写入多出的版本行失败: %v", err)
		}
	}

	t.Run("没有声明为 rollback_safe", func(t *testing.T) {
		handle := openUpToDateStartupDB(t)
		t.Setenv("LOG_SQL_DSN", "")
		insertUnknown(t, handle, 0)

		err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())

		if !errors.Is(err, dbschema.ErrUnknownVersion) {
			t.Fatalf("库里多出不声明 rollback_safe 的版本时核对返回 %v, want 包装 dbschema.ErrUnknownVersion 的错误", err)
		}
		requireErrorContains(t, err, "从节点核对版本未通过，main 轨道", "版本 99（future_version）")
	})

	t.Run("声明为 rollback_safe", func(t *testing.T) {
		handle := openUpToDateStartupDB(t)
		t.Setenv("LOG_SQL_DSN", "")
		insertUnknown(t, handle, 1)

		if err := verifyStartupVersions(context.Background(), dbstore.DB, startupTracks()); err != nil {
			t.Fatalf("库里多出声明为 rollback_safe 的版本时核对应通过，得到 %v", err)
		}
	})
}

// TestVerifyStartupVersionsReturnsReadError 读版本行失败时从节点的核对返回错误：核对没有完成，从节点不得启动。
func TestVerifyStartupVersionsReturnsReadError(t *testing.T) {
	handle := openUpToDateStartupDB(t)
	t.Setenv("LOG_SQL_DSN", "")
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭连接池失败: %v", err)
	}

	err = verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())

	requireErrorContains(t, err, "从节点核对版本失败", "读取 main 轨道的版本行失败", "database is closed")
}
