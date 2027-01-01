# 备份增强处理与导出

处理队列、Worker、Derived Store、归档成员和 Export 是备份资产的独立增强面。它们不替代 Provider、RecoveryPoint、Catalog、Content Broker 或恢复授权。公共交付遵守[内容交付](backup-content-delivery.md)，源撤销遵守[生命周期](backup-lifecycle.md)。

<a id="可选-worker-与安全隔离"></a>
## Worker 与安全隔离

- 官方 All-in-One 镜像内置 Worker 和不可变的初始病毒库。启用内置处理后由 supervisor 调度自动更新，不需要独立 Worker、updater 或签名包操作。备份资产全局 feature 的默认值及就绪门禁不变。独立 local/remote transport、updater 和有限秘密分类默认关闭。处理不可用不代表文件不存在或备份失败。
- Core 启动时按 DB、环境变量、代码默认值的优先级解析独立 Worker 和 updater 设置。明确开启本机或远程 Worker 或 updater 时沿用独立路径。内置路径在备份资产经现有门禁启用后使用继承连接注册能力，无需重启。受管恢复须观察到该连接上的匹配扫描能力，并验证每项内容的安全证据。
- 内置模式由 root supervisor 校验镜像固定 fingerprint、bundle 内容与实际架构的运行时闭包，并以私有继承 socketpair 连接 Core（UID/GID `10000:10000`）和 Worker（`10003:10003`）。launcher 无补充组及 capability，先设置 `no-new-privileges`、Landlock 和 seccomp，后执行 Worker；禁止创建网络连接。Worker 不继承 Core 环境或凭据。
- 内置模式要求 Linux amd64/arm64、Landlock ABI 至少 3、可应用 seccomp、可用的 `/proc/self/fd`，以及可写且带 `noexec,nosuid,nodev` 的 `/dev/shm` tmpfs。私有作业目录为 `0700:10003:10003`。镜像文件须由 root 控制且不可被其他用户写入。作业元数据和有界的命名派生输出保存在该私有 tmpfs，输入和大文件处理使用匿名内存，明文暂存限制在这两处。工作内存遵循宿主现有 swap 策略。任一安全前提不满足时处理不可用，Core 继续运行。
- Compose `asset-worker` profile 仅供本地 build/验证独立 parser/updater。两者 UDS 分属 `asset-worker-worker-runtime` 和 `asset-worker-updater-runtime`，双方只读各自 socket volume，parser 不加入 updater GID。bundle store updater 写/parser 读；inbox/trust updater-only。
- Worker 仅凭一次性 attempt-bound Input grant 读 bytes，再通过一次性 Sink grant 交回 Core。不得访问 Provider locator、DB、SSH/Restic/Rclone/command 凭据、宿主 source 或网络，不得改 Provider bytes。
- 能力为闭合 profile/limit：静态缩略图、有界 text/OCR、静态文档页、malware finding、媒体探测/预览、有界归档索引。未支持/超限保留原生预览、download/recovery 路径，不把增强失败提升为 RecoveryPoint 不可信。

内置扫描器检查文件中的嵌入式归档时，若读到的主头长度已排除 ARJ 格式，继续扫描原始内容和其他候选对象。顶层 ARJ 解析失败、已识别归档处理不完整、实际读取失败或扫描超限时，均不得给出 `no_finding`。

### 内置 Worker 退出与恢复

同一 Core 最多使用四对预建的 root 私有连接。每个 Worker 仅继承本次端点，单独的继承通道由 Core 和 supervisor 确认启动顺序。定义库初始化通过且 Core 开始接收后才启动。断连时停止旧会话接单，等待在途处理接口退出并按实例退役，清空扫描授权。只有 Core 确认旧会话退役或从未注册、supervisor 已回收原进程、确认原进程组消失且没有使用 Worker 专属身份的残留工具，才按 2、5、15 秒分别退避重启。关闭、退役不明、通道异常或次数耗尽均停止恢复，Core 继续独立服务。新实例重新验证能力并握手，不继承原实例授权，不重发领取或恢复请求，不修改既有租约及对账规则。

处理覆盖的 `worker_counts.active` 只计活动期内受信且就绪的实例，内置模式限当前连接的注册身份。管理页约每 10 秒刷新内置 Worker 和定义库状态，读失败显示状态未知，不刷新用户草稿。限额保存、候选扫描和激活的回执不得回退轮询已更新的健康状态。保存期间继续编辑的限额保留为草稿，下一次保存使用刚确认的策略修订号。退出诊断仅保留固定阶段、序号、退出码或信号和退役结果，不转发子进程输出。

### 内置 ClamAV 病毒库更新

镜像初始包固定存放在 `bundles/seed`，`active` 必须准确指向 `bundles/seed`。内置路径以镜像中受保护的指纹文件确定初始身份，按该指纹验证实际文件、回执和本架构最终闭包。三个 CVD 分层存放，最终生成证明时原位验签，不再复制病毒库。应用二进制变化仍会改变闭包和相应指纹。运行时更新代次沿用 `bundles/<指纹>`，沙箱只读取当前任务选定的代次。独立 profile 仍只接受其原有的内容寻址激活目标。

- 私有控制通道只用于内置更新生命周期。下载进程使用镜像已有的低权限用户，清空继承的应用环境与凭据，不获得扫描连接或活动目录写权限。固定 FreshClam 官方来源和完整 CVD 更新，失败退避，禁止从 HTTP 接口接收更新地址、程序或签名文件。
- `bytecode.cvd`、`daily.cvd` 和 `main.cvd` 按整组发布。复制至独立快照后验签、核对各自版本及摘要、验证引擎兼容性。下载、验证和试扫失败不替换当前版本。禁止以下载时间或文件修改时间延长日库有效期。按日库构建时间满七天或时间证据无效时拒绝使用该代的安全结论。
- 镜像工具链闭包与初始指纹仍是静态信任根。更新只改变 `malware.scan` 的有效指纹，其他能力不随病毒库换代。扫描按一次任务绑定到同一只读目录。在任务之间通过原连接重新握手，Core 独立确认候选身份。未确认代次、失效代次、旧代 `no_finding` 均不能授权新代放行。切换不重启 Core，不重放恢复操作。
- 已确认代和前一代保存在容器可写层，重启时重新验证。当前代损坏时只允许回退到通过复验且仍新鲜的历史代。重新创建容器从镜像种子重新建立本地状态，不将可被 Core 替换的 `/data` 目录作为活动库信任根。独立 profile 仍执行原签名 inbox 与 updater 合同。

<a id="parser-沙箱与工具调用"></a>
### 独立 profile 的 Parser 沙箱与工具调用

独立 Parser 固定 non-root UID/GID `10000:10000`，read-only rootfs、drop-all capabilities、`no-new-privileges`、经审查的 seccomp、PID/CPU/memory 上限及 `noexec,nosuid,nodev` job tmpfs。Compose 中 parser/updater 的 `memswap_limit` 必须等于 `mem_limit`，禁止容器 swap；其他独立运行方式仍须关闭宿主 swap 或使用经审计的全盘加密 swap，不能让敏感 tmpfs 内容进入明文交换空间。此规则不改变内置模式的宿主 swap 策略。

Parser 使用 `network_mode: none` 且不配置 DNS。它只读挂载 worker runtime 到 `/run/xirang/worker`，只连接 mode `0600`、owner `10000:10000` 的 Core UDS，并只读挂载 active bundle；不挂载 updater runtime、`/data`、`/backup`、`/logs`、Docker socket、updater inbox/credential 或 Provider source。

所有 parser/tool 调用来自服务端闭合 capability/profile，不经过 shell，禁止调用方提供 executable、argv、环境变量、codec、字体、模型、路径、URL 或工具配置。源输入只来自一次性 attempt-bound grant；输出必须在 Core 重新校验 MIME、数量、大小、digest、coverage 和安全策略后才可发布。取消、超时或 fence 丢失必须终止整个进程组并清理私有 workspace，不能只杀父进程。缺少可验证 tmpfs、Landlock 或 seccomp 合同时，不得 advertise 对应 capability。

### 工具链身份与构建输入

Core 与 Worker 共用 `capabilities` 中的生产工具链 inventory，schema 与摘要域均为 `xirang.asset.toolchain.v3`。除精确包版本、组件、profile 和策略外，inventory 必须绑定完整 APK 输入集的内容摘要。`deploy/build-inputs/lock.json` 是构建输入锁；生成的 `backend/internal/backupasset/processing/capabilities/production_apk_inputs.json` 仅嵌入 Worker 所需投影，不能把整个根 lock 编入二进制。

投影 schema 为 1，顶层仅有 `schema_version` 和 `inputs`；每项仅含 `role`、`platform`、`manifest_sha256`。固定包含以下四项，按 role/platform 排序：

| 输入角色 | 平台 | 约束范围 |
| --- | --- | --- |
| `cgo-builder` | `linux/amd64`、`linux/arm64` | Core/Worker 共用的 CGO 构建依赖 |
| `worker-runtime` | `linux/amd64`、`linux/arm64` | Worker 运行依赖 |

两种架构的 Core 和 Worker 均使用完整四项计算同一个 toolchain fingerprint，不能按运行平台只取其中一半。摘要必须是非零、64 位小写十六进制 SHA-256；缺项、重复项、未知 role/platform/字段、非规范 JSON 或不支持的 schema 均失败关闭，不能以空指纹继续开放能力。投影必须由真实归档 manifest 生成并与根 lock 校验一致，不能手填摘要或只校验字符串格式。

输入 manifest 的稳定内容身份覆盖相应 base 平台摘要、完整 APK 字节及安装语义；存储地址、tag、采集时间和 workflow provenance 不进入该内容身份。`core-runtime` 和 `supercronic-builder` 不进入 Worker 投影；只改这两组或归档位置元数据，不得改变 Worker 投影字节或 toolchain fingerprint。共用 `cgo-builder` 或 `worker-runtime` 任一架构的输入内容变化，则推进 toolchain 及依赖它的 pipeline 指纹。

`production_apk_packages.json` 由同一输入锁的 `cgo-builder`、`worker-runtime` 直接依赖生成。
共同版本沿用既有 inventory 表示，两个版本不同时同一条目显式记录 `linux/amd64` 和
`linux/arm64` 两项精确版本。两端仍对完整清单计算同一指纹，只有实际检查本机安装包时才选择
当前架构。缺失、未知平台或错误版本不能回退到另一架构。架构差异不改变派生资产失效规则、
原生闭包证明和签名要求。采用新的输入前应检查同一提交的 Core 与 Worker 跨架构握手及真实处理结果。

inventory 的 `BuilderBase`、`RuntimeBase` 保留原始上游的版本与 digest 身份，对应根 lock 的 `bases.go.source`、`bases.alpine.source`；Docker `FROM` 使用各自 `ref` 中按 digest 固定的保留镜像。来源身份与实际取得位置必须校验对应，不能因移动归档地址改变工具链语义，也不能用地址相同替代内容相同的验证。输入归档按精确 root pins 保存完整安装事务，构建时离线验证并安装；这使已归档输入不再依赖上游保留旧 APK，但不补回归档机制引入前缺失的历史输入。归档、更新、安全扫描与保留流程见[发布手册](../../maintainers/release.md)。

安全更新若将传递包提升为显式 root，输入规格、Dockerfile 与生产 inventory 必须同步。完整事务中同源子包的修复须由各架构的真实 APK、安装清单及最终镜像扫描证明；仅更新 root 版本不足以证明全部子包修复。Worker Python 更新与对应四个包的验收要求见[自动化维护](../../maintainers/automation.md#worker-python-传递依赖安全更新)。

APK 输入锁负责重新取得构建依赖；runtime closure 负责验证最终安装结果。后者仍须在 APK 安装、用户与文件权限规范化、Worker 二进制及入口文件复制完成后生成，且继续覆盖 `/etc/apk/world`、`/etc/apk/repositories` 和 `/lib/apk/db/installed`。不得以输入摘要替代安装后闭包，也不得把最终镜像或闭包摘要写回输入 manifest 形成循环。

runtime closure、双架构 attestations 与签名 bundle manifest 的 schema 保持 1。v3 输入绑定会改变 Worker 二进制；独立 profile 须从两种架构的新最终镜像重新取得 closure，再生成同时绑定两者的 `toolchain/attestations.v1.json` 并重新签名 bundle。旧 bundle 中的闭包证据不能沿用到新二进制；Core/Worker 也必须共享相同的工具链合同与输入投影，不能混用 v2/v3 身份。独立 profile 的默认关闭、签名、运行时校验及漏洞扫描门槛不变；内置模式的镜像固定证据不要求操作者导入签名包。

<a id="updater-身份签名与原子激活"></a>
### 独立 profile 的 Updater 身份、签名与原子激活

Updater 使用独立进程、UID/GID `10002:10002`、PID namespace、socket 和可写 bundle volume。它只读挂载独立 updater runtime 到 `/run/xirang`，不挂 worker runtime，parser 也不可反向观察 updater socket。Core 在 setgid mode `2770`、owner/group `10000:10002` 的 updater runtime 中创建 `/run/xirang/asset-worker-updater.sock`，socket mode `0660`、owner/group `10000:10002`，并在解码 receipt 前验证 socket 和 Linux peer credential。跨 PID namespace 的 `SO_PEERCRED` PID 可以为 0；PID 仅供诊断，不是认证主体，认证由受保护 UDS、精确 UID/GID 和 socket owner/mode 共同完成。

content-addressed bundle volume 是 parser/updater 唯一共享数据 mount：根目录 owner/group `10002:10000`、setgid mode `2750`，updater 可写、parser 强制只读。inbox 和 Ed25519 trust secret 仅 updater 可见；socket volumes、bundle volume、secret mount 不得替代或合并。

默认更新路径是 signed offline import。固定 updater-only inbox 中候选目录要求 `10002:10002`、mode `0555`；Ed25519 trust 文件要求 `10002:10002`、mode `0440`。Updater no-follow 扫描，验证 canonical manifest、Ed25519 signature、精确 tar/file SHA-256，以及大小、时间、路径和文件类型限制；先 fsync content-addressed store，再通过 journal 和原子 pointer rename 激活，不能在校验或耐久化未完成时切换 active bundle。

浏览器和 Core HTTP API 不接收 bundle bytes、multipart、URL、服务器路径、inbox 文件名或原始 manifest。Admin API 仅接受脱敏 candidate ID 和 expected fingerprint 的小型 JSON 控制请求。Compose updater 同样 `network_mode: none`，只支持 offline-only。Online updater 默认关闭；状态中的 `online_enabled` 仅反映有效配置，不表示在线功能已就绪，当前 updater 未接入在线下载。相关配置见[环境变量参考](../../env-vars.md#处理回填与-worker)。任何单独的 online 部署必须同时具备 exact HTTPS origin allowlist、独立 allowlist proxy/firewall、隔离网络及 updater-only credential secret。应用 allowlist 不能代替 egress firewall，parser 永远不继承 updater 网络或凭据。

Updater 的注册 wire 是签名离线包经过 inbox 验证后生成的 `InboxReceipt`，由 `DecodeRegisterCandidateRequest` 严格解码；顶层与嵌套未知／重复字段、尾随 JSON、不支持的 schema 和无效身份／版本／摘要／验证时间均拒绝。注册消息不携带 URL、凭据、原始输出或 bundle 内容。metadata 的 verified／active 等生命周期由 Core 的关系表及注册／激活事务拥有，不是独立 metadata JSON 的读写入口；不得以测试便利格式替代真实签名包、receipt 或持久化合同。

处理 API、日志、指标、审计与管理聚合仅记录闭合 capability/profile/state/error category、不透明资源引用和有界计数。禁止记录 Provider locator、宿主/tmp/bundle/inbox 路径、Worker UID/PID/证书、credential、grant/session/attempt/fence/activation secret、原始 argv/stdout/stderr/tool diagnostic、manifest/body 或源内容；底层 peer PID 可作私有诊断输入，不因此变成公开日志字段。

## 队列、租约与原子发布

- 配对 `000067_backup_asset_processing` 用相同 closed `ProcessingState`，独立 transition revision、stable error、retry/cancel/supersede/expiry 产品。partial unique 保证每 canonical work_key 一个 current job、每 job 一个 current attempt、每 owner tuple 一个 active interest；并发请求由 DB 合并，不以进程 mutex 作为唯一性契约。
- canonical work key 绑定精确 point／entry／Catalog generation、来源与条目 fingerprint、Provider revision、capability/schema、pipeline、output profile、security policy 和完整输出参数。同 key 的并发请求共用作业、各自保留 interest；已完成产物另按精确来源及当前 profile／pipeline／policy 查询，不因 strong fingerprint 相同就跨恢复点跳过处理。不同作业或 attempt 仍独立执行；相同输出可按 digest、size、cipher format 和 chunk size 共用 Derived blob，多个 upload 的 `staging_id` 可以指向同一 blob，多个 ArtifactSet 也可有相同 manifest digest。
  每次 upload、ArtifactSet、Artifact 和来源 BlobReference 保留独立身份；同一 grant 的 ordinal 和每个 job 的 ArtifactSet 仍分别唯一。来源引用绑定各自 point／Catalog generation／entry 和 source fingerprint；授权读取须验证活跃引用、匹配的 artifact 及可读且已完成必要 Search 投影的 ArtifactSet，不能跨来源串用授权或撤销。
  命中已有 blob 仍须完整流式验证实际大小、EOF 和 SHA-256；复用不重复计入物理容量，Sink grant 仍按本次明文字节结算。并发相同输出通过有界重试收敛，不能绕过内容校验。
- Worker pull 同时拥有短 Worker lease 和 `processing_job` RecoveryPoint lease。heartbeat 在同事务续 attempt、RP lease、live grants。takeover 建新 attempt/fence，旧 heartbeat/grant/upload/projection/manifest 永久失效。
- Worker 报告正在处理的作业因工具超时或崩溃而失败时，Core 按现有重试预算和绝对期限关闭本次尝试，释放租约及 grants，再安排重试。预算耗尽后记录最终失败。Worker 可继续领取其他作业。
- 已认证 Worker 拉取会刷新活动时间，空队列响应也计入。快捷恢复发起的按需扫描只使用有近期活动且能力匹配的 Worker。成功拉取到空队列时，Worker 的 `--pull-backoff` 最多等待 30 秒。连接或服务暂不可用时沿用配置的退避时长。
- activation secret 仅 hash 持久化且一次性；Input/Sink request count、bytes、in-flight reservation 双引擎事务约束。最后一个 interest 删除先 revoke 两 grants 再 cancel_requested；仍有其他 interest 保持共享 job。
- Input activation 响应使用 schema v2，携带服务端实际准入的 `max_bytes_per_request`；Worker 要求正值并取其与本地上限的较小者。其余协议 DTO 保持 v1。严格解码拒绝新旧 activation 混用，Core/Worker 必须同次配套切换，没有旧协议回退。
- 每次 HTTP 输入读取在 200 前声明 `X-Xirang-Input-Status` trailer，流式复制与句柄关闭都成功才为唯一的 `ok`；失败为 `failed`，不在 200 后追加 JSON。Worker 有界读取至 EOF 并关闭响应体，拒绝 transport/read/close 错误、超长、缺失或重复终态，不交付部分 bytes。
- Worker 以绝对 offset 按 `min(服务端每请求预算, 本地上限, 16 MiB)` 预取单块，消费方小 buffer 不增加请求次数；响应必须恰好匹配所请求范围。仅顺序源只允许从零一次读取整文件，超过单次预算在工具调用前拒绝；空文件不发送零长度请求，prefix 探测也受相同预算约束。累积 bytes、请求数和在途预算不扩额、不重试拼接前缀。
- malware 生产 profile 要求 stat/range，改变 canonical pipeline 指纹。strong 输入的工作描述符 fingerprint 必须是 64 位小写 SHA-256；materialization 流式核对实际字节数与原始 SHA-256，只有精确 EOF 和摘要匹配才可启动 scanner。短流、超量、同大小内容漂移或终态错误不得生成成功产物；none/weak 不冒称通过强摘要校验。canonical `malware.scan.v1` 与 `signature_scan_v1` 格式不变，旧 pipeline 结果不能满足新 Recovery 证据查找，须重新处理。
- Derived 使用独立 `derived_store` key、每 blob 随机 DEK、authenticated chunks、opaque locator 和 explicit references。输出及上传校验的暂存不得在 Derived Store 持久介质上留下明文；临时文件须保持加密，且失败、取消和崩溃后的残留必须可安全收束。一个上传重试在已经安装过候选后再次重激活，即使逻辑 blob ID 相同，也须以新密钥和 nonce 将已认证字节流式重加密至新 inode；取消或失败保留旧候选及已发布硬链接的字节和元数据，不能原位改写。manifest 成员/digest/MIME/count/size/completeness/source/policy 任一不符拒整集并清理或调和不可见 staging；late/tampered output 失败关闭。
- 暂存和已发布引用共同保活共享 blob：`ref_count` 是活跃已发布 BlobReference 数，不计 `staged` upload；判断清理时还须检查有效的 `staged` upload，`committed` 已由发布事务生成引用，不重复计数。有效性须证明当前 job／attempt／grant／RP lease 关联、全部期限和 token 对应的 fence hash。Store discard、产物集撤销与来源销毁须先按序锁齐所有目标 blob 的 staged holder job，在同事务内、blob 锁前按观测身份收束失权 upload；授权锁保留到销毁提交，使已开始且尚未提交的合法续租先完成。blob 锁内只读计数并修正实际引用数；发现未覆盖的新 holder 时整事务回滚重建锁集合，不能反向取 job/upload。PG 清理使用 READ COMMITTED，锁后新语句及新时间判定；heartbeat 同样在授权锁后重验期限，不能用等待前时间恢复已到期 holder。仅当活跃引用和有效暂存均为零时才清除 wrapped DEK、置 blob 不可用并删除对应密文，撤销一个来源不得破坏其他来源的发布或暂存。
- 最后引用清理后再次上传相同字节时，保留逻辑 blob ID 和历史外键，使用新的随机 DEK 和独立 locator 重激活；旧代次的延迟删除、失败状态回写和 DEK rewrap 都须比较观测 locator，rewrap 还比较旧 envelope，不能把旧密钥材料写入新代次。staged 恢复在 blob 锁内比较观测代次后才检查、rename 和同步文件；旧快照不得先操作文件再以条件更新弥补围栏。不可读后的来源撤销须退出 blob 锁后按来源锁序进行。旧 ArtifactSet／BlobReference 不因 blob 重激活而重新获得授权。
- `ArtifactSink.CommitManifest` 将 upload/blob/artifact 与 Search content/OCR/classification/ref/excerpt/coverage 在一个 fence 和事务内发布；发布、撤销与退休按 point→job/set→attempt→grant/upload→升序 blob 加锁。准备完成或等待锁后仍须重验当前授权和绝对期限，pending 恢复在 Search 发布前及最终完成前都复核。Worker 短租约过期仅允许现行 RP lease 心跳晚于 attempt 最后心跳的既有受限恢复路线，不能延长 job／attempt 绝对期限或绕过普通 Sink grant。`PreparedDerivedProjection.PublishTx` 只用 supplied tx、以 artifact-set ID 幂等，transient rollback 可复用 prepared publication。
- 两个边界均有相同 bounded context-aware transient conflict retry：`prepareProjectionEvidence` 的事务前读取/解密，以及提交 upload/blob/artifact/Search 的 caller transaction。SQLite BUSY/LOCKED、PostgreSQL serialization/deadlock 可重试；semantic validation/source/policy/fence/payload 不重试，caller cancel 停止。
- Search revoke 必须先成功，再毁 Derived ref/wrapped DEK/ciphertext，不能留 ghost projection 或先毁 source。失败保留证据和可重试状态。
- `000067` pristine down 必须无 Processing/Worker/Derived/updater rows 且无 active processing_job lease；used-down 在删任何 table/index 前拒绝，保留并 forward repair。

## 安全结果与前端表现

| 状态 | 必须表达的事实 |
|---|---|
| native | 使用原生安全 renderer |
| derived | exact source/profile/policy 的派生结果可用 |
| partial | 有界页/字/时长/成员覆盖，显示精确 coverage |
| queued | 当前用户 interest 排队/运行，按 `poll_after_seconds` poll |
| unsupported | 能力/安全策略不支持此增强 |
| not_deployed | Worker/sandbox/verified bundle 未就绪，不制造噪声 job |
| failed | 有界重试后的安全失败，不改源/恢复点可信度 |

上述各状态均保留本身仍获准的原生路径。malware 严格 `not_scanned|no_finding|finding|stale`：finding 是成功扫描结果，不是 crash，不能通过 retry 变 no_finding；未扫描/过期不展示安全。preview job、derived ticket、实际 read、Search hit/snippet 释放都重验 malware+sensitivity。`secret.classify` 默认 off，只能加强 Core classification，unknown/secret 继续失败关闭。派生内容通过 Broker ticket/cookie/Range/audit，不提供 blob URL。

Worker、沙箱或匹配运行证据不可用时，Catalog、metadata Search、workspace 和获准的原生预览/download 保持可用。受控 Recovery 另须满足其自身 malware evidence 要求，不能以通用“可回退”绕过[恢复合同](task-execution-recovery.md)。停用独立 profile 时暂停 backfill、关该 profile 的 Worker/updater 并停止服务，保留 Provider/point/Catalog/source；Derived 可交调和或重建。

## 受管镜像的恢复扫描

组合恢复点中的 Docker 镜像副本在采集时核对镜像身份。只有经认证的版本 2 文件来源同时记录镜像目录、索引与对应镜像归档，且归档没有原始用户文件属性时，才使用独立扫描策略。仅有相似路径、普通压缩包、卷内文件和旧清单沿用原策略。

ClamAV 递归扫描时累计计入外层归档、镜像层和展开内容。受管镜像的累计上限为 2 GiB，普通文件仍为 1 GiB。单件输入、解包单文件仍限 1 GiB，文件数 100000、递归深度 16、超时、内存及进程配额均不变。较大的镜像可能耗费更多 CPU 时间和临时空间。必须核验完整内容指纹，超限仍拒绝恢复。策略纳入工作键与结果重验。使用原有 Worker 更新路径，无新增设置；旧 Worker 可能因原有累计限制拒绝大镜像。

ClamAV 1.4.4 启动时会提示单文件写入上限低于累计扫描上限。仅上面的受管镜像策略在这两个限额同时匹配时识别一次该固定提示。重复或异常输出、实际扫描超限、输出截断和工具错误仍不放行，命中仍按原安全决定处理。

## 密封配置的恢复扫描

组合恢复的密封配置以最终交付内容作为正式 Worker 的扫描输入。Core 先校验所选恢复点、来源和目录条目权限，按存储大小、密文摘要和点内路径认证密封内容。后台和交互式扫描使用相同的专属策略与工作键，绑定原始存储身份、解封后的 SHA-256 与字节数。未密封条目保留原工作键。只有仓库存储态扫描结果时，恢复须重新取得交付内容的扫描证据；旧报告、其他来源或另一版规则的结果均不能替代。

Worker 领取的扫描任务使用最终摘要，输入经现有授权、租约和预算读取。Core 在内存中核对并解封，按实际大小提供一次顺序读取，禁止范围重读。Worker 不接收解封密钥或源路径。结果提交核对扫描长度，预检和执行按当前工作键、策略、规则库和制品重验。扫描命中继续按既有安全决策阻断。密钥不可用、内容变化或无法取得完整证据时不放行。明文和私有摘要不进入公开接口及日志。

## 空媒体类型的传统 Rsync PNG

仅对已授权的可变 Rsync 普通文件，在原始 MIME 为空、当前会话持有精确的原生 PNG 预览及完整成功读取证据时，开放缩略图。保留 Catalog 原始指纹及媒体类型。文件名、客户端传入的类型和上次成功运行均不构成内容证明。

`GET /recovery-points/:id/entries/:entryId/processing` 对此来源只读观察，不申请交互工作。显式 `POST .../preview-jobs` 选择 `thumbnail`。缺少当前扫描时返回 `queued`，`capability=malware.scan`，`job_id` 为本会话的扫描 interest。查询只使用原句柄。当前定义、完整覆盖、字节数及 `no_finding` 均通过后，扫描终态为 `native`，仅同一有效操作可用 `scan_interest_id` 发起一次缩略图续接。扫描结果不代表缩略图已生成。取消只移除当前所有者的兴趣。过期、断开、切换身份或选择后不自动重放。已有后台暂停、额度和槽位规则不变。

原件成功 GET、扫描和缩略图输入按本次完整字节摘要关联，保留真实 attempt 的租约、输入授权、预算及关闭校验。缩略图工具使用已检查的同一份输入。仅使用当前进程能证明属于这些字节的成功 attempt 和有效产物。重启、到期、来源或安全身份改变后，旧数据库记录不能单独恢复可信关联。摘要不回填 Catalog，处理不会新增持久化结构。

内置 Worker 按串行领取模型限制 Go 并行度最多为 2。Linux 的进程限额按真实 UID 统计线程，宿主 CPU 较多时，Worker 自身线程可能耗尽缩略图工具的限额。沙箱只为缩略图工具固定单线程，沿用原有进程数、内存、文件、CPU 与隔离限制，其他工具不继承该设置。

## 有界 backfill 与管理 UI

- Runtime 收集按 Catalog `entry_id` keyset 遍历，每次最多 100 个 descriptor（另受配置批次及准入约束），以 system-owned background interest、数值 priority `100` 经真实 `RequestWork` 入队。共享 job 的 active interest 先选择 interactive class，再取该 class 的最大 priority；不同 job 的 pull 先按数值 priority 降序，数值相同时 interactive 优先，再按排队时间及 ID。background 只用后台槽位，interactive 先用保留交互槽位，再借后台槽位；槽位占用由该 Worker 的持久 current active attempts 计算。
- 每小时任务／字节预算由持久单行账本跨请求、进程重启和共享数据库的 Runtime 实例累计。只有 `RequestWork` 实际创建新的 current background job 时，在同一事务收费 `1` 任务及 Catalog 逻辑大小；零字节来源仍收费一次任务。Provider kind 和预计字节只由精确恢复点／Repository／Catalog 关联取得，交互新 job 也保存这些元数据，调用方不能提供大小或分组来绕过限制。预计输入不等于实际网络流量，attempt 的读取预算仍由 Grant 账本独立约束。
- 同 work key 复用作业和附加独立 interest、同 job 的失败重试均不重复收费；取消／终态不退款，后续新建替代 job 再收费。交互新建和升级前历史作业不补收后台创建费，即使后来成为 background；所有后台执行仍经过真实并发准入。current job 的复用不因暂停而拒绝，被拒或事务回滚的新建不留 job／interest／费用；QueueMax 和 Worker 槽位限制继续保留。
- 账本采用 UTC 整点小时窗，只在实际收费时向更新整点滚动；新整点的收集快照可返回零用量而不改写账本。未来窗口遇时钟回拨时拒绝新增后台扣费，保留原累计。任务／字节为受检非负 `int64`，按剩余额度比较，不允许整数溢出获得准入。修改暂停、额度或并发配置不清空当窗用量；生产准入在账本锁后通过调用方事务读取最新完整设置，其他 Runtime 的下一事务看到已提交值，本机缓存只服务显示／调度。
- Provider 桶按规范化 `provider_kind`（`restic/rsync/rclone/command`）、能力桶按 capability，在全数据库统计当前 background job 的有效 current active attempt。要求 job、attempt、短租约和绝对期限仍有效，且现行 processing RP lease 的身份、状态和 fence hash 匹配；`cancel_requested` 不占后台桶。完成、失败、取消、supersede、停机及到期解除占用；计数释放不保证已经失权的外部进程瞬时停止，既有取消／期限和输出围栏继续生效。
- Pull 先锁 Worker，再锁来源／job 并重读优先级及槽位；后台候选在 metadata→ledger 锁内读取最新策略与占用，并将锁保留到 attempt／lease／grant 提交。暂停或桶满的候选通过 savepoint 回滚释放该候选全部锁，再扫描其他桶或交互作业。来源／生命周期准入的语义冲突也回滚候选 savepoint 并继续；数据库、context 和回滚错误直接传播，若没有候选成功则保留来源冲突错误。交互不受后台暂停、小时配额和后台桶限制；运行中提权退出后台桶，但保留已分配的 attempt slot，仍活跃时移除交互 interest 不使它中途重入后台桶，queued／retry_wait 可按剩余 interest 恢复 background。
- 后台 Heartbeat 按 Worker→current job→metadata 共享锁→ledger→attempt／RP lease／grants 的顺序持锁至提交，所有必要锁取得后重新采样时间并重验身份、fence 和期限；合法续租即使在旧期限之后提交仍有效。此串行边界不读取策略、不重新准入或收费、不重置窗口；交互 Heartbeat 绕过 ledger，active trust 的 draining Worker 仍可续租。所有 Transition 先锁 Worker 作为身份互斥，再锁 job／attempt 和后续资源，不额外要求 active trust 才能取得互斥锁。
- RequestWork、Pull、Invalidation 和快照遵循来源／job→metadata 共享锁→ledger 的方向，其他来源写入者继续遵循 point→job 锁序；PG 使用 READ COMMITTED 并在等锁后发新语句、重新采样时间。多来源失效先升序锁齐全部 point 和实际 current jobs，再接触 ledger；可选 replacement 被普通配额拒绝只回滚本次 replacement，保留旧失效和此前成功项。PG 快照先持 jobs 表 ACCESS SHARE，再取 metadata／ledger，避免与 direct-down 的 jobs 排他锁方向成环。缺端口、来源、种子、schema 或设置读取失败均保留真正错误，不能当零用量或普通额度拒绝。
- 收集以持久当前小时用量、queued／retry_wait 与有效 active 后台 job 的分组占用作提示，再累计批内选择；它不预留额度，最终由 RequestWork／Pull 事务裁决。Queue 遇暂停／任务／字节／未来窗口普通拒绝停止本轮并返回此前成功数；malware continuation 保持未排入／未证明，secret continuation 返回此前排数并停止，不制造安全证据或新增自动重试策略。`RecentWindow`／`HistoryAgingStep` 保留读取与有效性校验，当前未使用 latest／recent／history 评分或 aging 调度。
- `ExpectedDescriptors` 不应用配额筛选，只有 leftover walk 真实走到 Catalog end 的 empty 才算 proven。InspectedLimit 默认 200/max1000，按 generation+point 内存 keyset cursor；本页预算耗尽且 0 descriptor 仍返回 unproven marker，Queue 不 enqueue marker。配额或并发竞争拒绝不能越过未入队项推进 cursor 或标记 complete。
- 未证明单位为 `(entry_id,capability)` 而非整行。walk fingerprint 包含排序 capability 名和 SecretClassify；failed/canceled revision（count、latest updated_at、id）变化清 complete。completeness 绑定 walk-start revision，不能漏掉 cursor 后方并发 cancel。
- 管理面 scan/rebuild 每次点击最多 8 页，保存 scanCursorByRepository/rebuildCursorByRepository，以 Continue 继续；不无限 drain cursor。API/面板保持 lazy，不能进入 startup chunk 破坏既有预算。

## Export 与归档成员交付

全部保留版本搜索与保存搜索都可携带已接受的 `exportJobId`，刷新按原作业重新鉴权读取。导出或提取成员期间关闭面板，在同一登录和原选择中重新打开时继续等待或读取已收到的作业回执；已接受的导出回执在同一页面会话中保留，重复关闭及重新打开均重新读取原作业。用户可在已知作业中明确选择新建导出，再确认创建；不会自动重发创建。回执、待定请求与选择仅保存在当前页面内存中，不能跨登录会话复用。

`GET /asset-exports/{id}` 在原作业所有者校验下接受单个 `include_refs=true|false`。仅显式请求 `true` 时，逐项 `ref` 返回作业冻结的 `recovery_point_id` 和 `entry_id`。创建、取消及默认查询保持原格式。旧服务拒绝扩展参数时可原作业、原游标重读一次，缺失来源时只显示导出项标识并说明限制。文件名仅从当前有权查看且两个标识都匹配的选择项取得，禁止按序号推断，禁止添加路径、凭据、原始错误或 Provider 定位信息。部分结果须标明归档不完整、具体跳过和失败项、闭合原因及处理建议，翻页不得跨作业或会话合并。

导出及归档成员创建结果不明时不重发创建。新导出请求结果不明时，即使通过历史记录或重新加载读取到先前作业，也不能将该先前作业当作新请求的结果或解除不明状态；同一页面内按原选择重新打开仍须保留该状态。关闭面板或离开页面不代表取消作业，只有用户明确取消已知作业才请求取消。下载沿用[内容交付](backup-content-delivery.md)的浏览器交付边界。

Export 管理自己的持久任务、attempt/fence、加密产物、quota 和交付账本，不混入 backup_asset content grant 的资源 tuple。签发必须冻结 exact ready artifact、recorded KEK/job DEK envelope、attempt fence digest、session/cookie/action/path/subject；坏 metadata/伪造 fence 在账本副作用前拒绝。归档成员冻结 exact Derived tuple，独立 ledger 且 Range none，不能夹带 Export tuple，反之亦然。

创建 Export 和签发下载票据分别要求 `asset.export_create` 和 `asset.export_download` proof，均须绑定当前请求的有效主登录会话并检查该会话未撤销；下载票据使用同一会话绑定。归档成员的 `asset.download` 合同不变。

Restic 普通文件冻结 Catalog 中的 weak 指纹。读取时必须同时核对仓库身份、精确快照及实时文件版本。旧代次缺失文件指纹时需等待目录重新核验，不能由导出端补造。

冻结选择保留 Catalog 的原始 entry fingerprint：仅 `none` 强度的 directory、symlink、hardlink、special、unknown 可为空；普通文件及 strong/weak 必须非空。原值参与 canonical digest 和后续重验，空值变为非空同样属于漂移。非文件继续按现有归档策略处理，不打开 Provider 内容读取。

源的 MIME 元数据允许为空，AttemptBroker 保留原值，不据此判定 source drift；Export 仍核对冻结 MIME、大小及 source/entry fingerprint。空文件只做 stat 与重验，不进行顺序内容读取，也不把零字节 stat reservation 记作内容读取。

Export 输入 session 以冻结的任务绝对期限为上限；每次读取仍在持久预算事务中核对当前 attempt、item 和未过期租约。续租后的活读取不会仅因原 reader reservation 的旧到期时间被回收；其真实关闭照常结算，失权或到期后按保守账本回收。过期 Worker 配额扫描只选择 running/sealing 任务；选取后按配额桶、任务、attempt 和配对 reservation 的锁顺序重验，合法取消及已完成或正在进行的生命周期收束交给生命周期，完整一致且已续租至扫描截止时间之后的配对不被回收，损坏或无法证明归属的配对仍报围栏错误。ready 发布已释放 Worker 配额，后续取消或清理须核对同一 attempt 的已释放配对记录，不能再次释放。

- item 转换由实际 Worker、Checkpoint 与持久快照重验共同校验条目类型、spool 和字节证据；非文件可直接由 pending 进入 packed，普通文件 packed 必须具备同 attempt 的有效 read spool，read 后失败须有已确认的 pre-header 恢复。当前 attempt 的终态不能经普通 checkpoint 回退；合法 Claim 必须事务性重验任务、source authority、deadline、旧 attempt 租约及重试资格，创建新 attempt/fence 并重置当前 item／汇总投影，保留旧 item-attempt 历史。未到期 owner 的竞争 Claim 和接管后的旧 token 写入必须拒绝且不改写当前投影；调用方布尔值和 SQL 值域 CHECK 都不构成接管证明。

HEAD 在 metadata commit 前也重验 live proof/artifact/member binding，GET 在 reserve 后及每 chunk 前重验；漂移零字节交付并保守计 reservation。单 Range/If-Range、非法 multi/overflow range、bytes/count/in-flight 与并发 finalize CAS 保持精确。authenticated ciphertext tamper 失败关闭，不把损坏 bytes 交出。

撤销必须先关 grant 并 drain 活 read，再按生命周期毁 key 和 release source lease；key destruction 失败不能释放 source。unlink/purge 失败保留 store charge 并准确重试，不能把 released quota + 未删 ciphertext 当已清理。丢失密钥按 exact key version 撤销受影响任务并保留 lost 事实；可验证旧 KEK 的 ready artifact 在合法轮换后仍读取。

audit failure 使已发 grant 撤销后才返回 ticket 错误，read summary 有持久 retry；重启补账、保守 charge reserved request、拒绝 request replay。maintenance 只 flush terminal audit，不撤销仍活 delivery。runtime stop 先 terminalize active jobs，公平地处理有界 cleanup；单个失败不饿死后续任务，未证明清理不释放 quota。

## 存储运行时

入口在未显式指定各角色根时，分别检查 `/var/lib/xirang-asset-runtime/derived`、`/var/lib/xirang-asset-runtime/export` 是否为旧挂载点：存在则保留使用该挂载，否则分别使用 `/data/.xirang-asset-runtime/derived`、`/data/.xirang-asset-runtime/export`。挂载信息不可读取时不能假定旧挂载不存在。显式配置与 Settings 数据库覆盖仍遵守现有优先级。原 Compose 的 named volume 及其密文保留；独立 profile initializer 设置 `0700:10000:10000`，parser/updater 不能看到。

仅上述精确 `/data` 角色路径可作为相应私有根，不扩大到另一角色、父目录、子目录或其他 `/data` 路径；`/backup`、`/logs` 和 Provider source 仍不得作为私有根。Core 在预留前校验规范路径、私有目录及身份、来源路径和物理别名的分离，并检查是否缺失已有活动密文；不满足时失败关闭，不迁移、覆盖或丢弃旧内容。readiness 验实际配置/目录，不只是路径非空。

官方镜像将 Recovery 和 Export 的现有请求开关默认设为 `true`；CodeDefault、环境变量及数据库覆盖的优先级不变。全局备份资产 feature 默认值、库存和安全准入不变，不因镜像默认值绕过。

官方 All-in-One 镜像和端口不因内置 Worker 改变。现有安装按原镜像标签升级，不增加 Docker 参数、挂载、sidecar、密钥或手动签名包步骤；既有 feature 门禁、数据迁移和独立发布验收仍适用。

## 回归证据

沙箱回归逐项破坏 rootfs、capabilities、NNP、seccomp、tmpfs flags、Landlock、进程/资源/网络边界，证明缺能力时不 advertise、不执行；拒绝 caller executable/argv/env/codec/font/model/path/URL/config，验证源只能通过 grant。使用确实有子进程的 fixture 验证 cancel/timeout/fence-loss 终止整个进程组且清 workspace，不能仅断言父进程退出。

构建输入回归逐项改变 `cgo-builder`、`worker-runtime` 的 amd64/arm64 manifest 摘要，证明 toolchain/pipeline 指纹均推进；只改 Core runtime、supercronic 或存储/provenance 元数据时，证明 Worker 投影字节和指纹保持不变。覆盖投影与真实根 lock 漂移、缺失架构、重复/未知字段、非法摘要、v2 schema 以及无效输入在工具探测前失败关闭；保留安装后 APK 数据库和 world 文件的闭包覆盖、错误架构/旧 attestations/文件内容或权限漂移的拒绝证据。APK 离线取得与安装验证的成功，不能替代最终 Worker 的双架构运行时和签名闭包验证。

Updater 回归覆盖双向 socket/mount 隔离、精确 UID/GID/owner/mode、跨 PID namespace PID=0 的合法情况和错误身份在 receipt 解码前拒绝；覆盖 inbox/trust owner/mode、symlink/no-follow、非 canonical manifest、错误 Ed25519 签名、tar/file digest/大小/时间/路径/类型越界、stale expected fingerprint，以及 fsync/journal/pointer rename 各边界的中断与恢复。任何失败都不得激活未验证 bundle，parser 只读挂载不能改 store。API 测试拒绝 bundle/multipart/URL/path/raw manifest，privacy canary 覆盖全部禁止字段；Compose static/runtime gate 验 offline-only、无 DNS/egress、无 swap、各 volume 权限，不能以配置文本检查代替进程和文件系统行为证据。

双引擎 `TestProcessingBehavior*`、`TestArchiveMemberBehaviorPostgres`、迁移 000067、used-down/CHECK/FK/UTC；真实 DSN required，不 skip。fixture bool 用 Go bool，不用跨引擎 0/1；SQLite memory DSN 包含每次 open 序号，支持 `-count`。

`TestConcurrentAtomicProjectionRetriesCommitExactlyOnce` 在 pre-tx blob read 与 in-tx upload update 各注入一次 SQLite lock，race/repeat 证明仅一个 durable winner，无二次 publication。覆盖 work_key/quota/interest races、stale fence、takeover、manifest 全字段否定、Search revoke failure 保留 key/blob、secret/malware states、closed UI fallback。

Export/成员门禁覆盖实际 Worker artifact、full canonical binding drift、HEAD/GET/chunk revalidation、cross-tuple contamination、forged fence、hash/cookie/session/proof、Range/budget/CAS/tamper、审计失败/幂等/restart、真实 SIGKILL recovery、revoke/drain、key loss/rotation、purge failure 与 store charge、stop sweep 公平性。执行 `TestExportBehaviorPostgres` 时设置 `REQUIRE_POSTGRES_EXPORT_TEST=1`，与其他破坏性 DB fixture 串行。

backfill 覆盖 media-inapplicable 首页、sibling capability、admission denied 仍 expected、SecretClassify/failed/canceled/中途 cancel 重开；前端第八页仍 cursor 必停并可 Continue。volume 变更执行 Compose checker/self-test、`ASSET_WORKER_STATIC_ONLY=1 scripts/test-asset-worker.sh`，Compose 行为变更加 `scripts/test-core-compose.sh`。

后台队列回归须连到真实 RequestWork／interest／PullAttempt／Worker slot，覆盖跨调用及重启的持久小时预算、两个实际 Runtime 与独立 settings 实例的策略即时生效、同 key 一次收费、重试／取消替代、UTC／回拨、事务回滚、最后一个 Provider／capability 槽竞争、跨桶调度和生命周期释放。普通拒绝后 ExpectedDescriptors 保持 unproven。双引擎迁移覆盖精确来源回填、历史不补费、结构／种子／索引／guard 漂移失败关闭及实际 metadata／direct-down 竞争；升级／回退的数据和密钥边界见[运维恢复](../../admin/backup-recovery.md)。复用回归分别验证同 key 并发共用、精确已完成 publication 查询、真实 Sink 的跨点相同输出独立发布与来源授权、暂存／发布并存和最后引用清理、重激活及并发上传；两点共用输出 blob 不代表跨点省略处理。Round 25 的真实第二次上传唯一冲突保留为历史失败，后续真实 Sink 双发布验收承担修复证明，预置 source-local reference 不能替代。受控 source／projection 回调不外推远端 Provider 或 parser 验收。
