package dbstore

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// captureSysWriters 把 common.SysLog 与 common.SysError 的输出分别接到返回的两个缓冲区，测试结束后复原。
func captureSysWriters(t *testing.T) (regular *bytes.Buffer, failures *bytes.Buffer) {
	t.Helper()

	previousWriter, previousErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	regular, failures = &bytes.Buffer{}, &bytes.Buffer{}
	gin.DefaultWriter, gin.DefaultErrorWriter = regular, failures
	t.Cleanup(func() { gin.DefaultWriter, gin.DefaultErrorWriter = previousWriter, previousErrorWriter })
	return regular, failures
}

// TestBatchUpdateRecordsTokenQuotaFlushFailureAsError 令牌已用额度的批量落库失败时，失败原因带着出错的原因记入系统
// 错误日志，普通日志里没有这条失败原因。
func TestBatchUpdateRecordsTokenQuotaFlushFailureAsError(t *testing.T) {
	flushErr := errors.New("注入的落库错误")
	batchFlushersMutex.Lock()
	previous := batchFlushers
	batchFlushers = BatchFlushers{TokenUsedQuota: func(id int, value int) error { return flushErr }}
	batchFlushersMutex.Unlock()
	t.Cleanup(func() {
		batchFlushersMutex.Lock()
		batchFlushers = previous
		batchFlushersMutex.Unlock()
	})
	ResetBatchUpdateStores()
	t.Cleanup(ResetBatchUpdateStores)
	AddNewRecord(BatchUpdateTypeTokenUsedQuota, 7, 3)
	regular, failures := captureSysWriters(t)

	BatchUpdate()

	want := "failed to batch update token used quota: " + flushErr.Error()
	if !strings.Contains(failures.String(), want) {
		t.Errorf("批量落库失败的原因应记入系统错误日志，want 含 %q，得到: %q", want, failures.String())
	}
	if strings.Contains(regular.String(), "failed to batch update") {
		t.Errorf("失败原因不应只记在普通日志里，普通日志: %q", regular.String())
	}
}
