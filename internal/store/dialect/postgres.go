package dialect

import (
	"errors"
	"strings"

	"gorm.io/gorm"
)

// postgresDialect 是 PostgreSQL 的方言。
type postgresDialect struct{}

func (postgresDialect) Kind() Kind     { return PostgreSQL }
func (postgresDialect) Family() Family { return FamilyPostgreSQL }
func (postgresDialect) Quote(ident string) string {
	return doubleQuote + strings.ReplaceAll(ident, doubleQuote, doubleQuote+doubleQuote) + doubleQuote
}
func (postgresDialect) MaxInsertRows() int { return 500 }
func (postgresDialect) MaxBindParams() int { return 30000 }

// Upsert 发一条 INSERT … ON CONFLICT (key) DO UPDATE SET …，写法与 SQLite 相同。
func (d postgresDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	return upsertOnConflict(tx, d, batch)
}

// InsertIgnore 发一条 INSERT … ON CONFLICT (key) DO NOTHING，写法与 SQLite 相同。
func (d postgresDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	return insertIgnoreOnConflict(tx, d, batch)
}

// Truncate 发 TRUNCATE TABLE。
func (postgresDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "TRUNCATE TABLE "+postgresDialect{}.Quote(table), nil)
	return err
}
