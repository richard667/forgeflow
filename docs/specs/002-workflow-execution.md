# Spec: 研发流程执行实例、三节点状态机、事件流与 Git 交付闭环

## Status
Partially implemented (待按 RFC 001/003/004 落地)

## Scope
本 spec 定义 forgeflow 的 `workflows.definition` 基础格式（收敛为 `agent` / `command` / `approval` 三核心节点）、执行实例（`Run`）与节点实例（`StepRun`）状态机、单 Run 可写线性 + 跨 Run 真并行调度、`command` 节点、`approval` 人工审批与带 Git 回滚的定向打回重试、日志/结构化事件/产物查询、统一页码分页、Worker 双通道（`step`/`control`）与任务 Lease 租约协议，以及基于临时集成 Worktree 的 **Git 命名分支交付闭环**（`diff` / `push` / `merge` / `discard`）。

**不定义**：
- Workflow 模板 CRUD、成员认证与健康探针（见 [001-workflow-api.md](001-workflow-api.md)）。
- 统一 CLI `agent` 节点的角色引用、单调权限收紧、Glob `write_paths` 审计、降级与隔离注入契约（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- Project 仓库管理与 Worker 代理 Spec/Git 查询写入（见 [007-project-management.md](007-project-management.md)）。

## Goal
提供精简、确定、零踩踏、可观测且可交付的研发流水线执行内核：跨 Run 支持同一仓库多 Spec 真正并行开发，单 Run 内保证可写步骤严格线性提交与精确重试回滚，并通过临时集成 Worktree 安全收口 Git Diff，杜绝代码丢失与污染用户主工作区。

## Terms
- **Run**：基于某个 Workflow 模板快照与目标 `Project`（快照保存 `project_key`/`project_name`/`repo_path`/`normalized_repo_path` 及可选 `spec_path`）创建的一次不可变执行实例。
- **StepRun**：一次 Run 中单个步骤的执行状态实体，含 `revision`（修订代次，从 `1` 起由 `approval` 的 `retry` 递增）、`attempt`（同一修订下的连续重试次数，从 `1` 起无跳号递增）与 `base_commit`（本步骤开始前 `forgeflow/run-<id>` 的基线提交 SHA）。
- **Writable Step（可写步骤）**：有效 `permission_mode != "readonly"` 的 `agent` 节点以及所有 `command` 节点。
- **Delivery Status（`delivery_status`）**：`git_worktree` 模式下 Run 分支的收口状态：`none` | `pending` | `pushed` | `merged` | `discarded`。
- **Step Event**：步骤执行期间由 Worker 实时上报的结构化观测事件（`thinking` | `tool_call` | `tool_result` | `file_change` | `status`）。

## Invariants
- **I1**: `Run` 一旦进入终态（`succeeded` / `failed` / `cancelled`），任何并发步骤回调、迟到日志/事件上报或重复取消均不得覆盖其终态或将已完成 Run 改回活跃状态。
- **I2**: `in_place` 模式下，同一 `(worker_id, normalized_repo_path)` 在任意时刻至多存在一个非终态 `in_place` `Run` 且与该仓库在途 `assistant_turn` 双向互斥（冲突返回 `409`）。
- **I3**: `git_worktree` 模式下，每次 Run 独占命名分支 `forgeflow/run-<id>` 并支持同一 Project 跨 Run 并行开发多份 Spec；单 Run 内所有可写步骤拓扑线性串行，严禁 `git add -A`（仅提交审计通过的本步变更路径）；未提交或更新的 `spec_path` 仅同步该单文件并打初始 Commit；即使临时 Worktree 目录被清理或 Worker 重启，已提交的 Commit 绝不静默丢失（仅在显式 `discard` 时删除分支）；目标目录非合法 Git 仓库或 `base_branch` 不存在时必须明确失败，严禁静默降级为 `isolated_copy`。
- **I4**: Server 重启时自动将孤儿 `running` Run/步骤标为 `failed` 并取消遗留 `worker_tasks`/`worker_control_tasks`；Worker 崩溃后任务租约（`lease_expires_at`）到期由 Server 自动回收标失败并释放并发槽位，绝不永久卡在 `running`。
- **I5**: Worker 产物发布到按次隔离目录 `run-<id>/task-<tid>-att-<n>/`，在 DB 事务提交成功后才切换可见指针；失败尝试不得污染后续重试，且隔离模式读取产物绝不回退源仓库陈旧同名文件。

## Behavior

### 一、基础定义格式与静态预检

- **B1**: 合法的可执行 `workflows.definition` 为 JSON 对象，包含顶层字段：
  - `schema_version`（可选，默认 `"v1"`）：定义格式版本标识。
  - `params`（可选，object）：运行入参默认值映射，触发 Run 时传入的 `params` 覆盖同名默认值。
  - `steps`（必填，非空数组，上限 `100`）：步骤列表，每个步骤包含 `key`（工作流内唯一合法标识符）、`name`、`type`（**仅允许 `agent` | `command` | `approval`**）、可选 `depends_on`（`[]string`）、`timeout_sec`（正整数）、`retry`（`{ "limit": int, "interval_sec": int }`）、`outputs`（合法输出键映射）以及节点专属配置 `with`（object）。
  - `outputs`（可选，object）：整条工作流最终导出的结果引用映射。
- **B2**: 静态定义与 DAG 预检在**将模板更新为 `active`（发布）时**以及**触发 Run 时**执行：
  - `steps` 非空且不超过 100、`key` 唯一合法、`type` 仅限 `agent`/`command`/`approval`、禁止顶层 `models`/`workspace`、所有 `depends_on` 存在且有向图无环；
  - **单 Run 可写线性约束**：任意两个可写步骤（有效 `permission_mode != "readonly"` 的 `agent` 或任意 `command`）之间必须在 DAG 中存在祖先/后代顺序，禁止同一 Run 内并发执行多个可写步骤；允许多个 `readonly` 节点并行（若声明归档 `output_file`，并行 `readonly` 节点的 `output_file` 路径不得重复）；
  - 变量引用仅允许 `${run.spec_path}`、`${run.branch}`（`git_worktree` 模式为 `forgeflow/run-<id>`，其余模式为 `""`）、`${params.<k>}` 与 `${steps.<step_key>.outputs.<k>}`（步骤内仅可引用前置上游已声明的输出键，顶层 `outputs` 须指向已存在步骤及已声明输出键）；
  - `approval` 节点若配置 `with.on_reject_retry`（`{ "target_step_key": "...", "max_retries": int }`，`max_retries` 默认 `3` 允许范围 `1..10`），`target_step_key` 必须指向该 `approval` 节点的上游祖先 `agent` 节点；
  - 所有声明的工作区路径禁止绝对路径或 `..` 路径穿越。
- **B3**: 统一的 `outputs` 提取声明规则适用于所有节点类型，每条输出映射为 `{ "from": "file" | "json" | "builtin", "path": "..." }`：
  - `from = "file"`：`path` 为相对路径，节点结束时校验文件存在并发布规范相对路径。
  - `from = "json"`：`path` 为 JSONPath（如 `$.approved`），从节点结构化 JSON 结果提取。
  - `from = "builtin"`：`path` 为节点内置元信息字段名（如 `exit_code`、`changed_files`、`commit_sha`）。

### 二、Run 触发、状态机与调度

- **B4**: `POST /api/v1/workflows/:id/runs`（需 Bearer JWT）对 `active` 状态模板创建执行实例：
  - 请求体字段：`project_id`（可选，省略时回退 `workflow.default_project_id`，两者均空返回 `400`）、可选 `spec_path`（须为位于 `Project.spec_dir` 内的相对 `.md` 路径，禁止 `..`/绝对路径/符号链接；若模板引用 `${run.spec_path}` 则必填）、可选 `base_branch`（合法 Git ref 且禁 `-` 开头；`git_worktree` 模式下解析顺序为 `Run.base_branch -> Project.default_branch -> 400`）、可选 `workspace_mode`（`git_worktree` | `isolated_copy` | `in_place`）、可选 `trigger_type`（`manual` | `webhook` | `schedule`，默认 `"manual"`）、可选 `params`（默认 `{}`）、可选 `expected_version`（不匹配返回 `409`）。
  - 触发前校验：所有 `${params.<k>}` 已提供；目标 `Project` 存在、其 `repo_path` 仍在所属 Worker 的 `allowed_roots` 内且 Worker 未 `revoked`；所有引用 Agent 满足目标 Worker 的 `cli_type` 与可选 `pinned_worker_id` 约束；若为 `in_place` 模式，校验同一 `(worker_id, normalized_repo_path)` 无活跃 `in_place` Run 且无在途 `assistant_turn`（否则 `409`）；若为 `git_worktree` 模式，通过 Worker 校验目标目录为合法 Git 仓库并解析锁定 `base_commit`（Worker 离线返回 `503`，非 Git 仓或 `base_branch` 不存在返回 `400`）。
  - 校验通过后锁定模板快照、`Project` 不可变快照（`project_key`/`project_name`/`repo_path`/`normalized_repo_path`/`worker_id`）与 `Agent` 快照，记录触发人 `triggered_by_user_id` 与不可变 `triggered_by` 用户名，初始状态 `pending`、`delivery_status = "none"`，返回 HTTP `201` 及 Run DTO。
- **B5**: 状态枚举与合法转移：
  - `Run` 状态：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`cancelled`。状态转移遵循 `pending -> running -> (waiting_approval -> running)* -> succeeded | failed | cancelled`，终态不可逆转。
  - `StepRun` 状态：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`skipped`、`cancelled`。
  - **并发分支等待态规则**：只要仍有任意步骤处于 `running` 或就绪状态，`Run` 保持 `running`；仅当无 `running` 或就绪步骤、且存在 `waiting_approval` 步骤时，`Run` 切入 `waiting_approval`。
  - **重启与恢复**：Server 重启时滞留 `running` 的孤儿步骤与 Run 在事务内标为 `failed` 并取消遗留任务；`waiting_approval` 节点保持原状态可继续恢复，且已 `succeeded` 的上游节点不得重复执行；此前提交至 `forgeflow/run-<id>` 的 Commit 保持完好。
- **B6**: DAG 并行调度与汇聚：当某节点全部 `depends_on` 节点均 `succeeded` 时就绪，多个就绪的 `readonly` 节点可并行派发；任意节点重试耗尽仍 `failed` 或被 `cancelled` 时，其未开始的下游节点标记为 `skipped`，待在途节点结束后 `Run` 归于 `failed` 或 `cancelled`；全部节点成功终结时渲染并汇总顶层 `outputs` 后置为 `succeeded`。

### 三、观测查询（详情、日志、结构化事件、产物）

- **B7**: `GET /api/v1/runs/:id`（需 Bearer JWT）返回 HTTP `200` 及完整 `Run` 详情，包含 `status`、`workflow_id`、`workflow_version`、`project_id`（可空）、`project_key`、`project_name`、`spec_path`、`workspace_mode`、`branch_name`、`base_branch`、`base_commit`、`head_commit`、`delivery_status`、`diff_stat`、`triggered_by`、`params`、`outputs`、`started_at`、`finished_at` 及所有 `steps`（含 `step_key`、`type`、`status`、`revision`、`attempt`、`base_commit`、`commit_sha`、`exit_code`、`outputs`、`error_message`、`show_git_diff`、`review_files`、`approved_by`、`approval_comment`、`started_at`、`finished_at`）。
- **B8**: 过程日志与结构化事件查询（需 Bearer JWT）：
  - `GET /api/v1/runs/:id/steps/:step_key/logs` 返回该步骤 `stdout`/`stderr` 与产物路径列表，支持按 `revision`、`attempt` 查询独立历史日志。
  - `GET /api/v1/runs/:id/steps/:step_key/events` 按 `seq` 正序返回该步骤的结构化事件数组 `items`（每条含 `seq`、`event_type`、`payload`、`created_at`，空为 `[]`），支持 `?revision=<r>&attempt=<a>&after_seq=<n>` 增量拉取。
- **B9**: `GET /api/v1/runs/:id/artifacts/*path`（需 Bearer JWT）读取该 Run 已生效的归档产物并返回 HTTP `200`、对应 `Content-Type` 与安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Content-Disposition: attachment`）；单文件上限 `16 MiB`（超限返回 `413` / `100413`）；隔离模式严禁回退源仓库同名文件；非法路径或 `..` 返回 `400`，不存在返回 `404`。

### 四、`command`、`approval`（含 Git 回滚重试）、`cancel` 与分页列表

- **B10**: `type = "command"` 节点在目标 Project 所属 Worker 的工作目录中执行 `with.cmd`（支持注入 `with.env`，且在单 Run 内与其他可写步骤线性串行），捕获 `stdout`/`stderr` 与 `exit_code`。退出码为 `0` 且声明的 `from = "file"` 产物均存在时置为 `succeeded`；非 `0` 或超时时按 `retry` 连续 `attempt` 重试，耗尽后置为 `failed`。
- **B11**: `type = "approval"` 人工审批门禁与带 Git 回滚的定向打回重试：
  - 支持配置 `with.message`、`with.review_files`、`with.show_git_diff`（bool，**默认 `true`**）及 `with.on_reject_retry`（`{ "target_step_key": "...", "max_retries": 3 }`）。
  - 调用 `POST /api/v1/runs/:id/steps/:step_key/approve`（需 Bearer JWT，必填 `decision` ∈ `{ "approve", "reject", "retry" }`，可选 `comment`），在 Run 行锁事务内记录 `approved_by_user_id`、`approved_by` 与 `approval_comment`：
    - `decision = "approve"`：按 B3 提取并发布 `outputs`，节点置为 `succeeded` 并恢复调度下游；
    - `decision = "reject"`：节点置为 `failed` 并跳过下游、结束 `Run`；
    - `decision = "retry"`：要求配置了 `on_reject_retry`、提供非空 `comment`，且在事务内重新读取目标步骤当前 `revision` 校验 **`(revision - 1) < max_retries`**（超限返回 `409`）；事务内递增 `target_step_key` 及其全部依赖下游（含本审批节点）的 `revision`，重置这些步骤状态为 `pending` 并**清空其当前 `outputs`/`commit_sha`/`error_message`/`approved_by`/`approval_comment`**（历史 `step_attempts`/`logs`/`events` 保留可查）、取消被重置下游的旧修订在途任务、将 `comment` 存为新一轮修订反馈；若目标步骤为可写步骤且 `workspace_mode = "git_worktree"`，将 `forgeflow/run-<id>` 分支线性回退至 `target_step.base_commit` 并同步更新 `head_commit` 与 `delivery_status`（回到 `base_commit` 则置 `none`，否则维持 `pending`），再恢复 `Run` 为 `running`。
- **B12**: `POST /api/v1/runs/:id/cancel`（需 Bearer JWT）取消处于 `pending`、`running` 或 `waiting_approval` 的执行实例：立即中止所有在途 Worker 子进程，将 `Run` 与未完成节点置为 `cancelled`，已记录日志、事件、产物与已提交的 Git 分支 Commit 保留可读；并发多次取消仅首次返回 `200`，其余严格返回 `409`（`100409`）。
- **B13**: `GET /api/v1/runs`（需 Bearer JWT）支持可选过滤 `workflow_id`、`project_id`、`spec_path`、`status`、`triggered_by` 与统一服务端页码分页（`page` 正整数默认 `1`、`page_size` 正整数默认 `20` 范围 `1..100`），按 `(created_at DESC, id DESC)` 返回 `{ "items": [...], "total": <int>, "page": <int>, "page_size": <int> }`（空为 `[]`，使用 Project 快照名即使原 Project 已删除仍可正常展示）。

### 五、Worker 双通道与租约协议、Git Worktree 命名分支交付闭环

- **B14**: 全部 Run 与仓库控制操作统一通过 Worker 双通道长轮询协议执行（均需 Worker 凭证鉴权）：
  - `POST /api/v1/workers/:id/poll` 接收 `{ "channel": "step" | "control", "timeout_sec": 10 }`：
    - `channel = "step"` 领取 `worker_tasks`（Run 步骤任务），由 Server 依据数据库当前未过期活跃租约数严格校验 `< worker.max_concurrency` 后签发唯一 `lease_id` 与 `lease_expires_at`（默认 90s）；
    - `channel = "control"` 领取 `worker_control_tasks`（`fs_resolve_repo`、`fs_list_specs`、`fs_read_spec`、`fs_write_spec`、`git_info`、`git_diff`、`git_push`、`git_merge`、`git_discard`、`assistant_turn`），使用独立控制并发配额，绝不被长耗时步骤任务阻塞。
  - 步骤任务回报接口：
    - `POST /api/v1/workers/:id/tasks/:task_id/logs`（单批上限 `512 KiB`，Worker 侧总保留日志缓存上限 `8 MiB` 超出截断标记；终态任务返回 `409`）；
    - `POST /api/v1/workers/:id/tasks/:task_id/events`（单次上限 `1 MiB`，单条 `payload` 截断 `4 KiB`；终态任务返回 `409`）；
    - `GET /api/v1/workers/:id/tasks/:task_id/status`（返回任务状态用于感知取消，同时续租 `lease_expires_at`）；
    - `POST /api/v1/workers/:id/tasks/:task_id/complete`：必填 `status`（`"succeeded"` | `"failed"` | `"cancelled"`）与 `lease_id`；其余字段均为可选（`exit_code`、`stdout`、`stderr`、`output_text`、`output_json`、`changed_files`、`commit_sha`、`diff_stat`、`diff_patch`、`error_message`、`artifacts`）；校验 `lease_id` 匹配、`artifacts` 相对路径安全无冲突、`exit_code != 0` 绝不标成功；产物落盘至按次独立目录并在 DB 行锁 CAS 提交后切换生效指针；相同终态载荷幂等返回 `200`，冲突载荷或过期不匹配 `lease_id` 返回 `409`。
  - 控制任务独立回报接口：
    - `GET /api/v1/workers/:id/control-tasks/:task_id/status`（续租 + 取消信号）；
    - `POST /api/v1/workers/:id/control-tasks/:task_id/events`（用于 `assistant_turn` 实时事件流）；
    - `POST /api/v1/workers/:id/control-tasks/:task_id/complete`（必填 `status`、`lease_id`，可选 `result`、`error_message`）。
  - 租约过期回收：Worker 崩溃导致 `lease_expires_at` 到期时，Server 后台自动回收并置任务与步骤/控制请求为 `failed`，释放并发槽位。
- **B15**: 工作目录并发策略与 **Git Worktree 交付闭环**：
  - `in_place`：同一 `(worker_id, normalized_repo_path)` 与其他 `in_place` Run 及 `assistant_turn` 强互斥（`409`）；
  - `isolated_copy`：允许并发触发，每次 Run 独立复制工作目录；
  - `git_worktree`（默认）：
    - **跨 Run 真并行与幂等恢复**：支持同一 Project 并发触发多条不同 Spec 的 Run；Worker 内部对同一 `repo_path` 的 `.git` 元数据操作（`worktree add/remove`、`merge`）加短互斥锁防 `index.lock`；首次启动从锁定的 `base_commit` 创建 `forgeflow/run-<id>` 分支与 Worktree，若 `spec_path` 在源工作区未提交或更新则仅同步该单文件（校验普通文件非软链）并提交 `forgeflow(run-<id>): include spec <spec_path>`（有任意领先于 `base_commit` 的 Commit 即置 `delivery_status = "pending"`）；`waiting_approval` 恢复或 Worker 重启时若分支已存在且 HEAD 与 DB `head_commit` 一致则幂等 attach 该分支，不一致则明确失败；活跃/待审批 Run 不参与闲置 Worktree 回收。
    - **精准提交**：每个可写步骤通过审计后仅执行 `git add -- <audited paths>` 提交 Commit（严禁 `git add -A`），更新 `head_commit`、`diff_stat`、`diff_patch`（落库摘要上限 `2 MiB`）并置 `delivery_status = "pending"`。
    - **临时集成 Worktree 交付接口**（均需 Bearer JWT，在 Run 行锁下串行化，经目标 Worker 控制通道执行，默认超时 `120s`）：
      - `GET /api/v1/runs/:id/diff`：允许在已建分支且 `delivery_status != "discarded"` 的任意 Run 上调用，通过 `git_diff` 控制任务获取 `base_commit..head_commit`（含同步的 spec 文件，上限 `16 MiB`，超限返回 `413` 但仍返回 `diff_stat`）。
      - `POST /api/v1/runs/:id/git/push`（仅终态 Run 且 `delivery_status` ∈ `{ "pending", "pushed", "merged" }`；`none` 返回 `400`，`discarded` 返回 `409`）：可选 `{ "remote": "origin", "force": false }`（`remote` 须匹配 `^[A-Za-z0-9._-]+$` 且禁 `-` 开头；`force: true` 使用 `--force-with-lease`），推送 `forgeflow/run-<id>`，成功置 `pushed`（原 `merged` 保持 `merged`），重复推送幂等 `200`。
      - `POST /api/v1/runs/:id/git/merge`（仅 `succeeded` Run 且 `delivery_status` ∈ `{ "pending", "pushed", "merged" }`；`none` 返回 `400`，`discarded` 或非 `succeeded` 返回 `409`）：可选 `{ "target_branch": "<默认 Project.default_branch>", "strategy": "merge" | "ff_only", "replace_identical_untracked": false }`（禁止 `target_branch == branch_name`）；Worker 在临时集成 Worktree 执行合并，严禁隐式 `checkout` 用户主工作区：
        - 合并冲突 → 临时 Worktree 内 `git merge --abort` 并清理 → 返回 `409` `{ "reason": "merge_conflict", "conflicted_files": [...] }`；
        - `ff_only` 目标分支已分叉 → 返回 `409` `{ "reason": "not_fast_forward" }`；
        - 合并成功产出 `<new_sha>`：若 `target_branch` 未被主工作区检出则 `git update-ref` CAS 更新；若已被主工作区检出，则先检主工作区状态——有修改改动返回 `409` `{ "reason": "worktree_dirty", "blocking_files": [...] }`，有同名 untracked 文件（如未提交 Spec）默认返回 `409` `{ "reason": "untracked_blocking_files", "blocking_files": [...] }`（仅当显式 `replace_identical_untracked: true` 且字节内容与目标树完全一致时先备份再快进），干净则 `git merge --ff-only <new_sha>`；成功置 `merged`（同目标重复合并幂等 `200`）。
      - `POST /api/v1/runs/:id/git/discard`（仅终态 Run；活跃 Run 返回 `409`）：清理 Worktree 与本地分支 `forgeflow/run-<id>`，置 `discarded`（已 `discarded` 幂等 `200`）。

## Errors

### 校验与入参错误（Validation）
- **E1**: 触发 `draft`/`archived` 模板、未提供有效 `project_id`、Project 的 `repo_path` 已越出 Worker `allowed_roots`、目标 Worker 已 `revoked`、`spec_path` 非法（绝对路径/`..`/非 `.md`/符号链接/不在 `Project.spec_dir` 内）或缺失引用的 `${run.spec_path}`、缺失 `${params.<k>}`、`git_worktree` 模式下 `base_branch` 与 `Project.default_branch` 均空或目标非 Git 仓库/分支不存在、非法 `trigger_type`/`workspace_mode`/`base_branch`/`target_branch`/`remote`（含 `-` 开头或 `target_branch == branch_name`）、分页参数 `page <= 0`/`page_size` 不在 `1..100`、或对非 `git_worktree` / `delivery_status = "none"` 的 Run 调用 `git/push|merge` 时，返回 HTTP `400` 及业务错误码 `100400`。
- **E2**: 发布或触发发现非法 `definition`（含已移除的 `chat`/`harness` 节点或顶层 `models`/`workspace`、空 `steps` 或超 100 步、环依赖、单 Run 内并行可写步骤、并行 `readonly` 重名 `output_file`、非法变量引用、非法 `on_reject_retry.target_step_key`、路径穿越）、审批请求缺或非法 `decision`（或 `retry` 缺非空 `comment`/未配 `on_reject_retry`）、或 Worker 上报缺失/非法 `status` 或非法/路径冲突的 `artifacts` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E3**: 未携带有效 Bearer JWT 或 Worker 使用无效/已吊销凭证返回 HTTP `401`（`100401`）；Workflow / Run / Step / Artifact 不存在返回 HTTP `404`（`100404`）；读取产物或实时 `git_diff` 超 `16 MiB` 返回 HTTP `413`（`100413`）。
- **E4**: 对终态 Run 审批或取消、对非 `waiting_approval` 步骤审批、`approval retry` 达 `(revision - 1) >= max_retries`、触发 Run `expected_version` 不匹配、`in_place` 与其他 `in_place` Run 或 `assistant_turn` 冲突、向已终态任务迟到上报日志/事件、不匹配 `lease_id` 或冲突终态载荷、对 `discarded` Run 执行 `diff`/`push`/`merge`、对活跃或非 `succeeded` Run 调用 `git/merge`、`git/merge` 遇冲突或脏工作区/未跟踪阻挡文件（带结构化 `reason`）时，返回 HTTP `409` 及业务错误码 `100409`。
- **E5**: `command` 节点超时、非零退出或缺失声明产物，或 Worker 崩溃导致任务租约过期，或恢复 `git_worktree` 时本地分支 HEAD 与 DB `head_commit` 不一致时，记录脱敏错误并置步骤与对应 Run 为 `failed`。
- **E6**: 触发 `git_worktree` Run 需解析 `base_commit` 或执行 `diff`/`git/push`/`git/merge`/`git/discard` 时，目标 Worker 处于 `offline` 返回 HTTP `503`（`100503`），控制任务超时返回 HTTP `504`（`100504`，提示通过 `GET /runs/:id` 与 `/diff` 核实结果），远端 Git 推拒或鉴权失败返回 HTTP `502`（`100502`）并脱敏错误摘要。

### 明确不支持 / Must Not
- 不再支持 `chat`/`harness` 节点、`waiting_input` 状态、`definition.models`、`push_back` 及单 Run 内并行可写步骤。
- 严禁使用 `git add -A` 提交；严禁隐式 `git checkout` 或静默覆盖用户主工作区的脏文件与未跟踪文件。
- `git_worktree` 失败时严禁静默降级为 `isolated_copy`；严禁自动删除未显式 `discard` 的 `forgeflow/run-<id>` 分支。

## Examples
触发基于 Project 与 Spec 的 Run（`POST /api/v1/workflows/1/runs`）：
```json
{
  "project_id": 1,
  "spec_path": "docs/specs/007-project-management.md",
  "base_branch": "main",
  "workspace_mode": "git_worktree",
  "expected_version": 2,
  "params": {
    "test_target": "./service/project"
  }
}
```

人工审批并打回重跑上游步骤（`POST /api/v1/runs/101/steps/approve_plans/approve`）：
```json
{
  "decision": "retry",
  "comment": "开发方案缺少 Worker offline 返回 503 的处理边界，请补充后重新提交。"
}
```

## Conformance
- [workflow_execution_test.go](../../conformance/spec002_workflow_execution/workflow_execution_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 003: Workflow 三节点收敛、线性可写编排、事件流与 Git Worktree 交付闭环](../rfcs/003-workflow-simplification-and-git-delivery.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [004-agent-management.md](004-agent-management.md)
  - [007-project-management.md](007-project-management.md)
