# 状态管理

使用 React Context、组件状态、URL、浏览器存储及显式 API 包装。`web/package.json` 未引入 Redux、Zustand、React Query 或 SWR；新增状态库需要明确架构决策。

## 状态归属

| 状态 | 归属 |
|---|---|
| 认证会话 | auth Context，令牌保存于 `sessionStorage`，迁移并清除旧 `localStorage` 认证键 |
| 主题与偏好 | theme Context、`use-user-preferences.ts`、`use-persistent-state.ts` |
| 多页面共享领域集合 | nodes、tasks、policies、integrations 等 Context 及共享 console Provider |
| 筛选、分页、弹窗、草稿和视图模式 | 页面或 Hook 本地；适配时使用 `use-dialog-draft.ts` |
| 派生值 | 从唯一源状态计算，不重复存储 |
| 实时日志与终端流 | 专用 Hook、组件及 WebSocket 辅助 |

只有多路由/主要面板需要同一数据、跨页写操作需触发刷新，或认证、主题、命令面板等全局值，才提升到 Context。不要把每个筛选项和弹窗开关全局化，也不要在不同层重复共享搜索状态。

Context 按四文件拆分：`*-context.tsx` 入口重导出 Provider，`*-context-provider.tsx` 仅导出组件，`*-context.hooks.ts` 放消费 Hook，`*-context.shared.ts` 放 Context 对象与值类型。导出约束见[组件约定](component-guidelines.md#组件与导出边界)。

## 服务器与 URL 状态

- 服务器数据经过[API 映射](type-safety.md)再入状态树，不并存 raw DTO 与领域对象。
- Context 显式暴露刷新和写操作，不在展示组件内隐藏请求副作用。
- 分页使用 `unwrapPaginated` 暴露 `items`、`total`、`page`、`pageSize`。
- 备份、SSH、安全和告警操作采用保守更新与明确刷新，避免乐观显示尚未确认的成功。
- URL 页签、筛选或视图状态仅修改目标键，保留无关参数：

```ts
const next = new URLSearchParams(searchParams);
next.set("tab", tab);
setSearchParams(next, { replace: true });
```

领域禁止入 URL 的敏感查询、内容票据等不适用此模式；见[搜索](../domains/backup-search.md)与[内容交付](../domains/backup-content-delivery.md)。

实时日志客户端替换或断开连接时，先解除旧实例的所有权再关闭；只有当前实例的
open、message、close、error 与重试耗尽回调可以更新连接状态、日志和候选端点。
旧连接的迟到回调不得污染新连接，主动断开仍立即报告未连接。此约束不改变
共享 WebSocket 客户端既有重连、退避或心跳策略。

### 控制台读取与局部恢复

全局告警和概览摘要分别发布结果。失败时撤下对应旧值，显示受影响的数据和处理建议；
仅完整读取成功更新时间。局部重试只请求失败项，不推进跨页面刷新版本，不清空其他页面选区。
周期刷新不打断仍在进行的读取。身份、角色或认证代次变化时旧结果失效。

报告、自动化规则、两类审计和节点异常在当前读取成功后才显示空态。筛选、翻页、
目标或身份变化立即隐藏旧结果；迟到的响应不得发布数据、详情或下载。两类审计的相对时间范围
在查询、刷新或更换筛选时计算，翻页、重试和导出复用该次查询的起止时间。报告配置、历史与
自动化规则列表要求数组响应。SLO 列表、汇总和单项合规分别处理失败。
渠道和升级策略读取失败保留草稿，依赖恢复前禁止提交。保存回执不明时只能复查，
不能自动重放；复查命中同名记录不证明写入成功。草稿限当前身份和页面，不落盘。

## 浏览器存储与认证所有权

页面或认证顶层通过 `useAuth()` 取令牌，显式传给功能组件、Hook 与页面片段。功能模块不得自行读取 `xirang-auth-token`。auth Context 负责持久化、旧存储迁移、登出清理和存储不可用处理。

浏览器存储可能不可用，读写必须有空值检查与 `try/catch`，参考 `auth-context-provider.tsx` 的安全访问函数。禁止向 `localStorage` 写入敏感会话数据；允许的认证会话及按动作保存的 step-up 证明仍受[凭据与访问合同](../domains/credentials-access.md)限制，不构成任意业务数据落盘授权。

自动刷新偏好中的 `0` 表示关闭，响应式读取与设置回显须保留零值；存储值必须完全由十进制数字组成，且不超过浏览器定时器安全上限 2147483 秒。缺失、带小数/符号/后缀或超出上限的值使用默认 60 秒，不能将损坏的零前缀值误当关闭。关闭时共享 console 不安排周期刷新，切回可见标签页也不补拉；选择非零间隔后恢复轮询。页面首次加载与用户手动刷新不受此开关禁止，任务详情、告警等独立轮询不归此偏好控制。

功能测试显式传入 `token="test-token"` 或 `token={null}`。重复调用 API 的功能应添加源码边界回归，禁止生产文件直接读取认证存储。

终端临时授权的草稿、授权状态、step-up、WebSocket 拒绝和重试统一见[凭据与访问合同](../domains/credentials-access.md)。

返回[前端入口](README.md)。
