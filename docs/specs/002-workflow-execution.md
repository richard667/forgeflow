# Spec: 个人研发流程执行实例、三节点状态机、事件流与 PR/MR 交付闭环

## Status
Partially implemented (待按 RFC 005 落地)

## Scope
本 spec 定义 forgeflow 的 `workflows.definition` 基础格式（收敛为 `agent` / `command` / `approval` 三核心节点）、**按触发成员隔离（`triggered_by_user_id`）**的执行实例（`Run`）与节点实例（`StepRun`）状态机、单一 **`git_worktree`** 模式下单 Run 可写线性 + 跨 Run 真并行调度、`command` 节点、`approval` 人工审批与带 Git 回滚的定向打回重试、日志/结构化事件/产物查询、统一页码分页、Worker 双通道（`step`/`control`）与零落盘 `git_auth` 租约协议，以及 **Git 命名分支推送与平台确定性一键创建 GitHub PR / GitLab MR** 交付闭环（`diff` / `push` / `pr-draft` / `pr` / `discard`）。

**不定义**：
- 个人 Workflow 模板 CRUD、成员认证与健康探针（见 [001-workflow-api.md](001-workflow-api.md)）。
- 统一 CLI `agent` 节点的角色引用、单调权限收紧、Glob `write_paths` 审计、降级与隔离注入契约（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- 个人 Git 凭据与托管 Project 仓库克隆/同步及 Spec 访问（见 [007-project-management.md](007-project-management.md)）。

## Goal
提供精简、确定、零踩踏、可观测且端到端可交付的个人研发流水线执行内核：全量统一 `git_worktree` 支持同一托管仓库多 Spec 真并行开发，单 Run 内保证可写步骤严格线性提交与精确重试回滚，并在人工验收后由平台确定性完成分支推送与 GitHub PR / GitLab MR 创建。

## Terms
- **Run**：归属当前触发用户（`triggered_by_user_id`）的不可变执行实例，锁定个人 Workflow 模板快照与目标托管 `Project` 快照（含 `project_key`、`project_name`、`repo_url`、`repo_host`、`repo_full_name`、`sub_path`、`normalized_repo_path`、`worker_id` 及可选 `spec_path`）。
- **StepRun**：一次 Run 中单个步骤的执行状态实体，含 `revision`（修订代次，从 `1` 起由 `approval` 的 `retry` 递增）、`attempt`（同一修订下的连续重试次数，新修订归零并从 `1` 起无跳号递增）与 `base_commit`（所有步骤开始前均记录并随新修订/重试更新的 `forgeflow/run-<id>` 基线提交 SHA）。
- **Writable Step（可写步骤）**：有效 `permission_mode != "readonly"` 的 `agent` 节点以及所有 `command` 节点。
- **Delivery Status（`delivery_status`）**：Run 命名分支的交付收口状态：`none` | `pending` | `pushed` | `pr_opened` | `discarded`。
- **Step Event**：步骤执行期间由 Worker 实时上报的结构化观测事件（`thinking` | `tool_call` | `tool_result` | `file_change` | `status`）。

## Invariants
- **I1**: `Run` 按触发用户（`triggered_by_user_id`）强隔离，所有 Run 详情、列表、日志、事件、产物、审批、取消与 Git 交付接口均仅允许本人访问，不存在或属于他人的 Run **统一返回 `404`（`100404`）防枚举**；`Run` 一旦进入终态（`succeeded` / `failed` / `cancelled`），任何并发步骤回调、迟到日志/事件上报或重复取消均不得覆盖其终态或将已完成 Run 改回活跃状态。
- **I2**: 所有 Run 统一运行在 **`git_worktree`** 模式（不再支持 `workspace_mode`、`isolated_copy` 与 `in_place`）；所有需要远端访问的 Git 控制任务（`git_clone`/`git_sync`/`git_resolve_base`/`git_push`）均采用**瞬态内存 `git_auth`**——严禁将明文 PAT 落盘至 `worker_control_tasks.payload`、`.git/config`、日志或暴露给 CLI Agent / Command 子进程。
- **I3**: 每次 Run 独占命名分支 `forgeflow/run-<id>` 并支持同一 Project 跨 Run 并行开发多份 Spec；触发前自动 `git fetch --prune origin` 锁定最新 `origin/<base_branch>` 基线；单 Run 内所有可写步骤拓扑线性串行，严禁 `git add -A`（仅提交审计通过的本步变更路径）；未提交或更新的 `spec_path` 仅同步该单文件并打初始 Commit；即使临时 Worktree 目录被清理或 Worker 重启，已提交的 Commit 绝不静默丢失（仅在显式 `discard` 时删除分支）。
- **I4**: Server 重启时自动将孤儿 `running` Run/步骤标为 `failed` 并取消遗留 `worker_tasks`/`worker_control_tasks`；Worker 崩溃后任务租约（`lease_expires_at`）到期由 Server 自动回收标失败并释放并发槽位，绝不永久卡在 `running`。
- **I5**: Worker 产物发布到按次隔离目录 `run-<id>/task-<tid>-att-<n>/`，在 DB 事务提交成功后才切换可见指针；失败尝试不得污染后续重试，且读取产物绝不回退源仓库陈旧同名文件。

## Behavior

### 一、基础定义格式与静态预检

- **B1**: 合法的可执行 `workflows.definition` 为 JSON 对象，包含顶层字段：
  - `schema_version`（可选，默认 `"v1"`）：定义格式版本标识。
  - `params`（可选，object）：运行入参默认值映射，触发 Run 时传入的 `params` 覆盖同名默认值。
  - `steps`（必填，非空数组，上限 `100`）：步骤列表，每个步骤包含 `key`（工作流内唯一合法标识符）、`name`、`type`（**仅允许 `agent` | `command` | `approval`**）、可选 `depends_on`（`[]string`）、`timeout_sec`（正整数）、`retry`（`{ "limit": int, "interval_sec": int }`）、`outputs`（合法输出键映射）以及节点专属配置 `with`（object）。
  - `outputs`（可选，object）：整条工作流最终导出的结果引用映射。
- **B2**: 静态定义与 DAG 预检在**将个人模板更新为 `active`（发布）时**以及**触发 Run 时**执行：
  - `steps` 非空且不超过 100、`key` 唯一合法、`type` 仅限 `agent`/`command`/`approval`、禁止顶层 `models`/`workspace`、所有 `depends_on` 存在且有向图无环；
  - **单 Run 严格隔离约束**：任何可写步骤（有效 `permission_mode != "readonly"` 的 `agent` 或任意 `command`）必须与 DAG 中**所有其他步骤（包括 `readonly` 步骤）**存在明确祖先/后代顺序，严禁可写步骤与任何其他步骤并发；仅允许纯 `readonly` 节点之间并行（每个并行 `readonly` 节点在独立的临时只读 detached Worktree 中隔离运行，且声明的归档 `output_file` 路径不得重复）；
  - 变量引用仅允许 `${run.spec_path}`、`${run.branch}`（固定为 `forgeflow/run-<id>`）、`${params.<k>}` 与 `${steps.<step_key>.outputs.<k>}`（步骤内仅可引用前置上游已声明的输出键，顶层 `outputs` 须指向已存在步骤及已声明输出键）；
  - `approval` 节点若配置 `with.on_reject_retry`（`{ "target_step_key": "...", "max_retries": int }`，`max_retries` 默认 `3` 允许范围 `1..10`），`target_step_key` 必须指向该 `approval` 节点的上游祖先 `agent` 节点；
  - 所有声明的工作区路径禁止绝对路径或 `..` 路径穿越。
- **B3**: 统一的 `outputs` 提取声明规则适用于所有节点类型，每条输出映射为 `{ "from": "file" | "json" | "builtin", "path": "..." }`：
  - `from = "file"`：`path` 为相对有效项目根路径，节点结束时校验文件存在并发布规范相对路径。
  - `from = "json"`：`path` 为 JSONPath（如 `$.approved`），从节点结构化 JSON 结果提取。
  - `from = "builtin"`：`path` 为节点内置元信息字段名（如 `exit_code`、`changed_files`、`commit_sha`）。

### 二、Run 触发、状态机与调度

- **B4**: `POST /api/v1/workflows/:id/runs`（需 Bearer JWT，仅可触发本人名下 `active` 模板，他人模板返回 `404`）创建归属当前用户的执行实例：
  - 请求体字段：`project_id`（可选，省略时回退本人模板的 `default_project_id`，两者均空或不属于本人返回 `400`）、可选 `spec_path`（须为位于 `Project.spec_dir` 内的相对 `.md` 路径，禁止 `..`/绝对路径/符号链接；若模板引用 `${run.spec_path}` 则必填）、可选 `base_branch`（合法 Git ref 且禁 `-` 开头；解析顺序为 `Run.base_branch -> Project.default_branch -> 400`）、可选 `trigger_type`（`manual` | `webhook` | `schedule`，默认 `"manual"`）、可选 `params`（默认 `{}`）、可选 `expected_version`（不匹配返回 `409`）；**不再接受已移除的 `workspace_mode` 字段（传入返回 `400`）**。
  - 触发前校验：所有 `${params.<k>}` 已提供；目标 `Project` 归属本人且处于 **`clone_status == "ready"`**（非 `ready` 返回 `409`）、目标本人 Worker 在线未 `revoked`；所有引用 Agent 归属本人且满足目标 Worker 的 `cli_type` 与可选 `pinned_worker_id` 约束；随后经控制任务 `git_resolve_base` 通过目标 Worker 自动执行 **`git fetch --prune origin`**（按 `repo_host` 自动匹配本人 PAT，公开库无 PAT 允许匿名）并解析锁定 `origin/<base_branch>`（或本地同名分支）的 `base_commit`（Worker 离线返回 `503`，分支不存在返回 `400`，远端鉴权/网络失败返回 `502`）。
  - 校验通过后锁定模板快照、`Project` 不可变快照（`project_key`、`project_name`、`repo_url`、`repo_host`、`repo_full_name`、`sub_path`、`normalized_repo_path`、`worker_id`）与本人 `Agent` 快照，记录触发人 `triggered_by_user_id` 与不可变 `triggered_by` 用户名，初始状态 `pending`、`delivery_status = "none"`，返回 HTTP `201` 及 Run DTO。
- **B5**: 状态枚举与合法转移：
  - `Run` 状态：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`cancelled`。状态转移遵循 `pending -> running -> (waiting_approval -> running)* -> succeeded | failed | cancelled`，终态不可逆转。
  - `StepRun` 状态：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`skipped`、`cancelled`。
  - **并发分支等待态规则**：只要仍有任意步骤处于 `running` 或就绪状态，`Run` 保持 `running`；仅当无 `running` 或就绪步骤、且存在 `waiting_approval` 步骤时，`Run` 切入 `waiting_approval`。
  - **重启与恢复**：Server 重启时滞留 `running` 的孤儿步骤与 Run 在事务内标为 `failed` 并取消遗留任务；`waiting_approval` 节点保持原状态可继续恢复，且已 `succeeded` 的上游节点不得重复执行；此前提交至 `forgeflow/run-<id>` 的 Commit 保持完好。
- **B6**: DAG 并行调度与汇聚：当某节点全部 `depends_on` 节点均 `succeeded` 时就绪，多个就绪的 `readonly` 节点可并行派发；任意节点重试耗尽仍 `failed` 或被 `cancelled` 时，其未开始的下游节点标记为 `skipped`，待在途节点结束后 `Run` 归于 `failed` 或 `cancelled`；全部节点成功终结时渲染并汇总顶层 `outputs` 后置为 `succeeded`。

### 三、个人观测查询（详情、日志、结构化事件、产物）

- **B7**: `GET /api/v1/runs/:id`（需 Bearer JWT，仅本人可读，属他人 Run 按 E3 返回 `404`）返回 HTTP `200` 及完整 `Run` 详情，包含 `status`、`workflow_id`、`workflow_version`、`project_id`（可空）、`project_key`、`project_name`、`repo_url`、`repo_host`、`repo_full_name`、`sub_path`、`spec_path`、`branch_name`、`base_branch`、`base_commit`、`head_commit`、`delivery_status`、`pr_url`、`pr_number`、`pr_target_branch`、`pr_created_at`、`diff_stat`、`triggered_by_user_id`、`triggered_by`、`params`、`outputs`、`started_at`、`finished_at` 及所有 `steps`（含 `step_key`、`type`、`status`、`revision`、`attempt`、`base_commit`、`commit_sha`、`exit_code`、`outputs`、`error_message`、`show_git_diff`、`review_files`、`approved_by_user_id`、`approved_by`、`approval_comment`、`started_at`、`finished_at`）。
- **B8**: 过程日志与结构化事件查询（需 Bearer JWT，仅本人可读）：
  - `GET /api/v1/runs/:id/steps/:step_key/logs` 返回该步骤 `stdout`/`stderr` 与产物路径列表，支持按 `revision`、`attempt` 查询独立历史日志。
  - `GET /api/v1/runs/:id/steps/:step_key/events` 按 `seq` 正序返回该步骤的结构化事件数组 `items`（每条含 `seq`、`event_type`、`payload`、`created_at`，空为 `[]`；`seq` 由 Worker 按 `(run_id, step_key, revision, attempt)` 从 `1` 起单调递增生成，Server 按 `(task_id, seq)` 去重幂等落库），支持 `?revision=<r>&attempt=<a>&after_seq=<n>` 增量拉取。
- **B9**: `GET /api/v1/runs/:id/artifacts/*path`（需 Bearer JWT，仅本人可读）读取该 Run 已生效的归档产物并返回 HTTP `200`、对应 `Content-Type` 与安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Content-Disposition: attachment`）；单文件上限 `16 MiB`（超限返回 `413` / `100413`）；严禁回退源仓库同名文件；非法路径或 `..` 返回 `400`，不存在返回 `404`。

### 四、`command`、`approval`（含 Git 回滚重试）、`cancel` 与分页列表

- **B10**: `type = "command"` 节点在目标 Project 所属个人 Worker 的 Worktree 有效项目根目录（`<worktree>/<sub_path>`）中执行 `with.cmd`（支持注入 `with.env`，剥离 `FORGEFLOW_*` 且绝不注入任何 Git PAT，单 Run 内与其他可写步骤线性串行），捕获 `stdout`/`stderr` 与 `exit_code`。退出码为 `0` 且声明的 `from = "file"` 产物均存在时置为 `succeeded`；非 `0` 或超时时按 `retry` 连续 `attempt` 重试，耗尽后置为 `failed`。
- **B11**: `type = "approval"` 人工审批门禁与带 Git 回滚的定向打回重试（仅本人 Run 可审批，属他人 Run 按 E3 返回 `404`）：
  - 支持配置 `with.message`、`with.review_files`、`with.show_git_diff`（bool，**默认 `true`**）及 `with.on_reject_retry`（`{ "target_step_key": "...", "max_retries": 3 }`）。
  - 调用 `POST /api/v1/runs/:id/steps/:step_key/approve`（必填 `decision` ∈ `{ "approve", "reject", "retry" }`，可选 `comment`），在 Run 行锁事务内记录 `approved_by_user_id`、`approved_by` 与 `approval_comment`：
    - `decision = "approve"`：按 B3 提取并发布 `outputs`，节点置为 `succeeded` 并恢复调度下游；
    - `decision = "reject"`：节点置为 `failed` 并跳过下游、结束 `Run`；
    - `decision = "retry"`：要求配置了 `on_reject_retry`、提供非空 `comment`，且校验目标步骤 **`(revision - 1) < max_retries`**（超限返回 `409`）。采用**两阶段无长锁执行**：
      1. 计算受影响集合 `{ target_step_key } ∪ descendants(target_step_key)` 中**最早一个可写步骤的 `base_commit`** 作为 `rollback_commit`（若受影响集合中无任何可写提交则跳过 Git 回滚）。
      2. 若需要 Git 回滚：先在事务外向目标 Worker 派发幂等控制任务 `worktree_reset`（`target_commit = rollback_commit`，超时 `120s`）并校验返回 `HEAD == rollback_commit`；若 Worker 离线（`503`）/超时（`504`）/失败（`502`），Run 保持 `waiting_approval` 允许安全重试。
      3. 进入短 DB 行锁事务，重新校验 `waiting_approval` 与 `(revision - 1) < max_retries`，将受影响集合全部步骤的 `revision` 递增、`attempt` 归零（下次调度从 `1` 起）、状态置为 `pending` 并**清空当前 `outputs`/`commit_sha`/`base_commit`/`error_message`/`approved_by`/`approval_comment`**（历史 `step_attempts`/`logs`/`events` 按 `(revision, attempt)` 完整保留），取消旧修订在途任务，将 `comment` 存为新一轮修订反馈；若执行了 Git 回滚则同步更新 `head_commit = rollback_commit` 与 `delivery_status`（`rollback_commit == run.base_commit` 时置 `none`，否则 `pending`），最后恢复 `Run` 为 `running`。
- **B12**: `POST /api/v1/runs/:id/cancel`（需 Bearer JWT，仅本人可取消，属他人 Run 按 E3 返回 `404`）取消处于 `pending`、`running` 或 `waiting_approval` 的执行实例：立即中止所有在途 Worker 子进程，将 `Run` 与未完成节点置为 `cancelled`，已记录日志、事件、产物与已提交的 Git 分支 Commit 保留可读；并发多次取消仅首次返回 `200`，其余严格返回 `409`（`100409`）。
- **B13**: `GET /api/v1/runs`（需 Bearer JWT）**仅返回当前登录用户本人触发的 Run 列表**，支持可选过滤 `workflow_id`、`project_id`、`spec_path`、`status` 与统一服务端页码分页（`page` 正整数默认 `1`、`page_size` 正整数默认 `20` 范围 `1..100`），按 `(created_at DESC, id DESC)` 返回 `{ "items": [...], "total": <int>, "page": <int>, "page_size": <int> }`（空为 `[]`，使用 Project 快照名即使原 Project 已删除仍可正常展示）。

### 五、Worker 双通道与租约协议、单一 `git_worktree` 与 PR/MR 交付闭环

- **B14**: 全部 Run 与仓库控制操作统一通过 Worker 双通道长轮询协议执行（均需 Worker 凭证鉴权；`worker_tasks` 与 `worker_control_tasks` 状态枚举均为 `queued` | `running` | `succeeded` | `failed` | `cancelled`）：
  - `POST /api/v1/workers/:id/poll` 接收 `{ "channel": "step" | "control", "timeout_sec": 10 }`：
    - `channel = "step"` 领取 `worker_tasks`，由 Server 依数据库未过期活跃步骤租约严格校验 `< worker.max_concurrency` 后签发 `lease_id` 与 `lease_expires_at`（默认 90s）；
    - `channel = "control"` 领取 `worker_control_tasks`，使用两套独立配额（短控制/Git 任务 `max_concurrent_control = 8`，小助手回合 `max_concurrent_assistant_turn = 2`），均独立于步骤 `max_concurrency` 槽位；**当领取到携带 `git_credential_id` 的 Git 远端任务时，Server 仅在当次 `/poll` 内存响应中解密并附带瞬态 `git_auth: { "username", "token" }`，严禁将明文 PAT 持久化至数据库**。
  - 后台续租与提交 fence：Worker 为每个在途步骤或控制任务启动独立后台协程每 `30s` 调用对应 `/status` 续租；在 `git commit` 前检查本地取消/租约标志，收到取消或 `complete` 返回 `409` 时立即强杀子进程组并丢弃未提交改动；租约过期后由 Server 后台回收标 `failed` 并释放槽位。
  - 步骤任务回报接口：
    - `POST /api/v1/workers/:id/tasks/:task_id/logs`（单批上限 `512 KiB`，总缓存上限 `8 MiB` 超出截断标记；终态返回 `409`）；
    - `POST /api/v1/workers/:id/tasks/:task_id/events`（单次上限 `1 MiB`，单条 `payload` 截断 `4 KiB`，按 `(task_id, seq)` 去重；终态返回 `409`）；
    - `GET /api/v1/workers/:id/tasks/:task_id/status`（返回 `{ "status", "cancelled" }` 并续租 `lease_expires_at`）；
    - `POST /api/v1/workers/:id/tasks/:task_id/complete`（必填 `status`、`lease_id`；产物落盘至独立版本目录并在 DB 行锁 CAS 提交后切换生效指针；相同终态幂等 `200`，冲突或过期 `lease_id` 返回 `409`）。
  - 控制任务独立回报接口与 Wire 契约表：
    - `GET /api/v1/workers/:id/control-tasks/:task_id/status`（续租与取消检测）、`POST /api/v1/workers/:id/control-tasks/:task_id/events`（用于 `assistant_turn`）、`POST /api/v1/workers/:id/control-tasks/:task_id/complete`（必填 `status`、`lease_id`，同终态载荷幂等 `200`，冲突或过期 `lease_id` 返回 `409`）。

    | `kind` | 关键 `payload` 字段（DB 不含明文 PAT） | 关键 `result` 字段 | 默认超时 |
    |---|---|---|---|
    | `git_clone` | `project_id`, `project_key`, `repo_url`, `sub_path`, `git_credential_id` | `normalized_repo_path`, `default_branch` | 300s |
    | `git_sync` | `project_id`, `normalized_repo_path`, `default_branch`, `git_credential_id` | `default_branch`, `head_commit`, `synced_at` | 120s |
    | `fs_remove_repo` | `project_id`, `project_key`, `normalized_repo_path` | `removed` | 30s |
    | `fs_list_specs` | `normalized_repo_path`, `sub_path`, `spec_dir` | `items: [{path, size_bytes, updated_at}]` | 15s |
    | `fs_read_spec` | `normalized_repo_path`, `sub_path`, `spec_dir`, `path` | `content`, `bytes` | 15s |
    | `fs_write_spec` | `normalized_repo_path`, `sub_path`, `spec_dir`, `path`, `content` | `relative_path`, `bytes_written` | 15s |
    | `git_info` | `normalized_repo_path`, `sub_path` | `is_git_repo`, `detached`, `current_branch`, `branches`, `is_clean`, `head_commit` | 15s |
    | `git_resolve_base` | `normalized_repo_path`, `base_branch`, `git_credential_id` | `is_git_repo`, `base_commit` | 120s |
    | `git_diff` | `normalized_repo_path`, `branch_name`, `base_commit` | `head_commit`, `diff_stat`, `diff_patch`, `truncated` | 120s |
    | `git_push` | `normalized_repo_path`, `branch_name`, `remote`, `force`, `git_credential_id` | `branch_name`, `remote` | 120s |
    | `git_discard` | `normalized_repo_path`, `run_id`, `branch_name` | `discarded` | 120s |
    | `worktree_reset` | `normalized_repo_path`, `run_id`, `branch_name`, `target_commit` | `head_commit` | 120s |
    | `assistant_turn` | `project_id`, `normalized_repo_path`, `sub_path`, `spec_dir`, `cli_type`, `extra_args`, `system_prompt`, `skills`, `prompt`, `cli_session_id`, `history` | `content`, `thinking`, `tool_calls`, `cli_session_id`, `written_specs`, `violation_reason` | 300s |

- **B15**: 单一 `git_worktree` 并行执行与 **GitHub PR / GitLab MR 交付闭环**：
  - **跨 Run 真并行与幂等恢复**：支持同一 Project 并发触发多条不同 Spec 的 Run；Worker 对同一 `normalized_repo_path` 的 `.git` 元数据操作加短互斥锁防 `index.lock`；首次启动从锁定的 `base_commit` 创建 `forgeflow/run-<id>` 分支与 `<work_root>/worktrees/run-<id>` Worktree，若 `spec_path` 在托管仓库 `<sub_path>/<spec_dir>` 中未提交或更新则仅同步该单文件（校验普通文件非软链）并提交 `forgeflow(run-<id>): include spec <spec_path>`（有任意领先于 `base_commit` 的 Commit 即置 `delivery_status = "pending"`）；`waiting_approval` 恢复或 Worker 重启时若分支已存在且 HEAD 与 DB `head_commit` 一致则幂等 attach 该分支，不一致返回 `branch_diverged` 失败；活跃/待审批 Run 不参与闲置 Worktree 回收。
  - **精准提交**：每个可写步骤通过审计并过取消/租约 fence 后，仅执行 `git add -- <audited repo-relative paths>` 提交 Commit（严禁 `git add -A`），更新 `head_commit`、`diff_stat`、`diff_patch`（落库摘要上限 `2 MiB`）并置 `delivery_status = "pending"`。
  - **交付收口接口**（均需 Bearer JWT 且仅限本人 Run，属他人返回 `404`；不再提供本地 `POST /api/v1/runs/:id/git/merge`）：
    - `GET /api/v1/runs/:id/diff`（`discarded` 返回 `409`）：经 `git_diff` 读取 `base_commit..refs/heads/forgeflow/run-<id>`（失败 Run 若因崩溃导致 DB `head_commit` 滞后，以真实分支 HEAD 对账展示；上限 `16 MiB`，超限返回 `413` 但保留 `diff_stat`）。
    - `POST /api/v1/runs/:id/git/push`（仅终态 Run 且 `delivery_status` ∈ `{ "pending", "pushed", "pr_opened" }`；`none` 返回 `400`，`discarded` 返回 `409`）：强制校验当前用户已配置目标 `repo_host` 的个人 Git 凭据（未配返回 `400`），可选 `{ "remote": "origin", "force": false }`（`remote` 须匹配 `^[A-Za-z0-9._-]+$`、禁 `-` 开头且存在于仓库配置；`force: true` 使用 `--force-with-lease`），经 Worker 用瞬态 `git_auth` 推送，成功置 `pushed`（原 `pr_opened` 保持 `pr_opened`），重复推送幂等 `200`。
    - `GET /api/v1/runs/:id/git/pr-draft`（仅本人 `succeeded` Run 且 `delivery_status` ∈ `{ "pending", "pushed", "pr_opened" }`；`none` 返回 `400`，非 `succeeded` 或 `discarded` 返回 `409`）：由 Server 自动聚合 **Spec 首行标题（兜底 `[forgeflow] <workflow_name> (run #<id>)`）、最后可写 Agent 步骤产出摘要、Commit 列表与 `diff_stat`** 返回可编辑预填草稿 `{ "title", "description", "target_branch", "source_branch", "provider", "has_credential", "existing_pr_url", "existing_pr_number" }`。
    - `POST /api/v1/runs/:id/git/pr`（仅本人 `succeeded` Run 且 `delivery_status` ∈ `{ "pending", "pushed", "pr_opened" }`；`none` 返回 `400`，非 `succeeded` 或 `discarded` 返回 `409`）：接收可选 `{ "title", "description", "target_branch", "remote", "draft" }`（`target_branch` 默认 `run.base_branch`，禁止 `-` 开头或与 `branch_name` 相同；`title` 留空自动用草稿标题，最大 256 字符；`description` 最大 `64 KiB`）：
      - 幂等性：若已 `pr_opened` 且 `target_branch` 与已保存 `pr_target_branch` 一致（或省略），直接幂等返回 HTTP `200` 与既有 `{ "pr_url", "pr_number", "pr_target_branch", "delivery_status": "pr_opened" }`；若指定了不同的 `target_branch` 返回 `409`。
      - 执行流程（在 DB 长锁外执行）：① 校验本人已配置目标 `repo_host` 的个人 Git 凭据（缺凭据返回 `400`）；② 先经 Worker 派发 `git_push`（瞬态 `git_auth`）推送 `forgeflow/run-<id>` 至远端（若推成功但建 PR 失败，持久化 `delivery_status = "pushed"`）；③ 由 **Server 直接携带个人 PAT 调用目标平台 REST API**（GitHub `POST /repos/{owner}/{repo}/pulls` 或 GHE `/api/v3/...`；GitLab `POST /api/v4/projects/{encoded_path}/merge_requests`；若上游返回同源同目标开放 PR/MR 已存在则主动查询回填实现幂等恢复）；④ 短事务落库 `delivery_status = "pr_opened"`、`pr_url`、`pr_number`、`pr_target_branch`、`pr_created_at`，返回 HTTP `200`。
    - `POST /api/v1/runs/:id/git/discard`（仅终态 Run 允许，活跃 Run 返回 `409`）：允许对 `delivery_status` ∈ `{ "none", "pending", "pushed", "pr_opened", "discarded" }` 调用，经 Worker 清理 Worktree 与本地分支 `forgeflow/run-<id>` 并置 `discarded`（已 `discarded` 幂等 `200`）。

## Errors

### 校验与入参错误（Validation）
- **E1**: 触发 `draft`/`archived` 模板、未提供有效且归属本人的 `project_id`、传入已移除的 `workspace_mode`、目标 Worker 已 `revoked`、`spec_path` 非法（绝对路径/`..`/非 `.md`/符号链接/不在 `Project.spec_dir` 内）或缺失引用的 `${run.spec_path}`、缺失 `${params.<k>}`、`base_branch` 与 `Project.default_branch` 均空或分支不存在、非法 `trigger_type`/`base_branch`/`target_branch`/`remote`（含 `-` 开头、仓库无此 `remote` 或 `target_branch == branch_name`）、分页参数 `page <= 0`/`page_size` 不在 `1..100`、对 `delivery_status = "none"` 的 Run 调用 `git/push`/`git/pr-draft`/`git/pr`、或调用 `git/push`/`git/pr` 时缺少目标 `repo_host` 对应的个人 Git PAT 或 `title`/`description` 超限时，返回 HTTP `400` 及业务错误码 `100400`。
- **E2**: 发布或触发发现非法 `definition`（含已移除的 `chat`/`harness` 节点或顶层 `models`/`workspace`、空 `steps` 或超 100 步、环依赖、可写步骤与任意其他步骤并发、并行 `readonly` 重名 `output_file`、非法变量引用、非法 `on_reject_retry.target_step_key`、路径穿越）、审批请求缺或非法 `decision`（或 `retry` 缺非空 `comment`/未配 `on_reject_retry`）、或 Worker 上报缺失/非法 `status` 或非法/路径冲突的 `artifacts` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E3**: 未携带有效 Bearer JWT 或 Worker 使用无效/已吊销凭证返回 HTTP `401`（`100401`）；Workflow / Run / Step / Artifact 不存在或**属于其他用户**统一返回 HTTP `404`（`100404`）防枚举；读取产物或实时 `git_diff` 超 `16 MiB` 返回 HTTP `413`（`100413`）。
- **E4**: 触发 Run 时目标 Project 未处于 `clone_status == "ready"`（`cloning`/`failed`）、对终态 Run 审批或取消、对非 `waiting_approval` 步骤审批、`approval retry` 达 `(revision - 1) >= max_retries`、触发 Run `expected_version` 不匹配、向已终态任务迟到上报日志/事件、不匹配 `lease_id` 或冲突终态载荷、对 `discarded` Run 执行 `diff`/`push`/`pr-draft`/`pr`、对活跃或非 `succeeded` Run 调用 `git/pr-draft`/`git/pr`、对活跃 Run 调用 `git/discard`、或已 `pr_opened` 后尝试向不同 `target_branch` 建 PR/MR 时，返回 HTTP `409` 及业务错误码 `100409`。
- **E5**: `command` 节点超时、非零退出或缺失声明产物，或 Worker 崩溃导致任务租约过期，或恢复 `git_worktree` 时本地分支 HEAD 与 DB `head_commit` 不一致时，记录脱敏错误并置步骤与对应 Run 为 `failed`。
- **E6**: 触发 Run 解析 `base_commit` 或执行 `diff`/`git/push`/`git/pr`/`git/discard` 时，目标 Worker 处于 `offline` 返回 HTTP `503`（`100503`），控制任务超时返回 HTTP `504`（`100504`），远端 Git 拉取/推送被拒或 GitHub/GitLab 创建 PR/MR 接口返回错误时返回 HTTP `502`（`100502`）并脱敏错误摘要（绝不回显 PAT）。

### 明确不支持 / Must Not
- 不再支持 `chat`/`harness` 节点、`waiting_input` 状态、`definition.models`、`push_back`、`workspace_mode`（`isolated_copy`/`in_place`）、本地 `POST /api/v1/runs/:id/git/merge` 及单 Run 内并行可写步骤。
- 严禁跨用户暴露他人 Run 存在性（统一 `404`）；严禁将个人 PAT 持久化到 `worker_control_tasks.payload`、写入 `.git/config` 或暴露给任何 CLI Agent / Command 子进程。
- 严禁使用 `git add -A` 提交；严禁自动删除未显式 `discard` 的 `forgeflow/run-<id>` 分支。

## Examples
触发基于个人托管 Project 与 Spec 的 Run（`POST /api/v1/workflows/1/runs`）：
```json
{
  "project_id": 1,
  "spec_path": "docs/specs/007-project-management.md",
  "base_branch": "main",
  "expected_version": 2,
  "params": {
    "test_target": "./service/project"
  }
}
```

确认草稿后一键推送并创建 PR/MR（`POST /api/v1/runs/101/git/pr`）：
```json
{
  "title": "feat: 托管 Git 仓库与一键 PR/MR 交付闭环",
  "description": "依据 `docs/specs/007-project-management.md` 完成实现与契约测试。",
  "target_branch": "main",
  "draft": false
}
```

## Conformance
- [workflow_execution_test.go](../../conformance/spec002_workflow_execution/workflow_execution_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 003: Workflow 三节点收敛、线性可写编排、事件流与 Git Worktree 交付闭环](../rfcs/003-workflow-simplification-and-git-delivery.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
  - [RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环](../rfcs/005-managed-git-repos-and-user-isolation.md)
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [004-agent-management.md](004-agent-management.md)
  - [007-project-management.md](007-project-management.md)
