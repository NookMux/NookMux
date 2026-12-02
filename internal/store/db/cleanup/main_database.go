package dbcleanup

import "fmt"

// mainDatabaseNotConnected 返回启动期清理在主库连接尚未建立时的错误，name 写明是哪一项清理。
// 此时清理没有执行，不能报告成清理完成。
func mainDatabaseNotConnected(name string) error {
	return fmt.Errorf("%s: main database is not connected", name)
}
