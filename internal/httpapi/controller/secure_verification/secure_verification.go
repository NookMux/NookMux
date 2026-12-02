package secureverificationcontroller

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"math"
	"net/http"
	"time"
)

const (
	// SecureVerificationSessionKey means the user has fully passed secure verification.
	SecureVerificationSessionKey = "secure_verified_at"
	// SecureVerificationUserIDSessionKey 绑定安全验证通过的用户，避免验证态被其他身份复用
	SecureVerificationUserIDSessionKey = "secure_verified_user_id"
	SecureVerificationMethodSessionKey = "secure_verified_method"
	SecureVerificationMethod2FA        = "2fa"
	SecureVerificationMethodPasskey    = "passkey"
	SecureVerificationMethodPassword   = "password"
	// SecureVerificationScopeSessionKey 绑定验证用途：单次证明的作用域，
	// 消费时逐字匹配，防止一次验证跨操作重放。
	SecureVerificationScopeSessionKey = "secure_verified_scope"
	// PasskeyReadySessionKey means WebAuthn finished and /api/verify can finalize step-up verification.
	PasskeyReadySessionKey = "secure_passkey_ready_at"
	// SecureVerificationTimeout 验证有效期（秒）
	SecureVerificationTimeout = 300 // 5分钟
	// PasskeyReadyTimeout passkey ready 标记有效期（秒）
	PasskeyReadyTimeout = 60
)

// 敏感操作的安全验证作用域：验证请求携带、消费时逐字比对。
const (
	ScopeAccessToken     = "access_token"
	ScopeEmailBind       = "email_bind"
	ScopeAccountDelete   = "account_delete"
	ScopeAdminUserManage = "admin_user_manage"
	Scope2FASetup        = "2fa_setup"
	ScopeOAuthBind       = "oauth_bind"
)

type UniversalVerifyRequest struct {
	Method string `json:"method"` // "2fa"、"passkey" 或 "password"
	Code   string `json:"code,omitempty"`
	// Password 用于 method=password 的原密码再认证（无二因子账户的退路）。
	Password string `json:"password,omitempty"`
	// Scope 可选的验证用途作用域：敏感操作要求证明绑定具体动作。
	Scope string `json:"scope,omitempty"`
}

type VerificationStatusResponse struct {
	Verified  bool  `json:"verified"`
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// UniversalVerify 通用验证接口
// 支持 2FA 和 Passkey 验证，验证成功后在 session 中记录时间戳
func UniversalVerify(c *gin.Context) {
	userId := c.GetInt("id")
	if userId == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{
			"success": false,
			"message": i18n.T(c, i18n.MsgNotLoggedIn),
		})
		return
	}

	var req UniversalVerifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}

	// 获取用户信息
	user := &userstore.User{Id: userId}
	if err := user.FillUserById(); err != nil {
		common.SysError("fill user by id failed: " + err.Error())
		if errors.Is(err, dbstore.ErrNotFound) {
			httpapi.ApiErrorI18n(c, i18n.MsgPasskeyUserInfoFailed)
			return
		}
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if user.Status != common.UserStatusEnabled {
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeyUserDisabled)
		return
	}

	// 检查用户的验证方式
	twoFA, twoFAErr := twofastore.GetTwoFAByUserId(userId)
	if twoFAErr != nil {
		common.SysError("get twofa by user id failed: " + twoFAErr.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	has2FA := twoFA != nil && twoFA.IsEnabled

	// 根据验证方式进行验证
	var verified bool
	var verifyMethod string
	var err error
	var locked bool

	switch req.Method {
	case "2fa":
		if !has2FA {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyTwoFANotEnabled)
			return
		}
		if req.Code == "" {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyCodeRequired)
			return
		}
		verified, locked, err = ValidateTwoFactorCode(twoFA, req.Code)
		switch {
		case locked:
			RespondTwoFALocked(c, twoFA)
			return
		case err != nil:
			common.SysError("validate 2fa code failed: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		verifyMethod = "2FA"

	case "passkey":
		// 只有 passkey 方式需要知道账户是否绑定了 Passkey。
		if _, passkeyErr := passkeystore.GetPasskeyByUserID(userId); passkeyErr != nil {
			if !errors.Is(passkeyErr, dbstore.ErrNotFound) {
				common.SysError("get passkey by user id failed: " + passkeyErr.Error())
				httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
				return
			}
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyPasskeyNotEnabled)
			return
		}
		verified, err = consumePasskeyReady(c, userId)
		if err != nil {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyInvalidPasskeyState)
			return
		}
		if !verified {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyPasskeyRequired)
			return
		}
		verifyMethod = "Passkey"

	case "password":
		// 原密码再认证：无二因子账户完成敏感操作验证的退路。
		if user.Password == "" {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyPasswordNotSet)
			return
		}
		if req.Password == "" {
			httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyCodeRequired)
			return
		}
		verified = security.ValidatePasswordAndHash(req.Password, user.Password)
		verifyMethod = "Password"

	default:
		httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyUnsupportedMethod, map[string]any{"Method": req.Method})
		return
	}

	if !verified {
		httpapi.ApiErrorI18n(c, i18n.MsgSecureVerifyFailed)
		return
	}

	// 验证成功，在 session 中记录时间戳、绑定当前用户与验证用途作用域
	now, err := setSecureVerificationSession(c, userId, req.Method, req.Scope)
	if err != nil {
		common.SysError("save secure verification session failed: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgPasskeySaveVerifyFailed)
		return
	}

	// 记录日志
	userstore.RecordLog(userId, logstore.LogTypeSystem, fmt.Sprintf("通用安全验证成功 (验证方式: %s)", verifyMethod))

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": i18n.T(c, i18n.MsgSecureVerifySuccess),
		"data": gin.H{
			"verified":   true,
			"expires_at": now + SecureVerificationTimeout,
		},
	})
}

// PasskeyVerifyAndMarkReadySession writes a short-lived marker consumed by /api/verify.
func PasskeyVerifyAndMarkReadySession(c *gin.Context, userId int) (int64, error) {
	session := sessions.Default(c)
	now := time.Now().Unix()
	session.Set(PasskeyReadySessionKey, now)
	session.Set(SecureVerificationUserIDSessionKey, userId)
	session.Delete(SecureVerificationSessionKey)
	session.Delete(SecureVerificationMethodSessionKey)
	return now, session.Save()
}

func setSecureVerificationSession(c *gin.Context, userId int, method string, scope string) (int64, error) {
	session := sessions.Default(c)
	now := time.Now().Unix()
	session.Delete(PasskeyReadySessionKey)
	session.Set(SecureVerificationSessionKey, now)
	session.Set(SecureVerificationUserIDSessionKey, userId)
	session.Set(SecureVerificationMethodSessionKey, method)
	session.Set(SecureVerificationScopeSessionKey, scope)
	return now, session.Save()
}

// RequireScopeVerification 校验绑定指定作用域的安全验证：验证必须绑定当
// 前用户、未过期、作用域逐字匹配（可选 method 白名单进一步收紧验证方
// 式）。cookie 会话由客户端持有、服务端无法强制单次消费，证明在窗口期内
// 对本作用域有效（与上游语义一致）；失败时写入 403 响应并返回 false。
func RequireScopeVerification(c *gin.Context, scope string, allowedMethods ...string) bool {
	// 优先取中间件注入的用户 ID；OAuth 回调等未挂 UserAuth 的路径回退读会话。
	userId := c.GetInt("id")
	session := sessions.Default(c)
	if userId == 0 {
		if sid, ok := sessionInt(session.Get("id")); ok {
			userId = sid
		}
	}
	if userId == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{
			"success": false,
			"message": i18n.T(c, i18n.MsgNotLoggedIn),
		})
		return false
	}
	verifiedAtRaw := session.Get(SecureVerificationSessionKey)
	verifiedAt, ok := verifiedAtRaw.(int64)
	if verifiedAtRaw == nil || !ok {
		respondScopeVerificationError(c, i18n.MsgSecureVerifyRequired)
		return false
	}
	verifiedUserId, ok := sessionInt(session.Get(SecureVerificationUserIDSessionKey))
	if !ok || verifiedUserId != userId {
		clearStaleVerification(c)
		respondScopeVerificationError(c, i18n.MsgSecureVerifyInvalid)
		return false
	}
	if time.Now().Unix()-verifiedAt >= SecureVerificationTimeout {
		clearStaleVerification(c)
		respondScopeVerificationError(c, i18n.MsgSecureVerifyExpired)
		return false
	}
	if gotScope, _ := session.Get(SecureVerificationScopeSessionKey).(string); gotScope != scope {
		respondScopeVerificationError(c, i18n.MsgSecureVerifyRequired)
		return false
	}
	if len(allowedMethods) > 0 {
		method, _ := session.Get(SecureVerificationMethodSessionKey).(string)
		allowed := false
		for _, m := range allowedMethods {
			if method == m {
				allowed = true
				break
			}
		}
		if !allowed {
			clearStaleVerification(c)
			respondScopeVerificationError(c, i18n.MsgSecureVerifyInvalid)
			return false
		}
	}
	// 验证在作用域内窗口期有效，不逐次消费。
	return true
}

func respondScopeVerificationError(c *gin.Context, msgKey string) {
	c.JSON(http.StatusForbidden, gin.H{
		"success": false,
		"message": i18n.T(c, msgKey),
		"code":    "VERIFICATION_REQUIRED",
	})
	c.Abort()
}

// clearStaleVerification 清除会话里对当前用户已经失效的安全验证态：验证时间、所属用户、验证方式、作用域与 Passkey
// 就绪标记一并删除。清除没能保存时记带原因的系统错误日志：调用方照常拒绝这次请求，留在会话里的失效状态在
// 后续请求中同样不被采信。
func clearStaleVerification(c *gin.Context) {
	session := sessions.Default(c)
	session.Delete(SecureVerificationSessionKey)
	session.Delete(SecureVerificationUserIDSessionKey)
	session.Delete(SecureVerificationMethodSessionKey)
	session.Delete(SecureVerificationScopeSessionKey)
	session.Delete(PasskeyReadySessionKey)
	if err := session.Save(); err != nil {
		common.SysError("clear secure verification session failed: " + err.Error())
	}
}

// InvalidateUserCache 在登录凭证（两步验证、备用码、Passkey）的变更落库之后失效用户 userId 的缓存，凭证版本号的
// 新值才对后续请求可见。出错时记带原因的系统错误日志、回应数据库错误并返回 false；failure 是系统错误日志里
// 说明这一步的文字。
func InvalidateUserCache(c *gin.Context, userId int, failure string) bool {
	if err := userstore.InvalidateUserCache(userId); err != nil {
		common.SysError(failure + ": " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return false
	}
	return true
}

func sessionInt(raw interface{}) (int, bool) {
	switch value := raw.(type) {
	case int:
		return value, true
	case int32:
		return int(value), true
	case int64:
		return int(value), true
	default:
		return 0, false
	}
}

func hasSecureVerificationForUser(c *gin.Context, userId int) (bool, int64) {
	session := sessions.Default(c)
	verifiedAt, ok := session.Get(SecureVerificationSessionKey).(int64)
	if !ok {
		return false, 0
	}
	verifiedUserId, ok := sessionInt(session.Get(SecureVerificationUserIDSessionKey))
	if !ok || verifiedUserId != userId {
		return false, 0
	}
	if time.Now().Unix()-verifiedAt >= SecureVerificationTimeout {
		return false, 0
	}
	return true, verifiedAt
}

// HasSecureVerificationMethodForUser 报告指定用户是否已通过指定方式（2fa/passkey）的安全验证。
func HasSecureVerificationMethodForUser(c *gin.Context, userId int, method string) bool {
	ok, _ := hasSecureVerificationForUser(c, userId)
	if !ok {
		return false
	}
	session := sessions.Default(c)
	verifiedMethod, ok := session.Get(SecureVerificationMethodSessionKey).(string)
	return ok && verifiedMethod == method
}

// ValidateTOTPCode 以 TOTP 校验 6 位数字验证码 cleanCode。返回是否验证通过；locked 为 true 表示账户处于
// 锁定期内：账户此前已被锁定而验证码没有被校验，或这一次失败恰好达到失败次数上限而触发锁定；err 只会
// 是数据库错误。
func ValidateTOTPCode(twoFA *twofastore.TwoFA, cleanCode string) (bool, bool, error) {
	valid, err := twoFA.ValidateTOTPAndUpdateUsage(cleanCode)
	switch {
	case !valid && twoFA.IsLocked():
		return false, true, nil
	case err != nil:
		return false, false, err
	}
	return valid, false, nil
}

// ValidateBackupCode 校验备用码，匹配时核销。locked 为 true 表示账户处于锁定期内：账户此前已被锁定而
// 备用码没有被校验，或这一次失败恰好达到失败次数上限而触发锁定。err 只会是数据库错误：不是备用码
// 格式的验证码、不匹配的备用码都返回 (false, false, nil)。
func ValidateBackupCode(twoFA *twofastore.TwoFA, code string) (bool, bool, error) {
	valid, err := twoFA.ValidateBackupCodeAndUpdateUsage(code)
	switch {
	case !valid && twoFA.IsLocked():
		return false, true, nil
	case err != nil && !security.ValidateBackupCode(code):
		return false, false, nil
	}
	return valid, false, err
}

// ValidateTwoFactorCode 依次以 TOTP 与备用码校验 code：验证码不是 6 位数字或 TOTP 不对时，同一枚验证码
// 再按备用码校验。返回是否验证通过；locked 为 true 表示账户处于锁定期内，包括这一次失败恰好达到失败
// 次数上限而触发锁定；err 只会是数据库错误。
func ValidateTwoFactorCode(twoFA *twofastore.TwoFA, code string) (bool, bool, error) {
	if cleanCode, numericErr := security.ValidateNumericCode(code); numericErr == nil {
		valid, locked, err := ValidateTOTPCode(twoFA, cleanCode)
		if valid || locked || err != nil {
			return valid, locked, err
		}
	}

	// TOTP 不对：同一枚验证码再按备用码校验
	return ValidateBackupCode(twoFA, code)
}

// RespondTwoFALocked 回应两步验证账户的锁定状态与剩余等待秒数，供校验两步验证码的处理器在账户
// 处于锁定期内时使用。
func RespondTwoFALocked(c *gin.Context, twoFA *twofastore.TwoFA) {
	seconds := int64(math.Ceil(time.Until(*twoFA.LockedUntil).Seconds()))
	httpapi.ApiErrorI18n(c, i18n.MsgTwoFALocked, map[string]any{"Seconds": seconds})
}

// consumePasskeyReady 取走用户的 Passkey 就绪标记：标记由该用户在 PasskeyReadyTimeout 秒内写入时返回
// true。标记不属于该用户时取走并返回 false。标记的格式不对时取走并返回错误；取走标记没能保存进会话时
// 返回会话存储的错误，这时不判定验证是否通过。
func consumePasskeyReady(c *gin.Context, userId int) (bool, error) {
	session := sessions.Default(c)
	readyAtRaw := session.Get(PasskeyReadySessionKey)
	if readyAtRaw == nil {
		return false, nil
	}

	readyAt, ok := readyAtRaw.(int64)
	if !ok {
		if err := discardPasskeyReady(c); err != nil {
			return false, err
		}
		return false, fmt.Errorf("%s", i18n.T(c, i18n.MsgSecureVerifyInvalidPasskeyState))
	}

	verifiedUserId, ok := sessionInt(session.Get(SecureVerificationUserIDSessionKey))
	if !ok || verifiedUserId != userId {
		err := discardPasskeyReady(c)
		return false, err
	}

	if err := discardPasskeyReady(c); err != nil {
		return false, err
	}
	if time.Now().Unix()-readyAt >= PasskeyReadyTimeout {
		return false, nil
	}
	return true, nil
}

// discardPasskeyReady 取走会话里的 Passkey 就绪标记：删除之后保存。保存没有成功时记带原因的系统错误日志
// 并返回会话存储的错误。
func discardPasskeyReady(c *gin.Context) error {
	session := sessions.Default(c)
	session.Delete(PasskeyReadySessionKey)
	if err := session.Save(); err != nil {
		common.SysError("delete passkey ready session failed: " + err.Error())
		return err
	}
	return nil
}
