package dbstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DefaultDeleteBatchSize 是不暴露批大小参数的清理入口共用的每批删除行数上限。
const DefaultDeleteBatchSize = 100

// ErrDeleteStalled 表示按主键分批删除无法推进：上一批选中却未被删除的主键再次被选中。
// 这些行对查询可见、对删除不生效，例如可重复读事务里被并发软删除的行。
var ErrDeleteStalled = errors.New("按主键分批删除无法推进：上一批未被删除的主键再次被选中")

// DeleteBatch 只删一批：按 h 上的条件取至多 batchSize 行的主键，再按主键（附带原条件）
// 删除，返回实际删除的行数。范围内不足一批时全部删除，其余行不受影响。
//
// h 是尚未执行的查询：用 Model 指定模型、Where 给出条件，可用 Order 决定这一批
// 取哪些行；连接（事务句柄）、上下文与 Unscoped 都取自 h。条件整体成组，与主键
// 列表按 AND 合并，条件内部的或关系不扩散到这一批之外。
// 没有条件返回 ErrMissingWhereClause。条件只能经 Where 给出：查询里出现 Where、Order
// 以外的子句（Limit、Group 等）、Select / Omit / Distinct / Preload / Scope 时直接报错，
// 不触库。删除的表由 Model 决定，查询里带 Table 时同样直接报错。
// 模型带软删除字段时删除是软删除。只支持单列主键，复合主键同样直接报错。
func (h *Handle) DeleteBatch(batchSize int) (int64, error) {
	deleter, err := newBatchDeleter(h.gormDB(), batchSize)
	if err != nil {
		return 0, err
	}
	keys, err := deleter.selectKeys()
	if err != nil || len(keys) == 0 {
		return 0, err
	}
	return deleter.deleteKeys(keys)
}

// DeleteInBatches 按主键分批删除「在 h 上拼好的查询」命中的全部行，返回删除的总行数。
// 任何一条语句最多动 batchSize 行，范围内的行再多也不会合并成一个大事务。入参的校验
// 同 DeleteBatch。
//
// h 带事务句柄时各批都在该事务里执行，供需要与后续写入保持原子的调用方使用；
// 否则每批各自提交。中途出错（含上下文取消）时返回已删除的行数与错误，已提交的
// 批次不回滚。
func (h *Handle) DeleteInBatches(batchSize int) (int64, error) {
	deleter, err := newBatchDeleter(h.gormDB(), batchSize)
	if err != nil {
		return 0, err
	}

	var (
		total     int64
		undeleted map[any]struct{}
	)
	for {
		if err := deleter.ctx.Err(); err != nil {
			return total, err
		}
		keys, err := deleter.selectKeys()
		if err != nil {
			return total, err
		}
		if len(keys) == 0 {
			return total, nil
		}
		affected, err := deleter.deleteKeys(keys)
		if err != nil {
			return total, err
		}
		total += affected
		if affected == int64(len(keys)) {
			undeleted = nil
			continue
		}
		// 选中的行没有被全部删除。它们若已被并发删除或不再满足条件，下一批就不会
		// 再选中；若再次被选中，说明在当前事务里永远删不掉，终止循环。
		if intersects(undeleted, keys) {
			return total, fmt.Errorf("%w（表 %s）", ErrDeleteStalled, deleter.table)
		}
		undeleted = keySet(keys)
	}
}

// batchDeleter 承载一次分批删除取自调用方查询的全部要素，每条语句由 statement 新建。
type batchDeleter struct {
	// scope 以调用方查询的连接与上下文为基础，本身不带任何子句。
	scope     *gorm.DB
	ctx       context.Context
	table     string
	modelType reflect.Type
	// pkName 是主键列名，keyType 是主键的 Go 类型。
	pkName  string
	keyType reflect.Type
	// condition 是调用方的全部条件，带括号成组参与后续语句。
	condition groupedConditions
	// order 是调用方的 ORDER BY 子句，只用于选取主键。
	order     *clause.Clause
	unscoped  bool
	batchSize int
}

// newBatchDeleter 校验调用方查询并取出分批删除需要的要素，出错时尚未触库。
func newBatchDeleter(query *gorm.DB, batchSize int) (*batchDeleter, error) {
	if query == nil || query.Statement == nil {
		return nil, errors.New("按主键分批删除需要一个查询")
	}
	if batchSize <= 0 {
		return nil, fmt.Errorf("按主键分批删除的批大小必须大于 0，得到 %d", batchSize)
	}
	stmt := query.Statement
	if stmt.Model == nil {
		return nil, errors.New("按主键分批删除需要通过 Model 指定模型")
	}
	for name := range stmt.Clauses {
		if name != "WHERE" && name != "ORDER BY" {
			return nil, fmt.Errorf("按主键分批删除只取用 Model、Where 与 Order，查询里出现了子句 %q", name)
		}
	}
	if len(stmt.Selects) > 0 || len(stmt.Omits) > 0 || stmt.Distinct || len(stmt.Preloads) > 0 || len(stmt.ColumnMapping) > 0 {
		return nil, errors.New("按主键分批删除只取用 Model、Where 与 Order，查询里不能带 Select、Omit、Distinct、Preload 或 ColumnMapping")
	}
	if stmt.Table != "" {
		return nil, errors.New("按主键分批删除只删 Model 对应的表，查询里不能带 Table")
	}
	// Scope 到执行时才给语句追加条件，而这里的每条语句都是按上面的条件新建的，
	// 由 Scope 追加的条件不会被带上，带 Scope 的查询直接拒绝。
	pending, known := pendingScopes(stmt)
	if !known {
		return nil, errors.New("按主键分批删除无法确认查询是否带 Scope：GORM 的查询结构里没有待执行的 Scope 字段")
	}
	if pending > 0 {
		return nil, errors.New("按主键分批删除的条件必须全部经 Where 给出，查询里不能带 Scope")
	}
	conditions, ok := stmt.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(conditions.Exprs) == 0 {
		return nil, ErrMissingWhereClause
	}

	modelValue := reflect.Indirect(reflect.ValueOf(stmt.Model))
	if modelValue.Kind() != reflect.Struct {
		return nil, fmt.Errorf("按主键分批删除要求 Model 是结构体或结构体指针，得到 %T", stmt.Model)
	}
	// 模型在一条独立的语句上解析：Statement.Parse 会把表名写回它所在的语句，而调用方的
	// 查询要保持原样，同一个查询才能反复传入。
	parsed := query.Session(&gorm.Session{NewDB: true}).Model(stmt.Model).Statement
	if err := parsed.Parse(stmt.Model); err != nil {
		return nil, fmt.Errorf("按主键分批删除解析模型失败: %w", err)
	}
	modelSchema := parsed.Schema
	if len(modelSchema.PrimaryFields) != 1 {
		return nil, fmt.Errorf("按主键分批删除只支持单列主键，模型 %s 的主键有 %d 列", modelSchema.Name, len(modelSchema.PrimaryFields))
	}
	primaryKey := modelSchema.PrimaryFields[0]
	if !primaryKey.FieldType.Comparable() {
		return nil, fmt.Errorf("按主键分批删除要求主键类型可比较，模型 %s 的主键类型是 %s", modelSchema.Name, primaryKey.FieldType)
	}
	if value, isZero := primaryKey.ValueOf(stmt.Context, modelValue); !isZero {
		return nil, fmt.Errorf("按主键分批删除的 Model 不能携带主键值（得到 %v），条件请用 Where 表达", value)
	}

	deleter := &batchDeleter{
		scope:     query.Session(&gorm.Session{NewDB: true}),
		ctx:       stmt.Context,
		table:     modelSchema.Table,
		modelType: modelValue.Type(),
		pkName:    primaryKey.DBName,
		keyType:   primaryKey.FieldType,
		condition: groupedConditions{where: conditions},
		unscoped:  stmt.Unscoped,
		batchSize: batchSize,
	}
	if order, ok := stmt.Clauses["ORDER BY"]; ok {
		deleter.order = &order
	}
	return deleter, nil
}

// groupedConditions 是调用方的全部条件，整体用括号括起来：它与后续追加的条件（主键
// 列表、软删除条件）一律按 AND 合并，条件内部的或关系不会扩散到括号之外。
type groupedConditions struct {
	where clause.Where
}

// Build 写出左括号、按 GORM 的 WHERE 规则写条件、写出右括号。
func (g groupedConditions) Build(builder clause.Builder) {
	_ = builder.WriteByte('(')
	g.where.Build(builder)
	_ = builder.WriteByte(')')
}

// statement 返回一条新语句的起点：与调用方查询同一连接、同一上下文与模型，WHERE 只带
// 成组的调用方条件。
func (d *batchDeleter) statement() *gorm.DB {
	tx := d.scope.Model(reflect.New(d.modelType).Interface())
	if d.unscoped {
		tx = tx.Unscoped()
	}
	tx.Statement.Clauses["WHERE"] = clause.Clause{
		Name:       "WHERE",
		Expression: clause.Where{Exprs: []clause.Expression{d.condition}},
	}
	return tx
}

// selectKeys 按调用方的条件与排序取一批主键，最多 batchSize 个。
func (d *batchDeleter) selectKeys() ([]any, error) {
	keys := reflect.New(reflect.SliceOf(d.keyType)).Interface()
	tx := d.statement()
	if d.order != nil {
		tx.Statement.Clauses["ORDER BY"] = *d.order
	}
	if err := tx.Limit(d.batchSize).Pluck(d.pkName, keys).Error; err != nil {
		return nil, fmt.Errorf("按主键分批删除表 %s 时查询主键失败: %w", d.table, err)
	}
	values := reflect.ValueOf(keys).Elem()
	out := make([]any, values.Len())
	for i := range out {
		out[i] = values.Index(i).Interface()
	}
	return out, nil
}

// deleteKeys 按主键删除一批行，并带上调用方的条件：删除时条件已不成立的行不会被删。
func (d *batchDeleter) deleteKeys(keys []any) (int64, error) {
	tx := d.statement()
	result := tx.Where(clause.IN{Column: clause.Column{Name: d.pkName}, Values: keys}).Delete(tx.Statement.Model)
	if result.Error != nil {
		return 0, fmt.Errorf("按主键分批删除表 %s 失败: %w", d.table, result.Error)
	}
	return result.RowsAffected, nil
}

// pendingScopes 返回查询里尚未执行的 Scope 个数。GORM 没有导出这份待执行的
// Scope，这里按字段名读取它的长度；查询结构里找不到这个字段时 known 为 false。
func pendingScopes(stmt *gorm.Statement) (count int, known bool) {
	scopes := reflect.ValueOf(stmt).Elem().FieldByName("scopes")
	if !scopes.IsValid() || scopes.Kind() != reflect.Slice {
		return 0, false
	}
	return scopes.Len(), true
}

// keySet 返回 keys 的集合；主键类型已校验为可比较。
func keySet(keys []any) map[any]struct{} {
	set := make(map[any]struct{}, len(keys))
	for _, key := range keys {
		set[key] = struct{}{}
	}
	return set
}

// intersects 判断 keys 里是否有 set 的成员。
func intersects(set map[any]struct{}, keys []any) bool {
	for _, key := range keys {
		if _, ok := set[key]; ok {
			return true
		}
	}
	return false
}
