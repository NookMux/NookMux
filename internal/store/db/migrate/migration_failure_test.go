package dbmigrate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/topup"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/internal/store/voice"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件验证主节点的启动出错即停，以及只在 PostgreSQL 系执行的两个按库查列类型的结构处理的出错行为。
//
// 启动分两段：先经执行器迁移（对账迁移与主库轨道的数据版本 3 到 6），再执行每次启动的处理。出错的那一步让启动立即
// 返回带着这一步上下文的错误，排在它后面的步骤都不执行，整个过程不输出 SysError。各个步骤做完的事是否留在库里
// 按库不同：SQLite 上整个迁移在一个写事务里，迁移里出错时对账迁移与数据版本已经做的事连同版本行一起回滚，每次启动
// 的处理在迁移提交之后才执行、逐条自动提交；网络数据库上对账迁移按模型提交、数据版本按批提交，出错之前提交了的
// 留在库里。本文件的底座是内存 SQLite 库上的存量库：按当前模型建出全部表，不带版本表。
//
// migration_failure_live_test.go 在真实库上验证同一条启动路径，并共用这里的故障注入、存量夹具与断言。

// runStartupMigration 执行主节点启动时的两段处理：先迁移（日志库与主库同库时两条轨道都在这一次迁移里），再执行
// 每次启动的处理。它作用于 dbstore.DB，与 InitDB 打开连接之后做的事情相同。
func runStartupMigration() error {
	if err := migrateStartupDatabase(context.Background()); err != nil {
		return err
	}
	return processEveryStart()
}

// openStartupFailureTestDB 打开一个内存 SQLite 库当作主库并交给 dbstore.DB，让进程以主节点
// 身份启动；连接池只有一个连接，内存库与挂在连接上的列目录对每条语句都可见。migrated 为
// true 时先按当前模型建好全部表：库里没有版本表，是一个存量库。测试结束后关闭并复原。
func openStartupFailureTestDB(t *testing.T, migrated bool) *gorm.DB {
	t.Helper()

	handle, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 主库失败: %v", err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取 SQLite 连接池失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if migrated {
		if err := handle.AutoMigrate(mainDBModels()...); err != nil {
			t.Fatalf("按当前模型建表失败: %v", err)
		}
	}

	previousDB, previousLogDB, isMaster := dbstore.DB, dbstore.LOG_DB, common.IsMasterNode
	mainHandle := copyTestHandle(handle)
	dbstore.DB, dbstore.LOG_DB, common.IsMasterNode = mainHandle, mainHandle, true
	t.Cleanup(func() {
		dbstore.DB, dbstore.LOG_DB, common.IsMasterNode = previousDB, previousLogDB, isMaster
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接池失败: %v", err)
		}
	})
	return handle
}

// bindMainHandleAsPostgreSQL 给 dbstore.DB 换绑 PostgreSQL 方言，连接仍是内存 SQLite。只在 PostgreSQL
// 系上执行的迁移步骤按句柄的方言家族取舍，用例借此在 SQLite 上走到这些步骤内部的分支。这样换绑过的句柄不能
// 交给执行器：执行器按句柄的种类选择取锁与执行的方式，会去执行 PostgreSQL 的语句。
func bindMainHandleAsPostgreSQL() {
	dbstore.DB = dbstore.NewHandle(dbstore.DB.DB, dialect.PostgreSQL)
}

// execStatement 是一条语句与它的参数。
type execStatement struct {
	sql  string
	vars []any
}

// execStatements 依次执行不带回结果的语句。
func execStatements(t *testing.T, handle *gorm.DB, statements ...execStatement) {
	t.Helper()

	for _, statement := range statements {
		if err := handle.Exec(statement.sql, statement.vars...).Error; err != nil {
			t.Fatalf("执行 %q 失败: %v", statement.sql, err)
		}
	}
}

// attachColumnCatalog 给 SQLite 库挂上一份 information_schema.columns 形状的列目录：按库查列
// 类型的迁移步骤从这里读到列的类型，得以走到判断之后的 ALTER。
func attachColumnCatalog(t *testing.T, handle *gorm.DB) {
	t.Helper()

	execStatements(t, handle,
		execStatement{sql: "ATTACH DATABASE ':memory:' AS ?", vars: []any{clause.Table{Name: "information_schema"}}},
		execStatement{
			sql: "CREATE TABLE ? (?, ?, ?)",
			vars: []any{
				clause.Table{Name: "information_schema.columns"},
				clause.Column{Name: "table_name"}, clause.Column{Name: "column_name"}, clause.Column{Name: "data_type"},
			},
		},
	)
}

// seedColumnCatalog 在列目录里登记 tableName.columnName 的数据类型。
func seedColumnCatalog(t *testing.T, handle *gorm.DB, tableName, columnName, dataType string) {
	t.Helper()

	if err := handle.Exec(
		"INSERT INTO ? (?, ?, ?) VALUES (?, ?, ?)",
		clause.Table{Name: "information_schema.columns"},
		clause.Column{Name: "table_name"}, clause.Column{Name: "column_name"}, clause.Column{Name: "data_type"},
		tableName, columnName, dataType,
	).Error; err != nil {
		t.Fatalf("登记列 %s.%s 的类型失败: %v", tableName, columnName, err)
	}
}

// captureMigrateSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。切换与复原前
// 都先排空后台任务，后台协程不会写到换进换出的写入端。
func captureMigrateSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	runtime.WaitRelayTasks()
	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		gin.DefaultErrorWriter = previous
	})
	return &buffer
}

// assertNoSysError 断言 errorLog 里没有 SysError 输出。
func assertNoSysError(t *testing.T, errorLog *bytes.Buffer) {
	t.Helper()

	if got := errorLog.String(); got != "" {
		t.Errorf("不应输出 SysError, 得到: %q", got)
	}
}

// failUpdatesOfTable 让 handle 上对 table 的每一条更新语句都带着 injected 失败，返回解除注入
// 的函数。
func failUpdatesOfTable(t *testing.T, handle *gorm.DB, table string, injected error) func() {
	t.Helper()

	const callback = "test:fail_updates_of_table"
	if err := handle.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
	}
}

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

// requireErrorContains 断言 err 非 nil，错误信息里含有 wants 里的每一段。
func requireErrorContains(t *testing.T, err error, wants ...string) {
	t.Helper()

	if err == nil {
		t.Fatalf("没有返回错误, want 含 %q 的错误", wants)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息 %q 里没有 %q", err, want)
		}
	}
}

// requireWrapped 断言 err 里带着底层返回的原因。
func requireWrapped(t *testing.T, err error) {
	t.Helper()

	if errors.Unwrap(err) == nil {
		t.Errorf("错误 %q 里没有带上底层的原因", err)
	}
}

// optionRowExists 报告 options 表里是否还有 key 这一行。
func optionRowExists(t *testing.T, handle *gorm.DB, key string) bool {
	t.Helper()

	var count int64
	if err := handle.Model(&optionstore.Option{}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).
		Count(&count).Error; err != nil {
		t.Fatalf("查询配置行 %s 失败: %v", key, err)
	}
	return count > 0
}

// TestColumnTypeMigrationsAreNoOpOutsidePostgreSQL 按库查列类型的两个结构处理只在 PostgreSQL
// 系上执行，其余数据库上直接返回。
func TestColumnTypeMigrationsAreNoOpOutsidePostgreSQL(t *testing.T) {
	openStartupFailureTestDB(t, false)

	if err := alterLegacyChannelJSONColumnsToText(dbstore.DB); err != nil {
		t.Fatalf("非 PostgreSQL 上把渠道的 JSON 列改回 text 返回错误: %v", err)
	}
	if err := alterLegacyTokenModelLimitsToText(dbstore.DB); err != nil {
		t.Fatalf("非 PostgreSQL 上把 tokens.model_limits 改为 text 返回错误: %v", err)
	}
}

// TestColumnTypeMigrationsReturnProbeError 查询列类型失败（这里是没有列目录）时，两个处理都
// 带着表名、列名与数据库返回的原因返回错误，不输出 SysError。
func TestColumnTypeMigrationsReturnProbeError(t *testing.T) {
	openStartupFailureTestDB(t, false)
	bindMainHandleAsPostgreSQL()
	errorLog := captureMigrateSysError(t)

	err := alterLegacyChannelJSONColumnsToText(dbstore.DB)
	requireErrorContains(t, err, "channels.other")
	requireWrapped(t, err)

	err = alterLegacyTokenModelLimitsToText(dbstore.DB)
	requireErrorContains(t, err, "tokens.model_limits")
	requireWrapped(t, err)

	assertNoSysError(t, errorLog)
}

// TestColumnTypeMigrationsSkipMissingColumn 表或列尚不存在时列目录里查不到这一行，两个处理
// 都不算出错。
func TestColumnTypeMigrationsSkipMissingColumn(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	attachColumnCatalog(t, handle)
	bindMainHandleAsPostgreSQL()

	if _, err := columnDataType(handle, "channels", "setting"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("列目录里没有 channels.setting 时 columnDataType 返回 %v, want sql.ErrNoRows", err)
	}
	if err := alterChannelColumnToTextIfJSON(handle, "channels", "setting"); err != nil {
		t.Fatalf("channels.setting 尚不存在时 alterChannelColumnToTextIfJSON 返回错误: %v", err)
	}
	if err := alterLegacyTokenModelLimitsToText(dbstore.DB); err != nil {
		t.Fatalf("tokens.model_limits 尚不存在时把 tokens.model_limits 改为 text 返回错误: %v", err)
	}
}

// TestAlterChannelColumnToTextIfJSONReturnsAlterError 列是 json、ALTER 被数据库拒绝时，返回
// 带着表名、列名与数据库原因的错误，不输出 SysError。
func TestAlterChannelColumnToTextIfJSONReturnsAlterError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	execStatements(t, handle, execStatement{
		sql:  "CREATE TABLE ? (? integer PRIMARY KEY, ? text)",
		vars: []any{clause.Table{Name: "channels"}, clause.Column{Name: "id"}, clause.Column{Name: "setting"}},
	})
	attachColumnCatalog(t, handle)
	seedColumnCatalog(t, handle, "channels", "setting", "json")
	errorLog := captureMigrateSysError(t)

	// SQLite 不支持改列类型的 ALTER 语句，语句被数据库拒绝。
	err := alterChannelColumnToTextIfJSON(handle, "channels", "setting")

	requireErrorContains(t, err, "channels.setting", "from JSON to TEXT")
	requireWrapped(t, err)
	assertNoSysError(t, errorLog)
}

// TestAlterChannelColumnToTextIfJSONConvertsEveryJSONType 列目录把列报成 json、jsonb（大小写
// 写法不论）时都发出改列类型的 ALTER：PostgreSQL 系的 information_schema 对 jsonb 报出的
// data_type 就是 jsonb，金仓把 json 也存成 jsonb。
func TestAlterChannelColumnToTextIfJSONConvertsEveryJSONType(t *testing.T) {
	const alter = "ALTER TABLE `channels` ALTER COLUMN `setting` TYPE text USING `setting`::text"
	for _, dataType := range []string{"json", "jsonb", "JSONB"} {
		t.Run(dataType, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, false)
			execStatements(t, handle, execStatement{
				sql:  "CREATE TABLE ? (? integer PRIMARY KEY, ? text)",
				vars: []any{clause.Table{Name: "channels"}, clause.Column{Name: "id"}, clause.Column{Name: "setting"}},
			})
			attachColumnCatalog(t, handle)
			seedColumnCatalog(t, handle, "channels", "setting", dataType)
			statements := recordRawStatements(t, handle)

			// SQLite 不支持改列类型的 ALTER 语句，语句被数据库拒绝。
			err := alterChannelColumnToTextIfJSON(handle, "channels", "setting")

			requireErrorContains(t, err, "channels.setting", "from JSON to TEXT")
			requireWrapped(t, err)
			if got := statements(); !slices.Equal(got, []string{alter}) {
				t.Errorf("发出的语句 = %q, want [%s]", got, alter)
			}
		})
	}
}

// TestAlterChannelColumnToTextIfJSONLeavesTextColumn 列已经是 text 时没有可转换的对象：不报
// 错、不发出任何语句。
func TestAlterChannelColumnToTextIfJSONLeavesTextColumn(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	execStatements(t, handle, execStatement{
		sql:  "CREATE TABLE ? (? integer PRIMARY KEY, ? text)",
		vars: []any{clause.Table{Name: "channels"}, clause.Column{Name: "id"}, clause.Column{Name: "setting"}},
	})
	attachColumnCatalog(t, handle)
	seedColumnCatalog(t, handle, "channels", "setting", "text")
	statements := recordRawStatements(t, handle)

	if err := alterChannelColumnToTextIfJSON(handle, "channels", "setting"); err != nil {
		t.Fatalf("列已是 text 时 alterChannelColumnToTextIfJSON 返回错误: %v", err)
	}
	if got := statements(); len(got) != 0 {
		t.Errorf("列已是 text 时发出了语句 %q, want 没有语句", got)
	}
}

// TestAlterChannelColumnToTextIfJSONReturnsUserDefinedProbeError 列目录把列报成用户自定义类型
// 时还要再查一次列的实际类型名；这次查询失败同样带着表名、列名返回错误。
func TestAlterChannelColumnToTextIfJSONReturnsUserDefinedProbeError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	attachColumnCatalog(t, handle)
	seedColumnCatalog(t, handle, "channels", "other", "USER-DEFINED")
	errorLog := captureMigrateSysError(t)

	err := alterChannelColumnToTextIfJSON(handle, "channels", "other")

	requireErrorContains(t, err, "channels.other")
	requireWrapped(t, err)
	assertNoSysError(t, errorLog)
}

// TestAlterLegacyTokenModelLimitsToTextReturnsAlterError 列还是 varchar、ALTER 被数据库拒绝时，
// 返回带着列名与数据库原因的错误，不输出 SysError。
func TestAlterLegacyTokenModelLimitsToTextReturnsAlterError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	execStatements(t, handle, execStatement{
		sql:  "CREATE TABLE ? (? integer PRIMARY KEY, ? text)",
		vars: []any{clause.Table{Name: "tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "model_limits"}},
	})
	attachColumnCatalog(t, handle)
	seedColumnCatalog(t, handle, "tokens", "model_limits", "character varying")
	bindMainHandleAsPostgreSQL()
	errorLog := captureMigrateSysError(t)

	// SQLite 不支持改列类型的 ALTER 语句，语句被数据库拒绝。
	err := alterLegacyTokenModelLimitsToText(dbstore.DB)

	requireErrorContains(t, err, "tokens.model_limits", "to text")
	requireWrapped(t, err)
	assertNoSysError(t, errorLog)
}

// TestReconcileLegacyStopsWhenChannelColumnProbeFails 对账迁移在查列类型这一步出错时立即返回，
// 排在它后面的结构处理与 AutoMigrate 都不执行，也不输出 SysError。
func TestReconcileLegacyStopsWhenChannelColumnProbeFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	bindMainHandleAsPostgreSQL()
	errorLog := captureMigrateSysError(t)

	err := reconcileLegacyMain(newTestContext(dbstore.DB, dbstore.DB))

	requireErrorContains(t, err, "把渠道的 JSON 列改回 text", "channels.other")
	for _, model := range []any{&voicestore.Voice{}, &userstore.User{}} {
		if handle.Migrator().HasTable(model) {
			t.Errorf("对账迁移在查列类型这一步终止，AutoMigrate 却建出了 %T", model)
		}
	}
	assertNoSysError(t, errorLog)
}

// legacyMinimaxVoice 是旧表 minimax_voices 的一行：列与 voicestore.Voice 相同。旧表上的索引从简，
// 合并这一步只搬数据。
type legacyMinimaxVoice struct {
	Id           int64  `gorm:"primaryKey;autoIncrement"`
	CreatedAt    int64  `gorm:"bigint"`
	UpdatedAt    int64  `gorm:"bigint"`
	Type         string `gorm:"type:varchar(16);not null"`
	OperatorId   int    `gorm:"column:operator_id"`
	OperatorKind string `gorm:"type:varchar(16)"`
	VoiceId      string `gorm:"type:varchar(256);column:voice_id;not null"`
	QuotaCost    int    `gorm:"bigint;default:0"`
	RedirectId   string `gorm:"type:varchar(256)"`
	Allowed      bool   `gorm:"default:false"`
	Remark       string `gorm:"type:varchar(255)"`
}

func (legacyMinimaxVoice) TableName() string { return legacyMinimaxVoicesTable }

// legacyStoredImage 是旧表 stored_images 的一行：列与 storedmediastore.StoredMedia 相同，只是
// 还没有 media_type。
type legacyStoredImage struct {
	Id        string                     `gorm:"primaryKey;type:varchar(64)"`
	UserId    int                        `gorm:"column:user_id"`
	ChannelId int                        `gorm:"column:channel_id"`
	CreatedAt int64                      `gorm:"bigint"`
	MimeType  string                     `gorm:"type:varchar(255);default:''"`
	SizeBytes int                        `gorm:"default:0"`
	Sha256    string                     `gorm:"type:char(64)"`
	Data      storedmediastore.LargeBlob `gorm:"not null"`
}

func (legacyStoredImage) TableName() string { return legacyStoredImagesTable }

// startupLegacyEmail 是待归一的邮箱：用户 startupLegacyUser 的邮箱，归一之后是 startup@example.com。
const startupLegacyEmail = "Startup@Example.com"

// 待迁移状态里各步骤要处理的行：业务键与配置键，断言时按它们读回这一行。
const (
	startupVoiceId        = "startup-step-voice"
	startupMediaId        = "startup-step-image"
	startupLegacyUser     = "startup-step-legacy"
	startupEmptyTokenUser = "startup-step-empty-token"
	startupSidebarUser    = "startup-step-sidebar"
	startupChannelName    = "startup-step-multimodal"

	// startupLegacyTokenKey 是迁移之前写入的令牌 key：不带密钥前缀。
	startupLegacyTokenKey = "StartupStepLegacyKeyWithoutPrefix012345678901"

	startupOAuthOptionKey        = "TelegramOAuthEnabled"
	startupRemovedOptionKey      = "WeChatServerToken"
	startupTokenSettingOptionKey = "token_setting.max_user_tokens"
	startupChatOptionKey         = "Chats"
)

// createStartupOptionRow 以 map 行写入一行配置。
func createStartupOptionRow(t *testing.T, handle *gorm.DB, key, value string) {
	t.Helper()

	if err := handle.Model(&optionstore.Option{}).Create(map[string]any{"key": key, "value": value}).Error; err != nil {
		t.Fatalf("写入配置行 %s 失败: %v", key, err)
	}
}

// legacyColumnType 是一个要恢复成旧版类型的列：列名与旧版的数据类型。
type legacyColumnType struct {
	name     string
	dataType string
}

// replaceColumnType 把 tableName.columnName 换成 dataType 的可空列，等价于存量实例里这一列
// 还是旧版类型。
func replaceColumnType(t *testing.T, handle *gorm.DB, tableName string, column legacyColumnType) {
	t.Helper()

	if err := handle.Exec(fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", tableName, column.name)).Error; err != nil {
		t.Fatalf("删除 %s.%s 失败: %v", tableName, column.name, err)
	}
	if err := handle.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tableName, column.name, column.dataType)).Error; err != nil {
		t.Fatalf("把 %s.%s 加回成 %s 失败: %v", tableName, column.name, column.dataType, err)
	}
}

// cleansLegacyUniqueIndexes 报告 kind 这个数据库的对账迁移是否清理旧版唯一索引：PostgreSQL 系与 SQLite 清理，
// MySQL 与达梦不清理。
func cleansLegacyUniqueIndexes(kind dialect.Kind) bool {
	return kind == dialect.SQLite || dbstore.NewHandle(nil, kind).Dialect.Family() == dialect.FamilyPostgreSQL
}

// isTextColumn 报告 tableName.columnName 在库里的类型是不是 text。
func isTextColumn(t *testing.T, handle *gorm.DB, tableName, columnName string) bool {
	t.Helper()

	return strings.EqualFold(columnTypeOf(t, handle, tableName, columnName), "text")
}

// seedStartupStepsPending 在已经按当前模型建好表的存量库 handle 上恢复出升级之前的样子，启动里
// 迁移与每次启动的处理中的各个步骤都还有活要干：
//   - 清理清单涉及的四张表上留着旧版唯一索引（只在清理它们的数据库上准备）；
//   - PostgreSQL 系上渠道的 other 列是 json、tokens.model_limits 是 varchar(1024)；
//   - 旧表 minimax_voices 里有一行 voices 没有的音色；
//   - users 多 discord_id、telegram_id 两列，custom_oauth_providers、user_oauth_bindings 两张表还在；
//   - quota_data 多三列缓存统计；
//   - 一个邮箱还不是规范形式的用户，一把不带密钥前缀的令牌，一个 access_token 为空串的用户，
//     旧表 stored_images 里的一行；
//   - 聊天广场、token_setting.max_user_tokens、Telegram 登录、微信登录留在 options 表的配置行，
//     以小写旧写法存着的倍率与价格配置，设置里还留着 image_auto_convert_to_url 的渠道，setting
//     里还留着 sidebar_modules 的用户。
//
// 另外删掉一张应用表 top_ups：对账迁移里的 AutoMigrate 有没有执行，看它有没有被建回来。
func seedStartupStepsPending(t *testing.T, handle *gorm.DB) {
	t.Helper()

	kind := dbstore.DB.Kind()
	if cleansLegacyUniqueIndexes(kind) {
		seedLegacyUniqueIndexesOnBootDB(t, handle)
	}
	if dbstore.DB.Dialect.Family() == dialect.FamilyPostgreSQL {
		replaceColumnType(t, handle, "channels", legacyColumnType{name: "other", dataType: "json"})
		replaceColumnType(t, handle, "tokens", legacyColumnType{name: "model_limits", dataType: "varchar(1024)"})
	}
	if err := handle.AutoMigrate(
		&legacyMinimaxVoice{}, &legacyOAuthUser{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{},
		&legacyCacheStatsQuotaData{}, &legacyStoredImage{},
	); err != nil {
		t.Fatalf("建旧版本的结构失败: %v", err)
	}
	if err := handle.Create(&legacyMinimaxVoice{
		CreatedAt: 1700000000, UpdatedAt: 1700000000, Type: voicestore.VoiceTypeCreated, OperatorKind: "admin",
		VoiceId: startupVoiceId, Allowed: true, Remark: "旧版音色",
	}).Error; err != nil {
		t.Fatalf("写入旧表 minimax_voices 失败: %v", err)
	}
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": startupLegacyUser, "password": "placeholder", "role": 1, "status": 1,
		"email": startupLegacyEmail, "discord_id": "discord-legacy", "telegram_id": "telegram-legacy",
	})
	insertLegacyRow(t, handle, "custom_oauth_providers", map[string]any{"slug": "legacy-provider", "client_id": "client-legacy"})
	insertLegacyRow(t, handle, "user_oauth_bindings", map[string]any{
		"user_id": 1, "provider_id": 1, "provider_user_id": "provider-user-legacy",
	})
	insertLegacyQuotaDataRow(t, handle)
	if err := handle.Create(&legacyStoredImage{
		Id: startupMediaId, UserId: 7, ChannelId: 3, CreatedAt: 1700000000,
		MimeType: "application/octet-stream", SizeBytes: 10, Sha256: strings.Repeat("a", 64),
		Data: storedmediastore.LargeBlob("startup-step-bytes"),
	}).Error; err != nil {
		t.Fatalf("写入旧表 stored_images 失败: %v", err)
	}

	if err := handle.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id": 1, "key": startupLegacyTokenKey, "name": "legacy", "status": 1,
		"expired_time": -1, "created_time": 1793160000, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入不带前缀的令牌失败: %v", err)
	}
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": startupEmptyTokenUser, "password": "placeholder", "access_token": "",
	})
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": startupSidebarUser, "password": "placeholder",
		"setting": `{"sidebar_modules":["chat"],"theme":"dark"}`,
	})
	if err := handle.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "name": startupChannelName, "settings": `{"image_auto_convert_to_url":true}`,
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	for _, key := range []string{startupOAuthOptionKey, startupRemovedOptionKey, startupChatOptionKey, startupTokenSettingOptionKey, "modelPrice", "modelRatio"} {
		createStartupOptionRow(t, handle, key, `{"startup-step":1}`)
	}

	if err := handle.Migrator().DropTable(&topupstore.TopUp{}); err != nil {
		t.Fatalf("删除表 top_ups 失败: %v", err)
	}
}

// userStringColumnOf 读回用户（含软删行）username 的 column，NULL 返回 nil。
func userStringColumnOf(t *testing.T, handle *gorm.DB, username, column string) *string {
	t.Helper()

	rows, err := handle.Unscoped().Model(&userstore.User{}).Select(column).
		Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Rows()
	if err != nil {
		t.Fatalf("读回用户 %s 的 %s 失败: %v", username, column, err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("用户 %s 不存在", username)
	}
	var value *string
	if err := rows.Scan(&value); err != nil {
		t.Fatalf("读回用户 %s 的 %s 失败: %v", username, column, err)
	}
	return value
}

// channelSettingsOf 读回名为 startupChannelName 的渠道的设置。
func channelSettingsOf(t *testing.T, handle *gorm.DB) string {
	t.Helper()

	var settings []string
	if err := handle.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: startupChannelName}).
		Pluck("settings", &settings).Error; err != nil {
		t.Fatalf("读回渠道 %s 的设置失败: %v", startupChannelName, err)
	}
	if len(settings) != 1 {
		t.Fatalf("名为 %s 的渠道有 %d 个, want 1", startupChannelName, len(settings))
	}
	return settings[0]
}

// startupTokenKey 读回那把待迁移的令牌现在的 key：补上密钥前缀之前或之后。
func startupTokenKey(t *testing.T, handle *gorm.DB) string {
	t.Helper()

	var stored []string
	if err := handle.Model(&tokenstore.Token{}).
		Where(clause.IN{Column: clause.Column{Name: "key"}, Values: []any{startupLegacyTokenKey, "sk-" + startupLegacyTokenKey}}).
		Pluck("key", &stored).Error; err != nil {
		t.Fatalf("读回令牌 key 失败: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("待迁移的令牌有 %d 把, want 1", len(stored))
	}
	return stored[0]
}

// storedOptionKeys 读回 options 表里各行的物理键名。不区分 key 大小写的库上仅大小写不同的两种写法
// 是同一行，按 key 等值查询分不出存的是哪一种写法，所以按读回的物理键名判定。
func storedOptionKeys(t *testing.T, handle *gorm.DB) map[string]bool {
	t.Helper()

	var stored []string
	if err := handle.Model(&optionstore.Option{}).Pluck("key", &stored).Error; err != nil {
		t.Fatalf("读回 options 表的键名失败: %v", err)
	}
	present := make(map[string]bool, len(stored))
	for _, key := range stored {
		present[key] = true
	}
	return present
}

// failOptionRowDeletion 让按键删除 options 表里 key 这一行的语句带着 injected 失败，返回解除注入
// 的函数。删除语句的条件是 key 列的等值比较，或是含有这个键的 IN 列表（一次删除多个配置行的写法），
// 按条件判定删的是哪一行。
func failOptionRowDeletion(t *testing.T, handle *gorm.DB, key string, injected error) func() {
	t.Helper()

	const callback = "test:fail_option_row_deletion"
	err := handle.Callback().Delete().Before("gorm:delete").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "options" {
			return
		}
		where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
		if !ok || len(where.Exprs) != 1 {
			return
		}
		switch condition := where.Exprs[0].(type) {
		case clause.Eq:
			if value, ok := condition.Value.(string); ok && value == key {
				_ = tx.AddError(injected)
			}
		case clause.IN:
			for _, item := range condition.Values {
				if value, ok := item.(string); ok && value == key {
					_ = tx.AddError(injected)
					return
				}
			}
		}
	})
	if err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Delete().Remove(callback); err != nil {
			t.Errorf("移除删除回调失败: %v", err)
		}
	}
}

// failOptionKeyRename 让改写 options 表 key 列的语句带着 injected 失败，返回解除注入的函数。
func failOptionKeyRename(t *testing.T, handle *gorm.DB, injected error) func() {
	t.Helper()

	const callback = "test:fail_option_key_rename"
	err := handle.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "options" {
			return
		}
		if values, ok := tx.Statement.Dest.(map[string]any); ok {
			if _, renamesKey := values["key"]; renamesKey {
				_ = tx.AddError(injected)
			}
		}
	})
	if err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
	}
}

// failDropColumnOfTable 让迁移器删除 table 的列的 DDL 带着 injected 失败，返回解除注入的函数。
// SQLite 删列时把表重建成 <table>__temp，其余库直接发出 ALTER TABLE ... DROP COLUMN。
func failDropColumnOfTable(t *testing.T, handle *gorm.DB, table string, injected error) func() {
	t.Helper()

	const callback = "test:fail_drop_column"
	err := handle.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		statement := strings.ToLower(tx.Statement.SQL.String())
		if strings.Contains(statement, table+"__temp") ||
			(strings.Contains(statement, "drop column") && strings.Contains(statement, table)) {
			_ = tx.AddError(injected)
		}
	})
	if err != nil {
		t.Fatalf("注册语句回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除语句回调失败: %v", err)
		}
	}
}

// failRawStatements 让 handle 上 SQL 命中 match 的原生语句带着 injected 失败，返回解除注入的函数。
// 迁移器的 DDL 与对账迁移发出的删索引语句都以原生语句执行。
func failRawStatements(t *testing.T, handle *gorm.DB, injected error, match func(sql string) bool) func() {
	t.Helper()

	const callback = "test:fail_raw_statements"
	err := handle.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		if match(tx.Statement.SQL.String()) {
			_ = tx.AddError(injected)
		}
	})
	if err != nil {
		t.Fatalf("注册语句回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除语句回调失败: %v", err)
		}
	}
}

// rejectColumnAlter 让改 table 列类型的 ALTER TABLE ... ALTER COLUMN 语句都带着 injected 失败，返回
// 解除注入的函数。语句里的表名与列名由方言引用，按去掉引用符的写法匹配。
func rejectColumnAlter(t *testing.T, handle *gorm.DB, table string, injected error) func() {
	t.Helper()

	fragment := "ALTER TABLE " + table + " ALTER COLUMN"
	return failRawStatements(t, handle, injected, func(sql string) bool {
		return strings.Contains(strings.ReplaceAll(sql, `"`, ""), fragment)
	})
}

// startupStepInject 让一个步骤出错，返回解除注入的函数。
type startupStepInject func(t *testing.T, handle *gorm.DB, injected error) func()

// startupFailCreates 让 handle 上对 table 的每一条插入语句都失败。
func startupFailCreates(table string) startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failCreatesOfTable(t, handle, table, injected)
	}
}

// startupFailUpdates 让 handle 上对 table 的每一条更新语句都失败。
func startupFailUpdates(table string) startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failUpdatesOfTable(t, handle, table, injected)
	}
}

// startupFailOptionRowDeletion 让按键删除 options 表里 key 这一行的语句失败。
func startupFailOptionRowDeletion(key string) startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failOptionRowDeletion(t, handle, key, injected)
	}
}

// startupFailDropColumn 让迁移器删除 table 的列的 DDL 失败。
func startupFailDropColumn(table string) startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failDropColumnOfTable(t, handle, table, injected)
	}
}

// startupFailKeyRename 让改写 options 表 key 列的语句失败。
func startupFailKeyRename() startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failOptionKeyRename(t, handle, injected)
	}
}

// startupFailRaw 让 SQL 命中 match 的原生语句失败。
func startupFailRaw(match func(sql string) bool) startupStepInject {
	return func(t *testing.T, handle *gorm.DB, injected error) func() {
		return failRawStatements(t, handle, injected, match)
	}
}

// startupEveryStart 是每次启动的处理里的步骤在 startupStep 上的版本号：它们不在版本表里。
const startupEveryStart = 0

// startupStep 描述启动里的一个可以出错的步骤。
type startupStep struct {
	// name 是步骤的名字，也是子测试的名字。
	name string
	// version 是步骤所属的版本号；每次启动的处理不在版本表里，取 startupEveryStart。
	version int
	// skip 报告在 kind 这个数据库上这一步是否有可失败的语句；为 nil 时每种数据库上都有。
	skip func(kind dialect.Kind) bool
	// inject 让这一步出错，返回解除注入的函数。
	inject startupStepInject
	// errorContext 是出错时返回的错误里必须出现的片段。
	errorContext []string
	// done 报告这一步要做的事是否已经做完。
	done func(t *testing.T, handle *gorm.DB) bool
}

// startupSteps 按执行顺序列出启动里出错即终止启动的步骤：先是对账迁移里的结构处理与主库轨道的数据版本，
// 再是每次启动的处理。
var startupSteps = []startupStep{
	{
		name:    "清理旧版唯一索引",
		version: reconcileLegacyVersion,
		skip:    func(kind dialect.Kind) bool { return !cleansLegacyUniqueIndexes(kind) },
		inject: startupFailRaw(func(sql string) bool {
			return strings.Contains(sql, "uni_prefill_groups_name") || strings.Contains(sql, "idx_prefill_groups_name")
		}),
		errorContext: []string{"清理旧版唯一索引"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			for _, legacy := range legacyUniqueIndexes {
				for _, name := range []string{legacy.uniqueIndex, legacy.plainIndex} {
					if handle.Migrator().HasIndex(legacy.model, name) {
						return false
					}
				}
			}
			return true
		},
	},
	{
		name:    "把渠道的 JSON 列改回 text",
		version: reconcileLegacyVersion,
		skip: func(kind dialect.Kind) bool {
			return dbstore.NewHandle(nil, kind).Dialect.Family() != dialect.FamilyPostgreSQL
		},
		inject: func(t *testing.T, handle *gorm.DB, injected error) func() {
			return rejectColumnAlter(t, handle, "channels", injected)
		},
		errorContext: []string{"把渠道的 JSON 列改回 text"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return isTextColumn(t, handle, "channels", "other")
		},
	},
	{
		name:    "把 tokens.model_limits 改为 text",
		version: reconcileLegacyVersion,
		skip: func(kind dialect.Kind) bool {
			return dbstore.NewHandle(nil, kind).Dialect.Family() != dialect.FamilyPostgreSQL
		},
		inject: func(t *testing.T, handle *gorm.DB, injected error) func() {
			return rejectColumnAlter(t, handle, "tokens", injected)
		},
		errorContext: []string{"把 tokens.model_limits 改为 text"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return isTextColumn(t, handle, "tokens", "model_limits")
		},
	},
	{
		name:         "删除已下线 OAuth 的列与表",
		version:      reconcileLegacyVersion,
		inject:       startupFailDropColumn("users"),
		errorContext: []string{"删除已下线 OAuth 的列与表"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			migrator := handle.Migrator()
			return !migrator.HasColumn(&userstore.User{}, "discord_id") &&
				!migrator.HasColumn(&userstore.User{}, "telegram_id") &&
				!migrator.HasTable("custom_oauth_providers") &&
				!migrator.HasTable("user_oauth_bindings")
		},
	},
	{
		name:         "删除 quota_data 的旧列",
		version:      reconcileLegacyVersion,
		inject:       startupFailDropColumn("quota_data"),
		errorContext: []string{"删除 quota_data 的旧列"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			for _, column := range removedQuotaDataCacheColumns {
				if handle.Migrator().HasColumn(&usedatastore.QuotaData{}, column) {
					return false
				}
			}
			return true
		},
	},
	{
		name:    "对冻结的模型结构建表、补列、补索引",
		version: reconcileLegacyVersion,
		inject: startupFailRaw(func(sql string) bool {
			statement := strings.ToUpper(strings.TrimSpace(sql))
			return strings.HasPrefix(statement, "CREATE TABLE") && strings.Contains(statement, "TOP_UPS")
		}),
		errorContext: []string{"建表、补列、补索引失败"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return handle.Migrator().HasTable(&topupstore.TopUp{})
		},
	},
	{
		name:         "邮箱归一",
		version:      3,
		inject:       startupFailUpdates("users"),
		errorContext: []string{"email normalization backfill failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			email := userStringColumnOf(t, handle, startupLegacyUser, "email")
			return email != nil && *email == "startup@example.com"
		},
	},
	{
		name:         "给令牌 key 补密钥前缀",
		version:      4,
		inject:       startupFailUpdates("tokens"),
		errorContext: []string{"migrateTokenKeyPrefixes: update id="},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return startupTokenKey(t, handle) == "sk-"+startupLegacyTokenKey
		},
	},
	{
		name:         "清理聊天广场",
		version:      5,
		inject:       startupFailOptionRowDeletion(startupChatOptionKey),
		errorContext: []string{"remove obsolete option " + startupChatOptionKey + " failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			setting := userStringColumnOf(t, handle, startupSidebarUser, "setting")
			return !optionRowExists(t, handle, startupChatOptionKey) &&
				(setting == nil || !strings.Contains(*setting, "sidebar_modules"))
		},
	},
	{
		name:         "清理第三方多模态转文本",
		version:      6,
		inject:       startupFailUpdates("channels"),
		errorContext: []string{"channel multimodal cleanup failed", "update channel"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !strings.Contains(channelSettingsOf(t, handle), `"image_auto_convert_to_url":`)
		},
	},
	{
		name:         "合并旧表 minimax_voices",
		version:      startupEveryStart,
		inject:       startupFailCreates("voices"),
		errorContext: []string{"写入 voices 失败（来自 minimax_voices）"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !handle.Migrator().HasTable(legacyMinimaxVoicesTable)
		},
	},
	{
		name:         "清理空字符串的 access_token",
		version:      startupEveryStart,
		inject:       startupFailUpdates("users"),
		errorContext: []string{"clean up empty access tokens"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return userStringColumnOf(t, handle, startupEmptyTokenUser, "access_token") == nil
		},
	},
	{
		name:         "合并旧表 stored_images",
		version:      startupEveryStart,
		inject:       startupFailCreates("stored_media"),
		errorContext: []string{"写入 stored_media 失败（来自 " + legacyStoredImagesTable + "）"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !handle.Migrator().HasTable(legacyStoredImagesTable)
		},
	},
	{
		name:         "清理 token_setting.max_user_tokens",
		version:      startupEveryStart,
		inject:       startupFailOptionRowDeletion(startupTokenSettingOptionKey),
		errorContext: []string{"remove obsolete option " + startupTokenSettingOptionKey + " failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !optionRowExists(t, handle, startupTokenSettingOptionKey)
		},
	},
	{
		name:         "把倍率与价格配置的旧键名归到规范键",
		version:      startupEveryStart,
		inject:       startupFailKeyRename(),
		errorContext: []string{"rename option modelPrice to ModelPrice failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			present := storedOptionKeys(t, handle)
			return !present["modelPrice"] && !present["modelRatio"]
		},
	},
	{
		name:         "清理已下线功能的配置行",
		version:      startupEveryStart,
		inject:       startupFailOptionRowDeletion(startupRemovedOptionKey),
		errorContext: []string{"remove obsolete options failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			present := storedOptionKeys(t, handle)
			return !present[startupRemovedOptionKey] && !present[startupOAuthOptionKey]
		},
	},
}

// startupStepSkipped 报告 index 这一步在 kind 这个数据库上是否没有可失败的语句。
func startupStepSkipped(index int, kind dialect.Kind) bool {
	skip := startupSteps[index].skip
	return skip != nil && skip(kind)
}

// startupVersionRows 给出 main 轨道上版本号小于 version 的各行的期望。
func startupVersionRows(version int) []wantApplied {
	rows := []wantApplied{baselineVersionRow, initVersionRow}
	for _, row := range appliedVersionRows(dbschema.TrackMain) {
		if row.version < version {
			rows = append(rows, row)
		}
	}
	return rows
}

// assertStartupVersionRowsAfterFailure 断言启动在 failing 这一步出错之后版本表里的版本行。
//
// 在迁移里出错时：SQLite 上整个迁移已经回滚，库里没有版本表；网络数据库上基线行、版本 1 的行与排在出错版本
// 前面的版本的行已经写入，日志库轨道还没有处理。在每次启动的处理里出错时，两条轨道都已经迁移完成。
func assertStartupVersionRowsAfterFailure(t *testing.T, handle *gorm.DB, failing startupStep) {
	t.Helper()

	kind := dbstore.DB.Kind()
	target := dbstore.DB
	version := failing.version
	if version == startupEveryStart {
		assertVersionRows(t, target, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
		assertVersionRows(t, target, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
		return
	}
	if kind == dialect.SQLite {
		assertNoVersionTable(t, target, dbschema.TrackMain)
		return
	}
	assertVersionRows(t, target, dbschema.TrackMain, kind, startupVersionRows(version))
	assertVersionRows(t, target, dbschema.TrackLog, kind, nil)
}

// assertStartupStepsStopAtFailure 在备好待迁移状态（seedStartupStepsPending）的存量库 handle 上让
// startupSteps 里的步骤依次出错，每一轮只让一步出错：
//   - 启动带着这一步的上下文返回错误，整个过程不输出 SysError；
//   - 这一步与排在它后面的步骤都没有完成；
//   - 排在它前面的步骤：出错的一步在迁移里时，SQLite 上整个迁移已经回滚、它们做成的事都不在库里，
//     网络数据库上它们已经提交、都已完成；出错的一步在每次启动的处理里时，迁移已经完成，前面的步骤也都已完成；
//   - 版本行与上面的结论一致，见 assertStartupVersionRowsAfterFailure。
//
// 每一轮出错之后启动都停在这一步，下一轮排除这一步的故障、改让下一步出错，启动接着把上一步做完。
// 全部轮次之后排除故障再启动一次，启动走完：各个步骤都已完成，删掉的那张表也被建回来。
func assertStartupStepsStopAtFailure(t *testing.T, handle *gorm.DB) {
	t.Helper()

	kind := dbstore.DB.Kind()
	sqlite := kind == dialect.SQLite
	errorLog := captureMigrateSysError(t)
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	for index, failing := range startupSteps {
		if startupStepSkipped(index, kind) {
			continue
		}
		if stop != nil {
			stop()
		}
		t.Run(failing.name, func(t *testing.T) {
			injected := errors.New("注入的" + failing.name + "失败")
			stop = failing.inject(t, handle, injected)

			err := runStartupMigration()

			if !errors.Is(err, injected) {
				t.Fatalf("%s出错时启动返回 %v, want 包装 %v 的错误", failing.name, err, injected)
			}
			requireErrorContains(t, err, failing.errorContext...)
			for i, step := range startupSteps {
				if startupStepSkipped(i, kind) {
					continue
				}
				done := step.done(t, handle)
				inMigration := failing.version != startupEveryStart
				switch {
				case i >= index && done:
					t.Errorf("启动在%s这一步终止，%s不应已经完成", failing.name, step.name)
				case i < index && !done && !(inMigration && sqlite):
					t.Errorf("启动在%s这一步终止，排在它前面的%s应当已经完成", failing.name, step.name)
				case i < index && done && inMigration && sqlite:
					t.Errorf("启动在迁移的%s这一步终止，整个迁移已经回滚，%s做成的事却留在了库里", failing.name, step.name)
				}
			}
			assertStartupVersionRowsAfterFailure(t, handle, failing)
			assertNoSysError(t, errorLog)
		})
	}

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除全部故障之后启动失败: %v", err)
	}
	for i, step := range startupSteps {
		if startupStepSkipped(i, kind) {
			continue
		}
		if !step.done(t, handle) {
			t.Errorf("排除全部故障之后启动走完，%s没有完成", step.name)
		}
	}
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
	assertNoSysError(t, errorLog)
}

// TestStartupStopsAtFailingStep 启动里的各个步骤依次出错时都停在那一步，见 assertStartupStepsStopAtFailure。
// SQLite 上在迁移里出错时整个迁移回滚。
func TestStartupStopsAtFailingStep(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	seedStartupStepsPending(t, handle)

	assertStartupStepsStopAtFailure(t, handle)
}

// emailBackfillStep 是 startupSteps 里的邮箱归一这一步。
var emailBackfillStep = slices.DeleteFunc(slices.Clone(startupSteps), func(step startupStep) bool {
	return step.name != "邮箱归一"
})[0]

// TestStartupStopsWhenEmailBackfillFails 存量邮箱写回失败时启动返回错误：邮箱保持原样，排在邮箱归一后面的
// 数据版本与每次启动的处理都没有执行；SQLite 上整个迁移回滚，库里没有版本表，对账迁移删掉的旧列与旧表也都在。
// 排除故障后重新启动，迁移走完：邮箱归一，聊天广场的配置行被删除，两条轨道的版本行是存量库升级之后的版本行。
func TestStartupStopsWhenEmailBackfillFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	seedStartupStepsPending(t, handle)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的邮箱写回失败")
	stop := failUpdatesOfTable(t, handle, "users", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("邮箱写回失败时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "email normalization backfill failed")
	if email := userStringColumnOf(t, handle, startupLegacyUser, "email"); email == nil || *email != startupLegacyEmail {
		t.Errorf("写回失败后邮箱 = %s, want 保持 %s", describeOptionalString(email), startupLegacyEmail)
	}
	if !optionRowExists(t, handle, startupChatOptionKey) {
		t.Error("启动在邮箱归一这一步终止，排在它后面的聊天广场清理不应删除配置行")
	}
	assertStartupVersionRowsAfterFailure(t, handle, emailBackfillStep)
	if !handle.Migrator().HasTable(legacyMinimaxVoicesTable) {
		t.Error("迁移回滚之后旧表 minimax_voices 应当还在")
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	if email := userStringColumnOf(t, handle, startupLegacyUser, "email"); email == nil || *email != "startup@example.com" {
		t.Errorf("排除故障后邮箱 = %s, want startup@example.com", describeOptionalString(email))
	}
	if optionRowExists(t, handle, startupChatOptionKey) {
		t.Error("排除故障后重新启动，聊天广场的配置行应当被删除")
	}
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackLog, dialect.SQLite, legacyRows(dbschema.TrackLog))
	assertNoSysError(t, errorLog)
}
