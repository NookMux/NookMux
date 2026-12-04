package dbmigrate

import (
	"fmt"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/option"
)

// handleContext 用全局句柄实现 dbschema.Context：启动路径按一次性迁移标记调用数据版本的函数时，经它把句柄交给
// 函数。执行语句的句柄是主库句柄或日志库句柄，Batch 在这个句柄上经 Transaction 开启一个事务，事务里的上下文的
// DB 是事务句柄；主库句柄供日志库轨道的数据版本读主库。
type handleContext struct {
	// handle 是执行语句的句柄。
	handle *dbstore.Handle
	// main 是主库句柄。
	main *dbstore.Handle
}

// mainHandleContext 给出在主库句柄上执行数据版本的上下文。
func mainHandleContext() handleContext {
	return handleContext{handle: dbstore.DB, main: dbstore.DB}
}

// logHandleContext 给出在日志库句柄上执行数据版本的上下文，主库句柄供数据版本读主库。
func logHandleContext() handleContext {
	return handleContext{handle: dbstore.LOG_DB, main: dbstore.DB}
}

// DB 返回执行语句的句柄。
func (c handleContext) DB() *dbstore.Handle {
	return c.handle
}

// Batch 让 fn 在执行语句的句柄的一个事务里执行，fn 收到的上下文的 DB 是事务句柄；fn 返回错误即回滚。
func (c handleContext) Batch(fn func(dbschema.Context) error) error {
	return c.handle.Transaction(func(tx *dbstore.Handle) error {
		return fn(handleContext{handle: tx, main: c.main})
	})
}

// MainDB 返回主库句柄。
func (c handleContext) MainDB() *dbstore.Handle {
	return c.main
}

// Kind 返回执行语句的句柄所连数据库的种类。
func (c handleContext) Kind() dialect.Kind {
	return c.handle.Kind()
}

// mainDatabaseNotConnected 返回启动路径在主库连接尚未建立时调用数据版本的错误，name 写明是哪一个数据版本。
// 此时数据版本没有执行，不能报告成已经做完。
func mainDatabaseNotConnected(name string) error {
	return fmt.Errorf("%s: main database is not connected", name)
}

// runMarkedMigration 是启动路径调用一个带一次性迁移标记的数据版本的方式：标记已经在主库 options 表里时
// 不执行；否则经 ctx 执行数据版本的函数，函数返回之后写标记。where 写在标记读取或写入失败的错误里。
// 标记读取失败时不执行数据版本——读取失败不代表这项数据版本没有做过，照常执行会把只该完整跑一次的处理再跑一遍。
// 标记写入失败时返回错误，这时数据版本已经做完，函数可以重复执行，下次启动重跑是安全的。
func runMarkedMigration(marker, where string, ctx handleContext, run func(dbschema.Context) error) error {
	done, err := optionstore.IsDataMigrationDone(marker)
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if done {
		return nil
	}
	if err := run(ctx); err != nil {
		return err
	}
	if err := optionstore.MarkDataMigrationDone(marker); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}
