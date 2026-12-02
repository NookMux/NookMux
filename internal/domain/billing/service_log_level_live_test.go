package billing

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	relaycommon "github.com/NookMux/NookMux/internal/relay/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 计费失败用例使用的用户与令牌。
const (
	billingFailureUserId   = 1
	billingFailureTokenId  = 1
	billingFailureTokenKey = "sk-billing-failure-token"
)

// errBillingSourceUnavailable 是扣费来源各个步骤的失败原因。
var errBillingSourceUnavailable = errors.New("billing source is unavailable")

// settledFunding 是已经结清的扣费来源：结算差额不再改动任何账户。
type settledFunding struct{}

func (settledFunding) Source() string       { return BillingSourceWallet }
func (settledFunding) PreConsume(int) error { return nil }
func (settledFunding) Settle(int) error     { return nil }
func (settledFunding) Refund() error        { return nil }

// failingFunding 是每个步骤都失败的扣费来源，预扣费之前先执行 beforePreConsume。
type failingFunding struct {
	beforePreConsume func()
}

func (failingFunding) Source() string { return BillingSourceWallet }
func (f failingFunding) PreConsume(int) error {
	f.beforePreConsume()
	return errBillingSourceUnavailable
}
func (failingFunding) Settle(int) error { return errBillingSourceUnavailable }
func (failingFunding) Refund() error    { return errBillingSourceUnavailable }

// newBillingFailureSession 走生产启动路径建好主库，写入一枚无限额度的令牌，返回绑定这枚令牌、尚未预扣费的
// 计费会话。令牌已用额度同步直写、不调整配额缓存，写入失败才会返回错误。
func newBillingFailureSession(t *testing.T) (*gin.Context, *BillingSession) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	previousBatchUpdateEnabled, previousRedisEnabled := common.BatchUpdateEnabled, redis.RedisEnabled
	common.BatchUpdateEnabled, redis.RedisEnabled = false, false
	t.Cleanup(func() {
		common.BatchUpdateEnabled, redis.RedisEnabled = previousBatchUpdateEnabled, previousRedisEnabled
	})
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(map[string]any{
		"user_id": billingFailureUserId, "key": billingFailureTokenKey, "name": "billing-failure",
		"status": common.TokenStatusEnabled, "expired_time": -1, "group": "default",
	}).Error; err != nil {
		t.Fatalf("写入令牌失败: %v", err)
	}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	session := &BillingSession{
		relayInfo: &relaycommon.RelayInfo{
			UserId: billingFailureUserId, TokenId: billingFailureTokenId, TokenKey: billingFailureTokenKey,
		},
	}
	return c, session
}

// closeBillingDatabase 关闭主库连接池：之后的读写都失败，错误为 sql: database is closed。
func closeBillingDatabase(t *testing.T) {
	t.Helper()

	pool, err := dbstore.DB.SQLDB()
	if err != nil {
		t.Fatalf("取出主库连接池失败: %v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("关闭主库连接池失败: %v", err)
	}
}

// TestLiveBillingSettleLogsTokenQuotaFailureAsError 结算时扣费来源已经结清，随后令牌已用额度的写入失败：错误返回给
// 调用方，写入失败的原因记入系统错误日志。
func TestLiveBillingSettleLogsTokenQuotaFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	_, session := newBillingFailureSession(t)
	session.funding = settledFunding{}
	closeBillingDatabase(t)

	err := session.Settle(5)

	require.Error(t, err, "令牌已用额度写入失败时结算应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, fmt.Sprintf(
		"error adjusting token quota after funding settled (userId=%d, tokenId=%d, delta=%d): %s",
		billingFailureUserId, billingFailureTokenId, 5, err.Error()))
}

// TestLiveBillingRefundLogsFailuresAsError 请求失败后返还预扣费：扣费来源的返还失败，令牌已用额度的回退也写入失败。
// 两处失败的原因都记入系统错误日志。
func TestLiveBillingRefundLogsFailuresAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	c, session := newBillingFailureSession(t)
	session.funding = failingFunding{}
	session.tokenConsumed = 5
	closeBillingDatabase(t)

	session.Refund(c)
	runtime.WaitRelayTasks()

	logtest.AssertFailureLoggedAsError(t, regular, failures, "error refunding billing source: "+errBillingSourceUnavailable.Error())
	logtest.AssertFailureLoggedAsError(t, regular, failures, "error refunding token quota: sql: database is closed")
}

// TestLiveBillingPreConsumeLogsRollbackFailureAsError 预扣费时令牌已用额度写入成功，扣费来源的预扣费失败，需要回退
// 令牌已用额度而回退写入失败：预扣费以错误结束，回退失败的原因连同扣费来源的失败原因记入系统错误日志。
func TestLiveBillingPreConsumeLogsRollbackFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	c, session := newBillingFailureSession(t)
	// 令牌已用额度写入成功之后数据库才开始失败
	session.funding = failingFunding{beforePreConsume: func() { closeBillingDatabase(t) }}

	apiErr := session.preConsume(c, 5)

	require.NotNil(t, apiErr, "扣费来源预扣费失败时预扣费应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, fmt.Sprintf(
		"error rolling back token quota (userId=%d, tokenId=%d, amount=%d, fundingErr=%s): sql: database is closed",
		billingFailureUserId, billingFailureTokenId, 5, errBillingSourceUnavailable))
}
