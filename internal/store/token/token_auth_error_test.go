package tokenstore_test

import (
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"testing"
)

func setupTokenAuthErrorTestDB(t *testing.T) {
	t.Helper()

	oldDB := dbstore.DB
	oldRedisEnabled := redis.RedisEnabled
	oldMemoryCacheEnabled := common.MemoryCacheEnabled
	oldUsingSQLite := infradb.UsingSQLite
	oldUsingPostgreSQL := infradb.UsingPostgreSQL
	oldUsingMySQL := infradb.UsingMySQL

	redis.RedisEnabled = false
	common.MemoryCacheEnabled = false
	infradb.UsingSQLite = true
	infradb.UsingPostgreSQL = false
	infradb.UsingMySQL = false
	if err := dbstore.InitCol(); err != nil {
		t.Fatalf("InitCol: %v", err)
	}

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(&userstore.User{}, &tokenstore.Token{}); err != nil {
		t.Fatalf("migrate sqlite test db: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
		redis.RedisEnabled = oldRedisEnabled
		common.MemoryCacheEnabled = oldMemoryCacheEnabled
		infradb.UsingSQLite = oldUsingSQLite
		infradb.UsingPostgreSQL = oldUsingPostgreSQL
		infradb.UsingMySQL = oldUsingMySQL
		if err := dbstore.InitCol(); err != nil {
			t.Errorf("InitCol: %v", err)
		}
	})
}

func TestValidateUserTokenReturnsGenericInvalidForExhaustedToken(t *testing.T) {
	setupTokenAuthErrorTestDB(t)

	user := userstore.User{
		Id:          1,
		Username:    "token-user",
		Password:    "password123",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "Token User",
		Group:       "default",
		AffCode:     "token-auth-aff-user",
	}
	if err := dbstore.DB.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	token := tokenstore.Token{
		UserId:      user.Id,
		Key:         "exhaustedtoken",
		Status:      common.TokenStatusExhausted,
		Name:        "exhausted",
		ExpiredTime: -1,
		RemainQuota: 0,
	}
	if err := dbstore.DB.Create(&token).Error; err != nil {
		t.Fatalf("create token: %v", err)
	}

	_, err := tokenstore.ValidateUserToken("exhaustedtoken")
	if !errors.Is(err, dbstore.ErrTokenInvalid) {
		t.Fatalf("ValidateUserToken err = %v, want %v", err, dbstore.ErrTokenInvalid)
	}
}
