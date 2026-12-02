package dbmigrate

import (
	"bytes"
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

// 本文件在 SQLite 上验证启动迁移出错即停：出错时 migrateDB 立即返回错误、后面的步骤不执行，
// 也不输出 SysError。
//   - 按库查列类型的两个步骤与邮箱回填：查询列类型、ALTER、写回邮箱失败都带着出错的位置与
//     数据库返回的原因；表或列尚不存在时没有可转换的列，不算出错。
//   - AutoMigrate 前后的各个步骤依次出错（startupSteps），见 assertStartupStepsStopAtFailure。
//
// migration_failure_live_test.go 在真实库上验证同一条迁移路径，并共用这里的故障注入与断言。

// openStartupFailureTestDB 打开一个内存 SQLite 库当作主库并交给 dbstore.DB，让进程以主节点
// 身份迁移；连接池只有一个连接，内存库与挂在连接上的列目录对每条语句都可见。migrated 为
// true 时先按当前模型建好全部表。测试结束后关闭并复原。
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
// 系上执行的迁移步骤按主库句柄的方言家族取舍，用例借此在 SQLite 上走到这些步骤内部的分支。
func bindMainHandleAsPostgreSQL() {
	dbstore.DB = dbstore.NewHandle(dbstore.DB.DB, dialect.PostgreSQL)
}

// execStatements 依次执行不带回结果的语句。
func execStatements(t *testing.T, handle *gorm.DB, statements ...string) {
	t.Helper()

	for _, statement := range statements {
		if err := handle.Exec(statement).Error; err != nil {
			t.Fatalf("执行 %q 失败: %v", statement, err)
		}
	}
}

// attachColumnCatalog 给 SQLite 库挂上一份 information_schema.columns 形状的列目录：按库查列
// 类型的迁移步骤从这里读到列的类型，得以走到判断之后的 ALTER。
func attachColumnCatalog(t *testing.T, handle *gorm.DB) {
	t.Helper()

	execStatements(t, handle,
		"ATTACH DATABASE ':memory:' AS information_schema",
		"CREATE TABLE information_schema.columns (table_name text, column_name text, data_type text)",
	)
}

// seedColumnCatalog 在列目录里登记 tableName.columnName 的数据类型。
func seedColumnCatalog(t *testing.T, handle *gorm.DB, tableName, columnName, dataType string) {
	t.Helper()

	if err := handle.Exec(
		"INSERT INTO information_schema.columns (table_name, column_name, data_type) VALUES (?, ?, ?)",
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

// TestColumnTypeMigrationsAreNoOpOutsidePostgreSQL 按库查列类型的两个迁移步骤只在 PostgreSQL
// 上执行，其余数据库上直接返回。
func TestColumnTypeMigrationsAreNoOpOutsidePostgreSQL(t *testing.T) {
	openStartupFailureTestDB(t, false)

	if err := cleanupLegacyChannelJSONColumns(); err != nil {
		t.Fatalf("非 PostgreSQL 上 cleanupLegacyChannelJSONColumns 返回错误: %v", err)
	}
	if err := migrateTokenModelLimitsToText(); err != nil {
		t.Fatalf("非 PostgreSQL 上 migrateTokenModelLimitsToText 返回错误: %v", err)
	}
}

// TestColumnTypeMigrationsReturnProbeError 查询列类型失败（这里是没有列目录）时，两个步骤都
// 带着表名、列名与数据库返回的原因返回错误，不输出 SysError。
func TestColumnTypeMigrationsReturnProbeError(t *testing.T) {
	openStartupFailureTestDB(t, false)
	bindMainHandleAsPostgreSQL()
	errorLog := captureMigrateSysError(t)

	err := cleanupLegacyChannelJSONColumns()
	requireErrorContains(t, err, "channels.other")
	requireWrapped(t, err)

	err = migrateTokenModelLimitsToText()
	requireErrorContains(t, err, "tokens.model_limits")
	requireWrapped(t, err)

	assertNoSysError(t, errorLog)
}

// TestColumnTypeMigrationsSkipMissingColumn 表或列尚不存在（首次初始化）时列目录里查不到这
// 一行，两个步骤都不算出错，列由 AutoMigrate 建出。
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
	if err := migrateTokenModelLimitsToText(); err != nil {
		t.Fatalf("tokens.model_limits 尚不存在时 migrateTokenModelLimitsToText 返回错误: %v", err)
	}
}

// TestAlterChannelColumnToTextIfJSONReturnsAlterError 列是 json、ALTER 被数据库拒绝时，返回
// 带着表名、列名与数据库原因的错误，不输出 SysError。
func TestAlterChannelColumnToTextIfJSONReturnsAlterError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	execStatements(t, handle, "CREATE TABLE channels (id integer primary key, setting text)")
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
	const alter = "ALTER TABLE channels ALTER COLUMN setting TYPE text USING setting::text"
	for _, dataType := range []string{"json", "jsonb", "JSONB"} {
		t.Run(dataType, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, false)
			execStatements(t, handle, "CREATE TABLE channels (id integer primary key, setting text)")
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
	execStatements(t, handle, "CREATE TABLE channels (id integer primary key, setting text)")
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

// TestMigrateTokenModelLimitsToTextReturnsAlterError 列还是 varchar、ALTER 被数据库拒绝时，
// 返回带着列名与数据库原因的错误，不输出 SysError。
func TestMigrateTokenModelLimitsToTextReturnsAlterError(t *testing.T) {
	handle := openStartupFailureTestDB(t, false)
	execStatements(t, handle, "CREATE TABLE tokens (id integer primary key, model_limits text)")
	attachColumnCatalog(t, handle)
	seedColumnCatalog(t, handle, "tokens", "model_limits", "character varying")
	bindMainHandleAsPostgreSQL()
	errorLog := captureMigrateSysError(t)

	// SQLite 不支持改列类型的 ALTER 语句，语句被数据库拒绝。
	err := migrateTokenModelLimitsToText()

	requireErrorContains(t, err, "tokens.model_limits", "to text")
	requireWrapped(t, err)
	assertNoSysError(t, errorLog)
}

// TestMigrateDBStopsWhenChannelColumnMigrationFails 启动迁移在查列类型这一步出错时立即返回，
// 排在它后面的步骤（包括 AutoMigrate）都不执行。
func TestMigrateDBStopsWhenChannelColumnMigrationFails(t *testing.T) {
	openStartupFailureTestDB(t, false)
	bindMainHandleAsPostgreSQL()

	err := migrateDB()

	requireErrorContains(t, err, "channels.other")
	for _, model := range []any{&voicestore.Voice{}, &userstore.User{}} {
		if dbstore.DB.Migrator().HasTable(model) {
			t.Errorf("迁移在查列类型这一步终止，AutoMigrate 却建出了 %T", model)
		}
	}
}

// TestMigrateDBStopsWhenEmailBackfillFails 存量邮箱写回失败时启动迁移返回错误：邮箱保持
// 原样、不留下标记，排在回填后面的步骤（聊天广场清理）没有执行，也不输出 SysError；排除
// 故障后重跑，迁移走完，邮箱归一、标记落下、聊天广场的配置行被删除。
func TestMigrateDBStopsWhenEmailBackfillFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	if err := dbstore.DB.Model(&userstore.User{}).Create(map[string]any{
		"username": "pending", "password": "placeholder", "email": "Foo@Example.com",
	}).Error; err != nil {
		t.Fatalf("写入用户失败: %v", err)
	}
	if err := dbstore.DB.Create(&optionstore.Option{Key: "Chats", Value: "{}"}).Error; err != nil {
		t.Fatalf("写入聊天广场的配置行失败: %v", err)
	}
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的邮箱写回失败")
	stop := failUpdatesOfTable(t, handle, "users", injected)

	err := migrateDB()

	if !errors.Is(err, injected) {
		t.Fatalf("邮箱写回失败时 migrateDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "email normalization backfill failed")
	if got := userEmailOf(t, "pending"); got == nil || *got != "Foo@Example.com" {
		t.Errorf("写回失败后邮箱 = %s, want 保持 Foo@Example.com", describeOptionalString(got))
	}
	if optionRowExists(t, handle, emailNormalizeBackfillMarker) {
		t.Error("邮箱回填没有跑完却留下了标记")
	}
	if !optionRowExists(t, handle, "Chats") {
		t.Error("迁移在邮箱回填这一步终止，排在它后面的聊天广场清理不应删除配置行")
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := migrateDB(); err != nil {
		t.Fatalf("排除故障后 migrateDB 失败: %v", err)
	}
	if got := userEmailOf(t, "pending"); got == nil || *got != "foo@example.com" {
		t.Errorf("排除故障后邮箱 = %s, want foo@example.com", describeOptionalString(got))
	}
	if !optionRowExists(t, handle, emailNormalizeBackfillMarker) {
		t.Error("排除故障后重跑没有留下邮箱回填的标记")
	}
	if optionRowExists(t, handle, "Chats") {
		t.Error("排除故障后重跑，聊天广场的配置行应当被删除")
	}
}

// legacyMinimaxVoice 是旧表 minimax_voices 的一行：列与 voicestore.Voice 相同。旧表上的索引从简，
// 这一步只搬数据。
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

// markerRemovedMultimodalTextModeKey 是第三方多模态转文本清理的一次性迁移标记。
const markerRemovedMultimodalTextModeKey = "data_migration.removed_multimodal_text_mode.v1.done"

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

// forgetStartupOptionRows 删掉 keys 这些配置行，行不在时什么都不做。
func forgetStartupOptionRows(t *testing.T, handle *gorm.DB, keys ...string) {
	t.Helper()

	values := make([]any, 0, len(keys))
	for _, key := range keys {
		values = append(values, key)
	}
	if err := handle.Where(clause.IN{Column: clause.Column{Name: dbstore.CommonKeyCol}, Values: values}).
		Delete(&optionstore.Option{}).Error; err != nil {
		t.Fatalf("删除配置行 %v 失败: %v", keys, err)
	}
}

// seedStartupStepsPending 在已经按当前模型建好表的主库 handle 上恢复出存量实例升级之前的样子，启动
// 迁移里 AutoMigrate 前后的各个步骤都还有活要干：
//   - 旧表 minimax_voices 里有一行 voices 没有的音色；
//   - users 多 discord_id、telegram_id 两列，custom_oauth_providers、user_oauth_bindings 两张表还在；
//   - quota_data 多三列缓存统计；
//   - 一把不带密钥前缀的令牌，一个 access_token 为空串的用户，旧表 stored_images 里的一行；
//   - 聊天广场、token_setting.max_user_tokens、Telegram 登录、微信登录留在 options 表的配置行，
//     以小写旧写法存着的倍率与价格配置，设置里还留着 image_auto_convert_to_url 的渠道，setting
//     里还留着 sidebar_modules 的用户；
//   - 令牌密钥前缀、聊天广场、多模态转文本三项一次性迁移的标记。
//
// 另外删掉一张只由 AutoMigrate 建出的表：迁移有没有走到 AutoMigrate，看它有没有被建回来。
func seedStartupStepsPending(t *testing.T, handle *gorm.DB) {
	t.Helper()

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
		"discord_id": "discord-legacy", "telegram_id": "telegram-legacy",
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
	forgetStartupOptionRows(t, handle,
		tokenKeyPrefixMigrationMarker, markerRemovedChatPlaygroundKey, markerRemovedMultimodalTextModeKey)

	if err := handle.Migrator().DropTable(&topupstore.TopUp{}); err != nil {
		t.Fatalf("删除表 top_ups 失败: %v", err)
	}
}

// userStringColumnOf 读回用户（含软删行）username 的 column，NULL 返回 nil。
func userStringColumnOf(t *testing.T, handle *gorm.DB, username, column string) *string {
	t.Helper()

	rows, err := handle.Unscoped().Model(&userstore.User{}).Select(column).
		Where("username = ?", username).Rows()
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
	if err := handle.Model(&channelstore.Channel{}).Where("name = ?", startupChannelName).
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
		Where(dbstore.CommonKeyCol+" IN ?", []string{startupLegacyTokenKey, "sk-" + startupLegacyTokenKey}).
		Pluck(dbstore.CommonKeyCol, &stored).Error; err != nil {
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
	if err := handle.Model(&optionstore.Option{}).Pluck(dbstore.CommonKeyCol, &stored).Error; err != nil {
		t.Fatalf("读回 options 表的键名失败: %v", err)
	}
	present := make(map[string]bool, len(stored))
	for _, key := range stored {
		present[key] = true
	}
	return present
}

// failOptionRowDeletion 让按键删除 options 表里 key 这一行的语句带着 injected 失败，返回解除注入
// 的函数。删除语句的条件是 key 列的等值比较或只含这一个键的 IN 列表，按条件判定删的是哪一行。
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
			if len(condition.Values) != 1 {
				return
			}
			if value, ok := condition.Values[0].(string); ok && value == key {
				_ = tx.AddError(injected)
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

// startupStep 是启动迁移里出错即终止迁移的一个步骤；是否完成按 seedStartupStepsPending 准备出来
// 的待办事项判定。
type startupStep struct {
	// name 是步骤的名字，也是子用例的名字。
	name string
	// inject 让这一步出错，返回解除注入的函数。
	inject startupStepInject
	// errorContext 是这一步出错时 migrateDB 返回的错误里必带的文字。
	errorContext []string
	// done 报告这一步在 handle 上是否已经完成。
	done func(t *testing.T, handle *gorm.DB) bool
}

// startupAutoMigrateAt 是 AutoMigrate 在 startupSteps 里的位置：排在前面的步骤出错时 AutoMigrate
// 不执行，排在后面的步骤出错时 AutoMigrate 已经执行。
const startupAutoMigrateAt = 3

// startupSteps 按执行顺序列出启动迁移里出错即终止迁移的步骤。
var startupSteps = []startupStep{
	{
		name:         "合并旧表 minimax_voices",
		inject:       startupFailCreates("voices"),
		errorContext: []string{"写入 voices 失败（来自 minimax_voices）"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !handle.Migrator().HasTable(legacyMinimaxVoicesTable)
		},
	},
	{
		name:         "清理 Telegram 登录与 Discord OAuth",
		inject:       startupFailOptionRowDeletion(startupOAuthOptionKey),
		errorContext: []string{"remove obsolete option " + startupOAuthOptionKey + " failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			migrator := handle.Migrator()
			return !migrator.HasColumn(&userstore.User{}, "discord_id") &&
				!migrator.HasTable("custom_oauth_providers") &&
				!migrator.HasTable("user_oauth_bindings") &&
				!optionRowExists(t, handle, startupOAuthOptionKey)
		},
	},
	{
		name:         "清理 quota_data 的缓存统计列",
		inject:       startupFailDropColumn("quota_data"),
		errorContext: []string{"drop column quota_data.input_tokens failed"},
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
		name:         "给令牌 key 补密钥前缀",
		inject:       startupFailUpdates("tokens"),
		errorContext: []string{"migrateTokenKeyPrefixes: update id="},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return startupTokenKey(t, handle) == "sk-"+startupLegacyTokenKey &&
				optionRowExists(t, handle, tokenKeyPrefixMigrationMarker)
		},
	},
	{
		name:   "清理空字符串的 access_token",
		inject: startupFailUpdates("users"),
		done: func(t *testing.T, handle *gorm.DB) bool {
			return userStringColumnOf(t, handle, startupEmptyTokenUser, "access_token") == nil
		},
	},
	{
		name:         "合并旧表 stored_images",
		inject:       startupFailCreates("stored_media"),
		errorContext: []string{"写入 stored_media 失败（来自 " + legacyStoredImagesTable + "）"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !handle.Migrator().HasTable(legacyStoredImagesTable)
		},
	},
	{
		name:         "清理聊天广场",
		inject:       startupFailOptionRowDeletion(startupChatOptionKey),
		errorContext: []string{"remove obsolete option " + startupChatOptionKey + " failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			setting := userStringColumnOf(t, handle, startupSidebarUser, "setting")
			return !optionRowExists(t, handle, startupChatOptionKey) &&
				(setting == nil || !strings.Contains(*setting, "sidebar_modules")) &&
				optionRowExists(t, handle, markerRemovedChatPlaygroundKey)
		},
	},
	{
		name:         "清理 token_setting.max_user_tokens",
		inject:       startupFailOptionRowDeletion(startupTokenSettingOptionKey),
		errorContext: []string{"remove obsolete option " + startupTokenSettingOptionKey + " failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !optionRowExists(t, handle, startupTokenSettingOptionKey)
		},
	},
	{
		name:         "清理第三方多模态转文本",
		inject:       startupFailUpdates("channels"),
		errorContext: []string{"channel multimodal cleanup failed", "update channel"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !strings.Contains(channelSettingsOf(t, handle), `"image_auto_convert_to_url":`) &&
				optionRowExists(t, handle, markerRemovedMultimodalTextModeKey)
		},
	},
	{
		name:         "把倍率与价格配置的旧键名归到规范键",
		inject:       startupFailKeyRename(),
		errorContext: []string{"rename option modelPrice to ModelPrice failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			present := storedOptionKeys(t, handle)
			return !present["modelPrice"] && !present["modelRatio"]
		},
	},
	{
		name:         "清理已下线功能的配置行",
		inject:       startupFailOptionRowDeletion(startupRemovedOptionKey),
		errorContext: []string{"remove obsolete options failed"},
		done: func(t *testing.T, handle *gorm.DB) bool {
			return !storedOptionKeys(t, handle)[startupRemovedOptionKey]
		},
	},
}

// assertStartupStepsStopAtFailure 在备好待迁移状态（seedStartupStepsPending）的主库 handle 上让
// startupSteps 里的步骤依次出错，每一轮只让一步出错：
//   - migrateDB 带着这一步的上下文返回错误，整个过程不输出 SysError；
//   - 这一步与排在它后面的步骤都没有完成，排在它前面的步骤都已在前面的轮次里完成；
//   - 这一步排在 AutoMigrate 之前时 AutoMigrate 没有执行，排在之后时已经执行。
//
// 每一轮出错之后迁移都停在这一步，下一轮排除这一步的故障、改让下一步出错，迁移接着把上一步做完。
// 全部轮次之后排除故障再跑一次，迁移走完：各个步骤都已完成，删掉的那张表也被建回来。
func assertStartupStepsStopAtFailure(t *testing.T, handle *gorm.DB) {
	t.Helper()

	errorLog := captureMigrateSysError(t)
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	for index, failing := range startupSteps {
		if stop != nil {
			stop()
		}
		t.Run(failing.name, func(t *testing.T) {
			injected := errors.New("注入的" + failing.name + "失败")
			stop = failing.inject(t, handle, injected)

			err := migrateDB()

			if !errors.Is(err, injected) {
				t.Fatalf("%s出错时 migrateDB 返回 %v, want 包装 %v 的错误", failing.name, err, injected)
			}
			requireErrorContains(t, err, failing.errorContext...)
			for i, step := range startupSteps {
				done := step.done(t, handle)
				if i < index && !done {
					t.Errorf("迁移在%s这一步终止，排在它前面的%s应当已经完成", failing.name, step.name)
				}
				if i >= index && done {
					t.Errorf("迁移在%s这一步终止，%s不应已经完成", failing.name, step.name)
				}
			}
			switch {
			case index < startupAutoMigrateAt && handle.Migrator().HasTable(&topupstore.TopUp{}):
				t.Error("迁移在 AutoMigrate 之前终止，AutoMigrate 却执行了")
			case index >= startupAutoMigrateAt && !handle.Migrator().HasTable(&topupstore.TopUp{}):
				t.Error("迁移在 AutoMigrate 之后终止，AutoMigrate 却没有执行")
			}
			assertNoSysError(t, errorLog)
		})
	}

	stop()
	if err := migrateDB(); err != nil {
		t.Fatalf("排除全部故障之后 migrateDB 失败: %v", err)
	}
	for _, step := range startupSteps {
		if !step.done(t, handle) {
			t.Errorf("排除全部故障之后迁移走完，%s没有完成", step.name)
		}
	}
	if !handle.Migrator().HasTable(&topupstore.TopUp{}) {
		t.Error("排除全部故障之后迁移走完，AutoMigrate 没有把删掉的表建回来")
	}
	assertNoSysError(t, errorLog)
}

// TestMigrateDBStopsAtFailingStep 启动迁移里 AutoMigrate 前后的各个步骤依次出错时都停在出错的
// 那一步，见 assertStartupStepsStopAtFailure。
func TestMigrateDBStopsAtFailingStep(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	seedStartupStepsPending(t, handle)

	assertStartupStepsStopAtFailure(t, handle)
}
