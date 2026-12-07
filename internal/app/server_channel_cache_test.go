package app

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// warmModel 是渠道缓存预热用例里渠道提供的模型。
const warmModel = "warm-model"

// errChannelCacheReadFailed 是故障注入让渠道缓存重建时的读取失败时返回的错误。
var errChannelCacheReadFailed = errors.New("注入的渠道缓存读取错误")

// openAppTestDB 用临时文件上的 SQLite 句柄替换主库与日志库句柄，按 models 建表；测试结束时
// 关闭连接并复原句柄。
func openAppTestDB(t *testing.T, models ...any) {
	t.Helper()

	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "app.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("迁移 SQLite 测试库失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB, dbstore.LOG_DB = handle, handle

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
	})
}

// useMemoryCache 打开内存渠道缓存，测试结束后复原开关。
func useMemoryCache(t *testing.T) {
	t.Helper()

	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })
}

// seedEnabledChannel 以 map 行写入 default 分组下启用、提供 warmModel 的渠道，返回渠道主键；
// 不写能力行。
func seedEnabledChannel(t *testing.T, name string) int {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + name,
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"models":       warmModel,
		"group":        "default",
		"base_url":     "http://127.0.0.1:1",
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	return ids[0]
}

var channelCacheFaultSequence atomic.Int64

// failChannelCacheReads 让对 table 的读取在执行前即以 errChannelCacheReadFailed 失败，返回的函数
// 撤销注入，测试结束时也会撤销。
func failChannelCacheReads(t *testing.T, table string) (stop func()) {
	t.Helper()

	queries := dbstore.DB.Callback().Query()
	name := fmt.Sprintf("app_test:fail_channel_cache_reads_%d", channelCacheFaultSequence.Add(1))
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(errChannelCacheReadFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// assertWarmChannelCacheReturnsReadError 渠道缓存预热时读取渠道或渠道能力失败，错误返回给启动流程。
func assertWarmChannelCacheReturnsReadError(t *testing.T) {
	t.Helper()

	for _, table := range []string{"channels", "abilities"} {
		stop := failChannelCacheReads(t, table)
		err := warmChannelCache()
		stop()
		if !errors.Is(err, errChannelCacheReadFailed) {
			t.Errorf("读取 %s 失败时预热渠道缓存: err = %v, want %v", table, err, errChannelCacheReadFailed)
		}
	}
}

// panicChannelCacheBuildOnce 让随后第一次渠道缓存构建在读能力表时以 injected 崩溃，之后的构建不受影响；
// 返回的函数撤销注入，测试结束时也会撤销。
func panicChannelCacheBuildOnce(t *testing.T, injected error) (stop func()) {
	t.Helper()

	var once atomic.Bool
	queries := dbstore.DB.Callback().Query()
	name := fmt.Sprintf("app_test:panic_channel_cache_build_%d", channelCacheFaultSequence.Add(1))
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" && once.CompareAndSwap(false, true) {
			panic(injected)
		}
	}); err != nil {
		t.Fatalf("注册崩溃注入回调失败: %v", err)
	}
	var remove sync.Once
	stop = func() {
		remove.Do(func() {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除崩溃注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// assertWarmChannelCacheRebuildsAbilitiesAfterPanic 渠道缓存构建崩溃时，预热随即重建渠道能力表并再次构建，
// 返回 nil，能力表与缓存都已就绪。
func assertWarmChannelCacheRebuildsAbilitiesAfterPanic(t *testing.T) {
	t.Helper()

	channelID := seedEnabledChannel(t, "warm-channel")
	panicChannelCacheBuildOnce(t, errors.New("注入的渠道缓存构建崩溃"))

	if err := warmChannelCache(); err != nil {
		t.Fatalf("缓存构建 panic 后预热渠道缓存: %v", err)
	}
	var abilities int64
	if err := dbstore.DB.Model(&channelstore.Ability{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelID}).Count(&abilities).Error; err != nil {
		t.Fatalf("统计渠道 %d 的能力行失败: %v", channelID, err)
	}
	if abilities != 1 {
		t.Errorf("重建后渠道 %d 的能力行数 = %d, want 1", channelID, abilities)
	}
	selected, err := channelstore.GetRandomSatisfiedChannel("default", warmModel, 0, -1, 0)
	if err != nil || selected == nil || selected.Id != channelID {
		t.Errorf("预热后从缓存选渠道: channel = %v, err = %v, want 渠道 %d", selected, err, channelID)
	}
}

func TestWarmChannelCacheReturnsReadError(t *testing.T) {
	openAppTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})
	useMemoryCache(t)
	assertWarmChannelCacheReturnsReadError(t)
}

func TestWarmChannelCacheRebuildsAbilitiesAfterPanic(t *testing.T) {
	openAppTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})
	useMemoryCache(t)
	assertWarmChannelCacheRebuildsAbilitiesAfterPanic(t)
}
