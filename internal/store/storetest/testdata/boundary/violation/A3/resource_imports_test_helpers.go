// path: internal/store/token/token.go
package sample

import (
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport" // want A3
	"github.com/NookMux/NookMux/internal/store/storetest"                // want A3
)

var (
	_ = testsupport.NewAPIClient
	_ = storetest.Boot
)
