# Spec: AI 小助手管理与独立多会话对话契约

## Status
Implemented

## Scope
本 spec 定义 forgeflow 平台自带的「AI 小助手」独立模块 HTTP API（`/api/v1/assistants`），覆盖：
1. 用户自主配置 LLM 接入信息（`provider`、`base_url`、`model`、`api_key`、`system_prompt` 及绑定的平台 `Skills`）与服务端加密存储/脱敏边界。
2. 每个 AI 小助手的多会话持久化独立聊天能力（支持标准 JSON 回复与 SSE 流式输出）。
3. 绑定本地代码仓库的 Spec 文档列表与安全落盘能力。

**不定义**：
- 基于本地/远程 Worker CLI 的独立 CLI Agent 管理（见 [004-agent-management.md](004-agent-management.md)）。
- Skill 管理 CRUD（见 [005-skill-management.md](005-skill-management.md)）。
- 工作流节点通过 `with.assistant_ref` 引用 AI 小助手的执行契约（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。

## Goal
为用户提供开箱即用的平台级 AI 对话小助手：自主配置模型端点与 API Key（服务端加密托管、永不回显明文），绑定 Skill 后即可独立多会话聊天，同时也能将定稿 Spec 安全写入本地仓库或无缝嵌入工作流节点使用。

## Invariants
- **I1**: 托管的 `api_key` 在数据库中使用 AES-256-GCM 密文存储，任何 DTO、日志与错误消息中严禁回显明文密钥。
- **I2**: 仓库 Spec 写入严格限制在绑定的本地工作区目录内，禁止路径穿越、禁止通过符号链接（symlink）逃逸工作区，且远端 Worker 目标严禁静默写入 Server 本地磁盘。
- **I3**: 模型调用失败、流式中断或缺少凭据时，绝不持久化半截失败消息。

## Behavior
- **B1**: `POST /api/v1/assistants`（需 Bearer JWT）创建 AI 小助手，接收合法 JSON 请求体：必填非空 `name`、合法 `provider`（`openai_compatible` | `anthropic` | `huggingface`）、非空 `model`；`key` 为可选字段（未传或留空时由服务端自动生成全局唯一随机标识符，如 `assistant-xxxxxxxx`）；可选 `description`、`base_url`（仅允许 `http`/`https` 协议并校验防 SSRF 规则）、`api_key`（用户直接配置的密钥，服务端必须使用 AES-256-GCM 加密后存库）、`api_key_env`（可选环境变量名兜底，禁止读取 `FORGEFLOW_*`、`DATABASE_URL` 等平台敏感变量）、`system_prompt`、`temperature`、`max_tokens`、`workspace_path`（可选，绑定的本地代码仓库/项目目录路径，用于直接将生成的 Spec 写入仓库）、`spec_dir`（可选，Spec 输出相对子目录，默认 `"docs/specs"`）、`skill_keys`（`[]string`：若请求未传 `skill_keys` 字段，服务端自动确保平台内置 `grill-me` 需求访谈 Skill 存在并默认绑定；若显式传入空数组 `[]` 则不绑定；若传入自定义列表则校验均存在，且包含 `"grill-me"` 时按需自动初始化）。返回 HTTP `201` 及完整 Assistant DTO，响应中**严禁回显明文 `api_key`**，仅返回 `has_api_key`（bool）与脱敏掩码 `api_key_masked`（如 `sk-****1234`）。
- **B2**: `GET /api/v1/assistants`（需 Bearer JWT）支持可选 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全部匹配小助手列表 `items`（空结果必须为 `[]` 而非 `null`，均脱敏不含明文 `api_key`）与 `total`。
- **B3**: `GET /api/v1/assistants/:id` 与 `PUT /api/v1/assistants/:id`（需 Bearer JWT）按 ID 查询或更新 AI 小助手（更新时若未传 `api_key` 或为空字符串则保留原加密密钥；传非空 `api_key` 则重新加密轮换；传 `clear_api_key: true` 则清空已存密钥），返回 HTTP `200` 及脱敏 DTO；`DELETE /api/v1/assistants/:id`（需 Bearer JWT）删除指定小助手及其独立会话记录，返回 HTTP `200`。
- **B4**: 独立会话管理（需 Bearer JWT）：
  - `POST /api/v1/assistants/:id/sessions` 创建新会话（可选 `title`、`worker_id`、`workspace_path`、`spec_dir`，默认由首条消息或系统自动命名；未显式传入 `spec_dir` 时继承小助手自定义的 `spec_dir`），返回 HTTP `201` 及会话 DTO。
  - `PUT /api/v1/assistants/:id/sessions/:session_id` 支持**部分字段更新**会话的标题或绑定节点/目录（`title`、`worker_id`、`workspace_path`、`spec_dir`；例如仅传 `title` 时不得清空原有的 `worker_id`/`workspace_path`/`spec_dir`），返回 HTTP `200` 及更新后的会话 DTO。
  - `GET /api/v1/assistants/:id/sessions` 按 `(updated_at DESC, id DESC)` 返回该小助手的全部会话列表 `items`（空为 `[]`）与 `total`。
  - `GET /api/v1/assistants/:id/sessions/:session_id/messages` 按时间正序返回该会话的全部历史消息（每条含 `id`、`role`、`content`、`thinking`、`tool_calls`、`created_at`）。
  - `DELETE /api/v1/assistants/:id/sessions/:session_id` 删除指定会话及消息，返回 HTTP `200`。
- **B5**: `POST /api/v1/assistants/:id/sessions/:session_id/messages`（需 Bearer JWT）向会话发送消息 `{ "content": "...", "stream": false|true }`：
  - 同一会话具备互斥保护：并发向同一会话发送消息时拒绝并发请求并返回 HTTP `409`（`100409`），避免历史顺序交错。
  - 无论 `stream` 为 `false` 还是 `true`，均豁免较短的全局 HTTP `WriteTimeout`/`RequestTimeout`，按推理超时上下文控制。
  - 服务端将小助手的 `system_prompt` 与所绑定 `Skills` 的正文指令拼装为系统上下文，连同历史消息与本条用户消息调用目标 LLM 端点（内存中解密 `api_key` 或读取 `api_key_env`，严禁日志打印明文密钥）。
  - 当 `stream` 为 `false`（默认）时，持久化用户消息与 AI 回复（含提取到的 `thinking` 与 `tool_calls`）并返回 HTTP `200` JSON（`data` 含 `user_message`、`assistant_message`、`session`）。
  - 当 `stream` 为 `true`（或请求头 `Accept: text/event-stream`）时，以端到端真流式方式向上游发起流式推理并返回 `Content-Type: text/event-stream` SSE 流，实时推送 `event: thinking`（模型思考/推理增量，如有）、`event: tool_call`（工具调用增量/条目，如有）、`event: delta`（正文文本增量），并在完成后持久化双方消息（含 `thinking` 与 `tool_calls`）且推送 `event: done`（包含最终完整消息对象）；若已输出 SSE 响应头后上游返回流内错误帧或异常提前截断（EOF），推送 `event: error` 且不得持久化半截消息。
- **B6**: 绑定仓库 Spec 读写管理（需 Bearer JWT）：
  - `GET /api/v1/assistants/:id/specs` 支持可选 `?session_id=<id>`、`?worker_id=<id>` 或 `?workspace_path=...&spec_dir=...` 参数（优先取会话绑定的目录，回退至小助手默认目录），列出 `<workspace_path>/<spec_dir>` 下已有的 Markdown Spec 文件清单 `items`（按文件名正序，未配置目录或目录尚不存在时返回空数组 `[]`）。
  - `POST /api/v1/assistants/:id/specs` 接收 `{ "filename": "007-feature.md", "content": "# Spec...", "session_id": <可选>, "worker_id": <可选>, "workspace_path": "<可选>", "spec_dir": "<可选>" }`，将 Spec 内容直接写入目标本地仓库目录 `<workspace_path>/<spec_dir>/<filename>`（自动创建子目录），返回 HTTP `200` 及 `{ "relative_path", "absolute_path", "bytes_written" }`；若未指定有效目录、目标绑定为远端 Worker（无论是会话绑定还是显式 `worker_id`）、`filename`/`spec_dir` 包含 `..`/绝对路径、或 `spec_dir`/目标文件经符号链接（symlink）逃逸工作区，一律按 E2 返回 `400` 且不在本机落盘。

## Errors

### 校验与入参错误（Validation）
- **E2**: 创建/更新小助手缺失必填字段、包含非法 `provider`、非法 `base_url`（非 `http`/`https` 或命中防 SSRF 黑名单）、禁止读取的平台敏感 `api_key_env`、引用不存在的 `skill_keys`，发送消息时 `content` 为空，或写入 Spec 时未配置有效本地目录、目标绑定远端 Worker、路径包含 `..`/绝对路径或符号链接（symlink）逃逸工作区时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用 `/api/v1/assistants*` 未携带或携带无效 Bearer JWT 时，返回 HTTP `401` 及业务错误码 `100401`。
- **E3**: 查询、更新、删除或对话不存在的小助手或会话 ID 时，返回 HTTP `404`（`100404`）；创建重复 `key` 的小助手或向同一会话并发发送消息时返回 HTTP `409`（`100409`）。
- **E4**: 发送消息时既未配置托管 `api_key` 也未配置有效 `api_key_env`（严禁匿名直连上游）、或上游 LLM 端点返回错误/流式中断/超时时，不得写入半截失败消息，在未发送 SSE 响应头前返回 HTTP `503`（`100503`）或 `504`（`100504`）（已进入 SSE 流则推送 `event: error`），且对外错误消息仅返回分类摘要、不得透传上游原始响应体或明文密钥。

### 明确不支持 / Must Not
- 严禁在未配置有效 API 凭据时匿名调用上游 LLM 端点。
- 严禁将绑定远端 Worker 的 Spec 写入请求静默落盘到 Server 本地目录。
- 严禁在响应 DTO、SSE 事件或错误消息中暴露明文 `api_key`。

## Examples
创建 AI 小助手请求：
```json
{
  "key": "req-helper",
  "name": "需求分析小助手",
  "description": "日常对话与需求澄清助手",
  "provider": "openai_compatible",
  "base_url": "https://api.openai.com/v1",
  "model": "gpt-4o-mini",
  "api_key": "sk-demo-secret-1234",
  "system_prompt": "你是资深研发需求分析助手。",
  "skill_keys": ["go-code-review"]
}
```

## Conformance
- [ai_assistant_test.go](../../conformance/spec006_ai_assistant/ai_assistant_test.go)

## Related Docs
- Related Specs:
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [004-agent-management.md](004-agent-management.md)
  - [005-skill-management.md](005-skill-management.md)
