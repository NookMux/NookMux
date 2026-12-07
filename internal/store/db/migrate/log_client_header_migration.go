package dbmigrate

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"gorm.io/gorm/clause"
)

// logClientHeaderBackfillMarker 是旧版本程序写在主库 options 表里的一次性迁移标记，与数据版本 log_client_headers 对应：
// 存量库里有这个标记时，这个数据版本记为已应用。日志库独立部署时标记仍在主库，日志数据在日志库。
const logClientHeaderBackfillMarker = "data_migration.log_client_headers.v1.done"

// logClientHeaderKeys 是从 Other JSON 迁移到专用列的客户端请求头键名。
var logClientHeaderKeys = []string{"ua", "x_title", "http_referer"}

// logBackfillBatchSize 是三个日志回填各自每批读取的行数，一批的更新在一个提交单元里。
const logBackfillBatchSize = 1000

// migrateLogClientHeaders 是数据版本 log_client_headers 的函数：将历史日志存放在 Other JSON 里的
// ua / x_title / http_referer 回填到新增的专用列，并从 Other JSON 中移除这些已迁移的键，避免历史行长期双份存储。
//
// 背景：这三个客户端请求头原本序列化进 Other 列，现已独立为列作为唯一数据来源。
// 新写入只写列；历史数据需要从 Other JSON 中提取回填，以便检索与展示。
//
// 按主键区间遍历全部日志，每个区间里按主键分批读出 Other 不为空的行，有字段要迁移的行逐行更新，
// 一批的更新经 Batch 提交。幂等：迁移过的行 Other 里不再有这三个键，重跑时不产生更新，中断之后已经提交的
// 批次保留。任意一批查询或更新出错都立即返回带着出错位置与原因的错误。
func migrateLogClientHeaders(ctx dbschema.Context) error {
	type logOtherRow struct {
		Id    int    `gorm:"column:id"`
		Other string `gorm:"column:other"`
	}
	updated := 0
	err := forEachIDRange(ctx, &frozenmodels.Log{}, func(low, high int) error {
		maxId := low
		for {
			var rows []logOtherRow
			err := ctx.DB().Model(&frozenmodels.Log{}).
				Select("id", "other").
				Where("? > ? AND ? <= ? AND ? <> ''", clause.Column{Name: "id"}, maxId, clause.Column{Name: "id"}, high, clause.Column{Name: "other"}).
				Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
				Limit(logBackfillBatchSize).
				Find(&rows).Error
			if err != nil {
				return fmt.Errorf("backfillLogClientHeaderColumns: query batch failed (maxId=%d): %w", maxId, err)
			}
			if len(rows) == 0 {
				return nil
			}

			// 先挑出有字段要迁移的行，一批里有要写的行时才开启提交单元。
			type logHeaderUpdate struct {
				id      int
				updates map[string]interface{}
			}
			var pending []logHeaderUpdate
			for _, row := range rows {
				if updates := extractBackfillUpdates(row.Other); len(updates) > 0 {
					pending = append(pending, logHeaderUpdate{id: row.Id, updates: updates})
				}
			}
			if len(pending) > 0 {
				if err := ctx.Batch(func(c dbschema.Context) error {
					for _, update := range pending {
						if err := c.DB().Model(&frozenmodels.Log{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: update.id}).Updates(update.updates).Error; err != nil {
							return fmt.Errorf("backfillLogClientHeaderColumns: update id=%d failed: %w", update.id, err)
						}
					}
					return nil
				}); err != nil {
					return err
				}
				updated += len(pending)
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
