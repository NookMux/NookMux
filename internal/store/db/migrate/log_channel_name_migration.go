package dbmigrate

import (
	"errors"
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/option"
)

// logChannelNameBackfillMarker 是一次性数据迁移标记，存储在主库 options 表。
// 删除该 options 行可强制重新执行回填（迁移本身幂等）。
const logChannelNameBackfillMarker = "data_migration.log_channel_names.v1.done"

// backfillLogChannelNames 是一次性数据迁移：为历史日志回填渠道名快照列。
//
// 渠道名快照随日志写入持久化；本迁移为升级前的历史行补齐快照：按主库
// channels 现有渠道逐个把渠道名写入其名下快照为空的日志行。渠道已被删除
// （或渠道名为空）的历史行保持空串，与运行时空快照语义一致。
//
// 幂等性：通过 options 表的 data-migration marker 保证只完整执行一次；marker 读取失败时不执行
// 回填；迁移按 channel_id 条件更新，仅命中快照为空的行，重复执行安全。读取渠道清单或任一
// 渠道的更新失败都立即返回带着出错位置与原因的错误，不写 marker，由调用方终止启动，下次
// 启动重试；迁移跑完之后写 marker，写入失败同样返回错误。marker 存于主库 DB，日志数据在
// LOG_DB，二者可分离（marker 仅作全局开关）。
func backfillLogChannelNames() error {
	if dbstore.LOG_DB == nil {
		return errors.New("backfillLogChannelNames: log database is not connected")
	}
	if dbstore.DB == nil {
		return errors.New("backfillLogChannelNames: main database is not connected")
	}
	done, err := optionstore.IsDataMigrationDone(logChannelNameBackfillMarker)
	if err != nil {
		return fmt.Errorf("backfillLogChannelNames: %w", err)
	}
	if done {
		return nil
	}

	type channelNameRow struct {
		Id   int    `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	var channels []channelNameRow
	if err := dbstore.DB.Table("channels").Select("id, name").Find(&channels).Error; err != nil {
		return fmt.Errorf("backfillLogChannelNames: query channels failed: %w", err)
	}

	updated := int64(0)
	for _, ch := range channels {
		if ch.Name == "" {
			continue
		}
		res := dbstore.LOG_DB.Model(&logstore.Log{}).
			Where("channel_id = ? AND (channel_name = '' OR channel_name IS NULL)", ch.Id).
			Update("channel_name", ch.Name)
		if res.Error != nil {
			return fmt.Errorf("backfillLogChannelNames: update channel_id=%d failed: %w", ch.Id, res.Error)
		}
		updated += res.RowsAffected
	}

	if err := optionstore.MarkDataMigrationDone(logChannelNameBackfillMarker); err != nil {
		return fmt.Errorf("backfillLogChannelNames: %w", err)
	}
	common.SysLog(fmt.Sprintf("backfillLogChannelNames: completed, %d rows updated", updated))
	return nil
}
