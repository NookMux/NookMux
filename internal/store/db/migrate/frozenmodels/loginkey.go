// loginkey.go 是登录加密密钥模型 LoginEncryptionKey 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

type LoginEncryptionKey struct {
	ID            uint   `json:"-" gorm:"primaryKey"`
	Slot          string `json:"-" gorm:"type:varchar(32);not null;uniqueIndex"`
	PrivateKeyPEM string `json:"-" gorm:"type:text;not null"`
}
