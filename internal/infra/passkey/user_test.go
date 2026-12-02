package passkey

import (
	"encoding/base64"
	"testing"

	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	webauthn "github.com/go-webauthn/webauthn/webauthn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedCredential 是一条已登记的 Passkey 凭据：凭证 ID 是 rawID 的 base64 写法。
func storedCredential(id int, rawID []byte) *passkeystore.PasskeyCredential {
	return &passkeystore.PasskeyCredential{
		ID:           id,
		CredentialID: base64.StdEncoding.EncodeToString(rawID),
		PublicKey:    base64.StdEncoding.EncodeToString([]byte("public-key")),
		UserPresent:  true,
		UserVerified: true,
	}
}

// TestWebAuthnUserAdaptsTheSuppliedCredentials WebAuthn 用户适配器把调用方传入的凭据按原顺序转成库的凭据：
// 凭证 ID 解码回原始字节，公钥与标志位原样带过去；没有传入凭据时不返回任何凭据。适配器只做数据转换、
// 不访问数据库，测试进程没有打开数据库句柄。
func TestWebAuthnUserAdaptsTheSuppliedCredentials(t *testing.T) {
	user := userstore.User{Id: 42, Username: "alice", DisplayName: "Alice"}
	first := storedCredential(7, []byte("credential-7"))
	second := storedCredential(8, []byte("credential-8"))

	assert.Equal(t, []byte("42"), NewWebAuthnUser(&user, nil).WebAuthnID())
	assert.Equal(t, "alice", NewWebAuthnUser(&user, nil).WebAuthnName())

	credentials := NewWebAuthnUser(&user, []*passkeystore.PasskeyCredential{first, second}).WebAuthnCredentials()
	require.Len(t, credentials, 2)
	assert.Equal(t, []byte("credential-7"), credentials[0].ID)
	assert.Equal(t, []byte("public-key"), credentials[0].PublicKey)
	assert.Equal(t, []byte("credential-8"), credentials[1].ID)
	for _, credential := range credentials {
		assert.Equal(t, webauthn.CredentialFlags{UserPresent: true, UserVerified: true}, credential.Flags)
	}

	assert.Empty(t, NewWebAuthnUser(&user, nil).WebAuthnCredentials())
	assert.Empty(t, NewWebAuthnUser(&user, []*passkeystore.PasskeyCredential{}).WebAuthnCredentials())
}
