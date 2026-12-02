package channelstore_test

import (
	"database/sql"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// TestLiveBatchSetChannelTagKeepsAbilitiesInStep 批量设置渠道标签后，提交到库里的渠道能力行的
// 标签与渠道一致：改标签与清空标签都如此，未被选中的渠道及其能力不受影响。
func TestLiveBatchSetChannelTagKeepsAbilitiesInStep(t *testing.T) {
	bootChannelTestStore(t)

	const keep = "tag-keep"
	target := seedAbilityChannel(t, abilityChannelRow{name: "tag-target", groups: liveGroup + "," + vipGroup, models: "tag-a,tag-b", enabled: true, tag: "tag-old"})
	bystander := seedAbilityChannel(t, abilityChannelRow{name: "tag-bystander", groups: liveGroup, models: "tag-c", enabled: true, tag: keep})

	newTag := "tag-new"
	if err := channelstore.BatchSetChannelTag([]int{target}, &newTag); err != nil {
		t.Fatalf("BatchSetChannelTag 设置标签失败: %v", err)
	}
	assertChannelTags(t, target, sql.NullString{String: "tag-new", Valid: true})
	assertChannelTags(t, bystander, sql.NullString{String: keep, Valid: true})

	if err := channelstore.BatchSetChannelTag([]int{target}, nil); err != nil {
		t.Fatalf("BatchSetChannelTag 清空标签失败: %v", err)
	}
	assertChannelTags(t, target, sql.NullString{})
	assertChannelTags(t, bystander, sql.NullString{String: keep, Valid: true})
}

// TestLiveBatchSetChannelTagRollsBackWhenAbilitiesRebuildFails 批量设置渠道标签后，读回渠道或重建能力
// 失败：返回带渠道主键的错误并整体回滚，渠道标签与能力行的标签都保持原样。
func TestLiveBatchSetChannelTagRollsBackWhenAbilitiesRebuildFails(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "tag-before"
	target := seedAbilityChannel(t, abilityChannelRow{name: "tag-rollback", groups: liveGroup, models: "tag-a", enabled: true, tag: tag})
	kept := sql.NullString{String: tag, Valid: true}
	newTag := "tag-after"

	stop := failDeletes(t, statementOn("abilities"))
	err := channelstore.BatchSetChannelTag([]int{target}, &newTag)
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力重建失败时 BatchSetChannelTag", "channel "+strconv.Itoa(target))
	assertChannelTags(t, target, kept)

	stop = failReads(t, tableReads("channels"))
	err = channelstore.BatchSetChannelTag([]int{target}, &newTag)
	stop()
	requireErrorMentioning(t, err, errReadFailed, "读回渠道失败时 BatchSetChannelTag", strconv.Itoa(target))
	assertChannelTags(t, target, kept)

	if err := channelstore.BatchSetChannelTag([]int{target}, &newTag); err != nil {
		t.Fatalf("排除故障后 BatchSetChannelTag 设置标签失败: %v", err)
	}
	assertChannelTags(t, target, sql.NullString{String: newTag, Valid: true})
}

// assertChannelTags 断言渠道 channelID 及其全部能力行的标签都是 want。
func assertChannelTags(t *testing.T, channelID int, want sql.NullString) {
	t.Helper()

	for _, table := range []struct {
		name      string
		condition string
	}{
		{"channels", "id = ?"},
		{"abilities", "channel_id = ?"},
	} {
		var tags []sql.NullString
		if err := dbstore.DB.Table(table.name).Where(table.condition, channelID).Pluck("tag", &tags).Error; err != nil {
			t.Fatalf("读取 %s 里渠道 %d 的标签失败: %v", table.name, channelID, err)
		}
		if len(tags) == 0 {
			t.Fatalf("%s 里没有渠道 %d 的行", table.name, channelID)
		}
		for _, tag := range tags {
			if tag != want {
				t.Errorf("%s 里渠道 %d 的标签 = %+v, want %+v", table.name, channelID, tag, want)
			}
		}
	}
}
