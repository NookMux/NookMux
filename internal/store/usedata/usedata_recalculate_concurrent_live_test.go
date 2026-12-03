package usedatastore_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// mysqlUnknownSystemVariable 是 MySQL 报「未知的系统变量」时的错误码。
const mysqlUnknownSystemVariable = 1193

// sessionSystemVariable 依次按 names 读出会话级的系统变量，返回第一个读得到的取值；names 里的变量
// 在这个 MySQL 上都不存在时 found 为 false。MySQL 报「未知的系统变量」说明这个版本没有这个变量，
// 接着读下一个名字；查询因别的原因失败属于环境问题，直接判测试失败，不能当成变量不存在。
func sessionSystemVariable(t *testing.T, names ...string) (value string, found bool) {
	t.Helper()

	for _, name := range names {
		err := dbstore.DB.Raw("SELECT @@session." + name).Scan(&value).Error
		if err == nil {
			return value, true
		}
		var mysqlErr *mysql.MySQLError
		if !errors.As(err, &mysqlErr) || mysqlErr.Number != mysqlUnknownSystemVariable {
			t.Fatalf("读取会话级系统变量 @@session.%s 失败: %v", name, err)
		}
	}
	return "", false
}

// recalculationWaitLimit 是放行之后等待两个重算结束的时限。
const recalculationWaitLimit = 60 * time.Second

// recalculationName 给出第 index 个重算在报错信息里的叫法。
func recalculationName(index int) string {
	if index == 0 {
		return "先到的重算"
	}
	return "后到的重算"
}

// waitRecalculations 等待 started 个重算结束：每个重算结束时往 done 里送上自己的序号。超过时限
// 仍有没结束的，判测试失败并指出是哪一个重算没有结束。
func waitRecalculations(t *testing.T, started int, done <-chan int) {
	t.Helper()

	pending := map[int]bool{}
	for index := range started {
		pending[index] = true
	}
	timeout := time.After(recalculationWaitLimit)
	for len(pending) > 0 {
		select {
		case index := <-done:
			delete(pending, index)
		case <-timeout:
			var stuck []string
			for index := range started {
				if pending[index] {
					stuck = append(stuck, recalculationName(index))
				}
			}
			t.Fatalf("%s在 %s 内没有结束", strings.Join(stuck, "、"), recalculationWaitLimit)
		}
	}
}

// TestLiveSessionSystemVariableFallsBackToOlderName 系统变量在 MySQL 的不同版本上名字不同时，
// 前一个名字读不到就读后一个；所有的名字都读不到才是判定不了。
func TestLiveSessionSystemVariableFallsBackToOlderName(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindMySQL {
		t.Skip("按 MySQL 的错误码分辨系统变量不存在")
	}
	bootQuotaDataStore(t)

	value, found := sessionSystemVariable(t, "no_such_variable", "transaction_isolation")
	require.True(t, found, "第二个名字存在时应读到取值")
	require.NotEmpty(t, value)

	_, found = sessionSystemVariable(t, "no_such_variable", "no_such_variable_either")
	require.False(t, found, "两个名字都不存在时应报告判定不了")
}

// TestLiveRecalculateQuotaDataConcurrentSameRange MySQL 默认的可重复读下，同一时间范围的两个
// 重算并发执行：先到的重算在事务里删完第一批旧聚合行之后，后到的重算才开始取主键。后到的
// 重算取主键时仍看得到这些行，删除却对它们不生效，以 dbstore.ErrDeleteStalled 失败并整体
// 回滚；先到的重算完成，区间内恰为它的重算结果、没有重复行。随后重试一次成功。
//
// 事务隔离级别的系统变量名随 MySQL 版本不同：5.7.20 起是 transaction_isolation，之前只有
// tx_isolation，两个名字依次去读。两个名字都读不到时判定不了隔离级别，跳过；读出来的不是可重复
// 读时本用例的行为不会出现，同样跳过。
func TestLiveRecalculateQuotaDataConcurrentSameRange(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindMySQL {
		t.Skip("同一时间范围的并发重算以 ErrDeleteStalled 失败是 MySQL 可重复读下的行为")
	}
	bootQuotaDataStore(t)
	isolation, found := sessionSystemVariable(t, "transaction_isolation", "tx_isolation")
	if !found {
		t.Skip("当前 MySQL 上既没有 @@session.transaction_isolation 也没有 @@session.tx_isolation，判定不了会话的事务隔离级别")
	}
	if isolation != "REPEATABLE-READ" {
		t.Skipf("当前会话的事务隔离级别是 %s，不是可重复读", isolation)
	}

	storetest.InsertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart, 250))
	storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, quotaLogRows())

	// 先到的重算删完第一条删除语句后停在这个回调里，直到放行。
	paused, selected, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var pauseOnce, selectOnce sync.Once
	// armed 为 true 之后，下一条取主键的查询属于后到的重算。
	var armed atomic.Bool
	const pauseCallback = "live_test:pause_after_first_quota_data_delete"
	require.NoError(t, dbstore.DB.Callback().Delete().After("gorm:delete").Register(pauseCallback, func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != "quota_data" {
			return
		}
		pauseOnce.Do(func() {
			close(paused)
			<-release
		})
	}))
	t.Cleanup(func() { require.NoError(t, dbstore.DB.Callback().Delete().Remove(pauseCallback)) })
	const selectCallback = "live_test:latecomer_selects_quota_data_keys"
	require.NoError(t, dbstore.DB.Callback().Query().After("gorm:query").Register(selectCallback, func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != "quota_data" || !armed.Load() {
			return
		}
		selectOnce.Do(func() { close(selected) })
	}))
	t.Cleanup(func() { require.NoError(t, dbstore.DB.Callback().Query().Remove(selectCallback)) })

	// 每个重算结束时往 done 里送上自己的序号，0 是先到的重算，1 是后到的。
	errs := make([]error, 2)
	done := make(chan int, 2)
	go func() {
		errs[0] = usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeEnd)
		done <- 0
	}()
	select {
	case <-paused:
	case <-time.After(60 * time.Second):
		close(release)
		waitRecalculations(t, 1, done)
		t.Fatalf("先到的重算没有走到删除旧聚合行这一步: %v", errs[0])
	}
	// 先到的重算停在事务里：第一批旧聚合行已删、尚未提交。此时后到的重算开始。
	armed.Store(true)
	go func() {
		errs[1] = usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeEnd)
		done <- 1
	}()
	latecomerSelected := true
	select {
	case <-selected:
	case <-time.After(30 * time.Second):
		latecomerSelected = false
	}
	close(release)
	waitRecalculations(t, 2, done)

	require.True(t, latecomerSelected, "后到的重算应在先到的重算放行之前取完主键")
	require.NoError(t, errs[0], "先到的重算")
	require.ErrorIs(t, errs[1], dbstore.ErrDeleteStalled, "后到的重算")
	// 后到的重算整体回滚：区间内只有先到的重算结果，没有重复行。
	recalculated := quotaRowsIn(t, quotaRangeStart, quotaRangeEnd)
	require.Len(t, recalculated, 2)
	assert.Equal(t, 1, recalculated[0].UserID)
	assert.Equal(t, 10, recalculated[0].Count)
	assert.Equal(t, 2, recalculated[1].UserID)
	assert.Equal(t, 5, recalculated[1].Count)
	assert.Equal(t, 2, recalculated[1].FailCount)

	require.NoError(t, usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeEnd))
	assert.Len(t, quotaRowsIn(t, quotaRangeStart, quotaRangeEnd), 2, "重试成功，仍没有重复行")
}
