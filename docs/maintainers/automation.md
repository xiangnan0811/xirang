# 仓库自动化维护

新增外部依赖必须有明确需求并经过评审；优先复用项目已有能力，不以版本更新自动化替代必要性与兼容性判断。

## 依赖更新

[Dependabot 配置](../../.github/dependabot.yml)按月更新 Go、npm 与 GitHub Actions，按生态分组；npm 生产与开发依赖分别成组，常规更新限定 minor/patch。不要未经维护者决策改回每周、每依赖一条 PR。major 升级单独评估兼容性、上游发行说明和完整验证。

安全告警与安全修复不受常规版本更新排期约束。替换旧机器人 PR 前先记录精确 PR 编号与 head 分支，只关闭该名单；不得用动态“全部关闭”查询误伤新安全 PR。

离线账户恢复工具直接使用已锁定的 `golang.org/x/term v0.46.0` 读取控制终端，
因此在 `backend/go.mod` 声明为直接依赖；该账户恢复变更本身不升级此依赖、Go 工具链或其他模块。
验证须包含真实 PTY 的无回显与重定向输入拒绝，不能以模块下载或编译成功替代。

### Go 工具链升级

项目使用 Go 1.27.5，CI 从 `backend/go.mod` 读取版本。Core、Worker 和
supercronic 的构建镜像同步固定到 Go 1.27.5 / Alpine 3.24 的多架构摘要，
Worker 的 `BuilderBase` 运行环境指纹和镜像检查脚本须随之更新。
保留 SQLite 所需的 CGO，以及与运行镜像兼容的 musl；升级 Go 不自动升级 Alpine 主线。

Go 升级不要求所有模块跟随更新。先核对上游兼容说明、构建标签、CGO、
运行时内部接口和漏洞结果，仅升级不兼容或需要安全修复的依赖；不要用批量
`go get -u` 扩大变更。`go.mod` 的版本指令也会影响运行时兼容默认值，必须在
修改指令后重新验证，不能仅复用新编译器搭配旧指令的结果。

SSH 轮换预验证候选将 `golang.org/x/net` 从 v0.59.0 定向更新到 v0.60.0，
修复 HTTP/2 安全公告；未升级其他模块。验收继续使用固定版本 govulncheck
及完整本地 CI 门禁，不以依赖升级代替业务验证。
本地验证须显式使用 `GOTOOLCHAIN=go1.27.5`，避免宿主工具链与 CI 不同导致错误复用证据。
Go 1.27.4 修复 [GO-2026-6859](https://vuln.go.dev/ID/GO-2026-6859.json)。

[GO-2026-7051](https://vuln.go.dev/ID/GO-2026-7051.json) 涉及 Go 标准库和 `golang.org/x/net`。
Go 1.27.5 修复标准库，`x/net` v0.64.0 修复模块，模块解析要求 `x/crypto` v0.60.0。
Core 同批采用 Alpine 3.23 提供的 OpenSSH default 客户端 10.2_p1-r2。正式镜像验证
应检查实际二进制的 Go 构建信息，并验证两个架构的配套输入、扫描与恢复工具。

验收包括模块完整性、完整后端测试与构建、lint、漏洞扫描、并发敏感路径的 race、
SQLite / PostgreSQL 行为，以及目标镜像的启动和 `/readyz`。
amd64 验证不能替代 arm64 原生 Worker 沙箱验收；本地通过也不代表线上已部署。

Go 1.27.2 → 1.27.3 修复 [GO-2026-6809](https://pkg.go.dev/vuln/GO-2026-6809)
（CVE-2026-111943）：`crypto/x509` 拒绝已不可信的中间证书。须重新构建并替换
Core、Worker 与 supercronic；只更新宿主 Go 或运行时环境变量不会修补已有二进制。
BuilderBase 变化会推进 Worker 工具链指纹，闭包、签名 bundle 与 proof 必须按
同一源码和目标架构重新生成，不能沿用旧制品。无新增 schema migration；回退旧镜像
会恢复旧标准库风险，不得通过关闭证书校验恢复连接。

Go minor/patch 依赖更新也须沿生产者与消费者验证兼容性：STS 的可选 token
指标按[仓库准入合同](../spec/domains/backup-repository.md)解释，不能沿用已取消的
packed-policy-size 阈值；pgx 的 libpq URI 解析将 `+` 视为字面量，隔离测试通过
直接 `search_path` 参数选择 schema，不把 `options` 中的空格编码成 `+`。
Unicode 规范化输出变化须推进持久化 Search normalizer 版本，并验证旧代失效、
调度重建和查询恢复；升级及降级边界见[搜索合同](../spec/domains/backup-search.md)。

针对 Trivy 镜像扫描识别的 `golang.org/x/net` CVE-2026-78661（`golang.org/x/net/html` 构造输入拒绝服务），将 `backend/go.mod` 中的 `golang.org/x/net` 从 `v0.60.0` 更新至 `v0.62.0`（及其最小版本选择要求的 `golang.org/x/crypto v0.58.0`、`golang.org/x/sys v0.49.0`、`golang.org/x/term v0.47.0`、`golang.org/x/text v0.43.0`、`golang.org/x/sync v0.24.0`、`golang.org/x/tools v0.51.0`），并同步 `rsyncconfinement` 与 `backupasset/processing/capabilities` 中 `unix.LandlockRulesetAttr` 的 `Handled_access_fs` 字段名及 ABI v1/v3 兼容结构体大小（`unsafe.Sizeof(attr.Handled_access_fs)`）。更新后须重新构建并替换 Core 与 Worker 镜像及二进制，回退旧镜像或旧模块锁定会恢复已知漏洞风险。

Go minor/patch 依赖组更新包含 `go-sqlite3 v1.14.53`。Export 围栏回归的测试屏障须在
身份发现查询完成扫描并关闭游标后、事务和配额锁之前等待；新版驱动提前执行查询，
在 GORM `Row` 回调中等待会使 SQLite shared-cache 活跃读游标阻塞围栏写入。
实例专属屏障及并发调用收尾要求见[测试约定](../spec/guides/testing.md)。

`github.com/gorilla/websocket` 从 `v1.5.3` 定向更新至
`v1.5.4-0.20240701034025-d67f41855da4`，修复
[GO-2026-6278](https://pkg.go.dev/vuln/GO-2026-6278)。依赖更新须经现有 Go 漏洞扫描和
消费者验证；重新构建并替换二进制后生效，切换时按正常流程排空 WebSocket 连接并让客户端
重新连接。回退旧二进制会恢复旧依赖风险；本更新无新增配置或 schema migration。

Go minor/patch 分组（#760）更新 AWS SDK 及其传递模块、pgx、SFTP、Prometheus common、
QUIC 和部分 `golang.org/x` 依赖；Go 1.27.4、SQLite 驱动与 `golang.org/x/sys`
保持原版本。为保留既有 SSH 主机信任行为，暂缓 `x/crypto v0.59.0`：该版本移除
DSA 解析并改变混合 `known_hosts` 文件及空 principal 列表的证书处理。`x/net v0.63.0`
要求 `x/crypto v0.59.0`，`x/tools v0.53.0` 又要求 `x/net v0.63.0`，故分别保留
`v0.62.0` 和 `v0.52.0`，不使用替换或额外配置。后续升级须验证旧主机记录、证书、
密钥轮换及未知主机准入。`x/text v0.43.0` 与 `v0.44.0` 的 `unicode/norm` 和
`cases` 实现及其表相同，Search 持久化 normalizer 版本保持不变；未来输出变化仍按
搜索合同推进代次。模块完整性、受影响消费者和既有完整门禁仍须验证；更新后的后端
依赖需要重新构建并部署相应二进制或镜像。

修复 GO-2026-7051 时采用 `x/crypto` v0.60.0。升级前须重新签发仍使用空主体列表的
SSH 主机证书，使用实际连接的主机名或 IP。旧 DSA 记录继续阻止对同一地址进行首次信任。

## 前端依赖审计

`@eslint/eslintrc` 使用的 `js-yaml` 从 4.3.2 更新至 4.3.3，修复
[GHSA-2xrw-5p2q-h55j](https://github.com/advisories/GHSA-2xrw-5p2q-h55j)。
`jsdom` 使用的 `ws` 从 8.23.1 更新至 8.23.2，修复
[GHSA-rx28-c24h-x234](https://github.com/advisories/GHSA-rx28-c24h-x234)。
两项均为现有范围内的开发依赖补丁，按锁文件重新安装后用于 lint 和测试。
保留本地 ESLint 补丁、`argparse` 依赖和 `ws` 可选 peer，回退旧锁会恢复上述风险。

`jsdom` 27.4.0 的开发依赖 `ws` 在原有 `^8.18.3` 范围内从 8.23.2 更新至 8.23.4，
仅采用 Dependabot #873 中的这一项补丁。`package.json` 和可选 peer 保持不变。
在 `web/` 按新锁文件执行 `npm ci` 后，测试环境使用新版本。回退旧锁并重新安装会恢复
8.23.2，失去本次修复。部署用户无需额外操作。

更改锁文件、升级依赖或排查本地与 CI/Docker 差异时，使用与 [CI](../../.github/workflows/ci.yml)及 [Docker web-builder](../../deploy/allinone/Dockerfile)一致的 Node 主版本，当前两者均为 Node 20。不要把 Actions 自身的 JavaScript runtime 与项目 Node 版本混为一谈。

审计必须包括 `devDependencies`：Vite、Vitest、ESLint 和构建工具也是攻击面。开发 shell 的 `NODE_ENV=production` 会让 npm 隐藏开发依赖，不能采用该结果作为通过证据。专项复现从干净安装开始：

```bash
env -u NODE_ENV npm --prefix web ci
env -u NODE_ENV npm --prefix web audit --audit-level=moderate
```

CI frontend 和本地 parity 直接执行 `env -u NODE_ENV npm audit --audit-level=moderate`，包含开发依赖并保留 npm 的失败状态。历史 `check-npm-audit.sh` wrapper 仍只阻断未列入 allowlist 的 high/critical，不能作为完整 moderate 审计证据；本次不扩大修改该共享 wrapper。

优先在现有 semver 范围内修复锁文件，不用 `--force` 或未经审查的 major 升级压制审计。锁文件变更后执行贡献指南的前端完整门禁，并完成以下核对：

- 结构化比较 `packages` 记录，确认只改了预期依赖。npm writer 差异可能删除未变平台包的 `cpu`、`os`、`libc`、`optional` 元数据；拒绝或恢复无关变化。仅锁文件修复应保持 `package.json` 不变。
- 分别记录实际漏洞摘要、退出码和去重后的 GHSA 集合。一个公告可能经多个父依赖传播，不能用包计数下降或 GHSA 减少单独宣称通过；结合 `via`、`nodes`、`npm ls`、`npm explain` 核对依赖路径。
- 本地通过而 CI 失败时，先核对 Node/npm、环境变量和干净锁文件安装，不能绕过审计。

构建链中的 `brace-expansion` 必须同时核对 ESLint/minimatch 的旧主版本分支与 TypeScript ESLint 的新分支，不能只更新顶层解析结果。针对括号展开拒绝服务公告，分别在父依赖允许的 semver 范围内更新锁定补丁版本，保持 `package.json`、平台选择元数据和审计阈值不变；使用 CI Node 主版本干净安装后执行完整审计与前端门禁。

针对 [GHSA-rfgr-cjwv-66j6](https://github.com/advisories/GHSA-rfgr-cjwv-66j6)，`@typescript-eslint/typescript-estree` 和 `make-dir` 下的 `semver` 在各自声明范围内更新至 `7.8.6`，保留 Babel 使用的 6.x 分支。按锁文件重新安装开发依赖后生效，回退旧锁文件会恢复受影响的两处解析结果。

ESLint 的开发依赖 `cross-spawn` 在既有 `^7.0.6` 范围内从 7.0.6 锁定到 7.1.0，
修复 [CVE-2026-137199](https://github.com/advisories/GHSA-ghv9-86vm-4v8m)。重新安装开发依赖后生效，回退旧锁文件将恢复旧工具链版本。

`source-map-js` 的锁定补丁从 1.2.1 更新为 1.2.2；按上述规则保留父依赖范围与
平台元数据，并使用包含开发依赖的完整审计及前端门禁验证。正式交付仍须重新构建镜像，
回退旧镜像会恢复旧依赖，不能仅凭应用回归结果判断安全性。

Vite 的锁定补丁从 7.3.6 更新为 7.3.7，修复其内嵌 launch-editor 的
[Windows 转义](https://github.com/advisories/GHSA-698v-4r3x-3vcv)、
[编辑器参数解释](https://github.com/advisories/GHSA-r825-w8mm-5pxw)及
[Windows 路径检查](https://github.com/advisories/GHSA-587h-7wmj-h5pm)公告。
保持 `package.json` 的既有范围、其他锁定包和平台元数据不变；不要通过新增
顶层 launch-editor override 代替升级 Vite 内嵌代码。重新按锁文件安装并重启开发
服务后生效；正式构建仍验证入口资源与体积预算。该修复不改变 Core API 或数据库，
也不表示既有部署受到了攻击；回退锁文件会重新引入旧工具链漏洞。

Vitest 与 coverage-v8 配套锁定从 4.1.11 更新为 4.1.12，修复 `@vitest/mocker`
的[手动 mock 代码注入](https://github.com/advisories/GHSA-qxg6-89mg-rqv8)及
[Windows 路径检查绕过](https://github.com/advisories/GHSA-xp26-3454-mjgp)。
保留现有声明范围、其他依赖与平台元数据；按新锁文件重新安装并重启相关开发／测试
进程后生效。上游公告涉及可访问的 mocker 插件开发服务，不等于生产服务受攻击；
无新增配置或数据库迁移，回退旧锁文件会恢复旧工具链风险。

ESLint React Hooks 插件的开发依赖 `zod` 从 4.6.5 锁定升级至 4.6.6，
修复[集合校验资源耗尽](https://github.com/advisories/GHSA-mrhx-c7xc-m3w5)公告。
仅更新父依赖允许范围内的锁定补丁，保留声明范围、其他依赖与平台元数据；
按新锁文件重新安装后对后续 lint 进程生效。该包属于开发工具链，不据此声称
生产应用存在可利用路径；无 API 或数据库迁移，回退旧锁文件会恢复旧依赖风险。

生产依赖 minor/patch 分组（#706）按原 Dependabot 目标更新 49 项，不追到当前 latest：
直接依赖为 8 个 Radix 组件（alert-dialog、checkbox、dropdown-menu、label、select、separator、slot、switch）、
`@tanstack/react-virtual` 3.14.26、i18next 26.4.2 → 26.7.2 和 react-router-dom 7.18.5；
声明范围不变的 Radix dialog 在锁文件中更新至 1.3.1，另有随之解析的 Radix 内部包、`@babel/runtime`
和 Recharts 传递链（d3、immer、Redux Toolkit、react-redux、es-toolkit、victory-vendor）。
`package.json` 只抬升上述直接依赖下限；锁文件经 npm 11 原生解析为 no-op 并保留 `libc` 等平台元数据，
CI 的 npm 10.8.2 writer 会删除这些元数据，不采用其重写结果。兼容性以 Node 20 干净安装、
含开发依赖的 moderate 审计、完整前端门禁、受影响页面的浏览器走查和 bundle budget 验证；
新版 i18next 与 Radix 使入口 JS 从 498.82 KiB 增至 508.46 KiB，
通过把页面专用 API 移出启动静态图恢复到 497.60 KiB，预算保持 500 KiB（见
[前端质量合同](../spec/frontend/quality-guidelines.md#语言资源)）。该更新只改变前端静态资源，
须重新构建并替换承载 `web/dist` 的 Core 镜像后生效；已打开的页面在新 Service Worker 接管后重载。
无 API 或数据库迁移，回退旧镜像会恢复旧依赖版本。

生产依赖 minor/patch 分组（#758）按原 Dependabot 锁文件目标更新：直接依赖
`@tanstack/react-virtual` 3.14.28、react-router-dom 7.18.7、Recharts 3.11.2 和
tailwind-merge 3.7.1；锁文件同步解析 virtual-core 3.19.13、react-router 7.18.7、
`@babel/runtime` 7.29.16、csstype 3.2.4，以及 Recharts 传递链的 Redux Toolkit 2.15.0、
immer 11.2.13 和 victory-vendor 38.1.1。以上版本以提交的锁记录为准（PR 描述中的
Toolkit 2.16.0、immer 11.2.14 未实际解析）；`package.json` 与锁文件保持 Dependabot 原字节，
保留 `libc` 平台元数据。tailwind-merge、react-router 增长，且新版 Recharts 不再依赖 clsx
使其移入入口，入口 JS 从 498.75 KiB 增至 500.87 KiB；批量命令、配置导入导出与告警静默 API
改由 `apiClient` 按需加载后为 498.55 KiB，JS 500 KiB 与 CSS 110 KiB 预算不变。首次写操作等待 chunk 期间关闭对话框
或会话变化时不发请求（见[前端质量合同](../spec/frontend/quality-guidelines.md#语言资源)）。验证为
Node 20.20.2／npm 10.8.2 干净安装、含开发依赖的 moderate 审计、bundle budget，
以及受影响 API 的延迟加载回归与批量命令、配置导入导出、静默页面的定向测试。该更新只改变前端静态资源，
须重新构建并替换承载 `web/dist` 的 Core 镜像后生效；无 API 或数据库迁移，回退旧镜像会恢复旧依赖版本。

开发依赖分组（#721）按原目标完成 17 项：`@testing-library/user-event` 14.6.10、
TypeScript ESLint 8.72.2、Vite 7.3.8，以及 Babel、regexpp、resolve-uri、覆盖率、
浏览器数据、brace-expansion、enhanced-resolve、graceful-fs、Rollup 4.68.3 和 ws 的
锁定更新；electron-to-chromium 更新至 1.5.486，Rollup 的各平台包同步更新并保留平台元数据。
MSW 的测试使用 `msw/node`；其 CLI 的 Inquirer 传递链中，新版 `@inquirer/ansi` 2.1.0
和 `@inquirer/confirm` 6.4.0 要求 Node 22+，因此在现行 Node 20 合同下暂缓这两项，
保留满足父依赖范围的兼容版本及对应 core、figures、type、mute-stream 锁定记录；未新增 override。
后续重新解析依赖时须再次核对完整传递链的 engines。按锁文件重新安装并重启开发工具后生效；
构建后的前端资源须重新部署，回退锁文件会恢复旧版本依赖。

开发依赖分组（#768）按原 Dependabot 目标更新 25 项，不追到当前 latest：直接依赖为
`@playwright/test` 1.65.1、`@testing-library/user-event` 14.6.13、`@types/node` 25.9.12、
axe-core 4.14.1、`eslint-plugin-react-refresh` 0.5.8、PostCSS 8.5.34 和 TypeScript ESLint 8.74.0，
其余为 Babel、浏览器数据、brace-expansion、cross-spawn、Rollup、ws 等传递锁定更新；以提交的锁文件为准，
其中 Rollup 锁定为 4.68.9、brace-expansion 为 5.1.0，低于 PR 说明表所列版本，本次不追加更新。
Inquirer 传递链更新至 `@inquirer/ansi` 2.1.1、`@inquirer/confirm` 6.4.1 及配套 core、figures、type；
这些补丁版本的 engines 恢复 `^20.17.0`，整条链在现行 Node 20 合同下可解析，因此不再暂缓。
PostCSS 8.5.32 起声明 `nanoid` `^3.3.20`，根 override 仍锁定已核的 3.3.18：PostCSS 只使用
`nanoid/non-secure`，该入口在 3.3.18 与 3.3.20 间逐字节相同，3.3.19/3.3.20 也未对应已发布公告，
所以保留原 override，不因范围提示改动该保护。typescript-estree 本地修补随 TypeScript ESLint
迁移至 8.74.0（见下节）。锁文件经 npm 11 原生写入，只改 estree 及其四个同版本依赖并移除已无需的
嵌套副本，其他锁定记录和平台元数据不变。按新锁文件重新安装并重启开发工具后生效；回退锁文件会
恢复旧版本依赖，无 API、运行时配置或数据库迁移。


### lint 依赖的本地可重复修补

五个固定父包通过根 `devDependencies` 的本地 tarball 声明使用官方 minimatch 11.0.31。
归档修订 `r3` 修复 [GHSA-p9q2-3w37-w9wr](https://github.com/advisories/GHSA-p9q2-3w37-w9wr)，
按上游声明将 `@isaacs/nonrecursive-glob-match` 和 `brace-expansion` 分别锁定为 1.1.14 和 5.1.6。
原有 [GHSA-g3hv-75wg-m249](https://github.com/advisories/GHSA-g3hv-75wg-m249) 的兼容修补、
[GHSA-cf2h-pxjq-68xw](https://github.com/advisories/GHSA-cf2h-pxjq-68xw) 与
[GHSA-c859-jr93-m5j4](https://github.com/advisories/GHSA-c859-jr93-m5j4) 的修复均保留。
ESLint 9.39.4、config-array 0.21.2、eslintrc 3.3.7、jsx-a11y 6.10.2 和
typescript-estree 8.79.0。三个 scoped 父包的 override 引用同名根声明；保留真实
上游 name/version、许可证和其他包语义，不依赖安装后修改器或 matcher 兼容层。

可信输入及逐文件配方位于 [dependency-patches](../../web/dependency-patches/sources.json)
及同目录 `recipes.json`。Python 3.9+ 标准库生成器先核固定官方 SHA-512 SRI，拒绝
非规范路径、重复成员及链接，再执行精确替换。生成物包含五个 tarball、可读 patch、
完整文件哈希和工具链记录；同一 Python/zlib 工具链的独立构建必须逐字节相同。
可读 patch 的空白上下文行使用无空格前缀的空行表示，避免产物触发暂存区行尾空白检查；仍须能以零 fuzz 应用到已核上游，并逐文件还原相同包内容，不修改 tarball 或放宽提交门禁。
每个包保留原许可证并附 `XIRANG-MODIFICATIONS.txt`；eslintrc 仅修补独立 ESM 源，
原 CJS bundle 及准确描述该构建的 source map 保持原字节。

在 checkout 根运行生成器，`--work-dir` 必须为空且位于本 checkout 的 `.tmp/` 内，
`--out-dir` 必须位于同一 checkout，路径不能含 symlink。保留独占工作目录作为证据：

```bash
python3 scripts/build-lint-dependency-patches.py --work-dir "$PATCH_WORK/build" --out-dir web/dependency-patches
```

`PATCH_WORK` 指向预先独占创建的项目 scratch 目录；已有不同产物默认拒绝覆盖，
只有复核来源和配方后才使用 `--replace`。不运行 npm pack 或第三方生命周期代码。
父包或其固定 requester 版本改变时必须重新核来源、配方及真实消费者，不能自动沿用旧补丁。
开发依赖分组 #877 将 TypeScript ESLint 和本地 typescript-estree 一起升级到 8.79.0。
重新核对官方归档身份、五条 ESLint peer 声明及四条直接请求 estree 的依赖声明。
`project-service`、`tsconfig-utils`、`types` 和 `visitor-keys` 与解析器同版。
上游仍声明 minimatch `^11.0.1`，该范围允许受上述公告影响的旧版本，
因此保留本地归档精确声明 11.0.31。空文件配方仍只改包清单与附加说明。
`@typescript/native` 和 `tsrs` 均为可选 peer，本项目不启用这两个后端。
回退时须配套还原依赖声明、锁文件、本地归档及其来源和校验规则。
迁移时同时更新生成器与安装校验器的官方输入固定值，并让 `package.json` 和锁文件指向同一新归档。
config-array 的 matcher 类型采用 v11 公开接口；匹配语义也按 v11，不模拟完整 v3 行为。

`npm run check:dependency-patches` 只读核对来源、配方、产物、锁文件、已安装完整文件集、
全部 matcher 副本及固定 requester 的真实解析。普通 `check`、三个前端 CI 安装入口、
本地 parity 和 active Docker web-builder 都调用它；Docker 在 npm ci 前复制产物。
`node scripts/check-lint-dependency-patches.mjs --archives-only` 可在无 node_modules 时核验
必需清单、锁文件和归档，不是完整安装验收。完整门禁仍包含 Node20 干净安装、所有开发依赖
moderate 审计、原 lint 文件集合、ESM/CJS、类型声明、可访问性及 project service 消费者回归。
上游完整修复可用后，通过同样审计与消费者验收移除本地包和已无调用方的专用生成／校验逻辑。
按新锁文件重新安装依赖并重启 lint 或构建进程后生效。此次无需运行时配置变更或数据库迁移，
使用旧锁重新安装会恢复旧工具链的漏洞风险。

### Picomatch 的受限本地安全修补

针对 [GHSA-fc5q-39xc-vjpf](https://github.com/advisories/GHSA-fc5q-39xc-vjpf)，
以官方 Picomatch 4.0.7 及固定 SHA-512 SRI 为输入生成本地
`@xirang/picomatch@4.0.7+xirang.1`。安装槽仍为 `picomatch`，由根开发依赖的
`file:` 声明及 `$picomatch` override 统一 Vite 7.3.8、Vitest 4.1.12、
tinyglobby 0.2.17 和两份 fdir 6.5.0 的实际解析。fork 精确依赖已锁定的官方
`@eslint-community/regexpp@4.12.3`，支持本项目 Node 20 及更高受支持版本；
其他包和原 lint 依赖修补产物不因该 fork 自动升级或重建。

这是具有兼容限制的本地修补：对可证明安全的单段形态归约，其他风险重复 wildcard
使用字面匹配。例如默认选项下的 `+(*a|b)` 不再匹配 `a`，`capture:true` 的
`+(*a)` 不再匹配并捕获 `aaa`。`maxExtglobRecursion:false` 不能关闭新增 wildcard
保护，原纯字面量递归选项的行为保留。最终发射的嵌套 wildcard 量词由 regexpp AST
检查，覆盖否定 extglob、显式组量词、token 重建和范围展开；风险源码的字面回退也须
重新检查完整前缀与主体。无法安全分类、无法构造合法回退或前缀仍有风险时明确拒绝。

`parse()` 输出及未修改的同源状态经 `compileRe()` 更换 `u`／`v` 模式时仍须复核；
无效 flags 沿既有编译／`debug` 错误路径处理。手工构造或修改的解析状态和显式
`toRegex()` 是原始正则接口，不构成安全沙箱。该结构防护不保证并列量词、纯字面量
重叠分支或任意原始正则具有统一时间界限。

可信输入、配方及完整产物索引位于
[picomatch](../../web/dependency-patches/picomatch/sources.json) 子目录；可编辑的
`files/guard.cjs` 也是被绑定的构建输入，归档中使用 `lib/guard.js`。固定入口复用
现有生成器的安全解包、精确替换、可读 patch、确定性打包与发布原语，不执行 npm pack
或上游生成脚本，保留 MIT 许可证及 `XIRANG-MODIFICATIONS.txt`。

```bash
python3 -B scripts/build-picomatch-dependency-patch.py \
  --work-dir "$PATCH_WORK/picomatch-build" \
  --out-dir web/dependency-patches/picomatch
```

工作目录及覆盖规则沿用上节：独占、空目录、位于当前 checkout 的 `.tmp/` 内，路径
不能含 symlink；来源和配方变化须重新审查，独立构建须在同一 Python/zlib 下逐字节
一致，可读 patch 须以零 fuzz 还原全部修改。`npm run check:dependency-patches` 同时
核验本 family 的输入、归档、锁与已安装完整文件集、五条请求边和 fork 对官方 regexpp
的解析；`--archives-only` 不替代完整安装验收。既有 CI、parity 和 Docker 入口沿用。

维护者须持续按原上游版本和 GHSA 跟踪继承风险。npm 审计按提交的 name/version
关联公告，对本地 fork 没有独立的 registry 安全认证；改身份或告警消失不能替代实际
修补、消费者回归和独审。完整开发依赖 moderate 审计继续执行且不新增 allowlist。
官方兼容修复可用后，须以相同来源、消费者和安全门禁确认退场，再移除本地包及已无
调用方的专用逻辑；regexpp 若仍由其他包使用则保留其正常依赖。

按新锁文件重新安装并重启开发／构建／测试进程后生效。正式静态资源与镜像仍走
发行流程，不把工具链验证表述为生产已升级、曾受攻击或已部署；回退旧锁文件或旧
工具环境会恢复原风险。无新增产品 API、运行时配置或数据库迁移。

### jsdom 选择器兼容性

针对 [GHSA-wp8c-jm64-5g84](https://github.com/advisories/GHSA-wp8c-jm64-5g84)，前端测试环境使用 jsdom 27.4.0，锁定 `parse5` 8.1.1。按锁文件重新安装开发依赖后生效，回退旧锁和清单会恢复受影响的 `parse5` 7.3.0。

jsdom 27 改用 `@asamuzakjp/dom-selector`，已移除 jsdom 26 专用的 `nwsapi` 2.2.25 固定项。此前 `nwsapi` 2.2.26/2.2.27 的 `:modal` 匹配会递归进入原生匹配适配器，导致下拉交互超时。更新选择器时，在 CI Node 版本下验证独立选择器匹配、节点和通知下拉确认测试，保留完整审计及前端门禁，不得通过增加超时或修改产品交互掩盖问题。

## Actions 与 CI

[CI](../../.github/workflows/ci.yml)使用 `pull_request` 检查 PR，push 仅监听 `main`，避免同一 PR 提交重复运行。required checks 的设置与交付步骤见贡献指南；发布链路与凭据归[发布手册](release.md)。

PR 打开、更新提交、重新打开及编辑均触发 CI 和独立的
[PR Metadata](../../.github/workflows/pr-metadata.yml) 工作流。`PR Title` 在每次运行时
通过 GitHub API 读取当前 PR 标题并复用标题校验脚本；API 失败或标题为空即失败。
旧工作流定义的历史运行重跑仍使用其原始行为，应核对当前标题对应的有效检查结果。

`CI Complete` 直接等待全部 CI 作业，按 `always()` 进入汇总并拒绝取消。普通 PR、
Release PR 和 `main` push 的源码路径要求分类及所有依赖成功，并从当前 attempt 的
jobs 清单逐项核对实际执行，包括 PostgreSQL 分片与汇总、后端各路与汇总、前端、
浏览器、定时备份、迁移、文档、扫描器及两个架构的 Core、Worker 闭包与构建扫描。
仅检查矩阵的整体结果无法发现缺少某个架构。汇总不重复执行测试，也不等待自身的终态。
下游取证、源码复用和发布还要核对该版本工作流声明的汇总本身已执行成功。

对于含镜像安全判定的工作流，四个镜像作业均须成功执行扫描、判定及证据上传。
严格确认与上游等待两步必须恰好一项成功、另一项明确跳过。普通开发 CI 允许
[符合条件的上游等待结果](#镜像安全判定)，Release PR 只能严格通过。metadata 复用
原始整次源码判定，不能将告警变成发行资格。审阅时分别核对完整门禁与发行条件。

完整重跑选择 **Re-run all jobs**。失败作业重跑或指定作业重跑可能为未执行的成功作业
分配新 ID 和新 `run_attempt`。除核对仓库、run、attempt、head SHA、作业和关键步骤，
还须将执行时间与本次 `run_started_at` 比较，排除沿用的旧执行。PR jobs 的 head SHA
与实际检出的合并候选 SHA 分别核对。后端完成证明和 PostgreSQL 分片制品仍独立绑定
本次执行。保留原始证据的步骤见[可恢复 CI 取证](#可恢复-ci-取证)。

CI 的 `CI Event Classification` 记录事件、实际 checkout 和来源身份。只有 `edited`
事件的变化明确仅含标题或正文，且权威 PR 状态、候选源码和可用来源记录均匹配，
才归类为 metadata；未知变化、身份漂移或证据缺失／不可读取均保守运行完整源码检查。
打开、同步、重新打开及 `main` push 始终运行完整源码检查；分类作业失败、跳过或
输出不可用也运行完整源码检查，整个 workflow 被取消时不视为通过。

对打开的 PR，分类比较当前 head、base 和 merge 候选的提交及 tree；对已合并 PR，
比较固定 merge 提交与同仓库 `main` push 的源码记录，即使当前 main 已前进也不以
新 checkout 代替原合并来源。记录只证明验证输入，不证明测试成功。

三个受保护作业始终使用固定 required 名称 `Backend Test & Build`、
`Frontend Test & Build` 和 `Doc Freshness Check`；`PR Title` 仍是独立的 required
检查。metadata 运行会产生新的同名 check ID，原源码运行的 check ID 和结论保持不变，
作为不可变来源证据。每个 metadata 验证者必须确认固定来源的对应源码 job、对应 check
以及整个来源 workflow 均已完成且成功；单个 job 成功而 workflow 仍在运行时继续等待。
等待最多 350 分钟，每个受保护 job 的期限为 360 分钟；来源失败、取消、超时、跳过、
neutral 等非成功终态，或证据不可读取、身份不匹配、验证超时，均阻断通过。
验证前后重新核对候选与来源，来源 attempt 或候选变化不能沿用过期成功结果；合并前
还须核对当前来源及有效 required checks，不能只凭 workflow 总体成功或跳过结果判断。

三个受保护作业在 workflow 未取消时启动。只有分类成功且 mode 为 metadata 时，
才跳过全部源码步骤，并以稀疏 checkout 获取验证脚本，执行只读来源验证，不运行源码
测试；三个后端执行作业也在作业级跳过。每次 metadata 运行最多占用三个轻量等待 runner。
这些作业仅有 `contents`、
`actions`、`pull-requests`、`checks` 的 read 权限。分类完成后若来源证据失效，验证者
失败并阻断，不以只运行这三个局部源码作业冒充完整回退；下一事件仍由分类器决定是否
运行完整源码检查。其他情况执行原源码步骤，普通步骤保留前序失败后的默认跳过行为；
前端浏览器证据上传和覆盖率检查保留 `always()`，但同样受 metadata 排除条件约束。
其余源码作业仍在作业级排除 metadata。metadata 的实际步骤状态、来源及新 check 身份
和有效保护状态须在 GitHub 上逐项验证，不能仅凭配置推断通过。

metadata 路径的 `CI Complete` 在三个验证者结束后运行。仅分类和三个验证者应当成功，
其余源码依赖必须明确跳过。验证者在来源完成后核对整套源码作业，不能仅依赖来源
workflow 的结论。汇总再次读取固定来源，若等待期间来源已重跑或不再成功，立即阻断。

使用新版 PR Overview 时，可从页首 `Merge status` 查看 required、等待及实际结论，
在 `Checks` 按提交、workflow 和运行查看步骤与日志；同时核对当前候选的有效合并状态。
metadata 验证成功不能代替合并后同 SHA `main` push 的完整 CI 或发布证明。

CI 将 push 与 PR 的并发组分开：同一 PR 的 opened／synchronize／reopened 源码运行
可替代较旧的同组源码运行，每次 edited 使用独立运行组，不取消其他源码运行或同 SHA
的 main push。PR Metadata 使用独立的 PR 并发组，只取消其自身较旧的标题运行。
合并后的正文仍可用于 Release Please override 和发行说明审阅，规则见[发布手册](release.md)。

### 核对当前候选的五项检查

`main` 已启用下节所述五项保护。日常核对可运行 `gh pr checks "$PR" --required`，
同时在 Checks 中确认整个 CI 已结束。若列表缺项，先查保护和作业登记状态。`CI Complete`
直接等待所有依赖，在最后一项依赖结束前可能尚未出现在 PR 的检查列表中。

实时取证要求工作流声明 `CI Complete`，且 `main` 严格执行五项保护。即使源码验证通过，缺少第五项保护也不能取得当前合并资格。离线复验仍按历史工作流和当时的四项或五项保护核对原件。验证工具身份变化时，旧 case 可能显示 `stale`，原件复验通过也不能替代实时资格。

验证平台是否实际执行保护时，按同一 PR 的 head、base 和合成提交留存以下观察。

1. 读取 `branches/main/protection`，确认 `strict` 和管理员约束开启，五个名称均绑定
   GitHub Actions（App ID `15368`）。在来源任务尚未全部结束时核对 `mergeStateStatus`。
   如果前四项已成功而 `CI Complete` 尚未登记或仍在运行，PR 应保持 `BLOCKED`。
   若有冲突、未解决讨论等其他阻断，不能只凭 `BLOCKED` 推断原因。
2. 完整运行结束后，按 run、attempt 和 check suite 对照 PR 的 GraphQL `statusCheckRollup`。
   对每个当前 check 核对 `isRequired(pullRequestNumber: …)`、App、ID、`COMPLETED` 与
   `SUCCESS`，确认 PR 为 `OPEN`、`MERGEABLE`、`CLEAN`。先完成源码取证，再冻结
   `summary.json`，以备核验下一次编辑。
3. 验证仅编辑标题或正文的路径时，确认提交身份不变，分类产物指向原始源码 attempt。
   使用[可恢复 CI 取证](#可恢复-ci-取证)中的 `--observation` 核对编辑后的有效检查。
   旧结果可能仍在同一 head 的列表中，按新 CI 和标题运行的 suite 区分五个新 ID，
   不能拿旧的汇总成功替代新一轮结果。若在来源尚未结束时仅编辑正文，且满足快照采集条件，
   则使用 pending 和终态快照。仅编辑标题不适用这组快照。

此流程用于验证保护和保留交付证据，不要求为每个 PR 额外编辑正文或重跑 CI。

### 启用完整合并检查

1. 在改动进入 `main` 前人工核对完整运行和 `CI Complete`。确认该名称在最近七天内
   由本仓库 GitHub Actions 成功报告。先让仍需合并的旧 PR 更新到包含该工作流的基线，
   确认当前候选均已产生同名检查。旧定义的重跑不会新增作业。
2. 保存 `gh api repos/{owner}/{repo}/branches/main/protection` 的当前配置，核对
   `gh api repos/{owner}/{repo}/rules/branches/main`。在 Settings → Branches 编辑
   `main` 的现有保护规则，在 required status checks 中追加 `CI Complete`，来源选择
   GitHub Actions（App ID `15368`）。保留 `PR Title`、`Backend Test & Build`、
   `Frontend Test & Build`、`Doc Freshness Check` 的原应用绑定、严格同步、管理员约束、
   会话解决要求及其余设置。不要以同名任意来源检查替代。
3. 再读保护配置，确认 `required_status_checks.checks` 包含全部五项且 `strict=true`。
   在当前 PR 的合并框及 GraphQL `statusCheckRollup` 核对当前 suite 的 `CI Complete`
   为 `isRequired=true`，确认等待期间阻断、完成后明确成功。分别观察完整 PR 与仅编辑
   标题或正文的 PR。合并后另核同 SHA 的 `main` push。未看到实际保护前仍按过渡期处理。
4. 若需回滚，先仅移除新增的 required 项，复核原四项和其它设置，再按 PR 流程回退
   工作流和配套验证策略。回滚期间人工等待全部必跑作业和整个 CI 成功。

[GitHub 对 required checks 的处理](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks)
接受 `skipped` 和 `neutral`。保护设置本身无法区分这些结论和明确成功，不能为汇总添加
会跳过整个作业的条件，也不能以合并按钮可用代替当前候选取证。

### 本地归档保留与淘汰

在获准清理项目私有归档时，按下表处理历史材料，包括 `~/.local/share/xirang/archives/` 和旧 checkout 的 `.agent-state/` 中的归档。移除本次交付的证据工作区前，仍须按下节保全原件、读回并复验。独立整理历史归档时，按已有证据判断，保留已知缺口记录，不要求补齐当时缺失的原件。此规则不涉及生产数据、备份仓库、远端制品、发行标签、构建输入保留库或其他工具的缓存。

| 材料 | 保留规则 |
| --- | --- |
| CI 原件及其重放依赖 | 完整保留最近三个正式版本的对应 PR、主干、发行、失败尝试及所需的工具和身份信息。在途工作及已合并但尚未发行的变更另行保留，纳入正式版本后再计入窗口。 |
| 数据安全、迁移、恢复事故或未结 Issue 的独有证据 | 不受版本窗口限制。保留至结案并确认不再需要恢复、排障或复核后，再评估淘汰。 |
| Git 独有历史、引用清单、校验和及精简复验结论 | 长期保留。合并去重时记录原引用与新引用的对应关系，在空仓库恢复并逐一核对预期提交后，才能移除旧副本。 |
| 临时日志、重复副本和交接记录 | 确认无独有内容、活动使用者或待接手事项后删除。交接中仍有未决事项时保留相关内容。 |

1. 从本仓库 GitHub Releases 排除草稿和预发布，按 `publishedAt` 倒序选取三个正式版本，核对标签及实际提交。根据原始 run、attempt、PR 和提交判断证据归属，不能按目录名、修改时间或归档个数推算。版本不足三个时全部保留。归属、发布顺序或依赖无法确认时保留相关材料。
2. 逐项核对归档清单、校验和、交接、未结问题和当前取证指针。混合归档须检查嵌套历史包、共享依赖及独立的重建输入。若要拆分，先在私有位置验证保留部分可独立恢复；涉及 CI 重放时按下节复验。不能安全拆分时保留整包。
3. 删除前再次核对授权范围、实际路径、文件身份、占用和跟踪状态。只删除按表确认可淘汰的本地材料。淘汰归档原件时保留原清单，另记淘汰范围、原因、原摘要和剩余文件的校验结果，区分主动淘汰与意外丢失。清理后核对保留项，报告仍受保护的材料和无法复验的范围。

为减少归档中重复 CI 原件的空间，可在原有 tar 打包命令中将压缩程序替换为
`-I 'zstd -3 --long=27'`；解包仍可使用 `tar --zstd -xf`。较大的压缩窗口能跨较远的
重复文件复用字节，仍保留每个原始路径和文件内容，不要求改动证据工作区。压缩与解压
需要更多内存（解压窗口最高 128 MiB），资源不足时继续使用原有压缩方式。保全后的
读回、校验和及实际 verifier 离线复验要求不变，压缩成功本身不能证明可重放。

多个待保留的 Git 引用可放入同一个完整 bundle，让 Git 复用共同历史；逐条记录原引用、
bundle 中的引用和预期提交，在空仓库恢复并核对全部引用。bundle 不能替代离线重放所需的
原 checkout、Git common-directory 身份及其他工作区依赖，也不能省略 CI 原始文件。

淘汰后，历史摘要只能说明当时的验证结果，无法代替原件重新离线取证。版本窗口不改变 GitHub Actions 的保留期，也不触发定时删除。

### 可恢复 CI 取证

维护入口为 `python3 -B scripts/ci-evidence.py`，仅使用 Python 3.9+ 标准库和
POSIX 文件锁。先准备严格 JSON request，显式声明仓库、workflow blob、源码
run／attempt／checkout，以及 snapshot 所需的 PR、metadata、Title 和预期状态。
case 和实际 Go verifier 二进制必须位于当前 checkout 的 `.tmp/agent/` 内；
父目录须已存在，目标不得通过 symlink 越出工作区。七参数 profile verifier 在
`backend/` 使用 `go build -o "$BIN" ./cmd/verify-ci-profile` 构建。工具内的 git 检查只以该
checkout 为准：执行前移除继承的 `GIT_DIR`、`GIT_WORK_TREE`、`GIT_INDEX_FILE` 等仓库局部变量
（`git rev-parse --local-env-vars`），因此在 git hook 或 linked worktree 中运行时不会检查其他仓库。

```bash
python3 -B scripts/ci-evidence.py source --context "$REQUEST" --case "$CASE" --profile-verifier "$BIN"
python3 -B scripts/ci-evidence.py snapshot --context "$REQUEST" --case "$CASE"
python3 -B scripts/ci-evidence.py verify --case "$CASE" --profile-verifier "$BIN"
python3 -B scripts/ci-evidence.py status --case "$CASE"
python3 -B scripts/ci-evidence.py status --case "$CASE" --refresh --observation "$OBSERVATION"
```

已授权交付需要 CI 证据时，为每次成功的 PR、合并后 main push、Release PR 和
发行 main 运行分别固定仓库、事件、完整 checkout SHA、实际 run 和 attempt，采集并
完成各自的 `source` 四阶段证明。PR 和 Release PR 的原次源码 CI 成功后，必须在
原 PR 仍打开、已授权合并之前，且 head、base、merge 候选及来源 attempt 漂移之前
采集并完成 `finalize`；合并后的 PR 状态不能补作打开时的证明。每次 main push 的
源码 CI 成功后及时采集并完成 `finalize`，在 main 前进之前固定该次证明。
短期 artifact 保留期是额外期限，不能以尚未过期为由推迟这些操作；不得以另一次
运行或较新的 checkout 补称原次证明。

成功的 PR 源码运行以 GitHub 实际 checkout 的合成 merge 提交为准：source PR 记录的
`base_sha` 和 `head_sha` 分别是该提交按序的第一、第二父提交，第二父提交还须匹配事件
head。它们表示当次实际测试的历史 base／head，不把 PR API 可能滞后的 `base.sha`
当作当前 base。认证的实时来源权威检查另行核对打开的 PR、当前 base／head refs 和
实际 merge 候选，防止采集时身份漂移；记录格式不变。metadata 证明仍使用既有严格
比较，证据不足或不匹配时由分类器回退完整源码检查，不扩大 metadata 信任范围。
历史源码归档中原本为 `null` 的 PR 记录仍是无效来源，保留为部分证据，不补造记录。
分类步骤在向 GitHub 请求证据前输出 PR checkout 身份诊断。`event-base-differs` 表示
事件 base 与实际第一父提交不同，已确认第二父提交匹配事件 head；`unconfirmed` 表示
当前输入无法确认身份。诊断只描述当次 checkout。看到 `unconfirmed` 时，先核对事件、
checkout ref 与合并提交的父提交，整轮成功后仍须完成原次取证和实时准入核验。

适用的 metadata 快照须在对应源码和 metadata workflow 均尚未终结时采集
`expected=pending`：PR Title 已成功，至少一个 metadata 验证者正在等待整个源码
workflow，相关 source job 和 check 已成功。当前 snapshot verifier 要求 metadata
为同一打开 PR 的正文单独编辑（`change_keys` 为 `['body']`），并指向该源码 run；
先按实际事件、run、attempt 和候选确认适用，不人为改造结果。pending request 的
`predecessor` 为 `null`；等待运行自然结束后，按实际结果以 `expected=success` 或
`failure` 新建 terminal snapshot，`predecessor` 填写已完成 pending case 的工作区
相对路径及其 `context_sha256`。terminal 验证还要求源码与 metadata 两个 workflow
均为所声明的同一终态，并检查对应 job、check 和步骤；不满足该合同的实际结果只记录
可得证据和缺口。两次须绑定相同源码、PR、metadata 身份和相同 source／metadata job
与 check ID，且都在原 PR 打开、候选未漂移时完成。若错过 pending 窗口或身份已
变化，保留实际可得的部分证据并明确记录缺口，不能事后补造 pending 或以其他运行
代替；失败终态也不能记为成功。

pending 时允许 `CI Complete` 尚未登记。已登记的汇总须保留 job 和 check ID，
终态逐一核对。成功终态不能缺少源码或 metadata 汇总。收尾复核期间若保护要求变化，
本次观察失效，不能把之后启用的保护记作本次已验证的状态。

私有 case 连同原始 request、各阶段 receipt、原始 ZIP、实际 Go verifier 和命令输出
一并保留。完成后执行离线 `verify`，确认 `state=complete`、`verification=passed`；
需要当前采用或 PR 保护结论时另核 `live_eligibility` 和有效 required checks，分别
记录观察时间与结果。部分或未完成的 case 如实报告，不能称为完整四阶段证明。

源码取证按已认证的执行工作流精确匹配作业身份，包括该版声明的 `Scanner Definitions`、
PostgreSQL 分片、后端执行作业和 `CI Complete`。矩阵按架构逐项验证。
不同版本的作业集合不能互换。保留旧流程的原始记录和不可变 receipt；复验须使用与
证据身份相符的工具和工作区，不能把历史结论作为新的实时资格。

PostgreSQL 取证以该次 checkout 的已认证必跑清单为准。离线复验按清单重放每组原始测试事件，核对所需用例和归档文件齐备；当前清单下非必需子测试允许跳过，但摘要必须与原始事件精确一致，必需路径及其子树不得跳过。

必跑清单步骤通过步骤环境变量 `TEST_COMPOSED_POSTGRES_CONTAINER` 使用 GitHub Actions 当前作业的 PostgreSQL 服务容器。`job.services.postgres.id` 在步骤执行时可用，不能放在作业级 `env`。

仅数据库的全实例导出回归 `TestDatabaseOnlyPostgresArtifactRestore` 只从服务容器读取镜像 ID，在该镜像上启动两个无外网的独立实例，分别导出和导入。这样 `pg_dumpall` 不会采集同分片其他测试的角色与库。两个实例在测试结束时自动移除。

在已有权限移除证据工作区前，保留原 checkout 和规范 Git common-directory 身份，
以及离线重放所需的工作区内容、工具与依赖（包括必要的未跟踪或忽略文件）；
对私有归档计算校验和，读回并核对归档及内容，再以保留的实际 verifier 验证可重放性。
linked worktree 的 Git 管理数据和 common-directory 路径也是身份的一部分，单独复制
case 或换到另一个 checkout 不保证可重放；若无法保留或恢复原身份，记录该限制，
不要把归档读回说成离线重放通过。原始响应等敏感材料继续留在私有位置。

`source` 只完成完整成功源码 CI 的证明；`snapshot` 完成 request 声明的单次
pending、success 或 failure 观察。新 case 必须不存在；`--resume` 必须指定
已有且 request、仓库与工作区身份完全一致的 case，不自动跟随新 attempt。
每个 checkout 在 `.tmp/ci-evidence/` 下保存写锁 `evidence.lock` 和唯一指针
`current-evidence.json`。只有 source／snapshot 的 `--make-current` 才切换当前 case。
未指定 case 的 status 只读查询指针，不扫描目录或按时间选择结果。常规临时清理须保留
该目录和仍在使用的 `.tmp/agent/` 证据，不能整体删除 `.tmp/`。

升级后，status 也能只读识别旧 `.agent-state/` 中的指针。下一次采集在新锁和已有旧锁下
将旧指针原样发布到新目录后移除旧指针。中断留下的相同副本会自动合并。两份指针不同
时返回 `E_INTEGRITY` 并保留双方。旧锁和归档保持原位。读取指针时仍核对工作区和 case
身份。若原 case 已归档移除，默认 status 会报错，仍可采集新 case 并用 `--make-current` 切换。
工具身份变化仍可能使旧 case 显示 `stale`，迁移不更新原始记录或采用资格。

发现运行时，可按 workflow、事件和完整 head SHA 使用 `gh run list`；刚推送后若尚未登记
运行，继续等待登记并确认准确 run 和 attempt。`gh run watch "$RUN"` 只用于观察进度。
断线或观察结束后，先核对下述 `/attempts/$ATTEMPT` 返回的身份和状态，再从已确认的阶段
继续。已合并时核对实际合并 SHA，并切换到该 SHA 的 `main` push 取证。
`source --wait-seconds N` 可选，范围为 `0` 至 `60`，默认 `0`。它短时等待 request
声明的运行完成；候选或尝试漂移即停止。已完成运行的上传记录未齐时，后续用原 case 续接。

case 按 capture、authenticate、verify、finalize 四阶段保存不可变 receipt。
resume 复验原件及依赖，复用完整身份一致的原 receipt 和观察时间；工具、输入、
依赖或策略变化只使相关链失效。完整认证 ZIP 可在后续失败后复用；部分下载不能采用。
采集、认证的缓存身份与下游验证身份分开；当前采用资格还核对工具的完整字节身份，
不能因采集 receipt 可复用就沿用旧资格。本次后端拆分改变了采集时使用的作业库存校验，
因而采集和认证工具身份变化：旧活动链会变为 `stale`，不能把旧 receipt 冒充新身份；
原始文件及旧 receipt 仍须原样保留。若同一观察仍可重新采集，可用原 case 续接生成
新链；若 pending 窗口已经结束，无法重新采集该时刻，也不能将旧 pending receipt 用作
新身份的 terminal 前驱，须保留历史证据并记录缺口。仅修改下游验证逻辑时，若采集与
认证身份未变，则复用其原 receipt，重新计算验证和完成阶段。不可变发布要求不覆盖目标的原子 rename；
平台缺少该能力时返回 `E_INPUT`，不退化为覆盖发布。
各次调用保留独立命令退出记录，成功续接不改写旧失败。若中断发生在首份命令记录
发布前，恢复只追加未知结果的中断记录，不补造退出码、原命令或结束时间。源码
case 的离线 verify 仍须显式传入实际 Go verifier，不访问网络、不更新 summary 或 current。

取证失败时看 stderr 的阶段和原因。`E_TRANSPORT` 表示远端传输不可用或中断；`E_INCOMPLETE`
包括源码运行未终结，或成功作业的必需上传步骤尚无成功记录；`E_INTEGRITY` 表示完整性或
来源证据冲突。传输恢复或记录齐备后，在同一 case 上用 `--resume`。需要重跑时，先保全本次
可得的原始记录、ZIP 和日志，再触发重跑并为新 attempt 单独建立 case。

如果 `source` 在下载前已退出，将可得原件放入独占的 `.tmp/agent/` 私有目录，和正式 case
分开保留。下例使用已核实的 `REPO`（`owner/name`）、`RUN` 和 `ATTEMPT`，`PARTIAL`
指向该目录：

```bash
run_api="repos/$REPO/actions/runs/$RUN"
attempt_api="$run_api/attempts/$ATTEMPT"
gh api "$attempt_api" > "$PARTIAL/run.json"
gh api --paginate --slurp "$attempt_api/jobs?per_page=100" > "$PARTIAL/jobs.json"
gh api --paginate --slurp "$run_api/artifacts?per_page=100" > "$PARTIAL/artifacts.json"
gh api --allow-escape-sequences "$attempt_api/logs" > "$PARTIAL/original-logs.zip"
```

对 push 或 `pull_request` 的 `source`，可选地将已下载的 attempt 日志 ZIP 导入尚无
capture receipt 的 case；ZIP 必须是 `.tmp/agent/` 下、正式 case 之外的普通非 symlink 文件：

```bash
python3 -B scripts/ci-evidence.py source --resume --context "$REQUEST" --case "$CASE" --profile-verifier "$BIN" --import-attempt-logs "$attempt_api/logs" "$PARTIAL/original-logs.zip"
```

新建 case 时省略 `--resume`。endpoint 必须是与 request 完全一致、无前导斜杠的
`repos/$REPO/actions/runs/$RUN/attempts/$ATTEMPT/logs`。已有 capture receipt（包括
已失效的 receipt）时不能使用该参数替换内容。续接时若需要重新采集，工具复用 case 内已绑定的 ZIP。
endpoint 是操作者对 ZIP 来源的声明，工具计算并记录 ZIP 的 SHA-256；这不等同于工具直接从
GitHub 下载或由 GitHub 认证整个 ZIP。离线复验其绑定、完整性及所有已认证作业的 checkout 日志。

对导入的 PR 日志，采集前工具自动使用已认证的成功 attempt 作业清单中每个实际 job ID，
从 GitHub 获取该作业日志的 checkout 前缀，与 ZIP 中对应作业的组合日志从开头到 checkout
SHA 行逐字节比对，并核对原有 checkout 解析结果与预期 merge SHA。认证范围仅覆盖这些前缀，
不认证 ZIP 的其他字节。前缀与作业 ID 随原始观察保留，离线 verify 重放该比对而不访问网络；
需要重新采集时，工具复用已绑定的 ZIP 并重新从 GitHub 确认各作业前缀。

run、artifact、check 和 finalize 仍按原规则远程读取；实时准入和合并保护仍依据既有
候选、受保护检查及权限规则。`source`、`status` 和 `verify` 在结果中报告导入来源
`attempt_logs_origin=local_operator_import`。

依据同次 jobs 的生产者窗口和制品列表的 run、仓库、head、名称、ID、摘要选择原 ZIP。
对核实过的 `ARTIFACT_ID`，用 `gh api --allow-escape-sequences
"repos/$REPO/actions/artifacts/$ARTIFACT_ID/zip"` 保存原件，并将实际 SHA-256 与 API
摘要核对。下载失败时保留已验原件并记录缺口；上传状态始终缺失的观测仍是部分证据。
不要将这些私有文件移入正式 case 充作取证回执。

stdout 始终为一个 JSON 对象，分别报告 case 的 `state`、`verification` 和
`live_eligibility`。complete 只表示该 context 的证明完成；failure snapshot 即使
验证通过仍为 blocked。默认 status 离线只读；无指针为 none 且不创建状态目录，
坏指针非零。无参数 `status --refresh` 只执行认证 REST GET，网络不可达为 unknown，
不修改 case 或指针；同一 required 名称／App 15368 出现多个 check suite 时保持保守阻断，
历史成功不能代替当前候选、attempt 和保护状态的新核验。

PR 源码完成证明后若因标题或正文 `edited` 产生新一轮检查，使用
`status --case "$CASE" --refresh --observation "$OBSERVATION"` 显式认证当前观察。
`--observation` 仅接受显式 `--case` 与 `--refresh` 组合且目标必须为 `pull_request`
类型的 `source` case；缺参、`push` source、`snapshot` 或其他子命令均返回 `E_INPUT`。
请求固定为 `schema_version=1`、`source_context_sha256`、`baseline`、`ci`、`title`：
`baseline` 指向当前 checkout `.tmp/agent/` 内同一 head 的编辑前 PR source case 及冻结
`summary.json` 快照，离线重验其四阶段 receipt、当前 source 策略摘要，以及
`finalize` 绑定的 `authority-requests.json` 中 `check-runs?filter=latest` 与
`actions/runs?event=pull_request` 完整分页链和对应 attempt jobs／checks；基线损坏返回
`E_INTEGRITY`。`ci` 为同 head 的 `edited` metadata tuple（验证一跳 `source_run`、
`change_keys` 仅含 `body`／`title`，并按已认证工作流验证源码步骤 skipped：当前后端汇总、
前端和文档分别为 `2/17/6`，共 25 项；历史工作流为 `14/17/6`，共 37 项），或在编辑触发
新完整源码证明时等于当前新 source case 的 tuple。该路径仍保持无写入只读，网络操作仅限认证
REST GET（含 `filter=latest`、`filter=all` 与 `actions/runs` 完整分页及返回前二次复核）
和固定只读 `POST /graphql` PR rollup 查询（禁止 GraphQL mutation），核对受保护名称／App
15368 在两份 REST 集合中均恰为“基线旧 check + 声明当前 check”、相关工作流运行集合
恰为基线与当前声明的并集，且当前必需检查在 `OPEN`／`MERGEABLE`／`CLEAN` 的 PR rollup
中均为 `COMPLETED`／`SUCCESS`／`isRequired=true`。回放启用前的四项保护证据时，仍须按当时
工作流核对汇总成功，但不能推断当时已强制第五项。额外运行或 check、未知 suite、将基线当当前
或第二轮编辑观察均返回 `blocked`；声明身份、attempt、PR 或指针漂移返回 `state=stale`、
`live_eligibility=blocked`。

当前采用资格还要求取证工具、生产 classifier、workflow、Go module 与 verifier 的
实际构建／嵌入输入保持洁净；相关 staged、unstaged、untracked 或 ignored 输入均
阻断。Go 源码路径中的 `_test.go` 叶文件沿用测试排除规则；显式嵌入的文件及嵌入目录中的
文件和目录均为构建输入，即使名称以 `_test.go` 结尾也不能排除。
输入范围之外的 ignored 恢复 checkout 不影响资格，应保留其历史材料。
status 正常返回 `0` 仍可能报告 stale／blocked；采用前须实际确认
`live_eligibility=eligible_at_observation`，不能只看退出码或旧的 verification=passed。

退出码依次为：0 正常完成或 status-none，2 `E_INPUT`，3 `E_TRANSPORT`，
4 `E_INTEGRITY`，5 `E_VERIFY`，6 `E_STALE`，7 `E_BUSY`，8 `E_INCOMPLETE`，
9 `E_REMOTE_FAILURE`。stderr 仅保留错误码与安全摘要；原始 API 响应和认证下载
保存在私有 case，不能把 token、signed URL 或未过滤的响应复制进交付日志。

性能比较使用相同 checkout、Go、环境、runner 类别及缓存条件的配对样本，明确
记录实际 cache hit 和完整 job 路径；最多三对本地样本，不能用不同 tree 的历史
结果补样本。`ci-phase` 只表示 Go 命令和阶段耗时，不独立声称编译或迁移 body
耗时。候选必须先通过行为及库存等价验证，再按既定阈值决定是否采用；计时本身
不能证明优化收益。远端 baseline 与 candidate 顺序固定时应如实标明非随机实验。


前端 CI 和 `scripts/local-ci-parity.sh` 均通过 `npm run check` 继承中英文语言资源
key 对齐检查；正常 pre-push 调用本地 parity，不另设检查入口。该检查在依赖补丁校验后、
typecheck 前执行，也可在 `web/` 单独运行 `npm run check:i18n`。它只比较 `zh.ts` 与
`en.ts` 的叶子 key 集合：单侧缺失时报告缺失语言和排序后的完整路径并非零退出；语言文件
缺失或读取、语法、求值错误同样非零退出。它不校验翻译值、共同缺失的 key、代码引用、
动态 key、复数、间接引用或未使用的 key。

完整 PR 和 main push 在分类后并行启动三个独立的后端执行作业：`Backend Full Test & Build`
保留 lint、自测、全量测试及 60% 覆盖率门槛、构建与漏洞检查；`Backend Race` 执行原有完整
race 选择器；`Backend Backup Asset` 独立执行专项覆盖率（55% 门槛）和负载测试。专项使用
独立分母，全量覆盖率不能代替专项结果。三路各自检出并准备依赖，互不等待；原有测试命令、
恢复工具和失败诊断保留。

原名 `Backend Test & Build` 作为 required 汇总，等待分类和三路执行结束，源码路径检出同一
SHA 后核对各路结果及所有必跑步骤的完成证明。证明绑定仓库、run、attempt、SHA 与作业；
失败、取消、异常跳过、缺失证明或身份不匹配均阻断通过。分类失败或输出不可用时执行源码
路径，分类失败本身也阻断汇总。合法 metadata 路径跳过三个执行作业和汇总的两个源码步骤，
由原名检查验证完整来源 workflow。需要重跑时沿用 **Re-run all jobs**，使各路在同一次
attempt 重新执行；不能使用旧 attempt 的成功结果补全新一次运行。

完整 PR 和 main push 在分类后并行启动 `PostgreSQL Shard 1`、`PostgreSQL Shard 2`、
`PostgreSQL Shard 3`。每个 GitHub 托管 runner 独占同一版本的 PG18 服务，在 `backend/`
通过 `bash ../scripts/run-required-postgres-tests.sh --shard N --evidence-dir ...` 执行统一库存。
分片 1 还执行一次隔离的假进程协议自测和独立的真实备份恢复往返。分片之间没有失败即停的依赖。
库存、原生声明、AST 候选校验、超时、14 个 required 环境开关和逐测试事件失败规则见
[数据库合同](../spec/backend/database-guidelines.md#双引擎回归证据)。协议自测不能替代真实 PG。

每个分片在成功或失败时都尝试上传逐组 JSON 事件、脱敏 stderr 及摘要，产物名包含 run ID、
attempt 和分片号。完整源码路径上的 `PostgreSQL Migration Parity` 等待三个分片结束，
在检出源码前从工作区根目录逐一核对上游结果，此时 `backend/` 尚不存在。
上游失败、取消或意外跳过均阻断汇总。确认全部成功后才检出同一 SHA 并进入 `backend/` 验证产物。
汇总使用同一入口的 `--merge-dir`，按当前 checkout 核对仓库、SHA、run、attempt、库存摘要、
分片归属、选择器和文件摘要，逐组重放事件并核对摘要。只有完整且无重复的结果才上传原名
`required-postgres-evidence`，沿用原有全局编号及每组三文件的扁平归档格式。
分片或汇总失败时，先保全该次可得原件。需要重跑时选择 **Re-run all jobs**，确保同一次
attempt 重新生成全部证据。GitHub 的 **Re-run failed jobs** 只重跑失败作业及其下游，
成功的并列分片不会随之执行。汇总拒绝用早先 attempt 的产物补缺。
合法 metadata 路径跳过三个分片和汇总，受保护检查仍验证原完整源码运行。
证据文件写入、输出句柄关闭或读取句柄关闭失败也使 runner 失败；测试进程成功不能覆盖证据落盘或读取收尾错误。

逐组 JSONL 的 `Output` 最多保留首处可验证的源码位置，格式为
`basename.go:line: [redacted]\n`。位置必须来自本组当前 checkout 的普通 Go 源文件，
行号须在该文件范围内；symlink 文件、路径、未知文件、异常行号或无法建立源码允许表时
仍只写 `[redacted]`。正文、动态值及其余行不落盘，已知秘密在发布前继续替换。
该位置只表示测试输出引用的代码位置，不证明错误类别；没有合法位置时仍可能无法定位断言。
失败测试继续写失败 summary 并使命令非零退出，不因保留位置改变通过标准。

库存保留批量重试的事务竞争、授权、执行证据和迁移约束，配置导入/导出的BothEngines、
混合依赖环及HTTP静态场景，以及SSH替换/轮换的真实节点库存、锁后材料重分类、撤销、
proof到期、并发导入与结果未知清理。每个必需PG子路径均须实际run/pass，不能以SQLite、
父测试通过或空选择器掩盖缺失分支；新增PG声明与场景必须同步库存并通过独立census。
多来源任务的库存覆盖双引擎迁移、凭据绑定、任务激活竞争，以及文件和 PostgreSQL 的混合发布与归档验证。CI 把该 job 的 PostgreSQL 服务容器 ID 传给 `TEST_COMPOSED_POSTGRES_CONTAINER`。本地复验也须指向本次专用的 PostgreSQL 容器，测试在其中创建和清理自己的数据库。

修改 required PostgreSQL 库存或 CI 取证验证策略时，运行
`bash scripts/run-required-postgres-tests.sh --list-only`，校验库存与 census。源码取证复验使用候选 checkout 的已认证清单核对归档及每个测试结果。仅下游验证逻辑变化且上游身份不变时，保留既有采集与认证回执身份，重新计算验证与完成阶段；采集或认证逻辑变化按上述 `stale` 流程处理。按[取证回归](../spec/guides/testing.md#取证恢复与故障边界)构建真实 Go verifier，并运行证据回归。

升级策略只读预演的 `TestEscalationPreviewPostgres` 仍在库存中，使用随机隔离schema
验证真实路由权限、`REPEATABLE READ READ ONLY`、并发快照、零写入及取消清理。
Chromium真实后端单独选择 `escalation-preview.spec.ts`；普通mock配置排除它，
Firefox/WebKit下载项目不扩大。业务边界见
[升级预演合同](../spec/domains/alerting-health.md#升级策略只读预演)。

后端 lint 固定 `golangci-lint v2.14.0`（支持 Go 1.27），CI 固定的 action 使用
`install-mode: goinstall`，以当前 Go 工具链从源码安装该版本；本地
`scripts/lint-backend.sh` 通过带版本的 `go run` 以当前选中的 Go 工具链构建并运行，
两者同步更新。本地方式隔离工具依赖，不改项目模块或全局安装，也避免系统 Go 升级后继续
加载由旧 Go 构建的 linter。CI 继续执行配置 schema 校验、后端全范围 lint 和失败门禁，
保留 action 的缓存与注解处理；源码安装不依赖 GitHub Release 二进制资产，但仍依赖 Go
模块获取渠道，不能保证 Go Proxy 始终可用。升级 linter 后执行配置校验、全仓库 lint 和本地完整门禁。

默认浏览器矩阵由实际执行的 `ci.yml` 中 `Run backup-asset Playwright matrix` 步骤声明 `XIRANG_DEFAULT_BROWSER_CASES`，当前要求 171 项；真实后端矩阵由 `Run real-backend Playwright lifecycle` 步骤声明 `XIRANG_REAL_BROWSER_CASES`，当前要求 32 项。更新场景时同步修改对应计数，核对原生收集、选择和首次通过数；runner 与离线复验仍拒绝重试、跳过和缺失。离线复验从已认证的工作流读取期望值，不接受制品自报的期望数。历史工作流没有对应声明时，默认矩阵按 87 项、真实后端矩阵按 31 项验证；已有默认计数声明的工作流仍使用其声明值。更新计数不要求重新采集已通过认证的原件。

默认与真实后端矩阵在取证模式关闭 trace。首试失败或超时时，`run.jsonl` 的 `testEnd.detail`
和摘要 `firstFailures` 仅追加可用的固定阶段、步骤类别、用例耗时（毫秒）及同一测试文件的行号。
不采集异常正文、步骤标题、调用栈、页面内容、请求、附件或任意路径。重试成功仍保留首败并阻断门禁。

浏览器 CI 将 mock 三浏览器矩阵与真实后端场景分开：默认配置排除
`real-backend-smoke.spec.ts` 和 `lifecycle-p1.spec.ts`；真实配置的 `chromium`
项目依赖 `chromium-smoke`，在同一隔离后端上串行执行。Ubuntu runner 安装
Playwright 系统依赖、OpenSSH server 与 sqlite3，由脚本生成独占 SSH/数据库
fixture 并清理；不接受共享手工 fixture 作为自动化通过证据。命令、严格主机密钥
校验与清理边界见[测试指南](../spec/guides/testing.md)。

默认 mock 和真实后端均经安全事件 runner 执行，真实后端不再以 Chromium-only 选择
遗漏已声明的 Firefox/WebKit 项目。完整源码 CI 中账户恢复与完整 walkthrough 各有独立 job；
账户恢复保持安全 reporter 和零重试，walkthrough 独占4177，失败也汇编并上传证据。
原464场景不缩减，Docker/history新增状态由独立显式配置执行。正常 typecheck/check
包含严格 ES2023/DOM/Node 的全部 e2e 与 Playwright 配置，不把测试加入生产 bundle。
这些 job 均属于发布所要求的整轮 main CI；skip/list/重试后的成功不能替代首次实际通过。
默认矩阵增减场景时，只更新上述工作流声明，保留 [`ARTIFACTS`](../../scripts/ci_evidence/source.py) 中供历史工作流使用的原始计数。其他配置仍按各自的实际执行数量核对对应的清单，保留选中、收集和首次通过等严格校验。

cron job 使用本地同一隔离入口，PG18与工具容器每次独占，不复用 parity DSN。
Core双架构原生job保留静态及mutation检查，并运行locked Nginx live probe；资源清理失败
也使job失败。各入口与证据边界见[测试约定](../spec/guides/testing.md)。

Worker 完整 Compose profile smoke 的私有签名证据导出、七份文件和校验合同见
[测试约定](../spec/guides/testing.md#worker-profile-签名证据)。CI 只在 amd64 完整
profile smoke 成功后上传；arm64 原生闭包及扫描仍须分别验收。每个完整成功的 PR 源码、
合并后 main、Release PR 源码和发行 main 运行都须各用本次运行的原件验证，不能借用其他 run。

Core Compose 自测的 APK 绕过检查须完整消费经注释过滤的 Dockerfile：`pipefail` 下
`grep -q` 在命中后提前退出可能令上游 `sed` 收到 SIGPIPE，使已命中的检查误判为未命中。
使用输出丢弃的非 quiet `grep -E` 保留匹配规则；大文件 exec-form APK mutation 以
逐行输出的 `sed` 覆盖该场景。此项仅改变测试，无 API、配置、schema 或运行时变化，
不因此单独发行新版本。

更新工作流 action 时：

- GitHub 官方和第三方 action 均固定完整 commit SHA，并保留版本 tag 旁注。
- 修改前用 `git ls-remote` 解析目标 tag；附注 tag 应解析到实际提交。
- 核对目标版本的 `action.yml` 或 `action.yaml`，确认 `runs.using` 兼容当前 GitHub Actions runtime。JavaScript action 的 Node 24 迁移要求不得用临时 Node 20 opt-out 长期绕过。
- 已归档或废弃的 action 应迁到受维护上游，再更新版本。Release Please 使用 `googleapis/release-please-action`。
- 修改发布工作流时分别验证 amd64/arm64 构建和扫描的实际平台选择；multi-arch manifest 成功不能证明每个平台扫描正确。

所有工作流的 `actions/checkout` 统一固定为 `v6.1.0` 的实际提交
`d23441a48e516b6c34aea4fa41551a30e30af803`，保留版本旁注和 Node 24 runtime。
上游 `v6.1.0` tag 直接指向该提交。
CI 静态合同测试检查 checkout 使用完整 40 位十六进制 SHA 引用，并保留事件 SHA、历史、
metadata 分支及 required 检查的约束；不将某次 action 摘要写死为永久测试期望。
SHA 的实际 commit 对象身份仍须按上述上游 tag 解析规则核验，格式检查不能替代对象核验。

Worker smoke 与其自测对闭包上传和下载 action 的完整 SHA 及版本旁注进行精确断言；
升级这两个 action 时须同步 `scripts/test-asset-worker.sh`、
`scripts/test-asset-worker.test.sh` 中的断言及未固定 SHA mutation，保留闭包生产、
下载、架构绑定和拒绝未固定引用的检查。自测通过不能替代原生双架构镜像、真实制品
传输或 Docker Hub 凭据路径验收。

### Core 双架构持续构建的证据边界

CI 的 `docker-build` 作业在 `ubuntu-24.04` 与 `ubuntu-24.04-arm` 上分别原生构建
`amd64` 和 `arm64` Core 镜像，不安装 QEMU。该作业使用固定 SHA 的 Buildx
Actions，以 `push: false`、`load: true` 将单平台镜像只加载到当前 runner；不登录
Docker Hub、不读取发布凭据，也不创建远端 digest、manifest 或 provenance
attestation。

每个矩阵任务都检查本地镜像的 `.Os`、`.Architecture` 与矩阵值匹配，并要求
`.Id` 与 Buildx `imageid` 输出相等且非空。在默认 64 MiB `/dev/shm` 下，同一 image ID 的内置扫描器必须通过 `scripts/test-bundled-scanner.py`。大归档先放入 66 MiB 的数据，再放入嵌套 ZIP，分别验证清洁结果和 EICAR 测试特征检出。ARJ 用例验证普通数据误匹配时能完成扫描、有效嵌入归档可处理、损坏的顶层归档和已识别但截断的嵌入归档不能通过。Trivy 按本地镜像 ID 和 `TRIVY_PLATFORM` 执行下述判定。随后以架构专属的 Compose tag/project 验证 Core 就绪。

#### 镜像层复用与下载量

All-in-One 在锁定的 Nginx 基础镜像上按原顺序执行两次离线安装，导出合并后的文件树，避免旧库的删除记录带入构建时间。`bundled-runtime` 将系统依赖、字体、OCR 数据和 LibreOffice 分层，同一层内的包升级会使整层重新下载。三份签名库按 `main`、`bytecode`、`daily` 分层，使用固定的镜像内路径。最终构建仍在程序、权限就位后验证种子和运行时闭包。时间规范化不涉及网页缓存验证时间，也不改变日库的签名构建时间。

两个原生平台均以同一份已选病毒库输入关闭构建缓存，单独重放 `bundled-runtime`，其各层 DiffID 必须与成品镜像的对应前缀一致。该检查覆盖安装副作用和归档元数据。压缩方式也会影响下载量，因此正式发布还会在更新标签前记录 `latest` 的索引摘要，在发布后按新旧索引逐平台统计新增、共享的压缩层大小和连续相同的前缀层数。经典存储另按首个不同层起的全部后续层去重估算，即使后面有相同摘要也计入。统计失败时标记未知，不修改发布和安全判定。

比较指定的两个已发布版本可运行 `python3 scripts/image-delta.py 0.80.4 0.81.1`。该命令只读 Docker Hub 公开清单。新增量为新版中旧版没有的 layer digest 对应的 `size` 之和，每个平台独立去重，不计配置、证明和传输重试。仅应用变更时以每架构新增低于 100 MiB 为排查参考。若明显超出，先看依赖、病毒库和压缩设置是否实际变化。首次切换布局和依赖正常更新不受此估算限制。

#### 镜像安全判定

两个架构的 Core 和 Worker 均必须扫描。源码 CI 保留 `HIGH,CRITICAL` 和 `ignore-unfixed: true`
的原有报告范围。Trivy 输出 JSON 和软件包清单，`exit-code: 0` 只将发现项交给紧随其后的
`Evaluate image security` 判定。扫描执行失败、报告不完整、证据上传失败均阻断。没有发现项时
`Confirm strict image security` 才能成功。普通开发 PR 和普通 main push 还可以按下表处理。

|发现项|开发资格|发行资格|
|---|---|---|
|所有发现均为继承的 Alpine HIGH 且 `UPSTREAM_PENDING`|告警通过|阻断|
|`FIX_AVAILABLE`，该架构官方已提供达到或高于修复要求的版本|阻断并更新|阻断|
|新增或变更包、CRITICAL、其他生态、秘密、未知或不受支持|阻断|阻断|

PR 绑定合成提交的实际 base/head，main push 绑定事件 `before` 与 `after`。按镜像角色、架构、
安装版本以及 APK 内容摘要或基础镜像平台摘要确认继承。Core 只叠加 Worker 实际归档安装的包。
同版本重叠的 Core 与 Worker 包要求双方来源均未变化。这个判断证明同一依赖已在基线中，
不代表当时安全库就已收录该公告。相同版本换字节也不能沿用。

仅对 [Alpine 仍支持](https://alpinelinux.org/releases/) 的 3.23 main 使用该规则，截止 2027-11-01。
用基线保留的原生 Alpine 镜像和其自带的公钥读取当次官方签名索引，按 `apk version` 比较各项修复
门槛。目标包缺失、过旧或无法取得可信索引时按未知处理。上游发布后，在下一次源码扫描中重新判定，
不能使用永久豁免或跨架构替代。metadata 只复用既有源码结果，不刷新上游。构建输入按下文的
[输入扫描与发行资格](#输入扫描与发行资格)判定，定期审计仍执行严格扫描。

在作业摘要、日志及 `image-security-<角色>-<架构>-<attempt>` 证据中查看结果。原始报告可能含有秘密，
仅保留报告摘要和判定所需字段。`Report upstream pending` 与严格证明互斥。告警通过仍须按原要求完成
所有其他作业。Release Please 分支或发行清单变化采用严格判定，GitHub Release 和镜像发布另核主干严格证明。

正式发布所需的按 digest 推送、远端 digest 扫描、multi-arch manifest/tag 提升、
凭据使用和 provenance attestation，仍只由[发布手册](release.md)规定的发布工作流
提供证据；不得用持续 CI 的绿色结果替代这些证据。

仓库不依赖 Codecov 账户或上传令牌。覆盖率由 CI 自行阻断：后端总覆盖率和备份资产专项阈值、前端非空 LCOV；竞态、漏洞、PostgreSQL、浏览器和容器验收各自保留。

备份职责收敛后，CI race列表不再引用已删除的节点probe、metrics、系统日志或服务
uptime包，也不运行服务监控配置专属race；按需SSH、任务、备份资产及投递并发检查保留。
CI race 命令显式设置每包 `-timeout=20m`，覆盖 Recovery 完整集成套件的累计执行时间；保留完整包列表、竞态检测和失败退出。该值仅是测试进程预算，不改变产品任务、租约或读取期限；达到上限仍须根据逐测试进度和堆栈调查，不自动重试或跳过测试。
统一PG库存包含退役后的直接/升级投递围栏、退役schema与启动保护器漂移、策略创建及调度双引擎parity。
删除看板只移除其专用网格依赖，任务图表仍使用Recharts；锁文件和bundle budget门禁不变。

通知投递统计、自动化执行历史、失败任务摘要及生产者历史保全仍由各自领域测试证明；
它们现在由统一库存串行选择，而非相邻独立selector步骤。库存包含
`TestAlertDeliveryStatsPostgres`、`TestAutomationRuleLogsPostgres`、
`TestAutomationRuleLogsDispatcherPostgres`、`TestTaskFailureSummaryPostgres`、
`TestRecoveryPointProducerRetentionConsumersPostgres` 和
`TestRecoveryPointProducerRetentionPublicationPostgres`，保留原授权、真实Dispatcher、
迁移库Manager清理、搜索/生命周期解析及Prepare并发语义，不以optional skip代替PG。

Recovery授权收据库存保留
`TestRecoveryAuthorizationReceiptRollbackBeforeCommitPostgres` 和
`TestRecoveryAuthorizationReceiptReaperHandlesAllEffectKindsPostgres`：
exact-mirror删除授权基于真实已暂停执行证据验证事务回滚；清理用例通过真实授权生成
短有效期收据并等待数据库时钟，不修改不可变收据或绕过数据库约束。

真实后端 Playwright smoke 在独立 CI 步骤先编译服务以准备 Go 构建缓存，避免冷缓存依赖下载和首次编译消耗浏览器 webServer 的就绪窗口。smoke 仍由隔离脚本构建并启动临时二进制与数据库，保留原有就绪超时及真实浏览器断言，不复用外部运行中的服务。

独立 Mock 可访问性走查使用 `web/` 下的 `npm run walkthrough`，不属于普通
`npm run e2e` 的收集范围，也不替代上述真实后端 smoke。该命令独占启动 Vite，
执行固定 464 场景，并输出候选指纹绑定的运行目录；在根目录显式执行
`node web/scripts/compile-walkthrough-evidence.mjs --run <目录>` 验证证据。
矩阵、严格 Mock、重试与缺失测量规则统一见[前端质量合同](../spec/frontend/quality-guidelines.md#独立-mock-浏览器走查)。

## 镜像构建依赖

读取 Docker Hub 构建输入时，拉取授权只用于最初的 Registry 请求。镜像清单协商头也只发往原始清单接口。重定向下载沿用存储服务提供的签名地址，仍按请求的摘要核验返回内容。排查选种失败时可核对失败步骤和 HTTP 状态，日志中不要记录授权头或带签名的下载地址。

构建内置扫描器前，源码 CI 与正式发布各自在上游作业选出一份按摘要固定的官方数据输入，再传给本次两个架构。该输入仅通过只读挂载向 `scanner-seed` 提供三份 CVD 数据，不提供扫描器或运行库。验证器仅使用已固定的工具，核对签名、构建时间、版本和内容摘要。架构原生构建由 `asset-bundle-build` 原位校验各文件并生成匹配的运行时闭包。保留输入中的工具链版本独立于病毒库刷新，不能用浮动标签替换 Dockerfile 中的基础镜像或离线 APK 清单。

源码 CI 的 `Scanner Definitions` 是独立作业，只有 Core 的两架构镜像构建依赖它。作业始终使用固定名称，避免 GitHub 在跳过时返回未求值的名称表达式。元数据事件必须有且仅有一条同名作业记录，状态为 `completed`、结论为 `skipped`。事件分类和记录上传不访问病毒库来源。

根 `.dockerignore` 用通用的 `.*` 规则排除仓库根目录的隐藏配置、工具状态与本地
worktree，不按工具名称维护清单；Docker 自身所需的构建控制文件仍按客户端规则处理。
这些排除规则保护构建上下文传输，不仅是最终镜像内容。更换或退役工具时须保留这层
保护，并验证 Core/Worker 的 `COPY` 输入仍可用；模块内的必要隐藏构建文件不应被
根目录规则误排除。

基础镜像、完整 APK 事务和显式精确版本由输入 lock 绑定。Core/Worker 的 APK 安装
使用 `RUN --network=none`，只读取固定 digest carrier 的 `/inputs`；禁用软件源
解析与在线回退。软件源仍可能移除旧包，因此新输入的采集必须分别在该 Alpine
分支的 amd64 与 arm64 原生环境完成。`apk` 显示的已安装版本不代表软件源仍可安装。

### 构建输入保留与更新

#### 版本策略与上游异常处置

默认沿用已验证且仍受支持的精确版本。安全修复、支持期结束、兼容性或明确的功能需求才触发更新。
PR 说明升级原因、所需的最低版本、两个架构的实际差异和回滚目标。同一稳定分支中优先选满足要求、
改动最少的版本。上游出现更新版本本身不触发采用。历史归档仍须接受当前扫描，扫描失败不能以
过去的成功抵消。默认共享直接依赖版本，需要差异时按平台分别锁定，两个架构执行相同的验签、
断网重放、功能验证及安全扫描。仓库最新可用版本仍可能缺少必要修复，不能据此豁免扫描。

出现缺包时先区分上游未发布、镜像分发延迟、索引读取失败与已替换的旧版本。记录架构、稳定分支、
所需及可用版本、时间和官方构建记录。以下时间是维护建议，不是上游承诺，也不是自动重试策略。

|持续时间|维护动作|
|---|---|
|0～3 小时|保留候选，按需观察，避免重复启动采集|
|3～6 小时|比较官方构建日志与多个镜像，同一 Alpine 分支逐架构核实|
|6～12 小时|检查历史输入能否保留无关版本，缩小更新范围|
|12～24 小时|确认基础设施状态，核对已有工单并向上游提供可复现的版本差异|
|24～48 小时|评估同一稳定分支的其他可信归档，仍须核实原始签名与完整性|
|超过 48 小时|按实际交付紧迫性复核替代基线或应急构建成本，变更信任边界需单独决策|

等待期间保持完整 CI 和发布门禁。不要混装不同 Alpine 分支，也不要为赶进度放松签名、扫描或跨架构约束。

#### 分架构固定版本

仅使用共同版本时继续使用规格与锁的 `schema_version: 1`。需要在某个角色中固定不同的直接依赖
版本时，将 `spec.json` 的 `schema_version` 设为 `2`，保留默认 `roots`，在对应角色内增加
`platform_overrides`。例如，下面的局部示例表示只替换 amd64 的 BusyBox 系列，arm64 沿用
`roots` 中的精确版本。示例仅说明结构，采用前逐个平台确认修复要求和实际供应。

```json
{
  "platform_overrides": {
    "linux/amd64": {
      "busybox": "1.37.0-r34",
      "busybox-binsh": "1.37.0-r34",
      "ssl_client": "1.37.0-r34"
    }
  }
}
```

只允许 `linux/amd64`、`linux/arm64`。覆盖只能替换已有包的版本，不得删除或增加包、写入范围、
重复默认版本或同时覆盖同一个包的两端。两端版本收敛后改回共同默认值并移除冗余覆盖，
所有角色均无差异时回到 v1。基础镜像来源和 ClamAV 源码仍共享。新锁保留配方声明，原生
manifest 和安装器使用解析后的本机精确列表。按同一架构检查共享组件的兼容性与配套子包，
尤其注意内置 Worker 不能降级 Core 已安装的包。扫描器、文档转换工具、编译器等影响处理行为的
依赖优先同版，产生差异须在 PR 说明两端版本、变更依据和功能兼容性证据。

#### 选择性更新

原有完整采集流程继续可用。若仅需修改少数包，在维护分支修改 `deploy/build-inputs/spec.json`
中的直接依赖，同时加入仅供本次采集使用的 `deploy/build-inputs/refresh.json`。只修改直接依赖时
该文件内容为 `{}`。需要联动升级的传递包按角色明确列出目标版本。例如，Core 的 `sqlite` 在
配方中更新，另两个角色需要同步升级已安装的运行库时，可使用以下结构，具体版本以核对结果为准。

```json
{
  "clamav-builder": ["sqlite-libs=3.54.1-r1"],
  "worker-runtime": ["sqlite-libs=3.54.1-r1"]
}
```

传递依赖也可以按平台单独选择。下面仅展示 `refresh.json` 的写法，正式版本须满足当时的门禁。

```json
{
  "worker-runtime": {
    "linux/amd64": ["cups-libs=2.4.21-r0"],
    "linux/arm64": ["cups-libs=2.4.20-r0"]
  }
}
```

只更新一个架构时省略另一个键。两端共同的联动项可放进同级 `common` 数组，不能再在平台数组
重复指定该包。旧式角色数组继续表示共同选择。平台专属项必须存在于该平台原有事务，不能用来
覆盖直接依赖。仅传递依赖有差异时，无需升级规格版本。未指定的部分仍按各自的历史输入冻结。

本地可从未修改的已采用基线目录进行预检。以下示例在 `main` 检出目录执行，候选文件位于另一个目录。

```bash
python3 scripts/build-inputs.py preflight --baseline deploy/build-inputs \
  --spec "$CANDIDATE/spec.json" --updates "$CANDIDATE/refresh.json"
```

维护工作流在预检时固定一次 `main` 提交。两个原生采集任务与汇总均读取该提交的配方、锁和
清单。预检只计算哪些精确包能由已有输入提供。两个架构可从不同的旧传递版本更新到同一指定版本，
仅单一架构原有的传递包只在该架构处理。正式采集从保留仓库按平台摘要拉取基础镜像与角色归档，
核对内容身份，并以基础镜像自带密钥验证 APK。未解冻的包以本地文件参与安装，求解冲突时
先查明必须联动的包，再逐项修改候选。不会自动解冻同名系列或扩大升级范围。

更换基础镜像、移除直接依赖或改变安装器时，应移除维护分支的 `refresh.json` 并按完整采集流程
重建。没有这个文件时，预检和采集始终走完整路径。不要把临时选择文件带进采用 PR。
采用前逐角色比较两架构 `installed` 与 `apks` 的增删、版本、摘要和 Worker 投影，复核联动原因，
特别检查 Core 与 Worker 共用的包在组合安装时没有降级。候选必须自包含，保留所有复用的实际 APK，
并通过原有断网重放、扫描、证明与整体验收。需要回退时使用此前已采用且仍符合当前安全门槛的整套输入。

#### 按需监测上游版本

[Watch APK Build Inputs](../../.github/workflows/watch-build-inputs.yml) 在 UTC 00:17、06:17、
12:17、18:17 定时运行，也可在 Actions 选择 `main` 手动运行。只执行该次 `main` 上的代码，
权限为 `contents: read`、`actions: read`。不登录 Docker Hub，不安装目标包，不触发采集、采用或发布。

- **生产等待自动观察**。锁含 `development_only` 时，校验配方、清单和等待回执，从实际安装库存
  和回执提取每个平台、角色、包及全部修复门槛。用锁定的 amd64 Alpine 镜像和目标架构公钥，
  每个 Alpine 分支和架构读取一次签名 `main` 索引。`apk` 比较版本，等于或高于门槛均视为有供应。
  采用严格锁后自动停止这部分检查。
- **可选精确预检**。确认没有其他维护者在用 `watch-apk` 后，可从 `main` 建立该独立分支，
  只提交候选 `spec.json` 和可选的 `refresh.json`。每次从同一观察提交读取两个文件，基础镜像须与
  `main` 一致。按前述选择性更新规则更新该分支，结束后删除该分支。它不匹配 `build-inputs/**`，
  不影响生产等待观察。原定精确版本可能已撤下，即使更高修复版本已有供应也需调整候选后重新预检。

在运行 Summary 核对 `main`、生产锁摘要、观察提交、时间和各角色的供应表。`inactive` 表示两种
目标都不存在，未查询索引。`missing` 表示仍在等待，`partial` 表示仅部分门槛满足或两种检查结果
不同，`available` 表示所查条件均已满足。优先评估全部门槛满足的角色，检查同时受影响的其他安装
事务。即使全部有供应，仍须通过原生采集、安装后扫描和正式准入。观察结果不能用于放行。

首次观察或目标、门槛满足情况改变时查看 Actions 的 notice 或 warning。仅时间、索引摘要或
不跨门槛的上游版本变化不会重复提醒。不会主动发邮件、创建工单或发送聊天消息。`error` 会使
作业失败，检查基线回执、索引验签和候选配置。有效观察和错误状态制品保留 30 天，含运行身份和
生产修复查询的索引摘要。无法验证历史制品时保留失败摘要，不覆盖历史。无历史时按首次观察处理。

#### ClamAV 构建病毒库预警

[Watch Scanner Definitions](../../.github/workflows/watch-scanner-definitions.yml) 每天 13:37 UTC
（北京时间 21:37）在 `main` 运行，允许从 Actions 选择 `main` 手动复核。单个 amd64 runner
按[正式选种规则](release.md)拉取官方镜像、提取三份 CVD 并用固定验证器验签，不启动候选镜像，
不构建或推送产品。读取镜像会消耗带宽和匿名拉取额度，同一摘要只检查一次。

| 状态 | 实际含义与处理 |
| --- | --- |
| `healthy` | 所选日库剩余超过 48 小时。提前结束后 `unchecked` 的来源未核对。 |
| `expiring` | 剩余 24 至 48 小时（不含 24）。查看是否有已验证、有效期更长的 `alternative`。 |
| `critical` | 尚未过期且剩余不超过 24 小时。计划发行前复核上游更新和正式选种结果。 |
| `unavailable` | 已检查的官方来源没有符合要求的组合。核查日库是否满七天、签名和防回退约束。 |
| `error` | 无法确认供应。核查基线、网络、Registry 及验证器，再从 `main` 手动复核。 |

临期时才追加检查剩余标签，替代结果不改变 `selected`。部分来源不可读时仍可使用已验证的合格组合。
前两级预警不阻断普通 CI，后两种故障使观察作业失败。Summary 与日志列出来源结果，
`watch-scanner-definitions-state` 保留 30 天，含运行、镜像和所选三份库的身份及时间。
首次或等级、替代供应有无变化时产生 Actions 提示，恢复正常时发出 notice。请查看 Actions，
成功作业的 warning 不保证主动送达。历史制品校验失败时观察作业失败，不覆盖状态或宣告恢复。
此检查不反映部署实例的实际库龄，不能替代 CI、正式发行选种或成品验证。

#### 双架构开发输入基线

[采集运行 53086236371](https://github.com/xiangnan0811/xirang/actions/runs/53086236371/attempts/1)
的配方提交为 `a0b0301475629f3fd64165d838008d6238173fb3`，已验证的 lock SHA-256 为
`01de68a027932dea68af19f1909645d9ed4d09b1ceef0b0857a47ec9c8ca174f`。
相对[上一基线](https://github.com/xiangnan0811/xirang/actions/runs/50651712030/attempts/1)，
两个架构的 `core-runtime` 将 `sqlite` 从 `3.54.1-r1` 升至 `3.54.1-r2`，
`worker-runtime` 和 `clamav-builder` 同步更新 `sqlite-libs`。Core 通过内置 Worker
安装事务取得新版运行库。四个基础镜像和其余 APK 保持不变。五个角色的归档引用均已更新，
其中 `cgo-builder` 和 `supercronic-builder` 的四份安装清单与上一基线一致。

两个架构的 Alpine 3.24 构建角色共用 BusyBox `1.37.0-r35`，Alpine 3.23 的三个角色仍用
`1.37.0-r34`，Worker 的 `cups-libs` 为 `2.4.21-r0`。直接依赖版本一致，配方沿用 schema 1。
十份安装后扫描均严格通过，锁不含 `development_only`。发行仍须核对四份成品镜像严格证明。

#### 原生采集与证明

精确版本更新仍负责安全维护；历史可重建性还需要保存原始输入。
本仓库采用完整 APK 输入归档，并保留它们安装所依赖的原始基础镜像：

| 路径 | 能保证的范围 | 维护与存储取舍 |
| --- | --- | --- |
| 持续更新精确版本 | 及时修复当前分支的兼容性与安全问题 | 仍需双架构验证；不保留已消失的旧版本，单独采用无法保证历史构建 |
| 完整 APK 集合＋基础镜像保留（采用） | 保存过的精确安装事务可验签、核对内容并断网重放 | 五种事务各两份清单，保存原始压缩 APK 和必要的基础层，复用共享 CGO 输入 |
| 另外保留已安装的工具链／运行依赖镜像 | 可直接复用安装结果，减少重复安装时间 | 仍需双架构构建、扫描、来源证明和保留策略；若还保留 APK，会增加安装结果层的存储与维护对象 |

已安装依赖镜像目前只用于采集验收与扫描，不另外长期发布。后续若安装时间成为
瓶颈，可把它们作为由现有归档重建的缓存；原始 APK 与基础镜像仍是重建输入。
不把普通构建缓存、短期 Actions artifact 或仅固定上游 digest 当作长期留存。

[输入规格](../../deploy/build-inputs/spec.json)定义五种安装事务：

| 输入角色 | 安装起点 | 使用者 |
| --- | --- | --- |
| `cgo-builder` | Go / Alpine | Core 与 Worker 共用 GCC、musl 开发工具链 |
| `supercronic-builder` | Go / Alpine | supercronic 构建阶段的 Git 依赖 |
| `core-runtime` | Nginx / Alpine | Core 运行时直接及传递依赖 |
| `worker-runtime` | Alpine | Worker 解析器、语言、字体及传递依赖 |
| `clamav-builder` | Alpine 3.23 | 仅构建 ClamAV 的原生编译工具及开发库，不进入运行时 |

roots 固定具体包名和版本，不使用可由多个包满足的虚拟名称。Core 的 SSH 客户端
明确选择 `openssh-client-default`，避免 `openssh-client` 在 default 与 krb5 provider
之间重新选择；当前精确版本以输入规格和 lock 为准。

[双架构开发输入基线](#双架构开发输入基线)沿用的上一版归档来自提交 `ab2c21109ab69668fa0cc85d88ba86fd16210d3b` 的[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/48725813528)。当时的 lock、十份 manifest 和 Worker 投影均经来源绑定的签名证明及内容核验。Go 来源为 `golang:1.27.5-alpine3.24@sha256:b06f2e2c1335c73a9a528db388690cf5190e2d93d1352bfe962ddd2cfc21b968`。双架构 Core 同步采用 OpenSSH 10.2_p1-r2，Worker 的传递依赖 `dbus-libs` 更新为 1.16.6-r0。

先前提交 `f2eb82e7aff90b3b00da64655e09f2d5ef755bd4` 的[原生采集 Q2](https://github.com/xiangnan0811/xirang/actions/runs/42972630089)使用 Go 1.27.4。
Core 保留 Nginx 基础镜像，并以 `libxslt=1.1.43-r4` 直接 root 将基础镜像内 r3 升级为 r4，
Worker 不新增该 root，双架构实际事务以传递依赖将 r3 升为 r4，修复
[CVE-2026-87636](https://security.alpinelinux.org/vuln/CVE-2026-87636) 和
[CVE-2026-9947](https://security.alpinelinux.org/vuln/CVE-2026-9947)。
先前采集 Q42969169392 因旧 `git=2.54.0-r0` 不可安装而失败；Q2 双架构实际采用
`git=2.54.1-r0` 及同版本 `git-init-template`，Git 仅用于 supercronic 构建阶段，
不加入 Worker inventory。[Git 上游安全公告](https://github.blog/open-source/git/git-security-vulnerabilities-announced-7/)
列出 2.54.1 的安全修复。

八份 manifest 的实际安装差异还包括新 Go 基础镜像带来的双架构共享 CGO 和
supercronic builder 变化：Alpine release 3.24.2 → 3.24.4、apk-tools／libapk
3.0.8 → 3.0.9、CA 证书及 bundle 20260909 → 20261020、libcrypto／libssl
3.5.8 → 3.5.9；Alpine 主线不变。两架构 Core 和 Worker runtime 的安装差异均为
libxslt r3 → r4。必须审阅完整八事务及其生成投影，不能只核对直接 root 或手工拼写摘要。
输入采集成功不代表最终产品镜像、正式发行或生产部署已完成。

[Preserve Build Inputs](../../.github/workflows/build-inputs.yml)在 `build-inputs/**`
维护分支的相关文件 push 或手动执行时，先检查 amd64 和 arm64 两端的精确包版本。
任一架构缺包或索引无法核实时，两端都不启动采集，避免在已知另一端无法安装时写入单架构归档。
维护者也可在推送前运行 `python3 scripts/build-inputs.py preflight`，用 `--spec <路径>` 检查候选配方。

预检读取固定基础镜像安装前的包清单，按其 Alpine 分支检查官方 main 和 community 索引。
基础镜像已提供的同版本包可直接满足要求。更换基础镜像时，工具通过 Docker 读取对应平台的
安装数据库。缺包时按架构、角色和版本核对上游供应情况，下载或解析失败时先排查索引读取问题。
预检只判断当时的直接依赖可用性，不能证明传递依赖可解、APK 可下载或来源可信。
推送前后仓库内容可能变化，采集开始后的单架构失败仍可能留下独立的输入归档。

预检通过后，原生 amd64 与 arm64 runner 分别执行正式采集。
采集保留一次真实安装事务下载的全部原始 APK、包名/版本/架构/大小/SHA-256、
安装前后完整 inventory、原始可信密钥和已验证索引证据。基础镜像已提供且未改变的
包由该镜像承载；新增或升级的每个传递包必须有归档 APK。两个架构独立解析、验证、
断网重放和扫描，不能把 amd64 包清单复制成 arm64 输入。
零安装大小的元包可能只凭索引进入安装数据库而不产生下载缓存；采集器对照完整
安装差异，按精确版本补取缺失 APK，再统一验签，不能只复制缓存目录作为完整集合。
Alpine 索引可能将 `noarch` 改写成仓库架构；归档保留在线安装清单作为证据，
离线目标清单采用已验签 APK 自身的 `noarch` 声明，仍逐项精确比较包名、版本和
安装后架构，不能因此接受来自另一原生架构的包。

`clamav-builder` 的 BusyBox 系列版本见[双架构开发输入基线](#双架构开发输入基线)。两架构都需要
`linux-headers=6.16.12-r0`；每个架构仍独立保存并验签完整解析结果。采集时从
上游下载或从已验证的相同归档复用 ClamAV 1.4.4 源码，核对 SHA-256
`1f3c2401af7b388a13ffed7e6f72b5e70f1bed7c82c34c218379d0ee45595616`，
源码身份进入事务 manifest 和 lock，原始字节随该角色 carrier 长期保留。正式构建从
固定 digest 的 `clamav-builder-inputs` 挂载 `/inputs`，以离线安装器验证角色、架构、
roots 和全部字节，再从挂载内 `source/clamav-1.4.4.tar.gz` 读取源码，不在线下载。
该构建环境最初来自配方 `c7ebf85e55b805af48993eb712ae76b02577c5a1` 的[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/48315394874)。ClamAV 构建环境使用 `busybox`、`busybox-binsh`、`ssl_client` 的 `1.37.0-r31` 和 `musl`、`musl-dev`、`musl-utils` 的 `1.2.5-r24`，修复 CVE-2026-140044 与 CVE-2026-107891。构建包随该角色留存。该次采集将 Worker 运行时的 `xz` 和 `xz-libs` 从 `5.8.4-r0` 更新为 `5.8.5-r0`，并采用传递依赖 `libffi=3.8.3-r0`。最终两架构的镜像验收继续验证实际运行库和大归档扫描。

归档复用 `docker.io/linnea7171/xirang` 与已有镜像推送凭据。每种输入各保存两份
平台 carrier；Go、Node、Nginx、Alpine 的原始平台 manifest 和 blob 同时保留。
上游多架构 index 原始字节作为证据保存，保留仓库另建只含这两个平台的 index，
不宣称它与上游包含其他架构和证明的 index 具有相同 digest。
`inputs-*`、`base-*` 标签包含内容标识且不允许覆盖冲突；消费引用固定 digest。
这些标签只承载构建输入，不是可部署的产品版本，不触发正式镜像发布。

流程先在原始基础镜像中安装，并在禁网的新构建中重放，验证缺包、字节篡改、
无可信签名、错架构及额外包都会失败。APK 签名使用安装起点内的可信密钥；归档
附带密钥仅供审计，不能成为独立信任根。

#### 输入扫描与发行资格

两个架构各自扫描五个安装后镜像，保留 Trivy 的 `HIGH,CRITICAL` 和 `ignore-unfixed: true`。
扫描输出 JSON，工具在登录保留仓库前核对本机镜像 ID、完整 APK 清单和发现项。
不能用仅存放压缩 APK 的 scratch carrier 扫描替代安装后扫描。完整采集和变更过的事务必须严格通过。

选择性采集时，只有与固定主干基线清单完全相同、重新验签并断网重放的事务，才可按
[镜像安全判定](#镜像安全判定)接受全部为 `UPSTREAM_PENDING` 的发现。只复用已核对的原 carrier
摘要，不发布带告警的替换包。新增或变更包、可用修复、未知结果以及任一缺失或跨 attempt 的
回执都会阻断。需要重跑时整次执行，不能拼接两个架构的历史结果。

`cgo-builder` 和 `supercronic-builder` 使用 Go 基础镜像，按原生平台从主干锁定位保留的
Go 镜像，用它自带的可信公钥核验 Alpine 3.24 main 索引。只在[官方支持期](https://alpinelinux.org/releases/)
内（2028-06-01 前）允许这两个角色以完全未变化的输入申请上游等待资格。不得借用 3.23 的索引或
另一架构的结果。产品镜像和其他角色的适用范围不变。扫描告警仍会阻断整份输入的正式发行。

两平台均完成判定后才生成并证明候选锁。任一角色存在上游等待时，锁中的 `development_only`
按平台与角色绑定 manifest 和安全回执摘要。采用时一并提交 `deploy/build-inputs/security/` 下
对应回执。即使最终产品只包含构建器输出，没有直接包含该包，整份锁也只允许开发使用。
不得手改锁或删除回执来解除限制。上游恢复后按平台选择修复版本，重新采集并核对十份严格结果，
再从同次已证明候选采用。产品扫描和运行时闭包仍独立执行。回退时保持锁、回执与消费文件匹配。

candidate artifact 传递 lock、完整包 manifest、必要的安全回执和 Worker 投影，Actions artifact
保留期不承担长期 APK 保存。维护者下载同一成功 run 的 `build-input-candidate`，
先核对来源 SHA 与 attestation，再验证和采用真实消费锁定：

```bash
gh attestation verify <目录>/lock.json \
  --repo xiangnan0811/xirang \
  --signer-workflow xiangnan0811/xirang/.github/workflows/build-inputs.yml \
  --source-digest <成功采集运行的完整提交SHA> \
  --deny-self-hosted-runners
python3 scripts/build-inputs.py verify --candidate --lock <目录>/lock.json
python3 scripts/build-inputs.py adopt --candidate <目录>
python3 scripts/build-inputs.py verify
```

`adopt` 按锁生成 Dockerfile 离线安装参数和 Worker 包版本清单。逐项审阅生成结果，确认
共享角色保留显式 roots，差异角色按 `TARGETARCH` 选择正确版本，未知架构直接退出。
新输入不会在采集后自动成为产品构建输入，lock 的变更仍需 PR 审查和完整 CI。
安装器或需求变更必须重新采集、验证和审查，不能手工伪造真实制品 digest。

安全更新以规格中的必要版本或基础镜像变更开始，在维护分支重新生成候选。
共享输入变更要验证两种使用者，Core 专属输入本身不进入 Worker 工具链投影。
当前新采集一次重建五种事务；即使起因是 Core 修复，重新解析时若 Worker 或共享
CGO 的传递依赖也发生变化，仍须按实际内容差异处理 Worker 身份与制品更新。
禁止通过放宽版本、关闭签名、临时漏洞豁免或回退在线安装使候选通过。
保留旧输入只提供重建能力；旧版本仍须通过当时执行的漏洞门槛才能重新发布。

[Audit Preserved Build Inputs](../../.github/workflows/audit-build-inputs.yml)每周及手动
执行匿名冷读取、双原生架构断网重放和当前漏洞扫描。它不使用推送凭据、不更新
锁定、不删除输入；失败须检查归档可用性、数据完整性或新增漏洞，再通过维护 PR
处理。普通产品 CI 继续生成最终 Worker closure、验证签名 bundle、执行 Compose
smoke 和两架构镜像扫描；保留输入检查不能替代这些运行时证据。
审计历史 lock 时可用 `--lock <历史 lock>` 和 `--spec <该 lock 对应的历史 spec>`
指定同一来源版本的规格、lock 及同目录 manifests；不能用当前规格替换历史配方。

存储按 registry 中实际引用 blob 的压缩大小、跨 manifest 去重后计量，不能用
容器内 installed size 估算账单。`python3 scripts/build-inputs.py report` 输出当前
lock 的引用与去重大小；`--lock <路径>/lock.json` 可指定待审查候选。不自动删除 `inputs-*`、
`base-*`；所有仍保留的 release、支持分支及回退窗口引用都须纳入保护集合。
定期盘点只报告，不删除；实际费用按仓库账单、流量与保留代数计算。
当前报告只统计给定 lock 可达的 blob，不代表整个仓库历史总量。多代留存成本为
全部受保护 lock 的 blob digest 并集；相同基础层或完全相同的 APK 层只计一次。
每个角色的 APK 单独组成一层，避免索引证据变化重复保存 APK；任一 APK 内容变化
会产生该角色该架构的新 APK 层，不能假设 registry 会在层内部按包去重。
因此每次更新须比较新增 blob 字节数，再结合保留窗口和实际下载流量评估增量费用。
五角色完整采集包含十次在线安装、十次原生断网重放、十个拒绝边界，以及十个 carrier
各两次无缓存构建；五角色每周审计包含十次断网安装。两种流程各扫描十个依赖镜像，
最终产品 CI 的构建、扫描与运行验证费用另计。四角色历史 lock 继续只重放和扫描其四种事务。

Worker 的 v3 工具链只嵌入共享 CGO 与 Worker runtime 的两架构内容摘要。
Core runtime、supercronic、ClamAV builder、存储位置、抓取时间和原始索引审计证据不进入该投影；
同一 APK 内容重新归档不应仅因位置变化重签 Worker。输入或生产二进制变化后，
仍须重新生成最终闭包并按[工具链身份合同](../spec/domains/backup-processing-export.md#工具链身份与构建输入)
提供新的签名制品。闭包是在安装完成后生成，不能代替原始 APK 与基础镜像留存。

该保证限定为保存过的 APK 事务和基础镜像可重新取得与安装，不承诺所有历史 tag
都可重建，也不宣称 npm、Go modules、supercronic 源码获取和最终产品已全流程离线。
没有采用归档 lock 的旧源码仍须保留原发布说明中的不可重建警告。

### 已合入的包版本修复

Core 的 curl 锁定从已不可安装的 `8.22.0-r0` 更新为 Alpine 3.23 的
`8.23.0-r0`，其包依赖要求 libcurl 同版本升级；保留 Nginx 基础镜像 digest。
同时显式锁定 `brotli-libs=1.2.1-r0` 修复 CVE-2026-111497：基础镜像中的
`1.2.0-r0` 仍满足 libcurl 的 SONAME 依赖，单独更新 curl 不会保证该库升级。
这是 Core 专属运行依赖更新，不改变 Worker inventory；须验证 Core readiness
和 Worker 组合启动，并按 CHANGELOG 的重建、替换及回退边界交付。

共享运行时加密库的补丁须同步 Core/Worker Dockerfile、生产工具链 inventory 和对应安装合同检查；指纹由 inventory 派生，不手工伪造摘要。按新源码重新生成两架构运行时闭包及证明，不能沿用旧包版本的已签名运行包。跨架构查询软件源时使用基础镜像内该架构的可信 Alpine 密钥，不能关闭签名验证，也不能以滞后的网页列表替代实际已验证索引。

共享 CGO 构建包同样属于工具链身份：Core/Worker 的 `musl-dev=1.2.6-r3`
替代已不可安装的 `1.2.6-r2` 时，须同步生产 inventory 并重新生成闭包及签名制品；
不能因为包仅在 builder 中安装就复用旧指纹。保留基础镜像 digest 和其他锁定，
并在实际运行镜像执行 CGO 二进制与 Core/Worker smoke，包安装成功不能替代 libc
兼容性验证。这不等于升级运行镜像的 libc，也不自动构成安全漏洞修复声明。

保留完整 Compose smoke、Worker 对应检查和漏洞扫描，不能用单一架构成功替代另一个架构。维护性依赖更新也应按发布手册检查合并后自动化，不手动提升版本或重发镜像。

### Worker Python 传递依赖安全更新

Worker 显式锁定 `python3=3.12.16-r0`，替换受 CVE-2026-115557 影响的
`3.12.15-r0`。按原生双架构采集流程重新生成完整输入事务；分别核对 `pyc`、
`python3`、`python3-pyc`、`python3-pycache-pyc0` 的已验签 APK 与安装清单，
并通过输入镜像及最终 Worker 镜像扫描，不能仅凭一个 root 的版本证明全部子包修复。
输入规格、Worker Dockerfile 与生产 inventory 的显式 pin 保持一致；新 lock、
八份 manifest 和 Worker 投影须来自同一成功采集 run，并验证其 source SHA 与 attestation。
重新解析引起的其他传递包变化也须纳入审查，不能手工拼接旧、新 manifest。

Worker 输入内容变化后，Core 与启用的 Worker 均须同源重建，并更新双架构最终闭包、
签名 bundle 和 proof。CI 临时密钥签出的 fixture 只用于验收验证路径，不可当作生产运行包；
实际切换仍须使用授权的签名与信任材料，先排空旧 Worker 在途处理，回退时恢复整套匹配制品。
本补丁不新增配置或数据库迁移，回退旧 Python 仍会恢复该漏洞风险。

### Alpine 构建与运行输入 musl、OpenSSH、zlib 安全更新

针对 Trivy 扫描识别的 Alpine 基础镜像与运行依赖漏洞（`musl`／`musl-utils` CVE-2026-107891、`openssh-client-default`／`openssh-client-common`／`openssh-keygen` CVE-2026-119709、`zlib` CVE-2026-22184／CVE-2026-27171／CVE-2026-85091），在保持四类基础镜像固定 digest 不变的前提下，将受影响的基础镜像预装包提升为显式 root pin 并通过原生双架构采集更新构建输入锁：Alpine 3.24 构建阶段（`cgo-builder`、`supercronic-builder`）显式锁定 `musl=1.2.6-r3`、`musl-utils=1.2.6-r3`、`zlib=1.4-r0`；Alpine 3.23 运行阶段（`core-runtime`、`worker-runtime`）显式锁定 `musl=1.2.5-r24`、`musl-utils=1.2.5-r24`、`zlib=1.4-r0`，Core 显式更新 `openssh-client-default=10.2_p1-r1` 与软件源已移除旧版本的 `tzdata=2026f-r0`，Worker 显式更新软件源已移除旧版本的 `font-noto=2026.11.01-r0`（同步 `fonts` 组件 revision 为 `noto-2026.11.01+noto-cjk-20220127`）。生产工具链 inventory 按 `Runtime` 角色区分 `cgo-builder`（Alpine 3.24）与 `worker-runtime`（Alpine 3.23）中的同名显式包（`musl`、`musl-utils`、`zlib`），拒绝同一角色内的重复声明。更新推进了 Worker 工具链与 pipeline 指纹，须验证 candidate lock 的 workflow provenance attestation，排空旧在途处理后同源重建 Core／Worker 并重新生成双架构最终闭包、签名 bundle 与 proof；无新增配置或数据库迁移，回退旧镜像及配套制品会恢复上述已知漏洞风险。

### Core Rsync 安全更新与 Worker 传递输入同步

Core `rsync` 显式 root 从 `3.5.0-r0` 更新为 Alpine 3.23 的 `3.5.2-r1`，修复 Trivy 报告的 `CVE-2026-119741`；扫描修复门槛 `3.5.2-r0` 与当前两架构可采集的后续修订 `r1` 分别记录。采用同一成功原生采集 run 的 lock、八份 manifest 与 Worker 投影，并核对 exact source SHA／指定 workflow 的 provenance，不手填 digest。

该次全事务重新解析使 Worker 两架构的传递 `glib` 从 `2.86.3-r0` 更新为 `2.86.5-r0`，其他包、基础镜像、安装器及可信密钥保持。显式 root 列表未变，glib 的完整 APK 字节和安装版本由生成的 `production_apk_inputs.json` 对应 manifest 身份覆盖；不为了复制传递版本而新增 root 或手工指纹。真实 Worker 输入变化会推进 toolchain／pipeline 指纹，须同源重建 Core／Worker、重新生成双架构最终闭包及签名配套制品，不能把 Core 起因概括成 Worker 不变。升级和回退边界见发布手册。

### Core 和 Worker 的 libxml2 安全更新

[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/46144546165) 在配方 `49525856a70c036a2f8f1adcff35c306d1873209` 上完成八个事务的签名验证、断网重放与安装后扫描。采用前验证 lock 的构建来源与该次工作流签名。Core 的显式根和 Worker 的传递项均安装 `libxml2=2.13.9-r2`，修复此前产品扫描阻断的 `2.13.9-r1`。两架构的基础镜像、安装器、可信密钥与安装前清单相同。

软件源已下架的精确版本锁一并更新，两种运行时的 `libcrypto3` 和 `libssl3` 升至 `3.5.9-r1`，Expat 升至 `2.11.0-r0`，Worker 的 Zstd 升至 `1.6.0-r1`。实际重采还更新了两个 builder 和 Worker 的传递 `zstd-libs`、supercronic-builder 的传递 Expat，以及 Worker 的 `gnutls`、`libffi` 和 `mbedtls`。完整清单和 Worker 投影来自同一签名候选，Worker 工具链与 pipeline 身份随之更新。最终产品的双架构构建、扫描、闭包及签名包验证仍由产品 CI 执行。

### Core 和 Worker 的 OpenSSL 安全更新

[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/46802835795) 在提交
`85de0c57a70341e956f462152fab61a47585e019` 上完成八个安装事务的签名验证、断网重放、扫描及锁签名。
两架构的两个构建阶段用 `libcrypto3` 与 `libssl3` `3.5.10-r0` 替换基础镜像提供的 `3.5.9-r0`。
Core 与 Worker 运行阶段将相同的两个库从 `3.5.9-r1` 升至 `3.5.10-r0`，修复
[CVE-2026-107494](https://security.alpinelinux.org/vuln/CVE-2026-107494) 与
[CVE-2026-124709](https://security.alpinelinux.org/vuln/CVE-2026-124709)。核对八份安装清单后确认，
版本变化仅涉及这两个库，基础镜像、安装器和可信密钥均相同。Core 和启用的 Worker 须同源重建，
配套更新各架构的最终闭包及授权签名制品。正式产品的镜像扫描和运行验证由产品 CI 执行。

### Core 和 Worker 的 BusyBox 安全更新

[原生双架构采集](https://github.com/xiangnan0811/xirang/actions/runs/47024669166/attempts/2) 在配方提交 `d7b6b594bc99906fcb7697cb343f51da7c65a067` 上完成签名验证、断网重放、扫描及锁签名。八份 APK 事务中，Alpine 3.23 的 Core 和 Worker 运行阶段由 `1.37.0-r30` 升至 `1.37.0-r31`，Alpine 3.24 的两个构建阶段由 `1.37.0-r31` 升至 `1.37.0-r32`。变更仅涉及 `busybox`、`busybox-binsh` 和 `ssl_client`，修复 [CVE-2026-140044](https://security.alpinelinux.org/vuln/CVE-2026-140044)。基础镜像、安装器与可信密钥保持一致。更新后的 Worker 投影与签名 lock 来源相同，最终镜像扫描和运行检查由产品 CI 执行。
