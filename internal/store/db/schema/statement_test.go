package dbschema

import "testing"

// TestLoadAcceptsStatements 是加载核对认识的各种语句在各自目录里的正样例：每条语句处在判断它操作的对象的
// 守卫之内，守卫的方向与语句一致。
func TestLoadAcceptsStatements(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		// 改表名：守卫判断旧名字的表。
		{"改表名", "postgres", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t RENAME TO t2\n{{- end }}")},
		{"SQLite 的改表名", "sqlite", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t RENAME TO t2\n{{- end }}")},
		{"MySQL 的 RENAME TABLE", "mysql", script("false", "{{- if hasTable \"t\"}}\nRENAME TABLE t TO t2\n{{- end }}")},
		{"达梦的 RENAME TABLE", "dameng", script("false", "{{- if hasTable \"t\"}}\nRENAME TABLE t TO t2\n{{- end }}")},
		// 改列名：守卫判断旧名字的列。
		{"改列名", "postgres", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}")},
		{"SQLite 的改列名", "sqlite", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}")},
		{"达梦的改列名", "dameng", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}")},
		{"MySQL 的 CHANGE COLUMN 改列名", "mysql", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t CHANGE COLUMN old new varchar(64) NOT NULL\n{{- end }}")},
		// 改列定义：针对这一列的四个比较至少一个。
		{"MySQL 的 MODIFY 按列类型判断", "mysql", script("false", "{{- if ne (columnType \"t\" \"c\") \"varchar(64)\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) NOT NULL DEFAULT 'x'\n{{- end }}")},
		{"MySQL 的 MODIFY 按可空性判断", "mysql", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t MODIFY COLUMN c int NOT NULL\n{{- end }}")},
		{"MySQL 的 MODIFY 按默认值判断", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"done\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) DEFAULT 'done'\n{{- end }}")},
		{"MySQL 的 MODIFY 按排序规则判断", "mysql", script("false", "{{- if ne (columnCollation \"t\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}")},
		{"MySQL 的 CHANGE COLUMN 改列定义", "mysql", script("false", "{{- if ne (columnType \"t\" \"c\") \"varchar(64)\"}}\nALTER TABLE t CHANGE COLUMN c c varchar(64) NOT NULL\n{{- end }}")},
		{"达梦的 MODIFY", "dameng", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t MODIFY c INT NOT NULL\n{{- end }}")},
		{"达梦的 MODIFY 改默认值", "dameng", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"done\"}}\nALTER TABLE t MODIFY c VARCHAR(64) DEFAULT 'done'\n{{- end }}")},
		// 加非空、去非空。
		{"加非空", "postgres", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}")},
		{"SQLite 的加非空", "sqlite", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}")},
		{"去非空", "postgres", script("true", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}")},
		{"SQLite 的去非空", "sqlite", script("true", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}")},
		// 加默认值、去默认值：去默认值的守卫判断列上有默认值。
		{"加默认值", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"done\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 'done'\n{{- end }}")},
		{"MySQL 的加默认值", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"1\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 1\n{{- end }}")},
		{"加默认值的语句里是 FALSE", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"false\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT FALSE\n{{- end }}")},
		{"MySQL 加默认值的语句里是空串", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"''\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT ''\n{{- end }}")},
		// 语句里的值在数据字典里的写法随数据库而不同（MySQL 把括号里的 CURRENT_TIMESTAMP 存成 now()，openGauss 把 -1
		// 存成 (-1)）：这类语句只核对守卫的函数与方向。
		{"加默认值的语句里是带类型转换的值", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"[]\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT '[]'::jsonb\n{{- end }}")},
		{"MySQL 加默认值的语句里是括号里的表达式", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"uuid()\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT (uuid())\n{{- end }}")},
		{"MySQL 加默认值的语句里是 TRUE", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"1\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT TRUE\n{{- end }}")},
		{"加默认值的语句里是负数", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"(-1)\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT -1\n{{- end }}")},
		{"去默认值", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}")},
		{"MySQL 的去默认值", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}")},
		{"达梦的去默认值", "dameng", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}")},
		// 加约束、删约束：约束显式命名。
		{"加检查约束", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"ck_t_c\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}")},
		{"加唯一约束", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"uk_t_c\")}}\nALTER TABLE t ADD CONSTRAINT uk_t_c UNIQUE (c)\n{{- end }}")},
		{"加外键", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"fk_t_u\")}}\nALTER TABLE t ADD CONSTRAINT fk_t_u FOREIGN KEY (u) REFERENCES u (id)\n{{- end }}")},
		{"加主键约束", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"pk_t\")}}\nALTER TABLE t ADD CONSTRAINT pk_t PRIMARY KEY (id)\n{{- end }}")},
		{"MySQL 的加检查约束", "mysql", script("false", "{{- if not (hasConstraint \"t\" \"ck_t_c\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}")},
		{"MySQL 的加外键", "mysql", script("false", "{{- if not (hasConstraint \"t\" \"fk_t_u\")}}\nALTER TABLE t ADD CONSTRAINT fk_t_u FOREIGN KEY (u) REFERENCES u (id)\n{{- end }}")},
		{"达梦的加外键", "dameng", script("false", "{{- if not (hasConstraint \"t\" \"fk_t_u\")}}\nALTER TABLE t ADD CONSTRAINT fk_t_u FOREIGN KEY (u) REFERENCES u (id)\n{{- end }}")},
		{"删约束", "postgres", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CONSTRAINT ck_t_c\n{{- end }}")},
		{"达梦的删约束", "dameng", script("false", "{{- if hasConstraint \"t\" \"fk_t_u\"}}\nALTER TABLE t DROP CONSTRAINT fk_t_u\n{{- end }}")},
		{"MySQL 的 DROP CHECK", "mysql", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CHECK ck_t_c\n{{- end }}")},
		{"MySQL 的 DROP FOREIGN KEY", "mysql", script("false", "{{- if hasConstraint \"t\" \"fk_t_u\"}}\nALTER TABLE t DROP FOREIGN KEY fk_t_u\n{{- end }}")},
		// 改主键约束名。
		{"改主键约束名", "postgres", script("false", "{{- if hasConstraint \"t\" \"t_pkey\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}")},
		{"达梦的删除主键约束", "dameng", script("false", "{{- if and (ne (primaryKeyName \"t\") \"\") (ne (primaryKeyName \"t\") \"pk_t\")}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}")},
		{"达梦的重建主键约束", "dameng", script("false", "{{- if eq (primaryKeyName \"t\") \"\"}}\nALTER TABLE t ADD CONSTRAINT pk_t PRIMARY KEY (id)\n{{- end }}")},
		// 改序列名：守卫判断旧名字的序列。
		{"改序列名", "postgres", script("false", "{{- if hasSequence \"t_id_seq\"}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}")},
		// 多子句 ALTER TABLE：守卫用 hasColumn 或 hasIndex 判断这条语句改变其存在与否的对象，方向不限。
		{"多子句改表语句用 hasColumn 判断删除的列", "mysql", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int, MODIFY COLUMN c varchar(64) NOT NULL\n{{- end }}")},
		{"多子句改表语句用 hasColumn 判断新建的列", "mysql", script("false", "{{- if not (hasColumn \"t\" \"new\")}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}")},
		{"多子句改表语句用 hasColumn 判断改名之后的新列名", "mysql", script("false", "{{- if not (hasColumn \"t\" \"new\")}}\nALTER TABLE t CHANGE COLUMN old new varchar(64) NOT NULL, ADD INDEX i (c)\n{{- end }}")},
		{"多子句改表语句用 hasIndex 判断删除的索引", "mysql", script("false", "{{- if hasIndex \"t\" \"old_idx\"}}\nALTER TABLE t DROP INDEX old_idx, ADD COLUMN new int\n{{- end }}")},
		{"多子句改表语句用 hasIndex 判断新建的索引", "mysql", script("false", "{{- if not (hasIndex \"t\" \"i\")}}\nALTER TABLE t ADD INDEX i (c), DROP INDEX old_idx\n{{- end }}")},
		{"多子句改表语句用 hasIndex 判断新建的唯一约束", "mysql", script("false", "{{- if not (hasIndex \"t\" \"uk_t_c\")}}\nALTER TABLE t ADD CONSTRAINT uk_t_c UNIQUE (c), DROP INDEX old_idx\n{{- end }}")},
		{"多子句改表语句的全部子句是改写", "mysql", script("false", "{{- if ne (columnCollation \"t\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL, MODIFY COLUMN d varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}")},
		{"多子句改表语句按类型与默认值判断", "mysql", script("false", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t MODIFY COLUMN c bigint, ALTER COLUMN d SET DEFAULT 1\n{{- end }}")},
		{"多子句改表语句带检查约束、唯一索引与表选项", "mysql", script("false", "{{- if not (hasIndex \"t\" \"i\")}}\nALTER TABLE t ADD INDEX i (c), ADD CONSTRAINT ck_t_c CHECK (c > 0), ADD UNIQUE INDEX uk_t_d (d), ENGINE = InnoDB\n{{- end }}")},
		// 搬运数据与保留自增计数。
		{"搬运数据按临时表判断", "sqlite", script("false", "{{- if hasTable \"t_tmp\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_tmp\n{{- end }}")},
		{"搬运数据按源表判断", "sqlite", script("false", "{{- if hasTable \"t_old\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}")},
		{"搬运数据按源表的旧列判断", "sqlite", script("false", "{{- if hasColumn \"t_old\" \"legacy\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}")},
		{"保留自增计数", "sqlite", script("false", "{{- if hasTable \"t_tmp\"}}\nUPDATE sqlite_sequence SET seq = MAX(seq, (SELECT seq FROM sqlite_sequence WHERE name = 't')) WHERE name = 't_tmp'\n{{- end }}")},
		// 用 and 连接的条件。
		{"用 and 连接的两个条件", "postgres", script("false", "{{- if and (hasColumn \"t\" \"c\") (eq (columnType \"t\" \"c\") \"bigint\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"带 and 的条件外面带括号", "postgres", script("false", "{{- if (and (hasTable \"t\") (hasColumn \"t\" \"c\"))}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"and 连接的条件里带 not", "postgres", script("true", "{{- if and (hasTable \"t\") (not (hasColumn \"t\" \"d\"))}}\nALTER TABLE t ADD COLUMN d int\n{{- end }}")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { loadOK(t, c.dir, 2, "change", c.body) })
	}
}

// TestLoadRejectsStatementForms 是语句形式与它所在的目录不符、语句的结构不成立时的反例：这些写法只在部分数据库
// 上可用，或者加载核对不认识。
func TestLoadRejectsStatementForms(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
		want string
	}{
		{"postgres 目录里的 RENAME TABLE", "postgres", script("false", "{{- if hasTable \"t\"}}\nRENAME TABLE t TO t2\n{{- end }}"), "只能写在 mysql、dameng 目录的脚本里"},
		{"sqlite 目录里的 RENAME TABLE", "sqlite", script("false", "{{- if hasTable \"t\"}}\nRENAME TABLE t TO t2\n{{- end }}"), "只能写在 mysql、dameng 目录的脚本里"},
		{"postgres 目录里的 MODIFY", "postgres", script("false", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t MODIFY c bigint\n{{- end }}"), "只能写在 mysql、dameng 目录的脚本里"},
		{"sqlite 目录里的 MODIFY", "sqlite", script("false", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t MODIFY c bigint\n{{- end }}"), "只能写在 mysql、dameng 目录的脚本里"},
		{"postgres 目录里的 CHANGE COLUMN", "postgres", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t CHANGE COLUMN old new varchar(64)\n{{- end }}"), "只能写在 mysql 目录的脚本里"},
		{"达梦目录里的 CHANGE COLUMN", "dameng", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t CHANGE COLUMN old new varchar(64)\n{{- end }}"), "只能写在 mysql 目录的脚本里"},
		{"mysql 目录里的 SET NOT NULL", "mysql", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "MySQL 与达梦上不写 ALTER COLUMN"},
		{"mysql 目录里的 DROP NOT NULL", "mysql", script("true", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}"), "MySQL 与达梦上不写 ALTER COLUMN"},
		{"dameng 目录里的 SET NOT NULL", "dameng", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "MySQL 与达梦上不写 ALTER COLUMN"},
		{"dameng 目录里的 DROP NOT NULL", "dameng", script("true", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}"), "MySQL 与达梦上不写 ALTER COLUMN"},
		{"sqlite 目录里的 SET DEFAULT", "sqlite", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"1\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 1\n{{- end }}"), "SQLite 不能给已有的列加默认值"},
		{"sqlite 目录里的 DROP DEFAULT", "sqlite", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"), "SQLite 不能去掉已有列的默认值"},
		{"dameng 目录里的 SET DEFAULT", "dameng", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"1\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 1\n{{- end }}"), "达梦上加默认值写成"},
		{"sqlite 目录里的 ADD CONSTRAINT", "sqlite", script("false", "{{- if not (hasConstraint \"t\" \"ck_t_c\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "SQLite 不能给已有的表加约束"},
		{"没有命名的检查约束", "postgres", script("false", "ALTER TABLE t ADD CHECK (c > 0)"), "约束必须显式命名"},
		{"没有命名的唯一约束", "mysql", script("true", "ALTER TABLE t ADD UNIQUE (c)"), "约束必须显式命名"},
		{"没有命名的主键约束", "dameng", script("false", "ALTER TABLE t ADD PRIMARY KEY (id)"), "约束必须显式命名"},
		{"没有命名的外键约束", "postgres", script("false", "ALTER TABLE t ADD FOREIGN KEY (u) REFERENCES u (id)"), "约束必须显式命名"},
		{"没有索引名的 ADD INDEX", "mysql", script("true", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t ADD INDEX (c)\n{{- end }}"), "索引必须显式命名"},
		{"不认识的约束种类", "postgres", script("false", "ALTER TABLE t ADD CONSTRAINT x EXCLUDE (c)"), "这里的约束种类是 EXCLUDE"},
		{"ADD CONSTRAINT 的约束名后面没有种类", "postgres", script("false", "ALTER TABLE t ADD CONSTRAINT x"), "约束名后面缺少约束种类"},
		{"mysql 目录里的 DROP CONSTRAINT", "mysql", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CONSTRAINT ck_t_c\n{{- end }}"), "MySQL 8.0.17 没有 DROP CONSTRAINT"},
		{"sqlite 目录里的 DROP CONSTRAINT", "sqlite", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CONSTRAINT ck_t_c\n{{- end }}"), "SQLite 不能删除已有表上的约束"},
		{"postgres 目录里的 DROP CHECK", "postgres", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CHECK ck_t_c\n{{- end }}"), "DROP CHECK 与 DROP FOREIGN KEY 是 MySQL 的写法"},
		{"dameng 目录里的 DROP FOREIGN KEY", "dameng", script("false", "{{- if hasConstraint \"t\" \"fk_t_u\"}}\nALTER TABLE t DROP FOREIGN KEY fk_t_u\n{{- end }}"), "DROP CHECK 与 DROP FOREIGN KEY 是 MySQL 的写法"},
		{"mysql 目录里的 RENAME CONSTRAINT", "mysql", script("false", "{{- if hasConstraint \"t\" \"t_pkey\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"dameng 目录里的 RENAME CONSTRAINT", "dameng", script("false", "{{- if hasConstraint \"t\" \"t_pkey\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"sqlite 目录里的 RENAME CONSTRAINT", "sqlite", script("false", "{{- if hasConstraint \"t\" \"t_pkey\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"postgres 目录里的 DROP PRIMARY KEY", "postgres", script("false", "{{- if ne (primaryKeyName \"t\") \"\"}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}"), "只能写在 dameng 目录的脚本里"},
		{"mysql 目录里的 DROP PRIMARY KEY", "mysql", script("false", "ALTER TABLE t DROP PRIMARY KEY"), "只能写在 dameng 目录的脚本里"},
		{"DROP PRIMARY KEY 后面跟着内容", "dameng", script("false", "ALTER TABLE t DROP PRIMARY KEY CASCADE"), "DROP PRIMARY KEY 后面不能再跟内容"},
		{"mysql 目录里的 ALTER SEQUENCE", "mysql", script("false", "{{- if hasSequence \"t_id_seq\"}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"dameng 目录里的 ALTER SEQUENCE", "dameng", script("false", "ALTER SEQUENCE t_id_seq RENAME TO t2_id_seq"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"sqlite 目录里的 ALTER SEQUENCE", "sqlite", script("false", "ALTER SEQUENCE t_id_seq RENAME TO t2_id_seq"), "只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"ALTER SEQUENCE 的其它写法", "postgres", script("false", "ALTER SEQUENCE t_id_seq RESTART WITH 10"), "改序列名的语句在序列名后面缺少 RENAME TO"},
		{"postgres 目录里的多子句改表语句", "postgres", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"), "只能写在 mysql 目录的脚本里"},
		{"sqlite 目录里的多子句改表语句", "sqlite", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"), "只能写在 mysql 目录的脚本里"},
		{"多子句改表语句里的改表名", "mysql", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN new int, RENAME TO t2\n{{- end }}"), "多子句 ALTER TABLE 的子句只能是"},
		{"多子句改表语句里的 SET NOT NULL", "mysql", script("false", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL, ADD COLUMN new int\n{{- end }}"), "MySQL 与达梦上不写 ALTER COLUMN"},
		{"多子句改表语句里的外键", "mysql", script("false", "{{- if not (hasConstraint \"t\" \"fk_t_u\")}}\nALTER TABLE t ADD CONSTRAINT fk_t_u FOREIGN KEY (u) REFERENCES u (id), ADD COLUMN new int\n{{- end }}"), "多子句 ALTER TABLE 的子句只能是"},
		{"多子句改表语句里的 DROP INDEX 改成 DROP CONSTRAINT", "mysql", script("false", "{{- if hasIndex \"t\" \"i\"}}\nALTER TABLE t DROP INDEX i, DROP CONSTRAINT ck_t_c\n{{- end }}"), "MySQL 8.0.17 没有 DROP CONSTRAINT"},
		{"mysql 目录里的搬运数据语句", "mysql", script("false", "{{- if hasTable \"t_old\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}"), "只能写在 sqlite 目录的脚本里"},
		{"postgres 目录里的保留自增计数语句", "postgres", script("false", "{{- if hasTable \"t_tmp\"}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = 't_tmp'\n{{- end }}"), "只能写在 sqlite 目录的脚本里"},
		{"保留自增计数语句的临时表不是字符串字面量", "sqlite", script("false", "{{- if hasTable \"t_tmp\"}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = t_tmp\n{{- end }}"), "保留自增计数的语句写成"},
		{"搬运数据语句没有 SELECT", "sqlite", script("false", "{{- if hasTable \"t_old\"}}\nINSERT INTO t (id, name) VALUES (1, 'a')\n{{- end }}"), "搬运数据的语句写成"},
		// 守卫函数只能写在能取数的数据库的脚本里。
		{"sqlite 目录里的 columnCollation", "sqlite", script("true", "{{- if ne (columnCollation \"t\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t ADD COLUMN new int\n{{- end }}"), "守卫函数 columnCollation 只能写在 mysql 目录的脚本里"},
		{"postgres 目录里的 columnCollation", "postgres", script("false", "{{- if ne (columnCollation \"t\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫函数 columnCollation 只能写在 mysql 目录的脚本里"},
		{"mysql 目录里的 primaryKeyName", "mysql", script("false", "{{- if ne (primaryKeyName \"t\") \"pk_t\"}}\nALTER TABLE t DROP INDEX i\n{{- end }}"), "守卫函数 primaryKeyName 只能写在 postgres、opengauss、kingbase、dameng 目录的脚本里"},
		{"sqlite 目录里的 primaryKeyName", "sqlite", script("false", "{{- if eq (primaryKeyName \"t\") \"\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫函数 primaryKeyName 只能写在 postgres、opengauss、kingbase、dameng 目录的脚本里"},
		{"sqlite 目录里的 hasConstraint", "sqlite", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫函数 hasConstraint 只能写在 mysql、postgres、opengauss、kingbase、dameng 目录的脚本里"},
		{"mysql 目录里的 hasSequence", "mysql", script("false", "{{- if hasSequence \"t_id_seq\"}}\nALTER TABLE t DROP INDEX i\n{{- end }}"), "守卫函数 hasSequence 只能写在 postgres、opengauss、kingbase 目录的脚本里"},
		{"dameng 目录里的 hasSequence", "dameng", script("false", "{{- if hasSequence \"t_id_seq\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫函数 hasSequence 只能写在 postgres、opengauss、kingbase 目录的脚本里"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, c.want)
		})
	}
}

// TestLoadRejectsStatementGuards 是处在守卫之内的新语句的守卫不满足要求的反例：守卫没有判断它操作的对象、
// 判断的对象与语句不一致、方向与语句不一致，多子句 ALTER TABLE 与搬运数据的语句另有各自的要求。
func TestLoadRejectsStatementGuards(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
		want string
	}{
		{"改表名的守卫判断新表名", "postgres", script("false", "{{- if not (hasTable \"t2\")}}\nALTER TABLE t RENAME TO t2\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"改表名的守卫用否定形式", "mysql", script("false", "{{- if not (hasTable \"t\")}}\nRENAME TABLE t TO t2\n{{- end }}"), "守卫方向与语句不一致"},
		{"改列名的守卫判断新列名", "postgres", script("false", "{{- if not (hasColumn \"t\" \"new\")}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"改列名的守卫只用 hasTable", "sqlite", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"改列定义的守卫只用 hasColumn", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) NOT NULL\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"改列定义的守卫判断另一列的可空性", "mysql", script("false", "{{- if columnNullable \"t\" \"d\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) NOT NULL\n{{- end }}"), "守卫判断的是列 d，语句的列名是 c"},
		{"MySQL 改列定义的 CHANGE COLUMN 判断另一列", "mysql", script("false", "{{- if ne (columnType \"t\" \"d\") \"bigint\"}}\nALTER TABLE t CHANGE COLUMN c c bigint\n{{- end }}"), "守卫判断的是列 d，语句的列名是 c"},
		{"加非空的守卫用否定形式", "postgres", script("false", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "守卫方向与语句不一致"},
		{"加非空的守卫只用 hasColumn", "postgres", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"加非空的守卫判断另一张表的列", "postgres", script("false", "{{- if columnNullable \"u\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"去非空的守卫用肯定形式", "postgres", script("true", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}"), "守卫方向与语句不一致"},
		{"加默认值的守卫用 eq 比较", "postgres", script("false", "{{- if eq (columnDefault \"t\" \"c\") \"done\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 'done'\n{{- end }}"), "守卫方向与语句不一致"},
		{"加默认值的守卫比较的值不是语句里的值", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"wrong\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 5\n{{- end }}"), "守卫方向与语句不一致"},
		{"加默认值的守卫比较的值与语句里的值只在大小写上不同", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"Done\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 'Done'\n{{- end }}"), "守卫方向与语句不一致"},
		{"MySQL 加默认值的守卫比较的值与语句里的空串不同", "mysql", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"null\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT ''\n{{- end }}"), "守卫方向与语句不一致"},
		{"加默认值的守卫只用 hasColumn", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 1\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"去默认值的守卫比较的值不是空字符串", "postgres", script("false", "{{- if ne (columnDefault \"t\" \"c\") \"done\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"), "守卫方向与语句不一致"},
		{"去默认值的守卫用 eq 与空字符串比较", "postgres", script("false", "{{- if eq (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"), "守卫方向与语句不一致"},
		{"加约束的守卫用肯定形式", "postgres", script("false", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "守卫方向与语句不一致"},
		{"加约束的守卫判断另一个约束", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"uk_t_c\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "守卫判断的是约束 uk_t_c，语句的约束名是 ck_t_c"},
		{"加约束的守卫只用 hasTable", "mysql", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"删约束的守卫用否定形式", "postgres", script("false", "{{- if not (hasConstraint \"t\" \"ck_t_c\")}}\nALTER TABLE t DROP CONSTRAINT ck_t_c\n{{- end }}"), "守卫方向与语句不一致"},
		{"删约束的守卫判断另一个约束", "mysql", script("false", "{{- if hasConstraint \"t\" \"uk_t_c\"}}\nALTER TABLE t DROP CHECK ck_t_c\n{{- end }}"), "守卫判断的是约束 uk_t_c，语句的约束名是 ck_t_c"},
		{"MySQL 删外键的守卫判断另一张表", "mysql", script("false", "{{- if hasConstraint \"u\" \"fk_t_u\"}}\nALTER TABLE t DROP FOREIGN KEY fk_t_u\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"改主键约束名的守卫判断新约束名", "postgres", script("false", "{{- if hasConstraint \"t\" \"pk_t\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}"), "守卫判断的是约束 pk_t，语句的约束名是 t_pkey"},
		{"达梦删除主键约束的守卫只有一个比较", "dameng", script("false", "{{- if ne (primaryKeyName \"t\") \"\"}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}"), "守卫方向与语句不一致"},
		{"达梦删除主键约束的守卫比较的值不是规范名", "dameng", script("false", "{{- if and (ne (primaryKeyName \"t\") \"\") (ne (primaryKeyName \"t\") \"pk_u\")}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}"), "守卫方向与语句不一致"},
		{"达梦删除主键约束的守卫判断另一张表", "dameng", script("false", "{{- if and (ne (primaryKeyName \"u\") \"\") (ne (primaryKeyName \"t\") \"pk_t\")}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"达梦重建主键约束的守卫用 ne 比较", "dameng", script("false", "{{- if ne (primaryKeyName \"t\") \"\"}}\nALTER TABLE t ADD CONSTRAINT pk_t PRIMARY KEY (id)\n{{- end }}"), "守卫方向与语句不一致"},
		{"达梦重建主键约束的守卫判断 hasConstraint", "dameng", script("false", "{{- if not (hasConstraint \"t\" \"pk_t\")}}\nALTER TABLE t ADD CONSTRAINT pk_t PRIMARY KEY (id)\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"postgres 目录里加主键约束的守卫用 primaryKeyName", "postgres", script("false", "{{- if eq (primaryKeyName \"t\") \"\"}}\nALTER TABLE t ADD CONSTRAINT pk_t PRIMARY KEY (id)\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"改序列名的守卫判断另一个序列", "postgres", script("false", "{{- if hasSequence \"t2_id_seq\"}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}"), "守卫判断的是序列 t2_id_seq，语句的序列名是 t_id_seq"},
		{"改序列名的守卫用否定形式", "postgres", script("false", "{{- if not (hasSequence \"t_id_seq\")}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}"), "守卫方向与语句不一致"},
		{"改序列名的守卫判断表", "postgres", script("false", "{{- if hasTable \"t_id_seq\"}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}"), "守卫没有判断它操作的对象"},
		// 多子句 ALTER TABLE。
		{"多子句改表语句的守卫只判断表", "mysql", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的守卫只比较排序规则", "mysql", script("false", "{{- if ne (columnCollation \"t\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t DROP COLUMN old, MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的守卫只比较类型", "mysql", script("false", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t DROP INDEX old_idx, MODIFY COLUMN c bigint\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的守卫判断语句不改变的列", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的守卫判断语句不改变的索引", "mysql", script("false", "{{- if hasIndex \"t\" \"i\"}}\nALTER TABLE t DROP INDEX old_idx, DROP COLUMN old\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的 hasColumn 判断另一张表", "mysql", script("false", "{{- if hasColumn \"u\" \"old\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"多子句改表语句的 hasIndex 判断另一张表", "mysql", script("false", "{{- if not (hasIndex \"u\" \"i\")}}\nALTER TABLE t ADD INDEX i (c), DROP INDEX old_idx\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"多子句改表语句的 hasIndex 判断语句不改变的唯一约束", "mysql", script("false", "{{- if hasIndex \"t\" \"uk_t_d\"}}\nALTER TABLE t DROP COLUMN old, ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"多子句改表语句的守卫只判断表选项", "mysql", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t ENGINE = InnoDB, DROP COLUMN old\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"全部子句是改写的多子句语句只用 hasTable 作守卫", "mysql", script("false", "{{- if hasTable \"t\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) NOT NULL, MODIFY COLUMN d varchar(64) NOT NULL\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"全部子句是改写的多子句语句的守卫判断另一张表", "mysql", script("false", "{{- if ne (columnCollation \"u\" \"c\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"全部子句是改写的多子句语句的守卫判断另一列", "mysql", script("false", "{{- if ne (columnCollation \"t\" \"d\") \"utf8mb4_0900_bin\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}"), "守卫判断的是列 d，语句的列名是 c"},
		// 搬运数据与保留自增计数。
		{"搬运数据的语句只用 hasColumn 判断目标表", "sqlite", script("false", "{{- if hasColumn \"t\" \"id\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"搬运数据的语句用否定的 hasColumn 判断源表", "sqlite", script("false", "{{- if not (hasColumn \"t_old\" \"legacy\")}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"搬运数据的语句的守卫判断另一张表", "sqlite", script("false", "{{- if hasTable \"u\"}}\nINSERT INTO t (id, name) SELECT id, name FROM t_old\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"保留自增计数的语句只用 hasColumn 作守卫", "sqlite", script("false", "{{- if hasColumn \"t_tmp\" \"id\"}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = 't_tmp'\n{{- end }}"), "守卫没有判断它操作的对象"},
		{"保留自增计数的语句的守卫用否定形式", "sqlite", script("false", "{{- if not (hasTable \"t_tmp\")}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = 't_tmp'\n{{- end }}"), "守卫方向与语句不一致"},
		{"保留自增计数的语句的守卫判断另一个临时表", "sqlite", script("false", "{{- if hasTable \"t_other\"}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = 't_tmp'\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		// 用 and 连接的条件逐个核对。
		{"and 连接的条件里有一个判断了别的对象", "postgres", script("false", "{{- if and (hasColumn \"u\" \"c\") (eq (columnType \"t\" \"c\") \"bigint\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"and 连接的条件里只有一个判断了语句的对象", "mysql", script("false", "{{- if and (hasTable \"t\") (hasColumn \"u\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "守卫判断的对象与语句的对象不一致"},
		{"and 连接的条件用在带 else 分支的 if 上", "postgres", script("false", "{{- if and (hasColumn \"t\" \"c\") (eq (columnType \"t\" \"c\") \"bigint\")}}\nALTER TABLE t DROP COLUMN c\n{{- else }}\nALTER TABLE t ADD COLUMN c bigint\n{{- end }}"), "用 and 连接的条件只能用在没有 else 分支的 if 上"},
		{"not 加在 and 连接的条件上", "postgres", script("false", "{{- if not (and (hasColumn \"t\" \"c\") (eq (columnType \"t\" \"c\") \"bigint\"))}}\nALTER TABLE t ADD COLUMN c bigint\n{{- end }}"), "not 只能加在一个条件上"},
		{"and 只连接一个条件", "postgres", script("false", "{{- if and (hasColumn \"t\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "and 至少连接两个条件"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, c.want)
		})
	}
}

// TestLoadRejectsMissingGuardKinds 是守卫函数只能出现在比较里、比较里只能放返回值的守卫函数的反例。
func TestLoadRejectsMissingGuardKinds(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
		want string
	}{
		{"eq 的一侧是 hasColumn", "postgres", script("false", "{{- if eq (hasColumn \"t\" \"c\") \"x\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "只能是 columnType、columnDefault、columnCollation、primaryKeyName 的调用"},
		{"eq 的一侧是 columnNullable", "postgres", script("false", "{{- if eq (columnNullable \"t\" \"c\") \"x\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "只能是 columnType、columnDefault、columnCollation、primaryKeyName 的调用"},
		{"ne 的一侧是 hasSequence", "postgres", script("false", "{{- if ne (hasSequence \"s\") \"x\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "只能是 columnType、columnDefault、columnCollation、primaryKeyName 的调用"},
		{"columnDefault 单独作条件", "postgres", script("false", "{{- if columnDefault \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"), "columnDefault 返回列的默认值，只能出现在与字符串字面量的 eq、ne 比较里"},
		{"columnCollation 单独作条件", "mysql", script("false", "{{- if columnCollation \"t\" \"c\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64) COLLATE utf8mb4_0900_bin NOT NULL\n{{- end }}"), "columnCollation 返回列的排序规则，只能出现在与字符串字面量的 eq、ne 比较里"},
		{"primaryKeyName 单独作条件", "postgres", script("false", "{{- if primaryKeyName \"t\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "primaryKeyName 返回表的主键约束名，只能出现在与字符串字面量的 eq、ne 比较里"},
		{"primaryKeyName 给了两个实参", "postgres", script("false", "{{- if eq (primaryKeyName \"t\" \"u\") \"\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "primaryKeyName 需要 1 个"},
		{"columnDefault 少一个实参", "postgres", script("false", "{{- if ne (columnDefault \"t\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"), "columnDefault 需要 2 个"},
		{"hasSequence 少一个实参", "postgres", script("false", "{{- if hasSequence}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"), "hasSequence 需要 1 个"},
		{"columnNullable 多一个实参", "postgres", script("false", "{{- if columnNullable \"t\" \"c\" \"u\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"), "columnNullable 需要 2 个"},
		{"hasConstraint 少一个实参", "postgres", script("false", "{{- if not (hasConstraint \"t\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"), "hasConstraint 需要 2 个"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, c.want)
		})
	}
}
