package dbstore

import (
	"fmt"
	"reflect"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

const (
	// MaxInsertRows 是单条 INSERT 的最大行数；方言给出更小的上限时取方言的。
	MaxInsertRows = 500
	// MaxBindParams 是单条语句允许的绑定参数个数上限；方言给出更小的上限时取方言的。
	MaxBindParams = 30000
	// MaxInListItems 是 IN 列表分块的上限。
	MaxInListItems = 500
)

// InsertBatches 分批插入 rows（模型切片的指针）。批大小取单条 INSERT 的行数上限（见 insertBatchRows）
// 与句柄会话的 CreateBatchSize 里最小的。
//
// 语义与 Create 相同：走完整的 Create 回调链，会改写 rows（默认值、时间戳、自增主键
// 回填、方言的插入改写），在句柄上拼好的子句（如 OnConflict）对每一批都生效。
// 多批在同一个事务里，任一批出错全部回滚；已在事务里则沿用该事务。
func (h *Handle) InsertBatches(rows any) error {
	slice, err := insertRows(rows)
	if err != nil {
		return err
	}
	columns, err := insertColumns(h.DB, rows)
	if err != nil {
		return err
	}
	size := insertBatchRows(h.Dialect, columns)
	if h.DB.CreateBatchSize > 0 {
		size = min(size, h.DB.CreateBatchSize)
	}
	return h.Transaction(func(tx *Handle) error {
		for start := 0; start < slice.Len(); start += size {
			end := min(start+size, slice.Len())
			// 每批单独成一个切片，容量等于长度：数据库返回的默认值只回填进这一批，
			// 不会写进调用方切片里下一批的行。
			batch := reflect.New(slice.Type())
			batch.Elem().Set(slice.Slice3(start, end, end))
			if err := tx.Create(batch.Interface()).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// insertBatchRows 给出单条 INSERT 的最大行数：包级 MaxInsertRows、方言的 MaxInsertRows()、绑定参数上限
// 除以列数三者的最小值，至少 1 行。绑定参数上限取包级 MaxBindParams 与方言的 MaxBindParams() 里较小的；
// columns 是一行绑定的参数个数。
func insertBatchRows(d dialect.Dialect, columns int) int {
	bindParams := min(MaxBindParams, d.MaxBindParams())
	return max(1, min(MaxInsertRows, d.MaxInsertRows(), bindParams/columns))
}

// insertRows 取出待插入的切片，它可寻址，批里的行就是调用方切片里的行。
func insertRows(rows any) (reflect.Value, error) {
	value := reflect.ValueOf(rows)
	if value.Kind() != reflect.Ptr || value.IsNil() || value.Elem().Kind() != reflect.Slice {
		return reflect.Value{}, fmt.Errorf("rows 必须是模型切片的非空指针，得到 %T", rows)
	}
	slice := value.Elem()
	if slice.Len() == 0 {
		return reflect.Value{}, gorm.ErrEmptySlice
	}
	return slice, nil
}

// insertColumns 返回模型的列数：一条 INSERT 每行至多绑定这么多个参数。
func insertColumns(db *gorm.DB, rows any) (int, error) {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(rows); err != nil {
		return 0, fmt.Errorf("解析模型失败: %w", err)
	}
	if len(stmt.Schema.DBNames) == 0 {
		return 0, fmt.Errorf("模型 %s 没有列", stmt.Schema.Name)
	}
	return len(stmt.Schema.DBNames), nil
}
