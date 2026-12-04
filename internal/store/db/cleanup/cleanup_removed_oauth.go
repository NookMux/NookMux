package dbcleanup

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RemovedOAuthTables 是已下线的自定义 OAuth 提供商留下的两张表。DropRemovedOAuthStructure 按这份清单删表；迁移的目标库
// 不带 Force 做空库检查时按它认出这两张旧表（见 dbmigrate 的 legacyTablesDroppedOrRenamed）。
var RemovedOAuthTables = []string{"custom_oauth_providers", "user_oauth_bindings"}

// DropRemovedOAuthStructure 删除 Telegram 登录、Discord OAuth 与自定义 OAuth 提供商下线后留下的结构：users 表的
// discord_id、telegram_id 两列与 custom_oauth_providers、user_oauth_bindings 两张表。user 是 users 表的模型，删除旧列时
// 按它定位表。db 是执行语句的连接：对账迁移给出执行器传入的句柄。
//
// 必须排在 AutoMigrate 之前：SQLite 上删列会重建表，表上的索引随旧表一起消失，要由
// 随后的 AutoMigrate 建齐。删表用连接上的 DROP TABLE IF EXISTS：MySQL 迁移器的 DropTable
// 在内部另取一条连接，对账迁移拿到的句柄只能经执行器的专用连接执行语句。
//
// 幂等：列、表已经不在就是清理完毕的状态，由 HasColumn、HasTable 判定并跳过——没有可
// 清理的对象不算错误，此外的失败一律返回错误，由调用方终止迁移。
func DropRemovedOAuthStructure(db *gorm.DB, user any) error {
	migrator := db.Migrator()

	for _, column := range []string{"discord_id", "telegram_id"} {
		if !migrator.HasColumn(user, column) {
			continue
		}
		if err := migrator.DropColumn(user, column); err != nil {
			return fmt.Errorf("drop column users.%s failed: %w", column, err)
		}
		common.SysLog("dropped column users." + column)
	}

	for _, table := range RemovedOAuthTables {
		if !migrator.HasTable(table) {
			continue
		}
		if err := db.Exec("DROP TABLE IF EXISTS ?", clause.Table{Name: table}).Error; err != nil {
			return fmt.Errorf("drop table %s failed: %w", table, err)
		}
		common.SysLog("dropped table " + table)
	}
	return nil
}
