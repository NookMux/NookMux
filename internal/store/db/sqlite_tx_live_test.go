package dbstore_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// sqliteJournalMode 是一种 SQLite 日志模式。
type sqliteJournalMode struct {
	// query 是开启该模式的连接参数，驱动的默认日志模式不带参数。
	query string
	// journal 是该模式下 PRAGMA journal_mode 的读回值。
	journal string
}

// sqliteJournalModes 列出读后写并发测试覆盖的 SQLite 日志模式：驱动的默认日志模式，
// 以及 SQLITE_PATH 里经 _pragma 开启的 WAL。
var sqliteJournalModes = []sqliteJournalMode{
	{journal: "delete"},
	{query: "?_pragma=journal_mode(WAL)", journal: "wal"},
}

// TestLiveSQLiteReadThenWriteInterleaved 两个连接上的事务都是先读后写，且都读完之后才写：
// 两笔划转都不报错、都落库。读后写事务若等到第一条写语句才取写锁，与另一个同样持着
// 读锁的事务撞上时不经忙等就报 database is locked——默认日志模式下两个事务互相等对方
// 放锁，SQLite 为避免死锁直接返回；WAL 模式下读开始之后另一个连接已经在写或已经写
// 完，读事务接不上写。写锁在 BEGIN 时取得，后来者走忙等，两种日志模式下都依次执行。
func TestLiveSQLiteReadThenWriteInterleaved(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindSQLite {
		t.Skip("只测量 SQLite 上的读后写事务")
	}
	for _, mode := range sqliteJournalModes {
		t.Run("journal_mode="+mode.journal, func(t *testing.T) {
			bootLiveInJournalMode(t, mode)
			transfer := int(common.QuotaPerUnit)
			id := insertUser(t, "read-then-write", map[string]any{"aff_quota": 2 * transfer})

			// read[i] 在第 i 个事务读完后关闭；两个事务串行执行时后一个在开始处等待，等不到
			// 对方读完，过 peerWaitLimit 后照常继续。
			const peerWaitLimit = time.Second
			read := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
			errs := make(chan error, len(read))
			var wg sync.WaitGroup
			for i := range read {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					errs <- transferAfterPeerRead(id, transfer, read[i], read[1-i], peerWaitLimit)
				}(i)
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Errorf("读后写事务失败: %v", err)
				}
			}

			user := loadUser(t, id)
			if user.AffQuota != 0 || user.Quota != 2*transfer {
				t.Errorf("两笔划转之后邀请额度 / 余额 = %d / %d, want 0 / %d", user.AffQuota, user.Quota, 2*transfer)
			}
		})
	}
}

// bootLiveInJournalMode 让主库以 mode 指定的日志模式启动。storetest.Boot 打开的临时库
// 沿用 infradb.SQLitePath 里的连接参数，这里把模式的连接参数写进去，测试结束后复原；
// 启动后读回 journal_mode，确认库确实运行在该模式下。
func bootLiveInJournalMode(t *testing.T, mode sqliteJournalMode) {
	t.Helper()
	previous := infradb.SQLitePath
	infradb.SQLitePath = "journal-mode.db" + mode.query
	t.Cleanup(func() { infradb.SQLitePath = previous })
	bootLive(t)

	var journal string
	if err := dbstore.DB.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil {
		t.Fatalf("读取 journal_mode 失败: %v", err)
	}
	if journal != mode.journal {
		t.Fatalf("PRAGMA journal_mode = %q, want %q", journal, mode.journal)
	}
}

// transferAfterPeerRead 与 userstore.TransferAffQuotaToQuota 的语句序列相同：开事务、
// 加锁按主键读出用户、按读到的值改写邀请剩余额度与余额两列、提交。读完之后关闭 read，
// 等对方也读完（至多 waitLimit）才写。
func transferAfterPeerRead(id, amount int, read chan<- struct{}, peer <-chan struct{}, waitLimit time.Duration) error {
	tx := dbstore.DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer tx.Rollback()

	user := &userstore.User{Id: id}
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(user).Error; err != nil {
		return err
	}
	close(read)
	select {
	case <-peer:
	case <-time.After(waitLimit):
	}

	user.AffQuota -= amount
	user.Quota += amount
	if err := tx.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: user.Id}).
		Updates(map[string]interface{}{"aff_quota": user.AffQuota, "quota": user.Quota}).Error; err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	return tx.Commit().Error
}

// TestLiveSQLiteConcurrentTransferAffQuota 多个连接同时经 userstore.TransferAffQuotaToQuota
// 划转同一用户的邀请额度：默认日志模式与 WAL 模式下每次划转都成功，余额恰好增加
// 划转总额。
func TestLiveSQLiteConcurrentTransferAffQuota(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindSQLite {
		t.Skip("只测量 SQLite 上的读后写事务")
	}
	for _, mode := range sqliteJournalModes {
		t.Run("journal_mode="+mode.journal, func(t *testing.T) {
			bootLiveInJournalMode(t, mode)
			const workers = 16
			transfer := int(common.QuotaPerUnit)
			id := insertUser(t, "concurrent-transfer", map[string]any{"aff_quota": workers * transfer})

			// 查询之后停一下再继续：各事务读完用户后都还在事务里，读后写才会撞在一起。
			const pauseAfterRead = "live_test:pause_after_read"
			if err := dbstore.DB.Callback().Query().After("gorm:query").
				Register(pauseAfterRead, func(tx *gorm.DB) {
					time.Sleep(20 * time.Millisecond)
				}); err != nil {
				t.Fatalf("注册查询回调失败: %v", err)
			}
			t.Cleanup(func() {
				if err := dbstore.DB.Callback().Query().Remove(pauseAfterRead); err != nil {
					t.Errorf("移除查询回调失败: %v", err)
				}
			})

			start := make(chan struct{})
			errs := make(chan error, workers)
			var wg sync.WaitGroup
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					errs <- (&userstore.User{Id: id}).TransferAffQuotaToQuota(transfer)
				}()
			}
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Errorf("并发划转失败: %v", err)
				}
			}

			user := loadUser(t, id)
			if user.AffQuota != 0 || user.Quota != workers*transfer {
				t.Errorf("%d 次并发划转之后邀请额度 / 余额 = %d / %d, want 0 / %d", workers, user.AffQuota, user.Quota, workers*transfer)
			}
		})
	}
}

// TestLiveSQLiteReadsRunWhileWriteLockHeld 一个连接的事务持有写锁期间，另一个连接的读取
// 照常完成，读到的是已提交的值：事务在 BEGIN 时取的写锁不排斥读，列表与点查不排在
// 进行中的写事务后面。
func TestLiveSQLiteReadsRunWhileWriteLockHeld(t *testing.T) {
	if storetest.Current(t).Kind != storetest.KindSQLite {
		t.Skip("只测量 SQLite 上的锁")
	}
	for _, mode := range sqliteJournalModes {
		t.Run("journal_mode="+mode.journal, func(t *testing.T) {
			bootLiveInJournalMode(t, mode)
			id := insertUser(t, "read-under-write-lock", map[string]any{"quota": 1})

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			sqlDB, err := dbstore.DB.SQLDB()
			if err != nil {
				t.Fatalf("取主库连接池失败: %v", err)
			}
			holder, err := sqlDB.Conn(ctx)
			if err != nil {
				t.Fatalf("取持锁连接失败: %v", err)
			}
			defer holder.Close()
			lockTx, err := holder.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("开启持锁事务失败: %v", err)
			}
			// 断言失败时测试提前结束，持锁的事务在这里收尾；正常路径上随后已回滚。
			t.Cleanup(func() { _ = lockTx.Rollback() })
			if _, err := lockTx.ExecContext(ctx, "UPDATE users SET quota = quota + 1 WHERE id = ?", id); err != nil {
				t.Fatalf("持锁事务写入失败: %v", err)
			}

			start := time.Now()
			var quota int
			if err := dbstore.DB.WithContext(ctx).Raw("SELECT ? FROM ? WHERE ? = ?", clause.Column{Name: "quota"}, clause.Table{Name: "users"}, clause.Column{Name: "id"}, id).Scan(&quota).Error; err != nil {
				t.Fatalf("写锁被占用时读取失败: %v", err)
			}
			elapsed := time.Since(start)
			if elapsed > 2*time.Second {
				t.Errorf("写锁被占用时读取用了 %v，读取不应等写锁释放", elapsed.Round(time.Millisecond))
			}
			if quota != 1 {
				t.Errorf("写锁被占用时读到的余额 = %d, want 已提交的 1", quota)
			}
			if err := lockTx.Rollback(); err != nil {
				t.Fatalf("回滚持锁事务失败: %v", err)
			}
		})
	}
}
