package middleware

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupAuthAccessTokenTestDB(t *testing.T) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("init i18n: %v", err)
	}

	oldDB := dbstore.DB
	oldRedisEnabled := redis.RedisEnabled
	oldMemoryCacheEnabled := common.MemoryCacheEnabled

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(&userstore.User{}, &tokenstore.Token{}); err != nil {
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

func TestUserAuthRejectsEmptyBearerMatchingEmptyAccessToken(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	gin.SetMode(gin.TestMode)

	emptyAccessToken := ""
	rootUser := userstore.User{
		Id:          1,
		Username:    "root",
		Password:    "password123",
		Role:        common.RoleRootUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "Root User",
		AccessToken: &emptyAccessToken,
		Group:       "default",
		AffCode:     "auth-aff-root-empty",
	}
	if err := dbstore.DB.Create(&rootUser).Error; err != nil {
		t.Fatalf("create root user: %v", err)
	}

	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte("test-secret"))))
	router.GET("/protected", UserAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"id":      c.GetInt("id"),
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer ")
	req.Header.Set("New-Api-User", "1")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, req)

	if strings.Contains(recorder.Body.String(), `"id":1`) {
		t.Fatalf("empty bearer authenticated root user, response: %s", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "Access Token 无效") {
		t.Fatalf("expected invalid access token response, got: %s", recorder.Body.String())
	}
}

func TestUserAuthDoesNotUseCommonUserEmptyAccessTokenAsRoot(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	gin.SetMode(gin.TestMode)

	rootUser := userstore.User{
		Id:          1,
		Username:    "root",
		Password:    "password123",
		Role:        common.RoleRootUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "Root User",
		Group:       "default",
		AffCode:     "auth-aff-root",
	}
	emptyAccessToken := ""
	commonUser := userstore.User{
		Id:          2,
		Username:    "common",
		Password:    "password123",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "Common User",
		AccessToken: &emptyAccessToken,
		Group:       "default",
		AffCode:     "auth-aff-common",
	}
	if err := dbstore.DB.Create(&rootUser).Error; err != nil {
		t.Fatalf("create root user: %v", err)
	}
	if err := dbstore.DB.Create(&commonUser).Error; err != nil {
		t.Fatalf("create common user: %v", err)
	}

	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte("test-secret"))))
	router.GET("/protected", UserAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"id":      c.GetInt("id"),
			"role":    c.GetInt("role"),
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer ")
	req.Header.Set("New-Api-User", "1")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, req)

	if strings.Contains(recorder.Body.String(), `"id":1`) || strings.Contains(recorder.Body.String(), `"role":100`) {
		t.Fatalf("common user empty access token authenticated as root, response: %s", recorder.Body.String())
	}
}

func TestUserAuthHidesAccessTokenDatabaseErrors(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	gin.SetMode(gin.TestMode)

	accessToken := "management-token-db-error"
	user := userstore.User{
		Id:          1,
		Username:    "root",
		Password:    "password123",
		Role:        common.RoleRootUser,
		Status:      common.UserStatusEnabled,
		DisplayName: "Root User",
		AccessToken: &accessToken,
		Group:       "default",
		AffCode:     "auth-aff-root-db-error",
	}
	if err := dbstore.DB.Create(&user).Error; err != nil {
		t.Fatalf("create root user: %v", err)
	}
	sqlDB, err := dbstore.DB.SQLDB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sql db: %v", err)
	}

	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte("test-secret"))))
	router.GET("/protected", UserAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("New-Api-User", "1")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "数据库错误，请稍后重试") {
		t.Fatalf("expected generic database error, got: %s", body)
	}
	if strings.Contains(body, "Access Token 无效") {
		t.Fatalf("database error was reported as an invalid access token: %s", body)
	}
	if strings.Contains(body, "database") || strings.Contains(body, "sql: database is closed") {
		t.Fatalf("response leaked backend database details: %s", body)
	}
}

// 令牌认证读取令牌所属的用户：用户已不存在时按无效令牌回应，读取被数据库拒绝时回应数据库错误；两种响应都
// 不带出用户查不到或数据库返回的细节。
func TestTokenAuthHidesUserCacheErrors(t *testing.T) {
	assertTokenAuthHidesUserLookupDetails(t, TokenAuth, "/relay", "token-auth-hides")
}

// 只读令牌认证读取令牌所属的用户：用户已不存在时按无效令牌回应，读取被数据库拒绝时回应数据库错误；两种响应都
// 不带出用户查不到或数据库返回的细节。
func TestTokenAuthReadOnlyHidesUserCacheErrors(t *testing.T) {
	assertTokenAuthHidesUserLookupDetails(t, TokenAuthReadOnly, "/readonly", "token-auth-readonly-hides")
}

// assertTokenAuthHidesUserLookupDetails 经 auth 访问 path：令牌属于已不存在的用户时按无效令牌回应，读取令牌所属的
// 用户被数据库拒绝时回应通用的数据库错误；两种响应里都不带出用户查不到或数据库返回的原因。
func assertTokenAuthHidesUserLookupDetails(t *testing.T, auth func() func(c *gin.Context), path string, tag string) {
	t.Helper()

	setupAuthAccessTokenTestDB(t)
	gin.SetMode(gin.TestMode)

	ownedTokenKey, orphanTokenKey := tag+"-owned-token", tag+"-orphan-token"
	seedEnabledToken(t, testsupport.SeedUser(t, tag+"-owner", nil), ownedTokenKey)
	// 令牌属于库里不存在的用户。
	seedEnabledToken(t, 40400, orphanTokenKey)

	router := gin.New()
	router.GET(path, auth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	visit := func(key string) tokenAuthReply {
		t.Helper()

		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+key)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return decodeTokenAuthReply(t, recorder)
	}

	missing := visit(orphanTokenKey)
	if missing.status != http.StatusUnauthorized {
		t.Fatalf("用户不存在时的状态码 = %d, want %d（提示 %q）", missing.status, http.StatusUnauthorized, missing.message)
	}
	if !strings.Contains(missing.message, "无效的令牌") {
		t.Fatalf("用户不存在时应按无效令牌回应，得到: %q", missing.message)
	}
	if strings.Contains(missing.message, "record not found") || strings.Contains(missing.message, "404") {
		t.Fatalf("用户不存在时的响应带出了用户查不到的细节: %q", missing.message)
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	failed := visit(ownedTokenKey)
	stop()
	if failed.status != http.StatusInternalServerError {
		t.Fatalf("读取用户被拒绝时的状态码 = %d, want %d（提示 %q）", failed.status, http.StatusInternalServerError, failed.message)
	}
	if !strings.Contains(failed.message, "数据库错误，请稍后重试") {
		t.Fatalf("读取用户被拒绝时应回应通用的数据库错误，得到: %q", failed.message)
	}
	if strings.Contains(failed.message, testsupport.FaultError.Error()) {
		t.Fatalf("读取用户被拒绝时的响应带出了数据库返回的原因: %q", failed.message)
	}
}

func TestSecureVerificationRejectsTimestampWithoutMatchingUser(t *testing.T) {
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte("test-secret"))))
	router.GET("/protected",
		func(c *gin.Context) {
			c.Set("id", 1)
			session := sessions.Default(c)
			session.Set(SecureVerificationSessionKey, time.Now().Unix())
			if err := session.Save(); err != nil {
				t.Fatalf("save session: %v", err)
			}
			c.Next()
		},
		SecureVerificationRequired(),
		func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"success": true})
		},
	)

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, req)

	body := recorder.Body.String()
	if strings.Contains(body, `"success":true`) {
		t.Fatalf("secure verification accepted timestamp without user binding: %s", body)
	}
	if !strings.Contains(body, "VERIFICATION_INVALID") {
		t.Fatalf("expected invalid verification response, got: %s", body)
	}
}
