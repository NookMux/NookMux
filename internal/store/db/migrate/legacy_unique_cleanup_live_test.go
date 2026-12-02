package dbmigrate

import (
	"errors"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// legacyModelsUniqueConstraint 是存量实例 models.model_name 上的旧版唯一约束。
const legacyModelsUniqueConstraint = "uni_models_model_name"

// modelsLegacyUniqueConstraintExists 报告 models 表上是否仍有旧版唯一约束。
func modelsLegacyUniqueConstraintExists(t *testing.T) bool {
	t.Helper()
	var count int64
	err := dbstore.DB.Raw(
		"SELECT count(*) FROM information_schema.table_constraints WHERE lower(table_name) = 'models' AND lower(constraint_name) = lower(?)",
		legacyModelsUniqueConstraint,
	).Row().Scan(&count)
	require.NoError(t, err)
	return count > 0
}

// TestLiveMigrateDBStopsWhenLegacyUniqueCleanupFails PostgreSQL 系：启动迁移的第一步是清理
// 旧版唯一约束与索引，这一步出错时迁移立即返回该错误，后面的步骤都不执行（AutoMigrate
// 不会把缺的表建回来）；排除故障后重跑，迁移走完，旧约束已删除。
func TestLiveMigrateDBStopsWhenLegacyUniqueCleanupFails(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if !infradb.UsingPostgreSQL {
		t.Skip("本用例以 ADD CONSTRAINT 造出旧版唯一约束、经 information_schema 断言它已删除，只在 PostgreSQL 系执行")
	}

	// 存量实例：models.model_name 上带着旧版的唯一约束。
	if err := dbstore.DB.Exec("ALTER TABLE models ADD CONSTRAINT uni_models_model_name UNIQUE (model_name)").Error; err != nil {
		t.Fatalf("加旧版唯一约束失败: %v", err)
	}
	require.True(t, modelsLegacyUniqueConstraintExists(t), "用例前提：旧版唯一约束存在")
	// 删掉一张表：迁移走到 AutoMigrate 时会把它建回来。
	if err := dbstore.DB.Migrator().DropTable(&voicestore.Voice{}); err != nil {
		t.Fatalf("删除 voices 表失败: %v", err)
	}
	require.False(t, dbstore.DB.Migrator().HasTable(&voicestore.Voice{}))

	injected := errors.New("live test: 删除约束被拒绝")
	const callback = "live_test:reject_drop_legacy_unique_constraint"
	require.NoError(t, dbstore.DB.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "ALTER TABLE") {
			_ = tx.AddError(injected)
		}
	}))

	err := migrateDB()
	require.ErrorIs(t, err, injected)
	assert.False(t, dbstore.DB.Migrator().HasTable(&voicestore.Voice{}), "迁移在清理这一步终止，没有走到 AutoMigrate")
	assert.True(t, modelsLegacyUniqueConstraintExists(t), "出错的约束保持原样")

	require.NoError(t, dbstore.DB.Callback().Raw().Remove(callback))
	require.NoError(t, migrateDB())
	assert.True(t, dbstore.DB.Migrator().HasTable(&voicestore.Voice{}), "排除故障后迁移走完，缺的表被建回")
	assert.False(t, modelsLegacyUniqueConstraintExists(t), "排除故障后旧约束被删除")
}
