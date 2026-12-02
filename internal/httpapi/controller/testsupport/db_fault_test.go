package testsupport

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// 本文件验证故障注入与读取后回调的作用范围。GORM 把子查询拼进外层语句时，让子查询以空跑
// （DryRun）走同一套查询回调：按表、按次数的判定默认不把空跑算在内——它既不被注入命中，也不占用
// NthReadOf 的一次，外层语句照常执行，直接执行的读取才是注入的目标；IncludingDryRun 把空跑
// 纳入作用范围。

// channelsWithinAbilities 读出主键落在「渠道能力表的 channel_id」这个子查询里的渠道：子查询读
// abilities，外层语句读 channels。
func channelsWithinAbilities() *gorm.DB {
	return dbstore.DB.Where("id IN (?)", dbstore.DB.Model(&channelstore.Ability{}).Select("channel_id")).
		Find(&[]channelstore.Channel{})
}

// requireDirectReadFails 断言直接读取 abilities 以 FaultError 失败。
func requireDirectReadFails(t *testing.T) {
	t.Helper()

	var abilities []channelstore.Ability
	if err := dbstore.DB.Find(&abilities).Error; !errors.Is(err, FaultError) {
		t.Fatalf("直接读取 abilities 返回 %v, want %v", err, FaultError)
	}
}

// TestFaultInjectionLeavesSubqueryDryRunAlone 按表、按次数的判定不命中子查询的空跑：带 abilities
// 子查询的语句照常执行，随后的直接读取才是注入的目标。
func TestFaultInjectionLeavesSubqueryDryRunAlone(t *testing.T) {
	OpenTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})

	t.Run("按表判定", func(t *testing.T) {
		stop := FailReads(t, TableOf("abilities"))
		defer stop()

		if err := channelsWithinAbilities().Error; err != nil {
			t.Fatalf("带 abilities 子查询的语句返回错误 %v, want 不受注入影响", err)
		}
		requireDirectReadFails(t)
	})

	t.Run("按次数判定不把空跑计在内", func(t *testing.T) {
		stop := FailReads(t, NthReadOf("abilities", 2))
		defer stop()

		if err := channelsWithinAbilities().Error; err != nil {
			t.Fatalf("带 abilities 子查询的语句返回错误 %v, want 子查询的空跑不占读取次数", err)
		}
		var abilities []channelstore.Ability
		if err := dbstore.DB.Find(&abilities).Error; err != nil {
			t.Fatalf("第一次直接读取 abilities 返回错误 %v, want 不受注入影响", err)
		}
		requireDirectReadFails(t)
	})
}

// TestAfterReadLeavesSubqueryDryRunAlone 读取后回调不在子查询的空跑上触发：带 abilities 子查询的
// 语句执行后 hook 没有被调用，随后的直接读取触发一次。
func TestAfterReadLeavesSubqueryDryRunAlone(t *testing.T) {
	OpenTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})

	calls := 0
	stop := AfterRead(t, NthReadOf("abilities", 1), func() { calls++ })
	defer stop()

	if err := channelsWithinAbilities().Error; err != nil {
		t.Fatalf("带 abilities 子查询的语句返回错误 %v", err)
	}
	if calls != 0 {
		t.Fatalf("带 abilities 子查询的语句执行后 hook 被调用了 %d 次, want 0 次", calls)
	}
	var abilities []channelstore.Ability
	if err := dbstore.DB.Find(&abilities).Error; err != nil {
		t.Fatalf("直接读取 abilities 返回错误 %v", err)
	}
	if calls != 1 {
		t.Fatalf("直接读取 abilities 之后 hook 共被调用 %d 次, want 1 次", calls)
	}
}

// TestFaultInjectionIncludingDryRunHitsSubquery 显式带上 IncludingDryRun 时子查询的空跑进入作用
// 范围：注入命中 abilities 子查询之后它拼不进外层语句，按它筛选出来的渠道一行都查不到；读取后
// 回调也在它上面触发。
func TestFaultInjectionIncludingDryRunHitsSubquery(t *testing.T) {
	OpenTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})
	// 一个渠道与它的一条能力行：不带故障时子查询选中这个渠道。
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{"id": 1, "name": "faulted"}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group": "default", "model": "faulted-model", "channel_id": 1, "enabled": true,
	}).Error; err != nil {
		t.Fatalf("写入渠道能力失败: %v", err)
	}
	var channels []channelstore.Channel
	if err := dbstore.DB.Where("id IN (?)", dbstore.DB.Model(&channelstore.Ability{}).Select("channel_id")).
		Find(&channels).Error; err != nil || len(channels) != 1 {
		t.Fatalf("不带故障时按子查询读渠道: channels = %d 行, err = %v, want 1 行", len(channels), err)
	}

	t.Run("故障注入", func(t *testing.T) {
		stop := FailReads(t, TableOf("abilities"), IncludingDryRun())
		defer stop()

		if err := dbstore.DB.Where("id IN (?)", dbstore.DB.Model(&channelstore.Ability{}).Select("channel_id")).
			Find(&channels).Error; err != nil {
			t.Fatalf("注入命中 abilities 子查询之后，读 channels 的外层语句返回错误 %v", err)
		}
		if len(channels) != 0 {
			t.Fatalf("注入命中 abilities 子查询之后仍读出 %d 个渠道, want 0 个", len(channels))
		}
	})

	t.Run("读取后回调", func(t *testing.T) {
		calls := 0
		stop := AfterRead(t, TableOf("abilities"), func() { calls++ }, IncludingDryRun())
		defer stop()

		if err := channelsWithinAbilities().Error; err != nil {
			t.Fatalf("带 abilities 子查询的语句返回错误 %v", err)
		}
		if calls != 1 {
			t.Fatalf("带 abilities 子查询的语句执行后 hook 被调用了 %d 次, want 1 次", calls)
		}
	})
}
