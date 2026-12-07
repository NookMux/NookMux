package testsupport

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"gorm.io/gorm/clause"
)

// 两步验证码：TOTP 为 6 位数字，备用码为 8 位大写字母与数字。
const (
	TwoFATestTOTPCode   = "123456"
	TwoFATestBackupCode = "ABCD1234"
)

// InitTranslations 让本进程里的响应提示走真实翻译，而不是原样的消息 key。
func InitTranslations(t testing.TB) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("初始化 i18n 失败: %v", err)
	}
}

// SeedTwoFA 以 map 行为用户启用 2FA，登记时间与更新时间取当前时刻。lockedUntil 非零表示账户处于
// 锁定期：失败次数已达上限，锁定到该时刻。
func SeedTwoFA(t testing.TB, userID int, lockedUntil time.Time) {
	t.Helper()

	now := time.Now()
	row := map[string]any{
		"user_id":         userID,
		"secret":          "JBSWY3DPEHPK3PXP",
		"is_enabled":      true,
		"failed_attempts": 0,
		"created_at":      now,
		"updated_at":      now,
	}
	if !lockedUntil.IsZero() {
		row["failed_attempts"] = security.MaxFailAttempts
		row["locked_until"] = lockedUntil
	}
	if err := dbstore.DB.Model(&twofastore.TwoFA{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %d 的 2FA 设置失败: %v", userID, err)
	}
}

// ReleaseTwoFALock 清零用户的失败次数并解除锁定。
func ReleaseTwoFALock(t testing.TB, userID int) {
	t.Helper()

	if err := dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).
		Updates(map[string]any{"failed_attempts": 0, "locked_until": time.Now().Add(-time.Minute)}).Error; err != nil {
		t.Fatalf("解除用户 %d 的锁定失败: %v", userID, err)
	}
}

// CountEnabledTwoFA 返回用户仍处于启用状态的 2FA 设置条数。
func CountEnabledTwoFA(t testing.TB, userID int) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}, clause.Eq{Column: clause.Column{Name: "is_enabled"}, Value: true}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 的 2FA 设置失败: %v", userID, err)
	}
	return count
}

// AssertTwoFALockedMessage 断言 message 是锁定提示的译文，其中的等待秒数落在 [low, high]。
func AssertTwoFALockedMessage(t testing.TB, message string, low, high int64) {
	t.Helper()

	template := i18n.Translate(i18n.DefaultLang, i18n.MsgTwoFALocked, map[string]any{"Seconds": "%d"})
	prefix, suffix, found := strings.Cut(template, "%d")
	if !found {
		t.Fatalf("锁定提示的译文 %q 里没有等待秒数", template)
	}
	secondsText, ok := strings.CutPrefix(message, prefix)
	if !ok {
		t.Fatalf("message = %q, want 以 %q 开头的锁定提示", message, prefix)
	}
	if secondsText, ok = strings.CutSuffix(secondsText, suffix); !ok {
		t.Fatalf("message = %q, want 以 %q 结尾的锁定提示", message, suffix)
	}
	seconds, err := strconv.ParseInt(secondsText, 10, 64)
	if err != nil || seconds < low || seconds > high {
		t.Fatalf("message = %q 中的等待秒数 = %d（err = %v）, want 落在 [%d, %d]", message, seconds, err, low, high)
	}
}
