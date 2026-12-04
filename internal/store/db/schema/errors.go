package dbschema

import "errors"

// 执行器返回的错误的判定值：启动失败的原因由调用方按 errors.Is 区分，错误信息里带着定位所需的细节。
var (
	// ErrLockHeld 表示等迁移锁到达上限时它仍由另一个副本持有。等迁移锁期间调用方取消上下文不属于这一种：
	// 那样的错误包装上下文的错误。SQLite 上取写锁的等待不随调用方的取消中断，等待上限到点时仍然是这一种。
	ErrLockHeld = errors.New("另一个副本正在迁移")
	// ErrLockLost 表示迁移期间持锁连接断开，或者释放时发现锁已经不由本会话持有。
	ErrLockLost = errors.New("迁移锁在迁移期间丢失")
	// ErrLockPooler 表示取锁的连接前后对应的不是同一个数据库会话：连接经过了事务级连接池。
	ErrLockPooler = errors.New("取到迁移锁的连接不是持有它的数据库会话，连接经过了事务级连接池，迁移锁要求直连数据库或者经过会话级连接池")
	// ErrStatementBlocked 表示一条迁移语句在等锁上限之内没有拿到锁，或者（openGauss）没有在等锁上限之内执行完。
	// 调用方取消上下文而中止的语句不属于这一种：那样的错误包装上下文的错误。
	ErrStatementBlocked = errors.New("迁移语句被其它会话的锁挡住")
	// ErrChecksumMismatch 表示库里已应用版本的校验和与程序里的脚本不一致。
	ErrChecksumMismatch = errors.New("已应用的脚本与程序里的脚本不一致")
	// ErrNameMismatch 表示库里某个版本号上的名称与程序里同一个版本号的名称不同。
	ErrNameMismatch = errors.New("版本号相同而名称不同")
	// ErrUnknownVersion 表示库里有程序不认识的版本，并且它没有声明为 rollback_safe。
	ErrUnknownVersion = errors.New("库里有程序不认识的版本")
	// ErrRollbackSafeUnset 表示登记版本时没有声明 rollback_safe。
	ErrRollbackSafeUnset = errors.New("登记版本时没有声明 rollback_safe")
	// ErrBatchReentered 表示 Batch 在另一个 Batch 还没有返回时又被调用：Go 迁移在 Batch 的函数里又调用了
	// Batch，或者在多个 goroutine 里并发调用。这一次调用没有执行。
	ErrBatchReentered = errors.New("Batch 不能嵌套调用，也不能并发调用")
)
