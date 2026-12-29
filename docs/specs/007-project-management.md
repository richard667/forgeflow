# Spec: Project 代码仓库管理与 Worker 代理 Spec/Git 访问契约

## Status
Implemented

## Scope
本 spec 定义 forgeflow 的一等资源 **Project（代码仓库资产）** HTTP API（`/api/v1/projects*`），以及通过目标 Project 所属 Worker 的独立 `control` 控制任务通道代理执行的**本地/远程一致的规范路径解析、Spec 文件列表/读取/原子写入与 Git 状态查询**可观察行为契约。

**不定义**：
- Worker 节点接入、`allowed_roots` 上报与独立 CLI Agent 档案管理（见 [004-agent-management.md](004-agent-management.md)）。
- 需求小助手的对话流程（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- Run 执行期的 Worktree 创建、分步 Commit 与 `diff`/`push`/`merge`/`discard` 交付闭环（见 [002-workflow-execution.md](002-workflow-execution.md)）。

## Goal
将代码仓库配置抽离为小助手与 Workflow 共享的一等资产，通过 Worker 侧真实规范路径解析杜绝符号链接别名绕过，并经由 Worker `control` 通道实现本地与远程节点的无差别 Spec 浏览、原子落盘与 Git 分支感知。

## Terms
- **Project**：绑定在某台 Worker 上一个真实存在目录（经 `fs_resolve_repo` 解析后位于该 Worker `allowed_roots` 内）的代码仓库资产。
- **Normalized Repo Path（`normalized_repo_path`）**：由目标 Worker 解析 `realpath` 并规范化去尾斜杠后的真实目录路径，用于保证 `(worker_id, normalized_repo_path)` 唯一性与 `in_place` 并发锁防别名绕过。

## Invariants
- **I1**: 任意 Project 的 `repo_path` 在创建/更新时必须经目标 Worker `fs_resolve_repo` 校验目录真实存在且其 `normalized_repo_path` 严格位于该 Worker 当前 `allowed_roots` 之内；同一 `(worker_id, normalized_repo_path)` 不可重复登记。
- **I2**: 所有 `specs` 列表、读取、写入与 `git-info` 操作一律经目标 Project 所属 Worker 的 `control` 通道执行，绝不将远端 Worker 的操作静默降级至 Server 本地磁盘。
- **I3**: 所有 Spec 文件读写在 Worker 侧必须经过逐段符号链接检查与打开前防 TOCTOU（`O_NOFOLLOW`）验证，严禁路径穿越或符号链接逃逸 `<repo_path>/<spec_dir>`。
- **I4**: 历史 Run 在 `runs` 表保存 Project 快照且 `runs.project_id` 为 `ON DELETE SET NULL`，因此存在**活跃（非终态）Run、活跃 `assistant_turn` 或该项目活跃控制任务**的 Project 不可删除（`409`）；无活跃任务时允许删除且同步清理关联会话的 `project_id`/`cli_session_id`/`spec_dir`，历史 Run 仍完整可读。

## Behavior

### 一、Project 资产 CRUD

- **B1**: `POST /api/v1/projects`（需 Bearer JWT）创建 Project，接收合法 JSON 请求体：
  - 必填去空白后非空 `name`、必填 `worker_id`（必须指向已存在且未 `revoked` 的 Worker）、必填规范绝对路径 `repo_path`；服务端经目标 Worker 执行 `fs_resolve_repo`（Worker 离线返回 `503`）校验目录真实存在并解析 `normalized_repo_path`，确认其严格位于该 Worker `allowed_roots` 子树内且不重复。
  - `key` 为可选字段（留空由服务端自动生成全局唯一随机 key，如 `proj-xxxxxxxx`；显式传入须为 2–64 位字母数字及 `-`/`_`）。
  - 可选 `description`、`default_branch`（可选合法 Git ref，不得以 `-` 开头）、`spec_dir`（相对路径，禁止 `..` 与绝对路径，默认 `"docs/specs"`）、`workspace_mode`（`"git_worktree"` | `"isolated_copy"` | `"in_place"`，默认 `"git_worktree"`）。
  - 返回 HTTP `201` 及完整 Project DTO（含 `id`、`key`、`name`、`description`、`worker_id`、`worker_name`、`worker_status`、`repo_path`、`normalized_repo_path`、`default_branch`、`spec_dir`、`workspace_mode`、`in_bounds`、`created_at`、`updated_at`）。
- **B2**: `GET /api/v1/projects`（需 Bearer JWT）支持可选 `worker_id` 与 `keyword` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全量匹配列表 `items`（空为 `[]`，每项含反映当前是否仍在 Worker `allowed_roots` 内的 `in_bounds` 标记）与 `total`；`GET /api/v1/projects/:id` 返回单个 Project 完整 DTO。
- **B3**: `PUT /api/v1/projects/:id`（需 Bearer JWT）更新 Project 配置（若变更 `worker_id` 或 `repo_path` 则重新经 Worker `fs_resolve_repo` 校验 `allowed_roots` 与 `(worker_id, normalized_repo_path)` 唯一性），返回 HTTP `200` 及更新后的 DTO；`DELETE /api/v1/projects/:id` 校验无活跃（非终态）Run、无活跃 `assistant_turn` 及该项目无在途控制任务后删除 Project（事务内将关联 `assistant_sessions` 的 `project_id` 置空并同步清空其 `cli_session_id` 与 `spec_dir`，外键自动将 `workflows.default_project_id` 与终态 `runs.project_id` 置空，历史 Run 仍保留快照可读），返回 HTTP `200`。

### 二、经由 Worker `control` 通道代理的本地/远程 Spec 与 Git 访问（均基于 `normalized_repo_path` 并每次复检 `allowed_roots`）

- **B4**: `GET /api/v1/projects/:id/specs`（需 Bearer JWT，支持可选 `?spec_dir=<rel>` 覆盖，须位于 `Project.spec_dir` 内或相等）：校验 Project 当前处于 `allowed_roots` 边界内后，经目标 Worker 控制通道（超时 `15s`，Worker 针对 `normalized_repo_path` 复检 `realpath` 仍在 `allowed_roots` 内）递归列出 `<normalized_repo_path>/<spec_dir>` 下全部常规 `.md` 文件（跳过逃逸边界或悬空符号链接，按相对路径字典序升序），返回 HTTP `200` 及 `{ "spec_dir": "...", "items": [{ "path": "...", "size_bytes": 1234, "updated_at": "2026-12-29T08:00:00Z" }] }`（`updated_at` 统一为 RFC3339 UTC）；目录尚不存在时返回空数组 `[]`。
- **B5**: `GET /api/v1/projects/:id/specs/*path`（需 Bearer JWT，支持可选 `?spec_dir=<rel>`）：经目标 Worker 安全读取指定 Spec 文件内容（超时 `15s`，逐段防符号链接逃逸，单文件上限 `16 MiB` 超限返回 `413`），返回 HTTP `200`、`Content-Type: text/markdown; charset=utf-8` 及安全响应头（`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`）。
- **B6**: `POST /api/v1/projects/:id/specs`（需 Bearer JWT）接收 `{ "path": "008-feature.md", "content": "# Spec...", "spec_dir": "<可选>" }`：
  - 校验 `path` 为相对路径、仅允许 `.md` 扩展名（大小写不敏感）、禁止 `..`/绝对路径、内容不超过 `2 MiB`（超限返回 `413`）、可选 `spec_dir` 不得越出 `Project.spec_dir`；
  - 经目标 Worker（超时 `15s`）在 `<repo_path>/<spec_dir>/<path>` **以临时文件 + 原子 `rename` 覆盖写入**（自动创建相对子目录，逐段防符号链接逃逸，复检位于 Worker `allowed_roots` 内），返回 HTTP `200` 及 `{ "relative_path": "docs/specs/008-feature.md", "bytes_written": <int> }`。
- **B7**: `GET /api/v1/projects/:id/git-info`（需 Bearer JWT）：经目标 Worker（超时 `15s`）查询 `repo_path` 的 Git 状态并返回 HTTP `200` 及 `{ "is_git_repo": bool, "detached": bool, "current_branch": "...", "branches": [...], "is_clean": bool, "head_commit": "..." }`（游离 HEAD 时 `detached: true`、`current_branch: ""`；非 Git 目录返回 `is_git_repo: false`、`detached: false`、`branches: []`）。

## Errors

### 校验与入参错误（Validation）
- **E1**: 创建/更新 Project 时缺失必填字段、`key` 格式非法、引用不存在或已 `revoked` 的 `worker_id`、`repo_path` 非绝对路径/目标目录不存在/经 `realpath` 解析后超出 Worker `allowed_roots`、非法 `default_branch`（含 `-` 开头）、非法 `workspace_mode`、非法 `spec_dir`；或调用 `specs`/`git-info` 时 Project 已因 Worker 心跳收紧而越出 `allowed_roots`、或 `path`/`spec_dir` 含 `..`/绝对路径/符号链接逃逸/越出 `Project.spec_dir`/非 `.md` 扩展名时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E2**: 未携带有效 Bearer JWT 返回 HTTP `401`（`100401`）；Project 或目标 Spec 文件不存在返回 HTTP `404`（`100404`）；读取 Spec 超 `16 MiB` 或写入 Spec 超 `2 MiB` 返回 HTTP `413`（`100413`）。
- **E3**: 创建重复 `key`、同一 `(worker_id, normalized_repo_path)` 重复创建 Project（含经符号链接指向同一真实目录）、或尝试删除仍有活跃（非终态）Run、活跃 `assistant_turn` 或在途项目控制任务的 Project 时，返回 HTTP `409` 及业务错误码 `100409`。
- **E4**: 创建/更新 Project 需经 Worker 解析路径、或调用 `specs` / `git-info` 代理接口时，目标 Project 所属 Worker 处于 `offline` 状态立即返回 HTTP `503`（`100503`）；Worker 未在控制通道超时窗口（默认 `15s`）内返回结果时返回 HTTP `504`（`100504`）。

### 明确不支持 / Must Not
- 严禁将远端 Worker 项目的 Spec 读写或路径校验静默降级到 Server 本地磁盘。
- 严禁允许任何 `repo_path` 或 Spec 读写绕过目标 Worker 的 `allowed_roots` 边界或通过符号链接别名绕过唯一性与写边界。
- 严禁向 `POST /api/v1/projects/:id/specs` 写入非 `.md` 后缀文件或执行非原子半截写盘。

## Examples
创建 Project 仓库资产请求（`POST /api/v1/projects`）：
```json
{
  "key": "forgeflow-repo",
  "name": "Forgeflow 主仓库",
  "description": "研发工作流编排引擎主代码库",
  "worker_id": 1,
  "repo_path": "/Users/dev/code/forgeflow",
  "default_branch": "main",
  "spec_dir": "docs/specs",
  "workspace_mode": "git_worktree"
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
- Related Specs:
  - [001-workflow-api.md](001-workflow-api.md)
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [004-agent-management.md](004-agent-management.md)
  - [006-ai-assistant.md](006-ai-assistant.md)
