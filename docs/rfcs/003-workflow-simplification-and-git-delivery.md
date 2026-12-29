# RFC 003: Workflow 三节点收敛、结构化事件流与 Git Worktree 交付闭环

- **Status:** Proposed
- **Date:** 2026-12-29
- **Related Specs:** [Spec 002](../specs/002-workflow-execution.md), [Spec 003](../specs/003-ai-dev-workflow.md)
- **Affected areas:** `consts`, `dal`, `service/ir`, `service/run`, `handler/run`, `pkg/workerclient`, `pkg/proxy`（删除）, `web/`, `docs/specs`, `conformance`

## Summary

本提案对研发工作流引擎做两项关键演进：**（1）做减法**——将工作流节点从 5 种×3 套 AI 后端收敛为 **`agent` / `command` / `approval`** 3 种核心节点，彻底移除历史遗留的 `chat`、`harness`、`definition.models`、`push_back` 与 `pkg/proxy`，并升级 `approval` 支持产物/Diff 审查与定向打回重试；**（2）补闭环**——将 `git_worktree` 升级为命名分支（`forgeflow/run-<id>`）+ 分步自动 Commit + Diff 持久化 + 远端/本地统一的 `push` / `merge` / `discard` 交付收口，同时引入 `write_paths` Glob 规则与结构化 `step_events` 实时观测。

## Problem Statement

1. **节点与 AI 概念重叠严重**：`agent` 与 `harness` 如今都能引用 CLI Agent，又混杂了旧版 `models`/Hugging Face/`proxy` 与已迁移至小助手的 `chat`/`push_back`，导致前端画布、IR 校验和状态机复杂度居高不下。
2. **隔离模式下代码改完即丢失**：当前 `git_worktree` 使用 `git worktree add --detach`，且 Worker 闲置 30 分钟或退出时会执行 `git worktree remove --force`，AI 写完的代码没有分支、没有 Commit、没有 Diff 展示，也没有合回/推送机制。
3. **目录前缀型 `write_paths` 不贴合真实代码库**：如 Go 项目的 `foo.go` 与 `foo_test.go` 位于同一目录，仅靠目录前缀互斥会导致并行编码与写测试无法区分写范围。
4. **运行过程黑盒**：多分钟的 CLI Agent 任务仅输出扁平文本日志，用户无法直观看到 Agent 正在读什么文件、改了什么代码或卡在哪一步。

## Goals

1. Workflow 节点严格收敛为 3 种：`agent`（统一 CLI 角色节点）、`command`（命令脚本）、`approval`（人工审查门禁，支持 `approve` / `reject` / `retry`）。
2. 彻底清理 `chat`、`harness`、`definition.models`、`assistant_ref`、`push_back` 与 `pkg/proxy` 相关的死重代码与状态机分支。
3. 为 `agent` 节点支持 `${run.spec_path}` 标准输入变量与带排除项的 Glob `write_paths`（如 `["**/*.go", "!**/*_test.go"]`）。
4. 建立完整的 **Git Branch-First Worktree 交付闭环**：自动拉出命名分支 `forgeflow/run-<id>`、每步自动 Commit、持久化 Diff 摘要与变更、并在 Run 详情页提供 `Diff Review` + `Push` / `Merge` / `Discard` 收口操作。
5. 增加结构化步骤事件流（`step_events`），在 Run 详情页实时呈现思考摘要、工具调用与文件变更进度。

## Non-Goals

- 不直接对接 GitHub/GitLab API 自动创建 PR（提供 `git push` 推送分支并返回分支名，由团队在自有 Git 平台提 PR，避免引入各厂商 Token 耦合）。
- 不实现自动 AI 解决 Git Merge 冲突（合并遇冲突时干净中止合并并返回冲突文件列表，交由人工处理）。
- 不保留 `chat`/`harness`/`definition.models` 的旧格式兼容（当前无线上服务，直接统一为新契约）。

## Guarantees（硬不变量）

- **G1.** `git_worktree` 模式下，目标 `Project` 的 `repo_path` 必须是合法 Git 仓库且目标 `base_branch` 存在（否则明确失败，**严禁静默降级为 `isolated_copy`**）；每次 Run 独占命名分支 `forgeflow/run-<id>`，支持同一仓库并行启动多条 Run 分别开发不同 Spec；若触发指定的 `spec_path` 在源仓库工作区中尚未提交或比 `base_branch` 更新，Worker 必须自动仅同步该 `spec_path` 进新 Worktree 并打初始 Commit；即使临时 Worktree 目录被回收，已提交的 Git 分支与 Commit 绝不静默丢失（仅在用户显式调用 `discard` 时删除分支）。
- **G2.** 对同一 `Run` 的所有状态变更与 Git 收口操作（`cancel`、`approve`、`push`、`merge`、`discard`）均在数据库行锁下串行化；Worker 内部对同一 `repo_path` 的 `.git` 共享元数据操作（`git worktree add/remove`、`git merge`）施加毫秒级本地互斥锁防止 `.git/index.lock` 冲突，而耗时编码、测试与分支内 Commit 在各自 Worktree 中全程无锁真并行；`merge` 遇冲突必须执行 `git merge --abort` 保持目标工作区干净并返回 `409`。
- **G3.** `write_paths` 支持标准 Glob 与 `!` 排除规则；任何 `agent` 节点若发生越界文件增删改（含符号链接逃逸），Worker 必须在标记节点失败前还原越界改动，绝不将其提交至 Run 分支。
- **G4.** `approval` 的 `retry` 决策仅重置目标上游 `agent` 节点及其依赖下游，绝不破坏无关并行分支，且严格受 `max_retries` 上限约束（超限返回 `409`）。
- **G5.** `Run` 一旦进入终态（`succeeded` / `failed` / `cancelled`），任何并发步骤回调、迟到日志或事件上报均不得覆写终态（`409`）。

## Design

### Terms（关键术语）

- **Delivery Status（`delivery_status`）**：`git_worktree` 模式下 Run 分支的交付状态：`none`（非 worktree 或无代码变更）| `pending`（有分支变更待收口）| `pushed`（已推送远端）| `merged`（已合回目标分支）| `discarded`（已清理丢弃）。
- **Approval Retry**：人工在 `approval` 节点选择 `decision = "retry"` 并附带修改意见，触发指定上游 `agent` 节点带着人工评审意见重新执行一轮（`revision + 1`）。
- **Step Event**：步骤执行期间由 Worker 实时上报的结构化观测事件（`thinking` / `tool_call` / `tool_result` / `file_change` / `status`）。

### Core Model & Flow

```mermaid
flowchart LR
    S["触发 Run<br/>(Project + spec_path)"] --> WT["Worker 创建分支 Worktree<br/>forgeflow/run-&lt;id&gt;"]
    WT --> A1["agent (readonly)<br/>Spec 评审门禁"]
    A1 --> A2["agent (write_paths)<br/>开发方案"]
    A1 --> A3["agent (write_paths)<br/>测试方案"]
    A2 --> AP1["approval<br/>方案审批 (支持 retry)"]
    A3 --> AP1
    AP1 -. "retry + comment" .-> A2
    AP1 --> A4["agent (write_paths)<br/>编写代码 + 自动 Commit"]
    A4 --> A5["agent (write_paths)<br/>编写测试 + 自动 Commit"]
    A5 --> CMD["command<br/>make check && make test"]
    CMD --> DONE["Run Succeeded<br/>Diff Review -> Push / Merge / Discard"]
```

1. **三节点定义精简**：
   - `steps[].type` 仅允许：`"agent"` | `"command"` | `"approval"`。
   - 顶层 `definition` 移除 `models`、`workspace`；仅保留 `schema_version`、`params`、`steps`、`outputs`。
   - `agent` 节点 `with` 字段：
     - `agent_ref`（必填，指向 Spec 004 逻辑 Agent `key`）
     - `prompt`（必填，支持 `${run.spec_path}`、`${run.branch}`、`${params.<k>}`、`${steps.<k>.outputs.<o>}`）
     - `input_files`（可选 `[]string`，支持相对路径与变量引用）
     - `permission_mode`（可选，覆盖或收紧为 `readonly` | `write_paths` | `full_auto`）
     - `write_paths`（可选 `[]string`，支持 glob 如 `**/*.go` 与否定排除 `!**/*_test.go`）
     - `output_format`（可选 `"text"` | `"json"`，默认 `"text"`）
     - `output_file`（可选，相对路径，自动写入并校验）
     - `fail_on_reject`（可选 `bool`，当为 `true` 时要求 `output_format = "json"` 且 `$.approved` 为严格布尔 `true`，否则节点 `failed`）
     - `fallback_cli_types`（可选 `[]string`，主 CLI 失败时在同一 Worker 上按序降级尝试其他已发现 CLI）
   - `approval` 节点 `with` 字段：
     - `message`（可选提示语）
     - `review_files`（可选 `[]string`，在审批卡片高亮预览的产物/文档路径）
     - `show_git_diff`（可选 `bool`，默认 `true`，在审批界面内嵌当前分支 Diff）
     - `on_reject_retry`（可选 `{ "target_step_key": "...", "max_retries": 3 }`，允许人工打回重跑上游 `agent` 节点）。

2. **Git Worktree 交付闭环、多 Spec 并行隔离与接口**：
   - `runs` 表新增：`branch_name`、`base_commit`、`head_commit`、`delivery_status`、`diff_stat` (JSONB)、`diff_patch` (TEXT，限 2 MiB 摘要)。
   - 新增 `step_events` 表：`id`、`run_id`、`step_key`、`revision`、`attempt`、`seq`、`event_type`、`payload` (JSONB)、`created_at`。
   - **未提交 Spec 自动带入 Worktree**：在 `git_worktree` 创建 `forgeflow/run-<id>` 后，若本次 Run 指定的 `spec_path` 在源仓库工作区存在且相对 `base_branch` 为 untracked 或已修改状态，Worker 经路径与符号链接校验后仅将该单份 `spec_path` 复制进新 Worktree 并打初始提交 `forgeflow(run-<id>): include spec <spec_path>`——从而支持在主仓库刚聊完多份未提交 Spec 后立即并行开多条 Workflow 各带各的 Spec 开发，不污染主分支、互不串台。
   - **同仓库多 Run 并发执行与 `.git` 短锁**：多条 `git_worktree` Run 在 Worker 的 `max_concurrency` 槽位内物理并行执行；Worker 仅对同一 `repo_path` 的 `git worktree add/remove` 与 `git merge` 元数据操作加短互斥锁，杜绝 `.git/index.lock` 竞态。
   - Worker 在可写 `agent` 步骤成功后执行 `git add -A && git commit -m "forgeflow(run-<id>): <step_key>"`（若有实际变更），并在 `TaskCompletion` 中附带 `commit_sha`、`changed_files`、`diff_stat`、`diff_patch`。
   - 新增 4 个 Run 交付接口与 1 个事件查询接口：
     - `GET /api/v1/runs/:id/diff`
     - `POST /api/v1/runs/:id/git/push`（可选 `{ "remote": "origin", "force": false }`）
     - `POST /api/v1/runs/:id/git/merge`（可选 `{ "target_branch": "<默认 Project.default_branch>", "strategy": "merge" | "ff_only" }`）
     - `POST /api/v1/runs/:id/git/discard`
     - `GET /api/v1/runs/:id/steps/:step_key/events`（支持 `revision` / `attempt` / `after_seq`）。

3. **并行可写 `agent` 节点的静态防冲突规则**：
   - 若两个无祖先/后代关系的 `agent` 节点均可能写文件（有效 `permission_mode != "readonly"`）：
     - 两者均必须为 `write_paths` 模式且声明非空规则；
     - 静态检查判定其规则集合是否互斥（支持目录前缀不相交、或通过否定规则 `!pattern` 显式互补，如 `["**/*.go", "!**/*_test.go"]` 与 `["**/*_test.go"]`）；无法静态证明互斥的并行写节点在发布/触发阶段返回 `400`。

### Slicing Plan（增量切片计划）

1. **Slice 1（三节点收敛与旧模块清理）**：清理 `chat`/`harness`/`models`/`push_back`/`pkg/proxy`，将 IR 与引擎统一为 `agent`/`command`/`approval` + Glob `write_paths` + `${run.spec_path}` + `approval retry`。
2. **Slice 2（结构化 `step_events` 流式可观测）**：落地 `step_events` 表、Worker `/tasks/:id/events` 上报与 `GET .../steps/:step_key/events` 查询接口及前端时间线渲染。
3. **Slice 3（Git Branch-First Worktree 与交付收口）**：改造 Worker Worktree 为命名分支 + 自动 Commit + Diff 采集，实现 `diff`/`push`/`merge`/`discard` 接口与 Run 详情页 Diff Review UI。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：使用已废弃节点类型（`chat`/`harness`）或顶层 `models`；并行可写 `agent` 未声明互斥 `write_paths`；`approval.on_reject_retry.target_step_key` 非上游 `agent` 节点；调用 `approve` 时 `decision` 非法或 `decision = "retry"` 未填 `comment` 或未配置 `on_reject_retry`；在非 Git 仓库或不存在的 `base_branch` 上以 `git_worktree` 触发 Run；对 `in_place` / `isolated_copy` 模式的 Run 调用 `git/push|merge|discard`。
- **并发与竞态（409）**：对同一 Run 并发执行 `push`/`merge`/`discard` 或对已 `discarded` 的 Run 执行 `push`/`merge`；`merge` 产生 Git 冲突（自动 `git merge --abort` 并返回冲突文件清单）；`approval retry` 超过 `max_retries`；对非 `waiting_approval` 节点审批或对终态 Run 取消/迟到上报日志与事件。
- **超时与取消（503 / 504）**：执行 `push`/`merge`/`discard` 时目标 Worker 离线返回 `503`、执行超时返回 `504`；远端认证失败或拒收返回 `502` 并透传脱敏后的 Git 错误摘要。
- **崩溃与重启恢复**：Server 重启自动将孤儿 `running` Run/Step 标为 `failed` 并取消遗留任务；但此前已完成步骤所提交的 `forgeflow/run-<id>` 分支 Commit 完整保留，用户依然可查看 Diff、继续人工接管或执行 `discard`。

## Performance

- `step_events` 仅记录结构化事件（每条 payload 截断至 4 KiB），`GET .../events?after_seq=<n>` 支持增量拉取，避免前端轮询反复拉全量。
- `diff_patch` 存库摘要上限 2 MiB，实时完整 Diff 查询接口上限 16 MiB（超限返回 `413` 并保留 `diff_stat` 文件清单），保护单副本内存。

## Compatibility & Rollout

- **破坏性变更（已确认）**：直接删除 `chat`/`harness`/`models`/`push_back`、`pkg/proxy` 及旧 conformance 用例与前端旧表单，全新精简上线，无双轨维护成本。

## Security

- Git `branch_name` / `remote` / `target_branch` 参数严格校验合法 Git ref 字符集，严禁以 `-` 开头（防止 Git CLI 参数注入），所有 `git` 命令均以独立参数数组调用且禁止 shell 拼接。
- `write_paths` Glob 校验前先逐段检查符号链接，防止通过软链绕过白名单修改仓库外或白名单外文件。
- `git push` 复用宿主机 Git 凭据，错误信息经过凭据脱敏后返回，绝不泄露 URL 中的内嵌 Token/密码。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 保留 `chat`/`harness`/`models` 并标 `Deprecated` | 兼容旧模板 | 当前尚无任何线上用户，保留 3 套平行路径只会让测试、前端和引擎持续负重 |
| 并行编码节点各自建独立子 Worktree 再自动三方合并 | 放宽写冲突限制 | 合并冲突处理链路重，对 ≤10 人小团队性价比低；用 Glob 互斥 + 串行 `code -> test` 已足够清晰可靠 |
| 收敛为 3 节点 + 命名分支 Worktree + `approval retry`（采纳） | 心智模型最清晰、代码交付闭环完整、维护成本降半 | 需一次性重构 IR、Run 引擎与画布，但在无存量期收益最大 |

## Open Questions

- 无阻塞性未决问题（已拍板：彻底抛弃旧节点与 `models`，一步到位收敛为 3 节点 + Git 分支交付闭环）。
