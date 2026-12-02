package usercontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
)

// 在当前库上，变更用户之后用户缓存只失效一次，此外不刷新也不按增量维护；仍在库里的令牌，它的缓存也只失效一次。
func TestLiveUserChangesInvalidateCachesOnce(t *testing.T) {
	bootUserDBErrorStore(t)
	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	assertUserChangesInvalidateCachesOnce(t)
}
