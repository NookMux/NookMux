package dbmigrate

import (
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
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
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
	"os"
	"strings"
	"time"
)

// InitDB 打开主库连接并执行数据库迁移。AutoMigrate 需要引用全部资源包的
// 模型，因此迁移编排位于 dbmigrate 而非 dbstore（放 dbstore 会与资源包
// 反向依赖成环）。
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
			return nil
		}
		// TODO: delete this line when most users have upgraded
		//_, _ = sqlDB.Exec("ALTER TABLE channels MODIFY model_mapping TEXT;")
		common.SysLog("database migration started")
		err = migrateDB()
		return err
	} else {
		common.FatalLog(err)
	}
	return err
}

// InitLogDB 打开日志库连接并执行日志库的迁移。LOG_SQL_DSN 去掉首尾空白后为空时日志库与主库
// 同库：不打开独立的日志库，日志库句柄就是主库句柄（判空口径与 ChooseDB 相同），Log 表已随
// 主库建出，只在主节点上回填历史日志；独立日志库先 AutoMigrate 再回填。回填出错即返回错误，
// 由启动流程终止启动，与主库 InitDB 的做法一致。
func InitLogDB() (err error) {
	if strings.TrimSpace(os.Getenv("LOG_SQL_DSN")) == "" {
		dbstore.LOG_DB = dbstore.DB
		// 日志与主库同库：Log 表已由 migrateDB 的 AutoMigrate 处理，这里仅做数据回填。
		if common.IsMasterNode {
			if err := backfillLogColumns(); err != nil {
				return err
			}
		}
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
			return nil
		}
		common.SysLog("database migration started")
		err = migrateLOGDB()
		if err != nil {
			return err
		}
		// 独立日志库：AutoMigrate 完成后回填历史日志。
		if err := backfillLogColumns(); err != nil {
			return err
		}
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

func migrateDB() error {
	// 清理旧版唯一约束/索引，防止 GORM AutoMigrate 的 MigrateColumnUnique 报 SQLSTATE 42704。
	// 详见 cleanupLegacyUniqueIndexes 与 dbstore.CleanupLegacyUniqueConstraints 的注释。
	// 清理出错时迁移就此失败，不带着旧约束进入 AutoMigrate。
	if err := cleanupLegacyUniqueIndexes(); err != nil {
		return err
	}

	// PostgreSQL：把旧库中可能漂移成 json/jsonb 的渠道 JSON-like 列改回 TEXT，
	// 避免写入空字符串/非 JSON 内容时触发 SQLSTATE 22P02。必须在 AutoMigrate 之前执行。
	if err := cleanupLegacyChannelJSONColumns(); err != nil {
		return err
	}

	// PostgreSQL：把旧版 tokens.model_limits 从 varchar(1024) 迁移为 text，
	// 避免超过 1024 字符的模型限制字符串写入失败。必须在 AutoMigrate 之前执行。
	if err := migrateTokenModelLimitsToText(); err != nil {
		return err
	}

	// 定制音色去 MiniMax 化：旧表 minimax_voices 重命名为 voices。必须在 AutoMigrate 之前执行。
	if err := renameLegacyMinimaxVoicesTable(); err != nil {
		return err
	}

	// 已下线功能的旧列、旧表在 AutoMigrate 之前删除：SQLite 上删列会重建表，表上的
	// 索引随旧表一起消失，由随后的 AutoMigrate 建齐。
	if err := dbcleanup.CleanupRemovedOAuth(); err != nil {
		return err
	}
	if err := dbcleanup.CleanupRemovedQuotaDataCacheStats(dbstore.DB.DB); err != nil {
		return err
	}

	// 达梦：把布尔字段默认值字面量 true/false 归一为 1/0，避免驱动列迁移
	// 比较误判漂移后生成达梦不支持的 DEFAULT true/false 表达式。
	if dbstore.DB.Kind() == dialect.Dameng {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(dbstore.DB.DB, mainDBModels()); err != nil {
			return err
		}
	}

	err := dbstore.DB.AutoMigrate(mainDBModels()...)
	if err != nil {
		return err
	}

	// 存量邮箱规范化回填（幂等，marker 控制只完整执行一次；主节点执行）。
	if common.IsMasterNode {
		if err := backfillEmailNormalization(); err != nil {
			return err
		}
	}

	// 历史令牌 key 补默认密钥前缀（sk-），统一为完整密钥存储形态。
	// 须在 AutoMigrate 扩宽 tokens.key 列之后执行。
	if err := migrateTokenKeyPrefixes(); err != nil {
		return err
	}

	if err := userstore.CleanupEmptyAccessTokens(); err != nil {
		return err
	}
	// 旧版 stored_images / stored_videos 分表合并为 stored_media 单表，须在
	// AutoMigrate 创建 stored_media 之后执行。
	if err := mergeLegacyStoredMediaTables(); err != nil {
		return err
	}
	if err := dbcleanup.CleanupRemovedChatPlaygroundData(); err != nil {
		return err
	}
	if err := dbcleanup.CleanupRemovedTokenSetting(); err != nil {
		return err
	}
	if err := dbcleanup.CleanupRemovedMultimodalTextMode(); err != nil {
		return err
	}
	// 在用配置键以小写旧写法存着的行先归到规范键：加载配置时按规范键精确匹配。
	if err := dbcleanup.NormalizeLegacyOptionKeys(); err != nil {
		return err
	}
	if err := dbcleanup.CleanupRemovedOptions(); err != nil {
		return err
	}
	return nil
}

func migrateLOGDB() error {
	var err error
	if dbstore.LOG_DB.Kind() == dialect.Dameng {
		if err := dbstore.NormalizeDMBoolDefaultLiterals(dbstore.LOG_DB.DB, []any{&logstore.Log{}}); err != nil {
			return err
		}
	}
	if err = dbstore.LOG_DB.AutoMigrate(&logstore.Log{}); err != nil {
		return err
	}
	return nil
}

// mainDBModels 主库 AutoMigrate 模型清单，由 migrateDB 与跨库 DDL 兼容性测试共用。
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
// 取舍见 legacyUniqueConstraint，按 h 的方言取舍。启动迁移 migrateDB、存量库的对账迁移与数据库预迁移的目标库建图
// 共用这一个函数。
//
// 根因：GORM AutoMigrate 的 MigrateColumnUnique 会查询 information_schema.table_constraints，
// 如果检测到列有 UNIQUE 约束而模型定义中 field.Unique 为 false（因为用的是 uniqueIndex tag），
// 就会调用 DropConstraint（不带 IF EXISTS），导致 SQLSTATE 42704。
//
// 它在 AutoMigrate 之前执行，动态查询并删除所有相关的旧 UNIQUE 约束和索引。
// 任何一张表清理出错都原样返回，由调用方终止迁移。
func dropLegacyUniqueIndexes(h *dbstore.Handle) error {
	return dropLegacyUniqueConstraints(h.DB, legacyUniqueConstraintsFor(h.Dialector.Name()))
}

// cleanupLegacyUniqueIndexes 是启动迁移里清理旧版唯一约束与索引的入口，作用于主库句柄；清理本身见
// dropLegacyUniqueIndexes。
func cleanupLegacyUniqueIndexes() error {
	return dropLegacyUniqueIndexes(dbstore.DB)
}

// isPostgreSQLFamily 判断主库句柄是否连着 PostgreSQL 家族的数据库（PostgreSQL、openGauss、金仓）。
func isPostgreSQLFamily(h *dbstore.Handle) bool {
	return h.Dialect.Family() == dialect.FamilyPostgreSQL
}

// alterLegacyChannelJSONColumnsToText 把 h 所连的 PostgreSQL 系数据库里可能漂移成 json/jsonb 的渠道 JSON-like 列
// 改回 TEXT。当前模型意图是把这些字段当作 JSON 文本存储（TEXT），这样写入空字符串或非 JSON 内容不会被
// PostgreSQL 校验拒绝。启动迁移 migrateDB 与存量库的对账迁移共用这一个函数。
//
// 仅 PostgreSQL 系（PostgreSQL / openGauss / 金仓）执行，其余数据库无操作。必须在
// AutoMigrate(&Channel{}) 之前执行，以免 AutoMigrate 检测到类型不一致时再触发列类型变更或报错。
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

// cleanupLegacyChannelJSONColumns 是启动迁移里这一项处理的入口，作用于主库句柄；处理本身见
// alterLegacyChannelJSONColumnsToText。
func cleanupLegacyChannelJSONColumns() error {
	return alterLegacyChannelJSONColumnsToText(dbstore.DB)
}

// alterChannelColumnToTextIfJSON 检查指定列的数据类型，若为 json/jsonb 则转为 text。
// 仅 PostgreSQL 系调用。使用 information_schema 探测类型，避免硬编码 schema。
//
// 表或列尚不存在（首次初始化）时没有可转换的列，由 AutoMigrate 建出；此外的查询失败与
// ALTER 失败都返回带表名、列名的错误。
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
	// 表名/列名来自常量，不拼接外部输入，避免 SQL 注入。
	stmt := fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN %s TYPE text USING %s::text`, tableName, columnName, columnName)
	if err := dbHandle.Exec(stmt).Error; err != nil {
		return fmt.Errorf("failed to migrate channel column %s.%s from JSON to TEXT: %w", tableName, columnName, err)
	}
	common.SysLog(fmt.Sprintf("migrated channel column %s.%s from JSON to TEXT", tableName, columnName))
	return nil
}

// alterLegacyTokenModelLimitsToText 把 h 所连的 PostgreSQL 系数据库里旧库的 tokens.model_limits 列
// 从 varchar(1024) 改为 text。旧版定义为 varchar(1024)，当模型限制字符串超过 1024 字符时
// PostgreSQL 会写入失败。启动迁移 migrateDB 与存量库的对账迁移共用这一个函数。
//
// 仅 PostgreSQL 系（PostgreSQL / openGauss / 金仓）执行，其余数据库无操作。必须在
// AutoMigrate(&Token{}) 之前执行，以免 AutoMigrate 检测到类型不一致时再触发列类型变更或报错。
//
// 幂等：列类型已经是 text 时跳过。表或列尚不存在（首次初始化）时由 AutoMigrate 建出；
// 此外的查询失败与 ALTER 失败都返回错误，由调用方终止迁移。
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
	// 表名/列名来自常量，不拼接外部输入，避免 SQL 注入。
	stmt := `ALTER TABLE tokens ALTER COLUMN model_limits TYPE text`
	if err := h.Exec(stmt).Error; err != nil {
		return fmt.Errorf("failed to migrate tokens.model_limits to text: %w", err)
	}
	common.SysLog("migrated tokens.model_limits to text")
	return nil
}

// migrateTokenModelLimitsToText 是启动迁移里这一项处理的入口，作用于主库句柄；处理本身见
// alterLegacyTokenModelLimitsToText。
func migrateTokenModelLimitsToText() error {
	return alterLegacyTokenModelLimitsToText(dbstore.DB)
}

// columnDataType 查出 tableName.columnName 在库里的数据类型，供 PostgreSQL 系在 AutoMigrate
// 之前判断列是否需要转换。表或列尚不存在（首次初始化）时返回 sql.ErrNoRows，此外的查询
// 失败原样返回。
func columnDataType(handle *gorm.DB, tableName, columnName string) (string, error) {
	var dataType string
	err := handle.Raw(
		`SELECT data_type FROM information_schema.columns WHERE table_name = ? AND column_name = ? LIMIT 1`,
		tableName, columnName,
	).Row().Scan(&dataType)
	return dataType, err
}
