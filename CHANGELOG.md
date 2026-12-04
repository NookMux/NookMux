# Changelog

本文件记录项目的所有重要变更。

格式基于 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，
版本号遵循 [语义化版本](https://semver.org/lang/zh-CN/)。

## [Unreleased]

### Changed

- **整条记录的更新只改写库里已有的行**：充值订单、音色、供应商、模型、动态倍率规则、预填分组的整条记录更新，改为带主键条件的按列更新，写明要写回的数据列，零值同样写入，主键、创建时间与软删除标记不被改写；记录不存在或已删除时不写入任何行，不再插入一行或让已删除的记录重新出现。用户邀请额度划转只写回邀请剩余额度与余额两列；渠道的设置解析失败时只清空出问题的那一列，另一列与其它字段保持原样。
- **数据层句柄与方言**：主库与日志库句柄 `dbstore.DB`、`dbstore.LOG_DB` 改为绑定方言的 `*dbstore.Handle`（`internal/store/db`），`internal/store/dialect` 按数据库（SQLite、MySQL、PostgreSQL、openGauss、金仓、达梦）各用一个文件承载六库写法不同的能力。仓储里的保留字列名（`group`、`key`、`model`）由句柄所连数据库的方言引用，时间分桶、空值排序、按唯一键写入或更新、只插入、批量插入、清空表与按主键分批删除统一经句柄的方法完成（`TimeBucket`、`NullsLast`、`Upsert`、`InsertIgnore`、`InsertBatches`、`Truncate`、`DeleteInBatches`），仓储代码只写六库通用的查询。
- **渠道、用户、工单与配置、日志与统计四个领域的查询统一由仓储函数承担**：渠道列表（分页、搜索、标签页与各项计数）、用户管理（按主键读取、建号并绑定第三方账号、修改资料、禁用两步验证、重新生成恢复码、重置 Passkey、调整额度）、模型、供应商与预填充分组的查询和保存，原本写在控制器与领域层里，改为调用 `internal/store` 各资源包的仓储函数；需要一同生效的写入（新建渠道与渠道能力、建号与注册赠送、工单与其条目、删除用户及其登录凭据）由仓储函数在同一个事务里完成。控制器与领域层不再直接访问数据库。
- **工单的写入在仓储函数的事务里完成**：回复与改状态先加锁读出工单，再做权限与状态判定；状态在读出之后被改动时回应「工单状态已变更，请刷新后重试」，要改成的状态与工单当前状态相同时回应成功、不写入任何内容。新建工单与首条消息一起提交，首条消息写入失败时工单一并回滚并回应「创建工单失败」；回复与改状态的写入失败分别回应「发送回复失败」与「更新工单状态失败」，读取工单失败回应数据库错误。
- **搜索关键字按字面匹配**：渠道、用户、供应商、模型、工单、音色与兑换码的搜索，以及管理端日志的模型名筛选，关键字里的 `%` 与 `_` 按字面字符匹配，不再当作 SQL 通配符；令牌与充值记录的搜索、用户日志与令牌只读接口的模型名筛选保留 `%` 作为通配符。
- **渠道标签页按标签名不分大小写排序**：六个数据库统一先按小写后的标签名升序，小写后相同的标签再按标签名升序，只有大小写不同的标签之间先后固定，翻页时不重复、不遗漏。排序规则为 C 类的 PostgreSQL 库按字节序比较字符串，那里的标签先后与按原值排序时不同：大写开头的标签不再全部排在小写开头的标签之前。
- **启动过程在数据库出错时终止**：启动期的数据库迁移与清理（旧约束清理、渠道 JSON 列转换、下线功能的旧列、旧表与配置行清理、邮箱归一回填、日志回填、建表）、初始化状态检查、配置加载，以及定价缓存、动态倍率缓存、内存渠道缓存的首次加载，任一出错都终止启动，不再带着默认配置、空缓存或不完整的表结构对外服务。单个配置项的取值不合法时仍记错误日志并继续加载其余配置项，后台定时同步配置失败时记系统错误日志并在下一轮重试。
- **启动时清理已下线功能的配置行**：每次启动都删除已下线功能遗留在 `options` 表里的配置行（微信登录、OIDC、Creem 支付、绘图与任务日志、自用模式、演示站点等已下线或改名的配置键，以及 `oidc.`、`qwen.`、`subscription_setting.`、`theme.` 前缀下的全部键，其中包含这些功能留下的密钥类配置），清单补上 `fetch_setting.whitelist_domains`、`fetch_setting.whitelist_ips` 与已下线的 Telegram 登录、Discord OAuth 的配置键（`TelegramOAuthEnabled`、`TelegramBotToken`、`TelegramBotName`、`discord.enabled`、`discord.client_id`、`discord.client_secret`）；升级后重新导入的旧配置行会在下一次启动时清掉。
- **启动时的数据库迁移由版本化迁移的执行器执行**：主节点启动时经执行器迁移主库与日志库——全新库从版本 1 的建表脚本起执行；存量库先按 `options` 表里的 `data_migration.*` 旧标记记下已经做过的数据版本，再执行把旧版本程序建出的库收敛到当前结构的对账迁移与其余数据版本。`data_migration.*` 标记只在存量库第一次启动时读取一次，之后不再写入。日志库与主库同库时，日志的三个回填随日志库轨道在主库的初始化里执行。从节点启动时只核对库里的版本，不迁移：主节点还没有迁移完时等待，超过等待上限仍然缺少版本、或者版本对不上时终止启动。同一版本建出的库再次启动时不发出 DDL。
- **会话认证与访问令牌认证在数据库出错时回应数据库错误**：会话认证逐请求重新校验用户时，只有用户已不存在才清除会话并要求重新登录，其它读取错误回 500「数据库错误，请稍后重试」且保留会话；Authorization 访问令牌认证、令牌指定渠道时的管理员身份检查读取数据库出错时同样回 500。
- **API 令牌认证区分令牌无效与数据库错误**：令牌所属的用户已不存在时按无效令牌回应 401；查询令牌或读取用户时数据库出错回 500「数据库错误，请稍后重试」，只读接口的令牌认证按同一规则回应。
- **列表与查询接口在读取失败时回应数据库错误**：令牌列表、用户分组、用户的可用模型列表、控制台的启用模型列表、模型元数据（列表、搜索、详情）与供应商列表在读取或统计出错时回「数据库错误，请稍后重试」，不再返回空列表或缺少渠道、供应商信息的结果；按标签搜索渠道读取失败时回「获取渠道列表失败，请稍后重试」，生成 Access Token 时的冲突检查出错时回数据库错误。
- **用户管理接口区分「用户不存在」与数据库错误**：`GET /api/user/{id}`、`PUT /api/user/`、`DELETE /api/user/{id}`、`POST /api/user/manage` 与封禁接口在目标用户不存在时回「用户不存在」，其它读取或写入错误回数据库错误；`POST /api/user/manage` 的 `id` 小于等于 0 时按参数错误拒绝。
- **用户资料、凭证与额度的变更落库后才失效缓存**：修改资料、改密、管理员重置口令、删除用户、封禁、调整额度、邀请额度划转、绑定邮箱、用户设置与找回密码，都在写入成功之后才让该用户的缓存与令牌缓存失效，需要记操作日志与审计日志的操作先完成记录；失效出错时接口回「数据库错误，请稍后重试」，此时变更已经生效。
- **凭证变更与会话失效在同一事务里完成**：修改密码、管理员重置口令、管理接口删除用户、关闭两步验证、重新生成恢复码、管理员强制关闭两步验证与管理员重置 Passkey，与让该用户既有会话失效的凭证版本号一起提交，任一步失败整体回滚并回数据库错误；成功后该用户的全部会话在下一请求失效。
- **建号与注册赠送在同一事务里写入**：密码注册、管理员建号与第三方登录建号的用户行、邀请码赠送与邀请奖励任一步失败整体回滚并回「数据库错误」，赠送日志只在事务提交之后记录；邀请码为空或未匹配到用户时按无邀请人建号，邀请码归属查询出错时中止建号。
- **第三方登录（GitHub、Linux.do）按阶段回应数据库错误**：登录阶段（查找绑定、加载用户、读取两步验证状态）的数据库错误回「登录服务暂时不可用，请联系管理员」，建号与合并阶段回「数据库错误，请稍后重试」；绑定到已注销用户的第三方账号回「用户已注销」，绑定前复查第三方账号与邮箱占用出错时回数据库错误。
- **两步验证按锁定状态与出错原因回应**：达到失败次数上限的那一次失败即按锁定回应并提示剩余等待秒数（覆盖登录两步验证、安全验证、关闭两步验证与重新生成恢复码）；校验过程的数据库错误回「数据库错误，请稍后重试」，备用码的核销与使用记录在同一事务里写入，两步验证状态接口读取备用码数量失败时回数据库错误。
- **Passkey 登录、注册与安全验证按失败原因回应**：未登记的凭证回「未找到 Passkey 凭证」，断言未通过校验回「Passkey 验证未通过，请重试」，依赖方 ID、Origin 或访问协议不满足要求回「Passkey 暂不可用，请联系管理员检查 Passkey 设置」，会话保存失败回「无法保存会话信息，请重试」；账户的禁用状态在断言通过签名校验之后才提示，登录或验证途中凭据被解绑、重置时拒绝这次请求。
- **渠道的写入在同一事务里更新渠道与能力**：新建、编辑、按标签批量编辑、启用或停用、批量设置标签与删除时，渠道行与能力行一起提交或一起回滚；批量设置标签后，这些渠道的能力行按新标签重建，清空标签时一并清空。切换渠道状态时区分数据库错误与状态未变化，写入失败的原因记入系统错误日志。渠道变更后内存渠道缓存重建失败时保留现有缓存并记系统错误日志，操作结果不变。
- **「修复渠道能力」有渠道重建失败时回应数据库错误**：全部渠道的能力重建成功后回应成功并刷新内存渠道缓存；有渠道的能力没有重建成功时，接口回应 `success=false` 与「数据库错误，请稍后重试」，失败的渠道与原因记入系统错误日志，内存渠道缓存保持上一次的内容，直到下一次重建成功；内存渠道缓存刷新失败时接口同样回应数据库错误。渠道表为空时同样刷新内存渠道缓存，已删除的渠道随之从缓存里消失。
- **渠道测试只按已发出的请求更新渠道**：测试在请求发往上游之前就结束（如读取测试用户的分组失败）时，渠道状态、响应时间与测试时间都保持不变，全量测试不再因此中断；`GET /api/channel/test/:id` 的 `stream`、`tool` 不是合法布尔值时回「无效的参数」。
- **同步上游模型按实际结果回应**：`POST /api/models/sync_upstream` 有模型因数据库错误未能处理时 `success=false`、提示「同步结束，部分模型处理失败」，`data.failed` 列出模型与原因，审计记录包含失败清单；上游的模型或供应商清单拉取失败、清单报告失败时同步与预览都按失败回应，预览读取本地数据失败时回「获取模型列表失败，请稍后重试」，请求体不是合法 JSON 时回「无效的参数」。
- **定价缓存重新加载失败时保留现有缓存**：重新加载出错时接口沿用已有的定价数据，5 秒内不再重试；模型元数据新增、修改、删除后刷新定价缓存失败只记系统错误日志，操作结果不变。动态倍率规则变更后刷新缓存出错时同样只记系统错误日志。
- **数据看板聚合数据逐行落库**：某一行写入失败不影响其余行，失败的行连同计数留到下一轮重试，同一行连续失败 24 轮后丢弃并记一条带原因的系统错误日志；按时间范围删除与重新计算按主键分批进行，时间范围上下界都为空时拒绝执行。
- **通知限额读取失败时不发通知**：Redis 里的通知次数不是数字时本次通知不发出并记系统错误日志；加载 root 用户失败时不再继续发送通知。
- **初始化状态接口在数据库出错时回应数据库错误**：`GET /api/setup` 与 `POST /api/setup` 检查 root 用户失败时回「数据库错误，请稍后重试」。
- **数据库迁移工具先检查目标库再建表**：跨类型迁移与同类型迁移的目标主库、独立日志库统一按「打开、同库校验、空库检查、建表」的顺序准备，任一检查不通过时目标库上不执行任何建表；跨类型迁移的目标主库也做同库校验，空库检查覆盖全部主库表，目标库非空时提示里列出非空的表。
- **数据库迁移的目标库经全新安装建表**：跨类型迁移与同类型迁移准备目标主库与独立的目标日志库时，对目标库执行一次全新安装（内嵌的版本 1 建表脚本与已登记的 Go 迁移），不再按当前模型 AutoMigrate；检查顺序不变（同库校验、空库检查通过之后才改动目标库）。目标库里没有应用表时，建好之后系统表 `schema_migrations` 记录的是「全新库、全部已应用」，与随后拷贝过来的数据一致。未开启「强制覆盖目标数据库」而目标库里已经有应用表时，表里没有数据就通过空库检查，执行器按存量库处理：留下基线行，应用表的结构由对账迁移对齐到与全新安装相同；对账迁移同时删除已下线 OAuth 的表与列、把旧表 `minimax_voices` 改名为 `voices`，与本应用任何版本都无关的表保持不动。空库检查同时覆盖对账迁移会删除或改名的旧表（`minimax_voices` 与已下线 OAuth 的 `custom_oauth_providers`、`user_oauth_bindings`）：应用表里或这些旧表里有数据时拒绝迁移，提示里列出有数据的表并提示可以开启强制覆盖，目标库上不执行任何建表。开启「强制覆盖目标数据库」时不检查空库，目标库里属于本应用的表（应用表与 `schema_migrations`）先删除再做全新安装：应用表里不再留下旧版本的列与索引，旧版本留下、现已不用的表保持不动。日志数据写入目标主库所在的库时（不迁移日志，或目标日志库与目标主库是同一个库），目标主库执行主库轨道与日志库轨道；目标日志库是另一个库时，目标主库只执行主库轨道，目标日志库只执行日志库轨道。同库校验同时覆盖源主库与源日志库，目标主库或独立的目标日志库填成其中任何一个都拒绝迁移。目标日志库与目标主库是不是同一个库按连接标识判断，PostgreSQL 系（PostgreSQL、openGauss、金仓）上再比较两个连接的当前模式：目标日志库可以与目标主库在同一个库里面以模式区分（日志连接的 `search_path` 指向另一个模式），这时日志表与日志库轨道的版本表建在日志连接的当前模式里，强制覆盖时清空的也只是这个模式里的应用表与版本表，目标主库所在模式里的表与数据不受影响；连接串写法不同而指向同一个库的同一个模式时按同一个库处理，日志写入目标主库。
- **失败原因统一记入系统错误日志**：限流检查、panic 恢复、Turnstile 校验、计费结算与退款、各存储包的写入与批量落库、配置读写、定制音色、媒体处理与 relay 适配器等数十处失败原因改记系统错误日志并带上出错原因，标准输出不再输出错误；Realtime 会话结束时的用量结算失败同样记录。媒体下载失败日志里的地址与错误信息按系统日志的脱敏规则输出。
- **开发说明同步**：`internal/store`、`internal/httpapi` 等目录的 `AGENTS.md` 写入存储层的错误与写入约定、真实库用例的写法（`TestLive`、`scripts/live-db-test.sh`）与测试辅助包的依赖边界，根 `CLAUDE.md` 的数据库兼容口径改为六库。
- **登录与账号绑定只保留后端支持的入口**：登录页与注册页的第三方登录只剩 GitHub 与 LinuxDO，个人中心「安全与访问」的「登录与认证」只剩更改密码、邮箱与站点启用的 GitHub / LinuxDO；前端删除微信、Discord、OIDC、Telegram 登录与自定义 OAuth 提供方的入口、接口封装、类型、图标与文案，以及只承接微信回调、不带提供方的 `/oauth` 落地页；用户管理的「绑定信息」只显示 GitHub ID 与邮箱；登录后不再读取服务端的 `language` 字段切换界面语言（后端不存储该字段，界面语言只由顶栏的语言切换器负责）。
- **个人中心拆分为「个人资料」与「安全与访问」两页**：个人资料页（`/profile`）保留账户概览、通知设置与签到；更改密码、账号绑定、Passkey 登录、两步验证、访问令牌与危险操作移到新页「安全与访问」（`/profile/security`），侧边栏「个人」分组与头像菜单新增入口。
  - **沿用设置页的「分区 + 行」结构**：两页按设置页的分区与行重排，并适配亮暗主题。通知方式、所选通知方式的字段与额度告警阈值写进同一张表单，随页头「保存更改」生效，按接口规则在表单里校验：地址须为完整的 http(s) 地址，Gotify 应用 Token 必填、优先级为 0 到 10 的整数，阈值大于 0，通知邮箱留空时使用账户邮箱；阈值与优先级留空时按不合法处理，阈值下方显示约合的金额。
  - **安全与访问**：更改密码与站点启用的绑定方式（邮箱、GitHub、LinuxDO）以等宽的操作面板平铺，宽屏一行三个、方式增多时自动换行，已绑定的显示绑定标识；Passkey 每个一行，可在行内改名与移除；页内的操作按钮一律贴右，行里的按钮与分区标题行右端的操作同在一列；页底以无框的高风险提示加「删除账户」一行收尾。
  - 更改密码、访问令牌、绑定邮箱、两步验证与删除账户的对话框改为设置行写法；两步验证的启用对话框在等待安全验证时保持加载状态；签到月历居中并限制最大宽度，星期简称随界面语言显示。
  - 更改密码、关闭两步验证、重新生成恢复码后，服务端会让该用户的全部会话失效：前端说明原因并回到登录页，登录后回到当前页面，不再提示「会话已过期」。
  - 个人资料页移除「语言偏好」：后端不保存语言偏好，该项保存后不会生效；界面语言由顶栏的语言切换器负责，只对当前浏览器生效。
- **系统设置全部页面统一为「分区 + 行」结构**：7 个分组下的设置页按同一套页面结构重排——随「保存」生效的设置写成「分区 + 行」，行与行之间只用细横线分隔，带边框的面板只用于不随「保存」逐项生效的内容（立即执行的运维操作、只读监控数据、危险操作、自带列表或编辑区的编辑器）；行的标题与控件同处一条横带，是否分成标题、控件两列由所在容器宽度决定，对话框等窄容器自动单列，页面宽度跟随主题的内容布局设置；只放一个开关的行两端对齐，文字在左、开关贴行的右边缘，分区标题上的总开关同样贴右端。
  - **新增设置页基础组件**（`web/src/features/system-settings/components/`）：`SettingsGroup`（分区，支持分组级开关与从属行：开关关闭时从属行整块禁用；表单内绑定布尔字段，页面自管状态时传 `checked` / `onCheckedChange`）、`SettingsRow` / `SettingsControl`（行与控件宽度档，含通栏行）、`SettingsPanel` 与 `SettingsStatGrid` / `SettingsStat` / `SettingsMeter`（面板与只读指标块）、`SettingsListPanel`（列表面板）、`SettingsNotice`（无框提示）、`EditorModeButton`（可视化 / JSON 切换）。
  - **编辑器与列表页**：定价、倍率、限额、支付等「可视化 / JSON」编辑器的切换按钮与工具栏统一（搜索靠左、添加靠右），编辑器内表格贴边；公告、API 地址、常见问题、Uptime Kuma 分组等列表编辑页统一为页头「重置 / 保存」+ 列表面板（标题行「添加」，勾选后底部出现「已选 n 项 / 删除所选」）；定价页左右两栏按容器宽度切换，列表的名称列占满剩余宽度，编辑器表格的输入框列在窄容器下不再被挤压，只读指标网格的列数按容器宽度切换。
  - **页头、页签与提示**：页头操作栏统一为 `SettingsPageFormActions`（无未保存改动时「重置」「保存」禁用，「恢复默认」式页面可随时重置，有改动时页面标题旁显示「未保存的更改」标记；标题与操作栏放不下同一行时操作栏换到标题下一行，标题不再被操作栏挤压截断）；页签统一为 `TabsList variant='line'`；设置页提示统一为无框的 `SettingsNotice`。
  - 设计规范同步：`DESIGN.md` 新增设置页组成规则，并更新字号与卡片规范中的设置页条目。
  - **抽检调整**：设置行里的输入框（文本、数字、带单位的数值）占满控件列，下拉保持紧凑；性能页的「性能监控」与渠道亲和页的「缓存」两块只读数据面板移到设置之前；监控页归为「自动检查」与「额度提醒」两个分区；只有说明和一个操作的危险面板并为一行；模型价格的设置面板只让档位列表滚动；定价页左右两栏分两栏、占满剩余高度与列表占满用同一个宽度条件，编辑器与下方的危险面板之间留 2rem。
  - **工具价格页签改为左右分栏**：与模型价格页签一致，左侧列表显示规则名称、工具类型与价格，右侧编辑选中规则的 ID、名称、工具类型、价格、启用与条件；右侧改名后左侧同步，新增规则后自动选中并把光标放进 ID 输入框，删除规则后选中相邻规则。
- **「模型定价」更名为「价格设置」，分组价格并入同一页面**：页面包含「模型价格」「分组价格」「工具价格」三个页签，侧边栏不再有「分组定价」，旧地址 `/system-settings/billing/group-pricing` 自动转到该页面；页签面板保持挂载，切换页签不再丢失未保存的改动；页头操作栏在窄屏下放不下时自动折行；工具价格右侧的设置面板改为标签在左、控件在右，启用开关移到面板标题行右侧。
- **工具价格右侧面板只滚动条件列表**：ID、名称、工具类型、价格与「添加条件」按钮保持不动，条件多时只有条件列表自己滚动，与模型价格的阶梯档位一致；新增条件后自动滚到新条件。
- **内置模型价格按厂商官方价补齐**：按 OpenAI、Claude、智谱 GLM、DeepSeek、Kimi、豆包、Gemini、阿里云百炼 Qwen、MiniMax 九家厂商的第一方官方标准美元价更新内置倍率表，并用 OpenRouter 第一方端点价交叉核对；Batch、Fast、Flex 等服务档价与缓存存储费等平台不保存的价格维度不导入，厂商不收缓存写入费的型号不设缓存写入倍率（`internal/config/ratio/model_ratio.go`、`internal/config/ratio/cache_ratio.go`）。
  - **新增在售型号**：Claude Fable / Mythos / Opus / Sonnet / Haiku 5 系列，智谱 GLM 5 至 5.3 系列（含 `glm-5v-turbo`、`glm-ocr`），DeepSeek `deepseek-flash`、`deepseek-v4-flash`、`deepseek-v4-pro`，Gemini 3.7 / 3.8 Flash、Gemini 4 系列、Embedding 2 与 Robotics ER 2，Kimi K3、K3.1-pro、K2.7-code，MiniMax M3 与 M3.1-Flash，豆包 Seed 2.0 / 2.1（ModelArk 国际站型号 ID），OpenAI GPT-5.4 快照、GPT-5.5、GPT-5.6、GPT-6 全系、GPT-Image 2.x、RealTime、Audio 1.5、文本向量与审核模型，以及 Qwen 的百炼型号（`qwen4-max`、`qwen3.8-max`、`qwen3.7-plus`、`qwen3.7-flash`、`qwen3-coder-flash` 等，取百炼国际站新加坡地域牌价）与 `qwen/` 前缀的 OpenRouter 型号。
  - **同步厂商现行价**：`gpt-5.6-terra`、`gpt-5.6-terra-pro` 输入价 $2 / 1M tokens，`gpt-5.6-luna`、`gpt-5.6-luna-pro` 输入价 $0.20；`glm-4.7-flash`、`glm-4.6v-flash`、`glm-4.5-flash` 为免费模型；`gpt-audio-mini` 系列音频输入 / 输出价 $10 / $20；豆包 `seed-2.0-lite`、`seed-2.0-mini` 缓存命中按输入价的 20% 计价；GLM、DeepSeek、Kimi、Gemini、Qwen 其余在售型号一并按现行价更新。
  - **长上下文阶梯计费**：补充 Claude Sonnet 4.5（超过 200K tokens）与 Haiku 5.5（超过 100K tokens）、OpenAI GPT-5.4 及之后的模型（超过 272K tokens）、MiniMax M3（超过 512K tokens）、豆包 Seed 2.0 / 2.1（超过 128K tokens）、Qwen Plus / Flash / Coder / VL（超过 32K、128K 或 256K tokens）的分段价格，单个型号最多四档（`internal/config/ratio/context_pricing.go`）。
  - 新增按厂商官方价核对内置表、按档位边界核对阶梯价格的单元测试（`internal/config/ratio/builtin_pricing_test.go`）。
  - Mintlify 中英文档同步：内置定价接口参考页与定价接口页注明档位数量不固定（内置规则两到四档）、内置档位的命名顺序与档位上下界的开闭区间。
- **渠道默认模型列表同步厂商在售型号**：按 OpenAI、Claude、Gemini、智谱 GLM、DeepSeek、Kimi、豆包、MiniMax 八家厂商官方文档的在售型号，把内置价格表已配价的型号补进各渠道适配器的默认模型列表；该列表是渠道「获取模型列表」不可用时控制台的型号来源（`internal/relay/channel/*/constant*.go`）。
  - **新增型号**：OpenAI 25 个（`chat-latest`、GPT-5.4 mini 与 GPT-5.5 系列快照、GPT-6 全系、GPT-Image 2.5 / 2.6、RealTime 1.5 / 2 / 2.1、Audio 1.5、审核与文本向量模型），Claude 9 个（Fable 5.1 / 5.2、Mythos 5 系列、Opus 5 / 5.5、Sonnet 5.5、Haiku 5.5），Gemini 6 个（3.7 Flash、4 carbon / hydrogen / neon、Robotics ER 2 两个预览版），智谱 GLM 10 个（GLM 5.3 系列、`glm-ocr`、`glm-4.7-flashx`、`glm-4.6v-flash`、`glm-4.6v-flashx`、`glm-4.5-airx`、`glm-4.5-flash`），DeepSeek `deepseek-flash`，Kimi `kimi-k3.1-pro`、`kimi-k3.1-pro-highspeed`，MiniMax `MiniMax-M3`、`MiniMax-M3.1-Flash`、`minimax-m3.1-flash`。
  - **豆包渠道默认列表**：由空列表改为 BytePlus ModelArk（国际站）在售且已配价的 Seed 2.0 / 2.1 型号 ID（5 个）；按账号创建的推理端点 ID、国内站 Model ID 与其他厂商模型仍由管理员在渠道上手动填写。
  - Vertex AI 渠道的默认列表由 Vertex、Claude、Gemini 三份默认列表合并而成，随以上新增同步扩大。
  - 新增单元测试，逐个渠道核对厂商在售型号同时存在于默认模型列表与内置价格表。
- **全量国际化（i18n）深度校对、术语对齐与双语润色**：
  - **产品术语口径收敛**：统一前后端中英文核心产品术语与命名，包括模型广场（`Model Hub`）、预设组合、厂商（模型研发方）与供应商（上游渠道方）区分、排行榜 `Agent` 与 `This Week / This Month / This Year`、英文充值统一 `Top-up`、兑换码体系替代 CDK、钱包推广体系、账户剩余余额、阶梯计费与档位、上下文分段计费、缓存写入倍率（`5m / 1h`）、2FA 恢复码、退出登录、系统公告、完整布局、常见问题、SSRF 防护、`Fix Channel Abilities`、`OpenAI 协议格式`、Claude beta 查询参数、渠道代理协议列表（HTTP/HTTPS/SOCKS5/SOCKS5H）、系统初始化向导、定制音色已创建状态、`Vocal expression tags`、支持的图像生成模型及硅基流动中文品牌名。
  - **后端多语言字典（`internal/i18n/locales/{zh,en}.yaml`）**：逐条校对全部 713 项中英文 API 响应与任务日志消息，修复语义偏差与歧义（邮箱域名白名单提示、Responses API 请求类型、工具调用测试、分发器无可用渠道、渠道亲和性规则缓存提示、数据库迁移强制覆盖开关名称对齐前端实际标签等），修正中式英语与中英文标点排版（47 处中文半角冒号、括号、空格及未译标签），统一术语（「额度」「封禁」「分组」「密钥」「告警」「身份验证器」等）。
  - **前端多语言字典（`web/src/i18n/locales/{en,zh}/*.json`）**：逐条校对全部 28 个功能分区共 4,494 项中英文文案并结合组件调用点验证，修复多处误译、逻辑/边界偏差与拼接错误（如动态倍率创建提示误译为「创建时间」、7 天星期误译为 `Weekdays`、分页/日期筛选共用键「本月获得」、两步验证步骤拼接「共 3 个」、模型详情代码提示重复「替换」、自动分组与预消耗额度描述与代码逻辑不符、`less than N` 与 Zod `.max(N)` 闭区间边界偏差、普通文本中裸露 Markdown 反引号等），统一多密钥轮询（`Round-robin`）、重试次数（`Retry Count`）、定制音色、数据看板、许可协议等中英文领域术语，并将 `Chat Completions`、`Secret Key` 纳入 `sync-i18n.mjs` 专有名词白名单。
- **全量国际化（i18n）翻译核查、术语统一与前后端本地化完善**：
  - **后端接口本地化（`internal/i18n` 与控制层/领域层）**：补全审计模块名称、用户分组（`auto` 倍率及内置 `default` / `vip` 描述）、自助日志过滤拒签与详情开关提示、每日签到及 Turnstile 校验、工单管理全流程、`db_migrate` 数据库迁移任务日志与错误、预置模型信息及模块禁用提示等随 `Accept-Language` 本地化；规范 `*i18n.Error` 传递与 `ResolveContextError` 映射，统一 `zh.yaml` / `en.yaml` 中英文文案及标点排版。
  - **前端多语言文案与术语规范（`web/src/i18n`）**：全面校对并润色 14 个命名空间的 `en/*.json` 与 `zh/*.json` 译文，统一中文界面术语（「渠道」「邮箱」「数据看板」「额度」「划转」「封禁」「兑换码」「定制音色」「请求头」「告警」「倍率」「分组」「密钥」「撤销」）及全角标点/盘古之白，保留技术专有名词与渠道原名（`API Key`、`Playground`、`Passkey`、`Access Token`、`Base URL`、`Site Key`、`Webhook` 等），并清理 `static-keys.ts` 中的重复及失效键引用。

### Fixed

- **多个请求同时首次保存同一配置项时不再报重复键**：系统配置的保存按键 Upsert 写入，没有这一行时插入，已有这一行时只改写取值；并发的写入在六个数据库上都成功，最终保存的是最后完成的那次写入的取值。
- **脱敏后的地址每次输出一致**：地址里的查询参数按参数名排序输出，此前同一地址每次脱敏后的参数顺序可能不同。
- **达梦上渠道选择、启用模型列表与模型的绑定渠道查询报错**：达梦把 `model` 当作保留字，渠道能力表与模型绑定渠道查询里直接写出的列名被拒绝（`-2007` 语法分析出错），表现为选不到渠道、启用模型列表为空、模型详情里的绑定渠道缺失；这些查询里的列名改由各数据库的方言引用。
- **令牌列表按分组筛选时搜索失败**：`GET /api/token/search` 带分组筛选时，条件里的列名 `group` 是保留字且没有按数据库引用，六个数据库上都报语法错误，接口回应「数据库错误，请稍后重试」；现在列名由句柄所连数据库的方言引用，按分组筛选的结果正确。
- **开启内存缓存时，不在内存渠道缓存里的渠道不会被自动禁用或自动启用**：渠道还不在内存渠道缓存里时（如缓存重建失败后新建的渠道），请求出错或额度用尽后的自动禁用、渠道测试通过后的自动启用直接跳过，渠道状态保持不变；现在照常写入渠道状态，并让渠道能力的启用状态与之一致。
- **开启内存渠道缓存时渠道所属的分组没有能力行会崩溃**：重建渠道缓存时按能力表里的分组建立映射，渠道所属的分组在能力表里没有记录时进程以 panic 终止；现在按渠道自己的分组建立映射，这类渠道照常进入缓存。
- **删除已禁用渠道后留下渠道能力行**：删除全部已禁用渠道时只删除渠道行，这些渠道的能力行留在表里成为孤儿行；删除渠道、批量删除渠道与删除全部已禁用渠道时，能力行都与渠道行在同一事务里一并删除。
- **通过 GitHub 或 Linux.do 登录注册时带邀请码不记录邀请人**：经第三方登录建号时用户行不写入邀请人，带邀请码注册的新用户在用户管理里显示为没有邀请人；现在与密码注册相同，用户行按邀请码记录邀请人。
- **达梦上保存个人资料与管理员编辑用户失败**：更新用户时主键出现在写入列里，达梦以「试图修改自增列」（`-2664`）拒绝，个人资料保存与拉黑用户都不生效；更新时主键只作为定位条件。
- **MySQL 上 Passkey 登录无法完成**：登录成功后更新凭据时把零值的登记时间写入库，MySQL 以 `Error 1292` 拒绝（SQLite 上登记时间被写成 0001-01-01）；更新凭据时登记时间与设备名沿用原记录。
- **金仓上渠道的 JSON 列不转换为文本**：金仓把 `json` 列存成 `jsonb`，启动迁移探测列类型时只识别 `json`，渠道表的 JSON 列一列都不转换；类型名带 `json` 的列都按文本转换。
- **openGauss 与金仓上数据看板重新计算与排行榜分桶查询失败**：时间分桶表达式带 `FLOOR` 时这两库返回浮点数，读成整数时报类型转换错误；时间分桶改由数据层句柄的 `TimeBucket` 按各方言取整，结果直接读成整数。
- **SQLite 上写入遇到锁时过早失败**：连接串里的忙等上限驱动不识别，实际只等 5 秒；读后写事务在升级写锁时不经忙等直接报 `database is locked`。SQLite 连接的忙等上限 30 秒生效、事务在开始时取写锁，`SQLITE_PATH` 带非空的 `_time_format` 时拒绝启动；用户、充值记录与兑换码的列表查询不再包在事务里，读取不占用写锁。
- **SQLite 上签到可能留下记录而额度未到账**：签到在 SQLite 上不经事务写入，额度发放失败且补偿删除也失败时，用户当天被判定为已签到却没有拿到额度；签到记录与额度发放在同一事务里写入，六个数据库走同一路径，并发重复签到回「今日已签到」。
- **MySQL 上取值没有变化的更新被当成未命中**：驱动默认按实际变化的行数回报影响行数，重复保存相同的用户设置会提示更新失败，额度为 0 时扣减会误报额度不足；MySQL 连接固定按条件命中的行数回报，与其余数据库一致。
- **MySQL 与达梦上存量邮箱归一回填不完整**：回填依赖数据库区分大小写地比较邮箱，这两库比较字符串不区分大小写，仅大小写不同的邮箱全部漏掉（实测 1003 行只更新 1 行）；归一改在程序内比较、按主键分批只写回有变化的行，回填标记升到 v2，升级后首次启动会对全部用户（含已注销）的邮箱再归一一次。
- **MySQL 与达梦上倍率与价格配置启动后不生效**：2024-03-23 之前建库的实例上，在用的倍率与价格配置行以小写键名 `modelPrice`、`modelRatio` 存放，加载配置时按规范键匹配不上；启动时把这一行归到规范键，规范键的行已存在时删除旧写法的那一行。
- **按范围清理数据时分批不生效**：SQLite、PostgreSQL、openGauss 与金仓会忽略删除语句的条数上限，一条语句就删光范围内的全部行，只有 MySQL 与达梦按批删除；日志、数据看板聚合数据、过期媒体、审计日志、无效兑换码、性能指标与过期试听记录的清理统一按主键分批、各批各自提交，按时间范围删除日志、聚合数据与媒体记录时上下界都为空直接拒绝。
- **性能指标并发落库时计数丢失或报错**：多次落库同时发现指标桶不存在而各自插入，撞上唯一键（六个库分别报重复键错误），先查后写的两步在 SQLite 上并发时还会报 `database is locked`、在 MySQL 默认隔离级别下死锁；每个指标桶在同一事务里按「已存在则累加、不存在则插入」落库，插入撞唯一键时另起一轮。
- **数据库迁移拷贝时改写原值**：拷贝会把带默认值的零值字段写成默认值（如停用标记变成启用、过期时间 0 变成 -1）、零值时间写成当前时间、NULL 写成空串或 0，令牌、用户、兑换码与充值订单表会因唯一索引上的空串冲突整表失败，复合主键的渠道能力表在 PostgreSQL 上报错、在 SQLite 上只拷出首批，日志表在 SQLite 上因绑定参数过多失败；拷贝改为按原值逐批写入并保留 NULL，拷贝清单补上 `login_encryption_keys` 与 `perf_metrics`，每张表拷贝后比对源库与目标库的行数，不一致时任务失败。
- **PostgreSQL 与达梦上预填充分组表迁移失败**：`prefill_groups` 的 JSON 值按字节串绑定，这两库不接受（`22P02` / `-3105`）；改以 JSON 文本绑定。
- **新建停用的动态倍率规则被存成启用**：创建规则时停用状态被字段的默认值覆盖；规则的启用状态等取值按提交的值落库。
- **邮箱验证码发送限流的计数可能一直不过期**：Redis 模式下计数与生存期分两步写入，生存期没有写上时该地址会一直被限流；邮箱验证限流改用与其它 IP 级限流相同的滑动窗口，超限回应统一为 429、空响应体与 `Retry-After: 30`，Redis 出错时回 500。
- **SQLite 上删除旧列后索引缺失**：下线功能的旧列在自动建表之后才删除，SQLite 删列会重建表并丢掉该表的全部索引（如 `username`、`access_token`、`aff_code` 的唯一索引），要到下一次启动才重建；旧列清理提前到自动建表之前。
- **SQLite 上旧版唯一索引未被清理**：`passkey_credentials.user_id` 上的旧唯一索引让一个用户只能登记一把 Passkey，预填充分组、模型与供应商表上的旧唯一索引会让已删除的记录继续占着名字，启动时的自动迁移在 SQLite 上不清理它们；旧索引清理在 PostgreSQL 系与 SQLite 上执行同一份清单，现行索引命名为 `idx_passkey_credentials_by_user`。已知限制：达梦的存量实例如仍带有旧版唯一索引，启动时自动迁移仍会失败；MySQL 与达梦上改名前的旧索引会留在存量实例上，不影响功能。
- **Passkey 与两步验证入口不再把数据库错误当成「没有凭据」**：设置两步验证与注册 Passkey 前的安全验证，在读取已有 Passkey 凭据出错时被当成「没有 Passkey」而放行；现在回数据库错误，只有确实没有凭据时才免于安全验证。
- **读取用户失败后不再继续执行删除**：注销账户与 `POST /api/user/manage` 在读取用户出错时回数据库错误，不再拿着空的用户资料继续（会跳过「超级管理员不可删除」的判断）；管理接口的 `delete` 操作在删除成功后回成功并记审计日志。
- **占用检查与业务查询不再把数据库错误当成查询结果**：邮箱、用户名、GitHub 与 Linux.do 账号的占用检查出错时回数据库错误，不再当成未占用而继续建号、绑定或发送验证邮件；兑换码兑换、充值订单处理与签到统计在查询出错时回数据库错误。
- **系统设置保存时校验控制台配置**：`PUT /api/option/` 对控制台配置的校验写在已不再使用的旧键名上，`console_setting.api_info`、`console_setting.announcements`、`console_setting.faq`、`console_setting.uptime_kuma_groups` 与 `console_setting.usage_log_fields` 的不合法取值都会被放行；校验改为针对这些在用的配置项。接口地址的配色同时接受调色板内的名称（新增 `slate`）或十六进制色值。
- **迁移旧控制台配置的结果可被读取**：`POST /api/option/migrate_console_setting` 把迁移结果写到已无人读取的 `console.*` 键，同时清空旧键；迁移结果写入控制台内容设置页使用的 `console_setting.*`，旧值不是要求的 JSON 形态时不写入并回「更新失败」，迁入监控分组后刷新 Uptime Kuma 状态缓存，有旧键被迁移时记审计日志。
- **定价缓存并发重新加载时的数据竞争**：并发重新加载会同时改写缓存各项，竞争检测器报数据竞争；缓存各项由一把读写锁保护，全部读取成功后整体替换。导出模型请求限流分组时同样改用写锁。
- **工单的加锁读取补上行锁**：按工单读取并加锁的查询没有真正锁住行，两个事务可以同时读到同一张工单并互相覆盖；读取时持有行锁直到事务结束。
- **弹窗与确认框的间距统一（#255）**：对话框的间距、宽度与滚动改由原语统一约定（`web/src/components/ui/dialog.tsx`）——四周与各段之间 16px、标题与说明 8px，`AlertDialog` 与 `Dialog` 同宽同间距；新增 `DialogBody`，内容超高时只滚动正文，标题与页脚保持不动；各业务弹窗只按需覆盖宽度，去掉各自调整留白、高度上限与内部滚动的类名，页脚统一为带分隔线的通栏，危险确认按钮统一为 `destructive`。
  - 设计规范同步：`DESIGN.md` 的组件表与「对话框」一节写入间距、宽度与滚动规则，`web/AGENTS.md` 指向该规则。
- **Redis 模式下隔了一段时间再访问域名返回 HTTP 429**：Redis 模式的限流计数改为按 Redis 服务端时钟计算的原子滑动窗口，各实例的时区与时钟不参与窗口判定，被拒的请求不写入记录、也不延长计数的生存期，计数在一个窗口内没有放行后到期清除；判定规则与内存模式一致（窗口内放行的记录数达到上限且最旧一条仍在窗口内才拒绝），模型请求限流的成功计数同样由这段脚本判定与记录。计数键改用 `rateLimit:v2:*`，与旧格式的计数互不读写，滚动更新期间新旧实例各自计数一个窗口时长（`internal/infra/cache/limiter/sliding_window.go`、`internal/httpapi/middleware/rate_limit.go`、`internal/httpapi/middleware/model_rate_limit.go`）。
  - **未匹配路径不再占用页面额度**：`/v1`、`/api`、`/assets`、`/static` 下未匹配的路径（未注册的接口、发版后已删除的分块等）改由与页面同额度的独立限流器计数，旧标签页或其他客户端访问不存在的路径后，页面与已注册的接口照常可用（`internal/httpapi/middleware/rate_limit.go`、`internal/httpapi/router/web_router.go`）。
  - **转发头被忽略时给出提示**：请求带着转发客户端 IP 的请求头、直连来源却不在 `TRUSTED_PROXIES` 里时，日志按来源地址每 10 分钟记录一条提示，写明命中的请求头，并说明该地址下的所有访客共用同一份额度、应把反向代理或 CDN 加入 `TRUSTED_PROXIES`（`internal/httpapi/middleware/forwarded_header_hint.go`、`internal/infra/security/trusted_proxies.go`、`internal/app/server.go`）。
  - Redis 模式的限流补充内嵌 Redis（`miniredis`）单元测试，覆盖窗口判定、并发、时区无关与页面 / 未匹配路径 / 构建产物分开计数（`internal/infra/cache/limiter/sliding_window_test.go`、`internal/httpapi/middleware/rate_limit_redis_test.go`）。
- **模型请求限流的「成功请求数」计数不准**：内存模式把失败的请求也计入这项额度；两种存储模式下成功记录都在请求处理完以后才写入，紧跟成功响应到来的请求与同时到达的并发请求会越过额度。现在两种存储模式按同一套规则、同一顺序判定，先成功请求数、再请求数：成功请求数在请求处理前占位，请求成功（状态码小于 400）后保留，失败则撤回，失败的请求不占这项额度；被拒的请求不延长窗口，也不占用「请求数」额度，「成功请求数」为 0 时同样不限制；处理中的请求计入窗口，同时在处理的请求与窗口内已成功的请求合计不超过设定值。内存限流器为此增加可了结的占位 `Reserve`，判定规则与 `Request` 及 Redis 滑动窗口脚本一致（`internal/common/rate_limit.go`、`internal/httpapi/middleware/model_rate_limit.go`、`internal/infra/cache/limiter`）。控制台「每个限制周期内最大成功请求数」字段的说明同步写明处理中的请求先占名额、失败后让出。
  - 模型请求限流补充两种存储模式判定一致的单元测试，覆盖处理中的请求占位、失败后退回，以及被请求数限额拒绝时退回；内存限流器补充占位、了结、与 `Request` 等价及并发使用的单元测试（`internal/httpapi/middleware/model_rate_limit_test.go`、`internal/httpapi/middleware/rate_limit_redis_test.go`、`internal/common/rate_limit_test.go`、`internal/infra/cache/limiter/sliding_window_test.go`）。
- **模型请求限流在 Redis 模式与内存模式下的请求数判定、被限流响应不一致**：启用 Redis 时，「每个限制周期内最大请求数」按令牌桶计算，空闲后可连续放行设定数量的请求，之后每个周期再补充同样数量的额度，一个周期内放行的请求数可达设定值的 2 倍，计数也不过期；内存模式按滑动窗口计算，同一串请求在两种存储模式下放行结果不同。Redis 模式的请求数改为与内存模式相同的滑动窗口：任一时刻往前一个限制周期内放行的请求数不超过设定值，启用 Redis 的部署升级后同一周期内的放行上限随之降为设定值；被拒的请求不计数、不延长窗口，计数在一个周期内没有放行后到期清除，与 IP 级、用户级限流共用同一段脚本；不再使用的令牌桶实现一并移除（`internal/httpapi/middleware/model_rate_limit.go`、`internal/infra/cache/limiter`）。
  - 被两项限额拒绝时，两种存储模式返回相同的 429 响应：响应体是说明命中哪一项限额的 OpenAI 风格错误，`Retry-After` 响应头给出完整的限制周期（秒）（`internal/httpapi/middleware/model_rate_limit.go`、`internal/httpapi/middleware/rate_limit.go`）。
  - 模型请求限流补充两种存储模式下请求数判定与 429 响应一致的单元测试，Redis 模式补充请求数的计数键与生存期、Redis 不可用时返回 500 的单元测试（`internal/httpapi/middleware/model_rate_limit_test.go`、`internal/httpapi/middleware/rate_limit_redis_test.go`）。
- **价格设置里看不到渠道刚加的模型**：进入过一次「价格设置」后，五分钟内再回到该页，模型列表沿用上一次缓存的启用模型，渠道上新加、尚未配价的模型要刷新整页才出现。启用模型列表改为每次进入页面都重新拉取；API 密钥与用户页面里由渠道、分组派生的模型和分组列表是同一种缓存方式，一并改为每次进入页面都重新拉取（`web/src/features/channels/hooks/use-enabled-models.ts`、`web/src/features/system-settings/models/model-ratio-visual-editor.tsx`、`web/src/features/keys`、`web/src/features/users`）。
- **离开页面时旧页面先被重新挂载一遍**：登录后页面的过渡容器以路由当前地址为 key，而地址在导航一开始就更新，旧页面要重挂载一次（挂载时的请求全部重发、进场动画重放）才切到新页面；会话已失效时这些重发的请求会连续提示「会话已过期」。容器的 key 改为已提交的页面路径，与新页面在同一帧更换（`web/src/components/page-transition.tsx`）。
- **两步验证登录后没有回到原本要去的页面**：登录页带着目标地址跳到验证码页时把地址丢了，验证通过后固定进入控制台。验证码页现在沿用登录页的 `redirect` 参数，验证通过和「重新登录」都回到目标页面（`web/src/features/auth`、`web/src/routes/(auth)/otp.tsx`）。
- **gpt-5.4 及之后型号的补全倍率表条目不生效**：补全倍率对 `gpt-5` 前缀的型号恒定按输入价的 8 倍推导并跳过倍率表，表中 `gpt-5.4-mini`、`gpt-5.4-nano`、`gpt-5.5-pro` 等型号写明的输出价不参与计费。现在表里有该型号的精确条目时以条目为准，没有条目时才按输入价的 8 倍推导（`internal/config/ratio/model_ratio.go`）。
- **发版后旧标签页进入新页面直接显示 500**：内嵌 `dist` 中不存在的构建产物路径（`/static/*`）不再回退为首页 HTML，改为返回 JSON 404；旧标签页请求已删除的分块时由前端据此在同一标签页内自动刷新拉取新版本，刷新生效前不显示错误内容，也不再把首页 HTML 当脚本执行后报错。不回退为前端页面的路径（`/v1`、`/api`、`/assets`、`/static`）的 JSON 404 统一声明 `Cache-Control: no-store`，避免发版切换期间的 404 被浏览器或中间缓存留存（`internal/httpapi/router/web_router.go`、`web/src/features/errors/general-error.tsx`）。
- **接口返回 500 后页面一直停留在 500 错误页**：接口 500 不再把地址栏替换为 `/500` 路由，改为停留在当前页面并提示；刷新即重新加载当前地址，后端恢复后可以直接回来（`web/src/main.tsx`）。
- **密钥用量查询与登录共用关键限流额度**：凭 API Key 匿名查询用量与日志的接口（`/api/usage/token/`、`/api/log/token*`）改由独立的限流器计数，默认每 IP 180 秒 60 次，新增 `API_KEY_QUERY_RATE_LIMIT_ENABLE`、`API_KEY_QUERY_RATE_LIMIT`、`API_KEY_QUERY_RATE_LIMIT_DURATION`；查询密钥不再占用登录、注册等关键操作的额度，也不会连带把登录拒掉（`internal/httpapi/middleware/rate_limit.go`、`internal/httpapi/router/api_router.go`、`internal/app/env.go`、`internal/common/constants.go`）。
- **接口 429 被当作普通失败处理**：查询遇到 429 不再自动重试（401、403、429 均直接失败）；会话验证遇到 429、5xx 或网络错误时保留登录态并按状态码进入错误边界，只有服务端明确返回 401 才清除登录态并跳转登录页；接口 429 的提示统一为「请求过于频繁，请稍候再试。」，密钥用量查询页遇到 429 不再误报为网络错误（`web/src/lib/request-error.ts`、`web/src/routes/_authenticated/route.tsx`、`web/src/lib/api.ts`、`web/src/lib/handle-server-error.ts`、`web/src/features/key-query/api.ts`）。
- **模型广场模型详情页签顺序（#458）**：模型详情页与模型列表右侧详情抽屉的页签统一按「概览、性能、API」排列（`web/src/features/pricing/components/model-details.tsx`）。
- **控制台页面刷新返回 HTTP 429**：全局 Web 限流按 IP 只计页面与未匹配路径的请求，前端构建产物（入口脚本、懒加载分块等）不再占用页面额度，避免连续刷新或浏览较多页面后静态资源被限流、分块加载失败。
  - 前端构建产物改由独立的静态限流器计数：`GLOBAL_STATIC_RATE_LIMIT_ENABLE`（默认关闭，关闭时构建产物不限流）、`GLOBAL_STATIC_RATE_LIMIT`（默认 1000）、`GLOBAL_STATIC_RATE_LIMIT_DURATION`（默认 180）；Web 限流与静态资源服务显式挂在 SPA 回退链上，不涉及 API 与 Relay 路由（`internal/httpapi/middleware/rate_limit.go`、`internal/httpapi/router/web_router.go`、`internal/app/env.go`）。
  - IP 级与用户级限流器（全局 API / Web / 静态 / 关键操作 / 搜索等）拒绝响应附带 `Retry-After` 响应头，取完整窗口时长；邮箱验证频控不受影响（`internal/httpapi/middleware/rate_limit.go`）。
  - 错误页遇到路由分块加载失败时在同一标签页内自动刷新一次，再次失败停留在错误页；作为错误边界渲染时，状态码标题仅在错误携带真实 HTTP 状态码时展示，直接访问的 `/500` 页面仍固定显示 500（`web/src/features/errors/general-error.tsx`、`web/src/features/errors/lib/general-error.ts`）。
- **统一遗留品牌标识为 NookMux**：
  - 将 Bark 与 Gotify 通知请求的 `User-Agent` 统一为 `NookMux-Bark-Notify/1.0` 与 `NookMux-Gotify-Notify/1.0`（`internal/infra/notify/user_notify.go`），收口请求发送逻辑并补充单元测试。
  - 将日志文件落盘命名格式调整为 `nookmux-%s.log`（`internal/infra/log/logger.go`）并补充单元测试。
  - 将页面统计脚本注入注释更新为 `<!--Umami NookMux-->` 与 `<!--Google Analytics NookMux-->`（`internal/app/analytics.go`），同步更新单元测试。

- **前端运行时 i18n 键值透传、重复翻译与硬编码问题**：
  - 修复多模态文件列、数据库迁移状态、使用日志平台与任务状态、工单类型/错误提示、渠道类型与套餐额度弹窗（含补充 `xiaomi-coding-plan*` 分区及状态/MCP 工具映射）、货币标签、支付方式、模型元数据（分词器/协议/厂商显示名）、Passkey 与二步验证错误提示等将原始值或接口原文直接传入 `t(...)` 导致展示裸键值的问题。
  - 修复公开页眉导航、页脚备用列及 MiniMax 语音设置的 `t(t(...))` 重复翻译问题，重构渠道参数覆盖预设、系统设置校验（含 13 处 Zod 表单规则）、账号注销及兑换码批量删除弹窗中的文案拼接与半括号键，统一使用完整翻译键或 `<Trans />`。

### Removed

- **删除按数据库种类分支的全局旗标与预引用列名常量**：`internal/infra/db` 里标识当前数据库种类的进程级旗标、日志库种类的全局变量与整数除法是否截断的判定，以及 `internal/store/db` 里预先引用好的 `group`、`key` 列名变量及其初始化函数一并删除；数据库种类只由句柄的方言给出，保留字列名由句柄所连数据库的方言引用。
- **删除没有调用方的代码**：认证中间件 `PricingAuth`、`WssAuth` 与可选的安全验证中间件，安全验证的导出入口 `ClearSecureVerification` 与没有路由的 `PasskeyVerifyForSecure`，渠道轮询锁的清理函数，日志统计的 `SumUsedToken`，读取已下线绘图配置的 `GetMidjourney`，以及不再使用的存储层方法（`BumpAuthVersion`、`(*User).Delete`、`(*TwoFA).Update`、`UpsertPasskeyCredential`）。
- **删除不再使用的文案**：`user.register_failed`、`auth.email_rate_limit_wait`、`auth.email_rate_limit`、`passkey.update_failed`。

### Security

- **对照上游 47 项安全修复的全量安全加固**（审计结论：29 项存在同类缺
  陷已修复，12 项本项目已等效修复，3 项不适用）：
  - **会话与凭证**：用户表新增 `auth_version` 凭证版本列，改密、关闭
    2FA、管理员封禁/重置等凭证变更自增该值并使全部旧会话即时失效
    （等价分布式强制下线）；会话认证每请求按数据库最新值重校验角色/
    状态/分组并比对凭证版本；长期访问令牌不再授予管理面 API。
  - **敏感操作二次验证（scope 化窗口期证明）**：访问令牌生成、邮箱绑
    定、注销账号、开启 2FA、OAuth 绑定与管理员用户管理（创建/更新/
    删除/封禁/升降权/重置 Passkey/重置 2FA）均须先通过安全验证
    （2FA / Passkey / 原密码三选一），验证证明绑定会话与操作范围，作
    用域内 5 分钟窗口有效（cookie 会话无法服务端强制单次消费，窗口期
    语义与上游一致）；无二因子账户以原密码再认证为退路；前端敏感操作
    统一接入验证对话框。
  - **账户与邮箱**：邮箱统一规范化（去首尾空白 + 小写）贯穿注册、绑
    定、找回密码与 OAuth 合并；密码重置仅作用于唯一匹配账户（歧义或
    不存在一律拒绝）；自助改密强制校验原密码，无密码账户必须先经邮
    箱重置建立密码；注册与用户名更新拒绝空白与仿冒用户名；创建与更
    新用户校验角色白名单。
  - **删除与凭据生命周期**：硬删除用户改为事务内级联清除其令牌、
    Passkey、2FA 与备用码，杜绝 SQLite rowid 复用下的凭据继承；2FA
    状态查询失败按失败关闭；2FA 失败计数与备用码核销改为条件原子更
    新，并发下不可绕过锁定或重复核销。
  - **并发与数据完整性**：Redis 用户/令牌鉴权缓存新增 HMAC-SHA256 完
    整性签名（绑定键名、凭证版本与时效界；配额计数器除外），篡改条
    目读取即拒绝并回源修复（保留仍为整数的计数）；用户更新改用定向
    列更新与原子自增，杜绝陈旧快照覆盖配额/令牌/邀请统计；渠道状态
    保存改为多字段原子写。
  - **计费与额度**：额度换算全面饱和化（float/decimal → int32 钳制，
    NaN → 0），令牌计数非负钳制；充值上限改为按系统配额换算上限预校
    验，无法入账的订单在下单前拒绝。
  - **传输与解析防护**：登录密码支持 RSA-OAEP 传输加密（纵深防御，
    opt-in 环境变量 `PASSWORD_LOGIN_ENCRYPTION_ENABLED`，公钥经
    `GET /api/user/login/encryption-key` 下发，前端 WebCrypto 加密、
    HTTP 内网回退 node-forge）；zstd 解压施加窗口/内存/并发上限；各
    HTTP transport 的 TLS 配置相互隔离。
  - **信息泄露**：访问日志遮蔽查询串中的 `key` 等凭据参数与 OAuth 敏
    感路径；错误信息统一遮蔽上游地址/代理/IP 与 URL 内嵌凭据；用户日
    志详情按可见级别投影渠道字段；富文本与自定义 HTML 渲染经
    DOMPurify / rehype-sanitize 消毒。
  - **限流**：访问令牌生成、邀请划转、改密与管理员用户管理等敏感路由
    补齐关键级限流。
  - **依赖审计门禁回归无豁免基线**：braces 漏洞通告（GHSA-vfj7-8cjw-p6xm /
    CVE-2026-93687）经上游复核于 2026-10-23 撤销（非实际可利用漏洞），
    `bun audit` 不再报告该通告；据此移除 CI 与本地门禁中的通告级豁免及
    `braces@3.0.3` 深度防护补丁，审计步骤恢复为无豁免的
    `bun audit --audit-level=high`。

### Added

- **版本化迁移的执行器**：`internal/store/db/schema`（包名 `dbschema`）提供按版本号依次执行迁移的执行器——用系统表 `schema_migrations` 记录已应用的版本（主库与日志库两条轨道共用），迁移期间持有迁移锁（五个网络数据库用会话级咨询锁，SQLite 用显式的写事务），保活持锁连接并在结束后复原连接上的设置；SQL 脚本从调用方传入的文件系统读取，加载时核对脚本序列、模板写法的白名单与版本 2 起语句的可重复执行，脚本里的守卫函数 `hasTable`、`hasColumn`、`hasIndex`、`columnType` 按当前库或当前模式的元数据求值。全新库从版本 1 起执行，存量库只写版本表后执行其余版本，校验和、名称或版本号对不上时拒绝执行。尚未应用的版本由 `MissingVersions` 求出，从节点核对版本时用同一个函数求出程序里有而库里没有的版本；执行器在下发每条脚本语句之前把它交给 `Options.ObserveStatement`（带轨道、版本号、语句序号与语句文本），测试据此核对同一版本的第二次启动不再发出建表改表语句。
- **版本 1 初始建表脚本与结构核对用例**：`internal/store/db/schema/sql/` 按数据库种类与轨道存放版本 1 的建表脚本 `0001_init.sql`，内容是各个数据库在空库上首次启动时自动建表发出的建表与建索引语句原文（openGauss 与金仓沿用 `postgres` 目录；金仓只有主库轨道的脚本单独存放，因为 `stored_media.data` 的类型写法与 PostgreSQL 不同）；每个脚本的第一行是 `-- @rollback_safe true`，声明版本 1 只增加结构。脚本经 `go:embed` 编进程序，`.gitattributes` 约定 SQL 文件一律使用 LF 换行。`TestLiveInitScriptsBuildCanonicalStructure` 在六个数据库上先由启动迁移建出一个空库并读出结构，再在空库上逐条执行脚本，把表、列、索引与约束逐项比较。
- **冻结的模型结构与对账迁移**：`internal/store/db/migrate/frozenmodels` 存放阶段 2 发布时 25 个主库模型（含 `logs`）的结构副本，只含字段、GORM 标签、`TableName` 方法与模型用到的自定义类型（`ChannelInfo`、`JSONValue`、`LargeBlob` 与只被 `gorm:"-"` 字段引用的 `BoundChannel`），之后不随模型改动。`dbmigrate` 向执行器登记两条轨道的版本 2 `reconcile_legacy`（Go 实现的结构版本，只对存量库执行，声明 rollback_safe），把旧版本程序建出的库收敛到规范结构：主库轨道先处理旧表 `minimax_voices`（只有旧表时整表改名为 `voices`），再做 AutoMigrate 之前的结构处理（清理旧版唯一索引、把渠道的 JSON 列与 `tokens.model_limits` 改回 text、删除已下线 OAuth 的列与表和 `quota_data` 的旧列、达梦上归一布尔默认值），最后对冻结结构逐个模型执行 AutoMigrate，每个模型各自提交；日志库轨道做达梦布尔默认值归一，再对冻结的 `logs` 结构执行 AutoMigrate。存量库的结构处理就是对账迁移，主节点启动时经执行器执行它；删除旧索引用 `DROP INDEX IF EXISTS`（MySQL 先确认索引存在，再用 `ALTER TABLE … DROP INDEX`），不用迁移器的 `DropIndex`。真实库用例在六个数据库上核对：全新安装与带历史漂移的存量库升级之后的结构都与启动迁移建出的规范结构逐项一致，全新安装得到的库再对账一次结构不变，对账迁移中途失败之后重新执行、全新安装执行版本 1 到一半之后重新执行的结果都正确。
- **数据迁移改成数据版本**：七个带一次性标记的数据迁移（邮箱归一、令牌 key 补默认前缀、聊天广场数据清理、多模态转文本模式清理，以及日志的客户端请求头、客户端平台、渠道名快照三个回填）各自的迁移函数改成接收迁移执行器传入的上下文，只经上下文取句柄并按批提交，在 `internal/store/db/migrate` 登记为数据版本（主库轨道的版本 3 到 6、日志库轨道的版本 3 到 5），每个版本对应原来 `options` 表里的一个 `data_migration.*` 标记。主节点启动时经迁移执行器执行这些数据版本，存量库按 `data_migration.*` 旧标记记下其中已经做过的版本。七个迁移改为按主键区间遍历（每个区间 10,000 个主键），一条语句至多处理一个区间里的行；日志的渠道名快照回填由每个渠道一条更新语句改为按日志表的主键区间更新。
- **数据层依赖边界的守门测试**：`internal/store/storetest/boundary_test.go` 检查全仓的非测试代码——`internal/store` 之外不导入 GORM 与数据库驱动、不直接引用数据层句柄，资源包只经句柄访问数据库、SQL 只写六库通用的部分；每条规则配有合规与违规两组样例，`.golangci.yml` 的 depguard 是导入限制的第二道防线。
- **主库模型的结构对账用例**：`internal/store/db/migrate/schema_reconcile_test.go` 不连数据库，核对主库自动建表清单与跨库拷贝步骤一一对应，长文本与 JSON 列、字符串列的长度声明、`type` 标签取值与模型现状一致；`TestLiveInitDBColumnsMatchModels` 在六个数据库上核对启动迁移之后每个模型的每个字段都在库里对应一列。
- **SQL 语句快照测试**：`TestLiveSQLSnapshot` 把渠道选择、令牌鉴权、渠道列表、日志统计、用户与额度五组常用查询在当前数据库上发出的语句，与 `internal/store/storetest/testdata/snapshot/` 下按数据库存放的基线逐条比对，语句的条数、先后或文本变化时失败并给出逐行差异；有意改变查询之后设置 `NOOKMUX_TEST_RECORD_BASELINE=1` 重新录制基线。
- **主节点重启时第二次启动不发出 DDL 的用例**：`TestLiveInitDBSecondBootIssuesNoDDL` 在全新库与存量库上各启动一次，关闭连接模拟重启之后再次启动，断言执行器没有下发脚本语句、没有执行任何版本，启动发出的语句里没有 DDL。
- **六库实测底座**：新增脚本 `scripts/live-db-test.sh`，在 SQLite、MySQL、PostgreSQL、openGauss、金仓、达梦上各起一个测试进程运行真实数据库用例，`all` 模式要求六个库的连接信息齐全、缺失时按失败退出；配套新增真实库测试底座 `internal/store/storetest`（未指定数据库种类时相关用例自动跳过）、系统日志断言辅助 `internal/common/logtest` 与控制器的测试辅助包 `internal/httpapi/controller/testsupport`。本轮各项改动都配有单元测试，涉及数据库的另有在六个库上运行的用例。
- **CI 新增真实数据库测试作业 go-live-db**：每次推送在 SQLite、MySQL 8.4 与 PostgreSQL 17 上运行 `./internal/...` 的真实数据库用例（三种数据库是三个并行的作业，竞争检测只在 SQLite 上开启），Docker 发布与结果通知等待该作业。
- **存储层新增按主键分批删除与按原值写入的助手**：数据层句柄的 `DeleteBatch`、`DeleteInBatches` 方法让按范围的删除逐批执行，`CreateExact`、`CreateExactWithNulls` 方法让写入的零值、时间戳与 NULL 保持调用方给定的值；`dbstore.ErrNotFound` 用于区分「没有这条记录」与查询出错，`dbstore.IsUniqueViolation` 识别六个数据库上的唯一键冲突。
- **开发版镜像同步到 CNB 制品库**：dev 分支的 Docker 发布在多架构 manifest
  合并并签名后，按已签名的 manifest 摘要把镜像同步为 CNB 同名 Docker 制品库
  `docker.cnb.cool/nookmux/nookmux` 的 `dev` 标签，并核对两端摘要；推送前先
  删除 CNB 上 `dev` 以外的历史标签，制品库只保留这一个版本；删除、拷贝或核对
  失败即本次发布失败。同步结束后单独发送一张飞书卡片，结论取同步结果；发布
  卡片只反映镜像发布的结果，不等同步。所需密钥为仓库 Secrets 的
  `CNB_TOKEN`（CNB 访问令牌，授权范围 `registry-package` 与
  `registry-package-delete` 读写，令牌账号在该仓库为管理员及以上）。
- **模型性能指标（API 模型性能）**：新增按「模型 × 分组 × 时间桶」聚合的
  中继性能统计全链路。采样挂在中继请求边界（`Relay()` defer），每请求恰好
  一次、天然覆盖文本 / Claude / Gemini / 音频 / 实时 / 图像 / 嵌入 / 重排全
  部模态，多渠道重试不重复计数；成功侧输出 token 由各结算出口回填
  `RelayInfo` 快照。指标含端到端延迟、首字延迟（仅流式已发出首帧）、成功
  率与输出吞吐（tokens/生成阶段秒数）；成败口径排除业务拒绝（敏感词、额
  度不足、预扣失败、违规费）与本地校验失败，未知错误码按失败计入。数据
  走内存热桶 → 定时（默认 5 分钟）增量落库新表 `perf_metrics`（唯一键
  model+group+bucket_start，等值点查条件累加的六库兼容 upsert），支持保留
  期清理（默认 30 天，0=永久）与停机兜底落库。新增两个公开查询接口
  `GET /api/perf-metrics`（单模型：汇总 + 逐桶序列 + 各分组明细）与
  `GET /api/perf-metrics/summary`（全站汇总 + 各模型摘要，按请求量降序），
  公开性跟随头部分组模块开关（`perf_metrics`），仅暴露组倍率表内分组的
  数据。模型广场卡片底部性能徽章（延迟 / 吞吐 / 成功率三色信号）通电，
  模型详情新增「性能」页签（KPI 卡 + 各分组性能表 + 首字延迟与成功率趋
  势图）。配置项 `perf_metrics_setting.*`（启用开关、落库间隔、聚合桶粒
  度 minute/5min/hour、保留天数）进入运维设置分区，保存链路带范围校验。
- **模型广场分段计费的多分组展示**：上下文分段计费（`context_pricing`）
  模型在详情页完整展开——概览区新增基准分档价格表（不含分组倍率），「按
  分组定价」区每个可用分组一张分档卡（分组徽章 + 倍率，卡内 tier × 价格
  字段表按该组倍率计价），价格口径与列表一致（倍率 ×2 基价、按 token 单
  位与充值价换算）。列表与卡片视图新增分组价格联动：侧栏选中分组后，价
  格列 / 缓存价列 / 卡片价格（含分段与动态计费摘要）切换为该组倍率计价，
  未选中时维持可用分组最低倍率口径。分散在价格列与卡片中的三份
  格式化」重复实现收敛为共享工具
  （`lib/context-price.ts`）。卡片与表格行点击弹出右侧详情抽屉快速预
  览；卡片「详情」按钮与表格模型名列的全屏图标直达 `/pricing/<模型名>`
  全屏详情页（携带当前筛选参数，返回列表时自动恢复筛选状态）。
- **模型性能指标与分段计费的文档同步**（Mintlify 中英）：新增
  `GET /api/perf-metrics` 与 `GET /api/perf-metrics/summary` 端点参考页
  （查询参数、嵌套响应字段到逐桶序列与分组明细级、模块门控与错误口径；
  summary 无首字延迟字段已注明），docs.json 中英导航按字母序插入系统组；
  运维设置指南补「模型性能指标」条目（采样开关、落库间隔、聚合桶粒度
  与保留天数）；模型计费指南补性能徽章、「性能」页签与分组分档价格
  展示说明。
- **日志自动清理与 `quota_data` 清理范围**：日志维护设置新增「自动清理」，
  可配置数据最长保存时长与清理间隔（正整数数值 + 年/月/周/天单位，数值不做上限限制）。
  开启后由后台任务在服务器本地时区的自然边界时刻自动删除超期数据：每天为 00:00，
  每周对齐周一 00:00，每月对齐 1 日 00:00，每年对齐 1 月 1 日 00:00；等待期间修改
  间隔配置至多 10 分钟内切换到新时刻，清理按 `created_at` 截止删除，天然幂等。
  清理范围支持使用日志（`logs`）、数据看板用量聚合（`quota_data`）、存储图片、
  存储视频与审计日志五类目标，复用手动清理的分批删除实现；手动清理同步新增
  「数据看板统计」目标，删除后自动失效用户分析与排行榜缓存。配置持久化为
  `log_cleanup_setting.*` 系统设置（默认关闭，保留近两年、每周 00:00 清理
  `logs` 与 `quota_data`），写入路径校验正整数、单位枚举与目标白名单。
- **使用平台识别（Agent 客户端归因）**：通过 `User-Agent`、`HTTP-Referer`、
  `X-Title` 三个客户端请求头识别发起请求的 Agent 平台，首批支持
  Claude Code、Codex、OpenCode、Hermes Agent、DeepSeek Harness、OpenClaw、
  pi、New API（网关自报 UA 弱信号）与 Cherry Studio 九个平台，规则均经
  源码级核实并带防误报边界（如 `pi` 精确匹配不受 `pinecone/1.0` 干扰）。
  识别结果落库为 `logs.platform` 受控短枚举列，历史日志由一次性迁移
  （`data_migration.log_platform.v1.done` marker，id 游标分批）基于已回填的
  三头列自动识别回填。使用日志新增「平台」列（logo+文本、居中、溢出省略，
  列宽对齐渠道列）；`quota_data` 聚合维度加入平台（内存缓存、定时落盘与
  `POST /api/data/recalculate` 重算链路同步），排行榜页在市场份额上方新增
  「热门 Agent」卡片（平台堆叠柱状图 + 双列排行榜），`/api/rankings` 响应
  新增 `platforms` 与 `platforms_history` 字段；仪表台配置新增
  `rankings_platform_limit`（默认 10，范围 1-50）。已部署实例升级后，可对
  历史时间范围执行一次 `POST /api/data/recalculate` 让热门 Agent 图表覆盖
  存量流量。平台显示名与图标由前端统一映射（`@lobehub/icons`），后端仅
  下发平台 ID。
- **使用平台识别接口文档同步**（Mintlify 中英）：`GET /api/log` 与
  `GET /api/log/self` 响应示例与字段表新增 `platform`；`GET /api/rankings`
  响应新增 `platforms` 榜单与 `platforms_history` 时序结构的完整解析
  （含 `Others` 归并、环比省略语义）；`GET/PUT /api/dashboard/config` 与
  `POST /api/dashboard/config/reset` 补 `rankings_platform_limit`（默认 10、
  范围 1-50）；`POST /api/data/recalculate` 的聚合粒度说明补平台维度。
  全部字段对照后端源码核实。
- **使用平台识别新增 RikkaHub**：基于源码级核实的两条识别规则——UA 默认
  `RikkaHub-Android/{version}`（客户端 OkHttp 拦截器对全部出站请求注入，
  `rikkahub` 前缀锚定，兼容 `RikkaHub/{version}` 变体且不误报
  `rikkahubite/1.0` 之类近似前缀）与 Referer host `rikka-ai.com`（官方
  站点，OpenRouter 场景固定上报，用户亦可在提供商自定义头中显式配置）；
  `X-Title: RikkaHub` 按既有设计仅作弱佐证不参与判定。历史日志回填迁移
  marker 由 `data_migration.log_platform.v1.done` 升级为
  `data_migration.log_platform.v2.done`，已部署实例升级后启动时自动对
  `platform` 为空的存量行增量重跑识别（已识别行不受影响），无需人工干预。
- **使用平台识别扩展 Claude Desktop**：Claude Desktop（Electron）桌面端进程
  发起的请求，UA 形如
  `Mozilla/5.0 (<os>) AppleWebKit/537.36 (KHTML, like Gecko) Claude/{version} Chrome/{version} Electron/{version} Safari/537.36`，
  应用自报的 `Claude/{version}` 位于串中而非串首，现按空白分隔 token 对 '/'
  之前的 product 做精确匹配并归入 Claude Code（`claude-code`）；系统段与各段
  版本号随运行环境与发版变化，均不参与判定，`Claude-User` / `Claude-Web` 等
  product 不同的 UA 不受影响。历史日志回填迁移 marker 由
  `data_migration.log_platform.v2.done` 升级为
  `data_migration.log_platform.v3.done`，已部署实例升级后启动时自动对
  `platform` 为空的存量行增量重跑识别（已识别行不受影响）；「热门 Agent」
  图表如需覆盖存量 Claude Desktop 流量，对历史时间范围执行一次
  `POST /api/data/recalculate`。
- **使用平台识别新增 WorkBuddy**：WorkBuddy（腾讯云桌面 AI Agent）发起请求
  的 UA 形如 `WorkBuddy/{version} WorkBuddy/{version} CLI/{version}`（如
  `WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0`），串首 `workbuddy` 前缀
  锚定命中，大小写不敏感，且不误报 `workbuddyite/1.0` 之类近似前缀；
  `X-Title: WorkBuddy` 按既有设计仅作弱佐证不参与判定。历史日志回填迁移
  marker 由 `data_migration.log_platform.v3.done` 升级为
  `data_migration.log_platform.v4.done`，已部署实例升级后启动时自动对
  `platform` 为空的存量行增量重跑识别（已识别行不受影响），无需人工干预。
- **管理接口 API 参考文档全量补全**（Mintlify 中英）：管理接口下全部 137 个
  端点页面由「仅 URL 占位」补全为完整参考——含鉴权要求（以路由中间件为准）、
  cURL 请求示例、路径/查询/请求体参数（`ParamField`）与响应示例及字段
  （`ResponseField`）逐项解析；字段名、类型、必填与默认值均对照后端源码
  （绑定结构体、控制器响应组装）核实。回调类端点（Stripe Webhook、易支付
  notify）按实际返回纯状态码/纯文本如实记录；个别偏离「HTTP 200 + success
  包裹」约定的端点（`/api/usage/token/`、`/api/status/test` 等）亦逐一注明。
  同时新增 4 个此前缺失的密钥类端点页（`POST /api/token/batch/keys`、
  `POST|PUT /api/token/{id}/key`、`GET /api/redemption/{id}/key`），删除一页
  陈旧文档：`GET /api/user/groups` 路由已不存在于后端与前端（真实端点
  `GET /api/user/self/groups` 已有专属页面）。
- **管理接口 API 参考文档第二批扩容**（Mintlify 中英）：把此前未进入文档的
  15 个路由家族共 90 个端点补建为完整参考页（中英 180 份文件）——新增审计
  日志、消费日志（含 `TokenAuthReadOnly` 令牌直查日志）、仪表盘配置、动态
  倍率、定制音色、工单系统、媒体存储、性能运维、数据库迁移九个分组，并向
  渠道管理（Ollama 模型管理、GLM 套餐查询、上游供应商拉取、代理连通性
  测试）、系统设置（`json_map`/`json_array`/配置键值细粒度读写）、数据统计、
  系统、用户管理（签到、封禁、Passkey 更新）、充值六个现有分组追加页面。
  全部字段对照后端源码核验；工单端点的错误表按服务端实际统一映射
  （`MsgDatabaseError`）修正，SSE（`/api/channel/ollama/pull/stream`）、
  固定中文错误文案（`/api/log/self` 过滤拒绝）等特殊行为均如实注明。docs.json
  中英导航同步登记。
- **Stripe Webhook 密钥守卫回归测试**：为「未配置 `StripeWebhookSecret` 时
  webhook 直接 403 拒绝验签」的安全守卫补充 HTTP 层回归测试（对应
  928b28065 修复的空密钥伪造充值漏洞），同时钉住相邻边界——已配置密钥但
  无有效签名的请求返回 400，防止守卫在后续重构中被意外移除。
- **金仓 KingbaseES 数据库支持**：新增人大金仓 KingbaseES（Oracle 兼容模式）作为
  原生后端数据库（PG 兼容内核）。DSN 以 `kingbase://` 前缀识别（金仓官方 Gokb
  驱动原生支持的 URL scheme，口令按标准 URL 规则 percent-encode），连接层使用
  `godoes/gorm-kingbase` v1.11.0（内置金仓官方 Gokb 驱动，Migrator 基于
  pg_catalog / information_schema 探测表结构），SQL 方言行为归入 PostgreSQL 家族
  （双引号标识符、小写折叠）。
  - Oracle 模式的空字符串即 NULL 语义（GUC `ora_input_emptystr_isnull`）在连接层
    自动归一：连接建立时下发 `ora_input_emptystr_isnull=off` 启动参数（未携带或
    仅携带空值时补为 off，判定仅基于 DSN query 段），与
    SQLite/MySQL/PostgreSQL/openGauss/DM 的空串与 NULL 严格区分语义对齐，
    避免空串写入 NOT NULL 列失败与 `WHERE col = ''` 永远失配；DSN 显式携带
    on 类取值时连接期直接拒绝（GUC 名与 Gokb 参数解析均大小写不敏感、同名
    参数后值覆盖，重复携带与大小写变体同样命中拒绝或收敛为单值；DSN URL
    解析失败立即报错且不回显原文，不放行未归一化的连接）。
  - 实例要求：不得开启 `enable_ci`（实例级 initdb 选项，字符串比较大小写不敏感会使
    令牌密钥、用户名等等值比较跨大小写误匹配，连接时校验失败即拒绝启动）；未开启
    SSL 的实例 DSN 须显式 `sslmode=disable`（Gokb 默认 require 且无明文回退）。
  - 高并发部署建议：金仓默认 `max_connections=100`（实测 V9R2C016），主库与日志库
    两套连接池默认各 `SQL_MAX_OPEN_CONNS=1000`，须按实例会话上限调低，避免高峰
    FATAL 53300 耗尽会话（未显式设置时启动会对照实例会话上限输出告警）；Gokb
    默认路径每条带参 SQL 需两次往返且无语句缓存，生产部署建议开启
    `SQL_PREPARE_STMT=true` 并同步调大 `SQL_MAX_LIFETIME`（默认 60 秒的连接
    轮换会周期性清空语句缓存）。
  - 方言分支适配：用量排行时间分桶纳入 FLOOR 截断分支（金仓整数除法不截断）；
    跨库预迁移支持金仓与 MySQL/PostgreSQL/openGauss/DM/SQLite 互迁，同类型迁移
    支持 KingbaseES → KingbaseES（实例身份校验复用 pg_control_system 实例指纹，
    不含连接路径字段；迁移完成后自动重置目标自增序列）。
  - 安装向导数据库类型展示新增 `kingbase`（前端含数据库步骤部署前提提示与中英文文案）。

- **达梦 DM8 数据库支持**：新增达梦 DM8 作为原生后端数据库（Oracle 系内核，不依赖
  MySQL/Oracle 兼容模式）。DSN 以 `dm://` 前缀识别（达梦官方 Go 驱动原生支持的 URL
  scheme，口令按字面值写入且不得含 '?'，':'、'@' 可用，连接前对 DSN 口令做
  非法字符前置校验），连接层使用 `godoes/gorm-dameng`
  v0.7.2（GORM 的 OnConflict 由其 Create 回调翻译为 MERGE INTO，自增主键经 IDENTITY
  列自动回填，显式插值后计数器自动跟随、迁移后无需重置）。
  - 实例要求：以 CASE_SENSITIVE=N 初始化且运行于 COMPATIBLE_MODE=0（DM 原生
    模式，dm.ini 服务器参数；适配与实机验证均基于原生模式完成，两项均连接时校验，
    不满足即启动失败），业务账号授予 SELECT ANY DICTIONARY 权限（AutoMigrate
    依赖 SYS 系统视图探测表结构）；高并发部署建议按实例 dm.ini 的 MAX_SESSIONS
    调低 SQL_MAX_OPEN_CONNS（默认 1000，未显式设置时启动会对照实例会话上限输出
    告警），避免高峰耗尽会话。
  - 字符串列按 VARCHAR(n CHAR) 字符口径建列，与其他数据库的长度语义对齐，避免中文
    在字节口径下意外截断。
  - 方言分支适配：保留字列与渠道搜索/兑换码/充值单的列名引用在 DM 下走双引号；DM
    整数除法向零截断（原生模式实测），用量排行时间分桶沿用整除分支；跨库预迁移支持
    DM 与 MySQL/PostgreSQL/openGauss/SQLite 互迁，同类型迁移支持 DM → DM（含实例
    身份校验，基于 V$INSTANCE 实例指纹）；目标库写入按批包裹事务，钉定达梦
    IDENTITY_INSERT 的会话粘性并获得批级原子回滚。
  - 安装向导数据库类型展示新增 `dameng`（前端含 DM 检测提示与中英文文案）。

- **openGauss 数据库支持**：新增 openGauss 7.0 作为原生后端数据库。DSN 以
  `opengauss://` 前缀识别（openGauss 官方 Go connector 原生支持的 URL scheme），
  连接层使用 `gitcode.com/opengauss/openGauss-connector-go-pq`（openGauss 私有
  sha256 认证协议与 pgx/libpq 不兼容，无法复用 PostgreSQL 驱动），SQL 方言复用
  GORM postgres 方言（PG 兼容内核）。目标库需以 `DBCOMPATIBILITY='PG'` 创建。
  - 迁移链路同步适配：预迁移支持 MySQL/PostgreSQL/SQLite ↔ openGauss 方向，
    同类型迁移支持 openGauss → openGauss（含实例身份校验与自增序列修复，
    openGauss 序列 `pg_class.relkind` 为 `'z'`）。
  - openGauss 整数除法返回 double precision（不截断），用量排行的时间分桶表达式按
    数据库类型自动切换 FLOOR 截断。
  - 安装向导数据库类型展示新增 `opengauss`。

- **密钥前缀自定义**：新增系统配置「密钥前缀」（站点与品牌 → 系统信息，配置键
  `general_setting.token_key_prefix`，默认 `sk-`），支持设置为 `自定义-`、`sk-自定义-`
  等以 `-` 结尾的前缀，仅影响之后新建的令牌密钥。（[#294](https://github.com/NookMux/NookMux/issues/294)）
  - 令牌密钥统一以「完整密钥」（密钥前缀 + 48 位随机串）形态存入数据库，`tokens.key`
    列宽由 `char(48)` 扩展为 `varchar(64)`。
  - 一次性数据迁移自动为历史无前缀密钥补默认前缀 `sk-`（幂等，基于 options 表迁移标记）。
  - 鉴权、搜索、展示与复制全部直接使用完整密钥，前端不再拼接 `sk-` 前缀。
  - 密钥查询页的密钥格式校验放宽为自定义前缀形态。

- **模型定价可视化编辑器支持导入内置价格**：「系统设置 → 计费与支付 → 模型定价」右侧
  价格设置卡片的模型名右侧新增「导入内置价格」按钮，一键把当前模型在随版本发布的
  内置定价表中的原始条目（按次价格、输入/补全/缓存读写/音频倍率、上下文阶梯定价）
  填入表单并替换该模型的现有条目，计费类型（按请求 / 按 Token / 阶梯计费）随之
  自动选中，保存后生效；模型在内置定价表中没有可计费条目时明确提示且表单保持不变。
  模型名匹配规则与运行时计费取价一致（思考预算与 gizmo 通配，缓存倍率按原始名称
  匹配）。新增仅超级管理员可访问的只读接口
  `GET /api/option/builtin_model_pricing?model=<模型名>`。Mintlify 中英文档同步
  新增该接口的参考页并登记导航，API 契约页与「价格倍率」指南补充「导入内置
  价格」说明。

### Fixed

- **列表页表格统一化（#444）**：`DataTablePage` 升级为整页固定高度容器——
  根节点 `h-full` 填满 `SectionPageLayout.Content`，页面高度不再随数据条数
  伸缩；表格区 `flex-1` 顶到底部固定分页栏，数据超出时在表格容器内部滚动；
  表头内置 `sticky top-0`（`Table` 原语新增 `containerClassName` 以打通滚动
  容器，原实现 sticky 相对不滚动的包装层导致固定失效），筛选区与统计区固定
  不随滚动移动，移动端卡片列表同步在固定高度内滚动。同步迁移工单页
  （`features/tickets/`）与密钥用量查询页（`features/key-query/`）到手拼
  Card+Table 之外的统一 `DataTablePage` 容器，并清理各列表页冗余的
  `tableClassName` / `tableHeaderClassName` sticky 传参。
- **使用日志「Token」列标签显示为裸 i18n 键修复**：`prompt_tokens` 列的
  `meta.label` 未包 `t()`，而移动端卡片视图与列显隐菜单直接渲染该字符串，
  界面显示 `rankings.fields.tokens` 而非「Token」/「Tokens」；现按列定义
  约定传入 `t()` 翻译值，与同文件其余列一致。
- **react / react-dom 版本错配导致前端整体白屏修复**：dependabot 升级
  （c8bc34c24）将 `react` 升至 19.3.1 但未联动 `react-dom`（仍 19.2.7），
  React 19 要求两者严格同版本，运行时抛 Minified React error #527、SPA 无法
  挂载（任意页面空白）。`react-dom` 联动升级至 19.3.1（`@types/react-dom`
  至 19.3.0），浏览器实测登录、数据看板、系统设置全部恢复正常渲染。
- **仪表台配置「刷新间隔 / 数据限制」分区渲染崩溃修复**：两个分区的表单控件
  渲染在 `<Form>` Provider 之外，`FormItem` 调用 `useFormContext()` 得到 null
  抛出 `Cannot destructure property 'getFieldState'` TypeError，点击标签即被
  路由错误边界带入 `/500` 错误页。现按设置页标准结构补上 `<Form {...form}>`
  包裹层，两分区恢复正常渲染与保存。
- **模型定价编辑器清空价格不再丢失计费类型**：可视化编辑器中清空「按次
  收费」或「按量计费」的价格输入框时，此前会从 JSON 配置中删除该模型条目，
  已选择的计费类型随之回退为「未配置」；现改为写入 0（语义等价未配置价格），
  计费类型不再随输入清空丢失。定价输入框中 0 统一显示为空白（由占位提示
  建议值），价格摘要等只读展示仍显示 `$0 / request`。
- **前端高危传递依赖漏洞治理**：`overrides` 将 `query-string` 钉至 9.5.1
  （依赖方 `@lobehub/ui` 约束 `^9.3.1` 内的修复版），其依赖
  `decode-uri-component` 随之解析至修复版 0.5.1，消除百分号编码二次复杂度
  替换 DoS 漏洞（GHSA-qr28-fpjm-wq7f）；`follow-redirects` 钉至 1.16.2，
  消除跨域敏感头丢弃与凭据跟随重定向漏洞（GHSA-mrwp-f3q8-3g9p）。
  `bun audit --audit-level=high` 高危告警清零，CI 与本地 pre-push 门禁
  恢复全绿。
- **钱包与个人资料页面宽度与其他页面不一致修复**：钱包页正文容器与个人资料
  页整页内容均额外套 `mx-auto max-w-7xl` 居中限宽，宽屏下明显窄于其他页面
  （`SectionPageLayout.Content` 等页面为全宽）；现移除两处限宽，页面内容
  与控制台其余页面宽度对齐。

### Changed

- **日志渠道名改为随日志持久化的快照**：消费/错误日志（含定制音色试听
  计费日志）写入时记录请求时刻的渠道名快照，管理端日志查询直接读取快照
  列，不再按渠道 ID 实时联查渠道表；渠道后续改名不影响历史日志展示，
  历史日志由启动迁移按现存渠道回填，已删除渠道的历史行为空串。

- **首页路由图交互精简与视觉更新**：移除首页 Hero 右侧悬浮翻转卡片与 API
  请求示例终端面板（`HubFlipCard`、`HeroTerminalDemo` 组件删除），路由拓扑
  图常驻展示并转为纯装饰（`HubDiagram` 交互 props 移除）；左侧模型图标列
  改为从下到上匀速无缝循环（20s/圈 linear，豁免系统「减少动态效果」设置
  常驻运行，单向滚动动画工具类收敛为 `animate-scroll-vertical`）；右侧开
  发者工具图标换为 ClaudeCode、Codex、Cursor、OpenCode、CodeBuddy 五席并
  等距重排（中间图标正对 hub 中线，扇出曲线补第五条紫罗兰色）；同步清理
  翻转交互相关 i18n 文案。
- **使用平台识别数据管道性能优化**：历史日志平台回填迁移由逐行 UPDATE 改为
  同批按平台分组批量更新（每组一条 `UPDATE ... WHERE id IN (...)`，单条
  上限 500 个 id，兼容 SQLite 绑定参数与 Oracle 系 IN 列表限制），百万级
  存量回填的数据库往返从每行一次降为每组一次；`quota_data` 新增
  `(user_id, model_name, platform, created_at)` 复合索引（`idx_qdt_dim_time`），
  把定时落盘 upsert 的全表扫描降为索引点查，落盘改为锁内换出快照、锁外
  执行数据库 I/O，不再长时间阻塞请求路径的缓存写入；
  `POST /api/data/recalculate` 重算的聚合以 SQL `GROUP BY` 下推日志库
  （小时分桶表达式按日志库方言自动选择 FLOOR/整除截断，日志库可与主库
  方言不同），内存占用从时间范围内的日志原始行数降为聚合结果行数，
  消除大时间范围重算的内存峰值风险。
- **仪表台配置全面接管数据看板（旧「数据看板」分区移除）**：控制台内容下
  「仪表台配置」成为数据看板行为的唯一配置入口——
  - 4 个刷新间隔接线生效：`quota_data_refresh_interval`（秒）控制 quota_data
    落库循环周期；`rankings_refresh_interval` 控制排行榜快照缓存 TTL；
    `user_analytics_refresh_interval` 控制用户分析聚合查询缓存（按查询时间
    窗口缓存，上限 32 窗口）；`uptime_kuma_refresh_interval` 控制运行状态
    监控拉取的快照缓存。间隔或监控分组配置变更后对应缓存立即失效。
  - 数据管道写入开关统一：quota_data / user_analytics / rankings 任一指标
    启用即维持 quota_data 写入管道（原 `DataExportEnabled` 语义），消费日志
    与用量统计的 quota_data 旁路写入、日志页统计捷径同步切换。
  - `default_time_range_days` 接线：数据看板未保存本地偏好的用户，默认查询
    窗口取服务端配置（经 `/api/status` 下发）。
  - 旧选项 `DataExportEnabled` / `DataExportInterval` / `DataExportDefaultTime`
    移除：启动时一次性迁移到 `dashboard_config`（已在新面板保存过的字段不被
    覆盖；`DataExportInterval` 分钟值映射为两个刷新间隔的秒值；图表时间粒度
    本就是浏览器本地偏好，无后继配置），迁移后删除旧行防止复活。
  - `/api/status` 字段 `enable_data_export` / `data_export_interval` /
    `data_export_default_time` 替换为 `dashboard_refresh_interval`（秒，
    数据看板页自动刷新依据）与 `dashboard_default_time_range_days`。
- **Stripe 支付合规升级与实付金额核对**：Stripe SDK 由 `stripe-go v81` 升级到
  `v87.0.0`（API 版本随之升至 `2026-09-30.endive`），Stripe 客户端从已弃用的
  全局 `stripe.Key` 模式迁移到 `stripe.NewClient` 实例（v2 调用风格，Checkout
  Session 创建带 `integration_identifier` 追踪标签）；Webhook 验签执行严格
  API 版本校验——Stripe 控制台创建 webhook 端点时必须选择 `2026-09-30.endive`，
  版本不匹配的事件直接拒绝（400），暴露端点配置漂移。Webhook 入账前新增实付
  金额核对——`实付金额 + 促销折扣 == 数量 × StripeUnitPrice × 币种倍率`
  （零小数币种按主单位核对），Stripe Price 单价与 `StripeUnitPrice` 配置漂移时
  订单拒绝入账并返回 5xx 触发 Stripe 重投告警，杜绝"实收≠入账"的静默资损窗口。
- **JSON 列持久化规范按数据形态二分**：`internal/store/AGENTS.md` 的多库兼容规范
  现规定——自由形态 JSON 文本（配置、运行时拼装键值等）统一 `gorm:"type:text"`；
  结构化 JSON 对象（Go 结构体或自定义类型整体序列化，如 `channels.channel_info`、
  `prefill_groups.items`）用 `gorm:"type:json"`。`JSON` 类型六库可用（MySQL /
  PostgreSQL / openGauss 原生支持，DM8 实测支持 JSON 列建表与读写，金仓底层按
  jsonb 处理，SQLite 宽松类型直接接收）；仍严禁 `JSONB` 等 PG 专有变体及其他
  缺乏跨库等价物的类型。
- **计费扣减改为同步条件 UPDATE（防并发透支）**：用户余额（`users.quota`）与
  令牌剩余额度（`tokens.remain_quota`）的扣减不再进入批量更新队列，改为
  `WHERE ... >= ?` 条件 UPDATE 原子扣减，余额不足时返回
  `ErrUserQuotaNotEnough` / `ErrTokenQuotaNotEnough` 且不落库，数据库层面杜绝
  高并发窗口内额度扣成负数（实测修复前限额 20000 的令牌 8 秒内可被扣穿至
  -20689）。批量更新机制（`BATCH_UPDATE_ENABLED`）此后仅承载统计型字段
  （用户/令牌/渠道已用额度、请求计数），开启批量不再依赖 Redis 部署形态；
  `IncreaseUserQuota` 移除已无意义的 `db` 强制同步参数，配额缓存（Redis）改为
  在落库成功后异步调整，失败路径不污染缓存。
- **结算失败升级为系统级告警**：计费结算（`SettleBilling`）失败意味着实际消费
  未能足额扣减、平台承担差额损失，由请求级日志升级为 `SysError` 结构化告警
  （含 userId/tokenId/channelId/quota），不再静默。

### Added

- **进程优雅停机**：HTTP Server 接管为 `http.Server` 生命周期，SIGINT/SIGTERM
  触发 15 秒优雅停机，停止接收新流量后调用 `FlushBatchUpdates` 把批量暂存的
  统计增量落库，消除退出时最多一个批量周期的数据丢失；启动时执行
  `CheckNegativeQuotaBalances` 扫描，暴露历史遗留或异常写入造成的负值余额
  存量（用户余额、令牌剩余额度、窗口/周期超用）。

- **智谱套餐模型消耗查询升级**：模型用量改接 token-usage 明细接口
  （`/api/monitor/token-usage/usage-detail`，`type=1&usageType=MODEL`，海内外
  上游域名沿用套餐区域划分），按时间范围自动返回小时/天粒度。渠道套餐弹窗的
  模型消耗图由多折线趋势图改为按模型堆叠的柱形图（缓存/未缓存/输出 Tokens），
  并新增缓存命中率、低峰期用量占比、Tokens 总数、日均 Tokens 四项汇总卡片
  （含环比趋势展示）。

- **依赖批量升级**：合并 dependabot 全量依赖更新。Go：`shopspring/decimal`
  1.6.0、`aws-sdk-go-v2/credentials` 1.20.9、`gin-contrib/cors` 1.7.9、
  `Calcium-Ion/go-epay` 0.0.5、`grafana/pyroscope-go` 1.4.3；web：`react`
  19.3.1 与 `@types/react` 19.3.0、`ai` 7.0.148、`i18next` 26.5.4、
  `react-day-picker` 10.0.2、`@tanstack/react-query-devtools` 5.104.5，并
  联动升级 `@tanstack/react-query` 至 5.104.5 以满足 devtools 的 peer 版本
  要求（TanStack 官方要求两者同版本）。

- **依赖批量升级**：合并 dependabot 全量依赖更新。Go：`tidwall/gjson`
  1.20.0、`gin-contrib/gzip` 1.2.9、`gin-contrib/static` 1.1.9、
  `golang.org/x/net` 0.62.0、`aws-sdk-go-v2/credentials` 1.20.13；web：
  `@rsbuild/core` 2.3.1、`@visactor/vchart` 2.2.1、`streamdown` 2.7.1、
  `zustand` 5.0.16、`@types/node` 26.6.6；CI：`docker/login-action` 4.8.0、
  `sigstore/cosign-installer` 4.1.3。

- **系统设置分区调整**：「默认折叠侧边栏」由 运维 → 系统行为 迁移至
  站点与品牌 → 侧边栏模块 顶部，作为切换即时保存的独立开关；运维下的
  「系统行为」分区更名为「自动重试」。

### Fixed

- **Stripe 无折扣事件 webhook panic 修复**：真实无折扣 Checkout 事件的
  `total_details` 缺失或为 null，stripe-go `GetObjectValue` 双层路径首键
  即 panic（Cannot descend into non-map non-slice object），webhook 返回
  500 触发 Stripe 无限重投、订单永远无法入账；改为 `amountDiscountOf`
  安全提取（缺失/null/非数字按零折扣参与金额核对，数字值正常核对）。
  已用本地 HMAC 签名请求对运行实例完成全链路联调验证：正常入账（订单
  pending→success、额度精确增加、stripe_customer 回写）、错误签名/篡改
  payload/过期时间戳 400 拒绝、重放幂等（额度不重复增加）、实付金额
  错配 500 拒绝入账、未知单号 200 终态跳过。
- **Stripe 支付链路错误处理与弹窗拦截**：创建充值订单前获取用户失败不再吞错
  （原 `user, _ :=` 在异常时直接空指针 panic），改为返回本地化错误提示
  （新增 `topup.get_user_failed` 文案）；前端 Stripe 支付改为在异步请求前同步
  预开支付窗口，规避 Safari 等浏览器对异步 `window.open` 的弹窗拦截，弹窗被
  拦截时降级为当前页跳转。
- **DM8 大文本列类型（跨库迁移矩阵）**：`options.value`、`channels.key/other/
  models/other_info/settings`、`logs.content/other` 此前未声明列类型，PG 系
  （PostgreSQL/openGauss/金仓）按方言默认建成无上限 TEXT，DM8 却按
  VARCHAR(8188 CHAR) 建列（8188 字符上限），向 DM8 预迁移时超过 8188 字符的
  option（如 ModelRatio 大型 JSON 配置）即报 `-6169 列长度超出定义` 失败。
  现统一显式声明 `gorm:"type:text"`，六库均为无长度上限的大文本语义。
- **同类型迁移的同库防护（PostgreSQL）**：连接标识此前把 `inet_server_addr()`/
  `inet_server_port()` 连接路径字段计入身份比较，同一实例经 127.0.0.1/::1/
  主机 IP 等不同地址连接会被误判为不同库，勾选覆盖目标库时可能清空正在服务的
  主库；unix socket 连接下身份探测还会因 NULL 扫描失败而阻断迁移。现身份仅由
  实例指纹（`pg_control_system().system_identifier`）+ 库名构成。
- **同类型迁移的同库防护（openGauss）**：实例指纹取自 postmaster 启动时刻，
  实例在校验窗口内重启/主备切换时前后指纹不一致，可能把同一库判为不同库而
  绕过覆盖拦截；同批编排同秒拉起的不同实例也可能指纹相同被误拦。现指纹
  附加 `inet_server_port()` 监听端口区分同秒实例，并在校验期间复检源库指纹，
  变化即中止迁移要求重试。
- **迁移目标库的遗留唯一约束清理**：预迁移/同类型迁移的目标库建表路径此前以
  当前源库的全局旗标门控清理逻辑，源为 PG 系而目标为 MySQL 时会对目标库执行
  PG 专有清理 SQL，源为 SQLite/MySQL 而目标为 PG 系时则漏清理；现按目标库
  方言（Dialector.Name）门控。
- **达梦 DSN 口令校验的切分规则**：校验器此前在含 query 的整串上定位 userinfo，
  query 值携带 '@' 的合法 DSN 会被误报"口令包含 '?'"拒绝；现与驱动 parseDSN
  对齐（先以最后一个 '?' 剥离 query，再按最后一个 '@' 切分 userinfo）。
- **金仓 DSN 空串语义守卫**：`ora_input_emptystr_isnull=on` 硬拒绝此前只匹配
  小写参数名的首个取值，GUC 名大小写不敏感与 Gokb 同名参数后值覆盖的语义可
  被大写键或重复携带绕过；URL 解析失败也会被静默跳过归一化与拒绝。现按
  大小写不敏感逐值检查全部取值，重复/大小写变体收敛为单一 off，解析失败
  立即报错且不回显 DSN 原文。
- **迁移链路连接资源**：迁移目标库连接此前不设连接池上限，可能叠加实例会话
  上限（金仓默认 max_connections=100、DM 受 MAX_SESSIONS 约束）挤占线上会话，
  现设固定上限；主库/日志库未显式设置 `SQL_MAX_OPEN_CONNS` 时，启动对照
  金仓/DM 实例会话上限输出告警。openGauss/金仓未显式设置 `SQL_PREPARE_STMT`
  时，启动输出语句缓存与 `SQL_MAX_LIFETIME` 的成对配置提示。
- **存储层去重**：预迁移目标库的 AutoMigrate 模型清单直接复用 `mainDBModels`
  单一清单（此前为逐项复制的第二份清单，漏同步会导致目标库静默少表丢数据）；
  预迁移与同类型迁移共用的 PostgreSQL 系序列重置实现合并为单一函数。
- **og-smoke 冒烟脚本**：DSN 解析失败的报错不再回显含口令的 URL 原文。
- **文档与文案同步**：docker-compose.yml 补齐 DM/金仓示例 DSN 与建库前提
  （含外部库主机名说明）；系统设置迁移能力文案（中英）补齐 DM/金仓的全部
  方向；安装向导达梦提示补充 COMPATIBLE_MODE=0 前提；Mintlify 中英文档的
  DM 口令规则与建库前提同步为终态口径。
- 恢复误删的 .github 工作流（CI、Docker 镜像发布、dependabot、飞书通知）。

### Security

- **og-smoke 独立模块依赖安全升级**：GitHub Dependabot 在默认分支报出的 20 条
  漏洞告警（8 critical / 5 high / 7 moderate）全部源于 scripts/og-smoke 的间接依赖
  golang.org/x/crypto 被 openGauss connector（openGauss-connector-go-pq v1.0.9）
  锁定在 2021-07 的 v0.0.0-20210711020723-a769d52b0f97，聚合了 2021–2026 年间
  x/crypto 的全部已知 CVE（CVE-2024-45337 ssh 未授权访问、CVE-2023-48795
  Terrapin、CVE-2021-43565、CVE-2022-27191 等）。显式升至与主模块一致的
  v0.58.0（连带 x/sync v0.24.0、x/text v0.43.0），合入 main 后 20 条告警全部关闭；
  官方 connector 的 SCRAM 认证路径与全部 17 项冒烟用例实测通过。同步补充
  og-smoke.sh 前置条件：openGauss 新库 public schema 归初始用户所有，须为
  连接用户执行 GRANT CREATE, USAGE ON SCHEMA public。
- **web 依赖安全升级**：修复 CI 依赖审计（`bun audit --audit-level=high`）报出的
  3 个 high 级漏洞：
  - `zod` < 4.6.6 校验超大受限集合可耗尽内存
    （GHSA-mrhx-c7xc-m3w5）：直接依赖升至 4.6.7 并经 overrides 全树锁定；
    `shadcn` CLI 升至 4.22.1，消除其依赖树中携带的 zod 3.x（3.x 无补丁版本）。
  - `undici` 7.18.0 ~ 7.30.0 因过多 content-encodings 触发未处理错误导致 DoS
    （GHSA-xjj6-f33q-929c）：overrides 由 7.29.1 升至 7.30.1。
  - `body-parser` 2.0.0 ~ 2.3.x 压缩请求体后尾随字节导致 DoS
    （GHSA-27r3-jxmh-p828）：overrides 锁定 2.4.0（express 传递依赖）。
