# 凭据与访问

本文统一规定身份验证、SSH scope、临时凭据授权、凭据审计及敏感设置的存储、API 和前端边界。通用数据访问与加密迁移机制见[数据库规范](../backend/database-guidelines.md)，通用 DTO 映射见[类型安全](../frontend/type-safety.md)。

## 认证、角色和资源权限

演练告警及其投递、计数和操作也需可验证的当前任务归属、历史源节点快照和沙箱关联。无法指向具体运行的历史演练告警不向 operator 展示。该限制不修改历史告警，不以单独拥有沙箱替代源节点授权。

operator 读取演练运行时，除已有任务归属检查，还需拥有运行时源节点快照与证据指向的沙箱节点。证据必须与运行和任务匹配，缺失或不一致不可见。该约束覆盖历史计数、详情、任务及运行日志、实时日志与回放、策略摘要和健康信息。隐藏的运行仍参与互斥。管理员可在审计页按修复、核验、下载准备和任务操作筛选请求。审计路径与 HTTP 状态不能证明某个任务已完成修复或备份。

实时日志每个事件核对 operator 当前任务节点归属及运行证据，并与连接建立时允许的节点范围取交集；撤销归属从下一事件检查生效，已排队消息不撤回。数据库检查失败时不发送受影响事件。日志 socket 的 token 和角色仍在连接时验证，不承诺在线撤销连接；回放仍在注册连接前加载，不保证与实时事件之间无间隙。

每条受保护路由同时检查主认证、有效角色、路由权限及所需资源归属。权限字符串必须对应实际 `middleware/rbac.go` 中至少一个预期角色；不能靠 handler 单测替代真实认证/RBAC 路由测试。缺失或过期 token 返回 401；未知、缺失或无权限角色返回 403。管理凭据、系统设置、恢复及含秘密配置默认拒绝未获授权角色，导航只提供实际可用入口。

管理员通配权限和真实的 operator/viewer 权限矩阵以 `rbac.go` 为准，不复制虚构的角色 map 示例。新增权限用完整 router 测试验证允许和拒绝路径，敏感资源还须验证已有记录和实际变更操作。

前端页面在挂载请求组件之前校验角色：审计、应用凭据及现有凭据审计/临时授权管理入口仅供
admin；operator/viewer 直接访问审计或应用凭据 URL 时 replace 到概览，不先请求受限列表、
profile 或导出。备份数据工作台仅向 admin/operator 开放；viewer 的备份入口指向 overview，
仅显示 overview/recovery 页签，直接 data 深链（含查询参数）replace 到 overview 且不发出
数据源、仓库、备份集合或版本请求。viewer 仍可读取备份信心、健康、存储与恢复证据；
这不授予恢复 plan/job 的读取或执行权限。

五个 admin 守卫（audit、automation-rules、credentials、credential-audit、
credential-access-grants）对已确认 token 的 operator/viewer 拒绝导航时，概览显示
一次本地化原因提示；无 token、未确定角色仅安全回退，认证转换中等待。请求内容在
守卫通过前不挂载。单个内存 ticket 绑定来源 location key 和认证代次，history state
只携带固定 code 和随机 ID；消费后只清除该标记，保留其他 state、search/hash。
StrictMode、轮询、前进/后退、刷新、伪造或跨身份残留不重播；新的独立拒绝可再次提示，
包括退出动画内同路由的新 history entry。身份失效只撤销本模块仍可见的提示，不清空
所有 Toast。复用唯一全局播报通道，不增加 live region。settings 个人/账户/非法页签
及 viewer 备份回退不接入本提示。

节点、SSH 密钥、策略、任务、告警和报告的合法读入口对三角色保留。节点管理、CSV 导入、
迁移、终端和主机密钥信任仅 admin；节点连接测试、Doctor、手动/紧急备份和批量命令允许
admin/operator；节点文件浏览沿用现有权限。SSH 密钥管理、测试、导入和轮换、策略写操作
仅 admin；公钥复制/导出、关联节点、本地节点 CSV 导出/模板不因只读角色而移除。
任务写入与触发、告警确认/解决允许 admin/operator；任务版本管理及 preview 连接仍仅
admin。告警单条/批量失败投递重发使用 `/alert-deliveries/:id/retry`，仅 admin，不借用
另一 alert-level API 放宽入口。告警投递记录、时间线和异常详情仍允许三角色读取。

管理员保存任务或策略时可在写入事务内授权自动接入，授权绑定目标、节点、凭据和归属范围。探测前及接入提交时均核对授权。操作员的任务编辑权不能用于扩大文件访问范围。导入配置不转移原管理员的接入授权，主动断开的关系不自动重连。

节点 CSV 导入在创建前确认将使用的 SSH 密钥及文件浏览基础路径 `/`。引号结构损坏时整份
文件不创建节点。格式完整的文件按行校验并独立提交有效记录，汇总按实际创建结果计数。
节点 CSV 导出的第八列（末列）`xirang_csv_escaped_v1` 标记电子表格防护。可能被当作公式
的值和以单引号开头的值在导出时多写一个单引号。Xirang 只在重新导入完整八列表头时解码，
保留名称、主机、用户名和标签的空白和原始文本。外部 CSV 读取器会读到防护前缀，普通
导入文件中的前导单引号则按原文读取。

节点新建和更新时，新填的非空 `base_path` 必须是有效 UTF-8 的 POSIX 绝对路径，
不得包含 NUL、完整的 `..` 路径段或首尾空白。允许 `/`、点开头的目录名及目录名内部的空格。
通过校验的值按原文保存。新建时省略、传 `null` 或空字符串表示未设置。更新时，这些输入
和原样回传已存值都保留现有路径。控制台新建表单预填 `/`，手动清空后保存为未设置。
编辑时，清空或未更改的基础路径不随请求发送。浏览器继续按既有规则裁剪已存值的首尾
空白并解析路径，因此历史记录的访问含义保持一致。

`GET /api/v1/nodes/:id/files` 与 `GET /api/v1/nodes/:id/files/content` 使用 `nodes:files` 与 `OwnershipNodeCheck`，仅允许本节点的 `BasePath` 及本节点 `Task.RsyncSource`（`FILE_BROWSER_ALLOW_ALL=true` 仅在开发环境允许根外路径，生产环境 403 拒绝）。合法根内路径（含 `..` 前缀合法文件名、指向根内的软链接、`BasePath` 自身为软链接，以及仅具 `0111` 遍历权限的父目录）经 `RealPath` 解析通过后访问；越界或他节点路径返回 403 且零目录项／文件字节泄露。文件预览在 SFTP 读取与 `Close()` 后复用同一 SSH 连接执行 `python3`，从 `/` 经允许根以 `(O_PATH | O_DIRECTORY | O_NOFOLLOW)` + `dir_fd` 逐级遍历至目标普通文件（`O_RDONLY | O_NOFOLLOW`），核验读取前后目录链 `(st_dev, st_ino)`、文件 `fstat` 身份、大小、读取字节数与 SHA-256 摘要；读取期间被修改或打开时软链接掉包并在打开后恢复原路径均返回 502（`"文件在读取期间发生变化"`），不返回缓冲内容，并在 `credential_audit_events` 记录 `stage="post_check"`、`outcome="failure"`。

节点文件标签首次打开时，使用 `GET /api/v1/nodes/:id/files?initial=1` 请求服务端选择起始目录。服务端先尝试配置的 `BasePath`（含显式 `/`），再尝试该节点已有授权的任务源目录。在同一个有时限的 SSH/SFTP 会话中选择并列举目录，返回实际路径与目录项。浏览器以该路径作为初始导航根。未找到可用目录时显示错误，重试重新选择。后续列表和预览请求用 `path_exact=1` 原样传递绝对路径（包括目录名和文件名中的空格），服务端继续校验当前授权。未启用精确模式的客户端沿用原路径处理。只有省略 `path` 时才启用 `initial=1`，旧客户端省略路径或传入空路径仍请求 `/`。

操作入口与对话框挂载同时检查权限，缺失角色不授予写能力。降权清除不再合法的写草稿、
打开状态和写选择，恢复权限不自动恢复旧表单；合法只读导出与详情不随之关闭。
节点表单在写入成功后才关闭并测试连接。保存失败保留当前草稿，供用户修正或重试。
保存期间表单不可关闭。若新建 SSH 密钥成功但节点写入失败，草稿保留该密钥，重试时使用它。

策略及应用凭据的新建、更新若因网络、超时或服务端错误而无法确认结果，保留原草稿并禁止再次提交；
按原策略或凭据编号、新建时按提交名称读取原清单。读取失败仍禁止提交，成功读取后展示匹配结果，
须由用户明确选择继续编辑才解除限制。同名、缺失记录或凭据密码均不能证明原写入是否成功。
关闭编辑器会放弃该草稿，未完成的读取结果不得影响下一个编辑器；关闭不会重放写入，原保存仍可能成功。
确定的校验拒绝允许直接修改草稿。身份或角色变化使旧操作失效，不自动重放写入。

节点列表、详情、创建和更新响应携带不透明的配置 `revision`。控制台打开编辑器时把该值
与草稿绑定，`PUT /nodes/:id` 将其作为 `expected_revision` 发送。服务端在写锁内核对
版本，失配返回 409，`data.error_code` 为 `node_revision_conflict`。其他操作产生的变更
保留在数据库中，控制台保留草稿，用户可主动重新加载已保存的配置。旧客户端省略该字段
或传 `null` 时仍可更新。显式无效 token 返回 400。

节点配置实际变化时 SQLite 和 PostgreSQL 会生成新的版本。配置导入、归档及配置补偿也
适用。补偿不恢复旧版本。连接测试、最近备份时间和通用更新时间不会推进编辑版本。
保存后的自动测试在 `POST /nodes/:id/test-connection` 传入保存响应中的 `expected_revision`
查询参数。版本不匹配时返回过时结果，不受理新的探测序号。独立发起的手动测试仍读取
当前已保存配置。

待确认、文件读取、step-up、grant 及批量循环在每次异步边界后校验挂载状态与单调身份代次；
token/role 即使变更后恢复原值也使旧操作失效，不再提交后续请求、下载或迟到 toast。
已提交的服务器操作不由前端撤销，也不自动重试不确定提交。后端 RBAC、ownership、
step-up、grant 与会话撤销始终是最终授权边界。
确认队列在身份失效时整体以取消结束；旧挑战错误不得重新打开全局 step-up。
复合操作的实际请求生产者也须接收当前性检查，不能只在页面最外层检查完成结果。
批量结果属于只读详情，角色降级后仍可查看，但关闭不再发送取消执行请求；
投递记录与分组缓存绑定 token，会话切换后清空并重新读取，迟到响应不得跨身份写回。

用户管理由 `/app/settings?tab=users` 承载，非 admin 回到个人设置且不请求用户列表；
账户密码与两步验证仍在 account 页签。旧 `/app/users` 没有兼容入口或重定向，按未知路由处理。

登录双验证码由 `login.captcha_enabled`、`login.second_captcha_enabled` 独立控制：仅启用的通道返回 ID/question 并要求答案，两者启用时使用不同 challenge，不能互相替代。challenge 五分钟有效，无论答对答错都一次性取走；缺 store、非法 ID/答案、过期及重放在密码认证前失败关闭。旧自由文本 `captcha`/`second_captcha` 不构成证明。challenge 和登录共用登录限流器。前端只展示/提交启用通道，失败后清空并重新获取；四种开关组合、缺 store、跨通道、重放及 429 均须回归。

两步登录、TOTP 初始化和离线恢复使用持久化的一次性状态及审计；迁移中历史未完成初始化失效，已启用 TOTP 不受影响。使用过的认证或恢复审计状态禁止破坏性降级。密码验证（包括关闭 TOTP）比较原始密码字节，不 trim。

pending login token 绑定当前账户版本和 TOTP 状态，完成后只能消费一次；恢复码用并发安全事务消费，正常登录不撤销其他合法会话。初始化返回 `enrollment_id/expires_at`，验证必须提交同一未过期标识；再次初始化使旧标识失效，已启用账户不能覆盖密钥。角色变更及删除用户必须在并发下仍保留至少一个管理员；启动不自动提升现有账户。离线 `recover-admin` 只在已迁移数据库且零管理员时提升一个已有账户，不执行迁移、不创建用户、不改密码/TOTP；明确本地确认后原子撤销旧版本会话/待登录并保存原因及哈希链审计，任一失败不提升权限。操作前必须停机并保存数据库和匹配密钥，不能删除审计绕过保护。

### 受控离线原账户恢复

独立 `recover-account` 允许受控宿主机操作者选择重置原账户密码、第二因子或两者，
不受管理员数量限制，不改变 ID、角色或业务关联，不提供在线管理员代办接口。
前提是全部 Core 已升级且 Core/worker 均停机；工具不会检测远端实例或强制停机。
它只打开已存在的数据库并验证本二进制对应的完整、干净 schema，不迁移、不 seed；
SQLite 必须为普通非符号链接文件。配置密钥验证及目标加密字段解密失败时拒绝，
不能因本次将清除秘密就忽略错误密钥；空加密字段不能证明整个数据库密钥匹配。

重置密码仅替换原始字节的新密码哈希；password-only 保留已启用验证器、恢复码及原受限标志。
重置因子清空旧密钥与恢复码、关闭 TOTP，并设置 JSON 隐藏的
`totp_reenrollment_required=true`。两种模式均清理未完成 enrollment 与全部 pending login、
递增 token version，并显式撤销目标所有非 denied/revoked/expired 的临时授权，包括未知历史
状态；保留历史、不虚构 Web revoker。离线事务取得既有身份写锁，重读原始密文及身份，
CAS、专用审计和通用哈希链审计与凭据更新原子提交；不使用 busy/commit 自动重试。

专用 `account_recovery_audits` 保存唯一随机 operation ID、目标身份、事件、重置范围、
原因、前后版本和撤销数量，不含密码、密钥、恢复码或令牌，也不随用户删除级联清除。
通用审计的 `CLI`/`break-glass/account-recover`/`local` 标识本地操作，不声称目标本人执行，
也不声称原因已纳入既有通用哈希载荷；操作者归属由受控运维会话提供。
存在恢复审计或任意受限标志时，两引擎均在迁移元数据变脏之前拒绝降到此 schema 以下；
仅未使用时可降级，缺列或损坏保护器不得自动修复。

确认值沿用 `XIRANG_BREAK_GLASS_CONFIRMATION`，仅为本地显式确认，不是登录凭据。
确认值及新密码从控制终端无回显读取，密码不经 argv/env/file/stdin；新密码两次按原字节比较。
原因 trim 后为 8–512 字节且拒绝控制字符。提交错误按结果未知处理，保留安全 operation ID；
只读 `-status` 返回 committed/not-found，后者不证明仍在途的原事务未提交，也不是自动重放许可。
具体使用与停机核验见[安全加固](../../admin/security.md#原账户密码或第二因子丢失)。

受限用户通过正确密码后只取得十分钟 recovery enrollment：独立随机 JTI、精确
`recovery_enrollment` purpose、原身份版本及 enrollment ID，签名到期时间与持久状态一致，
不建立普通 session 或 pending login。签发事务重查密码验证时的 hash/version/role 快照，
不能将旧密码验证升级为恢复后的新版本令牌；后一登录替换 enrollment，使前一令牌失效。
required=true 与已启用 TOTP 的矛盾状态失败关闭。

完成必须提交同一未过期 enrollment 的新验证器六位 TOTP，恢复码不能替代。单次事务启用新
因子、清除受限标志和 enrollment、递增版本、清除 pending，并写独立 completion 审计；
并发验证最多一个提交，只在确认提交后返回本次八个恢复码，不签发主令牌，不继承恢复
令牌 JTI/TTL。提交结果未知时不重放、不重新显示未收到的码，应回正常密码＋新 TOTP 登录
核验；若已完成，可通过既有本人恢复码重生成流程明确生成另一批。
普通 setup/verify/disable、恢复码管理、pending login 及普通令牌签发不能绕过受限标志。

密码登录的受限响应只含 `requires_reenrollment:true`、`recovery_token` 与
`enrollment{secret,qr_url,issuer,enrollment_id,expires_at}`，不含主会话、用户或 pending 字段。
`POST /auth/recovery/enrollment/verify` 位于普通 secured group 外，沿用登录限流，
只接受 recovery-purpose Bearer 和 1 KiB 内的单个 `{code}` JSON；拒绝未知/重复字段、
非法结构及尾随文档。成功仅返回 `recovery_codes`，不设置 Cookie 或 SessionBinding。
旧版本、替换、过期、已消费及错误 purpose 统一为
401 `RECOVERY_ENROLLMENT_INVALID`，错误验证码为 403 `TOTP_CODE_INVALID`，
格式错误为 400，内部或未知提交为安全 500。所有登录与受限验证响应均为
`Cache-Control: private, no-store`，包括限流和拒绝响应。

主认证、realtime 与 step-up 还须读取并拒绝受限标志，不能只依赖 token version。
临时授权创建事务持身份写锁并重查 requester 的角色、版本和受限标志；HTTP claims
从可信 SessionBinding 传递版本，缺失或不匹配的绑定失败关闭。授权消费同样重查当前
身份版本及受限标志，旧请求不能将 revoked 记录重新激活。不新增 grant epoch、
后台审批者或在线全局撤销机制；已提交任务与外部效果不在此撤销保证内。

浏览器将恢复响应作为独立分支严格校验，不允许与主会话或 pending 字段混合；
恢复 token、二维码、密钥、验证码只存登录页私有内存，不进入 AuthProvider、URL、
storage 或业务请求。二维码本地生成。密码与验证提交同步防重入；所有迟到响应检查
挂载、请求归属和单调身份代次，身份 A→B→A 也不能恢复旧秘密。
到期按服务器时间扣除请求耗时建立最长十分钟的单调截止时间；计时器只清理，
不提交。返回、卸载、身份变化及到期清除本地秘密；验证在途到期按结果未知处理。

验证成功后立即清除 token、二维码及验证码，仅显示本次八个恢复码；复制失败保留
列表，明确勾选已保存后才能返回密码登录，并刷新 captcha、保留安全 redirect。
刷新或退出会丢失未保存的码，不能从存储恢复；此过程始终不自动登录。
只有真实 HTTP 状态和机器码一致的确定拒绝允许修正验证码；网络、5xx 或不可用
成功响应清除秘密并提示可能已经绑定，不自动重试。中英文提示须表达相同边界。

### 恢复码登录

恢复码登录与验证器验证码共用 pending login token 和 `/api/v1/auth/2fa/login`，
该登录方式不增加管理员接管接口，与离线重置后的受限 enrollment 分开。仅在恢复码比较边界对输入去除首尾空白，再将 ASCII
小写字母转换为大写；不替换 Unicode 相似字，不移除内部空白，不修改已存 bcrypt
哈希或历史明文。当前生成格式仍为 8 位字母数字，不以新增长度限制拒绝历史恢复码；
TOTP 优先验证、加密库存 CAS、pending 一次性消费、事务回滚及限流保持不变。

登录页提供明确的验证器/恢复码切换，切换清空输入和错误并聚焦同一输入框，不更换
pending token。恢复码模式允许完整粘贴并说明一次性及大小写容忍；输入与 pending
仅留在组件内存，不写入 URL 或浏览器持久存储。验证在途禁止重复提交、切换及返回；
返回登录清除 pending、输入、错误和模式并获取新验证码挑战，迟到的卸载结果不得
安装身份。401 统一提示验证码错误或登录步骤失效，可检查后重试或返回重新登录，
不凭错误文案推断过期、不自动重放请求，也不承诺网络失败后恢复码仍未消费。

### 本人恢复码管理

已启用 TOTP 的 admin、operator、viewer 可在账户安全页查看本人剩余恢复码数量，
并用当前验证器验证码明确确认替换全部恢复码。该能力不包含管理员代办、他人账户操作，
也不能恢复同时丢失验证器和全部恢复码的账户。

`GET /api/v1/auth/2fa/recovery-codes` 仅返回 `data.remaining` 非负整数；
`POST /api/v1/auth/2fa/recovery-codes/regenerate` 接受 `{code}`，
成功仅返回 `data.recovery_codes`。两者要求有效主会话，响应均为
`Cache-Control: private, no-store`；重生成沿用登录限流，不接受 pending/step-up token，
不接受用户 ID 指定目标，不换发会话或改变登录版本。

重生成在用户锁内直接校验当前 TOTP，恢复码不能替代，也不复用五分钟 proof。
服务端校验会话绑定、到期与撤销、TOTP 状态和原始加密库存基线，以单次、不重试的事务
生成八个码，保存加密的 bcrypt 哈希，并通过原始密文 CAS 仅替换库存。
同一旧基线的重叠替换最多一个提交；消费先完成使基线过期时拒绝替换，
替换先完成则旧码不可再消费。只有提交成功后才返回新码明文。
空字符串库存及 JSON 空数组表示零；null、损坏结构、解密或查询失败是错误，不能显示为零。

确定未写入的业务拒绝为 `RECOVERY_CODE_TOTP_INVALID`（403）、
`RECOVERY_CODE_TOTP_DISABLED`（409）、`RECOVERY_CODE_CONFLICT`（409）。
其他存储、加密、提交错误为安全 500，不保证旧码仍有效。客户端仅在真实 HTTP
状态与上述机器码匹配时认定确定拒绝；网络丢失、不可用成功响应等均为结果未知，
不自动重放，也不能通过重新查询数量证明某一批码有效。

数量有独立加载、错误、零和正数状态，支持只读刷新，不轮询；读取失败不阻止用户明确
发起重生成。新码只在组件私有内存显示一次，允许显式复制，复制失败保留列表；
关闭、卸载、注销、身份/角色代次变化或 TOTP 关闭清理验证码及新码，迟到响应不得恢复秘密。
结果未知时清空旧数量与验证码，提示旧码可能失效且未收到的新码无法重新查看，
只有仍持有验证器并再次明确确认后才能生成另一批。系统不承诺擦除用户已复制保存的秘密。
同一组件及身份下，关闭未知结果对话框或刷新数量的加载、失败、成功均不能消除该风险提示；
再次确认生成时仍说明前一次可能已经使旧码失效，只有收到并展示新的成功结果才解除不确定状态。

## 按操作绑定的 step-up

服务端标准挑战协议为 HTTP 403 且错误信封 `data.error_code="STEP_UP_REQUIRED"`，触发二次验证；`data.error_code="CREDENTIAL_GRANT_REQUIRED"` 属于另一临时凭据授权分支，两类挑战互斥。前端读取 `ApiError.detail.data.error_code`，并要求 `ApiError.status=403`。普通 403、缺失或未知机器码、非对象 `data` 均不识别为对应挑战。

客户端现有兼容边界：HTTP 失败响应使用真实 HTTP 状态作为 `ApiError.status`，所以非 403 的失败响应即使携带上述码也不识别；但 HTTP 成功响应若携带失败信封 `code=403`，`request()` 会以该信封 code 构造 `ApiError.status`，仍识别匹配的挑战。这不是仅允许真实 HTTP 403 的保证，也不授权服务端生成这种非标准响应；本兼容行为不改变服务端 HTTP 状态与 code 一致的要求。

- `asset.secret_reveal` 的签名有效期严格为 2700 秒且不滑动；其他已注册操作维持 300 秒及原有复用规则。未知/未来操作无默认 TTL，失败关闭。
- 校验签名 purpose、精确 action、proof JTI、user ID/subject、role、token version、当前 TOTP 启用及非 reenrollment 状态、iat、exp、精确操作 TTL；`asset.secret_reveal`、`ssh_key.replace`、`asset.export_create` 和 `asset.export_download` 还校验签发时的主登录 session JTI 及当前撤销状态。复用不改变 iat/exp。
- JWT 每段使用严格 Base64URL 解码；解码字节相同但文本非规范的 token 仍非法。响应 `expires_at` 等于签名 exp，响应和审计 `proof_ttl_seconds` 来自同一策略，非法操作为零。
- 响应、日志、审计不含 proof/session token、OTP、内容、locator、ticket 或原始错误。回归覆盖全操作和未来操作、跨 purpose、篡改、过期、身份/角色/TOTP/版本变更、会话不匹配及撤销、不滑动复用、确定性的非规范 Base64URL 同字节变体；相关修改运行重复与 race 测试。
- `asset.guided_recover` 仅由当前管理员会话签发，`POST /auth/step-up` 必须带精确 `intent_digest`。签名证明绑定该摘要、会话和 300 秒期限，前端只交给当前请求，不缓存、不共享。此证明不能用于通用验证或旧恢复端点。作业预约事务内重验并消费，见[快捷恢复交付](backup-repository.md#快捷恢复交付)。

批量命令显式重试使用独立 action `batch_command.retry`，不接受 create、manual-trigger 或
batch-trigger 的 proof/grant 替代。`POST /credential-access-grants/batch-command-retry`
沿用逐节点 `node_ids/reason/requested_ttl_seconds`、默认 600 秒及既有范围，SSH purpose
仍为 `batch_command`，不增加新的凭据 scope。仅 admin/operator 且具有 `tasks:write` 的
当前身份可以创建；operator 必须拥有全部原节点。执行器对 batch 来源同样使用此 SSH purpose，
普通命令仍使用 `task_command`。

重试在读取原命令前先检查来源元数据、归属、专用 proof 和全部节点 grant，并在创建事务持锁后
重核当前身份、proof 有效期及 grant 状态。已提交 key 的重放先按原子批次的不可变节点授权，
不因原批次后来删除而重新执行；原子批次已删除则冲突，不恢复任务。GET 同时核验当前 Task
节点与原 Dispatch 节点的归属并集，不因任务节点变更泄露旧节点的子批次身份。
创建审计与子批次、来源消费同事务提交；拒绝沿既有 step-up/grant 机器协议返回，错误不包含
命令、摘要、proof、SQL 或 SSH 细节。准入后的授权撤销不承诺撤回已经提交或执行的命令。

敏感入口在首次请求及复用 proof 之前检查 TOTP 前置；未启用时显示账户安全链接，
不先提交 grant、执行、下载或 socket 请求。返回操作仅使用白名单 pathname 的 router
state，显式返回只导航，不重开表单或重放提交。普通浏览、无秘密配置导出、静音及
Web 自备份创建/列表不因此新增 TOTP 要求；整库备份下载另需专用 proof/grant。
现存受管 SSH 密钥的编辑和轮换，以及任务页单次触发，采用各自的服务端条件挑战。前端提示不替代服务端授权。

启用 TOTP 成功响应包含替换主令牌、安全用户信息及本次恢复码，并禁止缓存。
替换令牌保留原会话 JTI 和到期时间，不授予 step-up；版本变更使旧令牌和旧 proof
失效。签名和账户更新处于同一事务，只有成功提交后才发布结果；并发注销仍撤销
同一 JTI。验证期间由认证 provider 唯一持有会话转换 owner，阻止非 owner 请求、
暂停敏感生产者和轮询，旧代次响应不得安装身份、打开挑战或恢复秘密。

`POST /auth/logout` 只接受签名、有效期、主令牌用途及会话绑定均有效的令牌；
即使账户版本或角色已经改变，也只允许撤销该令牌签名绑定的自身 JTI，不获得其他
业务访问权限。这覆盖激活已提交但替换响应尚未到达时用旧令牌注销的顺序。
注销不接受请求体指定其他会话；普通路由仍严格校验当前账户版本、角色和撤销状态。
有效但已撤销的主令牌重复注销保持幂等；持久撤销失败不得返回成功。

客户端先安装替换身份，再在私有内存展示恢复码；用户确认保存后才关闭。
确定未提交的验证码或 enrollment 错误允许用户修正后明确重试；网络丢失、
不可用成功响应、存储安装失败及安全冲突按结果不确定退出认证，不自动重放验证。
此时明确告知可能已启用、未收到的恢复码无法从本次响应恢复；成功响应后的存储安装
失败明确告知已启用且本次恢复码已清理、无法找回。复制失败保留当前恢复码；注销、
卸载或其他身份切换清除秘密，A→B→A 不恢复旧操作。

## 受管 SSH Key scope

`ssh_keys` 存储 `disabled`（默认 false）、可空 `expires_at` 以及默认空串的 `allowed_purposes`、`allowed_node_ids`、`allowed_node_tags`。列表以归一化逗号文本存储，由 Go 精确匹配，不能用 SQL 子串授权。空 scope 表示该维度不受限，是兼容合同。

- 禁用或 `expires_at <= now` 的密钥在使用私钥之前拒绝，包括测试和导出。purpose 非空时必须包含当前用途；节点 ID 非空须精确匹配；标签非空须有一个精确匹配；ID 和标签同时设置时都须满足。
- 新调用点必须用 `BuildSSHAuthForPurpose`、`BuildSSHAuthWithKeyForPurpose` 或 `DialSSHForNodePurpose` 等共享 purpose helper。兼容的无用途 helper 不可复制到新边界。
- 成功使用受管密钥时只记录 `last_used_at`，不得因此推进 `updated_at` 或使 Recovery 已冻结的凭据 revision 失效；密钥材料和权限策略的真实修改仍更新 revision 并按原边界失效。
- 闭合用途包括 `ssh_key_test`、`ssh_key_export`、`node_test`、`terminal`、`task_command`、`batch_command`、`drill`、`probe`、`file_browser`、`docker_volumes`、`node_logs`、`task_backup`、`task_restore`、`task_hook`、`snapshot`、`snapshot_diff`、`integrity_check`、`retention`、`node_migration`。新增值同步归一化、调用方和回归；创建/更新拒绝未知值。
- `probe`、`node_logs` 是历史受限 scope 的保留 token，仅继续解析、展示和保留限制，不再有执行生产者或新用途建议。不得过滤它们导致“空=全部”；仅含退役用途的凭据对 `node_test/task_backup/task_restore` 等现存用途仍拒绝。
- scope 只约束受管 `ssh_keys`。节点内联密码/私钥仍须凭据审计，但不伪称受 SSHKey scope 控制。拒绝信息不得泄露密钥、密码、用户名加主机、endpoint、执行配置或原始 SSH/SQL/加密错误。
- `GET /ssh-keys/export` 只导出满足 `ssh_key_export` 的密钥，被拒绝项计入安全审计数量但不进入 payload。配置导入导出始终保留 scope 元数据；私钥仅在 `include_secrets=true` 时导出，导入复用 scope 归一化工具。
- API 正常响应不返回私钥；`broad_scope` 是响应派生风险标记。更新区分缺字段与显式清空，创建、更新、批量导入均传递 scope。
- 宽范围风险按两个独立维度判断：用途为空，或节点 ID 与标签限制同时为空，任一满足即为宽范围。仅含 `probe/node_logs` 不会取得现存用途权限，但无节点限制时仍显示宽范围，与安全风险摘要一致。

前端只使用映射后的 `disabled/expiresAt/expiresAtMs/allowedPurposes/allowedNodeIds/allowedNodeTags/broadScope`；未知 key type 回退 `auto`，非法数值回退有限值，缺 broad scope 不自行推导 true。密钥定位显示服务器到期时刻（UTC），按原始时刻判断过期。编辑器使用本地分钟值，未改动时省略该字段以保留秒数和夏令时回拨时刻，显式清空时发送 null，非法写入时间序列化为 null，不产生 Invalid Date。表单解释空维度兼容含义；列表以文字和颜色区分禁用、到期、宽范围及受限状态，控件有 label，装饰图标隐藏于辅助技术。scope 卡片不补充敏感连接数据或一键变更入口。

回归覆盖空 scope 兼容、过期等于当前时间、用途/节点/标签拒绝、归一化去重与未知值、显式清空、无秘密导入导出 round trip、至少一个共享 SSH 路径和一个 executor 路径；前端覆盖 mapper、编辑及列表徽章和无障碍标签，批量示例仅用明显假密钥。

`POST /api/v1/ssh-keys/preview` 仅允许已认证 admin 且保留 `ssh_keys:write`，
不新增 step-up 要求。请求为 `{private_key,key_type?}`，整个请求体上限 1 MiB，
包括尾随空白及未知长度传输；只接受一个 JSON 文档。
只解析候选密钥并返回 `{key_type,public_key,public_key_fingerprint}`，不读写数据库、
不连接 SSH、不回显私钥或解析异常，响应 `private, no-store`。无效、受口令保护或
类型不匹配返回安全 400，超限返回 413。

历史 `fingerprint` 保持规范化私钥文本的 SHA256 摘要，界面标为「私钥摘要」，
不是 SSH 公钥指纹。安全响应新增可选 `public_key_fingerprint`，只从真实公钥按
SSH 标准派生，未知不得回退到私钥摘要。CSV/JSON 的既有 `fingerprint` 字段及值
保持兼容，authorized_keys 内容不插入说明行；主机信任指纹含义不变。

列表及两种卡片优先展示标准公钥指纹，下一行单独展示历史私钥摘要；标准值空或未知
明确显示未知，不以旧 digest 代替。实际 CSV 保留 UTF-8 BOM 和既有八列顺序/值，
仅在末尾追加 `public_key_fingerprint`，完整顺序为
`id,name,username,key_type,fingerprint,public_key,created_at,updated_at,public_key_fingerprint`。
每条只派生一次公钥，派生失败时两个公钥字段均为空；JSON 与 GET 复用同一安全响应，
未知标准字段省略。authorized_keys 仍仅输出真实公钥及既有名称注释，不增加说明行。

导出预览只是已加载记录的有限字段样本，不代表当前服务端可导出集合的冻结快照；
下载仍须 fresh step-up、用途/权限过滤及身份当前性检查。JSON 预览新增可选标准字段，
CSV 在原四列末尾追加该字段，每格双引号包裹并正确转义引号，保留真实换行；
authorized_keys 预览跳过无公钥记录，不制造示例公钥。预览不新增请求或解密秘密。

轮换须显式检查当前候选后才能确认；修改草稿、返回编辑、关闭或身份失效清除预览。
禁用键可见但不能选择或预选跳过，补救入口返回现有密钥页。轮换不自动部署远端
公钥，也不以轮换启用禁用键。所有异步响应、复制和 finally 绑定本地操作及全局
认证代次，A→B→A 不恢复旧草稿。

`POST /api/v1/ssh-keys/:id/rotate` 仅 admin 且保留 `ssh_keys:write`；真实材料变更
要求专用 `ssh_key.replace` proof，元数据或相同材料不要求 proof。
请求仅接受 `{private_key,key_type?,name?}`；私钥必须非空，名称缺省保留、显式空白
拒绝。整个 body 上限 1 MiB，只接受一个 JSON，拒绝未知字段、null 和类型错误。
响应 `private, no-store`，不回显私钥。普通 `PUT /ssh-keys/:id` 保留离线修复能力，
不要求连接验证；轮换不能降级为 PUT 或忽略失败后替换。

普通编辑补入或替换私钥与轮换共用 `ssh_key.replace`，不接受导出、配置导入或其他
action 替代。服务端以锁定后的当前私钥与合法候选的实际私有分量比较；同键不同
OpenSSH/PEM/PKCS8 编码、换行及注释不构成替换，并保留原存储材料与历史摘要。
缺失、null 或空字符串不清除原私钥；非空纯空白仍是非法候选。合法候选可修复空或
不可解析的历史明文，但读取或解密故障不能当作空值放行。配置导入仍只使用原
`config.import` proof/grant，不重复要求 replacement proof。

fresh 指每次明确提交在真实 HTTP 403 条件挑战后，以
`persist:false,reuseCached:false` 获取本次界面操作拥有的证明；不复用客户端缓存。
服务端 proof 有效期严格为 300 秒，绑定签发主会话，但不绑定 key ID、候选摘要或
单次消费状态：同一主会话在有效期内仍可将其用于其他合法替换，不承诺不可重放。
普通编辑及轮换提交均持身份和撤销围栏，在同一事务内重读持久撤销事实并重新验证
proof，等待锁或 SSH 期间过期也拒绝。无 TOTP 的元数据或同材料操作仍可成功，
客户端不凭公钥指纹判断豁免；缺第二因子只能使用既有账户安全或受控离线恢复。

PUT 仅更新本次允许的字段，不回写并发私钥、LastUsedAt、创建时间或关联；
缺失/无效 proof 时附带元数据也不提交。两引擎事务均单次执行且不自动重试。
只有确定未开始或确认回滚成功的锁冲突/授权拒绝才返回确定拒绝；提交、回滚或
连接恢复无法确认时返回安全 500，不能宣称未保存，也不能据此自动续交。

服务端读取所有绑定该键的节点，包括 offline、archived 及历史 password-auth 绑定，
不依赖前端缓存或客户端节点列表。超过 256 个节点直接 `inventory_limit`，不联网、
不保存、不截断后通过。用候选密钥的内存副本及原 scope/username/disabled/精确 expiry
验证 `ssh_key_test` purpose 和每个节点 scope，绝不回退旧密钥或节点密码，不写
LastUsedAt、节点健康或 known_hosts。连接只握手后关闭，不运行远端命令。
轮换始终严格只读校验已有 known_hosts；全局 strict=false 或 auto-accept=true
不能豁免，未知或变化主机拒绝，信任文件不可读取时拒绝保存。补救通过现有节点测试/
人工信任流程，不自动登记。零节点只校验候选和 purpose，允许提交并显示无需连接验证，
不声称验证过 SSH，也不要求 known_hosts。

请求总预算 20 秒、SSH 阶段 15 秒、单节点 5 秒、最多 4 worker。返回全部已知节点
结果 `{node_id,name,status,error_code?}`；status 为 `verified|failed|unknown`，
错误仅限 `scope_denied|ssh_host_key_unknown|ssh_host_key_mismatch|connection_failed|timeout|not_checked`。
未完成节点不能计作通过，取消会关闭连接并回收 worker。请求取消不能撤销已提交事务。

全部通过后才进入不含网络的至多 2 秒短事务。PostgreSQL 先锁 nodes 表阻止新增、
删除和重绑 phantom，再锁密钥；SQLite 先取得写保留。完整比较键配置及有序节点
身份、名称、端点、用户名、认证类型、绑定、tags、archived 和集合，不把
last_used_at/updated_at 或健康漂移误判冲突。联网前及提交事务内均重查当前 admin、
token_version、会话到期和持久撤销；事务持有用户及撤销写入围栏。提交前再查
purpose/scope/expiry，仅定点更新 name/key_type/updated_at；真实材料变更才加密更新
private_key/fingerprint。保留其余元数据及并发 LastUsedAt。锁失败不重试；提交成功才返回 saved。
这是提交瞬间的数据库一致性保证，不承诺之后远端状态不变或阻止独立授权的离线编辑。

业务结果使用 200 envelope：`status=saved|not_saved`、`reason`、
`public_key_fingerprint` 和 `results`。saved 的 reason 为空；not_saved 的 reason
为 `validation_failed|validation_timeout|conflict|scope_blocked|trust_unavailable|inventory_limit|busy`。
格式/密钥错误 400、超限 413、不存在 404、身份/权限 401/403，非预期内部或不能确认
提交结果的错误为安全 500，不能伪称已回滚。每次处理记录一次 `ssh_key.rotate`
安全凭据审计，仅键 ID、结果、节点计数和固定 reason；审计上下文有界，不记录秘密、
原始 SSH/SQL 错误或 payload。审计成功标记 reason 为 `saved`，其他没有业务原因的
请求拒绝标记为 `request_rejected`。

向导确认页标注缓存数量仅为预估，服务端检查完整库存；proof 等待期间显示“等待
二次验证”，通过后才显示“正在验证候选连接，通过后保存”，不虚构精确保存阶段。
saved 才显示成功、新公钥指纹并刷新数据。
not_saved 显示“未替换，原密钥保持不变”及真实节点结果；只能返回修改并重新检查
完整库存或关闭，不保留子集成功作为授权。冲突须重新检查，其他固定原因指向现有
节点/密钥补救入口。网络中断、5xx 或非法响应均视为结果未知：清除草稿，提示核对
当前已保存公钥指纹，不保证原键仍在，不提供一键重放。成功后不追加第二轮连接测试。
独立的已保存密钥测试接口保留，节点失败说明仍使用固定安全分类，不返回远端任意文本。

编辑器与轮换各自拥有一次提交、验证码挑战和取消信号，关闭、换键、卸载、认证转换
或身份代次变化使旧操作失效；即使 token 恢复原值，旧文件读取、proof、写入结果也
不能恢复草稿、续交、更新缓存或发布提示。提交同步防重入，在途禁用可编辑字段，
关闭仍可取消挑战；关闭已发出的写入不承诺服务端回滚。首次真实 403 标准挑战最多
获取一次 proof 并续交一次，第二次拒绝需重新明确提交；HTTP 200 失败信封、普通
403 或网络失败不触发挑战续交，不改变通用 request 的历史兼容边界。

现存密钥编辑及轮换确认页说明真实替换需要二次验证、验证不会部署远端公钥；
普通编辑不要求 SSH 连通。未启用 TOTP 时输入候选可显示账户安全入口，但不阻止
首次条件准入；只有实际挑战才要求启用，不发送 proof 请求或第二次写入。安全页
只允许人工返回密钥列表，不恢复草稿或重放。取消验证码保持当前编辑草稿且无成功
反馈；proof 获取失败与提交结果未知分开说明，不伪装为 SSH 连通性失败。

普通编辑的确定 400/403/404/409/413 拒绝保留草稿并允许明确重试。网络错误、
408/429/5xx、无法确认目标 ID 的成功记录或 2xx 失败信封均按结果未知处理：清除
私钥输入、禁用本次表单继续保存，提示关闭后人工刷新并核对已保存公钥指纹，再
新开编辑。不得自动 GET→PUT、重试或显示“原密钥未变”。中英文采用相同安全语义，
不展示原始解析、SQL、SSH、proof 或敏感字段。

## 配置导入的安全结果

经典五类实体的结果保留 `nodes/ssh_keys/policies/tasks/system_settings` 与
`imported/skipped`，增加 `created/updated/rejected/disabled_imported`；
`imported=created+updated`，统计实际成功写入。skipped 仅表示冲突策略跳过，
rejected 表示逐项输入拒绝，disabled_imported 仅统计新建且禁用的密钥。
系统设置在 skip 模式仍更新。结构/资产图及未知或退役系统设置维持整体拒绝；
任何非预期数据库错误回滚整个事务，运行时发布失败继续使用既有 journal 补偿，
只有持久化与运行时转换成功才返回结果。

节点 `base_path` 使用与节点写入相同的校验规则。预览和应用均拒绝待写入记录的无效值。
省略字段或传 `null` 时，覆盖导入保留目标值，新建记录保持未设置。显式空字符串可清除
目标值。配置导出仍保留节点保存的原值，重新写入历史无效路径前需要更正该字段。

`warnings` 仅含 `{entity,index,name?,code}`，输入 index 从 0 起，name 经安全清理
且最多 120 字符；同 entity/index/code 不重复，最多 100 条，额外数量放入
`warnings_truncated`。固定码为
`invalid_input/invalid_scope/unresolved_node_scope/invalid_private_key/missing_private_key/`
`missing_password/missing_inline_private_key/unresolved_ssh_key/duplicate_name/invalid_reference/reference_conflict`。
界面只翻译固定码，不展示来源载荷、SQL、解析异常或秘密。重复名称引导修正文件；
名称格式及清空冲突按实体引导密钥范围复核或节点重绑。同一实体、同一输入 index 的
未解析伴随警告仍完整展示，但补救入口与名称警告合并，不额外引向其他实体；
不同实体或不同 index 的独立警告仍保留各自补救路径。

配置仍只导出 `version:"2.0"`，导入支持缺省、`"1.0"`、`"2.0"`；三者使用相同的
名称关联语义。保留 v2 document_id/资产图门控、10 MiB 限额及未知附加 JSON 字段兼容。
导出从同一数据库事务快照读取经典实体和资产图，保留旧 `ssh_key_id/allowed_node_ids`
的字段和值，并增加以下名称字段；名称仅用于本次解析，不是持久化身份：

| 字段 | 缺失 | 显式空 | 非空 | null / 非法 |
|---|---|---|---|---|
| Node `ssh_key_name` | 新节点不使用来源数字 ID；覆盖保留原关系 | `""` 解除关联 | TrimSpace 后按精确大小写查目标密钥名 | null 为未解析；非字符串为格式错误 |
| SSHKey `allowed_node_names` | 沿用旧数字范围的安全规则 | `[]` 取消节点 ID 维度限制 | 字符串数组，每项 trim 后非空且不重复，全部解析为目标节点 ID | null 为未解析；非数组、空/非字符串/重复成员为格式错误 |

名称允许逗号，不按 CSV 拆分。非空新名称优先于旧数字；旧 `allowed_node_ids` 若存在，
仍须通过原类型和数字列表格式校验，但不拿来源数字与目标 ID 比较。显式空新字段与
非空旧引用同时出现时返回 `reference_conflict`，不默默解除限制。不存在完整来源
ID→名称字典，不声称已验证二者的来源对应关系；缺旧字段不阻止名称解析。
同类输入 trim 后重名的每一条均 `rejected/duplicate_name`；引用歧义组始终未解析，
即使目标有同名记录也不猜。目标异常重复名同样不选第一条。任一范围名称无法解析，
整个范围失败，不保留可解析子集。范围缺目标/null 为 `unresolved_node_scope`，
节点密钥缺目标/null 为 `unresolved_ssh_key`；类型错误为 `invalid_reference`。

导出时，无绑定节点的 `ssh_key_name` 为 `""`，空节点 ID 范围为真正的 `[]`。
悬空、非法范围或不能无损 trim 表示的引用名称导出 null，不能伪装成空范围。
映射后实际保存目标数字 ID；改名不改变既有 ID 绑定，后续导出使用当前名称。

SSH scope 字段严格区分缺失、空字符串和类型错误；缺失覆盖字段保留原值，非字符串
范围或非 bool disabled 不得被强转为空范围。expires_at 缺失保留、null/空串清除，
其他值须有效 RFC3339。缺名称字段时，任何非空来源数字节点范围仍视为无法跨库映射，
即使目标库恰有同 ID 也不是映射证据。新键不安全范围清除未验证字段并最终强制禁用；
已经完整解析的名称范围仍保留目标 ID，不因其他旧字段无效而退化为无限制范围。
覆盖时整条拒绝，现有秘密、摘要、范围、禁用状态和元数据均不变。使用名称字段覆盖
已有禁用键不会自动启用；新键保留来源禁用事实，有有效私钥及完整安全范围的新键
可以启用。冲突 skip 不修改任何目标字段，但仍校验名称引用并报告警告，只计 skipped。

有效私钥经正常解析后重算摘要，不信任来源 fingerprint；无效私钥拒绝整条。
无私钥的新结构允许落库但禁用且摘要为空；覆盖未提供新私钥时保留并重新校验原秘密，
不得藉空输入启用。新节点先在事务内建立未绑定基础行，再解析密钥；关联失败仍保留
未绑定结构并警告。已有节点 overwrite 的显式名称无法解析时整行拒绝，包括主机、
认证类型、秘密及关系；缺名称字段仍按旧规则覆盖。覆盖不替换节点密码或内嵌私钥。
允许绑定禁用键，但不启用密钥、不自动改 auth_type，也不代表实际 SSH 连接可用。
按最终关系和真实凭据状态提示缺密码/内嵌私钥，不因已成功映射的来源数字重复报未解析。

节点与密钥的库存锁早于 rollback snapshot 和候选读取，持有至提交；PostgreSQL 按
nodes→ssh_keys、ID 升序锁实际行，SQLite 先取得写保留。缺失目标后来被并发创建时
不追认；唯一冲突、锁失败及任何保存/回填错误整体回滚，不降成逐项 warning 或自动重试。
基础行和回填仅计一次 created，最终覆盖成功才计 updated；不修改输入外实体。
运行时发布失败时，补偿按本次事务实际写入的主键撤销节点、密钥、策略、任务、设置和
资产图变更。跳过、拒绝或只读复用的记录不进入补偿写集。补偿在同一事务内锁定写入行、
核对导入后的值，并验证恢复后的任务依赖、凭据绑定和资产引用。发现已有并发修改或会
破坏后来提交的引用时，整笔补偿失败，并沿用运行时发布的失败保护。默认导出不含秘密，
不称完整恢复包。
补偿还核对导入提交后建立的 Restic 链接使用的实际任务密码、仓库定位和节点 SSH
访问条件。即使共享仓库的绑定由另一任务持有，恢复旧访问条件会影响该链接时也阻断补偿。

任务依赖在任何任务写入前校验最终候选图，保留按目标节点名称解析的前向引用；
来源数字节点 ID 不作跨库映射依据。缺失、自依赖、循环或 cron 不兼容的依赖拒绝
整条任务，新任务不落库、覆盖目标保持原样，拒绝项不得同时计入成功。循环检测遍历
完整候选图及其引用的已有链，不能将超过单任务校验深度的链视为已验证。

配置导入/导出和 Web 自备份在确认、文件读取、proof、grant、请求及下载副作用的
每个边界核对挂载、token、角色、本地操作与全局身份代次。关闭、卸载、降权及
A→B→A 清除草稿，迟到结果不再请求、下载或 toast；abort 不能替代身份检查。
已提交但结果未知时只引导核对事实，不自动重试提交。

### 轻量只读导入预览

`POST /api/v1/config/import/preview?conflict=skip|overwrite` 仅允许当前 admin，
默认 skip；预览不要求 TOTP、step-up 或临时凭据 grant。该路由使用独立的认证、
限流与请求大小中间件组，不经过写审计的 secured 组，也不另写预览审计。
真实导入的授权、两类审计、事务锁、运行时转换和失败补偿不变；旧客户端仍可直接导入。

预览完整读取最多 10 MiB（含 JSON 后空白），过限和非法输入返回安全 400；
处理绑定请求取消和 10 秒 deadline，读取失败、取消或超时不返回半份统计。
SQLite 使用同一连接上的 deferred 读事务，PostgreSQL 使用
`REPEATABLE READ READ ONLY`；整条预览链不得写表、伪写取锁或改配置/凭据文件。
预览与导入共享输入归一化、候选判断和完整依赖图规则，不以事务回滚模拟预览。
策略仍被任务引用时，预览与导入都拒绝将其转为模板。新任务关联及已有任务变更关联也拒绝模板，包含同一导入中的模板。真实导入在写入锁下重新检查这些条件。导入补偿遇到提交后新增的任务关联时拒绝恢复模板状态。

响应的 `basis=current_snapshot` 表明只是当前快照：`entities` 按
`nodes/ssh_keys/policies/tasks/system_settings` 固定顺序列出输入数及预计
`created/updated/skipped/rejected/pending_validation/disabled_imported`。
待提交校验的条目不重复计入确定成功或拒绝；`pending_checks` 只使用
`retained_secret/allocated_identity/pending_reference`。待校验项、警告、秘密提示
各最多 100 条，分别报告截断数量；警告沿用既有安全码和名称边界。
结构、非法设置或目标归属冲突仍整体阻断；合法文件中的逐项拒绝不阻止其他有效项提交。
重复任务覆盖仍仅以最终有效候选写入；预览按输入条目标记被后项取代的条目为跳过，
实际结果保留既有有效写入摘要，不把预览计数当实际写入承诺。

快照不加载库内秘密值，不触发模型解密 hooks；覆盖密钥但未提供新私钥时，
不从 presence 推断旧私钥有效，而是标为 `retained_secret`，仅在受保护的真实导入
事务内校验。默认目标路径需要新节点或策略 ID 时标为 `allocated_identity`，
不得用临时 ID 生成或验证路径；独立可判断的输入错误仍立即拒绝。依赖待校验候选的
条目传播 `pending_reference`，实际导入获得真实 ID 后、任何任务写入前重新完成校验。

`system_settings.will_write` 表示合法设置非空，`updated` 仅表示会执行覆盖写入，
不声称值必定变化；skip 模式仍写设置。不返回设置值或前后 diff。
`secrets` 只描述本次输入节点的 password/private_key 和密钥的 private_key 是否非空，
动作为 `supplied/preserved/missing/skipped/rejected`；presence 不代表目标凭据可用，
不返回库内秘密、摘要或指纹。资产图固定列出四类真实输入数：v2 非空为 `unknown`，
空为 `not_present`；v1 附加资产内容为 `unsupported`，不会按 v2 处理。
v2 holds 和非法图仍按原规则拒绝，不预测资产本地身份冲突或伪报零写入。

界面先显示预览，再由用户明确确认并进入 fresh step-up/grant；确认绑定本次
File、冲突模式、请求尝试和身份代次，切换模式必须重新预览。提交重新解析同一 File，
只发送一次真实导入，不提交预览 DTO，不自动重试或缓存秘密到浏览器存储。
`requires_apply_validation` 始终为 true：并发变更、资产冲突、运行时和实际写入均以
提交时检查及真实结果为准。轻量预览没有持久计划、签名、TTL 或基线冲突协议，
不承诺精确执行此前确认的快照；不得将预计结果或“无秘密”导出称为可安全完整恢复。

## 连接与凭据排障

- 节点清单 `/app/nodes?nodeId=7` 在原清单上方定位可见节点，复用编辑和复测入口。密钥页 `/app/ssh-keys?keyId=3` 单独读取对应密钥，凭据页 `/app/credentials?credentialId=5` 按管理员清单筛选。策略仍使用 `policyId`。各目标只接受一个十进制正安全整数，不带前导零。定位和返回不自动打开编辑器、修改、测试、批准信任或执行任务。
- 入口可带 `returnTask`、`returnNode` 或 `returnImpact`，按相同规则独立验证。仅由数值构造 `/app/tasks?taskIds=42`、`/app/nodes?nodeId=7` 与 `/app/overview?sshKeyId=3`，可由节点继续返回任务，或由密钥返回概览复查影响。只传目标 ID，不传任意重定向地址、秘密或测试令牌。页面及服务端权限照常生效。
- 只有明确的布尔测试结果才能判定成败。整批请求异常、重复或未请求的节点结果不得转成逐节点故障，缺行标为未知。保留的上次结果明确标注为历史。刷新关联节点不清空历史结果，只移除失效选择，不自动勾选新关联节点。测试用途与任务用途分别授权。密钥修改须确认共用影响，沿用原有条件挑战，未知写结果不自动重发。
- 应用凭据编辑在类型无法读取时保留当前草稿并允许重新读取。更改连接参数或密码前确认影响，策略与组合任务来源引用分别显示，未报告的来源数量保持未知。清单没有应用凭据有效期，不能推断过期或外部连接可用。
- 策略编辑分别呈现应用类型、应用凭据与告警升级策略的加载、空和异常状态。重新读取只针对所选依赖，不重置表单、清除现有绑定或代为保存。策略及升级策略提交期间锁定可编辑字段，失败允许在当前草稿继续处理。策略保存若遇网络中断或服务端错误，保留结果未确认提示，引导刷新清单核实，不自动重发。

## SSH 主机密钥信任

`SSH_STRICT_HOST_KEY_CHECKING` 只由环境变量控制（默认 true）。首次连接是否自动接受未知主机密钥由动态设置 `ssh.auto_accept_new_hosts` 决定，优先级 DB > `SSH_AUTO_ACCEPT_NEW_HOSTS` > 默认 false，保存后无需重启即生效；`sshutil.ResolveSSHHostKeyCallback` 的 Go SSH 回调、rsync/受管 Rsync executor 与安全风险卡片 `ssh_host_key_trust_posture` 统一经 `sshutil.AutoAcceptNewHosts()`（服务启动时安装 settings 取值源）读取。Fleet Doctor 是只读诊断，自带严格 known_hosts 回调，从不自动接受或写入 known_hosts。非法值按拒绝处理；受管 Rsync 仍在非法值时失败。已知主机的密钥变化（含改用未记录的算法）无论设置如何都拒绝。

启用严格校验时，Go SSH 的 CA 主机证书须包含实际校验的主机名或 IP 主体。对 `known_hosts` 中已有但当前 SSH 库无法使用的主机或 CA 条目，受影响地址继续按已知主机处理。自动登记、人工登记、OpenSSH 探测合并和轮换仍拒绝把替换密钥作为首次信任。已有可验证的条目继续使用 SSH 库的正常校验。

SSH dial context 约束拨号及握手；握手成功交接前，取消可认领并关闭 transport 以解除阻塞，取消先认领或交接检查已观察到取消时不得返回可用 client。交接成功后连接由调用方拥有，结束 dial context 不能让迟到的握手 watcher 关闭它；后续命令和传输由各自 owner 管理。主机密钥校验、未知密钥探测的零认证中止、TOFU 登记及轮换的严格只读 known_hosts 规则不因交接改变。

Xirang 对 known_hosts 的全部写入（Go 回调自动接受、人工信任、外部 OpenSSH 的首次登记）都在 `sshutil` 的同一写锁内重新读取文件后判定：已有相同密钥视为已信任，已有其他密钥按 mismatch 拒绝，因此同一主机不会并存两把不同密钥。rsync 与受管 Rsync 调用的外部 OpenSSH 一律带 `StrictHostKeyChecking=yes` 与 `UpdateHostKeys=no`（`sshutil.OpenSSHKnownHostsWriteGuard`；严格校验本身不阻止 OpenSSH 在认证后按 UpdateHostKeys 追加服务器公布的密钥），自身从不写 known_hosts。自动接受开启时，执行前由 `sshutil.RegisterNewHostKeyWithOpenSSH` 用与实际传输相同的 ssh 命令前缀（同一二进制、`-F` 隔离与端口；因此沿用 ProxyJump/ProxyCommand/HostName/HostKeyAlias/CA 及已记录密钥类型偏好）对 known_hosts 私有副本以 `accept-new` 探测，`PreferredAuthentications=none`、`BatchMode`、禁用复用与转发，确保在向目标主机提供任何密钥、密码或 agent 凭据前结束（跳板主机的认证与实际传输一致）；探测在独立进程组中运行（Linux），取消、30 秒超时或正常结束时整组回收，ProxyCommand/ProxyJump 辅助进程不会遗留；OpenSSH 追加到副本的条目在写锁内重新校验后并入 known_hosts（HashKnownHosts=no，以其解析后的主机形式记录）。副本无新增（不可达、已知或 OpenSSH 拒绝了变化的密钥）时不登记，由严格传输报告结果。Go 侧拨号与探测（`DialSSH`、节点探测、测试连接、信任探测）经 `sshutil.HostKeyAlgorithmsForAddress` 优先协商 known_hosts 中该主机已记录的密钥类型，其余算法仍在后备列表中；因此多密钥服务器上已记录的 Ed25519/RSA 密钥不会因 Go 默认偏好 ECDSA 而被误判为 mismatch，而已记录类型的密钥真的变化时仍报 mismatch。命中 `@cert-authority` 记录时优先协商证书算法（CA 自身的密钥类型不代表服务器原始密钥类型）。剩余风险：该锁只协调 Xirang 进程内的写入，管理员手工编辑或其他进程并发改写 known_hosts 不在保证范围内。

校验失败返回 `sshutil.HostKeyError`（`unknown|mismatch`），消息固定且不含主机名、地址或 known_hosts 路径，指向页面操作而非环境变量；以 `%w` 透传的任务 last_error 与 Docker 卷发现 502 消息沿用该文本，终端 WebSocket 关闭原因使用不超过 123 字节的对应短文本，Doctor 建议指向节点页「测试连接」。`POST /nodes/:id/test-connection` 在拨号阶段命中该错误时仍返回 200 `ok=false`，附加 `error_code`（`ssh_host_key_unknown|ssh_host_key_mismatch`）与 `host_key.{algorithm,fingerprint_sha256}`，其他失败保持泛化消息；凭据审计 metadata 增加 `host_key_issue`。

`POST /nodes/:id/trust-host-key` 仅 admin（`RequireRole("admin")` + 节点 ownership），body `{fingerprint_sha256:"SHA256:..."}`，空或非 `SHA256:` 前缀 400。服务端重新连接节点，只在 host key 回调内捕获密钥后立即中止握手，**不向未信任主机发送任何凭据**；先比对当前指纹与提交值，不一致即 409 `ssh_host_key_changed`（即使当前密钥已受信任，也不以幂等成功掩盖确认对象的变化），一致后才在 known_hosts 写锁内重新读取文件：已记录则 `already_trusted`，无冲突则追加。结果：成功 200 `{trusted, already_trusted, algorithm, fingerprint_sha256}`；指纹已变化 409 `ssh_host_key_changed`；已有冲突记录 409 `ssh_host_key_mismatch`（不提供覆盖）；strict 关闭 409 `ssh_host_key_checking_disabled`；无法连接 502。每次请求写 `node.host_key.trust` 凭据审计（success/blocked/failure，metadata 含算法、指纹、`already_trusted`、`stage=host_key_trust`）。

前端节点页测试入口（行/卡片、排障区、编辑器、保存后自动测试）遇结构化主机密钥失败时弹窗展示算法与指纹，不再 toast。unknown：admin 可「信任并重试」或前往 系统设置 → 安全；非 admin 仅提示联系管理员。mismatch：仅安全警告，任何角色均无信任按钮。信任请求进行中弹窗不可关闭，也不会被其他节点并发返回的主机密钥结果替换（该结果改为 toast），失败信息留在原弹窗；信任成功后关闭弹窗再重测，普通测试结果通过 toast 反馈，失败时可在节点页继续排查，不改动主机信任弹窗。mapper 只接受上述两个 code 且指纹非空，其余视为普通失败。回归覆盖未知/信任/重连、重复信任幂等、已信任其他密钥时提交旧指纹仍 409、错误指纹与冲突不改文件、并发/过期快照不写入第二把密钥、rsync 与受管 Rsync 始终严格并经 Go 路径登记、多密钥主机保留已记录的非默认类型密钥、零认证尝试、真实路由权限、DB 覆盖 env 即时生效，以及前端 mapper、三种弹窗状态、进行中关闭与并发探测。

手动连接测试只进行按需 SSH 握手，不执行 df、不返回或持久化容量，也不创建周期节点探测告警。
节点的 `status`、`connection_latency_ms` 和 `last_seen_at` 保留最近一次已提交的手动测试值，
旧 API 也允许单独写入 `status`。新的 `connection_test` 将最近提交的结果与它是否仍匹配
当前连接配置一同返回。有这份证据时，控制台用其中的结果展示和筛选最近测试。
连接参数或实际凭据变化后，控制台标明结果来自之前的连接配置。
升级前的测试没有保存这份结果证据，仍可显示历史时间但无法核实其对应的连接配置。
新版服务没有测试结果或时间的节点显示为未测试，单独统计，不计入测试通过或失败。
保存回包同时携带已有的测试结果，列表可在新测试完成前继续显示该结果及适用配置。
数据库用每节点单调序号给测试请求排序。受理事务读取节点和实际凭据并分配序号，提交后
才开始 SSH。写回时检查请求仍是最新受理的一次、节点和凭据的探测修订未变化、凭据有效期
状态未变化，并且请求仍有效。条件成立时更新探测结果和该次使用记录。等待新测试期间，
已完成的上次结果仍可与当前配置匹配。测试结果不反映实时在线状态。

已提交的探测结果携带 `probe_token` 用于与节点当前详情核对。过时结果返回 HTTP 200
及 `stale: true`，不携带探测值或可供确认的主机指纹。控制台经节点库存刷新发布结果，
随后查询节点详情确认结果仍有效，再显示对应的测试反馈和主机指纹。控制台提交主机
指纹时附上此 token。服务端先完成零认证握手和指纹核对，在 known_hosts 文件锁内、
实际追加之前重新核对最新已受理序号及修订。过时返回 409 `node_probe_stale`。省略 token
的客户端按原有指纹确认流程校验当前主机。节点连接测试的自动接受亦在文件锁内校验
当前探测。SSH 网络阶段及等待文件锁期间不持有数据库事务。

节点和 SSH 密钥的修订由 SQLite 和 PostgreSQL 写入时产生，覆盖普通编辑、轮换及导入
补偿。补偿不会恢复旧修订，探测序号保存在与节点同生命周期的独立表。升级和回退时须
停止并排空旧进程和在途请求，避免旧版整行写入混跑或回退清除仍在使用的探测序号。

SSH 密钥轮换对本次全部受影响节点显式验证，不能按旧 online 状态跳过。
迁移预检使用当次源/目标容量且仅放在预检响应中，空间不足仍是 warning；源、目标的凭据使用分别按各自节点、密钥及 `success|failure|blocked` 结果审计，不能以目标成功掩盖源的授权拒绝。
[节点诊断](alerting-health.md#ssh-fleet-doctor)按需验证 SSH、权限、工具和节点根分区空间，跳过备份目标目录。诊断不使用节点凭据探测备份目标，也不检查已退役的周期采样状态。

## 临时凭据授权与终端

`credential_access_grants` 是后端行记录授权，不是 bearer token。仅保存请求者/审批者安全 ID 与标签、action、purpose、资源 ID、status、UTC expiry、TTL 和有界脱敏 reason；不得保存 token、step-up、OTP、命令、流、文件、导出内容、原始 SQL、endpoint/proxy 或敏感主机信息。

终端授权通过 `POST /api/v1/credential-access-grants/terminal` 创建，主认证 + admin + step-up 后可按当前单管理员部署流程自批准。匹配元组是 `(requester_user_id, requester_role, action=terminal.open, purpose=terminal, node_id)`，同时要求活动状态和未来 expiry。

终端 WebSocket 首消息按主 token、admin、step-up、node ID、grant 的顺序检查，随后才加载节点、解析凭据和 SSH dial。grant 是附加控制，不能替代 token purpose、角色、资源权限、step-up 或 SSH scope；因此同样保护内联节点凭据。缺失、过期、撤销、拒绝、用户/角色/操作/用途/节点不符均失败关闭，使用机器码 `CREDENTIAL_GRANT_REQUIRED` 等安全拒绝信号。

已打开终端不晚于 JWT 或 session 时限关闭，并定期及每次转发输入前重新核对持久化撤销和当前用户权限；无法确认即关闭。关闭使用有界 WebSocket control write，先关闭 SSH transport 再等待 worker；终端关闭审计共用有界预算，写入失败不无限延长 handler。

前端通过 typed API 将 `nodeId/reason/requestedTtlSeconds` 映射为 `node_id/reason/requested_ttl_seconds`，step-up 走既有请求 header/option；默认 TTL 为 10 分钟，可请求 1–30 分钟，reason 上限为 240 个字符。DTO 全部映射 camelCase，未知 status 保留为 `unknown`，不视为活动或过期；非法 ID/TTL 不得成为 NaN，缺审批者不得虚构。grant、reason、拒绝状态均不进入 localStorage/sessionStorage。

终端 reason dialog 状态仅保存在组件；复用 `ensureStepUpProof()`，一次性 grant/action 请求使用不持久化 proof，不复用缓存。grant-required close 不视为登录过期，不卸载父终端；脱敏且有界地展示 detail。空/超长 reason 阻止提交并有可访问提示。成功清理瞬态草稿并通过原连接流程重试一次；失败保留 dialog，取消清理状态且不重试，不改 auth session。

当前其他已实现的 grant 通过 `/credential-access-grants/` 子资源创建，并在真实操作前匹配，不能复用 terminal grant：

| 创建子资源 | action / purpose | 资源与边界 |
|---|---|---|
| `config-import` | `config.import / config_import` | admin 系统级，任何导入写入前 |
| `config-export` | `config.export / config_export` | admin 系统级，仅 `include_secrets=true`，读取/序列化秘密前 |
| `system-backup-download` | `system.backup_download / system_backup_download` | admin 系统级，Node/Task/Policy ID 均 NULL；打开数据库备份内容前 |
| `snapshot-restore` | `snapshot.restore / snapshot` | admin，当前 Task ID，远端恢复前；列表/浏览/搜索/diff 无此要求 |
| `task-restore` | `task.restore_trigger / task_restore` | admin，当前 Task ID；创建仅验证存在性和当前恢复资格，不保存目标路径/payload |
| `task-manual-trigger` | `task.manual_trigger / task_command` | 受保护的手动触发与紧急备份，按当前 Task ID、任务触发权限及归属校验 |
| `task-batch-trigger` | `task.batch_trigger / task_command` | 每个去重后的 Task ID，任务写权限及 ownership |
| `batch-command` | `batch_command.create / batch_command` | 每个去重后的 Node ID，任务写权限及 ownership |

以上均叠加对应 action step-up 和主认证。管理员 grant 列表是只读筛选/查看入口，不提供批准、拒绝或撤销按钮。回归覆盖 TTL/reason/DTO、真实 RBAC 与 step-up、全部元组不匹配及到期边界、gate 早于秘密读取或执行、授权创建/使用/拒绝审计、终端撤销与关闭、grant-required dialog 重连和无浏览器持久化。

任务页「触发」先向 `POST /api/v1/tasks/:id/trigger?mode=backup` 提交单任务请求。服务端在预约运行时核对已保存的任务、策略和节点归属。符合条件的独立 Rsync、Restic 或 Rclone 备份只要求当前主会话、`tasks:trigger` 权限和适用的节点归属。命令任务、带策略脚本或应用感知 hook 的备份、以及作为链头的备份走受保护的触发流程。存在前置任务时仍须从链头执行。

只有首次请求收到真实 HTTP 403 和 `STEP_UP_REQUIRED` 时，任务页才申请该操作的 fresh TOTP proof 和 Task ID 临时授权，再向不带 `mode` 的端点提交一次。未启用 TOTP 时显示账户安全入口。普通权限拒绝、结果未知及失效会话不会触发续交。不带 `mode=backup` 的请求、任务页「重试」、告警重试、批量触发和节点紧急备份沿用各自的验证流程。预约和执行边界见[持久化执行与调度](task-execution-recovery.md#持久化执行与调度)。

数据库备份下载的系统级授权允许该管理员在 TTL 内导出 Web、cron 两个受信任来源的
受管数据库备份，不是单文件 ticket，也不能用配置导出的 proof/grant 替代。
`POST /api/v1/credential-access-grants/system-backup-download` 接受
`{reason,requested_ttl_seconds?}`：reason 沿现有脱敏校验，1–240 Unicode 字符；
TTL 缺省 600 秒、范围 60–1800 秒。专用 proof 有效期为 300 秒。
grant 沿既有非一次性事实，界面每次明确下载仍申请 fresh、不持久化、不复用缓存的
proof 和新 grant，不自动重放失败请求。digest 条件只防止所选产物漂移，不定义授权范围。
数据库副本可能包含全库身份、凭据密文和业务信息，不能按普通配置导出的敏感性处理；
不导出外部加密密钥，不新增在线恢复，创建及列表不新增二次验证要求。

面板订阅认证 generation 与过渡 barrier：失效同步中止旧 bound signal，撤销 owned
proof 及其在途 POST、reader 和已准备的保存目标。即使 token/role 同批 A→B→A，
或 barrier 同批开始/结束，也清空旧内容与草稿；只由新挂载内容重读列表和观察信息，
不自动恢复写操作或挑战。原生保存目标的准入和取消限制见[备份恢复](../../admin/backup-recovery.md#系统数据库备份下载)。
下载准入的 proof 存储故障及缺 session binding 返回安全 503，并记录
`failure/admission/authorization_unavailable`；缺预算 503 为
`failure/admission/budget_unavailable`，真正的 proof/grant 拒绝仍为 `blocked`。
proof 事件与下载结果事件由 metadata 区分，不能以同 action 的总条数代替结果审计。

只读管理页按数据库**存储状态**精确筛选，不按浏览器时钟改写状态、二次过滤分页结果，
也不因 GET 将记录写回过期。常用筛选为全部、active、expired；requested、approved、
denied、revoked 归入其他/历史记录状态，不表示当前存在管理员审批待办。未知 wire 状态
在全部结果中显示为未知，不提供 `status=unknown` 查询。当前用户经对应二次验证后自批准；
本页不新增授权能力，active/approved 徽章也不承诺操作当前可用。

到期提示独立于记录状态：只使用原始带显式时区的 RFC3339 时间解析出的有限时间戳，
与浏览器当前时间比较；等于当前时间视为已到期，缺失或不可解析时显示时间未知，
不展示非法日期文本。桌面、移动与详情使用同一提示；前台本地时钟推进展示，隐藏暂停、
恢复可见立即更新，不周期请求 API。未到期不代表获得授权，实际操作仍由服务器校验
身份、角色、资源、存储状态及 expiry。

“本页”仅为当前响应 items 数量，“筛选结果”为服务器 total，分页使用响应中的
page/pageSize/total，不表示系统有效授权总数。时间范围按创建时间过滤，默认近 24 小时，
旧记录可选择全部时间。筛选、翻页、查询或刷新会同步移除旧结果、计数及详情；
加载、成功空结果、403 与其他失败分别显示，错误提供显式只读重试且不冒充零结果。
结果及迟到响应绑定当前 admin 身份、认证代次与查询，身份转换期间不挂载请求或旧详情。

节点紧急备份 `POST /nodes/:id/emergency-backup` 保持 `tasks:trigger` 与节点 ownership，使用 `task.manual_trigger / task_command` step-up。空任务集合也须通过二次验证。服务端按 ID 升序一次性选取该节点的 policy 来源 rsync/restic/rclone 任务，先核对整组逐 Task ID 的有效 grant，再开始触发，不能把 Node ID 当作 Task ID。任一授权缺失时整组不提交。授权后的业务触发仍可部分失败，`task_ids` 仅返回成功提交的 Task ID（不是 Run ID），`triggered` 为其数量，`errors` 经共享脱敏处理。整组准入沿用批量授权的时间点语义，期间撤销不保证能原子取消全部任务。

节点页确认紧急备份后重新读取完整任务库存，使用不持久化、不复用缓存的 proof，依次建立所需短期 manual-trigger grant 后仅提交一次；库存或 grant 失败不提交，部分业务失败明确显示错误。页面离开或认证会话变化后不继续旧操作，不自动重放网络结果不确定的提交；已创建 grant 按原 TTL 到期，不自动撤销。

终端每次新的连接操作都在创建 WebSocket **之前**完成 fresh step-up（`persist:false,reuseCached:false`），不在首消息认证的五秒期限内等待用户输入。终端关闭后不自动退避重连、刷新令牌重连或随页面可见性复活；共享日志 socket 保持原自动重连策略。用户明确重连建立新的 SSH 会话，不恢复原 PTY，且不得复用普通断线前的 proof。认证取消或失败停止该次连接，不自动反复挑战。首帧为 auth，在它之前及连接结束后不发送键盘或 resize 帧。父组件轮询导致的回调身份变化不重建连接，节点、token、会话代次变化及卸载使旧操作失效。

普通结束和失败均保留终端输出及可复制的安全状态摘要，不因 1000/1001 自动关闭弹窗；
1000 不证明远端 shell 正常退出。1006 显示网络中断，1007 显示节点不可用，1011 显示
连接失败，非 grant 的 1008 显示需重新验证，其他代码使用通用结束说明，不展示 raw reason。
只有同次准入的 grant 成功可消费暂存 proof 续接一次，再次拒绝即停止；人工重连使用
新的 attempt 和 proof，迟到 proof、grant、socket 回调及连击不得创建额外连接。

同一次初连遇 grant-required 时，组件私有操作记录暂持本次 proof；grant 成功后通过一次性 handoff 续接，通常不增加第二次 OTP。grant 返回标准 `STEP_UP_REQUIRED` 时仅重新验证并重试一次；其他失败保留原因草稿并清失效 proof，等待人工提交。续接再次被 grant 拒绝时不自动循环申请。取消、普通断线、身份变更和卸载清除记录，只有绑定相同身份的 grant 成功续接可消费 handoff 一次；这些前端生命周期约束不表示服务端 token 具有一次性消费语义。proof、grant 与原因不进入浏览器持久存储。

## 凭据使用审计

`credential_audit_events` 是领域事件表，补充 hash-chain HTTP `audit_logs`，覆盖 GET、WebSocket 和后台执行。SQLite/PostgreSQL 的 metadata 都是 text JSON；需要检索的事实加明确列和索引，不依赖专属 JSON 查询。

事件记录安全 actor/resource ID、action/purpose、资源 ID 与关联、安全结果 `success|failure|blocked`、脱敏 error 和小型 metadata。source 用 `ssh_key_id=<id>`、`node.password` 等标签，不含值。维护测试、导出、节点测试、terminal open/failure/close、任务 manual/restore/batch/运行时用凭据、drill、文件浏览、卷发现、配置导出、Doctor 和迁移预检的动作身份；历史 probe/metrics/节点日志动作仍可展示，但退役生产者不再写入新事件。

禁止密码、私钥、TOTP/JWT/recovery code、解密执行配置、终端流、SFTP/file/export payload、Docker 输出/卷名、诊断输出及完整命令。metadata 只保存数量、阶段、格式/scope、安全 hash、run ID、延迟和布尔值；含 `private/password/token/secret/credential/config/output/stream/command/content/payload` 的 key/value 丢弃。错误使用共享 sanitizer，输出标记 `输出:`、`output:`、`stdout:`、`stderr:` 后替换为 `[REDACTED_OUTPUT]`。字段必须有界；JSON marshal 失败保存 `{}`。

一般调用点尽力写审计：nil DB 或无 runtime context 为 no-op，写失败仅由 `logger.Module("credential_audit")` 发安全警告，不改变主操作结果；有明确原子审计要求的操作（如 [Legacy Rclone reconciliation](task-execution-recovery.md#旧版-rclone-可变代次)）必须失败回滚，不能套用默认尽力规则。runtime 通过 `WithRuntimeContext/WriteRuntime` 保持 task/run/policy/node/actor 关联。后台只记录有意义的阻断/失败，不逐成功 dial 写无限事件。

回归验证禁用 metadata key/value、字段长度和输出脱敏、terminal 不含输入输出、各使用点安全身份与资源关联、runtime 合并上下文、无 DB/context，以及显式原子审计边界的失败回滚。

## 敏感存储与设置风险摘要

`policies.pre_hook/post_hook` 含秘密，模型 hook 保存时加密、读取时解密。非管理员响应为空，非管理员非空输入 403，更新空/隐藏字段保留原 hook；管理员可按命令验证规则设置或清空。内置应用导出仅在执行时从加密应用凭据生成，创建/更新只保存 profile 和 credential ID，不持久化生成的含密码命令。脚本通过 SSH 的标准输入交付，输出不得进入日志。旧钩子识别、节点授权与入备要求见[传统应用感知备份](task-execution-recovery.md#传统应用感知备份)。

敏感 setting（如 `smtp.password`）注册 `Sensitive: true` 并加入 v1→v2 迁移 allowlist；Update/UpdateWithTx 入库前加密，空值可为空，在服务边界解密。GetEffective 数据库读取失败时保留已有过期缓存，不能用 env/default 覆盖缓存。迁移计数覆盖 policy、app credential、integration proxy 和全部现存敏感 setting。环境覆盖和当前实现例外见[环境变量](../../env-vars.md)。

Task 所有响应中的嵌套 policy 仅含 `id/name`，管理员也不能经任务接口读到解密 hook/演练脚本。

`GET /api/v1/settings/security-risk-summary` 只读且仅 admin，任何风险项都不修改节点、密钥、配置、known_hosts 或远端。类别为 `root_ssh_users`、`reused_ssh_keys`、`sudo_enabled_nodes`、`broad_scope_ssh_keys`、`disabled_ssh_keys_in_use`、`expired_ssh_keys_in_use`、`stale_ssh_keys`、`recent_credential_operations`、`weak_security_defaults`；零发现仍保留类别。examples 只含脱敏节点/密钥名字、设置标签或 action 数量，限制为实现的 `maxSecurityRiskExamples`，总 count 独立返回；不回显审计 metadata/error 或连接信息。查询失败返回标准 internal error，不包装成部分成功。

前端 `generated_at/total_risks` 映射 camelCase，未知 code 回退已知安全值，未知 severity 回退 warning，非法数量为零，缺数组为空；卡片只显示建议，不提供停用、旋转、重设 scope 等一键操作，请求失败不把旧结果标为当前确认。回归覆盖权限、全部风险类别、零项、有界脱敏例子、mapper、无变更入口，以及 policy hook 加密/可见性/保留和完整加密迁移。

## 应用凭据的策略引用

`GET /api/v1/app-credentials/:id/references` 使用现有 `app_credentials:read` 权限，仅
admin 可读。缺失/过期认证返回 401，operator/viewer/未知角色返回 403；不收窄原有
策略读权限。成功信封为 `{code:200,message:"ok",data:[{id,name}],total,page,page_size}`，
空页的 data 为 `[]`。正整数凭据 ID 才有效，零、负数、非数字或溢出返回安全 400；
凭据不存在为 404，数据库故障为安全 500，不回显 SQL、配置或秘密。

存在性查询只投影凭据 id，引用查询只投影策略 id/name 到无秘密模型 hook 的 DTO；
不加载凭据 config、完整 Policy、hook、executor 或连接端点。引用定义始终为
`policies.app_credential_id = :id`，包括未设置 app_profile、禁用或不同类型的策略。
计数和列表查询均检查错误。List/Get 计数失败不能返回伪零；Update 在保存与 hook
清理的同一事务内取得响应所需计数，计数失败回滚该事务。

分页复用 page/page_size 与 limit/offset 约定，默认每页 20、上限 500、默认 ID
降序；客户端显式请求 ID 升序。分页偏移的整数乘法溢出返回安全 400，超过末页仍返回
空数组及真实 total。各次请求及同次计数/列表不承诺持续快照，引用可以增加、删除、
改绑。删除每次独立重查引用，已提交的新绑定使其返回 409；这不等同于数据库外键
保证，也不宣称对现有 count/delete 微窗口提供全局并发写入围栏。

多来源任务的 PostgreSQL 来源使用同一应用凭据，并在保存任务时同步独立的外键引用。引用中的凭据仅允许 PostgreSQL 类型。删除凭据时同时检查多来源任务和策略，数据库外键覆盖多来源任务保存与删除凭据之间的并发窗口。策略计数与策略引用列表继续保持原义，应用凭据响应另提供 `composed_reference_count`。导入其他安装的多来源配置时，管理员必须明确选择本机凭据。导出的旧 ID 仅用于匹配该次导入请求中的映射，不赋予任何本地凭据权限。

管理员在应用凭据清单中查看每个凭据的引用数量，包括零。计数是可聚焦的原生按钮，读屏名称包含凭据名和数量；正数为 info，零为 neutral。该按钮在所有屏宽都属于同一清单，不另做一套隐藏交互。打开只读对话框时只传入凭据 `id` 和 `name`，不传入 config、密码或连接信息。

对话框仅在 admin、持有 token 且不处于身份转换时请求和展示。角色、token 或身份转换变化立即关闭并清空。每次打开、切换凭据或翻页都重新读取，并取消上一次请求；关闭、卸载、过期响应和 A→B→A 不得写回旧结果。固定每页 20 条，按策略 ID 升序，只提供上一页和下一页。引用数据只留在该次对话框内存，不进入 URL、localStorage 或全局缓存。

成功且 total 为 0 时说明当前没有策略引用。404 说明凭据不存在并可关闭，不显示成空引用。其他失败提供当前页重试，不把失败当成空列表。total 大于 0 但当前页没有记录时说明引用已变化，可回到第一页，不自动循环请求。刷新是显式动作。新请求进行时不把上一页的策略链接当作当前结果。

每一行只显示策略名称和 ID，并用该数值 ID 组成 `/app/policies?policyId=<id>`。长名称换行，读屏名称包含策略名和 ID。说明写明引用可能变化，删除时服务器会重新检查。查询不是删除授权，不以本地数量禁用删除。

凭据清单请求携带 AbortSignal。失败显示可重试错误，不进入“暂无凭据”，也不用旧数量或失败后的零宣称当前引用。身份转换期间不挂载凭据内容，也不重定向正在转换的管理员。非 admin 仍在挂载前进入概览，且不请求凭据或引用。

编辑凭据时，密码字段始终展示静态说明：更改密码会影响引用此凭据的策略，留空保留原密码。说明通过 `aria-describedby` 关联密码输入，即使缓存的 referenceCount 为 0 也保留。不为此额外探测引用，不改变留空密码的更新协议。

客户端引用 DTO 只接受 `id` 和 `name`。非法载荷使用 `credentials.referencesInvalidResponse`，不得当成空列表。

策略页只接受唯一且匹配 `/^[1-9]\d*$/` 的安全整数 `policyId`。无效值或重复参数保留
在 URL 中并显示参数错误，不误定位策略。有效时按 ID 精确过滤，临时隐藏并旁路原
keyword，但不改写其持久状态；目标切换清空选择并回到第一页，批量操作只覆盖目标。
「显示全部策略」仅删除 policyId、保留其他参数，使用正常导航并支持 Back/Forward。
没有 policyId 时沿用原搜索分页行为。

定位标题位于移动卡片和桌面表格之外，是唯一可见的命名焦点目标，含名称及 ID。
成功加载且目标存在后，每个 location/token/目标组合只自动聚焦一次；轮询或后续操作
不再抢焦点，不自动打开编辑器或写入。身份转换或请求失败时不基于旧库存宣布找到；
加载失败优先显示重试，成功但目标不可见时说明「找不到该策略或当前账户不可见」。
