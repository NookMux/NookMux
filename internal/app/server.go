package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/app/webdist"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/logcleanup"
	"github.com/NookMux/NookMux/internal/httpapi/controller/channel"
	"github.com/NookMux/NookMux/internal/httpapi/middleware"
	"github.com/NookMux/NookMux/internal/httpapi/router"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/perfmetrics"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func Run() int {
	startTime := time.Now()

	err := Bootstrap()
	if err != nil {
		common.FatalLog("failed to initialize resources: " + err.Error())
		return 1
	}

	common.SysLog("NookMux " + common.Version + " started")
	// 暴露历史遗留或异常写入造成的负值余额存量，避免超卖问题静默存在
	dbstore.CheckNegativeQuotaBalances()
	if os.Getenv("GIN_MODE") != "debug" {
		gin.SetMode(gin.ReleaseMode)
	}
	if common.DebugEnabled {
		common.SysLog("running in debug mode")
	}

	defer func() {
		err := dbstore.CloseDB()
		if err != nil {
			common.FatalLog("failed to close database: " + err.Error())
		}
	}()

	if redis.RedisEnabled {
		// for compatibility with old versions
		common.MemoryCacheEnabled = true
	}
	if common.MemoryCacheEnabled {
		common.SysLog("memory cache enabled")
		common.SysLog(fmt.Sprintf("sync frequency: %d seconds", common.SyncFrequency))

		if err := warmChannelCache(); err != nil {
			common.FatalLog("failed to init channel cache: " + err.Error())
			return 1
		}

		go channelstore.SyncChannelCache(common.SyncFrequency)
	}

	if err := loadDynamicRatioCache(); err != nil {
		common.FatalLog(err.Error())
		return 1
	}

	// 动态倍率缓存同步
	go channelstore.SyncDynamicRatioCache(common.SyncFrequency)

	// 设置获取 relay 并发数的函数指针
	common.GetActiveConnectionsFunc = middleware.GetActiveConnectionCount

	// 热更新配置
	go optionstore.SyncOptions(common.SyncFrequency)

	// 数据看板
	go usedatastore.UpdateQuotaData()

	// 模型性能指标落库与保留清理
	go perfmetricsstore.UpdatePerfMetrics()

	// 日志自动清理
	go logcleanup.StartWorker()

	if os.Getenv("CHANNEL_UPDATE_FREQUENCY") != "" {
		frequency, err := strconv.Atoi(os.Getenv("CHANNEL_UPDATE_FREQUENCY"))
		if err != nil {
			common.FatalLog("failed to parse CHANNEL_UPDATE_FREQUENCY: " + err.Error())
		}
		go channelcontroller.AutomaticallyUpdateChannels(frequency)
	}

	go channelcontroller.AutomaticallyTestChannels()

	if os.Getenv("BATCH_UPDATE_ENABLED") == "true" {
		common.BatchUpdateEnabled = true
		common.SysLog("batch update enabled with interval " + strconv.Itoa(common.BatchUpdateInterval) + "s")
		dbstore.InitBatchUpdater()
	}

	if os.Getenv("ENABLE_PPROF") == "true" {
		go runtime.EnablePprofServer()
		go runtime.Monitor()
		common.SysLog("pprof enabled")
	}

	err = runtime.StartPyroScope()
	if err != nil {
		common.SysError(fmt.Sprintf("start pyroscope error : %v", err))
	}

	// Initialize HTTP server
	server := gin.New()
	server.Use(gin.CustomRecovery(func(c *gin.Context, err any) {
		common.SysLog(fmt.Sprintf("panic detected: %v", err))
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": i18n.T(c, i18n.MsgInternalPanicError, map[string]any{"Error": fmt.Sprintf("%v", err)}),
				"type":    "nookmux_panic",
			},
		})
	}))
	server.Use(middleware.ForwardedHeaderIgnoredHint(security.SetupGinTrustedProxies(server)))
	// This will cause SSE not to work!!!
	//server.Use(gzip.Gzip(gzip.DefaultCompression))
	server.Use(middleware.RequestId())
	middleware.SetUpLogger(server)
	// Initialize session store
	store := cookie.NewStore([]byte(common.SessionSecret))
	store.Options(sessions.Options{
		Path:     "/",
		MaxAge:   2592000, // 30 days
		HttpOnly: true,
		// HTTPS 部署必须启用 COOKIE_SECURE，防止 30 天长期会话 cookie 经明文 HTTP 信道泄露
		Secure:   common.GetEnvOrDefaultBool("COOKIE_SECURE", false),
		SameSite: http.SameSiteStrictMode,
	})
	server.Use(sessions.Sessions("session", store))

	indexPage := InjectUmamiAnalytics(webdist.IndexPage)
	indexPage = InjectGoogleAnalytics(indexPage)

	// 设置路由
	router.SetRouter(server, router.WebAssets{
		BuildFS:   webdist.BuildFS,
		IndexPage: indexPage,
	})
	port := os.Getenv("PORT")
	if port == "" {
		port = strconv.Itoa(*Port)
	}

	// Log startup success message
	common.LogStartupSuccess(startTime, port)

	srv := &http.Server{Addr: ":" + port, Handler: server}
	serveErr := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	common.SysLog("press Ctrl+C to stop the server")
	select {
	case err := <-serveErr:
		common.FatalLog("failed to start HTTP server: " + err.Error())
		return 1
	case <-quit:
		common.SysLog("received exit signal, shutting down gracefully")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		common.SysError("HTTP server shutdown: " + err.Error())
	}
	// 流量停止后把批量暂存的统计增量（已用额度、请求计数）落库，
	// 避免退出时丢失窗口内的数据。
	dbstore.FlushBatchUpdates()
	// 性能指标热桶在停机前整体落库，避免退出丢失窗口内的采样。
	perfmetricsstore.FlushPerfMetrics()

	return 0
}

// loadDynamicRatioCache 启动时按数据库加载动态倍率缓存。读库出错时返回带着原因的错误：此时缓存
// 与数据库不一致，按缓存算出的倍率可能不是管理员配置的取值，进程不具备对外服务条件。
func loadDynamicRatioCache() error {
	if err := channelstore.InitDynamicRatioCache(); err != nil {
		return fmt.Errorf("failed to init dynamic ratio cache: %w", err)
	}
	return nil
}

// warmChannelCache 用数据库里的渠道与能力预热内存渠道缓存。构建出错、或构建过程 panic 后经
// FixAbility 重建渠道能力表仍出错，都把错误返回：此时缓存与数据库不一致，进程不具备对外服务条件。
func warmChannelCache() error {
	err, panicked := buildChannelCache()
	if panicked == nil {
		return err
	}
	common.SysLog(fmt.Sprintf("InitChannelCache panic: %v, rebuilding channel abilities", panicked))
	_, _, err = channelstore.FixAbility()
	return err
}

// buildChannelCache 构建内存渠道缓存，返回构建错误；构建过程 panic 时由 recovered 带回 panic 的值。
func buildChannelCache() (err error, recovered any) {
	defer func() {
		recovered = recover()
	}()
	err = channelstore.InitChannelCache()
	return
}
