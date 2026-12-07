package redemptionstore

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
)

// ErrRedeemFailed is returned when redemption fails due to database error
var ErrRedeemFailed = errors.New("redeem.failed")

type Redemption struct {
	Id           int            `json:"id"`
	UserId       int            `json:"user_id"`
	Key          string         `json:"key" gorm:"type:char(32);uniqueIndex"`
	Status       int            `json:"status" gorm:"default:1"`
	Name         string         `json:"name" gorm:"index"`
	Quota        int            `json:"quota" gorm:"default:100"`
	CreatedTime  int64          `json:"created_time" gorm:"bigint"`
	RedeemedTime int64          `json:"redeemed_time" gorm:"bigint"`
	Count        int            `json:"count" gorm:"-:all"` // only for api request
	UsedUserId   int            `json:"used_user_id"`
	DeletedAt    gorm.DeletedAt `gorm:"index"`
	ExpiredTime  int64          `json:"expired_time" gorm:"bigint"` // 过期时间，0 表示不过期
}

// GetAllRedemptions 分页列出未软删除的兑换码，按 id 倒序。总数与当前页各是一条独立的
// 查询，不开事务，读取不占用写锁。
func GetAllRedemptions(startIdx int, num int) ([]*Redemption, int64, error) {
	var redemptions []*Redemption
	var total int64

	if err := dbstore.DB.Model(&Redemption{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	if err := dbstore.DB.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(num).Offset(startIdx).Find(&redemptions).Error; err != nil {
		return nil, 0, err
	}

	return redemptions, total, nil
}

// SearchRedemptions 按关键词搜索未软删除的兑换码：关键词是整数时按 id 精确或名称前缀匹配，否则按名称前缀
// 匹配；名称按字面前缀匹配，关键字里的 % 与 _ 不作通配符。结果按 id 倒序。总数与当前页各是一条独立的查询，
// 不开事务，读取不占用写锁。
func SearchRedemptions(keyword string, startIdx int, num int) ([]*Redemption, int64, error) {
	var redemptions []*Redemption
	var total int64

	// Build query based on keyword type
	query := dbstore.DB.Model(&Redemption{})

	prefix := dbstore.EscapeLike(keyword) + "%"
	// Only try to convert to ID if the string represents a valid integer
	if id, err := strconv.Atoi(keyword); err == nil {
		query = query.Where("? = ? OR ? LIKE ? ESCAPE '!'", clause.Column{Name: "id"}, id, clause.Column{Name: "name"}, prefix)
	} else {
		query = query.Where("? LIKE ? ESCAPE '!'", clause.Column{Name: "name"}, prefix)
	}

	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	if err := query.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(num).Offset(startIdx).Find(&redemptions).Error; err != nil {
		return nil, 0, err
	}

	return redemptions, total, nil
}

func GetRedemptionById(id int) (*Redemption, error) {
	if id == 0 {
		return nil, errors.New("id 为空！")
	}
	redemption := Redemption{Id: id}
	err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&redemption).Error
	return &redemption, err
}

func Redeem(key string, userId int) (quota int, err error) {
	if key == "" {
		return 0, errors.New("未提供兑换码")
	}
	if userId == 0 {
		return 0, errors.New("无效的 user id")
	}
	redemption := &Redemption{}

	common.RandomSleep()
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).First(redemption).Error
		if errors.Is(err, dbstore.ErrNotFound) {
			return errors.New("无效的兑换码")
		}
		if err != nil {
			return err
		}
		if redemption.Status != common.RedemptionCodeStatusEnabled {
			return errors.New("该兑换码已被使用")
		}
		if redemption.ExpiredTime != 0 && redemption.ExpiredTime < common.GetTimestamp() {
			return errors.New("该兑换码已过期")
		}
		err = tx.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).Update("quota", dbstore.Expr("? + ?", clause.Column{Name: "quota"}, redemption.Quota)).Error
		if err != nil {
			return err
		}
		// CAS-style conditional update: only flip the status if it is still
		// enabled. The clause.Locking row lock serializes concurrent
		// transactions on MySQL/PostgreSQL; this WHERE guard is the
		// authoritative atomic guard that also defends SQLite (where row
		// locking is a no-op) and any path where the lock was not acquired.
		now := common.GetTimestamp()
		result := tx.Model(&Redemption{}).
			Where("? = ? AND ? = ?", clause.Column{Name: "id"}, redemption.Id, clause.Column{Name: "status"}, common.RedemptionCodeStatusEnabled).
			Updates(map[string]interface{}{
				"status":        common.RedemptionCodeStatusUsed,
				"redeemed_time": now,
				"used_user_id":  userId,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return errors.New("该兑换码已被使用")
		}
		redemption.Status = common.RedemptionCodeStatusUsed
		redemption.RedeemedTime = now
		redemption.UsedUserId = userId
		return nil
	})
	if err != nil {
		common.SysError("redemption failed: " + err.Error())
		return 0, ErrRedeemFailed
	}
	userstore.RecordLog(userId, logstore.LogTypeTopup, fmt.Sprintf("通过兑换码充值 %s，兑换码ID %d", log.LogQuota(redemption.Quota), redemption.Id))
	return redemption.Quota, nil
}

func (redemption *Redemption) Insert() error {
	err := dbstore.DB.Create(redemption).Error
	return err
}

// CreateRedemptions 在同一个事务里逐条写入这一批兑换码，整批成功或整批回滚。返回它们的密钥，顺序与
// redemptions 一致。
func CreateRedemptions(redemptions []*Redemption) ([]string, error) {
	keys := make([]string, 0, len(redemptions))
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for _, redemption := range redemptions {
			if err := tx.Create(redemption).Error; err != nil {
				return err
			}
			keys = append(keys, redemption.Key)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (redemption *Redemption) SelectUpdate() error {
	// This can update zero values
	return dbstore.DB.Model(redemption).Select("redeemed_time", "status").Updates(redemption).Error
}

// Update Make sure your token's fields is completed, because this will update non-zero values
func (redemption *Redemption) Update() error {
	err := dbstore.DB.Model(redemption).Select("name", "status", "quota", "redeemed_time", "expired_time").Updates(redemption).Error
	return err
}

func (redemption *Redemption) Delete() error {
	err := dbstore.DB.Delete(redemption).Error
	return err
}

func DeleteRedemptionById(id int) (err error) {
	if id == 0 {
		return errors.New("id 为空！")
	}
	redemption := Redemption{Id: id}
	err = dbstore.DB.Where(redemption).First(&redemption).Error
	if err != nil {
		return err
	}
	return redemption.Delete()
}

// DeleteInvalidRedemptions 删除全部无效兑换码（已使用、已禁用、已过期），返回删除的行数。
// 兑换码带软删除字段，删除即写入 deleted_at。按主键分批（每批 DefaultDeleteBatchSize 行）
// 循环到无效兑换码清空为止，各批自行提交；中途出错时返回已删除的行数与错误。
func DeleteInvalidRedemptions() (int64, error) {
	now := common.GetTimestamp()
	invalid := dbstore.DB.Model(&Redemption{}).
		Where("status IN ? OR (status = ? AND expired_time != 0 AND expired_time < ?)",
			[]int{common.RedemptionCodeStatusUsed, common.RedemptionCodeStatusDisabled},
			common.RedemptionCodeStatusEnabled, now)
	return invalid.DeleteInBatches(dbstore.DefaultDeleteBatchSize)
}
