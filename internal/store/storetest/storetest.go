// Package storetest 为「在真实数据库上跑测试」提供底座：按环境变量选定数据库，
// 把某个库注入主库或日志库的 DSN 环境变量，并为生产启动路径
// （dbmigrate.InitDB / dbmigrate.InitLogDB）准备一个空库。支持的数据库与生产
// 一致：SQLite、MySQL、PostgreSQL、openGauss、金仓 KingbaseES、达梦 DM8。
//
// # 用法
//
// 依赖真实数据库的测试以 TestLive 开头、放在 *_live_test.go 文件里，开头调用
// Boot，随后走生产启动路径并断言：
//
//	func TestLiveXxx(t *testing.T) {
//	    storetest.Boot(t)
//	    storetest.RunAsMaster(t)
//
//	    if err := dbmigrate.InitDB(); err != nil {
//	        t.Fatalf("InitDB: %v", err)
//	    }
//	    // 断言
//	}
//
// 日志库需要与主库是不同种类的数据库时，用 PickLogPeer 取另一个库、写入
// LOG_SQL_DSN，再调用 dbmigrate.InitLogDB。
//
// NOOKMUX_TEST_KIND 未设置时 Current 与 Boot 调用 t.Skip，普通 go test ./...
// 不会触达任何数据库。真实库测试由 scripts/live-db-test.sh 运行。直接运行
// go test 时须带 -count=1 与 -p 1：数据库状态不在 go test 的缓存键里，不加
// -count=1 可能拿到缓存的通过结果；go test 默认并发运行多个包的测试二进制，
// 同一个库上的包会互相清表，-p 1 让它们串行。
//
// # 一个进程只连一种主库
//
// dbstore.ChooseDB 只把 infradb.Using* 旗标置 true、从不复位；Boot 在测试结束时把
// 它们复原，但进程里还有随主库类型定型的状态（例如达梦下归一过布尔默认值的模型
// schema 缓存），所以与生产进程一样，一个测试进程只对应一种主库。运行脚本为每种
// 库各起一个 go test 进程，设置 NOOKMUX_TEST_KIND 与 NOOKMUX_TEST_DSN，并把其余
// 可用的库以 NOOKMUX_TEST_DSN_<KIND 大写> 传入进程，供 Peers / PickLogPeer 选用。
//
// # 会清空目标库
//
// Boot 删除目标库当前 schema 里的全部数据表，测试自身也会写入数据。
// NOOKMUX_TEST_DSN 必须指向专用测试库，切勿指向生产库。
//
// # 依赖边界
//
// 本包的非测试源码只依赖 internal/common、dbstore、internal/store/dialect、internal/infra/db、
// GORM 与标准库。各资源包
// （token、user、channel 等）与 dbmigrate 的测试都要导入本包，本包一旦反向
// 依赖它们就会形成导入环；imports_test.go 守住这条边界。dbstore 的包内测试
// 同样不能导入本包（会成环），需要时写成外部测试包。
package storetest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
)

const (
	// kindEnv 是本进程连接的数据库种类，取值为 Kind 之一。
	kindEnv = "NOOKMUX_TEST_KIND"
	// dsnEnv 是本进程连接的数据库的 DSN，SQLite 为空串。
	dsnEnv = "NOOKMUX_TEST_DSN"
	// dsnEnvPrefix 加 Kind 的大写形式是某种数据库的 DSN 环境变量名，
	// 例如 NOOKMUX_TEST_DSN_MYSQL。
	dsnEnvPrefix = "NOOKMUX_TEST_DSN_"
)

// Kind 是数据库种类，取值与 scripts/live-db-test.sh 的 kind 参数一致，由方言包定义。
type Kind = dialect.Kind

// 全部数据库种类。
const (
	KindSQLite    = dialect.SQLite
	KindMySQL     = dialect.MySQL
	KindPostgres  = dialect.PostgreSQL
	KindOpenGauss = dialect.OpenGauss
	KindKingbase  = dialect.Kingbase
	KindDameng    = dialect.Dameng
)

// kinds 按固定顺序列出全部数据库种类，Peers 的返回顺序与此一致。接入新库时先在方言包
// 登记它的种类与家族，再把它加进这里。
var kinds = []Kind{KindSQLite, KindMySQL, KindPostgres, KindOpenGauss, KindKingbase, KindDameng}

// kindFamily 返回 kind 所属的方言家族，口径取自方言包。
func kindFamily(kind Kind) (dialect.Family, error) {
	d, err := dialect.For(kind)
	if err != nil {
		return "", err
	}
	return d.Family(), nil
}

// Target 是一个可供测试连接的数据库。
type Target struct {
	Kind Kind
	// DSN 是生产启动路径识别的连接串。SQLite 的 DSN 是本测试专属的临时库文件
	// （由 Current 创建），写入环境变量时为空串。
	DSN string
}

// parseKind 校验数据库种类名。
func parseKind(raw string) (Kind, error) {
	kind := Kind(raw)
	if !slices.Contains(kinds, kind) {
		return "", fmt.Errorf("%s 的取值 %q 不受支持，可选：%s", kindEnv, raw, kindNames())
	}
	return kind, nil
}

// kindNames 依次列出全部数据库种类名。
func kindNames() string {
	names := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		names = append(names, string(kind))
	}
	return strings.Join(names, " | ")
}

// dsnEnvName 返回某种数据库的 DSN 环境变量名。
func dsnEnvName(kind Kind) string {
	return dsnEnvPrefix + strings.ToUpper(string(kind))
}

// validateDSN 校验 name 所指环境变量里的 DSN 能否作为 kind 库的连接串。DSN 为空时
// 生产启动路径会退回 SQLite，种类与 DSN 对不上属于运行配置错误。报错信息不回显
// DSN，避免口令进入测试输出。
func validateDSN(kind Kind, name, dsn string) error {
	if kind == KindSQLite {
		if strings.TrimSpace(dsn) != "" {
			return fmt.Errorf("%s 应为空串（%s 库不通过 DSN 连接）", name, kind)
		}
		return nil
	}
	dbType, err := infradb.ParseDBTypeFromDSN(dsn)
	if err != nil || dbType != dbstore.KindToDBType(kind) {
		return fmt.Errorf("%s 缺失或不是 %s 库的 DSN", name, kind)
	}
	return nil
}

// currentFromEnv 读取 NOOKMUX_TEST_KIND 与 NOOKMUX_TEST_DSN，found 为 false 表示
// 未设置 NOOKMUX_TEST_KIND。SQLite 的 DSN 在此仍为空串，库文件由 Current 创建。
func currentFromEnv() (target Target, found bool, err error) {
	raw, set := os.LookupEnv(kindEnv)
	if !set {
		return Target{}, false, nil
	}
	kind, err := parseKind(raw)
	if err != nil {
		return Target{}, false, err
	}
	dsn := os.Getenv(dsnEnv)
	if err := validateDSN(kind, dsnEnv, dsn); err != nil {
		return Target{}, false, err
	}
	return Target{Kind: kind, DSN: dsn}, true, nil
}

// sqliteQuery 取 infradb.SQLitePath 取值里的查询参数（含前导 ?），没有则返回空串。
func sqliteQuery(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[i:]
	}
	return ""
}

// Current 返回本进程连接的库，取自 NOOKMUX_TEST_KIND 与 NOOKMUX_TEST_DSN。
// NOOKMUX_TEST_KIND 未设置时调用 t.Skip；取值与 DSN 对不上时判测试失败，
// 避免连接串缺失时生产启动路径悄悄退回 SQLite。SQLite 库是本测试专属的临时
// 文件，查询参数沿用 infradb.SQLitePath 的取值。
func Current(t testing.TB) Target {
	t.Helper()
	target, set, err := currentFromEnv()
	if !set {
		t.Skip("未设置 NOOKMUX_TEST_KIND，跳过真实数据库测试（运行方式见 scripts/live-db-test.sh）")
	}
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	if target.Kind == KindSQLite {
		target.DSN = filepath.Join(t.TempDir(), "test.db") + sqliteQuery(infradb.SQLitePath)
	}
	return target
}

// Apply 把目标库写入名为 envName 的环境变量（SQL_DSN 或 LOG_SQL_DSN），测试结束时
// 复原。SQLite 目标写入空串——生产启动路径以空 DSN 表示 SQLite——并让
// infradb.SQLitePath 指向目标库文件。目标的种类与 DSN 对不上时判测试失败，
// 避免连接串缺失时生产启动路径悄悄退回 SQLite。
func (tg Target) Apply(t testing.TB, envName string) {
	t.Helper()
	if tg.Kind != KindSQLite {
		if err := validateDSN(tg.Kind, "Target.DSN", tg.DSN); err != nil {
			t.Fatalf("storetest: %v", err)
		}
		t.Setenv(envName, tg.DSN)
		return
	}
	if tg.DSN == "" {
		t.Fatalf("storetest: SQLite 目标缺少库文件，须由 Current 构造")
	}
	t.Setenv(envName, "")
	previous := infradb.SQLitePath
	infradb.SQLitePath = tg.DSN
	t.Cleanup(func() { infradb.SQLitePath = previous })
}

// peersFromEnv 返回 NOOKMUX_TEST_DSN_<KIND 大写> 里已设置的其它数据库，顺序同
// kinds。SQLite 库是各测试自建的临时文件，没有可供别的测试使用的 DSN，生产上
// 也不会作为独立的日志库，不在其中。
func peersFromEnv(current Kind) ([]Target, error) {
	var peers []Target
	for _, kind := range kinds {
		if kind == current || kind == KindSQLite {
			continue
		}
		name := dsnEnvName(kind)
		dsn, set := os.LookupEnv(name)
		if !set || strings.TrimSpace(dsn) == "" {
			continue
		}
		if err := validateDSN(kind, name, dsn); err != nil {
			return nil, err
		}
		peers = append(peers, Target{Kind: kind, DSN: dsn})
	}
	return peers, nil
}

// Peers 返回进程内可用的其它数据库：NOOKMUX_TEST_DSN_<KIND 大写> 里已设置且非空
// 的库，不含当前库与 SQLite。
func Peers(t testing.TB) []Target {
	t.Helper()
	peers, err := peersFromEnv(Current(t).Kind)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	return peers
}

// logPeerFamilies 给出 current 作为主库时日志库候选家族的优先顺序。
func logPeerFamilies(current Kind) ([]dialect.Family, error) {
	family, err := kindFamily(current)
	if err != nil {
		return nil, err
	}
	switch family {
	case dialect.FamilyPostgreSQL:
		return []dialect.Family{dialect.FamilyMySQL}, nil
	case dialect.FamilyMySQL:
		return []dialect.Family{dialect.FamilyPostgreSQL}, nil
	case dialect.FamilySQLite, dialect.FamilyDameng:
		return []dialect.Family{dialect.FamilyMySQL, dialect.FamilyPostgreSQL}, nil
	}
	return nil, fmt.Errorf("家族 %q 没有登记日志库候选", family)
}

// PickLogPeer 为「主库与日志库是不同种类」的测试挑选日志库：PG 系主库配 MySQL，
// MySQL 主库配 PG 系，SQLite 与达梦主库优先配 MySQL、其次 PG 系；同一家族内
// 按 kinds 的顺序取第一个可用库。没有可用库时返回 false。
func PickLogPeer(t testing.TB) (Target, bool) {
	t.Helper()
	current := Current(t)
	peers, err := peersFromEnv(current.Kind)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	wants, err := logPeerFamilies(current.Kind)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	families := make(map[Kind]dialect.Family, len(peers))
	for _, peer := range peers {
		family, err := kindFamily(peer.Kind)
		if err != nil {
			t.Fatalf("storetest: %v", err)
		}
		families[peer.Kind] = family
	}
	for _, want := range wants {
		for _, peer := range peers {
			if families[peer.Kind] == want {
				return peer, true
			}
		}
	}
	return Target{}, false
}

// Boot 让接下来的 dbmigrate.InitDB / dbmigrate.InitLogDB 面对一个空库：关闭上一个
// 测试留在 dbstore.DB / dbstore.LOG_DB 里的连接，按生产方式打开目标库并删除其中
// 全部数据表后关闭，再把目标库写入 SQL_DSN、把 LOG_SQL_DSN 置空（日志库与主库
// 同库）。返回值就是已注入的主库。
//
// 测试结束时关闭本次 InitDB / InitLogDB 留在 dbstore.DB / dbstore.LOG_DB 里的
// 连接，并把 Boot 改动过的数据库类型旗标、日志库类型与保留字列的引用形式复原到
// 测试之前，同一进程里的其它测试不受影响；SQLite 的临时库文件也得以随测试目录
// 一起清理。
func Boot(t testing.TB) Target {
	t.Helper()
	target := Current(t)
	// 清理按后登记先执行：进程级状态留到环境变量与连接都处理完之后再复原。
	previous := saveProcessState()
	t.Cleanup(func() {
		if err := previous.restore(); err != nil {
			t.Errorf("storetest: 复原进程级状态失败: %v", err)
		}
	})
	if err := releaseGlobals(); err != nil {
		t.Fatalf("storetest: 关闭上一个测试留下的数据库连接失败: %v", err)
	}
	t.Cleanup(func() {
		if err := releaseGlobals(); err != nil {
			t.Errorf("storetest: 关闭测试留下的数据库连接失败: %v", err)
		}
	})

	target.Apply(t, "SQL_DSN")
	t.Setenv("LOG_SQL_DSN", "")
	// 日志库与主库同库，日志库类型回到进程初值；ChooseDB 打开独立日志库时才会改写它。
	infradb.LogSqlType = infradb.DatabaseTypeSQLite

	handle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("storetest: 按生产方式打开 %s 主库失败: %v", target.Kind, err)
	}
	defer func() {
		if err := handle.Close(); err != nil {
			t.Errorf("storetest: 关闭 %s 主库连接失败: %v", target.Kind, err)
		}
	}()
	DropAllTables(t, handle.DB)
	return target
}

// MainDB 按生产方式打开当前测试库（Current），返回它的 GORM 句柄，供方言层测试直接在
// 句柄上工作；测试结束时关闭。它不改写 dbstore.DB / dbstore.LOG_DB，也不清空库：需要空库时
// 先调用 Boot。
func MainDB(t testing.TB) *gorm.DB {
	t.Helper()
	target := Current(t)
	handle, err := dbstore.Open(target.Kind, target.DSN)
	if err != nil {
		t.Fatalf("storetest: 打开 %s 库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("storetest: 关闭 %s 库连接失败: %v", target.Kind, err)
		}
	})
	return handle.DB
}

// DropAllTables 删除 db 所指库当前 schema 里的全部数据表，并校验删除后清单为空。
// 清单与删除语句都出自各方言的 Migrator，方言差异（SQLite 不接受
// DROP TABLE … CASCADE 等）由驱动处理。
func DropAllTables(t testing.TB, db *gorm.DB) {
	t.Helper()
	migrator := db.Migrator()
	tables, err := migrator.GetTables()
	if err != nil {
		t.Fatalf("storetest: 列出数据表失败: %v", err)
	}
	for _, table := range tables {
		// SQLite 的清单含 sqlite_sequence 等内部表，名称以 sqlite_ 开头，不允许删除。
		if strings.HasPrefix(table, "sqlite_") {
			continue
		}
		if err := migrator.DropTable(table); err != nil {
			t.Fatalf("storetest: 删除数据表 %s 失败: %v", table, err)
		}
	}
	remaining, err := migrator.GetTables()
	if err != nil {
		t.Fatalf("storetest: 列出数据表失败: %v", err)
	}
	var left []string
	for _, table := range remaining {
		if !strings.HasPrefix(table, "sqlite_") {
			left = append(left, table)
		}
	}
	if len(left) > 0 {
		t.Fatalf("storetest: 删除后仍剩数据表: %s（是否有其它进程正在同一库上运行测试？同一库上的测试必须串行，go test 需带 -p 1）", strings.Join(left, ", "))
	}
}

// processState 是 dbstore.ChooseDB 打开连接时改写的进程级状态。
type processState struct {
	usingSQLite     bool
	usingMySQL      bool
	usingPostgreSQL bool
	usingOpenGauss  bool
	usingKingbase   bool
	usingDM         bool
	logSqlType      string
}

// saveProcessState 读取当前的进程级状态。
func saveProcessState() processState {
	return processState{
		usingSQLite:     infradb.UsingSQLite,
		usingMySQL:      infradb.UsingMySQL,
		usingPostgreSQL: infradb.UsingPostgreSQL,
		usingOpenGauss:  infradb.UsingOpenGauss,
		usingKingbase:   infradb.UsingKingbase,
		usingDM:         infradb.UsingDM,
		logSqlType:      infradb.LogSqlType,
	}
}

// restore 写回进程级状态。保留字列的引用形式由数据库类型旗标与 LOG_SQL_DSN 决定
// （dbstore.InitCol），在此一并重算，因此须在环境变量复原之后调用。
func (s processState) restore() error {
	infradb.UsingSQLite = s.usingSQLite
	infradb.UsingMySQL = s.usingMySQL
	infradb.UsingPostgreSQL = s.usingPostgreSQL
	infradb.UsingOpenGauss = s.usingOpenGauss
	infradb.UsingKingbase = s.usingKingbase
	infradb.UsingDM = s.usingDM
	infradb.LogSqlType = s.logSqlType
	return dbstore.InitCol()
}

// closeHandle 关闭一个句柄的连接池，nil 句柄不做任何事。
func closeHandle(handle *dbstore.Handle) error {
	if handle == nil {
		return nil
	}
	return handle.Close()
}

// releaseGlobals 关闭 dbstore.DB 与 dbstore.LOG_DB 里的连接并把两个句柄清空，
// 对应生产进程 InitDB 之前的状态。
func releaseGlobals() error {
	err := closeHandle(dbstore.LOG_DB)
	if dbstore.DB != dbstore.LOG_DB {
		err = errors.Join(err, closeHandle(dbstore.DB))
	}
	dbstore.DB, dbstore.LOG_DB = nil, nil
	return err
}
