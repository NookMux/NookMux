package redemptionstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/stretchr/testify/assert"
)

// TestLiveSearchRedemptionsMatchesPrefixLiterally 在当前库上按关键词搜索兑换码是名称的字面前缀匹配，
// % 与 _ 不作通配符。
func TestLiveSearchRedemptionsMatchesPrefixLiterally(t *testing.T) {
	bootRedemptionStore(t)
	assertSearchRedemptionsMatchesPrefixLiterally(t)
}

// TestLiveCreateRedemptionsWritesWholeBatch 在当前库上一次创建一批兑换码，其中一张写不进库时整批回滚。
func TestLiveCreateRedemptionsWritesWholeBatch(t *testing.T) {
	bootRedemptionStore(t)
	assertCreateRedemptionsWritesWholeBatch(t, failSecondRedemptionCreate, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "创建失败应带着注入的数据库错误")
	})
}
