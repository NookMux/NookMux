// option.go 是系统配置模型（Option、Setup）的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

type Option struct {
	Key string `json:"key" gorm:"primaryKey"`
	// Value 显式 text：存储 ModelRatio 等大型 JSON 配置，跨库均为无长度上限的
	// 大文本语义；省略类型声明时 DM8 会按方言默认建成 VARCHAR(8188 CHAR)，
	// 大型配置超过 8188 字符即写入失败。
	Value string `json:"value" gorm:"type:text"`
}

type Setup struct {
	ID            uint   `json:"id" gorm:"primaryKey"`
	Version       string `json:"version" gorm:"type:varchar(50);not null"`
	InitializedAt int64  `json:"initialized_at" gorm:"type:bigint;not null"`
}
