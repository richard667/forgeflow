# RFC 002: 基于 Worker CLI 的仓库级单实例 Spec 需求小助手

- **Status:** Proposed
- **Date:** 2026-12-29
- **Related Specs:** [Spec 005](../specs/005-skill-management.md), [Spec 006](../specs/006-ai-assistant.md), [Spec 007](../specs/007-project-management.md)
- **Affected areas:** `dal`, `service/assistant`, `service/worker`, `handler/assistant`, `pkg/workerclient`, `pkg/llm`, `web/`, `docs/specs`, `conformance`

## Summary

本提案将平台自带的「AI 小助手」重构为**全局单实例配置、按团队成员隔离的多会话仓库级 Spec 助手**：默认采用 **Worker CLI 驱动模式**（复用目标 `Project` 所属 Worker 上已登录的 `claude`/`codex` 等 CLI，内置 `grill-me` 技能，以 `spec_only` 权限直接读取代码仓库上下文、实时流式推送思考过程与工具调用事件、并将 Spec 写入本地或远程仓库），同时保留**可选精简 `llm_api` 模式**（支持 `openai_compatible` 与 `anthropic`，移除 Hugging Face 与多小助手冗余）。

## Problem Statement

1. **盲人摸象写 Spec**：当前小助手仅由 Server 纯文本调用 LLM API，不具备任何代码库读取能力，无法发挥 `grill-me`“先读代码再精准追问”的核心价值。
2. **工具调用展示是空壳**：前端已支持渲染 `tool_calls`，但后端从未给 LLM 注册工具，实际对话中几乎不会出现真实工具调用。
3. **远程节点闭环断裂**：小助手在 Server 本机直接写盘，会话绑定远程 Worker 时写入 Spec 直接返回 `400`。
4. **单/多小助手与模型选项不一致**：前端已收敛为单小助手并移除描述和 Hugging Face，但后端 API 与 [Spec 006](../specs/006-ai-assistant.md) 仍保留多小助手 CRUD 与 Hugging Face 配置。

## Goals

1. 将小助手配置收敛为全局单实例（`GET/PUT /api/v1/assistant`），首次启动自动初始化默认配置（`mode = "cli"`、`cli_type = "claude"`、`skill_keys = ["grill-me"]`）。
2. 默认通过 **Worker CLI 模式** 驱动需求对话：绑定 `Project` 后在目标 Worker（本地或远程）上以 `spec_only` 权限执行 CLI，真正读懂现有代码库并通过原生会话续接（`session_id`）完成多轮 `grill-me` 访谈与 Spec 落盘。
3. 建立 Worker → Server → Browser 的端到端结构化流式通道，实时展示真实的 `thinking`、`tool_call`、`tool_result` 与正文 `delta`。
4. 保留可选的 `llm_api` 模式（仅 `openai_compatible` / `anthropic`，AES-256-GCM 托管密钥），且在该模式下仍可通过 [Spec 007](../specs/007-project-management.md) 的 `POST /api/v1/projects/:id/specs` 将 Spec 写入本地或远程项目仓库。
5. 按团队成员（`owner_user_id`）隔离会话，避免 ≤10 人团队成员的对话历史互相混杂。

## Non-Goals

- 小助手不自动创建或触发 Workflow（职责严格限定在需求澄清与 Spec 编写；前端仅提供“基于已写入 Spec 跳转发起 Workflow”的快捷入口）。
- 不为 `llm_api` 模式自建一套完整的 Coding Agent Tool Loop（需要读代码和调工具时直接使用更强的 `cli` 模式）。
- 不再支持多小助手档案管理，也不再支持 `huggingface` 提供商。

## Guarantees（硬不变量）

- **G1.** `cli` 模式下严格执行 `spec_only` 写边界：CLI 可只读访问目标 `Project` 仓库内任意文件，但**仅允许创建或修改 `<spec_dir>/**` 下的 `.md` 文件**；若 CLI 越界修改了仓库内其他文件，Worker 必须在结束前还原越界改动并上报明确错误，绝不静默留脏仓库；同一 `repo_path` 上多个 `cli` 会话并发到达时，Worker 按 `repo_path` 轻量串行化 `assistant_turn` 回合，确保 `spec_only` 审计与 `written_specs` 归属精确不串台（且不阻塞同一仓库并行的 `git_worktree` Workflow Run）。
- **G2.** 小助手在 `cli` 模式执行前临时物化的 `Skills`（如 `grill-me`）与指令文件，回合结束后按精确记录清理与还原，绝不污染代码仓库。
- **G3.** 同一会话任意时刻至多处理一条在途消息（并发发送返回 `409`）；推理失败、Worker 离线或 SSE 提前断开时绝不持久化半截失败消息，且客户端主动断连时联动取消在途 Worker 任务。
- **G4.** 会话按 `owner_user_id` 强隔离：普通成员与管理员均只能查询、续聊、修改、删除属于自己的会话（越权访问返回 `403` 或 `404`）。
- **G5.** `llm_api` 模式的托管 `api_key` 仍使用 AES-256-GCM 密文存储、严禁在任何 DTO/日志/SSE/错误中回显明文；`base_url` 与 `api_key_env` 继续遵守防 SSRF 与敏感环境变量黑名单。

## Design

### Terms（关键术语）

- **Spec Assistant（需求小助手）**：平台全局唯一的配置实体，决定对话驱动模式（`cli` 或 `llm_api`）、默认技能集（默认 `grill-me`）与系统提示词。
- **`spec_only` 权限模式**：专为需求小助手设计的受控 CLI 权限——开放代码库只读探索工具，并将写文件范围严格限制在当前会话/项目的 `<spec_dir>/**`。
- **Structured Turn Event**：CLI 执行期间实时流式上抛的结构化事件，类型为 `thinking` | `tool_call` | `tool_result` | `delta` | `done` | `error`。

### Core Model & Flow

```mermaid
sequenceDiagram
    participant U as Browser (SSE)
    participant S as Server (AssistantService)
    participant W as Worker (local / remote)
    participant C as CLI (claude / codex)

    U->>S: POST /api/v1/assistant/sessions/:sid/messages (stream=true)
    S->>W: 下发 assistant_turn 任务 (project, spec_dir, skills, cli_session_id)
    W->>W: 校验 allowed_roots + 注入 skills + 记录仓库快照
    W->>C: 启动 CLI (stream-json, --resume cli_session_id)
    loop 实时流式输出
        C-->>W: JSON event (thinking / tool_use / tool_result / text)
        W-->>S: POST /workers/:id/tasks/:tid/events
        S-->>U: SSE event: thinking / tool_call / delta
    end
    C-->>W: 退出 (含新 cli_session_id)
    W->>W: 校验 spec_only 边界（越界则回滚）+ 清理临时 skills
    W-->>S: POST /workers/:id/tasks/:tid/complete (written_specs, cli_session_id)
    S->>S: 事务落库 user/assistant 消息与 cli_session_id
    S-->>U: SSE event: done (含 written_specs)
```

1. **数据库变更概要**：
   - `assistants` 表改为单行配置表 `assistant_config`（固定 `id = 1`）：`mode` (`'cli'` | `'llm_api'`)、`name`、`cli_type`、`extra_args`、`provider`、`base_url`、`model`、`api_key_encrypted`、`api_key_masked`、`api_key_env`、`system_prompt`、`temperature`、`max_tokens`、`updated_at`；绑定技能表 `assistant_config_skills`。
   - `assistant_sessions` 表移除 `assistant_id` / `worker_id` / `workspace_path`，改为：`id`、`owner_user_id` (FK `users`)、`project_id` (可空 FK `projects`)、`spec_dir`（可选覆盖，空则继承 Project 的 `spec_dir`）、`title`、`cli_session_id`、`created_at`、`updated_at`。
   - `assistant_messages` 表保留 `id`、`session_id`、`role`、`content`、`thinking`、`tool_calls` (JSONB，新增 `result_summary` 可选字段)、`written_specs` (JSONB `[]string`)、`created_at`。

2. **`spec_only` 安全落地与同仓并发防串台机制**：
   - **第一道防线（CLI 启动约束）**：针对 Claude Code 传入只读/受限工具或系统指令约束，针对 Codex 传入受限沙箱参数，并在系统提示中明确只允许在 `<spec_dir>/` 写入 `.md`。
   - **第二道防线（Worker 物理审计与回滚）**：回合开始前在工作区采集文件状态指纹（Git 仓库用 `git status --porcelain` + 文件哈希，非 Git 目录用轻量文件快照），回合结束后扫描所有变更文件：
     - 落在 `<spec_dir>/**.md` 且无符号链接逃逸的变更保留并记录进 `written_specs`；
     - 任何落在 `<spec_dir>` 之外的新增/修改/删除文件立刻恢复（新文件删除、修改/删除文件还原），并将本次回合标记为失败返回明确安全违例错误。
   - **同仓库多会话防串台**：当多名成员同时在同一个 `Project` 上通过 `cli` 模式聊不同 Spec 时，Worker 内部对同一规范化 `repo_path` 的 `assistant_turn` 加轻量排队互斥，防止前后文件指纹扫描将另一会话刚写出的 Spec 误归属到当前回合；该排队仅作用于 `assistant_turn`，完全不阻塞同一仓库在独立 `git_worktree` 中并行运行的 Workflow Run。

3. **Worker 事件流转发机制**：
   - Server 内存中维护 `taskID -> eventBroker`（单副本极简 channel 订阅，无须引入 Redis），Worker 通过 `POST /api/v1/workers/:id/tasks/:task_id/events` 批量/逐条推送结构化事件，Server 立即转发到等待中的 SSE 响应流。

### Slicing Plan（增量切片计划）

1. **Slice 1（单实例配置与用户隔离会话）**：迁移为 `assistant_config` 单例与 `owner_user_id` + `project_id` 会话结构，更新 `GET/PUT /api/v1/assistant` 与 `/api/v1/assistant/sessions*`，移除多小助手与 Hugging Face。
2. **Slice 2（Worker CLI `assistant_turn` + 事件流 + `spec_only` 护栏）**：实现 Worker 解析 CLI 流式 JSON、推送 `/tasks/:id/events`、`spec_only` 越界回滚与 `written_specs` 回传，端到端打通 SSE。
3. **Slice 3（前端重构与 Spec→Workflow 快捷跳转）**：重构 `AssistantPage.tsx`（选择 Project、实时展示 thinking 与工具调用、右侧通过 `Spec 007` 预览/编辑 Spec 文件、提供「基于此 Spec 启动 Workflow」快捷跳转）。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：`mode` 非 `cli`/`llm_api`；`cli` 模式下未绑定 `project_id` 即发送消息；`llm_api` 模式下配置了非法 `provider`（如 `huggingface`）、命中 SSRF 黑名单的 `base_url` 或被禁 `api_key_env`；普通成员调用 `PUT /api/v1/assistant` 返回 `403`。
- **并发与竞态（409）**：同一会话已有在途推理时再次发送消息返回 `409`；同一 `Project` 在 `in_place` 模式下已有活跃代码修改 Run 时，允许只读探查或提示冲突（`spec_only` 仅写 `<spec_dir>`，但为避免与 `in_place` Run 互相干扰，当该 Project 存在运行中的 `in_place` Run 时拒绝开启写入类 `cli` 会话回合返回 `409`）。
- **超时与取消（503 / 504）**：目标 Worker 离线直接返回 `503`；目标 Worker 未安装所配 `cli_type` 返回 `503` 并给出明确提示；单回合默认推理超时 5 分钟，超时或浏览器关闭连接时 Server 立即取消该 `assistant_turn` 任务，Worker 终止子进程组并还原临时文件，绝不持久化半截消息。
- **崩溃与重启恢复**：Server 重启时取消所有未完成 `assistant_turn` 任务，会话保持重启前最后一轮完整历史，下次发消息继续有效。

## Performance

- 单副本内存 broker 转发事件，零外部中间件依赖；每个事件批次限制大小（单次 `/events` 上限 1 MiB），防止超长工具输出撑爆内存（单条 `tool_result` 摘要截断至 4 KiB 存库）。
- 单会话 CLI 复用 `--resume <cli_session_id>`，避免每轮重复扫描整个仓库导致延迟飙升。

## Compatibility & Rollout

- **破坏性变更（已确认）**：直接移除 `/api/v1/assistants`（复数）路由、多小助手表、Hugging Face 选项以及旧的 `/api/v1/assistants/:id/specs` 本机写盘逻辑，统一切换至 `/api/v1/assistant` + `Spec 007` 的 `/api/v1/projects/:id/specs`。

## Security

- `PUT /api/v1/assistant` 仅限 `admin` 角色操作（`member` 返回 `403`），避免普通成员随意篡改全团队的小助手模型或 CLI 参数。
- Worker 执行 `assistant_turn` 时严格剥离 `FORGEFLOW_*` 等平台敏感环境变量，仅继承宿主机 CLI 自身登录态。
- `spec_only` 物理文件审计防符号链接逃逸，杜绝提示词注入诱导 CLI 篡改业务代码或 `.git` 目录。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 保留纯 LLM API + 在 Server/Worker 自写一套读文件 Tool Loop | 可控性高，不依赖外部 CLI | 相当于重造半个 Claude Code/Codex，工程量极大且效果远不如现成 Coding Agent CLI |
| 彻底删除 `llm_api` 模式只留 `cli` | 最极简 | 无法在尚未装 CLI 的机器或纯讨论场景使用 |
| `cli` 模式为主 + 保留精简 `llm_api`（采纳） | 默认具备完整代码库感知与远程读写能力，又保留无 CLI 轻量对话入口 | 需维护两种后端适配器，但 `llm_api` 现有代码已成熟且移除 HF 后足够精简 |

## Open Questions

- 无阻塞性未决问题（已拍板：采用方案 A，`cli` 模式为主 + 保留精简 `llm_api` 模式；单小助手配置；移除 Hugging Face）。
