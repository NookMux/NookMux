package dbmigrate

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
	"gorm.io/gorm/clause"
)

// logPlatformBackfillMarker 是旧版本程序写在主库 options 表里的一次性迁移标记，与数据版本 log_platforms 对应：存量库里
// 有这个标记时，这个数据版本记为已应用。更早几版的标记（v1 到 v3）没有对应的数据版本，只带着它们的存量实例完整执行
// 一次这个数据版本（只处理 platform 仍为空的行）。平台识别规则再次扩充时新增一个日志库轨道的数据版本。
const logPlatformBackfillMarker = "data_migration.log_platform.v4.done"

// logPlatformUpdateChunkSize 限制单条 UPDATE 的 id 列表规模：兼容 SQLite 999 个
// 绑定参数与 Oracle 系（DM8）1000 元素 IN 列表的上限。
const logPlatformUpdateChunkSize = 500

// migrateLogPlatforms 是数据版本 log_platforms 的函数：用历史日志已落库的
// ua / x_title / http_referer 三列识别客户端平台，把结果回填到 platform 列，使「热门 Agent」等看板维度覆盖存量流量。
//
// 按主键区间遍历全部日志，每个区间里按主键分批读出 platform 为空且三个请求头不全为占位符的行，同批识别结果按
// 平台分组，每组按主键分块整组更新（每块一条 `UPDATE ... WHERE id IN (...)`），一批的更新经 Batch 提交。幂等：
// 只选 platform 为空的行，已有值的行不动，中断之后已经提交的批次保留。任意一批查询或更新出错都立即返回
// 带着出错位置与原因的错误。
//
// 它排在数据版本 log_client_headers 之后：更早期的日志行，三个请求头还在 Other JSON 里，请求头回填没有做完时
// 这一步会跳过它们。
func migrateLogPlatforms(ctx dbschema.Context) error {
	type logHeaderRow struct {
		Id          int    `gorm:"column:id"`
		Ua          string `gorm:"column:ua"`
		XTitle      string `gorm:"column:x_title"`
		HttpReferer string `gorm:"column:http_referer"`
	}
	updated := 0
	err := forEachIDRange(ctx, &frozenmodels.Log{}, func(low, high int) error {
		maxId := low
		for {
			var rows []logHeaderRow
			err := ctx.DB().Model(&frozenmodels.Log{}).
				Select("id", "ua", "x_title", "http_referer").
				Where("? > ? AND ? <= ? AND ? = '' AND (? <> '-' OR ? <> '-' OR ? <> '-')",
					clause.Column{Name: "id"}, maxId, clause.Column{Name: "id"}, high, clause.Column{Name: "platform"},
					clause.Column{Name: "ua"}, clause.Column{Name: "x_title"}, clause.Column{Name: "http_referer"}).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
				Limit(logBackfillBatchSize).
				Find(&rows).Error
			if err != nil {
				return fmt.Errorf("backfillLogPlatforms: query batch failed (maxId=%d): %w", maxId, err)
			}
			if len(rows) == 0 {
				return nil
			}

			idsByPlatform := make(map[string][]int)
			for _, row := range rows {
				platform := logstore.DetectPlatform(row.Ua, row.XTitle, row.HttpReferer)
				if platform == "" {
					continue
				}
				idsByPlatform[platform] = append(idsByPlatform[platform], row.Id)
			}
			// 这一批里有识别出平台的行时才开启提交单元。
			if len(idsByPlatform) > 0 {
				platformRows := 0
				if err := ctx.Batch(func(c dbschema.Context) error {
					for platform, ids := range idsByPlatform {
						for start := 0; start < len(ids); start += logPlatformUpdateChunkSize {
							end := min(start+logPlatformUpdateChunkSize, len(ids))
							result := c.DB().Model(&frozenmodels.Log{}).
								Where("? IN ?", clause.Column{Name: "id"}, ids[start:end]).
								Updates(map[string]interface{}{"platform": platform})
							if result.Error != nil {
								return fmt.Errorf("backfillLogPlatforms: update platform=%s ids[%d:%d) failed: %w", platform, start, end, result.Error)
							}
							platformRows += int(result.RowsAffected)
						}
					}
					return nil
				}); err != nil {
					return err
				}
				updated += platformRows
			}

			maxId = rows[len(rows)-1].Id
			if len(rows) < logBackfillBatchSize {
				return nil
			}
		}
	})
	if err != nil {
		return err
	}

	common.SysLog(fmt.Sprintf("backfillLogPlatforms: completed, %d rows updated", updated))
	return nil
}
