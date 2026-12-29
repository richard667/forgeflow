# Spec: 单实例仓库级 Spec 需求小助手与成员隔离会话契约

## Status
Partially implemented (待按 RFC 002/004 落地)

## Scope
本 spec 定义 forgeflow 平台内置的**全局单实例「Spec 需求小助手」**（`/api/v1/assistant`）与**按团队成员隔离的多会话仓库级对话**（`/api/v1/assistant/sessions*`）可观察契约，覆盖：

1. 全局单实例小助手配置（支持默认 **Worker CLI `spec_only` 驱动模式** 与可选精简 **`llm_api` 模式**，默认自动绑定 `grill-me` Skill）。
2. 按登录用户（`owner_user_id`）隔离的多会话管理与 `Project` 仓库绑定。
3. 端到端真流式对话（SSE 实时推送 `thinking`、`tool_call`、`tool_result`、`delta`、`done`、`error`）与 `spec_only` 物理写边界保护。

**不定义**：
- Project 仓库 CRUD 与经由 Worker 代理的 Spec 列表/读取/手动保存接口（见 [007-project-management.md](007-project-management.md)）。
- Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- Workflow 编排与执行（小助手职责严格限定在需求访谈与编写 Spec，不内置或自动触发 Workflow；见 [002-workflow-execution.md](002-workflow-execution.md)）。

## Goal
为用户提供真正能“读懂本地或远程代码仓库、用 `grill-me` 精准追问、实时展示思考与工具调用、并将定稿 Spec 直接写入仓库 `<spec_dir>`”的仓库级需求小助手，同时保留无 CLI 时的精简 LLM API 备选模式。

## Terms
- **Spec Assistant（需求小助手）**：平台全局唯一的配置实体（固定单实例），所有团队成员共享配置，各自拥有独立隔离的对话会话。
- **`spec_only` 权限模式**：`cli` 模式下强制生效的受控权限——开放仓库代码只读访问，但仅允许创建或修改目标 `<spec_dir>/**` 下的 `.md` 文件。

## Invariants
- **I1**: `cli` 模式下严格执行 `spec_only` 物理写边界：任何落在 `<spec_dir>/**.md` 之外的文件增删改（含符号链接逃逸）必须在回合结束前由 Worker 自动还原并标记失败，绝不污染代码仓库；同一 `repo_path` 上多个 `cli` 会话并发回合在 Worker 侧按 `repo_path` 轻量串行排队，确保 `written_specs` 归属精确不串台，且不阻塞该仓库在独立 `git_worktree` 中并行执行的 Workflow Run。
- **I2**: 小助手会话按 `owner_user_id` 强隔离：任意成员（含 `admin`）均只能查询、续聊、更新与删除属于自己的会话。
- **I3**: 同一会话任意时刻至多处理一条在途消息（并发发送返回 `409`）；推理失败、Worker 离线或流中断时绝不持久化半截失败消息，且客户端断开 SSE 时联动取消在途 Worker 任务。
- **I4**: `llm_api` 模式的托管 `api_key` 使用 AES-256-GCM 密文存储，任何 DTO、日志、SSE 事件与错误消息中严禁回显明文密钥。

## Behavior

### 一、全局单实例小助手配置

- **B1**: `GET /api/v1/assistant`（任意已登录成员可读）返回 HTTP `200` 及平台唯一的 Spec 小助手配置 DTO：
  - 首次访问或服务启动时自动确保默认配置存在：`mode = "cli"`、`cli_type = "claude"`、内置 `grill-me` Skill 已初始化并默认绑定在 `skill_keys` 中；
  - 响应字段含 `mode`、`name`、`cli_type`、`extra_args`、`provider`、`base_url`、`model`、`has_api_key`、`api_key_masked`、`api_key_env`、`system_prompt`、`temperature`、`max_tokens`、`skill_keys`、`updated_at`（严禁回显明文 `api_key`）。
- **B2**: `PUT /api/v1/assistant`（仅 `admin` 角色，普通成员按 E1 返回 `403`）更新全局小助手配置并返回 HTTP `200` 及脱敏 DTO：
  - 必填合法 `mode`（`"cli"` | `"llm_api"`）、去空白后非空 `name`；可选 `system_prompt`、`skill_keys`（引用不存在的 Skill 返回 `400`；包含 `"grill-me"` 时按需自动初始化内置 Skill）。
  - 当 `mode = "cli"` 时：必填合法 `cli_type`（`claude` | `codex` | `opencode` | `gemini`），可选 `extra_args`（`[]string`）。
  - 当 `mode = "llm_api"` 时：必填合法 `provider`（**仅允许 `"openai_compatible"` | `"anthropic"`**，不再支持 `"huggingface"`）、必填非空 `model`；可选符合防 SSRF 规则的 `base_url`；可选 `api_key`（传非空值重新 AES-256-GCM 加密轮换，留空保留原密钥，传 `clear_api_key: true` 清空）、可选经平台敏感环境变量黑名单校验的 `api_key_env`、`temperature`、`max_tokens`。

### 二、成员隔离的多会话管理

- **B3**: 个人会话管理（需 Bearer JWT，仅作用于当前登录用户本人会话，跨用户访问按 E1 返回 `403`）：
  - `POST /api/v1/assistant/sessions` 创建新会话（可选 `title`、`project_id`、`spec_dir`；未传 `spec_dir` 时在运行时继承 `Project.spec_dir`），返回 HTTP `201` 及会话 DTO（含 `id`、`title`、`project_id`、`spec_dir`、`cli_session_id`、`created_at`、`updated_at`）。
  - `GET /api/v1/assistant/sessions` 按 `(updated_at DESC, id DESC)` 返回当前用户的全部会话列表 `items`（空为 `[]`）与 `total`。
  - `PUT /api/v1/assistant/sessions/:session_id` 支持**部分字段更新** `title`、`project_id`、`spec_dir`（例如仅改 `title` 时保留既有 `project_id`/`spec_dir`；切换 `project_id` 时清空旧 `cli_session_id` 避免跨仓库串会话），返回 HTTP `200` 及更新后的会话 DTO。
  - `GET /api/v1/assistant/sessions/:session_id/messages` 按时间正序返回该会话全部历史消息（每条含 `id`、`role`、`content`、`thinking`、`tool_calls`、`written_specs`、`created_at`）。
  - `DELETE /api/v1/assistant/sessions/:session_id` 删除本人指定会话及消息，返回 HTTP `200`。

### 三、仓库级真流式对话（CLI 模式 & 精简 LLM API 模式）

- **B4**: `POST /api/v1/assistant/sessions/:session_id/messages`（需 Bearer JWT，校验会话归属）向会话发送消息 `{ "content": "...", "stream": false|true }`：
  - 同一会话具备并发互斥保护（已有在途消息时拒绝并发请求返回 `409`）；豁免较短的全局 HTTP `WriteTimeout`/`RequestTimeout`。
  - **`mode = "cli"`（默认推荐）**：
    - 要求该会话已绑定有效 `project_id`，且目标 Project 所属 Worker 在线、未 `revoked`、已发现所配 `cli_type`，且目标 Project 当前无运行中的 `in_place` Run（否则 `409`）；
    - Server 向目标 Worker 下发 `assistant_turn` 任务（附带 `repo_path`、有效 `spec_dir`、小助手 `system_prompt` 与 `Skills` 快照、及已有 `cli_session_id` 用于原生 `--resume` 续接，失败时回退为历史上下文拼接）；
    - Worker 执行前按 `repo_path` 轻量串行化同仓库的并发 `assistant_turn`（避免多人同时聊不同 Spec 时互相污染 `written_specs` 审计，且不影响并行 `git_worktree` Workflow Run），临时物化 `Skills`（结束后精确清理还原），在 `stream = true`（或 `Accept: text/event-stream`）时通过结构化事件通道实时转发 SSE：`event: thinking`、`event: tool_call`、`event: tool_result`、`event: delta`；
    - 回合结束时 Worker 审计仓库文件变更：严格校验所有变更均位于 `<spec_dir>/**.md` 且无符号链接逃逸（越界则还原并失败），将合法创建/更新的 Spec 相对路径列表汇总为 `written_specs`；
    - Server 事务落库 `user_message`、`assistant_message`（含 `thinking`、`tool_calls`、`written_specs`）及最新 `cli_session_id`，在 JSON 响应或 SSE `event: done` 中返回完整消息、会话对象与 `written_specs`（供前端提供“基于此 Spec 发起 Workflow”快捷跳转）。
  - **`mode = "llm_api"`（可选轻量模式）**：
    - 校验已配置托管 `api_key` 或有效 `api_key_env`（严禁匿名直连），将 `system_prompt` 与绑定 `Skills` 拼装为系统上下文连同历史消息调用上游 LLM，支持 JSON 或真流式 SSE（`thinking` / `delta` / `done` / `error`）；
    - 产出的 Spec 可通过 [007-project-management.md](007-project-management.md) 的 `POST /api/v1/projects/:id/specs` 经由 Worker 安全写入本地或远程项目仓库。

## Errors

### 校验与入参错误（Validation）
- **E2**: 更新配置时缺失必填字段、传入非法 `mode`/`cli_type`/`provider`（含已移除的 `huggingface`）、命中 SSRF 黑名单的 `base_url`、被禁的平台敏感 `api_key_env`、引用不存在的 `skill_keys`；创建/更新会话引用不存在的 `project_id` 或非法 `spec_dir`（含 `..`/绝对路径）；或发送空消息、`cli` 模式下未绑定 `project_id` 即发送消息时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 未携带有效 Bearer JWT 返回 HTTP `401`（`100401`）；非 `admin` 成员调用 `PUT /api/v1/assistant`、或任意用户查询/更新/删除/对话不属于自己的会话时返回 HTTP `403`（`100403`）。
- **E3**: 会话不存在返回 HTTP `404`（`100404`）；向同一会话并发发送消息，或 `cli` 模式下目标 Project 正存在运行中的 `in_place` Run 冲突时，返回 HTTP `409`（`100409`）。
- **E4**: `cli` 模式下目标 Worker 离线/未安装对应 `cli_type`/回合超时/触发 `spec_only` 越界写保护，或 `llm_api` 模式下缺少有效 API 凭据/上游 LLM 失败/流中断/超时时，绝不持久化半截消息，在未发送 SSE 响应头前返回 HTTP `503`（`100503`）或 `504`（`100504`）（已进入 SSE 流则推送 `event: error`），且对外仅返回脱敏后的分类摘要。

### 明确不支持 / Must Not
- 不再支持多小助手档案（`/api/v1/assistants` 复数接口）与 `huggingface` 模型提供商。
- 严禁在 `cli` 模式下放行对 `<spec_dir>` 之外任何业务代码或 `.git` 文件的修改。
- 严禁跨用户读取或操作他人会话；严禁在未配置凭据时匿名直连上游 LLM；严禁暴露明文 `api_key`。

## Examples
更新全局小助手为 CLI 仓库级模式（`PUT /api/v1/assistant`）：
```json
{
  "mode": "cli",
  "name": "forgeflow 需求小助手",
  "cli_type": "claude",
  "system_prompt": "你是研发需求与 Spec 架构助手。请先主动阅读目标代码库现状，再通过 grill-me 结构化追问澄清边界，定稿后将 Spec 写入目标 spec_dir。",
  "skill_keys": ["grill-me"],
  "extra_args": []
}
```

创建绑定项目的个人对话会话（`POST /api/v1/assistant/sessions`）：
```json
{
  "title": "Project 仓库管理 Spec 对齐",
  "project_id": 1
}
```

## Conformance
- [ai_assistant_test.go](../../conformance/spec006_ai_assistant/ai_assistant_test.go)

## Related Docs
- RFCs:
  - [RFC 002: 基于 Worker CLI 的仓库级单实例 Spec 需求小助手](../rfcs/002-cli-spec-assistant.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
- Related Specs:
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
