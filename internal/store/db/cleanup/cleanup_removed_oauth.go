package dbcleanup

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RemovedOAuthTables 是已下线的自定义 OAuth 提供商留下的两张表。DropRemovedOAuthStructure 按这份清单删表；迁移的目标库
// 不带 Force 做空库检查时按它认出这两张旧表（见 dbmigrate 的 legacyTablesDroppedOrRenamed）。
var RemovedOAuthTables = []string{"custom_oauth_providers", "user_oauth_bindings"}

// removedOAuthOptionKeys 是 Telegram 登录与 Discord OAuth 留在 options 表里的配置键。
var removedOAuthOptionKeys = []string{
	"TelegramOAuthEnabled",
	"TelegramBotToken",
	"TelegramBotName",
	"discord.enabled",
	"discord.client_id",
	"discord.client_secret",
}

// CleanupRemovedOAuth 清理 Telegram 登录、Discord OAuth 与自定义 OAuth 提供商下线后
// 留下的结构与配置（540d24d5c）：users 表的 discord_id、telegram_id 列，
// custom_oauth_providers 与 user_oauth_bindings 两张表，以及相关的配置行。由主节点在
// 启动迁移里、AutoMigrate 之前调用，每次启动都执行；结构部分由 DropRemovedOAuthStructure
// 完成，与存量库的对账迁移共用。
//
// 配置行所在的 options 表在空库上到 AutoMigrate 才建出，表还不存在时没有可删的配置行。
//
// 幂等：列、表、配置行已经不在就是清理完毕的状态，由 HasColumn、HasTable 与删除的
// 行数判定并跳过——没有可清理的对象不算错误，此外的失败一律返回错误，由调用方终止
// 迁移。主库连接尚未建立时不执行清理，返回错误。
func CleanupRemovedOAuth() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("removed OAuth cleanup")
	}
	if err := DropRemovedOAuthStructure(dbstore.DB.DB, &userstore.User{}); err != nil {
		return err
	}

	if !dbstore.DB.Migrator().HasTable(&optionstore.Option{}) {
		return nil
	}
	for _, key := range removedOAuthOptionKeys {
		if err := removeOptionRow(key); err != nil {
			return err
		}
	}
	return nil
}

// DropRemovedOAuthStructure 删除 Telegram 登录、Discord OAuth 与自定义 OAuth 提供商下线后留下的结构：users 表的
// discord_id、telegram_id 列与 custom_oauth_providers、user_oauth_bindings 两张表。user 是 users 表的模型，删除旧列时
// 按它定位表。db 是执行语句的连接：启动迁移给出主库句柄，对账迁移给出执行器传入的句柄。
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

// removeOptionRow 按键删除一个配置行：包里按键删除配置行的位置统一走 optionstore.DeleteOptions。
// 键已经不在时什么都不做；删除了才记日志。
func removeOptionRow(key string) error {
	removed, err := optionstore.DeleteOptions([]string{key})
	if err != nil {
		return fmt.Errorf("remove obsolete option %s failed: %w", key, err)
	}
	if removed > 0 {
		common.SysLog("removed obsolete option: " + key)
	}
	return nil
}
