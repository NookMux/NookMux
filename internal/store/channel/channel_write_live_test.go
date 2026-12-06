package channelstore_test

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件验证渠道行与渠道能力的写入保持一致：改渠道的函数把渠道行与能力行放在同一个事务里，
// 任一步失败整体回滚并返回带渠道主键的错误；渠道状态的切换在事务提交之后才同步内存缓存。

// errWriteFailed 是故障注入让写入失败时返回的错误。
var errWriteFailed = errors.New("注入的写入错误")

// statementMatcher 判断一条即将执行的写入语句是否是故障注入的目标。
type statementMatcher func(tx *gorm.DB) bool

// statementOn 命中对 table 的全部写入语句。
func statementOn(table string) statementMatcher {
	return func(tx *gorm.DB) bool {
		return tx.Statement.Table == table
	}
}

// statementsFrom 让 match 从第 from 次命中起生效（从 1 计）。
func statementsFrom(match statementMatcher, from int) statementMatcher {
	var seen atomic.Int64
	return func(tx *gorm.DB) bool {
		if !match(tx) {
			return false
		}
		return seen.Add(1) >= int64(from)
	}
}

// statementOnFrom 命中对 table 的第 from 次及之后的写入语句（从 1 计）。
func statementOnFrom(table string, from int) statementMatcher {
	return statementsFrom(statementOn(table), from)
}

// rawInsertsInto 命中往 table 只插入行的语句。渠道能力经句柄的 InsertIgnore 写入，语句由方言直接发出、
// 不经过模型的插入回调，语句上没有模型，所以按语句文本认表：以「INSERT INTO 表」起头，达梦的写法以
// 「MERGE INTO 表」起头。
func rawInsertsInto(table string) statementMatcher {
	quoted := dbstore.DB.Dialect.Quote(table)
	return func(tx *gorm.DB) bool {
		text := tx.Statement.SQL.String()
		return strings.HasPrefix(text, "INSERT INTO "+quoted) || strings.HasPrefix(text, "MERGE INTO "+quoted)
	}
}

// failBefore 在 kind 类语句（gorm:create、gorm:update、gorm:delete、gorm:raw）执行前拦下 match 命中的语句，
// 让它们带着 errWriteFailed 失败；register 与 remove 是这类语句回调的登记与移除方法。返回的函数
// 撤销注入，测试结束时也会撤销。
func failBefore(t *testing.T, kind string, register func(name string, fn func(*gorm.DB)) error, remove func(name string) error, match statementMatcher) (stop func()) {
	t.Helper()

	var once sync.Once
	name := "channelstore_test:fail_" + kind
	if err := register(name, func(tx *gorm.DB) {
		if match(tx) {
			_ = tx.AddError(errWriteFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	stop = func() {
		once.Do(func() {
			if err := remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// failInsertsInto 让 match 命中的只插入语句在执行前即以 errWriteFailed 失败。
func failInsertsInto(t *testing.T, match statementMatcher) (stop func()) {
	t.Helper()

	raw := dbstore.DB.Callback().Raw()
	return failBefore(t, "gorm:raw", raw.Before("gorm:raw").Register, raw.Remove, match)
}

// failUpdates 让 match 命中的更新语句在执行前即以 errWriteFailed 失败。
func failUpdates(t *testing.T, match statementMatcher) (stop func()) {
	t.Helper()

	updates := dbstore.DB.Callback().Update()
	return failBefore(t, "gorm:update", updates.Before("gorm:update").Register, updates.Remove, match)
}

// failDeletes 让 match 命中的删除语句在执行前即以 errWriteFailed 失败。
func failDeletes(t *testing.T, match statementMatcher) (stop func()) {
	t.Helper()

	deletes := dbstore.DB.Callback().Delete()
	return failBefore(t, "gorm:delete", deletes.Before("gorm:delete").Register, deletes.Remove, match)
}

// captureSysLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。
func captureSysLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultWriter
	gin.DefaultWriter = &buffer
	t.Cleanup(func() { gin.DefaultWriter = previous })
	return &buffer
}

// storedChannelRow 读回渠道 channelID 的模型与分组。
func storedChannelRow(t *testing.T, channelID int) (models, group string) {
	t.Helper()

	var row struct {
		Models string
		Group  string `gorm:"column:group"`
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 失败: %v", channelID, err)
	}
	return row.Models, row.Group
}

// storedChannelTag 读回渠道 channelID 的标签，标签为空时返回空串。
func storedChannelTag(t *testing.T, channelID int) string {
	t.Helper()

	var row struct {
		Tag *string
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Select("tag").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 的标签失败: %v", channelID, err)
	}
	if row.Tag == nil {
		return ""
	}
	return *row.Tag
}

// storedChannelStatus 读回渠道 channelID 的状态与 other_info。
func storedChannelStatus(t *testing.T, channelID int) (status int, otherInfo string) {
	t.Helper()

	var row struct {
		Status    int
		OtherInfo string
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Select("status", "other_info").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 的状态失败: %v", channelID, err)
	}
	return row.Status, row.OtherInfo
}

// channelExists 判断渠道 channelID 是否还在库里。
func channelExists(t *testing.T, channelID int) bool {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelID}).Count(&count).Error; err != nil {
		t.Fatalf("统计渠道 %d 失败: %v", channelID, err)
	}
	return count > 0
}

// storedAbilities 读回渠道 channelID 的全部能力行，每条写成「分组|模型|是否启用|标签」并排序。
func storedAbilities(t *testing.T, channelID int) []string {
	t.Helper()

	var rows []struct {
		Group   string `gorm:"column:group"`
		Model   string
		Enabled bool
		Tag     *string
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelID}).Find(&rows).Error; err != nil {
		t.Fatalf("读回渠道 %d 的能力失败: %v", channelID, err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		tag := ""
		if row.Tag != nil {
			tag = *row.Tag
		}
		out = append(out, row.Group+"|"+row.Model+"|"+strconv.FormatBool(row.Enabled)+"|"+tag)
	}
	slices.Sort(out)
	return out
}

// requireErrorMentioning 断言 err 非 nil、错误链里带有 cause，并且错误文本提到 wants 里的每一段。
func requireErrorMentioning(t *testing.T, err error, cause error, where string, wants ...string) {
	t.Helper()

	if !errors.Is(err, cause) {
		t.Fatalf("%s: err = %v, want %v", where, err, cause)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s 的错误 %q 没有提到 %q", where, err, want)
		}
	}
}

// TestLiveEditChannelByTagRebuildsAbilitiesFromNewValues 按标签改模型、分组并改标签后，这些渠道的能力
// 按新值重建：旧能力消失，新能力的分组、模型与标签都与渠道行一致；不属于该标签的渠道不受影响。
func TestLiveEditChannelByTagRebuildsAbilitiesFromNewValues(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "edit-tag"
	first := seedAbilityChannel(t, abilityChannelRow{name: "edit-first", groups: liveGroup, models: "edit-old", enabled: true, tag: tag})
	second := seedAbilityChannel(t, abilityChannelRow{name: "edit-second", groups: liveGroup, models: "edit-old,edit-old-2", enabled: true, tag: tag})
	bystander := seedAbilityChannel(t, abilityChannelRow{name: "edit-bystander", groups: liveGroup, models: "edit-old", enabled: true, tag: "edit-other-tag"})

	models, group, newTag := "edit-new-1,edit-new-2", vipGroup, "edit-tag-new"
	if err := channelstore.EditChannelByTag(tag, &newTag, nil, &models, &group, nil, nil); err != nil {
		t.Fatalf("EditChannelByTag 失败: %v", err)
	}

	wantAbilities := []string{vipGroup + "|edit-new-1|true|" + newTag, vipGroup + "|edit-new-2|true|" + newTag}
	for _, id := range []int{first, second} {
		if gotModels, gotGroup := storedChannelRow(t, id); gotModels != models || gotGroup != group {
			t.Errorf("编辑后渠道 %d 的模型与分组 = %q, %q, want %q, %q", id, gotModels, gotGroup, models, group)
		}
		if got := storedChannelTag(t, id); got != newTag {
			t.Errorf("编辑后渠道 %d 的标签 = %q, want %q", id, got, newTag)
		}
		if got := storedAbilities(t, id); !slices.Equal(got, wantAbilities) {
			t.Errorf("编辑后渠道 %d 的能力 = %q, want %q", id, got, wantAbilities)
		}
	}

	if gotModels, gotGroup := storedChannelRow(t, bystander); gotModels != "edit-old" || gotGroup != liveGroup {
		t.Errorf("其它标签的渠道被改动：模型与分组 = %q, %q, want %q, %q", gotModels, gotGroup, "edit-old", liveGroup)
	}
	if got, want := storedAbilities(t, bystander), []string{liveGroup + "|edit-old|true|edit-other-tag"}; !slices.Equal(got, want) {
		t.Errorf("其它标签的渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveEditChannelByTagRollsBackWhenAbilitiesRebuildFails 按标签改模型与分组时，其中一个渠道的能力
// 重建失败：整体回滚并返回带渠道主键的错误，渠道行与能力行都保持编辑前的内容。
func TestLiveEditChannelByTagRollsBackWhenAbilitiesRebuildFails(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "edit-tag"
	first := seedAbilityChannel(t, abilityChannelRow{name: "edit-first", groups: liveGroup, models: "edit-old", enabled: true, tag: tag})
	second := seedAbilityChannel(t, abilityChannelRow{name: "edit-second", groups: liveGroup, models: "edit-old", enabled: true, tag: tag})

	stop := failDeletes(t, statementOnFrom("abilities", 2))
	models, group := "edit-new-1,edit-new-2", vipGroup
	err := channelstore.EditChannelByTag(tag, nil, nil, &models, &group, nil, nil)
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力重建失败时 EditChannelByTag")
	if !mentionsEither(err.Error(), first, second) {
		t.Errorf("能力重建失败的错误 %q 没有提到出错的渠道（%d 或 %d）", err, first, second)
	}
	for _, id := range []int{first, second} {
		if gotModels, gotGroup := storedChannelRow(t, id); gotModels != "edit-old" || gotGroup != liveGroup {
			t.Errorf("回滚后渠道 %d 的模型与分组 = %q, %q, want %q, %q", id, gotModels, gotGroup, "edit-old", liveGroup)
		}
		if got, want := storedAbilities(t, id), []string{liveGroup + "|edit-old|true|" + tag}; !slices.Equal(got, want) {
			t.Errorf("回滚后渠道 %d 的能力 = %q, want %q", id, got, want)
		}
	}
}

// mentionsEither 判断文本是否以「channel 主键」的形式提到 id1 或 id2。
func mentionsEither(text string, id1, id2 int) bool {
	return strings.Contains(text, "channel "+strconv.Itoa(id1)) || strings.Contains(text, "channel "+strconv.Itoa(id2))
}

// TestLiveEditChannelByTagRollsBackWhenChannelReloadFails 按标签改模型与分组时，更新渠道行之后读回渠道
// 失败：返回带渠道主键的错误并回滚，渠道行与能力行都保持编辑前的内容。
func TestLiveEditChannelByTagRollsBackWhenChannelReloadFails(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "edit-reload"
	id := seedAbilityChannel(t, abilityChannelRow{name: "edit-reload", groups: liveGroup, models: "edit-old", enabled: true, tag: tag})

	// 对 channels 的读取依次是取标签下的渠道主键、读回更新后的渠道；只让第二次失败
	stop := failReads(t, tableReadsFrom("channels", 2))
	models, group := "edit-new", vipGroup
	err := channelstore.EditChannelByTag(tag, nil, nil, &models, &group, nil, nil)
	stop()
	requireErrorMentioning(t, err, errReadFailed, "读回渠道失败时 EditChannelByTag", "channel "+strconv.Itoa(id))

	if gotModels, gotGroup := storedChannelRow(t, id); gotModels != "edit-old" || gotGroup != liveGroup {
		t.Errorf("回滚后渠道的模型与分组 = %q, %q, want %q, %q", gotModels, gotGroup, "edit-old", liveGroup)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|edit-old|true|" + tag}; !slices.Equal(got, want) {
		t.Errorf("回滚后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveEditChannelByTagKeepsTagsInStep 只改标签时能力行跟随渠道改标签；能力行改标签失败时渠道行
// 的标签随之回滚。
func TestLiveEditChannelByTagKeepsTagsInStep(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "retag-old"
	id := seedAbilityChannel(t, abilityChannelRow{name: "retag", groups: liveGroup, models: "retag-model", enabled: true, tag: tag})

	newTag := "retag-new"
	if err := channelstore.EditChannelByTag(tag, &newTag, nil, nil, nil, nil, nil); err != nil {
		t.Fatalf("EditChannelByTag 改标签失败: %v", err)
	}
	if got := storedChannelTag(t, id); got != newTag {
		t.Errorf("改标签后渠道的标签 = %q, want %q", got, newTag)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|retag-model|true|" + newTag}; !slices.Equal(got, want) {
		t.Errorf("改标签后渠道的能力 = %q, want %q", got, want)
	}

	stop := failUpdates(t, statementOn("abilities"))
	another := "retag-third"
	err := channelstore.EditChannelByTag(newTag, &another, nil, nil, nil, nil, nil)
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力行改标签失败时 EditChannelByTag")
	if got := storedChannelTag(t, id); got != newTag {
		t.Errorf("回滚后渠道的标签 = %q, want %q", got, newTag)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|retag-model|true|" + newTag}; !slices.Equal(got, want) {
		t.Errorf("回滚后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveChannelUpdateRebuildsAbilitiesFromStoredRow 保存渠道后按数据库里的渠道行重建能力：调用方
// 没有携带的字段（零值字段不写库）以数据库里原有的值为准，能力的标签与渠道行一致。
func TestLiveChannelUpdateRebuildsAbilitiesFromStoredRow(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "update-tag"
	id := seedAbilityChannel(t, abilityChannelRow{name: "update-row", groups: liveGroup, models: "update-old", enabled: true, tag: tag})

	channelRow, err := channelstore.GetChannelById(id, true)
	if err != nil {
		t.Fatalf("读取渠道 %d 失败: %v", id, err)
	}
	channelRow.Models = "update-new"
	channelRow.Group = vipGroup
	channelRow.Tag = nil
	if err := channelRow.Update(); err != nil {
		t.Fatalf("Update 失败: %v", err)
	}

	if gotModels, gotGroup := storedChannelRow(t, id); gotModels != "update-new" || gotGroup != vipGroup {
		t.Errorf("保存后渠道的模型与分组 = %q, %q, want %q, %q", gotModels, gotGroup, "update-new", vipGroup)
	}
	if got := storedChannelTag(t, id); got != tag {
		t.Errorf("保存后渠道的标签 = %q, want %q", got, tag)
	}
	if got, want := storedAbilities(t, id), []string{vipGroup + "|update-new|true|" + tag}; !slices.Equal(got, want) {
		t.Errorf("保存后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveChannelUpdateRollsBackWhenReloadFails 保存渠道之后读回渠道失败：返回错误并回滚，渠道行与
// 能力行都保持修改前的内容。
func TestLiveChannelUpdateRollsBackWhenReloadFails(t *testing.T) {
	bootChannelTestStore(t)

	id := seedAbilityChannel(t, abilityChannelRow{name: "update-reload", groups: liveGroup, models: "update-old", enabled: true, tag: "update-tag"})
	channelRow, err := channelstore.GetChannelById(id, true)
	if err != nil {
		t.Fatalf("读取渠道 %d 失败: %v", id, err)
	}
	channelRow.Models = "update-new"
	channelRow.Group = vipGroup

	stop := failReads(t, tableReadsFrom("channels", 1))
	err = channelRow.Update()
	stop()
	requireErrorMentioning(t, err, errReadFailed, "读回渠道失败时 Update", "channel "+strconv.Itoa(id))

	if gotModels, gotGroup := storedChannelRow(t, id); gotModels != "update-old" || gotGroup != liveGroup {
		t.Errorf("回滚后渠道的模型与分组 = %q, %q, want %q, %q", gotModels, gotGroup, "update-old", liveGroup)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|update-old|true|update-tag"}; !slices.Equal(got, want) {
		t.Errorf("回滚后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveChannelUpdateRollsBackWhenAbilitiesRebuildFails 保存渠道后重建能力失败：返回带渠道主键的
// 错误并回滚，渠道行与能力行都保持修改前的内容。
func TestLiveChannelUpdateRollsBackWhenAbilitiesRebuildFails(t *testing.T) {
	bootChannelTestStore(t)

	id := seedAbilityChannel(t, abilityChannelRow{name: "update-abilities", groups: liveGroup, models: "update-old", enabled: true, tag: "update-tag"})
	channelRow, err := channelstore.GetChannelById(id, true)
	if err != nil {
		t.Fatalf("读取渠道 %d 失败: %v", id, err)
	}
	channelRow.Models = "update-new"

	stop := failDeletes(t, statementOn("abilities"))
	err = channelRow.Update()
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力重建失败时 Update")

	if gotModels, gotGroup := storedChannelRow(t, id); gotModels != "update-old" || gotGroup != liveGroup {
		t.Errorf("回滚后渠道的模型与分组 = %q, %q, want %q, %q", gotModels, gotGroup, "update-old", liveGroup)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|update-old|true|update-tag"}; !slices.Equal(got, want) {
		t.Errorf("回滚后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveChannelInsertAndDeleteKeepAbilitiesInStep 新建渠道时渠道行与能力行一起落库，能力写入失败时
// 渠道行不落库；删除渠道时两行一起删除，能力删除失败时渠道行保留。
func TestLiveChannelInsertAndDeleteKeepAbilitiesInStep(t *testing.T) {
	bootChannelTestStore(t)

	newChannel := func() *channelstore.Channel {
		return &channelstore.Channel{
			Type:   constant.ChannelTypeOpenAI,
			Key:    "sk-insert",
			Name:   "insert-channel",
			Status: common.ChannelStatusEnabled,
			Models: "insert-model",
			Group:  liveGroup,
		}
	}

	failed := newChannel()
	stop := failInsertsInto(t, rawInsertsInto("abilities"))
	err := failed.Insert()
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力写入失败时 Insert")
	if channelExists(t, failed.Id) {
		t.Errorf("能力写入失败后渠道 %d 仍然落库", failed.Id)
	}

	inserted := newChannel()
	if err := inserted.Insert(); err != nil {
		t.Fatalf("Insert 失败: %v", err)
	}
	if got, want := storedAbilities(t, inserted.Id), []string{liveGroup + "|insert-model|true|"}; !slices.Equal(got, want) {
		t.Fatalf("新建渠道的能力 = %q, want %q", got, want)
	}

	stop = failDeletes(t, statementOn("abilities"))
	err = inserted.Delete()
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力删除失败时 Delete")
	if !channelExists(t, inserted.Id) {
		t.Fatalf("能力删除失败后渠道 %d 被删掉了", inserted.Id)
	}
	if got := storedAbilities(t, inserted.Id); len(got) != 1 {
		t.Errorf("能力删除失败后渠道的能力 = %q, want 仍是 1 条", got)
	}

	if err := inserted.Delete(); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if channelExists(t, inserted.Id) {
		t.Errorf("Delete 之后渠道 %d 仍在库里", inserted.Id)
	}
	if got := storedAbilities(t, inserted.Id); len(got) != 0 {
		t.Errorf("Delete 之后渠道的能力 = %q, want 空", got)
	}
}

// TestLiveBatchInsertChannelsKeepsAbilitiesInStep 批量新建渠道时每个渠道的渠道行与它自己的能力行一起
// 落库，能力行挂在各自的渠道上；其中一个渠道的能力写入失败时这一批渠道都不落库。空列表不写库。
func TestLiveBatchInsertChannelsKeepsAbilitiesInStep(t *testing.T) {
	bootChannelTestStore(t)

	if err := channelstore.BatchInsertChannels(nil); err != nil {
		t.Fatalf("空列表的 BatchInsertChannels 失败: %v", err)
	}
	if got, want := channelCount(t), int64(0); got != want {
		t.Fatalf("空列表的 BatchInsertChannels 之后渠道数 = %d, want %d", got, want)
	}

	failed := []channelstore.Channel{
		{Name: "batch-failed-first", Type: constant.ChannelTypeOpenAI, Key: "sk-batch-1", Status: common.ChannelStatusEnabled, Models: "batch-model-1", Group: liveGroup},
		{Name: "batch-failed-second", Type: constant.ChannelTypeOpenAI, Key: "sk-batch-2", Status: common.ChannelStatusEnabled, Models: "batch-model-2", Group: liveGroup},
	}
	// 每个渠道的能力各是一条插入语句，只让第二个渠道的那条失败
	stop := failInsertsInto(t, statementsFrom(rawInsertsInto("abilities"), 2))
	err := channelstore.BatchInsertChannels(failed)
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "第二个渠道的能力写入失败时 BatchInsertChannels")
	if got, want := channelCount(t), int64(0); got != want {
		t.Errorf("回滚后渠道数 = %d, want %d", got, want)
	}

	inserted := []channelstore.Channel{
		{Name: "batch-first", Type: constant.ChannelTypeOpenAI, Key: "sk-batch-3", Status: common.ChannelStatusEnabled, Models: "batch-model-3", Group: liveGroup},
		{Name: "batch-second", Type: constant.ChannelTypeOpenAI, Key: "sk-batch-4", Status: common.ChannelStatusEnabled, Models: "batch-model-4,batch-model-5", Group: liveGroup},
	}
	if err := channelstore.BatchInsertChannels(inserted); err != nil {
		t.Fatalf("BatchInsertChannels 失败: %v", err)
	}
	if inserted[0].Id == 0 || inserted[1].Id == 0 || inserted[0].Id == inserted[1].Id {
		t.Fatalf("批量插入后渠道的主键 = %d, %d, want 两个不同的非零值", inserted[0].Id, inserted[1].Id)
	}
	wantAbilities := [][]string{
		{liveGroup + "|batch-model-3|true|"},
		{liveGroup + "|batch-model-4|true|", liveGroup + "|batch-model-5|true|"},
	}
	for i, channel := range inserted {
		if !channelExists(t, channel.Id) {
			t.Errorf("批量插入后渠道 %d 不在库里", channel.Id)
		}
		if got := storedAbilities(t, channel.Id); !slices.Equal(got, wantAbilities[i]) {
			t.Errorf("批量插入后渠道 %d 的能力 = %q, want %q", channel.Id, got, wantAbilities[i])
		}
	}
}

// channelCount 返回渠道表里的渠道数。
func channelCount(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&channelstore.Channel{}).Count(&count).Error; err != nil {
		t.Fatalf("统计渠道数失败: %v", err)
	}
	return count
}

// TestLiveChannelsStatusByTagKeepsAbilitiesInStep 按标签停用、启用渠道时渠道行与能力行一起变化；
// 能力行更新失败时渠道行随之回滚。
func TestLiveChannelsStatusByTagKeepsAbilitiesInStep(t *testing.T) {
	bootChannelTestStore(t)

	const tag = "status-tag"
	first := seedAbilityChannel(t, abilityChannelRow{name: "status-first", groups: liveGroup, models: "status-model", enabled: true, tag: tag})
	second := seedAbilityChannel(t, abilityChannelRow{name: "status-second", groups: liveGroup, models: "status-model", enabled: true, tag: tag})
	ids := []int{first, second}

	stop := failUpdates(t, statementOn("abilities"))
	err := channelstore.DisableChannelByTag(tag)
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力行更新失败时 DisableChannelByTag")
	for _, id := range ids {
		if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusEnabled {
			t.Errorf("回滚后渠道 %d 的状态 = %d, want %d", id, status, common.ChannelStatusEnabled)
		}
	}

	if err := channelstore.DisableChannelByTag(tag); err != nil {
		t.Fatalf("DisableChannelByTag 失败: %v", err)
	}
	for _, id := range ids {
		if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusManuallyDisabled {
			t.Errorf("停用后渠道 %d 的状态 = %d, want %d", id, status, common.ChannelStatusManuallyDisabled)
		}
		if got, want := storedAbilities(t, id), []string{liveGroup + "|status-model|false|" + tag}; !slices.Equal(got, want) {
			t.Errorf("停用后渠道 %d 的能力 = %q, want %q", id, got, want)
		}
	}

	if err := channelstore.EnableChannelByTag(tag); err != nil {
		t.Fatalf("EnableChannelByTag 失败: %v", err)
	}
	for _, id := range ids {
		if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusEnabled {
			t.Errorf("启用后渠道 %d 的状态 = %d, want %d", id, status, common.ChannelStatusEnabled)
		}
		if got, want := storedAbilities(t, id), []string{liveGroup + "|status-model|true|" + tag}; !slices.Equal(got, want) {
			t.Errorf("启用后渠道 %d 的能力 = %q, want %q", id, got, want)
		}
	}
}

// TestLiveUpdateChannelStatusChangesChannelAndAbilitiesTogether 单 Key 渠道切换状态时渠道行与能力行
// 一起变化，状态原因写进 other_info；渠道已经处于目标状态时没有写入。
func TestLiveUpdateChannelStatusChangesChannelAndAbilitiesTogether(t *testing.T) {
	bootChannelTestStore(t)

	id := seedAbilityChannel(t, abilityChannelRow{name: "status-single", groups: liveGroup, models: "status-model", enabled: true})

	updated, err := channelstore.UpdateChannelStatus(id, "", common.ChannelStatusAutoDisabled, "quota exhausted")
	if err != nil || !updated {
		t.Fatalf("停用渠道: updated = %v, err = %v, want true 与 nil", updated, err)
	}
	status, otherInfo := storedChannelStatus(t, id)
	if status != common.ChannelStatusAutoDisabled {
		t.Errorf("停用后渠道的状态 = %d, want %d", status, common.ChannelStatusAutoDisabled)
	}
	if !strings.Contains(otherInfo, "quota exhausted") {
		t.Errorf("停用后渠道的 other_info = %q, want 含停用原因", otherInfo)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|status-model|false|"}; !slices.Equal(got, want) {
		t.Errorf("停用后渠道的能力 = %q, want %q", got, want)
	}

	updated, err = channelstore.UpdateChannelStatus(id, "", common.ChannelStatusAutoDisabled, "quota exhausted again")
	if err != nil || updated {
		t.Fatalf("再次停用已是停用状态的渠道: updated = %v, err = %v, want false 与 nil", updated, err)
	}

	updated, err = channelstore.UpdateChannelStatus(id, "", common.ChannelStatusEnabled, "")
	if err != nil || !updated {
		t.Fatalf("启用渠道: updated = %v, err = %v, want true 与 nil", updated, err)
	}
	if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusEnabled {
		t.Errorf("启用后渠道的状态 = %d, want %d", status, common.ChannelStatusEnabled)
	}
	if got, want := storedAbilities(t, id), []string{liveGroup + "|status-model|true|"}; !slices.Equal(got, want) {
		t.Errorf("启用后渠道的能力 = %q, want %q", got, want)
	}
}

// TestLiveUpdateChannelStatusDisablesChannelAfterLastKey 多 Key 渠道逐个停用 Key：还有可用 Key 时渠道与
// 能力行保持启用；最后一个可用 Key 停用后渠道与能力行一起停用。
func TestLiveUpdateChannelStatusDisablesChannelAfterLastKey(t *testing.T) {
	bootChannelTestStore(t)

	channel := &channelstore.Channel{
		Type:        constant.ChannelTypeOpenAI,
		Key:         "sk-multi-1\nsk-multi-2",
		Name:        "multi-key",
		Status:      common.ChannelStatusEnabled,
		Models:      "multi-key-model",
		Group:       liveGroup,
		ChannelInfo: channelstore.ChannelInfo{IsMultiKey: true, MultiKeySize: 2},
	}
	if err := channel.Insert(); err != nil {
		t.Fatalf("新建多 Key 渠道失败: %v", err)
	}

	updated, err := channelstore.UpdateChannelStatus(channel.Id, "sk-multi-1", common.ChannelStatusAutoDisabled, "key 1 failed")
	if err != nil || !updated {
		t.Fatalf("停用第一个 Key: updated = %v, err = %v, want true 与 nil", updated, err)
	}
	if status, _ := storedChannelStatus(t, channel.Id); status != common.ChannelStatusEnabled {
		t.Errorf("停用第一个 Key 后渠道的状态 = %d, want %d", status, common.ChannelStatusEnabled)
	}
	if got, want := storedAbilities(t, channel.Id), []string{liveGroup + "|multi-key-model|true|"}; !slices.Equal(got, want) {
		t.Errorf("停用第一个 Key 后渠道的能力 = %q, want %q", got, want)
	}

	updated, err = channelstore.UpdateChannelStatus(channel.Id, "sk-multi-2", common.ChannelStatusAutoDisabled, "key 2 failed")
	if err != nil || !updated {
		t.Fatalf("停用第二个 Key: updated = %v, err = %v, want true 与 nil", updated, err)
	}
	status, otherInfo := storedChannelStatus(t, channel.Id)
	if status != common.ChannelStatusAutoDisabled {
		t.Errorf("停用最后一个 Key 后渠道的状态 = %d, want %d", status, common.ChannelStatusAutoDisabled)
	}
	if !strings.Contains(otherInfo, "All keys are disabled") {
		t.Errorf("停用最后一个 Key 后渠道的 other_info = %q, want 含全部 Key 停用的原因", otherInfo)
	}
	if got, want := storedAbilities(t, channel.Id), []string{liveGroup + "|multi-key-model|false|"}; !slices.Equal(got, want) {
		t.Errorf("停用最后一个 Key 后渠道的能力 = %q, want %q", got, want)
	}

	updated, err = channelstore.UpdateChannelStatus(channel.Id, "sk-multi-1", common.ChannelStatusAutoDisabled, "again")
	if err != nil || updated {
		t.Fatalf("渠道已是自动禁用状态时再次停用: updated = %v, err = %v, want false 与 nil", updated, err)
	}
}

// TestLiveUpdateChannelStatusReportsLoadFailure 读取渠道失败时状态切换按带渠道主键的错误返回，没有写入。
func TestLiveUpdateChannelStatusReportsLoadFailure(t *testing.T) {
	bootChannelTestStore(t)

	id := seedAbilityChannel(t, abilityChannelRow{name: "status-load", groups: liveGroup, models: "status-model", enabled: true})

	stop := failReads(t, tableReads("channels"))
	updated, err := channelstore.UpdateChannelStatus(id, "", common.ChannelStatusAutoDisabled, "probe")
	stop()
	requireErrorMentioning(t, err, errReadFailed, "读取渠道失败时 UpdateChannelStatus", "channel "+strconv.Itoa(id))
	if updated {
		t.Errorf("读取渠道失败时 updated = true, want false")
	}
	if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusEnabled {
		t.Errorf("读取渠道失败后渠道的状态 = %d, want %d", status, common.ChannelStatusEnabled)
	}
}

// TestLiveUpdateChannelStatusRollsBackWhenAbilitiesUpdateFails 能力行更新失败时状态切换按带渠道主键的
// 错误返回，渠道行回滚；内存缓存开启时缓存里的渠道同样保持原状态，直到某次切换提交成功。
func TestLiveUpdateChannelStatusRollsBackWhenAbilitiesUpdateFails(t *testing.T) {
	bootChannelTestStore(t)

	for _, memoryCache := range []bool{false, true} {
		name := "内存缓存关闭"
		if memoryCache {
			name = "内存缓存开启"
		}
		t.Run(name, func(t *testing.T) {
			useMemoryCache(t, memoryCache)
			model := "status-rollback-model"
			channelName := "status-rollback"
			if memoryCache {
				channelName = "status-rollback-cached"
			}
			id := seedAbilityChannel(t, abilityChannelRow{name: channelName, groups: liveGroup, models: model, enabled: true})
			if memoryCache {
				if err := channelstore.InitChannelCache(); err != nil {
					t.Fatalf("重建渠道缓存失败: %v", err)
				}
			}
			assertStillEnabled := func(where string) {
				t.Helper()
				if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusEnabled {
					t.Errorf("%s：渠道的状态 = %d, want %d", where, status, common.ChannelStatusEnabled)
				}
				if got, want := storedAbilities(t, id), []string{liveGroup + "|" + model + "|true|"}; !slices.Equal(got, want) {
					t.Errorf("%s：渠道的能力 = %q, want %q", where, got, want)
				}
				selected, err := channelstore.GetRandomSatisfiedChannel(liveGroup, model, 0, -1, 0)
				if err != nil || selected == nil || selected.Id != id {
					t.Errorf("%s：选渠道 = %v, err = %v, want 渠道 %d", where, selected, err, id)
				}
			}
			assertNotRoutable := func(where string) {
				t.Helper()
				selected, err := channelstore.GetRandomSatisfiedChannel(liveGroup, model, 0, -1, 0)
				if err != nil || selected != nil {
					t.Errorf("%s：选渠道 = %v, err = %v, want 空渠道", where, selected, err)
				}
			}

			stop := failUpdates(t, statementOn("abilities"))
			updated, err := channelstore.UpdateChannelStatus(id, "", common.ChannelStatusAutoDisabled, "probe")
			stop()
			requireErrorMentioning(t, err, errWriteFailed, "能力行更新失败时 UpdateChannelStatus", "channel "+strconv.Itoa(id))
			if updated {
				t.Errorf("能力行更新失败时 updated = true, want false")
			}
			assertStillEnabled("能力行更新失败之后")

			updated, err = channelstore.UpdateChannelStatus(id, "", common.ChannelStatusAutoDisabled, "probe")
			if err != nil || !updated {
				t.Fatalf("故障排除后停用渠道: updated = %v, err = %v, want true 与 nil", updated, err)
			}
			if status, _ := storedChannelStatus(t, id); status != common.ChannelStatusAutoDisabled {
				t.Errorf("故障排除后渠道的状态 = %d, want %d", status, common.ChannelStatusAutoDisabled)
			}
			assertNotRoutable("故障排除后")
		})
	}
}

// TestLiveIsChannelEnabledForGroupModelLogsCountFailure 内存缓存关闭时统计渠道能力失败：渠道按不可用
// 处理，错误连同分组、模型与渠道主键记入系统错误日志。
func TestLiveIsChannelEnabledForGroupModelLogsCountFailure(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, false)

	high, _ := seedTwoPriorityChannels(t)
	if !channelstore.IsChannelEnabledForGroupModel(liveGroup, highModel, high) {
		t.Fatalf("用例前提：渠道 %d 应在分组 %s 下启用模型 %s", high, liveGroup, highModel)
	}

	logs := captureSysError(t)
	stop := failReads(t, tableCounts("abilities"))
	enabled := channelstore.IsChannelEnabledForGroupModel(liveGroup, highModel, high)
	enabledAny := channelstore.IsChannelEnabledForAnyGroupModel([]string{liveGroup}, highModel, high)
	stop()
	if enabled || enabledAny {
		t.Errorf("统计失败时渠道仍被判为启用: IsChannelEnabledForGroupModel = %v, IsChannelEnabledForAnyGroupModel = %v", enabled, enabledAny)
	}
	for _, want := range []string{errReadFailed.Error(), liveGroup, highModel, "channel " + strconv.Itoa(high)} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("统计失败时的系统错误日志 = %q, want 含 %q", logs.String(), want)
		}
	}
}

// TestLiveFixAbilityReturnsErrorWhenAbilitiesRebuildFails 重建渠道能力时有渠道的能力行写入失败：能力表
// 与渠道不一致，按 ErrAbilitiesNotRebuilt 返回成功与失败的渠道数，内存渠道缓存保持上一次构建的
// 内容；失败连同渠道主键与原因记入系统错误日志，不进普通系统日志。排除故障后重建全部成功并刷新缓存。
func TestLiveFixAbilityReturnsErrorWhenAbilitiesRebuildFails(t *testing.T) {
	bootChannelTestStore(t)
	useMemoryCache(t, true)

	seedAbilityChannel(t, abilityChannelRow{name: "fix-first", groups: liveGroup, models: "fix-a", enabled: true})
	second := seedAbilityChannel(t, abilityChannelRow{name: "fix-second", groups: liveGroup, models: "fix-b", enabled: true})
	if err := channelstore.InitChannelCache(); err != nil {
		t.Fatalf("重建渠道缓存失败: %v", err)
	}
	logs := captureSysLog(t)
	errorLogs := captureSysError(t)

	// 重建时对 abilities 的写入依次是两个渠道的能力；只让第二个失败。
	stop := failInsertsInto(t, statementsFrom(rawInsertsInto("abilities"), 2))
	successCount, failCount, err := channelstore.FixAbility()
	stop()
	if !errors.Is(err, channelstore.ErrAbilitiesNotRebuilt) {
		t.Fatalf("能力写入失败时 FixAbility: err = %v, want 包装 %v", err, channelstore.ErrAbilitiesNotRebuilt)
	}
	if successCount != 1 || failCount != 1 {
		t.Errorf("能力写入失败时 FixAbility 的成功数与失败数 = %d, %d, want 1 与 1", successCount, failCount)
	}
	const failurePrefix = "Add abilities for channel "
	requireLogLineMentioning(t, errorLogs, failurePrefix+strconv.Itoa(second)+" failed", errWriteFailed.Error())
	if strings.Contains(logs.String(), failurePrefix) {
		t.Errorf("能力写入失败同时出现在普通系统日志里: %q", logs.String())
	}
	// 数据库里第二个渠道的能力没有写入，缓存没有重建：它仍能从缓存里选中
	selected, err := channelstore.GetRandomSatisfiedChannel(liveGroup, "fix-b", 0, -1, 0)
	if err != nil || selected == nil || selected.Id != second {
		t.Errorf("重建失败后从缓存选渠道: channel = %v, err = %v, want 渠道 %d", selected, err, second)
	}

	successCount, failCount, err = channelstore.FixAbility()
	if err != nil || successCount != 2 || failCount != 0 {
		t.Fatalf("排除故障后 FixAbility: 成功数 = %d, 失败数 = %d, err = %v, want 2, 0 与 nil", successCount, failCount, err)
	}
	for model, want := range map[string]string{"fix-a": "fix-first", "fix-b": "fix-second"} {
		selected, err = channelstore.GetRandomSatisfiedChannel(liveGroup, model, 0, -1, 0)
		if err != nil || selected == nil || selected.Name != want {
			t.Errorf("重建后从缓存为模型 %s 选渠道: channel = %v, err = %v, want %s", model, selected, err, want)
		}
	}
}

// TestLiveDeleteDisabledChannelRemovesAbilitiesTogether 删除全部已停用渠道时，自动禁用与手动停用的
// 渠道连同它们的能力行一起删除，启用的渠道及其能力不受影响；能力行删除失败时渠道行随之回滚。
func TestLiveDeleteDisabledChannelRemovesAbilitiesTogether(t *testing.T) {
	bootChannelTestStore(t)

	autoDisabled := seedAbilityChannel(t, abilityChannelRow{name: "delete-auto", groups: liveGroup, models: "delete-model", enabled: false})
	manualDisabled := seedAbilityChannel(t, abilityChannelRow{name: "delete-manual", groups: liveGroup, models: "delete-model", enabled: false})
	enabled := seedAbilityChannel(t, abilityChannelRow{name: "delete-enabled", groups: liveGroup, models: "delete-model", enabled: true})
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: manualDisabled}).Update("status", common.ChannelStatusManuallyDisabled).Error; err != nil {
		t.Fatalf("把渠道 %d 改为手动停用失败: %v", manualDisabled, err)
	}
	disabled := []int{autoDisabled, manualDisabled}

	stop := failDeletes(t, statementOn("abilities"))
	deleted, err := channelstore.DeleteDisabledChannel()
	stop()
	requireErrorMentioning(t, err, errWriteFailed, "能力行删除失败时 DeleteDisabledChannel")
	if deleted != 0 {
		t.Errorf("能力行删除失败时 DeleteDisabledChannel 报告删除了 %d 个渠道, want 0", deleted)
	}
	for _, id := range disabled {
		if !channelExists(t, id) {
			t.Errorf("回滚后已停用的渠道 %d 被删掉了", id)
		}
	}

	deleted, err = channelstore.DeleteDisabledChannel()
	if err != nil || deleted != int64(len(disabled)) {
		t.Fatalf("DeleteDisabledChannel: 删除 %d 个渠道, err = %v, want %d 个与 nil", deleted, err, len(disabled))
	}
	for _, id := range disabled {
		if channelExists(t, id) {
			t.Errorf("删除后已停用的渠道 %d 仍在库里", id)
		}
		if got := storedAbilities(t, id); len(got) != 0 {
			t.Errorf("删除后渠道 %d 的能力 = %q, want 空", id, got)
		}
	}
	if !channelExists(t, enabled) {
		t.Errorf("启用的渠道 %d 被删掉了", enabled)
	}
	if got, want := storedAbilities(t, enabled), []string{liveGroup + "|delete-model|true|"}; !slices.Equal(got, want) {
		t.Errorf("启用的渠道 %d 的能力 = %q, want %q", enabled, got, want)
	}
}
