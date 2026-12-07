package redemptionstore_test

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	redemptionstore "github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// seedNamedRedemptions 逐条以 map 行写入一批兑换码，名称依次为 names，密钥是 32 位的序号、从 firstSeq 起
// 依次递增，因此按 id 倒序的结果是 names 的逆序。
func seedNamedRedemptions(t *testing.T, firstSeq int, names ...string) {
	t.Helper()

	rows := make([]map[string]any, 0, len(names))
	for i, name := range names {
		rows = append(rows, map[string]any{
			"user_id":      1,
			"key":          fmt.Sprintf("%032d", firstSeq+i),
			"status":       common.RedemptionCodeStatusEnabled,
			"name":         name,
			"quota":        100,
			"created_time": 1_700_000_000,
			"expired_time": 0,
		})
	}
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, rows)
}

// searchRedemptionNames 按关键词 keyword 搜索兑换码，返回结果的名称（id 倒序）。
func searchRedemptionNames(t *testing.T, keyword string) []string {
	t.Helper()

	redemptions, total, err := redemptionstore.SearchRedemptions(keyword, 0, 100)
	require.NoError(t, err, "按关键词 %q 搜索兑换码", keyword)
	require.Equal(t, int64(len(redemptions)), total, "匹配总数")
	names := make([]string, 0, len(redemptions))
	for _, redemption := range redemptions {
		names = append(names, redemption.Name)
	}
	return names
}

// assertSearchRedemptionsMatchesPrefixLiterally 按关键词搜索兑换码是名称的字面前缀匹配，关键词里的 % 与 _ 不作
// 通配符；关键词是整数时另外按 id 精确匹配。
func assertSearchRedemptionsMatchesPrefixLiterally(t *testing.T) {
	t.Helper()

	seedNamedRedemptions(t, 1, "新年兑换", "新年_兑换", "新年%兑换", "旧年兑换", "1周年兑换")
	tests := []struct {
		name    string
		keyword string
		want    []string
	}{
		{"按名称前缀匹配", "新年", []string{"新年%兑换", "新年_兑换", "新年兑换"}},
		{"前缀里的下划线按字面比较", "新年_", []string{"新年_兑换"}},
		{"前缀里的百分号按字面比较", "新年%", []string{"新年%兑换"}},
		{"百分号不是任意长度的通配符", "%", []string{}},
		{"下划线不是单个字符的通配符", "_", []string{}},
		{"关键词是整数时按 id 精确或名称前缀匹配", "1", []string{"1周年兑换", "新年兑换"}},
		{"没有匹配的兑换码", "不存在的名称", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := searchRedemptionNames(t, tt.keyword); !slices.Equal(got, tt.want) {
				t.Errorf("按关键词 %q 搜索的结果 = %q, want %q", tt.keyword, got, tt.want)
			}
		})
	}
}

// redemptionBatch 返回 count 张待创建的兑换码，名称是 name，密钥是 32 位的序号、从 firstSeq 起依次递增。
func redemptionBatch(firstSeq int, name string, count int) []*redemptionstore.Redemption {
	batch := make([]*redemptionstore.Redemption, 0, count)
	for i := 0; i < count; i++ {
		batch = append(batch, &redemptionstore.Redemption{
			UserId:      1,
			Key:         fmt.Sprintf("%032d", firstSeq+i),
			Status:      common.RedemptionCodeStatusEnabled,
			Name:        name,
			Quota:       100,
			CreatedTime: 1_700_000_000,
			ExpiredTime: 0,
		})
	}
	return batch
}

// redemptionKeys 取出一批兑换码的密钥，顺序不变。
func redemptionKeys(redemptions []*redemptionstore.Redemption) []string {
	keys := make([]string, 0, len(redemptions))
	for _, redemption := range redemptions {
		keys = append(keys, redemption.Key)
	}
	return keys
}

// storedRedemptionNames 返回全部未软删除兑换码的名称，按 id 升序。
func storedRedemptionNames(t *testing.T) []string {
	t.Helper()

	var names []string
	require.NoError(t, dbstore.DB.Model(&redemptionstore.Redemption{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Pluck("name", &names).Error, "读回全部兑换码的名称")
	return names
}

// assertCreateRedemptionsWritesWholeBatch 一次创建一批兑换码：整批写入后返回它们的密钥，顺序与传入的一致；
// 其中一张写不进库时整批回滚，库里不多出任何兑换码。failSecondCreate 让 redemptions 表上的第二条 INSERT 语句
// 失败，assertFailure 断言这时返回的错误。
func assertCreateRedemptionsWritesWholeBatch(t *testing.T, failSecondCreate func(t *testing.T) (stop func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	first := redemptionBatch(1, "第一批", 3)
	keys, err := redemptionstore.CreateRedemptions(first)
	require.NoError(t, err, "创建第一批兑换码")
	assert.Equal(t, redemptionKeys(first), keys, "返回的密钥与传入的顺序一致")
	assert.Equal(t, []string{"第一批", "第一批", "第一批"}, storedRedemptionNames(t), "第一批兑换码已全部写入")

	second := redemptionBatch(4, "第二批", 3)
	stop := failSecondCreate(t)
	defer stop()

	keys, err = redemptionstore.CreateRedemptions(second)
	assert.Nil(t, keys, "创建失败时不返回密钥")
	assertFailure(t, err)
	assert.Equal(t, []string{"第一批", "第一批", "第一批"}, storedRedemptionNames(t), "回滚后第二批一张也没有写入")

	keys, err = redemptionstore.CreateRedemptions(nil)
	require.NoError(t, err, "创建空的一批兑换码")
	assert.Empty(t, keys, "空的一批没有密钥")
}

// failSecondRedemptionCreate 让 redemptions 表上的第二条 INSERT 语句以注入的错误失败。
func failSecondRedemptionCreate(t *testing.T) (stop func()) {
	t.Helper()

	var creates atomic.Int64
	return testsupport.FailCreates(t, func(tx *gorm.DB) bool {
		return tx.Statement.Table == "redemptions" && creates.Add(1) == 2
	})
}

// TestSearchRedemptionsMatchesPrefixLiterally 按关键词搜索兑换码是名称的字面前缀匹配，% 与 _ 不作通配符。
func TestSearchRedemptionsMatchesPrefixLiterally(t *testing.T) {
	openRedemptionErrorStore(t)
	assertSearchRedemptionsMatchesPrefixLiterally(t)
}

// TestCreateRedemptionsWritesWholeBatch 一次创建一批兑换码，其中一张写不进库时整批回滚。
func TestCreateRedemptionsWritesWholeBatch(t *testing.T) {
	openRedemptionErrorStore(t)
	assertCreateRedemptionsWritesWholeBatch(t, failSecondRedemptionCreate, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "创建失败应带着注入的数据库错误")
	})
}
