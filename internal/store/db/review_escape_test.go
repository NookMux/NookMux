package dbstore_test

import (
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// keyedExtraKeys 返回在 got 里而不在 want 里的 key。
func keyedExtraKeys(got, want []string) []string {
	var extra []string
	for _, key := range got {
		if !slices.Contains(want, key) {
			extra = append(extra, key)
		}
	}
	return extra
}

// TestReviewKeyedWritesConcurrentCallsKeepTheirOwnRows 多个调用方并发 Upsert / InsertIgnore，各写一批互不
// 重叠的键：全部返回 nil 之后，表里的 key 必须精确等于各批写入的 key。库是内存里的 SQLite、连接池只有一个连接，
// 数据库写入串行，触库之前的取值仍在各 goroutine 里并发进行。取值阶段是否串到了别的调用，每次都不一定，
// 所以反复多轮。
func TestReviewKeyedWritesConcurrentCallsKeepTheirOwnRows(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(h *dbstore.Handle, rows *[]keyedRow) error
	}{
		{"Upsert", func(h *dbstore.Handle, rows *[]keyedRow) error { return h.Upsert(rows, keyedSpec) }},
		{"InsertIgnore", func(h *dbstore.Handle, rows *[]keyedRow) error { return h.InsertIgnore(rows, keyedKey) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Discard})
			if err != nil {
				t.Fatalf("打开内存 SQLite 失败: %v", err)
			}
			handle := dbstore.NewHandle(db, dialect.SQLite)
			t.Cleanup(func() { _ = handle.Close() })
			sqlDB, err := handle.SQLDB()
			if err != nil {
				t.Fatalf("取连接池失败: %v", err)
			}
			sqlDB.SetMaxOpenConns(1)
			if err := handle.AutoMigrate(&keyedRow{}); err != nil {
				t.Fatalf("建表失败: %v", err)
			}
			const writers, perWriter, rounds = 32, 5, 200
			for round := 0; round < rounds; round++ {
				errs := keyedRunConcurrent(handle, writers, func(h *dbstore.Handle, i int) error {
					rows := keyedRows(round*writers*perWriter+i*perWriter+1, perWriter)
					return c.run(h, &rows)
				})
				for i, err := range errs {
					if err != nil {
						t.Fatalf("第 %d 轮第 %d 个调用的错误: %v", round+1, i+1, err)
					}
				}
			}
			// 表里的 key 精确等于各批写入的 key：多出来的行来自别的调用的 rows，少掉的行是没有写入的。
			want := keyedKeysOf(keyedRows(1, writers*perWriter*rounds))
			slices.Sort(want)
			got := keyedKeysOf(loadKeyedRows(t, handle))
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%d 次调用全部返回 nil之后，表里的 key = %d 个、want 精确等于写入的 %d 个；多出来的 key = %q",
					writers*rounds, len(got), len(want), keyedExtraKeys(got, want))
			} else {
				t.Logf("%d 次调用全部返回 nil，表里的 key 与写入的 %d 个逐一相同", writers*rounds, len(got))
			}
		})
	}
}
