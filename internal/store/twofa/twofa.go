package twofastore

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

var ErrTwoFANotEnabled = errors.New("用户未启用2FA")

// TwoFA 用户2FA设置表
type TwoFA struct {
	Id             int            `json:"id" gorm:"primaryKey"`
	UserId         int            `json:"user_id" gorm:"unique;not null;index"`
	Secret         string         `json:"-" gorm:"type:varchar(255);not null"` // TOTP密钥，不返回给前端
	IsEnabled      bool           `json:"is_enabled"`
	FailedAttempts int            `json:"failed_attempts" gorm:"default:0"`
	LockedUntil    *time.Time     `json:"locked_until,omitempty"`
	LastUsedAt     *time.Time     `json:"last_used_at,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"-" gorm:"index"`
}

// TwoFABackupCode 备用码使用记录表
type TwoFABackupCode struct {
	Id        int            `json:"id" gorm:"primaryKey"`
	UserId    int            `json:"user_id" gorm:"not null;index"`
	CodeHash  string         `json:"-" gorm:"type:varchar(255);not null"` // 备用码哈希
	IsUsed    bool           `json:"is_used"`
	UsedAt    *time.Time     `json:"used_at,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}

// GetTwoFAByUserId 根据用户ID获取2FA设置
func GetTwoFAByUserId(userId int) (*TwoFA, error) {
	if userId == 0 {
		return nil, errors.New("用户ID不能为空")
	}

	return getTwoFAByUserId(dbstore.DB, userId)
}

// getTwoFAByUserId 在 db 上按用户 ID 读取 2FA 设置：用户没有设置时返回 nil，查询出错时返回数据库错误。
func getTwoFAByUserId(db *dbstore.Handle, userId int) (*TwoFA, error) {
	var twoFA TwoFA
	err := db.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).First(&twoFA).Error
	if err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return nil, nil // 返回nil表示未设置2FA
		}
		return nil, err
	}

	return &twoFA, nil
}

// IsTwoFAEnabled 检查用户是否启用了2FA。查询失败时返回错误，由调用方按
// 失败关闭处理：2FA 状态不可用时宁拒登不放行。
func IsTwoFAEnabled(userId int) (bool, error) {
	twoFA, err := GetTwoFAByUserId(userId)
	if err != nil {
		return false, err
	}
	if twoFA == nil {
		return false, nil
	}
	return twoFA.IsEnabled, nil
}

// DeleteTwoFAByUserIdTx 在事务内硬删除用户的全部 2FA 数据（设置与备用码），
// 供用户硬删除流程编排调用。
func DeleteTwoFAByUserIdTx(tx *dbstore.Handle, userId int) error {
	if err := tx.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Delete(&TwoFABackupCode{}).Error; err != nil {
		return err
	}
	return tx.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Delete(&TwoFA{}).Error
}

// CreateTwoFA 创建2FA设置
func (t *TwoFA) Create() error {
	// 检查用户是否已存在2FA设置
	existing, err := GetTwoFAByUserId(t.UserId)
	if err != nil {
		return err
	}
	if existing != nil {
		return errors.New("用户已存在2FA设置")
	}

	// 验证用户存在
	var user userstore.User
	if err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: t.UserId}).First(&user).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return errors.New("用户不存在")
		}
		return err
	}

	return dbstore.DB.Create(t).Error
}

// Delete 删除这条 2FA 设置与用户名下的全部备用码记录，两步在同一个事务里写入。
func (t *TwoFA) Delete() error {
	if t.Id == 0 {
		return errors.New("2FA记录ID不能为空")
	}

	return dbstore.DB.Transaction(t.deleteTx)
}

// deleteTx 在 tx 内硬删除这条 2FA 设置与用户名下的全部备用码记录。
func (t *TwoFA) deleteTx(tx *dbstore.Handle) error {
	if err := tx.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: t.UserId}).Delete(&TwoFABackupCode{}).Error; err != nil {
		return err
	}
	return tx.Unscoped().Delete(t).Error
}

// ResetFailedAttempts 清零失败尝试次数并解除锁定，写入成功后本对象随之更新。
func (t *TwoFA) ResetFailedAttempts() error {
	if err := t.updateColumns(dbstore.DB, map[string]interface{}{"failed_attempts": 0, "locked_until": nil}); err != nil {
		return err
	}
	t.FailedAttempts, t.LockedUntil = 0, nil
	return nil
}

// IncrementFailedAttempts 增加失败尝试次数，写入失败时返回数据库错误。采用带条件守卫的原子更新：
// 读-改-写全量保存会在并发失败尝试间互相覆盖计数，绕过 MaxFailAttempts
// 锁定；RowsAffected 为 0 说明记录已被并发修改，重读重试。
// 累计到 MaxFailAttempts 的那一次失败同时写入锁定截止时间，本对象的 FailedAttempts 与 LockedUntil
// 随成功的写入同步更新：调用方凭 IsLocked 判定账户是否已被这一次失败锁定。
func (t *TwoFA) IncrementFailedAttempts() error {
	for retry := 0; retry < 5; retry++ {
		lockUntil := time.Time{}
		updates := map[string]interface{}{
			"failed_attempts": t.FailedAttempts + 1,
		}
		if t.FailedAttempts+1 >= security.MaxFailAttempts {
			lockUntil = time.Now().Add(time.Duration(security.LockoutDuration) * time.Second)
			updates["locked_until"] = &lockUntil
		}
		result := dbstore.DB.Model(&TwoFA{}).
			Where("? = ? AND ? = ? AND (? IS NULL OR ? <= ?)",
				clause.Column{Name: "id"}, t.Id, clause.Column{Name: "failed_attempts"}, t.FailedAttempts, clause.Column{Name: "locked_until"}, clause.Column{Name: "locked_until"}, time.Now()).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			t.FailedAttempts++
			if !lockUntil.IsZero() {
				lu := lockUntil
				t.LockedUntil = &lu
			}
			return nil
		}
		// 并发变更：重读后按最新计数重试。
		fresh, err := GetTwoFAByUserId(t.UserId)
		if err != nil {
			return err
		}
		if fresh == nil {
			return fmt.Errorf("%w，失败次数无法累加", t.notFound())
		}
		t.FailedAttempts = fresh.FailedAttempts
		t.LockedUntil = fresh.LockedUntil
	}
	return errors.New("更新2FA失败次数冲突重试耗尽")
}

// IsLocked 检查账户是否被锁定
func (t *TwoFA) IsLocked() bool {
	if t.LockedUntil == nil {
		return false
	}
	return time.Now().Before(*t.LockedUntil)
}

// CreateBackupCodes 用新的备用码 codes 替换用户 userId 现有的备用码，替换在同一个事务里完成。
func CreateBackupCodes(userId int, codes []string) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		return CreateBackupCodesTx(tx, userId, codes)
	})
}

// ErrBackupCodesSaveFailed 表示替换备用码的那一步写不进库；错误里同时带着数据库的原因，用 errors.Is 判定。
var ErrBackupCodesSaveFailed = errors.New("保存备用码失败")

// CreateBackupCodesAndBumpAuthVersion 用新的备用码 codes 替换用户 userId 现有的备用码，并让该用户的既有会话失效：
// 两步在同一个事务里完成，任一步失败整体回滚，原有的备用码保持可用。备用码写不进库时返回的错误包含
// ErrBackupCodesSaveFailed。不触碰缓存，用户缓存在事务提交之后由调用方失效。
func CreateBackupCodesAndBumpAuthVersion(userId int, codes []string) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := CreateBackupCodesTx(tx, userId, codes); err != nil {
			return fmt.Errorf("%w: %w", ErrBackupCodesSaveFailed, err)
		}
		if err := userstore.BumpAuthVersionTx(tx, userId); err != nil {
			return fmt.Errorf("failed to bump auth version after regenerating backup codes: %w", err)
		}
		return nil
	})
}

// CreateBackupCodesTx 在 tx 内用新的备用码 codes 替换用户 userId 现有的备用码。调用方把随这一步生效的其它写入
// 放进同一个事务：事务回滚时原有的备用码保持可用。
func CreateBackupCodesTx(tx *dbstore.Handle, userId int, codes []string) error {
	// 先删除现有的备用码
	if err := tx.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Delete(&TwoFABackupCode{}).Error; err != nil {
		return err
	}

	// 创建新的备用码记录
	for _, code := range codes {
		hashedCode, err := security.HashBackupCode(code)
		if err != nil {
			return err
		}

		backupCode := TwoFABackupCode{
			UserId:   userId,
			CodeHash: hashedCode,
			IsUsed:   false,
		}

		if err := tx.Create(&backupCode).Error; err != nil {
			return err
		}
	}

	return nil
}

// unusedBackupCodeID 返回用户 userId 未使用的备用码里与 code 匹配的那一枚的主键：code 不是备用码的
// 格式时返回错误，没有匹配的备用码返回 0。比对备用码哈希较慢，放在写入的事务之外完成。
func unusedBackupCodeID(userId int, code string) (int, error) {
	if !security.ValidateBackupCode(code) {
		return 0, errors.New("验证码或备用码不正确")
	}

	normalizedCode := security.NormalizeBackupCode(code)

	// 查找未使用的备用码
	var backupCodes []TwoFABackupCode
	if err := dbstore.DB.Where("? = ? AND ? = false", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "is_used"}).Find(&backupCodes).Error; err != nil {
		return 0, err
	}

	// 验证备用码
	for _, bc := range backupCodes {
		if security.ValidatePasswordAndHash(normalizedCode, bc.CodeHash) {
			return bc.Id, nil
		}
	}

	return 0, nil
}

// consumeBackupCode 在 tx 内把主键为 backupCodeId 的备用码标记为已使用。核销采用条件原子更新
// （WHERE id = ? AND is_used = false），同一备用码并发提交只有一方成功：它已被并发请求核销时
// 返回 false，不写入。
func consumeBackupCode(tx *dbstore.Handle, backupCodeId int) (bool, error) {
	now := time.Now()
	result := tx.Model(&TwoFABackupCode{}).
		Where("? = ? AND ? = ?", clause.Column{Name: "id"}, backupCodeId, clause.Column{Name: "is_used"}, false).
		Updates(map[string]interface{}{
			"is_used": true,
			"used_at": &now,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// GetUnusedBackupCodeCount 获取未使用的备用码数量
func GetUnusedBackupCodeCount(userId int) (int, error) {
	var count int64
	err := dbstore.DB.Model(&TwoFABackupCode{}).Where("? = ? AND ? = false", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "is_used"}).Count(&count).Error
	return int(count), err
}

// DisableTwoFATx 在 tx 内禁用用户的2FA：删除 2FA 设置与全部备用码记录。用户没有 2FA 设置时返回
// ErrTwoFANotEnabled。调用方把凭证版本号的递增放进同一个事务：事务回滚时 2FA 保持启用。
func DisableTwoFATx(tx *dbstore.Handle, userId int) error {
	twoFA, err := getTwoFAByUserId(tx, userId)
	if err != nil {
		return err
	}
	if twoFA == nil {
		return ErrTwoFANotEnabled
	}

	return twoFA.deleteTx(tx)
}

// DisableTwoFAAndBumpAuthVersion 禁用用户 userId 的 2FA 并让该用户的既有会话失效：删除 2FA 设置与全部备用码记录、
// 递增凭证版本号在同一个事务里完成，任一步失败整体回滚，2FA 保持启用。用户没有 2FA 设置时返回
// ErrTwoFANotEnabled。bumpFailure 是凭证版本号写不进库时错误里说明这一步的文字。不触碰缓存，用户缓存在事务
// 提交之后由调用方失效。
func DisableTwoFAAndBumpAuthVersion(userId int, bumpFailure string) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := DisableTwoFATx(tx, userId); err != nil {
			return fmt.Errorf("disable twofa failed: %w", err)
		}
		if err := userstore.BumpAuthVersionTx(tx, userId); err != nil {
			return fmt.Errorf("%s: %w", bumpFailure, err)
		}
		return nil
	})
}

// Enable 启用2FA，同时清零失败次数、解除锁定；写入成功后本对象随之更新。
func (t *TwoFA) Enable() error {
	if err := t.updateColumns(dbstore.DB, map[string]interface{}{"is_enabled": true, "failed_attempts": 0, "locked_until": nil}); err != nil {
		return err
	}
	t.IsEnabled, t.FailedAttempts, t.LockedUntil = true, 0, nil
	return nil
}

// notFound 返回表示这条 2FA 设置已不存在的错误：它包裹 dbstore.ErrNotFound，调用方用 errors.Is 判定。
func (t *TwoFA) notFound() error {
	return fmt.Errorf("%w：用户 %d 的 2FA 设置", dbstore.ErrNotFound, t.UserId)
}

// updateColumns 在 tx 内按主键把 columns 写进这条 2FA 设置：只更新给出的列，只写进库里已有的那条设置，
// 不重新插入。影响行数为 0 时不直接当作这条设置已被删除：按实际改动的行数回报影响行数的连接（未带
// clientFoundRows 的 MySQL 连接）对新值与原值相同的更新也报 0。所以再按主键查一次，查不到才返回包裹
// dbstore.ErrNotFound 的错误。
func (t *TwoFA) updateColumns(tx *dbstore.Handle, columns map[string]interface{}) error {
	result := tx.Model(&TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: t.Id}).Updates(columns)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return t.requireStored(tx)
	}
	return nil
}

// requireStored 在 tx 内按主键确认这条 2FA 设置仍在库里：已被删除（用户禁用 2FA、管理员强制禁用）时
// 返回包裹 dbstore.ErrNotFound 的错误。
func (t *TwoFA) requireStored(tx *dbstore.Handle) error {
	var count int64
	if err := tx.Model(&TwoFA{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: t.Id}).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return t.notFound()
	}
	return nil
}

// successfulUseColumns 是验证通过后写进这条 2FA 设置的使用记录：清零失败次数、解除锁定、最后使用时间
// 取 now。
func successfulUseColumns(now time.Time) map[string]interface{} {
	return map[string]interface{}{"failed_attempts": 0, "locked_until": nil, "last_used_at": &now}
}

// markUsed 在使用记录写入成功后同步本对象：失败次数清零、解除锁定、最后使用时间取 now。
func (t *TwoFA) markUsed(now time.Time) {
	t.FailedAttempts, t.LockedUntil, t.LastUsedAt = 0, nil, &now
}

// ValidateTOTPAndUpdateUsage 验证 TOTP 验证码：不正确时失败次数加一，累计到 MaxFailAttempts 即锁定
// LockoutDuration 秒，LockedUntil 同步写回本对象；正确时清零失败次数并记录最后使用时间。
// 验证码正确且使用记录写入成功时返回 true。err 只会是数据库错误：写入失败（含这条 2FA 设置在读取
// 之后被删除，包裹 dbstore.ErrNotFound）时验证不通过；账户处于锁定期内时不校验验证码，返回锁定错误。
func (t *TwoFA) ValidateTOTPAndUpdateUsage(code string) (bool, error) {
	// 检查是否被锁定
	if t.IsLocked() {
		return false, fmt.Errorf("账户已被锁定，请在%v后重试", t.LockedUntil.Format("2006-01-02 15:04:05"))
	}

	// 验证TOTP码
	if !security.ValidateTOTPCode(t.Secret, code) {
		if err := t.IncrementFailedAttempts(); err != nil {
			return false, err
		}
		return false, nil
	}

	now := time.Now()
	if err := t.updateColumns(dbstore.DB, successfulUseColumns(now)); err != nil {
		return false, err
	}
	t.markUsed(now)
	return true, nil
}

// ValidateBackupCodeAndUpdateUsage 验证备用码：不匹配时失败次数加一，累计到 MaxFailAttempts 即锁定
// LockoutDuration 秒，LockedUntil 同步写回本对象；匹配时核销该备用码，清零失败次数并记录最后使用
// 时间。核销与使用记录在同一个事务里写入，任一步失败一并回滚：备用码保持未使用，返回错误，本对象
// 保持原状。备用码匹配且两步都写入成功时返回 true。err 只会是数据库错误、备用码格式不合法、这条
// 2FA 设置在读取之后被删除（包裹 dbstore.ErrNotFound），或账户处于锁定期时的锁定错误（此时不校验
// 备用码）。
func (t *TwoFA) ValidateBackupCodeAndUpdateUsage(code string) (bool, error) {
	// 检查是否被锁定
	if t.IsLocked() {
		return false, fmt.Errorf("账户已被锁定，请在%v后重试", t.LockedUntil.Format("2006-01-02 15:04:05"))
	}

	// 验证备用码
	backupCodeId, err := unusedBackupCodeID(t.UserId, code)
	if err != nil {
		return false, err
	}

	now := time.Now()
	verified := false
	if backupCodeId != 0 {
		err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
			consumed, err := consumeBackupCode(tx, backupCodeId)
			if err != nil || !consumed {
				return err
			}
			if err := t.updateColumns(tx, successfulUseColumns(now)); err != nil {
				return err
			}
			verified = true
			return nil
		})
	}
	if err != nil {
		return false, err
	}

	// 没有匹配的备用码，或它已被并发请求核销：计一次失败
	if !verified {
		if err := t.IncrementFailedAttempts(); err != nil {
			return false, err
		}
		return false, nil
	}
	t.markUsed(now)
	return true, nil
}

// GetTwoFAStats 获取2FA统计信息（管理员使用）
func GetTwoFAStats() (map[string]interface{}, error) {
	var totalUsers, enabledUsers int64

	// 总用户数
	if err := dbstore.DB.Model(&userstore.User{}).Count(&totalUsers).Error; err != nil {
		return nil, err
	}

	// 启用2FA的用户数
	if err := dbstore.DB.Model(&TwoFA{}).Where("? = true", clause.Column{Name: "is_enabled"}).Count(&enabledUsers).Error; err != nil {
		return nil, err
	}

	enabledRate := float64(0)
	if totalUsers > 0 {
		enabledRate = float64(enabledUsers) / float64(totalUsers) * 100
	}

	return map[string]interface{}{
		"total_users":   totalUsers,
		"enabled_users": enabledUsers,
		"enabled_rate":  fmt.Sprintf("%.1f%%", enabledRate),
	}, nil
}
