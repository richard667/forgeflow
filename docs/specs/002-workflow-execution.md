# Spec: 研发流程执行实例、三节点状态机、事件流与 Git 交付闭环

## Status
Partially implemented (待按 RFC 001/003/004 落地)

## Scope
本 spec 定义 forgeflow 的 `workflows.definition` 基础格式（收敛为 `agent` / `command` / `approval` 三核心节点）、执行实例（`Run`）与节点实例（`StepRun`）状态机、DAG 并行调度、`command` 节点、`approval` 人工审批与定向打回重试、日志/结构化事件/产物查询、统一页码分页、Worker 长轮询与事件流协议，以及基于命名分支的 **Git Worktree 交付闭环**（`diff` / `push` / `merge` / `discard`）。

**不定义**：
- Workflow 模板 CRUD、成员认证与健康探针（见 [001-workflow-api.md](001-workflow-api.md)）。
- 统一 CLI `agent` 节点的角色引用、Glob `write_paths` 校验、降级与隔离注入契约（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- Project 仓库管理与 Worker 代理 Spec 读写（见 [007-project-management.md](007-project-management.md)）。

## Goal
提供精简、确定、可观测、可交付的研发流水线执行内核：所有 Run 统一运行在绑定 `Project` 的 Worker 上，通过命名分支 Worktree 产出可审查的 Git Diff 与明确收口动作，彻底解决代码改完即丢失和黑盒执行问题。

## Terms
- **Run**：基于某个 Workflow 模板快照与目标 `Project`（及可选 `spec_path`）创建的一次不可变执行实例。
- **StepRun**：一次 Run 中单个步骤的执行状态实体，含 `revision`（修订代次，由 `approval` 的 `retry` 递增）与 `attempt`（同一修订下的连续重试次数，从 `1` 起无跳号递增）。
- **Delivery Status（`delivery_status`）**：`git_worktree` 模式下 Run 分支的收口状态：`none` | `pending` | `pushed` | `merged` | `discarded`。
- **Step Event**：Worker 执行步骤期间实时上报的结构化观测事件（`thinking` | `tool_call` | `tool_result` | `file_change` | `status`）。

## Invariants
- **I1**: `Run` 一旦进入终态（`succeeded` / `failed` / `cancelled`），任何并发步骤回调、迟到日志/事件上报或重复取消均不得覆盖其终态或将已完成 Run 改回活跃状态。
- **I2**: `in_place` 模式下，经路径规范化后的同一 `(worker_id, repo_path)` 在任意时刻至多存在一个非终态 `Run`（由数据库层局部唯一索引强保证）。
- **I3**: `git_worktree` 模式下，每次 Run 独占命名分支 `forgeflow/run-<id>` 并支持同一 Project 并行执行多条不同 Spec 的 Run；若指定的 `spec_path` 在源仓库工作区中尚未提交或比 `base_branch` 更新，Worker 必须仅将该份 `spec_path` 同步进新 Worktree 并打初始 Commit；即使临时 Worktree 目录被回收或 Worker 重启，已提交到该分支的 Commit 绝不静默丢失（仅在显式调用 `discard` 时删除分支）；目标目录非合法 Git 仓库或 `base_branch` 不存在时必须明确失败，严禁静默降级为 `isolated_copy`。
- **I4**: 进程异常崩溃重启后，遗留的孤儿 `running` Run/步骤自动置为 `failed` 且关联孤儿 `worker_tasks` 在同一事务中取消，绝不可被 Worker 再次领取。
- **I5**: 重试或隔离工作区场景下，失败尝试附带的产物不得污染后续重试，且隔离模式读取产物不得回退到源仓库中的陈旧同名文件。

## Behavior

### 一、基础定义格式与静态预检

- **B1**: 合法的可执行 `workflows.definition` 为 JSON 对象，包含顶层字段：
  - `schema_version`（可选，默认 `"v1"`）：定义格式版本标识。
  - `params`（可选，object）：运行入参默认值映射，触发 Run 时传入的 `params` 覆盖同名默认值。
  - `steps`（必填，非空数组，上限 `100`）：步骤列表，每个步骤包含统一公共字段 `key`（工作流内唯一且为合法可寻址标识符）、`name`、`type`（**仅允许 `agent` | `command` | `approval`**）、可选 `depends_on`（`[]string`）、`timeout_sec`（正整数）、`retry`（`{ "limit": int, "interval_sec": int }`）、`outputs`（声明产出的映射，键名须为合法可寻址标识符）以及节点专属配置 `with`（object）。
  - `outputs`（可选，object）：整条工作流最终导出的结果引用映射。
- **B2**: 静态定义与 DAG 预检在**将模板更新为 `active`（发布）时**以及**触发 Run 时**执行：
  - `steps` 非空且不超过 100、`key` 唯一合法、`type` 仅限 `agent`/`command`/`approval`、禁止顶层 `models`/`workspace`、所有 `depends_on` 存在且有向图无环；
  - 变量引用仅允许 `${run.spec_path}`、`${run.branch}`、`${params.<k>}` 与 `${steps.<step_key>.outputs.<k>}`（步骤内仅可引用前置上游已声明的输出键，顶层 `outputs` 须指向已存在步骤及已声明输出键）；
  - `approval` 节点若配置 `with.on_reject_retry`（`{ "target_step_key": "...", "max_retries": int }`，`max_retries` 默认 3 范围 `1..10`），`target_step_key` 必须指向该 `approval` 节点的上游祖先 `agent` 节点；
  - 所有声明的工作区路径（包括 `outputs` 中 `from = "file"` 的 `path` 与节点 `with` 中的相对文件路径）禁止绝对路径或包含 `..` 的路径穿越。
- **B3**: 统一的 `outputs` 提取声明规则适用于所有节点类型，每条输出映射为对象 `{ "from": "file" | "json" | "builtin", "path": "..." }`：
  - `from = "file"`：`path` 为相对工作区的文件路径，节点结束时校验该文件存在并发布其规范相对路径。
  - `from = "json"`：`path` 为 JSONPath（如 `$.approved`），从节点结构化 JSON 结果中提取对应值。
  - `from = "builtin"`：`path` 为该节点类型内置元信息字段名（如 `exit_code`、`changed_files`、`commit_sha`）。

### 二、Run 触发、状态机与调度

- **B4**: `POST /api/v1/workflows/:id/runs`（需 Bearer JWT）对 `active` 状态模板创建执行实例：
  - 请求体字段：`project_id`（可选，省略时回退 `workflow.default_project_id`，两者均空按 E1 返回 `400`）、可选 `spec_path`（相对路径，若模板引用了 `${run.spec_path}` 则必填）、可选 `base_branch`（合法 Git ref 且不得以 `-` 开头）、可选 `workspace_mode`（覆盖 Project 默认模式）、可选 `trigger_type`（`manual` | `webhook` | `schedule`，默认 `"manual"`）、可选 `params`（默认 `{}`）、可选 `expected_version`（传入时须与模板当前 `version` 一致，否则返回 `409`）。
  - 触发前校验：所有 `${params.<k>}` 已提供；目标 `Project` 存在且所属 Worker 未处于 `revoked` 状态；所有引用的 CLI Agent 满足目标 Worker 的 `cli_type` 与可选 `pinned_worker_id` 约束（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
  - 校验通过后锁定当前模板快照、`Project`/Worker 快照与 `Agent` 快照，记录触发人 `triggered_by`（当前登录用户名），初始状态为 `pending`，返回 HTTP `201` 及 Run DTO。
- **B5**: 状态枚举与合法转移：
  - `Run` 状态集合：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`cancelled`。状态转移严格遵循 `pending -> running -> (waiting_approval -> running)* -> succeeded | failed | cancelled`，终态不可逆转、不可被并发回调覆盖。
  - `StepRun` 状态集合：`pending`、`running`、`waiting_approval`、`succeeded`、`failed`、`skipped`、`cancelled`。
  - **并发分支等待态规则**：只要仍有任意步骤处于 `running` 或就绪状态，`Run` 保持 `running`；仅当无 `running` 或就绪步骤、且存在 `waiting_approval` 步骤时，`Run` 切入 `waiting_approval`。
  - **重启恢复与孤儿清理**：重启瞬间滞留于 `running` 的孤儿步骤与对应 `Run` 在事务内自动标为 `failed` 并同步取消遗留 `worker_tasks`；`waiting_approval` 节点保持原状态可继续恢复，且恢复时已 `succeeded` 的上游节点不得重复执行；此前已提交至 `forgeflow/run-<id>` 分支的 Commit 保持完好。
- **B6**: DAG 并行调度与汇聚：当某节点全部 `depends_on` 节点均 `succeeded` 时就绪，无互相依赖的就绪节点并行派发至绑定 Worker；任意节点重试耗尽仍 `failed` 或被 `cancelled` 时，其未开始的下游节点标记为 `skipped`，待在途并行节点结束后 `Run` 归于 `failed` 或 `cancelled`；全部节点成功终结时渲染并汇总顶层 `outputs` 后置为 `succeeded`。

### 三、观测查询（详情、日志、结构化事件、产物、分页列表）

- **B7**: `GET /api/v1/runs/:id`（需 Bearer JWT）返回 HTTP `200` 及完整 `Run` 详情，包含 `status`、`workflow_id`、`workflow_version`、`project_id`、`spec_path`、`workspace_mode`、`branch_name`、`base_branch`、`base_commit`、`head_commit`、`delivery_status`、`diff_stat`、`triggered_by`、`params`、`outputs`、`started_at`、`finished_at` 及所有 `steps`（含 `step_key`、`type`、`status`、`revision`、`attempt`、`exit_code`、`commit_sha`、`outputs`、`error_message`、`approved_by`、`approval_comment`、`started_at`、`finished_at`）。
- **B8**: 过程日志与结构化事件查询（需 Bearer JWT）：
  - `GET /api/v1/runs/:id/steps/:step_key/logs` 返回该步骤 `stdout`/`stderr` 与产物路径列表，支持按 `revision`、`attempt` 查询各次独立尝试日志。
  - `GET /api/v1/runs/:id/steps/:step_key/events` 按 `seq` 正序返回该步骤的结构化事件数组 `items`（每条含 `seq`、`event_type`、`payload`、`created_at`，空为 `[]`），支持可选 `?revision=<r>&attempt=<a>&after_seq=<n>` 增量拉取。
- **B9**: `GET /api/v1/runs/:id/artifacts/*path`（需 Bearer JWT）读取该 Run 归档产物并返回 HTTP `200`、对应 `Content-Type` 与安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Content-Disposition: attachment`）；单文件上限 `16 MiB`（超限返回 `413` / `100413`）；隔离模式严禁回退源仓库同名文件；非法路径或 `..` 返回 `400`，不存在返回 `404`。
- **B13**: `GET /api/v1/runs`（需 Bearer JWT）支持可选过滤 `workflow_id`、`project_id`、`spec_path`、`status`、`triggered_by` 与统一服务端页码分页（`page` 正整数默认 `1`、`page_size` 正整数默认 `20` 范围 `1..100`），按 `(created_at DESC, id DESC)` 返回 `{ "items": [...], "total": <int>, "page": <int>, "page_size": <int> }`（空为 `[]`，每条含 `id`、`workflow_id`、`workflow_name`、`project_id`、`project_name`、`spec_path`、`branch_name`、`delivery_status`、`status`、`trigger_type`、`triggered_by`、`started_at`、`finished_at`、`created_at`）。

### 四、`command`、`approval`（含定向打回重试）与 `cancel`

- **B10**: `type = "command"` 节点在目标 Project 所属 Worker 的工作目录中执行 `with.cmd`（支持注入 `with.env`），捕获 `stdout`/`stderr` 与退出码 `exit_code`。退出码为 `0` 且 `outputs` 声明的 `from = "file"` 产物均存在时置为 `succeeded`；非 `0` 或超时时按 `retry` 重试，每次重试 `attempt` 从 `1` 起严格连续递增且日志独立隔离，耗尽后置为 `failed`。
- **B11**: `type = "approval"` 人工审批门禁与定向打回重试：
  - 节点进入 `waiting_approval`（可选在前端展示 `with.review_files` 与当前分支 `show_git_diff`）。
  - 调用 `POST /api/v1/runs/:id/steps/:step_key/approve`（需 Bearer JWT，请求体必填 `decision` ∈ `{ "approve", "reject", "retry" }`，可选 `comment`），在 Run 行锁事务内记录操作人 `approved_by` 与 `comment`：
    - `decision = "approve"`：按 B3 提取并发布 `outputs`，节点置为 `succeeded` 并恢复调度下游；
    - `decision = "reject"`：节点置为 `failed` 并跳过下游、结束 `Run`；
    - `decision = "retry"`：要求该节点配置了 `with.on_reject_retry`、提供非空 `comment` 且目标步骤当前修订未达 `max_retries`（超限返回 `409`）；事务内将 `target_step_key` 及其全部依赖下游（含本审批节点）的 `revision` 递增并重置为 `pending`、取消被重置下游的旧修订在途任务、将 `comment` 存为新一轮修订反馈注入 `target_step_key`，恢复 `Run` 为 `running`，且**绝不影响无依赖关系的独立并行分支**。
- **B12**: `POST /api/v1/runs/:id/cancel`（需 Bearer JWT）取消处于 `pending`、`running` 或 `waiting_approval` 的执行实例：立即中止所有在途 Worker 子进程，将 `Run` 与未完成节点置为 `cancelled`，已记录日志、事件、产物与已提交的 Git 分支 Commit 保留可读；并发多次取消仅首次返回 `200`，其余严格返回 `409`（`100409`）。

### 五、Worker 长轮询任务协议与 Git Worktree 命名分支交付闭环

- **B14**: 全部 Run 统一通过目标 `Project` 所属 Worker 的长轮询协议执行（均需 Worker 凭证鉴权）：
  - `POST /api/v1/workers/:id/poll` 支持区分高优先级 `control` 控制任务通道（Spec 读写/Git 操作）与常规 `step` 执行任务通道，绝不派发已终态 Run 或已取消任务的孤儿任务；
  - `POST /api/v1/workers/:id/tasks/:task_id/logs` 分批追加 `stdout`/`stderr`（终态任务拒绝并返回 `409`）；
  - `POST /api/v1/workers/:id/tasks/:task_id/events` 批量上报结构化 `step_events`（单次载荷上限 1 MiB，单条 payload 截断至 4 KiB，终态任务拒绝并返回 `409`）；
  - `GET /api/v1/workers/:id/tasks/:task_id/status` 查询取消信号；
  - `POST /api/v1/workers/:id/tasks/:task_id/complete` 上报终态结果（必填合法非空 `status`、`exit_code`、`stdout`/`stderr`、`output_text`、`output_json`、`changed_files`、`commit_sha`、`diff_stat`、`diff_patch`、`error_message`、`artifacts`）：校验 `artifacts` 相对路径安全且无文件/目录树冲突、`exit_code != 0` 绝不标成功、在数据库行锁 CAS 通过后原子发布产物、相同载荷幂等返回 `200`、冲突载荷返回 `409`。
- **B15**: 工作目录并发策略与 **Git Worktree 交付闭环**：
  - `in_place`：对 `(worker_id, normalized_repo_path)` 施加数据库局部唯一索引，并发触发严格仅 1 次成功，其余返回 `409`；
  - `isolated_copy`：允许并发触发，为每次 Run 复制独立工作目录；
  - `git_worktree`（默认）：支持同一 Project 并行启动多条 Run 分别开发不同 Spec（在 Worker `max_concurrency` 槽位内真正并发执行，Worker 对同一 `repo_path` 的 `worktree add/remove` 与 `merge` 元数据操作加短互斥锁防 `.git/index.lock` 竞态）；Worker 校验 `repo_path` 为合法 Git 仓库且目标 `base_branch` 存在（否则任务明确失败，严禁静默降级 `isolated_copy`），创建命名分支 `forgeflow/run-<id>` 与独立 Worktree；若 Run 指定的 `spec_path` 在源仓库工作区存在且相对 `base_branch` 为未提交或更新状态，Worker 经路径与符号链接安全校验后自动仅同步该单份 `spec_path` 进新 Worktree 并打初始 Commit（`forgeflow(run-<id>): include spec <spec_path>`）；每个可写步骤通过校验并产生变更时自动提交 Commit（`forgeflow(run-<id>): <step_key>`）并上报 `head_commit`/`diff_stat`/`diff_patch`，将 Run `delivery_status` 置为 `pending`；提供经目标 Worker 执行的收口接口（均在 Run 行锁下串行化，需 Bearer JWT）：
    - `GET /api/v1/runs/:id/diff` 返回 `branch_name`、`base_branch`、`base_commit`、`head_commit`、`delivery_status`、`diff_stat` 与完整 `diff_patch`（上限 `16 MiB`，超限返回 `413` 但保留 `diff_stat`）；
    - `POST /api/v1/runs/:id/git/push`（可选 `{ "remote": "origin", "force": false }`，校验合法 Git ref 且禁 `-` 开头）推送 `forgeflow/run-<id>` 至远端，成功更新 `delivery_status = "pushed"` 并返回 `{ "branch_name", "remote", "delivery_status" }`；
    - `POST /api/v1/runs/:id/git/merge`（可选 `{ "target_branch": "<默认 Project.default_branch>", "strategy": "merge" | "ff_only" }`）合并分支回目标分支，遇冲突必须执行 `git merge --abort` 保持仓库干净并返回 HTTP `409` 及冲突文件列表 `conflicted_files`，成功更新 `delivery_status = "merged"`；
    - `POST /api/v1/runs/:id/git/discard` 清理 Worktree 并删除本地分支 `forgeflow/run-<id>`，更新 `delivery_status = "discarded"`。

## Errors

### 校验与入参错误（Validation）
- **E1**: 触发 `draft`/`archived` 模板、未提供有效 `project_id`、模板引用 `${run.spec_path}` 但未传 `spec_path`、目标 Project 所属 Worker 已 `revoked`、缺失 `${params.<k>}`、非法 `trigger_type`/`workspace_mode`/`base_branch`/`remote`/`target_branch`（含 `-` 开头防参数注入）、`GET /api/v1/runs` 传入非法过滤条件或 `page <= 0` / `page_size` 不在 `1..100`、或对非 `git_worktree` 的 Run 调用 `git/push|merge|discard` 时，返回 HTTP `400` 及业务错误码 `100400`。
- **E2**: 发布或触发时发现非法 `definition`（含已移除的 `chat`/`harness` 节点或顶层 `models`/`workspace`、空 `steps` 或超 100 步、环依赖、非法变量引用、非法 `on_reject_retry.target_step_key`、路径穿越）、审批请求缺失或传非法 `decision`（或 `decision = "retry"` 缺非空 `comment` 或未配置 `on_reject_retry`）、或 Worker 上报空 `status` / 非法或路径冲突的 `artifacts` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E3**: 未携带有效 Bearer JWT 或 Worker 使用无效/已吊销凭证时返回 HTTP `401`（`100401`）；Workflow / Run / Step / Artifact 不存在时返回 HTTP `404`（`100404`）；读取产物或实时 Diff 超出 `16 MiB` 上限时返回 HTTP `413`（`100413`）。
- **E4**: 对终态 Run 执行审批或取消、对非 `waiting_approval` 步骤审批、`approval retry` 超过 `max_retries`、触发 Run 时 `expected_version` 不匹配、`in_place` 并发冲突、向已终态任务迟到上报日志/事件或冲突终态载荷、对已 `discarded` 的 Run 执行 `push`/`merge`、并发执行 Git 收口操作、或 `git/merge` 产生合并冲突时，返回 HTTP `409` 及业务错误码 `100409`。
- **E5**: `command` 节点超时、非零退出或缺失声明产物，或 `git_worktree` 模式下目标仓库非合法 Git 仓库 / `base_branch` 不存在时，记录完整脱敏错误并置为 `failed`（严禁静默降级）。
- **E6**: 执行 `git/push`、`git/merge`、`git/discard` 或实时 `diff` 时目标 Worker 处于 `offline` 返回 HTTP `503`（`100503`），等待 Worker 超时返回 HTTP `504`（`100504`），远端 Git 推拒或鉴权失败返回 HTTP `502`（`100502`）并脱敏错误摘要。

### 明确不支持 / Must Not
- 不再支持 `chat`、`harness` 节点类型、`waiting_input` 状态、`definition.models` 与旧 `push_back` 接口。
- Worker 上报空 `status` 或 `exit_code != 0` 时绝不得标记为 `succeeded`。
- `git_worktree` 失败时严禁静默降级为 `isolated_copy`；Worker 清理闲置目录时严禁删除未 `discard` 的 `forgeflow/run-<id>` 本地分支。
- `git/merge` 遇冲突时严禁留下半合并脏状态，必须立即 `git merge --abort`。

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

人工审批并打回重跑上游步骤（`POST /api/v1/runs/101/steps/approve_plan/approve`）：
```json
{
  "decision": "retry",
  "comment": "方案中缺少 Worker offline 返回 503 的处理边界，请补充后重新提交。"
}
```

## Conformance
- [workflow_execution_test.go](../../conformance/spec002_workflow_execution/workflow_execution_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 003: Workflow 三节点收敛、结构化事件流与 Git Worktree 交付闭环](../rfcs/003-workflow-simplification-and-git-delivery.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [004-agent-management.md](004-agent-management.md)
  - [007-project-management.md](007-project-management.md)
