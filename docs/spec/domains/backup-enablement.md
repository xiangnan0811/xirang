# 备份资产启用与运行时切换

本合同拥有 Foundation 设置、GA 库存/确认、运行时准入和失败补偿。使用说明见[备份与恢复](../../admin/backup-recovery.md)。它不授予 Worker 发布或 Provider 数据变更权限。

## 请求值与有效开启

- `backup_assets.enabled` CodeDefault 永远为 `false`，按 DB > env > default 解析。`FoundationService.FeatureEnabled()` 仅请求值；产品面注入 `Runtime.FeatureLive()`，即请求 true 且 `ga.EvaluateEnablement(snapshot)==nil`。readiness 异常失败关闭，blocked/ack-required 返回 `(false,nil)`。
- `AdmissionController.Initialize` 从 disabled 开始；只有 `StartupPass` 授权后 `InitializeManaged`。请求启用但未 ready 时 Core 继续启动且 disabled，允许 Admin inventory/ack，不能 Fatal 或暗中 managed。发布 `Prepare` 以准入令牌模式决定 compatibility/evidence 路径，请求值只作首次操作提示；请求值与准入模式长期不一致时不得重试等待，任务按 disabled 语义继续。
- 就绪检查验证 Foundation 配置、所需密钥域、数据库迁移及有效的导出目录。`fresh/ready` 无需确认。已有安装通常由管理员确认当前清单摘要。若安装已成功启用，当前完整清单经验证为空，且历史完整清单从未出现待评估项，则 `existing/ready` 可继续使用。该路径不生成管理员确认，安装分类只允许从 `fresh` 变为 `existing`。
- 显式开启先检查就绪，完成准备和准入排空后，在保存设置前使用当前清单再次授权。清单刷新和确认与最终授权串行。普通 Foundation 设置修改保留实际准入模式，即使请求值仍为 `true`。`FeatureTransitioner` 返回负责门禁的 Runtime。关闭仍排空，沿用既有关闭条件。
- 持久化成功 callback 首次记录 `enablement_succeeded_at`。计算 passing readiness 必须通过 `MaterializeReadiness` 写 stored ready；DryRun persist 保持 unknown，不 stamp。门禁使用的 durable latch 必须由生产代码真实写入。

## 库存、API 与 UI

- 配对 `000071` 包含 singleton `backup_asset_installations(slot=1)`、inventory runs、repository conflicts。readiness 闭合 `unknown|blocked|ready|acknowledged`；conflicts 闭合 `shared_restic_identity|task_repository_mismatch|capability_gap|command_unsupported`。fresh ack 字段 null；counts/task IDs 必须非空 valid JSON，repository ID 空或 32-hex、digest 空或 64-hex。
- DryRun 只分类 Task/link/非秘密身份/managed-history latch。共享 Restic 身份可合并 Repository，不合并所有权；command unsupported，未链接且无存储身份的文件任务 capability_gap，不能按 locator 当身份。run/conflicts 同事务，`ProviderMutationSurface=forbiddenGAMutations`，不可调用 import/rebuild/purge 或触碰 Provider bytes。
- Auth + `backup_repositories:manage` + admin 的 `/settings/backup-assets/ga/{inventory,readiness,acknowledge}` 是独立入口；不复用 recovery downgrade-readiness。
- PUT enable、DELETE 恢复到 env true、config import 均执行同一门禁。blocked/ack-required 返回 409 `就绪检查未完成` 且不持久化 true；stale digest 为专门 409 `清单已变化，请重新核对`。其他运行时/取消/持久化/补偿故障通用 500，不返回 `err.Error()`。
- 同时导入其他配置并显式启用时，使用同一写入事务中的实际导入结果分类。安装分类或清单摘要有变化时返回 409，并回滚该次导入。
- 公共 JSON 使用 schema 1，仅含计数、闭合类型、不透明 ID、摘要及 `can_enable` 等就绪状态，不含 locator、proof、ticket、身份密钥或 `SnapshotFileIndex`。`can_enable` 来自服务端启用规则。页面依据该字段显示启用和确认入口，兼容缺少该字段的旧响应。前端丢弃未知字段，拒绝未知 schema、分类或状态，并将无效 Repository ID 置空。Viewer/Operator 无管理员操作入口。
- 概览把 `capability_gap` 说明为上次清单时尚未关联仓库，向管理员展示受影响的任务 ID 和前往任务列表的入口。全局启用和清单确认不建立任务关联，本地目标的传统 Rsync 文件预览沿用显式接入流程。
- 已归档任务仍参与已有安装的分类。清单只评估未归档任务的接入条件和冲突，归档主动解除的仓库链接不产生 `capability_gap`。已有安装的清单摘要和管理员确认规则保持不变。
- 已确认的现有安装重新运行清单前，面板说明结果变化需要再次确认。摘要变化会使原确认失效，完成新确认后恢复有效启用。
- 请求启用的 Core 在启动清单失败时继续提供维护能力。已开始的清单刷新若失败或未能匹配持久化结果，就绪报告标记清单未完成，旧清单停止提供启用和确认依据。成功写入并读取一致的清单后可以继续。
- GA 不加入通用 Settings `CATEGORY_ORDER`（security、node_monitor、retention、storage、alert、anomaly）；Admin readiness 面板单独拥有流程。Worker optional 是布尔事实，不是公共镜像承诺。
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

`000071` 的 ready/acknowledged、任意 conflict 或 success stamp 均拒 used-down；未知/blocked 且无冲突/stamp 的未使用盘点可 pristine down。既防 down-body，也在 `schema_migrations` 写 dirty/target 前拒绝，保留 clean version/schema/data；empty pristine down 移除表和 trigger。semantic PostgreSQL migration runner 必须覆盖真实测试，不能靠手写版本白名单。

`Dispatcher.BackupAssetSLORules()` 在启动读取 requested setting 决定规则集合；FeatureLive gauges 每次 door check 更新。requested true/live false 表示 pending enable，不自动等于 outage。Search 5xx/503 必须结合安全原因/审计失败日志解释，不能以 503 唯一归因。

## 回归证据

覆盖 fresh/existing/current/stale ack、四种冲突、默认 false、startup blocked 仍 Core ready、PUT/DELETE/import 不落 true、FeatureLive 注入所有门、inventory 无 Provider mutation、真实 ready/stamp 写入、GA mapper/A11y/Admin mount、非 Admin secret proof 拒绝、退役 410。

配置测试必须真实或证明与生产等价：完整默认/短时限组合、非法或空 Search 时限、同一 Foundation 实例观察已提交设置更新、真实 Runtime 构造；Content/Search deadlock subprocess watchdog、真实 pending terminal grant 审计 emitted/event、持 mutation gate 的 legacy callbacks、gate cancellation/高重复、各 stage failure（含 imported graph）精确恢复、mixed PUT old row/absence/timestamp/cache、错误 identity、deadline 与 sticky fence。config-aware transition 的 AST 回归按 `configAwareForbiddenSelectors` 检查指定入口及其可追踪委派，禁止 `FeatureEnabled`/`FeatureLive`、`ContentConfig`/`SearchConfig`/`SearchOverlayConfig`、`BackupAssetSettingsSnapshot`/`foundationValuesSnapshot`/`atomicFoundationValues`/`effectiveFoundationValues`/`config` selector；这不只是禁止阻塞 gate，也保护 supplied bundle 不被重新读取的配置替代。context 降级另有边界回归。blocked candidate 证明 enable 可先返回；failed stage 零 wake，committed disabled wake 零 backend call；race/repeat 全覆盖。

运行配对 `BackupAssetMigration071*`（ready/ack/conflict/stamp/pristine）、`scripts/check-backup-asset-migration.sh`、required PostgreSQL、Compose export 隔离与相关完整门禁。源码检查或缺 DSN skip 不能作为真实 gate 通过。
