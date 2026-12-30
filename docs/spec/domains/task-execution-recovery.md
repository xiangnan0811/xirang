# 任务执行与恢复

本文统一任务配置、调度、持久化执行身份、旧版备份恢复及演练合同。受管恢复点的 Provider 身份、发布与恢复权威见[仓库与发布](backup-repository.md)，授权与秘密见[凭据与访问](credentials-access.md)，面向运维的步骤见[备份与恢复](../../admin/backup-recovery.md)。

## 配置更新与目标归属

受管 Restic 首次备份的执行限制、预期仓库身份和授权复核回调只在当前执行中传递，不写入任务配置，也不接受 API 或配置导入赋值。初始化成功后先记录完整仓库 ID，写入备份前再认证读取配置并复核授权。重试须重新取得准入，只有同一获批范围和同一仓库才能沿用初始化证明。详见[首次备份与接入](backup-enablement.md#首次备份与接入)。

- Task 更新是部分更新，缺字段保留原值；必须提交当前字符串 `revision` 对应的 `expected_revision`。非法/缺失修订返回 400，并发变更 409，前端通过纯只读 `reloadTaskById` 重新加载最新任务，并在 `TaskEditorDialog` 中使用最新 `draftRef.current` 执行三向草稿合并（`mergeTaskDraftThreeWay`），重载与保存期间通过 `formBusy = saving || reloading` 冻结全部表单输入与提交按钮（`task-create-dialog.{basics,schedule,advanced}.tsx`）：保留用户已修改字段并刷新未编辑的并发变更字段，其中 `(dependsOnTaskId, cronSpec)` 作为耦合调度对实施互斥（设依赖时清空 `cronSpec`），双方对调度/依赖作出分歧修改时置 `scheduleConflict` 并显示警告横幅（`scheduleConflictNotice`）；`buildUpdateInput` 在设置 `dependsOnTaskId` 时按 `effectiveCronSpec = ""` 清空 Cron；保存返回已保存但调度同步不可用 503 时亦走同一合并重载路径（`tasks-api.ts`、`task-create-dialog.tsx`、`use-console-task-operations.ts`、`tasks-page.utils.ts` 共用规范 `isSavedScheduleSyncUnavailableError`，其 `NEGATIVE_SAVED_PHRASE` 拒绝 `not/never/cannot saved`、`*n't saved`、`could not be saved`、`wasn't saved`、`failed to save`、`unsaved`、`未保存`/`未能保存`/`没有保存` 等否定短语），不能自动重试覆盖。批量触发按 `succeededTaskIds` 仅移出已确认成功的任务，部分失败、响应省略或缺失 `runId` 的任务保持选中。
- 任务列表与详情状态同步：`useTaskOperations` 与 `use-console-tasks-domain.ts` 共用 `TaskCausalOrderState` / `createTaskCausalOrderState`（`listReadStart`、`detailReadStart`、`lastListReadStart`、`appliedTaskPoint`、`omittedTaskPoint`、`lastConfirmedById` 与 `liveTasks`）协调列表、详情、轮询及服务端回拨修订。其中 `lastListReadStart` / `omittedTaskPoint` 列表遗漏围栏仅在单页原子库存快照 `!isMultiPageTaskSnapshot(result) && !_options?.limit && !_options?.offset`（`singlePageAuthoritative`）及显式 `deleteTask` 时生效，跨页快照不会把活动任务误判为 `null`；`lastConfirmedById` 仅在显式 `deleteTask` 或单页快照遗漏时清除，使单页确认后即使发生跨页偏移变动仍可返回已确认任务行；同时 `refreshTasks` 在合并缺失行时仅允许将原本已存在于活动 `liveTasks`（`liveById`）中的行重新保留进列表，仅在 `lastConfirmedById` 中缓存过的详情直读或已归档任务绝不会复活回活动任务库存，单页遗漏（`singlePageAuthoritative`）仍清除过期 `lastConfirmedById` 条目并围栏拦截较早的迟到重载（返回 `null`）。纯只读 `reloadTaskById` 与 `refreshTask`（含 `LogsPage` 刷新，使用 `preserveNewerRevision: true`）均经 `TaskCausalOrderState` 协调并传入 `markMutated: false`，不推进写入代次 `taskVersionRef`。
- `POST /api/v1/tasks` 的 `cron_spec` 按字段是否显式出现区分语义：显式传入空字符串 `""`（或纯空白）创建手动任务，置 `cron_override=true` 且不从关联 policy 回填 `Policy.CronSpec`；显式传入非空 `cron_spec` 同样置 `cron_override=true`；省略 `cron_spec` 且 `depends_on_task_id != nil` 时不继承 `Policy.CronSpec`（保持手动，`cron_override=false`）；省略 `cron_spec` 且无 `depends_on_task_id` 时继承关联 `Policy.CronSpec`（`cron_override=false`）。
- 显式空 `cron_spec` 表示手动任务，关联 policy 也不补回 Cron。任务持久化调度继承来源：显式 Cron（包括清空）建立 override，策略重命名、Cron 变化及停用/恢复都不抹掉 override。停用策略停止关联任务并清活动游标；恢复时手动仍手动，自定义用自己的 Cron，继承任务用当前策略 Cron。
- 配对迁移 `000088_task_cron_override` 仅把与当时策略有效计划不同的历史 Cron 标记为 override；相同值不猜测曾经覆盖。配置导入导出保留来源；使用后禁止降级抹除。
- Cron 在写入前验证；历史坏 Cron 只隔离该任务并留诊断，不阻断全部启动。配置已保存而即时同步调度失败时返回明确“已保存”的 503，不用旧全行回滚；周期调和恢复调度。
- `GET /api/v1/tasks` 与 `GET /api/v1/tasks/:id` 在同一只读快照事务（`runTaskReadTx` -> `withReadonlySnapshot` / `database.WithReadonlySnapshot`：SQLite 使用延迟读 `BEGIN` 绕过 `_txlock=immediate` 写锁竞争，PostgreSQL 使用 `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY`）内统一执行归属过滤、任务查询、运行中进度查询以及版本化/预览摘要读取：`List` 仅返回 `tasks.archived_at IS NULL` 的未归档任务（即排除已归档任务），`Get` 在快照内执行 operator `ownershipNodeFilter(c, tx)`；同时 `GET /api/v1/tasks/:id`、`GET /api/v1/tasks/:id/logs` 与 `GET /api/v1/tasks/:id/runs` 仍保留对有权限查看的已归档任务及其运行和日志历史的只读访问。
- 列表和详情的 `has_active_run` 明确给出布尔值，包括无活动运行时的 `false`；只统计当前任务的正数当前节点快照且状态属于活动集合的运行。进度是独立的可选字段，`0` 是有效进度，不能用是否有进度推断活动状态。部分写入响应在无法确定时省略活动标记；客户端仅在旧服务端未提供标记时兼容以进度推断。详情可返回已归档任务，其 `archived_at` 映射为归档状态，不能将其当作活动列表中的任务。
- 列表和详情在同一授权快照中返回布尔值 `has_queued_execution`，表示该任务有已排队、尚未关联运行的定时执行。它可与 `has_active_run` 同时为真。仅排队时不虚构运行状态、开始时间或进度。写响应可省略，旧响应缺失时不推断排队。
- `POST /api/v1/tasks/:id/cancel` 按任务 ID 取消当前活动执行和已排队的定时执行，保留未来计划。只有排队项时，初始待执行或已结束的任务可取消，清除对应调度租约，保留原任务结果、跳过下次标记和调度游标。迟到的同一时刻回调不能重新投递。没有可取消的执行时不报告成功，不能绕过其他执行所有者的有效租约。确认时说明任务范围与计划保留，提交后重新读取状态。
- `POST /api/v1/tasks/:id/pause` 在 `cancel_running=true` 时覆盖所有可取消的活动执行（包括 retrying、待执行/链式执行及任务状态已成功但恢复运行仍活动的情况）。暂停配置先持久化；若取消遇到并发冲突或执行服务不可用，分别返回安全的 409 或 503，并明确说明任务已暂停但取消未完成。调用者应检查运行状态，不得把失败响应当作暂停已回滚或取消已完成；原始错误仍可供内部识别。`POST /api/v1/tasks/:id/restore` 仅在请求体为空或仅含 ASCII JSON 空白字符（`" \t\r\n"`）时默认使用空 `target_path`；对非空请求体严格校验 JSON 对象，拒绝格式错误、`null`、非对象负载、重复键、未知键或大小写变体键、非字符串 `target_path`、尾随 token 及超限 body，均返回 `400 Bad Request`。
- API 只公开白名单 `executor_settings`、`executor_secrets_configured`，不输出原始 `executor_config`。Restic 排除规则 `[]` 显式清空；密码空值保留，非空替换保留原始字节（包括空白）。仅重命名等更新保留 Rclone 带宽/并发配置。
- 任务创建和更新均加密写入非空白 `executor_config`。Core 完成 Restic 兼容转换后、启动服务和调度前，将残留明文原样加密，包括已归档任务。存储加密只更新该列，保留 `updated_at`、任务修订和关联；已有密文沿用原格式。需要改写旧配置时必须显式配置持久 `DATA_ENCRYPTION_KEY`，开发模式的进程临时密钥也不用于改写。读写或加密失败时拒绝启动，重启会继续处理残留记录。升级操作和历史副本边界见[敏感字段保护](../../admin/security.md#敏感字段保护)。
- policy、模板克隆和导入均保留显式 `enabled=false`；policy 还保留 `verify_enabled=false`、`max_retries=0`。模板克隆始终禁用；省略字段才使用默认，零重试不自动重跑；持久化仍执行加密 hook。
- 策略仍被任一任务引用时，转为模板返回 409，包括任务已归档或同次请求清空策略节点关联的情况。任务创建和更新拒绝新绑定模板。既有模板关联可保留，模板可转为普通策略，已有调度仍按现有启用与暂停规则执行。
- 新 policy Rsync 目标为 `<backup-root>/.xirang/policies/<policy-id>/nodes/<node-id>`。持久化 ID 隔离 writer，不能靠 source basename 或可改节点名称。同步/改名不改已有 target；路径变化不证明历史数据已经迁移。Core 本地准入拒绝规范路径冲突、symlink alias 和祖先/后代归属重叠。
- 新建无策略 Rsync 任务省略目标或填写空白时，分配 `<canonical-backup-root>/.xirang/manual/tasks/<opaque-id>` 并在目标归属锁内校验、持久化；同节点任务各自独立。编辑保留已保存目标，覆盖导入匹配的无策略 Rsync 任务时，空白目标保留其已保存路径；显式目标沿用既有导入规则。预览对待分配目标标记待核验，实际导入持锁分配并在写入任务前校验。历史路径、策略目标和 Restic 默认不迁移。
- 多来源任务使用独立执行类型 `composed` 和版本化 `backup_sources`，保留每项来源的稳定 ID、类型、节点位置与备份内相对路径。支持文件或目录、SQLite 在线快照和指定库的 PostgreSQL 逻辑导出。相对路径碰撞在创建、更新、导入和运行前拒绝。同一目录与其内的 SQLite 文件同时配置时，文件采集排除活跃主库及 WAL、SHM 和 journal，由独立校验的快照提供指定输出。
- 多来源任务新建时暂停。管理员完成专用受管完整副本仓库设置后才能启用。一旦建立仓库绑定，后续普通编辑固定任务的节点和存储目标，来源清单仍由任务修订控制。手动与定时运行使用同一配置指纹和采集链路。临时工作区只属于当次执行，回收前须证明其他进程没有持有该工作区。来源失败或校验不通过时停止在目标写入之前。每个来源记录自己的采集时间，跨文件和跨数据库的统一事务时点需要应用额外协调。
- 多来源数据库采集由有期限的会话监督。SSH 失联导致续租过期后，源节点请求停止采集。取消和超时只有在获得对应进程退出及暂存清理的证据后才确认清理。若容器内进程未响应停止请求或连接无法带回结果，任务显示清理未确认，保留仍可能使用的暂存区。该运行不发布恢复点，也不进入失败自动重试。
- 受管 Rsync 和 Restic 的发布准备错误归入准备阶段，任务与运行记录只展示脱敏原因。执行后写入结果不明时停止自动重试，按[恢复点发布规则](backup-repository.md)核验。多来源采集完成不表示恢复点已提交。
- 节点 `backup_dir` 是备份目录标识。创建时留空按节点名称生成，编辑时改名不会自动生成标识。`PUT /api/v1/nodes/:id` 省略或传入纯空白值时保留原标识。历史节点的标识若为空字符串，编辑时必须填写有效标识，否则返回 400。显式保存不同的标识时，响应通过可选的 `data.warning` 提示已有备份数据不会自动迁移。任务继续使用各自的目标配置，节点编辑器指引用户到任务配置查看实际路径。
- 节点迁移要求相关任务禁用、无调度及无活动 durable run；只把独立归属的源复制到全新隔离目标，验证后在锁下重核归属、节点和配置再切换 DB。共享源及已有目标拒绝合并，保留原源。导入补偿只撤销本次写入的行，在目标归属锁内核对导入后的值以及恢复后的任务依赖、节点、策略与目标归属。并发变化、后来建立的引用或旧目标的新 owner 均阻断整笔补偿。
- 单个或批量删除节点时，节点若仍被启用演练的策略用作目标，返回 409。批量请求中的任一此类引用阻断整批删除。
- 单删和批删在同一删除事务取得节点和任务锁后，先检查活动执行、仍依赖任务或执行记录的恢复点、共享仓库访问绑定、未完成的清理与恢复引用。命中依赖返回 409，整批不改动。管理员可获知相关节点及可用的任务或恢复点标识，其他角色不披露越权信息。节点失联、任务停用或归档不会解除这些依赖。仅有已结束且无依赖的历史记录或已迁移任务留下的节点快照，不阻止删除。
- Restic `repository_version` 仅选择新仓库格式（默认/1/2），不是 append-only 或删除保护。旧 `append_only=true/false` 在加密配置边界分别幂等转为 2/默认，保留其他字段，冲突或非法值隔离诊断；旧字段只允许显式导入转换，不再作为运行时配置。删除保护须在存储后端独立验证。
- Rsync allowlist 依赖 Linux Landlock ABI 3、匹配本地/远端 helper 及私有 user/mount namespace；运行环境不满足时失败关闭，不能移除 allowlist 或自动授予 privileged。受管 hardlink staging 要预留完整树容量和传输空间。可选 Worker 的精确系统包版本影响工具链 fingerprint，Core/Worker 必须由同一发布源码重建并匹配；细节见[处理与导出](backup-processing-export.md)。

### 配置修复后的任务状态

传统 Rsync 任务已有可变预览恢复点且上次执行因写保护失败时，卡片和列表明确区分上次失败、当前目录关联和服务报告的写入风险。保留失败记录与执行入口，不能凭关联推断写入安全、执行成功或文件可恢复。其他错误及进行中的运行仍按各自状态展示。

任务或策略链接定位期间，状态、节点和搜索控件显示实际生效的无筛选状态，不覆盖保存的偏好。主动选择“显示全部任务”会清除定位和旧筛选，直接选择筛选条件则仅应用新条件。

任务页支持只读定位 `/app/tasks?taskIds=42`，多个任务用逗号分隔，策略入口保留。排查当前故障时按任务关联定位节点、策略及管理员可见的应用凭据，携带 `returnTask` 返回原任务，关联本身不证明失败原因。账户验证返回仅保留完整匹配的安全单任务地址，不重放操作。仅有数据库导出策略或修复摘要的 Rsync 任务查询数据库修复预览。历史写保护拒绝不证明当前仍受阻。管理员依据当前服务报告区分仓库不匹配和下一次备份可能受阻，独立于上次成功或失败。仓库不匹配时先核对存储，批量触发跳过并说明，可能受阻的任务在确认中单列。读取失败时旧报告不得授权关联。

管理员关联普通 Rsync 目录时默认仅关联。明确选择同时备份并确认后，只有关联成功且重读任务版本、节点、目标、活动状态、策略、权限和可变恢复点一致，才单独提交 `POST /tasks/:id/trigger?mode=backup&expected_linked_revision=<revision>`。服务端在普通备份预约事务重验任务修订、启用、空闲、无策略、传统 Rsync 和活动关联，沿用依赖、执行输入和权限检查。修订只接受单个规范正十进制，非法参数返回 400，非管理员返回 403，关联或版本变化返回 409。没有该参数的普通执行和受保护执行保持既有语义。拒绝或结果未知不自动升级权限或重发。关联、执行受理、执行完成和恢复能力分别核实。

创建回执未知时保留本次对话框内的草稿，只读回查任务列表，名称和节点相同只作为线索。回查失败不可继续提交，核对后须明确继续编辑。批量触发逐项显示跳过、拒绝、已受理和未确认。按任务及运行编号配对追踪，整批回执丢失或个别缺项时回查任务与历史，最近一次运行不得替代本次回执。已知运行编号的回执在读取暂时失败时仍显示已提交，并单独提示读取状态；后续单次或批量提交保留之前的回执，直到用户关闭。回执只属于当前身份会话，身份或角色变化时清除。

`active_run_status` 和可选 `active_started_at` 与活动进度来自同一条授权运行。等待执行、运行中和重试中优先于任务上的旧失败，时间与进度不可借用上次运行。手动执行回执丢失时回读任务，但不得从其他执行推断本次运行编号。启用请求失败后若任务实际启用，仍需区分调度同步结果。批量授权前后均重新读取服务端任务版本和执行资格，提交后的逐项结果仍以服务端为准。

任务列表与详情只读返回当前节点最近普通终态的 `last_finished_run_id`、`last_finished_status` 和匹配任务、策略、节点与当前目录的 `database_repair`。修复完成时间取已有 `ready` 记录的 `updated_at`。只有最近普通终态明确早于修复，且没有更新的未完成运行或身份冲突，才返回 `last_finished_relation=before_repair`。修复后新建的终态返回 `after_repair`。相等、跨越边界或证据不足保持 `unknown`。历史错误保留；修复前的失败不作为新目标的失败或校验结果。`ready` 不代表已有成功备份。

修复预览向管理员显示 `resumable_task_ids` 及影响范围，保留默认暂停和旧排队执行取消规则。单独点击启用只恢复任务资格和已有计划。另行点击立即备份才提交新请求。普通触发和受保护重试保留各自授权，不能以界面状态绕过硬暂停、策略停用、依赖或活动预约。批量确认后及授权返回时重新核对已确认范围，有变化时要求重新确认。接受新运行后按真实编号导航，缺回执不自动重发。任务级恢复入口仅选择恢复点；单次运行只有具备对应的受权恢复点时才显示具体备份链接。

### Cron 展示与时间基准

任务表格和卡片对定时任务展示原表达式和时间基准，手动任务不添加调度说明。服务端
`nextRunAt` 是下次运行依据。任务和策略的表达式没有时区前缀时按 UTC 执行，带
`TZ=` 或 `CRON_TZ=` 时按指定时区执行。报告计划使用服务端本地时间，不接受时区前缀。

新任务首次选择定时时，默认在浏览器当地每天 02:00 执行。例如上海浏览器生成
`CRON_TZ=Asia/Shanghai 0 2 * * *`。浏览器时区为 UTC 或无法取得可用时区时，生成
`0 2 * * *`。任务和策略从空计划或未指定时区的间隔计划切换到日、周、月计划时，
默认选择可用的浏览器时区。切回间隔计划时撤销自动选择，用户明确选择的时区保留。
打开已有计划不会转换时区。编辑已有无前缀的日历计划仍沿用 UTC，带前缀的计划保留
原时区，直至用户主动更改。任务切回手动时显式提交空字符串。

自然语言说明先识别可用的时区前缀，再解释恰好五段且日、月均为 `*` 的确定模式。
支持每分钟、1–59 分钟步长、每小时指定分钟、1–23 小时步长、每日固定时分，
以及固定时分或分钟步长配合 0–6 的纯数字星期列表。钟点按计划时区解释。
日期或月份限制、范围、名称、分钟或小时列表、越界值、描述符、未知时区及六段表达式
保留原表达式，不猜测含义。空白、`null` 或 `undefined` 显示未配置。切换语言即时更新说明。

任务和策略的编辑预估以浏览器当前时刻为起点，按计划时区匹配日历日期、星期和时分。
分钟、小时支持 `*`、范围内整数及从 0 对齐的 `*/N`（分钟 1–59、小时 1–23）。
日为 `*` 或 1–31，月为 `*` 或 1–12，星期为 `*` 或 0–6 的整数逗号列表。
日和星期均受限时取并集，否则只约束非 `*` 项。跳过不存在的日期和夏令时跳过的钟点。
回拨时同一钟点可能对应两个时刻，例如纽约秋季回拨日的 01:30。预估选取严格晚于
当前时刻的最早匹配项，按该时刻的实际 UTC 偏移显示。若浏览器当地偏移不同，另列当地时间。

搜索上界为浏览器当前时刻按 UTC 日历加五年，不含上界。范围内无匹配不表示永久不运行。
未知时区、名称、范围、描述符、六段等不支持的语法显示无法预估，不能仅凭此拒绝
服务端可接受的配置。预估不保证实际执行。可见页面每秒采样分钟变化，支持时钟前后跳，
恢复可见或聚焦时即使仍在同一分钟也刷新，不逐分钟自动播报。

任务和策略编辑器的可视化参数无效或自定义表达式只有时区前缀时，显示一条可见的
`role="alert"` 提示，隐藏预估并通知表单阻断保存。忙碌期间冻结控件并保留无效状态。
切换上游依赖禁用计划或外部替换计划时，按传入值重置编辑状态。报告编辑器折叠再打开
仍保留无效参数，直到修正、切换自定义、使用预设、手动输入或重置。

## 历史任务统计

`POST /api/v1/tasks/statistics/query` 经主认证与 `tasks:read`，请求仅接受
`metric/aggregation/filters.task_ids/start/end`，拒绝节点资源指标、`node_ids` 和客户端
ownership 字段。空 task_ids 聚合当前身份全部可读任务，不限于前端当前页；operator
按任务所属节点过滤，无 owned node 返回空结果。显式 task_ids 逐项检查归属，缺失或
任一未授权任务整请求 403，不返回部分结果或回退全量；admin/viewer 沿用全局读取权限。

窗口为 `[start,end)`，最长 30 天，单次最多读取 500000 行；响应为
`{series:[{name,points:[{ts,value}]}],step_seconds,truncated}`，无样本不补零，
触及行数上限提示缩小窗口。`task.success_rate` 仅支持 avg：分母为窗口内所有
finished_at 非空运行，分子为 status=success，不按当前 Task 状态或 verified completion
替代。`task.throughput` 支持 sum/avg，单位 Mbps，描述采样速率聚合而非累计传输量。
`task.duration` 支持 p50/p95/p99，仅统计正 duration_ms，按既有 nearest-rank
分位算法返回毫秒；不接受旧 `task.duration_p95` 别名。

任务页已移除历史运行三图统计面板，不再在任务页渲染该统计面板；后端 `POST /api/v1/tasks/statistics/query` 接口及上述授权/窗口/聚合/截断合同保持不变。可配置看板、面板 CRUD、指标目录及旧 dashboard URL/API 已退役，不提供兼容转发。
普通备份执行通过 `SampleWriter.BeginRun` / `RetireRun` 维护 `activeRuns` 显式运行级失败账本（配合有界 FIFO `unownedFailures` 与有界 `lastPersistErr`，`Stop` 支持 nil 安全退出）；在 `TaskRun` 终结写入 `success` 与各 `warning` 终态（含捕获警告、捕获目标校验警告与旧版校验警告）前，`computeRunAverageThroughput` 以脱离父级取消的有界 5 秒超时上下文（`context.WithoutCancel(ctx)`）调用 `SampleWriter.FlushRun(flushCtx, taskID, runStartedAt)` 同步排空队列并收集该次运行（含此前后台批量刷新）的持久化错误，再计算并记录 `throughput_mbps`；若刷新或平均吞吐查询失败，记录告警日志并安全降级为 `0`，不得阻断或失败化运行终结。
任务日志仅属于任务领域：`GET /api/v1/tasks/:id/logs`、`GET /api/v1/task-runs/:id/logs` 和 `/api/v1/ws/logs` 提供任务/运行日志，并继续使用 `tasks:read` 授权；安全审计日志由独立审计领域保留，不能用任务日志替代。

`GET /api/v1/tasks` 与 `GET /api/v1/tasks/:id` 从任务当前节点对应的普通终态 `TaskRun` 只读投影可选的 `last_finished_at`（UTC）与 `last_duration_ms`（毫秒）。运行必须有正数且匹配任务当前节点的 `node_id_snapshot`、非空 `finished_at`，并处于 `success`、`failed`、`canceled`、`warning` 或 `skipped`。排除恢复、演练和版本化基线迁移后，按 `finished_at DESC, id DESC` 取首条。校验状态来自当前节点最近一次普通执行，失败或取消不能沿用旧的通过徽标。没有符合条件的运行时省略这两个字段。PostgreSQL 使用 `pg_catalog.to_regclass('task_runs')` 按 `search_path` 探测表，数据库或表探测错误返回 500。

`GET /api/v1/tasks` 保留默认 `created_at desc, id desc` 和单独传入 `sort_order=asc` 时的 `created_at asc, id desc` 排序。支持显式 `sort`（优先于 `sort_order`）或 `sort_by` 使用 `recent_activity`（取 `last_finished_at` 与 `last_run_at` 较新者）、`last_finished_at` 与 `last_run_at`。排序与响应元数据使用同一条运行记录，SQLite 和 PostgreSQL 上的空时间戳均固定排在末尾。

任务表格和卡片在现有时间区展示最近完成时间（本地时区）和最近耗时。两项来自上述当前节点的同一次普通终态运行。任务运行中仍可查看此前已完成的运行。完成时间缺失时，两项都显示 `—`。完成时间存在但耗时缺失时，仅耗时显示 `—`。有效的零毫秒显示为 `0ms`，格式与概览最近任务一致。

已启动运行在终结事务中未显式写入耗时时，用该次运行的开始和完成时间补齐。显式零值不覆盖，启动前取消不伪造开始时间，旧数据不回填。执行记录按 `auto`、`cron` 等实际触发来源展示，无法识别时标为未知。可信的内置数据库导出和核验事件可保留标准文件名；普通节点输出和错误沿用严格脱敏。旧日志中已被隐去的内容不恢复。

保存后使用当前节点的完成信息。保存响应若省略该信息，同节点编辑保留已加载的完成时间和耗时。缺少当前节点的完成记录时，保存后读取任务详情。读取失败时保持未知，迟到的结果不得覆盖更新的任务记录。
已失效会话的保存响应不更新共享任务状态，也不产生共享告警。当前任务版本仍等于保存请求的预期版本时，应用成功的保存响应。已加载其他版本时，仅在两边的 `revision` 都可比较且响应的十进制 UnixNano 值更小时保留已加载记录。

### 任务日志读取与历史入口

`/app/logs?task=<Task ID>` 是任务级历史与实时日志入口，不定位精确 Run。
URL 的 `task/node/q` 优先于持久化偏好；带 `task` 而没有 `node` 或 `q` 时，相应
筛选使用全部节点、空关键字，不根据当前任务列表暗加节点条件。没有这些参数的普通
首次访问沿用已保存偏好；用户修改筛选保留无关 URL 参数和关键字原始空格。

指定任务不在当前列表中时仍保留该 ID 并查询可读日志，不自动切换全部或其他任务；
列表未就绪只显示 ID，加载成功且缺项后才说明“当前列表不可用”，列表错误单独提示。
缺项不证明删除或无权，归档任务可有保留历史，200 空数组只表示此次查询没有日志。
缺失目标也不展示其他任务的聚合进度；聚合进度仅用于全部任务视图。

首批读取失败不伪装成功空态或“已到最早”，提供显式重试。403 提示当前账号无法
读取，404 提示日志当前不可用；其他错误使用安全通用提示，不公开原始错误。
分页普通失败保留已加载记录与游标，可再次加载同一页；只有成功空页才标记末页。
首批或分页遭遇 403/404 时清空历史缓存，隐藏当前结果、关闭其全屏可见状态并禁用
导出和全屏入口；重试进行中或重试再次失败不能恢复拒绝缓存，只有当前范围首批成功
或切换范围才解除阻断。普通失败未发生权限阻断时仍保留已有可读行。

同一范围的分页单飞；切换任务、令牌或角色、卸载以及认证会话代次变化后，旧请求的
成功、失败和结束回调均不得污染新范围，也不得解除新分页的锁。读取和显式重试均
不写任务或重放执行，既有 admin/viewer 全局读取及 operator 节点 ownership 合同不变。

`/app/logs?task=<Task ID>&run=<Run ID>` 是指定运行的手动日志快照入口。只要 URL
出现 `run`，就必须恰有一个显式 `task` 和一个 `run`；两者均须为无空白、无前导零的
正十进制安全整数。缺失、空值、重复或非法标识显示非法链接提示，不继承保存的任务，
不读取任务／运行日志，也不连接日志实时流。

精确入口先读取 Run 详情，确认返回的 Run ID 及所属 Task ID 均与链接一致，才读取该
Run 的日志；配对不符不继续请求日志，不查最新运行、不退回任务日志。详情及首批日志
均成功后才允许展示正常结果、导出和全屏，成功空数组不证明运行未发生。任务列表
加载、缺项或当前状态不决定历史 Run 的可读性；不以当前节点名称补充历史行，也不
展示当前任务的进度、错误、全局运行计数或连接状态。

Run 视图不订阅实时日志、不轮询，即使目标仍在运行也只由用户“刷新”重新核对详情并
读取首批日志。刷新会清空旧快照、游标及已校验状态、关闭全屏并取消旧分页；失败只
允许显式重试。首批最多 200 条，旧页以最小持久日志 ID 为游标读取最多 120 条；非空
短页不表示完整，只有成功空页才标记末页。每页继续由服务端授权。403、404 或配对
不符清空快照并禁用导出／全屏；404 只表示当前不可用，不断言已删除。普通分页失败
保留已读行及游标，错误不展示原始诊断。认证过渡中不读取，令牌、角色、认证代次、
Run 范围变化或卸载均立即隔离旧行与旧请求；过渡结束且身份安装吻合后重新读取首批，
不重放被中断的分页或刷新。

Run 身份及筛选不写入普通任务日志偏好；仅使用 URL `q`（缺省为空）过滤已加载行，
忽略 `node`，重置只清关键字。“查看该任务全部日志”保留 Task ID，删除 `run/node/q`
并保留无关参数，以正常导航历史支持返回原 Run；非法链接的返回入口同时删除
`task/run/node/q`。查看器、全屏和导出使用同一已加载且筛选后的数组，不额外拉取全量
日志。Run 导出文件名包含 Task/Run ID，前两行标注身份及非实时快照性质；仅包含已
关联到该 Run 的日志，不代表完整执行证据。任务级导出格式保持不变。

两种入口均沿用当前 Task 节点的读取权限；Task 不存在时仅保留既有 admin 历史例外，
不改为按 Run 的节点快照授权，不新增执行、迁移或关联回填能力。

自动化执行历史复用同一精确入口，分别以“查看来源运行日志”传入安全记录中的来源
Task/Run 对，以“查看动作目标运行日志”传入既有 trigger 目标对；两组不互相替代，
不从孤立 Run、当前规则配置或任务列表补造关联。来源／目标策略链接复用现有
`/app/policies?policyId=<历史策略 ID>` 精确入口，缺项显示“未找到或不可见”。
源历史不预请求目标；目标删除、无权或读取失败不移除源记录，也不回退到最新运行、
任务级日志或其他策略。入口不改变上述授权、配对核验、手动快照及身份隔离合同；
安全元数据、来源允许名单和复制规则统一见[自动化执行记录](../../admin/automation.md#执行记录)，
不新增执行、通知投递、迁移或历史回填能力。

### 日志页诊断报告

日志页的“诊断报告”适用于单个任务或精确 Run。点击时固定已加载且筛选后的日志统计；
预览、复制和下载只使用同一份已生成文本，之后到达的日志、任务状态和语言变化不改写它。
任务级报告通过 `GET /tasks/:id/runs?page=1&page_size=100` 读取最近最多 100 次运行（含重试），
标明已含次数和总数，不加载更多日志；任一返回记录与任务不匹配时不生成报告。精确 Run 报告
复用已核对配对的详情，不读取其他运行或任务当前状态。两种报告都读取一次当前数据库备份检查，
单独成节且不用于解释历史运行；读取失败只写明未能读取，不阻止报告。报告区分每次运行留下的
事实与快照时的任务状态，并标明时区、日志时间范围、分页是否读尽和是否设置筛选。

运行的 `diagnostic` 仅接受闭合词表：阶段、原因、保护原因、备份范围、来源/目标类型、数据库类型，
以及是否开始写入、是否已核验。未知词值视为缺失，保护原因仅随 `legacy_fallback_blocked` 有效。
受管 Rsync 复制成功后，无论是未收到提供方提交证明，还是 Core 未能持久化该证明，都保留传输退出码和原租约。运行记录提交未确认，停止自动重试并等待原恢复点调和，不能把复制成功当作发布成功。

`publication_unconfirmed` 表示恢复点写入或提交未确认。诊断报告提示先核对本次运行的恢复点；
未派发的自动重试不消耗策略额度。
旧运行没有快照时显示未记录，不根据日志、错误原文或当前配置推断。服务端仅对没有快照且错误
完全符合已知形式的旧运行返回 `legacy_reason`（`legacy_fallback_blocked`、
`rsync_export_requires_directory`）；报告注明其来自旧错误记录，不据此补出具体保护原因、阶段、
写入或核验事实。已加载且筛选后的日志仅在匹配闭合模板时，按运行写入事件名称、级别、时间及
字节数、用时、重试次数；其余只计数。日志正文、错误原文、筛选内容、路径、节点/任务名称、账号
和地址均不写入报告，`XR-*` 错误码除外；需要原文时使用独立的日志导出。

读取期间或完成后，令牌、角色、认证代次、认证过渡或范围变化，以及历史日志遭拒，都会关闭
报告并丢弃迟到结果。普通运行记录读取失败可显式重试，仍使用最初固定的日志统计。剪贴板不可用
时选中预览文本供手动复制。原有日志导出格式不变。

### 批量结果的已加载快照

批量结果弹窗允许 admin、operator、viewer 显式复制当前身份已读取的结果行与已加载日志，
不新增写权限要求、执行事实或完整运行证明。复制保留当前任务与日志顺序，逐节点标注真实
节点/任务 ID、执行或派发状态及已有错误；派发失败、尚未确认不能被解释为执行成功。
批量确认固定任务及关联策略版本，授权前后重新读取并比较；缺少版本或版本变化时停止整批。提交时每项携带已确认的任务及策略版本，服务端在预留运行的事务中再次检查，变化项返回逐项错误，其他项仍可执行。旧版仅传任务 ID 的 API 保持原有行为及权限要求。
批量触发只将具有已确认运行 ID 的结果计入成功；明确错误计入失败，响应遗漏或缺少运行 ID 的任务标为未确认。失败及未确认项保持选中，用户可核对后再处理，不能把未确认当作失败或成功。
日志区分未加载、加载中、加载失败和成功加载的准确条数（含 0 条），失败提示不计入日志。
每任务沿用最多 50 条的请求限制，即使不足上限也不代表完整日志；折叠的已加载日志仍可复制。
复制不会展开任务、加载更多日志、分页、重试命令或改变任务执行、retain 与关闭清理语义。

角色变化保留结果行，但清空日志缓存、收起展开行；新角色状态读取成功前禁止复制，
之后重新展开才加载新角色可读日志。状态刷新失败、未知角色、身份不匹配或认证切换期间
禁止复制。批次、会话、令牌、角色变化，以及关闭或卸载会使旧复制完成反馈失效；
已发起的系统剪贴板写入无法撤销，不声称能够追回已写入内容。复制只提交点击时的本地
文本快照，等待 Clipboard API 成功后提示；失败可由用户再次操作，不自动重试或回退。

### 批量命令的显式重试来源

新建批次保存版本化、不可变的来源摘要；摘要绑定 Task/Batch/Node 身份和持久命令原始字节，
不包含名称、时间、错误或可轮换凭据。原命令仅保存在存活 Task 中，不增加长期正文副本。
历史批次只可查看和复制，不回填或猜测原命令。根任务预约前仍可编辑，但当前输入或任一运行
证据偏离原 Dispatch 后不能通过本功能重试；子任务预约和执行入口均绑定自己的不可变摘要。
显式重试入口不改变历史保留任务的普通触发行为；早于批次回执表、没有 BatchCommand/Dispatch
来源的历史任务仍按旧路径运行，不补造证据。已有永久派发或证据证明新来源却缺失必需关联时，
预约、执行绑定与终态仍失败关闭，不能降级为历史。

每次 v1 TaskRun 与 pending Evidence 同事务建立，执行入口核对预约快照，真实终态与证据
同事务提交。只有 SSH 明确非零、无 signal 的 exit-status，或可证 Start 之前未启动，才能记为
`exit_failure/not_started`；Start 错误、传输中断、取消、超时和缺失退出状态均不能证明安全重试。
既有自动重试次数和退避不变；同 Task 任一尝试为 pending、unknown、success 或来源不匹配，
即使后续明确失败也不具备资格。运行、日志及原任务清理不删除永久证据或已消费来源边，
也不能凭证据恢复已删除的命令。
链式跳过也须在同一事务内先建立 pending Run/Evidence，再写 skipped 终态与 unknown 证据及
下游 effects；不允许直接插入终态证据。根任务因依赖编辑产生的空摘要不能获得重试资格。
子批次即使走跳过路径仍受不可变来源约束，输入形状已变更时不得绕过预约校验。

`POST /api/v1/batch-commands/:batch_id/retry` 仅接受显式 `task_id/run_id` 来源集合及独立幂等键，
不接受命令、节点、名称或 retain 覆盖；写权限、专用 step-up/grant 见[凭据合同](credentials-access.md)。
服务端在 Batch→Task 有序锁内重核全部来源、当前归属及授权，整组失败整组回滚。
同一 Task 的同一失败 Run 最多关联一个新子 Task，不同请求者或不同 key 也不能重复消费；
再次明确失败应沿新子批次继续。同 requester/key 的同请求返回原子批次身份，不生成第二份任务或审计。
子批次继承 retain，提交后才派发，每次使用新 Batch/Task/Run 身份，不改变原批次。

明确未派发仅限 failed Dispatch、零 RunID、从未预约或运行且仍为初始 pending 的存活任务。
执行失败必须是最新存活 failed Run、永久 Evidence 的最新 Run，且全部历史均为同源已知失败；
活动任务、未完成 effects、禁用/归档、危险命令、来源变化或缺历史均拒绝。最新 Run 被清理后，
不得退回更早失败或从永久证据反造运行。GET 的 `retry_sources` 是只读状态提示，提交时仍须重核；
`retry_links` 保留全部已消费 task/run 来源对及子批次墓碑，用于未知提交后核对身份。

新操作创建与必要 `batch_command.retry` 审计同事务提交；审计只记录来源/子批次、计数和 retain，
不记录命令、摘要、凭据或 proof。已使用来源/证据永久保留，禁止擦除降级；升级必须排空旧写入者。

结果弹窗仅向 admin/operator 提供当前身份已核验的合格来源选择，同一节点不能重复选择。
确认展示全部目标、来源批次、失败类型和继承的 retain，多节点须输入数量，并提醒命令可能
已有部分效果、再次执行是新操作。确认后先重读整组来源；任一变化均停止，不自动缩减目标。
专用 proof/grant 与新幂等键只在本次操作内使用，不持久化命令或授权材料。

POST 已发出后遇传输失败、5xx 或无效成功响应，结果保持未知，不自动重放或换 key。
用户先读取原批次，通过冻结的 task/run 对与 `retry_links` 核对：同一存活子批次可打开，
已清理子批次不能重建，混合来源冲突禁止续交；确认无链接后才可明确续交同 key、同来源，
并重新获取授权。读取失败或来源已清理不能证明未执行。未知状态关闭时保留临时原批次，
关闭不代表取消远端执行；提交期间禁止关闭，身份变化立即阻止后续旧身份请求。

子结果使用独立批次身份轮询、日志、复制和 retain 清理；打开子结果不关闭或清理父批次，
关闭父结果前须先处理子结果。viewer 及缺少可信重试 metadata 的旧服务端响应仍仅可查看、复制。

### 通知页失败任务摘要

`GET /api/v1/tasks/failure-summary` 是只读的固定 24 小时摘要，经主认证和
`tasks:read` 授权；不接受窗口、筛选或分页参数。每次请求只读取一次服务端 UTC
`now`，按 `TaskRun.finished_at` 统计半开窗口 `[now-24h, now)`。仅
`status=failed` 且 `finished_at` 非空的行参与，对授权过滤后的行按 `task_id`
`COUNT(DISTINCT ...)`；同一任务多次失败仍计 1，窗口内失败不会被随后成功抵消。
warning、canceled、skipped、success 以及窗口外、未来或未完成的运行不计入。
成功响应使用统一信封
`{"code":200,"message":"ok","data":{"failed_tasks":0,"window_hours":24}}`（数字随统计结果变化），
并设置 `Cache-Control: private, no-store`；请求 body 和额外 query 参数均忽略，不改变固定窗口
或授权。ownership 查询或统计查询失败返回安全 500，不返回部分结果；请求 context 取消或
超时沿既有 API 约定返回 499。

摘要只统计当前仍存在的 `TaskRun`，不保证审计完整性；清理或显式删除历史（包括
创建很早但最近完成的运行）可能使数字减少，不恢复缺失历史，也不改变 retention、
显式删除策略或增加汇总表。查询不 JOIN 当前 `Task`，不使用 `Task.status`、
`Task.node_id`、`last_run_at` 或任务存活状态过滤，不返回任务 ID、名称或明细链接；
运行类别、触发类型及归档状态也不增加额外过滤。

admin/viewer 查看全部合格的现存历史，包含 `node_id_snapshot=0` 的
`legacy_unknown` 行。operator 只查看当前 owned node 集合与运行时
`node_id_snapshot` 的交集，且快照必须为正数；空 owned 集合成功返回零，绝不回退
全局查询。任务从节点 A 迁移到 B 后，旧 A 运行仍由当前拥有 A 的 operator 看到，
当前拥有 B 的 operator 不因此获得 A 的历史；同一任务在 A、B 都有合格失败时两方
各可计 1，而全局仍计 1，因此不同用户的数字不可相加。

该摘要的权限按执行节点快照解释历史，不使用单任务当前节点的 ownership 检查。
既有 `POST /tasks/statistics/query` 继续按当前 `Task.node_id` 授权，健康时间线的
既有 source/window/cap 口径保持不变；本摘要不恢复已退役的 overview.failedTasks24h。

## 持久化执行与调度

普通 TaskRun 创建冻结正数 `node_id_snapshot`，必须等于当时 Task 节点；`task_id` 与 snapshot 不可变。执行、恢复、演练、发布与准入同时核对任务 ID、节点快照及预期状态，不能只查询任意成功历史。snapshot 0 仅是迁移保留的 terminal orphan `legacy_unknown`：允许 `success|failed|canceled|warning|skipped`，状态不可变，所有可执行消费方拒绝它。活动/未知状态 orphan 或非正/不匹配 live Task 使迁移原子失败。

配对迁移 000069/000072 使旧升级和已有 69–71 安装汇合到此合同；含 legacy-zero 的 used-down 在修改 migration version 前拒绝。启动不 Force dirty；clean >=69 先后核对最小 Recovery schema，>=72 核对最终 trigger/PostgreSQL constraint，假同名空操作对象仍是 drift。通用迁移流程见[数据库规范](../backend/database-guidelines.md)。

执行租约、原子结束和 TaskRunEffect 持久化副作用保证重启可调和；批次幂等和派发回执避免重复边。历史重复 `(task_id, upstream_task_run_id)` 在标记 dirty 前拒绝迁移，须离线核实真实历史，不能猜测删除。使用过的 effect/批次回执禁止擦除降级。

- `000082` 保存私有不可变 cron occurrence 与执行备份配置 fingerprint，历史 NULL/空值保持未知。普通备份恢复要求匹配节点和 policy 执行输入；预约与执行入口使用同一锁定策略快照。
- 经主会话预约的单次普通备份在持久运行中保存其准入范围，公开触发来源仍为 `manual`。执行和自动重试沿用已核对的节点、执行器和备份配置绑定。配置漂移使本次运行或重试停止。该运行不会派发后加的任务链子任务。权限及页面挑战见[凭据与访问](credentials-access.md#临时凭据授权与终端)。
- `000086` 在本地、节点、资源、策略准入前先持久化唯一 `(task_id, scheduled_at)` occurrence；不同到期时间不合并。遇满额/busy 保留 queued intent，重启仍通过相同安全准入排空；在线调和和重启保留已知过期 `next_run_at`，不猜整个系统停机历史。
- 仅有持久身份、仍安全 pending 且旧 lease 已过期的 occurrence 可重新认领。running 或未知远端结果不能盲目重放。skip-next 只在 cron 执行入口事务消费，包括入队前/排队中设置；手动不消费，各 policy task 独立。相同 occurrence 重放不能在消费 skip 后再创建一次执行。
- 新 retry effect 的投递时刻用 `TaskRunEffect.NextAttemptAt`，普通 Cron 游标保持 `Task.NextRunAt`；旧未标记 effect 保持兼容解释。retry 拒绝也执行完整次数递增/耗尽逻辑，配置变化和取消不覆盖标记 retry 的普通游标。
- 本地未关联 Rsync 受安装级受管历史保护，且已明确查证缺少隔离备份授权时，本次失败不创建自动重试 effect，也不增加重试计数；保留普通 Cron 和显式手动触发。活动发布租约、身份冲突、隔离探测或数据库等其他失败沿用原重试规则。
- 优雅 shutdown 先封本地准入再等待，释放尚未启动 durable run 供重启；显式用户取消与停机释放分开。认领拒绝/启动前错误只释放当前 local owner。执行前拒绝、取消和普通终结均 Task→TaskRun 加锁并重新验证身份。
- 下游任务忙时链式 effect 可重试，不确认不存在的 child；禁用/归档下游保留 skipped child，重试耗尽仍是 failed effect。重放不复制同一上下游边。
- policy `max_concurrent` 在 DB policy lock 下跨节点/Core 统计普通 pending/running reservation，并在执行入口重核；全局 semaphore 独立。手动忙请求不生成延期 occurrence，Cron intent 不占配额但等待可用 slot；完成释放容量，禁用 policy 取消 pending 普通预约并记录 missed occurrence。旧非正限制保守按 1，API 拒绝负值；restore/drill 单独准入。
- 执行历史清理保留每个不可变 Rclone 资源键的最新实际写入证据，即使写入任务后来改用其他远端；避免旧任务的完成证据因覆盖记录被清理而重新变为有效。按持久化 `finished_at` 比较已知实际写入，完成时间相等或缺失时保留不能确定先后的记录；`no_start` 不作为后继写入，空状态不证明后继写入，`writing`/`unknown` 保持原有未决保护。更晚的已知实际写入可替代旧证据，既有任务级、恢复和其他引用保留规则继续生效；这不补造已经清理的历史。时间排序依赖各 Core 时钟正常，无法从这些时间推断未记录的跨进程时钟回拨或偏斜。

## 恢复页空态与导航

快捷续办通过 `GET /api/v1/recovery-plans/:id/guided-preflight` 只读查询当前管理员本人发起的快捷计划。状态与计划修订绑定。`draft` 仅在服务端预检期限内可由用户明确检查。`ready` 复用原预检标识及剩余毫秒数，不延长原期限。已持久化的安全阻塞返回 `blocked`，超过期限返回 `expired`，两者均不能据此认定计划已终止。继续恢复仍需核对原目标、确认范围和重新取得意图绑定的授权。

预检返回、阻塞、响应丢失和放弃验证均不清除快捷创建记录。原记录在有效期内保留到作业或可重开的提交地址已确认，或原计划已终止且按该计划查不到作业。明确停用前复查本人原计划和作业，按同一修订取消草稿或预检就绪计划。停用成功、冲突或响应丢失均须重新读取，执行先行则跟随原作业，结果未知不重发或另建计划。

修改窗口和原请求入口共用取消发送边界。发送前未读到完整计划或作业时，保留原修订与目标，只有再次明确选择停用才重新核对。目标、状态或修订变化不得据新值发起取消。调用取消接口前在原请求记录中同步标记计划标识，无法保存时不发送。

只有取消 POST 本身收到与服务端限流合同完全一致的拒绝，才可解除同一登录身份、原请求和计划的发送标识。中央请求层核对未重定向的 HTTP 429、JSON 闭合封装以及同值的正整数 `Retry-After` 和 `data.retry_after`。等待期仅保留在当前页面内存，期满不自动发送，用户明确重试仍须复核原计划、目标、修订和作业。刷新后按原请求重新查询，服务端限流照常生效。网络中断、不完整代理响应、普通服务端错误、取消后读取失败或读取本身被限流均不解除标识。仍有标识的请求在有效期内即使重开或刷新也只能复查原计划与作业，不得再次取消或恢复预检。

受控和快捷创建回执未知时只用 `GET /api/v1/recovery-plan-receipts/{kind}/{id}` 查询。`kind` 为 `controlled` 或 `guided`，`id` 是原恢复点标识，原幂等键仅放在 `Idempotency-Key` 请求头。沿用恢复权限、管理员角色和有效会话，按当前发起人、原创建端点、幂等键摘要和恢复点查唯一已提交计划。成功仅返回 `schema_version=1`、`kind`、`recovery_point_id` 和 `plan_id`，禁止缓存。无记录、他人记录和绑定不符统一隐藏为 404。未查到、读取失败、旧服务和非法回执保持未知，不用最近作业推断，不重放创建。只有明确的 `scan_pending` 可继续既有同键扫描轮询。

文件页按登录身份、入口、恢复点分别保留待确认请求。发送前在当前标签页 sessionStorage 记录随机幂等键、来源和用户标识、入口和目标类型、到期时间，快捷子集仅保存不透明条目标识。固定有效期 30 分钟，不保存路径、凭据、证明或授权。认证代次变化同步失效，关闭、离页或身份变化后的迟到结果不得导航、触发写入或覆盖其他请求。同一会话重开、刷新或返回原恢复点仅回读原计划。快捷续办锁定原来源与目标，直接路径沿用服务端绑定并核验末级目录名。预检、确认和授权要求不变。

受控恢复通过 `GET /api/v1/recovery-plans/:id/controlled-job` 查询原计划的作业，快捷恢复沿用 `guided-job`。二者沿用恢复权限并分别核对计划类型和当前发起人，仅返回 `schema_version=1`、`plan_id` 与可空 `job_id`。他人的计划或类型不符返回 404。此查询只读持久记录，不重新访问来源。受控执行前先核对原计划；执行响应不明时查原作业，查不到、查询失败或格式错误都不能证明未执行，不得据此重发。作业详情须与计划和作业标识一致。

关闭受控恢复窗口保留原计划及作业的 URL，并提供重新打开入口；执行中或结果未知不得丢失句柄或自动重开窗口。重新加载后已授权计划尚无已知作业时，用户可明确确认检查并取消原计划；先核对原计划和作业，以最新 revision 调用既有取消接口。取消与执行竞争或结果不明时重读原计划和作业，若执行已创建作业则继续原作业；仅服务端确认计划已取消、到期或被替代才允许重新选择并创建计划。替代计划保留原目标，并重新确认危险操作及授权，不重发未知请求。

外部条件不满足时保留目标，说明需由谁检查哪些条件。复查不替代危险操作确认或授权。文件交付、应用就绪和业务验证分别展示，演练记录仅为历史证据。

从停用的受控计划返回文件页时，导航状态只传递不透明的原计划和恢复点标识。重新读取本人计划与对应作业，确认计划已终止、没有原作业且仓库和恢复点相符，才可把重新选取的文件带回受控向导。目标节点、登记根、目标模式和冲突策略来自原计划，按当前授权列表复核；原地恢复仍须重新确认。此入口不自动转为快捷恢复。

目标绑定变化或计划过期导致预检冲突时，须由用户明确选择检查并停用旧计划。先读取同一计划、作业和授权状态，确认未执行后按当前修订取消可取消的计划，或确认原计划已经终止。丢失授权回执时只展示持久状态能证明的变化，不重用旧授权。新计划仍须明确选择、复核原目标与危险操作；页面刷新后若无内存选择，回到原恢复点重新选取，不能根据历史猜测范围。快捷计划创建超时（含 HTTP 408）保留结果未确认状态，不能自动重新创建。

恢复首页允许已登录且有恢复权限的管理员查看自己发起的快捷恢复。进行中作业和历史记录均从服务端查询，按发起人过滤后再统计和分页，换设备后不依赖本地存储。筛选条件、通知和链接均不授予读取其他用户作业的权限。身份切换时清空旧视图，迟到的响应不得展示。读取失败与空列表分别提示。

管理员和操作员可进入文件页选择恢复点，或浏览 URL 已选的恢复点。能浏览不代表能恢复。只读用户、未知角色和身份切换期间给出概览入口，不提示访问受限的文件页。未获准查看历史的账号不发送作业列表请求。

带合法 `taskId` 或 `recoveryPointId` 的文件入口通过既有路由保留上下文；只有任务号时由用户选择对应备份集。恢复 URL 承载 task/point/plan/job/inspector 和已选择恢复计划的 `guided=1` 标识，不允许路径、凭据和授权材料。快捷恢复链接可通过计划 ID 读取已有作业处理提交结果未知的情况，读取不会再次提交。已有隔离计划与作业按原方式继续。作业页按服务端记录展示已处理项数、写入字节、文件交付和启动状态。临时结果的有效期和实际清理状态分别显示。

文件交付、应用启动、就绪检查分别以对应回执为准。初次结果、复查、历史和通知中的就绪仅表示应用检查通过。业务数据仍须原账号登录、核对历史和读写验证，不收集应用凭据。执行未知时先核查目标环境，不引导重复派发。授权后的快捷计划创建仅对父目录权限不足、保护路径重叠及扫描输入超限返回封闭的 409 原因 target_permission、target_protected、guided_scan_limit，不透传路径、探测输出或内部错误。仅有启动请求不能证明应用已启动。启动已确认且只有就绪检查未通过时，成功复查应更新任务的当前状态、详情步骤、访问入口、历史列表和已有未读通知。更新在重新打开页面后仍然有效。最新复查明确未就绪或无法确认时撤销过时的就绪提示。其他失败、未确认的写入与取消不能被复查改为成功。

原始执行结果、停止阶段、结束时间仍然保留在执行记录中。复查不改变执行时长、授权、结果下载和清理资格，不能重新交付文件或重启应用。进度观察、工作器心跳和页面刷新分别计时。

受控恢复作业的 `pre_write_failed` 表示服务端在尚未派发写入、未 armed 的边界确认失败；页面显示“开始写入前失败”，逐项仍为 pending、已写入字节为零，不提供结果下载或把它解释为可自动重放。未知 failure category 整体拒绝映射，不展示底层路径、凭据或执行错误。isolated 的 job 完成与 ResultSet 发布、交付、到期清理分别按各自持久状态呈现；完整权威及生命周期见[受控恢复合同](backup-repository.md#受控恢复权威与运行时发布)。

## 传统应用感知备份

内置策略范围 `backup_scope` 的空值表示沿用历史配置，旧指纹不变。`database_only` 仅允许仍具备策略节点授权、模板与凭据相符的普通 Rsync，以空文件来源表示，由本次流式导出生成独占的 `directory_contents` 捕获并执行正式发布准入。实际恢复要求显式交付位置。`database_and_files` 保留真实目录语义。明确范围进入指纹与配置同步，普通手动空来源不得借用导出权限。自定义前置钩子不能与显式内置范围并存。

管理员经 `GET /tasks/:id/database-repair` 预览后，以修订及调度选择提交同路径 POST。按策略逐节点核对旧模板精确路径、钩子、绑定、历史运行及清单；任何冲突均禁止整组切换。新目录必须独占并核验身份，原目标保留独立归属和原运行引用。普通编辑、导入、调度、重试与归档清理不允许绕过。正式接入未完成时保持暂停，允许按真实状态继续。恢复调度不重放旧执行。已使用备份范围、旧副本记录或运行诊断的安装禁止直接降级。

新运行的安全诊断区分执行阶段、导出核验、写入事实和旧模式保护子原因。旧版只有固定可识别错误可返回 `legacy_reason`，不回填历史诊断。保护记录不能推断成可恢复性。

旧版单文件任务的修复预览在 `old_copy.configuration_changed` 和整组 `configuration_changed` 标识配置指纹变化，不能据此推断具体变化字段。原运行必须为最后实际写入的同任务、同节点、已核验单文件代次；后续未开始写入的失败不掩盖它。仅限仍具备内置模板、策略节点授权和独占规范目标的原任务，可以对已有的本地文件按原清单重新核验。修复确认再次核验所有受影响文件，并在锁内重读当前配置和清单，拒绝过期预览。`evidence_missing`、`evidence_conflict`、`copy_unavailable` 分别表示缺少有效清单、归属或写入状态冲突、原文件不可用。不得放宽普通恢复或远端执行授权。

同一策略存在任务或绑定后，普通编辑和配置导入不能直接跨越仅数据库与文件采集的边界。已修复文件的查看资格不依赖当前策略范围。节点迁移预检、暂存前和切换事务拒绝迁走已绑定受保护副本的任务。确认时只取消尚未派发的旧定时意图，活跃执行仍阻止切换。资产功能关闭时仍须按原准入检查实例历史和租约；不允许未关联写入时禁止跳过接入。

策略生成且仍关联该 SSH 节点的 Rsync 目录任务，在内置应用模板前置钩子为空或精确匹配历史自动模板时，按当次绑定的同类型应用凭据流式导出。保留原库范围和既有 SSH `task_hook` 用途、sudo、带宽、执行与钩子超时。不得在 Core 上替代执行节点命令。自定义前置钩子独立覆盖自动导出，明确提示数据库内容未经自动确认；自定义后置钩子独立保留，失败沿用告警。自动流程不执行旧固定路径清理命令。凭据轮换在同一事务锁定凭据、对照旧配置并只清空逐字段匹配的历史钩子。

策略编辑换绑时按原绑定识别自动钩子，拒绝旧界面回填失效脚本。通过任务编辑手动解绑或改绑策略时，任务来源转为手动，不继承原策略的自动导出授权。策略同步、同策略编辑和节点迁移不因此变更来源。SSH 流必须严格以导出命令的起止标记为界，登录输出污染、截断或退出状态不明一律失败。

八种模板的文件名及范围见[应用感知备份](../../admin/backup-recovery.md#应用感知备份)。Redis 必须确认实例、路径、保存应答、完成状态和已替换的文件身份，不能仅按等待时间或上次保存时间判定。MongoDB 直接流出归档。每次只向独占的暂存文件写入，核对非空长度和 SHA-256，失败、取消不复用其他任务的文件。

Redis 主机和 Docker 模板要求 `INFO`、`CONFIG GET` 与 `BGSAVE`，缺权限不自动提权。任务及运行的 `last_error` 使用固定脱敏提示。仅 Redis 明确返回 `NOPERM` 时报告权限不足（`XR-REDIS-001`），仅本次保存被接受、已完成、实例一致且状态为 `err` 时报告后台保存失败（`XR-REDIS-002`），不推断具体原因。无法分类的导出失败保留通用提示（`XR-REDIS-003`）。不能透传原始命令、凭据或响应。取消和超时仍沿用任务生命周期规则。

普通备份在源选择之外显式登记该文件，按原目录布局纳入 manifest。内置导出必需时，捕获失败禁止回退，目标核验失败必须失败并保留已写入的不确定代次，不能先通知完成。版本化发布在签署清单前核对同一导出物，不改变现有版本化准入条件、硬链接父点或历史恢复点。每次核验与可选抽样开关无关。验收须从最终产物导入独立空实例并读取本次业务数据。

## 旧版 Rsync 恢复

Legacy Rsync/Rclone 是可变当前树，不是历史恢复点；retention 拒绝破坏性的按年龄删除并记录安全理由。受管恢复点与 Restic snapshot 保留各自边界。升级或补证前先保全数据库、密钥、TaskRun 及独立备份副本；共享过的树可能已无法由任一历史 manifest 描述，不删除 dirty/失败证据或覆盖唯一可救副本来恢复资格。

Rsync 恢复必须找到当前配置 fingerprint、node snapshot 相符的成功普通备份及 verified capture generation。`000083` 记录 directory-self、directory-content、single-file 布局、由源端选择的 manifest 和恢复 source-run 绑定；不能统一补斜杠或换根重套排除模式，不能把节点同名路径当 Core 来源。缺源、枚举/哈希失败不是空成功备份。

恢复先在 Core 私有临时目录复制被选来源，验证暂存的内容、文件类型和 link target，完成前不创建/修改节点目标；传输仅用 verified staging，不重读可变来源。使用内容比较修复同大小/mtime 的损坏，不因此删除节点文件；恢复后仍核对 Core 与节点证据。空间不足或校验失败在目标写入前结束。

v2 manifest 对路径、逻辑根、link target 用 Base64 保留字节，哈希和路径分离、链接名和目标分离；DB root sidecar 按版本编码，不把非 UTF-8 文件名写入 PostgreSQL text。中文、换行、非 UTF-8、反斜杠、字面转义、链接箭头及目标末尾换行不改变身份。v1 manifest/raw root 继续按 v1 读取，不重写/补猜历史；旧 writer 不理解 v2，升级前排空。

取证独立于可选 policy sampling，`verify_enabled=false` 不授权无证据代次。取证上限/失败本身不阻断普通传输，但完成后只能 warning、不可自动恢复；只读 capture 期间取消且从未开始写入不弄脏前代。真实写入失败/中断保留不确定代次，不能借旧 success 背书。

Rsync 取证命令失败须保留失败阶段、底层原因、退出码（已启动进程时）及有界、脱敏的 stderr 诊断；任务历史和日志应能区分源文件消失、权限拒绝、空间不足、启动失败及取消/超时，不能统一抹成 `evidence copy failed`。错误链保留供调用者识别；stdout 文件清单不作为错误详情。输出超限须明确标注，凭据及完整或被截断的 PEM 私钥仍须脱敏。

普通 legacy Rsync 备份先按原源布局与排除规则复制到本次私有暂存树，由同一次复制的
Rsync 操作记录确定选择集合。记录本身不证明完成：仅在退出码为零、记录与树双向匹配、
类型和哈希验证通过后生成 manifest；目录根可按已确认布局补齐，不能以遍历目标补猜缺失子项。
正式传输使用同一暂存树并按内容比较，不重读活动源、不换根重套排除规则，也不改变任务
配置指纹、节点身份或历史恢复语义。暂存权限仅授予本次所属目录，目标 allowlist 继续生效；
成功、失败及取消完成后均释放暂存树。准备副本同样受任务超时、带宽和证据大小限制；带宽限制
只作用于读取来源的准备副本，暂存树到目标的 Core 本地复制不再限速。
通过 SSH 拉取捕获副本时启用 Rsync 压缩。Core 接收捕获副本和私有增量基准快照时，
为普通文件补齐所有者读权限，为目录补齐所有者读和遍历权限，保留其他权限位。
源节点权限不因备份改变。正式副本保留 Core 捕获时的权限，恢复可能带回这些新增的所有者权限位。
取证失败且任务继续执行时，在回退传输前记录脱敏原因和即将重新读取源的提示。
目标已是真实目录时，先把它按目标 allowlist 读取、复制到本次 0700 私有目录作为快照，再以该快照为
准备副本的只读 `--copy-dest` 增量基准：未变文件本地复制、变更文件只传差异，不能退化为每次全量下载。
不得直接以可被他人修改的目标作基准（rsync 复制基准文件后不复核字节）。有基准时须加 `--checksum`
（同大小/mtime 的损坏不得进入证据），无基准时不额外全量校验；快照失败只记 warning 并改为全量捕获，
取消/超时仍按捕获中止处理。操作记录须用双重 `--itemize-changes` 列出含基准命中在内的完整选择集合；
隔离模式下基准须为固定描述符的目录且仅授予读取，`--copy-dest` 必须按参数语法恰好一次等于该基准。
复制中源文件消失等非零退出仍保留错误，不能把部分副本标为成功；取证失败后的普通传输与
warning 合同保持不变。副本保证传输字节与本次证据一致，不代表活动数据库的事务一致性快照。
捕获过程耗尽执行时限应记为 failed 并保留超时及底层诊断，不能记为用户取消；用户取消仍走
原取消补偿。两者在正式传输尚未启动时均不得弄脏前代，未开始任何工作的入口补偿语义不变。
准备副本期间按固定间隔记录已接收字节与耗时；仅在无 `--copy-dest` 增量基准的全量捕获时以 10 秒间隔按树已接收字节增量及传输结束总字节增量上报安全吞吐采样（有基准时抑制该树字节采样，避免把本地复制基准字节误算为网络传输吞吐）；尚未写入数据时记 info（比对文件清单/校验和），已有数据后间隔内无新数据记 warning，不能只留一条开始日志；停止心跳不得等待完整目录遍历。该进度采样不改变 `--itemize-changes` 标准输出契约，也不改动 Linux Landlock 或 helper allowlist 边界；受管 Rsync 发布执行器（`RunWithPublication` / `PublicationProgress.OnRsyncProgress`）及 `RunWithProgress` 只要启用 `onProgress != nil` 或命令包含 `--info=progress2`（含无进度回调的导入基线等发布命令）即挂载 `rsyncTreeProgressWriter`，通过整行锚定的 `rsyncTreeProgressLinePattern` 严格识别完整 `--info=progress2` 进度行以触发进度回调并将该类进度行从诊断输出字节上限（`rsyncTreeOutputLimiter`）中剥离。
Rsync SSH 传输须设置连接超时和 keepalive，静默断开的连接应在分钟级失败并保留诊断，不能挂到任务超时。

## 旧版 Rclone 可变代次

Legacy Rclone 没有 immutable snapshot，也不使用 Rsync manifest。Prepare/前置条件完成后，在调用变更 executor 前才持久化 `writing`；明确失败成为 `dirty`，模糊完成、crash 或未知停止保留 `unknown` hold，完整成功才成为当前 `verified` head，仍不代表历史对象版本。

只有明确未启动证据能写 `no_start`：含 Prepare 失败/取消及可证明的 dial/lookup/start 前失败，也含同 owner 已 running 但未调用 Provider 的证明。不能根据 canceled 状态或错误文字回填；restore 只跳过可证 no_start，不跨越模糊历史 head。SSH 取消请求停止、必要时宽限后关闭所属 transport 并等待，但连接关闭/lease 到期不是远端 writer 已停止证明。

Rclone/Restic 兼容流式命令与 Restic 密码文件命令正常收尾后保留真实退出码，迟到取消不再改写结果或关闭复用 client；真实取消仍按未知处理，不能据此判定未启动或安全重试。取消认领与各 runner 模式合同只在[备份仓库](backup-repository.md)的 SSH runner 生命周期条款维护。

未决写按不可变 resource identity 划定冲突域；共享 Remote/namespace/node 证据的其他 Task 也阻断，独立资源可运行。缺可证 resource key 的历史保留节点/资源不确定 hold，不从后来配置或标签补猜；改配置或另建 Task 不能绕过。

管理员 `POST /tasks/:id/reconcile-legacy-rclone` 仅记录操作员确认，不负责远端探测/停止。必须有 task-write 权限、暂停任务、精确 `task_run_id`、`remote_stopped=true` 和 1–1024 字符安全 reason，实际确认原/外部 writer 停止并保留独立副本。事务拒绝 live/unbounded owner、active sibling、不匹配或非 eligible writing/unknown；放弃的 active writing 还要求明确 expired lease。按 Task→TaskRun 锁定，fence 旧 owner，必要时结为失败，改选中代次为 dirty 并原子保存 actor/confirmation 审计。审计失败回滚，原诊断保留；不自动恢复、重试、选旧 success 或标 verified。逐条清除 hold 后显式重新运行完整备份才可建立当前恢复来源。

历史 cleanup 在同一事务锁 Task 并重核谓词，保留每任务/节点最新非空代次（含 dirty）、所有未决 writing/unknown、restore source binding 和 active drill source；活动 successor 不能淘汰前一 final generation，避免 no-start 清除临时 dirty 后丢失前代。预约在同锁下重新解析来源；不能清除较新 dirty 令旧 success 复活。仅无引用且被替代历史按 retention 清理。

## 任务历史动态保留

任务执行与流量历史的清理期限通过同一 Settings 服务每轮动态解析，整轮固定 UTC cutoff，沿用一小时成功清理节流。读取失败或非法值时不删除、不推进成功清理时间，下一次既有调度可重试。任务执行记录的清理继续保留活动记录、未决 effect、代次、恢复与演练引用保护；流量样本沿用自身的分批删除条件，不共享任务执行记录的代次锁。默认值、范围、`0` 禁用及 DB → 环境 → 默认优先级见[环境变量](../../env-vars.md#数据保留)。
只要 `RecoveryPoint.producing_task_run_id` 持有某个 TaskRun 的引用，该 TaskRun 就优先于普通任务历史 retention 保留：自动清理不得删除该 TaskRun，也不得删除其 TaskLog 或解除其 Alert 关联。保护不按 RecoveryPoint 的 semantics、state、retention_until 或 hold_state 缩小；没有 producer-run 引用（包括 `NULL`）的 RecoveryPoint 不保护任何 TaskRun。无引用历史继续按上述普通规则清理。

迁移预检与执行对受影响的策略任务使用相同的停用、空 Cron 和无活动运行要求。复制须检查本地目录与新目标，执行时重新确认归属和隔离。策略可信度保留历史演练证据，不推荐生产演练。

## 恢复演练准入与证据

**当前生产演练传输未启用。** `POST /policies/:id/drill-trigger` 返回 unavailable，不创建演练 TaskRun、不启动计划演练；UI 不提供手动触发/启用执行入口。以下是现有存储/准入/证据和未来启用仍须满足的合同，不代表生产执行已验收。

演练 reservation 对 source/sandbox ID 排序去重，同事务锁全部节点边界、检查两个 Recovery lease 并建立 TaskRun/Evidence。执行入口从 immutable TaskRun 获取 source，锁相同节点集、复查 lease，并原子 pending→running 与 evidence start。Recovery 准入拒绝任一端上的 active drill；分裂 pair 保持关闭直到持久调和。source=sandbox 只锁一次；无 admission 实现/节点边界即 unavailable，即使 transport 存在也不例外。

`restore_drill_evidences` 每 TaskRun 唯一，身份含 policy/task/run、可选 source run/snapshot ref、sandbox node/name/path。保存 top-level status、failed step、confidence eligible、start/finish/duration，以及 restore、verify、post-verify、cleanup 的独立状态、时间及脱敏错误。policy `latest_drill` 仅扫描摘要，TaskRun detail `drill_evidence` 返回结构化详情；非 drill 或历史无记录返回 null/省略，不能 500。

只有完整成功且 cleanup 成功或跳过可 `confidence_eligible=true`；failed/canceled/pending、post-verify/cleanup 失败及异常终止均 false。危险 restore path `/`、`/etc`、`/usr`、`/bin`、`/sbin`、`/boot`、`/dev`、`/proc`、`/sys`、`/run`、`/var/run` 及其子路径在 restore/cleanup 前拒绝；记录对应 `restore_path/cleanup_boundary`。restore、pre_verify/verify、post_verify、cleanup 失败保留独立 failed step，不伪装成功。

operator 触发和读证据须同时拥有 source task node 与 sandbox，共享 policy 不授权未拥有 source。`allowedSourceNodeIDs=nil` 仅表示内部/admin/cron 不限；非 nil 空数组表示无授权源且失败关闭。只拥有一端不得泄露另一端 TaskRun ID/证据。

证据写入和响应都脱敏，包括 legacy task/task-run log、detail、WebSocket backfill；命令 helper 对外包装错误前隐藏非空 stdout/stderr。前端映射 `latestDrill/drillEvidence`，保留 trigger type `drill`，详情必须加载 detail endpoint，不拿列表缺字段宣称无证据；缺字段安全回退，phase/i18n 同步。

配对 000074 保证同 task 最多一条 `pending|running|retrying` Drill；历史重复在 dirty 前原子拒绝，TaskRun/Evidence 成对核实修复后可重试，used-down 不可删证据。回归须覆盖两端权限、危险路径、全部 phase 失败、无 evidence、真实详情加载；双引擎 reservation/start 与 Recovery 两顺序竞态要求持锁的真实阻塞证据：SQLite BUSY/LOCKED，PostgreSQL Lock wait 且 `pg_blocking_pids` 含精确 holder。共享 start channel/预置 lease 不代替并发证据；预约后出现的 out-of-band lease 与正常 Recovery 准入分开测试。

## 完成事实、RPO 与回归

多来源任务的运行快照保留 `composed`，已提交的受管完整副本按仓库提供方 `rsync` 记录完成事实。SLA 报告在节点与开始时间窗口内按[备份健康](alerting-health.md)相同的执行类型和触发来源统计尝试，包含多来源失败和每次重试。成功数依据已验证完成事实，失败数与失败排行依据运行状态 `failed`。

freshness 只来自可证 legacy transfer completion 或已提交、严格 Task/TaskRun/node lineage 和 Provider evidence 的 managed RecoveryPoint。普通 command/维护成功、pending/warning/失败、restore/drill、imported baseline 及不可证明历史不建立 verified backup completion。`000087` 清旧 `Node.last_backup_at` 投影后只从可证 committed point 重建，未知历史保留 unverified 引用，不猜测/丢弃；node health 按 `(completed_at,id)` 在 DB 选择每授权节点最新 verified completion，不删 immutable history。

SLA 报告的 RPO：每个设置正数目标的策略，合并其关联任务最近 20 条 verified completion，按 `completed_at` 排序，取相邻最大间隔的整数分钟；不足两条为未知，不可当零且该目标不达标。RTO：该策略最新成功 `trigger_type=restore` 的 `duration_ms/60000` 整数分钟。报告 actual 取有关策略最差值，全部有目标策略都 `actual<=target` 才达标，无任何目标返回 null。当前实现先用报告节点作用域选策略，再读该策略所有任务；这两项不按报告 period 起止时间筛选，也不是距现在的 freshness。这些事实来自 `reporting/generator.go`，不能再描述为 TaskRun started_at 的间隔。

SLA 历史报告展开后在失败排行之前显示实际 RPO/RTO（分钟）与达标状态，并说明上述统计口径。实际值为零时显示 `0`，缺失时显示“未知”；有实际值且 compliance 为 true 才显示“达标”，false 显示“未达标”，缺失 compliance 显示“未评估”。实际值缺失且 compliance 为 false 时附“缺少足够证据，未判定达标”；实际值缺失但 compliance 为 true 的不完整响应只能显示“未知／未评估”，不得显示通过状态。历史 null 不等同于“未配置目标”，页面不补零、不额外计算或请求另一套指标。

仅在读取成功后判断是否缺少证据。读取策略关联、策略、相关任务、已验证完成事实或成功恢复记录出错，整份报告生成失败，不新增报告、不发通知、不改写历史。成功查询但没有成功恢复记录时，已配置的 RTO 仍为未知且未达标。期间没有纳入统计的运行时，外发摘要说明无运行样本，不将成功率和平均耗时写成零。有运行时保留真实的 0% 和 0 毫秒。

升级前备份数据库、密钥和独立备份树，停止并排空旧 Core/executor/publication/reconciliation worker；同 migration version 也不能证明旧 writer 可理解新证据。used schema 禁止以删除事实、强制版本或旧 binary 降级绕过 hold。后端 focused 回归覆盖 CAS/override/显式零值/导入补偿、cron 去重/跳过/重启/配额/链式 effect、immutable snapshot、旧版 capture/byte path/staging、Rclone no-start/未知/跨任务 hold/原子 reconcile、cleanup 来源引用、完成事实与 RPO；涉及持久化竞争须双引擎与 race，前端覆盖配置冲突、安全 DTO 和证据 detail。实现验收、CI 与真实部署恢复各自举证。

### 报表调度预估

`GET /api/v1/report-configs/schedule-preview?cron=…` 继承主会话认证、API 限流及
`reports:write`（当前仅 admin）权限。它只读取表达式和服务端当前时间，不查询或写入
报告配置、报告、审计、proof/grant，不生成或投递报告。唯一 `cron` 参数须恰好出现
一次、原始解码值不超过 512 字节、trim 后非空且为五段；未知、重复或非法 query 返回
安全 400。合法五段但不可匹配返回 200 `no_match`，不增加配置保存校验。
取消/超时在 handler 返回安全 503，内部失败返回通用 500；handler 响应均 `no-store`，
认证、权限及限流前置拒绝沿用既有中间件合同。

报表保留每分钟 ticker 的服务端本地时区与现有简化 matcher，而不是任务/策略的标准
Cron：月份必须是字面 `*`；其余字段为 `*` 或现有 `fmt.Sscanf("%d")` 数字前缀，
日/周同时限制按 AND。步长不按标准 Cron 解释，数字开头的列表等仍保持历史部分 token
语义。预估不修改 matcher、ticker、编辑预设或保存行为。

成功信封中的 `evaluated_at/expires_at/timezone/search_until` 给出评估时间、当前分钟
结束的失效边界、服务端 Location 标识和五年搜索上界（不含）。`match` 的空 reason
配合 `[window_start,window_end)` 一分钟窗口；当前分钟匹配时返回当前窗口，否则返回
最早未来窗口。`no_match` 的两个窗口均 null，原因仅为 `unsupported_month`、
`unmatchable_field`、`horizon_exhausted`。所有时间保留服务端 RFC3339 偏移；
Location 为 `Local` 时不得推断 IANA 时区。窗口不代表 ticker 精确秒相位、启用状态、
执行次数或生成/投递保证。

前端只在显式点击后请求，单飞且不自动重试；404 显示服务端不支持，不使用浏览器
估算回退。响应整体验证后保留原时间字符串，语言切换仅重译。有效期使用
`expires_at-evaluated_at` 扣除整次请求 RTT 后的单调时钟，不由浏览器绝对时间决定。
到期、隐藏或失焦立即清除窗口；表达式、配置、开关状态、令牌、角色、会话代次或
认证过渡变化使旧结果失效并取消请求，迟到响应不得污染新会话。恢复可见、聚焦或
认证过渡结束不自动重发；预估成功与否不阻止编辑或保存。
