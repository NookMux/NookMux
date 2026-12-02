package tokencontroller_test

import (
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	tokencontroller "github.com/NookMux/NookMux/internal/httpapi/controller/token"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// tokenPageData 是令牌列表接口 data 里与读取有关的字段。
type tokenPageData struct {
	Items []tokenstore.Token `json:"items"`
	Total int                `json:"total"`
}

// seedToken 以 map 行写入一个启用、永不过期的令牌。
func seedToken(t *testing.T, userID int, key string) {
	t.Helper()

	now := common.GetTimestamp()
	row := map[string]any{
		"user_id":       userID,
		"key":           key,
		"name":          key,
		"status":        common.TokenStatusEnabled,
		"created_time":  now,
		"accessed_time": now,
		"expired_time":  -1,
	}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
		t.Fatalf("写入令牌 %s 失败: %v", key, err)
	}
}

// assertTokenListStopsOnCountFailure 令牌总数统计失败时，列表接口返回数据库错误，
// 不以 total 为 0 的分页数据返回成功。
func assertTokenListStopsOnCountFailure(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "token-owner", nil)
	seedToken(t, userID, "sk-test-token-a")
	seedToken(t, userID, "sk-test-token-b")
	list := testsupport.Request{
		Method: http.MethodGet,
		Target: "/api/token/",
		Values: map[string]any{"id": userID},
	}

	// 对照：列表带准确的总数。
	healthy := testsupport.Call(t, tokencontroller.GetAllTokens, list)
	testsupport.AssertAPISuccess(t, healthy)
	var data tokenPageData
	testsupport.DecodeData(t, healthy, &data)
	if data.Total != 2 || len(data.Items) != 2 {
		t.Errorf("列表 total = %d、条数 = %d, want 2、2", data.Total, len(data.Items))
	}

	// 总数是对 tokens 表的 count(*) 读取。
	stop := testsupport.FailReads(t, testsupport.CountOf("tokens"))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, tokencontroller.GetAllTokens, list), i18n.MsgDatabaseError)
	stop()
}

func TestTokenListStopsOnCountFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &tokenstore.Token{})
	assertTokenListStopsOnCountFailure(t)
}
