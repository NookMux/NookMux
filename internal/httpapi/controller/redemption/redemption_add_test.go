package redemptioncontroller

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	redemptionstore "github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// administratorID 是调用新增兑换码接口的管理员。
const administratorID = 7

// addRedemptionRequest 是新增一批兑换码的请求体：三张名为「新年礼包」、每张 500 额度的兑换码。
const addRedemptionRequest = "{\"name\":\"新年礼包\",\"count\":3,\"quota\":500}"

// openAddRedemptionTestDB 用 SQLite 库替换主库句柄并建出兑换码表。
func openAddRedemptionTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t)
}

// addRedemption 以管理员 administratorID 的身份调用新增兑换码的接口。
func addRedemption(t *testing.T) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, AddRedemption, testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/redemption/",
		Body:   addRedemptionRequest,
		Values: map[string]any{"id": administratorID},
	})
}

// storedRedemptions 按 id 升序读回全部未软删除的兑换码。
func storedRedemptions(t *testing.T) []redemptionstore.Redemption {
	t.Helper()

	var redemptions []redemptionstore.Redemption
	require.NoError(t, dbstore.DB.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&redemptions).Error, "读回写入的兑换码")
	return redemptions
}

// TestAddRedemptionReturnsCreatedKeys 新增一批兑换码：接口返回这一批的密钥，库里写入的兑换码与之一一对应，
// 名称、额度与创建人取自请求。
func TestAddRedemptionReturnsCreatedKeys(t *testing.T) {
	openAddRedemptionTestDB(t)

	got := addRedemption(t)
	testsupport.AssertAPISuccess(t, got)

	var keys []string
	testsupport.DecodeData(t, got, &keys)
	stored := storedRedemptions(t)
	require.Len(t, keys, 3, "返回的密钥")
	require.Len(t, stored, 3, "写入的兑换码")
	for i, redemption := range stored {
		assert.Equal(t, keys[i], redemption.Key, "第 %d 张兑换码的密钥", i+1)
		assert.Equal(t, "新年礼包", redemption.Name, "第 %d 张兑换码的名称", i+1)
		assert.Equal(t, 500, redemption.Quota, "第 %d 张兑换码的额度", i+1)
		assert.Equal(t, administratorID, redemption.UserId, "第 %d 张兑换码的创建人", i+1)
	}
}

// TestAddRedemptionWritesWholeBatch 新增一批兑换码时其中一张写不进库：整批回滚，接口回应失败，数据是空列表。
func TestAddRedemptionWritesWholeBatch(t *testing.T) {
	openAddRedemptionTestDB(t)
	// 让 redemptions 表上的第二条 INSERT 语句失败。
	var creates atomic.Int64
	stop := testsupport.FailCreates(t, func(tx *gorm.DB) bool {
		return tx.Statement.Table == "redemptions" && creates.Add(1) == 2
	})
	defer stop()

	got := addRedemption(t)
	testsupport.AssertAPIFailure(t, got, i18n.MsgRedemptionCreateFailed)

	var data []string
	testsupport.DecodeData(t, got, &data)
	assert.Empty(t, data, "失败时返回的数据")
	assert.Empty(t, storedRedemptions(t), "回滚后没有写入任何兑换码")
}
