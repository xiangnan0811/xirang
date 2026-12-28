# 备份文件 Catalog

Catalog 是可浏览事实的数据库投影，Provider 观察由有界后台协调器拥有。接口、索引器、worker 与前端工作区均遵守本合同；内容读取另见[内容交付](backup-content-delivery.md)。

## 来源与所有权

- Files 来源依据 durable RecoveryPoint producing-task/node snapshot、严格 lineage JSON、不可变 Task–Repository link snapshot、已审查 import/publication、Repository 可用性/能力和完整 active generation。可变 Task 状态或 JSON 单独不能证明来源；mutable 点的 durable producing Task ID 必须与严格 lineage 一致。
- Admin 可见事实一致的 retained lineage，即使生产 Task 已中断、停用、归档或删除。Operator 还须当前未归档 Task、当前存活 Node 及当前 ownership，并核对历史 link/point attribution；合法 Task move 不重写历史 snapshot，也不把权限留给原节点 owner。缺失/冲突/歧义失败关闭。
- `browse_state` 仅 `browsable|indexing|unavailable`，`retained_version_count` 为非负整数。public point + active complete Catalog 才 browsable；精确 retained provenance 无完整 Catalog 为 indexing；offline/无 sequential 为 unavailable，原因仅允许已知 code 与空 params。只有配置链接、无 retained 点或未审查 import 不出现在 Files selector。
- HTTP source listing 只做有界固定形态 DB 查询，无 Provider/SSH/命令/locator 访问，也不在线修复。cursor 绑定 user/role/ownership/identity/state/count/reason/availability/generation 的可见安全事实，漂移拒绝 replay；DTO/cursor/audit/UI 不含 locator、路径、token 或 proof。

## 协调、公平性与唤醒

- publication 协调保持自身合同：batch 范围 `1..1000`，按持久化 `updated_at,id` 排序，候选选择至多两个 DB 查询且不随 batch 增长；每个 claimed point 至多一次 reconciliation。后端各自的身份／来源观察集固定、有界，不能 N+1、无限列表或重试。
- Catalog 候选按数据库原始 `created_at,id` tuple 排序，由独立 singleton 保存有限 sweep 的已检查边界、高水位和 revision；只记录扫描进度，不复用 Recovery 授权或 claim 游标。每 pass 一次短事务检查 `1..1000` 个 point，返回该页全部 eligible 项；无 eligible 也推进，空页／短页／高水位末点清空边界，下一次调用才开启新窗口。worker 拒绝超出页上限的产品，不能静默截断。
- PostgreSQL 使用 repeatable-read 并锁 singleton 实际行；SQLite 使用 immediate 事务。revision CAS 只在提交成功且 context 有效后返回候选；缺失／非法状态、revision 耗尽、锁忙、序列化、取消、查询或提交失败不返回可派发候选，不内部重试或补种子。边界时间通过 SQL 复制原值，SQLite 不规范化既有 DATETIME 文本；续页不依赖原边界 point 仍存在。
- 启动准入核验扫描状态的完整结构、约束、索引及种子，不补建或修复漂移。约束中的类型转换必须按完整操作数及其类型核验；字符串边界 ID 的数值转换不是等价比较，即使空闲种子仍满足该约束也须拒绝启动。
- 开窗口非空页至多五条逻辑 SQL，续页至多四条，空库两条，BEGIN／COMMIT 另计。一次按同一有界页 JOIN 并按 point 排名的 history 查询返回每点最新十二代；不逐点查询，不先过滤 generation 状态、source 或 active。该预算不代表数据库工作恒定：scalar/page 子查询、页内历史读取及排序仍有成本，须核验 `(created_at,id)` 与 point/generation 索引和实际查询计划。
- 完整 sweep 跨重启／实例共享推进，旧前缀、backoff 或失败 Build 不能永久阻挡后方候选。晚插入到 cursor 之前、后来 eligible 或排序键被维护移动的点在下轮重新访问；不承诺无限回填或持续改变排序键时无条件公平。提交后未派发或提交确认丢失的 point 可在后续完整 sweep 重访，这不是持久投递队列或自动 crash replay。
- eligibility 保持现有 active／来源／digest／count 优先级、building 阻挡、不可重试失败和确定性退避；只考虑最新十二代内首个 active。扫描进度不替代 Build 的 lease、fence、来源观察或激活事务。lease、attempt、backoff 仍是跨重启／实例共享 DB 事实；周期 timer 仅在周期 pass 后 reset，不被 wake 延期。同一调度边界 timer 到期与 scan 完成时，优先周期 pass。
- `TryWake` 为 capacity-one 合并信号，send 必须 `select/default`；scan 期间 wake 留给后续 pass，Run 前 wake 由 initial pass 吸收。shutdown cancel/join 后拒绝 wake。active-build gauge 使用独立串行发布，所有 build join 后准确为 0。
- 手动 connect 是管理员显式动作。`POST /api/v1/backup-repositories/connect` 的任务预览沿用 `{task_id}`。管理员核对旧 Rsync 目录后首次关联时同时传 `expected_revision`（任务返回的十进制版本字符串），不接受路径、凭据、替换标记、仓库名或额外证明。版本已变化或已有活动关联时返回 409，请刷新核对。服务从任务、节点和凭据推导访问，事务外探测，再锁定重验任务及关联后提交，不启用版本化、不改写备份文件。
- 管理员创建或修改任务时，在同一事务记录其批准的任务、节点、凭据、目标及节点负责人范围；操作员修改撤销该批准。写入和使用批准时均核对批准人当前仍为管理员，节点负责人变更与自动接入串行。仅策略生成且目标与策略、节点的隔离规则一致的任务可由管理员策略变更批准。后台只处理范围仍完全一致的批准，先于 probe 和提交重验，不接受操作员指定任意路径，不自动重连曾断开或导入的历史关联。活动执行期间不接入；可变 Rsync 只接入具有匹配配置和节点的成功执行的本地目录，Restic 须通过现有身份探测，Rclone 仅在安全证据充分时接入。自动接入不启用版本化、不修改 Provider 数据。
- 共享 Restic 仅在任务自己的凭据探测到相同原生身份、现有仓库在线且绑定和任务关联有效、没有导入、断连或替换访问历史时自动复用；继续按各任务的节点、凭据与来源血缘授权，禁止借用另一任务的访问权限。
- 新的受保护连接不能使其他仍可执行的旧备份失去准入。首次保护涉及多个任务时先有界探测，完整覆盖风险集合后在同一受锁事务内重验并提交；未获批准、正在执行、来源不明或探测失败的任务保留原状。仅在请求启用且库存检查完整时可预激活接入，显式关闭或事务提交前准入变化时不提交。
- 仅 commit 成功且存在有效 observed、未 retired mutable 点时，锁外请求一次 best-effort wake。nil/typed-nil/重复 wiring 拒绝并保留原 requester；生产只注入已有生命周期 CatalogWorker。失败、rollback、nil/retired 点不 wake；满队列/停止不能逆转 connect 成功。

## 可变源刷新与首次预览

- legacy Rsync 成功写入及 post-hook 后，runner 在报告 success/verification warning 前调用 `ObserveBackupSourceCompletion`。只刷新精确已链接 mutable 来源，即使原位子文件修改未改变根 fingerprint 也失效 Catalog；不等待预览失败或时间阈值。真实观察错误不把成功 copy 改成 failed，但 parent cancel 仍使 TaskRun canceled。
- completion 按仓库优先的 repository/Task/link/point 锁序及 point write-admission 重验证，supersede active 和被完成事件淘汰的 building/failed/partial。保留失败证据并补缺失 finished time，不释放别人的 builder lease。completion replacement 立即 eligible；普通失败保留 backoff。关闭、未连接、managed/foreign、断连来源不自动连接。
- mutable Build 在 Catalog lease 和有界 context 下先观察精确 repository/point/producing Task/active binding/current link，再 reload point 冻结当前 fingerprint/capability revision。不能按节点或 selector 顺序选 Task，也不从浏览请求 reconnect。immutable/disconnected 不参与此刷新；build 内不重复 wake。
- 时钟过期不是 source drift：active complete generation 的 fingerprint 与 point 相同，不能仅因 `observed_at` 老于 `2 × ReconcileInterval` 重建、标 stale 或改写 observation 时间。`StalenessStale + CapabilityMutableSourceChanged` 需要 fingerprint 差异或等价 durable source evidence。
- refresh 后只有无匹配 active complete、最新 failed/partial 已到 retry 时间、或 fingerprint 改变才建立新 generation。无需重建时非失败结束，不插 generation/building、不制造失败、不 wake。completion/真实 preview drift 先 supersede，因此仍能强制替换；last-good 不能遮蔽更新的 failed/in-progress。
- safe preview 先 `POST /recovery-points/:id/entries/:entryId/preview-source`，body 仅 `schema_version:1`，要求 list + preview 路由权限及正常 transport/session。返回已有 Catalog status，无 content capability/locator。
- 仅 stat 已授权、已连接、精确 mutable Rsync tuple；旧 metadata/obsolete evidence 用 exact-generation CAS 失效及合并 wake，不 reconnect、不更新 observation 时间、不运行完整 build。immutable 不变。
- 没有 active 且 superseded/building 是 pending，不是文件不存在；只有当前 complete generation 证明缺失才 404。仅 durable lease 真正 live 才 join building；丢失/过期 lease 按 point-before-lease 锁序精确 rearm，不能偷活 lease。旧 pending 观察不能收养并失效并发产生的新 active。
- ready 后客户端仅做一次有界物理 preparation 验证，以同一 token/ref/AbortSignal reload 精确 entry 后发一次 ticket。持续 drift 保持可重试，无 ticket；manual retry 走同路，不 Task-derived connect 或猜 replacement。目录不进入 preparation。
- pending/timeout/失败验证期间保留同一授权 token/ref 文件 inspector 与 Retry，清空旧票据内容；token/selection 变更清旧状态。回归必须从真实物理变化开始，不能预先 Build 后宣称首次预览修复通过。

## 受管 Rsync 强内容身份

- Restic 原生快照的普通文件使用 Provider 列表和实时 stat 共有的路径、大小、纳秒修改时间版本作为 weak 指纹，包含空文件。它不证明内容相等。旧 active complete 代次中普通文件缺失指纹（none 且空值）时，沿用后台候选扫描和完整验证建立新代次，旧代次不原地修改。
- 已认证 committed Rsync 的普通文件（含空文件）使用同一次完整 manifest 的 SHA-256 作为 strong fingerprint。Catalog 页逐项核对规范路径、locator、类型、文件大小与纳秒 mtime，Finalize 继续重验 commit/tree 和完整 projection；缺项、坏 digest 或漂移失败，不退回 none。目录与 symlink 不发布文件内容摘要，可变 Rsync 和其他 Provider 不由此获得新证明。
- `xirang_manifest`／`imported_baseline` Rsync 点的 active complete 代次若含 none/weak 文件，后台候选扫描触发新 generation；查询精确约束 point 与 generation。较新 building、失败退避和不可重试失败仍能阻止构建，不能绕过现有重试门槛。已全 strong、空树和仅非文件的树不为此重复重建。
- 新代次由现有 Build／lease fence／成功事务原子激活，失败保留旧 active。旧代次和被引用的行继续保留，Processing job、grant 与 Recovery 绑定不搬运、不改写身份。历史 none 读取兼容不代表通过 Recovery 的 strong 门禁；后台重建与新 pipeline 处理完成后才具备新的准入证据。
- 多来源点的来源清单通过 `POST /recovery-points/:id/composed-sources` 读取。请求仅接受 `schema_version`（值为 `1`）和 `catalog_generation_id`（当前完整代次）。沿用列表及预览权限、传输和限流门禁，并在 Provider 读取前后校验原会话及当前角色。仅从已授权的在线已提交点读取其认证清单，按精确代次核对每项相对输出、类型及 opaque Catalog 引用。清单或代次不一致时拒绝返回结果。响应不包含原始源路径、存储 locator 或凭据。任务归档后的读取继续按保留点的所有权规则执行。


## 索引 owner 与代次回收

- Catalog/Search 可在生命周期准入和 deadline 验证后，仅回收精确 point/holder/owner 的已过期 active slot：`lease_expires_at<=now` 或 `absolute_deadline<=now`，expire + acquire 同事务。新 identity/attempt/fence 不复用；旧 fence 永远不能续约/写/释放替代者。live slot 拒绝，rollback 不留半回收。
- 保留其他 holder takeover、显式 publication deadline 和全局 absolute sweeper。不能缩短 absolute deadline 掩盖心跳恢复缺失。abandoned-generation 查询锁实际 lease rows，不用 PostgreSQL 禁止的 `COUNT(*) ... FOR UPDATE`。
- 每点非保护 generation 必须有界。保护：active、building、该点有 live `catalog_build|search_index` lease、generation 最大行、最近两次 failed/partial、被 delivery grant/processing job/derived artifact set/blob reference/recovery plan item 的真实 RESTRICT FK 引用。
- 其余 inactive complete/superseded/failed/partial 可回收。查询排除 RESTRICT 引用，旧引用不能阻塞新可回收代次。按 bounded `document_id IN (?)` 删 Search postings，再 Search generations，再分批 Catalog entries，最后 generation；不靠整代 CASCADE 或 OR 链。预算耗尽/取消保留 generation 供续扫，只剩引用时计数并报告，不以 FK 错误终止。
- 回收在 worker 的 feature-disabled 短路前执行，关闭时仍清理/采集指标但不排 build；它不属于 recovery-point retention purge。指标仅 closed state/outcome：代次数、单点最大代次数、entry/posting 行数、SQLite 大小和回收结果，不把 point/path/document/locator 作标签。
- storage gauges 在完成的 scan 上采集，负数归零，generation state 仅闭合枚举。只有 RESTRICT 引用候选的 pass 必须零删除且计数解释跳过原因；全被保护不是扫描错误，也不能阻止其他可回收代次继续。
- Catalog/Search 代次 GC 只删除逻辑行，不负责缩小现有 SQLite 数据库文件。物理文件收缩属于独立的离线运维维护，不由 GC 自动执行；Web 数据库备份的 `VACUUM INTO` 仅生成快照，不会缩小或替换正在使用的源数据库。
- 控制面备份脚本清理 owner PID 不存在或超过一天的 `*.tmp.*` 及 SQLite journal/wal/shm sidecar；目标空间不足以容纳源与安全余量时拒绝开始。

## 目录 API 与前端

从执行记录打开精确恢复点后，若版本已失效、不可见或仍在索引，保留请求的版本身份并说明状态，由用户明确改选其他版本。未经授权不得加载文件内容；链接中的节点、任务、仓库或备份集与解析结果不一致时清除错误定位。

- 成功页（含 root、empty、cursor）必须有自身 `directory.current/parent/breadcrumb`。root 严格 `null/null/[]`；非 root 来自精确 active point generation 的目录项，1..256 个唯一祖先，末项为 current，前一项给 parent。
- cursor 绑定 user/role/direction/sort/repository/point/generation/requested parent 和完整 canonical directory digest。tamper 400，合法 token scope/context 漂移 409；持久 ancestry/DTO 违约为通用 500，禁止原始 path/locator/cursor。Swagger 必填 directory 与 breadcrumb 的 `recovery_point_id/entry_id/name`。
- 前端原子验证页面：缺成员、空/坏 ref、跨点、环、>256、parent/name/crumb 矛盾、跨目录 item 均拒整页。cursor append 仅完整 context 完全相等；否则清 rows/selection/context 并 failed。额外 raw path/locator/proof/ticket 字段丢弃。
- 已授权恢复点的 `source_proof_stored` 仅反映证明记录是否存在，不表示可信或已验证。管理员详情的 `recovery_enabled`、`recovery_max_items`、`recovery_max_bytes` 反映当前配置，缺省时不得推断通过。受管恢复能力仅适用于 Rsync，下载、部分导出及应用验证独立表达。
- 多来源点按来源选择时，目录输出使用该目录的常规分页，单文件输出按精确 `only_entry_id` 和 `catalog_generation_id` 读取所属目录中的单行。筛选只投影当前点的输出，不能扩大 Catalog 或恢复权限。切换来源或恢复点须清除旧选择；恢复始终提交精确条目引用，选中目录仍表示完整子树。
- `/app/backups` 到 `/app/backups/data`；overview/recovery 为显式同级，repositories 是 data 内视图。page 负责组合，共用 browser/source-selector/preview/split-pane 在 `features/backup-assets`。
- 普通 Files 浏览在确认无可访问来源时显示接入指引。管理员可通过任务列表「更多」→「查看备份文件」打开预览接入对话框，再选择「开始扫描」；已有可浏览预览时该入口直接打开文件，「刷新备份存储关联…」提供重新连接。操作员看到联系管理员的说明。加载、读取失败、无权限、索引中、分页与已有导航上下文各自保留原状态。
- 恢复页的文件入口、空态和 URL 授权边界见[任务执行与恢复](task-execution-recovery.md#恢复页空态与导航)。
- list/grid 使用复合 `assetRefKey`。非 browsable lineage 保持可见但 disabled，精确 version browsable 前清 descendants。目录定位用有标签 nav，root crumb 常驻，祖先原生按钮，只有当前 `aria-current=page`。仅一个本地化 Up，root disabled，root child 依据 nullable opaque parent 回 root，不猜路径。
- 「文件」页在版本选择处说明不可浏览的原因。离线、断开等原因使用已知码的本地化文案，索引中单独显示；备份集按服务端汇总提示，原因不一致时从各版本的说明查看。键盘及读屏可以查看禁用版本的说明。
- list/grid 指针/Enter/Space 一致，Up/crumb 在空目录仍可用且最小 44×44。导航同步 abort/detach content，再清 selected/bulk descendants 和 patch route；generation 阻 late response/StrictMode。恢复态仅内存 opaque ref/index/scroll；commit 后恢复有效 origin，否则焦点 current/root crumb 或 results，禁止 late request 偷焦点。
- Task preview 仅 admin 且 canonical Rsync `legacy_mutable/legacy/legacy`；missing 历史 executor 可用 Rsync 默认，未知非空 executor 或 blocked summary 不可。暂停/停用可用，running/retrying/active run 禁用。当摘要同时给出 `preview_recovery_point_id` 与 `preview_browse_state === "browsable"`（且任务未在运行）时，任务操作菜单直接渲染 `<Link>` 导航的 `查看备份文件` / `View backup files` 入口指向对应恢复点文件浏览器，同时保留次级 `刷新备份存储关联…` / `Refresh backup storage link…` 入口（调用 `POST /backup-repositories/connect` 刷新关联并等待目录索引就绪，而不是强制重建扫描）；尚未可浏览时点击 `查看备份文件` / `View backup files` 打开 `TaskPreviewConnectDialog`，以通俗只读扫描提示（连接存储→扫描文件目录→准备就绪）发起接入并轮询就绪后跳转。connect response 只允许一致 Go `Repository/MutablePoint` 或规范 `repository/mutable_point`，重复/混 casing/坏 present point 拒绝；absent/null 可用于 reconcile/disconnect。mutable snapshot 不是完整 Catalog DTO。
- 被阻止的旧 Rsync 任务可在列表、卡片和执行历史的问题提示下直接关联现有目录。入口仅对管理员显示，任务须满足上述 Task preview 条件、目标为服务本机绝对路径（来源可为 SSH 节点）、不属于策略、没有活动执行，服务状态须同时报告 `backup_blocked` 与 `unlinked` 且没有 `repository_mismatch`。窗口打开时重新读取任务，显示任务、节点与当前目标，由管理员逐任务确认。revision 以详情读取为准，旧版列表缺少该字段时改为比对所示目标与节点。读取失败、详情缺少 revision 或任务已变化时须重新核对，任务开始运行或状态不再符合时不能提交。当前状态和失败原因显示在核对信息之前，状态变化时滚动到可见位置。
- 该入口必须以 `expected_revision` 提交已展示并核对的 Task.revision，不传仓库 ID 或 `replace_access`；普通预览和刷新关联不传该字段。收到 409 时不原样重发，引导管理员重新读取并核对。该操作不启动备份，也不自动跳转。connect 成功即刷新任务与服务状态，不等待 Catalog。之后的索引等待、超时或失败只影响文件列表说明，不撤回已保存的关联，也不提供重复关联。结果未知或提交中关闭窗口时同样重新读取。任务摘要已有 `preview_recovery_point_id` 而服务状态仍报告 `unlinked` 时，显示等待状态更新。前端不自行清除问题提示，由后续盘点收敛。原有「查看备份文件」流程不变。
- 客户端只 poll 返回的精确 point，ready=complete generation + complete coverage + available content + list permission，不要求 preview 或 entry_count>0。两分钟 wall-clock 上限也必须 abort 永不返回的请求；close/Task/token/unmount abort 静默并清 timer。失败显示闭合本地化指导，不 disconnect，不显示原始异常。
- 多来源任务与普通版本化 Rsync 任务的执行详情可直接打开当次运行已提交且 Catalog 就绪的恢复点。普通任务仅在精确关联时返回 `rsync_recovery_point_id`，不使用可变副本或最新点推断。缺少来源证明的普通点只能选择原节点。服务按精确任务及运行血缘查找，沿用 Catalog 所有权及列表权限。结果缺失、不可用、不唯一或查询失败时仍返回执行详情并保留任务历史入口。
- Task preview connect 的 task-only 请求（无有效 repository ID）对单文件 Rsync 目标返回 HTTP 200，data 严格为 `{ "unavailable_reason": { "code": "rsync_single_file_target_unsupported", "params": {} } }`；外层及 reason 均不得有额外键，params 必须为空对象，混合成功字段、其他 casing 或不完整响应均失败关闭。带 repository ID 的接入不接受该结果。Connect 成功外层只允许一致的 `Repository/MutablePoint` 或 `repository/mutable_point`，point 可缺省或为 null，其他键一律拒绝；其他 mutation 解码保持原契约。预览替换扫描说明并解释此视图用于浏览目录、单文件无法浏览，仅提供关闭，不轮询、重试或下载。
- 仅 Task preview 接入后对首次 generation 缺失启用 pending：wire 中 generation 和 latest_build 必须显式为 null，coverage 为 unavailable，staleness 为 unknown，content available 且允许 list 时继续轮询；缺字段不得视为 pending，其他调用保留原解码和 unavailable 分类。排队或扫描期间提示可能耗时并可关闭后从任务重访，超时同样提供重访指引；失败、partial、权限或内容不可用仍按现有规则处理。

## 同备份集恢复点比较

- 文件工作区从版本选择区打开比较。管理员和有权操作员可从所选备份集的分页版本列表选择两个不同的历史恢复点。基准和对照有方向；空恢复点可以比较。任务备份集按历史生产节点和任务归组，换仓不拆分该组，迁节点按历史生产节点分组。导入延用 Files 已有归属规则。
- `POST /api/v1/backup-file-sources/sets/:backupSetId/diffs` 只接受两个有序恢复点 ID、可选页大小和游标。每页重新按当前身份分别授权两点，并在同一数据库读取视图中核对精确备份集、保留状态和两侧 active complete Catalog。只采用已提交或降级的不可变点。可变头、验证中、索引不完整、已确认缺失或进入清理流程的点不可比较。版本页给出比较资格，区别于可浏览状态；离线或断连的保留点仍可比较已索引元数据，并分别显示两侧内容可用性。
- 根比较按 Catalog 相对位置匹配，返回新增、删除、修改、类型变化。改名显示为一删一增。普通文件只有双方具备可比的可信字节指纹时才判断内容相同或不同，否则为未知。没有差异项时表示未发现 Catalog 差异。只读取控制面 Catalog，不接触 Provider 或文件正文。通过同代次的授权目录面包屑和 opaque entry ref 区分同名条目。极深层级保留距条目最近的 256 级祖先引用，用户可展开其余已授权的目录名称来区分位置。响应、游标和审计不携带底层路径、locator 或原始指纹；权限模式、所有者及 MIME 类型变化只返回字段名。
- 按稳定顺序分页，默认 100 项、每页最多 200 项。签名游标绑定调用者、备份集、有序点对、两侧代次、恢复点修订和资格。跨身份、点对或代次不能续接。权限丢失或组成员不可见时通用拒绝；状态已变时提示重新比较，并清除旧结果。暂时失败保留已加载项并标示结果未完成。关闭或切换比较范围取消在途请求，迟到结果不得覆盖当前界面。比较的只读准入与数据查询受同一请求时限约束。
- 现有 `POST /api/v1/recovery-point-diffs` 保持同仓库比较合同。退役 snapshot HTTP 和后台异常检测的边界见[启用与切换](backup-enablement.md#库存api-与-ui)及[快照异常比较](backup-repository.md#快照异常比较)。

## 回归证据

覆盖所有 retained/ownership/移动/孤儿/导入矩阵与 DB-only 静态边界；cursor 全绑定/tamper；候选查询数、claim 一次、公平性/多实例/backoff/取消 join；真实 Restic tags、Rclone manifest/commit、Rsync marker 的精确证据拒绝；真实 local Rsync runtime→worker→source resolver→Broker 首次 preview，无人工 Connect/Build/retry，含同节点第二 Task 隔离、post-hook warning/cancel、unchanged root child drift。

覆盖 aged matching fingerprint 不 rebuild、不改 observed_at，而 mismatch/superseded/due failed 能恢复；所有回收保护及实际迁移 RESTRICT、posting 归零/分批/cancel 续跑；index heartbeat recovery 的双引擎真实 Catalog/Search rebuild。前端覆盖 root/deep/empty/late/键盘、390px/桌面/200% zoom/reduced motion 的焦点和滚动、axe、连接 empty-ready/hung timeout/更多菜单禁用提示与视口边界、严格 DTO；运行相关 repeat/race 和完整门禁。

独立断言 mutable refresh 后、activation 前的源漂移返回可重试 `catalog_source_changed` 并保留 backoff；completion 不改根 fingerprint 时仍构建新 active complete；无辜 aged matching Catalog 的 generation 和 observed_at 都不变。paused/disabled Task preview 与活动运行禁用状态在表格/网格一致；浏览器回归先确认实际首末行，再覆盖中英文禁用说明、键盘操作、视口边界及水平溢出。目录 loading/stale/failed/empty 使用本地化 live status，空目录 Up/crumb 不消失，列表与网格的激活、选择和布局控件保持不同原生键盘目标。

同备份集比较覆盖换仓、迁节点、共享仓库的不同任务、两点归属、离线元数据、空点、同名位置、内容证据、候选与结果续页、代次或权限变化以及取消。使用实际 SQLite 和 PostgreSQL 核对顺序、并发和查询预算；真实浏览器连接隔离后端验证文件工作区、桌面和移动端、键盘焦点和双语状态。

源码入口：[Catalog](../../../backend/internal/backupasset/catalog/service.go)、[工作区](../../../web/src/features/backup-assets/backup-assets-workspace.tsx)。
