package dbmigrate

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
)

// logPlatformBackfillMarker 是一次性数据迁移标记，存储在主库 options 表。
// 版本号跟随平台识别规则集：新增或扩展识别规则时递增，已部署实例启动后对
// 存量日志增量重跑识别（仅覆盖 platform 仍为空的行，已识别行不受影响）。
// 删除该 options 行同样可强制重新执行回填（迁移本身幂等）。
const logPlatformBackfillMarker = "data_migration.log_platform.v4.done"

// logPlatformUpdateChunkSize 限制单条 UPDATE 的 id 列表规模：兼容 SQLite 999 个
// 绑定参数与 Oracle 系（DM8）1000 元素 IN 列表的上限。
const logPlatformUpdateChunkSize = 500

// backfillLogPlatforms 是启动路径上按一次性迁移标记调用客户端平台回填：日志库连接尚未建立时返回错误；标记
// 已经在主库 options 表里时不执行；标记读取失败时不执行；回填出错不写标记并返回错误；回填完成之后写标记，
// 写入失败同样返回错误。标记存于主库，日志数据在日志库，二者可分离。
func backfillLogPlatforms() error {
	if dbstore.LOG_DB == nil {
		return errors.New("backfillLogPlatforms: log database is not connected")
	}
	return runMarkedMigration(logPlatformBackfillMarker, "backfillLogPlatforms", logHandleContext(), migrateLogPlatforms)
}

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
	err := forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
		maxId := low
		for {
			var rows []logHeaderRow
			err := ctx.DB().Model(&logstore.Log{}).
				Select("id, ua, x_title, http_referer").
				Where("id > ? AND id <= ? AND platform = '' AND (ua <> '-' OR x_title <> '-' OR http_referer <> '-')", maxId, high).
				Order("id asc").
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
							result := c.DB().Model(&logstore.Log{}).
								Where("id IN ?", ids[start:end]).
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
