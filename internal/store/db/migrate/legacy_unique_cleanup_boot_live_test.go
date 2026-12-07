package dbmigrate

import (
	"testing"
	"time"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	prefillgroupstore "github.com/NookMux/NookMux/internal/store/prefill_group"
	"github.com/NookMux/NookMux/internal/store/storetest"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// legacyPasskeyOwner 是旧索引用例里登记多把 Passkey 的用户。
const legacyPasskeyOwner = 7

// currentIndexes 是清理清单涉及的四张表上由当前模型声明的索引：prefill_groups、models、vendors
// 上是复合或部分唯一索引，passkey_credentials.user_id 上是按用户列出凭据的普通索引。
var currentIndexes = []struct {
	table string
	model any
	name  string
}{
	{table: "prefill_groups", model: &prefillgroupstore.PrefillGroup{}, name: "uk_prefill_name"},
	{table: "models", model: &vendormetastore.Model{}, name: "uk_model_name_delete_at"},
	{table: "vendors", model: &vendormetastore.Vendor{}, name: "uk_vendor_name_delete_at"},
	{table: "passkey_credentials", model: &passkeystore.PasskeyCredential{}, name: passkeyUserIndexName},
}

// seedLegacyUniqueIndexesOnBootDB 按存量实例的样子准备清理清单涉及的四张表：表按当前模型建出，
// 撤掉模型在这些列上声明的索引，再把每一列上的旧版唯一索引按清单里的两个名字各建一个。旧版
// gorm:"uniqueIndex" 建出的唯一索引名是 idx_<表>_<列>；passkey_credentials.user_id 上的这个索引
// 就是存量实例上让每个用户只能登记一把 Passkey 的那一个。
func seedLegacyUniqueIndexesOnBootDB(t *testing.T, handle *gorm.DB) {
	t.Helper()

	seedLegacyUniqueIndexes(t, handle)
	for _, current := range currentIndexes {
		dropIndexForTest(t, handle, current.table, current.name)
	}
	for _, legacy := range legacyUniqueIndexes {
		dropIndexForTest(t, handle, legacy.table, legacy.plainIndex)
		createLegacyIndex(t, handle, legacy.table, legacy.column, legacy.plainIndex, true)
	}
}

// dropIndexForTest 删除 handle 上 table 的索引 name：MySQL 的 DROP INDEX 不带 IF EXISTS，写成
// ALTER TABLE ... DROP INDEX；其余各库用 DROP INDEX IF EXISTS。
func dropIndexForTest(t *testing.T, handle *gorm.DB, table, name string) {
	t.Helper()

	var err error
	if handle.Dialector.Name() == infradb.DatabaseTypeMySQL {
		err = handle.Exec("ALTER TABLE ? DROP INDEX ?", clause.Table{Name: table}, clause.Column{Name: name}).Error
	} else {
		err = handle.Exec("DROP INDEX IF EXISTS ?", clause.Column{Name: name}).Error
	}
	if err != nil {
		t.Fatalf("删除索引 %s 失败: %v", name, err)
	}
}

// insertLegacyPasskeyCredential 以 map 行为 legacyPasskeyOwner 写入一条凭据，返回写入结果。
func insertLegacyPasskeyCredential(t *testing.T, handle *gorm.DB, credentialID string) error {
	t.Helper()

	stamp := time.Now().Truncate(time.Second)
	return handle.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          legacyPasskeyOwner,
		"credential_id":    credentialID,
		"public_key":       "cHVibGljLWtleQ==",
		"device_name":      "测试设备",
		"attestation_type": "none",
		"created_at":       stamp,
		"updated_at":       stamp,
	}).Error
}

// assertLegacyUniqueIndexesRemovedOnBootDB 断言 handle 上清理清单里的旧索引都已不在，模型声明的
// 索引都在，并且 legacyPasskeyOwner 名下有 expected 条凭据。
func assertLegacyUniqueIndexesRemovedOnBootDB(t *testing.T, handle *gorm.DB, expected int64) {
	t.Helper()

	assertLegacyIndexState(t, handle, nil)
	for _, current := range currentIndexes {
		assert.True(t, handle.Migrator().HasIndex(current.model, current.name), "模型声明的索引 %s 不在", current.name)
	}

	var count int64
	if err := handle.Model(&passkeystore.PasskeyCredential{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: legacyPasskeyOwner}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户的 Passkey 凭据失败: %v", err)
	}
	assert.Equal(t, expected, count, "同一用户的凭据条数")
}

// TestLiveBootRemovesLegacyUniqueIndexes 存量实例的清理清单涉及的四列上各留着旧版唯一索引
// （模型已改成复合、部分唯一索引或普通索引），其中 passkey_credentials.user_id 上的旧索引让每个
// 用户只能有一把 Passkey。主节点走一遍生产启动路径（InitDB）之后旧索引全部删除，模型声明的
// 索引都在，同一用户的第二把、第三把凭据都能登记；再次 InitDB 结果相同。PostgreSQL 系与 SQLite
// 上旧索引由启动迁移按清单删除，MySQL 上由 AutoMigrate 删除。达梦没有清理旧索引的语句，达梦
// 支持又晚于这几处索引的改动，存量实例上没有这些旧索引，不在本用例范围内。
func TestLiveBootRemovesLegacyUniqueIndexes(t *testing.T) {
	target := storetest.Boot(t)
	if target.Kind == storetest.KindDameng {
		t.Skip("达梦存量实例上没有旧版唯一索引")
	}
	storetest.RunAsMaster(t)
	seed := openMainDBForSeeding(t)
	seedLegacyUniqueIndexesOnBootDB(t, seed)
	// 旧索引在的时候，同一用户的第一条凭据写得进去，这是迁移之前的那段运行留下的数据。
	require.NoError(t, insertLegacyPasskeyCredential(t, seed, "Y3JlZGVudGlhbC1maXJzdA=="))

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	require.NoError(t, insertLegacyPasskeyCredential(t, dbstore.DB.DB, "Y3JlZGVudGlhbC1zZWNvbmQ="),
		"InitDB 之后同一用户登记第二把 Passkey")
	assertLegacyUniqueIndexesRemovedOnBootDB(t, dbstore.DB.DB, 2)

	if err := InitDB(); err != nil {
		t.Fatalf("再次 InitDB 失败: %v", err)
	}
	require.NoError(t, insertLegacyPasskeyCredential(t, dbstore.DB.DB, "Y3JlZGVudGlhbC10aGlyZA=="),
		"再次 InitDB 之后同一用户登记第三把 Passkey")
	assertLegacyUniqueIndexesRemovedOnBootDB(t, dbstore.DB.DB, 3)
}
