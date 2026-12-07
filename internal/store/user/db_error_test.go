package userstore_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// openUserErrorStore 用 SQLite 准备本文件断言用到的表。
func openUserErrorStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t)
}

// seedDeletedUser 以 map 行写入一个已软删除的用户，overrides 覆盖同名列，返回主键。
func seedDeletedUser(t *testing.T, username string, overrides map[string]any) int {
	t.Helper()

	row := map[string]any{
		"username":     username,
		"password":     "placeholder-password",
		"display_name": username,
		"role":         common.RoleCommonUser,
		"status":       common.UserStatusEnabled,
		"quota":        0,
		"group":        "default",
		"aff_code":     "aff-" + username,
		"created_at":   common.GetTimestamp(),
		"deleted_at":   time.Now().Add(-time.Minute),
	}
	for column, value := range overrides {
		row[column] = value
	}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入已软删除的用户 %s 失败: %v", username, err)
	}
	var ids []int
	if err := dbstore.DB.Unscoped().Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回用户 %s 的主键失败: %v", username, err)
	}
	if len(ids) != 1 {
		t.Fatalf("用户 %s 的主键 = %v, want 恰好一个", username, ids)
	}
	return ids[0]
}

// assertUserFillReportsQueryFailure 按主键、邮箱、GitHub 账号、Linux.do 账号加载用户：读取
// 正常时载入对应行；查询出错时返回错误，传入的快照原样不动；行不存在时返回未找到。
func assertUserFillReportsQueryFailure(t *testing.T) {
	t.Helper()

	const (
		email     = "fill-owner@example.com"
		githubID  = "fill-github-583231"
		linuxDOID = "fill-linuxdo-7"
	)
	id := testsupport.SeedUser(t, "fill-owner", map[string]any{"email": email, "github_id": githubID, "linux_do_id": linuxDOID})
	const missingID = 1000000
	if count := testsupport.CountUsers(t, "id", missingID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingID)
	}

	fills := []struct {
		name    string
		fill    func(user *userstore.User) error
		exists  *userstore.User
		missing *userstore.User
	}{
		{"FillUserById", (*userstore.User).FillUserById, &userstore.User{Id: id}, &userstore.User{Id: missingID}},
		{"FillUserByEmail", (*userstore.User).FillUserByEmail, &userstore.User{Email: email}, &userstore.User{Email: "fill-missing@example.com"}},
		{"FillUserByGitHubId", (*userstore.User).FillUserByGitHubId, &userstore.User{GitHubId: githubID}, &userstore.User{GitHubId: "fill-missing-github"}},
		{"FillUserByLinuxDOId", (*userstore.User).FillUserByLinuxDOId, &userstore.User{LinuxDOId: linuxDOID}, &userstore.User{LinuxDOId: "fill-missing-linuxdo"}},
	}
	for _, tc := range fills {
		t.Run(tc.name, func(t *testing.T) {
			// load 以 seed 的副本执行加载，返回加载之后的快照。
			load := func(seed *userstore.User) (userstore.User, error) {
				user := *seed
				err := tc.fill(&user)
				return user, err
			}

			loaded, err := load(tc.exists)
			if err != nil || loaded.Id != id {
				t.Fatalf("读取正常时未载入用户：id = %d, err = %v, want id = %d, err = nil", loaded.Id, err, id)
			}

			stop := testsupport.FailReads(t, testsupport.TableOf("users"))
			failed, err := load(tc.exists)
			stop()
			if !errors.Is(err, testsupport.FaultError) {
				t.Errorf("查询出错时错误 = %v, want 注入的数据库错误", err)
			}
			if !reflect.DeepEqual(failed, *tc.exists) {
				t.Errorf("查询出错时传入的快照被改动：%+v, want 原样 %+v", failed, *tc.exists)
			}

			if _, err = load(tc.missing); !errors.Is(err, dbstore.ErrNotFound) {
				t.Errorf("用户不存在时错误 = %v, want 未找到", err)
			}
		})
	}
}

// assertUserIdentityTakenReportsQueryFailure 邮箱、GitHub 账号、Linux.do 账号与用户名的占用
// 查询：被未软删除或已软删除的用户占用时为 true，未占用时为 false，查询出错时返回错误。
func assertUserIdentityTakenReportsQueryFailure(t *testing.T) {
	t.Helper()

	const (
		email     = "taken-owner@example.com"
		githubID  = "taken-github-1"
		linuxDOID = "taken-linuxdo-1"
		username  = "taken-owner"
	)
	testsupport.SeedUser(t, username, map[string]any{"email": email, "github_id": githubID, "linux_do_id": linuxDOID})
	seedDeletedUser(t, "taken-deleted", map[string]any{
		"email":       "taken-deleted@example.com",
		"github_id":   "taken-deleted-github",
		"linux_do_id": "taken-deleted-linuxdo",
	})

	taken := []struct {
		name    string
		call    func(value string) (bool, error)
		owned   string
		deleted string
		free    string
	}{
		{"IsEmailAlreadyTaken", userstore.IsEmailAlreadyTaken, email, "taken-deleted@example.com", "taken-free@example.com"},
		{"IsGitHubIdAlreadyTaken", userstore.IsGitHubIdAlreadyTaken, githubID, "taken-deleted-github", "taken-free-github"},
		{"IsLinuxDOIdAlreadyTaken", userstore.IsLinuxDOIdAlreadyTaken, linuxDOID, "taken-deleted-linuxdo", "taken-free-linuxdo"},
		{"IsUsernameTakenUnscoped", userstore.IsUsernameTakenUnscoped, username, "taken-deleted", "taken-free"},
	}
	for _, tc := range taken {
		t.Run(tc.name, func(t *testing.T) {
			for value, want := range map[string]bool{tc.owned: true, tc.deleted: true, tc.free: false} {
				if got, err := tc.call(value); err != nil || got != want {
					t.Errorf("%s(%q) = %v, %v, want %v, nil", tc.name, value, got, err, want)
				}
			}

			stop := testsupport.FailReads(t, testsupport.TableOf("users"))
			got, err := tc.call(tc.free)
			stop()
			if got || !errors.Is(err, testsupport.FaultError) {
				t.Errorf("查询出错时 %s = %v, %v, want false 与注入的数据库错误", tc.name, got, err)
			}
		})
	}
}

// assertUserUpdateStopsOnLoadFailure UpdateTx 与 EditTx 写入前先读出当前行：读取失败时返回
// 错误、不发出更新，库里的行保持原值；用户不存在时返回未找到，同样不更新。
func assertUserUpdateStopsOnLoadFailure(t *testing.T) {
	t.Helper()

	const (
		originalName = "原显示名"
		proposedName = "新显示名"
	)
	const missingID = 1000000
	if count := testsupport.CountUsers(t, "id", missingID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingID)
	}

	updates := []struct {
		name   string
		update func(user *userstore.User) error
	}{
		{"UpdateTx", func(user *userstore.User) error {
			return dbstore.DB.Transaction(func(tx *dbstore.Handle) error { return user.UpdateTx(tx, false) })
		}},
		{"EditTx", func(user *userstore.User) error {
			return dbstore.DB.Transaction(func(tx *dbstore.Handle) error { return user.EditTx(tx, false) })
		}},
	}
	for _, tc := range updates {
		t.Run(tc.name, func(t *testing.T) {
			username := "update-" + strings.ToLower(tc.name)
			email := username + "@example.com"
			id := testsupport.SeedUser(t, username, map[string]any{"display_name": originalName, "email": email})
			assertDisplayName := func(want string) {
				t.Helper()

				if user, found := testsupport.LoadUser(t, id); !found || user.DisplayName != want {
					t.Errorf("库里的显示名 = %q（用户存在 %v）, want %q", user.DisplayName, found, want)
				}
			}
			proposed := func(id int) *userstore.User {
				return &userstore.User{Id: id, Username: username, DisplayName: proposedName, Email: email,
					Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default"}
			}

			stop := testsupport.FailReads(t, testsupport.TableOf("users"))
			err := tc.update(proposed(id))
			stop()
			if !errors.Is(err, testsupport.FaultError) {
				t.Errorf("读出当前行失败时错误 = %v, want 注入的数据库错误", err)
			}
			assertDisplayName(originalName)

			if err := tc.update(proposed(missingID)); !errors.Is(err, dbstore.ErrNotFound) {
				t.Errorf("用户不存在时错误 = %v, want 未找到", err)
			}

			if err := tc.update(proposed(id)); err != nil {
				t.Fatalf("读取正常时更新失败: %v", err)
			}
			assertDisplayName(proposedName)
		})
	}
}

// assertUserRootLookups 根用户探测、根用户加载与最大主键查询读取正常时的结果：有超级管理员时
// 探测为真、加载到主键最小的超级管理员、最大主键是最后写入的用户。
func assertUserRootLookups(t *testing.T) {
	t.Helper()

	firstRootID := testsupport.SeedUser(t, "lookup-root-first", map[string]any{"role": common.RoleRootUser})
	testsupport.SeedUser(t, "lookup-root-second", map[string]any{"role": common.RoleRootUser})
	lastID := testsupport.SeedUser(t, "lookup-common", nil)

	if exists, err := userstore.RootUserExists(); err != nil || !exists {
		t.Errorf("有超级管理员时 RootUserExists = %v, %v, want true, nil", exists, err)
	}
	if root, err := userstore.GetRootUser(); err != nil || root == nil || root.Id != firstRootID {
		t.Errorf("有超级管理员时 GetRootUser = %v, %v, want 主键为 %d 的超级管理员", root, err, firstRootID)
	}
	if maxID, err := userstore.GetMaxUserId(); err != nil || maxID != lastID {
		t.Errorf("GetMaxUserId = %d, %v, want %d, nil", maxID, err, lastID)
	}
}

// assertUserRootLookupsWithoutRoot 没有超级管理员时探测为假、加载返回未找到；没有任何用户时
// 最大主键为 0。
func assertUserRootLookupsWithoutRoot(t *testing.T) {
	t.Helper()

	if exists, err := userstore.RootUserExists(); err != nil || exists {
		t.Errorf("没有超级管理员时 RootUserExists = %v, %v, want false, nil", exists, err)
	}
	if root, err := userstore.GetRootUser(); root != nil || !errors.Is(err, dbstore.ErrNotFound) {
		t.Errorf("没有超级管理员时 GetRootUser = %v, %v, want nil 与未找到", root, err)
	}
	if maxID, err := userstore.GetMaxUserId(); err != nil || maxID != 0 {
		t.Errorf("没有任何用户时 GetMaxUserId = %d, %v, want 0, nil", maxID, err)
	}
}

// assertUserRootLookupsReportQueryFailure 根用户探测、根用户加载与最大主键查询在查询出错时
// 返回错误。
func assertUserRootLookupsReportQueryFailure(t *testing.T) {
	t.Helper()

	testsupport.SeedUser(t, "lookup-root", map[string]any{"role": common.RoleRootUser})

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	root, rootErr := userstore.GetRootUser()
	exists, existsErr := userstore.RootUserExists()
	maxID, maxErr := userstore.GetMaxUserId()
	stop()
	if root != nil {
		t.Errorf("查询出错时 GetRootUser = %v, want nil", root)
	}
	if exists {
		t.Error("查询出错时 RootUserExists = true")
	}
	if maxID != 0 {
		t.Errorf("查询出错时 GetMaxUserId = %d, want 0", maxID)
	}
	for name, err := range map[string]error{"GetRootUser": rootErr, "RootUserExists": existsErr, "GetMaxUserId": maxErr} {
		if !errors.Is(err, testsupport.FaultError) {
			t.Errorf("查询出错时 %s 的错误 = %v, want 注入的数据库错误", name, err)
		}
	}
}

// assertUserListsReportQueryFailure 用户列表与搜索的总数、当前页两条查询任一出错都返回
// 错误。
func assertUserListsReportQueryFailure(t *testing.T) {
	t.Helper()

	testsupport.SeedUser(t, "list-owner", nil)
	pageInfo := func() *common.PageInfo { return &common.PageInfo{Page: 1, PageSize: 20} }
	lists := []struct {
		name string
		call func() (int, error)
	}{
		{"GetAllUsers", func() (int, error) {
			users, total, err := userstore.GetAllUsers(pageInfo())
			return len(users) + int(total), err
		}},
		{"SearchUsers", func() (int, error) {
			users, total, err := userstore.SearchUsers("list", "", "", 0, 20)
			return len(users) + int(total), err
		}},
		{"SearchUsersAdvanced", func() (int, error) {
			users, total, err := userstore.SearchUsersAdvanced("", "", "", "", "", "", "", "", 0, 20)
			return len(users) + int(total), err
		}},
	}
	for _, tc := range lists {
		t.Run(tc.name, func(t *testing.T) {
			// 读取正常时拿到 1 条记录，总数为 1。
			if got, err := tc.call(); err != nil || got != 2 {
				t.Fatalf("读取正常时 %s 返回 %d, %v, want 2, nil", tc.name, got, err)
			}

			// 总数与当前页依次是对 users 表的第 1、2 次读取。
			for read := 1; read <= 2; read++ {
				stop := testsupport.FailReads(t, testsupport.NthReadOf("users", read))
				_, err := tc.call()
				stop()
				if !errors.Is(err, testsupport.FaultError) {
					t.Errorf("第 %d 次读取出错时 %s 的错误 = %v, want 注入的数据库错误", read, tc.name, err)
				}
			}
		})
	}
}

func TestUserFillReportsQueryFailure(t *testing.T) {
	openUserErrorStore(t)
	assertUserFillReportsQueryFailure(t)
}

func TestUserIdentityTakenReportsQueryFailure(t *testing.T) {
	openUserErrorStore(t)
	assertUserIdentityTakenReportsQueryFailure(t)
}

func TestUserUpdateStopsOnLoadFailure(t *testing.T) {
	openUserErrorStore(t)
	assertUserUpdateStopsOnLoadFailure(t)
}

func TestUserRootLookups(t *testing.T) {
	openUserErrorStore(t)
	assertUserRootLookups(t)
}

func TestUserRootLookupsWithoutRoot(t *testing.T) {
	openUserErrorStore(t)
	assertUserRootLookupsWithoutRoot(t)
}

func TestUserRootLookupsReportQueryFailure(t *testing.T) {
	openUserErrorStore(t)
	assertUserRootLookupsReportQueryFailure(t)
}

func TestUserListsReportQueryFailure(t *testing.T) {
	openUserErrorStore(t)
	assertUserListsReportQueryFailure(t)
}
