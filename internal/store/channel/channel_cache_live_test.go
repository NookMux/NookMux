package channelstore_test

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// TestLiveInitChannelCacheReturnsReadErrorAndKeepsCache 渠道缓存重建时读取渠道或渠道能力失败，
// 按错误返回，现有缓存保持上一次构建的内容，不被替换成空或不完整的内容。
func TestLiveInitChannelCacheReturnsReadErrorAndKeepsCache(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, true)

	kept := seedAbilityChannel(t, abilityChannelRow{name: "cache-kept", groups: liveGroup, models: "cache-a", enabled: true})
	if err := channelstore.InitChannelCache(); err != nil {
		t.Fatalf("重建渠道缓存失败: %v", err)
	}
	added := seedAbilityChannel(t, abilityChannelRow{name: "cache-added", groups: liveGroup, models: "cache-b", enabled: true})

	for _, tc := range []struct {
		name  string
		match readMatcher
	}{
		{"读取渠道失败", tableReads("channels")},
		{"读取能力失败", tableReads("abilities")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := failReads(t, tc.match)
			err := channelstore.InitChannelCache()
			stop()
			if !errors.Is(err, errReadFailed) {
				t.Errorf("重建渠道缓存: err = %v, want %v", err, errReadFailed)
			}
			if _, err := channelstore.CacheGetChannel(kept); err != nil {
				t.Errorf("读取失败后原有渠道 %d 从缓存里消失: %v", kept, err)
			}
			if _, err := channelstore.CacheGetChannel(added); err == nil {
				t.Errorf("读取失败的那次构建仍把渠道 %d 写进了缓存", added)
			}
		})
	}

	if err := channelstore.InitChannelCache(); err != nil {
		t.Fatalf("故障排除后重建渠道缓存失败: %v", err)
	}
	if _, err := channelstore.CacheGetChannel(added); err != nil {
		t.Fatalf("故障排除后渠道 %d 应进入缓存: %v", added, err)
	}
}

// TestLiveFixAbilityReportsCacheRefreshFailure 重建渠道能力之后的缓存刷新失败时，FixAbility 按错误
// 返回。
func TestLiveFixAbilityReportsCacheRefreshFailure(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, true)

	seedAbilityChannel(t, abilityChannelRow{name: "fix-ability", groups: liveGroup, models: "fix-a", enabled: true})

	// FixAbility 先读一遍渠道用于重建能力，随后刷新缓存时再读一遍：只让第二次失败。
	stop := failReads(t, tableReadsFrom("channels", 2))
	_, _, err := channelstore.FixAbility()
	stop()
	if !errors.Is(err, errReadFailed) {
		t.Fatalf("缓存刷新失败时 FixAbility: err = %v, want %v", err, errReadFailed)
	}
}

// TestLiveFixAbilityRefreshesCacheWithoutChannels 渠道表为空时重建渠道能力同样刷新内存渠道缓存：
// 库里已经没有的渠道不再留在缓存里。
func TestLiveFixAbilityRefreshesCacheWithoutChannels(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, true)

	removed := seedAbilityChannel(t, abilityChannelRow{name: "fix-removed", groups: liveGroup, models: "fix-a", enabled: true})
	if err := channelstore.InitChannelCache(); err != nil {
		t.Fatalf("重建渠道缓存失败: %v", err)
	}
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: removed}).Delete(&channelstore.Channel{}).Error; err != nil {
		t.Fatalf("删除渠道 %d 失败: %v", removed, err)
	}

	if _, _, err := channelstore.FixAbility(); err != nil {
		t.Fatalf("没有渠道时 FixAbility: err = %v, want nil", err)
	}
	if _, err := channelstore.CacheGetChannel(removed); err == nil {
		t.Errorf("渠道 %d 已从库里删除，重建后仍在缓存里", removed)
	}
}
