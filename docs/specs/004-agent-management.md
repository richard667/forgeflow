# Spec: Worker 节点发现、目录安全围栏与跨节点 CLI Agent 管理契约

## Status
Partially implemented (待按 RFC 001/004 落地)

## Scope
本 spec 定义 forgeflow 的 **Worker 节点接入、CLI 自动发现、宿主机仓库白名单围栏（`allowed_roots`）与并发能力上报**（`/api/v1/workers`），以及与单台机器解耦的 **逻辑 CLI Agent 角色档案管理**（`/api/v1/agents`）可观察行为契约。

**不定义**：
- Project 代码仓库绑定与 Worker 代理 Spec/Git 访问（见 [007-project-management.md](007-project-management.md)）。
- Skill 库的 CRUD 管理（见 [005-skill-management.md](005-skill-management.md)）。
- 平台单例 Spec 需求小助手（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 工作流 Run 执行期的 Worker 任务拉取、Lease 租约与隔离注入（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。

## Goal
将部署在团队本地或远程机器上的 Coding Agent CLI（`claude`、`codex`、`opencode`、`gemini`）通过 Worker 自动发现并在 `allowed_roots` 安全边界内受控调度；同时将 CLI Agent 抽象为以 `cli_type` 为核心、可跨任意节点复用的独立研发角色资产（可选限定特定 Worker），完全复用宿主机 CLI 登录态。

## Invariants
- **I1**: 平台不托管 CLI Agent 的模型密钥；请求体中递归检测出任何明文 `api_key`/`apikey`（忽略大小写）一律拒绝；`extra_args` 严禁包含危险安全绕过参数。
- **I2**: 一次性 `enroll_token` 消费后立即失效，数据库仅存 `worker_token` 哈希；已吊销的 Worker 凭证立即可感知失效（`401`）。
- **I3**: Worker 的 `allowed_roots` 与 `work_root` 均仅允许存在的规范非根 POSIX 绝对目录路径（严禁 `/`、`~`、`.`、`..`、空字符串或指向根的软链），且 **`work_root` 不得与任何 `allowed_roots` 相同或互相包含**；任何仓库绑定、Spec 读写或操作均受 `allowed_roots` 强约束。
- **I4**: 内置本地 Worker 及仍被任意 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 不可被删除（`409`）。

## Behavior

### 一、Worker 节点接入、发现与安全围栏管理

- **B1**: `POST /api/v1/workers/enroll-tokens`（仅 `admin` 角色，普通成员按 E4 返回 `403`）生成一次性节点接入 Token（默认 15 分钟有效），支持可选 `note` 与预设 `labels`（`[]string`），安装命令地址优先使用服务端配置的 `worker.public_url`（`FORGEFLOW_PUBLIC_URL`），不盲信客户端可控的 `Host` 头，返回 HTTP `201` 及 `{ "id", "token", "expires_at", "install_command" }`。
- **B2**: `POST /api/v1/workers/enroll`（无需用户 JWT，使用一次性 `enroll_token` 鉴权）完成 Worker 注册：
  - 必填 `enroll_token`、去空白非空 `name`、必填规范非根绝对目录 `work_root`（严禁 `/`、`~`、`.`、`..`、空值或非目录，且不得与任何 `allowed_roots` 相同或互相包含；Server 做词法预检、Worker 对目录真实存在与 `realpath` 负权威责任）；
  - 可选 `allowed_roots`（`[]string`，**省略时默认为 `[]`**，即暂不允许绑定 Project 直至配置根目录；内置本地 Worker 通过 `config.yaml` 的 `worker.allowed_roots` / `FORGEFLOW_ALLOWED_ROOTS` 配置，未配默认 `[]`；每项须为存在的规范 POSIX 非根绝对目录，严禁 `/`、空字符串、`~`、`.`、`..` 或重复项，部分非法整体拒绝返回 `400`）；
  - 可选 `max_concurrency`（正整数，默认 `4`，范围 `1..64`，由 Server 端按数据库活跃租约强制执行上限）、`labels`（`[]string`）、`host_info`（object）及本机扫描发现的 `runtimes` 数组（仅支持 4 种标准 `cli_type`：`claude` | `codex` | `opencode` | `gemini`，每项含 `cli_type`、`binary_path`、`version`、`available`，不再支持自定义 CLI 类型）。
  - 校验一次性 Token 有效后标记已消费，创建持久化 Worker 记录并签发唯一 `worker_token`（数据库仅存哈希），返回 HTTP `201` 及 `{ "worker_id", "worker_token", "worker" }`。
- **B3**: `POST /api/v1/workers/:id/heartbeat`（需 `Authorization: Bearer <worker_token>` 鉴权）刷新 `last_heartbeat_at` 并更新 `runtimes`、`max_concurrency`、`labels`/`host_info`（注：在途任务租约由 Worker 独立后台协程每 30s 经 `/tasks/:id/status` 与 `/control-tasks/:id/status` 续租）：
  - 若请求尝试变更 `work_root` 且该 Worker 当前存在未过期活跃步骤或控制租约，拒绝变更并返回 `409`；
  - 若请求显式传入 `allowed_roots` 则整体校验合法性（含与 `work_root` 不重叠，部分非法返回 `400` 不部分更新）；省略 `allowed_roots` 则保留原有配置不清空；
  - 若更新后的 `allowed_roots` 收窄导致既有 `Project.normalized_repo_path` 落于边界之外，不静默删除该 Project，但其 `in_bounds` 变为 `false`，后续请求与在途任务的下次路径复检均按 [007-project-management.md](007-project-management.md) 失败拒绝（`400`）；
  - 返回 HTTP `200` 及更新后的 Worker 概要（其中 `active_tasks` 由服务端根据数据库未过期活跃步骤租约实时计算）。
- **B4**: Worker 查询与运维管理：
  - `GET /api/v1/workers` 与 `GET /api/v1/workers/:id`（任意已登录成员可读）：支持可选 `status`（`online` | `offline` | `revoked`）与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配 Worker（空为 `[]`，含 `work_root`、`allowed_roots`、`max_concurrency`、`active_tasks`、`runtimes` 与 `is_builtin`）与 `total`。
  - `POST /api/v1/workers/:id/revoke`（仅 `admin`）：吊销该 Worker 凭证并置为 `revoked`，取消该节点排队/在途步骤与控制任务；旧凭证后续请求均返回 `401`。
  - `DELETE /api/v1/workers/:id`（仅 `admin`）：删除未被引用的非内置 Worker 并返回 `200`；若为内置 Worker 或仍被 `Project`、指定 `pinned_worker_id` 的 CLI Agent 或活跃 Run 引用，返回 HTTP `409`（`100409`）。

### 二、跨节点可复用 CLI Agent 档案管理

- **B5**: `POST /api/v1/agents`（需 Bearer JWT）创建逻辑 CLI Agent 角色档案（请求体上限 `2 MiB`，超限按 E3 返回 `413`）：
  - 必填去空白后非空 `name`、必填 `cli_type`（仅允许 `claude` | `codex` | `opencode` | `gemini`）。
  - `key` 为可选字段：未传或留空时由服务端自动生成全局唯一随机标识符（如 `agent-xxxxxxxx`）；显式传入时校验格式（2–64 位字母数字及 `-`/`_`）且唯一。
  - 可选 `pinned_worker_id`（默认 `null`，表示跨任意安装了该 `cli_type` 的 Worker 复用；若传入非空 ID，则校验目标 Worker 存在、未 `revoked` 且当前已发现对应的 `cli_type`）。
  - 可选 `description`、`skill_keys`（`[]string`，校验所引用 Skill 均存在）、`agents_md`（string）、`system_prompt`（string）、`permission_mode`（`"readonly"` | `"write_paths"` | `"full_auto"`，默认 `"write_paths"`）、`extra_args`（`[]string`，按规范化 `--flag=value` 与短参解析强制封禁封闭黑名单：`--dangerously-skip-permissions`、`--dangerously-bypass-approvals-and-sandbox`、`--permission-mode`、`--approval-mode`、`--yolo`、`-y`、`--add-dir`、`--allowed-dirs`、`--sandbox`、`--full-auto`）。
  - 返回 HTTP `201` 及完整 CLI Agent DTO（含 `cli_type`、`pinned_worker_id`、`skill_keys` 等）。
- **B6**: `GET /api/v1/agents`（需 Bearer JWT）支持可选 `keyword`、`cli_type`、`pinned_worker_id` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配列表 `items`（空为 `[]`）与 `total`。
- **B7**: `GET /api/v1/agents/:id` 与 `PUT /api/v1/agents/:id`（需 Bearer JWT）查询或更新 CLI Agent（校验同 B5；当保持原有非空 `(pinned_worker_id, cli_type)` 不变时，允许节点短时未上报该 CLI 期间仍可更新名称/Skill/提示词并返回 `200`），返回 HTTP `200` 及完整 DTO；`DELETE /api/v1/agents/:id` 删除指定 CLI Agent，返回 HTTP `200`（不影响已锁快照的历史 Run）。

## Errors

### 校验与入参错误（Validation）
- **E2**: 使用无效/过期/已消费的 `enroll_token` 注册 Worker、缺失或非法 `work_root`（含 `/`、`~`、`.`、`..` 或非目录）、`work_root` 与 `allowed_roots` 相同或互相包含、注册/心跳上报非法 `allowed_roots`（含 `/`、空值、`~`、`.`、`..`、重复或非绝对路径）、非法 `max_concurrency`（不在 `1..64`）、上报不支持的 `runtimes[].cli_type`；或创建/更新 CLI Agent 时缺失必填项（`name`/`cli_type`）、传入不支持的 `cli_type` 或已移除的旧字段 `binding_mode`/`worker_id`、设置不存在/已 `revoked`/未发现目标 `cli_type` 的 `pinned_worker_id`、非法 `permission_mode`、`extra_args` 命中封闭黑名单参数、引用不存在 `skill_keys`、或载荷递归检测出任意明文 `api_key`/`apikey` 时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用 `/api/v1/workers*` 或 `/api/v1/agents*` 未携带有效 Bearer JWT，或 Worker 使用无效/已吊销 `worker_token` 调用心跳接口时，返回 HTTP `401`（`100401`）。
- **E3**: 查询、更新、吊销或删除不存在的 Worker ID 或 Agent ID 返回 HTTP `404`（`100404`）；创建重复 `key` 的 Agent、心跳在存在活跃租约期间尝试变更 `work_root`、或删除内置/仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker 返回 HTTP `409`（`100409`）；创建/更新 CLI Agent 请求体超过 `2 MiB` 上限时统一返回 HTTP `413`（`100413`）。
- **E4**: 非 `admin` 成员调用 `POST /api/v1/workers/enroll-tokens`、`POST /api/v1/workers/:id/revoke` 或 `DELETE /api/v1/workers/:id` 时，返回 HTTP `403` 及业务错误码 `100403`。

### 明确不支持 / Must Not
- 禁止 `allowed_roots` 接受 `/` 或相对路径；禁止 CLI Agent 载荷夹带明文 `api_key`/`apikey` 或危险 `extra_args` 绕过参数。
- 不再支持旧版强制单节点字段 `binding_mode`、`worker_id` 及自定义 CLI 类型（`custom_clis`）。
- 禁止静默删除仍被 `Project`、`pinned` Agent 或活跃 Run 引用的 Worker。

## Examples
创建跨节点可复用的逻辑 CLI Agent 请求（`POST /api/v1/agents`）：
```json
{
  "key": "go-coder",
  "name": "Go 研发编码 Agent",
  "description": "可在任意安装了 Claude Code 的 Worker 上执行的 Go 后端编码角色",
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
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [005-skill-management.md](005-skill-management.md)
  - [007-project-management.md](007-project-management.md)
