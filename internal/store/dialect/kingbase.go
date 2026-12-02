package dialect

import (
	"errors"
	"strings"

	"gorm.io/gorm"
)

// kingbaseDialect 是金仓 KingbaseES 的方言。
type kingbaseDialect struct{}

func (kingbaseDialect) Kind() Kind     { return Kingbase }
func (kingbaseDialect) Family() Family { return FamilyPostgreSQL }
func (kingbaseDialect) Quote(ident string) string {
	return doubleQuote + strings.ReplaceAll(ident, doubleQuote, doubleQuote+doubleQuote) + doubleQuote
}
func (kingbaseDialect) MaxInsertRows() int { return 500 }
func (kingbaseDialect) MaxBindParams() int { return 3000 }

// Upsert 发一条 INSERT … ON CONFLICT (key) DO UPDATE SET …，写法与 SQLite 相同。
func (d kingbaseDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	return upsertOnConflict(tx, d, batch)
}

// InsertIgnore 发一条 INSERT … ON CONFLICT (key) DO NOTHING，写法与 SQLite 相同。
func (d kingbaseDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	return insertIgnoreOnConflict(tx, d, batch)
}

// Truncate 发 TRUNCATE TABLE。
func (kingbaseDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "TRUNCATE TABLE "+kingbaseDialect{}.Quote(table), nil)
	return err
}
