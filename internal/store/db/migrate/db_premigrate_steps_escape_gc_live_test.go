package dbmigrate

import (
	"context"
	"fmt"
	"testing"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// cursorLiveRow 是真实库上的拷贝探针模型：单列字符串主键，行里带着指针列与字节串列。
type cursorLiveRow struct {
	Cursor string `gorm:"column:cursor_key;primaryKey;type:varchar(64)"`
	Seq    int
	Name   string `gorm:"size:64"`
	Num    *int
	Blob   []byte
}

func (cursorLiveRow) TableName() string { return "cursor_probe_live_rows" }

// cursorLiveKey 给出序号 seq 第 k 行的主键：序号的第 0 到 7 个字母、序号与行号。
func cursorLiveKey(seq, k int) string {
	return fmt.Sprintf("%s-%03d-%d", cursorProbeText(seq, 0, 8), seq, k)
}

// copyCursorProbeFromSource 把源库里 cursorLiveRow 的全部行经 copyTable 拷进序号 seq 专用的
// 内存 SQLite 库，每批一百行。源库每批查询之前、目标库每批写入之前都让栈增长。
//
//go:noinline
func copyCursorProbeFromSource(src *dbstore.Handle, seq, want int) (err error) {
	dst, err := cursorProbeOpen(fmt.Sprintf("cursor-probe-live-%d", seq))
	if err != nil {
		return err
	}
	defer func() {
		if cerr := cursorProbeClose(dst); cerr != nil && err == nil {
			err = cerr
		}
	}()
	if err := dst.AutoMigrate(&cursorLiveRow{}); err != nil {
		return fmt.Errorf("建目标表失败: %w", err)
	}
	if err := dst.Callback().Create().Before("gorm:create").Register("cursor_probe:churn",
		func(*gorm.DB) { cursorProbeChurn() }); err != nil {
		return fmt.Errorf("注册目标库的探针回调失败: %w", err)
	}

	copied, total, err := copyTable[cursorLiveRow](context.Background(), src, copyTestHandle(dst), copyTableOptions{BatchSize: 100}, nil)
	if err != nil {
		return fmt.Errorf("copyTable: %w", err)
	}
	if copied != int64(want) || total != int64(want) {
		return fmt.Errorf("序号 %d: copied=%d total=%d, want %d %d", seq, copied, total, want, want)
	}
	var count int64
	if err := dst.Model(&cursorLiveRow{}).Count(&count).Error; err != nil {
		return fmt.Errorf("统计目标表失败: %w", err)
	}
	if count != int64(want) {
		return fmt.Errorf("序号 %d: 目标表有 %d 行, want %d 行", seq, count, want)
	}
	var row cursorLiveRow
	if err := dst.Where(&cursorLiveRow{Cursor: cursorLiveKey(seq, 1)}).First(&row).Error; err != nil {
		return fmt.Errorf("读出目标表的一行失败: %w", err)
	}
	if row.Seq != seq || row.Name != cursorProbeText(seq, 0, 12) || row.Num == nil || *row.Num != seq ||
		string(row.Blob) != cursorProbeText(seq, 8, 16) {
		return fmt.Errorf("序号 %d: 目标表的一行是 %+v", seq, row)
	}
	return nil
}

// TestLiveCopyTableCursorGCProbe 在真实数据库上走同库迁移的拷贝路径：源库按生产方式打开
// （SQL_PREPARE_STMT=true 时走预编译语句），表里预先写好全部 goroutine 的行；各 goroutine
// 在 GC 目标百分比 20 下把这张表分三批拷进自己的内存 SQLite 库，上一批的游标随下一批
// 查询发往真实数据库，每一批经 CreateExactWithNulls 写入目标库。每个 goroutine 拷贝完成后
// 核对行数与自己那一组行的内容。
func TestLiveCopyTableCursorGCProbe(t *testing.T) {
	storetest.Boot(t)
	src, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开主库失败: %v", err)
	}
	src.Logger = gormlogger.Discard
	t.Cleanup(func() {
		if err := src.Migrator().DropTable(&cursorLiveRow{}); err != nil {
			t.Errorf("删除用例表失败: %v", err)
		}
		sqlDB, err := src.SQLDB()
		if err != nil {
			t.Errorf("取主库连接池失败: %v", err)
			return
		}
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭主库连接失败: %v", err)
		}
	})
	if err := src.AutoMigrate(&cursorLiveRow{}); err != nil {
		t.Fatalf("建用例表失败: %v", err)
	}
	if err := src.Callback().Query().Before("gorm:query").Register("cursor_probe:churn",
		func(*gorm.DB) { cursorProbeChurn() }); err != nil {
		t.Fatalf("注册源库的探针回调失败: %v", err)
	}

	const goroutines = cursorProbeRounds * cursorProbeFanout
	seed := make([]cursorLiveRow, 0, 5*goroutines)
	for i := range goroutines {
		var b [24]byte
		cursorProbeFill(b[:], i)
		num := i
		for k := range 5 {
			seed = append(seed, cursorLiveRow{
				Cursor: cursorLiveKey(i, k),
				Seq:    i,
				Name:   string(b[:12]),
				Num:    &num,
				Blob:   b[8:16],
			})
		}
	}
	if err := src.CreateInBatches(seed, 50).Error; err != nil {
		t.Fatalf("写入用例数据失败: %v", err)
	}

	if err := runCursorProbe(func(i int) error {
		return copyCursorProbeFromSource(src, i, len(seed))
	}); err != nil {
		t.Fatalf("探针: %v", err)
	}
}
