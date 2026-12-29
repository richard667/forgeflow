# Spec: 单实例仓库级 Spec 需求小助手与成员隔离会话契约

## Status
Partially implemented (待按 RFC 002/004 落地)

## Scope
本 spec 定义 forgeflow 平台内置的**全局单实例「Spec 需求小助手」**（`/api/v1/assistant`）与**按团队成员隔离的多会话仓库级对话**（`/api/v1/assistant/sessions*`）可观察契约，覆盖：

1. 全局单实例小助手配置（支持默认 **Worker CLI `spec_only` 护栏模式** 与可选精简 **`llm_api` 模式**，默认自动绑定 `grill-me` Skill）。
2. 按登录用户（`owner_user_id`）隔离的多会话管理与 `Project` 仓库绑定（跨用户访问统一返回 `404` 防枚举）。
3. 基于 `fetch` + `Authorization` 头的真流式 SSE 对话（实时推送带 `seq` 的 `thinking`、`tool_call`、`tool_result`、`delta`、`done`、`error`）、`spec_only` 工程护栏与 `.git/` 完整性校验、以及与 `in_place` Run 的双向互斥。

**不定义**：
- Project 仓库 CRUD 与经由 Worker 代理的 Spec 列表/读取/手动保存接口（见 [007-project-management.md](007-project-management.md)）。
- Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- Workflow 编排与执行（小助手职责严格限定在需求访谈与编写 Spec，不内置或自动触发 Workflow；见 [002-workflow-execution.md](002-workflow-execution.md)）。

## Goal
为 ≤10 人团队提供能真正读懂本地或远程代码仓库、用 `grill-me` 精准追问、实时展示真实思考与工具调用、并在安全护栏下将定稿 Spec 写入仓库 `<spec_dir>` 的仓库级需求小助手，同时保留无 CLI 时的精简 LLM API 备选模式。

## Terms
- **Spec Assistant（需求小助手）**：平台全局唯一的配置实体（固定单实例），所有团队成员共享配置，各自拥有独立隔离的对话会话。
- **`spec_only` 护栏**：面向 ≤10 人内部信任团队的防 AI 幻觉误改工程护栏，作用于目标 Project 仓库工作区与 `.git/` 元数据（CLI 受限参数 + 封闭 `extra_args` 黑名单 + `<spec_dir>/**` 完整内容备份与 `.git/` 元数据哈希审计还原；不覆盖 `$HOME` 等仓库外路径，也不对 `.gitignore` 忽略的大型构建缓存做全盘内容拷贝；强 OS 隔离由容器部署 Worker 承担）。

## Invariants
- **I1**: `cli` 模式下严格执行 `spec_only` 仓库审计与回滚：仅允许在有效 `<spec_dir>/**` 下**新建或覆盖 `.md` 文件**（禁止删除/重命名既有 `.md`、禁止修改 `<spec_dir>` 外任何文件、禁止篡改 `.git/` 元数据 `HEAD`/`index`/`config`/`packed-refs`/`hooks/**`/`refs/**`/`info/**`），发现任意越界必须由 Worker 全量还原并返回 `409`（或 SSE `event: error`）；同一 `(worker_id, normalized_repo_path)` 上多个 `cli` 回合在 Server DB 队列串行排队（不占 Worker 并发配额），并与该仓库**非终态** `in_place` Run（含 `pending`/`running`/`waiting_approval`）双向互斥（但不阻塞 `git_worktree` Workflow Run）。
- **I2**: 小助手会话按 `owner_user_id` 强隔离：所有会话接口均按 `(id, owner_user_id = current_user)` 检索，不存在或属于他人的会话**统一返回 `404`（`100404`）**防止枚举；删除用户时取消其活跃回合后级联删除其会话。
- **I3**: 同一会话任意时刻至多处理一条在途消息（并发返回 `409`）；推理失败、超时、越界违例或 SSE 断连取消时，**绝不持久化半截失败消息，且 Worker 必须回滚本次未完成回合在 `<spec_dir>` 产生的所有未提交写入**。
- **I4**: `llm_api` 模式的托管 `api_key` 使用 AES-256-GCM 密文存储，任何 DTO、日志、SSE 事件与错误消息中严禁回显明文密钥；SSE 必须通过请求头携带 `Authorization: Bearer <token>`，严禁通过 URL query 传递 JWT。

## Behavior

### 一、全局单实例小助手配置

- **B1**: `GET /api/v1/assistant`（任意已登录成员可读）返回 HTTP `200` 及平台唯一的 Spec 小助手配置 DTO：
  - 服务启动时自动确保默认配置存在：`mode = "cli"`、`cli_type = "claude"`、内置 `grill-me` Skill 已初始化并默认绑定在 `skill_keys` 中；
  - 响应字段含 `mode`、`name`、`cli_type`、`extra_args`、`provider`、`base_url`、`model`、`has_api_key`、`api_key_masked`、`api_key_env`、`system_prompt`、`temperature`、`max_tokens`、`skill_keys`、`updated_at`（严禁回显明文 `api_key`）。
- **B2**: `PUT /api/v1/assistant`（仅 `admin` 角色，普通成员按 E1 返回 `403`）更新全局小助手配置并返回 HTTP `200` 及脱敏 DTO：
  - 必填合法 `mode`（`"cli"` | `"llm_api"`）、去空白后非空 `name`；可选 `system_prompt`、`skill_keys`（引用不存在 Skill 返回 `400`；含 `"grill-me"` 时按需自动初始化内置 Skill）。
  - 当 `mode = "cli"` 时：必填合法 `cli_type`（`claude` | `codex` | `opencode` | `gemini`），可选 `extra_args`（`[]string`，按与 [004-agent-management.md](004-agent-management.md) B5 相同的封闭黑名单校验，统一封禁 `--dangerously-skip-permissions`、`--dangerously-bypass-approvals-and-sandbox`、`--permission-mode`、`--approval-mode`、`--yolo`、`-y`、`--add-dir`、`--allowed-dirs`、`--sandbox`、`--full-auto`）。
  - 当 `mode = "llm_api"` 时：必填合法 `provider`（**仅允许 `"openai_compatible"` | `"anthropic"`**，不再支持 `"huggingface"`）、必填非空 `model`；可选符合防 SSRF 规则的 `base_url`；可选 AES-256-GCM 托管 `api_key`（非空轮换、空保留旧值、`clear_api_key: true` 清空）、可选经敏感环境变量黑名单校验的 `api_key_env`、`temperature`、`max_tokens`。

### 二、成员隔离的多会话管理

- **B3**: 个人会话管理（需 Bearer JWT，仅作用于当前登录用户本人会话，不存在或属他人会话均按 E3 返回 `404`）：
  - `POST /api/v1/assistant/sessions` 创建新会话（可选 `title`、`project_id`、`spec_dir`；**未绑定 `project_id` 时禁止设置非空 `spec_dir`**；绑定 `project_id` 时 `spec_dir` 必须等于或位于 `Project.spec_dir` 子目录内，严禁放宽至 `.` 或任意代码目录），返回 HTTP `201` 及会话 DTO（`id`、`title`、`project_id`、`spec_dir`、`cli_session_id`、`created_at`、`updated_at`）。
  - `GET /api/v1/assistant/sessions` 按 `(updated_at DESC, id DESC)` 返回当前用户的全部会话列表 `items`（空为 `[]`）与 `total`。
  - `PUT /api/v1/assistant/sessions/:session_id` 支持**部分字段更新** `title`、`project_id`、`spec_dir`（切换 `project_id` 或变更 `spec_dir` 均清空旧 `cli_session_id`，且须在同一事务内用目标 `Project.spec_dir` 重新校验最终 `spec_dir` 合法性——若新 `project_id` 为空则必须同时清空 `spec_dir`；若 `Project.spec_dir` 后续收窄导致既有会话 `spec_dir` 越界，发消息时返回 `400` 要求先更新/清空），返回 HTTP `200` 及更新后的会话 DTO。
  - `GET /api/v1/assistant/sessions/:session_id/messages` 按时间正序返回历史消息（每条含 `id`、`role`、`content`、`thinking`、`tool_calls`、`written_specs`、`created_at`）。
  - `DELETE /api/v1/assistant/sessions/:session_id` 删除本人指定会话及消息（若存在在途回合则先取消），返回 HTTP `200`。

### 三、仓库级真流式对话（CLI 护栏模式 & 精简 LLM API 模式）

- **B4**: `POST /api/v1/assistant/sessions/:session_id/messages`（需 `Authorization: Bearer <token>` 请求头）向本人会话发送消息 `{ "content": "...", "stream": false|true }`：
  - 同一会话具备并发互斥保护（已有在途消息返回 `409`）；豁免较短的全局 HTTP `WriteTimeout`/`RequestTimeout`（按单回合默认 `300s` 超时控制）；SSE 响应附带单调 `seq` 与 15s 心跳注释防代理断连。
  - **`mode = "cli"`（默认推荐）**：
    - 要求会话已绑定有效 `project_id`（其 `normalized_repo_path` 位于所属 Worker 的 `allowed_roots` 内，且会话有效 `spec_dir` 仍位于 `Project.spec_dir` 内）、目标 Worker 在线未 `revoked` 且具备所配 `cli_type`、且目标 Project 无**非终态** `in_place` Run（含 `pending`/`running`/`waiting_approval`，否则 `409`）；
    - Server 先注册内存 `eventBroker`（中间事件 256 条有界缓冲 + **独立必达的 `done`/`error` 终态槽位**），再将 `assistant_turn` 写入 `worker_control_tasks`（通过 `POST /poll { "channel": "control" }` 领取，使用独立配额 `max_concurrent_assistant_turn = 2`，不占步骤 `max_concurrency` 也不占短控制 `max_concurrent_control = 8` 配额）；同仓库并发回合在 Server DB 队列（`status = 'queued'`）串行排队，排队期间不占 Worker 配额，排队耗时计入 `300s` 总超时，客户端断连立即出队取消；
    - Worker 执行前临时物化 `Skills`（记录 overlay 路径并从审计排除）、完整内容备份 `<spec_dir>/**` 既有文件并采集 `.git/` 元数据基线（`HEAD`/`index`/`config`/`packed-refs`/`hooks/**`/`refs/**`/`info/**`）与工作区跟踪/未跟踪基线，调用 CLI（优先 `--resume <cli_session_id>`，不支持或失败则回退历史上下文拼接；无原生结构化事件的 CLI 自动降级为文本 `delta`），通过 `/control-tasks/:task_id/events`（带从 `1` 起单调 `seq`）实时转发 SSE：`event: thinking`、`event: tool_call`、`event: tool_result`、`event: delta`；
    - 客户端主动断开 SSE 时，Server 立即取消该 `worker_control_tasks`，Worker 经后台每 `30s` `/control-tasks/:task_id/status` 续租协程感知后强杀整个 CLI 进程组并还原本次回合所有未提交文件改动；若 `complete` 事务已在断连前提交，则已落库消息保留；
    - 回合正常结束时 Worker 清理 overlay 并审计全量变更：仅允许 `<spec_dir>/**` 下 `.md` 文件（大小写不敏感匹配扩展名）的新建或覆盖，严禁删除/重命名既有 `.md`、修改 `<spec_dir>` 外文件或篡改 `.git/` 元数据；违例则全量还原（已跟踪文件 `git checkout --`、新增未跟踪文件删除、`<spec_dir>` 按备份还原）并返回 `409`（已进入 SSE 则推送 `event: error` 带 `code: 100409`）；通过审计后事务落库双方消息、最新 `cli_session_id` 与 `written_specs` 并在 JSON 或 SSE `event: done` 中返回。
  - **`mode = "llm_api"`（可选轻量模式）**：
    - 校验已配置托管 `api_key` 或有效 `api_key_env`（严禁匿名直连），拼装 `system_prompt` 与 `Skills` 调用上游 LLM 并支持真流式 SSE（`thinking` / `delta` / `done` / `error`）；产出 Spec 统一经 [007-project-management.md](007-project-management.md) 的 `POST /api/v1/projects/:id/specs` 写入本地或远程项目仓库。

## Errors

### 校验与入参错误（Validation）
- **E2**: 更新配置时缺失必填字段、传入非法 `mode`/`cli_type`/`provider`（含已移除的 `huggingface`）、`extra_args` 含危险绕过参数、命中 SSRF 黑名单的 `base_url`、被禁的平台敏感 `api_key_env`、引用不存在 `skill_keys`；创建/更新会话引用不存在 `project_id` 或非法/越出 `Project.spec_dir` 的 `spec_dir`；发送空消息、`cli` 模式未绑定 `project_id` 或 Project 已越出 Worker `allowed_roots` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 未携带有效 Bearer JWT 或尝试通过 URL query 传 Token 返回 HTTP `401`（`100401`）；非 `admin` 成员调用 `PUT /api/v1/assistant` 返回 HTTP `403`（`100403`）。
- **E3**: 会话不存在或属于其他团队成员统一返回 HTTP `404`（`100404`）；向同一会话并发发送消息、`cli` 模式目标 Project 正存在**非终态** `in_place` Run 冲突、或触发 `spec_only` 越界写/`.git/` 篡改违例（未发 SSE 响应头前）返回 HTTP `409`（`100409`，已发头则推送 `event: error`）。
- **E4**: `cli` 模式下目标 Worker 离线/未安装对应 `cli_type`/租约过期崩溃，或 `llm_api` 模式缺少有效凭据/上游 LLM 失败/流中断时，绝不持久化半截消息且回滚未提交写入，未发 SSE 头前返回 HTTP `503`（`100503`）或超时返回 HTTP `504`（`100504`）（已进 SSE 流则推送 `event: error`），对外仅返回脱敏分类摘要。

### 明确不支持 / Must Not
- 不再支持多小助手档案（`/api/v1/assistants` 复数接口）与 `huggingface` 提供商；不得通过 URL query 传递 JWT。
- 严禁跨用户暴露他人会话存在性（统一 `404`）；严禁将 `spec_dir` 覆盖放宽到 `Project.spec_dir` 之外。
- 严禁放行对 `<spec_dir>` 之外业务代码、`.git/` 元数据的修改或对既有 `.md` 的删除/重命名；严禁暴露明文 `api_key`。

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
