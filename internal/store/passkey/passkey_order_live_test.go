package passkeystore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/stretchr/testify/assert"
)

// TestLivePasskeysOrderedByLastUse 在当前库上列出用户的 Passkey 凭据时按最近使用时间从新到旧排列，没有使用记录的
// 排在最后。
func TestLivePasskeysOrderedByLastUse(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeysOrderedByLastUse(t)
}

// TestLiveDeletePasskeysBumpsAuthVersion 在当前库上删除用户的 Passkey 凭据并递增凭证版本号，两步在同一个事务里。
func TestLiveDeletePasskeysBumpsAuthVersion(t *testing.T) {
	bootPasskeyStore(t)
	assertDeletePasskeysBumpsAuthVersion(t, failPasskeyBump, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "凭证版本号写不进库应带着注入的数据库错误")
	})
}
