# 监控与告警

本文档说明 Xirang 的按需节点连接测试、备份快照异常、告警投递和应用 Prometheus 指标。服务器持续资源监控交由专用监控系统。

## 节点连接与业务状态

节点状态、延迟和最近连接时间仅表示最近一次手动 SSH 测试，不代表实时在线情况。测试不执行磁盘查询；迁移预检与 Doctor 在操作时读取容量，不将容量持久化为节点指标。

节点详情的标题和「属性」标签使用同一份按 ID 加载的节点资料。只要当前账号可读取该节点，归档后仍可查看其属性。节点列表和卡片按渲染时的时间显示到期标记，到达或超过到期时刻时显示「已到期」。

「最近备份优先」按备份实际发生的时刻排序。夏令时回拨时，本地时间显示相同的两次备份仍按先后排序，未备份节点排在已有备份的节点之后。长标签在节点视图内换行，可查看完整内容。

节点详情的概览仅展示未解决告警与运行中任务两个业务计数，由 `GET /api/v1/nodes/:id/summary` 按节点读取权限返回。资源采样、历史指标、磁盘预测及旧 metrics/status/metric-series/disk-forecast 接口已移除。

基础 `GET /api/v1/overview` 现在只返回当前身份可见的启用非模板策略数 `activePolicies`（`enabled=true AND is_template=false`）；不在该响应中嵌入节点资源、健康事件、最近任务或任务流量。节点两个业务计数由独立的 `GET /api/v1/nodes/:id/summary` 返回；`/overview/backup-health`、`/overview/backup-confidence` 和 `/overview/storage-usage` 仍是独立的备份接口。前端概览页（`/app/overview`）聚合备份保护态势、默认近 24 小时的流量与活动趋势及最近同步任务，并在有健康事件或加载异常时提供告警中心入口。任务页已移除历史统计面板；历史成功率、采样吞吐量和运行时长仍可通过[历史任务统计 API](../spec/domains/task-execution-recovery.md#历史任务统计)查询。

## 任务日志与历史统计

节点系统日志采集、节点日志配置、节点日志查询和告警关联已退役；Xirang 不再通过 SSH 周期读取 journal 或文件日志。日志页面现仅提供任务及 TaskRun 执行日志；`GET /api/v1/tasks/:id/logs`、`GET /api/v1/task-runs/:id/logs` 和 `/api/v1/ws/logs` 实时任务日志 WebSocket 继续保留，并使用 `tasks:read` 授权。安全审计日志仍由独立审计链保留。

历史成功率、采样吞吐量和运行时长分位的接口、窗口和授权口径见[任务执行与恢复合同的历史任务统计](../spec/domains/task-execution-recovery.md#历史任务统计)。

## 告警与通知

Xirang 支持以下通知渠道：

- Email
- Webhook
- Slack
- Telegram
- 飞书
- 钉钉
- 企业微信

告警能力包括：

- 告警确认与解决。
- 告警去重窗口。
- 投递状态追踪。
- 失败投递重试和批量重试。
- 静默规则。

首次外发前会持久化通道投递意图；进程重启后继续未完成投递，而不是只看到告警已存在就停止。静默、分组、阈值抑制、升级接管和无通道结果有明确持久状态，不会因重放误发。升级前没有投递决定的历史告警不会被批量补发。

界面区分等待发送、发送中、重试中、发送成功、发送失败和未知状态；等待或未知不是已发送。自动与手动重试共享同一投递认领边界。外部渠道收到消息后、数据库回执提交前若进程退出，仍可能重复投递。

飞书、钉钉、企业微信的发送成功要求渠道业务成功码，HTTP 200 本身不足以确认；空、畸形、缺少确认字段或超限响应不能成为 sent。通用 webhook 保留 HTTP 2xx 成功语义。已识别的永久配置拒绝终止自动重试，暂时失败按退避策略重试；错误中不保存响应原文或 webhook 令牌。

无法确定身份的历史通知保持未知，不会盲目删除或自动重发。冷却从可证明的发送成功时间开始计算，未知历史时间不会回填为升级时间。投递、升级、分组、重试和兼容的完整约束见[告警与健康合同](../spec/domains/alerting-health.md)。

职责收敛迁移只封存退役监控/日志来源的历史告警投递：告警行、升级和已发送事实保留，未发送记录以 `unknown`/`feature_retired` 围栏终止自动和手动 claim；`XR-NODE-EXPIRY-*` 到期告警不在退役集合。精确代码集合与状态转换见[告警与健康合同](../spec/domains/alerting-health.md#退役来源告警封存与投递围栏)。

### 从通知进入配置并返回

管理员可从通知列表顶部进入“通知渠道”“静音规则”或“升级策略”；从具体告警的
投递面板进入时，设置页会显示“来自告警 #ID”，并提供“返回原告警”。列表入口则
显示“来自通知列表”并提供“返回通知列表”。三个配置 tab 之间切换会保留有效来源。

1. 在设置页打开编辑器，按需保存或取消。保存后仍停留设置页；取消不保存草稿，也
   不自动离开。完成后请手动使用返回入口。
2. 返回原告警始终读取同一个经安全校验的 ID，不改跳其他告警；即使它已解决、
   不在当前分页或普通筛选结果中，也会持续显示。原告警不存在或已删除、当前无权
   查看以及暂时读取失败会分别提示，可手动重试读取同一目标或返回通知列表。
   无效标识不读取告警，只提供返回列表；目标不会因失败而自动从地址中消失。
3. 来源只在当前文档及当前身份内有效。同一会话可前进/后退；刷新或新标签页会丢弃
   来源，仍可直接访问配置 tab，但不再显示返回入口。直接打开设置或非法来源同样
   不会生成返回入口。告警 ID 支持普通十进制或既有 `alert-` 前缀，返回地址使用
   规范的正安全整数；不要使用重复、带空白、前导零或超界的标识。

登出、切换身份、重新登录或权限变化会撤销旧来源和未完成界面的回调，旧请求的迟到
结果不会恢复返回入口或写入新身份界面；已提交的服务端配置不会被撤销或自动重发。
进入配置和人工返回均不发送通知、不重试投递、不重放告警，也不自动执行只读预演；
若需这些操作，仍须在相应入口明确发起。配置管理仍仅管理员可用，后端权限与 API
不因返回入口而改变。

### 只读预演升级策略

管理员在升级策略编辑器中展开“预演（不保存）”，选择场景节点（0 为平台）、
填写错误码、严重度、标签和两个明确标注 UTC 的时间，再点击预演。使用的是当前
未保存草稿，同名策略也能试算；修改草稿后旧结果立即消失，取消编辑不会保存策略。

已有告警可在卡片或列表的“投递记录”面板显式点击“诊断升级（只读）”，查看当前
策略绑定来源、下一级到期条件、假设推进路径及已有投递状态计数。已确认或解决的
告警不产生未来等级；已有投递意图不会因此被撤销。

每级“到期时间”是触发时间加配置延迟，“假设推进时间”按每 30 秒扫描且每次成功
提交一级计算，不能当作发送或送达承诺。静默、禁用渠道、缺失渠道和无启用渠道分别
解释；预演不发消息、不修改配置或告警、不增加审计或投递记录。未进入升级不表示
不会有直接通知。

结果只反映生成时的当前配置，不是历史重放。60 秒后需手动重新预演；配置、规则、
告警状态或节点标签改变后也应重新计算。渠道 enabled 不证明网络可达，真实执行仍
可能受事务、解密、重启和网络重试影响。权限、时间和快照边界详见
[升级预演合同](../spec/domains/alerting-health.md#升级策略只读预演)。

### 从告警创建静音规则

管理员可在通知页直接进入“通知渠道”“静音规则”和“升级策略”设置。在告警卡片或
列表的更多操作中选择“静音此类告警”，核对节点、类别和实际时间窗口，填写名称后
创建。默认窗口为一小时，也可选择 4/24 小时或编辑本地时间。

快捷范围是**这一节点的这一类告警**，不是仅当前这一条；范围不可改成所有节点，
也不能附加标签。系统会重新核对节点，失败时需重试核对，不会退化成全局静音。
平台、未知和退役来源只显示限制说明及规则入口，不会自动创建规则；尤其不能承诺
手动通配规则可以精确限定平台 cron 来源。支持类别与匹配边界见
[快捷静音合同](../spec/domains/alerting-health.md#通知页快捷静音)。

静音只影响匹配通知，不解决已有告警，也不撤回已发送消息。创建失败保留草稿，可
手动重试；已发送请求后关闭弹窗或切换账户不表示服务器回滚。成功后可通过
“查看静音规则”检查或结束规则。设置页原有创建入口仍支持显式选择节点、类别和标签，
选择通配范围前请核对其影响。

常用环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ALERT_DEDUP_WINDOW` | `10m` | 同节点/任务/错误码的告警去重窗口，`0` 关闭。 |
| `INTEGRATION_BLOCK_PRIVATE_ENDPOINTS` | `true` | 阻断 webhook/slack/telegram 指向私网或回环地址。 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USER` / `SMTP_PASS` | 见配置 | Email 通道配置。 |

## 异常事件

备份快照异常默认只写入 `anomaly_events`，不升级为告警和外部通知。周期资源异常检测已退役。

相关设置：

| 设置/环境变量 | 默认值 | 说明 |
|---|---|---|
| `anomaly.alerts_enabled` / `ANOMALY_ALERTS_ENABLED` | `false` | 是否将异常事件升级为告警通知。 |
| `anomaly.events_retention_days` / `ANOMALY_EVENTS_RETENTION_DAYS` | `30` | 异常事件保留天数。 |

检测器包括：

- Restic 快照异常：检测快照变更量异常和勒索后缀，详见 [备份、恢复与快照](backup-recovery.md)。

查看入口：

- 节点详情页的“异常事件”标签。
- 告警详情中的异常上下文。

API：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/anomaly-events` | 查询异常事件 |
| GET | `/api/v1/nodes/:id/anomaly-events` | 查询指定节点异常事件 |

## Prometheus 指标

`/metrics` 是后端进程提供的 Prometheus 标准指标端点。**生产环境必须配置强 `METRICS_TOKEN`**（非空、≥16 字符、非文档占位符），否则进程拒绝启动。

All-in-One 镜像内置 Nginx 默认只代理 `/api/v1/*`、`/healthz`（进程存活）和 `/readyz`（数据库就绪）以及前端静态资源，不会通过容器入口 `10761` 暴露 `/metrics`。如需抓取指标，请在可信网络中抓取可直达的后端地址，或自行在外层反向代理中将 `/metrics` 转发到后端，并使用 Bearer token。

```bash
# 后端直连部署（例如源码运行 SERVER_ADDR=127.0.0.1:8080）
curl -fsS -H "Authorization: Bearer ${METRICS_TOKEN}" http://127.0.0.1:8080/metrics | head
```

Prometheus scrape 配置示例：

```yaml
scrape_configs:
  - job_name: xirang
    metrics_path: /metrics
    bearer_token_file: /etc/prometheus/secrets/xirang-metrics-token
    static_configs:
      - targets: ['backend-host:8080']  # 替换为 Prometheus 可访问的后端地址
```

`xirang_backup_asset_processing_jobs_total` 和 `xirang_backup_asset_processing_job_duration_seconds` 已定义并注册，但当前生产路径没有记录任务结果和耗时，不能据此统计任务终态。`xirang_backup_asset_processing_lease_loss_total` 统计租约或绝对期限过期的 attempt，而非 job。

Export collector 尚未接入生产指标。一个 job 的重试可产生多个 attempt，幂等重放可返回同一 job，且 `ready` 后仍可能取消或过期，因此不能从 attempt 数或 `ready` 数推算精确终态 job 总数。详见[处理与导出合同](../spec/domains/backup-processing-export.md)。

节点资源采集、聚合与 remote-write 已退役，旧 `METRICS_REMOTE_*` 配置不再生效。
应用 `/metrics` 仅保留进程和业务可观测性，不替代服务器资源监控。
节点手动测试仅验证 SSH；迁移预检与 Doctor 仍按需检查容量，不周期访问节点。
详细变量见 [环境变量参考](../env-vars.md)。

## 备份资产监控

备份资产默认请求开启，实际运行需通过[安全检查](../spec/domains/backup-enablement.md)。核心服务健康时，个别任务仍可能受限。请在备份概览核对具体原因。清理暂停期间请留意存储余量。

同一任务的保留告警分别说明清理在哪一步受阻。

- `XR-RETN-ADMISSION-<任务 ID>` 表示暂时无法确认允许执行的清理范围。后续准入成功时解除，不能据此推断历史快照的归属。

- `XR-RETN-LEGACY-<任务 ID>` 表示旧历史缺少可靠的归属或策略证据。即使新恢复点已按策略清理，旧历史仍可能占用空间。确认告警不会授权删除旧快照。
- `XR-RETN-MANAGED-<任务 ID>` 表示受管保留请求失败。后续有精确恢复点的请求通过策略评估时可以解除这条告警。实际清理结果仍需查看[受管保留记录](backup-recovery.md#受管保留冻结与仓库清除)。

| 信号 | 指标或日志 | 运维解释 |
|---|---|---|
| 搜索 5xx 比例 | `http_requests_total{method="POST",path="/api/v1/asset-search"}` | 10 分钟窗口内 5xx 占比超过 1%，持续 10 分钟触发建议告警 |
| 搜索 503 | 同一序列的 `status="503"` | 15 分钟内出现即排查；503 也可由就绪等原因产生，须结合 `备份资产搜索审计写入失败` 日志判断审计故障 |
| 请求与有效状态偏差 | `xirang_backup_asset_feature_requested`、`xirang_backup_asset_feature_live` | 差异持续 5 分钟时检查启用条件 |
| 搜索构建失败 | `xirang_backup_asset_search_builds_total{outcome="error"}` | 观察增长并排查构建错误 |
| 遗弃搜索调和 | `xirang_backup_asset_search_reconciled_abandoned_total` | 结合实际遗弃任务判断调和是否推进，不能只凭零增量断言故障 |

后端提供三条 PromQL 建议表达式，启动时只记录规则数量，不会自动向 Prometheus 或 Grafana 安装告警。运维人员须在自己的告警系统中配置表达式、持续时间和接收渠道：

```promql
# backup_asset_search_5xx：持续 10 分钟，级别 page
sum(rate(http_requests_total{method="POST",path="/api/v1/asset-search",status=~"5.."}[10m]))
/
sum(rate(http_requests_total{method="POST",path="/api/v1/asset-search"}[10m]))
> 0.01

# backup_asset_search_audit_fail：立即，级别 page；需结合日志确认原因
increase(http_requests_total{method="POST",path="/api/v1/asset-search",status="503"}[15m]) > 0

# backup_asset_feature_live_jitter：持续 5 分钟，级别 warn
xirang_backup_asset_feature_requested - xirang_backup_asset_feature_live != 0
```

这些表达式不等于“15 分钟内搜索 2xx 达到 99%”的服务保证：第一条只计算 5xx 比例，没有排除 4xx，也没有单独筛选 FeatureLive 请求。关闭 `backup_assets.enabled` 可停止功能准入，但不会恢复已退役的 snapshot 读取 API；旧接口仍返回 410。
