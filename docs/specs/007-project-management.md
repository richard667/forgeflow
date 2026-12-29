# Spec: 个人 Git 凭据与托管 Project 代码仓库管理契约

## Status
Partially implemented (待按 RFC 005 落地)

## Scope
本 spec 定义 forgeflow **按登录成员隔离（`owner_user_id`）** 的 **个人 Git 凭据管理**（`/api/v1/git-credentials*`，支持 GitHub / GitLab 与自建域名 PAT）与 **托管 Project 代码仓库资产**（`/api/v1/projects*`）HTTP API，以及经由目标个人 Worker 的 `control` 控制任务通道执行的**异步自动 Clone、远端 Sync、安全目录清理、锚定 Monorepo `sub_path` 的 Spec 列表/读取/原子写入与 Git 状态查询**可观察行为契约。

**不定义**：
- 个人 Worker 节点接入、`work_root` 上报与个人 CLI Agent 档案管理（见 [004-agent-management.md](004-agent-management.md)）。
- 个人 Spec 需求小助手的对话流程（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 个人 Run 执行期的 `git_worktree` 分支调度与一键创建 GitHub PR / GitLab MR 交付闭环（见 [002-workflow-execution.md](002-workflow-execution.md)）。

## Goal
彻底消除宿主机手填绝对路径与 `allowed_roots` 维护成本：成员一次配置个人 GitHub/GitLab PAT 后，只需粘贴仓库 HTTPS URL（可选 Monorepo `sub_path`）即可由目标个人 Worker 自动克隆至 `<work_root>/repos/proj-<id>-<key>/`，安全隔离托管并无缝支撑小助手读写 Spec 与 Workflow 并行开发交付。

## Terms
- **Personal Git Credential（个人 Git 凭据）**：归属单个用户的代码平台凭据（`provider ∈ {"github", "gitlab"}`、规范化小写 `host`、可选 `username`、AES-256-GCM 加密 `token`），同一用户按 `host` 唯一。
- **Managed Project（托管项目仓库）**：归属单个用户与目标个人 Worker 的 Git 仓库资产，由 Worker 自动克隆至 `<work_root>/repos/proj-<id>-<key>/`，拥有独立异步克隆状态 `clone_status`（`cloning` | `ready` | `failed`）与可选 Monorepo 相对子路径 `sub_path`。
- **Effective Project Root（有效项目根）**：`sub_path == ""` 时为 `<work_root>/repos/proj-<id>-<key>`；`sub_path != ""` 时为 `<work_root>/repos/proj-<id>-<key>/<sub_path>`。

## Invariants
- **I1**: 个人 Git 凭据与托管 Project 均按 `owner_user_id` 强隔离：所有接口均限定操作当前登录用户本人资源，不存在或属于他人的记录**统一返回 `404`（`100404`）防枚举**；个人 PAT 经 AES-256-GCM 密文存储，绝不在 DTO、日志、`clone_error` 或控制任务数据库载荷中回显或落盘明文，且绝不写入 `.git/config`。
- **I2**: 所有克隆、同步、清盘、`specs` 列表/读取/写入与 `git-info` 操作一律经目标 Project 所属个人 Worker 的 `control` 通道执行，且目标目录严格封闭于 `<work_root>/repos/proj-<id>-<key>` 子树内，绝不降级至 Server 本地磁盘，不再支持宿主机手填 `repo_path` 或 `allowed_roots`。
- **I3**: 所有 Spec 文件读写及 `sub_path` 校验在 Worker 侧必须经过逐段符号链接检查与打开前防 TOCTOU（`O_NOFOLLOW`）验证，严禁路径穿越或符号链接逃逸 `<repo_root>/<sub_path>/<spec_dir>`；`git_sync` 执行 `git fetch --prune origin` 与安全快进时严禁破坏小助手在 `<sub_path>/<spec_dir>` 中尚未提交的新增 Spec 文件。
- **I4**: 历史 Run 在 `runs` 表保存 Project 快照且 `runs.project_id` 为 `ON DELETE SET NULL`；存在**活跃（非终态）Run、活跃 `assistant_turn` 或该项目在途控制任务（含 `git_clone`/`git_sync`）**的 Project 不可删除（`409`）；删除 Project 默认要求目标 Worker 在线执行磁盘目录清理（离线返回 `503`），仅显式 `force=true` 允许仅删除平台记录；删除时同步清理关联本人 `assistant_sessions` 的 `project_id`/`cli_session_id`/`spec_dir`，历史 Run 仍完整可读。

## Behavior

### 一、个人 Git 凭据管理（按 `owner_user_id` 强隔离）

- **B1**: 个人 Git 凭据 CRUD（需 Bearer JWT，仅作用于当前登录用户本人凭据，属他人凭据按 E2 返回 `404`）：
  - `POST /api/v1/git-credentials` 创建凭据：必填 `provider`（`"github"` | `"gitlab"`）、必填规范 `host`（小写主机名或 `host:port`，禁止包含协议头 `://`、路径 `/`、`@`、空白字符、云元数据 `169.254.0.0/16`/`fe80::/10`/`0.0.0.0`，`prod` 环境禁止回环主机）、必填非空 `token`（PAT，上限 `4096` 字节，禁止 `\r`/`\n`/`\x00`）、可选 `username`（默认 GitHub=`"x-access-token"`、GitLab=`"oauth2"`）；同一用户下 `(owner_user_id, host)` 唯一（重复返回 `409`），以 AES-256-GCM 加密落库并返回 HTTP `201` 及脱敏 DTO（`id`、`provider`、`host`、`username`、`has_token`、`token_masked`、`created_at`、`updated_at`，绝不回显明文 `token`）。
  - `GET /api/v1/git-credentials` 按 `(created_at DESC, id DESC)` 一次性返回当前用户的全部凭据 `items`（空为 `[]`）与 `total`。
  - `PUT /api/v1/git-credentials/:id` 更新本人凭据的 `provider`、`host`、`username` 与可选 `token`（留空保留原加密 Token，非空轮换加密），返回 HTTP `200` 及脱敏 DTO。
  - `DELETE /api/v1/git-credentials/:id` 删除本人指定凭据并返回 HTTP `200`（不影响已克隆 Project 的只读浏览，后续需鉴权的远端拉取/推送/PR 将提示重新配置对应 `host` 凭据）。

### 二、托管 Project 创建、异步克隆、同步与清理（按 `owner_user_id` 强隔离）

- **B2**: `POST /api/v1/projects`（需 Bearer JWT）创建归属当前用户的托管 Project 并触发异步克隆：
  - 必填去空白后非空 `name`、必填本人已存在且未 `revoked` 的 `worker_id`（目标 Worker 须处于 `online`，离线按 E4 返回 `503`）、必填合法仓库 `repo_url`（标准 HTTPS Git URL，严禁 URL 中夹带明文账密 `user:pass@`、query/fragment 或 `file://`/`ssh://`/`git://`/`ext::` 协议；`prod` 强制 `https://` 且禁回环/元数据，非 `prod` 可用于本地测试；规范化去尾 `.git` 与 `/` 解析出 `normalized_repo_url`、`repo_host`、`repo_full_name`；不再接受已移除的 `repo_path` 与 `workspace_mode` 字段，传入按 E1 返回 `400`）。
  - `key` 为可选字段（留空由服务端自动生成唯一随机 key，如 `proj-xxxxxxxx`；显式传入须为 2–64 位字母数字及 `-`/`_`；在 `(owner_user_id, key)` 维度唯一）。
  - 可选 `description`、`sub_path`（Monorepo 相对子目录路径，默认 `""`，禁止绝对路径/`..`/反斜杠/空段）、`spec_dir`（相对有效项目根路径，默认 `"docs/specs"`，禁止 `..` 与绝对路径）、`default_branch`（可选合法 Git ref，禁 `-` 开头；留空时由克隆成功自动探测回填）。
  - 去重约束：同一 `(owner_user_id, worker_id, normalized_repo_url, sub_path)` 不可重复创建（重复按 E3 返回 `409`）。
  - 落库 `clone_status = "cloning"` 并立即返回 HTTP `201` 及完整 Project DTO（含 `id`、`key`、`name`、`description`、`worker_id`、`worker_name`、`worker_status`、`repo_url`、`repo_host`、`repo_full_name`、`sub_path`、`default_branch`、`spec_dir`、`clone_status`、`clone_error`、`last_synced_at`、`created_at`、`updated_at`）；同时后台向目标 Worker 派发 `git_clone` 控制任务（自动按 `repo_host` 匹配本人 PAT，公开库无 PAT 时允许匿名克隆；Worker 克隆至 `.tmp-*` 并校验 `sub_path` 存在且无符号链接逃逸后原子重命名至 `<work_root>/repos/proj-<id>-<key>`，成功置 `ready` 并回填 `default_branch` 与 `last_synced_at`，失败清理临时目录并置 `failed` 记录脱敏 `clone_error`；Server 启动恢复时将滞留 `cloning` 且无活跃任务的项目标为 `failed`）。
- **B3**: Project 查询、同步/重试、更新与删除（仅作用于当前用户本人 Project，属他人 Project 按 E2 返回 `404`）：
  - `GET /api/v1/projects` 支持可选 `worker_id`、`clone_status` 与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回当前用户全量匹配列表 `items`（空为 `[]`）与 `total`；`GET /api/v1/projects/:id` 返回单个 Project 完整 DTO。
  - `POST /api/v1/projects/:id/sync`：
    - 若项目正处于 `cloning` 或存在在途 `git_clone`/`git_sync`/`assistant_turn`，按 E3 返回 `409`；目标 Worker 离线返回 `503`；
    - 若 `clone_status == "failed"`：重置为 `cloning`、清空 `clone_error` 并重新派发异步 `git_clone`，返回 HTTP `200` 及更新后 DTO；
    - 若 `clone_status == "ready"`：派发同步 `git_sync` 控制任务（超时 `120s`，自动按 `repo_host` 匹配本人 PAT，公开库可匿名）执行 `git fetch --prune origin` 并在工作区无已跟踪改动时安全快进本地默认分支（严禁覆盖小助手未提交的新增 Spec），刷新 `last_synced_at` 并返回 HTTP `200` 及更新后 DTO。
  - `PUT /api/v1/projects/:id` 更新 Project 的 `name`、`description`、`default_branch`、`spec_dir` 或 `sub_path`（`worker_id` 与 `repo_url` 创建后不可变，尝试修改按 E1 返回 `400`；修改 `sub_path` 要求项目已 `ready` 且经 Worker 校验新 `sub_path` 目录存在无逃逸，变更 `sub_path` 或 `spec_dir` 时清空关联会话的旧 `cli_session_id`），返回 HTTP `200` 及更新后 DTO。
  - `DELETE /api/v1/projects/:id`（支持可选查询参数 `?force=true`，默认 `false`）：校验无活跃（非终态）Run、无活跃 `assistant_turn` 及该项目无在途控制任务（否则 `409`）；目标 Worker 在线时派发 `fs_remove_repo`（超时 `30s`）删除 `<work_root>/repos/proj-<id>-<key>` 后再删库；目标 Worker 离线时默认按 E4 返回 `503`，仅当显式 `force=true` 时允许跳过清盘直接删除平台记录；删库事务同步将本人关联 `assistant_sessions` 的 `project_id` 置空并清空其 `cli_session_id` 与 `spec_dir`，外键自动将本人 `workflows.default_project_id` 与终态 `runs.project_id` 置空，返回 HTTP `200`。

### 三、经由个人 Worker `control` 通道代理的 Spec 与 Git 访问（仅 `clone_status == "ready"`，锚定 `<sub_path>`）

- **B4**: `GET /api/v1/projects/:id/specs`（需 Bearer JWT，仅本人可读，支持可选 `?spec_dir=<rel>` 覆盖，须位于 `Project.spec_dir` 内或相等）：校验 Project 处于 `clone_status == "ready"`（非 `ready` 返回 `409`）后，经目标 Worker 控制通道（超时 `15s`）递归列出 `<work_root>/repos/proj-<id>-<key>/<sub_path>/<spec_dir>` 下全部常规 `.md` 文件（跳过逃逸边界或悬空符号链接，按相对路径字典序升序），返回 HTTP `200` 及 `{ "spec_dir": "...", "items": [{ "path": "...", "size_bytes": 1234, "updated_at": "2026-12-29T08:00:00Z" }] }`（`updated_at` 统一为 RFC3339 UTC）；目录尚不存在时返回空数组 `[]`。
- **B5**: `GET /api/v1/projects/:id/specs/*path`（需 Bearer JWT，仅本人可读，支持可选 `?spec_dir=<rel>`）：校验 `clone_status == "ready"` 后经目标 Worker 安全读取指定 Spec 文件内容（超时 `15s`，逐段防符号链接逃逸，单文件上限 `16 MiB` 超限返回 `413`），返回 HTTP `200`、`Content-Type: text/markdown; charset=utf-8` 及安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`）。
- **B6**: `POST /api/v1/projects/:id/specs`（需 Bearer JWT，仅本人可写）接收 `{ "path": "008-feature.md", "content": "# Spec...", "spec_dir": "<可选>" }`：
  - 校验 Project 处于 `clone_status == "ready"`，`path` 为相对路径、仅允许 `.md` 扩展名（大小写不敏感）、禁止 `..`/绝对路径、内容不超过 `2 MiB`（超限返回 `413`）、可选 `spec_dir` 不得越出 `Project.spec_dir`；
  - 经目标 Worker（超时 `15s`）在 `<repo_root>/<sub_path>/<spec_dir>/<path>` **以临时文件 + 原子 `rename` 覆盖写入**（自动创建相对子目录，逐段防符号链接逃逸，复检位于 `<work_root>/repos/proj-<id>-<key>` 内），返回 HTTP `200` 及 `{ "relative_path": "docs/specs/008-feature.md", "bytes_written": <int> }`。
- **B7**: `GET /api/v1/projects/:id/git-info`（需 Bearer JWT，仅本人可读）：校验 `clone_status == "ready"` 后经目标 Worker（超时 `15s`）查询托管仓库的 Git 状态并返回 HTTP `200` 及 `{ "is_git_repo": bool, "detached": bool, "current_branch": "...", "branches": [...], "is_clean": bool, "head_commit": "..." }`（游离 HEAD 时 `detached: true`、`current_branch: ""`）。

## Errors

### 校验与入参错误（Validation）
- **E1**: 创建/更新 Git 凭据时非法 `provider`、非法或命中 SSRF/元数据/回环黑名单的 `host`、缺失或含换行控制字符的 `token`；创建/更新 Project 时缺失必填字段、`key` 格式非法、引用不存在/不属于本人或已 `revoked` 的 `worker_id`、非法 `repo_url`（非 HTTPS、含明文账密 `user:pass@`、含非法协议或 SSRF 黑名单主机）、传入已移除的 `repo_path` 或 `workspace_mode`、尝试修改不可变的 `worker_id`/`repo_url`、非法 `sub_path`/`spec_dir`/`default_branch`（含 `-` 开头、`..`、绝对路径或目标 `sub_path` 目录不存在）；或调用 `specs` 时 `path`/`spec_dir` 含 `..`/绝对路径/符号链接逃逸/越出 `Project.spec_dir`/非 `.md` 扩展名时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E2**: 未携带有效 Bearer JWT 返回 HTTP `401`（`100401`）；Git 凭据、Project 或目标 Spec 文件不存在或**属于其他用户**统一返回 HTTP `404`（`100404`）防枚举；读取 Spec 超 `16 MiB` 或写入 Spec 超 `2 MiB` 返回 HTTP `413`（`100413`）。
- **E3**: 同一用户重复创建相同 `host` 的 Git 凭据、重复 Project `key`、同一 `(owner_user_id, worker_id, normalized_repo_url, sub_path)` 重复创建 Project；对非 `ready`（`cloning`/`failed`）Project 调用 `specs`/`git-info` 或修改 `sub_path`；对正在 `cloning` 或存在在途 `git_sync`/`assistant_turn` 的 Project 调用 `/sync`；或尝试删除仍有活跃（非终态）Run、活跃 `assistant_turn` 或在途项目控制任务的 Project 时，返回 HTTP `409` 及业务错误码 `100409`。
- **E4**: 创建 Project、调用 `/sync`、`DELETE`（`force=false`）或 `specs`/`git-info` 代理接口时，目标 Project 所属个人 Worker 处于 `offline` 立即返回 HTTP `503`（`100503`）；Worker 未在控制通道超时窗口内返回结果时返回 HTTP `504`（`100504`）；同步 `git_sync` 遇远端鉴权失败或网络错误返回 HTTP `502`（`100502`）并脱敏错误摘要（绝不回显 PAT）。

### 明确不支持 / Must Not
- 不再支持宿主机手填绝对路径 `repo_path`、Worker `allowed_roots`、Project 级 `workspace_mode` 以及跨用户共享 Git 凭据或 Project。
- 严禁在 `repo_url` 中携带明文账密、严禁允许 `file://`/`ssh://`/`git://`/`ext::` 协议；严禁将 PAT 写入 `.git/config`、数据库控制任务明文载荷、日志或 `clone_error`。
- 严禁将远端 Worker 项目的任何操作静默降级到 Server 本地磁盘；严禁向 `POST /api/v1/projects/:id/specs` 写入非 `.md` 后缀文件或执行非原子半截写盘。

## Examples
配置个人 GitHub PAT（`POST /api/v1/git-credentials`）：
```json
{
  "provider": "github",
  "host": "github.com",
  "token": "github_pat_example_secret"
}
```

创建托管 Git Project（含可选 Monorepo `sub_path`）（`POST /api/v1/projects`）：
```json
{
  "key": "forgeflow-api",
  "name": "Forgeflow 后端服务",
  "description": "个人开发机托管克隆的 Go 后端仓库",
  "worker_id": 1,
  "repo_url": "https://github.com/myorg/forgeflow.git",
  "sub_path": "services/api",
  "default_branch": "main",
  "spec_dir": "docs/specs"
}
```

经 Worker 代理原子写入 Spec 文档（`POST /api/v1/projects/1/specs`）：
```json
{
  "path": "008-notification.md",
  "content": "# Spec: Run 终态通知契约\n\n## Status\nNot implemented\n"
}
```

## Conformance
- [project_management_test.go](../../conformance/spec007_project_management/project_management_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 002: 基于 Worker CLI 的仓库级单实例 Spec 需求小助手](../rfcs/002-cli-spec-assistant.md)
  - [RFC 005: 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环](../rfcs/005-managed-git-repos-and-user-isolation.md)
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [004-agent-management.md](004-agent-management.md)
  - [006-ai-assistant.md](006-ai-assistant.md)
