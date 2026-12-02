package sample

import (
	"github.com/NookMux/NookMux/internal/store/token"
)

// 业务代码只导入资源包。
func countTokens(uid int) int {
	tokens, _ := token.GetTokensByUid(uid, 1)
	return len(tokens)
}
