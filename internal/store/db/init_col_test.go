package dbstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/infra/db"
)

// dbTypeFlags 是 ChooseDB 打开某种主库后置位的数据库类型旗标。
type dbTypeFlags struct {
	sqlite     bool
	mysql      bool
	postgresql bool
	openGauss  bool
	kingbase   bool
	dm         bool
}

// 各主库的类型旗标：PostgreSQL、openGauss、金仓同属 PostgreSQL 家族，
// openGauss 与金仓另有自己的产品旗标。
var (
	flagsSQLite    = dbTypeFlags{sqlite: true}
	flagsMySQL     = dbTypeFlags{mysql: true}
	flagsPostgres  = dbTypeFlags{postgresql: true}
	flagsOpenGauss = dbTypeFlags{postgresql: true, openGauss: true}
	flagsKingbase  = dbTypeFlags{postgresql: true, kingbase: true}
	flagsDM        = dbTypeFlags{dm: true}
)

// allDBTypeFlags 依次列出六种主库的类型旗标。
var allDBTypeFlags = []dbTypeFlags{flagsSQLite, flagsMySQL, flagsPostgres, flagsOpenGauss, flagsKingbase, flagsDM}

// setDBTypeState 写入主库类型旗标与日志库类型，测试结束时复原。
func setDBTypeState(t *testing.T, flags dbTypeFlags, logSqlType string) {
	t.Helper()
	previousFlags := dbTypeFlags{
		sqlite:     db.UsingSQLite,
		mysql:      db.UsingMySQL,
		postgresql: db.UsingPostgreSQL,
		openGauss:  db.UsingOpenGauss,
		kingbase:   db.UsingKingbase,
		dm:         db.UsingDM,
	}
	previousLogSqlType := db.LogSqlType
	t.Cleanup(func() {
		db.UsingSQLite, db.UsingMySQL, db.UsingPostgreSQL = previousFlags.sqlite, previousFlags.mysql, previousFlags.postgresql
		db.UsingOpenGauss, db.UsingKingbase, db.UsingDM = previousFlags.openGauss, previousFlags.kingbase, previousFlags.dm
		db.LogSqlType = previousLogSqlType
	})
	db.UsingSQLite, db.UsingMySQL, db.UsingPostgreSQL = flags.sqlite, flags.mysql, flags.postgresql
	db.UsingOpenGauss, db.UsingKingbase, db.UsingDM = flags.openGauss, flags.kingbase, flags.dm
	db.LogSqlType = logSqlType
}

// reservedColQuote 给出引用标识符的引号：PostgreSQL、openGauss、金仓、达梦用
// 双引号，SQLite 与 MySQL 用反引号。
func reservedColQuote(dbType string) string {
	switch dbType {
	case db.DatabaseTypePostgreSQL, db.DatabaseTypeOpenGauss, db.DatabaseTypeKingbase, db.DatabaseTypeDM:
		return "\""
	}
	return "`"
}

// mainReservedColQuote 给出某种主库方言下引用标识符的引号。
func mainReservedColQuote(flags dbTypeFlags) string {
	if flags.postgresql || flags.dm {
		return "\""
	}
	return "`"
}

// TestInitColMainReservedCols 主库的 group、key 列按主库的类型旗标引用。
func TestInitColMainReservedCols(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "")
	for _, flags := range allDBTypeFlags {
		setDBTypeState(t, flags, db.DatabaseTypeSQLite)
		if err := InitCol(); err != nil {
			t.Fatalf("InitCol: %v", err)
		}
		quote := mainReservedColQuote(flags)
		if CommonGroupCol != quote+"group"+quote || CommonKeyCol != quote+"key"+quote {
			t.Errorf("旗标 %+v 下 group/key 列的引用形式 = %q / %q, want %q / %q", flags, CommonGroupCol, CommonKeyCol, quote+"group"+quote, quote+"key"+quote)
		}
	}
}

// TestInitColLogGroupColFollowsLogDB 日志库独立于主库时，LogGroupCol 只由
// 日志库类型决定，与主库是哪种数据库无关。
func TestInitColLogGroupColFollowsLogDB(t *testing.T) {
	// InitCol 只判断 LOG_SQL_DSN 是否为空，这里用一个非 DSN 的占位串。
	t.Setenv("LOG_SQL_DSN", "set")
	logTypes := []string{
		db.DatabaseTypeSQLite,
		db.DatabaseTypeMySQL,
		db.DatabaseTypePostgreSQL,
		db.DatabaseTypeOpenGauss,
		db.DatabaseTypeKingbase,
		db.DatabaseTypeDM,
	}
	for _, flags := range allDBTypeFlags {
		for _, logType := range logTypes {
			setDBTypeState(t, flags, logType)
			if err := InitCol(); err != nil {
				t.Fatalf("InitCol: %v", err)
			}
			mainQuote, logQuote := mainReservedColQuote(flags), reservedColQuote(logType)
			if LogGroupCol != logQuote+"group"+logQuote {
				t.Errorf("主库 %+v、日志库 %s：LogGroupCol = %q, want %q", flags, logType, LogGroupCol, logQuote+"group"+logQuote)
			}
			if CommonGroupCol != mainQuote+"group"+mainQuote || CommonKeyCol != mainQuote+"key"+mainQuote {
				t.Errorf("主库 %+v、日志库 %s：group/key 列的引用形式 = %q / %q, want %q / %q", flags, logType, CommonGroupCol, CommonKeyCol, mainQuote+"group"+mainQuote, mainQuote+"key"+mainQuote)
			}
		}
	}
}

// TestInitColLogGroupColFollowsMainDB 日志库与主库同库时（LOG_SQL_DSN 未设置或只含空白），LogGroupCol 等于
// CommonGroupCol，LogSqlType 不参与。
func TestInitColLogGroupColFollowsMainDB(t *testing.T) {
	for _, dsn := range []string{"", "   "} {
		t.Setenv("LOG_SQL_DSN", dsn)
		for _, flags := range allDBTypeFlags {
			for _, logType := range []string{db.DatabaseTypeSQLite, db.DatabaseTypeMySQL, db.DatabaseTypePostgreSQL, "unregistered"} {
				setDBTypeState(t, flags, logType)
				if err := InitCol(); err != nil {
					t.Fatalf("InitCol: %v", err)
				}
				if LogGroupCol != CommonGroupCol {
					t.Errorf("LOG_SQL_DSN %q、主库 %+v、LogSqlType %s：LogGroupCol = %q, want 等于 CommonGroupCol %q", dsn, flags, logType, LogGroupCol, CommonGroupCol)
				}
			}
		}
	}
}

// TestInitColRejectsUnregisteredLogDB 日志库独立于主库而日志库类型未登记时
// InitCol 报错，且不改动任何引用形式。
func TestInitColRejectsUnregisteredLogDB(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "set")
	setDBTypeState(t, flagsPostgres, db.DatabaseTypeMySQL)
	if err := InitCol(); err != nil {
		t.Fatalf("InitCol: %v", err)
	}
	before := CommonGroupCol + " " + CommonKeyCol + " " + LogGroupCol

	db.LogSqlType = "unregistered"
	err := InitCol()
	if err == nil {
		t.Fatal("日志库类型未登记时 InitCol 没有报错")
	}
	if !strings.Contains(err.Error(), "unregistered") {
		t.Errorf("错误信息 %q 未指出未登记的日志库类型", err)
	}
	if after := CommonGroupCol + " " + CommonKeyCol + " " + LogGroupCol; after != before {
		t.Errorf("InitCol 报错后引用形式被改动：报错前 %q，报错后 %q", before, after)
	}
}

// TestChooseDBPropagatesInitColError ChooseDB 在连接打开后重算引用形式，
// 日志库类型未登记时该错误由 ChooseDB 返回；连接本身打不开时返回的是打开
// 连接的错误。
func TestChooseDBPropagatesInitColError(t *testing.T) {
	previousPath := db.SQLitePath
	db.SQLitePath = filepath.Join(t.TempDir(), "choose-db.db")
	t.Cleanup(func() { db.SQLitePath = previousPath })
	setDBTypeState(t, dbTypeFlags{}, "unregistered")
	// 主库走 SQLite：SQL_DSN 为空，不触达任何数据库服务。
	t.Setenv("SQL_DSN", "")
	t.Setenv("LOG_SQL_DSN", "set")

	handle, err := ChooseDB("SQL_DSN", false)
	if err == nil || !strings.Contains(err.Error(), "未登记的日志库类型") {
		t.Fatalf("ChooseDB 的错误 = %v, want 日志库类型未登记", err)
	}
	if handle != nil {
		if sqlDB, dbErr := handle.SQLDB(); dbErr == nil {
			if closeErr := sqlDB.Close(); closeErr != nil {
				t.Errorf("关闭连接失败: %v", closeErr)
			}
		}
	}

	t.Setenv("SQL_DSN", "unsupported://placeholder")
	if _, err := ChooseDB("SQL_DSN", false); err == nil || !strings.Contains(err.Error(), "无法识别的 DSN") {
		t.Fatalf("DSN 无法识别时 ChooseDB 的错误 = %v, want 无法识别的 DSN", err)
	}
}
