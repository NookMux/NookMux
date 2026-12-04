package dbmigrate

import (
	"context"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/gorm/schema"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 本文件在真实数据库上验证拷贝步骤把数据逐值搬到目标库：主库 AutoMigrate 清单里的
// 每张表都有拷贝步骤，拷贝后目标表的每一列与源表相等（NULL 与空串、零值与默认值
// 互不混淆，软删行照常搬过去）。
//
// 源表每张表写入三类行：
//   - 第 1 行：可空列全部省略，读入结构体后是零值，源库里却是 NULL；
//   - 第 2 行：全部列显式写零值，与带默认值的列的默认值相区分；
//   - 其余行：全部列写非零取值。行数超过拷贝批大小，每张表分多批拷贝。
//
// 期望值取自写入后回读的源表；两边的取值都先按模型字段读成 Go 值再比较，时间统一
// 到 UTC 并截断到毫秒（各库时间列的小数位精度不同），定长字符列 char(n) 去掉尾部
// 空格（不足 n 位时各库补空格的时机不同）。每一列两边的 NULL 与非 NULL 必须一致；
// 字节串列是不是 NULL 由数据库判定（金仓驱动把空字节串读成 NULL，驱动返回的原始
// 取值分不清空字节串与 NULL）。例外一处：
//   - 序列化列：拷贝按模型读出的值写入，源库里的空串与 JSON 文本 null 读入后是
//     空值，目标库里是 NULL。

const (
	// copyLiveBulkRows 是每张表的行数：超过主库表拷贝批大小 500，让每张表分两批。
	copyLiveBulkRows = 503
	// copyLiveLogRows 是日志表的行数：超过日志表拷贝批大小 2000，分两批；每批又超过
	// 一条 INSERT 的行数上限（按绑定参数个数折算），分多条 INSERT 写入。
	copyLiveLogRows = 2603
	// copyLiveMismatchLimit 是每张表最多逐条列出的不一致处数，其余只计数。
	copyLiveMismatchLimit = 12
	// copyLiveNullFlagPrefix 与 copyLiveNullFlagSuffix 拼出字节串列「是不是 NULL」判定列
	// 的别名。
	copyLiveNullFlagPrefix = "nookmux_"
	copyLiveNullFlagSuffix = "_is_null"
	// copyLiveSeedBatch 是写入源数据时每条 INSERT 的行数。
	copyLiveSeedBatch = 100
	// copyLiveCrossKindsEnv 打开「不同种类库之间」的拷贝测试，它会写入另一个库。
	copyLiveCrossKindsEnv = "NOOKMUX_TEST_CROSS_KINDS"
)

// copyLiveRowMode 是一行数据的写法。
type copyLiveRowMode int

const (
	copyLiveRowNulls copyLiveRowMode = iota
	copyLiveRowZeros
	copyLiveRowValues
)

// copyLiveTable 是一张参与拷贝的表：主库 AutoMigrate 清单里的模型与它的拷贝步骤。
type copyLiveTable struct {
	table string
	model any
	step  dbPreMigrateStep
}

// copyLiveKindOrder 是 storetest.Peers 的返回顺序，用于给当前库挑一个不同种类的目标库。
var copyLiveKindOrder = []storetest.Kind{
	storetest.KindSQLite, storetest.KindMySQL, storetest.KindPostgres,
	storetest.KindOpenGauss, storetest.KindKingbase, storetest.KindDameng,
}

// TestLiveCopyStepsExactValues 以临时 SQLite 库为源、当前库为目标，逐表运行拷贝步骤
// 后比对每一列。
func TestLiveCopyStepsExactValues(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	// InitDB 之外的运行路径不会往空库里写数据；启动回填留下的标记行清掉，目标库与
	// 迁移目标一致：表已建好、全部为空。
	copyLiveEmptyTarget(t, dbstore.DB.DB)
	src := copyLiveOpenSQLite(t)
	copyLiveRun(t, src, "sqlite", dbstore.DB, string(target.Kind))
}

// TestLiveCopyStepsCrossKinds 以当前库为源、另一个种类的库为目标，逐表运行拷贝步骤后
// 比对每一列。目标库按 sqlite → mysql → postgres → opengauss → kingbase → dameng →
// sqlite 的顺序取当前库的下一个可用的库。会写入另一个库，默认跳过。
func TestLiveCopyStepsCrossKinds(t *testing.T) {
	if os.Getenv(copyLiveCrossKindsEnv) != "1" {
		t.Skipf("未设置 %s=1，跳过不同种类库之间的拷贝测试", copyLiveCrossKindsEnv)
	}
	source := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Skip("没有其它种类的数据库可用")
	}
	peer := copyLiveNextPeer(source.Kind, peers)
	dst := copyLiveOpenPeer(t, peer)
	t.Logf("源库 %s，目标库 %s", source.Kind, peer.Kind)
	copyLiveRun(t, dbstore.DB, string(source.Kind), dst, string(peer.Kind))
}

// copyLiveNextPeer 按 copyLiveKindOrder 取 current 之后第一个可用的库，绕回开头。
func copyLiveNextPeer(current storetest.Kind, peers []storetest.Target) storetest.Target {
	at := -1
	for i, kind := range copyLiveKindOrder {
		if kind == current {
			at = i
		}
	}
	for step := 1; step <= len(copyLiveKindOrder); step++ {
		want := copyLiveKindOrder[(at+step)%len(copyLiveKindOrder)]
		for _, peer := range peers {
			if peer.Kind == want {
				return peer
			}
		}
	}
	panic("copyLiveKindOrder 含 current 时必有返回值")
}

// copyLiveOpenSQLite 打开一个临时的 SQLite 库作为拷贝源，建出全部主库表。
func copyLiveOpenSQLite(t *testing.T) *dbstore.Handle {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "copy-source.db")), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 源库失败: %v", err)
	}
	t.Cleanup(func() { copyLiveClose(t, "SQLite 源库", db) })
	if err := db.AutoMigrate(mainDBModels()...); err != nil {
		t.Fatalf("SQLite 源库建表失败: %v", err)
	}
	return dbstore.NewHandle(db, dialect.SQLite)
}

// copyLiveOpenPeer 按迁移目标库的方式打开并准备 peer：清空之后做全新安装，再确认它是空库。
// 测试结束时把 peer 里的数据表全部删掉，不留给别的测试。
func copyLiveOpenPeer(t *testing.T, peer storetest.Target) *dbstore.Handle {
	t.Helper()
	dbType, err := infradb.ParseDBTypeFromDSN(peer.DSN)
	if err != nil {
		t.Fatalf("识别目标库类型失败: %v", err)
	}
	handle, err := openDBByType(peer.DSN, dbType)
	if err != nil {
		t.Fatalf("打开目标库 %s 失败: %v", peer.Kind, err)
	}
	t.Cleanup(func() {
		storetest.DropAllTables(t, handle.DB)
		copyLiveClose(t, "目标库 "+string(peer.Kind), handle.DB)
	})
	storetest.DropAllTables(t, handle.DB)
	if err := readyTargetMainDB(context.Background(), handle, false, targetMainTracks); err != nil {
		t.Fatalf("目标库 %s 全新安装失败: %v", peer.Kind, err)
	}
	if err := ensureTargetMainDBEmptyOrForce(context.Background(), handle.DB, false); err != nil {
		t.Fatalf("刚建好的目标库 %s 应为空库: %v", peer.Kind, err)
	}
	return handle
}

// copyLiveEmptyTarget 清空目标库里的全部数据表，并确认生产路径的非空检查判定它为空库。
func copyLiveEmptyTarget(t *testing.T, target *gorm.DB) {
	t.Helper()
	for _, model := range mainDBModels() {
		if err := clearTable(target, model); err != nil {
			t.Fatalf("清空目标库数据表失败: %v", err)
		}
	}
	if err := ensureTargetMainDBEmptyOrForce(context.Background(), target, false); err != nil {
		t.Fatalf("目标库应为空库: %v", err)
	}
}

func copyLiveClose(t *testing.T, label string, handle *gorm.DB) {
	t.Helper()
	sqlDB, err := handle.DB()
	if err != nil {
		t.Errorf("取%s的连接池失败: %v", label, err)
		return
	}
	if err := sqlDB.Close(); err != nil {
		t.Errorf("关闭%s失败: %v", label, err)
	}
}

// copyLiveRun 给源库的每张表写入数据，运行全部拷贝步骤，再逐表逐列比对。
func copyLiveRun(t *testing.T, srcHandle *dbstore.Handle, sourceLabel string, dst *dbstore.Handle, targetLabel string) {
	t.Helper()
	src, dstDB := srcHandle.DB, dst.DB
	tables := copyLiveTables(t, src)
	for _, tb := range tables {
		if tb.step == nil {
			continue
		}
		copyLiveSeed(t, src, tb.model)
	}

	params := DBPreMigrateStartParams{IncludeLogs: true}
	job := newDBPreMigrateJob("", sourceLabel, targetLabel, params)
	for _, tb := range tables {
		if tb.step == nil {
			continue
		}
		if err := tb.step.Run(context.Background(), job, srcHandle, dst, params); err != nil {
			t.Errorf("表 %s 拷贝失败: %v", tb.table, err)
			continue
		}
	}

	progress := map[string]DBPreMigrateTableProgress{}
	for _, p := range job.snapshot().Tables {
		progress[p.Name] = p
	}
	for _, tb := range tables {
		if tb.step == nil {
			continue
		}
		sch := copyLiveSchema(t, src, tb.model)
		want := copyLiveRead(t, "源库", src, sch)
		if p, ok := progress[tb.table]; !ok {
			t.Errorf("表 %s 没有拷贝进度记录", tb.table)
		} else if p.Copied != int64(len(want.raw)) || p.Total != int64(len(want.raw)) {
			t.Errorf("表 %s 的拷贝进度为 %d/%d, want %d/%d", tb.table, p.Copied, p.Total, len(want.raw), len(want.raw))
		}
		got := copyLiveRead(t, "目标库", dstDB, sch)
		copyLiveAssertEqual(t, tb.table, sch, want, got)
	}
	if t.Failed() {
		t.Logf("拷贝任务日志:\n%s", strings.Join(job.Logs, "\n"))
	}
}

// copyLiveTables 为主库 AutoMigrate 清单里的每个模型找到对应的拷贝步骤；日志表由
// IncludeLogs 决定是否拷贝，步骤单独登记。找不到步骤的表仍然返回（step 为 nil），
// 由调用方报错。
func copyLiveTables(t *testing.T, db *gorm.DB) []copyLiveTable {
	t.Helper()
	steps := map[string]dbPreMigrateStep{}
	for _, step := range dbPreMigrateMainSteps {
		steps[step.Name()] = step
	}
	steps[dbPreMigrateLogStep.Name()] = dbPreMigrateLogStep

	seen := map[string]bool{}
	var tables []copyLiveTable
	for _, model := range mainDBModels() {
		sch := copyLiveSchema(t, db, model)
		seen[sch.Table] = true
		step := steps[sch.Table]
		if step == nil {
			t.Errorf("表 %s 在主库 AutoMigrate 清单里，却没有对应的拷贝步骤", sch.Table)
		} else if owns, ok := step.(interface{ model() any }); ok {
			// 步骤自带的模型必须就是这张表的模型，步骤名与模型表名一致。
			owned := copyLiveSchema(t, db, owns.model())
			if owned.Table != sch.Table || owned.ModelType != sch.ModelType {
				t.Errorf("拷贝步骤 %s 对应的模型是 %s，与 AutoMigrate 清单里的表 %s 不是同一个模型", step.Name(), owned.Table, sch.Table)
			}
		}
		tables = append(tables, copyLiveTable{table: sch.Table, model: model, step: step})
	}
	for name := range steps {
		if !seen[name] {
			t.Errorf("拷贝步骤 %s 不对应主库 AutoMigrate 清单里的任何表", name)
		}
	}
	return tables
}

// copyLiveSchema 解析模型的表结构。
func copyLiveSchema(t *testing.T, db *gorm.DB, model any) *schema.Schema {
	t.Helper()
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		t.Fatalf("解析模型 %T 的表结构失败: %v", model, err)
	}
	return stmt.Schema
}

// copyLiveSeed 给一张表写入数据：日志表 copyLiveLogRows 行，其余表 copyLiveBulkRows 行。
func copyLiveSeed(t *testing.T, db *gorm.DB, model any) {
	t.Helper()
	sch := copyLiveSchema(t, db, model)
	count := copyLiveBulkRows
	if sch.Table == dbPreMigrateLogStep.Name() {
		count = copyLiveLogRows
	}
	rows := make([]map[string]any, 0, count)
	for n := 1; n <= count; n++ {
		mode := copyLiveRowValues
		switch n {
		case 1:
			mode = copyLiveRowNulls
		case 2:
			mode = copyLiveRowZeros
		}
		rows = append(rows, copyLiveSeedRow(t, sch.Table, sch, n, mode))
	}
	// 每批用一个长度与容量相等的切片：带 RETURNING 的方言会把回填的主键追加到目标切片，
	// 容量有余量时会覆盖调用方切片里的后续行。
	for start := 0; start < len(rows); start += copyLiveSeedBatch {
		end := min(start+copyLiveSeedBatch, len(rows))
		batch := rows[start:end:end]
		if err := copyLiveInsertSeed(db, model, sch, &batch); err != nil {
			t.Fatalf("表 %s 写入源数据失败: %v", sch.Table, err)
		}
	}
}

// copyLiveInsertSeed 写入一批源数据。主键是自增列的表带着显式主键写入，达梦要求
// 同一会话先打开这张表的 IDENTITY_INSERT：在一个事务里开关，整批语句钉定在同一
// 连接上执行。
func copyLiveInsertSeed(db *gorm.DB, model any, sch *schema.Schema, batch any) error {
	if db.Dialector.Name() != infradb.DatabaseTypeDM ||
		sch.PrioritizedPrimaryField == nil || !sch.PrioritizedPrimaryField.AutoIncrement {
		return db.Model(model).Create(batch).Error
	}
	table := db.Statement.Quote(sch.Table)
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET IDENTITY_INSERT " + table + " ON").Error; err != nil {
			return err
		}
		if err := tx.Model(model).Create(batch).Error; err != nil {
			return err
		}
		return tx.Exec("SET IDENTITY_INSERT " + table + " OFF").Error
	})
}

// copyLiveSeedRow 生成一张表第 n 行（n 从 1 起）的数据，键是数据库列名。
func copyLiveSeedRow(t *testing.T, table string, sch *schema.Schema, n int, mode copyLiveRowMode) map[string]any {
	t.Helper()
	row := map[string]any{}
	for _, f := range sch.Fields {
		if f.DBName == "" {
			continue
		}
		value, ok := copyLiveSeedValue(t, table, f, n, mode)
		if ok {
			row[f.DBName] = value
		}
	}
	return row
}

// copyLiveSeedValue 给出第 n 行某一列的取值。主键恒为逐行不同的非零值；第 1 行省略
// 全部可空列；第 2 行写零值（时间列的零值在库里不是合法取值，同样省略）；其余行
// 写非零取值，第 3 行的序列化列写 JSON 文本 null。
func copyLiveSeedValue(t *testing.T, table string, f *schema.Field, n int, mode copyLiveRowMode) (value any, ok bool) {
	t.Helper()
	kind := f.IndirectFieldType.Kind()
	if f.PrimaryKey {
		switch kind {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return n, true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return uint(n), true
		case reflect.String:
			return fmt.Sprintf("k%d", n), true
		}
		t.Fatalf("表 %s 的主键列 %s 类型 %s 没有覆盖到", table, f.DBName, f.FieldType)
	}
	if mode == copyLiveRowNulls && !f.NotNull {
		return nil, false
	}
	zero := mode == copyLiveRowZeros

	switch {
	case f.Serializer != nil:
		// 序列化列存 JSON 文本。
		switch {
		case zero:
			return "", true
		case n == 3:
			return "null", true
		}
		return fmt.Sprintf("[\"m%d\"]", n), true
	case strings.EqualFold(f.TagSettings["TYPE"], "json"):
		// JSON 列：结构体类型按模型字段序列化后写回，[]byte 类型原样保存。
		if zero {
			if kind == reflect.Struct {
				return "{}", true
			}
			return "[]", true
		}
		if kind == reflect.Struct {
			return fmt.Sprintf("{\"is_multi_key\":true,\"multi_key_size\":%d,\"multi_key_polling_index\":%d}", n%3, n%5), true
		}
		return fmt.Sprintf("[\"m%d\"]", n), true
	case kind == reflect.Slice || kind == reflect.Array:
		if zero {
			return []byte{}, true
		}
		return []byte{byte(n), byte(n >> 8), 3, 0}, true
	case f.DataType == schema.Time:
		if zero {
			return nil, false
		}
		return copyLiveTime(n), true
	case f.DataType == schema.Bool:
		return !zero, true
	case kind >= reflect.Int && kind <= reflect.Int64:
		if zero {
			return 0, true
		}
		return 10*n + 7, true
	case kind >= reflect.Uint && kind <= reflect.Uint64:
		if zero {
			return uint(0), true
		}
		return uint(10*n + 7), true
	case kind == reflect.Float32, kind == reflect.Float64:
		if zero {
			return 0.0, true
		}
		return float64(n) + 0.5, true
	case kind == reflect.String:
		if zero {
			return "", true
		}
		return fmt.Sprintf("v%d", n), true
	}
	t.Fatalf("表 %s 的列 %s 类型 %s 没有覆盖到", table, f.DBName, f.FieldType)
	return nil, false
}

// copyLiveTime 给出第 n 行的时间取值，精确到毫秒。
func copyLiveTime(n int) time.Time {
	return time.Date(2024, 5, 6, 7, 8, 9, int(n%1000)*int(time.Millisecond), time.UTC)
}

// copyLiveRows 是一张表按主键顺序读出的全部行（含软删行）：raw 是驱动返回的原始
// 取值，加上字节串列「是不是 NULL」的判定列，用来区分 NULL 与非 NULL；model 是读入
// 模型结构的同一批行，用来按模型字段比较取值。
type copyLiveRows struct {
	raw   []map[string]any
	model reflect.Value
}

// copyLiveNullFlag 给出字节串列「是不是 NULL」判定列的别名。
func copyLiveNullFlag(column string) string {
	return copyLiveNullFlagPrefix + column + copyLiveNullFlagSuffix
}

// copyLiveRead 按主键顺序读出一张表的全部行。每个字节串列另读一列「是不是 NULL」
// （1 或 0）：金仓驱动把空字节串读成 NULL，空字节串与 NULL 由数据库判定。
func copyLiveRead(t *testing.T, label string, db *gorm.DB, sch *schema.Schema) copyLiveRows {
	t.Helper()
	order := make([]clause.OrderByColumn, 0, len(sch.PrimaryFields))
	for _, pk := range sch.PrimaryFields {
		order = append(order, clause.OrderByColumn{Column: clause.Column{Name: pk.DBName}})
	}

	exprs := []clause.Expression{clause.Expr{SQL: "*"}}
	for _, f := range sch.Fields {
		if f.DBName != "" && copyLiveIsBlob(f) {
			exprs = append(exprs, clause.Expr{
				SQL: "CASE WHEN ? IS NULL THEN 1 ELSE 0 END AS ?",
				Vars: []any{
					clause.Column{Name: f.DBName},
					clause.Column{Name: copyLiveNullFlag(f.DBName)},
				},
			})
		}
	}

	var raw []map[string]any
	query := db.Table(sch.Table).Unscoped()
	if len(exprs) > 1 {
		query = query.Clauses(clause.Select{Expression: clause.CommaExpression{Exprs: exprs}})
	}
	if err := query.Order(clause.OrderBy{Columns: order}).Find(&raw).Error; err != nil {
		t.Fatalf("读出%s表 %s 的原始行失败: %v", label, sch.Table, err)
	}
	model := reflect.New(reflect.SliceOf(sch.ModelType))
	if err := db.Table(sch.Table).Unscoped().Order(clause.OrderBy{Columns: order}).Find(model.Interface()).Error; err != nil {
		t.Fatalf("读出%s表 %s 的模型行失败: %v", label, sch.Table, err)
	}
	rows := copyLiveRows{raw: raw, model: model.Elem()}
	if rows.model.Len() != len(rows.raw) {
		t.Fatalf("%s表 %s 读出 %d 行原始行、%d 行模型行", label, sch.Table, len(rows.raw), rows.model.Len())
	}
	return rows
}

// copyLiveAssertEqual 逐行逐列比对两张表。
func copyLiveAssertEqual(t *testing.T, table string, sch *schema.Schema, want, got copyLiveRows) {
	t.Helper()
	if len(want.raw) != len(got.raw) {
		t.Errorf("表 %s 行数不一致：源库 %d 行，目标库 %d 行", table, len(want.raw), len(got.raw))
		return
	}
	ctx := context.Background()
	mismatches := 0
	for i := range want.raw {
		for _, f := range sch.Fields {
			if f.DBName == "" {
				continue
			}
			w := copyLiveModelValue(t, table, f, ctx, want.model.Index(i))
			g := copyLiveModelValue(t, table, f, ctx, got.model.Index(i))
			wantNull := copyLiveIsNull(t, table, f, want.raw[i])
			gotNull := copyLiveIsNull(t, table, f, got.raw[i])
			nullDiffers := wantNull != gotNull && !copyLiveNullToEmpty(f, wantNull, w)
			if reflect.DeepEqual(w, g) && !nullDiffers {
				continue
			}
			mismatches++
			if mismatches <= copyLiveMismatchLimit {
				t.Errorf("表 %s 第 %d 行列 %s：源库为 %s，目标库为 %s", table, i+1, f.DBName,
					copyLiveDescribe(wantNull, w), copyLiveDescribe(gotNull, g))
			}
		}
	}
	if mismatches > copyLiveMismatchLimit {
		t.Errorf("表 %s 共 %d 处取值不一致，上面只列出了前 %d 处", table, mismatches, copyLiveMismatchLimit)
	}
}

// copyLiveModelValue 给出模型行里一列的取值：取模型字段的值，实现 driver.Valuer 的
// 字段（序列化列、JSON 列、软删列）再取它写库时的值。
func copyLiveModelValue(t *testing.T, table string, f *schema.Field, ctx context.Context, row reflect.Value) any {
	t.Helper()
	value, _ := f.ValueOf(ctx, row)
	if pointer := reflect.ValueOf(value); pointer.Kind() == reflect.Ptr && !pointer.IsNil() {
		value = pointer.Elem().Interface()
	}
	if valuer, ok := value.(driver.Valuer); ok {
		driverValue, err := valuer.Value()
		if err != nil {
			t.Fatalf("表 %s 列 %s 的取值 %s 无法序列化: %v", table, f.DBName, copyLiveShow(value), err)
		}
		value = driverValue
	}
	if text, ok := value.(string); ok && copyLiveIsFixedChar(f) {
		// 定长字符列 char(n) 不足 n 位时各库补空格的时机不同，尾部空格不参与比较。
		value = strings.TrimRight(text, " ")
	}
	if copyLiveIsBlob(f) {
		// 字节串列是不是 NULL 另由判定列给出，这里空字节串与 NULL 不必区分。
		if bytes, ok := value.([]byte); !ok || len(bytes) == 0 {
			value = []byte{}
		}
	}
	return copyLivePlain(value)
}

// copyLiveIsNull 判断一行里某列是不是 NULL：字节串列看数据库判定的那一列，其余列看
// 驱动返回的原始取值。
func copyLiveIsNull(t *testing.T, table string, f *schema.Field, raw map[string]any) bool {
	t.Helper()
	if !copyLiveIsBlob(f) {
		return raw[f.DBName] == nil
	}
	// 各库驱动返回布尔表达式列的类型不同：bool、整数、字符串或字节串。
	flag := reflect.ValueOf(raw[copyLiveNullFlag(f.DBName)])
	switch flag.Kind() {
	case reflect.Bool:
		return flag.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return flag.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return flag.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return flag.Float() != 0
	case reflect.String:
		return flag.String() == "1" || flag.String() == "t" || flag.String() == "true"
	case reflect.Slice:
		if flag.Type().Elem().Kind() == reflect.Uint8 {
			return copyLiveIsTruthy(string(flag.Bytes()))
		}
	}
	t.Fatalf("表 %s 列 %s 的 NULL 判定列取值 %s 无法识别", table, f.DBName, copyLiveShow(flag))
	return false
}

// copyLiveIsTruthy 判断数据库返回的布尔取值是不是真。
func copyLiveIsTruthy(text string) bool {
	return text == "1" || text == "t" || text == "true"
}

// copyLiveNullToEmpty 判断两边 NULL 与非 NULL 不同的那一列是否算相等：序列化列按模型
// 读出的值写入，源库里的空串与 JSON 文本 null 读入后是空值，目标库里是 NULL。
func copyLiveNullToEmpty(f *schema.Field, sourceNull bool, value any) bool {
	return f.Serializer != nil && !sourceNull && value == nil
}

// copyLiveIsBlob 判断字段的类型是不是字节串。
func copyLiveIsBlob(f *schema.Field) bool {
	fieldType := f.IndirectFieldType
	return fieldType.Kind() == reflect.Slice && fieldType.Elem().Kind() == reflect.Uint8
}

// copyLiveIsFixedChar 判断列的类型是不是定长字符 char(n) / character(n)。
func copyLiveIsFixedChar(f *schema.Field) bool {
	columnType := strings.ToLower(strings.TrimSpace(f.TagSettings["TYPE"]))
	return strings.HasPrefix(columnType, "char(") || strings.HasPrefix(columnType, "character(")
}

// copyLivePlain 把取值整理成便于比较的形式：时间统一到 UTC 并截断到毫秒（各库时间列
// 的小数位精度不同）。
func copyLivePlain(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Truncate(time.Millisecond)
	case *time.Time:
		if x == nil {
			return nil
		}
		return x.UTC().Truncate(time.Millisecond)
	case gorm.DeletedAt:
		return gorm.DeletedAt{Time: x.Time.UTC().Truncate(time.Millisecond), Valid: x.Valid}
	}
	return v
}

// copyLiveDescribe 把一行一列的取值写成便于阅读的形式，用于失败信息：是不是 NULL，
// 以及按模型读出的值。
func copyLiveDescribe(isNull bool, value any) string {
	if isNull {
		return "NULL"
	}
	return copyLiveShow(value)
}

// copyLiveShow 把取值写成便于阅读的形式；指针写出它指向的值。
func copyLiveShow(v any) string {
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return "nil"
		}
		return copyLiveShow(rv.Elem().Interface())
	}
	switch x := v.(type) {
	case nil:
		return "nil"
	case string:
		return fmt.Sprintf("%q", x)
	case []byte:
		return "[]byte(0x" + hex.EncodeToString(x) + ")"
	case time.Time:
		return x.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%T(%v)", v, v)
}
