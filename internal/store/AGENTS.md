# internal/store/AGENTS.md

`internal/store/` 是数据持久层，承载系统 GORM 实体定义、数据持久化访问（CRUD）、底层缓存、数据迁移与存储清理。

## 目录结构与包命名

子包按资源垂直拆分；包名统一使用 `store` 后缀（避免与调用方局部变量 `user`/`token`/`channel`/`log`/`db` 冲突），`db/` 系列以 `db` 前缀命名，`dialect/` 与目录同名，`storetest/` 是只供测试代码导入的测试底座：

| 目录 | 包名 | 核心职责 |
|---|---|---|
| `dialect/` | `dialect` | 数据库方言：`Dialect` 接口与六个实现（每种数据库一个文件），承载六库写法不同的能力——标识符引用、按唯一键写入或更新（`Upsert`）、只插入（`InsertIgnore`）、清表、单条语句的行数与绑定参数上限；`Kind` 标识数据库种类，`Family` 归并方言家族。方言层的六库契约测试也在这里 |
| `db/` | `dbstore` | 数据层句柄：主库与日志库句柄 `DB`/`LOG_DB`（`*Handle`，连接与方言绑定）与打开连接的 `Open`/`ChooseDB`；句柄底层连接池的类型 `ConnPool`（等同 GORM 的连接池接口，要把语句固定在一条连接上执行的包不必导入 GORM 就能实现它）；句柄上的事务与写入原语（`Transaction`、`InsertBatches`、`CreateExact`/`CreateExactWithNulls`、`Upsert`/`InsertIgnore`、`DeleteBatch`/`DeleteInBatches`、`Truncate`）；通用查询助手（`Expr`、`Contains`/`EscapeLike`、`TimeBucket`、`NullsLast`）与 IN 列表长度等上限常量；批量聚合更新器；统一的错误判定（`ErrNotFound`、`RecordExist`、`IsUniqueViolation`、`IsLockWaitTimeout`） |
| `db/schema/` | `dbschema` | 版本化迁移的执行器：按版本号依次执行迁移、记录已应用版本的系统表 `schema_migrations`、迁移锁（五个网络数据库的会话级咨询锁与 SQLite 的写事务）、脚本的加载核对与校验和清单、守卫函数 `hasTable`、`hasColumn`、`hasIndex`、`columnType`；见下文「版本化迁移的执行器」 |
| `db/migrate/` | `dbmigrate` | `InitDB`/`InitLogDB` 迁移编排、AutoMigrate、跨类型预迁移与同类型迁移、日志回填；向 `dbschema` 登记的 Go 迁移——只对存量库执行的对账迁移（两条轨道的版本 2 `reconcile_legacy`，对准冻结的模型结构，它在子包 `frozenmodels`，是阶段 2 发布时 25 个主库模型的结构副本；尚未接入启动路径）与七个数据版本（邮箱归一、令牌 key 补默认前缀、聊天广场数据清理、多模态转文本模式清理、日志的客户端请求头与客户端平台回填、渠道名快照回填，各是一个数据版本，迁移函数只经执行器传入的 `Context` 取句柄并按批提交，登记在 `data_versions.go`），由 `GoVersions` 一并交给执行器；主库模型的结构对账用例与主节点重启时启动迁移所发 DDL 的基线用例 |
| `db/cleanup/` | `dbcleanup` | 启动期清理已下线功能遗留的旧列、旧表与配置行，并把在用配置键的旧写法归到规范键 |
| `storetest/` | `storetest` | 真实数据库测试底座：按 `NOOKMUX_TEST_KIND` 选定数据库、清空目标库并走生产启动路径；数据层依赖边界的守门测试、SQL 语句快照与语句记录助手（`RecordStatements`），以及以 map 行写入数据的 `InsertRows` 与按表记录每条语句影响行数的 `RecordStatementRows` / `RecordCreatedRows` 也在这里，只供测试代码导入 |
| `account/` | `accountstore` | 跨资源包的用户事务编排：在同一个事务里硬删除用户及其全部登录凭据（`HardDeleteUserWithCredentials`）；资源包不得依赖它 |
| `channel/` | `channelstore` | 渠道配置、ability 模型映射、动态倍率配置持久化 |
| `user/` | `userstore` | 用户实体、用户缓存、操作动作日志 |
| `token/` | `tokenstore` | 令牌实体、令牌缓存、时间窗口/周期配额 |
| `log/` | `logstore` | 消费日志、错误日志检索与用量统计聚合 |
| `pricing/` | `pricingstore` | 模型定价缓存与刷新 |
| `option/` | `optionstore` | 系统 Option 键值对、系统 Setup 记录、迁移状态 Marker |
| `perfmetrics/` | `perfmetricsstore` | 模型性能指标聚合桶：内存热桶按（模型 × 分组 × 时间桶）累加，后台定时以六库兼容模式增量落库，查询时合并数据库行与内存热桶 |
| 其他单资源目录 | `<资源>store` | redemption/ticket/topup/checkin/usedata/audit/twofa/passkey/voice/missing_models/prefill_group/stored_media/loginkey/vendor_meta |

`vendormetastore`（`vendor_meta/`）持有 `Model`/`Vendor` 元数据，是跨资源包的公共基础依赖。依赖方向是资源包 → `dbstore` → `dialect`，`dbstore` 与 `dialect` 都不依赖任何资源包；`db/schema`（`dbschema`）只依赖 `dbstore`、`dialect` 与标准库。

## 分层与依赖方向

- **单向无环依赖**：资源包依赖 `dbstore`、`dialect` 与 `gorm.io/gorm/clause`，经 `dbstore.DB`（主库）与 `dbstore.LOG_DB`（日志库）两个句柄访问数据库，方言差异由句柄的方法与方言实现承担。`dialect` 只依赖 GORM 与标准库；`dbstore` 在仓库内只依赖 `dialect`、`internal/infra/db`、`internal/common`、`internal/infra/redis` 与 `internal/infra/runtime`，不依赖任何资源包。资源包里不出现 `*gorm.DB`，事务只经句柄的 `Transaction` 开启。`accountstore` 依赖 user、token、twofa、passkey 四个资源包，资源包不得依赖它。
- **依赖边界由守门测试守住**：`internal/store/storetest/boundary_test.go` 用 `go/parser` 与 `go/ast` 检查全仓的非测试 Go 文件，违规时 `TestBoundaryRepo` 失败，逐处给出文件、行号与规则编号。
  - **Gate A**（全仓非测试文件）：A1 `internal/store` 之外不得导入 GORM、数据库驱动与 `database/sql`（`.golangci.yml` 里的 depguard 是同一规则的第二道防线）；A2 `internal/store` 之外不得引用 `dbstore.DB`、`dbstore.LOG_DB`，不得调用 `dbstore.Open`、`dbstore.NewHandle`，可以引用的 `dbstore` 标识符只有 `PingDB`、`CloseDB`、`InitBatchUpdater`、`FlushBatchUpdates`、`CheckNegativeQuotaBalances`、`ErrDatabase`、`ErrNotFound`、`ErrMissingWhereClause`、`ErrUserEmptyCredentials`、`IsUniqueViolation`、`MainKind`；A3 只有 `_test.go` 文件可以导入控制器的 `testsupport`，只有 `_test.go` 文件与 `testsupport` 自己可以导入 `storetest`；A4 导入 `internal/infra/db` 的非测试文件只有例外清单列出的几处。
  - **Gate B**（资源包与 `accountstore` 的非测试文件）：B1 不得导入 `internal/infra/db`、`dbmigrate`、`accountstore`、`database/sql` 与任何数据库驱动，从 `gorm.io` 只能导入 `gorm.io/gorm` 与 `gorm.io/gorm/clause`；B2 数据库访问只经句柄——在句柄上只调用句柄自己声明的方法与 GORM 的收尾方法（`Create`、`Save`、`Delete`、`Update`、`Updates`、`UpdateColumn`、`UpdateColumns`、`First`、`Take`、`Last`、`Find`、`FirstOrInit`、`FirstOrCreate`、`Scan`、`Pluck`、`Count`），返回的 GORM 连接只用来取 `Error` 与 `RowsAffected`，不读取句柄内嵌的 `.DB`，不读取句柄的 `Dialect` 字段，不调用 `SQLDB` 取连接池，不出现 `*gorm.DB`，从 GORM 根包只用 `gorm.DeletedAt`；B3 SQL 文本只写六库通用的部分（写法见「数据库多库兼容性规范」）；B4 同一条调用链上出现 `Limit` 或 `Offset` 之后，不得以 `Delete` 或 `Update` 类方法结尾。
  - **样例与例外**：每条规则在 `internal/store/storetest/testdata/boundary/` 下各有一组 `valid/`（合规写法）与 `violation/`（违规写法）样例，按规则编号分目录存放；违规样例在违规行的行尾用 `// want <规则编号>` 标出应报出的规则，守门测试先核对样例（违规样例报出的违规与标记逐行一致，合规样例不得带标记），再扫描全仓。例外与豁免只登记在 `boundary_test.go` 的例外清单 `gateExceptions` 里并注明理由：A1、A2、A3 与 Gate B 的例外只涉及 `internal/infra/db`、控制器的 `testsupport`、`internal/infra/redis/redis.go` 与 `internal/store/stored_media/large_blob.go`，A4 的例外就是 A4 允许导入 `internal/infra/db` 的那几处。例外清单之外的违规登记在 `internal/store/storetest/boundary_allow.txt`（每行「文件路径 规则编号」，首行 `# max: N` 记当前条数），登记过期、条数与首行不一致都让测试失败；仓库里没有例外清单之外的违规，这个文件不存在。
- **迁移集中调度**：`InitDB`/`InitLogDB` 与自动迁移集中在 `dbmigrate` 编排，由启动装配层统一调用。启动期的迁移、回填与清理任一步出错都返回错误，由启动装配层终止启动；不得只记日志后带着未完成的状态继续启动。一次性迁移标记的读取或写入失败同样返回错误：读取失败不代表这项迁移没有做过，写入失败不代表它已经记下。
- **批量更新机制**：批量聚合机制（stores/locks/定时 flush）统一收口在 `dbstore`，各资源包在 `init()` 中通过 `dbstore.RegisterBatchFlushers` 注册落盘函数（注册与实体同包，保证 flusher 存在；nil 时显式报错，严禁静默丢弃）。
- **解耦动作日志**：用户管理操作日志（`RecordLog`/`RecordLogWithAdminInfo`）收口在 `userstore`，`logstore` 专注承载请求消费与错误日志查询，消除双向循环依赖。

## 版本化迁移的执行器（db/schema）

`db/schema`（包名 `dbschema`）是版本化迁移的执行器：按版本号依次执行迁移、用系统表 `schema_migrations` 记录已应用的版本、在迁移期间持有迁移锁、加载并核对脚本、提供脚本里的守卫函数。它只依赖 `dbstore`、`dialect` 与标准库，不导入任何资源包，也不导入 `dbmigrate`；Go 迁移由 `dbmigrate` 实现并向它登记。

- **对外接口**：`NewPlan(scripts fs.FS, goVersions []GoVersion)` 读取脚本、完成加载核对并登记 Go 迁移，得到计划；`Run(ctx, plan, target, Options)` 对一个库执行一次迁移。迁移分 `TrackMain` 与 `TrackLog` 两条轨道，两条轨道的版本行记在同一张系统表里，用 `track` 列区分。登记 Go 迁移（`GoVersion`）时轨道、版本号、名称、种类、`RollbackSafe` 与 `Run` 都是必填：种类取 `KindSchemaGo`、`KindDataTx` 或 `KindDataBatch`，`RollbackSafe` 取 `RollbackSafeYes` 或 `RollbackSafeNo`（零值在构造计划时报错）；只对存量库执行的版本设 `LegacyOnly`，带旧标记的数据版本写 `LegacyMarker`。`Run` 收到的 `Context` 提供 `DB()`、`Batch(fn)`、`MainDB()` 与 `Kind()`：迁移里的语句一律经这个上下文取句柄，不使用全局句柄，不自己开事务，并且可以重复执行。`DB()` 返回的句柄都绑定在执行器的专用连接上，取不到连接池（句柄上的 `SQLDB` 与 `Connection` 返回说明原因的错误，句柄上的 `Transaction` 的回调里的句柄也一样）：迁移里不调用 `Connection`、不取连接池，MySQL 上不用迁移器的 `DropTable`（它在内部另取一条连接），删表用句柄的 `Exec("DROP TABLE …")`。`MainDB()` 供日志库轨道的迁移读主库，迁移只经它读取：日志库与主库在同一个库上时（`Options.Tracks` 含 `TrackMain`）它与 `DB()` 是同一个句柄，读主库不另取连接，读得到主库轨道在这次迁移里建出的表与写入的行；日志库独立部署时它是 `Options.MainDB` 给出的主库句柄，语句在主库的连接池上执行。同一个 `Context` 与它返回的句柄只在一个 goroutine 里顺序使用；`Batch` 不能嵌套调用，也不能并发调用，否则返回包装 `ErrBatchReentered` 的错误。达梦上的一个事务里最多有 512 个保存点，句柄上成功的 `Transaction` 不释放自己的保存点，所以在达梦的单事务数据版本里，句柄上的 `Transaction` 不能超过 512 次；调用次数更多的处理写成分批提交的数据版本。
- **求缺少的版本与观察下发语句的两个入口**：`MissingVersions(versions, applied)` 求出一条轨道上程序里有、版本表里没有行的版本，按版本号从小到大，没有缺少的版本时返回 nil。执行器用它求出这一次要执行的版本；不执行迁移、只核对版本的调用方（从节点）用 `ReadApplied` 读出各条轨道的版本行，用 `VerifyApplied` 核对名称、校验和与库里多出的版本，再用同一个 `MissingVersions` 求出「程序里有而库里没有的版本」。判断依据是版本的集合而不是最大的版本号：存量库打基线之后，编号较大的数据版本可能已经记为已应用，而编号更小的对账迁移还没有执行。`Options.ObserveStatement` 是一个接收 `Statement` 的函数，执行器在下发每条脚本语句之前调用它一次，`Statement` 带轨道、版本号、语句块在脚本里的序号（从 1 起）与语句文本（守卫求值之后、去掉注释与首尾空白）；没有设置时执行器不调用任何回调。只有脚本里的语句经过它：守卫查询、建系统表的语句、写入版本行的语句与 Go 迁移自己发出的语句都不经过它；处在守卫之内而没有下发的语句块也不经过它，但照常占用序号。测试用它记录一次执行发出的全部脚本语句，核对同一版本的第二次启动不发出 DDL。
- **执行规则**：一个轨道还没有版本行时，按 `Options.AppTables` 判定全新库还是存量库：清单里的表一张都不存在就是全新库，从版本 1 起执行；否则是存量库，只写版本表（版本 0 的基线行、版本 1 的行与旧标记对应的数据版本的行），再执行其余尚未应用的版本。库里多出程序不认识的版本时，只有它们全部声明为 rollback_safe 才继续。校验和、名称或版本号对不上都是错误，执行器不做任何自动修复。结构 SQL 版本在 PostgreSQL、openGauss、金仓与 SQLite 上在一个事务里执行，在 MySQL 与达梦上逐条执行，因此这两个库上的每条语句都必须可以重复执行。
- **迁移锁**：五个网络数据库用会话级咨询锁（PostgreSQL 系是 `pg_advisory_lock`，MySQL 是带当前库名的 `GET_LOCK`，达梦是按当前模式名推导键的 `DBMS_LOCK.REQUEST`），SQLite 用显式的 `BEGIN IMMEDIATE`。`Options.LockWait` 是等迁移锁的上限，`Options.StatementWait` 是迁移语句等元数据锁的上限（MySQL 上数据语句等行锁另取 10 分钟的上限）；等锁到期的错误分别包装 `ErrLockHeld` 与 `ErrStatementBlocked`，迁移期间锁丢失的错误包装 `ErrLockLost`。执行版本时语句因调用方取消 `ctx` 或者调用方给定的期限已到而失败，错误包装 `ctx` 的错误（`context.Canceled` 或 `context.DeadlineExceeded`），写明这次迁移被调用方取消或者调用方给定的期限已到，不归入 `ErrStatementBlocked`：openGauss 上被取消的语句与等锁到期的语句是同一个错误码（SQLSTATE 57014），执行器先看自己的上下文，上下文已经结束时按调用方取消归类，没有结束时才把等锁到期的错误码当作语句被挡住；迁移锁丢失时取消上下文的是执行器自己，这一种仍然包装 `ErrLockLost`。`ErrStatementBlocked` 的错误里带出版本号与语句，并尽量带出挡住迁移语句的会话：PostgreSQL 系上查 `pg_locks` 与 `pg_stat_activity` 总能查到；MySQL 上查 `performance_schema` 的锁视图（等元数据锁与等行锁的会话），账号拥有它的 SELECT 权限时才查得到，查不到时只给版本号与语句（账号只有 PROCESS 权限时，MySQL 8.0 及以前还能查出等行锁的会话）。迁移需要两条连接，一条持有迁移锁、另一条执行迁移语句：目标库的连接池最多只允许一条连接时，执行器在取锁之前报错。迁移期间持锁连接每 30 秒保活一次，持锁连接的空闲超时设为保活间隔的 3 倍；释放迁移锁与复原连接设置的语句最多执行 30 秒，持锁连接失联时不会一直等待。执行器在执行迁移语句的连接上开始的事务（结构 SQL 版本的事务、单事务的数据版本的事务、`Batch` 与句柄上的 `Transaction`）都不带执行器的上下文：迁移锁丢失时执行器取消上下文，事务里正在执行的语句随取消停止，事务由执行器在语句返回之后回滚，然后才在连接上复原设置。
- **脚本格式**：脚本放在 `<数据库种类>/<轨道>/<四位版本号>_<名称>.sql`，数据库种类目录取 `sqlite`、`mysql`、`postgres`、`opengauss`、`kingbase`、`dameng`，轨道目录取 `main` 与 `log`；种类目录里没有的脚本取 `postgres` 目录里的那一份（PostgreSQL、openGauss、金仓共用）。文件一律 LF 换行。文件开头用 `-- @rollback_safe true` 或 `-- @rollback_safe false` 声明这个版本应用之后只认识更早版本的程序能否对这个库启动，只能声明一次。每条语句以顶格、单独一行的 `-- @statement` 开始，到下一条标记或文件末尾结束；一条语句整体执行，不带末尾分号。文件头与语句块里的行注释按同一个规则核对，都在裁剪空白之前的文本上判断：`--` 的后面必须跟空白（空格、制表符都算）或是行尾，`--` 直接接文字是错误（它是 MySQL 的语法错误）。文件头里的行注释在加载时核对；语句块里的行注释在版本 2 起的加载核对里核对，所有版本在渲染时也核对，发现就不下发。每个语句块是一个 Go 的 text/template，只允许 `if`、`else`、`end` 与四个守卫函数 `hasTable`、`hasColumn`、`hasIndex`、`columnType`，守卫在每条语句执行之前求值，同一个脚本里前面的语句对后面的守卫可见：

  ```
  -- @rollback_safe true

  -- 给表 tokens 加列：MySQL 没有 ADD COLUMN IF NOT EXISTS 写法，用守卫判断。
  -- @statement
  {{- if not (hasColumn "tokens" "expired_reason")}}
  ALTER TABLE tokens ADD COLUMN expired_reason varchar(255)
  {{- end }}
  ```

  金仓的脚本依赖会话参数 `ora_input_emptystr_isnull=off`（`dbstore` 打开连接时设置），手工在金仓上执行脚本前先执行 `SET ora_input_emptystr_isnull = off`。

- **加载核对**（`NewPlan` 构造计划时进行，任何一项不成立都是错误，错误里写明脚本与位置）：
  - 路径与文件名、回车字符、UTF-8 编码与 `rollback_safe` 声明；同一个版本号在各个数据库上的名称相同；SQL 与 Go 合并之后，每个数据库、每条轨道上的版本号从 1 起连续、没有重复，每个版本恰有一种实现。
  - 模板写法的白名单（对全部版本生效）：按语法树核对，语句块里只出现 `if`、`else`、`end` 与四个守卫函数，条件可以带 `not`、外面可以带括号，实参都是字符串字面量，`columnType` 只出现在与字符串字面量的 `eq`、`ne` 比较里，语句正文里不出现模板写法。
  - 版本 2 起的每个语句块必须可以重复执行：语句带有 `IF NOT EXISTS` 或 `IF EXISTS`，或者整条语句处在守卫之内；守卫之内有语句时，守卫之外不得再出现语句。一个语句块渲染之后只能有一条语句，因为一次执行只放一条语句：两条语句分写在两个语句块里，或者分别放进同一个 `if` 的两个分支。加载核对只认识建表、删表、加列、删列、改列类型、建索引、删索引这几种语句，首词只能是 CREATE、ALTER、DROP，一条语句只带一个子句；建索引语句可以在表名后面用 `USING <访问方法>` 指定访问方法（PostgreSQL 系的 gin、gist、brin 等）。语句的对象之后可以跟属于这条语句的内容（建表与建索引的表选项和存储参数、`ON COMMIT` 子句、`DROP TABLE` 的 `CASCADE` 与 `RESTRICT`、部分索引的 `WHERE`、列的类型与默认值），但括号外不得再出现以 `CREATE`、`ALTER` 或 `DROP` 开始的内容。处在守卫之内的语句，守卫必须判断它操作的对象，方向与语句一致：加列、建索引、建表用否定形式，删列、删索引、删表用肯定形式，改列类型用 `columnType` 比较；守卫里的表名必须与语句里的表名相同。`mysql` 目录里的 ALTER、CREATE INDEX、DROP INDEX 语句必须处在守卫之内，`dameng` 目录里不写 `ALTER TABLE … DROP INDEX`。版本 1 不参加这项核对。
- **校验和清单**：`internal/store/db/schema/sql/checksums.txt` 登记脚本目录里全部脚本的 SHA-256（每行与 `sha256sum` 的输出格式相同），只增不改；`TestOfficialScriptsMatchManifest` 比对脚本与清单。脚本入库之后被改写时，实例启动也会因校验和不一致而拒绝启动。
- **怎样新增脚本**：在相应的数据库种类目录（或 `postgres` 目录）的轨道目录下新增一个版本号连续的脚本，写好 `rollback_safe` 声明，再在校验和清单末尾追加它的一行（`cd internal/store/db/schema/sql && sha256sum <脚本路径> >> checksums.txt`）。结构变更一律新增版本。只供测试的示例脚本在 `internal/store/db/schema/testdata/scripts/`。

## 数据库多库兼容性规范

系统必须同时严谨支持 SQLite、MySQL >= 5.7.8、PostgreSQL >= 9.6、openGauss 7.0（PG 兼容内核）、达梦 DM8（Oracle 系）与金仓 KingbaseES（Oracle 兼容模式，PG 兼容内核）：

- 查询、更新与迁移优先使用 GORM 链式 API：资源包在句柄（`*dbstore.Handle`）上调用，链式方法返回的仍是带同一方言的句柄；每库不同的能力只经句柄的方法与方言实现（`internal/store/dialect`，每种数据库一个文件）。
- 原始 SQL 必须严格参数化，禁止通过字符串拼接外部输入。
- 保留字列名（`group`、`key`、`model`）不写进 SQL 文本，经 `clause.Column` 交给句柄所连数据库的方言引用，不手写反引号或双引号：条件写 `clause.Eq{Column: clause.Column{Name: "group"}, Value: v}` 或 `clause.IN{Column: clause.Column{Name: "key"}, Values: values}`；字符串表达式里的列用占位符绑定，如 `dbstore.Expr("? = ?", clause.Column{Name: "group"}, v)`；排序用 `clause.OrderByColumn{Column: clause.Column{Name: "group"}, Desc: true}`；分组把 `clause.Column` 作为 `Group` 的参数。`clause.Column` 的字面量写字段名，不设 `Raw`，原始列只来自句柄 `TimeBucket` 的结果。
- SQL 文本只写六库通用的部分：空值合并用 `COALESCE`（不用 `IFNULL`、`NVL`、`NVL2`）；字符串拼接用 `CONCAT`，不用 `||`，MySQL 遇到 NULL 参数时 `CONCAT` 整体返回 NULL，参数先 `COALESCE`；去重后排序用「`GROUP BY` 列 + `ORDER BY` 表达式」，不用 `SELECT DISTINCT` 加表达式排序（PostgreSQL 报 42P10）；`HAVING` 里重复聚合表达式，不引用 `SELECT` 的别名（PostgreSQL、达梦报列不存在），`ORDER BY` 可以引用别名；布尔列用参数或 `true`/`false` 比较，不写 `1`/`0`；空串与 NULL 是两个值，判空串写 `= ''`，判 NULL 写 `IS NULL`。文本里不出现引用符与分号，一段文本只写一条语句。
- 模糊匹配按字面进行：「包含」直接用 `dbstore.Contains(column, keyword)`；其它匹配形状（两侧、前缀、精确）把关键字经 `dbstore.EscapeLike` 转义后拼上通配符，语句带 `ESCAPE '!'`，LIKE 与 ESCAPE 成对出现。令牌与充值单的搜索保留 `tokenstore.SanitizeLikePattern`：它转义 `!` 与 `_`、校验 `%` 的个数，`%` 仍是用户可以使用的通配符。
- 时间分桶用句柄的 `TimeBucket`：`bucket := h.TimeBucket(clause.Column{Name: "created_at"}, seconds, dayOffsetSeconds)` 返回已按本句柄方言引用好列名的原始列表达式，可直接用于 `Select`、`Group`、`Order`，分桶值扫进结构体的 `int64` 字段；`dayOffsetSeconds` 是时区偏移的秒数，只在 `seconds` 能被 86400 整除时生效。日志库上的聚合用 `dbstore.LOG_DB.TimeBucket`。分桶不用 `FLOOR`：它的结果在 PostgreSQL、openGauss、金仓上是数值类型，扫进 `int64` 字段会报错。
- 空值排最后用句柄的 `NullsLast`：`h.NullsLast(clause.Column{Name: "last_used_at"}, true)` 追加「列 IS NULL 升序、列降序」两个排序项；不写 `NULLS LAST` / `NULLS FIRST`，MySQL 不支持。
- 按主键读取与删除时，主键条件用 `clause.Eq` 写出：`Where(clause.Eq{Column: clause.PrimaryColumn, Value: id})`；更新语句的主键条件写成 `Where("id = ?", id)`（见下文「错误与写入约定」）。按主键集合读取或删除时主键列写进 `IN` 列表（`Where("id IN ?", ids)`，`id` 在六个库上都不是保留字），长列表的分块见下文。
- `IN` 列表可能很长时按 `dbstore.MaxInListItems` 分块（`lo.Chunk(values, dbstore.MaxInListItems)`），每块一条语句；带 `ORDER BY`、`LIMIT` 的分页读取保持单条语句，列表长度由入口限制。
- 插入用 `Create`；行数多的批量插入用句柄的 `InsertBatches`（`h.InsertBatches(&rows)`，实参是模型切片的指针）：批的大小取单条语句的行数上限（`dbstore.MaxInsertRows` 与方言上限里较小的，达梦每批最多 100 行）与绑定参数上限（`dbstore.MaxBindParams` 与方言上限里较小的，金仓为 3000 个）折算出的最小值，多批在同一个事务里，语义与 `Create` 相同。
- 按唯一键写入或更新用句柄的 `Upsert`：`h.Upsert(&rows, dialect.UpsertSpec{Key: []string{"name"}, Overwrite: []string{"status"}})`，`Key` 没有既有行时插入整行，已有既有行时只把 `Overwrite` 里的列换成本次写入值，不做累加（累加用普通的 `UPDATE`）。只插入、跳过唯一键上已有取值的行用句柄的 `InsertIgnore`：`h.InsertIgnore(&rows, []string{"slot"})`。两者的 `Key` 都必须是模型的全部主键列或某个完整唯一键（非空列上的唯一索引或 `unique` 标签）的全部列；实参是模型或模型切片的指针，取值在副本上进行，调用方的内容不被修改，主键不回填，创建与保存的钩子不触发，带 `default` 标签的零值字段落默认值。资源包不使用 `clause.OnConflict`。
- 需要按数据库种类分支时，依据是句柄的方言：判断单个数据库用 `h.Kind() == dialect.Dameng`，判断方言家族用 `h.Dialect.Family() == dialect.FamilyPostgreSQL`（方言家族共四个：PostgreSQL、openGauss 与金仓同属 PostgreSQL 家族，MySQL、SQLite、达梦各成一家）。资源包不读取句柄的 `Dialect` 字段，每库不同的写法交给句柄的方法与方言实现，不在资源包里按数据库种类分支；这样的分支只出现在 `dbstore` 与 `dbmigrate`。
- 布尔值、JSON 存取、类型转换与 ALTER 行为必须兼容各库方言差异。
- JSON 列持久化按数据形态二选一并显式声明：自由形态 JSON 文本（配置、运行时拼装键值等）统一 `gorm:"type:text"`；结构化 JSON 对象（Go 结构体或自定义类型整体序列化，如 `channels.channel_info`、`prefill_groups.items`）用 `gorm:"type:json"`——`JSON` 类型六库可用（MySQL / PostgreSQL / openGauss 原生支持，DM8 支持 JSON 列，金仓底层按 jsonb 处理，SQLite 宽松类型直接接收）。严禁 `JSONB` 等 PG 专有变体及其他缺乏跨库等价物的类型。
- 可超长大文本列（JSON 配置、多 Key 拼接、模型列表、日志正文等）必须显式声明
  `gorm:"type:text"`，不得省略类型标签依赖各库方言默认值：PG 系默认建 TEXT，
  DM8 却建 VARCHAR(8188 CHAR)（8188 字符上限），超长写入即失败。
- SQLite 原生不支持 `ALTER COLUMN`，表结构演进必须采用追加新列或兼容转换模式。GORM 的 `DropColumn` 在 SQLite 上会重建表并丢掉该表全部索引，删除旧列必须排在 `AutoMigrate` 之前，由随后的 `AutoMigrate` 把索引建齐（启动迁移 `dbmigrate.migrateDB`、对账迁移 `reconcileLegacyMain` 与预迁移目标库建图都按这个顺序）。
- 探测列的实际类型时，类型名带 `json` 即按 JSON 列处理：PostgreSQL 系的 `information_schema.columns` 对 jsonb 报 `data_type=jsonb`，金仓把 `json` 列也存成 jsonb；旧版 PostgreSQL 把 jsonb 报成 `USER-DEFINED`，再用 `pg_catalog.format_type` 查出实际类型名判断（见 `dbmigrate.alterChannelColumnToTextIfJSON`）。
- openGauss 连接必须走官方 connector（`gitcode.com/opengauss/openGauss-connector-go-pq`，私有 sha256 认证与 pgx/libpq 不兼容），DSN 以 `opengauss://` 前缀识别，目标库需以 `DBCOMPATIBILITY='PG'` 创建；其序列 `pg_class.relkind` 为 `'z'`（PostgreSQL 为 `'S'`），整数除法返回 double precision 不截断，时间分桶因此统一经句柄的 `TimeBucket` 以整数取模写出（写法见上文「时间分桶」）。openGauss 连接无法使用 postgres 方言的简单协议优化，点查吞吐对语句缓存更敏感，生产部署建议开启 `SQL_PREPARE_STMT=true`（实测默认关闭时点查约慢 2.7 倍）并同步调大 `SQL_MAX_LIFETIME`（默认 60 秒的连接轮换会周期性清空语句缓存，openGauss 重连还携带私有握手）。
- 达梦 DM8 连接使用 `github.com/godoes/gorm-dameng` 方言（内置达梦官方 Go 驱动；按唯一键写入或更新、只插入由句柄经方言以 `MERGE INTO` 语句执行），DSN 以 `dm://` 前缀识别（驱动不做 percent-decode，口令按字面值写入且不得含 '?'，':'、'@' 可用）。目标实例必须以 CASE_SENSITIVE=N 初始化且运行于 COMPATIBLE_MODE=0（DM 原生模式，dm.ini 服务器参数；适配与实机验证均基于原生模式，兼容模式改变内核语义属未验证路径；两项均在连接时校验，不满足即拒绝启动），业务账号需 SELECT ANY DICTIONARY 权限（Migrator 依赖 SYS 系统视图探测表结构）。字符串列按 VARCHAR(n CHAR) 字符长度建列；IDENTITY 自增列显式插值后计数器自动跟随，迁移后无需重置；整数除法向零截断（原生模式实测 7/2=3）；默认连接池上限 1000 需结合实例 dm.ini 的 MAX_SESSIONS 评估，未显式设置 SQL_MAX_OPEN_CONNS 时启动会对照实例会话上限输出告警，高并发场景建议显式调低，避免高峰耗尽会话。
- 金仓 KingbaseES（Oracle 兼容模式）连接使用 `github.com/godoes/gorm-kingbase` 方言（内置金仓官方 Gokb 驱动，DSN 以 `kingbase://` 前缀识别，userinfo 按标准 URL 规则 percent-decode）。金仓为 PG 兼容内核：标识符折叠为小写、双引号引用、pg_catalog/information_schema 齐备，方言归入 PostgreSQL 家族（`dialect.FamilyPostgreSQL`），与 PostgreSQL、openGauss 共用标识符引用与 `ON CONFLICT` 的写法。Oracle 模式默认把输入空字符串当 NULL（GUC `ora_input_emptystr_isnull`），连接层把该 GUC 统一归一为 off 对齐其余五库空串语义（`EnsureKingbaseOraEmptyStrIsNotNull`；GUC 名与 Gokb 的同名参数解析均大小写不敏感、后值覆盖，DSN 显式携带 =on 类取值或多个大小写变体时连接期直接拒绝或收敛为单值）；实例开启 `enable_ci`（实例级 initdb 选项，字符串比较大小写不敏感）时连接校验直接拒绝启动，避免密钥等值比较跨大小写误匹配；整数除法不截断，时间分桶同样经句柄的 `TimeBucket` 写出。金仓默认 `max_connections=100`（低于其余五库常见默认），主库与日志库两套连接池默认各 `SQL_MAX_OPEN_CONNS=1000`，未显式设置时启动会对照实例会话上限输出告警，高并发部署必须按实例会话上限调低，避免高峰 FATAL 53300 耗尽会话；Gokb（lib/pq 系）默认路径每条带参 SQL 需两次往返（匿名 Parse+Describe 与 Bind+Execute）且无语句缓存，点查吞吐对语句缓存敏感，生产部署建议开启 `SQL_PREPARE_STMT=true` 并同步调大 `SQL_MAX_LIFETIME`（默认 60 秒的连接轮换会周期性清空语句缓存）；未开启 SSL 的实例 DSN 须显式 `sslmode=disable`（Gokb 默认 require 且无明文回退）。

## 错误与写入约定

- 查不到记录时存储层返回 `dbstore.ErrNotFound`（等同 `gorm.ErrRecordNotFound`，`passkeystore.ErrPasskeyNotFound` 是同一个值）；查询出错时原样返回数据库错误并保留原因链。调用方只有 `errors.Is(err, dbstore.ErrNotFound)` 才走「不存在 / 未绑定」分支，其余错误按数据库错误处理：把数据库错误当成「没有记录」会跳过安全验证或误建记录。把查询错误归并为「是否存在」用 `dbstore.RecordExist`。
- 写入撞唯一约束（含主键）用 `dbstore.IsUniqueViolation` 判定：六库驱动返回的错误类型各不相同，不按错误文本匹配，其它数据库错误不得当作唯一键冲突。
- 按条件删除多行用句柄的 `DeleteInBatches` / `DeleteBatch`：先在句柄上拼好查询（`Model`、`Where`，可用 `Order` 决定取哪些行），再调用 `DeleteInBatches(batchSize)` 删除查询命中的全部行，或 `DeleteBatch(batchSize)` 只删一批；每条语句先按条件取一批主键，再按主键删除，至多动一批。查询不带条件时返回 `dbstore.ErrMissingWhereClause`，按时间区间删除的入口（日志、用量数据、已存媒体、审计日志）在起止时间都为 0、没有删除范围时同样返回它。句柄带事务时各批都在该事务里执行，否则每批各自提交，中途出错时返回已删除的行数与错误；模型必须带单列主键。不用 `Limit(n).Delete()` 限制单条语句的规模，SQLite、PostgreSQL、openGauss、金仓会丢弃 `LIMIT`。
- 需要按调用方给定的值插入时用句柄的 `CreateExact` / `CreateExactWithNulls`：GORM 的 `Create` 会改写带 `default` 标签的零值字段与 `CreatedAt` / `UpdatedAt`。
- 事务只经句柄的 `Transaction` 开启：`dbstore.DB.WithContext(ctx).Transaction(func(tx *dbstore.Handle) error { … })`，回调拿到带同一方言的事务句柄，返回错误或 panic 即回滚，嵌套调用使用保存点。事务里的读写一律走事务句柄。句柄上的语句错误会留在句柄上，同一个事务句柄上之后的语句不再执行，所以事务里的语句一出错就返回错误、结束事务，不记日志后继续。
- `dbstore.ErrUpsertIncomplete` 与 `dbstore.ErrInsertIgnoreIncomplete` 表示这一批按键写入没有写全（达梦上重做 3 次后仍不足；只插入时撞到 `Key` 以外的唯一键的行在 MySQL 与 openGauss 上被跳过，同样报出来），与死锁一样按冲突处理：结束当前事务，由上层决定是否重试整个事务。
- 更新已有行用带主键条件的按列更新（`Model(...).Where("id = ?", id).Updates(...)`），不整行 `Save`：`Save` 在 UPDATE 影响 0 行时会回退成 INSERT，可能复活已软删除的行，还会把主键与零值时间写进 SET（达梦拒绝修改自增列，MySQL 拒绝零值时间）。主键只作 WHERE 条件、不进 SET，创建时间与软删除标记不属于更新写入的列。整条记录写回时用 `Select` 列出要写回的全部数据列，零值也要写回的列必须选进去；只改几列时用 map 或 `Update` 写明这几列。记录可能还不存在时用句柄的 `Upsert` 按键写入（见上文「按唯一键写入或更新」）。

## 缓存与数据一致性

- 全局内存缓存（`OptionMap`、渠道缓存、动态倍率缓存）必须严格保障读写锁安全与节点间同步机制。
- 用户资料与登录凭证的变更：需要多步写入的变更由仓储函数在同一个事务里完成（`(*User).Insert`、`(*User).InsertWithOAuthBinding`、`(*User).UpdateSelf`、`(*User).Edit`、`SoftDeleteUserByIdAndBumpAuthVersion`、`accountstore.HardDeleteUserWithCredentials`）；名字带 `Tx` 后缀的函数（`UpdateTx`、`EditTx`、`InsertWithTx`、`GrantRegistrationRewardsTx`、`IncreaseUserQuotaTx`、`DecreaseUserQuotaTx`、`BumpAuthVersionTx`）只写库，由仓储函数调用：需要多步写入时传入事务句柄，单条语句的包装函数直接传入主库句柄；控制器与领域层拿不到句柄、不开启事务。事务提交后先写操作日志与审计日志，再由控制器层失效该用户的缓存（涉及令牌缓存的变更连同令牌缓存一起失效，如用户控制器的 `invalidateSecuritySensitiveUserCaches`）。
- 建号与注册赠送：用户行（余额取新用户注册赠送）、邀请码赠送与邀请奖励在同一个事务里写入，任一步失败整体回滚、不留下账号，赠送日志在事务提交之后写入（`RegistrationRewards.RecordLogs`）。密码注册经 `(*User).Insert` 完成；第三方登录建号经 `(*User).InsertWithOAuthBinding` 在同一个事务里写入用户行、第三方账号绑定与注册赠送。
- 工单：回复与改状态由仓储函数开启事务（`ticketstore.ReplyTicket`、`ticketstore.ChangeTicketStatus`），加锁读出工单后调用调用方给出的回调做写入前的判定，回调通过后才写入条目与工单；新建工单与首条条目由 `ticketstore.CreateTicket` 在同一个事务里写入。
- 渠道行与能力行在同一事务里写入（新建、编辑、按标签批量编辑、批量设置标签、切换状态、删除渠道），事务由仓储函数开启，提交之后才同步内存渠道缓存。
- 定价缓存与动态倍率缓存的加载函数（`pricingstore.RefreshPricing`、`channelstore.InitDynamicRatioCache`）返回 error，加载失败时保留原有缓存。启动时加载失败由启动装配层终止启动；此后的到期或缓存为空时的重新加载、定时同步与改动后的刷新失败由调用处记系统错误日志。
- 数据迁移与清理脚本必须具备严格幂等性，确保可安全重复运行；出错即返回错误，由调用方终止启动。

## 验证

- `go test ./internal/store/...`：未设置 `NOOKMUX_TEST_KIND` 时不触达任何数据库，覆盖句柄与方言、主库模型的结构对账（见下一条）与依赖边界的守门测试。
- 主库模型的结构对账用例：`internal/store/db/migrate/schema_reconcile_test.go`（不连数据库）核对主库 AutoMigrate 清单 `mainDBModels` 与跨库拷贝步骤逐项对应，`type:text` 与 `type:json` 列的清单只增不减，不带长度声明的 string 列清单与 `type` 标签取值清单都与模型现状一致；新增模型或改动列声明时，按失败信息里给出的表名、字段与处理办法更新。`internal/store/db/migrate/schema_reconcile_live_test.go` 的 `TestLiveInitDBColumnsMatchModels` 在真实库上核对：走生产启动路径之后，主库每个模型的每个字段在库里对应一列，报出的每一列类型名非空。
- 依赖边界的守门测试：`internal/store/storetest/boundary_test.go`（`TestBoundaryRepo`），规则与例外清单见「分层与依赖方向」；它只读取仓库源码，随 `go test ./internal/store/storetest/` 运行。
- 涉及 SQL 或模型迁移变动时，必须验证 SQLite 路径；有条件时运行 MySQL/PostgreSQL/openGauss/DM/KingbaseES 验证。
- 依赖真实数据库的测试以 `TestLive` 开头、放在 `*_live_test.go`，开头调用 `storetest.Boot(t)`（需要主节点身份时再调用 `storetest.RunAsMaster(t)`），随后走生产启动路径（`dbmigrate.InitDB` / `dbmigrate.InitLogDB`）并断言。真实库用例分布在 `./internal/...` 下依赖数据库的各个包（存储层的资源包、`dbstore`、方言层、迁移、控制器、中间件、领域服务与启动装配），控制器的真实库用例经 `testsupport.BootLive` 走同一条路径。进程未设置 `NOOKMUX_TEST_KIND` 时这些测试直接跳过，`go test ./...` 不触达任何数据库。
- 版本化迁移执行器的用例在 `internal/store/db/schema`：不连库的用例覆盖脚本切分与渲染、加载核对、计划合并（含 `MissingVersions`）、校验和清单、迁移锁取锁与释放语句返回值的处理、保活语句出错时 `onLost` 只被调用一次（`TestLockKeepAliveFailureCallsLostOnce`）、查挡住迁移语句的会话、提交单元的事务不带执行器的上下文开始（`TestTransactionsStartWithoutExecutorContext`）、事务已经不在连接上之后结束提交单元的处理（`TestFinishUnitAfterTransactionEnded`）、提交单元之外的句柄上的 `Transaction`（`TestWorkPoolTransactionKeepsCallbackOnConnection`）、收尾时复原执行迁移语句的连接上的设置（`TestReleaseWorkConn`）、执行一个版本时的出错归类（`TestStatementFailureClassifiesErrors`）、语句观测入口交给调用方的语句（`TestObserveStatements`），以及执行器在临时 SQLite 库上的执行，其中包括 Go 迁移的上下文（`TestGoMigrationContext`）与同库、独立日志库两种部署下 `MainDB()` 给出的句柄（`TestGoMigrationMainDB`）；真实库用例（`schema_live_test.go`）覆盖迁移锁（作用范围、等待、保活、持锁会话被结束时提交单元之外的语句与单事务的数据版本里正在执行的语句都被中止，`TestLiveRunAbortsWhenLockLost`）、Go 迁移拿到的句柄上的事务语义（`TestLiveGoMigrationTransactions`）、不能另取连接（`TestLiveGoMigrationHandleTakesNoConnection`）与同库时经 `MainDB()` 读主库（`TestLiveGoMigrationMainDBOnSameDatabase`，网络数据库上连接池上限为 2）、连接池上限、守卫函数、示例脚本重复执行、迁移语句被挡住与 MySQL 上等行锁的上限、openGauss 上迁移语句等锁期间调用方取消上下文时的归类（`TestLiveOpenGaussCallerCancelsWaitingStatement`）、正式脚本目录在全新的库上交给语句观测入口的语句与脚本逐条一致、紧接着再执行一次时为空（`TestLiveOfficialScriptStatementsObserved`）、其中 `TestLiveSQLiteLockBetweenProcesses` 用两个进程验证 SQLite 库文件上的写锁。
- 六库用 `scripts/live-db-test.sh <kind|all> [go test 参数...]` 运行，kind 取 `sqlite`、`mysql`、`postgres`、`opengauss`、`kingbase`、`dameng`：每种库各起一个 `go test` 进程，连接串取自 `NOOKMUX_TEST_DSN_<KIND>`；脚本默认追加 `-count=1` 与 `-p 1`，直接运行 `go test` 时须自行带上这两项（数据库状态不在缓存键里，同库的包并发运行会互相清表）。`storetest.Boot` 会删除目标库当前 schema 里的全部数据表，`NOOKMUX_TEST_DSN` 必须指向专用测试库。会往当前库之外的数据库写入的迁移用例由 `NOOKMUX_TEST_CROSS_KINDS=1` 打开；`dbmigrate` 包的 live 用例在 openGauss 上较慢，整包运行要显式带 `-timeout`。
- CI 的 `go-live-db` 作业（`.github/workflows/ci.yml`）在 MySQL 8.4 与 PostgreSQL 17 的服务容器上运行 `./internal/...` 的真实库用例：SQLite、MySQL、PostgreSQL 各是一个并行的作业，命令是 `scripts/live-db-test.sh <kind> -timeout 60m ./internal/...`，竞争检测只在 SQLite 上开启。openGauss、金仓、达梦在 CI 里不运行，在本机实例上运行。
- SQL 语句快照：`internal/store/storetest/snapshot_live_test.go` 的 `TestLiveSQLSnapshot` 把渠道选择、令牌鉴权、渠道列表、日志与统计、用户与额度五组热查询在当前库上发出的语句，与 `internal/store/storetest/testdata/snapshot/<库>/<用例>.sql` 里的基线逐条比对（一条语句一行，按发出的先后排列），条数、先后或文本不同即失败，并输出逐行差异（基线里去掉的行与本次多出的行各带所在一侧的行号）。仓储查询有意变化之后基线会失败，确认变化无误后重新录制：删掉受影响的基线文件（同一次改动通常涉及六个库的文件），设置 `NOOKMUX_TEST_RECORD_BASELINE=1` 重跑该用例写入新基线（录制只写入还没有基线文件的用例），去掉该环境变量再跑一遍确认比对通过，逐条看过新基线之后再提交。
- 主节点重启时启动迁移发出的 DDL 同样有基线：`internal/store/db/migrate/second_boot_ddl_live_test.go` 的 `TestLiveInitDBSecondBootDDL` 在同一版本建出的库上再跑一次 `dbmigrate.InitDB`，把它发出的 DDL 与 `internal/store/db/migrate/testdata/second_boot_ddl_<库>.txt` 里的基线按多重集比对（基线一条语句一行，没有 DDL 的库是空文件），多出与缺少的语句随失败信息分别列出。模型标签、迁移步骤或方言引用有意变化之后，按与 SQL 语句快照相同的方式重新录制基线（录制开关是同一个 `NOOKMUX_TEST_RECORD_BASELINE`）。
- 版本 1 初始脚本建出的结构与启动迁移建出的结构一致：`internal/store/db/migrate/init_script_live_test.go` 的 `TestLiveInitScriptsBuildCanonicalStructure` 在空库上先以主节点身份执行 `dbmigrate.InitDB`，读出结构作为规范结构；再在空库上逐条执行 `internal/store/db/schema/sql/` 下当前数据库、当前轨道的 `0001_init.sql`（主库轨道与日志库轨道各用一个空库，种类目录里没有的脚本按方言家族退回家族目录），读出表、列、索引与约束，按表、列、索引的名字，列的类型与可空性，以及去掉类型转换之后的默认值逐项比较，不比较列的先后顺序。
- 对账迁移（两条轨道的版本 2 `reconcile_legacy`）的真实库用例在 `internal/store/db/migrate/reconcile_legacy_live_test.go`，经 `dbschema.Run` 执行、在六个数据库上运行：`TestLiveReconcileFreshInstallSameDatabase` 与 `TestLiveReconcileFreshInstallIndependentLog` 是全新安装（日志库与主库同库、日志库独立两种部署）执行两条轨道的全部版本，结构与规范结构逐项一致、版本行正确，对账迁移在全新库上不执行、直接记为已应用；`TestLiveReconcileLegacyDatabase` 在带历史漂移的存量夹具上升级（旧表 `minimax_voices`、删掉的索引、改成旧类型的列、加回来的已下线列与表、旧名字的唯一索引、旧标记，另有只留一部分表的变体；达梦与金仓的夹具不带旧名字的唯一索引与旧表 `minimax_voices`），断言结构与规范结构一致、基线行与版本行正确、示例数据版本在有旧标记时不执行、没有时执行一次，并记录每个模型的耗时；`TestLiveReconcileLegacyIndependentLog` 是独立部署的日志库从旧结构升级；`TestLiveReconcileLegacyVoiceTable` 是库里只有旧表 `minimax_voices` 与 `logs` 表的存量库升级，六个数据库上各做一次（达梦与金仓的现网实例上没有这张旧表，这里核对的是改名与删旧索引的语句在它们上面同样可用）；`TestLiveReconcileKeepsFreshStructure` 是全新安装得到的库再对账一次、结构不变；`TestLiveReconcileResumesAfterFailure` 是对账迁移中途失败之后重新执行；`TestLiveReconcileInterruptedFreshInstall` 是全新安装执行版本 1 到一半之后重新执行。规范结构由 `canonicalMainStructure` 读出，读它要清空当前库，必须在打开被测句柄之前调用。不连库的 `internal/store/db/migrate/reconcile_legacy_test.go` 核对对账迁移的登记与它和版本 1 脚本合并成的计划。对账迁移尚未接入启动路径。
- `storetest` 与 `internal/common/logtest` 只供测试代码导入：导入它们的只能是 `_test.go` 文件，或同样只被 `_test.go` 导入的测试辅助包（如控制器的 `testsupport`），严禁被生产源码导入。两个包非测试源码的依赖边界由各自的 `imports_test.go` 守住，新增依赖前先确认不成环。
- 用反射读取指针入参的入口，入参必须有编译器看得见的逃逸出口（用 `go build -gcflags=-m` 核对入参被标成 `leaking param`），否则反射复制会把指向调用方栈的指针留在堆里，GC 时进程终止。回归用例见 `internal/store/db/reflect_escape_gc_test.go`、`internal/store/db/migrate/db_premigrate_steps_escape_gc*_test.go` 与 `internal/infra/redis/redis_escape_gc_test.go`。
- 跨层联动测试：
  `go test ./internal/store/... ./internal/domain/... ./internal/httpapi/controller/...`
