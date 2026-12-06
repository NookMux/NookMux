package storetest

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// phaseTwoMigrationsTable 是阶段 2 发布时在各数据库上建系统表 schema_migrations 的语句，键是数据库种类；
// PostgreSQL、openGauss 与金仓共用一份。
var phaseTwoMigrationsTable = map[dialect.Kind]string{
	dialect.SQLite:     "CREATE TABLE schema_migrations (\n\ttrack TEXT NOT NULL,\n\tversion INTEGER NOT NULL,\n\tname TEXT NOT NULL,\n\tchecksum TEXT NOT NULL,\n\trollback_safe BOOLEAN NOT NULL,\n\tapplied_at INTEGER NOT NULL,\n\texecution_ms INTEGER NOT NULL,\n\tPRIMARY KEY (track, version)\n)",
	dialect.MySQL:      "CREATE TABLE schema_migrations (\n\ttrack VARCHAR(16) NOT NULL,\n\tversion BIGINT NOT NULL,\n\tname VARCHAR(255) NOT NULL,\n\tchecksum VARCHAR(64) NOT NULL,\n\trollback_safe TINYINT(1) NOT NULL,\n\tapplied_at BIGINT NOT NULL,\n\texecution_ms BIGINT NOT NULL,\n\tPRIMARY KEY (track, version)\n)",
	dialect.PostgreSQL: "CREATE TABLE schema_migrations (\n\ttrack VARCHAR(16) NOT NULL,\n\tversion BIGINT NOT NULL,\n\tname VARCHAR(255) NOT NULL,\n\tchecksum VARCHAR(64) NOT NULL,\n\trollback_safe BOOLEAN NOT NULL,\n\tapplied_at BIGINT NOT NULL,\n\texecution_ms BIGINT NOT NULL,\n\tPRIMARY KEY (track, version)\n)",
	dialect.Dameng:     "CREATE TABLE schema_migrations (\n\ttrack VARCHAR(16) NOT NULL,\n\tversion BIGINT NOT NULL,\n\tname VARCHAR(255) NOT NULL,\n\tchecksum VARCHAR(64) NOT NULL,\n\trollback_safe BIT NOT NULL,\n\tapplied_at BIGINT NOT NULL,\n\texecution_ms BIGINT NOT NULL,\n\tPRIMARY KEY (track, version)\n)",
}

// PhaseTwoMigrationsTableDDL 给出阶段 2 发布时在 kind 这个数据库上建系统表 schema_migrations 的语句：七个列，没有
// state 列，标识符不加引号。真实库用例用它把库里的系统表换成阶段 2 的结构，验证启动时执行器把它升级到当前的结构。
func PhaseTwoMigrationsTableDDL(kind dialect.Kind) string {
	d, err := dialect.For(kind)
	if err != nil {
		panic(fmt.Sprintf("storetest: 不支持的数据库种类 %q: %v", string(kind), err))
	}
	if d.Family() == dialect.FamilyPostgreSQL {
		kind = dialect.PostgreSQL
	}
	ddl, ok := phaseTwoMigrationsTable[kind]
	if !ok {
		panic(fmt.Sprintf("storetest: 没有阶段 2 在 %s 上建系统表的语句", kind))
	}
	return ddl
}
