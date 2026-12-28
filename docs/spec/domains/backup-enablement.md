# 备份资产启用与运行时切换

本合同负责备份资产设置、自动盘点、运行时准入和失败补偿。使用说明见[备份与恢复](../../admin/backup-recovery.md)。资产检查本身不授予 Worker 发布或存储数据变更权限。

## 请求值与有效开启

- `backup_assets.enabled` 按 DB > env > default 解析，默认请求开启。保留已有显式关闭值。自动启用不得写入用户覆盖值。读取设置失败时不按默认开启推断授权。
- `FoundationService.FeatureEnabled()` 仅表示请求。`Runtime.FeatureLive()` 还检查完整盘点、配置、密钥、真实发布准入、启动恢复和失败围栏。核心就绪不证明资产服务可用。启动受阻时仍提供维护能力，保留允许的传统执行路径和受管历史保护。
- 新旧安装均不需要人工确认库存摘要。自动检查不得伪造确认。旧确认人和时间只作历史记录。未关联任务、命令任务及合法共享仓库按实际影响分类。切换会破坏可用旧备份时暂缓，在首个受保护链接生效前核对跨仓影响。
- 冷启动、重新检查和热切换统一使用运行时准入。进入受管模式前排空在途操作，重验配置和任务影响，完成发布及中断作业核对、内容、搜索和成功记录。不能在 settings mutation gate 内重读阻塞式配置。普通设置编辑保留实际模式。新清理认领还须在声明事务核对有效准入，已认领工作按原生命周期收尾。
- 任务页和系统概览的复查只读取任务及服务状态，不请求盘点。管理员在备份文件服务面板主动检查并应用更改前，须能看到可能恢复服务、关联已授权仓库和发送告警的影响。
- 持久化成功 callback 首次记录 `enablement_succeeded_at`。计算 passing readiness 必须通过 `MaterializeReadiness` 写 stored ready；DryRun persist 保持 unknown，不 stamp。门禁使用的 durable latch 必须由生产代码真实写入。

## 首次备份与接入

- 进入受管模式后，未关联的 Restic 任务必须具有管理员批准的准确范围，且当前执行快照、节点、目标、权限与之相符。仅在未产生受管历史、未曾关联且目标无冲突时允许首次备份；执行必须先以只读探测取得仓库不存在的退出码 10，成功初始化新仓库后立即复核授权并记录初始化返回的完整仓库 ID。每次写入前必须认证读取仓库配置，核对该 ID 和当前授权。失败或取消后，同一授权范围可凭已记录的准确仓库身份重试；身份不符或归属未知的已有仓库（包括别名）、认证失败及其他不确定结果不得通过首次备份路径写入。
- 已有受管历史时，未关联的本地 Rsync 首跑仅限能证明隔离的新目录。保持当前执行令牌，重验受保护位置及实际目录身份，不预先写入链接或可浏览点。不能解析既有保护位置、远端别名有歧义或目标已有历史时，维持原保护。关闭功能不解除历史约束。
- 后台关联核对当前管理员权限与成功执行证据。可变目标以最新代次为准，Rclone 还核对同一远端写入范围。失败或不确定的较新写入不能借用旧的成功记录。首次接入不追认历史快照，不启用版本化，不授予清理历史数据的权限。

## 库存、API 与 UI

- 配对 `000071` 包含 singleton `backup_asset_installations(slot=1)`、inventory runs、repository conflicts。readiness 闭合 `unknown|blocked|ready|acknowledged`；conflicts 闭合 `shared_restic_identity|task_repository_mismatch|capability_gap|command_unsupported`。fresh ack 字段 null；counts/task IDs 必须非空 valid JSON，repository ID 空或 32-hex、digest 空或 64-hex。
- DryRun 只分类 Task/link/非秘密身份/managed-history latch。共享 Restic 身份可合并 Repository，不合并所有权；command unsupported，未链接且无存储身份的文件任务 capability_gap，不能按 locator 当身份。run/conflicts 同事务，`ProviderMutationSurface=forbiddenGAMutations`，不可调用 import/rebuild/purge 或触碰 Provider bytes。
- Auth + `backup_repositories:manage` + admin 的 `/settings/backup-assets/ga/{inventory,readiness}` 提供主动检查和状态查询。确认入口退役。管理员仍可显式关闭、重新开启或重置为配置回退值。
- PUT、DELETE 回退及配置导入都重验启用条件。显式开启时在导入事务内核对最终分类和清单，变化返回 409 并回滚。仅修改任务和仓库的导入也要保护原有可用任务。补偿失败返回通用 500。
- schema 2 提供 `requested`、`source`、`state`、`capabilities`、`issues`、`last_checked_at`、`retrying` 和 `actions`。动作仅来自服务端。状态为 `disabled|checking|running|partial|blocked`。诊断包含统计、受影响任务 ID 和不透明仓库 ID，不公开路径、凭据、身份密钥、票据或证明。操作员与查看者不获得管理接口。
- 归档任务保留历史，不参与待关联分类。用户主动断开的来源不自动接管。索引状态、文件可访问性、备份执行和保留清理分开报告。后台合并变更通知，周期复核，失败后自动重试。盘点失败时旧报告不能继续授权。
- `optional_disabled` 列出配置明确未开启的恢复与导出能力。能力已请求但未就绪时，不能显示全部运行正常。可见页面在状态稳定时也定期重新核对。后台重试、手动检查在关停时一起取消并等待退出。
- 启动时仍有未结算的发布或中断执行时，保留维护入口并在后台重试。新清理认领从事务开始前持准入令牌至提交，已认领工作按原流程安全收尾。设置切换和失败补偿期间禁止关联提交。仓库列表和详情遵守有效准入，管理员修复关联也必须通过盘点与配置检查。
- 等待结算期间关闭再开启时，仅同步核对批次可使用本次前瞻配置，对已存在的未完成发布执行 `reconcile` 和 `manifest`。核对结束即撤销该权限。新备份、清理、用户读取仍取当前生效模式。手动连接在探测前和提交前发现服务已关闭时返回 503 `feature_disabled`。
- 已认证遗留 snapshot list/files/search/diff HTTP 始终 410，替代为 Catalog/Search；legacy restore 保留注册但要求 FeatureLive + Admin + step-up。关闭 feature 不使退役读 API 复活。
- 任务历史不提供调用退役 snapshot list/diff 的比较入口，仍保留运行历史、备份资产工作区、Search 与恢复深链。Catalog/Search 不承诺旧比较接口的等价替代；快照异常检测的后台能力不因移除该入口而退役。
- 退役 snapshot 读取不构造旧文件索引器，也不提供旧浏览/搜索/恢复弹窗或其专属前端 wrapper、文案；后端兼容 restore 仍按上述门禁保留。旧索引历史表、model 和已发布迁移保留，不因移除实现删除历史记录；后台 snapshot 差异历史与资产 Catalog/Search 不属于旧索引器的清理范围。
- GA composition 在 `backupasset/runtime`，不向 server main 复制编排。官方镜像仍 `linnea7171/xirang`；Worker 本地可选且未发布，不因 GA 增加 Worker 公共发布。

## 设置锁序、前瞻配置与工作所有权

- mutation owner 恰一次调用 `settings.Service.WithBackupAssetMutation(ctx, callback)`，从 supplied snapshot 得到完整、不可变 current/prospective bundle，再调 runtime。外部原子 reader 可用阻塞 `BackupAssetSettingsSnapshot`；内部 Content/Search/Overlay/Export/Recovery/admission/persist/compensation（含 disabled 组件）的前瞻配置必须使用 supplied bundle，不可重入 settings gate。
- legacy Foundation getter 逐项读取全部注册 Foundation keys，沿用 `GetEffective` 的缓存、DB > env > default 及读取错误回退语义，完整校验后再解析；不得遗漏 Search 等组后让校验器用静态默认替代真实值。它不是跨并发更新的原子快照，也不得增加 mutation gate 等待：持 gate 的 pending-audit flush、持 admission token 的 Provider/publication 最终审计仍会读取这些配置。原子快照、transition bundle 的既有所有权不变。
- 使用 `ContentConfigFromValues`、`SearchOverlayConfigFromValues`、`ExportConfigFromValues`、`RecoveryConfigFromValues`、`FoundationTransitionConfigFromValues`。缺项/非法 bundle 在副作用前失败。
- runtime 使用 `TransitionBackupAssetSettingsContext[WithRestore]`，persist/restore callback 接收 runtime context。`UpdateContext/UpdateWithTxContext/UpdateManyContext/DeleteContext/DeleteWithTxContext` 保持同一 context 进 GORM，不能内降级为 Background 或无 context adapter。
- 批量设置更新按键名顺序写入。设置 API 和配置导入的 persist 回调在事务提交后失效本进程内实际写入的设置缓存，再返回 runtime；补偿在其恢复事务提交后再次失效对应缓存。
- `Content.PrepareEnable` 接受显式 config；Search `PrepareWithConfig` 只校验 config/key、reconcile abandoned/overlay、list candidates，不同步 Build。候选 projection 归已有生命周期 worker 和 Search timeout，不继承 HTTP/settings deadline，不另起无 owner goroutine。
- hot enable 仅在 persist、durable stamp、Content ready 和全部 fallible stage 成功后 `TryWake`。容量一、非阻塞、合并；失败/补偿无 wake；cold startup 无额外 wake。wake dequeue 后重读 committed config，disabled 时不做 reconcile/list/Build。Run 前 wake 吸收，重复 wake 不并行 pass，shutdown cancel/join woken Build、gauge 0。
- 关闭备份资产全局开关后，受管恢复暂停新计划、授权和作业认领，保留既有作业的查询、取消和清理。管理员仍可管理恢复位置。内置扫描器较晚注册时，运行时完成首次安全核对后开放准入。之后一个节点离线只影响该节点的恢复检查，其他节点仍按各自的证据和权限判断。
- gate waiter canceled 时 callback 不进入；forward work 全用一个有界 operation context。返回前取消/join 自有异步工作。

## 精确回滚与失败围栏

- Settings API 的 Foundation 更新与重置在实际写入事务内核对前瞻配置所依赖的当前设置，并记录受影响的全部键，包括混合更新中的普通设置。记录提交前后的原始值、数据库时间戳和精确缺行。补偿在单独的写事务内核对所有受影响的键仍匹配提交结果后，才恢复全部原始状态并在提交后失效缓存。任一键不匹配则整批停止补偿，保留现有行并进入现有失败围栏。完整相同的行状态或再次缺行无法证明中间写入历史。
- PostgreSQL 只在读写上述设置记录的短事务内取得设置表写入锁，以 `READ COMMITTED` 在取得锁后读取。SQLite 先取得写入权再读。运行时准备和清理继续服从原有期限，数据库事务在返回运行时之前结束。提交结果无法确认时进入现有失败围栏。
- config import 的事务 commit 后安装 sealed undo journal；后续 runtime 故障按依赖逆序恢复完整 imported DB graph/关系与 settings，不能只有设置回滚。生产等价测试必须包含全部真实 callback/graph edge。
- 补偿可脱离 caller cancel，但所有 cleanup 共用从 bounded transition 预算保留的一个绝对 deadline，嵌套 restore 不重开 timeout。恢复前必须停止候选；无穷 detached cleanup 不可。
- `%w`/`errors.Join` 保留 context、primary 和 `ErrFeatureTransitionCompensation` identity。补偿失败或无法确认提交结果时，运行时关闭就绪状态，并拒绝新的受保护读取、发布令牌和设置切换。围栏持续到进程重启，既有令牌仍须完成释放。
- 错误、日志和响应只含结构化安全字段，不含 raw setting/root/secret/locator/credential/proof/ticket/Provider evidence。补偿失败返回通用 500，即使同时含有 GA 就绪错误。仅单独的已识别 GA 冲突返回 409。

## 迁移与观测

`000108` 记录安装首次使用自动管理保护的事实、管理员批准的关联范围及目标身份证据。撤销授权时，有目标证明的记录保留证明并将 `actor_id` 置零，不允许自动接入。管理员重新批准时，Rsync 按原目标路径保留待核验的目录证明，允许目录暂时离线。仅在物理目录一致时复用证明。探测前和提交前都要核对目录，目标不符时不得借旧成功记录接入。Restic 初始化证明仅限原授权范围，接入时核对原生仓库 ID。

关闭时允许对同一已验证且隔离的目录继续安全备份，不自动建立浏览关联，也不将这类任务报告为受阻。启动后即使总开关关闭，旧清理保护也适用。首次使用后拒绝直接 down 和先写 dirty 的降级。未使用时可回退。控制面恢复需同时保留配置、密钥和独立备份数据。

`000071` 的 ready/acknowledged、任意 conflict 或 success stamp 均拒 used-down；未知/blocked 且无冲突/stamp 的未使用盘点可 pristine down。既防 down-body，也在 `schema_migrations` 写 dirty/target 前拒绝，保留 clean version/schema/data；empty pristine down 移除表和 trigger。semantic PostgreSQL migration runner 必须覆盖真实测试，不能靠手写版本白名单。

`Dispatcher.BackupAssetSLORules()` 在启动读取 requested setting 决定规则集合；FeatureLive gauges 每次 door check 更新。requested true/live false 表示 pending enable，不自动等于 outage。Search 5xx/503 必须结合安全原因/审计失败日志解释，不能以 503 唯一归因。

## 回归证据

覆盖默认自动开启、明确关闭、历史清单变化、两种数据库的受阻启动和在线恢复、授权变化、跨仓冲突、导入回滚、精确清理、角色隔离、失败重试及真实业务能力。清单检查不得修改存储数据。

配置测试必须真实或证明与生产等价：完整默认/短时限组合、非法或空 Search 时限、同一 Foundation 实例观察已提交设置更新、真实 Runtime 构造；Content/Search deadlock subprocess watchdog、真实 pending terminal grant 审计 emitted/event、持 mutation gate 的 legacy callbacks、gate cancellation/高重复、各 stage failure（含 imported graph）精确恢复、mixed PUT old row/absence/timestamp/cache、错误 identity、deadline 与 sticky fence。config-aware transition 的 AST 回归按 `configAwareForbiddenSelectors` 检查指定入口及其可追踪委派，禁止 `FeatureEnabled`/`FeatureLive`、`ContentConfig`/`SearchConfig`/`SearchOverlayConfig`、`BackupAssetSettingsSnapshot`/`foundationValuesSnapshot`/`atomicFoundationValues`/`effectiveFoundationValues`/`config` selector；这不只是禁止阻塞 gate，也保护 supplied bundle 不被重新读取的配置替代。context 降级另有边界回归。blocked candidate 证明 enable 可先返回；failed stage 零 wake，committed disabled wake 零 backend call；race/repeat 全覆盖。

运行配对 `BackupAssetMigration071*`（ready/ack/conflict/stamp/pristine）、`scripts/check-backup-asset-migration.sh`、required PostgreSQL、Compose export 隔离与相关完整门禁。源码检查或缺 DSN skip 不能作为真实 gate 通过。
