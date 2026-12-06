package dbmigrate

import (
	"database/sql"
	"fmt"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"gorm.io/gorm/clause"
)

// primaryKeyWindow 是数据版本按主键区间遍历一张表时每个区间的主键个数。区间里的语句带着主键区间的条件，一条语句
// 至多扫过一个区间的行：只按主键游标分批读取时，已经处理过的行多的话，凑不满一批的那一次读取要从游标一直扫到
// 表尾，中断之后从头重跑时更是这样；按区间切分之后，每条语句都在各个数据库的执行时限之内完成。
const primaryKeyWindow = 10000

// forEachIDRange 按主键区间遍历 model 对应的表，软删的行也在内：读出全表的最小与最大主键，从最小主键所在的区间
// 起，对每个主键区间 (low, high] 依次调用 fn，fn 返回错误即停止。一个区间处理完之后，下一段从这一段的终点之后
// 第一个有行的主键开始，中间没有行的主键不成段，语句数与行数有关、与主键取值多稀疏无关；每个区间至多有
// primaryKeyWindow 个主键。表里没有行时不调用 fn。这些表的主键都是自增整数。
func forEachIDRange(ctx dbschema.Context, model any, fn func(low, high int) error) error {
	minID, maxID, err := tableIDBounds(ctx.DB(), model)
	if err != nil {
		return err
	}
	if !minID.Valid || !maxID.Valid {
		return nil
	}
	low, last := int(minID.Int64)-1, int(maxID.Int64)
	for low < last {
		high := min(low+primaryKeyWindow, last)
		if err := fn(low, high); err != nil {
			return err
		}
		if high >= last {
			return nil
		}
		next, err := nextIDAfter(ctx.DB(), model, high)
		if err != nil {
			return err
		}
		if !next.Valid {
			return nil
		}
		low = int(next.Int64) - 1
	}
	return nil
}

// nextIDAfter 读出 handle 上 model 对应的表（软删的行也在内）里主键大于 after 的最小主键，没有这样的行时是无效的
// 空值。结果集读完即关闭，不在遍历期间占着连接。
func nextIDAfter(handle *dbstore.Handle, model any, after int) (sql.NullInt64, error) {
	query := handle.Unscoped().Model(model).Select("MIN(?)", clause.Column{Name: "id"}).Where("? > ?", clause.Column{Name: "id"}, after)
	rows, err := query.Rows()
	if err != nil {
		return sql.NullInt64{}, fmt.Errorf("读取表 %s 里主键大于 %d 的最小主键失败: %w", query.Statement.Table, after, err)
	}
	defer rows.Close()
	var next sql.NullInt64
	if !rows.Next() {
		return sql.NullInt64{}, fmt.Errorf("读取表 %s 里主键大于 %d 的最小主键失败: 查询没有返回行", query.Statement.Table, after)
	}
	if err := rows.Scan(&next); err != nil {
		return sql.NullInt64{}, fmt.Errorf("读取表 %s 里主键大于 %d 的最小主键失败: %w", query.Statement.Table, after, err)
	}
	return next, nil
}

// tableIDBounds 读出 handle 上 model 对应的表（软删的行也在内）的最小与最大主键，表里没有行时两者都是无效的
// 空值。结果集读完即关闭，不在遍历期间占着连接。
func tableIDBounds(handle *dbstore.Handle, model any) (sql.NullInt64, sql.NullInt64, error) {
	query := handle.Unscoped().Model(model).Select("MIN(?), MAX(?)", clause.Column{Name: "id"}, clause.Column{Name: "id"})
	bounds, err := query.Rows()
	if err != nil {
		return sql.NullInt64{}, sql.NullInt64{}, fmt.Errorf("读取表 %s 的最小与最大主键失败: %w", query.Statement.Table, err)
	}
	defer bounds.Close()
	var minID, maxID sql.NullInt64
	if !bounds.Next() {
		return sql.NullInt64{}, sql.NullInt64{}, fmt.Errorf("读取表 %s 的最小与最大主键失败: 查询没有返回行", query.Statement.Table)
	}
	if err := bounds.Scan(&minID, &maxID); err != nil {
		return sql.NullInt64{}, sql.NullInt64{}, fmt.Errorf("读取表 %s 的最小与最大主键失败: %w", query.Statement.Table, err)
	}
	return minID, maxID, nil
}
