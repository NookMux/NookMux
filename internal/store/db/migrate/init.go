package dbmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/NookMux/NookMux/internal/common"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	"github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/checkin"
	"github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/loginkey"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/perfmetrics"
	"github.com/NookMux/NookMux/internal/store/prefill_group"
	"github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/NookMux/NookMux/internal/store/stored_media"
	"github.com/NookMux/NookMux/internal/store/ticket"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/internal/store/topup"
	"github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/internal/store/voice"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"os"
	"strings"
	"time"
)

// InitDB 打开主库连接并执行主库的启动迁移。迁移要用到全部资源包的模型与各数据版本的函数，因此迁移编排位于
// dbmigrate 而非 dbstore（放 dbstore 会与资源包反向依赖成环）。
//
// 主节点经执行器迁移主库（migrateStartupDatabase）：日志库与主库同库时，日志库轨道也在这一次迁移里。迁移之后执行每次
// 启动的处理（processEveryStart）。从节点不迁移，只核对库里的版本与程序里的一致（verifyStartupVersions）：主节点还没有
// 迁移完时等待，超过等待上限仍然缺少版本、或者版本对不上时返回错误。迁移、核对与每次启动的处理出错都返回错误，由
// 启动装配层终止启动。
func InitDB() (err error) {
	dbHandle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err == nil {
		if common.DebugEnabled {
			dbHandle = dbHandle.Debug()
		}
		dbstore.DB = dbHandle
		// MySQL charset/collation startup check: ensure Chinese-capable charset
		if dbstore.DB.Kind() == dialect.MySQL {
			if err := dbstore.CheckMySQLChineseSupport(dbstore.DB.DB); err != nil {
				panic(err)
			}
		}
		sqlDB, err := dbstore.DB.SQLDB()
		if err != nil {
			return err
		}
		sqlDB.SetMaxIdleConns(common.GetEnvOrDefault("SQL_MAX_IDLE_CONNS", dbstore.DefaultSQLMaxIdleConns))
		sqlDB.SetMaxOpenConns(common.GetEnvOrDefault("SQL_MAX_OPEN_CONNS", 1000))
		sqlDB.SetConnMaxLifetime(time.Second * time.Duration(common.GetEnvOrDefault("SQL_MAX_LIFETIME", 60)))
		warnPoolVersusInstanceSessions(sqlDB, mainDBTypeForPoolWarn(), "主库")

		if !common.IsMasterNode {
			return verifyStartupVersions(context.Background(), dbstore.DB, startupTracks())
		}
		common.SysLog("database migration started")
		if err := migrateStartupDatabase(context.Background()); err != nil {
			return err
		}
		if err := processEveryStart(); err != nil {
			return err
		}
		common.SysLog("database migration finished")
		return nil
	} else {
		common.FatalLog(err)
	}
	return err
}

// InitLogDB 打开日志库连接并执行日志库的启动迁移。LOG_SQL_DSN 去掉首尾空白后为空时日志库与主库同库（判空口径与
// ChooseDB 相同）：不打开独立的日志库，日志库句柄就是主库句柄，日志库轨道已经随主库在 InitDB 里迁移并核对过；
// 主库连接尚未建立（dbstore.DB 为 nil）时返回错误，日志库句柄保持原样。
// 日志库独立部署时，主节点经执行器对日志库执行日志库轨道（migrateStartupLog），从节点核对日志库轨道的版本；
// 出错即返回错误，由启动流程终止启动，与主库 InitDB 的做法一致。
func InitLogDB() (err error) {
	if logDatabaseShared() {
		if dbstore.DB == nil {
			return errors.New("初始化日志库失败: 主库连接尚未建立，日志库与主库同库时日志库句柄就是主库句柄")
		}
		dbstore.LOG_DB = dbstore.DB
		return nil
	}
	dbHandle, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err == nil {
		if common.DebugEnabled {
			dbHandle = dbHandle.Debug()
		}
		dbstore.LOG_DB = dbHandle
		// If log DB is MySQL, also ensure Chinese-capable charset
		if dbstore.LOG_DB.Kind() == dialect.MySQL {
			if err := dbstore.CheckMySQLChineseSupport(dbstore.LOG_DB.DB); err != nil {
				panic(err)
			}
		}
		sqlDB, err := dbstore.LOG_DB.SQLDB()
		if err != nil {
			return err
		}
		sqlDB.SetMaxIdleConns(common.GetEnvOrDefault("SQL_MAX_IDLE_CONNS", dbstore.DefaultSQLMaxIdleConns))
		sqlDB.SetMaxOpenConns(common.GetEnvOrDefault("SQL_MAX_OPEN_CONNS", 1000))
		sqlDB.SetConnMaxLifetime(time.Second * time.Duration(common.GetEnvOrDefault("SQL_MAX_LIFETIME", 60)))
		warnPoolVersusInstanceSessions(sqlDB, dbstore.KindToDBType(dbstore.LOG_DB.Kind()), "日志库")

		if !common.IsMasterNode {
			return verifyStartupVersions(context.Background(), dbstore.LOG_DB, []dbschema.Track{dbschema.TrackLog})
		}
		common.SysLog("database migration started")
		if err := migrateStartupLog(context.Background()); err != nil {
			return err
		}
		common.SysLog("database migration finished")
		return nil
	} else {
		common.FatalLog(err)
	}
	return err
}

// mainDBTypeForPoolWarn 返回主库的类型名，供连接池告警按数据库类型读取实例的会话上限。
func mainDBTypeForPoolWarn() string {
	return dbstore.KindToDBType(dbstore.MainKind())
}

// warnPoolVersusInstanceSessions 对会话上限偏低的实例做一次性启动告警：
// 金仓默认 max_connections=100、DM 受 dm.ini MAX_SESSIONS 约束，而连接池
// 默认上限 SQL_MAX_OPEN_CONNS=1000（主库与日志库两套池独立计算），默认
// 部署在高峰可能耗尽实例会话（金仓 FATAL 53300）。仅告警不钳制——显式
// 配置的环境变量优先，告警在未显式设置时才触发。
func warnPoolVersusInstanceSessions(sqlDB *sql.DB, dbType string, label string) {
	if os.Getenv("SQL_MAX_OPEN_CONNS") != "" {
		return
	}
	var limit int
	var err error
	switch dbType {
	case infradb.DatabaseTypeKingbase:
		err = sqlDB.QueryRow("SHOW max_connections").Scan(&limit)
	case infradb.DatabaseTypeDM:
		var v string
		err = sqlDB.QueryRow("SELECT PARA_VALUE FROM V$DM_INI WHERE PARA_NAME = 'MAX_SESSIONS'").Scan(&v)
		if err == nil {
			n, convErr := strconv.Atoi(strings.TrimSpace(v))
			if convErr != nil {
				common.SysLog(fmt.Sprintf("警告：%s为达梦实例但无法解析 MAX_SESSIONS=%q（%v），请自行确认 SQL_MAX_OPEN_CONNS 不超过实例会话上限", label, v, convErr))
				return
			}
			limit = n
		}
	default:
		return
	}
	if err != nil {
		common.SysLog(fmt.Sprintf("警告：%s为 %s 实例但读取会话上限失败（%v）；默认连接池上限 SQL_MAX_OPEN_CONNS=1000 可能超过实例上限，请按实例实际会话上限显式设置", label, dbType, err))
		return
	}
	if limit > 0 && limit < 1000 {
		common.SysLog(fmt.Sprintf("警告：%s实例会话上限为 %d，低于默认连接池上限 SQL_MAX_OPEN_CONNS=1000（主库与日志库两套池独立计算），高峰可能耗尽实例会话，建议按实例上限显式调低 SQL_MAX_OPEN_CONNS", label, limit))
	}
}

// mainDBModels 是主库的应用表模型清单：跨库迁移按它做空库检查，测试也按它核对主库的结构。
func mainDBModels() []any {
	return []any{
		&channelstore.Channel{},
		&ticketstore.Ticket{},
		&ticketstore.TicketEntry{},
		&tokenstore.Token{},
		&userstore.User{},
		&passkeystore.PasskeyCredential{},
		&optionstore.Option{},
		&redemptionstore.Redemption{},
		&channelstore.Ability{},
		&logstore.Log{},
		&loginkeystore.LoginEncryptionKey{},
		&storedmediastore.StoredMedia{},
		&topupstore.TopUp{},
		&usedatastore.QuotaData{},
		&perfmetricsstore.PerfMetric{},
		&vendormetastore.Model{},
		&vendormetastore.Vendor{},
		&prefillgroupstore.PrefillGroup{},
		&optionstore.Setup{},
		&twofastore.TwoFA{},
		&twofastore.TwoFABackupCode{},
		&checkinstore.Checkin{},
		&channelstore.DynamicRatioRule{},
		&auditstore.AuditLog{},
		&voicestore.Voice{},
	}
}

// dropLegacyUniqueIndexes 清理 h 所连数据库里旧版 uniqueIndex 标签留下的 UNIQUE 约束与索引，清单与各方言的
// 取舍见 legacyUniqueConstraint，按 h 的方言取舍。存量库的对账迁移在 AutoMigrate 之前调用它。
//
// 根因：GORM AutoMigrate 的 MigrateColumnUnique 会查询 information_schema.table_constraints，
// 如果检测到列有 UNIQUE 约束而模型定义中 field.Unique 为 false（因为用的是 uniqueIndex tag），
// 就会调用 DropConstraint（不带 IF EXISTS），导致 SQLSTATE 42704。
//
// 对账迁移在 AutoMigrate 之前调用它，动态查询并删除所有相关的旧 UNIQUE 约束和索引。
// 任何一张表清理出错都原样返回，由调用方终止迁移。
func dropLegacyUniqueIndexes(h *dbstore.Handle) error {
	return dropLegacyUniqueConstraints(h.DB, legacyUniqueConstraintsFor(h.Dialector.Name()))
}

// isPostgreSQLFamily 判断主库句柄是否连着 PostgreSQL 家族的数据库（PostgreSQL、openGauss、金仓）。
func isPostgreSQLFamily(h *dbstore.Handle) bool {
	return h.Dialect.Family() == dialect.FamilyPostgreSQL
}

// alterLegacyChannelJSONColumnsToText 把 h 所连的 PostgreSQL 系数据库里可能漂移成 json/jsonb 的渠道 JSON-like 列
// 改回 TEXT。当前模型意图是把这些字段当作 JSON 文本存储（TEXT），这样写入空字符串或非 JSON 内容不会被
// PostgreSQL 校验拒绝。对账迁移调用它。
//
// 仅 PostgreSQL 系（PostgreSQL / openGauss / 金仓）执行，其余数据库无操作。必须排在
// AutoMigrate(&Channel{}) 之前，以免 AutoMigrate 检测到类型不一致时再触发列类型变更或报错。
//
// 幂等：只对实际类型为 json/jsonb 的列执行 ALTER，列已是 text 时跳过。查询列类型或 ALTER
// 失败都返回错误，由调用方终止迁移。
func alterLegacyChannelJSONColumnsToText(h *dbstore.Handle) error {
	if !isPostgreSQLFamily(h) {
		return nil
	}
	// 当前模型中这些字段都是 TEXT 存储意图（gorm:"type:text" 或无 JSON 类型）
	for _, column := range []string{"other", "setting", "param_override", "header_override", "settings"} {
		if err := alterChannelColumnToTextIfJSON(h.DB, "channels", column); err != nil {
			return err
		}
	}
	return nil
}

// alterChannelColumnToTextIfJSON 检查指定列的数据类型，若为 json/jsonb 则转为 text。
// 仅 PostgreSQL 系调用。使用 information_schema 探测类型，避免硬编码 schema。
//
// 表或列尚不存在时没有可转换的列；此外的查询失败与 ALTER 失败都返回带表名、列名的错误。
func alterChannelColumnToTextIfJSON(dbHandle *gorm.DB, tableName string, columnName string) error {
	dataType, err := columnDataType(dbHandle, tableName, columnName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to query type of channel column %s.%s: %w", tableName, columnName, err)
	}
	// 类型名里带 json（json、jsonb）的列都要转换：PostgreSQL 系的 information_schema 对 jsonb
	// 报出的 data_type 就是 jsonb，金仓把 json 也存成 jsonb。旧版 PostgreSQL 把 jsonb 报成
	// USER-DEFINED，这时再用 pg_catalog.format_type 查出实际的类型名判断。
	needsMigrate := false
	switch {
	case strings.Contains(strings.ToLower(dataType), "json"):
		needsMigrate = true
	case strings.EqualFold(dataType, "user-defined"):
		var udtName string
		err = dbHandle.Raw(
			`SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
			 JOIN pg_class c ON a.attrelid = c.oid
			 JOIN pg_namespace n ON c.relnamespace = n.oid
			 WHERE c.relname = ? AND a.attname = ? AND a.attnum > 0`,
			tableName, columnName,
		).Row().Scan(&udtName)
		if err != nil {
			return fmt.Errorf("failed to query type of channel column %s.%s: %w", tableName, columnName, err)
		}
		if strings.Contains(strings.ToLower(udtName), "json") {
			needsMigrate = true
		}
	}
	if !needsMigrate {
		return nil
	}
	// USING 子句把现有 JSON 值转换为 text；NULL 保持 NULL。
	if err := dbHandle.Exec("ALTER TABLE ? ALTER COLUMN ? TYPE text USING ?::text",
		clause.Table{Name: tableName}, clause.Column{Name: columnName}, clause.Column{Name: columnName}).Error; err != nil {
		return fmt.Errorf("failed to migrate channel column %s.%s from JSON to TEXT: %w", tableName, columnName, err)
	}
	common.SysLog(fmt.Sprintf("migrated channel column %s.%s from JSON to TEXT", tableName, columnName))
	return nil
}

// alterLegacyTokenModelLimitsToText 把 h 所连的 PostgreSQL 系数据库里旧库的 tokens.model_limits 列
// 从 varchar(1024) 改为 text。旧版定义为 varchar(1024)，当模型限制字符串超过 1024 字符时
// PostgreSQL 会写入失败。对账迁移调用它。
//
// 仅 PostgreSQL 系（PostgreSQL / openGauss / 金仓）执行，其余数据库无操作。必须排在
// AutoMigrate(&Token{}) 之前，以免 AutoMigrate 检测到类型不一致时再触发列类型变更或报错。
//
// 幂等：列类型已经是 text 时跳过。表或列尚不存在时没有可转换的列；此外的查询失败与
// ALTER 失败都返回错误，由调用方终止迁移。
func alterLegacyTokenModelLimitsToText(h *dbstore.Handle) error {
	if !isPostgreSQLFamily(h) {
		return nil
	}
	dataType, err := columnDataType(h.DB, "tokens", "model_limits")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to query type of column tokens.model_limits: %w", err)
	}
	if strings.EqualFold(dataType, "text") {
		return nil
	}
	if err := h.Exec("ALTER TABLE ? ALTER COLUMN ? TYPE text",
		clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"}).Error; err != nil {
		return fmt.Errorf("failed to migrate tokens.model_limits to text: %w", err)
	}
	common.SysLog("migrated tokens.model_limits to text")
	return nil
}

// columnDataType 查出 tableName.columnName 在库里的数据类型，供 PostgreSQL 系的对账迁移判断列是否需要转换。
// 表或列尚不存在时返回 sql.ErrNoRows，此外的查询失败原样返回。
func columnDataType(handle *gorm.DB, tableName, columnName string) (string, error) {
	var dataType string
	err := handle.Raw(
		`SELECT data_type FROM information_schema.columns WHERE table_name = ? AND column_name = ? LIMIT 1`,
		tableName, columnName,
	).Row().Scan(&dataType)
	return dataType, err
}
