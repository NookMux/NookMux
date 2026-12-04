package dbmigrate

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"slices"
	"testing"

	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"gorm.io/gorm"
)

// 本文件固定旧版唯一约束清理清单与现行模型的关系：清单里的名字只属于要清掉的旧索引，不是任何
// 现行模型声明的索引名；清理可以重复执行，不删掉模型声明的索引。legacy_index_names_live_test.go
// 在真实库上验证启动之后再次清理的结果。

// passkeyUserIndexName 是 passkey_credentials.user_id 上由模型声明的索引名：按用户列出凭据。
const passkeyUserIndexName = "idx_passkey_credentials_by_user"

// TestPasskeyUserIndexNameIsDeclaredByModel 模型在 user_id 上声明的索引名是 passkeyUserIndexName，
// 不是 GORM 默认命名的 idx_passkey_credentials_user_id。
func TestPasskeyUserIndexNameIsDeclaredByModel(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)

	names := modelIndexNames(t, handle, &passkeystore.PasskeyCredential{})
	if !slices.Contains(names, passkeyUserIndexName) {
		t.Errorf("passkey_credentials 声明的索引 = %v，其中没有 %s", names, passkeyUserIndexName)
	}
}

// TestLegacyUniqueNamesDisjointFromModelIndexes 清单里的每个名字都不是现行模型声明的索引名，也不是
// GORM 给模型的 unique 列起的约束名。清理按名字删索引、不分表：索引名在 PostgreSQL 系的整个
// schema 内唯一，任何一张表上的模型索引都不能占用清单里的名字。
func TestLegacyUniqueNamesDisjointFromModelIndexes(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	legacy := everyLegacyIndexName()

	for _, model := range mainDBModels() {
		stmt := &gorm.Statement{DB: handle}
		if err := stmt.Parse(model); err != nil {
			t.Fatalf("解析模型 %T 失败: %v", model, err)
		}
		var declared []string
		for _, index := range stmt.Schema.ParseIndexes() {
			declared = append(declared, index.Name)
		}
		for _, field := range stmt.Schema.Fields {
			if field.TagSettings["UNIQUE"] != "" {
				declared = append(declared, handle.Config.NamingStrategy.UniqueName(stmt.Schema.Table, field.DBName))
			}
		}
		for _, name := range declared {
			if slices.Contains(legacy, name) {
				t.Errorf("%T 声明的索引 %s 与旧约束清理清单里的名字相同，清理会把它删掉", model, name)
			}
		}
	}
}

// TestLegacyCleanupRepeatedKeepsCurrentModelIndexes 主库建表清单里的表按当前模型建出之后，连续两次
// 执行旧版唯一约束的清理，每次之后模型声明的索引全部还在。
func TestLegacyCleanupRepeatedKeepsCurrentModelIndexes(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)

	for round := 1; round <= 2; round++ {
		if err := dropLegacyUniqueIndexes(dbstore.DB); err != nil {
			t.Fatalf("第 %d 次执行旧约束清理失败: %v", round, err)
		}
		for _, model := range mainDBModels() {
			assertIndexesComplete(t, handle, model)
		}
	}
}
