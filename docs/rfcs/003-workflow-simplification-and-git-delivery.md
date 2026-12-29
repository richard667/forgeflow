# RFC 003: Workflow 三节点收敛、线性可写编排、事件流与 Git Worktree 交付闭环

- **Status:** Accepted
- **Date:** 2026-12-29
- **Related Specs:** [Spec 002](../specs/002-workflow-execution.md), [Spec 003](../specs/003-ai-dev-workflow.md)
- **Affected areas:** `consts`, `dal`, `service/ir`, `service/run`, `handler/run`, `pkg/workerclient`, `pkg/proxy`（删除）, `web/`, `docs/specs`, `conformance`

## Summary

本提案对研发工作流引擎完成三项核心收敛：**（1）三节点瘦身**——收敛为 `agent` / `command` / `approval` 三核心节点，彻底删除 `chat`、`harness`、`definition.models`、`push_back`、`assistant_ref` 与 `pkg/proxy`；**（2）清晰并发模型**——**跨 Run（多 Spec）靠独立 Worktree 与 Worker `max_concurrency` 100% 真并行，单 Run 内仅允许 `readonly` 节点并行、所有可写步骤（可写 `agent` 与 `command`）在 DAG 中严格线性串行**，从根源消除同 Worktree 踩踏、复杂 Glob 交集判定与非线性回滚难题；**（3）完整 Git Branch-First 交付闭环**——命名分支 `forgeflow/run-<id>`、精准路径 Commit（禁 `git add -A`）、`approval retry` 自动 Git 回滚、临时集成 Worktree 安全 Merge（含主目录脏/未提交 Spec 撞车明确 `409` 分类）与实时结构化 `step_events`。

## Problem Statement

1. **节点与 AI 概念重叠严重**：5 种节点 × 3 套 AI 后端导致画布、校验与状态机复杂度畸高。
2. **隔离模式下代码改完即丢失**：旧 `git_worktree` 采用 `--detach` 且 30 分钟自动销毁目录，无分支、无 Commit、无 Diff、无收口。
3. **同 Run 并行可写步骤踩踏 Worktree**：如果允许同一 Run 内多个可写节点共享同一 Worktree 并行执行，会出现 `git add` 互相提交对方未完成文件、争 `.git/index.lock`、文件审计误判回滚、临时注入 Skills 互删，以及 `approval retry` 无法线性回滚等严重竞态。
4. **直接对主工作区执行 `git merge` 会破坏工作区或被未提交 Spec 阻断**：小助手刚写好的 untracked Spec 带入 Run 分支后，主工作区仍存在同名 untracked 文件，直接 `git merge` 必然失败。
5. **长任务可观测性弱与日志缓冲无界**：原有日志上传缺少分片与内存上限（高输出命令存在 OOM / 413 丢日志风险），也缺乏结构化事件进度展示。

## Goals

1. 节点收敛为 `agent` / `command` / `approval` 三种，彻底删除旧代码与旧测试。
2. 确立“**跨 Run 真并行 + 单 Run 内仅 `readonly` 并行、可写步骤线性串行**”的零踩踏模型，同时允许并行 `readonly` 节点输出归档 `output_file`（写向 Run 归档而非仓库，继续支持并行出开发/测试方案）。
3. 精准定义 `permission_mode` 单调收紧（`readonly < write_paths < full_auto`）与确定性 POSIX Glob `write_paths` 运行期审计规则（空列表拒收、禁止 `git add -A`）。
4. 完善 `approval retry` 的精确 Git 回滚（按 `step.base_commit` 回退分支并清空重置步骤 `outputs`）与 `max_retries` 公式（`(revision - 1) < max_retries`）。
5. 落地基于**临时集成 Worktree** 的安全 `git/merge`、`git/push`（`--force-with-lease`）、`git/discard` 与 `git_diff` 交付闭环，以及完整的 `delivery_status` 状态机表。
6. 落地结构化 `step_events` 实时观测，并同步修复 `CompleteWorkerTask` 按次独立产物目录原子切换与 `syncStreamBuf` 有界分片日志上传。

## Non-Goals

- 不直接集成 GitHub/GitLab API 自动提 PR（提供 `git/push` 推送命名分支即可）。
- 不支持同一 Run 内部并行执行多个可写代码步骤（多 Spec 并行开发请并行触发多个独立 `git_worktree` Run）。
- 不实现自动 AI 解 Git Merge 冲突（遇冲突在临时 Worktree 干净 `merge --abort` 并返回 `409` + 冲突文件清单）。

## Guarantees（硬不变量）

- **G1.** **跨 Run 真并行、单 Run 严格隔离**：同一 Project 可在 `git_worktree` 模式下并发启动多条不同 Spec 的 Run；单条 Run 内部**任何可写步骤（有效 `permission_mode != "readonly"` 的 `agent` 或任意 `command`）不得与任何其他步骤（含 `readonly`）并发**，仅允许纯 `readonly` 节点之间并行；每个 `readonly` 节点在独立的临时只读 detached Worktree（非 Git 模式用只读轻量副本）中运行，overlay、基线审计与归档 `output_file` 100% 物理隔离，保证 `forgeflow/run-<id>` 提交历史严格线性且零同 Worktree 踩踏。
- **G2.** **Git Branch-First 不丢代码与幂等恢复**：`git_worktree` 要求目标目录为合法 Git 仓库且 `base_branch` 存在（严禁静默降级 `isolated_copy`）；未提交或更新的 `spec_path` 仅同步该单文件并打初始 Commit；`waiting_approval` 恢复或重启时幂等 attach 已有 `forgeflow/run-<id>` 分支并校验 `head_commit`；活跃/待审批 Run 不参与闲置 Worktree 回收，分支仅在显式 `discard` 时删除。
- **G3.** **精准提交与防越界回滚**：严格按 `inject overlay -> capture baseline -> run CLI -> cleanup overlay -> audit -> git add -- <audited paths> && git commit` 顺序执行，**严禁 `git add -A`**；Worker 注入的 `.claude/**`、`.agents/**`、`AGENTS.md` 从审计与提交中显式排除；越界改动与 `.git/` 篡改在判失败前全量还原，绝不提交至 Run 分支。
- **G4.** **`approval retry` 精确线性回滚（两阶段无长锁事务）**：计算受影响集合 `{target} ∪ descendants(target)` 中**最早一个可写步骤的 `base_commit`** 作为回滚点（即使 `target` 本身是 `readonly` 但下游有可写提交也必须回滚）；先在事务外经幂等控制任务 `worktree_reset` 将 `forgeflow/run-<id>` 回退并验证 `HEAD == rollback_commit`（失败则 Run 保持 `waiting_approval` 可直接重试），成功后再在短 DB 行锁事务内递增 `revision`、重置 `attempt = 0`、更新 `head_commit` 与 `delivery_status`（比对 `run.base_commit`）、清空受影响步骤 `outputs`/`commit_sha`/`base_commit`/`error_message`/`approved_by`，且严格满足 `(revision - 1) < max_retries`；Worker 在 `git commit` 前执行租约/取消 fence 检查，收到 `409` 立即强杀进程组并丢弃未提交改动。
- **G5.** **基于 detached 临时集成 Worktree 的安全 Merge**：`git/merge` 绝不直接检出 `target_branch`（避开 `already checked out` 报错）也绝不隐式修改用户主工作区，一律创建 `git worktree add --detach <tmp> <old_target_commit>` 执行合并产出 `<new_sha>`；再通过 `git worktree list --porcelain` 分类推进：未检出则 `git update-ref` CAS、主工作区检出则校验干净/untracked 阻挡后 `merge --ff-only`、被其他 Worktree 检出则返回 `409 (target_checked_out_elsewhere)`；冲突必 `git merge --abort` 返回 `409 (merge_conflict)`；成功后持久化 `merged_target_branch`/`merge_commit_sha`/`merged_at`/`merged_by`。
- **G6.** **终态不可逆与产物真原子切换**：`Run` 进入终态后拒绝一切迟到回调/日志/事件（`409`）；Worker 产物落盘至按次独立目录 `run-<id>/<task_id>-<attempt>/`，DB 事务提交后再切换生效指针，杜绝提交失败覆盖旧产物；Worker 日志缓冲区有界（8 MiB 截断保护）且单批 `/logs` 分片 ≤ 512 KiB。

## Design

### Terms（关键术语）

- **Writable Step（可写步骤）**：有效 `permission_mode` 为 `write_paths` 或 `full_auto` 的 `agent` 节点，以及所有 `command` 节点（因 shell 命令可任意修改工作区）。
- **Effective Permission Mode**：由所引用 Agent 默认 `permission_mode` 与步骤 `with.permission_mode` 计算得出，严格遵守**单调只收紧不放宽**：`readonly < write_paths < full_auto`。
- **Delivery Status（`delivery_status`）**：`none` | `pending` | `pushed` | `merged` | `discarded`。

### Core Model & Flow

```mermaid
flowchart LR
    S["触发 Run<br/>(Project + spec_path + base_branch)"] --> WT["Worker 创建分支 Worktree<br/>forgeflow/run-&lt;id&gt; (+ 同步未提交 spec)"]
    WT --> R1["agent (readonly)<br/>Spec 评审门禁"]
    R1 --> P1["agent (readonly, 归档 output_file)<br/>开发方案 (可并行)"]
    R1 --> P2["agent (readonly, 归档 output_file)<br/>测试方案 (可并行)"]
    P1 --> AP1["approval<br/>方案审批 (支持 retry)"]
    P2 --> AP1
    AP1 -. "retry + comment" .-> P1
    AP1 --> W1["agent (write_paths)<br/>编写业务代码 -> 精准 Commit"]
    W1 --> W2["agent (write_paths)<br/>编写测试代码 -> 精准 Commit"]
    W2 --> CMD["command (线性串行)<br/>make check && make test"]
    CMD --> DONE["Run Succeeded<br/>Diff Review -> Push / 临时Worktree Merge / Discard"]
```

1. **三节点定义与 POSIX Glob `write_paths` 精确规范**：
   - `steps[].type` 仅允许 `"agent"` | `"command"` | `"approval"`；顶层禁止 `models`、`workspace`。
   - `permission_mode` 单调收紧：若 Agent 默认 `readonly`，节点配置 `write_paths`/`full_auto` 在静态校验直接返回 `400`。
   - `write_paths` 语法与规则：
     - 有效 `permission_mode = "write_paths"` 时**必填且至少包含一条正向规则**（空列表返回 `400`，彻底堵死空列表等于全仓可写的漏洞）；
     - 统一 `/` 分隔的相对路径，禁止绝对路径、`..`、空段；`*`/`?` 不跨 `/`；`**` 作为完整路径段匹配 0 个或多个目录；全路径锚定；无通配符路径（如 `docs/a.md`）仅精确匹配该文件，目录子树须写 `docs/**`；
     - `!` 否定规则**永远优先于正向规则**（拒绝只有否定规则的列表）；在大小写不敏感文件系统（如 macOS）按小写折叠统一比对；
     - 可写步骤若声明 `output_file`，该路径必须命中自身 `write_paths`；`readonly` 节点声明 `output_file` 时，由 Worker 将 CLI 文本/JSON 结果保存为步骤归档产物而不写入仓库工作区（且并行 `readonly` 节点的 `output_file` 不可重名，防归档覆盖）。
   - `fallback_cli_types`：主 CLI 启动不可用或非零退出时在剩余 `timeout_sec` 预算内依次降级；**若主 CLI 已触发 `timeout_sec` 超时则直接失败，不叠加多次超时**。
   - `fail_on_reject = true`：当 JSON 解析合法且 `$.approved === false` 时**不触发 `step.retry`**，立即置为 `failed` 阻断下游；仅 JSON 解析非法或缺失 JSONPath 时允许按 `step.retry` 重试。

2. **Git Worktree 生命周期与 `delivery_status` 状态转移表**：
   - `base_branch` 解析顺序：`Run.base_branch` → `Project.default_branch` → 两者均空且 `workspace_mode = "git_worktree"` 时返回 `400`；触发 Run 时解析并锁定 `base_commit`。
   - `${run.branch}` 变量语义：`git_worktree` 模式下为 `forgeflow/run-<id>`，`isolated_copy`/`in_place` 模式下为空字符串 `""`。
   - `spec_path` 同步：校验位于 `Project.spec_dir` 下且为常规 `.md` 文件（非符号链接）；若相对 `base_commit` 未提交或已修改，同步该单文件进 Worktree 并提交 `forgeflow(run-<id>): include spec <spec_path>`（有任意领先于 `base_commit` 的 Commit——含此初始 Spec Commit——即置 `delivery_status = "pending"`）。
   - `approval retry` 两阶段回滚：在短校验后计算受影响集合 `{target} ∪ descendants(target)` 中最早一个可写步骤的 `base_commit` 作为 `rollback_commit`；若存在可写提交，先向 Worker 派发幂等 `worktree_reset` 控制任务（目标 `rollback_commit`，验证返回 `HEAD == rollback_commit`；失败/离线/超时时 Run 保持 `waiting_approval`），成功后再在短 DB 行锁事务内重检 `waiting_approval` 与 `(revision - 1) < max_retries`，更新 `head_commit = rollback_commit` 与 `delivery_status`（`rollback_commit == run.base_commit` 时置 `none`，否则 `pending`），递增受影响步骤 `revision`、重置 `attempt = 0`，清空 `outputs`/`commit_sha`/`base_commit`/`error_message`/`approved_by`/`approval_comment`。
   - **基于 detached 临时集成 Worktree 的安全 Merge 流程（P0-2）**：
     1. 仓库短锁下执行 `old_target_commit = git rev-parse --verify refs/heads/<target_branch>^{commit}`（校验 `target_branch != branch_name` 且分支存在）；
     2. 在 `work_root` 下创建 **detached** 临时集成 Worktree：`git worktree add --detach <tmp> <old_target_commit>`，在其上执行 `git merge --no-ff`（默认 `strategy = "merge"`）或 `git merge --ff-only`（`strategy = "ff_only"`）：
        - 冲突 → 临时 Worktree 内 `git merge --abort` 并清理 → `409` `{ "reason": "merge_conflict", "conflicted_files": [...] }`；
        - `ff_only` 分叉 → 清理 → `409` `{ "reason": "not_fast_forward" }`；
     3. 合并产出 `<new_sha>` 后通过 `git worktree list --porcelain` 判定 `refs/heads/<target_branch>` 检出位置：
        - 未被任何 Worktree 检出：`git update-ref refs/heads/<target_branch> <new_sha> <old_target_commit>` 原子更新（CAS 失败返回 `409 { "reason": "target_moved" }`）；
        - 正被主工作区检出：先检主工作区脏状态与同名 untracked 文件——有修改改动返回 `409 { "reason": "worktree_dirty", "blocking_files": [...] }`；有同名 untracked 文件默认返回 `409 { "reason": "untracked_blocking_files", "blocking_files": [...] }`（仅当显式 `replace_identical_untracked: true` 且字节内容与目标树完全一致时先移至 `<work_root>/merge-backups/run-<id>/`，`merge --ff-only` 失败自动还原原文件，成功清理备份）；干净则主工作区执行 `git merge --ff-only <new_sha>`；
        - 正被其他非主 Worktree 检出：返回 `409 { "reason": "target_checked_out_elsewhere" }`，绝不静默 `update-ref` 致该 Worktree 脱节。
     4. 清理临时集成 Worktree，并在 `runs` 表持久化 `merged_target_branch`、`merge_commit_sha`、`merged_at`、`merged_by`（同 `target_branch` 重复 merge 幂等 `200`，不同 `target_branch` 返回 `409`）。

   | 接口 | 允许的 Run 状态 | 允许的 `delivery_status` | 成功后状态 | 典型冲突 / 幂等 |
   |---|---|---|---|---|
   | `GET /runs/:id/diff` | 任意（已建分支，非 `git_worktree` → `400`） | `none`/`pending`/`pushed`/`merged` | 不变 | `discarded` → `409`；失败 Run 以真实分支 HEAD 对账 |
   | `POST /runs/:id/git/push` | 终态（`succeeded`/`failed`/`cancelled`） | `pending`/`pushed`/`merged` | `pushed`（若已 `merged` 保持 `merged`） | `none` → `400`；`discarded` → `409`；重复 push 幂等 `200` |
   | `POST /runs/:id/git/merge` | 仅 `succeeded` | `pending`/`pushed`/`merged` | `merged` | `none` → `400`；`discarded` → `409`；同目标幂等 `200`/异目标 `409`；冲突/脏树/被他处检出 → 结构化 `409` |
   | `POST /runs/:id/git/discard` | 终态（非 `git_worktree` → `400`） | `none`/`pending`/`pushed`/`merged`/`discarded` | `discarded` | 重复 discard 幂等 `200`；活跃 Run → `409` |

3. **产物真原子发布与日志有界分片（顺带吸收代码 Review 修复）**：
   - `CompleteWorkerTask` 将每次尝试产物写入隔离目录 `<artifacts_dir>/run-<id>/task-<tid>-att-<n>/`，在 DB 事务提交成功后才将对应目录指针置为当前可见，彻底杜绝提交失败覆盖旧文件。
   - Worker `syncStreamBuf` 总保留内存上限 `8 MiB`（超出附加 `[truncated]` 标记），`/logs` 增量上传按单批最大 `512 KiB` 分片发送，杜绝 413 死循环与 OOM。

### Slicing Plan（增量切片计划）

1. **Slice 1（三节点收敛、线性可写校验与旧模块清理）**：清理 `chat`/`harness`/`models`/`push_back`/`pkg/proxy`，落地 3 核心节点、`permission_mode` 单调收紧、POSIX Glob `write_paths`、`${run.spec_path}`、`approval retry`（含 Git 回滚），并同步修补 `CompleteWorkerTask` 与 `syncStreamBuf`。
2. **Slice 2（结构化 `step_events` 实时观测）**：落地 `step_events` 表、Worker `/tasks/:id/events` 上报与 `GET .../events` 增量拉取。
3. **Slice 3（Git Branch-First Worktree 与临时集成 Worktree 收口）**：落地命名分支、未提交 Spec 初始 Commit、恢复 attach、精准 `git add --`、临时 Worktree Merge、`git_diff`/`git_push`/`git_merge`/`git_discard` 与前端 Diff Review UI。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：使用已移除节点/顶层 `models`；单 Run 内并行可写节点（含并行 `command`）；空 `write_paths` 或放宽 `permission_mode`；`extra_args` 含危险参数；`spec_path` 非法或不在 `Project.spec_dir`；`base_branch` 为空或非法；`target_branch == branch_name`；非法 `remote`（仅允许 `^[A-Za-z0-9._-]+$` 且不以 `-` 开头）；对非 `git_worktree` Run 调用 Git 收口。
- **并发与竞态（409）**：`approval retry` 达 `(revision - 1) >= max_retries`；对终态 Run 审批/取消/迟到回调；`git/merge` 返回结构化 `reason`（`merge_conflict` / `not_fast_forward` / `worktree_dirty` / `untracked_blocking_files`）；对 `discarded` Run 执行 `diff`/`push`/`merge`。
- **超时与基础设施错误（502 / 503 / 504）**：Worker 离线返回 `503`；Git 操作超 120s 返回 `504`（提示客户端通过 `GET /runs/:id` 与 `/diff` 核实最终状态，`merge` 超时必尝试 `--abort` 清理临时 Worktree）；远端 push 鉴权/拒收返回 `502` 并脱敏错误。
- **崩溃与重启恢复**：Server 重启回收孤儿任务并标 Run `failed`；Worker 崩溃后任务租约到期自动回收；已提交的 `forgeflow/run-<id>` 分支 Commit 完好保留，重启后 `waiting_approval` 节点可幂等 attach 分支继续执行。

## Performance

- `step_events` 单条 payload 截断 4 KiB，按 `after_seq` 增量拉取；日志单批 ≤ 512 KiB 且内存有界 8 MiB；`diff_patch` 落库摘要上限 2 MiB，实时 `git_diff` 控制任务上限 16 MiB（超限返回 `413` 并保留 `diff_stat`）。

## Compatibility & Rollout

- **破坏性变更（无线上存量，直接清理）**：彻底删除 `chat`/`harness`/`models`/`push_back`、`pkg/proxy` 与旧 conformance 测试。

## Security

- 所有 `git` 命令均以参数数组调用，禁止 shell 拼接；`branch_name`/`base_branch`/`target_branch`/`remote` 严禁 `-` 开头防参数注入；`force: true` 使用 `--force-with-lease`。
- `write_paths` 审计与 `.git/` 完整性检查先经符号链接检查，防软链逃逸；`git push` 错误消息脱敏内嵌凭据。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 单 Run 内支持并行可写 `agent` + 每步子 Worktree 自动合并 + NFA/DFA Glob 交集判定 | 单条 Run 内也能并行编码 | 需自研正则语言交集编译器 + 复杂非线性提交图 + 重试合并图回滚，复杂度极高且在 ≤10 人团队场景价值极低（多 Spec 已支持跨 Run 真并行） |
| 直接在主工作区执行 `git merge` | 代码少几行 | 会直接撞未提交 Spec 文件或破坏用户正在编辑的主工作区 |
| 跨 Run 真并行 + 单 Run 可写线性串行 + 临时集成 Worktree Merge（采纳） | 彻底消灭 Worktree 踩踏、零 DFA 复杂度、重试回滚严格线性、主工作区安全无损 | 单 Run 内编码与写测试须串行（本就更符合实际研发流程） |

## Open Questions

- 无阻塞性未决问题（已完整吸收首轮 Review 的 P0-1/2/3、P1-5/6/7/8 与代码 Review 建议）。
