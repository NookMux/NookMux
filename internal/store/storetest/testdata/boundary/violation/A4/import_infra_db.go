package sample

import (
	"github.com/NookMux/NookMux/internal/infra/db"     // want A4
	"github.com/NookMux/NookMux/internal/infra/db/dsn" // want A4
)

var _ = db.SQLitePath
