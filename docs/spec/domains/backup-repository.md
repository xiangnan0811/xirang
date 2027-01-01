# 备份仓库与恢复点发布

本合同覆盖 `backend/internal/backupasset/{provider,repository,publication,runtime}`、`fileaccess`、任务执行器以及版本化 API。保留与物理删除由[生命周期](backup-lifecycle.md)拥有；有效开关由[启用条件](backup-enablement.md)拥有。

## 包依赖与执行器映射

| 包 | 唯一职责及依赖边界 |
|---|---|
| `backupasset` 根包 | 只拥有领域类型，不承担运行时组装。 |
| `backupasset/provider` | 可依赖根领域类型；不得 import Gin handler、`task/executor`、runtime、Repository、Task 或 API 包。 |
| `backupasset/repository` | 编排领域服务和 Provider registry，消费类型化访问绑定。 |
| `backupasset/publication` | 定义与具体 Provider 无关的端口。 |
| `backupasset/runtime` | `cmd/server` 之下唯一的备份资产组合根。 |
| `fileaccess` | 独立于 Gin、GORM、model 以及 backup/task 包；不得查询数据库或读取 `FILE_BROWSER_ALLOW_ALL`。 |
| `sshutil` | 承载 Provider 与 task executor 共用的 SSH auth/dial/runner 机制，不在两侧重复实现。 |

Task executor 到 Provider 的映射只能在 `backupasset/repository/binding.go` 中发生。其他 Repository service 文件必须使用映射后的类型化 binding，不得根据 `Task.ExecutorType` 分支。扩展 Provider 时保持窄端口与此依赖方向，不能把 Task 配置解释散布到 Reader、reconcile 或 lifecycle 消费者。

包依赖和映射位置要有编译/源码边界回归：拒绝上述禁止 import，枚举 Repository 中 `Task.ExecutorType` 的分支并证明只在 `binding.go`，检查 `fileaccess` 无数据库和 `FILE_BROWSER_ALLOW_ALL` 依赖。仅接口行为测试不能替代这类边界检查。

持久化的 tagged publication attempt／provider commit 由现行共享 decoder 严格分派，拒绝未知／重复字段、尾随 JSON、不支持版本、未知 Provider、Provider／分支错配及混合分支。特定 Provider 的消费者还须通过类型化 accessor 拒绝合法的其他 Provider 证据。Restic 运行时构造／重建类型化 attempt 和 commit；Rsync 持久 locator 的 attempt 解码与其认证 commit marker 是不同入口，不能用 tagged commit 的便利包装代替 marker 的摘要、HMAC 与身份验证。

多来源任务使用独立的受管 Rsync 完整副本绑定。管理员在暂停的新任务上完成目标、工作区和任务修订校验，为该任务建立独占仓库。发布接受本次运行拥有且已完成采集的 Core 本地目录。所有来源均成功后才调用写入端。功能关闭或受管绑定缺失时拒绝运行。恢复点的认证内容清单覆盖保留路径 `.xirang-sources.json`，其中记录各来源的稳定 ID、类型、当次相对输出映射与采集时间。新多来源绑定和发布尝试固定根身份方案，以认证仓库标记、设备号和 inode 绑定原目录，使原目录在同一主机上重新挂载后仍可验证。每次操作继续核对当前描述符的挂载身份和路径，删除及缺失回执同样要求认证根目录。

受管 Rsync 和 Restic 仅在明确尚未调用发布策略执行阶段时按准备失败拒绝。准备可能已经创建暂存目录。来源证明、传输进度、空完成状态或没有提交记录均不能单独证明目标未写入。准备失败按实际阶段提供脱敏原因，仓库根身份不匹配时继续拒绝，不自动重绑或重建目录。

已绑定的多来源任务在采集前只读打开原仓库根及控制目录，按本次绑定原有身份方案核对标记与目录身份。身份不符或无法验证时停止采集，只报告脱敏分类。发布准备时再次验证仓库根和来源隔离，采集前检查不能替代此次验证。

执行后缺失或矛盾的完成证据按写入结果未知处理，交给现有调和流程并抑制自动重试。受管 Rsync 已知传输退出码为零但提交失败时保留原期限和租约，等待调和核验精确提交，不能直接发布、当作未执行或重放。Restic 已知成功但缺少有效摘要时仍遵循下文的传输与发布分离规则。

## 身份、密钥与读取边界

- `entry_identity`、`recovery_cleanup_ownership`、`rclone_preflight_identity`、`search_token` 是安装稳定密钥域，`Keyring.Rotate` 必须拒绝。KEK 轮换只能重新包裹，不能改变密钥材料。丢失时不得静默生成替代；Entry ID 支撑深链接与用户引用，更换需要明确兼容方案。Rclone 预检身份独立于可重建的 Search 域，用于持久 binding/历史 attempt 的私有身份摘要，不允许 rebuildable 替换或 lost 转换。Runtime 无论 Search 是否启用，均先重新包裹再初始化该域；缺表、lost、历史无 active 或解包失败拒绝启动。完全删除某域全部历史无法与首次安装区分，恢复仍要求匹配数据库与 KEK。Search、Entry、Cursor、Audit、Derived、Export 和预检身份域不复用。
- Provider locator 和 access binding 只在进程内部使用并保持 `json:"-"`。Provider 读取 HTTP 只接受不透明 Xirang ID，不接受路径、remote、仓库字符串、shell 片段或凭据。快捷恢复允许的目标路径输入及其授权边界单独见[快捷恢复交付](#快捷恢复交付)，不赋予 Provider 定位器输入或任意写入权限。
- Restic 使用完整原生仓库/快照身份。可变 Rsync/Rclone 使用 Task 范围、带盐且域隔离的 HMAC 身份，不能跨 Task 自动合并。共享 Restic 仓库也不合并所有权。
- 保留的 active binding 通常要求指向未归档 Task，当前 Provider/Node 血缘须匹配加密绑定。漂移在 probe 前拒绝，保留原 Repository/link/binding。替换必须指定精确 Repository 并显式 `replace_access=true`。已提交的多来源点以其冻结的任务运行、保留链接和加密绑定授权精确历史读取，支持任务归档后的 Catalog、内容和受控恢复。写入仍要求当前活动 Task 和精确绑定。
- 窄端口为 `RepositoryProber`、`PointLister`、`EntryLister`、`EntryStatter`、`SequentialReader`、可选 `RangeReader`。每次读取携带绑定 Repository、capability revision、source revision 和私有访问的 `ReadSnapshot`。分页有界并签名；顺序读取要求 `MaxBytes>0`，Range 要求非负 offset 和正 length。
- 本地严格读取使用 `fileaccess.Tree.List/Lstat/OpenRegular/OpenRange` 的句柄相对约束，不跟随 symlink，不得先验路径后自行打开。SFTP 采用严格相对 locator，在打开前、打开时、结束后验证 containment/type/source；已验证 SSH/SFTP 服务端仍是基础设施信任边界。
- 绝对路径、NUL、dot-dot、歧义 locator 在 I/O 前拒绝；特殊文件只可按类型列出，不能读取。源/根/对象在读取期间改变返回 `mutable_source_changed`，不能把部分内容作为成功。
- Provider 命令仅使用服务端固定工具/操作枚举、独立引用的参数和有界输出/记录/条目/时间/并发。Restic 密码使用一次性秘密 stdin；Rclone bound config 使用下述命令独占临时文件。流持有许可直到进程 join、配置清理及 close 完成，并传播 wait/cancel/limit/invariant/cleanup 错误。取消必须关闭自有句柄/会话并 join goroutine；本地 join 不等于远端已退出。
- Restic 密码只通过一次写入 `/dev/stdin` 传递，不能进入 argv、环境变量或临时文件。Restic snapshot `latest` 或前缀在命令执行前拒绝；Rclone Range 语义未证明时保持 `OpenRange=false` 并返回 `range_unavailable`，不能由通用 reader 猜测支持。
- `provider_operation_timeout`、`provider_max_concurrency`、`provider_metadata_limit_bytes` 从 `backup_assets` 动态配置读取；`RESTIC_BINARY`、`RCLONE_BINARY` 是重启生效的可执行文件选择。SSH purpose 为 `repository_probe|repository_list|repository_read`。
- 注册读适配器不赋予写权限。发布与 `PointDeleter` 必须单独注册并经过各自准入；远端 Rsync 目标没有独立目标凭据合同时保持 unsupported，不能假设可复用源 Node 凭据。
- 读适配器不能触达 Restic mutation 命令或 Rclone/Rsync copy、sync、delete、restore、publication 路径。关闭功能的仓库数据面在 Task/DB/keyring/audit/dial/command 副作用前拒绝；始终在线的归档与明确维护例外由各自合同授权。
- 可变 Rsync Repository 维护一个稳定的 observed head 并原位更新；disconnect 保留 observed/offline 事实，reconnect 推进 capability revision，不能把重连误作新的历史快照。管理员首次手动关联未关联的普通本地 Rsync 目录时，在探测后持任务锁重新检查；任务有 pending、running 或 retrying 的运行则拒绝关联，包括探测期间开始的运行。已有活动关联的重试和自动关联沿用各自的准入合同。关联不启动备份，也不证明已有文件完整或可恢复。

## API 能力错误

仓库离线时，列表和目录记录不保证内容仍可读取。仓库管理说明挂载、网络和绑定凭据的检查责任；刷新状态只重读记录，重新探测或重连仍由管理员明确选择和确认。不得从最近成功记录推断当前在线。

能力原因必须通过 `ValidateCapabilityReason`，禁止把任意 Provider 文本放入参数。未支持 Provider/端口或缺少 Task artifact 映射 501；关闭、离线、断连、超时、资源上限映射 503，并附安全 correlation ID。输入错误为 400，Operator 无权与不存在的仓库同为 404，身份/绑定/状态冲突为 409，其他 DB/crypto/SSH/protocol 错误为通用 500。

内容 ticket 的更窄原因白名单见[内容交付](backup-content-delivery.md)。失败 probe 仅更新安全 offline/reason，保留最后成功身份、mutable observation、fingerprint 和时间。超预算不能返回部分成功；cursor 签名、范围、revision 或列表指纹漂移不得猜测续页。

## Restic 精确发布

Restic 0.19.1 的正常备份 summary 可省略 `dry_run`。该字段存在时仅接受布尔值 `false`，即使演练返回完整快照 ID 也不得作为发布证据。

- `publication.Coordinator.Prepare` 先产生已准入 execution；只有 `RecordProviderCommit` 可把 `preparing` 变为 `verifying`，`Defer/Reject/Fail` 不得代替提交证据。
- Restic 只在首次完整清单验证并提交时，将仍为未知的物理状态记为在线。必须有本次精确仓库在线探测、完整快照和标签验证，提交时仓库仍在线且身份和能力一致。离线或缺失状态、已提交旧点及后续健康状态不由发布重放改写。在线不替代下载时的当前授权、精确身份和实时对象检查。
- Restic v1 的请求、清单和历史读取统一使用 link 标签、单个 NUL 字节、point 标签依次拼接的 SHA-256 摘要。原生返回次序可交换，两个精确标签必须各出现一次。历史记录不重写，诊断摘要不能作为完整清单证据。
- 自动恢复点只来自最终成功 summary 的完整 snapshot ID 和精确 Task/TaskRun 两个 tag。禁止 `latest`、前缀、时间窗口、仓库 diff、legacy index 推断。检查 `original`、原生身份、时间和 capability 漂移；已经记录的 locator 不被替换。
- TaskRun 传输成功、Provider 提交和数据库发布是独立事实。已知 exit zero 但 summary 缺失/重复/非最终/坏格式时保留传输成功，按稳定原因延迟发布；仅可从唯一有效存储 summary 恢复。
- 有界异步 reconciler 校验完整 Manifest 和最低验证后才进入 `committed`。Manifest 激活与所有状态写入在同一事务检查当前 lease fence；点的绝对 deadline 不可延长。部分/不可用清单仅为 inactive 诊断，不可浏览，也不投影 count/digest。
- publication/lease 交界按数据库实际表示继承绝对期限：PostgreSQL 将原 UTC 期限向下截到微秒再作精确比较，SQLite 保留纳秒。原签名 lineage/attempt/marker 不改写，既有 stored deadline 不延长，接管只旋转 fence；原 point 到期判断仍使用原签名期限。真实跨微秒漂移（SQLite 任一纳秒漂移）拒绝，不使用容差。
- publication 的显式期限历史只比较同一恢复点的 publication holder，跨发布阶段仍不可改变；其他显式消费者按恢复点、holder 与 owner 比较自身历史，已释放的其他作业不限制新 Recovery job 的独立短期限。同一 scope 的历史期限、takeover 围栏与到期拒绝保持不变，零期限请求继续采用既有服务配置预算。
- Restic 发布及按运行重建的 SSH 审计必须绑定本次 TaskRun，任务和运行信息不一致时仍拒绝执行。共享 Restic 仓库保留 Repository 范围绑定，但执行访问必须来自当前链接 Task 的 Node/config；不得借另一个 Task 的 node、secret、locator、ID 或审计上下文。
- 每条 Restic 命令在凭据/SSH/stream/handle 前取得 generation admission token，直到 join/close 和响应或状态投影结束才释放。切换开关须排空后持久化。
- managed history 是永久保护：安装级或任一当前 Task 活跃 Repository link 的 tombstone 均阻止关闭模式下 `legacy_backup`。禁止无 tag fallback、`restore latest`、仓库级 anomaly selector 和无 tag `forget --prune`。回退和调和不删除 Provider snapshot。
- 首次建立受保护链接或激活受管版本前，以事务锁串行检查其他任务当前仍安全的传统备份；未关联任务（包括暂停任务）会受首次受管历史影响，精确绑定且无仓库历史的 Rsync/Rclone 不受影响。被本次原子关联或显式激活的任务不计入其他任务风险。多个任务的自动关联须先完成探测，再统一重验并在一个事务提交；失败时全部回滚。风险清单只读持久事实，不访问 Provider。版本化操作只排空现有准入，不修改功能开关或其他运行时配置。
- 自动关联的普通任务每轮使用不超过 100 项的轮转页和一分钟后台协调期限；仅当该页包含可准备的受保护 Restic 关联时，独立读取完整风险 ID 并按不超过 100 项分段检查每条授权，覆盖不完整时不探测 Restic。后台获知风险数量后，以一分钟加每项三秒作为完整授权预检的有限预算；普通期限在切换前已到期时不能复活。覆盖完整的后台受保护组按实际候选及当前 Provider 单次操作期限确定一次性有限预算：Restic 预留 version 和 config 两次操作，Rclone 至多七次，Rsync 一次，并另留一分钟及每任务三秒供数据库重验、提交和有限重试。自动探测中每条命令从取得资源和建立连接或暂存配置前起独立受单次 Provider 期限约束；下一条命令取得新的单次期限，整个探测仍受命令数乘以单次期限及更早调用方期限约束。手动请求期限和停机取消仍适用。所有预检与探测结果仅属于本轮，失败或取消不保存部分受保护关联。必要风险任务首次探测失败后停止后续 Restic 探测；已存在受管历史且风险为空时，单个离线 Restic 不阻止其他独立任务。可独立提交安全的可变关联。最终持自动化锁重验完整风险、请求设置、任务、节点、实际使用的 SSH 密钥有效期、授权范围、授权管理员身份和目标身份；每次事务及重试受所用 SSH 密钥最早有效期约束，并在最后一次写入后再次检查，发生变化或到期时回滚该组。自动检查只记录安全的授权、探测、风险或身份变化、期限与取消等分类，不记录底层错误。超时或重启后从持久事实重新开始。
- 自动关联复用共享 Restic 仓库时，PostgreSQL 的仓库行锁与导入候选的仓库外键检查串行，SQLite 沿用写事务串行；配置导入引用的创建和自动关联使用同一安装级事务锁。Provider 探测在锁外完成，已有导入事实不能与自动关联提交并发错过彼此。
- 自动关联可变 Rclone 目标时，预检和探测后的提交均按共享资源键核对唯一已验证的最新写入者。运行预约可能早于实际写入，因此按持久完成时间而非运行 ID 确定资源头；未完成、完成时间相同或最新写入未验证时不能使用较早结果。明确未开始写入的运行不改变共享资源头；原有任务自身的运行、节点和配置身份围栏（包括无资源键的历史运行）仍须通过。探测期间其他任务覆盖目标时，提交重验拒绝关联。
- 配对迁移 `000063` 保护 native snapshot、publication、producing-run/native-source 唯一性；有 durable history、tombstone 或 active publication lease 时不能破坏性降级。

## Rsync 版本化

legacy mutable 不自动升级；管理员暂停任务后显式选择 `versioned_hardlink` 或 `versioned_full_copy` 并运行预检。仓库写路径遵循仓库优先锁序：`CreateRsyncVersioningPreflight`、`ActivateRsyncVersioning` 与 `PrepareRsyncVersioningRollback` 先取 `authoritylock.LockRepository`，再按 `BackupRepository` → `Task`（`lockAndVerifyRsyncLegacyAuthorityTx` 在此步后锁 `Node`）→ `TaskRepositoryLink` → `RepositoryAccessBinding` 加行锁；Rclone 写路径 `lockRcloneWorkflowPlanTx`、`restoreRcloneLegacyState` 与 `prepareRcloneRollbackAfterDrain`（共用 `lockRcloneRollbackAuthorityTx`）同样按仓库、任务、链接、绑定顺序加行锁。上述加锁查询显式使用 `tx.Clauses(clause.Locking{Strength: "UPDATE"})`。`Connect` 对所有 Provider 先通过 `lockConnectRepository` 加锁 `BackupRepository`（新收敛仓库触发 `errConnectRepositoryPrelockRetry` 重试）再锁 `Task` / `TaskRepositoryLink`；`Reconcile`（`lockAndRevalidateReconcileAuthority`、`PrepareMutablePreviewSource`、`invalidateBackupSourceCatalog`）同样先锁 `BackupRepository` 再锁 `Task` / `TaskRepositoryLink` / `RepositoryAccessBinding`。`CreateRsyncVersioningPreflight` 按任务加锁串行化，在创建任何受管目录或写入预检记录前校验任务暂停且无活动 `TaskRun`，阶段二提交事务内通过 `lockAndVerifyRsyncLegacyAuthorityTx` 重核 `CapabilityRevision`（含 `evidence.CapabilityRevision`）、节点、凭据和路径及 `binding.ID` 与配置，再于同一锁内事务存入绑定 `rawBindingID` 的票据；`ActivateRsyncVersioning` 亦核验 `rawBindingID` 与锁定的来源身份。预检在创建或重验 `<target>.xirang-rsync-v1` 受管根（`repository.json`、`staging`、`points`）前，必须先只读校验旧目标和来源均存在，本地路径与候选受管根词法及 VFS 树分离，远程来源按下述文件系统检查确认隔离；重叠或已移走的来源直接返回 409 且不得重建原路径或写入控制文件。合法分离后才创建或重验独立受管根，并验证挂载、硬链接、原子提交、容量、inode 和路径安全；硬链接不满足时不得自动降级。激活重验只读打开既有受管根与控制目录，受管根或控制目录缺失、移走或标记漂移均返回 409 且不得重建目录或修改持久状态。

两种模式均要求 Core 本地目标。来源可为 Core 本地目录或已登记的 SSH 节点目录。`remote_versioning_supported` 表示任务满足远程来源的静态条件，客户端缺字段按不支持处理。`local_versioning_supported` 仍仅表示本地条件。禁止直接传远端路径规格。SSH 来源须使用备份用途的密钥、严格信任已登记主机并关闭自动接受。远程预检、激活及传输检查真实来源身份和文件系统，不能证明与受管根隔离时拒绝。现有来源白名单 helper 无法在发送前执行该检查，故不开放该模式的远程版本化。保留本地目录的分离检查。

预检失败的可选 `data.reason.code` 按 HTTP 状态闭合。501 为 `local_source_required` 或 `local_target_required`，404 中的 `repository_connection_required` 表示任务存在但尚未关联旧仓库，409 可含 `hardlink_unavailable` 或 `filesystem_preflight_failed`。原因参数为空，不回显底层错误、路径、命令或凭据。仅明确的硬链接检查失败引导用户显式选择完整副本并重新预检。
预检可能先建立受管仓库根，再因票据提交、取消或并发变化而失败。根目录只有在完整初始化并认证后才作为最终根发布；发布后的完整根即使本次票据失败也保留，供之后重试重新验证。采用已有根或并发发布胜出的根时，必须认证完整根并同步与该根身份对应的实际父目录，成功后才返回证据，不能依赖发布者的同步。预检只撤销本次拥有的票据，不删除最终根或其他并发操作的资源。遇到不完整、身份不匹配或无法认证的已有根应停止并调查，不能删除证据或自动接管。

新激活的两种模式均使用 `durable_v1`，持久化仓库标记、设备与根目录 inode 的身份摘要，允许重启时挂载编号改变。单次操作内仍检查挂载编号、目录句柄与路径身份。已有绑定按原有身份方案验证，不重写或尝试其他方案。

普通 SSH 来源的文件树观察与本次发布使用相同的清单条目上限。远程预检和传输前后均须证明来源目录及所含文件系统身份。普通本地来源按实际规范化后的传输路径采集证明。已进入 preparing 或 verifying 的发布可在任务归档后按原任务、执行、节点快照、已解绑链接及有效仓库绑定完成调和。归档不允许另行发布，任务和链接的归档状态不一致时不接受普通点的历史授权。

硬链接模式先传输保持源硬链接分组的完整 staging 树，再按内容、元数据和 inode 分组兼容性复用上一 committed 点，不能用 `--link-dest` 把旧链接关系带入新点。新建/断开硬链接关系必须准确保留；不兼容组用独立文件，前一点不能被修改。容量和流量按完整 staging 计算。

读取硬链接仓库的种子和后续点时，共享 inode 的链接数须能由同仓库、同任务关联下已认证的版本及兼容路径组完整解释。父点仍存在时校验其标记和清单。父点已清除时，仅接受匹配该父点和提交标记的已完成生命周期删除回执。丢失目录、无法解释的外部链接和不匹配的回执均拒绝读取。发布及调和仍要求真实父点。

迁移显式选择新完整 baseline 或从下次成功运行开始。baseline 复制旧目标到新受管树，不原地标记、移动或硬链接旧数据；后者不追认历史，首个硬链接点仍为完整种子。激活后保持暂停，传输、目录提交、发布分别取证。受管目录不是 WORM，也不是源端时间点快照。

导入完整基线也遵守执行后调和规则。复制退出码为零时迁移运行记录传输成功；目录提交未确认时保留原点等待核验，不能凭传输成功声明基线可用。

激活对话框按所选迁移方式提示下一步。完整基线已提交时提示等待索引，从下一次运行开始则提示恢复并运行任务。两种方式均以已发布且已索引的恢复点作为 Files 浏览入口。

完整 commit/manifest/tree 认证成功后，Rsync 发布事务同时将点置为 `committed` 和 `online`；preparing/verifying、缺失或漂移的树不得据此发布 online，不为不可变点伪造 mutable `observed_at`。

committed 本地 strict tree 的范围读取具有真实非零 offset 支持；每次 operation/binding/path/range 及关闭时的 tree 验证保持。PostgreSQL 的持久 `captured_at` 与 Catalog mtime 只在数据库表示边界按微秒核对，原 commit 摘要和文件 manifest 仍认证完整纳秒时间。内部文件 open/close 重验保留原物理 mtime，向内容 grant 返回持久 Catalog 时间；同微秒内的物理漂移及持久时间变更仍拒绝。SQLite 继续精确纳秒比较，不推广到 mutable 或其他 Provider。

组合来源的受管 Rsync 内容会话在打开和收尾时各做一次完整树校验。两次校验使用同一固定树，选中文件的读取绑定到打开时已校验的文件身份。交付前和收尾时复验当前 Catalog 与仓库绑定。最终校验沿用调用方期限和 manifest 超时的较早者。取消或校验失败必须释放读取资源和准入，且不得记录成功交付。

`task_revision` 与 `expected_task_revision` 必须是非零规范无符号十进制字符串，不能转换为 JavaScript number。preflight、activate、rollback-preparations 均使用 CAS。激活/回退准备提交后重新加载并返回持久化 summary；同一对话框后续请求使用最近响应 token，reset effect 依赖初始 prop revision，不能抹掉新 token。坏 token 或未知 mode/state/reason 禁止操作；不从 executor config、日期或旧 prop 猜测。`RsyncVersioningSummary`（含 `RsyncVersioningSummaryTx`）始终序列化非可选布尔字段 `local_versioning_supported`（`json:"local_versioning_supported"`），并可选携带不透明 ID `preview_recovery_point_id` 与枚举 `preview_browse_state`（`"browsable"` 或 `"indexing"`），用于指示是否满足本地版本化条件及最新可浏览/索引中预览点；其中仅当存在唯一活动且 `state="complete"` 的 `CatalogGeneration` 并通过新鲜度校验时（`mutable_head` 要求 `observed_at` 非零且 `SourceFingerprint` 一致，不可变点要求 `ExpectedDigest` 与 `ExpectedEntryCount` 一致），`preview_browse_state` 才为 `"browsable"`，否则降为 `"indexing"`；在事务或原始连接（同时覆盖 `gorm.TxCommitter` 与 `database.WithReadonlySnapshot` 的 `*sql.Conn`）内执行预览投影时，通过 `rsyncVersioningPreviewProjectionIsolated` 以 `SAVEPOINT` 隔离查询错误（异常时回滚并释放保存点），确保外层只读快照事务保持健康且只记录告警并省略 `preview_*` 字段，绝不将主版本化 summary 降级为 `blocked`。该 summary 仍保持旧 Rsync 任务的 `legacy_mutable/legacy/legacy` 合同，绝不暴露根路径、locator、marker/manifest/fence digest、命令、输出或凭据，并使任务页对远端节点（`node.host != ""`）或远端路径隐藏仅支持本地的 Rsync 版本化入口。

准备回退停止准入并排空，恢复保存的 legacy locator 后仍暂停，保留所有已提交点与保护记录；受管历史不能因此重新获得 mutable fallback。配对 `000064` 的 history、versioned link、active lease 阻止 used-down。

在 PostgreSQL 上，受管 Rsync 的发布预约和回退准备在取得任务、链接或仓库行锁前，先取得受控恢复使用的同一来源仓库事务锁。回退准备在排空准入后读取当前活动链接的身份，取得仓库锁后重验请求中的任务版本及同一活动链接；链接变化时拒绝本次准备。发布预约重验锁内的任务、运行、链接和绑定，沿用原发布期限。失败或取消回滚当前事务。SQLite 沿用现有写事务串行化。

## Rclone 版本化与加密

- legacy 默认 `legacy_mutable`。Portable `versioned_prefix` 为独立 namespace，每次运行规范化清单并最后写 commit marker；弱/无哈希须逐字节核对源与目标，超过字节/时限失败关闭。
- 受管 Portable 使用加密持久化的同一份 bound config bytes/revision；当前运行时必须精确通过 `rclone v1.74.4` 校验，旧版、新版及 prerelease 不能自动视为兼容。`node_default` 只属于 legacy；不自动导入节点配置。拒绝动态凭据、未知选项、未认证 backend/wrapper 和不闭合依赖。变更版本须同步路径 codec 和实际适配器验证，不从命令名称推断支持。
- Native 仅限官方 AWS 区域端点的通用 S3 bucket；directory bucket、access point/Outposts、自定义/S3-compatible、Azure/GCS 不可冒充已认证 Native。实际 live 认证状态与支持矩阵必须分开报告，存在 opt-in 测试不等于通过。
- Native 使用同账户专用 IAM Role、信任策略强制 external ID 和覆盖单次操作时限的 STS 会话，不能用节点静态身份替代绑定。external ID 只在短期 setup 显示一次。两次 versioning/lifecycle/身份/capability 稳定观察至少间隔 15 分钟，并通过精确版本 canary。
- Native STS `AssumeRole` 的 `SessionTokenSize` 与 `SessionTokenUtilization` 都是可选指标；存在时前者必须为正且精确等于会话 token 的字节长度，后者必须落在含端点的 `[0,100]`。任一指标缺失不阻止准入；异常指标按 `credential_invalid` 拒绝，并在 external ID 否定探针与 bootstrap deny probe 之前检查。不得由 size 推算 utilization、另加固定 4096 字节限制或恢复已移除的 packed-policy 准入条件；会话 token 仍遵守既有有效性边界。
- 预检绑定 Task/binding/credential/capability/lifecycle/encryption revisions 和有效期。任一漂移必须重做，不静默降级 Portable/mutable。
- 候选 generation、预检票据和 activation reservation 分别管理：同候选并发预检直接冲突，新候选可替换仍在观察的旧候选，但迟到结果不可安装。reservation 在候选到期后仍保留到 owner 退出；consume 的票据失败也不复活。provider I/O 不持协调锁或数据库锁，提交按 Repository→Task→TaskRun→link→binding→Node→SSHKey 重验持久快照及事务内 publication 配置。
- Native 稳定窗口属于同候选和完整身份/revisions，首次及漂移重置时间取外部观察完成之后。未满15分钟仅投影 `capability_settling`，不产生可激活证明；重新打开摘要保留当前临时进度，进程重启后票据/窗口全部失效。候选 TTL 不延长，operation deadline受候选expiry限制，ready票据还受STS有效期减2分钟限制；初次剩余时间不足完整窗口与收尾余量直接拒绝。
- Native 仅支持 `sse_s3` 或同账户 customer-managed `sse_kms_cmk`。后者有一个 active write key 和有界 decrypt-only read key ring；先保留旧读 key 再切写 key。任何 committed VersionId 仍引用旧 key 时必须保留可解密性。校验账户、区域、状态、用途、来源和权限，DTO/日志/审计不公开 ARN。Xirang 不创建、修改或删除 KMS key。
- 与 namespace 重叠的 current/noncurrent expiration、delete-marker cleanup、未知 lifecycle 动作或未认证离线转换都阻止准入；不自动修改 bucket lifecycle。Native `backend_versioned` 不等于 Object Lock/WORM。
- 预检命令的本地/SSH staging 与远端 proof 是不同的所有权。取消会关闭并 join 自有 SSH/SFTP 会话，包括握手、写入和 Remove 停答；清理使用脱离 caller cancel、至多 command join timeout 的独立期限，主错误与清理错误均保留，清理失败不得返回成功证据。Stage 未返回 ref 时，只能在新有界会话重验 home/root/owner 后删除本次 O_EXCL 确认创建的精确 regular payload；碰撞、symlink、身份不明和同 attempt 其他文件保留。Portable proof 与 Native canary/version/delete marker仍按独占ID保留，不借 staging 清理广泛删除远端历史。
- `first_new_point` 不改变旧目标，在任何 managed reservation/history/point/lease 之前可 clean rollback；`imported_baseline` 完整复制稳定旧 current head，并立即建立 durable reservation，不伪造历史，因此没有 clean rollback 窗口。窗口关闭后仅准备回退，保留 committed/failed/orphan/manifest/audit/latch，不删除远端字节、不自动恢复旧执行。

### 发布结果与未知 writer 保护

Rclone publisher 以专用类型化错误向 strategy、executor 和持久化 owner 传递发布事实，
错误文本固定且安全，原 cause 可通过 `Unwrap` 保留。事实区分 publication mutation
是否尝试、commit mutation 是否尝试，以及全部已尝试 writer 是否停止且不会再启动后续变更。
未标记、缺失或矛盾事实按 unknown 处理；只读预检失败可以明确属于未尝试发布变更。
不能从任意 error、本地 join、EOF、TERM 成功、lease 到期或认证 commit 推导 writer 已停止。
SSH 的 RemoteExited 独立于真实正数 exit-status；Start 报错可能已发请求。
Native SDK 在实际 PutObject 调用边界区分本地拒绝，成功且有效 VersionID 才证明该次写入完成。

明确从未尝试发布变更时 Reject 并保留原错；commit 前全部 writer 停止且真实正数退出时
按 provider_nonzero_exit Fail。全部停止但仅有语义/验证错误时，Rclone 专用
provider_completion_unproven Fail，exit=-1，不伪造非零退出或放宽 Rsync。
transport/SDK 变更结果未知，或 commit mutation 已尝试但提交/回读未确认时 Defer，
SuppressRetry；停止事实独立保存，未知提交不能重放旧 attempt。普通任务和导入 baseline
共用此分类。允许的重试必须创建新 TaskRun、point、attempt 和 root，旧数据不变。

PublicationConsistencyV1 的可选 `rclone_writer_quiesced` 由 publication.Deferral 传递；
nil/false 均不授权解除 writer 保护。写该事实时同事务设置 provider=rclone，旧合法
provider 空行仍可解码。Reject/Fail 的终态与正面停止事实同事务持久化，Defer 幂等比较
包含该事实；提交与 reconcile 不能丢弃尚未证实的 writer 约束。

绝对 deadline 到达（含相等）时，未证实停止的 Rclone 点保持 preparing/verifying、locator、
signed attempt 和原期限，持久 outcome_unknown/publication_deadline_exceeded；不续租、
不调用 provider、不激活 manifest、不复活 attempt。重复处理无 I/O、revision/attempt 增量
或新 lease。SQL LIMIT 前排除精确过期 hold，避免后续候选饥饿。已证实停止才可沿原期限
规则终止；提前终止还需权威 incomplete 证据。此保护不使用具有独立语义的 Retention HoldState。

Runtime 在任何 admission/worker 和 disabled early return 前，以及运行中重新启用时，
有界 keyset 检查 repository.provider_kind=rclone、failed、semantics 为 xirang_manifest
或 imported_baseline 的全部历史点。没有版本化正面 writer 停止事实，或 DB/codec 错误，
均拒绝就绪；保持原 failed 和数据，不回填停止证据。失败码、TaskRun 终态、年龄、释放 lease
及后来成功均不是停止证明。这可能使有历史 failed 点的安装无法启动；未知非终态 writer
到期后持续阻写，也可能按全局 readiness 阻止重启。本轮没有自动恢复或解锁能力。

该可选 JSON 字段是持久格式兼容变化：升级前必须停止旧 owners，禁止新旧 writer 混跑；
写入后不能直接用旧 binary 读取。删除字段或恢复数据库快照不能证明远端 writer 已停止。
历史 committed 点不因上述 failed 库存而被宣称已恢复所有丢失的退出证据。

### Rclone 命令配置所有权

所有携带 bound config 的普通读取与受管命令，经执行 Node 的同一认证与审计上下文使用 SFTP，将不超过 64 KiB 的原始字节写入规范 home 下 `.xirang/rclone-command-config/<随机操作ID>/rclone.conf`。每命令独占目录和父目录为 0700，配置与随机 owner 标记为 0600；成功写入、关闭并重读校验大小与 SHA256 后才启动命令，不追加末尾换行。操作目录由原子创建取得，不复用 publication attempt 或长期节点配置。Rclone 可在该目录正常改写、备份及原子替换配置；数据库 bound bytes/revision 不回写，也不跨命令缓存探测结果。

执行 Node 必须提供 SFTP 和可写、可验证权限的私有 home；只有 exec 的节点不能执行 bound-config 操作，缺失前提时安全返回 provider-unavailable，不回退 stdin 或节点默认配置。`node_default`、不携带配置的普通 version 和 Restic 不新增这一前提。秘密不进入 argv、环境变量、shell 脚本或命令替换，命令路径仅由当前配置 owner 装配，调用者不能提供 `--config`。暂存、SSH dial 与命令执行共享入口的绝对期限，取 caller、operation timeout 与 invocation deadline 的最早者，不在暂存后重置预算。

携带配置的 Run/Open/OpenExecution 统一使用专有 SSH client 的 joined execution。取消先请求 TERM，等待既有 100ms grace，再按需关闭 transport 并 join 所有本地 owner。只有尚未尝试 Start，或 Wait 已实际返回正常 exit-status/exit-signal，才允许清理；Start 结果不确定、EOF、断线、发送 TERM 成功或本地 goroutine join 都不能作为远端停止证明。prefix 主动终止仅在已观察到相应远端退出且无其他权威错误时接受，普通取消、超时、限额和已有失败仍为失败。

所有 SSH runner 模式（普通、`WithTransportClose` 兼容、joined、graceful joined）的取消权都是单次同步裁定。带 transport close 的模式在 setup 期间，watchdog 只有在 Start 交接或 setup 失败撤销其权限之前认领取消，才可关闭 transport；Start 返回后先撤销 setup 权限再发布 execution，setup 失败先撤销再内部 cancel 并显式完成自身 teardown。已被取消认领的命令只能以取消或超时结束，不能宣称 transport 可复用。Execution 中，stdout 自然 EOF 且 stdin、stderr、Wait 全部结束后，正常收尾先认领完成，再关闭资源及内部 cancel；完成认领后迟到的 watcher、写入/读取失败或其他终止请求均不再 Signal 或关闭 transport，终止先认领时按原终止路径处理。认领只是锁内决策，Signal、Close 与等待均在锁外。完成认领不改变分类优先级：父取消、deadline、输出限额、I/O 与清理失败仍为失败，`RemoteExited` 仍只由 Wait 实际观察的 exit-status/exit-signal 决定。兼容模式可顺序复用同一 client，非 claimer 不等待且保留原有界返回；joined 模式在 transport 关闭后显式 join 已认领的终止及全部本地 owner；graceful 已 Start 时仍先 TERM、grace，必要时 force-close 后 join。

收尾在命令和 transport join 后重建 SFTP，使用脱离 caller cancel、至多 10 秒的清理期限；许可与原 staged operand pin 保留到收尾结束。每次重验规范 home、真实目录、0700 及 owner 标记，至多读取 128 项并取得 EOF，全部验证通过才删除。仅允许 0600 普通非 symlink 的 `.owner-v1`、`rclone.conf`、`rclone.conf<十进制后缀>` 与 `rclone.conf.old<十进制后缀>`，后缀长 1..20；不比较已改写配置的原始摘要，不递归、不跟随 symlink。先删配置和临时备份，再删 marker 与空操作目录；删除中途失败保留错误，不能声称原子全清理。

清理失败使 Run/Close/Join 失败，不能产生成功内容请求或可激活预检证据。退出未知、owner/root 无法重验时保留目录并返回安全失败；不按年龄或 PID 自动清扫。正常执行期间节点有短期明文配置，崩溃、强杀或失联可能遗留，不承诺崩溃后零残留或磁盘安全擦除。人工处置须先停止并确认相关远端执行已无使用者，再核对精确目录；操作边界见[部署指南](../../deployment.md#rclone-bound-config-节点前提与异常处置)。


### Portable 清单与跨后端保真

Portable V2 清单将逻辑 path、物理 path、类型、大小及 symlink 目标保存一次，将源与目标的规范 UTC RFC3339Nano 时间、可用 SHA256 和实际 metadata 分别保存。源时间不截断为目标精度。两侧观察摘要分别由原 V1 canonical 投影及原 count/bytes framing 计算，可以不同；chunk/index 摘要仍认证实际持久字节。Native 源清单与已发布 Portable V1 的字段顺序、编码和摘要不变。

生成和读取均有界逐行处理，严格拒绝缺失、额外或重复路径、物理路径/类型/大小/链接目标差异，以及未知、重复、缺失、null、错版本或非规范记录。每侧前后观察必须稳定，跨侧内容证明不能替代单侧稳定性。两侧都有 SHA256 时不一致直接拒绝；symlink 的任一 SHA256 还必须匹配实际目标字节。任一内容项任一侧缺 SHA256 时，整点在预算内完成 `check --download --one-way`，之后重新观察两侧；路径集合精确匹配防止 one-way 漏掉额外目标对象。弱 hash 不作为强证明，部分验证、漂移、取消或超预算不得提交。

V2 内容证明绑定两个观察摘要，不把它们冒称两个独立计算的内容 hash。强 SHA256 为 complete 且 verified_bytes=0；download 为 complete 且 verified_bytes=logical_bytes；无 file/symlink 时为 not_evaluated、complete、0。保真分别声明两侧实际出现的 `gid,mode,mtime,uid`，保留集合仅包含全树存在性和值都相同的源字段；集合排序且空值为 `[]`。只有实际存在且证明通过的目录和链接才声明保留，空树不声明时间保留，硬链接拓扑不声明保留。V2 整条记录与 index 都占用原有预算，不扩大限额容纳新格式。

目标 `.rclonelink` 的特殊投影只用于 Portable DataRoot 的已认证 `--links` 观察：读取并验证目标字节后，允许缺 mode 或 regular mode 的目标编码投影为 symlink，随后仍须与源精确对应。源保留后缀碰撞、特殊文件拒绝及 Native 语义不放宽；目录负 Size 规范为0，非目录负 Size 仍拒绝。

版本准入是闭合组合：历史 Portable attempt 仅 runtime minimum/schema `1/1`，新 Portable 为 `2/2`；Native 仍仅 `1/1`。attempt 与 commit 的 mode 和 minimum 必须一致，未知未来版本失败关闭；这些检查不能替代原身份、HMAC、fence 和摘要验证。外层 commit、authenticated-control 与 layout 仍为 V1，持久 binding 不因新 manifest 升版。新 Portable manifest 的持久 generator version 为 `"2"`，历史和 Native 为 `"1"`。

发布、重启调和与 Catalog 复用同一严格认证的版本分派读取器，核对实际提交的 index/chunks；准备阶段的源 index 不能冒充发布后的双侧 index。源仍存在时核对源观察/count/bytes，重启后源消失时只依赖认证的 committed controls。旧 preparing attempt 不得重新写 V2 覆盖其 namespace；有效 V1 历史继续支持读取、调和和精确删除，不重写远端 controls 或数据库历史。

Rclone 的 Portable 与 Native 点仅在 authenticated commit 与完整 manifest 校验成功、激活 manifest 的同一事务中从 verifying 进入 committed，并将 physical availability 标为 online；准备中、验证中或验证失败不得提前变为 online。CapturedAt 保留 provider commit 时间，CommittedAt 为本地验证提交时间，immutable 点的 ObservedAt 仍为空。已提交点的重放不覆盖后续健康状态，不批量改写旧点的 availability；内容入口仍须检查当前可用性并执行实时对象验证。

写入 V2 后不支持直接降级旧运行时：旧二进制对 minimum 的检查不足以可靠拒绝新格式。回退必须恢复写 V2 前匹配的数据库、密钥和数据快照，或继续使用支持 V2 的版本读取；不得自动重编码历史或将新格式伪装成 V1。

### Portable 历史内容验证

Catalog 和内容准入复用同一已认证 V1/V2 清单。Catalog 仅投影源侧逻辑 metadata；内容读取逐项比对 sealed Catalog 的路径、类型、大小、时间、mode/owner 和 fingerprint，再使用已证明的目标物理时间执行 Stat/Open/close。只有 V2 可以区分逻辑与物理时间；返回调用者的时间仍是源时间，V1 继续精确相等规则，不全局忽略 mtime。

managed snapshot 的前后验使用 commit marker 身份及同一递归目标观察摘要，不与 mutable 的单层目录 fingerprint 混用；mutable 算法保持不变。精确对象比较和关闭后验不能省略。对象 locator 拼接保留根路径语义，区分 `remote:path`、`remote:/path` 和绝对本地路径，不剥离绝对路径的前导斜线。

历史只读操作不复用已过期的 publication deadline，也不改写 signed attempt。每次 Catalog/content 验证建立瞬态只读请求，期限取真实墙钟加 manifest timeout 与 caller deadline 的较早者；只允许读取认证 controls 和 DataRoot 观察，携带只读期限的写入、传输、字节核对和发布调和入口在副作用前拒绝。内容关闭时仍须重新加载数据库、认证清单并验证对象；managed Portable 使用已验证配置中的 manifest timeout，并受更早 caller deadline 约束，而非普通 cleanup 的五秒限额。取消后清理保持有界，admission token 在流 join 和验证完成前不释放；其他 provider 与 mutable 的五秒清理默认不变。

### 绑定 setup 与候选替换

Portable 和 Native setup 响应必须包含 `base_binding_revision`，表示生成 setup 时的持久绑定基准修订号。它是 `0..18446744073709551615` 的规范无符号十进制字符串，`"0"` 合法；缺失、空串、数字 JSON、符号、前导零和溢出均无效。前端不得转为 JavaScript number 或由候选摘要猜测基准；坏响应清空可用 setup，禁止继续发送配置或秘密。

setter 一次性消费 setup 后，要求请求基准、setup 保存的基准与重新加载的持久基准相等，并重验 Task CAS、完整快照和非 managed 状态。不匹配返回安全 409，既有 candidate/ready 不被替换，已消费 setup 不复活。候选摘要仍显示拟议 `base + 1`，不能作为下一次 setter 的基准。多个未消费 setup 可共存，创建 setup 不替换候选；成功 setter 在短协调锁内替换，清除旧票据与 Native 窗口，旧 I/O 不能回写，activation reservation 期间仍拒绝替换。

Native 保存 setup 时同时保存当时的 Task CAS；提交前验证 setup 有效期及当前 Task CAS，不能把旧 setup 套用到新修订号。Portable 连续 setup→setter 在首次等待后仍须验证当前任务和认证身份。关闭、身份变化、新 setup 和成功保存清除旧 setup；只有 setter 成功后才开始新候选预检。managed 绑定不通过 setup 轮换，同绑定续期入口不变。

激活响应中的持久 summary 和 Task CAS 优先于同任务、同身份下的滞后父级刷新；父级带来相同或更新修订号后可接管，但随后更旧响应不得退回已接受的 CAS。`first_new_point` 成功后仍可按最新摘要再次预检，并在真实 clean rollback 窗口内显示清理回退；`imported_baseline` 的 `preparation_only` 不显示该按钮。权限、任务、会话或关闭变化仍清空整个临时流程，不以强制显示按钮或放宽摘要解析补救坏响应。

CAS 高水位与父摘要快照身份分别判断：未变化的操作前父快照不能抹去成功响应，较低修订号不能回退；相同 CAS 下真正变化的 state、reason 或 rollback capability 仍须采纳，不能仅用 mode/Task revision/binding revision 判断摘要相同。同 CAS 的事实更新不应无故重挂表单或重发秘密。

### 同绑定显式续期

已激活 V3 任务继续受预检到期门控。管理员暂停任务且无 active TaskRun/rollback preparation 时，通过现有 preflights→activate 流程从持久绑定重新执行完整预检；不重新输入秘密、不换模式、仓库、配置或 KMS key，Native仍须新15分钟稳定窗口。响应必填闭合 `purpose=activation|renewal`；未知/缺失 purpose 在前端清空可用票据并阻断，不猜测激活意图。

续期只接受 `first_new_point`。事务从原V3文档复制，只延长 `PreflightExpiresAt` 并更新加密binding指纹/时间及 Task CAS；原proof、binding/config/credential/capability/KMS revisions、稳定能力观察时间、read-key ring、legacy policy和仓库身份不变。确定性能力漂移拒绝，随机canary不要求重复；expiry没有前进、票据过期/重放或提交失败均不得延长授权。旧point/attempt绝对deadline不延长，已过期attempt不复活，新publication受新expiry约束。

摘要先验证持久关联和rollback状态（只读路径通过 `verifyRcloneWorkflowPlanReadOnlyTx` 在不加 `FOR UPDATE` 行锁的前提下复核持久关联、仓库、任务、节点与 SSH 密钥状态，以兼容 PostgreSQL 只读快照事务），再显示当前未过期且快照匹配的候选进度；临时ready只是待确认票据，不表示原授权已延长。没有有效候选时，持久expiry已到必须显示 `preflight_required/preflight_expired`，优先于已有committed点。UI续期隐藏迁移选项、固定提交策略并明确待确认；持久授权已到期但新票据有效时允许确认，settling/票据过期/未知purpose禁止确认，不自动轮询15分钟窗口。

rollback capability 独立于临时 publication state 和 expiry 投影，GET 摘要与续期预检票据均复用持久 clean-window 权威。已有 managed point、reservation、history 等关闭窗口的事实不能因过期、Native settling、renewal ready 或续期完成重新变成 `clean_available`；已关闭窗口保持 `preparation_only`，已准备回退保持 prepared。尚未产生上述事实的 pristine `first_new_point` 仍可清理回退。

### 安全摘要的闭合组合

| mode/profile | KMS 状态与数量 |
|---|---|
| `legacy_mutable` 或 `versioned_prefix` + `none` | `not_applicable`，0 |
| `native_object_versions` + `sse_s3` | `not_applicable`，0 |
| `native_object_versions` + `sse_kms_cmk` | `ready|degraded|at_risk|blocked`，非负安全整数 |

后端 `Validate/SafeRclonePublicationSummary` 和前端 mapper 都原子校验整个组合。坏值/缺失/未来值整体投影为 Native、blocked、unsupported_profile、SSE-KMS、blocked、count 0；不得逐字段修补。未知 rollback capability 单独保守为 `preparation_only`，不使其他合法字段丢失。私有 ARN、bucket、prefix、VersionId、config、digest 不上 DTO。

## 受控恢复权威与运行时发布

`RecoveryEligibilityAuthority.ObserveRecoveryAuthority` 与 `RecoveryAuthorityRevalidator.RevalidateRecoveryAuthorityTx` 分别拥有有界外部观察和 caller 事务内的耐久事实重验。流程为短事务 capture → 事务外 SSH/SFTP/Repository pinned-tree/Processing artifact 观察 → 短锁定事务 revalidation。外部 I/O 不得放 DB 事务内。

Repository 独立解析、捕获与重验 Rsync 恢复源时，每一阶段在 PostgreSQL 同一个只读可重复读快照中检查该阶段的持久来源行。读取可与发布和保留事务的行锁并行，外部观察前后仍分别从新快照重验绑定与来源证据。来源标记密钥和发布设置通过该阶段的数据库连接读取。调用方在签发或执行恢复动作的事务内重验来源时，仍持有原有的行锁，并复用当前事务连接读取所需密钥和发布设置。

外部观察完成后，重验事务先锁恢复计划并核对绑定摘要和转换版本，再锁目标和源权威。预检持久化也先锁计划，因此同一计划的观察收尾和预检提交可以安全等待彼此完成。

在 PostgreSQL 上，观测收尾、预检持久化、恢复授权和工作器的恢复动作事务在锁定各自计划后、锁定共享来源或目标行前，按来源仓库取得同一事务级 advisory lock。首次创建计划在幂等查询确认需要创建后取得仓库锁，再锁定来源并插入目标节点外键。共享来源仓库的不同计划由此串行通过相关事务，事务结束时自动释放锁。独立来源快照沿用只读事务，SQLite 沿用现有的写事务串行化。

仓库锁等待失败会回滚当前事务并报告操作不可用或请求取消。成功取得锁后按当前时间验证证明、会话、授权和租约。精确镜像删除 grant 的消费及限制性失败投影在提交前再次验证适用期限，超时则回滚该次写入。

同一事务读取目标根及其节点和 SSH 凭据时，先锁节点和凭据，再锁目标根设置行。计划目标枚举、准入捕获与重验、对账读取沿用登记和撤销的锁序，并在持锁期间核对根和凭据版本。变更与补偿按节点、目标根、幂等回执的顺序操作。节点已被删除时，补偿仍在同一事务内按目标根和回执的精确状态判定能否恢复。对账清单使用允许行锁的可重复读事务。

每次 issuance 最终事务及后续 effect 事务都重验在 owner 返回后仍可变的事实。opaque source namespace observation 保留私有 closed durable snapshot 和 transaction-only revalidator，覆盖 Task source、source Node、source credential；Repository source revision 不能替代它。sealed digest 还绑定 target/policy/finding/reserve/overlap 产品，format/JSON/error 不泄露 locator/credential/revision/proof/依赖原值。

Recovery 创建计划（含 caller-owned transaction 入口）在计算意图摘要前，将新签发的 preflight 期限按实际数据库表示固定：PostgreSQL 使用 UTC 微秒向下截断，SQLite 保留纳秒。合法重放使用原持久期限和完整身份，不改写历史计划或引入时间容差。preflight evaluator、生产 target 和持久服务共用注入时钟；目标及外部观察完成后重新取时，拒绝零值、回拨、未来观察和已到期 permit／证据。快照预算以开始时间冻结，提交与事务重验不能早于完成时间或越过原计划／快照期限。

SQLite 服务自持事务创建计划时，同一进程内共用连接池和幂等键摘要的请求等待在途事务完成，等待可取消且累计不超过五秒。等待结束后各请求独立读取持久计划并校验完整意图；提交失败时后续请求可重新创建。协调状态只在请求进行期间存在，不保存结果或秘密。跨连接池、进程和 caller-owned transaction 仍由数据库事务与唯一约束裁决。

计划和预检快照沿用固定的 `PreflightExpiresAt`。已接收作业以源租约记录的绝对期限 D 为准，通常仍受预检期限约束，[新接收的快捷直接路径隔离恢复](#快捷恢复交付)使用该节的执行期限。工作器和 checkpoint 继续核对同一持久 D 和冻结的预检身份。外部观察的 `ObservationExpiresAt` 只限定本次决定的新鲜度 F。作业和 exact-mirror 确认窗口使用各自的原期限。预检持久化携带原 sealed authority，经 adapter 同事务重验。除下述只读就绪回执外，每次新许可和成功投影重新观察，并在 effect 事务中重验同一 seal、耐久绑定及当前 F/D。观察后、事务内及返回前重新取时，等于期限或回拨均回滚。已签发 permit 继续受 grant、lease、fence、D 和既有操作前后身份检查约束。

快捷恢复自动检查的直接路径身份观察，从最后一次匹配的远端身份采样起计算新鲜期。检查必须在有效许可下派发。在检查预算内取得就绪回执后，允许使用本次检查的派发证据提交该回执，即使等待期间 F 已过。提交事务仍须重验持久授权、目标绑定、租约、尝试与 D，不得凭该证据执行新的远端操作。本地提交失败时按已保存的交付和启动事实收尾，不能将其误判为派发不明。

job-bound 权威使用私有 current-target expectation，绑定当前 job、attempt/node/source fence、完整有序 checkpoint 历史及冻结 chain；source token 仅进入私有摘要。首次未 armed 的写入要求空历史与冻结目标；其后 in-place anchor 已完成时，以对应唯一 checkpoint 和 item 的精确摘要／长度验证当前文件；发布后未 checkpoint 的 anchor 仅在当前首个 pending create/overwrite 已通过真实 verification 后用于成功投影。原 preflight 身份不改写，chain 不充当 filesystem revision。内容验证必须有界完整读取并成功 Close，前后校验 canonical root、parent、安全 metadata 与文件稳定性；事务内重验不执行远端 I/O，也不保证观察之后远端从未变化。

isolated 的 preflight 和后续权威只观察真实 root 的 canonical 路径、祖先、权限、filesystem、容量及 overlap；保留 selected locator 的词法绑定，不遍历根下无关同名文件或 parent。传统隔离结果写入 `jobs/<jobID>`；快捷恢复在同一已认证工作区的独占 `payload/` 准备文件，再交付到用户本次选择的持久新目录。工作区标记和现有取消、清理、授权检查保持适用。旧 path-derived 计划／快照不重写或续期。

限制性 mismatch/unresolved/post-pause 记录只使用当前 durable fence、原结果分类及 CAS，不要求已经失败的目标满足成功权威，不签发新许可或推进成功 chain。完成 item 的补充 verification evidence 只能精确匹配既有 bytes、digest 和 checkpoint，不修改 terminal item。中断 adoption 在真实目标 verification 后重验当前权威及同一 durable handoff；覆盖还须核对 authenticated artifact tuple，删除须绑定原 consumed checkpoint/grant 并证明 final 与 captured 均已缺失。captured 未发布、标记矛盾、错误身份或观察失败保持 unresolved；此入口不盲重放写入、不替代清理、不新增 Runtime 自动 adoption。

多来源恢复只允许隔离目标。文件及 SQLite 来源使用采集时随点绑定的私有证据，验证其来源路径与文件系统身份。授权时核对真实目标的认证身份及规范路径，并比较目标文件系统与所有来源文件系统。标识相同表示无法确认隔离，停止恢复。路径字符串可以在不同节点或挂载命名空间中重复，同名路径按实际文件系统判断。缺少可比较证据时仍可按仓库读取条件浏览，禁止签发恢复写权限。选中目录会纳入空目录和其完整子树。常规文件逐项要求当前真实扫描结果。目录和相对符号链接以认证清单的类型、路径与链接文本验证。链接链至多 40 跳，每一项均须在同一来源输出内选中，最终须指向普通文件或目录。路径的中间组件必须是恢复后存在的目录。目录按父级在前创建，再写文件，最后创建链接。结果下载只提供已验证的普通文件。

in_place 的执行顺序从完整 canonical operation 集合派生：先按原相对次序执行非 delete，再按原相对次序执行 delete。canonical 排序、item ordinal、operation/delete-set digest、locator envelope 和 API item 顺序不变；checkpoint sequence 记录实际时间顺序。全体 item/operation 先核绑定，再按执行位置验证 completed prefix 与当前 pending anchor；required 必须位于首个 delete 前，consumed 紧随 required，所有写入先完成。旧 consumed authority 依不可变 checkpoint、原 grant/attempt 证明，不能把历史 node fence 强行与接管后的当前 node 行等同。

exact-mirror grant 的签发、pending handoff、消费及历史验证统一以 UTC RFC3339Nano 序列化同一期限。新 PostgreSQL grant 在生成绑定摘要及插入前向下截至数据库微秒精度；SQLite 保留纳秒。期限必须仍严格晚于事务当前时间且不超过原 checkpoint 上限，不重写历史期限、不引入时间容差或双摘要回退。

Repository restore request 由 WorkerCoordinator 在同一短事务内按 plan→job→preflight/grant→source→node→attempt→items/history 锁序构建，复用当前 canonical 来源和历史校验。未 armed 只接受 pristine/base chain，已 armed 按完整历史认证当前 chain；锁后及返回前检查时钟、lease 和原工作流期限。构建结果只表达解析意图，不授权远端写入；resolver、materialization 与 SSH 在事务外执行，first-write 和逐项 permit 仍独立重新观察、锁定重验。

仅在尚未调用 Repository 执行端口的构建失败，或已证明未 arm 的初始 source/snapshot/materialization 失败处，允许 `FailPristinePrewrite` 限制性关闭。事务须证明同一 running owner/fence、全 pending、零 checkpoint、workspace none、冻结起始 chain、无历史 armed 或接管者，并精确释放本 claim 的 source/node lease；同 owner 的过期 lease 只能关闭，不能续租或复活。先关闭 attempt，再将 job 标为 failed、分类 `pre_write_failed`；plan 保持 executed，items 保持 pending，原期限和已消费 grant 证据不变。source-drift supersession 保持原分类；已调用执行端口、可能 arm、已有历史或可能在途写入均不得走该快捷关闭。前端以“开始写入前失败”展示，未知分类继续拒绝。

公开 `pre_write_failed` 产品只能是 failed、零完成项和零写入字节；后端与前端 mapper 都拒绝其他状态或矛盾进度，不能把已经写入的产品展示为开始写入前失败。

enabled Runtime 从持久 isolated+succeeded/degraded+sealed 状态自动补发 ResultSet，重启不依赖内存通知。发布锁内完整重建成功 regular create/overwrite 集合与密封 locator；当前无秘密分类生产者，结果固定为 unknown/1/1，不代表扫描通过或非秘密。并发、提交确认丢失及重放须核唯一 set 和完整逐项一一对应，不重发 ID、不重置期限；缺失、多余、矛盾、active attempt 或无成功 regular item 不发布。取得锁后、CAS 前和事务返回前核原期限与回拨；不宣称 COMMIT 瞬间的墙钟保证，实际读取仍按当前交付期限拒绝。

workspace 的明文期限在首次写入时固定为 24 小时，与工作流期限和观察新鲜度分别管理；结果 retention 配置不缩短或重算该原期限。sealed 到期转换与发布互斥，且只在无 active attempt、无 ResultSet、认证 workspace 和中性 cleanup tuple 下原子变为 cleanup_due。enabled/disabled 均沿原 cleanup owner 的 claim→revoke→drain→验证→fenced 删除完成；disabled 不发布新结果。capture 或原路径缺失不等于删除成功，续行仍需有效 claim、认证残留与最终 absence 证明。两个批处理各持私有 high-water cursor 和独立批预算；LIMIT 只限制返回行及处理次数，不保证数据库扫描/排序工作量上界。graph 切换和关闭必须 cancel/join publisher。

workspace 与 ResultSet cleanup 的新 claim、接管及续租在计算 `now + cleanup_lease_ttl` 后按 PostgreSQL 微秒精度向下截断，同一新期限用于 node lease、job、ResultSet 和返回 claim；SQLite 保留纳秒。新 claim 的期限必须严格晚于未截断的当前时钟；续租仍须严格晚于原期限，若候选未推进则沿用原有增加一秒规则。普通阶段迁移与在途许可精确核对 claim 期限；显式 `delete_started`／`deleted` 续行沿既有规则，在 owner、cleanup fence／attempt、node identity／fence 和 phase 匹配且持久租约仍有效时，重载当前持久期限后校验与续租。marker 认证保持，不通过截断传入 claim、时间容差或改写原 workspace 24 小时期限放行。

作业查询中的删除确认是可选投影，只适用于in_place+exact_mirror。其他模式返回无删除检查点；合法running、尚未armed且没有任何检查点历史的镜像attempt也返回无检查点。仍须验证镜像attempt的live claim、source/node lease与fence；未armed却有历史、已有armed历史或tuple矛盾不可作为正常“尚无确认”隐藏。普通作业进度仍走完整item/state一致性校验，查询不签发或放宽删除权限。

enabled Recovery 仅当 Repository、target 和真正 ready 的 Processing malware evidence lifecycle 存在，且 metadata reconciliation 完成后才发布 admission graph；非空对象指针不够。启动时 Processing disabled/control-plane-only/stopped/无 installed reader，Core 可发布不接纳计划、授权或作业执行的 maintenance graph；既有 cleanup、结果补发、到期快捷作业结算、logical reconciliation 和 receipt reaping 继续，目标不可用时对账保持 blocked 并由 owner 重试，不能把未知证明为 clear。Processing 后来就绪不会自动开放该 graph。disabled Recovery 沿原语义仅运行 maintenance。已发布后 reader 故障使 effect fail closed，maintenance 仍可用。

`StartupWithConfig`、`TransitionSettingsWithRestore`、`TransitionCurrentWithRestore` 必须保持 graph owner。current-config mutation 仅已启动并安装 config/graph 后可用，启动前在 validate/persist/build/publish 前拒绝，zero config 不能隐式成为 disabled installation。target-root facade 仅给安全 `RecoveryTargetRootSummary`，exact encrypted row/absence rollback 用 Recovery 私有 opaque token。

旧 graph shutdown/join 无法证明时 unpublish、清 graph、sticky fence，跳过 persist/build/install。root mutation 成功但 candidate install 失败时先恢复 exact encrypted row/absence 再重建旧 graph；任一恢复/join 无证明就保持 nil publication 与围栏。只有 persistence 和 graph 都精确恢复才可重新准入。

回归覆盖两处漂移窗口（namespace observation 后、sealed issuance 后）× Task source/Node/credential，断言每 owner 外部观察仅一次、事务仅 durable comparison、零私有 canary；覆盖 Processing disabled/control-plane/ready/reader-failure 的生产组合、pre-start/current/disabled mutation、validate/drain/persist/construct/reconcile/install 各失败、不可 join owner、exact row/absence restore 与 sticky failure。执行 SQLite、required no-skip PostgreSQL authority selectors、normal/race 及 privacy/static 边界检查。

受控恢复的精确删除在捕获目标并重验身份、marker与live permit后，通过生产SFTP的有界`ReadDir(1)`确认目录为空，删除后必须核对absence。非空、枚举错误或关闭错误不得投影删除成功；捕获已发生时保留captured目录及其子项，不将此失败描述为原路径从未改变。

SFTP v3 的合法 NAME 包可以仅含 `.` 与 `..`；有界读取器最多连续跨过两个这种无实际子项的包，再要求真实子项或协议 EOF。第三个无进展包、零条目的 NAME、坏包、overflow、传输或关闭失败继续拒绝；空包不能伪造 EOF，非空目录与前后身份校验不变。

取消先独立中断本次SSH transport，使目录通道打开、握手、读取或关闭不依赖同一资源锁才能退出；正常关闭仍先释放SFTP，再关闭SSH，并join在途目录初始化和tracked files。目录状态锁不跨网络初始化，同次初始化调用共享结果；关闭后拒绝新打开，晚到session/reader由取得它的调用关闭。文件目录读取与关闭状态串行，普通文件句柄可由关闭路径中断；重复关闭不重复释放，正常关闭完成前保持取消watcher有效。释放失败沿现有安全错误合同返回，不跳过后续资源清理，也不把本地join等同于远端未知写入已停止。

普通版本化 Rsync 的采集证明由 `000106` 的 `encrypted_rsync_namespace` 保存。旧点与导入基线为 NULL，禁止回填。新普通点在 preparing 初始化为空，仅能在该阶段写入一次密文，使用后禁止降级。证明须精确匹配仓库、点、任务、执行、发布尝试和子租约围栏，且包含唯一文件树来源。完整副本、硬链接的完整种子和后续硬链接点均以实际尝试验证。归档后的读取仍核对冻结关联及当前有效绑定，不恢复写入资格。

隔离恢复到不同节点时，有证明的普通点沿用多来源点的文件系统隔离和事务内重验，禁止访问原机或在证明错误后退回实时检查。普通点只交付原有支持的文件。保留同节点、原位和历史点原有的非快捷实时验证。异机快捷恢复缺少证明时，在授权及选区检查后、提交扫描前返回 409 `rsync_source_namespace_missing`。新点提交时缺证明记录同名警告。合法浏览、下载和导出不受此限制。普通点快捷恢复也须取得当前扫描证据，扫描等待及失败按组合点约定处理。

### 临时工作区清理复查

受控与快捷恢复详情在作业终态后只为待清理工作区继续读取本人同一计划的原作业。首次按未来的 `retry_at` 复查，待处理、已到期或暂时读取失败时按分钟复查，连续请求至少间隔一分钟。页面隐藏暂停，重新可见时仅补查已到期的状态。离开详情、身份变化、已确认清理或已停止自动复查时结束工作区轮询。只更新工作区提示，保留文件交付、就绪复查和逐项分页，不触发写入。

仅在本人终态 isolated 作业详情无 ResultSet 时，按持久工作区状态返回可选 `workspace_cleanup`。待处理为 `{status: "pending"}`，已清理为 `{status: "cleaned"}`。上次失败等待复查为 `{status: "retry", reason, retry_at}`，时间是 UTC 最早可领取时刻。持续缺失且已停止自动复查时返回 `{status: "stopped", reason: "workspace_missing"}`，省略 `retry_at`，明确提示清理结果未验证。旧数据没有观察时不推断故障。禁止展示目录、标记、密钥、原始错误或内部租约。清理不改变执行结果、已发布目录、应用就绪或业务验证结论。

迁移 109 在原作业保存可选重试时间和封闭原因。目录未找到、身份变化、标记缺失和标记无效（`workspace_missing`、`identity_changed`、`marker_missing`、`marker_invalid`）从一小时起按领取次数倍增，最多八小时。访问失败、超时和证据不足（`access`、`timeout`、`unconfirmed`）从十分钟起倍增，最多一小时。

首次观察到目录缺失时仍按上述间隔复查。仅当工作区处于 `cleanup_due/drained`、从未验证归属、上次缺失记录到期后重新领取且本次再次确认目录缺失时，才停止自动复查。其他失败原因打断连续缺失判定。领取次数不能代替两次观察。领取后中断的过期租约仍可接管，接管后重新累计缺失观察。已有归属证明或进入删除阶段的工作区继续按原规则复查和验证删除结果。

失败只在核对当前作业、阶段、节点租约和 fence 的释放事务中记录。停止时保留 `workspace_missing`，将下次复查时间置空，保留领取次数、更新时间和未验证的清理阶段，不删除目录或记为已清理。调度在限量前跳过已停止或未到期的无主作业，直接领取也须加锁复核，成功领取后清除上次提示。回退到不识别停止状态的版本可能恢复自动复查。降级移除诊断字段时丢弃原因和等待时间，不改归属与交付记录。

双目标取消或失去执行权后，先中断并排空本次上传再释放占用。跨进程未决写入保留占用到原租约到期。调度在限量前排除清理所需节点已忙的作业。数据库端存在已确权的工作区且无未决效果时持双端租约清理。数据库端明确未创建或已确认清理后，应用端可独立按自身授权清理，不受数据库端凭据轮换影响。应用端打开清理会话和每次删除前都要核对当前登记范围与计划中的绑定。撤销、移走或重新登记原目录后，旧计划不能继续删除。

两端工作区均有明确结论才能报告 `cleaned`。若数据库端已发布并确认清理，随后数据库导入、连接探测或应用启动的回执丢失，工作区仍可结清，交付结果保留 `dispatch_unknown`。不得据此重发删除或启动操作。工作区写入或删除仍未确认、清理授权撤销或证据不足时，保留未确认并按原规则复查。连续缺失停止条件仅适用于上述 `workspace_missing` 情形。

### 多节点来源和配置交付

版本 2 仓库、恢复点、Catalog 搜索、来源清单及预览的操作员授权须覆盖当前任务主节点及全部来源节点。涉及历史点时还须覆盖生产运行冻结的全部节点，编辑任务不能放宽旧点访问。授权过滤先于分页和限量。没有额外运行快照的旧版单节点任务沿用主节点规则。

组合恢复点按采集时的清单读取。版本 2 每项保留 `started_at`、`captured_at` 和稳定来源 ID。文件系统证明中的来源及节点身份随原运行和恢复点加密绑定。来源间的采集窗口不代表同一数据库事务。原始权限、属主、时间和硬链接组须与点内路径及来源范围一致，不能从仓库暂存权限推断。旧点不补造缺失证据。

受管应用配置按点内相对路径密封。预览在 Core 校验仓库字节后解封，恢复时只经当前授权的目标工具私有通道交付所选内容，目标不接收 Core 加密密钥。工作区先按密文清单校验，解封配置、复核内容与链接组，再原子发布。发布回执的字节数对应冻结的传输清单；应用启动按发布后的明文大小及摘要校验。不能完整应用元数据时 `fidelity_limited` 表示保真受限。文件交付、数据库导入、服务就绪和业务验证分别记录，未验证的业务结果不得按服务就绪推断。

联合预检 `POST /recovery-batches/preflight` 只检查所选任务各自的计划和目标。恢复默认不调整备份安排。`POST /recovery-jobs/:id/followup` 在本人授权范围内显式请求后续安排，`GET` 同路径按作业回查回执。结果未知不自动重发。组合后继须核对实际运行卷与原库存。仅在已核实数据库导入、实例及后续采集凭据时，允许以目标端精确识别的已退役 PostgreSQL 卷补足原清单。现用卷和已退役卷合并后须与原卷集合完全一致，不能忽略额外、重复或缺失的卷。凭据与计划切换规则见[恢复后的备份安排](task-execution-recovery.md#恢复后的备份安排)。

SQLite 与 PostgreSQL 在首次提交 `task_backup_source_nodes`、`recovery_followup_preparations` 或 `recovery_followups` 插入时记录永久使用标志，阻止降级至不支持这些记录的版本。版本 2 只有一个来源节点也写引用，准备任务即使尚未切换计划也触发保护。清除引用、改回版本 1 或删除任务均不解除。仅预检或默认仅恢复不产生这三类记录。

版本 2 来源清单最大 64 MiB。文件来源可包含多个命名卷的文件系统证明，SQLite 须按同一来源和节点绑定主库、WAL、SHM 和 journal，逻辑导出的 PostgreSQL 不构造物理目录证明。异机恢复按冻结证明核对全部来源与目标隔离，不通过当前任务重建历史绑定。版本 1 沿用原证明格式，不增加来源节点字段。

配置路径包含来源输出前缀。单文件明文最多 1 MiB，密封后单文件最多 2 MiB，每点配置密文合计最多 32 MiB。同来源硬链接别名也须保护，不能确认完整性时拒绝发布。版本 2 PostgreSQL 的 `pg_role_evidence` 单独密封，绑定输出路径和导出摘要。不得在探测摘要、回执或日志公开明文配置、角色关系、凭据或私有证明。原有明文配置按原清单读取，不在读取时改写。配置保护不等于整个仓库加密。

快捷发布只在未公开的树内按同来源硬链接组重建链接，解封后仍须内容和长度相同。权限、数字 UID/GID、修改时间依据原始证据应用并复核。禁止跟随符号链接修改目标、设置特权位或在属主不匹配时授予其他用户或组访问权。目录保留属主读取和穿越权限。缺少元数据或未完整恢复时提示 `fidelity_limited`，不承诺恢复 ACL、扩展属性或主机账号。内容不符、链接重建或必要校验失败时阻止发布。

仅认证的版本 2 清单能证明哪些条目是系统生成物。根清单、已声明的 PostgreSQL 逻辑导出、所有来源树以外的输出包装祖先，以及逐项登记的镜像目录、归档、索引和卷包装目录本身无需原文件属性，仍须验证内容、类型和私有权限。不得按名称推定。SQLite、真实目录及链接、卷根及其内容和普通同名文件仍需原始属性。旧点缺少属性或权限未能还原时仍按受限处理。

普通版本化 Rsync 从已验证的提交清单读取原始属性及同一恢复点内的硬链接关系。不得从不同版本之间共享的仓库 inode 推断点内硬链接，也不为旧点补造证据。按原发布模式迁移仍须满足[完整选区、来源与保真要求](task-execution-recovery.md#恢复后的备份安排)。

### 应用识别与数据库导入

采集探测、启动预览和目标启动使用相同的受限 Compose 编译规则。只解析已选范围内的 `compose.yaml`、`compose.yml`、`docker-compose.yaml` 或 `docker-compose.yml`。每目录只允许一份，最多 128 个项目、合计 128 个服务，编译读取相关文件合计最多 8 MiB。单项目保留原清单摘要，多项目按排序后的路径及对应配置摘要绑定。缺失变量、越界挂载、未验证的卷、依赖冲突或循环、不支持的配置和架构不匹配均不能自动启动。镜像副本按项目保存索引和归档，加载时核对摘要、平台和不可变镜像身份，不用同名标签替换不符的副本。启动预览不能代替实际发布与启动时的复验。

`guided-intent` 与 `guided-start` 将可选 `database_scope` 和启动意图一起绑定。默认不导入。组合应用导入须选择 `start_after_restore=true` 和 `management=compose`。声明 PostgreSQL 来源的组合点不能以省略范围的方式启动空库。`database` 仅接受已选且清单验证通过的完整单库导出，逐份按路径和唯一摘要匹配，不能扩大到未选库。`cluster` 须显式授权整包，不与单库来源混用。

排除 PostgreSQL 物理挂载前，须核实同节点 `docker-postgres` 逻辑来源指向该服务实际运行的容器。项目路径由文件来源的输出路径与其下的项目相对目录拼接。导入时逐份将 `ProjectPath`、`Service` 与编译所得 `ProjectDir`、`SourceName` 精确匹配，使用合并重命名前的 Compose 服务名。已有绑定即使只有一个实例也须匹配。不同项目可有同名服务和同名库，同一实例不得重复导入同名库。每个目标数据库服务均须有对应导入。

旧点缺少绑定时，仅有一个受支持的官方 PostgreSQL 服务且该服务未标记 `RequiresPGImport` 才可按单实例继续校验。多实例、要求绑定却缺失或绑定不匹配时拒绝自动导入，不按库名、`POSTGRES_DB` 或凭据猜测实例。按随点配置核实应用登录、属主、权限和所需成员关系，不承诺重建未选库的角色或全局密码。角色证据认证失败时以 `409 pg_role_blocked` 拒绝授权，执行期角色失败仅返回脱敏分类。

混合应用须能从显式 PostgreSQL URL 或完整的主机、库名、用户及密码环境变量核对选中库、目标服务和应用登录。不能由数据库服务默认账号替代。仅挂载连接文件、无法解析的 JDBC 或 Spring 设置、冲突覆盖和缺少明确归属的外部主机均不得猜测重定向。保留已交付文件，拒绝无法验证的自动启动。纯数据库项目仅核对数据库。独立实例按已确认的容器身份管理，不为纯数据库项目生成应用管理命令。

普通版本化 Rsync 的历史整包只开放独立导入。须有可核实的离线证明和完整索引，唯一选中文件为 `.xirang-postgres.sql` 或 `.xirang-docker-postgres.sql`。识别 `postgres_cluster` 时完整读取并核实原生集群 SQL 头、强摘要及当前会话、授权与选区。预览识别不能代替授权。最终授权须核实 `offlineRsync`，仅允许与原采集节点不同的隔离目标，同机即使识别成功也拒绝独立导入。明确选择 `database_scope=cluster`、`start_after_restore=false` 并省略 `management`，以同一文件摘要绑定预检和派发。目标复验完整结束标志及主版本，只使用本地匹配主版本的官方镜像，创建无网络的新实例，不发布端口、不启动应用。普通文件交付不自动触发此流程。

数据库导入在文件交付后独立记录 `pg_import` 派发和回执。组合启动使用新实例、独立存储和内部网络，不复用旧数据库挂载或发布端口。`compose_up` 前重验已导入的摘要顺序及容器身份，禁止重建或替换这些实例。缺失回执或派发结果未知时不重放。`GET /recovery-jobs/:id/delivery` 的 `database_status` 区分 `not_requested`、`pending`、`imported`、`failed`、`unknown`，可附 `database_reason=pg_role_blocked`。`business_status=unverified`，导入或就绪成功均不能代替原业务账号登录、历史核对、读写及重启验证。联合预检与后续安排见[任务执行与恢复](task-execution-recovery.md#应用恢复向导与联合预检)。

数据库状态以作业终态和持久回执共同判定。已请求导入但派发前取消为 `failed`。已派发且结果无法核实，包括远端写入后最终核验失联，保留 `dispatch_unknown` 和 `database_status=unknown`，暂停同机后续派发，禁止自动重放。明确拒绝且确认未实际启动应用时结束该次启动派发，保留已确认的 `imported`。可选 `database_container_ids` 仅取自已确认导入的完整容器 ID。文件交付按 `files_published` 独立显示，导入失败或未知不抹去文件交付事实。

组合导入的独立实例沿用并复核支持的重启策略。单库导入名为 `postgres` 的默认库时，须验证密封的角色与库属性证据及归档中的建库、属主信息，恢复并核对原库属主、连接权限、库级设置和角色在该库内的设置。表级读写成功不足以证明这些条件。旧单库归档缺少默认库证据时保留文件交付，拒绝自动导入。历史集群整包另按整包授权和验证规则处理。

启动选区按完整认证清单判断受管输入，缺少索引、归档或标记时不得按无副本旧点使用同名镜像。Compose 与 Engine 在启动前按已发布的大小及摘要复验只读普通文件挂载，不把可写数据目录的正常变化当成配置漂移。

预览的 `images_bundled` 表示全部所需镜像均有随点副本，`images_cached` 对受管镜像按精确 ID、对无副本的历史镜像按原引用判断。`platform_compatible` 单独表示目标平台兼容性。加载首个副本前核对全部项目的平台要求。

按声明顺序解析 `env_file`，允许引用同一文件的前项和前一文件已定义的变量，结合项目变量解析，后续文件可覆盖前项，显式 `environment` 最后覆盖。未定义且无默认值的引用拒绝解析，不从宿主进程补值。

### 同任务双目标交付

`POST /api/v1/recovery-plans/guided` 省略 `database_target` 时保持原单机语义，旧计划、摘要、授权重放和租约不变。原目标字段指定应用端，仅创建计划时可另传 `database_target`，其中 `target_node_id` 必须是不同的数据库节点，`absolute_destination` 指向已有父目录下的新目录。仅允许显式选择整个已认证的版本 2 受管组合点，且应用与指定库可分离。启动意图须同时满足 `start_after_restore=true`、`management=compose`、`database_scope=database`。数据库服务必须由逻辑归档导入，不得依赖应用端或其他服务。应用间依赖保留。缺少可核实的应用登录、角色证据或服务绑定时拒绝，不能改为本地空库、整包或只恢复文件。

双目标创建必须省略 `entry_ids`，两端各传 `absolute_destination`，应用端不能以 `target_root_id` 替代。已有登记位置时仍须满足该节点的恢复范围限制。计划创建、读取和预检以 `database_target_node_id`、`database_absolute_destination` 成对投影已选数据库目标。联合检查、意图、启动和重放从原计划取值，不接受再次换机。二次验证同时绑定两端节点、目录身份、内容分配、配置、服务和连接意图。双端分别复核 SSH 信任、凭据修订、权限、容量、来源隔离和不覆盖条件。双目标不可用时返回 `409` 和 `data.reason.code=split_target_unavailable`，不静默回退到单机。

两端分别从本地 Docker Engine 只读获取网络与平台证据。受信 Swarm 必须恰有两个节点，均为 `Ready`、`Active`、`Reachable` 的 Linux manager，Engine 身份不同，节点与对端身份相互对应。首次写入前须唯一确定同一条已存在、空闲且专用的 Swarm overlay，要求 `Internal`、`Attachable`、启用加密、非 ingress，无第三方端点或服务。两侧集群、网络 ID、名称及配置摘要一致。仅凭私网 IP、同名网络或调用者提供的地址不能通过。证据缺失、歧义或漂移时停止派发，不创建网络、不发布数据库端口。后续验证须区分本作业已确认的端点和外来端点。

双目标 `launch-preview` 明确返回 `application_ports` 和 `application_bridge_services` 两个数组。无映射时两者均为 `[]`，单机省略。每条映射包含 `service`、`host_ip`、`host_port`、`container_port` 和 `protocol`。`host_ip` 为空字符串表示所有接口。桥接服务列表须与有映射的应用服务去重集合完全一致。缺失、非法或不匹配时阻止启动并要求重检。预览、二次验证和启动使用同一份已绑定的拆分计划及摘要，不接受再次输入映射或网络选择。

仅对原有业务端口且经认证的应用服务保留项目默认桥接出口。项目内 `.xirang-images/bridge.json` 的证据绑定原服务名、不可变镜像身份和原端口映射。原网络仅内部可用、网络未知、旧点缺少必要证明或证据不符时拒绝有端口服务的拆分。不得仅凭镜像名或端口配置授予出口。数据库服务、数据库保留别名及容器目标端口 5432 不得作为业务桥接入口。

经批准的应用服务同时加入本恢复项目的默认桥接网络和加密专网。无端口服务、数据库端和连接探针只用专网。业务映射沿用冲突检查，监听地址、宿主端口、容器端口和 TCP/UDP 协议须逐项与本次批准的原映射一致。不得新增、扩大、随机发布或为数据库及跨机通信开放主机端口。重建沿用原恢复项目名和生成的管理配置，替换容器须重新核实身份。

预检不创建探测容器，不要求预缓存镜像，也不能据此确认数据库连接。授权后从应用端使用已认证的 PostgreSQL 镜像逐账号实连数据库端，核实登录和实例身份。失败保留已确认的数据库导入回执并阻止应用启动。

迁移 111 将数据库目标绑定及分端交付证据分别关联原计划和原作业，私有证据加密保存。首次持久化数据库目标后永久阻止降级到 111 以前，即使尚未启动作业。两端共用原作业主租约、尝试和栅栏，统一续租、释放。任一端均须参与节点冲突检查。分端维护独立工作区、发布证明和效果回执，执行前记录派发，回执按修订更新。无法确认效果时先对账，禁止自动重放。只清理能证明属于该作业的未发布资源，不跨端撤销已发布内容。

数据库端仅接收导入必需的逻辑归档、数据库镜像和私有参数，不交付应用目录或应用配置。应用端不接收逻辑归档，不创建本地数据库实例。两端核对同一受管 PostgreSQL 镜像身份。先在数据库端导入，再由应用端临时客户端按应用账号实连并核对数据库实例身份，验证通过才启动应用。生成的应用配置保留目标服务映射，重启不能改回原地址。网络细节、连接秘密、路径证明和内部摘要不进入公开响应或日志。

双目标交付视图沿用 `files_published` 和 `services` 表示应用端，`database_files_published` 和 `database_phase` 表示数据库端文件及阶段，`database_phase` 沿用 `phase` 枚举。`database_status` 和 `database_container_ids` 指数据库端导入结果与已确认容器，`database_connection_verified` 表示从应用端核实连接。单机省略双目标专属字段。任一端的发布均不能推断另一端成功，实连和应用就绪也不能将 `business_status` 从 `unverified` 提升为业务已验证。

预检和派发须逐一核对同一应用内的全部 PostgreSQL 连接引用，不能由一个可重写的 `PGHOST` 掩盖另一个无法一致重写的连接串。应用端探测容器只连专网。探测及清理结果未知时保留未决效果和数据库端已确认回执，不重放。实连后、启动前再次核实双端私网成员，出现第三方即阻止启动。未派发启动时 `app_started=false`，启动结果未知时省略该字段，不能据数据库导入成功提供应用管理命令。

`job.progress` 的 `transfer_total_bytes` 和 `transfer_confirmed_bytes` 按两端实际传输合计，共享镜像按两份计。`delivery.progress.item_index` 按数据库端在前、应用端在后的实际传输顺序编号，`transfer_confirmed_bytes` 为当前文件开传前确认量，`item_bytes`、`transferred_bytes` 描述当前文件。逻辑条目按 `placement` 区分 `application`、`database`、`both`、`source_only`。两端写入的逻辑条目只计一份，仅供核验的条目保留验证量且写入量为零。

双端计划创建、重读和预检还须返回应用端 `absolute_destination`。历史以 `database_target_node_id` 和 `database_node_name` 补充数据库目标，按任一端筛选或搜索，同名按角色和编号区分。重开保留可核实的进度与停止阶段，未公开的内部操作不得导致丢失整个投影。详情不可读时只展示已核实的分端事实。已确认启动后的就绪复查独立于保真和迁移条件，最新结论更新当前就绪状态，保留原超时记录，不降低迁移要求。

### 快捷恢复交付

同一次受权的直接路径恢复尝试可以在创建工作区、检查、准备、发布、启动和检查就绪时共用一份已验证的目标工具。复用范围止于本次执行尝试，不能按作业 ID 在尝试间共享。后续重新领取、独立复查均重新建立身份和授权。多服务复查只允许在一次请求内共用工具。启用自动接受未知主机的登记根仍按服务分别建立连接，沿用原主机信任策略。预检不暂存交付工具。

每次派发仍使用独立的一次性请求，在执行前复核目标、凭据、租约和工具身份。失去执行权或无法确认远端操作结果后停止复用，不重发不确定操作，不删除身份不明的文件。批量读取同一时点的路径信息不能代替跨写入、重命名、执行或清理前后的独立观察，不能复用以前的授权结果、文件摘要或可用空间。

`GET /recovery-jobs` 为当前发起人的快捷恢复提供分页查询。按恢复点、任务、目标节点、时间或状态筛选均须在归属限制内完成。列表与详情使用同一计划、作业和交付记录。列表不返回私有工作区、原始命令、凭据或执行回执。历史链接保持有效，缺失的旧观察不得用当前运行环境推算。页面语义见[任务执行与恢复](task-execution-recovery.md)。

就绪检查仅核验已记录的应用资源。Kuma 还须从目标机回环地址访问匹配的发布端口，接受 HTTP 2xx 和 3xx 并复核资源身份。检查超时不得触发重建或重复启动。工作器退出与超期结算错误须带作业关联信息并按[日志合同](../backend/logging-guidelines.md)脱敏。提交结果不明时先读取持久事实，旧执行代次不得覆盖新结果。数据库无法写入时，不能宣布作业已结算。

- admin 选定精确恢复点、选中范围、目标节点和启动意图。整点范围按当时授权的 Catalog 根级条目展开。`POST /recovery-plans/guided` 的 schema 1 请求必须且只能提供 `target_root_id` 或 `absolute_destination` 之一。前者沿用已登记目标根及本次相对 `destination`；后者仅用于目标节点没有登记恢复位置的首次使用，输入须为规范 POSIX 绝对路径，末尾为本次新建的单个目录名，上层目录必须已存在，不得静默清理路径。成功读取目标列表为空时界面提供直接路径输入；读取失败不能当作空列表。已有登记位置的选择和权限保持原有行为。
- 已提交的组合恢复点如果未保存采集时的来源证明，快捷恢复在确认来源授权和选中范围后、提交扫描前返回 `409`，`data.reason.code` 为 `composed_source_namespace_missing`。已创建的有效快捷恢复草稿在预检也返回同一原因，页面提示换用其他恢复点或查看息壤服务日志，且不会自动重建计划。必需证明绑定原采集，不补写到已提交点。
- 组合恢复点成功提交但缺少来源证明时，Core 发布日志记录 `composed_source_namespace_missing` 与恢复点和任务执行 ID。该点仍可浏览，现有下载和导出权限继续适用。
- 快捷恢复创建组合来源计划时，先确认所选文件的当前扫描证据。通过来源授权和范围校验后，缺少证据的普通文件以交互优先级提交给 Processing。请求通过同一计划幂等键和文件身份复用在途检查。实际已受理且仍可完成的检查返回 schema 1 `202`、`status: "scan_pending"` 和 `poll_after_seconds`。页面保留原选择和幂等键，按提示查询直至可创建计划。当前请求绑定的扫描最终失败时返回 `409`，`data.reason.code` 为 `guided_scan_failed`，页面停止查询并提示重试或选择其他恢复点。读取失败或 Worker 不可用沿现有错误合同处理。预检、二次验证和执行仍要求完整且有效的安全证据。后台回填暂停继续适用于后台任务。
- 组合恢复读取来源清单前后均核验提交标记和完整树，所选条目仍与当前 Catalog 和仓库绑定复验。仅在支持相应内核能力的 Linux 本地受管完整副本上，同一次授权观察或同一执行尝试的文件传输阶段可复用已认证的清单和固定目录。每次仍核对当前标记、根、文件及目录身份、链接和变动证据。未选文件漂移、失去监视或授权变化均拒绝继续。启动时不支持此能力的环境沿用完整校验，无需新增配置。短时只读租约检查不会跨文件传输持有。实际文件传输、内容安全判断和目标复读仍须验证，首次写入和不可逆发布前重新读取整树。不同作业或重试不得共用证明。
- 恢复预检使用单独的请求处理和响应写入时限。允许长于 Core 通用写入时限的预检返回实际结果。工作仍受计划有效期及客户端取消约束。预检冲突或不可用时，Core 日志使用服务端请求 ID 关联失败阶段和固定原因。响应不公开目标路径、凭据、远端输出或内部证据。
- 恢复辅助工具使用的 SSH 命令在输入完整写入后，关闭输入端时收到通道 EOF 可继续等待并校验命令退出状态和响应。写入失败、非 EOF 关闭失败或远端结果未知仍按既有错误处理。
- 直接路径由服务端分解为已存在的父目录和精确叶名；计划和预检将权威绑定到规范化后的真实父目录身份与该叶名，并检查节点、SSH 身份和凭据用途、权限、文件系统、容量、来源重叠及目标冲突。父目录或目标身份漂移、已有同名项和不满足当前授权均拒绝，交付时仍须保证不覆盖。现有 SSH 连接、主机密钥校验和恢复授权策略继续适用，直接输入路径不创建通用目标根，也不授权任意写入。
- 直接路径计划的 intent 和 start 沿用相对 `destination` 字段，值必须精确等于创建计划时的叶名；登记根计划继续使用原相对路径。计划投影中的 `target_root_id` 保持不透明，不公开本地路径。仅作业所有者可读的 schema 1 交付视图仍以 `destination` 返回登记根下相对路径或直接路径叶名；直接路径另可返回 `absolute_destination`，使重载后能展示所选位置。
- `asset.guided_recover` 使用一次 TOTP 二次验证，绑定当前登录和封存的计划、预检、目的地及启动意图，一次事务内消费证明和内部写入授权，写入作业、依赖租约与交付回执。仅同一身份、幂等键、会话和意图可以找回该次作业。旧授权不能启动快捷恢复。单目标启动检查出错时须由操作者明确选择只恢复文件或重试。双目标不能更改原计划的启动意图或目标。
- Core 交付工具随镜像提供 Linux amd64/arm64 制品，仅在已接收的作业内按目标节点架构暂存及校验。工作器在每个远端效果前验证同一作业的源与节点租约和尝试身份，记录派发事实，遇无法确认的效果停止重放。工具验证目标身份和容量，用同挂载的已验证完整清单原子发布新目录。已有目的地、路径或挂载漂移均不得覆盖。临时工作区和结果集清理不拥有已交付目录。
- 快捷恢复在目标端私有工作区内以有界 SFTP 流水线传输文件及交付工具。快捷直接路径的普通文件可在目标本机计算 SHA-256，校验读取前后的文件身份、权限、长度和稳定性。缺少本地校验工具时保留 SFTP 回读，身份或内容不匹配时拒绝继续。不能跳过写入后确认、逐项验证和交付前完整清单校验。直接路径的私有工作区及普通文件、目录、相对符号链接的创建和校验可跨越同一次尝试的成功续租。
- `POST /recovery-plans/:id/launch-preview` 只观察发起人的计划和目标启动条件。可选 `management` 与启动意图和幂等重放绑定，省略时兼容原 Engine 模式。原生 Compose 仅使用受控生成的配置和独立项目名。已有资源冲突不得主动接管、重建或删除。派发前持久记录，收齐各服务真实容器、镜像和网络身份后再记成功，派发后无法确认时禁止重放。
- 进度的 `events`、`heartbeat_at`、`verified_bytes`、`operation`、`checks` 均为可选观察。`checks` 计检查尝试。切换阶段或条目时清除上一操作。接收进度在已确认字节基础上计入正在上传或校验的下一项已传字节，条目落账后不能再加一次。显示数值和进度条必须一致且不超过总量。`verified_bytes` 只用于累计读取工作量统计，用户看到的单项校验大小至多为文件本身的大小。
- `progress.attempt_id` 是可选的执行尝试标识。仅同一次尝试允许沿用之前观察到的上传进度。接管后或缺少尝试标识时，以已确认记录和当次观察为准，不得仅按作业接收时间沿用旧尝试的字节数。
- `readiness_failed` 表示检查明确未通过，`readiness_timeout` 表示超过检查预算。自动检查从持久记录进入检查开始，共享 120 秒，重试和多个服务不重新计时。后台超期结算留出 20 秒收尾时间，作业绝对期限优先。`finished_at` 仅取可确认的结束时间，失败阶段与已确认的 `app_started` 分别提供。
- `POST /recovery-jobs/:id/recheck` 仅对已结束且有交付及启动证据的本人作业复查。按保留的标识核验服务，保存 `last_check`。同一基线的并发复查不能覆盖先提交的有效结果。作业详情、交付详情和快捷恢复列表按同一规则返回可选 `guided_readiness`，包含 `status`（`ready`、`not_ready` 或 `unknown`）和 `checked_at`。仅在可信的已交付、已启动且无未决操作的记录上，用最新有效复查更新当前状态。保留原始执行结论和结束时间。通知语义见[告警与健康](alerting-health.md)。
- 交付详情以 `recheck_available` 表明能否复查。旧记录只写有检查阶段、没有明确的启动证据时，不允许凭该阶段推断已启动。单独的 `last_check` 不能替代当前状态判定或开放访问链接。
- 对可能出现在不同阶段的 `execution_timeout` 和 `unavailable`，只有有效持久进度证明停止在 `checking`，且发布与全部启动回执完整时，最新可信复查才能更新任务当前状态。启动阶段的错误、未确认派发或缺失阶段都不能据此显示成功。
- 新接收的快捷直接路径隔离恢复须在预检有效期内完成接收，消费绑定本次意图的单次 TOTP 证明及写入授权。接收后的作业绝对期限为接收时间加执行时限，排队时间也计入；已消费的短期写入授权或原登录会话到期、登出均不缩短该期限。作业继续使用接收时绑定的预检，工作器持续验证当前源、节点和尝试租约。续租及接管继承已记录的绝对期限；既有作业及恢复点不改写，其他恢复路径保持原期限规则。
- `GET /recovery-jobs/:id/delivery` 可附带 `progress`：`stage` 为 `preparing`、`uploading`、`verifying`、`publishing`、`starting` 或 `checking`，`started_at`、`deadline_at`、`updated_at` 为 UTC RFC3339 时间。可选非负整数 `item_index` 为从 1 开始的当前处理位置，`item_bytes` 为当前条目大小，`transferred_bytes` 仅为观察到的当前条目上传字节，`bytes_per_second` 为观察到的上传速率，`ssh_connect_ms` 为 SSH 建连耗时而非网络往返时间。可选 `network_issue` 为 `slow_connection`、`disconnected` 或 `timeout`，仅在有实际证据时提供。缺少进度或旧响应仍须正常显示；进度和网络提示只反映观察，不代替已确认的作业、文件交付及启动结果，也不把浏览器与 Core 的连接状态当作目标 SSH 连接状态。
- 已确认超过绝对期限的作业通过交付视图返回 `failure_code: execution_timeout`。若已有派发且缺少结果回执，则继续显示 `unknown` 和 `dispatch_unknown`。超时结算保留此前已确认的写入量和文件交付证据，且不会重放未知的远端效果。
- Compose 启动只使用已选项目的已验证配置及清单可编译出的受限参数。识别过程不运行目标程序。选定启动后，目标工具只在已交付的数据上访问本机 Docker，依序创建本作业资源、记录返回身份，按这些身份启动及验证。配置不受支持时须由用户明确改选只恢复文件。文件交付、选定的数据库导入和服务验证均有对应持久证据才记作该作业成功。启动失败或结果未知不撤销已交付文件。
- 104 交付记录绑定已有恢复计划及作业，不回填旧计划。SQLite 和 PostgreSQL 都拒绝改绑交付或复用证明与幂等键。已建立交付记录时保护所需 schema，升级不得混用不理解交付记录的 worker。
- 105 随直接路径计划保存精确叶名与父目录的物理身份。创建计划和记录应为同一事务。临时工作区按该计划和作业验证所有权，清理时保留已交付目录。首次写入后需要原记录完成重启、对账和清理，已创建直接路径计划的数据库拒绝降级到 104。

## 快照异常比较

Restic anomaly 在成功备份后的有界异步路径执行，不改传输结果。managed 模式只比较同 Task 精确血缘的相邻 committed 恢复点，不允许仓库 latest 推断；managed-history 关闭模式仍保持此边界。churn 使用排除当前 diff 的最近 10 条历史统计，至少已有 3 条历史 diff 后才比较均值加 3σ；勒索扩展名检查不等待该基线。事件默认记录，通知由 `anomaly.alerts_enabled` 明确控制。回归分别证明 insufficient baseline、当前样本排除、ransom 独立触发和共享仓库跨 Task 隔离。

## 回归证据

变更边界须覆盖：registry 未知/重复/缺端口；400/404/409/501/503/500 与隐私扫描；probe-first 无写入、绑定漂移、显式替换、断连/重连 revision、事务回滚与唯一性竞争；本地/SFTP traversal、symlink/race、特殊文件、root rename、Range、限额、取消和 close 错误；真实命令替身的严格 argv/schema/secret stdin 与无越权变更。

发布回归覆盖 Restic 最终 summary/tag/original、stored reconstruction、fence/deadline/backoff/worker shutdown、共享仓库隔离、Repository-only latch、所有 legacy 消费者；Rsync staged 硬链接关系和无旧点修改、首次预检前旧目标/来源路径分离及预检后受管根移走/控制目录缺失的零磁盘副作用 409 拒绝、迁移 CAS 超安全整数及同窗 activation→rollback；Rclone 所有合法/非法摘要组合及 safe projection。双引擎迁移、必需真实 PostgreSQL、race/重复测试不得以静态文本或 SQLite 成功替代。

Provider 回归还须单独证明固定版本正例与旧版/新版/prerelease 否定、动态配置/并发限额变更、未知 Range 能力拒绝、可变 observed head 原位更新，以及所有 stream 的 close 错误和取消能到达最终 owner。

源码入口：[Provider](../../../backend/internal/backupasset/provider/registry.go)、[Repository](../../../backend/internal/backupasset/repository/service.go)、[发布协调器](../../../backend/internal/backupasset/publication/contracts.go)、[版本化前端边界](../../../web/src/lib/api/tasks-api.ts)。
