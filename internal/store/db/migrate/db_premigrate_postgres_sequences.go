package dbmigrate

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/NookMux/NookMux/internal/i18n"
	"gorm.io/gorm"
)

// pgOwnedSequence 是 PostgreSQL 系里由一张表的一列拥有的序列（pg_depend 中依赖类型为 a）：这一列的默认值取自它，
// 拷贝数据时显式写入的值不会让它前进。被表拥有的序列与表在同一个模式里（PostgreSQL、openGauss、金仓都不允许二者分属
// 不同的模式），SchemaName 是这个模式的名字，SequenceName 是序列的名字，TableName 与 ColumnName 是拥有它的表与列。
type pgOwnedSequence struct {
	SchemaName   string `gorm:"column:schema_name"`
	SequenceName string `gorm:"column:sequence_name"`
	TableName    string `gorm:"column:table_name"`
	ColumnName   string `gorm:"column:column_name"`
}

// name 给出序列的限定名：序列所在的模式名加序列名。
func (s pgOwnedSequence) name() string {
	return s.SchemaName + "." + s.SequenceName
}

// quotedName 给出序列在语句里的限定名：模式名与序列名各自加双引号后用句点连接，名字里有空格、大写字母或双引号时
// 也指向这个序列。
func (s pgOwnedSequence) quotedName() string {
	return quotePostgresIdentifier(s.SchemaName) + "." + quotePostgresIdentifier(s.SequenceName)
}

// owner 给出拥有这个序列的表与列的限定名：表所在的模式名、表名加列名。
func (s pgOwnedSequence) owner() string {
	return s.SchemaName + "." + s.TableName + "." + s.ColumnName
}

// resetPostgresOwnedSequences 把 db 所连连接的当前模式里属于本应用的表所拥有的序列逐个重置到对应列的最大值，返回重置
// 的序列数。属于本应用的表按应用表名清单 legacyAppTables 认定，与全新安装判定存量库、带 Force 时清空目标库用的是
// 同一份清单；清单里的表只在当前模式里存在时才处理。当前模式里不属于本应用的表既不读取也不改动，迁移账号读不了它们时
// 迁移作业也不受影响；其它模式里的序列不动。当前模式为空、列不出序列、某个序列重置出错都返回带上下文的错误，出错
// 之前已经重置的序列保持重置后的值。
func resetPostgresOwnedSequences(db *gorm.DB) (int, error) {
	schema, err := currentSchema(db)
	if err != nil {
		return 0, err
	}
	seqs, err := listPostgresOwnedSequences(db, schema, legacyAppTables)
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

// listPostgresOwnedSequences 列出 db 所连连接里 schema 模式中 tables 这几张表所拥有的序列（见 pgOwnedSequence），按表名
// 与列名排序。被表拥有的序列与表在同一个模式里，按表所在的模式过滤，列出的序列就都在这个模式里；tables 里不在 schema
// 模式中的表没有序列可列。查询只读系统目录，tables 之外的表不被读取。
func listPostgresOwnedSequences(db *gorm.DB, schema string, tables []string) ([]pgOwnedSequence, error) {
	// relkind：'S' 为 PostgreSQL 与金仓的序列，'z' 为 openGauss 序列（PG 兼容内核的私有取值）。
	const q = `
SELECT
  tn.nspname AS schema_name,
  s.relname AS sequence_name,
  t.relname AS table_name,
  a.attname AS column_name
FROM pg_class s
JOIN pg_depend d ON d.objid = s.oid
JOIN pg_class t ON t.oid = d.refobjid
JOIN pg_namespace tn ON tn.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
WHERE s.relkind IN ('S', 'z') AND d.deptype = 'a' AND tn.nspname = ? AND t.relname IN (?)
ORDER BY t.relname, a.attname`

	var seqs []pgOwnedSequence
	if err := db.Raw(q, schema, tables).Scan(&seqs).Error; err != nil {
		return nil, err
	}
	return seqs, nil
}

// resetOnePostgresOwnedSequence 把序列 seq 重置到拥有它的列的最大值：列里有数据时下一个取值是最大值加一，列里没有数据时
// 序列回到尚未取值的初始状态。取不到最大值、设置序列失败都返回错误。
func resetOnePostgresOwnedSequence(db *gorm.DB, seq pgOwnedSequence) error {
	maxVal, hasValue, err := maxPostgresIntColumn(db, seq.SchemaName, seq.TableName, seq.ColumnName)
	if err != nil {
		return i18n.NewError(i18n.MsgDBMigrateGetMaxValueFail, map[string]any{"Target": seq.owner(), "Error": err.Error()}).WithCause(err)
	}
	setTo := int64(1)
	isCalled := false
	if hasValue {
		setTo = maxVal
		isCalled = true
	}
	return db.Exec("SELECT setval(?::regclass, ?, ?)", seq.quotedName(), setTo, isCalled).Error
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
