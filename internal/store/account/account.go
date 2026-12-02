// Package accountstore 编排跨资源包的用户事务：一个事务里要同时改动用户行与它的登录凭据时，编排写在这里。
// 本包依赖各个资源包，资源包不得依赖本包。
package accountstore

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/NookMux/NookMux/internal/store/user"
)

// HardDeleteUserWithCredentials 在同一个事务里硬删除用户 id 及其全部登录凭据：API 令牌、Passkey 凭据、两步验证的
// 设置与备用码，最后删除用户行。任一步失败整体回滚，用户行与凭据一同消失，不留孤儿凭据。不触碰缓存，审计记录
// 与缓存失效由调用方在事务提交之后处理。
func HardDeleteUserWithCredentials(id int) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tokenstore.DeleteTokensByUserIdTx(tx, id); err != nil {
			return err
		}
		if err := passkeystore.DeletePasskeyByUserIDTx(tx, id); err != nil {
			return err
		}
		if err := twofastore.DeleteTwoFAByUserIdTx(tx, id); err != nil {
			return err
		}
		return userstore.HardDeleteUserByIdTx(tx, id)
	})
}
