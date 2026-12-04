package dbmigrate

import (
	"errors"
	"fmt"
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// setupEmailNormalizeTestDB 建立带 users/options 表的内存 SQLite 库，并将 dbstore.DB
// 指向该库，供邮箱归一化回填测试使用。
func setupEmailNormalizeTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	oldDB := dbstore.DB
	handle, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := handle.AutoMigrate(&userstore.User{}, &optionstore.Option{}); err != nil {
		t.Fatalf("migrate sqlite test db: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(handle, dialect.SQLite)

	t.Cleanup(func() {
		dbstore.DB = oldDB
		sqlDB, err := handle.DB()
		if err != nil {
			t.Errorf("取内存库连接池失败: %v", err)
			return
		}
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭内存库连接池失败: %v", err)
		}
	})
	return handle
}

// userEmailOf 读回用户（含软删行）的邮箱，NULL 返回 nil。
func userEmailOf(t *testing.T, username string) *string {
	t.Helper()
	rows, err := dbstore.DB.Unscoped().Model(&userstore.User{}).Select("email").
		Where("username = ?", username).Rows()
	if err != nil {
		t.Fatalf("读回用户 %s 的邮箱失败: %v", username, err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("用户 %s 不存在", username)
	}
	var email *string
	if err := rows.Scan(&email); err != nil {
		t.Fatalf("读回用户 %s 的邮箱失败: %v", username, err)
	}
	return email
}

// TestNormalizeUserEmails 归一口径是去首尾空白 + 小写：已是规范形式、空串与 NULL 的行
// 原样保留，软删的行同样处理，分批边界两侧的行都不遗漏；重跑不再写回任何行。
func TestNormalizeUserEmails(t *testing.T) {
	handle := setupEmailNormalizeTestDB(t)

	// 以 map 行写入，GORM 不会把带 default 标签的零值替换成默认值。
	rows := []map[string]any{
		{"username": "upper", "password": "placeholder", "email": "Foo@Example.com"},
		{"username": "padded", "password": "placeholder", "email": "  Bar@Example.COM  "},
		{"username": "plain", "password": "placeholder", "email": "plain@example.com"},
		{"username": "blank", "password": "placeholder", "email": ""},
		{"username": "null-mail", "password": "placeholder", "email": nil},
		{"username": "deleted", "password": "placeholder", "email": "Gone@Example.com"},
	}
	want := map[string]*string{
		"upper":     lo.ToPtr("foo@example.com"),
		"padded":    lo.ToPtr("bar@example.com"),
		"plain":     lo.ToPtr("plain@example.com"),
		"blank":     lo.ToPtr(""),
		"null-mail": nil,
		"deleted":   lo.ToPtr("gone@example.com"),
	}
	// 待归一的行跨过分批边界：第一批读满之后还有第二批。
	for i := 1; i <= emailNormalizeBatchSize; i++ {
		username := fmt.Sprintf("user-%04d", i)
		rows = append(rows, map[string]any{
			"username": username,
			"password": "placeholder",
			"email":    fmt.Sprintf("User%04d@Example.com", i),
		})
		want[username] = lo.ToPtr(fmt.Sprintf("user%04d@example.com", i))
	}
	if err := handle.Transaction(func(tx *gorm.DB) error {
		for i, row := range rows {
			if err := tx.Model(&userstore.User{}).Create(row).Error; err != nil {
				return fmt.Errorf("写入第 %d 个用户: %w", i+1, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	if err := dbstore.DB.Where("username = ?", "deleted").Delete(&userstore.User{}).Error; err != nil {
		t.Fatalf("软删用户失败: %v", err)
	}

	// 待归一的是 upper、padded、deleted 三个样本与一批填充行。
	wantUpdated := int64(emailNormalizeBatchSize + 3)
	updated, err := normalizeUserEmails(mainHandleContext())
	if err != nil {
		t.Fatalf("normalizeUserEmails 失败: %v", err)
	}
	if updated != wantUpdated {
		t.Errorf("写回行数 = %d, want %d", updated, wantUpdated)
	}
	assertUserEmails(t, want)

	updated, err = normalizeUserEmails(mainHandleContext())
	if err != nil {
		t.Fatalf("重跑 normalizeUserEmails 失败: %v", err)
	}
	if updated != 0 {
		t.Errorf("重跑写回行数 = %d, want 0", updated)
	}
	assertUserEmails(t, want)
}

// TestBackfillEmailNormalizationMarksDoneAndSkipsLaterRuns 回填完成后留下标记，标记
// 在时不再触碰数据。
func TestBackfillEmailNormalizationMarksDoneAndSkipsLaterRuns(t *testing.T) {
	setupEmailNormalizeTestDB(t)
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": "upper", "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}

	if err := backfillEmailNormalization(); err != nil {
		t.Fatalf("backfillEmailNormalization 失败: %v", err)
	}
	if got := userEmailOf(t, "upper"); got == nil || *got != "foo@example.com" {
		t.Fatalf("回填之后邮箱 = %s, want %q", describeOptionalString(got), "foo@example.com")
	}
	if !optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Fatal("回填执行完之后没有留下标记")
	}

	// 标记已写入：之后再出现的非规范邮箱不再被触碰。
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": "later", "password": "placeholder", "email": "Later@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	if err := backfillEmailNormalization(); err != nil {
		t.Fatalf("标记在时 backfillEmailNormalization 失败: %v", err)
	}
	if got := userEmailOf(t, "later"); got == nil || *got != "Later@Example.com" {
		t.Fatalf("标记在时仍改动了邮箱 = %s, want %q", describeOptionalString(got), "Later@Example.com")
	}
}

// legacyEmailNormalizeMarker 是上一版邮箱归一化回填留下的一次性标记：跑过旧回填的
// 存量实例的 options 表里有它，没有当前版本的标记。
const legacyEmailNormalizeMarker = "data_migration.email_normalized.v1.done"

// TestBackfillEmailNormalizationUpgradesFromLegacyMarker 只带着上一版标记的存量实例
// 升级后，当前版本的回填完整执行一次：与规范形式仅大小写不同的邮箱（含非 ASCII 的大写
// 字母）全部归一，彼此只差大小写的两个账户成为等值的两行，软删的行同样处理，随后留下
// 当前版本的标记。
func TestBackfillEmailNormalizationUpgradesFromLegacyMarker(t *testing.T) {
	setupEmailNormalizeTestDB(t)
	if err := dbstore.DB.Create(&optionstore.Option{Key: legacyEmailNormalizeMarker, Value: "true"}).Error; err != nil {
		t.Fatalf("写入上一版标记失败: %v", err)
	}

	// 以 map 行写入，GORM 不会把带 default 标签的零值替换成默认值。
	rows := []map[string]any{
		{"username": "upper", "password": "placeholder", "email": "Foo@Example.com"},
		{"username": "non-ascii", "password": "placeholder", "email": "ÄÖÜ@Example.COM"},
		{"username": "twin-upper", "password": "placeholder", "email": "Twin@Example.com"},
		{"username": "twin-lower", "password": "placeholder", "email": "twin@example.com"},
		{"username": "deleted", "password": "placeholder", "email": "Gone@Example.com"},
	}
	want := map[string]*string{
		"upper":      lo.ToPtr("foo@example.com"),
		"non-ascii":  lo.ToPtr("äöü@example.com"),
		"twin-upper": lo.ToPtr("twin@example.com"),
		"twin-lower": lo.ToPtr("twin@example.com"),
		"deleted":    lo.ToPtr("gone@example.com"),
	}
	for i, row := range rows {
		if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
			t.Fatalf("写入第 %d 个用户失败: %v", i+1, err)
		}
	}
	if err := dbstore.DB.Where("username = ?", "deleted").Delete(&userstore.User{}).Error; err != nil {
		t.Fatalf("软删用户失败: %v", err)
	}

	if err := backfillEmailNormalization(); err != nil {
		t.Fatalf("升级实例上的 backfillEmailNormalization 失败: %v", err)
	}

	assertUserEmails(t, want)
	if !optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Fatal("升级后的回填执行完之后没有留下当前版本的标记")
	}
}

// TestBackfillEmailNormalizationLeavesMarkerUnsetOnFailure 写回失败时返回包装了数据库错误的
// 错误、不留下标记，邮箱保持原样；下次启动会重跑。
func TestBackfillEmailNormalizationLeavesMarkerUnsetOnFailure(t *testing.T) {
	handle := setupEmailNormalizeTestDB(t)
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": "upper", "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	// 让全部更新语句失败，邮箱一行都写不回去。
	const failUpdate = "test:fail_update"
	injected := errors.New("注入的写回失败")
	if err := handle.Callback().Update().Before("gorm:update").
		Register(failUpdate, func(tx *gorm.DB) { _ = tx.AddError(injected) }); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}

	errorLog := captureMigrateSysError(t)
	err := backfillEmailNormalization()

	if !errors.Is(err, injected) {
		t.Fatalf("写回失败时 backfillEmailNormalization 返回 %v, want 包装 %v 的错误", err, injected)
	}
	if optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Fatal("写回失败却留下了标记")
	}
	if got := userEmailOf(t, "upper"); got == nil || *got != "Foo@Example.com" {
		t.Fatalf("写回失败后邮箱 = %s, want 保持 %q", describeOptionalString(got), "Foo@Example.com")
	}
	assertNoSysError(t, errorLog)
}

// TestNormalizeUserEmailsKeepsWrittenBatchesWhenLaterBatchFails 待归一的行占两批，后一批
// 写回失败：前面各批已写回的规范邮箱保留，返回的写回行数只含成功的批次；失败排除后
// 重跑，剩余的行接着归一。
func TestNormalizeUserEmailsKeepsWrittenBatchesWhenLaterBatchFails(t *testing.T) {
	handle := setupEmailNormalizeTestDB(t)

	// 以 map 行写入，GORM 不会把带 default 标签的零值替换成默认值。
	const laterBatchRows = 5
	rows := make([]map[string]any, 0, emailNormalizeBatchSize+laterBatchRows)
	want := make(map[string]*string, emailNormalizeBatchSize+laterBatchRows)
	for i := 1; i <= emailNormalizeBatchSize+laterBatchRows; i++ {
		username := fmt.Sprintf("user-%04d", i)
		rows = append(rows, map[string]any{
			"username":     username,
			"password":     "placeholder",
			"display_name": username,
			"email":        fmt.Sprintf("User%04d@Example.com", i),
		})
		want[username] = lo.ToPtr(fmt.Sprintf("user%04d@example.com", i))
	}
	if err := handle.Transaction(func(tx *gorm.DB) error {
		for i, row := range rows {
			if err := tx.Model(&userstore.User{}).Create(row).Error; err != nil {
				return fmt.Errorf("写入第 %d 个用户: %w", i+1, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}

	// 主键自增从 1 起：第一批是前 emailNormalizeBatchSize 行，第二批的主键更大。
	injected := errors.New("注入的写回失败")
	const failLaterBatch = "test:fail_later_batch"
	if err := handle.Callback().Update().Before("gorm:update").
		Register(failLaterBatch, func(tx *gorm.DB) {
			where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
			if !ok || len(where.Exprs) != 1 {
				return
			}
			expr, ok := where.Exprs[0].(clause.Expr)
			if !ok || len(expr.Vars) != 1 {
				return
			}
			if id, ok := expr.Vars[0].(int); ok && id > emailNormalizeBatchSize {
				_ = tx.AddError(injected)
			}
		}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}

	updated, err := normalizeUserEmails(mainHandleContext())
	if !errors.Is(err, injected) {
		t.Fatalf("后一批写回失败时 normalizeUserEmails 报错 = %v, want %v", err, injected)
	}
	if updated != emailNormalizeBatchSize {
		t.Errorf("后一批失败时的写回行数 = %d, want %d", updated, emailNormalizeBatchSize)
	}
	for i, row := range rows {
		username := row["username"].(string)
		got := userEmailOf(t, username)
		if i < emailNormalizeBatchSize {
			if !sameOptionalString(got, want[username]) {
				t.Errorf("后一批失败后第一批用户 %s 的邮箱 = %s, want %s", username, describeOptionalString(got), describeOptionalString(want[username]))
			}
			continue
		}
		original := lo.ToPtr(row["email"].(string))
		if !sameOptionalString(got, original) {
			t.Errorf("写回失败的第二批用户 %s 的邮箱 = %s, want 保持 %s", username, describeOptionalString(got), describeOptionalString(original))
		}
	}

	if err := handle.Callback().Update().Remove(failLaterBatch); err != nil {
		t.Fatalf("移除更新回调失败: %v", err)
	}
	updated, err = normalizeUserEmails(mainHandleContext())
	if err != nil {
		t.Fatalf("失败排除后重跑 normalizeUserEmails 失败: %v", err)
	}
	if updated != laterBatchRows {
		t.Errorf("重跑的写回行数 = %d, want %d", updated, laterBatchRows)
	}
	assertUserEmails(t, want)
}
