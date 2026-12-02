package passkey

import (
	"fmt"
	"strconv"
	"strings"

	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	webauthn "github.com/go-webauthn/webauthn/webauthn"
)

// WebAuthnUser 把用户及其已绑定的 Passkey 凭据适配成 webauthn 库的 User。
// 库在校验仪式时读取凭据列表的接口不返回错误，所以凭据列表由调用方查好后传入：本类型只做数据转换，
// 不访问数据库，查库及其数据库错误的处理留在能返回错误的调用方。
type WebAuthnUser struct {
	user        *userstore.User
	credentials []*passkeystore.PasskeyCredential
}

// NewWebAuthnUser 以用户 user 及其已绑定的凭据 credentials 构造 WebAuthn 校验用的用户。
// 只有传入的凭据能通过库的校验，仪式用不到凭据列表时传 nil。
func NewWebAuthnUser(user *userstore.User, credentials []*passkeystore.PasskeyCredential) *WebAuthnUser {
	return &WebAuthnUser{user: user, credentials: credentials}
}

func (u *WebAuthnUser) WebAuthnID() []byte {
	if u == nil || u.user == nil {
		return nil
	}
	return []byte(strconv.Itoa(u.user.Id))
}

func (u *WebAuthnUser) WebAuthnName() string {
	if u == nil || u.user == nil {
		return ""
	}
	name := strings.TrimSpace(u.user.Username)
	if name == "" {
		return fmt.Sprintf("user-%d", u.user.Id)
	}
	return name
}

func (u *WebAuthnUser) WebAuthnDisplayName() string {
	if u == nil || u.user == nil {
		return ""
	}
	display := strings.TrimSpace(u.user.DisplayName)
	if display != "" {
		return display
	}
	return u.WebAuthnName()
}

func (u *WebAuthnUser) WebAuthnCredentials() []webauthn.Credential {
	if u == nil || len(u.credentials) == 0 {
		return nil
	}
	result := make([]webauthn.Credential, 0, len(u.credentials))
	for _, credential := range u.credentials {
		result = append(result, credential.ToWebAuthnCredential())
	}
	return result
}

func (u *WebAuthnUser) ModelUser() *userstore.User {
	if u == nil {
		return nil
	}
	return u.user
}
