package dbmigrate

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestLiveInitDBColumnsMatchModels 主节点在空库上走一遍生产启动路径之后，主库 AutoMigrate 清单 mainDBModels 里的
// 每个模型、每个字段都在库里对应一列：按模型解析出的建表字段（有列名且不忽略迁移的字段）逐列核对 HasColumn。
// 六种数据库的驱动都经 ColumnTypes 报出每一列的类型名，用例另外要求报出的每一列类型名非空、模型的每一列都在
// 报出的清单里。模型与库结构对不上时，失败信息给出库种类、表名与字段。
func TestLiveInitDBColumnsMatchModels(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	migrator := dbstore.DB.Migrator()
	for _, model := range mainDBModels() {
		sch := parseCopySchema(t, dbstore.DB.DB, model)
		columns, err := migrator.ColumnTypes(model)
		if err != nil {
			t.Fatalf("列出 %s 库表 %s 的列失败: %v", target.Kind, sch.Table, err)
		}
		reported := make(map[string]bool, len(columns))
		for _, column := range columns {
			reported[column.Name()] = true
			if column.DatabaseTypeName() == "" {
				t.Errorf("%s 库表 %s 的列 %s 没有报出类型名", target.Kind, sch.Table, column.Name())
			}
		}

		for _, field := range autoMigrateColumns(sch) {
			if !migrator.HasColumn(model, field.DBName) {
				t.Errorf("%s 库 InitDB 之后表 %s 缺少列 %s（%s.%s）",
					target.Kind, sch.Table, field.DBName, sch.ModelType.String(), field.Name)
				continue
			}
			if !reported[field.DBName] {
				t.Errorf("%s 库表 %s 的列 %s（%s.%s）存在，ColumnTypes 没有报出这一列",
					target.Kind, sch.Table, field.DBName, sch.ModelType.String(), field.Name)
			}
		}
	}
}
