package dbcleanup

import "github.com/NookMux/NookMux/internal/store/db"

// CleanupRemovedTokenSetting 删除已下线的配置键 token_setting.max_user_tokens 所在的行
// （d9d44b281，该上限已固定为 1000，不再从数据库读取）。由主节点在启动迁移里、
// AutoMigrate 之后调用，每次启动都执行。
//
// 键已经不在就是清理完毕的状态，什么都不做——没有可清理的对象不算错误；此外的失败
// 一律返回错误，由调用方终止迁移。主库连接尚未建立时不执行清理，返回错误。
func CleanupRemovedTokenSetting() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("removed token setting cleanup")
	}
	return removeOptionRow("token_setting.max_user_tokens")
}
