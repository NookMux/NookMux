package passkeystore_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestLivePasskeyWritesReportTheCause 在当前库上写入 Passkey 凭据被数据库拒绝时返回带上下文与数据库
// 自己那个错误的错误。
func TestLivePasskeyWritesReportTheCause(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeyWritesReportTheCause(t, dropPasskeyTable, func(t testing.TB, err error) {
		assert.Contains(t, strings.ToLower(err.Error()), passkeyTable, "写入出错应返回数据库自己的错误")
	})
}

// TestLivePasskeyUpdateFollowsTheStoredCredential 在当前库上更新凭据只跟着库里的那条凭据走：凭据已被
// 删除时返回 ErrPasskeyNotFound，不把它重新插回来。
func TestLivePasskeyUpdateFollowsTheStoredCredential(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeyUpdateFollowsTheStoredCredential(t)
}

// TestLivePasskeyUpdateRechecksTheStoredCredential 在当前库上更新凭据的影响行数为 0 时按主键复查：凭据
// 仍在算写入成功，复查出错返回那个数据库错误，凭据已被删除才返回 ErrPasskeyNotFound。
func TestLivePasskeyUpdateRechecksTheStoredCredential(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeyUpdateRechecksTheStoredCredential(t)
}
