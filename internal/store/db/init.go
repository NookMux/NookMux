package dbstore

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CommonGroupCol / CommonKeyCol 是 group/key 保留字列在当前主库方言下的引用
// 形式，供需要拼 raw SQL 片段的查询使用（由 InitCol 按数据库类型初始化）。
var CommonGroupCol string
var CommonKeyCol string

// LogGroupCol 是日志库（LOG_DB）方言下 group 列的引用形式。
var LogGroupCol string

func init() {
	if err := InitCol(); err != nil {
		panic(err)
	}
}

// InitCol 按数据库类型设置保留字列的引用形式：主库的 group、key 列由主库的
// 类型旗标决定；LOG_SQL_DSN 去掉首尾空白后为空时日志库与主库同库（与
// InitLogDB 的判空口径相同），LogGroupCol 等于 CommonGroupCol，否则只由日志库
// 类型 LogSqlType 决定。LOG_SQL_DSN 已设置而日志库尚未打开时 LogSqlType 停在
// 初值 SQLite，此时取 SQLite 的引用形式，日志库打开后 ChooseDB 会重新计算。
// 日志库类型未登记时返回错误，三个变量保持调用前的取值。
func InitCol() error {
	// DM 标识符引用与 PostgreSQL 同为双引号（Oracle 风格），大小写敏感
	// 内核下反引号列名无法识别。
	groupCol, keyCol := "`group`", "`key`"
	if db.UsingPostgreSQL || db.UsingDM {
		groupCol, keyCol = `"group"`, `"key"`
	}
	logGroupCol := groupCol
	if strings.TrimSpace(os.Getenv("LOG_SQL_DSN")) != "" {
		switch db.LogSqlType {
		case db.DatabaseTypePostgreSQL, db.DatabaseTypeOpenGauss, db.DatabaseTypeDM, db.DatabaseTypeKingbase:
			logGroupCol = `"group"`
		case db.DatabaseTypeMySQL, db.DatabaseTypeSQLite:
			logGroupCol = "`group`"
		default:
			return fmt.Errorf("未登记的日志库类型: %s", db.LogSqlType)
		}
	}
	CommonGroupCol, CommonKeyCol, LogGroupCol = groupCol, keyCol, logGroupCol
	return nil
}

// DefaultSQLMaxIdleConns 是连接池 idle 连接数的保守默认值（可被 SQL_MAX_IDLE_CONNS 覆盖），
// 供主库与日志库初始化共用；保持保守以控制低流量/待机场景的常驻内存。
const DefaultSQLMaxIdleConns = 20

// CleanupLegacyUniqueConstraints 删除 tableName 的 columnName 列上的全部 UNIQUE 约束与
// legacyIndexNames 列出的旧索引，在 GORM AutoMigrate 之前执行：AutoMigrate 的
// MigrateColumnUnique 在约束不存在时发出的 DROP CONSTRAINT 不带 IF EXISTS，旧约束与旧索引
// 要先在这里清掉。
//
// 每种方言只执行它支持的语句。PostgreSQL 系（PostgreSQL / openGauss / 金仓）先经
// information_schema 查出列上的 UNIQUE 约束并逐个 DROP CONSTRAINT IF EXISTS，再对列出的
// 索引 DROP INDEX IF EXISTS；SQLite 没有删除约束的语句，只删除列出的索引。其余方言没有
// 对应的语句，直接返回错误。
//
// 任一语句出错都带着表名返回，后面的语句不再执行；此前已经删掉的约束与索引保持已删除。
func CleanupLegacyUniqueConstraints(handle *gorm.DB, tableName string, columnName string, legacyIndexNames []string) error {
	switch handle.Dialector.Name() {
	case db.DatabaseTypePostgreSQL, db.DatabaseTypeKingbase:
		if err := dropUniqueConstraintsOnColumn(handle, tableName, columnName); err != nil {
			return err
		}
	case db.DatabaseTypeSQLite:
	default:
		return fmt.Errorf("清理表 %s 列 %s 上的旧版唯一约束与索引失败: 方言 %s 没有对应的语句", tableName, columnName, handle.Dialector.Name())
	}
	for _, idxName := range legacyIndexNames {
		if err := handle.Exec(`DROP INDEX IF EXISTS ?`, clause.Column{Name: idxName}).Error; err != nil {
			return fmt.Errorf("删除表 %s 的旧索引 %s 失败: %w", tableName, idxName, err)
		}
	}
	return nil
}

// dropUniqueConstraintsOnColumn 删除 tableName 的 columnName 列上的全部 UNIQUE 约束
// （PostgreSQL 系）。
func dropUniqueConstraintsOnColumn(handle *gorm.DB, tableName string, columnName string) error {
	const query = `SELECT tc.constraint_name FROM information_schema.table_constraints tc
		 JOIN information_schema.constraint_column_usage ccu ON tc.constraint_schema = ccu.constraint_schema AND tc.constraint_name = ccu.constraint_name
		 WHERE tc.constraint_type = 'UNIQUE' AND tc.table_name = ? AND ccu.column_name = ?`
	rows, err := handle.Raw(query, tableName, columnName).Rows()
	if err != nil {
		return fmt.Errorf("查询表 %s 列 %s 上的 UNIQUE 约束失败: %w", tableName, columnName, err)
	}
	// 约束名读完、结果集关闭之后才执行删除，删除语句不与打开的结果集同时占用连接。
	constraintNames, err := scanSingleColumn(rows)
	if err != nil {
		return fmt.Errorf("查询表 %s 列 %s 上的 UNIQUE 约束失败: %w", tableName, columnName, err)
	}
	for _, constraintName := range constraintNames {
		if err := handle.Exec(`ALTER TABLE ? DROP CONSTRAINT IF EXISTS ?`, clause.Table{Name: tableName}, clause.Column{Name: constraintName}).Error; err != nil {
			return fmt.Errorf("删除表 %s 上的 UNIQUE 约束 %s 失败: %w", tableName, constraintName, err)
		}
	}
	return nil
}

// scanSingleColumn 读出 rows 每行第一列的字符串。无论成败都关闭 rows，关闭出错时并入
// 返回的错误。
func scanSingleColumn(rows *sql.Rows) (values []string, err error) {
	defer func() {
		err = errors.Join(err, rows.Close())
	}()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("读取查询结果失败: %w", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历查询结果失败: %w", err)
	}
	return values, nil
}

// closeDB 关闭一个 GORM 连接的连接池。
func closeDB(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// CloseDB 关闭主库与日志库句柄的连接池；日志库与主库是同一个句柄时只关一次。
func CloseDB() error {
	if LOG_DB != DB {
		if err := LOG_DB.Close(); err != nil {
			return err
		}
	}
	return DB.Close()
}

// CheckMySQLChineseSupport ensures the MySQL connection and current schema
// default charset/collation can store Chinese characters. It allows common
// Chinese-capable charsets (utf8mb4, utf8, gbk, big5, gb18030) and panics otherwise.
func CheckMySQLChineseSupport(db *gorm.DB) error {
	// 仅检测：当前库默认字符集/排序规则 + 各表的排序规则（隐含字符集）

	// Read current schema defaults
	var schemaCharset, schemaCollation string
	err := db.Raw("SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = DATABASE()").Row().Scan(&schemaCharset, &schemaCollation)
	if err != nil {
		return fmt.Errorf("读取当前库默认字符集/排序规则失败 / Failed to read schema default charset/collation: %v", err)
	}

	toLower := func(s string) string { return strings.ToLower(s) }
	// Allowed charsets that can store Chinese text
	allowedCharsets := map[string]string{
		"utf8mb4": "utf8mb4_",
		"utf8":    "utf8_",
		"gbk":     "gbk_",
		"big5":    "big5_",
		"gb18030": "gb18030_",
	}
	isChineseCapable := func(cs, cl string) bool {
		csLower := toLower(cs)
		clLower := toLower(cl)
		if prefix, ok := allowedCharsets[csLower]; ok {
			if clLower == "" {
				return true
			}
			return strings.HasPrefix(clLower, prefix)
		}
		// 如果仅提供了排序规则，尝试按排序规则前缀判断
		for _, prefix := range allowedCharsets {
			if strings.HasPrefix(clLower, prefix) {
				return true
			}
		}
		return false
	}

	// 1) 当前库默认值必须支持中文
	if !isChineseCapable(schemaCharset, schemaCollation) {
		return fmt.Errorf("当前库默认字符集/排序规则不支持中文：schema(%s/%s)。请将库设置为 utf8mb4/utf8/gbk/big5/gb18030 / Schema default charset/collation is not Chinese-capable: schema(%s/%s). Please set to utf8mb4/utf8/gbk/big5/gb18030",
			schemaCharset, schemaCollation, schemaCharset, schemaCollation)
	}

	// 2) 所有物理表的排序规则（隐含字符集）必须支持中文
	type tableInfo struct {
		Name      string
		Collation *string
	}
	var tables []tableInfo
	if err := db.Raw("SELECT TABLE_NAME, TABLE_COLLATION FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE'").Scan(&tables).Error; err != nil {
		return fmt.Errorf("读取表排序规则失败 / Failed to read table collations: %v", err)
	}

	var badTables []string
	for _, t := range tables {
		// NULL 或空表示继承库默认设置，已在上面校验库默认，视为通过
		if t.Collation == nil || *t.Collation == "" {
			continue
		}
		cl := *t.Collation
		// 仅凭排序规则判断是否中文可用
		ok := false
		lower := strings.ToLower(cl)
		for _, prefix := range allowedCharsets {
			if strings.HasPrefix(lower, prefix) {
				ok = true
				break
			}
		}
		if !ok {
			badTables = append(badTables, fmt.Sprintf("%s(%s)", t.Name, cl))
		}
	}

	if len(badTables) > 0 {
		// 限制输出数量以避免日志过长
		maxShow := 20
		shown := badTables
		if len(shown) > maxShow {
			shown = shown[:maxShow]
		}
		return fmt.Errorf(
			"存在不支持中文的表，请修复其排序规则/字符集。示例（最多展示 %d 项）：%v / Found tables not Chinese-capable. Please fix their collation/charset. Examples (showing up to %d): %v",
			maxShow, shown, maxShow, shown,
		)
	}
	return nil
}

var (
	lastPingTime time.Time
	pingMutex    sync.Mutex
)

func PingDB() error {
	pingMutex.Lock()
	defer pingMutex.Unlock()

	if time.Since(lastPingTime) < time.Second*10 {
		return nil
	}

	sqlDB, err := DB.SQLDB()
	if err != nil {
		log.Printf("Error getting sql.DB from GORM: %v", err)
		return err
	}

	err = sqlDB.Ping()
	if err != nil {
		log.Printf("Error pinging DB: %v", err)
		return err
	}

	lastPingTime = time.Now()
	common.SysLog("Database pinged successfully")
	return nil
}
