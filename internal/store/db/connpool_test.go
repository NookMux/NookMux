package dbstore_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// errNoPool 表示测试用的连接池不提供连接池。
var errNoPool = errors.New("测试用的连接池不提供连接池")

// connOnlyPool 是只参照 dbstore.ConnPool 声明的连接池：它包住一条连接，语句都在这条连接上执行，给不出连接池。
type connOnlyPool struct {
	*sql.Conn
}

// GetDBConn 返回 errNoPool。
func (p *connOnlyPool) GetDBConn() (*sql.DB, error) {
	return nil, errNoPool
}

// BeginTx 在这条连接上开始一个事务，事务的连接池是 connOnlyTx；返回类型只用 dbstore.ConnPool 写出。
func (p *connOnlyPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (dbstore.ConnPool, error) {
	tx, err := p.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &connOnlyTx{Tx: tx}, nil
}

// connOnlyTx 是 connOnlyPool 开始的事务，同样给不出连接池。
type connOnlyTx struct {
	*sql.Tx
}

// GetDBConn 返回 errNoPool。
func (p *connOnlyTx) GetDBConn() (*sql.DB, error) {
	return nil, errNoPool
}

// 只参照 dbstore.ConnPool 声明的类型满足 GORM 的连接池接口、开始事务的接口与取连接池的接口：dbstore.ConnPool 与
// GORM 的连接池接口是同一个类型，不导入 GORM 的包照样能实现它。
var (
	_ gorm.ConnPool         = (dbstore.ConnPool)(nil)
	_ gorm.ConnPool         = (*connOnlyPool)(nil)
	_ gorm.ConnPoolBeginner = (*connOnlyPool)(nil)
	_ gorm.GetDBConnector   = (*connOnlyPool)(nil)
	_ gorm.ConnPool         = (dbstore.ConnPool)((*connOnlyTx)(nil))
	_ gorm.Tx               = (*connOnlyTx)(nil)
	_ gorm.GetDBConnector   = (*connOnlyTx)(nil)
)

// TestConnPoolAliasIsGormConnPool 是只参照 dbstore.ConnPool 声明的连接池交给句柄之后句柄上的 Transaction：事务在这个
// 连接池上开始，回调里的句柄的连接池是它返回的那一个，SQLDB 与 Connection 得到这个连接池给出的错误，Connection 的
// 函数不执行；回调里的语句在这条连接上执行，Transaction 返回时已经提交，连接池里的其它连接读得到。
func TestConnPoolAliasIsGormConnPool(t *testing.T) {
	handle := openSQLiteHandle(t)
	pool, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	defer conn.Close()
	session := handle.WithContext(context.Background()).DB
	pinned := &connOnlyPool{Conn: conn}
	session.Config.ConnPool, session.Statement.ConnPool = pinned, pinned
	bound := dbstore.NewHandle(session, dialect.SQLite)

	if got, err := bound.SQLDB(); !errors.Is(err, errNoPool) || got != nil {
		t.Errorf("句柄上的 SQLDB = %v, %v, want nil 与 errNoPool", got, err)
	}
	err = bound.Transaction(func(tx *dbstore.Handle) error {
		if got, err := tx.SQLDB(); !errors.Is(err, errNoPool) || got != nil {
			t.Errorf("Transaction 回调里的句柄上的 SQLDB = %v, %v, want nil 与 errNoPool", got, err)
		}
		called := false
		if err := tx.Connection(func(*gorm.DB) error { called = true; return nil }); !errors.Is(err, errNoPool) || called {
			t.Errorf("Transaction 回调里的句柄上的 Connection = %v（函数被执行 = %v）, want errNoPool、函数不执行", err, called)
		}
		return tx.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY)", clause.Table{Name: "alias_rows"}, clause.Column{Name: "id"}).Error
	})
	if err != nil {
		t.Fatalf("句柄上的 Transaction 失败: %v", err)
	}
	var tables int
	if err := pool.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'alias_rows'").Scan(&tables); err != nil {
		t.Fatalf("读取库里的表失败: %v", err)
	}
	if tables != 1 {
		t.Errorf("Transaction 返回之后表 alias_rows 的个数 = %d, want 1：事务没有提交", tables)
	}
}
