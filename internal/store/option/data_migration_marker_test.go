package optionstore

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 本文件验证一次性迁移标记的读写把失败交给调用方：读取失败返回带着标记名与数据库原因的
// 错误，不报告「没有做过」；写入失败同样返回错误。两种情况都不输出 SysError，主库连接尚未
// 建立时读写都返回错误。

// markerUnderTest 是本文件的用例读写的一次性迁移标记。
const markerUnderTest = "data_migration.marker_under_test.v1.done"

// captureMarkerSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureMarkerSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// failOptionQueries 让 handle 上对 options 表的每一条读取语句在执行前以 injected 失败。
func failOptionQueries(t *testing.T, handle *dbstore.Handle, injected error) {
	t.Helper()

	const callback = "test:fail_option_queries"
	if err := handle.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册读取回调失败: %v", err)
	}
}

// failOptionWrites 让 handle 上对 options 表的每一条插入与更新语句在执行前以 injected 失败。
func failOptionWrites(t *testing.T, handle *dbstore.Handle, injected error) {
	t.Helper()

	fail := func(register func(name string, fn func(*gorm.DB)) error, stage string) {
		t.Helper()
		if err := register("test:fail_option_"+stage, func(tx *gorm.DB) {
			if tx.Statement.Table == "options" {
				_ = tx.AddError(injected)
			}
		}); err != nil {
			t.Fatalf("注册%s回调失败: %v", stage, err)
		}
	}
	fail(handle.Callback().Create().Before("gorm:create").Register, "create")
	fail(handle.Callback().Update().Before("gorm:update").Register, "update")
}

// storedMarkerValue 读回标记所在行的取值，行不存在时 found 为 false。
func storedMarkerValue(t *testing.T, marker string) (value string, found bool) {
	t.Helper()

	keys := []string{marker}
	var rows []Option
	if err := dbstore.DB.Where(map[string]any{"key": keys}).Find(&rows).Error; err != nil {
		t.Fatalf("读回标记 %s 失败: %v", marker, err)
	}
	if len(rows) == 0 {
		return "", false
	}
	return rows[0].Value, true
}

// TestIsDataMigrationDoneReflectsMarkerRow 标记不在表里时报告没有做过；MarkDataMigrationDone 写入
// 之后报告做过，取值为 true，其它配置行不动。重复写入不报错，取值不变。
func TestIsDataMigrationDoneReflectsMarkerRow(t *testing.T) {
	setupDeleteOptionsTestDB(t, "Notice")

	done, err := IsDataMigrationDone(markerUnderTest)
	if err != nil || done {
		t.Fatalf("标记不在表里时 IsDataMigrationDone = (%v, %v), want (false, nil)", done, err)
	}
	if err := MarkDataMigrationDone(markerUnderTest); err != nil {
		t.Fatalf("MarkDataMigrationDone 失败: %v", err)
	}
	done, err = IsDataMigrationDone(markerUnderTest)
	if err != nil || !done {
		t.Fatalf("标记写入之后 IsDataMigrationDone = (%v, %v), want (true, nil)", done, err)
	}
	if got, want := remainingOptionKeys(t), []string{"Notice", markerUnderTest}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("写入标记之后现存的配置项 = %q, want %q", got, want)
	}

	if err := MarkDataMigrationDone(markerUnderTest); err != nil {
		t.Fatalf("重复 MarkDataMigrationDone 失败: %v", err)
	}
	if value, found := storedMarkerValue(t, markerUnderTest); !found || value != "true" {
		t.Errorf("重复写入之后标记的取值 = %q（存在 %v）, want true", value, found)
	}
}

// TestIsDataMigrationDoneReturnsReadError 读取出错时返回带着标记名与数据库原因的错误，不把读取
// 失败报告成「没有做过」，也不输出 SysError。
func TestIsDataMigrationDoneReturnsReadError(t *testing.T) {
	handle := setupDeleteOptionsTestDB(t)
	errorLog := captureMarkerSysError(t)
	injected := errors.New("注入的标记读取失败")
	failOptionQueries(t, handle, injected)

	done, err := IsDataMigrationDone(markerUnderTest)

	if !errors.Is(err, injected) {
		t.Fatalf("读取出错时 IsDataMigrationDone 返回 (%v, %v), want 包装 %v 的错误", done, err, injected)
	}
	if done {
		t.Error("读取出错时不应报告标记已做过")
	}
	if !strings.Contains(err.Error(), markerUnderTest) {
		t.Errorf("错误 %q 里没有标记名 %s", err, markerUnderTest)
	}
	if errorLog.Len() > 0 {
		t.Errorf("读取出错不应输出 SysError，得到: %s", errorLog.String())
	}
}

// TestMarkDataMigrationDoneReturnsWriteError 写入标记的两步——建行、把取值写成 true——任何一步
// 出错都返回带着标记名与数据库原因的错误，也不输出 SysError。
func TestMarkDataMigrationDoneReturnsWriteError(t *testing.T) {
	injected := errors.New("注入的标记写入失败")
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{name: "建行出错", setup: func(*testing.T) {}},
		{name: "写取值出错", setup: func(t *testing.T) {
			t.Helper()
			if err := dbstore.DB.Create(&Option{Key: markerUnderTest, Value: ""}).Error; err != nil {
				t.Fatalf("写入取值为空的标记行失败: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := setupDeleteOptionsTestDB(t)
			tc.setup(t)
			errorLog := captureMarkerSysError(t)
			failOptionWrites(t, handle, injected)

			err := MarkDataMigrationDone(markerUnderTest)

			if !errors.Is(err, injected) {
				t.Fatalf("%s 时 MarkDataMigrationDone 返回 %v, want 包装 %v 的错误", tc.name, err, injected)
			}
			if !strings.Contains(err.Error(), markerUnderTest) {
				t.Errorf("错误 %q 里没有标记名 %s", err, markerUnderTest)
			}
			if errorLog.Len() > 0 {
				t.Errorf("%s 时不应输出 SysError，得到: %s", tc.name, errorLog.String())
			}
		})
	}
}

// TestDataMigrationMarkerWithoutMainDatabase 主库连接尚未建立时读写标记都返回错误：读不到标记
// 不能当作「没有做过」，标记也写不进去。
func TestDataMigrationMarkerWithoutMainDatabase(t *testing.T) {
	previous := dbstore.DB
	dbstore.DB = nil
	t.Cleanup(func() { dbstore.DB = previous })

	done, err := IsDataMigrationDone(markerUnderTest)
	if err == nil || done {
		t.Errorf("没有主库连接时 IsDataMigrationDone = (%v, %v), want 错误", done, err)
	}
	if err := MarkDataMigrationDone(markerUnderTest); err == nil {
		t.Error("没有主库连接时 MarkDataMigrationDone 没有返回错误")
	}
}
