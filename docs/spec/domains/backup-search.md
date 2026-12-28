# 备份资产搜索与用户状态

本合同覆盖 `backupasset/search`、`backupasset/overlay`、Search worker、API mapper 与工作区搜索。上游真相见 [Catalog](backup-catalog.md)，秘密证明生命周期见[凭据与访问](credentials-access.md)，跨运行时配置见[启用条件](backup-enablement.md)。

## 持久化与搜索语义

- 配对 `000065_backup_asset_search` 保持 SQLite/PostgreSQL 表、FK、CHECK、unique、index、model 与 UTC 等价。有 durable Search/publication 事实后 used-down 原子拒绝，不能丢掉历史或 Provider 事实。
- 搜索语义在 Go 计算：Unicode NFKC、完整 case fold、slash/path 分段、汉字 bigram、Latin token、extension/date token、整数 ranking、stable sort/group/cursor。数据库 FTS/collation 不是产品定义。
- SQL/posting 和 owner-tag 候选必须在私有 Catalog hydration 前有界。`TagResolver.CandidateRefs` 只收到已经授权选定的 point IDs。`any` 合并可用 positive 字段；无选择性的 negative branch 仅扫到 hard ceiling，超限返回 typed resource limit，不能截断后声称完整。
- Search Token HMAC 绑定 field/kind/normalizer/key version；使用独立 `search_token` 域，cursor 使用 Cursor Signing 域。密钥丢失/版本不符使投影 unavailable，不静默生成密钥或继续旧 postings；KEK rewrap 不改变 token。
- 最新授权点未索引时报告 building/failed/unavailable 的真实 coverage，不回退旧点。complete/partial、exact/lower-bound/unavailable total、authoritative empty 必须一致。
- `ContentIndexIngest.PublishContentProjection/RevokeContentProjection` 绑定 source、fence、classification CAS。classification 变化删除 content/OCR 两族 postings，同时推进两字段 classification revision，清 sibling excerpt ref，直至重新发布前 sibling 不可用。replace/revoke 失败整体回滚。
- 没有精确、未过期 `asset.secret_reveal` 时 secret/unknown content/OCR 采用三值逻辑，不泄露 hit/count/suggestion/snippet。HMAC posting 必须由 excerpt resolver 真实匹配确认后才成为内容命中；resolver 失败不能猜测。metadata suggestions 不推断内容。
- cursor 绑定 user/role/scope/query/key/point/generation/projection/classification/owner-tag revision/proof；payload 无 query/token/path/name/tag/label/snippet 明文。tag 定义/assignment 变化使 owner-tag digest 变，旧 cursor stale。

## 生产者与消费者语义

Catalog `security_state=sealed` 证明 locator 已认证加密，不是非秘密分类。Search 将精确大小写的 `sealed` 和 legacy 空字符串保守映射为 `unknown`；`non_secret|secret|unknown` 原样，其他非空（含大小写/空白变体）失败为 `search_invalid_security_state`。不 trim/fold/wildcard，不改 Catalog 持久值，不做 SQL 修复或 Provider 枚举。

候选本地 Build 失败保留 durable failed generation/metrics，但不使整个 startup 失败；必须 bounded join 全部工作。caller cancel、配置/密钥、abandoned reconciliation、overlay、candidate listing 等 pass 基础设施失败仍传播并保持 Search unready。旧失败代次不可重写，下一个 sequence 单调收敛并原子激活。回归必须消费真实 Catalog producer 输出，不能手写 `non_secret` 伪造通过。

## 归一化代次升级与恢复

- `NormalizerVersion` 是持久化 token 输出协议的一部分。任何规范化输出变化都必须推进该版本；旧代即使状态为 `complete` 也不得被当前 Search 消费。升级前的 durable postings 保留为历史事实，当前查询必须报告 `coverage=unavailable`、`total_relation=unavailable` 且 `authoritative_empty=false`，不能回退旧代继续命中。
- 旧代失效后只由既有 Search worker 使用 `Indexer.ListCandidates` 和 `Indexer.Build` 做有界异步重建；不增加平行调度器、启动时批量 `UPDATE` 或删除旧 postings。新代必须先完整写入，再原子切换为当前版本的 active/complete，旧代随后才可按既有生命周期规则清理。
- Core 与 Indexer 必须作为同一版本整体升级。metadata 重建只证明当前 Catalog 的 metadata postings；content/OCR 仍按各自 projection、pipeline 与 coverage 合同处理，不得把 metadata rebuild 宣称为内容或 OCR 已完成。
- 回退时旧版 Core/Indexer 不能复用新版 postings；必须恢复与旧版匹配的数据库/镜像并按旧协议重建，不能手工降写版本、删 postings 或绕过版本围栏。

## API、审计与 overlay

- 查询使用 `POST /api/v1/asset-search`，AST/scope/cursor 在 body；不放 GET URL。未知 schema/op/field、坏 exact scope、任一限额超限拒绝整个查询。
- `backup_assets.enabled` 默认请求启用。搜索请求使用 `FeatureLive`，关闭时在 Search key/projection/proof lookup、audit mutation 或 Provider access 前返回。metadata maintenance 的显式生命周期例外见各 owner 合同。
- ticket issue/search verify 的 `asset.secret_reveal` 只允许 Admin，Operator 有有效 proof 也拒绝。step-up 发行路由不是该角色边界的替代。
- 成功查询后的必要 Search audit 写失败必须使 HTTP 请求失败，不能返回 hits。503 也可由其他 unavailable 原因产生，不能仅凭状态码宣称审计故障。
- 收藏、批量收藏、标签 assignment、recent mutation 必须在同一事务中先 `AuthorizeAsset(ctx, tx, actor, ref)`，然后 idempotency replay/write；事务外授权不够。overlay 不创建 hold、不改 retention、不复制 source metadata、不写 Provider bytes。
- 所有 saved search/favorite/tag/recent 是 owner-scoped；quota race、幂等、tombstone/broken/recent cleanup 都保持用户隔离。原数据库丢失不能从 Provider 重建 overlay。
- Recent 只由同一 delivery grant 的首个持久成功 GET 尝试记录一次：响应为 200/206、当前表示完整传输、源关闭与 heartbeat 成功且内容账本 finalize 已提交。普通、有限及派生预览和资产下载适用；有限预览或 Range 完成不表示整文件下载完成，空文件成功 GET 也计入。HEAD、只发票、列表/元数据、拒绝、中断以及 RecoveryResult、archive/export 专属交付不计入；同 grant 并发 Range/重试不重复，新 grant（包括自动续票）是新的计入机会。
- Recent 是有界尽力的用户状态：配额、限流、授权变化、数据库故障或内容终态提交后的崩溃窗口允许漏记，不将合法内容交付改判失败，不后台补录，也不对同 grant 重试。既有事务内授权、owner 隔离、quota/rate、TTL 和成功审计保持；必要内容审计和预算终态不降级。
- 清空与正在完成的首次访问按 owner 事务提交顺序线性化，清空不取消在途内容访问。清空只删除 Recent，不删除内容请求账本；已记录旧 grant 的重读不复活条目，清空同 key 重放也不能删除随后新 grant 写入的条目。现有 opaque-ID 分页与 UI 保持。

## 前端闭合映射与隐私

部分覆盖和索引中不能解释为无匹配。复查沿用已提交的查询与范围，保留未提交的输入；后续页失败保留已展示的行并按原游标重试。按版本打开文件须取得该版本准确条目的父目录，迟到响应不能改变新选择。离线或索引期间保留原恢复点和定位信息，复查不自动切换到最新版本。

- Search response 作为完整产品原子校验：opaque 32-hex point/ID、64-hex entry、复合 AssetRef 一致、safe integer、UTC、schema/enums、hit field 不重复、generation/revision、coverage/total/authoritative-empty 耦合。坏字段不逐个默认修复，整投影 blocked。
- content/OCR hit、snippet、suggestion 必须 `capabilities.content=true`；`permissions.secret_reveal=false` 不否认服务端已授权的 non-secret 内容命中，浏览器不猜 classification。
- 出现 retained count 时必须整数 `>=1`，保留到 result-row 的 `retainedVersionCount`；0/负/小数/缺失成员阻整个响应。未知 overlay lifecycle/reason/version 同样 blocked。saved-search ID 不是 32-hex 则 request 前拒绝。
- 组件只收 camelCase，raw 类型私有；mutation 通过 central request 的 `idempotencyKey`/`stepUpProof` header，body 精确 snake_case。列表 key 为 `assetRefKey(ref)`。
- query/path/selection/results/AST 不进入 local/session storage、URL/history；以后可用 URL 仅不透明 saved-search ID。proof 由当前登录、action-keyed 中央存储拥有，Search mapper 自身不存储。每页（首/更多/saved reload）及精确 preview retry/renewal 转交相同有效 proof。
- 有效 secret-reveal proof 可跨 file/directory/version/set/node/search/retry/renewal 留存；仅 action+proof+固定 expiry 可在当前登录 sessionStorage。登录替换/退出、user/role/token-version/TOTP 变化、401、到期或 typed rejection 清除；相同 action 并发共享一个 pending dialog/result，late result 不跨 auth/selection owner。Operator 永不请求 Admin step-up。
- 禁止 proof/ticket 进入 localStorage、URL/history、analytics、console/log、raw error 或 ticket 产品。安全预览布局见[内容交付](backup-content-delivery.md)。

## 回归证据

双引擎真实 apply/pristine/used-down、FK/CHECK/index/UTC；normalization/property、HMAC 独立/丢失/rewrap、候选 hydration 前截断门禁、path proximity、stable ordering/grouping/拼页、coverage 与全部 cursor stale 绑定；三值逻辑、wrong-purpose/expired proof、resolver failure、metadata-only suggestion 与 query/log/audit/cursor 隐私扫描。

同时覆盖 ingest source/fence/classification CAS、sibling invalidation/rollback、无 plaintext/ciphertext ownership；owner/事务授权/quota race/幂等/tag revision/lifecycle cleanup 且不改 hold/retention/Provider。真实 Catalog→Search fixture 在 SQLite 与真实 PostgreSQL 上验证 sealed→unknown、坏变体拒绝、不改 prior active、候选失败隔离与所有基础设施失败、下一代收敛。

- 归一化代次升级必须固定历史协议版本（当前升级前代次为 `3`），证明旧代查询为 unavailable 且非 authoritative，候选包含精确 point/catalog pair；现有 Indexer 重建后只返回新代 EntryID，旧规范化字符不命中，content/OCR 不因 metadata rebuild 变为 complete。

前端测试 full/partial 产品、复合 ref、全部 contradiction、合法 non-secret content、retained count、overlay mutation 精确 header/body、Admin proof复用/拒绝/并发/owner；source guard 针对 API 层禁止 direct fetch、storage/router/URL、`any`/`unknown as T`，中央 proof store 的明确例外不能误报为 Search 持久化授权。
