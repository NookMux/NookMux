package dbmigrate

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/NookMux/NookMux/internal/i18n"
	"gorm.io/gorm"
)

// pgOwnedSequence 是 PostgreSQL 系里由一张表的一列拥有的序列（pg_depend 中依赖类型为 a）：这一列的默认值取自它，
// 拷贝数据时显式写入的值不会让它前进。SchemaName 与 SequenceName 是序列所在的模式与名字，TableSchema、TableName
// 与 ColumnName 是拥有它的表所在的模式、表与列。
type pgOwnedSequence struct {
	SchemaName   string `gorm:"column:schema_name"`
	SequenceName string `gorm:"column:sequence_name"`
	TableSchema  string `gorm:"column:table_schema"`
	TableName    string `gorm:"column:table_name"`
	ColumnName   string `gorm:"column:column_name"`
}

// name 给出序列的限定名：序列所在的模式名加序列名。
func (s pgOwnedSequence) name() string {
	return s.SchemaName + "." + s.SequenceName
}

// owner 给出拥有这个序列的表与列的限定名：表所在的模式名、表名加列名。
func (s pgOwnedSequence) owner() string {
	return s.TableSchema + "." + s.TableName + "." + s.ColumnName
}

// resetPostgresOwnedSequences 把 db 所连连接的当前模式里的表所拥有的序列逐个重置到对应列的最大值，返回重置的序列数；
// 其它模式里的表所拥有的序列不动。当前模式为空、列不出序列、某个序列重置出错都返回带上下文的错误，出错之前已经重置
// 的序列保持重置后的值。
func resetPostgresOwnedSequences(db *gorm.DB) (int, error) {
	schema, err := currentSchema(db)
	if err != nil {
		return 0, err
	}
	seqs, err := listPostgresOwnedSequences(db, schema)
	if err != nil {
		return 0, i18n.NewError(i18n.MsgDBMigrateListPGSequencesFail, map[string]any{"Schema": schema}).WithCause(err)
	}
	updated := 0
	for _, seq := range seqs {
		if err := resetOnePostgresOwnedSequence(db, seq); err != nil {
			return updated, i18n.NewError(i18n.MsgDBMigrateResetPGSequenceFail, map[string]any{
				"Sequence": seq.name(),
				"Owner":    seq.owner(),
			}).WithCause(err)
		}
		updated++
	}
	return updated, nil
}

// listPostgresOwnedSequences 列出 db 所连连接里 schema 模式中的表所拥有的序列（见 pgOwnedSequence），按序列所在的模式、
// 表名与列名排序。过滤的是拥有序列的表所在的模式：序列可以与拥有它的表不在同一个模式，只要表在 schema 里就列出。
func listPostgresOwnedSequences(db *gorm.DB, schema string) ([]pgOwnedSequence, error) {
	// relkind：'S' 为 PostgreSQL 与金仓的序列，'z' 为 openGauss 序列（PG 兼容内核的私有取值）。
	const q = `
SELECT
  ns.nspname AS schema_name,
  s.relname AS sequence_name,
  tn.nspname AS table_schema,
  t.relname AS table_name,
  a.attname AS column_name
FROM pg_class s
JOIN pg_namespace ns ON ns.oid = s.relnamespace
JOIN pg_depend d ON d.objid = s.oid
JOIN pg_class t ON t.oid = d.refobjid
JOIN pg_namespace tn ON tn.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
WHERE s.relkind IN ('S', 'z') AND d.deptype = 'a' AND tn.nspname = ?
ORDER BY ns.nspname, t.relname, a.attname`

	var seqs []pgOwnedSequence
	if err := db.Raw(q, schema).Scan(&seqs).Error; err != nil {
		return nil, err
	}
	return seqs, nil
}

// resetOnePostgresOwnedSequence 把序列 seq 重置到拥有它的列的最大值：列里有数据时下一个取值是最大值加一，列里没有数据时
// 序列回到尚未取值的初始状态。取不到最大值、设置序列失败都返回错误。
func resetOnePostgresOwnedSequence(db *gorm.DB, seq pgOwnedSequence) error {
	maxVal, hasValue, err := maxPostgresIntColumn(db, seq.TableSchema, seq.TableName, seq.ColumnName)
	if err != nil {
		return i18n.NewError(i18n.MsgDBMigrateGetMaxValueFail, map[string]any{"Target": seq.owner(), "Error": err.Error()}).WithCause(err)
	}
	setTo := int64(1)
	isCalled := false
	if hasValue {
		setTo = maxVal
		isCalled = true
	}
	return db.Exec("SELECT setval(?::regclass, ?, ?)", seq.name(), setTo, isCalled).Error
}

// maxPostgresIntColumn 读出 schema 模式里 table 表 column 列的最大值；这一列没有数据时 hasValue 为 false。
func maxPostgresIntColumn(db *gorm.DB, schema string, table string, column string) (maxVal int64, hasValue bool, err error) {
	sqlText := fmt.Sprintf(
		"SELECT MAX(%s) AS max_val FROM %s.%s",
		quotePostgresIdentifier(column),
		quotePostgresIdentifier(schema),
		quotePostgresIdentifier(table),
	)
	var v sql.NullInt64
	if err := db.Raw(sqlText).Scan(&v).Error; err != nil {
		return 0, false, err
	}
	if !v.Valid {
		return 0, false, nil
	}
	return v.Int64, true, nil
}

// quotePostgresIdentifier 给标识符加上 PostgreSQL 的双引号引用，标识符里的双引号写成两个。
func quotePostgresIdentifier(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
