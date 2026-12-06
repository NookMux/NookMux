package storetest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// statementProbe 是记录器用例里一张现建的小表：布尔列与可空列给绑定的参数提供有类型的上下文。
type statementProbe struct {
	Id      int     `gorm:"primaryKey"`
	Enabled bool    `gorm:"column:enabled"`
	Tag     *string `gorm:"column:tag"`
}

func (statementProbe) TableName() string { return "statement_probes" }

// TestLiveSQLSnapshotRecorder 语句记录器在真实库上的行为：主库与日志库是两个句柄时，两个句柄发出的语句
// 都收集到并按发出的先后排列，绑定参数按方言内联（布尔写成 true，NULL 写成 NULL），出错的语句同样记下，
// 自检查询不进结果。句柄原来的日志器不输出任何内容（主库）、级别调到不记任何语句（日志库）时，收集到的
// 语句照样齐全。句柄的日志器在收集期间被换掉，或句柄被换成新打开的连接时，自检报错。
func TestLiveSQLSnapshotRecorder(t *testing.T) {
	target := Boot(t)

	// open 打开一个连到当前库的句柄，它的日志器不记也不输出任何内容。
	// Boot 登记的清理会关闭测试结束时留在 dbstore.DB、dbstore.LOG_DB 里的句柄。
	open := func() *dbstore.Handle {
		handle, err := dbstore.Open(target.Kind, target.DSN)
		if err != nil {
			t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
		}
		handle.Logger = gormlogger.Discard
		return handle
	}
	dbstore.DB, dbstore.LOG_DB = open(), open()
	// 主库句柄的日志器没有输出，日志库句柄的日志器级别调到 Silent。
	mainLogger, logLogger := gormlogger.Discard, gormlogger.Default.LogMode(gormlogger.Silent)
	dbstore.DB.Logger, dbstore.LOG_DB.Logger = mainLogger, logLogger
	if err := dbstore.DB.Migrator().CreateTable(&statementProbe{}); err != nil {
		t.Fatalf("建表 %s 失败: %v", statementProbe{}.TableName(), err)
	}

	// query 在 handle 上执行 sql 并把结果集读完。
	query := func(t *testing.T, handle *dbstore.Handle, sql string, args ...any) error {
		t.Helper()
		rows, err := handle.Raw(sql, args...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	}

	t.Run("两个句柄发出的语句按先后收集", func(t *testing.T) {
		got, err := collectStatements(func() {
			var probes []statementProbe
			if err := dbstore.DB.Model(&statementProbe{}).Where("? = ? AND ? = ?", clause.Column{Name: "enabled"}, true, clause.Column{Name: "tag"}, nil).Limit(1).Find(&probes).Error; err != nil {
				t.Fatalf("主库上的查询失败: %v", err)
			}
			if err := query(t, dbstore.LOG_DB, "SELECT 2"); err != nil {
				t.Fatalf("日志库上的查询失败: %v", err)
			}
			if err := query(t, dbstore.DB, "SELECT 3"); err != nil {
				t.Fatalf("主库上的查询失败: %v", err)
			}
		})
		if err != nil {
			t.Fatalf("collectStatements 失败: %v", err)
		}
		want := []string{
			fmt.Sprintf("SELECT * FROM %s WHERE %s = true AND %s = NULL LIMIT 1",
				dbstore.DB.Dialect.Quote(statementProbe{}.TableName()),
				dbstore.DB.Dialect.Quote("enabled"), dbstore.DB.Dialect.Quote("tag")),
			"SELECT 2",
			"SELECT 3",
		}
		if !slices.Equal(got, want) {
			t.Errorf("收集到的语句 = %q, want %q", got, want)
		}
		if dbstore.DB.Logger != mainLogger || dbstore.LOG_DB.Logger != logLogger {
			t.Errorf("收集结束后句柄的日志器 = %T、%T, want 复原为原来的日志器", dbstore.DB.Logger, dbstore.LOG_DB.Logger)
		}
	})

	t.Run("出错的语句同样记下", func(t *testing.T) {
		got, err := collectStatements(func() {
			// 表不存在，这条语句出错。
			if err := query(t, dbstore.DB, "SELECT * FROM ?", clause.Table{Name: "storetest_no_such_table"}); err == nil {
				t.Fatal("查询不存在的表没有报错")
			}
		})
		if err != nil {
			t.Fatalf("collectStatements 失败: %v", err)
		}
		if want := []string{"SELECT * FROM " + dbstore.DB.Dialect.Quote("storetest_no_such_table")}; !slices.Equal(got, want) {
			t.Errorf("收集到的语句 = %q, want %q", got, want)
		}
	})

	t.Run("句柄的日志器在收集期间被换掉时自检失败", func(t *testing.T) {
		_, err := collectStatements(func() {
			dbstore.DB.Logger = gormlogger.Default.LogMode(gormlogger.Silent)
			if err := query(t, dbstore.DB, "SELECT 4"); err != nil {
				t.Fatalf("主库上的查询失败: %v", err)
			}
		})
		if !errors.Is(err, errRecorderCheck) {
			t.Fatalf("collectStatements 的错误 = %v, want 记录器自检失败", err)
		}
		if !strings.Contains(err.Error(), "主库") {
			t.Errorf("自检的错误信息 = %q, want 指出是主库句柄", err.Error())
		}
	})

	t.Run("句柄在收集期间被换成新打开的连接时自检失败", func(t *testing.T) {
		original := dbstore.LOG_DB
		_, err := collectStatements(func() {
			dbstore.LOG_DB = open()
			if err := query(t, dbstore.LOG_DB, "SELECT 5"); err != nil {
				t.Fatalf("新打开的日志库句柄上的查询失败: %v", err)
			}
		})
		replacement := dbstore.LOG_DB
		dbstore.LOG_DB = original
		if closeErr := replacement.Close(); closeErr != nil {
			t.Errorf("关闭测试打开的日志库句柄失败: %v", closeErr)
		}
		if !errors.Is(err, errRecorderCheck) {
			t.Fatalf("collectStatements 的错误 = %v, want 记录器自检失败", err)
		}
		if !strings.Contains(err.Error(), "日志库") {
			t.Errorf("自检的错误信息 = %q, want 指出是日志库句柄", err.Error())
		}
	})
}
