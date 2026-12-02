package sample

import (
	"errors"

	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
)

// 业务代码只经资源包与 dbstore 的白名单访问数据库，不导入 GORM 与驱动。
func loadUser(id int) error {
	_, err := user.GetUserById(id, false)
	if errors.Is(err, dbstore.ErrNotFound) {
		return nil
	}
	return err
}

func healthy() error {
	return dbstore.PingDB()
}
