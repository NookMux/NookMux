package dialect

import (
	"errors"

	"gorm.io/gorm"
)

// sqliteDialect 是 SQLite 的方言。
type sqliteDialect struct{}

func (sqliteDialect) Kind() Kind                { return SQLite }
func (sqliteDialect) Family() Family            { return FamilySQLite }
func (sqliteDialect) Quote(ident string) string { return backtickQuote(ident) }
func (sqliteDialect) MaxInsertRows() int        { return 500 }
func (sqliteDialect) MaxBindParams() int        { return 30000 }

// Upsert 发一条 INSERT … ON CONFLICT (key) DO UPDATE SET …，返回批里的行数。
func (d sqliteDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	return upsertOnConflict(tx, d, batch)
}

// InsertIgnore 发一条 INSERT … ON CONFLICT (key) DO NOTHING。
func (d sqliteDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	return insertIgnoreOnConflict(tx, d, batch)
}

// Truncate 发 DELETE FROM：SQLite 没有 TRUNCATE 语句，删除全部行即清空表。
func (sqliteDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "DELETE FROM "+sqliteDialect{}.Quote(table), nil)
	return err
}
