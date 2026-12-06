package dbstore_test

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// openLiveHandle 让本测试面对当前种类的空库：打开它的句柄并建出 models 的表，测试结束时关闭。
// DSN 取 NOOKMUX_TEST_DSN 的原始形态，各库的归一由 dbstore.Open 负责。
func openLiveHandle(t *testing.T, models ...any) *dbstore.Handle {
	t.Helper()
	target := storetest.Boot(t)
	handle, err := dbstore.Open(target.Kind, target.DSN)
	if err != nil {
		t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 %s 库连接失败: %v", target.Kind, err)
		}
	})
	if len(models) > 0 {
		if err := handle.AutoMigrate(models...); err != nil {
			t.Fatalf("在 %s 库上建测试表失败: %v", target.Kind, err)
		}
	}
	return handle
}

// clearHandleRows 清空句柄测试的表，连软删的行一起。
func clearHandleRows(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	if err := handle.Unscoped().Where("1 = 1").Delete(&handleRow{}).Error; err != nil {
		t.Fatalf("清空句柄测试的表失败: %v", err)
	}
}

// insertHandleRows 以 map 行给句柄测试的表写入 rows。不用结构体 Create：GORM 会把结构体里带
// 默认值的零值换成默认值，写进去的数据会失真。
func insertHandleRows(t *testing.T, handle *dbstore.Handle, rows ...map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(&handleRow{}).Create(row).Error; err != nil {
			t.Fatalf("写入第 %d 行失败: %v", i+1, err)
		}
	}
}

// pluckColumn 按查询取出 column 这一列的文本值，按它的升序。
func pluckColumn(t *testing.T, query *dbstore.Handle, column string) []string {
	t.Helper()
	var values []string
	if err := query.Order(clause.OrderByColumn{Column: clause.Column{Name: column}}).Pluck(column, &values).Error; err != nil {
		t.Fatalf("读取 %s 列失败: %v", column, err)
	}
	return values
}

// handleNames 把读出的行写成 name 列的取值，空值写成 <NULL>。
func handleNames(rows []handleRow) []string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Name == nil {
			names = append(names, "<NULL>")
			continue
		}
		names = append(names, *row.Name)
	}
	return names
}

// handleGrouped 是分组统计扫入的行：保留字列 group 与聚合值。
type handleGrouped struct {
	Group string
	Total int64
}

// handleBucket 是时间分桶扫入的行：桶起点与聚合值都是整数。
type handleBucket struct {
	BucketStart int64
	Total       int64
}

// currentKind 返回本进程连接的数据库种类。
func currentKind(t *testing.T) dialect.Kind {
	t.Helper()
	return storetest.Current(t).Kind
}

// characterized 返回各库现状表里当前库的取值；没有登记的种类直接判测试失败。
func characterized(t *testing.T, table map[dialect.Kind]bool, what string) bool {
	t.Helper()
	got, ok := table[currentKind(t)]
	if !ok {
		t.Fatalf("没有登记「%s」在 %s 上的现状", what, currentKind(t))
	}
	return got
}

// TestLiveHandleReservedWordColumns 保留字列 key / group / model 在 Where（等值与 IN）、Select、Group、
// Order 里经 clause.Column 引用，各库都按自己的规则引用并返回正确结果。
func TestLiveHandleReservedWordColumns(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle,
		map[string]any{"key": "k1", "group": "g1", "model": "m1", "at": 10},
		map[string]any{"key": "k2", "group": "g1", "model": "m2", "at": 20},
		map[string]any{"key": "k3", "group": "g2", "model": "m1", "at": 30},
	)
	key := clause.Column{Name: "key"}
	group := clause.Column{Name: "group"}
	model := clause.Column{Name: "model"}

	t.Run("Where 里的等值与 IN", func(t *testing.T) {
		if got := pluckColumn(t, handle.Model(&handleRow{}).Where(clause.Eq{Column: group, Value: "g1"}), "key"); !slices.Equal(got, []string{"k1", "k2"}) {
			t.Errorf("group = g1 的行 = %v, want [k1 k2]", got)
		}
		if got := pluckColumn(t, handle.Model(&handleRow{}).Where(clause.IN{Column: model, Values: []any{"m1", "m3"}}), "key"); !slices.Equal(got, []string{"k1", "k3"}) {
			t.Errorf("model IN (m1, m3) 的行 = %v, want [k1 k3]", got)
		}
	})

	t.Run("Select 与 Order", func(t *testing.T) {
		type picked struct {
			Key   string
			Model string
		}
		var got []picked
		if err := handle.Model(&handleRow{}).Select("?, ?", key, model).
			Order(clause.OrderByColumn{Column: key, Desc: true}).Scan(&got).Error; err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if want := []picked{{"k3", "m1"}, {"k2", "m2"}, {"k1", "m1"}}; !slices.Equal(got, want) {
			t.Errorf("Select 与 Order 的结果 = %v, want %v", got, want)
		}
	})

	t.Run("Group", func(t *testing.T) {
		var got []handleGrouped
		if err := handle.Model(&handleRow{}).Select("?, COUNT(*) AS ?", group, clause.Column{Name: "total"}).
			Group(group).Order(clause.OrderByColumn{Column: group}).Scan(&got).Error; err != nil {
			t.Fatalf("分组查询失败: %v", err)
		}
		if want := []handleGrouped{{"g1", 2}, {"g2", 1}}; !slices.Equal(got, want) {
			t.Errorf("按 group 分组的结果 = %v, want %v", got, want)
		}
	})

	t.Run("多列字符串与表达式在触库前被拒绝", func(t *testing.T) {
		for _, columns := range [][]any{{"key, group"}, {"COUNT(*)"}, {"key", "at + 1"}} {
			if err := handle.Model(&handleRow{}).Group(columns...).Find(&[]handleRow{}).Error; err == nil {
				t.Errorf("Group%v 不应被接受", columns)
			}
		}
		var count int64
		if err := handle.Model(&handleRow{}).Count(&count).Error; err != nil || count != 3 {
			t.Errorf("被拒绝的 Group 之后表里的行数 = %d, %v, want 3, nil", count, err)
		}
	})
}

// TestLiveEmptyStringAndNull 空串与 NULL 是两个不同的值：等值比较空串只命中空串，IS NULL 只命中
// 空值，读入结构体后分别是空串与空指针。
func TestLiveEmptyStringAndNull(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle,
		map[string]any{"key": "empty", "name": ""},
		map[string]any{"key": "null"},
		map[string]any{"key": "text", "name": "x"},
	)
	name := clause.Column{Name: "name"}
	keys := func(condition clause.Expression) []string {
		return pluckColumn(t, handle.Model(&handleRow{}).Where(condition), "key")
	}
	if got, want := keys(clause.Eq{Column: name, Value: ""}), []string{"empty"}; !slices.Equal(got, want) {
		t.Errorf("name 等于空串的行 = %v, want %v", got, want)
	}
	if got, want := keys(clause.Eq{Column: name, Value: nil}), []string{"null"}; !slices.Equal(got, want) {
		t.Errorf("name 为 NULL 的行 = %v, want %v", got, want)
	}
	if got, want := keys(clause.Neq{Column: name, Value: ""}), []string{"text"}; !slices.Equal(got, want) {
		t.Errorf("name 不等于空串的行 = %v, want %v（NULL 不参与比较）", got, want)
	}

	var rows []handleRow
	if err := handle.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(rows) != 3 || rows[0].Name == nil || *rows[0].Name != "" || rows[1].Name != nil || rows[2].Name == nil || *rows[2].Name != "x" {
		t.Errorf("读回的 name = %v, want [空串 空指针 x]", handleNames(rows))
	}
}

// TestLiveBooleanBinding 布尔值经参数绑定：Go 的 true / false 写进去，按布尔条件查得回来，读回仍是布尔。
func TestLiveBooleanBinding(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle,
		map[string]any{"key": "on", "enabled": true},
		map[string]any{"key": "off", "enabled": false},
		map[string]any{"key": "unset"},
	)
	enabled := clause.Column{Name: "enabled"}
	for _, c := range []struct {
		value bool
		want  []string
	}{{true, []string{"on"}}, {false, []string{"off"}}} {
		if got := pluckColumn(t, handle.Model(&handleRow{}).Where(clause.Eq{Column: enabled, Value: c.value}), "key"); !slices.Equal(got, c.want) {
			t.Errorf("enabled 等于 %v 的行 = %v, want %v", c.value, got, c.want)
		}
		if got := pluckColumn(t, handle.Model(&handleRow{}).Where("? = ?", enabled, c.value), "key"); !slices.Equal(got, c.want) {
			t.Errorf("enabled = ?（绑定 %v）的行 = %v, want %v", c.value, got, c.want)
		}
	}
	if got, want := pluckColumn(t, handle.Model(&handleRow{}).Where(clause.Eq{Column: enabled, Value: nil}), "key"), []string{"unset"}; !slices.Equal(got, want) {
		t.Errorf("enabled 为 NULL 的行 = %v, want %v", got, want)
	}

	var rows []handleRow
	if err := handle.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(rows) != 3 || rows[0].Enabled == nil || *rows[0].Enabled || rows[1].Enabled == nil || !*rows[1].Enabled || rows[2].Enabled != nil {
		t.Errorf("读回的 enabled = %+v %+v %+v, want false true nil", rows[0].Enabled, rows[1].Enabled, rows[2].Enabled)
	}
}

// TestLiveBlobRoundTrip 字节串列原样往返：含 0x00 与全部字节值的负载写进去再读出来逐字节相同。
func TestLiveBlobRoundTrip(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	payload := make([]byte, 255)
	for i := range payload {
		payload[i] = byte(i + 1)
	}
	payload[0] = 0x00
	insertHandleRows(t, handle,
		map[string]any{"key": "blob", "data": payload},
		map[string]any{"key": "null"},
	)

	var rows []handleRow
	if err := handle.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&rows).Error; err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("读回 %d 行, want 2", len(rows))
	}
	if !bytes.Equal(rows[0].Data, payload) {
		t.Errorf("字节串没有原样读回：写入 %d 字节，读回 %d 字节", len(payload), len(rows[0].Data))
	}
	if rows[1].Data != nil {
		t.Errorf("NULL 的字节串读回应是空切片，得到 %d 字节", len(rows[1].Data))
	}
}

// TestLiveInsertFiveHundredRows 一条 Create 写入 500 行：全部行都在库里的表里，自增主键回填进切片，
// 切片里的行没有被改写。
func TestLiveInsertFiveHundredRows(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	rows := make([]handleRow, dbstore.MaxInsertRows)
	for i := range rows {
		rows[i].Key = fmt.Sprintf("k%03d", i)
		rows[i].At = int64(i)
	}
	if err := handle.Create(&rows).Error; err != nil {
		t.Fatalf("写入 %d 行失败: %v", len(rows), err)
	}

	ids := make(map[int64]bool, len(rows))
	for i, row := range rows {
		if want := fmt.Sprintf("k%03d", i); row.Key != want || row.At != int64(i) {
			t.Fatalf("第 %d 行写入后字段被改写：Key = %q, At = %d, want %q, %d", i, row.Key, row.At, want, i)
		}
		if row.Id == 0 || ids[row.Id] {
			t.Fatalf("第 %d 行回填的主键 = %d，为空或与别的行重复", i, row.Id)
		}
		ids[row.Id] = true
	}
	var keys []string
	if err := handle.Model(&handleRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "at"}}).Pluck("key", &keys).Error; err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(keys) != len(rows) || keys[0] != "k000" || keys[len(keys)-1] != fmt.Sprintf("k%03d", len(rows)-1) {
		t.Errorf("库里的行数 = %d, 首尾的 key = %q / %q, want %d, k000 / k%03d", len(keys), keys[0], keys[len(keys)-1], len(rows), len(rows)-1)
	}
}

// mapInt 把 []map 扫描出来的整数值统一成 int64：各库驱动返回的类型不同（整数、浮点、字符串或字节串）。
// 空值返回 false。
func mapInt(value any) (int64, bool) {
	switch v := value.(type) {
	case nil:
		return 0, false
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case []byte:
		n, err := strconv.ParseInt(string(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// lowerKeys 把一行 []map 的列名统一成小写：列名的大小写随库不同。
func lowerKeys(row map[string]any) map[string]any {
	lowered := make(map[string]any, len(row))
	for column, value := range row {
		lowered[strings.ToLower(column)] = value
	}
	return lowered
}

// TestLiveSumOverEmptySet COUNT 与 SUM 扫进结构体的 int64 字段与 []map：有数据时取到聚合值；没有数据
// 时结构体里都是 0 且不报错，[]map 里是一行、COUNT 为 0、SUM 为空值。
func TestLiveSumOverEmptySet(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	const selectText = "COUNT(*) AS ?, SUM(?) AS ?"
	cnt, amount, total := clause.Column{Name: "cnt"}, clause.Column{Name: "amount"}, clause.Column{Name: "total"}
	type totals struct {
		Cnt   int64
		Total int64
	}
	scanTotals := func(t *testing.T) (totals, []map[string]any) {
		t.Helper()
		var agg totals
		if err := handle.Model(&handleRow{}).Select(selectText, cnt, amount, total).Scan(&agg).Error; err != nil {
			t.Fatalf("聚合扫进结构体失败: %v", err)
		}
		var rows []map[string]any
		if err := handle.Model(&handleRow{}).Select(selectText, cnt, amount, total).Scan(&rows).Error; err != nil {
			t.Fatalf("聚合扫进 []map 失败: %v", err)
		}
		return agg, rows
	}

	insertHandleRows(t, handle,
		map[string]any{"key": "a", "amount": 5},
		map[string]any{"key": "b", "amount": 7},
	)
	agg, rows := scanTotals(t)
	if agg != (totals{2, 12}) || len(rows) != 1 {
		t.Fatalf("有数据时的聚合 = %+v / %v, want {2 12} 与一行", agg, rows)
	}
	if cnt, total := lowerKeys(rows[0])["cnt"], lowerKeys(rows[0])["total"]; func() bool { c, _ := mapInt(cnt); return c != 2 }() || func() bool { s, _ := mapInt(total); return s != 12 }() {
		t.Errorf("有数据时 []map 里的聚合 = cnt %#v, total %#v, want 2, 12", cnt, total)
	}

	clearHandleRows(t, handle)
	agg, rows = scanTotals(t)
	if agg != (totals{0, 0}) {
		t.Errorf("空集的聚合扫进结构体 = %+v, want {0 0}", agg)
	}
	if len(rows) != 1 {
		t.Fatalf("空集的聚合扫进 []map 得到 %d 行, want 1 行：%v", len(rows), rows)
	}
	row := lowerKeys(rows[0])
	if cnt, ok := mapInt(row["cnt"]); !ok || cnt != 0 {
		t.Errorf("空集的 COUNT 扫进 []map = %#v, want 0", row["cnt"])
	}
	if total, ok := mapInt(row["total"]); ok {
		t.Errorf("空集的 SUM 扫进 []map = %#v, want 空值", total)
	}
	if err := handle.Model(&handleRow{}).Select("COALESCE(SUM(?), 0) AS ?", clause.Column{Name: "amount"}, clause.Column{Name: "total"}).Scan(&agg).Error; err != nil {
		t.Fatalf("COALESCE 之后的聚合失败: %v", err)
	}
	if agg.Total != 0 {
		t.Errorf("空集上 COALESCE(SUM(amount), 0) = %d, want 0", agg.Total)
	}
}

// TestLiveOrderByAggregateAlias ORDER BY 可以引用 SELECT 里的聚合别名，与别的排序列各调用一次 Order。
func TestLiveOrderByAggregateAlias(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle,
		map[string]any{"key": "a", "at": 1},
		map[string]any{"key": "b", "at": 1},
		map[string]any{"key": "c", "at": 4},
		map[string]any{"key": "d", "at": 4},
		map[string]any{"key": "e", "at": 2},
		map[string]any{"key": "f", "at": 3},
		map[string]any{"key": "g", "at": 3},
		map[string]any{"key": "h", "at": 3},
	)
	type perValue struct {
		At    int64
		Total int64
	}
	var got []perValue
	if err := handle.Model(&handleRow{}).Select("?, COUNT(*) AS ?", clause.Column{Name: "at"}, clause.Column{Name: "total"}).Group("at").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "total"}, Desc: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "at"}}).Scan(&got).Error; err != nil {
		t.Fatalf("按聚合别名排序失败: %v", err)
	}
	if want := []perValue{{3, 3}, {1, 2}, {4, 2}, {2, 1}}; !slices.Equal(got, want) {
		t.Errorf("按聚合别名排序的结果 = %v, want %v", got, want)
	}
}

// softUniqueRow 的 Code 上是带 deleted_at IS NULL 条件的唯一索引：意图是软删的行不再占用唯一键。
type softUniqueRow struct {
	Id        int64          `gorm:"primaryKey"`
	Code      string         `gorm:"column:code;type:varchar(64);uniqueIndex:uk_dbstore_soft_unique_code,where:deleted_at IS NULL"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (softUniqueRow) TableName() string { return "dbstore_soft_unique_rows" }

// partialUniqueIndexHonorsWhere 是「唯一索引带 deleted_at IS NULL 条件」在各库的现状：SQLite 与 PG 系
// 按条件建索引，已软删的行不再占用唯一键；MySQL 与达梦忽略条件，把它建成全量的唯一索引。
var partialUniqueIndexHonorsWhere = map[dialect.Kind]bool{
	dialect.SQLite:     true,
	dialect.PostgreSQL: true,
	dialect.OpenGauss:  true,
	dialect.Kingbase:   true,
	dialect.MySQL:      false,
	dialect.Dameng:     false,
}

// TestLiveSoftDeleteUniqueIndex 软删之后用同一个唯一键再写一行：按条件建索引的库允许，建成全量
// 唯一索引的库报唯一键冲突。这是各库现状。
func TestLiveSoftDeleteUniqueIndex(t *testing.T) {
	handle := openLiveHandle(t, &softUniqueRow{})
	insert := func() error {
		return handle.Model(&softUniqueRow{}).Create(map[string]any{"code": "a"}).Error
	}
	if err := insert(); err != nil {
		t.Fatalf("写入第一行失败: %v", err)
	}
	if err := insert(); err == nil || !dbstore.IsUniqueViolation(err) {
		t.Fatalf("没有软删时重复的唯一键应报唯一键冲突，得到 %v", err)
	}
	if err := handle.Where(clause.Eq{Column: clause.Column{Name: "code"}, Value: "a"}).Delete(&softUniqueRow{}).Error; err != nil {
		t.Fatalf("软删失败: %v", err)
	}

	err := insert()
	if characterized(t, partialUniqueIndexHonorsWhere, "带条件的唯一索引是否生效") {
		if err != nil {
			t.Fatalf("本库按条件建唯一索引，软删之后应能重新写入同一个唯一键，得到 %v", err)
		}
		return
	}
	if err == nil || !dbstore.IsUniqueViolation(err) {
		t.Fatalf("本库把带条件的唯一索引建成全量索引，软删之后再写应报唯一键冲突，得到 %v", err)
	}
}

// assertTimeBucketOnHandle 在 handle 上核对时间分桶：小时桶进 SELECT 与 GROUP BY，按天分桶时负的
// 时区偏移让一天的边界落在偏移对应的位置上，桶值都是整数。
func assertTimeBucketOnHandle(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	t.Run("小时桶进 SELECT", func(t *testing.T) {
		clearHandleRows(t, handle)
		insertHandleRows(t, handle,
			map[string]any{"key": "k5", "at": 0},
			map[string]any{"key": "k1", "at": 3599},
			map[string]any{"key": "k2", "at": 3600},
			map[string]any{"key": "k3", "at": 7199},
			map[string]any{"key": "k4", "at": 7200},
		)
		type bucketed struct {
			Key         string
			BucketStart int64
		}
		var got []bucketed
		if err := handle.Model(&handleRow{}).Select("?, ? AS ?", clause.Column{Name: "key"}, hourBucket(handle), clause.Column{Name: "bucket_start"}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "at"}}).Scan(&got).Error; err != nil {
			t.Fatalf("分桶查询失败: %v", err)
		}
		if want := []bucketed{{"k5", 0}, {"k1", 0}, {"k2", 3600}, {"k3", 3600}, {"k4", 7200}}; !slices.Equal(got, want) {
			t.Errorf("小时桶的结果 = %v, want %v", got, want)
		}
	})

	t.Run("小时桶进 GROUP BY 与 ORDER BY", func(t *testing.T) {
		var got []handleBucket
		if err := handle.Model(&handleRow{}).Select("? AS ?, COUNT(*) AS ?", hourBucket(handle), clause.Column{Name: "bucket_start"}, clause.Column{Name: "total"}).
			Group(hourBucket(handle)).Order(clause.OrderByColumn{Column: hourBucket(handle), Desc: true}).Scan(&got).Error; err != nil {
			t.Fatalf("分桶统计失败: %v", err)
		}
		if want := []handleBucket{{7200, 1}, {3600, 2}, {0, 2}}; !slices.Equal(got, want) {
			t.Errorf("按小时分桶统计的结果 = %v, want %v", got, want)
		}
	})

	t.Run("按天分桶带负的时区偏移", func(t *testing.T) {
		const day, offset = int64(86400), int64(-18000)
		// boundary 加上偏移恰是一天的起点：boundary - 1 属于前一天，boundary 属于当天。
		const boundary = int64(1793163600)
		if (boundary+offset)%day != 0 {
			t.Fatalf("用例的边界 %d 加偏移 %d 不是一天的起点", boundary, offset)
		}
		clearHandleRows(t, handle)
		insertHandleRows(t, handle,
			map[string]any{"key": "d-1", "at": boundary - 1},
			map[string]any{"key": "d0", "at": boundary},
			map[string]any{"key": "d1", "at": boundary + 1},
			map[string]any{"key": "d-last", "at": boundary + day - 1},
			map[string]any{"key": "d+1", "at": boundary + day},
		)

		byDay := func(offset int64) []handleBucket {
			t.Helper()
			bucket := handle.TimeBucket(clause.Column{Name: "at"}, day, offset)
			var got []handleBucket
			if err := handle.Model(&handleRow{}).Select("? AS ?, COUNT(*) AS ?", bucket, clause.Column{Name: "bucket_start"}, clause.Column{Name: "total"}).
				Group(bucket).Order(clause.OrderByColumn{Column: bucket}).Scan(&got).Error; err != nil {
				t.Fatalf("按天分桶统计失败: %v", err)
			}
			return got
		}
		if got, want := byDay(offset), []handleBucket{{boundary - day, 1}, {boundary, 3}, {boundary + day, 1}}; !slices.Equal(got, want) {
			t.Errorf("带偏移 %d 的天桶 = %v, want %v", offset, got, want)
		}
		// 不带偏移时 boundary - 1 与 boundary 同属一天：偏移确实改变了桶的边界。
		if got, want := byDay(0), []handleBucket{{boundary + offset, 3}, {boundary + offset + day, 2}}; !slices.Equal(got, want) {
			t.Errorf("不带偏移的天桶 = %v, want %v", got, want)
		}
	})
}

// TestLiveTimeBucket 时间分桶在当前库上的行为：桶值是整数、扫进 int64，SELECT、GROUP BY、ORDER BY
// 里是同一个表达式，负的时区偏移生效。
func TestLiveTimeBucket(t *testing.T) {
	assertTimeBucketOnHandle(t, openLiveHandle(t, &handleRow{}))
}

// assertContainsOnHandle 在 handle 上核对「包含」只按字面子串匹配：% 与 _ 不是通配符，! 作为转义
// 字符不会吞掉后面的字符。名字以 -wild 结尾的行只有在通配符或转义失效时才会命中。
func assertContainsOnHandle(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	clearHandleRows(t, handle)
	insertHandleRows(t, handle,
		map[string]any{"key": "pct", "name": "x50%y"},
		map[string]any{"key": "pct-wild", "name": "x50abc"},
		map[string]any{"key": "under", "name": "a0_off"},
		map[string]any{"key": "under-wild", "name": "a0Xoff"},
		map[string]any{"key": "bang", "name": "a!b"},
		map[string]any{"key": "bang-wild", "name": "ab"},
		map[string]any{"key": "both", "name": "50%_off!"},
		map[string]any{"key": "both-wild", "name": "500XoffX"},
	)
	name := clause.Column{Name: "name"}
	cases := []struct {
		keyword string
		want    []string
	}{
		{"50%_off", []string{"both"}},
		{"50%", []string{"both", "pct"}},
		{"%_off", []string{"both"}},
		{"0_off", []string{"under"}},
		{"a!b", []string{"bang"}},
		{"off", []string{"both", "both-wild", "under", "under-wild"}},
		{"off!", []string{"both"}},
		{"没有这个子串", nil},
	}
	for _, c := range cases {
		t.Run(c.keyword, func(t *testing.T) {
			got := pluckColumn(t, handle.Model(&handleRow{}).Where(dbstore.Contains(name, c.keyword)), "key")
			if !slices.Equal(got, c.want) {
				t.Errorf("包含 %q 的行 = %v, want %v", c.keyword, got, c.want)
			}
		})
	}
}

// TestLiveContains Contains 在当前库上只按字面子串匹配。
func TestLiveContains(t *testing.T) {
	assertContainsOnHandle(t, openLiveHandle(t, &handleRow{}))
}

// likeIgnoresCase 是各库 LIKE 匹配是否区分大小写的现状：SQLite、MySQL、达梦不区分，PG 系区分。达梦这一项
// 取自大小写不敏感的实例：dbstore 打开达梦连接时校验实例大小写不敏感，大小写敏感的实例拒绝连接。
var likeIgnoresCase = map[dialect.Kind]bool{
	dialect.SQLite:     true,
	dialect.MySQL:      true,
	dialect.Dameng:     true,
	dialect.PostgreSQL: false,
	dialect.OpenGauss:  false,
	dialect.Kingbase:   false,
}

// TestLiveLikeCaseSensitivity LIKE 匹配的大小写口径是各库的现状：不区分大小写的库上小写的子串
// 也能命中大写的值，区分的库上命不中。
func TestLiveLikeCaseSensitivity(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle,
		map[string]any{"key": "upper", "name": "P2-Alpha"},
		map[string]any{"key": "other", "name": "GPT-4"},
	)
	name := clause.Column{Name: "name"}

	if got := pluckColumn(t, handle.Model(&handleRow{}).Where(dbstore.Contains(name, "P2-")), "key"); !slices.Equal(got, []string{"upper"}) {
		t.Errorf("包含 P2- 的行 = %v, want [upper]", got)
	}
	got := pluckColumn(t, handle.Model(&handleRow{}).Where(dbstore.Contains(name, "p2-")), "key")
	if characterized(t, likeIgnoresCase, "LIKE 是否区分大小写") {
		if !slices.Equal(got, []string{"upper"}) {
			t.Errorf("本库的 LIKE 不区分大小写，包含 p2- 的行 = %v, want [upper]", got)
		}
	} else if len(got) != 0 {
		t.Errorf("本库的 LIKE 区分大小写，包含 p2- 的行 = %v, want 空", got)
	}
}

// assertNullsLastOnHandle 在 handle 上核对空值排最后：升序与降序时空值都排在末尾。
func assertNullsLastOnHandle(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	clearHandleRows(t, handle)
	insertHandleRows(t, handle,
		map[string]any{"key": "none", "name": "a"},
		map[string]any{"key": "low", "name": "b", "amount": 10},
		map[string]any{"key": "high", "name": "c", "amount": 30},
		map[string]any{"key": "mid", "name": "d", "amount": 20},
	)
	amount := clause.Column{Name: "amount"}
	for _, c := range []struct {
		name string
		desc bool
		want []string
	}{
		{"升序", false, []string{"b", "d", "c", "a"}},
		{"降序", true, []string{"c", "d", "b", "a"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []handleRow
			if err := handle.Model(&handleRow{}).NullsLast(amount, c.desc).Find(&got).Error; err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			if names := handleNames(got); !slices.Equal(names, c.want) {
				t.Errorf("空值排最后（降序为 %v）的结果 = %v, want %v", c.desc, names, c.want)
			}
		})
	}
}

// TestLiveNullsLast NullsLast 在当前库上把空值排在最后，升序与降序都如此。
func TestLiveNullsLast(t *testing.T) {
	assertNullsLastOnHandle(t, openLiveHandle(t, &handleRow{}))
}

// assertStatementsMatchBaselines 在 handle 上执行每条取语句文本的查询：发往数据库的语句与
// testdata/<库>/<用例>.sql 的基线逐字相同。句柄测试的表须已建好。
func assertStatementsMatchBaselines(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	for _, c := range statementCases {
		t.Run(c.name, func(t *testing.T) {
			recorder := newStatementRecorder(gormlogger.Info)
			if err := c.build(handle.Session(&gorm.Session{Logger: recorder})).Find(c.dest()).Error; err != nil {
				t.Fatalf("执行失败: %v", err)
			}
			statements := recorder.take()
			if len(statements) != 1 {
				t.Fatalf("记录到 %d 条语句，应为 1 条：%q", len(statements), statements)
			}
			path := filepath.Join("testdata", string(handle.Kind()), c.name+".sql")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("读取基线 %s 失败: %v", path, err)
			}
			if want := strings.TrimRight(string(raw), "\n"); statements[0] != want {
				t.Errorf("发往数据库的语句与基线 %s 不一致，- 是基线、+ 是实际：\n%s", path, diffLines(want, statements[0]))
			}
		})
	}
}

// TestLiveStatementBaselines 发往当前库的语句与 testdata/<库>/<用例>.sql 的基线逐字相同，并且执行成功。
func TestLiveStatementBaselines(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	insertHandleRows(t, handle, map[string]any{"key": "a", "name": "50%_off"})
	assertStatementsMatchBaselines(t, handle)
}

// TestLiveHandleTransactionPassesOptions Transaction 把事务选项原样交给数据库：以只读选项开启的事务里，回调中的
// 写入被数据库拒绝，Transaction 返回这个错误，这一行不在表里；不带选项时同一个回调照常提交。PostgreSQL 系与
// MySQL 拒绝只读事务里的写入。SQLite 的驱动对只读选项不报错，达梦的驱动把只读选项设成会话级，都不在此核对。
func TestLiveHandleTransactionPassesOptions(t *testing.T) {
	kind := currentKind(t)
	if kind == dialect.SQLite || kind == dialect.Dameng {
		t.Skipf("%s 上只读事务里的写入不由数据库按事务拒绝，不在此核对", kind)
	}
	handle := openLiveHandle(t, &handleRow{})
	insert := func(tx *dbstore.Handle) error {
		return tx.Model(&handleRow{}).Create(map[string]any{"key": "readonly", "name": "n"}).Error
	}
	if err := handle.Transaction(insert, &sql.TxOptions{ReadOnly: true}); err == nil {
		t.Fatal("只读事务里的写入没有被数据库拒绝")
	}
	if got := pluckColumn(t, handle.Model(&handleRow{}), "key"); len(got) != 0 {
		t.Errorf("只读事务里的写入留在了表里：%q", got)
	}
	if err := handle.Transaction(insert); err != nil {
		t.Fatalf("不带选项时同一个写入失败: %v", err)
	}
	if got := pluckColumn(t, handle.Model(&handleRow{}), "key"); !slices.Equal(got, []string{"readonly"}) {
		t.Errorf("不带选项的写入提交之后表里的 key = %q, want [readonly]", got)
	}
}
