# internal/store/AGENTS.md

`internal/store/` 是数据持久层，承载系统 GORM 实体定义、数据持久化访问（CRUD）、底层缓存、数据迁移与存储清理。

## 目录结构与包命名

子包按资源垂直拆分；包名统一使用 `store` 后缀（避免与调用方局部变量 `user`/`token`/`channel`/`log`/`db` 冲突），`db/` 系列以 `db` 前缀命名，`dialect/` 与目录同名，`storetest/` 是只供测试代码导入的测试底座：

| 目录 | 包名 | 核心职责 |
|---|---|---|
| `dialect/` | `dialect` | 数据库方言：`Dialect` 接口与六个实现（每种数据库一个文件），承载六库写法不同的能力——标识符引用、按唯一键写入或更新（`Upsert`）、只插入（`InsertIgnore`）、清表、单条语句的行数与绑定参数上限；`Kind` 标识数据库种类，`Family` 归并方言家族。方言层的六库契约测试也在这里 |
| `db/` | `dbstore` | 数据层句柄：主库与日志库句柄 `DB`/`LOG_DB`（`*Handle`，连接与方言绑定）与打开连接的 `Open`/`ChooseDB`；句柄上的事务与写入原语（`Transaction`、`InsertBatches`、`CreateExact`/`CreateExactWithNulls`、`Upsert`/`InsertIgnore`、`DeleteBatch`/`DeleteInBatches`、`Truncate`）；通用查询助手（`Expr`、`Contains`/`EscapeLike`、`TimeBucket`、`NullsLast`）与 IN 列表长度等上限常量；批量聚合更新器；统一的错误判定（`ErrNotFound`、`RecordExist`、`IsUniqueViolation`） |
| `db/migrate/` | `dbmigrate` | `InitDB`/`InitLogDB` 迁移编排、AutoMigrate、跨类型预迁移与同类型迁移、日志回填；主库模型的结构对账用例与主节点重启时启动迁移所发 DDL 的基线用例 |
| `db/cleanup/` | `dbcleanup` | 启动期清理已下线功能遗留的旧列、旧表与配置行，并把在用配置键的旧写法归到规范键 |
| `storetest/` | `storetest` | 真实数据库测试底座：按 `NOOKMUX_TEST_KIND` 选定数据库、清空目标库并走生产启动路径；数据层依赖边界的守门测试、SQL 语句快照与语句记录助手（`RecordStatements`）也在这里，只供测试代码导入 |
| `account/` | `accountstore` | 跨资源包的用户事务编排：在同一个事务里硬删除用户及其全部登录凭据（`HardDeleteUserWithCredentials`）；资源包不得依赖它 |
| `channel/` | `channelstore` | 渠道配置、ability 模型映射、动态倍率配置持久化 |
| `user/` | `userstore` | 用户实体、用户缓存、操作动作日志 |
| `token/` | `tokenstore` | 令牌实体、令牌缓存、时间窗口/周期配额 |
| `log/` | `logstore` | 消费日志、错误日志检索与用量统计聚合 |
| `pricing/` | `pricingstore` | 模型定价缓存与刷新 |
| `option/` | `optionstore` | 系统 Option 键值对、系统 Setup 记录、迁移状态 Marker |
| `perfmetrics/` | `perfmetricsstore` | 模型性能指标聚合桶：内存热桶按（模型 × 分组 × 时间桶）累加，后台定时以六库兼容模式增量落库，查询时合并数据库行与内存热桶 |
| 其他单资源目录 | `<资源>store` | redemption/ticket/topup/checkin/usedata/audit/twofa/passkey/voice/missing_models/prefill_group/stored_media/loginkey/vendor_meta |

`vendormetastore`（`vendor_meta/`）持有 `Model`/`Vendor` 元数据，是跨资源包的公共基础依赖。依赖方向是资源包 → `dbstore` → `dialect`，`dbstore` 与 `dialect` 都不依赖任何资源包。

## 分层与依赖方向

- **单向无环依赖**：资源包依赖 `dbstore`、`dialect` 与 `gorm.io/gorm/clause`，经 `dbstore.DB`（主库）与 `dbstore.LOG_DB`（日志库）两个句柄访问数据库，方言差异由句柄的方法与方言实现承担。`dialect` 只依赖 GORM 与标准库；`dbstore` 在仓库内只依赖 `dialect`、`internal/infra/db`、`internal/common`、`internal/infra/redis` 与 `internal/infra/runtime`，不依赖任何资源包。资源包里不出现 `*gorm.DB`，事务只经句柄的 `Transaction` 开启。`accountstore` 依赖 user、token、twofa、passkey 四个资源包，资源包不得依赖它。
- **依赖边界由守门测试守住**：`internal/store/storetest/boundary_test.go` 用 `go/parser` 与 `go/ast` 检查全仓的非测试 Go 文件，违规时 `TestBoundaryRepo` 失败，逐处给出文件、行号与规则编号。
  - **Gate A**（全仓非测试文件）：A1 `internal/store` 之外不得导入 GORM、数据库驱动与 `database/sql`（`.golangci.yml` 里的 depguard 是同一规则的第二道防线）；A2 `internal/store` 之外不得引用 `dbstore.DB`、`dbstore.LOG_DB`，不得调用 `dbstore.Open`、`dbstore.NewHandle`，可以引用的 `dbstore` 标识符只有 `PingDB`、`CloseDB`、`InitBatchUpdater`、`FlushBatchUpdates`、`CheckNegativeQuotaBalances`、`ErrDatabase`、`ErrNotFound`、`ErrMissingWhereClause`、`ErrUserEmptyCredentials`、`IsUniqueViolation`、`MainKind`；A3 只有 `_test.go` 文件可以导入控制器的 `testsupport`，只有 `_test.go` 文件与 `testsupport` 自己可以导入 `storetest`；A4 导入 `internal/infra/db` 的非测试文件只有例外清单列出的几处。
  - **Gate B**（资源包与 `accountstore` 的非测试文件）：B1 不得导入 `internal/infra/db`、`dbmigrate`、`accountstore`、`database/sql` 与任何数据库驱动，从 `gorm.io` 只能导入 `gorm.io/gorm` 与 `gorm.io/gorm/clause`；B2 数据库访问只经句柄——在句柄上只调用句柄自己声明的方法与 GORM 的收尾方法（`Create`、`Save`、`Delete`、`Update`、`Updates`、`UpdateColumn`、`UpdateColumns`、`First`、`Take`、`Last`、`Find`、`FirstOrInit`、`FirstOrCreate`、`Scan`、`Pluck`、`Count`），返回的 GORM 连接只用来取 `Error` 与 `RowsAffected`，不读取句柄内嵌的 `.DB`，不读取句柄的 `Dialect` 字段，不调用 `SQLDB` 取连接池，不出现 `*gorm.DB`，从 GORM 根包只用 `gorm.DeletedAt`；B3 SQL 文本只写六库通用的部分（写法见「数据库多库兼容性规范」）；B4 同一条调用链上出现 `Limit` 或 `Offset` 之后，不得以 `Delete` 或 `Update` 类方法结尾。
  - **样例与例外**：每条规则在 `internal/store/storetest/testdata/boundary/` 下各有一组 `valid/`（合规写法）与 `violation/`（违规写法）样例，按规则编号分目录存放；违规样例在违规行的行尾用 `// want <规则编号>` 标出应报出的规则，守门测试先核对样例（违规样例报出的违规与标记逐行一致，合规样例不得带标记），再扫描全仓。例外与豁免只登记在 `boundary_test.go` 的例外清单 `gateExceptions` 里并注明理由：A1、A2、A3 与 Gate B 的例外只涉及 `internal/infra/db`、控制器的 `testsupport`、`internal/infra/redis/redis.go` 与 `internal/store/stored_media/large_blob.go`，A4 的例外就是 A4 允许导入 `internal/infra/db` 的那几处。例外清单之外的违规登记在 `internal/store/storetest/boundary_allow.txt`（每行「文件路径 规则编号」，首行 `# max: N` 记当前条数），登记过期、条数与首行不一致都让测试失败；仓库里没有例外清单之外的违规，这个文件不存在。
- **迁移集中调度**：`InitDB`/`InitLogDB` 与自动迁移集中在 `dbmigrate` 编排，由启动装配层统一调用。启动期的迁移、回填与清理任一步出错都返回错误，由启动装配层终止启动；不得只记日志后带着未完成的状态继续启动。一次性迁移标记的读取或写入失败同样返回错误：读取失败不代表这项迁移没有做过，写入失败不代表它已经记下。
- **批量更新机制**：批量聚合机制（stores/locks/定时 flush）统一收口在 `dbstore`，各资源包在 `init()` 中通过 `dbstore.RegisterBatchFlushers` 注册落盘函数（注册与实体同包，保证 flusher 存在；nil 时显式报错，严禁静默丢弃）。
- **解耦动作日志**：用户管理操作日志（`RecordLog`/`RecordLogWithAdminInfo`）收口在 `userstore`，`logstore` 专注承载请求消费与错误日志查询，消除双向循环依赖。

## 数据库多库兼容性规范

系统必须同时严谨支持 SQLite、MySQL >= 5.7.8、PostgreSQL >= 9.6、openGauss 7.0（PG 兼容内核）、达梦 DM8（Oracle 系）与金仓 KingbaseES（Oracle 兼容模式，PG 兼容内核）：

- 查询、更新与迁移优先使用 GORM 链式 API：资源包在句柄（`*dbstore.Handle`）上调用，链式方法返回的仍是带同一方言的句柄；每库不同的能力只经句柄的方法与方言实现（`internal/store/dialect`，每种数据库一个文件）。
- 原始 SQL 必须严格参数化，禁止通过字符串拼接外部输入。
- 保留字列名（`group`、`key`、`model`）不写进 SQL 文本，经 `clause.Column` 交给句柄所连数据库的方言引用，不手写反引号或双引号：条件写 `clause.Eq{Column: clause.Column{Name: "group"}, Value: v}` 或 `clause.IN{Column: clause.Column{Name: "key"}, Values: values}`；字符串表达式里的列用占位符绑定，如 `dbstore.Expr("? = ?", clause.Column{Name: "group"}, v)`；排序用 `clause.OrderByColumn{Column: clause.Column{Name: "group"}, Desc: true}`；分组把 `clause.Column` 作为 `Group` 的参数。`clause.Column` 的字面量写字段名，不设 `Raw`，原始列只来自句柄 `TimeBucket` 的结果。
- SQL 文本只写六库通用的部分：空值合并用 `COALESCE`（不用 `IFNULL`、`NVL`、`NVL2`）；字符串拼接用 `CONCAT`，不用 `||`，MySQL 遇到 NULL 参数时 `CONCAT` 整体返回 NULL，参数先 `COALESCE`；去重后排序用「`GROUP BY` 列 + `ORDER BY` 表达式」，不用 `SELECT DISTINCT` 加表达式排序（PostgreSQL 报 42P10）；`HAVING` 里重复聚合表达式，不引用 `SELECT` 的别名（PostgreSQL、达梦报列不存在），`ORDER BY` 可以引用别名；布尔列用参数或 `true`/`false` 比较，不写 `1`/`0`；空串与 NULL 是两个值，判空串写 `= ''`，判 NULL 写 `IS NULL`。文本里不出现引用符与分号，一段文本只写一条语句。
- 模糊匹配按字面进行：「包含」直接用 `dbstore.Contains(column, keyword)`；其它匹配形状（两侧、前缀、精确）把关键字经 `dbstore.EscapeLike` 转义后拼上通配符，语句带 `ESCAPE '!'`，LIKE 与 ESCAPE 成对出现。令牌与充值单的搜索保留 `tokenstore.SanitizeLikePattern`：它转义 `!` 与 `_`、校验 `%` 的个数，`%` 仍是用户可以使用的通配符。
- 时间分桶用句柄的 `TimeBucket`：`bucket := h.TimeBucket(clause.Column{Name: "created_at"}, seconds, dayOffsetSeconds)` 返回已按本句柄方言引用好列名的原始列表达式，可直接用于 `Select`、`Group`、`Order`，分桶值扫进结构体的 `int64` 字段；`dayOffsetSeconds` 是时区偏移的秒数，只在 `seconds` 能被 86400 整除时生效。日志库上的聚合用 `dbstore.LOG_DB.TimeBucket`。分桶不用 `FLOOR`：它的结果在 PostgreSQL、openGauss、金仓上是数值类型，扫进 `int64` 字段会报错。
- 空值排最后用句柄的 `NullsLast`：`h.NullsLast(clause.Column{Name: "last_used_at"}, true)` 追加「列 IS NULL 升序、列降序」两个排序项；不写 `NULLS LAST` / `NULLS FIRST`，MySQL 不支持。
- 按主键读取与删除时，主键条件用 `clause.Eq` 写出：`Where(clause.Eq{Column: clause.PrimaryColumn, Value: id})`。
- `IN` 列表可能很长时按 `dbstore.MaxInListItems` 分块（`lo.Chunk(values, dbstore.MaxInListItems)`），每块一条语句；带 `ORDER BY`、`LIMIT` 的分页读取保持单条语句，列表长度由入口限制。
- 插入用 `Create`；行数多的批量插入用句柄的 `InsertBatches`（`h.InsertBatches(&rows)`，实参是模型切片的指针）：批的大小取单条语句的行数上限（`dbstore.MaxInsertRows` 与方言上限里较小的，达梦每批最多 100 行）与绑定参数上限（`dbstore.MaxBindParams` 与方言上限里较小的，金仓为 3000 个）折算出的最小值，多批在同一个事务里，语义与 `Create` 相同。
- 按唯一键写入或更新用句柄的 `Upsert`：`h.Upsert(&rows, dialect.UpsertSpec{Key: []string{"name"}, Overwrite: []string{"status"}})`，`Key` 没有既有行时插入整行，已有既有行时只把 `Overwrite` 里的列换成本次写入值，不做累加（累加用普通的 `UPDATE`）。只插入、跳过唯一键上已有取值的行用句柄的 `InsertIgnore`：`h.InsertIgnore(&rows, []string{"slot"})`。两者的 `Key` 都必须是模型的全部主键列或某个完整唯一键（非空列上的唯一索引或 `unique` 标签）的全部列；实参是模型或模型切片的指针，取值在副本上进行，调用方的内容不被修改，主键不回填，创建与保存的钩子不触发，带 `default` 标签的零值字段落默认值。资源包不使用 `clause.OnConflict`。
- 需要按数据库种类分支时，依据是句柄的方言：判断单个数据库用 `h.Kind() == dialect.Dameng`，判断方言家族用 `h.Dialect.Family() == dialect.FamilyPostgreSQL`（方言家族共四个：PostgreSQL、openGauss 与金仓同属 PostgreSQL 家族，MySQL、SQLite、达梦各成一家）。资源包不读取句柄的 `Dialect` 字段，每库不同的写法交给句柄的方法与方言实现，不在资源包里按数据库种类分支；这样的分支只出现在 `dbstore` 与 `dbmigrate`。
- 布尔值、JSON 存取、类型转换与 ALTER 行为必须兼容各库方言差异。
- JSON 列持久化按数据形态二选一并显式声明：自由形态 JSON 文本（配置、运行时拼装键值等）统一 `gorm:"type:text"`；结构化 JSON 对象（Go 结构体或自定义类型整体序列化，如 `channels.channel_info`、`prefill_groups.items`）用 `gorm:"type:json"`——`JSON` 类型六库可用（MySQL / PostgreSQL / openGauss 原生支持，DM8 支持 JSON 列，金仓底层按 jsonb 处理，SQLite 宽松类型直接接收）。严禁 `JSONB` 等 PG 专有变体及其他缺乏跨库等价物的类型。
- 可超长大文本列（JSON 配置、多 Key 拼接、模型列表、日志正文等）必须显式声明
  `gorm:"type:text"`，不得省略类型标签依赖各库方言默认值：PG 系默认建 TEXT，
  DM8 却建 VARCHAR(8188 CHAR)（8188 字符上限），超长写入即失败。
- SQLite 原生不支持 `ALTER COLUMN`，表结构演进必须采用追加新列或兼容转换模式。GORM 的 `DropColumn` 在 SQLite 上会重建表并丢掉该表全部索引，删除旧列必须排在 `AutoMigrate` 之前，由随后的 `AutoMigrate` 把索引建齐（启动迁移 `dbmigrate.migrateDB` 与预迁移目标库建图都按这个顺序）。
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
- 更新已有行用带主键条件的按列更新（`Model(...).Where("id = ?", id).Updates(...)` 或配合 `Select` / `Omit`），不整行 `Save`：`Save` 在 UPDATE 影响 0 行时会回退成 INSERT，可能复活已软删除的行，还会把主键与零值时间写进 SET（达梦拒绝修改自增列，MySQL 拒绝零值时间）。主键只作 WHERE 条件、不进 SET。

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
- 六库用 `scripts/live-db-test.sh <kind|all> [go test 参数...]` 运行，kind 取 `sqlite`、`mysql`、`postgres`、`opengauss`、`kingbase`、`dameng`：每种库各起一个 `go test` 进程，连接串取自 `NOOKMUX_TEST_DSN_<KIND>`；脚本默认追加 `-count=1` 与 `-p 1`，直接运行 `go test` 时须自行带上这两项（数据库状态不在缓存键里，同库的包并发运行会互相清表）。`storetest.Boot` 会删除目标库当前 schema 里的全部数据表，`NOOKMUX_TEST_DSN` 必须指向专用测试库。会往当前库之外的数据库写入的迁移用例由 `NOOKMUX_TEST_CROSS_KINDS=1` 打开；`dbmigrate` 包的 live 用例在 openGauss 上较慢，整包运行要显式带 `-timeout`。
- CI 的 `go-live-db` 作业（`.github/workflows/ci.yml`）在 MySQL 8.4 与 PostgreSQL 17 的服务容器上运行 `./internal/...` 的真实库用例：SQLite、MySQL、PostgreSQL 各是一个并行的作业，命令是 `scripts/live-db-test.sh <kind> -timeout 60m ./internal/...`，竞争检测只在 SQLite 上开启。openGauss、金仓、达梦在 CI 里不运行，在本机实例上运行。
- SQL 语句快照：`internal/store/storetest/snapshot_live_test.go` 的 `TestLiveSQLSnapshot` 把渠道选择、令牌鉴权、渠道列表、日志与统计、用户与额度五组热查询在当前库上发出的语句，与 `internal/store/storetest/testdata/snapshot/<库>/<用例>.sql` 里的基线逐条比对（一条语句一行，按发出的先后排列），条数、先后或文本不同即失败，并输出逐行差异（基线里去掉的行与本次多出的行各带所在一侧的行号）。仓储查询有意变化之后基线会失败，确认变化无误后重新录制：删掉受影响的基线文件（同一次改动通常涉及六个库的文件），设置 `NOOKMUX_TEST_RECORD_BASELINE=1` 重跑该用例写入新基线（录制只写入还没有基线文件的用例），去掉该环境变量再跑一遍确认比对通过，逐条看过新基线之后再提交。
- 主节点重启时启动迁移发出的 DDL 同样有基线：`internal/store/db/migrate/second_boot_ddl_live_test.go` 的 `TestLiveInitDBSecondBootDDL` 在同一版本建出的库上再跑一次 `dbmigrate.InitDB`，把它发出的 DDL 与 `internal/store/db/migrate/testdata/second_boot_ddl_<库>.txt` 里的基线按多重集比对（基线一条语句一行，没有 DDL 的库是空文件），多出与缺少的语句随失败信息分别列出。模型标签、迁移步骤或方言引用有意变化之后，按与 SQL 语句快照相同的方式重新录制基线（录制开关是同一个 `NOOKMUX_TEST_RECORD_BASELINE`）。
- `storetest` 与 `internal/common/logtest` 只供测试代码导入：导入它们的只能是 `_test.go` 文件，或同样只被 `_test.go` 导入的测试辅助包（如控制器的 `testsupport`），严禁被生产源码导入。两个包非测试源码的依赖边界由各自的 `imports_test.go` 守住，新增依赖前先确认不成环。
- 用反射读取指针入参的入口，入参必须有编译器看得见的逃逸出口（用 `go build -gcflags=-m` 核对入参被标成 `leaking param`），否则反射复制会把指向调用方栈的指针留在堆里，GC 时进程终止。回归用例见 `internal/store/db/reflect_escape_gc_test.go`、`internal/store/db/migrate/db_premigrate_steps_escape_gc*_test.go` 与 `internal/infra/redis/redis_escape_gc_test.go`。
- 跨层联动测试：
  `go test ./internal/store/... ./internal/domain/... ./internal/httpapi/controller/...`
