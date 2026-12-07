package dbmigrate

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"

	"github.com/NookMux/NookMux/internal/i18n"
)

// copyExactTestRow 覆盖拷贝保真涉及的各类列：默认值与零值不同的基本类型和指针、
// 默认值与零值相同的列、可空列、序列化列、按时间自动填充的列、软删列。
type copyExactTestRow struct {
	ID        int64  `gorm:"primaryKey"`
	Enable    bool   `gorm:"default:true"`
	Status    int    `gorm:"default:1"`
	Expired   int64  `gorm:"default:-1"`
	Limit     int    `gorm:"default:0"`
	Models    string `gorm:"default:''"`
	Priority  *int64 `gorm:"default:0"`
	AutoBan   *int   `gorm:"default:1"`
	Tag       *string
	Name      string
	Notes     []string `gorm:"serializer:json;type:text"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

func (copyExactTestRow) TableName() string { return "copy_exact_test_rows" }

// copyExactCompositeRow 是复合主键的模型，主键列含保留字。
type copyExactCompositeRow struct {
	Group     string `gorm:"column:group;primaryKey"`
	Model     string `gorm:"column:model;primaryKey"`
	ChannelID int    `gorm:"column:channel_id;primaryKey"`
	Enable    bool
	Priority  *int64 `gorm:"default:0"`
	Remark    string
}

func (copyExactCompositeRow) TableName() string { return "copy_exact_composite_rows" }

// copyExactUniqueRow 的 Code 带唯一索引且可空：源库里的 NULL 读入结构体后与空串无法区分。
type copyExactUniqueRow struct {
	ID   int64  `gorm:"primaryKey"`
	Code string `gorm:"size:16;uniqueIndex"`
	Name string
}

func (copyExactUniqueRow) TableName() string { return "copy_exact_unique_rows" }

// copyExactLargeBlob 是带 driver.Valuer 与 sql.Scanner 的字节串类型，零值写库即 NULL。
type copyExactLargeBlob []byte

func (b copyExactLargeBlob) Value() (driver.Value, error) {
	if b == nil {
		return nil, nil
	}
	return []byte(b), nil
}

func (b *copyExactLargeBlob) Scan(value any) error {
	switch v := value.(type) {
	case nil:
		*b = nil
		return nil
	case []byte:
		*b = copyExactLargeBlob(bytes.Clone(v))
		return nil
	case string:
		*b = copyExactLargeBlob(v)
		return nil
	}
	return fmt.Errorf("不支持的字节串取值类型 %T", value)
}

// copyExactBlobRow 有两个字节串列：Data 非空约束，类型自带 driver.Valuer；Thumb 可空，
// 类型是普通字节串。零值字节串写库即 NULL，源库里的空字节串与 NULL 读入结构体后同为
// 零值，靠 NULL 掩码位区分。
type copyExactBlobRow struct {
	ID    int64              `gorm:"primaryKey"`
	Data  copyExactLargeBlob `gorm:"not null"`
	Thumb []byte
}

func (copyExactBlobRow) TableName() string { return "copy_exact_blob_rows" }

// openCopyExactTestDB 打开两个互相独立的内存 SQLite 库并建好 M 的表，作为 src/dst。
func openCopyExactTestDB[M any](t *testing.T) (src *gorm.DB, dst *gorm.DB) {
	t.Helper()
	open := func(role string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s-%s?mode=memory&cache=shared", t.Name(), role)), &gorm.Config{
			Logger: gormlogger.Default.LogMode(gormlogger.Silent),
		})
		if err != nil {
			t.Fatalf("open sqlite %s: %v", role, err)
		}
		if err := db.AutoMigrate(new(M)); err != nil {
			t.Fatalf("migrate sqlite %s: %v", role, err)
		}
		return db
	}
	src, dst = open("src"), open("dst")
	t.Cleanup(func() {
		for _, db := range []*gorm.DB{src, dst} {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
	})
	return src, dst
}

// insertCopyExactRows 用 map 行写入数据：不给的列是 NULL（或库默认值），零值按原样写入。
func insertCopyExactRows[M any](t *testing.T, db *gorm.DB, rows ...map[string]any) {
	t.Helper()
	for _, row := range rows {
		if err := db.Model(new(M)).Create(&row).Error; err != nil {
			t.Fatalf("写入 %v 失败: %v", row, err)
		}
	}
}

// ascending 给出按这几个列名升序的排序项，每个列名一项。
func ascending(names ...string) []clause.OrderByColumn {
	items := make([]clause.OrderByColumn, 0, len(names))
	for _, name := range names {
		items = append(items, clause.OrderByColumn{Column: clause.Column{Name: name}})
	}
	return items
}

// readCopyExactRows 按 order 的排序项读出一张表的全部行（含软删行），取值是驱动返回的原始值。
func readCopyExactRows(t *testing.T, db *gorm.DB, table string, order []clause.OrderByColumn) []map[string]any {
	t.Helper()
	query := db.Table(table).Unscoped()
	for _, item := range order {
		query = query.Order(item)
	}
	var rows []map[string]any
	if err := query.Find(&rows).Error; err != nil {
		t.Fatalf("读出 %s 失败: %v", table, err)
	}
	return rows
}

// assertCopyExactEqual 逐行逐列比对源表与目标表的原始取值，两边都是 SQLite，驱动
// 返回的类型一致，NULL 与空串直接可比。
func assertCopyExactEqual(t *testing.T, table string, want, got []map[string]any) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("表 %s 源库 %d 行，目标库 %d 行", table, len(want), len(got))
	}
	mismatches := 0
	for i := range want {
		for column, wantValue := range want[i] {
			if gotValue, ok := got[i][column]; !ok || !reflect.DeepEqual(wantValue, gotValue) {
				mismatches++
				if mismatches <= 12 {
					t.Errorf("表 %s 第 %d 行列 %s：源库为 %s，目标库为 %s", table, i+1, column,
						showCopyValue(wantValue), showCopyValue(gotValue))
				}
			}
		}
	}
	if mismatches > 12 {
		t.Errorf("表 %s 共 %d 处取值不一致，上面只列出了前 12 处", table, mismatches)
	}
}

func showCopyValue(value any) string {
	switch x := value.(type) {
	case nil:
		return "NULL"
	case string:
		return fmt.Sprintf("%q", x)
	case []byte:
		return "0x" + hex.EncodeToString(x)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%T(%v)", value, value)
}

// TestCopyTableKeepsNullZeroAndDefaultValues 源表的 NULL、零值、默认值互不混淆：
// NULL 仍是 NULL，显式零值不被默认值替换，软删行照常拷贝。
func TestCopyTableKeepsNullZeroAndDefaultValues(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactTestRow](t)
	stamp := time.Date(2023, 1, 2, 3, 4, 5, 0, time.UTC)
	insertCopyExactRows[copyExactTestRow](t, src,
		// 可空列全部 NULL。
		map[string]any{"id": 1},
		// 显式零值：带默认值的列不能被换成默认值。
		map[string]any{"id": 2, "enable": false, "status": 0, "expired": 0, "limit": 0, "models": "", "name": ""},
		// 非零取值；auto_ban 是指向 0 的非空指针，不能被换成默认值 1。
		map[string]any{"id": 3, "enable": true, "status": 7, "expired": -5, "limit": 3, "models": "m", "priority": 9,
			"auto_ban": 0, "tag": "t", "name": "n", "notes": `["a","b"]`, "created_at": stamp, "updated_at": stamp,
			"deleted_at": stamp.Add(time.Hour)},
		// 指针列指向空串。
		map[string]any{"id": 4, "tag": ""},
	)
	want := readCopyExactRows(t, src, "copy_exact_test_rows", ascending("id"))

	copied, total, err := copyTable[copyExactTestRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{BatchSize: 2}, nil)
	if err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	if copied != 4 || total != 4 {
		t.Errorf("copied=%d total=%d, want 4 4", copied, total)
	}
	assertCopyExactEqual(t, "copy_exact_test_rows", want, readCopyExactRows(t, dst, "copy_exact_test_rows", ascending("id")))
}

// TestCopyTableSerializerColumnFollowsModelValues 序列化列按模型读出的值写入：源库里的
// NULL、空串、JSON 文本 null 读入模型后同为空切片，目标库里都是 NULL；其余 JSON 文本
// 原样写入。
func TestCopyTableSerializerColumnFollowsModelValues(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactTestRow](t)
	insertCopyExactRows[copyExactTestRow](t, src,
		map[string]any{"id": 1, "notes": nil},
		map[string]any{"id": 2, "notes": ""},
		map[string]any{"id": 3, "notes": "null"},
		map[string]any{"id": 4, "notes": "[]"},
		map[string]any{"id": 5, "notes": `["a","b"]`},
	)

	if _, _, err := copyTable[copyExactTestRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{}, nil); err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	want := []any{nil, nil, nil, "[]", `["a","b"]`}
	got := readCopyExactRows(t, dst, "copy_exact_test_rows", ascending("id"))
	for i, value := range want {
		if !reflect.DeepEqual(got[i]["notes"], value) {
			t.Errorf("第 %d 行列 notes：目标库为 %s，want %s", i+1, showCopyValue(got[i]["notes"]), showCopyValue(value))
		}
	}
}

// TestCopyTableCompositePrimaryKeyAcrossBatches 复合主键的表按主键各列翻页，行数超过
// 批大小时整表拷完，取值与源表一致。
func TestCopyTableCompositePrimaryKeyAcrossBatches(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactCompositeRow](t)
	insertCopyExactRows[copyExactCompositeRow](t, src,
		map[string]any{"group": "g", "model": "m", "channel_id": 1},
		map[string]any{"group": "g", "model": "m", "channel_id": 2, "enable": false, "priority": 0, "remark": ""},
		map[string]any{"group": "g", "model": "n", "channel_id": 1, "enable": true, "priority": 5, "remark": "r"},
		map[string]any{"group": "a", "model": "z", "channel_id": 9, "enable": true},
		// 与第 2 行主键前两列相同、第三列数值更大：翻页条件按数值比较。
		map[string]any{"group": "g", "model": "m", "channel_id": 10, "enable": true},
	)
	order := ascending("group", "model", "channel_id")
	want := readCopyExactRows(t, src, "copy_exact_composite_rows", order)

	copied, total, err := copyTable[copyExactCompositeRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{BatchSize: 2}, nil)
	if err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	if copied != 5 || total != 5 {
		t.Errorf("copied=%d total=%d, want 5 5", copied, total)
	}
	assertCopyExactEqual(t, "copy_exact_composite_rows", want, readCopyExactRows(t, dst, "copy_exact_composite_rows", order))
}

// TestCopyTableKeepsNullAndEmptyStringInUniqueColumn 源表唯一索引列里 NULL 与空串并存
// （唯一索引上互不冲突），拷贝后各自保持原值：NULL 仍是 NULL，空串仍是空串，同一批里
// 两者并存也不触发唯一索引冲突。
func TestCopyTableKeepsNullAndEmptyStringInUniqueColumn(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactUniqueRow](t)
	insertCopyExactRows[copyExactUniqueRow](t, src,
		map[string]any{"id": 1, "code": nil, "name": "null"},
		map[string]any{"id": 2, "code": "", "name": "empty"},
		map[string]any{"id": 3, "code": "c", "name": "c"},
		map[string]any{"id": 4, "name": "null-too"},
	)
	want := readCopyExactRows(t, src, "copy_exact_unique_rows", ascending("id"))

	copied, total, err := copyTable[copyExactUniqueRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{BatchSize: 2}, nil)
	if err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	if copied != 4 || total != 4 {
		t.Errorf("copied=%d total=%d, want 4 4", copied, total)
	}
	assertCopyExactEqual(t, "copy_exact_unique_rows", want, readCopyExactRows(t, dst, "copy_exact_unique_rows", ascending("id")))
}

// TestCopyTableKeepsEmptyBlobAndNull 源表字节串列里的空字节串与 NULL 拷贝后各保持原值：
// 空字节串仍是空字节串，NULL 仍是 NULL。
func TestCopyTableKeepsEmptyBlobAndNull(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactBlobRow](t)
	insertCopyExactRows[copyExactBlobRow](t, src,
		map[string]any{"id": 1, "data": []byte{}, "thumb": nil},
		map[string]any{"id": 2, "data": []byte{0, 1, 0}, "thumb": []byte{}},
		map[string]any{"id": 3, "data": []byte{0, 0}, "thumb": []byte{5}},
	)
	want := readCopyExactRows(t, src, "copy_exact_blob_rows", ascending("id"))

	if _, _, err := copyTable[copyExactBlobRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{BatchSize: 2}, nil); err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	assertCopyExactEqual(t, "copy_exact_blob_rows", want, readCopyExactRows(t, dst, "copy_exact_blob_rows", ascending("id")))
}

// TestCopyBatchWritesEmptyBlobReadAsZero 金仓驱动把源库里的空字节串也读成零值。掩码位
// 表明源列不是 NULL 时，零值按空字节串写入目标库，非空约束的列不会因此被写成 NULL；
// 掩码位表明源列是 NULL 时仍写 NULL。自带 driver.Valuer 的字节串类型与普通字节串
// 同样处理。
func TestCopyBatchWritesEmptyBlobReadAsZero(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactBlobRow](t)
	stmt := &gorm.Statement{DB: src}
	if err := stmt.Parse(new(copyExactBlobRow)); err != nil {
		t.Fatalf("解析模型失败: %v", err)
	}
	probe, err := newCopyProbe(stmt.Schema)
	if err != nil {
		t.Fatalf("newCopyProbe: %v", err)
	}
	bits := map[string]int64{}
	for _, probeField := range probe.fields {
		bits[probeField.field.DBName] = probeField.nullBit
	}
	wantBits := map[string]int64{"data": 1, "thumb": 2}
	if !reflect.DeepEqual(bits, wantBits) {
		t.Fatalf("字节串列的掩码位为 %v, want %v", bits, wantBits)
	}

	rows := []copyRow[copyExactBlobRow]{
		{Model: copyExactBlobRow{ID: 9, Data: nil, Thumb: nil}},
		{Model: copyExactBlobRow{ID: 10, Data: []byte{7}, Thumb: nil}, NullMask: bits["thumb"]},
	}
	if err := copyBatch(context.Background(), copyTestHandle(dst), stmt.Schema, probe, rows, 100); err != nil {
		t.Fatalf("copyBatch: %v", err)
	}
	got := readCopyExactRows(t, dst, "copy_exact_blob_rows", ascending("id"))
	if len(got) != 2 {
		t.Fatalf("目标库 %d 行, want 2", len(got))
	}
	if data, ok := got[0]["data"].([]byte); !ok || len(data) != 0 {
		t.Errorf("源库为空字节串的非空列应写成空字节串，实际为 %s", showCopyValue(got[0]["data"]))
	}
	if thumb, ok := got[0]["thumb"].([]byte); !ok || len(thumb) != 0 {
		t.Errorf("源库为空字节串的可空列应写成空字节串，实际为 %s", showCopyValue(got[0]["thumb"]))
	}
	if data := got[1]["data"]; !reflect.DeepEqual(data, []byte{7}) {
		t.Errorf("非空字节串应原样写入，实际为 %s", showCopyValue(data))
	}
	if thumb := got[1]["thumb"]; thumb != nil {
		t.Errorf("源库为 NULL 的可空列应写成 NULL，实际为 %s", showCopyValue(thumb))
	}
}

// TestCopyTableFailsWhenRowCountDiffers 拷贝完成后源库与目标库行数不一致时让迁移失败，
// 错误里带上表名与两边的行数（含软删行）。
func TestCopyTableFailsWhenRowCountDiffers(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactTestRow](t)
	deleted := time.Date(2023, 1, 2, 3, 4, 5, 0, time.UTC)
	insertCopyExactRows[copyExactTestRow](t, src,
		map[string]any{"id": 1},
		map[string]any{"id": 2, "deleted_at": deleted},
		map[string]any{"id": 3},
	)
	removed := false
	_, _, err := copyTable[copyExactTestRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{}, func(done, total int64) {
		// 拷贝结束后目标库少了一行软删行，模拟两边行数不一致。
		if !removed && done == total {
			removed = true
			if err := dst.Exec("DELETE FROM ? WHERE ? = 2", clause.Table{Name: "copy_exact_test_rows"}, clause.Column{Name: "id"}).Error; err != nil {
				t.Fatalf("删除目标库的行失败: %v", err)
			}
		}
	})
	if err == nil {
		t.Fatal("行数不一致时 copyTable 应报错")
	}
	var mismatch *i18n.Error
	if !errors.As(err, &mismatch) || mismatch.Key != i18n.MsgDBMigrateRowCountMismatch {
		t.Fatalf("应报行数不一致的错误，得到 %v", err)
	}
	for name, want := range map[string]any{"Table": "copy_exact_test_rows", "Source": int64(3), "Target": int64(2)} {
		if got := mismatch.Params[name]; got != want {
			t.Errorf("错误参数 %s = %#v, want %#v", name, got, want)
		}
	}
	if err := i18n.Init(); err != nil {
		t.Fatalf("i18n.Init 失败: %v", err)
	}
	for lang, label := range map[string]string{i18n.LangZh: "中文", i18n.LangEn: "英文"} {
		message := mismatch.TranslateLocalized(lang)
		if !containsAll(message, "copy_exact_test_rows", "3", "2") {
			t.Errorf("%s错误信息应列出表名与两边行数: %q", label, message)
		}
	}
}

func containsAll(s string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

// TestCopyTableClearDstOnEmptySource 清空后重拷的路径要求两边行数相等：源表为空时
// 目标表也被清空。
func TestCopyTableClearDstOnEmptySource(t *testing.T) {
	src, dst := openCopyExactTestDB[copyExactTestRow](t)
	insertCopyExactRows[copyExactTestRow](t, dst, map[string]any{"id": 90}, map[string]any{"id": 91})

	copied, total, err := copyTable[copyExactTestRow](context.Background(), copyTestHandle(src), copyTestHandle(dst), copyTableOptions{ClearDst: true}, nil)
	if err != nil {
		t.Fatalf("copyTable: %v", err)
	}
	if copied != 0 || total != 0 {
		t.Errorf("copied=%d total=%d, want 0 0", copied, total)
	}
	assertCopyExactEqual(t, "copy_exact_test_rows", nil, readCopyExactRows(t, dst, "copy_exact_test_rows", ascending("id")))
}

// TestCopyInsertChunk 一条 INSERT 的行数同时受批大小、目标库方言的单条插入行数上限与绑定参数个数上限约束：
// 金仓与 SQLite 单条语句的绑定参数分别不能超过约 3.2 万个。
func TestCopyInsertChunk(t *testing.T) {
	cases := []struct {
		name                string
		batch, max, columns int
		want                int
	}{
		{"按批大小", 500, 500, 10, 500},
		{"按目标库的行数上限", 2000, 500, 10, 500},
		{"按参数个数上限", 2000, 2000, 25, 1280},
		{"按参数个数上限，除不尽", 2000, 2000, 29, 1103},
		{"批大小与参数个数上限相同", 1280, 2000, 25, 1280},
		{"批大小最小", 7, 500, 40, 7},
		{"金仓的行数上限", 2000, 50, 25, 50},
		{"金仓的行数上限与批大小相同", 50, 50, 25, 50},
		{"没有列信息时只看行数上限", 2000, 50, 0, 50},
	}
	for _, tc := range cases {
		if got := copyInsertChunk(tc.batch, tc.max, tc.columns); got != tc.want {
			t.Errorf("%s: copyInsertChunk(batch=%d, max=%d, columns=%d) = %d, want %d", tc.name, tc.batch, tc.max, tc.columns, got, tc.want)
		}
	}
}

// TestCopyModelsUniqueColumnsCarryExactValues 拷贝步骤先做结构体 Create、再写回被改写的
// 列，写回之前目标表里的行带着 GORM 换上的默认值或当前时间。唯一索引覆盖的列若被
// 这样改写，同一批里两行会在唯一索引上冲突，写回无从执行。这里守住前提：主库与
// 日志表里带唯一索引的非主键列既没有默认值，也不按时间自动填充。新增这样的列时
// 需要先扩展拷贝步骤。
func TestCopyModelsUniqueColumnsCarryExactValues(t *testing.T) {
	db := openCopySchemaTestDB(t)
	checked := 0
	for _, model := range mainDBModels() {
		sch := parseCopySchema(t, db, model)
		unique := make(map[string]bool)
		for _, index := range sch.ParseIndexes() {
			if index.Class == "UNIQUE" {
				for _, option := range index.Fields {
					unique[option.Field.DBName] = true
				}
			}
		}
		for _, field := range sch.Fields {
			if field.Unique {
				unique[field.DBName] = true
			}
		}
		var columns []string
		for column := range unique {
			columns = append(columns, column)
		}
		sort.Strings(columns)
		for _, column := range columns {
			field := sch.FieldsByDBName[column]
			if field.PrimaryKey {
				continue
			}
			checked++
			if field.HasDefaultValue || field.AutoCreateTime > 0 || field.AutoUpdateTime > 0 {
				t.Errorf("表 %s 的唯一索引列 %s 带默认值或按时间自动填充（%s），结构体 Create 会改写它的零值",
					sch.Table, column, field.Tag.Get("gorm"))
			}
		}
	}
	if checked == 0 {
		t.Fatal("主库与日志表里应有带唯一索引的非主键列")
	}
}
