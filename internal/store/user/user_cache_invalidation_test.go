package userstore

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"testing"
)

func setupUserCacheInvalidationTestDB(t *testing.T) {
	t.Helper()

	oldDB := dbstore.DB
	oldRedisEnabled := redis.RedisEnabled
	oldMemoryCacheEnabled := common.MemoryCacheEnabled
	t.Cleanup(func() {
		if dbstore.DB != nil {
			if sqlDB, err := dbstore.DB.SQLDB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		dbstore.DB = oldDB
		redis.RedisEnabled = oldRedisEnabled
		common.MemoryCacheEnabled = oldMemoryCacheEnabled
	})

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(&User{}, &tokenstore.Token{}); err != nil {
		t.Fatalf("migrate sqlite test db: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
	redis.RedisEnabled = false
	common.MemoryCacheEnabled = false
}

func createCacheInvalidationUserWithToken(t *testing.T, username string) User {
	t.Helper()

	user := User{
		Username: username,
		Password: "password",
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
	}
	if err := dbstore.DB.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	token := tokenstore.Token{
		UserId: user.Id,
		Key:    username + "-token",
		Name:   username + "-token",
		Status: common.TokenStatusEnabled,
	}
	if err := dbstore.DB.Create(&token).Error; err != nil {
		t.Fatalf("create token: %v", err)
	}
	return user
}

func TestHardDeleteUserByIdTxDeletesUserRow(t *testing.T) {
	setupUserCacheInvalidationTestDB(t)
	user := createCacheInvalidationUserWithToken(t, "cache-hard-delete-user")
	if err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tokenstore.DeleteTokensByUserIdTx(tx, user.Id); err != nil {
			return err
		}
		return HardDeleteUserByIdTx(tx, user.Id)
	}); err != nil {
		t.Fatalf("hard delete user tx: %v", err)
	}

	var count int64
	if err := dbstore.DB.Unscoped().Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: user.Id}).Count(&count).Error; err != nil {
		t.Fatalf("count user: %v", err)
	}
	if count != 0 {
		t.Fatalf("deleted user count = %d, want 0", count)
	}
	if err := dbstore.DB.Unscoped().Model(&tokenstore.Token{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: user.Id}).Count(&count).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if count != 0 {
		t.Fatalf("deleted user token count = %d, want 0 (auth data must be purged with the user)", count)
	}
}

// 软删除用户只写库，不依赖缓存：没有 Redis 时照常完成，用户行带上软删除标记。
func TestSoftDeleteUserByIdTxSoftDeletesUserRow(t *testing.T) {
	setupUserCacheInvalidationTestDB(t)
	user := createCacheInvalidationUserWithToken(t, "cache-soft-delete-user")
	if err := SoftDeleteUserByIdTx(dbstore.DB, user.Id); err != nil {
		t.Fatalf("SoftDeleteUserByIdTx: %v", err)
	}

	var count int64
	if err := dbstore.DB.Model(&User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: user.Id}).Count(&count).Error; err != nil {
		t.Fatalf("count user: %v", err)
	}
	if count != 0 {
		t.Fatalf("active user count = %d, want 0", count)
	}
}
