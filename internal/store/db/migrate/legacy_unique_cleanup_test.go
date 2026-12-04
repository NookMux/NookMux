package dbmigrate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	prefillgroupstore "github.com/NookMux/NookMux/internal/store/prefill_group"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件固定旧版唯一约束清理清单在主库启动迁移上的取舍：按库的方言取清单；在内存 SQLite 上验证启动迁移按
// 清单的顺序逐个删掉旧索引，出错即停。迁移的目标库里留着这些旧索引时由目标主库就绪步骤处理，见
// TestReadyTargetMainDBOnLegacyUniqueIndexes。
// legacy_unique_cleanup_target_live_test.go 与 legacy_unique_cleanup_boot_live_test.go 在真实库上
// 分别验证目标库路径与主库启动路径，并共用这里的旧索引准备与断言。

// legacyUniqueIndexes 描述清理清单涉及的四处：每一处有表名、列名与清单里的两个索引名
// （uni_<表>_<列>、idx_<表>_<列>）。表名、列名与索引名写在这里而不取自生产清单，清单写错时
// 用例能发现。
var legacyUniqueIndexes = []struct {
	model       any
	table       string
	column      string
	uniqueIndex string
	plainIndex  string
}{
	{model: &prefillgroupstore.PrefillGroup{}, table: "prefill_groups", column: "name", uniqueIndex: "uni_prefill_groups_name", plainIndex: "idx_prefill_groups_name"},
	{model: &vendormetastore.Model{}, table: "models", column: "model_name", uniqueIndex: "uni_models_model_name", plainIndex: "idx_models_model_name"},
	{model: &vendormetastore.Vendor{}, table: "vendors", column: "name", uniqueIndex: "uni_vendors_name", plainIndex: "idx_vendors_name"},
	{model: &passkeystore.PasskeyCredential{}, table: "passkey_credentials", column: "user_id", uniqueIndex: "uni_passkey_credentials_user_id", plainIndex: "idx_passkey_credentials_user_id"},
}

// createLegacyIndex 在 handle 上给 table 的 column 建一个名为 name 的索引，unique 为 true 时是
// 唯一索引。标识符交给 GORM 按方言引用。
func createLegacyIndex(t *testing.T, handle *gorm.DB, table, column, name string, unique bool) {
	t.Helper()

	kind := ""
	if unique {
		kind = "UNIQUE "
	}
	if err := handle.Exec(
		"CREATE "+kind+"INDEX ? ON ? (?)",
		clause.Column{Name: name}, clause.Table{Name: table}, clause.Column{Name: column},
	).Error; err != nil {
		t.Fatalf("建旧索引 %s 失败: %v", name, err)
	}
}

// seedLegacyUniqueIndexes 准备清理清单涉及的四列：四张表先按当前模型建出，再在每一列上按清单里的
// 两个名字各建一个索引（uni_ 前缀的唯一索引、idx_ 前缀的普通索引），清单里的每个名字不论索引
// 种类都会被用到；已经存在的索引不重复建。
func seedLegacyUniqueIndexes(t *testing.T, handle *gorm.DB) {
	t.Helper()

	models := make([]any, 0, len(legacyUniqueIndexes))
	for _, legacy := range legacyUniqueIndexes {
		models = append(models, legacy.model)
	}
	if err := handle.AutoMigrate(models...); err != nil {
		t.Fatalf("按当前模型建表失败: %v", err)
	}
	for _, legacy := range legacyUniqueIndexes {
		for _, index := range []struct {
			name   string
			unique bool
		}{{name: legacy.uniqueIndex, unique: true}, {name: legacy.plainIndex}} {
			if handle.Migrator().HasIndex(legacy.model, index.name) {
				continue
			}
			createLegacyIndex(t, handle, legacy.table, legacy.column, index.name, index.unique)
		}
	}
}

// assertLegacyIndexState 断言清理清单涉及的每个旧索引在不在：remaining 列出应当仍在的索引名，
// 其余的应当已被清掉。
func assertLegacyIndexState(t *testing.T, handle *gorm.DB, remaining []string) {
	t.Helper()

	for _, legacy := range legacyUniqueIndexes {
		for _, name := range []string{legacy.uniqueIndex, legacy.plainIndex} {
			want := slices.Contains(remaining, name)
			if got := handle.Migrator().HasIndex(legacy.model, name); got != want {
				t.Errorf("索引 %s 存在 = %v, want %v", name, got, want)
			}
		}
	}
}

// everyLegacyIndexName 给出清理清单涉及的全部旧索引名。
func everyLegacyIndexName() []string {
	names := make([]string, 0, 2*len(legacyUniqueIndexes))
	for _, legacy := range legacyUniqueIndexes {
		names = append(names, legacy.uniqueIndex, legacy.plainIndex)
	}
	return names
}

// TestLegacyUniqueConstraintsFor 主库启动迁移的清理清单按方言取舍：PostgreSQL 系与 SQLite 是整份清单
// （prefill_groups、models、vendors、passkey_credentials），MySQL 与达梦不清理。
func TestLegacyUniqueConstraintsFor(t *testing.T) {
	everyTable := []string{"prefill_groups", "models", "vendors", "passkey_credentials"}
	for _, c := range []struct {
		dialect string
		want    []string
	}{
		{dialect: infradb.DatabaseTypePostgreSQL, want: everyTable},
		{dialect: infradb.DatabaseTypeKingbase, want: everyTable},
		{dialect: infradb.DatabaseTypeSQLite, want: everyTable},
		{dialect: infradb.DatabaseTypeMySQL},
		{dialect: infradb.DatabaseTypeDM},
	} {
		var got []string
		for _, item := range legacyUniqueConstraintsFor(c.dialect) {
			got = append(got, item.table)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("方言 %s 上要清理的表 = %v, want %v", c.dialect, got, c.want)
		}
	}
}

// TestCleanupLegacyUniqueIndexesCleansListOnSQLite 主库启动迁移按主库的方言取清单：SQLite 主库上
// 清理整份清单，按清单的顺序逐个删掉旧版唯一索引与同名普通索引。模型声明的索引不占清单里的
// 名字，passkey_credentials.user_id 上的 idx_passkey_credentials_by_user 在清理之后仍然在。
func TestCleanupLegacyUniqueIndexesCleansListOnSQLite(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	seedLegacyUniqueIndexes(t, handle)
	assertLegacyIndexState(t, handle, everyLegacyIndexName())
	statements := recordRawStatements(t, handle)

	if err := cleanupLegacyUniqueIndexes(); err != nil {
		t.Fatalf("cleanupLegacyUniqueIndexes 失败: %v", err)
	}

	assertLegacyIndexState(t, handle, nil)
	assertIndexesComplete(t, handle, &passkeystore.PasskeyCredential{})
	want := []string{
		"DROP INDEX IF EXISTS `uni_prefill_groups_name`",
		"DROP INDEX IF EXISTS `idx_prefill_groups_name`",
		"DROP INDEX IF EXISTS `uni_models_model_name`",
		"DROP INDEX IF EXISTS `idx_models_model_name`",
		"DROP INDEX IF EXISTS `uni_vendors_name`",
		"DROP INDEX IF EXISTS `idx_vendors_name`",
		"DROP INDEX IF EXISTS `uni_passkey_credentials_user_id`",
		"DROP INDEX IF EXISTS `idx_passkey_credentials_user_id`",
	}
	if got := statements(); !slices.Equal(got, want) {
		t.Errorf("清理发出的语句 = %v, want %v", got, want)
	}
}

// recordRawStatements 记录 handle 上执行的每一条不带回结果的语句，返回读取已记录语句的函数。
func recordRawStatements(t *testing.T, handle *gorm.DB) func() []string {
	t.Helper()

	var statements []string
	const callback = "test:record_raw_statements"
	if err := handle.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		statements = append(statements, strings.Clone(tx.Statement.SQL.String()))
	}); err != nil {
		t.Fatalf("注册语句回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除语句回调失败: %v", err)
		}
	})
	return func() []string { return slices.Clone(statements) }
}

// TestCleanupLegacyUniqueIndexesStopsAtFirstError 清单里的一处出错时立即返回带着表名与索引名
// 的错误，排在后面的索引与表不再处理。
func TestCleanupLegacyUniqueIndexesStopsAtFirstError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	injected := errors.New("注入的删索引失败")

	// 同一个回调既记录到达的每一条语句，又让第一条表的第二个索引删除失败。
	var statements []string
	const callback = "test:reject_index_drop"
	if err := handle.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		statements = append(statements, strings.Clone(tx.Statement.SQL.String()))
		if strings.Contains(tx.Statement.SQL.String(), "idx_prefill_groups_name") {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册语句回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除语句回调失败: %v", err)
		}
	})

	err := cleanupLegacyUniqueIndexes()

	if !errors.Is(err, injected) {
		t.Fatalf("删索引失败时 cleanupLegacyUniqueIndexes 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "prefill_groups", "idx_prefill_groups_name")
	want := []string{
		"DROP INDEX IF EXISTS `uni_prefill_groups_name`",
		"DROP INDEX IF EXISTS `idx_prefill_groups_name`",
	}
	if !slices.Equal(statements, want) {
		t.Errorf("到达的语句 = %v, want %v", statements, want)
	}
}

// openLegacyUniqueIndexesTargetTestDB 打开一个内存 SQLite 库当作迁移的目标库：清理清单涉及的四张表按当前模型
// 建出，四个列上各留着旧版的唯一索引与同名普通索引，表里没有数据。
func openLegacyUniqueIndexesTargetTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	return openTargetEmptyTestDB(t, "legacy-unique-indexes", func(db *dbstore.Handle) error {
		seedLegacyUniqueIndexes(t, db.DB)
		return nil
	})
}

// TestReadyTargetMainDBOnLegacyUniqueIndexes SQLite 目标库的清理清单涉及的四列上留着旧版唯一索引时，目标主库
// 就绪步骤（readyTargetMainDB）按下面的规则处理：
//   - 未带 Force：四张表里没有数据，空库检查通过。库里有应用表，全新安装按存量库执行：留下基线行，对账迁移按
//     整份清单清掉四列上的旧版唯一索引与同名普通索引；
//   - 带 Force：目标库里属于本应用的表删除后全新安装，旧索引不在，表里原有的数据不在，模型声明的索引都在，版本表
//     记录的是全新库。
func TestReadyTargetMainDBOnLegacyUniqueIndexes(t *testing.T) {
	ctx := context.Background()

	t.Run("未带 Force", func(t *testing.T) {
		target := openLegacyUniqueIndexesTargetTestDB(t)
		assertLegacyIndexState(t, target, everyLegacyIndexName())

		if err := readyTargetMainDB(ctx, copyTestHandle(target), false, targetMainTracks); err != nil {
			t.Fatalf("表里没有数据的目标库应通过空库检查，得到 %v", err)
		}

		assertLegacyIndexState(t, target, nil)
		for _, legacy := range legacyUniqueIndexes {
			assertIndexesComplete(t, target, legacy.model)
		}
		assertVersionRows(t, copyTestHandle(target), dbschema.TrackMain, dialect.SQLite,
			legacyRows(dbschema.TrackMain))
	})

	t.Run("带 Force", func(t *testing.T) {
		target := openLegacyUniqueIndexesTargetTestDB(t)
		seedGuardRows(t, target, &passkeystore.PasskeyCredential{}, 2)

		if err := readyTargetMainDB(ctx, copyTestHandle(target), true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyIndexState(t, target, nil)
		for _, legacy := range legacyUniqueIndexes {
			assertIndexesComplete(t, target, legacy.model)
		}
		if rows := targetRows(t, target, &passkeystore.PasskeyCredential{}); rows != 0 {
			t.Errorf("带 Force 时就绪之后 passkey_credentials 的行数 = %d，want 0", rows)
		}
		requireFreshTargetMain(t, copyTestHandle(target), dialect.SQLite)
	})
}
