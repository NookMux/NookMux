package dbstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// NullColumns 列出一行里取值为 NULL 的列，键是数据库列名。
type NullColumns map[string]struct{}

// exactWriteKey 标识一次写回：哪一列、写成哪个取值。
type exactWriteKey struct {
	column string
	value  string
}

// exactWriteGroup 是按「列 + 取值」归并后的一组写回：这些行的该列要写成 value。
type exactWriteGroup struct {
	value any
	rows  []int
}

// exactRestore 是一个插入时被改写、需要恢复的内存字段。
type exactRestore struct {
	row   int
	field *schema.Field
}

// exactWrites 是一组行的写回计划。
type exactWrites struct {
	groups   map[exactWriteKey]*exactWriteGroup
	order    []exactWriteKey
	restores []exactRestore
}

// exactRowGroup 是写进同一条 INSERT 的一组行：rows 是它们在待插入切片里的序号，
// omit 是这条 INSERT 不带的列。
type exactRowGroup struct {
	rows []int
	omit []string
}

// exactUpdateChunkRows 限制一条写回语句按主键定位的行数。各库对 IN 列表长度与
// 绑定参数个数的上限不同，取一个六库都安全的值。
const exactUpdateChunkRows = 500

// CreateExact 按调用方给定的值插入记录，value 是模型或模型切片的指针。
//
// 插入走 GORM 的 Create，自增主键回填与各方言的插入改写照常生效。GORM 在结构体
// Create 时会改写两类零值字段：带 default 标签的字段换成默认值（nil 指针换成指向
// 默认值的指针），名为 CreatedAt / UpdatedAt 的字段换成当前时间。CreateExact 在
// 插入之后、同一个事务里把这些列按调用方给的值写回，并把内存里的字段恢复成调用方
// 给的值。默认值与零值相同的字段（如 default:0 的 0）没有被改写，不发 UPDATE。
//
// 模型必须有主键：写回按主键定位行，主键取自插入之后的结构体，自增主键回填后同样
// 能写回。切片输入时按「列 + 取值」把各行归并，每组发一条或几条 UPDATE（主键
// IN 分块），不逐行更新。
//
// h 已在事务里时沿用该事务，否则自己开一个事务；没有列需要写回时不开事务。
func (h *Handle) CreateExact(value any) error {
	return createExact(h.gormDB(), value, nil)
}

// CreateExactWithNulls 在 CreateExact 的基础上，把 nulls 指定的列写成 NULL，优先于
// 结构体字段的值。nulls 与切片的行一一对应，不需要指定列的行给 nil；value 是单个
// 模型时长度为 1。
//
// 从数据库读出的行里，可空列读入非指针字段后 NULL 与零值无法区分，调用方把其中的
// NULL 告知给这里，才能按源值写入。
//
// 带唯一索引的列取值为 NULL 的行单独成组：这一组的 INSERT 不带这些列，行里的这些列
// 先是 NULL，插入后再按调用方给的值写回。否则 INSERT 把 NULL 写成零值，会与同批里
// 该列取值为零值的行在唯一索引上冲突。这样的列不能带默认值。
//
// 需要控制每条 INSERT 的行数时写成 h.Session(&gorm.Session{CreateBatchSize: n}).CreateExactWithNulls(...)。
func (h *Handle) CreateExactWithNulls(value any, nulls []NullColumns) error {
	return createExact(h.gormDB(), value, nulls)
}

func createExact(db *gorm.DB, value any, nulls []NullColumns) error {
	if db == nil {
		return errors.New("db 不能为空")
	}
	if value == nil || reflect.TypeOf(value).Kind() != reflect.Ptr || reflect.ValueOf(value).IsNil() {
		return fmt.Errorf("value 必须是模型或模型切片的非空指针，得到 %T", value)
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(value); err != nil {
		return fmt.Errorf("解析模型失败: %w", err)
	}
	sch := stmt.Schema
	if len(sch.PrimaryFields) == 0 {
		return fmt.Errorf("模型 %s 没有主键，无法按原值写回", sch.Name)
	}

	rows, err := exactRows(value)
	if err != nil {
		return err
	}
	for i, row := range rows {
		if row.Type() != sch.ModelType {
			return fmt.Errorf("第 %d 行的类型是 %s，不是模型 %s", i, row.Type(), sch.ModelType)
		}
	}
	nulls, err = exactNulls(sch, len(rows), nulls)
	if err != nil {
		return err
	}

	ctx := db.Statement.Context
	replaced := exactReplacedFields(ctx, sch)
	rowGroups, err := exactRowGroups(len(rows), nulls, exactUniqueFields(sch), sch.Table)
	if err != nil {
		return err
	}
	writes := make([]exactWrites, len(rowGroups))
	count := 0
	for i, rowGroup := range rowGroups {
		writes[i] = exactPlan(ctx, sch, replaced, rows, nulls, rowGroup)
		count += len(writes[i].order)
	}
	if count == 0 {
		return db.Create(value).Error
	}

	run := func(tx *gorm.DB) error {
		// 无论成败，内存里的字段都恢复成调用方给的值。
		defer exactRestoreFields(ctx, rows, writes)
		for i, rowGroup := range rowGroups {
			inserted, takeBack := exactInsertTarget(ctx, sch, value, rows, rowGroup)
			create := tx
			if len(rowGroup.omit) > 0 {
				create = create.Omit(rowGroup.omit...)
			}
			if err := create.Create(inserted.Interface()).Error; err != nil {
				return err
			}
			takeBack()
			keys, err := exactPrimaryKeys(ctx, sch, rows, rowGroup.rows)
			if err != nil {
				return err
			}
			if err := exactWriteBack(tx, sch, writes[i], keys); err != nil {
				return err
			}
		}
		return nil
	}
	if _, inTx := db.Statement.ConnPool.(gorm.TxCommitter); inTx {
		return run(db)
	}
	return db.Transaction(run)
}

// exactRows 取出待插入的各行：结构体本身，或切片的每个元素（指针元素取其指向的
// 结构体），都是可寻址的。
func exactRows(value any) ([]reflect.Value, error) {
	rv := reflect.ValueOf(value).Elem()
	var rows []reflect.Value
	switch rv.Kind() {
	case reflect.Struct:
		rows = []reflect.Value{rv}
	case reflect.Slice:
		rows = make([]reflect.Value, rv.Len())
		for i := range rows {
			elem := rv.Index(i)
			if elem.Kind() == reflect.Ptr && elem.IsNil() {
				return nil, fmt.Errorf("第 %d 行是空指针", i)
			}
			rows[i] = reflect.Indirect(elem)
		}
	default:
		return nil, fmt.Errorf("value 必须是模型或模型切片的指针，得到 %T", value)
	}
	return rows, nil
}

// exactNulls 校验调用方给出的 NULL 列。
func exactNulls(sch *schema.Schema, count int, nulls []NullColumns) ([]NullColumns, error) {
	if nulls == nil {
		return nil, nil
	}
	if len(nulls) != count {
		return nil, fmt.Errorf("nulls 有 %d 行，与待插入的 %d 行不对应", len(nulls), count)
	}
	for i, columns := range nulls {
		for name := range columns {
			field := sch.FieldsByDBName[name]
			if field == nil {
				return nil, fmt.Errorf("第 %d 行给出的列 %q 不是模型 %s 的列", i, name, sch.Name)
			}
			if field.PrimaryKey {
				return nil, fmt.Errorf("第 %d 行不能把主键列 %q 写成 NULL", i, name)
			}
		}
	}
	return nulls, nil
}

// exactReplacedFields 找出 Create 会改写的列：带默认值或按时间自动填充的非主键字段。
// 默认值与零值相同的字段 Create 不会改动，不在其中。
func exactReplacedFields(ctx context.Context, sch *schema.Schema) []*schema.Field {
	var fields []*schema.Field
	for _, field := range sch.Fields {
		if field.DBName == "" || field.PrimaryKey ||
			!(field.HasDefaultValue || field.AutoCreateTime > 0 || field.AutoUpdateTime > 0) {
			continue
		}
		if field.DefaultValueInterface != nil {
			// 把默认值写进一个零值行再读：仍是零值说明两者相同。
			probe := reflect.New(sch.ModelType)
			_ = field.Set(ctx, probe, field.DefaultValueInterface)
			if _, isZero := field.ValueOf(ctx, probe); isZero {
				continue
			}
		}
		fields = append(fields, field)
	}
	return fields
}

// exactUniqueFields 列出带唯一索引或 unique 约束的非主键列，键是数据库列名。
func exactUniqueFields(sch *schema.Schema) map[string]*schema.Field {
	unique := make(map[string]*schema.Field)
	mark := func(field *schema.Field) {
		if field != nil && field.DBName != "" && !field.PrimaryKey {
			unique[field.DBName] = field
		}
	}
	for _, index := range sch.ParseIndexes() {
		if index.Class != "UNIQUE" {
			continue
		}
		for _, option := range index.Fields {
			mark(option.Field)
		}
	}
	for _, field := range sch.Fields {
		if field.Unique {
			mark(field)
		}
	}
	return unique
}

// exactRowGroups 给出行分组：有唯一索引列取值为 NULL 的行单独成组，INSERT 不带这些列。
// 没有这样的行时全部行是同一组。unique 是模型的带唯一索引的非主键列。
func exactRowGroups(count int, nulls []NullColumns, unique map[string]*schema.Field, table string) ([]exactRowGroup, error) {
	if nulls == nil || len(unique) == 0 {
		return singleRowGroup(count), nil
	}
	var plain, nullKey []int
	var omit []string
	omitted := make(map[string]bool)
	for i := range nulls {
		onUniqueIndex := false
		for column := range nulls[i] {
			field, ok := unique[column]
			if !ok {
				continue
			}
			if field.HasDefaultValue {
				return nil, fmt.Errorf(
					"表 %s 的唯一索引列 %s 取值为 NULL 且带默认值，无法按原值插入", table, column)
			}
			onUniqueIndex = true
			if !omitted[column] {
				omitted[column] = true
				omit = append(omit, column)
			}
		}
		if onUniqueIndex {
			nullKey = append(nullKey, i)
		} else {
			plain = append(plain, i)
		}
	}
	if len(nullKey) == 0 {
		return singleRowGroup(count), nil
	}
	sort.Strings(omit)
	var groups []exactRowGroup
	if len(plain) > 0 {
		groups = append(groups, exactRowGroup{rows: plain})
	}
	return append(groups, exactRowGroup{rows: nullKey, omit: omit}), nil
}

// singleRowGroup 给出包含前 count 行的同一组。
func singleRowGroup(count int) []exactRowGroup {
	rows := make([]int, count)
	for i := range rows {
		rows[i] = i
	}
	return []exactRowGroup{{rows: rows}}
}

// exactPlan 定出一组行要写回的列与取值，返回按「列 + 取值」归并的分组、分组的
// 出现顺序，以及需要恢复的内存字段。replaced 是 Create 会改写的列。
func exactPlan(ctx context.Context, sch *schema.Schema, replaced []*schema.Field, rows []reflect.Value,
	nulls []NullColumns, rowGroup exactRowGroup) exactWrites {
	zeroValues := make(map[*schema.Field]any, len(replaced))
	for _, field := range replaced {
		value, _ := field.ValueOf(ctx, reflect.New(sch.ModelType))
		zeroValues[field] = exactBindValue(value)
	}
	omitted := make(map[string]bool, len(rowGroup.omit))
	for _, column := range rowGroup.omit {
		omitted[column] = true
	}

	plan := exactWrites{groups: make(map[exactWriteKey]*exactWriteGroup)}
	add := func(column string, value any, row int) {
		keyValue, comparable := exactValueKey(value)
		if !comparable {
			// 取值无法与别的行比较，这一行单独成组。
			keyValue = strconv.Itoa(row)
		}
		key := exactWriteKey{column: column, value: keyValue}
		group := plan.groups[key]
		if group == nil {
			group = &exactWriteGroup{value: value}
			plan.groups[key] = group
			plan.order = append(plan.order, key)
		}
		group.rows = append(group.rows, row)
	}

	for _, i := range rowGroup.rows {
		row := rows[i]
		var marked NullColumns
		if nulls != nil {
			marked = nulls[i]
		}
		isNull := func(column string) bool {
			_, ok := marked[column]
			return ok
		}

		written := make(map[string]bool, len(marked))
		for _, field := range replaced {
			if omitted[field.DBName] {
				continue
			}
			if _, isZero := field.ValueOf(ctx, row); !isZero {
				continue
			}
			value := zeroValues[field]
			if isNull(field.DBName) {
				value = nil
			}
			add(field.DBName, value, i)
			written[field.DBName] = true
			plan.restores = append(plan.restores, exactRestore{row: i, field: field})
		}
		// 其余取值为 NULL 的列：Create 没有改动内存里的字段，只写回数据库。
		for _, column := range sch.DBNames {
			if isNull(column) && !written[column] && !omitted[column] {
				add(column, nil, i)
			}
		}
		// INSERT 不带的列：每一行都按调用方给的值写回。
		for _, column := range rowGroup.omit {
			field := sch.FieldsByDBName[column]
			value, _ := field.ValueOf(ctx, row)
			value = exactBindValue(value)
			if isNull(column) {
				value = nil
			}
			add(column, value, i)
		}
	}
	return plan
}

// exactValueKey 给出取值的比较键，同一列里键相同的取值合并成一条写回；comparable
// 为 false 表示取值不适合比较（自定义类型等），这样的行各自成组。
func exactValueKey(value any) (key string, comparable bool) {
	switch v := value.(type) {
	case nil:
		return "", true
	case bool:
		return "\x00" + strconv.FormatBool(v), true
	case string:
		return "\x00" + v, true
	case []byte:
		return "\x00" + string(v), true
	case int:
		return "\x00" + strconv.FormatInt(int64(v), 10), true
	case int8:
		return "\x00" + strconv.FormatInt(int64(v), 10), true
	case int16:
		return "\x00" + strconv.FormatInt(int64(v), 10), true
	case int32:
		return "\x00" + strconv.FormatInt(int64(v), 10), true
	case int64:
		return "\x00" + strconv.FormatInt(v, 10), true
	case uint:
		return "\x00" + strconv.FormatUint(uint64(v), 10), true
	case uint8:
		return "\x00" + strconv.FormatUint(uint64(v), 10), true
	case uint16:
		return "\x00" + strconv.FormatUint(uint64(v), 10), true
	case uint32:
		return "\x00" + strconv.FormatUint(uint64(v), 10), true
	case uint64:
		return "\x00" + strconv.FormatUint(v, 10), true
	case float32:
		return "\x00" + strconv.FormatFloat(float64(v), 'g', -1, 32), true
	case float64:
		return "\x00" + strconv.FormatFloat(v, 'g', -1, 64), true
	case time.Time:
		return "\x00" + v.Format(time.RFC3339Nano) + "|" + v.Location().String(), true
	case *time.Time:
		if v == nil {
			return "", true
		}
		return "\x00" + v.Format(time.RFC3339Nano) + "|" + v.Location().String(), true
	}
	return "", false
}

// exactBindValue 把字段的取值整理成可以直接绑定的取值：空指针按 NULL 绑定。
func exactBindValue(value any) any {
	if rv := reflect.ValueOf(value); rv.Kind() == reflect.Ptr && rv.IsNil() {
		return nil
	}
	return value
}

// exactInsertTarget 给出一组行的插入对象：覆盖全部行时就是调用方给的 value；否则
// 把这些行复制成一个切片。返回的函数把回填到插入对象里的自增主键写回调用方的行。
func exactInsertTarget(ctx context.Context, sch *schema.Schema, value any, rows []reflect.Value,
	rowGroup exactRowGroup) (inserted reflect.Value, takeBack func()) {
	whole := len(rowGroup.rows) == len(rows) && len(rowGroup.omit) == 0
	if whole {
		for i, row := range rowGroup.rows {
			if row != i {
				whole = false
				break
			}
		}
	}
	if whole {
		return reflect.ValueOf(value), func() {}
	}
	slice := reflect.MakeSlice(reflect.SliceOf(sch.ModelType), len(rowGroup.rows), len(rowGroup.rows))
	for j, i := range rowGroup.rows {
		slice.Index(j).Set(rows[i])
	}
	pointer := reflect.New(slice.Type())
	pointer.Elem().Set(slice)
	return pointer, func() {
		for j, i := range rowGroup.rows {
			for _, field := range sch.PrimaryFields {
				if _, isZero := field.ValueOf(ctx, rows[i]); !isZero {
					continue
				}
				value, _ := field.ValueOf(ctx, slice.Index(j))
				_ = field.Set(ctx, rows[i], value)
			}
		}
	}
}

// exactRestoreFields 把被 Create 改写的内存字段恢复成调用方给的零值。
func exactRestoreFields(ctx context.Context, rows []reflect.Value, writes []exactWrites) {
	for _, plan := range writes {
		for _, restore := range plan.restores {
			restore.field.ReflectValueOf(ctx, rows[restore.row]).Set(reflect.Zero(restore.field.FieldType))
		}
	}
}

// exactPrimaryKeys 取出 idxs 各行插入之后的主键取值；返回值按下标取用，不属于 idxs
// 的位置为空。
func exactPrimaryKeys(ctx context.Context, sch *schema.Schema, rows []reflect.Value, idxs []int) ([][]any, error) {
	keys := make([][]any, len(rows))
	for _, i := range idxs {
		keys[i] = make([]any, len(sch.PrimaryFields))
		for k, field := range sch.PrimaryFields {
			value, isZero := field.ValueOf(ctx, rows[i])
			if isZero {
				return nil, fmt.Errorf("第 %d 行的主键 %s 为空值，无法按原值写回", i, field.DBName)
			}
			keys[i][k] = value
		}
	}
	return keys, nil
}

// exactWriteBack 逐组写回：每组一条或几条 UPDATE，每条按主键定位一批行。
func exactWriteBack(tx *gorm.DB, sch *schema.Schema, plan exactWrites, keys [][]any) error {
	for _, key := range plan.order {
		group := plan.groups[key]
		for start := 0; start < len(group.rows); start += exactUpdateChunkRows {
			end := min(start+exactUpdateChunkRows, len(group.rows))
			err := tx.Exec("UPDATE ? SET ? = ? WHERE ?",
				clause.Table{Name: sch.Table},
				clause.Column{Name: key.column},
				group.value,
				exactRowCondition(sch, group.rows[start:end], keys),
			).Error
			if err != nil {
				return fmt.Errorf("按原值写回列 %s 失败: %w", key.column, err)
			}
		}
	}
	return nil
}

// exactRowCondition 构造定位一批行的条件。单列主键用 IN；复合主键没有六库通用的
// 行值写法，把每行各列的等值条件用 OR 连起来。keys 按行下标取主键取值。
func exactRowCondition(sch *schema.Schema, idxs []int, keys [][]any) clause.Expression {
	pks := sch.PrimaryFields
	if len(pks) == 1 {
		values := make([]any, 0, len(idxs))
		for _, idx := range idxs {
			values = append(values, keys[idx][0])
		}
		return clause.IN{Column: clause.Column{Name: pks[0].DBName}, Values: values}
	}
	conds := make([]clause.Expression, 0, len(idxs))
	for _, idx := range idxs {
		eqs := make([]clause.Expression, len(pks))
		for j, field := range pks {
			eqs[j] = clause.Eq{Column: clause.Column{Name: field.DBName}, Value: keys[idx][j]}
		}
		conds = append(conds, clause.And(eqs...))
	}
	return clause.Or(conds...)
}
