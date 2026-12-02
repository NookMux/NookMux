package modelcontroller

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"net/http/httptest"
	"testing"
)

func setupListModelsTestDB(t *testing.T) {
	t.Helper()

	oldDB := dbstore.DB
	oldRedisEnabled := redis.RedisEnabled
	oldMemoryCacheEnabled := common.MemoryCacheEnabled
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(&userstore.User{}, &channelstore.Ability{}); err != nil {
		t.Fatalf("migrate sqlite test db: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
	redis.RedisEnabled = false
	common.MemoryCacheEnabled = false

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
		redis.RedisEnabled = oldRedisEnabled
		common.MemoryCacheEnabled = oldMemoryCacheEnabled
	})
}

func TestListModelsIncludesContextPricingOnlyModel(t *testing.T) {
	setupListModelsTestDB(t)
	gin.SetMode(gin.TestMode)

	if err := ratio.UpdateContextPricingByJSONString(`{
	  "context-priced-model": {
	    "enabled": true,
	    "tiers": [
	      {"min_tokens": 0, "model_ratio": 1, "completion_ratio": 2, "cache_ratio": 0.5, "create_cache_ratio": 1.25, "audio_ratio": 3, "audio_completion_ratio": 4}
	    ]
	  }
	}`); err != nil {
		t.Fatalf("UpdateContextPricingByJSONString returned error: %v", err)
	}
	t.Cleanup(func() {
		_ = ratio.UpdateContextPricingByJSONString("{}")
	})

	user := userstore.User{
		Id:          1,
		Username:    "list-models-user",
		Password:    "password123",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "List Models User",
		Group:       "paid-group",
		AffCode:     "list-models-aff",
	}
	if err := dbstore.DB.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	priority := int64(0)
	ability := channelstore.Ability{
		Group:     "paid-group",
		Model:     "context-priced-model",
		ChannelId: 1,
		Enabled:   true,
		Priority:  &priority,
	}
	if err := dbstore.DB.Create(&ability).Error; err != nil {
		t.Fatalf("create ability: %v", err)
	}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Set("id", user.Id)

	ListModels(c, constant.ChannelTypeOpenAI)

	var response struct {
		Success bool                  `json:"success"`
		Data    []shared.OpenAIModels `json:"data"`
	}
	if err := jsonx.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !response.Success {
		t.Fatalf("ListModels success = false, response = %s", recorder.Body.String())
	}
	if len(response.Data) != 1 || response.Data[0].Id != "context-priced-model" {
		t.Fatalf("ListModels data = %+v, want context-priced-model", response.Data)
	}
}
