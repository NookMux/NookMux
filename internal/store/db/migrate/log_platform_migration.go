package dbmigrate

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/option"
)

// logPlatformBackfillMarker 是一次性数据迁移标记，存储在主库 options 表。
// 版本号跟随平台识别规则集：新增或扩展识别规则时递增，已部署实例启动后对
// 存量日志增量重跑识别（仅覆盖 platform 仍为空的行，已识别行不受影响）。
// 删除该 options 行同样可强制重新执行回填（迁移本身幂等）。
const logPlatformBackfillMarker = "data_migration.log_platform.v4.done"

// backfillLogPlatforms 是一次性数据迁移：
// 用历史日志已落库的 ua / x_title / http_referer 三列识别客户端平台，
// 把结果回填到 platform 列，使「热门 Agent」等看板维度覆盖存量流量。
//
// 挂载顺序要求在 backfillLogClientHeaderColumns 之后执行，保证更早期的
// 历史行（三头尚在 Other JSON 中）已完成列回填，否则会被本迁移跳过且
// marker 落地后不再补跑。
//
// 幂等性：通过 options 表的 data-migration marker 保证只完整执行一次。marker 读取失败时不执行
// 回填；迁移按 id 游标分批推进，同批识别结果按平台分组后整组批量更新（每组一条
// `UPDATE ... WHERE id IN (...)`），避免逐行更新的往返与提交开销。任意一批查询失败或任意一组
// 更新失败都立即返回带着出错位置与原因的错误，不写 marker，由调用方终止启动，下次启动重试
// 尚未处理的行（迁移本身幂等）；迁移跑完之后写 marker，写入失败同样返回错误。marker 存于
// 主库 DB，日志数据在 LOG_DB，二者可分离（marker 仅作全局开关）。
func backfillLogPlatforms() error {
	if dbstore.LOG_DB == nil {
		return errors.New("backfillLogPlatforms: log database is not connected")
	}
	done, err := optionstore.IsDataMigrationDone(logPlatformBackfillMarker)
	if err != nil {
		return fmt.Errorf("backfillLogPlatforms: %w", err)
	}
	if done {
		return nil
	}

	const batchSize = 1000
	// updateChunkSize 限制单条 UPDATE 的 id 列表规模：兼容 SQLite 999 个
	// 绑定参数与 Oracle 系（DM8）1000 元素 IN 列表的上限。
	const updateChunkSize = 500
	updated := 0
	maxId := 0
	for {
		type logHeaderRow struct {
			Id          int    `gorm:"column:id"`
			Ua          string `gorm:"column:ua"`
			XTitle      string `gorm:"column:x_title"`
			HttpReferer string `gorm:"column:http_referer"`
		}
		var rows []logHeaderRow
		err = dbstore.LOG_DB.Model(&logstore.Log{}).
			Select("id, ua, x_title, http_referer").
			Where("id > ? AND platform = '' AND (ua <> '-' OR x_title <> '-' OR http_referer <> '-')", maxId).
			Order("id asc").
			Limit(batchSize).
			Find(&rows).Error
		if err != nil {
			return fmt.Errorf("backfillLogPlatforms: query batch failed (maxId=%d): %w", maxId, err)
		}
		if len(rows) == 0 {
			break
		}

		idsByPlatform := make(map[string][]int)
		for _, row := range rows {
			platform := logstore.DetectPlatform(row.Ua, row.XTitle, row.HttpReferer)
			if platform == "" {
				continue
			}
			idsByPlatform[platform] = append(idsByPlatform[platform], row.Id)
		}
		for platform, ids := range idsByPlatform {
			for start := 0; start < len(ids); start += updateChunkSize {
				end := min(start+updateChunkSize, len(ids))
				result := dbstore.LOG_DB.Model(&logstore.Log{}).
					Where("id IN ?", ids[start:end]).
					Updates(map[string]interface{}{"platform": platform})
				if result.Error != nil {
					return fmt.Errorf("backfillLogPlatforms: update platform=%s ids[%d:%d) failed: %w", platform, start, end, result.Error)
				}
				updated += int(result.RowsAffected)
			}
		}

		maxId = rows[len(rows)-1].Id
		if len(rows) < batchSize {
			break
		}
	}

	if err := optionstore.MarkDataMigrationDone(logPlatformBackfillMarker); err != nil {
		return fmt.Errorf("backfillLogPlatforms: %w", err)
	}
	common.SysLog(fmt.Sprintf("backfillLogPlatforms: completed, %d rows updated", updated))
	return nil
}
