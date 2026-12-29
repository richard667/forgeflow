# RFC 002: 基于 Worker CLI 的仓库级单实例 Spec 需求小助手

- **Status:** Accepted
- **Date:** 2026-12-29
- **Related Specs:** [Spec 005](../specs/005-skill-management.md), [Spec 006](../specs/006-ai-assistant.md), [Spec 007](../specs/007-project-management.md)
- **Affected areas:** `dal`, `service/assistant`, `service/worker`, `handler/assistant`, `pkg/workerclient`, `pkg/llm`, `web/`, `docs/specs`, `conformance`

## Summary

本提案将平台自带的「AI 小助手」重构为**全局单实例配置、按团队成员隔离的多会话仓库级 Spec 助手**：默认采用 **Worker CLI 驱动模式**（通过 `worker_control_tasks` 的 `assistant_turn` 任务驱动目标 `Project` 所属 Worker 上已登录的 `claude`/`codex` 等 CLI，内置 `grill-me` 技能，读取代码库上下文、通过独立控制事件通道实时 SSE 推送真实思考与工具调用、并将 Spec 写入本地或远程仓库），同时保留**可选精简 `llm_api` 模式**（仅 `openai_compatible` 与 `anthropic`，移除 Hugging Face 与多小助手 CRUD）。

## Problem Statement

1. **盲人摸象写 Spec**：原小助手仅 Server 纯文本调 LLM API，无法读代码库，无法发挥 `grill-me` 威力。
2. **工具调用展示空壳**：前端渲染 `tool_calls`，后端却未注册任何工具。
3. **远程节点闭环断裂**：原实现仅限 Server 本地写盘，选远程 Worker 报 `400`。
4. **单/多小助手与模型选项不一致**：前端已收敛单小助手并移除 Hugging Face，后端与旧 Spec 仍保留多小助手与 Hugging Face。

## Goals

1. 收敛小助手为全局单实例（`GET/PUT /api/v1/assistant`），启动自动初始化默认配置（`mode = "cli"`、`cli_type = "claude"`、`skill_keys = ["grill-me"]`）。
2. 默认通过 **Worker CLI 模式**（`worker_control_tasks` `kind = "assistant_turn"`）在目标 Worker（本地或远程）上执行对话，读懂代码库、续接 `cli_session_id` 并以 **`spec_only` 护栏**将 Spec 写入 `<spec_dir>`。
3. 建立可靠的 Worker → Server（内存 `eventBroker`，先注册再派发，带 256 事件有界缓冲与 15s Keepalive）→ Browser（`fetch` + `Authorization` 头 SSE）真流式链路。
4. 保留可选 `llm_api` 模式（仅 `openai_compatible` / `anthropic`，AES-256-GCM 托管密钥），并通过 [Spec 007](../specs/007-project-management.md) 支持本地/远程保存 Spec。
5. 按 `owner_user_id` 隔离成员会话（跨用户统一返回 `404` 防枚举），并与 `in_place` Run 在数据库层双向互斥。

## Non-Goals

- 小助手不自动触发 Workflow（仅由前端在产出 Spec 后提供“基于此 Spec 启动 Workflow”快捷入口）。
- 不为 `llm_api` 模式自建 Coding Agent Tool Loop。
- **不自建跨平台 OS 内核沙箱**（如 Linux `bwrap`/`nsjail` 或已被废弃的 macOS `sandbox-exec`）：本项目定位为 ≤10 人内部信任团队工具（成员本身即可通过 `command` 节点在 Worker 执行脚本），`spec_only` 是面向 **AI 幻觉误改与提示词偏移的工程护栏与物理审计回滚**；如团队需要 OS 级硬隔离，推荐使用 Docker 容器运行 `forgeflow-worker`。

## Guarantees（硬不变量）

- **G1.** `cli` 模式的 `spec_only` 工程护栏与物理审计（作用于目标 Project 仓库工作区与 `.git/` 元数据，不覆盖宿主机 `$HOME` 等仓库外路径）：
  - 启动 CLI 前注入受限工具参数，并对 `extra_args` 强制应用封闭危险开关黑名单（`--dangerously-skip-permissions`、`--dangerously-bypass-approvals-and-sandbox`、`--permission-mode`、`--approval-mode`、`--yolo`、`-y`、`--add-dir`、`--allowed-dirs`、`--sandbox`、`--full-auto`）；
  - 回合前完整内容备份 `<spec_dir>/**` 既有文件，采集 `.git/` 元数据基线（覆盖 `HEAD`、`index`、`config`、`packed-refs`、`hooks/**`、`refs/**`、`info/**`）与工作区已跟踪/未跟踪文件基线（不对 `.gitignore` 忽略的大型构建缓存如 `node_modules/` 做全盘内容拷贝），且精确排除 Worker 自身临时注入的 `.claude/**`、`.agents/**`、`AGENTS.md`；
  - 回合结束仅允许在 `<spec_dir>/**` 内**新建或覆盖 `.md` 文件**（禁止删除/重命名既有 `.md`、禁止修改 `<spec_dir>` 外任何文件、禁止篡改 `.git/` 元数据）；发现任意越界或 `.git/` 篡改时立刻还原全部越界变更（已跟踪文件 `git checkout --`、新增未跟踪文件删除、`<spec_dir>` 按备份还原）并终止回合返回 `409`（或 SSE `event: error`）。
- **G2.** 同仓库并发保护与双向互斥：
  - 通过数据库活动检查实现 **`assistant_turn` 与非终态 `in_place` Run（含 `pending`/`running`/`waiting_approval`）双向互斥**（任意一方触发时若另一方活跃均返回 `409`）；
  - 同一 Project 上并发到达的多个 `cli` `assistant_turn` 在 **Server 数据库层**（`status = 'queued'`）按 `(worker_id, normalized_repo_path)` 串行排队，排队期间**不占用 Worker 的 `max_concurrent_assistant_turn`（默认 2）并发配额**，排队耗时计入单回合 300s 总超时，客户端断连立即出队取消，确保 `spec_only` 审计与 `written_specs` 归属 100% 精确，且**完全不阻塞同一仓库并行的 `git_worktree` Workflow Run**。
- **G3.** 同一会话任意时刻至多处理一条在途消息（并发返回 `409`）；推理失败、超时、越界违例或 SSE 断连取消时，**绝不持久化半截失败消息，且 Worker 必须回滚本次未完成回合在 `<spec_dir>` 产生的所有未提交写入**。
- **G4.** 会话按 `owner_user_id` 强隔离：所有会话查询、修改、删除与对话均按 `(id, owner_user_id = current_user)` 检索，查不到（无论不存在还是属于他人）**统一返回 `404`（`100404`）**，防止枚举他人会话 ID；删除用户时取消其活跃回合后级联删除其会话（`ON DELETE CASCADE`）。
- **G5.** `llm_api` 模式托管 `api_key` 仍使用 AES-256-GCM 密文存储，严禁在 DTO、日志、SSE 或错误消息中回显明文；`base_url` 与 `api_key_env` 遵守防 SSRF 与敏感环境变量黑名单。

## Design

### Terms（关键术语）

- **Spec Assistant（需求小助手）**：全局单实例配置表 `assistant_config`（固定 `id = 1`）。
- **`spec_only` 护栏**：CLI 受限工具参数 + `extra_args` 黑名单 + 完整文件/元数据基线备份 + 越界自动还原机制（工程防呆与防 AI 漂移，非对抗恶意宿主机用户的 OS 沙箱）。
- **Assistant Turn（`assistant_turn`）**：落库在 `worker_control_tasks`（通过 `POST /poll { "channel": "control" }` 领取）中的一次小助手 CLI 推理回合，使用独立配额 `max_concurrent_assistant_turn = 2`，不占用步骤 `max_concurrency` 槽位也不占短控制任务 `max_concurrent_control = 8` 配额。

### Core Model & Flow

```mermaid
sequenceDiagram
    participant U as Browser (fetch SSE + Bearer)
    participant S as Server (AssistantService)
    participant W as Worker (control channel)
    participant C as CLI (claude / codex)

    U->>S: POST /api/v1/assistant/sessions/:sid/messages (stream=true)
    S->>S: 校验会话归属(404) + 会话锁(409) + 检查 in_place Run 互斥(409)
    S->>S: 注册内存 eventBroker(buffer=256) -> 写入 worker_control_tasks(assistant_turn)
    W->>S: POST /workers/:id/poll {channel:"control"}
    W->>W: 注入 skills(记录 overlay) -> 备份基线(含 .git/ 与 spec_dir)
    W->>C: 启动 CLI (受限参数, stream-json, --resume cli_session_id)
    loop 实时流式推送 (同时每 30s 经 /control-tasks/:tid/status 续租与感知取消)
        C-->>W: JSON event (thinking / tool_use / tool_result / text)
        W-->>S: POST /workers/:id/control-tasks/:tid/events (带 seq)
        S-->>U: SSE event: thinking / tool_call / tool_result / delta
    end
    C-->>W: 退出 (含新 cli_session_id)
    W->>W: 清理 overlay -> 审计 spec_only 与 .git/ 完整性(越界/取消则全量还原)
    W-->>S: POST /workers/:id/control-tasks/:tid/complete (lease_id, written_specs)
    S->>S: 事务落库 user/assistant 消息与 cli_session_id
    S-->>U: SSE event: done (含 written_specs)
```

1. **数据库变更概要**：
   - 单行表 `assistant_config`（固定 `id = 1`）：`mode` (`'cli'` | `'llm_api'`)、`name`、`cli_type`、`extra_args`、`provider`、`base_url`、`model`、`api_key_encrypted`、`api_key_masked`、`api_key_env`、`system_prompt`、`temperature`、`max_tokens`、`updated_at`；绑定技能表 `assistant_config_skills`。
   - `assistant_sessions` 表：`id`、`owner_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`、`project_id BIGINT REFERENCES projects(id) ON DELETE SET NULL`、`spec_dir TEXT NOT NULL DEFAULT ''`（仅当绑定 `project_id` 时允许非空，且必须位于 `Project.spec_dir` 之内或相等；切换 `project_id` 时重检 `spec_dir` 并清空 `cli_session_id`；Project 删除时同步清空 `project_id`/`cli_session_id`/`spec_dir`）、`title`、`cli_session_id`、`created_at`、`updated_at`。
   - `assistant_messages` 表：`id`、`session_id BIGINT NOT NULL REFERENCES assistant_sessions(id) ON DELETE CASCADE`、`role`、`content`、`thinking`、`tool_calls` (JSONB)、`written_specs` (JSONB `[]string`)、`created_at`。

2. **CLI 协议适配与不支持时的明确降级**：
   - `claude`：使用 `--output-format stream-json --verbose` 解析 `thinking`/`tool_use`/`tool_result`/`text` 并使用 `--resume <cli_session_id>`。
   - `codex`：使用 `--json` 解析结构化事件并支持会话续接。
   - `opencode` / `gemini`（或未来无原生流式事件/不支持 `--resume` 的 CLI）：事件流自动降级为纯文本增量 `delta` 推送，会话续接自动回退为将历史对话摘要拼接进 Prompt；绝不因无 `thinking` 字段而报错。

3. **SSE 传输与断连取消契约**：
   - 前端必须使用 `fetch` 携带 `Authorization: Bearer <token>` 请求 SSE（**严禁把 JWT 放入 URL query**）。
   - Server 在将 `assistant_turn` 入库前先注册内存 `eventBroker`（中间事件 `thinking`/`tool_call`/`tool_result`/`delta` 使用 256 条有界缓冲 + 单调 `seq` + 15s SSE `: ping` 心跳；**为终态 `done`/`error` 预留独立必达槽位/通道**，慢消费者满队列时仅丢弃中间 delta 且 `seq` 仍单调递增，确保 `done`/`error` 绝不丢失）。
   - 若客户端在 `complete` 落库前主动断开 SSE：Server 立即将 `worker_control_tasks` 标为 `cancelled`，Worker 下次 `/status` 轮询（或心跳）感知后终止整个 CLI 子进程组并回滚本轮全部文件写入；若 `complete` 事务已在断连前提交，则该轮完整消息与 `written_specs` 已成功落库保留，不丢弃。

### Slicing Plan（增量切片计划）

1. **Slice 1（单实例配置与成员隔离会话）**：迁移 `assistant_config` 与 `owner_user_id`（`ON DELETE CASCADE`）+ `project_id`（`ON DELETE SET NULL`），落地 `GET/PUT /api/v1/assistant` 与 `/api/v1/assistant/sessions*`（跨用户统一 404），移除多小助手与 Hugging Face。
2. **Slice 2（`assistant_turn` 控制通道 + 实时 SSE + `spec_only` 护栏）**：实现 Worker CLI 流式解析、`/control-tasks/:id/events`、`extra_args` 黑名单、`.git/` + 文件完整备份还原与双向 `in_place` 互斥。
3. **Slice 3（前端重构与 Spec→Workflow 快捷入口）**：重构 `AssistantPage.tsx`（选择 Project、实时展示 thinking/tool_calls、右侧经 `Spec 007` 浏览/编辑 Spec、产出后提供一键带入 `project_id` + `spec_path` 发起 Workflow）。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：非法 `mode`/`cli_type`/`provider`（含 `huggingface`）、`extra_args` 含危险绕过参数、SSRF `base_url`、敏感 `api_key_env`、空消息、`cli` 模式未绑定 `project_id`、或会话 `spec_dir` 越出 `Project.spec_dir` 范围。
- **鉴权与权限（401 / 403 / 404）**：未登录/失效 Token 返回 `401`；普通成员调 `PUT /api/v1/assistant` 返回 `403`；访问不存在或属于他人的会话**统一返回 `404`**。
- **并发与违例（409）**：同一会话并发发消息；目标 Project 存在运行中 `in_place` Run；或触发 `spec_only` 越界写/`.git/` 篡改违例（未发 SSE 头前返回 `409` / `100409`，已发头则推送 `event: error` 且标注 `code: 100409`，所有越界改动均已还原）。
- **基础设施故障与超时（503 / 504）**：Worker 离线、缺少所配 `cli_type`、`llm_api` 缺凭据或上游失败返回 `503`；单回合（含同仓排队）超过 300s 返回 `504`（或 SSE `event: error`），终止进程组并还原未提交文件，绝不持久化半截消息。
- **崩溃与重启恢复**：Server 重启取消所有未完成 `assistant_turn`；Worker 崩溃后租约到期自动回收失败；历史会话保持完整。

## Performance

- 单副本内存 `eventBroker` 零外部依赖；单次 `/control-tasks/:id/events` 上限 1 MiB，单条 `tool_result` 摘要截断至 4 KiB 存库；`--resume` 复用减少全仓重复扫描开销。

## Compatibility & Rollout

- **破坏性变更（无线上存量，直接清理）**：移除 `/api/v1/assistants`（复数）、多小助手表、Hugging Face 与旧本机 Spec 写盘接口，统一收口至 `/api/v1/assistant` + `Spec 007`。

## Security

- `PUT /api/v1/assistant` 仅限 `admin`（`403`）；执行 `assistant_turn` 时严格剥离 `FORGEFLOW_*` 等平台环境变量。
- `extra_args` 黑名单防提示词或误配置禁用 CLI 安全限制；`.git/` 元数据与 `<spec_dir>` 外文件完整基线校验 + 进程组强杀提供可审计、可还原的工程护栏；如需对抗恶意用户 OS 隔离，部署侧以 Docker 容器运行 Worker。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 在 Go Worker 内自建 Linux `bwrap`/`nsjail` + macOS `sandbox-exec` 沙箱 | 理论上有 OS 级隔离 | `sandbox-exec` 已被 Apple 废弃；Claude/Codex 依赖 `~/.claude`、Keychain、Node 运行时，跨平台内核沙箱极易破坏 CLI 认证且维护成本远超 10 人团队收益；需硬隔离时直接用 Docker 跑 Worker 更可靠 |
| 保留纯 LLM API 自造读文件 Tool Loop | 不依赖外部 CLI | 相当于重造半个 Coding Agent，效果远不如原生 CLI |
| CLI `spec_only` 工程护栏 + 可选精简 `llm_api` + Docker 可选容器隔离（采纳） | 读代码精准、远程闭环、零认证破坏、信任边界诚实清晰 | 依赖团队内部基本信任（与允许 `command` 节点一致） |

## Open Questions

- 无阻塞性未决问题（已吸收首轮 Review 意见，明确信任边界、统一跨用户 404、`spec_dir` 子集约束与 `worker_control_tasks` 独立通道）。
