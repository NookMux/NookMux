package storetest

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
)

// RunAsMaster 让本测试进程以主节点身份启动：经执行器的迁移与每次启动的处理只在主节点执行，从节点只核对
// 库里的版本。生产进程未设置 NODE_TYPE 时就是主节点，测试进程里该开关默认关闭。
// 测试结束时复原。
func RunAsMaster(t testing.TB) {
	t.Helper()
	isMaster := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = isMaster })
}
