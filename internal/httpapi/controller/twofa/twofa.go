package twofacontroller

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	audit "github.com/NookMux/NookMux/internal/domain/audit"
	"github.com/NookMux/NookMux/internal/httpapi"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	"strconv"
	"time"
)

// gateSetup2FAVerification 在 2FA 设置入口按账户已有因子施加单次验证门槛：
// 会话持有者不等于因子持有者，认证数据变更必须证明因子 possession。
// 无法确认账户是否绑定 Passkey 时不放行：读取 Passkey 出错即返回数据库错误。
func gateSetup2FAVerification(c *gin.Context, userId int) bool {
	existing, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	if existing != nil && existing.IsEnabled {
		return secureverificationcontroller.RequireScopeVerification(
			c, secureverificationcontroller.Scope2FASetup, secureverificationcontroller.SecureVerificationMethod2FA)
	}
	_, passkeyErr := passkeystore.GetPasskeyByUserID(userId)
	if passkeyErr == nil {
		return secureverificationcontroller.RequireScopeVerification(
			c, secureverificationcontroller.Scope2FASetup, secureverificationcontroller.SecureVerificationMethodPasskey)
	}
	if !errors.Is(passkeyErr, dbstore.ErrNotFound) {
		common.SysError("get passkey by user id failed: " + passkeyErr.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	user, err := userstore.GetUserById(userId, true)
	if err != nil {
		common.SysError("get user by id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	if user.Password != "" {
		return secureverificationcontroller.RequireScopeVerification(
			c, secureverificationcontroller.Scope2FASetup, secureverificationcontroller.SecureVerificationMethodPassword)
	}
	return true
}

// Setup2FARequest 设置2FA请求结构
type Setup2FARequest struct {
	Code string `json:"code" binding:"required"`
}

// Verify2FARequest 验证2FA请求结构
type Verify2FARequest struct {
	Code string `json:"code" binding:"required"`
}

// Setup2FAResponse 设置2FA响应结构
type Setup2FAResponse struct {
	Secret      string   `json:"secret"`
	QRCodeData  string   `json:"qr_code_data"`
	BackupCodes []string `json:"backup_codes"`
}

// Setup2FA 初始化2FA设置
func Setup2FA(c *gin.Context) {
	userId := c.GetInt("id")

	// 检查用户是否已经启用2FA
	existing, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if existing != nil && existing.IsEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFAAlreadyEnabledReset)
		return
	}

	// 认证数据变更前置单次验证：已有 2FA 用 2FA 方式、仅有 passkey 用
	// passkey 方式、仅有密码用原密码再认证；无任何可用因子的账户保持现状。
	if !gateSetup2FAVerification(c, userId) {
		return
	}

	// 如果存在已禁用的2FA记录，先删除它
	if existing != nil && !existing.IsEnabled {
		if err := existing.Delete(); err != nil {
			common.SysError("delete disabled twofa failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
	}

	// 获取用户信息
	user, err := userstore.GetUserById(userId, false)
	if err != nil {
		common.SysError("get user by id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 生成TOTP密钥
	key, err := security.GenerateTOTPSecret(user.Username)
	if err != nil {
		common.SysError("生成TOTP密钥失败: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFASecretGenerateFailed)
		return
	}

	// 生成备用码
	backupCodes, err := security.GenerateBackupCodes()
	if err != nil {
		common.SysError("生成备用码失败: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFABackupGenerateFailed)
		return
	}

	// 生成二维码数据
	qrCodeData := security.GenerateQRCodeData(key.Secret(), user.Username)

	// 创建2FA记录（暂未启用）
	twoFA := &twofastore.TwoFA{
		UserId:    userId,
		Secret:    key.Secret(),
		IsEnabled: false,
	}

	if err := twoFA.Create(); err != nil {
		common.SysError("create twofa failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 创建备用码记录
	if err := twofastore.CreateBackupCodes(userId, backupCodes); err != nil {
		common.SysError("保存备用码失败: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFABackupSaveFailed)
		return
	}

	// 记录操作日志
	userstore.RecordLog(userId, logstore.LogTypeSystem, "开始设置两步验证")

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": i18n.T(c, i18n.MsgTwoFASetupInitSuccess),
		"data": Setup2FAResponse{
			Secret:      key.Secret(),
			QRCodeData:  qrCodeData,
			BackupCodes: backupCodes,
		},
	})
}

// Enable2FA 启用2FA
func Enable2FA(c *gin.Context) {
	var req Setup2FARequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	userId := c.GetInt("id")

	// 获取2FA记录
	twoFA, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if twoFA == nil {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFASetupRequired)
		return
	}
	if twoFA.IsEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFAAlreadyEnabled)
		return
	}

	// 验证TOTP验证码
	cleanCode, err := security.ValidateNumericCode(req.Code)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	if !security.ValidateTOTPCode(twoFA.Secret, cleanCode) {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFACodeInvalid)
		return
	}

	// 启用2FA
	if err := twoFA.Enable(); err != nil {
		common.SysError("enable twofa failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 记录操作日志
	userstore.RecordLog(userId, logstore.LogTypeSystem, "成功启用两步验证")

	httpapi.ApiSuccessI18n(c, i18n.MsgTwoFAEnableSuccess, nil)
}

// Disable2FA 禁用2FA
func Disable2FA(c *gin.Context) {
	var req Verify2FARequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	userId := c.GetInt("id")

	// 获取2FA记录
	twoFA, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if twoFA == nil || !twoFA.IsEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFANotEnabled)
		return
	}

	// 验证TOTP验证码或备用码
	verified, locked, err := secureverificationcontroller.ValidateTwoFactorCode(twoFA, req.Code)
	switch {
	case locked:
		secureverificationcontroller.RespondTwoFALocked(c, twoFA)
		return
	case err != nil:
		common.SysError("validate 2fa code failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	case !verified:
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFACodeInvalid)
		return
	}

	// 禁用 2FA 与失效该用户全部既有会话（全端强制下线）在同一个事务里完成，任一步失败整体回滚。
	if err := disableTwoFAAndBumpAuthVersion(userId, "failed to bump auth version after disabling 2fa"); err != nil {
		if errors.Is(err, twofastore.ErrTwoFANotEnabled) {
			httpapi.ApiErrorI18n(c, i18n.MsgTwoFANotEnabled)
			return
		}
		common.SysError(err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 记录操作日志
	userstore.RecordLog(userId, logstore.LogTypeSystem, "禁用两步验证")

	// 事务已提交：失效用户缓存，凭证版本号的新值才对后续请求可见。
	if !secureverificationcontroller.InvalidateUserCache(c, userId, "failed to invalidate user cache after disabling 2fa") {
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgTwoFADisableSuccess, nil)
}

// Get2FAStatus 获取用户2FA状态
func Get2FAStatus(c *gin.Context) {
	userId := c.GetInt("id")

	twoFA, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	status := map[string]interface{}{
		"enabled": false,
		"locked":  false,
	}

	if twoFA != nil {
		status["enabled"] = twoFA.IsEnabled
		status["locked"] = twoFA.IsLocked()
		if twoFA.IsEnabled {
			// 获取剩余备用码数量
			backupCount, err := twofastore.GetUnusedBackupCodeCount(userId)
			if err != nil {
				common.SysError("get unused backup code count failed: " + err.Error())
				httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
				return
			}
			status["backup_codes_remaining"] = backupCount
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    status,
	})
}

// RegenerateBackupCodes 重新生成备用码
func RegenerateBackupCodes(c *gin.Context) {
	var req Verify2FARequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	userId := c.GetInt("id")

	// 获取2FA记录
	twoFA, err := twofastore.GetTwoFAByUserId(userId)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if twoFA == nil || !twoFA.IsEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFANotEnabled)
		return
	}

	// 验证TOTP验证码
	cleanCode, err := security.ValidateNumericCode(req.Code)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	valid, locked, err := secureverificationcontroller.ValidateTOTPCode(twoFA, cleanCode)
	switch {
	case locked:
		secureverificationcontroller.RespondTwoFALocked(c, twoFA)
		return
	case err != nil:
		common.SysError("validate totp code failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	case !valid:
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFACodeInvalid)
		return
	}

	// 生成新的备用码
	backupCodes, err := security.GenerateBackupCodes()
	if err != nil {
		common.SysError("生成备用码失败: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFABackupGenerateFailed)
		return
	}

	// 备用码属登录凭证：保存新的备用码与失效既有会话在同一个事务里完成，任一步失败整体回滚，原有备用码保持可用。
	var backupCodesErr error
	err = dbstore.DB.Transaction(func(tx *gorm.DB) error {
		if saveErr := twofastore.CreateBackupCodesTx(tx, userId, backupCodes); saveErr != nil {
			backupCodesErr = fmt.Errorf("保存备用码失败: %w", saveErr)
			return backupCodesErr
		}
		if bumpErr := userstore.BumpAuthVersionTx(tx, userId); bumpErr != nil {
			return fmt.Errorf("failed to bump auth version after regenerating backup codes: %w", bumpErr)
		}
		return nil
	})
	if err != nil {
		common.SysError(err.Error())
		if backupCodesErr != nil {
			httpapi.ApiErrorI18n(c, i18n.MsgTwoFABackupSaveFailed)
			return
		}
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 记录操作日志
	userstore.RecordLog(userId, logstore.LogTypeSystem, "重新生成两步验证备用码")

	// 事务已提交：失效用户缓存，凭证版本号的新值才对后续请求可见。
	if !secureverificationcontroller.InvalidateUserCache(c, userId, "failed to invalidate user cache after regenerating backup codes") {
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": i18n.T(c, i18n.MsgTwoFABackupRegenerateOK),
		"data": map[string]interface{}{
			"backup_codes": backupCodes,
		},
	})
}

// Verify2FALogin 登录时验证2FA
func Verify2FALogin(c *gin.Context) {
	var req Verify2FARequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	// 从会话中获取pending用户信息
	session := sessions.Default(c)
	pendingUserId := session.Get("pending_user_id")
	if pendingUserId == nil {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFASessionExpired)
		return
	}
	userId, ok := pendingUserId.(int)
	if !ok {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFASessionInvalid)
		return
	}
	// 校验 pending session 时效：时间戳缺失（旧 session）或已超过
	// SecureVerificationTimeout 的 pending session 一律拒绝（fail-closed），
	// 防止攻击者在长 cookie 有效期内反复尝试 TOTP/备用码。
	pendingSetAt := session.Get("pending_2fa_set_at")
	setAt, ok := pendingSetAt.(int64)
	if !ok || time.Now().Unix()-setAt >= secureverificationcontroller.SecureVerificationTimeout {
		session.Delete("pending_username")
		session.Delete("pending_user_id")
		session.Delete("pending_2fa_set_at")
		if err := session.Save(); err != nil {
			common.SysError("clear expired pending 2fa session failed: " + err.Error())
		}
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFASessionExpired)
		return
	}
	// 获取用户信息
	user, err := userstore.GetUserById(userId, false)
	if err != nil {
		if !errors.Is(err, dbstore.ErrNotFound) {
			common.SysError("get user by id failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": i18n.T(c, i18n.MsgUserNotExists),
		})
		return
	}

	// 获取2FA记录
	twoFA, err := twofastore.GetTwoFAByUserId(user.Id)
	if err != nil {
		common.SysError("get twofa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if twoFA == nil || !twoFA.IsEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFANotEnabled)
		return
	}

	// 验证TOTP验证码或备用码
	verified, locked, err := secureverificationcontroller.ValidateTwoFactorCode(twoFA, req.Code)
	switch {
	case locked:
		secureverificationcontroller.RespondTwoFALocked(c, twoFA)
		return
	case err != nil:
		common.SysError("validate 2fa code failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	case !verified:
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFACodeInvalid)
		return
	}

	// 2FA验证成功，清理pending会话信息并完成登录
	session.Delete("pending_username")
	session.Delete("pending_user_id")
	session.Delete("pending_2fa_set_at")
	if err := session.Save(); err != nil {
		common.SysError("failed to save session after 2fa verification: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgUserSessionSaveFailed)
		return
	}

	usercontroller.SetupLogin(user, c)
}

// Admin2FAStats 管理员获取2FA统计信息
func Admin2FAStats(c *gin.Context) {
	stats, err := twofastore.GetTwoFAStats()
	if err != nil {
		common.SysError("get twofa stats failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    stats,
	})
}

// AdminDisable2FA 管理员强制禁用用户2FA
func AdminDisable2FA(c *gin.Context) {
	userIdStr := c.Param("id")
	userId, err := strconv.Atoi(userIdStr)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyInvalidUserID)
		return
	}

	// 检查目标用户权限
	targetUser, err := userstore.GetUserById(userId, false)
	if err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgUserNotExists)
			return
		}
		common.SysError("get user by id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	myRole := c.GetInt("role")
	if myRole <= targetUser.Role && myRole != common.RoleRootUser {
		httpapi.ApiErrorI18n(c, i18n.MsgTwoFAAdminForbidden)
		return
	}

	// 禁用 2FA 与失效目标用户全部既有会话在同一个事务里完成，任一步失败整体回滚。
	if err := disableTwoFAAndBumpAuthVersion(userId, "failed to bump auth version after admin disabling 2fa"); err != nil {
		if errors.Is(err, twofastore.ErrTwoFANotEnabled) {
			httpapi.ApiErrorI18n(c, i18n.MsgTwoFANotEnabled)
			return
		}
		common.SysError(err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 记录操作日志：管理员身份放入 admin_info，避免目标用户可见内容泄露操作者。
	adminId := c.GetInt("id")
	adminName := c.GetString("username")
	adminInfo := map[string]interface{}{
		"admin_id":       adminId,
		"admin_username": adminName,
	}
	userstore.RecordLogWithAdminInfo(userId, logstore.LogTypeManage,
		"管理员强制禁用了用户的两步验证", adminInfo)

	audit.RecordAudit(c, auditstore.AuditModuleUser, auditstore.AuditActionDelete, "禁用用户 2FA: "+targetUser.Username, nil, map[string]interface{}{"user_id": userId})

	// 事务已提交：失效目标用户的缓存，凭证版本号的新值才对后续请求可见。
	if !secureverificationcontroller.InvalidateUserCache(c, userId, "failed to invalidate user cache after admin disabling 2fa") {
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgTwoFAAdminDisabled, nil)
}

// disableTwoFAAndBumpAuthVersion 在同一个事务里删除用户 userId 的 2FA 设置与备用码并递增凭证版本号，该用户的既有
// 会话随之在下一请求被拒绝；任一步失败整体回滚，2FA 保持启用。bumpFailure 是凭证版本号写不进库时错误里说明
// 这一步的文字。
func disableTwoFAAndBumpAuthVersion(userId int, bumpFailure string) error {
	return dbstore.DB.Transaction(func(tx *gorm.DB) error {
		if err := twofastore.DisableTwoFATx(tx, userId); err != nil {
			return fmt.Errorf("disable twofa failed: %w", err)
		}
		if err := userstore.BumpAuthVersionTx(tx, userId); err != nil {
			return fmt.Errorf("%s: %w", bumpFailure, err)
		}
		return nil
	})
}
