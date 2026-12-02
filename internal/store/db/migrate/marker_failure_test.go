package dbmigrate

import (
	"errors"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// 本文件验证一次性迁移标记出错即停：依赖标记的迁移在标记读取失败时不执行，直接返回错误——
// 读取失败不代表没有做过，照常执行会把只该完整跑一次的迁移再跑一遍；标记落库失败同样返回
// 错误，由调用方终止迁移。两种情况都不输出 SysError。
// marker_failure_live_test.go 在真实库上验证同样的行为，并共用这里的故障注入。

// failQueriesOfTable 让 handle 上对 table 的每一条读取语句都带着 injected 失败，返回解除注入
// 的函数。
func failQueriesOfTable(t *testing.T, handle *gorm.DB, table string, injected error) func() {
	t.Helper()

	const callback = "test:fail_queries_of_table"
	if err := handle.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册读取回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除读取回调失败: %v", err)
		}
	}
}

// failCreatesOfTable 让 handle 上对 table 的每一条插入语句都带着 injected 失败，返回解除注入
// 的函数。
func failCreatesOfTable(t *testing.T, handle *gorm.DB, table string, injected error) func() {
	t.Helper()

	const callback = "test:fail_creates_of_table"
	if err := handle.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册插入回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Create().Remove(callback); err != nil {
			t.Errorf("移除插入回调失败: %v", err)
		}
	}
}

// unprefixedTokenKey 是迁移之前写入的令牌 key：不带密钥前缀。
const unprefixedTokenKey = "LegacyKeyWithoutPrefix0123456789AbCdEf0123456789"

// TestMigrateTokenKeyPrefixesStopsWhenMarkerReadFails 一次性迁移标记读取失败时令牌密钥前缀迁移
// 不执行：返回带着标记名的错误，令牌 key 原样不动，也不输出 SysError；排除故障后再执行，迁移
// 走完并落下标记。
func TestMigrateTokenKeyPrefixesStopsWhenMarkerReadFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	insertTokenRow(t, 1, unprefixedTokenKey)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的标记读取失败")
	stop := failQueriesOfTable(t, handle, "options", injected)

	err := migrateTokenKeyPrefixes()

	if !errors.Is(err, injected) {
		t.Fatalf("标记读取失败时 migrateTokenKeyPrefixes 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, tokenKeyPrefixMigrationMarker)
	if got := getTokenKey(t, 1); got != unprefixedTokenKey {
		t.Errorf("标记读取失败时不应执行迁移，令牌 key 被改成了 %q", got)
	}
	assertNoSysError(t, errorLog)

	stop()
	if optionRowExists(t, handle, tokenKeyPrefixMigrationMarker) {
		t.Error("标记读取失败的这一次执行不应落下标记")
	}
	if err := migrateTokenKeyPrefixes(); err != nil {
		t.Fatalf("排除故障后 migrateTokenKeyPrefixes 失败: %v", err)
	}
	if got := getTokenKey(t, 1); got != "sk-"+unprefixedTokenKey {
		t.Errorf("排除故障后令牌 key = %q, want 补上 sk- 前缀", got)
	}
	if !optionRowExists(t, handle, tokenKeyPrefixMigrationMarker) {
		t.Error("排除故障后重跑没有留下标记")
	}
}

// TestMigrateTokenKeyPrefixesReturnsMarkerWriteError 标记落库失败时迁移返回带着标记名的错误：
// 这次执行里令牌 key 已经补上前缀，标记没有落下，也不输出 SysError；排除故障后再执行，没有
// 待迁移的行，标记落下。
func TestMigrateTokenKeyPrefixesReturnsMarkerWriteError(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	insertTokenRow(t, 1, unprefixedTokenKey)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的标记写入失败")
	stop := failCreatesOfTable(t, handle, "options", injected)

	err := migrateTokenKeyPrefixes()

	if !errors.Is(err, injected) {
		t.Fatalf("标记落库失败时 migrateTokenKeyPrefixes 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, tokenKeyPrefixMigrationMarker)
	if got := getTokenKey(t, 1); got != "sk-"+unprefixedTokenKey {
		t.Errorf("这次执行里已处理过的令牌 key = %q, want 补上 sk- 前缀", got)
	}
	if optionRowExists(t, handle, tokenKeyPrefixMigrationMarker) {
		t.Error("标记落库失败却留下了标记")
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := migrateTokenKeyPrefixes(); err != nil {
		t.Fatalf("排除故障后 migrateTokenKeyPrefixes 失败: %v", err)
	}
	if !optionRowExists(t, handle, tokenKeyPrefixMigrationMarker) {
		t.Error("排除故障后重跑没有留下标记")
	}
}

// TestBackfillEmailNormalizationStopsWhenMarkerReadFails 一次性迁移标记读取失败时邮箱归一化回填
// 不执行：返回带着标记名的错误，邮箱原样不动，也不输出 SysError；排除故障后再执行，回填走完
// 并落下标记。
func TestBackfillEmailNormalizationStopsWhenMarkerReadFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	const username = "pending-normalize"
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": username, "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的标记读取失败")
	stop := failQueriesOfTable(t, handle, "options", injected)

	err := backfillEmailNormalization()

	if !errors.Is(err, injected) {
		t.Fatalf("标记读取失败时 backfillEmailNormalization 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, emailNormalizeBackfillMarker)
	if got := userEmailOf(t, username); got == nil || *got != "Foo@Example.com" {
		t.Errorf("标记读取失败时不应执行回填，邮箱 = %s, want 保持 Foo@Example.com", describeOptionalString(got))
	}
	assertNoSysError(t, errorLog)

	stop()
	if optionRowExists(t, handle, emailNormalizeBackfillMarker) {
		t.Error("标记读取失败的这一次执行不应落下标记")
	}
	if err := backfillEmailNormalization(); err != nil {
		t.Fatalf("排除故障后 backfillEmailNormalization 失败: %v", err)
	}
	if got := userEmailOf(t, username); got == nil || *got != "foo@example.com" {
		t.Errorf("排除故障后邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if !optionRowExists(t, handle, emailNormalizeBackfillMarker) {
		t.Error("排除故障后重跑没有留下标记")
	}
}

// TestBackfillEmailNormalizationReturnsMarkerWriteError 标记落库失败时回填返回带着标记名的错误：
// 这次执行里邮箱已经归一，标记没有落下，也不输出 SysError。
func TestBackfillEmailNormalizationReturnsMarkerWriteError(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	const username = "pending-normalize"
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": username, "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的标记写入失败")
	failCreatesOfTable(t, handle, "options", injected)

	err := backfillEmailNormalization()

	if !errors.Is(err, injected) {
		t.Fatalf("标记落库失败时 backfillEmailNormalization 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, emailNormalizeBackfillMarker)
	if got := userEmailOf(t, username); got == nil || *got != "foo@example.com" {
		t.Errorf("这次执行里已归一的邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if optionRowExists(t, handle, emailNormalizeBackfillMarker) {
		t.Error("标记落库失败却留下了标记")
	}
	assertNoSysError(t, errorLog)
}
