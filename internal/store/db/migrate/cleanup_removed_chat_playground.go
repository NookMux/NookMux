package dbmigrate

import (
	"fmt"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
)

// removedChatPlaygroundOptionKeys 是聊天广场留在 options 表里的配置键。
var removedChatPlaygroundOptionKeys = []string{"Chats", "ChatLink", "ChatLink2"}

// markerRemovedChatPlayground is the one-shot migration marker recorded in the
// options table once this cleanup has fully completed. Subsequent startups skip
// the otherwise-every-start scan over the users table. Delete the row to force a
// re-run (e.g. after importing legacy data).
const markerRemovedChatPlayground = "data_migration.removed_chat_playground.v1.done"

// rowCleanupBatchSize 是按行清理用户 setting 与渠道 settings 时每批读取的行数，一批的更新在一个提交单元里。
const rowCleanupBatchSize = 200

// CleanupRemovedChatPlaygroundData 是启动路径上按一次性迁移标记调用聊天广场数据清理：主库连接尚未建立时返回
// 错误；标记已经在主库 options 表里时不执行；标记读取失败时不执行；清理过程中的写入失败不写标记并返回错误；
// 清理完成之后写标记，写入失败同样返回错误。
func CleanupRemovedChatPlaygroundData() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("chat playground cleanup")
	}
	return runMarkedMigration(markerRemovedChatPlayground, "chat playground cleanup", mainHandleContext(), removeChatPlaygroundData)
}

// removeChatPlaygroundData 是数据版本 remove_chat_playground_data 的函数：删除已下线的聊天广场留在 options 表里的
// 三个配置行，并清掉各用户 setting 里的 sidebar_modules。每个配置行的删除各经一个 Batch 提交，出错即停，排在
// 它后面的配置行与用户 setting 都不再处理。用户按主键区间遍历，每个区间里按主键分批读出 setting 含有
// sidebar_modules 的行，setting 里确实带着 sidebar_modules 的行逐行更新，一批的更新经 Batch 提交；setting 的
// JSON 解析不了的行不改写。幂等：配置行不在时删除不产生作用，清过的行不再带有 sidebar_modules。
func removeChatPlaygroundData(ctx dbschema.Context) error {
	start := time.Now()

	for _, key := range removedChatPlaygroundOptionKeys {
		if err := ctx.Batch(func(c dbschema.Context) error {
			return removeOptionRow(c.DB(), key)
		}); err != nil {
			return err
		}
	}

	var updatedUsers, scannedUsers int64
	err := forEachIDRange(ctx, &userstore.User{}, func(low, high int) error {
		lastID := low
		for {
			var users []userstore.User
			if err := ctx.DB().Select("id", "setting").
				Where("id > ? AND id <= ? AND setting <> '' AND setting LIKE ?", lastID, high, "%sidebar_modules%").
				Order("id").
				Limit(rowCleanupBatchSize).
				Find(&users).Error; err != nil {
				return fmt.Errorf("chat playground cleanup: query users with id in (%d, %d] failed: %w", lastID, high, err)
			}
			if len(users) == 0 {
				return nil
			}
			scannedUsers += int64(len(users))

			var changed []userstore.User
			for _, u := range users {
				if !strings.Contains(u.Setting, "sidebar_modules") {
					continue
				}
				sanitizedSetting, sanitize, err := removeUserSettingSidebarModules(u.Setting)
				if err != nil {
					return fmt.Errorf("chat playground cleanup: rewrite setting of user %d failed: %w", u.Id, err)
				}
				if !sanitize {
					continue
				}
				u.Setting = sanitizedSetting
				changed = append(changed, u)
			}
			if len(changed) > 0 {
				if err := ctx.Batch(func(c dbschema.Context) error {
					for _, u := range changed {
						if err := c.DB().Model(&userstore.User{}).Where("id = ?", u.Id).Update("setting", u.Setting).Error; err != nil {
							return fmt.Errorf("chat playground cleanup: update user %d setting failed: %w", u.Id, err)
						}
					}
					return nil
				}); err != nil {
					return fmt.Errorf("chat playground cleanup: commit updates of users with id in (%d, %d] failed: %w", lastID, high, err)
				}
				updatedUsers += int64(len(changed))
			}

			lastID = users[len(users)-1].Id
			if len(users) < rowCleanupBatchSize {
				return nil
			}
		}
	})
	if err != nil {
		return err
	}

	common.SysLog(fmt.Sprintf("chat playground cleanup: scanned %d users, updated %d users.setting in %s",
		scannedUsers, updatedUsers, time.Since(start).Round(time.Millisecond)))
	return nil
}

// removeOptionRow 按键删除 handle 所连主库上的一个配置行，删除语句经 optionstore.DeleteOptionsTx 发出。
// 键已经不在时什么都不做；删除了才记日志。
func removeOptionRow(handle *dbstore.Handle, key string) error {
	removed, err := optionstore.DeleteOptionsTx(handle, []string{key})
	if err != nil {
		return fmt.Errorf("remove obsolete option %s failed: %w", key, err)
	}
	if removed > 0 {
		common.SysLog("removed obsolete option: " + key)
	}
	return nil
}

// removeUserSettingSidebarModules 把用户 setting JSON 里的 sidebar_modules 键删掉，返回删掉之后的 JSON 与
// 是否确实删了键。JSON 解析不了时不做改动：不拿损坏的设置覆盖原值。
func removeUserSettingSidebarModules(settingJSON string) (string, bool, error) {
	settingJSON = strings.TrimSpace(settingJSON)
	if settingJSON == "" {
		return settingJSON, false, nil
	}

	var m map[string]any
	if err := jsonx.Unmarshal([]byte(settingJSON), &m); err != nil {
		// Setting JSON is corrupted; avoid destructive updates.
		return settingJSON, false, nil
	}

	if _, ok := m["sidebar_modules"]; !ok {
		return settingJSON, false, nil
	}

	delete(m, "sidebar_modules")

	b, err := jsonx.Marshal(m)
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}
