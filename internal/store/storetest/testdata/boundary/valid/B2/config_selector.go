package sample

import (
	"crypto/tls"
)

// 包名限定的选择器是别的包里的标识符，不是句柄内嵌的 GORM 配置。
var _ = tls.Config{MinVersion: tls.VersionTLS12}
