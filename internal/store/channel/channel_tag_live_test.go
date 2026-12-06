package channelstore_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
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

// TestLiveListChannelTagsPagesInFixedOrder 渠道标签页里只有大小写不同的标签先后固定：写入 Default、
// default、B、b 四个标签之后分两页取，两页合起来恰好是本库列出的全部标签、没有重复，顺序是先按标签名
// 的小写形式升序，小写形式相同的标签之间按本库对标签名的排序先后。在同一个库上连续取两次，每一页的
// 结果各自相同。区分大小写的数据库上四个标签各占一行，第 2 页从 Default 与 default 的中间开始；MySQL
// 与达梦比较字符串不区分大小写，只有大小写不同的标签在标签页里是同一个标签，列表只有两个标签。
func TestLiveListChannelTagsPagesInFixedOrder(t *testing.T) {
	bootChannelTestStore(t)

	const pageSize = 3
	for i, tag := range []string{"Default", "default", "B", "b"} {
		seedAbilityChannel(t, abilityChannelRow{
			name: fmt.Sprintf("tag-order-%d", i), groups: liveGroup, models: "tag-order-model", enabled: true, tag: tag,
		})
	}

	pages := [2][]string{channelTagPage(t, 0, pageSize), channelTagPage(t, pageSize, pageSize)}

	// 同一个库上连续取两次：每一页的结果各自相同。
	for page := range pages {
		offset := page * pageSize
		if again := channelTagPage(t, offset, pageSize); !slices.Equal(again, pages[page]) {
			t.Errorf("同一个库上连续取两次，第 %d 页（offset %d）的标签分别是 %q 与 %q, want 相同", page+1, offset, pages[page], again)
		}
	}

	// 两页按先后合起来，与一页取完时的全部标签逐个相同，个数等于标签总数。
	all := slices.Concat(pages[0], pages[1])
	total, err := channelstore.CountChannelTags("", -1, -1)
	if err != nil {
		t.Fatalf("CountChannelTags 失败: %v", err)
	}
	if every := channelTagPage(t, 0, 2*pageSize); !slices.Equal(all, every) || int64(len(all)) != total {
		t.Errorf("第 1 页与第 2 页合起来的标签 = %q（共 %d 个）, want 与全部标签 %q 逐个相同、共 %d 个", all, len(all), every, total)
	}

	// 列表里的标签都来自写入的四个，b 与 default 两组标签各在列表里：按小写形式去重后恰为 b 与 default。
	lowercase := make([]string, 0, len(all))
	for _, tag := range all {
		lowercase = append(lowercase, strings.ToLower(tag))
	}
	slices.Sort(lowercase)
	if !slices.Equal(slices.Compact(lowercase), []string{"b", "default"}) {
		t.Errorf("两页合起来的标签 %q 按小写形式去重后 = %q, want [b default]", all, slices.Compact(lowercase))
	}

	// 顺序：先按标签名的小写形式升序；小写形式相同的相邻两个标签，先后与本库按标签名排序时相同。
	for i := 1; i < len(all); i++ {
		previous, current := all[i-1], all[i]
		switch strings.Compare(strings.ToLower(previous), strings.ToLower(current)) {
		case 1:
			t.Errorf("标签 %q 排在 %q 之前, want 先按标签名的小写形式升序", previous, current)
		case 0:
			if ordered := databaseTagOrder(t, previous, current); ordered[0] != previous {
				t.Errorf("标签 %q 排在 %q 之前, want 与本库按标签名排序的先后相同: %q", previous, current, ordered)
			}
		}
	}
}

// channelTagPage 取全部渠道的标签页里从 offset 起、至多 limit 个标签，返回标签名的切片。
func channelTagPage(t *testing.T, offset int, limit int) []string {
	t.Helper()

	tags, err := channelstore.ListChannelTags("", -1, -1, offset, limit)
	if err != nil {
		t.Fatalf("ListChannelTags（offset %d, limit %d）失败: %v", offset, limit, err)
	}
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag == nil || *tag == "" {
			t.Fatalf("ListChannelTags（offset %d, limit %d）返回了空标签: %v", offset, limit, tags)
		}
		names = append(names, *tag)
	}
	return names
}

// databaseTagOrder 让数据库按渠道表的 tag 列把 first 与 second 升序排列，返回排好序的两个标签。标签列
// 的排序规则随数据库不同，只有大小写不同的标签之间的先后以这里查到的为准。
func databaseTagOrder(t *testing.T, first string, second string) []string {
	t.Helper()

	pair := []string{first, second}
	var ordered []string
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("? IN ?", clause.Column{Name: "tag"}, pair).Order(clause.OrderByColumn{Column: clause.Column{Name: "tag"}}).
		Pluck("tag", &ordered).Error; err != nil {
		t.Fatalf("按标签名排序读取标签 %q 失败: %v", pair, err)
	}
	if len(ordered) != 2 {
		t.Fatalf("按标签名排序读取标签 %q 得到 %q, want 两个标签各一行", pair, ordered)
	}
	return ordered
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
