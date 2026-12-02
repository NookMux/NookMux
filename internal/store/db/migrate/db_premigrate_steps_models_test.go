package dbmigrate

import (
	"fmt"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// openCopySchemaTestDB 打开一个内存 SQLite 库，只用来解析模型表结构。
func openCopySchemaTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// parseCopySchema 解析模型的表结构。
func parseCopySchema(t *testing.T, db *gorm.DB, model any) *schema.Schema {
	t.Helper()
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		t.Fatalf("解析模型 %T 失败: %v", model, err)
	}
	return stmt.Schema
}

// TestCopyStepsCoverMainDBModels 拷贝范围与建表范围是同一份清单：主库 AutoMigrate
// 清单里的每张表都有拷贝步骤——日志表由 IncludeLogs 决定，单独一步，其余表都在主库
// 拷贝步骤里。每个拷贝步骤自带的模型就是清单里的模型，步骤名就是模型的表名。
func TestCopyStepsCoverMainDBModels(t *testing.T) {
	db := openCopySchemaTestDB(t)

	stepModel := func(t *testing.T, step dbPreMigrateStep) *schema.Schema {
		t.Helper()
		owner, ok := step.(interface{ model() any })
		if !ok {
			t.Fatalf("拷贝步骤 %s 没有自带模型", step.Name())
		}
		return parseCopySchema(t, db, owner.model())
	}

	mainTables := map[string]bool{}
	for _, step := range dbPreMigrateMainSteps {
		sch := stepModel(t, step)
		if step.Name() != sch.Table {
			t.Errorf("拷贝步骤名 %s 与它的模型表名 %s 不一致", step.Name(), sch.Table)
		}
		if mainTables[sch.Table] {
			t.Errorf("表 %s 有多个拷贝步骤", sch.Table)
		}
		mainTables[sch.Table] = true
	}
	logSchema := stepModel(t, dbPreMigrateLogStep)
	if dbPreMigrateLogStep.Name() != logSchema.Table {
		t.Errorf("日志拷贝步骤名 %s 与它的模型表名 %s 不一致", dbPreMigrateLogStep.Name(), logSchema.Table)
	}
	if mainTables[logSchema.Table] {
		t.Errorf("日志表 %s 同时出现在主库拷贝步骤里", logSchema.Table)
	}

	copied := make(map[string]bool, len(mainTables)+1)
	for table := range mainTables {
		copied[table] = true
	}
	copied[logSchema.Table] = true
	for _, model := range mainDBModels() {
		sch := parseCopySchema(t, db, model)
		if !copied[sch.Table] {
			t.Errorf("表 %s 在主库 AutoMigrate 清单里，却没有对应的拷贝步骤", sch.Table)
		}
	}
}
