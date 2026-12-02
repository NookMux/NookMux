package passkeystore_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedPasskeyWithTimes 以 map 行为用户 userID 写入一条凭据，设备名是 device，登记时间是 createdAt；lastUsedAt
// 为 nil 时这条凭据没有使用记录。
func seedPasskeyWithTimes(t *testing.T, userID int, device string, lastUsedAt *time.Time, createdAt time.Time) {
	t.Helper()

	row := map[string]any{
		"user_id":       userID,
		"credential_id": "credential-" + device,
		"public_key":    "public-key",
		"device_name":   device,
		"created_at":    createdAt,
		"updated_at":    createdAt,
	}
	if lastUsedAt != nil {
		row["last_used_at"] = *lastUsedAt
	}
	require.NoError(t, dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(row).Error, "写入凭据 %s", device)
}

// passkeyDevices 按返回顺序取出一批凭据的设备名。
func passkeyDevices(credentials []*passkeystore.PasskeyCredential) []string {
	devices := make([]string, 0, len(credentials))
	for _, credential := range credentials {
		devices = append(devices, credential.DeviceName)
	}
	return devices
}

// assertPasskeysOrderedByLastUse 列出用户的凭据时最近使用过的排在前面，同一时间按登记时间从新到旧；没有使用
// 记录的凭据排在最后，其中登记时间新的排在前面。其他用户的凭据不在列表里。
func assertPasskeysOrderedByLastUse(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "passkey-order", nil)
	otherUserID := testsupport.SeedUser(t, "passkey-order-other", nil)
	now := time.Now()
	usedRecently, usedEarlier := now.Add(-time.Hour), now.Add(-3*time.Hour)

	seedPasskeyWithTimes(t, otherUserID, "他人的凭据", &usedRecently, now)
	seedPasskeyWithTimes(t, userID, "从未使用-较旧", nil, now.Add(-2*time.Hour))
	seedPasskeyWithTimes(t, userID, "从未使用-较新", nil, now.Add(-time.Hour))
	seedPasskeyWithTimes(t, userID, "最近使用-登记较早", &usedRecently, now.Add(-6*time.Hour))
	seedPasskeyWithTimes(t, userID, "最近使用-登记较晚", &usedRecently, now.Add(-5*time.Hour))
	seedPasskeyWithTimes(t, userID, "较早使用", &usedEarlier, now.Add(-4*time.Hour))

	credentials, err := passkeystore.GetPasskeysByUserID(userID)
	require.NoError(t, err, "列出用户的凭据")
	want := []string{"最近使用-登记较晚", "最近使用-登记较早", "较早使用", "从未使用-较新", "从未使用-较旧"}
	assert.Equal(t, want, passkeyDevices(credentials), "凭据的顺序")
}

// assertDeletePasskeysBumpsAuthVersion 管理员重置 Passkey 时删除用户的全部凭据并递增凭证版本号，两步在同一个
// 事务里：凭证版本号写不进库时凭据不被删除。failBump 让凭证版本号的更新失败，assertFailure 断言这时返回的
// 错误。
func assertDeletePasskeysBumpsAuthVersion(t *testing.T, failBump func(t *testing.T) (stop func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	userID := testsupport.SeedUser(t, "passkey-reset", nil)
	otherUserID := testsupport.SeedUser(t, "passkey-reset-other", nil)
	now := time.Now()
	seedPasskeyWithTimes(t, userID, "甲", nil, now)
	seedPasskeyWithTimes(t, userID, "乙", nil, now)
	seedPasskeyWithTimes(t, otherUserID, "他人的凭据", nil, now)

	stop := failBump(t)
	err := passkeystore.DeletePasskeyByUserIDAndBumpAuthVersion(userID)
	stop()
	assertFailure(t, err)
	credentials, err := passkeystore.GetPasskeysByUserID(userID)
	require.NoError(t, err, "回滚后列出用户的凭据")
	assert.Len(t, credentials, 2, "回滚后用户的凭据都在")
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "回滚后凭证版本号不变")

	require.NoError(t, passkeystore.DeletePasskeyByUserIDAndBumpAuthVersion(userID), "重置 Passkey")
	credentials, err = passkeystore.GetPasskeysByUserID(userID)
	require.NoError(t, err, "列出用户的凭据")
	assert.Empty(t, credentials, "用户的凭据已全部删除")
	credentials, err = passkeystore.GetPasskeysByUserID(otherUserID)
	require.NoError(t, err, "列出其他用户的凭据")
	assert.Len(t, credentials, 1, "其他用户的凭据不受影响")
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "既有会话失效")
}

// failPasskeyBump 让凭证版本号的更新以注入的错误失败。
func failPasskeyBump(t *testing.T) (stop func()) {
	t.Helper()

	return testsupport.FailAuthVersionBump(t)
}

// TestPasskeysOrderedByLastUse 列出用户的 Passkey 凭据时按最近使用时间从新到旧排列，没有使用记录的排在最后。
func TestPasskeysOrderedByLastUse(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{})
	assertPasskeysOrderedByLastUse(t)
}

// TestDeletePasskeysBumpsAuthVersion 删除用户的 Passkey 凭据并递增凭证版本号，两步在同一个事务里。
func TestDeletePasskeysBumpsAuthVersion(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{})
	assertDeletePasskeysBumpsAuthVersion(t, failPasskeyBump, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "凭证版本号写不进库应带着注入的数据库错误")
	})
}
