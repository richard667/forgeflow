# Spec: 个人仓库级 Spec 需求小助手与隔离会话契约

## Status
Partially implemented (待按 RFC 005 落地)

## Scope
本 spec 定义 forgeflow 平台中**按成员隔离的个人「Spec 需求小助手」配置**（`/api/v1/assistant`）与**个人多会话仓库级对话**（`/api/v1/assistant/sessions*`）可观察契约，覆盖：

1. 每位成员各自独立的一份小助手配置（支持默认 **Worker CLI `spec_only` 护栏模式** 与可选精简 **`llm_api` 模式**，首次访问自动初始化并绑定团队共享的 `grill-me` Skill）。
2. 按登录用户（`owner_user_id`）隔离的多会话管理与本人托管 `Project` 仓库绑定（跨用户访问统一返回 `404` 防枚举）。
3. 基于 `fetch` + `Authorization` 头的真流式 SSE 对话（实时推送带 `seq` 的 `thinking`、`tool_call`、`tool_result`、`delta`、`done`、`error`）、锚定 Monorepo `<sub_path>/<spec_dir>` 的 `spec_only` 工程护栏与 `.git/` 完整性校验，以及与同项目 `git_sync` 的串行互斥。

**不定义**：
- 个人 Git 凭据、托管 Project 仓库 CRUD 与经由 Worker 代理的 Spec 列表/读取/手动保存接口（见 [007-project-management.md](007-project-management.md)）。
- 团队共享 Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- 个人 Workflow 编排与执行（小助手职责严格限定在需求访谈与编写 Spec，不内置或自动触发 Workflow；见 [002-workflow-execution.md](002-workflow-execution.md)）。

## Goal
为每位团队成员提供完全独立的仓库级 Spec 需求小助手：既可自定义个人模型/CLI 与提示词、复用团队共享 `grill-me` 等 Skill，又能在个人 Worker 托管克隆目录（含 Monorepo 子目录）的安全护栏下精准读仓追问、将定稿 Spec 写入 `<sub_path>/<spec_dir>` 并无缝衔接 Workflow 启动。

## Terms
- **Personal Spec Assistant（个人需求小助手）**：每位团队成员各自拥有的一份独立配置实体（按 `owner_user_id` 唯一），成员可自主修改自己的配置而不影响他人。
- **`spec_only` 护栏**：作用于目标托管 Project 的有效项目根（`<work_root>/repos/proj-<id>-<key>/<sub_path>`）与仓库 `.git/` 元数据的工程护栏（CLI 受限参数 + 封闭 `extra_args` 黑名单 + `<sub_path>/<spec_dir>/**` 完整内容备份与 `.git/` 元数据哈希审计还原；执行子进程全程零 Git PAT 暴露）。

## Invariants
- **I1**: `cli` 模式下严格执行 `spec_only` 仓库审计与回滚：仅允许在目标 Project 有效 `<sub_path>/<spec_dir>/**` 下**新建或覆盖 `.md` 文件**（禁止删除/重命名既有 `.md`、禁止修改 `<sub_path>/<spec_dir>` 外任何文件、禁止篡改 `.git/` 元数据 `HEAD`/`index`/`config`/`packed-refs`/`hooks/**`/`refs/**`/`info/**`），发现任意越界必须由 Worker 全量还原并返回 `409`（或 SSE `event: error`）；同一 Project 上多个 `assistant_turn` 与 `git_sync` 在 Server DB 队列串行排队（不占步骤 `max_concurrency` 配额，也不阻塞该 Project 的 `git_worktree` Workflow Run）。
- **I2**: 小助手配置与会话均按 `owner_user_id` 强隔离：所有配置接口仅读写当前用户本人的配置；所有会话接口均按 `(id, owner_user_id = current_user)` 检索，不存在或属于他人的会话**统一返回 `404`（`100404`）**防枚举；会话仅允许绑定当前用户本人的 Project。
- **I3**: 同一会话任意时刻至多处理一条在途消息（并发返回 `409`）；推理失败、超时、越界违例或 SSE 断连取消时，**绝不持久化半截失败消息，且 Worker 必须回滚本次未完成回合在 `<sub_path>/<spec_dir>` 产生的所有未提交写入**。
- **I4**: `llm_api` 模式的个人托管 `api_key` 使用 AES-256-GCM 密文存储，任何 DTO、日志、SSE 事件与错误消息严禁回显明文密钥；CLI 子进程环境严禁包含任何 `FORGEFLOW_*` 变量或个人 Git PAT；SSE 必须通过请求头携带 `Authorization: Bearer <token>`，严禁通过 URL query 传递 JWT。

## Behavior

### 一、个人小助手配置（按 `owner_user_id` 强隔离）

- **B1**: `GET /api/v1/assistant`（任意已登录成员读取**本人**配置）返回 HTTP `200` 及当前用户的小助手配置 DTO：
  - 首次访问时自动为当前用户初始化默认配置：`mode = "cli"`、`cli_type = "claude"`、自动确保内置共享 `grill-me` Skill 存在并默认绑定在 `skill_keys` 中；
  - 响应字段含 `mode`、`name`、`cli_type`、`extra_args`、`provider`、`base_url`、`model`、`has_api_key`、`api_key_masked`、`api_key_env`、`system_prompt`、`temperature`、`max_tokens`、`skill_keys`、`updated_at`（严禁回显明文 `api_key`）。
- **B2**: `PUT /api/v1/assistant`（**任意已登录成员**均可更新**本人**的小助手配置，不再限制仅 `admin`）更新并返回 HTTP `200` 及脱敏 DTO：
  - 必填合法 `mode`（`"cli"` | `"llm_api"`）、去空白后非空 `name`；可选 `system_prompt`、`skill_keys`（引用不存在共享 Skill 返回 `400`；含 `"grill-me"` 时按需自动初始化内置 Skill）。
  - 当 `mode = "cli"` 时：必填合法 `cli_type`（`claude` | `codex` | `opencode` | `gemini`），可选 `extra_args`（`[]string`，按与 [004-agent-management.md](004-agent-management.md) B5 相同的封闭黑名单校验）。
  - 当 `mode = "llm_api"` 时：必填合法 `provider`（**仅允许 `"openai_compatible"` | `"anthropic"`**，不再支持 `"huggingface"`）、必填非空 `model`；可选符合防 SSRF 规则的 `base_url`；可选 AES-256-GCM 托管 `api_key`（非空轮换、空保留旧值、`clear_api_key: true` 清空）、可选经敏感环境变量黑名单校验的 `api_key_env`、`temperature`、`max_tokens`。

### 二、个人隔离的多会话管理

- **B3**: 个人会话管理（需 Bearer JWT，仅作用于当前登录用户本人会话，不存在或属他人会话均按 E3 返回 `404`）：
  - `POST /api/v1/assistant/sessions` 创建新会话（可选 `title`、`project_id`、`spec_dir`；`project_id` 非空时必须归属当前用户本人；**未绑定 `project_id` 时禁止设置非空 `spec_dir`**；绑定 `project_id` 时 `spec_dir` 必须等于或位于 `Project.spec_dir` 子目录内，严禁放宽至 `.` 或任意代码目录），返回 HTTP `201` 及会话 DTO（`id`、`title`、`project_id`、`spec_dir`、`cli_session_id`、`created_at`、`updated_at`）。
  - `GET /api/v1/assistant/sessions` 按 `(updated_at DESC, id DESC)` 返回当前用户的全部会话列表 `items`（空为 `[]`）与 `total`。
  - `PUT /api/v1/assistant/sessions/:session_id` 支持**部分字段更新** `title`、`project_id`（非空须归属本人）、`spec_dir`（切换 `project_id` 或变更 `spec_dir` 均清空旧 `cli_session_id`，且须在同一事务内用目标 `Project.spec_dir` 重新校验最终 `spec_dir` 合法性——若新 `project_id` 为空则必须同时清空 `spec_dir`；若 `Project.spec_dir` 或 `sub_path` 后续变更导致既有会话 `spec_dir` 越界，发消息时返回 `400` 要求先更新/清空），返回 HTTP `200` 及更新后的会话 DTO。
  - `GET /api/v1/assistant/sessions/:session_id/messages` 按时间正序返回历史消息（每条含 `id`、`role`、`content`、`thinking`、`tool_calls`、`written_specs`、`created_at`）。
  - `DELETE /api/v1/assistant/sessions/:session_id` 删除本人指定会话及消息（若存在在途回合则先取消），返回 HTTP `200`。

### 三、仓库级真流式对话（CLI 护栏模式 & 精简 LLM API 模式）

- **B4**: `POST /api/v1/assistant/sessions/:session_id/messages`（需 `Authorization: Bearer <token>` 请求头）向本人会话发送消息 `{ "content": "...", "stream": false|true }`：
  - 同一会话具备并发互斥保护（已有在途消息返回 `409`）；豁免较短的全局 HTTP `WriteTimeout`/`RequestTimeout`（按单回合默认 `300s` 超时控制）；SSE 响应附带单调 `seq` 与 15s 心跳注释防代理断连。
  - **`mode = "cli"`（默认推荐）**：
    - 要求会话已绑定本人有效 `project_id` 且该 Project 处于 **`clone_status == "ready"`**（非 `ready` 返回 `409`）、无在途 `git_sync`（冲突按 E3 返回 `409` 或排队）、会话有效 `spec_dir` 仍位于 `Project.spec_dir` 内、目标本人 Worker 在线未 `revoked` 且具备所配 `cli_type`；
    - Server 先注册内存 `eventBroker`（中间事件 256 条有界缓冲 + **独立必达的 `done`/`error` 终态槽位**），再将 `assistant_turn`（携带 `normalized_repo_path`、`sub_path`、`spec_dir`）写入 `worker_control_tasks`（经 `channel = "control"` 领取，独立配额 `max_concurrent_assistant_turn = 2`，不占步骤 `max_concurrency` 也不占短控制 `max_concurrent_control = 8` 配额）；同一 Project 上的并发 `assistant_turn` 与 `git_sync` 在 Server DB 队列串行排队，排队耗时计入 `300s` 总超时，客户端断连立即出队取消；
    - Worker 在 `<work_root>/repos/proj-<id>-<key>/<sub_path>` 目录中执行：临时物化共享 `Skills`（记录 overlay 路径并从审计排除）、完整内容备份 `<sub_path>/<spec_dir>/**` 既有文件并采集 `GIT_OPTIONAL_LOCKS=0` 工作区与 `.git/` 元数据基线，剥离 `FORGEFLOW_*` 且不注入任何 Git PAT，调用 CLI（优先 `--resume <cli_session_id>`，不支持或失败则回退历史上下文拼接；无原生结构化事件的 CLI 自动降级为文本 `delta`），经 `/control-tasks/:task_id/events`（从 `1` 起单调 `seq`）实时转发 SSE：`event: thinking`、`event: tool_call`、`event: tool_result`、`event: delta`；
    - 客户端主动断开 SSE 时，Server 立即取消该 `worker_control_tasks`，Worker 经后台续租协程感知后强杀整个 CLI 进程组并还原本次回合所有未提交文件改动；若 `complete` 事务已在断连前提交，则已落库消息保留；
    - 回合正常结束时 Worker 清理 overlay 并审计全量变更：仅允许 `<sub_path>/<spec_dir>/**` 下 `.md` 文件（大小写不敏感匹配扩展名）的新建或覆盖，严禁删除/重命名既有 `.md`、修改 `<sub_path>/<spec_dir>` 外文件或篡改 `.git/` 元数据；违例则全量还原并返回 `409`（已进入 SSE 则推送 `event: error` 带 `code: 100409`）；通过审计后事务落库双方消息、最新 `cli_session_id` 与相对有效项目根的 `written_specs` 并在 JSON 或 SSE `event: done` 中返回。
  - **`mode = "llm_api"`（可选轻量模式）**：
    - 校验已配置本人托管 `api_key` 或有效 `api_key_env`（严禁匿名直连），拼装 `system_prompt` 与共享 `Skills` 调用上游 LLM 并支持真流式 SSE（`thinking` / `delta` / `done` / `error`）；产出 Spec 统一经 [007-project-management.md](007-project-management.md) 的 `POST /api/v1/projects/:id/specs` 写入本人托管项目仓库。

## Errors

### 校验与入参错误（Validation）
- **E2**: 更新个人配置时缺失必填字段、传入非法 `mode`/`cli_type`/`provider`（含已移除的 `huggingface`）、`extra_args` 含危险绕过参数、命中 SSRF 黑名单的 `base_url`、被禁的平台敏感 `api_key_env`、引用不存在 `skill_keys`；创建/更新会话引用不存在或不属于本人的 `project_id` 或非法/越出 `Project.spec_dir` 的 `spec_dir`；发送空消息、`cli` 模式未绑定 `project_id` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 未携带有效 Bearer JWT 或尝试通过 URL query 传 Token 返回 HTTP `401`（`100401`）。
- **E3**: 会话不存在或属于其他团队成员统一返回 HTTP `404`（`100404`）；向同一会话并发发送消息、`cli` 模式目标 Project 尚未 `ready`（处于 `cloning`/`failed`）或存在互斥 `git_sync`、或触发 `spec_only` 越界写/`.git/` 篡改违例（未发 SSE 响应头前）返回 HTTP `409`（`100409`，已发头则推送 `event: error`）。
- **E4**: `cli` 模式下目标 Worker 离线/未安装对应 `cli_type`/租约过期崩溃，或 `llm_api` 模式缺少有效凭据/上游 LLM 失败/流中断时，绝不持久化半截消息且回滚未提交写入，未发 SSE 头前返回 HTTP `503`（`100503`）或超时返回 HTTP `504`（`100504`）（已进 SSE 流则推送 `event: error`），对外仅返回脱敏分类摘要。

### 明确不支持 / Must Not
- 不再支持多小助手档案（`/api/v1/assistants` 复数接口）、跨用户共享小助手配置与 `huggingface` 提供商；不得通过 URL query 传递 JWT。
- 严禁跨用户暴露他人会话存在性（统一 `404`）；严禁将 `spec_dir` 覆盖放宽到 `Project.spec_dir` 之外。
- 严禁放行对 `<sub_path>/<spec_dir>` 之外业务代码、`.git/` 元数据的修改或对既有 `.md` 的删除/重命名；严禁暴露明文 `api_key` 或向 CLI 子进程泄露个人 Git PAT。

## Examples
更新个人小助手为 CLI 仓库级模式（`PUT /api/v1/assistant`）：
```json
{
  "mode": "cli",
  "name": "我的 Spec 需求小助手",
  "cli_type": "claude",
  "system_prompt": "你是研发需求与 Spec 架构助手。请先主动阅读目标代码库现状，再通过 grill-me 结构化追问澄清边界，定稿后将 Spec 写入目标 spec_dir。",
  "skill_keys": ["grill-me"],
  "extra_args": []
}
```

创建绑定个人托管项目的对话会话（`POST /api/v1/assistant/sessions`）：
```json
{
  "title": "托管 Git 与 PR 闭环 Spec 对齐",
  "project_id": 1
}
```

## Conformance
- [ai_assistant_test.go](../../conformance/spec006_ai_assistant/ai_assistant_test.go)

## Related Docs
- RFCs:
  - [RFC 002: 基于 Worker CLI 的仓库级单实例 Spec 需求小助手](../rfcs/002-cli-spec-assistant.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
  - [RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环](../rfcs/005-managed-git-repos-and-user-isolation.md)
- Related Specs:
  - [004-agent-management.md](004-agent-management.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
