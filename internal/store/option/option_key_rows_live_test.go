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
	"gorm.io/gorm/clause"
)

// TestLiveOptionKeyRows 按键读写与按键删除配置行在真实数据库上的行为。key 是保留字列，读写的条件都按各方言
// 引用这一列：按键读取在行还不存在时报告没有，写入之后按键读得到取值；按键删除只删列出的键，要删的键超过
// dbstore.MaxInListItems 时分块删除，返回删除的总行数。
func TestLiveOptionKeyRows(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	// 按键读取：条件是 key 列的等值比较，列名交给 GORM 按各方言引用。
	readByKey := func(key string) (value string, found bool) {
		var rows []optionstore.Option
		require.NoError(t, dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).Find(&rows).Error)
		require.LessOrEqual(t, len(rows), 1, "按键读取至多命中一行")
		if len(rows) == 0 {
			return "", false
		}
		return rows[0].Value, true
	}

	const probeKey = "live-key-rows-probe"
	_, found := readByKey(probeKey)
	assert.False(t, found, "行还不存在时按键读取应报告没有")

	require.NoError(t, dbstore.DB.Create(&optionstore.Option{Key: probeKey, Value: "probe"}).Error)
	value, found := readByKey(probeKey)
	require.True(t, found, "写入之后按键读取应读到这一行")
	assert.Equal(t, "probe", value)

	// 按键删除：要删的键超过一块。
	const count = 2*dbstore.MaxInListItems + 1
	keys := make([]string, 0, count)
	rows := make([]optionstore.Option, 0, count)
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
	assert.Equal(t, "probe", remaining[probeKey], "没有列出的配置项应保持不变")
	assert.Equal(t, "kept", remaining["live-keep"], "没有列出的配置项应保持不变")
	var left []string
	for _, key := range keys {
		if _, ok := remaining[key]; ok {
			left = append(left, key)
		}
	}
	assert.Empty(t, left, "列出的配置项应全部删除")
}
