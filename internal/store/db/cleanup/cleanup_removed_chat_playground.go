package dbcleanup

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm"
	"strings"
	"time"
)

// markerRemovedChatPlayground is the one-shot migration marker recorded in the
// options table once this cleanup has fully completed. Subsequent startups skip
// the otherwise-every-start scan over the users table. Delete the row to force a
// re-run (e.g. after importing legacy data).
const markerRemovedChatPlayground = "data_migration.removed_chat_playground.v1.done"

// CleanupRemovedChatPlaygroundData 删除已下线的聊天广场留在 options 表里的配置行，并清掉各用户
// setting 里的 sidebar_modules。经一次性迁移标记只完整执行一次：标记读取失败时不执行清理；
// 标记落库失败与清理过程中的写入失败同样返回错误，由调用方终止迁移。主库连接尚未建立时
// 不执行清理，返回错误。
func CleanupRemovedChatPlaygroundData() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("chat playground cleanup")
	}

	done, err := optionstore.IsDataMigrationDone(markerRemovedChatPlayground)
	if err != nil {
		return fmt.Errorf("chat playground cleanup: %w", err)
	}
	if done {
		return nil
	}

	start := time.Now()

	// ---------------------------------------------------------------------
	// 1) Remove obsolete options: Chats / ChatLink / ChatLink2
	// ---------------------------------------------------------------------
	for _, key := range []string{"Chats", "ChatLink", "ChatLink2"} {
		if err := removeOptionRow(key); err != nil {
			return err
		}
	}

	// ---------------------------------------------------------------------
	// 2) (Historically sanitized SidebarModulesAdmin chat section — no longer needed)
	// ---------------------------------------------------------------------

	// ---------------------------------------------------------------------
	// 3) Remove per-user sidebar_modules from users.setting
	// ---------------------------------------------------------------------
	var updatedUsers int64
	var scannedUsers int64
	var users []userstore.User
	result := dbstore.DB.
		Select("id", "setting").
		Where("setting <> '' AND setting LIKE ?", "%sidebar_modules%").
		FindInBatches(&users, 200, func(tx *gorm.DB, _ int) error {
			for i := range users {
				scannedUsers++
				u := users[i]
				if !strings.Contains(u.Setting, "sidebar_modules") {
					continue
				}
				sanitizedSetting, changed, err := removeUserSettingSidebarModules(u.Setting)
				if err != nil {
					return err
				}
				if !changed {
					continue
				}
				if err := tx.Model(&userstore.User{}).Where("id = ?", u.Id).Update("setting", sanitizedSetting).Error; err != nil {
					return err
				}
				updatedUsers++
			}
			return nil
		})
	if result.Error != nil {
		return result.Error
	}

	common.SysLog(fmt.Sprintf("chat playground cleanup: scanned %d users, updated %d users.setting in %s",
		scannedUsers, updatedUsers, time.Since(start).Round(time.Millisecond)))

	if err := optionstore.MarkDataMigrationDone(markerRemovedChatPlayground); err != nil {
		return fmt.Errorf("chat playground cleanup: %w", err)
	}
	return nil
}

// removeUserSettingSidebarModules removes the sidebar_modules key from user setting JSON.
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
