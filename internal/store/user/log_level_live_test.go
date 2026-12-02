package userstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/require"
)

// failingWrite 是用户域里一处没有错误出口的写入：inject 让随后的写入失败并返回撤销注入的函数，call 执行写入。
type failingWrite struct {
	name   string
	inject func(t *testing.T) (stop func())
	call   func()
	want   string // 应记入系统错误日志的失败原因的开头
}

// assertWritesLoggedAsError 逐个执行写入：写入失败时照常返回，失败原因带着注入的数据库错误记入系统错误日志。
func assertWritesLoggedAsError(t *testing.T, writes []failingWrite) {
	t.Helper()

	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)
			stop := write.inject(t)

			write.call()

			stop()
			logtest.AssertFailureLoggedAsError(t, regular, failures, write.want+testsupport.FaultError.Error())
		})
	}
}

// TestLiveUserWriteFailuresLoggedAsError 用户域里没有错误出口的写入失败时函数照常返回，失败原因记入系统错误日志：直接
// 写入的已用额度与请求数、多媒体转换计数、用户操作日志；批量更新开启时已用额度与请求数先暂存，由批量落库合并写入，
// 这一步是统计增量的唯一落库途径，落库失败的原因同样记入系统错误日志。
func TestLiveUserWriteFailuresLoggedAsError(t *testing.T) {
	bootUserErrorStore(t)
	userID := testsupport.SeedUser(t, "log-level-write", nil)
	previousBatchUpdate := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	t.Cleanup(func() { common.BatchUpdateEnabled = previousBatchUpdate })

	assertWritesLoggedAsError(t, []failingWrite{
		{
			name:   "已用额度与请求数",
			inject: func(t *testing.T) func() { return testsupport.FailUpdates(t, testsupport.TableOf("users")) },
			call:   func() { userstore.UpdateUserUsedQuotaAndRequestCount(userID, 5) },
			want:   "failed to update user used quota and request count: ",
		},
		{
			name:   "多媒体转换计数",
			inject: func(t *testing.T) func() { return testsupport.FailUpdates(t, testsupport.TableOf("users")) },
			call:   func() { userstore.IncrementMediaConvertedCount(userID, 1, 2) },
			want:   "failed to update user media converted count: ",
		},
		{
			name:   "操作日志",
			inject: func(t *testing.T) func() { return testsupport.FailCreates(t, testsupport.TableOf("logs")) },
			call:   func() { userstore.RecordLog(userID, logstore.LogTypeManage, "log-level manage") },
			want:   "failed to record log: ",
		},
		{
			name:   "带管理员信息的操作日志",
			inject: func(t *testing.T) func() { return testsupport.FailCreates(t, testsupport.TableOf("logs")) },
			call: func() {
				userstore.RecordLogWithAdminInfo(userID, logstore.LogTypeManage, "log-level admin", map[string]interface{}{"admin_id": 1})
			},
			want: "failed to record log: ",
		},
	})

	t.Run("批量落库的余额、已用额度与请求数", func(t *testing.T) {
		common.BatchUpdateEnabled = true
		t.Cleanup(func() { common.BatchUpdateEnabled = false })
		dbstore.ResetBatchUpdateStores()
		t.Cleanup(dbstore.ResetBatchUpdateStores)
		userstore.UpdateUserUsedQuotaAndRequestCount(userID, 5)
		regular, failures := logtest.CaptureSysWriters(t)
		stop := testsupport.FailUpdates(t, testsupport.TableOf("users"))

		dbstore.BatchUpdate()

		stop()
		logtest.AssertFailureLoggedAsError(t, regular, failures,
			"failed to batch update user quota, used quota and request count: "+testsupport.FaultError.Error())
	})
}

// TestLiveUserQuotaCacheSyncFailureLoggedAsError 余额变动已经落库，随后把变动同步到配额缓存失败：缓存里的余额从此与数据库
// 不一致，同步失败的原因记入系统错误日志。
func TestLiveUserQuotaCacheSyncFailureLoggedAsError(t *testing.T) {
	bootUserErrorStore(t)
	userID := testsupport.SeedUser(t, "log-level-quota", nil)
	testsupport.FailUserCacheInvalidation(t)

	changes := []struct {
		name string
		call func() error
		want string // 应记入系统错误日志的失败原因的开头
	}{
		{"增加余额", func() error { return userstore.IncreaseUserQuota(userID, 10) }, "failed to increase user quota: "},
		{"扣减余额", func() error { return userstore.DecreaseUserQuota(userID, 10) }, "failed to decrease user quota: "},
	}
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)

			require.NoError(t, change.call(), "余额变动应已落库")
			runtime.WaitRelayTasks()

			logtest.AssertFailureLoggedAsError(t, regular, failures, change.want, testsupport.ClosedRedisClientError)
		})
	}
}

// TestLiveUserCacheMaintenanceAfterReadKeptOnRegularLog 读库成功之后对配额缓存的回写、冷初始化与失效是尽力而为的缓存
// 维护：读到的数据来自数据库，维护失败只意味着下一次读取继续回源，失败原因只记普通日志。
func TestLiveUserCacheMaintenanceAfterReadKeptOnRegularLog(t *testing.T) {
	bootUserErrorStore(t)
	userID := testsupport.SeedUser(t, "log-level-maintain", map[string]any{"setting": "{}"})
	testsupport.FailUserCacheInvalidation(t)

	reads := []struct {
		name string
		call func() error
		want string // 只应记在普通日志里的说明的开头
	}{
		{"读余额后回写", func() error { _, err := userstore.GetUserQuota(userID, true); return err }, "failed to update user quota cache: "},
		{"读分组后失效", func() error { _, err := userstore.GetUserGroup(userID, true); return err }, "failed to invalidate user cache: "},
		{"读设置后失效", func() error { _, err := userstore.GetUserSetting(userID, true); return err }, "failed to invalidate user cache: "},
		{"读用户名后失效", func() error { _, err := userstore.GetUsernameById(userID, true); return err }, "failed to invalidate user cache: "},
		{
			"读缓存快照后冷初始化",
			func() error {
				cache, err := userstore.GetUserCache(userID)
				if err == nil && cache.Id != userID {
					t.Errorf("GetUserCache 返回的快照属于用户 %d, want 用户 %d", cache.Id, userID)
				}
				return err
			},
			"failed to init user status cache: ",
		},
	}
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)

			require.NoError(t, read.call(), "读取应从数据库拿到数据")
			runtime.WaitRelayTasks()

			// Redis 客户端已关闭时各个操作包装原因的层次不同，只核对最里层的原因与说明在同一行。
			logtest.AssertKeptOnRegularLog(t, regular, failures, read.want, testsupport.ClosedRedisClientError)
		})
	}
}
