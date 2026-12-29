# RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦

- **Status:** Proposed
- **Date:** 2026-12-29
- **Related Specs:** [Spec 001](../specs/001-workflow-api.md), [Spec 004](../specs/004-agent-management.md), [Spec 007](../specs/007-project-management.md)
- **Affected areas:** `dal`, `service/project`, `service/worker`, `service/agent`, `service/workflow`, `service/run`, `handler/*`, `pkg/workerclient`, `web/`, `docs/specs`, `conformance`

## Summary

本提案引入一等资源 **Project（项目代码仓库）**，为 Worker 增加宿主机目录白名单 `allowed_roots`，将 **Agent 角色档案与单台 Worker 解耦**（改为按 `cli_type` 跨节点复用，可选绑定特定 Worker），并将 **Workflow 模板与具体仓库解耦**（模板只定义流程，触发 Run 时再选择 `Project` 与目标 `Spec` 文件）。同时通过既有 Worker 长轮询协议补齐远程/本地一致的仓库 Spec 列表、读取、写入与 Git 状态查询能力。

## Problem Statement

1. **Agent 无法跨节点复用**：当前 [Spec 004](../specs/004-agent-management.md) 强制每个 CLI Agent 绑定到单台 `worker_id`（`binding_mode = "pinned"`），团队新增远程开发机时，所有精心调好的角色 Agent（架构师、评审官、QA、编码 Agent）必须按机器重复创建。
2. **Workflow 模板焊死仓库路径**：当前 [Spec 001](../specs/001-workflow-api.md) 把 `worker_id` 与 `workspace_path` 绑定在 Workflow 模板上，团队有 10 个仓库想跑同一套交付流水线时，必须复制 10 份模板或频繁修改模板配置。
3. **小助手与 Workflow 缺乏共享仓库概念且不支持远程读写 Spec**：用户在小助手与 Workflow 两边反复手填绝对路径；且 Spec 读写直接在 Server 本地操作，选远程 Worker 直接报 `400` 断开闭环。
4. **缺少 Worker 目录访问边界**：Worker 尚未声明允许访问的目录根目录白名单（`allowed_roots`），误填 `/` 或敏感宿主机路径存在安全隐患。
5. **Server 本地执行与 Worker 执行双路径冗余**：系统已有内置本地 Worker（`is_builtin = true`），保留“不绑 Worker 时在 Server 进程内直接跑”的双路径会持续放大维护复杂度。

## Goals

1. 引入 `Project` 作为小助手与 Workflow 共用的代码仓库资产，统一管理 `(worker_id, repo_path, default_branch, spec_dir, workspace_mode)`。
2. 为 Worker 引入 `allowed_roots` 目录白名单，所有仓库绑定、Spec 读写、Worktree 创建与任务执行均受其强约束并防符号链接逃逸。
3. 将 `Agent` 改为以 `cli_type` 为核心的逻辑角色资产，默认跨 Worker 复用，同时保留可选 `pinned_worker_id` 应对特殊机器需求。
4. 将 `Workflow` 收敛为纯流程模板（仅保留可选 `default_project_id`）；触发 `Run` 时选定 `project_id` 与可选 `spec_path`，所有 `Run` 统一经由目标 `Project` 所属的 Worker 执行。
5. 通过 Worker 长轮询通道代理 `list_specs` / `read_spec` / `write_spec` / `git_info`，彻底抹平本地与远程 Worker 的体验差异。

## Non-Goals

- 不引入远程 Git Clone / 自动凭证托管（默认代码仓库已检出在对应本地或远程 Worker 的宿主机目录中）。
- 不引入多副本 Worker 调度器或跨 Worker 分布式文件系统（单次 Run 仍严格固定在目标 `Project` 所属的单一 Worker 上执行）。
- 不保留旧版“未绑定 Project/Worker 时由 Server 进程直接执行步骤”的兼容分支（当前无线上存量服务，直接清理）。

## Guarantees（硬不变量）

- **G1.** Worker 执行任何仓库操作（列/读/写 Spec、Git 查询、Worktree 创建、步骤执行）前，必须先经规范化与逐段符号链接解析校验目标路径严格位于该 Worker 的 `allowed_roots` 之内，越界一律拒绝（`400`）。
- **G2.** `Project` 的 Spec 列表、读取与写入统一通过该 `Project` 所属 Worker 完成，严禁将远程 Worker 项目的 Spec 写入静默落盘到 Server 本机。
- **G3.** `Run` 触发时强校验：`project_id` 对应 Project 存在且所属 Worker 未被 `revoked`；Workflow 引用的每个 `Agent` 若设置了 `pinned_worker_id` 须与该 Worker 一致，且该 Worker 已发现并可用对应的 `cli_type`。
- **G4.** 仍被活跃 `Run` 引用的 `Project` 不可删除（`409`）；仍被 `Project`、`pinned` Agent 或活跃 `Run` 引用的 `Worker`（以及内置本地 Worker）不可删除（`409`）。
- **G5.** `Project` 与 `Agent` 的创建、查询、更新严禁接受或回显任何明文 `api_key`/`apikey` 或宿主机无关路径信息。

## Design

### Terms（关键术语）

- **Allowed Roots（`allowed_roots`）**：Worker 在注册与心跳时上报的宿主机允许访问目录前缀列表（绝对路径，默认 `[work_root]`），构成该节点的文件系统安全围栏。
- **Project**：代表绑定在某台 Worker 上的一个代码仓库配置，含 `worker_id`、`repo_path`、`default_branch`、`spec_dir`、`workspace_mode`。
- **Worker Control Task**：复用既有 Worker 长轮询协议下发的高优先级短耗时同步任务（如 `fs_list_specs`、`fs_read_spec`、`fs_write_spec`、`git_info`），用于 Server 无需反连 Worker 即可操作远端仓库。
- **Max Concurrency（`max_concurrency`）**：Worker 声明的可并发执行步骤槽位上限（正整数，默认 `4`，范围 `1..64`），支持同一台 Worker 同时并行执行多条多 Spec `git_worktree` Run 与单条 Run 内的并行步骤分支。

### Core Model & Flow

```mermaid
flowchart TB
    W["Worker<br/>allowed_roots + discovered runtimes"]
    P["Project<br/>worker_id + repo_path + spec_dir + workspace_mode"]
    A["Agent (角色)<br/>cli_type + optional pinned_worker_id + skills + prompt"]
    WF["Workflow (纯流程)<br/>optional default_project_id + steps"]
    R["Run<br/>workflow_id + project_id + spec_path + base_branch"]

    W -->|"1:N 宿主"| P
    A -. "执行时校验 cli_type 匹配" .-> W
    WF --> R
    P --> R
```

1. **数据库模型变更概要**：
   - `workers` 表新增 `allowed_roots JSONB NOT NULL DEFAULT '[]'`、`max_concurrency INT NOT NULL DEFAULT 4`。
   - 新增 `projects` 表：`id`, `key` (UNIQUE), `name`, `description`, `worker_id` (FK), `repo_path`, `default_branch`, `spec_dir` (默认 `'docs/specs'`), `workspace_mode` (默认 `'git_worktree'`), `created_at`, `updated_at`；唯一约束或索引覆盖 `(worker_id, repo_path)` 避免重复登记同一目录。
   - `agents` 表移除 `binding_mode` 列，将 `worker_id` 改为可空 `pinned_worker_id BIGINT REFERENCES workers(id)`，保留 `cli_type TEXT NOT NULL`（允许值集合：`claude` | `codex` | `opencode` | `gemini`）。
   - `workflows` 表移除 `worker_id`、`workspace_path`、`workspace_mode`，新增可空 `default_project_id BIGINT REFERENCES projects(id)`。
   - `runs` 表新增 `project_id BIGINT NOT NULL REFERENCES projects(id)`、`worker_id BIGINT NOT NULL`（快照锁定）、`repo_path TEXT NOT NULL`、`workspace_mode TEXT NOT NULL`、`spec_path TEXT NOT NULL DEFAULT ''`、`base_branch TEXT NOT NULL DEFAULT ''`。

2. **Worker 同步控制任务通道与多槽位并发执行（NAT 友好）**：
   - Worker 维持一个轻量并发控制协程（高优先级 `control` 通道）拉取 `fs_list_specs`、`fs_read_spec`、`fs_write_spec`、`git_info`、`git_push`、`git_merge`、`git_discard`，与耗时 `step` 任务隔离，避免长耗时编码任务阻塞 Spec 浏览或 Diff 审查。
   - Worker 执行通道按 `max_concurrency` 槽位（默认 `4`）并发拉取并运行不同步骤/不同 Worktree 的任务（替代原单线程串行 `RunPollLoop`），并随心跳上报当前 `active_tasks` 与 `max_concurrency`，使同一仓库多 Spec 并行开发真正物理并发。
   - Server 对同步控制请求设定有界等待超时（默认 15s）：目标 Worker 离线直接返回 `503`，等待超时返回 `504`。

### Slicing Plan（增量切片计划）

1. **Slice 1（Worker `allowed_roots` 与控制任务协议）**：更新 `workers` 表、注册/心跳上报 `allowed_roots`、Worker 侧并发控制任务通道与路径安全围栏。
2. **Slice 2（Project 管理与远程 Spec 读写 — Spec 007）**：落地 `projects` 表、CRUD API、以及经 Worker 代理的 `specs` 列表/读取/写入与 `git-info` 接口。
3. **Slice 3（Agent 解耦与 Workflow/Run 绑定 — Spec 004 / 001 / 002）**：重构 `agents` 为跨节点逻辑角色、`workflows` 改为 `default_project_id`、`runs` 统一绑定 `project_id` + `spec_path` 并彻底移除 Server 本地无 Worker 直跑分支。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：`repo_path` 非绝对路径或不在 Worker `allowed_roots` 内；`spec_dir` / `spec_path` / `filename` 含 `..` 或绝对路径；`cli_type` 不在支持集合中；设置了 `pinned_worker_id` 但目标 Worker 未发现该 `cli_type`；触发 Run 未指定有效 `project_id` 或缺少 Workflow 引用的 `${run.spec_path}`；目标 Project 所属 Worker 处于 `revoked` 状态。
- **并发与竞态（409）**：同一 `(worker_id, normalized_repo_path)` 重复创建 Project；删除仍有活跃 Run 的 Project；删除仍被 Project / pinned Agent / 活跃 Run 引用的 Worker；`in_place` 模式下同一 `(worker_id, normalized_repo_path)` 并发触发多个非终态 Run。
- **Worker 离线或超时（503 / 504）**：调用 `GET/POST /api/v1/projects/:id/specs` 或 `git-info` 时目标 Worker 处于 `offline` 状态立即返回 `503`；Worker 在线但未在 15s 内回传控制结果返回 `504` 并取消该控制任务。
- **崩溃与重启恢复**：Server 重启后所有未完成的控制任务自动标为过期取消，不再被 Worker 误执行；已提交的 `Project` 与 `Agent` 配置持久化于 PostgreSQL 不受影响。

## Performance

- 面向 ≤10 人团队（典型 3~10 台 Worker、10~30 个 Project、几十个 Agent）：`GET /api/v1/projects`、`GET /api/v1/agents`、`GET /api/v1/workers` 均为小表，一次性返回无分页压力。
- 控制任务与执行步骤任务分离轮询通道，保证正在跑 15 分钟编码任务的 Worker 依然能在 100ms 级别响应 Spec 文件列表与写入请求。

## Compatibility & Rollout

- **破坏性变更（已确认可抛弃存量兼容）**：当前处于开发期无线上存量服务，直接通过全新迁移脚本重构 `agents` / `workflows` / `runs` 结构并删除 Server 本地无 Worker 直跑逻辑、旧测试与旧前端表单。
- Server 与 Worker 需同步升级（新版 Worker 上报 `allowed_roots` 并消费控制任务通道）。

## Security

- Worker 侧对所有路径执行 `filepath.Clean` + 逐段 `Lstat` / `EvalSymlinks` 校验，确保真实落盘路径与父目录均严格位于 `allowed_roots` 子树内，彻底防路径穿越与符号链接逃逸。
- `GET /api/v1/projects/:id/specs/*path` 限制单文件最大 16 MiB 并附带 `X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`。
- `POST /api/v1/projects/:id/specs` 限制单文件最大 2 MiB，仅允许 `.md` 扩展名。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 维持 Agent 强制绑定单台 Worker | 创建时即可确定机器上安装了该 CLI | 多机场景下角色资产零复用，每加一台开发机就要重配全套 Agent |
| Server 通过 SSH 直连远程机器读写 Spec | 无需扩展 Worker 协议 | 需要额外托管 SSH 私钥且要求 Server 能直连内网开发机，违背 Worker 主动出站架构 |
| 引入 Project + Worker 独立控制通道（采纳） | 资产正交复用、本地/远程协议完全一致、零入站网络依赖 | 需扩展 Worker 增加一个轻量控制轮询协程，复杂度可控 |

## Open Questions

- 无阻塞性未决问题（已确认：Agent 默认按 `cli_type` 跨节点复用并保留可选 `pinned_worker_id`；当前不背负历史兼容包袱）。
