# Changelog

## Unreleased

### 构建与发布

- 修复 Docker Hub 将镜像配置下载重定向到带签名的存储地址时，额外的 Registry 授权头可能导致 HTTP 400 的问题。保留镜像摘要和病毒库签名验证。

## [0.80.1](https://github.com/xiangnan0811/xirang/compare/v0.80.0...v0.80.1) (2026-12-14)


### 🐛 Bug Fixes

* **build:** 修复 Docker Hub 重定向下载镜像配置时的授权冲突 ([#803](https://github.com/xiangnan0811/xirang/issues/803)) ([e1d7fcc](https://github.com/xiangnan0811/xirang/commit/e1d7fcc8720c27130522b0353d644c3bd1e21399))

## [0.80.0](https://github.com/xiangnan0811/xirang/compare/v0.79.0...v0.80.0) (2026-12-14)

### 备份与恢复

- [#801](https://github.com/xiangnan0811/xirang/pull/801) 官方单容器启用内置处理后自动检查 ClamAV 病毒库，正常间隔为 6 小时。新库通过验签和试扫后，在任务之间切换。更新失败时保留仍有效的库并自动重试。扫描 Worker 继续禁网。
- 管理员可在 **备份 → 文件 → 处理覆盖** 查看日库版本、构建时间和下次检查时间。日库从构建起满 5 天预警，满 7 天停止使用过期的扫描证据。换库后，预览和受管恢复可能需要等待重新扫描。

### 升级与回退

- 从 0.79.0 升级时，先保全数据库、配置、匹配密钥和备份，等待在途处理及恢复任务完成，排空并停止旧进程，再按原方式更换镜像并重建容器。无需数据库迁移、新增挂载或下载凭据。自动更新需要 DNS 和到 `database.clamav.net` 的 HTTPS 出站连接。
- 请为容器可写层预留磁盘空间，供完整病毒库下载、候选库验证和上一版保留使用。空间不足时更新会失败，息壤会继续使用仍有效的已确认版本。
- 重启容器保留已确认的病毒库。删除并重建容器会丢弃本地更新缓存，离线重建前请确认镜像初始库仍在有效期内。回退到 0.79.0 会恢复仅随镜像更新的行为，日库过期后可能再次影响扫描和受管恢复。

## [0.79.0](https://github.com/xiangnan0811/xirang/compare/v0.78.3...v0.79.0) (2026-12-13)

### 备份与恢复

- [#800](https://github.com/xiangnan0811/xirang/pull/800) 更新内置 Worker 的 ClamAV 病毒库，修复旧病毒库过期导致文件扫描结果无法确认的问题。镜像内置日库 28208 的构建时间为 2026-12-11 06:28 UTC。日库超过七天后，时效警告可能影响新扫描、预览和受管恢复。病毒库随镜像更新，重启原容器不会刷新。
- 减少高延迟连接下快捷恢复的等待。恢复到指定路径时，同一次执行中的工作区、交付和启动步骤共用已验证的目标工具，合并远端目录检查。指定路径上的多服务复查也只在本次复查内准备一次工具，无需在节点预装程序。
- [#798](https://github.com/xiangnan0811/xirang/pull/798) 管理员可从恢复页找回自己发起的快捷恢复，查看进度和历史结果。已确认的文件交付、应用启动和就绪检查分别显示。检查超时后保留此前已完成的步骤，作业耗时按实际结束时间计算。
- 直接路径恢复优先在目标端校验文件，减少传回完整文件的流量。预检后可选择只恢复文件、直接使用 Docker Engine 或使用目标已有的兼容 Docker Compose。原生项目使用独立的管理文件，保留原配置和已有 `.env`。
- 恢复结果可从通知进入详情。对于已交付且有启动证据的应用，可以重新检查运行情况，复查不重复启动服务，也不改写原始结果。

### 升级与回退

- 从 0.78.3 升级无需数据库迁移或新增环境变量。先保全数据库、配置、匹配密钥和备份副本，等待在途恢复及处理作业结束，排空并停止旧进程。按原部署方式替换镜像并重建容器，刷新页面加载配套前端。新流程适用于换版后发起的恢复，已有资产可能需要等待重新扫描。
- 原生 Compose 管理需要目标已有兼容的 Docker Compose v2 或更高版本。已有目录和容器不会自动转换。回退会恢复旧版的就绪超时问题及旧病毒库，先核对已交付文件和运行服务，避免重复启动。
- 旧版 Core 无法读取包含 `readiness_timeout` 或 `readiness_failed` 的交付详情。保留新版数据库直接回退时，相关历史链接可能显示不可用。需要查询这类记录时请使用支持新回执的版本。若必须恢复升级前的快照，请先保全升级后的数据库和匹配密钥，核对快照之后已交付的目录和容器。

## [0.78.3](https://github.com/xiangnan0811/xirang/compare/v0.78.2...v0.78.3) (2026-12-12)

### 备份与恢复

- 新接收的快捷直接路径隔离恢复在预检和一次 TOTP 验证后，可在作业执行时限内继续，不因登出或本次短期写入授权到期而提前停止。执行时限从接收时计算，包含排队时间；既有作业和恢复点不改写。
- 恢复页可展示实际观察到的处理阶段、上传进度和网络提示。文件交付与服务启动仍以已确认结果为准；结果未知时请先检查目标状态再重试。既有安全检查和目标保护继续适用，无需新增配置或权限。

- 快捷恢复复用 SSH 连接，减少高延迟网络上的往返。其他进程在远端用户主目录增删文件时，目录大小变化不再误阻断恢复准备。仍会校验目录身份、权限及辅助程序文件完整性。详见 [#796](https://github.com/xiangnan0811/xirang/pull/796)。

### 升级与回退

- 升级前保全数据库、配置、匹配密钥和备份副本，等待旧进程完成在途作业并停止后再切换配套镜像。新版 Core 接收的快捷直接路径隔离恢复使用独立执行时限，默认 2 小时。重新加载页面后可查看新版进度。无需数据库迁移。
- 回退前也请排空在途作业。回退至旧版会恢复短期授权限制和旧的进度展示，可能再次遇到恢复准备误判。回退不会撤销已交付的文件或已启动的服务，既有数据库降级限制仍然适用。
- 如果取消恢复时操作已发出、结果尚未确认，旧版可能把未知结果显示为失败。重试前请先检查目标目录和服务状态。

## [0.78.2](https://github.com/xiangnan0811/xirang/compare/v0.78.1...v0.78.2) (2026-12-11)


### 🐛 Bug Fixes

* **backup:** 修复高延迟网络下的快捷恢复超时 ([#794](https://github.com/xiangnan0811/xirang/issues/794)) ([e7bfef2](https://github.com/xiangnan0811/xirang/commit/e7bfef2e0d0af65df09e956c149d0028cfadb93f))

### 备份与恢复

- 快捷恢复并行传输和回读目标文件。直接路径恢复会在目标节点顺序完成每组目录检查，减少高延迟 SSH 连接上的往返。文件、目录和相对符号链接可跨越同一次尝试的正常续租，全部通过校验后才会交付。
- 修复快速结束的 SSH 命令先关闭通道时，息壤偶尔把正常关闭判为错误并中断恢复准备的问题。
- 直接路径恢复必须在预检有效期内启动。已接收的作业可继续到本次写入授权或执行时限中较早的一项到期。
- 达到作业执行时限时，恢复页显示明确的超时提示。若目标端已接收操作但缺少回执，页面继续提示结果未确认，并保留已确认的交付状态。
- 安全扫描工具失败时，息壤会按重试限制结束当前尝试，其他扫描可继续运行。扫描最终失败后，恢复页提示重试或选择其他恢复点。

### 构建依赖安全更新

- 使用 Go 1.27.5 和 `golang.org/x/net` v0.64.0 修复 GO-2026-7051。随模块解析更新 `golang.org/x/crypto` 至 v0.60.0。Core 镜像使用 Alpine 3.23 的 `openssh-client-default`、`openssh-client-common` 和 `openssh-keygen` 10.2_p1-r2。

### 升级与回退

- 完成在途恢复，保全数据库、配置、匹配密钥和备份仓库，再更换单一 Core 镜像并重新加载页面。修复对换版后新发起的恢复生效，已有合格恢复点可继续使用。本次无新增配置或数据库迁移。
- 回退前完成在途恢复。旧版仍会在预检到期时停止执行，并可能无法读取新版记录的超时交付详情。目标节点已交付的文件和已启动的服务可继续使用。
- 单镜像用户按原流程替换镜像即可使用同版 Core、内置 Worker、恢复工具和 supercronic。使用可选独立 Worker 的部署需要按原流程排空在途处理，配套重建、签名并切换同源镜像和闭包。回退至旧镜像会恢复旧 Go 依赖的漏洞风险。
- 替换镜像前，使用无主体 SSH 主机证书的节点须由现有可信 CA 重新签发，列入息壤实际连接的主机名或 IP。若某个连接地址和端口唯一的可信记录是 DSA（`ssh-dss`），管理员须通过独立可信渠道核对受支持的主机密钥，再[更新已知主机指纹](https://github.com/xiangnan0811/xirang/blob/main/docs/admin/security.md#更新已知主机指纹)。已有有效的 RSA 或 Ed25519 记录可直接继续使用。

## [0.78.1](https://github.com/xiangnan0811/xirang/compare/v0.78.0...v0.78.1) (2026-12-10)


### 🐛 Bug Fixes

* **backup:** 修复跨节点同路径恢复预检 ([#792](https://github.com/xiangnan0811/xirang/issues/792)) ([a90d875](https://github.com/xiangnan0811/xirang/commit/a90d875e1005f06a7a1b8da0e0c07143f06fc087))

### 备份与恢复

- 跨节点恢复组合备份时，源与目标文件系统独立即可沿用相同的目录路径。恢复仍会核对实际目标身份，并保护已有目录免被覆盖。
- 耗时较长的预检可以返回实际结果，修复 Core 写入超时导致浏览器看到 502 的情况。预检冲突和不可用错误可通过服务日志的请求 ID 定位。
- 缺少来源证明的组合恢复点会在快捷恢复开始排队扫描前给出明确提示。新备份提交后若缺少证明，服务日志会记录对应的恢复点和任务执行编号。

### 升级与回退

- 排空在途操作，保全数据库、配置、匹配密钥和备份仓库。标准单镜像部署沿用原有挂载换版。本次无新增数据库迁移。替换 Core 及其内置前端并重新加载页面后，修复对新发起的预检和恢复生效。已有来源证明的恢复点可继续使用。
- 回退到 v0.78.0 会恢复同名路径误判及长预检写入超时行为。已交付到目标节点的文件和已启动服务在换版后保留。

## [0.78.0](https://github.com/xiangnan0811/xirang/compare/v0.77.1...v0.78.0) (2026-12-09)


### ✨ Features

* **backup:** 支持单镜像恢复与大文件处理 ([#790](https://github.com/xiangnan0811/xirang/issues/790)) ([d5845ed](https://github.com/xiangnan0811/xirang/commit/d5845ed6d79957950432f3f540c3109f4c475cf0))

### 备份与恢复

- 官方 All-in-One 镜像内置资产处理 Worker 和扫描定义。标准部署只需更换息壤镜像版本，即可使用配套的安全扫描、受管恢复和导出能力。快捷恢复继续使用节点已有的 SSH 连接，支持的 Uptime Kuma 可在文件校验并交付后自动启动。
- 大文件的扫描、解包和支持的文档转换使用匿名内存，减少对容器共享内存挂载容量的依赖。工作内存遵循宿主机的交换空间设置。处理资源不足或安全检查未完成时，恢复保留等待或失败状态。
- 已成功启用备份资产的安装，如果当前完整清单为空，且历史完整清单也始终为空，升级后自动保留启用状态。需要评估的现有库存仍由管理员核对。

### 升级与回退

- 换版前完成在途操作并停止旧版 Core，保全数据库、配置、匹配密钥、备份仓库和实际使用的派生与导出存储。既有存储挂载继续使用。显式配置独立 Worker 的部署按现有配套流程换版。
- 内置处理需要 Docker 宿主的 Linux 提供 Landlock ABI 3 及 seccomp。目标节点的 SSH/SFTP 权限、Compose 启动条件和 Docker Engine 要求详见[部署指南](docs/deployment.md#运行架构)和[恢复指南](docs/admin/backup-recovery.md#从恢复页开始)。
- 本次沿用已有数据库迁移及降级限制。回退到旧镜像时，受管恢复仍依赖该版本对应的处理能力。目标节点已交付的文件和已启动的服务继续保留。

## [0.77.1](https://github.com/xiangnan0811/xirang/compare/v0.77.0...v0.77.1) (2026-12-09)


### 🐛 Bug Fixes

* **backup:** 修复无登记节点的快捷恢复 ([#788](https://github.com/xiangnan0811/xirang/issues/788)) ([b3dd7a2](https://github.com/xiangnan0811/xirang/commit/b3dd7a25ee4f6ccd4e73711fdbc058a9cf915bcb))

### 备份与恢复

- 管理员在恢复弹窗选择没有已登记恢复位置的节点后，可以直接填写本次要创建的完整目录。息壤使用节点已有的 SSH 连接进行预检，一次验证后开始恢复。已登记的位置仍可继续使用。已有目录不会被覆盖。
- 组合备份缺少安全检查结果时，恢复弹窗自动为所选文件发起检查并显示等待状态。检查完成后继续预检。后台回填处于默认暂停状态时，用户主动发起的快捷恢复仍可进行所需检查。

### 升级与回退

- 升级前排空在途恢复并停止旧版 Core，保全数据库、配置、匹配密钥及备份仓库。SQLite 和 PostgreSQL 自动应用迁移 105。创建过直接路径恢复计划的数据库会拒绝降级到迁移 104。回退时保全新版数据，并使用匹配的升级前备份恢复旧版环境。已交付的文件和已启动的服务保留在目标节点。
- 已部署资产 Worker 时，按现有方式同步更新 Worker。新版在成功拉取到空队列后最多等待 30 秒再拉取，使长退避配置仍可参与按需扫描。

## [0.77.0](https://github.com/xiangnan0811/xirang/compare/v0.76.2...v0.77.0) (2026-12-08)


### ✨ Features

* **backup:** 简化恢复并支持跨节点启动 ([#785](https://github.com/xiangnan0811/xirang/issues/785)) ([099f853](https://github.com/xiangnan0811/xirang/commit/099f85343374a2af69abaddb76b3c6f6020100e9))


### 🐛 Bug Fixes

* **backup:** 按 Escape 只关闭恢复验证弹窗 ([#787](https://github.com/xiangnan0811/xirang/issues/787)) ([ad9d4c6](https://github.com/xiangnan0811/xirang/commit/ad9d4c613515ad72bbc12bc62d61c45c0e7d520d))

### 备份与恢复

- 重整备份概览、文件和恢复页，提供带文字的「恢复此版本」和「恢复所选」。受管 Rsync 恢复可按节点名称选择已登记的恢复位置，填写本次新建的目录。提交时系统自动规划和预检，验证一次后传输、校验并交付文件。刷新页面可继续查看已提交的作业，目标已有目录不会被覆盖。
- 识别到受支持的 Compose 应用时，可在恢复后启动。目标端工具通过节点已有的 SSH 登录身份按需运行。选用自动启动时，目标节点还需要可访问的 Docker Engine；支持的 Uptime Kuma 会检查本机发布的 HTTP 端口。恢复页分别显示文件交付和服务启动结果，启动失败时仍保留已交付的文件。

### 升级与回退

- 升级前排空并停止旧版 Core 写入者，保全数据库、配置、匹配密钥及备份仓库。新版 Core、内置前端和 Linux 目标端工具随同一镜像交付。SQLite 和 PostgreSQL 将应用迁移 104。升级前已有恢复作业保留，仍可通过原入口查看。
- 已创建快捷恢复作业的数据库会拒绝迁移 104 的降级。回退时须保全新版数据，使用匹配的升级前备份恢复旧版环境。目标节点上已经交付的文件和已经启动的服务由运维者管理，不随数据库回退而撤销。

## [0.76.2](https://github.com/xiangnan0811/xirang/compare/v0.76.1...v0.76.2) (2026-12-07)


### 🐛 Bug Fixes

* **backend:** 默认轮转 Core 文件日志 ([#783](https://github.com/xiangnan0811/xirang/issues/783)) ([0770712](https://github.com/xiangnan0811/xirang/commit/07707126928d55d813380a7776acb714e7be0f92))

### Core 文件日志

- 默认 All-in-One 部署自动轮转 `./logs/xirang.log`。下一条完整记录会让当前文件超过 10 MiB 时先归档，保留当前文件和最近两份受管归档。已有超限文件原样归档后随轮转淘汰，期间总占用可能超过 30 MiB。文件故障时仍可通过容器输出查看保留窗口内的日志。

### 升级与回退

- 更换 Core 镜像后生效。升级前，已用宿主机工具轮转默认 Core 文件的部署可设置 `LOG_FILE_ROTATION=off` 沿用原规则，或从外部规则移除 Core 文件。内置轮转需要独占、可读写的文件及支持硬链接的日志挂载。自定义路径继续追加，Nginx 与 Docker 日志各自沿用现有轮转策略。
- 本次无数据库迁移。回退到旧镜像会恢复默认 Core 文件的持续追加；已有受管归档仍保留，继续使用时需恢复原有宿主机管理方式。

## [0.76.1](https://github.com/xiangnan0811/xirang/compare/v0.76.0...v0.76.1) (2026-12-06)


### 🐛 Bug Fixes

* **web:** 显示备份版本不可浏览的原因 ([#780](https://github.com/xiangnan0811/xirang/issues/780)) ([5b8ea0c](https://github.com/xiangnan0811/xirang/commit/5b8ea0c50ae79295a26e2f7003c8c2b3c1da5c1f))

### 备份文件浏览

- 备份资产「文件」页会说明版本不可浏览的原因，例如备份存储离线、未连接、无法读取或仍在建立索引。可以通过键盘展开逐版本说明。符合比较资格的离线恢复点仍可比较已索引的文件信息。

### 升级与回退

- 随 Core 内置的前端资源发布，浏览器加载新版资源后生效。此项只改变提示，无新增 API、运行时配置或数据库迁移，也不影响在途服务端操作。回退并加载旧版资源会恢复通用提示。

## [0.76.0](https://github.com/xiangnan0811/xirang/compare/v0.75.3...v0.76.0) (2026-12-06)


### ✨ Features

* **ci:** 支持导入本地 Actions 日志取证 ([#777](https://github.com/xiangnan0811/xirang/issues/777)) ([ae6829a](https://github.com/xiangnan0811/xirang/commit/ae6829a8e58ec49891b2cd7c23a16ede3607166b))

### CI 取证与测试

- 对 push 或 PR 的源码取证，可选导入本地已下载的 GitHub Actions attempt 日志 ZIP；采集后绑定来源和摘要并保留，不可替换已有 capture receipt。PR 取证逐个比对已认证作业的 checkout 日志前缀，认证范围不覆盖整个 ZIP；离线复验重放绑定、完整性和前缀检查。实时准入与合并保护仍按现有规则执行。
- 在分类时提前核对 PR checkout 身份，区分取证传输、上传状态和完整性故障，支持短时等待指定源码运行后继续取证。
- 修复告警收据测试的回调竞态，让 Playwright 的真实后端夹具在退出时关闭本次 SSH 监听器。
- 备份测试在后续备份前显式等待前一个 worker 退出，仅调整测试同步，不改变产品行为。

### SQLite 恢复文档

- 明确从 `backups/db` 的定时备份或 `backups` 的手动备份中选定具体文件，并在停机前检查备份、校验文件和恢复所需条件。仅复制两个 Compose 部署文件的安装须准备与镜像版本匹配的恢复脚本。 [部署指南](https://github.com/xiangnan0811/xirang/blob/0687a35e8d66dcbb5961ce240e9b63be4cdca062/docs/deployment.md#手动备份与恢复)

### 升级与回退

- 本版无新增数据库迁移或生产配置，既有备份保全和迁移降级限制继续适用。
- 回退维护用取证 CLI 会恢复旧版取证行为，不再支持本地导入 attempt 日志；已验证的证据继续保留，历史证据不替代当前发布准入。


## [0.75.3](https://github.com/xiangnan0811/xirang/compare/v0.75.2...v0.75.3) (2026-12-03)


### 🐛 Bug Fixes

* **deps-dev:** 更新开发依赖和 TypeScript ESLint 补丁 ([#768](https://github.com/xiangnan0811/xirang/issues/768)) ([f848079](https://github.com/xiangnan0811/xirang/commit/f8480792e8662e1eebc175ce82fb0d1ccf5315e5))
* **deps:** 更新 BusyBox 安全构建输入 ([#773](https://github.com/xiangnan0811/xirang/issues/773)) ([2ffb8c4](https://github.com/xiangnan0811/xirang/commit/2ffb8c4dbb5baf7065cf2308979dfed0b106266c))
* **deps:** 更新 Go 依赖并修复 SFTP 断线判定 ([#760](https://github.com/xiangnan0811/xirang/issues/760)) ([564b366](https://github.com/xiangnan0811/xirang/commit/564b3668cddcf2c4ad03da1f8d3806bbbc7b4735))
* **deps:** 更新前端生产依赖并保持入口预算 ([#758](https://github.com/xiangnan0811/xirang/issues/758)) ([406b3b9](https://github.com/xiangnan0811/xirang/commit/406b3b95d48129d1769a68ff058c6e8608b35012))

### Go 依赖与 SFTP 断线判定

- 更新 AWS SDK 及其传递模块、pgx、SFTP、Prometheus common、QUIC 和部分 `golang.org/x` 依赖。Go 1.27.4、SQLite 驱动和 `golang.org/x/sys` 保持原版本。为保持 SSH 主机信任兼容，继续使用 `golang.org/x/crypto v0.58.0`、`golang.org/x/net v0.62.0` 和 `golang.org/x/tools v0.52.0`；`x/text` 更新未改变 Unicode 规范化输出，Search normalizer 版本保持不变。
- 受控恢复在删除目标文件前读取内容时，SFTP 报告连接丢失的读取现在判为目标不可用并可重试。真实短文件仍判为目标变化。修复随重新构建并替换的 Core 生效，旧进程已开始的操作继续按旧版本处理。

### 前端生产与开发依赖

- 更新前端生产依赖，包括 `@tanstack/react-virtual` 3.14.28、react-router-dom 7.18.7、Recharts 3.11.2 和 tailwind-merge 3.7.1。批量命令、配置导入导出和告警静默 API 按需加载；首次写操作等待资源期间，若对话框关闭或会话变化，不发送请求。入口 JS 和 CSS 预算保持不变。
- 更新开发依赖，包括 Playwright 1.65.1、PostCSS 8.5.34 和 TypeScript ESLint 8.74.0，并将 `typescript-estree` 本地补丁迁移至 8.74.0。Inquirer 传递链的新补丁恢复 Node 20 兼容。开发环境按新锁文件重新安装并重启相关工具进程后生效。回退时从匹配的旧源码版本重新安装，使用该版本的依赖声明、锁文件、本地补丁归档和校验器，再重启相关工具。回退会恢复旧工具链及其风险。

### 镜像安全更新

- 更新 Core 和 Worker 运行阶段的 `busybox`、`busybox-binsh` 和 `ssl_client` 至 `1.37.0-r31`，Alpine 3.24 构建阶段更新至 `1.37.0-r32`，修复 [CVE-2026-140044](https://security.alpinelinux.org/vuln/CVE-2026-140044)。
- 修复随新构建的镜像生效。换版前保全数据库、配置、匹配密钥和备份并排空在途任务。已启用 Worker 的部署须同源重建 Core 与 Worker，并配套更新目标架构运行时闭包、授权签名 bundle 和 proof。无需数据库迁移。回退旧版本时须使用匹配的镜像及制品，并会恢复旧包风险。

### 升级与回退

- 按上述常规保全和排空流程，重新构建并替换相应 Core／Worker 二进制或镜像；前端静态资源随 Core 镜像交付，浏览器取得新版资源后生效。旧进程已开始的操作不会因换版改写。本版无新增 API、运行时配置或数据库迁移，既有迁移降级限制继续适用。
- 回退时配套恢复旧版二进制、镜像及制品，浏览器加载匹配的旧资源；旧 Core 会恢复原 SFTP 断线判定和旧 Go 依赖，旧前端恢复旧依赖及资源行为。回退不撤销已完成的操作。

### 持续集成

- 所有 GitHub Actions 工作流统一升级至 `actions/checkout` v6.1.0。
- 修复 PR 源码 CI 证明的 base 身份，使用实际测试的 merge 父提交并核对当前候选，避免过期 PR API base 导致证明失败。
- 签名构建输入采集、最终产品镜像 CI 和正式镜像发布分别验证；输入采集或 CI 证据不代表正式镜像已发布或生产已部署。

## [0.75.2](https://github.com/xiangnan0811/xirang/compare/v0.75.1...v0.75.2) (2026-12-02)


### 🐛 Bug Fixes

* **backup:** 修复多来源备份文件预览超时 ([#770](https://github.com/xiangnan0811/xirang/issues/770)) ([72af97b](https://github.com/xiangnan0811/xirang/commit/72af97b1cef8177f74fe4623c7fc7ba4730313ae))

### 多来源备份文件预览

- 修复恢复点已完成索引、预览小文件仍可能超时的问题。每次读取在同一棵固定树上只做打开与收尾两次全树校验，继续核对文件内容、Catalog 和仓库绑定。

### 升级与回退

- 升级前保全数据库、配置、匹配密钥和备份副本，等待旧 Core 的在途内容请求结束，再替换 Core 镜像。修复从新请求开始生效。已有恢复点可直接预览，无需重跑备份、重建索引或进行数据库迁移。
- 回退至 v0.75.1 会恢复原来的重复扫描和预览超时风险。既有迁移降级限制继续适用。

## [0.75.1](https://github.com/xiangnan0811/xirang/compare/v0.75.0...v0.75.1) (2026-12-02)


### 🐛 Bug Fixes

* **backend:** 修复多来源预检的绑定 SSH 密钥加载 ([#769](https://github.com/xiangnan0811/xirang/issues/769)) ([a308caa](https://github.com/xiangnan0811/xirang/commit/a308caa495121acd73dc9293ce1812f809bdefd1))
* **deps:** 更新 minimatch 和 OpenSSL 安全依赖 ([#766](https://github.com/xiangnan0811/xirang/issues/766)) ([bd835ea](https://github.com/xiangnan0811/xirang/commit/bd835ea450a63dddf93504ad36265151624440f6))

### 多来源备份预检

- 使用已有 SSH 密钥的节点现在可以用其绑定密钥执行多来源任务的「检查来源」。此前预检遗漏了绑定密钥，导致远端文件和数据库来源可能显示「不可访问或不可读」。检查仍遵守密钥使用范围及 SSH 主机指纹校验。

### 升级与回退

- 换版前等待在途预检结束，保全数据库、配置和匹配密钥。替换为新版 Core 后，保留现有节点及来源配置并重新发起检查。升级自 v0.75.0 无需数据库迁移。回退至 v0.75.0 会恢复原预检故障。

### 开发工具链安全更新

- lint 工具链的 `minimatch` 由 11.0.1 升至 11.0.10，修复 [GHSA-cf2h-pxjq-68xw](https://github.com/advisories/GHSA-cf2h-pxjq-68xw) 和 [GHSA-c859-jr93-m5j4](https://github.com/advisories/GHSA-c859-jr93-m5j4)。按新锁文件重新安装并重启相关工具进程后生效。此次无需数据库迁移，使用旧锁重新安装会恢复旧工具链风险。

### 镜像安全更新

- `libcrypto3` 与 `libssl3` 更新至 `3.5.10-r0`，修复 [CVE-2026-107494](https://security.alpinelinux.org/vuln/CVE-2026-107494) 和 [CVE-2026-124709](https://security.alpinelinux.org/vuln/CVE-2026-124709)。amd64 和 arm64 的 Alpine 3.23 Core／Worker 运行阶段与 Alpine 3.24 CGO／supercronic 构建阶段均使用该版本。
- 升级前保全数据库、配置、匹配密钥和备份，等待旧进程中的任务结束，再替换 Core 镜像。Worker 为可选功能，默认关闭且尚未正式可用。已启用 Worker 的部署须从同一发行版本源码在本地重建 Worker，配套更新目标架构的最终运行时闭包、授权签名 bundle 和 proof。此次无需数据库迁移。回退须恢复版本匹配的镜像及制品，旧镜像会恢复这些已知漏洞。

## [0.75.0](https://github.com/xiangnan0811/xirang/compare/v0.74.8...v0.75.0) (2026-12-01)


### ✨ Features

* **backup:** support composed backup sources ([#763](https://github.com/xiangnan0811/xirang/issues/763)) ([2eada5c](https://github.com/xiangnan0811/xirang/commit/2eada5ce7becaf9740a66bf6a1b43373afee2692))

### 多来源备份

- 一条任务可组合多个文件或目录、SQLite 在线快照和 PostgreSQL 逻辑导出。Xirang 按配置采集并核对所有来源，再发布可浏览的受管完整副本。用户可单次触发，也可定时运行。每项来源单独记录采集时点，跨来源统一事务时点需要应用协调。
- 已发布恢复点保存当次的来源和目录映射。可从运行详情打开恢复点，按来源浏览文件并查看采集时间与清单校验结果。修改配置或归档任务后，仍可选择有权访问的历史恢复点。
- 多来源恢复要求使用已登记并通过认证和隔离检查的目标。有文件或 SQLite 来源的恢复点须保留采集时的命名空间证明，且目标文件系统独立于采集来源、路径无重叠。缺少证明的点仍可浏览。通过 SSH 为文件或 SQLite 来源采集此证明时，须启用严格主机密钥校验。受 Rsync 路径白名单约束的文件还需要支持该证明的 helper。普通文件需要当前安全扫描结果。选择目录可恢复整棵子树，包括满足条件的相对符号链接和空目录。详见[备份与恢复指南](https://github.com/xiangnan0811/xirang/blob/v0.75.0/docs/admin/backup-recovery.md#从一条任务备份多个来源)。

### 升级与回退

- SQLite 与 PostgreSQL 均应用 `000103_composed_sources`。升级前停止并排空所有旧版写入者，保全数据库、配置、匹配密钥和备份库，再配套更新 Core 和内置前端。浏览器加载新版资源后，新的任务与浏览入口生效。
- 新建或导入的多来源任务保持暂停，完成预检和独占仓库设置后再启用。导入其他安装的配置时须重新绑定本机 PostgreSQL 凭据。远端数据库采集依赖 Python 3 与 SQLite 模块，PostgreSQL 另需客户端工具或装有工具的可访问容器。配置 `RSYNC_ALLOWED_SOURCE_PREFIXES` 的安装会拒绝数据库来源。
- 回退前停止并排空所有新版写入者。保存过多来源配置或发布过多来源恢复点后，迁移会阻止降级，后续归档或删除任务也不会解除。此时须保全新版数据库、匹配密钥和备份产物，再用匹配的升级前备份恢复旧环境。未使用多来源备份时，可按数据库合同执行相应引擎的配对降级迁移，仍须满足其他迁移的降级条件。

### 开发工具链安全更新

- ESLint 的传递依赖 `cross-spawn` 更新至 7.1.0，修复 Windows 批处理参数转义漏洞 CVE-2026-137199。重新安装开发依赖后生效，回退旧锁文件会恢复受影响版本。

### CI 维护

- 沿用 [#756](https://github.com/xiangnan0811/xirang/pull/756) 在 v0.74.8 前引入的发布门禁。镜像发布准备阶段等待同 SHA 完整 CI 的默认及最大时长为 90 分钟，任务超时为 95 分钟。正式标签推送前仍立即复核最新 CI。

## [0.74.8](https://github.com/xiangnan0811/xirang/compare/v0.74.7...v0.74.8) (2026-12-01)


### 🐛 Bug Fixes

* **backup:** 修复独立 Rsync 任务和备份文件预览 ([#761](https://github.com/xiangnan0811/xirang/issues/761)) ([4bf911b](https://github.com/xiangnan0811/xirang/commit/4bf911b88737b27c5ffa24c6329c1000f0a1b471))

### Rsync 任务与备份文件

- 在同一节点创建多条不绑定策略的 Rsync 任务时，系统为每条新任务分配独立目标。已保存的任务目标和备份副本保留。配置导入会在写入前检查新目标与其他本地 Rsync 目标的重叠，兼容的覆盖导入保留原有目标。
- 首次查看目录备份时，存储一旦连通，页面会提示文件列表正在等待生成，可以关掉弹窗稍后回来。目录就绪后自动打开，实际的扫描失败仍会报告。
- 单文件备份显示专门说明。任务入口的仓库接入 API 返回可识别的单文件结果，目录浏览器无需反复扫描；已有单文件副本仍可通过原恢复流程使用。

### 升级与回退

- 保全数据库、配置、匹配密钥和备份副本，排空旧 Core 在途任务创建、配置导入及备份仓库操作，再配套更新 Core 和内置前端。浏览器加载新版资源后，新的目录提示和单文件说明生效。此次无需新增数据库迁移或运行时配置。
- 回退前排空在途操作并配套恢复旧版 Core 和前端。回退本身保留已保存的目标和备份副本。旧版为同一节点的新独立任务分配相同的默认目标，第二条任务可能因目标重叠而被拒绝。在旧版执行覆盖导入时，显式填写已保存的 `rsync_target`，避免空值被旧版默认目标替换。文件预览会恢复旧版提示，既有迁移降级限制继续适用。

## [0.74.7](https://github.com/xiangnan0811/xirang/compare/v0.74.6...v0.74.7) (2026-11-30)


### 🐛 Bug Fixes

* **tasks:** 完善任务页与执行结果处理 ([#754](https://github.com/xiangnan0811/xirang/issues/754)) ([c56e563](https://github.com/xiangnan0811/xirang/commit/c56e5634b4a35badf3d6c010f8c9b69559815462))

### 任务列表与执行

- 「任务」页更新列表、卡片、状态筛选和批量操作。任务状态区分别显示活动运行、进度和最近完成记录，执行历史支持分页。启动备份、重试、暂停、停止和归档各自显示实际结果；批量触发保留失败或未确认的选择，批量命令等所有已选任务及其节点可用后才开放。
- 保存任务配置后若调度暂不可用，页面会确认配置已保存、清除本次提交的 Restic 密码，并重新读取配置。任务、策略和报告的 Cron 可视化编辑器保留无效设置并阻止提交。归档任务从清单移除，获授权的调用者仍可通过 `GET /api/v1/tasks/:id/runs` 查阅执行历史。
- 修复备份和恢复的取消、租约与终态处理。恢复执行器退出前继续持有租约，已接受的取消在终态提交前参与仲裁。指标读取失败时吞吐量记录为零，已完成的备份仍保留实际结果。
- 管理员可以从符合条件的任务接入文件预览。Rsync 版本化预检完整初始化并同步受管根后才提供票据，失败后保留已发布的受管根供重新验证。Rclone 版本化摘要使用同一个只读快照连接。任务页移除历史统计面板，历史统计 API 保留。

### 升级与回退

- 调用恢复 API 时省略请求体、使用 `{}`，或传入只有字符串 `target_path` 的 JSON 对象。`null`、未知字段及其他非法请求体返回 400。以 `cancel_running=true` 暂停任务若返回 409 或 503，调度已暂停，取消结果仍需确认。自动化调用者应查询任务和活动运行后再处置。
- 本次无需新增数据库迁移或配置。升级前保全数据库、配置、匹配的加密密钥和备份副本，暂停新任务准入并排空旧 Core 的任务、恢复和仓库操作。替换同版本 Core 和内置前端后，待浏览器加载新版资源再继续操作。需要版本化预检时，在新版 Core 上重新获取票据。
- 回退前同样排空在途操作并保全当前数据，配套恢复旧版 Core 和前端。旧版会恢复此前的任务界面、取消和预检行为，以及更宽松的恢复请求解析。换版不会撤销已提交的任务、已发布的恢复点或已建立的仓库关联，既有迁移降级限制继续适用。

## [0.74.6](https://github.com/xiangnan0811/xirang/compare/v0.74.5...v0.74.6) (2026-11-29)


### 🐛 Bug Fixes

* **tasks:** 普通备份手动触发沿用登录态 ([#752](https://github.com/xiangnan0811/xirang/issues/752)) ([bd8d727](https://github.com/xiangnan0811/xirang/commit/bd8d727a67c6cf0db421300c3c7539b4bd361c2d))

### 任务备份

- 「任务」页可直接触发一条已配置的独立 Rsync、Restic 或 Rclone 备份。主会话、任务触发权限及节点归属仍在服务端校验。命令任务、带策略脚本或后继任务的备份，以及批量触发、重试、紧急备份和恢复继续使用各自的验证流程。
- 自动重试沿用触发时核对的备份配置。等待执行或重试期间，如果关键配置发生变化或任务新增前置依赖，本次执行停止。之后添加的后继任务不会由这次运行触发。

### 升级与回退

- 升级前保全数据库、配置、匹配的加密密钥和备份副本，停止并排空使用同一数据库的旧 Core、调度器和执行进程。SQLite 与 PostgreSQL 均包含 `000102_manual_backup_only` 迁移。切换到新版 Core 和内置前端后，新请求按新的规则处理。
- 回退前停止新版写入者并保全当前数据。仍有可执行的此类备份或待处理重试时，迁移拒绝降级并保留当前 schema。相关执行和重试全部结束后，可使用配对迁移和匹配的旧版 Core／前端回退。旧版会恢复手动触发的二次验证要求，已完成的备份仍然保留。

## [0.74.5](https://github.com/xiangnan0811/xirang/compare/v0.74.4...v0.74.5) (2026-11-28)


### 🐛 Bug Fixes

* **nodes:** 修复节点配置、连接探测与恢复并发 ([#749](https://github.com/xiangnan0811/xirang/issues/749)) ([2cffd57](https://github.com/xiangnan0811/xirang/commit/2cffd57deac452238b925f75aa628187dcf9fe19))

### 已交付修复

- 统一受控恢复的节点、目标根与幂等回执锁序，避免预检、目标枚举、对账或失败补偿与目标根变更并发时发生死锁。修复 PostgreSQL 对账快照因只读事务拒绝行锁而无法读取的问题。
- 显式清除和保留按仓库串行化相关事务，避免按不同顺序锁定同一批恢复点时死锁。按 ID 预览读取持锁后的当前版本，提交清除仍须精确匹配预览版本。
- 恢复权威观测收尾先锁并重验计划，避免同一计划的在线观测与预检保存因锁序相反而死锁。
- PostgreSQL 上独立解析和重验 Rsync 恢复源时使用一致的只读快照，避免与发布或保留操作因争用来源行锁而死锁。
- PostgreSQL 上，共享来源仓库的恢复计划创建、权威观测、预检提交、授权及执行重验按仓库串行化，避免不同计划因交错锁定共享来源和目标而死锁。锁等待结束后重新核对授权和租约期限。
- 恢复授权指标将服务不可用计为失败，保留真正的授权拒绝分类。
- PostgreSQL 上，受管 Rsync 回退准备和发布预约与恢复权威重验按来源仓库串行化，避免并发操作以相反顺序锁定同一任务和仓库。
- 恢复源重验复用当前事务连接读取密钥和发布设置，避免仓库锁等待占满连接池后阻塞持锁事务。
- PostgreSQL 上，Rsync 的保留过期与显式清除在准备物理删除和核验回执时复用恢复仓库锁，避免与恢复观测或回退准备因相反行锁顺序死锁。
- 修复设置更新、重置或配置导入提交后，本进程仍可能从缓存读取旧值的问题。
- 备份资产设置更新或重置的运行时补偿会核对数据库中的写入结果，避免覆盖随后保存的设置。
- 修复归档节点的属性页无法载入，以及节点到期后仍显示剩余 0 天的问题。
- 修复节点按最近备份排序在夏令时回拨时的顺序错误，并让过长的节点标签在列表、分组和属性页内换行。
- 修复策略编辑器显示错误备份路径的问题。编辑器说明目标何时确定，可从任务配置查看已保存路径。
- 修复新建 Rsync 和 Restic 任务时显示的错误目标预览。编辑任务时显示已保存的目标，缺失时明确提示。
- 修复节点文件浏览器打开未授权的猜测目录。首次打开时由服务端从节点基础路径及任务源目录中选择可浏览的起点。
- 修复普通节点更新误报备份目录标识变更的问题。节点编辑器说明留空时的行为，并指引在任务配置中查看实际备份目标。
- 修复节点保存时静默忽略无效维护时间或到期时间的问题。维护窗口变更按当前已保存端点和微秒精度校验，普通编辑可保留历史时窗。
- 节点创建和更新拒绝不受支持的状态值。未指定状态的更新保留原状态，兼容历史节点。
- 统一节点保存和配置导入的基础路径校验，保留已存历史路径的浏览语义。
- 阻止跨会话的旧节点草稿覆盖新配置。遇到版本冲突时保留当前草稿，并可重新加载已保存的配置。节点页会标明基于旧连接配置的上次测试结果。
- 系统设置与告警升级的 API 模块按需加载，减少控制台启动脚本体积。生产样式排除仅在测试中引用的工具类。
- 缺失的静态分块返回 404。浏览器的 Service Worker 跳过脚本缓存中的 HTML 响应，资源恢复后可通过重新加载页面取回脚本。
- Core 和 Worker 镜像更新到 `libxml2 2.13.9-r2`，修复扫描中发现的七个高危漏洞。同时更新 Alpine 仓库已下架的 OpenSSL、Expat 和 Worker Zstd 固定版本。

### 节点、连接测试与配置导入

- 节点列表和卡片统一可用操作，支持键盘操作、筛选和可滚动的编辑表单。CSV 导入先校验并确认，随后按实际创建结果报告。归档、备份排序、到期标记、长标签和文件浏览起点使用当前记录及授权范围。
- 编辑节点时，服务端按配置修订号拒绝覆盖更新版本。冲突后保留草稿，可重新加载已保存的配置。保存后可针对本次保存的配置发起连接测试。节点页显示结果是否仍匹配当前连接配置，旧结果保留为历史；过时探测不能更新节点状态或 SSH 信任。
- 配置导入按实际写入内容补偿，保留并发写入和新引用。设置缓存提交后刷新。未变更且已验证的凭据保留现有密文。恢复、显式清除、保留及 Rsync 发布和回退使用一致的仓库与目标根锁序。恢复授权指标区分依赖不可用与授权拒绝。

### 镜像依赖安全更新

- Core 和 Worker 的 libxml2 从 `2.13.9-r1` 更新到 `2.13.9-r2`，修复此次扫描报告的 CVE-2026-11979、CVE-2026-86138、CVE-2026-86139、CVE-2026-86140、CVE-2026-86142、CVE-2026-86143 和 CVE-2026-86144。同时更新已下架的 OpenSSL、Expat 和 Worker Zstd 精确版本锁。依赖变化随重建镜像生效。
- 启用 Worker 的部署须先排空旧 Worker，再使用同源 Core／Worker、两架构运行时闭包和授权签名 bundle／proof。此依赖批次无新增配置或迁移。换回旧制品时须整套匹配并考虑旧 libxml2 的已知漏洞。

### 升级与回退

- 升级前保全数据库、配置、匹配的加密密钥及备份副本。停止并排空旧 Core 写入者，包括节点编辑和探测、设置和导入补偿，以及相关恢复、保留、清除、Rsync 发布和回退操作。相关 Worker 操作也须先排空。配套更换 Core 和内置前端。新版 Core 处理后续请求时启用新校验和锁序，浏览器加载新版资源并重新打开编辑器后启用草稿版本保护。
- SQLite 和 PostgreSQL 均增加 `000100_node_probe_generation` 与 `000101_node_config_revision`。升级保留已有节点、连接测试时间与延迟。历史结果要经新的连接测试才能确认是否匹配当前配置。部署期间须保持同一数据库上的 Core 写入者版本一致。
- 回退前先停止并排空新版写入者及探测，备份当前数据库，按目标版本应用配对 down 迁移并加载匹配的旧前端。回退 `000101` 会移除配置修订号和结果状态证据，保留节点及 `000100` 的探测排序元数据。回退到 `v0.74.4` 还须降级 `000100`，移除本版探测排序元数据。旧版会恢复本版修复所涉及的行为，历史迁移的降级保护继续适用。再次升级后应重新打开节点编辑器。

## [0.74.4](https://github.com/xiangnan0811/xirang/compare/v0.74.3...v0.74.4) (2026-11-25)


### 🐛 Bug Fixes

* **overview:** 修复概览截断提示与任务时间显示 ([#747](https://github.com/xiangnan0811/xirang/issues/747)) ([8f90463](https://github.com/xiangnan0811/xirang/commit/8f90463a4a4f80352987119f0fa764d9fdc4e59e))

### 概览与任务时间

- 概览页流量与活动趋势在同一时间窗口更新时使用等尺寸图标提示，避免轮询提示挤动下方内容。
- 概览页在任务表和健康事件上下排列时始终保留「下次运行」列，避免事件状态变化引起任务表重排。
- 概览页健康事件按策略分别选取最近三次运行。事件来源超出读取上限时提示结果不完整，并保留已读事件与摘要。
- 概览页流量趋势将缺测显示为空，保留实测零值。采样、启动和失败记录分别标记截断范围，保留未受影响的指标及摘要。
- 任务表格和卡片显示当前节点最近完成时间与耗时。保存编辑后沿用或重新读取当前节点的完成信息，忽略过期会话或旧任务版本的迟到响应。

### 升级与回退

- 按常规流程保全数据库、配置、匹配密钥和备份，排空旧 Core 的在途操作后配套替换 Core 与前端资源。浏览器加载新版资源后生效。
- 本次新增可选的健康事件及流量截断字段，保留流量桶 `incomplete`；无新增运行时配置或数据库迁移。回退配套旧版会恢复此前的排序、截断和任务时间显示行为。

## [0.74.3](https://github.com/xiangnan0811/xirang/compare/v0.74.2...v0.74.3) (2026-11-24)


### 🐛 Bug Fixes

* **overview:** 修正备份概览与任务统计 ([#745](https://github.com/xiangnan0811/xirang/issues/745)) ([c5f1638](https://github.com/xiangnan0811/xirang/commit/c5f16389633fae83c7b89595fb3eb66c53b402dc))

### 备份概览与策略

- 概览页展示四项备份保护态势、默认近 24 小时的流量与活动趋势、最多 8 条最近同步任务，以及有健康事件或加载错误时的事件面板。最近已验证备份和过期阈值来自备份健康接口；没有运行记录的七天成功率显示未知，接口未就绪或失败时不把未知值伪装为零或成功。页面支持手动和定时刷新。
- `GET /api/v1/overview` 继续只返回当前身份可见的 `activePolicies`，现仅计启用的非模板策略；备份健康接口的策略统计和降级策略同样排除模板，并返回可见范围内最近已验证备份时间与有效过期阈值。operator 的数据继续受当前节点归属约束；降级策略还须关联其当前拥有的节点，运行按节点快照过滤。七天趋势按服务端本地日历日统计。
- 任务列表与详情新增可选 `last_finished_at`、`last_duration_ms`：仅从任务当前节点匹配的普通终态运行中选择最近完成的一条，排除恢复和演练；没有符合条件的记录时省略。任务列表支持按最近活动、完成时间或运行时间排序，空时间排在末尾；原默认排序保持。概览使用真实完成时间和耗时，不以更新时间冒充完成时间。
- 流量接口支持 `1h`、`24h`、`7d` 窗口，按采样切片汇总，显示任务开始和失败活动；进行中的末尾桶标记 `partial`。采样或运行查询超过上限时返回 `truncated`，可能缺数据的桶标记 `incomplete`；页面保留时间位置并留空这些桶，避免把缺失数据当作零。接口默认窗口仍为 `1h`。
- 存储用量覆盖 Core 本地 Rsync 目标，包括禁用策略下保留的目标，同卷容量去重；远端目标不作为 Core 本地目录统计。扫描超时、读取错误或目标根为符号链接时标记不完整，页面将已扫描用量显示为下界。已建立且匹配当前任务、节点和配置证据的目标目录消失也标记不完整，缺少此类证据的目录不存在按空目录处理。
- 内置模板初始化为禁用，创建模板未指定 `enabled` 时默认禁用，显式值和既有模板状态保留。新建任务或更换策略时不能绑定模板；有任务引用的普通策略不能转为模板，归档任务也计入，配置导入预览与提交遵循相同规则。旧任务已关联模板可继续保留、编辑其他字段，模板也可转为普通策略；既有调度仍遵循启用与暂停规则。后台存储监控、完整性检查和保留清理仅处理启用的普通策略，历史存储告警缺少可靠策略来源时不会猜测自动解除。

### Go 依赖安全更新

- `github.com/gorilla/websocket` 从 `v1.5.3` 更新至 `v1.5.4-0.20240701034025-d67f41855da4`，修复 `GO-2026-6278`。重新构建并替换 Core 后使用新模块。升级或回退前，请完成活跃 SSH 终端中的操作。换版后日志连接会自动重试，SSH 终端须手动重连并重新验证，建立新的会话。回退旧 Core 会恢复原依赖风险。本更新无新增配置或数据库迁移。 [Go 漏洞公告](https://pkg.go.dev/vuln/GO-2026-6278)

### 升级与回退

- 升级前保全一致数据库、配置、匹配加密密钥和备份副本，排空旧 Core 的在途任务、策略修改及配置导入，再切换配套的 Core 与页面资源；新版 Core 接手后的请求和后台检查使用新规则，旧进程已开始的操作不会因换版改写。浏览器在线重载并取得新版资源后显示新版概览。启动时若尚无模板会逐条初始化内置模板，单个同名冲突不阻止其他模板创建；不会自动改写已有模板的启用状态。
- 本版无新增数据库 schema migration 或运行时配置，既有迁移的降级限制继续适用。回退须恢复配套旧 Core 和页面资源；旧版会恢复原概览、策略统计与后台检查行为，也不再执行新的模板绑定限制和不完整数据提示。已创建的模板及升级后提交的任务、策略和导入结果不会因镜像回退自动撤销；配置导入补偿遇到新任务绑定或策略状态冲突时拒绝覆盖并发变化，须先暂停相关任务并检查当前配置，不得强行绕过。

## [0.74.2](https://github.com/xiangnan0811/xirang/compare/v0.74.1...v0.74.2) (2026-11-22)


### 🐛 Bug Fixes

* **backup-assets:** 引导首次浏览备份文件 ([#742](https://github.com/xiangnan0811/xirang/issues/742)) ([08b3987](https://github.com/xiangnan0811/xirang/commit/08b398732e574ce5f4b73837a4ce969d872c987a))

### 修复

- 备份文件页无来源时给出接入指引，概览说明上次清单中尚未关联仓库的任务，任务列表和卡片直接显示「文件预览」。启用备份资产后，管理员可为符合接入条件的传统 Rsync 任务接入并浏览当前副本，包括使用 SSH 源的任务。备份目标须为 Core 可读的本地绝对路径。Rsync 版本化预检仍要求源和目标都在 Core 本地文件系统，并会返回脱敏的具体原因和处理提示。

### 升级与回退

- 升级前保全数据库、匹配密钥、配置和备份副本，等待旧 Core 的在途任务及 Rsync 预检、激活请求完成。前后端随同一版本切换。新前端资源加载后显示指引，新 Core 返回细分预检原因。若换版前已预检但尚未激活，请在新 Core 上重新预检。无新增数据库迁移。回退旧版会恢复原有文件空态和通用预检错误，已建立的任务关联及恢复点继续保留。

## [0.74.1](https://github.com/xiangnan0811/xirang/compare/v0.74.0...v0.74.1) (2026-11-22)


### 🐛 Bug Fixes

* **backend:** 修复 SSH Rsync 捕获权限和传输耗时 ([#740](https://github.com/xiangnan0811/xirang/issues/740)) ([ff651d0](https://github.com/xiangnan0811/xirang/commit/ff651d05fbed4a5320c704e0039d611301feeb5f))

### 修复

- 旧版 Rsync 备份通过 SSH 接收捕获副本时启用压缩。Core 接收副本时为普通文件补齐所有者读权限，为目录补齐所有者读取及遍历权限，防止成功接收后因暂存权限无法校验。源节点权限不变，恢复可能带回备份副本新增的所有者权限位。确实无法生成校验证据时，日志在重新读取源之前显示脱敏原因，最终仍记录校验异常，禁止自动恢复该次结果。

### 升级与回退

- 保全数据库、匹配密钥、配置和备份副本，排空旧 Core 的在途任务后使用新版 Core 执行新的备份。启用 Rsync 路径隔离时，部署与 Core 配套的本地 helper。仍须给捕获副本及已有目标的私有增量基准快照预留空间，限速作用于源端传输，源文件在传输中消失等错误仍会报告。校验证据确认文件内容，活动数据库的事务一致性仍由数据库备份流程保障。此次修改无需数据库迁移。回退旧 Core 会恢复原捕获行为，已写入的备份副本权限不会随镜像回退。

## [0.74.0](https://github.com/xiangnan0811/xirang/compare/v0.73.24...v0.74.0) (2026-11-20)


### ✨ Features

* **backup-assets:** 比较同一备份集的历史恢复点 ([#737](https://github.com/xiangnan0811/xirang/issues/737)) ([f133202](https://github.com/xiangnan0811/xirang/commit/f133202fe6c9e669a9d66be4ff3f4d1be4e68403))

### 备份集历史比较

- 在「备份资产 → 文件」分页选择同一备份集的两个历史恢复点，支持同一任务换仓前后的版本和空恢复点。比较逐页授权并展示新增、删除及变化；仓库离线或断连时仍可比较已索引的 Catalog 元数据，界面分别显示两侧内容可用性。指纹证据不足时显示内容变化未知。

### 升级与回退

- 比较由新增的备份集差异 API 提供。升级前按常规流程保全数据库、配置、匹配密钥及备份副本，换版前完成旧 Core 在途请求。新版页面与 Core 配套切换，浏览器在线重载并取得新版资源后即可使用。无新增运行时配置或数据库迁移，既有迁移降级限制继续适用。回退配套的旧版 Core 和页面将移除比较入口，已有恢复点和 Catalog 可继续使用。

### 发布维护

- 镜像发布与 Docker Hub 描述同步的五处 `actions/checkout` 固定到 `v6.0.3`，与其他工作流一致。保留各 checkout 的源码与策略来源、路径和凭据设置。

## [0.73.24](https://github.com/xiangnan0811/xirang/compare/v0.73.23...v0.73.24) (2026-11-19)


### 🐛 Bug Fixes

* **backend:** 修复任务执行器配置明文写入 ([034e5d7](https://github.com/xiangnan0811/xirang/commit/034e5d7fe32cb61cd783bbc48f34efd36542aa19))

### 任务配置保护

- 创建或更新任务时加密存储非空白的执行器配置，包括仅修改名称等任务元数据的更新。
- 新版 Core 完成既有 Restic 兼容转换后、启动服务和调度前，加密当前数据库中残留的任务配置明文，覆盖已归档任务。加密步骤只更新配置的存储形式，保留该步骤读到的原始字节、更新时间、任务修订和关联。读取、写入或加密失败会阻止启动，解决问题后可重启继续处理残留记录。

### 升级与回退

- 升级前保全数据库、配置、匹配的 `DATA_ENCRYPTION_KEY`、适用的历史解密密钥及独立备份副本。排空旧 Core 在途任务写入并停止所有仍能写入任务的旧 Core，再用同一持久密钥启动新版 Core。开发模式需要改写历史配置时也必须显式提供持久密钥。
- 对当前数据库的改写在新版 Core 启动时发生，此后的任务写入受新逻辑保护。此前的备份、日志、WAL 和物理快照可能仍含明文，须继续按敏感副本保护。
- 本版无新增公开 API、运行时配置或 schema migration，既有迁移降级限制仍适用。回退旧 Core 后，后续任务更新可能再次写入明文，已加密的记录不会因回退自动解密。再次升级时须重新停掉旧写入者，并使用匹配密钥启动新版 Core。

## [0.73.23](https://github.com/xiangnan0811/xirang/compare/v0.73.22...v0.73.23) (2026-11-18)


### 🐛 Bug Fixes

* **web:** 提高日志和移动导航文字对比度 ([6fd0c1c](https://github.com/xiangnan0811/xirang/commit/6fd0c1c881259b1ad041488ad3fc6fe08537f572))

### 修复

- 提高内嵌和全屏日志的时间戳、任务编号、日志级别及错误码的对比度，覆盖明暗主题的常态与行悬停状态。
- 为移动底栏使用不透明背景，提升深色内容滚经底栏时浅色主题导航文字的对比度。
- 提高 SSH 密钥轮换向导步骤分隔符的对比度。

### 升级与回退

- 修复随 Core 前端静态资源交付。部署后，浏览器在线重新加载并取得新版资源时生效。回退至原版本配套镜像与制品后，浏览器在线重新加载并取得对应资源，页面会恢复此前的对比度表现。
- 无新增公开 API、运行时配置或 schema migration。本批前端视觉修复无需专项排空在途任务。
- 对比度补测覆盖选定 Chromium 场景。复杂色层、遮挡或裁剪导致的未决测量保留定位与原因。

## [0.73.22](https://github.com/xiangnan0811/xirang/compare/v0.73.21...v0.73.22) (2026-11-18)


### 🐛 Bug Fixes

* **web:** 修补 picomatch 回溯风险并收窄后端服务测试入口 ([#728](https://github.com/xiangnan0811/xirang/issues/728)) ([32b7d77](https://github.com/xiangnan0811/xirang/commit/32b7d7721513c325cc42d75f15a344648208fdcb))

### 工具链安全修复

- 以官方 Picomatch 4.0.7 为来源，使用可复现的本地 `@xirang/picomatch@4.0.7+xirang.1` 修补重复 wildcard 的正则回溯风险（GHSA-fc5q-39xc-vjpf）；Vite、Vitest、tinyglobby 和两份 fdir 仍通过 `picomatch` 安装槽解析。复用已锁定的官方 `@eslint-community/regexpp@4.12.3` 检查最终发射源码，保留原 lint 依赖补丁及其他依赖版本。
- 本地 fork 采用受限 glob 语义：仅对已证明安全的形态归约，其他风险重复 wildcard 按字面量匹配，包括默认选项下的 `+(*a|b)` 和 `capture:true` 的 `+(*a)`；`maxExtglobRecursion:false` 不能关闭新增防护。无法安全分类或完成安全回退时明确拒绝，不承诺任意原始正则的执行时间。
- 开发／构建／测试环境须按锁文件重新安装并重启相关进程。fork 的来源、精确配方、完整文件哈希及风险行为回归随仓库维护；registry 审计不对该本地身份独立认证。回退旧锁文件或旧工具环境会恢复漏洞风险；无公开产品 API、运行时配置或数据库迁移变化，工具链验证不代表生产已升级或部署。

### CI 与测试维护

- 将 5 个工作流共 20 处 checkout v6.0.3 引用由附注 tag 对象固定为同版实际 commit，保留版本旁注、Node 24 runtime 和工作流行为；CI 合同测试改验完整 SHA 引用格式并保留事件 SHA、metadata 与 required 门禁约束，避免写死旧 action 摘要。其他 checkout 版本的统一另行评估。
- 删除 Restic 执行器一个与生产包级类型断言重复的测试函数，保留生产接口保障及相邻行为测试。上述改动无运行行为、依赖版本、API、配置或 schema migration 变化，不单独发行版本或镜像。
- 可恢复 CI 取证工具的 PostgreSQL required 总数随 required inventory 新增的 Processing 安全转换原子性叶同步为 896，合成 fixture 相应调整；根数、组数、严格重放与资格规则不变。本次修改的 `verify_postgres` 属于 capture／authenticate 的上游身份投影，会使修改前已有 source case 的这两阶段 receipt 失效，续接时重新采集；这是既有的保守身份行为，未在本版调整。

### 内部代码与语言资源维护

- 按当前消费者核验删除六个未用前端 helper 和一个未用恢复计划 sentinel；`utcEpochSeconds` 保留实现并仅收窄为模块私有。
- 完成当前双语资源的全量库存与逐键裁决，每种语言共删除 237 个未用 locale 叶子；保留动态／复数／类型／资源对象及有效测试消费者、历史状态与失败闭合标签，并清理三个无效测试 mock 项。用于退役控件负向断言的 mock 名称仍保留。
- 保持刷新关闭、未知分类拒绝、通知筛选、统计空态及 UTC 解析行为，补充双语流量时间窗和非法幂等键的行为回归。恢复计划仍以 400 拒绝非法 key、合法同意图重放、409 拒绝同键异意图；无公开 API、配置或 schema migration 变化。历史扫描计数不作为删除清单，不新增本地化产品行为。
- 按具名消费者与兼容合同清理无调用的后端包装，将维护告警的有效脱敏断言迁到实际 Dispatcher；简化六个仅返回 nil 错误的内部 helper 及其调用，移除一处未用的私有摘要域声明。保留真实错误、SSH purpose 授权、Doctor 检查及审计结果、Native 预检与删除重建保障、规范摘要字节和持久状态／codec pin；不改公开 API、wire、配置或 schema migration，历史扫描缺失长尾不作为删除清单。
- 将 Export 配额、Processing 隔离与 Content 缓存的有效断言迁到真实创建／生命周期、attempt transition、materialization 和按恢复点清理入口，再删除测试专用或无消费者的服务包装；保留双桶配额、事务回滚、失权、跨 Worker 隔离、源关闭及清理重试保障。旧配额包装的调用方期限输入随入口删除，实际创建仍沿用既有固定期限语义，不将两者宣称为等价。
- 将恢复发布、reconciliation 与 feature transition 的三个同步观察方法移入同包测试，删除恒为 false 的 inventory 观察包装及其无效断言；保留实际运行时构造、发布／排空、补偿失败围栏及有效持久化行为测试。调用方事务、中断 adoption、已完成条目 verification 补证、批量收藏、keyring／Search token 协调及已有生产／跨包消费者保持。无公开 API、wire、配置或 schema migration 变化。
- 将 updater 六组扫描、顺序验包、大包内存及 journal／replay／激活中断恢复断言迁到生产授权轮询入口，删除 `ScanAndRegister` 包装及专属返回集合；保留内部签名扫描、容量上限、持锁和耐久写入顺序，补充未授权不扫描及注册重放与新扫描的区分，不改变离线 updater 或在线能力边界。
- 将恢复 mismatch 的有效断言迁到实际 `ExecuteClaim` 和中断接管路径，删除无生产消费者的旧 mismatch 投影入口；保留已完成条目／checkpoint 不变、限制性失败投影、旧 claim 失权及写租约释放。历史 mismatch 分类继续可读，不将旧特殊补投影与普通执行的持久证据宣称为字节等价。

### 升级与回退说明

- 本版没有新增公开 API、运行时配置或 schema migration，Core 运行逻辑和持久数据语义不变；既有迁移的降级限制继续适用。后端改动仅收窄内部测试入口并把断言迁到真实路径，事务、失权、幂等、配额、重放与崩溃恢复保障保持。
- 工具链修复在开发、构建与测试环境按新锁文件重新安装并重启 Vite、Vitest 等相关进程后生效。该工具链只在镜像的前端构建阶段使用，最终 Core 镜像仅包含构建产物；正式静态资源由新工具链重新构建，随 Core 镜像替换并在 Service Worker 接管、页面重载后使用。修复针对构建工具攻击面，不代表生产曾受攻击，也不是部署证明。用旧锁文件或旧工具环境再次开发、构建或测试会恢复 GHSA-fc5q-39xc-vjpf 风险；仅回退已构建的 Core 镜像只恢复旧版静态资源与运行代码。本地 fork 由维护者按上游版本和公告持续跟踪，官方兼容修复可用后按维护手册退场。

## [0.73.21](https://github.com/xiangnan0811/xirang/compare/v0.73.20...v0.73.21) (2026-11-16)


### 🐛 Bug Fixes

* **backend:** 修复 SSH 命令正常收尾并更新开发依赖 ([#721](https://github.com/xiangnan0811/xirang/issues/721)) ([ca5cb6f](https://github.com/xiangnan0811/xirang/commit/ca5cb6f522d33560569fed011c8f1bd567ce9074))
* **ssh:** 保留握手成功后的连接所有权 ([#724](https://github.com/xiangnan0811/xirang/issues/724)) ([551f160](https://github.com/xiangnan0811/xirang/commit/551f160ba53595d9de7a8fbb7467ec3b29567b11))

### 行为与升级说明

- **开发依赖（#721）**：完成原依赖组 19 项中的 17 项，包括 TypeScript ESLint 8.72.2、Vite 7.3.8、Rollup 4.68.3 和 electron-to-chromium 1.5.486；本地 estree 安全补丁迁至 8.72.2，继续使用官方 minimatch 11.0.1。MSW 的 Inquirer CLI 传递链中，ansi 2.1.0 与 confirm 6.4.0 要求 Node 22+，为兼容现行 Node 20 暂保留旧版及其匹配依赖。开发依赖须按锁文件重新安装并重启相关进程；前端资源须重新构建并部署。
- **SSH 命令正常收尾（#721）**：修复 SSH runner 的生命周期竞态。命令正常完成后，迟到的 setup watchdog 或执行 watcher 曾可能向已结束的会话发送 TERM 并把成功结果误判为 `command failed`，或关闭仍要顺序复用的 SSH 连接；受影响路径包括 Docker 卷 list→inspect、Rclone／Restic 兼容流式命令及 Restic 密码文件命令。现由同步决策裁定完成或取消：正常完成后迟到的取消不再发送信号或关闭连接，真实取消、超时、输出限额与 I/O 失败仍按原优先级失败，joined／graceful 模式的 join 与 TERM／grace 合同保持。#721 的 CI 失败（Docker `known-success-with-gap` 在 list 阶段返回 `command failed`）与该竞态相符，但日志未记录内部信号错误，未唯一认证其历史原因。须重新构建并替换 Core 后生效，旧进程及已开始的操作不会被补丁改写，切换前排空在途操作；无新增公开 API、运行时配置或 schema migration，回退会恢复该竞态。
- **SSH 握手连接交接**：修复独立于 #721 命令收尾的连接生命周期竞态。SSH 握手成功后，迟到的拨号 context watcher 曾可能关闭已交给调用方的连接，导致后续 Docker 卷、文件浏览或其他 SSH 操作断开；现在握手交接与取消关闭权同步裁定，已观察到取消或取消先认领时不返回可用 client，已成功交接的连接由调用方拥有。原有主机密钥校验、信任探测零认证和轮换只读 known_hosts 行为保持。受控 SSH 探针证明该竞态可导致 graceful Signal 测试在 Wait 缺少退出证据后提前结束，但 main CI 的具体历史因果未唯一认证。新版 Core 重建并替换后对新连接生效，切换前排空旧进程在途操作；已建立的旧连接不会被补丁改写。无新增公开 API、运行时配置或 schema migration，回退旧运行代码会恢复握手交接竞态。

补充生效与回退边界：前端构建输出随 Core 镜像替换，待 Service Worker 接管并重载页面后使用；回退旧锁文件或镜像会恢复旧依赖版本。SSH setup 的 Start 交接或 setup 失败与 watchdog 取消认领同步裁定；未被取消认领时先撤销 watchdog 的权限。执行阶段在 stdout 自然 EOF 且 stdin、stderr 和 Wait 均结束后先认领完成，再关闭资源并执行内部 cancel。若真实取消先认领，仍按取消路径处理；兼容模式的非认领方保持有界返回，正常完成后可顺序复用连接；joined 模式关闭 transport 后 join 已认领的终止及本地 owner，graceful joined 模式保持 TERM、grace、必要时关闭 transport 后 join。既有迁移降级限制不变。

正常完成如实保留零或非零退出码；`RemoteExited` 只取自 Wait 实际观察到的远端 exit-status／exit-signal。本地 join、关闭 transport、EOF 或断线都不能证明远端已停止；配置仅在可证尚未尝试 Start，或已观察到真实远端退出时允许清理。退出未知时保留配置目录并安全失败，清理失败仍使操作失败。

握手成功交接撤销拨号 watcher 的关闭权；取消先认领或交接时已观察到取消则不发布 client，保留 context 错误。握手过程中真实取消仍关闭 transport 以解除阻塞。主机密钥校验、TOFU 和轮换信任合同不变。

## [0.73.20](https://github.com/xiangnan0811/xirang/compare/v0.73.19...v0.73.20) (2026-11-16)


### 🐛 Bug Fixes

* **deps:** 更新 Go 依赖并同步 Export 并发测试屏障 ([#711](https://github.com/xiangnan0811/xirang/issues/711)) ([0101ee6](https://github.com/xiangnan0811/xirang/commit/0101ee6a83a18be5cf8f5c24963afbc9423dc78e))
* **web:** 更新开发工具链并修复可访问标签 ([#720](https://github.com/xiangnan0811/xirang/issues/720)) ([1341b11](https://github.com/xiangnan0811/xirang/commit/1341b1196f9fa2fb028c557d71e2048d25369e3a))
* **web:** 更新生产依赖并减小启动包 ([#706](https://github.com/xiangnan0811/xirang/issues/706)) ([25cea82](https://github.com/xiangnan0811/xirang/commit/25cea825f8197246b9fd4cafbba6fc7866dd0851))

### 依赖维护与可访问名称修复

- **Go 模块组（#711）**：更新 43 项 Go minor/patch 依赖，包括 AWS SDK、pgx `5.12.0`、go-sqlite3 `1.14.53`、SFTP、Prometheus client 和 `x/sys 0.50.0`；STS 可选指标准入、pgx `search_path` 夹具、Search 规范化器版本 `4` 与 Landlock ABI 合同保持不变。go-sqlite3 现于查询返回前执行首步，Export 并发测试的同步点相应移到身份查询关闭游标之后、配额事务之前；生产 SQL、锁序和持久语义不变。须同源重建并替换 Core／Worker 及架构匹配的最终闭包、签名 bundle 与 proof，切换前排空旧 Worker 在途处理；回退须恢复整套匹配的旧镜像与制品，会恢复旧依赖。固定 govulncheck 报告调用路径与导入包 0 个漏洞；模块层的 `GO-2026-5932`（未导入的 `x/crypto/openpgp`）与上一版相同，不属本版新增。
- **生产前端依赖（#706）**：更新 Radix、React Router、i18next 等生产依赖。审计、凭据审计与 SLO 的 API 实现移出启动静态图，由 `apiClient` 首次调用时加载并缓存；页面自身的静态引用（如 SLO 页的标签解析）仍随页面 chunk 加载。主 JS 由 508.46 KiB 降至预算内，既有 500 KiB 预算不变。新版 Core 承载的静态资源替换、Service Worker 接管并重载页面后生效；加载失败沿用页面原有的请求错误提示。
- **开发工具链与可访问名称（#720，替代被 Dependabot 自动关闭的 #707）**：更新 21 项开发依赖；`@typescript-eslint/typescript-estree` 的本地可重复安全补丁随之迁至 `8.72.1`，继续使用官方 `minimatch 11.0.1` 修复 GHSA-g3hv-75wg-m249，锁文件平台元数据完整保留。axe-core 4.14 默认启用 `label-content-name-mismatch` 后，修复命令入口、通知、语言切换、侧栏、移动菜单、静默操作与自动化复制七类控件的可访问名称：名称包含实际可见标签，通知保留真实未读与严重度计数，移动全局菜单以“更多”开头并说明打开快捷菜单，与节点页“更多”区分。新版页面资源加载后生效；开发依赖需按锁文件重新安装并重启相关进程。axe 的 incomplete 结果保持未判定；mock 浏览器走查不代表真实后端或完整 WCAG 合规。
- **CI 与测试（#665、#722，不单独构成运行行为变化）**：Actions 固定版本更新并同步 Worker smoke 断言；修复走查证据测试在 linked worktree 的 pre-push 中把宿主仓库改为 `core.bare=true` 的隔离缺陷，以及 Search 构建 join、通知铃两处测试时序误报。

本版无新增 schema migration、运行时配置或公开 API。升级前保全数据库、配置、匹配密钥与备份副本；既有迁移的降级限制继续适用。本发行不包含部署操作，生产升级需另行按部署指南执行和验收。

## [0.73.19](https://github.com/xiangnan0811/xirang/compare/v0.73.18...v0.73.19) (2026-11-14)


### 🐛 Bug Fixes

* 修复 PostgreSQL 依赖漏洞并交付可恢复 CI 取证诊断 ([#713](https://github.com/xiangnan0811/xirang/issues/713)) ([b89ae88](https://github.com/xiangnan0811/xirang/commit/b89ae888c79d3dc5e118c9a5359910f6994877e8))

### PostgreSQL 保留输入安全修复

- Core 的 `postgresql18-client`／`libpq` 与 Worker 的传递 `libpq` 从 `18.6-r0` 更新为 `18.7-r0`，修复原双架构镜像扫描报告的 HIGH 漏洞；不新增 Worker 显式 root。完整八事务来自配方 `02151ca90884f2a185bb9d5e1d507c7c58a0d827` 的[原生采集 43454390891/attempt1](https://github.com/xiangnan0811/xirang/actions/runs/43454390891)：两平台验签、断网重放、八个安装后输入扫描及 lock attestation 均通过，其余事务包无增删或版本变化，固定 base、安装器与可信根保持。
- 完整 Worker APK 投影随程序编译并推进 toolchain／pipeline 指纹，须同源重建替换 Core／Worker，重新生成架构匹配的最终闭包、attestations、授权签名 bundle 与 proof；旧 receipt 不得改标为新身份。升级前保全数据库、匹配密钥、配置和备份副本，暂停准入并排空旧 Core／Worker owner 的在途操作；旧进程及外部 PostgreSQL 服务不会自动获得补丁。
- 本修复按 `fix` 正常发行，无新增 API、配置或 schema migration，Worker 仍非 GA、默认关闭。回退须恢复匹配整套旧镜像、二进制和制品，会恢复旧依赖漏洞；既有迁移降级限制保持。输入内容寻址发布、采集扫描与 CI 临时签名 fixture 不替代最终镜像、正式发行或生产部署验收。

### 第二十九轮复盘问题处理

- 可恢复 CI 取证：复盘发现源码 CI 的完整证明依赖只存在于忽略目录的私有脚本，且部分按名称或 latest 选择 attempt 与制品。现改为受维护的 `scripts/ci-evidence.py source/snapshot/verify/status` 及正式 Go `verify-ci-profile`：以显式 request 绑定仓库、run／attempt、checkout／tree 与 workflow blob，按当前 attempt 的 producer、上传窗口和摘要认证制品，四阶段不可变 receipt 支持同 context 续接与离线重验，七文件签名证据与双架构 closure 由真实 verifier 验证。CI 运行该工具的回归；工具不改变产品运行行为、配置或 schema。
- 安全失败位置：复盘发现 required PostgreSQL runner 把全部测试输出写为 `[redacted]`，导致历史 SQLite 失败丢失断言位置。现每条输出最多保留一处经本组源码允许表验证的 `basename.go:line: [redacted]`；正文、秘密、路径、未知文件、symlink 和非法行号继续脱敏，失败仍写失败 summary 并非零退出，库存、超时与通过标准不变。runner 另输出各阶段耗时，required 库存可登记 `cmd` 包测试。
- 编辑后的当前资格：标题或正文 `edited` 使同一 required 名称在 head 上出现原源码与新 metadata 两组 check，原 `status --refresh` 因此保守阻断。新增 `status --case CASE --refresh --observation FILE`，基于冻结的编辑前完整 source 基线离线重放其 receipt 绑定的认证响应，要求 latest／all 中四个 required 名称／App 的 check 集合及相关 workflow run 集合恰为“基线 + 一次声明观察”，并在 PR rollup 核验四个声明当前 check 的身份、required 标记及成功状态；额外运行、未知 suite、旧检查冒充当前或身份漂移均阻断。无参数 refresh 行为不变，该路径只读。
- 本地采用检查不再把输入范围外的 ignored 嵌套恢复 checkout 误判为脏输入；真实 staged、unstaged、untracked、ignored 构建输入及嵌入目录仍被拒绝。历史 verification=passed 或 status 正常退出不能替代当前 `live_eligibility`。
- Office seccomp 回归在批准的 scratch 目录内使用相对 Unix socket 文件名，避免长临时路径在 bind 前超长被拒；保留全部允许／拒绝断言，不改变生产沙箱策略。
- 未闭合边界：历史 `TestRclonePortableManifestV2Persistence/sqlite` 失败原因仍未知（此后正常 CI 中该子测试通过）；数据库测试提速候选 A、B 已否决，C 中断未采用，本版不声称任何提速；OMP 子任务恢复问题转到独立修复项目；新增／修复后的 E0／E1 实验及完整 rerun 未执行，早期 E0 尝试和原始退出记录保留。

## [0.73.18](https://github.com/xiangnan0811/xirang/compare/v0.73.17...v0.73.18) (2026-11-11)


### 🐛 Bug Fixes

* verify CI source gates and update runtime security inputs ([#708](https://github.com/xiangnan0811/xirang/issues/708)) ([429b92a](https://github.com/xiangnan0811/xirang/commit/429b92aa1144d6d11e41717cfb7d17cc2f190b6f))

### Go 与运行时安全输入

- 将 Core／Worker／supercronic 的 Go 构建工具链从 1.27.3 更新到 1.27.4，修复 [GO-2026-6859](https://vuln.go.dev/ID/GO-2026-6859.json)。Core 在保留的 Nginx 基础镜像上直接固定 `libxslt=1.1.43-r4`，Worker 通过实际传递依赖从 r3 更新到 r4，修复 [CVE-2026-87636](https://security.alpinelinux.org/vuln/CVE-2026-87636) 和 [CVE-2026-9947](https://security.alpinelinux.org/vuln/CVE-2026-9947)。
- 双架构真实输入来自同一次已验签原生采集 [Q2](https://github.com/xiangnan0811/xirang/actions/runs/42972630089)，绑定提交 `f2eb82e7aff90b3b00da64655e09f2d5ef755bd4`；完整八份事务还包含新 Go 基础镜像中的 Alpine 3.24 补丁、APK 工具、CA 证书和加密库变化。supercronic 构建阶段的 Git 从已不可安装的 `2.54.0-r0` 改为 `2.54.1-r0`（[上游安全公告](https://github.blog/open-source/git/git-security-vulnerabilities-announced-7/)）；Git 不加入 Worker inventory。采集、验签、禁网重放和扫描不能替代最终镜像及正式发行验收。
- 保全数据库、匹配密钥、配置和备份副本，暂停 backfill 并排空旧 Core／Worker 在途操作，同源重建替换 Core、Worker 和 supercronic，更新共享 toolchain／pipeline 指纹、架构匹配的最终闭包及授权签名 bundle／proof 后配套切换。CI 临时签名 fixture 和 receipt 只证明隔离测试，不是生产签名。回退须恢复匹配整套制品，会恢复旧 Go／libxslt 漏洞及旧构建工具风险；既有迁移降级限制保持。Worker 仍非 GA、默认关闭；无新增 API、配置、schema 或迁移。上述采集／CI 测试证据不等同于正式发行或生产部署。
- 本运行依赖修复按 `fix` 正常发行；提交语义、同源码完整 CI 和正式镜像发布均须各自验收，不手动指定版本。

### PR 编辑事件与源码 CI 隔离

- 标题检查独立读取当前 PR 标题；仅标题／正文编辑且可证明源码候选不变时使用轻量验证，证据不足或候选变化时继续完整源码验证。三个源码 required 名称固定，metadata 产生新的同名 check ID，只有对应来源 job、check 和整个源码 workflow 均成功才通过；pending 等待，失败、取消及证据失效均阻断，原源码 ID 与结果保留，并发组继续隔离。
- 保留合并后正文用于 Release Please override 和发行说明审阅，以及同 SHA `main` push 完整 CI 发布准入；该门禁本身仅为 CI、测试与文档变更，不因此单独制造正式版本或镜像。
- required PostgreSQL 测试的数据库包默认预算为 45 分钟，其余包为 20 分钟；22 组／527 根测试／895 项 required 不变，显式为正 duration 的 `POSTGRES_TEST_TIMEOUT` 覆盖全部组默认预算。此 CI 测试预算不改变产品期限。

### 中英文语言资源门禁

- 将现有中英文叶子 key 对齐检查接入前端 `npm run check`，由正常 pre-push、本地 parity 和前端 CI 共用；单侧缺失或语言文件读取、语法、求值错误使检查失败。检查仅比较双语 key 集合，不验证翻译值或代码引用。
- 本次仅为 `ci` 门禁、测试和文档变更，不改变应用运行行为或发布格式，不因此单独发行版本或正式镜像。
- npm 门禁的 key 不一致反例按现有锁文件与依赖补丁元数据复制真实所需包和请求方清单，减少夹具清理工作量，避免复制整个 `node_modules` 导致 teardown 超时；保留真实依赖完整性校验、npm 失败传播和私有目录身份保护。

### 任务归档断言与孤立代码清理

- 移除没有生产消费者的 `ArchiveService.TryHardDelete` 及其专属硬删除测试，将有效历史保全断言落实到真实 `Archive` 与任务删除入口；补充真实路由的身份、角色、节点归属和依赖拒绝验收。
- 保留软归档、禁用与解绑、策略结算、审计、事务和提交后调度行为，以及历史模型、表和已发布迁移；无引用任务也不自动物理删除。仅测试迁移与死码清理，无新 API、schema 或运行时行为，不因此单独发行版本或正式镜像。

## [0.73.17](https://github.com/xiangnan0811/xirang/compare/v0.73.16...v0.73.17) (2026-11-09)


### 🐛 Bug Fixes

* **backend:** 修复派生产物共享与后台配额 ([#702](https://github.com/xiangnan0811/xirang/issues/702)) ([f2d9eb5](https://github.com/xiangnan0811/xirang/commit/f2d9eb51d692f7e204e08406e6f4c5314f4ebe66))

### 行为与升级说明

新逻辑仅在配套新版 Core／Worker 启动后的后续处理与准入生效，不追溯改写历史作业或产物，也不会自动终止已启动的旧进程；升级前须按下述要求暂停准入、停止并排空全部旧 owner。

### 派生产物共享与恢复围栏修复

- 修复真实 Sink 中独立 job 上传相同输出时的唯一约束冲突：新增双引擎 `000098_processing_shared_derived_blobs`，允许多个 upload 指向共享 blob、多个 ArtifactSet 具有相同 manifest digest；每次上传、作业、attempt、grant、产物与来源引用仍独立，来源授权和撤销互不串用，不增加按相同输入跨恢复点跳过处理。
- 上传验证与回放保持流式认证加密，不落明文；候选已安装后的重激活保留逻辑 blob ID，以新 inode、locator、DEK 与 nonce 重建候选，失败或取消不改写旧硬链接。调和、恢复、延迟清理和 DEK rewrap 绑定观测代次与旧 envelope；暂存清理与合法续租通过同事务 holder job 锁串行，失权 upload 在 blob 锁前按身份收束，锁后新 holder 触发全事务重建，`ref_count` 只计活跃已发布引用。正常发布、pending Search 恢复和等锁后的 heartbeat 重验授权与期限，发布／撤销／退休使用一致的来源锁序。
- 升级前暂停处理准入，停止并排空全部旧 Core／Worker 及发布、撤销、清理、对账 owner，保全一致数据库、Derived 密文、配置、备份副本及匹配密钥，再配套启动理解共享合同的新版本；禁止新旧运行时代码混跑。已存在重复 staging ID 或 manifest digest 时禁止回退 schema98；SQLite 未知依赖也会阻止回退，不能删历史 upload／artifact／reference、手改版本或改写已发布迁移绕过。回退旧运行代码会恢复共享、清理与授权缺陷，安全回退须使用升级前一致备份和匹配的旧二进制、配置及密钥。

### 持久后台配额与真实执行并发修复

- 新增双引擎 `000099_processing_backfill_quota`，为作业保留精确来源 Provider／Catalog 预计字节和收费标记，以共享数据库账本约束跨调用、重启与多 Runtime 的 UTC 整点小时任务／字节预算。只有实际新建后台 job 收费；同 key 独立 interest、同 job 重试不重复收费，取消不退费，零字节计一次任务，升级前作业及交互新建不补造历史费。预计输入字节不等于网络字节，Grant 读取预算独立保留。
- 后台 Pull 在同事务按全局 Provider kind／capability 有效 attempt 准入，保留 Worker 交互保留／后台槽位；桶满跳过并释放候选锁，完成／失权／到期释放有效占用。交互提权退出后台桶且不改既有 slot，不能通过移除 interest 在活 attempt 中反复切换桶。配置更新后的各 Runtime 事务读取最新完整设置并保留当窗用量，收集被拒后不越过未入队项、不误报 ExpectedDescriptors 已证明，malware／secret continuation 维持未证明事实。
- 升级前保全一致数据库、Derived 密文、配置、备份副本及匹配密钥，暂停新准入并停止排空全部旧 Core／Worker 和处理／发布／清理／对账 owner，禁止不理解收费／并发合同的旧运行代码混跑。旧 job 只精确回填来源元数据，非法关联或未版本化部分结构在写 dirty 前拒绝；不改写历史 descriptor、fingerprint、状态或产物。保留的 charged 作业（含零字节）或账本使用阻止回退 schema99，schema98 共享输出限制独立保留；不能删除历史或手改版本绕过。回退旧运行代码恢复缺陷，须使用一致备份及匹配二进制、配置、密钥；本次运行修复按正常流程正式发行。

### 测试

- 修复 Core Compose 自测中 APK 绕过检查在 `pipefail` 下因 `grep -q` 提前退出、上游 `sed` 收到 SIGPIPE 而漏判的问题；保留原匹配规则并增加大文件 exec-form APK 回归。仅改变测试，无 API、配置、schema 或运行时变化，不因此单独发行新版本。

### 孤立生命周期转换校验清理

- 将 Content grant 激活、撤销与到期保护的有效断言迁入真实 Broker／Reconciler，将 Export item 转换、合法接管、当前投影归零与历史保留断言落实到真实 Coordinator／Worker 和双引擎持久化路径；移除没有生产消费者的三个旧转换／reset helper 及孤立依赖。
- 保留现行状态类型、产品／资源校验、权限、期限、attempt／fence／lease、字节／配额、审计、历史模型及已发布迁移；不新增转换入口或 reset API。仅测试迁移与死码清理，无公开 API、wire、配置、schema 或运行时行为变化，不因此单独发行版本或正式镜像。

### 后台队列与精确产物复用断言迁移

- 移除没有生产消费者的 `ScoreBackfill`、`CanReuseDerived` 及孤立直接依赖；有效断言对齐真实 Runtime 准入、Coordinator 工作身份／独立 interest／队列消费与槽位、精确已完成产物查询及上传后的 blob 去重和来源独立引用。旧 latest／recent／history 评分和 strong fingerprint 跨点跳过处理不作为现行能力。
- 保留活 `AdmitBackfill`、完整 `BackfillPolicy` 与 `RecentWindow`／`HistoryAgingStep` 配置及有效性校验，保留来源生命周期、Derived artifact 的身份／授权／安全策略／发布／读取和既有物理去重。第二十五轮清理当时仅澄清 usage 每次收集累计，未实现跨请求小时统计或 Provider／能力真实并发；本版由上方持久后台配额修复补齐，不将当时澄清追认为实现。
- 真实 SQLite／PostgreSQL 验收发现第二次上传相同输出时，Sink 命中的 blob ID 与 upload 的唯一 `staging_id` 冲突；第二十五轮当时将该缺口继续开放；本版由上方真实 Sink 共享输出修复闭合，原失败记录保留。存储层去重与预置来源引用测试不代表真实 Sink 跨点双发布成功，不能将本次清理说明为完整复用能力交付。
- 第二十五轮当时仅测试与死码清理，无运行行为、依赖、公开 API、wire、配置或 schema migration 变化，不改写历史数据或已发布迁移；当时未因此单独发行版本或正式镜像，现随本次运行修复一并纳入本版。

真实本地 Sink／Search／Unix HTTP、双数据库事务及整合 race 的受控证据不等于真实 parser、全部远端 Provider、AWS live 或生产部署认证。

## [0.73.16](https://github.com/xiangnan0811/xirang/compare/v0.73.15...v0.73.16) (2026-11-08)


### 🐛 Bug Fixes

* **deploy:** patch rsync inputs and restore pinned CI lint ([#697](https://github.com/xiangnan0811/xirang/issues/697)) ([3764bc6](https://github.com/xiangnan0811/xirang/commit/3764bc67cef4e2b4c7f74f2f0d2ad3ce6d332944))

### Core Rsync 安全更新及 Worker 输入同步

- 将 Core 镜像内的 `rsync` 从 `3.5.0-r0` 更新为 Alpine 3.23 的 `3.5.2-r1`，修复镜像扫描识别的高危 `CVE-2026-119741`（构造校验和触发的 delta transfer 拒绝服务；扫描修复门槛为 `3.5.2-r0`，采用软件源当前后续修订 `r1`）。构建输入须经原生双架构采集、可信 APK 验签、禁网重放和锁定采用，最终镜像继续执行同等漏洞扫描与运行验收。
- 同次完整输入采集将 Worker 两架构的传递依赖 `glib` 从 `2.86.3-r0` 更新为 `2.86.5-r0`；其余包、基础镜像、安装器与可信密钥不变。`glib` 不新增为显式 root，真实完整 manifest 通过生成的 APK 输入投影推进 Worker toolchain／pipeline 指纹；Core 与启用的 Worker 须同源重建，并重新取得两架构最终 runtime closure、attestations、签名 bundle 与 proof，先排空旧 Worker 在途处理再配套切换，不能沿用旧输入的签名包或把这次传递变化另称为已证实的漏洞修复。
- 本修复在重新构建并替换 Core 镜像后生效；升级前保全数据库、匹配密钥、配置及备份副本，并按现行要求排空旧 Core 在途任务。已启动的旧 Rsync 进程不会因输入锁更新而自动获得修复，外部节点上的 Rsync 也不会被该镜像更新。无新增公开 API、配置或 schema migration，不改写历史数据或解除既有迁移降级限制；回退旧镜像会恢复旧依赖及其已知漏洞风险，Worker 回退须恢复匹配的 Core／Worker 与制品。本安全依赖补丁按 `fix` 正常发行，同批纯测试迁移／死码清理本身仍不单独制造版本。
- CI 后端 lint 保持固定 action 与 `v2.14.0`，改用 Go 源码安装以避免依赖 GitHub Release 二进制资产；完整 lint 门禁保持，Go 模块获取渠道仍可能不可用。此项仅改变 CI 安装渠道，不新增运行时功能或单独版本。

### 孤立状态校验与能力、观测投影清理

- 移除没有生产消费者的五个状态／分类 validator，以及 `CapabilitiesForTask`、`ApplyMutableObservation` 和专属类型／集合；保留活生命周期、导入、安全原因校验及真实服务、Provider 准入、能力快照与 mutable-head 观测流程。
- 有效断言对齐现行保留／hold／purge 事务、SQLite/PostgreSQL 闭合值域、真实 Task 能力准入及 mutable-head 持久化／公开返回；不为旧 Command artifact 正向分支新增能力，也不把有证明的 Range 支持改为一律禁用。
- 本次仅 `test`／`refactor`，无新增公开 API、wire、配置或 schema migration，不改写已发布迁移或历史数据；不单独制造正式版本或镜像，既有密钥、备份保全及降级限制保持。

### 孤立 Handler 与旧 snapshot 列表接口清理

- 移除仅旧列表测试消费的 `filterCommittedResticSnapshots`、旧 Restic 列表／文件枚举执行器方法及专属类型；四路遗留 snapshot 读取继续返回 410，认证与 ownership 保持，活 Restore 的 FeatureLive、lineage、完整 ID 和会话关闭保护保留。后台 snapshot diff 与备份资产 Provider 读取／发布不变。
- 移除生产路由未挂载的 `NodeHandler.Exec` 及专属常量、未使用的 `BackupRecoveryHandler.Unavailable`、`TaskHandler.WithArchiveService` 及孤立注入分支；节点远程执行接口仍不可达，真实恢复入口的不可用／错误脱敏、HTTP 任务归档与不同接收者 `TaskApiService.WithArchiveService` 保留。
- 本次为 `refactor`／`test` 清理，无新增公开 API、wire、配置或 schema migration，不改写历史数据；不单独制造正式版本或镜像，既有迁移、密钥、备份保全及降级限制保持。

### 测试迁移与未用解码包装清理

- 将旧 Updater metadata 的适用拒绝与隐私断言迁到真实签名 inbox 生成的注册 receipt，覆盖完整有效载荷上的未知／重复字段、版本及身份／摘要／时间异常；移除没有生产消费者的 `DecodeUpdaterMetadataV1`、旧 DTO／validator 与直接孤立依赖。数据库 metadata、签名离线导入、注册和原子激活流程保持。
- 移除零生产调用的 `DecodeResticAttemptV1`、`DecodeRsyncTreeCommitV1`，将有效断言落在活 tagged 分派、Rsync attempt decoder 与实际 Rsync 发布策略；保留生产 decoder、validator、类型、认证 marker 和 Restic typed 身份／tag 保护。不为旧 Restic wire 往返或精确 JSON 字节承诺创造新生产消费者。
- 本次仅测试迁移和死码收敛，无新增公开 API、wire 格式、运行时配置或 schema migration，不改写历史数据。按 `test`／`refactor` 语义交付，不为此单独制造正式版本或镜像；既有迁移、密钥、备份保全及降级限制保持。

## [0.73.15](https://github.com/xiangnan0811/xirang/compare/v0.73.14...v0.73.15) (2026-11-07)


### 🐛 Bug Fixes

* **backend:** 节点文件预览打开句柄恢复重验并移除迁移目录比较死包装 ([#691](https://github.com/xiangnan0811/xirang/issues/691)) ([2e5b194](https://github.com/xiangnan0811/xirang/commit/2e5b194e641e047897cb7623450cff3267078f2b))

### 节点文件预览打开句柄恢复重验与节点迁移目录比较死码收敛

- 修复 `(*FileHandler).GetNodeFileContent`（`GET /api/v1/nodes/:id/files/content`）在 `fileaccess.SFTPTree.OpenRegular` 打开远端路径期间，若允许根目录内的目标路径被短暂替换为指向根外同字节长度、同权限位与同秒级 `mtime` 文件的软链接并在 `Open` 获取底层句柄后立即恢复回原根内普通文件时，因标准 SFTP v3 `SSH_FXP_ATTRS`（`sftp.FileStat`）不含 `st_dev`／`st_ino` 且无句柄级 `frealpath`，已打开句柄通过 `file.Stat()` 与 `handle.Close()` `postCheck` 后返回根外文件字节（HTTP `200 OK`）并记入 `outcome = "success"` 审计的问题。
- 新增 `verifyNodeFilePreviewOverSSH`，在 `GetNodeFileContent` 完成 SFTP 读取与 `handle.Close()` 后复用同一已认证 `*ssh.Client` 会话，通过 `sshutil.NewSSHCommandRunner` 在远端从 `/` 经已解析的允许根（`accessRoot.Path`）起以 `(O_PATH | O_DIRECTORY | O_NOFOLLOW)` + `dir_fd` 逐级遍历打开至目标普通文件（`O_RDONLY | O_NOFOLLOW`），校验读取前后目录链 `(st_dev, st_ino)` 与文件 `fstat` 的 `(st_dev, st_ino, st_size, st_mtime_ns, st_mode)` 稳定性，并核对文件大小、读取字节数及 SHA-256 摘要与 SFTP 预览读取结果完全一致；若路径或中间目录仍为软链接，或恢复后的根内文件内容／摘要与已打开 SFTP 句柄读取结果不一致，立即闭合返回 `fileaccess.ErrSourceChanged`（HTTP `502 Bad Gateway` `"文件在读取期间发生变化"`，`credential_audit_events` 记录 `stage = "post_check"`、`outcome = "failure"`），绝不向客户端或审计返回已缓冲的根外字节。保留根内合法路径（含 `..` 前缀合法文件名／目录名及仅具 `0111` 遍历权限的祖先／中间目录）、根内安全软链接（经 `resolveNodeFileAccess` 的 `RealPath` 解析为根内真实目标后校验通过）、节点归属与 RBAC 检查及 `FILE_BROWSER_ALLOW_ALL` 开发环境开关边界（含开发模式下通过 `RealPath` 预览稳定软链接）。
- 移除 `backend/internal/api/handlers/node_migrate_handler.go` 中零生产调用的测试包装 `directoryTreesEqual`，保留生产 `stageLocalBackupDataMigrationWithClaims`（`POST /api/v1/nodes/:id/migrate`）使用的 `snapshotDirectoryTree` 与 `directoryTreeSnapshotsEqual`，并在真实 `Migrate` HTTP 路由与快照比较测试中覆盖正常复制校验、等长字节篡改（`"AAAA"` -> `"BBBB"`）、权限位漂移、软链接目标漂移及复制期间源目录变更的事务前 `400` 拒绝与暂存清理。
- 将后端 `golang.org/x/net` 从 `v0.60.0` 更新至 `v0.62.0`（及配套 `golang.org/x/{crypto,sys,term,text,sync,tools}` 最小要求版本，同步 `unix.LandlockRulesetAttr.Handled_access_fs` 字段与 ABI v1/v3 结构体大小），修复 Trivy 扫描识别的 CVE-2026-78661（`golang.org/x/net/html` 拒绝服务）；同时更新双架构构建输入锁（`deploy/build-inputs/lock.json`、八份平台清单与 Worker 嵌入投影 `production_apk_inputs.json`）及 Core／Worker Dockerfile 显式 roots 与生产工具链 inventory：Alpine 3.24 构建阶段（`cgo-builder`、`supercronic-builder`）显式锁定 `musl=1.2.6-r3`、`musl-utils=1.2.6-r3` 与 `zlib=1.4-r0`（修复基础镜像中 `1.2.6-r2` 的 CVE-2026-107891 与 `1.3.2-r0` 的 CVE-2026-85091），Alpine 3.23 运行阶段（`core-runtime`、`worker-runtime`）显式锁定 `musl=1.2.5-r24`、`musl-utils=1.2.5-r24`（修复 `1.2.5-r23` 的 CVE-2026-107891）、`zlib=1.4-r0`（修复 `1.3.2-r0` 的 CVE-2026-22184／CVE-2026-27171／CVE-2026-85091）、Core `openssh-client-default=10.2_p1-r1`（及同源 `openssh-client-common`、`openssh-keygen`，修复 `10.2_p1-r0` 的 CVE-2026-119709）、Core `tzdata=2026f-r0`（替换软件源已移除的 `2026e-r0`）以及 Worker `font-noto=2026.11.01-r0`（替换软件源已移除的 `2025.12.01-r0`，推进 `fonts` 组件 revision 至 `noto-2026.11.01+noto-cjk-20220127`）。
- 无新增公开 API、运行时配置或数据库 schema migration，不改写已发布迁移或历史数据；既有备份资产、恢复与凭据迁移的降级限制继续适用。节点文件预览（`GET /api/v1/nodes/:id/files/content`）要求远端节点支持在同一 SSH 连接上执行 `python3` 以完成 `O_NOFOLLOW` 句柄级一致性核验。Worker 生产工具链 inventory 与 APK 投影更新推进了工具链及 pipeline 指纹，升级前须保全数据库、匹配密钥、配置和备份副本，排空旧 Core／Worker 在途请求与处理任务后同源重建并配套更新 Core、Worker、两架构运行时闭包、签名 bundle 和 proof；新逻辑仅在新版 Core 后续节点文件预览请求中生效。回退旧版 Core／Worker 镜像及配套制品会恢复“打开时替换为根外软链接、打开后立即恢复路径”时已打开 SFTP 句柄返回根外文件内容的问题，并恢复 CVE-2026-78661、CVE-2026-107891、CVE-2026-119709、CVE-2026-22184、CVE-2026-27171 与 CVE-2026-85091 漏洞风险。

## [0.73.14](https://github.com/xiangnan0811/xirang/compare/v0.73.13...v0.73.14) (2026-11-06)


### 🐛 Bug Fixes

* **backend:** project catalog status when mutable observation is missing and drop unused enum parsers ([#686](https://github.com/xiangnan0811/xirang/issues/686)) ([a987f75](https://github.com/xiangnan0811/xirang/commit/a987f753d6e175cb357ac05ce8f21ee99981f47d))

### Catalog 状态与证据投影及死码收敛

- 修复 `(*Service).GetCatalogStatus`（`GET /api/v1/recovery-points/:id/catalog-status`）与 `(*Service).GetEvidence`（`GET /api/v1/recovery-points/:id/evidence`）在投影前调用 `GetRecoveryPoint`／`loadAuthorizedRecoveryPoint` 触发 `backupasset.ToRecoveryPointDTO` 生命周期校验，导致缺少来源观测（`observed_at IS NULL`）的可变恢复点（`mutable_head`）在进入 `GetCatalogStatus` 的 `projectStaleness` 或 `GetEvidence` 的四节证据投影前即以 `backupasset.ErrInvalidState: invalid mutable-head lifecycle`（HTTP `400 Bad Request`）失败的问题。
- 新增 `(*Service).authorizedPublicPoint`（统一执行 `validatePointScope`、`ownership.AuthorizedPointIDs`、`loadPointAndRepository` 与 `publicCatalogPoint` 公开门禁）并由 `GetCatalogStatus`、`authorizedActivePoint` 和 `GetEvidence` 复用，使缺少来源观测的可变恢复点在 `catalog-status` 按 `projectStaleness` 合同返回 HTTP `200 OK`（`coverage.status = "complete"`、`staleness.status = "unknown"`、`staleness.observed_at = nil`、`staleness.reason = nil`）、在 `evidence` 正常返回 HTTP `200 OK` 的四节证据视图，同时消除 `GetEvidence` 对恢复点与仓储的重复查询，并保留 `GetRecoveryPoint`、`ListRecoveryPoints` 原有的 `ToRecoveryPointDTO` 生命周期校验。
- 移除 `catalog/contracts.go` 中无生产消费者的 `ParseCoverageStatus`、`ParseStalenessStatus`、`ParseEvidenceLayerStatus` 与 `validEvidenceLayerStatuses`，保留仍在生产使用的 `ParseFingerprintStrength` 及其他契约解析器；沿 `catalog-status` 与 `evidence` 两个真实入口补齐无可用索引、缺少来源观测、来源已漂移、证据含未知枚举／字段值四类场景的服务层与 HTTP 端到端回归，验证 `catalog-status` 对异常代次状态／错误码以 `ErrUnknownInternalState`（HTTP `500`）闭合拒绝、`evidence` 四节（`lineage`、`manifest`、`publication_verification`、`restore_drills`）对未知枚举／字段值收敛为 `status = "invalid"` 并清空字段，且绝不泄露内部 `last_error`、`encrypted_provider_locator`、`encrypted_legacy_locator`、`fidelity_json`、`encrypted_commit_evidence`、`sandbox_path`、`restore_error` 或原始数据库未知值。
- 无新增公开 API、运行时配置或数据库 schema migration，不改写已发布迁移或历史数据；既有 Catalog、备份资产与恢复迁移的降级限制继续适用。升级前保全数据库、匹配密钥、配置和备份副本，排空旧 Core 在途请求后换版；新逻辑仅在新版 Core 后续 `catalog-status` 与 `evidence` 查询中生效。回退旧版 Core 会恢复缺少来源观测的可变恢复点在 `catalog-status`／`evidence` 返回 `400` 的缺陷。

## [0.73.13](https://github.com/xiangnan0811/xirang/compare/v0.73.12...v0.73.13) (2026-11-04)


### 🐛 Bug Fixes

* **backend:** validate Rsync versioning path separation before managed root bootstrap ([#679](https://github.com/xiangnan0811/xirang/issues/679)) ([4f69bc0](https://github.com/xiangnan0811/xirang/commit/4f69bc08edeef5a2608f2959f1558fc814d076ff))

### Rsync 版本化首次预检前置路径分离校验

- 修复首次 Rsync 版本化预检（`CreateRsyncVersioningPreflight`／`CreateRsyncVersioningPreflightForRequest`）先调用 `provider.BootstrapRsyncManagedRoot` 再校验路径分离，导致任务在连接后若与 `<legacyTarget>.xirang-rsync-v1` 重叠的 `sourcePath` 被移走时，首次预检虽返回 `409 Conflict` 且不签发可用票据，却已在原路径重建受管根目录（`0700`）并写入 `repository.json`（`0600`）、`staging/`（`0700`）与 `points/`（`0700`）控制文件的问题。
- 新增 `provider.ValidateRsyncManagedRootBootstrapSeparation`，在 `BootstrapRsyncManagedRoot` 创建任何目录或写入 `repository.json` 之前，对 `<legacyTarget>.xirang-rsync-v1` 与 `legacyTarget`、`sourcePath` 执行词法不重叠（`rsyncManagedRootsLexicallyOverlap`）及基于受信任父目录与只读 `unix.Openat2`（`O_RDONLY|O_DIRECTORY|O_CLOEXEC`，`RESOLVE_NO_SYMLINKS`）的 VFS 设备／inode 分离校验；受管根尚不存在（`ENOENT`）时仅凭词法与父目录可信性放行后续引导，重叠、非目录或 symlink 违规均以 `ErrConflict`（HTTP `409 Conflict`）拒绝，确保不签发可用预检票据、不重新创建被移走的来源原路径或写入控制文件，且旧目标目录、持久绑定（`BackupRepository`／`TaskRepositoryLink`／`RepositoryAccessBinding`）与恢复点保持不变。
- 保留正常首次预检（`sourcePath` 与 `<legacyTarget>.xirang-rsync-v1` 独立分离）创建专属 `<legacyTarget>.xirang-rsync-v1` 受管根（`0700`）及 `repository.json`、`staging/`、`points/` 并签发预检票据的正向行为；保留引导后、激活重验（`revalidateRsyncVersioningPreflight`）及回滚准备（`PrepareRsyncTaskRollback`）中的 `provider.ValidateRsyncManagedRootSeparation` 只读树重验。
- 无新增公开 API、运行时配置或数据库 schema migration，不改写已发布迁移或历史数据；既有迁移 `000064` 的受管历史、versioned link 与 active lease 降级保护继续适用。升级前保全数据库、匹配密钥、配置和备份副本，排空旧 Core 在途 Rsync 预检／激活请求后换版（进程重启会使内存预检票据失效，需在新版重新预检后激活）；新逻辑仅在新版 Core 后续首次预检请求中生效，不自动清理旧版本已产生的文件系统目录。回退旧版 Core 会恢复首次预检在路径分离校验前先行创建受管根及控制文件的缺陷。

## [0.73.12](https://github.com/xiangnan0811/xirang/compare/v0.73.11...v0.73.12) (2026-11-04)


### 🐛 Bug Fixes

* **backend:** 收敛 Rsync 版本化激活只读根重验与历史准备死码 ([#677](https://github.com/xiangnan0811/xirang/issues/677)) ([104da7d](https://github.com/xiangnan0811/xirang/commit/104da7d0c876554798d79dbbaf45d05f2ab3e3c2))

### Rsync 版本化激活只读根重验与历史准备死码收敛

- 保留首次合法预检（`CreateRsyncVersioningPreflightForRequest`）调用 `provider.BootstrapRsyncManagedRoot` 创建或重验专属 `<legacyTarget>.xirang-rsync-v1` 受管根（`0700`）及 `repository.json`（`0600`）、`staging/`（`0700`）、`points/`（`0700`）的行为。
- 修复 `revalidateRsyncVersioningPreflight` 在激活阶段误调用 `BootstrapRsyncManagedRoot`、以及 `PreflightManagedRoot` 调用 `ensureRsyncManagedTreeControlDir` 导致预检成功后若受管根被移走或 `staging`/`points` 控制目录缺失时在原路径重建目录与 marker 文件的问题。新增只读重验 `provider.RevalidateRsyncManagedRoot` 并在 `PreflightManagedRoot` 统一采用 `openRsyncManagedTreeReadOnly`：受管根或控制目录缺失、移走、替换或 `repository.json` 漂移时，持原票据调用 `ActivateRsyncVersioningForRequest`（`first_new_point` 与 `imported_baseline`）均返回 `ErrConflict`（HTTP `409 Conflict`），且磁盘零新建目录／文件、持久绑定（`mutable_head`／`legacy_mutable`／`task_derived_v1`）、任务暂停状态与恢复点均保持不变。
- 移除 `repository/connect.go` 与 `connect_test.go` 中无生产消费者的历史激活准备死码（`managedRsyncActivationRequest`、`managedRsyncActivationPlan`、`prepareManagedRsyncActivation`、`validateManagedRsyncActivationRequest` 及对应单测），保留仍在生产使用的 `managedRsyncBindingDocumentV2` 与 `managedRsyncTaskRevision`，并将 `revision`、`preflight identity`、`preflight fence`、活动 `TaskRun` 与持久 `link`／`repository` 漂移门禁统一收口至真实 `ActivateRsyncVersioningForRequest` 回归。
- 无新增公开 API、运行时配置或数据库 schema migration，不改写已发布迁移或历史数据；既有迁移 `000064` 的受管历史、versioned link 与 active lease 降级保护继续适用。升级前保全数据库、匹配密钥、配置和备份副本，排空旧 Core 在途 Rsync 预检／激活请求后换版（进程重启会使内存预检票据失效，需在新版重新预检后激活）；新逻辑仅在新版 Core 后续 Rsync 版本化预检与激活中生效，不自动清理旧版本已产生的文件系统目录。回退旧版 Core 会恢复激活重验在缺失路径重建受管根或控制目录的缺陷。

## [0.73.11](https://github.com/xiangnan0811/xirang/compare/v0.73.10...v0.73.11) (2026-11-04)


### 🐛 Bug Fixes

* **backend:** 收敛备份资产启用门禁与切换恢复围栏 ([#675](https://github.com/xiangnan0811/xirang/issues/675)) ([63166b0](https://github.com/xiangnan0811/xirang/commit/63166b020f60b88cf45c00d00bbadf32c4be7eae))

### 备份资产启用门禁、运行时恢复围栏与测试包装收敛

- 修复 `Runtime.TransitionBackupAssetSettingsContextWithRestore` 在内层 Export／Recovery 持久化回调已成功执行 `restore` 补偿后，外层仍重复执行持久化回滚的问题，并确保内层 `restore` 失败在所有设置切换分支均传播至 `ErrFeatureTransitionCompensation` 与进程内粘性 `featureTransitionFenced` 栅栏。
- 修复补偿失败时未先将 `contentReady`／`searchReady` 置为未就绪（含 `backup_assets.enabled` 已开启时其他 Foundation 设置切换补偿失败路径）的问题，并为 GA `Readiness`、`RunInventory`、`Acknowledge` 以及 `RecoveryDowngradeReadiness`、`ReplayRecoveryDowngradeReadiness`、`RequestRecoveryDowngradeReadiness`、`PrepareApplicationDowngrade` 和 `PrepareSchemaDown` 补齐 `featureTransitionFenced` 检查（返回 `ErrInvalidState`）；补偿成功时恢复先前状态并允许在线继续切换，任一补偿失败时保持 `FeatureLive` 为 `false` 且拒绝后续切换、GA 就绪／盘点／确认与降级准备，须通过重启进程恢复。
- 移除无生产消费者的 `ga.EnablementGate` 测试包装及 `handlers` 测试中剥离上下文切换接口的 `settingsFeatureTransitionOnly` 替身；直接设置（`PUT /api/v1/settings`）、删除覆盖值恢复环境默认（`DELETE /api/v1/settings/:key`）与配置导入（`POST /api/v1/config/import`）三个真实入口统一直连 `*runtime.Runtime` 验证同一门禁、持久配置、`FeatureLive`、受保护 Catalog 入口及补偿恢复行为。保留 `ga.EvaluateEnablement`、`DatabaseReadiness` 与 `forbiddenGAMutations` 禁止修改 Provider 数据的保护。
- 无新增公开 API、运行时配置或数据库迁移，不改写已发布迁移或历史数据；既有备份资产启用就绪、摘要确认、迁移 `000071` 降级保护与 Core／Worker 配套要求继续适用。升级前保全数据库、匹配密钥、配置和备份副本，排空旧 Core 在途设置切换后换版；新逻辑仅在新版 Core 后续设置切换与就绪检查中生效，不能在线解除旧进程已触发的粘性围栏。回退旧版 Core 会恢复重复回滚与补偿失败后的围栏遗漏缺陷。

## [0.73.10](https://github.com/xiangnan0811/xirang/compare/v0.73.9...v0.73.10) (2026-11-03)


### 🐛 Bug Fixes

* **backend:** 修复 Export 归档授权与生命周期 ([#672](https://github.com/xiangnan0811/xirang/issues/672)) ([9721606](https://github.com/xiangnan0811/xirang/commit/9721606424fed5f9ffc5cd66675737f8b2ef1bfa))
* **deps:** 修复 Core 与 Worker 的 Expat 漏洞 ([#674](https://github.com/xiangnan0811/xirang/issues/674)) ([65b77fa](https://github.com/xiangnan0811/xirang/commit/65b77facc06a1c4ecf910c9d7ce97aa07e36cb72))

### Export 真实归档、授权与生命周期修复

- 已认证 Catalog 中目录及 symlink 的原始空 fingerprint 可进入 Export 冻结快照；普通文件仍必须具备非空 fingerprint，strong/weak 空值仍拒绝。真实文件可在 MIME 未知时读取，source／entry 指纹、逻辑大小和重验保持严格。ZIP/TAR 沿用既有归档 profile、成员消歧和 partial report 策略，不新增 Provider 能力。
- Export 创建和下载 step-up proof 绑定当前登录 session，跨 session 不可复用；既有 300 秒 TTL 与其他 action 保持不变。换版后重新取得对应 action 的 session-bound proof，旧的无 session proof 不再用于这两个 action。
- 长读取在同一 attempt 合法续租后可继续完成；input session 保留原 job/source 绝对期限，启动及每次读取准入仍核对当前 attempt、fence 和预算。过期 reader 调和在事务内辨认仍活跃的 owner，不提前释放读取容量；真实 close 继续保守结算未知证据，不延长 job、source 或 retention 期限。
- ready 取消清理核验发布时已释放的 worker reservation 配对，避免重复释放或卡在 fence lost。过期 worker 调和只处理其拥有的 running/sealing 状态，事务内辨认合法取消、结算和续租竞争，取消仍由 lifecycle 排空与清理；损坏或失去一致性的配对保持拒绝。
- 删除无生产消费者的旧 Export Worker／DTO／专属 fake，将有效断言迁至 PersistentWorker／真实 broker；Runtime 的测试专用 delivery 分支和观察方法移入测试。活归档、delivery mux 的唯一匹配与撤销 fan-out、身份隔离和必需审计保持。
- 新增 SQLite／PostgreSQL 迁移 97，仅调整 Export entry fingerprint 合同，不改写已发布迁移或历史指纹。SQLite 会重建 Export items／item attempts 两表；若存在额外索引、触发器或指向两表的额外外键，升级在写入 dirty 元数据前拒绝，降级也受对应保护。仅当保留行均满足旧 fingerprint 约束且相关结构保护允许时，迁移 97 本身可回退；其他既有迁移的降级限制仍独立适用。只要 Export items 中仍有空 fingerprint，down 及旧版本迁移准入会原子拒绝；不得通过删历史行、改指纹或绕过保护降级。升级前保全数据库、匹配密钥、配置和备份副本，停止并排空旧 Core 的 Export／下载操作后配套换版；新逻辑仅在新版进程后续操作生效，不承诺解开旧进程中的阻塞读取。回退恢复旧缺陷，且必须满足全部既有迁移和未知写入保护。
- 真实本地认证 HTTP、Rsync、ZIP/TAR、SQLite／PostgreSQL、取消及原五分钟期限验收均已完成；这些证据不代表其他 Provider、AWS live 或生产部署。无新增公开 API 或运行时配置，既有 Core／Worker 配套和历史恢复／备份降级限制继续适用。

### Expat 安全更新与配套 Worker 制品

- 将 Core／Worker 的 `libexpat` 固定为 `2.10.0-r0`，修复 `2.9.0-r0` 的 CVE-2026-117610 与 CVE-2026-118370；supercronic-builder 的留存传递依赖同步更新。两种架构真实采集的包差异仅为 Expat，基础镜像、其他安装包、安装器和可信密钥保持不变。
- Worker 将原有 Expat 传递依赖纳入显式包清单及生产 inventory；真实 APK manifest 与投影随留存输入更新，工具链和 pipeline 指纹按新内容派生。升级前排空旧 Worker 在途处理，配套重建并替换 Core／Worker、两架构最终闭包和签名运行包，不得混用旧制品或沿用旧证明；重启旧镜像不能应用补丁。
- 本次依赖更新不新增配置或数据迁移；同版 Export 迁移及既有历史数据保护仍独立适用。回退须使用配套旧镜像与制品，并会恢复上述已知漏洞。输入验签、断网重放和安装后扫描独立于最终 Core／Worker 镜像构建、扫描与运行验收，不代表生产部署。

### 任务期限与交付取消回归验证

- 全局与 Policy 期限测试改用标准虚拟时间，仍触发真实 `context.WithTimeout` 并验证执行器启动及失败终态，避免宿主机耗时抢占短测试预算。生产预算、优先级和截止期限保持不变。
- CI 并发敏感包的 race 验证显式使用每包 20 分钟上限，避免 Recovery 完整集成套件累计耗时触及 Go 默认 10 分钟上限；保留全部测试和竞态检查，不改变产品运行期限。
- Export 下载取消测试在释放阻塞 writer 前等待实际读取 context 取消，保留首个认证块字节数、取消终态及撤销等待读取退出的断言；持久 `draining` 本身不是取消已送达的屏障。此修复仅限测试，不改变生产撤销顺序或错误分类。


## [0.73.9](https://github.com/xiangnan0811/xirang/compare/v0.73.8...v0.73.9) (2026-11-03)


### 🐛 Bug Fixes

* **backend:** 修复恢复生命周期、目录扫描与 Worker 输入验证 ([#669](https://github.com/xiangnan0811/xirang/issues/669)) ([4b09777](https://github.com/xiangnan0811/xirang/commit/4b097779d682fd13a649e4f4b8d717db47d34ea6))

### 真实恢复来源、目录收尾与扫描输入完整性

- 修复生产 SFTP 文件适配器与目录空检查的接口不匹配：已授权精确删除通过有界 `ReadDir(1)` 检查捕获目录，并在删除后验证 absence；非空目录及其子项在 capture 后保留，读取或关闭失败不报告成功，不声称失败前原路径未改变。
- 修复真实 OpenSSH 空目录先返回仅含 `.`／`..` 的 NAME 包时被误判为损坏连接的问题；读取有界推进至真实 EOF，仍拒绝无进展流、坏包、非空目录及关闭失败。
- 修复目录初始化持锁阻止取消关闭 SSH 的问题；取消可独立中断 transport，正常关闭继续保持取消路径，join 在途初始化并释放晚到 session/reader 及 tracked files。目录读取与文件关闭串行，重复关闭不重复释放。SSH 使用只推进 `last_used_at`，不再误改凭据策略 revision；真实策略修改仍失效旧绑定。
- PostgreSQL publication 在数据库微秒表示边界精确继承原租约期限；原签名 lineage/attempt/marker 和已存期限不改写、不延长，SQLite 保持纳秒严格比较。committed Rsync 的捕获时间与 Catalog mtime 同样区分数据库表示和认证物理时间，仍拒绝来源、内容、同微秒物理漂移和持久时间变更。
- Recovery 新计划在生成意图摘要前按实际 PostgreSQL 微秒精度签定 preflight 期限，正常创建与相同请求重放保持同一身份；SQLite 保留纳秒，不改写历史计划或容忍身份漂移。preflight 共用注入时钟，在目标与外部观察完成后分别核验新鲜度，并在持久化前拒绝回拨、未来观察及到期；原计划期限和开始时预算不延长。
- 区分恢复工作流期限与短时观察新鲜度：计划、快照和作业保留同一原期限，每次新授权、操作许可和成功投影都重新观察并同事务重验；到期、回拨或绑定漂移拒绝并回滚。in-place 可验证本作业已经改变的 anchor 后继续后续项及 exact-mirror 确认，不改写冻结计划或把历史 chain 当作文件身份。
- isolated 只观察真实恢复根权威，不再把根下无关同名文件或父路径当成新工作区；真实 `jobs/<jobID>` 的所有权、marker 和碰撞保护保留。旧绑定不迁移或复活，需创建新计划。中断恢复核对覆盖／删除的认证操作残留，矛盾或未完成状态不得投影成功；失败记录仍能进入 needs_attention，完成 item 的补充验证证据不改写历史结果。
- 修复新恢复作业的 source lease 错误继承同一恢复点上已释放 Processing 等其他消费者期限的问题；普通显式租约按自身 holder／owner 保持期限连续性，publication 仍保持恢复点级原期限，接管和到期保护不变。
- 修复恢复作业查询将普通运行中作业误当成 exact-mirror 删除确认的问题；isolated／非镜像作业不投影删除检查点，镜像作业尚未 armed 且没有检查点历史时仍可查询。已有检查点、attempt／lease／fence 或历史矛盾继续拒绝，不放宽删除授权。
- isolated 成功封存结果由 Runtime 后台自动发布，重启从持久状态补发；当前分类为 unknown，下载仍要求精确 step-up、所属身份和 attachment 交付。未发布 workspace 到原 24 小时期限后交由既有认证清理，关闭 Recovery 仍维护清理，不延长期限；capture 不代表删除完成。
- exact-mirror 从原 canonical 集合按先写后删执行，保留原 ordinal、摘要和逐项身份；请求构建在 coordinator 事务内核当前 claim、历史和 chain，合法写入后的删除确认可以续行。结构证明尚未派发且未 armed 的失败收束为 `pre_write_failed`，保留 pending items、原期限和已消费授权证据；潜在写入仍保留既有围栏及人工处置边界。
- exact-mirror 删除授权摘要统一使用 UTC 期限表示；新 PostgreSQL grant 在签定前使用数据库微秒精度，避免合法授权回读后被拒绝，不延长 checkpoint 上限。前后端同时拒绝带完成项、写入字节或错误状态的 `pre_write_failed` 产品。
- Recovery 结果清理和关闭沿既有 schema 分别记录 `source_changed` 与 `shutdown` 撤销原因，避免撤销事务被数据库约束拒绝，精确 job 的读取取消和排空保护不变。新增失败分类要求 Core/web 同版切换。
- 修复 PostgreSQL 清理 claim／续租的纳秒期限回读为微秒后被合法状态迁移拒绝、工作区持续停在 claimed 的问题。仅新签发的 cleanup 期限对齐数据库精度，workspace 与 ResultSet 共用；原 24 小时明文期限、精确所有权和 marker 校验保持，SQLite 保留纳秒。
- 已认证 committed Rsync 普通文件发布 manifest 绑定的 strong SHA-256，支持真实本地范围读取；完整认证发布同时标记来源 online。旧 active none/weak 代次按既有 building／退避规则异步重建，失败保留旧 active，成功原子切换；旧代次引用、Processing 证据、grant 与 Recovery 身份不改写。空树或无普通文件不循环重建，可变来源及其他 Provider 不因此升级证明。
- Catalog 改为按创建时间／ID 持久分页扫描，有限窗口跨重启和实例推进，无 eligible 或前项构建失败仍可到达后页，修复 none/weak 升级被旧前缀永久阻挡。保留原 building／退避／不可重试规则与 Build 围栏；提交后未派发项在后续完整 sweep 重访，不承诺持久投递或自动 crash replay。新增内部扫描状态及索引迁移，启动拒绝缺失或漂移，包括将十六进制边界 ID 转为数值比较的 CHECK 变更；不新增公开字段或 endpoint。
- Worker 按实际每请求预算读取连续绝对范围，HTTP trailer 同时证明流式复制和句柄关闭成功；失败不返回部分 bytes。仅顺序源超过单次 cap 在工具启动前拒绝，不再把重复前缀拼成完整文件。strong malware 输入在 materialization 中逐字节核对原始 SHA-256 与长度，终态、短流、超量或摘要错误不产成功扫描结果。
- Input activation 升为 v2，Core／Worker 必须同版本配套切换；旧新 activation 严格互拒，无兼容回退。malware profile 的 stat/range 合同推进 pipeline 指纹，旧扫描证据必须重新处理，不能仅依靠旧结果满足新版 Recovery。canonical malware 产物格式保持不变；重新构建对应 Worker 并重新取得匹配架构的 runtime closure／签名 bundle 证明。
- 将旧 Provider 恢复包装的有效断言迁移到真实 Rsync 端口，保留 source、permit、sealed binding、身份隔离及必需审计边界；不声明新增 Restic/Rclone 恢复支持。受控 Runtime 恢复使用认证加密的 Processing 输入，不等于实际 scanner 认证；实际 sandboxed ClamAV、双引擎恢复、CI 和正式镜像分别验收，AWS live 及生产部署不在本轮范围。
- 无新增运行时配置，不改写已发布迁移；本版本新增 Catalog 扫描状态迁移，其他上述恢复和 Worker 子功能不另增 schema。升级前保全数据库、匹配密钥、配置和备份副本，停止并排空旧 Core 恢复／处理及 Worker 后配套切换 Core／Worker／web。新版逻辑仅影响接管后的操作，换版不能解开旧进程已卡住的操作或撤销远端副作用。新迁移使用后可回退，仅重置可重扫进度，不删除 Catalog 代次、备份或授权证据；再次升级重建空闲种子。回退须整套匹配 Core／Worker／工具链证据，会恢复旧 Catalog 饥饿、目录、取消、时间精度及输入缺陷；既有备份／Recovery 迁移降级保护、未知写入保护和历史数据保全要求持续适用。

### lint 工具链依赖修复

- 将五个固定 lint 父包的真实调用迁移到官方 minimatch 11.0.1，修复 GHSA-g3hv-75wg-m249。本地 tarball 保留上游身份和许可证，来源 SRI、精确配方、可读补丁及可重复构建文件清单随仓库维护，不使用安装后修改器或 matcher 兼容层。
- 安装后的只读完整性校验接入前端 check、CI、本地 parity 和 Docker web-builder；前端 CI 直接执行包含开发依赖的 moderate 审计。保留既有 lint、类型及可访问性规则，新增真实 ESM/CJS、声明类型与项目服务消费者回归。无新增运行时配置或数据库迁移，回退旧依赖图会恢复工具链漏洞风险。
- 旧依赖路径中的 minimatch 3.1.5／10.2.6 统一迁移到 11.0.1。更新源码后在 `web/` 按新锁文件执行 `env -u NODE_ENV npm ci` 并运行 `npm run check:dependency-patches`，重启相关开发、测试、lint 和构建进程后生效；仅拉取源码或重启旧容器不会替换已有工具依赖。这是开发／构建工具攻击面的修复，不据此声称生产静态应用曾可被利用；回退旧锁文件仍会恢复旧依赖漏洞风险。

## [0.73.8](https://github.com/xiangnan0811/xirang/compare/v0.73.7...v0.73.8) (2026-10-30)


### 🐛 Bug Fixes

* **backend:** record recent assets after successful content access ([#663](https://github.com/xiangnan0811/xirang/issues/663)) ([98b2396](https://github.com/xiangnan0811/xirang/commit/98b2396bc823e285df367d32febc8bbcc4eea782))

### 成功内容访问后的最近记录

- 修复真实内容访问未触发 Recent 的缺口：同一 delivery grant 首个完整完成并持久 finalize 的成功 GET（200/206）最多尝试记录一次，覆盖普通、有限、派生预览及资产下载；空文件计入，HEAD、列表、元数据、只发票、拒绝、中断及其他专属交付不计入。有限预览或 Range 完成不代表下载了整个文件，新 grant（含自动续票）是新的记录机会。
- Recent 复用 owner 事务授权、配额、限流、TTL 与成功审计；记录与内容收尾共用单个五秒期限，失败或崩溃窗口允许漏记，不改变已合法完成的内容结果，也不后台补录或同 grant 重试。必需内容审计与预算终态保持原安全失败语义。
- 清空与首次访问按 owner 事务提交顺序决定最终集合；已记录旧 grant 的重读不恢复清空条目，旧清空 key 重放不删除新 grant 后写入的记录。活 grant 的持久 request 账本继续承担去重，不删除历史记录或改动现有分页与 UI。
- 无新增 API、配置或数据库迁移。新版 Core 接管后的后续成功请求生效，不回填历史；升级前已有成功 GET 的 grant 不重复记录。保全数据库、匹配密钥与配置，按正常换版流程排空旧 Core 在途内容请求后切换；旧进程不会补写 Recent，切换不撤销已提交访问或清空。回退旧版会恢复 Recent 缺触发的问题，不删除已记录历史，既有版本的迁移及恢复限制仍适用。真实本地验收不等于 AWS live、生产升级或远端恢复验收。

### 保留策略与删除安全回归

- 将旧删除 helper 的有效安全断言迁移到真实 Coordinator 与注册删除 adapter，补齐 hold、身份和能力漂移、receipt、取消及独立仓库写入覆盖；复用现有恢复与审计验收后清理旧 helper。
- 将保留策略回归迁移到真实分页选择入口，验证 UTC 日历、同时间戳排序、revision 和跨 cursor 的精确过期集合，并纳入必需 PostgreSQL 库存。现行保留与删除语义不变，无新增配置、API 或数据库迁移。

### 退役快照与未用代码清理

- 移除不可达的旧快照浏览、搜索和恢复弹窗、专属 API wrapper 与中英文文案，以及旧快照文件索引器和无用依赖注入。任务运行历史、资产工作区/Search/恢复深链、四条兼容读取接口的 410、live restore 授权和后台快照异常检测保持现状。
- 清理五个无消费者的 UI 模块、废弃凭据类型别名、多余错误类型导出、零消费者告警包装及 handler 路径副本；保留任务状态动画、活的告警方法和路径隔离实现，不宣称未测量的性能或安全收益。
- 无新增 API、配置或数据库迁移，不删除历史索引表、差异历史或已发布迁移；旧 `SNAPSHOT_INDEX_MAX_SECONDS` 不再有消费者。清理随新版 Core 和页面加载生效，不改变在途备份/恢复或现行保留策略；既有版本的密钥、持久格式和降级限制继续适用。

## [0.73.7](https://github.com/xiangnan0811/xirang/compare/v0.73.6...v0.73.7) (2026-10-29)


### 🐛 Bug Fixes

* preserve Rclone writer safety and complete acceptance gates ([#659](https://github.com/xiangnan0811/xirang/issues/659)) ([3dbd336](https://github.com/xiangnan0811/xirang/commit/3dbd336ef1c80756496c73b87eeed90a3fb6a4c5))

### Rclone 发布结果与持久写入保护

- 区分明确未尝试发布变更、真实非零退出、停止后的语义失败和未知结果；普通任务与导入 baseline 共用分类并保留原始 cause。未知 transport/SDK 或 commit 回读结果保留非终态并抑制自动重试，允许重试时创建全新运行、恢复点、attempt 和前缀。
- 持久保存全部 publication writer 的停止事实。期限到达后没有正面证据的点继续保持 preparing/verifying 和原 locator，不续租、不调用 provider、不激活清单；认证 commit、本地 join、TERM、lease 到期或后来成功均不能单独解除保护。持续 hold 可能阻止新写入及 server 重启，当前没有自动恢复或解锁能力。
- 启动（包括功能关闭时）和重新启用前检查全部历史 failed 受管/导入 Rclone 点；缺少版本化正面 writer 停止事实或数据库/解码失败即拒绝就绪，保留历史数据。这会使有此类历史点的安装可能无法启动，升级前必须评估可用性影响。
- 新增可选持久 JSON 字段 rclone_writer_quiesced，无新增 SQL 列迁移，但旧 binary 严格解码不兼容。升级前暂停相关任务，停止并排空旧 Core、scheduler、executor 和相关处理/清理 owners，保全数据库、匹配密钥、配置及远端数据；禁止新旧 writer 混跑，写入新字段后不能直接回退旧 binary。删除字段、手改事实或恢复数据库快照均不能证明远端 writer 已停止。既有稳定身份密钥与 Portable V2 降级限制继续适用；新版不撤销旧版已发生的远端副作用。

### 持续验证范围

- cron 双引擎完整 roundtrip 通过独占 Docker 网络、PG18 tmpfs 和保留的 Go 工具镜像持续执行；原生 amd64/arm64 CI 增加真实 Nginx gateway probe，清理失败使验收失败。直接 runner 与合成 upstream 不证明时钟调度、Broker 授权或生产部署。
- e2e 与 Playwright 配置纳入严格类型门禁并保持 Node20 兼容；持续执行默认三浏览器、真实后端全部项目、独立账户恢复和原 464 场景 walkthrough。安全事件区分首次结果、重试、缺失和未选择，不能以 list 库存代替执行；共享汇编逻辑与 CLI 入口分离，避免循环导入使 walkthrough 执行后无法完成证据记录。AWS live 继续搁置，不作支持或生产部署声明。
- 节点文件浏览与任务执行历史弹窗关闭后恢复到实际触发控件；Docker 卷表格限制在可命名、可聚焦的局部滚动区域，移动端长卷名和挂载路径可换行并用方向键浏览。完整及空 partial 结果的警告使用现有可读警告文字颜色，任务日志时间戳移除降低可读性的透明度。更新并重新加载前端后生效，无新增 API、运行时配置或 SQL 迁移；旧前端仍有原焦点、溢出及对比度问题。
- 独立 Docker/history 状态矩阵保留加载、失败、空态、分页、身份变化和迟到响应证据；真实浏览器记录 axe 与 computed 对比度，未测量及无法判定项保持未知，不以零违规或截图宣称全站 WCAG 符合。

## [0.73.6](https://github.com/xiangnan0811/xirang/compare/v0.73.5...v0.73.6) (2026-10-29)


### 🐛 Bug Fixes

* **backup:** complete preflight and verified historical content delivery ([#657](https://github.com/xiangnan0811/xirang/issues/657)) ([1dae86a](https://github.com/xiangnan0811/xirang/commit/1dae86a546351652568d3866e67b9a238d5cb372))

### 控制台与接口说明修复

- 修复个人偏好中“关闭自动刷新”被解释为 60 秒的问题；关闭状态在刷新页面后保留，共享控制台停止周期刷新，选择非零间隔后恢复。不影响首次加载、手动刷新或独立的任务与告警轮询。
- 补齐中英文移动导航、默认筛选空态及告警分组计数文案；移除调用已退役 API 的快照比较入口，保留任务运行历史和备份资产浏览、搜索、恢复入口。修复移动端历史弹窗中资产入口超出可视范围的问题，不新增快照比较能力。
- 修正 Swagger 当前用户路径为 `/me`，明确四个遗留快照读取接口返回 410 及 Catalog/Search 替代入口；保留 live restore 的启用、角色和二次验证边界。
- 控制台修复在更新并重新加载前端后生效，无新增运行时配置或数据库迁移；回退旧前端会重现上述缺陷。另将已交付的 Alpine 输入升级与回退说明归入历史 0.73.5；历史说明勘误不修改 tag、不重发镜像，也不表示生产已升级。

### Rclone 预检、续期与 PostgreSQL 验证门禁

- 为生产 Runtime 装配真实 Rclone 预检，使用独立稳定的 `rclone_preflight_identity` 密钥域；新增 SQLite/PostgreSQL 000095 迁移。该身份不可轮换或作为可重建缓存替换，启动显式校验并重包裹已有密钥；使用后拒绝直接向下迁移，升级和恢复须保全匹配的数据库、密钥与配置。
- 将候选代际、预检完成和激活保留分别协调，外部 I/O 后复验绑定及配置；Native 候选必须完成独立的 15 分钟稳定观察。SSH/SFTP 取消关闭自有连接并有界等待，失败清理仅处理已确认属于本次操作的精确暂存文件；预检错误日志不回显私有 provider/命令内容。
- 支持暂停任务的同绑定显式续期，保留原身份与历史恢复点/在途 attempt 的截止时间；前后端须配套更新以识别必填 `purpose`。双语界面区分等待、就绪和待确认续期，未知目的失败关闭，移动端完整显示安全原因。
- required-PostgreSQL CI 改为单一库存驱动，结合 AST census、原生测试列举与实际 JSON 事件验证父子测试闭包；缺失、失败或 required skip 均阻断，失败也保留脱敏证据。修复相关测试的 PostgreSQL 主版本钉死和固定 ID 共享库污染，不放宽数据库行为断言。
- Portable 新点采用 V2 双侧保真清单，允许 local→SFTP 的时间精度、hash 与 metadata 差异，但仍严格证明路径集合、内容和每侧稳定性；Catalog 保留源逻辑时间，内容读取核对目标物理时间及递归快照。修复绝对本地/远端 locator 拼接和完整关闭验证误用五秒 cleanup 限额的问题。历史 V1 继续严格读取、调和与删除，历史读取使用新的有界只读期限，不延长原 publication deadline。
- 修复 Rclone 新恢复点在提交证明与完整清单验证成功后仍保留 unknown 可用性、被真实内容入口提前拒绝的问题；仅在验证提交事务内标记 online，不提前放行未验证点，也不覆盖旧点后续健康状态。
- Rclone bound config 改为经认证 SFTP 交付每命令独占的 0600 可写临时配置，保留精确原始字节及 rclone 正常保存语义，消除 stdin 配置写回重试。普通 bound 读取也要求节点提供 SFTP 与私有可写 home；Restic stdin 与 node-default 合同保持。共享入口截止时间及并发许可覆盖暂存、命令与清理；仅远端退出已确认或尚未尝试启动时清理，退出未知或清理失败保留安全错误与必要残留。默认内容 ticket 时限不扩大，异常人工处置边界见部署指南。
- Portable/Native setup 明确返回持久 `base_binding_revision`；重复保存使用 setup 基准，而非候选摘要的下一修订号。前端拒绝缺失或非法基准，保留同任务身份下已接受的最新激活 CAS，隔离过期票据和旧身份响应。
- 写入 Portable V2 后不支持直接降级旧运行时；回退须恢复写 V2 前匹配的数据库、密钥和数据快照，或保留支持 V2 的运行时。此补充不新增数据库迁移、不重写历史 controls，也不代表官方 AWS live 认证、发布或部署。
- 升级前暂停相关任务并排空旧 Core、scheduler、executor 及资产处理/清理的在途操作，保全数据库、匹配密钥、配置及远端备份数据；按同一发行版本切换 Core、页面和启用的 Worker。新行为从新版组件接管后生效，不撤销旧版已提交的远端副作用；回退仍受稳定身份密钥和 Portable V2 的恢复限制约束。

### Worker Python 依赖安全修复

- 将 Worker 的 Python 从传递依赖提升为显式 `python3=3.12.16-r0` 锁定；双架构完整输入事务同步升级 `pyc`、`python3`、`python3-pyc` 和 `python3-pycache-pyc0`，替换 `3.12.15-r0` 并修复 CVE-2026-115557。保留原基础镜像身份、APK 签名校验、断网重放与当前漏洞扫描门槛。
- 新输入推进 Worker 工具链及相关 pipeline 指纹。须按同一源码重建 Core 与启用的 Worker，从两种架构的新最终镜像生成闭包并更新匹配的签名 bundle、attestations 和 proof；升级前排空旧 Worker 在途处理，不能混用旧闭包或旧运行包。CI 的临时签名 fixture 只证明验证路径，不是可部署的生产签名制品。
- 本依赖补丁无新增配置或数据库迁移；替换相应镜像与配套制品后生效。回退须整套恢复匹配版本并接受旧 Python 漏洞风险；不撤销同版本 Rclone 稳定身份密钥及 Portable V2 的降级限制，也不代表生产已升级。



## [0.73.5](https://github.com/xiangnan0811/xirang/compare/v0.73.4...v0.73.5) (2026-10-27)


### 🐛 Bug Fixes

* **deploy:** preserve complete Alpine inputs for Core and Worker ([#655](https://github.com/xiangnan0811/xirang/issues/655)) ([af7ea3a](https://github.com/xiangnan0811/xirang/commit/af7ea3ae16b9a61f00e22dff1f6e35626a2e83cc))

### Alpine 构建输入保留

- Core 与可选 Worker 改用固定 digest 的保留基础镜像，以及经过 Alpine 签名、完整包清单和原生双架构断网安装验证的 APK 输入。覆盖共享 CGO、supercronic 构建阶段和两种运行时的直接及传递依赖，防止已采集的版本因在线软件源移除旧包而再次中断构建。保留沿用 Docker Hub 仓库，不新增自建软件源，也不降低漏洞扫描门槛。
- Worker 生产工具链推进到 v3，绑定共享 CGO 和 Worker runtime 的 amd64/arm64 四份输入内容摘要。首次迁移以及任一 Worker 输入变化，都须同源重建 Core/Worker，重新生成两个架构的最终 runtime closure、签名 bundle 和 proof；runtime closure 与 bundle 格式保持 v1。Core 专属输入更新不改变 Worker 投影，旧 v2 bundle 不得与新 Core/Worker 混用。
- 换版前暂停 backfill、排空旧 Worker 在途处理，保全已验签 bundle、私有数据、数据库、匹配密钥与配置，再按匹配源码和架构切换；回退须恢复相配的 Core、Worker 与 bundle。无新增 API、运行时配置或数据库 schema migration，合并和归档成功不表示生产已部署。
- 新保留能力从采用真实输入 lock 的源码开始生效，不追溯修复没有归档输入的旧 tag。历史源码、旧镜像及其漏洞风险仍按对应版本说明处理；可重建不等于可重新发布，旧输入须通过当前扫描门槛。`base-*`、`inputs-*` 仅为构建输入标签，不移动产品标签或重做既有补丁发行。

## [0.73.4](https://github.com/xiangnan0811/xirang/compare/v0.73.3...v0.73.4) (2026-10-27)


### 🐛 Bug Fixes

* **deps:** 更新 Core curl/libcurl 并修复 Brotli 解码器漏洞 ([141c631](https://github.com/xiangnan0811/xirang/commit/141c6312a1b761b1d5e1e3010130917edc1bbf18))
* **dev-deps:** 修复 lint 工具链 zod 集合校验资源耗尽 ([141c631](https://github.com/xiangnan0811/xirang/commit/141c6312a1b761b1d5e1e3010130917edc1bbf18))

### Core 构建依赖修复

- 将 Core 镜像的 curl 精确锁定从软件源已不可安装的 `8.22.0-r0` 更新为 `8.23.0-r0`，由 Alpine 的同版本依赖约束同步更新 libcurl，恢复镜像构建；保留基础镜像 digest、其他显式包锁定及双架构构建、漏洞扫描和 readiness 门禁。
- 显式锁定 `brotli-libs=1.2.1-r0`，替换 Nginx 基础镜像保留的 `1.2.0-r0`，修复 CVE-2026-111497（Brotli 解码器越界写入）；不能仅升级 curl 后假定其已安装的传递依赖也已修复。
- 重新构建并替换整个 Core 镜像后生效；不改变 Worker 的显式依赖或生产工具链 inventory，无新增 API、配置或 schema migration。回退旧镜像会恢复旧依赖及其风险，旧锁定源码仍可能无法重建；合并不代表镜像已发布或生产已升级。

### 前端 lint 工具链安全修复

- 将 ESLint React Hooks 插件的开发依赖 zod 从 `4.6.5` 锁定升级至 `4.6.6`，修复 GHSA-mrhx-c7xc-m3w5（集合校验资源耗尽）；保留声明范围、其他锁定依赖和平台元数据。重新按锁文件安装后对后续 lint 进程生效，回退旧锁文件会恢复旧工具链风险；不据此声称生产应用存在可利用路径。

## [0.73.3](https://github.com/xiangnan0811/xirang/compare/v0.73.2...v0.73.3) (2026-10-22)


### 🐛 Bug Fixes

* **deps:** refresh Core c-ares package pin ([#649](https://github.com/xiangnan0811/xirang/issues/649)) ([f3aa7b9](https://github.com/xiangnan0811/xirang/commit/f3aa7b9423f22c5b110032e2293ed5f13e32bac5))
* **deps:** refresh shared musl pin and patch Vitest security ([#651](https://github.com/xiangnan0811/xirang/issues/651)) ([fefc00d](https://github.com/xiangnan0811/xirang/commit/fefc00d14d3b69976d6f615ca2574f7143386931))

### Core 构建依赖修复

- 将 Core 镜像的 c-ares 精确锁定从软件源已不可安装的 `1.34.8-r0` 更新为 `1.34.9-r0`，恢复镜像构建并纳入[上游 DNS 应答校验与内存安全修复](https://github.com/c-ares/c-ares/releases/tag/v1.34.9)；保留基础镜像 digest、其他依赖锁定和漏洞扫描门禁。
- 需重新构建并替换 Core 镜像后生效；无新增环境变量或 schema migration，不修改 Worker 的显式依赖清单或生产工具链 inventory。回退旧镜像会恢复旧依赖风险，旧锁定源码可能仍无法重新构建；合并不代表镜像已发布或生产已升级。此修复独立于 v0.73.2 的发布说明勘误，不改写旧 tag 或重发旧镜像。

### 共享构建依赖修复

- 将 Core 与 Worker 构建阶段的 `musl-dev` 精确锁定从软件源已不可安装的 `1.2.6-r2` 更新为 `1.2.6-r3`，恢复双架构构建；同步生产工具链 inventory，保留 Go 版本、基础镜像 digest、运行镜像的显式包锁定及扫描门禁。
- 须按同一源码重新构建并替换 Core 与启用的 Worker；工具链及 pipeline 指纹随 inventory 派生，按目标架构重新生成闭包、签名运行包与 proof，不能复用旧制品冒充新指纹。升级前完成或排空旧 Worker 在途处理，再切换配套制品；不追溯改变已完成操作。
- 无新增配置或 schema migration；回退须恢复配套旧镜像及制品，旧锁定源码仍可能无法重建。此项是构建可用性修复，不据此声称运行镜像的 libc 已升级、已修复特定漏洞或已完成生产升级；不修改 v0.73.2 的 tag 或重发旧镜像。

### 前端测试工具链安全修复

- 将 Vitest、`@vitest/coverage-v8` 及配套 `@vitest/*` 锁定从 4.1.11 更新为 4.1.12，修复 `@vitest/mocker` 的 GHSA-qxg6-89mg-rqv8（手动 mock 代码注入）及 GHSA-xp26-3454-mjgp（Windows 路径检查绕过）；保留依赖声明范围、其他包版本和平台元数据。
- 开发与测试环境须按新锁文件重新安装，并重启相关开发／测试进程后生效。公告涉及可访问的 mocker 插件开发服务，不据此声称生产服务受攻击或运行逻辑已改变；无新增配置或数据库迁移。回退旧锁文件会恢复旧测试工具链风险。

## [0.73.2](https://github.com/xiangnan0811/xirang/compare/v0.73.1...v0.73.2) (2026-10-21)


### 🐛 Bug Fixes

* **deps:** patch build toolchains and finalize UX audit documentation ([#646](https://github.com/xiangnan0811/xirang/issues/646)) ([1e0b0cb](https://github.com/xiangnan0811/xirang/commit/1e0b0cb2c37a28fbddf003f8e317c8bf5c98e2ca))

### 安全与维护

- 补齐 SSH 私钥替换与恢复码登录的管理员说明、批量操作导航、宽表键盘合同及 SSH 更新／轮换 API 文档，不改变这些功能的执行逻辑。
- 将前端开发／构建工具 Vite 的锁定版本从 7.3.6 更新为 7.3.7，修复内嵌 launch-editor 的 GHSA-698v-4r3x-3vcv、GHSA-r825-w8mm-5pxw、GHSA-587h-7wmj-h5pm；保留既有依赖声明范围和其他锁定包。
- 开发环境须按新锁文件重新安装并重启 Vite；构建环境同样按新锁文件安装。无新增数据库迁移，不改变已运行的服务端操作；回退旧锁文件会恢复旧工具链漏洞，不将此修复解释为已发生生产入侵或已完成生产升级。
- 将 Go 工具链和 Core／Worker／supercronic 构建镜像从 1.27.2 同步更新为 1.27.3，修复 GO-2026-6809（CVE-2026-111943）中已不可信中间证书的验证风险，保留 Alpine、CGO 和模块依赖版本。
- Go 修复需重新构建并替换相关二进制／镜像后生效；Worker 工具链指纹随 BuilderBase 更新，按同一源码及目标架构重新生成闭包、签名 bundle 和 proof。无新增数据库迁移；回退旧镜像会恢复漏洞，不得关闭证书验证绕过拒绝。合并不代表发布或生产升级已完成。

## [0.73.1](https://github.com/xiangnan0811/xirang/compare/v0.73.0...v0.73.1) (2026-10-20)


### 🐛 Bug Fixes

* **web:** improve warning badge contrast on hover ([#644](https://github.com/xiangnan0811/xirang/issues/644)) ([bce0c4e](https://github.com/xiangnan0811/xirang/commit/bce0c4e3a2ebbc8261db90cb333d2293377579f1))

### 修复

- 修复浅色 warning Badge 在卡片悬停背景上的文字对比度不足；减轻浅色背景着色，保留深色主题、文字颜色和其他语义状态样式。

### 行为与升级说明

- 对比度修复从加载新版前端资源后生效；不改变后端 API、数据库 schema 或已开始的服务端操作，无新增 schema migration。回退旧版前端会恢复原有浅色 warning Badge 悬停对比度缺陷。

## [0.73.0](https://github.com/xiangnan0811/xirang/compare/v0.72.0...v0.73.0) (2026-10-20)


### ✨ Features

* **ssh:** require fresh step-up for private key replacement ([#642](https://github.com/xiangnan0811/xirang/issues/642)) ([6fb39fc](https://github.com/xiangnan0811/xirang/commit/6fb39fcf1724af72bc0ded273f7beac9c02d22d8))

### 新增与修复

- 现存受管 SSHKey 的普通编辑补入／替换私钥及轮换提交新增服务端 `ssh_key.replace` 二次验证；元数据编辑、相同私钥材料的不同编码不增加挑战，也不重写原密文和指纹。
- 普通编辑按锁内当前记录更新，避免并发回写旧秘密或覆盖使用时间；轮换保留完整库存候选连接验证，并在最终事务内重核身份、撤销状态与 proof。
- 编辑器及轮换向导补齐条件挑战、未启用 TOTP 引导、取消和身份隔离；未知结果清除私钥且不自动重试。轮换专用 API 与校验器随页面按需加载，保持既有启动体积预算。

### 行为与升级说明

- 这是新增敏感操作政策，不将旧版未要求替换 step-up 描述为违反旧合同。仅实际改变私钥材料时要求当前管理员、已启用 TOTP 和专用 proof；创建、只读解析、测试、导出及删除仍遵循各自政策。配置秘密覆盖继续使用 `config.import` proof／grant，不叠加替换挑战。
- proof 绑定签发时的主登录会话、精确 action 和当前身份，有效期为 300 秒。页面每次显式操作遇到挑战时新取 proof、不复用缓存；服务端仍允许同一主会话在有效期内复用合法 proof，不是一次性消费，也不绑定某个候选或密钥 ID。
- 普通编辑保持离线修复能力，不要求 SSH 连通；轮换仍验证完整库存、作用域和严格主机信任，全部通过后才尝试保存。验证不向远端部署公钥，不修改 known_hosts，不提供自动撤旧或回滚；公钥仍由管理员人工部署。
- 未启用 TOTP 时仅提供启用入口，返回后需人工发起新操作，不恢复秘密草稿或自动重放。失去第二因子的管理员沿用受控离线原账户恢复，不增加免验证替换或在线跨用户代办入口。
- 锁内重新判断当前材料及授权；拒绝时不先保存附带元数据。提交、回滚或连接恢复无法确认、网络丢失或成功响应无法解码时均按结果未知处理，不自动重试，也不保证原密钥未变。关闭页面、取消等待或身份变化不撤销服务端已经提交的写入；须人工刷新记录并核对公钥指纹。
- 按同一发行版本切换 Core 与页面；升级前保全数据库、匹配加密密钥、配置及主机信任文件，完成或退出旧密钥编辑／轮换交互，排空旧 Core 在途请求后切换并刷新客户端。新门禁仅约束新版 Core 处理的请求，不追溯撤销旧版已提交操作；不因本项额外停止执行中的备份任务。
- 本次无新增 schema migration、历史回填或远端公钥变更。回退旧 Core／页面会移除新增替换门禁与界面保护，并恢复旧并发回写风险，但不会还原已经替换的私钥或撤销外部效果；既有迁移降级保护与配套恢复要求仍适用。公开发布及本地验收不代表生产部署、升级或灾备恢复验收。

## [0.72.0](https://github.com/xiangnan0811/xirang/compare/v0.71.0...v0.72.0) (2026-10-19)


### ✨ Features

* **notifications:** preserve configuration context and exact alert returns ([#640](https://github.com/xiangnan0811/xirang/issues/640)) ([b48634c](https://github.com/xiangnan0811/xirang/commit/b48634cd0a69b620521b6036e901ea315f611e5a))

### 新增与修复

- 通知列表和具体告警可进入既有通知渠道、静音规则、升级策略配置，并手动返回列表或同一安全告警 ID；保存成功或取消编辑均留在设置页。
- 精确告警目标在分页、筛选和刷新后保持可见，明确区分无效标识、已删除、无权限和读取失败；修复配置迟到回执跨身份污染，以及移动端返回焦点和徽标重叠。

### 行为与升级说明

- 配置入口仍仅限管理员；operator/viewer 的既有读取权限与 personal/account 回退不变，不新增 API 或改变后端 RBAC。进入配置和返回只导航、读取，不自动保存、发送、重试投递、重放告警或执行预演。
- 来源只含当前文档与身份代次有效的有限列表／告警标识；同会话前后退保留，整页刷新、新标签页、重新登录、降权或认证转换均不恢复旧来源。不保存任意返回 URL、告警正文、秘密或草稿。
- 具体来源只返回同一经校验的告警；普通分页或筛选不移除已核实目标。目标不存在、无权限或读取失败时保留真实状态及同 ID 手动重试，只有人工返回列表才清除目标，不以旧列表副本或其他告警冒充成功。
- 新页面加载后启用来源、焦点与异步身份保护；完成或退出旧页面编辑后刷新客户端，并按同一发行版本交付 Core 与页面。不改变后端调度、通知投递或任务执行，不因本次前端改动额外排空备份任务。关闭编辑器、离开页面或切换身份不撤销服务端已提交配置，也不自动重发。
- 本次无新增 schema migration、历史回填或保留策略变更。升级前保全数据库、匹配密钥与配置，既有迁移降级保护及配套恢复要求仍适用；回退旧页面会移除上下文与迟到响应保护，但不删除已保存配置、静音规则或既有投递。公开发布不代表生产部署、升级或灾备恢复验收。

## [0.71.0](https://github.com/xiangnan0811/xirang/compare/v0.70.0...v0.71.0) (2026-10-19)


### ✨ Features

* **automation:** add safe execution details and source tracking ([#638](https://github.com/xiangnan0811/xirang/issues/638)) ([b6be13a](https://github.com/xiangnan0811/xirang/commit/b6be13a57d6eed9eed43286eb8fa1faf0b286d0e))

### 新增与修复

- 自动化执行历史新增版本化安全阶段、稳定失败原因和来源／动作目标关联；在现有桌面表格与移动卡片中分别展示历史节点、策略及精确 Task/Run，并支持只复制允许的标识。
- 新记录在原有私有 Details 中写入有界安全对象；API 与页面再次校验版本、整数、阶段组合及事件允许名单，不公开原始诊断、通知正文或任意配置。旧记录与不可信字段保持未知，不查询当前资源补造历史。

### 行为与升级说明

- 阶段仅描述本条记录能证明的动作边界，不是实时进度、任务最终成功或完整执行证据。事务预留运行不表示执行器已经启动；通知动作仍只私有记录消息，不向渠道外发。
- 来源与动作目标使用各自的历史 ID；来源与目标 Run 均复用既有先核对 Task/Run 归属再读取的手动快照入口，策略复用既有精确定位。目标删除、不可见或读取失败不改跳其他资源，也不移除源历史。
- durable 动作、日志和 effect 确认继续在同一事务提交，失败回滚不在事务外补写失败日志；提交后调度调和失败不推翻成功事实。legacy 调用失败可能已经部分生效，须核实，不自动重试；历史缺项不证明动作未发生。
- 新元数据仅由新版 Core 后续处理的动作产生，不回填旧记录，不按当前规则配置或错误文本猜测阶段与关联。复制仅包含当前身份已加载的允许 ID，不包含阶段、原因、名称、时间或正文；身份切换使旧请求与复制反馈失效，但无法撤回已经发出的系统剪贴板写入。
- 按同一发行版本切换 Core 与页面，升级前保全数据库、匹配密钥与配置，完成或退出旧页面交互并按正常换版流程排空旧 Core 在途请求，然后刷新客户端。不改变任务调度、claim 或重试政策，不因历史展示额外停止备份任务，也不撤销已开始或已提交的操作。
- 本次无新增 schema migration、索引、历史回填或保留策略变更。回退旧 Core／页面会停止生成或展示新安全元数据，但不撤销已提交动作或已有历史；既有迁移降级保护及配套恢复要求仍适用。
- 双引擎迁移库验收证明真实 Dispatcher、Manager 事务预留及安全 HTTP 读取；合成来源日志仅用于导航，不代表实际备份成功。公开发布不等于生产部署、生产升级或灾备恢复验收。

## [0.70.0](https://github.com/xiangnan0811/xirang/compare/v0.69.1...v0.70.0) (2026-10-19)


### ✨ Features

* **alerts:** add read-only escalation previews ([#636](https://github.com/xiangnan0811/xirang/issues/636)) ([3d70469](https://github.com/xiangnan0811/xirang/commit/3d704690c08fdf139ded11ffc4f8d1d2c1cb5538))

### 新增与修复

- 新增管理员告警升级策略只读预演：在编辑器使用未保存草稿和 UTC 场景计算，或从已有告警投递面板显式诊断当前策略绑定与后续升级条件；支持同名草稿，不保存配置、不写告警／事件／投递／审计、不发送外部消息。
- 复用生产升级判断、策略解析及静默匹配，展示绝对到期、假设扫描时间、严重度／标签变化、多条静默命中及启用／禁用／缺失渠道；新增 SQLite 与 PostgreSQL 一致性快照和真实后端浏览器验收。

### 行为与升级说明

- 两种预演均限管理员；只返回安全渠道元数据，不读取渠道秘密或执行解密。既有告警使用当前策略和游标，不重放历史配置或重新计算初始派发；已确认／解决告警不投射新级别，但已生成的投递意图不会撤销。
- 时间线假设从指定首次扫描时刻起每 30 秒推进，期间配置、告警状态和节点标签不变且每次提交成功。静默与无启用渠道的级别仍推进，严重度降至门槛以下阻止后续级别；预计入队不等于已发送或送达，直接通知、网络及重试不在模拟范围。
- 每次结果是 60 秒手动快照，不自动刷新。草稿编辑、保存开始、折叠、页面离开及身份失效清空旧结果；请求取消不代表撤销服务端操作。未知或不安全的历史配置显示不可解释状态，不修复记录或给出部分成功时间线。
- 新接口与界面分别在新版 Core 和页面加载后生效，按同一发行版本切换并刷新客户端；旧服务端缺少接口时显示不可用，不在浏览器本地猜测。升级前保全数据库、匹配密钥与配置，完成或退出旧编辑交互并按正常换版流程排空旧 Core 在途请求；不因只读预演额外排空执行中的备份任务，也不撤销已提交告警操作或投递。
- 本次无新增 schema migration，不回填或改写历史记录，生产升级调度及事务／提交后发送语义保持不变。回退移除预演与对应编辑器保护，不撤销已保存策略或已有投递；既有迁移降级保护及配套恢复要求仍适用。公开发布不代表生产部署、升级或灾备恢复验收。

## [0.69.1](https://github.com/xiangnan0811/xirang/compare/v0.69.0...v0.69.1) (2026-10-18)


### 🐛 Bug Fixes

* **build:** refresh unavailable Core Expat package pin ([#634](https://github.com/xiangnan0811/xirang/issues/634)) ([d7de369](https://github.com/xiangnan0811/xirang/commit/d7de369ac7ccd4e9bfcec805cb31f95fdaa10e97))

### 修复

- 将 Core 的 `libexpat` 精确锁定从已被 Alpine 3.23 软件源移除的 `2.8.5-r0` 更新为 `2.9.0-r0`，同步镜像合同检查；保持基础镜像 digest、其他包锁定及漏洞扫描门槛不变。

### 行为与升级说明

- v0.69.0 的 GitHub Release 已创建，但发行提交的镜像 CI 因旧 Expat 包不可安装而阻断；补丁版本重新走完整双架构构建、扫描、标签与 provenance，不移动或改写 v0.69.0 tag。
- 更新仅改变 Core 镜像内的 Expat 库，不新增环境变量或 schema migration，不改变数据库下载、授权、目录保存和恢复协议。Worker 显式包清单与生产工具链 inventory 没有 Expat 锁定，本次不新增 Worker pin 或伪造指纹。
- 升级前保全数据库、匹配密钥和配置；结束旧下载及页面交互，排空旧 Core 在途请求，按同一发行版本切换 Core、页面、备份脚本与 Nginx 后刷新客户端。v0.69.0 的目录独占、外部 namespace 竞争、取消/close 不保证撤销、64 MiB 兼容路径及隔离离线恢复边界全部仍适用。
- 回退旧镜像会恢复旧库版本；旧 Dockerfile 也可能无法从当前软件源重建。回退不撤销已交付文件或外部效果，公开发布不代表生产部署、升级或灾备验收。

## [0.69.0](https://github.com/xiangnan0811/xirang/compare/v0.68.0...v0.69.0) (2026-10-18)


### ✨ Features

* **backup:** add secure system database downloads ([#632](https://github.com/xiangnan0811/xirang/issues/632)) ([2ea3444](https://github.com/xiangnan0811/xirang/commit/2ea34446bf27e1ab654f73dcfc1a067b154aca94))

### 新增与修复

- 新增管理员系统数据库双来源下载：Web SQLite 快照与 cron SQLite/PostgreSQL 受管产物，返回仅数据库与 SHA256 sidecar 两成员的有界 USTAR。使用专用 fresh `system.backup_download` proof 及 `system_backup_download` 临时授权，固定文件描述符双遍校验，4 GiB 数据上限、120 秒准备和十分钟总预算、单 Core 两个活动下载。
- 原生保存改为选择目录并按确切归档名创建新文件，拒绝已有文件、空文件或目录。同源 Web Lock 覆盖准入、授权、读取及原生写入收尾；不覆盖、不自动删除、编号或重放。缺目录选择或锁能力时只允许最多 64 MiB payload 的兼容下载，不宣称同等峰值内存。
- 认证 generation 与过渡 barrier 主动取消旧 proof/POST、读取与保存目标，同批身份往返也清空旧列表、观察结果及草稿。修正下载准入基础设施 503 和准备超时 504 的 failure 审计分类；短预算回归覆盖真实 HTTP/1.1 与 HTTP/2 的 proof/grant consumer 超时。
- 修正下载验收的 CI 集成：真实后端下载用例只由真实后端 Playwright 配置运行，普通 mock 矩阵不重复收集；备份脚本回归使用 GNU/BusyBox 均支持的 SHA256 校验参数，同时保留单条 basename 格式、实际摘要与迁移后恢复断言，不改变生产下载或恢复逻辑。

### 行为与升级说明

- 目录须由本次操作者独占使用；协作锁不约束其他 origin/profile、旧页面或外部程序，不承诺外部 namespace 竞争及崩溃保护。close 前取消可能留下空条目，后续同名尝试拒绝；close 开始、失败或文档丢失后状态须人工检查，不承诺撤销。兼容下载已发起、服务端 flush 成功均不等于客户端落盘或恢复成功。
- tar 不包含加密密钥、外部配置、known_hosts 或远端数据；密钥须另行保全。下载后仍需独立校验并在隔离目标按既有离线恢复流程验证，不提供在线恢复。
- 按同一发行版本切换 Core、页面、备份脚本与 Nginx 配置；升级前保全数据库、匹配密钥与配置，结束旧下载及页面交互、排空旧 Core 在途请求后刷新页面。旧页面不采用本次目录锁协议，不能与新页面共同获得排他保证。无新增 schema migration，不改写历史记录；回退会移除新下载及保存保护，不撤销已交付文件或外部效果。
- 公开发布不代表生产已部署、升级或完成生产灾备验收。


## [0.68.0](https://github.com/xiangnan0811/xirang/compare/v0.67.0...v0.68.0) (2026-10-17)


### ✨ Features

* **web:** add exact task-run log navigation ([#630](https://github.com/xiangnan0811/xirang/issues/630)) ([4b696f4](https://github.com/xiangnan0811/xirang/commit/4b696f4ecbcd44b67085cac5c742239082f6559a))

### 新增与修复

- 自动化执行历史可按成对 Task/Run 标识打开指定运行的日志；保留原有任务级实时日志入口，精确运行使用显式手动刷新。
- 修复两条既有 Fast Refresh lint warning：分离拒绝导航共享状态与节点 Doctor 纯格式化函数，不改变其权限、通知或诊断行为，不屏蔽 lint 规则。

### 行为与升级说明

- 精确运行链接必须包含唯一、有效的正安全整数 Task/Run 对。先读取指定 Run 并核对任务归属，再读取该 Run 日志；非法、归属不匹配或不可用时不回退任务最新日志，不新增历史元数据，也不从时间窗反推日志归属。
- 精确运行页仅展示已加载的手动快照，即使目标仍在运行也不订阅实时日志、不轮询、不混入其他运行、当前任务进度或节点补充信息。刷新会重新核对 Run 并从首批加载；原任务级日志入口继续保持既有实时行为。
- 日志访问仍由服务端当前权限独立判定，源历史可见不等于目标 Run 可读。403、404 或配对失败会清除旧内容并禁止导出／全屏；404 只表示当前不可用，不推断记录已删除。普通分页失败保留已加载记录供显式重试，不将失败当作成功空结果。
- 搜索、分页、全屏和下载绑定同一个 Task/Run 与已加载记录；导出只含当前已加载且筛选后的日志，并标明运行身份及快照性质，不代表完整执行证据。身份代次、认证过渡、范围切换、页面卸载或请求取消使旧请求结果失效；前端取消不保证撤销服务端已开始的只读处理，也不能撤回已下载文件，不自动重试失败读取。
- 新行为从新版页面加载后生效；按同一发行版本切换 Core 与页面，完成或退出旧页面交互并刷新客户端。后端 Run 接口、权限、调度、执行及保留策略均不变，无需因本次只读界面改动额外排空执行中的任务；换版、关闭页面或切换身份不会撤销已提交任务及在途服务端操作。
- 本次无新增数据库 schema migration，不清理、回填或改写历史记录。升级前保全数据库、适用密钥与配置；回退旧页面会失去精确 Run 定位及本次请求隔离／展示保护，恢复任务级日志行为，既有迁移降级保护和配套恢复要求仍适用。
- 本次交付 R-16 精确历史 Run 导航及两条 lint warning 修复，不包含新增执行能力、完整日志保全、R-15 完整计划绑定或其他范围外 UX 修复。双引擎、浏览器、CI 与公开发布证据不代表生产部署、生产升级或灾备恢复验收。

## [0.67.0](https://github.com/xiangnan0811/xirang/compare/v0.66.4...v0.67.0) (2026-10-16)


### ✨ Features

* **auth:** add controlled offline account recovery ([#628](https://github.com/xiangnan0811/xirang/issues/628)) ([73a2721](https://github.com/xiangnan0811/xirang/commit/73a27215f642771f7d132cbc8c220b1a93f8cc4f))

### 新增

- 新增受控离线原账户恢复工具 `xirang-recover-account`，支持仅重置密码、仅重置第二因子或同时重置；第二因子重置后通过浏览器受限流程重新绑定验证器，保留原用户 ID、角色和业务关联。

### 行为与升级说明

- 恢复只允许受控宿主机操作者显式执行，不新增在线管理员重置他人账户接口，也不改变 `recover-admin` 的零管理员角色恢复含义。确认值和新密码从控制终端无回显读取，不接受密码 argv、环境变量、文件或标准输入；仅重置第二因子意味着知道当前密码者可以重新绑定，密码疑似泄露时应同时重置。
- 新增 SQLite/PostgreSQL 迁移 94，持久化受限重新绑定标志与恢复审计。升级前保全数据库、适用加密密钥、配置及备份，停止并排空旧 Core、scheduler、executor 和相关 worker/认证写入；按同一发行版本切换 Core、页面与执行组件，不混用不识别受限标志的旧 Core。CLI 仅验证已有且完整、干净的当前 schema，不迁移、不 seed、不创建 SQLite 数据库，目标秘密解密失败时拒绝。
- 重置以单次事务更新所选凭据、递增账户版本、清理未完成 enrollment 与 pending login、撤销目标非终态临时授权并保存审计；不改变原身份、角色和资源关联。密码-only 保留已启用验证器、恢复码与原受限标志；因子重置清除旧因子及恢复码并强制重新绑定。旧会话、proof 和 grant 不能继续使用，但不追溯撤回已提交任务或已经发生的外部效果。
- 正确密码仅换取十分钟、独立 purpose 的恢复 enrollment，不建立普通会话。新验证器校验完成后只返回本次八个恢复码，不签发登录令牌；保存后必须重新进行正常密码加新 TOTP 登录。恢复 token、二维码、密钥及新码只留在页面内存；返回、卸载、身份变化和到期清理，刷新会丢失未保存码，复制失败保留列表。
- CLI 提交错误及浏览器网络/内部错误按结果未知处理，不自动重放。CLI 的 operation ID 与只读 `-status` 可查已观察到的提交，not-found 不证明仍在途事务未提交；绑定响应丢失时先尝试正常登录，已成功绑定者可经既有本人恢复码管理明确生成另一批，不能重新查看丢失批次。
- 任意恢复审计或受限用户存在后禁止降到迁移 94 以下；不得删除审计、修改迁移元数据或换旧二进制绕过。仅未使用数据库可执行对应 down；需要回退时使用升级前数据库副本及其匹配配置、密钥和旧二进制进行隔离恢复核验，不将恢复旧库解释为撤销外部效果。
- 所有恢复操作前必须确认全部已升级 Core/worker 停机；`-offline-confirmed` 是操作者声明，工具不会检测或强制远端停机。新版登录页采用既有懒加载边界，二维码本地按需编码，不访问外部二维码服务。公开发布、本地双引擎及浏览器验收不代表生产部署或真实账户恢复已执行。


## [0.66.4](https://github.com/xiangnan0811/xirang/compare/v0.66.3...v0.66.4) (2026-10-16)


### 🐛 Bug Fixes

* **cron:** correct schedule estimates and add server report previews ([#626](https://github.com/xiangnan0811/xirang/issues/626)) ([93a4aa7](https://github.com/xiangnan0811/xirang/commit/93a4aa760a7abbe262ed442aea99021039b418be))

### 修复

- 修正任务与策略 CronGenerator 的有限 UTC 运行预估，并为报表增加管理员只读服务端匹配窗口预览；修复步长对齐、日期限制、半小时夏令时切换及同一分钟恢复页面后的展示。

### 行为与升级说明

- 任务与策略预估使用浏览器时钟和 UTC，支持明确的有限五字段模式，按字段边界对齐步长，日与周同时限制采用 OR；只搜索未来五年，不支持的表达式明确提示。预估仅供编辑参考，服务端 nextRunAt 保持权威，不保证实际执行；显式时区表达式不被偷偷按 UTC 计算。
- 报表预估通过仅 reports:write 管理员可用的 GET /api/v1/report-configs/schedule-preview 获取服务端本地时区的一分钟匹配窗口，保留时间戳偏移。沿用既有简化 matcher、数字前缀和日/周 AND 语义，月份仍须为字面 *；不将其升级成标准 cron，不承诺生成秒数、次数或邮件投递。
- 报表仅在明确点击后请求；表达式、身份、会话或页面状态变化使旧预估失效，按扣除请求耗时后的服务端 TTL 过期。失败不自动重试，旧服务端 404 明确不可用、不做客户端猜测回退；预估不影响编辑或保存，不写配置、报表或业务审计，不调用生成与投递。
- 按同一发行版本切换 Core 与页面：只读接口从新版 Core 接收请求后生效，UTC 展示和请求隔离从新版页面加载后生效。完成或退出旧编辑交互并刷新客户端，按正常换版流程排空旧 Core 在途请求；不改实际调度器或既有匹配规则，无需因预估修复额外排空执行中的备份任务，也不撤销旧进程已开始或已提交的操作。
- 本次无新增数据库 schema migration，不回填、清理或改写历史配置。升级前保全数据库、适用密钥与配置；回退会恢复旧预估缺陷或移除报表预览，既有迁移降级保护与配套恢复要求仍适用。公开发布不代表生产部署、生产升级或灾备恢复验收。

## [0.66.3](https://github.com/xiangnan0811/xirang/compare/v0.66.2...v0.66.3) (2026-10-15)


### 🐛 Bug Fixes

* **web:** complete remaining navigation and diagnostic UX repairs ([#624](https://github.com/xiangnan0811/xirang/issues/624)) ([1c44d8c](https://github.com/xiangnan0811/xirang/commit/1c44d8c4381fa500ad827c2ad57e9a2272a6c1c9))

### 修复

- 完成剩余控制台 UX 修复：受限深链回退时仅提示一次原因；健康事件提供安全导航、分类原因与中英摘要并保留来源诊断；任务展示保守 Cron 解释和时间基准；节点 Doctor 隔离迟到结果、支持安全复制并导航到已有连接测试；SSH 密钥标准公钥指纹展示与实际导出保持一致。

### 行为与升级说明

- 五个管理员入口对 operator/viewer 回退概览时消费一次性通知，刷新、历史导航和身份切换不重播旧消息；认证过渡期不挂载受限内容，不改变角色或后端授权。原生中英验收采用 AT-SPI/Orca/Speech Dispatcher/eSpeak 的 null-sink 自动化链路，不等同人工耳听、其他读屏器或全站 WCAG 合规。
- 健康事件新增可选原因码和白名单数值参数，系统摘要与动作本地化，原始安全诊断另行保留；未知或旧响应使用通用摘要。导航仅允许已有只读目标，缺少有效动作时使用资源自身 ID，备份可信度进入 overview；不扩张 ownership 或新增执行能力。
- Cron 仅解释明确支持的五字段模式，其余保留原表达式；默认任务调度为 UTC，显式时区由表达式指定。服务端 nextRunAt 保持权威，界面仍按既有本地时间格式展示同一时刻，不重新计算调度；CronGenerator 的 nextRunPreview 未在本轮重写。
- Doctor 请求与复制绑定当前节点、操作代次和身份，关闭或换身份使迟到结果失效；复制仅包含安全诊断字段，不能撤回已经发出的系统剪贴板写入。连接导航只关闭并聚焦已有按钮，仍须用户明确执行测试；前端取消不撤销服务端已开始的只读诊断。
- SSH 列表与卡片首先显示标准公钥指纹，另行保留私钥文本摘要；旧 fingerprint 字段含义和值不变。实际 CSV 仅尾部追加 public_key_fingerprint，原列顺序及 BOM 保留；JSON 未知标准值省略，authorized_keys 格式不变。预览仅为已加载样本，实际下载遵循当前服务端集合及原有 fresh step-up/权限检查。
- 按同一发行版本切换 Core 与页面；后端原因 DTO 和 CSV 增量从新版 Core 接收请求后生效，界面保护从新版页面加载后生效。升级前完成或退出旧诊断/导出/页面交互并刷新客户端，按正常换版流程排空旧 Core 在途请求；无需因只读 UX 修复额外排空执行中的备份任务，不追溯撤销已提交操作。
- 本次无新增数据库 schema migration，不回填或改写历史数据。升级前保全数据库、适用密钥与配置；回退会恢复旧导航、解释、诊断状态或指纹展示缺陷，既有迁移降级保护和配套恢复要求仍适用。公开发布不等于生产部署、生产升级或灾备恢复验收。

## [0.66.2](https://github.com/xiangnan0811/xirang/compare/v0.66.1...v0.66.2) (2026-10-15)


### 🐛 Bug Fixes

* **web:** complete toast announcements and defer credential loading ([#622](https://github.com/xiangnan0811/xirang/issues/622)) ([0341bc3](https://github.com/xiangnan0811/xirang/commit/0341bc3b6479d78a28e24383b290a110bbd3acf7))

### 修复

- 全局 Toast 跟随应用实际明暗主题，不再被相反的系统主题覆盖；通知区域与关闭按钮名称支持中英文。应用持有唯一自动播报通道，完整输出已渲染的标题和说明，修复原生读屏漏播片段；独立同文通知分别播报，更新不重读整个可见栈，移除或卸载取消未发布内容。标题和说明使用应用前景色，修复浅色富彩色通知文字对比度不足。保留 Sonner 可见内容、现有通知时长、堆叠、关闭按钮尺寸及键盘行为，不改变业务操作或权限。策略编辑的凭据与应用类型读取改为按需加载，减少实际启动代码；关闭、卸载或身份变化阻止等待加载期间的旧请求和迟到选项回写，不撤销已发送的服务端操作，也不自动重试加载失败。
- SSH 密钥轮换与普通编辑的真实后端浏览器回归将成功提示定位到可见通知区域，避免同时命中读屏播报节点；保留失败不写入、重新验证后保存、离线编辑及实际请求计数/存储结果断言，不改变产品或后端行为。

### 行为与升级说明

- Toast 使用应用已解析主题和中英文名称，应用持有唯一 polite/atomic 自动播报通道；可见通知仍可浏览和主动重读，保留原有通知时长、堆叠、关闭目标及 Alt+T 键盘路径。独立同文通知分别播报，同一通知的未发布更新合并，移除或卸载取消未发布内容；事件分隔间隔不保证所有设备的语音完成时间。
- 策略编辑仅在读取应用类型与凭据选项时加载凭据模块；取消、身份代次和认证转换屏障在加载前后检查，关闭、卸载或身份变化后不继续旧请求或回写迟到选项。模块加载及后端错误不伪装成功，不自动重试；前端取消不能撤销已发送的服务端操作。
- 行为从新版页面加载后生效；按同一发行版本切换 Core 与页面，完成或退出旧页面交互并刷新客户端。旧页面不会自动获得播报或请求隔离修复；本次不改后端读取、调度和执行，无需因这些前端修复额外排空任务，换版不撤销已提交操作。
- 本次无新增数据库 schema migration，不清理、回填或改写历史数据。升级前保全数据库、适用密钥与配置；回退旧页面会恢复旧主题、播报及迟到选项缺陷，既有迁移降级保护和配套恢复要求仍适用。
- 仅交付 R-11 Toast 及有界启动体积修复，不包含 Cron、Doctor 或其他 P3。原生验收是 Orca/AT-SPI/Speech Dispatcher/eSpeak 经 libao null sink 的自动化链路，非人工耳听，不承诺其他读屏器或全站 WCAG 合规；公开发布不等于生产部署或灾备恢复验收。

## [0.66.1](https://github.com/xiangnan0811/xirang/compare/v0.66.0...v0.66.1) (2026-10-14)


### 🐛 Bug Fixes

* **credentials:** distinguish stored grant status from expiry ([#620](https://github.com/xiangnan0811/xirang/issues/620)) ([6816c78](https://github.com/xiangnan0811/xirang/commit/6816c7867bbe1d490769f1b6b15f060fd0c339a7))
* 修正 SFTP 恢复取消回归中跨 goroutine 的偶发全序断言：保留精确取消结果与返回前资源恰好关闭一次的约束，专门的传输优先关闭回归不变；不修改生产恢复或关闭逻辑。

### 行为与升级说明

- 临时授权管理页明确为管理员只读入口，授权仍由发起操作的用户完成对应二次验证后自批准；不新增批准、拒绝或撤销操作，也不改变服务端授权 gate、资源权限或持久状态机。
- 筛选精确匹配存储状态，默认全部记录；已激活、已过期为常用选项，申请、批准、拒绝、撤销保留在其他/历史状态分组。未知状态独立显示，不当作有效或过期、不提供未知状态查询，也不把历史批准记录改成已激活。
- 桌面、移动与详情将记录状态和到期提示分别展示。提示使用原始显式时区时间及浏览器时钟，缺失或非法时间显示未知；尚未到期不代表操作已获准，服务器仍检查身份、角色、资源、状态与 expiry。本地时钟只更新展示，不周期请求列表或写回状态。
- 数量分别表示本页记录数和服务端筛选总数，不再显示待处理或系统有效授权数量。时间范围按创建时间过滤，默认近 24 小时；查看旧记录可选择全部时间，分页不通过客户端状态过滤删行。
- 筛选、翻页、查询和刷新清除旧记录、计数与详情；迟到响应绑定当前查询及管理员身份。加载、成功空结果、403 和其他失败分别展示，错误支持显式只读重试，不泄露原始错误或将失败伪装为零结果。
- 行为从新版页面加载后生效；按同一发行版本切换 Core 与页面，完成或退出旧页面交互并刷新客户端。旧页面不会自动获得新提示及请求隔离；本次不改后端读取、调度或执行，无需因只读展示修复额外排空任务，换版、关闭页面或身份切换不撤销已提交的服务端操作。
- 本次无新增数据库 schema migration，不清理、回填或改写历史授权。升级前保全数据库、适用密钥与配置；回退旧页面会恢复旧状态、统计与错误展示缺陷，既有迁移降级保护及配套恢复要求仍适用。仅交付 R-18，不新增审批流或全量实时有效查询，公开发布不等于生产部署或灾备恢复验收。

## [0.66.0](https://github.com/xiangnan0811/xirang/compare/v0.65.0...v0.66.0) (2026-10-13)


### ✨ Features

* **automation:** add safe history IDs and task log navigation ([#618](https://github.com/xiangnan0811/xirang/issues/618)) ([238ed36](https://github.com/xiangnan0811/xirang/commit/238ed3664e4e9209a67380c94e578d8dcb08cb7d))

### 行为与升级说明

- 自动化执行历史新增管理员安全标识展示与复制，只使用既有安全 DTO。历史 Log/Rule ID 与当前规则名称分开呈现；仅接受正安全整数，trigger_task 的 Task/Run 标识必须成对有效。旧记录缺失目标时明确提示，不反推关联或暴露原始错误、Details、通知正文。
- 复制仅包含当前行固定顺序的有效 ID，不复制名称、时间、完整对象或日志内容，不额外获取数据；剪贴板失败明确提示，无兼容降级或自动重试。重复点击及失效身份的迟到反馈受隔离，但不能撤回已经发出的系统剪贴板写入。
- 有效任务目标链接到真实任务级日志，不定位此次历史 Run、不跳最新运行、不发起任务执行。任务可能已归档或不可用，源历史仍可读；沿用自动化历史 admin-only 及任务日志既有角色/ownership 权限，不扩大读取能力。
- 任务日志首帧以显式 URL 为准，任务链接不会继承旧节点/关键字筛选；保留显式筛选、输入空格及无关 URL 参数。当前列表缺失任务仍按指定 ID 查询，不自动切到其他任务，不把成功空结果解释为删除或无权限。
- 历史读取失败不再伪装成功空数组。普通分页失败保留已读记录与游标，允许明确重试；403/404 清除并封锁当前结果缓存，重试等待或失败不得恢复被拒绝内容。无可读记录的失败及首次读取/重试等待期间禁止空导出和空全屏，真正成功的空结果才展示空态；身份或任务切换后的旧响应不污染当前结果。
- 行为从新版页面加载后生效；按同一发行版本切换 Core 与页面，完成或退出旧页面交互并刷新旧客户端，旧页面不会自动获得新保护。本次不改变后端读取、调度、执行和保留策略，无需因这些只读界面改动额外排空执行中的任务；换版、关闭页面或身份切换不撤销已提交任务、在途服务端操作或已发出的剪贴板写入。
- 本次无新增数据库 schema migration，不回填或改写历史记录，不增加元数据或精确 Run 导航。升级前保全数据库、适用密钥与配置；回退旧页面会恢复旧筛选及错误展示缺陷，既有迁移降级保护与配套恢复要求仍适用。仅交付 R-16 第一阶段，不包含 R-15 完整计划绑定、P3 或生产部署；本地、CI、浏览器和公开发布证据不等于生产升级或灾备恢复验收。

## [0.65.0](https://github.com/xiangnan0811/xirang/compare/v0.64.0...v0.65.0) (2026-10-13)


### ✨ Features

* **config:** add read-only import preview ([#616](https://github.com/xiangnan0811/xirang/issues/616)) ([094ff34](https://github.com/xiangnan0811/xirang/commit/094ff346826d4953540b075c1a79614873f0589e))

### 行为与升级说明

- 配置导入新增管理员只读预览：选择文件后先查看五类配置的预计新建、更新、跳过、拒绝、待执行时校验及禁用数量，明确确认后仍须 fresh TOTP 二次验证和短时导入授权。未启用 TOTP 可查看预览，但不能继续执行。
- 预览与实际导入共用输入及候选判断；预览不写实体、审计或授权记录，不改凭据文件，不读取或解密库内秘密值。请求上限 10 MiB、处理期限 10 秒；失败、取消或超时不返回半份计数，界面仅允许明确重新预览，不自动重放实际导入。
- 同名默认跳过，可切换覆盖并重新预览；系统设置即使在 skip 模式也会写入，预计 updated 不保证值发生变化。覆盖节点仍保留目标密码和内嵌私钥；秘密提示区分文件是否提供与最终处理动作，不代表凭据可用。依赖保留秘密或新分配本地身份的判断单列待验证，不算确定成功。
- 预览只是当前快照，不锁定配置，也不产生绑定执行计划；实际导入重新检查当前状态及完整执行条件，结果可能与预览不同。v2 备份资产仅显示输入数和“未预测”，不承诺本地身份、绑定或写入成功；旧格式附加资产内容不按 v2 处理。默认无秘密导出仍不是完整恢复包。
- 新版 Core 与页面按同一发行版本切换，预览接口从新版 Core 启动后生效，确认及身份隔离从新版页面加载后生效。升级前保全数据库、适用加密密钥与配置，完成或退出旧导入交互，并排空旧 Core 在途配置导入及相关设置运行时转换；旧进程已开始的操作不受新逻辑追溯保护，关闭页面或换版不撤销已提交写入。
- 本次无新增数据库 schema migration，不改写历史配置或既有导入授权、审计、事务与失败补偿合同，旧客户端仍可直接调用实际导入。回退旧版本会失去预览入口和对应界面保护，不撤销已导入配置；既有迁移降级保护、数据库与密钥配套恢复要求仍适用，不能将无新迁移解释为任意旧版本可安全回退。
- 本版本仅交付 R-15 第一阶段轻量预览，不包含完整计划绑定、R-16 或生产部署。提交结果未知时先核对实际节点、密钥与设置，不自动重试；本地、双数据库、真实浏览器和发布验收不等于生产升级或灾备恢复验收。

## [0.64.0](https://github.com/xiangnan0811/xirang/compare/v0.63.0...v0.64.0) (2026-10-12)


### ✨ Features

* **tasks:** add verified batch command retry and loaded result copy ([#614](https://github.com/xiangnan0811/xirang/issues/614)) ([a4757d1](https://github.com/xiangnan0811/xirang/commit/a4757d113ff08837adae6517e2cd6ff9631438fc))

### 行为与升级说明

- 批量命令结果支持复制当前已加载的任务状态与日志；每任务最多包含已加载的 50 条日志，不代表完整执行日志，复制不会额外读取日志或重新执行命令。
- admin/operator 可显式选择来源可验证的失败子集，经专用二次验证、逐节点临时授权及整组确认，创建独立重试子批次；沿用原任务命令与保留策略，不允许客户端替换命令或目标。原 Task 的同一失败运行只能被消费一次，同幂等键只返回同一子身份。
- 仅接受严格已知非零退出或确认尚未启动进程的失败。信号、取消、超时、传输不确定及任一未知历史均不能凭错误文字获得资格；历史批次不回填来源，清理运行历史也不消除永久未知证据。现有自动重试次数与退避不变，普通任务触发不等同于本接口。
- 提交结果未知时不自动重放、不换幂等键，先读取原批次来源链接；无链接时只能由用户明确续交本次请求并重新验证。关闭页面不取消已提交操作，未知期间保留临时原批次以便核对。原/子结果的日志、复制与清理独立，viewer 保持只读。
- 本次包含 SQLite/PostgreSQL 迁移 93，保存不可变来源摘要、唯一重试边及永久运行证据，不增长期命令正文副本。升级前保全数据库、适用加密密钥与配置，停止并排空旧 Core、scheduler、executor 及相关 worker/清理操作，前后端与执行组件按同一发行版本切换；禁止混用缺少 Evidence writer 的旧二进制。SQLite 须离线备份，PostgreSQL 须手动 stop/drain 后保全一致数据。
- 新资格、原子运行证据及界面保护仅作用于新版处理的操作，不追溯撤销旧进程已开始的远端命令。只要存在 v1 批次或运行证据，迁移降级即被拒绝；不得删证据、改版本号或仅换旧镜像绕过。需要回退时使用升级前配套数据库、密钥与匹配旧二进制做隔离恢复，并人工核对升级后已发生的远端副作用，恢复数据库不能撤销这些副作用。
- 本版本交付 R-13 结果复制与显式命令重试，不包含 R-15。双数据库、竞争、真实 SSH/browser 和发布检查不等于生产部署或灾备恢复已验收。


## [0.63.0](https://github.com/xiangnan0811/xirang/compare/v0.62.1...v0.63.0) (2026-10-11)


### ✨ Features

* **auth:** manage personal recovery codes ([#612](https://github.com/xiangnan0811/xirang/issues/612)) ([c02dfac](https://github.com/xiangnan0811/xirang/commit/c02dfacdeab5197dcd34b68a61d68bbc616879d1))

### 行为与升级说明

- 账户安全页新增本人恢复码剩余数量、手动刷新与安全重生成。admin、operator、viewer 仅能管理自己；未启用 TOTP 不显示为零，查询失败保持错误状态，不读取或重新展示已有恢复码。
- 专用重生成接口要求当前验证器验证码并沿用登录限流，恢复码不能代替此次验证码，不复用 step-up proof。单次无自动重试事务在用户锁内重新检查会话到期、撤销、身份与原始库存，以 CAS 原子替换八个恢复码；只保存加密 bcrypt 哈希，提交成功才返回明文，不换发会话或更改 TOTP 密钥。
- 新码使全部旧码失效，仅在本次界面内存展示并提供显式复制。关闭、卸载、注销、角色或身份代次变化会清除秘密，迟到请求与复制结果不能恢复内容；复制到用户保存位置的内容不由系统擦除。
- 网络、存储或提交结果不明确时不自动重放，不保证旧码仍有效。完整风险提示在关闭对话框及数量刷新加载、失败、成功后仍保留；数量不能证明某批码有效，确认仍持有验证器后必须再次明确生成并保存。
- 新版 Core 与页面按同一发行版本切换；升级前保全数据库、适用加密密钥与配置，完成或退出旧登录/账户安全交互并排空旧 Core 在途认证请求。新锁边界、局部安全日志与界面保护仅约束新版操作，不追溯撤销已提交消费或替换。
- 本次无新增数据库 schema migration，不自动重生成或恢复历史库存。回退旧版会移除本人管理入口及对应新保护，不恢复已消费或已替换的旧码，也不能重新查看未收到的新码；既有迁移降级保护和恢复限制仍适用。
- 仅交付 R-19 本人管理，不包含管理员代办、他人账户恢复，也不解决验证器与全部恢复码同时丢失。SQLite/PostgreSQL 竞争、失败边界及真实浏览器验收不等于生产部署或灾备恢复验收。

## [0.62.1](https://github.com/xiangnan0811/xirang/compare/v0.62.0...v0.62.1) (2026-10-11)


### 🐛 Bug Fixes

* **auth:** improve recovery code login discovery and normalization ([#610](https://github.com/xiangnan0811/xirang/issues/610)) ([87b0fa8](https://github.com/xiangnan0811/xirang/commit/87b0fa81125cc3024afd5c6955a4a843f5ce04ff))

### 行为与升级说明

- 登录二次验证提供明确的验证器／恢复码切换入口和中英文说明。切换清空已输入内容与错误并恢复焦点；恢复码模式允许字母数字及完整粘贴，不对共享输入新增六位或八位硬限制。
- 恢复码比较前去除首尾空白，仅将 ASCII 小写字母转换为大写；不移除内部空格、不替换 Unicode 相似字符、不改写已有 bcrypt 哈希或历史明文。复用原 pending login token 与 `/api/v1/auth/2fa/login`，保留 TOTP 优先验证、加密库存 CAS、一次性消费、事务回滚及限流。
- 验证在途禁止重复提交、模式切换及返回；卸载后的迟到结果不得安装身份。401 统一提示验证码错误或登录步骤失效，可检查后重试或返回重新登录；不自动重放请求，不保证网络失败后恢复码仍未消费，输入与 pending 不写入浏览器持久存储。
- 前后端按同一发行版本切换；大小写容忍从新版 Core 处理恢复码请求时生效，交互保护从新版页面加载后生效。升级前保全数据库、适用密钥与配置，完成或明确退出旧登录交互并排空旧 Core 在途认证请求；旧页面不会自动获得新保护，换版不撤销已提交的恢复码消费。
- 本次无新增数据库 schema migration，不重置或重新生成恢复码。既有迁移的降级保护与恢复限制仍适用；回退旧版会恢复大小写敏感和旧交互缺陷，不恢复已消费恢复码。仅交付 R-10，不包含 R-19 本人恢复码管理、管理员账户恢复或其余 P2/P3；公开发布及本地/CI 验收不等于生产部署或灾备恢复验收。

## [0.62.0](https://github.com/xiangnan0811/xirang/compare/v0.61.1...v0.62.0) (2026-10-10)


### ✨ Features

* **credentials:** 支持应用凭据引用策略反查 ([#608](https://github.com/xiangnan0811/xirang/issues/608)) ([76592b6](https://github.com/xiangnan0811/xirang/commit/76592b68d3efa30b30dcc1d6b87680767fa8a5df))

### 行为与升级说明

- 管理员可从应用凭据的引用数量（包括零）打开只读策略列表，按每页 20 条查看名称与 ID，并通过 `/app/policies?policyId=<id>` 精确定位。定位暂时旁路但保留原搜索词，退出定位后恢复；不会自动打开编辑器或执行写操作。
- 新增 `GET /api/v1/app-credentials/:id/references`，沿用 `app_credentials:read` 权限，仅 admin 可读；operator/viewer 的已有策略读权限不变。查询仅投影安全 ID/名称，不读取密码、完整策略、hook 或连接配置；非法 ID/分页、资源不存在与数据库失败分别处理，不把错误显示为零引用。
- 引用列表支持显式刷新、失败重试、404 与分页期间引用缩减。每次重开或切换凭据从第一页重新读取，关闭、身份变化及过期请求不恢复旧内容；策略定位只采用当前身份成功读取的库存。编辑密码始终提示会影响引用策略，留空保留原密码。
- 凭据 List/Get 计数失败返回安全错误；Update 在保存和关联 hook 清理的同一事务内取得响应计数，计数失败回滚。引用是读取时观察值，不是持续快照、更新锁或删除许可；DELETE 仍重新检查已提交引用，不新增数据库外键或所有策略写入的全局并发围栏，不宣称消除既有 count/delete 微窗口。
- 前后端应按同一发行版本切换；新接口和事务错误处理从新版 Core 启动后生效，交互与身份隔离从新版页面加载后生效。升级前保全数据库、适用密钥和配置，完成或明确退出旧页面交互并排空旧 Core 的在途凭据更新/删除请求；关闭页面或换版不撤销服务器已提交操作，旧进程中的操作不受新逻辑追溯保护。
- 本次无新增数据库 schema migration，不改写历史引用或自动执行备份。既有迁移的使用后降级保护和恢复限制仍适用；回退旧版会移除引用反查并恢复旧计数错误、旧页结果复用和定位身份缺陷，不回滚已提交的凭据/策略修改。仅交付 R-08，不关闭其余 P2/P3；公开发布及本地/CI 验收不等于生产部署或灾备恢复验收。

## [0.61.1](https://github.com/xiangnan0811/xirang/compare/v0.61.0...v0.61.1) (2026-10-10)


### 🐛 Bug Fixes

* **web:** 为恢复空态提供安全导航入口 ([#606](https://github.com/xiangnan0811/xirang/issues/606)) ([f320141](https://github.com/xiangnan0811/xirang/commit/f320141e5fd1b1b0cdd16a05b5fe285d20982a3a))

### 行为与升级说明

- 恢复页未选择恢复点时提供中英文下一步说明和备份概览入口；当前页面没有可信的功能可用性信息，因此使用概览优先回退，不将入口存在解释为恢复已启用或数据可恢复。
- 合法任务上下文沿既有路由构造器保留；admin/operator 可进入对应任务的数据工作台，viewer、未知角色及身份切换期间不再提供该任务数据链接。已有恢复点元数据、plan/job 向导和非法参数安全回退保持原行为，不扩展 repositoryId 查询协议。
- 新行为在加载新版页面后生效，不增加能力探测，不自动创建恢复计划或启动任务，也不改变后端权限、step-up、grant 或显式确认。升级前完成或明确退出旧页面交互，再加载新版页面；换版不取消服务端已提交操作，旧页面不会自动获得新导流行为。
- 本次无新增数据库 schema migration，前后端按同一发行版本切换，保全数据库、适用密钥与配置；既有迁移的使用后降级保护与恢复限制仍适用。回退旧页面会恢复空态缺少下一步及 viewer 任务链接指向受限数据页的问题，不回滚已提交的恢复操作或改写已有 plan/job。
- 本次仅交付 R-07。真实本地验收覆盖功能关闭环境、三角色导航与无自动恢复请求，不代表恢复执行成功、生产部署或灾备恢复已验收；其余 P2/P3 和管理员账户恢复政策不在本版本范围。

## [0.61.0](https://github.com/xiangnan0811/xirang/compare/v0.60.0...v0.61.0) (2026-10-10)


### ✨ Features

* **web:** 支持从告警快速创建静默规则 ([#604](https://github.com/xiangnan0811/xirang/issues/604)) ([5b57962](https://github.com/xiangnan0811/xirang/commit/5b579627256fc2011e887896d594984dccb06709))

### 行为与升级说明

- 管理员可从通知页进入通知渠道、静音规则与升级策略，并从告警卡片或列表创建固定节点、固定类别的快捷静音。仅支持已核实的十类节点来源及数字实例后缀；平台、未知、退役和关联 SLO 来源只显示限制说明，不会退化为跨节点或空类别通配规则。
- 快捷表单先核对节点，默认一小时，复用设置页本地时间及 1/4/24 小时预设；固定范围不允许修改为全局，标签为空。静音只影响匹配通知，不确认或解决既有告警、不撤回已发送消息。设置页普通模式保留显式通配能力，创建失败保留草稿，由用户决定重试。
- 新版页面加载后启用身份代次隔离、设置列表失败/重试反馈与串行结束规则；关闭、卸载、降权或切换身份不会应用旧响应。已发送创建或结束请求可能已在服务端提交，关闭窗口不表示撤销，不自动重放未知结果。升级时完成或明确终止旧页面交互，再重新加载新版页面；旧页面中的在途操作不受新前端防线追溯保护。
- 本次无新增数据库 schema migration，不改变静音 API、后端 matcher、通知投递或现存告警状态。前后端按同一发行版本切换，升级前保全数据库、适用密钥与配置；既有迁移 92 的使用后降级保护及历史恢复限制仍适用。回退旧前端会移除快捷入口并恢复旧异步反馈缺陷，不撤销已保存规则；可在规则设置中核对或结束规则。
- 本次仅交付 R-06，不关闭其余 P2/P3，不扩展平台 cron 精确静音能力；本地 SQLite UI/API 与既有后端行为回归不代表新增 PostgreSQL 并发语义验收。公开版本和镜像发布不等于生产部署或生产恢复验收。

## [0.60.0](https://github.com/xiangnan0811/xirang/compare/v0.59.1...v0.60.0) (2026-10-09)


### ✨ Features

* **backup:** track cron job state and durable health alerts ([#602](https://github.com/xiangnan0811/xirang/issues/602)) ([242e60b](https://github.com/xiangnan0811/xirang/commit/242e60bf346362682b46856f5168fdb0bf499d9d))

### 行为与升级说明

- cron 数据库备份新增持久作业记录：最近尝试、最近成功、失败及未取得完成记录的中断状态与产物对观察分开展示。旧成功不会掩盖新失败，Web SQLite 快照及 PostgreSQL Web 501 边界不变；手动执行 `backup-db.sh` 不伪装为 cron 作业。
- All-in-One 使用新运行器与独立私有目录 `CRON_DB_BACKUP_STATE_DIR=/backup/.cron-db-state`；其他部署默认未接入。该目录须持久挂载且支持本机 Linux flock、原子 rename 和 fsync，不能放入产物清理范围或当作多机分布式锁。Core、cron 与脚本须同版本切换，目录由相同非 root 身份访问；前端须重新加载。
- 升级前保全一致性数据库、全部适用加密密钥、配置、备份产物及私有状态目录，停止旧 cron 接收新作业并完成或明确终止在跑备份，排空旧 Core/通知 worker 后再升级。新状态从新运行器执行时产生，不从已有产物补造历史，也不撤销已完成的备份；未知结果须核对实际状态与日志。
- 新增双引擎迁移 92，保存持久告警游标与永久使用标记，并扩展 PostgreSQL 告警错误码容量。首次注册使用或存在超过旧容量的错误码后拒绝降级；不要删游标/标记或单独回退状态文件绕过保护。恢复必须配套保留数据库、源身份及 revision，按既有停机恢复流程在隔离副本验证；回退旧程序会丢失新观察/告警能力，不等于安全回滚。
- 同一持续故障只产生一个告警周期，人工解决不因下一次轮询重开；只有最新新鲜成功才能恢复，新故障再开启新周期。已提交待投递告警由既有 RetryWorker 重启续发，不保证网络 exactly-once；Core 停机或无法取得可信状态锁时不能实时通知，仍需外部监控。
- 脚本零退出及合法 receipt 表示脚本完成，不等于完整灾备可恢复。Rename 成功后最后一次目录 fsync 失败时，运行器会报告 `state_publish_failed` 并非零退出，但后续仍可能读到 success；可见记录不能反推原运行器最后一次持久化确认成功。继续独立执行 SHA256、完整性检查和 SQLite/PostgreSQL 隔离恢复演练。
- 本次仅交付 R-09 第二阶段，不包含其他 P2/P3、网页执行 cron 或生产部署。公开版本、镜像及隔离验收不能替代生产恢复验收。

## [0.59.1](https://github.com/xiangnan0811/xirang/compare/v0.59.0...v0.59.1) (2026-10-09)


### 🐛 Bug Fixes

* **ssh:** validate candidate connections before rotating keys ([#600](https://github.com/xiangnan0811/xirang/issues/600)) ([1c1b56a](https://github.com/xiangnan0811/xirang/commit/1c1b56a85f013182d9ac278ee3aad3f16db364c1))

### 行为与升级说明

- SSH 密钥轮换改为先验证候选、后保存：管理员显式预览并确认后，服务端验证完整关联节点库存（包括离线、归档节点），全部通过并在短事务中重新核对配置及会话后才替换。任一验证失败不替换；零关联节点只检查候选及使用范围，不声称完成 SSH 验证。普通密钥编辑仍可离线修复，不强制连接预验证。
- 轮换始终严格、只读校验已有 `known_hosts`，全局关闭严格校验或开启自动接受均不能豁免。请先人工部署候选公钥，并通过现有节点测试/信任流程核对主机；向导不部署公钥、不修改主机信任。同步请求最多 256 个节点、4 个并发连接，超限、范围拒绝、超时、配置冲突或锁忙均不能部分通过后保存。
- 保存结果未知时清除候选并提示核对实际已保存公钥指纹，不保证旧键仍在、不自动重放。关闭会中止尚未提交的验证，但不能撤销已提交事务；成功后不再追加保存后测试或失败子集复测。历史私钥摘要字段及作用域、用户名、禁用状态、精确到期时间保持原有语义。
- 前后端须同版本切换并重新加载页面；新边界从新版 Core 接收轮换请求及新版向导加载时生效。升级前保全数据库、全部适用加密密钥、配置与 `known_hosts`，停止接收新的轮换请求，完成或明确终止旧向导操作并排空旧 Core；旧页面的先保存后测试流程不会被新接口追溯保护，进程切换也不撤销已提交的替换。
- 本次无新增数据库 schema migration，不改写已有密钥、节点或任务。回退旧版会恢复先保存后验证及其并发/结果边界缺陷；既有不可逆迁移与恢复限制仍适用。仅交付 R-05 第二阶段，不包含 R-09、其余 P2/P3 或远端自动部署/撤销；公开版本、镜像及隔离验收不表示生产已部署。
- 后端 `golang.org/x/net` 从 v0.59.0 更新至 v0.60.0，修复漏洞扫描发现的 HTTP/2 安全问题；须重新构建 Core，回退旧依赖会恢复已知风险。不扩大为其他依赖升级或降低扫描门槛。
- Go 从 1.27.1 升级到 1.27.2，修复标准库安全漏洞；Core、Worker 与 supercronic 须同源重建，Worker 工具链指纹随之改变，须重新生成匹配架构的闭包、签名运行包和证明，不能复用旧产物。Core 将镜像中的 TIFF 4.7.1-r0 替换为直接锁定的 4.7.2-r0，修复 CVE-2026-4775；回退旧镜像会恢复旧工具链、旧依赖及已知风险，不降低扫描门槛。

## [0.59.0](https://github.com/xiangnan0811/xirang/compare/v0.58.2...v0.59.0) (2026-10-08)


### ✨ Features

* **config:** restore imported credential relationships by name ([#598](https://github.com/xiangnan0811/xirang/issues/598)) ([7700d87](https://github.com/xiangnan0811/xirang/commit/7700d8722935cd0e1a6dce622903a4de393eea6f))

## [0.58.2](https://github.com/xiangnan0811/xirang/compare/v0.58.1...v0.58.2) (2026-10-08)


### 🐛 Bug Fixes

* **lifecycle:** close P1 lifecycle safety and UX gaps ([#596](https://github.com/xiangnan0811/xirang/issues/596)) ([e2519b3](https://github.com/xiangnan0811/xirang/commit/e2519b376d879792b77fcc34e42d142863fd4a0c))

### 行为与升级说明

- 本次完成生命周期体验审计的 P1 批次：静音窗口按本地时间及实际 UTC offset 编辑，预设保留真实时刻；终端连接结束后保留输出和安全状态，只能由用户显式建立新 SSH 会话，不自动重连或重复弹出验证。重连不恢复旧 PTY，也不自动重放终端命令。
- 敏感操作在执行前说明 TOTP 前提及适用授权。启用 TOTP 成功后先安装替换主会话，再一次性展示恢复码；替换令牌保留原会话 JTI 和到期时间，不延长寿命、不授予 step-up。网络结果不确定或会话安装失败时不自动重试激活；本次未收到或被清理的恢复码不能从该响应找回，需使用验证器重新登录。其他标签页的旧会话按版本失效，不广播恢复码。
- 注销入口只撤销经签名验证的自身会话：TOTP 激活已提交但替换响应未返回时，旧版本主令牌仍可注销同一 JTI，使迟到的替换令牌不可用；这不是恢复旧令牌业务权限，其他接口仍要求当前账户版本与角色。过期、伪造或非主用途令牌不能用于该入口，重复注销不延长会话寿命。
- 密钥候选预览仅解析私钥并返回公钥及标准 SSH 指纹，完整请求体限制为 1 MiB，不访问远端或保存候选。历史 `fingerprint` 字段继续表示私钥文本摘要，导出字段和值保持兼容。轮换不自动部署远端公钥、不启用禁用密钥；提交前重新读取键，保留范围、禁用状态及原始过期时刻，但不提供并发原子预验证。保存成功不等于节点可用；失败或未知节点的复测不再次替换密钥。
- 配置导入按实际创建、更新、跳过及拒绝记录反馈结果。旧文件的非空数字节点作用域不能证明跨库映射：新键清除未验证范围并禁用，覆盖已有键则拒绝整条并保留原记录。无秘密的新密钥结构保持禁用；补私钥后仍须复核范围、手动启用、重新绑定节点并验证。来源摘要不可信，私钥必须解析并重算；任务依赖图在写入前完整校验，非法依赖不留下半成品任务。未新增跨实例名称关联格式，默认无秘密导出不是完整恢复包。
- Web 自备份明确区分加载、空、失败及不支持；仅创建 SQLite 数据库快照，不包含外部配置、适用加密密钥、known_hosts 或远端 Provider 数据。独立的 cron 观察接口按 `CRON_DB_BACKUP_DIR` 的 SQLite/PostgreSQL 完整产物对和 mtime 推断新鲜度，默认阈值 26 小时，可通过 `CRON_DB_BACKUP_MAX_AGE_HOURS` 配置。All-in-One 默认观察 `/backup/db`；其他部署默认未配置。该观察不证明 cron 已执行成功、不重新计算整库校验、不证明可恢复，不能代替 SHA256、完整性检查及隔离恢复演练。
- 前后端须同版本切换并重新加载页面；新行为分别从新版 Core 处理请求及新版页面加载时生效。升级前保全一致性数据库、全部适用加密密钥、配置及独立备份副本，停止接收新的敏感操作，完成或明确终止旧终端、激活、轮换、导入及备份交互，再排空并停止旧 Core。替换进程或丢弃迟到响应不撤销已提交的任务或远端操作；未知结果须读取事实后人工协调，不直接重复提交。
- 本次无新增数据库 schema migration，不重写既有任务、备份产物或恢复码，不恢复已删除数据；既有不可逆迁移和恢复限制仍适用。回退旧版会重新引入时间、身份生命周期、导入及反馈缺陷，不能将无新增迁移当作安全降级证明。公开版本、镜像及本地隔离验收不代表生产已部署或生产恢复已验收。
- 构建依赖 `source-map-js` 从 1.2.1 锁定至兼容补丁 1.2.2，修复 GHSA-68fv-2mgg-jv7q。须用更新后的锁文件重新构建前端及镜像；回退旧锁文件会恢复该已知风险。未扩大为其他依赖升级或降低漏洞扫描门槛。
- All-in-One 的 `tzdata` 从软件源已移除的 `2026d-r0` 精确锁定到 `2026e-r0`，恢复镜像构建并更新容器时区数据；须重新构建 Core 镜像。默认 `TZ=Asia/Shanghai` 不变，受 IANA 规则更新影响的地区应复核本地计划时间；不重写已保存的 UTC 时刻。Worker 没有独立 tzdata 锁定，本次不改变其工具链 inventory；回退旧镜像也会回退时区数据。

## [0.58.1](https://github.com/xiangnan0811/xirang/compare/v0.58.0...v0.58.1) (2026-10-05)


### 🐛 Bug Fixes

* **web:** unify permission entry points and remove legacy users page ([#594](https://github.com/xiangnan0811/xirang/issues/594)) ([affca30](https://github.com/xiangnan0811/xirang/commit/affca305f0518aacd635725727ef764e5f738472))

## [0.58.0](https://github.com/xiangnan0811/xirang/compare/v0.57.6...v0.58.0) (2026-10-04)


### ✨ Features

* **automation:** add safe execution history ([#592](https://github.com/xiangnan0811/xirang/issues/592)) ([f53b67b](https://github.com/xiangnan0811/xirang/commit/f53b67b11b61de462bd30c43e700596249e7e3e1))
* **web:** display report recovery objectives ([#591](https://github.com/xiangnan0811/xirang/issues/591)) ([63db4c8](https://github.com/xiangnan0811/xirang/commit/63db4c8dcbf54696cdfc57a8ed97a712e07a1079))


### 🐛 Bug Fixes

* **web:** close audited accessibility gaps ([#588](https://github.com/xiangnan0811/xirang/issues/588)) ([bad12b3](https://github.com/xiangnan0811/xirang/commit/bad12b3fce471d4dca5593ac26c0457055db9cba))

## [0.57.6](https://github.com/xiangnan0811/xirang/compare/v0.57.5...v0.57.6) (2026-10-04)


### 行为与升级说明

- 通知页未解决告警统计区分真实零值、加载、错误与不可用；刷新、告警操作及身份变化立即隐藏旧数值，仅当前请求代次可更新页面，加载失败可单独重试。该行为从新版页面加载后生效，不改变通知铃轮询、后端计数授权、投递统计或失败任务摘要；取消或忽略旧响应不撤销服务端操作。
- 本次无 schema migration，不修改在途任务或恢复生产逻辑。恢复计划并发测试补齐取消后的 worker 完成等待，避免 Fatal 后先销毁 fixture；这不代表已定位或解决 #579 最初的 `recovery plan is unavailable`。回退前端会恢复统计错误时误显零值及旧响应覆盖的风险，既有迁移与恢复限制不变。
- 已补齐 v0.57.4 公开 Release 中原有的三条行为与升级说明，保留原摘要、链接与 tag；不重新发布镜像，也不代表生产部署或现场恢复已验收。

### 🐛 Bug Fixes

* **notifications:** guard alert counts by request generation ([#586](https://github.com/xiangnan0811/xirang/issues/586)) ([4f347d4](https://github.com/xiangnan0811/xirang/commit/4f347d4fbb5faf2587365c44064136f0b82a58e2))

## [0.57.5](https://github.com/xiangnan0811/xirang/compare/v0.57.4...v0.57.5) (2026-10-03)

### 行为与升级说明

- 通知页的 24h 失败任务数改为服务端 UTC `[now-24h, now)` 内、按 `finished_at` 完成的现存失败 TaskRun 去重任务数；后续成功不抵消窗口内失败。只统计仍保留的执行历史，清理或显式删除历史可能减少数字，不恢复缺失历史，也不保证永久审计完整性。
- admin／viewer 查看全局合格历史（包括 legacy snapshot 0）；operator 仅统计运行时节点快照与当前 owned 节点相交且快照大于 0 的历史。任务迁移不转移旧运行的历史授权，不同用户数字不可相加。既有 POST 任务统计仍按当前 Task 节点授权。
- 无新增数据库 schema migration，不修改历史记录、保留策略或显式删除流程。新摘要从新版 Core 接收请求时生效；新版页面加载后区分真实零值、加载、错误与不可用，并隔离刷新、认证变化和迟到响应。忽略迟到响应不表示撤销已经发生的网络投递或服务端操作。
- 前后端应同版本部署；新版前端遇旧后端 404 显示错误并允许重试，不回退旧计数。升级前按既有流程保全数据库与适用加密密钥；本补丁不改变执行器或在途任务，无额外任务排空要求，旧进程已开始的执行及清理仍受既有规则约束。回退旧版会恢复按当前 Task.status 计数的缺陷；无迁移不解除既有版本的不可逆迁移及恢复限制。
- 本次仅交付 S02，不宣称关闭 S01、K01/#579 或 D01；测试与公开镜像发布不等于生产已升级或现场恢复已验收。


### 🐛 Bug Fixes

* **notifications:** count retained task failures with snapshot authorization ([#584](https://github.com/xiangnan0811/xirang/issues/584)) ([b333b65](https://github.com/xiangnan0811/xirang/commit/b333b65840860d85bf139bf0f1da9c7c63dc80c1))

## [0.57.4](https://github.com/xiangnan0811/xirang/compare/v0.57.3...v0.57.4) (2026-10-03)
### 行为与升级说明

- 自动 TaskRun 历史清理保留任何仍被 RecoveryPoint 的 `producing_task_run_id` 引用的执行记录及其任务日志、告警关联，不受恢复点状态、保留期限或 hold 状态影响；无引用历史仍按原规则回收。即使恢复点已 expired／retired，只要引用仍在，生产者历史也可能长期保留。本次不新增释放引用机制，不改变显式 Task／Node／批量删除语义。
- 没有新增 schema migration，也不修改既有外键和不可逆迁移。升级前保全一致性数据库、全部适用加密密钥和独立备份副本，停止并排空旧 Core 的历史清理及其它在途操作；保护从新版 Core 的清理轮开始生效，替换进程不会撤销旧清理轮已经提交的删除。可选 Worker 与 Core 保持同源版本。
- 本补丁只防止后续自动清理破坏生产者引用，不回填已有 NULL producer、不恢复已删执行历史，也不以 lineage 回退绕过消费者校验。回退旧版会重新引入该清理缺陷；本地双引擎及替身 Provider 边界验收不代表正式镜像发布、生产部署、真实远端删除或现场恢复已验收。



### 🐛 Bug Fixes

* **backend:** preserve recovery point producer history ([#582](https://github.com/xiangnan0811/xirang/issues/582)) ([85bebba](https://github.com/xiangnan0811/xirang/commit/85bebba30d7f4a4fe70daf58deda08bd58f93962))

## [0.57.3](https://github.com/xiangnan0811/xirang/compare/v0.57.2...v0.57.3) (2026-10-02)


### 🐛 Bug Fixes

* **core:** 修复 Foundation 配置读取与通知投递统计 ([#580](https://github.com/xiangnan0811/xirang/issues/580)) ([4f97cce](https://github.com/xiangnan0811/xirang/commit/4f97cce38fd8753d785ad5ee6ad0eefb04fb4f45))

### 行为与升级说明

- Foundation 旧式配置读取器改为读取全部注册键的实际有效值，再执行完整校验；合法的短租约／Search／Processing 时限组合不再因遗漏 Search 值而被默认值误拒绝。保留 DB → 环境 → 默认优先级、既有缓存及读取错误回退，不增加 mutation gate 等待，也不把逐项读取承诺为原子快照。已保存的相关数据库覆盖值会在新版 Core 读取配置时参与完整校验；升级前核对跨字段时限与并发约束，不能靠遗漏值绕过校验。
- 通知投递总量与逐通道统计统一排除父告警 `delivery_reason=feature_retired` 的非成功投递；历史 `sent`（含 `sent_at=NULL`）仍保留。只含退役封存的通道不再误报零成功率，普通失败、NULL／空 reason、既有孤立记录可见性及 operator 节点归属限制不变；不修改告警、attempt 或投递历史。
- 统计请求失败不再返回伪造的全零成功。切换窗口、刷新或重试先隐藏旧数字，失败显示错误并允许重试；只接受当前请求代次的结果，A→B→A 会重新请求 A。顶部 24h 统计失败时显示未知而非成功零值；迟到请求只失去提交资格，不代表网络请求被取消。
- All-in-One 镜像直接锁定 `pcre2=10.49-r0`，替换固定 Nginx 基础镜像中的 `10.47-r0`，修复 CVE-2026-103111、CVE-2026-86145、CVE-2026-89157、CVE-2026-89161。需拉取新版镜像并重建 Core 容器，不能只更新应用文件；回退旧镜像会恢复旧依赖及上述漏洞。保留双架构构建、扫描和 readiness 门禁，不降低漏洞阈值或增加忽略项。
- 本补丁没有新增 schema migration，不改变既有不可逆迁移和降级下限。升级前保全一致性数据库、全部适用加密密钥和独立备份副本，停止新任务并排空旧 Core／调度器／执行器／通知 worker 的在途操作；换版不会取消已经提交的任务或网络投递。新配置读取与统计逻辑在新版 Core 生效，前端状态修复在加载新版页面后生效，请更新后刷新页面；可选 Worker 与 Core 保持同源版本。
- 回退会重新引入合法配置误拒绝、退役投递误计失败和旧窗口数字错配，不能通过修改历史迁移、删除投递或绕过配置校验补救。沿用既有数据库恢复边界；本地双数据库、HTTP 与浏览器验收不代表生产部署、远端 Provider 备份或现场恢复已验收。

## [0.57.2](https://github.com/xiangnan0811/xirang/compare/v0.57.1...v0.57.2) (2026-10-01)


### 🐛 Bug Fixes

* **core:** 修复紧急备份准入、动态保留和终端授权生命周期 ([#577](https://github.com/xiangnan0811/xirang/issues/577)) ([6d3986c](https://github.com/xiangnan0811/xirang/commit/6d3986c538c559f2a628b053fbcae19e77221b70))

### 行为与升级说明

- 紧急备份沿用普通手动任务的 `tasks:trigger`、节点归属、`task.manual_trigger` step-up 与逐 Task ID 的 `task_command` 临时授权；空任务也须二次验证，整组授权通过前不触发任何任务。响应 `task_ids` 返回成功提交的 Task ID，而非 Run ID；业务部分失败明确显示并脱敏。
- 本地存储告警使用数据库优先的 Settings 阈值。任务执行与流量历史清理每轮读取 DB → 环境 → 默认保留天数并固定本轮 cutoff；读取失败或非法值跳过删除，`0` 禁用，一小时成功清理节流及执行记录引用保护不变。升级前核对已保存的数据库保留值：它们现在会生效，较短值可能在下一轮清理旧数据；扩大窗口不能恢复已删除历史。
- 终端在建立每次新 WebSocket 前取得不持久化、不复用缓存的 proof；初连后的临时授权与一次续接共享同次 proof，普通断线自动重连须重新验证。页面离开或会话变化后不继续旧紧急备份授权链，迟到的失败不再弹出旧操作的 OTP。
- 本版本没有新增 schema migration，不改变既有不可逆迁移与降级下限。升级前保全一致性数据库、全部适用加密密钥及独立备份副本，停止新任务并排空旧 Core／调度器／执行器中的在途操作；替换进程不会原子撤销已经提交的任务或中断旧清理轮。新逻辑在新版 Core 与前端生效，更新后刷新页面并重新建立终端；可选 Worker 与 Core 保持同源版本。
- 回退会重新引入紧急备份准入缺口、错误 ID、Settings 消费缺失与终端 proof 复用，不能作为安全补救。沿用此前版本的数据库恢复与降级限制；本地双引擎及替身边界 smoke 不代表真实远端备份、生产部署或现场恢复已验收。

## [0.57.1](https://github.com/xiangnan0811/xirang/compare/v0.57.0...v0.57.1) (2026-09-30)


### 🐛 Bug Fixes

* **deploy:** 前移 Core 与 Worker OpenSSL 包锁定 ([#571](https://github.com/xiangnan0811/xirang/issues/571)) ([1a12810](https://github.com/xiangnan0811/xirang/commit/1a128103e3f10ffab5d537b5bee29039142518ad))

### 行为与升级说明

- 修复 Alpine 软件源移除旧包后 Core/Worker 镜像无法重建的问题：将共享 `libcrypto3` / `libssl3` 精确锁定前移至 `3.5.9-r0`，同步生产工具链 inventory 和安装合同，不降级、不移除版本锁定或跳过漏洞扫描。
- 本补丁没有新增 schema migration，不改变此前节点监控退役与服务监控退役各自的删除/封存边界。从旧版本跨越这些迁移升级时，仍须执行 v0.56.0 / v0.57.0 的排空、整库备份、密钥保全和不可逆降级要求。
- 新依赖只在重建并启动的新镜像中生效。Core 与可选本地 Worker 必须使用同源新构建，按新工具链指纹重新生成架构匹配的运行时闭包及签名运行包；升级前停止新任务并排空在途操作，不依赖替换镜像取消已开始的处理。
- 回退不得绕过既有数据库版本下限；旧源码重新构建仍可能因旧包已从软件源移除而失败。已发布标签保持不变，修复通过新补丁版本交付；正式镜像发布、生产部署和现场恢复验收分别确认。

## [0.57.0](https://github.com/xiangnan0811/xirang/compare/v0.56.0...v0.57.0) (2026-09-30)


### ✨ Features

* **core:** 移除服务监控并保全备份恢复 ([#568](https://github.com/xiangnan0811/xirang/issues/568)) ([c00f4eb](https://github.com/xiangnan0811/xirang/commit/c00f4eb0d87e9b1a1615ab2dd851acb1de7bb69a))

### 行为与升级说明

- 移除 HTTP/TCP 服务监控管理页、公开状态页、专属 API 与周期探测。旧 `/app/service-monitors`、`/status` 显示未找到页；六个旧 API method/path 返回 404。备份概览、数据、恢复、任务告警以及 `/healthz`、`/readyz`、`/metrics` 保留。
- 新增独立不可逆迁移 `000091_service_monitor_retirement`，只删除 `service_uptime_samples` 和 `service_monitors`。已发布的 `000090_backup_focus_retirement` 及其节点监控/日志/看板删除边界保持不变；服务监控不属于该历史迁移的删除范围。
- 本次仅将精确匹配 `^XR-SERVICE-DOWN-[0-9]+$` 的告警封存为 `unknown` / `feature_retired`，包括监控已删除的孤立告警；保留告警行、已发送投递、attempt 和升级历史，未发送投递停止自动/手动重试与升级。其它任务、恢复、到期及快照差异来源不受影响。
- 升级前 STOP 并排空全部旧 Core、scheduler、executor、collector 和 notification worker，禁止旧 prober 与新库混跑。保全一致性整库备份、`DATA_ENCRYPTION_KEY`、适用历史密钥及独立备份树，并先使用匹配旧二进制、配置及密钥做隔离实际恢复验证；SQLite 离线操作，PostgreSQL 手动 stop/drain 全部 writer。新版迁移完成后才启动新版 worker；可选 Worker 与 Core 保持版本一致。
- 本次 down 和低于新版本下限的元数据写入均被拒绝，即使空库也不能原地降级；原有版本保护器保留。需要回退时仅恢复本次升级前的完整数据库并配套旧二进制、配置与密钥，不能只替换旧镜像、重建空表、Force dirty 或删除保护器。
- 新行为只在新版进程生效；旧进程中已开始的探测/投递必须在升级前排空，不能依赖迁移取消在途网络操作。本地验收包含 SQLite/PostgreSQL 整库备份恢复，以及 SQLite 恢复副本的真实服务启动与页面/API 检查；不代表远端 Provider 文件恢复或生产部署已经验收。

## [0.56.0](https://github.com/xiangnan0811/xirang/compare/v0.55.26...v0.56.0) (2026-09-29)


### ✨ Features

* **core:** 收敛备份职责并退役节点监控与看板 ([#566](https://github.com/xiangnan0811/xirang/issues/566)) ([ea78db7](https://github.com/xiangnan0811/xirang/commit/ea78db7d95b321f196fe6782b8ace992681fe1c3))

### 行为与升级说明

- 息壤收敛为备份、恢复与内容浏览工具：任务页保留历史成功率、采样吞吐量及运行时长统计；可配置看板、周期 SSH/资源探测和节点系统日志的页面、API、采集与专用存储退役，不提供旧接口转发。任务日志、安全审计、按需 SSH/容量检查、应用自身 `/metrics`、HTTP/TCP 服务监控和节点到期提醒保留。
- 新增不可逆迁移 `000090_backup_focus_retirement`。升级前必须 STOP 并排空全部旧 Core、scheduler、executor、collector、notification worker，禁止新旧进程混跑；新版迁移完成后才启动新 worker。使用可选 Worker 时保持与 Core 的版本一致。
- 升级前保全一致性数据库备份、`DATA_ENCRYPTION_KEY`、适用的全部历史解密密钥及原有备份副本；先用匹配旧版二进制、配置和密钥在隔离环境实际恢复验证。SQLite 备份/恢复须离线，PostgreSQL 须手动 stop/drain；具体步骤见部署及备份恢复手册，不能把在线备份脚本当作排空证明。
- 迁移删除节点资源采样、节点系统日志、看板及专用字段/设置；保留任务/运行/流量/任务日志、备份资产与 Provider 元数据、安全审计、snapshot-diff 和有效告警。精确数字尾码 `XR-NODE-<数字>` 无来源区分，因此同码历史手动连接失败告警也会封存；节点到期告警不在退役集合中。
- 退役来源告警以 `unknown` / `feature_retired` 封存，未发送投递停止自动/手动重试与升级，已发送事实及历史记录保留；该封存不是新的通知故障。
- down SQL 和低于本迁移版本的元数据写入均被拒绝；日常回退只能恢复升级前完整数据库并使用匹配旧二进制及密钥，不能只换旧镜像、伪造空历史或删除保护器。新行为只在新版进程生效；发布不代表生产已升级或现场恢复已验收。

## [0.55.26](https://github.com/xiangnan0811/xirang/compare/v0.55.25...v0.55.26) (2026-09-29)


### 🐛 Bug Fixes

* **backend:** 备份资产未就绪时发布准备不再空转 ([3df0dee](https://github.com/xiangnan0811/xirang/commit/3df0dee779a01c89e8a6b29aaaa836d8aa0f2ff8))

### 行为与升级说明

- 请求 `backup_assets.enabled=true` 但 GA readiness 尚未通过（例如现有安装未确认 inventory digest）时，StartupPass 仍保持 disabled admission。`PublicationService.Prepare` 依据 admission token 走 legacy compatibility 路径及既有 history guards，不因请求值不一致而空转重试，也不会自动转为 managed/evidence；须按现有库存确认流程通过 readiness 后再启用。
- 本版本没有新增数据库／schema 迁移，不改写设置、inventory、managed-history 或 Provider 备份字节。更新前仍应保全数据库、加密密钥和现有备份副本。
- 修复仅在新版 Core 生效；更新时须确认旧版 Core 已退出。旧版 Core 中已运行的 Prepare 空转不会因另一个新版本实例启动而自动修复，请通过现有任务运维流程检查相关运行；本修复不要求单独升级 Worker。
- 回退至 v0.55.25 不需要 schema 回退，但当启用请求仍被 readiness 阻塞时会重新引入 Prepare 空转；不要通过绕过库存确认或 managed-history guards 处理回退风险。尚未在真实安装的阻塞启用场景执行部署 smoke；发布不代表现场部署或运行验收。

## [0.55.25](https://github.com/xiangnan0811/xirang/compare/v0.55.24...v0.55.25) (2026-09-28)


### 🐛 Bug Fixes

* **backend:** Rsync 捕获副本改为增量传输并可观测 ([#562](https://github.com/xiangnan0811/xirang/issues/562)) ([198434e](https://github.com/xiangnan0811/xirang/commit/198434e305f08ed452d596dbc3d1840a2c319059))

### 行为与升级说明

- Legacy Rsync 重复运行不再全量下载：目标已是真实目录时，Core 先把上次备份复制为本次私有快照，再以其为只读增量基准，未变文件本地复制、变更文件只传差异；有基准时按内容（`--checksum`）比较，同大小/mtime 的损坏不会进入证据。升级后第一次运行仍按目标现状建立基准。
- 暂存树到目标的 Core 本地复制不再重复应用带宽限制；带宽限制只作用于读取来源的准备副本。
- Rsync SSH 增加连接超时与 keepalive，静默断开的连接约一分钟内失败并保留诊断，不再挂到任务超时；准备副本期间每分钟记录已接收字节，已有数据后停滞记 warning。
- Core 临时目录除本次副本外，还需在准备阶段临时容纳一份上次备份的快照（传输后立即释放）；快照失败只记 warning 并改为全量捕获。
- 本版本没有新增数据库迁移。更新 Core 前等待正在执行的备份／恢复任务结束，并保全数据库、加密密钥及现有备份副本。启用 `RSYNC_ALLOWED_*` 隔离时，Core 本地 `xirang-rsync-confined` 须与 Core 同版本（All-in-One 镜像自带）；SSH 节点上的远端 helper 无需更新。使用可选 Worker 时保持 Core 与 Worker 的版本一致。
- 文件级证据一致不等于活动数据库的事务一致性快照。发布成功不代表生产已升级或现场备份／恢复已验收，部署后仍需检查实际任务结果。

## [0.55.24](https://github.com/xiangnan0811/xirang/compare/v0.55.23...v0.55.24) (2026-09-27)


### 🐛 Bug Fixes

* **backend:** 从稳定捕获副本执行 legacy Rsync 备份 ([#560](https://github.com/xiangnan0811/xirang/issues/560)) ([b6e1621](https://github.com/xiangnan0811/xirang/commit/b6e162106e743f7e3bd81b7a7ddb4b759d0ae20d))

### 行为与升级说明

- Legacy Rsync 由同一次实际复制确定文件清单，校验私有暂存树后从同一副本传输，避免捕获后源文件变化导致内容与证据不一致；保留原源布局、排除规则及历史恢复语义。
- 捕获阶段执行超时正确记为失败，保留具体诊断、用户取消优先级和目标尚未写入时的前代恢复资格。
- 本版本没有新增数据库迁移。更新 Core 前等待正在执行的备份／恢复任务结束，并保全数据库、加密密钥及现有备份副本。被备份的哪吒服务不需要因这项修复停机；使用可选 Worker 时保持 Core 与 Worker 的版本一致。
- Core 临时目录需能容纳本次选中的备份数据；任务超时和带宽限制继续生效。首次复制期间文件消失、权限不足或空间不足仍保留具体错误，取证失败后普通传输成功仅标记 warning，不能据此自动恢复。
- 稳定副本保障传输字节与证据一致，不等于活动数据库的事务一致性快照。发布成功不代表生产已升级或现场备份／恢复已验收，部署后仍需检查实际任务结果。

## [0.55.23](https://github.com/xiangnan0811/xirang/compare/v0.55.22...v0.55.23) (2026-09-27)


### 🐛 Bug Fixes

* **task:** 修复 Cron 回归测试回调竞态 ([#558](https://github.com/xiangnan0811/xirang/issues/558)) ([f6e9ee9](https://github.com/xiangnan0811/xirang/commit/f6e9ee92b6af8cf962aa28c2cba6ac6a83af8b87))

## [0.55.22](https://github.com/xiangnan0811/xirang/compare/v0.55.21...v0.55.22) (2026-09-26)


### 🐛 Bug Fixes

* 保留 Rsync 取证诊断并统一 Go 1.27 工具链 ([#556](https://github.com/xiangnan0811/xirang/issues/556)) ([5b65d27](https://github.com/xiangnan0811/xirang/commit/5b65d2740603ad18d848526cf7161415ef94ec5d))

## [0.55.21](https://github.com/xiangnan0811/xirang/compare/v0.55.20...v0.55.21) (2026-09-25)


### 🐛 Bug Fixes

* **ci:** extend release CI wait window ([#554](https://github.com/xiangnan0811/xirang/issues/554)) ([333ab5f](https://github.com/xiangnan0811/xirang/commit/333ab5fd14665fb81cf50045962cc34277efb3ab))

## [0.55.20](https://github.com/xiangnan0811/xirang/compare/v0.55.19...v0.55.20) (2026-09-25)


### 🐛 Bug Fixes

* **ssh:** support runtime host key trust management ([#552](https://github.com/xiangnan0811/xirang/issues/552)) ([1d2cf7b](https://github.com/xiangnan0811/xirang/commit/1d2cf7b06ba002d6e63f11dd8ebd9d88cd6863f4))

## [0.55.19](https://github.com/xiangnan0811/xirang/compare/v0.55.18...v0.55.19) (2026-09-23)


### 🐛 Bug Fixes

* **docs:** repair staged migration and documentation gates ([#549](https://github.com/xiangnan0811/xirang/issues/549)) ([bd8653d](https://github.com/xiangnan0811/xirang/commit/bd8653d6a60ab50af31e4e237aead4aebaf64b54))

## [0.55.18](https://github.com/xiangnan0811/xirang/compare/v0.55.17...v0.55.18) (2026-09-19)


### 🐛 Bug Fixes

* **backup-assets:** reclaim superseded catalog and search generations ([#545](https://github.com/xiangnan0811/xirang/issues/545)) ([06c7948](https://github.com/xiangnan0811/xirang/commit/06c79484c4356599cb7c7d6639afd0fc7f584010))
* **backup-assets:** stop unbounded periodic catalog rebuilds ([#544](https://github.com/xiangnan0811/xirang/issues/544)) ([fdf122d](https://github.com/xiangnan0811/xirang/commit/fdf122d4ccfec70df1e83cbda65a34348d79492e))

## [0.55.17](https://github.com/xiangnan0811/xirang/compare/v0.55.16...v0.55.17) (2026-09-17)


### 🐛 Bug Fixes

* normalize API errors and clean up RAF and overflow logs ([#541](https://github.com/xiangnan0811/xirang/issues/541)) ([62a43f3](https://github.com/xiangnan0811/xirang/commit/62a43f35cd525e229849e36552f0b7293ff115b5))

## [0.55.16](https://github.com/xiangnan0811/xirang/compare/v0.55.15...v0.55.16) (2026-09-16)


### 🐛 Bug Fixes

* **backup:** recover expired catalog and search lease slots ([#538](https://github.com/xiangnan0811/xirang/issues/538)) ([952494f](https://github.com/xiangnan0811/xirang/commit/952494f68db36a21fb80b7e2e3d8d822db4adbe2))

## [0.55.15](https://github.com/xiangnan0811/xirang/compare/v0.55.14...v0.55.15) (2026-09-16)

### Node-log recovery

- Journal collection starts from the latest 200 entries within the last hour when
  no usable recent cursor exists. Short interruptions resume in chronological
  batches of at most 200 within that window; older history is deliberately skipped
  with recovery observability, not silently reported as complete.
- Fix generated shell delimiters and reject command errors, malformed or incomplete
  responses before inserting logs or advancing cursors. Cursor checks and collection
  share one deadline and cumulative output limit.

### Upgrade notes

- No database migration is added; paired schema remains `000088_task_cron_override`.
  Back up the database and encryption keys, preserve logs/cursors and remote journal,
  and stop old Core before replacement. No manual cursor deletion is required.
  Disable affected collectors before image rollback, which restores the old
  unbounded catch-up and script defects. Verify one node for at least two cycles
  after upgrade before restoring others; image delivery is not NAS acceptance.

### 🐛 Bug Fixes

* **nodelogs:** bound journal recovery to recent history ([#535](https://github.com/xiangnan0811/xirang/issues/535)) ([d3101cf](https://github.com/xiangnan0811/xirang/commit/d3101cf1cbc1c861641b525ef517340b4c2cd4b0))

## [0.55.14](https://github.com/xiangnan0811/xirang/compare/v0.55.13...v0.55.14) (2026-09-16)


### 🐛 Bug Fixes

* **nodelogs:** cancel stalled collectors and join workers ([#533](https://github.com/xiangnan0811/xirang/issues/533)) ([e34809d](https://github.com/xiangnan0811/xirang/commit/e34809d49f84d3cc26492b06d8395b80afc69e88))

### Upgrade notes

- SSH collection now cancels and joins blocked execution, rejects incomplete or
  oversized output without advancing cursors, and allows only one queued or
  running collection per node. Existing log sanitization remains in place.
- No database migration is added; the paired schema version remains
  `000088_task_cron_override`. Preserve database backups and log/cursor rows, and
  stop the old Core before starting the replacement so old stuck collectors do
  not remain active. Rolling back the image reintroduces the collector defect;
  disable affected collection sources first and do not delete cursors to recover.
- The upgrade does not enable disabled collectors. Verify the deployed version
  and configuration, then authorize one low-risk node and observe at least two
  collection cycles before staged restoration. Image publication alone does not
  establish production recovery.

## [0.55.13](https://github.com/xiangnan0811/xirang/compare/v0.55.12...v0.55.13) (2026-09-14)


### 🐛 Bug Fixes

* resolve backup safety and task lifecycle review findings ([bb55ccb](https://github.com/xiangnan0811/xirang/commit/bb55ccbc48f197f4f0c70205bea327d4220eac17))

* Validate task Cron before writes and isolate historical invalid schedules during startup. Preserve omitted edit fields, explicit manual scheduling and safe executor-setting clears; reject stale revisions without overwriting concurrent edits.
* Enforce durable single-session logout across Core instances on ordinary APIs and realtime log/terminal handshakes; verification outages fail closed.
* Replace misleading Restic Append-Only controls with repository-format selection; migrate historical settings at startup and config import without exposing secrets. Stream remote password-file contents through owned SSH stdin, preserving exact bytes and independent cleanup.
* Bound Docker volume discovery by cancellation, a total deadline and output/volume budgets; incomplete inspection is partial, not complete empty results.
* Confine configured Rsync roots locally and over SSH using pinned operands, a closed helper protocol and Linux Landlock. Preserve source hardlink topology while reusing compatible parent inode groups without modifying the parent.
* Preserve explicit task Cron overrides across policy edits and disable/resume, and return the post-scheduler task revision.

### Upgrade notes

* Pause admission, drain and stop all old Core/executor processes before upgrading. Back up the database, encryption keys and backup data; do not mix old and new writers. Preserve unresolved historical writer holds and backup evidence.
* Paired SQLite/PostgreSQL migration `000088_task_cron_override` persists schedule provenance. Historical policy-owned task Cron values differing from the policy effective schedule become overrides; matching values remain inherited. Guarded downgrade refuses loss of explicit override evidence; preserve a consistent pre-upgrade backup and prefer forward repair.
* Task PUT clients must send `expected_revision` using the current `revision` returned by GET/create/update. Missing revisions are rejected with 400 and stale revisions with 409. Omitted fields remain unchanged; an explicit empty Cron selects manual scheduling.
* Configured Rsync confinement requires Linux Landlock ABI 3 or newer (including truncate protection), a matching local/remote one-shot helper, and supported private user/mount namespaces for pinned root/file aliases. Default container policies may deny these capabilities; execution then fails closed. Do not bypass confinement by removing allowlists or automatically granting privileged container access. When both allowlists are unset, execution remains unrestricted.
* Managed hardlink publication transfers a complete source-topology-preserving staging tree without `--link-dest` before bounded descriptor-relative parent inode reuse. Budget temporary space and transfer capacity for the complete tree, and retain the existing hardlink/atomic-rename filesystem requirements. This does not add post-commit topology-only tamper attestation.
* Restic repository versions 1/2 select repository format, not deletion protection. Historical Append-Only=true becomes version 2; false becomes unspecified. Repository/backend deletion protection remains independently configured and unverified.


## [0.55.12](https://github.com/xiangnan0811/xirang/compare/v0.55.11...v0.55.12) (2026-09-13)


### 🐛 Bug Fixes

* **backup:** repair cron retry lifecycle and secure Restic cleanup ([640e308](https://github.com/xiangnan0811/xirang/commit/640e308da5a0764a4dd84a939591b86ec1265748))

## [0.55.11](https://github.com/xiangnan0811/xirang/compare/v0.55.10...v0.55.11) (2026-09-12)


### 🐛 Bug Fixes

* **backup:** persist scheduled work and verified backup evidence ([0de7c8b](https://github.com/xiangnan0811/xirang/commit/0de7c8b9f96bec74e192257a5102873859b31c3f))
* Persist due cron occurrences separately from execution reservations, preserving queued work across quota contention and Core restarts without increasing execution concurrency.
* Fence legacy mutable Rclone writers by immutable shared-resource evidence across tasks and Core instances; preserve conservative holds for unclassified historical writers.
* Bind saved service-monitor headers to their destination, monitor type and HTTP method. Retargeting requires explicit clearing or replacement; concurrent edits fail closed. Task responses expose only nested policy ID and name.
* Use durable, classified backup-completion facts for freshness and health reporting. Ordinary command success, imported baselines and unverified historical timestamps do not establish a new backup. Managed completion requires a committed recovery point and provable lineage.
* Correct retained compatibility Restic snapshot listing and validate exact identity, bounded complete output and successful process exit before publishing an index. Retired HTTP snapshot routes remain retired.

### Upgrade notes

* Paired SQLite/PostgreSQL migrations `000086_task_cron_occurrences_resource_identity` and `000087_backup_completion_facts` add durable scheduling/resource evidence and backup facts. Back up the database, encryption keys and backup data; pause admission, drain and stop all old Core/executor processes before upgrading. Do not mix old and new writers.
* Historical freshness is rebuilt only from provable committed backup evidence. Ambiguous timestamps and recovery points remain explicitly unverified and can therefore stop appearing as recent successful backups. This does not delete backup data or authorize restoration.
* Once new durable evidence is used, guarded schema downgrade is refused. Never erase evidence, force migration versions or use downgrade to clear an unresolved writer; preserve a consistent pre-upgrade database/code backup and prefer forward repair.

## [0.55.10](https://github.com/xiangnan0811/xirang/compare/v0.55.9...v0.55.10) (2026-09-12)

### 🐛 Bug Fixes

* **backup:** enforce target ownership and durable execution evidence ([521f7b4](https://github.com/xiangnan0811/xirang/commit/521f7b4f167eabcdcfd6b0d307f7e3d1cafb3bf2))
* Isolate new policy/node Rsync targets and reject conflicting physical ownership. Preserve historical targets; require quiescent, verified copying before node migration cutover. Import compensation captures locked before-images and revalidates ownership/current row images before rollback, refusing to overwrite concurrent changes.
* Bind legacy Rclone recovery to its current mutable generation. Preserve dirty and unresolved write evidence; unknown completion or Core crashes cannot authorize older data or blind re-execution. Preserve explicit no-start proof before provider invocation, including maintenance/pre-hook/profile failures, and arm writes only after publication preparation.
* Add administrator-only, audited reconciliation of an explicitly confirmed stopped legacy Rclone write. Reconciliation leaves the task paused and the generation dirty; it never verifies a backup, resumes scheduling, or permits fallback to an older success.
* Serialize SQLite target ownership without requiring a tasks table in policy-only databases; preserve the transaction writer lock even when the selected table is empty.
* Recheck task pause state under the database lock at ordinary reservation and execution entry, so stale preflight requests and queued runs cannot restart writes without an explicit resume.
* Correct executable/password-file ordering for legacy Restic retention, integrity checks, and snapshot indexing. Bound legacy Rclone SSH cancellation without declaring an unknown remote process stopped.
* Enforce policy concurrency across nodes and Core instances at database-backed reservation and execution entry.
* Preserve explicit disabled/zero policy values through ordinary creation, template cloning, and configuration import without bypassing encryption hooks.

### Upgrade notes

* **Drain old Core and preserve backups:** Back up the database, encryption keys, backup data, TaskRun evidence, and an independent copy of every remaining legacy backup tree. Pause admission, drain and stop every old Core, scheduler, and executor before upgrading; do not mix old and new writers or let an old Core consume new evidence.
* **Unchanged migration `000085_alert_delivery_success`:** This repair introduces no new database migration; the paired migration version remains unchanged. The unchanged schema version does not make executor downgrade safe. Before rollback, preserve a consistent database/code backup and backup copies, and do not force migration versions or erase durable delivery/unknown-identity evidence.
* **Unknown hold and admin reconcile:** A legacy Rclone `writing`/`unknown` record remains an operator hold. Lease expiry or closing the local connection does not prove that the remote writer stopped. An authenticated administrator must pause the task, preserve salvage data, confirm the exact remote writer stopped, and reconcile the selected run; reconciliation marks it `dirty` and records audit evidence only—it does not retry, resume scheduling, verify a backup, or authorize an older generation. After all holds are individually reconciled, explicitly resume and complete a new ordinary backup; never delete evidence or change executor configuration to bypass the hold.
* **Target ownership and downgrade constraints:** Existing stored targets are not silently rewritten. Conflicting/shared/alias/ancestor/descendant ownership, concurrent claims, enabled tasks, and active durable runs fail closed; node migration requires quiescent tasks, independent sources, fresh destinations, verified copying, and locked revalidation. A migration with the same version is not a safe executor rollback, and downgrade must not be used to clear unknown write holds.
* Legacy Rsync/Rclone destructive age-based retention remains disabled; managed recovery points and Restic retention are unchanged. Rebuild Core and any optional Worker from the same release source to keep exact toolchain fingerprints aligned.

## [0.55.9](https://github.com/xiangnan0811/xirang/compare/v0.55.8...v0.55.9) (2026-09-11)


### Release scope

This patch carries forward the v0.55.8 external-review fixes. The v0.55.8 GitHub tag remains unchanged, but its container publication was stopped after source CI exposed a SQLite test-fixture lock conflict. This release includes that fixture correction and must pass its own exact-source CI and image gates.

### Bug Fixes

* Align escalation SQLite test fixtures with production WAL/immediate transaction locking, isolate database lifetimes, and wait for durable delivery completion ([#521](https://github.com/xiangnan0811/xirang/pull/521)). This does not change production behavior or add a migration.

* Restore legacy Rsync data only from a verified private staging copy before any target mutation; preserve directory-self, directory-content, and single-file destinations, archive metadata, and byte-exact names and symlink targets.
* Preserve current recovery-generation evidence, including dirty generations, restore-source references, and active drill sources under transactional cleanup/reservation locks. An active temporary successor no longer retires the previous final generation.
* Write byte-safe v2 capture manifests and matching root sidecars while continuing to read existing v1 evidence.
* Require bounded business-success acknowledgements from Feishu, DingTalk, and WeCom; keep generic webhook HTTP 2xx semantics. Canonicalize legacy delivery identities before every claim without merging distinct escalation events or replaying ambiguous history.
* Record actual notification success only for the matching live attempt, use successful completion time for cooldown, and prevent unknown historical rows from starving retry work.
* Add paired SQLite/PostgreSQL migration 000085, schema/downgrade guards, and direct CI coverage for the affected concurrency and persistence contracts.

### Upgrade notes

* Back up the database, encryption keys, and backup data; pause admission, drain work, and stop every old Core before applying migration `000085_alert_delivery_success`. Do not mix old and new schedulers, executors, or other writers.
* New captures use v2 manifests and encoded root sidecars. Existing v1 captures remain readable, but old Core must not consume new v2 evidence. Preserve the last remaining legacy backup before starting a new backup; missing or invalid capture evidence requires a new successful ordinary backup before restore.
* Core needs temporary disk capacity for a private copy of the selected restore content. Insufficient space or validation failures must be resolved before recovery can proceed; staging is not a substitute for preserving the original backup.
* Successful-delivery timestamps and unknown-identity evidence block migration 000085 downgrade once written. Do not erase evidence, fabricate historical success timestamps, or force migration versions. Prefer forward repair; any rollback must use a consistent pre-upgrade database/code backup and preserve backup data and delivery state together.
* Historical NULL delivery timestamps do not fabricate cooldowns. Unknown historical delivery decisions remain quarantined; external notification delivery still cannot promise exactly-once behavior if a process exits after sending but before committing its receipt.
* Legacy Rsync/Rclone destructive age-based retention remains disabled; managed recovery points and Restic retention are unchanged. Update Core and optional Worker from the same release source to keep exact toolchain fingerprints aligned.
* See [upgrade and rollback guidance](docs/deployment.md#升级与回滚) for the complete operational procedure.



## [0.55.8](https://github.com/xiangnan0811/xirang/compare/v0.55.7...v0.55.8) (2026-09-11)


### Bug Fixes

* Restore legacy Rsync data only from a verified private staging copy before any target mutation; preserve directory-self, directory-content, and single-file destinations, archive metadata, and byte-exact names and symlink targets.
* Preserve current recovery-generation evidence, including dirty generations, restore-source references, and active drill sources under transactional cleanup/reservation locks. An active temporary successor no longer retires the previous final generation.
* Write byte-safe v2 capture manifests and matching root sidecars while continuing to read existing v1 evidence.
* Require bounded business-success acknowledgements from Feishu, DingTalk, and WeCom; keep generic webhook HTTP 2xx semantics. Canonicalize legacy delivery identities before every claim without merging distinct escalation events or replaying ambiguous history.
* Record actual notification success only for the matching live attempt, use successful completion time for cooldown, and prevent unknown historical rows from starving retry work.
* Add paired SQLite/PostgreSQL migration 000085, schema/downgrade guards, and direct CI coverage for the affected concurrency and persistence contracts.

* Address v0.55.7 external review findings ([#519](https://github.com/xiangnan0811/xirang/pull/519)) ([23b9c4b](https://github.com/xiangnan0811/xirang/commit/23b9c4bced586a8de97f029af384fd1a396e486f)).

### Upgrade notes

* Back up the database, encryption keys, and backup data; pause admission, drain work, and stop every old Core before applying migration `000085_alert_delivery_success`. Do not mix old and new schedulers, executors, or other writers.
* New captures use v2 manifests and encoded root sidecars. Existing v1 captures remain readable, but old Core must not consume new v2 evidence. Preserve the last remaining legacy backup before starting a new backup; missing or invalid capture evidence requires a new successful ordinary backup before restore.
* Core needs temporary disk capacity for a private copy of the selected restore content. Insufficient space or validation failures must be resolved before recovery can proceed; staging is not a substitute for preserving the original backup.
* Successful-delivery timestamps and unknown-identity evidence block migration 000085 downgrade once written. Do not erase evidence, fabricate historical success timestamps, or force migration versions. Prefer forward repair; any rollback must use a consistent pre-upgrade database/code backup and preserve backup data and delivery state together.
* Historical NULL delivery timestamps do not fabricate cooldowns. Unknown historical delivery decisions remain quarantined; external notification delivery still cannot promise exactly-once behavior if a process exits after sending but before committing its receipt.
* Legacy Rsync/Rclone destructive age-based retention remains disabled; managed recovery points and Restic retention are unchanged. Update Core and optional Worker from the same release source to keep exact toolchain fingerprints aligned.
* See [upgrade and rollback guidance](docs/deployment.md#升级与回滚) for the complete operational procedure.



## [0.55.7](https://github.com/xiangnan0811/xirang/compare/v0.55.6...v0.55.7) (2026-09-11)

### Bug Fixes

* Preserve legacy Rsync capture layout and source-selected evidence across backup, verification, restore admission, and Core-to-node recovery; reject uncertain mutable generations instead of reusing historical success as current authority.
* Persist initial alert delivery intents before sending; share leased, attempt-fenced claims across automatic and manual retry, retain explicit suppression decisions, and synchronize proxy-cache lifecycle access.
* Preserve explicitly disabled policies/monitors, disabled verification, and zero task retries through creation and scheduling without bypassing secret-encryption hooks.
* Show pending, sending, retrying, and unknown notification states truthfully; use numeric delivery IDs for retry requests and label automation notification actions as log-only.
* Add paired SQLite/PostgreSQL capture and delivery migrations, used-evidence downgrade protection, startup schema validation, and direct alerting concurrency coverage in CI.

* Address v0.55.6 external review findings ([#517](https://github.com/xiangnan0811/xirang/issues/517)) ([9c20e4f](https://github.com/xiangnan0811/xirang/commit/9c20e4f4eacea386c36eea69aeace976b4805f44)).

### Upgrade notes

* Back up the database and encryption key, then pause admission, drain work, and stop every old Core before applying migrations `000083` and `000084`. Do not mix old writers with the new schema.
* Preserve the last remaining legacy Rsync backup before attempting a new backup. Historical success without capture evidence does not authorize restore; uncertain mutable generations return `new-backup-required`.
* Durable notification intents recover after restart, but a send whose receipt was not committed can be delivered again. Unknown historical decisions are not blindly replayed; unknown does not mean sent.
* Used capture, generation, and delivery evidence blocks schema downgrade. Do not erase evidence or force migration versions; rollback must preserve database, backup data, and delivery state together.
* Legacy Rsync/Rclone age-based destructive retention remains disabled; managed recovery points and Restic retention are unchanged. Update Core and optional Worker from the same release to keep toolchain fingerprints aligned.
* See [upgrade and rollback guidance](docs/deployment.md#升级与回滚) for the complete operational procedure.

## [0.55.6](https://github.com/xiangnan0811/xirang/compare/v0.55.5...v0.55.6) (2026-09-10)


### 🐛 Bug Fixes

* **ci:** synchronize worker and task lifecycle fixtures ([#515](https://github.com/xiangnan0811/xirang/issues/515)) ([feabd12](https://github.com/xiangnan0811/xirang/commit/feabd129ea166e92bc387f1be2ca9cf8783e687d))

## [0.55.5](https://github.com/xiangnan0811/xirang/compare/v0.55.4...v0.55.5) (2026-09-10)


### 🐛 Bug Fixes

* harden backup recovery and task execution lifecycle ([#513](https://github.com/xiangnan0811/xirang/issues/513)) ([19def68](https://github.com/xiangnan0811/xirang/commit/19def68de0d5f6a0c60f05c4475355e9b91d12ac))
* Protect legacy Rsync/Rclone current backup trees from age-based retention deletion; restore Rsync data from Core to the node, honor policy exclusions, and require matching successful-backup provenance before legacy restore.
* Persist cron occurrence identity, recover safely pending runs across restarts, consume skip-next at execution entry, preserve causal task-alert ordering, and retain retryable or explicit skipped downstream outcomes across Core instances.
* Bound SSH terminal shutdown and enforce active-session revocation, authority changes, and JWT expiry; preserve raw password semantics when disabling TOTP.
* Start managed publication cleanup deadlines after provider execution and release admission even when finalization persistence fails.
* Refresh the exact Worker xz package and matching Core/Worker toolchain inventory to 5.8.4-r0.

### Upgrade Notes

* Back up the database and encryption keys, then stop and drain the old Core before applying SQLite/PostgreSQL migration 000082. Do not mix old schedulers or executors with the upgraded Core.
* Age-based deletion no longer applies to legacy Rsync/Rclone current mirrors. Managed recovery points and Restic retention are unchanged.
* Complete a new successful ordinary backup before legacy Rsync restore after upgrading or changing source, node, exclusions, hooks, or other bound inputs; otherwise restore returns `new-backup-required`. Existing backup files are not deleted by this requirement.
* Downgrade protection refuses to erase persisted cron identity or backup provenance once those fields are used.
* Optional Worker deployments must rebuild/update Core and Worker from the same release source to keep their exact toolchain fingerprints aligned.

## [0.55.4](https://github.com/xiangnan0811/xirang/compare/v0.55.3...v0.55.4) (2026-09-09)


### 🐛 Bug Fixes

* remediate audit findings ([#509](https://github.com/xiangnan0811/xirang/issues/509)) ([64770db](https://github.com/xiangnan0811/xirang/commit/64770db7f851426ec894d5df03dcafed1ae70e5f))

## [0.55.3](https://github.com/xiangnan0811/xirang/compare/v0.55.2...v0.55.3) (2026-09-08)


### 🐛 Bug Fixes

* **backup-assets:** prepare mutable Rsync sources before preview ([#507](https://github.com/xiangnan0811/xirang/issues/507)) ([0a4fd4b](https://github.com/xiangnan0811/xirang/commit/0a4fd4b0d974dc212fe036cfad373def5b9101e4))

## [0.55.2](https://github.com/xiangnan0811/xirang/compare/v0.55.1...v0.55.2) (2026-09-07)


### 🐛 Bug Fixes

* **backup-assets:** refresh Rsync catalogs after backup completion ([#502](https://github.com/xiangnan0811/xirang/issues/502)) ([33d677d](https://github.com/xiangnan0811/xirang/commit/33d677dd7ebd52e31ba46a43f0643151a630f10d))

## [0.55.1](https://github.com/xiangnan0811/xirang/compare/v0.55.0...v0.55.1) (2026-09-07)


### 🐛 Bug Fixes

* **deploy:** pin patched libuuid runtime package ([#500](https://github.com/xiangnan0811/xirang/issues/500)) ([0b7d61c](https://github.com/xiangnan0811/xirang/commit/0b7d61cb435933694c7b563a36c8ffbc9c8c47b8))

## [0.55.0](https://github.com/xiangnan0811/xirang/compare/v0.54.0...v0.55.0) (2026-09-06)


### ✨ Features

* **backup:** fence lifecycle deletion effects ([#497](https://github.com/xiangnan0811/xirang/issues/497)) ([ba543af](https://github.com/xiangnan0811/xirang/commit/ba543afda8403655672db40f1fbbe8d62efa33a9))

## [0.54.0](https://github.com/xiangnan0811/xirang/compare/v0.53.2...v0.54.0) (2026-09-03)


### ✨ Features

* **backup-assets:** persist rclone native versions and split backup routes ([#492](https://github.com/xiangnan0811/xirang/issues/492)) ([ff35c6c](https://github.com/xiangnan0811/xirang/commit/ff35c6cf89ffb01b06acbf0535563d634a98fe29))

## [0.53.2](https://github.com/xiangnan0811/xirang/compare/v0.53.1...v0.53.2) (2026-08-31)


### 🐛 Bug Fixes

* **deploy:** patch runtime image vulnerabilities ([#486](https://github.com/xiangnan0811/xirang/issues/486)) ([6b5f9ea](https://github.com/xiangnan0811/xirang/commit/6b5f9ea9f3a6117b7cfbe4a723d3fc0aebf4ba9f))

## [0.53.1](https://github.com/xiangnan0811/xirang/compare/v0.53.0...v0.53.1) (2026-08-31)


### 🐛 Bug Fixes

* harden recovery and release safety ([#484](https://github.com/xiangnan0811/xirang/issues/484)) ([be3f086](https://github.com/xiangnan0811/xirang/commit/be3f086db7ea20bbe72d18bba40ad34ec6a9a352))

## [0.53.0](https://github.com/xiangnan0811/xirang/compare/v0.52.3...v0.53.0) (2026-08-29)


### ✨ Features

* **backup-assets:** connect task file previews ([#480](https://github.com/xiangnan0811/xirang/issues/480)) ([6785bba](https://github.com/xiangnan0811/xirang/commit/6785bba52053f80e84da954181ef8d5e32309ff0))

## [0.52.3](https://github.com/xiangnan0811/xirang/compare/v0.52.2...v0.52.3) (2026-08-29)


### 🐛 Bug Fixes

* **backup-assets:** stretch frame previews ([#478](https://github.com/xiangnan0811/xirang/issues/478)) ([380725c](https://github.com/xiangnan0811/xirang/commit/380725ca81f05c85ba4e652b9ef417cc1104dd03))

## [0.52.2](https://github.com/xiangnan0811/xirang/compare/v0.52.1...v0.52.2) (2026-08-28)


### 🐛 Bug Fixes

* **backup-assets:** allow plain-text preview grants ([#476](https://github.com/xiangnan0811/xirang/issues/476)) ([b4c1411](https://github.com/xiangnan0811/xirang/commit/b4c1411aae18e675dd9a90b2e0324477261da38b))

## [0.52.1](https://github.com/xiangnan0811/xirang/compare/v0.52.0...v0.52.1) (2026-08-28)


### 🐛 Bug Fixes

* **backup-assets:** remediate file center production gaps ([#474](https://github.com/xiangnan0811/xirang/issues/474)) ([bb55852](https://github.com/xiangnan0811/xirang/commit/bb5585286c2e51667929dd14492fb8d5d5ef7811))

## [0.52.0](https://github.com/xiangnan0811/xirang/compare/v0.51.0...v0.52.0) (2026-08-27)


### ✨ Features

* **backup-assets:** add direct file preview center ([#472](https://github.com/xiangnan0811/xirang/issues/472)) ([93c4144](https://github.com/xiangnan0811/xirang/commit/93c4144e273aa33d3e9dc2989aa859cb0ca67838))

## [0.51.0](https://github.com/xiangnan0811/xirang/compare/v0.50.10...v0.51.0) (2026-08-27)


### ✨ Features

* **backup:** allow private-network HTTP content delivery ([#470](https://github.com/xiangnan0811/xirang/issues/470)) ([013518f](https://github.com/xiangnan0811/xirang/commit/013518ff10737a81e01d6b252f969899c2b970d4))

## [0.50.10](https://github.com/xiangnan0811/xirang/compare/v0.50.9...v0.50.10) (2026-08-26)


### 🐛 Bug Fixes

* **web:** decouple backup asset preview eligibility ([#468](https://github.com/xiangnan0811/xirang/issues/468)) ([eff1be7](https://github.com/xiangnan0811/xirang/commit/eff1be7e8b87306adbe68a83f45bc52659759002))

## [0.50.9](https://github.com/xiangnan0811/xirang/compare/v0.50.8...v0.50.9) (2026-08-26)


### 🐛 Bug Fixes

* **backup-assets:** decouple search enable convergence ([#466](https://github.com/xiangnan0811/xirang/issues/466)) ([ff7d0d0](https://github.com/xiangnan0811/xirang/commit/ff7d0d02c3403139aa50ab05a7b54ae6bca063ff))

## [0.50.8](https://github.com/xiangnan0811/xirang/compare/v0.50.7...v0.50.8) (2026-08-26)


### 🐛 Bug Fixes

* **backup-assets:** isolate search startup failures ([#464](https://github.com/xiangnan0811/xirang/issues/464)) ([6c124d9](https://github.com/xiangnan0811/xirang/commit/6c124d95fdf2b4432ab62b4a2b1d00669fd5ee61))

## [0.50.7](https://github.com/xiangnan0811/xirang/compare/v0.50.6...v0.50.7) (2026-08-25)


### 🐛 Bug Fixes

* **backup-assets:** project mutable catalogs into search ([#462](https://github.com/xiangnan0811/xirang/issues/462)) ([dc755c1](https://github.com/xiangnan0811/xirang/commit/dc755c10fc8946f91013f132e6e0a6404fd4aef6))

## [0.50.6](https://github.com/xiangnan0811/xirang/compare/v0.50.5...v0.50.6) (2026-08-25)


### 🐛 Bug Fixes

* **task:** reconcile orphaned runs on cancel ([#459](https://github.com/xiangnan0811/xirang/issues/459)) ([d773448](https://github.com/xiangnan0811/xirang/commit/d77344879c937b641d7e741a6e31549c119565ba))

## [0.50.5](https://github.com/xiangnan0811/xirang/compare/v0.50.4...v0.50.5) (2026-08-24)


### 🐛 Bug Fixes

* **catalog:** batch SQLite entry persistence ([#457](https://github.com/xiangnan0811/xirang/issues/457)) ([5618510](https://github.com/xiangnan0811/xirang/commit/56185103c90f67c16fb9ca119eb2e068c0154756))

## [0.50.4](https://github.com/xiangnan0811/xirang/compare/v0.50.3...v0.50.4) (2026-08-24)


### 🐛 Bug Fixes

* **backup-assets:** prevent enable transition deadlocks ([#453](https://github.com/xiangnan0811/xirang/issues/453)) ([bb295c8](https://github.com/xiangnan0811/xirang/commit/bb295c830285377af439e6021b51234e09df5127))

## [0.50.3](https://github.com/xiangnan0811/xirang/compare/v0.50.2...v0.50.3) (2026-08-23)


### 🐛 Bug Fixes

* **database:** preserve orphan task run history ([#451](https://github.com/xiangnan0811/xirang/issues/451)) ([23e3160](https://github.com/xiangnan0811/xirang/commit/23e316017aa7a41ecec4dbbbd54da6b2f0211681))

## [0.50.2](https://github.com/xiangnan0811/xirang/compare/v0.50.1...v0.50.2) (2026-08-21)


### 🐛 Bug Fixes

* **backup-assets:** close leftover snapshot reads and review closeout gates ([#446](https://github.com/xiangnan0811/xirang/issues/446)) ([c732bc6](https://github.com/xiangnan0811/xirang/commit/c732bc61a8e2934412f83983e60f121afecfe638))

## [0.50.1](https://github.com/xiangnan0811/xirang/compare/v0.50.0...v0.50.1) (2026-08-21)


### 🐛 Bug Fixes

* **backup-assets:** close live-gate, secret-reveal, and version-count gaps ([#444](https://github.com/xiangnan0811/xirang/issues/444)) ([6509d98](https://github.com/xiangnan0811/xirang/commit/6509d9858fe1bf73469c549618a8d5100fbbf390))

## [0.50.0](https://github.com/xiangnan0811/xirang/compare/v0.49.1...v0.50.0) (2026-08-20)


### ✨ Features

* **backup:** add GA enablement gate and export volume ([2e1e98b](https://github.com/xiangnan0811/xirang/commit/2e1e98baf520961ffc511e6dc6c1cf6939c3a311))

## [0.49.1](https://github.com/xiangnan0811/xirang/compare/v0.49.0...v0.49.1) (2026-08-20)


### 🐛 Bug Fixes

* **security:** bump golang.org/x/mod for sumdb CVEs ([#437](https://github.com/xiangnan0811/xirang/issues/437)) ([9b012ba](https://github.com/xiangnan0811/xirang/commit/9b012ba2b73e2ddef81ced839f967a95cd8eb84e))

## [0.49.0](https://github.com/xiangnan0811/xirang/compare/v0.48.0...v0.49.0) (2026-08-20)


### ✨ Features

* **backup:** add asset lifecycle retention and reconnect ([a303abd](https://github.com/xiangnan0811/xirang/commit/a303abd08f47c52977036d12e1dfdab540283ee3))

## [0.48.0](https://github.com/xiangnan0811/xirang/compare/v0.47.0...v0.48.0) (2026-08-16)


### ✨ Features

* **backup:** add typed recovery wizard ([#430](https://github.com/xiangnan0811/xirang/issues/430)) ([20c32a9](https://github.com/xiangnan0811/xirang/commit/20c32a969489e4ab9bf9719ed914585c0ac13f84))

## [0.47.0](https://github.com/xiangnan0811/xirang/compare/v0.46.0...v0.47.0) (2026-08-16)


### ✨ Features

* **backup-assets:** complete managed recovery runtime ([#424](https://github.com/xiangnan0811/xirang/issues/424)) ([1c91472](https://github.com/xiangnan0811/xirang/commit/1c914722e0d669a793b8e2f8f5ed20152f61c544))
* **recovery:** add controlled recovery API ([#428](https://github.com/xiangnan0811/xirang/issues/428)) ([2538f32](https://github.com/xiangnan0811/xirang/commit/2538f325ff0fabf5ebeca3b5ceda98755e885397))

## [0.46.0](https://github.com/xiangnan0811/xirang/compare/v0.45.0...v0.46.0) (2026-08-12)


### ✨ Features

* add atomic backup asset catalog ([#390](https://github.com/xiangnan0811/xirang/issues/390)) ([8cd6e51](https://github.com/xiangnan0811/xirang/commit/8cd6e5184e7dd05f702c3a5762b013c67901a399))
* add backup asset export and archive ([#399](https://github.com/xiangnan0811/xirang/issues/399)) ([bd9572f](https://github.com/xiangnan0811/xirang/commit/bd9572f9f69dde721db9976c25816ea72b4ae664))
* add backup asset worker capabilities ([#398](https://github.com/xiangnan0811/xirang/issues/398)) ([9ad2893](https://github.com/xiangnan0811/xirang/commit/9ad2893c714c82781461f452030c25e0766eedd4))
* add backup asset worker protocol ([#394](https://github.com/xiangnan0811/xirang/issues/394)) ([be6eebb](https://github.com/xiangnan0811/xirang/commit/be6eebbe50dfd78e071c6d73e9c81493487fb4d5))
* add backup asset workspace ([#393](https://github.com/xiangnan0811/xirang/issues/393)) ([2ce7133](https://github.com/xiangnan0811/xirang/commit/2ce71339b7f10fe759c0009ff01a100e589a700c))
* add backup repository read adapters ([#385](https://github.com/xiangnan0811/xirang/issues/385)) ([e1a8f24](https://github.com/xiangnan0811/xirang/commit/e1a8f24c3c8b8b71581cedc148c5f32482c8ac0b))
* add permission-aware backup asset search ([#391](https://github.com/xiangnan0811/xirang/issues/391)) ([a3c309a](https://github.com/xiangnan0811/xirang/commit/a3c309a922d9a4f48cb82031031c0975c251f5f4))
* add rclone versioned recovery points ([#389](https://github.com/xiangnan0811/xirang/issues/389)) ([2edd795](https://github.com/xiangnan0811/xirang/commit/2edd795581f9368dbaacb27ad2d9f389848060fe))
* add rsync versioned recovery points ([#388](https://github.com/xiangnan0811/xirang/issues/388)) ([3825c0a](https://github.com/xiangnan0811/xirang/commit/3825c0aa3eb66c865e33c72dc69ec47658e8c1eb))
* add secure backup asset content plane ([#392](https://github.com/xiangnan0811/xirang/issues/392)) ([b744b11](https://github.com/xiangnan0811/xirang/commit/b744b116c6a11ef02998d6182d372e9efe97abc2))
* publish exact Restic recovery points ([#387](https://github.com/xiangnan0811/xirang/issues/387)) ([12791c9](https://github.com/xiangnan0811/xirang/commit/12791c9b3da9a9f041af375f3b23c11dd3e21afb))
* **recovery:** deliver controlled recovery through task 7 ([def0086](https://github.com/xiangnan0811/xirang/commit/def0086da561bc2c1b26c34c1efa6dacf020c3bc))


### 🐛 Bug Fixes

* **export:** stabilize publish-ready clock fixture ([#413](https://github.com/xiangnan0811/xirang/issues/413)) ([ac9e3fa](https://github.com/xiangnan0811/xirang/commit/ac9e3fa187435a135c8ab425190f70ad3bf66670))
* **processing:** stabilize cancellation retry test ([#415](https://github.com/xiangnan0811/xirang/issues/415)) ([b9e9070](https://github.com/xiangnan0811/xirang/commit/b9e90708632c02a25be80e1cf5ff48babefbf36c))
* **web:** remediate compatible dependency advisories ([#401](https://github.com/xiangnan0811/xirang/issues/401)) ([d1f19fd](https://github.com/xiangnan0811/xirang/commit/d1f19fde97ab83936d4bc471d6447b911012f665))

## [0.45.0](https://github.com/xiangnan0811/xirang/compare/v0.44.8...v0.45.0) (2026-07-13)


### ✨ Features

* add backup asset domain foundation ([#372](https://github.com/xiangnan0811/xirang/issues/372)) ([9d8215f](https://github.com/xiangnan0811/xirang/commit/9d8215f8d18d70e522cb8965ccb584d0a0f5162a))

## [0.44.8](https://github.com/xiangnan0811/xirang/compare/v0.44.7...v0.44.8) (2026-07-12)


### 🐛 Bug Fixes

* **build:** apply Go and quic-go security updates ([#369](https://github.com/xiangnan0811/xirang/issues/369)) ([2da978d](https://github.com/xiangnan0811/xirang/commit/2da978d15ced76314dce876f735187fa1c935d34))

## [0.44.7](https://github.com/xiangnan0811/xirang/compare/v0.44.6...v0.44.7) (2026-07-12)


### 🐛 Bug Fixes

* harden security ownership and operational resilience ([#367](https://github.com/xiangnan0811/xirang/issues/367)) ([b0deb89](https://github.com/xiangnan0811/xirang/commit/b0deb897e2a07dba4840bb66607b26f3f1788a58))

## [0.44.6](https://github.com/xiangnan0811/xirang/compare/v0.44.5...v0.44.6) (2026-07-10)


### 🐛 Bug Fixes

* **frontend:** remediate audit findings A1/A2/A3/P1/P2 ([#365](https://github.com/xiangnan0811/xirang/issues/365)) ([a3630c8](https://github.com/xiangnan0811/xirang/commit/a3630c82c247ce0c7e3d46a8d565b66c80c9db45))

## [0.44.5](https://github.com/xiangnan0811/xirang/compare/v0.44.4...v0.44.5) (2026-07-09)


### 🐛 Bug Fixes

* **frontend:** polish console accessibility and motion ([bbe1778](https://github.com/xiangnan0811/xirang/commit/bbe1778b9737e41b89b3ce8561c808ebff5b507c))

## [0.44.4](https://github.com/xiangnan0811/xirang/compare/v0.44.3...v0.44.4) (2026-07-01)


### 🐛 Bug Fixes

* **web:** remediate frontend audit findings ([0d36eec](https://github.com/xiangnan0811/xirang/commit/0d36eece90468f473d7bee599f39e67192da1045))

## [0.44.3](https://github.com/xiangnan0811/xirang/compare/v0.44.2...v0.44.3) (2026-06-08)


### 🐛 Bug Fixes

* harden audited workflows ([#317](https://github.com/xiangnan0811/xirang/issues/317)) ([925b290](https://github.com/xiangnan0811/xirang/commit/925b2907252a0e3c45a66f3bdc3484e091c026d1))

## [0.44.2](https://github.com/xiangnan0811/xirang/compare/v0.44.1...v0.44.2) (2026-06-05)


### 🐛 Bug Fixes

* **build:** upgrade Go 1.26.3→1.26.4 to fix CVE-2026-42504 ([#313](https://github.com/xiangnan0811/xirang/issues/313)) ([0d3c488](https://github.com/xiangnan0811/xirang/commit/0d3c488156d8ffa99960fa6f5239f13d491b2395))


### 📚 Documentation

* sync documentation with actual codebase state ([#311](https://github.com/xiangnan0811/xirang/issues/311)) ([64453a6](https://github.com/xiangnan0811/xirang/commit/64453a6ea83fd0014e5c69a0bbeb545723ce9515))

## [0.44.1](https://github.com/xiangnan0811/xirang/compare/v0.44.0...v0.44.1) (2026-06-05)


### 🐛 Bug Fixes

* **ci:** make govulncheck/npm-audit non-fatal in local parity script ([#309](https://github.com/xiangnan0811/xirang/issues/309)) ([740bf74](https://github.com/xiangnan0811/xirang/commit/740bf74e2a9a5d6241d294b316bb1949ed438518))

## [0.44.0](https://github.com/xiangnan0811/xirang/compare/v0.43.37...v0.44.0) (2026-06-05)


### ✨ Features

* **login:** 添加登录锁定倒计时显示 ([#289](https://github.com/xiangnan0811/xirang/issues/289)) ([44b4e54](https://github.com/xiangnan0811/xirang/commit/44b4e5489315f916fa00b411607f587e0c73b3b6))
* **service:** 扩展 integration service + A11y 微调 ([#305](https://github.com/xiangnan0811/xirang/issues/305)) ([7790d09](https://github.com/xiangnan0811/xirang/commit/7790d09f3714cf93335acef548d5eaa7898041fa))
* **test:** 搭建 MSW (Mock Service Worker) 基础设施 ([#306](https://github.com/xiangnan0811/xirang/issues/306)) ([d2d432d](https://github.com/xiangnan0811/xirang/commit/d2d432d1617e31127bcce996b55db6954a8919a7))


### 🐛 Bug Fixes

* **config:** 使用标准 Response 信封替换 gin.H 非标准格式 ([#287](https://github.com/xiangnan0811/xirang/issues/287)) ([139f44c](https://github.com/xiangnan0811/xirang/commit/139f44c474536eaf66bcb5bc666f1dd345601758))

## [0.43.37](https://github.com/xiangnan0811/xirang/compare/v0.43.36...v0.43.37) (2026-06-04)


### 🐛 Bug Fixes

* 全方位代码审查问题修复（安全/质量/前端/数据库/测试/部署/文档） ([1a9b9f7](https://github.com/xiangnan0811/xirang/commit/1a9b9f7fae4e0c2c174041c5681ccf3931ec4199))

## [0.43.36](https://github.com/xiangnan0811/xirang/compare/v0.43.35...v0.43.36) (2026-05-26)


### 🐛 Bug Fixes

* **security:** add misoperation guardrails ([#275](https://github.com/xiangnan0811/xirang/issues/275)) ([a60d6e4](https://github.com/xiangnan0811/xirang/commit/a60d6e422c726306c00e8ee521fe95b022977fd0))

## [0.43.35](https://github.com/xiangnan0811/xirang/compare/v0.43.34...v0.43.35) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report weak local hardening defaults ([#273](https://github.com/xiangnan0811/xirang/issues/273)) ([cd71bdc](https://github.com/xiangnan0811/xirang/commit/cd71bdc65057c397bbef1f5cf5bb1ddd0f305f56))

## [0.43.34](https://github.com/xiangnan0811/xirang/compare/v0.43.33...v0.43.34) (2026-05-25)


### 🐛 Bug Fixes

* **security:** improve risk summary scanability ([454b2e9](https://github.com/xiangnan0811/xirang/commit/454b2e9289595a841930ee243abff03b3d26d492))

## [0.43.33](https://github.com/xiangnan0811/xirang/compare/v0.43.32...v0.43.33) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report admin recovery posture ([3df4663](https://github.com/xiangnan0811/xirang/commit/3df46637a4968bed63830ba645c2014021f29547))

## [0.43.32](https://github.com/xiangnan0811/xirang/compare/v0.43.31...v0.43.32) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report backup restore posture ([#267](https://github.com/xiangnan0811/xirang/issues/267)) ([6eb146c](https://github.com/xiangnan0811/xirang/commit/6eb146c2544fbc8d1fb52016976ae97261de1239))

## [0.43.31](https://github.com/xiangnan0811/xirang/compare/v0.43.30...v0.43.31) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report deployment secret posture ([#265](https://github.com/xiangnan0811/xirang/issues/265)) ([46bfe0e](https://github.com/xiangnan0811/xirang/commit/46bfe0ed6d9ca5570cc76e2e74c3d9194ae8153d))

## [0.43.30](https://github.com/xiangnan0811/xirang/compare/v0.43.29...v0.43.30) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report audit log integrity posture ([#263](https://github.com/xiangnan0811/xirang/issues/263)) ([ac720bc](https://github.com/xiangnan0811/xirang/commit/ac720bc6db7b11b312787fd80d3f6db15d380f66))

## [0.43.29](https://github.com/xiangnan0811/xirang/compare/v0.43.28...v0.43.29) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report SSH host-key trust posture ([c6590eb](https://github.com/xiangnan0811/xirang/commit/c6590ebbe76b8de7525c14c419a99e6b3688d143))

## [0.43.28](https://github.com/xiangnan0811/xirang/compare/v0.43.27...v0.43.28) (2026-05-25)


### 🐛 Bug Fixes

* **security:** report privileged users without 2FA ([d593771](https://github.com/xiangnan0811/xirang/commit/d59377106af205446fd622fafb7863b5a9880631))

## [0.43.27](https://github.com/xiangnan0811/xirang/compare/v0.43.26...v0.43.27) (2026-05-25)


### 🐛 Bug Fixes

* **security:** clear SSH key import secrets on close ([329f695](https://github.com/xiangnan0811/xirang/commit/329f6955fb47a30640ec432014bd9dfd870acbdd))

## [0.43.26](https://github.com/xiangnan0811/xirang/compare/v0.43.25...v0.43.26) (2026-05-25)


### 🐛 Bug Fixes

* **security:** harden anomaly snapshot logging ([#255](https://github.com/xiangnan0811/xirang/issues/255)) ([c65fc33](https://github.com/xiangnan0811/xirang/commit/c65fc33be3b40bfa43cf5978993daaf83b1db7d0))

## [0.43.25](https://github.com/xiangnan0811/xirang/compare/v0.43.24...v0.43.25) (2026-05-24)


### 🐛 Bug Fixes

* **security:** harden file browser residuals ([025e40f](https://github.com/xiangnan0811/xirang/commit/025e40f3c1b79cbd58c770586e3dd86d7261ca84))

## [0.43.24](https://github.com/xiangnan0811/xirang/compare/v0.43.23...v0.43.24) (2026-05-24)


### 🐛 Bug Fixes

* **security:** redact nginx access log queries ([67561f9](https://github.com/xiangnan0811/xirang/commit/67561f94a37ac714a2d343928f511be4dfc29e8e))

## [0.43.23](https://github.com/xiangnan0811/xirang/compare/v0.43.22...v0.43.23) (2026-05-24)


### 🐛 Bug Fixes

* **security:** sanitize task read responses ([0ac703e](https://github.com/xiangnan0811/xirang/commit/0ac703ee60486dee89cb21256ec175453320bf66))

## [0.43.22](https://github.com/xiangnan0811/xirang/compare/v0.43.21...v0.43.22) (2026-05-24)


### 🐛 Bug Fixes

* **security:** hide snapshot indexer command output ([ca13535](https://github.com/xiangnan0811/xirang/commit/ca135358a9ee4d2b0e2277170b9f2c9468d80fca))

## [0.43.21](https://github.com/xiangnan0811/xirang/compare/v0.43.20...v0.43.21) (2026-05-24)


### 🐛 Bug Fixes

* **security:** sanitize websocket log backfill ([913cdae](https://github.com/xiangnan0811/xirang/commit/913cdae3bbef1c75b5cd8dfbf1dc686160807af5))

## [0.43.20](https://github.com/xiangnan0811/xirang/compare/v0.43.19...v0.43.20) (2026-05-24)


### 🐛 Bug Fixes

* **security:** sanitize legacy task evidence reads ([de81b54](https://github.com/xiangnan0811/xirang/commit/de81b54caf6e5e394f84a816f778a3ba8c1fe5bb))

## [0.43.19](https://github.com/xiangnan0811/xirang/compare/v0.43.18...v0.43.19) (2026-05-24)


### 🐛 Bug Fixes

* **security:** sanitize diagnostic evidence ([fc26854](https://github.com/xiangnan0811/xirang/commit/fc268540ef0e7ca70ace7bf8dbb391095e392d3f))

## [0.43.18](https://github.com/xiangnan0811/xirang/compare/v0.43.17...v0.43.18) (2026-05-23)


### 🐛 Bug Fixes

* **security:** sanitize node log evidence ([ae86ebc](https://github.com/xiangnan0811/xirang/commit/ae86ebcfe2958d93c529c8e74a8e8004ef23c0c0))

## [0.43.17](https://github.com/xiangnan0811/xirang/compare/v0.43.16...v0.43.17) (2026-05-23)


### 🐛 Bug Fixes

* **security:** sanitize task runtime evidence ([1e76ae4](https://github.com/xiangnan0811/xirang/commit/1e76ae48e27c4b346bba9fc4c50d2b94125e20a1))

## [0.43.16](https://github.com/xiangnan0811/xirang/compare/v0.43.15...v0.43.16) (2026-05-23)


### 🐛 Bug Fixes

* **security:** sanitize integration credential surfaces ([#235](https://github.com/xiangnan0811/xirang/issues/235)) ([e1dcdc9](https://github.com/xiangnan0811/xirang/commit/e1dcdc9f66b5475324a2afb8fe9c2d05f9985cf1))

## [0.43.15](https://github.com/xiangnan0811/xirang/compare/v0.43.14...v0.43.15) (2026-05-23)


### 🐛 Bug Fixes

* **security:** centralize app profile credential access ([#233](https://github.com/xiangnan0811/xirang/issues/233)) ([6e786e8](https://github.com/xiangnan0811/xirang/commit/6e786e8f811ab7202891cf5cfb04bf1c1df38f28))

## [0.43.14](https://github.com/xiangnan0811/xirang/compare/v0.43.13...v0.43.14) (2026-05-23)


### 🐛 Bug Fixes

* **security:** centralize restic repository access ([9ec737c](https://github.com/xiangnan0811/xirang/commit/9ec737cb3776e492ff022c3e530b0cb0f646041e))

## [0.43.13](https://github.com/xiangnan0811/xirang/compare/v0.43.12...v0.43.13) (2026-05-22)


### 🐛 Bug Fixes

* **security:** route executor ssh through local provider ([ca37eda](https://github.com/xiangnan0811/xirang/commit/ca37edab5a6777eea5c2834da4a407a8cef8b196))

## [0.43.12](https://github.com/xiangnan0811/xirang/compare/v0.43.11...v0.43.12) (2026-05-22)


### 🐛 Bug Fixes

* **security:** add local credential provider seam ([3df0a29](https://github.com/xiangnan0811/xirang/commit/3df0a299e411d7ebbb1d17158668669e2440a77d))

## [0.43.11](https://github.com/xiangnan0811/xirang/compare/v0.43.10...v0.43.11) (2026-05-22)


### 🐛 Bug Fixes

* **security:** close p3 grant review gaps ([2e30281](https://github.com/xiangnan0811/xirang/commit/2e30281b75eff061e8d2682c482ffa2b3ec8945b))

## [0.43.10](https://github.com/xiangnan0811/xirang/compare/v0.43.9...v0.43.10) (2026-05-22)


### 🐛 Bug Fixes

* **security:** enforce owned resource grant semantics ([a7ed3ca](https://github.com/xiangnan0811/xirang/commit/a7ed3ca9e7a5a24330c134bec9a8d945a5300dc2))

## [0.43.9](https://github.com/xiangnan0811/xirang/compare/v0.43.8...v0.43.9) (2026-05-22)


### 🐛 Bug Fixes

* **security:** add admin grant status list ([fd25d45](https://github.com/xiangnan0811/xirang/commit/fd25d45deb54c7bfd298de4ac17c87119b6e10fc))

## [0.43.8](https://github.com/xiangnan0811/xirang/compare/v0.43.7...v0.43.8) (2026-05-22)


### 🐛 Bug Fixes

* **security:** gate task restore with JIT grants ([f832359](https://github.com/xiangnan0811/xirang/commit/f832359dd910c9a018d9431a44bc190404413a43))

## [0.43.7](https://github.com/xiangnan0811/xirang/compare/v0.43.6...v0.43.7) (2026-05-21)


### 🐛 Bug Fixes

* **security:** gate snapshot restore with JIT grants ([#217](https://github.com/xiangnan0811/xirang/issues/217)) ([ef8a0a7](https://github.com/xiangnan0811/xirang/commit/ef8a0a7cf1ffeedf8ba6b7b8399622098175fa09))

## [0.43.6](https://github.com/xiangnan0811/xirang/compare/v0.43.5...v0.43.6) (2026-05-21)


### 🐛 Bug Fixes

* **security:** gate sensitive config export with JIT grants ([cea7d9b](https://github.com/xiangnan0811/xirang/commit/cea7d9bb26e5e80182e88b46595a228ddeed24bb))

## [0.43.5](https://github.com/xiangnan0811/xirang/compare/v0.43.4...v0.43.5) (2026-05-21)


### 🐛 Bug Fixes

* **security:** gate config import with JIT grants ([348c616](https://github.com/xiangnan0811/xirang/commit/348c6169594c8e4ed66b1564b06786a85dcb9b0d))
* **trellis:** fill follow-up journal placeholders ([5db6b21](https://github.com/xiangnan0811/xirang/commit/5db6b21857a94bc27bad50f97e3582942ec8b85c))

## [0.43.4](https://github.com/xiangnan0811/xirang/compare/v0.43.3...v0.43.4) (2026-05-21)


### 🐛 Bug Fixes

* **trellis:** repair Docker CVE task context paths ([f98dc31](https://github.com/xiangnan0811/xirang/commit/f98dc318b716e5b068c6f4146efb4535b4868fc9))

## [0.43.3](https://github.com/xiangnan0811/xirang/compare/v0.43.2...v0.43.3) (2026-05-21)


### 🐛 Bug Fixes

* **docker:** update runtime base for rsync CVE ([61b9112](https://github.com/xiangnan0811/xirang/commit/61b9112bcad96a541a23d720377d0be6757935ee))

## [0.43.2](https://github.com/xiangnan0811/xirang/compare/v0.43.1...v0.43.2) (2026-05-21)


### 🐛 Bug Fixes

* **trellis:** fill archived path repair journal ([82df5b0](https://github.com/xiangnan0811/xirang/commit/82df5b0bc088d4fb00d1fb0de47e73347072eee9))

## [0.43.1](https://github.com/xiangnan0811/xirang/compare/v0.43.0...v0.43.1) (2026-05-21)


### 🐛 Bug Fixes

* **trellis:** repair archived P2 context paths ([21ed73f](https://github.com/xiangnan0811/xirang/commit/21ed73f33f1b0bfd5b0c393913005c664e51bf25))

## [0.43.0](https://github.com/xiangnan0811/xirang/compare/v0.42.0...v0.43.0) (2026-05-20)


### ✨ Features

* **security:** add terminal credential access grants ([ec8e13a](https://github.com/xiangnan0811/xirang/commit/ec8e13ad960bda63dddc74dd4191a3383c6f68f7))

## [0.42.0](https://github.com/xiangnan0811/xirang/compare/v0.41.0...v0.42.0) (2026-05-20)


### ✨ Features

* **security:** add step-up auth for high-risk operations ([55faa35](https://github.com/xiangnan0811/xirang/commit/55faa354ba3fcf05d96fd9807d6baab8179b6627))

## [0.41.0](https://github.com/xiangnan0811/xirang/compare/v0.40.0...v0.41.0) (2026-05-20)


### ✨ Features

* **security:** add credential audit review UI ([5d257bf](https://github.com/xiangnan0811/xirang/commit/5d257bf93d982f5748ca07a546e41d280caeddee))

## [0.40.0](https://github.com/xiangnan0811/xirang/compare/v0.39.0...v0.40.0) (2026-05-19)


### ✨ Features

* **security:** extend credential audit coverage ([#195](https://github.com/xiangnan0811/xirang/issues/195)) ([e92618b](https://github.com/xiangnan0811/xirang/commit/e92618b52518f0b02ac6cd25cc4d65e40d392f3c))

## [0.39.0](https://github.com/xiangnan0811/xirang/compare/v0.38.2...v0.39.0) (2026-05-19)


### ✨ Features

* **security:** add SSH key least-privilege audit ([#193](https://github.com/xiangnan0811/xirang/issues/193)) ([ecea8b6](https://github.com/xiangnan0811/xirang/commit/ecea8b672d08c205b5cbe292ab45b289e7104ce6))

## [0.38.2](https://github.com/xiangnan0811/xirang/compare/v0.38.1...v0.38.2) (2026-05-18)


### 🐛 Bug Fixes

* **security:** harden credential blast radius ([#191](https://github.com/xiangnan0811/xirang/issues/191)) ([f1a7016](https://github.com/xiangnan0811/xirang/commit/f1a701634a907de85efa35e8d1c0cfd19899def8))

## [0.38.1](https://github.com/xiangnan0811/xirang/compare/v0.38.0...v0.38.1) (2026-05-18)


### 🐛 Bug Fixes

* **trust:** harden Trust Ops review findings ([8a08987](https://github.com/xiangnan0811/xirang/commit/8a089877d82541686b0de5e1c645ae347e25a2f4))

## [0.38.0](https://github.com/xiangnan0811/xirang/compare/v0.37.0...v0.38.0) (2026-05-18)


### ✨ Features

* **web:** add trusted demo mode ([#186](https://github.com/xiangnan0811/xirang/issues/186)) ([05811ac](https://github.com/xiangnan0811/xirang/commit/05811ac41e8d5a610e1cdb5edcdb4ee871bb3d95))

## [0.37.0](https://github.com/xiangnan0811/xirang/compare/v0.36.0...v0.37.0) (2026-05-18)


### ✨ Features

* **overview:** add health incident timeline ([#184](https://github.com/xiangnan0811/xirang/issues/184)) ([a9989b7](https://github.com/xiangnan0811/xirang/commit/a9989b73a05188ca68870f10b662fa454ee6ee64))

## [0.36.0](https://github.com/xiangnan0811/xirang/compare/v0.35.0...v0.36.0) (2026-05-17)


### ✨ Features

* **nodes:** add SSH fleet doctor ([33e2b77](https://github.com/xiangnan0811/xirang/commit/33e2b7716834f262098ff789a23d816686a5a08c))

## [0.35.0](https://github.com/xiangnan0811/xirang/compare/v0.34.0...v0.35.0) (2026-05-17)


### ✨ Features

* **backup:** add confidence center ([#180](https://github.com/xiangnan0811/xirang/issues/180)) ([66afbc2](https://github.com/xiangnan0811/xirang/commit/66afbc2bb1d145feff6b0116f536ef56c1915170))

## [0.34.0](https://github.com/xiangnan0811/xirang/compare/v0.33.1...v0.34.0) (2026-05-17)


### ✨ Features

* **backup:** record restore drill evidence ([6312f7f](https://github.com/xiangnan0811/xirang/commit/6312f7f26bbf7a7c6dee1eed55a42d03c30ab481))
* **backup:** record restore drill evidence ([#178](https://github.com/xiangnan0811/xirang/issues/178)) ([6312f7f](https://github.com/xiangnan0811/xirang/commit/6312f7f26bbf7a7c6dee1eed55a42d03c30ab481))

## [0.33.1](https://github.com/xiangnan0811/xirang/compare/v0.33.0...v0.33.1) (2026-05-16)


### 📚 Documentation

* refresh open-source documentation ([#175](https://github.com/xiangnan0811/xirang/issues/175)) ([c030f93](https://github.com/xiangnan0811/xirang/commit/c030f93b95dffef9d34ce424eb192e1de2ab6f36))

## [0.33.0](https://github.com/xiangnan0811/xirang/compare/v0.32.0...v0.33.0) (2026-05-15)


### ✨ Features

* **web:** add CPU peak clipping view ([cb31013](https://github.com/xiangnan0811/xirang/commit/cb31013950d2e5ebd7fffb31b59b6ec8b821ad79))

## [0.32.0](https://github.com/xiangnan0811/xirang/compare/v0.31.3...v0.32.0) (2026-05-15)


### ✨ Features

* **alerts:** add bulk alert resolution ([#171](https://github.com/xiangnan0811/xirang/issues/171)) ([6734bb6](https://github.com/xiangnan0811/xirang/commit/6734bb6eb253a4b505b3336e5fbfd398654b8cc9))

## [0.31.3](https://github.com/xiangnan0811/xirang/compare/v0.31.2...v0.31.3) (2026-05-14)


### 🐛 Bug Fixes

* **backend:** grant service monitor permissions ([de1a76e](https://github.com/xiangnan0811/xirang/commit/de1a76e757a66367af2132f908e3a65ef843f4dc))

## [0.31.2](https://github.com/xiangnan0811/xirang/compare/v0.31.1...v0.31.2) (2026-05-14)


### 📚 Documentation

* align Docker Hub namespace truth ([20bcfd8](https://github.com/xiangnan0811/xirang/commit/20bcfd83e09ba3e728ee27ee98669c654fd400e1))

## [0.31.1](https://github.com/xiangnan0811/xirang/compare/v0.31.0...v0.31.1) (2026-05-14)


### ⚡ Performance

* **web:** lazy-load locale resources ([#164](https://github.com/xiangnan0811/xirang/issues/164)) ([7ee2646](https://github.com/xiangnan0811/xirang/commit/7ee2646bcc739e19df9592f3b7df69d8669123ab))

## [0.31.0](https://github.com/xiangnan0811/xirang/compare/v0.30.0...v0.31.0) (2026-05-13)


### ✨ Features

* **web:** refine remaining workbench pages ([18e0557](https://github.com/xiangnan0811/xirang/commit/18e055787ce5e51984cb98d2c6307652c4a9e269))

## [0.30.0](https://github.com/xiangnan0811/xirang/compare/v0.29.4...v0.30.0) (2026-05-13)


### ✨ Features

* **web:** refine secondary workbench pages ([#160](https://github.com/xiangnan0811/xirang/issues/160)) ([d262d96](https://github.com/xiangnan0811/xirang/commit/d262d96effa223a1c36f03e7252788a5d0793673))

## [0.29.4](https://github.com/xiangnan0811/xirang/compare/v0.29.3...v0.29.4) (2026-05-13)


### 🐛 Bug Fixes

* **web:** eliminate frontend lint warnings ([1261a8c](https://github.com/xiangnan0811/xirang/commit/1261a8c5e5bd3c75fb935b3a33551fb0982f4dda))

## [0.29.3](https://github.com/xiangnan0811/xirang/compare/v0.29.2...v0.29.3) (2026-05-13)


### 🐛 Bug Fixes

* **ci:** scan Docker digests by platform ([755b1d9](https://github.com/xiangnan0811/xirang/commit/755b1d951269b75f05a63378e43fd20d61be6430))

## [0.29.2](https://github.com/xiangnan0811/xirang/compare/v0.29.1...v0.29.2) (2026-05-13)


### 🐛 Bug Fixes

* **ci:** split Docker publish by platform ([24d8ab3](https://github.com/xiangnan0811/xirang/commit/24d8ab374065911ed1d6d13ea8556ee1d4e2f9e2))

## [0.29.1](https://github.com/xiangnan0811/xirang/compare/v0.29.0...v0.29.1) (2026-05-13)


### 🐛 Bug Fixes

* **docker:** align Go builder image version ([171bc21](https://github.com/xiangnan0811/xirang/commit/171bc2147168915775a0899071f2e82a3881230f))

## [0.29.0](https://github.com/xiangnan0811/xirang/compare/v0.28.3...v0.29.0) (2026-05-13)


### ✨ Features

* **web:** refine console workbench UX ([6eac43b](https://github.com/xiangnan0811/xirang/commit/6eac43b990570d2d6af429c8613ebe3820e84e15))

## [0.28.3](https://github.com/xiangnan0811/xirang/compare/v0.28.2...v0.28.3) (2026-05-07)


### 🐛 Bug Fixes

* repair backups page rendering and automation RBAC ([82891cd](https://github.com/xiangnan0811/xirang/commit/82891cd0a5df0656002ad657a1385aeeee445f3d))

## [0.28.2](https://github.com/xiangnan0811/xirang/compare/v0.28.1...v0.28.2) (2026-05-07)


### 🐛 Bug Fixes

* allow admin app credential management ([a74e26d](https://github.com/xiangnan0811/xirang/commit/a74e26de64ffaca3782cbd30d713b6bfa0a76072))

## [0.28.1](https://github.com/xiangnan0811/xirang/compare/v0.28.0...v0.28.1) (2026-05-06)


### 🐛 Bug Fixes

* comprehensive project audit and workflow hardening ([2505919](https://github.com/xiangnan0811/xirang/commit/2505919f9f6785219358dd974d28921e7d949e9b))

## [0.28.0](https://github.com/xiangnan0811/xirang/compare/v0.27.0...v0.28.0) (2026-05-06)


### ✨ Features

* **backup:** HTTP/TCP Uptime 探测 + Status Page ([#138](https://github.com/xiangnan0811/xirang/issues/138)) ([3260bae](https://github.com/xiangnan0811/xirang/commit/3260bae90e557d2842d4c8006e844341a7c75a81))

## [0.27.0](https://github.com/xiangnan0811/xirang/compare/v0.26.0...v0.27.0) (2026-05-06)


### ✨ Features

* **backup:** 事件触发-动作编排 (Event-Trigger Automation) ([#136](https://github.com/xiangnan0811/xirang/issues/136)) ([129dce0](https://github.com/xiangnan0811/xirang/commit/129dce0aa9f74c891348018ec9dcdd995a72c8d3))

## [0.26.0](https://github.com/xiangnan0811/xirang/compare/v0.25.0...v0.26.0) (2026-05-06)


### ✨ Features

* **backup:** RPO/RTO 目标 + GFS 保留策略 ([#134](https://github.com/xiangnan0811/xirang/issues/134)) ([915de3a](https://github.com/xiangnan0811/xirang/commit/915de3ab204767289b782a57dcc707520129beb2))

## [0.25.0](https://github.com/xiangnan0811/xirang/compare/v0.24.0...v0.25.0) (2026-05-06)


### ✨ Features

* **backup:** 跨快照内容搜索 (Snapshot File Search) ([#132](https://github.com/xiangnan0811/xirang/issues/132)) ([dfeac6b](https://github.com/xiangnan0811/xirang/commit/dfeac6b6ab5db6f0b7d8961563cef9c5e8630094))

## [0.24.0](https://github.com/xiangnan0811/xirang/compare/v0.23.0...v0.24.0) (2026-05-06)


### ✨ Features

* **backup:** 不可变备份 (Immutable Backup) ([#130](https://github.com/xiangnan0811/xirang/issues/130)) ([59d0994](https://github.com/xiangnan0811/xirang/commit/59d099402fb0b76e63bb2c99f6acf03800482ef7))

## [0.23.0](https://github.com/xiangnan0811/xirang/compare/v0.22.1...v0.23.0) (2026-05-06)


### ✨ Features

* **backup:** 快照异常变更检测 (Anomaly Snapshot Diff Detection) ([#128](https://github.com/xiangnan0811/xirang/issues/128)) ([17287b7](https://github.com/xiangnan0811/xirang/commit/17287b72e819503c930e54a358f3b3a6298fb23b))

## [0.22.1](https://github.com/xiangnan0811/xirang/compare/v0.22.0...v0.22.1) (2026-05-06)


### 🐛 Bug Fixes

* **backend:** ALLOW_DIRTY_STARTUP 对 golang-migrate 内部 dirty 检查无效 ([#126](https://github.com/xiangnan0811/xirang/issues/126)) ([e7d6fe8](https://github.com/xiangnan0811/xirang/commit/e7d6fe8b36a9abedc8cd3575bdefccec12d53923))

## [0.22.0](https://github.com/xiangnan0811/xirang/compare/v0.21.0...v0.22.0) (2026-05-05)


### ✨ Features

* **backup:** 自动恢复演练 (Recovery Drill) ([#124](https://github.com/xiangnan0811/xirang/issues/124)) ([87bf80c](https://github.com/xiangnan0811/xirang/commit/87bf80cfd2e91061dd81f78568d987050bbe3268))

## [0.21.0](https://github.com/xiangnan0811/xirang/compare/v0.20.0...v0.21.0) (2026-05-05)


### ✨ Features

* **backup:** 应用感知备份 (App-Aware Backup Profiles) ([#122](https://github.com/xiangnan0811/xirang/issues/122)) ([783f7a8](https://github.com/xiangnan0811/xirang/commit/783f7a8b7fe776c2e72c21a6c510c3f8eb2f2e2c))

## [0.20.0](https://github.com/xiangnan0811/xirang/compare/v0.19.5...v0.20.0) (2026-05-05)


### ✨ Features

* **web:** Wave 4 a11y 全审 (vitest-axe + eslint-jsx-a11y + 真违规修复 + spec) ([#119](https://github.com/xiangnan0811/xirang/issues/119)) ([427dd42](https://github.com/xiangnan0811/xirang/commit/427dd427def47ebf67da9978e583cfb4a35155a1))

## [0.19.5](https://github.com/xiangnan0811/xirang/compare/v0.19.4...v0.19.5) (2026-05-05)


### 📚 Documentation

* **spec:** backend quality-guidelines 加测试 fixture 凭据命名约定 ([#114](https://github.com/xiangnan0811/xirang/issues/114)) ([676517d](https://github.com/xiangnan0811/xirang/commit/676517d430068543c6666c5e070f43c67078279b))

## [0.19.4](https://github.com/xiangnan0811/xirang/compare/v0.19.3...v0.19.4) (2026-05-05)


### 🐛 Bug Fixes

* **ci:** trivy-action [@0](https://github.com/0).28.0 → [@v0](https://github.com/v0).36.0 修复 release publish 失败 ([#112](https://github.com/xiangnan0811/xirang/issues/112)) ([47e533b](https://github.com/xiangnan0811/xirang/commit/47e533b9bbefa31fe8ca7f56169645f2e330b0a7))

## [0.19.3](https://github.com/xiangnan0811/xirang/compare/v0.19.2...v0.19.3) (2026-05-05)


### 🐛 Bug Fixes

* Wave 2 全方位审查整改 (5 PR / migration 加固 / metrics 鉴权 / i18n / 文档 / 后端核心) ([#110](https://github.com/xiangnan0811/xirang/issues/110)) ([27ee709](https://github.com/xiangnan0811/xirang/commit/27ee709cc6475df78d8f49e297f9838ac4f05cff))

## [0.19.2](https://github.com/xiangnan0811/xirang/compare/v0.19.1...v0.19.2) (2026-05-04)


### Bug Fixes

* Wave 0 安全/稳定性/文档整改（基于全方位审查后实读复核清单） ([#105](https://github.com/xiangnan0811/xirang/issues/105)) ([6556214](https://github.com/xiangnan0811/xirang/commit/6556214f644f572bdfc916c734ab7fc886e7fbbf))
* Wave 1 清理 Wave 0 Out-of-Scope 三项 (B-2 SFTP RealPath / B-8 UTC 迁移 / F-3 logs 虚拟化) ([#108](https://github.com/xiangnan0811/xirang/issues/108)) ([b59f7d8](https://github.com/xiangnan0811/xirang/commit/b59f7d8eda193b90bed47fc5a408661d32ab8778))


**升级注意（必读）**：

- 本版本包含数据库迁移 `000050_utc_cutover`，将所有时间列从本地时间（默认 +8 / Asia/Shanghai）一次性平移为 UTC。该迁移**不可幂等执行**——重复运行会让时间偏移翻倍，造成永久数据损坏。
- 升级前**必须**先停服、备份并确认迁移排障步骤；当前运维说明见 `docs/deployment.md` 的迁移 dirty 状态排障与 UTC 时间戳约定。
- 当前 SQL 仅适配 `+8` 时区部署。其他时区的部署需 fork 该 migration 自行调整 hour 偏移量。
- 升级后若发现时间显示异常（前端显示晚 8 小时等）属于浏览器侧 timezone 解析问题，不是数据回归——客户端应负责把 UTC ISO 时间格式化为本地展示。

**安全修复亮点**：

- 文件浏览器：远端 SFTP `RealPath` 校验闭环 symlink 逃逸（#108，B-2）。
- 命令注入：`ShellEscape` 单引号包裹 + 16 类对抗性测试 + `validatePathChars` 拒控制字符（#105）。
- 任务执行：`TASK_MAX_EXECUTION_SECONDS` 全局超时兜底，防 executor 卡死导致 goroutine 泄漏（#105）。
- 加密字段类型：`Integration.endpoint` 由 `VARCHAR(255)` 升级为 `TEXT`（migration `000048`），消除长 webhook URL 加密后被截断的风险（#105）。

**部署/运维加固**：

- 容器镜像新增 `tzdata`、`HEALTHCHECK`、日志轮转支持；建议显式设置 `TZ=Asia/Shanghai`（参见 `docs/env-vars.md` §15）。
- 新增 `LOG_FILE` 双写：日志同时写入 stdout 和文件（PR-A in #105）。
- 异常告警通知由 `ANOMALY_ALERTS_ENABLED` 控制，默认关闭；事件仍正常入库。

## [0.19.1](https://github.com/xiangnan0811/xirang/compare/v0.19.0...v0.19.1) (2026-05-02)


### Bug Fixes

* **backend:** make anomaly alerts opt-in by default ([be0d249](https://github.com/xiangnan0811/xirang/commit/be0d2491963434d348364d7c888c73b56bc1ee5a))

## [0.19.0](https://github.com/xiangnan0811/xirang/compare/v0.18.4...v0.19.0) (2026-04-28)


### Features

* **backend:** Wave 2 prep - 暴露 V1 加密残留监控接口 ([#97](https://github.com/xiangnan0811/xirang/issues/97)) ([d3908cc](https://github.com/xiangnan0811/xirang/commit/d3908cce49f90ff362f757f93701201cac454bb2))

## [0.18.4](https://github.com/xiangnan0811/xirang/compare/v0.18.3...v0.18.4) (2026-04-27)


### Bug Fixes

* **task-test:** 修复 openManagerTestDB 的 SQLite 共享内存库 flake ([#88](https://github.com/xiangnan0811/xirang/issues/88)) ([050e4a0](https://github.com/xiangnan0811/xirang/commit/050e4a0c4e85de40830a53f84a82392d727c68b6))

## [0.18.3](https://github.com/xiangnan0811/xirang/compare/v0.18.2...v0.18.3) (2026-04-27)


### Bug Fixes

* **backend:** 策略 target_path 警告分支返回标准信封，修复策略开关白屏 ([#87](https://github.com/xiangnan0811/xirang/issues/87)) ([2bfa457](https://github.com/xiangnan0811/xirang/commit/2bfa4575d699d6f15c67b9fab49af12b5714bb78))

## [0.18.2](https://github.com/xiangnan0811/xirang/compare/v0.18.1...v0.18.2) (2026-04-27)


### Bug Fixes

* **backend:** 消除启动期 6 条 SLOW SQL（DSN PRAGMAs + node_logs 复合索引） ([#85](https://github.com/xiangnan0811/xirang/issues/85)) ([95fd6e0](https://github.com/xiangnan0811/xirang/commit/95fd6e08102eea90124ab3c921a5ab95adb662cd))

## [0.18.1](https://github.com/xiangnan0811/xirang/compare/v0.18.0...v0.18.1) (2026-04-27)


### Bug Fixes

* **backend:** rename legacy policies.bw_limit column on startup ([#83](https://github.com/xiangnan0811/xirang/issues/83)) ([1d05d6e](https://github.com/xiangnan0811/xirang/commit/1d05d6eeeb8076b9b2164b04f97d76d9f7e1256e))

## [0.18.0](https://github.com/xiangnan0811/xirang/compare/v0.17.7...v0.18.0) (2026-04-27)


### Features

* **metrics:** add Prometheus remote-write sink ([#80](https://github.com/xiangnan0811/xirang/issues/80)) ([1911502](https://github.com/xiangnan0811/xirang/commit/1911502bc3653844cdd9d8e92fefa1b345ac010c))

## [0.17.7](https://github.com/xiangnan0811/xirang/compare/v0.17.6...v0.17.7) (2026-04-27)


### Bug Fixes

* **alerts:** add slo_id column with backfill ([#77](https://github.com/xiangnan0811/xirang/issues/77)) ([03b9e3d](https://github.com/xiangnan0811/xirang/commit/03b9e3ddbb663457ac7cbaf4877cea15c926b46a))
* **alerts:** split group_info into dedicated endpoint ([#79](https://github.com/xiangnan0811/xirang/issues/79)) ([eb1978e](https://github.com/xiangnan0811/xirang/commit/eb1978e70697fe013bb69cdc97edfd652f0a72a4))

## [0.17.6](https://github.com/xiangnan0811/xirang/compare/v0.17.5...v0.17.6) (2026-04-24)


### Bug Fixes

* **metrics:** make aggregator backfill test time-independent ([#67](https://github.com/xiangnan0811/xirang/issues/67)) ([3381f3f](https://github.com/xiangnan0811/xirang/commit/3381f3fd0752abd9b8c318b0cbceb8e2deb905af))

## [0.17.5](https://github.com/xiangnan0811/xirang/compare/v0.17.4...v0.17.5) (2026-04-24)


### Bug Fixes

* **p5:** Phase 5 hardening — security + correctness + chart UX ([#64](https://github.com/xiangnan0811/xirang/issues/64)) ([e199455](https://github.com/xiangnan0811/xirang/commit/e1994555575aa3cc06f19c36b2acaa1739787770))

## [0.17.4](https://github.com/xiangnan0811/xirang/compare/v0.17.3...v0.17.4) (2026-04-23)


### Bug Fixes

* **dashboards:** show Add Panel on empty state + Dialog a11y ([#62](https://github.com/xiangnan0811/xirang/issues/62)) ([314fbb1](https://github.com/xiangnan0811/xirang/commit/314fbb1da91e20bad879f0e0b7c111e683bc32f7))

## [0.17.3](https://github.com/xiangnan0811/xirang/compare/v0.17.2...v0.17.3) (2026-04-23)


### Bug Fixes

* dashboard panel width + nodelogs table name ([#60](https://github.com/xiangnan0811/xirang/issues/60)) ([5955666](https://github.com/xiangnan0811/xirang/commit/59556667962546a2b21ba7011342da3c51e7f702))

## [0.17.2](https://github.com/xiangnan0811/xirang/compare/v0.17.1...v0.17.2) (2026-04-22)


### Bug Fixes

* **dashboards:** emit panel.filters as object on wire ([#58](https://github.com/xiangnan0811/xirang/issues/58)) ([9c46fe3](https://github.com/xiangnan0811/xirang/commit/9c46fe35adf63590d4e68e616413ab27cf74ea46))

## [0.17.1](https://github.com/xiangnan0811/xirang/compare/v0.17.0...v0.17.1) (2026-04-22)


### Bug Fixes

* **dashboards:** replace require() with ESM import in panel-grid ([#56](https://github.com/xiangnan0811/xirang/issues/56)) ([7b0ba64](https://github.com/xiangnan0811/xirang/commit/7b0ba64b4f2f2b26aa0e23d9221afee19eb0b8f1))

## [0.17.0](https://github.com/xiangnan0811/xirang/compare/v0.16.0...v0.17.0) (2026-04-22)


### Features

* **anomaly:** P5f baseline anomaly detection ([#54](https://github.com/xiangnan0811/xirang/issues/54)) ([0587445](https://github.com/xiangnan0811/xirang/commit/058744540e13246774bafd4164936c9b61079eaf))

## [0.16.0](https://github.com/xiangnan0811/xirang/compare/v0.15.1...v0.16.0) (2026-04-21)


### Features

* **escalation:** P5e alert escalation ([#52](https://github.com/xiangnan0811/xirang/issues/52)) ([f1d2e63](https://github.com/xiangnan0811/xirang/commit/f1d2e63ab84d8421d6065891e3857229f8585db6))

## [0.15.1](https://github.com/xiangnan0811/xirang/compare/v0.15.0...v0.15.1) (2026-04-21)


### Bug Fixes

* **deps:** bump pgx/v5 to v5.9.2 (CVE-2026-33816) ([#50](https://github.com/xiangnan0811/xirang/issues/50)) ([183dacd](https://github.com/xiangnan0811/xirang/commit/183dacdfc69801ba9914f91379dc452c541eb012))

## [0.15.0](https://github.com/xiangnan0811/xirang/compare/v0.14.0...v0.15.0) (2026-04-21)


### Features

* **dashboards:** P5d-2 custom dashboards ([#48](https://github.com/xiangnan0811/xirang/issues/48)) ([02652a5](https://github.com/xiangnan0811/xirang/commit/02652a5bf9c21f726c57798e2e3872b9700e76bf))

## [0.14.0](https://github.com/xiangnan0811/xirang/compare/v0.13.0...v0.14.0) (2026-04-21)


### Features

* **nodelogs:** P5c node log aggregation ([#46](https://github.com/xiangnan0811/xirang/issues/46)) ([aeef24b](https://github.com/xiangnan0811/xirang/commit/aeef24b4258ca524c113c82d490fb8f84810e837))

## [0.13.0](https://github.com/xiangnan0811/xirang/compare/v0.12.0...v0.13.0) (2026-04-20)


### Features

* **slo:** P5d-1 SLO engine — availability + success rate ([#44](https://github.com/xiangnan0811/xirang/issues/44)) ([5cc7de8](https://github.com/xiangnan0811/xirang/commit/5cc7de819da026d3402d44cdf9e606999b3ae857))

## [0.12.0](https://github.com/xiangnan0811/xirang/compare/v0.11.0...v0.12.0) (2026-04-20)


### Features

* **alerting:** P5b intelligent alerting — silence + grouping + retry ([#42](https://github.com/xiangnan0811/xirang/issues/42)) ([f81c136](https://github.com/xiangnan0811/xirang/commit/f81c136891468d5037f7d3536f582777d030ded9))

## [0.11.0](https://github.com/xiangnan0811/xirang/compare/v0.10.0...v0.11.0) (2026-04-19)


### Features

* **p5a:** metrics lifecycle — aggregation, forecasting, node detail UI ([#40](https://github.com/xiangnan0811/xirang/issues/40)) ([19f976b](https://github.com/xiangnan0811/xirang/commit/19f976bac00b6a2a73bdffd0c82316da6cda192b))

## [0.10.0](https://github.com/xiangnan0811/xirang/compare/v0.9.0...v0.10.0) (2026-04-17)


### Features

* **web:** Wave 3 · polish (CommandPalette live + UI gallery + primitive tests) ([#36](https://github.com/xiangnan0811/xirang/issues/36)) ([426f0f8](https://github.com/xiangnan0811/xirang/commit/426f0f8cfdba94180c1a698647dcb6fe9cb2f448))


### Bug Fixes

* **web:** CommandPalette uses optional context hooks (fix app crash) ([#38](https://github.com/xiangnan0811/xirang/issues/38)) ([fc91f09](https://github.com/xiangnan0811/xirang/commit/fc91f0923d8d68d58077109090614d7df9c0b406))
* **web:** PageHero subtitle wrapper p → div (fix DOM nesting warning) ([#39](https://github.com/xiangnan0811/xirang/issues/39)) ([a18a0a1](https://github.com/xiangnan0811/xirang/commit/a18a0a1385523c1db90276350737aeceecf295dd))

## [0.9.0](https://github.com/xiangnan0811/xirang/compare/v0.8.0...v0.9.0) (2026-04-17)


### Features

* **web:** Wave 2 W2-03 · Tasks page redesign ([#32](https://github.com/xiangnan0811/xirang/issues/32)) ([d101cbc](https://github.com/xiangnan0811/xirang/commit/d101cbcc9aee7f8ea73c6e332afe5a3b72735e36))
* **web:** Wave 2 W2-04 · Backups page redesign ([#34](https://github.com/xiangnan0811/xirang/issues/34)) ([9820ca7](https://github.com/xiangnan0811/xirang/commit/9820ca79bf988cacdcca0ecea8f501abd91a2c1b))

## [0.8.0](https://github.com/xiangnan0811/xirang/compare/v0.7.3...v0.8.0) (2026-04-17)


### Features

* **web:** Wave 1 · Sage tokens + primitive refresh ([#28](https://github.com/xiangnan0811/xirang/issues/28)) ([662ef6f](https://github.com/xiangnan0811/xirang/commit/662ef6fc170ca15a5bb249322d2f02b70f3d5d34))
* **web:** Wave 2 W2-01 · Overview redesign ([#30](https://github.com/xiangnan0811/xirang/issues/30)) ([9574aee](https://github.com/xiangnan0811/xirang/commit/9574aee02825237c37a1c91feeab57dede408388))

## [0.7.3](https://github.com/xiangnan0811/xirang/compare/v0.7.2...v0.7.3) (2026-04-16)


### Bug Fixes

* **docker:** eliminate HIGH CVEs in published images ([#25](https://github.com/xiangnan0811/xirang/issues/25)) ([5ec58a8](https://github.com/xiangnan0811/xirang/commit/5ec58a888f8e3b2b704556e01b6c358c41e9a8d9))

## [0.7.2](https://github.com/xiangnan0811/xirang/compare/v0.7.1...v0.7.2) (2026-04-16)


### Bug Fixes

* startup silent exit + paginated API unwrap ([#23](https://github.com/xiangnan0811/xirang/issues/23)) ([f02fe19](https://github.com/xiangnan0811/xirang/commit/f02fe199bdbc542f908d7e1d45b289bbad5ac610))

## [0.7.1](https://github.com/xiangnan0811/xirang/compare/v0.7.0...v0.7.1) (2026-04-16)


### Bug Fixes

* **docker:** pin Go to 1.26.2 + upgrade supercronic to v0.2.44 ([#21](https://github.com/xiangnan0811/xirang/issues/21)) ([68060d2](https://github.com/xiangnan0811/xirang/commit/68060d2323f43c16758ac15e0a73b5cc10a35bae))

## [0.7.0](https://github.com/xiangnan0811/xirang/compare/v0.6.0...v0.7.0) (2026-04-15)


### Features

* P4 observability & infrastructure — metrics, indexes, DX, OpenAPI ([#19](https://github.com/xiangnan0811/xirang/issues/19)) ([cb1e36e](https://github.com/xiangnan0811/xirang/commit/cb1e36ed6b8b29a4d753d4b86aa219f4bf4cea72))

## [0.6.0](https://github.com/xiangnan0811/xirang/compare/v0.5.0...v0.6.0) (2026-04-14)


### Features

* P1 security hardening & CI quality gates ([#15](https://github.com/xiangnan0811/xirang/issues/15)) ([fc8cb77](https://github.com/xiangnan0811/xirang/commit/fc8cb77d35a148be1898c41f15b43dc14abbc389))

## [0.5.0](https://github.com/xiangnan0811/xirang/compare/v0.4.0...v0.5.0) (2026-04-10)


### Features

* **backend+web:** F11 多备份工具支持（restic / rclone） ([9cf3ded](https://github.com/xiangnan0811/xirang/commit/9cf3dedbb33cf232ec5a5adeda5c7f9bb992c2a5))
* **backend+web:** F12 文件浏览器（SFTP 节点浏览 + 本地备份目录） ([43667ae](https://github.com/xiangnan0811/xirang/commit/43667ae8faffe18fa3d393a1f13395e4ed97b14f))
* **backend:** add versioned database migration system (D1) ([2b07166](https://github.com/xiangnan0811/xirang/commit/2b07166d37753be0a15b85e327ffa20c1f5ac117))
* **backend:** Wave 3 — Hook 模板、策略模板种子、节点迁移、快照浏览、配置导入导出 ([7e927f2](https://github.com/xiangnan0811/xirang/commit/7e927f2052cf50015e6fa6c32d4e423362400901))
* **backend:** 备份保留清理 + 存储空间监控 + 备份健康 API ([0b72ebf](https://github.com/xiangnan0811/xirang/commit/0b72ebf8808ef03fb673c9d984b3c8e99a284fc4))
* **backend:** 强化 Telegram 通知通道安全与校验 ([6e7f902](https://github.com/xiangnan0811/xirang/commit/6e7f902eb4791a0b7c25b5685168875fb5a3bc91))
* **backend:** 强化认证安全与任务稳定性 ([bb754ba](https://github.com/xiangnan0811/xirang/commit/bb754ba3692f875220b39712ff46797f9d03d1c0))
* **console:** polish layout refresh and review fixes ([9c80a83](https://github.com/xiangnan0811/xirang/commit/9c80a8331abcfa8c5908a99f5bb4269c6ec81e13))
* D15 API 分页标准化 + D16 前端 Tree 组件 ([b276ab1](https://github.com/xiangnan0811/xirang/commit/b276ab148799784fe62052b60b4f011cd98c0cb5))
* **deploy:** Docker 部署优化，支持 HTTP/HTTPS 自动切换 ([3691b7a](https://github.com/xiangnan0811/xirang/commit/3691b7a87eacb2143815e89cb8584b84dc290477))
* **deploy:** 新增 CI/CD 自动化发布与一体化部署体系 ([2cc7d6c](https://github.com/xiangnan0811/xirang/commit/2cc7d6cf8433a85c33c54072763c8083e3e829f3))
* **f10:** 任务依赖编排 — 线性链式任务依赖 ([7148ab0](https://github.com/xiangnan0811/xirang/commit/7148ab0cb8ccd87f596b2478c95b69b231f37d77))
* **f10:** 合并任务依赖编排特性分支 ([9465478](https://github.com/xiangnan0811/xirang/commit/94654781c3a7e6977ea67c743bc28975f7d8638c))
* **f13:** 新增飞书/钉钉/企业微信通知渠道 ([fae47b4](https://github.com/xiangnan0811/xirang/commit/fae47b402667d499ac3b538bae57b6ad24e21081))
* **f13:** 新增飞书/钉钉/企业微信通知渠道 ([4d8b004](https://github.com/xiangnan0811/xirang/commit/4d8b004b8630d39a03ad4c246fdf0cf445c89b4b))
* F16 内部平台化 — SLA 报告、节点 ownership、新用户引导 ([1a32182](https://github.com/xiangnan0811/xirang/commit/1a3218294f1b2760c64c6ecf1096dc1a325973a7))
* **frontend:** complete review fixes and refactor notification/node pages ([6816352](https://github.com/xiangnan0811/xirang/commit/6816352d3ee0739329be0eb3719eb560f279cceb))
* implement mid-term plan M4-M12 (F5-F15, D4-D12) ([d57f956](https://github.com/xiangnan0811/xirang/commit/d57f956544b710e234be529968df289240228dd0))
* implement near-term plan F1-F4 with bug fixes ([b911a4c](https://github.com/xiangnan0811/xirang/commit/b911a4c97825edae09b528eb62730d20d04aeeda))
* **overview:** add traffic activity trend pipeline ([73051b5](https://github.com/xiangnan0811/xirang/commit/73051b5799f01896c238d33efd7d691fa3affe34))
* RBAC 权限加固、配置导入导出增强、WebSocket 认证强化 ([5fae2b5](https://github.com/xiangnan0811/xirang/commit/5fae2b5d13564a2d55d9c706d4c6f5e6d5f7fe79))
* redesign SSH Keys page with full management capabilities ([#10](https://github.com/xiangnan0811/xirang/issues/10)) ([31f98d8](https://github.com/xiangnan0811/xirang/commit/31f98d804ce9b5abe8cd1d60b30b67e80921bba4))
* Wave 2 功能增强 — 紧急备份、到期管理、钩子、智能重试、存储仪表盘、Cron 预设 ([3acf924](https://github.com/xiangnan0811/xirang/commit/3acf924cfec4edd6eb5584243cae1d7409ffdebe))
* Wave 4 批次一 — 版本检查、自备份、完整性校验、Docker Volume 感知 ([341e2f7](https://github.com/xiangnan0811/xirang/commit/341e2f7eec82a24bbebb96750def20d30abcdbf1))
* Wave 4 批次二 — 快照对比、带宽调度、NAS 存储引导 ([4a2a32b](https://github.com/xiangnan0811/xirang/commit/4a2a32bf0561b62d28a3cd6e8f6bd80ac5b8a3b1))
* **web:** extract CronGenerator component for reusable cron editing ([fd6168b](https://github.com/xiangnan0811/xirang/commit/fd6168b969fc6806a98b240b978d0a37bfdd7c37))
* **web:** i18n 国际化 — 全量中英文支持（i18next + react-i18next） ([4621496](https://github.com/xiangnan0811/xirang/commit/462149674fc744e67cb63f8306ada6590ca69e28))
* **web:** improve WebTerminal dialog size and exit behavior ([8238b02](https://github.com/xiangnan0811/xirang/commit/8238b020be1607c5e6d9b78dcd2b317f37cbe622))
* **web:** Overview 页集成备份健康面板和存储用量面板 ([8e77914](https://github.com/xiangnan0811/xirang/commit/8e779148d47a1bdb5ffaa57ede9b41594b707118))
* **web:** SSH Key 编辑器支持上传密钥文件 ([d048579](https://github.com/xiangnan0811/xirang/commit/d048579407c45ef220e756dba7bdefd9b3579410))
* **web:** Vercel-inspired frontend UI/UX redesign ([#12](https://github.com/xiangnan0811/xirang/issues/12)) ([1ad28d6](https://github.com/xiangnan0811/xirang/commit/1ad28d6d6ba004ad86df2f3d502205c268405120))
* **web:** Wave 3 前端 — 快照浏览器、配置导入导出、tasks-page 增强 ([97406df](https://github.com/xiangnan0811/xirang/commit/97406df513e007d880c127f1f844d1242bee7f71))
* **web:** 全面优化控制台体验并补齐PWA能力 ([abf9ba8](https://github.com/xiangnan0811/xirang/commit/abf9ba8cc3fe8dfb539b9e2c15ef749c3082f86e))
* **web:** 完善控制台交互并修复前端关键问题 ([5ef273f](https://github.com/xiangnan0811/xirang/commit/5ef273f88f47567948ad3588d01f1c0f951aacf1))
* **web:** 完成前端第7/8阶段可访问性与视觉收官 ([9d2fcb1](https://github.com/xiangnan0811/xirang/commit/9d2fcb101387e60a08d11a2b1be41f6269289a2d))
* **web:** 完成节点/策略/通知弹窗化与关键交互修复 ([e63df32](https://github.com/xiangnan0811/xirang/commit/e63df32f2e7fe4809e8ea827afff3b567741b0cb))
* **web:** 定时任务暂停时提供选项对话框（跳过下次/暂停全部） ([4b04196](https://github.com/xiangnan0811/xirang/commit/4b041967108e940c73426047d73ed8dd188ea8de))
* **web:** 报告配置支持编辑 — useDialogDraft + ConfigCard 编辑按钮 ([e3cf134](https://github.com/xiangnan0811/xirang/commit/e3cf1342e80e2944ddcefc26b7648c708c3d4356))
* **web:** 新增交互式新手引导替代静态检查清单 ([52af0ce](https://github.com/xiangnan0811/xirang/commit/52af0cefbb2a38c19a52f463f8a78dd3ca938fe5))
* **web:** 节点资源图表支持放大查看，Y 轴固定 0-100% ([7d44b0e](https://github.com/xiangnan0811/xirang/commit/7d44b0edc841bdd19c9094eb8af28240db4f8ae5))
* **web:** 重构控制台筛选交互与测试体系 ([784d7c7](https://github.com/xiangnan0811/xirang/commit/784d7c70dbe2f15283b07a0938cd9fafe53d9469))
* **web:** 重构概览页节点资源图表为统一面板 ([ec85c43](https://github.com/xiangnan0811/xirang/commit/ec85c434139d35a8b91c1eb299ca3564201cf530))
* 任务暂停/恢复/跳过下次执行功能 ([e1afbcb](https://github.com/xiangnan0811/xirang/commit/e1afbcb2965baeea11cb865e5dc4a1a7b341fd3b))
* 全站分页优化 — 告警中心服务端分页 + 任务/节点/策略客户端分页 ([c2db99b](https://github.com/xiangnan0811/xirang/commit/c2db99b2b18c5624a488fb6dbfda16c52723dc38))
* 初始化息壤平台并完成 SSH 任务链路修复 ([0f6231e](https://github.com/xiangnan0811/xirang/commit/0f6231eed347bd26bcf9ca002bd0778fe1b05943))
* 完善批量命令执行功能 ([8f73136](https://github.com/xiangnan0811/xirang/commit/8f731363d58058b812ee07ba4a9d85b47b784135))
* 新增设置页面 — 个人偏好、账户安全、系统设置、系统维护 ([4ee4d26](https://github.com/xiangnan0811/xirang/commit/4ee4d263c3d09a9259426fc8cd704f62dc7dee56))
* 用真实 rsync 进度替换虚假进度条 ([5b9ec6c](https://github.com/xiangnan0811/xirang/commit/5b9ec6c0d92655b88c00c0ba16f15066383d342f))
* 统一时间显示格式为 YYYY-MM-DD HH:mm:ss 本地时区 ([c5f300a](https://github.com/xiangnan0811/xirang/commit/c5f300a5510c45e9bcec988d1a2dd171e1fc9d37))
* 节点 sudo 支持，非 root 用户通过 sudo 执行备份操作 ([400c1cc](https://github.com/xiangnan0811/xirang/commit/400c1cca6e0ee123034abcc74395a183f1031828))
* 节点备份目录隔离，备份数据自动存储到 /backup/{backup_dir}/ ([bcec635](https://github.com/xiangnan0811/xirang/commit/bcec635e27450805e988aa9b76fd6ba1b7d09c17))
* 节点迁移功能 + 审查问题修复（17 项） ([bf6662a](https://github.com/xiangnan0811/xirang/commit/bf6662a702b747459f4a461d832c741dc198da98))
* 通知设置系统修复与增强（PATCH 端点、结构化字段、代理支持） ([9df53f0](https://github.com/xiangnan0811/xirang/commit/9df53f01a0752e93480f8bbdb83ef8c8b1f2e90c))


### Bug Fixes

* address 8 code review issues from mid-term plan implementation ([ad4be8f](https://github.com/xiangnan0811/xirang/commit/ad4be8f0b39882526fbc39fc7f3c67c9c2829531))
* **backend:** align GORM column name for NodeMetricSample.Load1m ([53a5bae](https://github.com/xiangnan0811/xirang/commit/53a5bae448946ce2c53c12799215d3b809e6b98e))
* **backend:** SQLite 连接池限制为单连接，修复 database is locked ([0a76f4d](https://github.com/xiangnan0811/xirang/commit/0a76f4dcee294196869169eea46dd891f5bde054))
* **backend:** SSH_AUTO_ACCEPT_NEW_HOSTS 默认值改为 true，新节点首次连接自动接受 ([77d4b92](https://github.com/xiangnan0811/xirang/commit/77d4b92bf778ace6b9aa5adb81f04720be2d94c3))
* **backend:** 代码审查修复 — ownership 中间件接入、路径校验死代码清理 ([e03ec8d](https://github.com/xiangnan0811/xirang/commit/e03ec8ddee1fbcafb555c40163be384dd0bc65e7))
* **backend:** 修复 Policy 模型 bwlimit 列名不匹配导致新建策略报错 ([41c8f44](https://github.com/xiangnan0811/xirang/commit/41c8f4475d469fd6101435320fec20c38e84d574))
* **backend:** 修复代码审查发现的多个问题 ([be5b952](https://github.com/xiangnan0811/xirang/commit/be5b9520273a594f13f4e1b3e52645a2d6528ef9))
* **backend:** 修复节点 CPU 指标采集始终为 100% 的问题 ([47ea71f](https://github.com/xiangnan0811/xirang/commit/47ea71f16c39fbef429abfaed986a6025ad97159))
* **backend:** 封堵剩余信息泄露并清理测试代码 ([50994b0](https://github.com/xiangnan0811/xirang/commit/50994b019c7b11801c220ca475194acf6cd00ad2))
* **backend:** 策略关联任务的 RsyncTarget 自动补全节点子目录 ([12832b1](https://github.com/xiangnan0811/xirang/commit/12832b17ae79f48b6de70a0059fa6030b71595da))
* **backend:** 缩小流量图 24h/7d 桶粒度，startedCount/failedCount 改用 TaskRun ([70a083b](https://github.com/xiangnan0811/xirang/commit/70a083bcc0197cc6cd7397116a7348cd9483f8cc))
* **backend:** 补全 F16b operator ownership 检查覆盖 ([7c2a317](https://github.com/xiangnan0811/xirang/commit/7c2a317cd670879967fc5f119c0fc8e6e1c658c1))
* **ci:** make release-please branches trigger CI ([#2](https://github.com/xiangnan0811/xirang/issues/2)) ([ab64301](https://github.com/xiangnan0811/xirang/commit/ab6430163f22558b9c38a58a0e641d962623d9c5))
* close remaining code review gaps for mid-term plan acceptance ([c730798](https://github.com/xiangnan0811/xirang/commit/c7307984952c79076a3e0d27273fc4c4c8913b54))
* complete final code review gaps for mid-term plan acceptance ([5f68858](https://github.com/xiangnan0811/xirang/commit/5f68858f04a00a905b5bf4234404a699e8b0ff3a))
* **cors:** align same-host origin fallback and reduce noisy origin logs ([b5b6290](https://github.com/xiangnan0811/xirang/commit/b5b629000298c7b4157d99472b1baefd1ced3498))
* **deploy:** 修复 bind mount 目录权限问题 ([087b932](https://github.com/xiangnan0811/xirang/commit/087b9322a19dd00b1c0dff673caa46b9cc5be93d))
* **deploy:** 修复 Docker 容器 SSH 连接测试 "准备 known_hosts 失败" ([ee60492](https://github.com/xiangnan0811/xirang/commit/ee60492dc9812b2015b189ee272a055478db9d86))
* **deploy:** 在 allinone 镜像中安装 rsync 和 openssh-client ([c6bab00](https://github.com/xiangnan0811/xirang/commit/c6bab00de80e5d588af445c28598cf17040605f3))
* **deploy:** 支持以非 root 用户运行容器 ([35d5fac](https://github.com/xiangnan0811/xirang/commit/35d5fac52060d43294fcb77d36f68346ad20aec2))
* establish strict node-level mutual exclusion for restore operations ([825ebb4](https://github.com/xiangnan0811/xirang/commit/825ebb40529b29e0474af48ed76883911038603a))
* **nodes:** refresh state and harden ssh host keys ([5637b15](https://github.com/xiangnan0811/xirang/commit/5637b15845ac9dc20b524fb9731fd1ce54d32ede))
* **release:** keep GitHub tags on plain semver ([#3](https://github.com/xiangnan0811/xirang/issues/3)) ([38ac648](https://github.com/xiangnan0811/xirang/commit/38ac6485193921cbf4d31e4a058a93a51e1fbb46))
* resolve WebTerminal dialog dismiss and auth failures ([771e342](https://github.com/xiangnan0811/xirang/commit/771e342e06e2af8dd3a3539f75f982146f9667b1))
* **security:** [#11](https://github.com/xiangnan0811/xirang/issues/11) KDF 升级 SHA-256 → Argon2id + 自动迁移 ([bb59e4d](https://github.com/xiangnan0811/xirang/commit/bb59e4d739d50edb0754012dccd9028054954791))
* **security:** [#17](https://github.com/xiangnan0811/xirang/issues/17) 登录锁定持久化 — 内存锁定改为数据库存储 ([39ea20a](https://github.com/xiangnan0811/xirang/commit/39ea20a210dea552f2546de7869766404c13e00f))
* **security:** [#23](https://github.com/xiangnan0811/xirang/issues/23) 非 root 容器 — 全面降权运行 ([e81c8cd](https://github.com/xiangnan0811/xirang/commit/e81c8cd0eacdd80bb19de7c8061a867a2b96a822))
* **security:** P0+P1 安全修复 — TOTP 漏洞、token 版本、2FA 限流、批量删除鉴权 ([b47e9f2](https://github.com/xiangnan0811/xirang/commit/b47e9f2b7d8d7bc83310c27a0224c84479bce7c6))
* **security:** P2 加固 — Integration endpoint 加密、CI SHA 锁定、PG sslmode ([9a91023](https://github.com/xiangnan0811/xirang/commit/9a9102360b9f5e2ea8434f0ad2dbb6e817f7a794))
* **security:** P2 安全加固 — 时序侧信道、密钥强度、命令黑名单、回环地址 ([12f4449](https://github.com/xiangnan0811/xirang/commit/12f44499d6251cb73f7d418fc3e9d9504c73b9fd))
* **security:** P2 收尾 — 容器安全加固 + 审计日志哈希链完善 ([a63f3eb](https://github.com/xiangnan0811/xirang/commit/a63f3eb8f7db850aaa974321fc0cbc3d2a31ccef))
* **security:** P3 加固 — WebSocket 连接数限制 + 终端错误信息收敛 ([71df45d](https://github.com/xiangnan0811/xirang/commit/71df45d40d2df3556365ad29c7859ad9a89aabec))
* **security:** 全面安全加固 — 移除远程执行、硬化 CORS/WS、清理硬编码密码 ([8fb6851](https://github.com/xiangnan0811/xirang/commit/8fb6851638b16f02d74d5ea9a3c5c5207661b202))
* **security:** 迁移功能二次审查修复（10 项） ([c6ad0d2](https://github.com/xiangnan0811/xirang/commit/c6ad0d28962a6d1d673600c869647f19c87a7cfe))
* SQLite foreign_keys 启用 + 编辑通知通道域名 hint 确认闭环 ([21488d3](https://github.com/xiangnan0811/xirang/commit/21488d3ffd50483ed51e456e2458f01e52860794))
* **tasks:** harden task state resync from logs ([9326519](https://github.com/xiangnan0811/xirang/commit/9326519a48c0f766c1c7e1e2258c569786cc244b))
* **tasks:** sync terminal task state from live logs ([1562f34](https://github.com/xiangnan0811/xirang/commit/1562f343a86ce0f7a1c56a1991546d899a371205))
* **test:** 调整登录锁定过期测试的时间阈值 ([bc68765](https://github.com/xiangnan0811/xirang/commit/bc687652b43774b440a4400da671ff4ef69bba20))
* **web:** complete task editor review fixes ([7ad6048](https://github.com/xiangnan0811/xirang/commit/7ad60488d38d8795113f690f94907721fea4e357))
* **web:** comprehensive code review fixes across UI components ([cb08cc0](https://github.com/xiangnan0811/xirang/commit/cb08cc0c1b4a7839458453681aa1ee3f71ad2f7e))
* **web:** defer WebSocket creation to avoid StrictMode console error ([9cd1844](https://github.com/xiangnan0811/xirang/commit/9cd1844e23eeb1476e8fb8fac54f2283655dfc58))
* **web:** fix WebTerminal crash from React StrictMode double-mount ([2a845cf](https://github.com/xiangnan0811/xirang/commit/2a845cf071ab9e1d4bfa2a1d84c6c950ac96d4f8))
* **web:** i18n 全面排查 — 补全缺失翻译、修复命名空间错位 ([b54cf21](https://github.com/xiangnan0811/xirang/commit/b54cf21a093470499f9b81019ad84ddcc815bd73))
* WebSocket RBAC、备份一致性、登录跳转安全与无障碍修复 ([6730804](https://github.com/xiangnan0811/xirang/commit/6730804c2f4700e88a3d2d2066f1da8faf70e845))
* **web:** unify reset filters to clear global search across all pages ([49c9575](https://github.com/xiangnan0811/xirang/commit/49c957528fbbdaf40833f749ac09acfeb589cba2))
* **web:** Web Interface Guidelines 无障碍与 UX 修复 ([7554225](https://github.com/xiangnan0811/xirang/commit/7554225179bf8bfb067f8854047ad476921c0c24))
* **web:** 代码审查修复 — 通知渠道图标、报告 API 鉴权、引导状态闭包等 ([235a09f](https://github.com/xiangnan0811/xirang/commit/235a09fc0f7f9495ce7509272374385582c14eac))
* **web:** 任务触发后自动轮询刷新状态 ([d05af6d](https://github.com/xiangnan0811/xirang/commit/d05af6db0ec8cf2521cbe87fdfc9e49ded9bb903))
* **web:** 修复 TOTP 设置弹窗不显示二维码的问题 ([4b50248](https://github.com/xiangnan0811/xirang/commit/4b5024893649119bf8d60d712ba9a12b12bedad0))
* **web:** 修复全局搜索跨页面携带导致任务列表为空 ([8e84033](https://github.com/xiangnan0811/xirang/commit/8e840335910ca44d6db6fda2695c6bec8558cfd3))
* **web:** 修复各页面创建对话框/筛选下拉数据未加载问题 ([ddae3a6](https://github.com/xiangnan0811/xirang/commit/ddae3a6b0b7a13a7b52f26ad566ac0aa72e2ac68))
* **web:** 前端一致性与体验修复 — 表单对齐、主题 Token、无障碍、UX ([d2c45bd](https://github.com/xiangnan0811/xirang/commit/d2c45bd0f4a0a837b89883c4ac71f904fd246e05))
* **web:** 告警中心 UI 优化 — 移除冗余列与圆点、加宽状态列、默认隐藏已恢复告警 ([2080ba3](https://github.com/xiangnan0811/xirang/commit/2080ba36b34415a80a4cec705c1155f51970e8dc))
* **web:** 恢复节点资源图表动态 Y 轴缩放 ([58b5115](https://github.com/xiangnan0811/xirang/commit/58b5115da6e8be081f7cada12a81258b6873c9a3))
* **web:** 恢复迁移数据 checkbox 可勾选状态 ([d4c3967](https://github.com/xiangnan0811/xirang/commit/d4c3967288cf0eeb4942a39f8ee0ca8d19653637))
* **web:** 报告配置对话框 UX 优化 — 通知渠道多选 + Cron 可视化 ([6b9fd82](https://github.com/xiangnan0811/xirang/commit/6b9fd829484b62ef905b48be31273afc976fb282))
* **web:** 概览页 backup-health/storage-usage API 响应字段映射 ([486d1cc](https://github.com/xiangnan0811/xirang/commit/486d1ccfaf5c74204d23f9056fb004036f1c439b))
* **web:** 概览页图表 Y 轴根据可见节点数据动态调整范围 ([3299b6e](https://github.com/xiangnan0811/xirang/commit/3299b6e983c00abda4689f274ae41f589f8d0407))
* **web:** 概览页首次加载不显示节点数据 & 节点页重置筛选失效 ([61a93e4](https://github.com/xiangnan0811/xirang/commit/61a93e4da25a304e244143af39c78310c1b660ba))
* **web:** 流量图双 Y 轴、独立失败柱系列、Tooltip 单位 ([5ce3890](https://github.com/xiangnan0811/xirang/commit/5ce389073f14b6537556e1e3ff6619c169eb7bfd))
* **web:** 禁用 Recharts 动画 + 修复 BackupHealthPanel hooks 顺序违规 ([cdf41ef](https://github.com/xiangnan0811/xirang/commit/cdf41efd24cba71f55f082e2c746376dcfb88bdb))
* **web:** 移除 OnboardingTour，修复新用户首次登录出现两次引导 ([475c6be](https://github.com/xiangnan0811/xirang/commit/475c6be6d761b0157d99a78749f1d9f7c89cf61e))
* **web:** 统一批量操作交互模式，移除冗余底部浮动栏 ([929c1da](https://github.com/xiangnan0811/xirang/commit/929c1da1623ffdd6d6f5e0c1d1ce9ae9648c000c))
* **web:** 编辑对话框取消后清除 editing 实体，修复节点页崩溃 ([e51c71b](https://github.com/xiangnan0811/xirang/commit/e51c71bea613297e9875101ba84e2c72283e67a7))
* **web:** 节点状态圆点移除 + Token 过期跳转 + 报告溢出修复 ([48d31c3](https://github.com/xiangnan0811/xirang/commit/48d31c347844db016a25ac5e1194b12ee62c0947))
* **web:** 节点表格状态列添加 whitespace-nowrap 防止换行 ([9e71036](https://github.com/xiangnan0811/xirang/commit/9e710362df864ebb1165ab74c260d6d0a02ba5a2))
* **web:** 补充复审发现的残留无障碍问题 ([b1edfa2](https://github.com/xiangnan0811/xirang/commit/b1edfa2b1ea059b72039a4cbdb83df757c93f5f1))
* 修复三处代码质量问题（zombie 检测、文件大小、viewer 测试） ([73cce1c](https://github.com/xiangnan0811/xirang/commit/73cce1c357967610b016494e49f4586f9816edcb))
* 修复外部审查的 5 项问题（ownership/依赖链/验证/集成编辑/文件浏览） ([485d662](https://github.com/xiangnan0811/xirang/commit/485d662745c95681f47a074ce420ab9435051ba8))
* 修复批量命令审查问题（清理时机与回调稳定性） ([907fc5b](https://github.com/xiangnan0811/xirang/commit/907fc5bcbc5237369bda8744c3475b8db474aac3))
* 修复报告生成的列名歧义和生成后列表不刷新问题 ([13c5834](https://github.com/xiangnan0811/xirang/commit/13c58342900b57d2afcace806163600e13064f40))
* 修复文件浏览器的 5 项问题 ([9004ee1](https://github.com/xiangnan0811/xirang/commit/9004ee12562537c189bd5ffc789f0dcce8a53213))
* 复审修复 — hook 白名单、DNS rebinding、遗漏项补全 ([417d593](https://github.com/xiangnan0811/xirang/commit/417d593c4cfba9945ab89c309a476d00345f9ca3))
* 安全审计全面修复 — 28 项问题（4 CRITICAL + 8 HIGH + 13 MEDIUM + 3 LOW） ([71f1452](https://github.com/xiangnan0811/xirang/commit/71f145291596adfc06c0e77b8ac4a7291300048b))
* 安全审计复查修复 6 项问题 ([83a82ef](https://github.com/xiangnan0811/xirang/commit/83a82eff2c34474756d9aeec917fd81eaa056490))
* 安全审计复查修复 6 项问题 ([acf758b](https://github.com/xiangnan0811/xirang/commit/acf758bfb01af758b1deb24631d07113a1147ef1))
* 实时日志页 WebSocket 长连接断开、不自动重连、布局跳动 ([1464d33](https://github.com/xiangnan0811/xirang/commit/1464d33dbc45c88c0ab130f0a046eb4e60ec2217))
* 审计复查 — i18n 遗漏补全 + DockerVolumesPanel 集成 ([f51df7c](https://github.com/xiangnan0811/xirang/commit/f51df7c0d16f53cfb07f1f752d5c4811380889b3))
* 数据迁移使用任务的实际 rsync_target 路径而非推导路径 ([8702ed2](https://github.com/xiangnan0811/xirang/commit/8702ed2e0c736f58c1f04db08165174a22143718))
* 概览页"当前吞吐"始终为零 ([55da31c](https://github.com/xiangnan0811/xirang/commit/55da31cbdd62b566aa6d094c9d9dd9f8f1b8d448))
* 消除 login_lock 的 GORM "record not found" 日志噪音 ([7864645](https://github.com/xiangnan0811/xirang/commit/78646451c3d2b8e2c7e7691d4b6485dbee936034))
* 消除 login_lock/auth/config 的 GORM "record not found" 日志噪音 ([6a147b7](https://github.com/xiangnan0811/xirang/commit/6a147b7e114a1bc08b0ea506fe1c7f6827253e89))
* 消除 settings GetEffective 的 GORM "record not found" 日志噪音 ([4bdebe9](https://github.com/xiangnan0811/xirang/commit/4bdebe9302d5be6cb4c5dab59390a491fd5b4fb2))
* 设置页面审查修复 — 事务原子性、缓存、安全下限、无障碍 ([30e5234](https://github.com/xiangnan0811/xirang/commit/30e5234a8999f337cb66bc770e5ba93eaca7cb00))
* 部署健康检查、安全加固与容器自动备份 ([33b9e98](https://github.com/xiangnan0811/xirang/commit/33b9e98ce6c467b05e72ef561f88d299faa42483))

## [0.4.0](https://github.com/xiangnan0811/xirang/compare/v0.3.0...v0.4.0) (2026-04-10)


### Features

* **web:** Vercel-inspired frontend UI/UX redesign ([#12](https://github.com/xiangnan0811/xirang/issues/12)) ([1ad28d6](https://github.com/xiangnan0811/xirang/commit/1ad28d6d6ba004ad86df2f3d502205c268405120))

## [0.3.0](https://github.com/xiangnan0811/xirang/compare/v0.2.1...v0.3.0) (2026-04-06)


### Features

* redesign SSH Keys page with full management capabilities ([#10](https://github.com/xiangnan0811/xirang/issues/10)) ([31f98d8](https://github.com/xiangnan0811/xirang/commit/31f98d804ce9b5abe8cd1d60b30b67e80921bba4))

## [0.2.1](https://github.com/xiangnan0811/xirang/compare/v0.2.0...v0.2.1) (2026-04-05)


### Bug Fixes

* **release:** keep GitHub tags on plain semver ([#3](https://github.com/xiangnan0811/xirang/issues/3)) ([38ac648](https://github.com/xiangnan0811/xirang/commit/38ac6485193921cbf4d31e4a058a93a51e1fbb46))

## [0.2.0](https://github.com/xiangnan0811/xirang/compare/xirang-v0.1.0...xirang-v0.2.0) (2026-04-02)


### Features

* **backend+web:** F11 多备份工具支持（restic / rclone） ([9cf3ded](https://github.com/xiangnan0811/xirang/commit/9cf3dedbb33cf232ec5a5adeda5c7f9bb992c2a5))
* **backend+web:** F12 文件浏览器（SFTP 节点浏览 + 本地备份目录） ([43667ae](https://github.com/xiangnan0811/xirang/commit/43667ae8faffe18fa3d393a1f13395e4ed97b14f))
* **backend:** add versioned database migration system (D1) ([2b07166](https://github.com/xiangnan0811/xirang/commit/2b07166d37753be0a15b85e327ffa20c1f5ac117))
* **backend:** Wave 3 — Hook 模板、策略模板种子、节点迁移、快照浏览、配置导入导出 ([7e927f2](https://github.com/xiangnan0811/xirang/commit/7e927f2052cf50015e6fa6c32d4e423362400901))
* **backend:** 备份保留清理 + 存储空间监控 + 备份健康 API ([0b72ebf](https://github.com/xiangnan0811/xirang/commit/0b72ebf8808ef03fb673c9d984b3c8e99a284fc4))
* **backend:** 强化 Telegram 通知通道安全与校验 ([6e7f902](https://github.com/xiangnan0811/xirang/commit/6e7f902eb4791a0b7c25b5685168875fb5a3bc91))
* **backend:** 强化认证安全与任务稳定性 ([bb754ba](https://github.com/xiangnan0811/xirang/commit/bb754ba3692f875220b39712ff46797f9d03d1c0))
* **console:** polish layout refresh and review fixes ([9c80a83](https://github.com/xiangnan0811/xirang/commit/9c80a8331abcfa8c5908a99f5bb4269c6ec81e13))
* D15 API 分页标准化 + D16 前端 Tree 组件 ([b276ab1](https://github.com/xiangnan0811/xirang/commit/b276ab148799784fe62052b60b4f011cd98c0cb5))
* **deploy:** Docker 部署优化，支持 HTTP/HTTPS 自动切换 ([3691b7a](https://github.com/xiangnan0811/xirang/commit/3691b7a87eacb2143815e89cb8584b84dc290477))
* **deploy:** 新增 CI/CD 自动化发布与一体化部署体系 ([2cc7d6c](https://github.com/xiangnan0811/xirang/commit/2cc7d6cf8433a85c33c54072763c8083e3e829f3))
* **f10:** 任务依赖编排 — 线性链式任务依赖 ([7148ab0](https://github.com/xiangnan0811/xirang/commit/7148ab0cb8ccd87f596b2478c95b69b231f37d77))
* **f10:** 合并任务依赖编排特性分支 ([9465478](https://github.com/xiangnan0811/xirang/commit/94654781c3a7e6977ea67c743bc28975f7d8638c))
* **f13:** 新增飞书/钉钉/企业微信通知渠道 ([fae47b4](https://github.com/xiangnan0811/xirang/commit/fae47b402667d499ac3b538bae57b6ad24e21081))
* **f13:** 新增飞书/钉钉/企业微信通知渠道 ([4d8b004](https://github.com/xiangnan0811/xirang/commit/4d8b004b8630d39a03ad4c246fdf0cf445c89b4b))
* F16 内部平台化 — SLA 报告、节点 ownership、新用户引导 ([1a32182](https://github.com/xiangnan0811/xirang/commit/1a3218294f1b2760c64c6ecf1096dc1a325973a7))
* **frontend:** complete review fixes and refactor notification/node pages ([6816352](https://github.com/xiangnan0811/xirang/commit/6816352d3ee0739329be0eb3719eb560f279cceb))
* implement mid-term plan M4-M12 (F5-F15, D4-D12) ([d57f956](https://github.com/xiangnan0811/xirang/commit/d57f956544b710e234be529968df289240228dd0))
* implement near-term plan F1-F4 with bug fixes ([b911a4c](https://github.com/xiangnan0811/xirang/commit/b911a4c97825edae09b528eb62730d20d04aeeda))
* **overview:** add traffic activity trend pipeline ([73051b5](https://github.com/xiangnan0811/xirang/commit/73051b5799f01896c238d33efd7d691fa3affe34))
* RBAC 权限加固、配置导入导出增强、WebSocket 认证强化 ([5fae2b5](https://github.com/xiangnan0811/xirang/commit/5fae2b5d13564a2d55d9c706d4c6f5e6d5f7fe79))
* Wave 2 功能增强 — 紧急备份、到期管理、钩子、智能重试、存储仪表盘、Cron 预设 ([3acf924](https://github.com/xiangnan0811/xirang/commit/3acf924cfec4edd6eb5584243cae1d7409ffdebe))
* Wave 4 批次一 — 版本检查、自备份、完整性校验、Docker Volume 感知 ([341e2f7](https://github.com/xiangnan0811/xirang/commit/341e2f7eec82a24bbebb96750def20d30abcdbf1))
* Wave 4 批次二 — 快照对比、带宽调度、NAS 存储引导 ([4a2a32b](https://github.com/xiangnan0811/xirang/commit/4a2a32bf0561b62d28a3cd6e8f6bd80ac5b8a3b1))
* **web:** extract CronGenerator component for reusable cron editing ([fd6168b](https://github.com/xiangnan0811/xirang/commit/fd6168b969fc6806a98b240b978d0a37bfdd7c37))
* **web:** i18n 国际化 — 全量中英文支持（i18next + react-i18next） ([4621496](https://github.com/xiangnan0811/xirang/commit/462149674fc744e67cb63f8306ada6590ca69e28))
* **web:** improve WebTerminal dialog size and exit behavior ([8238b02](https://github.com/xiangnan0811/xirang/commit/8238b020be1607c5e6d9b78dcd2b317f37cbe622))
* **web:** Overview 页集成备份健康面板和存储用量面板 ([8e77914](https://github.com/xiangnan0811/xirang/commit/8e779148d47a1bdb5ffaa57ede9b41594b707118))
* **web:** SSH Key 编辑器支持上传密钥文件 ([d048579](https://github.com/xiangnan0811/xirang/commit/d048579407c45ef220e756dba7bdefd9b3579410))
* **web:** Wave 3 前端 — 快照浏览器、配置导入导出、tasks-page 增强 ([97406df](https://github.com/xiangnan0811/xirang/commit/97406df513e007d880c127f1f844d1242bee7f71))
* **web:** 全面优化控制台体验并补齐PWA能力 ([abf9ba8](https://github.com/xiangnan0811/xirang/commit/abf9ba8cc3fe8dfb539b9e2c15ef749c3082f86e))
* **web:** 完善控制台交互并修复前端关键问题 ([5ef273f](https://github.com/xiangnan0811/xirang/commit/5ef273f88f47567948ad3588d01f1c0f951aacf1))
* **web:** 完成前端第7/8阶段可访问性与视觉收官 ([9d2fcb1](https://github.com/xiangnan0811/xirang/commit/9d2fcb101387e60a08d11a2b1be41f6269289a2d))
* **web:** 完成节点/策略/通知弹窗化与关键交互修复 ([e63df32](https://github.com/xiangnan0811/xirang/commit/e63df32f2e7fe4809e8ea827afff3b567741b0cb))
* **web:** 定时任务暂停时提供选项对话框（跳过下次/暂停全部） ([4b04196](https://github.com/xiangnan0811/xirang/commit/4b041967108e940c73426047d73ed8dd188ea8de))
* **web:** 报告配置支持编辑 — useDialogDraft + ConfigCard 编辑按钮 ([e3cf134](https://github.com/xiangnan0811/xirang/commit/e3cf1342e80e2944ddcefc26b7648c708c3d4356))
* **web:** 新增交互式新手引导替代静态检查清单 ([52af0ce](https://github.com/xiangnan0811/xirang/commit/52af0cefbb2a38c19a52f463f8a78dd3ca938fe5))
* **web:** 节点资源图表支持放大查看，Y 轴固定 0-100% ([7d44b0e](https://github.com/xiangnan0811/xirang/commit/7d44b0edc841bdd19c9094eb8af28240db4f8ae5))
* **web:** 重构控制台筛选交互与测试体系 ([784d7c7](https://github.com/xiangnan0811/xirang/commit/784d7c70dbe2f15283b07a0938cd9fafe53d9469))
* **web:** 重构概览页节点资源图表为统一面板 ([ec85c43](https://github.com/xiangnan0811/xirang/commit/ec85c434139d35a8b91c1eb299ca3564201cf530))
* 任务暂停/恢复/跳过下次执行功能 ([e1afbcb](https://github.com/xiangnan0811/xirang/commit/e1afbcb2965baeea11cb865e5dc4a1a7b341fd3b))
* 全站分页优化 — 告警中心服务端分页 + 任务/节点/策略客户端分页 ([c2db99b](https://github.com/xiangnan0811/xirang/commit/c2db99b2b18c5624a488fb6dbfda16c52723dc38))
* 初始化息壤平台并完成 SSH 任务链路修复 ([0f6231e](https://github.com/xiangnan0811/xirang/commit/0f6231eed347bd26bcf9ca002bd0778fe1b05943))
* 完善批量命令执行功能 ([8f73136](https://github.com/xiangnan0811/xirang/commit/8f731363d58058b812ee07ba4a9d85b47b784135))
* 新增设置页面 — 个人偏好、账户安全、系统设置、系统维护 ([4ee4d26](https://github.com/xiangnan0811/xirang/commit/4ee4d263c3d09a9259426fc8cd704f62dc7dee56))
* 用真实 rsync 进度替换虚假进度条 ([5b9ec6c](https://github.com/xiangnan0811/xirang/commit/5b9ec6c0d92655b88c00c0ba16f15066383d342f))
* 统一时间显示格式为 YYYY-MM-DD HH:mm:ss 本地时区 ([c5f300a](https://github.com/xiangnan0811/xirang/commit/c5f300a5510c45e9bcec988d1a2dd171e1fc9d37))
* 节点 sudo 支持，非 root 用户通过 sudo 执行备份操作 ([400c1cc](https://github.com/xiangnan0811/xirang/commit/400c1cca6e0ee123034abcc74395a183f1031828))
* 节点备份目录隔离，备份数据自动存储到 /backup/{backup_dir}/ ([bcec635](https://github.com/xiangnan0811/xirang/commit/bcec635e27450805e988aa9b76fd6ba1b7d09c17))
* 节点迁移功能 + 审查问题修复（17 项） ([bf6662a](https://github.com/xiangnan0811/xirang/commit/bf6662a702b747459f4a461d832c741dc198da98))
* 通知设置系统修复与增强（PATCH 端点、结构化字段、代理支持） ([9df53f0](https://github.com/xiangnan0811/xirang/commit/9df53f01a0752e93480f8bbdb83ef8c8b1f2e90c))


### Bug Fixes

* address 8 code review issues from mid-term plan implementation ([ad4be8f](https://github.com/xiangnan0811/xirang/commit/ad4be8f0b39882526fbc39fc7f3c67c9c2829531))
* **backend:** align GORM column name for NodeMetricSample.Load1m ([53a5bae](https://github.com/xiangnan0811/xirang/commit/53a5bae448946ce2c53c12799215d3b809e6b98e))
* **backend:** SQLite 连接池限制为单连接，修复 database is locked ([0a76f4d](https://github.com/xiangnan0811/xirang/commit/0a76f4dcee294196869169eea46dd891f5bde054))
* **backend:** SSH_AUTO_ACCEPT_NEW_HOSTS 默认值改为 true，新节点首次连接自动接受 ([77d4b92](https://github.com/xiangnan0811/xirang/commit/77d4b92bf778ace6b9aa5adb81f04720be2d94c3))
* **backend:** 代码审查修复 — ownership 中间件接入、路径校验死代码清理 ([e03ec8d](https://github.com/xiangnan0811/xirang/commit/e03ec8ddee1fbcafb555c40163be384dd0bc65e7))
* **backend:** 修复 Policy 模型 bwlimit 列名不匹配导致新建策略报错 ([41c8f44](https://github.com/xiangnan0811/xirang/commit/41c8f4475d469fd6101435320fec20c38e84d574))
* **backend:** 修复代码审查发现的多个问题 ([be5b952](https://github.com/xiangnan0811/xirang/commit/be5b9520273a594f13f4e1b3e52645a2d6528ef9))
* **backend:** 修复节点 CPU 指标采集始终为 100% 的问题 ([47ea71f](https://github.com/xiangnan0811/xirang/commit/47ea71f16c39fbef429abfaed986a6025ad97159))
* **backend:** 封堵剩余信息泄露并清理测试代码 ([50994b0](https://github.com/xiangnan0811/xirang/commit/50994b019c7b11801c220ca475194acf6cd00ad2))
* **backend:** 策略关联任务的 RsyncTarget 自动补全节点子目录 ([12832b1](https://github.com/xiangnan0811/xirang/commit/12832b17ae79f48b6de70a0059fa6030b71595da))
* **backend:** 缩小流量图 24h/7d 桶粒度，startedCount/failedCount 改用 TaskRun ([70a083b](https://github.com/xiangnan0811/xirang/commit/70a083bcc0197cc6cd7397116a7348cd9483f8cc))
* **backend:** 补全 F16b operator ownership 检查覆盖 ([7c2a317](https://github.com/xiangnan0811/xirang/commit/7c2a317cd670879967fc5f119c0fc8e6e1c658c1))
* **ci:** make release-please branches trigger CI ([#2](https://github.com/xiangnan0811/xirang/issues/2)) ([ab64301](https://github.com/xiangnan0811/xirang/commit/ab6430163f22558b9c38a58a0e641d962623d9c5))
* close remaining code review gaps for mid-term plan acceptance ([c730798](https://github.com/xiangnan0811/xirang/commit/c7307984952c79076a3e0d27273fc4c4c8913b54))
* complete final code review gaps for mid-term plan acceptance ([5f68858](https://github.com/xiangnan0811/xirang/commit/5f68858f04a00a905b5bf4234404a699e8b0ff3a))
* **cors:** align same-host origin fallback and reduce noisy origin logs ([b5b6290](https://github.com/xiangnan0811/xirang/commit/b5b629000298c7b4157d99472b1baefd1ced3498))
* **deploy:** 修复 bind mount 目录权限问题 ([087b932](https://github.com/xiangnan0811/xirang/commit/087b9322a19dd00b1c0dff673caa46b9cc5be93d))
* **deploy:** 修复 Docker 容器 SSH 连接测试 "准备 known_hosts 失败" ([ee60492](https://github.com/xiangnan0811/xirang/commit/ee60492dc9812b2015b189ee272a055478db9d86))
* **deploy:** 在 allinone 镜像中安装 rsync 和 openssh-client ([c6bab00](https://github.com/xiangnan0811/xirang/commit/c6bab00de80e5d588af445c28598cf17040605f3))
* **deploy:** 支持以非 root 用户运行容器 ([35d5fac](https://github.com/xiangnan0811/xirang/commit/35d5fac52060d43294fcb77d36f68346ad20aec2))
* establish strict node-level mutual exclusion for restore operations ([825ebb4](https://github.com/xiangnan0811/xirang/commit/825ebb40529b29e0474af48ed76883911038603a))
* **nodes:** refresh state and harden ssh host keys ([5637b15](https://github.com/xiangnan0811/xirang/commit/5637b15845ac9dc20b524fb9731fd1ce54d32ede))
* resolve WebTerminal dialog dismiss and auth failures ([771e342](https://github.com/xiangnan0811/xirang/commit/771e342e06e2af8dd3a3539f75f982146f9667b1))
* **security:** [#11](https://github.com/xiangnan0811/xirang/issues/11) KDF 升级 SHA-256 → Argon2id + 自动迁移 ([bb59e4d](https://github.com/xiangnan0811/xirang/commit/bb59e4d739d50edb0754012dccd9028054954791))
* **security:** [#17](https://github.com/xiangnan0811/xirang/issues/17) 登录锁定持久化 — 内存锁定改为数据库存储 ([39ea20a](https://github.com/xiangnan0811/xirang/commit/39ea20a210dea552f2546de7869766404c13e00f))
* **security:** [#23](https://github.com/xiangnan0811/xirang/issues/23) 非 root 容器 — 全面降权运行 ([e81c8cd](https://github.com/xiangnan0811/xirang/commit/e81c8cd0eacdd80bb19de7c8061a867a2b96a822))
* **security:** P0+P1 安全修复 — TOTP 漏洞、token 版本、2FA 限流、批量删除鉴权 ([b47e9f2](https://github.com/xiangnan0811/xirang/commit/b47e9f2b7d8d7bc83310c27a0224c84479bce7c6))
* **security:** P2 加固 — Integration endpoint 加密、CI SHA 锁定、PG sslmode ([9a91023](https://github.com/xiangnan0811/xirang/commit/9a9102360b9f5e2ea8434f0ad2dbb6e817f7a794))
* **security:** P2 安全加固 — 时序侧信道、密钥强度、命令黑名单、回环地址 ([12f4449](https://github.com/xiangnan0811/xirang/commit/12f44499d6251cb73f7d418fc3e9d9504c73b9fd))
* **security:** P2 收尾 — 容器安全加固 + 审计日志哈希链完善 ([a63f3eb](https://github.com/xiangnan0811/xirang/commit/a63f3eb8f7db850aaa974321fc0cbc3d2a31ccef))
* **security:** P3 加固 — WebSocket 连接数限制 + 终端错误信息收敛 ([71df45d](https://github.com/xiangnan0811/xirang/commit/71df45d40d2df3556365ad29c7859ad9a89aabec))
* **security:** 全面安全加固 — 移除远程执行、硬化 CORS/WS、清理硬编码密码 ([8fb6851](https://github.com/xiangnan0811/xirang/commit/8fb6851638b16f02d74d5ea9a3c5c5207661b202))
* **security:** 迁移功能二次审查修复（10 项） ([c6ad0d2](https://github.com/xiangnan0811/xirang/commit/c6ad0d28962a6d1d673600c869647f19c87a7cfe))
* SQLite foreign_keys 启用 + 编辑通知通道域名 hint 确认闭环 ([21488d3](https://github.com/xiangnan0811/xirang/commit/21488d3ffd50483ed51e456e2458f01e52860794))
* **tasks:** harden task state resync from logs ([9326519](https://github.com/xiangnan0811/xirang/commit/9326519a48c0f766c1c7e1e2258c569786cc244b))
* **tasks:** sync terminal task state from live logs ([1562f34](https://github.com/xiangnan0811/xirang/commit/1562f343a86ce0f7a1c56a1991546d899a371205))
* **test:** 调整登录锁定过期测试的时间阈值 ([bc68765](https://github.com/xiangnan0811/xirang/commit/bc687652b43774b440a4400da671ff4ef69bba20))
* **web:** complete task editor review fixes ([7ad6048](https://github.com/xiangnan0811/xirang/commit/7ad60488d38d8795113f690f94907721fea4e357))
* **web:** comprehensive code review fixes across UI components ([cb08cc0](https://github.com/xiangnan0811/xirang/commit/cb08cc0c1b4a7839458453681aa1ee3f71ad2f7e))
* **web:** defer WebSocket creation to avoid StrictMode console error ([9cd1844](https://github.com/xiangnan0811/xirang/commit/9cd1844e23eeb1476e8fb8fac54f2283655dfc58))
* **web:** fix WebTerminal crash from React StrictMode double-mount ([2a845cf](https://github.com/xiangnan0811/xirang/commit/2a845cf071ab9e1d4bfa2a1d84c6c950ac96d4f8))
* **web:** i18n 全面排查 — 补全缺失翻译、修复命名空间错位 ([b54cf21](https://github.com/xiangnan0811/xirang/commit/b54cf21a093470499f9b81019ad84ddcc815bd73))
* WebSocket RBAC、备份一致性、登录跳转安全与无障碍修复 ([6730804](https://github.com/xiangnan0811/xirang/commit/6730804c2f4700e88a3d2d2066f1da8faf70e845))
* **web:** unify reset filters to clear global search across all pages ([49c9575](https://github.com/xiangnan0811/xirang/commit/49c957528fbbdaf40833f749ac09acfeb589cba2))
* **web:** Web Interface Guidelines 无障碍与 UX 修复 ([7554225](https://github.com/xiangnan0811/xirang/commit/7554225179bf8bfb067f8854047ad476921c0c24))
* **web:** 代码审查修复 — 通知渠道图标、报告 API 鉴权、引导状态闭包等 ([235a09f](https://github.com/xiangnan0811/xirang/commit/235a09fc0f7f9495ce7509272374385582c14eac))
* **web:** 任务触发后自动轮询刷新状态 ([d05af6d](https://github.com/xiangnan0811/xirang/commit/d05af6db0ec8cf2521cbe87fdfc9e49ded9bb903))
* **web:** 修复 TOTP 设置弹窗不显示二维码的问题 ([4b50248](https://github.com/xiangnan0811/xirang/commit/4b5024893649119bf8d60d712ba9a12b12bedad0))
* **web:** 修复全局搜索跨页面携带导致任务列表为空 ([8e84033](https://github.com/xiangnan0811/xirang/commit/8e840335910ca44d6db6fda2695c6bec8558cfd3))
* **web:** 修复各页面创建对话框/筛选下拉数据未加载问题 ([ddae3a6](https://github.com/xiangnan0811/xirang/commit/ddae3a6b0b7a13a7b52f26ad566ac0aa72e2ac68))
* **web:** 前端一致性与体验修复 — 表单对齐、主题 Token、无障碍、UX ([d2c45bd](https://github.com/xiangnan0811/xirang/commit/d2c45bd0f4a0a837b89883c4ac71f904fd246e05))
* **web:** 告警中心 UI 优化 — 移除冗余列与圆点、加宽状态列、默认隐藏已恢复告警 ([2080ba3](https://github.com/xiangnan0811/xirang/commit/2080ba36b34415a80a4cec705c1155f51970e8dc))
* **web:** 恢复节点资源图表动态 Y 轴缩放 ([58b5115](https://github.com/xiangnan0811/xirang/commit/58b5115da6e8be081f7cada12a81258b6873c9a3))
* **web:** 恢复迁移数据 checkbox 可勾选状态 ([d4c3967](https://github.com/xiangnan0811/xirang/commit/d4c3967288cf0eeb4942a39f8ee0ca8d19653637))
* **web:** 报告配置对话框 UX 优化 — 通知渠道多选 + Cron 可视化 ([6b9fd82](https://github.com/xiangnan0811/xirang/commit/6b9fd829484b62ef905b48be31273afc976fb282))
* **web:** 概览页 backup-health/storage-usage API 响应字段映射 ([486d1cc](https://github.com/xiangnan0811/xirang/commit/486d1ccfaf5c74204d23f9056fb004036f1c439b))
* **web:** 概览页图表 Y 轴根据可见节点数据动态调整范围 ([3299b6e](https://github.com/xiangnan0811/xirang/commit/3299b6e983c00abda4689f274ae41f589f8d0407))
* **web:** 概览页首次加载不显示节点数据 & 节点页重置筛选失效 ([61a93e4](https://github.com/xiangnan0811/xirang/commit/61a93e4da25a304e244143af39c78310c1b660ba))
* **web:** 流量图双 Y 轴、独立失败柱系列、Tooltip 单位 ([5ce3890](https://github.com/xiangnan0811/xirang/commit/5ce389073f14b6537556e1e3ff6619c169eb7bfd))
* **web:** 禁用 Recharts 动画 + 修复 BackupHealthPanel hooks 顺序违规 ([cdf41ef](https://github.com/xiangnan0811/xirang/commit/cdf41efd24cba71f55f082e2c746376dcfb88bdb))
* **web:** 移除 OnboardingTour，修复新用户首次登录出现两次引导 ([475c6be](https://github.com/xiangnan0811/xirang/commit/475c6be6d761b0157d99a78749f1d9f7c89cf61e))
* **web:** 统一批量操作交互模式，移除冗余底部浮动栏 ([929c1da](https://github.com/xiangnan0811/xirang/commit/929c1da1623ffdd6d6f5e0c1d1ce9ae9648c000c))
* **web:** 编辑对话框取消后清除 editing 实体，修复节点页崩溃 ([e51c71b](https://github.com/xiangnan0811/xirang/commit/e51c71bea613297e9875101ba84e2c72283e67a7))
* **web:** 节点状态圆点移除 + Token 过期跳转 + 报告溢出修复 ([48d31c3](https://github.com/xiangnan0811/xirang/commit/48d31c347844db016a25ac5e1194b12ee62c0947))
* **web:** 节点表格状态列添加 whitespace-nowrap 防止换行 ([9e71036](https://github.com/xiangnan0811/xirang/commit/9e710362df864ebb1165ab74c260d6d0a02ba5a2))
* **web:** 补充复审发现的残留无障碍问题 ([b1edfa2](https://github.com/xiangnan0811/xirang/commit/b1edfa2b1ea059b72039a4cbdb83df757c93f5f1))
* 修复三处代码质量问题（zombie 检测、文件大小、viewer 测试） ([73cce1c](https://github.com/xiangnan0811/xirang/commit/73cce1c357967610b016494e49f4586f9816edcb))
* 修复外部审查的 5 项问题（ownership/依赖链/验证/集成编辑/文件浏览） ([485d662](https://github.com/xiangnan0811/xirang/commit/485d662745c95681f47a074ce420ab9435051ba8))
* 修复批量命令审查问题（清理时机与回调稳定性） ([907fc5b](https://github.com/xiangnan0811/xirang/commit/907fc5bcbc5237369bda8744c3475b8db474aac3))
* 修复报告生成的列名歧义和生成后列表不刷新问题 ([13c5834](https://github.com/xiangnan0811/xirang/commit/13c58342900b57d2afcace806163600e13064f40))
* 修复文件浏览器的 5 项问题 ([9004ee1](https://github.com/xiangnan0811/xirang/commit/9004ee12562537c189bd5ffc789f0dcce8a53213))
* 复审修复 — hook 白名单、DNS rebinding、遗漏项补全 ([417d593](https://github.com/xiangnan0811/xirang/commit/417d593c4cfba9945ab89c309a476d00345f9ca3))
* 安全审计全面修复 — 28 项问题（4 CRITICAL + 8 HIGH + 13 MEDIUM + 3 LOW） ([71f1452](https://github.com/xiangnan0811/xirang/commit/71f145291596adfc06c0e77b8ac4a7291300048b))
* 安全审计复查修复 6 项问题 ([83a82ef](https://github.com/xiangnan0811/xirang/commit/83a82eff2c34474756d9aeec917fd81eaa056490))
* 安全审计复查修复 6 项问题 ([acf758b](https://github.com/xiangnan0811/xirang/commit/acf758bfb01af758b1deb24631d07113a1147ef1))
* 实时日志页 WebSocket 长连接断开、不自动重连、布局跳动 ([1464d33](https://github.com/xiangnan0811/xirang/commit/1464d33dbc45c88c0ab130f0a046eb4e60ec2217))
* 审计复查 — i18n 遗漏补全 + DockerVolumesPanel 集成 ([f51df7c](https://github.com/xiangnan0811/xirang/commit/f51df7c0d16f53cfb07f1f752d5c4811380889b3))
* 数据迁移使用任务的实际 rsync_target 路径而非推导路径 ([8702ed2](https://github.com/xiangnan0811/xirang/commit/8702ed2e0c736f58c1f04db08165174a22143718))
* 概览页"当前吞吐"始终为零 ([55da31c](https://github.com/xiangnan0811/xirang/commit/55da31cbdd62b566aa6d094c9d9dd9f8f1b8d448))
* 消除 login_lock 的 GORM "record not found" 日志噪音 ([7864645](https://github.com/xiangnan0811/xirang/commit/78646451c3d2b8e2c7e7691d4b6485dbee936034))
* 消除 login_lock/auth/config 的 GORM "record not found" 日志噪音 ([6a147b7](https://github.com/xiangnan0811/xirang/commit/6a147b7e114a1bc08b0ea506fe1c7f6827253e89))
* 消除 settings GetEffective 的 GORM "record not found" 日志噪音 ([4bdebe9](https://github.com/xiangnan0811/xirang/commit/4bdebe9302d5be6cb4c5dab59390a491fd5b4fb2))
* 设置页面审查修复 — 事务原子性、缓存、安全下限、无障碍 ([30e5234](https://github.com/xiangnan0811/xirang/commit/30e5234a8999f337cb66bc770e5ba93eaca7cb00))
* 部署健康检查、安全加固与容器自动备份 ([33b9e98](https://github.com/xiangnan0811/xirang/commit/33b9e98ce6c467b05e72ef561f88d299faa42483))

## Changelog

本文件由 Release Please 自动维护。

首个公开版本发布前，如需调整初始版本号，请先同步更新 `.release-please-manifest.json`，再合并 Release PR。
