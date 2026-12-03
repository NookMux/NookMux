package dbmigrate

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm/schema"
)

// 这里的用例是主库模型的结构对账，不连数据库：用 schema.Parse 解析主库 AutoMigrate 清单 mainDBModels 里的
// 每个模型，核对建表清单与拷贝步骤的对应关系、长文本列与 JSON 列的声明、string 列的长度声明、type 标签的
// 取值。模型的标签或清单有变化时，失败信息给出表名、字段与处理办法。列清单登记的是解析后的「表名.列名」，
// 按 mainDBModels 的顺序、模型内按字段的声明顺序排列；取值清单按字母顺序排列。

// parsedMainModel 是一个模型和它解析出的表结构。
type parsedMainModel struct {
	model any
	sch   *schema.Schema
}

// parseMainModelSchemas 用 schema.Parse 解析主库 AutoMigrate 清单里的全部模型，按清单顺序返回。解析使用
// GORM 默认的命名策略与本次调用独享的缓存，不依赖数据库连接。
func parseMainModelSchemas(t *testing.T) []parsedMainModel {
	t.Helper()
	models := mainDBModels()
	cache := &sync.Map{}
	parsed := make([]parsedMainModel, 0, len(models))
	for _, model := range models {
		sch, err := schema.Parse(model, cache, schema.NamingStrategy{})
		if err != nil {
			t.Fatalf("解析模型 %T 失败: %v", model, err)
		}
		parsed = append(parsed, parsedMainModel{model: model, sch: sch})
	}
	return parsed
}

// autoMigrateColumns 返回模型里由 AutoMigrate 建出的列对应的字段，按字段的声明顺序：有列名且不忽略迁移的字段。
func autoMigrateColumns(sch *schema.Schema) []*schema.Field {
	var fields []*schema.Field
	for _, field := range sch.Fields {
		if field.DBName != "" && !field.IgnoreMigration {
			fields = append(fields, field)
		}
	}
	return fields
}

// modelColumnLabel 是断言信息里一列的写法：表名.列名，括号里是模型类型与字段名。
func modelColumnLabel(sch *schema.Schema, field *schema.Field) string {
	return fmt.Sprintf("%s.%s（%s.%s）", sch.Table, field.DBName, sch.ModelType.String(), field.Name)
}

// copyStepSchema 是一个拷贝步骤和它自带的模型解析出的表结构。
type copyStepSchema struct {
	step dbPreMigrateStep
	sch  *schema.Schema
}

// copyStepSchemas 解析全部拷贝步骤（主库各表的 dbPreMigrateMainSteps 与日志表的 dbPreMigrateLogStep）自带的
// 模型，按清单顺序返回。
func copyStepSchemas(t *testing.T) []copyStepSchema {
	t.Helper()
	steps := append(slices.Clone(dbPreMigrateMainSteps), dbPreMigrateLogStep)
	parsed := make([]copyStepSchema, 0, len(steps))
	for _, step := range steps {
		owner, ok := step.(interface{ model() any })
		if !ok {
			t.Fatalf("拷贝步骤 %s 没有自带模型", step.Name())
		}
		sch, err := schema.Parse(owner.model(), &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatalf("解析拷贝步骤 %s 的模型 %T 失败: %v", step.Name(), owner.model(), err)
		}
		parsed = append(parsed, copyStepSchema{step: step, sch: sch})
	}
	return parsed
}

// TestSchemaRegistryMatchesCopySteps 守住「主库 AutoMigrate 建出的每张表都有且只有一个拷贝步骤，拷贝步骤
// 拷贝的每张表都由 AutoMigrate 建出，两边是同一个模型」。建表清单取自 mainDBModels，拷贝清单取自各步骤
// 自带的模型，两边都从代码里取。新增或删除主库模型、拷贝步骤时两边一起改；步骤名与模型表名是否一致由
// TestCopyStepsCoverMainDBModels 核对。
func TestSchemaRegistryMatchesCopySteps(t *testing.T) {
	models := parseMainModelSchemas(t)
	registry := make(map[string]reflect.Type, len(models))
	for _, parsed := range models {
		if seen, dup := registry[parsed.sch.Table]; dup {
			t.Errorf("主库 AutoMigrate 清单 mainDBModels 里表 %s 出现了两次：%s 与 %s，只保留一个模型",
				parsed.sch.Table, seen, parsed.sch.ModelType)
			continue
		}
		registry[parsed.sch.Table] = parsed.sch.ModelType
	}

	steps := copyStepSchemas(t)
	copied := make(map[string]copyStepSchema, len(steps))
	for _, step := range steps {
		if first, dup := copied[step.sch.Table]; dup {
			t.Errorf("表 %s 有两个拷贝步骤：%s（%s）与 %s（%s），只保留一个",
				step.sch.Table, first.step.Name(), first.sch.ModelType, step.step.Name(), step.sch.ModelType)
			continue
		}
		copied[step.sch.Table] = step
	}

	for _, parsed := range models {
		step, ok := copied[parsed.sch.Table]
		switch {
		case !ok:
			t.Errorf("表 %s（%s）在主库 AutoMigrate 清单 mainDBModels 里，却没有拷贝步骤：跨库迁移到不了这张表。"+
				"在 dbPreMigrateMainSteps 里为它加一个 gormTableCopyStep", parsed.sch.Table, parsed.sch.ModelType)
		case step.sch.ModelType != parsed.sch.ModelType:
			t.Errorf("表 %s 的拷贝步骤 %s 用的模型是 %s，AutoMigrate 清单里的是 %s，两边改成同一个模型",
				parsed.sch.Table, step.step.Name(), step.sch.ModelType, parsed.sch.ModelType)
		}
	}
	for _, step := range steps {
		if _, ok := registry[step.sch.Table]; !ok {
			t.Errorf("拷贝步骤 %s 拷贝的表 %s（%s）不在主库 AutoMigrate 清单 mainDBModels 里：迁移时目标库建不出这张表。"+
				"把模型加进 mainDBModels，或删掉这个拷贝步骤", step.step.Name(), step.sch.Table, step.sch.ModelType)
		}
	}
}

// schemaTextAndJSONColumns 登记主库模型里声明了 type:text 或 type:json 的列。
var schemaTextAndJSONColumns = []string{
	"channels.key",
	"channels.other",
	"channels.models",
	"channels.model_mapping",
	"channels.other_info",
	"channels.setting",
	"channels.param_override",
	"channels.header_override",
	"channels.channel_info",
	"channels.settings",
	"ticket_entries.content",
	"tokens.model_limits",
	"tokens.model_mapping",
	"users.setting",
	"passkey_credentials.public_key",
	"passkey_credentials.transports",
	"options.value",
	"logs.content",
	"logs.ua",
	"logs.x_title",
	"logs.http_referer",
	"logs.other",
	"login_encryption_keys.private_key_pem",
	"models.description",
	"models.endpoints",
	"models.input_modalities",
	"models.output_modalities",
	"models.capabilities",
	"vendors.description",
	"prefill_groups.items",
	"audit_logs.before_data",
	"audit_logs.after_data",
}

// TestSchemaTextAndJSONColumns 守住两件事：
//   - schemaTextAndJSONColumns 里的每一列仍然声明着 type:text 或 type:json，清单只增不减：可超长的文本列
//     （JSON 配置、模型列表、日志正文等）靠显式声明才能在六个库上建出放得下长内容的列。新增 text 或 json
//     列时把它补进清单；清单里的列不再这样声明时用例失败，恢复声明，或确认该列已下线后从清单里删去。
//   - 按 JSON 存取的列（解析后带 SERIALIZER:json 标签，或 Go 类型为 map、结构体切片）只允许声明
//     type:text 或 type:json：自由形态的 JSON 文本用 type:text，结构化的 JSON 对象用 type:json。
func TestSchemaTextAndJSONColumns(t *testing.T) {
	declared := make(map[string]bool)
	for _, name := range schemaTextAndJSONColumns {
		declared[name] = true
	}

	seen := make(map[string]bool)
	var unlisted []string
	for _, parsed := range parseMainModelSchemas(t) {
		for _, field := range autoMigrateColumns(parsed.sch) {
			column := parsed.sch.Table + "." + field.DBName
			if isTextOrJSONColumn(field) {
				seen[column] = true
				if !declared[column] {
					unlisted = append(unlisted, modelColumnLabel(parsed.sch, field))
				}
			}
			if isJSONColumn(field) && !isTextOrJSONColumn(field) {
				t.Errorf("列 %s 按 JSON 存取，只允许声明 type:text 或 type:json，现在的 type 取值是 %q；"+
					"自由形态的 JSON 文本用 type:text，结构化的 JSON 对象用 type:json",
					modelColumnLabel(parsed.sch, field), field.TagSettings["TYPE"])
			}
		}
	}
	for _, name := range schemaTextAndJSONColumns {
		if !seen[name] {
			t.Errorf("schemaTextAndJSONColumns 登记的 %s 不再声明 type:text 或 type:json；"+
				"恢复它的声明，或确认该列已下线后从清单里删去", name)
		}
	}
	if len(unlisted) > 0 {
		t.Logf("尚未登记进 schemaTextAndJSONColumns 的 text、json 列（请补进清单）：列 %s", strings.Join(unlisted, "、列 "))
	}
}

// isTextOrJSONColumn 判断字段是否声明了 type:text 或 type:json。
func isTextOrJSONColumn(field *schema.Field) bool {
	typeTag := field.TagSettings["TYPE"]
	return strings.EqualFold(typeTag, "text") || strings.EqualFold(typeTag, "json")
}

// jsonSerializerType 是 GORM 内置 JSON 序列化器的类型。
var jsonSerializerType = reflect.TypeOf(schema.JSONSerializer{})

// isJSONColumn 判断一列是否按 JSON 存取：解析后带 SERIALIZER:json 标签（字段上的序列化器是 GORM 的 JSON
// 序列化器），或去掉指针后的 Go 类型是 map、结构体切片。
func isJSONColumn(field *schema.Field) bool {
	if field.Serializer != nil && reflect.TypeOf(field.Serializer) == jsonSerializerType {
		return true
	}
	goType := field.IndirectFieldType
	if goType.Kind() == reflect.Map {
		return true
	}
	return (goType.Kind() == reflect.Slice || goType.Kind() == reflect.Array) && goType.Elem().Kind() == reflect.Struct
}

// schemaUntypedStringColumns 登记既不带 type 也不带 size 的 string 列，它们的长度由各方言的默认值决定。
var schemaUntypedStringColumns = []string{
	"channels.open_ai_organization",
	"channels.test_model",
	"channels.name",
	"channels.base_url",
	"channels.tag",
	"tokens.name",
	"tokens.allow_ips",
	"tokens.group",
	"users.username",
	"users.password",
	"users.display_name",
	"users.email",
	"users.github_id",
	"users.linux_do_id",
	"options.key",
	"redemptions.name",
	"abilities.tag",
	"logs.username",
	"logs.token_name",
	"logs.model_name",
	"logs.channel_name",
	"logs.group",
	"logs.ip",
	"top_ups.status",
	"dynamic_ratio_rules.group",
	"dynamic_ratio_rules.models",
	"dynamic_ratio_rules.weekdays",
	"dynamic_ratio_rules.start_time",
	"dynamic_ratio_rules.end_time",
}

// TestSchemaUntypedStringColumns 守住「新增的 string 列带 size 或 type」：不带 type 也不带 size 的 string 列
// 与 schemaUntypedStringColumns 逐项一致。新出现的这样的列让用例失败——给它带上 size（如 size:64）或
// type（长文本用 type:text）；确实要沿用各方言默认长度的，把「表名.列名」登记进清单。清单里的列带上
// size 或 type 之后，把它的条目从清单里删去。
func TestSchemaUntypedStringColumns(t *testing.T) {
	registered := make(map[string]bool)
	for _, name := range schemaUntypedStringColumns {
		registered[name] = true
	}

	seen := make(map[string]bool)
	for _, parsed := range parseMainModelSchemas(t) {
		for _, field := range autoMigrateColumns(parsed.sch) {
			if !isUntypedStringColumn(field) {
				continue
			}
			column := parsed.sch.Table + "." + field.DBName
			seen[column] = true
			if !registered[column] {
				t.Errorf("列 %s 不带 type 也不带 size，长度由各方言的默认值决定；"+
					"给它带上 size 或 type（长文本用 type:text），确实要沿用各方言默认长度的，把 %s 登记进 schemaUntypedStringColumns",
					modelColumnLabel(parsed.sch, field), column)
			}
		}
	}
	for _, name := range schemaUntypedStringColumns {
		if !seen[name] {
			t.Errorf("schemaUntypedStringColumns 登记的 %s 现在带上了 size 或 type，或已不再是 AutoMigrate 建出的 string 列；"+
				"从清单里删去这一条", name)
		}
	}
}

// isUntypedStringColumn 判断一列是不是不带 type 也不带 size 的 string 列：没有 type 与 size 标签、不经序列化器
// 存取，解析出的数据类型是 string。
func isUntypedStringColumn(field *schema.Field) bool {
	return field.TagSettings["TYPE"] == "" && field.TagSettings["SIZE"] == "" &&
		field.Serializer == nil && field.DataType == schema.String
}

// schemaTypeTagValues 登记主库模型的 type 标签里出现过的全部取值。
var schemaTypeTagValues = []string{
	"bigint",
	"char(32)",
	"char(64)",
	"int",
	"json",
	"text",
	"varchar(10)",
	"varchar(1024)",
	"varchar(128)",
	"varchar(16)",
	"varchar(255)",
	"varchar(256)",
	"varchar(32)",
	"varchar(50)",
	"varchar(512)",
	"varchar(64)",
}

// TestSchemaTypeTagValues 守住「type 标签只用登记过的取值」：主库模型里出现过的 type 取值与
// schemaTypeTagValues 逐项一致。每个取值都对应六种数据库各自的建列写法，出现新的取值时用例失败——
// 先在六个库上确认建列与读写都可用，再把它登记进清单；已登记的取值不再有列在使用时，从清单里删去。
func TestSchemaTypeTagValues(t *testing.T) {
	registered := make(map[string]bool)
	for _, name := range schemaTypeTagValues {
		registered[name] = true
	}

	// firstUse 记录每个取值第一个用到它的列。
	firstUse := make(map[string]string)
	for _, parsed := range parseMainModelSchemas(t) {
		for _, field := range autoMigrateColumns(parsed.sch) {
			typeTag := field.TagSettings["TYPE"]
			if typeTag == "" {
				continue
			}
			if _, ok := firstUse[typeTag]; !ok {
				firstUse[typeTag] = modelColumnLabel(parsed.sch, field)
			}
		}
	}

	names := make([]string, 0, len(firstUse))
	for name := range firstUse {
		names = append(names, name)
	}
	for name := range registered {
		if _, ok := firstUse[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		first, inUse := firstUse[name]
		switch {
		case !inUse:
			t.Errorf("schemaTypeTagValues 登记的 type 取值 %q 现在没有列在使用，从清单里删去", name)
		case !registered[name]:
			t.Errorf("列 %s 用了没有登记的 type 取值 %q；新的取值先在六个数据库上确认建列与读写都可用，再登记进 schemaTypeTagValues",
				first, name)
		}
	}
}
