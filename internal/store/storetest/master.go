package storetest

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
)

// RunAsMaster 让本测试进程以主节点身份执行启动迁移：AutoMigrate 与数据回填只在
// 主节点执行，生产进程未设置 NODE_TYPE 时就是主节点，测试进程里该开关默认关闭。
// 测试结束时复原。
func RunAsMaster(t testing.TB) {
	t.Helper()
	isMaster := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = isMaster })
}
