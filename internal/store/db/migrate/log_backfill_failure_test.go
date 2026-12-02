package dbmigrate

import (
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"

	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 本文件验证日志回填出错即停：回填的查询或写入出错、一次性迁移标记读取或落库出错时，带着
// 出错的迁移、日志主键或配置渠道返回错误，不留下标记、不输出 SysError；日志与主库同库时
// InitLogDB 把错误返回给启动流程，排除故障后重跑即可完成回填。
// log_backfill_failure_live_test.go 在真实库上验证同一条路径，并共用这里的准备与断言。

// legacyHeaderLogOther 是早期日志存放在 Other JSON 里的三个客户端请求头。
const legacyHeaderLogOther = `{"ua":"claude-cli/2.1.0 (external, cli)","x_title":"LegacyTitle","http_referer":"https://legacy.test/refer","model_ratio":1.5}`

// logBackfillColumns 是日志回填写入的各列，按日志主键读回。
type logBackfillColumns struct {
	Ua          string `gorm:"column:ua"`
	XTitle      string `gorm:"column:x_title"`
	HttpReferer string `gorm:"column:http_referer"`
	Other       string `gorm:"column:other"`
	Platform    string `gorm:"column:platform"`
	ChannelName string `gorm:"column:channel_name"`
}

// seedLegacyHeaderLog 以 map 行写入一条客户端请求头还在 Other JSON 里的历史日志，返回日志主键。
func seedLegacyHeaderLog(t *testing.T, handle *gorm.DB) int {
	t.Helper()

	if err := handle.Model(&logstore.Log{}).Create(map[string]any{
		"user_id": 1, "created_at": 1793160000, "type": logstore.LogTypeConsume,
		"ua": "", "x_title": "", "http_referer": "", "platform": "", "channel_name": "",
		"other": legacyHeaderLogOther,
	}).Error; err != nil {
		t.Fatalf("写入历史日志失败: %v", err)
	}
	var ids []int
	if err := handle.Model(&logstore.Log{}).Where("other = ?", legacyHeaderLogOther).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回历史日志的主键失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("带着旧请求头的历史日志有 %d 条, want 1", len(ids))
	}
	return ids[0]
}

// loadLogBackfillColumns 读回 id 这一条日志上由回填写入的各列。
func loadLogBackfillColumns(t *testing.T, handle *gorm.DB, id int) logBackfillColumns {
	t.Helper()

	var row logBackfillColumns
	if err := handle.Model(&logstore.Log{}).
		Select("ua", "x_title", "http_referer", "other", "platform", "channel_name").
		Where("id = ?", id).
		Find(&row).Error; err != nil {
		t.Fatalf("读回历史日志 %d 失败: %v", id, err)
	}
	return row
}

// assertHeaderLogUntouched 断言 id 这一条历史日志还没有被回填：三个请求头仍只在 Other JSON 里，
// 平台为空。
func assertHeaderLogUntouched(t *testing.T, handle *gorm.DB, id int) {
	t.Helper()

	row := loadLogBackfillColumns(t, handle, id)
	if row.Ua != "" || row.XTitle != "" || row.HttpReferer != "" || row.Platform != "" {
		t.Errorf("没有回填时请求头与平台应为空，得到 ua=%q x_title=%q http_referer=%q platform=%q",
			row.Ua, row.XTitle, row.HttpReferer, row.Platform)
	}
	if row.Other != legacyHeaderLogOther {
		t.Errorf("没有回填时 Other JSON = %s, want 原样 %s", row.Other, legacyHeaderLogOther)
	}
}

// assertHeaderLogBackfilled 断言 id 这一条历史日志已经回填：三个请求头写入专用列并从 Other
// JSON 里移除，其余键留在 Other JSON 里，平台按请求头识别出来。
func assertHeaderLogBackfilled(t *testing.T, handle *gorm.DB, id int) {
	t.Helper()

	row := loadLogBackfillColumns(t, handle, id)
	if row.Ua != "claude-cli/2.1.0 (external, cli)" || row.XTitle != "LegacyTitle" || row.HttpReferer != "https://legacy.test/refer" {
		t.Errorf("回填后请求头 = ua=%q x_title=%q http_referer=%q", row.Ua, row.XTitle, row.HttpReferer)
	}
	if row.Other != `{"model_ratio":1.5}` {
		t.Errorf("回填后 Other JSON = %s, want 只留下 model_ratio", row.Other)
	}
	if row.Platform != "claude-code" {
		t.Errorf("回填后 platform = %q, want claude-code", row.Platform)
	}
}

// assertNoLogBackfillMarker 断言三步日志回填的一次性迁移标记一颗都没有落下。
func assertNoLogBackfillMarker(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if optionRowExists(t, handle, marker) {
			t.Errorf("回填没有跑完却留下了标记 %s", marker)
		}
	}
}

// TestInitLogDBReturnsLogBackfillWriteError 日志与主库同库时，主节点的 InitLogDB 负责回填历史
// 日志。回填写入失败时它返回带着出错的迁移与日志主键的错误：三步回填都不留标记，历史日志
// 原样不动，也不输出 SysError。排除故障后再次 InitLogDB 走完全部回填。
func TestInitLogDBReturnsLogBackfillWriteError(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	logID := seedLegacyHeaderLog(t, handle)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的日志回填写入失败")
	stop := failUpdatesOfTable(t, handle, "logs", injected)

	err := InitLogDB()

	if !errors.Is(err, injected) {
		t.Fatalf("回填写入失败时 InitLogDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogClientHeaderColumns", "update id="+strconv.Itoa(logID))
	assertHeaderLogUntouched(t, handle, logID)
	assertNoLogBackfillMarker(t, handle)
	assertNoSysError(t, errorLog)

	stop()
	if err := InitLogDB(); err != nil {
		t.Fatalf("排除故障后 InitLogDB 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, handle, logID)
	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if !optionRowExists(t, handle, marker) {
			t.Errorf("排除故障后重跑没有留下标记 %s", marker)
		}
	}
	assertNoSysError(t, errorLog)
}

// openSplitLogBackfillDB 让主库与日志库各用一个内存 SQLite 库：主库按当前模型建出全部表，日志库
// 只有 logs 表。返回两个句柄，测试结束后复原并关闭。
func openSplitLogBackfillDB(t *testing.T) (main, logs *gorm.DB) {
	t.Helper()

	main = openStartupFailureTestDB(t, true)
	logs, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()+"_logs")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开日志库失败: %v", err)
	}
	if err := logs.AutoMigrate(&logstore.Log{}); err != nil {
		t.Fatalf("建 logs 表失败: %v", err)
	}
	dbstore.LOG_DB = copyTestHandle(logs)
	t.Cleanup(func() {
		if sqlDB, err := logs.DB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭日志库失败: %v", err)
			}
		}
	})
	return main, logs
}

// seedBackfillChannel 以 map 行在主库写入一个渠道，返回渠道主键。
func seedBackfillChannel(t *testing.T, main *gorm.DB, name string) int {
	t.Helper()

	if err := main.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "key": "sk-" + name, "name": name, "status": common.ChannelStatusEnabled,
		"models": "gpt-4o", "group": "default", "priority": 0, "weight": 1, "base_url": "http://127.0.0.1:1",
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := main.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", name, err)
	}
	if len(ids) != 1 {
		t.Fatalf("名为 %s 的渠道有 %d 个, want 1", name, len(ids))
	}
	return ids[0]
}

// failPlatformUpdates 让 handle 上给 logs 表写 platform 列的更新语句以 injected 失败，其余更新
// 不受影响，返回解除注入的函数。
func failPlatformUpdates(t *testing.T, handle *gorm.DB, injected error) func() {
	t.Helper()

	const callback = "test:fail_platform_updates"
	if err := handle.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		updates, isMap := tx.Statement.Dest.(map[string]interface{})
		_, writesPlatform := updates["platform"]
		if tx.Statement.Table == "logs" && isMap && writesPlatform {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
	}
}

// TestInitLogDBStopsWhenLogBackfillMarkerReadFails 日志回填的一次性迁移标记读取失败时 InitLogDB
// 返回带着标记名与原因的错误，不把读取失败当作没有回填过：历史日志原样不动，也不输出
// SysError。排除故障后再次 InitLogDB 走完全部回填。
func TestInitLogDBStopsWhenLogBackfillMarkerReadFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	logID := seedLegacyHeaderLog(t, handle)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的标记读取失败")
	stop := failQueriesOfTable(t, handle, "options", injected)

	err := InitLogDB()

	if !errors.Is(err, injected) {
		t.Fatalf("标记读取失败时 InitLogDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, logClientHeaderBackfillMarker)
	assertNoSysError(t, errorLog)

	stop()
	assertHeaderLogUntouched(t, handle, logID)
	assertNoLogBackfillMarker(t, handle)
	if err := InitLogDB(); err != nil {
		t.Fatalf("排除故障后 InitLogDB 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, handle, logID)
	assertNoSysError(t, errorLog)
}

// TestLogBackfillsStopWhenMarkerReadFails 三步日志回填各自的一次性迁移标记读取失败时都不执行
// 回填，返回带着各自标记名的错误，也不输出 SysError。
func TestLogBackfillsStopWhenMarkerReadFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		run    func() error
	}{
		{"客户端请求头", logClientHeaderBackfillMarker, backfillLogClientHeaderColumns},
		{"客户端平台", logPlatformBackfillMarker, backfillLogPlatforms},
		{"渠道名快照", logChannelNameBackfillMarker, backfillLogChannelNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, true)
			logID := seedLegacyHeaderLog(t, handle)
			errorLog := captureMigrateSysError(t)
			injected := errors.New("注入的标记读取失败")
			stop := failQueriesOfTable(t, handle, "options", injected)

			err := tc.run()

			if !errors.Is(err, injected) {
				t.Fatalf("标记读取失败时回填返回 %v, want 包装 %v 的错误", err, injected)
			}
			requireErrorContains(t, err, tc.marker)
			assertNoSysError(t, errorLog)

			stop()
			assertHeaderLogUntouched(t, handle, logID)
			assertNoLogBackfillMarker(t, handle)
		})
	}
}

// TestLogBackfillsReturnMarkerWriteError 三步日志回填各自在迁移跑完之后写标记，标记落库失败时
// 返回带着各自标记名的错误，不输出 SysError。
func TestLogBackfillsReturnMarkerWriteError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		run    func() error
	}{
		{"客户端请求头", logClientHeaderBackfillMarker, backfillLogClientHeaderColumns},
		{"客户端平台", logPlatformBackfillMarker, backfillLogPlatforms},
		{"渠道名快照", logChannelNameBackfillMarker, backfillLogChannelNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, true)
			seedLegacyHeaderLog(t, handle)
			errorLog := captureMigrateSysError(t)
			injected := errors.New("注入的标记写入失败")
			failCreatesOfTable(t, handle, "options", injected)

			err := tc.run()

			if !errors.Is(err, injected) {
				t.Fatalf("标记落库失败时回填返回 %v, want 包装 %v 的错误", err, injected)
			}
			requireErrorContains(t, err, tc.marker)
			if optionRowExists(t, handle, tc.marker) {
				t.Errorf("标记落库失败却留下了标记 %s", tc.marker)
			}
			assertNoSysError(t, errorLog)
		})
	}
}

// TestLogBackfillsReturnQueryError 三步日志回填各自的查询失败时返回带着出错位置与原因的错误：
// 客户端请求头与客户端平台读日志的那一批，渠道名快照读渠道清单。不留下标记，也不输出
// SysError。
func TestLogBackfillsReturnQueryError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		table    string
		mentions []string
		run      func() error
	}{
		{"客户端请求头", "logs", []string{"backfillLogClientHeaderColumns", "query batch failed"}, backfillLogClientHeaderColumns},
		{"客户端平台", "logs", []string{"backfillLogPlatforms", "query batch failed"}, backfillLogPlatforms},
		{"渠道名快照", "channels", []string{"backfillLogChannelNames", "query channels failed"}, backfillLogChannelNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, true)
			seedLegacyHeaderLog(t, handle)
			errorLog := captureMigrateSysError(t)
			injected := errors.New("注入的查询失败")
			stop := failQueriesOfTable(t, handle, tc.table, injected)

			err := tc.run()

			if !errors.Is(err, injected) {
				t.Fatalf("查询失败时回填返回 %v, want 包装 %v 的错误", err, injected)
			}
			requireErrorContains(t, err, tc.mentions...)
			assertNoSysError(t, errorLog)

			stop()
			assertNoLogBackfillMarker(t, handle)
		})
	}
}

// TestBackfillLogColumnsStopsAtFirstError 日志库独立于主库时，三步回填按顺序执行、出错即停：
// 客户端平台的写入失败时返回带着出错的迁移与平台名的错误，这一步与排在它后面的渠道名快照
// 都不留下标记，渠道名快照没有被处理；排在它前面的客户端请求头已经完成并留下标记。排除
// 故障后重跑，余下的两步完成。
func TestBackfillLogColumnsStopsAtFirstError(t *testing.T) {
	main, logs := openSplitLogBackfillDB(t)
	channelID := seedBackfillChannel(t, main, "主渠道")
	legacyID := seedLegacyHeaderLog(t, logs)
	const platformUa = "claude-cli/2.1.0 (external, cli)"
	if err := logs.Model(&logstore.Log{}).Create(map[string]any{
		"user_id": 1, "created_at": 1793160001, "type": logstore.LogTypeConsume,
		"ua": platformUa, "x_title": "-", "http_referer": "-", "platform": "", "channel_name": "", "other": "",
		"channel_id": channelID,
	}).Error; err != nil {
		t.Fatalf("写入待识别平台的日志失败: %v", err)
	}
	if err := logs.Model(&logstore.Log{}).Create(map[string]any{
		"user_id": 1, "created_at": 1793160002, "type": logstore.LogTypeConsume,
		"ua": "-", "x_title": "-", "http_referer": "-", "platform": "opencode", "channel_name": "", "other": "",
		"channel_id": channelID,
	}).Error; err != nil {
		t.Fatalf("写入待补渠道名的日志失败: %v", err)
	}
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的平台写入失败")
	stop := failPlatformUpdates(t, logs, injected)

	err := backfillLogColumns()

	if !errors.Is(err, injected) {
		t.Fatalf("平台写入失败时 backfillLogColumns 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogPlatforms", "claude-code")
	// 出错即停：排在后面的渠道名快照没有执行。
	var blankNames int64
	if err := logs.Model(&logstore.Log{}).Where("channel_id = ?", channelID).Where("channel_name = ''").Count(&blankNames).Error; err != nil {
		t.Fatalf("统计渠道名快照为空的日志失败: %v", err)
	}
	if blankNames != 2 {
		t.Errorf("渠道名快照为空的日志 = %d 条, want 2（渠道名回填尚未执行）", blankNames)
	}
	if !optionRowExists(t, main, logClientHeaderBackfillMarker) {
		t.Error("排在出错步骤之前的客户端请求头回填已完成，应留下标记")
	}
	if optionRowExists(t, main, logPlatformBackfillMarker) || optionRowExists(t, main, logChannelNameBackfillMarker) {
		t.Error("出错的步骤与排在它后面的步骤不应留下标记")
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := backfillLogColumns(); err != nil {
		t.Fatalf("排除故障后 backfillLogColumns 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, logs, legacyID)
	var named int64
	if err := logs.Model(&logstore.Log{}).Where("channel_id = ?", channelID).Where("channel_name = ?", "主渠道").Count(&named).Error; err != nil {
		t.Fatalf("统计渠道名快照已回填的日志失败: %v", err)
	}
	if named != 2 {
		t.Errorf("渠道名快照为「主渠道」的日志 = %d 条, want 2", named)
	}
	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if !optionRowExists(t, main, marker) {
			t.Errorf("排除故障后重跑没有留下标记 %s", marker)
		}
	}
	assertNoSysError(t, errorLog)
}
