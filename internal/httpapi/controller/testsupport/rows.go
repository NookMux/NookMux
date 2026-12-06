package testsupport

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm/clause"
)

// SeedUser 以 map 行写入一个启用的普通用户：用户名、占位口令、默认分组与
// 由用户名派生的邀请码，overrides 覆盖同名列。返回主键。
func SeedUser(t testing.TB, username string, overrides map[string]any) int {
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
	}
	for column, value := range overrides {
		row[column] = value
	}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	return UserIDByUsername(t, username)
}

// UserIDByUsername 返回未软删除用户的 id。
func UserIDByUsername(t testing.TB, username string) int {
	t.Helper()

	var ids []int
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回用户 %s 的主键失败: %v", username, err)
	}
	if len(ids) != 1 {
		t.Fatalf("用户 %s 的主键 = %v, want 恰好一个", username, ids)
	}
	return ids[0]
}

// LoadUser 读回一个未软删除的用户；用户不存在时 found 为 false。
func LoadUser(t testing.TB, id int) (userstore.User, bool) {
	t.Helper()

	var users []userstore.User
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Find(&users).Error; err != nil {
		t.Fatalf("读回用户 %d 失败: %v", id, err)
	}
	if len(users) == 0 {
		return userstore.User{}, false
	}
	return users[0], true
}

// CountUsers 统计 column 等于 value 的未软删除用户数。
func CountUsers(t testing.TB, column string, value any) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: column}, Value: value}).Count(&count).Error; err != nil {
		t.Fatalf("统计 %s = %v 的用户失败: %v", column, value, err)
	}
	return count
}

// EnableRegistration 打开注册开关，测试结束后复原。
func EnableRegistration(t testing.TB) {
	t.Helper()

	previousRegister, previousPasswordRegister := common.RegisterEnabled, common.PasswordRegisterEnabled
	common.RegisterEnabled, common.PasswordRegisterEnabled = true, true
	t.Cleanup(func() {
		common.RegisterEnabled, common.PasswordRegisterEnabled = previousRegister, previousPasswordRegister
	})
}

// SeedVendor 以 map 行写入一个启用的供应商，返回主键。
func SeedVendor(t testing.TB, name string) int {
	t.Helper()

	now := common.GetTimestamp()
	row := map[string]any{"name": name, "status": 1, "created_time": now, "updated_time": now}
	if err := dbstore.DB.Model(&vendormetastore.Vendor{}).Create(row).Error; err != nil {
		t.Fatalf("写入供应商 %s 失败: %v", name, err)
	}

	var ids []int
	if err := dbstore.DB.Model(&vendormetastore.Vendor{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回供应商 %s 的主键失败: %v", name, err)
	}
	if len(ids) != 1 {
		t.Fatalf("供应商 %s 的主键 = %v, want 恰好一个", name, ids)
	}
	return ids[0]
}
