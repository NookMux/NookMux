package userstore_test

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// storedUserSetting 读回用户 userID 的设置。
func storedUserSetting(t *testing.T, userID int) shared.UserSetting {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	require.True(t, found, "用户 %d 应仍是未软删除的用户", userID)
	var setting shared.UserSetting
	require.NoError(t, jsonx.Unmarshal([]byte(user.Setting), &setting), "解析用户 %d 的设置", userID)
	return setting
}

// TestUserSettingUpdateAndSoftDeleteOnlyWriteToDatabase 存储层的设置更新与软删除只写库：Redis 不可用时
// 照常写入成功，缓存留给调用方在写入成功之后失效。设置更新遇到不存在的用户时返回未找到。
func TestUserSettingUpdateAndSoftDeleteOnlyWriteToDatabase(t *testing.T) {
	openUserErrorStore(t)

	userID := testsupport.SeedUser(t, "write-without-cache", nil)
	stop := testsupport.FailUserCacheInvalidation(t)
	defer stop()

	want := shared.UserSetting{NotifyType: shared.NotifyTypeEmail, QuotaWarningThreshold: 10}
	if err := userstore.UpdateUserSetting(userID, want); err != nil {
		t.Fatalf("Redis 不可用时 UpdateUserSetting 的错误 = %v, want nil（只写库，不触碰缓存）", err)
	}
	assert.Equal(t, want, storedUserSetting(t, userID), "设置已写入数据库")

	if err := userstore.SoftDeleteUserByIdTx(dbstore.DB, userID); err != nil {
		t.Fatalf("Redis 不可用时 SoftDeleteUserByIdTx 的错误 = %v, want nil（只写库，不触碰缓存）", err)
	}
	if count := testsupport.CountUsers(t, "id", userID); count != 0 {
		t.Errorf("软删除之后未注销的用户 %d 仍有 %d 行, want 0 行", userID, count)
	}

	const missingID = 1000000
	if count := testsupport.CountUsers(t, "id", missingID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingID)
	}
	if err := userstore.UpdateUserSetting(missingID, want); !errors.Is(err, dbstore.ErrNotFound) {
		t.Errorf("用户不存在时 UpdateUserSetting 的错误 = %v, want 未找到", err)
	}
}

// TestUserQuotaAdjustmentOnlyWritesToDatabase 存储层的余额增减只写库：Redis 不可用时照常写入成功，缓存留给调用方在
// 写入成功之后维护。两笔增减可以放进调用方的事务，事务回滚时都不落库；扣减遇到余额不足时不落库并返回余额不足。
func TestUserQuotaAdjustmentOnlyWritesToDatabase(t *testing.T) {
	openUserErrorStore(t)
	stop := testsupport.FailUserCacheInvalidation(t)
	defer stop()

	userID := testsupport.SeedUser(t, "quota-without-cache", map[string]any{"quota": 100})

	if err := userstore.IncreaseUserQuotaTx(dbstore.DB, userID, 30); err != nil {
		t.Fatalf("Redis 不可用时 IncreaseUserQuotaTx 的错误 = %v, want nil（只写库，不触碰缓存）", err)
	}
	if err := userstore.DecreaseUserQuotaTx(dbstore.DB, userID, 45); err != nil {
		t.Fatalf("Redis 不可用时 DecreaseUserQuotaTx 的错误 = %v, want nil（只写库，不触碰缓存）", err)
	}
	if err := userstore.DecreaseUserQuotaTx(dbstore.DB, userID, 86); !errors.Is(err, userstore.ErrUserQuotaNotEnough) {
		t.Errorf("余额不足时 DecreaseUserQuotaTx 的错误 = %v, want 余额不足", err)
	}

	abort := errors.New("abort the transaction")
	err := dbstore.DB.Transaction(func(tx *gorm.DB) error {
		if err := userstore.IncreaseUserQuotaTx(tx, userID, 100); err != nil {
			return err
		}
		if err := userstore.DecreaseUserQuotaTx(tx, userID, 100); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("事务回滚时的错误 = %v, want 中止事务的错误", err)
	}

	if user, found := testsupport.LoadUser(t, userID); !found || user.Quota != 85 {
		t.Errorf("余额增减之后用户的额度 = %d（用户存在 %v）, want 85", user.Quota, found)
	}
}
