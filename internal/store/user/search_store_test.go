package userstore_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// missingUserID 是一个不存在的用户主键。
const missingUserID = 1000000

// usernames 按返回顺序取出一批用户的用户名。
func usernames(users []*userstore.User) []string {
	names := make([]string, 0, len(users))
	for _, user := range users {
		names = append(names, user.Username)
	}
	return names
}

// assertFindRootUser FindRootUser 返回主键最小的未软删除的超级管理员：没有超级管理员时返回
// dbstore.ErrNotFound，查询出错时原样返回数据库错误。
func assertFindRootUser(t *testing.T) {
	t.Helper()

	commonUser := testsupport.SeedUser(t, "root-lookup-common", nil)
	_, err := userstore.FindRootUser()
	assert.ErrorIs(t, err, dbstore.ErrNotFound, "没有超级管理员")

	firstRoot := testsupport.SeedUser(t, "root-lookup-first", map[string]any{"role": common.RoleRootUser})
	secondRoot := testsupport.SeedUser(t, "root-lookup-second", map[string]any{"role": common.RoleRootUser})
	root, err := userstore.FindRootUser()
	require.NoError(t, err, "查找超级管理员")
	if assert.NotNil(t, root, "查找超级管理员的结果") {
		assert.Equal(t, firstRoot, root.Id, "返回主键最小的超级管理员")
	}
	assert.NotEqual(t, commonUser, root.Id, "普通用户不是超级管理员")

	require.NoError(t, userstore.SoftDeleteUserById(firstRoot), "软删除主键最小的超级管理员")
	root, err = userstore.FindRootUser()
	require.NoError(t, err, "主键最小的超级管理员已软删除")
	if assert.NotNil(t, root, "查找超级管理员的结果") {
		assert.Equal(t, secondRoot, root.Id, "返回未软删除的主键最小的超级管理员")
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	defer stop()
	root, err = userstore.FindRootUser()
	assert.ErrorIs(t, err, testsupport.FaultError, "查询出错应原样返回数据库错误")
	assert.False(t, errors.Is(err, dbstore.ErrNotFound), "查询出错不得当成未找到")
	assert.Nil(t, root, "查询出错时不返回用户")
}

// assertUserLookupsByIdAndUniqueness 按主键读用户整行时已软删除的用户同样读得到；读状态、判断访问令牌是否被
// 占用只看未软删除的用户；统计邮箱占用数时软删除的用户计入。行不存在时返回 dbstore.ErrNotFound，查询出错时
// 原样返回数据库错误。
func assertUserLookupsByIdAndUniqueness(t *testing.T) {
	t.Helper()

	// 访问令牌列定长 32 个字符，取值补足 32 位。
	const (
		email        = "lookup@example.com"
		activeToken  = "token-lookup-active-000000000000"
		deletedToken = "token-lookup-deleted-00000000000"
		unusedToken  = "token-lookup-unused-000000000000"
		unusedEmail  = "nobody@example.com"
	)
	active := testsupport.SeedUser(t, "lookup-active", map[string]any{
		"status": common.UserStatusEnabled, "email": email, "access_token": activeToken,
	})
	disabled := testsupport.SeedUser(t, "lookup-disabled", map[string]any{"status": common.UserStatusDisabled, "email": email})
	deleted := seedDeletedUser(t, "lookup-deleted", map[string]any{
		"status": common.UserStatusEnabled, "email": email, "access_token": deletedToken,
	})

	t.Run("按主键读用户整行", func(t *testing.T) {
		user, err := userstore.GetUserByIdUnscoped(active)
		require.NoError(t, err, "读出未软删除的用户")
		assert.Equal(t, "lookup-active", user.Username, "读出的用户")
		require.NotNil(t, user.AccessToken, "整行包含访问令牌")
		assert.Equal(t, activeToken, *user.AccessToken, "整行包含访问令牌")

		user, err = userstore.GetUserByIdUnscoped(deleted)
		require.NoError(t, err, "已软删除的用户同样读得到")
		assert.Equal(t, "lookup-deleted", user.Username, "读出的用户")
		assert.True(t, user.DeletedAt.Valid, "读出的用户带有软删除标记")

		_, err = userstore.GetUserByIdUnscoped(missingUserID)
		assert.ErrorIs(t, err, dbstore.ErrNotFound, "用户不存在")

		stop := testsupport.FailReads(t, testsupport.TableOf("users"))
		defer stop()
		_, err = userstore.GetUserByIdUnscoped(active)
		assert.ErrorIs(t, err, testsupport.FaultError, "查询出错应原样返回数据库错误")
		assert.False(t, errors.Is(err, dbstore.ErrNotFound), "查询出错不得当成未找到")
	})

	t.Run("按主键读用户状态", func(t *testing.T) {
		status, err := userstore.GetUserStatusById(active)
		require.NoError(t, err, "读出启用用户的状态")
		assert.Equal(t, common.UserStatusEnabled, status, "启用用户的状态")

		status, err = userstore.GetUserStatusById(disabled)
		require.NoError(t, err, "读出禁用用户的状态")
		assert.Equal(t, common.UserStatusDisabled, status, "禁用用户的状态")

		_, err = userstore.GetUserStatusById(deleted)
		assert.ErrorIs(t, err, dbstore.ErrNotFound, "已软删除的用户")

		_, err = userstore.GetUserStatusById(missingUserID)
		assert.ErrorIs(t, err, dbstore.ErrNotFound, "用户不存在")

		stop := testsupport.FailReads(t, testsupport.TableOf("users"))
		defer stop()
		_, err = userstore.GetUserStatusById(active)
		assert.ErrorIs(t, err, testsupport.FaultError, "查询出错应原样返回数据库错误")
		assert.False(t, errors.Is(err, dbstore.ErrNotFound), "查询出错不得当成未找到")
	})

	t.Run("访问令牌是否被占用", func(t *testing.T) {
		taken, err := userstore.IsAccessTokenTaken(activeToken)
		require.NoError(t, err, "判断未软删除用户占用的访问令牌")
		assert.True(t, taken, "未软删除用户占用的访问令牌")

		taken, err = userstore.IsAccessTokenTaken(deletedToken)
		require.NoError(t, err, "判断已软删除用户占用的访问令牌")
		assert.False(t, taken, "已软删除用户占用的访问令牌")

		taken, err = userstore.IsAccessTokenTaken(unusedToken)
		require.NoError(t, err, "判断没人占用的访问令牌")
		assert.False(t, taken, "没人占用的访问令牌")

		stop := testsupport.FailReads(t, testsupport.TableOf("users"))
		defer stop()
		_, err = userstore.IsAccessTokenTaken(activeToken)
		assert.ErrorIs(t, err, testsupport.FaultError, "查询出错应原样返回数据库错误")
	})

	t.Run("统计邮箱占用数", func(t *testing.T) {
		count, err := userstore.CountUsersByEmailUnscoped(email)
		require.NoError(t, err, "统计被占用的邮箱")
		assert.Equal(t, int64(3), count, "软删除的用户计入")

		count, err = userstore.CountUsersByEmailUnscoped(unusedEmail)
		require.NoError(t, err, "统计没人占用的邮箱")
		assert.Zero(t, count, "没人占用的邮箱")

		stop := testsupport.FailReads(t, testsupport.CountOf("users"))
		defer stop()
		_, err = userstore.CountUsersByEmailUnscoped(email)
		assert.ErrorIs(t, err, testsupport.FaultError, "查询出错应原样返回数据库错误")
	})
}

// assertSearchUsersAdvancedMatchesLiterally 按用户名、显示名搜索是字面子串匹配，关键字里的 % 与 _ 不作通配符；
// 分组按字面等值过滤，状态与角色照常过滤，结果含软删除的用户并按 id 倒序。
func assertSearchUsersAdvancedMatchesLiterally(t *testing.T) {
	t.Helper()

	// 依次写入，按 id 倒序的结果是写入顺序的逆序。
	for _, user := range []struct {
		username    string
		displayName string
		overrides   map[string]any
	}{
		{"a_b", "显示_a", nil},
		{"axb", "显示xa", nil},
		{"100%x", "显示%a", nil},
		{"100yx", "普通", nil},
		{"vip_a", "普通", map[string]any{"group": "vip", "status": common.UserStatusEnabled}},
		{"vip_b", "普通", map[string]any{"group": "vip", "status": common.UserStatusDisabled}},
		{"admin_x", "管理员", map[string]any{"role": common.RoleAdminUser}},
		{"group_percent", "普通", map[string]any{"group": "100%组"}},
		{"group_plain", "普通", map[string]any{"group": "100yx组"}},
	} {
		overrides := map[string]any{"display_name": user.displayName}
		for column, value := range user.overrides {
			overrides[column] = value
		}
		testsupport.SeedUser(t, user.username, overrides)
	}
	seedDeletedUser(t, "deleted_x", nil)

	search := func(t *testing.T, username, displayName, status, role, group string) []string {
		t.Helper()
		users, total, err := userstore.SearchUsersAdvanced(username, displayName, "", "", "", status, role, group, 0, 100)
		require.NoError(t, err, "搜索用户")
		require.Equal(t, int64(len(users)), total, "匹配总数")
		return usernames(users)
	}
	adminRole := strconv.Itoa(common.RoleAdminUser)
	tests := []struct {
		name        string
		username    string
		displayName string
		status      string // 1 未软删除的启用用户，2 未软删除的禁用用户，3 已软删除的用户
		role        string
		group       string
		want        []string
	}{
		{"用户名里的下划线按字面比较", "a_b", "", "", "", "", []string{"a_b"}},
		{"用户名里的百分号按字面比较", "100%x", "", "", "", "", []string{"100%x"}},
		{"百分号不是任意长度的通配符", "0%_", "", "", "", "", []string{}},
		{"关键字里的百分号匹配字面的百分号", "0%x", "", "", "", "", []string{"100%x"}},
		{"关键字里的下划线匹配字面的下划线", "_", "", "", "", "",
			[]string{"deleted_x", "group_plain", "group_percent", "admin_x", "vip_b", "vip_a", "a_b"}},
		{"显示名里的下划线按字面比较", "", "显示_a", "", "", "", []string{"a_b"}},
		{"显示名里的百分号按字面比较", "", "%a", "", "", "", []string{"100%x"}},
		{"按分组过滤", "vip", "", "", "", "vip", []string{"vip_b", "vip_a"}},
		{"分组名里的百分号按字面比较", "", "", "", "", "100%组", []string{"group_percent"}},
		{"分组加启用状态", "vip", "", "1", "", "vip", []string{"vip_a"}},
		{"分组加禁用状态", "vip", "", "2", "", "vip", []string{"vip_b"}},
		{"按角色过滤", "", "", "", adminRole, "", []string{"admin_x"}},
		{"状态筛选已软删除的用户", "", "", "3", "", "", []string{"deleted_x"}},
		{"状态筛选不含已软删除的用户", "x", "", "1", "", "", []string{"admin_x", "100yx", "100%x", "axb"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := search(t, tt.username, tt.displayName, tt.status, tt.role, tt.group); !slices.Equal(got, tt.want) {
				t.Errorf("搜索 %q、%q、状态 %q、角色 %q、分组 %q 的结果 = %q, want %q",
					tt.username, tt.displayName, tt.status, tt.role, tt.group, got, tt.want)
			}
		})
	}
}

// TestFindRootUserReturnsSmallestActiveRoot FindRootUser 返回主键最小的未软删除的超级管理员，没有时返回未找到。
func TestFindRootUserReturnsSmallestActiveRoot(t *testing.T) {
	openUserErrorStore(t)
	assertFindRootUser(t)
}

// TestUserLookupsByIdAndUniqueness 按主键读用户整行与状态、判断访问令牌是否被占用、统计邮箱占用数时，
// 对软删除用户的取舍各不相同；行不存在与查询出错返回不同的错误。
func TestUserLookupsByIdAndUniqueness(t *testing.T) {
	openUserErrorStore(t)
	assertUserLookupsByIdAndUniqueness(t)
}

// TestSearchUsersAdvancedMatchesLiterally 搜索用户时关键字里的 % 与 _ 按字面比较，分组按字面等值过滤。
func TestSearchUsersAdvancedMatchesLiterally(t *testing.T) {
	openUserErrorStore(t)
	assertSearchUsersAdvancedMatchesLiterally(t)
}
