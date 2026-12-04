package dbmigrate

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/operation"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/token"
	"gorm.io/gorm/clause"
)

// tokenKeyPrefixMigrationMarker 是一次性数据迁移标记，存储在主库 options 表。
// 删除该 options 行可强制重新执行迁移（迁移本身幂等）。
const tokenKeyPrefixMigrationMarker = "data_migration.token_key_prefix.v1.done"

// tokenKeyPrefixBatchSize 是令牌 key 补前缀时每批读取的行数，一批的更新在一个提交单元里。
const tokenKeyPrefixBatchSize = 1000

// migrateTokenKeyPrefixes 是启动路径上按一次性迁移标记调用令牌 key 补前缀：标记已经在主库 options 表里时不
// 执行；标记读取失败时不执行；补前缀出错不写标记并返回错误；补完之后写标记，写入失败同样返回错误。
func migrateTokenKeyPrefixes() error {
	return runMarkedMigration(tokenKeyPrefixMigrationMarker, "migrateTokenKeyPrefixes", mainHandleContext(), prefixTokenKeys)
}

// prefixTokenKeys 是数据版本 token_key_prefix 的函数：为历史令牌 key 补默认密钥前缀 sk-。
//
// 背景：历史版本 tokens.key 仅存储 48 位随机串（不含前缀），鉴权时由中间件
// 剥离请求中的 sk- 后查库，展示时由前端拼回 sk-。现完整密钥（密钥前缀 +
// 随机串，前缀可在系统设置中自定义）成为唯一存储形态，鉴权与展示均直接
// 使用，历史 key 需统一补齐默认前缀。
//
// 判定依据：随机部分字符集为纯字母数字、不含 '-'，且任何合法前缀均以 '-'
// 结尾，因此「key 不含 '-'」即视为尚未迁移。
//
// 按主键区间遍历全部令牌，每个区间里按主键分批读出还没有前缀的 key，一批的逐行更新经 Batch 提交。幂等：
// 已补前缀的行含 '-'，重复执行时不再被选中，中断之后已经提交的批次保留。任何一批查询或更新出错都立即返回
// 带着出错位置与原因的错误。
func prefixTokenKeys(ctx dbschema.Context) error {
	type tokenKeyRow struct {
		Id  int    `gorm:"column:id"`
		Key string `gorm:"column:key"`
	}
	// key 是保留字列，经 clause.Column 交由主库句柄的方言引用。
	keyColumn := clause.Column{Name: "key"}
	updated := 0
	err := forEachIDRange(ctx, &tokenstore.Token{}, func(low, high int) error {
		maxId := low
		for {
			var rows []tokenKeyRow
			err := ctx.DB().Model(&tokenstore.Token{}).
				Select("id, ?", keyColumn).
				Where("id > ? AND id <= ? AND ? NOT LIKE ?", maxId, high, keyColumn, "%-%").
				Order("id asc").
				Limit(tokenKeyPrefixBatchSize).
				Find(&rows).Error
			if err != nil {
				return fmt.Errorf("migrateTokenKeyPrefixes: query batch failed (maxId=%d): %w", maxId, err)
			}
			if len(rows) == 0 {
				return nil
			}

			prefixed := 0
			if err := ctx.Batch(func(c dbschema.Context) error {
				for _, row := range rows {
					if err := c.DB().Model(&tokenstore.Token{}).
						Where("id = ?", row.Id).
						Update("key", operation.DefaultTokenKeyPrefix+row.Key).Error; err != nil {
						return fmt.Errorf("migrateTokenKeyPrefixes: update id=%d failed: %w", row.Id, err)
					}
					prefixed++
				}
				return nil
			}); err != nil {
				return err
			}
			updated += prefixed

			maxId = rows[len(rows)-1].Id
			if len(rows) < tokenKeyPrefixBatchSize {
				return nil
			}
		}
	})
	if err != nil {
		return err
	}

	if updated > 0 {
		common.SysLog(fmt.Sprintf("migrateTokenKeyPrefixes: prefixed %d legacy token keys", updated))
	}
	return nil
}
