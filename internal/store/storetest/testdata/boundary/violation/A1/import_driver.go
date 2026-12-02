package sample

import (
	"database/sql"                                    // want A1
	"gitcode.com/opengauss/openGauss-connector-go-pq" // want A1
	"github.com/glebarez/sqlite"                      // want A1
	_ "github.com/go-sql-driver/mysql"                // want A1
	"github.com/godoes/gorm-dameng"                   // want A1
	"github.com/jackc/pgx/v5"                         // want A1
	"github.com/lib/pq"                               // want A1
	"gorm.io/driver/postgres"                         // want A1
	"gorm.io/gorm"                                    // want A1
	"gorm.io/gorm/clause"                             // want A1
	"modernc.org/sqlite"                              // want A1
)

var (
	_ = sql.ErrNoRows
	_ = sqlite.Open
)
