package dbmigrate

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/option"
)

// logClientHeaderBackfillMarker 是一次性数据迁移标记，存储在主库 options 表。
// 删除该 options 行可强制重新执行回填（迁移本身幂等）。
const logClientHeaderBackfillMarker = "data_migration.log_client_headers.v1.done"

// logClientHeaderKeys 是从 Other JSON 迁移到专用列的客户端请求头键名。
var logClientHeaderKeys = []string{"ua", "x_title", "http_referer"}

// backfillLogClientHeaderColumns 是一次性数据迁移：
// 将历史日志存放在 Other JSON 里的 ua / x_title / http_referer 回填到新增的专用列，
// 并从 Other JSON 中移除这些已迁移的键，避免历史行长期双份存储。
//
// 背景：这三个客户端请求头原本序列化进 Other 列，现已独立为列作为唯一数据来源。
// 新写入只写列；历史数据需要从 Other JSON 中提取回填，以便检索与展示。
//
// 幂等性：通过 options 表的 data-migration marker 保证只完整执行一次。marker 读取失败时不执行
// 回填；迁移按 id 游标分批推进、单条更新，任意一批查询失败或任意一行更新失败都立即返回带着
// 出错位置与原因的错误，不写 marker，由调用方终止启动，下次启动重试尚未处理的行（迁移本身
// 幂等）；迁移跑完之后写 marker，写入失败同样返回错误。注意 marker 存于主库 DB，日志数据在
// LOG_DB，二者可分离（marker 仅作全局开关）。
func backfillLogClientHeaderColumns() error {
	if dbstore.LOG_DB == nil {
		return errors.New("backfillLogClientHeaderColumns: log database is not connected")
	}
	done, err := optionstore.IsDataMigrationDone(logClientHeaderBackfillMarker)
	if err != nil {
		return fmt.Errorf("backfillLogClientHeaderColumns: %w", err)
	}
	if done {
		return nil
	}

	const batchSize = 1000
	updated := 0
	maxId := 0
	for {
		type logOtherRow struct {
			Id    int    `gorm:"column:id"`
			Other string `gorm:"column:other"`
		}
		var rows []logOtherRow
		err = dbstore.LOG_DB.Model(&logstore.Log{}).
			Select("id, other").
			Where("id > ? AND other <> ''", maxId).
			Order("id asc").
			Limit(batchSize).
			Find(&rows).Error
		if err != nil {
			return fmt.Errorf("backfillLogClientHeaderColumns: query batch failed (maxId=%d): %w", maxId, err)
		}
		if len(rows) == 0 {
			break
		}

		for _, row := range rows {
			updates := extractBackfillUpdates(row.Other)
			if len(updates) == 0 {
				continue
			}
			if err := dbstore.LOG_DB.Model(&logstore.Log{}).Where("id = ?", row.Id).Updates(updates).Error; err != nil {
				return fmt.Errorf("backfillLogClientHeaderColumns: update id=%d failed: %w", row.Id, err)
			}
			updated++
		}

		maxId = rows[len(rows)-1].Id
		if len(rows) < batchSize {
			break
		}
	}

	if err := optionstore.MarkDataMigrationDone(logClientHeaderBackfillMarker); err != nil {
		return fmt.Errorf("backfillLogClientHeaderColumns: %w", err)
	}
	common.SysLog(fmt.Sprintf("backfillLogClientHeaderColumns: completed, %d rows updated", updated))
	return nil
}

// extractBackfillUpdates 从 Other JSON 中提取三个客户端请求头的值，
// 回填到专用列，并同时从 Other JSON 中移除这些已迁移的键（写回 other 列），
// 使历史行的客户端头不再冗余存于两处。仅返回存在且非空的字段。
func extractBackfillUpdates(otherJSON string) map[string]interface{} {
	otherMap, err := common.StrToMap(otherJSON)
	if err != nil || otherMap == nil {
		return nil
	}
	updates := make(map[string]interface{})
	migrated := false
	for _, key := range logClientHeaderKeys {
		if v, ok := otherMap[key].(string); ok && v != "" {
			updates[key] = v
		}
		// 无论该键是否有非空值，只要 Other JSON 中存在该键就删除，
		// 避免空值残留导致以后被认为“未迁移”。
		if _, exists := otherMap[key]; exists {
			delete(otherMap, key)
			migrated = true
		}
	}
	// 同步写回清理后的 Other JSON，保证空对象仍存为 "{}"。
	if migrated {
		updates["other"] = common.MapToJsonStr(otherMap)
	}
	return updates
}
