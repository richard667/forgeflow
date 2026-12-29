# Spec: Worker 节点发现、目录安全围栏与跨节点 CLI Agent 管理契约

## Status
Partially implemented (待按 RFC 001/004 落地)

## Scope
本 spec 定义 forgeflow 的 **Worker 节点接入、CLI 自动发现与宿主机目录白名单围栏（`allowed_roots`）**（`/api/v1/workers`），以及与单台机器解耦的 **逻辑 CLI Agent 角色档案管理**（`/api/v1/agents`）可观察行为契约。

**不定义**：
- Project 代码仓库绑定与 Worker 代理 Spec/Git 访问（见 [007-project-management.md](007-project-management.md)）。
- Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- 平台单例 Spec 需求小助手（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 工作流 Run 执行期的 Worker 任务拉取与隔离注入（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。

## Goal
将部署在团队本地或远程机器上的 Coding Agent CLI（`claude`、`codex`、`opencode`、`gemini`）通过 Worker 自动发现并在 `allowed_roots` 安全边界内受控调度；同时将 CLI Agent 抽象为以 `cli_type` 为核心、可跨任意节点复用的独立研发角色资产（可选限定特定 Worker），完全复用宿主机 CLI 登录态。

## Invariants
- **I1**: 平台不托管 CLI Agent 的模型密钥；请求体中递归检测出任何明文 `api_key`/`apikey`（忽略大小写）一律拒绝。
- **I2**: 一次性 `enroll_token` 消费后立即失效，数据库仅存 `worker_token` 哈希；已吊销的 Worker 凭证立即可感知失效（`401`）。
- **I3**: Worker 声明的 `allowed_roots` 构成该节点的硬文件系统安全边界，任何仓库访问、Spec 读写或 Worktree 操作均不得越出该目录列表。
- **I4**: 内置本地 Worker 及仍被任意 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 不可被删除（`409`）。

## Behavior

### 一、Worker 节点接入、发现与安全围栏管理

- **B1**: `POST /api/v1/workers/enroll-tokens`（仅 `admin` 角色，普通成员按 E4 返回 `403`）生成一次性节点接入 Token（默认 15 分钟有效），支持可选 `note` 与预设 `labels`（`[]string`），安装命令地址优先使用服务端配置的 `worker.public_url`（`FORGEFLOW_PUBLIC_URL`），不盲信客户端可控的 `Host` 头，返回 HTTP `201` 及 `{ "id", "token", "expires_at", "install_command" }`。
- **B2**: `POST /api/v1/workers/enroll`（无需用户 JWT，使用一次性 `enroll_token` 鉴权）完成 Worker 注册：接收 `enroll_token`、`name`、`labels`（`[]string`）、`host_info`（object）、`work_root`（string）、可选 `allowed_roots`（`[]string`，规范绝对路径列表；省略时默认为 `[work_root]`）、可选 `max_concurrency`（正整数，默认 `4`，允许范围 `1..64`，用于单机真并行执行多 Worktree/多步骤任务）及本机扫描发现的 `runtimes` 数组（每项含 `cli_type`、`binary_path`、`version`、`available`）。校验一次性 Token 有效后标记已消费，创建持久化 Worker 记录并签发唯一 `worker_token`（数据库仅存哈希），返回 HTTP `201` 及 `{ "worker_id", "worker_token", "worker" }`。
- **B3**: `POST /api/v1/workers/:id/heartbeat`（需 `Authorization: Bearer <worker_token>` 鉴权）刷新 `last_heartbeat_at` 并全量更新最新 `runtimes`、`allowed_roots`、`max_concurrency`、`active_tasks`、`labels`/`host_info`/`work_root`，返回 HTTP `200` 及更新后的 Worker 概要。
- **B4**: Worker 查询与运维管理：
  - `GET /api/v1/workers` 与 `GET /api/v1/workers/:id`（任意已登录成员可读）：支持可选 `status`（`online` | `offline` | `revoked`）与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配 Worker（空为 `[]`，含 `allowed_roots`、`max_concurrency`、`active_tasks`、`runtimes` 与 `is_builtin`）与 `total`。
  - `POST /api/v1/workers/:id/revoke`（仅 `admin`）：吊销该 Worker 凭证并置为 `revoked`，取消该节点排队/在途任务；旧凭证后续请求均返回 `401`。
  - `DELETE /api/v1/workers/:id`（仅 `admin`）：删除未被引用的非内置 Worker 并返回 `200`；若为内置 Worker 或仍被 `Project`、指定 `pinned_worker_id` 的 CLI Agent 或活跃 Run 引用，返回 HTTP `409`（`100409`）。

### 二、跨节点可复用 CLI Agent 档案管理

- **B5**: `POST /api/v1/agents`（需 Bearer JWT）创建逻辑 CLI Agent 角色档案（请求体上限 `2 MiB`）：
  - 必填去空白后非空 `name`、必填 `cli_type`（允许集合：`claude` | `codex` | `opencode` | `gemini`）。
  - `key` 为可选字段：未传或留空时由服务端自动生成全局唯一随机标识符（如 `agent-xxxxxxxx`）；显式传入时校验格式（2–64 位字母数字及 `-`/`_`）且唯一。
  - 可选 `pinned_worker_id`（默认 `null`，表示跨任意安装了该 `cli_type` 的 Worker 复用；若传入非空 ID，则校验目标 Worker 存在、未 `revoked` 且当前已发现对应的 `cli_type`）。
  - 可选 `description`、`skill_keys`（`[]string`，校验所引用 Skill 均存在）、`agents_md`（string）、`system_prompt`（string）、`permission_mode`（`"readonly"` | `"write_paths"` | `"full_auto"`，默认 `"write_paths"`）、`extra_args`（`[]string`）。
  - 同一种 `cli_type` 可创建多个不同 `key`、不同职责与不同 Skill/提示词配置的角色 Agent。
  - 返回 HTTP `201` 及完整 CLI Agent DTO（含 `cli_type`、`pinned_worker_id`、`skill_keys` 等）。
- **B6**: `GET /api/v1/agents`（需 Bearer JWT）支持可选 `keyword`、`cli_type`、`pinned_worker_id` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配列表 `items`（空为 `[]`）与 `total`。
- **B7**: `GET /api/v1/agents/:id` 与 `PUT /api/v1/agents/:id`（需 Bearer JWT）查询或更新 CLI Agent（校验 `name`/`cli_type`/`permission_mode`/`skill_keys` 与 `pinned_worker_id`；当保持原有非空 `(pinned_worker_id, cli_type)` 不变时，允许节点短时未上报该 CLI 期间仍可更新名称/Skill/提示词并返回 `200`），返回 HTTP `200` 及完整 DTO；`DELETE /api/v1/agents/:id` 删除指定 CLI Agent，返回 HTTP `200`（不影响已锁快照的历史 Run）。

## Errors

### 校验与入参错误（Validation）
- **E2**: 使用无效/过期/已消费的 `enroll_token` 注册 Worker、注册/心跳上报非法 `allowed_roots`（非绝对路径或含 `..`）或非法 `max_concurrency`（不在 `1..64`）；或创建/更新 CLI Agent 时请求体超 2 MiB、缺失必填项（`name`/`cli_type`）、传入不支持的 `cli_type` 或已移除的旧字段 `binding_mode`/`worker_id`、设置不存在或已 `revoked` 或未发现目标 `cli_type` 的 `pinned_worker_id`、非法 `permission_mode`、引用不存在的 `skill_keys`、或载荷递归检测出任意明文 `api_key`/`apikey` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用 `/api/v1/workers*` 或 `/api/v1/agents*` 未携带有效 Bearer JWT，或 Worker 使用无效/已吊销 `worker_token` 调用心跳接口时，返回 HTTP `401`（`100401`）。
- **E3**: 查询、更新、吊销或删除不存在的 Worker ID 或 Agent ID 返回 HTTP `404`（`100404`）；创建重复 `key` 的 Agent 或删除内置/仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 返回 HTTP `409`（`100409`）。
- **E4**: 非 `admin` 成员调用 `POST /api/v1/workers/enroll-tokens`、`POST /api/v1/workers/:id/revoke` 或 `DELETE /api/v1/workers/:id` 时，返回 HTTP `403` 及业务错误码 `100403`。

### 明确不支持 / Must Not
- 禁止 CLI Agent 载荷夹带任意层级的明文 `api_key`/`apikey` 字段。
- 不再接受旧版强制单节点绑定字段 `binding_mode` 与必填 `worker_id`。
- 禁止静默删除仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker。

## Examples
创建跨节点可复用的逻辑 CLI Agent 请求（`POST /api/v1/agents`）：
```json
{
  "key": "go-coder",
  "name": "Go 研发编码 Agent",
  "description": "可在任意安装了 Claude Code 的 Worker 上执行的 Go 后端编码角色",
  "cli_type": "claude",
  "pinned_worker_id": null,
  "skill_keys": ["go-code-review"],
  "agents_md": "# Project Rules\n严格遵循 handler -> service -> dal 单向依赖。",
  "system_prompt": "你是资深 Go 工程师，修改代码后务必运行单测。",
  "permission_mode": "write_paths",
  "extra_args": ["--model", "sonnet"]
}
```

## Conformance
- [agent_management_test.go](../../conformance/spec004_agent_management/agent_management_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
