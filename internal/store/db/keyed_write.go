package dbstore

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// orKeysPerStatement 是复合 key 的按键取行语句每段最多容纳的 key 个数：每段写成
// (k1 = ? AND k2 = ?) OR …，一段的语句文本不超过 3 KB。
const orKeysPerStatement = 50

// escapeSink 是让 rows 逃逸到堆的出口。把 rows 的地址存进这个包级变量，编译器据此把 rows 指向的存储和
// 其中可达的值都分配在堆上；它只用来存放，读回时不经过它。
var escapeSink atomic.Pointer[any]

// keyedWrite 是一次按键批量写入在触库之前定下的全部内容。
type keyedWrite struct {
	table     string
	schema    *schema.Schema
	columns   []string // 写入列，数据库列名
	key       []string // Key 各列的数据库列名，顺序同调用方给出的 Key
	keyFields []*schema.Field
	// keyIndex 是 Key 各列在 columns 里的下标。
	keyIndex []int
	// rows 按 Key 排好序。
	rows []keyedRow
	// batchSize 是每批的行数。
	batchSize int
	// fold 为真表示字符串键按达梦的比较规则比较：不区分大小写、尾随空格视为相同。
	fold bool
}

// keyedRow 是取好值的一行。
type keyedRow struct {
	// values 是这一行的写入值，顺序同 columns。
	values []any
	// key 是 Key 各列取值的规范形态，见 normalizeKeyValue。
	key []any
	// code 是 Key 的文本形态（见 keyCode），查重与核对时代表这一行的 Key。
	code string
	// source 是这一行在调用方 rows 里的序号，从 1 计。
	source int
}

// newKeyedWrite 解析 rows、校验 Key、在 rows 的副本上取值，再按 Key 排序并定出批大小。
// fold 为真时字符串键按达梦的比较规则查重：不区分大小写、尾随空格视为相同。
// 全部校验都在触库之前完成。
func newKeyedWrite(db *gorm.DB, d dialect.Dialect, rows any, key []string, fold bool) (*keyedWrite, error) {
	// 用反射复制调用方的切片时逃逸分析看不见这次复制：调用方留在 goroutine 栈上的切片与临时值会被原样
	// 搬进堆里的值，堆里的对象于是带着指向栈的指针，goroutine 退出或栈增长之后 GC 扫到它，进程以
	// found bad pointer in Go heap 终止。所以先让 rows 逃逸到堆，再复制。
	source, err := keyedRowsSource(escapeToHeap(rows))
	if err != nil {
		return nil, err
	}
	copied := reflect.MakeSlice(source.Type(), source.Len(), source.Len())
	reflect.Copy(copied, source)
	holder := reflect.New(source.Type())
	holder.Elem().Set(copied)

	// 取值用的新会话实例。根句柄的 Statement 被所有链式调用共享，这里新建一个。
	session := db.Session(&gorm.Session{NewDB: true})
	stmt := &gorm.Statement{
		DB:           session,
		Model:        holder.Interface(),
		Dest:         holder.Interface(),
		ReflectValue: copied,
		Context:      session.Statement.Context,
	}
	if err := stmt.Parse(holder.Interface()); err != nil {
		return nil, fmt.Errorf("解析模型失败: %w", err)
	}
	sch := stmt.Schema
	if len(sch.DBNames) == 0 {
		return nil, fmt.Errorf("模型 %s 没有列", sch.Name)
	}
	keyFields, err := resolveKeyFields(sch, key)
	if err != nil {
		return nil, err
	}

	for _, field := range sch.Fields {
		if field.DBName == "" || !field.AutoIncrement {
			continue
		}
		for i := 0; i < copied.Len(); i++ {
			if value, isZero := field.ValueOf(stmt.Context, copied.Index(i)); !isZero {
				return nil, fmt.Errorf("第 %d 行的自增主键 %s 取了非零值 %s：自增主键由数据库生成，按键写入时不带它的值",
					i+1, field.DBName, displayValue(value))
			}
		}
	}

	// 取值规则与 Create 相同，改动只落在副本上；取值的错误留在会话实例上。
	converted := callbacks.ConvertToCreateValues(stmt)
	if err := session.Error; err != nil {
		return nil, fmt.Errorf("取值失败: %w", err)
	}

	w := &keyedWrite{
		table:     sch.Table,
		schema:    sch,
		columns:   make([]string, len(converted.Columns)),
		key:       key,
		keyFields: keyFields,
		keyIndex:  make([]int, len(key)),
		fold:      fold,
	}
	columnIndex := make(map[string]int, len(w.columns))
	for i, column := range converted.Columns {
		w.columns[i] = column.Name
		columnIndex[column.Name] = i
	}
	for i, name := range key {
		index, ok := columnIndex[name]
		if !ok {
			return nil, fmt.Errorf("Key 的列 %s 不在写入列里：它的取值全是零值且带数据库默认值，或者列不可创建", name)
		}
		w.keyIndex[i] = index
	}

	w.rows = make([]keyedRow, len(converted.Values))
	seen := make(map[string]int, len(w.rows))
	for i, values := range converted.Values {
		row := keyedRow{values: values, key: make([]any, len(key)), source: i + 1}
		for j, index := range w.keyIndex {
			if isExpressionValue(values[index]) {
				return nil, fmt.Errorf("第 %d 行 Key 的列 %s 的取值是表达式，只能是值", row.source, key[j])
			}
			base, err := unwrapKeyValue(values[index])
			if err != nil {
				return nil, fmt.Errorf("第 %d 行 Key 的列 %s 的取值无法比较: %w", row.source, key[j], err)
			}
			// 数据库的时间列最多保存到微秒。时间键截到微秒后再绑定：各个数据库对多余的尾数有的截断、
			// 有的舍入，截断之后落库的值在六个数据库上相同，也与核对用的规范形态相同。
			if at, ok := base.(time.Time); ok && at.Nanosecond()%1000 != 0 {
				base = at.Truncate(time.Microsecond)
				values[index] = base
			}
			if row.key[j], err = canonicalKeyValue(base); err != nil {
				return nil, fmt.Errorf("第 %d 行 Key 的列 %s 的取值无法比较: %w", row.source, key[j], err)
			}
		}
		row.code = keyCode(row.key, fold)
		if first, duplicated := seen[row.code]; duplicated {
			return nil, fmt.Errorf("同批里 Key 重复：第 %d 行与第 %d 行的 Key 都是 %s", first+1, row.source, formatKey(row.key))
		}
		seen[row.code] = i
		w.rows[i] = row
	}
	sort.SliceStable(w.rows, func(i, j int) bool {
		return compareKeys(w.rows[i].key, w.rows[j].key) < 0
	})
	w.batchSize = insertBatchRows(d, len(w.columns))
	return w, nil
}

// escapeToHeap 把 rows 存进包级变量再取回：编译器因此把 rows 指向的存储和其中可达的值都分配在堆上。
// 存取点每次调用各建一个，读回经本次调用自己手里的指针，并发的调用不会取回别人的 rows。
func escapeToHeap(rows any) any {
	holder := &rows
	escapeSink.Store(holder)
	return *holder
}

// keyedRowsSource 把 rows 整理成一个切片值：单个模型是只有一个元素的切片，模型切片就是它本身。
// 切片的元素是模型本身，不是模型的指针。空切片的错误与 GORM 的 Create 相同。
func keyedRowsSource(rows any) (reflect.Value, error) {
	value := reflect.ValueOf(rows)
	if value.Kind() != reflect.Ptr || value.IsNil() {
		return reflect.Value{}, fmt.Errorf("rows 必须是模型或模型切片的非空指针，得到 %T", rows)
	}
	source := value.Elem()
	switch source.Kind() {
	case reflect.Struct:
		single := reflect.MakeSlice(reflect.SliceOf(source.Type()), 1, 1)
		single.Index(0).Set(source)
		return single, nil
	case reflect.Slice:
		switch source.Type().Elem().Kind() {
		case reflect.Struct:
		case reflect.Ptr:
			return reflect.Value{}, fmt.Errorf("rows 不能是模型指针的切片（[]%s）：按键写入会在副本上取值，副本挡不住对调用方对象的改写，请传模型切片的指针", source.Type().Elem())
		default:
			return reflect.Value{}, fmt.Errorf("rows 必须是模型或模型切片的非空指针，得到 %T", rows)
		}
		if source.Len() == 0 {
			return reflect.Value{}, gorm.ErrEmptySlice
		}
	default:
		return reflect.Value{}, fmt.Errorf("rows 必须是模型或模型切片的非空指针，得到 %T", rows)
	}
	return source, nil
}

// uniqueKeysMutex 让每个模型的唯一键只在锁内解析一次。
var uniqueKeysMutex sync.Mutex

// uniqueKeysCache 按模型类型缓存它的全部唯一键。GORM 的 ParseIndexes 每次解析都写共享 schema 里的字段，
// 并发调用各自解析就写同一个地址；所以每个模型只解析一次，之后的调用只读缓存。
var uniqueKeysCache sync.Map // reflect.Type → []uniqueKey

// uniqueKeysOf 返回模型的全部唯一键：每个模型只解析一次，解析结果按模型类型缓存，返回的切片只读。
func uniqueKeysOf(sch *schema.Schema) []uniqueKey {
	if cached, ok := uniqueKeysCache.Load(sch.ModelType); ok {
		return cached.([]uniqueKey)
	}
	uniqueKeysMutex.Lock()
	defer uniqueKeysMutex.Unlock()
	if cached, ok := uniqueKeysCache.Load(sch.ModelType); ok {
		return cached.([]uniqueKey)
	}
	keys := schemaUniqueKeys(sch)
	uniqueKeysCache.Store(sch.ModelType, keys)
	return keys
}

// uniqueKey 是模型 schema 上的一个唯一键。
type uniqueKey struct {
	// name 是「主键」、索引名或约束名。
	name    string
	columns []string
	primary bool
	// where 为真表示它是带 where 条件的部分唯一索引。
	where bool
	// expression 为真表示它的索引项带表达式或前缀长度，不是整列上的唯一索引。
	expression bool
}

// schemaUniqueKeys 列出模型的全部唯一键：主键、Class 为 UNIQUE 的索引、unique 标签形成的唯一约束。
// 唯一键只按 GORM 解析出的 schema 判定，不问数据库。
func schemaUniqueKeys(sch *schema.Schema) []uniqueKey {
	var keys []uniqueKey
	if len(sch.PrimaryFields) > 0 {
		keys = append(keys, uniqueKey{name: "主键", columns: columnNames(sch.PrimaryFields), primary: true})
	}
	for _, index := range sch.ParseIndexes() {
		if index.Class != "UNIQUE" {
			continue
		}
		uk := uniqueKey{name: index.Name, where: index.Where != ""}
		for _, option := range index.Fields {
			uk.columns = append(uk.columns, option.Field.DBName)
			if option.Expression != "" || option.Length > 0 {
				uk.expression = true
			}
		}
		keys = append(keys, uk)
	}
	for _, constraint := range sch.ParseUniqueConstraints() {
		keys = append(keys, uniqueKey{name: constraint.Name, columns: []string{constraint.Field.DBName}})
	}
	return keys
}

// columnNames 给出一组字段的数据库列名。
func columnNames(fields []*schema.Field) []string {
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.DBName
	}
	return names
}

// sameColumnSet 判断两组列名作为集合是否相等。
func sameColumnSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, column := range a {
		counts[column]++
	}
	for _, column := range b {
		if counts[column] == 0 {
			return false
		}
		counts[column]--
	}
	return true
}

// resolveKeyFields 校验 Key 并返回它的各个字段：Key 非空，列都存在且不重复，没有自增列与可空列，
// 并且等于全部主键列或某个完整唯一键的全部列。带 where 条件的部分唯一索引、带表达式或前缀长度的
// 索引都不能当 Key：前者在 MySQL 与达梦上是全量唯一索引、其余四个数据库的 ON CONFLICT 不认它。
func resolveKeyFields(sch *schema.Schema, key []string) ([]*schema.Field, error) {
	if len(key) == 0 {
		return nil, errors.New("Key 不能为空")
	}
	fields := make([]*schema.Field, len(key))
	seen := make(map[string]bool, len(key))
	for i, name := range key {
		if seen[name] {
			return nil, fmt.Errorf("Key 的列 %s 重复", name)
		}
		seen[name] = true
		field := sch.FieldsByDBName[name]
		if field == nil {
			return nil, fmt.Errorf("Key 的列 %q 不是模型 %s 的列", name, sch.Name)
		}
		if field.AutoIncrement {
			return nil, fmt.Errorf("Key 的列 %s 是自增列，不能当 Key：自增主键由数据库生成，按键写入时不带它的值", name)
		}
		if !field.PrimaryKey && !field.NotNull {
			return nil, fmt.Errorf("Key 的列 %s 可空，不能当 Key：Key 带 NULL 值时不触发冲突分支，每次都插入新行", name)
		}
		fields[i] = field
	}

	complete := false
	for _, uk := range uniqueKeysOf(sch) {
		if !sameColumnSet(uk.columns, key) {
			continue
		}
		switch {
		case uk.where:
			return nil, fmt.Errorf("Key %s 是带 where 条件的部分唯一索引 %s 的列，不能当 Key", formatNames(key), uk.name)
		case uk.expression:
			return nil, fmt.Errorf("Key %s 对应的唯一索引 %s 带表达式或前缀长度，不是整列上的唯一键", formatNames(key), uk.name)
		default:
			complete = true
		}
	}
	if !complete {
		return nil, fmt.Errorf("Key %s 不是模型 %s 的全部主键列，也不是它某个完整唯一键的全部列", formatNames(key), sch.Name)
	}
	return fields, nil
}

// checkOverwrite 校验 Overwrite 并完成 MySQL 上的校验：Overwrite 非空，列都存在且不重复，不含 Key 的列，
// 每一列都在写入列里且取值不是表达式；MySQL 上表里不能有 Key 以外的唯一键。
func (w *keyedWrite) checkOverwrite(kind dialect.Kind, overwrite []string) error {
	if len(overwrite) == 0 {
		return errors.New("Overwrite 不能为空")
	}
	columnIndex := make(map[string]int, len(w.columns))
	for i, column := range w.columns {
		columnIndex[column] = i
	}
	isKey := make(map[string]bool, len(w.key))
	for _, column := range w.key {
		isKey[column] = true
	}
	seen := make(map[string]bool, len(overwrite))
	for _, name := range overwrite {
		field := w.schema.FieldsByDBName[name]
		switch {
		case field == nil:
			return fmt.Errorf("Overwrite 的列 %q 不是模型 %s 的列", name, w.schema.Name)
		case isKey[name]:
			return fmt.Errorf("Overwrite 含 Key 的列 %s：命中既有行时 Key 列保持不变，不能覆盖", name)
		case seen[name]:
			return fmt.Errorf("Overwrite 的列 %s 重复", name)
		}
		seen[name] = true
		index, ok := columnIndex[name]
		if !ok {
			return fmt.Errorf("Overwrite 的列 %s 不在写入列里：它的取值全是零值且带数据库默认值，或者列不可创建", name)
		}
		for _, row := range w.rows {
			if isExpressionValue(row.values[index]) {
				return fmt.Errorf("第 %d 行 Overwrite 的列 %s 的取值是表达式，只能是值", row.source, name)
			}
		}
	}

	if kind != dialect.MySQL {
		return nil
	}
	for _, uk := range uniqueKeysOf(w.schema) {
		if sameColumnSet(uk.columns, w.key) {
			continue
		}
		if uk.primary && hasAutoIncrementColumn(w.schema, uk.columns) {
			continue
		}
		return fmt.Errorf("MySQL 上表 %s 除 Key %s 外还有唯一键 %s（列 %s）：ON DUPLICATE KEY UPDATE 不认冲突目标，撞到它会改写被撞到的那一行",
			w.table, formatNames(w.key), uk.name, formatNames(uk.columns))
	}
	return nil
}

// checkKeysNotNull 校验每一行 Key 的每一列都不为 NULL：六个数据库的唯一索引都不把两个 NULL 当成重复，
// 只插入语句每次都会插入新行，事后核对永远取不到这一行。
func (w *keyedWrite) checkKeysNotNull() error {
	for _, row := range w.rows {
		for i, index := range w.keyIndex {
			if isNullValue(row.values[index]) {
				return fmt.Errorf("第 %d 行 Key 的列 %s 取值为 NULL：唯一索引不把两个 NULL 当成重复，这一行永远核对不到", row.source, w.key[i])
			}
		}
	}
	return nil
}

// hasAutoIncrementColumn 判断 columns 里是否有自增列。
func hasAutoIncrementColumn(sch *schema.Schema, columns []string) bool {
	for _, column := range columns {
		if field := sch.FieldsByDBName[column]; field != nil && field.AutoIncrement {
			return true
		}
	}
	return false
}

// run 在一个事务里逐批执行 write：句柄已在事务里就沿用调用方的事务，否则自己开一个，任一批失败时
// 整体回滚。write 收到批号（从 1 计）与这一批的行。
func (w *keyedWrite) run(h *Handle, write func(r *batchRunner, no int, batch []keyedRow) error) error {
	inTransaction := func(tx *gorm.DB) error {
		r := &batchRunner{write: w, dialect: h.Dialect, private: privateSession(tx)}
		for start, no := 0, 1; start < len(w.rows); start, no = start+w.batchSize, no+1 {
			if err := write(r, no, w.rows[start:min(start+w.batchSize, len(w.rows))]); err != nil {
				return err
			}
		}
		return nil
	}
	db := h.gormDB()
	if _, inTx := db.Statement.ConnPool.(gorm.TxCommitter); inTx {
		return inTransaction(db)
	}
	return h.Transaction(func(tx *Handle) error {
		return inTransaction(tx.DB)
	})
}

// privateSession 返回本次调用私有的发语句实例：它与 tx 共用连接和上下文，Error 清成 nil。
// 语句错误会留在 GORM 的实例上，同一个实例上之后的语句都被跳过；私有实例每发一条语句都派生新实例，
// 一次失败的尝试因此不会让重做被跳过，回滚到保存点的命令也一定真的发出去。调用方的句柄不受影响。
func privateSession(tx *gorm.DB) *gorm.DB {
	private := tx.Session(&gorm.Session{NewDB: true})
	private.Error = nil
	return private
}

// batchRunner 承载一次按键写入里发出语句要用的一切。
type batchRunner struct {
	write   *keyedWrite
	dialect dialect.Dialect
	// private 是本次调用私有的发语句实例，交给方言的也是它。
	private *gorm.DB
}

// control 在事务上发一条保存点命令，每一步的返回值都检查。保存点命令不经预编译语句层，发到它下面的
// 连接上：保存点语句不支持预编译，每次调用的保存点名又各不相同，经预编译会被逐条缓存。
func (r *batchRunner) control(command string) error {
	connPool := r.private.Statement.ConnPool
	if prepared, ok := connPool.(*gorm.PreparedStmtTX); ok {
		connPool = prepared.Tx
	}
	sender := r.private.Session(&gorm.Session{NewDB: true, Context: r.private.Statement.Context})
	sender.Statement.ConnPool = connPool
	return sender.Exec(command).Error
}

// valuesOf 取出一批行的写入值。
func (r *batchRunner) valuesOf(batch []keyedRow) [][]any {
	values := make([][]any, len(batch))
	for i := range batch {
		values[i] = batch[i].values
	}
	return values
}

// segmentSize 给出按键取行的一条语句里最多容纳多少个 key：单列 key 用 IN 列表，按 MaxInListItems 分段；
// 复合 key 用 OR 列表，每段不超过 orKeysPerStatement 个。
func (w *keyedWrite) segmentSize() int {
	if len(w.key) == 1 {
		return MaxInListItems
	}
	return orKeysPerStatement
}

// keySegments 把一批行按取行语句的段长切开，保持批内的 Key 顺序。
func (w *keyedWrite) keySegments(batch []keyedRow) [][]keyedRow {
	size := w.segmentSize()
	segments := make([][]keyedRow, 0, (len(batch)+size-1)/size)
	for start := 0; start < len(batch); start += size {
		segments = append(segments, batch[start:min(start+size, len(batch))])
	}
	return segments
}

// keyCondition 构造按 Key 定位 rows 各行的条件。
func (w *keyedWrite) keyCondition(rows []keyedRow) clause.Expression {
	if len(w.key) == 1 {
		values := make([]any, 0, len(rows))
		for _, row := range rows {
			values = append(values, row.values[w.keyIndex[0]])
		}
		return clause.IN{Column: clause.Column{Name: w.key[0]}, Values: values}
	}
	conds := make([]clause.Expression, 0, len(rows))
	for _, row := range rows {
		equals := make([]clause.Expression, len(w.key))
		for i, index := range w.keyIndex {
			equals[i] = clause.Eq{Column: clause.Column{Name: w.key[i]}, Value: row.values[index]}
		}
		conds = append(conds, clause.And(equals...))
	}
	return clause.Or(conds...)
}

// selectKeys 从表里取出 rows 各行的 Key 所在行的 key 列，返回每一行的 Key 取值（规范形态之前、与模型的
// 字段取值同一种表示）。查询不走模型：不经过软删除 scope 与查询钩子。lock 为真时语句带 FOR UPDATE：
// MySQL 的核对靠它是当前读，达梦的先锁键靠它锁住既有行。DryRun 会话下语句文本已生成，返回
// ErrDryRunModeUnsupported。
func (r *batchRunner) selectKeys(rows []keyedRow, lock bool) (keys [][]any, err error) {
	fields := r.write.keyFields
	columns := make([]clause.Column, len(fields))
	for i, name := range r.write.key {
		columns[i] = clause.Column{Name: name}
	}
	query := r.private.Table(r.write.table).
		Clauses(clause.Select{Columns: columns}).
		Where(r.write.keyCondition(rows))
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	result, err := query.Rows()
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := result.Close(); err == nil {
			err = closeErr
		}
	}()

	returned, err := result.Columns()
	if err != nil {
		return nil, err
	}
	if len(returned) != len(fields) {
		return nil, fmt.Errorf("按 key 取行的语句返回 %d 列，应为 %d 列", len(returned), len(fields))
	}
	ctx := r.private.Statement.Context
	for result.Next() {
		// 与 GORM 读模型时同一个办法：每个值扫进字段类型的指针，再经字段的 Set 换成模型的取值。
		holder := reflect.New(r.write.schema.ModelType)
		values := make([]any, len(fields))
		for i, field := range fields {
			values[i] = field.NewValuePool.Get()
		}
		if err := result.Scan(values...); err != nil {
			return nil, err
		}
		key := make([]any, len(fields))
		for i, field := range fields {
			if err := field.Set(ctx, holder, values[i]); err != nil {
				return nil, err
			}
			key[i], _ = field.ValueOf(ctx, holder)
			field.NewValuePool.Put(values[i])
		}
		keys = append(keys, key)
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}
