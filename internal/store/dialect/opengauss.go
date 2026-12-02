package dialect

import (
	"errors"
	"strings"

	"gorm.io/gorm"
)

// openGaussDialect 是 openGauss 的方言。
type openGaussDialect struct{}

func (openGaussDialect) Kind() Kind     { return OpenGauss }
func (openGaussDialect) Family() Family { return FamilyPostgreSQL }
func (openGaussDialect) Quote(ident string) string {
	return doubleQuote + strings.ReplaceAll(ident, doubleQuote, doubleQuote+doubleQuote) + doubleQuote
}
func (openGaussDialect) MaxInsertRows() int { return 500 }
func (openGaussDialect) MaxBindParams() int { return 30000 }

// Upsert 发一条 INSERT … ON CONFLICT (key) DO UPDATE SET …，写法与 SQLite 相同。
func (d openGaussDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	return upsertOnConflict(tx, d, batch)
}

// InsertIgnore 发一条 INSERT … ON CONFLICT (key) DO NOTHING，写法与 SQLite 相同。
//
// 撞到 Key 以外的唯一键的那一行被跳过而不报错，MySQL 的写法也有这个行为，SQLite、PostgreSQL、
// 金仓、达梦报唯一键冲突。调用方因此不能只凭这条语句的返回值断定整批都已落库。
func (d openGaussDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	return insertIgnoreOnConflict(tx, d, batch)
}

// Truncate 发 TRUNCATE TABLE。
func (openGaussDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "TRUNCATE TABLE "+openGaussDialect{}.Quote(table), nil)
	return err
}
