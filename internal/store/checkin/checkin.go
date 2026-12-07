package checkinstore

import (
	"fmt"
	"math/rand"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

var (
	ErrCheckinDisabled          = i18n.NewError(i18n.MsgCheckinDisabled)
	ErrAlreadyCheckedInToday    = i18n.NewError(i18n.MsgCheckinAlreadyChecked)
	ErrCheckinFailed            = i18n.NewError(i18n.MsgCheckinFailed)
	ErrCheckinUpdateQuotaFailed = i18n.NewError(i18n.MsgCheckinUpdateQuotaFailed)
)

// Checkin 签到记录
type Checkin struct {
	Id           int    `json:"id" gorm:"primaryKey;autoIncrement"`
	UserId       int    `json:"user_id" gorm:"not null;uniqueIndex:idx_user_checkin_date"`
	CheckinDate  string `json:"checkin_date" gorm:"type:varchar(10);not null;uniqueIndex:idx_user_checkin_date"` // 格式: YYYY-MM-DD
	QuotaAwarded int    `json:"quota_awarded" gorm:"not null"`
	CreatedAt    int64  `json:"created_at" gorm:"bigint"`
}

// CheckinRecord 用于API返回的签到记录（不包含敏感字段）
type CheckinRecord struct {
	CheckinDate  string `json:"checkin_date"`
	QuotaAwarded int    `json:"quota_awarded"`
}

func (Checkin) TableName() string {
	return "checkins"
}

// GetUserCheckinRecords 获取用户在指定日期范围内的签到记录
func GetUserCheckinRecords(userId int, startDate, endDate string) ([]Checkin, error) {
	var records []Checkin
	err := dbstore.DB.Where("? = ? AND ? >= ? AND ? <= ?",
		clause.Column{Name: "user_id"}, userId, clause.Column{Name: "checkin_date"}, startDate, clause.Column{Name: "checkin_date"}, endDate).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "checkin_date"}, Desc: true}).
		Find(&records).Error
	return records, err
}

// HasCheckedInToday 检查用户今天是否已签到
func HasCheckedInToday(userId int) (bool, error) {
	today := time.Now().Format("2006-01-02")
	var count int64
	err := dbstore.DB.Model(&Checkin{}).
		Where("? = ? AND ? = ?", clause.Column{Name: "user_id"}, userId, clause.Column{Name: "checkin_date"}, today).
		Count(&count).Error
	return count > 0, err
}

// UserCheckin 执行用户签到：签到记录与额度发放在同一个事务里落库，记录上的
// 唯一索引 (user_id, checkin_date) 挡住并发重复签到，六库走同一条路径。
//
// 写入签到记录出错时返回的错误包含 ErrCheckinFailed，更新额度出错时返回的错误包含
// ErrCheckinUpdateQuotaFailed，两者都带着出错的数据库原因，调用方用 errors.Is 判定类别，
// 用 dbstore.IsUniqueViolation 识别并发重复签到。
func UserCheckin(userId int) (*Checkin, error) {
	setting := operation.GetCheckinSetting()
	if !setting.Enabled {
		return nil, ErrCheckinDisabled
	}

	// 检查今天是否已签到
	hasChecked, err := HasCheckedInToday(userId)
	if err != nil {
		return nil, err
	}
	if hasChecked {
		return nil, ErrAlreadyCheckedInToday
	}

	// 计算随机额度奖励
	quotaAwarded := setting.MinQuota
	if setting.MaxQuota > setting.MinQuota {
		quotaAwarded = setting.MinQuota + rand.Intn(setting.MaxQuota-setting.MinQuota+1)
	}

	today := time.Now().Format("2006-01-02")
	checkin := &Checkin{
		UserId:       userId,
		CheckinDate:  today,
		QuotaAwarded: quotaAwarded,
		CreatedAt:    time.Now().Unix(),
	}

	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		// 步骤1: 创建签到记录
		// 数据库有唯一约束 (user_id, checkin_date)，可以防止并发重复签到
		if err := tx.Create(checkin).Error; err != nil {
			return fmt.Errorf("%w: %w", ErrCheckinFailed, err)
		}

		// 步骤2: 在事务中增加用户额度
		if err := tx.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userId}).
			Update("quota", dbstore.Expr("? + ?", clause.Column{Name: "quota"}, quotaAwarded)).Error; err != nil {
			return fmt.Errorf("%w: %w", ErrCheckinUpdateQuotaFailed, err)
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	// 事务成功后，异步累加用户缓存里的额度。同步出错时缓存里的额度与数据库不一致，
	// 记入系统错误日志。
	runtime.RelayGo(func() {
		if err := userstore.CacheIncrUserQuota(userId, int64(quotaAwarded)); err != nil {
			common.SysError(fmt.Sprintf("failed to sync checkin quota to user cache (user_id=%d): %v", userId, err))
		}
	})

	return checkin, nil
}

// GetUserCheckinStats 获取用户签到统计信息
func GetUserCheckinStats(userId int, month string) (map[string]interface{}, error) {
	// 获取指定月份的所有签到记录
	startDate := month + "-01"
	endDate := month + "-31"

	records, err := GetUserCheckinRecords(userId, startDate, endDate)
	if err != nil {
		return nil, err
	}

	// 转换为不包含敏感字段的记录
	checkinRecords := make([]CheckinRecord, len(records))
	for i, r := range records {
		checkinRecords[i] = CheckinRecord{
			CheckinDate:  r.CheckinDate,
			QuotaAwarded: r.QuotaAwarded,
		}
	}

	// 检查今天是否已签到
	hasCheckedToday, err := HasCheckedInToday(userId)
	if err != nil {
		return nil, err
	}

	// 获取用户所有时间的签到统计
	var totalCheckins int64
	if err := dbstore.DB.Model(&Checkin{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Count(&totalCheckins).Error; err != nil {
		return nil, err
	}
	var totalQuota int64
	if err := dbstore.DB.Model(&Checkin{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Select("COALESCE(SUM(?), 0)", clause.Column{Name: "quota_awarded"}).Scan(&totalQuota).Error; err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"total_quota":      totalQuota,      // 所有时间累计获得的额度
		"total_checkins":   totalCheckins,   // 所有时间累计签到次数
		"checkin_count":    len(records),    // 本月签到次数
		"checked_in_today": hasCheckedToday, // 今天是否已签到
		"records":          checkinRecords,  // 本月签到记录详情（不含id和user_id）
	}, nil
}
