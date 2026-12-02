package passkeycontroller_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	passkeycontroller "github.com/NookMux/NookMux/internal/httpapi/controller/passkey"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/stretchr/testify/require"
)

// passkeyRPID 是用例里 WebAuthn 依赖方的 ID，passkeyOrigin 是它的来源。
const (
	passkeyRPID   = "passkey.example.com"
	passkeyOrigin = "https://" + passkeyRPID
)

// passkeyTable 是 Passkey 凭据表名，故障注入按它识别语句。
const passkeyTable = "passkey_credentials"

// 测试路由的路径：注册、登录、状态，以及建立会话用的 sign-in。
const (
	passkeySignInPath         = "/sign-in"
	passkeyRegisterBeginPath  = "/api/user/self/passkey/register/begin"
	passkeyRegisterFinishPath = "/api/user/self/passkey/register/finish"
	passkeyLoginBeginPath     = "/api/user/passkey/login/begin"
	passkeyLoginFinishPath    = "/api/user/passkey/login/finish"
	passkeyVerifyBeginPath    = "/api/user/self/passkey/verify/begin"
	passkeyVerifyFinishPath   = "/api/user/self/passkey/verify/finish"
	passkeyStatusPath         = "/api/user/self/passkey"
)

// passkeyBrowser 是带 cookie 会话的测试客户端，同一实例发出的请求共用会话；poison 用来让紧接着的一个
// 请求保存不了会话。
type passkeyBrowser struct {
	server *httptest.Server
	client *http.Client
	poison *testsupport.SessionPoison
}

// passkeyVerifiedSession 返回「用户 userID 刚以 Passkey 方式通过了 2FA 设置的安全验证」的会话字段。
func passkeyVerifiedSession(userID int) map[string]any {
	return map[string]any{
		secureverificationcontroller.SecureVerificationSessionKey:       time.Now().Unix(),
		secureverificationcontroller.SecureVerificationUserIDSessionKey: userID,
		secureverificationcontroller.SecureVerificationMethodSessionKey: secureverificationcontroller.SecureVerificationMethodPasskey,
		secureverificationcontroller.SecureVerificationScopeSessionKey:  secureverificationcontroller.Scope2FASetup,
	}
}

// newPasskeyBrowser 起一个挂有 Passkey 路由与建立会话用的测试路由的服务，返回访问它的客户端。
func newPasskeyBrowser(t *testing.T) *passkeyBrowser {
	t.Helper()

	gin.SetMode(gin.TestMode)
	store := testsupport.NewCookieSessionStore()
	store.Options(sessions.Options{Path: "/", MaxAge: 300, SameSite: http.SameSiteLaxMode})
	poison := &testsupport.SessionPoison{}
	router := gin.New()
	router.Use(sessions.Sessions("session", store))
	router.Use(poison.Middleware())
	router.POST(passkeySignInPath, func(c *gin.Context) {
		var identity struct {
			ID       int  `json:"id"`
			Verified bool `json:"verified"`
		}
		if err := c.ShouldBindJSON(&identity); err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		session := sessions.Default(c)
		session.Set("id", identity.ID)
		if identity.Verified {
			for key, value := range passkeyVerifiedSession(identity.ID) {
				session.Set(key, value)
			}
		}
		if err := session.Save(); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.POST(passkeyRegisterBeginPath, passkeycontroller.PasskeyRegisterBegin)
	router.POST(passkeyRegisterFinishPath, passkeycontroller.PasskeyRegisterFinish)
	router.POST(passkeyLoginBeginPath, passkeycontroller.PasskeyLoginBegin)
	router.POST(passkeyLoginFinishPath, passkeycontroller.PasskeyLoginFinish)
	router.POST(passkeyVerifyBeginPath, passkeycontroller.PasskeyVerifyBegin)
	router.POST(passkeyVerifyFinishPath, passkeycontroller.PasskeyVerifyFinish)
	router.GET(passkeyStatusPath, passkeycontroller.PasskeyStatus)

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	require.NoError(t, err, "创建 cookie jar")
	return &passkeyBrowser{server: server, client: &http.Client{Jar: jar}, poison: poison}
}

// signIn 建立用户 userID 的登录会话；verified 为 true 时会话里带有「刚以 Passkey 方式通过安全验证」的标记。
func (b *passkeyBrowser) signIn(t *testing.T, userID int, verified bool) {
	t.Helper()

	body, err := jsonx.Marshal(map[string]any{"id": userID, "verified": verified})
	require.NoError(t, err, "编码建立会话的请求体")
	resp, err := b.client.Post(b.server.URL+passkeySignInPath, "application/json", bytes.NewReader(body))
	require.NoError(t, err, "建立会话")
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode, "建立会话的状态码")
}

// post 以 JSON 请求体 body 发出 POST target，返回统一响应；body 为空时不带请求体。
func (b *passkeyBrowser) post(t *testing.T, target string, body []byte) testsupport.APIResponse {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, b.server.URL+target, bytes.NewReader(body))
	require.NoError(t, err, "构造请求")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return b.send(t, req)
}

// get 发出 GET target，返回统一响应。
func (b *passkeyBrowser) get(t *testing.T, target string) testsupport.APIResponse {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, b.server.URL+target, nil)
	require.NoError(t, err, "构造请求")
	return b.send(t, req)
}

func (b *passkeyBrowser) send(t *testing.T, req *http.Request) testsupport.APIResponse {
	t.Helper()

	resp, err := b.client.Do(req)
	require.NoError(t, err, "发出请求")
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err, "读取响应体")
	recorder := httptest.NewRecorder()
	recorder.Code = resp.StatusCode
	_, _ = recorder.Body.Write(raw)
	return testsupport.DecodeResponse(t, recorder)
}

// softAuthenticator 是测试用的软件认证器：持有一对 P-256 密钥与一个凭证 ID，按 WebAuthn 生成注册证明
// （none 格式）与登录断言；认证器数据里用户在场与用户本人验证的标志位置位，备份相关标志位清零。
type softAuthenticator struct {
	key          *ecdsa.PrivateKey
	credentialID []byte
	signCount    uint32
}

func newSoftAuthenticator(t *testing.T) *softAuthenticator {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "生成 P-256 密钥")
	credentialID := make([]byte, 32)
	_, err = rand.Read(credentialID)
	require.NoError(t, err, "生成凭证 ID")
	return &softAuthenticator{key: key, credentialID: credentialID}
}

// cosePublicKey 以 COSE_Key 编码公钥，算法 ES256：map(5) {1: 2, 3: -7, -1: 1, -2: x, -3: y}。
func (a *softAuthenticator) cosePublicKey(t *testing.T) []byte {
	t.Helper()

	// 公钥的未压缩点编码：0x04、x 坐标 32 字节、y 坐标 32 字节
	point, err := a.key.PublicKey.Bytes()
	require.NoError(t, err, "编码公钥")
	require.Len(t, point, 65)
	key := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20}
	key = append(key, point[1:33]...)
	key = append(key, 0x22, 0x58, 0x20)
	return append(key, point[33:]...)
}

// authenticatorData 返回认证器数据：依赖方 ID 的哈希、标志位 flags、签名计数器，后接 attested（注册时带
// 证明的凭据数据，登录时为空）。
func (a *softAuthenticator) authenticatorData(flags byte, attested []byte) []byte {
	rpIDHash := sha256.Sum256([]byte(passkeyRPID))
	data := make([]byte, 0, 37+len(attested))
	data = append(data, rpIDHash[:]...)
	data = append(data, flags)
	data = binary.BigEndian.AppendUint32(data, a.signCount)
	return append(data, attested...)
}

// clientDataJSON 返回仪式的 clientData：ceremony 取 webauthn.create 或 webauthn.get。
func clientDataJSON(t *testing.T, ceremony, challenge string) []byte {
	t.Helper()

	data, err := jsonx.Marshal(map[string]any{"type": ceremony, "challenge": challenge, "origin": passkeyOrigin, "crossOrigin": false})
	require.NoError(t, err, "编码 clientData")
	return data
}

// attestationObject 以 CBOR 编码 none 格式的注册证明：map(3) {"attStmt": map(0), "authData": 字节串, "fmt": "none"}。
func attestationObject(authData []byte) []byte {
	// map(3)、text(7) "attStmt"、map(0)、text(8) "authData"、byte string、text(3) "fmt"、text(4) "none"
	object := []byte{0xa3, 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0, 0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x58, byte(len(authData))}
	object = append(object, authData...)
	return append(object, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e')
}

// credential 是登录与注册响应里公钥凭证的公共部分：凭证 ID 与它的 base64url 写法。
func (a *softAuthenticator) credential() protocol.PublicKeyCredential {
	return protocol.PublicKeyCredential{
		Credential: protocol.Credential{
			ID:   base64.RawURLEncoding.EncodeToString(a.credentialID),
			Type: string(protocol.PublicKeyCredentialType),
		},
		RawID: protocol.URLEncodedBase64(a.credentialID),
	}
}

// attestation 返回注册收尾的请求体：针对 challenge 的注册证明，认证器数据带新凭据的 ID 与公钥。
func (a *softAuthenticator) attestation(t *testing.T, challenge string) []byte {
	t.Helper()

	publicKey := a.cosePublicKey(t)
	attested := make([]byte, 0, 16+2+len(a.credentialID)+len(publicKey))
	attested = append(attested, make([]byte, 16)...) // AAGUID
	attested = binary.BigEndian.AppendUint16(attested, uint16(len(a.credentialID)))
	attested = append(attested, a.credentialID...)
	attested = append(attested, publicKey...)
	authData := a.authenticatorData(0x45, attested) // 用户在场、用户本人验证、带证明的凭据数据
	require.Less(t, len(authData), 256, "认证器数据的长度超出单字节长度前缀的 CBOR 字节串")
	body, err := jsonx.Marshal(protocol.CredentialCreationResponse{
		PublicKeyCredential: a.credential(),
		AttestationResponse: protocol.AuthenticatorAttestationResponse{
			AuthenticatorResponse: protocol.AuthenticatorResponse{
				ClientDataJSON: clientDataJSON(t, string(protocol.CreateCeremony), challenge),
			},
			AttestationObject: attestationObject(authData),
		},
	})
	require.NoError(t, err, "编码注册证明")
	return body
}

// assertion 返回登录收尾的请求体：针对 challenge 的登录断言，签名计数每次加一，userHandle 是用户 userID
// 的十进制写法。
func (a *softAuthenticator) assertion(t *testing.T, challenge string, userID int) []byte {
	t.Helper()

	a.signCount++
	authData := a.authenticatorData(0x05, nil) // 用户在场、用户本人验证
	clientData := clientDataJSON(t, string(protocol.AssertCeremony), challenge)
	clientDataHash := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), clientDataHash[:]...)
	digest := sha256.Sum256(signed)
	signature, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	require.NoError(t, err, "对登录断言签名")
	body, err := jsonx.Marshal(protocol.CredentialAssertionResponse{
		PublicKeyCredential: a.credential(),
		AssertionResponse: protocol.AuthenticatorAssertionResponse{
			AuthenticatorResponse: protocol.AuthenticatorResponse{ClientDataJSON: clientData},
			AuthenticatorData:     authData,
			Signature:             signature,
			UserHandle:            protocol.URLEncodedBase64(strconv.Itoa(userID)),
		},
	})
	require.NoError(t, err, "编码登录断言")
	return body
}

// ceremonyChallenge 是注册、登录选项 data.options.publicKey 里用到的字段。
type ceremonyChallenge struct {
	Options struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	} `json:"options"`
}

// startRegistration 以浏览器当前登录用户的身份开始 Passkey 注册，返回选项里的 challenge。
func startRegistration(t *testing.T, browser *passkeyBrowser) string {
	t.Helper()

	return ceremonyChallengeOf(t, browser.post(t, passkeyRegisterBeginPath, nil), "注册")
}

// ceremonyChallengeOf 发出 POST target，返回选项 data.options.publicKey 里的 challenge。
func ceremonyChallengeOf(t *testing.T, response testsupport.APIResponse, name string) string {
	t.Helper()

	testsupport.AssertAPISuccess(t, response)
	var options ceremonyChallenge
	testsupport.DecodeData(t, response, &options)
	require.NotEmpty(t, options.Options.PublicKey.Challenge, "%s选项里的 challenge", name)
	return options.Options.PublicKey.Challenge
}

// startPasskeyLogin 开始 Passkey 登录，返回选项里的 challenge。
func startPasskeyLogin(t *testing.T, browser *passkeyBrowser) string {
	t.Helper()

	return ceremonyChallengeOf(t, browser.post(t, passkeyLoginBeginPath, nil), "登录")
}

// startPasskeyVerify 以浏览器当前登录用户的身份开始 Passkey 安全验证，返回选项里的 challenge。
func startPasskeyVerify(t *testing.T, browser *passkeyBrowser) string {
	t.Helper()

	return ceremonyChallengeOf(t, browser.post(t, passkeyVerifyBeginPath, nil), "安全验证")
}
