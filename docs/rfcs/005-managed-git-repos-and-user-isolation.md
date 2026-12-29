# RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环

- **Status:** Accepted
- **Date:** 2026-12-29
- **Related Specs:** [Spec 001](../specs/001-workflow-api.md), [Spec 002](../specs/002-workflow-execution.md), [Spec 003](../specs/003-ai-dev-workflow.md), [Spec 004](../specs/004-agent-management.md), [Spec 006](../specs/006-ai-assistant.md), [Spec 007](../specs/007-project-management.md)
- **Affected areas:** `dal`, `config`, `utils`, `service/*`, `handler/*`, `pkg/workerclient`, `pkg/gitprovider`, `cmd/server`, `cmd/worker`, `web/`, `docs/specs`, `conformance`

## Summary

本提案将 forgeflow 的代码仓库接入模型从「宿主机手填绝对路径 + `allowed_roots` 白名单」彻底升级为「**Worker 单一托管工作目录 `work_root` + 个人 GitHub/GitLab PAT 自动异步 Clone/Sync + 可选 Monorepo `sub_path`**」；同时将系统资源收敛为极简清晰的隔离模型——**仅 Skill 库为团队共享资产，其余全部研发资源（Worker 节点、CLI Agent 档案、个人 Git 凭据、Project 仓库、小助手配置与会话、Workflow 模板、Run 实例）均按 `owner_user_id` 强隔离**；并在 Run 执行期彻底收敛为单一 `git_worktree` 模式，移除 `isolated_copy`、`in_place` 与本地 `git merge`，补齐「**Spec 编写 → 并行 `git_worktree` 研发 → 人工审批 → 平台确定性一键推送并创建 GitHub PR / GitLab MR**」的完整交付闭环。

## Problem Statement

1. **宿主机手填绝对路径与 `allowed_roots` 接入摩擦大**：每接入一个新项目，用户必须先到 Worker 宿主机手动 `git clone`、查明绝对路径并修改 `FORGEFLOW_ALLOWED_ROOTS` 重启节点；在远程 Worker 场景下体验尤其割裂。
2. **绑定开发者本地 IDE 目录导致大量脏工作区复杂度**：因为直接复用本地工作目录，系统此前不得不维护 `in_place` 互斥锁、`isolated_copy` 兜底、`worktree_dirty` / `untracked_blocking_files` / `replace_identical_untracked` 备份还原等复杂逻辑。
3. **缺少个人托管仓库与一键提 PR/MR 闭环**：Run 跑完后停留在本地分支或本地 `merge`，无法直接使用个人 GitHub/GitLab PAT 完成自动化拉取最新基线、推送分支并创建带 Spec/改动总结的 PR/MR。
4. **多成员共用 Worker / Agent / Workflow / 小助手配置存在越权与干扰风险**：在小团队中，成员普遍在个人开发机接入各自登录态的 Claude/Codex CLI 与个人 GitHub/GitLab 账号；若 Worker、Agent、小助手配置或 Workflow 跨成员共用，既容易互相踩踏、暴露不同成员的 CLI 算力与本地环境，又会在跨成员引用个人 Project/Agent 时产生复杂的二次绑定负担。

## Goals

1. **极简权限与隔离模型**：全系统仅 **Skill 库**（`/api/v1/skills`）保持团队共享；**Worker、CLI Agent、个人 Git 凭据、Project、个人小助手配置与会话、Workflow 模板、Run 实例** 全部按 `owner_user_id` 强隔离，跨用户访问统一返回 `404`（防存在性枚举）。
2. **Worker 单一托管目录 `work_root`**：彻底移除 `allowed_roots`、`FORGEFLOW_ALLOWED_ROOTS`、`in_bounds` 与 `fs_resolve_repo`；所有成员均可自行生成 `enroll_token` 接入并管理自己的 Worker，Server 内置本地 Worker 归属初始 `admin` 账号。
3. **个人 GitHub / GitLab PAT 与零落盘安全机制**：新增 `/api/v1/git-credentials` 按 `(owner_user_id, host)` 托管加密 PAT（支持 `github.com`、`gitlab.com` 及自建 GitHub Enterprise / GitLab 域名）；PAT 仅在 Worker 执行 `git clone/fetch/push` 瞬间经内存环境变量注入，**绝不写入 `.git/config`、数据库控制任务明文载荷、日志、错误消息或 CLI Agent 子进程环境**。
4. **托管 Git Project、异步克隆与 Monorepo `sub_path`**：创建 Project 仅需选本人 Worker 并粘贴 HTTPS `repo_url`（可选 Monorepo 相对子路径 `sub_path`），后台异步克隆至 `<work_root>/repos/proj-<id>-<key>/` 并暴露 `clone_status`（`cloning` | `ready` | `failed`）与 `POST /api/v1/projects/:id/sync` 同步/重试能力。
5. **单一 `git_worktree` 与平台确定性一键 PR/MR 交付闭环**：移除 `workspace_mode`（移除 `isolated_copy` / `in_place` 及互斥锁）与本地 `git merge`；触发 Run 前自动 `git fetch origin` 锁定最新基线；新增 `GET /api/v1/runs/:id/git/pr-draft` 与 `POST /api/v1/runs/:id/git/pr`，由平台聚合 Spec 标题、最终可写 Agent 完工总结与 `diff_stat` 预填草稿，确认后经 Worker 推送分支并由 Server 直接调用 GitHub Pulls / GitLab Merge Requests API 创建 PR/MR。

## Non-Goals

- 不引入 OAuth App 登录授权或调用 GitHub/GitLab API 拉取全量仓库列表（用户直接粘贴仓库 HTTPS URL，按 Host 自动匹配个人 PAT）。
- 不支持 SSH 密钥（`git@github.com:...`、`ssh://`）或 `file://`/`git://`/`ext::` 协议（统一走 HTTPS + PAT，并禁用危险 Git 协议）。
- 不保留旧版宿主机手填 `repo_path`、`allowed_roots`、`workspace_mode`（`isolated_copy` / `in_place`）、本地 `POST /api/v1/runs/:id/git/merge` 以及跨成员共享 Worker/Agent/Workflow/全局小助手行为。
- 不将 PAT 暴露给编码 CLI Agent，也不由 CLI Agent 自行调用 `gh`/`glab` 推送或提 PR/MR。
- 不实现自动合并 PR/MR 或监听 GitHub/GitLab Webhook 回流状态（后续演进按需单独立项）。

## Guarantees（硬不变量）

- **G1. 严格双层边界与防枚举**：除团队共享的 `Skill` 库与 `admin` 维护的 `users` 账号外，所有业务资源（`workers`、`worker_enroll_tokens`、`agents`、`user_git_credentials`、`projects`、`assistant_config`、`assistant_sessions`、`workflows`、`runs`）均带 `owner_user_id` 强隔离；任意用户访问、修改、删除或引用他人资源一律返回 `404`（`100404`），绝不泄露存在性；同一成员的 Workflow / Project / Session / Run 仅能引用同属本人的 Worker、Agent、Project 与 Git 凭据。
- **G2. PAT 零落盘与零 Agent 暴露**：
  - 个人 PAT 在 `user_git_credentials` 表使用 AES-256-GCM 密文存储，任何接口 DTO、日志、错误摘要与 `clone_error` 严禁回显明文或其 Base64 编码；
  - `worker_control_tasks.payload` 落库仅存引用（如 `git_credential_id`），**严禁将明文 PAT 持久化到控制任务表**；仅在 Worker 通过 `/poll` 领取该任务时，Server 在内存中即时解密并随当次 HTTP 响应附带瞬态 `git_auth`；
  - Worker 仅通过单次 `git` 子进程环境变量 `GIT_CONFIG_COUNT` / `GIT_CONFIG_KEY_0` / `GIT_CONFIG_VALUE_0` 注入 `http.<origin>.extraHeader`（搭配 `GIT_TERMINAL_PROMPT=0` 与禁用 `file`/`ext` 协议），**绝不写入 `.git/config`、命令行参数或临时脚本文件**，且 `agent`/`command`/`assistant_turn` 子进程全程零 PAT 接触。
- **G3. 托管目录封闭性与防路径逃逸**：Worker 所有托管仓库均严格位于 `<work_root>/repos/proj-<id>-<key>`，所有 Worktree 均位于 `<work_root>/worktrees/`，删除与读写操作每次均复检规范路径严格位于 `<work_root>` 对应子树内；Monorepo `sub_path` 与 `spec_dir` 禁止绝对路径、`..` 与符号链接逃逸。
- **G4. 克隆、同步与执行状态一致性**：
  - 未处于 `clone_status = "ready"` 的 Project 不允许被小助手对话、Spec 读写或触发 Run 使用（`409`）；
  - 同一 Project 上的 `git_clone`、`git_sync` 与 `assistant_turn` 严格串行互斥（不阻塞跨 Run 的 `git_worktree` 并行开发）；
  - Server 重启时自动将滞留 `cloning` 且任务孤儿化的 Project 标记为 `failed`，允许用户调用 `/sync` 幂等重试；
  - `git_sync` 执行 `git fetch --prune origin` 并在工作区无已跟踪文件修改时安全快进本地默认分支，**严禁覆写或删除小助手在 `<sub_path>/<spec_dir>` 中尚未提交的新增 Spec 文件**。
- **G5. 安全删除与级联保护**：
  - 存在活跃（非终态）Run、在途 `assistant_turn` 或在途 `git_clone`/`git_sync` 控制任务的 Project 不可删除（`409`）；Worker 离线时默认拒绝删除 Project（`503`），仅显式 `force=true` 允许清理平台记录；
  - 存在活跃 Run、在途克隆或活跃小助手回合的用户不可被 `admin` 删除（`409`）；无活跃任务时删除用户须先吊销其名下所有 Worker 凭证并级联清理其全部个人资源。
- **G6. 确定性 PR/MR 闭环与幂等性**：`POST /api/v1/runs/:id/git/pr` 仅允许本人 `succeeded` 且存在领先于 `base_commit` 提交的 Run 调用，强制校验本人已配置目标 `host` 的 PAT；推送分支后再调用 GitHub/GitLab API，重复对同一 `target_branch` 调用幂等返回已保存的 `pr_url` 与 `pr_number`，绝不静默重复创建多个 PR/MR。

## Design

### Terms（关键术语）

- **Personal Git Credential（个人 Git 凭据）**：归属单个用户的代码托管平台访问凭据，包含 `provider`（`github` | `gitlab`）、规范化小写 `host`（如 `github.com`、`gitlab.company.com:8443`）、可选 `username` 与 AES-256-GCM 加密 `token`；同一用户按 `host` 唯一。
- **Managed Project（托管项目仓库）**：归属单个用户与目标个人 Worker 的 Git 仓库资产，通过 HTTPS `repo_url` 由 Worker 自动克隆至 `<work_root>/repos/proj-<id>-<key>/`，可选绑定 Monorepo 相对子目录 `sub_path`。
- **Effective Project Root（有效项目根）**：当 `sub_path == ""` 时为 `<repo_root>`；当 `sub_path != ""` 时为 `<repo_root>/<sub_path>`。`spec_dir`、`agent`/`command` 的 `cwd`、`write_paths` Glob 规则与小助手 `spec_only` 护栏均锚定于有效项目根。
- **Ephemeral `git_auth`（瞬态 Git 鉴权载荷）**：Server 在响应 Worker `control` 通道 `/poll` 时在内存中临时解密拼装、随 HTTP 响应下发但不落库的单次任务凭据字段 `{ "username", "token" }`。
- **PR/MR Delivery Status（`delivery_status`）**：Run 交付状态枚举收敛为：`none` | `pending` | `pushed` | `pr_opened` | `discarded`（移除 `merged`）。

### Core Model & Flow

#### 1. 资源归属与依赖拓扑

```mermaid
flowchart TB
    subgraph Shared["团队共享"]
        SK["Skill 库<br/>/api/v1/skills"]
    end

    subgraph Personal["按 owner_user_id 完全隔离（跨用户统一 404）"]
        U["User (owner_user_id)"]
        GC["GitCredential<br/>(provider, host, encrypted PAT)"]
        W["Worker<br/>(work_root, runtimes, max_concurrency)"]
        A["CLIAgent<br/>(cli_type, optional pinned_worker_id)"]
        AC["AssistantConfig & Sessions<br/>(每用户独立配置 + 个人会话)"]
        P["Project<br/>(worker_id, repo_url, sub_path, clone_status)"]
        WF["Workflow<br/>(optional default_project_id, steps)"]
        R["Run<br/>(git_worktree, branch, pr_url)"]

        U --> GC
        U --> W
        U --> A
        U --> AC
        U --> P
        U --> WF
        U --> R
        P --> W
        P -. "按 host 自动匹配" .-> GC
        AC -. "绑定 ready Project" .-> P
        WF -. "引用本人 Agent / Project" .-> A
        WF -.-> P
        R --> WF
        R --> P
    end

    A -. "多对多绑定" .-> SK
    AC -. "多对多绑定" .-> SK
```

#### 2. Project 异步克隆与同步状态机

```mermaid
stateDiagram-v2
    [*] --> cloning : "POST /projects (Worker online)"
    cloning --> ready : "Worker git_clone 成功 (校验 sub_path & 回填 default_branch)"
    cloning --> failed : "克隆失败 / 超时 / 重启孤儿回收"
    failed --> cloning : "POST /projects/:id/sync (重试克隆)"
    ready --> ready : "POST /projects/:id/sync (git fetch + 安全 ff-only)"
    ready --> [*] : "DELETE /projects/:id (无活跃任务 + fs_remove_repo)"
    failed --> [*] : "DELETE /projects/:id (无活跃任务 + fs_remove_repo/force)"
```

#### 3. 零落盘 PAT 与一键 PR/MR 交付序列

```mermaid
sequenceDiagram
    participant UI as Web UI
    participant S as forgeflow Server
    participant DB as PostgreSQL
    participant W as User's Worker
    participant GH as GitHub / GitLab

    UI->>S: GET /api/v1/runs/:id/git/pr-draft
    S-->>UI: 预填 title(Spec标题) + description(Agent总结+diff_stat) + target_branch
    UI->>S: POST /api/v1/runs/:id/git/pr {title, description, target_branch}
    S->>DB: 校验本人 succeeded Run + 存在目标 host 的个人 GitCredential
    S->>DB: 写入 worker_control_tasks (kind=git_push, 仅存 git_credential_id，无明文PAT)
    W->>S: POST /api/v1/workers/:id/poll {channel: control}
    S->>DB: 领取任务并读取加密 PAT
    S-->>W: 返回任务 + 瞬态内存 git_auth (不落库)
    W->>GH: git push (经 GIT_CONFIG_COUNT 环境变量注入 Authorization，不写 .git/config)
    GH-->>W: push ok
    W->>S: POST /control-tasks/:tid/complete {status: succeeded}
    S->>GH: POST /repos/.../pulls 或 /api/v4/projects/.../merge_requests
    GH-->>S: 201 {html_url/web_url, number/iid}
    S->>DB: 落库 delivery_status=pr_opened, pr_url, pr_number, pr_target_branch
    S-->>UI: 200 {pr_url, pr_number, delivery_status: pr_opened}
```

#### 4. 数据库 Schema 演进草案（Migration `0016`）

- **`workers`**：新增 `owner_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`；移除 `allowed_roots` 列；内置本地 Worker 归属初始 `admin`；`worker_enroll_tokens` 新增 `owner_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`。
- **`agents`**：新增 `owner_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`；唯一约束由 `UNIQUE (key)` 调整为 `UNIQUE (owner_user_id, key)`。
- **`assistant_config`**：由单行 `id = 1` 改为以 `owner_user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE` 为主键；`assistant_config_skills` 外键同步指向 `assistant_config(owner_user_id)`。
- **`workflows`**：新增 `owner_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`；唯一约束由 `UNIQUE (key)` 调整为 `UNIQUE (owner_user_id, key)`。
- **`user_git_credentials`（新表）**：`id`、`owner_user_id`、`provider`（`github` | `gitlab`）、`host`、`username`、`token_ciphertext`、`token_masked`、`created_at`、`updated_at`；`UNIQUE (owner_user_id, host)`。
- **`projects`（重构）**：新增 `owner_user_id`、`repo_url`、`normalized_repo_url`、`repo_host`、`repo_full_name`、`sub_path`（默认 `""`）、`clone_status`（`cloning` | `ready` | `failed`）、`clone_error`、`last_synced_at`；移除 `repo_path` 与 `workspace_mode`；`normalized_repo_path` 改为可空（克隆成功由 Worker 回填 `<work_root>/repos/proj-<id>-<key>`）；唯一约束为 `UNIQUE (owner_user_id, key)` 与 `UNIQUE (owner_user_id, worker_id, normalized_repo_url, sub_path)`。
- **`runs`**：移除 `workspace_mode`、`merged_target_branch`、`merge_commit_sha`、`merged_at`、`merged_by`；新增 `repo_url`、`repo_host`、`repo_full_name`、`sub_path`（快照）、`pr_url`、`pr_number`、`pr_target_branch`、`pr_created_at`；`triggered_by_user_id` 作为 Run 归属与隔离字段（带索引 `(triggered_by_user_id, created_at DESC, id DESC)`）。

### Slicing Plan（增量切片计划）

1. **Slice A — 全资源用户隔离与 Worker 单目录收敛**：
   - 完成 DB 迁移与 `sqlc` 生成；
   - 将 `workers`、`worker_enroll_tokens`、`agents`、`assistant_config`、`workflows`、`runs` 全部按 `owner_user_id` 强隔离（内置 Worker 归初始 `admin`；所有成员可自行接入 Worker 与修改个人小助手配置）；
   - Worker 彻底移除 `allowed_roots` / `FORGEFLOW_ALLOWED_ROOTS` / `in_bounds` / `fs_resolve_repo`，仅保留 `work_root`；
   - 更新并跑绿 `Spec 001`、`Spec 004`、`Spec 006` 契约测试与对应单测。
2. **Slice B — 个人 Git 凭据、托管 Git Project、单一 `git_worktree` 与 PR/MR 闭环**：
   - 实现 `user_git_credentials`（AES-256-GCM 加密 + 零落盘 `git_auth` 透传）与托管 `projects`（异步 `git_clone`、`git_sync`、`fs_remove_repo`、`sub_path` 锚定、离线 `force=true` 删除）；
   - 将 `service/run` 与 Worker 收敛为单一 `git_worktree`（移除 `workspace_mode`、`isolated_copy`、`in_place`、本地 `merge`），补齐触发前自动 `git fetch origin` 与 `GET /git/pr-draft` + `POST /git/pr`（封装 `pkg/gitprovider` 支持 GitHub & GitLab REST API）；
   - 更新并跑绿 `Spec 002`、`Spec 003`、`Spec 007` 契约测试；
   - 全量更新前端页面（个人 Git 凭据设置、托管 Project 表单与克隆状态/同步按钮、个人隔离提示、Run PR/MR 草稿弹窗与链接展示）与 Playwright E2E，并重新部署本地验收服务。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（`400`）**：
  - 非法 `provider`、空或非法 `host`（含 scheme/路径/空白/云元数据/prod 下回环）、`repo_url` 非 HTTPS 或夹带 `user:pass@`、非法 `sub_path`/`spec_dir`（绝对路径/`..`/反斜杠）、非法 `default_branch`/`target_branch`（含 `-` 开头或与 `branch_name` 相同）；
  - 传入已移除字段（`allowed_roots`、`repo_path`、`workspace_mode`）；
  - `POST /runs/:id/git/push` 或 `POST /runs/:id/git/pr` 时缺少目标 `host` 对应的个人 PAT。
- **跨用户访问与防枚举（`404`）**：任意成员查询、编辑、删除、同步或触发他人的 Worker、Agent、Git 凭据、Project、小助手会话、Workflow 或 Run，一律返回 `404`（`100404`），不区分“不存在”与“无权访问”。
- **并发与状态冲突（`409`）**：
  - 同一用户重复 `host` 凭据、重复 `(worker_id, normalized_repo_url, sub_path)` Project、重复 `key`；
  - 对非 `ready`（`cloning` / `failed`）Project 执行 Spec 读写、小助手对话或触发 Run；对正在 `cloning` 或有在途 `assistant_turn` 的 Project 触发 `sync`；
  - 删除仍有活跃 Run / 克隆 / 小助手回合的 Project 或 User；
  - 已 `pr_opened` 的 Run 再次尝试向不同 `target_branch` 建 PR/MR，或对 `discarded`/非 `succeeded` Run 调用 `/git/pr`。
- **外部依赖、超时与部分失败（`502` / `503` / `504`）**：
  - 目标 Worker 离线时创建 Project、同步、删除（未传 `force=true`）、Spec/Git 查询、触发 Run 或推送分支立即返回 `503`；
  - `git_clone`（默认 `300s`）失败或超时时，Worker 清理临时目录并上报脱敏错误，Project 转入 `failed` 允许一键 `/sync` 重试；
  - `POST /git/pr` 若第一步 `git_push` 成功而第二步 GitHub/GitLab API 失败，Run 持久化 `delivery_status = "pushed"` 并返回 `502` 脱敏摘要；用户稍后重试 `/git/pr` 时重复推送幂等且若远端已存在同源同目标开放 PR/MR 则自动查回并落库 `pr_opened`。
- **崩溃与重启恢复**：Server 启动恢复时，除继续将滞留 `running` Run/Step 标 `failed` 并取消孤儿任务外，同步将滞留 `cloning` 且无活跃任务的 Project 标为 `failed`（附带恢复原因）；Worker 克隆始终先写入 `.tmp-*` 临时目录再原子重命名，崩溃不会留下半残仓库目录。

## Performance

- **规模基线**：≤10 人团队，每人约 1–3 台 Worker、5–20 个 Project、数十条 Workflow 与日均百级 Run。
- **克隆与同步**：`git_clone` 默认异步非阻塞，不占用 HTTP 长连接，受独立控制通道配额限制；`git_sync` 与 `git_resolve_base` 的 `git fetch` 复用本地 `.git` 对象库，增量拉取通常在 1–3 秒内完成。
- **磁盘空间**：按 `(owner_user_id, worker_id, normalized_repo_url, sub_path)` 独立存放于 `<work_root>/repos/proj-<id>-<key>`，删除 Project 同步清理磁盘，Run 放弃时清理对应 `worktree` 与分支，避免长期膨胀。
- **索引**：所有个人隔离表的分页与列表查询均以 `owner_user_id`（或 `triggered_by_user_id`）为前导索引列，保持高效索引扫描。

## Compatibility & Rollout

- **破坏性变更（不保留旧兼容）**：平台尚未上线生产，依据仓库「不保未定义兼容」原则，一次性通过迁移 `0016` 重塑表结构并彻底移除：
  - Worker `allowed_roots`、`FORGEFLOW_ALLOWED_ROOTS`、`in_bounds`、`fs_resolve_repo`；
  - Project 手填 `repo_path`、`workspace_mode`；
  - Run `isolated_copy`、`in_place` 模式、`in_place` 互斥锁与本地 `POST /api/v1/runs/:id/git/merge`；
  - 全局共享的 Worker / Agent / Workflow / 全局单行 `assistant_config`。
- **跨版本互通**：旧版 `forgeflow-worker` 与新版 `forgeflow-server` 不互通（移除了 `allowed_roots`/`fs_resolve_repo`/`git_merge`，新增了 `git_clone`/`git_sync`/`fs_remove_repo` 与瞬态 `git_auth`），须同步构建升级 Server 与 Worker 二进制。
- **回滚策略**：本地开发库可直接执行迁移重建或重置测试库，无需向下兼容历史行。

## Security

- **凭据加密与隔离**：个人 PAT 与个人小助手 `llm_api` Key 均通过 AES-256-GCM 加密存库；`FORGEFLOW_MASTER_KEY` 生产环境强制独立配置。
- **防 Git 协议与凭据注入**：
  - `repo_url` 强校验协议与主机，禁止 `user:pass@`、禁止 `file://`/`ssh://`/`git://`/`ext::`，执行 Git 命令强制 `GIT_TERMINAL_PROMPT=0` 与允许协议白名单（`GIT_ALLOW_PROTOCOL=https`，非 `prod` 或显式配置放行自建内网 HTTP 时允许 `https:http`）；
  - PAT 仅经单次 `git` 子进程环境 `GIT_CONFIG_COUNT` 注入，不进 `.git/config`、不进 `ps` 命令行、不进数据库 `worker_control_tasks.payload`、不进 CLI Agent 进程环境；
  - 对所有返回前端或落库的 `git` / GitHub / GitLab 错误正文执行明文 PAT 及 Base64 凭据脱敏。
- **SSRF 防护**：Server 直接调用 GitHub / GitLab API 与校验凭据 `host` / `repo_url` 时，始终阻断云元数据（`169.254.0.0/16`、`fe80::/10`）、`0.0.0.0` 及非法重定向；`prod` 默认阻断回环地址并要求 `https`（支持通过 `git.allow_private_endpoints` 显式放行企业内网自建 GitLab 私有网段）。
- **防路径穿越与 Monorepo 越界**：`sub_path`、`spec_dir`、`spec_path`、`write_paths` 严格逐段校验防 `..` 与符号链接逃逸，Worker 每次文件/删除操作均复检真实路径位于 `<work_root>/repos/proj-<id>-<key>` 子树内。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 保留宿主机 `allowed_roots` + 手填 `repo_path` 双模式 | 兼容未推远端的纯本地目录 | 保留全部 `allowed_roots`/`in_place`/脏工作区冲突复杂度，与团队托管 Git 体验割裂 |
| 调 GitHub/GitLab API 拉取全量仓库列表供前端下拉选 | 建项目免复制 URL | 需处理 OAuth/分页/组织权限/GitLab 各版本 API 差异；粘贴仓库 HTTPS URL + 自动按 Host 匹配个人 PAT 更简洁通用 |
| 让编码 CLI Agent 自行调用 `gh`/`glab` 推送并提 PR/MR | Agent 可自由撰写 PR 描述 | 必须把个人 PAT 暴露给 Agent 进程，存在高危凭据泄露与审批前误推半成品风险；平台聚合 Spec + Agent 总结 + `diff_stat` 预填并确定性调用 API 既安全又高质 |
| 共享 Workflow 模板 + 个人隔离 Agent（触发时动态映射） | 团队可复用同一流程模板 | 需引入额外运行期 `agent_bindings` 映射层且增加配置心智；按团队定位仅共享 Skill 库、Workflow 归个人后全链路引用零摩擦 |
| 由 Worker 代理调用 GitHub/GitLab PR/MR API | 支持仅 Worker 可达的隔离内网 GitLab | 增加额外控制任务往返与 Worker 侧双平台 API 适配复杂度；当前部署 Server 可直连 GitHub/GitLab，Server 直调更清晰（未来如需内网代理可扩展） |

## Open Questions

无（所有设计分支均已在需求对齐中拍板确认）。
