// Package dbschema 是版本化迁移的执行器：迁移锁、系统表 schema_migrations、脚本目录的加载与核对、
// 守卫函数，以及按版本号依次执行迁移的执行器。本包只依赖 dbstore、dialect 与标准库；Go 迁移的实现与
// 版本登记由调用方提供，Go 迁移经本包的 Context 取句柄。
//
// # 轨道与版本
//
// 迁移分两条轨道：主库轨道 TrackMain 与日志库轨道 TrackLog，两条轨道的版本行记在同一张系统表
// schema_migrations 里，用 track 列区分。每条轨道是一个从 1 起连续编号的版本序列，每个版本是一个 SQL
// 脚本（KindSchemaSQL）或一个 Go 函数。SQL 脚本从一个 io/fs.FS 按下面的目录结构读取，Go 迁移由调用方
// 以 GoVersion 登记；NewPlan 把两者合并成 Plan，合并时核对每个数据库种类、每条轨道上的版本号连续、
// 没有重复，每个版本恰有一种实现，同一个版本号在各个数据库上的名称相同。
//
//	<数据库种类>/<轨道>/<四位版本号>_<名称>.sql
//
// 数据库种类目录有 sqlite、mysql、postgres、opengauss、kingbase、dameng 六个，轨道目录有 main 与 log。
// 种类目录里没有的脚本取所属方言家族目录里的那一份：PostgreSQL、openGauss、金仓共用 postgres 目录。
//
// # 执行
//
// Run 对一个库执行一次迁移：取迁移锁，确认版本表存在，读出各轨道的版本行并与程序里的版本核对，判定
// 全新库还是存量库，然后按版本号从小到大执行尚未应用的版本，每个版本执行完成之后才写它的版本行。
// 执行器不做任何自动修复：校验和不一致、名称不一致、库里多出不向后兼容的版本都是错误。尚未应用的版本由
// MissingVersions 求出。不执行迁移、只核对版本的从节点用 ReadApplied 读出版本行，用 VerifyApplied 核对名称、
// 校验和与库里多出的版本，用同一个 MissingVersions 求出程序里有而库里没有的版本。
//
// 执行器下发的每条脚本语句都交给 Options.ObserveStatement（带轨道、版本号、语句序号与语句文本），没有设置时
// 不调用任何回调。
//
// # 脚本格式
//
// 脚本文件一律 LF 换行。第一个标记行之前只能有注释与声明，每一种声明在一个脚本里最多写一行：
//
//	-- @rollback_safe true|false  这个版本应用之后，只认识更早版本的程序能否对这个库启动
//	-- @only 种类,种类            只对列出的数据库种类执行这个脚本，其余数据库不执行、直接把这个版本记为已应用
//	-- @statement_timeout 时长    这个版本里每条语句的执行时限，只在 openGauss 上生效，上限 60m
//	-- @foreign_key_checks off    MySQL 上执行这个脚本期间关闭执行迁移语句的连接上的外键检查
//
// 只对部分数据库生效的两种声明只能写在它能生效的数据库的脚本目录里：statement_timeout 写在 opengauss 目录里，
// 或者 postgres 目录里（openGauss 没有自己的同名脚本时使用 postgres 目录的脚本）；foreign_key_checks off 写在
// mysql 目录里，写在别的目录里是加载错误。statement_timeout 与 foreign_key_checks 只允许出现在声明 rollback_safe
// false 的脚本里，statement_timeout 唯一的例外是 opengauss 目录里主库轨道版本 8 的脚本。脚本含破坏性语句（删表、
// 改表名、改列名、改列类型、改列定义、删列、删索引、加非空、加去默认值、加删约束、改主键约束名、改序列名，以及
// 多子句 ALTER TABLE、搬运数据与保留自增计数）时必须声明 rollback_safe false，声明 false 的脚本必须含破坏性语句；
// 只有文件头的脚本不做这项核对。每条语句以顶格、单独一行的 -- @statement 开始，到下一条标记或文件末尾结束；一条
// 语句整体执行，不带末尾分号；行注释 -- 的后面必须跟空白（换行也算）或者到行尾。
//
// 每个语句块是一个 Go 的 text/template，只允许 if、else、end 与十个守卫函数：hasTable、hasColumn、hasIndex、
// hasConstraint、columnNullable、hasSequence 的调用直接作条件，columnType、columnDefault、columnCollation、
// primaryKeyName 与字符串字面量作 eq、ne 比较；条件可以带 not，外面可以带括号，也可以用 and 把两个以上的条件
// 连起来（只能用在没有 else 分支的 if 上）。守卫在每条语句执行之前求值，同一个脚本里前面的语句对后面的守卫
// 可见：
//
//	-- @statement
//	{{- if not (hasColumn "tokens" "expired_reason")}}
//	ALTER TABLE tokens ADD COLUMN expired_reason varchar(255)
//	{{- end }}
//
// 版本 2 起的每个语句块都必须可以重复执行，并且渲染之后只有一条语句：语句带有 IF NOT EXISTS 或 IF EXISTS，
// 或者整条语句处在守卫之内；语句块里写出两条语句时，它们只能分别处在同一个 if 的两个分支里。加载核对认识的
// 语句：建表、删表、改表名；加列、删列、改列名、改列类型、改列定义、加去非空、加去默认值；建索引、删索引；
// 加约束、删约束、改主键约束名（达梦上写成删除主键约束与重建主键约束两条语句）；改序列名；只在 mysql 目录里的
// 多子句 ALTER TABLE；只在 sqlite 目录里的搬运数据与保留自增计数。每种语句只能写在支持它的数据库的目录里；
// 一条语句只带一个子句，多子句 ALTER TABLE、搬运数据与保留自增计数例外。建索引语句可以在表名后面用 USING 指定
// 访问方法（PostgreSQL 系的 gin、gist、brin 等）。语句的对象之后可以跟属于这条语句的内容（表选项、ON COMMIT
// 子句、CASCADE、部分索引的 WHERE、列的类型与默认值），但不得再出现以 CREATE、ALTER 或 DROP 开始的另一条语句。
// 处在守卫之内的语句，守卫必须判断它操作的对象，方向与语句一致：加列、建索引、建表、加约束用否定形式，
// 删列、删索引、删表、改表名、改列名、删约束、加非空用肯定形式，改列类型、改列定义用针对这一列的 columnType、
// columnNullable、columnDefault、columnCollation 比较，加默认值、去默认值用 columnDefault 的 ne 比较，达梦上
// 删除主键约束用 and 连接的两个 primaryKeyName 比较，多子句 ALTER TABLE 用 hasColumn 或 hasIndex 判断这条语句
// 改变其存在与否的列、索引或唯一约束。mysql 目录里的 ALTER、CREATE INDEX、DROP INDEX 语句必须处在守卫之内。
//
// # 校验和清单
//
// 脚本目录里的 checksums.txt 登记着全部脚本的 SHA-256，只增不改：脚本入库之后不再修改，结构变更一律
// 新增版本。VerifyChecksumManifest 比对脚本与清单。
package dbschema

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// MigrationsTable 是记录两条轨道版本行的系统表。
const MigrationsTable = "schema_migrations"

// ChecksumPlaceholder 是版本表里 Go 迁移与基线行的 checksum 列的取值：这两类版本没有脚本内容可以标识。
const ChecksumPlaceholder = "-"

// BaselineVersion 是基线行的版本号。存量库在版本表里有一行版本 0，程序里没有版本 0。
const BaselineVersion = 0

// BaselineName 是基线行的名称。
const BaselineName = "baseline"

// LegacyMarkerPrefix 是旧版本程序写在 options 表里的一次性数据迁移标记的键名前缀。登记 Go 迁移时 GoVersion 的
// LegacyMarker 必须以它开头；启动迁移读出主库 options 表里的旧标记时也按它挑选键。
const LegacyMarkerPrefix = "data_migration."

// Track 是一条迁移轨道。
type Track string

// 两条轨道。
const (
	TrackMain Track = "main"
	TrackLog  Track = "log"
)

// tracks 按执行器处理它们的先后顺序列出全部轨道。
var tracks = []Track{TrackMain, TrackLog}

// VersionKind 是一个版本的种类：结构版本只含 DDL，数据版本只含数据语句。
type VersionKind string

// 四种版本。结构 SQL 由脚本实现；其余三种由 Go 函数实现。
const (
	// KindSchemaSQL 是结构版本，实现是一个 SQL 脚本。
	KindSchemaSQL VersionKind = "schema_sql"
	// KindSchemaGo 是结构版本，实现是一个 Go 迁移。
	KindSchemaGo VersionKind = "schema_go"
	// KindDataTx 是数据版本，函数发出的全部语句与版本行在同一个事务里提交。
	KindDataTx VersionKind = "data_tx"
	// KindDataBatch 是数据版本，函数经 Context 的 Batch 分批提交。
	KindDataBatch VersionKind = "data_batch"
)

// RollbackSafe 声明一个版本应用之后，只认识更早版本的程序能否对这个库启动。登记版本时必须显式给出
// RollbackSafeYes 或 RollbackSafeNo：只增加结构（新表、新列、新索引）、只回填数据，或者做的是上一版
// 程序每次启动都会做的处理的版本取 RollbackSafeYes；删除或改名表与列、改变列的类型、收紧约束的版本取
// RollbackSafeNo。
type RollbackSafe int

// RollbackSafe 的三个取值。零值 RollbackSafeUnset 表示登记时漏写，构造计划时报错。
const (
	RollbackSafeUnset RollbackSafe = iota
	RollbackSafeYes
	RollbackSafeNo
)

// GoVersion 是调用方登记的一个 Go 迁移。
type GoVersion struct {
	// Track 是这个版本所在的轨道。
	Track Track
	// Number 是版本号，从 1 起。
	Number int
	// Name 是版本名称，只由小写字母、数字与下划线组成，与同一个版本号在各数据库上的名称相同。
	Name string
	// Kind 是版本种类：KindSchemaGo、KindDataTx 或 KindDataBatch。
	Kind VersionKind
	// RollbackSafe 声明这个版本是否向后兼容，必须显式给出。
	RollbackSafe RollbackSafe
	// LegacyOnly 为 true 时这个版本只对存量库执行：在全新库上不执行，直接记为已应用。
	LegacyOnly bool
	// LegacyMarker 是这个数据版本对应的旧标记键名（完整的 data_migration.… 键名）。存量库打基线时，
	// options 表里有这个标记就把它记为已应用；没有对应的旧标记时为空。只有数据版本可以有。
	LegacyMarker string
	// Run 是迁移的函数：只经参数里的 Context 取句柄，不使用全局句柄，不自己开事务，并且可以重复执行。
	Run func(Context) error
}

// Context 是执行器传给 Go 迁移的上下文。迁移里的语句一律经它返回的句柄执行。DB 返回的句柄都绑定在执行器的
// 专用连接上，取不到连接池：句柄上的 SQLDB 与 Connection 返回说明原因的错误，句柄上的 Transaction 的回调里
// 的句柄也一样；这些句柄上的语句在迁移锁丢失时随取消而停止。迁移里不调用 Connection、不取连接池；MySQL 上
// 迁移器的 DropTable 内部另取一条连接，所以 MySQL 上删表用句柄的 Exec("DROP TABLE …")。同一个 Context 与
// DB 返回的句柄只在一个 goroutine 里顺序使用：它们共用执行迁移语句的那条连接，并发使用时两个提交单元的语句
// 会在它上面交错执行。
type Context interface {
	// DB 返回执行语句用的句柄：处在 Batch 的函数里时，它是这个提交单元的句柄；单事务的数据版本里，
	// 它是所在事务的句柄；其余时候它是所在轨道的句柄，语句逐条自动提交。句柄上的 Transaction 在已经
	// 处在一个事务里时使用保存点（SQLite 上它总是外层写事务里的保存点），否则是一个真正的 BEGIN 到
	// COMMIT；Transaction 返回错误即回滚。
	DB() *dbstore.Handle
	// Batch 让 fn 在一个提交单元里执行，返回之后这个单元已经提交，fn 返回错误时回滚。fn 收到的
	// Context 的 DB 是这个单元的句柄。分批提交的数据版本每一批调用一次；在 SQLite 上它是外层写事务
	// 里的一个保存点。
	//
	// Batch 不能嵌套调用，也不能并发调用：Batch 的函数里再调用 Batch，或者在多个 goroutine 里调用，都
	// 返回包装 ErrBatchReentered 的错误，这一次调用不执行 fn。
	//
	// 达梦上的一个事务里最多有 512 个保存点，而句柄上成功的 Transaction 不释放自己的保存点：在达梦上，
	// 同一个事务里经 DB 拿到的句柄上的 Transaction 不能超过 512 次。单事务的数据版本是一个事务，分批提交
	// 的数据版本的每一批各是一个事务。
	Batch(func(Context) error) error
	// MainDB 返回主库的句柄，供日志库轨道的迁移读主库；迁移只经它读取。日志库与主库在同一个库上时
	// （Tracks 含 TrackMain）它与 DB 返回的是同一个句柄：读主库落在执行迁移语句的那条连接上，不另取连接，
	// 读得到主库轨道在这次迁移里建出的表与写入的行。日志库独立部署时它是 Options.MainDB 给出的主库句柄，
	// 语句在主库的连接池上执行；没有给出主库句柄时返回 nil。
	MainDB() *dbstore.Handle
	// Kind 返回执行迁移的这个数据库的种类。
	Kind() dialect.Kind
}

// Statement 是执行器下发的一条脚本语句，经 Options.ObserveStatement 交给调用方。
type Statement struct {
	// Track 是语句所在的版本所在的轨道。
	Track Track
	// Version 是语句所在的版本的版本号。
	Version int
	// Index 是语句所在语句块在脚本里的序号，从 1 起。渲染之后为空、没有下发的语句块不交给调用方，但照常占用序号。
	Index int
	// Text 是下发的语句文本：语句块按守卫求值、去掉注释与首尾空白之后的文本。
	Text string
}

// Version 是程序里的一个版本：合并之后的 SQL 版本或 Go 迁移。
type Version struct {
	// Track 是版本所在的轨道。
	Track Track
	// Number 是版本号，从 1 起。
	Number int
	// Name 是版本名称。
	Name string
	// Kind 是版本种类。
	Kind VersionKind
	// RollbackSafe 声明这个版本应用之后，只认识更早版本的程序能否对这个库启动。
	RollbackSafe bool
	// LegacyOnly 为 true 时这个版本只对存量库执行。
	LegacyOnly bool
	// LegacyMarker 是数据版本对应的旧标记键名，没有时为空。
	LegacyMarker string
	// Checksum 是 SQL 脚本原始内容的 SHA-256（十六进制）；Go 迁移的取值是 ChecksumPlaceholder。
	Checksum string
	// Run 是 Go 迁移的函数，SQL 版本上为 nil。
	Run func(Context) error
	// Script 是 SQL 版本的脚本，Go 迁移上为 nil。
	Script *Script
}

// checksumHex 是十六进制 SHA-256 的形态。
var checksumHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Plan 是一个程序的全部版本：六个数据库种类、两条轨道上合并之后的版本序列，已经过加载时的核对。
type Plan struct {
	versions map[dialect.Kind]map[Track][]Version
}

// NewPlan 读取 scripts 里的全部脚本，完成加载时的核对，再把它们与 goVersions 合并成一个计划。
//
// goVersions 里的每个版本都必须字段齐全：轨道、版本号、名称、种类、显式声明的 rollback_safe 与迁移
// 函数；LegacyMarker 只能出现在数据版本上，并且不同的版本不得对应同一个标记。合并之后按每个数据库
// 种类、每条轨道核对：版本号从 1 起连续，没有重复，每个版本恰有一种实现（SQL 脚本或 Go 迁移），
// 同一个版本号在各个数据库上的名称相同。任何一项不成立都返回错误，错误里写明位置。
func NewPlan(scripts fs.FS, goVersions []GoVersion) (*Plan, error) {
	loaded, err := LoadScripts(scripts)
	if err != nil {
		return nil, err
	}
	registered := make(map[Track]map[int]Version, len(tracks))
	for _, track := range tracks {
		registered[track] = map[int]Version{}
	}
	markers := map[string]string{}
	for _, gv := range goVersions {
		where := fmt.Sprintf("登记 Go 迁移（轨道 %s，版本 %d）", gv.Track, gv.Number)
		if !slices.Contains(tracks, gv.Track) {
			return nil, fmt.Errorf("%s：轨道 %q 不是 main 或 log", where, gv.Track)
		}
		if gv.Number < 1 {
			return nil, fmt.Errorf("%s：版本号从 1 起", where)
		}
		if !versionName.MatchString(gv.Name) {
			return nil, fmt.Errorf("%s（%s）：名称只能由小写字母、数字与下划线组成，并且以字母开头", where, gv.Name)
		}
		if gv.Run == nil {
			return nil, fmt.Errorf("%s（%s）：没有迁移函数", where, gv.Name)
		}
		if gv.Kind == KindSchemaSQL {
			return nil, fmt.Errorf("%s（%s）：结构 SQL 版本由脚本实现，Go 迁移的种类只能是 %s、%s 或 %s", where, gv.Name, KindSchemaGo, KindDataTx, KindDataBatch)
		}
		if !slices.Contains([]VersionKind{KindSchemaGo, KindDataTx, KindDataBatch}, gv.Kind) {
			return nil, fmt.Errorf("%s（%s）：版本种类 %q 无效", where, gv.Name, gv.Kind)
		}
		if gv.RollbackSafe == RollbackSafeUnset {
			return nil, fmt.Errorf("%s（%s）：%w：取 RollbackSafeYes 或 RollbackSafeNo", where, gv.Name, ErrRollbackSafeUnset)
		}
		data := gv.Kind == KindDataTx || gv.Kind == KindDataBatch
		switch {
		case gv.LegacyMarker == "":
		case !data:
			return nil, fmt.Errorf("%s（%s）：只有数据版本可以有旧标记，%s 版本不能声明 LegacyMarker", where, gv.Name, gv.Kind)
		case !strings.HasPrefix(gv.LegacyMarker, LegacyMarkerPrefix) || len(gv.LegacyMarker) == len(LegacyMarkerPrefix):
			return nil, fmt.Errorf("%s（%s）：旧标记 %q 不是完整的 data_migration.* 键名", where, gv.Name, gv.LegacyMarker)
		}
		if owner, dup := markers[gv.LegacyMarker]; dup {
			return nil, fmt.Errorf("%s（%s）：旧标记 %s 已经对应 %s", where, gv.Name, gv.LegacyMarker, owner)
		}
		if gv.LegacyMarker != "" {
			markers[gv.LegacyMarker] = fmt.Sprintf("轨道 %s 的版本 %d（%s）", gv.Track, gv.Number, gv.Name)
		}
		if _, dup := registered[gv.Track][gv.Number]; dup {
			return nil, fmt.Errorf("%s（%s）：版本号重复", where, gv.Name)
		}
		registered[gv.Track][gv.Number] = Version{
			Track: gv.Track, Number: gv.Number, Name: gv.Name, Kind: gv.Kind,
			RollbackSafe: gv.RollbackSafe == RollbackSafeYes, LegacyOnly: gv.LegacyOnly,
			LegacyMarker: gv.LegacyMarker, Checksum: ChecksumPlaceholder, Run: gv.Run,
		}
	}

	plan := &Plan{versions: make(map[dialect.Kind]map[Track][]Version, len(allKinds))}
	for _, kind := range allKinds {
		perTrack := make(map[Track][]Version, len(tracks))
		for _, track := range tracks {
			merged, err := mergeVersions(kind, track, loaded.scripts[kind][track], registered[track])
			if err != nil {
				return nil, err
			}
			perTrack[track] = merged
		}
		plan.versions[kind] = perTrack
	}
	return plan, nil
}

// mergeVersions 把一个数据库种类、一条轨道上的 SQL 脚本与 Go 迁移合并成连续的版本序列。
func mergeVersions(kind dialect.Kind, track Track, sqlScripts []*Script, goByVersion map[int]Version) ([]Version, error) {
	byNumber := make(map[int]Version, len(sqlScripts)+len(goByVersion))
	for _, script := range sqlScripts {
		byNumber[script.Version] = Version{
			Track: track, Number: script.Version, Name: script.Name, Kind: KindSchemaSQL,
			RollbackSafe: script.RollbackSafe, Checksum: script.Checksum, Script: script,
		}
	}
	numbers := make([]int, 0, len(byNumber)+len(goByVersion))
	for number := range byNumber {
		numbers = append(numbers, number)
	}
	for number, version := range goByVersion {
		if _, dup := byNumber[number]; dup {
			return nil, fmt.Errorf("%s 库的轨道 %s 上版本 %d 有两种实现：脚本 %s 与 Go 迁移 %s", kind, track, number, byNumber[number].Name, version.Name)
		}
		numbers = append(numbers, number)
		byNumber[number] = version
	}
	slices.Sort(numbers)
	merged := make([]Version, 0, len(numbers))
	for i, number := range numbers {
		if number != i+1 {
			return nil, fmt.Errorf("%s 库的轨道 %s 的版本号不连续：期望版本 %d，实际是版本 %d", kind, track, i+1, number)
		}
		merged = append(merged, byNumber[number])
	}
	return merged, nil
}

// Versions 返回 kind 这个数据库上 track 这条轨道的全部版本，按版本号从小到大。
func (p *Plan) Versions(kind dialect.Kind, track Track) []Version {
	return p.versions[kind][track]
}

// allVersions 返回 kind 这个数据库上两条轨道的全部版本，主库轨道的在前。
func (p *Plan) allVersions(kind dialect.Kind) []Version {
	return append(slices.Clone(p.versions[kind][TrackMain]), p.versions[kind][TrackLog]...)
}

// Applied 是版本表里的一行。
type Applied struct {
	// Version 是版本号，0 表示基线。
	Version int
	// Name 是版本名称。
	Name string
	// Checksum 是 SQL 脚本的 SHA-256；Go 迁移与基线行的取值是 ChecksumPlaceholder。
	Checksum string
	// RollbackSafe 是版本应用时登记的声明。
	RollbackSafe bool
	// State 是这一行的状态：StateDone 表示这个版本已经执行完或者是基线行，StateRunning 表示它开始执行、还没有执行完
	// （见 migrationRun 的 writeRunning）。系统表还没有 state 列时读出的行都是 StateDone。
	State string
}

// VerifyApplied 核对一个库的版本行与程序里同一条轨道的版本：版本号相同的版本，名称必须相同，SQL 版本
// 的校验和必须与程序里的脚本一致；库里有而程序里没有的版本必须全部声明为 rollback_safe，否则只认识
// 更早版本的程序不得再对这个库启动。版本 0 的基线行不参与比较。状态为 StateRunning 的版本行与其它版本行同样核对：
// 只认识更早版本的程序读到不向后兼容的版本时就拒绝启动，不论这个版本有没有执行完。
func VerifyApplied(versions []Version, applied []Applied) error {
	byNumber := make(map[int]Version, len(versions))
	for _, v := range versions {
		byNumber[v.Number] = v
	}
	for _, row := range applied {
		if row.Version == BaselineVersion {
			continue
		}
		v, known := byNumber[row.Version]
		if !known {
			if !row.RollbackSafe {
				return fmt.Errorf("%w：版本 %d（%s）没有声明为 rollback_safe，只认识更早版本的程序不得对这个库启动", ErrUnknownVersion, row.Version, row.Name)
			}
			continue
		}
		if row.Name != v.Name {
			return fmt.Errorf("%w：版本 %d 在库里是 %s，在程序里是 %s", ErrNameMismatch, row.Version, row.Name, v.Name)
		}
		if row.Checksum != v.Checksum {
			return fmt.Errorf("%w：版本 %d（%s）在库里的校验和是 %s，在程序里是 %s", ErrChecksumMismatch, row.Version, v.Name, row.Checksum, v.Checksum)
		}
	}
	return nil
}

// ErrNoHandle 表示没有给执行器数据库句柄。
var ErrNoHandle = errors.New("dbschema: 没有数据库句柄")
