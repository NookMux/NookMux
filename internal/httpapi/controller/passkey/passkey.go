package passkeycontroller

import (
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/system"
	audit "github.com/NookMux/NookMux/internal/domain/audit"
	"github.com/NookMux/NookMux/internal/httpapi"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	passkeysvc "github.com/NookMux/NookMux/internal/infra/passkey"
	"github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/go-webauthn/webauthn/protocol"
	webauthnlib "github.com/go-webauthn/webauthn/webauthn"
	"gorm.io/gorm"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type PasskeyRegisterRequest struct {
	DeviceName string `json:"device_name"`
}

const (
	passkeyRegistrationDeviceNameSessionKey = "passkey_registration_device_name"
	maxPasskeyDeviceNameLength              = 255
)

type PasskeyListItem struct {
	ID             int        `json:"id"`
	DeviceName     string     `json:"device_name"`
	Attachment     string     `json:"attachment"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

func normalizePasskeyDeviceName(deviceName string) string {
	deviceName = strings.TrimSpace(deviceName)
	runes := []rune(deviceName)
	if len(runes) > maxPasskeyDeviceNameLength {
		deviceName = string(runes[:maxPasskeyDeviceNameLength])
	}
	return deviceName
}

func PasskeyRegisterBegin(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	user := getSessionUser(c)
	if user == nil {
		return
	}

	if !requirePasskeyRegistrationVerification(c, user.Id) {
		return
	}

	settings := system.GetPasskeySettings()
	maxPasskeys := settings.MaxPasskeysPerUser
	if maxPasskeys < 1 {
		maxPasskeys = 1
	}

	count, err := passkeystore.CountPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("count passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if count >= int64(maxPasskeys) {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLimitReached, map[string]any{"Max": maxPasskeys})
		return
	}

	credentials, err := passkeystore.GetPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("get passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	waUser := passkeysvc.NewWebAuthnUser(user, credentials)
	var options []webauthnlib.RegistrationOption
	if len(credentials) > 0 {
		excludeList := make([]protocol.CredentialDescriptor, 0, len(credentials))
		for _, cred := range credentials {
			webAuthnCredential := cred.ToWebAuthnCredential()
			excludeList = append(excludeList, webAuthnCredential.Descriptor())
		}
		options = append(options, webauthnlib.WithExclusions(excludeList))
	}

	creation, sessionData, err := wa.BeginRegistration(waUser, options...)
	if err != nil {
		respondPasskeyConfigFailure(c, "begin passkey registration failed", err)
		return
	}

	var req PasskeyRegisterRequest
	session := sessions.Default(c)
	if err := c.ShouldBindJSON(&req); err == nil {
		deviceName := normalizePasskeyDeviceName(req.DeviceName)
		if deviceName != "" {
			session.Set(passkeyRegistrationDeviceNameSessionKey, deviceName)
		} else {
			session.Delete(passkeyRegistrationDeviceNameSessionKey)
		}
	} else {
		session.Delete(passkeyRegistrationDeviceNameSessionKey)
	}

	if err := passkeysvc.SaveSessionData(c, passkeysvc.RegistrationSessionKey, sessionData); err != nil {
		common.SysError("save passkey registration session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCreateFailed)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"options": creation,
		},
	})
}

func PasskeyRegisterFinish(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	user := getSessionUser(c)
	if user == nil {
		return
	}

	if !requirePasskeyRegistrationVerification(c, user.Id) {
		return
	}

	settings := system.GetPasskeySettings()
	maxPasskeys := settings.MaxPasskeysPerUser
	if maxPasskeys < 1 {
		maxPasskeys = 1
	}

	count, err := passkeystore.CountPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("count passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if count >= int64(maxPasskeys) {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLimitReached, map[string]any{"Max": maxPasskeys})
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	sessionData, err := passkeysvc.PopSessionData(c, passkeysvc.RegistrationSessionKey)
	if err != nil {
		common.SysError("pop passkey registration session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCreateFailed)
		return
	}

	// 注册校验只核对用户与会话数据，不读取已绑定的凭据
	waUser := passkeysvc.NewWebAuthnUser(user, nil)
	credential, err := wa.FinishRegistration(waUser, *sessionData, c.Request)
	if err != nil {
		common.SysError("finish passkey registration failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCreateFailed)
		return
	}

	passkeyCredential := passkeystore.NewPasskeyCredentialFromWebAuthn(user.Id, credential)
	if passkeyCredential == nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCreateFailed)
		return
	}

	session := sessions.Default(c)
	if deviceName, ok := session.Get(passkeyRegistrationDeviceNameSessionKey).(string); ok {
		passkeyCredential.DeviceName = normalizePasskeyDeviceName(deviceName)
	}
	session.Delete(passkeyRegistrationDeviceNameSessionKey)
	if err := session.Save(); err != nil {
		common.SysError("clear passkey registration device name session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCreateFailed)
		return
	}

	if err := passkeystore.CreatePasskeyCredential(passkeyCredential); err != nil {
		common.SysError("create passkey credential failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgPasskeyRegisterOK, nil)
}

func PasskeyDelete(c *gin.Context) {
	user := getSessionUser(c)
	if user == nil {
		return
	}

	if !requirePasskeyDeleteVerification(c, user.Id) {
		return
	}

	idStr := c.Param("id")
	if idStr == "" {
		if err := passkeystore.DeletePasskeyByUserID(user.Id); err != nil {
			common.SysError("delete passkey by user id failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
	} else {
		id, err := strconv.Atoi(idStr)
		if err != nil {
			httpapi.ApiErrorI18n(c, i18n.MsgPasskeyInvalidID)
			return
		}

		credential, err := passkeystore.GetPasskeyByID(id)
		if err != nil {
			if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
				httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCredentialNotFound)
				return
			}
			common.SysError("get passkey by id failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}

		if credential.UserID != user.Id {
			c.JSON(http.StatusForbidden, gin.H{
				"success": false,
				"message": i18n.T(c, i18n.MsgPasskeyDeleteDenied),
			})
			return
		}

		if err := passkeystore.DeletePasskeyByID(id); err != nil {
			common.SysError("delete passkey by id failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgPasskeyUnbound, nil)
}

func PasskeyStatus(c *gin.Context) {
	user := getSessionUser(c)
	if user == nil {
		return
	}

	credentials, err := passkeystore.GetPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("get passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	settings := system.GetPasskeySettings()
	maxPasskeys := settings.MaxPasskeysPerUser
	if maxPasskeys < 1 {
		maxPasskeys = 1
	}

	passkeys := make([]PasskeyListItem, 0, len(credentials))
	for _, cred := range credentials {
		passkeys = append(passkeys, PasskeyListItem{
			ID:             cred.ID,
			DeviceName:     cred.DeviceName,
			Attachment:     cred.Attachment,
			BackupEligible: cred.BackupEligible,
			BackupState:    cred.BackupState,
			LastUsedAt:     cred.LastUsedAt,
			CreatedAt:      cred.CreatedAt,
		})
	}

	data := gin.H{
		"enabled":      len(credentials) > 0,
		"passkeys":     passkeys,
		"count":        len(credentials),
		"max_passkeys": maxPasskeys,
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
}

func PasskeyLoginBegin(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	// 登录仪式强制用户在场验证（UV）：passkey 作为已注册因子替代 TOTP 的
	// 前提是凭据使用经过本人生物特征/PIN 确认，否则凭据文件泄漏即等于
	// 账户泄漏。注册仪式保持系统设置的可配置值不变。
	assertion, sessionData, err := wa.BeginDiscoverableLogin(
		webauthnlib.WithUserVerification(protocol.VerificationRequired),
	)
	if err != nil {
		respondPasskeyConfigFailure(c, "begin passkey discoverable login failed", err)
		return
	}

	if err := passkeysvc.SaveSessionData(c, passkeysvc.LoginSessionKey, sessionData); err != nil {
		common.SysError("save passkey login session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgUserSessionSaveFailed)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"options": assertion,
		},
	})
}

func PasskeyLoginFinish(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	sessionData, err := passkeysvc.PopSessionData(c, passkeysvc.LoginSessionKey)
	if err != nil {
		common.SysError("pop passkey login session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyStateInvalid)
		return
	}

	handler := func(rawID, userHandle []byte) (webauthnlib.User, error) {
		// 按凭证 ID 查找凭据：凭据未登记时原样返回未找到，查询出错时带上查询出错的标记交给调用方
		credential, err := passkeystore.GetPasskeyByCredentialID(rawID)
		if err != nil {
			if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", errPasskeyLoginLookupFailed, err)
		}

		// 读取凭据所属的用户：用户已不存在与读取被数据库拒绝分别带上标记交给调用方
		user := &userstore.User{Id: credential.UserID}
		if err := user.FillUserById(); err != nil {
			if errors.Is(err, dbstore.ErrNotFound) {
				return nil, fmt.Errorf("%w: %v", errPasskeyLoginUserInfoFailed, err)
			}
			return nil, fmt.Errorf("%w: %v", errPasskeyLoginLookupFailed, err)
		}

		// 断言携带 userHandle 时，它必须是这条凭据所属用户的 ID
		if len(userHandle) > 0 && string(userHandle) != strconv.Itoa(user.Id) {
			return nil, errPasskeyLoginUserHandleMismatch
		}

		return passkeysvc.NewWebAuthnUser(user, []*passkeystore.PasskeyCredential{credential}), nil
	}

	waUser, credential, err := wa.FinishPasskeyLogin(handler, *sessionData, c.Request)
	if err != nil {
		respondPasskeyLoginFailure(c, err)
		return
	}

	userWrapper, ok := waUser.(*passkeysvc.WebAuthnUser)
	if !ok {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyStateInvalid)
		return
	}

	modelUser := userWrapper.ModelUser()
	if modelUser == nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyStateInvalid)
		return
	}

	// 账户状态在断言通过签名校验之后才判定：持有有效凭据的用户得知账户已被禁用；没有通过校验的断言一律按
	// 校验失败回应，不说明账户状态。
	if modelUser.Status != common.UserStatusEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyUserDisabled)
		return
	}

	// 登录仪式已经按凭证 ID 读到这条凭据并通过签名校验：在原记录上记下这次断言的结果，主键、
	// 设备名与登记时间沿用原记录。凭据在这次请求途中被删除（用户解绑、管理员重置）时不重新登记它，
	// 拒绝登录。
	existingCred, err := passkeystore.GetPasskeyByCredentialID(credential.ID)
	switch {
	case errors.Is(err, passkeystore.ErrPasskeyNotFound):
		respondCredentialRemovedDuringCeremony(c, "login", credential.ID)
		return
	case err != nil:
		common.SysError("get passkey by credential id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	existingCred.ApplyValidatedCredential(credential)
	now := time.Now()
	existingCred.LastUsedAt = &now
	if err := passkeystore.UpdatePasskeyCredential(existingCred); err != nil {
		if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
			respondCredentialRemovedDuringCeremony(c, "login", credential.ID)
			return
		}
		common.SysError("update passkey credential failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	usercontroller.SetupLogin(modelUser, c)
}

// respondCredentialRemovedDuringCeremony 仪式的签名校验通过之后要更新凭据的使用记录时，凭据已被删除（用户解绑、
// 管理员重置）：拒绝这次请求，记系统错误日志并回应未找到凭证。日志只记凭证 ID 的长度，不记凭证 ID 本身；
// ceremony 说明是哪种仪式。
func respondCredentialRemovedDuringCeremony(c *gin.Context, ceremony string, credentialID []byte) {
	common.SysError(fmt.Sprintf("finish passkey %s failed: passkey not found for credential ID length %d", ceremony, len(credentialID)))
	httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCredentialNotFound)
}

// Passkey 登录收尾按凭证 ID 找到凭据之后，查询凭据所属用户这一步的失败原因。go-webauthn 把查找用户时的错误包进
// 登录仪式的错误里交回，控制器按这些哨兵错误区分回应。
var (
	// errPasskeyLoginUserInfoFailed 表示凭据所属的用户已不存在。
	errPasskeyLoginUserInfoFailed = errors.New("passkey login user not found")
	// errPasskeyLoginLookupFailed 表示查询凭据或读取凭据所属的用户时数据库出错。
	errPasskeyLoginLookupFailed = errors.New("passkey login lookup failed")
	// errPasskeyLoginUserHandleMismatch 表示断言里的 userHandle 不是凭据所属用户的 ID。
	errPasskeyLoginUserHandleMismatch = errors.New("passkey login user handle mismatch")
)

// respondPasskeyConfigFailure 在 WebAuthn 依赖方建立不起来或仪式无法开始时拒绝请求。原因在 Passkey 设置（依赖方
// ID、Origin、允许的访问协议）或仪式选项：回应配置类提示，并留下带原因的系统错误日志；step 说明失败的是哪一步。
func respondPasskeyConfigFailure(c *gin.Context, step string, err error) {
	common.SysError(step + ": " + err.Error())
	httpapi.ApiErrorI18n(c, i18n.MsgPasskeyConfigInvalid)
}

// respondPasskeyLoginFailure 按登录仪式失败的原因回应。按凭证 ID 找不到凭据、断言里的 userHandle 与凭据所属
// 用户不一致，是拒绝这次登录的原因：回应对应的提示，不记系统错误日志。凭据所属的用户已不存在时回应用户信息
// 获取失败，查询凭据或读取用户时数据库出错时回应数据库错误，两者都留下带原因的系统错误日志。其余失败都是断言
// 没有通过校验（断言格式不对、仪式数据过期或与断言不匹配、签名不对）：回应用户可见的校验未通过提示，并留下
// 带原因的系统错误日志。
func respondPasskeyLoginFailure(c *gin.Context, err error) {
	switch {
	case errors.Is(err, passkeystore.ErrPasskeyNotFound):
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCredentialNotFound)
	case errors.Is(err, errPasskeyLoginUserHandleMismatch):
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyUserHandleMismatch)
	case errors.Is(err, errPasskeyLoginUserInfoFailed):
		common.SysError("finish passkey login failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyUserInfoFailed)
	case errors.Is(err, errPasskeyLoginLookupFailed):
		common.SysError("finish passkey login failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
	default:
		common.SysError("finish passkey login failed: assertion rejected: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyVerifyFailed)
	}
}

func AdminResetPasskey(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyInvalidUserID)
		return
	}

	user := &userstore.User{Id: id}
	if err := user.FillUserById(); err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgUserNotExists)
			return
		}
		common.SysError("fill user by id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 角色层级检查：非 root 管理员不能重置同级或更高级用户的 passkey，
	// 匹配 ManageUser / AdminDisable2FA 的既有模式。
	myRole := c.GetInt("role")
	if myRole <= user.Role && myRole != common.RoleRootUser {
		httpapi.ApiErrorI18n(c, i18n.MsgUserNoPermissionHigherLevel)
		return
	}

	count, err := passkeystore.CountPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("count passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if count == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyNotBound)
		return
	}

	// 删除用户的全部 Passkey 凭据与失效目标用户全部既有会话在同一个事务里完成，任一步失败整体回滚。
	err = dbstore.DB.Transaction(func(tx *gorm.DB) error {
		if deleteErr := passkeystore.DeletePasskeyByUserIDTx(tx, user.Id); deleteErr != nil {
			return fmt.Errorf("delete passkey by user id failed: %w", deleteErr)
		}
		if bumpErr := userstore.BumpAuthVersionTx(tx, user.Id); bumpErr != nil {
			return fmt.Errorf("failed to bump auth version after admin resetting passkey: %w", bumpErr)
		}
		return nil
	})
	if err != nil {
		common.SysError(err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	audit.RecordAudit(c, auditstore.AuditModuleUser, auditstore.AuditActionDelete, "重置用户 Passkey: "+user.Username, nil, map[string]interface{}{"user_id": user.Id})

	// 事务已提交：失效目标用户的缓存，凭证版本号的新值才对后续请求可见。
	if !secureverificationcontroller.InvalidateUserCache(c, user.Id, "failed to invalidate user cache after admin resetting passkey") {
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgPasskeyResetOK, nil)
}

func PasskeyVerifyBegin(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	user := getSessionUser(c)
	if user == nil {
		return
	}

	credentials, err := passkeystore.GetPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("get passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if len(credentials) == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyNotBound)
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	waUser := passkeysvc.NewWebAuthnUser(user, credentials)
	assertion, sessionData, err := wa.BeginLogin(waUser)
	if err != nil {
		respondPasskeyConfigFailure(c, "begin passkey login failed", err)
		return
	}

	if err := passkeysvc.SaveSessionData(c, passkeysvc.VerifySessionKey, sessionData); err != nil {
		common.SysError("save passkey verify session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgUserSessionSaveFailed)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"options": assertion,
		},
	})
}

func PasskeyVerifyFinish(c *gin.Context) {
	if !system.GetPasskeySettings().Enabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyLoginDisabled)
		return
	}

	user := getSessionUser(c)
	if user == nil {
		return
	}

	wa, err := passkeysvc.BuildWebAuthn(c.Request)
	if err != nil {
		respondPasskeyConfigFailure(c, "build webauthn failed", err)
		return
	}

	credentials, err := passkeystore.GetPasskeysByUserID(user.Id)
	if err != nil {
		common.SysError("get passkeys failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if len(credentials) == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyNotBound)
		return
	}

	sessionData, err := passkeysvc.PopSessionData(c, passkeysvc.VerifySessionKey)
	if err != nil {
		common.SysError("pop passkey verify session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyInvalidPasskeyState)
		return
	}

	waUser := passkeysvc.NewWebAuthnUser(user, credentials)
	validatedCred, err := wa.FinishLogin(waUser, *sessionData, c.Request)
	if err != nil {
		respondPasskeyVerifyFailure(c, err)
		return
	}

	// 查找被验证的凭证并更新最后使用时间
	for _, cred := range credentials {
		credBytes, _ := base64.StdEncoding.DecodeString(cred.CredentialID)
		if string(credBytes) == string(validatedCred.ID) {
			now := time.Now()
			cred.LastUsedAt = &now
			cred.SignCount = validatedCred.Authenticator.SignCount
			if err := passkeystore.UpdatePasskeyCredential(cred); err != nil {
				if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
					respondCredentialRemovedDuringCeremony(c, "verification", validatedCred.ID)
					return
				}
				common.SysError("update passkey credential failed: " + err.Error())
				httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
				return
			}
			break
		}
	}

	_, err = secureverificationcontroller.PasskeyVerifyAndMarkReadySession(c, user.Id)
	if err != nil {
		common.SysError("save passkey verify session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeySaveVerifyFailed)
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgPasskeyVerifyOK, nil)
}

// getSessionUser 返回当前登录会话的用户。会话不成其为登录态、会话里的用户 ID 无效、用户已不存在或已被禁用时，
// 拒绝这次请求并返回 nil：回应 401 与对应的提示。读取用户被数据库拒绝时记带原因的系统错误日志、回应数据库错误并
// 返回 nil，不按未登录回应。
func getSessionUser(c *gin.Context) *userstore.User {
	session := sessions.Default(c)
	idRaw := session.Get("id")
	if idRaw == nil {
		rejectSessionUser(c, i18n.MsgNotLoggedIn)
		return nil
	}
	id, ok := idRaw.(int)
	if !ok {
		rejectSessionUser(c, i18n.MsgPasskeyInvalidSession)
		return nil
	}
	user := &userstore.User{Id: id}
	if err := user.FillUserById(); err != nil {
		common.SysError("failed to get session user by id: " + err.Error())
		if !errors.Is(err, dbstore.ErrNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return nil
		}
		rejectSessionUser(c, i18n.MsgPasskeyUserInfoFailed)
		return nil
	}
	if user.Status != common.UserStatusEnabled {
		rejectSessionUser(c, i18n.MsgPasskeyUserDisabled)
		return nil
	}
	return user
}

// rejectSessionUser 以 401 与提示 msgKey 拒绝这次请求。
func rejectSessionUser(c *gin.Context, msgKey string) {
	c.JSON(http.StatusUnauthorized, gin.H{
		"success": false,
		"message": i18n.T(c, msgKey),
	})
}

// respondPasskeyVerifyFailure 按安全验证仪式失败的原因回应。断言里的凭证 ID 不是当前用户的凭据时回应未找到凭证，
// 不记系统错误日志。其余失败都是断言没有通过校验（断言格式不对、仪式数据过期或与断言不匹配、签名不对）：回应用户
// 可见的校验未通过提示，并留下带原因的系统错误日志。凭据列表在仪式之前已由控制器读到，仪式本身不访问数据库。
func respondPasskeyVerifyFailure(c *gin.Context, err error) {
	var unknownCredential *protocol.ErrorUnknownCredential
	if errors.As(err, &unknownCredential) {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCredentialNotFound)
		return
	}
	common.SysError("finish passkey verification failed: assertion rejected: " + err.Error())
	httpapi.ApiErrorI18n(c, i18n.MsgPasskeyVerifyFailed)
}

func requirePasskeyRegistrationVerification(c *gin.Context, userID int) bool {
	twoFA, err := twofastore.GetTwoFAByUserId(userID)
	if err != nil {
		common.SysError("get two fa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	if twoFA != nil && twoFA.IsEnabled {
		return requireSecureVerificationMethod(c, userID, secureverificationcontroller.SecureVerificationMethod2FA)
	}
	// 仅-passkey 账户（未启用 2FA）：注册第二把凭据同样要求 passkey 方式
	// 验证，会话劫持者无法静默植入自己的凭据获得跨会话持久访问。
	_, err = passkeystore.GetPasskeyByUserID(userID)
	if err == nil {
		return requireSecureVerificationMethod(c, userID, secureverificationcontroller.SecureVerificationMethodPasskey)
	}
	if !errors.Is(err, passkeystore.ErrPasskeyNotFound) {
		common.SysError("get passkey by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	return true
}

func requirePasskeyDeleteVerification(c *gin.Context, userID int) bool {
	twoFA, err := twofastore.GetTwoFAByUserId(userID)
	if err != nil {
		common.SysError("get two fa by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	if twoFA != nil && twoFA.IsEnabled {
		return requireSecureVerificationMethod(c, userID, secureverificationcontroller.SecureVerificationMethod2FA)
	}

	_, err = passkeystore.GetPasskeyByUserID(userID)
	if err != nil {
		if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgPasskeyNotBound)
			return false
		}
		common.SysError("get passkey by user id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}

	return requireSecureVerificationMethod(c, userID, secureverificationcontroller.SecureVerificationMethodPasskey)
}

type PasskeyUpdateRequest struct {
	DeviceName string `json:"device_name"`
}

func PasskeyUpdate(c *gin.Context) {
	user := getSessionUser(c)
	if user == nil {
		return
	}

	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyInvalidID)
		return
	}

	credential, err := passkeystore.GetPasskeyByID(id)
	if err != nil {
		if errors.Is(err, passkeystore.ErrPasskeyNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgPasskeyCredentialNotFound)
			return
		}
		common.SysError("get passkey by id failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if credential.UserID != user.Id {
		c.JSON(http.StatusForbidden, gin.H{
			"success": false,
			"message": i18n.T(c, i18n.MsgPasskeyUpdateDenied),
		})
		return
	}

	var req PasskeyUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyRequestInvalid)
		return
	}

	credential.DeviceName = normalizePasskeyDeviceName(req.DeviceName)
	if err := passkeystore.UpdatePasskeyCredential(credential); err != nil {
		common.SysError("update passkey credential failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	httpapi.ApiSuccessI18n(c, i18n.MsgPasskeyUpdated, nil)
}

func requireSecureVerificationMethod(c *gin.Context, userID int, method string) bool {
	if !secureverificationcontroller.HasSecureVerificationMethodForUser(c, userID, method) {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeySecureRequired)
		return false
	}
	return true
}
