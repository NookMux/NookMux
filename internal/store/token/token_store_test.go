package tokenstore_test

import (
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// tokenDeleteRows 按执行顺序记录 tokens 表上每条 DELETE 语句影响的行数。
type tokenDeleteRows struct {
	rows []int64
}

// take 返回到目前为止记录到的各行数，并清空记录。
func (r *tokenDeleteRows) take() []int64 {
	rows := r.rows
	r.rows = nil
	return rows
}

// recordTokenDeleteRows 在主库句柄上记录 tokens 表上每条 DELETE 语句影响的行数。
func recordTokenDeleteRows(t *testing.T) *tokenDeleteRows {
	t.Helper()

	recorded := &tokenDeleteRows{}
	const callback = "token_store_test:record_delete_rows"
	record := func(tx *gorm.DB) {
		if tx.Error == nil && tx.Statement.Table == "tokens" {
			recorded.rows = append(recorded.rows, tx.RowsAffected)
		}
	}
	require.NoError(t, dbstore.DB.Callback().Delete().After("gorm:delete").Register(callback, record), "注册 DELETE 语句记录回调")
	t.Cleanup(func() {
		_ = dbstore.DB.Callback().Delete().Remove(callback)
	})
	return recorded
}

// seedOwnedTokens 在同一个事务里为用户 userID 写入 count 枚令牌，密钥以 keyPrefix 开头，返回它们的主键
// （按写入顺序）。
func seedOwnedTokens(t *testing.T, userID int, keyPrefix string, count int) []int {
	t.Helper()

	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for i := 0; i < count; i++ {
			row := map[string]any{
				"user_id": userID,
				"key":     keyPrefix + strconv.Itoa(i),
				"name":    "批量删除",
				"status":  common.TokenStatusEnabled,
				"group":   "default",
			}
			if err := tx.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
				return fmt.Errorf("写入第 %d 枚令牌: %w", i+1, err)
			}
		}
		return nil
	})
	require.NoError(t, err, "写入用户的令牌")
	var ids []int
	require.NoError(t, dbstore.DB.Model(&tokenstore.Token{}).Where("user_id = ?", userID).Order("id").Pluck("id", &ids).Error,
		"读回用户的令牌主键")
	require.Len(t, ids, count, "用户的令牌数")
	return ids
}

// ownerTokenCount 统计用户 userID 未软删除的令牌数。
func ownerTokenCount(t *testing.T, userID int) int64 {
	t.Helper()

	var count int64
	require.NoError(t, dbstore.DB.Model(&tokenstore.Token{}).Where("user_id = ?", userID).Count(&count).Error, "统计用户的令牌数")
	return count
}

// assertBatchDeleteTokensSplitsLongIdLists 批量删除令牌时主键列表超过单条语句的上限就分段：每一段各删除一次、
// 全部在同一个事务里，返回删除的总数；其中一段删除失败时整体回滚，令牌都还在。
// failSecondDelete 让 tokens 表上的第二条 DELETE 语句失败，assertFailure 断言这时返回的错误。
func assertBatchDeleteTokensSplitsLongIdLists(t *testing.T, failSecondDelete func(t *testing.T) (stop func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	seedSearchUser(t, "批量删除-属主")
	seedSearchUser(t, "批量删除-他人")
	var ownerIDs, otherIDs []int
	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where("username = ?", "批量删除-属主").Pluck("id", &ownerIDs).Error, "读回属主的主键")
	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where("username = ?", "批量删除-他人").Pluck("id", &otherIDs).Error, "读回他人的主键")
	require.Len(t, ownerIDs, 1, "属主的主键")
	require.Len(t, otherIDs, 1, "他人的主键")
	owner, other := ownerIDs[0], otherIDs[0]

	// 比单条语句的上限多一枚：主键列表分成上限枚与一枚的两段。
	const count = dbstore.MaxInListItems + 1
	ids := seedOwnedTokens(t, owner, "sk-split-", count)
	seedOwnedTokens(t, other, "sk-split-other-", 1)

	t.Run("按主键列表的上限分段", func(t *testing.T) {
		rows := recordTokenDeleteRows(t)

		deleted, err := tokenstore.BatchDeleteTokens(ids, owner)
		require.NoError(t, err, "批量删除令牌")
		assert.Equal(t, count, deleted, "删除的令牌数")
		assert.Equal(t, []int64{int64(dbstore.MaxInListItems), 1}, rows.take(), "每条 DELETE 语句影响的行数")
		assert.Zero(t, ownerTokenCount(t, owner), "属主的令牌已全部删除")
		assert.Equal(t, int64(1), ownerTokenCount(t, other), "他人名下、主键不在列表里的令牌不受影响")
	})

	t.Run("其中一段删除失败时整体回滚", func(t *testing.T) {
		ids := seedOwnedTokens(t, owner, "sk-rollback-", count)

		stop := failSecondDelete(t)
		defer stop()

		deleted, err := tokenstore.BatchDeleteTokens(ids, owner)
		assert.Zero(t, deleted, "删除失败时不返回删除的令牌数")
		assertFailure(t, err)
		assert.Equal(t, int64(count), ownerTokenCount(t, owner), "回滚后令牌都还在")
	})

	t.Run("主键列表为空", func(t *testing.T) {
		_, err := tokenstore.BatchDeleteTokens(nil, owner)
		assert.Error(t, err, "主键列表为空")
		assert.Equal(t, int64(count), ownerTokenCount(t, owner), "没有删除任何令牌")
	})
}

// failSecondTokenDelete 让 tokens 表上的第二条 DELETE 语句以注入的错误失败。
func failSecondTokenDelete(t *testing.T) (stop func()) {
	t.Helper()

	var deletes atomic.Int64
	return testsupport.FailDeletes(t, func(tx *gorm.DB) bool {
		return tx.Statement.Table == "tokens" && deletes.Add(1) == 2
	})
}

// assertTokenUpdateWritesZeroValues Token.Update 把可编辑列的零值一并写入；主键、归属、密钥、已用额度与软删除
// 标记不在写入范围内，按本对象改过的这些列不落库。
func assertTokenUpdateWritesZeroValues(t *testing.T) {
	t.Helper()

	const (
		key         = "sk-update-zero-values"
		originalKey = key
	)
	require.NoError(t, dbstore.DB.Model(&tokenstore.Token{}).Create(map[string]any{
		"key": key, "user_id": 1, "name": "有名字", "status": common.TokenStatusEnabled, "remain_quota": 500, "used_quota": 42,
		"group": "vip", "expired_time": -1,
	}).Error, "写入令牌")

	var token tokenstore.Token
	require.NoError(t, dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).First(&token).Error, "读回令牌")
	require.Equal(t, "有名字", token.Name, "读回的令牌名称")
	token.Name, token.RemainQuota, token.Group = "", 0, ""
	token.UsedQuota, token.Key = 999, "sk-not-written"

	require.NoError(t, token.Update(), "更新令牌")

	var saved tokenstore.Token
	require.NoError(t, dbstore.DB.Where("id = ?", token.Id).First(&saved).Error, "读回更新后的令牌")
	assert.Empty(t, saved.Name, "零值一并写入：名称")
	assert.Zero(t, saved.RemainQuota, "零值一并写入：剩余额度")
	assert.Empty(t, saved.Group, "零值一并写入：分组")
	assert.Equal(t, 42, saved.UsedQuota, "已用额度不在写入范围内")
	assert.Equal(t, originalKey, saved.Key, "密钥不在写入范围内")
}

// TestBatchDeleteTokensSplitsLongIdLists 批量删除令牌时主键列表超过单条语句的上限就分段，全部在同一个事务里。
func TestBatchDeleteTokensSplitsLongIdLists(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &tokenstore.Token{})
	assertBatchDeleteTokensSplitsLongIdLists(t, failSecondTokenDelete, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "删除失败应带着注入的数据库错误")
	})
}

// TestTokenUpdateWritesZeroValues Token.Update 把可编辑列的零值一并写入。
func TestTokenUpdateWritesZeroValues(t *testing.T) {
	testsupport.OpenTestDB(t, &tokenstore.Token{})
	assertTokenUpdateWritesZeroValues(t)
}
