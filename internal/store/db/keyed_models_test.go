package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 按键写入（Upsert 与 InsertIgnore）的测试模型与共用助手：纯 Go 测试与六库 live 测试都用它们。

// keyedRow 是按键写入测试的主模型：key 非空且带唯一索引，是 Key；name、note、remark 是被覆盖的列；
// group 与 status 在覆盖范围之外，status 带默认值标签；created_at 在创建时由 GORM 填上。
// 自增主键 id 不带值写入。
type keyedRow struct {
	Id        int64     `gorm:"primaryKey"`
	Key       string    `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_key"`
	Group     string    `gorm:"column:group;type:varchar(64)"`
	Name      *string   `gorm:"column:name;type:varchar(255);not null"`
	Note      string    `gorm:"column:note;type:text;not null"`
	Remark    *string   `gorm:"column:remark;type:varchar(255)"`
	Status    int       `gorm:"column:status;default:7"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (keyedRow) TableName() string { return "dbstore_keyed_rows" }

// keyedKey 是 keyedRow 的 Key；keyedSpec 让 name、note、remark 三列取本次写入值。
var (
	keyedKey  = []string{"key"}
	keyedSpec = dialect.UpsertSpec{Key: keyedKey, Overwrite: []string{"name", "note", "remark"}}
)

// keyedCompositeRow 是复合主键的模型：主键是 group、model 两列。
type keyedCompositeRow struct {
	Group   string `gorm:"column:group;type:varchar(64);primaryKey"`
	Model   string `gorm:"column:model;type:varchar(64);primaryKey"`
	Text    string `gorm:"column:text;type:text"`
	Enabled bool
}

func (keyedCompositeRow) TableName() string { return "dbstore_keyed_composite_rows" }

// keyedCompositeKey 是 keyedCompositeRow 的全部主键列；keyedCompositeSpec 只覆盖 text。
var (
	keyedCompositeKey  = []string{"group", "model"}
	keyedCompositeSpec = dialect.UpsertSpec{Key: keyedCompositeKey, Overwrite: []string{"text"}}
)

// keyedHookRow 与 keyedRow 的非空列相同，创建与保存的四个钩子都记账，用来核对按键写入不经过 Create 回调链。
type keyedHookRow struct {
	Id     int64  `gorm:"primaryKey"`
	Key    string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_hook_key"`
	Name   *string
	Note   string
	Status int `gorm:"default:7"`
}

func (keyedHookRow) TableName() string { return "dbstore_keyed_hook_rows" }

// keyedHookCallsType 是 keyedHookRow 四个钩子与「创建之后」回调各自的触发次数。
type keyedHookCallsType struct {
	beforeSave, afterSave, beforeCreate, afterCreate, callback int
}

// keyedHookCalls 记录 keyedHookRow 四个钩子与「创建之后」回调各自的触发次数。
var keyedHookCalls keyedHookCallsType

// reset 清零计数。
func (c *keyedHookCallsType) reset() {
	*c = keyedHookCallsType{}
}

func (r *keyedHookRow) BeforeSave(*gorm.DB) error {
	keyedHookCalls.beforeSave++
	r.Name = keyedName("BeforeSave")
	return nil
}

func (r *keyedHookRow) AfterSave(*gorm.DB) error {
	keyedHookCalls.afterSave++
	return nil
}

func (r *keyedHookRow) BeforeCreate(*gorm.DB) error {
	keyedHookCalls.beforeCreate++
	r.Note = "BeforeCreate"
	return nil
}

func (r *keyedHookRow) AfterCreate(*gorm.DB) error {
	keyedHookCalls.afterCreate++
	return nil
}

// keyedSoftRow 带软删除列：核对语句不走模型，软删的行同样算在表里。
type keyedSoftRow struct {
	Id        int64          `gorm:"primaryKey"`
	Key       string         `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_soft_key"`
	Name      *string        `gorm:"column:name;type:varchar(255)"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (keyedSoftRow) TableName() string { return "dbstore_keyed_soft_rows" }

// keyedExtraUniqueRow 在 Key（key）之外另有一个唯一索引（code），用来撞 Key 以外的唯一键。
type keyedExtraUniqueRow struct {
	Id   int64  `gorm:"primaryKey"`
	Key  string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_extra_key"`
	Code string `gorm:"column:code;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_extra_code"`
	Name *string
}

func (keyedExtraUniqueRow) TableName() string { return "dbstore_keyed_extra_unique_rows" }

// keyedTaggedRow 在 Key（key）之外有一列带 unique 标签（code）。
type keyedTaggedRow struct {
	Id   int64  `gorm:"primaryKey"`
	Key  string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_tagged_key"`
	Code string `gorm:"column:code;type:varchar(64);unique"`
}

func (keyedTaggedRow) TableName() string { return "dbstore_keyed_tagged_rows" }

// keyedPartialRow 的 code 上是带 where 条件的部分唯一索引。
type keyedPartialRow struct {
	Id     int64  `gorm:"primaryKey"`
	Key    string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_partial_key"`
	Code   string `gorm:"column:code;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_partial_code,where:status = 1"`
	Status int
}

func (keyedPartialRow) TableName() string { return "dbstore_keyed_partial_rows" }

// keyedNullableKeyRow 的唯一索引建在可空列 email 上。
type keyedNullableKeyRow struct {
	Id    int64   `gorm:"primaryKey"`
	Email *string `gorm:"column:email;type:varchar(64);uniqueIndex:uk_dbstore_keyed_nullable_email"`
}

func (keyedNullableKeyRow) TableName() string { return "dbstore_keyed_nullable_rows" }

// keyedNotNullKeyRow 的 Key 列 email 非空；指针字段取 nil 时写入的是 NULL。
type keyedNotNullKeyRow struct {
	Id    int64   `gorm:"primaryKey"`
	Email *string `gorm:"column:email;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_notnull_email"`
}

func (keyedNotNullKeyRow) TableName() string { return "dbstore_keyed_notnull_rows" }

// keyedDefaultRow 的 alt 带数据库默认值（default:null）：零值行在这一列取到的是 DEFAULT 表达式。
type keyedDefaultRow struct {
	Id   int64  `gorm:"primaryKey"`
	Code string `gorm:"column:code;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_default_code"`
	Alt  int    `gorm:"column:alt;default:null"`
	Note string `gorm:"column:note;type:text"`
}

func (keyedDefaultRow) TableName() string { return "dbstore_keyed_default_rows" }

// keyedDefaultKeyRow 的 Key 列 seq 非空、带数据库默认值（default:null）与唯一索引：零值行在 Key 上取到的是
// DEFAULT 表达式。它只用于不触库的校验用例，各库的建表语句对这种列的写法不一致。
type keyedDefaultKeyRow struct {
	Id   int64  `gorm:"primaryKey"`
	Seq  int    `gorm:"column:seq;not null;default:null;uniqueIndex:uk_dbstore_keyed_default_key_seq"`
	Note string `gorm:"column:note;type:text"`
}

func (keyedDefaultKeyRow) TableName() string { return "dbstore_keyed_default_key_rows" }

// keyedWideRow 是 61 列的模型：key 加 60 个整数列，没有自增主键。每行绑定的参数多，批大小由
// 「单条语句的参数上限 ÷ 列数」决定。
type keyedWideRow struct {
	Key string `gorm:"column:key;type:varchar(64);not null;uniqueIndex:uk_dbstore_keyed_wide_key"`
	C01, C02, C03, C04, C05, C06, C07, C08, C09, C10,
	C11, C12, C13, C14, C15, C16, C17, C18, C19, C20,
	C21, C22, C23, C24, C25, C26, C27, C28, C29, C30,
	C31, C32, C33, C34, C35, C36, C37, C38, C39, C40,
	C41, C42, C43, C44, C45, C46, C47, C48, C49, C50,
	C51, C52, C53, C54, C55, C56, C57, C58, C59, C60 int64
}

func (keyedWideRow) TableName() string { return "dbstore_keyed_wide_rows" }

// keyedWideColumns 是 keyedWideRow 一行绑定的参数个数。
const keyedWideColumns = 61

// keyedModels 列出按键写入测试用到的全部模型，建表时一次传入。
func keyedModels() []any {
	return []any{
		&keyedRow{}, &keyedCompositeRow{}, &keyedHookRow{}, &keyedSoftRow{}, &keyedExtraUniqueRow{},
		&keyedTaggedRow{}, &keyedPartialRow{}, &keyedNullableKeyRow{}, &keyedNotNullKeyRow{},
		&keyedDefaultRow{}, &keyedWideRow{},
	}
}

// keyedName 返回 s 的指针。
func keyedName(s string) *string { return &s }

// keyedExtraLines 读出 keyedExtraUniqueRow 的表的全部行，按 key 排序。
func keyedExtraLines(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	var rows []keyedExtraUniqueRow
	if err := handle.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读 keyedExtraUniqueRow 的表失败: %v", err)
	}
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = fmt.Sprintf("%s | code=%s | name=%s", row.Key, row.Code, keyedText(row.Name))
	}
	return lines
}

// newKeyedRow 造一行 keyedRow：name、note 是覆盖列的取值，group 是覆盖范围之外的列，status 与 remark 留零值。
func newKeyedRow(key, group, name, note string) keyedRow {
	return keyedRow{Key: key, Group: group, Name: keyedName(name), Note: note}
}

// keyedRows 造 count 行 keyedRow，Key 是从 from 起的零填充序号。
func keyedRows(from, count int) []keyedRow {
	rows := make([]keyedRow, count)
	for i := range rows {
		n := from + i
		rows[i] = newKeyedRow(fmt.Sprintf("k%04d", n), fmt.Sprintf("g%d", n), fmt.Sprintf("n%d", n), fmt.Sprintf("t%d", n))
	}
	return rows
}

// keyedWideField 返回 keyedWideRow 第 column 个整数列（从 1 计）的地址。
func keyedWideField(row *keyedWideRow, column int) *int64 {
	values := [...]*int64{
		&row.C01, &row.C02, &row.C03, &row.C04, &row.C05, &row.C06, &row.C07, &row.C08, &row.C09, &row.C10,
		&row.C11, &row.C12, &row.C13, &row.C14, &row.C15, &row.C16, &row.C17, &row.C18, &row.C19, &row.C20,
		&row.C21, &row.C22, &row.C23, &row.C24, &row.C25, &row.C26, &row.C27, &row.C28, &row.C29, &row.C30,
		&row.C31, &row.C32, &row.C33, &row.C34, &row.C35, &row.C36, &row.C37, &row.C38, &row.C39, &row.C40,
		&row.C41, &row.C42, &row.C43, &row.C44, &row.C45, &row.C46, &row.C47, &row.C48, &row.C49, &row.C50,
		&row.C51, &row.C52, &row.C53, &row.C54, &row.C55, &row.C56, &row.C57, &row.C58, &row.C59, &row.C60,
	}
	return values[column-1]
}

// keyedWideRows 造 count 行 keyedWideRow，Key 是从 from 起的零填充序号，各整数列取它的序号。
func keyedWideRows(from, count int) []keyedWideRow {
	rows := make([]keyedWideRow, count)
	for i := range rows {
		rows[i].Key = fmt.Sprintf("k%04d", from+i)
		for column := 1; column < keyedWideColumns; column++ {
			*keyedWideField(&rows[i], column) = int64(column)
		}
	}
	return rows
}

// keyedLine 把读回的一行 keyedRow 渲染成便于逐行比对的文本：created_at 只区分已填与零值。
func keyedLine(r keyedRow) string {
	return fmt.Sprintf("%s | group=%s | name=%s | note=%q | remark=%s | status=%d | created_at=%s",
		r.Key, r.Group, keyedText(r.Name), r.Note, keyedText(r.Remark), r.Status, keyedTime(r.CreatedAt))
}

// keyedText 把可空文本写成不带歧义的形式：NULL 写作 <NULL>，其余写成带引号的字符串。
func keyedText(s *string) string {
	if s == nil {
		return "<NULL>"
	}
	return fmt.Sprintf("%q", *s)
}

// keyedTime 报告时间列是否已填。
func keyedTime(at time.Time) string {
	if at.IsZero() {
		return "<零值>"
	}
	return "已填"
}

// keyedLines 把一批行渲染成逐行比对的文本。
func keyedLines(rows []keyedRow) []string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, keyedLine(row))
	}
	return lines
}

// loadKeyedRows 读出 keyedRow 的表的全部行，按 key 排序。
func loadKeyedRows(t *testing.T, handle *dbstore.Handle) []keyedRow {
	t.Helper()
	var rows []keyedRow
	if err := handle.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读 keyedRow 的表失败: %v", err)
	}
	return rows
}

// loadKeyedLines 读出 keyedRow 的表的全部行并渲染成文本，按 key 排序。
func loadKeyedLines(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return keyedLines(loadKeyedRows(t, handle))
}

// clearKeyedTable 清空 model 的表，连软删的行一起。
func clearKeyedTable(t *testing.T, handle *dbstore.Handle, model any) {
	t.Helper()
	if err := handle.Unscoped().Where("1 = 1").Delete(model).Error; err != nil {
		t.Fatalf("清空 %T 的表失败: %v", model, err)
	}
}

// insertModelRows 以 map 行给 model 的表写入 rows：不经过结构体 Create，带默认值的列不会被换成默认值。
func insertModelRows(t *testing.T, handle *dbstore.Handle, model any, rows ...map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("给 %T 的表写入第 %d 行失败: %v", model, i+1, err)
		}
	}
}

// insertKeyedRows 以 map 行给 keyedRow 的表写入 rows。
func insertKeyedRows(t *testing.T, handle *dbstore.Handle, rows ...map[string]any) {
	t.Helper()
	insertModelRows(t, handle, &keyedRow{}, rows...)
}

// keyedCreateRow 在 handle 上以 map 行给 keyedRow 的表写入一行，返回它的错误：在 goroutine 里调用时用它。
func keyedCreateRow(handle *dbstore.Handle, key, group, name, note string) error {
	return handle.Model(&keyedRow{}).Create(map[string]any{"key": key, "group": group, "name": name, "note": note}).Error
}

// keyedFilled 是落库之后 created_at 的样子：已填，具体时刻不比对。
var keyedFilled = time.Date(2026, 12, 1, 10, 20, 30, 0, time.UTC)

// keyedStored 把一行将要写入的值还原成落库之后读回的样子：status 取默认值 7，created_at 已填。
func keyedStored(r keyedRow) keyedRow {
	if r.Status == 0 {
		r.Status = 7
	}
	r.CreatedAt = keyedFilled
	return r
}

// keyedCreatedLines 把一批以 map 行写入的行渲染成读回的文本：带默认值的 status 取默认值 7，创建时间不写。
func keyedCreatedLines(rows []keyedRow) []string {
	created := make([]keyedRow, len(rows))
	for i, row := range rows {
		created[i] = keyedStored(row)
		created[i].CreatedAt = time.Time{}
	}
	return keyedLines(created)
}

// keyedStoredLines 把一批将要由按键写入的行渲染成它们落库之后的文本。
func keyedStoredLines(rows []keyedRow) []string {
	stored := make([]keyedRow, len(rows))
	for i, row := range rows {
		stored[i] = keyedStored(row)
	}
	return keyedLines(stored)
}

// keyedCompositeLines 读出 keyedCompositeRow 的表的全部行，按 group、model 排序。
func keyedCompositeLines(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	var rows []keyedCompositeRow
	if err := handle.Order(clause.OrderByColumn{Column: clause.Column{Name: "group"}}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "model"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读 keyedCompositeRow 的表失败: %v", err)
	}
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = row.Group + "/" + row.Model + "=" + row.Text + " enabled=" + strconv.FormatBool(row.Enabled)
	}
	return lines
}

// countTable 返回 model 的表里的行数，连软删的行一起。
func countTable(t *testing.T, handle *dbstore.Handle, model any) int64 {
	t.Helper()
	var count int64
	if err := handle.Unscoped().Model(model).Count(&count).Error; err != nil {
		t.Fatalf("统计 %T 的行数失败: %v", model, err)
	}
	return count
}

// keyedColumns 是 keyedRow 一行绑定的参数个数（自增主键不带值）。
const keyedColumns = 7

// keyedBatchSize 给出 handle 的库上一批的行数：MaxInsertRows、方言的 MaxInsertRows()、绑定参数上限
// ÷ 列数三者的最小值。columns 是模型一行绑定的参数个数。
func keyedBatchSize(handle *dbstore.Handle, columns int) int {
	d := handle.Dialect
	return max(1, min(dbstore.MaxInsertRows, d.MaxInsertRows(), min(dbstore.MaxBindParams, d.MaxBindParams())/columns))
}

// keyedStatement 是记录下的一条语句：text 里的占位符原样保留，vars 是它的绑定值。
type keyedStatement struct {
	text string
	vars []any
}

// keyedStatementLog 记录 GORM 输出的每条语句，执行出错的语句也记。
type keyedStatementLog struct {
	gormlogger.Interface
	mu         sync.Mutex
	statements []keyedStatement
}

func newKeyedStatementLog() *keyedStatementLog {
	return &keyedStatementLog{Interface: gormlogger.Discard}
}

func (l *keyedStatementLog) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }

func (l *keyedStatementLog) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	fc()
}

func (l *keyedStatementLog) ParamsFilter(_ context.Context, sql string, vars ...interface{}) (string, []interface{}) {
	l.mu.Lock()
	l.statements = append(l.statements, keyedStatement{text: sql, vars: vars})
	l.mu.Unlock()
	return sql, nil
}

// take 返回到目前为止记录到的语句，并清空记录。
func (l *keyedStatementLog) take() []keyedStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	statements := l.statements
	l.statements = nil
	return statements
}

// keyedTexts 取出一批语句的文本。
func keyedTexts(statements []keyedStatement) []string {
	texts := make([]string, 0, len(statements))
	for _, statement := range statements {
		texts = append(texts, statement.text)
	}
	return texts
}

// isKeyedWrite 判断一条语句是不是方言的按键写入语句：文本以 INSERT 或 MERGE 起头。保存点命令、
// 先锁键的 SELECT 与核对语句都不在其中。
func isKeyedWrite(text string) bool {
	return strings.HasPrefix(text, "INSERT") || strings.HasPrefix(text, "MERGE")
}

// keyedWriteStatements 从一批语句里取出按键写入语句。
func keyedWriteStatements(statements []keyedStatement) []keyedStatement {
	var writes []keyedStatement
	for _, statement := range statements {
		if isKeyedWrite(statement.text) {
			writes = append(writes, statement)
		}
	}
	return writes
}

// keyedPlaceholder 匹配语句里的占位符：问号，或 PostgreSQL 系的 $n。
var keyedPlaceholder = regexp.MustCompile(`\$[0-9]+|\?`)

// errKeyedFault 是故障注入让按键写入语句失败时返回的错误。
var errKeyedFault = errors.New("按键写入语句被故障注入打断")

// failKeyedWritesFrom 让从第 from 条起的每一条按键写入语句在执行前以 errKeyedFault 失败，返回的函数撤销
// 注入，测试结束时也会撤销。回调挂在方言执行语句所走的 gorm:raw 之前，按语句文本认语句：保存点命令与
// 先锁键的语句经过同一个回调，不受影响。
func failKeyedWritesFrom(t *testing.T, handle *dbstore.Handle, from int) (stop func()) {
	t.Helper()
	var seen atomic.Int64
	const name = "keyed_test:fail_keyed_writes"
	if err := handle.Callback().Raw().Before("gorm:raw").Register(name, func(tx *gorm.DB) {
		if !isKeyedWrite(tx.Statement.SQL.String()) {
			return
		}
		if seen.Add(1) >= int64(from) {
			_ = tx.AddError(errKeyedFault)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := handle.Callback().Raw().Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// keyedDryRunTx 让不连库的 DryRun 会话被当成事务：按键写入据此沿用「调用方的事务」，不去开启事务。
type keyedDryRunTx struct{ gorm.ConnPool }

func (keyedDryRunTx) Commit() error   { return nil }
func (keyedDryRunTx) Rollback() error { return nil }

// openKeyedDryRun 不连库地打开 kind 的一个「事务」句柄，log 记下它生成的每条语句；语句只生成、不执行。
func openKeyedDryRun(t *testing.T, kind dialect.Kind, log *keyedStatementLog) *dbstore.Handle {
	t.Helper()
	db := openDryRun(t, kind)
	db.Statement.ConnPool = keyedDryRunTx{ConnPool: db.Statement.ConnPool}
	return dbstore.NewHandle(db.Session(&gorm.Session{DryRun: true, Logger: log}), kind)
}

// keyedStatementCase 是一条取语句文本的用例：name 对应 testdata/<库>/<name>.sql 的基线，run 是发出
// 这条语句的按键写入，pick 从这次调用发出的语句里取出要比对的那一条。
type keyedStatementCase struct {
	name string
	run  func(h *dbstore.Handle) error
	// pick 从这次调用发出的语句里取出要比对的那一条；这次调用没有发出它时 ok 为 false。
	pick func(statements []keyedStatement) (statement keyedStatement, ok bool)
}

// keyedSelectStatement 取出这次调用发出的第一条 SELECT 语句。DryRun 会话上核对语句取不到行，达梦的实现
// 因此整批重做，同一条核对语句会重复出现，取第一条。这次调用没有发出 SELECT 语句时 ok 为 false。
func keyedSelectStatement(statements []keyedStatement) (keyedStatement, bool) {
	for _, statement := range statements {
		if strings.HasPrefix(statement.text, "SELECT") {
			return statement, true
		}
	}
	return keyedStatement{}, false
}

// keyedStatementCases 的每条语句在 testdata/<库>/<用例>.sql 有基线：纯 Go 测试在 DryRun 会话上生成它，
// 真实库测试核对发往数据库的正是这一条。
var keyedStatementCases = []keyedStatementCase{
	// InsertIgnore 的核对语句：单列 key 用 IN 列表，只取 key 列；只有 MySQL 带 FOR UPDATE。
	{"insert_ignore_verify", func(h *dbstore.Handle) error {
		return h.InsertIgnore(&[]keyedRow{
			newKeyedRow("k3", "g3", "n3", "t3"), newKeyedRow("k1", "g1", "n1", "t1"), newKeyedRow("k2", "g2", "n2", "t2"),
		}, keyedKey)
	}, keyedSelectStatement},
	// InsertIgnore 的核对语句：复合 key 写成 (k1 = ? AND k2 = ?) OR …。
	{"insert_ignore_verify_composite", func(h *dbstore.Handle) error {
		return h.InsertIgnore(&[]keyedCompositeRow{
			{Group: "g2", Model: "m1", Text: "b"}, {Group: "g1", Model: "m2", Text: "a"},
		}, keyedCompositeKey)
	}, keyedSelectStatement},
	// Upsert 先按键锁住既有行的语句（达梦）。
	{"upsert_lock_keys", func(h *dbstore.Handle) error {
		return h.Upsert(&[]keyedRow{newKeyedRow("k2", "g2", "n2", "t2"), newKeyedRow("k1", "g1", "n1", "t1")}, keyedSpec)
	}, keyedSelectStatement},
}

// assertKeyedStatementBaseline 把一条语句的文本与 testdata/<库>/<name>.sql 的基线比对。基线不存在且设置了
// NOOKMUX_TEST_RECORD_BASELINE=1 时写入，只在确认过语句的有意变化之后才这样做。
func assertKeyedStatementBaseline(t *testing.T, kind dialect.Kind, name, statement string) {
	t.Helper()
	path := filepath.Join("testdata", string(kind), name+".sql")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) && os.Getenv("NOOKMUX_TEST_RECORD_BASELINE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("%s：建 testdata 目录失败: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(statement+"\n"), 0o644); err != nil {
			t.Fatalf("%s：写基线文件 %s 失败: %v", name, path, err)
		}
		t.Logf("已生成基线文件 %s", path)
		return
	}
	if err != nil {
		t.Fatalf("%s：读取基线 %s 失败: %v", name, path, err)
	}
	if string(raw) != statement+"\n" {
		t.Errorf("%s：%s 的语句文本与基线 %s 不一致，- 是基线、+ 是实际：\n%s", name, kind, path, diffLines(string(raw), statement+"\n"))
	}
}
