package sample

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type model struct {
	gorm.DeletedAt
	Name string
}

func condition() clause.Expression {
	return clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}
}
