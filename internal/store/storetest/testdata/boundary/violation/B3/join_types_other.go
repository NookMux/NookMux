package sample

import (
	"strings"
	. "strings"

	"gorm.io/gorm/clause"
)

// 连接类型常量只认 clause 包的：别的包里同名的选择器按导入表解析后不属于 clause 包，点导入别的包
// 之后的裸名也不按名字归给 clause 包。仓库的依赖里没有导出 LeftJoin 的其它包，这里以 strings 包代替。
func otherPackage() {
	_ = clause.Join{Type: strings.LeftJoin, Table: clause.Table{Name: "owners"}} // want B3
}

func otherDotImport() {
	_ = clause.Join{Type: LeftJoin, Table: clause.Table{Name: "owners"}} // want B3
}
