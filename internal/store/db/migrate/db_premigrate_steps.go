package dbmigrate

import (
	"context"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"

	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

const (
	dbPreMigrateBatchDefault = 500
	dbPreMigrateBatchBlob    = 100
	dbPreMigrateBatchLog     = 2000

	// copyMaxBindVariables 是一条 INSERT 绑定参数个数的上限。SQLite 单条语句最多绑定
	// 32766 个参数，金仓单条语句的参数个数超过约 3.2 万个时同样报错。
	copyMaxBindVariables = 32000
	// copyNullMaskColumn 是读源表时附带的 NULL 掩码列的别名。
	copyNullMaskColumn = "nookmux_null_mask"
	// copyNullMaskBits 是 NULL 掩码可用的位数。掩码由各列 IS NULL 的判定结果相加得到，
	// PostgreSQL 系与达梦按 32 位整数相加，最高位到 2^30 时和仍在取值范围内。
	copyNullMaskBits = 31
)

// copyInsertChunk 给出一条 INSERT 最多写入的行数：不超过批大小与目标库方言的单条插入行数上限 maxRows，
// 绑定参数个数不超过 copyMaxBindVariables。
func copyInsertChunk(batchSize int, maxRows int, columns int) int {
	if columns <= 0 {
		return min(batchSize, maxRows)
	}
	return max(1, min(batchSize, maxRows, copyMaxBindVariables/columns))
}

type dbPreMigrateStep interface {
	Name() string
	Run(ctx context.Context, job *DBPreMigrateJob, src, dst *dbstore.Handle, params DBPreMigrateStartParams) error
}

type gormTableCopyStep[T any] struct {
	name      string
	batchSize int
}

func (s gormTableCopyStep[T]) Name() string { return s.name }

// model 返回这一步拷贝的模型。
func (s gormTableCopyStep[T]) model() any { return new(T) }

func (s gormTableCopyStep[T]) Run(ctx context.Context, job *DBPreMigrateJob, src, dst *dbstore.Handle, params DBPreMigrateStartParams) error {
	setMigrateStep(job, i18n.MsgDBMigrateStepMigratingTable, map[string]any{"Table": s.name})
	appendMigrateLog(job, i18n.MsgDBMigrateLogTableStart, map[string]any{"Table": s.name})

	copied, total, err := copyTable[T](ctx, src, dst, copyTableOptions{
		ClearDst:  params.Force,
		BatchSize: s.batchSize,
	}, func(done int64, all int64) {
		job.setTableProgress(s.name, done, all)
	})
	job.setTableProgress(s.name, copied, total)
	if err != nil {
		appendMigrateLog(job, i18n.MsgDBMigrateLogTableFailed, map[string]any{
			"Table": s.name,
			"Error": i18n.ResolveError(job.jobLang(), err, ""),
		})
		return err
	}
	appendMigrateLog(job, i18n.MsgDBMigrateLogTableDoneCount, map[string]any{
		"Table":  s.name,
		"Copied": copied,
		"Total":  total,
	})
	return nil
}

type copyTableOptions struct {
	// ClearDst 为 true 时先清空目标表再拷贝。
	ClearDst bool
	// BatchSize 是每批读取与写入的行数，小于等于 0 时取默认值。
	BatchSize int
}

// copyTable 把源库句柄 src 里 T 这张表的数据按原值拷贝到目标库句柄 dst，返回拷贝的行数与
// 开始拷贝时源表的行数（都含软删行）。
//
// 按主键排序分批读出源表，每批在 dst 的一个事务里写入；读入结构体后认不出 NULL 的
// 列，按源库里是不是 NULL 写回。拷贝完成后比对两边的行数，不一致即报错。
func copyTable[T any](ctx context.Context, src, dst *dbstore.Handle, opts copyTableOptions, onProgress func(done int64, total int64)) (int64, int64, error) {
	if src == nil || dst == nil {
		return 0, 0, fmt.Errorf("src/dst 数据库句柄不能为空")
	}
	// 读源表只用连接；写目标表要经句柄开事务，句柄留给 copyBatch。
	source := src.DB
	if opts.BatchSize <= 0 {
		opts.BatchSize = dbPreMigrateBatchDefault
	}

	modelPtr := new(T)
	var total int64
	if err := source.WithContext(ctx).Unscoped().Model(modelPtr).Count(&total).Error; err != nil {
		return 0, 0, err
	}

	if opts.ClearDst {
		if err := clearTable(dst.WithContext(ctx).DB, modelPtr); err != nil {
			return 0, total, err
		}
	}

	stmt := &gorm.Statement{DB: source}
	if err := stmt.Parse(modelPtr); err != nil {
		return 0, total, fmt.Errorf("解析拷贝模型失败: %w", err)
	}
	sch := stmt.Schema
	if len(sch.PrimaryFields) == 0 {
		return 0, total, fmt.Errorf("表 %s 没有主键，无法分批拷贝", sch.Table)
	}
	probe, err := newCopyProbe(sch)
	if err != nil {
		return 0, total, err
	}
	orderBy := make([]clause.OrderByColumn, 0, len(sch.PrimaryFields))
	for _, field := range sch.PrimaryFields {
		orderBy = append(orderBy, clause.OrderByColumn{Column: clause.Column{Name: field.DBName}})
	}
	// 每批查询都从 base 起步：带上 SELECT 列表与排序，再叠加翻页条件。
	base := source.WithContext(ctx).Unscoped().Model(modelPtr).
		Clauses(clause.Select{Expression: probe.selectExpr(sch)}).
		Clauses(clause.OrderBy{Columns: orderBy}).
		Session(&gorm.Session{})

	var copied int64
	var cursor []any
	for {
		rows := []copyRow[T]{}
		query := base
		if cursor != nil {
			query = query.Where(copyCursorCondition(sch, cursor))
		}
		if err := query.Limit(opts.BatchSize).Find(&rows).Error; err != nil {
			return copied, total, err
		}
		if len(rows) == 0 {
			break
		}
		if ctx != nil && ctx.Err() != nil {
			return copied, total, ctx.Err()
		}
		if err := copyBatch(ctx, dst, sch, probe, rows, opts.BatchSize); err != nil {
			return copied, total, err
		}
		copied += int64(len(rows))
		if onProgress != nil {
			onProgress(copied, total)
		}
		if len(rows) < opts.BatchSize {
			break
		}
		cursor = copyRowCursor(ctx, sch, &rows[len(rows)-1].Model)
	}
	if onProgress != nil {
		onProgress(copied, total)
	}
	if err := verifyCopiedRows(ctx, src.DB, dst.DB, sch); err != nil {
		return copied, total, err
	}
	return copied, total, nil
}

// copyRow 是从源库读出的一行：模型的全部列之外附带一列 NULL 掩码。
type copyRow[T any] struct {
	Model    T     `gorm:"embedded"`
	NullMask int64 `gorm:"column:nookmux_null_mask"`
}

// copyProbeField 是一列需要附带掩码位的源列，以及它在掩码里占的位。
type copyProbeField struct {
	field   *schema.Field
	nullBit int64 // 源列为 NULL 时置位
	// emptyBlob 为 true 表示这是字节串列：源列是 NULL 还是空字节串，只能靠掩码位区分。
	emptyBlob bool
}

// copyProbe 列出一张源表里需要附带 NULL 掩码的列；没有这样的列时为 nil。
type copyProbe struct {
	fields []copyProbeField
}

// newCopyProbe 找出读入结构体后认不出源值的列，在掩码里各占一位：
//   - 字节串列：金仓驱动把空字节串也读成零值，读出零值时源列可能是 NULL，也可能是
//     空字节串；
//   - 可空的非指针字段里零值写库不是 NULL 的列（int、string 等）：读出零值时，
//     源列可能是 NULL，也可能是零值。
//
// 其余字段不需要掩码：指针字段用 nil 表示 NULL，gorm.DeletedAt 这类零值写库即 NULL
// 的字段写回时仍是 NULL。
func newCopyProbe(sch *schema.Schema) (*copyProbe, error) {
	zeroRow := reflect.New(sch.ModelType)
	probe := &copyProbe{}
	for _, field := range sch.Fields {
		if field.DBName == "" || field.PrimaryKey || field.FieldType.Kind() == reflect.Ptr {
			continue
		}
		probeField := copyProbeField{field: field}
		zeroIsNull := copyZeroIsNull(field, zeroRow)
		switch {
		case zeroIsNull && copyIsBlob(field):
			probeField.emptyBlob = true
		case zeroIsNull, field.NotNull:
			continue
		}
		if len(probe.fields) >= copyNullMaskBits {
			return nil, fmt.Errorf("表 %s 需要区分 NULL 的列超过 %d 个，NULL 掩码放不下", sch.Table, copyNullMaskBits)
		}
		probeField.nullBit = 1 << uint(len(probe.fields))
		probe.fields = append(probe.fields, probeField)
	}
	if len(probe.fields) == 0 {
		return nil, nil
	}
	return probe, nil
}

// copyIsBlob 判断字段是不是按字节串原样存取的列：不带序列化器、列类型不是 json 的
// 非指针字节串。
func copyIsBlob(field *schema.Field) bool {
	if field.Serializer != nil || strings.EqualFold(field.TagSettings["TYPE"], "json") {
		return false
	}
	fieldType := field.FieldType
	return fieldType.Kind() == reflect.Slice && fieldType.Elem().Kind() == reflect.Uint8
}

// copyZeroIsNull 判断字段的零值写进数据库时是不是 NULL：实现 driver.Valuer 的字段看它
// 给出的值；其余字段里只有字节串按 NULL 看待（各驱动对 nil 字节串的写法不一，字节串
// 列的 NULL 与空字节串一律由 NULL 掩码位决定）。
func copyZeroIsNull(field *schema.Field, row reflect.Value) bool {
	value, _ := field.ValueOf(context.Background(), row)
	if valuer, ok := value.(driver.Valuer); ok {
		driverValue, err := valuer.Value()
		return err == nil && driverValue == nil
	}
	return copyIsBlob(field)
}

// selectExpr 给出读源表的 SELECT 列表：模型的全部列，再加上 NULL 掩码。掩码是各列
// IS NULL 的位之和，一条查询就把 NULL 与零值分开。
func (p *copyProbe) selectExpr(sch *schema.Schema) clause.Expression {
	columns := make([]any, 0, len(sch.DBNames))
	for _, name := range sch.DBNames {
		columns = append(columns, clause.Column{Table: clause.CurrentTable, Name: name})
	}
	exprs := []clause.Expression{clause.Expr{
		SQL:  strings.TrimSuffix(strings.Repeat("?, ", len(columns)), ", "),
		Vars: columns,
	}}
	if p == nil {
		return clause.CommaExpression{Exprs: exprs}
	}
	terms := make([]clause.Expression, 0, len(p.fields))
	for _, probeField := range p.fields {
		terms = append(terms, clause.Expr{
			SQL:  fmt.Sprintf("CASE WHEN ? IS NULL THEN %d ELSE 0 END", probeField.nullBit),
			Vars: []any{clause.Column{Table: clause.CurrentTable, Name: probeField.field.DBName}},
		})
	}
	vars := make([]any, 0, len(terms)+1)
	for _, term := range terms {
		vars = append(vars, term)
	}
	exprs = append(exprs, clause.Expr{
		SQL:  "(" + strings.Join(sqlPlaceholders(len(terms)), " + ") + ") AS ?",
		Vars: append(vars, clause.Column{Name: copyNullMaskColumn}),
	})
	return clause.CommaExpression{Exprs: exprs}
}

// sqlPlaceholders 给出 n 个占位符。
func sqlPlaceholders(n int) []string {
	placeholders := make([]string, n)
	for i := range placeholders {
		placeholders[i] = "?"
	}
	return placeholders
}

// nullColumns 把一行的 NULL 掩码翻译成值为 NULL 的列。
func (p *copyProbe) nullColumns(mask int64) dbstore.NullColumns {
	if p == nil || mask == 0 {
		return nil
	}
	columns := dbstore.NullColumns{}
	for _, probeField := range p.fields {
		if mask&probeField.nullBit != 0 {
			columns[probeField.field.DBName] = struct{}{}
		}
	}
	return columns
}

// fillEmptyBlobs 把源列非 NULL、读入结构体却是零值的字节串列换成空字节串，写进
// 目标库的才是源库里的空字节串。
func (p *copyProbe) fillEmptyBlobs(ctx context.Context, table string, row reflect.Value, mask int64) error {
	if p == nil {
		return nil
	}
	for _, probeField := range p.fields {
		if !probeField.emptyBlob || mask&probeField.nullBit != 0 {
			continue
		}
		if _, isZero := probeField.field.ValueOf(ctx, row); isZero {
			if err := probeField.field.Set(ctx, row, []byte{}); err != nil {
				return fmt.Errorf("表 %s 的列 %s 写入空字节串失败: %w", table, probeField.field.DBName, err)
			}
		}
	}
	return nil
}

// copyCursorCondition 给出「排在上一批末行之后」的条件：单列主键直接比较大小，
// 复合主键按各列依次比较。
func copyCursorCondition(sch *schema.Schema, last []any) clause.Expression {
	pks := sch.PrimaryFields
	column := func(i int) clause.Column { return clause.Column{Name: pks[i].DBName} }
	if len(pks) == 1 {
		return clause.Gt{Column: column(0), Value: last[0]}
	}
	conds := make([]clause.Expression, 0, len(pks))
	for k := range pks {
		cond := make([]clause.Expression, 0, k+1)
		for j := 0; j < k; j++ {
			cond = append(cond, clause.Eq{Column: column(j), Value: last[j]})
		}
		conds = append(conds, clause.And(append(cond, clause.Gt{Column: column(k), Value: last[k]})...))
	}
	return clause.Or(conds...)
}

// copyRowCursor 取出一行的主键取值，作为下一批查询的起点。
func copyRowCursor[T any](ctx context.Context, sch *schema.Schema, row *T) []any {
	value := reflect.ValueOf(row).Elem()
	last := make([]any, len(sch.PrimaryFields))
	for i, field := range sch.PrimaryFields {
		last[i], _ = field.ValueOf(ctx, value)
	}
	return last
}

// copyBatch 把一批源行经目标库句柄 dst 写进目标库，源行里认不出 NULL 的列按 NULL 掩码
// 写回源值：掩码位表明源列是 NULL 的写 NULL，字节串列源列不是 NULL 而读出零值的写
// 空字节串。
func copyBatch[T any](ctx context.Context, dst *dbstore.Handle, sch *schema.Schema, probe *copyProbe, rows []copyRow[T], batchSize int) error {
	batch := make([]T, len(rows))
	var nulls []dbstore.NullColumns
	for i := range rows {
		if err := probe.fillEmptyBlobs(ctx, sch.Table, reflect.ValueOf(&rows[i].Model), rows[i].NullMask); err != nil {
			return err
		}
		batch[i] = rows[i].Model
		if columns := probe.nullColumns(rows[i].NullMask); columns != nil {
			if nulls == nil {
				nulls = make([]dbstore.NullColumns, len(rows))
			}
			nulls[i] = columns
		}
	}
	chunk := copyInsertChunk(batchSize, dst.Dialect.MaxInsertRows(), len(sch.DBNames))
	// 每批写入包在独立事务中：将整批语句钉定在同一连接上执行（达梦 IDENTITY_INSERT
	// 的 SET/INSERT/SET OFF 依赖会话粘性），并保证批级原子性、减少 commit 次数。
	return dst.WithContext(ctx).Transaction(func(dtx *dbstore.Handle) error {
		return dtx.Session(&gorm.Session{CreateBatchSize: chunk}).CreateExactWithNulls(&batch, nulls)
	})
}

// verifyCopiedRows 拷贝完成后比对源库与目标库的行数（Unscoped 总数，含软删行），
// 不一致时迁移失败并列出表名与两边的行数。
func verifyCopiedRows(ctx context.Context, src *gorm.DB, dst *gorm.DB, sch *schema.Schema) error {
	var sourceCount, targetCount int64
	if err := src.WithContext(ctx).Unscoped().Table(sch.Table).Count(&sourceCount).Error; err != nil {
		return fmt.Errorf("统计源库表 %s 的行数失败: %w", sch.Table, err)
	}
	if err := dst.WithContext(ctx).Unscoped().Table(sch.Table).Count(&targetCount).Error; err != nil {
		return fmt.Errorf("统计目标库表 %s 的行数失败: %w", sch.Table, err)
	}
	if sourceCount != targetCount {
		return i18n.NewError(i18n.MsgDBMigrateRowCountMismatch, map[string]any{
			"Table":  sch.Table,
			"Source": sourceCount,
			"Target": targetCount,
		})
	}
	return nil
}

func clearTable(db *gorm.DB, model any) error {
	if db == nil {
		return fmt.Errorf("db 不能为空")
	}
	if model == nil {
		return fmt.Errorf("model 不能为空")
	}
	return db.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(model).Error
}
