package userstore_test

import (
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// loadStoredUser 读回未软删除的用户 userID，用户不存在时判测试失败。
func loadStoredUser(t *testing.T, userID int) userstore.User {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	require.True(t, found, "用户 %d 应仍是未软删除的用户", userID)
	return user
}

// assertUserEditUpdateAndSoftDelete 管理员修改资料、用户修改自己的资料、按本对象写入用户行、软删除用户各自写入
// 对应的列；带口令的修改同时递增凭证版本号，凭证版本号写不进库时整体回滚。
func assertUserEditUpdateAndSoftDelete(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "editable", map[string]any{"quota": 100})
	stored := loadStoredUser(t, userID)

	t.Run("管理员修改资料", func(t *testing.T) {
		edited := stored
		edited.Username, edited.DisplayName, edited.Group, edited.Quota, edited.Remark = "edited", "改名", "vip", 250, "备注"
		require.NoError(t, (&edited).Edit(false), "修改资料")

		saved := loadStoredUser(t, userID)
		assert.Equal(t, "edited", saved.Username, "用户名")
		assert.Equal(t, "改名", saved.DisplayName, "显示名")
		assert.Equal(t, "vip", saved.Group, "分组")
		assert.Equal(t, 250, saved.Quota, "额度")
		assert.Equal(t, "备注", saved.Remark, "备注")
		assert.Equal(t, stored.Password, saved.Password, "不带口令的修改不写口令")
		assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "不带口令的修改不递增凭证版本号")
	})

	t.Run("管理员重置口令", func(t *testing.T) {
		before := loadStoredUser(t, userID)
		reset := before
		reset.Password = "reset-password"
		require.NoError(t, (&reset).Edit(true), "重置口令")

		saved := loadStoredUser(t, userID)
		assert.NotEqual(t, before.Password, saved.Password, "口令已换成新口令的哈希")
		assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "重置口令后既有会话失效")
	})

	t.Run("用户修改自己的资料", func(t *testing.T) {
		self := loadStoredUser(t, userID)
		self.DisplayName = "自己改的显示名"
		require.NoError(t, (&self).UpdateSelf(false), "修改自己的资料")
		assert.Equal(t, "自己改的显示名", loadStoredUser(t, userID).DisplayName, "显示名")
		assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "不带口令的修改不递增凭证版本号")

		before := loadStoredUser(t, userID)
		self = before
		self.Password = "self-password"
		require.NoError(t, (&self).UpdateSelf(true), "修改自己的口令")
		saved := loadStoredUser(t, userID)
		assert.NotEqual(t, before.Password, saved.Password, "口令已换成新口令的哈希")
		assert.Equal(t, 3, testsupport.LoadAuthVersion(t, userID), "改密后既有会话失效")
	})

	t.Run("凭证版本号写不进库时修改整体回滚", func(t *testing.T) {
		before := loadStoredUser(t, userID)
		self := before
		self.DisplayName, self.Password = "不会被保存的显示名", "unsaved-password"
		stop := testsupport.FailAuthVersionBump(t)
		err := (&self).UpdateSelf(true)
		stop()

		assert.ErrorIs(t, err, testsupport.FaultError, "凭证版本号写不进库")
		saved := loadStoredUser(t, userID)
		assert.Equal(t, "自己改的显示名", saved.DisplayName, "回滚后显示名不变")
		assert.Equal(t, before.Password, saved.Password, "回滚后口令不变")
		assert.Equal(t, 3, testsupport.LoadAuthVersion(t, userID), "回滚后凭证版本号不变")
	})

	t.Run("按本对象写入用户行", func(t *testing.T) {
		before := loadStoredUser(t, userID)
		snapshot := before
		snapshot.DisplayName = "整行写入的显示名"
		require.NoError(t, (&snapshot).Update(), "写入用户行")

		saved := loadStoredUser(t, userID)
		assert.Equal(t, "整行写入的显示名", saved.DisplayName, "显示名")
		assert.Equal(t, before.Password, saved.Password, "口令")
		assert.Equal(t, 3, testsupport.LoadAuthVersion(t, userID), "凭证版本号不随本对象写入")

		missing := userstore.User{Id: missingUserID}
		assert.ErrorIs(t, (&missing).Update(), dbstore.ErrNotFound, "用户不存在")
	})

	t.Run("软删除用户", func(t *testing.T) {
		require.NoError(t, userstore.SoftDeleteUserById(userID), "软删除用户")

		_, found := testsupport.LoadUser(t, userID)
		assert.False(t, found, "软删除后不再是未软删除的用户")
		deleted, err := userstore.GetUserByIdUnscoped(userID)
		require.NoError(t, err, "已软删除的用户仍能按主键读出")
		assert.True(t, deleted.DeletedAt.Valid, "用户行带有软删除标记")
		assert.Equal(t, 3, deleted.AuthVersion, "软删除本身不递增凭证版本号")
	})

	t.Run("删除用户并让既有会话失效", func(t *testing.T) {
		other := testsupport.SeedUser(t, "deletable", nil)

		stop := testsupport.FailAuthVersionBump(t)
		err := userstore.SoftDeleteUserByIdAndBumpAuthVersion(other)
		stop()
		assert.ErrorIs(t, err, testsupport.FaultError, "凭证版本号写不进库")
		assert.Equal(t, 1, testsupport.LoadAuthVersion(t, other), "回滚后凭证版本号不变")

		require.NoError(t, userstore.SoftDeleteUserByIdAndBumpAuthVersion(other), "删除用户")
		_, found := testsupport.LoadUser(t, other)
		assert.False(t, found, "删除后不再是未软删除的用户")
		deleted, err := userstore.GetUserByIdUnscoped(other)
		require.NoError(t, err, "已软删除的用户仍能按主键读出")
		assert.True(t, deleted.DeletedAt.Valid, "用户行带有软删除标记")
		assert.Equal(t, 2, deleted.AuthVersion, "删除后既有会话失效")
	})
}

// assertUserQuotaAdjustments 调整用户余额的三个入口只写额度列：加、减与直接设置，余额不足时不落库并返回
// ErrUserQuotaNotEnough，写不进库时原样返回数据库错误。
func assertUserQuotaAdjustments(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "quota-managed", map[string]any{"quota": 100})
	quota := func() int {
		t.Helper()
		return loadStoredUser(t, userID).Quota
	}

	require.NoError(t, userstore.AddUserQuota(userID, 50), "增加余额")
	assert.Equal(t, 150, quota(), "增加后的余额")

	require.NoError(t, userstore.SubtractUserQuota(userID, 60), "扣减余额")
	assert.Equal(t, 90, quota(), "扣减后的余额")

	err := userstore.SubtractUserQuota(userID, 91)
	assert.ErrorIs(t, err, userstore.ErrUserQuotaNotEnough, "余额不足")
	assert.Equal(t, 90, quota(), "余额不足时不落库")

	require.NoError(t, userstore.OverrideUserQuota(userID, 7), "直接设置余额")
	assert.Equal(t, 7, quota(), "设置后的余额")

	stop := testsupport.FailUpdates(t, testsupport.TableOf("users"))
	defer stop()
	assert.ErrorIs(t, userstore.AddUserQuota(userID, 1), testsupport.FaultError, "增加余额写不进库")
	assert.ErrorIs(t, userstore.SubtractUserQuota(userID, 1), testsupport.FaultError, "扣减余额写不进库")
	assert.ErrorIs(t, userstore.OverrideUserQuota(userID, 1), testsupport.FaultError, "设置余额写不进库")
	assert.Equal(t, 7, quota(), "写不进库时余额不变")
}

// assertOAuthBindingWrites 绑定第三方账号只写两个绑定列，不带入用户的其它列；建号、绑定与注册赠送在同一个
// 事务里完成，注册赠送发放失败时整体回滚。
func assertOAuthBindingWrites(t *testing.T) {
	t.Helper()

	previousNewUser, previousInvitee, previousInviter := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = 100, 20, 30
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter = previousNewUser, previousInvitee, previousInviter
	})
	inviterID := testsupport.SeedUser(t, "oauth-inviter", nil)

	t.Run("绑定第三方账号只写两个绑定列", func(t *testing.T) {
		targetID := testsupport.SeedUser(t, "oauth-bind-target", map[string]any{"quota": 50})
		// 读出快照之后，另一路把余额加了 30：绑定不得把快照里的余额写回去。
		snapshot := loadStoredUser(t, targetID)
		require.Equal(t, 50, snapshot.Quota, "快照里的余额")
		require.NoError(t, userstore.AddUserQuota(targetID, 30), "另一路调整余额")

		require.NoError(t, userstore.BindOAuthIDs(targetID, "gh-1", "ld-1"), "绑定第三方账号")

		saved := loadStoredUser(t, targetID)
		assert.Equal(t, "gh-1", saved.GitHubId, "GitHub 账号")
		assert.Equal(t, "ld-1", saved.LinuxDOId, "Linux.do 账号")
		assert.Equal(t, 80, saved.Quota, "另一路调整后的余额")

		stop := testsupport.FailUpdates(t, testsupport.TableOf("users"))
		defer stop()
		assert.ErrorIs(t, userstore.BindOAuthIDs(targetID, "gh-2", ""), testsupport.FaultError, "绑定写不进库")
		assert.Equal(t, "gh-1", loadStoredUser(t, targetID).GitHubId, "写不进库时绑定不变")
	})

	// newcomer 返回一个待建号的新用户，用户名由 username 给出。
	newcomer := func(username string) *userstore.User {
		return &userstore.User{
			Username: username, DisplayName: "新人", Role: common.RoleCommonUser,
			Status: common.UserStatusEnabled, Group: "default",
		}
	}

	t.Run("建号、绑定与注册赠送在同一个事务里完成", func(t *testing.T) {
		user := newcomer("oauth-newcomer")
		_, err := user.InsertWithOAuthBinding("gh-new", "ld-new", inviterID)
		require.NoError(t, err, "建号并绑定第三方账号")
		require.NotZero(t, user.Id, "建号后回填主键")

		saved := loadStoredUser(t, user.Id)
		assert.Equal(t, "gh-new", saved.GitHubId, "GitHub 账号")
		assert.Equal(t, "ld-new", saved.LinuxDOId, "Linux.do 账号")
		// 余额是新用户注册赠送与邀请码赠送之和。
		assert.Equal(t, 120, saved.Quota, "新用户的余额")
		inviter := loadStoredUser(t, inviterID)
		assert.Equal(t, 1, inviter.AffCount, "邀请人的邀请次数")
		assert.Equal(t, 30, inviter.AffQuota, "邀请人的邀请奖励")
	})

	t.Run("注册赠送发放失败时建号整体回滚", func(t *testing.T) {
		// 建号事务里对用户表的更新依次是：写入两个绑定列、邀请码赠送、邀请奖励。让第二笔（邀请码赠送）失败。
		var updates atomic.Int64
		stop := testsupport.FailUpdates(t, func(tx *gorm.DB) bool {
			return tx.Statement.Table == "users" && updates.Add(1) == 2
		})
		defer stop()

		user := newcomer("oauth-unsaved")
		_, err := user.InsertWithOAuthBinding("gh-unsaved", "ld-unsaved", inviterID)
		assert.ErrorIs(t, err, testsupport.FaultError, "邀请码赠送写不进库")

		var newcomers int64
		require.NoError(t, dbstore.DB.Unscoped().Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: user.Username}).Count(&newcomers).Error,
			"统计回滚后的建号")
		assert.Zero(t, newcomers, "回滚后没有新用户")
		inviter := loadStoredUser(t, inviterID)
		assert.Equal(t, 1, inviter.AffCount, "回滚后邀请人的邀请次数不变")
		assert.Equal(t, 30, inviter.AffQuota, "回滚后邀请人的邀请奖励不变")
	})
}

// TestUserEditUpdateAndSoftDelete 管理员修改资料、用户修改自己的资料、按本对象写入用户行与软删除用户各自写入
// 对应的列，凭证版本号写不进库时整体回滚。
func TestUserEditUpdateAndSoftDelete(t *testing.T) {
	openUserErrorStore(t)
	assertUserEditUpdateAndSoftDelete(t)
}

// TestUserQuotaAdjustments 调整用户余额的三个入口只写额度列，余额不足与写不进库时各返回对应的错误。
func TestUserQuotaAdjustments(t *testing.T) {
	openUserErrorStore(t)
	assertUserQuotaAdjustments(t)
}

// TestOAuthBindingWrites 绑定第三方账号只写两个绑定列；建号、绑定与注册赠送在同一个事务里完成。
func TestOAuthBindingWrites(t *testing.T) {
	openUserErrorStore(t)
	assertOAuthBindingWrites(t)
}
