package dbcleanup

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"gorm.io/gorm/clause"
)

// legacyLowercaseOptionKeys 列出在用配置键在 379dbc5da 之前的写法：规范键 → 旧写法。
// 读写这些配置的代码按规范键精确匹配。MySQL 的默认排序规则与达梦（CASE_SENSITIVE=N）
// 比较字符串不区分大小写，在那之前建库的实例上，在用配置的那一行物理键名就是旧写法
// （UpdateOption 的 FirstOrCreate 加 Save 一直复用查到的这一行），启动加载时按键匹配
// 不上，倍率与价格配置不生效。
var legacyLowercaseOptionKeys = []struct {
	canonical string
	legacy    string
}{
	{canonical: "ModelPrice", legacy: "modelPrice"},
	{canonical: "ModelRatio", legacy: "modelRatio"},
}

// NormalizeLegacyOptionKeys 把 options 表里以旧写法存着的在用配置行归到规范键：规范键的
// 行不存在时把这一行改成规范键，取值不变；规范键的行已存在时删除这一行。
//
// 区分 key 大小写的库（SQLite、PG 系）上两种写法可以并存，规范键已存在时旧写法的那一行
// 是 379dbc5da 之前的残留，没有任何读取方。不区分大小写的库（MySQL、达梦）上两种写法是
// 同一个主键值，只会有其中一行：旧写法的那一行被改成规范键，规范键的那一行不动。
//
// 两种写法的行由 SQL 一次读出，至于是哪一行在 Go 侧按物理键名精确比较判定，不交给 SQL 的
// 等值比较——不区分大小写的库里它分不出两种写法。由主节点在启动迁移里、CleanupRemovedOptions
// 之前调用，每次启动都执行；没有旧写法的行时不发出任何写语句。读行、改名、删除失败都
// 返回错误，由调用方终止迁移。主库连接尚未建立时不执行归一，返回错误。
func NormalizeLegacyOptionKeys() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("legacy option keys normalization")
	}

	for _, pair := range legacyLowercaseOptionKeys {
		if err := normalizeLegacyOptionKey(pair.canonical, pair.legacy); err != nil {
			return err
		}
	}
	return nil
}

// normalizeLegacyOptionKey 把键为 legacy 的配置行归到规范键 canonical，取值不变。
func normalizeLegacyOptionKey(canonical, legacy string) error {
	keyColumn := clause.Column{Name: "key"}
	var rows []optionstore.Option
	if err := dbstore.DB.Where(clause.IN{Column: keyColumn, Values: []any{canonical, legacy}}).
		Find(&rows).Error; err != nil {
		return fmt.Errorf("load option keys %s, %s failed: %w", canonical, legacy, err)
	}

	var canonicalRow, legacyRow bool
	for _, row := range rows {
		switch row.Key {
		case canonical:
			canonicalRow = true
		case legacy:
			legacyRow = true
		}
	}
	if !legacyRow {
		return nil
	}

	if canonicalRow {
		return removeOptionRow(legacy)
	}
	// 条件按 key 等值匹配。在不区分大小写的库上它命中的就是上面读出的那一行：这样的库里
	// 两种写法本来就是同一个主键值。
	whereLegacy := clause.Eq{Column: keyColumn, Value: legacy}
	if err := dbstore.DB.Model(&optionstore.Option{}).Where(whereLegacy).Update("key", canonical).Error; err != nil {
		return fmt.Errorf("rename option %s to %s failed: %w", legacy, canonical, err)
	}
	common.SysLog(fmt.Sprintf("renamed option %s to %s", legacy, canonical))
	return nil
}
