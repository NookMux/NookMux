package sample

import (
	"database/sql"                                         // want B1
	"github.com/NookMux/NookMux/internal/infra/db"         // want A4 B1
	"github.com/NookMux/NookMux/internal/store/account"    // want B1
	"github.com/NookMux/NookMux/internal/store/db/migrate" // want B1
	"github.com/glebarez/sqlite"                           // want B1
	"gorm.io/driver/mysql"                                 // want B1
	"gorm.io/gorm/schema"                                  // want B1
)

var (
	_ = sql.ErrNoRows
	_ = db.SQLitePath
	_ = migrate.InitDB
	_ = schema.NamingStrategy{}
)
