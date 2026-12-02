package checkincontroller_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/config/operation"
	checkincontroller "github.com/NookMux/NookMux/internal/httpapi/controller/checkin"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	checkinstore "github.com/NookMux/NookMux/internal/store/checkin"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// openCheckinControllerStore 用 SQLite 准备签到接口用到的表，打开签到并把奖励固定下来。
func openCheckinControllerStore(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &checkinstore.Checkin{}, &userstore.User{}, &logstore.Log{})
	setting := operation.GetCheckinSetting()
	previous := *setting
	setting.Enabled, setting.MinQuota, setting.MaxQuota = true, 5000, 5000
	t.Cleanup(func() { *setting = previous })
}

// insertCheckinUser 以 map 行写入名为 username 的用户并返回主键。
func insertCheckinUser(t *testing.T, username string) int {
	t.Helper()

	row := map[string]any{"username": username, "password": "placeholder", "display_name": username, "quota": 0}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	var id int
	if err := dbstore.DB.Model(&userstore.User{}).Select("id").Where("username = ?", username).Row().Scan(&id); err != nil {
		t.Fatalf("读回用户主键失败: %v", err)
	}
	return id
}

// doCheckin 以用户 userID 的身份调用签到接口。
func doCheckin(t *testing.T, userID int) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, checkincontroller.DoCheckin, testsupport.Request{
		Method:  http.MethodPost,
		Pattern: "/api/user/self/checkin",
		Target:  "/api/user/self/checkin",
		Values:  map[string]any{"id": userID},
	})
}

// TestDoCheckinLogsUnexpectedErrors 签到遇到非预期错误——查询签到记录或写入签到记录出错——时响应
// 为失败，系统错误日志记下带原因的错误。并发重复签到与当天已签到属于预期内的结果：响应为失败，
// 提示同为「今天已签到」，不产生系统错误日志；签到成功时同样没有系统错误日志。
func TestDoCheckinLogsUnexpectedErrors(t *testing.T) {
	openCheckinControllerStore(t)
	logs := testsupport.CaptureSysError(t)

	t.Run("查询签到记录出错", func(t *testing.T) {
		userID := insertCheckinUser(t, "checkin-query-failure")
		stop := testsupport.FailReads(t, testsupport.TableOf("checkins"))
		defer stop()
		logs.Reset()

		testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinFailed)
		if text := logs.String(); !strings.Contains(text, testsupport.FaultError.Error()) {
			t.Errorf("查询签到记录出错时的系统错误日志 = %q, want 带着出错原因 %q", text, testsupport.FaultError)
		}
	})

	t.Run("写入签到记录出错", func(t *testing.T) {
		userID := insertCheckinUser(t, "checkin-create-failure")
		stop := testsupport.FailCreates(t, testsupport.TableOf("checkins"))
		defer stop()
		logs.Reset()

		testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinFailed)
		if text := logs.String(); !strings.Contains(text, testsupport.FaultError.Error()) {
			t.Errorf("写入签到记录出错时的系统错误日志 = %q, want 带着出错原因 %q", text, testsupport.FaultError)
		}
	})

	t.Run("并发重复签到", func(t *testing.T) {
		userID := insertCheckinUser(t, "checkin-duplicate")
		// 签到前的检查读出「今天还没有签到记录」之后，另一个请求抢先写入了当天的签到记录。
		stop := testsupport.AfterRead(t, testsupport.NthReadOf("checkins", 1), func() {
			row := map[string]any{
				"user_id":       userID,
				"checkin_date":  time.Now().Format("2006-01-02"),
				"quota_awarded": 1,
				"created_at":    time.Now().Unix(),
			}
			if err := dbstore.DB.Model(&checkinstore.Checkin{}).Create(row).Error; err != nil {
				t.Errorf("写入用户 %d 当天的签到记录失败: %v", userID, err)
			}
		})
		defer stop()
		logs.Reset()

		testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinAlreadyChecked)
		assertNoSysError(t, logs, "并发重复签到")
	})

	t.Run("当天已签到", func(t *testing.T) {
		userID := insertCheckinUser(t, "checkin-twice")
		testsupport.AssertAPISuccess(t, doCheckin(t, userID))
		logs.Reset()

		testsupport.AssertAPIFailure(t, doCheckin(t, userID), i18n.MsgCheckinAlreadyChecked)
		assertNoSysError(t, logs, "当天已签到")
	})
}

// assertNoSysError 断言系统错误日志为空。
func assertNoSysError(t *testing.T, logs *bytes.Buffer, scene string) {
	t.Helper()

	if text := logs.String(); text != "" {
		t.Errorf("%s时的系统错误日志 = %q, want 为空", scene, text)
	}
}
