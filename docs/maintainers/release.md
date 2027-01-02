# 发布手册

## 0.87.1 依赖更新

[0.87.1 发行说明](../../CHANGELOG.md#0871-2027-01-01)覆盖发布自动化（#871）、Go 模块（#874）、控制台运行依赖（#872）和开发测试依赖（#877）。核对发行 PR 分隔线内的正文与已提交版本节一致。保留 0.87.0 的历史版本节及其跨版升级限制。

从 0.87.0 切换时沿用迁移 111。按同一源码核对 Core、内置控制台和两种架构的 Worker 制品。换版后确认控制台已加载新版资源、Worker 注册正常，并按实际使用的数据库和对象存储核对连接与读写。回退到 0.87.0 时成套恢复旧制品，保持数据库版本不变。

维护前端时按锁文件运行 `npm ci`，重启开发与测试进程，使用配套的 Playwright 浏览器。按[依赖维护说明](automation.md)核对 TypeScript ESLint 及本地 typescript-estree 8.79.0 归档，保留 minimatch 11.0.31 精确锁定。

## 0.87.0 应用备份与恢复

[0.87.0 发行说明](../../CHANGELOG.md#0870-2027-01-01)包含应用备份与恢复、受管镜像与扫描、升级与回退三节。核对发行 PR 分隔线内的正文和正式发行说明与已提交版本节一致。保留单机默认、双机网络前提、业务验证边界及后续备份限制。只有符合条件的完整受管组合点支持分机恢复。受管镜像副本的累计扫描上限为 2 GiB，单个输入和解包文件仍限 1 GiB。

本版[双架构构建输入](automation.md#双架构开发输入基线)将 Core 的 `sqlite` 和 Core、Worker 的 `sqlite-libs` 升至 `3.54.1-r2`。Worker 工具链指纹随运行库清单更新。按同一发行源码生成并签署两个架构的闭包和运行包，核对内置与独立 Worker，不能沿用旧指纹的制品。回退须恢复匹配的整套镜像和签名制品，旧镜像也会恢复旧版 SQLite 依赖。

### 换版前

1. 从迁移 109 升级时，先停止接单，排空备份、恢复、处理、清理和通知，核清未确认的写入。停止旧 Core、独立 Worker、调度和其他写入进程。PostgreSQL 另核对活动会话，确认所有写入者均已退出。
2. 校验停写后的一致数据库副本、配置、当前及适用的历史密钥、独立备份树和匹配旧版制品。在隔离环境用旧版实际恢复并核对解密、任务和备份资产。演练环境不得连接生产数据库、仓库写入端或通知渠道。
3. 运行中的 [Manual Deploy](../../.github/workflows/deploy.yml) 执行数据库备份和容器更新，不负责跨进程排空、保全独立备份树或验证旧版隔离恢复。单独运行该工作流不足以完成本次升级。确认上述条件后才切换同版 Core、控制台、Worker 及相应架构配套制品，禁止混跑。

### 迁移与回退边界

按[双引擎迁移说明](../../backend/README.md)核对 110、111 顺序生效，最终版本为 111 且 `dirty=false`。两级保护独立，均在首次写入时生效。普通版本化 Rsync 的整点快捷计划即使只选单机也会持久化完整目录选择并触发 110。新版来源节点引用及关联的运行、缓存、告警、流量记录，后续任务回执或迁移准备记录也会触发 110。首次保存双目标计划即触发 111。停用、归档或删除不解除保护。

需要回退时先排空新版写入者，保全当前数据库及升级后的业务写入。仅在相应保护尚未触发且迁移驱动允许时，才可按引擎离线逐级降级。能退至 110 不代表能退至 109。已触发保护、迁移失败或状态不明时保持停写，按[恢复功能的升级与回退](../admin/backup-recovery.md#恢复功能的升级与回退)在隔离环境还原升级前一致副本。PostgreSQL 必须使用新建空库，禁止向原升级库叠加恢复。核清差异后再恢复接单。禁止清除保护、手改版本或只换回旧镜像。

### 换版验收

- 刷新控制台，核对 Worker 注册、病毒库和实际扫描。分别检查普通文件、已认证镜像副本及同名普通归档。仅合格副本可使用 2 GiB 累计扫描量，输入和解包单文件仍限 1 GiB。核对原镜像 ID、归档与平台，验证错误身份及超限拒绝。
- 分别核对单机整点和[双目标恢复](../admin/backup-recovery.md#将应用和-postgresql-恢复到不同节点)。在符合既有网络条件的隔离环境检查冷镜像加载、已批准业务映射、数据库无端口发布、应用端实际登录与重启读回。实连失败时不得启动应用。业务账号和历史数据须另验。
- 核对仅恢复不改原计划、双目标不提供目录新建、后继凭据无完整导出权限时保留原计划。迁移后核对实际调度、首次采集和后继恢复点可用性，不能仅凭迁移回执认定新数据已受保护。

## 0.86.0 备份核验、任务调度与告警处置

[0.86.0 发行说明](../../CHANGELOG.md#0860-2026-12-30)须保留备份完成证据与运行结果的区别、
仅排队时的取消范围、计划时区、投递回执未知时的复查方式、报告统计口径及升级与回退说明。
保留 `js-yaml` 和 `ws` 两项开发依赖的公告、版本和回退风险。
发行 PR 和公开正文均须与已提交的版本节一致。沿用迁移 109，无新增部署配置。

换版验收时，选取仅有一条当前失败记录、另一任务随后成功的策略，核对两次执行及日志入口。
多条失败记录并存时核对摘要。另核对取消排队执行后保留的下一次计划、已保存的 UTC 与命名时区计划、
告警重发回执未知时的只读复查，以及空闲小时的燃烧率空值、指标撤下和告警行为。
回退至 0.85.1 后，长期样本充足时应留意空闲小时误报。不得用任务执行成功推断已生成可恢复副本，
也不得为验证重发而向真实渠道重复投递。核对双架构镜像摘要与来源证明。

## 0.85.1 控制台加载、增强预览、备份发布诊断与开发依赖更新

[0.85.1 发行说明](../../CHANGELOG.md#0851-2026-12-30)须完整保留以下四项更新和升级与回退说明。

### 前端 lint 依赖安全更新

发布说明应保留 `minimatch` 11.0.31 的安全更新和源码构建步骤。使用 Node 20 在 `web/` 运行 `npm ci` 并重启开发工具，按[本地补丁约定](automation.md#lint-依赖的本地可重复修补)核验五个 `r3` 归档和含开发依赖的 moderate 审计。预构建镜像用户无需额外配置或迁移。回退构建链时须同步还原清单、锁文件和归档，旧版会重新引入受影响依赖。

### 传统 Rsync 图片预览

本次更新不增加配置或数据库迁移。升级及回退沿用现有排空和备份保全流程，控制台、Core 和 Worker 同版切换。一体化镜像无需另装签名包。独立 Worker 部署还需匹配相应架构的闭包、签名运行包和证明。验收时选择缺少媒体类型的真实 PNG，保持后台回填暂停，核对原图、主动扫描、缩略图生成和打开增强预览的独立证据。确认增强预览要求 `require_derived=true`，核对返回的缩略图内容或尺寸。下载按钮提供原件，复用缓存无法证明新 Worker 已执行。旧版本仍可按原权限预览原图，但可能无法生成该缩略图。

### 受管备份诊断修复

发行说明应保留发布准备失败的脱敏提示和写入未确认时停止自动重试的行为。升级无需新增配置或迁移。升级或回退前排空备份任务，保留未确认的恢复点、暂存目录和提交标记供调和。旧版本可能丢失准备失败的具体原因，回退前核清尚未确认的写入，避免重复执行。仓库身份检查失败时先核对原挂载和目录，禁止用新目录覆盖旧绑定。

### 控制台按需加载补丁

发布说明须保留图表和日志样式的加载时机。与 0.85.0 共用迁移 109，无新增配置。按现有流程排空在途作业并保全数据后，整套切换匹配版本，在线刷新已打开的页面即可。发行验收使用冷缓存核对登录页未预载图表、两个概览页图表正常，以及日志页内嵌与全屏视图在明暗主题下均可读。回退至 0.85.0 时保持迁移 109，原有预载行为和日志空状态配色会恢复。

## 0.85.0 内置处理与恢复续办

[0.85.0 发行说明](../../CHANGELOG.md#0850-2026-12-29)须完整保留启动探测与内置 Worker 安全替换条件、同一标签页和登录会话的 30 分钟续办期限、原作业优先与停用结果未知时的复查方式、工作区清理保护、任务和告警状态区别、窄屏操作及升级回退限制。Release PR 正文分隔线内的版本节须与已提交的 CHANGELOG 一致。正式发布后核对公开正文、双架构镜像摘要和构建证明。

升级与回退前均暂停接单，排空 Core 和 Worker 的备份、恢复、处理及清理作业，核清未确认请求和新增写入，停止原版本写入者，保全数据库、配置、匹配密钥、旧镜像及独立备份副本。按[双引擎迁移说明](../../backend/README.md)核对 SQLite 或 PostgreSQL 的迁移 109。整套切换同版 Core、Worker、前端及适用的架构配套运行包和签名证明，禁止混跑。升级后核对版本及迁移完成状态，刷新页面，分别检查接口、Worker 注册和持续心跳、病毒库、实际处理能力与原恢复作业。文件交付、应用就绪及业务验证分别记录。

回退至 0.84.0 时，使用与 SQLite 或 PostgreSQL 引擎匹配的版本化迁移驱动，从 109 离线降一级。禁止直接执行降级 SQL、手工修改迁移版本或清除脏标记。核实 `schema_migrations` 中版本为 108 且 `dirty=false` 后，才能启动配套的 0.84.0 旧版。降级失败或状态无法确认时，保持停写，使用升级前保全的数据库、配置、匹配密钥和备份副本恢复旧环境。

降级丢弃最近的清理失败分类和最早重试时间，待清理作业可能再次被领取。保留原清理阶段、归属证明与交付记录，不能因目录缺失而直接结清。旧版没有本次新增的 Worker 自动替换和恢复续办能力。既有降级保护继续适用，回退不会撤销已提交的业务操作。

## 0.84.0 控制台排障与备份续接

[0.84.0 发行说明](../../CHANGELOG.md#0840-2026-12-28)须保留可见范围和读取失败的区别、仅关联与立即备份的写入影响、结果不明时的回执与恢复作业核对方法，以及迁移 108 的回退限制。升级和回退前均须排空在途作业。升级后核对前后端版本，复查受影响任务的仓库归属和执行记录。回退应用不会撤销已提交的操作。核对 SLO 绑定，0.83.2 仍按已保存的绑定路由告警，但其 SLO 编辑器无法更换或清除绑定。

## 0.83.2 旧 Rsync 目录关联

[0.83.2 发行说明](../../CHANGELOG.md#0832-2026-12-28)须保留旧目录的核对条件、关联与实际备份的区别、自动重试边界和回退影响。与 0.83.1 使用相同迁移。升级后以管理员身份检查受影响任务，核对本机目录归属后再关联。确认仅保存关系，文件列表和后续备份分别验收。

## 0.83.1 备份正确性与运行可靠性

[0.83.1 发行说明](../../CHANGELOG.md#0831-2026-12-27)须保留当前目标证据、旧清理暂停与存储增长风险、迁移 108 的回退边界，以及回退到 0.83.0 时共享 Rclone 目标的覆盖记录可能被清理的风险。本补丁不新增迁移。升级后核对受影响任务的可信度、仓库在线状态和保留告警。下载成功、恢复点发布和业务数据恢复分别验收。

## 0.83.0 备份资产自动管理升级

[0.83.0 发行说明](../../CHANGELOG.md#0830-2026-12-26)包含旧清理暂停、磁盘占用和迁移 108 回退限制。核对正式发布正文时须保留这三项说明。

迁移 108 更新前停止接单并排空旧写入者，备份数据库、配置、匹配密钥和独立备份数据。前后端同步更新，核对明确关闭的部署仍然关闭。首启检查备份概览、发布与文件访问，并查看旧清理暂停告警和存储余量。新模板不写全局关闭值，不覆盖已部署的环境配置。

投入使用后，即使功能关闭，旧清理保护仍然有效。禁止混跑旧进程或单独换回旧镜像。优先前向修复。必须回退时，先停机保全当前数据，使用升级前匹配的控制面和部署版本，核对升级后产生的备份与存储变化，不能由旧控制面直接清理未知快照。

## 公开发布合同

GitHub Release 是公开版本和变更说明的权威来源，Docker Hub 的 `docker.io/linnea7171/xirang` 是唯一官方公开镜像源。仅发布稳定 semver `vX.Y.Z`；正式镜像包含 `vX.Y.Z`、`X.Y.Z` 和 `latest`，后者表示最近正式发布的稳定版。手动重发不得移动 `latest`。

同仓库的 `inputs-*` 和 `base-*` 标签用于保留构建输入，包含内容标识，不属于正式
产品标签。其采集流程只生成待审查的依赖 lock，不创建 GitHub Release、不移动
`latest`，也不替代当前补丁发版。保存范围、签名检查和安全更新见
[构建输入保留与更新](automation.md#构建输入保留与更新)。

采用[分架构固定版本](automation.md#分架构固定版本)时，发行说明逐平台列出变更包和版本。
发布前以冻结源码的验证器检查每个平台实际生效的安装参数与清单，并核对 Worker 版本清单和
四项输入摘要。两端都须通过原生构建、安装后扫描与产品镜像扫描。某一架构的上游最新版本
仍可能缺少必要修复，不能据此放行。共享输入变化时应同源重建两端制品，按架构重新生成闭包，
升级和回退均使用匹配的 Core、Worker 和签名运行包。

采用归档 lock 的版本才具备对应 APK 与基础镜像的留存证据。发布前核对所引用
两架构输入仍可读取、产品构建使用禁网 APK 安装，并继续执行当前漏洞扫描与
同 SHA CI 准入。首次迁移使 Worker 工具链从 v2 推进到 v3；须配套更新 Core、
Worker、两架构最终闭包、签名 bundle 和 proof，排空旧 Worker 在途处理后切换。
闭包和 bundle 格式仍为 v1；回退时整套恢复匹配版本，不能混用 v2 与 v3 身份。
无新增运行时配置或 schema migration。旧 tag 未采集过的输入不因此次迁移自动
恢复，保留原有不可重建与漏洞回退警告；已有 #649、#651、#653 的修复状态不变。

版本基线见 [.release-please-manifest.json](../../.release-please-manifest.json)，版本历史见 [CHANGELOG](../../CHANGELOG.md)。不要在多个维护文档中复制当前版本。需要调整下一版本时使用 Release Please 的 `Release-As:`，或经明确的基线重置修改 manifest；不要手动打正式 tag 绕过发布链路。

仅在重建发布链路、迁移仓库或重置首发版本时重新检查 bootstrap：manifest 起始版本、CHANGELOG 接管、README/部署/环境变量文档默认使用 Docker Hub 预构建镜像，以及 GitHub 仓库和 Docker Hub 命名空间已确定后再公布 `VERSION_CHECK_URL` 示例。

## 仓库设置与凭据

GitHub 设置应保护 `main`、禁止直接 push、要求 CI 通过、使用 squash merge 并自动删除合并分支；这些设置无法仅靠仓库文件保证。分支及 PR 操作以[贡献指南](../../CONTRIBUTING.md)为准。

| 范围 | 凭据或变量 | 用途 |
| --- | --- | --- |
| 仓库 Secret | `RELEASE_PLEASE_TOKEN` | 创建 Release PR 并允许后续 CI 触发；经典 PAT 需要 `repo`、`workflow` 权限 |
| 仓库 Secret | `DOCKERHUB_USERNAME`、`DOCKERHUB_TOKEN` | 镜像发布及部署前登录 |
| 仓库 Secret | `DOCKERHUB_DESCRIPTION_PASSWORD` | 修改 Docker Hub 仓库元数据 |
| 仓库 Secret | `DOCKERHUB_DESCRIPTION_USERNAME` | 可选；回退到 `DOCKERHUB_USERNAME` |
| Deploy Environment Secret | `DEPLOY_HOST`、`DEPLOY_USER`、`DEPLOY_SSH_KEY`、`DEPLOY_PATH` | 手动部署目标 |
| Deploy Environment Variable 或 Secret | `DEPLOY_SSH_PORT` | variable 优先，其次 secret，默认 22 |
| Deploy Environment Variable | `IMAGE_WAIT_MAX_ATTEMPTS`、`IMAGE_WAIT_INTERVAL_SECONDS` | 等待镜像，默认分别为 90 次、10 秒 |

镜像发布和描述同步工作流固定官方仓库名，不读取命名空间变量。镜像推送 token 不一定拥有元数据编辑权限，两者使用独立凭据。

## Release PR 与镜像发布

[镜像层复用与下载量](automation.md#镜像层复用与下载量)以两架构的冷重建结果和正式镜像摘要为准。首次切换层布局可能重新下载大部分镜像。发布说明应区分首次切换与后续升级，提醒用户保留旧镜像至升级成功。核对正常停止时 Core 收到退出信号并在空闲时完成排空。切换前仍需停止接单、排空在途任务并保全数据与密钥，回退时使用匹配的整套旧镜像、工具链和签名制品。

[开发镜像安全判定](automation.md#镜像安全判定)允许的 `UPSTREAM_PENDING` 不能用于发行。
即使 `CI Complete` 和整个开发 workflow 均成功，仍要验证原始源码 attempt 的四项严格
镜像证明和冻结输入锁。metadata 汇总只用于 PR 编辑，不能作为发行来源。
[双架构开发输入基线](automation.md#双架构开发输入基线)的十份安装后扫描均已严格通过。
正式发行前须确认冻结源码采用同一份已证明的严格输入。发行说明按平台
核对 SQLite、CUPS 与 BusyBox 的实际版本及生效范围。切换前排空旧 Worker 在途处理，
同源重建 Core 与 Worker，重新签署两个架构的闭包和运行包。回退须恢复整套匹配的镜像和制品，
不能复用不同输入指纹的证明。本次输入调整不增加用户配置或数据库迁移。
集成[输入扫描与发行资格](automation.md#输入扫描与发行资格)后，发布验证器还核对冻结源码中
`deploy/build-inputs/lock.json` 的内容身份。锁含 `development_only` 时，任何角色或架构的限制
都阻断整个 Release PR、GitHub Release 和镜像发布。即使产品镜像已清洁，也要重新采集并采用
十份安装后扫描均严格通过的已证明输入。历史工作流按原有资格验证，定期审计继续严格执行。
包含新策略的源码须在最新 `main` push 的同一 attempt 中具备两架构 Core 和 Worker 全部四份
成功的扫描、判定、证据上传和严格确认，等待上游的标记必须跳过。旧源码重发按其冻结工作流核验。
镜像准备和公开标签提升前均复核该条件，正式平台 digest 的 Trivy 阻断规则不变。

Release Please 继续创建和更新 PR。对于已合并且带 `autorelease: pending` 的 Release PR，
工作流先按该 PR 的合并 SHA 核验严格 CI、版本和已审阅的发行说明，再创建对应标签与 GitHub Release，
最后更新为 `autorelease: tagged`。后续主干推送可恢复未完成的流程。冲突标签、多个待发候选或说明与
已提交 CHANGELOG 不一致时停止，核对目标后再处理，不能移动历史标签。

如果已合并的发行候选在主干 CI 中明确失败，又没有创建标签或 Release，后续严格通过的主干修复
可以接替该候选。工作流清除旧 PR 的待发标签，保留原 PR 和失败记录，继续由 Release Please
准备后续 PR。旧提交不会因此获得发行资格。审阅后续发行说明时，按原有核对要求一并检查被接替
版本的变更和手工升级提示。证据不可读或身份冲突时不自动接替。

验证构建输入的 Registry 传输变更时，先运行 `python3 scripts/test-build-inputs.py`，再执行 `python3 scripts/select-scanner-definitions.py --dockerfile deploy/allinone/Dockerfile`。核对源码 CI 和正式发布两种架构的实际输入摘要、扫描结果和公开镜像。若 Registry 返回签名下载地址，客户端应只在原请求携带 Registry 授权，重定向后的内容仍须匹配声明摘要。已发布但没有对应镜像的旧版本保留原标签，通过新补丁版本交付修复。

[0.80.1 发行说明](../../CHANGELOG.md#0801-2026-12-14)须说明 0.80.0 仅有源码发行及从 0.79.0 直接升级的条件。核对 `v0.80.1`、`0.80.1` 与 `latest` 的多架构摘要和构建证明，不移动 `v0.80.0` 或为其补打镜像。

内置扫描器使用双平台共用的初始病毒库。CI 和正式构建分别在矩阵开始前运行 `scripts/select-scanner-definitions.py`，从官方 ClamAV 镜像选择数据，输出按摘要固定的 `scanner-definitions` 上下文。核对两种架构的构建日志使用同一摘要。直接本地构建仍可使用 Dockerfile 固定输入。来源标签的推送时间不能证明数据时效，请核对 `daily.cvd` 的构建时间。没有足够新的已验证种子时停止发行，不得删除过期检查。

如果 `1.4`、`stable`、`latest`、`unstable` 均未提供合格的更新，选择器会依次检查同一官方仓库的 `unstable-debian` 和 `stable-debian`。候选镜像只提供 `main.cvd`、`daily.cvd` 和 `bytecode.cvd`，不会替换产品基础镜像或扫描引擎。三份数据仍须通过固定验证器验签和版本防回退检查，`daily.cvd` 的库龄必须小于七天。

[每日病毒库预警](automation.md#clamav-构建病毒库预警)在剩余 48 小时及 24 小时时提示维护者。临期时额外验证的替代来源仅供排查。正式发布仍按冻结源码重新选种，不能从观察制品继承资格。

创建公开镜像清单前，发布作业按本次选中的固定镜像和已验签日库时间再次核对七天期限。时间证据缺失、无效或日库已满七天时停止提升标签。若在等待、构建或扫描期间过期，须从选种开始重新构建两个平台，不能只重试清单作业或换用另一份日库的时间。没有内置病毒库阶段的历史源码沿用原流程。

两个平台均需通过 `scripts/test-bundled-scanner.py` 的大归档、EICAR 检出和 ARJ 格式识别检查。运行时验收需在独立实例中检查下载进程权限、真实签名、重新握手、过期拒绝、无网保持、损坏拒绝和重启复验。下载不应赋予 Worker 网络权限。首次引入自动更新的版本需在发行说明中列明出站连接、容器重建缓存边界和旧版回退后的定义时效。

[0.80.0 发行说明](../../CHANGELOG.md#0800-2026-12-14)覆盖 #801 引入的内置自动更新。复核正式制品时，对照选种步骤和两个架构的实际构建日志，并检查成品内三份 CVD 与该轮固定输入一致。启动后日库可能已自动更新，核对镜像初始库应直接读取未经启动的制品。

普通 PR 的提交语义和合并前门禁由贡献指南规定。合并后检查 [Release Please](../../.github/workflows/release-please.yml) 是否成功创建或更新 Release PR；没有生成正式 release 时，交付说明明确记录没有预期的 GitHub Release 或 Docker Hub 发布，仍需处理自动化失败。

Core PostgreSQL client／`libpq` 与 Worker 传递 `libpq` 的 `18.6-r0` → `18.7-r0`
属于实际运行依赖安全修复，按 `fix` 正常发行，不适用纯 CI 免发行判断，也不手动
指定版本或移动旧 tag。输入来源为配方 `02151ca90884f2a185bb9d5e1d507c7c58a0d827`
的[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/43454390891)；
八事务只有上述包变化，其他包、固定 base、安装器与可信根保持。保留输入的内容寻址
发布及 lock attestation 不等于正式产品镜像发布或生产部署。

本修复无新增配置或 schema migration，Worker 仍非 GA、默认关闭。发行说明须保留
数据库、匹配密钥、配置与备份保全、暂停准入并排空旧 Core／Worker owner、同源
重建替换、更新 compiled Worker toolchain／pipeline 身份及架构匹配闭包、签名
bundle／proof 的要求。旧进程不会自动获得补丁，旧 receipt 不得改标为新身份；
回退必须恢复匹配整套镜像与制品，会恢复旧 PostgreSQL 依赖漏洞，既有迁移降级限制
继续适用。各次成功 PR、main 及自然 Release PR 仍须独立取得完整源码与签名证明。

同批取证工具修复仅纠正本地采用检查对无关 ignored 恢复 checkout 的误报，仍拒绝
实际构建与嵌入输入的本地变化；不改变生产输入或新增配置、迁移。旧恢复材料保留，
发行准入仍须确认当前 `live_eligibility=eligible_at_observation`；正常 status 退出
或历史 verification=passed 不能替代该门槛，操作见[可恢复 CI 取证](automation.md#可恢复-ci-取证)。

上述 PostgreSQL 18.7 安全修复与第二十九轮复盘问题处理（可恢复 CI 取证、安全失败位置、编辑后显式观察资格及未闭合边界）的完整说明归档于 CHANGELOG `0.73.19` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留该节，不能只保留自动生成的提交摘要或将已交付条目留在 `Unreleased`，也不得把 SQLite 历史原因、性能或 OMP 写成已解决。

Go 模块组、生产与开发前端依赖、typescript-estree 本地安全补丁迁移及七类公共控件可访问名称修复的完整说明归档于 CHANGELOG `0.73.20` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留该节，包括 Core／Worker 同源重建与制品配套、前端资源经 Service Worker 接管后生效、无新增 schema migration、回退恢复旧依赖，以及 axe incomplete 未判定和 mock 走查不代表完整 WCAG 合规的边界。同批 CI 与测试修复不单独构成运行行为变化。

#721 开发依赖兼容更新、SSH 命令正常收尾修复和 #724 SSH 握手连接交接修复的完整说明归档于 CHANGELOG `0.73.21` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留该节，不能只保留自动提交摘要或将已交付条目留在 `Unreleased`。Inquirer 两项目标保留 Node 20 兼容版本；开发依赖按锁文件重新安装并重启相关进程，前端资源随 Core 镜像替换，Service Worker 接管并重载后生效。SSH 修复须重新构建并替换 Core，握手修复对新连接生效，切换前排空旧进程在途连接和操作；旧连接与已开始的操作不会被补丁改写。无新增公开 API、运行时配置或 schema migration，既有迁移降级限制不变。回退旧锁文件会恢复旧依赖，回退旧 Core 运行代码会恢复两类竞态；两次原 CI 失败各自的历史因果均未唯一认证，不能将其合称为已证相同根因。

#728 Picomatch 受限本地安全修补、后端服务测试入口收窄及块 02–04 内部清理的完整说明归档于 CHANGELOG `0.73.22` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留该节，不能只保留自动提交摘要或将已交付条目留在 `Unreleased`。本地 `@xirang/picomatch@4.0.7+xirang.1` 对部分重复 wildcard 采用字面匹配，开发、构建与测试环境须按锁文件重新安装并重启相关进程；该工具链仅用于镜像的前端构建阶段，正式前端资源随 Core 镜像替换并经 Service Worker 接管后生效。无新增公开 API、运行时配置或 schema migration，既有迁移降级限制不变。用旧锁文件或旧工具环境再次开发、构建或测试会恢复 GHSA-fc5q-39xc-vjpf 风险，仅回退已构建镜像只恢复旧静态资源与运行代码；工具链修复与 CI 签名 fixture 不代表生产部署。

已 squash 合并的 PR 若包含需要发布、但未被提交语义识别的修复，可按 [Release Please 官方说明](https://github.com/googleapis/release-please#how-can-i-fix-release-notes)，在原 PR 正文追加带日期的发布决定和 `BEGIN_COMMIT_OVERRIDE` / `END_COMMIT_OVERRIDE` 区块；保留原始变更与验证事实，在块内补齐真实的 `fix` 条目并按需添加 `Release-As:`。重新运行 Release Please 后核对实际生成的 Release PR，仍须完成下述说明审阅、检查与镜像门禁。该方式不改写 Git 提交或旧 tag；仅改已合并 PR 标题不会更新提交语义，普通 merge 不适用此 override 路径。

审阅 Release PR 时，将已交付的 `Unreleased` 条目纳入目标版本，补齐迁移、备份保全、旧进程排空和降级限制，不能只保留自动生成的 PR 标题。对运行逻辑修复，还须说明新逻辑何时生效、旧进程中已开始操作的处置边界；没有 schema migration 时也明确写明，并说明回退是否会重现缺陷。required checks 全部通过后合并，确认 GitHub Release 创建。

[0.79.0 发行说明](../../CHANGELOG.md#0790-2026-12-13)须覆盖 #798 的恢复记录、应用管理和就绪复查，以及 #800 的病毒库更新。核对两架构使用已验签的日库 28208，确认发布时间距其构建时间 2026-12-11 06:28 UTC 未超过七天。换版前排空恢复及处理作业，回退前核对目标服务和已交付文件，保留新版数据库与匹配密钥以查询旧版无法读取的就绪失败记录。

目标根事务修复随 Core 更新生效。换版前排空在途恢复和目标根变更，保留同一数据库与密钥。此次无需 schema migration。回退旧 Core 会恢复目标根锁序冲突，以及 PostgreSQL 对账事务拒绝行锁的问题。

显式清除和保留事务的锁序修复随 Core 更新生效。换版前排空在途清除和保留操作，使同一数据库上的相关事务都遵守新的仓库锁顺序。此次无需 schema migration，回退旧 Core 会恢复原锁序冲突。

恢复权威观测与预检保存的同计划锁序修复随 Core 更新生效。换版前排空在途恢复预检及权威观测。此次无需 schema migration，回退旧 Core 会恢复原锁序冲突。

PostgreSQL 的独立 Rsync 恢复源读取修复随 Core 更新生效。换版前排空在途恢复操作。此次无需数据库迁移，回退旧 Core 会恢复独立来源读取与发布、保留操作之间的行锁冲突。

共享来源仓库的跨计划恢复事务锁序修复随 PostgreSQL 实例上的 Core 更新生效。换版前排空在途恢复计划创建、观测、预检、授权及工作器动作，使新进入的事务都取得同一仓库锁。此次无需数据库迁移，回退旧 Core 会恢复跨计划的来源与目标行锁冲突。

恢复授权指标按新版 Core 处理新请求时生效。前置依赖不可用计入失败，授权拒绝仍计入阻止，两者的 HTTP 错误语义不变。

受管 Rsync 回退准备和发布预约的锁序修复随 PostgreSQL 实例上的 Core 更新生效。换版前排空在途 Rsync 回退准备、发布和恢复操作，使连接同一数据库的 Core 进程使用同一仓库锁。此次无需数据库迁移，回退旧 Core 会恢复原任务与仓库行锁冲突。

Rsync 保留过期和显式清除的物理删除锁序修复随 PostgreSQL 实例上的 Core 更新生效。换版前排空在途 Rsync 物理删除、回执核验、回退准备和恢复重验，保留已落库的删除证明。此次无需数据库迁移，回退旧 Core 会恢复原任务与仓库行锁冲突。

设置更新、重置和配置导入的缓存修复随 Core 更新生效。换版前完成在途设置或导入操作。缓存失效作用于执行写入的 Core 进程，其他进程沿用原有缓存刷新周期。此次无需数据库迁移，回退旧 Core 会恢复提交后短时读取旧设置值的可能。

设置补偿修复随 Core 更新生效。换版前排空在途设置更新、重置和配置导入。此次无需数据库迁移。回退旧 Core 会恢复设置补偿覆盖并发写入的风险。

归档节点属性与到期标记修复随 Core 镜像中的前端资源更新。浏览器加载新版前端后，归档节点可按 ID 打开属性页，桌面列表和卡片会正确显示刚到期的节点。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复原显示问题。

节点备份排序与长标签换行修复随 Core 镜像中的前端资源更新。浏览器加载新版前端后，最近备份按 API 返回的实际时刻排序，长标签在节点页面内换行。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复原排序与布局问题。

策略备份目标说明随 Core 镜像中的前端资源更新。浏览器加载新版前端后，编辑器说明目标分配和保留规则，以及如何在任务配置中查看已保存的 Rsync 目标。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复由节点名称或备份目录推算的路径预览。

Rsync 和 Restic 任务目标提示随 Core 镜像中的前端资源更新。浏览器加载新版前端后，新建任务时提示目标的分配时机，编辑时显示任务已保存的目标。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复按节点备份目录推算的预览。

节点文件浏览起始目录修复随 Core 与其内置前端一同更新。浏览器加载新版资源后，开启文件标签会请求服务端选择可浏览的起点。旧客户端的显式路径请求与默认路径语义继续适用。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复原初始目录选择方式。

节点备份目录标识的提示随 Core 与其内置前端一同更新。保存不同的标识才会提示已有数据不会自动迁移，编辑器指引到任务配置查看实际目标。此次无需数据库迁移。回退旧镜像并加载旧前端会恢复原警告和路径预览。

节点时间校验随 Core 更新。无效的维护时间或到期时间会返回 400，修改维护窗口时会检查当前已保存的端点。内置前端按微秒精度比较未修改的端点。此次无需数据库迁移或历史数据回填。回退旧镜像会恢复旧接口的日期处理与编辑器比较逻辑。

节点状态校验随 Core 更新。显式状态值须为 `online`、`warning` 或 `offline`，其他非空字符串返回 400。无需数据库迁移，普通更新仍保留历史状态。回退旧镜像会恢复旧接口对显式状态值的接受行为。

节点基础路径校验随 Core 与其内置前端一同更新。新增路径和导入值须符合相同规则。历史记录可以继续浏览和保存其他字段，带有无效历史路径的导出文件重新导入前需要更正该字段。此次无需数据库迁移。回退旧镜像会恢复旧版节点接口和配置导入各自的校验规则。

节点并发编辑保护随 Core 和内置前端更新，包含 SQLite 和 PostgreSQL 的节点配置版本迁移。升级前备份数据库并停止旧 Core，排空节点编辑、连接测试、导入及补偿。升级后重新打开节点编辑器可使用版本保护。已有连接测试的时间与延迟保留，完成新测试后可确认结果是否仍匹配当前连接配置。回退至探测修订迁移后的上一 schema 时，先停止并排空新版 Core，再执行配对 down 迁移并加载匹配的旧前端。回退保留节点和原探测序号，移除编辑版本和新测试结果证据。再次升级后应重新打开节点编辑器。

前端启动包优化随内置前端更新。浏览器取得新版资源后，系统设置与告警升级的 API 模块随所属页面加载。新版镜像对缺失的 `/assets/` 返回 404，Service Worker 接管后跳过脚本缓存中的非 JavaScript 响应。该项无需数据库迁移。回退到旧 Core 镜像并加载其匹配的浏览器资源后，会恢复旧版的分块与缓存行为。

本批还更新 Core 显式锁定和 Worker 传递安装的 `libxml2`，由 `2.13.9-r1` 升至 `2.13.9-r2`，修复 CVE-2026-11979、CVE-2026-86138、CVE-2026-86139、CVE-2026-86140、CVE-2026-86142、CVE-2026-86143 和 CVE-2026-86144。同步更新软件源已下架的精确版本锁。重建并替换 Core 后生效。启用 Worker 的部署须排空在途处理，再配套替换同源 Core／Worker、两架构最终闭包和授权签名 bundle／proof。此依赖批次无新增配置或数据库迁移，节点相关迁移仍适用。回退整套匹配旧制品会恢复旧库风险。

#749 节点配置、连接探测、并发恢复与 libxml2 安全更新说明归档于 CHANGELOG `0.74.5` 版本节。发行 PR 与正式 GitHub Release 正文须同时保留交付条目、镜像依赖安全更新及升级与回退边界。

#752 任务页单次普通备份的行为、归属检查、排队和重试保护及双引擎升级与回退说明，归档于 CHANGELOG `0.74.6` 版本节。发行 PR 与公开 Release 须保留该版本节的「任务备份」与「升级与回退」。

#754 任务页更新及备份、恢复和版本化预检修复的发行说明归档于 [CHANGELOG](../../CHANGELOG.md) `0.74.7` 版本节。Release PR 与公开 Release 须保留「任务列表与执行」和「升级与回退」两节。验收覆盖任务操作和历史的浏览器路径、SQLite／PostgreSQL 的终态写入，以及 Rsync 并发预检与 Rclone 单连接快照。

#761 同节点独立 Rsync 任务目标、首次目录索引提示及单文件备份说明归档于 [CHANGELOG](../../CHANGELOG.md) `0.74.8` 版本节。发行 PR 和公开 Release 正文须保留该节的行为与升级边界。新目标分配适用于新版 Core 创建的任务，现有目标和副本保留。Core 与内置前端须同版切换，使任务接入的单文件结果与页面提示配套生效。

[#763](https://github.com/xiangnan0811/xirang/pull/763) 的多来源备份说明归档于 [CHANGELOG](../../CHANGELOG.md) `0.75.0` 版本节。发行 PR 和公开 Release 须保留文件、SQLite 在线快照和 PostgreSQL 导出的支持范围、每个来源的不同采集时点、受管完整副本、采集时的命名空间证明和隔离恢复前提。升级前停止并排空旧版写入者，保全数据库、配置、密钥和仓库。回退前停止并排空新版写入者。保存过多来源配置或发布过多来源恢复点后，即使任务已归档或删除，也须保全新版数据并使用匹配的升级前备份恢复旧版环境。

同版将 ESLint 的开发传递依赖 `cross-spawn` 更新至 7.1.0，修复 [CVE-2026-137199](https://github.com/advisories/GHSA-ghv9-86vm-4v8m)。发行 PR 和公开 Release 须保留该开发工具链条目及其重新安装和锁文件回退说明。

#747 概览与任务时间修复的完整行为、升级与回退说明归档于 CHANGELOG `0.74.4` 版本节。发行 PR 与正式 GitHub Release 正文须保留该版本节的「概览与任务时间」和「升级与回退」。

#745 备份概览与策略修复及 Gorilla WebSocket 安全依赖更新的完整行为、升级与回退说明归档于 CHANGELOG `0.74.3` 版本节。发行 PR 与正式 GitHub Release 正文须保留该版本节的「备份概览与策略」「Go 依赖安全更新」及「升级与回退」。

`github.com/gorilla/websocket` 的 `v1.5.3` → `v1.5.4-0.20240701034025-d67f41855da4`
修复 [GO-2026-6278](https://pkg.go.dev/vuln/GO-2026-6278)，属于运行依赖安全更新，按
`fix` 正常发行。发行 PR 与 GitHub Release 正文须保留 CHANGELOG 中的依赖与升级说明：
重新构建并替换 Core 后使用新模块。升级或回退前完成活跃 SSH 终端中的操作。换版后日志连接会自动重试，SSH 终端须手动重连并重新验证，建立新的会话。
回退旧 Core 会恢复原依赖风险。本更新无新增配置或数据库迁移。

#742 Rsync 备份首次使用的完整修复、升级与回退说明归档于 CHANGELOG `0.74.2` 版本节。发行 PR 与正式 GitHub Release 正文须保留该节，包括现有副本接入条件、版本化预检限制和换版后重新预检的条件。

#740 普通 Rsync 捕获的完整修复与升级说明归档于 CHANGELOG `0.74.1` 版本节。发行 PR 与公开 Release 正文须保留 SSH 压缩、Core 副本权限、回退诊断、恢复权限及旧 Core 回退的边界。修复从替换 Core 后启动的新备份生效，无新增配置或数据库迁移。校验异常的历史运行须由新一轮成功备份建立可恢复代次。

#737 同一备份集历史恢复点比较的完整说明归档于 CHANGELOG `0.74.0` 版本节，随新版 Core 和页面静态资源一并交付。发行 PR 与公开 Release 正文须保留该节的行为、离线 Catalog 元数据边界、逐页授权、生效与回退说明，以及同版 checkout 固定的发布维护条目。升级按常规流程保全数据库、配置、匹配密钥和备份副本，完成旧 Core 在途请求后换版。该功能新增只读比较 API，无新增运行时配置或数据库迁移。回退旧版 Core 和页面会移除比较入口，既有恢复点和 Catalog 保持可用。

#730 日志终端、移动底栏和 SSH 密钥轮换向导的文字对比度修复归档于 CHANGELOG `0.73.23` 版本节，发行 PR 与正式 GitHub Release 正文保留完整版本节。修复随 Core 前端静态资源交付。部署后，浏览器在线重新加载并取得新版资源时生效。本批前端视觉修复无新增公开 API、运行时配置或 schema migration，不要求为此专项修复排空在途任务。回退至原版本配套镜像与制品后，浏览器在线重新加载并取得对应资源，页面会恢复此前的对比度表现。浏览器验收覆盖选定 Chromium 场景，复杂色层和遮挡导致的未决测量继续保留。

#732 任务执行器配置加密修复的完整说明归档于 CHANGELOG `0.73.24` 版本节，发行 PR 与正式 GitHub Release 正文须保留该节。升级时按[敏感字段保护](../admin/security.md#敏感字段保护)保全数据库、配置、匹配密钥与备份，排空并停止旧写入者。该节同时记录启动改写、历史副本、既有迁移降级限制及旧 Core 回退后可能再次写入明文的边界。

PR 标题／正文编辑的轻量分类及并发隔离见[仓库自动化](automation.md#actions-与-ci)。
正文仍是已合并 PR 的 Release Please override 输入，也是 Release PR 发行说明审阅的载体；
编辑后应核对当前标题、`CI Complete` 和有效 required checks。metadata 的三个来源验证者产生新的
check ID，保留原源码检查结果；只有对应来源 job、check 与整个来源 workflow 均成功，
验证者才通过，pending 等待，失败或证据不可读则阻断。metadata 验证不运行源码测试，
也不能替代发布要求的同 SHA `main` push 完整 CI；合并后正文编辑同样须核对原 push
运行的身份与结果。

Go 1.27.4 与 libxslt 运行依赖安全修复属于实际产品输入更新，按 `fix` 正常发行，
不适用纯 CI 免发行判断。Release PR 和正式 Release 说明须保留
[GO-2026-6859](https://vuln.go.dev/ID/GO-2026-6859.json)、
[CVE-2026-87636](https://security.alpinelinux.org/vuln/CVE-2026-87636) 与
[CVE-2026-9947](https://security.alpinelinux.org/vuln/CVE-2026-9947)，以及 Core 直接
`libxslt=1.1.43-r4` 和 Worker 实际传递 r3 → r4 的区别。Q2 的八事务还包含新 Go 基础镜像
带来的 Alpine 3.24 补丁、证书、APK 工具及加密库变化；supercronic 构建阶段 Git 从
不可安装的 `2.54.0-r0` 改为 `2.54.1-r0`，其上游修复见
[Git 安全公告](https://github.blog/open-source/git/git-security-vulnerabilities-announced-7/)。
这些输入及其来源见[构建输入](automation.md#构建输入保留与更新)，Git 不属于 Worker inventory。

升级前保全数据库、配置、匹配密钥及备份副本，暂停 backfill 并排空旧 Core／Worker
在途操作，同源重建和替换 Core、Worker 与 supercronic 二进制，配套更新共享 toolchain／
pipeline 指纹、架构匹配的最终 closure、授权签名 bundle 和 proof。回退须恢复匹配的整套
二进制、镜像及制品，会恢复旧 Go／libxslt 已知漏洞和旧构建工具风险；既有迁移降级
限制继续适用。本次不新增 API、配置、schema 或迁移；Worker 仍非 GA、默认关闭。

每次完整成功的 PR 源码、合并后 main、Release PR 源码及发行 main CI，都须使用各自
amd64 profile smoke 上传的七份签名 fixture 原件／receipt，并按[测试约定](../spec/guides/testing.md#worker-profile-签名证据)
核验双架构 closure、签名与重启后指纹。私有导出只接受独占绝对目录及匹配 checkout 的
合法 CI 身份；环境变量不认证生产者，临时测试公钥和 receipt 不是生产 proof。输入采集、
CI 及正式镜像发布各自取证，任何一项不能替代其他项或证明生产部署。

完整源码取证使用受维护的 `scripts/ci-evidence.py source`，显式传入本次 request、
case 和在项目 scratch 构建的 `verify-ci-profile`；中断后仅对相同 context 使用
`--resume`，离线复验使用 `verify`。四个命令、current 和退出语义见
[仓库自动化](automation.md#可恢复-ci-取证)。发布或合并准入还须重新观察实际候选
及保护状态；历史 case 的 complete 或离线验签不替代当前远端资格。
PR 源码记录以实际测试的合成 merge 提交按序的第一、第二父提交作为 base 和 head；
认证的实时 PR 状态、当前 refs 与实际 merge 候选另行核验，防止候选漂移。
取证失败时按[源码取证诊断](automation.md#可恢复-ci-取证)区分传输中断和上传步骤尚未
确认的情况。若需要重跑，先保全发行候选该次运行的可得原件，再为新的 attempt 采集证据。

本次 Go／libxslt 补丁的 Release PR 只补充版本材料和本手册，并须逐项核对执行消费者的
blob 与已审阅的合并源码 `429b92aa1144d6d11e41717cfb7d17cc2f190b6f`（S）一致。
[R2 源码运行](https://github.com/xiangnan0811/xirang/actions/runs/43013360818)与
[S 的 main 验证运行](https://github.com/xiangnan0811/xirang/actions/runs/43026849570)是证据入口；
不得仅凭链接预先计为成功。最终 head 的 PR 源码、合并后 main、Release PR 源码和
发行源码的 main 运行各自须取得当前 attempt 的 PostgreSQL、浏览器、原生双架构及七文件
签名 fixture／receipt 证据，核对 producer API、ZIP 摘要和产生时间窗口，并按既有
`VerifyPackage` 重放验证及同 SHA 发行来源选择器检查。metadata、旧 head 或其他运行的证据
均不能替代；具体取证步骤以[测试约定](../spec/guides/testing.md#worker-profile-签名证据)为准。

纯 `ci`／`test`／`docs` 变更没有需发行的运行行为或依赖修复时，说明保留在
`Unreleased`，不为此单独制造正式版本或镜像；仍核对正常 hooks、required CI、
合并后同 SHA 的完整 `main` push CI 与 Release Please 的实际结果。

checkout v6.0.3 的同版 commit pin 修正及 Restic 重复接口断言测试清理属于上述纯 CI／测试
范围，保留生产类型断言和行为测试，不新增运行行为、依赖版本、API、配置或 schema migration。
随 pin 维护调整的静态合同测试只校验完整 SHA 引用格式及既有 CI 门禁，实际 commit 对象
仍须上游核验；该测试修正不改变同 SHA 源码 CI、签名 fixture 或正式发布的准入要求。
发布与描述同步工作流的 checkout 升至 v6.1.0；固定提交与维护规则见[仓库自动化](automation.md#actions-与-ci)。

双语 key 对齐检查接入前端统一门禁属于 `ci`／测试／文档变更：只验证 `zh.ts` 与 `en.ts`
的叶子 key 集合，沿正常 pre-push、本地 parity 与前端 CI 传播失败，不代表代码引用、
共同缺失或未用 key 已检查。没有应用运行行为、依赖、API、配置或 schema 变化时，说明留在
`Unreleased`，核对正常 hooks、完整 required CI、合并后同 SHA CI 与 Release Please，
不为接线单独制造正式版本或镜像。
该 npm 门禁的失败传播夹具按现有锁文件和依赖补丁元数据复制真实所需输入，避免整个
`node_modules` 的复制／清理使 teardown 超时；真实依赖完整性校验、npm key 不一致失败
传播和私有目录身份保护保持。该修复仅限测试，仍留在 `Unreleased`，不单独发行版本。

未用前端 helper、locale 叶子与恢复计划 sentinel 的清理按 `refactor` 处理：删除以当前消费者
库存逐项证明，动态、复数、类型化及测试消费者与既有错误语义（非法 key 400、同意图重放、
异意图 409）保持，不新增本地化行为，历史扫描计数不作删除清单。无依赖、API、配置或 schema
变化时说明留在 `Unreleased`，核对正常 hooks、完整 required CI、合并后同 SHA CI 与
Release Please，不单独制造正式版本或镜像；随下次正式发行归入目标版本时，前端资源经
Service Worker 接管并重载后生效。

后端无消费者包装、always-nil 内部 helper 签名和未用私有声明的清理同样按 `refactor` 处理。
SSH purpose 授权、Doctor 的失败检查与审计、真实调度错误、Native 预检／删除重建和规范摘要
编码保持；合法历史状态、wire 值、codec pin 与已发布迁移不因标识符零引用而移除。
没有公开 API、配置、依赖或 schema migration 变化时说明留在 `Unreleased`，不单独发行版本
或镜像；仍须在实际提交与合并流程核对正常 hooks、required CI、同 SHA main CI 与
Release Please。本地兼容回归不替代 AWS live、双架构或生产部署证明。

服务测试入口与 runtime 同步观察包装的收窄同样按 `refactor` 交付：有效断言迁到真实恢复
执行、Export 创建／生命周期、Processing 安全转换、Content materialization／按点清理和
Updater 授权轮询；内部扫描、耐久写入顺序、配额、失权和崩溃恢复保障保留。caller-owned
transaction、中断 adoption、已完成项 verification 补证、批量收藏、keyring／Search token
协调及生产／跨包消费者不因测试专用入口清理而移除。旧配额输入与特殊 mismatch 补投影退出
不代表普通生产路径的期限判断或持久证据与其字节等价。无运行行为、公开 API、wire、配置、
依赖或 schema migration 变化时说明留在 `Unreleased`，不单独发版或制造镜像；仍完成正常
hooks、同候选独审、完整 required CI、PR／合并后 main 各自源码与签名取证及 Release Please
核对，不将受控测试或 CI 签名 fixture 外推为生产部署证明。

同轮包含开发／构建／测试工具的安全依赖修复时，按最终 `fix` 语义及实际 Release Please
结果处理，不以其中后端清理的 `refactor` 分类推定整轮不发行。须保留本地 fork 的真实
身份、受限匹配语义、继承公告跟踪、按锁文件重新安装及重启工具进程的生效条件，以及
回退旧锁的漏洞风险；具体约束见 [Picomatch 本地修补](automation.md#picomatch-的受限本地安全修补)。
完整开发依赖审计、消费者回归和同候选独审通过后，仍取得本轮 PR、合并后同 SHA main
及适用 Release PR 各自的源码／签名证据和当前资格。工具链修复和 CI 签名 fixture
不能代替正式镜像验收或生产部署证明。

lint 工具链的 minimatch 11.0.1 升至 11.0.10 后，开发与构建环境须按新锁文件重新安装并重启相关进程。
发行说明保留两项公告、旧锁回退风险以及无需数据库迁移的边界。此依赖仅用于开发与构建工具链。

OpenSSL 补丁按 `fix` 发行。正式说明保留 Alpine 3.23 运行阶段和 3.24 构建阶段均使用
`libcrypto3`、`libssl3` `3.5.10-r0` 的范围，以及 CVE-2026-107494、CVE-2026-124709、
旧进程排空、配套镜像与授权签名制品切换、无需数据库迁移及回退到旧依赖的风险。
双架构签名输入采集、最终产品扫描和正式镜像发布各有独立验证。

快捷恢复的发布验收需分别记录传输字节、目标回读字节、校验、交付、启动和就绪耗时。用隔离节点覆盖高延迟链路、已缓存和未缓存镜像、目标冲突、检查超时及提交失败。核对重启和迟到回执不会造成重复启动。以新会话从恢复首页找回作业，复查后仍能看到原始结果。保留升级前数据库、密钥、配置和仓库，排空旧版作业后同版切换 Core、页面和 Linux 辅助程序。回退前先核对目标目录与服务，数据库快照不会撤销已执行的节点操作。

发行说明须保留就绪失败码的兼容性限制。旧版 Core 不识别 `readiness_timeout` 和 `readiness_failed`，直接回退会使这些作业的交付详情不可用。保全新数据库及匹配密钥，使用支持该回执的版本查询历史。禁止为了读取旧界面而更改已记录的作业结果。

高延迟验收使用实测约 193 毫秒 SSH 往返、7 个恢复条目、约 190 MiB、已缓存镜像和原生 Compose。按 Core 累计阶段耗时核对准备、交付、启动和就绪检查，另计从作业受理到结束的总时长、用户单独复查的耗时。按作业执行与独立复查分开统计目标工具传输，每次正常连续执行应只上传一次。更换执行尝试或遇到效果未知时，另核对旧实例不会被重新派发。

快捷恢复验收还需覆盖首次就绪检查耗时超过 40 秒后自动确认，以及检查超时后手动复查通过的场景。确认详情、恢复历史和原有未读通知一致，重新打开作业仍显示最新状态，执行记录中保留原始超时时间。升级时排空在途作业并配套更新 Core 和前端，已有可信复查记录无需补写。回退后旧页面仍可能显示原始超时。

[0.80.2 发行说明](../../CHANGELOG.md#0802-2026-12-15)归档了快捷恢复与内置 ClamAV 修复。用含 ARJ 误匹配样本的备份验证从扫描到应用就绪的完整路径，并核对恢复文件摘要。Release PR 和正式发行说明须保留整镜像换版、已保存复查结果的生效条件及回退风险。该解析器修复随一体化镜像交付，病毒库自动更新和可选独立 Worker 使用的发行版软件包均不包含该修复。

[0.80.3 发行说明](../../CHANGELOG.md#0803-2026-12-20)须保留双架构依赖版本、ClamAV 签名病毒库来源和独立 Worker 配套升级与回退要求。核对两个架构的最终闭包与新工具链指纹，旧运行包不得沿用。

[0.80.4 发行说明](../../CHANGELOG.md#0804-2026-12-22)须保留 parse5 开发依赖的升级与回退风险、Buildx 本地推送行为及同标签重跑的缓存取舍。正式发布时核对两架构都使用本次选定的签名病毒库，清单创建前日库未满七天。分别记录镜像推送完成时间和构建步骤结束时间，确认不再向 GitHub Actions 导出构建缓存。

跨节点同路径恢复修复在 [v0.78.1 发行说明](../../CHANGELOG.md#0781-2026-12-10)中保留「备份与恢复」及「升级与回退」。发布验收覆盖两端独立文件系统、严格 SSH/SFTP、同一绝对路径输入、已占用目录拒绝及原版恢复点换版后的使用。新增的缺少来源证明场景随默认三浏览器矩阵核对执行证据，计数以实际收集和验证器合同为准。

[v0.78.3 发行说明](../../CHANGELOG.md#0783-2026-12-12)保留「备份与恢复」及「升级与回退」。验收新接收的快捷直接路径隔离恢复时，覆盖短期授权到期后继续执行、共享主目录并发暂存和网络中断时的进度提示。回退旧版后，已发出但未确认的操作可能显示为失败，重试前先核对目标目录和服务状态。
高延迟快捷恢复修复在 [v0.78.2 发行说明](../../CHANGELOG.md#0782-2026-12-11)中保留「备份与恢复」及「升级与回退」。发布验收使用已有合格恢复点、真实 SSH/SFTP 和受控高延迟，检查交付完整性、同一尝试续租、执行期限与连接中断、已占用目录保护及 Compose 启动。该版本新接收的直接路径作业受本次写入授权和执行时限约束；后续新接收作业的期限见[快捷恢复合同](../spec/domains/backup-repository.md#快捷恢复交付)。回退前完成在途恢复。修复随同版 Core、内置前端和交付工具生效，无新增运行配置或迁移。

Go 1.27.5、`x/net` v0.64.0、`x/crypto` v0.60.0 和 Core OpenSSH 10.2_p1-r2 与快捷恢复修复同版交付。发行说明须保留 GO-2026-7051 的修复范围、单镜像更换方式及可选独立 Worker 的匹配制品要求。验证实际 Core、Worker、supercronic 和恢复工具的编译器版本。回退旧镜像会恢复原有漏洞风险。

v0.78.0 的单镜像恢复随官方 All-in-One 镜像交付。发布 PR 和正式 Release 正文保留 [CHANGELOG 版本节](../../CHANGELOG.md#0780-2026-12-09)中的「备份与恢复」和「升级与回退」。说明覆盖内置资产处理、大文件扫描和文档转换、已有启用授权续用、宿主内核前提，以及数据库、密钥、备份与实际存储的保全。

v0.77.0 的快捷恢复随 Core、内置前端及 Linux 目标端工具的同版镜像生效。Release PR 和正式 Release
正文须保留 [CHANGELOG 版本节](../../CHANGELOG.md#0770-2026-12-08)中的「备份与恢复」和「升级与回退」，包含
按需 SSH 工具、可选 Compose 启动、迁移 104 使用后的降级限制和目标端已交付内容的处置边界。

v0.77.1 的首次恢复直接路径随同版 Core、内置前端及 Linux 目标端工具生效。发行说明须保留 [CHANGELOG 版本节](../../CHANGELOG.md#0771-2026-12-09)中的「备份与恢复」和「升级与回退」，包含按需扫描、已部署资产 Worker 的同步更新、迁移 105 的使用后降级限制和目标节点已交付内容的处置边界。

v0.76.2 的 Core 文件日志轮转见 [CHANGELOG 版本节](../../CHANGELOG.md#0762-2026-12-07)。发行 PR 与正式 Release 正文须保留默认保留策略、已有外部规则的处理方式和回退后的追加行为。

v0.76.1 的备份文件浏览原因说明见 [CHANGELOG 版本节](../../CHANGELOG.md#0761-2026-12-06)。发行 PR 与正式 Release 正文须保留该节的前端资源生效时点、无需迁移和回退后的提示行为。

v0.76.0 的 CI 取证、本地日志导入、SQLite 恢复文档及测试同步说明见 [CHANGELOG 版本节](../../CHANGELOG.md#0760-2026-12-06)。发行 PR 与正式 Release 正文须完整保留该版本节，包括证据认证范围、既有保全要求和维护工具回退边界。

v0.75.3 的 Go 与前端生产／开发依赖、SFTP 断线判定、BusyBox 安全更新及 CI 说明见 [CHANGELOG 版本节](../../CHANGELOG.md#0753-2026-12-03)。发行 PR 与正式 Release 正文须保留该节的生效、升级、回退及证据边界；签名构建输入采集、最终产品镜像 CI 和正式镜像发布分别验证。

v0.75.1 的多来源预检、minimatch 与 OpenSSL 说明归档于 [CHANGELOG](../../CHANGELOG.md) 对应版本节。
Core 换版后重新执行「检查来源」即可使用节点现有的绑定密钥。换版前排空在途预检，保留数据库、配置和匹配密钥。
从 v0.75.0 升级无需迁移。回退至 v0.75.0 会恢复原预检故障。

v0.75.2 的多来源备份文件预览修复和升级边界见 [CHANGELOG](../../CHANGELOG.md) 对应版本节。发行 PR 和公开 Release 须保留该节的预览行为、在途请求排空、已有恢复点的验收方式，以及无新增数据库迁移和回退后可能重现超时的说明。

退役 snapshot 消费者与旧 indexer 的清理说明须区分代码删除和数据处置：兼容读取仍返回 410，live restore 门控、历史表及已发布迁移保留，旧 `SNAPSHOT_INDEX_MAX_SECONDS` 不再有消费者；不得把清理写成新增恢复能力、历史数据销毁或撤销既有迁移限制。纯 `refactor` 按现行提交语义处理，没有正式 release 时将说明留在 `Unreleased`，待实际发行再归入目标版本。

保留策略与删除安全的入口回归迁移按 `test` 语义处理：真实 Coordinator、注册删除 adapter 与分页选择验收替换旧 helper 覆盖，不代表新增保留规则、删除权限或远端 Provider 能力。无 API、配置或 schema migration；保留既有版本的密钥、持久格式及降级限制。未生成正式 release 时，说明保留在 `Unreleased`，并核对同 SHA CI 与 Release Please；不要求为测试迁移单独生成镜像，也不将受控本地烟测记为 AWS live 或生产部署。

旧 Updater metadata 和 Provider 解码便利包装的断言迁移／死码清理同样按 `test`／`refactor` 语义处理：保留当前签名包、receipt、类型化发布证据和持久格式，不把内部源码 API 清理写成新增 wire 或更新流程。没有运行行为变化时不强制发版／镜像，说明留在 `Unreleased`；仍须完成正常 hooks、同候选独审、required CI 及合并后的同 SHA CI／Release Please 核对。

孤立 Handler 与旧 snapshot 列表执行器接口清理同样不强制制造正式版本或镜像：四路遗留读取仍为 410，节点远程执行路由仍未挂载，活 Restore、恢复错误处理和任务归档合同保持。没有公开 API、wire、配置或 schema migration 变化，不处置历史数据；说明留在 `Unreleased`，仍按同候选独审、正常 hooks、required CI 以及合并后同 SHA CI／Release Please 完成交付。

`ArchiveService.TryHardDelete` 的零消费者清理与归档断言迁移按 `test`／`refactor` 处理：真实 `Archive` 和任务删除路由承担任务／历史保全，HTTP 身份归属与数据库引用保护分别验收；保留策略审计、依赖拒绝、事务和调度边界，不新增硬删除、自动回收或 Provider 删除能力。历史模型、表和已发布迁移保留；无实际运行行为变化时说明留 `Unreleased`，仍须正常 hooks、同候选独审、完整 required PostgreSQL／CI、合并后同 SHA CI 与 Release Please，不额外制造版本或正式镜像。

孤立状态 validator、Task 能力便利投影与 mutable-head 内存投影的清理按 `test`／`refactor` 交付：现行服务转换、双引擎约束、Provider 准入／能力快照、真实观测持久化与公开 DTO 承担对应合同，不为旧测试新增 Command artifact 能力、Range 限制或观测流程。没有运行行为、公开 API、wire、配置或 schema migration 变化时不强制发版／镜像，说明留在 `Unreleased`；仍须完成同候选独审、正常 hooks、required CI 以及合并后同 SHA CI／Release Please 核对，不改写历史迁移或数据。

Content grant 与 Export item 的孤立转换／reset helper 清理同样按 `test`／`refactor` 处理：有效断言迁入真实 Broker／Reconciler 条件更新和 Coordinator Claim／Checkpoint 事务，保留活状态、fence／lease／字节／配额及 item-attempt 历史，不新增转换入口或 reset API。受控 spool 数据库夹具只证明事务与持久投影，真实服务执行另行记录；两者都不能外推完整远端读取／归档端到端。没有实际运行行为或依赖修复时说明留 `Unreleased`，核对完整 required CI、合并后同 SHA CI 与 Release Please，不额外制造版本或正式镜像；已发布迁移和历史数据保持。

孤立 `ScoreBackfill`／`CanReuseDerived` 及专属身份类型的清理按 `test`／`refactor` 处理：有效断言由真实 Runtime 收集／准入、Coordinator work key／interest／pull／slot、精确已完成 publication 查询和 Derived 上传／来源独立引用承担。既有输出 blob 物理去重继续保留，不把同 key 共用或相同输出字节等同 strong fingerprint 跨点跳过处理；现行 BackfillPolicy、RecentWindow／HistoryAgingStep 配置及有效性校验保留。usage 的单次收集统计不代表跨请求小时／Provider 活跃并发保证，澄清文档不等于已修复该差异。无运行行为、依赖、API、配置或 schema migration 变化时说明留 `Unreleased`，正常 hooks、完整 required CI、合并后同 SHA CI／Release Please 仍须完成，不额外制造正式版本或镜像；历史数据及已发布迁移保持。

第二十五轮调查在 SQLite／PostgreSQL 真实 Sink 第二次上传相同输出时复现 `upload.staging_id` 唯一约束冲突；该轮清理只闭合具名死码与有效断言迁移，未修复配额描述差异和重复输出问题。后续持久化修复须独立完成数据保全、双引擎迁移、真实 Sink 验收与正常正式发行，不能将存储层 blob 去重或预置跨点引用测试写为实际跨点双发布通过，也不能修改已发布迁移或删除历史数据凑验收。

共享输出修复的发行说明须包含 schema98 的 N:1 物理 blob 与独立上传／产物／来源授权、流式加密回放、新密钥代次与旧 inode 保全、最终事务授权及 Search 锁序。升级前暂停准入、停止并排空旧 Core／Worker 和全部发布／撤销／清理／对账 owner，保全数据库、密文、配置及匹配密钥，禁止混跑；共享后重复 staging ID／manifest digest 阻止98回退，SQLite 未知依赖也须拒绝。保留历史 upload／artifact／reference 和已发布迁移，回退旧运行代码会恢复缺陷；真实 Sink／Search／Unix HTTP、双引擎事务与受控 source／parser／Provider 的证据边界分别说明。正式 Release PR、versioned CHANGELOG 与公开 Release 正文须同时保留这些边界。

持久后台配额修复的正式 Release PR、目标版本 CHANGELOG 与公开 Release 正文还须包含 schema99 的数据／密钥保全、全部旧 Core／Worker 停止排空与禁止混跑、精确来源元数据回填及无历史补收费。新额度仅从升级后新后台 job 创建开始计，预计输入字节不等于网络字节；同 job 重试不重收、取消不退费、当窗设置更新不清空累计。charged 历史（含零字节）或账本使用会阻止99回退，98共享后的降级限制仍独立保留；不得删除历史对象或已发布迁移绕过。回退旧运行代码恢复缺陷，需配套一致备份、配置和密钥。本次属于实际运行修复，按正常正式发行，不套用第二十五轮纯清理无需发行的判断；本地真实组合证据仍不外推 parser、所有 Provider、AWS live 或生产部署。

上述共享输出、持久后台配额及同批测试／清理的完整行为与升级说明归档于 CHANGELOG `0.73.17` 版本节。该发行 PR 与公开 Release 正文须保留完整版本块，包含 schema98／99 的独立降级限制、数据与密钥保全、旧 owner 排空和证据边界；第二十五轮当时未修复的观察作为历史保留，不与本版修复混淆，也不将纯清理另称为运行能力变更。

Core 的 `rsync 3.5.0-r0` → `3.5.2-r1` 是实际运行依赖安全更新，修复 Trivy 报告的 `CVE-2026-119741`（修复门槛 `3.5.2-r0`，官方两架构当前后续修订为 `r1`），须按 `fix` 完成正常发行，不能套用纯清理无需版本的判断。发布说明保留原生双架构输入采集／验签／禁网重放及最终镜像扫描边界；更新须重新构建并替换 Core，先保全数据库、匹配密钥、配置和备份副本并排空旧 Core 在途任务。输入锁变更不修复已启动旧进程或外部节点，回退旧镜像恢复已知漏洞；无新增 API、配置或 schema migration，既有降级限制不变。同次完整采集实际带来 Worker 传递 `glib 2.86.3-r0` → `2.86.5-r0`，必须同步生成的完整 APK 投影并推进 toolchain／pipeline 指纹，Core／Worker 同源重建、重新取得双架构 runtime closure、attestations、签名 bundle 和 proof，先排空旧 Worker 在途处理再配套切换及回退。该传递变化不等同另一个已证实的漏洞修复；既有显式 root inventory 不新增 glib，完整输入身份由真实 manifest 投影承担。

后端 lint 的 CI 安装渠道改为固定 action 的 `install-mode: goinstall`，使用当前 Go 工具链安装同一 `v2.14.0`，不依赖 GitHub Release 二进制资产；Go 模块获取渠道仍可能不可用。固定版本、配置 schema 校验、全范围 lint、缓存、注解和失败门禁保持，仍须取得新候选的完整 required CI 与合并后同 SHA CI；新候选 CI 实际执行前不宣称此前安装失败已解决。此项仅涉及 CI，无新增 API、运行时配置或 schema migration。

上述 Core Rsync 安全更新、Worker 输入同步与 CI 安装调整，以及孤立状态／能力／观测投影、Handler／旧 snapshot 列表接口、测试迁移／未用解码包装三组清理的完整四部分审阅说明，已归档于 CHANGELOG `0.73.16` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留全部四部分及其升级、排空、回退和历史数据保护边界，纯清理不单独制造版本。

Core Compose 自测的 APK 检查完整消费输入、避免 `pipefail`／SIGPIPE 假阴性的修复仅属测试，说明留在 `Unreleased`，不因此单独制造运行版本。已发布 tag 保持不可变；后续测试修复提交与原发行源码的 CI／镜像证据分别记录，不能用新主线 CI 替代原发行 SHA 的完整准入，也不能将一次恢复成功写成此前从未失败。

Recent 内容访问修复的发布验收须覆盖同 grant 首个持久成功 GET、并发 Range 去重、失败不补录、owner 隔离及 clear/replay，并实际运行 required-PostgreSQL 库存中对应的三个 content 子路径。发布说明保留有限预览/Range 不代表整文件下载完成、有界尽力漏记和必需内容审计不降级的边界；新逻辑仅在新版 Core 后续成功请求生效，不回填历史，已有成功 GET 的 grant 不重新记录。无新增 API、配置或 schema migration，保全数据库、匹配密钥与配置，正常换版前排空旧 Core 在途内容请求；回退会恢复缺触发的问题，不删除已有 Recent 或解除既有迁移/恢复限制。真实本地 HTTP、双引擎与浏览器验收不代表 AWS live、生产升级或远端恢复。

上述 Recent 修复与此前保留/删除安全回归、退役快照及未用代码清理的完整说明归档于 CHANGELOG `0.73.8` 版本节。该发行 PR 与正式 GitHub Release 正文须保留三部分全部行为、生效和升级边界，不将原 `Unreleased` 的已交付条目留在版本节之外。

真实恢复修复的发行说明须同时覆盖目录 capture 后非空子项保全、枚举／关闭失败、有界目录检查、取消独立中断 transport 和晚到资源 join，以及 SSH usage 不改变策略 revision。PostgreSQL 期限与 committed Rsync 元数据只在数据库表示边界投影，原签名时间、manifest 与旧租约不改写、不延长；发布完整认证后才置 online。旧 Rsync none/weak Catalog 代次由后台按原退避重建，失败保留旧 active，旧引用不改写。

同版必须配套切换 Core／Worker 的 activation v2 与 trailer 终态合同，排空旧进程；malware stat/range profile 推进 pipeline 指纹，旧证据需重新处理，并重新取得匹配 Worker 二进制的两架构 closure／签名 bundle。canonical malware 格式不变；这些 Worker 子功能无新增配置或 schema migration，不改写已发布迁移。同版本的 Catalog 扫描状态迁移须另行说明。保全数据库、密钥、配置和备份副本，回退整套匹配版本会恢复旧缺陷；换版不能撤销远端副作用或解除未知写入保护。SQLite/PostgreSQL 真恢复、真实 HTTP/SSH/持久状态、sandboxed scanner、required CI 与正式镜像证明分别闭合；受控 Processing 输入不冒称实际 scanner、其他 Provider、AWS live 或生产部署认证。

该恢复补充还须说明持久工作流期限与短时观察新鲜度的区别、每次新许可／成功投影的重新观察与事务重验，以及已改变的 in-place anchor 如何依完整 checkpoint 历史继续。isolated 不再探测无关同名路径；旧 path-derived 计划／快照不重写、不续期，新尝试创建新计划。认证覆盖／删除残留矛盾保持 unresolved，限制性失败记录不要求目标仍满足成功条件；不将此修复写成新增自动 crash adoption、远端锁或副作用撤销保证。

同版还须覆盖 isolated sealed 结果的后台补发与到期清理、unknown 分类及精确 step-up 下载，明确 workspace 原 24 小时期限不延长，disabled 只维护清理，不发布结果。exact-mirror 先写后删但不重写 canonical ordinal/digest；请求构建按当前锁定历史认证，明确 pre-dispatch 且未 armed 的失败显示 `pre_write_failed`，不能用于已执行、可能写入或未知远端结果。新增公开分类要求 Core/web 同版切换，不新增 schema、配置或自动 crash replay。完整到期验收使用真实期限及独立进程；运行中或仅完成 capture 的证据不能记为删除完成。

本轮 Catalog 公平性修复新增独立扫描状态及创建时间／ID 索引迁移，迁移 head 只在后端 README 维护。发行说明须解释有限高水位窗口、跨重启／实例推进及晚到点下轮访问，提交后未派发可在后续 sweep 重访，不是持久投递队列。启动缺表／种子或结构／状态漂移拒绝且不修复。升级按正常停止、排空流程配套切换 Core／Worker／web；使用后回退此迁移仅丢失可重扫进度，不删除 Catalog 代次、备份或授权证据，再次升级重建空闲种子，旧 selector 会恢复饥饿缺陷。既有备份、Recovery 与稳定身份迁移的降级保护继续适用，不得把局部无 schema 变更扩大为本版本无迁移。

上述真实恢复、Catalog 扫描、Worker 输入完整性及同批 lint 工具链修复的完整说明归档于 CHANGELOG `0.73.9` 版本节；该发行 PR 与正式 GitHub Release 正文须同时保留这两组行为和升级边界，不能只保留自动生成的提交摘要或将已交付条目留在 `Unreleased`。

Export 真实归档修复的发行说明须包含非文件原始空 fingerprint 与可选 MIME、创建／下载 proof 的登录 session 绑定、续租读取及过期调和所有权、ready 取消容量结算和测试专用包装退役。明确新逻辑在新版 Core 后续操作生效，换版前排空旧 Export／下载操作，并重新取得这两个 action 的 session-bound proof；不得将正常换版描述为解除旧进程的阻塞读取或延长原任务期限。

该修复新增双引擎 Export fingerprint 约束迁移；SQLite 额外索引、触发器或外部外键在升级写 dirty 前拒绝，降级也受结构保护。保留行出现旧约束不接受的空 fingerprint 时，迁移元数据及 down 均拒绝；旧兼容行且结构允许时可回退本迁移，其他历史迁移限制仍独立适用。发行 PR 和正式 Release 必须保留这些边界、数据库／密钥／备份保全及回退恢复缺陷的说明；本地真实 Rsync／认证 HTTP／双引擎期限验收不等于其他 Provider、AWS live 或生产部署。

同批 Expat 安全更新须保留 CVE-2026-117610／CVE-2026-118370 与 `2.10.0-r0` 的修复关系、Core／Worker 显式锁定及 supercronic-builder 传递包更新。实际重新采集仅改变 Expat 包，基础镜像、其余安装包、安装器和可信密钥不变；原生双架构输入验签、断网重放与安装后扫描不能替代最终镜像验收。Worker inventory 与 APK 投影变化会推进工具链及 pipeline 指纹，须排空旧处理并配套更新 Core／Worker、最终闭包和签名运行包。此依赖修复本身无配置或 schema migration，不能覆盖同版 Export 的迁移边界；回退旧镜像恢复已知漏洞。

同版全局／Policy 任务期限回归测试使用标准虚拟时间，保留真实定时器、执行器准入及持久终态断言；该变化仅限测试，不改变生产预算、优先级或原截止期限。
同版 CI race 的每包测试进程预算显式为 20 分钟，保留完整并发敏感包列表和竞态检查；该预算不改变产品期限。仍须取得最终提交的完整远端 CI 成功，才能继续合并与发布。
Export 下载取消回归在释放 writer 前等待读取 context 确实取消；持久 `draining` 只证明撤销已提交，不证明取消信号已送达。生产撤销顺序和错误分类不变，原有字节、终态与 drain 断言保留。

上述 Export 真实归档、Expat 安全更新和任务期限与交付取消回归验证的完整说明归档于 CHANGELOG `0.73.10` 版本节；发行 PR 与正式 GitHub Release 正文须保留三部分全部升级及回退边界。

备份资产启用与切换恢复围栏修复的发行说明须包含内层持久化补偿去重、内层 `restore` 失败向 `ErrFeatureTransitionCompensation` 与 `featureTransitionFenced` 的传播、补偿失败先置 `contentReady`／`searchReady` 未就绪、受围栏态拒绝 GA 就绪／盘点／确认及降级就绪／准备，以及 `ga.EnablementGate` 与 `settingsFeatureTransitionOnly` 测试包装退役。明确直接设置、删除覆盖值恢复环境默认、配置导入三入口执行同一门禁，区分补偿成功在线恢复与补偿失败保持关闭且须重启恢复；保留 `EvaluateEnablement`、`DatabaseReadiness` 和 `forbiddenGAMutations` 保护。该修复无新增公开 API、运行时配置或 schema migration，不覆盖既有迁移降级限制；新逻辑在新版 Core 后续切换生效，回退会恢复重复回滚与围栏遗漏缺陷。

上述备份资产启用门禁、运行时恢复围栏与测试包装收敛的完整说明归档于 CHANGELOG `0.73.11` 版本节；发行 PR 与正式 GitHub Release 正文须完整保留该节全部行为、生效与回退边界，不能只保留自动生成的提交摘要或将已交付条目留在 `Unreleased`。

Rsync 版本化激活只读根重验与历史准备死码收敛的发行说明归档于 CHANGELOG `0.73.12` 版本节：须包含首次合法预检保留创建／重验专属 `<target>.xirang-rsync-v1` 受管根、激活重验改用 `RevalidateRsyncManagedRoot` 与 `openRsyncManagedTreeReadOnly` 实现移走受管根或缺失控制目录时零磁盘新建副作用 `409` 拒绝，以及退役 `prepareManagedRsyncActivation` 死码并保留 `managedRsyncBindingDocumentV2`。无新增 API、配置或 schema migration，换版前排空在途预检／激活（重启后重新预检），回退会恢复缺失路径重建目录缺陷。

Rsync 版本化首次预检前置路径分离校验的发行说明归档于 CHANGELOG `0.73.13` 版本节：须包含在 `BootstrapRsyncManagedRoot` 前调用 `ValidateRsyncManagedRootBootstrapSeparation` 对 `<target>.xirang-rsync-v1` 与 `legacyTarget`、`sourcePath` 执行词法与只读 VFS 分离校验（`ENOENT` 时不创建目录），确保重叠来源被移走后首次预检返回 `409`、不签发票据、不在来源原路径重建受管根或写入控制文件且旧目标／绑定／恢复点不变，同时保留正常独立来源首次预检创建专属 `<target>.xirang-rsync-v1` 受管根的正向行为与既有 `ValidateRsyncManagedRootSeparation` 重验。无新增公开 API、配置或 schema migration，换版前排空在途预检／激活（重启后重新预检），回退会恢复首次预检先建目录再校验分离的缺陷。

Catalog 状态与证据投影及死码收敛的发行说明归档于 CHANGELOG `0.73.14` 版本节：须包含新增 `authorizedPublicPoint` 使缺少来源观测（`observed_at IS NULL`）的可变恢复点在 `catalog-status` 正常投影 `staleness.status = "unknown"`（HTTP `200 OK`）并在 `evidence` 正常返回四节证据视图（HTTP `200 OK`），同时保留 `GetRecoveryPoint`／`ListRecoveryPoints` 的 `ToRecoveryPointDTO` 校验，以及移除 `ParseCoverageStatus`、`ParseStalenessStatus`、`ParseEvidenceLayerStatus` 无生产调用解析函数并保留 `ParseFingerprintStrength` 与四类真实入口回归边界（`catalog-status` 对异常代次状态／错误码以 `ErrUnknownInternalState` 闭合拒绝、`evidence` 四节对未知枚举／字段值收敛为 `status = "invalid"` 且不泄露内部值）。无新增公开 API、配置或 schema migration，换版前排空在途请求，回退会恢复缺少来源观测的可变恢复点查询返回 `400` 的缺陷。

以下节点预览、迁移目录比较与安全依赖更新的完整说明归档于 CHANGELOG `0.73.15` 版本节，发行 PR 与公开 Release 正文须保持该节的全部升级和回退边界。

节点文件预览打开句柄恢复重验、节点迁移目录比较死码收敛、`golang.org/x/net` 与 Alpine 双架构构建输入安全更新的发行说明须包含：在 `(*FileHandler).GetNodeFileContent`（`GET /api/v1/nodes/:id/files/content`）完成 SFTP 读取与 `handle.Close()` 后，新增 `verifyNodeFilePreviewOverSSH` 复用同一 `*ssh.Client` 连接在远端从 `/` 经 `accessRoot.Path` 起以 `(O_PATH | O_DIRECTORY | O_NOFOLLOW)` + `dir_fd` 逐级遍历打开目标普通文件（`O_RDONLY | O_NOFOLLOW`），核验目录链与文件 `fstat` 身份稳定性、文件大小、读取字节数与 SHA-256 摘要，阻断“打开时将目标文件或中间目录替换为根外同尺寸／同秒级 `mtime` 软链接、打开后立即恢复原根内路径”导致的根外内容泄露（闭合返回 HTTP `502` `"文件在读取期间发生变化"` 并记录 `stage = "post_check"`、`outcome = "failure"` 审计），同时保留根内合法路径（含 `..` 前缀合法文件名与 `0111` 仅遍历权限目录）、根内软链接、节点归属检查与开发环境开关边界；移除 `node_migrate_handler.go` 中零生产调用的 `directoryTreesEqual` 包装，保留 `snapshotDirectoryTree` 与 `directoryTreeSnapshotsEqual` 并沿真实 `POST /api/v1/nodes/:id/migrate` 覆盖等长字节篡改、元数据漂移与复制期间源目录变更的事务前拒绝；将 `golang.org/x/net` 从 `v0.60.0` 更新至 `v0.62.0`（修复 CVE-2026-78661，同步 `unix.LandlockRulesetAttr.Handled_access_fs`）；以及通过原生双架构采集更新 `deploy/build-inputs/lock.json`、八份 manifest 与 Worker 投影（Alpine 3.24 构建阶段锁定 `musl=1.2.6-r3`、`musl-utils=1.2.6-r3`、`zlib=1.4-r0` 修复 CVE-2026-107891／CVE-2026-85091，Alpine 3.23 运行阶段锁定 `musl=1.2.5-r24`、`musl-utils=1.2.5-r24`、`zlib=1.4-r0`、Core `openssh-client-default=10.2_p1-r1` 修复 CVE-2026-107891／CVE-2026-119709／CVE-2026-22184／CVE-2026-27171／CVE-2026-85091，并同步已移除旧包的 Core `tzdata=2026f-r0` 与 Worker `font-noto=2026.11.01-r0`）。明确节点文件预览要求远端节点支持在同一 SSH 连接上执行 `python3`，Worker 工具链及 pipeline 指纹随新 inventory 与 APK 投影推进，须排空旧 Core／Worker 在途请求与任务后同源重建并配套切换 Core、Worker、两架构闭包与签名制品，无新增公开 API、配置或 schema migration，回退会恢复打开句柄在路径恢复后返回根外文件内容的缺陷及上述旧依赖漏洞风险。

发布说明的归属以目标版本标题为边界：将完整的“行为与升级说明”移到目标版本节内，并清空已交付的 `Unreleased` 条目。仅在 CHANGELOG 顶部保留警告不够；合并前和发布后都须核对目标版本及 GitHub Release 正文实际包含这些警告。

Release Please 自动插入版本标题时可能将原有升级说明留在 `Unreleased`，生成的 PR 正文也可能只有提交摘要。此时原样移动 CHANGELOG 中已审阅的说明，并同步 PR 正文的目标版本节；两处都保留完整风险边界，再提交补充变更。
SSH 轮换预验证与同批安全补丁的说明作为一个完整版本节归档，不拆散业务升级边界和工具链回退风险。
若本版本同时补齐历史 Release 正文，须分别保留历史说明修订与本次新版本发布的边界；历史正文修改不重发历史镜像，也不能替代本次版本的构建、扫描、标签提升和证明验收。

同步后重新读取远端 PR 正文，将其版本说明与 CHANGELOG 的目标版本节逐条比对；不能仅凭编辑命令成功或本地文件正确就视为远端风险说明完整。版本发布后再对 GitHub Release 正文做同样核对，分别确认文件归属、PR 生成输入和最终公开说明。

镜像软件包锁定补丁的目标版本说明还须保留新锁定版本、同源 Core/Worker 重建、架构匹配的闭包及签名运行包更新要求；不能将包可安装或本地单架构构建成功等同于正式双架构发布通过。
Core 专属依赖修复应明确其范围，不能套用共享依赖的 Worker 指纹更新要求。c-ares `1.34.8-r0` → `1.34.9-r0` 须保留旧锁定不可安装、Core 重建替换后生效、回退恢复旧依赖风险、无新增配置或迁移的说明；它不属于 v0.73.2 的说明勘误，不回填到旧 tag，也不因此修改 Worker inventory。
Core curl `8.22.0-r0` → `8.23.0-r0` 同样保留不可安装旧锁定、同版本 libcurl 更新、整镜像重建替换和回退边界；不修改 Worker inventory，无新增 API、配置或迁移。若同时交付 zod `4.6.5` → `4.6.6`，另行保留开发环境重新安装、后续 lint 生效及回退工具链风险，不将开发依赖公告解释为生产应用可利用路径。
同批 Core Brotli 修复须保留 `brotli-libs` 从基础镜像的 `1.2.0-r0` 显式升级至 `1.2.1-r0`、CVE-2026-111497、整镜像替换后生效与回退恢复旧库风险；不得将 curl 更新成功等同于所有传递依赖均已修复。
共享 CGO 构建包 `musl-dev` 的 `1.2.6-r2` → `1.2.6-r3` 修复则须同步 Core/Worker 与生产 inventory，并按新指纹重新生成两架构闭包、签名运行包和 proof。发布说明保留旧锁定不可安装、重建替换后生效、切换前排空旧 Worker 在途处理及配套回退要求；无新增配置或 schema migration，不将 builder 补丁描述为运行镜像 libc 升级。
同一版本同时包含 Core 专属包、共享构建包及前端测试工具补丁时，按各条目分别保留影响范围和生效条件，再完整归入目标版本；不得将某一项“不改变 Worker inventory”的结论扩大到整个版本。
0.73.6 的 Worker Python 补丁须保留 `3.12.15-r0` → `3.12.16-r0`、CVE-2026-115557，以及四个 Python 子包的双架构完整输入更新。显式 root 与输入投影改变 Worker 工具链指纹，必须同源重建 Core/Worker，更新架构匹配闭包、签名 bundle 与 proof，排空在途处理后切换；CI 临时签名 fixture 不等于生产签名制品。本依赖补丁无新增配置或迁移，配套回退会恢复旧漏洞风险，且不能覆盖同版本业务迁移的降级限制。

人工补齐 Release PR 时，先核对 manifest 的目标版本与 CHANGELOG 版本标题一致，再原样迁移已审阅的升级警告；不要为了移动章节改写上一发行版的保留/删除边界。编辑 PR 正文必须保留 Release Please 生成的首尾标识及分隔符，只更新中间版本说明，否则合并后可能无法识别发布。该补充提交仍走提交钩子与 PR required checks，不直接修改正式 tag。已合并 PR 的正文编辑仍可能触发 CI；按[事件分类和并发规则](automation.md#actions-与-ci)核对运行及原 `push` CI 状态，不能用 PR CI 或 metadata 检查代替同 SHA 发布准入。历史运行重跑仍遵循其原工作流定义。

已发布版本若遗漏上述说明，通过文档 PR 将已审阅条目归入对应历史版本，并同步现有 GitHub Release 正文后重新读取核对；这是发布说明勘误，不修改版本号、移动或重打 tag，也不重新发布镜像。

[Publish Docker Images](../../.github/workflows/publish-images.yml)监听 `release.published`，按以下顺序发布：

1. 从发布工作流自身的不可变提交加载验证策略，一次解析并冻结源码 SHA。
2. 等待同仓库 `main` 同 SHA 的最新 `push` CI 成功，默认最多 90 分钟。准备作业超时为 120 分钟，包含检出和扫描器选种。按冻结源码的 `ci.yml` 核对当前 attempt 的完整作业、关键步骤、身份和执行时间，包括该版声明的分片、汇总、浏览器、构建、扫描与 `CI Complete`。历史版本按当时工作流核验。缺项、重复、异常跳过、失败、取消、读取不完整或核验期间运行变化均阻断。较早成功、PR 或 metadata 不能替代最新主干结果。重跑选择 **Re-run all jobs**，发行取证仍保留 PostgreSQL [完整归档](automation.md#可恢复-ci-取证)。
3. 在原生 amd64/arm64 runner 分别构建并按 digest 推送。对内置 Worker 镜像，各平台按 digest 拉取刚构建的镜像，运行大归档扫描验收，并用显式 `TRIVY_PLATFORM` 扫描同一 digest。重发早于内置 Worker 的历史源码时继续执行平台漏洞扫描。
4. 提升 multi-arch manifest/tag 前按相同规则再次验证冻结 SHA 的最新 CI，此时不等待 pending。只有全部平台任务成功才发布正式标签。清单作业使用 Docker 内置驱动，通过 `buildx imagetools` 合并已扫描的平台 digest 并读取发布摘要，无需另起 BuildKit 容器。
5. 发布后生成 provenance attestation 和摘要，记录源码 SHA、CI run、平台 digest 与扫描结论。

正式发布和手动重发均按架构读取可用的 GitHub Actions 构建缓存，不再向该缓存导出构建层。不同发行标签无法直接复用彼此写入的缓存。同一标签完整重跑时，若没有可读缓存，两个平台会重新构建。仅重跑清单作业时仍使用已上传的平台 digest。

本地 `make docker-push` 需要 Buildx，从当前工作区按 Docker 服务端架构重新构建并直接推送，不再使用已有的同名本地镜像。无需先运行 `make docker-build`。构建可复用缓存，冷构建会增加时间和下载量，推送后不保证更新本地标签。单架构和多架构推送都要求严格输入锁，只有明确设置 `TAG_LATEST=1` 才可推送 `latest`。

发布工作流使用 Docker Hub 凭据登录；各平台将 digest 作为短期 Actions 制品传给
manifest 作业，制品传递成功本身不证明正式标签已发布。相关 action 固定完整 SHA，
版本和运行时维护规则见[仓库自动化](automation.md#actions-与-ci)。
镜像发布与 Docker Hub 描述同步统一使用同一 checkout 补丁版本。镜像发布分别签出
工作流自身的 `github.workflow_sha` 和已验证的源码 SHA。manifest 作业将验证策略
签出到 `.release-policy`，该次 checkout 不持久化凭据。

当前 Trivy 设置为 `severity: HIGH,CRITICAL`、`exit-code: 1`、`ignore-unfixed: true`：扫描识别且已有修复版本的高危/严重漏洞阻断正式标签，未修复漏洞被过滤。不能将通过结果解释为不存在任何高危漏洞。基础镜像或包漏洞阻断时，更新来源并重新走 PR/release；不得降低 severity、添加临时 ignore 或绕过扫描。Actions pin 和依赖维护见[仓库自动化](automation.md)。

安全包版本锁定补丁的发行说明须指出替换的旧版本、固定的新版本及镜像重建要求；回退旧镜像会同时恢复旧依赖及其已知漏洞，不能仅按应用行为判断回退风险。

SSH 轮换预验证版本同时包含 `golang.org/x/net` v0.59.0 → v0.60.0、
Go 1.27.1 → 1.27.2 和 Core TIFF 4.7.1-r0 → 4.7.2-r0 安全更新。
发布须同源重建 Core/Worker/supercronic，重新生成匹配架构的闭包、签名运行包和证明，
并保留 CHANGELOG 中的升级与回退风险说明。

### 持续 CI 与正式发布证据边界

持续 CI 的 Core `docker-build` 仅在原生 `amd64`/`arm64` runner 上构建并加载本地
镜像：`push: false`，无 Docker Hub 登录或发布凭据。它会核对本地镜像的
OS/架构和 Buildx image ID，对该 ID 运行内置扫描器的大归档验收和显式 `TRIVY_PLATFORM` 漏洞扫描，并运行架构专属 Compose readiness smoke。结果对应候选源码的双架构构建、扫描和临时运行。正式镜像的推送及证明见上文发布流程。

只有本手册上文发布顺序中的正式工作流，才能证明按 digest 推送、远端 digest 扫描、
multi-arch manifest/tag 提升、发布凭据使用和 provenance attestation。交付记录必须
分别列出持续 CI 的 no-push 结果与正式发布的 digest、凭据使用范围及 attestation
结果；不得用 CI 的本地 tag 或绿色 Compose smoke 替代任一正式发布证据。

告警升级只读预演的发行候选还须通过 PostgreSQL parity 中必选的
`TestEscalationPreviewPostgres`，核对两种模式的只读一致性快照与连接取消清理；
该门禁与 SQLite、真实后端 Chromium 验收互补，不能用无 DSN 的跳过结果代替。
完整行为与升级说明归档于 CHANGELOG `0.70.0` 版本节；Release PR 与最终
GitHub Release 正文须保留手动快照、非发送证明、同版本 Core／页面切换、
无新增迁移及回退边界，不将只读诊断解释为生产投递或生产部署验收。

持续监控发布直至结束。标签推送发生在 attestation 之前，因此后置证明失败时可能已有公开镜像；核对失败步骤及 digest，不能把 workflow 失败等同于完全未发布。交付声明区分 GitHub Release、镜像、证明与实际部署结果。

## 升级说明必须覆盖的风险

[0.82.0 任务体验更新](../../CHANGELOG.md#0820-2026-12-26)不增加数据库迁移或部署配置。前后端同步更新后，修复前的失败可在执行记录中查询。旧版界面可能继续显示旧失败，降级会失去任务当前节点、演练原始来源和沙箱的联合归属检查。升级前按现有流程排空旧写入者，保全数据库、配置和独立副本。

[0.81.4 发行说明](../../CHANGELOG.md#0814-2026-12-25)沿用迁移 107。核验升级结果时，先比对 `/api/v1/version` 与发行提交及实际镜像，再区分版本升级和管理员确认的任务修复。仅服务就绪不能证明某份旧文件已核验或可恢复。

正式发布 All-in-One 镜像时，在准备阶段固定一次 UTC 构建时间。两种架构均使用同一版本号、完整源码 SHA 与构建时间，发布前通过隔离实例的 `/api/v1/version` 与构建输入逐项比对。重发尚未支持元数据注入的历史源码时保留其原有行为。未提供发布参数的开发构建仍使用 `dev`、`unknown`。

[0.81.3 发行说明](../../CHANGELOG.md#0813-2026-12-25)记录迁移 107 的回退边界。升级前排空旧写入者，保全控制面数据库、配置、匹配密钥和独立备份副本。首次记录运行诊断也会触发降级保护，不能假设尚未手动修复任务就可以直接降级。触发后须用升级前成套副本回退并核对后续新增数据。

[旧版数据库任务修复](../admin/backup-recovery.md#旧版数据库任务修复)需要管理员确认，保留旧文件并另占新目录空间，默认暂停且不重放排队计划。原件下载依赖备份资产服务、有效扫描证据、二次验证和票据预算。说明应区分历史校验、当前文件核验与实际导入验证。

0.81.3 的验收范围见 [#838 的源码 CI](https://github.com/xiangnan0811/xirang/actions/runs/51715821509)。PostgreSQL 必跑项从最终导出物恢复到独立实例并核对业务数据与角色。浏览器大文件用例使用受控 HTTP 响应，票据集成用例使用合成的扫描证据。两项不能合并表述为真实生产文件已通过扫描和恢复。

[0.81.2 发行说明](../../CHANGELOG.md#0812-2026-12-24)保留首次大额下载、空闲停止与在途任务排空的区别，并说明独立 Worker 的 seccomp 配套文件、同源签名制品和迁移 106 的回退边界。

[0.81.1 发行说明](../../CHANGELOG.md#0811-2026-12-23)保留文件交付、应用就绪和业务核实的区别，说明跨 UID 接管、原件与 ZIP 取回、历史未决发布及迁移 106 的回退边界。Rclone 验收范围为 SFTP。

[0.81.0 发行说明](../../CHANGELOG.md#0810-2026-12-23)归档了历史备份保护与普通版本化 Rsync 断源恢复说明。发行 PR 和公开 Release 均须保留节点删除保护、历史点不回填、SSH 信任、Python 3、文件系统隔离和来源白名单限制。升级前保全控制面数据库、配置、匹配密钥及仓库副本。自动迁移 106 在首次创建使用新字段的待发布点后禁止直接降级，删除恢复点也不会解除保护。回退旧版须使用升级前备份并说明该备份之后的数据时间边界。

[0.80.5 发行说明](../../CHANGELOG.md#0805-2026-12-23)归档了[应用感知备份](../admin/backup-recovery.md#应用感知备份)修复。发行 PR 和公开 Release 均须保留数据库备份及升级与回退说明。明确 Redis 备份账号需要 `INFO`、`CONFIG GET` 和 `BGSAVE`，缺权限会失败且不会自动提权。旧备份缺失的数据不会自动补齐。核对八种内置模板的恢复证据时，必须从最终备份导入独立空实例并读回本次新增的业务记录。

根据候选改动查阅[任务与恢复等领域合同](../spec/domains/README.md)及[运维恢复手册](../admin/backup-recovery.md)，将受影响条款写进该版本说明：

- 数据库和加密密钥、备份副本及必要日志/游标的保全，旧 Core/调度器/执行器是否须排空。
- 新迁移的不可逆数据和降级保护；迁移号相同不证明执行器可安全降级。
- 不可逆的备份职责收敛还必须说明 STOP/排空全部旧 Core、scheduler、executor、collector、notification worker，使用旧版匹配二进制和全套旧密钥的隔离实际恢复演练，SQLite 离线与 PostgreSQL 手动 stop/drain，删除/保留的数据边界以及 Alert 投递 `unknown`/`feature_retired` 围栏；不得把替换镜像或 down SQL 写成回滚。
- 多次不可逆退役必须分别说明删除范围、来源告警集合和版本下限，不能将后续行为追溯到历史发行版。例如 `backup_focus_retirement` 的节点监控/日志/看板退役与后续 `service_monitor_retirement` 的两个服务监控表删除是独立边界；共用投递围栏不意味着来源集合相同。发布说明保留历史版本原义，并按引擎准确区分整库恢复、恢复副本启动和远端 Provider 文件恢复的实际验收证据。
- 恢复准入、未知写入 hold、人工协调及配置导入补偿的边界；不得用降级、删记录或改配置绕过保护。
- Core 与可选 Worker 的源码和工具链指纹一致性、文件系统隔离能力及容量要求。
- 涉及 Rsync 捕获流程时，说明 Core 暂存空间需求（含增量基准快照）、源文件变化的失败语义、带宽限制作用范围及本地隔离 helper 版本要求，并区分文件级证据一致性与活动数据库的事务一致性；不能把修复前者表述为已解决所有在线备份失败。
- 旧版 Rsync 捕获的压缩与权限修复需说明从新 Core 启动的新任务起生效。补齐的所有者权限位随 Core 备份副本保存，恢复可能带回这些位，源节点权限不会在备份时被修改。旧执行器回退会恢复旧行为，镜像回退不会复原已写入的权限。此次修复无数据库迁移，修复前的校验异常记录需要新一轮成功备份才能建立可恢复代次。
- Rsync 备份首次使用修复须说明新页面提供显式文件预览接入，新 Core 返回脱敏预检原因，二者随同一版本切换。SSH 源仍可连接 Core 可读的本地备份目录以预览当前副本，版本化预检仍需要 Core 本地源和目标。无新增数据库迁移，回退旧版会恢复通用错误和空态，但已关联的仓库与已提交恢复点继续保留。
- 修复动态配置消费方时，说明先前已保存但未生效的数据库覆盖值会从何时生效；涉及历史清理时，升级前须核对保留窗口、保全数据库与密钥，明确当前轮 cutoff、下一轮设置生效和已删除数据不可恢复的边界。紧急备份或终端认证修复须说明新旧前后端切换、在途操作排空和重新验证要求，不能将换版描述为原子撤销已提交任务。
- RecoveryPoint 生产者历史保全修复须说明：任何存续 producer-run 引用优先于普通 TaskRun retention，可能导致执行历史长期保留；不回填 NULL producer、不恢复已删历史、不改变显式删除语义。新版保护只约束新版 Core 的后续自动清理轮，升级须排空旧清理操作并保全数据库与密钥；回退旧版会重新引入引用丢失风险，不能把无迁移或本地消费者 smoke 写成生产恢复已验收。
- 配置读取完整性和通知统计口径修复须区分配置何时参与校验、历史记录是否改写与 UI 请求状态何时生效；不将逐项有效值读取写成原子快照，也不将忽略迟到响应写成取消网络投递。按[启用合同](../spec/domains/backup-enablement.md#设置锁序前瞻配置与工作所有权)与[告警合同](../spec/domains/alerting-health.md#投递统计与窗口状态)核对升级说明。
- 通知页未解决告警统计的升级说明须区分未知状态与真实零值，明确刷新、告警操作、身份变化和手动重试均使旧请求代次失效；行为从新版页面加载后生效，不改变通知铃轮询、后端计数授权或在途服务端操作。测试取消后等待 worker 完成只能证明 fixture 清理顺序，不能据此关闭尚未定位的生产恢复错误；公开说明应保留该证据边界。
- 通知页失败任务摘要的升级说明须明确现存 TaskRun 的固定 24h 去重口径、运行时节点快照授权和历史清理可降低计数；新版 Core 请求与新版页面状态分别在换版后生效，前后端应同版本部署，旧后端 404 不回退当前状态计数。该修复无 schema migration、不改在途任务及保留策略，回退会恢复旧计数缺陷；同时保留既有迁移的恢复限制，不把遗留在 `Unreleased` 的上一版本说明归入新版本。
- 告警快捷静默的发行说明须保留管理员权限、当前节点与类别的固定匹配范围，以及平台/未知/退役类别拒绝创建的边界。新版页面加载后生效，关闭对话框或切换身份不撤销服务端已提交规则；无新增 schema migration，回退页面不会删除已创建规则，既有规则仍需在通知设置中撤销或等待到期。
- 恢复空态导流的发行说明须区分概览优先回退与真实恢复能力，保留 viewer/未知角色/身份切换的数据入口边界。新版页面加载后生效，无新增 schema migration、不自动创建恢复计划或任务；换版与回退都不撤销服务端已提交操作，回退旧页面会恢复空态及受限导航缺陷。
- 应用凭据引用反查的发行说明须保留 admin-only 安全 DTO、引用实时变化及删除独立重查的边界，不把列表解释为删除许可、持续快照、数据库外键或全局并发围栏。新版 Core 的计数失败/事务回滚与新版页面的身份隔离分别从换版后生效；前后端同版本切换，完成旧页面交互并排空旧 Core 在途凭据更新/删除请求，不追溯撤销已提交操作。无新增 schema migration，回退会恢复旧计数和定位缺陷，不回滚已有凭据/策略修改。
- 恢复码登录的发行说明须保留 ASCII 大小写及首尾空白容忍、无 Unicode 相似字替换、历史存储兼容和一次性消费边界。新版 Core 与页面同版本切换，升级前完成或退出旧登录交互并排空旧 Core 在途认证请求，不追溯撤销已提交消费。无新增 schema migration，回退恢复旧输入及交互限制，不恢复已消费码；不将 R-10 扩展为恢复码管理或管理员账户恢复。
- Search 规范化协议代次推进时，版本说明必须明确 Core/Indexer 同步升级、旧代 metadata postings 的异步 bounded rebuild、content/OCR 不因 metadata rebuild 自动完成，以及旧版回退不得复用新版 postings；不能把这一派生索引协议升级写成数据库 schema 迁移或仅替换镜像即可安全回滚。
- 纯前端视觉修复须明确新版资源加载后的生效时点、是否影响 API、schema 与在途服务端操作，以及回退是否恢复原有视觉缺陷；没有这些行为变化时直接说明，不附加无关的服务端排空要求。视觉修复的说明同样归入目标版本，不能因自动摘要已有修复标题而将生效及回退边界留在 `Unreleased`。
- 前端开发／构建／测试工具安全补丁须保留旧版与修复版、重新按锁文件安装和重启相关开发／测试进程的生效条件，以及回退旧锁文件的漏洞风险；区分开发工具攻击面与正式静态资源，不把工具链审计通过写成生产已升级或曾受攻击。Vite 内嵌 launch-editor 与 Vitest mocker 修复及验证要求见[前端依赖审计](automation.md#前端依赖审计)；Vitest 与 coverage 配套更新不扩大为生产运行逻辑或数据库变更。
- Go 标准库安全补丁须同步 module、Core／Worker／supercronic 构建镜像及 Worker 工具链指纹，重新生成架构匹配的闭包、签名 bundle 和 proof；说明二进制替换后的生效条件与回退旧标准库的风险。Go 1.27.3 的证书拒绝修复及验证要求见[Go 工具链升级](automation.md#go-工具链升级)，不得通过关闭证书校验规避。

0.73.6 的 Rclone 预检、续期与 Portable 保真修复发行说明须保留稳定身份密钥迁移的使用后降级保护、
Portable V2 写入后的旧运行时不兼容，以及数据库、匹配密钥和远端数据的配套恢复要求。
升级前暂停相关任务并排空旧 Core、scheduler、executor 及资产处理/清理在途操作，
按同一发行版本切换 Core、页面和启用的 Worker；新版行为不撤销旧版已提交的远端副作用。
bound config 改为执行节点私有可写配置后，普通 bound 读取也要求 SFTP 与可验证权限的 home；
远端退出未知或所有权无法重验时失败并保留必要残留，不能以全目录扫描删除代替人工确认。
Release PR 与最终 Release 正文须完整保留这些边界，真实本地 ticket/Serve 和受控 Native 验收
不等同于 AWS live 认证或生产部署；内容 ticket 仍使用原默认时限。

0.73.7 的 Rclone 发布结果保护发行说明须完整保留[未知发布结果与升级保护](../admin/backup-recovery.md#未知发布结果与升级保护)：
历史 failed 受管点缺少正面停止事实可阻止启动，未知 writer 到期后仍持续保护且没有自动解锁；
可选 JSON 字段虽无 SQL 列迁移，写入后旧 binary 严格解码不兼容。升级前停止旧 owners，
禁止新旧 writer 混跑；不得把删除事实或恢复 DB 快照写成 writer 已停止。Release PR 与公开
Release 均须保留此可用性代价，不能只发布“修复重试”标题。

历史版本的具体迁移编号和交付事件保留在 CHANGELOG/发行说明；当前迁移版本唯一声明在[后端入口](../../backend/README.md)。公开发布成功不代表生产已经升级或真实恢复已经验收。

告警快捷静默的完整行为与升级说明已归档于 CHANGELOG `0.61.0` 版本节；发行 PR 与最终 GitHub Release 正文均须保留该节全部边界，不能只发布自动生成的功能标题。

恢复空态导流的完整行为与升级说明归档于 CHANGELOG `0.61.1` 版本节；发行 PR 与最终 Release 正文须完整保留概览回退、导航角色、旧页面在途操作及无新增迁移的边界。
应用凭据引用反查的完整行为与升级说明归档于 CHANGELOG `0.62.0` 版本节；发行 PR
与最终 Release 正文须保留管理员权限、安全投影、实时引用与独立删除重查、旧操作
排空、无新增迁移及回退限制，不将公开发布解释为生产部署。
恢复码登录的完整行为与升级说明归档于 CHANGELOG `0.62.1` 版本节；发行 PR 与最终
Release 正文须保留输入归一化、一次性消费、旧认证请求排空、无新增迁移及回退不恢复
已消费码的边界，不增加 R-19 管理或管理员账户恢复能力。
本人恢复码管理的发行说明须保留当前 TOTP 校验、整批替换、旧码立即失效、明文仅展示
一次及结果未知不得自动重试的边界。新版 Core 与页面同版本切换，排空旧认证请求；
无新增 schema migration，回退不恢复旧码或已消费码，也不提供管理员账户恢复。
该批完整行为与升级说明归档于 CHANGELOG `0.63.0` 版本节，发行 PR 和最终 GitHub
Release 须同步保留，不以剩余数量查询或本地验收替代重新生成批次及生产部署证据。

批量命令显式重试的发行说明须保留来源可验证的失败子集、专用二次验证和逐节点授权、
永久运行证据、同失败运行唯一消费及 unknown 不自动重放的边界。迁移 93 启用前须保全
数据库、适用密钥与配置，停止并排空旧 Core、scheduler、executor 及相关 worker/清理
操作，按同一发行版本切换前后端与执行组件；禁止混用缺少 Evidence writer 的旧二进制。
存在 v1 批次或证据后拒绝降级，不能删记录或仅换旧镜像绕过；隔离恢复旧数据库也不能
撤销已发生的远端命令副作用。R-13 结果复制仅覆盖已加载内容，不代表完整日志或生产验收。
该批完整行为与升级说明归档于 CHANGELOG `0.64.0` 版本节，Release PR 与最终 GitHub
Release 正文须保留全部七项边界，不以自动生成的功能标题替代迁移、排空与降级警告。

轻量配置导入预览的发行说明须保留“当前快照预计值、非执行计划”、秘密 presence 与
有效凭据状态分离、pending 不计确定成功、skip 仍写设置及资产未预测的边界。
新版 Core 与页面同版本切换，升级前保全数据库、适用密钥与配置，完成或退出旧导入
交互并排空旧 Core 在途导入及设置运行时转换；关闭页面不撤销已提交写入。
本次无新增 schema migration，回退移除预览与对应界面保护但不撤销已导入配置，
既有迁移降级保护和配套恢复要求仍适用。Release PR 与最终 Release 正文须完整保留
CHANGELOG `0.65.0` 版本节的七项行为与升级说明，不将 R-15 第一阶段写成完整计划绑定或生产部署。

自动化历史安全标识与任务日志导航的发行说明须保留已有安全 DTO、成对目标、任务级而非
Run 定位、原生剪贴板无法撤回及当前权限独立判定的边界。新版页面加载后生效，完成或退出
旧页面交互并刷新客户端；本次不改后端读取/调度/执行，无需因只读界面改动额外排空任务，
也不撤销已提交操作。无新增 schema migration，回退旧页面恢复旧筛选与错误展示缺陷，
既有迁移降级和配套恢复要求仍适用。Release PR 与最终 Release 正文须完整保留
CHANGELOG `0.66.0` 版本节的七项行为与升级说明；
不得写成精确 Run 导航、新增历史元数据或生产部署。

临时授权只读状态展示修复的发行说明须区分存储状态、浏览器到期提示和实际服务端授权，
保留历史/未知状态、创建时间筛选及当前页/服务端总数的语义。新版页面加载后生效，
旧客户端须刷新；不改后端授权 gate、状态机或在途操作，无新增 schema migration，
无需因只读展示修复额外排空任务。回退恢复旧展示与请求状态缺陷，既有迁移降级及
配套恢复要求不变。Release PR 与最终 GitHub Release 正文须完整保留 CHANGELOG
`0.66.1` 版本节的七项行为与升级说明，不得表述为新增审批流、全量实时有效查询或生产部署。
该版同时修正 SFTP 取消回归的跨 goroutine 全序断言；保留精确取消结果及返回前资源恰好关闭一次，
保留独立的传输优先关闭回归，不改变生产恢复或关闭逻辑，不以重跑掩盖测试缺陷。

Toast 与有界启动体积修复的发行说明须保留唯一应用播报通道、同文通知/未发布更新语义、
可见浏览与键盘路径，以及按需凭据读取的取消、身份代次、认证屏障和不自动重试边界。
新版页面加载后生效，旧客户端须完成或退出交互并刷新；不改后端调度/执行，
无需额外排空任务，也不撤销已提交操作。无新增 schema migration，升级前保全数据库、
适用密钥与配置，回退会恢复旧主题、播报及迟到选项缺陷，既有迁移降级与恢复要求不变。
Release PR 与最终 GitHub Release 正文须完整保留 CHANGELOG `0.66.2` 版本节的五项行为与升级说明，
不将 Orca/AT-SPI/Speech Dispatcher/eSpeak 的 libao null-sink 自动化验收写成人工耳听、
其他读屏器或全站 WCAG 合规，不扩展为 Cron/Doctor 交付或生产部署。
该版同时修正 SSH 轮换/普通编辑 E2E 的通知定位范围；保留真实请求与存储结果断言，
不改变产品播报路径，也不以重跑失败场景代替选择器修复。

剩余控制台 UX 的发行说明须保留一次性权限通知、健康原因与来源诊断分离、只读安全导航、
Cron 的 UTC/表达式时区及服务端 nextRunAt 权威、Doctor 代次/剪贴板/只聚焦不执行、
标准公钥指纹与旧私钥摘要兼容的边界。CSV 新字段仅追加到尾部；有限样本预览不代表
服务端当前可导出集合。新版 Core 与页面同版本切换，完成或退出旧交互并刷新客户端，
按正常换版流程排空旧 Core 在途请求，不额外排空执行中的备份任务，也不撤销已提交操作。
无新增 schema migration，升级前保全数据库、适用密钥与配置；回退恢复旧 UX 缺陷，
既有迁移降级保护不变。完整七项行为与升级说明归档于 CHANGELOG `0.66.3` 版本节，
Release PR 和最终 Release 须原样保留，不将 null-sink 读屏证据写成人工耳听，不把 generator-only
nextRunPreview、生产部署或灾备恢复纳入本轮完成声明。

CronGenerator 运行预估修复的发行说明须保留任务/策略有限 UTC 预估与服务端 nextRunAt
权威、报表管理员只读接口与既有简化 matcher/日周 AND、分钟窗口非执行或投递保证、
显式请求及身份/过期失效边界。新版 Core 与页面同版本切换，完成或退出旧编辑交互并
刷新客户端，按正常换版流程排空旧 Core 在途请求；不改真实调度，不额外排空执行中的
备份任务，也不撤销已开始或已提交操作。无新增 schema migration，升级前保全数据库、
适用密钥与配置；回退恢复旧预估缺陷或移除报表预览，既有迁移降级与恢复要求不变。
Release PR 与最终 GitHub Release 正文须完整保留 CHANGELOG `0.66.4` 版本节的五项行为与升级说明；
不得将 v0.66.3 未重写 generator-only 预估的历史范围改写为本次修复已在旧版生效。

离线原账户恢复的完整说明归档于 CHANGELOG `0.67.0` 版本节；Release PR 与最终
GitHub Release 正文须完整保留该节七项行为与升级边界：
三种显式重置范围、原身份保留、控制终端与停机前提、受限绑定不建立会话、
未知提交不得重放、迁移 94 使用后降级保护及旧库配套恢复限制。
Core、页面与执行组件同版本切换，禁止混跑不识别受限标志的旧 Core；
公开发布不授权生产恢复，也不证明远端实例已经停机或已完成真实账户恢复。

精确历史 Run 导航的完整说明归档于 CHANGELOG `0.68.0` 版本节；Release PR 与最终
GitHub Release 正文须保留该节七项行为与升级边界：成对标识及先核对后读取、手动快照
而非实时跟踪、当前权限及失败清缓存、仅已加载日志的搜索与导出、身份和请求隔离、
新版页面生效与旧客户端刷新、无新增迁移及回退限制。不因只读页面改动额外排空任务，
也不撤销已提交操作；升级前保全数据库、适用密钥与配置，既有迁移降级保护仍适用。
不得改写 `0.66.0` 仅任务级导航的历史范围，不将精确 Run 日志解释为完整执行证据、
新增历史元数据、生产部署或灾备恢复验收；两条 lint warning 修复保持原通知与诊断行为。

自动化历史第二阶段安全详情与关联追踪的发行说明须完整保留 CHANGELOG `0.71.0` 的七项
行为与升级边界：阶段不是最终成功或通知投递证明，来源与动作目标分别使用历史 ID，
durable 事务失败不补写外部失败日志，legacy 调用失败可能部分生效且不自动重试，
新版元数据不回填，身份切换无法撤回已发出的系统剪贴板写入。Core 与页面同版本切换，
保全数据库、匹配密钥与配置，按正常换版流程排空旧 Core 在途请求并刷新客户端；
不因历史展示额外停止备份任务。无新增 schema migration，回退不撤销已有动作与历史，
既有降级保护仍适用。完整说明已归入该发行版本，Release PR 和最终 Release 须同步保留，
不把双引擎生产者验收或合成导航日志写成真实备份成功、生产部署或灾备恢复验收。

通知配置上下文闭环的发行说明须保留管理员入口、保存留页与人工返回、同一安全告警
目标及真实失败状态、当前文档／身份来源和迟到回执失效的边界。新版页面加载后生效，
完成或退出旧编辑交互并刷新客户端，按同一发行版本交付 Core 与页面；不改变后端
调度、投递或任务执行，不因本次前端改动额外排空备份任务，也不撤销已提交配置。
无新增 schema migration，升级前保全数据库、匹配密钥与配置；回退旧页面会恢复旧
导航与迟到响应缺陷，但不删除配置、静音或既有投递。Release PR 与最终 GitHub
Release 正文须完整保留 CHANGELOG `0.72.0` 版本节的五项行为与升级说明，不把配置返回
或本地浏览器验收解释为通知送达、生产部署或灾备恢复证明。

系统数据库下载的完整说明归档于 CHANGELOG `0.69.0` 版本节；
Release PR 与最终 GitHub Release 正文须完整保留其功能与升级说明：管理员专用 fresh proof 和临时授权、Web SQLite 与 cron
SQLite/PostgreSQL 双来源、两成员有界 USTAR，以及目录保存拒绝同名目标和同源锁的边界。
目录须由操作者独占使用；锁不保护其他 origin/profile、旧页面或外部程序，
取消、close 失败及文档丢失不保证撤销，不能将服务端发送完成解释为客户端落盘或恢复成功。
兼容路径只允许最多 64 MiB payload，不宣称与原生路径具有相同峰值内存。
按同一版本切换 Core、页面、备份脚本与 Nginx，结束旧下载和页面交互、排空旧 Core
在途请求后刷新页面；升级前保全数据库、匹配密钥与配置。tar 不包含密钥、
外部配置、known_hosts 或远端数据，仍须独立校验并在隔离目标执行既有离线恢复。
无新增 schema migration、不改写历史记录；回退移除新下载及保存保护，
不撤销已交付文件或外部效果，不将公开发布写成生产部署或生产灾备验收。
下载验收用例归属真实后端 Playwright 配置，不由普通 mock 矩阵收集；
脚本回归须在 Alpine/BusyBox 环境验证校验文件可消费及迁移目录后的真实恢复，
不能仅用已额外安装 GNU coreutils 的本地容器替代默认 CI 镜像证据。
v0.69.0 的发行源码因 Alpine 3.23 移除 `libexpat=2.8.5-r0` 而未通过镜像准入；
v0.69.1 补丁将 Core 固定为 `2.9.0-r0`，不得移动旧 tag 或将旧 GitHub Release
解释为镜像发布成功。Release PR 与最终 GitHub Release 正文须完整保留 CHANGELOG `0.69.1` 版本节：旧包不可重建、回退恢复旧库、
同版本切换与旧操作排空、无新增迁移，以及 v0.69.0 全部下载/恢复边界。
按新补丁源码重新取得主干 CI、双架构镜像扫描、正式标签与 provenance。


All-in-One 同时设置产物观测目录 `CRON_DB_BACKUP_DIR=/backup/db` 和独立私有作业目录
`CRON_DB_BACKUP_STATE_DIR=/backup/.cron-db-state`，共用 26 小时默认窗口。发行验收须验证
相同非 root 身份的初始化、实际 supercronic 调度、脚本 receipt、状态持久性及后台告警；
仅启动容器或看到 fresh 产物不是该链路的证明。新的健康 cursor/永久使用标记通过
双引擎迁移维护，已使用后拒绝 down；数据库与私有状态文件必须配套保全身份和 revision。
发布说明须披露 Rename 后目录 Sync 失败的结果不确定窗口，不能由可见完成记录反推
原 runner 最终持久化确认成功。它不替代 Web SQLite 快照或 PostgreSQL 离线恢复验收。

`v0.60.0` 的完整行为与升级说明归档于 CHANGELOG 对应版本节；Release PR 与
GitHub Release 正文须保留迁移 92 的使用后降级保护、旧进程排空、配套状态保全
及上述 fsync 结果不确定窗口，不以生成的功能标题替代这些边界。

本次 Core 时区数据锁定从源中已移除的 `tzdata=2026d-r0` 更新至 `2026e-r0`，
发布须重新构建并扫描双架构镜像；不修改默认时区或迁移已保存的 UTC 时刻。
升级前复核受规则变化地区的本地调度时间，回退旧镜像也会回退时区数据。

`v0.58.2` 的生命周期行为、备份能力边界、旧操作排空、无新增 schema migration
及依赖回退风险集中于 CHANGELOG 对应版本的“行为与升级说明”；发布时将该节完整
同步至 Release PR 和 GitHub Release 正文，不将本地或 CI 验收写成生产部署完成。

SSH 候选连接预验证的发行说明须明确：新版 Core 与向导同版本切换，排空旧版轮换
操作，旧页面的先保存后测试不受新接口追溯保护；严格只读 known_hosts 不受全局
自动接受/关闭严格校验豁免，普通编辑仍可离线修复。保留无新增 schema migration、
关闭不撤销已提交替换、结果未知不重放及回退旧版恢复旧风险的边界；具体行为见
[凭据与访问](../spec/domains/credentials-access.md#受管-ssh-key-scope)。

真实私钥替换 step-up 的发行说明须保留条件材料比较、主会话绑定及 300 秒可复用
proof、普通编辑离线能力、轮换完整库存验证和配置导入独立授权链。Core 与页面同版本
切换，完成或退出旧密钥交互、排空旧 Core 在途请求并刷新客户端；新门禁不追溯撤销
旧版已提交操作。无新增 schema migration，升级前保全数据库、匹配密钥、配置及主机
信任文件；回退旧版会移除门禁与身份保护、恢复旧并发回写风险，但不还原已替换私钥。
Release PR 与最终 GitHub Release 须完整保留 CHANGELOG `0.73.0` 的七项行为与升级说明，
不把结果未知写成确定未保存，也不宣称一次性 proof、远端公钥部署或生产恢复验收。

## Docker Hub 描述同步

[Sync Docker Hub Description](../../.github/workflows/dockerhub-description.yml)在 `README.md` 或该工作流文件变更并 push 到 `main` 时运行，也支持手动触发。短描述取 GitHub 仓库 description（为空时使用工作流默认文本），长描述取根 README。

缺少元数据凭据时任务会报告跳过而不是失败；绿色 workflow 不等于描述已更新。涉及 README/发布文档的交付需检查这项自动化的实际结果。

## 手动重发与私有部署

`publish-images.yml` 的 `workflow_dispatch` 仅用于已有稳定版本的推送故障恢复、重建或补发证明。填写 `version` 和 `source_ref`，人工确认二者对应同一正式代码；脚本验证来源 SHA 的主干 CI，但不会替代版本与源码对应关系的审阅。手动重发仅写版本标签，不移动 `latest`，也不替代 GitHub Release。

早期尚无 Docker CI 作业的工作流只要求当时声明的后端、前端、文档和适用的迁移检查，
主干 push 跳过 PR 标题检查。若这些工作流的必跑步骤均无条件执行且失败会阻断作业，
而 GitHub 作业清单和逐项详情均明确返回空步骤列表，则按同次完整作业身份、执行时间和
结论核验。这种历史记录不能独立证明每一步。步骤字段缺失、部分作业丢失步骤、详情冲突
或后续工作流缺失必跑步骤均阻断重发。正式发布的双架构构建和扫描要求不变。

当前工作流兼容完全未采用构建输入归档合同的旧源码，只跳过该新增输入锁检查。
源码中只要出现归档脚本、输入目录、Worker 投影或 Dockerfile 归档消费痕迹，就必须
通过完整校验，缺少部分文件不能退回旧模式。两种来源均继续使用当前工作流的
同 SHA 主干 CI 准入、双架构构建及漏洞门槛；旧源码未归档的 APK 仍可能已下架，
保留这个入口不保证旧版本能成功重建，也不自动触发任何已有版本的补发。

[Manual Deploy](../../.github/workflows/deploy.yml)只由手动触发，选择 `staging` 或 `production` 并填写 `image_tag`；优先使用具体稳定 tag。`latest` 仅适合临时试用。工作流等待官方镜像、执行部署前数据库备份、通过 SSH 更新 Compose，并等待容器健康检查，最多约 90 秒。部署目标必须已有正确 Compose 和环境配置；操作与恢复以[部署指南](../deployment.md)为准。

### 部署前数据库备份门禁

工作流从本次 checkout 的 workflow ref 读取并通过 SSH 执行 [predeploy-backup.sh](../../scripts/predeploy-backup.sh)，不依赖远端预先安装脚本。`DEPLOY_PATH` 必须指向现有部署目录，并包含当前有效的 `docker-compose.yml` 和 `.env`；脚本进入该目录，固定使用 `./data` 判断本地持久数据、`./backups` 映射备份产物。Compose 必须保持相应的环境文件、网络和持久挂载。

只有 `xirang` 容器不存在、`./data` 没有任何持久数据且 `.env` 未配置 `DB_TYPE=postgres` 三项同时成立时，门禁才明确报告首次部署并跳过备份。Docker daemon 不可达、容器状态无法识别、数据路径异常或无法读取，都必须失败，不能解释为首次部署。

运行中的升级必须备份；容器已停止，或容器不存在但仍有本地数据或 PostgreSQL 配置时，也必须备份。脚本拉取本次 `IMAGE_TAG` 的官方镜像，通过 `docker compose -f docker-compose.yml run --rm --no-deps` 保留服务的环境、网络和挂载，在目标 All-in-One 镜像中执行 `/usr/local/bin/backup-db.sh /backup/db`。

备份命令必须返回位于 `/backup/` 内且不含越界路径片段的产物，备份文件和 `.sha256` 均须非空。门禁还确认备份目录权限为 `0700`、文件及校验文件权限为 `0600`，执行 `xirang:xirang` 所有权设置，并校验 SHA-256 一致。任何必需备份、产物、权限、所有权操作或校验失败都阻断后续部署；不能仅凭备份命令启动成功就继续更新容器。

## 故障定位

- Release PR 未产生：检查 squash commit 语义、Release Please 运行及 token；不要手动打正式 tag。
- Release 已有而镜像缺失：按发布步骤定位构建、扫描、CI 再核验、manifest 或 attestation 的失败点。仅瞬时推送故障时按原版号及来源重发。
- 等待 CI 超时：先确认同 SHA 的主干 CI 全部成功，再重跑原发布运行；重跑使用原工作流策略，后续合并的等待时间调整不会修改旧运行。原运行的构建、扫描与发布前复核仍须通过，并先确认没有更新版本已发布，避免旧版本回写 `latest`。
- 旧 release run 长时间未结束：先等待或取消旧运行，避免跨版本运行延迟回写 `latest`；当前 concurrency 按 ref 分组，不保证不同版本串行。
- 版本提示异常：核对 `VERSION_CHECK_URL`、响应中的 `tag_name`/`html_url`、稳定 tag 格式及后端构建版本；开发版本 `dev` 不构成正式发布证据。

修改 release/publish/deploy/描述同步工作流、安装模板或版本检查行为时，同步本篇及对应部署/配置主文。不要以关闭门禁处理外部故障；确实受外部条件阻塞时记录失败步骤和缺失证据。
