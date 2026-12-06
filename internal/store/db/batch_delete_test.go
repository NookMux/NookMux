package dbstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// batchDeleteRow 是分批删除用例的模型：单列主键，Seq 划定每行的归属。
type batchDeleteRow struct {
	Id  int64 `gorm:"primaryKey"`
	Seq int
}

func (batchDeleteRow) TableName() string { return "batch_delete_rows" }

// batchDeleteCompositeRow 是复合主键的模型。
type batchDeleteCompositeRow struct {
	Group string `gorm:"primaryKey"`
	Model string `gorm:"primaryKey"`
	Seq   int
}

func (batchDeleteCompositeRow) TableName() string { return "batch_delete_composite_rows" }

// batchDeleteSoftRow 是带软删除字段的模型。
type batchDeleteSoftRow struct {
	Id        int64 `gorm:"primaryKey"`
	Seq       int
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (batchDeleteSoftRow) TableName() string { return "batch_delete_soft_rows" }

// batchDeleteNoKeyRow 是没有主键的模型。
type batchDeleteNoKeyRow struct {
	Seq int
}

func (batchDeleteNoKeyRow) TableName() string { return "batch_delete_no_key_rows" }

// batchDeleteDBSeq 给每个内存库一个互不相同的名字；同一个连接池里的连接靠名字共享同一个库。
var batchDeleteDBSeq atomic.Uint32

// openBatchDeleteTestDB 打开一个内存 SQLite 库并建出分批删除用例的表。
func openBatchDeleteTestDB(t *testing.T) *Handle {
	t.Helper()
	dsn := fmt.Sprintf("file:batch_delete_%d?mode=memory&cache=shared", batchDeleteDBSeq.Add(1))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gormlogger.Discard,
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
	if err := db.AutoMigrate(&batchDeleteRow{}, &batchDeleteCompositeRow{}, &batchDeleteNoKeyRow{}, &batchDeleteSoftRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return handle
}

// seedBatchDeleteRows 以 map 行写入 seq 从 first 起依次递增的 count 行。
func seedBatchDeleteRows(t *testing.T, db *Handle, first, count int) {
	t.Helper()
	for seq := first; seq < first+count; seq++ {
		if err := db.Model(&batchDeleteRow{}).Create(map[string]any{"seq": seq}).Error; err != nil {
			t.Fatalf("写入 seq=%d 失败: %v", seq, err)
		}
	}
}

// requireSeqs 断言表里全部行的 seq 恰为 want（升序）。
func requireSeqs(t *testing.T, db *Handle, want []int, when string) {
	t.Helper()
	var seqs []int
	if err := db.Model(&batchDeleteRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "seq"}}).Pluck("seq", &seqs).Error; err != nil {
		t.Fatalf("读取剩余行失败: %v", err)
	}
	if !slices.Equal(seqs, want) {
		t.Errorf("%s的 seq = %v, want %v", when, seqs, want)
	}
}

// TestDeleteBatchRemovesOnlyOneBatch DeleteBatch 只删一批：批大小以内的行删除，其余行不动。
func TestDeleteBatchRemovesOnlyOneBatch(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	deleted, err := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteBatch(2)
	if err != nil {
		t.Fatalf("DeleteBatch: %v", err)
	}
	if deleted != 2 {
		t.Errorf("DeleteBatch 删除了 %d 行, want 2", deleted)
	}
	requireSeqs(t, db, []int{3, 4, 5}, "只删一批之后")
}

// TestDeleteBatchGroupsCallerCondition 调用方的条件作为整体与主键列表按 AND 合并：
// 条件里的或关系不扩散到主键列表之外，一条语句只动选中的那一批。
func TestDeleteBatchGroupsCallerCondition(t *testing.T) {
	cases := []struct {
		name  string
		query func(db *Handle) *Handle
	}{
		{"或关系写在同一个表达式里", func(db *Handle) *Handle {
			return db.Model(&batchDeleteRow{}).Where("? IN ? OR (? = ?)", clause.Column{Name: "seq"}, []int{2, 3}, clause.Column{Name: "seq"}, 1)
		}},
		{"顶层用 Or 连接", func(db *Handle) *Handle {
			return db.Model(&batchDeleteRow{}).Where("? IN ?", clause.Column{Name: "seq"}, []int{2, 3}).Or(clause.Eq{Column: clause.Column{Name: "seq"}, Value: 1})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openBatchDeleteTestDB(t)
			seedBatchDeleteRows(t, db, 1, 5)

			// 条件命中 seq 1、2、3；按 seq 降序只取一批一行，即 seq 3。
			deleted, err := c.query(db).Order(clause.OrderByColumn{Column: clause.Column{Name: "seq"}, Desc: true}).DeleteBatch(1)
			if err != nil {
				t.Fatalf("DeleteBatch: %v", err)
			}
			if deleted != 1 {
				t.Errorf("DeleteBatch 删除了 %d 行, want 1（或关系的另一侧不在这一批里，不能被删）", deleted)
			}
			requireSeqs(t, db, []int{1, 2, 4, 5}, "只删一批之后")
		})
	}
}

// TestDeleteInBatchesClearsRangeAndKeepsOthers DeleteInBatches 分多批删完范围内的行，
// 范围外的行不受影响。
func TestDeleteInBatchesClearsRangeAndKeepsOthers(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	deleted, err := db.Model(&batchDeleteRow{}).Where("? <= ?", clause.Column{Name: "seq"}, 3).DeleteInBatches(2)
	if err != nil {
		t.Fatalf("DeleteInBatches: %v", err)
	}
	if deleted != 3 {
		t.Errorf("DeleteInBatches 删除了 %d 行, want 3", deleted)
	}
	requireSeqs(t, db, []int{4, 5}, "范围内的行清空之后")
}

// TestDeleteInBatchesUsesCallerTransaction 传入事务句柄时各批都在这个事务里，
// 随它一起回滚。
func TestDeleteInBatchesUsesCallerTransaction(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("开启事务失败: %v", tx.Error)
	}
	deleted, err := db.Bind(tx).Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if err != nil {
		t.Fatalf("事务内 DeleteInBatches: %v", err)
	}
	if deleted != 5 {
		t.Errorf("事务内 DeleteInBatches 删除了 %d 行, want 5", deleted)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("回滚失败: %v", err)
	}
	requireSeqs(t, db, []int{1, 2, 3, 4, 5}, "事务回滚之后")
}

// TestDeleteInBatchesReportsStalledRows 选中的主键删不掉、下一次查询又选中同一批时，
// 循环无法推进，必须报错退出而不是空转。
func TestDeleteInBatchesReportsStalledRows(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	// 删除语句被追加一个永远不成立的条件：行对查询可见，对删除不生效。
	err := db.Callback().Delete().Before("gorm:delete").Register("batch_delete_test:keep_rows", func(tx *gorm.DB) {
		if tx.Statement.Table == "batch_delete_rows" {
			tx.Where("1 = 0")
		}
	})
	if err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}

	deleted, err := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if !errors.Is(err, ErrDeleteStalled) {
		t.Errorf("主键删不掉又反复被选中时错误 = (%T) %v, want ErrDeleteStalled", err, err)
	}
	if deleted != 0 {
		t.Errorf("返回的删除行数 = %d, want 0", deleted)
	}
	requireSeqs(t, db, []int{1, 2, 3, 4, 5}, "无法推进时")
}

// TestDeleteInBatchesStopsAtFirstFailedBatch 某一批出错时立即停止：返回已删除的行数
// 与错误，已提交的批次不回滚。
func TestDeleteInBatchesStopsAtFirstFailedBatch(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	deletes := 0
	err := db.Callback().Delete().Before("gorm:delete").Register("batch_delete_test:fail_second_delete", func(tx *gorm.DB) {
		if tx.Statement.Table != "batch_delete_rows" {
			return
		}
		deletes++
		if deletes == 2 {
			_ = tx.AddError(errors.New("第二条删除语句失败"))
		}
	})
	if err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}

	deleted, err := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if err == nil || err.Error() != "按主键分批删除表 batch_delete_rows 失败: 第二条删除语句失败" {
		t.Errorf("第二批出错时的错误 = %v", err)
	}
	if deleted != 2 {
		t.Errorf("返回的删除行数 = %d, want 2（已提交的第一批）", deleted)
	}
	requireSeqs(t, db, []int{3, 4, 5}, "第二批出错之后")
}

// TestBatchDeleteRejectsInvalidQuery 条件之外还带着别的语句要素、或无法按主键定位行的
// 查询，在触库之前被拒绝。
func TestBatchDeleteRejectsInvalidQuery(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	invalid := []struct {
		name  string
		query *Handle
		want  string
	}{
		{name: "空查询", query: nil, want: "按主键分批删除需要一个查询"},
		{name: "没有指定模型", query: db.Table("batch_delete_rows").Where("? >= ?", clause.Column{Name: "seq"}, 1), want: "需要通过 Model 指定模型"},
		{name: "没有条件", query: db.Model(&batchDeleteRow{}), want: gorm.ErrMissingWhereClause.Error()},
		{name: "带 Limit", query: db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).Limit(1), want: `查询里出现了子句 "LIMIT"`},
		{name: "带 Table", query: db.Model(&batchDeleteRow{}).Table("batch_delete_soft_rows").Where("? >= ?", clause.Column{Name: "seq"}, 1), want: "按主键分批删除只删 Model 对应的表，查询里不能带 Table"},
		{name: "带 Select", query: db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).Select("seq"), want: "查询里不能带 Select、Omit、Distinct、Preload 或 ColumnMapping"},
		{name: "带 Distinct", query: db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).Distinct(), want: "查询里不能带 Select、Omit、Distinct、Preload 或 ColumnMapping"},
		{
			name:  "带 Scope",
			query: db.Bind(db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).Scopes(func(tx *gorm.DB) *gorm.DB { return tx.Where("? <= ?", clause.Column{Name: "seq"}, 3) })),
			want:  "查询里不能带 Scope",
		},
		{name: "模型不是结构体", query: db.Model(&[]batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1), want: "要求 Model 是结构体或结构体指针"},
		{name: "没有主键", query: db.Model(&batchDeleteNoKeyRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1), want: "模型 batchDeleteNoKeyRow 的主键有 0 列"},
		{name: "复合主键", query: db.Model(&batchDeleteCompositeRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1), want: "模型 batchDeleteCompositeRow 的主键有 2 列"},
		{name: "模型带着主键值", query: db.Model(&batchDeleteRow{Id: 3}).Where(clause.Eq{Column: clause.Column{Name: "seq"}, Value: 3}), want: "Model 不能携带主键值（得到 3）"},
	}

	run := func(t *testing.T, delete func(query *Handle, batchSize int) (int64, error)) {
		t.Helper()
		for _, c := range invalid {
			deleted, err := delete(c.query, 2)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: 错误 = %v, want 含 %q", c.name, err, c.want)
			}
			if deleted != 0 {
				t.Errorf("%s: 返回的删除行数 = %d, want 0", c.name, deleted)
			}
		}
		requireSeqs(t, db, []int{1, 2, 3, 4, 5}, "被拒绝的查询不得触库，此时表里的")
	}
	t.Run("DeleteBatch", func(t *testing.T) {
		run(t, func(query *Handle, batchSize int) (int64, error) { return query.DeleteBatch(batchSize) })
	})
	t.Run("DeleteInBatches", func(t *testing.T) {
		run(t, func(query *Handle, batchSize int) (int64, error) { return query.DeleteInBatches(batchSize) })
	})

	t.Run("批大小不是正数", func(t *testing.T) {
		for _, size := range []int{0, -1} {
			deleted, err := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteBatch(size)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("批大小必须大于 0，得到 %d", size)) {
				t.Errorf("批大小为 %d 时的错误 = %v", size, err)
			}
			if deleted != 0 {
				t.Errorf("批大小为 %d 时返回的删除行数 = %d, want 0", size, deleted)
			}
		}
		requireSeqs(t, db, []int{1, 2, 3, 4, 5}, "批大小无效时表里的")
	})
}

// TestDeleteBatchAcceptsReusedQuery 同一个查询可以反复传入：按批循环删除时每一批都从
// 同一个查询出发，校验与解析模型都不改写它。
func TestDeleteBatchAcceptsReusedQuery(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	query := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1)
	for i, want := range []int64{2, 2, 1} {
		deleted, err := query.DeleteBatch(2)
		if err != nil {
			t.Fatalf("第 %d 次传入同一个查询时 DeleteBatch: %v", i+1, err)
		}
		if deleted != want {
			t.Errorf("第 %d 次传入同一个查询时 DeleteBatch 删除了 %d 行, want %d", i+1, deleted, want)
		}
	}
	requireSeqs(t, db, nil, "同一个查询按批删完之后")
}

// TestDeleteBatchHonorsOrder Order 只决定这一批取哪些行：按 seq 降序取一批，删掉的是
// seq 最大的两行。
func TestDeleteBatchHonorsOrder(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	deleted, err := db.Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).Order(clause.OrderByColumn{Column: clause.Column{Name: "seq"}, Desc: true}).DeleteBatch(2)
	if err != nil {
		t.Fatalf("DeleteBatch: %v", err)
	}
	if deleted != 2 {
		t.Errorf("DeleteBatch 删除了 %d 行, want 2", deleted)
	}
	requireSeqs(t, db, []int{1, 2, 3}, "按 seq 降序删一批之后")
}

// TestDeleteInBatchesStopsWhenContextCanceled 上下文在两批之间取消：循环停止，返回已删除的
// 行数与取消错误，其余行不受影响。
func TestDeleteInBatchesStopsWhenContextCanceled(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	seedBatchDeleteRows(t, db, 1, 5)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := db.Callback().Delete().After("gorm:delete").Register("batch_delete_test:cancel_after_first_delete", func(tx *gorm.DB) {
		if tx.Statement.Table == "batch_delete_rows" {
			cancel()
		}
	})
	if err != nil {
		t.Fatalf("注册删除回调失败: %v", err)
	}

	deleted, err := db.WithContext(ctx).Model(&batchDeleteRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("上下文取消后的错误 = (%T) %v, want context.Canceled", err, err)
	}
	if deleted != 2 {
		t.Errorf("上下文取消时返回的删除行数 = %d, want 2", deleted)
	}
	requireSeqs(t, db, []int{3, 4, 5}, "上下文取消之后")
}

// TestDeleteInBatchesRespectsSoftDelete 模型带软删除字段时删除是软删除：已软删除的行不在
// 删除范围内，也不会被再次选中；查询带 Unscoped 时才硬删除，连同已软删除的行。
func TestDeleteInBatchesRespectsSoftDelete(t *testing.T) {
	db := openBatchDeleteTestDB(t)
	for seq := 1; seq <= 5; seq++ {
		if err := db.Model(&batchDeleteSoftRow{}).Create(map[string]any{"seq": seq}).Error; err != nil {
			t.Fatalf("写入 seq=%d 失败: %v", seq, err)
		}
	}
	countRows := func(scoped *Handle) int64 {
		t.Helper()
		var n int64
		if err := scoped.Model(&batchDeleteSoftRow{}).Count(&n).Error; err != nil {
			t.Fatalf("统计行数失败: %v", err)
		}
		return n
	}

	if err := db.Where("? IN ?", clause.Column{Name: "seq"}, []int{1, 2}).Delete(&batchDeleteSoftRow{}).Error; err != nil {
		t.Fatalf("预先软删除失败: %v", err)
	}

	deleted, err := db.Model(&batchDeleteSoftRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if err != nil {
		t.Fatalf("软删除模型的 DeleteInBatches: %v", err)
	}
	if deleted != 3 {
		t.Errorf("软删除模型的 DeleteInBatches 删除了 %d 行, want 3", deleted)
	}
	if got := countRows(db); got != 0 {
		t.Errorf("软删除之后未删除的行数 = %d, want 0", got)
	}
	if got := countRows(db.Unscoped()); got != 5 {
		t.Errorf("软删除之后表里的总行数 = %d, want 5（软删除不物理删除）", got)
	}

	deleted, err = db.Unscoped().Model(&batchDeleteSoftRow{}).Where("? >= ?", clause.Column{Name: "seq"}, 1).DeleteInBatches(2)
	if err != nil {
		t.Fatalf("Unscoped 的 DeleteInBatches: %v", err)
	}
	if deleted != 5 {
		t.Errorf("Unscoped 的 DeleteInBatches 删除了 %d 行, want 5", deleted)
	}
	if got := countRows(db.Unscoped()); got != 0 {
		t.Errorf("硬删除之后表里的总行数 = %d, want 0", got)
	}
}
