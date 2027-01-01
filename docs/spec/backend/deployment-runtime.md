# 部署运行时合同

本篇约束官方 Compose、All-in-One 镜像、Nginx 和入口进程。运维操作见[部署指南](../../deployment.md)，配置清单见[环境变量](../../env-vars.md)，发布与自动化见[维护者入口](../../maintainers/README.md)。

## 官方入口与配置

根 `docker-compose.yml` 是唯一官方生产 Compose。All-in-One 镜像为 `linnea7171/xirang:${IMAGE_TAG:-latest}`，内含 Core、受限 Worker 和初始扫描定义。`IMAGE_TAG` 是公共镜像选择变量，不增加 registry、namespace 或 image-name 分拆变量。可选本地独立 Worker 的构建标识不属于公共镜像选择。

公开 HTTP 端口映射 `10761:10761`。TLS 由外部反向代理/负载均衡器管理，镜像不提供证书挂载、HTTPS 监听或内置重定向。容器后端 `SERVER_ADDR=:3000`，Nginx 上游 `127.0.0.1:3000`；源码运行的默认值为 `:8080`，不承诺仅绑定回环地址。

官方 Nginx 直接提供 `/assets/` 下的打包资源，文件缺失时返回 404。前端页面路由继续使用 `index.html` 回退。

Compose 必须有 `.env`；部署从 `.env.deploy` 复制并填写。生产秘密为空由配置/初始化验证拒绝，首次管理员密码只在数据库尚无 admin 时需要。具体必填值、优先级和生效条件引用环境变量主文。

手动部署工作流的 checkout 引用遵循[Actions commit pin 规则](../../maintainers/automation.md#actions-与-ci)。
同版本附注 tag 到实际 commit 的 pin 修正及后续 v6.1.0 升级保留原部署行为与 Node runtime；
部署仍须显式触发工作流，合并该维护变更不执行部署。

官方镜像同时保留 `/usr/local/bin/xirang-recover-admin`，并提供独立
`/usr/local/bin/xirang-recover-account`。前者仅在零管理员时提升现有角色，后者只在全部
Core/worker 停止后选择重置原账户密码和/或第二因子；均不执行迁移或创建账户。
新工具无常驻进程或网络监听，`-h` 不读取配置或数据库；控制终端、状态查证、密钥保全
与受限重新绑定流程见[安全加固](../../admin/security.md#原账户密码或第二因子丢失)。

All-in-One 镜像在 `/usr/local/libexec/xirang/recovery-target/` 同时打包静态 Linux amd64 和 arm64 恢复工具，覆盖与 Core 架构不同的目标节点。Core 按目标架构选择制品，作业执行时通过现有 SSH/SFTP 会话上传并验证后运行。Compose 启动使用目标节点的 Docker Engine，Core 容器无需挂载 Docker socket。使用条件见[备份恢复操作](../../admin/backup-recovery.md#从恢复页开始)。

## 健康检查与进程生命周期

`/healthz` 只表示进程路由存活。`/readyz` 在 2 秒请求期限内检查数据库连接/Ping，数据库缺失、取连接失败或 Ping 失败返回 503，成功返回 200。它不证明所有外部节点、Provider、备份资产能力或可选 Worker 已可用。

Compose 与 Dockerfile 的健康检查均访问 `http://127.0.0.1:10761/readyz`，间隔 30 秒、timeout 5 秒、start period 15 秒、3 次重试。入口脚本启动 supercronic 后，从启动后端起按 Linux uptime 给内部 `:3000/readyz` 75 秒预算。单次 curl 上限为 3 秒与剩余预算的较小值，失败后间隔 1 秒。成功才启动 Nginx，关键进程提前退出或预算耗尽立即进入清理。挂载准备和退出清理不计入探测预算。分段日志只记录固定阶段、耗时、次数与结果。

Core 的 curl/libcurl `8.23.0-r0` 替换已不可安装的旧锁定，并显式更新
`brotli-libs=1.2.1-r0` 后，仍须验证上述内部启动等待、公开 readiness 路径及可选
Worker 组合启动。升级通过重建并替换整个
Core 镜像生效，不改变探针参数、Worker inventory 或数据库；回退旧镜像恢复旧依赖，
旧锁定源码可能无法重建，不能用修改探针或跳过扫描代替依赖修复。

amd64 和 arm64 的 Core 均安装 `sqlite=3.54.1-r2`，并从内置 Worker 安装事务取得
`sqlite-libs=3.54.1-r2`。独立 Worker 使用同一版本的运行库。验收时分别核对最终镜像
中的命令行工具和运行库，确认内置 Worker 安装后没有降级。该补丁不改变数据库文件位置
或迁移版本，也不会更新受管节点上的 SQLite。Worker 运行时清单变化后须更新配套签名制品。

Core 的 PostgreSQL client／`libpq` 与 Worker 的传递 `libpq` 从 `18.6-r0` 升级到
`18.7-r0`，修复原双架构镜像扫描报告的 HIGH 漏洞。Worker 不新增 `libpq` 显式
root；采用同一次原生采集的完整八事务，其他包版本、固定基础镜像、安装器与可信根
保持不变。生成的 Worker APK 投影编译进程序，自动推进 toolchain／pipeline 指纹；
旧二进制、闭包或签名 receipt 不能作为新输入的证明。

制品须同源重建 Core／Worker，重新生成架构匹配的最终闭包、attestations 和适用的授权签名 bundle／proof。使用独立 profile 的部署须配套切换其 Worker 与签名制品；官方内置路径随镜像标签整体更新。保全数据库、匹配密钥、配置与备份副本；跨数据合同迁移仍按原排空和恢复规则执行。输入锁不会修补已启动进程或外部 PostgreSQL 服务。不新增运行时配置或 schema migration；备份资产全局开关及独立 profile 默认值不变。回退须恢复匹配旧版本并遵守数据库降级限制，旧镜像会恢复上述漏洞；输入采集、CI 临时签名 fixture 和最终 CI 分别取证，均不表示生产部署。

镜像将 `SIGTERM` 交给 PID 1 的入口脚本，由脚本转发给各服务。Core 停止接单并排空 HTTP 请求后，先通知后台循环退出，再逆序等待它们结束。任务管理器先于备份资产运行时关闭，期间保留恢复服务和消息中心。空闲循环不应耗尽共享的 30 秒关闭宽限期。Docker 的停止宽限期仍由运行环境决定，超时后可能强制终止。升级前仍须按下述规则排空任务。

后端、supercronic、Nginx 任一关键子进程退出，容器退出并向其他子进程发 TERM 后等待，避免只剩 Nginx 对外提供 502。默认入口以 root 启动 supervisor，Core 及定时器使用 UID/GID `10000:10000`；内置 Worker 使用 `10003:10003`。入口仍可先修复 bind mount 权限，挂载权限应在部署验证中实际检查。内置 Worker 无法安全启动时 Core 继续运行，健康探针不证明处理可用。

本地推送前门禁及 CI 的 Core、Worker 镜像自测均运行 `sh scripts/test-core-readiness.sh`，覆盖慢启动、探测超时及关键进程提前退出。另有 `scripts/test-core-compose.sh` 及其自测、`internal/api/router_test.go` 中 readyz 的健康/数据库关闭/nil DB 案例。Compose 渲染在临时环境使用示例 env，不能覆盖操作者现有 `.env`。

数据库迁移和恢复不是普通 Core 重启：先停止并排空旧版 Core、scheduler、executor、collector、notification worker 及独立 writer，确认没有旧连接后再由新版本迁移、最后启动新 worker；旧/新二进制不得混写同一数据库或投递状态。SQLite 数据库恢复必须离线，PostgreSQL 恢复必须由 DBA/运维手动 stop/drain 应用连接。不可逆退役迁移失败时按[部署指南](../../deployment.md#回滚与灾难恢复)恢复升级前数据库、匹配旧版二进制和原密钥，不执行 down 或手改迁移元数据。

## 持久化与日志

| 存储 | 用途及约束 |
| --- | --- |
| `./data:/data` | SQLite 及应用数据，包括默认 known_hosts；无对应旧挂载时亦保存各角色私有 Derived／Export 密文 |
| `./backups:/backup` | 数据库备份；不等价于全部远程备份源或恢复点 |
| `./logs:/logs` | 应用与 Nginx 文件日志 |
| 既有 derived/export named volumes | 对应旧挂载存在时继续保存各角色密文；容器替换时保留，归领域生命周期管理 |
| updater/worker runtime named volumes | 分隔的私有 socket 运行时，不能当业务备份目录 |
| `/var/cache/xirang/asset-content` | 独立、非持久化的认证内容缓存，不声明为 volume |

入口在未显式指定根时分别检查两个旧挂载；有对应挂载则继续使用，无挂载则使用 `/data/.xirang-asset-runtime/derived` 或 `/data/.xirang-asset-runtime/export`。Core 校验角色路径、来源及物理别名分离和已有活动密文，不安全时失败关闭；不得删除已有卷或把缺失密文视为空存储。详细边界见[处理与导出合同](../domains/backup-processing-export.md)，缓存根身份校验见[内容交付合同](../domains/backup-content-delivery.md)。

`backup_assets.enabled` 代码默认请求启用，Settings 数据库覆盖优先于环境变量和代码默认值；既有显式 `false` 保持关闭。库存、配置及安全检查决定实际可用能力，无法证明安全的历史备份保留清理即使在全局功能关闭时也须暂停并告警。官方镜像的 `BACKUP_ASSETS_RECOVERY_ENABLED` 和 `BACKUP_ASSETS_EXPORT_ENABLED` 环境默认均为 `true`；这些默认请求值不替代库存就绪、恢复授权或安全证据。

All-in-One 镜像默认写 `/logs/xirang.log` 并启用 Core 文件轮转。Compose 的 Docker `json-file` 按 `max-size=10m`、`max-file=3` 轮转 stdout/stderr；Nginx 文件日志仍由宿主机轮转。Core 文件上限、兼容开关和故障行为见[日志合同](logging-guidelines.md)及[部署指南](../../deployment.md#轮转宿主机日志文件)。

## 数据库快照与 cron 产物观测

Web `POST /api/v1/system/backup-db` 仅以 SQLite `VACUUM INTO` 生成数据库快照，
按 `DB_BACKUP_MAX_COUNT` 保留数量；列表失败、空列表和 PostgreSQL 的 501 不得
混为同一状态。创建成功后的列表刷新失败不撤销已创建事实。外部配置、当前与历史
加密密钥、known_hosts 及远端数据必须另行保全，恢复只走现有离线运维流程。

### 数据库文件来源与下载列表

`GET /api/v1/system/backups?source=web|cron` 保持 admin-only，省略 `source`
仍为 `web`；显式空值、重复或未知来源返回 400 `BACKUP_REQUEST_INVALID`。
Web 来源沿用 `DB_BACKUP_DIR`，未配置时取 `SQLITE_PATH`（默认
`./xirang.db`）同目录的 `backups`，同时要求现有 SQLite 运行时开关和实际
GORM dialect 都为 SQLite。cron 来源只取 trim 后的 `CRON_DB_BACKUP_DIR`，
以实际 dialect 选择 SQLite 或 PostgreSQL，不搜索备用目录、不接受客户端路径或引擎。
同一可信目录可以容纳两个命名空间，但二者的列表不混用。

Web 下载准入只接受 `xirang-YYYYMMDD-HHMMSS.db` 或带 1–64 位 ASCII
字母、数字、下划线、短横线后缀的同名格式，时间戳必须可解析；原 Web 保留清理
规则不变。普通非空 `.db` 的旧可见性保留，非受管名称只显示为 `unmanaged`，
不能据此读取内容。cron 只列当前引擎严格受管命名的普通文件，不依赖 job receipt，
不混入另一引擎、临时文件、符号链接或特殊文件。

响应仍为 `data` 数组，保留 `filename,size,created_at,sha256`，增加
`source,engine,downloadable,unavailable_reason,packaged_size`。
`created_at` 仍是文件 mtime，并非创建时间。不可用原因闭合为
`""|unmanaged|incomplete|unsafe|too_large`；缺少或非法 sidecar、空受管数据
为 `incomplete`。`packaged_size` 是可计算的 tar 字节数，否则为 0。
`downloadable=true` 仅表示可尝试下载，不证明内容校验、文件保留或恢复成功；
数据上限为 4 GiB，超限行仍可见但不可下载。两来源按文件名降序排列。

配置根固定为规范绝对路径，拒绝最终根符号链接并核对打开前、打开后及当前身份。
受信任配置的祖先目录沿用 cron 语义，不承诺抵御能任意修改部署目录的本机主体。
文件对通过 rooted、非阻塞、禁止跟随链接的打开及描述符身份/大小/mtime 核对固定；
成功固定后保留原数据描述符，不按路径寻找替代物，清理 unlink 不改变所读对象。
每批扫描 256 项，最多 4096 个原始目录项、每个 sidecar 4096 字节、累计 sidecar
读取 4 MiB（非法候选也计预算）。全局预算耗尽返回 503
`BACKUP_SCAN_LIMIT_EXCEEDED`，不返回伪完整部分列表；消失项可略过，读取目录失败
不能当空列表。已配置目录不存在时返回空数组，其他目录错误为 503
`BACKUP_DIRECTORY_UNAVAILABLE`。Web 不支持或未知 dialect 为 501
`BACKUP_SOURCE_UNSUPPORTED`，cron 未配置为 409 `BACKUP_SOURCE_NOT_CONFIGURED`。
安全错误码位于 `data.error_code`，消息不包含路径或原始异常。

新 `backup-db.sh` checksum 记录使用产物 basename，数据库文件和
`BACKUP_FILE`/receipt 路径保持原义。下载专用 parser 对 cron 旧记录容忍相对、
非规范或其他挂载位置标签，但要求单记录、无 NUL/反斜线/尾随分隔符且清理后的
basename 精确相等；标签只用于比较，绝不作为访问路径。Web 只接受 basename
或固定根下规范绝对路径。下载必须另做真实内容 hash；既有 cron 观察器不扩大
旧格式准入，下载校验不回写 job、新鲜度或 `content_verified` 事实。

### 经校验的有界 tar 下载

`GET /api/v1/system/backups/:source/:filename/download` 先通过主认证、admin、
专用 step-up 和系统 grant，再打开备份内容。授权合同见
[凭据与访问](../domains/credentials-access.md#临时凭据授权与终端)。
请求必须携带单个强 `If-Match: "<64 位小写 hex digest>"`，缺少为 428
`BACKUP_PRECONDITION_REQUIRED`，非法为 400 `BACKUP_REQUEST_INVALID`，
与重新固定的 sidecar 不同为 412 `BACKUP_CHANGED`。路径段不二次解码，
不接受路径分隔符、点段、NUL、百分号或编码残留；不接受 Range/续传
（400 `BACKUP_RANGE_UNSUPPORTED`）。令牌、proof、grant 不进入 URL/query。

单 Core 的两个来源共享两个非排队下载许可，容量满立即 429
`BACKUP_DOWNLOAD_BUSY`、`Retry-After: 5`。数据最多 4 GiB，超限为 413
`BACKUP_TOO_LARGE`。总预算从认证前开始计十分钟，准备阶段最多 120 秒，
最终期限取总预算、原主会话及最初所选 grant 到期中的最早值。
准备超时但总预算有余额时以最多五秒错误写窗口返回 504
`BACKUP_PREPARE_TIMEOUT`；总期限已尽或响应已提交只能中止，不补 JSON。
原客户端取消不再写错误响应。无法设置底层 transport deadline 时返回 503，
不进入认证或文件处理；保持 server 全局 30 秒 WriteTimeout 不变。

准备阶段按初始大小，以最多 32 KiB 的取消感知读取做第一遍 SHA256、额外尾字节及
描述符 Stat 校验，再 rewind 同一 FD。不存在为 404 `BACKUP_NOT_FOUND`；
不完整/不安全为 409 `BACKUP_NOT_READY`，内容不符为 409
`BACKUP_INTEGRITY_FAILED`，存储或无法确认授权为安全 503。
发头前、传输中距离上次校验至少五秒及 tar 结束前重新核对原主会话和固定 grant ID，
每次最多 500ms；不以后来新 grant 替换，不写回过期状态。proof 新鲜度是准入条件，
不是传输租约，不在发送前重新要求它仍剩 300 秒。

响应为不压缩 `application/x-tar`，attachment 名为 `<source>-<原文件名>.tar`，
携带精确 `Content-Length`、强 digest `ETag`、`Cache-Control: private, no-store`、
`X-Content-Type-Options: nosniff`、`X-Accel-Buffering: no`。
CORS 允许 `If-Match`，暴露 `Content-Disposition` 和 `ETag`。
USTAR 只含原 basename 数据与 `<basename>.sha256`，普通文件 mode 0600、
uid/gid 0、空 uname/gname、Unix epoch mtime，无路径和扩展元数据。
checksum 文本为 `<lowercase digest>  <basename>\n`；
tar 总长度为 `2560 + ceil(dataSize/512)*512`。

第二遍仍从原 FD 读取固定大小并 hash，每次至多 32 KiB 写刷新
`min(now+30秒,绝对期限)`。只有流出 hash、Stat、context、session 和原 grant
均有效才发送 checksum 与 tar 结尾；不 defer tar.Close。结束后显式剥离 Gin
writer，再执行可观察错误的底层 Flush，全部描述符关闭及 flush 完成后才释放许可。
失败或取消记录一次结果，metadata 仅为来源、引擎、受管 basename、size、
sent_bytes、固定 stage/reason_code 与 grant_id，不含原始错误、路径、请求头或草稿。
服务端成功仅证明写入及可观察 flush 成功，不证明客户端收到、落盘或恢复成功；
已发字节不能撤回，结尾后的 flush 失败也不承诺撤回。

准入真正拒绝记录 `blocked`；基础设施不可用记录 `failure/admission`：
proof 存储故障与缺 session binding 使用 `authorization_unavailable`，
缺下载预算使用 `budget_unavailable`。准备预算耗尽仍由预算层返回可写的
504 `BACKUP_PREPARE_TIMEOUT` 并记录 failure，不误分类成 proof 无效或成功。

R14 备份列表/子路径及精确 grant 创建路径使用局部 recovery：入口即禁止缓存，
`http.ErrAbortHandler` 原样传至 net/http，其他已提交响应的 panic 也转换为流中止；
不调用 Gin request dump、不记录 panic 内容或 proof。普通路由仍使用原 Gin recovery。
本路径不套 ETag/gzip 或整包缓冲中间件。

官方 Nginx 仅为 `^/api/v1/system/backups/(web|cron)/[^/]+/download$`
配置独立 location，沿用普通 API 的 Host/真实 IP/转发 IP/协议策略，
使用 HTTP/1.1 上游，禁用 response/request buffering、proxy cache、临时文件和 gzip；
`proxy_read_timeout 660s`、`proxy_send_timeout 30s`、`send_timeout 30s`。
660 秒只容纳准备期无响应字节，不延长后端总预算；直连 Core 成功不能替代
真实代理长下载与取消验收。

### cron 产物观察

独立 admin-only `GET /api/v1/system/cron-backup-status` 不继承 Web 的 SQLite 限制。
以实际 DB dialect 选择 `xirang-sqlite-*.db` 或 `xirang-postgres-*.dump`；
`CRON_DB_BACKUP_DIR` 默认空，All-in-One 显式 `/backup/db`，目录是容器内路径。
`CRON_DB_BACKUP_MAX_AGE_HOURS` 默认 26、正整数 1–8760；非法配置作为响应状态呈现，
不令启动失败。接口不创建目录、不执行调度、不写状态、不校验整个数据库内容。

响应状态为 `not_configured`、`invalid_configuration`、`directory_unreadable`、
`no_complete_backup`、`scan_limit_exceeded`、`clock_anomaly`、`stale`、`fresh`。
`engine` 正常为 `sqlite` 或 `postgres`；仅无法识别运行时引擎的
`invalid_configuration` 响应使用空值，不能伪称受支持引擎。
固定证据字段为 `evidence=artifact_pair`、`time_source=mtime`、
`content_verified=false`；时间是 RFC3339 UTC。只在有完整产物对时提供最新时间与
产物名，以数据库/校验文件较晚的 mtime 作为发布时间。任一合格对未来 mtime
返回时钟异常；否则 age ≤ 阈值才为 fresh。目录存在不证明 cron 已启用，
这些顶层产物字段不提供最近尝试、作业成功、调度时区或恢复成功声明。

扫描以 `os.OpenRoot` 约束，配置根符号链接无效，产物/校验文件必须非空普通文件；
Lstat、打开后 SameFile 及读取后身份/大小/mtime 核对拒绝替换或变化。
目录最多 4096 项、每个校验文件最多 4096 字节、总校验读取最多 4 MiB；
超限不得从部分结果宣称 fresh。校验文本恰好一条 SHA256 记录，名称仅接受对应
basename 或配置目录下规范绝对路径，只作相等性验证，绝不据此打开文件。
cron 每日备份、mtime 30 天清理与 Web 数量限制保持独立，详见[部署指南](../../deployment.md#手动备份与恢复)。

### cron 作业执行记录

同一响应必含独立 `job` 对象，固定 `evidence=job_record`，包含 `status`、
`checked_at`、`max_age_seconds`，以及可选的安全 `latest_attempt`、`last_success`。
作业与产物证据不能相互覆盖：成功记录可以与产物缺失同时存在，旧的完整产物也不能
掩盖最近失败。管理面不提供执行或重试 cron 的动作，读取不创建告警。

`CRON_DB_BACKUP_STATE_DIR` 默认空（未接入），官方镜像显式设为
`/backup/.cron-db-state`；它不改写产物目录或官方 cron 的 `/backup/db` 输出位置。
以实际引擎划分 `sqlite/`、`postgres/`，目录 0700、永久锁文件和状态文件 0600。
只允许具有可靠本机 Linux flock、rename、fsync 语义的持久文件系统，不承诺 NFS
或多个独立本地卷的分布式互斥。Core 以实际 DB dialect 观察，runner 使用 `DB_TYPE`。

`xirang-cron-db-backup init` 固定首次初始化时间与源身份；容器重启不刷新宽限。
entrypoint 在 supercronic 启动前以相同非 root 身份初始化，失败仅输出固定警告，
继续启动 Core；`run` 无法提交 running 记录时不启动脚本。每日 cron 调用 runner，
30 天产物清理独立进行；手工 `backup-db.sh` 不产生 cron 作业记录。

运行器持有整个执行期的 `run.lock`，子进程继承锁描述符。重复运行退出 75，
不制造尝试；TERM/INT 转发到进程组，5 秒后升级 KILL。发送组信号期间保留未回收的
直接子进程身份，避免 PID/进程组编号复用；僵尸不算活跃执行者。取消后只有确认组已
停止并重新取得独立打开的 run.lock，才发布终态；继承锁仍被占用或无法确认时保留
running，由后续观察推导状态。取消与完成竞态仍以合法 receipt 加零退出为成功条件。
`state.lock` 保护状态提交及后台一致性决策，API 获取至多等待 100ms，后台观察至多
1s；运行器最终发布等待至多 10s，覆盖后台锁内数据库操作的 5s 期限。底层 I/O 仍依赖
本机文件系统，正常备份不新增总执行期限。观察时钟在锁内读完状态后采样，避免把
等待期间刚提交的记录误报为未来时间。
状态版本 1，单对象 UTF-8 JSON 上限 16KiB，拒绝重复键、未知字段、尾随对象、
符号链接、特殊文件、错误引擎、非法关联及路径注入。

`job.status` 为 `not_configured`、`invalid_configuration`、`not_initialized`、
`state_unavailable`、`state_invalid`、`clock_anomaly`、`never_run`、`running`、
`overdue_running`、`interrupted`、`failed`、`success` 或 `stale`。
未来/倒序时间不视为成功；running 且锁仍被占用才表示执行中，超期为
overdue_running；锁已释放但没有完成记录则只读推导 interrupted，不伪造终止时间。
持久 interrupted 只记检测时间和 `process_interrupted`，不承诺备份没有发生。
失败码闭合为 `backup_failed`、`backup_start_failed`、`result_invalid`、
`process_interrupted`，不记录命令、DSN、密码、原始输出或错误路径。

脚本在原有最终 SHA256 复核及输出后，仅在内部环境
`XIRANG_BACKUP_RECEIPT_FD=3` 时写 basename receipt；未设置时离线操作保持原义。
只有合法 receipt 与子进程零退出同时成立才写 success，并更新 last_success；
新的 running、失败或中断保留旧 last_success。成功记录表示脚本完成证据，
不等于 PostgreSQL 恢复验收、产物当前仍存在或完整灾备恢复。

状态以同目录临时文件、文件 Sync、原子 Rename 和目录 Sync 发布。运行器只有全部
成功才确认成功；失败输出 `state_publish_failed` 并非零退出，不删除已验证产物。
**Rename 已成功而目录 Sync 失败时，发布结果不确定**：随后仍可能读到完整成功记录，
并据此恢复告警；该记录不能证明原 runner 最后一次持久化确认成功。不能承诺在故障
介质上保存失败事实，也不以回滚文件或重建状态掩盖不确定结果。
损坏状态不自动覆盖或重置身份；运维须保全现场并从匹配的私有状态备份恢复。

<a id="内容网关与可选-worker"></a>
## 内容网关与 Worker

资产内容精确路由与形状兜底路由的顺序、Range、buffering、75 秒网关上限、独立脱敏日志和转发头安全全部归[内容交付合同](../domains/backup-content-delivery.md)，改动 Nginx 时运行 `check-asset-content-nginx.sh` 及变异自测，并以实际渲染模板验证。应用授权和更短 deadline 仍是最终边界。

官方镜像内置 Worker 使用独立身份、私有继承通道、Landlock 与 seccomp。镜像闭包、病毒库自动更新、`/dev/shm` tmpfs、内核隔离等前提及宿主 swap 策略见[处理与导出合同](../domains/backup-processing-export.md)。扫描定义失效时拒绝依赖它的处理，Core 保持可用。已有安装按原标签升级流程替换整个镜像，不需要额外 Docker 参数、挂载、sidecar、密钥或签名包操作。现有备份资产和恢复准入仍生效。独立 Worker profile 仍仅供本地构建验证。Compose 改动须通过 `check-compose-config.sh` 及自测。涉及独立 Worker 的静态检查使用 `ASSET_WORKER_STATIC_ONLY=1 scripts/test-asset-worker.sh`，静态通过不代表实际沙箱或容器验收完成。

依赖固定、镜像发布、版本来源与部署文档同步归维护者主文。[Go 工具链升级](../../maintainers/automation.md#go-工具链升级)须同时覆盖模块声明、Core/Worker/supercronic 构建和 Worker 指纹，保持 CGO 与运行镜像的 libc 兼容。Alpine 软件源移除已锁定版本时，按[镜像构建依赖](../../maintainers/automation.md#镜像构建依赖)核对两个架构的可安装版本；包解析错误中出现的基础镜像已安装旧版本不是降级依据，安全修复库仍须保留精确锁定。修改镜像/配置后按贡献指南执行对应 backend、frontend、YAML、Nginx、文档及 CI 门禁；本篇不以文档检查代替真实容器运行证据。

独立 Worker 通过本地 Unix 套接字拉取任务收到 `503 temporarily_unavailable` 时，按已有退避间隔以原实例和原能力重新握手，成功后才恢复拉取。Core 正常重启后可由此恢复已排空的能力。拉取限流和连接中断沿用拉取退避。身份拒绝、隔离和无效请求仍会终止会话，握手时返回的暂不可用状态仍会重试。此规则不适用于远端 mTLS 实例替换，也不代替新签名包激活后的 Worker 重启。

下列依赖更新中的闭包和签名包是制品构建及独立 profile 的要求；官方内置路径由镜像携带配套制品，不要求部署者另行重建或导入。既有跨数据合同迁移、备份和恢复门禁不因此改变。

同一角色可按[分架构固定版本](../../maintainers/automation.md#分架构固定版本)显式记录不同平台的精确系统包版本。
安装前按目标平台核对 roots，运行时按本机版本检查，两个架构共用包含双方内容身份的工具链指纹。
平台差异不免除任一架构的原生测试、签名、断网重放、安装后扫描及产品镜像扫描。

共享加密库补丁不改变 BuilderBase 或运行接口，但必须同步两个镜像与生产工具链 inventory；工具链和 pipeline 指纹按新 inventory 派生。两架构运行时闭包及签名运行包须按新源码重新生成，并保持 Core/Worker 一致，不能手改摘要或把旧闭包声明为新包版本。

Alpine 3.24 的 CGO 和 supercronic 构建阶段、Alpine 3.23 的 Core 和 Worker 运行阶段均固定
`libcrypto3=3.5.10-r0` 与 `libssl3=3.5.10-r0`，修复 CVE-2026-107494 和 CVE-2026-124709。
换版前保全数据库、配置、匹配密钥和备份，排空旧进程在途工作。启用了 Worker 的环境须更新
同源 Core／Worker、两架构最终闭包及授权签名 bundle 和 proof。此次无需新增配置或数据库迁移。
回退须恢复版本匹配的镜像及制品，旧镜像会恢复上述漏洞。

Core 的 `tzdata` 锁定更新仅影响 All-in-One 时区数据库；Worker 未安装独立
tzdata 包，不因此改变工具链 inventory。更新后须重新构建 Core，并复核受规则
变化地区的本地调度时间；既有 UTC 时刻不做数据迁移。

Core 与 Worker 此前将 Expat 更新至 `libexpat=2.10.0-r0`，修复
`2.9.0-r0` 的 CVE-2026-117610／CVE-2026-118370。Worker 将原有传递依赖纳入
生产工具链 inventory；工具链及 pipeline 指纹按新 inventory 和真实 APK manifest
派生。留存事务中的 supercronic-builder 同步更新其传递 Expat；基础镜像、其他
安装包、安装器与可信密钥保持不变。两架构输入须验签、断网重放并通过安装后扫描，
最终 Core／Worker 镜像继续独立验证构建、扫描、闭包、签名运行包和就绪路径。
排空旧 Worker 在途处理后配套更新 Core／Worker 与制品；不得沿用旧闭包或证明。
不新增配置或数据迁移，回退旧镜像及配套制品会恢复上述漏洞。

新一轮 Alpine 运行时刷新将 Core 显式锁定的 libxml2 更新为 `2.13.9-r2`，并将 Worker 两架构的传递 libxml2 更新到相同版本。Core／Worker 同步锁定 `libcrypto3`、`libssl3` 为 `3.5.9-r1`，Expat 为 `2.11.0-r0`，Worker 锁定 `zstd=1.6.0-r1`。完整 APK 投影和版本库存随程序编译。启用 Worker 的部署须排空旧处理并配套更新同源 Core／Worker、双架构闭包及授权签名制品。该轮依赖刷新不新增配置或迁移。回退旧制品会恢复旧 libxml2 的已知暴露面。

Core 的 c-ares 直接锁定从软件源已不可安装的 `1.34.8-r0` 更新为 `1.34.9-r0`，
保留基础镜像 digest 和其他包锁定。新版本包含上游 DNS 应答校验与内存安全修复；
不以基础镜像已安装的旧版本替代安全锁定。此修复不新增 Worker 显式依赖或修改
其生产工具链 inventory；须验证 Core 双架构构建、扫描和就绪路径，以及 Worker
配置下的配套 Core。修复从重建并替换 Core 镜像后生效，不新增配置或 schema migration。

Core 与 Worker 的 CGO 构建阶段将 `musl-dev` 从已不可安装的 `1.2.6-r2`
锁定到 `1.2.6-r3`，共享生产 inventory 同步更新；Go 与基础镜像 digest 不变，
不扩大为运行镜像 libc 升级。构建包也参与工具链及 pipeline 指纹，须按同一源码
重建 Core/Worker 并重新生成各目标架构的闭包、签名运行包及 proof，保留 CGO
产物在实际运行镜像中的加载与就绪验收。无新增配置或 schema migration；
切换前排空旧 Worker 在途处理，回退使用配套旧镜像及制品，不手改指纹或沿用旧证明。

Core 与 Worker 的 Alpine 3.24 构建阶段（`cgo-builder`、`supercronic-builder`）显式锁定 `musl=1.2.6-r3`、`musl-utils=1.2.6-r3`、`zlib=1.4-r0`，Alpine 3.23 运行阶段（`core-runtime`、`worker-runtime`）显式锁定 `musl=1.2.5-r24`、`musl-utils=1.2.5-r24`、`zlib=1.4-r0`，Core 同步更新 `openssh-client-default=10.2_p1-r1` 与 `tzdata=2026f-r0`，Worker 同步更新 `font-noto=2026.11.01-r0`，修复基础镜像与旧归档中的 `musl`（CVE-2026-107891）、`openssh`（CVE-2026-119709）及 `zlib`（CVE-2026-22184、CVE-2026-27171、CVE-2026-85091）高危漏洞并替换软件源已移除的旧包版本。共享生产工具链 inventory 按构建与运行角色分别绑定各自显式包版本及四项 APK 输入摘要，推进工具链与 pipeline 指纹；须排空在途任务后同源重建 Core／Worker 并更新双架构闭包、签名 bundle 与 proof。无新增配置或 schema migration，回退旧镜像及配套制品会恢复上述漏洞风险。

Core 的 Rsync 从 `3.5.0-r0` 更新为 `3.5.2-r1`，修复 `CVE-2026-119741`；同次原生完整采集将 Worker 传递 `glib` 从 `2.86.3-r0` 更新为 `2.86.5-r0`，其他包、基础镜像、安装器及可信密钥保持。生成的完整 APK 投影推进 toolchain／pipeline 指纹，不新增 glib 显式 root，也不把其传递更新另称为已证实的漏洞修复。须重新构建并配套切换 Core／Worker、两架构最终闭包、attestations、签名 bundle 和 proof，先保全数据库、匹配密钥、配置和备份并排空旧 Core／Worker 在途工作；输入锁不修复已启动进程或外部节点。仍须独立验证最终镜像扫描、Core readiness 和 Worker 配套运行，CI 生成的临时签名 fixture 不代表生产签名包。无新增 API、配置或 schema migration，回退旧 Core 会恢复已知漏洞，Worker 回退须恢复匹配镜像及制品；既有降级限制不变。

[双架构开发输入基线](../../maintainers/automation.md#双架构开发输入基线)中，`busybox`、`busybox-binsh` 和 `ssl_client` 在 amd64 和 arm64 上按 Alpine 分支统一固定。Alpine 3.23 使用 `1.37.0-r34`，Alpine 3.24 的两个 Go 构建角色使用 `1.37.0-r35`。arm64 共享 CGO 构建输入投影变化会更新 Worker 与 pipeline 的共同指纹。换版和回退须配套替换同源 Core／Worker、各架构最终闭包及授权签名制品。含 `development_only` 的锁禁止正式发行。
