package dialect

import (
	"errors"
	"strings"

	"gorm.io/gorm"
)

// mysqlDialect 是 MySQL 的方言。
type mysqlDialect struct{}

func (mysqlDialect) Kind() Kind                { return MySQL }
func (mysqlDialect) Family() Family            { return FamilyMySQL }
func (mysqlDialect) Quote(ident string) string { return backtickQuote(ident) }
func (mysqlDialect) MaxInsertRows() int        { return 500 }
func (mysqlDialect) MaxBindParams() int        { return 30000 }

// Upsert 发一条 INSERT … ON DUPLICATE KEY UPDATE …：Overwrite 列取本次值，本次值取自 VALUES(列)。
// 返回批里的行数；受影响行数不拿来用，它随连接参数与语句形态变化，说明不了语句做了什么。
//
// 语句不认冲突目标：一行在 Key 以外的唯一索引上撞到既有行时不报唯一键冲突，而是改写被撞到的那一行；
// 其余五个库在这种情况下报唯一键冲突。所以它只用在除 Key 外没有别的唯一索引的表上，由调用方校验。
func (d mysqlDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	if _, err := checkUpsert(batch); err != nil {
		return 0, err
	}
	var sb strings.Builder
	vars := insertValues(&sb, d, batch.Table, batch.Columns, batch.Rows)
	sb.WriteString(" ON DUPLICATE KEY UPDATE ")
	sets := make([]string, 0, len(batch.Spec.Overwrite))
	for _, column := range batch.Spec.Overwrite {
		sets = append(sets, d.Quote(column)+" = VALUES("+d.Quote(column)+")")
	}
	sb.WriteString(strings.Join(sets, ", "))
	return execBatch(tx, sb.String(), vars, len(batch.Rows))
}

// InsertIgnore 发一条 INSERT … ON DUPLICATE KEY UPDATE，更新子句只把 Key 的第一列赋成它自身：
// 唯一键上已有取值的行因此被跳过，既有行不被改写。不用 INSERT IGNORE，它会把数据错误降级成警告，
// 返回的行数也不是插入行数。
//
// 与 Upsert 同理，撞到 Key 以外的唯一键的那一行被跳过而不报错；openGauss 的写法也有这个行为，
// SQLite、PostgreSQL、金仓、达梦报唯一键冲突。调用方因此不能只凭这条语句的返回值断定整批都已落库。
func (d mysqlDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	if _, err := checkInsert(batch); err != nil {
		return err
	}
	var sb strings.Builder
	vars := insertValues(&sb, d, batch.Table, batch.Columns, batch.Rows)
	column := d.Quote(batch.Key[0])
	sb.WriteString(" ON DUPLICATE KEY UPDATE " + column + " = " + column)
	_, err := exec(tx, sb.String(), vars)
	return err
}

// Truncate 发 TRUNCATE TABLE：它是 DDL，隐式提交、不可回滚，调用方不得放进事务。
func (mysqlDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "TRUNCATE TABLE "+mysqlDialect{}.Quote(table), nil)
	return err
}
