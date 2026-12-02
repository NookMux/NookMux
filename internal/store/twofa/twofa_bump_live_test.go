package twofastore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/stretchr/testify/assert"
)

// TestLiveTwoFAWritesBumpAuthVersion 在当前库上替换备用码、禁用 2FA 时凭证版本号随同递增，凭证版本号写不进库则
// 两步都不生效。
func TestLiveTwoFAWritesBumpAuthVersion(t *testing.T) {
	bootTwoFAStore(t)
	assertTwoFAWritesBumpAuthVersion(t, failTwoFABump, failTwoFABackupCodeWrite, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "写不进库应带着注入的数据库错误")
	})
}
