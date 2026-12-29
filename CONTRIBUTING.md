# 贡献指南

欢迎通过 [Issues](https://github.com/xiangnan0811/xirang/issues) 或 Pull Request 参与。
请选择部署、备份恢复、SSH 诊断、功能建议或通用问题模板，提供脱敏后的版本、
复现步骤和相关日志；安全漏洞按 [安全政策](SECURITY.md) 私下报告。
社区交流遵循 [行为准则](CODE_OF_CONDUCT.md)。

开发合同从 [docs/spec](docs/spec/README.md) 按任务读取；代理加载范围见
[项目入口](AGENTS.md)。无需安装个人 harness、创建任务目录、规划审批或例行日志。

## 开发环境

后端使用 Go / Gin / GORM，前端使用 React / TypeScript / Vite / Tailwind CSS。
版本以 `backend/go.mod`、`web/package.json` 及锁文件为准。需要 Go 1.27.5
或兼容版本、SQLite 驱动所需 C 编译工具链（CGO），以及 Node.js
20.19+（20.x）、22.13+（22.x）或 24+ 和 npm。文档结构检查使用 Python 3.9+
（仅标准库）。升级工具链后也须确认 linter 兼容。

本地 Go 1.27 可直接运行 `make lint-backend` 或推送前门禁。两者通过
`scripts/lint-backend.sh` 使用当前 Go 工具链构建并运行与 CI 对齐的固定 linter，
不依赖 PATH 中旧版 `golangci-lint`，也不强制降级 Go。首次执行需要下载工具依赖，
后续复用 Go 缓存；版本化 `go run` 不修改项目 `go.mod` / `go.sum`。

两个终端均从仓库根目录开始：

```bash
# 终端 1：后端 (:8080)
ADMIN_INITIAL_PASSWORD='LocalDev#2026' APP_ENV=development make backend-run

# 终端 2：前端 (:5173)
cd web
npm ci
npm run dev
```

后端不自动读取 `.env`，通过 shell、systemd 或容器注入变量；默认值、优先级和
生效条件见 [环境变量](docs/env-vars.md)。不要将示例开发密码用于真实实例。
`make backend-run` 同时构建快捷恢复的 Linux 目标工具。直接运行 `go run ./cmd/server` 时不会生成这些制品。

仅查看界面时，可在 `web/` 安装依赖后运行
`VITE_ENABLE_DEMO_MODE=true npm run dev`。Demo 使用本地 mock，不连接真实服务器
或备份存储，仅用于开发演示；生产构建禁止启用，不能作为真实备份或恢复证据。

首次 clone 后从根目录运行 `make setup-hooks`。它启用暂存内容快检、文档同步、
适用迁移检查和 pre-push 完整门禁。不要绕过 hooks 或 required CI。

## 常用命令

下表无特别说明时均从 checkout 根目录运行。

| 目的 | 命令 |
| --- | --- |
| 启动、构建后端 | `make backend-run`、`make backend-build` |
| 后端测试 | `make backend-test` |
| 更新 OpenAPI/Swagger 生成物 | `make swag-init` |
| 前端完整检查 | `(cd web && npm run check)` |
| 前端逐项检查 | 在 `web/` 执行 `npm run check:dependency-patches`、`npm run check:i18n`、`npm run typecheck`、`npm run lint`、`npm run test`、`npm run check:timezones`、`npm run build` |
| 项目 lint、测试和构建 | `make check` |
| 仅 lint、覆盖率 | `make lint`、`make coverage` |
| 本地单架构构建 | `make docker-build` |
| 单架构、多架构构建并推送 | `make docker-push` 按 Docker 服务端架构构建 Linux 镜像，`make docker-buildx` 构建 amd64 和 arm64。两者均先检查正式输入锁，再由 Buildx 直接推送本次构建结果到 Docker Hub。开发专用输入锁禁止推送，发布 `latest` 必须显式设置 `TAG_LATEST=1`。 |
| 文档新鲜度及结构 | `bash scripts/check-doc-freshness.sh` |
| 文档检查回归 | `bash scripts/check-doc-freshness.test.sh`、`python3 scripts/check-doc-structure.test.py` |
| 迁移版本及回归 | `bash scripts/check-migration-version.sh`、`bash scripts/check-migration-version.test.sh` |
| 迁移 UTC 安全及回归 | `bash scripts/check-migration-utc-safety.sh`、`bash scripts/check-migration-utc-safety.test.sh` |
| 推送前完整门禁 | `bash scripts/local-ci-parity.sh` |

后端修改及所需生成物就绪后，在提交候选进行独立审查前运行 `make lint-backend`；
相关测试检查可并行运行，正常 pre-push 门禁仍然适用。

前端 `npm run check` 依次执行本地依赖补丁完整性校验、中英文语言资源 key 对齐检查、
typecheck、lint、测试、三时区回归与构建。正常 pre-push 通过 `scripts/local-ci-parity.sh` 调用该入口，
前端 CI 也调用同一入口；pre-push 还执行后端 lint、测试、构建、漏洞检查、前端完整
moderate 依赖审计、bundle budget 和文档/迁移检查。CI 另有 PostgreSQL parity、选定 race、
浏览器验收、覆盖率和 Docker 运行时检查。
推送门禁从各自的工作目录解析 Git 仓库。临时仓库自测须隔离父仓库的 Git 环境和身份，
包括 linked worktree 的共享配置与索引。`make backend-test` 和推送门禁只在 Go 测试子进程
使用 `022` 权限掩码，调用者和私有取证目录保留原有权限保护。
本地通过不能替代 CI 或真实环境验收。测试证据的选择见
[测试约定](docs/spec/guides/testing.md)。

## 分支与提交

`main` 是跟踪 `origin/main` 的集成分支。功能、修复、文档、配置、CI 和规范变更
都须在工作分支完成；`main` 仅允许只读检查、fetch、快进同步、创建分支与合并后同步。
开始新的文件修改前：

```bash
git fetch origin --prune
git switch main
git pull --ff-only
git switch -c <type>/<short-description>
```

若 `main` 有本地独有提交，先解决其应进入工作分支、PR 或经明确授权丢弃的归属，
不要继续在 `main` 上修改。延续已授权工作时核验当前分支和远端基线，保留已有改动。
隔离 worktree 使用仓库内已忽略的 `.worktrees/<task-slug>`，创建前重新确认忽略规则。

提交消息与 PR 标题遵循 Conventional Commits：`<type>(<scope>): <description>`。
常用 type 为 `feat`、`fix`、`docs`、`chore`、`refactor`、`test`、`ci`；
scope 可用 `web`、`backend`、`deploy` 等。完成相关检查及候选审查后：

```bash
git add <files>
git commit -m "docs: 整合维护文档"
git push origin <branch>
```

独立审查、暂存与未暂存内容的证据绑定及原生加载验收见
[代理协作与验证](docs/spec/guides/agent-collaboration.md)。
每个 checkout 的 `.tmp/ci-evidence/` 保存 CI 写锁和当前证据指针。常规清理须保留该目录和
指针引用的 `.tmp/agent/` 证据。历史归档可存放在 `~/.local/share/xirang/archives/`。
已授权交付的 CI 原件保全与 worktree 清理前重放要求见
[可恢复 CI 取证](docs/maintainers/automation.md#可恢复-ci-取证)。

## PR 与合并

1. 向 `main` 创建 PR，说明具体问题、最终行为、受影响合同、验证和未完成验收。
2. 负责人持续监控全部 required checks；失败在同一工作分支修复、推送并继续监控，
   直到通过或记录真实外部阻塞。失败、pending 或缺失时不得合并。
   `main` 要求 GitHub Actions 的五项检查 `PR Title`、`Backend Test & Build`、
   `Frontend Test & Build`、`Doc Freshness Check` 和 `CI Complete`。普通 PR 与
   Release PR 均须核对[当前候选的五项结果](docs/maintainers/automation.md#核对当前候选的五项检查)
   和整个 CI 明确成功。取消、异常跳过、neutral 或证据不完整均不得当作成功。
   重跑完整验证时选择 **Re-run all jobs**。
   普通开发候选可按[镜像安全判定](docs/maintainers/automation.md#镜像安全判定)带上游等待告警通过。
   查看作业摘要中的平台和包，按现有要求附运行链接。`UPSTREAM_PENDING` 不授予发行资格。
   Release PR 必须严格通过。
   `PR Title` 独立读取并校验当前标题；标题或正文编辑只有在可证明源码候选未变时才
   使用轻量验证。标题检查与 metadata CI 仍须报告五项同名检查，各自产生新的 check ID，
   原源码 check ID 和结论保留。对应来源 job、check 和整个来源 workflow 均须成功；
   pending 会等待，失败、取消或证据不可读等情况阻断。分类时缺少证据则运行完整源码
   检查，分类后证据失效则验证失败，不以局部源码作业替代完整检查。事件及并发规则见
   [仓库自动化](docs/maintainers/automation.md#actions-与-ci)。新版 PR Overview 可从
   页首 `Merge status` 查看有效合并状态，在 `Checks` 查看具体运行和日志。
   已授权交付需要 CI 证据时，在原 PR 仍打开、候选漂移及已授权合并之前完成原次
   PR source 取证；适用 metadata 的 pending 快照须在运行终结前采集，终态须关联
   同一 pending 前驱。具体时机、限制与后续 main 取证见
   [可恢复 CI 取证](docs/maintainers/automation.md#可恢复-ci-取证)。Release PR
   同样须在合并前完成其原次 PR 取证。
3. 维护者优先使用 squash merge，保留符合规范的 PR 标题；不要直接向 `main` 推送变更。
4. 合并后按 [发布手册](docs/maintainers/release.md) 检查 Release Please、正式发布、
   Docker 镜像和相关 Docker Hub 描述同步。未触发正式发布时，明确说明未预期产生
   GitHub Release 或 Docker Hub 镜像。
5. 将本地 `main` 同步到 `origin/main` 后再开始下一分支。Squash 后不要从旧工作分支
   开始新任务。

## 交付后清理

仅在最终交付清理已获授权时执行。先保护所有相关 worktree 的未提交改动（包括未跟踪
文件），不要覆盖或丢弃其他人的工作。用以下命令确定主 worktree：`--porcelain` 的第一条
`worktree` 记录是主 worktree；确认该条记录没有 `bare` 标记，是普通 checkout。不要在
其他 worktree 代替它同步 `main`。

```bash
git worktree list --porcelain
git status --short --branch
git branch -avv
git ls-remote --heads origin
```

在主 worktree 和每个涉及的 worktree 分别检查 `git status --short --branch`，核对
`git worktree list --porcelain`、本地分支、远端跟踪分支及实时远端 heads。只选本任务
拥有、已过期且获授权删除的目标；其他分支和 worktree 保留，不要求仓库只剩 `main`。
若主 worktree 无法安全切换、`main` 已在别处检出，或本地 `main` 有未处置的独有提交，
先解决这些问题。网络或核对失败时停止清理。

删除 worktree 前还须只读盘点该 checkout 的活动进程、监听端口和待清理缓存权限。
以下为工具可用时的示例，将占位符替换为已核实的绝对路径；每个涉及的 worktree 分别
检查。`lsof` 的路径结果和进程命令行仅供定位，结合 PID、父进程、打开的文件与监听端口
确认归属；空结果不证明没有使用者。无需为盘点安装工具或取得额外权限：若目标是否在用
无法确认，暂停清理该目标，其他已核实的独立目标不受影响。

```bash
worktree='/absolute/path/to/verified-worktree'
ps -eo pid,ppid,pgid,args | grep -F -- "$worktree"
lsof -nP +D "$worktree"
ss -ltnp
```

仅对已确认为本任务夹具的进程使用其正常关闭方式，不按进程名或端口批量停止；
其他会话及其夹具保持运行。对明确属于本任务、已确认独占且位于待清理 worktree 内的
缓存目录，先检查当前用户拥有但不可写的目录（替换为实际路径）：

```bash
cache='/absolute/path/to/verified-worktree/task-owned-cache'
find "$cache" -xdev -type d -user "$(id -u)" ! -writable -print
```

只处理已核实的独占缓存路径，不递归修改更宽范围的权限，不使用 `sudo` 或绕过检查；
无法核实归属或安全处理时保留该目标。历史证据和其他工作须继续保全。
对于本任务独占的 Go module 缓存，先完成所需证据保全，确认实际缓存绝对路径及其无活动
使用者后，才可针对该路径执行 `GOMODCACHE="$cache" go clean -modcache`；其他缓存不因此
获得修改权限的授权。

任何可能替换或修剪远端跟踪 ref 的 fetch 之前，先记录并保存相关本地 ref 和远端跟踪
ref 的完整名称及 tip，包括将要更新的 `refs/remotes/origin/main` 和适用清理目标；也记录
实时远端的 `main` 和适用目标。若实时远端 tip 与已保存的本地 tip 不同，也须保存该远端
tip。可先将它 fetch 到一个事先确认不存在的临时本地 ref，再与记录的实时 tip 比较；
不同则停止、重新盘点并保存。此 fetch 不得覆盖已有 ref，且清理过程中不要使用 `--prune`。
例如，针对每个不同的实时远端 tip，将占位符替换为实际完整 ref 和唯一临时 ref：

```bash
remote_ref='refs/heads/<branch>'
snapshot_ref='refs/cleanup-snapshots/<unique-name>'
remote_tip='<observed-remote-tip>'
git show-ref --verify --quiet "$snapshot_ref" && { echo 'snapshot ref exists' >&2; exit 1; }
git fetch --no-prune --no-tags --no-write-fetch-head --refmap= origin "$remote_ref:$snapshot_ref" &&
  test "$(git rev-parse "$snapshot_ref")" = "$remote_tip"
```

保存所有需保留的 tip，包括 squash 后未成为 `main` 祖先的原提交；每个 ref 的 bundle
及其预先记录的预期 tip 均放在待删除 worktree 外。以下示例适用于本地、远端跟踪或上述
临时 ref；`saved_tip` 必须取自盘点时记录的该 ref 的 tip，而不是恢复后重新读取当前 ref：

```bash
source_ref='refs/heads/<task-branch>'
saved_tip='<previously-recorded-tip>'
bundle='/absolute/path/to/task-history.bundle'
verify_repo='/absolute/path/to/new-empty-verification.git'
test "$(git rev-parse "$source_ref")" = "$saved_tip" &&
  git bundle create "$bundle" "$source_ref" &&
  git init --bare "$verify_repo" &&
  git -C "$verify_repo" fetch "$bundle" "$source_ref:refs/restore/source" &&
  test "$(git -C "$verify_repo" rev-parse refs/restore/source)" = "$saved_tip"
```

每个适用 ref 均须成功恢复并匹配其已保存的预期 tip；失败或 ref 变化时保留原 ref 和
worktree，重新盘点。CI 原件归档及清理前重放仍按[可恢复 CI 取证](docs/maintainers/automation.md#可恢复-ci-取证)
执行，bundle 不替代该证据。

每次获准清理历史归档时，按[本地归档保留与淘汰](docs/maintainers/automation.md#本地归档保留与淘汰)
核对最近三个正式版本、未发行变更、未结事项和独有历史。该窗口只适用于已归档的本地 CI 证据，
不免除本次交付的取证与清理前复验，也不授权自动删除。

完成盘点和保全后，在主 worktree 执行下列命令；任一步失败立即停止，不继续清理：

```bash
git switch main &&
  git fetch --no-prune origin refs/heads/main:refs/remotes/origin/main &&
  git merge --ff-only refs/remotes/origin/main
```

同步后用 `git rev-parse refs/heads/main refs/remotes/origin/main` 比较两个提交 ID，
并再次核对状态及适用的实时远端 heads。若远端或目标 tip
变化，重新盘点并保全后再决定如何继续。删除 worktree 前重新检查其状态和 HEAD，确认无须
保留的改动且 HEAD 仍是已验证保存的 tip，再使用 `git worktree remove <path>`。删除本地
分支前立即比较当前 tip 与已验证保存的 tip，确认分支未在任何 worktree 检出，再使用
`git branch -d <branch>`；squash 后 Git 无法判定已合并时，仅在独有历史已验证归档且删除
获授权后使用 `git branch -D <branch>`。
例如：

```bash
branch='<task-branch>'
saved_tip='<previously-recorded-and-verified-tip>'
test "$(git rev-parse "refs/heads/$branch")" = "$saved_tip" && git branch -d "$branch"
```

适用远端分支获授权删除时，使用盘点并已验证保存的实时远端 tip 作为完整 ref 的 lease，
由远端原子地拒绝发生变化的目标；失败或不匹配时停止并重新检查，不得改用无 lease 删除：

```bash
remote_ref='refs/heads/<task-branch>'
saved_tip='<observed-and-verified-remote-tip>'
git push --force-with-lease="$remote_ref:$saved_tip" origin ":$remote_ref"
```

临时快照 ref 在对应 bundle 已验证、且不再需要时，可用期望旧 tip 原子删除，避免删除已
变化的 ref：`git update-ref -d "$snapshot_ref" "$remote_tip"`；失败则停止并重新检查。

完成后再次检查状态、本地和远端跟踪分支、worktree 及适用实时远端 heads，并用上述
完整 ref 比较确认 `main` 与 `origin/main` 一致。

## 文档同步

维护正文统一简体中文，标识符、代码和必要英文术语保持原样；历史 CHANGELOG 与生成物
不批量翻译。文档唯一归属、主题同步和结构门禁见
[文档维护](docs/spec/guides/documentation-truth-guide.md)。
模型、API、路由、配置、迁移、发布与部署的改动需同步其对应主题主文；
无关文档的改动不能替代必要同步。迁移号只在 [后端 README](backend/README.md) 维护。

发布版本和镜像标准统一见 [发布手册](docs/maintainers/release.md)，
依赖、漏洞与 Actions 维护统一见 [仓库自动化](docs/maintainers/automation.md)。
