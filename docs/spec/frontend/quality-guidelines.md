# 前端质量与回归

控制台优先保证正确状态、可访问操作和可重复工作流。通用组件、状态与 API 规则分别归[组件](component-guidelines.md)、[状态管理](state-management.md)、[类型边界](type-safety.md)；不要在本篇复制业务状态机。

## 质量门禁与测试范围

完整前端门禁是 `npm run check`（依赖补丁完整性、中英文 key 对齐、typecheck、lint、带覆盖率的测试、三时区回归、build），执行位置和交付流程见[贡献指南](../../../CONTRIBUTING.md)。行为变更在合并前通过完整门禁，跨模块类型或时间夹具变更也适用。依赖 audit、Node 版本、lockfile 结构比较与 jsdom 选择器兼容性见[仓库自动化](../../maintainers/automation.md)。

- 页面测试就近放置；API mapper、工具函数和 Hook 测试放在对应模块旁；UI 原语可使用 `components/ui/__tests__/`。
- 按变化的行为更新测试，包含加载、成功、空、失败以及用户可见的过期/刷新状态。
- 可访问性敏感界面验证角色、标签、禁用状态、对话框、键盘和空/错误变体。新顶层页面或复杂对话框添加 `*.a11y.test.tsx`，使用[共用 axe 方式](a11y-guidelines.md#工具与回归)。
- 现有 axe smoke 必须通过，lint 不得出现 `jsx-a11y` error。当前债务 warn 的准确范围见[可访问性](a11y-guidelines.md#工具与回归)，不得据此豁免新增障碍。
- 桌面和移动布局都保持可用。禁止负值或按视口缩放的文字技巧造成控制文字溢出；布局/格式化复用共用状态、日期、图表及主题工具。
- API/领域变更同步后端合同、前端领域类型与对应回归。备份专用回归见[领域入口](../domains/README.md)。

浏览器测试的 `Storage`、`localStorage` 和 `sessionStorage` 必须来自同一个
jsdom 实例，并在 MSW、i18n 等读取存储的模块初始化之前安装。Node 自带的 Web Storage
不能混入浏览器测试，也不使用普通对象兜底替换原型语义。调整测试环境后，须在 CI
使用的 Node 版本及触发问题的本地 Node 版本验证存储与受影响的 Hook 回归。

## 独立 Mock 浏览器走查

常规 `npm run e2e` 不收集 `e2e/walkthrough/`。完整走查在 `web/` 执行
`npm run walkthrough`，使用独立 Chromium 配置、关闭演示模式，并独占启动
`127.0.0.1:4177` 的 Vite；端口被占用时失败，不复用来源不明的服务。

- 声明矩阵为 32 个路由目标 × 中英双语 × 三个视口 × 明暗主题（384），
  加上 48 个弹窗、30 个边缘状态和 2 个登录错误场景，共 464 个独立场景。
  每个场景独立执行，重试单独计数，不能增加覆盖率或掩盖首次失败。同一场景
  必须保持同一 test ID，retry 从 0 连续编号；改变 worker 不能规避重复尝试校验。
- 基线使用 reduced motion；初始化脚本只写入存储，不假定根 DOM 已存在。
  导航后等待目标页签、关键数据或明确的空/错误状态、主题、字体及有限过渡稳定。
  异步就绪检查必须等待谓词的实际结果；刷新后代计算样式后再判断过渡是否结束，
  避免继承文字颜色尚未更新时采集。产品动效验收仍需另行检查 normal motion。
- Mock 按 HTTP method 与 pathname 匹配；未声明 API、未预期的网络或运行时错误、
  axe 违规及文档级横向溢出均使场景失败。预期 HTTP 错误只适用于声明的请求。
  错误场景须点击重试并观察正常数据恢复；弹窗须验证 Escape 关闭和焦点返回。
- 每次运行独占创建 `.tmp/agent/walkthrough-<UUID>/`，根目录保存 manifest，
  `output/` 保存按 test/retry 隔离的证据与 Playwright 附件。入口打印本次路径；
  可用 `--output .tmp/agent/<新目录>` 指定目录，不覆盖已有运行；解析符号链接后的
  父目录与输出目录也必须留在该 scratch 根目录内，不能写入源码目录。
- manifest 记录 run ID、HEAD、候选文件内容与锁文件 SHA-256、实际浏览器版本、
  场景矩阵及起止时间。候选按工作区内容计算，已跟踪但在工作区删除的文件不再计入；
  删除或恢复文件必须改变候选指纹，悬空或越界 symlink 仍拒绝。运行前后候选或 HEAD 改变时标记 `invalidCandidate` 并失败。

在仓库根目录显式汇编本次运行：

```sh
node web/scripts/compile-walkthrough-evidence.mjs --run .tmp/agent/walkthrough-<UUID>
```

汇编仅读取指定目录，核对候选身份及全部声明场景，单独报告尝试、重试、失败、
axe 规则/节点出现次数与样本保留限制。场景记录齐全不等于审计已完成：未执行的
axe 或溢出测量保存为 `null`，单独统计可用与缺失测量，不能当作零违规；
通过的尝试必须具有两项测量，失败尝试中已完成的部分测量仍保留。
缺失、未知、重复、重试断档或失败证据不能通过；
重跑必须使用新目录，不混入其他运行或历史快照。单文件参数仍仅用于重算显式
选择的历史快照，缺失维度保持未知。Mock 走查证明界面在这些数据与环境下的行为，
不证明真实后端、完整业务生命周期或全面 WCAG 合规。

DockerVolumesPanel 与 TaskRunHistory 的额外状态通过独立
`playwright.surface-states.config.ts` 显式选择，不混入或减少上述464个场景。
经 Nodes 文件浏览与 Tasks 历史真实入口覆盖中英、明暗、桌面/移动，保留 loading、完整空、
partial+warning、错误重试、长文本、真实分页、键盘/Escape/焦点及身份变化的迟到响应证据。
transport abort 与应用 stale guard 分开记录；受控 HTTP 场景不替代 backend→严格 SSH→
真实 Docker CLI→独占 daemon 的成功/empty 验收。viewer 无 UI 入口不意味着 API 必然拒绝。

walkthrough 同候选原生 list 与安全实际事件一并保存，执行失败也汇编并收集现有证据。
axe 与 computed contrast 的完整测量要求见[可访问性](a11y-guidelines.md#颜色与真实布局)，
历史缺测保持 unknown。已退役的 snapshot 组件、wrapper 及其专属文案不为覆盖率复活；
历史与资产入口回归覆盖当前真实页面，服务端 410 和 live restore 门控由实际路由回归保护。

## 语言资源

用户可见文案使用现有 i18n。显式切换语言只能走 `setLanguage()`，启动等待 `i18nReady`，详见[可访问性语言规则](a11y-guidelines.md#语言与语义)。

在 `web/` 执行 `npm run check:i18n` 可单独检查 `zh.ts` 与 `en.ts` 的叶子 key 集合；
完整前端门禁也会在依赖补丁检查之后、typecheck 之前运行它。嵌套的非空对象按点号路径
递归，数组和 `null` 等视为叶子，空对象没有叶子。单侧缺失时报告缺失语言及排序后的完整
路径并以非零状态退出；语言文件缺失、读取、语法或求值错误也以非零状态退出。
该检查只比较双语 key 是否存在，不校验翻译值、两边同时缺失的 key、代码引用、动态 key、
复数或间接引用，也不检测未使用的 key。

`i18n/index.ts` 在首次渲染前加载检测语言，另一语言按需懒加载；不要从启动模块静态导入 `i18n/locales/*`，也不要把演示数据或只在管理界面使用的 API 重新塞入启动 bundle。

配置导入的预览与实际结果校验器位于独立响应模块，请求成功后才按需加载；
维护页可直接引用其错误类型，启动可达的 API client 不得静态导入该模块。
加载或校验失败沿用预览不可用／实际结果未知的处理，不自动重放导入请求。

SSH 密钥轮换的请求、响应解码与错误类型位于 `lib/api/ssh-key-rotation-api.ts`，
只由懒加载的轮换向导及其子组件引用；`ssh-keys-api.ts` 与其他启动可达模块不得运行时导入或再导出它
（如确需其类型只能用 `import type`）。该模块仅以 `import type` 依赖 `ssh-keys-api.ts`。

只由懒加载页面使用的 API（备份资产/恢复点/仓库/保留、操作审计、凭据审计、SLO、批量命令、配置导入导出、告警静默）不得出现在入口静态导入图中。
`lib/api/client.ts` 的 `apiClient` 为它们提供按需 `import()` 的代理方法：经 `apiClient` 首次调用时加载对应模块并缓存
工厂加载结果；若懒加载页面或其子模块已静态引用该模块（例如 SLO 页面引用 `parseSLOTags`），模块随页面 chunk 加载，
代理只复用已加载模块。模块加载失败时该次调用以拒绝结束，由页面现有请求错误处理呈现；同一页面生命周期内
后续经 `apiClient` 的调用复用该失败结果，刷新页面后重新加载。首次调用要等待 chunk，可能成为该模块首次调用的写操作
须把调用方生命周期传入代理：配置导入导出传入随卸载或身份变化中止的 `signal`，批量命令创建与告警静默创建传入
`isCurrent`，API 模块在加载后、发出请求前立即复核，失效时以 `AbortError` 拒绝且不发请求。
系统设置（`settings-api.ts`）与告警升级策略（`escalation.ts`）不并入 `apiClient`：只由懒加载路由的页面与子组件
（系统设置页、升级策略页及其编辑器、策略编辑对话框、告警详情升级时间线、SLO 面板）静态导入工厂，并在模块顶层
各自调用 `createSettingsApi()` / `createEscalationApi()`，模块随所属懒加载 chunk 加载；启动可达模块不得运行时导入
这两个模块（如确需其类型只能用 `import type`）。测试需替换其请求时 mock 对应工厂模块，而非 `apiClient`。
自动化规则页直接使用 `createAutomationRulesApi()`，不并入 `apiClient`。启动可达代码需要的 API（节点、任务、策略、
告警、集成、SSH 密钥、认证/TOTP、凭据授权等）保持静态组合；新增页面专用 API 不得静态并入启动 bundle。

生产入口和登录页的静态依赖及预加载资源不得包含 Recharts。概览和备份概览按需加载图表，与入口共用 React 和 React DOM。调整分块时检查生产构建的静态导入图、循环依赖、体积警告和冷缓存网络请求，验证两个概览的图表和提示框。

日志终端专用样式随日志路由加载，保留 `utilities` 层和全局主题变量。直接打开日志页与站内导航进入时，均须检查内嵌和全屏视图的明暗主题、空状态和日志行。

Tailwind 扫描源只由 `index.css` 声明：`@source "."`、`@source "../index.html"` 与 `@source not "./**/*.test.{ts,tsx}"`。
`tailwind.config.ts` 不设 `content`（旧版 glob 会重新加入测试文件）；只在测试中出现的类名不会生成样式，生产用到的类必须出现在非测试源码中。

生产 Service Worker 仅读取及写入具有 JavaScript 内容类型的脚本缓存响应。缺失脚本恢复后，重新加载页面会重新请求此前收到 HTML 的资产。

## 时间稳定夹具

`npm run check` 在完整覆盖率测试后自动执行 `npm run check:timezones`。UTC、Asia/Singapore、
America/New_York 各启一个独立进程验证静默窗口，纽约另验证夏令时切换和时间范围。
每组都须实际执行并通过，缺项、跳过或仅有其他时区的通过记录均不满足门禁。

涉及 `expiresAt`、TTL、lease、setup token、preflight 或 grant 的测试，必须以测试时钟派生时间或冻结时钟。有效夹具的余量要明显长于测试耗时；过期夹具使用同一时钟之前的时间。仅作展示、无有效期判断的固定历史日期可以保留。

```ts
const futureExpiry = () => new Date(Date.now() + 60 * 60 * 1000).toISOString();
const pastExpiry = () => new Date(Date.now() - 60 * 1000).toISOString();
```

不要用某个日历日期永久代表“未来”。若假时钟影响 `userEvent`，优先使用相对实时时间，或配置其推进时钟方法并在测试后恢复。回归断言有效状态动作先变为可用再点击；过期状态动作仍禁用且没有 API 写入。改动后运行相关测试及完整门禁。

## 演示模式

`VITE_ENABLE_DEMO_MODE=true` 才开启无令牌的前端演示路径。有认证用户仍使用真实 API 路径；默认无令牌访问 `/app/*` 必须返回登录页。

- 演示分支通过 `loadMocks() = import("@/data/mock")` 懒加载数据。无令牌读写使用本地 mock 或安全空状态，不调用写 API、不连接真实服务器、不使用真实 SSH key 或备份存储。
- 登录页、应用外壳和演示入口明确说明仅使用模拟数据，未连接真实基础设施。文档不得宣称未经当前证据支持的托管演示基础设施、遥测采集、生产成熟度或用户规模。
- 模拟故事至少含成功路径及可解释的失败路径；涉及的备份可信度、恢复演练、Doctor、健康时间线和任务/日志都提供相应证据与下一步。
- 演示节点详情按节点编号复用本地记录、任务和告警，摘要与明细来自同一批数据。首次加载结束前不报告节点不存在或任务为空。演示告警中心只读展示模拟告警，明确说明不投递、不统计投递结果，不进入真实处置流程。
- 路由测试覆盖默认拒绝及显式开关放行；登录/外壳测试验证模拟标识与进入演示不提交登录凭据；Hook/页面测试覆盖成功和失败故事。
- 演示代码或说明变更同时通过文档新鲜度、前端门禁和 diff 检查。环境变量说明见[环境变量](../../env-vars.md)。

返回[前端入口](README.md)。
