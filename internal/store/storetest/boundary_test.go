package storetest

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"gorm.io/gorm"
)

// 守门：Gate A 约束全仓的非测试文件，Gate B 的 B1 到 B4 约束资源包与 internal/store/account 的非测试
// 文件，B5 约束全模块里经句柄或 GORM 写出 SQL 的位置（测试文件同样受检）。规则编号出现在报错信息与
// boundary_allow.txt 里。
//
// Gate A（全仓非测试文件）：
//   - A1 internal/store 之外不得导入 GORM、数据库驱动与 database/sql。
//   - A2 internal/store 之外不得引用 dbstore.DB / dbstore.LOG_DB，不得调用 dbstore.Open /
//     dbstore.NewHandle，引用的其它 dbstore 标识符必须在白名单里。
//   - A3 只有 _test.go 文件可以导入 controller/testsupport；只有 _test.go 文件与 testsupport
//     自己可以导入 storetest。
//   - A4 导入 internal/infra/db 的文件只有例外清单里 A4 条目列出的那些。
//
// Gate B（B1 到 B4 约束资源包与 internal/store/account 的非测试文件；B5 的检查范围见 B5 一条）：
//   - B1 不得导入 internal/infra/db、dbmigrate、accountstore、database/sql 与任何数据库驱动；
//     从 gorm.io 只能导入 gorm.io/gorm 与 gorm.io/gorm/clause。
//   - B2 不得绕过句柄使用 GORM：GORM 的导出方法与导出字段里，句柄自己声明的方法与设计放行的名字
//     （Create、First、Find 等收尾方法与 Error、RowsAffected）之外的，一律不得作为选择器出现；
//     禁用清单以 GORM 的导出接口面为准，由反射逐项核对归类，其中 Get 与 Name 只对写法上能确认是
//     句柄的接收者检查。另不得读取句柄的导出字段 Dialect（方言实现只经句柄的方法使用），不得经
//     句柄的 SQLDB 取连接池、在连接池上执行 SQL，不得读取句柄内嵌的 .DB，从 GORM 根包只用
//     gorm.DeletedAt，不得出现 *gorm.DB。
//   - B3 SQL 文本只写六库通用的部分：句柄各方法的实参、First / Take / Last / Find / FirstOrInit /
//     FirstOrCreate / Delete 的内联条件、dbstore.Expr 的 SQL、Pluck 的列，以及 clause.Expr、
//     clause.NamedExpr 字面量的 SQL 都做闭集判定，文本不得含引用符、分号、各库专有写法与裸的
//     保留字列名；clause.Column 的字面量写字段名，原始列只来自句柄的 TimeBucket；clause.Table 的 Raw
//     同样受检；clause.Join 的 Type、clause.Locking 的 Strength 与 Options 是原样写出的 SQL 文本，
//     只能是字符串字面量或包级字符串常量并受文本规则约束，Join 的 Type 另允许 clause 包的连接
//     类型常量，Locking 的 Strength 另允许 clause 包的锁强度常量；clause.Insert、clause.Update、
//     clause.Delete 的 Modifier 不得书写。
//   - B4 同一条调用链上出现 Limit 或 Offset 后，不得以 Delete 或 Update 类方法结尾。
//   - B5 SQL 片段里不出现标识符：全模块里经 dbstore 句柄或 GORM 连接写出的 SQL 片段（字符串字面量与
//     字符串常量，测试文件里的同样受检）去掉单引号字符串与 ? 之后，每个单词要么在关键字表里，要么是
//     后面紧跟左括号的函数名；只收名字的方法（Table、Select、Distinct、Group、Pluck）接受单个普通
//     名字。片段里 ? 的个数与跟在它后面的参数个数一致。查询数据库自身信息的语句按文件登记在例外清单
//     里，登记只豁免这一类语句；这类语句里直接写出的应用表名、索引名照样报出，语句经 ? 引用应用的表时
//     直接写出的应用列名也报出。
// 选择器一律按文件的导入表解析本地名，不按文本匹配：包名可以与目录名不一致（dbstore 的
// 目录是 db），导入可以带别名，也可以点导入（此时标识符不带包名，按名字归属到点导入的包）。
// 函数内有与包名同名的声明（接收者、形参、:= 或 var 声明）时，这个名字在声明的生效范围内指向
// 局部变量，不按包名解析。
//
// 规则的样例在 testdata/boundary 下，每个规则编号各有一组 violation（违反规则的写法）与
// 一组 valid（符合规则的写法）。violation 样例在违规的行尾用「// want <规则编号>」标出应报出
// 的规则，valid 样例不得报出任何违规。

const (
	// modulePath 是本模块的导入路径前缀。
	modulePath = "github.com/NookMux/NookMux/"
	// storeDir 是数据层在仓库里的目录。
	storeDir = "internal/store"

	pathDBStore     = modulePath + "internal/store/db"
	pathDBMigrate   = pathDBStore + "/migrate"
	pathAccount     = modulePath + "internal/store/account"
	pathStoretest   = modulePath + "internal/store/storetest"
	pathTestsupport = modulePath + "internal/httpapi/controller/testsupport"
	pathInfraDB     = modulePath + "internal/infra/db"
	pathGorm        = "gorm.io/gorm"
	pathClause      = "gorm.io/gorm/clause"
	pathSQL         = "database/sql"

	// allowListRelPath 是登记例外清单之外的违规的文件，相对仓库根。
	allowListRelPath = storeDir + "/storetest/boundary_allow.txt"
)

// 守门规则编号。
const (
	ruleA1 = "A1"
	ruleA2 = "A2"
	ruleA3 = "A3"
	ruleA4 = "A4"
	ruleB1 = "B1"
	ruleB2 = "B2"
	ruleB3 = "B3"
	ruleB4 = "B4"
	ruleB5 = "B5"
)

var (
	gateARules = []string{ruleA1, ruleA2, ruleA3, ruleA4}
	gateBRules = []string{ruleB1, ruleB2, ruleB3, ruleB4, ruleB5}
	// allRules 是全部规则编号，也是同一个文件的多条登记在 boundary_allow.txt 里的先后顺序。
	allRules = slices.Concat(gateARules, gateBRules)
)

// driverImportPrefixes 是 A1 受检的导入路径前缀：GORM、各数据库驱动与 database/sql。
var driverImportPrefixes = []string{
	"database/sql",
	"gorm.io/",
	"github.com/glebarez/",
	"modernc.org/sqlite",
	"github.com/go-sql-driver/mysql",
	"github.com/jackc/pgx",
	"github.com/godoes/",
	"gitcode.com/opengauss/",
	"github.com/lib/pq",
}

// dbstoreWhitelist 是 internal/store 之外可以引用的 dbstore 标识符。
var dbstoreWhitelist = []string{
	"PingDB",
	"CloseDB",
	"InitBatchUpdater",
	"FlushBatchUpdates",
	"CheckNegativeQuotaBalances",
	"ErrDatabase",
	"ErrNotFound",
	"ErrMissingWhereClause",
	"ErrUserEmptyCredentials",
	"IsUniqueViolation",
	"MainKind",
}

// b2Allowed 是 B2 放行的 GORM 方法与字段：句柄没有遮蔽它们，资源包在句柄上直接调用，收尾方法返回的
// GORM 连接只用来取 Error 与 RowsAffected。
var b2Allowed = []string{
	"Create", "Save", "Delete", "Update", "Updates", "UpdateColumn", "UpdateColumns", "First", "Take",
	"Last", "Find", "FirstOrInit", "FirstOrCreate", "Scan", "Pluck", "Count",
	"Error", "RowsAffected",
}

// b2ForbiddenGORM 是 B2 禁用的 GORM 方法与字段：GORM 的导出接口面（*gorm.DB、gorm.Config 与
// *gorm.Config 的导出方法，gorm.Config 与 *gorm.DB 的导出字段）去掉句柄自己声明的方法与 b2Allowed
// 之后的全部名字。句柄内嵌 *gorm.DB，这些成员经提升都能直接在句柄上访问。TestBoundaryGormSurface
// 用反射核对这份清单与接口面一一对应：GORM 新增的导出成员在没有归入放行或禁用之前让测试失败。
var b2ForbiddenGORM = []string{
	// *gorm.DB 与 *gorm.Config 的导出方法。
	"AddError", "AfterInitialize", "Apply", "Assign",
	"Association", "Attrs", "AutoMigrate", "Begin",
	"BindVarTo", "Callback", "Commit", "Connection",
	"CreateInBatches", "DB", "DataTypeOf", "DefaultValueOf",
	"Exec", "Explain", "FindInBatches", "Get",
	"Initialize", "InnerJoins", "InstanceGet", "InstanceSet",
	"MapColumns", "Migrator", "Name", "Preload",
	"QuoteTo", "Raw", "Rollback", "RollbackTo",
	"Row", "Rows", "SavePoint", "ScanRows",
	"Scopes", "Set", "SetupJoinTable", "ToSQL",
	"Use",
	// gorm.Config 的导出字段。
	"AllowGlobalUpdate", "ClauseBuilders", "ConnPool",
	"CreateBatchSize", "DefaultContextTimeout", "DefaultTransactionTimeout",
	"Dialector", "DisableAutomaticPing", "DisableForeignKeyConstraintWhenMigrating",
	"DisableNestedTransaction", "DryRun", "FullSaveAssociations",
	"IgnoreRelationshipsWhenMigrating", "Logger", "NamingStrategy",
	"NowFunc", "Plugins", "PrepareStmt",
	"PrepareStmtMaxSize", "PrepareStmtTTL", "PropagateUnscoped",
	"QueryFields", "SkipDefaultTransaction", "TranslateError",
	// *gorm.DB 自己的导出字段。
	"Config", "Statement",
}

// b2ForbiddenOutsideGORM 是 GORM 接口面之外同样不得作为选择器出现的名字，按名字一律检查。SQLDB 是
// 句柄取连接池的方法，供资源包之外调节连接池；Query、QueryRow、Prepare 与 CommonDB 是连接池上的
// 方法名，这些调用绕过句柄，拿到的连接不再带方言。Dialect 是句柄的导出字段：方言实现只经句柄的
// 方法使用，资源包不读取它。
var b2ForbiddenOutsideGORM = []string{"SQLDB", "Dialect", "Query", "QueryRow", "Prepare", "CommonDB"}

// b2ForbiddenSelectors 是资源包里不得作为选择器出现的名字，共两类：GORM 的禁用方法与字段，以及
// b2ForbiddenOutsideGORM。读取句柄内嵌的 .DB 字段另有一处判定。
var b2ForbiddenSelectors = slices.Concat(b2ForbiddenGORM, b2ForbiddenOutsideGORM)

// b2NarrowedSelectors 是只对写法上能确认是句柄的接收者检查的禁用名字。Get 与 Name 在非数据库类型上
// 也很常见：资源包里取配置项的 manager.GlobalConfig.Get 与模型字段 channel.Name、vendor.Name、
// token.Name 都与数据库无关，按名字一律检查会把它们报成违规。这两个名字只在接收者是全局句柄
// dbstore.DB / dbstore.LOG_DB、类型写明为 *dbstore.Handle 的变量或参数，或它们经句柄的链式方法
// 得到的结果时才算违规，判定见 handleReceiver。
var b2NarrowedSelectors = []string{"Get", "Name"}

var (
	// b3ConditionMethods 的第一个实参是条件或 SQL 文本，其余实参是绑定值。
	b3ConditionMethods = []string{"Where", "Not", "Or", "Having", "Joins", "Table"}
	// b3ColumnMethods 的每个实参都是选列的 SQL 文本或列：Select 的字符串实参逐个成为 SELECT 的列，
	// Group 与 Distinct 的每个实参是一列。
	b3ColumnMethods = []string{"Select", "Group", "Distinct"}
	// b3InlineConditionMethods 的第一个实参是接收结果的对象或被删除的模型，第二个实参是内联条件
	// （与 Where 的第一个实参同一套判定），其后的实参是绑定值。
	b3InlineConditionMethods = []string{"First", "Take", "Last", "Find", "FirstOrInit", "FirstOrCreate", "Delete"}
	// b3ColumnArgMethods 的第一个实参是一列的 SQL 文本，其余实参不是 SQL。
	b3ColumnArgMethods = []string{"Pluck"}
)

// b4WriteMethods 是 B4 里不得出现在 Limit / Offset 之后的链尾方法。
var b4WriteMethods = []string{"Delete", "Update", "Updates", "UpdateColumn", "UpdateColumns"}

// 违规的小项：例外清单按它豁免到小项。
const (
	kindImport = "import"
	// kindGormSubpath 是从 gorm.io/gorm 导入子包。
	kindGormSubpath = "gorm-subpath"
	// kindDBPointer 是星号表达式 *gorm.DB。
	kindDBPointer = "gorm-db-pointer"
)

var (
	// quoteRunes 是 SQL 文本里不得出现的引用符。
	quoteRunes = "\"`"
	// bareWordRe 匹配裸标识符 group、key、model（整词，大小写不敏感）；groupByRe 匹配关键字 GROUP BY，
	// 其中的 group 是关键字而不是列名。
	bareWordRe = regexp.MustCompile(`(?i)\b(group|key|model)\b`)
	groupByRe  = regexp.MustCompile(`(?i)\bgroup\s+by\b`)
	// likeWordRe、escapeWordRe 按词计数 LIKE 与 ESCAPE（大小写不敏感）。
	likeWordRe   = regexp.MustCompile(`(?i)\blike\b`)
	escapeWordRe = regexp.MustCompile(`(?i)\bescape\b`)
	// nonPortableSQLRe 匹配只在部分数据库上可用的写法（大小写不敏感）。
	nonPortableSQLRe = regexp.MustCompile(`(?i)\b(ifnull|nvl|nvl2)\s*\(|\bnulls\s+(last|first)\b`)
)

// gateException 是守门规则的一条例外：path 下的文件（path 是目录时含子目录）违反 rule 的
// kinds 里各个小项不计为违规，kinds 为空表示整条规则；以「/」结尾的小项表示这一整类。例外只登记
// 在这里。
type gateException struct {
	path   string
	rule   string
	kinds  []string
	reason string
}

// gateExceptions 是例外清单。
var gateExceptions = []gateException{
	{path: "internal/infra/db", rule: ruleA1, reason: "DSN 解析用 MySQL 驱动的 ParseDSN"},
	{path: "internal/infra/redis/redis.go", rule: ruleA1, reason: "缓存序列化需要 gorm.DeletedAt 的具体类型"},
	{path: "internal/httpapi/controller/testsupport", rule: ruleA1, reason: "测试支撑包"},
	{path: "internal/httpapi/controller/testsupport", rule: ruleA2, reason: "测试支撑包要操纵全局句柄注入故障"},
	{path: "internal/httpapi/controller/testsupport", rule: ruleA3, kinds: []string{"storetest"}, reason: "测试支撑包在真实数据库上运行，导入测试底座"},
	{path: "internal/app/env.go", rule: ruleA4, reason: "启动环境读取 SQLite 库文件路径"},
	{path: "internal/domain/audit/audit.go", rule: ruleA4, reason: "审计日志脱敏调用 internal/infra/db 的口令遮蔽函数"},
	{path: "internal/store/db", rule: ruleA4, reason: "dbstore 依赖 internal/infra/db 的 DSN 函数、类型常量与 SQLitePath"},
	{path: "internal/store/db/migrate", rule: ruleA4, reason: "dbmigrate 按 internal/infra/db 解析连接串并识别数据库类型"},
	{path: "internal/store/storetest", rule: ruleA4, reason: "测试底座按生产方式打开连接"},
	{path: "internal/store/stored_media/large_blob.go", rule: ruleB1, kinds: []string{kindGormSubpath}, reason: "GORM 的 DDL 类型钩子签名是固定的"},
	{path: "internal/store/stored_media/large_blob.go", rule: ruleB2, kinds: []string{"selector/Dialector", "gorm-root/", "gorm-dot", kindDBPointer}, reason: "GORM 的 DDL 类型钩子签名是固定的"},
	{path: "internal/store/db/dameng.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "启动校验读取达梦实例的参数（V$DM_INI 视图）"},
	{path: "internal/store/db/identity.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "读取数据库自身的标识：PostgreSQL 的 pg_ 系统表与函数、达梦的 V$ 视图、MySQL 的 @@ 变量"},
	{path: "internal/store/db/init.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "启动时经 information_schema 核对 MySQL 库的字符集与各表的排序规则"},
	{path: "internal/store/db/mysql_requirements.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "启动校验经 information_schema 核对 MySQL 服务器提供排序规则 utf8mb4_0900_bin"},
	{path: "internal/store/db/migrate/init.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "迁移经 pg_ 系统表与 information_schema 读取列的类型"},
	{path: "internal/store/db/migrate/db_premigrate_postgres_sequences.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "迁移经 pg_ 系统表列出当前模式里属于应用各表的序列"},
	{path: "internal/store/db/dsn_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 PRAGMA 读取 SQLite 连接的设置"},
	{path: "internal/store/db/init_dsn_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 PRAGMA 读取 SQLite 连接的设置"},
	{path: "internal/store/db/sqlite_tx_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 PRAGMA 读取 SQLite 连接的设置"},
	{path: "internal/store/user/db_error_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 PRAGMA 读取 SQLite 连接的设置"},
	{path: "internal/store/db/schema/declaration_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例在 Go 迁移里经 PRAGMA 读取执行迁移语句的连接上 SQLite 的外键开关"},
	{path: "internal/store/db/keyed_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例读取达梦当前会话的事务（V$TRX 视图）"},
	{path: "internal/store/db/upsert_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例读取达梦当前会话的事务（V$TRX 视图）"},
	{path: "internal/store/dialect/contract_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例读取达梦当前会话的事务与锁等待（V$TRX、V$TRXWAIT 视图）"},
	{path: "internal/store/db/legacy_unique_constraints_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 information_schema.table_constraints 与 pg_indexes 核对库里现存的约束与索引"},
	{path: "internal/store/db/legacy_unique_constraints_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 sqlite_master 核对库里现存的索引"},
	{path: "internal/store/db/migrate/e2e_legacy_upgrade_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 information_schema.columns 读取列的类型"},
	{path: "internal/store/db/migrate/legacy_unique_cleanup_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 information_schema.table_constraints 核对库里现存的约束"},
	{path: "internal/store/db/migrate/db_premigrate_postgres_sequences_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 pg_ 系统表核对当前模式里的序列与它们所属的表"},
	{path: "internal/store/db/migrate/lock_lost_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例经 information_schema.PROCESSLIST 核对 MySQL 会话的状态"},
	{path: "internal/store/db/schema/schema_live_test.go", rule: ruleB5, kinds: []string{kindB5SystemInfo}, reason: "用例读取 MySQL 会话的系统变量（@@session）"},
}

// ruleScope 说明文件按它在仓库里的位置受哪组规则约束：A1、A2 只约束 internal/store 之外的文件，
// Gate B 只约束资源包。A3、A4 约束全仓的非测试文件，不随位置变化。
type ruleScope struct {
	outsideStore bool
	resource     bool
}

// scopeOf 按文件在仓库里的位置判定它受哪组随位置变化的规则约束：internal/store 之外的文件受
// A1、A2 约束；internal/store 的直接子包里除 db、dialect、storetest 之外都是资源包（account
// 也是），资源包的文件受 Gate B 约束。
func scopeOf(path string) ruleScope {
	if !strings.HasPrefix(path, storeDir+"/") {
		return ruleScope{outsideStore: true}
	}
	rest, _, _ := strings.Cut(strings.TrimPrefix(path, storeDir+"/"), "/")
	switch rest {
	case "db", "dialect", "storetest":
		return ruleScope{}
	}
	return ruleScope{resource: true}
}

// pathWithin 判断 file 是否就是 path，或在 path 目录之下。
func pathWithin(file, path string) bool {
	return file == path || strings.HasPrefix(file, path+"/")
}

// exempted 判断一处违规是否被例外清单豁免。
func exempted(v violation) bool {
	for _, ex := range gateExceptions {
		if ex.rule != v.rule || !pathWithin(v.file, ex.path) {
			continue
		}
		if len(ex.kinds) == 0 || slices.Contains(ex.kinds, v.kind) {
			return true
		}
		if slices.ContainsFunc(ex.kinds, func(kind string) bool { return strings.HasSuffix(kind, "/") && strings.HasPrefix(v.kind, kind) }) {
			return true
		}
	}
	return false
}

// violation 是一处守门违规。
type violation struct {
	file string
	line int
	rule string
	kind string
	msg  string
}

func (v violation) String() string {
	return fmt.Sprintf("%s:%d: 违反 %s：%s", v.file, v.line, v.rule, v.msg)
}

// allowEntry 是 boundary_allow.txt 的一行：某个文件对某条规则仍有违规。
type allowEntry struct {
	file string
	rule string
}

func (e allowEntry) String() string { return e.file + " " + e.rule }

func compareAllowEntry(a, b allowEntry) int {
	if c := strings.Compare(a.file, b.file); c != 0 {
		return c
	}
	return cmp.Compare(slices.Index(allRules, a.rule), slices.Index(allRules, b.rule))
}

var repoRootPath = sync.OnceValues(func() (string, error) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("取不到本测试的源码路径")
	}
	return filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
})

// loadGate 读取并索引仓库里全部非测试 Go 文件。
func loadGate(t *testing.T) *gate {
	t.Helper()
	g, err := repoGate()
	if err != nil {
		t.Fatalf("读取仓库源码失败: %v", err)
	}
	return g
}

// loadGateWithTests 读取并索引仓库里全部 Go 文件，测试文件也在内。
func loadGateWithTests(t *testing.T) *gate {
	t.Helper()
	g, err := repoGateWithTests()
	if err != nil {
		t.Fatalf("读取仓库源码失败: %v", err)
	}
	return g
}

// skippedDirNames 是全仓扫描不进入的目录：依赖目录、Git 自身的目录，以及 Go 工具链不当作
// 源码的 testdata（其中的 .go 文件是测试的输入，不参与编译，守门样例也放在这里）。
var skippedDirNames = []string{".git", "node_modules", "vendor", "testdata"}

var (
	// repoGate 索引仓库里全部非测试 Go 文件：Gate A 与 B1 到 B4 只检查非测试文件。
	repoGate = sync.OnceValues(func() (*gate, error) { return loadRepoGate(false) })
	// repoGateWithTests 另外索引测试文件，供 B5 使用：B5 的检查范围包括测试代码里经句柄或 GORM 写出的
	// SQL。
	repoGateWithTests = sync.OnceValues(func() (*gate, error) { return loadRepoGate(true) })
)

// loadRepoGate 读取并索引仓库里的 Go 文件，withTests 为 false 时只要非测试文件。
func loadRepoGate(withTests bool) (*gate, error) {
	root, err := repoRootPath()
	if err != nil {
		return nil, err
	}
	var paths []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			// 根以外任何含 go.mod 的目录是独立模块（如 scripts/og-smoke），不在本模块的编译范围内。
			if path != root && (slices.Contains(skippedDirNames, d.Name()) || fileExists(filepath.Join(path, "go.mod"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || (!withTests && strings.HasSuffix(d.Name(), "_test.go")) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("遍历仓库 %s 失败: %w", root, err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("仓库 %s 下没有找到 Go 文件", root)
	}
	slices.Sort(paths)

	g := &gate{fset: token.NewFileSet(), byDir: map[string]*sourcePackage{}, files: map[string]*sourceFile{}, externalTestPackages: map[string]*sourcePackage{}}
	var parseErrors []error
	// 非测试文件先入索引：目录对应的包由它的非测试文件确定，测试文件随后归入。
	for _, wantTest := range []bool{false, true} {
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") != wantTest {
				continue
			}
			parsed, err := parser.ParseFile(g.fset, filepath.Join(root, filepath.FromSlash(path)), nil, 0)
			if err != nil {
				parseErrors = append(parseErrors, fmt.Errorf("解析 %s 失败: %w", path, err))
				continue
			}
			dir := pathDir(path)
			pkg := g.byDir[dir]
			if pkg != nil && pkg.name != parsed.Name.Name {
				// 包名与同目录非测试文件不同的测试文件属于外部测试包，是另一个包。
				pkg = g.externalTestPackages[dir+":"+parsed.Name.Name]
			}
			if pkg == nil {
				pkg = &sourcePackage{dir: dir, name: parsed.Name.Name}
				g.packages = append(g.packages, pkg)
				if g.byDir[dir] == nil {
					g.byDir[dir] = pkg
				}
				if wantTest {
					g.externalTestPackages[dir+":"+parsed.Name.Name] = pkg
				}
			}
			src := newSourceFile(path, g.fset, parsed)
			src.pkg = pkg
			pkg.files = append(pkg.files, src)
			g.files[path] = src
		}
	}
	if len(parseErrors) > 0 {
		return nil, errors.Join(parseErrors...)
	}
	for _, pkg := range g.packages {
		pkg.index()
	}
	if err := g.indexHandleMethods(); err != nil {
		return nil, err
	}
	names, err := repoAppNames()
	if err != nil {
		return nil, err
	}
	g.app = names
	return g, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pathDir 返回正斜杠路径的目录部分；仓库根目录下的文件返回 "."。
func pathDir(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return "."
}

// gate 是仓库源码的索引：files 按路径索引全部入索引的文件，packages 是它们所属的包，byDir 是各目录
// 下非测试文件所在的包（没有非测试文件的目录是测试文件所在的包），externalTestPackages 是外部
// 测试包（包名带 _test 后缀的测试文件）。
type gate struct {
	fset     *token.FileSet
	packages []*sourcePackage
	byDir    map[string]*sourcePackage
	// externalTestPackages 的键是「目录:包名」。
	externalTestPackages map[string]*sourcePackage
	files                map[string]*sourceFile
	// handleMethods 是 dbstore 包里 *Handle 上声明的方法，见 indexHandleMethods。
	handleMethods []handleMethod
	// app 是应用在数据库里的表名、列名与索引、约束的名字，见 repoAppNames。
	app appNames
}

// handleMethod 是 dbstore 包里 *Handle 上声明的一个方法。
type handleMethod struct {
	name    string
	chained bool // 声明的结果只有一个且类型是 *Handle
}

// indexHandleMethods 索引 dbstore 包（internal/store/db 目录）全部非测试 Go 文件里接收者为 *Handle 的
// 方法声明。B2 把与这些方法同名的 GORM 成员归入「句柄自己的方法」；接收者沿调用链回溯时只穿过其中
// 结果仍是 *Handle 的链式方法。
func (g *gate) indexHandleMethods() error {
	dir := strings.TrimPrefix(pathDBStore, modulePath)
	if g.byDir[dir] == nil {
		return fmt.Errorf("%s 目录下没有非测试 Go 文件", dir)
	}
	for _, src := range g.byDir[dir].files {
		if src.isTest {
			continue
		}
		for _, decl := range src.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !hasHandleReceiver(fn) {
				continue
			}
			g.handleMethods = append(g.handleMethods, handleMethod{name: fn.Name.Name, chained: returnsHandle(fn.Type)})
		}
	}
	if len(g.handleMethods) == 0 {
		return fmt.Errorf("%s 目录下没有接收者为 *Handle 的方法声明", dir)
	}
	return nil
}

// isHandleChainMethod 判断 name 是不是句柄的链式方法：*Handle 上声明的、结果仍是 *Handle 的方法。
func (g *gate) isHandleChainMethod(name string) bool {
	return slices.ContainsFunc(g.handleMethods, func(m handleMethod) bool { return m.name == name && m.chained })
}

// hasHandleReceiver 判断方法的接收者是不是 *Handle。
func hasHandleReceiver(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	return isHandlePointer(fn.Recv.List[0].Type)
}

// returnsHandle 判断方法的声明是不是只有一个结果、类型是 *Handle。
func returnsHandle(ftype *ast.FuncType) bool {
	results := ftype.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return false
	}
	return isHandlePointer(results.List[0].Type)
}

// isHandlePointer 判断类型表达式写的是不是 *Handle。
func isHandlePointer(t ast.Expr) bool {
	star, ok := unparen(t).(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := unparen(star.X).(*ast.Ident)
	return ok && id.Name == "Handle"
}

// packageName 返回导入路径在本模块里对应的包名；不是守门关注的第三方包或模块外路径时返回空串。
func (g *gate) packageName(path string) string {
	switch path {
	case pathGorm:
		return "gorm"
	case pathClause:
		return "clause"
	}
	if dir, ok := strings.CutPrefix(path, modulePath); ok {
		if pkg := g.byDir[dir]; pkg != nil {
			return pkg.files[0].file.Name.Name
		}
	}
	return ""
}

// exportedNames 列出 dir 目录下非测试源码里全部导出的标识符，供点导入时按名字归属。
func (g *gate) exportedNames(dir string) []string {
	pkg := g.byDir[dir]
	if pkg == nil {
		return nil
	}
	var names []string
	for _, src := range pkg.files {
		for _, decl := range src.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && ast.IsExported(d.Name.Name) {
					names = append(names, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if ast.IsExported(s.Name.Name) {
							names = append(names, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, name := range s.Names {
							if ast.IsExported(name.Name) {
								names = append(names, name.Name)
							}
						}
					}
				}
			}
		}
	}
	return names
}

// check 按文件在仓库里的位置对它做守门检查，返回未被例外清单豁免的违规。Gate A 与 B1 到 B4 只检查
// 非测试文件；B5 检查全部文件，b5 为 false 时不检查 B5（其它规则的样例里为说明本规则而写的 SQL 片段
// 不受 B5 约束）。
func (g *gate) check(src *sourceFile, scope ruleScope, path string, b5 bool) []violation {
	src.bind(g)
	c := &ruleChecker{gate: g, src: src, path: path}
	if !src.isTest {
		// A3、A4 约束全仓的非测试文件；A1、A2 与 Gate B 按文件的位置生效。
		c.checkA3()
		c.checkA4()
		if scope.outsideStore {
			c.checkA1()
			c.checkA2()
		}
		if scope.resource {
			c.checkB1()
			c.checkB2()
			c.checkB3()
			c.checkB4()
		}
	}
	if b5 {
		c.checkB5()
	}
	var kept []violation
	for _, v := range c.violations {
		if !exempted(v) {
			kept = append(kept, v)
		}
	}
	slices.SortStableFunc(kept, func(a, b violation) int {
		if a.line != b.line {
			return cmp.Compare(a.line, b.line)
		}
		return strings.Compare(a.rule+a.kind, b.rule+b.kind)
	})
	return kept
}

// sourcePackage 是一个包的源码：目录下的非测试文件与包内测试文件，或者一个外部测试包。
type sourcePackage struct {
	dir   string
	name  string
	files []*sourceFile
	// names 是包级声明的全部名字（方法名除外：方法名不在包块里）。
	names map[string]bool
	// vars 是包级变量与常量。
	vars map[string]*varDecl
	// types 是包级声明的具名类型：类型名 → 它的类型表达式；typeFiles 是声明它们的文件。
	types     map[string]ast.Expr
	typeFiles map[string]*sourceFile
	// funcs、methods 是本包声明的函数与方法，按名字索引。
	funcs   map[string][]*sourceFunc
	methods map[string][]*sourceFunc
}

// sourceFunc 是本包里的一处函数或方法声明。
type sourceFunc struct {
	decl *ast.FuncDecl
	file *sourceFile
}

func (p *sourcePackage) index() {
	p.names = map[string]bool{}
	p.vars = map[string]*varDecl{}
	p.types = map[string]ast.Expr{}
	p.typeFiles = map[string]*sourceFile{}
	p.funcs = map[string][]*sourceFunc{}
	p.methods = map[string][]*sourceFunc{}
	for _, src := range p.files {
		for _, decl := range src.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					p.names[d.Name.Name] = true
					p.funcs[d.Name.Name] = append(p.funcs[d.Name.Name], &sourceFunc{decl: d, file: src})
				} else {
					p.methods[d.Name.Name] = append(p.methods[d.Name.Name], &sourceFunc{decl: d, file: src})
				}
			case *ast.GenDecl:
				var lastType ast.Expr
				var lastValues []ast.Expr
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						p.names[s.Name.Name] = true
						p.types[s.Name.Name] = s.Type
						p.typeFiles[s.Name.Name] = src
					case *ast.ValueSpec:
						typ, values := s.Type, s.Values
						if d.Tok == token.CONST {
							// const 声明里省略右值的规格重复前一个非空规格的类型与右值。
							if len(values) == 0 {
								typ, values = lastType, lastValues
							} else {
								lastType, lastValues = typ, values
							}
						}
						for i, name := range s.Names {
							p.names[name.Name] = true
							v := &varDecl{name: name.Name, typ: typ, isConst: d.Tok == token.CONST, file: src}
							if len(values) == len(s.Names) {
								v.values = []ast.Expr{values[i]}
							}
							p.vars[name.Name] = v
						}
					}
				}
			}
		}
	}
}

// sourceFile 是一个 Go 文件及其索引；isTest 说明它是测试文件。
type sourceFile struct {
	path   string
	isTest bool
	fset   *token.FileSet
	file   *ast.File
	pkg    *sourcePackage

	selectors  []*ast.SelectorExpr
	calls      []*ast.CallExpr
	composites []*ast.CompositeLit
	stars      []*ast.StarExpr
	// literalTypes 给出每个复合字面量的类型表达式，省略类型的字面量取外层字面量为它确定的类型。
	literalTypes map[*ast.CompositeLit]ast.Expr

	bound   bool
	imports map[string]string // 导入包在本文件里的名字 → 导入路径
	dots    map[string]bool   // 点导入的路径
	decls   []*varDecl        // 函数内的变量声明及其生效范围
	refs    []*ast.Ident      // 只能来自点导入的标识符引用
}

func newSourceFile(path string, fset *token.FileSet, file *ast.File) *sourceFile {
	src := &sourceFile{path: path, isTest: strings.HasSuffix(path, "_test.go"), fset: fset, file: file}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			src.selectors = append(src.selectors, n)
		case *ast.CallExpr:
			src.calls = append(src.calls, n)
		case *ast.CompositeLit:
			src.composites = append(src.composites, n)
		case *ast.StarExpr:
			src.stars = append(src.stars, n)
		}
		return true
	})
	return src
}

// bind 按导入表整理本文件里各导入包的本地名：带别名的用别名，不带别名的用包名（包名与目录名
// 可以不同），点导入的路径记进 dots。本模块里的包按仓库里的声明取包名；标准库与第三方的包不在
// 仓库里，包名取导入路径的最后一段。
func (src *sourceFile) bind(g *gate) {
	if src.bound {
		return
	}
	src.bound = true
	src.imports = map[string]string{}
	src.dots = map[string]bool{}
	var unnamed []string
	for _, imp := range src.file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case imp.Name == nil:
			if name := g.packageName(path); name != "" {
				src.imports[name] = path
			} else {
				unnamed = append(unnamed, path)
			}
		case imp.Name.Name == ".":
			src.dots[path] = true
		case imp.Name.Name != "_":
			src.imports[imp.Name.Name] = path
		}
	}
	for _, path := range unnamed {
		if name := importName(path); name != "" {
			if _, taken := src.imports[name]; !taken {
				src.imports[name] = path
			}
		}
	}
	src.decls = collectLocalDecls(src.file)
	for _, d := range src.decls {
		d.file = src
	}
	src.refs = src.bareRefs()
	src.literalTypes = src.compositeLiteralTypes()
}

// compositeLiteralTypes 给出每个复合字面量的类型表达式。省略类型的复合字面量只能作切片、数组或
// map 字面量的元素：[]T{{…}} 与 [2]T{{…}} 里的 {…} 是 T，[]*T{{…}} 里的 {…} 取了地址、类型也是
// T，map[K]V{{…}: …} 与 map[K]V{…: {…}} 里的 {…} 分别是 K 与 V。
func (src *sourceFile) compositeLiteralTypes() map[*ast.CompositeLit]ast.Expr {
	types := map[*ast.CompositeLit]ast.Expr{}
	// element 登记元素位置上的字面量及其类型：元素类型是指针时，省略类型的字面量是被取地址的那个。
	element := func(expr, typ ast.Expr) {
		lit, ok := unparen(expr).(*ast.CompositeLit)
		if !ok || lit.Type != nil {
			return
		}
		if star, ok := unparen(typ).(*ast.StarExpr); ok {
			typ = star.X
		}
		types[lit] = typ
	}
	ast.Inspect(src.file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		typ := types[lit]
		if lit.Type != nil {
			typ = lit.Type
			types[lit] = typ
		}
		// 省略类型的字面量按外层字面量为它确定的类型（外层先于内层被访问）继续向内确定。
		switch t := unparen(typ).(type) {
		case *ast.ArrayType:
			for _, elt := range lit.Elts {
				if _, isKV := elt.(*ast.KeyValueExpr); !isKV {
					element(elt, t.Elt)
				}
			}
		case *ast.MapType:
			for _, elt := range lit.Elts {
				if kv, isKV := elt.(*ast.KeyValueExpr); isKV {
					element(kv.Key, t.Key)
					element(kv.Value, t.Value)
				}
			}
		}
		return true
	})
	return types
}

// importName 给出仓库之外的导入路径对应的包名：路径的最后一段；最后一段是主版本号（v2、v3）时
// 取它前面的一段，带 .v2 这类后缀的去掉后缀。
func importName(path string) string {
	segments := strings.Split(strings.SplitN(path, "@", 2)[0], "/")
	name := segments[len(segments)-1]
	if len(segments) > 1 && isMajorVersion(name) {
		name = segments[len(segments)-2]
	}
	if i := strings.LastIndex(name, ".v"); i > 0 && isMajorVersion(name[i+1:]) {
		name = name[:i]
	}
	return name
}

// isMajorVersion 判断 s 是不是 Go 模块主版本号的形式，如 v2。
func isMajorVersion(s string) bool {
	digits := strings.TrimPrefix(s, "v")
	return strings.HasPrefix(s, "v") && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// packageOf 判断 expr 是不是一个导入包在本文件里的名字，是则返回它的导入路径。expr 的位置上有
// 生效中的同名局部声明时，这个名字指向局部变量，不是包。
func (src *sourceFile) packageOf(expr ast.Expr) (string, bool) {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return "", false
	}
	path, ok := src.imports[id.Name]
	if !ok || src.localDeclared(id) {
		return "", false
	}
	return path, true
}

// localDeclared 判断 id 的位置上是否有生效中的同名局部声明。
func (src *sourceFile) localDeclared(id *ast.Ident) bool {
	return slices.ContainsFunc(src.decls, func(d *varDecl) bool {
		return d.name == id.Name && d.inScope(id.Pos())
	})
}

// isPackageSelector 判断 sel 是否是包 path 里的名字 name。
func (src *sourceFile) isPackageSelector(sel *ast.SelectorExpr, path, name string) bool {
	got, ok := src.packageOf(sel.X)
	return ok && got == path && sel.Sel.Name == name
}

// isBareRef 判断 id 是否是一个只能来自点导入的标识符引用。
func (src *sourceFile) isBareRef(id *ast.Ident) bool {
	return slices.Contains(src.refs, id)
}

// bareRefs 返回文件里引用位置上的、不带包名限定的标识符，去掉名字已被本文件的局部声明、本包
// 的包级声明或预定义标识符占用的：剩下的名字只能来自点导入的包。
func (src *sourceFile) bareRefs() []*ast.Ident {
	notRef := map[*ast.Ident]bool{}
	ast.Inspect(src.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			notRef[n.Sel] = true
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); ok {
				notRef[id] = true
			}
		case *ast.FuncDecl:
			notRef[n.Name] = true
		case *ast.Field:
			for _, id := range n.Names {
				notRef[id] = true
			}
		case *ast.TypeSpec:
			notRef[n.Name] = true
		case *ast.ValueSpec:
			for _, id := range n.Names {
				notRef[id] = true
			}
		case *ast.ImportSpec:
			if n.Name != nil {
				notRef[n.Name] = true
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						notRef[id] = true
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if id, ok := e.(*ast.Ident); ok {
						notRef[id] = true
					}
				}
			}
		case *ast.LabeledStmt:
			notRef[n.Label] = true
		case *ast.BranchStmt:
			if n.Label != nil {
				notRef[n.Label] = true
			}
		}
		return true
	})
	var refs []*ast.Ident
	ast.Inspect(src.file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || notRef[id] {
			return true
		}
		_, isImport := src.imports[id.Name]
		if id == src.file.Name || isImport || predeclaredIdentifiers[id.Name] || src.pkg.names[id.Name] {
			return true
		}
		for _, d := range src.decls {
			if d.name == id.Name && d.inScope(id.Pos()) {
				return true
			}
		}
		refs = append(refs, id)
		return true
	})
	return refs
}

// predeclaredIdentifiers 是 Go 的预定义标识符（含空白标识符），它们不来自任何包。
var predeclaredIdentifiers = map[string]bool{
	"_": true, "append": true, "bool": true, "byte": true, "cap": true, "clear": true, "close": true,
	"comparable": true, "complex64": true, "complex128": true, "complex": true, "copy": true,
	"delete": true, "error": true, "false": true, "float32": true, "float64": true, "imag": true,
	"iota": true, "int": true, "int8": true, "int16": true, "int32": true, "int64": true, "len": true,
	"make": true, "max": true, "min": true, "new": true, "nil": true, "any": true, "panic": true,
	"print": true, "println": true, "real": true, "recover": true, "rune": true, "string": true,
	"true": true, "uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"uintptr": true,
}

// varDecl 是一处变量或常量声明：显式类型与右值至少有其一。
type varDecl struct {
	name     string
	typ      ast.Expr   // 显式类型；由右值推断类型时为 nil
	values   []ast.Expr // 右值，每个名字各有一个；多值调用或省略写法无法逐个对应时为空
	rangeSeq ast.Expr   // range 子句声明的迭代值变量：被遍历的表达式，类型是它的元素类型
	rangeKey ast.Expr   // range 子句声明的迭代键变量：被遍历的表达式，类型是它的键类型
	isConst  bool
	isLocal  bool
	file     *sourceFile // 声明所在的文件，类型表达式里的名字按它的导入表解析
	// multi 是一次多值赋值右边给出多个值的那个表达式，index 是这个名字是其中第几个结果；单值声明上
	// 两者为零值。
	multi     ast.Expr
	index     int
	scopeFrom token.Pos // 函数内的声明从这个位置起生效
	scopeTo   token.Pos // 到这个位置止
	// typeParam 说明这是泛型函数的类型参数，typ 是它的约束。
	typeParam bool
}

// inScope 判断 pos 处的引用是否落在这条声明的生效范围里；包级声明对整个包生效。
func (d *varDecl) inScope(pos token.Pos) bool {
	return !d.isLocal || (d.scopeFrom <= pos && pos <= d.scopeTo)
}

// fromTimeBucket 判断声明的右值是否是句柄 TimeBucket 方法的调用。
func (d *varDecl) fromTimeBucket() bool {
	if len(d.values) != 1 {
		return false
	}
	call, ok := unparen(d.values[0]).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "TimeBucket"
}

// collectLocalDecls 收集文件里函数内的变量声明及其生效范围，供按名字解析局部变量。
func collectLocalDecls(file *ast.File) []*varDecl {
	var decls []*varDecl
	// add 登记一条声明里各个名字：第 i 个名字对应第 i 个右值，个数对不上时不带右值；isConst 说明这是不是
	// const 声明。
	add := func(names []*ast.Ident, typ ast.Expr, values []ast.Expr, isConst bool, from, to token.Pos) {
		for i, name := range names {
			if name.Name == "_" {
				continue
			}
			var own []ast.Expr
			v := &varDecl{name: name.Name, typ: typ, isConst: isConst, isLocal: true, scopeFrom: from, scopeTo: to}
			switch {
			case len(values) == len(names):
				own = []ast.Expr{values[i]}
			case len(values) == 1:
				v.multi, v.index = values[0], i
			}
			v.values = own
			decls = append(decls, v)
		}
	}
	// namesOf 取赋值左边或 range 子句里的名字，不是标识符的位置用空名占位以保持与右值对齐。
	namesOf := func(exprs []ast.Expr) []*ast.Ident {
		names := make([]*ast.Ident, len(exprs))
		for i, e := range exprs {
			if id, ok := e.(*ast.Ident); ok {
				names[i] = id
			} else {
				names[i] = ast.NewIdent("_")
			}
		}
		return names
	}
	// record 登记语句 s 直接做出的声明，生效到所在块 block 的末尾。
	record := func(s ast.Stmt, block ast.Node) {
		switch s := s.(type) {
		case *ast.AssignStmt:
			if s.Tok == token.DEFINE {
				add(namesOf(s.Lhs), nil, s.Rhs, false, s.End(), block.End())
			}
		case *ast.DeclStmt:
			decl, ok := s.Decl.(*ast.GenDecl)
			if !ok || (decl.Tok != token.VAR && decl.Tok != token.CONST) {
				return
			}
			for _, spec := range decl.Specs {
				vs := spec.(*ast.ValueSpec)
				add(vs.Names, vs.Type, vs.Values, decl.Tok == token.CONST, s.End(), block.End())
			}
		case *ast.RangeStmt:
			if s.Tok == token.DEFINE {
				var exprs []ast.Expr
				if s.Key != nil {
					exprs = append(exprs, s.Key)
				}
				if s.Value != nil {
					exprs = append(exprs, s.Value)
				}
				// 迭代变量从循环体起生效：range 之后的表达式按外层的含义解析。
				before := len(decls)
				add(namesOf(exprs), nil, nil, false, s.Body.Pos(), s.Body.End())
				// 迭代值变量的类型是被遍历表达式的元素类型，迭代键变量（写成 _ 时不登记）只在遍历 map 时有类型。
				for _, d := range decls[before:] {
					switch {
					case s.Value != nil && d.name == s.Value.(*ast.Ident).Name:
						d.rangeSeq = s.X
					case s.Key != nil:
						d.rangeKey = s.X
					}
				}
			}
		}
	}
	// addSignature 登记函数的接收者、类型参数、参数与结果里的名字，生效范围是函数体：签名里写在
	// 这些名字之后的类型表达式按外层的含义解析（如形参 dbstore *dbstore.Handle 的类型是包里的）。
	// 类型参数在签名里的参数与结果类型上就被引用，它的生效范围从函数类型起。
	addSignature := func(ftype *ast.FuncType, recv *ast.FieldList, body *ast.BlockStmt) {
		for _, list := range []*ast.FieldList{recv, ftype.TypeParams, ftype.Params, ftype.Results} {
			if list == nil {
				continue
			}
			from := body.Pos()
			if list == ftype.TypeParams {
				from = ftype.Pos()
			}
			for _, field := range list.List {
				before := len(decls)
				add(field.Names, field.Type, nil, false, from, body.End())
				if list == ftype.TypeParams {
					for _, d := range decls[before:] {
						d.typeParam = true
					}
				}
			}
		}
	}
	var visit func(n ast.Node, block ast.Node)
	// inBlock 遍历块里的语句：语句直接做出的声明到块末尾失效，语句内部的结构各自成块。
	inBlock := func(stmts []ast.Stmt, block ast.Node) {
		for _, stmt := range stmts {
			record(stmt, block)
			visit(stmt, block)
		}
	}
	visit = func(n ast.Node, block ast.Node) {
		switch n := n.(type) {
		case nil:
		case *ast.FuncDecl:
			if n.Body != nil {
				addSignature(n.Type, n.Recv, n.Body)
				inBlock(n.Body.List, n.Body)
			}
		case *ast.FuncLit:
			addSignature(n.Type, nil, n.Body)
			inBlock(n.Body.List, n.Body)
		case *ast.BlockStmt:
			inBlock(n.List, n)
		case *ast.CaseClause:
			inBlock(n.Body, n)
		case *ast.CommClause:
			if n.Comm != nil {
				record(n.Comm, n)
				visit(n.Comm, n)
			}
			inBlock(n.Body, n)
		case *ast.IfStmt:
			if n.Init != nil {
				record(n.Init, n)
				visit(n.Init, n)
			}
			visit(n.Cond, n)
			visit(n.Body, n)
			visit(n.Else, n)
		case *ast.ForStmt:
			if n.Init != nil {
				record(n.Init, n)
				visit(n.Init, n)
			}
			visit(n.Cond, n)
			if n.Post != nil {
				record(n.Post, n)
				visit(n.Post, n)
			}
			visit(n.Body, n)
		case *ast.SwitchStmt:
			if n.Init != nil {
				record(n.Init, n)
				visit(n.Init, n)
			}
			visit(n.Tag, n)
			visit(n.Body, n)
		case *ast.TypeSwitchStmt:
			if n.Assign != nil {
				record(n.Assign, n)
				visit(n.Assign, n)
			}
			visit(n.Body, n)
		case *ast.RangeStmt:
			record(n, block)
			visit(n.X, n)
			visit(n.Body, n)
		case *ast.LabeledStmt:
			record(n.Stmt, block)
			visit(n.Stmt, block)
		default:
			for _, child := range childNodes(n) {
				visit(child, block)
			}
		}
	}
	for _, decl := range file.Decls {
		visit(decl, file)
	}
	return decls
}

// childNodes 列出节点 n 的直接子节点。
func childNodes(n ast.Node) []ast.Node {
	var children []ast.Node
	ast.Inspect(n, func(child ast.Node) bool {
		if child == n {
			return true
		}
		if child != nil {
			children = append(children, child)
		}
		return false
	})
	return children
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

type typeCategory int

const (
	catOther               typeCategory = iota // 放行范围之外的类型
	catClauseExpression                        // clause.Expression
	catClauseExpressions                       // []clause.Expression
	catClauseColumn                            // clause.Column
	catClauseOrderByColumn                     // clause.OrderByColumn
	catClauseOther                             // clause 包的其它子句，以及 dbstore.Expr / dbstore.Contains 的结果
)

// ruleChecker 对一个文件执行守门规则。
type ruleChecker struct {
	gate       *gate
	src        *sourceFile
	path       string // 报错与例外清单使用的文件路径
	violations []violation
}

func (c *ruleChecker) report(pos token.Pos, rule, kind, format string, args ...any) {
	c.violations = append(c.violations, violation{
		file: c.path,
		line: c.src.fset.Position(pos).Line,
		rule: rule,
		kind: kind,
		msg:  fmt.Sprintf(format, args...),
	})
}

// maxFollow 是沿变量声明追溯类型时允许经过的声明层数。
const maxFollow = 5

// typeCategory 给出类型表达式的归类。clause 包的类型名按导入表解析，见 clauseTypeName。
func (src *sourceFile) typeCategory(t ast.Expr) typeCategory {
	if name, ok := src.clauseTypeName(t); ok {
		switch name {
		case "Expression":
			return catClauseExpression
		case "Column":
			return catClauseColumn
		case "OrderByColumn":
			return catClauseOrderByColumn
		default:
			return catClauseOther
		}
	}
	if arr, ok := unparen(t).(*ast.ArrayType); ok && src.typeCategory(arr.Elt) == catClauseExpression {
		return catClauseExpressions
	}
	return catOther
}

// clauseTypeName 判断类型表达式指的是不是 clause 包里的类型，是则返回类型名。类型名经包名限定，
// 或由点导入引入（此时不带限定名，也不是本文件里的局部名字）。
func (src *sourceFile) clauseTypeName(t ast.Expr) (string, bool) {
	switch t := unparen(t).(type) {
	case *ast.SelectorExpr:
		if path, ok := src.packageOf(t.X); ok && path == pathClause {
			return t.Sel.Name, true
		}
	case *ast.Ident:
		if src.dots[pathClause] && src.isBareRef(t) {
			return t.Name, true
		}
	}
	return "", false
}

// exprCategory 按表达式的写法推断它的类型归类；推断不出时是 catOther。
func (c *ruleChecker) exprCategory(e ast.Expr, depth int) typeCategory {
	if call, ok := unparen(e).(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "TimeBucket" {
			return catClauseColumn
		}
		if c.isClauseCall(call) {
			return catClauseOther
		}
		// 本包声明的函数或方法只有一个确定的声明时，结果按声明里写明的结果类型归类。
		if res := c.resolveCall(call); res.declared {
			return res.category
		}
	}
	if typ := c.typeExprOf(e, depth); typ != nil {
		return c.src.typeCategory(typ)
	}
	return catOther
}

// typeExprOf 给出表达式在写法上确定的类型表达式：复合字面量取它的类型，取地址看被取地址的
// 表达式，make 取第一个实参，append 取第一个实参的类型，变量取它的显式类型或右值的类型表达式；
// 确定不了时返回 nil。
func (c *ruleChecker) typeExprOf(e ast.Expr, depth int) ast.Expr {
	if depth > maxFollow {
		return nil
	}
	switch e := unparen(e).(type) {
	case *ast.CompositeLit:
		return e.Type
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return c.typeExprOf(e.X, depth+1)
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && len(e.Args) > 0 {
			if id.Name == "make" {
				return e.Args[0]
			}
			if id.Name == "append" {
				return c.typeExprOf(e.Args[0], depth+1)
			}
		}
	case *ast.Ident:
		d := c.lookupVar(e.Name, e.Pos())
		if d == nil {
			return nil
		}
		if d.typ != nil {
			return d.typ
		}
		if len(d.values) == 1 {
			return c.typeExprOf(d.values[0], depth+1)
		}
	}
	return nil
}

// lookupVar 找到 pos 处同名的声明：函数内的声明优先（取生效起点最靠后的，即最内层、最近
// 的一次），其次才是包级声明。
func (c *ruleChecker) lookupVar(name string, pos token.Pos) *varDecl {
	var best *varDecl
	for _, d := range c.src.decls {
		if d.name != name || !d.inScope(pos) {
			continue
		}
		if best == nil || d.scopeFrom > best.scopeFrom {
			best = d
		}
	}
	if best != nil {
		return best
	}
	return c.src.pkg.vars[name]
}

// declCategory 给出变量声明的类型归类：有显式类型按类型；迭代变量按被遍历的表达式；否则按
// 右值推断。
func (c *ruleChecker) declCategory(d *varDecl, depth int) typeCategory {
	if d.typ != nil {
		return c.src.typeCategory(d.typ)
	}
	if d.rangeSeq != nil || d.rangeKey != nil {
		typ := c.typeExprOf(d.rangeSeq, depth)
		if d.rangeSeq == nil {
			typ = c.typeExprOf(d.rangeKey, depth)
		}
		switch seq := unparen(typ).(type) {
		case *ast.ArrayType:
			if d.rangeSeq != nil {
				return c.src.typeCategory(seq.Elt)
			}
		case *ast.MapType:
			if d.rangeKey != nil {
				return c.src.typeCategory(seq.Key)
			}
		}
		return catOther
	}
	if len(d.values) != 1 || depth > maxFollow {
		return catOther
	}
	return c.exprCategory(d.values[0], depth+1)
}

// stringArg 取出实参的 SQL 文本：字符串字面量，或本包包级常量（递归求值到字符串）。取不到时
// ok 为 false，包括函数内的常量与其它包的常量。
func (c *ruleChecker) stringArg(arg ast.Expr) (string, bool) {
	switch e := unparen(arg).(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.Ident:
		d := c.lookupVar(e.Name, e.Pos())
		if d == nil || d.isLocal || !d.isConst {
			return "", false
		}
		return c.stringValue(d.values, 0)
	}
	return "", false
}

func (c *ruleChecker) stringValue(values []ast.Expr, depth int) (string, bool) {
	if len(values) != 1 || depth > maxFollow {
		return "", false
	}
	return c.stringValueOf(values[0], depth)
}

// stringValueOf 求出一个常量表达式的字符串值：字面量、拼接，或对另一个包级常量的引用。
func (c *ruleChecker) stringValueOf(e ast.Expr, depth int) (string, bool) {
	switch e := unparen(e).(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := c.stringValueOf(e.X, depth+1)
		if !ok {
			return "", false
		}
		right, ok := c.stringValueOf(e.Y, depth+1)
		return left + right, ok
	case *ast.Ident:
		if depth > maxFollow {
			return "", false
		}
		d := c.src.pkg.vars[e.Name]
		if d == nil || !d.isConst {
			return "", false
		}
		return c.stringValue(d.values, depth+1)
	}
	return "", false
}

// checkSQLText 对一段 SQL 文本执行文本规则。
func (c *ruleChecker) checkSQLText(pos token.Pos, text string) {
	quote := strconv.Quote(text)
	if strings.ContainsAny(text, quoteRunes) {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 含反引号或双引号：列名经 clause.Column 传入", quote)
	}
	if strings.Contains(text, ";") {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 含分号：一段 SQL 文本只写一条语句", quote)
	}
	likes := len(likeWordRe.FindAllStringIndex(text, -1))
	escapes := len(escapeWordRe.FindAllStringIndex(text, -1))
	if likes != escapes {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 里 LIKE 出现 %d 次、ESCAPE 出现 %d 次：LIKE 必须与 ESCAPE 成对出现，包含匹配用 dbstore.Contains", quote, likes, escapes)
	}
	if hit := nonPortableSQLRe.FindString(text); hit != "" {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 含只在部分数据库上可用的写法 %s", quote, strconv.Quote(hit))
	}
	if strings.Contains(text, "||") {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 含字符串连接符 ||", quote)
	}
	if word := bareWordRe.FindString(groupByRe.ReplaceAllString(text, " ")); word != "" {
		c.report(pos, ruleB3, "text", "SQL 文本 %s 含裸标识符 %s：group、key、model 是保留字，列名经 clause.Column 传入", quote, strconv.Quote(word))
	}
}

// isFalseLiteral 判断表达式是否是字面量 false。
func isFalseLiteral(e ast.Expr) bool {
	id, ok := unparen(e).(*ast.Ident)
	return ok && id.Name == "false"
}

// literalString 取出字符串字面量的值。
func literalString(lit *ast.BasicLit) string {
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		return lit.Value
	}
	return text
}

// exprName 用中文说出表达式的写法，用在报错信息里。
func exprName(e ast.Expr) string {
	switch unparen(e).(type) {
	case *ast.BasicLit:
		return "非字符串的字面量"
	case *ast.CallExpr:
		return "函数调用的结果"
	case *ast.BinaryExpr:
		return "表达式的拼接或运算结果"
	case *ast.CompositeLit:
		return "切片或数组字面量"
	case *ast.UnaryExpr:
		return "一元表达式的结果"
	case *ast.IndexExpr, *ast.IndexListExpr, *ast.SliceExpr:
		return "下标或切片表达式的结果"
	case *ast.StarExpr:
		return "指针解引用的结果"
	}
	return "其它写法"
}

// checkConditionArg 判定受检位置上的实参类型是否在放行范围内。
func (c *ruleChecker) checkConditionArg(arg ast.Expr) {
	switch e := unparen(arg).(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			c.checkSQLText(e.Pos(), literalString(e))
			return
		}
	case *ast.Ident:
		if text, ok := c.stringArg(e); ok {
			c.checkSQLText(e.Pos(), text)
			return
		}
		if d := c.lookupVar(e.Name, e.Pos()); d != nil {
			if !c.isConditionDecl(d) {
				c.checkVarType(e, d)
			}
			return
		}
	case *ast.SelectorExpr:
		if pkg, ok := c.src.packageOf(e.X); ok && pkg == pathClause {
			return
		}
	case *ast.CallExpr:
		if c.isClauseCall(e) {
			return
		}
		// 本包声明的函数或方法按声明里写明的结果类型判定。
		call := c.resolveCall(e)
		if call.allowed {
			return
		}
		c.report(e.Pos(), ruleB3, "arg", "函数调用 %s 的结果不能放在 SQL 位置（%s）：本包声明的函数或方法只有一个结果、结果是 clause.Expression 或 []clause.Expression 时放行，%s", call.name, sqlPositions, call.reason)
		return
	case *ast.CompositeLit:
		if c.isConditionLiteral(e) {
			return
		}
		if arr, ok := e.Type.(*ast.ArrayType); ok && c.src.typeCategory(arr) == catClauseExpressions {
			return
		}
	case *ast.UnaryExpr:
		if e.Op == token.AND && c.isConditionValue(e.X) {
			return
		}
	}
	c.report(arg.Pos(), ruleB3, "arg", "%s不能放在 SQL 位置（%s）：只能放字符串字面量、包级字符串常量、clause 子句、dbstore.Expr 或 dbstore.Contains 的结果、条件 map 或 struct", exprName(arg), sqlPositions)
}

// sqlPositions 列出实参受闭集判定约束的 SQL 位置，用在报错信息里。
const sqlPositions = "Where / Not / Or / Having / Select / Joins / Table / Group / Distinct 的实参、First / Take / Last / Find / FirstOrInit / FirstOrCreate / Delete 的内联条件与 Pluck 的列"

// isConditionValue 判断取地址前的表达式是不是 map 或 struct 条件：条件字面量，或声明为 map、
// struct 的变量。
func (c *ruleChecker) isConditionValue(e ast.Expr) bool {
	switch e := unparen(e).(type) {
	case *ast.CompositeLit:
		return c.isConditionLiteral(e)
	case *ast.Ident:
		d := c.lookupVar(e.Name, e.Pos())
		return d != nil && c.isConditionDecl(d)
	}
	return false
}

// isConditionLiteral 判断复合字面量是不是 map 或 struct 条件：匿名的 map 与 struct、map 类型，
// 以及具名类型的字面量（本包的模型结构体；其它包的类型在语法上无法确认，同样按条件字面量放行）。
func (c *ruleChecker) isConditionLiteral(lit *ast.CompositeLit) bool {
	switch lit.Type.(type) {
	case *ast.MapType, *ast.StructType, *ast.Ident, *ast.SelectorExpr:
		return true
	}
	return false
}

// isConditionDecl 判断变量声明的是不是 map 或 struct 条件：显式类型，或由右值（条件字面量、
// make）推断出的类型。
func (c *ruleChecker) isConditionDecl(d *varDecl) bool {
	typ := d.typ
	if typ == nil && len(d.values) == 1 {
		typ = c.typeExprOf(d.values[0], 0)
	}
	return typ != nil && c.isStructOrMapType(typ, 0)
}

// isStructOrMapType 判断类型表达式是不是 map 或 struct：map、匿名 struct 与指向它们的指针直接
// 可见，本包声明的具名类型按它的声明判断（别名跟到被指向的类型）；其它包里的类型在语法上无法
// 确认，按不是处理。
func (c *ruleChecker) isStructOrMapType(typ ast.Expr, depth int) bool {
	if depth > maxFollow {
		return false
	}
	switch typ := unparen(typ).(type) {
	case *ast.MapType, *ast.StructType:
		return true
	case *ast.StarExpr:
		return c.isStructOrMapType(typ.X, depth+1)
	case *ast.Ident:
		if declared, ok := c.src.pkg.types[typ.Name]; ok {
			return c.isStructOrMapType(declared, depth+1)
		}
	}
	return false
}

// isClauseCall 判断 call 是不是构造子句的调用：clause 包的函数（clause.And、clause.IN 等），或
// dbstore 的 Expr 与 Contains；点导入 dbstore 时 Expr 与 Contains 不带包名。
func (c *ruleChecker) isClauseCall(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if path, ok := c.src.packageOf(fun.X); ok && path == pathClause {
			return true
		}
		return c.src.isPackageSelector(fun, pathDBStore, "Expr") || c.src.isPackageSelector(fun, pathDBStore, "Contains")
	case *ast.Ident:
		return c.src.dots[pathDBStore] && (fun.Name == "Expr" || fun.Name == "Contains") && c.src.isBareRef(fun)
	}
	return false
}

// localCall 是对一个调用表达式的解析结果：被调用的是不是本包声明的函数或方法，以及按声明得到的
// 结果类型归类。
type localCall struct {
	name     string       // 被调用的写法，用在报错信息里
	declared bool         // 本包里有它的声明，同名声明只有一份或结果类型的归类一致
	single   bool         // 声明只有一个结果；为 false 时 category 是 catOther
	category typeCategory // 声明里写明的结果类型的归类
	allowed  bool         // 结果可以放进 SQL 位置：只有一个结果，是 clause.Expression 或 []clause.Expression
	reason   string       // 结果不能放进 SQL 位置的原因
}

// resolveCall 解析调用表达式：被调用的是本包声明的函数或方法（同一目录下的非测试 Go 文件）时，
// 按声明里写明的结果类型归类，类型名按声明所在文件的导入表解析。函数按名字、方法按方法名在本包的
// 声明里找。声明不在本包、名字被同名的局部声明遮蔽、同名声明的结果类型不一致、结果的名额不是
// 一个、结果类型不在放行范围内的，结果都不能放进 SQL 位置，reason 写出原因。
func (c *ruleChecker) resolveCall(call *ast.CallExpr) localCall {
	res := localCall{name: types.ExprString(call.Fun), reason: "它的声明不在本包"}
	var decls []*sourceFunc
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if c.src.localDeclared(fun) {
			res.reason = "它被同名的局部声明遮蔽，不是本包声明的函数"
			return res
		}
		decls = c.src.pkg.funcs[fun.Name]
	case *ast.SelectorExpr:
		if _, isPackage := c.src.packageOf(fun.X); !isPackage {
			decls = c.src.pkg.methods[fun.Sel.Name]
		}
	}
	if len(decls) == 0 {
		return res
	}
	category, text, single := decls[0].resultCategory(c.gate)
	for _, f := range decls[1:] {
		other, _, otherSingle := f.resultCategory(c.gate)
		if !single || !otherSingle || category != other {
			return localCall{name: res.name, declared: true, reason: fmt.Sprintf("本包里有 %d 个同名的声明，结果类型不一致", len(decls))}
		}
	}
	res.declared, res.single, res.category = true, single, category
	switch {
	case !single:
		res.reason = text
	case category == catClauseExpression || category == catClauseExpressions:
		res.allowed, res.reason = true, ""
	default:
		res.reason = "它的结果类型是 " + text
	}
	return res
}

// resultCategory 给出声明的结果类型的归类。声明只有一个结果时 single 为 true，text 是结果类型的
// 写法；结果的名额不是一个时 single 为 false，text 说明了原因。
func (f *sourceFunc) resultCategory(g *gate) (category typeCategory, text string, single bool) {
	results := f.decl.Type.Results
	if results == nil || len(results.List) == 0 {
		return catOther, "它没有结果", false
	}
	count := 0
	for _, field := range results.List {
		if len(field.Names) == 0 {
			count++
		} else {
			count += len(field.Names)
		}
	}
	if count != 1 {
		return catOther, fmt.Sprintf("它声明了 %d 个结果", count), false
	}
	f.file.bind(g)
	typ := results.List[0].Type
	return f.file.typeCategory(typ), types.ExprString(typ), true
}

// checkVarType 判定一个变量能否放进 SQL 位置：类型是 clause 的子句，或是句柄 TimeBucket 得到的
// clause.Column。map 与 struct 条件在调用它之前已经放行。
func (c *ruleChecker) checkVarType(at ast.Expr, d *varDecl) {
	category := c.declCategory(d, 0)
	switch {
	case category == catOther:
		c.report(at.Pos(), ruleB3, "arg", "变量 %s 的类型不能放在 SQL 位置（%s）：变量只放行 map 与 struct 条件、类型为 clause.Expression、[]clause.Expression 或其它 clause 子句的变量，以及句柄 TimeBucket 得到的 clause.Column 变量", d.name, sqlPositions)
	case category == catClauseColumn && !d.fromTimeBucket():
		c.report(at.Pos(), ruleB3, "arg", "变量 %s 是其它来源的 clause.Column 变量：原始列只能来自句柄的 TimeBucket", d.name)
	}
}

// checkA1：internal/store 之外不得导入 GORM、数据库驱动与 database/sql。
func (c *ruleChecker) checkA1() {
	for _, imp := range c.src.file.Imports {
		path := importPathOf(imp)
		if hasAnyPrefix(path, driverImportPrefixes) {
			c.report(imp.Pos(), ruleA1, kindImport, "internal/store 之外的非测试代码不得导入 %s：GORM 与数据库驱动只在 internal/store 内导入", path)
		}
	}
}

// checkA2：internal/store 之外只能引用白名单里的 dbstore 标识符，全局句柄与打开句柄的函数一律
// 不得引用。
func (c *ruleChecker) checkA2() {
	for _, sel := range c.src.selectors {
		if path, ok := c.src.packageOf(sel.X); ok && path == pathDBStore {
			c.checkDBStoreIdent(sel.Sel.Pos(), sel.Sel.Name)
		}
	}
	// 点导入的 dbstore 没有包名前缀，导出的名字按名字归属到它。
	if c.src.dots[pathDBStore] {
		exported := c.gate.exportedNames(strings.TrimPrefix(pathDBStore, modulePath))
		for _, ref := range c.src.refs {
			if slices.Contains(exported, ref.Name) {
				c.checkDBStoreIdent(ref.Pos(), ref.Name)
			}
		}
	}
}

func (c *ruleChecker) checkDBStoreIdent(pos token.Pos, name string) {
	switch name {
	case "DB", "LOG_DB":
		c.report(pos, ruleA2, "dbstore."+name, "internal/store 之外不得引用 dbstore.%s", name)
	case "Open", "NewHandle":
		c.report(pos, ruleA2, "dbstore."+name, "internal/store 之外不得调用 dbstore.%s", name)
	default:
		if !slices.Contains(dbstoreWhitelist, name) {
			c.report(pos, ruleA2, "dbstore."+name, "dbstore.%s 不在 internal/store 之外可以引用的 dbstore 标识符白名单里", name)
		}
	}
}

// checkA3：testsupport 只供测试文件导入；storetest 只供测试文件与 testsupport 自己导入。
func (c *ruleChecker) checkA3() {
	for _, imp := range c.src.file.Imports {
		path := importPathOf(imp)
		switch {
		case strings.HasPrefix(path, pathTestsupport):
			c.report(imp.Pos(), ruleA3, "testsupport", "只有 _test.go 文件可以导入 %s", pathTestsupport)
		case strings.HasPrefix(path, pathStoretest):
			c.report(imp.Pos(), ruleA3, "storetest", "只有 _test.go 文件与 testsupport 自己可以导入 %s", pathStoretest)
		}
	}
}

// checkA4：导入 internal/infra/db 的非测试文件只有例外清单里 A4 条目列出的那些。
func (c *ruleChecker) checkA4() {
	for _, imp := range c.src.file.Imports {
		if strings.HasPrefix(importPathOf(imp), pathInfraDB) {
			c.report(imp.Pos(), ruleA4, kindImport, "导入 %s 的非测试文件只能是 internal/app/env.go、internal/store/db、internal/store/db/migrate、internal/store/storetest 与 internal/domain/audit/audit.go", pathInfraDB)
		}
	}
}

// checkB1：资源包不依赖 internal/infra/db、dbmigrate、accountstore、database/sql 与任何数据库驱动；
// 从 gorm.io 只导入 gorm.io/gorm 与 gorm.io/gorm/clause。
func (c *ruleChecker) checkB1() {
	for _, imp := range c.src.file.Imports {
		path := importPathOf(imp)
		switch {
		case path == pathSQL, hasAnyPrefix(path, b1BannedImportPrefixes), isExternalDriverImport(path):
			c.report(imp.Pos(), ruleB1, kindImport, "资源包不得导入 %s：数据库访问只经 dbstore 句柄与方言包", path)
		case strings.HasPrefix(path, "gorm.io/") && path != pathGorm && path != pathClause:
			kind, format := kindImport, "资源包不得导入数据库驱动 %s：驱动由 dbstore 注册进进程"
			if strings.HasPrefix(path, pathGorm+"/") {
				kind, format = kindGormSubpath, "资源包从 gorm.io 只能导入 gorm.io/gorm 与 gorm.io/gorm/clause，不得导入 %s"
			}
			c.report(imp.Pos(), ruleB1, kind, format, path)
		}
	}
}

// b1BannedImportPrefixes 是资源包不得依赖的本模块包。
var b1BannedImportPrefixes = []string{pathInfraDB, pathDBMigrate, pathAccount}

// isExternalDriverImport 判断导入路径是否是 GORM 与 database/sql 之外的数据库驱动。
func isExternalDriverImport(path string) bool {
	return !strings.HasPrefix(path, "gorm.io/") && !strings.HasPrefix(path, pathSQL) && hasAnyPrefix(path, driverImportPrefixes)
}

// checkB2：资源包只经句柄使用数据库，不绕过句柄使用 GORM。
func (c *ruleChecker) checkB2() {
	// *gorm.DB 里的 gorm.DB 只按星号表达式报一次。
	starred := map[*ast.SelectorExpr]bool{}
	for _, star := range c.src.stars {
		if sel, ok := star.X.(*ast.SelectorExpr); ok {
			starred[sel] = true
		}
	}
	for _, sel := range c.src.selectors {
		name := sel.Sel.Name
		// 包名限定的选择器是别的包里的标识符（如 shared.Set），不是连接上的方法。
		path, isPackage := c.src.packageOf(sel.X)
		if !isPackage && name != "DB" && c.forbiddenSelector(sel) {
			c.report(sel.Sel.Pos(), ruleB2, "selector/"+name, "资源包不得出现选择器 %s：%s", name, b2SelectorReason(name))
			continue
		}
		switch {
		case isPackage && path == pathGorm && name != "DeletedAt" && !(name == "DB" && starred[sel]):
			c.report(sel.Sel.Pos(), ruleB2, "gorm-root/"+name, "资源包从 GORM 根包只能使用 gorm.DeletedAt，不得使用 gorm.%s", name)
		case name == "DB" && !isPackage:
			// DB 是 GORM 取连接池的方法，被句柄内嵌的连接字段 DB 遮蔽：在句柄上读到的是不带方言的
			// GORM 连接。
			c.report(sel.Sel.Pos(), ruleB2, "db-field", "资源包不得读取句柄内嵌的 GORM 字段 .DB：链式调用与事务都经句柄的方法")
		}
	}
	for _, star := range c.src.stars {
		if sel, ok := star.X.(*ast.SelectorExpr); ok && c.src.isPackageSelector(sel, pathGorm, "DB") {
			c.report(star.Pos(), ruleB2, kindDBPointer, "资源包不得出现 *gorm.DB：句柄、事务与查询都经 *dbstore.Handle")
		}
	}
	// 点导入的 GORM 根包没有包名前缀：文件里不带限定名、又不属于本包与预定义名字的引用都来自它。
	if c.src.dots[pathGorm] {
		for _, ref := range c.src.refs {
			if ref.Name != "DeletedAt" {
				c.report(ref.Pos(), ruleB2, "gorm-dot", "资源包点导入 gorm.io/gorm 后只能使用 DeletedAt，不得使用 %s", ref.Name)
			}
		}
	}
}

// forbiddenSelector 判断 sel 是不是资源包里不得出现的禁用选择器：名字在禁用清单里；名字在
// b2NarrowedSelectors 里时，还要求接收者能从写法上确认是句柄。
func (c *ruleChecker) forbiddenSelector(sel *ast.SelectorExpr) bool {
	name := sel.Sel.Name
	if !slices.Contains(b2ForbiddenSelectors, name) {
		return false
	}
	return !slices.Contains(b2NarrowedSelectors, name) || c.handleReceiver(sel.X)
}

// handleReceiver 判断 expr 能否从写法上确认是句柄：它是全局句柄 dbstore.DB / dbstore.LOG_DB、
// 类型写明为 *dbstore.Handle 的变量或参数，或者是它们经句柄的链式方法得到的结果。沿调用链回溯时
// 只穿过 *Handle 上声明的、结果仍是 *Handle 的方法；TimeBucket 与各收尾方法的结果不是句柄，回溯到
// 它们即停止，那里的接收者不能确认是句柄。全局句柄与类型名按导入表解析，别名导入与点导入同样处理。
func (c *ruleChecker) handleReceiver(expr ast.Expr) bool {
	for {
		switch e := unparen(expr).(type) {
		case *ast.CallExpr:
			sel, ok := e.Fun.(*ast.SelectorExpr)
			if !ok || !c.gate.isHandleChainMethod(sel.Sel.Name) {
				return false
			}
			expr = sel.X
		case *ast.SelectorExpr:
			return c.src.isPackageSelector(e, pathDBStore, "DB") || c.src.isPackageSelector(e, pathDBStore, "LOG_DB")
		case *ast.Ident:
			if e.Name == "DB" || e.Name == "LOG_DB" {
				return c.src.dots[pathDBStore] && c.src.isBareRef(e)
			}
			d := c.lookupVar(e.Name, e.Pos())
			return d != nil && d.typ != nil && c.isHandleType(d.typ)
		default:
			return false
		}
	}
}

// isHandleType 判断类型表达式写的是不是 *dbstore.Handle。
func (c *ruleChecker) isHandleType(t ast.Expr) bool {
	star, ok := unparen(t).(*ast.StarExpr)
	if !ok {
		return false
	}
	switch name := unparen(star.X).(type) {
	case *ast.SelectorExpr:
		return c.src.isPackageSelector(name, pathDBStore, "Handle")
	case *ast.Ident:
		return name.Name == "Handle" && c.src.dots[pathDBStore] && c.src.isBareRef(name)
	}
	return false
}

// b2SelectorReason 说出禁用选择器不得出现的原因。
func b2SelectorReason(name string) string {
	switch {
	case name == "Dialect":
		return "Dialect 是句柄的导出字段，方言实现只经句柄的方法使用"
	case !slices.Contains(b2ForbiddenGORM, name):
		return "这类调用绕过句柄，拿到的连接不再带方言"
	}
	reason := name + " 是 GORM 的方法与字段，资源包只经句柄使用"
	switch name {
	case "Config":
		reason += "；不得经句柄内嵌的 Config 取得连接池，取连接池只在资源包之外经 h.SQLDB() 进行"
	case "ConnPool":
		reason += "；它是随内嵌的 GORM 连接提升到句柄上的连接池字段（即 Config.ConnPool），取连接池只在资源包之外经 h.SQLDB() 进行"
	}
	return reason
}

// clauseCompositeTypes 是守门规则检查的 clause 包复合字面量类型。
var clauseCompositeTypes = []string{
	"Expr", "NamedExpr", "Column", "Table", "Join", "Locking", "Insert", "Update", "Delete", "Like", "OnConflict",
}

// clauseCompositeName 判断复合字面量的类型是不是 clause 包里的受检类型，是则返回类型名。类型名
// 的解析见 clauseTypeName；省略类型的字面量按外层字面量为它确定的类型判断。
func (src *sourceFile) clauseCompositeName(lit *ast.CompositeLit) string {
	name, _ := src.clauseTypeName(src.literalTypes[lit])
	if slices.Contains(clauseCompositeTypes, name) {
		return name
	}
	return ""
}

// compositeValue 取复合字面量里字段 key 的值：按字段名书写时取键为 key 的那一项，按位置书写时取
// 第 index 项。
func compositeValue(lit *ast.CompositeLit, key string, index int) ast.Expr {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key {
				return kv.Value
			}
		}
	}
	for _, elt := range lit.Elts {
		if _, ok := elt.(*ast.KeyValueExpr); ok {
			return nil
		}
	}
	if index < len(lit.Elts) {
		return lit.Elts[index]
	}
	return nil
}

// checkB3：SQL 文本只写六库通用的部分。
func (c *ruleChecker) checkB3() {
	for _, call := range c.src.calls {
		if len(call.Args) == 0 {
			continue
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if c.src.isPackageSelector(fun, pathDBStore, "Expr") {
				c.checkSQLTextArg(call.Args[0], "dbstore.Expr 的第一个参数", "")
				continue
			}
			// 包名限定的调用（如 lo.Find）是别的包的函数，不是句柄与连接上的方法。
			if _, isPackage := c.src.packageOf(fun.X); isPackage {
				continue
			}
			switch {
			case fun.Sel.Name == "Order":
				c.checkOrderArg(call.Args[0])
			case slices.Contains(b3ColumnMethods, fun.Sel.Name):
				// Group 的字符串实参还必须是单个普通标识符。
				for _, arg := range call.Args {
					c.checkConditionArg(arg)
					if fun.Sel.Name == "Group" {
						c.checkGroupArg(arg)
					}
				}
			case slices.Contains(b3InlineConditionMethods, fun.Sel.Name):
				// 第一个实参是接收结果的对象或被删除的模型，第二个实参是内联条件，其后的实参是
				// 绑定值。
				if len(call.Args) > 1 {
					c.checkConditionArg(call.Args[1])
				}
			case slices.Contains(b3ColumnArgMethods, fun.Sel.Name):
				c.checkConditionArg(call.Args[0])
			case slices.Contains(b3ConditionMethods, fun.Sel.Name):
				c.checkConditionArg(call.Args[0])
			}
		case *ast.Ident:
			if fun.Name == "Expr" && c.src.dots[pathDBStore] && c.src.isBareRef(fun) {
				c.checkSQLTextArg(call.Args[0], "dbstore.Expr 的第一个参数", "")
			}
		}
	}
	// clause 包的类型名只要出现在选择器里就按名字判定。
	for _, sel := range c.src.selectors {
		if path, ok := c.src.packageOf(sel.X); ok && path == pathClause {
			c.checkClauseName(sel.Sel.Pos(), sel.Sel.Name)
		}
	}
	for _, lit := range c.src.composites {
		switch name := c.src.clauseCompositeName(lit); name {
		case "Expr", "NamedExpr":
			if sql := compositeValue(lit, "SQL", 0); sql != nil {
				c.checkSQLTextArg(sql, "clause."+name+" 的 SQL", "")
			}
		case "Column":
			c.checkColumnLiteral(lit)
		case "Table":
			c.checkRawField(lit, "Table", 2)
		case "Join":
			if typ := compositeValue(lit, "Type", 0); typ != nil {
				c.checkTextOrConstant(typ, "clause.Join 的 Type", "连接类型常量", clauseJoinTypes)
			}
		case "Locking":
			if strength := compositeValue(lit, "Strength", 0); strength != nil {
				c.checkTextOrConstant(strength, "clause.Locking 的 Strength", "锁强度常量", clauseLockingStrengths)
			}
			if options := compositeValue(lit, "Options", 2); options != nil {
				c.checkSQLTextArg(options, "clause.Locking 的 Options", "")
			}
		case "Insert", "Update", "Delete":
			c.checkModifier(lit, name)
		case "Like", "OnConflict":
			// 经包名书写的类型名（clause.Like）已经在上面的选择器里报出，这里报出点导入与本包类型名的写法。
			if _, qualified := unparen(c.src.literalTypes[lit]).(*ast.SelectorExpr); !qualified {
				c.checkClauseName(lit.Pos(), name)
			}
		}
	}
}

// checkColumnLiteral 要求 clause.Column 字面量写字段名，Raw 只有不写或为字面量 false 时放行。
func (c *ruleChecker) checkColumnLiteral(lit *ast.CompositeLit) {
	if isUnkeyed(lit) {
		c.report(lit.Pos(), ruleB3, "column-unkeyed", "资源包的 clause.Column 字面量必须写字段名")
		return
	}
	c.checkRawField(lit, "Column", 3)
}

// isUnkeyed 判断复合字面量是否按位置书写：有不带字段名的元素。
func isUnkeyed(lit *ast.CompositeLit) bool {
	if len(lit.Elts) == 0 {
		return false
	}
	_, keyed := lit.Elts[0].(*ast.KeyValueExpr)
	return !keyed
}

// rawFieldReasons 说明各子句字面量里 Raw 只能不写或为字面量 false 的原因，按子句类型名索引。
var rawFieldReasons = map[string]string{
	"Column": "原始列只来自句柄的 TimeBucket",
	"Table":  "表名由方言引用",
}

// checkRawField 要求子句字面量里的 Raw 不写或为字面量 false：typ 是 clause 包里的类型名，index 是
// 按位置书写时 Raw 所在的位置。
func (c *ruleChecker) checkRawField(lit *ast.CompositeLit, typ string, index int) {
	raw := compositeValue(lit, "Raw", index)
	if raw == nil || isFalseLiteral(raw) {
		return
	}
	c.report(raw.Pos(), ruleB3, "raw-"+strings.ToLower(typ), "资源包的 clause.%s 字面量里 Raw 只能不写或写成字面量 false：%s", typ, rawFieldReasons[typ])
}

// clauseModifierIndex 给出 clause.Insert、clause.Update、clause.Delete 的 Modifier 按位置书写时的下标。
var clauseModifierIndex = map[string]int{"Insert": 1, "Update": 0, "Delete": 0}

// checkModifier 要求 clause.Insert、clause.Update、clause.Delete 的字面量不写 Modifier：修饰符原样
// 写在 INSERT、UPDATE、DELETE 之后，只在部分数据库上可用，没有六库通用的写法。
func (c *ruleChecker) checkModifier(lit *ast.CompositeLit, typ string) {
	modifier := compositeValue(lit, "Modifier", clauseModifierIndex[typ])
	if modifier == nil {
		return
	}
	hint := ""
	if typ == "Insert" {
		hint = "；只插入语句用句柄的 InsertIgnore"
	}
	c.report(modifier.Pos(), ruleB3, "modifier-"+strings.ToLower(typ), "资源包不得书写 clause.%s 的 Modifier：修饰符原样写进语句，只在部分数据库上可用%s", typ, hint)
}

// clauseJoinTypes 是 clause.Join 的 Type 另允许的写法：GORM clause 包的连接类型常量。
var clauseJoinTypes = []string{"LeftJoin", "RightJoin", "InnerJoin", "CrossJoin"}

// clauseLockingStrengths 是 clause.Locking 的 Strength 另允许的写法：GORM clause 包的锁强度常量。
var clauseLockingStrengths = []string{"LockingStrengthUpdate", "LockingStrengthShare"}

// checkTextOrConstant 要求原样写出 SQL 文本的字段是 clause 包的常量之一（constants），否则只能是
// 字符串字面量或包级字符串常量并受文本规则约束；owner 说出这个字段，label 说出这些常量，都用在
// 报错信息里。
func (c *ruleChecker) checkTextOrConstant(arg ast.Expr, owner, label string, constants []string) {
	if c.isClauseConstant(arg, constants) {
		return
	}
	c.checkSQLTextArg(arg, owner, "GORM clause 包的"+label+" "+strings.Join(constants, "、"))
}

// isClauseConstant 判断 arg 是不是 clause 包的常量 constants 之一：选择器按导入表解析到 clause
// 包（别名导入同样处理），点导入时是不带限定名的裸名。
func (c *ruleChecker) isClauseConstant(arg ast.Expr, constants []string) bool {
	switch e := unparen(arg).(type) {
	case *ast.SelectorExpr:
		path, ok := c.src.packageOf(e.X)
		return ok && path == pathClause && slices.Contains(constants, e.Sel.Name)
	case *ast.Ident:
		return c.src.dots[pathClause] && c.src.isBareRef(e) && slices.Contains(constants, e.Name)
	}
	return false
}

func (c *ruleChecker) checkClauseName(pos token.Pos, name string) {
	switch name {
	case "Like":
		c.report(pos, ruleB3, "like", "资源包不得使用 clause.Like：包含匹配用 dbstore.Contains")
	case "OnConflict":
		c.report(pos, ruleB3, "on-conflict", "资源包不得使用 clause.OnConflict：插入冲突经句柄的 InsertIgnore 与 Upsert")
	}
}

// checkSQLTextArg 要求原样写出 SQL 文本的位置上只能放字符串字面量或包级字符串常量，并对文本
// 执行文本规则；owner 说出这个位置，also 说出这里另外放行的写法（没有时为空），都用在报错信息里。
func (c *ruleChecker) checkSQLTextArg(arg ast.Expr, owner, also string) {
	if text, ok := c.stringArg(arg); ok {
		c.checkSQLText(arg.Pos(), text)
		return
	}
	allowed := "只能是字符串字面量或包级字符串常量"
	if also != "" {
		allowed += "，或 " + also
	}
	c.report(arg.Pos(), ruleB3, "arg", "%s不能写在 SQL 文本位置（%s）：%s", exprName(arg), owner, allowed)
}

// checkGroupArg 要求 Group 的字符串实参是单个普通标识符。
func (c *ruleChecker) checkGroupArg(arg ast.Expr) {
	text, ok := c.stringArg(arg)
	if !ok {
		return
	}
	if !isPlainIdentifier(text) {
		c.report(arg.Pos(), ruleB3, "group", "Group 的字符串实参 %s 不是单个普通标识符：每列一个参数，表达式用句柄 TimeBucket 的结果，保留字列用 clause.Column", strconv.Quote(text))
	}
}

// isPlainIdentifier 判断 name 是否非空且只由字母、数字、下划线组成。
func isPlainIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' {
			return false
		}
	}
	return true
}

// checkOrderArg 要求 Order 的实参是字符串或 clause.OrderByColumn。
func (c *ruleChecker) checkOrderArg(arg ast.Expr) {
	if text, ok := c.stringArg(arg); ok {
		c.checkSQLText(arg.Pos(), text)
		return
	}
	if c.argCategory(arg) == catClauseOrderByColumn {
		return
	}
	// 本包声明的函数或方法按声明里写明的结果类型判定，报错时写出声明的结果类型。
	if call, ok := unparen(arg).(*ast.CallExpr); ok && !c.isClauseCall(call) {
		if res := c.resolveCall(call); res.declared && res.single {
			c.report(arg.Pos(), ruleB3, "order", "函数调用 %s 的结果不能作为 Order 的实参：Order 的实参类型只能是字符串与 clause.OrderByColumn，%s", res.name, res.reason)
			return
		}
	}
	c.report(arg.Pos(), ruleB3, "order", "%s不能作为 Order 的实参：类型只能是字符串与 clause.OrderByColumn", exprName(arg))
}

// argCategory 给出实参的归类：变量按它的声明，其余按写法推断。
func (c *ruleChecker) argCategory(arg ast.Expr) typeCategory {
	if id, ok := unparen(arg).(*ast.Ident); ok {
		if d := c.lookupVar(id.Name, id.Pos()); d != nil {
			return c.declCategory(d, 0)
		}
	}
	return c.exprCategory(arg, 0)
}

// checkB4：同一条调用链上出现 Limit 或 Offset 后，不得以 Delete 或 Update 类方法结尾。
func (c *ruleChecker) checkB4() {
	for _, call := range c.src.calls {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !slices.Contains(b4WriteMethods, sel.Sel.Name) {
			continue
		}
		if chainHasLimitOrOffset(sel.X) {
			c.report(sel.Sel.Pos(), ruleB4, "chain", "同一条调用链上出现 Limit 或 Offset 后不得以 %s 结尾：带 Limit 或 Offset 的删除与更新在各库上行为不同，按范围删除经句柄的批量删除方法", sel.Sel.Name)
		}
	}
}

// chainHasLimitOrOffset 沿链式调用逐级回溯接收者（跨行书写的链也是同一条调用链），判断链上是否
// 调用过 Limit 或 Offset。
func chainHasLimitOrOffset(expr ast.Expr) bool {
	for {
		switch e := unparen(expr).(type) {
		case *ast.CallExpr:
			sel, ok := e.Fun.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			if sel.Sel.Name == "Limit" || sel.Sel.Name == "Offset" {
				return true
			}
			expr = sel.X
		case *ast.SelectorExpr:
			expr = e.X
		default:
			return false
		}
	}
}

// b5StatementMethods 的第一个实参是原样写出的 SQL（Order 的排序表达式、Raw 与 Exec 的语句），其余
// 实参是绑定值。
var b5StatementMethods = []string{"Order", "Raw", "Exec"}

// b5NameMethods 是只收名字的方法，实参是单个普通名字时由句柄或 GORM 按方言引用（R3）：Table、Select、
// Distinct、Group 的每个实参都是名字，Pluck 只有第一个实参是列名。
var b5NameMethods = []string{"Table", "Select", "Distinct", "Group", "Pluck"}

// B5 违规的小项。identifier 是片段里出现标识符，查询数据库自身信息的语句（R6）里直接写出应用的名字
// 也是这一小项；system-info 是这类语句里出现系统对象的名字，只在例外清单登记了这一小项的文件里豁免，
// 这些文件里直接写出应用名字的语句与其它语句照样报出；dotted-placeholder 是两个 ? 之间用点号连接；
// placeholder-count 是片段里 ? 的个数与跟在它后面的参数个数不一致。
const (
	kindB5Identifier        = "identifier"
	kindB5SystemInfo        = "system-info"
	kindB5DottedPlaceholder = "dotted-placeholder"
	kindB5PlaceholderCount  = "placeholder-count"
)

// b5Keywords 是 B5 的关键字表：SQL 片段的文本里除 ?、单引号字符串与函数名之外，只能出现表里的词。
// 依次是查询与修改语句的关键字、DDL 的关键字（含 PostgreSQL 的 ALTER TABLE 与授权语句用到的词）、
// 数据类型名，以及迁移代码与测试夹具的建表、设置语句里各库的固定写法。
var b5Keywords = map[string]bool{}

func init() {
	for _, word := range strings.Fields("select from where by having order inner left right outer full cross join on union all " +
		"intersect except and or not in is null like escape between exists distinct as asc desc case when " +
		"then else end limit offset update set insert into values delete create drop alter table column " +
		"index constraint if true false " +
		"add default using schema cascade grant revoke to off " +
		"integer int bigint numeric serial bigserial datetime regclass current_user session_user " +
		"autoincrement collate nocase identity_insert") {
		b5Keywords[word] = true
	}
}

// systemInfoRes 匹配数据库自身对象的名字：information_schema 里的表、pg_ 开头的系统表与函数、all_ 开头
// 的视图、达梦 V$ 开头的视图、SQLite 的 sqlite_master 与 pragma_ 开头的表值函数、PRAGMA 语句，以及
// MySQL 的 @@ 变量。
var systemInfoRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\binformation_schema\b`),
	regexp.MustCompile(`(?i)\bpg_\w+`),
	regexp.MustCompile(`(?i)\ball_\w+`),
	regexp.MustCompile(`(?i)\bv\$`),
	regexp.MustCompile(`(?i)\bsqlite_(master|schema)\b`),
	regexp.MustCompile(`(?i)\bpragma_\w+\b`),
	regexp.MustCompile(`(?i)\bpragma\s+\w+`),
	regexp.MustCompile(`@@\w+`),
}

// b5DottedPlaceholderRe 匹配用点号连接的两个 ?。
var b5DottedPlaceholderRe = regexp.MustCompile(`\?\s*\.\s*\?`)

// isSystemInfoStatement 判断 SQL 文本是不是查询数据库自身信息的语句（R6）。这类语句豁免的只是数据库自身对象的
// 名字，语句里直接写出的应用名字另由 appNames.written 找出来。
func isSystemInfoStatement(text string) bool {
	return slices.ContainsFunc(systemInfoRes, func(re *regexp.Regexp) bool { return re.MatchString(text) })
}

// b5WithoutStrings 去掉 SQL 文本里的单引号字符串（两个连写的单引号是字符串里的一个单引号）。
func b5WithoutStrings(text string) string {
	var kept strings.Builder
	run := []rune(text)
	for i := 0; i < len(run); {
		if run[i] != '\'' {
			kept.WriteRune(run[i])
			i++
			continue
		}
		i++
		for i < len(run) {
			if run[i] == '\'' {
				if i+1 < len(run) && run[i+1] == '\'' {
					i += 2
					continue
				}
				break
			}
			i++
		}
		i++
	}
	return kept.String()
}

// b5FixedForms 是由几个词组成的固定写法。key、type、group、text 同时是应用的列名，单独出现时是标识符；
// 它们只在这些写法里是关键字：建表语句里的 PRIMARY KEY，GROUP BY，PostgreSQL 改列类型的 ALTER COLUMN ? TYPE
// text，以及改成 text 的类型转换（::text 与 CAST(… AS text)）。
var b5FixedForms = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bprimary\s+key\b`),
	regexp.MustCompile(`(?i)\bgroup\s+by\b`),
	regexp.MustCompile(`(?i)\balter\s+column\s+\?\s+type\s+text\b`),
	regexp.MustCompile(`(?i)\?\s+text\b`),
	regexp.MustCompile(`::\s*text\b`),
	regexp.MustCompile(`(?i)\bcast\([^()]*\s+as\s+text\s*\)`),
}

// b5BareWords 列出 SQL 文本里的标识符：去掉单引号字符串、固定写法与 ? 之后按单词切分，不在关键字表里、后面
// 也不紧跟左括号的单词都是标识符。数字不是单词，@ 后面的名字是参数或变量；双引号与反引号只是分隔符，
// 引号里的名字照样是标识符。
func b5BareWords(text string) []string {
	text = b5WithoutStrings(text)
	for _, form := range b5FixedForms {
		text = form.ReplaceAllString(text, " ")
	}
	run := []rune(text)
	var words []string
	for i := 0; i < len(run); {
		if !unicode.IsLetter(run[i]) && run[i] != '_' {
			i++
			continue
		}
		j := i
		for j < len(run) && (unicode.IsLetter(run[j]) || unicode.IsDigit(run[j]) || run[j] == '_') {
			j++
		}
		word := string(run[i:j])
		if i > 0 && run[i-1] == '@' {
			i = j
			continue
		}
		k := j
		for k < len(run) && unicode.IsSpace(run[k]) {
			k++
		}
		if !(k < len(run) && run[k] == '(') && !b5Keywords[strings.ToLower(word)] {
			words = append(words, word)
		}
		i = j
	}
	return words
}

// checkB5：SQL 片段里不出现标识符。受检的是经 dbstore 句柄或 GORM 连接写出的 SQL 片段：Where、Not、Or、
// Having、Joins、Table、Select、Group、Distinct 的实参，First、Take、Last、Find、FirstOrInit、
// FirstOrCreate、Delete 的内联条件，Pluck 的列名，Order、Raw、Exec 的 SQL 实参，以及 dbstore.Expr、
// gorm.Expr 的第一个参数和 clause.Expr、clause.NamedExpr 的 SQL 字段。方法的接收者按写法确认是句柄或
// GORM 连接（见 isDBValue），路由分组、缓存管道等与数据库无关的同名方法不在其内。查询数据库自身信息的
// 语句（R6）只在例外清单登记的文件里豁免其中系统对象的名字，语句里应用的名字照样报出。
func (c *ruleChecker) checkB5() {
	for _, call := range c.src.calls {
		if len(call.Args) == 0 {
			continue
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if path, ok := c.src.packageOf(fun.X); ok {
				// 包名限定的调用里只有 dbstore.Expr 与 gorm.Expr 的第一个参数是 SQL 文本。
				if fun.Sel.Name == "Expr" && (path == pathDBStore || path == pathGorm) {
					c.checkB5Fragment(call.Args[0], fun.Sel.Name+" 的第一个参数", "", bindCount(call, 1), c.bindsTable(call, 1))
				}
				continue
			}
			if !c.isDBValue(fun.X) {
				continue
			}
			name := fun.Sel.Name
			switch {
			case slices.Contains(b5NameMethods, name) && name != "Pluck":
				// 第一个实参带 ? 时它是片段，其余实参是它的参数；否则每个实参各自是一个名字。
				if text, ok := c.fragmentText(call.Args[0]); ok && strings.Contains(text, "?") {
					c.checkB5Fragment(call.Args[0], name+" 的实参", "", bindCount(call, 1), c.bindsTable(call, 1))
					continue
				}
				for _, arg := range call.Args {
					c.checkB5Fragment(arg, name+" 的实参", name, 0, false)
				}
			case name == "Pluck":
				c.checkB5Fragment(call.Args[0], "Pluck 的列名", name, 0, false)
			case slices.Contains(b3InlineConditionMethods, name):
				if len(call.Args) > 1 {
					c.checkB5Fragment(call.Args[1], name+" 的内联条件", "", c.conditionBinds(call.Args[1], bindCount(call, 2)), c.bindsTable(call, 2))
				}
			case name == "Joins":
				binds := bindCount(call, 1)
				if binds == 1 && c.isDBValue(call.Args[1]) {
					// 只带一个连接作参数时它是关联查询的条件（Joins("Orders", tx.Where(…))），不对应 ?。
					binds = -1
				}
				c.checkB5Fragment(call.Args[0], "Joins 的实参", "", c.namedBinds(call.Args[0], binds), c.bindsTable(call, 1))
			case slices.Contains(b3ConditionMethods, name):
				c.checkB5Fragment(call.Args[0], name+" 的实参", "", c.conditionBinds(call.Args[0], bindCount(call, 1)), c.bindsTable(call, 1))
			case slices.Contains(b5StatementMethods, name):
				c.checkB5Fragment(call.Args[0], name+" 的实参", "", c.namedBinds(call.Args[0], bindCount(call, 1)), c.bindsTable(call, 1))
			}
		case *ast.Ident:
			if fun.Name == "Expr" && c.src.dots[pathDBStore] && c.src.isBareRef(fun) {
				c.checkB5Fragment(call.Args[0], "dbstore.Expr 的第一个参数", "", bindCount(call, 1), c.bindsTable(call, 1))
			}
		}
	}
	for _, lit := range c.src.composites {
		switch name := c.src.clauseCompositeName(lit); name {
		case "Expr", "NamedExpr":
			if sql := compositeValue(lit, "SQL", 0); sql != nil {
				binds := compositeBinds(lit)
				if name == "NamedExpr" {
					binds = c.namedBinds(sql, binds)
				}
				c.checkB5Fragment(sql, "clause."+name+" 的 SQL", "", binds, c.compositeBindsTable(lit))
			}
		}
	}
}

// checkB5Fragment 判定一处 SQL 片段。site 说出片段所在的位置，用在报错信息里；nameMethod 非空说明这是
// 只收名字的方法的名字：片段是单个普通名字时合规（R3），普通名字的判定与句柄的 isPlainIdentifier 相同。
// binds 是跟在片段后面的参数个数（每个 ? 对应一个参数），个数在写法上确定不了时为 -1。tableBound 说明
// 片段后面的参数里有 clause.Table 的字面量：片段经 ? 引用了一张表。
func (c *ruleChecker) checkB5Fragment(arg ast.Expr, site, nameMethod string, binds int, tableBound bool) {
	text, ok := c.fragmentText(arg)
	if !ok {
		return
	}
	quote := strconv.Quote(text)
	if nameMethod != "" {
		if isPlainIdentifier(text) {
			return
		}
	}
	if binds >= 0 {
		if placeholders := strings.Count(text, "?"); placeholders != binds {
			c.report(arg.Pos(), ruleB5, kindB5PlaceholderCount, "SQL 片段 %s（%s）里有 %d 个 ?，跟在它后面的参数有 %d 个：每个 ? 对应一个参数", quote, site, placeholders, binds)
			return
		}
	}
	if b5DottedPlaceholderRe.MatchString(b5WithoutStrings(text)) {
		c.report(arg.Pos(), ruleB5, kindB5DottedPlaceholder, "SQL 片段 %s（%s）里两个 ? 之间用点号连接：一个带表名的列只对应一个 ?，写成 clause.Column{Table: …, Name: …}", quote, site)
		return
	}
	words := b5BareWords(text)
	if len(words) == 0 {
		return
	}
	quoted := make([]string, 0, len(words))
	for _, word := range words {
		quoted = append(quoted, strconv.Quote(word))
	}
	kind, hint := kindB5Identifier, "表名、列名与别名写 ?，经 clause.Column、clause.Table 传入"
	if isSystemInfoStatement(text) {
		// R6 只放宽数据库自身对象的名字：语句里直接写出的应用名字按 identifier 报出，不被按文件登记的
		// 例外豁免。
		kind, hint = kindB5SystemInfo, "查询数据库自身信息的语句按文件登记在例外清单 gateExceptions 的 B5 条目里并写明理由"
		if written := c.gate.app.written(words, tableBound); len(written) > 0 {
			quoted = quoted[:0]
			for _, word := range written {
				quoted = append(quoted, strconv.Quote(word))
			}
			kind, hint = kindB5Identifier, "查询数据库自身信息的语句里，应用的表名、索引名与引用到的应用表的列名同样写 ?，经 clause.Table、clause.Column 传入"
		}
	}
	c.report(arg.Pos(), ruleB5, kind, "SQL 片段 %s（%s）里出现标识符 %s：%s", quote, site, strings.Join(quoted, "、"), hint)
}

// bindsTable 判断调用里跟在 SQL 片段后面的参数中有没有 clause.Table 的字面量，片段在前 skip 个实参里。
// 参数以省略号展开或是变量时表名在写法上确定不了，按没有处理。
func (c *ruleChecker) bindsTable(call *ast.CallExpr, skip int) bool {
	return slices.ContainsFunc(call.Args[skip:], c.isTableLiteral)
}

// compositeBindsTable 判断 clause.Expr、clause.NamedExpr 的字面量 lit 的 Vars 里有没有 clause.Table 的字面量。
func (c *ruleChecker) compositeBindsTable(lit *ast.CompositeLit) bool {
	vars, _ := compositeValue(lit, "Vars", 1).(*ast.CompositeLit)
	return vars != nil && slices.ContainsFunc(vars.Elts, c.isTableLiteral)
}

// isTableLiteral 判断表达式是不是 clause.Table 的字面量。
func (c *ruleChecker) isTableLiteral(arg ast.Expr) bool {
	lit, ok := unparen(arg).(*ast.CompositeLit)
	return ok && c.src.clauseCompositeName(lit) == "Table"
}

// bindCount 给出调用里跟在 SQL 片段后面的参数个数，片段在前 skip 个实参里。实参以省略号展开时个数在
// 写法上确定不了，返回 -1。
func bindCount(call *ast.CallExpr, skip int) int {
	if call.Ellipsis.IsValid() {
		return -1
	}
	return len(call.Args) - skip
}

// conditionBinds 修正条件片段（Where、Not、Or、Having 与内联条件）后面的参数个数。片段里没有 ? 时 GORM 不按
// 占位符解释参数：片段里带 @ 时按名字绑定参数，后面只跟一个参数且片段是一个单词时写成「这一列等于参数」。
// 这两种写法的参数不对应 ?，个数按确定不了处理。
func (c *ruleChecker) conditionBinds(arg ast.Expr, binds int) int {
	if binds <= 0 {
		return binds
	}
	text, ok := c.fragmentText(arg)
	if !ok || strings.Contains(text, "?") {
		return binds
	}
	if strings.Contains(text, "@") || (binds == 1 && !strings.Contains(strings.TrimSpace(text), " ")) {
		return -1
	}
	return binds
}

// namedBinds 修正按名字绑定参数的片段（Raw、Exec 的语句，Joins 的连接条件，clause.NamedExpr）后面的参数
// 个数：片段里带 @ 时参数按名字对应，个数不按 ? 计。
func (c *ruleChecker) namedBinds(arg ast.Expr, binds int) int {
	if binds > 0 {
		if text, ok := c.fragmentText(arg); ok && strings.Contains(text, "@") {
			return -1
		}
	}
	return binds
}

// compositeBinds 给出 clause.Expr、clause.NamedExpr 的字面量里 Vars 的元素个数；Vars 不是字面量的切片时
// 个数在写法上确定不了，返回 -1。
func compositeBinds(lit *ast.CompositeLit) int {
	switch vars := compositeValue(lit, "Vars", 1).(type) {
	case nil:
		return -1
	case *ast.CompositeLit:
		if len(vars.Elts) > 0 {
			if _, spread := vars.Elts[len(vars.Elts)-1].(*ast.Ellipsis); spread {
				return -1
			}
		}
		return len(vars.Elts)
	case *ast.Ident:
		if vars.Name == "nil" {
			return 0
		}
	}
	return -1
}

// fragmentText 取出 SQL 片段的文本：字符串字面量、字符串常量（包级与函数内的都算），以及它们用 + 连接的
// 结果。别的写法（变量、函数的结果）的文本在写法上确定不了，不判定。
func (c *ruleChecker) fragmentText(arg ast.Expr) (string, bool) {
	return c.stringConstOf(arg, 0)
}

// stringConstOf 求出表达式写明的字符串：字符串字面量、用 + 连接的各项、按名字引用的字符串常量（引用处
// 生效的函数内声明优先于包级声明）。常量的右值引用别的包的常量时在写法上确定不了。
func (c *ruleChecker) stringConstOf(e ast.Expr, depth int) (string, bool) {
	if depth > maxTypeDepth {
		return "", false
	}
	switch e := unparen(e).(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := c.stringConstOf(e.X, depth+1)
		if !ok {
			return "", false
		}
		right, ok := c.stringConstOf(e.Y, depth+1)
		return left + right, ok
	case *ast.Ident:
		d := c.lookupVar(e.Name, e.Pos())
		if d == nil || !d.isConst || len(d.values) != 1 {
			return "", false
		}
		return c.stringConstOf(d.values[0], depth+1)
	}
	return "", false
}

// b5NonDBMethods 是句柄与 GORM 连接上结果不再是句柄或 GORM 连接的方法：取连接池、取原生连接与
// 原始行、生成语句文本、取方言与分桶列。经它们拿到的连接上执行的语句不经过 GORM，不在 B5 的范围内。
var b5NonDBMethods = []string{"DB", "SQLDB", "Row", "Rows", "ToSQL", "TimeBucket", "Kind"}

// maxTypeDepth 是 B5 解析类型时允许经过的层数。接收者沿调用链逐级回溯到根，再沿变量的声明、函数的
// 结果、结构的字段取类型：链有多长就回溯多远，这个上限只用来截断类型名之间的循环引用。
const maxTypeDepth = 32

// typedExpr 是一个表达式在写法上确定的类型：typ 是类型表达式，file 是解析 typ 里的包名与类型名时
// 依据的文件（导入表按文件各不相同）。
type typedExpr struct {
	typ  ast.Expr
	file *sourceFile
}

// forFile 返回按文件 f 的导入表解析类型表达式的检查器。
func (c *ruleChecker) forFile(f *sourceFile) *ruleChecker {
	f.bind(c.gate)
	return &ruleChecker{gate: c.gate, src: f, path: f.path}
}

// isDBType 判断类型表达式写的是不是句柄（dbstore.Handle）或 GORM 连接（gorm.DB），值与指针都算。
// 包名按文件的导入表解析；不带包名前缀的 Handle 是 dbstore 包自己的文件里或点导入 dbstore 之后的写法。
func (src *sourceFile) isDBType(t ast.Expr) bool {
	if star, ok := unparen(t).(*ast.StarExpr); ok {
		t = star.X
	}
	switch name := unparen(t).(type) {
	case *ast.SelectorExpr:
		return src.isPackageSelector(name, pathDBStore, "Handle") || src.isPackageSelector(name, pathGorm, "DB")
	case *ast.Ident:
		switch name.Name {
		case "Handle":
			_, own := src.pkg.types["Handle"]
			return (src.pkg.dir == dbStoreDir && own) || (src.dots[pathDBStore] && src.isBareRef(name))
		case "DB":
			return src.dots[pathGorm] && src.isBareRef(name)
		}
	}
	return false
}

// isDB 判断 typedExpr 确定的类型是不是句柄或 GORM 连接。
func (c *ruleChecker) isDB(t typedExpr) bool {
	return t.typ != nil && t.file != nil && t.file.isDBType(t.typ)
}

// isDBValue 判断表达式能否从写法上确认是句柄或 GORM 连接：类型是句柄或 GORM 连接（类型别名与泛型函数的
// 类型参数按声明展开之后是二者的也算），或者它的 struct 嵌入了二者之一（方法提升之后同样经句柄或 GORM
// 连接写出 SQL）。
func (c *ruleChecker) isDBValue(e ast.Expr) bool {
	t := c.valueType(e, 0)
	return c.isDBType(t, 0) || c.embedsDB(t, 0)
}

// isDBType 判断类型为 t 的值是不是句柄或 GORM 连接：类型表达式直接写的是二者之一，或者是二者的类型别名
// 与类型参数（type H = *gorm.DB、func f[T *gorm.DB](tx T)），别名与类型参数的约束按声明展开之后再判定。
func (c *ruleChecker) isDBType(t typedExpr, depth int) bool {
	if c.isDB(t) {
		return true
	}
	if depth > maxTypeDepth {
		return false
	}
	typ, file := c.underlyingType(t, depth)
	return typ != nil && file != nil && file.isDBType(typ)
}

// valueType 给出表达式在写法上确定的类型，确定不了时返回零值。
func (c *ruleChecker) valueType(e ast.Expr, depth int) typedExpr {
	if depth > maxTypeDepth {
		return typedExpr{}
	}
	switch e := unparen(e).(type) {
	case *ast.CompositeLit:
		return typedExpr{typ: e.Type, file: c.src}
	case *ast.UnaryExpr:
		switch e.Op {
		case token.AND:
			if lit, ok := unparen(e.X).(*ast.CompositeLit); ok {
				return typedExpr{typ: &ast.StarExpr{X: lit.Type}, file: c.src}
			}
			if t := c.valueType(e.X, depth+1); t.typ != nil {
				return typedExpr{typ: &ast.StarExpr{X: t.typ}, file: t.file}
			}
		case token.MUL:
			if t := c.valueType(e.X, depth+1); t.typ != nil {
				if star, ok := unparen(t.typ).(*ast.StarExpr); ok {
					return typedExpr{typ: star.X, file: t.file}
				}
			}
		}
	case *ast.Ident:
		if d := c.lookupVar(e.Name, e.Pos()); d != nil {
			return c.declType(d, depth)
		}
		// 点导入 dbstore 之后不带包名前缀的全局句柄。
		if (e.Name == "DB" || e.Name == "LOG_DB") && c.src.dots[pathDBStore] && c.src.isBareRef(e) {
			return typedExpr{typ: ast.NewIdent("Handle"), file: c.src}
		}
	case *ast.FuncLit:
		return typedExpr{typ: e.Type, file: c.src}
	case *ast.SelectorExpr:
		if path, ok := c.src.packageOf(e.X); ok {
			return c.gate.packageValueType(path, e.Sel.Name, depth)
		}
		return c.fieldValueType(c.valueType(e.X, depth+1), e.Sel.Name, depth)
	case *ast.CallExpr:
		return c.callValueType(e, 0, depth)
	case *ast.IndexExpr:
		if t := c.valueType(e.X, depth+1); t.typ != nil {
			switch seq := unparen(t.typ).(type) {
			case *ast.ArrayType:
				return typedExpr{typ: seq.Elt, file: t.file}
			case *ast.MapType:
				return typedExpr{typ: seq.Value, file: t.file}
			}
		}
	case *ast.TypeAssertExpr:
		if e.Type != nil {
			return typedExpr{typ: e.Type, file: c.src}
		}
	}
	return typedExpr{}
}

// declType 给出变量、参数、接收者或迭代变量的类型：显式类型优先；由右值推断时按右值——多值赋值取
// 其中一个结果，range 的迭代值取元素类型或 map 的值类型。类型表达式里的名字按声明所在文件的导入表
// 解析。
func (c *ruleChecker) declType(d *varDecl, depth int) typedExpr {
	owner := c
	if d.file != nil && d.file != c.src {
		owner = c.forFile(d.file)
	}
	if d.typ != nil {
		return typedExpr{typ: d.typ, file: owner.src}
	}
	if len(d.values) == 1 {
		return owner.valueType(d.values[0], depth+1)
	}
	if d.multi != nil {
		if call, ok := unparen(d.multi).(*ast.CallExpr); ok {
			return owner.callValueType(call, d.index, depth+1)
		}
		return typedExpr{}
	}
	switch {
	case d.rangeSeq != nil:
		if t := owner.valueType(d.rangeSeq, depth+1); t.typ != nil {
			if arr, ok := unparen(t.typ).(*ast.ArrayType); ok {
				return typedExpr{typ: arr.Elt, file: t.file}
			}
		}
	case d.rangeKey != nil:
		if t := owner.valueType(d.rangeKey, depth+1); t.typ != nil {
			if m, ok := unparen(t.typ).(*ast.MapType); ok {
				return typedExpr{typ: m.Value, file: t.file}
			}
		}
	}
	return typedExpr{}
}

// callValueType 给出调用表达式第 index 个结果的类型。本模块的包里声明的函数与方法按声明里写明的结果
// 类型；接口上声明的方法按接口声明里写明的结果类型；gorm.Open 打开的是 GORM 连接；在句柄或 GORM 连接上
// 调用方法，结果照旧是句柄或 GORM 连接（b5NonDBMethods 里的方法除外）。
func (c *ruleChecker) callValueType(call *ast.CallExpr, index, depth int) typedExpr {
	if depth > maxTypeDepth {
		return typedExpr{}
	}
	switch fun := callee(call.Fun).(type) {
	case *ast.SelectorExpr:
		if path, ok := c.src.packageOf(fun.X); ok {
			if path == pathGorm && fun.Sel.Name == "Open" {
				return typedExpr{typ: &ast.SelectorExpr{X: fun.X, Sel: ast.NewIdent("DB")}, file: c.src}
			}
			return c.gate.functionValueType(path, fun.Sel.Name, index, depth)
		}
		t := c.valueType(fun.X, depth+1)
		if !slices.Contains(b5NonDBMethods, fun.Sel.Name) && c.isDBType(t, depth) {
			return t
		}
		if got, ok := c.interfaceMethodType(t, fun.Sel.Name, index, depth); ok {
			return got
		}
		return c.declaredValueType(c.src.pkg.methods[fun.Sel.Name], index, depth)
	case *ast.Ident:
		if c.src.localDeclared(fun) {
			// 局部变量持有的函数，如 scope := func() *dbstore.Handle { … }。
			d := c.lookupVar(fun.Name, fun.Pos())
			if d == nil {
				return typedExpr{}
			}
			return c.funcValueType(c.declType(d, depth+1), index, depth)
		}
		if t := c.declaredValueType(c.src.pkg.funcs[fun.Name], index, depth); t.typ != nil {
			return t
		}
		for path := range c.src.dots {
			if t := c.gate.functionValueType(path, fun.Name, index, depth); t.typ != nil {
				return t
			}
		}
	case *ast.StarExpr:
		// 类型转换 (*T)(x)。
		return typedExpr{typ: fun, file: c.src}
	}
	return typedExpr{}
}

// declaredValueType 给出本包里同名的几个函数或方法第 index 个结果的类型；声明的结果类型不一致、或没有
// 这么多结果时确定不了。
func (c *ruleChecker) declaredValueType(decls []*sourceFunc, index, depth int) typedExpr {
	if len(decls) == 0 || depth > maxTypeDepth {
		return typedExpr{}
	}
	first, ok := decls[0].resultType(c.gate, index)
	if !ok {
		return typedExpr{}
	}
	for _, f := range decls[1:] {
		other, ok := f.resultType(c.gate, index)
		if !ok || types.ExprString(other.typ) != types.ExprString(first.typ) {
			return typedExpr{}
		}
	}
	return first
}

// resultType 给出声明的第 index 个结果的类型表达式，名字按声明所在文件的导入表解析；没有第 index 个
// 结果时 ok 为 false。
func (f *sourceFunc) resultType(g *gate, index int) (typedExpr, bool) {
	f.file.bind(g)
	return resultTypes(f.decl.Type, f.file, index)
}

// resultTypes 给出函数类型 ftype 第 index 个结果的类型表达式，名字按文件 file 的导入表解析。
func resultTypes(ftype *ast.FuncType, file *sourceFile, index int) (typedExpr, bool) {
	if ftype.Results == nil {
		return typedExpr{}, false
	}
	count := 0
	for _, field := range ftype.Results.List {
		names := len(field.Names)
		if names == 0 {
			names = 1
		}
		if index < count+names {
			return typedExpr{typ: field.Type, file: file}, true
		}
		count += names
	}
	return typedExpr{}, false
}

// funcValueType 给出函数类型 t 第 index 个结果的类型；t 不是函数类型时确定不了。
func (c *ruleChecker) funcValueType(t typedExpr, index, depth int) typedExpr {
	ftype, ok := unparen(t.typ).(*ast.FuncType)
	if !ok || depth > maxTypeDepth || t.file == nil {
		return typedExpr{}
	}
	got, _ := resultTypes(ftype, t.file, index)
	return got
}

// callee 给出被调用的函数：调用写成带类型实参的 f[T](…)、f[T1, T2](…) 时取 f。
func callee(fun ast.Expr) ast.Expr {
	for {
		switch e := unparen(fun).(type) {
		case *ast.IndexExpr:
			fun = e.X
		case *ast.IndexListExpr:
			fun = e.X
		default:
			return fun
		}
	}
}

// dbStoreDir 是 dbstore 包（internal/store/db 目录）在仓库里的路径。
var dbStoreDir = strings.TrimPrefix(pathDBStore, modulePath)

// packageChecker 返回 path 包（导入表解析到的本模块的包）的一个检查器，用它解析这个包里声明的类型；
// path 不是本模块的包时返回 nil。
func (g *gate) packageChecker(path string) *ruleChecker {
	dir, ok := strings.CutPrefix(path, modulePath)
	if !ok {
		return nil
	}
	pkg := g.byDir[dir]
	if pkg == nil {
		return nil
	}
	// 这个包的文件此刻未必受检过：先按导入表登记包名，类型表达式里的包名才解析得了。
	src := pkg.files[0]
	src.bind(g)
	return &ruleChecker{gate: g, src: src, path: src.path}
}

// packageValueType 给出 path 包里包级变量 name 的类型。
func (g *gate) packageValueType(path, name string, depth int) typedExpr {
	c := g.packageChecker(path)
	if c == nil {
		return typedExpr{}
	}
	d := c.src.pkg.vars[name]
	if d == nil {
		return typedExpr{}
	}
	return c.declType(d, depth)
}

// functionValueType 给出 path 包里声明的函数 name 第 index 个结果的类型。
func (g *gate) functionValueType(path, name string, index, depth int) typedExpr {
	c := g.packageChecker(path)
	if c == nil {
		return typedExpr{}
	}
	return c.declaredValueType(c.src.pkg.funcs[name], index, depth)
}

// fieldValueType 给出类型为 t 的值的名为 name 的字段的类型：匿名字段按它的类型名匹配，嵌入的字段里的
// 字段经过一层提升同样算。
func (c *ruleChecker) fieldValueType(t typedExpr, name string, depth int) typedExpr {
	fields, file := c.structFields(t, depth)
	if fields == nil || depth > maxTypeDepth {
		return typedExpr{}
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			if fieldName(field.Type) == name {
				return typedExpr{typ: field.Type, file: file}
			}
			continue
		}
		for _, id := range field.Names {
			if id.Name == name {
				return typedExpr{typ: field.Type, file: file}
			}
		}
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			if got := c.fieldValueType(typedExpr{typ: field.Type, file: file}, name, depth+1); got.typ != nil {
				return got
			}
		}
	}
	return typedExpr{}
}

// embedsDB 判断类型为 t 的值的 struct 是否嵌入了句柄或 GORM 连接。
func (c *ruleChecker) embedsDB(t typedExpr, depth int) bool {
	fields, file := c.structFields(t, depth)
	if fields == nil || depth > maxTypeDepth {
		return false
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			embedded := typedExpr{typ: field.Type, file: file}
			if c.isDB(embedded) || c.embedsDB(embedded, depth+1) {
				return true
			}
		}
	}
	return false
}

// typeParamConstraint 给出在标识符 name 的位置生效的泛型函数类型参数 name 的约束类型表达式；name 不是这里的
// 类型参数时为 nil。嵌套的函数里声明了同名的类型参数时取最内层的。
func typeParamConstraint(g *gate, src *sourceFile, name *ast.Ident) ast.Expr {
	src.bind(g)
	var best *varDecl
	for _, d := range src.decls {
		if d.typeParam && d.name == name.Name && d.inScope(name.Pos()) && (best == nil || d.scopeFrom > best.scopeFrom) {
			best = d
		}
	}
	if best == nil {
		return nil
	}
	return best.typ
}

// underlyingType 给出类型为 t 的值的底层类型表达式和声明它的文件（类型里的名字按这个文件的导入表解析）：
// 匿名的类型（struct、接口等）直接可见；本模块的包里声明的具名类型按它的声明，指针跟到它指向的类型，
// 带类型实参的写法取类型声明本身。t 确定不了时两个结果都是 nil。
func (c *ruleChecker) underlyingType(t typedExpr, depth int) (ast.Expr, *sourceFile) {
	for depth <= maxTypeDepth && t.typ != nil && t.file != nil {
		depth++
		typ := t.typ
		if star, ok := unparen(typ).(*ast.StarExpr); ok {
			typ = star.X
		}
		switch name := unparen(typ).(type) {
		case *ast.Ident:
			if f := t.file.pkg.typeFiles[name.Name]; f != nil {
				f.bind(c.gate)
				t = typedExpr{typ: f.pkg.types[name.Name], file: f}
				continue
			}
			// 泛型函数的类型参数按它的约束展开，约束前面的 ~ 去掉。
			if constraint := typeParamConstraint(c.gate, t.file, name); constraint != nil {
				if unary, ok := unparen(constraint).(*ast.UnaryExpr); ok && unary.Op == token.TILDE {
					constraint = unary.X
				}
				t = typedExpr{typ: constraint, file: t.file}
				continue
			}
		case *ast.SelectorExpr:
			if path, ok := t.file.packageOf(name.X); ok {
				if pc := c.gate.packageChecker(path); pc != nil && pc.src.pkg.typeFiles[name.Sel.Name] != nil {
					f := pc.src.pkg.typeFiles[name.Sel.Name]
					f.bind(c.gate)
					t = typedExpr{typ: f.pkg.types[name.Sel.Name], file: f}
					continue
				}
			}
		case *ast.IndexExpr:
			t = typedExpr{typ: name.X, file: t.file}
			continue
		case *ast.IndexListExpr:
			t = typedExpr{typ: name.X, file: t.file}
			continue
		}
		return typ, t.file
	}
	return nil, nil
}

// structFields 给出类型为 t 的值的 struct 的字段列表和声明这个 struct 的文件（字段类型里的名字按这个文件
// 的导入表解析）。t 确定不了、或它的类型不是本模块里声明的 struct 时 fields 为 nil。
func (c *ruleChecker) structFields(t typedExpr, depth int) (fields *ast.FieldList, file *sourceFile) {
	typ, file := c.underlyingType(t, depth)
	if st, ok := unparen(typ).(*ast.StructType); ok {
		return st.Fields, file
	}
	return nil, nil
}

// interfaceMethodType 给出在类型为 t 的值上调用的接口方法 name 的第 index 个结果的类型：方法在本模块里
// 声明的接口里找，接口里嵌入的接口同样找。t 不是接口、接口里没有这个方法或没有这么多结果时 ok 为 false。
func (c *ruleChecker) interfaceMethodType(t typedExpr, name string, index, depth int) (typedExpr, bool) {
	typ, file := c.underlyingType(t, depth)
	iface, ok := unparen(typ).(*ast.InterfaceType)
	if !ok || depth > maxTypeDepth {
		return typedExpr{}, false
	}
	for _, field := range iface.Methods.List {
		if slices.ContainsFunc(field.Names, func(id *ast.Ident) bool { return id.Name == name }) {
			ftype, ok := unparen(field.Type).(*ast.FuncType)
			if !ok {
				return typedExpr{}, false
			}
			return resultTypes(ftype, file, index)
		}
	}
	for _, field := range iface.Methods.List {
		if len(field.Names) == 0 {
			if got, ok := c.interfaceMethodType(typedExpr{typ: field.Type, file: file}, name, index, depth+1); ok {
				return got, true
			}
		}
	}
	return typedExpr{}, false
}

// fieldName 给出匿名字段的字段名：类型名去掉包名前缀与指针。
func fieldName(t ast.Expr) string {
	if star, ok := unparen(t).(*ast.StarExpr); ok {
		t = star.X
	}
	switch name := unparen(t).(type) {
	case *ast.Ident:
		return name.Name
	case *ast.SelectorExpr:
		return name.Sel.Name
	}
	return ""
}

// importPathOf 取出一条导入的路径。
func importPathOf(imp *ast.ImportSpec) string {
	path, err := strconv.Unquote(imp.Path.Value)
	if err != nil {
		return imp.Path.Value
	}
	return path
}

func hasAnyPrefix(path string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(path, prefix) })
}

// parseAllowList 解析 boundary_allow.txt：首行「# max: N」记当前的条数，其后每行是「文件路径
// 规则编号」。文件之间按路径排列，同一个文件的多条按规则编号排列，不重复。
func parseAllowList(text string) (int, []allowEntry, error) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	const header = "# max: "
	max, err := strconv.Atoi(strings.TrimPrefix(lines[0], header))
	if !strings.HasPrefix(lines[0], header) || err != nil || max < 1 {
		return 0, nil, fmt.Errorf("首行必须是「# max: N」且 N 为正整数，现在是 %q", lines[0])
	}
	var entries []allowEntry
	for i, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return 0, nil, fmt.Errorf("第 %d 行 %q 不是「文件路径 规则编号」", i+2, line)
		}
		entry := allowEntry{file: fields[0], rule: fields[1]}
		if !slices.Contains(allRules, entry.rule) {
			return 0, nil, fmt.Errorf("第 %d 行的规则编号 %q 不存在", i+2, entry.rule)
		}
		if len(entries) > 0 && compareAllowEntry(entries[len(entries)-1], entry) >= 0 {
			return 0, nil, fmt.Errorf("第 %d 行「%s」没有按文件路径、规则编号升序排列，或者与前面的行重复", i+2, entry)
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return 0, nil, errors.New("没有条目时删除本文件")
	}
	return max, entries, nil
}

func TestBoundaryParseAllowList(t *testing.T) {
	valid := "# max: 2\ninternal/a/a.go A2\ninternal/a/a.go B3\n"
	max, entries, err := parseAllowList(valid)
	if err != nil || max != 2 || len(entries) != 2 {
		t.Errorf("parseAllowList 对合法输入得到 max=%d entries=%v err=%v", max, entries, err)
	}
	bad := map[string]string{
		"missing header":   "internal/a/a.go A2\n",
		"zero max":         "# max: 0\n",
		"max not a number": "# max: two\ninternal/a/a.go A2\n",
		"one field":        "# max: 1\ninternal/a/a.go\n",
		"unknown rule":     "# max: 1\ninternal/a/a.go A5\n",
		"unsorted files":   "# max: 2\ninternal/b/b.go A2\ninternal/a/a.go A2\n",
		"unsorted rules":   "# max: 2\ninternal/a/a.go B3\ninternal/a/a.go A2\n",
		"duplicate entry":  "# max: 2\ninternal/a/a.go A2\ninternal/a/a.go A2\n",
		"empty line":       "# max: 2\ninternal/a/a.go A2\n\n",
		"no entries":       "# max: 1\n",
		"empty file":       "",
	}
	for name, text := range bad {
		if _, _, err := parseAllowList(text); err == nil {
			t.Errorf("%s：parseAllowList(%q) 应当报错", name, text)
		}
	}
}

func TestBoundaryPathDir(t *testing.T) {
	for path, want := range map[string]string{
		"internal/store/db/handle.go": "internal/store/db",
		"web/embed.go":                "web",
		"tools.go":                    ".",
	} {
		if got := pathDir(path); got != want {
			t.Errorf("pathDir(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestBoundaryImportName(t *testing.T) {
	for path, want := range map[string]string{
		"strings":                 "strings",
		"github.com/samber/lo":    "lo",
		"gopkg.in/yaml.v2":        "yaml",
		"github.com/user/repo/v3": "repo",
		"gopkg.in/yaml.v3":        "yaml",
		"example.com/v2":          "example.com",
		"github.com/x/v":          "v",
	} {
		if got := importName(path); got != want {
			t.Errorf("importName(%q) = %q, want %q", path, got, want)
		}
	}
}

// TestBoundaryScope 固定各位置的文件受哪组随位置变化的规则约束：A1、A2 只对 internal/store 之外
// 的文件生效，Gate B 只对资源包与 internal/store/account 生效。A3、A4 对全仓的非测试文件生效，
// 不随位置变化。
// TestBoundaryB5PackageVar 固定按包名引用本模块某个包的包级变量时的类型解析：刚建好的索引里文件还没有
// 登记导入表，变量的类型表达式按声明所在文件的导入表解析。
func TestBoundaryB5PackageVar(t *testing.T) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "probe.go", "package probe\n\nimport \"gorm.io/gorm\"\n\nvar shared *gorm.DB\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	src := newSourceFile("internal/zzprobe/probe.go", fset, parsed)
	pkg := &sourcePackage{dir: "internal/zzprobe", name: "probe", files: []*sourceFile{src}}
	src.pkg = pkg
	pkg.index()
	g := &gate{fset: fset, byDir: map[string]*sourcePackage{"internal/zzprobe": pkg}}
	c := &ruleChecker{gate: g, src: src, path: src.path}
	if typ := g.packageValueType(modulePath+"internal/zzprobe", "shared", 0); !c.isDB(typ) {
		t.Errorf("包级变量 shared 的类型解析成了 %v，want *gorm.DB", typ.typ)
	}
	if typ := g.packageValueType(modulePath+"internal/zzprobe", "missing", 0); typ.typ != nil {
		t.Errorf("包里没有的变量解析出了类型 %v", typ.typ)
	}
}

func TestBoundaryScope(t *testing.T) {
	tests := []struct {
		path     string
		outside  bool
		resource bool
	}{
		{"cmd/server/main.go", true, false},
		{"internal/httpapi/controller/user/user.go", true, false},
		{"internal/domain/audit/audit.go", true, false},
		{"internal/storedb/x.go", true, false},
		{"internal/store/db/handle.go", false, false},
		{"internal/store/db/cleanup/cleanup.go", false, false},
		{"internal/store/db/migrate/init.go", false, false},
		{"internal/store/dialect/dialect.go", false, false},
		{"internal/store/storetest/storetest.go", false, false},
		{"internal/store/account/account.go", false, true},
		{"internal/store/user/user.go", false, true},
		{"internal/store/user/nested/nested.go", false, true},
		{"internal/store/stored_media/large_blob.go", false, true},
	}
	for _, tt := range tests {
		want := ruleScope{outsideStore: tt.outside, resource: tt.resource}
		if got := scopeOf(tt.path); got != want {
			t.Errorf("scopeOf(%q) = %+v, want %+v", tt.path, got, want)
		}
	}
}

// TestBoundaryB5Words 固定 B5 对片段文本的判定：文本里只允许 ?、单引号字符串、关键字表里的词、函数名
// 与固定写法，其余的单词都是标识符。
func TestBoundaryB5Words(t *testing.T) {
	tests := []struct {
		fragment string
		words    []string
	}{
		{"? = ? OR ? = ?", nil},
		{"? <> '' AND ? >= ? AND ? <= ?", nil},
		{"COUNT(*) AS ?, SUM(?) AS ?", nil},
		{"COALESCE(SUM(?), 0)", nil},
		{"? LIKE ? ESCAPE '!'", nil},
		{"SELECT setval(?::regclass, ?, ?)", nil},
		{"SELECT ? FROM ? GROUP BY ? ORDER BY ?", nil},
		{"CREATE TABLE ? (? INTEGER PRIMARY KEY, ? text, ? bigint NOT NULL)", nil},
		{"CREATE TABLE ? (? text COLLATE NOCASE PRIMARY KEY, ? text)", nil},
		{"ALTER TABLE ? ALTER COLUMN ? TYPE text USING ?::text", nil},
		{"SET IDENTITY_INSERT ? ON", nil},
		{"GRANT SELECT ON TABLE ? TO ?", nil},
		{"username = ?", []string{"username"}},
		{"logs.model_name = ?", []string{"logs", "model_name"}},
		{"SELECT COUNT(DISTINCT model_name)", []string{"model_name"}},
		{"SELECT ? AS total, name", []string{"total", "name"}},
		{"SELECT \"users\".id, `name`", []string{"users", "id", "name"}},
		{"SELECT CAST(? AS text), CAST(? AS varchar(191))", nil},
		{"SELECT ? AS text", []string{"text"}},
		{"WHERE note = 'it''s primary key: group by' AND text = ?", []string{"note", "text"}},
		// 与应用的列名相同的词单独出现时是标识符，只在固定写法里才是关键字。
		{"key = ?", []string{"key"}},
		{"group = ?", []string{"group"}},
		{"type = ?", []string{"type"}},
		{"text = ?", []string{"text"}},
		{"SELECT MAX(key) FROM tokens", []string{"key", "tokens"}},
		{"SELECT ? text, text FROM ?", []string{"text"}},
	}
	for _, tt := range tests {
		if got := b5BareWords(tt.fragment); !slices.Equal(got, tt.words) {
			t.Errorf("b5BareWords(%q) = %q, want %q", tt.fragment, got, tt.words)
		}
	}
	for word := range b5Keywords {
		if word != strings.ToLower(word) {
			t.Errorf("关键字表里的 %q 不是小写", word)
		}
		if slices.Contains([]string{"key", "type", "group", "text"}, word) {
			t.Errorf("关键字表里有与应用的列名相同的词 %q：它只应当出现在固定写法里", word)
		}
	}
	for _, word := range strings.Fields("select from where by having order inner left right outer full cross join on union all " +
		"intersect except and or not in is null like escape between exists distinct as asc desc case when then else end " +
		"limit offset update set insert into values delete create drop alter table column index constraint if true false") {
		if !b5Keywords[word] {
			t.Errorf("关键字表里缺少 %q", word)
		}
	}
}

// TestBoundaryB5SystemInfo 固定 R6 语句的识别：只有数据库自身的对象按各个库上存储的原样书写。
func TestBoundaryB5SystemInfo(t *testing.T) {
	yes := []string{
		"SELECT data_type FROM information_schema.columns WHERE table_name = ?",
		"SELECT indexdef FROM pg_indexes WHERE tablename = ?",
		"SELECT column_name FROM all_tab_columns WHERE table_name = ?",
		"SELECT ID FROM V$TRX WHERE SESS_ID = SESSID()",
		"SELECT name FROM pragma_table_info(?)",
		"PRAGMA busy_timeout",
		"SELECT @@hostname, @@port",
		"SELECT name FROM sqlite_master WHERE type = 'index'",
	}
	for _, text := range yes {
		if !isSystemInfoStatement(text) {
			t.Errorf("isSystemInfoStatement(%q) = false, want true", text)
		}
	}
	no := []string{
		"SELECT id FROM users",
		"SELECT alliance.total FROM alliance",
		"SELECT progress, key FROM tasks",
	}
	for _, text := range no {
		if isSystemInfoStatement(text) {
			t.Errorf("isSystemInfoStatement(%q) = true, want false", text)
		}
	}

	// 这类语句里直接写出的应用的表名与索引名总是报出；应用的列名只在语句经 ? 引用了应用的表时报出，
	// 语句里没有应用的表时它可以是数据库自身对象的列（如 sqlite_master 的 name、type）。
	names, err := repoAppNames()
	if err != nil {
		t.Fatalf("读取应用在数据库里的名字失败: %v", err)
	}
	for _, tt := range []struct {
		words      []string
		tableBound bool
		want       []string
	}{
		{[]string{"name", "sqlite_master", "type"}, false, nil},
		{[]string{"information_schema", "table_name", "users", "name"}, false, []string{"users"}},
		{[]string{"tablename", "name"}, true, []string{"name"}},
		{[]string{"pg_indexes", "indexname", "idx_users_username"}, false, []string{"idx_users_username"}},
	} {
		if got := names.written(tt.words, tt.tableBound); !slices.Equal(got, tt.want) {
			t.Errorf("written(%q, tableBound = %t) = %q, want %q", tt.words, tt.tableBound, got, tt.want)
		}
	}
}

// TestBoundaryB5SystemInfoAppNames 固定查询数据库自身信息的语句（R6）在登记了例外的文件里的豁免范围：语句里
// 只有数据库自身的对象时豁免，与应用的列名同名的词是数据库自身对象的列；直接写出应用的表名、索引名，或语句
// 经 ? 由 clause.Table 引用应用的表时直接写出应用的列名，都按 identifier 报出。
func TestBoundaryB5SystemInfoAppNames(t *testing.T) {
	g := loadGate(t)
	const source = "package sample\n\nimport (\n\t\"gorm.io/gorm\"\n\t\"gorm.io/gorm/clause\"\n)\n\nfunc systemInfo(tx *gorm.DB, table string) error {\n\tvar count int\n\tif err := tx.Raw(\"SELECT COUNT(*) FROM information_schema.tables WHERE table_name = ?\", table).Scan(&count).Error; err != nil { // want none\n\t\treturn err\n\t}\n\tif err := tx.Raw(\"SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ?\", table).Scan(&count).Error; err != nil { // want none\n\t\treturn err\n\t}\n\tif err := tx.Raw(\"SELECT COUNT(*) FROM information_schema.tables WHERE table_name = users.name\").Scan(&count).Error; err != nil { // want identifier\n\t\treturn err\n\t}\n\tif err := tx.Raw(\"SELECT COUNT(*) FROM pg_tables WHERE tablename = tokens.name OR users.id = 1\").Scan(&count).Error; err != nil { // want identifier\n\t\treturn err\n\t}\n\tif err := tx.Raw(\"SELECT indexname FROM pg_indexes WHERE indexname = idx_users_username\").Scan(&count).Error; err != nil { // want identifier\n\t\treturn err\n\t}\n\treturn tx.Raw(\"SELECT indexname FROM pg_indexes JOIN ? AS u ON pg_indexes.tablename = u.name\", clause.Table{Name: \"channels\"}).Scan(&count).Error // want identifier\n}\n"
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "probe.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	const path = "internal/store/db/identity.go"
	pkg := &sourcePackage{dir: pathDir(path), name: "sample"}
	src := newSourceFile(path, fset, parsed)
	src.pkg = pkg
	pkg.files = []*sourceFile{src}
	pkg.index()
	got := g.check(src, scopeOf(path), path, true)
	byLine := map[int][]string{}
	for _, v := range got {
		if v.rule != ruleB5 {
			t.Errorf("报出了 %s 以外的规则：%s", ruleB5, v)
		}
		byLine[v.line] = append(byLine[v.line], v.kind)
	}
	for n, line := range strings.Split(source, "\n") {
		_, mark, ok := strings.Cut(line, "// want ")
		if !ok {
			continue
		}
		want := strings.Fields(mark)
		if want[0] == "none" {
			want = nil
		}
		if kinds := byLine[n+1]; !slices.Equal(kinds, want) {
			var lines []violation
			for _, v := range got {
				if v.line == n+1 {
					lines = append(lines, v)
				}
			}
			t.Errorf("第 %d 行：want %v，实际报出 %s", n+1, want, describeViolations(lines))
		}
	}
}

// TestBoundaryB5Text 固定片段文本的几项判定：单引号字符串里的内容不算单词，两个 ? 之间用点号连接是
// 一种违规，只收名字的方法放行的普通名字。
func TestBoundaryB5Text(t *testing.T) {
	stringsOf := []struct {
		text, kept string
	}{
		{"a = 'x''y' AND b = ?", "a =  AND b = ?"},
		{"a = 'it''s'", "a = "},
		{"'a' = 'b'", " = "},
		{"a = 'unterminated", "a = "},
		{"a = '?.?' AND b = ?.?", "a =  AND b = ?.?"},
	}
	for _, tt := range stringsOf {
		if got := b5WithoutStrings(tt.text); got != tt.kept {
			t.Errorf("b5WithoutStrings(%q) = %q, want %q", tt.text, got, tt.kept)
		}
	}
	for _, text := range []string{"SELECT ?.? FROM ?", "ON ? . ? = ?.?", "WHERE a.b = ?.?"} {
		if !b5DottedPlaceholderRe.MatchString(b5WithoutStrings(text)) {
			t.Errorf("%q 里两个 ? 之间用点号连接，没有识别出来", text)
		}
	}
	for _, text := range []string{"SELECT ? FROM ?", "?.a = ?", "'?.?' = ?", "a.b = ?"} {
		if b5DottedPlaceholderRe.MatchString(b5WithoutStrings(text)) {
			t.Errorf("%q 里没有用点号连接的两个 ?，却识别成了", text)
		}
	}
	for _, name := range []string{"id", "model_name", "UserID"} {
		if !isPlainIdentifier(name) {
			t.Errorf("isPlainIdentifier(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "id, name", "users u", "logs.id", "COUNT(*)", "a.b"} {
		if isPlainIdentifier(name) {
			t.Errorf("isPlainIdentifier(%q) = true, want false", name)
		}
	}
}

const (
	// sampleDir 是守门样例相对本包的目录，其下按「组别/规则编号」分目录。
	sampleDir = "testdata/boundary"
	// samplePathDirective 是样例首行注释的前缀，其后是样例所模拟的仓库路径，例外清单按它适用。
	samplePathDirective = "// path: "
	// sampleWantPrefix 是 violation 样例行尾注释的前缀，其后是这一行应报出的规则编号。
	sampleWantPrefix = "// want "
)

// sampleGroups 是样例的两组：violation 是违反规则的写法，valid 是符合规则的写法。
var sampleGroups = []string{"violation", "valid"}

func sampleRoot(t *testing.T) string {
	t.Helper()
	root, err := repoRootPath()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, filepath.FromSlash(storeDir), "storetest", filepath.FromSlash(sampleDir))
}

func describeViolations(violations []violation) string {
	if len(violations) == 0 {
		return "（无）"
	}
	lines := make([]string, 0, len(violations))
	for _, v := range violations {
		lines = append(lines, v.String())
	}
	return strings.Join(lines, "；")
}

// boundarySamples 用守门规则检查全部样例：violation 样例报出的违规必须与 want 标记逐行一致，
// 并且至少标出所在目录对应的那条规则；valid 样例不得报出任何违规，B2 放行的每个 GORM 方法与
// 字段都要在 valid/B2 样例里出现。
func boundarySamples(t *testing.T) {
	t.Helper()
	g := loadGate(t)
	// allowedSeen 记录 valid/B2 样例里出现过的选择器名字：B2 只约束资源包的文件，放行的名字在
	// valid/B2 样例里出现而不被报出，才说明样例核对过它。
	allowedSeen := map[string]bool{}
	base := sampleRoot(t)
	for _, group := range sampleGroups {
		for _, rule := range allRules {
			entries, err := os.ReadDir(filepath.Join(base, group, rule))
			if err != nil {
				t.Errorf("规则 %s 缺少 %s 样例目录: %v", rule, group, err)
				continue
			}
			samples := 0
			for _, entry := range entries {
				if !strings.HasSuffix(entry.Name(), ".go") {
					continue
				}
				samples++
				path := filepath.Join(base, group, rule, entry.Name())
				t.Run(group+"/"+rule+"/"+entry.Name(), func(t *testing.T) {
					selectors := checkSample(t, g, path, group, rule)
					if group != "valid" || rule != ruleB2 {
						return
					}
					for _, name := range selectors {
						allowedSeen[name] = true
					}
				})
			}
			if samples == 0 {
				t.Errorf("规则 %s 的 %s 样例目录里没有 .go 样例", rule, group)
			}
		}
	}
	// B2 放行的每个 GORM 方法与字段都要在 valid/B2 样例里出现：它们在样例里出现时不得报出违规。
	for _, name := range b2Allowed {
		if !allowedSeen[name] {
			t.Errorf("B2 放行的 %s 没有出现在任何 valid/B2 样例里", name)
		}
	}
}

func checkSample(t *testing.T, g *gate, path, group, rule string) (selectors []string) {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("解析样例失败: %v", err)
	}
	// 样例默认模拟的位置：A 组在 internal/store 之外的一个业务包里，B 组在一个资源包里。
	simulated := "internal/httpapi/controller/boundary_sample/" + filepath.Base(path)
	if slices.Contains(gateBRules, rule) {
		simulated = "internal/store/boundary_sample/" + filepath.Base(path)
	}
	want := map[int][]string{}
	for _, commentGroup := range parsed.Comments {
		for _, comment := range commentGroup.List {
			line := fset.Position(comment.Slash).Line
			switch {
			case strings.HasPrefix(comment.Text, samplePathDirective):
				simulated = strings.TrimSpace(strings.TrimPrefix(comment.Text, samplePathDirective))
			case strings.HasPrefix(comment.Text, sampleWantPrefix):
				want[line] = append(want[line], strings.Fields(strings.TrimPrefix(comment.Text, sampleWantPrefix))...)
			}
		}
	}
	for line, rules := range want {
		for _, r := range rules {
			if !slices.Contains(allRules, r) {
				t.Fatalf("第 %d 行的 want 标记里有不存在的规则编号 %q", line, r)
			}
		}
	}
	if group == "valid" && len(want) > 0 {
		t.Error("valid 样例不得带 want 标记")
	}

	// 样例自己成一个包：它引用的包级常量与包级声明都在这个文件里。
	src := newSourceFile(simulated, fset, parsed)
	src.pkg = &sourcePackage{files: []*sourceFile{src}}
	src.pkg.index()
	for _, sel := range src.selectors {
		selectors = append(selectors, sel.Sel.Name)
	}
	// 样例按它模拟的仓库位置受检，与全仓扫描用同一个 scopeOf。
	got := map[int][]violation{}
	for _, v := range g.check(src, scopeOf(simulated), simulated, rule == ruleB5) {
		got[v.line] = append(got[v.line], v)
	}
	var lines []int
	for line := range want {
		lines = append(lines, line)
	}
	for line := range got {
		if _, marked := want[line]; !marked {
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	for _, line := range lines {
		expected := slices.Clone(want[line])
		actual := make([]string, 0, len(got[line]))
		for _, v := range got[line] {
			actual = append(actual, v.rule)
		}
		slices.Sort(expected)
		slices.Sort(actual)
		if !slices.Equal(expected, actual) {
			t.Errorf("第 %d 行：want %v，实际报出 %s", line, expected, describeViolations(got[line]))
		}
	}
	if group == "violation" {
		marked := false
		for _, rules := range want {
			marked = marked || slices.Contains(rules, rule)
		}
		if !marked {
			t.Errorf("violation 样例没有用 want 标出对规则 %s 的预期", rule)
		}
	}
	return selectors
}

func TestBoundarySamples(t *testing.T) {
	boundarySamples(t)
}

// TestBoundaryB5PlaceholderCount 固定 ? 的个数与参数个数的判定：每个 ? 对应跟在片段后面的一个参数，单引号
// 里的 ? 也占一个参数；GORM 不按 ? 对应参数的写法不按个数报出——参数以省略号展开，片段里带 @ 时按名字
// 绑定参数，条件是一个单词而后面只跟一个参数时写成「这一列等于参数」，Joins 只带一个连接作参数。
func TestBoundaryB5PlaceholderCount(t *testing.T) {
	g := loadGate(t)
	const source = `package sample

import (
	"database/sql"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func counts(tx *gorm.DB, ids []int) {
	tx.Where("? IN ?", clause.Column{Name: "id"}, ids...) // want none
	tx.Where("? = '?'", 1, 2) // want none
	tx.Where("? = ?", clause.Column{Name: "id"}, 1, 2) // want placeholder-count
	tx.Where("? = ?", clause.Column{Name: "id"}) // want placeholder-count
	tx.Where("id = 1", 1) // want placeholder-count
	tx.Raw("SELECT ? WHERE @rank = @rank + 1", clause.Column{Name: "id"}, 1) // want none
	tx.Exec("UPDATE ? SET ? = @v", clause.Table{Name: "tokens"}, clause.Column{Name: "name"}, sql.Named("v", 1)) // want none
	_ = clause.NamedExpr{SQL: "? = @v", Vars: []any{clause.Column{Name: "id"}, sql.Named("v", 1)}} // want none
	_ = clause.NamedExpr{SQL: "? = ?", Vars: []any{1}} // want placeholder-count
	_ = clause.Expr{SQL: "? = ?", Vars: []any{1}} // want placeholder-count
	tx.Where("name", 1) // want identifier
	tx.Joins("Orders", tx.Where("? = ?", clause.Column{Name: "user_id"}, 1)) // want identifier
	tx.Find(&ids, "? = ?", clause.Column{Name: "id"}, 1, 2) // want placeholder-count
	tx.Select("?", clause.Column{Name: "id"}, clause.Column{Name: "name"}) // want placeholder-count
}
`
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "probe.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg := &sourcePackage{dir: "internal/zzprobe", name: "sample"}
	src := newSourceFile("internal/zzprobe/probe.go", fset, parsed)
	src.pkg = pkg
	pkg.files = []*sourceFile{src}
	pkg.index()
	got := g.check(src, ruleScope{}, "internal/zzprobe/probe.go", true)
	byLine := map[int][]string{}
	for _, v := range got {
		if v.rule != ruleB5 {
			t.Errorf("报出了 %s 以外的规则：%s", ruleB5, v)
		}
		byLine[v.line] = append(byLine[v.line], v.kind)
	}
	for n, line := range strings.Split(source, "\n") {
		_, mark, ok := strings.Cut(line, "// want ")
		if !ok {
			continue
		}
		want := strings.Fields(mark)
		slices.Sort(want)
		if want[0] == "none" {
			want = nil
		}
		kinds := byLine[n+1]
		slices.Sort(kinds)
		if !slices.Equal(kinds, want) {
			var lines []violation
			for _, v := range got {
				if v.line == n+1 {
					lines = append(lines, v)
				}
			}
			t.Errorf("第 %d 行：want %v，实际报出 %s", n+1, want, describeViolations(lines))
		}
	}
}

// TestBoundaryB5InterfaceMethod 固定经接口上声明的方法拿到的句柄同样受检：方法在另一个包的接口里声明，
// 结果类型按接口声明所在文件的导入表解析，接口里嵌入的接口同样找。
func TestBoundaryB5InterfaceMethod(t *testing.T) {
	const declared = `package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

type HandleSource interface {
	MainDB() *dbstore.Handle
}

type Context interface {
	HandleSource
	DB() *dbstore.Handle
	Kind() string
}
`
	const used = `package sample

import (
	schema "github.com/NookMux/NookMux/internal/zzschema"
)

func run(ctx schema.Context, id int) error {
	var rows []int
	if err := ctx.DB().Model(&rows).Where("id = ?", id).Find(&rows).Error; err != nil {
		return err
	}
	return ctx.MainDB().Model(&rows).Where("? = ?", id, 1, 2).Limit(1).Find(&rows).Error
}
`
	fset := token.NewFileSet()
	g := &gate{fset: fset, byDir: map[string]*sourcePackage{}}
	var use *sourceFile
	for path, text := range map[string]string{"internal/zzschema/schema.go": declared, "internal/zzprobe/used.go": used} {
		parsed, err := parser.ParseFile(fset, path, text, 0)
		if err != nil {
			t.Fatal(err)
		}
		src := newSourceFile(path, fset, parsed)
		pkg := &sourcePackage{dir: pathDir(path), name: parsed.Name.Name, files: []*sourceFile{src}}
		src.pkg = pkg
		pkg.index()
		g.byDir[pkg.dir] = pkg
		if strings.HasSuffix(path, "used.go") {
			use = src
		}
	}
	line := func(fragment string) int { return 1 + strings.Count(used[:strings.Index(used, fragment)], "\n") }
	want := []violation{
		{file: "internal/zzprobe/used.go", line: line(`Where("id = ?", id)`), rule: ruleB5, kind: kindB5Identifier},
		{file: "internal/zzprobe/used.go", line: line(`ctx.MainDB()`), rule: ruleB5, kind: kindB5PlaceholderCount},
	}
	got := g.check(use, ruleScope{}, "internal/zzprobe/used.go", true)
	if len(got) != len(want) {
		t.Fatalf("want %d 处违规，实际报出 %s", len(want), describeViolations(got))
	}
	for i, v := range got {
		if v.file != want[i].file || v.line != want[i].line || v.rule != want[i].rule || v.kind != want[i].kind {
			t.Errorf("第 %d 处：want %s:%d 的 %s（%s），实际报出 %s", i+1, want[i].file, want[i].line, want[i].rule, want[i].kind, v)
		}
	}
}

// TestBoundaryPackageCalls 固定 B3 对本包函数与方法调用的判定在声明与调用分属同包的不同文件时的
// 结果：结果类型按声明所在文件的导入表解析，方法按方法名在本包的声明里找。
func TestBoundaryPackageCalls(t *testing.T) {
	g := loadGate(t)
	const declared = `package sample

import (
	. "gorm.io/gorm/clause"
)

func ownerCondition(owner int) Expression { return Eq{Column: Column{Name: "owner_id"}, Value: owner} }

func (q queries) conditions() []Expression { return nil }

func textCondition() string { return "age > 1" }
`
	const used = `package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

type queries struct{}

func run(h *dbstore.Handle, owner int) error {
	var rows []int
	if err := h.Where(ownerCondition(owner)).Find(&rows).Error; err != nil {
		return err
	}
	if err := h.Where(queries{}.conditions()).Find(&rows).Error; err != nil {
		return err
	}
	return h.Where(textCondition()).Find(&rows).Error
}
`
	fset := token.NewFileSet()
	pkg := &sourcePackage{}
	for path, text := range map[string]string{"declared.go": declared, "used.go": used} {
		parsed, err := parser.ParseFile(fset, path, text, 0)
		if err != nil {
			t.Fatalf("解析 %s 失败: %v", path, err)
		}
		src := newSourceFile(path, fset, parsed)
		src.pkg = pkg
		pkg.files = append(pkg.files, src)
	}
	slices.SortFunc(pkg.files, func(a, b *sourceFile) int { return strings.Compare(a.path, b.path) })
	pkg.index()
	var use *sourceFile
	for _, src := range pkg.files {
		if src.path == "used.go" {
			use = src
		}
	}
	got := g.check(use, ruleScope{resource: true}, "internal/store/sample/used.go", false)
	wantLine := 1 + strings.Count(used[:strings.Index(used, "h.Where(textCondition())")], "\n")
	if len(got) != 1 || got[0].rule != ruleB3 || got[0].line != wantLine || !strings.Contains(got[0].msg, "textCondition") {
		t.Fatalf("同包另一个文件里的声明：want 第 %d 行一处 %s（textCondition 的结果是 string），实际报出 %s", wantLine, ruleB3, describeViolations(got))
	}
}

// gormMember 是 GORM 导出接口面上的一个成员。
type gormMember struct {
	kind string // "方法" 或 "字段"
	name string
}

// gormExportedMembers 用反射列出 GORM 的导出接口面：*gorm.DB、gorm.Config 与 *gorm.Config 的
// 导出方法，gorm.Config 与 *gorm.DB 的导出字段，按名字去重后排序。
func gormExportedMembers(t *testing.T) []gormMember {
	t.Helper()
	method := func(typ reflect.Type, i int) string { return typ.Method(i).Name }
	field := func(typ reflect.Type, i int) string {
		name := ""
		if typ.Field(i).IsExported() {
			name = typ.Field(i).Name
		}
		return name
	}
	dbPointer, db := reflect.TypeOf(&gorm.DB{}), reflect.TypeOf(gorm.DB{})
	configPointer, config := reflect.TypeOf(&gorm.Config{}), reflect.TypeOf(gorm.Config{})
	var members []gormMember
	seen := map[string]bool{}
	add := func(kind string, typ reflect.Type, count int, nameOf func(reflect.Type, int) string) {
		for i := range count {
			name := nameOf(typ, i)
			if name != "" && !seen[name] {
				seen[name] = true
				members = append(members, gormMember{kind: kind, name: name})
			}
		}
	}
	add("方法", dbPointer, dbPointer.NumMethod(), method)
	add("方法", configPointer, configPointer.NumMethod(), method)
	add("方法", config, config.NumMethod(), method)
	add("字段", config, config.NumField(), field)
	add("字段", db, db.NumField(), field)
	slices.SortFunc(members, func(a, b gormMember) int { return strings.Compare(a.name, b.name) })
	return members
}

// handleMethodNames 返回 *Handle 上声明的方法名，取自 internal/store/db 目录下的全部非测试 Go 文件。
func handleMethodNames(g *gate) []string {
	names := make([]string, 0, len(g.handleMethods))
	for _, m := range g.handleMethods {
		names = append(names, m.name)
	}
	return names
}

// checkGormSurface 用反射核对 B2 的归类清单与 GORM 的导出接口面一一对应：每个导出方法与导出字段
// 都归入「句柄自己的方法、放行、禁用」三者之一；放行与禁用清单里的名字必须是 GORM 的导出成员，
// GORM 接口面之外的禁用名字必须不是。只做反射与源码解析，不连接数据库。
func checkGormSurface(t *testing.T) {
	t.Helper()
	members := gormExportedMembers(t)
	classes := []struct {
		label string
		names []string
	}{
		{"句柄自己的方法", handleMethodNames(loadGate(t))},
		{"放行", b2Allowed},
		{"禁用", b2ForbiddenGORM},
	}
	counts := make([]int, len(classes))
	for _, member := range members {
		var own []string
		for i, class := range classes {
			if slices.Contains(class.names, member.name) {
				own = append(own, class.label)
				counts[i]++
			}
		}
		switch len(own) {
		case 1:
		case 0:
			t.Errorf("GORM 的导出%s %s 没有归入 B2：把它写进 b2Allowed（放行）或 b2ForbiddenGORM（禁用），或在 internal/store/db 下给 *Handle 声明同名方法", member.kind, member.name)
		default:
			t.Errorf("GORM 的导出%s %s 同时归入了%s：每个名字只归入一类", member.kind, member.name, strings.Join(own, "、"))
		}
	}
	isMember := func(name string) bool {
		return slices.ContainsFunc(members, func(m gormMember) bool { return m.name == name })
	}
	for _, class := range classes[1:] {
		for _, name := range class.names {
			if !isMember(name) {
				t.Errorf("B2 的%s清单里的 %s 不是 GORM 的导出方法或字段：清单里只写 GORM 导出的名字", class.label, name)
			}
		}
	}
	for _, name := range b2ForbiddenOutsideGORM {
		if isMember(name) {
			t.Errorf("b2ForbiddenOutsideGORM 里的 %s 是 GORM 的导出方法或字段：把它写进 b2ForbiddenGORM", name)
		}
	}
	for i, class := range classes {
		t.Logf("%s %d 个", class.label, counts[i])
	}
}

// TestBoundaryGormSurface 固定 B2 的归类清单覆盖 GORM 的全部导出成员：GORM 升级后新增的导出方法
// 或字段没有归类，测试因此失败，直到把它归入放行或禁用。
func TestBoundaryGormSurface(t *testing.T) {
	checkGormSurface(t)
}

// TestBoundaryRepo 对仓库里全部非测试 Go 文件执行守门检查，对测试文件执行 B5，并核对 boundary_allow.txt。
func TestBoundaryRepo(t *testing.T) {
	// 守门规则先过样例与 GORM 接口面的归类：样例不过或归类不全时规则本身不可信，全仓的结果没有意义。
	t.Run("samples", boundarySamples)
	t.Run("gorm-surface", checkGormSurface)
	if t.Failed() {
		return
	}
	g := loadGate(t)
	all := loadGateWithTests(t)
	root, err := repoRootPath()
	if err != nil {
		t.Fatal(err)
	}
	// 例外清单里的每个路径都要对应仓库里现存的文件或目录（测试文件也在内）：路径写错时例外会悄悄失效。
	for _, ex := range gateExceptions {
		if !all.hasPath(ex.path) {
			t.Errorf("例外清单里的路径 %s 在仓库里不存在", ex.path)
		}
	}

	present := map[allowEntry][]violation{}
	// ? 的个数与参数个数不一致的片段执行时必然出错，不登记在 boundary_allow.txt 里，报出即失败。
	record := func(violations []violation) {
		for _, v := range violations {
			if v.kind == kindB5PlaceholderCount {
				t.Errorf("%s", v)
				continue
			}
			entry := allowEntry{file: v.file, rule: v.rule}
			present[entry] = append(present[entry], v)
		}
	}
	for _, pkg := range g.packages {
		for _, src := range pkg.files {
			record(g.check(src, scopeOf(src.path), src.path, true))
		}
	}
	tests := 0
	for _, pkg := range all.packages {
		for _, src := range pkg.files {
			if src.isTest {
				tests++
				record(all.check(src, scopeOf(src.path), src.path, true))
			}
		}
	}
	entries := slices.SortedFunc(maps.Keys(present), compareAllowEntry)
	t.Logf("扫描 %d 个非测试 Go 文件与 %d 个测试文件，例外清单外的违规 %d 处", len(g.files), tests, len(entries))

	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(allowListRelPath)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if len(entries) > 0 {
			lines := make([]string, 0, len(entries))
			for _, entry := range entries {
				lines = append(lines, present[entry][0].String())
			}
			t.Errorf("例外清单外还有 %d 处违规，而 boundary_allow.txt 不存在。把这些文件逐条记进该文件（每行「文件路径 规则编号」），首行写「# max: %d」：\n%s",
				len(entries), len(entries), strings.Join(lines, "\n"))
		}
	case err != nil:
		t.Fatalf("读取 %s 失败: %v", allowListRelPath, err)
	default:
		max, recorded, err := parseAllowList(string(data))
		if err != nil {
			t.Fatalf("boundary_allow.txt 格式不对: %v", err)
		}
		for _, entry := range recorded {
			if _, exists := present[entry]; !exists {
				t.Errorf("boundary_allow.txt 的条目「%s」已过期：%s 已没有违反规则 %s 的写法，删掉这一行", entry, entry.file, entry.rule)
			}
		}
		for _, entry := range entries {
			if !slices.Contains(recorded, entry) {
				lines := make([]string, 0, len(present[entry]))
				for _, v := range present[entry] {
					lines = append(lines, v.String())
				}
				t.Errorf("下面的违规没有记进 boundary_allow.txt（登记为「%s」）：\n%s", entry, strings.Join(lines, "\n"))
			}
		}
		switch {
		case len(entries) > max:
			t.Errorf("例外清单外的违规有 %d 处，超过 boundary_allow.txt 首行的上限 %d：消除新出现的违规，或在登记它们之后把首行改成新的条数", len(entries), max)
		case len(entries) == 0:
			t.Errorf("例外清单外的违规有 0 处，少于 boundary_allow.txt 首行的上限 %d：没有例外清单外的违规时删除 boundary_allow.txt", max)
		case len(entries) < max:
			t.Errorf("例外清单外的违规有 %d 处，少于 boundary_allow.txt 首行的上限 %d：把首行改成「# max: %d」", len(entries), max, len(entries))
		}
	}
}

// hasPath 判断仓库里是否存在这个文件，或这个含 Go 文件的目录。
func (g *gate) hasPath(path string) bool {
	return g.files[path] != nil || g.byDir[path] != nil
}
