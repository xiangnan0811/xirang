# 备份、恢复与快照

本文档说明备份策略、仓库迁移、恢复操作、保留策略和可信度判断。生产环境恢复演练当前不可用。开发实现与回归要求统一见[领域合同入口](../spec/domains/README.md)。

## 从恢复页开始

恢复页显示“尚未选择恢复点”时，管理员和操作员可以打开“浏览恢复点”，在文件页选择可用版本。从任务或恢复点链接进入时，文件入口保留原任务或恢复点。只读用户和身份切换期间仅提供概览入口。

在可恢复的受管 Rsync 版本上，点 **恢复此版本**。只恢复部分内容时，勾选目录或文件，再点 **恢复所选**。按名称选择目标节点：

- 如果该节点已有登记的恢复位置，选择其中一个，填写本次要创建的相对目录，例如 `apps/kuma-restored`。上层目录须已存在。
- 如果成功读取后确认该节点没有登记位置，可在同一对话框直接填写目标节点上的绝对路径，例如 `/srv/restores/kuma-restored`，无需另行登记。示例中的 `/srv/restores` 必须已经存在，`kuma-restored` 是本次新建的目录。使用规范的 POSIX 绝对路径，不要包含 `.`、`..`、重复分隔符或末尾斜线；系统不会替你整理路径。

系统会检查当前登录是否有权恢复、节点连接及目标是否可用、上层目录身份和权限、空间、来源与目标是否安全分离，以及目录名是否冲突。已有目录或其他同名项不会被覆盖；预检失败时请处理提示后重试。目标读取失败不等于没有登记位置，请重试读取。

组合备份中有文件尚未完成安全检查时，弹窗会显示扫描状态。息壤会检查本次选中的文件，检查完成后自动继续预检。系统平时暂停后台回填时，这次恢复仍可发起所需检查。

选中的备份包含受支持的 Compose 项目时，**恢复后启动** 默认勾选，可取消。若无法检查启动方式，可重试检查，或明确选择只恢复文件后继续；系统不会因检查出错而自动改为只恢复文件。点 **恢复并启动** 或 **恢复文件**。自动预检通过后，按提示完成一次绑定本次恢复意图的验证。息壤随后传输并校验文件，交付到你选择的目录，再按选择启动服务。恢复页显示实际处理量、文件交付状态和启动结果。已交付文件可以长期使用。启动失败时，已交付文件仍可使用；临时恢复工作区继续按原期限清理。源实例、域名和新机后续的备份任务由你安排。

目标端使用节点现有的 SSH 连接和登录身份，仍须满足当前节点、凭据用途和恢复授权策略；填写路径不扩大该身份的权限，也不绕过主机密钥校验。目标需要 Linux amd64 或 arm64、可执行的私有 SSH 主目录、SFTP 及支持原子创建新目录的文件系统。勾选启动还要求该身份可访问 `/var/run/docker.sock`，Docker Engine 支持 API 1.44，且使用的镜像已缓存或可匿名拉取。Kuma 自动验收要求发布可从本机访问的 TCP 端口。条件不满足时，作业会显示受阻阶段及已交付文件的状态。

能浏览备份点不代表能恢复。列表中的已登记位置也不代表在线或可写。已有的隔离恢复计划和作业继续通过原向导查看，临时结果的有效期会单独显示。

<a id="升级与灾难恢复"></a>
## 不可逆退役升级与灾难恢复

节点监控职责收敛与服务监控退役是两次独立的不可逆迁移，删除范围和告警来源集合分别定义如下，不能把后一次退役算入已发布的前一次迁移。实际停机、排空、备份校验、旧版隔离恢复演练以及 SQLite/PostgreSQL 的恢复操作按[部署指南的升级 runbook](../deployment.md#备份职责收敛升级)执行。任何一步无法确认时都应 **STOP**，不能先让新旧 writer 混跑。

### 节点监控职责收敛的删除边界

`backup_focus_retirement` 只删除已退役的节点监控、节点系统日志和可配置看板存储，不删除备份资产或任务领域历史，也不删除服务监控配置与采样表：

| 退役并删除 | 保留 |
|---|---|
| `node_metric_samples`、`node_metric_samples_hourly`、`node_metric_samples_daily` | 备份资产元数据、Repository/RecoveryPoint/Catalog 及 Provider 备份内容 |
| `node_logs`、`node_log_cursors` | `tasks`、`task_runs`、任务流量采样、Task/TaskRun 日志和历史任务统计 |
| `dashboard_panels`、`dashboards` | 安全审计、凭据审计、任务审计及其它仍有效的审计链 |
| Node 的 `disk_used_gb`、`disk_total_gb`、`last_probe_at`、`consecutive_failures`、`log_paths`、`log_journalctl_enabled`、`log_retention_days` | `anomaly_events` 主表及 snapshot-diff、Sigma、事件保留和通知链；仅删除退役 forecast 字段/来源 |
| `reports.disk_trend`、`anomaly_events.forecast_days` 及退役设置 | 任务 `success_rate` SLO、RPO/RTO、到期提醒、维护窗口、备份健康/可信度/存储用量接口 |

availability SLO 定义及 Alert 的 `slo_id` 引用在告警 ID 集合物化后清除并删除；对应 Alert 行和投递证据仍保留。任务 `success_rate` SLO 不受影响。

退役设置键包括 `node.probe_interval`、`node.probe_fail_threshold`、`node.probe_concurrency`、`logs.retention_days_default`、`anomaly.enabled`、`anomaly.ewma_alpha`、`anomaly.ewma_sigma`、`anomaly.ewma_window_hours`、`anomaly.ewma_min_samples`、`anomaly.disk_forecast_days`、`anomaly.disk_forecast_min_history_hours`、`metrics.remote_url` 和 `metrics.remote_bearer_token`。配置导入按当前 Settings 注册表逐项正常校验；旧导出若含这些退役键或其它未知键，整份导入拒绝并保留当前配置，不能静默丢弃键后继续写入。已保留的 `probe`/`node_logs` SSH scope 只是历史限制的解析、展示和保留，不恢复执行生产者，也不能被过滤成“空 scope=全部用途”。

该迁移只封存 `^XR-NODE-[0-9]+$`（含沿用同一旧代码的历史手动连接测试失败）、`XR-NODE-DISK-FULL`、退役 EWMA/`disk_forecast` 来源及 availability SLO 告警。`XR-NODE-EXPIRY-*` 到期告警和服务监控告警不属于它的退役集合；仅升级到这一边界时，HTTP/TCP 服务监控仍按原合同运行。历史迁移及其验收保持这一语义。

### 服务监控退役的独立删除边界

后续 `service_monitor_retirement` 是独立的双引擎 forward migration，不改写 `backup_focus_retirement` 或更早迁移。它只删除 `service_uptime_samples` 和 `service_monitors`（含请求头配置），不删除共享 `AnomalyEvent`、`SLODefinition`、备份资产、任务或恢复证据。

它在同一事务中先物化自己的告警 ID 集合：仅精确匹配 `^XR-SERVICE-DOWN-[0-9]+$`，包括监控项已删除的孤立告警，不要求节点 ID 为零。空尾、非数字尾和近似前缀不属于集合。封存后再删除两个专属表；不解密退休请求头，坏的历史密文不阻止删除，也不改变其它功能的加密初始化。

升级到这一边界前必须停机并排空旧 Core/worker，保全数据库、加密密钥及独立备份树，禁止新库与旧 prober 混跑。这一迁移有自己的不可逆版本下限，即使空库也禁止原地 down；先前迁移的保护器继续保留。回退只能恢复本次升级前的整库备份，并配套匹配的旧二进制、配置与密钥，不能重建空表伪装恢复。

### 共享 Derived 输出的升级与回退

跨越 `000098_processing_shared_derived_blobs` 前，暂停新的处理准入，停止并排空旧 Core、Worker 及发布、撤销、清理和对账 owner；保全一致的数据库、Derived 存储、配置和匹配密钥，并按[部署升级 runbook](../deployment.md#跨数据合同升级)完成隔离恢复核验。迁移完成后只启动理解共享输出合同的配套 Core／Worker；禁止新旧写入者混跑，不能让旧清理或撤销逻辑处理共享 blob。

SQLite 升级前会检查受影响处理表的额外触发器、索引和外部外键；预检失败时停止并处理 schema 差异，不要跳过保护或删除业务数据。启动会校验共享关系、索引和降级保护，发现漂移须修复后再启动。

回退到 schema 98 以下前须再次停止并排空所有写入者并独占预检：若任何 upload 的 `staging_id` 或 ArtifactSet 的 `manifest_digest` 重复，降级被拒绝；SQLite 的额外 schema 对象也会阻止降级。仅在无上述重复、结构合规且满足其他迁移保护时，才能回退至 97 并使用与该 schema 匹配的旧二进制。不要删除 upload、产物或来源证据、手改迁移版本来强行回退；无法安全降级时，恢复升级前的一致备份及其匹配的二进制、配置和密钥。

### 持久后台配额的升级与回退

跨越 `000099_processing_backfill_quota` 前同样暂停新准入、停止并排空全部旧 Core／Worker 与处理、发布、清理和对账 owner，保全一致数据库、Derived 密文、配置、备份副本及匹配密钥，再配套切换新版；禁止与不理解持久收费和并发准入的旧运行代码混跑。旧作业仅由精确恢复点／Repository／Catalog 关联回填 Provider 和预计输入字节，descriptor、fingerprint、状态、attempt、artifact 和 reference 不改写；缺失／歧义关联、负大小、未知 Provider 或无版本部分结构会在写 dirty 前拒绝，须核对实际数据后处理，不能删除历史凑通过。

新小时额度从配套新版实际创建的新后台 job 开始计数，不追补升级前作业或既有交互作业的历史费用；同 job 重试不重复收费、取消不退费。预计输入字节来自 Catalog 逻辑大小，包含合法零字节来源，不能等同实际网络读取流量。窗口按 UTC 整点推进，时间回拨不重置未来账本；修改设置保留当窗已用量。Worker 槽位与后台 Provider／capability 授权占用各自保留，不把失权进程计数释放解释为外部进程瞬时停止。

任何保留的 `backfill_charged` 作业（包括零字节）或账本正计数都阻止降级到 schema99 以下，保持99 clean与数据不变；仅未使用且结构合规时可回退本迁移至98，随后还须独立满足共享输出等更早迁移保护。SQLite 额外索引、触发器、视图或外部依赖也会在写 dirty 前阻止回退并保持99 clean，包括附着在其他表上但触发器正文引用 jobs 中待删除列或 ledger 的触发器。缺账本／种子或结构／保护器漂移必须失败关闭，不能自动补零；不得删除收费历史、账本、upload／artifact／reference 或手改版本绕过。回退旧运行代码会恢复后台额度与共享生命周期缺陷；无法安全原地回退时恢复升级前一致备份及匹配的二进制、配置和密钥。

### 共用的告警投递围栏与恢复验收

两次迁移各自只对上述来源集合应用 `unknown`/`feature_retired` 围栏，不把两个集合混作前一次迁移的输入。完整的 Alert/升级历史/已发送证据保留、`resolved`/`retryable=false` 处理和未发送 delivery 围栏由[告警与健康合同](../spec/domains/alerting-health.md#退役来源告警封存与投递围栏)统一规定。

备份恢复验收须按实际跨越的迁移边界逐项确认：对应退役 Alert 与升级历史仍在，sent evidence 未改写，未发送投递没有 lease/`next_retry_at` 且自动和手动 claim 都被拒绝；不属于该迁移集合的来源仍按原合同发送。任务、恢复、到期和快照差异来源不因这两次迁移退役。

### 灾难恢复与回退

上述两次退役迁移的 down 都不提供回退，各自的 `schema_migrations` metadata guard 也不允许通过迁移驱动的旧版本写入绕过保护。必须保留目标升级边界之前一致的数据库备份、匹配的旧版 Core/worker 二进制、完整旧配置、`DATA_ENCRYPTION_KEY` 及适用的历史解密密钥；灾难恢复时停止并排空新版所有 writer，恢复整个升级前数据库，再只启动匹配旧版和原密钥。不要用新库手工补回已删除表/列，不要直接改迁移版本，也不要把 Provider 资产清理当作数据库回退。

SQLite 恢复只能在全栈及独立 worker 停止后离线进行；PostgreSQL 恢复必须由 DBA/运维手动 stop/drain 全部应用连接和 writer 后进行。两引擎都需要先在隔离、可销毁环境使用旧版匹配二进制对恢复副本做实际恢复核对；仅做完整性检查或列出 dump 内容不算通过。完整步骤、失败后的 STOP 边界和恢复后的前向升级见[部署指南](../deployment.md#回滚与灾难恢复)。

## 系统数据库备份下载

管理员在“设置 → 维护”的自备份区域分别查看 Web 手动快照和 cron 产物。
Web 创建仅支持 SQLite；PostgreSQL 下 Web 不支持不影响 cron PostgreSQL 列表。
cron 文件来自已配置的 `CRON_DB_BACKUP_DIR`，作业记录与文件列表是独立证据，
不会从“最近成功”虚构下载文件。列表时间是文件修改时间，下载可用仅表示可以尝试，
不代表内容已校验或文件已保留。非受管、缺少校验对、不安全或超限的行不能下载。
来源、命名及扫描上限详见[部署运行时合同](../spec/backend/deployment-runtime.md#数据库文件来源与下载列表)。

下载前确认来源、引擎、文件名与大小，填写原因，再完成专用 fresh TOTP 验证和
整库临时授权；未启用 TOTP 时先到账户安全设置，返回后必须重新明确确认。
创建快照和查看列表不新增 TOTP 要求。备份可能包含全部身份、凭据密文及业务信息，
请保存到受控位置；加密密钥、外部配置、known_hosts 及远端备份数据需要另外保全，
tar 不携带这些外部资产。

安全上下文中同时支持 `showDirectoryPicker` 和 Web Locks 的浏览器先选择**目录**，
再按确认框显示的 `<source>-<原文件名>.tar` 创建新文件并流式写入。任何同名文件
（包括空文件）或目录均拒绝，不打开 writer、不请求 proof/grant/download；不提供覆盖、
自定义文件名或自动编号。选择、权限或原生准备失败均不改走兼容分支。

目录准入至 close/abort 和在途原生操作全部结束期间，应用持有固定同源排他锁；
另一个采用本协议的同源标签页即使选择不同目录也可能提示忙，不排队或自动续传。
等待前一次结束后须显式重试。该锁只约束当前文档存活期间、同一 origin/profile 中
合作的应用下载，不能约束其他 origin、profile、旧版/不合作标签页或操作系统程序。
浏览器没有 exclusive-create 原语；请选择本次仅由你使用、没有其他程序修改目标项的
可信目录，不能将此机制视为抵御外部目录竞争或进程崩溃的保证。

缺少上述任一能力时，在调用选择器前采用 tar 总大小最多 64 MiB 的兼容下载。
列表大小、响应长度和实际接收字节均受限；构造 Blob 可能另有复制，不保证峰值内存
只有 64 MiB。超限请改用支持原生目录保存的浏览器或从可信宿主机取得文件。
后端数据上限 4 GiB，单 Core 最多两个活动下载、总预算十分钟、准备最多 120 秒；
不排队、续传或自动重试。

等待响应头时是准备校验，不显示虚构传输进度；收到数据后按实际字节展示。
接收完声明字节后仍须校验 EOF，界面“正在校验并保存”不表示已落盘。
关闭、取消、离开页面或认证代次/过渡失效会中止旧读取、owned proof、请求及 sink，
并清空旧列表、观察结果和草稿；新会话只重新加载只读数据，不恢复旧下载或授权。

完整精确长度、成功 EOF 和最后身份检查通过后才调用原生 close。新目标创建后、
close 前取消或失败会保留条目，无外部干扰时已提交内容为空；取消早于创建则不要求
留下文件。应用绝不删除、覆盖或截断残留，因此再次选择同一目录及名字仍会拒绝。
请另选目录，或确认没有仍在进行的写入后自行核实残留。
close 已调用、close 失败或文档丢失后不承诺文件仍为空，也不保证撤销或崩溃回滚，
须检查目的目录。原生成功只在 close 完成后显示；兼容路线“已交给浏览器下载”
仅表示已发起，不代表已落盘。出错后不要把残缺文件当作备份。

保存的 `<source>-<原文件名>.tar` 只有数据库 basename 与同名 `.sha256` 两个成员。
在独占、私有目录中先列出并确认内容，再解包、校验，例如：

```bash
umask 077
mkdir downloaded-backup
tar -tf web-xirang-YYYYMMDD-HHMMSS.db.tar
tar --no-same-owner -xf web-xirang-YYYYMMDD-HHMMSS.db.tar -C downloaded-backup
cd downloaded-backup
sha256sum -c xirang-YYYYMMDD-HHMMSS.db.sha256
```

将示例替换为实际文件名；cron SQLite 使用 `xirang-sqlite-*.db`，PostgreSQL 使用
`xirang-postgres-*.dump`。SHA256 只证明字节与选定记录一致，不证明备份真实性、
数据库业务语义或完整灾备，也不能抵御同时篡改数据及 sidecar 的可信宿主机主体。

恢复仍走 `scripts/restore-db.sh` 的离线运维流程，不提供在线恢复按钮。先在隔离、
可销毁环境恢复到**新目标**，不要覆盖下载来源库：SQLite 需停止该环境的全部
Core/worker，显式设置 `XIRANG_RESTORE_OFFLINE=1` 和独立 `SQLITE_PATH`；
PostgreSQL 由运维排空目标应用连接，以独立目标 `DB_DSN` 恢复 custom dump。
再核对完整性、已知业务标记、用户/任务数量及匹配密钥下的秘密解密。
只有取得匹配数据库、配置与适用密钥并实际完成恢复核验，才有相应恢复证据；
下载成功、校验成功和公开发布都不能替代这一验收。

## 备份引擎

Xirang 支持三类备份执行器：

| 执行器 | 适用场景 | 说明 |
|---|---|---|
| Rsync | 文件/目录同步 | 适合传统目录级备份和快速增量同步。 |
| Restic | 快照备份 | 通过备份资产 Catalog 浏览恢复点、Search 搜索文件，支持 GFS 保留、完整性检查和快照异常检测；旧快照读取与比较入口已退役。 |
| Rclone | 对接对象存储/远端存储 | 适合把备份同步到云存储或其他 rclone 支持的后端。 |

备份策略可配置 cron 调度、源/目标路径、排除规则、带宽限制、前后置 hook、重试策略和保留策略。创建时显式设置 `enabled=false`、`verify_enabled=false` 或 `max_retries=0` 会保留原值；零次重试不会自动重跑失败任务，未提交字段仍使用默认值。

在「任务」页点击一条普通备份的「触发」，已登录且有权操作该任务的用户可以直接启动备份，无需输入验证器验证码。带前后置脚本、应用感知 hook 或后继任务的备份会提示二次验证。批量触发、节点紧急备份和任务失败后的「重试」仍需各自的验证。

### 从一条任务备份多个来源

管理员在 **任务 → 新建任务 → 多来源备份** 中选定节点，然后添加文件或目录、SQLite 在线快照及 PostgreSQL 逻辑导出。为每项来源确认在恢复点中的相对位置，执行预检，保存并完成仓库设置。可以稍后从该任务的 **设置来源** 继续。启用后可以手动触发，也可以填写 Cron。多来源任务使用独占的受管 Rsync 完整副本。仓库设置完成后，仍可修改来源清单，节点和存储目标固定。

对于使用 SQLite 的服务，可以将 Compose、应用数据目录和 SQLite 文件组合起来。应用仍可运行。覆盖同一数据库的文件项将排除活跃数据库及边车文件，在线快照提供恢复所需的数据库副本。数据库快照与普通文件各自记录采集时间。

远端数据库采集需要节点上的 Python 3 与 SQLite 模块。PostgreSQL 还需要能访问选定库的 `pg_dump`、`pg_restore` 和 `psql`，或节点可访问装有这些工具的 PostgreSQL 容器。配置了 `RSYNC_ALLOWED_SOURCE_PREFIXES` 的安装继续约束文件来源。该配置下，数据库来源会在预检和执行时被拒绝。

对于来自其他安装的配置，管理员在导入预览前为每个 PostgreSQL 引用选择本机凭据。导入后的多来源任务保持暂停，先预检并设置本机仓库，再启用。

从执行历史或备份文件页打开已就绪的恢复点。在 **备份来源** 中选择一项可浏览其文件，展开 **已选备份来源** 可查看输出路径、采集时间和采集清单校验结果。选择 **全部文件** 可回到恢复点根目录并查看完整的 `.xirang-sources.json`。搜索使用搜索框旁的范围设置，清除搜索后返回原目录。任务归档后，仍可从备份文件页打开有权访问的保留点。选中目录进行恢复时会纳入该目录的完整子树，包括空目录及满足条件的相对符号链接。链接链上的每一项都须属于同一来源输出并被选中，最终须指向普通文件或目录。

多来源恢复使用 **隔离** 模式。向导按名称列出节点和已登记的恢复位置；可见不代表目标在线或可写。对于文件和 SQLite 来源，预检仍要求恢复根使用独立的文件系统并与采集路径分离。恢复 PostgreSQL 后，可以把归档导入隔离数据库验收。恢复 SQLite 后，可以在配套应用环境检查数据库。常规文件需要当前安全扫描结果，首次创建恢复计划会请求缺失的扫描，扫描完成后可重新创建计划。

要把受 Rsync 路径白名单约束的文件恢复到隔离目标，采集时须使用支持命名空间证明的 helper。SSH 来源还需要严格的主机密钥校验。旧 helper，以及同时配置来源白名单和要求远端 `sudo` 的节点，仍可生成可浏览的点。只有采集时成功记录证明的点才可向隔离目标恢复。

### 任务编辑与仓库格式

任务编辑是部分更新：未提交字段保持原值；显式清空 Cron 改为手动任务，即使关联了策略也不会重新填入策略 Cron。并发修改时界面重新读取当前配置，保留已编辑的草稿并刷新未修改的字段；调度与上游依赖同时有冲突时须检查提示后再保存，不会自动覆盖。保存或重载期间不能继续编辑。如果提示配置已保存但调度同步暂不可用，请核对重新加载的配置，周期调和会恢复调度，不要把它当作未保存而盲目重复提交。无效 Cron 在写入前拒绝；历史坏 Cron 只隔离对应任务并记录诊断，不阻断其他任务启动。

通过控制台新建 Rsync 或 Restic 任务时，服务端按关联的节点和策略分配备份目标。编辑窗口的「备份目标路径」显示该任务已保存的值，缺少目标时会明确提示。

策略生成任务会持久化调度继承状态。显式提交任务 Cron（包括留空改为手动）建立任务级覆盖；随后修改策略名称、Cron 或停用/恢复策略不会抹掉该覆盖。策略停用仍停止所有关联策略任务并清空活动游标；恢复时手动任务仍手动，自定义 Cron 按自己的表达式恢复，继承任务采用策略当前 Cron。迁移 `000088_task_cron_override` 将历史策略任务中与当时策略有效调度不同的 Cron 标记为覆盖；相同值无法证明曾经覆盖，保留继承关系。导入导出保留该状态。

任务响应只公开白名单 `executor_settings` 与 `executor_secrets_configured`，不返回原始 `executor_config` 或仓库密码。Restic 排除规则传 `[]` 可清空；仓库密码留空保留原值，非空替换时保留原始字节（含首尾空白）。Rclone 带宽限制与并发数在仅改名等编辑中保持不变。

Restic `repository_version` 仅选择新仓库的格式（默认、1、2），**不代表 Append-Only、不可变备份或删除保护**。删除保护状态为未验证，必须在存储后端独立配置和验证权限、保留锁等机制。升级前停止所有旧 Core/执行器并备份数据库及加密密钥；启动时将历史 `append_only=true` 转为格式 2，`false` 转为默认，保留密码、排除规则和其他字段，不改变仓库数据。转换在加密边界内幂等执行；非法或冲突配置隔离并记录任务诊断。旧字段只在显式配置导入边界转换，不再作为运行时配置接受。

## 策略目标隔离与历史数据

策略新建的 Rsync 任务使用 `<backup-root>/.xirang/policies/<policy-id>/nodes/<node-id>`，以持久 ID 隔离写入目标。已有目标不会因同步或修改节点标签而变更；修改路径也不能证明历史数据已经迁移。冲突的规范路径、符号链接别名及祖先/后代目录占用会被拒绝。

策略编辑器说明目标分配和保留规则。成功保存普通策略时，新生成任务获得目标，已有策略任务重新关联时沿用原目标。保存模板时不生成任务。查看已保存的 Rsync 目标时，在「任务」页打开对应任务的编辑窗口，查看「备份目标路径」。

升级前暂停受影响任务，盘点 `rsync_target` 与物理别名，保存数据库、加密密钥、运行证据和剩余备份树的独立副本。多个策略曾共享目录时，历史清单未必描述当前数据。不得删除失败或 dirty 证据、清空共享目录或覆盖唯一可保全副本来恢复准入。

节点迁移前须禁用受影响任务、取消调度并排空活动运行。本地数据迁移将独立占用的源复制到新的隔离目标，验证副本并复核占用与配置后才切换数据库；共享源或已有目标不会自动合并。原始源保持不变，直接改数据库目标不等于迁移。先单独保全并评估共享历史数据，再选择新基线或受控迁移。

配置导入补偿也遵守目标占用边界。并发修改或旧目标出现新占用者时，补偿拒绝覆盖较新状态。遇到此类冲突，应暂停导入涉及的任务，检查失败导入与当前配置后再决定重试，不要强行把旧定位器写回数据库。

策略创建、模板克隆和配置导入保留显式提交值与加密保护；内置策略模板、模板克隆及未显式传 `enabled` 的模板创建保持禁用，关闭的校验不会自动开启。未提交字段使用接口默认值。

普通策略有任务引用时，不能转为模板，归档任务也计入。新建任务或更换策略时请选择普通策略。旧任务已关联模板时，可编辑任务的其他字段，也可把关联模板转为普通策略。配置导入的预览和提交使用同样的检查。

## 策略并发

`max_concurrent` 限制同一策略跨节点、跨 Core 的普通待执行/执行中预约，全局并发限制仍独立生效。策略繁忙时，手动请求返回繁忙，不转为延后任务；到期 Cron 先持久化意图，再等待策略与全局配额，不静默丢弃，也不预占配额。恢复与演练使用独立安全准入。历史非正限制按 1 保守处理，API 拒绝负值。运行终态释放普通容量，禁用策略取消待处理普通预约和未投递意图。详见[任务执行与恢复合同](../spec/domains/task-execution-recovery.md)。

## 旧版 Rclone 可变目标恢复

旧版 Rclone 没有不可变快照或 Rsync 捕获清单，当前代次完成不能证明历史对象版本。恢复只能使用最新合格代次；较新失败、dirty 或无法追踪的历史尝试会阻止借用旧成功。可证明未开始的尝试保留上一代次，已知结束的失败后可由新的一次完整成功建立当前恢复来源。

准备阶段取消或失败、以及可证明远端进程尚未启动的连接/查找/启动失败，不会使前代证据失效。远端结果无法确认时保持 `unknown`；Core 退出、租约过期或本地 SSH 关闭不能证明远端写入结束。未决证据会持续阻止普通执行，配置编辑和历史清理不能绕过。受管 Rclone 恢复点使用独立版本化合同。

### 显式人工协调

已认证且具备任务写权限的管理员可调用 `POST /api/v1/tasks/{id}/reconcile-legacy-rclone`。此接口记录人工确认，不会检查或停止远端进程。

1. 暂停任务，确认未决 TaskRun、原始节点和 Remote，以及运行后的配置变化。核实原写入进程和外部写入者均已停止，保留独立副本；仅有 SSH 关闭或租约过期不足以确认。
2. 提交 `{"task_run_id":123,"remote_stopped":true,"reason":"已核实原远端写入者停止，并保留独立副本"}`，替换为真实 TaskRun ID，原因非空且不超过 1024 字符，不含凭据或命令输出。
3. 系统拒绝仍存活或没有明确到期边界的执行者、其他活动运行、仍启用的任务，以及不合格的 `writing`/`unknown` 普通运行。遗弃的活动写入还须具备明确过期租约，旧执行者会被隔离，活动运行结算为失败。
4. 成功仅将所选未决代次改为 `dirty` 并保留诊断、证据和操作审计；审计写入失败会回滚。它不会认定备份可信、选择旧成功、恢复任务或重试。
5. 逐条解除所有未决占用后，再显式恢复任务并执行新备份。新完整成功建立当前代次前，恢复仍被阻止；不能删证据或在同一 Remote 上新建任务绕过。

### 共享 Legacy Rclone 资源与历史锁定

Legacy Rclone 的未决写入按持久化的不可变资源身份划定冲突域，而不是按 TaskID 或当前可编辑的任务配置划定。共享同一 Remote、命名空间和节点证据的任务会一起保持写入锁定；独立资源仍可运行。历史运行如果缺少完整、可验证的资源键，仍按不可推断的节点/资源历史保持 hold，不能从后来编辑的目标路径、节点标签或普通任务字段补猜，也不能用另一个任务绕过。只有确认原写入者及外部 writer 已停止、保留独立副本并完成逐条管理员 reconciliation 后，才可清理该 hold。

## 备份完成事实与健康投影

普通 `command` 或维护任务成功只表示运维命令成功，不是备份完成，不会刷新节点 freshness、健康趋势、置信度或 RPO 报告。可信 freshness 只能来自带不可变执行器快照的 legacy transfer completion，或来自已提交、具备严格 Task/TaskRun/节点血缘与 Provider 证据的 managed RecoveryPoint；pending、warning、失败、恢复和演练运行都不能建立该事实。`imported_baseline` 以及迁移中无法证明的历史只保留为 `unverified` 标记，保留证据引用供调和，但排除在 authoritative freshness、健康统计和恢复点报告之外。

涉及完成事实的升级前必须停止旧写入者，排空备份、发布、调和及相关工作器，并备份数据库与加密密钥。历史无法证明的时间戳保持未验证，不能猜测或丢弃。已经使用的证据会阻止不安全降级，不得删除事实或回退旧进程绕过保护。升级操作见[部署指南](../deployment.md#跨数据合同升级)，健康与回归口径见[告警与健康合同](../spec/domains/alerting-health.md)。

## 旧版 Rsync 恢复准入

旧版可变同步树不是历史快照。恢复需要当前配置对应的成功备份，以及该次捕获的目录布局、实际选择集合和已验证代次；目录本身、目录内容和单文件分别解释，不能统一给目标补斜杠。排除规则由 Rsync 自身的选择语义决定，不通过放宽校验阈值忽略差异。

恢复在 Core 私有临时目录中隔离复制所选来源，并按持久捕获清单验证暂存文件内容、类型及链接目标；验证完成前不会创建或修改节点目标。传输只读取已验证的暂存副本，不会重新使用可变备份路径。恢复采用内容比较，因此大小和修改时间相同但内容损坏的目标也会修复；不会因此增加删除目标文件的行为。恢复后仍核对 Core 与节点目标证据。暂存需要额外本地空间和读取时间；空间不足、源缺失或校验失败会在目标写入前失败。

新捕获清单使用 v2 字节安全编码（路径、逻辑根和链接目标使用 Base64），分别获取链接名称与目标，并将哈希结果与路径分离；中文、非 UTF-8 字节、换行（含链接目标末尾换行）、反斜杠、字面转义串及链接箭头均保留原始身份。数据库中的逻辑根旁字段也使用版本匹配的编码。已有 v1 清单与原始逻辑根继续按 v1 规则读取，不重写或凭空补证据；旧版本不能读取新 v2 清单，升级前必须排空旧执行进程。

执行历史保留期不是恢复证据有效期：清理保留各任务/节点当前非空代次，包括 dirty/不确定事实，以及被恢复记录或活动演练引用的来源。新运行仍活动时不会淘汰上一代证据，避免尚未真正启动的尝试清除临时 dirty 后丢失最后可信来源。预约与清理在事务中串行核对引用；旧成功不能因较新的最终 dirty 记录被清理而重新获得恢复资格。被替代且无引用的历史仍按保留期清理，物理备份保留策略不变。

升级前的记录不会被自动回填为可信捕获。缺少证据、配置变化或后续写入失败/中断时，旧的成功运行不能为当前树背书，恢复请求会要求新的有效备份。**先隔离保存唯一剩余备份，再决定如何重新备份；不要为了恢复准入覆盖最后一份可用数据。** 本门禁不删除现有文件，也不替代受管 RecoveryPoint 的独立恢复流程。

兼容 Rsync 的恢复取证会读取所选源数据与 Core 目标的校验数据，它独立于策略中的可选备份抽样校验；关闭 `verify_enabled` 不会让缺少证据的代次获得恢复授权。清单超限或取证不可用不会单独阻断普通备份传输：传输完成但无法建立可信代次时，任务会报告警告，且该代次不可用于自动恢复。只读取证期间取消、尚未进入写入尝试的运行不会使先前代次变脏。

## Restic 精确血缘与安全回退

`backup_assets.enabled` 默认是 `false`，CodeDefault 也不会在升级时改成 `true`。该键是**请求值**，不是有效开启。请求启用必须先通过就绪门禁：双引擎迁移、所需密钥域、已校验的导出根，以及一次完成的库存盘点。全新安装（没有文件备份任务、Repository 或 managed-history latch）在就绪后即可启用；已有安装还须管理员确认当前库存摘要，不会静默转换 Provider 数据。只把 `BACKUP_ASSETS_ENABLED=true` 写进环境、但现有安装尚未 ack 时，Core 会启动，admission / Catalog / Search / Content 仍保持关闭。在从未产生过 managed 恢复点的安装上，关闭该开关保持既有 Restic 兼容行为。启用或关闭开关、以及通过设置导入/删除覆盖值时，服务会先停止新的 Restic admission，并排空已经开始的 backup、list、files、search、diff、snapshot restore、anomaly、retention、publication 与 reconciliation 命令；数据库设置只会在该排空完成后写入。设置界面启用未就绪的现有安装会返回 409。

启用后，一次 Restic backup 只有在 exit-zero summary、完整原生 snapshot ID、精确 Task/TaskRun 标记、Manifest 和最低验证全部一致时，才会异步发布为可信恢复点。传输成功与发布成功是独立事实：Manifest 或血缘失败不会改写已经发生的 TaskRun 传输结果。

一旦安装产生 native managed 恢复点或保留 tombstone，持久的 managed-history latch 会生效。此后即使关闭 feature，也进入 rollback-safe 模式：继续执行精确 Task lineage guard，禁止无 tag 的 legacy backup fallback、`restore latest`、仓库级最新快照异常比较和无 tag 的 Restic retention。该保护不会执行 `forget`、`prune`、`delete`，也不会删除原生 snapshot。

已经使用受管发布的安装必须保留相应 schema 与理解[仓库发布合同](../spec/domains/backup-repository.md)的二进制，关闭功能也不例外。回退旧版本或降级 schema 前必须独占预检；活动发布租约、受管历史或 tombstone 都会阻止不安全回退。

## Rsync 版本化恢复点

Rsync 任务默认继续使用传统的可变目标。只有管理员可以从任务操作区为一个现有 Rsync 任务启动版本化迁移；系统不会把旧目录、历史 TaskRun 或目录时间戳自动认定为恢复点。

### 先浏览已有备份

传统 Rsync 任务成功后，管理员在任务列表打开 **更多 → 查看备份文件**；首次接入时在对话框选择 **开始扫描**。系统连接存储并为当前备份建立文件索引，就绪后可打开文件，也可在 **备份 → 文件** 选择对应节点和备份。已有可浏览文件时，「查看备份文件」直接打开文件，**更多 → 刷新备份存储关联…** 可重新连接并等待索引就绪。运行中的任务须等待运行结束；暂停或停用本身不阻止预览。下一次传统备份可以更新同一个可变副本。

源节点可通过 SSH 连接。备份目标须是 Xirang 服务可读取的本地绝对路径。容器部署时，请确认目标路径已挂载到服务容器。在 **备份 → 概览 → 备份资产设置** 中，「任务尚未接入备份资产」反映上一次清单的结果。已有安装重新运行清单后，若结果发生变化，须再次确认清单才能继续使用备份资产。私有网络 HTTP 开关也在这里，用于文件预览和下载等内容传输。

### 保留后续版本

Rsync 版本化目前要求源和目标均在 Xirang 服务的本地文件系统。远程来源的任务若已将备份写入本地目标，可使用上述文件预览流程查看当前副本。对于本地源任务，先接入文件预览，再暂停任务并等当前运行结束后预检。

版本化发布会为每次可证明成功的运行创建新的受管目录树。管理员先选择一种模式并运行本地预检：

- **版本化硬链接树**在同一受管仓库内复用上一个已提交点的未变更文件。预检会验证挂载、硬链接、原子提交、容量、inode 和路径安全。若明确提示硬链接检查失败，可改选完整副本，再重新预检。
- **版本化完整副本树**：每个点都使用独立文件树，不与前一个点共享 inode。

硬链接树会先传输保持源文件硬链接分组的完整暂存树，再按内容、元数据和 inode 分组兼容性复用上一点的文件；不会使用 `--link-dest` 把上一点的链接关系带入新点。源文件之间新建或断开的硬链接关系必须保留，不兼容的分组保持独立文件。该流程需要容纳完整暂存树的临时空间和传输量，最终提交点仍复用兼容的未变更文件，且不修改上一点。

预检成功后，管理员必须明确选择以下其中一种迁移路径：

- **创建新的完整基线**：立即从旧目标创建一个新的、完整的受管副本并发布为第一个恢复点。它不会原地标记、移动或硬链接旧目录；旧目标仍只作为回退定位器保留。
- **从下一次成功运行开始**：保持旧目标不变，也不追认任何旧历史。下一次成功运行才会创建第一个受管恢复点；若长期模式为硬链接，首个点仍是完整副本种子。

激活后任务保持暂停。选择「从下一次成功运行开始」时，请在任务列表恢复并运行任务，首个受管恢复点发布且完成索引后可在 **备份 → 文件** 浏览。选择完整基线时，等待该基线发布和索引完成。

### 安全与回退边界

- Xirang 管理的目录树不等于存储 WORM。拥有底层目录写权限的外部主体仍可能修改文件；保护边界是受控命名空间、权限和 admission，而不是物理不可变介质。
- Rsync 也不是源端的时间点快照。需要应用一致性时，应在源端静默应用或使用底层卷快照。
- 版本化点使用统一 Catalog、内容交付和受控恢复路径；保留与清除遵守[生命周期合同](../spec/domains/backup-lifecycle.md)，需要精确点身份、能力和安全证据。回退、对账或迁移不会自行删除已提交点。
- “准备回退”会停止新的受管准入、排空相关工作，并恢复保留的 legacy locator 后让任务保持暂停；它不会删除已提交恢复点，也不会自动恢复旧的可变执行路径。
- 一旦存在受管 Rsync 历史，managed-history latch 会阻止不安全的 mutable fallback，即使备份资产功能后来被关闭。执行 schema down 前也会因受管 history、versioned link 或活动 lease 而失败关闭；保留 `000064_backup_asset_rsync_publication_contract`。

## Rclone 版本化恢复点

Rclone 任务默认仍是 `legacy_mutable`：任务把数据同步到一个可变 Remote 目标，不会把旧 TaskRun、对象时间或 Remote 当前内容追认为历史恢复点。`backup_assets.enabled` 仍默认是 `false`；只有管理员在就绪门禁通过后显式开启该功能，才能从现有 Rclone 任务的操作区配置、预检并激活版本化发布。传输完成、Provider 端提交完成和数据库恢复点发布是三个独立事实，只有三者的精确证据收敛后，恢复点才会进入可用状态。

管理员必须为受管任务选择以下一种模式：

| 模式 | 适用范围 | 可信边界与成本 |
|---|---|---|
| Portable 独立前缀（`versioned_prefix`） | 默认推荐；通过经过校验的 Rclone v1.74.4 bound config 访问 Remote | 每次运行写入新的受管前缀，生成规范化清单，并最后写入 commit marker。Remote 只提供弱哈希或没有哈希时，Xirang 会逐字节读取并校验源、目标数据；这会增加节点出口流量、Remote API 请求、读取费用和运行时间，超过配置的字节或时限上限时失败关闭。 |
| AWS 原生对象版本（`native_object_versions`） | 仅 AWS 官方区域端点上的通用型 S3 bucket | 用 S3 `VersionId`、delete marker、完整 mutation ledger 和精确版本读取证明一个恢复点。当前实现范围不覆盖 directory bucket、access point/Outposts、自定义端点、任意 S3-compatible 存储、Azure Blob 或 Google Cloud Storage 的原生版本能力；这些目标应使用 Portable 或保持 legacy。 |

Portable 仍是默认推荐，也是本版本唯一进入支持矩阵的 Rclone 模式。AWS Native live suite 仍为 `not_executed`，因此 **AWS Native 不在本版本支持矩阵内**，不得按已认证能力对外承诺。当前版本保留官方 AWS 的 opt-in live conformance suite；在 live suite 跑通并写入验收记录之前，不要把 Native AWS 写成已支持。若运维人员仍打开 Native 绑定，每个实际目标必须通过自身 bucket、Role、versioning、lifecycle、加密和 KMS 状态的完整运行时预检，缺少或漂移任一证据都会失败关闭。

### 管理员配置与预检

1. 先暂停现有 Rclone 任务，并确认仍保留正确的 legacy locator。受管 namespace 必须与旧目标物理隔离；系统不会原地接管或重命名旧数据。
2. 在任务的“Rclone 版本化”对话框选择 Portable（默认）或 AWS Native，创建一次性 setup，并提交 write-only 绑定信息。
3. Portable 必须重新提交完整的 Rclone 配置和目标 Remote。受管命令始终使用加密保存的同一份 bound config bytes/revision；节点上的默认 Rclone 配置（`node_default`）只服务 legacy 任务，不会被导入、推断或自动升级为受管凭据。动态凭据来源、未知选项、未认证 backend/wrapper 或不闭合的 Remote 依赖会被拒绝。
4. AWS Native 必须使用同账户的专用 IAM Role，并配置由信任策略强制校验的 external ID。Xirang 只通过 STS `AssumeRole` 获得覆盖单次操作时限的临时会话，不接受把节点静态身份当作受管绑定。external ID 只在短期 setup 响应中显示一次，不会由普通任务查询接口回显。
5. 运行预检并查看 Remote 一致性、哈希强度、预计 API/存储/全字节校验成本、凭据有效期、外部 writer 风险、生命周期和加密状态。AWS Native 要求 versioning、lifecycle、身份和能力的两次稳定观察至少相隔 15 分钟，并通过精确版本 canary；在 settling 完成前不能激活。

预检是有时效和 revision 绑定的安全证据。任务、绑定、凭据、Remote 能力、生命周期或加密配置发生变化后，旧预检失效，必须重新运行；系统不会在执行中静默降级到 Portable 或可变同步。

### AWS 加密与生命周期

AWS Native 只接受两种闭合加密档位：

- **SSE-S3**：写入显式使用 S3 托管密钥加密，并核对每个精确对象版本的实际加密身份。
- **同账户 customer-managed SSE-KMS**：绑定一个 active write key，并可保留有限数量的 decrypt-only read keys。轮换时先把旧 active key 加入保留读取 key ring，再切换新 active key；只要任何已提交版本仍引用旧 key，就必须保持该 key 可用、可解密，不得禁用或安排删除。系统校验 key 的账户、区域、状态、用途、来源和权限，但普通 DTO、日志与审计不会暴露 key ARN。

Xirang 不会创建、修改或删除 KMS key，也不会自动修改 bucket lifecycle。任何与受管前缀重叠的 current/noncurrent expiration、expired delete-marker cleanup、未知动作或未认证的离线存储转换都会使预检/admission 失败关闭；运行期间检测到 versioning、lifecycle、身份、权限、KMS key 或加密档位漂移时同样阻止新发布。运维人员必须在 AWS 侧先修正策略，再重新预检。

### Baseline 与回退边界

预检成功后仍需明确选择迁移方式：

- **从下一次成功运行开始（`first_new_point`，默认）**：旧目标保持不变，下一次受管运行才创建第一个恢复点。在激活完成后、任何受管运行或 publication reservation 开始前，仍保留一次 clean rollback 窗口。
- **导入当前基线（`imported_baseline`）**：把稳定的 legacy current head 物理复制到新的受管 namespace，并用与正常恢复点相同的清单、fence、完整校验和发布合同建立第一个点。它不会根据 mtime、旧 TaskRun 或已有对象版本伪造历史。激活会立即建立 durable reservation，因此激活成功后不再存在 clean rollback 窗口。

Clean rollback 只适用于 `first_new_point` 激活后且从未出现任何受管 reservation、恢复点、history latch 或活动 lease 的短暂窗口；它会恢复原 legacy 配置，不删除 Remote 数据。窗口关闭后只能使用“准备回退”：系统停止新的受管准入、排空并调和未决工作、重新连接隔离保存的 legacy locator，同时让任务保持暂停。该操作保留所有 committed point、失败尝试、orphan、清单、审计证据和 managed-history latch，也不会自动启用旧的 mutable runtime。

### 未知发布结果与升级保护

受管 Rclone 发布失败时，只有明确未尝试发布变更，或 commit 前全部变更 writer 已停止，
才可终止并按原策略重新运行。真实非零退出与语义校验失败分开记录。允许的重试使用新的
TaskRun、恢复点、attempt 和独占前缀；未知 transport/SDK 结果或 commit 回读未确认会保留
preparing/verifying 并抑制自动重试。认证 commit、租约到期、本地 SSH 关闭、TERM 成功和
后来成功点均不能代替全部 writer 停止证据。

到达原 publication deadline 后，缺少正面停止证据的点继续保留原状态及 locator，标记
outcome_unknown/publication_deadline_exceeded，不续期、不重新执行 provider、不激活清单。
这些点继续阻止竞争写入、准备回退和不满足非终态保护的删除，并可能通过全局 readiness
阻止 server 重启。当前没有为此增加自动恢复或人工解锁入口；不要删除点、lease 或事实字段，
也不要把 Legacy Rclone 的人工协调入口用于受管发布。

升级前暂停任务，停止并排空旧 Core、scheduler、executor 与相关处理/清理 owner，保全数据库、
匹配密钥、配置和远端数据。新版在启动（包括功能关闭时）及重新启用前检查全部历史 failed
受管/导入 Rclone 点；缺少版本化正面 writer 停止事实时拒绝就绪，历史点保持原样。这意味着
有此类历史点的安装可能无法启动；失败码、年龄或已释放 lease 不能豁免。应在切换前评估此
可用性影响，不能以手改事实绕过。

新增可选 rclone_writer_quiesced 是持久 JSON 格式变化，无新增 SQL 列迁移。禁止新旧 writer
混跑；写入新字段后不能直接回退旧二进制。恢复旧数据库快照也不能证明远端 writer 停止，
既有稳定身份密钥和 Portable V2 降级限制继续适用；新版不撤销旧版已提交的副作用。

### 明确不提供的保证

- Portable 前缀和 AWS 原生对象版本都不是 WORM。Native 的 `backend_versioned` 只说明 Xirang 能按精确 `VersionId` 证明和读取版本；拥有底层删除权限的外部主体仍可能破坏数据，也不代表启用了 Object Lock、合规保留或不可删除介质。
- 受控生命周期已接入精确点删除，须通过能力、冻结、租约、血缘和删除证据检查；不能将普通远端清理当作受管删除。回退、调和和健康检查不会自行删除已提交前缀、对象版本或 delete marker。
- Rclone 不是源端时间点快照。需要数据库或应用一致性时，仍应使用应用静默、dump 或底层卷快照。
- 一旦产生受管 reservation/history，持久 latch 会在 feature 后续关闭时继续阻止不安全的 legacy mutable fallback。关闭 `backup_assets.enabled` 不是降级或清除受管历史的方法。

## 备份资产增强处理与预览（默认关闭）

备份资产 Worker 是可选的增强处理面，当前**不是 GA**，也没有稳定公共 Worker 镜像。它不会替代备份引擎、Provider、RecoveryPoint、Catalog、Content Broker 或 recovery 流程。全局 `backup_assets.enabled`、本机/远程 Worker transport、独立 updater 和有限秘密分类默认都是关闭状态；仓库 Compose 的 `asset-worker` profile 仅供本地 build 与验证。

安装、隔离挂载和停用步骤统一见[部署指南](../deployment.md)，信任边界见[安全加固](security.md#备份资产-worker-与-updater-信任边界)。增强能力包括有界缩略图、文本/OCR、文档页、恶意软件检测、媒体预览和归档索引；不支持或超限时保留仍获准的原生预览与下载路径。

资产检查器使用以下闭合状态，不会把缺少 Worker 解释为文件不存在或备份失败：

| 状态 | 含义 | 可用回退 |
|---|---|---|
| `native` | 当前内容应继续使用现有安全原生 renderer | 仍获准的原生预览、下载 |
| `derived` | 当前 source/profile/policy 对应的派生产物可用 | 可切回仍获准的原生预览、下载 |
| `partial` | 只处理了有界页数、字符、时长或成员范围 | 显示精确 coverage，并保留原生路径 |
| `queued` | 当前用户的 processing interest 已排队或运行 | 按服务端 `poll_after_seconds` 轮询；原生路径仍可用 |
| `unsupported` | MIME/profile 或安全策略不支持该增强表示 | 仍获准的原生预览、下载 |
| `not_deployed` | Worker、sandbox 或 verified bundle 未配置/不可用 | 仍获准的原生预览、下载；不创建噪声失败任务 |
| `failed` | 一次增强处理在有界重试后失败 | 显示安全原因；不改变 RecoveryPoint 可信度或源数据 |

Malware 状态严格区分 `not_scanned`、`no_finding`、`finding` 和 `stale`。`finding` 是一次成功扫描得到的安全结果，不是 Worker crash，也不会被重试成 `no_finding`；`not_scanned`/`stale` 也绝不显示为安全。Preview job 创建、派生 ticket、实际读取和 Search 结果/摘要释放都会重新执行服务端 malware 与 sensitivity gate，前端状态不能放宽权限。可选 `secret.classify` 默认关闭，并且只能加强已有 Core 分类；`unknown` 与 `secret` 继续失败关闭。

派生产物通过受控内容票据交付，没有直接 blob URL。处理状态、搜索投影、秘密分类和撤销的一致性由[处理与导出合同](../spec/domains/backup-processing-export.md)统一约束。

无 Worker、禁用 profile、bundle 激活失败或增强处理失败时，Catalog、元数据 Search、workspace 以及仍获准的原生预览、下载可继续使用；系统不会仅因 `not_deployed` 产生 backup failure 或告警。

受管 Recovery 另有安全准入：当前实现启用它时要求 Processing 已就绪且具备恶意软件证据服务；本机和远程 Worker 均关闭时无法满足该条件。某项增强处理失败也不能直接推导受管恢复可用，须检查所选内容的恢复资格与安全证据。旧版普通任务恢复继续遵守各执行器自己的证据与授权合同，不能拿它绕过受管恢复准入；完整边界见[处理与导出合同](../spec/domains/backup-processing-export.md)。

回退应暂停 backfill、关闭 Worker/updater 设置并停止可选 profile，同时评估受管 Recovery 的可用性变化；不得删除 Provider bytes、RecoveryPoint、Catalog 或源备份。加密 Derived 数据可留给受控调和或之后重建。

## 应用感知备份

应用感知备份会根据业务应用类型，在备份前自动执行数据库 dump，降低直接备份数据目录造成不一致的风险。

支持的 profile：

| Profile | 部署类型 | Pre-hook 行为 | Post-hook 行为 |
|---|---|---|---|
| `mysql` | 主机 | `mysqldump --all-databases --single-transaction` | 清理临时文件 |
| `postgres` | 主机 | `pg_dumpall` | 清理临时文件 |
| `mongodb` | 主机 | `mongodump` | 清理临时文件 |
| `redis` | 主机 | `BGSAVE` + 复制 RDB | 清理临时文件 |
| `docker-mysql` | 容器 | `docker inspect` + `docker exec mysqldump` | 清理临时文件 |
| `docker-postgres` | 容器 | `docker inspect` + `docker exec pg_dumpall` | 清理临时文件 |
| `docker-mongodb` | 容器 | `docker inspect` + `docker exec mongodump` | 清理临时文件 |
| `docker-redis` | 容器 | `docker inspect` + `BGSAVE` + `docker cp` | 清理临时文件 |

使用步骤：

1. 在「凭据管理」创建应用凭据。
2. 在策略编辑页选择应用类型和对应凭据。
3. Xirang 会注入相应 pre-hook / post-hook。
4. 触发一次备份任务，在任务日志中确认 dump 成功。

管理员可在应用凭据清单点击引用数量（包括零）打开只读策略列表，按每页 20 条查看策略
名称和 ID。点击策略链接会通过 `/app/policies?policyId=<策略ID>` 精确定位，不会自动
打开编辑器；定位期间暂时忽略原搜索词，点击「显示全部策略」后恢复原筛选。
列表提供刷新和失败重试；翻页期间引用变化导致当前页为空时，可返回第一页。
凭据不存在、策略不可见或不存在与读取失败分别提示，不把错误当成零引用。

安全注意：

- 应用凭据密码加密存储。
- API 响应不会返回明文密码。
- 修改应用凭据密码会影响引用它的策略；编辑时密码留空保留原密码，即使当前引用数量为零也应考虑之后的绑定。
- 引用列表是读取时的观察值，不是删除许可或更新锁。删除请求仍由服务器重新检查引用；刚查看过零引用之后的新绑定也会阻止删除。
- 渲染后的 hook 脚本只向管理员返回，operator/viewer 得到空字符串；脚本可能含凭据，不应分享或写入排障材料。

旧版 hook 模板端点已移除；应用感知备份的受支持路径是 `GET /api/v1/app-credentials/profiles`。

## 保留策略与 RPO/RTO

### Simple 模式

默认保留模式使用 `retention_days`，实际动作取决于执行器与是否已有受管历史：

- Restic：`restic forget --keep-within <N>d`
- 旧版 Rsync/Rclone 不执行按目录年龄的破坏性清理；可变备份字节和恢复证据不能当作可丢弃的历史快照。

### GFS 模式

GFS（Grandfather-Father-Son）按日/周/月/年多级保留快照。

| 参数 | 说明 | 默认值 | 范围 |
|---|---|---:|---|
| `keep_daily` | 保留最近 N 个日快照 | 0 | 0-365 |
| `keep_weekly` | 保留最近 N 个周快照 | 0 | 0-104 |
| `keep_monthly` | 保留最近 N 个月快照 | 0 | 0-120 |
| `keep_yearly` | 保留最近 N 个年快照 | 0 | 0-30 |

对 pristine legacy Restic 任务，保留策略的命令形态为：

```bash
restic forget --keep-daily <N> --keep-weekly <N> --keep-monthly <N> --keep-yearly <N> --prune
```

GFS 仅适用于 Restic。出现受管历史后，禁止无标签的 `forget --prune`；删除必须由受控生命周期接管，回退或调和不能为了通过门禁删除快照。受管保留、冻结、清除及失败重试统一见[生命周期合同](../spec/domains/backup-lifecycle.md)。

### 受管保留、冻结与仓库清除

管理员通过受管保留策略管理恢复点，先查看策略影响再调整范围。需要保全的恢复点应创建冻结记录；解除冻结需要对应二次验证，不能通过直接删除数据库记录绕过。断开仓库、关闭功能、准备回退都不等于清除仓库数据。

仓库清除分为预览、创建计划和执行三个步骤，对应 `/api/v1/backup-repositories/:id/purge-preview`、`purge-plans` 和 `purges`。执行需要管理员身份、专用清除权限和二次验证；计划只是待执行意图，不能当作数据已删除。活动租约、冻结、证据不足或能力不支持会阻止删除。失败后先查看当前结果和持久删除证据，再按生命周期流程继续，不要绕过平台直接批量删除 Provider 数据。

### RPO/RTO 目标

策略编辑器的“保留策略与 SLA 目标”中可设置：

- RPO 目标（分钟）：预期恢复点目标，0 表示不设目标。
- RTO 目标（分钟）：预期恢复时间目标，0 表示不设目标。

查看 SLA 报告前，先确认所选节点关联哪些策略，以及各策略是否设置了目标。阅读实际值和达标状态时，同时核对备份与恢复证据；空值不能当作零或已达标，普通命令成功也不能当作备份成功。

报告 RPO 不能替代备份可信度中的新鲜度检查，也不要把报告时间范围直接理解为 RPO/RTO 的证据筛选窗口。计算、聚合、作用域与缺少证据时的处理统一见[任务合同的报表口径](../spec/domains/task-execution-recovery.md#完成事实rpo-与回归)。

## 恢复演练

生产环境恢复演练当前不可用。在实现安全的源到沙箱传输之前，系统不会创建演练 TaskRun，也不会启动计划演练。控制台不再提供手动触发或启用自动演练的执行入口。

`POST /api/v1/policies/:id/drill-trigger` 返回服务不可用，不能当作可工作的恢复验证接口。

历史演练结果（若已存在）仍会在策略列表和任务运行详情中展示，仅作为既往证据，不代表当前可以再次执行恢复演练。

完整的源到沙箱恢复验证能力会在安全传输实现后再开放。在此之前，请使用备份完整性检查、备份可信度证据和受控恢复路径评估备份可用性。

恢复演练与完整性检查的区别（能力目标，当前演练执行未开放）：

| 项目 | 完整性检查 | 恢复演练 |
|---|---|---|
| 验证内容 | 备份仓库结构 | 备份数据可恢复且能通过业务校验 |
| 执行方式 | `restic check` / `rclone check` | 实际恢复 + 自定义脚本（当前未启用） |
| 执行位置 | 备份源节点 | 沙箱节点 |
| RTO 记录 | 否 | 是（仅历史结果） |

## 备份资产搜索

备份文件浏览和路径搜索走备份资产目录与搜索，不再使用任务下的遗留 snapshot HTTP。

下列接口已退役，已认证调用一律返回 410 Gone：

```text
GET /api/v1/tasks/:id/snapshots
GET /api/v1/tasks/:id/snapshots/:sid/files
GET /api/v1/tasks/:id/snapshots/search?q=<keyword>
GET /api/v1/tasks/:id/snapshots/diff
```

当前搜索 API：

```text
POST /api/v1/asset-search
```

旧 `POST /api/v1/tasks/:id/snapshots/:sid/restore` 仅在备份资产功能已上线（FeatureLive）且管理员完成 step-up 时可用。受控恢复是产品主路径。

## 比较备份集的两个恢复点

在「备份资产 → 文件」选中备份集，从版本区打开「比较恢复点」，选择基准和对照，然后运行比较。较早的版本可以通过加载更多查找。结果按基准到对照的方向显示新增、删除和修改，可加载后续结果。即使恢复点没有文件，也可以从版本区打开比较。

两点须为同一备份集的保留历史版本，并且都已完成索引。仓库暂时离线或断连时，可以查看已索引的差异，界面会标出文件内容不可用的一侧。「内容未知」表示两侧缺少可比较的内容证据。若权限、索引代次或保留状态变化，请重新选择或发起比较。 [Catalog 比较合同](../spec/domains/backup-catalog.md#同备份集恢复点比较)

## 快照异常检测

Restic 备份完成后会分析快照差异。受管模式只比较同一任务/链接中新提交点与其前一个已提交点；只有从未进入受管历史的兼容路径使用仓库最近两个快照，不会借用其他任务的受管点。

| 维度 | 检测方法 | 严重度 | error_code |
|---|---|---|---|
| 变更量异常 | 当前变更文件数 > 历史基线 + 3σ | warning | `XR-SNAPSHOT-CHURN-{policyID}` |
| 勒索后缀 | 变更文件中出现已知勒索后缀 | critical | `XR-SNAPSHOT-RANSOM-{policyID}` |

基线建立规则：

- 每次备份后的 diff 统计写入历史记录。
- 变更量基线取同策略最近最多 10 条历史差异记录，排除当前记录；至少已有 3 条历史差异才检测当前变更量，因此不能把“执行 3 次备份”视为已建立基线。
- 勒索后缀检测独立于基线，当前差异命中已知后缀即可产生异常事件。

已知勒索后缀包括：

```text
.encrypted .locked .crypt .ransom .xxx .zzz
.enc .lock .crypto .wannacry .pay .decrypt
```

异常事件默认只记录，不升级为告警通知。需要通知时，在系统设置中打开 `anomaly.alerts_enabled`，或设置环境变量 `ANOMALY_ALERTS_ENABLED=true`。

限制：

- 仅支持 Restic 任务。
- 检测在备份完成后异步执行，不影响备份任务本身。
- 变更量检测依赖历史差异样本是否足够，首次快照没有可比较前代；界面无异常不等于内容已完成安全扫描。

## 控制面灾难恢复

`backup_assets.enabled` 默认仍是 `false`。备份资产控制面与 Provider 仓库是分开的事实：丢失控制面数据库时，不能从 Provider 数据重建用户状态。灾难恢复必须同时恢复原数据库、匹配的 `DATA_ENCRYPTION_KEY` 以及适用的历史解密密钥（例如 `DATA_ENCRYPTION_LEGACY_KEY`）。

| 事实 | 丢失控制面后能否恢复 | 所需条件 |
|---|---|---|
| Provider 可验证的 RecoveryPoint / Catalog | 可以，但必须先由 Admin 完成有效重连或导入审查 | 仍存在的 Provider 仓库 + 可读的访问绑定 |
| 用户 overlays（收藏、标签、已保存搜索、最近访问） | 否 | 必须恢复原数据库 |
| 审计链、生命周期 attempt / tombstone | 否 | 必须恢复原数据库 |
| 保留策略、冻结记录、Task 关系 | 否 | 必须恢复原数据库 |
| 访问绑定、冻结原因、wrapped domain key | 否 | 原数据库 **加上** 匹配的 `DATA_ENCRYPTION_KEY` 和适用历史解密密钥 |

行为边界：

- 全新控制面数据库上，未重连的仓库不能执行 import rebuild，也不会出现策略或冻结。
- 有效重连 / 导入 / 审查之后，只能重建 Provider 可验证的恢复点与 Catalog 启动事实。
- 错误或缺失的 `DATA_ENCRYPTION_KEY`/适用历史解密密钥会让绑定解密和重连失败关闭；系统不会静默替换绑定，也不会把 rebuild 报成成功。
- 不得从 Catalog 反写 Provider 字节。Provider 侧丢失的数据只能走 Provider 原生或独立备份恢复。
