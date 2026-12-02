package oauthcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/gin-gonic/gin"
)

func TestLiveOAuthEmailMergeStopsOnCountFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthEmailMergeStopsOnCountFailure(t)
}

func TestLiveOAuthLoginStopsOnInviterLookupFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginStopsOnInviterLookupFailure(t)
}

func TestLiveOAuthLoginStopsOnBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginStopsOnBindingCheckFailure(t)
}

func TestLiveOAuthLoginReportsBoundUserLoadFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginReportsBoundUserLoadFailure(t)
}

func TestLiveOAuthLoginReportsDeletedBoundUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginReportsDeletedBoundUser(t)
}

func TestLiveOAuthLoginStopsOnEmailOccupationCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginStopsOnEmailOccupationCheckFailure(t)
}

func TestLiveOAuthLoginStopsOnEmailLoadFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthLoginStopsOnEmailLoadFailure(t)
}

func TestLiveOAuthMergeStopsOnSecondBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthMergeStopsOnSecondBindingCheckFailure(t)
}

func TestLiveOAuthBindStopsOnBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertOAuthBindStopsOnBindingCheckFailure(t)
}
