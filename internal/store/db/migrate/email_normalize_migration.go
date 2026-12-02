package dbmigrate

import (
	"database/sql"
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// emailNormalizeBackfillMarker 是邮箱归一化回填的一次性数据迁移标记（主库 options 表）。
// 标记键带版本号：回填逻辑变更时版本号随之递增，键随之变化，只跑过旧版回填的存量
// 实例会对当前逻辑完整再跑一次（回填幂等，已是规范形式的行不产生写回）。
const emailNormalizeBackfillMarker = "data_migration.email_normalized.v2.done"

// emailNormalizeBatchSize 是邮箱回填每批读取的行数。
const emailNormalizeBatchSize = 1000

// backfillEmailNormalization 把存量 users.email 统一为规范形式（去首尾空白 + 小写，
// 口径同 userstore.NormalizeEmail），使各邮箱入口（绑定/找回密码/占用检查）的
// 规范化比较对历史数据同样成立。
//
// 归一在 Go 里完成，是否变化由字符串比较判定，不依赖数据库比较字符串时的大小写
// 规则。按主键分批读出邮箱，只把归一后确有变化的行按主键写回，已软删的行一并
// 处理，NULL 原样保留。幂等：规范形式再归一不变，重跑不产生写入。经 options
// marker 只完整执行一次：marker 读取失败时不执行回填；回填出错不写 marker 并返回错误，
// 由调用方终止迁移，下次启动重跑时只处理还没归一的行；回填跑完之后写 marker，写入失败
// 同样返回错误。
//
// 若历史上存在仅大小写不同的多个账户，回填后它们成为等值重复行：密码
// 重置与绑定对这类行按歧义/占用拒绝（GetUniqueUserByEmail / IsEmail-
// AlreadyTaken），由管理员人工去重后恢复，不做静默合并。
func backfillEmailNormalization() error {
	done, err := optionstore.IsDataMigrationDone(emailNormalizeBackfillMarker)
	if err != nil {
		return fmt.Errorf("email normalization backfill: %w", err)
	}
	if done {
		return nil
	}
	updated, err := normalizeUserEmails(dbstore.DB.DB)
	if err != nil {
		return fmt.Errorf("email normalization backfill failed: %w", err)
	}
	if updated > 0 {
		common.SysLog(fmt.Sprintf("email normalization backfill updated %d rows", updated))
	}
	if err := optionstore.MarkDataMigrationDone(emailNormalizeBackfillMarker); err != nil {
		return fmt.Errorf("email normalization backfill: %w", err)
	}
	return nil
}

// userEmailChange 是一条待写回的邮箱：用户主键与邮箱的规范形式。
type userEmailChange struct {
	userID int
	email  string
}

// normalizeUserEmails 按主键分批遍历 handle 上的全部用户（含软删行），把邮箱的
// 规范形式写回归一后有变化的行，返回写回的行数。
func normalizeUserEmails(handle *gorm.DB) (int64, error) {
	var updated int64
	lastID := 0
	for {
		changes, maxID, err := pendingUserEmailChanges(handle, lastID)
		if err != nil {
			return updated, err
		}
		if len(changes) > 0 {
			if err := writeUserEmailChanges(handle, changes); err != nil {
				return updated, err
			}
			updated += int64(len(changes))
		}
		// 本批没有读到行，遍历结束。
		if maxID == lastID {
			return updated, nil
		}
		lastID = maxID
	}
}

// pendingUserEmailChanges 读出主键大于 lastID 的一批用户（含软删行），挑出邮箱归一后
// 确有变化的行，返回这些行与本批读到的最大主键；本批没有读到行时最大主键仍是
// lastID。
func pendingUserEmailChanges(handle *gorm.DB, lastID int) (changes []userEmailChange, maxID int, err error) {
	rows, err := handle.Unscoped().Model(&userstore.User{}).
		Select("id", "email").
		Where("id > ?", lastID).
		Order("id").
		Limit(emailNormalizeBatchSize).
		Rows()
	if err != nil {
		return nil, lastID, err
	}
	defer rows.Close()

	maxID = lastID
	for rows.Next() {
		var id int
		var email sql.NullString
		if err := rows.Scan(&id, &email); err != nil {
			return nil, lastID, err
		}
		maxID = id
		if !email.Valid {
			continue
		}
		if normalized := userstore.NormalizeEmail(email.String); normalized != email.String {
			changes = append(changes, userEmailChange{userID: id, email: normalized})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, lastID, err
	}
	return changes, maxID, nil
}

// writeUserEmailChanges 在一个事务内按主键写回一批邮箱的规范形式。软删的行同样
// 写回，不带上软删条件。
func writeUserEmailChanges(handle *gorm.DB, changes []userEmailChange) error {
	return handle.Transaction(func(tx *gorm.DB) error {
		for _, change := range changes {
			if err := tx.Unscoped().Model(&userstore.User{}).
				Where("id = ?", change.userID).
				Update("email", change.email).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
