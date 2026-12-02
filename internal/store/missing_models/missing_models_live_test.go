package missingmodelstore_test

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	missingmodelstore "github.com/NookMux/NookMux/internal/store/missing_models"
	"github.com/NookMux/NookMux/internal/store/storetest"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm"
)

const (
	// knownModel、unknownModel 是启用能力引用的模型，前者在模型元数据里有记录。
	knownModel   = "missing-known"
	unknownModel = "missing-unknown"
	// disabledModel 只出现在停用的能力里。
	disabledModel = "missing-disabled"
)

// errAbilityReadFailed 是故障注入让渠道能力读取失败时返回的错误。
var errAbilityReadFailed = errors.New("注入的渠道能力读取错误")

// bootMissingModelsStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootMissingModelsStore(t *testing.T) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// insertAbility 以 map 行写入分组 group 下模型 model 的一条能力。
func insertAbility(t *testing.T, group, model string, enabled bool) {
	t.Helper()

	row := map[string]any{
		"group":      group,
		"model":      model,
		"channel_id": 1,
		"enabled":    enabled,
		"priority":   0,
		"weight":     0,
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(row).Error; err != nil {
		t.Fatalf("写入能力 %s/%s 失败: %v", group, model, err)
	}
}

// seedModelAbilities 写入启用能力引用的 knownModel 与 unknownModel（后者在两个分组下各有一条）、
// 只出现在停用能力里的 disabledModel，以及 knownModel 的模型元数据。
func seedModelAbilities(t *testing.T) {
	t.Helper()

	insertAbility(t, "default", knownModel, true)
	insertAbility(t, "default", unknownModel, true)
	insertAbility(t, "vip", unknownModel, true)
	insertAbility(t, "default", disabledModel, false)
	now := common.GetTimestamp()
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Create(map[string]any{
		"model_name":    knownModel,
		"status":        1,
		"sync_official": 1,
		"name_rule":     vendormetastore.NameRuleExact,
		"created_time":  now,
		"updated_time":  now,
	}).Error; err != nil {
		t.Fatalf("写入模型元数据 %s 失败: %v", knownModel, err)
	}
}

// failAbilityReads 让对 abilities 表的读取在执行前即以 errAbilityReadFailed 失败，返回的
// 函数撤销注入，测试结束时也会撤销。作为子查询被拼进其它语句的空跑（DryRun）不算一次读取。
func failAbilityReads(t *testing.T) (stop func()) {
	t.Helper()

	queries := dbstore.DB.Callback().Query()
	const name = "missingmodelstore_test:fail_ability_reads"
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" && !tx.DryRun {
			_ = tx.AddError(errAbilityReadFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// TestLiveGetMissingModelsListsEnabledModelsWithoutMetadata 缺失模型清单是启用能力引用、
// 而模型元数据里没有记录的模型，跨分组去重；只出现在停用能力里的模型不算缺失。
func TestLiveGetMissingModelsListsEnabledModelsWithoutMetadata(t *testing.T) {
	bootMissingModelsStore(t)
	seedModelAbilities(t)

	missing, err := missingmodelstore.GetMissingModels()
	if err != nil {
		t.Fatalf("GetMissingModels 失败: %v", err)
	}
	if !slices.Equal(missing, []string{unknownModel}) {
		t.Errorf("缺失模型清单 = %q, want %q", missing, []string{unknownModel})
	}
}

// TestLiveGetMissingModelsReturnsEnabledModelsReadError 读取启用模型失败时，缺失模型清单
// 按错误返回，不返回空清单。
func TestLiveGetMissingModelsReturnsEnabledModelsReadError(t *testing.T) {
	bootMissingModelsStore(t)
	seedModelAbilities(t)

	stop := failAbilityReads(t)
	missing, err := missingmodelstore.GetMissingModels()
	stop()
	if !errors.Is(err, errAbilityReadFailed) || missing != nil {
		t.Fatalf("读取启用模型失败时 GetMissingModels: missing = %q, err = %v, want nil 与 %v", missing, err, errAbilityReadFailed)
	}
}
