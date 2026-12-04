package dbmigrate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/samber/lo"
	"gorm.io/gorm/clause"
)

// logChannelNameBackfillMarker 是一次性数据迁移标记，存储在主库 options 表。
// 删除该 options 行可强制重新执行回填（迁移本身幂等）。
const logChannelNameBackfillMarker = "data_migration.log_channel_names.v1.done"

// 渠道名回填的一条更新语句至多处理 dbstore.MaxInListItems 个渠道，IN 列表按它分块。每个渠道在语句里占三个绑定
// 参数（CASE 表达式里的两个与 IN 列表里的一个），加上主键区间的两个，一条语句的绑定参数至多 1502 个，在六个
// 数据库的绑定参数上限之内（最小的是金仓的 3000 个）。
const logChannelNameStatementChannels = dbstore.MaxInListItems

// channelNameRow 是主库 channels 表里回填渠道名快照要用的两列。
type channelNameRow struct {
	Id   int    `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

// backfillLogChannelNames 是启动路径上按一次性迁移标记调用渠道名快照回填：日志库或主库的连接尚未建立时返回
// 错误；标记已经在主库 options 表里时不执行；标记读取失败时不执行；回填出错不写标记并返回错误；回填完成之后
// 写标记，写入失败同样返回错误。标记存于主库，日志数据在日志库，二者可分离。
func backfillLogChannelNames() error {
	if dbstore.LOG_DB == nil {
		return errors.New("backfillLogChannelNames: log database is not connected")
	}
	if dbstore.DB == nil {
		return errors.New("backfillLogChannelNames: main database is not connected")
	}
	return runMarkedMigration(logChannelNameBackfillMarker, "backfillLogChannelNames", logHandleContext(), migrateLogChannelNames)
}

// migrateLogChannelNames 是数据版本 log_channel_names 的函数：为历史日志回填渠道名快照列。
//
// 渠道名快照随日志写入持久化；这个数据版本为升级前的历史行补齐快照：按主库 channels 现有渠道把渠道名写入
// 其名下快照为空的日志行。渠道已被删除（或渠道名为空）的历史行保持空串，与运行时空快照语义一致。
//
// 渠道清单经 MainDB 读主库。更新按日志表的主键区间进行：一个区间里的更新经 Batch 提交，区间内每
// dbstore.MaxInListItems 个渠道一条语句，语句按渠道主键选择渠道名（CASE 表达式），至多改写一个主键区间的行。
// 幂等：只命中快照为空串或 NULL 的行，已有的快照不覆盖，中断之后已经提交的区间保留。读取渠道清单或任何一个
// 区间的更新出错都立即返回带着出错位置与原因的错误。
func migrateLogChannelNames(ctx dbschema.Context) error {
	mainDB := ctx.MainDB()
	if mainDB == nil {
		return errors.New("backfillLogChannelNames: main database is not connected")
	}

	var channels []channelNameRow
	if err := mainDB.Table("channels").Select("id, name").Find(&channels).Error; err != nil {
		return fmt.Errorf("backfillLogChannelNames: query channels failed: %w", err)
	}
	named := lo.Filter(channels, func(ch channelNameRow, _ int) bool { return ch.Name != "" })

	updated := int64(0)
	if len(named) > 0 {
		err := forEachIDRange(ctx, &logstore.Log{}, func(low, high int) error {
			return ctx.Batch(func(c dbschema.Context) error {
				for _, chunk := range lo.Chunk(named, logChannelNameStatementChannels) {
					result := c.DB().Model(&logstore.Log{}).
						Where("id > ? AND id <= ? AND (channel_name = '' OR channel_name IS NULL) AND channel_id IN ?", low, high, channelIDs(chunk)).
						Update("channel_name", channelNameCase(chunk))
					if result.Error != nil {
						return fmt.Errorf("backfillLogChannelNames: update logs in id (%d, %d] for channel_id in [%d..%d] failed: %w",
							low, high, chunk[0].Id, chunk[len(chunk)-1].Id, result.Error)
					}
					updated += result.RowsAffected
				}
				return nil
			})
		})
		if err != nil {
			return err
		}
	}

	common.SysLog(fmt.Sprintf("backfillLogChannelNames: completed, %d rows updated", updated))
	return nil
}

// channelIDs 给出 channels 里各个渠道的主键。
func channelIDs(channels []channelNameRow) []int {
	ids := make([]int, 0, len(channels))
	for _, ch := range channels {
		ids = append(ids, ch.Id)
	}
	return ids
}

// channelNameCase 给出按渠道主键选择渠道名的 CASE 表达式：每个渠道一个 WHEN 子句，条件与取值都是绑定参数。
func channelNameCase(channels []channelNameRow) clause.Expr {
	var text strings.Builder
	vars := make([]any, 0, 2*len(channels))
	text.WriteString("CASE channel_id")
	for _, ch := range channels {
		text.WriteString(" WHEN ? THEN ?")
		vars = append(vars, ch.Id, ch.Name)
	}
	text.WriteString(" END")
	return clause.Expr{SQL: text.String(), Vars: vars}
}
