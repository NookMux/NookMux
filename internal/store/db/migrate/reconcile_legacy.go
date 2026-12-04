package dbmigrate

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

// reconcileLegacyName 是对账迁移在两条轨道上的名称。
const reconcileLegacyName = "reconcile_legacy"

// reconcileLegacyVersion 是对账迁移在两条轨道上的版本号：排在初始建表脚本（版本 1）之后、数据版本之前。
const reconcileLegacyVersion = 2

// reconcileVersions 给出两条轨道的版本 2 reconcile_legacy：只对存量库执行的结构迁移，把旧版本程序建出的库收敛到
// 冻结的模型结构（frozenmodels）。全新库上不执行，执行器直接把它记为已应用。它做的是上一版程序每次启动都会做的
// 结构处理，应用之后只认识更早版本的程序仍能对这个库启动，所以声明为 rollback_safe。
func reconcileVersions() []dbschema.GoVersion {
	return []dbschema.GoVersion{
		{Track: dbschema.TrackMain, Number: reconcileLegacyVersion, Name: reconcileLegacyName, Kind: dbschema.KindSchemaGo,
			RollbackSafe: dbschema.RollbackSafeYes, LegacyOnly: true, Run: reconcileLegacyMain},
		{Track: dbschema.TrackLog, Number: reconcileLegacyVersion, Name: reconcileLegacyName, Kind: dbschema.KindSchemaGo,
			RollbackSafe: dbschema.RollbackSafeYes, LegacyOnly: true, Run: reconcileLegacyLog},
	}
}

// reconcileLegacyMain 是主库轨道的对账迁移。它只在存量库上执行，语句一律经 ctx 的句柄发出，目标是冻结的主库模型
// 结构，按下面的顺序执行：
//
//  1. 音色表改名：库里只有旧表 minimax_voices 时整表改名为 voices；
//  2. AutoMigrate 之前的结构处理：清理旧版唯一索引、把渠道的 JSON 列与 tokens.model_limits 改回 text、删除已下线
//     OAuth 的列与表、删除 quota_data 的旧列；
//  3. 达梦上把冻结结构的布尔默认值归一为 1/0；
//  4. 对冻结的主库模型逐个执行 AutoMigrate，每个模型放在 ctx 的一个提交单元里，各自提交。
//
// 每一步出错都返回带上下文的错误。已经提交的模型留在库里，中途失败之后重新执行时从第一步开始，结果不变。
func reconcileLegacyMain(ctx dbschema.Context) error {
	h := ctx.DB()
	if err := renameLegacyVoiceTable(h, &frozenmodels.Voice{}); err != nil {
		return fmt.Errorf("对账迁移：处理旧表 minimax_voices 失败: %w", err)
	}
	steps := []struct {
		what string
		run  func(*dbstore.Handle) error
	}{
		{what: "清理旧版唯一索引", run: dropLegacyUniqueIndexes},
		{what: "把渠道的 JSON 列改回 text", run: alterLegacyChannelJSONColumnsToText},
		{what: "把 tokens.model_limits 改为 text", run: alterLegacyTokenModelLimitsToText},
		{what: "删除已下线 OAuth 的列与表", run: func(h *dbstore.Handle) error {
			return dbcleanup.DropRemovedOAuthStructure(h.DB, &frozenmodels.User{})
		}},
		{what: "删除 quota_data 的旧列", run: func(h *dbstore.Handle) error {
			return dbcleanup.DropRemovedQuotaDataCacheColumns(h.DB, &frozenmodels.QuotaData{})
		}},
	}
	for _, step := range steps {
		if err := step.run(h); err != nil {
			return fmt.Errorf("对账迁移：%s失败: %w", step.what, err)
		}
	}
	models := frozenmodels.Main()
	if err := normalizeDMBoolDefaults(h, models); err != nil {
		return fmt.Errorf("对账迁移：%w", err)
	}
	return autoMigrateEach(ctx, models)
}

// reconcileLegacyLog 是日志库轨道的对账迁移。它只在存量库上执行：达梦上先把冻结的 logs 结构的布尔默认值归一为
// 1/0，再对它执行 AutoMigrate，放在 ctx 的一个提交单元里。语句一律经 ctx 的句柄发出。
func reconcileLegacyLog(ctx dbschema.Context) error {
	h := ctx.DB()
	models := frozenmodels.LogModels()
	if err := normalizeDMBoolDefaults(h, models); err != nil {
		return fmt.Errorf("对账迁移：%w", err)
	}
	return autoMigrateEach(ctx, models)
}

// normalizeDMBoolDefaults 在达梦上把 models 里布尔字段的默认值字面量 true/false 归一为 1/0，必须在 AutoMigrate
// 之前执行；其余数据库上不做任何事。归一的规则与原因见 dbstore.NormalizeDMBoolDefaultLiterals。
func normalizeDMBoolDefaults(h *dbstore.Handle, models []any) error {
	if h.Kind() != dialect.Dameng {
		return nil
	}
	if err := dbstore.NormalizeDMBoolDefaultLiterals(h.DB, models); err != nil {
		return fmt.Errorf("归一布尔列的默认值失败: %w", err)
	}
	return nil
}

// autoMigrateEach 对 models 逐个执行 AutoMigrate，每个模型放在 ctx 的一个提交单元里，各自提交：一张表被独占的时间
// 只是处理单个模型的时长，已经提交的模型在中途失败之后留在库里。出错的模型写进返回的错误。
func autoMigrateEach(ctx dbschema.Context, models []any) error {
	for _, model := range models {
		if err := ctx.Batch(func(c dbschema.Context) error {
			return c.DB().AutoMigrate(model)
		}); err != nil {
			return fmt.Errorf("对账迁移：按模型 %T 建表、补列、补索引失败: %w", model, err)
		}
	}
	return nil
}

// AutoMigrateFrozenTables 对冻结的主库模型结构里对应 tables 各表的模型执行 AutoMigrate：把 dbstore.DB 所连主库里
// 这几张表建出来或收敛到冻结的模型结构，与存量库的对账迁移里建表、补列、补索引的那一步对这几张表所做的事相同。
// 每个模型放在主库句柄的一个事务里。真实库用例删掉表之后用它把表按迁移建表的方式建回来。
//
// tables 里有一张不是冻结的主库模型对应的表时返回错误，不执行 AutoMigrate。主库连接尚未建立时返回错误；出错的
// 模型写进返回的错误。
func AutoMigrateFrozenTables(tables ...string) error {
	if dbstore.DB == nil {
		return errors.New("按冻结的模型结构建表、补列、补索引失败: 主库连接尚未建立")
	}
	models := make([]any, 0, len(tables))
	for _, table := range tables {
		model, err := frozenMainModelOfTable(table)
		if err != nil {
			return fmt.Errorf("按冻结的模型结构建表、补列、补索引失败: %w", err)
		}
		models = append(models, model)
	}
	for _, model := range models {
		err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error { return tx.AutoMigrate(model) })
		if err != nil {
			return fmt.Errorf("按冻结的模型 %T 建表、补列、补索引失败: %w", model, err)
		}
	}
	return nil
}

// frozenMainModelOfTable 给出冻结的主库模型里对应表 table 的模型；没有模型对应这张表时返回错误。
func frozenMainModelOfTable(table string) (any, error) {
	for _, model := range frozenmodels.Main() {
		stmt := &gorm.Statement{DB: dbstore.DB.DB}
		if err := stmt.Parse(model); err != nil {
			return nil, fmt.Errorf("解析冻结的模型 %T 失败: %w", model, err)
		}
		if stmt.Schema.Table == table {
			return model, nil
		}
	}
	return nil, fmt.Errorf("冻结的主库模型里没有对应表 %s 的模型", table)
}
