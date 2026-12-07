package channelstore_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// errReadFailed 是故障注入让读取失败时返回的错误。
var errReadFailed = errors.New("注入的读取错误")

// readMatcher 判断一条即将执行的读取语句是否是故障注入的目标。
type readMatcher func(tx *gorm.DB) bool

var readFaultSequence atomic.Int64

// failReads 让 match 命中的读取语句在执行前即以 errReadFailed 失败，返回的函数撤销注入，
// 测试结束时也会撤销。作为子查询被拼进其它语句的空跑（DryRun）不算一次读取：让它
// 失败只会让外层语句拼出空的括号。
func failReads(t *testing.T, match readMatcher) (stop func()) {
	t.Helper()

	queries := dbstore.DB.Callback().Query()
	name := fmt.Sprintf("channelstore_test:fail_reads_%d", readFaultSequence.Add(1))
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if !tx.DryRun && match(tx) {
			_ = tx.AddError(errReadFailed)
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

// tableReads 命中对 table 的全部读取。
func tableReads(table string) readMatcher {
	return func(tx *gorm.DB) bool {
		return tx.Statement.Table == table
	}
}

// tableReadsFrom 命中对 table 的第 from 次及之后的读取（从 1 计）。
func tableReadsFrom(table string, from int) readMatcher {
	var seen atomic.Int64
	return func(tx *gorm.DB) bool {
		if tx.Statement.Table != table {
			return false
		}
		return seen.Add(1) >= int64(from)
	}
}

// tableCounts 命中对 table 做 count(*) 的读取。
func tableCounts(table string) readMatcher {
	return func(tx *gorm.DB) bool {
		_, isCount := tx.Statement.Dest.(*int64)
		return isCount && tx.Statement.Table == table
	}
}

// captureSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// requireLogLineMentioning 断言 logs 里的某一行同时提到 wants 里的每一段。
func requireLogLineMentioning(t *testing.T, logs *bytes.Buffer, wants ...string) {
	t.Helper()

	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		matched := true
		for _, want := range wants {
			matched = matched && strings.Contains(line, want)
		}
		if matched {
			return
		}
	}
	t.Errorf("日志里没有同时提到 %q 的一行，得到: %q", wants, logs.String())
}

// useMemoryCache 让渠道选择走内存缓存（enabled 为 true）或数据库，测试结束时复原开关。
func useMemoryCache(t *testing.T, enabled bool) {
	t.Helper()

	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = enabled
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })
}

// assertSortedStrings 断言 items 排序后等于 want；空切片与 nil 视为相等。
func assertSortedStrings(t *testing.T, items, want []string) {
	t.Helper()

	got := slices.Clone(items)
	slices.Sort(got)
	if len(got) == 0 {
		got = nil
	}
	if !slices.Equal(got, want) {
		t.Errorf("得到 %q, want %q", got, want)
	}
}

// abilityChannelRow 是 seedAbilityChannel 写入的一个渠道及其能力。
type abilityChannelRow struct {
	name     string
	groups   string // 渠道所属分组，逗号分隔
	models   string // 渠道提供的模型，逗号分隔
	priority int64
	enabled  bool   // 渠道与能力是否启用
	tag      string // 渠道与能力的标签，为空时不写标签列
}

// seedAbilityChannel 以 map 行写入一个渠道，并为它的每个（分组 × 模型）写一条能力，
// 能力的启用状态、优先级与标签取自渠道。返回渠道主键。
func seedAbilityChannel(t *testing.T, row abilityChannelRow) int {
	t.Helper()

	status := common.ChannelStatusManuallyDisabled
	if row.enabled {
		status = common.ChannelStatusEnabled
	}
	channelValues := map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + row.name,
		"name":         row.name,
		"status":       status,
		"models":       row.models,
		"group":        row.groups,
		"priority":     row.priority,
		"weight":       0,
		"base_url":     "http://127.0.0.1:1",
		"created_time": time.Now().Unix(),
	}
	if row.tag != "" {
		channelValues["tag"] = row.tag
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(channelValues).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", row.name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: row.name}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", row.name, err)
	}
	if len(ids) != 1 {
		t.Fatalf("渠道 %s 的主键 = %v, want 恰好一个", row.name, ids)
	}
	for _, group := range strings.Split(row.groups, ",") {
		for _, model := range strings.Split(row.models, ",") {
			abilityValues := map[string]any{
				"group":      group,
				"model":      model,
				"channel_id": ids[0],
				"enabled":    row.enabled,
				"priority":   row.priority,
				"weight":     0,
			}
			if row.tag != "" {
				abilityValues["tag"] = row.tag
			}
			if err := dbstore.DB.Model(&channelstore.Ability{}).Create(abilityValues).Error; err != nil {
				t.Fatalf("写入渠道 %s 在分组 %s 下模型 %s 的能力失败: %v", row.name, group, model, err)
			}
		}
	}
	return ids[0]
}
