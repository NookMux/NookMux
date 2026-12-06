package dbstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// bootLive 清空当前库、按生产启动路径建出全部主库表，并关闭用户缓存：测试进程不装配
// Redis 客户端，缓存开关保持打开会让异步的缓存更新访问空客户端。
func bootLive(t *testing.T) storetest.Kind {
	t.Helper()
	kind := storetest.Boot(t).Kind
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	redisEnabled := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		redis.RedisEnabled = redisEnabled
	})
	return kind
}

// insertUser 以 map 行写入一个用户并返回主键。不用结构体 Create：GORM 会把结构体里
// 带 default 标签的零值替换成默认值，写入的数据会失真。
func insertUser(t *testing.T, username string, values map[string]any) int {
	t.Helper()
	row := map[string]any{"username": username, "password": "placeholder", "display_name": username}
	for key, value := range values {
		row[key] = value
	}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	var id int
	if err := dbstore.DB.Model(&userstore.User{}).Unscoped().Select("id").
		Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: username}).Row().Scan(&id); err != nil {
		t.Fatalf("读回用户 %s 的主键失败: %v", username, err)
	}
	return id
}

// loadUser 读回用户，已软删的行也在内。
func loadUser(t *testing.T, id int) userstore.User {
	t.Helper()
	var user userstore.User
	if err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).First(&user).Error; err != nil {
		t.Fatalf("读回用户 %d 失败: %v", id, err)
	}
	return user
}

// TestLiveUpdateToSameValueCountsMatchedRow 条件 UPDATE 命中一行、新值与原值相同时
// RowsAffected 为 1。各库统一按「匹配行数」计数，调用方据 0 判定「条件未命中」。
func TestLiveUpdateToSameValueCountsMatchedRow(t *testing.T) {
	bootLive(t)
	id := insertUser(t, "same-value", map[string]any{"quota": 100})

	result := dbstore.DB.Model(&userstore.User{}).
		Where("? = ? AND ? >= ?", clause.Column{Name: "id"}, id, clause.Column{Name: "quota"}, 0).
		Update("quota", 100)
	if result.Error != nil {
		t.Fatalf("条件 UPDATE 失败: %v", result.Error)
	}
	if result.RowsAffected != 1 {
		t.Errorf("值未变化的条件 UPDATE 的 RowsAffected = %d, want 1", result.RowsAffected)
	}
}

// TestLiveUpdateUserSettingWithSameValueSucceeds 连续两次提交相同的用户设置都成功：
// 第二次写入的值与库中相同，仍算作用户存在、更新成功。
func TestLiveUpdateUserSettingWithSameValueSucceeds(t *testing.T) {
	bootLive(t)
	id := insertUser(t, "same-setting", nil)
	setting := shared.UserSetting{NotifyType: shared.NotifyTypeEmail, QuotaWarningThreshold: 0.5}

	for attempt := 1; attempt <= 2; attempt++ {
		if err := userstore.UpdateUserSetting(id, setting); err != nil {
			t.Fatalf("第 %d 次提交用户设置失败: %v", attempt, err)
		}
	}
}

// TestLiveDecreaseUserQuotaByZeroSucceeds 扣减 0 额度成功：条件命中即算扣减成功，
// 余额不变。
func TestLiveDecreaseUserQuotaByZeroSucceeds(t *testing.T) {
	bootLive(t)
	id := insertUser(t, "zero-decrease", map[string]any{"quota": 100})

	if err := userstore.DecreaseUserQuota(id, 0); err != nil {
		t.Fatalf("扣减 0 额度报错: %v", err)
	}
	if quota := loadUser(t, id).Quota; quota != 100 {
		t.Errorf("扣减 0 额度之后余额 = %d, want 100", quota)
	}
}

// TestLiveDecreaseTokenQuotaByZeroSucceeds 令牌扣减 0 额度成功。扣减语句同时刷新
// accessed_time，令牌刚被访问过时整行都没有变化。
func TestLiveDecreaseTokenQuotaByZeroSucceeds(t *testing.T) {
	bootLive(t)
	userId := insertUser(t, "zero-token", nil)
	const key = "sk-live-zero-decrease"
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id":       userId,
		"key":           key,
		"name":          "zero-decrease",
		"status":        1,
		"remain_quota":  100,
		"used_quota":    0,
		"accessed_time": common.GetTimestamp(),
		"expired_time":  -1,
	}).Error; err != nil {
		t.Fatalf("写入令牌失败: %v", err)
	}
	var id int
	if err := dbstore.DB.Model(&tokenstore.Token{}).Select("id").Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).
		Row().Scan(&id); err != nil {
		t.Fatalf("读回令牌主键失败: %v", err)
	}

	if err := tokenstore.DecreaseTokenQuota(id, key, 0); err != nil {
		t.Fatalf("令牌扣减 0 额度报错: %v", err)
	}
	var remain int
	if err := dbstore.DB.Model(&tokenstore.Token{}).Select("remain_quota").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Row().Scan(&remain); err != nil {
		t.Fatalf("读回令牌剩余额度失败: %v", err)
	}
	if remain != 100 {
		t.Errorf("扣减 0 额度之后令牌剩余额度 = %d, want 100", remain)
	}
}

// TestLiveSQLiteBusyTimeout SQLite 连接的忙等超时是 30 秒：一个连接持有写锁 8 秒时，
// 另一个连接的写入等到锁释放后成功，而不是在驱动的默认超时（5 秒）后报 database is locked。
func TestLiveSQLiteBusyTimeout(t *testing.T) {
	if bootLive(t) != storetest.KindSQLite {
		t.Skip("忙等超时是 SQLite 连接的参数")
	}
	id := insertUser(t, "busy-timeout", map[string]any{"quota": 0})

	const wantTimeoutMs = 30000
	var pooledTimeoutMs int
	if err := dbstore.DB.Raw("PRAGMA busy_timeout").Scan(&pooledTimeoutMs).Error; err != nil {
		t.Fatalf("读取连接池连接的 busy_timeout 失败: %v", err)
	}
	if pooledTimeoutMs != wantTimeoutMs {
		t.Errorf("连接池连接的 PRAGMA busy_timeout = %d, want %d", pooledTimeoutMs, wantTimeoutMs)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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

	var holderTimeoutMs int
	if err := holder.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&holderTimeoutMs); err != nil {
		t.Fatalf("读取持锁连接的 busy_timeout 失败: %v", err)
	}
	if holderTimeoutMs != wantTimeoutMs {
		t.Errorf("持锁连接的 PRAGMA busy_timeout = %d, want %d", holderTimeoutMs, wantTimeoutMs)
	}

	lockTx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("开启持锁事务失败: %v", err)
	}
	if _, err := lockTx.ExecContext(ctx, "UPDATE users SET quota = ? WHERE id = ?", 1, id); err != nil {
		t.Fatalf("持锁事务写入失败: %v", err)
	}

	// 持锁 8 秒后才提交，期间另一个连接的写入只能等。
	const hold = 8 * time.Second
	committed := make(chan error, 1)
	go func() {
		time.Sleep(hold)
		committed <- lockTx.Commit()
	}()
	start := time.Now()
	writeErr := dbstore.DB.WithContext(ctx).Exec("UPDATE ? SET ? = ? WHERE ? = ?", clause.Table{Name: "users"}, clause.Column{Name: "quota"}, 2, clause.Column{Name: "id"}, id).Error
	elapsed := time.Since(start)
	if err := <-committed; err != nil {
		t.Fatalf("持锁事务提交失败: %v", err)
	}
	if writeErr != nil {
		t.Fatalf("另一个连接的写入等了 %v 后失败: %v", elapsed.Round(time.Millisecond), writeErr)
	}
	if elapsed < hold-500*time.Millisecond {
		t.Errorf("另一个连接的写入 %v 就完成了，应等到持锁事务 %v 后提交", elapsed.Round(time.Millisecond), hold)
	}
	if quota := loadUser(t, id).Quota; quota != 2 {
		t.Errorf("等锁写入之后余额 = %d, want 2", quota)
	}
}

// TestLiveUpdateMatchingSeveralRowsCountsAllMatched 条件命中多行、新值与原值相同时，
// RowsAffected 是命中的全部行数；值含中文与 emoji 的行同样计数；条件一行都没命中时为 0。
func TestLiveUpdateMatchingSeveralRowsCountsAllMatchedRows(t *testing.T) {
	bootLive(t)
	ids := []int{
		insertUser(t, "matched-cjk", map[string]any{"quota": 7, "display_name": "用户😀"}),
		insertUser(t, "matched-plain", map[string]any{"quota": 8}),
		insertUser(t, "matched-other", map[string]any{"quota": 9}),
	}

	result := dbstore.DB.Model(&userstore.User{}).
		Where("? IN ? AND ? >= ?", clause.Column{Name: "id"}, ids, clause.Column{Name: "quota"}, 0).
		Update("quota", gorm.Expr("?", clause.Column{Name: "quota"}))
	if result.Error != nil {
		t.Fatalf("命中三行的同值 UPDATE 失败: %v", result.Error)
	}
	if result.RowsAffected != int64(len(ids)) {
		t.Errorf("命中三行的同值 UPDATE 的 RowsAffected = %d, want %d", result.RowsAffected, len(ids))
	}

	result = dbstore.DB.Model(&userstore.User{}).
		Where("? IN ? AND ? = ?", clause.Column{Name: "id"}, ids, clause.Column{Name: "display_name"}, "用户😀").
		Update("display_name", "用户😀")
	if result.Error != nil {
		t.Fatalf("按中文与 emoji 的原值命中一行的同值 UPDATE 失败: %v", result.Error)
	}
	if result.RowsAffected != 1 {
		t.Errorf("按中文与 emoji 的原值命中一行的同值 UPDATE 的 RowsAffected = %d, want 1", result.RowsAffected)
	}

	result = dbstore.DB.Model(&userstore.User{}).
		Where("? IN ? AND ? > ?", clause.Column{Name: "id"}, ids, clause.Column{Name: "quota"}, 1000).
		Update("quota", gorm.Expr("?", clause.Column{Name: "quota"}))
	if result.Error != nil {
		t.Fatalf("一行都不命中的 UPDATE 失败: %v", result.Error)
	}
	if result.RowsAffected != 0 {
		t.Errorf("一行都不命中的 UPDATE 的 RowsAffected = %d, want 0", result.RowsAffected)
	}
}

// TestLiveInsertIgnoringConflictsWithAllDuplicatesSucceeds 一批行的主键都已存在时，忽略冲突
// 的插入不报错、行数不变。渠道 ability 的写入就是这种形态，各库都要能重复提交同一批。
func TestLiveInsertIgnoringConflictsWithAllDuplicatesSucceeds(t *testing.T) {
	bootLive(t)
	const channelId = 404
	insert := func() error {
		abilities := []channelstore.Ability{
			{Group: "default", Model: "conflict-a", ChannelId: channelId, Enabled: true},
			{Group: "default", Model: "conflict-b", ChannelId: channelId, Enabled: false},
		}
		return dbstore.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&abilities).Error
	}
	if err := insert(); err != nil {
		t.Fatalf("首次写入 ability 失败: %v", err)
	}
	if err := insert(); err != nil {
		t.Fatalf("主键已全部存在时忽略冲突的写入报错: %v", err)
	}
	var count int64
	if err := dbstore.DB.Model(&channelstore.Ability{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelId}).
		Count(&count).Error; err != nil {
		t.Fatalf("统计 ability 行数失败: %v", err)
	}
	if count != 2 {
		t.Errorf("重复提交同一批 ability 之后行数 = %d, want 2", count)
	}
}
