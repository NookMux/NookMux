// path: internal/httpapi/controller/testsupport/live.go
package sample

import (
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// testsupport 自己可以导入 storetest。
func liveTarget() storetest.Target {
	return storetest.Target{}
}
