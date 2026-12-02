package sample

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// clause.Table 的 Raw 与 clause.Column 的 Raw 同一判定：只能不写或为字面量 false。
const rawTable = true

var rawTableByDefault = true

func tableLiterals(raw bool) {
	_ = clause.Table{Name: "rows", Raw: true}                       // want B3
	_ = clause.Table{Name: "rows", Raw: rawTable}                   // want B3
	_ = clause.Table{Name: "rows", Raw: rawTableByDefault}          // want B3
	_ = clause.Table{Name: "rows", Raw: raw}                        // want B3
	_ = []clause.Table{{Name: "rows"}, {Name: "owners", Raw: true}} // want B3
	_ = clause.Table{"rows", "", true}                              // want B3
}

// clause.Join 的 Type、clause.Locking 的 Strength 与 Options 是原样写出的 SQL 文本：只能是字符串
// 字面量或包级字符串常量，并受文本规则约束。Join 的 Type 另允许 clause 包的连接类型常量本身，Locking 的
// Strength 另允许 clause 包的锁强度常量本身，写成包级常量、变量、形参与类型转换时不认。
const leftOuter = clause.LeftJoin

var leftByDefault = clause.LeftJoin

const updateLock = clause.LockingStrengthUpdate

func sqlFields(h *dbstore.Handle, joinType clause.JoinType, strength, options string) error {
	var rows []int
	_ = clause.Join{Type: "LEFT JOIN `owners`"}                                                                  // want B3
	_ = clause.Join{Type: joinType, Table: clause.Table{Name: "owners"}}                                         // want B3
	_ = clause.Join{Type: leftOuter, Table: clause.Table{Name: "owners"}}                                        // want B3
	_ = clause.Join{Type: leftByDefault, Table: clause.Table{Name: "owners"}}                                    // want B3
	_ = clause.Join{Type: clause.JoinType(fmt.Sprintf("LEFT JOIN %s", "owners"))}                                // want B3
	_ = clause.Locking{Strength: "UPDATE OF `rows`"}                                                             // want B3
	_ = clause.Locking{Strength: strength}                                                                       // want B3
	_ = clause.Locking{Strength: updateLock}                                                                     // want B3
	_ = clause.Locking{Strength: "UPDATE", Options: options}                                                     // want B3
	return h.Clauses(clause.Join{Type: "LEFT JOIN owners ON owners.id = rows.owner_id || ''"}).Find(&rows).Error // want B3
}
