package checkincontroller

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/store/checkin"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"net/http"
	"time"
)

// GetCheckinStatus 获取用户签到状态和历史记录
func GetCheckinStatus(c *gin.Context) {
	setting := operation.GetCheckinSetting()
	if !setting.Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgCheckinDisabled)
		return
	}
	userId := c.GetInt("id")
	// 获取月份参数，默认为当前月份
	month := c.DefaultQuery("month", time.Now().Format("2006-01"))

	stats, err := checkinstore.GetUserCheckinStats(userId, month)
	if err != nil {
		if !errors.As(err, new(*i18n.Error)) {
			common.SysError("failed to get checkin stats: " + err.Error())
		}
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": i18n.ResolveContextError(c, err, i18n.MsgDatabaseError),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"enabled":   setting.Enabled,
			"min_quota": setting.MinQuota,
			"max_quota": setting.MaxQuota,
			"stats":     stats,
		},
	})
}

// DoCheckin 执行用户签到
func DoCheckin(c *gin.Context) {
	setting := operation.GetCheckinSetting()
	if !setting.Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgCheckinDisabled)
		return
	}

	userId := c.GetInt("id")

	checkin, err := checkinstore.UserCheckin(userId)
	if err != nil {
		if !isExpectedCheckinRejection(err) {
			common.SysError(fmt.Sprintf("checkin failed (user_id=%d): %v", userId, err))
		}
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": checkinFailureMessage(c, err),
		})
		return
	}
	userstore.RecordLog(userId, logstore.LogTypeSystem, fmt.Sprintf("用户签到，获得额度 %s", log.LogQuota(checkin.QuotaAwarded)))
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": i18n.T(c, i18n.MsgCheckinSuccess),
		"data": gin.H{
			"quota_awarded": checkin.QuotaAwarded,
			"checkin_date":  checkin.CheckinDate},
	})
}

// checkinFailureMessage 返回签到没有成功时给用户的提示。并发重复签到与当天已签到是同一个结果：
// 今天已经有这个用户的签到记录，提示同为「今日已签到」。其余情况按错误自带的提示翻译，没有
// 提示的数据库错误归为签到失败。
func checkinFailureMessage(c *gin.Context, err error) string {
	if dbstore.IsUniqueViolation(err) {
		return i18n.T(c, i18n.MsgCheckinAlreadyChecked)
	}
	return i18n.ResolveContextError(c, err, i18n.MsgCheckinFailed)
}

// isExpectedCheckinRejection 报告签到被拒是否属于预期内的结果：签到功能已关闭、今天已经签到，
// 或者并发重复签到——签到前的检查之后另一个请求抢先写入了当天的签到记录，本次写入撞上
// 签到记录的唯一索引。预期内的拒绝不是系统故障，不记系统错误日志。
func isExpectedCheckinRejection(err error) bool {
	return errors.Is(err, checkinstore.ErrCheckinDisabled) ||
		errors.Is(err, checkinstore.ErrAlreadyCheckedInToday) ||
		dbstore.IsUniqueViolation(err)
}
