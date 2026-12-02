package passkey

import (
	"errors"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	webauthn "github.com/go-webauthn/webauthn/webauthn"

	"github.com/NookMux/NookMux/pkg/jsonx"
)

var errSessionNotFound = errors.New("Passkey 会话不存在或已过期")

// SaveSessionData 把 WebAuthn 仪式数据 data 存进会话的 key 下并保存；data 为 nil 时删除 key 下的数据。
// 保存没有成功时返回会话存储的错误。
func SaveSessionData(c *gin.Context, key string, data *webauthn.SessionData) error {
	session := sessions.Default(c)
	if data == nil {
		session.Delete(key)
		return session.Save()
	}
	payload, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	session.Set(key, string(payload))
	return session.Save()
}

// PopSessionData 取走会话里 key 下的 WebAuthn 仪式数据，每份仪式数据只可用一次。key 下没有数据时返回
// errSessionNotFound；删除没能保存进会话时返回会话存储的错误，不交出仪式数据。
func PopSessionData(c *gin.Context, key string) (*webauthn.SessionData, error) {
	session := sessions.Default(c)
	raw := session.Get(key)
	if raw == nil {
		return nil, errSessionNotFound
	}
	session.Delete(key)
	if err := session.Save(); err != nil {
		return nil, err
	}
	var data webauthn.SessionData
	switch value := raw.(type) {
	case string:
		if err := jsonx.Unmarshal([]byte(value), &data); err != nil {
			return nil, err
		}
	case []byte:
		if err := jsonx.Unmarshal(value, &data); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("Passkey 会话格式无效")
	}
	return &data, nil
}
