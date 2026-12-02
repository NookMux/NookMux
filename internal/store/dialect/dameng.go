package dialect

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// damengDialect 是达梦 DM8 的方言。
type damengDialect struct{}

func (damengDialect) Kind() Kind     { return Dameng }
func (damengDialect) Family() Family { return FamilyDameng }
func (damengDialect) Quote(ident string) string {
	return doubleQuote + strings.ReplaceAll(ident, doubleQuote, doubleQuote+doubleQuote) + doubleQuote
}
func (damengDialect) MaxInsertRows() int { return 100 }
func (damengDialect) MaxBindParams() int { return 30000 }

// mergeSource 写出 MERGE 的源表：这一批的每一行是一个 SELECT，列值是占位符，不加强制转换；
// 第一个 SELECT 给源列起名 c0、c1…，其余 SELECT 沿用这些列名。返回按行序排好的绑定值。
func mergeSource(sb *strings.Builder, rows [][]any) []any {
	vars := make([]any, 0)
	for r, row := range rows {
		if r == 0 {
			sb.WriteString("SELECT ")
		} else {
			sb.WriteString(" UNION ALL SELECT ")
		}
		for i, value := range row {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteByte('?')
			if r == 0 {
				sb.WriteString(" AS c" + strconv.Itoa(i))
			}
			vars = append(vars, value)
		}
		sb.WriteString(" FROM DUAL")
	}
	return vars
}

// mergeSourceColumn 返回 MERGE 源表里第 i 列的取值写法，源表别名是 s。
func mergeSourceColumn(i int) string {
	return "s.c" + strconv.Itoa(i)
}

// mergeInto 写出 MERGE INTO 表 t USING (…) s ON (…)：目标表别名 t、源表别名 s，ON 条件逐列比较 Key。
// index 是列名到下标的映射，Key 列在源表里的位置由它取。返回按行序排好的绑定值。
func (d damengDialect) mergeInto(sb *strings.Builder, table string, rows [][]any, key []string, index map[string]int) []any {
	sb.WriteString("MERGE INTO ")
	sb.WriteString(d.Quote(table))
	sb.WriteString(" t USING (")
	vars := mergeSource(sb, rows)
	sb.WriteString(") s ON (")
	for i, column := range key {
		if i > 0 {
			sb.WriteString(" AND ")
		}
		sb.WriteString("t." + d.Quote(column) + " = " + mergeSourceColumn(index[column]))
	}
	sb.WriteString(")")
	return vars
}

// mergeInsert 写出 MERGE 的 WHEN NOT MATCHED THEN INSERT：整行取自源表。
func (d damengDialect) mergeInsert(sb *strings.Builder, columns []string) {
	sb.WriteString(" WHEN NOT MATCHED THEN INSERT (")
	writeQuoted(sb, d, columns)
	sb.WriteString(") VALUES (")
	for i := range columns {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(mergeSourceColumn(i))
	}
	sb.WriteString(")")
}

// Upsert 发一条 MERGE INTO … USING (…) s ON (…) WHEN MATCHED THEN UPDATE SET … WHEN NOT MATCHED THEN
// INSERT …：命中 Key 的行把 Overwrite 列换成本次值，未命中的行整行插入。返回语句报告的受影响行数。
//
// SET 里不能出现 ON 条件比较的列（达梦报 -4064 不能更新关联条件中的列），Overwrite 因此不含 Key 的列。
//
// MERGE 在并发下会不报错而少做：后到的事务等到对方的事务结束之后，这一条语句可能一行都不做或者
// 只做一部分，与冲突无关的同批行也不做。做满时受影响行数等于批里的行数，值没有变化的更新也计 1；
// 没做满时它小于批里的行数且不是落库行数，只用于触发重做。
//
// 落库行数大于批里的行数时报错，不返回行数：这只会在 Key 的一组取值在表里命中多行时出现，MERGE 把
// 命中的行全部改了。此时语句已经执行，调用方按语句出错处理。
//
// 源表里未命中的行撞到 Key 以外的唯一键时报唯一键冲突。
func (d damengDialect) Upsert(tx *gorm.DB, batch UpsertBatch) (int, error) {
	index, err := checkUpsert(batch)
	if err != nil {
		return 0, err
	}
	var sb strings.Builder
	vars := d.mergeInto(&sb, batch.Table, batch.Rows, batch.Spec.Key, index)
	sb.WriteString(" WHEN MATCHED THEN UPDATE SET ")
	sets := make([]string, 0, len(batch.Spec.Overwrite))
	for _, column := range batch.Spec.Overwrite {
		sets = append(sets, "t."+d.Quote(column)+" = "+mergeSourceColumn(index[column]))
	}
	sb.WriteString(strings.Join(sets, ", "))
	d.mergeInsert(&sb, batch.Columns)
	applied, err := exec(tx, sb.String(), vars)
	if err != nil {
		return 0, err
	}
	if applied > int64(len(batch.Rows)) {
		return 0, fmt.Errorf("dialect: MERGE 落库 %d 行，超过这一批的 %d 行", applied, len(batch.Rows))
	}
	return int(applied), nil
}

// InsertIgnore 发一条只有 WHEN NOT MATCHED THEN INSERT 的 MERGE：Key 上已有取值的行被跳过，
// 既有行不被改写，其余行照常插入。
//
// MERGE 在并发下同样会不报错而少做：返回 nil 只说明语句没有出错，这一批的每个 Key 是否都在表里
// 由调用方核对。
func (d damengDialect) InsertIgnore(tx *gorm.DB, batch InsertBatch) error {
	index, err := checkInsert(batch)
	if err != nil {
		return err
	}
	var sb strings.Builder
	vars := d.mergeInto(&sb, batch.Table, batch.Rows, batch.Key, index)
	d.mergeInsert(&sb, batch.Columns)
	_, err = exec(tx, sb.String(), vars)
	return err
}

// Truncate 发 TRUNCATE TABLE：它是 DDL，隐式提交、不可回滚，调用方不得放进事务。
func (damengDialect) Truncate(tx *gorm.DB, table string) error {
	if table == "" {
		return errors.New("dialect: 缺少要清空的表名")
	}
	_, err := exec(tx, "TRUNCATE TABLE "+damengDialect{}.Quote(table), nil)
	return err
}
