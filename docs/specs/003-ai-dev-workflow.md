# Spec: 统一 CLI Agent 工作流节点执行与隔离注入契约

## Status
Partially implemented (待按 RFC 005 落地)

## Scope
本 spec 在 [002-workflow-execution.md](002-workflow-execution.md) 定义的三节点基础格式与单一 `git_worktree` 执行内核之上，定义个人工作流中 **统一 `type = "agent"` 节点** 的完整可观察行为契约，覆盖：

1. 通过 `with.agent_ref` 引用 [004-agent-management.md](004-agent-management.md) 中**当前登录用户本人名下**的逻辑 CLI Agent 角色档案。
2. 三种权限模式（`readonly` < `write_paths` < `full_auto`）的单调收紧规则、锚定 Monorepo 有效项目根（`<worktree>/<sub_path>`）的严格 POSIX Glob `write_paths` 运行期物理审计与精准提交顺序。
3. 结构化 JSON 评审门禁（`fail_on_reject`）、`${run.spec_path}` 输入注入、多 CLI 降级（`fallback_cli_types`）、人工审批打回意见注入，以及按次隔离注入共享 `Skills`/个人 `AGENTS.md` 与环境变量净化（严禁注入任何 Git PAT）。

**不定义**：
- 个人需求小助手与仓库级 Spec 编写对话（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 通用 `Run`/`StepRun` 状态机、单 Run 可写线性约束、`command`/`approval` 节点、结构化事件存储与 Git PR/MR 交付闭环（见 [002-workflow-execution.md](002-workflow-execution.md)）。
- 个人 Worker 发现与 CLI Agent 档案 CRUD（见 [004-agent-management.md](004-agent-management.md)）。

## Goal
用单一清晰、全由个人 Worker 宿主机已登录 Coding Agent CLI 驱动的 `agent` 节点，统一承载只读评审、并行只读方案产出、线性业务代码编写与测试代码编写，同时确保 Monorepo 子路径边界受控、CLI 子进程零凭据暴露且 Worktree 零踩踏。

## Invariants
- **I1**: 平台不托管工作流节点的模型密钥；`definition` 与 `definition_snapshot` 中严禁出现明文 `api_key` 或 `models` 配置；Worker 执行 CLI 时强制剥离 `FORGEFLOW_*` 等平台敏感环境变量，且**严禁将任何个人 Git PAT 注入 CLI 子进程环境或工作区文件**。
- **I2**: 步骤 `permission_mode` 仅允许继承或单调收紧所引用本人 Agent 的默认权限（`readonly < write_paths < full_auto`），严禁放宽；有效 `write_paths` 模式禁止空规则列表，且当 Project 配置 `sub_path` 时所有变更必须严格位于 `<sub_path>` 内并命中白名单；任何越界改动或 `.git/` 篡改必须在标记步骤失败前由 Worker 全量还原，绝不提交至 Run 分支。
- **I3**: 评审门禁（`fail_on_reject = true`）要求 `$.approved` 为严格 JSON 布尔值，缺失或非布尔值绝不放行下游；明确 `approved = false` 直接失败阻断，不触发无意义重试。
- **I4**: Worker 严格遵循 `inject overlay -> capture baseline -> run CLI -> cleanup overlay -> audit -> git add -- <audited repo-relative paths> && commit` 顺序，显式将临时注入的 `.claude/**`、`.agents/**`、`AGENTS.md` 排除于审计与提交之外，任务结束无论成败均精确还原工作区。

## Behavior

### 一、统一 `agent` 节点配置、单调权限与静态预检

- **B1**: `type = "agent"` 节点的 `with` 对象支持以下字段（同一 `agent_ref` 允许在单条工作流中任意重复使用）：
  - `agent_ref`（必填，string）：指向 [004-agent-management.md](004-agent-management.md) 中**当前登录用户本人名下**已存在的逻辑 CLI Agent `key`。
  - `prompt`（必填，非空 string）：本步骤任务指令，支持 `${run.spec_path}`、`${run.branch}`、`${params.<k>}` 与上游 `${steps.<step_key>.outputs.<k>}` 变量插值。
  - `input_files`（可选，`[]string`）：相对有效项目根（`<worktree>/<sub_path>`）的输入清单（可引用工作区文件、`${run.spec_path}` 或上游已归档的 `output_file`）。
  - `permission_mode`（可选，`"readonly"` | `"write_paths"` | `"full_auto"`）：缺省继承所引用 Agent 的默认 `permission_mode`；若显式指定则只能等于或严于 Agent 默认值（`readonly < write_paths < full_auto`），严禁放宽。
  - `write_paths`（当有效 `permission_mode = "write_paths"` 时**必填且至少包含一条正向规则**，`[]string`）：遵循确定性 POSIX 路径段 Glob 语法，锚定于有效项目根（`<worktree>/<sub_path>`）——`/` 分隔相对路径、禁止绝对路径/`..`/空段、`*`/`?` 不跨 `/`、`**` 作为完整段匹配 0 个或多个目录、全路径锚定、无通配符路径仅精确匹配该文件（目录子树须写 `dir/**`）、`!` 否定规则永远优先于正向规则（禁止纯否定列表），在大小写不敏感文件系统按小写折叠统一比对；当 Project 设置了 `sub_path` 时，对 `<sub_path>` 之外仓库文件的任何修改均视为越界违例。
  - `output_format`（可选，`"text"` | `"json"`，默认 `"text"`）与 `output_file`（可选，相对有效项目根路径）：
    - 当有效模式为 `readonly` 时，`output_file` 由 Worker 直接将 CLI 最终文本/JSON 输出写入步骤归档产物（不修改 Git 工作区，因此允许多个 `readonly` 节点并行产出不同 `output_file`）；
    - 当有效模式为 `write_paths` 时，若声明 `output_file` 则该路径必须命中 `write_paths` 规则。
  - `fail_on_reject`（可选，bool）：设为 `true` 时须配合 `output_format = "json"`，作为自动化评审门禁节点。
  - `fallback_cli_types`（可选，`[]string`，元素限于 `claude` | `codex` | `opencode` | `gemini`）：主 CLI 失败时在本人同一 Worker 上按序降级尝试的其他 CLI 类型。
- **B2**: 在发布个人模板为 `active` 与触发 `Run` 时必须执行以下静态校验：
  - 所有 `with.agent_ref` 存在于当前登录用户本人的 Agent 列表中；`permission_mode` 未放宽于 Agent 默认值；有效 `permission_mode = "write_paths"` 时 `write_paths` 非空且至少含一条正向合法 Glob 规则；`output_file` 满足 B1 约束；`fail_on_reject = true` 必配 `output_format = "json"`；严禁使用已移除的 `chat`/`harness` 节点或顶层 `models`/`api_key`；
  - 结合 [002-workflow-execution.md](002-workflow-execution.md) B2 校验单 Run 内任何可写步骤不得与任何其他步骤（含 `readonly`）并发，且并行 `readonly` 节点的 `output_file` 不重名；
  - 触发 `Run` 时额外校验：目标本人 `Project` 所属本人 Worker 满足每个引用 Agent 的 `cli_type` 及可选 `pinned_worker_id`；校验通过后将 Agent 完整档案（含关联共享 `Skills`、`AGENTS.md`、`system_prompt`、`permission_mode`、`extra_args`）物化锁定进本次 Run 快照。

### 二、只读评审/并行方案、线性可写编码与多 CLI 降级

- **B3**: **只读分析、并行方案与 JSON 评审门禁**（有效 `permission_mode = "readonly"`）：
  - **独立只读隔离目录**：每个 `readonly` 节点（支持彼此并行）均在 Worker 为该步骤单独创建的临时只读 detached Worktree（`<work_root>/worktrees/run-<id>-ro-<step_key>-r<rev>-a<att>`，工作目录定位至 `<tmp_worktree>/<sub_path>`）中运行，确保并行 `readonly` 节点的 `Skills`、`AGENTS.md`、基线采集与审计 100% 物理隔离、绝不互相覆盖或提前清理；步骤结束后立即清理该临时目录；
  - Worker 先校验所有 `input_files` 存在（上游归档 `output_file` 通过任务 `InlineInputFiles` 同步到该独立目录只读读取），调用目标 CLI 执行分析或评审；
  - 若声明 `output_format = "json"`，校验输出为合法 JSON 并按 [002-workflow-execution.md](002-workflow-execution.md) B3 提取 `outputs`（`from = "json"`）；若声明 `fail_on_reject = true`，要求 `$.approved` 为严格 JSON 布尔值：`true` 才置 `succeeded` 放行下游，`false` 直接置 `failed` 阻断下游（不重试），非布尔值或非合法 JSON 按 `step.retry` 重试耗尽后置 `failed`；
  - 若声明 `output_file`，Worker 将结果直接作为步骤独立版本归档产物上传发布（映射为 `outputs` 的 `from = "file"` 相对路径，供 `GET /api/v1/runs/:id/artifacts/*path`、`approval` 的 `review_files` 与下游 `input_files` 读取，绝不修改 Git 仓库主 Run 分支）；若 CLI 在执行期间修改了只读目录内任何文件或 `.git/` 元数据，Worker 判定该步骤 `failed` 并清理临时目录。
- **B4**: **线性可写编码与测试编写**（有效 `permission_mode = "write_paths"` | `"full_auto"`）：
  - Worker 在 `<worktree>/<sub_path>` 工作目录按固定顺序执行：注入临时 overlay → 记录本步骤 `base_commit`、`.git/` 元数据基线（覆盖 `HEAD`、`index`、`config`、`packed-refs`、`hooks/**`、`refs/**`、`info/**`）与工作区文件基线 → 执行 CLI → 清理还原 overlay → 扫描全量变更并做符号链接安全校验与 `.git/` 完整性校验；
  - `write_paths` 模式下校验全部新增/修改/删除文件均位于 `<sub_path>` 内、命中规则且未被 `!` 排除规则拒绝；发现任意越界或 `.git/` 篡改时立刻还原全部越界变更并置为 `failed`；
  - 校验通过并确认未被取消/租约有效（commit fence）后，将审计通过路径换算为仓库根相对路径并仅执行 **`git add -- <audited repo-relative paths>`** 提交步骤 Commit（严禁 `git add -A`），并暴露内置 `builtin` 输出字段 `changed_files`、`exit_code` 与 `commit_sha`。
- **B5**: **多 CLI 降级与超时/取消控制**：当主 `cli_type` 启动不可用或非零退出且尚有剩余 `timeout_sec` 预算时，Worker 按序尝试 `fallback_cli_types` 中该节点已发现可用的 CLI；**若主 CLI 已触发 `timeout_sec` 超时则立即终止进程组并判定失败（不跨 fallback 叠加超时）**；收到 Run 取消信号时立即终止整个子进程组并清理还原工作区。

### 三、按次隔离注入、结构化事件流与重试反馈

- **B6**: **按次隔离注入与环境净化**：Worker 执行 `agent` 步骤前同步上游归档输入，在有效项目根 `<worktree>/<sub_path>` 临时物化 Run 快照中的 `Skills`（`.claude/skills/<key>/` 与 `.agents/skills/<key>/`）与 `AGENTS.md` 并精确记录新增与既有备份；子进程环境强制剥离 `FORGEFLOW_*` 等平台敏感变量且绝不包含任何个人 Git PAT；步骤结束无论成功、失败、超时或取消均精确还原，且注入路径绝不计入变更审计或 Git Commit。
- **B7**: **结构化过程事件与人工审批重试反馈**：
  - Worker 解析 CLI 流式输出（支持 `claude`/`codex` 原生结构化事件；无结构化事件的 CLI 自动降级为文本状态/日志），通过 [002-workflow-execution.md](002-workflow-execution.md) B14 的 `/tasks/:task_id/events` 实时上报 `thinking`、`tool_call`、`tool_result`、`file_change`、`status`；
  - 当该步骤因 [002-workflow-execution.md](002-workflow-execution.md) B11 的 `approval` 节点 `decision = "retry"` 被打回重跑（`revision > 1`）时，引擎自动将人工评审意见（`comment`）注入新一轮 Prompt 上下文，并在回滚后的 `target_step.base_commit` 上重新执行。

## Errors

### 校验与入参错误（Validation）
- **E1**: 违反 B1–B2（使用已移除的 `chat`/`harness` 节点或顶层 `models`、明文 `api_key`、引用不存在或不属于本人的 `agent_ref`、步骤放宽 Agent 默认 `permission_mode`、`write_paths` 模式为空列表/无正向规则/非法 Glob 语法、`write_paths` 的 `output_file` 未命中白名单、`fail_on_reject = true` 未配 `output_format = "json"`、可写步骤与任意其他步骤并发或并行 `readonly` 重名 `output_file`、或触发 Run 时目标 Worker 不满足引用 Agent 的 `cli_type`/`pinned_worker_id`）时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E2**: `output_format = "json"` 但 CLI 输出非合法 JSON、缺少所需 JSONPath，或 `fail_on_reject = true` 时 `$.approved` 非严格布尔值（按 `retry` 重试耗尽）或为明确 `false`（不重试立即失败）时，置为 `failed` 并阻断下游。
- **E3**: 声明的 `input_files` 缺失、`readonly` 节点非法修改仓库文件、`write_paths` 节点越界改文件（含超出 `sub_path` 或符号链接逃逸）、或篡改 `.git/` 元数据时，Worker 必须全量还原越界改动、记录违例路径摘要并将节点置为 `failed`。
- **E4**: 主 CLI 超时（不叠加降级），或主 CLI 与所有可用 `fallback_cli_types` 均启动失败/非零退出时，立即终止子进程组、清理临时注入文件、记录 `exit_code` 与 stderr 摘要并将节点置为 `failed`。

### 明确不支持 / Must Not
- 严禁在 `definition` 或 Run 快照中定义 `models`、明文 `api_key`、`assistant_ref`、`chat` 节点或 `harness` 节点；严禁向 CLI 子进程注入个人 Git PAT 或由 CLI Agent 自行执行推送/提 PR。
- 严禁工作流步骤放宽所引用 Agent 的 `permission_mode`；严禁将空的 `write_paths` 视为全仓库可写。
- 严禁单 Run 内并行执行多个可写步骤；严禁使用 `git add -A` 提交；严禁将越界文件或临时注入的 `.claude/`/`.agents/`/`AGENTS.md` 提交至 `forgeflow/run-<id>` 分支。

## Examples
完整 Spec 驱动 AI 研发交付流（并行只读方案 + 线性可写编码测试）：
```json
{
  "key": "ai-spec-delivery",
  "name": "Spec 驱动多 Agent 研发交付流",
  "description": "Spec 评审 -> 并行只读方案 -> 人工审批(可回滚重试) -> 线性编码与测试 -> 构建校验",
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
        "name": "编写开发方案（只读归档）",
        "type": "agent",
        "depends_on": ["review_spec"],
        "with": {
          "agent_ref": "backend-architect",
          "permission_mode": "readonly",
          "input_files": ["${run.spec_path}"],
          "output_file": "artifacts/dev_plan.md",
          "prompt": "依据 ${run.spec_path} 输出模块与接口开发方案 Markdown。"
        },
        "outputs": {
          "plan_path": { "from": "file", "path": "artifacts/dev_plan.md" }
        }
      },
      {
        "key": "write_test_plan",
        "name": "编写测试方案（只读归档）",
        "type": "agent",
        "depends_on": ["review_spec"],
        "with": {
          "agent_ref": "qa-architect",
          "permission_mode": "readonly",
          "input_files": ["${run.spec_path}"],
          "output_file": "artifacts/test_plan.md",
          "prompt": "依据 ${run.spec_path} 输出黑盒测试用例方案 Markdown。"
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
          "show_git_diff": true,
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
  - [RFC 003: Workflow 三节点收敛、线性可写编排、事件流与 Git Worktree 交付闭环](../rfcs/003-workflow-simplification-and-git-delivery.md)
  - [RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环](../rfcs/005-managed-git-repos-and-user-isolation.md)
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [004-agent-management.md](004-agent-management.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
