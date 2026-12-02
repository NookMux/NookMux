package optionstore_test

import (
	"testing"

	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 在当前库上，配置项的取值不合法定义时：加载不中断、返回成功，失败原因记入系统错误日志，取值合法的配置项照常加载。
func TestLiveInitOptionMapRecordsInvalidOptionValueAsError(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	seedInvalidOptionRows(t)
	assertInvalidOptionValueLoggedAsError(t)
}
