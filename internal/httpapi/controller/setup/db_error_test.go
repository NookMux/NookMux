package setupcontroller_test

import (
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	setupcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/setup"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// countSetupRows 数出 model 所指表的行数。
func countSetupRows(t *testing.T, model any) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(model).Count(&count).Error; err != nil {
		t.Fatalf("统计 %T 的行数失败: %v", model, err)
	}
	return count
}

// assertSetupStopsOnRootCheckFailure 探测超级管理员是否存在的查询出错时，安装页与安装接口返回
// 数据库错误，不创建超级管理员、不写初始化记录、系统仍是未初始化；查询正常时照常初始化。
// 系统未初始化时安装页给出的数据库类型是 wantDatabaseType，即主库所在数据库的种类。
func assertSetupStopsOnRootCheckFailure(t *testing.T, wantDatabaseType string) {
	t.Helper()

	previous := shared.Setup
	shared.Setup = false
	t.Cleanup(func() { shared.Setup = previous })

	page := testsupport.Request{Method: http.MethodGet, Target: "/api/setup"}
	install := testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/setup",
		Body:   `{"username":"setup-root","password":"password123","confirmPassword":"password123"}`,
	}

	// 根用户探测是两个接口各自对 users 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	pageFailed := testsupport.Call(t, setupcontroller.GetSetup, page)
	stop()
	testsupport.AssertAPIFailure(t, pageFailed, i18n.MsgDatabaseError)

	stop = testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	installFailed := testsupport.Call(t, setupcontroller.PostSetup, install)
	stop()
	testsupport.AssertAPIFailure(t, installFailed, i18n.MsgDatabaseError)
	if shared.Setup {
		t.Error("根用户探测出错后系统被标记为已初始化")
	}
	if count := countSetupRows(t, &userstore.User{}); count != 0 {
		t.Errorf("根用户探测出错后仍创建出 %d 个用户，want 0 个", count)
	}
	if count := countSetupRows(t, &optionstore.Setup{}); count != 0 {
		t.Errorf("根用户探测出错后仍写入 %d 条初始化记录，want 0 条", count)
	}

	var pageData struct {
		Status       bool   `json:"status"`
		RootInit     bool   `json:"root_init"`
		DatabaseType string `json:"database_type"`
	}
	shown := testsupport.Call(t, setupcontroller.GetSetup, page)
	testsupport.AssertAPISuccess(t, shown)
	testsupport.DecodeData(t, shown, &pageData)
	if pageData.Status || pageData.RootInit {
		t.Errorf("尚未初始化时安装页 = %+v, want 未初始化且没有超级管理员", pageData)
	}
	if pageData.DatabaseType != wantDatabaseType {
		t.Errorf("安装页的数据库类型 = %q, want %q", pageData.DatabaseType, wantDatabaseType)
	}

	testsupport.AssertAPISuccess(t, testsupport.Call(t, setupcontroller.PostSetup, install))
	if !shared.Setup {
		t.Error("安装成功后系统仍是未初始化")
	}
	var roots int64
	if err := dbstore.DB.Model(&userstore.User{}).Where("role = ?", common.RoleRootUser).Count(&roots).Error; err != nil {
		t.Fatalf("统计超级管理员失败: %v", err)
	}
	if roots != 1 {
		t.Errorf("安装成功后超级管理员 = %d 个, want 1 个", roots)
	}
	if count := countSetupRows(t, &optionstore.Setup{}); count != 1 {
		t.Errorf("安装成功后初始化记录 = %d 条, want 1 条", count)
	}
}

func TestSetupStopsOnRootCheckFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &optionstore.Setup{}, &auditstore.AuditLog{})
	assertSetupStopsOnRootCheckFailure(t, "sqlite")
}
