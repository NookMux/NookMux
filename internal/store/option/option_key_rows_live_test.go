package optionstore_test

import (
	"strconv"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedOptionValue 读回配置项 key 的取值，配置项不存在时 found 为 false。
func storedOptionValue(t *testing.T, key string) (value string, found bool) {
	t.Helper()

	options, err := optionstore.AllOption()
	require.NoError(t, err)
	for _, option := range options {
		if option.Key == key {
			return option.Value, true
		}
	}
	return "", false
}

// TestLiveOptionKeyRows 一次性迁移标记与按键删除在真实数据库上的行为。key 是保留字列，
// 两种读写的条件都按各方言引用这一列：标记不在表里时报告没有做过，写入之后取值是 true，
// 重复写入不改写取值；按键删除只删列出的键，要删的键超过 dbstore.MaxInListItems 时分块删除，
// 返回删除的总行数。
func TestLiveOptionKeyRows(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	const marker = "data_migration.live_marker.v1.done"
	done, err := optionstore.IsDataMigrationDone(marker)
	require.NoError(t, err)
	assert.False(t, done, "标记不在表里时不应报告做过")

	require.NoError(t, optionstore.MarkDataMigrationDone(marker))
	done, err = optionstore.IsDataMigrationDone(marker)
	require.NoError(t, err)
	assert.True(t, done, "标记写入之后应报告做过")
	value, found := storedOptionValue(t, marker)
	require.True(t, found, "标记写入之后配置项应存在")
	assert.Equal(t, "true", value)

	require.NoError(t, optionstore.MarkDataMigrationDone(marker))
	value, found = storedOptionValue(t, marker)
	require.True(t, found)
	assert.Equal(t, "true", value, "重复写入不应改写标记的取值")

	// 按键删除：要删的键超过一块。
	const count = 2*dbstore.MaxInListItems + 1
	keys := make([]string, 0, count)
	rows := make([]optionstore.Option, 0, count+1)
	for i := 0; i < count; i++ {
		key := "live-legacy-" + strconv.Itoa(i)
		keys = append(keys, key)
		rows = append(rows, optionstore.Option{Key: key, Value: "old"})
	}
	rows = append(rows, optionstore.Option{Key: "live-keep", Value: "kept"})
	require.NoError(t, dbstore.DB.InsertBatches(&rows))

	deleted, err := optionstore.DeleteOptions(keys)
	require.NoError(t, err)
	assert.Equal(t, int64(count), deleted)

	deleted, err = optionstore.DeleteOptions(nil)
	require.NoError(t, err)
	assert.Equal(t, int64(0), deleted)

	options, err := optionstore.AllOption()
	require.NoError(t, err)
	remaining := make(map[string]string, len(options))
	for _, option := range options {
		remaining[option.Key] = option.Value
	}
	assert.Equal(t, "true", remaining[marker])
	assert.Equal(t, "kept", remaining["live-keep"], "没有列出的配置项应保持不变")
	var left []string
	for _, key := range keys {
		if _, ok := remaining[key]; ok {
			left = append(left, key)
		}
	}
	assert.Empty(t, left, "列出的配置项应全部删除")
}
