// Package frozenmodels 是阶段 2 发布时主库模型的结构副本：25 个主库模型（含 logs）与它们用到的自定义类型
// （ChannelInfo、JSONValue、LargeBlob，以及只被 gorm:"-" 字段引用的 BoundChannel）的字段、GORM 标签与
// TableName 方法，与发布时的模型逐字相同。
//
// # 对账迁移与这份副本
//
// 对账迁移（dbmigrate 里两条轨道的 reconcile_legacy）对这份副本执行 AutoMigrate，把旧版本程序建出的库带到
// 本阶段发布时的结构，之后存量库与全新库执行相同的后续版本。副本之后不再随模型改动：模型的后续改动由新的
// 迁移版本带到库里。
//
// 副本只带决定表结构的部分：落库的字段、GORM 标签、TableName 方法及其引用的表名常量，以及 GORM 解析模型时据以
// 确定列的数据类型的三个方法——LargeBlob 的 GormDataType 与 GormDBDataType 给出列在各数据库上的类型，ChannelInfo
// 的 Value 让 GORM 按它的返回类型记录 channel_info 列的数据类型。不导出的字段不落库，模型其余的行为方法也不
// 影响表结构，它们都不在副本里。
package frozenmodels

// Main 给出主库的 25 个模型（含 logs），先后顺序与 dbmigrate 里主库模型清单的顺序相同。
func Main() []any {
	return []any{
		&Channel{},
		&Ticket{},
		&TicketEntry{},
		&Token{},
		&User{},
		&PasskeyCredential{},
		&Option{},
		&Redemption{},
		&Ability{},
		&Log{},
		&LoginEncryptionKey{},
		&StoredMedia{},
		&TopUp{},
		&QuotaData{},
		&PerfMetric{},
		&Model{},
		&Vendor{},
		&PrefillGroup{},
		&Setup{},
		&TwoFA{},
		&TwoFABackupCode{},
		&Checkin{},
		&DynamicRatioRule{},
		&AuditLog{},
		&Voice{},
	}
}

// LogModels 给出日志库的模型：只有 logs 一张表，日志库轨道的对账迁移只对它执行 AutoMigrate。
func LogModels() []any {
	return []any{&Log{}}
}
