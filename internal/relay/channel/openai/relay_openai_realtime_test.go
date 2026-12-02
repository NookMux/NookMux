package openai

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/tokenizer"
	relaycommon "github.com/NookMux/NookMux/internal/relay/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
)

// openRealtimeTestDB 用临时文件上的 SQLite 库替换主库与日志库句柄，建出用户表并关闭 Redis；
// 测试结束时关闭连接并复原各句柄与开关。
func openRealtimeTestDB(t *testing.T) {
	t.Helper()

	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	previousRedis := redis.RedisEnabled
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "realtime.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := db.AutoMigrate(&userstore.User{}); err != nil {
		t.Fatalf("迁移 SQLite 测试库失败: %v", err)
	}
	handle := dbstore.NewHandle(db, dialect.SQLite)
	dbstore.DB, dbstore.LOG_DB = handle, handle
	redis.RedisEnabled = false

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB
		redis.RedisEnabled = previousRedis
	})
}

// captureErrorLog 把系统错误日志的输出接到返回的缓冲区，测试结束后复原。
func captureErrorLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// newRealtimePeer 起一个 WebSocket 端点：接入的连接交给 serve，同时经 accepted 送出服务端一侧的连接。
// 返回供拨号的地址，测试结束后关闭端点。
func newRealtimePeer(t *testing.T, serve func(conn *websocket.Conn)) (dialURL string, accepted <-chan *websocket.Conn) {
	t.Helper()

	peers := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		peers <- conn
		serve(conn)
	}))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http"), peers
}

// dialRealtime 连接 WebSocket 端点，测试结束后关闭连接。
func dialRealtime(t *testing.T, dialURL string) *websocket.Conn {
	t.Helper()

	conn, _, err := websocket.DefaultDialer.Dial(dialURL, nil)
	if err != nil {
		t.Fatalf("连接 %s 失败: %v", dialURL, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// closeAsPeer 以正常关闭码断开连接。
func closeAsPeer(conn *websocket.Conn) {
	_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	_ = conn.Close()
}

// TestOpenaiRealtimeHandlerLogsUsageLeftUncharged 会话结束时剩余的用量扣费失败：系统错误日志记下
// 用户、令牌、渠道、模型、用量与数据库返回的错误，处理器的返回值与用量统计不变。
func TestOpenaiRealtimeHandlerLogsUsageLeftUncharged(t *testing.T) {
	openRealtimeTestDB(t)

	// 读取用户额度失败，会话结束时的用量无法扣费
	if err := dbstore.DB.Migrator().DropTable(&userstore.User{}); err != nil {
		t.Fatalf("删除用户表失败: %v", err)
	}
	assertRealtimeUsageLeftUncharged(t, "no such table: users")
}

// assertRealtimeUsageLeftUncharged 运行一次实时会话并断言：会话结束时剩余用量的扣费失败不改变
// 处理器的返回值与用量统计，系统错误日志记下用户、令牌、渠道、模型、用量与错误详情。
// 错误详情因数据库而异：wantDetail 非空时要求日志含它，为空时只要求日志记下了错误详情。
func assertRealtimeUsageLeftUncharged(t *testing.T, wantDetail string) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	logs := captureErrorLog(t)

	// 客户端一侧只接收转发的事件；上游发来一段文本增量后以正常关闭码断开
	clientURL, clientAccepted := newRealtimePeer(t, func(conn *websocket.Conn) {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	const delta = "The quick brown fox jumps over the lazy dog."
	targetURL, _ := newRealtimePeer(t, func(conn *websocket.Conn) {
		defer conn.Close()
		if err := conn.WriteMessage(websocket.TextMessage, []byte("{\"type\":\"response.audio_transcript.delta\",\"delta\":\""+delta+"\"}")); err != nil {
			return
		}
		closeAsPeer(conn)
	})
	clientConn := dialRealtime(t, clientURL)
	targetConn := dialRealtime(t, targetURL)
	clientPeer := <-clientAccepted
	t.Cleanup(func() { closeAsPeer(clientPeer) })

	const model = "realtime-probe"
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	info := &relaycommon.RelayInfo{
		UserId:          42,
		TokenId:         7,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: 3, UpstreamModelName: model},
		OriginModelName: model,
		ClientWs:        clientConn,
		TargetWs:        targetConn,
	}
	httpapi.SetContextKey(c, common.ContextKeyChannelId, 3)

	apiErr, usage := OpenaiRealtimeHandler(c, info)

	if apiErr != nil {
		t.Fatalf("OpenaiRealtimeHandler 返回错误: %v", apiErr)
	}
	wantTokens := tokenizer.CountTextToken(delta, model)
	if usage == nil || usage.TotalTokens != wantTokens || usage.OutputTokens != wantTokens || usage.InputTokens != 0 {
		t.Fatalf("返回的用量 = %+v, want 输出 %d 个 token、无输入", usage, wantTokens)
	}

	entry := logs.String()
	for _, want := range []string{
		"realtime usage was not charged",
		"userId=42", "tokenId=7", "channelId=3", "model=" + model,
		"totalTokens=" + strconv.Itoa(wantTokens), "inputTokens=0", "outputTokens=" + strconv.Itoa(wantTokens),
		"inputDetails={text:0 audio:0 cached:0}", "outputDetails={text:" + strconv.Itoa(wantTokens) + " audio:0}",
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("系统错误日志缺少 %q，日志：\n%s", want, entry)
		}
	}

	// 错误详情跟在用量之后，每条日志一行
	firstEntry, _, _ := strings.Cut(entry, "\n")
	_, after, found := strings.Cut(firstEntry, "outputDetails={text:"+strconv.Itoa(wantTokens)+" audio:0}: ")
	if !found {
		t.Fatalf("系统错误日志里找不到错误详情的位置，日志：\n%s", entry)
	}
	detail := strings.TrimSpace(after)
	if wantDetail != "" && !strings.Contains(detail, wantDetail) {
		t.Errorf("错误详情 = %q, want 含 %q", detail, wantDetail)
	}
	if wantDetail == "" && detail == "" {
		t.Errorf("系统错误日志没有记下错误详情，日志：\n%s", entry)
	}
	t.Logf("扣费失败的错误详情: %s", detail)
}
