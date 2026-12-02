package sample

import (
	"errors"

	"github.com/NookMux/NookMux/internal/store/db"
)

type endpoint struct {
	DB   int
	Open bool
}

// 白名单里的标识符照常引用；同名的局部变量与结构体字段不是 dbstore 的标识符。
func whitelist(err error) (endpoint, error) {
	if errors.Is(err, dbstore.ErrNotFound) || dbstore.IsUniqueViolation(err) {
		return endpoint{}, dbstore.ErrDatabase
	}
	if err := dbstore.PingDB(); err != nil {
		return endpoint{}, err
	}
	dbstore.InitBatchUpdater()
	if err := dbstore.FlushBatchUpdates(); err != nil {
		return endpoint{}, err
	}
	if err := dbstore.CheckNegativeQuotaBalances(); err != nil {
		return endpoint{}, err
	}
	_ = dbstore.MainKind()
	_ = dbstore.ErrMissingWhereClause
	_ = dbstore.ErrUserEmptyCredentials
	DB := endpoint{DB: 1}
	DB.Open = dbstore.CloseDB() == nil
	return DB, nil
}

// 形参与包名同名：函数体里的这个名字指向形参，不是 dbstore 的标识符。
func paramNamedDBStore(dbstore endpoint) endpoint {
	dbstore.DB++
	dbstore.Open = true
	return dbstore
}
