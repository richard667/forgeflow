# Spec: AI 研发工作流节点、模型连接与多 Agent / Harness 编排契约

## Status
Implemented

## Scope
本 spec 在 [002-workflow-execution.md](002-workflow-execution.md) 定义的基础定义格式、状态机（含 `waiting_input`）、并行调度与基础 `command` 节点之上，扩展 AI 研发工作流专属的可观察行为契约，覆盖：

1. **模型连接声明（LLM 与 Hugging Face）**：`definition.models` 配置结构、环境变量凭据引用与脱敏边界。
2. **节点 1 — `chat`（多轮需求对话与双向定稿）**：需求澄清对话 API、AI 主动提议定稿 + 用户确认定稿、产出 Spec 文档。
3. **节点 2 — `agent`（独立 Spec Review 自动打回 + 双 Agent 并行出方案）**：结构化评审、不通过自动 `push_back` 回 `chat` 节点保留历史续聊，评审通过后并行生成开发方案与测试方案。
4. **节点 3 — `harness`（外部 Coding Agent 并行写代码与测试）**：驱动外部 Coding Agent CLI 读取 Spec 与方案编写业务代码和测试用例/测试代码，支持 `fallback`、`write_paths` 边界校验与密钥隔离保证。

**不定义**：
- Workflow 模板基础 CRUD 与草稿保存契约（见 [001-workflow-api.md](001-workflow-api.md)）。
- 通用 `Run`/`StepRun` 状态机、DAG 并行调度、`outputs` 通用提取规则、`command` 节点、Run/日志查询与 `cancel` 基础契约（见 [002-workflow-execution.md](002-workflow-execution.md)）。
- 内部代码分层、代理/存储实现机制与部署拓扑。
- 前端对话页面样式与具体模型提示词调优效果。

## Goal
基于 forgeflow 统一状态机，把“需求多轮对话写 Spec → 独立 Spec 评审（可打回接着聊）→ 并行编写开发/测试方案 → 双外部 Harness 并行编写业务代码与测试代码 → 汇聚部署测试”固化为确定性、可审计、可恢复的端到端 AI 研发契约。

## Invariants
- **I1**: 真实 `api_key` / 平台密钥绝不落盘到 `definition_snapshot`、工作区文件、CLI 进程环境变量、启动参数、日志或错误响应中。
- **I2**: `push_back` 仅原子重置目标 `chat` 节点及其依赖下游的修订与状态，绝不取消或破坏无依赖关系的独立并行分支，并立即取消被重置下游的旧修订在途协程以防死锁。
- **I3**: 评审门禁（`on_reject` / `fail_on_reject`）要求 `approved` 为严格 JSON 布尔值，非法或非布尔值绝不放行下游。
- **I4**: Worker 临时注入的 `Skills`/`AGENTS.md` 清理时按精确增量记录与备份还原，绝不误删仓库原有文件。

## Behavior

### 一、LLM 与 Hugging Face 模型连接契约

- **B1**: `workflows.definition` 可选包含顶层 `models` 对象（键为模型别名，供 `chat` / `agent` / `harness` 节点的 `with.model_ref` 引用），每个模型条目支持三类 `provider`：
  - `openai_compatible`（兼容 OpenAI / DeepSeek / vLLM / Ollama 等 OpenAI Chat Completions 协议）
  - `anthropic`
  - `huggingface`（支持 Hugging Face Inference Providers / Inference Endpoints / TGI OpenAI-compatible 端点）
  - 字段包含：`provider`（必填）、`model`（必填，如 `Qwen/Qwen2.5-Coder-32B-Instruct`、`claude-sonnet-4-20250514`）、`base_url`（可选，仅允许 `http`/`https` 协议且禁止云元数据与默认禁止生产环境私网/回环 SSRF 目标）、`api_key_env`（可选，仅允许声明非平台敏感的环境变量名，严禁读取 `FORGEFLOW_*`、`DATABASE_URL`、`TEST_DATABASE_URL`、云/系统敏感变量，禁止明文写入密钥）及推理参数（`temperature`、`max_tokens`）。
- **B2**: 在 [002-workflow-execution.md](002-workflow-execution.md) B2 规定的静态预检时机（发布为 `active` 或触发 Run），引擎必须额外校验：所有 `with.model_ref` 在 `models` 中已定义、`provider` 合法、`base_url` 满足协议与防 SSRF 规则、`api_key_env` 不在禁止的平台敏感环境变量集合中（若配置了允许白名单则必须在白名单内）、`definition` 中不含明文 `api_key` 字段、`on_reject.target_step_key` 指向已存在的上游 `chat` 节点，且 `chat` / `agent` / `harness` 各自的 `with` 满足必填项约束。

### 二、节点 1：`chat`（多轮需求对话、双向定稿与 Spec 生成）

- **B3**: `type = "chat"` 节点启动时，初始修订号为 `revision = 1`，使用 `with.model_ref`、`with.system_prompt` 与可选 `with.initial_prompt` 生成首轮 AI 引导回复（可通过 B6 查询，服务重启后不丢失），随后将该 `StepRun` 置为 `waiting_input` 并按 [002-workflow-execution.md](002-workflow-execution.md) B5 的并发等待规则更新 `Run` 状态。
- **B4**: `POST /api/v1/runs/:id/steps/:step_key/messages`（需 Bearer JWT）向处于 `waiting_input` 的 `chat` 节点提交用户消息 `{ "content": "..." }`：
  - 该同步接口豁免较短的全局 HTTP `WriteTimeout`/`RequestTimeout`（按推理超时控制），并关联所属 Run 的取消信号。
  - 节点临时进入 `running`，将完整历史对话（包含历史评审打回注入的反馈）连同本条消息发送至目标模型，记录该轮用户消息与 AI 回复后回到 `waiting_input`（服务重启后仍可通过 B6 完整读取）。
  - 返回 HTTP `200`，响应 `data` 包含 `turn`（轮次）、`revision`（当前修订号）、`assistant_message`、`ready_to_complete`（bool，AI 是否判定需求已清晰并提议定稿）以及当 `ready_to_complete = true` 时的 `draft_spec`（Markdown 草案）。
  - 若本次同步模型调用失败或超时（见 E3），不得写入失败消息，节点与 `Run` 必须回退保持 `waiting_input`，允许用户直接重试发送。
- **B5**: **双向定稿**：无论 AI 是否已提议定稿，用户在任意 `waiting_input` 轮次均可调用 `POST /api/v1/runs/:id/steps/:step_key/confirm`（需 Bearer JWT，豁免短全局 HTTP 超时，可选携带人工微调后的 `spec_content`）：
  - 最终 Spec 内容按以下优先级确定：① 请求体提供非空 `spec_content` 时直接采用；② 否则仅当**当前修订最新一轮 assistant 回复**已生成 `draft_spec`（`ready_to_complete = true`）时直接采用（若用户后续又追问且最新轮次未给出新草案，严禁误用早期轮次的过期旧草案）；③ 否则基于全部历史对话调用 `with.model_ref` 汇总生成最终 Spec（若该次模型调用失败则按 E3 返回错误，节点与 `Run` 保持 `waiting_input`）。
  - 服务将最终 Spec 写入 `with.output_file`（如 `artifacts/spec.md`），按 [002-workflow-execution.md](002-workflow-execution.md) B3 校验并发布 `outputs`，将节点置为 `succeeded`，恢复 `Run` 为 `running` 并触发下游节点；返回 HTTP `200`，响应 `data` 包含 `step_key`、`revision`、`status`（`"succeeded"`）及已发布的 `outputs`。
- **B6**: `GET /api/v1/runs/:id/steps/:step_key/messages`（需 Bearer JWT）按时间正序返回该步骤全部历史对话消息（每条含 `revision`、`turn`、`role`、`content`、`created_at`）。

### 三、节点 2：`agent`（Spec Review 自动打回续聊 + 双 Agent 并行方案设计）

- **B7**: `type = "agent"` 节点无人工阻塞地读取 `with.input_files`、渲染 `with.system_prompt` / `with.prompt` 并调用 `with.model_ref`：
  - 当 `with.output_format = "json"` 时，校验返回为合法 JSON 并按 `outputs`（`from = "json"`）提取字段（如 `$.approved`、`$.comments`）。
  - 当声明 `with.output_file` 时，将文档落盘至对应路径（如 `artifacts/dev_plan.md`、`artifacts/test_plan.md`）并按 `outputs`（`from = "file"`）发布。
  - 多个并行 `agent` 节点彼此上下文完全隔离，不共享会话历史。
- **B8**: **Spec Review 自动打回续聊（`push_back`）与独立门禁**：当 `agent` 节点声明了 `with.on_reject`（`{ "target_step_key": "...", "max_revisions": int }`，默认 `max_revisions = 3`）或 `with.fail_on_reject = true` 时，其 JSON 输出中的 `approved` 字段必须为严格布尔类型（缺失或为字符串 `"false"` 等非布尔值时按 E5 判定评审节点 `failed` 并阻断下游）：
  - 当配置 `with.on_reject` 且 `approved == false`（注：`revision` 从 `1` 开始计数，`max_revisions` 表示包含首版在内的最大总修订版数，例如 `max_revisions = 3` 最多允许被打回 2 次）：若当前 `revision < max_revisions`，在事务内原子将目标 `chat` 节点的修订号递增为 `revision + 1`、**保留该 `chat` 节点原有全部对话历史**、向对话中追加一条 `role = "review_feedback"` 的评审意见消息，并尝试由 AI 基于评审意见生成一条新的澄清追问（若该次自动追问调用失败，仍保留 `review_feedback` 消息不中断流程）；随后将目标 `chat` 节点置为 `waiting_input` 并按 [002-workflow-execution.md](002-workflow-execution.md) B5 更新 `Run` 状态，同时**仅将目标节点受影响的依赖下游节点重置为 `pending` 并立即取消其旧修订在途协程**（不得取消或重置无依赖关系的独立并行分支，历史修订轮次的评审记录与日志保留可查）。用户可直接通过 B4 接着与 AI 对话完善需求并经 B5 重新定稿。
  - 若未配置 `with.on_reject` 但声明了 `with.fail_on_reject = true`（适用于从仓库文件开始的独立 Spec 评审门禁节点）且评审输出判定 `approved == false` 时，评审步骤置为 `failed` 并记录评审意见，阻断下游节点。

### 四、节点 3：`harness`（外部 Coding Agent 读 Spec 写业务代码与测试代码）

- **B9**: `type = "harness"` 节点驱动外部 Coding Agent CLI（`with.provider` 指定主执行器，如 `claude`、`codex`、`opencode`；可选 `with.fallback` 指定失败降级列表）：
  - 若模板绑定了 `worker_id`（即使未声明 `agent_ref`），同样派发至目标 Worker 执行并透传 `fallback` 列表。
  - 读取 `with.input_files`（如 `spec.md`、`dev_plan.md` 或 `test_plan.md`；声明的输入文件缺失时明确失败）与 `with.prompt`，在受控工作目录中运行外部 CLI，直接编写业务代码或编写测试用例与测试代码；超时或取消时立即终止整个子进程组。
  - 若配置 `with.write_paths`（目录前缀白名单），节点结束前校验所有新增/修改/删除文件均位于白名单范围内；并行运行的多个 `harness` 节点必须各自声明互不重叠的 `write_paths`（若任一方未声明 `write_paths` 视为全工作区可写，同样判定重叠），否则按 E1 拒绝。
  - 节点内置暴露 `builtin` 输出字段 `changed_files` 与 `exit_code`，配合 [002-workflow-execution.md](002-workflow-execution.md) B3 的 `from = "builtin"` 规则发布；成功退出且通过白名单校验后置为 `succeeded`，并按 [002-workflow-execution.md](002-workflow-execution.md) B6 解锁下游汇聚的 `command` 部署测试节点。
- **B10**: **密钥隔离保证**：当 `harness` 节点通过 `with.model_ref` 接入 LLM 或 Hugging Face 模型时，`api_key_env` 对应的真实密钥值及平台敏感环境变量均自动剥离，不得出现在外部 CLI 进程的环境变量、启动参数、工作区文件、节点日志（`GET .../logs`）及错误响应中，且不同 CLI 与模型协议（如 `claude` 搭配 OpenAI 协议的 Hugging Face 模型，含工具定义/调用/结果桥接）均可在密钥隔离前提下透明完成调用。

### 五、独立 CLI Agent 与 AI 小助手双模式编排及按次隔离注入

- **B11**: 工作流 AI 节点（`chat`、`agent`、`harness`）支持通过 `with.agent_ref` 引用 [004-agent-management.md](004-agent-management.md) 中的独立 CLI Agent，且 `chat`/`agent` 节点支持通过 `with.assistant_ref` 引用 [006-ai-assistant.md](006-ai-assistant.md) 中的 AI 小助手（此时可省略 `with.model_ref` 与 `with.system_prompt`）；同一 Agent、小助手及同类步骤允许在单条工作流中任意重复使用。发布为 `active` 或触发 Run 时必须校验：所有 `agent_ref`/`assistant_ref` 均存在；当存在 `agent_ref` 时模板必须绑定 `worker_id` 且目标 Worker 满足每个引用 CLI Agent 的绑定条件（目标 Worker 与引用 CLI Agent 绑定的 `worker_id` 一致且具备对应的可用 `cli_type`），否则按 E1 返回 `400`。触发 Run 时将引用的 CLI Agent（含绑定的 `Skills`、`AGENTS.md`、`system_prompt`、`permission_mode`、`extra_args`）及 AI 小助手非敏感配置物化锁定进本次 Run 快照（严禁在快照中存明文 `api_key`）。
- **B12**: **按次隔离注入与 `chat` 双模式执行**：Worker 执行 CLI Agent 步骤时，先将服务端下发的上游归档输入文件（如隔离模式下的定稿 Spec）同步至工作区，再将快照中的 `Skills`（写入 `.claude/skills/<key>/` 与 `.agents/skills/<key>/`）、`AGENTS.md` 与 `system_prompt` 临时物化到本次任务工作区，并精确记录新建目录与既有文件备份；任务结束后按记录自动清理与还原，绝不污染或误删代码仓库原有文件与宿主机全局目录。`chat` 节点引用 `with.assistant_ref` 时由 Server 直接调用 AI 小助手 LLM 端点（自动注入其 `system_prompt` 与绑定 `Skills`）；引用 `with.agent_ref` 时由绑定 Worker 执行对应 CLI（优先使用该步骤持久化的原生 `session_id` 续接会话，不支持或失败时自动回退为完整历史对话上下文拼接），对外保持 B4–B6 对话与双向定稿契约一致。

## Errors

### 校验与入参错误（Validation）
- **E1**: 违反 B1–B2、B9、B11（引用未声明 `model_ref`、不支持的 `provider`、非法 `base_url` 协议或被禁 SSRF 目标、被禁的平台敏感 `api_key_env`、在 `definition` 中明文写入 `api_key`、`on_reject.target_step_key` 非上游 `chat` 节点、并行 `harness` 节点 `write_paths` 重叠、引用不存在的 `agent_ref`/`assistant_ref`、绑定 Worker 不满足 CLI Agent 条件或缺少节点必填 `with` 字段）时，发布为 `active` 或触发 Run 被拒绝，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E2**: 运行期 `api_key_env` 指定的环境变量缺失或为空时，节点置为 `failed` 并记录脱敏错误原因（严禁打印密钥内容）。
- **E3**: LLM / Hugging Face 接口返回 4xx/5xx、限流（429）或超时时，按 `retry` 对瞬时错误（429/5xx/网络超时）重试；耗尽后后台节点（`agent` / `harness` / `chat` 启动首轮）置为 `failed`；同步对话与定稿接口（`POST .../messages` 与需调用模型的 `POST .../confirm`）返回 HTTP `504`（`100504`）或 HTTP `503`（`100503`），且节点与 `Run` 必须保持 `waiting_input` 不丢弃既有对话状态。
- **E4**: 对非 `chat` 节点、未处于 `waiting_input` 的步骤或已终态的 Run 调用 `messages` / `confirm` 时，返回 HTTP `409`（`100409`）且不修改状态；Run 或 Step 不存在返回 HTTP `404`（`100404`）；未携带有效 Bearer JWT 返回 HTTP `401`（`100401`）。
- **E5**: `agent` 节点声明 `output_format = "json"` 但模型输出非合法 JSON、缺少 `outputs` 所需 JSONPath、或评审门禁节点（`on_reject`/`fail_on_reject`）的 `approved` 非严格布尔类型时，按 `retry` 重试，耗尽后置为 `failed` 并阻断下游。
- **E6**: `review_spec` 触发 `push_back` 且已达到 `max_revisions` 上限时，不再回退，评审节点置为 `failed` 并记录 `max_revisions_exceeded`，阻断下游。
- **E7**: `harness` 节点指定的外部 CLI 不可用且所有 `fallback` 均失败、声明的 `input_files` 缺失、修改或删除文件超出 `write_paths` 白名单、执行超时或非零退出时，立即终止子进程组、记录 `exit_code` 与 stderr 摘要并将节点置为 `failed`。

### 明确不支持 / Must Not
- 严禁在 `definition` 或 Run `definition_snapshot` 中存储明文 `api_key`。
- 严禁评审节点对非布尔 `approved`（如字符串 `"false"`）按通过放行。
- 严禁 `chat` 空 `confirm` 复用后续追问之前的过期旧 `draft_spec`。
- 严禁 `push_back` 误杀与目标 `chat` 无依赖关系的独立并行步骤。

## Examples

### 1. 完整三阶段 AI 研发工作流模板（对齐 Spec 001 `POST /api/v1/workflows`）

```json
{
  "key": "ai-feature-delivery",
  "name": "AI 驱动端到端研发交付流",
  "description": "需求对话写 Spec -> Spec Review(可打回续聊) -> 并行开发/测试方案 -> 双 Harness 并行编码与写测试 -> 部署测试",
  "definition": {
    "schema_version": "v1",
    "params": {
      "service_name": "demo-service",
      "deploy_env": "staging"
    },
    "models": {
      "analyst_llm": {
        "provider": "anthropic",
        "model": "claude-sonnet-4-20250514",
        "api_key_env": "ANTHROPIC_API_KEY",
        "temperature": 0.3
      },
      "hf_coder": {
        "provider": "huggingface",
        "model": "Qwen/Qwen2.5-Coder-32B-Instruct",
        "base_url": "https://router.huggingface.co/v1",
        "api_key_env": "HF_TOKEN",
        "temperature": 0.2,
        "max_tokens": 8192
      }
    },
    "steps": [
      {
        "key": "clarify_spec",
        "name": "需求对话与 Spec 生成",
        "type": "chat",
        "with": {
          "model_ref": "analyst_llm",
          "system_prompt": "你是需求与架构分析师。通过多轮对话向用户澄清功能范围、接口契约、异常场景与验收标准；信息齐备时提出定稿建议并输出 Markdown Spec 草案。",
          "initial_prompt": "请描述你想为 ${params.service_name} 实现的新需求。",
          "output_file": "artifacts/spec.md"
        },
        "outputs": {
          "spec_path": { "from": "file", "path": "artifacts/spec.md" }
        }
      },
      {
        "key": "review_spec",
        "name": "Spec 评审",
        "type": "agent",
        "depends_on": ["clarify_spec"],
        "with": {
          "model_ref": "analyst_llm",
          "system_prompt": "你是 Spec Reviewer，严格检查完整性、可测试性与边界条件，返回 JSON：{\"approved\": true/false, \"comments\": \"...\"}。",
          "input_files": ["${steps.clarify_spec.outputs.spec_path}"],
          "output_format": "json",
          "on_reject": {
            "target_step_key": "clarify_spec",
            "max_revisions": 3
          }
        },
        "outputs": {
          "approved": { "from": "json", "path": "$.approved" },
          "comments": { "from": "json", "path": "$.comments" }
        }
      },
      {
        "key": "write_dev_plan",
        "name": "编写开发方案",
        "type": "agent",
        "depends_on": ["review_spec"],
        "with": {
          "model_ref": "analyst_llm",
          "system_prompt": "你是后端架构师，基于已通过评审的 Spec 编写详细模块与接口开发方案。",
          "input_files": ["${steps.clarify_spec.outputs.spec_path}"],
          "output_file": "artifacts/dev_plan.md"
        },
        "outputs": {
          "plan_path": { "from": "file", "path": "artifacts/dev_plan.md" }
        }
      },
      {
        "key": "write_test_plan",
        "name": "编写测试方案",
        "type": "agent",
        "depends_on": ["review_spec"],
        "with": {
          "model_ref": "analyst_llm",
          "system_prompt": "你是 QA 架构师，基于已通过评审的 Spec 编写黑盒契约测试用例与验收方案。",
          "input_files": ["${steps.clarify_spec.outputs.spec_path}"],
          "output_file": "artifacts/test_plan.md"
        },
        "outputs": {
          "plan_path": { "from": "file", "path": "artifacts/test_plan.md" }
        }
      },
      {
        "key": "implement_code",
        "name": "Harness 编写业务代码",
        "type": "harness",
        "depends_on": ["write_dev_plan"],
        "timeout_sec": 900,
        "retry": { "limit": 1, "interval_sec": 5 },
        "with": {
          "provider": "claude",
          "fallback": [
            { "provider": "codex" },
            { "provider": "opencode" }
          ],
          "model_ref": "hf_coder",
          "input_files": [
            "${steps.clarify_spec.outputs.spec_path}",
            "${steps.write_dev_plan.outputs.plan_path}"
          ],
          "write_paths": ["cmd/", "handler/", "service/", "dal/"],
          "prompt": "严格依据 Spec 与开发方案实现业务代码并确保本地编译通过。"
        },
        "outputs": {
          "changed_files": { "from": "builtin", "path": "changed_files" }
        }
      },
      {
        "key": "implement_tests",
        "name": "Harness 编写测试用例与测试代码",
        "type": "harness",
        "depends_on": ["write_test_plan"],
        "timeout_sec": 900,
        "retry": { "limit": 1, "interval_sec": 5 },
        "with": {
          "provider": "claude",
          "fallback": [
            { "provider": "codex" },
            { "provider": "opencode" }
          ],
          "model_ref": "hf_coder",
          "input_files": [
            "${steps.clarify_spec.outputs.spec_path}",
            "${steps.write_test_plan.outputs.plan_path}"
          ],
          "write_paths": ["conformance/", "tests/"],
          "prompt": "严格依据 Spec 与测试方案编写自动化测试用例与静态 testdata。"
        },
        "outputs": {
          "test_files": { "from": "builtin", "path": "changed_files" }
        }
      },
      {
        "key": "deploy_and_test",
        "name": "部署并执行自动化测试",
        "type": "command",
        "depends_on": ["implement_code", "implement_tests"],
        "timeout_sec": 600,
        "with": {
          "env": {
            "DEPLOY_ENV": "${params.deploy_env}"
          },
          "cmd": "./scripts/deploy.sh \"$DEPLOY_ENV\" && ./scripts/run_tests.sh --report artifacts/test_report.json"
        },
        "outputs": {
          "report_path": { "from": "file", "path": "artifacts/test_report.json" }
        }
      }
    ],
    "outputs": {
      "spec": "${steps.clarify_spec.outputs.spec_path}",
      "dev_plan": "${steps.write_dev_plan.outputs.plan_path}",
      "test_plan": "${steps.write_test_plan.outputs.plan_path}",
      "test_report": "${steps.deploy_and_test.outputs.report_path}"
    }
  }
}
```

### 2. 需求对话与打回续聊交互样例

1. 用户回复（`POST /api/v1/runs/101/steps/clarify_spec/messages`）：
```json
{ "content": "需要支持按项目维度查询历史测试报告，采用 cursor 分页。" }
```
2. 响应（AI 判定信息齐备，主动提议定稿）：
```json
{
  "code": 0,
  "message": "ok",
  "request_id": "req-msg-03",
  "data": {
    "turn": 3,
    "revision": 1,
    "assistant_message": "需求边界和分页契约已清晰，我已整理好 Spec 草案，请确认是否定稿进入评审。",
    "ready_to_complete": true,
    "draft_spec": "# Spec: 测试报告查询..."
  }
}
```
3. 用户确认定稿（`POST /api/v1/runs/101/steps/clarify_spec/confirm`）：
```json
{}
```
4. 若 `review_spec` 返回 `approved: false`，`clarify_spec` 自动回到 `waiting_input`（`revision: 2`），保留既有历史对话并追加评审意见，用户继续通过步骤 1 续聊后再次定稿。

## Conformance
- [ai_dev_workflow_test.go](../../conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go)

## Related Docs
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [004-agent-management.md](004-agent-management.md)
  - [006-ai-assistant.md](006-ai-assistant.md)
