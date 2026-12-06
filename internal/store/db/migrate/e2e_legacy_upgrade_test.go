//go:build e2edb

// 端到端旧库升级验证：模拟从旧版本（tokens.model_limits 为 varchar(1024)
// 且默认空字符串）升级到当前版本的完整迁移流程。需要真实数据库连接，通过环境
// 变量注入 DSN，未设置时跳过：
//
//	E2E_MYSQL_DSN  root@tcp(127.0.0.1:33061)/e2e_upgrade?charset=utf8mb4&parseTime=True
//	E2E_PG_DSN     postgres://postgres:postgres@127.0.0.1:54321/e2e_upgrade
//
// 运行方式（配合 Docker 起库）：
//
//	./scripts/e2e-db-upgrade-check.sh
//	go test -tags e2edb ./internal/store/db/migrate/ -run TestE2E -v -count=1
//
// 测试会清空 DSN 指向 schema 中的全部数据表，切勿指向生产库。
package dbmigrate

import (
	"os"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/token"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	legacyTokenKey        = "e2e-legacy-token-0000000000000000000000"
	legacyModelLimits     = "gpt-4,claude-3-5-sonnet,gemini-1.5-pro"
	longLimitsTokenKey    = "e2e-long-limits-token-000000000000000000"
	legacySharedVoiceId   = "e2e-voice-shared"
	legacyFillerVoiceId   = "e2e-voice-filler"
	legacyRollbackVoiceId = "e2e-voice-rollback-new"
)

// dropAllTables 清空当前 schema 下的全部数据表，为升级测试提供干净环境。
func dropAllTables(t *testing.T, db *gorm.DB, flavor string) {
	t.Helper()

	var query string
	switch flavor {
	case "mysql":
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'`
	case "postgres":
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = CURRENT_SCHEMA() AND table_type = 'BASE TABLE'`
	}
	var tables []string
	if err := db.Raw(query).Scan(&tables).Error; err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for _, table := range tables {
		if err := db.Exec("DROP TABLE IF EXISTS ? CASCADE", clause.Table{Name: table}).Error; err != nil {
			t.Fatalf("drop table %s: %v", table, err)
		}
	}
}

// createLegacyTokensTable 按 89a3cafd 版本的模型定义重建旧 tokens 表，
// model_limits 为 varchar(1024) 且默认空字符串，是本次升级失败的触发列。
func createLegacyTokensTable(t *testing.T, db *gorm.DB, flavor string) {
	col := func(name string) clause.Column { return clause.Column{Name: name} }
	table := clause.Table{Name: "tokens"}
	var ddl string
	var vars []any
	switch flavor {
	case "mysql":
		ddl = `CREATE TABLE ? (
				? bigint NOT NULL AUTO_INCREMENT,
				? bigint, ? char(48) DEFAULT '', ? bigint DEFAULT 1,
				? varchar(191) DEFAULT '', ? bigint, ? bigint,
				? bigint DEFAULT -1, ? bigint DEFAULT 0,
				? tinyint(1) DEFAULT 0, ? tinyint(1) DEFAULT 0,
				? varchar(1024) DEFAULT '',
				? varchar(191) DEFAULT '', ? bigint DEFAULT 0,
				? varchar(191) DEFAULT '', ? datetime DEFAULT NULL,
				PRIMARY KEY (?), UNIQUE KEY ? (?), KEY ? (?)
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`
		vars = []any{table,
			col("id"), col("user_id"), col("key"), col("status"), col("name"), col("created_time"), col("accessed_time"),
			col("expired_time"), col("remain_quota"), col("unlimited_quota"), col("model_limits_enabled"), col("model_limits"),
			col("allow_ips"), col("used_quota"), col("group"), col("deleted_at"),
			col("id"), col("uni_tokens_key"), col("key"), col("idx_tokens_user_id"), col("user_id")}
	case "postgres":
		ddl = `CREATE TABLE ? (
				? bigserial PRIMARY KEY,
				? bigint, ? char(48) DEFAULT '', ? bigint DEFAULT 1,
				? varchar(191) DEFAULT '', ? bigint, ? bigint,
				? bigint DEFAULT -1, ? bigint DEFAULT 0,
				? boolean DEFAULT false, ? boolean DEFAULT false,
				? varchar(1024) DEFAULT '',
				? varchar(191) DEFAULT '', ? bigint DEFAULT 0,
				? varchar(191) DEFAULT '', ? timestamptz
			)`
		vars = []any{table,
			col("id"), col("user_id"), col("key"), col("status"), col("name"), col("created_time"), col("accessed_time"),
			col("expired_time"), col("remain_quota"), col("unlimited_quota"), col("model_limits_enabled"), col("model_limits"),
			col("allow_ips"), col("used_quota"), col("group"), col("deleted_at")}
	}
	if err := db.Exec(ddl, vars...).Error; err != nil {
		t.Fatalf("create legacy tokens table (%s): %v", flavor, err)
	}
	if err := db.Exec(
		"INSERT INTO ? (?, ?, ?, ?, ?) VALUES (?, ?, ?, ?, ?)",
		table, col("user_id"), col("key"), col("name"), col("model_limits"),
		1, legacyTokenKey, "legacy", legacyModelLimits,
	).Error; err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
}

// runLegacyUpgrade 在旧 schema 上执行与生产一致的完整 InitDB 迁移并断言结果。
func runLegacyUpgrade(t *testing.T, dsn, flavor string) {
	t.Helper()

	db, err := openE2EDB(dsn, flavor)
	if err != nil {
		t.Fatalf("open %s: %v", flavor, err)
	}
	dropAllTables(t, db, flavor)
	createLegacyTokensTable(t, db, flavor)

	t.Setenv("SQL_DSN", dsn)
	oldDB, oldMaster := dbstore.DB, common.IsMasterNode
	oldRedisEnabled := redis.RedisEnabled
	common.IsMasterNode = true
	// 测试进程不走 app 启动的 InitRedisClient，RedisEnabled 保持默认 true 会
	// 让异步缓存 goroutine 拿到 nil client（gopool recover 后污染日志）。
	redis.RedisEnabled = false
	t.Cleanup(func() {
		dbstore.DB, common.IsMasterNode = oldDB, oldMaster
		redis.RedisEnabled = oldRedisEnabled
	})
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB on legacy %s schema failed: %v", flavor, err)
	}

	// 列类型已变为 text。
	if dataType := e2eColumnType(t, db, "tokens", "model_limits"); !strings.EqualFold(dataType, "text") {
		t.Fatalf("model_limits type = %s, want text", dataType)
	}

	// 旧数据行保留且值不变。
	loaded, err := tokenstore.GetTokenByKey(legacyTokenKey, true)
	if err != nil {
		t.Fatalf("load legacy token: %v", err)
	}
	if loaded.ModelLimits != legacyModelLimits {
		t.Fatalf("legacy model_limits = %q, data lost during upgrade", loaded.ModelLimits)
	}

	// 超过 1024 字符的模型限制可正常写入（列 text 化的目标场景）。
	longLimits := strings.Repeat("model-", 300)
	newToken := &tokenstore.Token{
		UserId: 1, Key: longLimitsTokenKey, Name: "long-limits",
		UnlimitedQuota: true, ModelLimits: longLimits,
	}
	if err := newToken.Insert(); err != nil {
		t.Fatalf("insert token with >1024 chars model_limits: %v", err)
	}
	reloaded, err := tokenstore.GetTokenByKey(longLimitsTokenKey, true)
	if err != nil {
		t.Fatalf("reload long-limits token: %v", err)
	}
	if reloaded.ModelLimits != longLimits {
		t.Fatalf("long model_limits not persisted: got %d chars", len(reloaded.ModelLimits))
	}

	// 幂等：与重启后 InitDB 相同的迁移与每次启动的处理再执行一遍，不报错，结构不变。
	if err := runStartupMigration(); err != nil {
		t.Fatalf("second startup migration run must be idempotent: %v", err)
	}
	if dataType := e2eColumnType(t, db, "tokens", "model_limits"); !strings.EqualFold(dataType, "text") {
		t.Fatalf("model_limits type after the second run = %s, want text", dataType)
	}
}

// runFreshInstall 在空库上执行与生产一致的完整 InitDB 迁移（全新安装路径）
// 并验证 tokens 表可正常读写。
func runFreshInstall(t *testing.T, dsn, flavor string) {
	t.Helper()

	db, err := openE2EDB(dsn, flavor)
	if err != nil {
		t.Fatalf("open %s: %v", flavor, err)
	}
	dropAllTables(t, db, flavor)

	t.Setenv("SQL_DSN", dsn)
	oldDB, oldMaster := dbstore.DB, common.IsMasterNode
	oldRedisEnabled := redis.RedisEnabled
	common.IsMasterNode = true
	redis.RedisEnabled = false
	t.Cleanup(func() {
		dbstore.DB, common.IsMasterNode = oldDB, oldMaster
		redis.RedisEnabled = oldRedisEnabled
	})
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB fresh install on %s failed: %v", flavor, err)
	}

	token := &tokenstore.Token{
		UserId: 1, Key: "e2e-fresh-token-000000000000000000000000", Name: "fresh",
		UnlimitedQuota: true, ModelLimits: "gpt-4,claude-3-5-sonnet",
	}
	if err := token.Insert(); err != nil {
		t.Fatalf("insert token on fresh install: %v", err)
	}
	loaded, err := tokenstore.GetTokenByKey(token.Key, true)
	if err != nil {
		t.Fatalf("load token on fresh install: %v", err)
	}
	if loaded.ModelLimits != "gpt-4,claude-3-5-sonnet" {
		t.Fatalf("model_limits not persisted on fresh install: %q", loaded.ModelLimits)
	}
}

func openE2EDB(dsn, flavor string) (*gorm.DB, error) {
	if flavor == "postgres" {
		return gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{})
	}
	return gorm.Open(mysql.Open(dsn), &gorm.Config{})
}

// createE2ELegacyMinimaxVoicesTable 按旧版模型在真实库上重建 minimax_voices，
// 模拟回滚到旧版本时旧版本 AutoMigrate 重新建表并写入的状态。主键由该表自身的
// 自增序列分配，与生产写入路径一致（不显式指定 id）。
func createE2ELegacyMinimaxVoicesTable(t *testing.T, db *gorm.DB, flavor string, voiceIds []string) {
	t.Helper()

	col := func(name string) clause.Column { return clause.Column{Name: name} }
	legacyTable := clause.Table{Name: "minimax_voices"}
	var ddl string
	var vars []any
	switch flavor {
	case "mysql":
		ddl = `CREATE TABLE ? (
				? bigint NOT NULL AUTO_INCREMENT,
				? bigint, ? bigint, ? varchar(16) NOT NULL,
				? bigint, ? varchar(16), ? varchar(256) NOT NULL,
				? bigint DEFAULT 0, ? varchar(256), ? tinyint(1) DEFAULT 0,
				? varchar(255),
				PRIMARY KEY (?), UNIQUE KEY ? (?),
				KEY ? (?), KEY ? (?),
				KEY ? (?)
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`
		vars = []any{legacyTable,
			col("id"), col("created_at"), col("updated_at"), col("type"),
			col("operator_id"), col("operator_kind"), col("voice_id"),
			col("quota_cost"), col("redirect_id"), col("allowed"), col("remark"),
			col("id"), col("uk_minimax_voice_id"), col("voice_id"),
			col("idx_minimax_voice_created_at"), col("created_at"),
			col("idx_minimax_voice_type"), col("type"),
			col("idx_minimax_voice_operator_id"), col("operator_id")}
	case "postgres":
		ddl = `CREATE TABLE ? (
				? bigserial PRIMARY KEY,
				? bigint, ? bigint, ? varchar(16) NOT NULL,
				? bigint, ? varchar(16), ? varchar(256) NOT NULL,
				? bigint DEFAULT 0, ? varchar(256), ? boolean DEFAULT false,
				? varchar(255)
			)`
		vars = []any{legacyTable,
			col("id"), col("created_at"), col("updated_at"), col("type"),
			col("operator_id"), col("operator_kind"), col("voice_id"),
			col("quota_cost"), col("redirect_id"), col("allowed"), col("remark")}
	}
	if err := db.Exec(ddl, vars...).Error; err != nil {
		t.Fatalf("create legacy minimax_voices table (%s): %v", flavor, err)
	}
	if flavor == "postgres" {
		for _, index := range []struct {
			name, column string
			unique       bool
		}{
			{"uk_minimax_voice_id", "voice_id", true},
			{"idx_minimax_voice_created_at", "created_at", false},
			{"idx_minimax_voice_type", "type", false},
			{"idx_minimax_voice_operator_id", "operator_id", false},
		} {
			kind := "INDEX"
			if index.unique {
				kind = "UNIQUE INDEX"
			}
			if err := db.Exec("CREATE "+kind+" ? ON ? (?)", clause.Column{Name: index.name}, legacyTable, col(index.column)).Error; err != nil {
				t.Fatalf("create legacy index (%s): %v", flavor, err)
			}
		}
	}
	for _, voiceId := range voiceIds {
		if err := db.Exec(
			"INSERT INTO ? (?, ?, ?, ?, ?, ?) VALUES (?, 'created', ?, 'admin', 1700000000, 1700000000)",
			legacyTable, col("voice_id"), col("type"), col("allowed"), col("operator_kind"), col("created_at"), col("updated_at"),
			voiceId, true,
		).Error; err != nil {
			t.Fatalf("seed legacy voice row (%s): %v", flavor, err)
		}
	}
}

// runVoiceRollbackMerge 模拟「升级 → 回滚旧版本重建 minimax_voices 并写入 →
// 再次升级」的完整流程：两表并存时按 voice_id 去重合并、主键重新分配、旧表删除。
func runVoiceRollbackMerge(t *testing.T, dsn, flavor string) {
	t.Helper()

	db, err := openE2EDB(dsn, flavor)
	if err != nil {
		t.Fatalf("open %s: %v", flavor, err)
	}
	dropAllTables(t, db, flavor)
	// 首次升级：旧表整表重命名为 voices，voice-shared 保留。
	createE2ELegacyMinimaxVoicesTable(t, db, flavor, []string{legacySharedVoiceId})

	t.Setenv("SQL_DSN", dsn)
	oldDB, oldMaster := dbstore.DB, common.IsMasterNode
	oldRedisEnabled := redis.RedisEnabled
	common.IsMasterNode = true
	redis.RedisEnabled = false
	t.Cleanup(func() {
		dbstore.DB, common.IsMasterNode = oldDB, oldMaster
		redis.RedisEnabled = oldRedisEnabled
	})
	if err := InitDB(); err != nil {
		t.Fatalf("first InitDB (legacy rename) on %s failed: %v", flavor, err)
	}

	// 回滚前 voices 已积累第二条记录，占用旧表重建后将要撞上的主键。
	if err := db.Exec(
		"INSERT INTO ? (?, ?, ?, ?, ?, ?) VALUES (?, 'created', ?, 'admin', 1, 1)",
		clause.Table{Name: "voices"}, clause.Column{Name: "voice_id"}, clause.Column{Name: "type"}, clause.Column{Name: "allowed"},
		clause.Column{Name: "operator_kind"}, clause.Column{Name: "created_at"}, clause.Column{Name: "updated_at"},
		legacyFillerVoiceId, true,
	).Error; err != nil {
		t.Fatalf("seed filler voices row (%s): %v", flavor, err)
	}

	// 回滚窗口：旧版本重新建表写入。voice-shared 与 voices 重复，voice-rollback 为新增。
	createE2ELegacyMinimaxVoicesTable(t, db, flavor, []string{legacySharedVoiceId, legacyRollbackVoiceId})

	// 再次升级：每次启动的处理把旧表并入 voices 之后删除旧表，两侧数据均保留。
	if err := runStartupMigration(); err != nil {
		t.Fatalf("second upgrade after rollback on %s failed: %v", flavor, err)
	}
	if db.Migrator().HasTable("minimax_voices") {
		t.Fatalf("legacy table should be dropped after merge (%s)", flavor)
	}
	var cnt int64
	if err := db.Table("voices").Count(&cnt).Error; err != nil {
		t.Fatalf("count voices: %v", err)
	}
	if cnt != 3 {
		t.Fatalf("voices row count = %d, want 3 (duplicate skipped, rollback row merged)", cnt)
	}
	var rollbackId int64
	if err := db.Raw("SELECT ? FROM ? WHERE ? = ?", clause.Column{Name: "id"}, clause.Table{Name: "voices"}, clause.Column{Name: "voice_id"}, legacyRollbackVoiceId).Scan(&rollbackId).Error; err != nil || rollbackId <= 2 {
		t.Fatalf("rollback voice should survive merge with a fresh primary key: id=%d err=%v", rollbackId, err)
	}
	var sharedCount int64
	if err := db.Raw("SELECT COUNT(1) FROM ? WHERE ? = ?", clause.Table{Name: "voices"}, clause.Column{Name: "voice_id"}, legacySharedVoiceId).Scan(&sharedCount).Error; err != nil || sharedCount != 1 {
		t.Fatalf("shared voice should exist exactly once: count=%d err=%v", sharedCount, err)
	}

	// 幂等：与重启后 InitDB 相同的迁移与每次启动的处理再执行一遍，不报错。
	if err := runStartupMigration(); err != nil {
		t.Fatalf("third startup migration run must be idempotent: %v", err)
	}
}

// e2eColumnType 读回 tableName.columnName 在库里的数据类型。
func e2eColumnType(t *testing.T, db *gorm.DB, tableName, columnName string) string {
	t.Helper()

	var dataType string
	err := db.Raw(
		`SELECT data_type FROM information_schema.columns WHERE table_name = ? AND column_name = ?`,
		tableName, columnName,
	).Row().Scan(&dataType)
	if err != nil {
		t.Fatalf("read %s.%s type: %v", tableName, columnName, err)
	}
	return dataType
}

func TestE2ELegacyUpgradeMySQL(t *testing.T) {
	dsn := os.Getenv("E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("E2E_MYSQL_DSN not set")
	}
	runLegacyUpgrade(t, dsn, "mysql")
}

func TestE2EFreshInstallMySQL(t *testing.T) {
	dsn := os.Getenv("E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("E2E_MYSQL_DSN not set")
	}
	runFreshInstall(t, dsn, "mysql")
}

func TestE2ELegacyUpgradePostgreSQL(t *testing.T) {
	dsn := os.Getenv("E2E_PG_DSN")
	if dsn == "" {
		t.Skip("E2E_PG_DSN not set")
	}
	runLegacyUpgrade(t, dsn, "postgres")
}

func TestE2EFreshInstallPostgreSQL(t *testing.T) {
	dsn := os.Getenv("E2E_PG_DSN")
	if dsn == "" {
		t.Skip("E2E_PG_DSN not set")
	}
	runFreshInstall(t, dsn, "postgres")
}

func TestE2EVoiceRollbackMergeMySQL(t *testing.T) {
	dsn := os.Getenv("E2E_MYSQL_DSN")
	if dsn == "" {
		t.Skip("E2E_MYSQL_DSN not set")
	}
	runVoiceRollbackMerge(t, dsn, "mysql")
}

func TestE2EVoiceRollbackMergePostgreSQL(t *testing.T) {
	dsn := os.Getenv("E2E_PG_DSN")
	if dsn == "" {
		t.Skip("E2E_PG_DSN not set")
	}
	runVoiceRollbackMerge(t, dsn, "postgres")
}
