# Spec: 研发流程执行实例、定义格式与状态机编排

## Status
Implemented

## Scope
本 spec 定义 forgeflow 的 `workflows.definition` 基础格式、执行实例（`Run`）与节点实例（`StepRun`）的状态机、DAG 并行调度、`command` / `approval` 基础节点执行、状态/日志/产物查询、取消与重试、以及 Worker 亲和长轮询任务协议的可观察行为契约。

**不定义**：
- Workflow 模板本身的基础 CRUD 与健康探针（见 [001-workflow-api.md](001-workflow-api.md)）。
- AI 扩展节点（`chat`、`agent`、`harness`）、LLM / Hugging Face 模型声明与 Spec Review 打回续聊机制（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- Cron 定时触发器与多副本高可用部署机制（Worker 节点长轮询派发与原地工作区并发锁见 B14–B15）。

## Goal
提供可校验、可追踪、可挂起恢复、可并发调度的研发流程执行内核，使通用发布流程与 AI 研发流程共享同一套 Run/StepRun 状态机与观测接口。

## Terms
- **Run**：一次 Workflow 模板的不可变版本快照执行实例。
- **StepRun**：一次 Run 中单个步骤的执行状态实体，含 `revision`（修订代次，由 `push_back` 递增）与 `attempt`（同一修订下的连续重试次数，从 `1` 起无跳号递增）。
- **Worker Task**：Server 派发给绑定 Worker 节点的步骤执行任务单。

## Invariants
- **I1**: `Run` 一旦进入终态（`succeeded` / `failed` / `cancelled`），任何并发步骤回调、迟到日志上报或重复取消均不得覆盖其终态或将已完成 Run 改回活跃状态。
- **I2**: `in_place` 模式下，经路径规范化后的同一 `(worker_id, workspace_path)` 在任意时刻至多存在一个非终态 `Run`（由数据库层局部唯一索引强保证）。
- **I3**: 进程异常崩溃重启后，遗留的孤儿 `running` Run/步骤自动置为 `failed` 且关联孤儿 `worker_tasks` 在同一事务中取消，绝不可被 Worker 再次领取。
- **I4**: 重试或隔离工作区场景下，失败尝试附带的产物不得污染后续重试，且隔离模式读取产物不得回退到源仓库中的陈旧同名文件。

## Behavior

### 一、基础定义格式与校验时机

- **B1**: 合法的可执行 `workflows.definition` 为 JSON 对象，包含顶层字段：
  - `schema_version`（可选，默认 `"v1"`）：定义格式版本标识。
  - `workspace`（可选，string）：默认工作目录；未指定时为每次 Run 分配独立隔离工作目录。
  - `params`（可选，object）：运行入参默认值映射，触发 Run 时传入的 `params` 覆盖同名默认值。
  - `steps`（必填，非空数组）：步骤列表，每个步骤包含统一公共字段 `key`（工作流内唯一且为合法可寻址标识符）、`name`、`type`（允许集合为 `command` | `approval` | `chat` | `agent` | `harness`）、可选 `depends_on`（`[]string`）、`timeout_sec`（正整数）、`retry`（`{ "limit": int, "interval_sec": int }`）、`outputs`（声明产出的映射，键名须为合法可寻址标识符）以及节点专属配置 `with`（object）。
  - `outputs`（可选，object）：整条工作流最终导出的结果引用映射。
- **B2**: 静态定义与 DAG 预检在两个时机触发：**将模板更新为 `active`（发布）时**以及**触发 Run（`POST /api/v1/workflows/:id/runs`）时**；`draft` 草稿保存仅按 [001-workflow-api.md](001-workflow-api.md) 校验 JSON 对象格式。静态预检必须验证：
  - `steps` 非空且不超过最大步骤数上限（100）、`key` 唯一且合法、`type` 合法、所有 `depends_on` 存在且有向图无环；
  - 变量引用 `${steps.<step_key>.outputs.<k>}` 在步骤内（含 `with` 与 `outputs[].path`）仅指向自身前置上游已声明的输出键，在顶层 `outputs` 中须指向已存在步骤及其已声明的输出键；
  - 所有声明的工作区路径（包括 `outputs` 中 `from = "file"` 的 `path` 以及节点 `with` 中的文件路径与白名单路径）必须为工作区内相对路径，禁止绝对路径或包含 `..` 的路径穿越。
- **B3**: 统一的 `outputs` 提取声明规则适用于所有节点类型（包括 `approval` 节点的自定义别名映射，如 `from = "json", path = "$.approved"`），每条输出映射为对象 `{ "from": "file" | "json" | "builtin", "path": "..." }`：
  - `from = "file"`：`path` 为相对工作区的文件路径，节点结束时校验该文件存在并发布其规范相对路径。
  - `from = "json"`：`path` 为 JSONPath（如 `$.approved`），从节点结构化 JSON 结果中提取对应值。
  - `from = "builtin"`：`path` 为该节点类型内置元信息字段名（如 `exit_code`、`changed_files`）。

### 二、Run 与 StepRun 状态机、调度与查询

- **B4**: `POST /api/v1/workflows/:id/runs`（需 Bearer JWT）对 `active` 状态的模板创建执行实例，请求体中 `trigger_type` 可选（允许 `manual` | `webhook` | `schedule`，默认 `"manual"`）、`params` 可选（默认 `{}`）、`expected_version` 可选（传入时须与模板当前 `version` 严格一致，不一致按 E4 返回 HTTP `409`/`100409`；省略时向后兼容）。触发前校验：工作流引用的所有 `${params.<k>}` 均已在请求 `params` 或 `definition.params` 默认值中提供；若模板绑定了 `worker_id`，目标 Worker 不得处于 `revoked` 状态（否则按 E1 返回 `400`）。校验通过后锁定当前 `workflow_version` 与 `definition` 快照，初始状态为 `pending`，返回 HTTP `201` 及包含 `id`、`workflow_id`、`workflow_version`、`status`、`created_at` 的 DTO。
- **B5**: 状态枚举与合法转移：
  - `Run` 状态集合：`pending`、`running`、`waiting_approval`、`waiting_input`、`succeeded`、`failed`、`cancelled`。状态转移严格遵循 `pending -> running -> (waiting_approval | waiting_input -> running)* -> succeeded | failed | cancelled`，终态（`succeeded`、`failed`、`cancelled`）不可逆转、不可被并发回调覆盖。
  - `StepRun` 状态集合：`pending`、`running`、`waiting_approval`、`waiting_input`、`succeeded`、`failed`、`skipped`、`cancelled`。
  - **并发分支等待态规则**：只要仍有任意步骤处于 `running` 或就绪状态，`Run` 保持 `running`；仅当无 `running` 或就绪步骤、且存在处于等待态的步骤时，`Run` 才切入等待态（若同时存在 `waiting_input` 与 `waiting_approval`，`Run` 状态优先展示为 `waiting_input`）。
  - **重启可恢复性与孤儿任务清理**：服务重启后，通过 `GET /api/v1/runs/:id` 仍可读取重启前已记录的 `Run` 与 `StepRun` 状态、输出及修订信息；重启瞬间滞留于 `running` 的孤儿步骤与对应 `Run` 在事务内自动标记为 `failed`（记录重启中断原因）并同步取消其遗留的 `worker_tasks`（Worker 轮询不得再领取已失效任务）；处于 `waiting_approval` / `waiting_input` 的等待态节点保持原状态可继续恢复，且恢复执行时已经处于 `succeeded` 的上游节点不得重复执行。
- **B6**: DAG 并行调度与汇聚：当某节点全部 `depends_on` 节点均处于 `succeeded` 时该节点就绪；无互相依赖的多个就绪节点可并行运行；多上游汇聚节点必须等待全部前置均 `succeeded` 后启动。任意节点重试耗尽后仍 `failed` 时，其未开始的下游节点标记为 `skipped`，待在途并行节点结束后 `Run` 置为 `failed`；任意节点置为 `cancelled` 时，其未开始的下游节点标记为 `skipped`，且 `Run` 最终归于 `cancelled`（不得置为 `succeeded`）；全部节点终结且无节点失败或取消时，渲染并汇总顶层 `outputs`（顶层输出渲染失败则 `Run` 置为 `failed`），成功后 `Run` 置为 `succeeded`。
- **B7**: `GET /api/v1/runs/:id`（需 Bearer JWT）返回 HTTP `200` 及完整 `Run` 详情，包括 `status`、`workflow_version`、`params`、`outputs`、`started_at`、`finished_at` 以及所有 `steps`（每个 `StepRun` 含 `step_key`、`type`、`status`、`revision`、`attempt`、`exit_code`、`outputs`、`error_message`、`started_at`、`finished_at`）。
- **B8**: `GET /api/v1/runs/:id/steps/:step_key/logs`（需 Bearer JWT）返回 HTTP `200` 及该步骤的 `stdout`、`stderr` 日志内容与产物路径列表；支持按 `revision`、`attempt` 或单独传 `?attempt=<n>` 查询各次历史尝试的独立隔离日志。
- **B9**: `GET /api/v1/runs/:id/artifacts/*path`（需 Bearer JWT）读取该 Run 工作区（或服务端配置的持久化归档目录）中指定相对路径的产物文件内容并返回 HTTP `200`、对应 `Content-Type` 与安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Content-Disposition: attachment`）；单文件读取上限为 `16 MiB`（超限返回 HTTP `413` / `100413`）；隔离模式（`isolated_copy` / `git_worktree`）的 Worker Run 读取产物时严禁回退读取源仓库中的陈旧同名文件；路径非法或包含 `..` 穿越时返回 HTTP `400`（`100400`），产物不存在时返回 HTTP `404`（`100404`）。

### 三、基础节点执行与控制（`command` / `approval` / `cancel`）

- **B10**: `type = "command"` 节点在工作目录中执行 `with.cmd`（支持注入 `with.env`），捕获 `stdout`/`stderr` 与进程退出码 `exit_code`。退出码为 `0` 且 `outputs` 中声明的 `from = "file"` 产物均存在时置为 `succeeded`；非 `0` 或超时时按 `retry` 重试，每次重试 `attempt` 从 `1` 起严格连续递增无跳号且日志独立隔离，耗尽后置为 `failed`。
- **B11**: 遇到 `type = "approval"` 节点时，将该 `StepRun` 置为 `waiting_approval` 并按 B5 规则更新 `Run` 状态；调用 `POST /api/v1/runs/:id/steps/:step_key/approve`（需 Bearer JWT，请求体中 `approved` 为必填 `bool`，`comment` 为可选 `string`）后：同意则按 B3 提取并发布该步骤声明的 `outputs` 别名映射、节点置为 `succeeded` 并恢复调度下游；拒绝则节点置为 `failed` 并按 B6 跳过下游、结束 `Run`。
- **B12**: `POST /api/v1/runs/:id/cancel`（需 Bearer JWT）可取消处于 `pending`、`running`、`waiting_approval` 或 `waiting_input` 的执行实例：立即中止所有在途子进程与外部调用，将 `Run` 与未完成节点置为 `cancelled`，已记录日志与历史产物保留可读；并发多次取消同一 Run 时仅首次成功返回 `200`，其余严格返回 `409`（`100409`），不得产生 `500`。
- **B13**: `GET /api/v1/runs`（需 Bearer JWT）支持可选过滤 `workflow_id`（正整数）、`status`（合法 Run 状态字符串）与可选正整数 `limit`（上限 `1000`，省略时默认按安全上限 `1000` 返回），按 `(created_at DESC, id DESC)` 返回 `items`（空结果必须为 `[]` 而非 `null`，每条含 `id`、`workflow_id`、`workflow_key`、`workflow_name`、`workflow_version`、`status`、`trigger_type`、`triggered_by`、`started_at`、`finished_at`、`created_at`）与符合过滤条件的真实总条数 `total`。

### 四、Run 级单 Worker 亲和与长轮询任务协议

- **B14**: 当 Workflow 模板绑定了 `worker_id` 时，触发 Run 后该次 Run 的所有 Worker 侧步骤（含 `command`、`harness`、`agent`、`chat_turn`）固定派发至绑定 Worker 共享本地工作区，通过 HTTP 长轮询协议协作：
  - `POST /api/v1/workers/:id/poll`（Worker 凭证鉴权）长轮询领取分配给该 Worker 的下一个待执行步骤任务，返回任务载荷（`task_id`、`run_id`、`step_key`、`type`、`workspace_path`——远端 Worker 路径按声明原样下发，不被 Server 本地符号链接改写、`workspace_mode`、`fallback_clis`、物化后的 Agent/Skill/指令配置等；无任务时超时返回 `task: null`）；绝不派发已终态 Run 或已取消任务的孤儿任务单；
  - `POST /api/v1/workers/:id/tasks/:task_id/logs`（Worker 凭证鉴权）分批追加步骤 `stdout`/`stderr` 日志；任务进入终态后拒绝迟到日志上报并返回 HTTP `409`（`100409`）；
  - `GET /api/v1/workers/:id/tasks/:task_id/status`（Worker 凭证鉴权）查询任务当前状态（用于感知取消信号）；
  - `POST /api/v1/workers/:id/tasks/:task_id/complete`（Worker 凭证鉴权）上报任务终态结果（必填合法非空 `status`、`exit_code`、`stdout`/`stderr`、`output_text`、`output_json`、`changed_files`、`session_id`、`error_message`、`artifacts`），驱动状态机推进或解锁下游：
    - 校验 `artifacts` 相对路径安全且无文件/目录树冲突（如 `doc` 与 `doc/child`），校验失败返回 `400` 且原子保留任务为 `running`、不落半截文件；
    - 合并已通过 `/logs` 流式上报的日志，不丢失既有日志；
    - 报告 `status = "succeeded"` 但 `exit_code != 0` 时绝不标记成功，按失败处理；
    - 仅当本次尝试成功且数据库事务行锁 CAS 通过后才发布其 `artifacts`（事务冲突/失败绝不覆盖已有产物），失败尝试附带的产物不得污染后续重试；
    - 相同终态与一致载荷重复上报幂等返回 `200`，不同终态或冲突载荷返回 `409`（`100409`）。
- **B15**: **工作目录并发策略**：当模板 `workspace_mode = "in_place"` 时，对 `workspace_path` 做路径规范化（如去除末尾 `/.` 别名）并在数据库层强约束同一 `(worker_id, workspace_path)` 在任意时刻仅允许一个非终态 Run 运行，高并发同时触发严格仅 1 次返回 `201`，其余冲突返回 HTTP `409`（`100409`）；当 `workspace_mode = "isolated_copy"` 或 `"git_worktree"` 时，允许同一模板并发触发多个 Run，Worker 为每次 Run 准备独立隔离目录或 Git Worktree。

## Errors

### 校验与入参错误（Validation）
- **E1**: 尝试触发 `draft` 或 `archived` 状态的 Workflow 模板、模板绑定已 `revoked` 的 Worker、传入非法 `trigger_type`、缺失工作流引用的 `${params.<k>}` 参数、或 `GET /api/v1/runs` 传入非法 `workflow_id` / `status` / `limit` 过滤条件时，返回 HTTP `400` 及业务错误码 `100400`。
- **E2**: 发布为 `active` 或触发执行时发现非法 `definition`（缺失 `steps`、`key` 重复或非法标识符、未知 `type`、环依赖、引用不存在的 `depends_on`、引用非上游输出、非法 `outputs` 键名或声明、或存在绝对路径/`..` 路径穿越）时，拒绝执行并返回 HTTP `400` 及业务错误码 `100400`（指明字段路径与原因）；审批接口缺失必填 `approved` 字段、Worker 上报空 `status` 或非法/路径树冲突的 `artifacts` 时同样返回 HTTP `400`（`100400`）。

### 运行时、状态与并发错误（Runtime）
- **E3**: 调用 `/api/v1/workflows/:id/runs` 或 `/api/v1/runs/*` 未携带有效 Bearer JWT、或 Worker 使用无效/已吊销凭证调用任务接口时，返回 HTTP `401` 及业务错误码 `100401`；查询或操作不存在的 Workflow / Run / Step / Artifact 时返回 HTTP `404` 及业务错误码 `100404`。
- **E4**: 对终态（`succeeded` / `failed` / `cancelled`）实例执行审批或取消、对非 `waiting_approval` 步骤执行审批、触发 Run 时传入的 `expected_version` 与当前模板版本不一致、`in_place` 工作区并发冲突、向已终态 Worker 任务迟到上报日志或上报冲突的终态载荷时，返回 HTTP `409` 及业务错误码 `100409`。
- **E5**: `command` 节点超时、非零退出或缺少 `outputs` 声明的必填产物文件时，终止进程组、记录完整 `stdout`/`stderr` 与 `exit_code`，重试耗尽后节点置为 `failed`。

### 明确不支持 / Must Not
- Worker 上报空 `status` 时不得默认视为 `succeeded`；`exit_code != 0` 时不得标记为 `succeeded`。
- 隔离模式（`isolated_copy` / `git_worktree`）读取缺失产物时不得静默回退读取源仓库文件。
- 崩溃重启后已置 `failed` 的 Run 对应的遗留 Worker 任务绝不得被再次领取执行。

## Examples
触发研发发布流程示例：
```json
{
  "trigger_type": "manual",
  "expected_version": 2,
  "params": {
    "git_ref": "release/v1.2.0",
    "env": "prod"
  }
}
```

查询运行实例响应示例（`GET /api/v1/runs/101`）：
```json
{
  "code": 0,
  "message": "ok",
  "request_id": "req-run-101",
  "data": {
    "id": 101,
    "workflow_id": 1,
    "workflow_version": 2,
    "status": "waiting_approval",
    "steps": [
      { "step_key": "ci", "type": "command", "status": "succeeded", "revision": 1, "attempt": 1, "exit_code": 0 },
      { "step_key": "approve", "type": "approval", "status": "waiting_approval", "revision": 1, "attempt": 1 },
      { "step_key": "deploy", "type": "command", "status": "pending", "revision": 1, "attempt": 0 }
    ]
  }
}
```

## Conformance
- [workflow_execution_test.go](../../conformance/spec002_workflow_execution/workflow_execution_test.go)

## Related Docs
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [004-agent-management.md](004-agent-management.md)
