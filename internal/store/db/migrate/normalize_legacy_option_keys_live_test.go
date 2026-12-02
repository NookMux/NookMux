package dbmigrate

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// lowercaseRatioOptionValues 是在用配置 ModelPrice、ModelRatio 以小写旧写法（379dbc5da 之前
// 的写法）存着时的取值。
var lowercaseRatioOptionValues = map[string]string{
	"ModelPrice": "{\"lowercase-priced-model\":0.37}",
	"ModelRatio": "{\"lowercase-ratio-model\":3.25}",
}

// canonicalRatioOptionValues 是规范键那一行的取值：区分 key 大小写的库上它与小写旧写法的
// 那一行并存，两种取值互不相同，断言时分得清加载的是哪一行。
var canonicalRatioOptionValues = map[string]string{
	"ModelPrice": "{\"canonical-priced-model\":0.5}",
	"ModelRatio": "{\"canonical-ratio-model\":2}",
}

// legacyLowercaseRatioOptionKeys 是 lowercaseRatioOptionValues 里各配置项的小写旧写法。
var legacyLowercaseRatioOptionKeys = map[string]string{
	"ModelPrice": "modelPrice",
	"ModelRatio": "modelRatio",
}

// TestLiveBootNormalizesLowercaseRatioOptionKeys 在用配置 ModelPrice、ModelRatio 以小写旧写法
// 存着（379dbc5da 之前建库的实例）。走一遍生产启动路径（InitDB）并加载配置（InitOptionMap）
// 之后：
//   - 区分 key 大小写的库（SQLite、PG 系）：只有小写那一行时它改成规范键、取值不变；规范键
//     的行也在时小写的那一行删除，规范键的取值不变；
//   - 不区分 key 大小写的库（MySQL、达梦）：两种写法是同一行，改成规范键之后取值不变。
//
// 两种库上加载之后倍率与价格配置都是库里保存的取值。
func TestLiveBootNormalizesLowercaseRatioOptionKeys(t *testing.T) {
	t.Run("只有小写旧写法的行", func(t *testing.T) {
		storetest.Boot(t)
		storetest.RunAsMaster(t)
		seedRatioOptionRowsOn(t, openMainDBForSeeding(t), lowercaseRatioOptionValues, legacyLowercaseRatioOptionKeys)

		bootAndLoadOptions(t)
		assertRatioOptionsLoaded(t, lowercaseRatioOptionValues)
	})

	t.Run("规范键的行与小写旧写法的行并存", func(t *testing.T) {
		storetest.Boot(t)
		storetest.RunAsMaster(t)
		if optionKeyMatchesCaseInsensitively(t, openMainDBForSeeding(t)) {
			t.Skip("不区分 key 的大小写：两种写法是同一行，只有一种情况")
		}
		handle := openMainDBForSeeding(t)
		seedRatioOptionRowsOn(t, handle, canonicalRatioOptionValues, nil)
		seedRatioOptionRowsOn(t, handle, lowercaseRatioOptionValues, legacyLowercaseRatioOptionKeys)

		bootAndLoadOptions(t)
		assertRatioOptionsLoaded(t, canonicalRatioOptionValues)
	})
}

// seedRatioOptionRowsOn 在 handle 上建好 options 表并写入 values 列出的配置行；spelling 给出
// 各配置项落库时的键名写法，没有给出的用规范键。
func seedRatioOptionRowsOn(t *testing.T, handle *gorm.DB, values, spelling map[string]string) {
	t.Helper()

	if err := handle.AutoMigrate(&optionstore.Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
	for key, value := range values {
		stored := key
		if legacy, ok := spelling[key]; ok {
			stored = legacy
		}
		createOptionRow(t, handle, stored, value)
	}
}

// optionKeyMatchesCaseInsensitively 报告 handle 所指的库是否把仅大小写不同的两个 key 视作
// 同一个键：写入一行后按只差大小写的写法去数，由库自己对 key 列的等值比较给出答案。
func optionKeyMatchesCaseInsensitively(t *testing.T, handle *gorm.DB) bool {
	t.Helper()

	if err := handle.AutoMigrate(&optionstore.Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
	const stored = "caseProbe.row"
	createOptionRow(t, handle, stored, "placeholder")
	var matched int64
	if err := handle.Model(&optionstore.Option{}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "CASEPROBE.ROW"}).Count(&matched).Error; err != nil {
		t.Fatalf("统计只差大小写的配置键失败: %v", err)
	}
	if err := handle.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: stored}).
		Delete(&optionstore.Option{}).Error; err != nil {
		t.Fatalf("删除探测用的配置行失败: %v", err)
	}
	return matched == 1
}

// bootAndLoadOptions 按生产启动顺序走一遍启动迁移并加载配置；测试结束时把加载配置改写的
// 进程级状态（配置映射、自动重试开关、倍率与价格表）复原。
func bootAndLoadOptions(t *testing.T) {
	t.Helper()

	previousOptionMap, previousRetryEnabled := common.OptionMap, common.AutomaticRetryEnabled
	previousPrice, previousRatio := ratio.ModelPrice2JSONString(), ratio.ModelRatio2JSONString()
	t.Cleanup(func() {
		if err := ratio.UpdateModelPriceByJSONString(previousPrice); err != nil {
			t.Errorf("复原价格表失败: %v", err)
		}
		if err := ratio.UpdateModelRatioByJSONString(previousRatio); err != nil {
			t.Errorf("复原倍率表失败: %v", err)
		}
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptionMap
		common.OptionMapRWMutex.Unlock()
		common.AutomaticRetryEnabled = previousRetryEnabled
	})

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := optionstore.InitOptionMap(); err != nil {
		t.Fatalf("InitOptionMap 失败: %v", err)
	}
}

// assertRatioOptionsLoaded 断言小写旧写法的配置行已经不在，want 列出的配置项以规范键存着且
// 取值不变，并且已经加载进内存：配置映射、倍率表与价格表都是库里的取值。
func assertRatioOptionsLoaded(t *testing.T, want map[string]string) {
	t.Helper()

	stored := loadOptionValues(t)
	for _, legacy := range legacyLowercaseRatioOptionKeys {
		if _, ok := stored[legacy]; ok {
			t.Errorf("InitDB 之后小写旧写法的配置行 %s 仍在", legacy)
		}
	}
	for key, value := range want {
		if got, ok := stored[key]; !ok || got != value {
			t.Errorf("InitDB 之后配置项 %s = %q（存在 %t）, want %q", key, got, ok, value)
			continue
		}
		var declared map[string]float64
		if err := jsonx.Unmarshal([]byte(value), &declared); err != nil {
			t.Fatalf("解析 %s 的取值失败: %v", key, err)
		}
		switch key {
		case "ModelPrice":
			assert.Equal(t, declared, ratio.GetModelPriceMap(), "加载之后的价格表")
		case "ModelRatio":
			assert.Equal(t, declared, ratio.GetModelRatioCopy(), "加载之后的倍率表")
		}
	}
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	for key, value := range want {
		if got := common.OptionMap[key]; got != value {
			t.Errorf("加载之后配置映射里的 %s = %q, want %q", key, got, value)
		}
	}
}
