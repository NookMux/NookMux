package channel_test

import (
	"testing"

	"github.com/gin-gonic/gin"

	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestLiveCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreError 清空当前库并走生产启动路径建表，
// 在真实数据库上复验 auto 分组选渠道时的错误返回。
func TestLiveCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	selectChannelsFromDatabase(t)
	useAutoGroups(t, "default", probeUserGroup)
	assertAutoGroupSelectionReturnsStoreError(t)
}

// TestLiveCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreErrorOfLaterGroup 清空当前库并走生产启动路径建表，
// 在真实数据库上复验轮到后一个分组才查询失败时的错误返回。
func TestLiveCacheGetRandomSatisfiedChannelAutoGroupReturnsStoreErrorOfLaterGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	assertAutoGroupSelectionReturnsStoreErrorOfLaterGroup(t)
}
