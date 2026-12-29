# Spec: Worker 节点发现与独立 CLI Agent 管理契约

## Status
Implemented

## Scope
本 spec 定义 forgeflow 的 **Worker 节点接入与 CLI 工具自动发现**（`/api/v1/workers`）以及基于本地/远程 CLI 工具的 **独立 CLI Agent 管理**（`/api/v1/agents`）可观察行为契约，采用三层模型：`Worker 节点 -> 发现的 CLI Runtime -> 逻辑 CLI Agent 档案`。

**不定义**：
- Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- 平台自带的 LLM API 对话型 AI 小助手（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 工作流 Run 执行期的 Worker 任务拉取与工作区隔离注入（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- 前端页面布局与视觉样式细节。

## Goal
将部署在用户本地或远程环境中的 Coding Agent CLI（如 `claude`、`codex`、`opencode`、`gemini`）通过 Worker 节点自动发现并注册到平台，再将其抽象为绑定到指定 Worker 节点及该节点已发现 CLI 工具，并可配置 `Skills`、`AGENTS.md`、`system_prompt` 与权限模式的独立 CLI Agent 资产（完全复用宿主机 CLI 登录态，平台不托管 CLI 密钥）。

## Invariants
- **I1**: 平台不托管 CLI Agent 的模型密钥；请求体中递归检测出任何明文 `api_key`/`apikey`（忽略大小写）一律拒绝。
- **I2**: 一次性 `enroll_token` 消费后立即失效，数据库仅存 `worker_token` 哈希；已吊销的 Worker 凭证立即可感知失效（401）。
- **I3**: 内置本地 Worker 及仍被任意业务资源（工作流模板、CLI Agent、AI 小助手会话或活跃 Run）引用的 Worker 不可被删除（409），防止静默退化回 Server 本机执行或写入。

## Behavior

### 一、Worker 节点接入、发现与生命周期管理

- **B1**: `POST /api/v1/workers/enroll-tokens`（需 Bearer JWT）生成一次性节点接入 Token（默认 15 分钟有效），支持可选 `note` 与预设 `labels`（`[]string`），安装命令地址优先使用服务端配置的 `worker.public_url`（`FORGEFLOW_PUBLIC_URL`），不盲信客户端可控的 `Host` 头，返回 HTTP `201` 及 `{ "id", "token", "expires_at", "install_command" }`。
- **B2**: `POST /api/v1/workers/enroll`（无需用户 JWT，使用一次性 `enroll_token` 鉴权）完成 Worker 注册：接收 `enroll_token`、`name`、`labels`（`[]string`）、`host_info`（object，如 `os`/`arch`/`hostname`）、`work_root`（string）及本机扫描发现的 `runtimes` 数组（每项含 `cli_type`、`binary_path`、`version`、`available`、`custom_command`）。校验一次性 Token 有效且未过期/未使用后，将其标为已消费，创建持久化 Worker 记录并签发唯一 `worker_token`（数据库仅存哈希），返回 HTTP `201` 及 `{ "worker_id", "worker_token", "worker" }`。
- **B3**: `POST /api/v1/workers/:id/heartbeat`（需 `Authorization: Bearer <worker_token>` 节点凭证鉴权）刷新节点 `last_heartbeat_at` 并全量更新最新发现的 `runtimes` 列表与 `labels`/`host_info`/`work_root`，返回 HTTP `200` 及更新后的 Worker 概要。
- **B4**: 节点管理查询与吊销（需用户 Bearer JWT）：
  - `GET /api/v1/workers` 支持可选 `status`（`online` | `offline` | `revoked`）与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全部匹配 Worker（空为 `[]`，实时依据心跳超时计算 `online`/`offline`，含发现的 `runtimes` 列表与 `is_builtin` 标记）与 `total`。
  - `GET /api/v1/workers/:id` 返回单个 Worker 详情。
  - `POST /api/v1/workers/:id/revoke` 吊销该 Worker 凭证并将其状态置为 `revoked`，同时取消该节点上排队/在途任务；此后该节点携带旧 `worker_token` 调用心跳或拉取任务均返回 `401`，且已吊销节点不可用于发布或触发新 Run（返回 `400`）。
  - `DELETE /api/v1/workers/:id` 删除未被引用的非内置 Worker 记录，返回 HTTP `200`；若为内置本地 Worker 或仍被工作流模板、CLI Agent、AI 小助手会话或活跃 Run 引用，拒绝删除并返回 HTTP `409`（`100409`）。

### 二、独立 CLI Agent 管理（三层模型）

- **B5**: `POST /api/v1/agents`（需 Bearer JWT）创建独立 CLI Agent 档案，接收合法 JSON 请求体（大小上限 2 MiB）：
  - 仅支持固定节点绑定（`binding_mode` 固定为 `"pinned"`；缺省时服务端自动设为 `"pinned"`，若显式传入非 `"pinned"` 值如 `"dynamic"` 则按 E2 返回 `400`）。
  - 必填非空 `name`、必填 `worker_id`（必须指向已存在的 Worker）、必填 `cli_type`（必须是该目标 Worker 已发现的 `runtimes` 列表中的某一项 `cli_type`，不允许传入该节点未发现的自定义 CLI 类型）。
  - `key` 为可选字段：若调用方未传或留空，服务端自动生成全局唯一随机标识符（如 `agent-xxxxxxxx`）；若显式传入则校验格式（2-64 位字母数字及 `-`/`_`）且唯一。
  - 可选 `description`、`skill_keys`（`[]string`，校验所引用 Skill 均存在）、`agents_md`（string，自定义 `AGENTS.md` 正文）、`system_prompt`（string）、`permission_mode`（`"readonly"` | `"write_paths"` | `"full_auto"`，默认 `"write_paths"`）、`extra_args`（`[]string`）。
  - 同一个 Worker 上的同一个已发现 CLI 工具可创建多个不同 `key`、不同职责与不同 Skill/提示词配置的逻辑 Agent。
  - 返回 HTTP `201` 及完整 CLI Agent DTO（含 `skill_keys`、绑定节点概要等）。
- **B6**: `GET /api/v1/agents`（需 Bearer JWT）支持可选 `keyword`、`cli_type`、`worker_id` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全部匹配 CLI Agent 列表 `items`（空结果必须为 `[]` 而非 `null`）与 `total`。
- **B7**: `GET /api/v1/agents/:id` 与 `PUT /api/v1/agents/:id`（需 Bearer JWT）按 ID 查询或更新 CLI Agent（同样仅支持固定节点绑定，校验目标 Worker 存在以及 `skill_keys` 合法性；当保持原有 `(worker_id, cli_type)` 不变时，允许在节点心跳短时未上报该 CLI 期间仍可更新名称/描述/Skill/提示词等非绑定字段并返回 `200`，仅当变更 `worker_id` 或 `cli_type` 时强制校验目标 `cli_type` 存在于节点当前已发现 `runtimes` 中），返回 HTTP `200` 及完整 DTO；`DELETE /api/v1/agents/:id`（需 Bearer JWT）删除指定 CLI Agent，返回 HTTP `200`。

## Errors

### 校验与入参错误（Validation）
- **E2**: 使用不存在、已过期或已使用的一次性 `enroll_token` 注册 Worker，或创建/更新 CLI Agent 时请求体超过 2 MiB、缺失必填字段（`name`/`worker_id`/`cli_type`）、传入不支持的 `binding_mode`（非 `"pinned"`）、引用不存在的 `worker_id`、新建或变更绑定时 `cli_type` 不在目标 Worker 已发现的 `runtimes` 中、包含非法 `permission_mode`、引用不存在的 `skill_keys`、或载荷中递归检测出任何明文 `api_key`/`apikey`（忽略大小写）字段时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用管理端 `/api/v1/workers*` 或 `/api/v1/agents*` 未携带有效用户 Bearer JWT 时，或 Worker 使用无效/已吊销 `worker_token` 调用心跳接口时，返回 HTTP `401` 及业务错误码 `100401`。
- **E3**: 查询、更新、吊销或删除不存在的 Worker ID 或 Agent ID 时返回 HTTP `404`（`100404`）；创建重复 `key` 的 CLI Agent 或删除内置/仍被工作流模板、CLI Agent、AI 小助手会话或活跃 Run 引用的 Worker 返回 HTTP `409`（`100409`）。

### 明确不支持 / Must Not
- 不支持 `dynamic` 等非 `"pinned"` 绑定模式。
- 禁止 CLI Agent 载荷夹带任意层级的明文 `api_key`/`apikey` 字段。
- 禁止静默删除仍被引用的 Worker（避免将远程任务或远端仓库 Spec 写入静默降级到 Server 本机）。

## Examples
创建固定节点绑定的 CLI Agent 请求：
```json
{
  "key": "mac-claude-coder",
  "name": "Mac 研发编码 Claude",
  "description": "使用本机已登录的 Claude Code CLI 进行 Go 研发",
  "binding_mode": "pinned",
  "worker_id": 1,
  "cli_type": "claude",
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
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [005-skill-management.md](005-skill-management.md)
  - [006-ai-assistant.md](006-ai-assistant.md)
