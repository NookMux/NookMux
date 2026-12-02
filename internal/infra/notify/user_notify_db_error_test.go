package notify_test

import (
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/notify"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// TestNotifyRootUserStopsOnRootLoadFailure 加载超级管理员失败时，根用户通知不发出，失败原因
// 记入系统日志。
func TestNotifyRootUserStopsOnRootLoadFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{})
	testsupport.SeedUser(t, "notify-root", map[string]any{"role": common.RoleRootUser})
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	notify.NotifyRootUser(shared.NotifyTypeChannelTest, "subject", "content")
	stop()
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("加载超级管理员失败后系统日志没有记录失败原因，日志: %s", logs.String())
	}
}
