# RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦

- **Status:** Accepted
- **Date:** 2026-12-29
- **Related Specs:** [Spec 001](../specs/001-workflow-api.md), [Spec 004](../specs/004-agent-management.md), [Spec 007](../specs/007-project-management.md)
- **Affected areas:** `dal`, `service/project`, `service/worker`, `service/agent`, `service/workflow`, `service/run`, `handler/*`, `pkg/workerclient`, `web/`, `docs/specs`, `conformance`

## Summary

本提案引入一等资源 **Project（项目代码仓库）**，为 Worker 增加宿主机仓库根目录白名单 `allowed_roots`、服务端强制约束的并发槽位 `max_concurrency`、任务租约（Lease）以及独立高优先级 `control` 控制任务通道；同时将 **Agent 角色档案与单台 Worker 解耦**（按 `cli_type` 跨节点复用，可选 `pinned_worker_id`），将 **Workflow 模板与具体仓库解耦**（模板只定义流程，触发 Run 时指定 `Project` 与目标 `Spec` 文件）。

## Problem Statement

1. **Agent 无法跨节点复用**：当前强制每个 CLI Agent 绑定到单台 `worker_id`（`binding_mode = "pinned"`），团队新增远程开发机时所有角色 Agent 必须重复创建。
2. **Workflow 模板焊死仓库路径**：模板直接绑定 `worker_id` 与 `workspace_path`，多个仓库复用同一流水线需要反复复制模板。
3. **小助手与 Workflow 缺乏共享仓库概念且不支持远程读写 Spec**：两边反复手填绝对路径，且选远程 Worker 无法写 Spec。
4. **缺少 Worker 目录访问边界、任务租约与并发能力**：Worker 尚未声明 `allowed_roots`，单线程轮询无法真并行执行多 Spec Run，且 Worker 崩溃时无任务 Lease 过期回收会导致 Run 永久卡在 `running`。
5. **Server 本地执行与 Worker 执行双路径冗余**：系统已有内置本地 Worker（`is_builtin = true`），保留无 Worker 直跑分支持续放大复杂度。

## Goals

1. 引入 `Project` 作为小助手与 Workflow 共用的代码仓库资产，统一管理 `(worker_id, repo_path, normalized_repo_path, default_branch, spec_dir, workspace_mode)`。
2. 为 Worker 引入 `allowed_roots`（仅约束用户代码仓库目录，与内部 `work_root` 隔离）与内置 Worker 的 `worker.allowed_roots` 配置项，禁止 `/`，并通过 Worker `fs_resolve_repo` 解析真实规范路径防符号链接绕过。
3. 引入 **Worker `control` / `step` 双通道协议与任务 Lease 租约机制**，由 Server 按 DB 活跃租约强制限制 `max_concurrency` 并定期回收崩溃孤儿任务。
4. 将 `Agent` 改为以 `cli_type` 为核心的逻辑角色资产，默认跨 Worker 复用，保留可选 `pinned_worker_id`。
5. 将 `Workflow` 收敛为纯流程模板（可选 `default_project_id`）；触发 `Run` 时选定 `project_id` 与可选 `spec_path`，100% 统一经目标 `Project` 所属 Worker 执行。

## Non-Goals

- 不引入远程 Git Clone / 自动凭证托管（代码仓库已检出在对应本地或远程 Worker 宿主机目录中）。
- 不引入多副本 Worker 调度器或跨 Worker 分布式文件系统（单次 Run 固定在目标 `Project` 所属单一 Worker 上执行）。
- `allowed_roots` 是防路径误填与 Worker API 越界访问的工程护栏，**不等价于 OS 内核级容器沙箱**（需要 OS 级硬隔离时请直接用 Docker 运行 `forgeflow-worker`）。
- 不保留旧版无 Worker 直跑分支。

## Guarantees（硬不变量）

- **G1.** `allowed_roots` 与 `work_root` 均只接受存在的规范非根 POSIX 绝对目录路径（严禁 `/`、`~`、`.`、`..`、空字符串或非目录），且 **`work_root` 不得与任何 `allowed_roots` 相同或互相包含**；`allowed_roots` 省略注册时默认为 `[]`；Worker 每次执行仓库操作前均须针对 `normalized_repo_path` 复检 `realpath` 严格位于 `allowed_roots` 内（Worktree 位于 `work_root` 内），越界一律拒绝（`400`）。
- **G2.** `Project` 的目录解析、Spec 列表/读取/写入与 Git 操作一律经目标 `Project` 所属 Worker 的 `control` 通道完成，严禁将远程 Worker 操作静默落盘至 Server 本机。
- **G3.** `Run` 触发时强校验：`project_id` 对应 Project 存在且所属 Worker 未被 `revoked`；Workflow 引用的每个 `Agent` 若设置了 `pinned_worker_id` 须与该 Worker 一致，且该 Worker 已发现可用对应的 `cli_type`。
- **G4.** 历史 Run 通过快照持久化项目元信息（`runs.project_id` 可空 `ON DELETE SET NULL`），因此只有存在**活跃（非终态）Run 或活跃 `assistant_turn`/项目控制任务**的 Project 不可删除（`409`）；删除 Project 时同时清空关联 `assistant_sessions` 的 `project_id`/`cli_session_id`/`spec_dir`；内置 Worker 及仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 不可删除（`409`）。
- **G5.** 不得接受或回显明文 `api_key`/`apikey`；API 仅回显 `Project` 自身 `repo_path`/`normalized_repo_path` 与 `Worker` 声明的 `allowed_roots`/`work_root`，不得暴露其他宿主机无关路径。

## Design

### Terms（关键术语）

- **Allowed Roots（`allowed_roots`）**：Worker 在注册与心跳时上报的宿主机允许登记为 `Project` 的代码目录根列表（内置本地 Worker 通过 `config.yaml` 的 `worker.allowed_roots` 或环境变量 `FORGEFLOW_ALLOWED_ROOTS` 配置）。
- **Work Root（`work_root`）**：Worker 内部私有工作目录（必填规范绝对路径），专用于存放 `git_worktree` 与 `isolated_copy` 临时工作区，与 `allowed_roots` 隔离。
- **Worker Control Task（`worker_control_tasks`）**：独立于 `worker_tasks` 的高优先级控制任务表（不含冗余 `channel` 列，`channel` 仅作为 `/poll` 请求入参），承载：`fs_resolve_repo`、`fs_list_specs`、`fs_read_spec`、`fs_write_spec`、`git_info`、`git_resolve_base`、`git_diff`、`git_push`、`git_merge`、`git_discard`、`worktree_reset`、`assistant_turn`（完整字段表见 [Spec 002](../specs/002-workflow-execution.md) B14）。
- **Task Lease**：Worker 领取任务时由 Server 签发的 `lease_id` 与过期时间 `lease_expires_at`（默认 90s）；Worker 为每个在途任务起独立后台续租协程每 30s 调用 `/status` 续租（即使主 CLI/Git 子进程阻塞），用于崩溃孤儿自动回收与幂等完成校验。

### Core Model & Flow

```mermaid
flowchart TB
    W["Worker<br/>allowed_roots + work_root + max_concurrency + runtimes"]
    P["Project<br/>worker_id + repo_path + normalized_repo_path + spec_dir + workspace_mode"]
    A["Agent (角色)<br/>cli_type + optional pinned_worker_id + skills + prompt"]
    WF["Workflow (纯流程)<br/>optional default_project_id + steps"]
    R["Run<br/>workflow_id + nullable project_id (+ snapshot) + spec_path + base_branch"]

    W -->|"1:N ON DELETE RESTRICT"| P
    A -. "执行时校验 cli_type 匹配" .-> W
    WF --> R
    P -. "ON DELETE SET NULL + 快照" .-> R
```

1. **数据库模型与外键契约（完整 `ON DELETE` 策略）**：
   - `workers` 表新增：`allowed_roots JSONB NOT NULL DEFAULT '[]'`（由应用层/心跳填充，心跳省略时保留原值）、`max_concurrency INT NOT NULL DEFAULT 4`（范围 `1..64`）。
   - 新增 `projects` 表：`id`、`key` (UNIQUE)、`name`、`description`、`worker_id BIGINT NOT NULL REFERENCES workers(id) ON DELETE RESTRICT`、`repo_path TEXT NOT NULL`、`normalized_repo_path TEXT NOT NULL`（Worker `fs_resolve_repo` 解析后的真实规范路径）、`default_branch TEXT NOT NULL DEFAULT ''`、`spec_dir TEXT NOT NULL DEFAULT 'docs/specs'`、`workspace_mode TEXT NOT NULL DEFAULT 'git_worktree'`、`created_at`、`updated_at`；唯一索引 `UNIQUE (worker_id, normalized_repo_path)`。
   - `agents` 表移除 `binding_mode` 与旧 `worker_id`，新增可空 `pinned_worker_id BIGINT REFERENCES workers(id) ON DELETE RESTRICT`，`cli_type TEXT NOT NULL` 仅允许 `claude` | `codex` | `opencode` | `gemini`。
   - `workflows` 表移除 `worker_id`/`workspace_path`/`workspace_mode`，新增 `default_project_id BIGINT REFERENCES projects(id) ON DELETE SET NULL`。
   - `runs` 表新增：`project_id BIGINT REFERENCES projects(id) ON DELETE SET NULL`、`project_key TEXT NOT NULL`、`project_name TEXT NOT NULL`、`worker_id BIGINT NOT NULL`（快照无 FK）、`repo_path TEXT NOT NULL`、`normalized_repo_path TEXT NOT NULL`（供 `in_place` 局部唯一索引使用）、`workspace_mode TEXT NOT NULL`、`spec_path TEXT NOT NULL DEFAULT ''`、`base_branch TEXT NOT NULL DEFAULT ''`、`triggered_by_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL`、`triggered_by TEXT NOT NULL`。
   - `worker_tasks` 表新增 `lease_id TEXT`、`leased_at TIMESTAMPTZ`、`lease_expires_at TIMESTAMPTZ`（专用于 `step` 通道的 Run 步骤执行）。
   - 新增 `worker_control_tasks` 表：`id`、`worker_id BIGINT NOT NULL`、`kind TEXT NOT NULL`、`payload JSONB NOT NULL`、`status TEXT NOT NULL`、`lease_id TEXT`、`leased_at TIMESTAMPTZ`、`lease_expires_at TIMESTAMPTZ`、`result JSONB`、`error_message TEXT`、`created_at`、`updated_at`（专用于 `control` 通道任务，彻底避免污染 `worker_tasks.run_id NOT NULL`）。

2. **Worker 双通道 Wire 协议、分级超时与租约回收**：
   - **长轮询接口**：`POST /api/v1/workers/:id/poll` 接收 `{ "channel": "step" | "control", "timeout_sec": 10 }`：
     - `channel = "step"`：Server 查询数据库活跃步骤租约数（`status = 'running' AND lease_expires_at > now()`），严格校验 `< worker.max_concurrency` 后再派发，绝不信任 Worker 自报 `active_tasks`。
     - `channel = "control"`：使用两套独立配额（**`max_concurrent_control = 8`** 专用于 `fs_*`/`git_*`/`worktree_reset` 短控制任务，**`max_concurrent_assistant_turn = 2`** 专用于长耗时 `assistant_turn`），且均独立于步骤 `max_concurrency` 槽位，确保长耗时编码任务与 300s 小助手对话彼此互不饿死，也绝不阻塞 Spec 浏览或 Git 操作。
   - **控制任务独立回报接口**：
     - `GET /api/v1/workers/:id/control-tasks/:task_id/status`（后台每 30s 续租 + 感知取消）
     - `POST /api/v1/workers/:id/control-tasks/:task_id/events`（用于 `assistant_turn` 实时事件推送，带单调 `seq`）
     - `POST /api/v1/workers/:id/control-tasks/:task_id/complete`（须携带匹配 `lease_id`，同终态载荷幂等 `200`，冲突或过期 `lease_id` 返回 `409`）
   - **分级超时**：`fs_resolve_repo` / `fs_list_specs` / `fs_read_spec` / `fs_write_spec` / `git_info` / `git_resolve_base` 默认 `15s`；`git_diff` / `git_push` / `git_merge` / `git_discard` / `worktree_reset` 默认 `120s`（可配置）；`assistant_turn` 默认 `300s`（可配置）。
   - **崩溃租约回收**：Server 后台每 15s 扫描一次 `lease_expires_at < now()` 的 `worker_tasks` 与 `worker_control_tasks`，自动标记为 `failed`（`worker lease expired`）并推进对应 Run/控制等待者失败，释放并发槽位。

3. **心跳收缩 `allowed_roots` 与变更 `work_root` 处理策略**：
   - 心跳省略 `allowed_roots` 时保留旧值；显式传入新列表须全部合法（部分非法整体返回 `400` 不部分更新），若移除某根目录，既有越界 `Project` 标为 `in_bounds = false`，后续请求返回 `400` 且在途任务在下次路径复检时失败。
   - 心跳尝试修改 `work_root` 时，若该 Worker 存在活跃未过期租约，拒绝变更并返回 `409`。

### Slicing Plan（增量切片计划）

1. **Slice 1（Worker `allowed_roots`、双通道协议、Lease 租约与服务端并发约束）**：落地 `workers`/`worker_tasks`/`worker_control_tasks` 迁移、内置 Worker `allowed_roots` 配置、Lease 续约与过期回收、双通道 `poll` 与控制任务回报接口。
2. **Slice 2（Project 管理与远程 Spec/Git 代理 — Spec 007）**：落地 `projects` 表、`fs_resolve_repo` 规范路径校验、CRUD API 及 `specs` / `git-info` 代理接口。
3. **Slice 3（Agent 解耦与 Workflow/Run 绑定 — Spec 004 / 001 / 002）**：重构 `agents`、`workflows`、`runs` 快照外键模型，移除 Server 无 Worker 直跑分支。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：`allowed_roots` 含 `/`、`~`、`.`、`..`、空字符串或非目录；`max_concurrency` 不在 `1..64`；`repo_path` 不在 `allowed_roots` 内或非存在目录；`cli_type` 非支持值；`pinned_worker_id` 对应 Worker 未发现该 `cli_type`；触发 Run 缺失有效 `project_id` 或引用的 `${run.spec_path}`。
- **并发与竞态（409）**：同一 `(worker_id, normalized_repo_path)` 重复创建 Project；删除仍有活跃 Run 的 Project；删除仍被 Project / `pinned` Agent / 活跃 Run 引用的 Worker；`complete` 携带过期或不匹配的 `lease_id` 或冲突终态载荷。
- **Worker 离线或超时（503 / 504）**：创建 Project 需解析路径或调用 `specs`/`git-info` 时目标 Worker 离线立即返回 `503`；控制通道超时返回 `504` 并标记该控制任务取消。
- **崩溃与重启恢复**：Server 重启自动取消所有未完成 `worker_control_tasks` 与孤儿 `worker_tasks`；Worker 崩溃后任务租约到期（默认 90s）自动被 Server 回收并置失败，释放槽位。

## Performance

- 面向 ≤10 人团队（3~10 台 Worker、10~30 个 Project、几十个 Agent）：资产列表一次性返回无分页压力；租约回收扫描与 `ClaimNextWorkerTask` 均走 `(worker_id, status)` 索引，毫秒级完成。

## Compatibility & Rollout

- **破坏性变更（无线上存量，直接清理）**：重构 `agents`/`workflows`/`runs` 结构，删除旧 Server 无 Worker 执行分支、旧 `binding_mode`/`custom_clis` 与旧测试；Server 与 Worker 同步升级。

## Security

- Worker 对所有路径采用 `filepath.Clean` + 逐段 `Lstat`/`EvalSymlinks` 与打开文件前 `O_NOFOLLOW` 校验，禁止绕过 `allowed_roots` 或 `work_root`。
- 对 `Agent` 与 `Assistant` 的 `extra_args` 施加封闭危险参数黑名单（按规范化 `--flag=value` 与短参解析，统一封禁 `--dangerously-skip-permissions`、`--dangerously-bypass-approvals-and-sandbox`、`--permission-mode`、`--approval-mode`、`--yolo`、`-y`、`--add-dir`、`--allowed-dirs`、`--sandbox`、`--full-auto`）。
- `GET /projects/:id/specs/*path` 上限 `16 MiB` + `nosniff`/`CSP sandbox`；`POST /projects/:id/specs` 上限 `2 MiB`、仅 `.md`、临时文件 + `rename` 原子落盘。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 要求 `allowed_roots` 必须包含 `work_root` | 少一条校验分支 | 被迫把 Worker 内部临时目录暴露成允许创建 Project 的合法根，违背隔离直觉 |
| 复用 `worker_tasks` 并将 `run_id` 改可空承载控制任务 | 少一张表 | 把无 Run 生命周期的短同步 RPC 与 Run 步骤状态机耦合在同一张表里，索引和约束混乱 |
| 独立 `worker_control_tasks` + `allowed_roots`/`work_root` 职责分离 + 任务 Lease（采纳） | 数据模型清晰、Worker 崩溃可自愈、长短任务互不阻塞 | 增加一张轻量控制任务表，复杂度低且收益高 |

## Open Questions

- 无阻塞性未决问题（已吸收首轮 Review 全部 P0/P1 意见并定稿）。
