package dbmigrate

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// legacyEmailNormalizeMarker 是上一版邮箱归一化回填留下的一次性标记：跑过旧回填的存量实例的 options 表里有它。
// 它没有对应的数据版本，打基线时不参与映射，标记行留在 options 表里。
const legacyEmailNormalizeMarker = "data_migration.email_normalized.v1.done"

// TestLiveEmailNormalizationBackfill 数据版本 normalize_emails 在主节点的启动里把存量邮箱归一为「去首尾空白 +
// 小写」，与各库比较字符串时的大小写规则无关，跨过分批边界、含软删行时同样成立；已是规范形式、空串与 NULL 的
// 行原样保留。归一口径按 Go 的字符串规则执行：非 ASCII 的大写字母、制表符与换行、全角空格同样被处理，中文与
// emoji 邮箱没有大小写与首尾空白，原样保留。
//
// 存量实例（库里没有版本表）带着上一版回填留下的标记：它没有对应的数据版本，不参与映射，数据版本完整执行一次，
// 彼此只差大小写的两个账户成为等值的两行，标记行留在 options 表里；之后已是规范形式的邮箱再执行不产生任何写回。
func TestLiveEmailNormalizationBackfill(t *testing.T) {
	handle := openLegacyStartupDB(t)

	// 以 map 行写入，GORM 不会把带 default 标签的零值替换成默认值。
	rows := []map[string]any{
		{"username": "upper", "password": "placeholder", "display_name": "upper", "email": "Foo@Example.com"},
		{"username": "padded", "password": "placeholder", "display_name": "padded", "email": "  Bar@Example.COM  "},
		{"username": "plain", "password": "placeholder", "display_name": "plain", "email": "plain@example.com"},
		{"username": "blank", "password": "placeholder", "display_name": "blank", "email": ""},
		{"username": "null-mail", "password": "placeholder", "display_name": "null-mail", "email": nil},
		{"username": "deleted", "password": "placeholder", "display_name": "deleted", "email": "Gone@Example.com"},
		{"username": "non-ascii", "password": "placeholder", "display_name": "non-ascii", "email": "ÄÖÜ@Example.COM"},
		{"username": "twin-upper", "password": "placeholder", "display_name": "twin-upper", "email": "Twin@Example.com"},
		{"username": "twin-lower", "password": "placeholder", "display_name": "twin-lower", "email": "twin@example.com"},
		{"username": "unicode-space", "password": "placeholder", "display_name": "unicode-space", "email": "\u3000Tab.Line@Example.COM\t\n"},
		{"username": "cjk-emoji", "password": "placeholder", "display_name": "cjk-emoji", "email": "用户😀@例子.广告"},
	}
	want := map[string]*string{
		"upper":     lo.ToPtr("foo@example.com"),
		"padded":    lo.ToPtr("bar@example.com"),
		"plain":     lo.ToPtr("plain@example.com"),
		"blank":     lo.ToPtr(""),
		"null-mail": nil,
		"deleted":   lo.ToPtr("gone@example.com"),

		"non-ascii":     lo.ToPtr("äöü@example.com"),
		"twin-upper":    lo.ToPtr("twin@example.com"),
		"twin-lower":    lo.ToPtr("twin@example.com"),
		"unicode-space": lo.ToPtr("tab.line@example.com"),
		"cjk-emoji":     lo.ToPtr("用户😀@例子.广告"),
	}
	// 待归一的行跨过分批边界：第一批读满之后还有第二批。
	for i := 1; i <= emailNormalizeBatchSize; i++ {
		username := fmt.Sprintf("user-%04d", i)
		rows = append(rows, map[string]any{
			"username":     username,
			"password":     "placeholder",
			"display_name": username,
			"email":        fmt.Sprintf("User%04d@Example.com", i),
		})
		want[username] = lo.ToPtr(fmt.Sprintf("user%04d@example.com", i))
	}
	// 逐行以 map 写入，整批放在一个事务里。
	err := handle.Transaction(func(tx *gorm.DB) error {
		for i, row := range rows {
			if err := tx.Model(&userstore.User{}).Create(row).Error; err != nil {
				return fmt.Errorf("写入第 %d 个用户: %w", i+1, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	// 软删的账户仍参与邮箱占用判断，邮箱同样归一。
	if err := handle.Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: "deleted"}).Delete(&userstore.User{}).Error; err != nil {
		t.Fatalf("软删用户失败: %v", err)
	}
	createStartupOptionRow(t, handle, legacyEmailNormalizeMarker, "true")

	errorLog := captureMigrateSysError(t)
	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	assertUserEmails(t, want)
	if !optionRowExists(t, handle, legacyEmailNormalizeMarker) {
		t.Error("没有对应数据版本的旧标记应留在 options 表里")
	}
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)

	// 重跑：已是规范形式的邮箱不再写回。
	updated, err := normalizeUserEmails(mainTestContext())
	if err != nil {
		t.Fatalf("重跑回填失败: %v", err)
	}
	if updated != 0 {
		t.Errorf("重跑回填写回了 %d 行, want 0", updated)
	}
	assertUserEmails(t, want)
}

// assertUserEmails 读回全部用户（含软删行）的邮箱，逐个与 want 比对；want 里为 nil 的
// 邮箱应为 NULL。
func assertUserEmails(t *testing.T, want map[string]*string) {
	t.Helper()
	rows, err := dbstore.DB.Unscoped().Model(&userstore.User{}).Select("username", "email").Rows()
	if err != nil {
		t.Fatalf("读回用户邮箱失败: %v", err)
	}
	defer rows.Close()

	got := make(map[string]*string, len(want))
	for rows.Next() {
		var username string
		var email sql.NullString
		if err := rows.Scan(&username, &email); err != nil {
			t.Fatalf("读回用户邮箱失败: %v", err)
		}
		if email.Valid {
			got[username] = lo.ToPtr(email.String)
		} else {
			got[username] = nil
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读回用户邮箱失败: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("用户数 = %d, want %d", len(got), len(want))
	}
	for username, email := range got {
		if !sameOptionalString(email, want[username]) {
			t.Errorf("用户 %s 的邮箱 = %s, want %s", username, describeOptionalString(email), describeOptionalString(want[username]))
		}
	}
}

// sameOptionalString 比较两个可空字符串，NULL 只与 NULL 相等。
func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// describeOptionalString 把可空字符串写成带引号的形式，NULL 写作 NULL。
func describeOptionalString(s *string) string {
	if s == nil {
		return "NULL"
	}
	return fmt.Sprintf("%q", *s)
}
