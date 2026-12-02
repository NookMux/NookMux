package tokenstore_test

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
)

// TestSearchUserTokensErrorsCarryCause 令牌搜索的三步查询——模糊搜索前的数量检查、匹配总数、
// 当前页——任一出错都返回带着出错原因的错误，调用方按错误链识别到出错的数据库语句。
func TestSearchUserTokensErrorsCarryCause(t *testing.T) {
	testsupport.OpenTestDB(t, &tokenstore.Token{})

	// keyword 带 %，搜索前先数一遍用户的令牌：三次读取依次是数量检查、匹配总数、当前页。
	const reads = 3
	for read := 1; read <= reads; read++ {
		stop := testsupport.FailReads(t, testsupport.NthReadOf("tokens", read))
		tokens, total, err := tokenstore.SearchUserTokens(1, "ab%", "", "", 0, false, 0, 10)
		stop()
		if tokens != nil || total != 0 || !errors.Is(err, testsupport.FaultError) {
			t.Errorf("第 %d 次读取出错时 SearchUserTokens = (%v, %d, %v), want nil、0 与带着注入的数据库错误的错误", read, tokens, total, err)
		}
	}

	if _, _, err := tokenstore.SearchUserTokens(1, "ab%", "", "", 0, false, 0, 10); err != nil {
		t.Fatalf("读取正常时搜索令牌失败: %v", err)
	}
}
