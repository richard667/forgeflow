# Spec: 个人 Worker 节点发现、托管工作目录与 CLI Agent 管理契约

## Status
Partially implemented (待按 RFC 005 落地)

## Scope
本 spec 定义 forgeflow **按登录成员隔离（`owner_user_id`）** 的 **个人 Worker 节点接入、CLI 自动发现、单一托管工作目录（`work_root`）与并发能力上报**（`/api/v1/workers`），以及 **个人逻辑 CLI Agent 角色档案管理**（`/api/v1/agents`）可观察行为契约。

**不定义**：
- 个人 Git 凭据与托管 Project 代码仓库克隆/同步及 Worker 代理 Spec/Git 访问（见 [007-project-management.md](007-project-management.md)）。
- 团队共享 Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- 个人 Spec 需求小助手配置与会话（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 工作流 Run 执行期的 Worker 任务拉取、Lease 租约与隔离注入（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。

## Goal
让每位团队成员都能把自己的开发机或远程主机接入为个人专属 Worker 节点，自动发现宿主机已登录的 Coding Agent CLI（`claude`、`codex`、`opencode`、`gemini`），在单一受控 `work_root` 内管理托管代码仓库与 Worktree；同时按成员隔离管理可跨本人多台 Worker 复用的个人 CLI Agent 角色档案，完全复用宿主机 CLI 登录态并共享团队 Skill 库。

## Invariants
- **I1**: 平台不托管 CLI Agent 的模型密钥；请求体中递归检测出任何明文 `api_key`/`apikey`（忽略大小写）一律拒绝；`extra_args` 严禁包含危险安全绕过参数。
- **I2**: Worker 与 CLI Agent 均按 `owner_user_id` 强隔离：所有查询、更新、吊销、删除与引用均限定在当前登录用户本人资源内，不存在或属于他人的资源**统一返回 `404`（`100404`）防枚举**；Server 启动自带的内置本地 Worker（`is_builtin = true`）固定归属初始 `admin` 账号。
- **I3**: 一次性 `enroll_token` 记录签发人 `owner_user_id`，消费后立即失效并将新 Worker 归属该用户；数据库仅存 `worker_token` 哈希，已吊销凭证立即可感知失效（`401`）；Worker 仅维护单一规范非根 POSIX 绝对目录 `work_root`（严禁 `/`、`~`、`.`、`..`、空字符串或指向根的软链），不再支持 `allowed_roots`。
- **I4**: 内置本地 Worker 及仍被本人任意 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 不可被删除（`409`）。

## Behavior

### 一、个人 Worker 节点接入、发现与托管目录管理（按 `owner_user_id` 强隔离）

- **B1**: `POST /api/v1/workers/enroll-tokens`（**任意已登录成员**均可为自己生成）创建归属当前用户 `owner_user_id` 的一次性节点接入 Token（默认 15 分钟有效），支持可选 `note` 与预设 `labels`（`[]string`），安装命令地址优先使用服务端配置的 `worker.public_url`（`FORGEFLOW_PUBLIC_URL`），不盲信客户端可控的 `Host` 头，返回 HTTP `201` 及 `{ "id", "token", "expires_at", "install_command" }`。
- **B2**: `POST /api/v1/workers/enroll`（无需用户 JWT，使用一次性 `enroll_token` 鉴权）完成个人 Worker 注册：
  - 必填 `enroll_token`、去空白非空 `name`、必填规范非根绝对目录 `work_root`（严禁 `/`、`~`、`.`、`..`、空值或非目录；Server 做词法预检、Worker 对目录真实存在与 `realpath` 负权威责任；不再接受已移除的 `allowed_roots` 字段，传入非空 `allowed_roots` 按 E2 返回 `400`）；
  - 可选 `max_concurrency`（正整数，默认 `4`，范围 `1..64`，由 Server 端按数据库活跃租约强制执行上限）、`labels`（`[]string`）、`host_info`（object）及本机扫描发现的 `runtimes` 数组（仅支持 4 种标准 `cli_type`：`claude` | `codex` | `opencode` | `gemini`，每项含 `cli_type`、`binary_path`、`version`、`available`，不再支持自定义 CLI 类型）。
  - 校验一次性 Token 有效后标记已消费，创建归属该 Token 签发人 `owner_user_id` 的持久化 Worker 记录并签发唯一 `worker_token`（数据库仅存哈希），返回 HTTP `201` 及 `{ "worker_id", "worker_token", "worker" }`。
- **B3**: `POST /api/v1/workers/:id/heartbeat`（需 `Authorization: Bearer <worker_token>` 鉴权）刷新 `last_heartbeat_at` 并更新 `runtimes`、`max_concurrency`、`labels`/`host_info`（注：在途任务租约由 Worker 独立后台协程每 30s 经 `/tasks/:id/status` 与 `/control-tasks/:id/status` 续租）：
  - 若请求尝试变更 `work_root` 且该 Worker 当前存在未过期活跃步骤或控制租约，拒绝变更并返回 `409`（`100409`）；
  - 传入已移除的 `allowed_roots` 字段按 E2 返回 `400`；
  - 返回 HTTP `200` 及更新后的 Worker 概要（其中 `active_tasks` 由服务端根据数据库未过期活跃步骤租约实时计算）。
- **B4**: 个人 Worker 查询与运维管理（**任意已登录成员仅可操作本人名下 Worker**，属他人 Worker 统一按 E3 返回 `404`）：
  - `GET /api/v1/workers` 与 `GET /api/v1/workers/:id`：仅返回当前用户本人的 Worker，支持可选 `status`（`online` | `offline` | `revoked`）与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配列表（空为 `[]`，含 `work_root`、`max_concurrency`、`active_tasks`、`runtimes` 与 `is_builtin`，不再含 `allowed_roots`）与 `total`。
  - `POST /api/v1/workers/:id/revoke`：吊销本人指定 Worker 凭证并置为 `revoked`，取消该节点排队/在途步骤与控制任务；旧凭证后续请求均返回 `401`。
  - `DELETE /api/v1/workers/:id`：删除本人未被引用且非内置的 Worker 并返回 `200`；若为内置 Worker 或仍被 `Project`、指定 `pinned_worker_id` 的 CLI Agent 或活跃 Run 引用，按 E4 返回 HTTP `409`（`100409`）。

### 二、个人 CLI Agent 档案管理（按 `owner_user_id` 强隔离）

- **B5**: `POST /api/v1/agents`（需 Bearer JWT）创建归属当前用户的个人逻辑 CLI Agent 角色档案（请求体上限 `2 MiB`，超限按 E3 返回 `413`）：
  - 必填去空白后非空 `name`、必填 `cli_type`（仅允许 `claude` | `codex` | `opencode` | `gemini`）。
  - `key` 为可选字段：未传或留空时由服务端自动生成唯一随机标识符（如 `agent-xxxxxxxx`）；显式传入时校验格式（2–64 位字母数字及 `-`/`_`）且在当前用户维度 `(owner_user_id, key)` 唯一。
  - 可选 `pinned_worker_id`（默认 `null`，表示在本人任意安装了该 `cli_type` 的 Worker 间复用；若传入非空 ID，则校验目标 Worker **归属当前用户本人**、未 `revoked` 且当前已发现对应的 `cli_type`）。
  - 可选 `description`、`skill_keys`（`[]string`，校验所引用团队共享 Skill 均存在）、`agents_md`（string）、`system_prompt`（string）、`permission_mode`（`"readonly"` | `"write_paths"` | `"full_auto"`，默认 `"write_paths"`）、`extra_args`（`[]string`，按规范化 `--flag=value` 与短参解析强制封禁封闭黑名单：`--dangerously-skip-permissions`、`--dangerously-bypass-approvals-and-sandbox`、`--permission-mode`、`--approval-mode`、`--yolo`、`-y`、`--add-dir`、`--allowed-dirs`、`--sandbox`、`--full-auto`）。
  - 返回 HTTP `201` 及完整 CLI Agent DTO（含 `cli_type`、`pinned_worker_id`、`skill_keys` 等）。
- **B6**: `GET /api/v1/agents`（需 Bearer JWT）仅返回当前用户本人的 CLI Agent 列表，支持可选 `keyword`、`cli_type`、`pinned_worker_id` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配列表 `items`（空为 `[]`）与 `total`。
- **B7**: `GET /api/v1/agents/:id` 与 `PUT /api/v1/agents/:id`（需 Bearer JWT）仅可查询或更新当前用户本人的 CLI Agent（属他人 Agent 按 E3 返回 `404`；更新校验同 B5；当保持原有非空 `(pinned_worker_id, cli_type)` 不变时，允许节点短时未上报该 CLI 期间仍可更新名称/Skill/提示词并返回 `200`），返回 HTTP `200` 及完整 DTO；`DELETE /api/v1/agents/:id` 删除本人指定 CLI Agent，返回 HTTP `200`（不影响已锁快照的历史 Run）。

## Errors

### 校验与入参错误（Validation）
- **E2**: 使用无效/过期/已消费的 `enroll_token` 注册 Worker、缺失或非法 `work_root`（含 `/`、`~`、`.`、`..` 或非目录）、注册或心跳传入已移除的 `allowed_roots`、非法 `max_concurrency`（不在 `1..64`）、上报不支持的 `runtimes[].cli_type`；或创建/更新 CLI Agent 时缺失必填项（`name`/`cli_type`）、传入不支持的 `cli_type` 或已移除的旧字段 `binding_mode`/`worker_id`、设置不存在/不属于本人/已 `revoked`/未发现目标 `cli_type` 的 `pinned_worker_id`、非法 `permission_mode`、`extra_args` 命中封闭黑名单参数、引用不存在 `skill_keys`、或载荷递归检测出任意明文 `api_key`/`apikey` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用 `/api/v1/workers*` 或 `/api/v1/agents*` 未携带有效 Bearer JWT，或 Worker 使用无效/已吊销 `worker_token` 调用心跳接口时，返回 HTTP `401`（`100401`）。
- **E3**: 查询、更新、吊销或删除不存在或属于他人的 Worker ID / Agent ID 时**统一返回 HTTP `404`（`100404`）防枚举**；创建/更新 CLI Agent 请求体超过 `2 MiB` 上限时统一返回 HTTP `413`（`100413`）。
- **E4**: 同一用户下创建重复 `key` 的 Agent、心跳在存在活跃租约期间尝试变更 `work_root`、或删除内置 Worker 或仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 时，返回 HTTP `409` 及业务错误码 `100409`。

### 明确不支持 / Must Not
- 不再支持 `allowed_roots`、`FORGEFLOW_ALLOWED_ROOTS`、旧版强制单节点字段 `binding_mode`/`worker_id` 及自定义 CLI 类型（`custom_clis`）。
- 禁止 `work_root` 接受 `/` 或相对路径；禁止 CLI Agent 载荷夹带明文 `api_key`/`apikey` 或危险 `extra_args` 绕过参数。
- 严禁跨用户查看、引用、吊销或删除他人 Worker 与 CLI Agent（统一 `404`）；禁止静默删除仍被引用的 Worker。

## Examples
创建个人逻辑 CLI Agent 请求（`POST /api/v1/agents`）：
```json
{
  "key": "go-coder",
  "name": "Go 研发编码 Agent",
  "description": "可在本人任意安装了 Claude Code 的 Worker 上执行的 Go 后端编码角色",
  "cli_type": "claude",
  "pinned_worker_id": null,
  "skill_keys": ["go-code-review"],
  "agents_md": "# Project Rules\n严格遵循 handler -> service -> dal 单向依赖。",
  "system_prompt": "你是资深 Go 工程师，修改代码后务必运行单测。",
  "permission_mode": "write_paths",
  "extra_args": ["--model", "sonnet"]
}
```

## Conformance
- [agent_management_test.go](../../conformance/spec004_agent_management/agent_management_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
  - [RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环](../rfcs/005-managed-git-repos-and-user-isolation.md)
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
