package dbstore

import (
	"fmt"

	"gorm.io/gorm/clause"
)

// secondsPerDay 是一天的秒数：桶的秒数能被它整除时才是天级及以上的桶，时区偏移只对这种桶生效。
const secondsPerDay = 86400

// TimeBucket 返回把整数秒列 column 按秒数分桶的列表达式，桶起点 = 列值 - ((列值 + 偏移) % seconds)。
//
// 返回的是原始列，列名已按本句柄的方言引用（column 带表名时连同表名），可直接用于
// Select、Group、Order。dayOffsetSeconds 是时区偏移的秒数，只在 seconds 能被 86400
// 整除时生效。前提：列值加偏移非负、seconds 大于 0。只用于整数秒列；分桶值扫进结构体
// 的 int64 字段。
func (h *Handle) TimeBucket(column clause.Column, seconds, dayOffsetSeconds int64) clause.Column {
	offset := int64(0)
	if seconds%secondsPerDay == 0 {
		offset = dayOffsetSeconds
	}
	quoted := h.quoteColumn(column)
	return clause.Column{
		Name: fmt.Sprintf("%s - ((%s + %d) %% %d)", quoted, quoted, offset, seconds),
		Raw:  true,
	}
}

// NullsLast 追加两个排序项：column IS NULL 升序、column 升序（desc 为真时降序），
// column 的空值因此排在最后。column 是原始列表达式（句柄 TimeBucket 的结果）时原样写出，
// 否则列名经本句柄的方言引用。
func (h *Handle) NullsLast(column clause.Column, desc bool) *Handle {
	quoted := h.quoteColumn(column)
	return h.Order(clause.OrderByColumn{Column: clause.Column{Name: quoted + " IS NULL", Raw: true}}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: quoted, Raw: true}, Desc: desc})
}

// quoteColumn 给出 column 的 SQL 文本：原始列原样写出；其余按本句柄的方言引用，
// 带表名时写成「引用后的表名.引用后的列名」。
func (h *Handle) quoteColumn(column clause.Column) string {
	if column.Raw {
		return column.Name
	}
	name := h.Dialect.Quote(column.Name)
	if column.Table == "" {
		return name
	}
	return h.Dialect.Quote(column.Table) + "." + name
}
