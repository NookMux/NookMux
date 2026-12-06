package dbstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// exactTestRow 覆盖 CreateExact 处理的各类列：默认值与零值不同的基本类型和指针、
// 默认值与零值相同的列、没有默认值的可空列、按时间自动填充的列。
type exactTestRow struct {
	Id        int64  `gorm:"primaryKey"`
	Enable    bool   `gorm:"default:true"`
	Status    int    `gorm:"default:1"`
	Limit     int    `gorm:"default:0"`
	Note      string `gorm:"default:''"`
	Expired   int64  `gorm:"default:-1"`
	Priority  *int64 `gorm:"default:0"`
	AutoBan   *int   `gorm:"default:1"`
	Remark    *string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (exactTestRow) TableName() string { return "exact_test_rows" }

// exactCompositeRow 是复合主键的模型。
type exactCompositeRow struct {
	Group     string `gorm:"primaryKey"`
	Model     string `gorm:"primaryKey"`
	ChannelID int    `gorm:"primaryKey"`
	Priority  *int64 `gorm:"default:0"`
	Weight    uint   `gorm:"default:0"`
	Enabled   bool
}

func (exactCompositeRow) TableName() string { return "exact_composite_rows" }

// exactNoPKRow 是没有主键的模型。
type exactNoPKRow struct {
	Enable bool `gorm:"default:true"`
	Name   string
}

func (exactNoPKRow) TableName() string { return "exact_no_pk_rows" }

// exactTestCreated / exactTestUpdated 是测试里给定的非零时间。
var (
	exactTestCreated = time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	exactTestUpdated = time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
)

// exactTestFilled 返回一行各列都非零的取值。
func exactTestFilled() exactTestRow {
	priority, autoBan, remark := int64(4), 5, "r"
	return exactTestRow{
		Enable: true, Status: 3, Limit: 1, Note: "n", Expired: -2, Priority: &priority, AutoBan: &autoBan, Remark: &remark,
		Title: "t", CreatedAt: exactTestCreated, UpdatedAt: exactTestUpdated,
	}
}

// exactSQLRecorder 记录执行过的 SQL。
type exactSQLRecorder struct {
	gormlogger.Interface
	mu         sync.Mutex
	statements []string
}

func (r *exactSQLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	r.mu.Lock()
	r.statements = append(r.statements, sql)
	r.mu.Unlock()
}

func (r *exactSQLRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	statements := r.statements
	r.statements = nil
	return statements
}

// openExactTestDB 打开一个内存 SQLite 库并建表，记录之后执行的 SQL。
func openExactTestDB(t *testing.T, models ...any) (*Handle, *exactSQLRecorder) {
	t.Helper()
	recorder := &exactSQLRecorder{Interface: gormlogger.Discard}
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: recorder,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	handle := NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接失败: %v", err)
		}
	})
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	recorder.take()
	return handle, recorder
}

// exactCell 把驱动返回的取值写成便于比较的形式：NULL、十进制数（SQLite 的布尔列
// 读出来是 0 / 1）、RFC3339 时间、字符串原文。
func exactCell(value any) string {
	switch x := value.(type) {
	case nil:
		return "NULL"
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case []byte:
		return string(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case string:
		return x
	}
	return fmt.Sprintf("%T(%v)", value, value)
}

// ascending 给出按这几个列名升序的排序项，每个列名一项。
func ascending(names ...string) []clause.OrderByColumn {
	items := make([]clause.OrderByColumn, 0, len(names))
	for _, name := range names {
		items = append(items, clause.OrderByColumn{Column: clause.Column{Name: name}})
	}
	return items
}

// assertExactRows 按给定的顺序断言表里的行。want 的每个元素是一行「列名 → 取值」，
// 取值同样经 exactCell 整理；没有列出的列不断言。
func assertExactRows(t *testing.T, db *Handle, table string, order []clause.OrderByColumn, want []map[string]any) {
	t.Helper()
	var rows []map[string]any
	query := db.Table(table)
	for _, item := range order {
		query = query.Order(item)
	}
	if err := query.Find(&rows).Error; err != nil {
		t.Fatalf("读出表 %s 失败: %v", table, err)
	}
	if len(rows) != len(want) {
		t.Fatalf("表 %s 有 %d 行, want %d 行: %v", table, len(rows), len(want), rows)
	}
	for i, expected := range want {
		for column, value := range expected {
			if got, want := exactCell(rows[i][column]), exactCell(value); got != want {
				t.Errorf("表 %s 第 %d 行列 %s = %s, want %s", table, i+1, column, got, want)
			}
		}
	}
}

// exactZero 是 exactTestRow 各列按零值写入后的样子：带默认值的列仍是零值，nil 指针
// 是 NULL，时间是零值。
var exactZero = map[string]any{
	"enable": "0", "status": 0, "limit": 0, "note": "", "expired": 0,
	"priority": nil, "auto_ban": nil, "remark": nil,
	"created_at": time.Time{}, "updated_at": time.Time{},
}

// merged 合并两个「列 → 取值」，后者优先。
func merged(base, overlay map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(overlay))
	for _, m := range []map[string]any{base, overlay} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func statementsStartingWith(statements []string, prefix string) []string {
	var matched []string
	for _, statement := range statements {
		if strings.HasPrefix(statement, prefix) {
			matched = append(matched, statement)
		}
	}
	return matched
}

func TestCreateExactStructKeepsZeroValues(t *testing.T) {
	db, _ := openExactTestDB(t, &exactTestRow{})

	row := &exactTestRow{Title: "t"}
	if err := db.CreateExact(row); err != nil {
		t.Fatalf("CreateExact: %v", err)
	}

	assertExactRows(t, db, row.TableName(), ascending("id"), []map[string]any{
		merged(exactZero, map[string]any{"id": 1, "title": "t"}),
	})
	// 内存里的字段与调用方给的一致，主键已回填。
	if row.Id != 1 || row.Enable || row.Status != 0 || row.Expired != 0 || row.Priority != nil || row.AutoBan != nil ||
		!row.CreatedAt.IsZero() || !row.UpdatedAt.IsZero() {
		t.Errorf("内存里的行被改写: %+v", *row)
	}
}

func TestCreateExactStructKeepsGivenValues(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactTestRow{})

	row := exactTestFilled()
	if err := db.CreateExact(&row); err != nil {
		t.Fatalf("CreateExact: %v", err)
	}

	statements := recorder.take()
	if inserts := statementsStartingWith(statements, "INSERT"); len(inserts) != 1 {
		t.Errorf("应有 1 条 INSERT，得到 %d 条: %v", len(inserts), inserts)
	}
	if updates := statementsStartingWith(statements, "UPDATE"); len(updates) != 0 {
		t.Errorf("没有字段被改写时不发 UPDATE，得到 %d 条: %v", len(updates), updates)
	}
	assertExactRows(t, db, row.TableName(), ascending("id"), []map[string]any{{
		"id": 1, "enable": "1", "status": 3, "limit": 1, "note": "n", "expired": -2,
		"priority": 4, "auto_ban": 5, "remark": "r", "title": "t",
		"created_at": exactTestCreated, "updated_at": exactTestUpdated,
	}})
}

func TestCreateExactSliceKeepsZeroValuesAndGroupsWrites(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactTestRow{})

	rows := []exactTestRow{{Title: "a"}, exactTestFilled(), {Title: "c"}}
	if err := db.Session(&gorm.Session{CreateBatchSize: 2}).CreateExact(&rows); err != nil {
		t.Fatalf("CreateExact: %v", err)
	}

	if rows[0].Id != 1 || rows[1].Id != 2 || rows[2].Id != 3 {
		t.Fatalf("主键回填 = %d, %d, %d, want 1, 2, 3", rows[0].Id, rows[1].Id, rows[2].Id)
	}
	for _, i := range []int{0, 2} {
		if rows[i].Enable || rows[i].Status != 0 || rows[i].Expired != 0 || rows[i].Priority != nil || rows[i].AutoBan != nil ||
			!rows[i].CreatedAt.IsZero() || !rows[i].UpdatedAt.IsZero() {
			t.Errorf("第 %d 行的内存字段被改写: %+v", i+1, rows[i])
		}
	}

	// 第 1、3 行被改写的「列 + 取值」共 7 组（limit、note 的默认值与零值相同），
	// 每组一条 UPDATE，同时定位这两行。
	statements := recorder.take()
	if inserts := statementsStartingWith(statements, "INSERT"); len(inserts) != 2 {
		t.Errorf("批大小 2 时 3 行应有 2 条 INSERT，得到 %d 条", len(inserts))
	}
	updates := statementsStartingWith(statements, "UPDATE")
	if len(updates) != 7 {
		t.Errorf("应有 7 条 UPDATE，得到 %d 条:\n%s", len(updates), strings.Join(updates, "\n"))
	}
	for _, update := range updates {
		if !strings.HasSuffix(update, "WHERE `id` IN (1,3)") {
			t.Errorf("每条 UPDATE 应同时定位第 1、3 行: %s", update)
		}
	}

	assertExactRows(t, db, rows[0].TableName(), ascending("id"), []map[string]any{
		merged(exactZero, map[string]any{"id": 1, "title": "a"}),
		{
			"id": 2, "enable": "1", "status": 3, "limit": 1, "note": "n", "expired": -2,
			"priority": 4, "auto_ban": 5, "remark": "r", "title": "t",
			"created_at": exactTestCreated, "updated_at": exactTestUpdated,
		},
		merged(exactZero, map[string]any{"id": 3, "title": "c"}),
	})
}

func TestCreateExactPointerSlice(t *testing.T) {
	db, _ := openExactTestDB(t, &exactTestRow{})

	rows := []*exactTestRow{{Title: "a"}, {Title: "b"}}
	if err := db.CreateExact(&rows); err != nil {
		t.Fatalf("CreateExact: %v", err)
	}
	assertExactRows(t, db, "exact_test_rows", ascending("id"), []map[string]any{
		{"id": 1, "enable": "0", "status": 0, "title": "a"},
		{"id": 2, "enable": "0", "status": 0, "title": "b"},
	})
	if rows[0].Status != 0 || rows[0].Enable || rows[1].Status != 0 || rows[1].Enable {
		t.Errorf("内存里的行被改写: %+v / %+v", *rows[0], *rows[1])
	}

	withNil := []*exactTestRow{{Title: "a"}, nil}
	if err := db.CreateExact(&withNil); err == nil || !strings.Contains(err.Error(), "空指针") {
		t.Errorf("切片含空指针应报错，得到 %v", err)
	}
	assertExactRows(t, db, "exact_test_rows", nil, []map[string]any{{"id": 1}, {"id": 2}})
}

// TestCreateExactNullsOverrideStructValues 调用方标成 NULL 的列一律写 NULL：字段是
// 会被改写的零值时不写零值，字段不是零值时也覆盖，内存字段保持调用方给的值。
func TestCreateExactNullsOverrideStructValues(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactTestRow{})

	// 三行只有标成 NULL 的列需要写回；第 3 行的 status 是会被默认值改写的零值。
	rows := []exactTestRow{exactTestFilled(), exactTestFilled(), exactTestFilled()}
	rows[0].Title = "keep"
	rows[1].Title = "to-null"
	rows[2].Status, rows[2].Note = 0, "note"
	if err := db.CreateExactWithNulls(&rows, []NullColumns{
		nil,
		{"title": {}, "status": {}},
		{"status": {}, "note": {}},
	}); err != nil {
		t.Fatalf("CreateExactWithNulls: %v", err)
	}

	assertExactRows(t, db, rows[0].TableName(), ascending("id"), []map[string]any{
		{"id": 1, "title": "keep", "status": 3},
		{"id": 2, "title": nil, "status": nil},
		{"id": 3, "status": nil, "note": nil, "enable": "1"},
	})
	if rows[1].Status != 3 || rows[2].Status != 0 || rows[2].Note != "note" {
		t.Errorf("内存字段 = %+v / %+v", rows[1], rows[2])
	}
	// status=NULL 覆盖第 2、3 行，由一条 UPDATE 写回；title、note 各一条。
	wantUpdates := []string{
		"UPDATE `exact_test_rows` SET `status` = NULL WHERE `id` IN (2,3)",
		"UPDATE `exact_test_rows` SET `title` = NULL WHERE `id` = 2",
		"UPDATE `exact_test_rows` SET `note` = NULL WHERE `id` = 3",
	}
	if updates := statementsStartingWith(recorder.take(), "UPDATE"); !reflect.DeepEqual(updates, wantUpdates) {
		t.Errorf("UPDATE 语句 = %q, want %q", updates, wantUpdates)
	}
}

func TestCreateExactCompositePrimaryKey(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactCompositeRow{})

	zero := int64(0)
	rows := []exactCompositeRow{
		{Group: "g", Model: "m", ChannelID: 1},
		{Group: "g", Model: "m", ChannelID: 2, Priority: &zero, Enabled: true},
		{Group: "g", Model: "n", ChannelID: 1},
	}
	if err := db.CreateExactWithNulls(&rows, []NullColumns{{"enabled": {}}, nil, {}}); err != nil {
		t.Fatalf("CreateExactWithNulls: %v", err)
	}

	// weight 的默认值与零值相同，没有被改写，仍是 0。
	order := ascending("group", "model", "channel_id")
	assertExactRows(t, db, rows[0].TableName(), order, []map[string]any{
		{"channel_id": 1, "model": "m", "priority": nil, "enabled": nil, "weight": "0"},
		{"channel_id": 2, "model": "m", "priority": "0", "enabled": "1", "weight": "0"},
		{"channel_id": 1, "model": "n", "priority": nil, "enabled": "0", "weight": "0"},
	})
	if rows[0].Priority != nil || rows[2].Priority != nil || rows[1].Priority == nil || *rows[1].Priority != 0 {
		t.Errorf("内存字段 = %+v / %+v / %+v", rows[0], rows[1], rows[2])
	}
	updates := statementsStartingWith(recorder.take(), "UPDATE")
	if len(updates) != 2 {
		t.Fatalf("应有 2 条 UPDATE，得到 %d 条:\n%s", len(updates), strings.Join(updates, "\n"))
	}
	for _, update := range updates {
		upper := strings.ToUpper(update)
		switch {
		case strings.Contains(update, "SET `priority`"):
			// priority=NULL 覆盖第 1、3 行：一条 UPDATE，用 OR 连接两行的等值条件。
			if strings.Contains(upper, " IN ") || !strings.Contains(upper, " OR ") {
				t.Errorf("两行的写回应按各行等值条件的 OR 定位: %s", update)
			}
		case strings.Contains(update, "SET `enabled`"):
			// enabled=NULL 只覆盖第 1 行。
			if strings.Contains(upper, " IN ") || strings.Contains(upper, " OR ") || !strings.Contains(update, "`channel_id` = 1") {
				t.Errorf("一行的写回应只有该行的等值条件: %s", update)
			}
		default:
			t.Errorf("多余的 UPDATE: %s", update)
		}
	}
}

func TestCreateExactWriteBackFailureRollsBackInsert(t *testing.T) {
	db, _ := openExactTestDB(t, &exactTestRow{})
	if err := db.Exec("ALTER TABLE ? ADD CONSTRAINT ? CHECK (? <> 0)", clause.Table{Name: "exact_test_rows"}, clause.Column{Name: "exact_test_status_nonzero"}, clause.Column{Name: "status"}).Error; err != nil {
		t.Fatalf("加 CHECK 约束失败: %v", err)
	}

	row := &exactTestRow{Title: "t"}
	err := db.CreateExact(row)
	if err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("写回被 CHECK 约束拒绝时应报错，得到 %v", err)
	}
	assertExactRows(t, db, row.TableName(), nil, nil)
	if row.Enable || row.Status != 0 {
		t.Errorf("失败后内存字段也应恢复成调用方给的值: %+v", *row)
	}
}

func TestCreateExactUsesCallerTransaction(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactTestRow{})

	err := db.Transaction(func(tx *Handle) error {
		if err := tx.CreateExact(&exactTestRow{Title: "t"}); err != nil {
			return err
		}
		return errors.New("调用方回滚")
	})
	if err == nil || err.Error() != "调用方回滚" {
		t.Fatalf("应返回调用方的错误，得到 %v", err)
	}
	assertExactRows(t, db, "exact_test_rows", nil, nil)
	for _, statement := range recorder.take() {
		if strings.Contains(strings.ToUpper(statement), "SAVEPOINT") {
			t.Errorf("应沿用调用方的事务，不应出现保存点: %s", statement)
		}
	}
}

func TestCreateExactRejectsInvalidInput(t *testing.T) {
	db, _ := openExactTestDB(t, &exactTestRow{}, &exactNoPKRow{})

	cases := map[string]struct {
		db    *Handle
		value any
		nulls []NullColumns
		want  string
	}{
		"db 为空":          {value: &exactTestRow{}},
		"值不是指针":          {db: db, value: exactTestRow{}, want: "非空指针"},
		"空指针":            {db: db, value: (*exactTestRow)(nil), want: "非空指针"},
		"不是结构体":          {db: db, value: &[]int{1}, want: "解析模型失败"},
		"模型没有主键":         {db: db, value: &exactNoPKRow{}, want: "没有主键"},
		"NULL 列行数与切片不对应": {db: db, value: &[]exactTestRow{{}, {}}, nulls: []NullColumns{nil}, want: "不对应"},
		"NULL 列不存在":      {db: db, value: &exactTestRow{}, nulls: []NullColumns{{"nope": {}}}, want: "不是模型"},
		"NULL 列不能是主键":    {db: db, value: &exactTestRow{}, nulls: []NullColumns{{"id": {}}}, want: "主键列"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.db.CreateExactWithNulls(tc.value, tc.nulls)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报含 %q 的错误，得到 %v", tc.want, err)
			}
		})
	}
	assertExactRows(t, db, "exact_test_rows", nil, nil)
}

func TestCreateExactWriteBackChunksByPrimaryKeys(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactTestRow{})

	const count = exactUpdateChunkRows + 1
	batch := make([]exactTestRow, count)
	if err := db.CreateExact(&batch); err != nil {
		t.Fatalf("CreateExact: %v", err)
	}
	// 7 组写回各按 exactUpdateChunkRows 行分块，得到 2 条 UPDATE。
	updates := statementsStartingWith(recorder.take(), "UPDATE")
	if len(updates) != 7*2 {
		t.Errorf("%d 行的写回应为 7 组各 2 条 UPDATE，得到 %d 条", count, len(updates))
	}
	var stored int64
	if err := db.Table("exact_test_rows").Count(&stored).Error; err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if stored != count || batch[count-1].Id != count {
		t.Errorf("表里应有 %d 行、末行主键为 %d，得到 %d 行、主键 %d", count, count, stored, batch[count-1].Id)
	}
}

// exactUniqueRow 的 Key 带唯一索引且可空：源库里的 NULL 读入结构体后与空串无法区分，
// 由 nulls 告知。
type exactUniqueRow struct {
	Id   int64  `gorm:"primaryKey"`
	Key  string `gorm:"size:16;uniqueIndex"`
	Name string
}

func (exactUniqueRow) TableName() string { return "exact_unique_rows" }

// exactUniqueDefaultRow 的唯一索引列带默认值。
type exactUniqueDefaultRow struct {
	Id   int64  `gorm:"primaryKey"`
	Code string `gorm:"size:8;uniqueIndex;default:''"`
}

func (exactUniqueDefaultRow) TableName() string { return "exact_unique_default_rows" }

// TestCreateExactNullInUniqueColumnIsOmittedFromInsert 唯一索引列取值为 NULL 的行不带该列
// 写入，插入后写回 NULL：与同批里该列取值为空串的行在唯一索引上不冲突；其余行照常
// 带着该列写入，不发 UPDATE。
func TestCreateExactNullInUniqueColumnIsOmittedFromInsert(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactUniqueRow{})

	rows := []exactUniqueRow{
		{Id: 1, Key: "", Name: "null"},
		{Id: 2, Key: "", Name: "empty"},
		{Id: 3, Key: "k", Name: "k"},
		{Id: 4, Name: "null-too"},
	}
	if err := db.CreateExactWithNulls(&rows, []NullColumns{{"key": {}}, nil, nil, {"key": {}}}); err != nil {
		t.Fatalf("CreateExactWithNulls: %v", err)
	}

	// 第 2、3 行先写入，带着 key 列；第 1、4 行另一条 INSERT 写入，不带 key 列。
	statements := recorder.take()
	inserts := statementsStartingWith(statements, "INSERT")
	if len(inserts) != 2 {
		t.Fatalf("应有 2 条 INSERT，得到 %d 条: %q", len(inserts), inserts)
	}
	if !strings.Contains(inserts[0], "(`key`,") || strings.Contains(inserts[1], "`key`") {
		t.Errorf("INSERT 语句 = %q", inserts)
	}
	updates := statementsStartingWith(statements, "UPDATE")
	if want := []string{"UPDATE `exact_unique_rows` SET `key` = NULL WHERE `id` IN (1,4)"}; !reflect.DeepEqual(updates, want) {
		t.Errorf("UPDATE 语句 = %q, want %q", updates, want)
	}

	assertExactRows(t, db, rows[0].TableName(), ascending("id"), []map[string]any{
		{"id": 1, "key": nil, "name": "null"},
		{"id": 2, "key": "", "name": "empty"},
		{"id": 3, "key": "k", "name": "k"},
		{"id": 4, "key": nil, "name": "null-too"},
	})
	wantKeys := []string{"", "", "k", ""}
	for i, row := range rows {
		if row.Key != wantKeys[i] {
			t.Errorf("第 %d 行的内存字段 key = %q, want %q", i+1, row.Key, wantKeys[i])
		}
	}
}

// TestCreateExactNullInUniqueColumnPointerSlice 指针切片同样分组：回填的主键写回调用方
// 的各个模型。
func TestCreateExactNullInUniqueColumnPointerSlice(t *testing.T) {
	db, _ := openExactTestDB(t, &exactUniqueRow{})

	rows := []*exactUniqueRow{{Name: "a"}, {Key: "k", Name: "b"}, {Name: "c"}}
	if err := db.CreateExactWithNulls(&rows, []NullColumns{{"key": {}}, nil, {"key": {}}}); err != nil {
		t.Fatalf("CreateExactWithNulls: %v", err)
	}

	// 各组依次插入：第 2 行先写入得主键 1，第 1、3 行随后得 2、3。
	if rows[0].Id != 2 || rows[1].Id != 1 || rows[2].Id != 3 {
		t.Errorf("主键回填 = %d, %d, %d, want 2, 1, 3", rows[0].Id, rows[1].Id, rows[2].Id)
	}
	assertExactRows(t, db, "exact_unique_rows", ascending("id"), []map[string]any{
		{"id": 1, "key": "k", "name": "b"},
		{"id": 2, "key": nil, "name": "a"},
		{"id": 3, "key": nil, "name": "c"},
	})
}

// TestCreateExactNullInUniqueColumnWithDefaultIsRejected 唯一索引列带默认值时，省掉该列写入
// 得到的是默认值而不是 NULL，按原值插入无从谈起：显式报错，不写任何数据。
func TestCreateExactNullInUniqueColumnWithDefaultIsRejected(t *testing.T) {
	db, recorder := openExactTestDB(t, &exactUniqueDefaultRow{})

	rows := []exactUniqueDefaultRow{{Code: ""}, {Code: "c"}}
	err := db.CreateExactWithNulls(&rows, []NullColumns{{"code": {}}, nil})
	if err == nil || !strings.Contains(err.Error(), "唯一索引列 code 取值为 NULL 且带默认值") {
		t.Fatalf("应报唯一索引列带默认值的错误，得到 %v", err)
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Errorf("不应执行任何语句，得到 %q", statements)
	}
	assertExactRows(t, db, "exact_unique_default_rows", nil, nil)
}
