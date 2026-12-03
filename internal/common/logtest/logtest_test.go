package logtest_test

import (
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/gin-gonic/gin"
)

// TestCaptureSysWritersSeparatesLevels 系统日志与系统错误日志分别进入返回的两个缓冲区，子测试结束后
// 两个 writer 复原。
func TestCaptureSysWritersSeparatesLevels(t *testing.T) {
	previousWriter, previousErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter

	t.Run("截取", func(t *testing.T) {
		regular, failures := logtest.CaptureSysWriters(t)

		common.SysLog("regular line")
		common.SysError("failure line")

		logtest.AssertFailureLoggedAsError(t, regular, failures, "failure line")
		if strings.Contains(failures.String(), "regular line") {
			t.Errorf("普通日志进入了系统错误日志的缓冲区: %q", failures.String())
		}
	})

	t.Run("含有目标文本", func(t *testing.T) {
		_, failures := logtest.CaptureSysWriters(t)

		common.SysError("failure line")

		logtest.AssertSysErrorContains(t, failures, "failure line")
	})

	if gin.DefaultWriter != previousWriter || gin.DefaultErrorWriter != previousErrorWriter {
		t.Errorf("子测试结束后 writer 未复原：DefaultWriter 是原值 %v，DefaultErrorWriter 是原值 %v",
			gin.DefaultWriter == previousWriter, gin.DefaultErrorWriter == previousErrorWriter)
	}
}
