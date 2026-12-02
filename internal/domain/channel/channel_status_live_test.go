package channel_test

import (
	"testing"

	"github.com/gin-gonic/gin"

	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestLiveChannelStatusCallersHandleStoreResult 清空当前库并走生产启动路径建表，在真实数据库上复验
// 渠道自动启停的调用方对存储层结果的处理。
func TestLiveChannelStatusCallersHandleStoreResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	assertDisableChannelTreatsWriteFailureAsFailure(t)
	assertDisableChannelNotifiesAfterStatusChange(t)
	assertEnableChannelTreatsWriteFailureAsFailure(t)
}

// TestLiveCacheGetRandomSatisfiedChannelReturnsPriorityCountError 清空当前库并走生产启动路径建表，
// 在真实数据库上复验 auto 分组选渠道时优先级档数统计失败的错误返回。
func TestLiveCacheGetRandomSatisfiedChannelReturnsPriorityCountError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	assertAutoGroupSelectionReturnsPriorityCountError(t)
}
