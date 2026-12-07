package dbmigrate

import (
	"errors"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	voicestore "github.com/NookMux/NookMux/internal/store/voice"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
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

// TestLiveStartupStopsWhenLegacyUniqueCleanupFails PostgreSQL 系：对账迁移里排在 AutoMigrate 之前的一步是
// 清理旧版唯一约束与索引，这一步出错时启动立即返回该错误，后面的步骤都不执行（AutoMigrate 不会把缺的表
// 建回来），主库轨道只有基线行与版本 1 的行；排除故障后重新启动，迁移走完，旧约束已删除。
func TestLiveStartupStopsWhenLegacyUniqueCleanupFails(t *testing.T) {
	handle := openLegacyStartupDB(t)
	if !isPostgreSQLFamily(dbstore.DB) {
		t.Skip("本用例以 ADD CONSTRAINT 造出旧版唯一约束、经 information_schema 断言它已删除，只在 PostgreSQL 系执行")
	}

	// 存量实例：models.model_name 上带着旧版的唯一约束。
	if err := handle.Exec("ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?)", clause.Table{Name: "models"}, clause.Column{Name: legacyModelsUniqueConstraint}, clause.Column{Name: "model_name"}).Error; err != nil {
		t.Fatalf("加旧版唯一约束失败: %v", err)
	}
	require.True(t, modelsLegacyUniqueConstraintExists(t), "用例前提：旧版唯一约束存在")
	// 删掉一张表：对账迁移走到 AutoMigrate 时会把它建回来。
	if err := handle.Migrator().DropTable(&voicestore.Voice{}); err != nil {
		t.Fatalf("删除 voices 表失败: %v", err)
	}
	require.False(t, handle.Migrator().HasTable(&voicestore.Voice{}))

	injected := errors.New("live test: 删除约束被拒绝")
	errorLog := captureMigrateSysError(t)
	stop := startupFailRaw(func(sql string) bool { return strings.Contains(sql, "ALTER TABLE") })(t, handle, injected)

	err := runStartupMigration()
	require.ErrorIs(t, err, injected)
	requireErrorContains(t, err, "清理旧版唯一索引")
	assert.False(t, handle.Migrator().HasTable(&voicestore.Voice{}), "启动在清理这一步终止，没有走到 AutoMigrate")
	assert.True(t, modelsLegacyUniqueConstraintExists(t), "出错的约束保持原样")
	requireVersionRowsAfterInterruptedReconcile(t)
	assertNoSysError(t, errorLog)

	stop()
	require.NoError(t, runStartupMigration())
	assert.True(t, handle.Migrator().HasTable(&voicestore.Voice{}), "排除故障后迁移走完，缺的表被建回")
	assert.False(t, modelsLegacyUniqueConstraintExists(t), "排除故障后旧约束被删除")
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)
}
