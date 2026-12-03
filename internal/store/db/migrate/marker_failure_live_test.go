package dbmigrate

import (
	"errors"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上验证一次性迁移标记出错即停，共用 marker_failure_test.go 的故障注入：
// 启动迁移里第一个依赖标记的步骤（邮箱归一化回填）读不到标记时不执行，也不继续做排在它后面
// 的令牌密钥前缀迁移与聊天广场清理；标记落库失败时迁移同样返回错误。两种情况都不输出
// SysError，排除故障后重跑即可完成。

// liveLegacyTokenKey 是迁移之前写入的令牌 key：不带密钥前缀。
const liveLegacyTokenKey = "LiveLegacyKeyWithoutPrefix0123456789AbCdEf01"

// seedMarkerDependentMigrations 准备一个三项带标记的迁移都没有做过的库：一个邮箱还不是规范
// 形式的用户、一把不带前缀的令牌、聊天广场的配置行，三颗标记都不在。
func seedMarkerDependentMigrations(t *testing.T) {
	t.Helper()

	const username = "pending-normalize"
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": username, "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id": 1, "key": liveLegacyTokenKey, "name": "legacy", "status": 1,
		"expired_time": -1, "created_time": 1793160000, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入不带前缀的令牌失败: %v", err)
	}
	if err := dbstore.DB.Create(&optionstore.Option{Key: "Chats", Value: "{}"}).Error; err != nil {
		t.Fatalf("写入聊天广场的配置行失败: %v", err)
	}
	for _, marker := range []string{emailNormalizeBackfillMarker, tokenKeyPrefixMigrationMarker, markerRemovedChatPlaygroundKey} {
		requireMigrationMarker(t, marker)
		removeMigrationMarker(t, marker)
	}
}

// liveTokenKey 读回 key 为 liveLegacyTokenKey 或其补上前缀之后的取值的那一把令牌的 key。
func liveTokenKey(t *testing.T) string {
	t.Helper()

	var keys []string
	if err := dbstore.DB.Model(&tokenstore.Token{}).
		Where(clause.IN{Column: clause.Column{Name: "key"}, Values: []any{liveLegacyTokenKey, "sk-" + liveLegacyTokenKey}}).
		Pluck("key", &keys).Error; err != nil {
		t.Fatalf("读回令牌 key 失败: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("不带前缀的令牌有 %d 把, want 1", len(keys))
	}
	return keys[0]
}

// assertMarkerDependentMigrationsDone 断言三项带标记的迁移都已完成并留下标记。
func assertMarkerDependentMigrationsDone(t *testing.T) {
	t.Helper()

	const username = "pending-normalize"
	if got := userEmailOf(t, username); got == nil || *got != "foo@example.com" {
		t.Errorf("迁移完成之后邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if got := liveTokenKey(t); got != "sk-"+liveLegacyTokenKey {
		t.Errorf("迁移完成之后令牌 key = %q, want 补上 sk- 前缀", got)
	}
	if optionRowExists(t, dbstore.DB.DB, "Chats") {
		t.Error("迁移完成之后聊天广场的配置行应当被删除")
	}
	for _, marker := range []string{emailNormalizeBackfillMarker, tokenKeyPrefixMigrationMarker, markerRemovedChatPlaygroundKey} {
		if !optionRowExists(t, dbstore.DB.DB, marker) {
			t.Errorf("迁移完成之后缺少标记 %s", marker)
		}
	}
}

// TestLiveMigrateDBStopsWhenMarkerReadFails 一次性迁移标记读取失败时启动迁移不执行依赖标记的
// 迁移：返回带着注入错误与标记名的错误，邮箱、令牌 key 与聊天广场的配置行都原样不动，也不
// 输出 SysError；排除故障后重跑，迁移走完。
func TestLiveMigrateDBStopsWhenMarkerReadFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	seedMarkerDependentMigrations(t)

	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 迁移标记读取被拒绝")
	stop := failQueriesOfTable(t, dbstore.DB.DB, "options", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("标记读取失败时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, emailNormalizeBackfillMarker)
	if got := userEmailOf(t, "pending-normalize"); got == nil || *got != "Foo@Example.com" {
		t.Errorf("标记读取失败时不应执行回填，邮箱 = %s, want 保持 Foo@Example.com", describeOptionalString(got))
	}
	if got := liveTokenKey(t); got != liveLegacyTokenKey {
		t.Errorf("标记读取失败时不应执行迁移，令牌 key 被改成了 %q", got)
	}
	assertNoSysError(t, errorLog)

	stop()
	if !optionRowExists(t, dbstore.DB.DB, "Chats") {
		t.Error("标记读取失败的这一次启动不应执行聊天广场清理，配置行 Chats 应当还在")
	}
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	assertMarkerDependentMigrationsDone(t)
	assertNoSysError(t, errorLog)
}

// TestLiveMigrateDBReturnsMarkerWriteError 一次性迁移标记落库失败时启动迁移返回带着注入错误与
// 标记名的错误：这次执行里邮箱已经归一，标记没有落下，也不输出 SysError；排除故障后重跑，
// 迁移走完。
func TestLiveMigrateDBReturnsMarkerWriteError(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	seedMarkerDependentMigrations(t)

	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 迁移标记写入被拒绝")
	stop := failCreatesOfTable(t, dbstore.DB.DB, "options", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("标记落库失败时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, emailNormalizeBackfillMarker)
	if got := userEmailOf(t, "pending-normalize"); got == nil || *got != "foo@example.com" {
		t.Errorf("这次执行里已归一的邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if got := liveTokenKey(t); got != liveLegacyTokenKey {
		t.Errorf("标记落库失败之后的步骤不应执行，令牌 key 被改成了 %q", got)
	}
	assertNoSysError(t, errorLog)

	stop()
	if optionRowExists(t, dbstore.DB.DB, emailNormalizeBackfillMarker) {
		t.Error("标记落库失败却留下了标记")
	}
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	assertMarkerDependentMigrationsDone(t)
	assertNoSysError(t, errorLog)
}
