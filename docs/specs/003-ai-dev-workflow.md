# Spec: 统一 CLI Agent 工作流节点执行与隔离注入契约

## Status
Partially implemented (待按 RFC 001/003 落地)

## Scope
本 spec 在 [002-workflow-execution.md](002-workflow-execution.md) 定义的三节点基础格式与执行内核之上，定义工作流中 **统一 `type = "agent"` 节点** 的完整可观察行为契约，覆盖：

1. 通过 `with.agent_ref` 引用 [004-agent-management.md](004-agent-management.md) 中跨节点可复用的逻辑 CLI Agent 角色档案。
2. 三种权限模式（`readonly` / `write_paths` / `full_auto`）与支持 Glob 及 `!` 排除规则的 `write_paths` 静态防冲突与运行期物理审计。
3. 结构化 JSON 评审门禁（`fail_on_reject`）、`${run.spec_path}` 输入注入、多 CLI 降级（`fallback_cli_types`）、人工审批打回意见注入，以及按次隔离注入 `Skills`/`AGENTS.md` 与环境变量净化。

**不定义**：
- 独立需求小助手与仓库级 Spec 编写对话（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 通用 `Run`/`StepRun` 状态机、`command`/`approval` 节点、结构化事件存储与 Git Worktree 分支交付闭环（见 [002-workflow-execution.md](002-workflow-execution.md)）。
- Worker 发现与 CLI Agent 档案 CRUD（见 [004-agent-management.md](004-agent-management.md)）。

## Goal
用单一清晰、全由宿主机已登录 Coding Agent CLI 驱动的 `agent` 节点，统一承载 Spec 评审门禁、并行开发/测试方案设计、业务代码与测试代码编写，彻底消除早期 `models`/Hugging Face/Proxy/`harness`/`chat` 带来的概念重叠与维护重负。

## Invariants
- **I1**: 平台不托管工作流节点的模型密钥；`definition` 与 `definition_snapshot` 中严禁出现明文 `api_key` 或 `models` 配置，Worker 执行 CLI 时强制剥离 `FORGEFLOW_*` 等平台敏感环境变量。
- **I2**: `readonly` 节点不得对仓库留下任何新增/修改/删除文件；`write_paths` 节点不得修改白名单 Glob 之外的任何文件（含经符号链接绕过）；一旦发生越界改动，Worker 必须在标记节点失败前还原越界文件，绝不将其提交至 Run 分支。
- **I3**: 评审门禁（`fail_on_reject = true`）要求 `$.approved` 为严格 JSON 布尔值，缺失或非布尔值绝不放行下游。
- **I4**: Worker 临时注入工作区的 `Skills` 与 `AGENTS.md` 在步骤结束（无论成功、失败、超时或取消）时按精确增量记录清理与还原，绝不误删或污染仓库原有文件与宿主机全局目录。

## Behavior

### 一、统一 `agent` 节点配置与静态预检

- **B1**: `type = "agent"` 节点的 `with` 对象支持以下字段（同一 `agent_ref` 允许在单条工作流中任意重复使用）：
  - `agent_ref`（必填，string）：指向 [004-agent-management.md](004-agent-management.md) 中已存在的逻辑 CLI Agent `key`。
  - `prompt`（必填，非空 string）：本步骤任务指令，支持 `${run.spec_path}`、`${run.branch}`、`${params.<k>}` 与上游 `${steps.<step_key>.outputs.<k>}` 变量插值。
  - `input_files`（可选，`[]string`）：相对工作区的输入文件清单（支持变量引用，如 `["${run.spec_path}", "${steps.write_dev_plan.outputs.plan_path}"]`）。
  - `permission_mode`（可选，`"readonly"` | `"write_paths"` | `"full_auto"`）：缺省继承所引用 Agent 的默认 `permission_mode`。
  - `write_paths`（可选，`[]string`）：仅在有效 `permission_mode = "write_paths"` 时生效，支持标准路径 Glob（如 `service/**/*.go`、`conformance/**`）与否定排除规则（如 `!**/*_test.go`），禁止绝对路径或 `..`。
  - `output_format`（可选，`"text"` | `"json"`，默认 `"text"`）与 `output_file`（可选，相对路径，自动写入或校验生成文件）。
  - `fail_on_reject`（可选，bool）：设为 `true` 时作为自动化评审门禁节点。
  - `fallback_cli_types`（可选，`[]string`，元素限于 `claude` | `codex` | `opencode` | `gemini`）：主 CLI 失败时在同一 Worker 上按序降级尝试的其他 CLI 类型。
- **B2**: 在发布为 `active` 与触发 `Run` 时必须执行以下静态校验：
  - 所有 `with.agent_ref` 在平台中存在；`permission_mode`、`fallback_cli_types` 与 `write_paths` Glob 语法均合法；当 `fail_on_reject = true` 时必须显式声明 `output_format = "json"`；
  - **并行可写防冲突**：若两个无祖先/后代关系的 `agent` 节点均可能写文件（有效 `permission_mode != "readonly"`），则两者均必须处于 `write_paths` 模式、声明非空 `write_paths` 且静态可判定写集合互斥（目录前缀不相交，或通过显式互补 Glob/否定规则排除重叠，如 `["**/*.go", "!**/*_test.go"]` 与 `["**/*_test.go"]`）；无法判定互斥则拒绝（`400`）；
  - 触发 `Run` 时额外校验：目标 `Project` 所属 Worker 满足每个引用 Agent 的 `cli_type`（存在于该 Worker 已发现可用 `runtimes` 中）及可选 `pinned_worker_id`（若已设置则须与目标 Worker ID 一致）；校验通过后将 Agent 的完整档案（含绑定的 `Skills`、`AGENTS.md`、`system_prompt`、`permission_mode`、`extra_args`）物化锁定进本次 Run 快照。

### 二、只读评审、可写编码与多 CLI 降级

- **B3**: **只读分析与 JSON 评审门禁**（`permission_mode = "readonly"` / `output_format = "json"` / `fail_on_reject = true`）：
  - Worker 先校验所有 `input_files` 均存在于工作区内（缺失则明确失败），调用目标 CLI 执行评审或分析；
  - 若 `output_format = "json"`，校验最终输出为合法 JSON 并按 [002-workflow-execution.md](002-workflow-execution.md) B3 提取 `outputs`（`from = "json"`）；
  - 若 `fail_on_reject = true`，校验 `$.approved` 为严格 JSON 布尔值：为 `true` 才置为 `succeeded` 放行下游；为 `false`、缺失或为字符串 `"false"` 等非布尔值时置为 `failed` 并阻断下游；
  - 若 `permission_mode = "readonly"` 期间工作区产生任何文件增删改，Worker 必须立即还原改动并将该步骤置为 `failed`。
- **B4**: **方案产出与代码/测试编写**（`permission_mode = "write_paths"` | `"full_auto"`）：
  - 支持读取 `input_files`（含 `${run.spec_path}`）直接生成方案文档（写入并校验 `output_file`）或编写业务代码与测试代码；
  - 若有效模式为 `write_paths`，步骤结束前 Worker 扫描工作区全部新增/修改/删除文件（逐段校验防符号链接逃逸）并按顺序匹配 `write_paths` Glob 与 `!` 排除规则；任意越界变更均须立即还原并置为 `failed`；
  - 通过校验后，在 `git_worktree` 模式下自动执行步骤 Commit 并暴露内置 `builtin` 输出字段 `changed_files`、`exit_code` 与 `commit_sha`。
- **B5**: **多 CLI 降级与超时/取消控制**：当主 `cli_type` 启动不可用或非零退出时，Worker 依次检查 `fallback_cli_types` 中在本机已发现可用的 CLI 类型并降级重试；达到 `timeout_sec` 或收到 Run 取消信号时立即终止整个子进程组，回收孤儿进程并清理临时注入文件。

### 三、按次隔离注入、结构化事件流与重试反馈

- **B6**: **按次隔离注入与环境净化**：Worker 执行 `agent` 步骤前，先同步上游归档输入文件至工作区，再将 Run 快照中的 `Skills`（写入 `.claude/skills/<key>/` 与 `.agents/skills/<key>/`）与 `AGENTS.md`（存在时）临时物化至工作区并精确记录新建路径与既有文件备份；执行 CLI 子进程时强制剥离 `FORGEFLOW_*` 等平台敏感环境变量，完全复用宿主机 CLI 登录态；步骤结束（成功、失败、超时或取消）均严格按记录清理与还原。
- **B7**: **结构化过程事件与人工审批重试反馈**：
  - Worker 解析 CLI 结构化流式输出（如 `stream-json` / `--json`），通过 [002-workflow-execution.md](002-workflow-execution.md) B14 的 `/tasks/:task_id/events` 实时上报 `thinking`、`tool_call`、`tool_result`、`file_change` 事件；
  - 当该步骤因 [002-workflow-execution.md](002-workflow-execution.md) B11 的 `approval` 节点 `decision = "retry"` 被打回重跑（`revision > 1`）时，引擎自动将人工评审意见（`comment`）拼入本轮执行 Prompt 上下文。

## Errors

### 校验与入参错误（Validation）
- **E1**: 违反 B1–B2（使用已移除的 `chat`/`harness` 节点或顶层 `models`、载荷夹带明文 `api_key`、引用不存在的 `agent_ref`、非法 `permission_mode`/`fallback_cli_types`/Glob 规则、`fail_on_reject = true` 未配 `output_format = "json"`、并行可写 `agent` 节点未证明 `write_paths` 互斥、或触发 Run 时目标 Project 所属 Worker 不满足引用 Agent 的 `cli_type` 或 `pinned_worker_id`）时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E2**: `output_format = "json"` 但 CLI 输出非合法 JSON、缺少所需 JSONPath，或 `fail_on_reject = true` 时 `$.approved` 非严格布尔值或为 `false`，按 `retry` 重试（评审明确 `approved = false` 不盲目重试），耗尽/拒收后置为 `failed` 并阻断下游。
- **E3**: 声明的 `input_files` 缺失、`readonly` 节点非法改动仓库文件、或 `write_paths` 节点发生白名单外文件增删改（含符号链接逃逸）时，Worker 必须还原越界改动、记录违例路径摘要并将节点置为 `failed`。
- **E4**: 主 CLI 与所有可用 `fallback_cli_types` 均执行失败、非零退出或超时时，立即终止子进程组、清理临时注入文件、记录 `exit_code` 与 stderr 摘要并将节点置为 `failed`。

### 明确不支持 / Must Not
- 严禁在 `definition` 或 Run 快照中定义 `models`、明文 `api_key`、`assistant_ref`、`chat` 节点或 `harness` 节点。
- 严禁评审门禁对非布尔 `approved`（如 `"false"`、`1`）按通过放行。
- 严禁将越界文件改动保留在工作区或提交到 `forgeflow/run-<id>` 分支。

## Examples
完整 Spec 驱动 AI 研发交付流（`POST /api/v1/workflows`）：
```json
{
  "key": "ai-spec-delivery",
  "name": "Spec 驱动多 Agent 研发交付流",
  "description": "Spec 评审 -> 并行方案设计 -> 人工方案审批(可打回重试) -> 编码 -> 写测试 -> 自动化验证",
  "default_project_id": 1,
  "definition": {
    "schema_version": "v1",
    "steps": [
      {
        "key": "review_spec",
        "name": "Spec 评审门禁",
        "type": "agent",
        "with": {
          "agent_ref": "spec-reviewer",
          "permission_mode": "readonly",
          "input_files": ["${run.spec_path}"],
          "output_format": "json",
          "fail_on_reject": true,
          "prompt": "结合当前仓库代码评审 ${run.spec_path}，返回 JSON {\"approved\": true/false, \"comments\": \"...\"}。"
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
          "agent_ref": "backend-architect",
          "permission_mode": "write_paths",
          "write_paths": ["artifacts/dev_plan.md"],
          "input_files": ["${run.spec_path}"],
          "output_file": "artifacts/dev_plan.md",
          "prompt": "依据 ${run.spec_path} 输出模块与接口开发方案。"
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
          "agent_ref": "qa-architect",
          "permission_mode": "write_paths",
          "write_paths": ["artifacts/test_plan.md"],
          "input_files": ["${run.spec_path}"],
          "output_file": "artifacts/test_plan.md",
          "prompt": "依据 ${run.spec_path} 输出黑盒测试用例方案。"
        },
        "outputs": {
          "plan_path": { "from": "file", "path": "artifacts/test_plan.md" }
        }
      },
      {
        "key": "approve_plans",
        "name": "人工方案审批",
        "type": "approval",
        "depends_on": ["write_dev_plan", "write_test_plan"],
        "with": {
          "message": "请审阅开发方案与测试方案，通过后开始自动编码。",
          "review_files": [
            "${steps.write_dev_plan.outputs.plan_path}",
            "${steps.write_test_plan.outputs.plan_path}"
          ],
          "on_reject_retry": {
            "target_step_key": "write_dev_plan",
            "max_retries": 3
          }
        }
      },
      {
        "key": "implement_code",
        "name": "编写业务代码",
        "type": "agent",
        "depends_on": ["approve_plans"],
        "timeout_sec": 900,
        "with": {
          "agent_ref": "go-coder",
          "permission_mode": "write_paths",
          "write_paths": ["**/*.go", "!**/*_test.go", "dal/migrations/**"],
          "fallback_cli_types": ["codex"],
          "input_files": [
            "${run.spec_path}",
            "${steps.write_dev_plan.outputs.plan_path}"
          ],
          "prompt": "严格按 Spec 与开发方案实现业务代码并确保编译通过。"
        },
        "outputs": {
          "changed_files": { "from": "builtin", "path": "changed_files" },
          "commit_sha": { "from": "builtin", "path": "commit_sha" }
        }
      },
      {
        "key": "implement_tests",
        "name": "编写自动化测试",
        "type": "agent",
        "depends_on": ["implement_code"],
        "timeout_sec": 900,
        "with": {
          "agent_ref": "qa-coder",
          "permission_mode": "write_paths",
          "write_paths": ["**/*_test.go", "conformance/**"],
          "input_files": [
            "${run.spec_path}",
            "${steps.write_test_plan.outputs.plan_path}"
          ],
          "prompt": "依据 Spec 与测试方案编写单测与黑盒契约测试。"
        },
        "outputs": {
          "test_files": { "from": "builtin", "path": "changed_files" }
        }
      },
      {
        "key": "verify",
        "name": "静态检查与测试验证",
        "type": "command",
        "depends_on": ["implement_tests"],
        "timeout_sec": 600,
        "with": {
          "cmd": "make check && make test"
        }
      }
    ]
  }
}
```

## Conformance
- [ai_dev_workflow_test.go](../../conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 003: Workflow 三节点收敛、结构化事件流与 Git Worktree 交付闭环](../rfcs/003-workflow-simplification-and-git-delivery.md)
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [004-agent-management.md](004-agent-management.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
