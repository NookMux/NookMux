package modelcontroller_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	modelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/model"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
)

// openUserModelsTestDB 用 SQLite 准备模型清单接口用到的表。
func openUserModelsTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &channelstore.Channel{}, &channelstore.Ability{})
}

// useAutoGroups 把自动分组设为 groups，测试结束后复原。
func useAutoGroups(t *testing.T, groups ...string) {
	t.Helper()

	previous := config.AutoGroups2JsonString()
	encoded, err := jsonx.Marshal(groups)
	if err != nil {
		t.Fatalf("编码自动分组 %v 失败: %v", groups, err)
	}
	if err := config.UpdateAutoGroupsByJsonString(string(encoded)); err != nil {
		t.Fatalf("设置自动分组 %v 失败: %v", groups, err)
	}
	t.Cleanup(func() {
		if err := config.UpdateAutoGroupsByJsonString(previous); err != nil {
			t.Errorf("复原自动分组失败: %v", err)
		}
	})
}

// listUserModels 以用户 userID 请求 OpenAI 形态的模型清单；tokenGroup 为空表示令牌固定使用用户
// 分组，为 auto 时按自动分组逐组取启用模型。
func listUserModels(t *testing.T, userID int, tokenGroup string) testsupport.APIResponse {
	t.Helper()

	values := map[string]any{"id": userID}
	if tokenGroup != "" {
		values[string(common.ContextKeyTokenGroup)] = tokenGroup
	}
	return testsupport.Call(t, func(c *gin.Context) {
		modelcontroller.ListModels(c, constant.ChannelTypeOpenAI)
	}, testsupport.Request{Method: http.MethodGet, Pattern: "/v1/models", Target: "/v1/models", Values: values})
}

// assertUserModelsRequestStopsOnReadFailure 读取渠道能力失败时，用户的模型清单接口以数据库错误结束并记
// 系统错误日志，不把读不到的模型当成没有模型；令牌固定分组与 auto 分组两条路径一致。
func assertUserModelsRequestStopsOnReadFailure(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "user-models", nil)
	seedAbilityOfModel(t, "user-models-channel", "user-model", true)
	useAutoGroups(t, "default")

	for _, tokenGroup := range []string{"", "auto"} {
		name := "令牌固定分组"
		if tokenGroup != "" {
			name = "auto 分组"
		}
		t.Run(name, func(t *testing.T) {
			logs := testsupport.CaptureSysError(t)
			stop := testsupport.FailReads(t, testsupport.TableOf("abilities"))
			got := listUserModels(t, userID, tokenGroup)
			stop()

			testsupport.AssertAPIFailure(t, got, i18n.MsgDatabaseError)
			if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
				t.Errorf("读取渠道能力失败时的系统日志 = %q, want 含 %q", logs.String(), testsupport.FaultError.Error())
			}
		})
	}
}

func TestUserModelsRequestStopsOnReadFailure(t *testing.T) {
	openUserModelsTestDB(t)
	assertUserModelsRequestStopsOnReadFailure(t)
}
