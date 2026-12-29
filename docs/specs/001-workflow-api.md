# Spec: Workflow 模板管理、团队成员认证与健康检查 HTTP API

## Status
Partially implemented (待按 RFC 001/004 落地)

## Scope
本 spec 定义 forgeflow 的服务探针接口、面向 ≤10 人小团队的轻量多用户认证与成员管理接口（`/api/v1/auth/*`、`/api/v1/users*`），以及纯流程 Workflow 模板管理 HTTP API（`/api/v1/workflows*`）的可观察契约，包括路由、鉴权与角色边界、请求校验、乐观锁、响应壳、统一页码分页与错误码语义。

**不定义**：
- Project 代码仓库与 Worker 代理 Spec/Git 访问（见 [007-project-management.md](007-project-management.md)）。
- Workflow 发布为 `active` 或触发执行时的完整 `definition.steps` / DAG 静态校验、执行实例调度与 Git 交付闭环（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- 内部数据库索引实现、日志措辞与代码组织细节。

## Goal
为 ≤10 人研发团队提供简洁、类型明确、防并发覆盖的纯流程 Workflow 模板管理接口、轻量 `admin`/`member` 成员认证体系，以及可被部署平台可靠探活的 liveness/readiness 探针。

## Terms
- **Role（角色）**：团队用户角色，仅允许 `admin`（管理员）与 `member`（普通成员）。
- **Workflow 模板**：与具体机器和仓库路径解耦的纯流程定义（可选关联默认 `default_project_id`），在触发 Run 时指定实际目标 Project 与 Spec 文件。

## Invariants
- **I1**: 所有 `/api/v1/*` 响应头（`X-Request-ID`）与响应体 `request_id` 保持一致，列表空结果必须序列化为 `[]` 而非 `null`。
- **I2**: 探活接口（`/healthz`、`/readyz`）不受全局限流中间件阻断；启动期若数据库暂不可用，进程仍可启动对外提供探针（`/healthz` 返回 `200`，`/readyz` 返回 `503`）。
- **I3**: 模板 `version` 在每次成功更新时单调递增；传入 `expected_version` 时绝不静默覆盖并发修改。
- **I4**: 用户密码在数据库中仅存强哈希，严禁明文落盘或在任何响应/日志中回显；任意时刻系统中至少保留 1 名未禁用的 `admin` 账号；账号一旦被设为 `disabled = true`，其既有 JWT 在后续请求中立即失效（`401`）。

## Behavior

### 一、服务探针

- **B1**: `GET /healthz` 无需鉴权且豁免全局限流，服务进程存活时（即使数据库暂不可用）返回 HTTP `200` 及 `{ "code": 0, "message": "ok", "request_id": "...", "data": { "status": "alive" } }`。
- **B2**: `GET /readyz` 无需鉴权且豁免全局限流，数据库连接可用且完成启动恢复时返回 HTTP `200` 及 `data.status = "ready"`。

### 二、Workflow 纯流程模板管理

- **B3**: `POST /api/v1/workflows` 携带有效 Bearer JWT 与合法 JSON 请求体（必填去空白后非空 `name`、`definition` 为合法 JSON 对象，草稿阶段允许空对象 `{}`；`key` 为可选字段，留空时由服务端自动生成全局唯一随机 key，如 `wf-xxxxxxxxxxxx`；可选 `description`；可选 `default_project_id` 指向已存在的 Project）时，创建初始状态为 `draft`、版本为 `1` 的 Workflow 模板，返回 HTTP `201` 及包含 `id`、`key`、`name`、`description`、`status`、`version`、`default_project_id`、`created_at` 的 DTO。
- **B4**: `GET /api/v1/workflows/:id` 携带有效 Bearer JWT 查询已存在模板时，返回 HTTP `200` 及完整模板 DTO（响应头 `X-Request-ID` 与响应体 `request_id` 一致）。
- **B5**: `GET /api/v1/workflows` 支持可选过滤（`status`、`keyword`、`project_id`）与统一服务端页码分页（`page` 正整数默认 `1`、`page_size` 正整数默认 `20` 允许范围 `1..100`），按 `(created_at DESC, id DESC)` 严格排序，返回 `{ "items": [...], "total": <int>, "page": <int>, "page_size": <int> }`（空结果 `items` 必须为 `[]` 而非 `null`）。
- **B6**: `PUT /api/v1/workflows/:id` 更新模板名称（去空白后非空）、描述、状态、`default_project_id` 或 `definition` 时，`version` 自增 1 并返回 HTTP `200` 与更新后的 DTO：
  - 支持可选乐观锁字段 `expected_version`：当传入时仅在当前 `version == expected_version` 时允许更新，不匹配则按 E4 返回 HTTP `409`（`100409`）。
  - 当目标状态为 `active`（含保持 `active` 状态更新 `definition`）时，其 `definition` 须同时满足 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md) 的静态定义与 DAG 校验规则。

### 三、轻量团队认证与成员管理

- **B7**: `POST /api/v1/auth/login` 无需鉴权，接收 `{ "username": "...", "password": "..." }`：
  - 服务启动时若 `users` 表为空，依据服务端配置自动初始化首个 `admin` 账号（非 `prod` 环境默认 `admin`/`admin123`，`prod` 环境要求显式配置强密码）。
  - 凭据匹配且账号未禁用（`disabled = false`）时签发 `HS256` 算法且含必填 `exp`、`sub`、`username`、`role` 声明的 Bearer JWT，返回 HTTP `200` 及 `{ "token": "...", "user": { "id", "username", "display_name", "role" }, "expires_in": <seconds> }`。
- **B8**: 已登录用户个人接口（需有效 Bearer JWT）：
  - `GET /api/v1/auth/me` 返回 HTTP `200` 及 `{ "id", "username", "display_name", "role" }`。
  - `PUT /api/v1/auth/password` 接收 `{ "old_password": "...", "new_password": "..." }`（`new_password` 不少于 8 个字符），校验 `old_password` 正确后更新当前用户密码哈希，返回 HTTP `200`。
- **B9**: 团队成员管理（仅 `admin` 角色可操作，普通 `member` 按 E5 返回 `403`）：
  - `POST /api/v1/users` 创建团队成员：必填合法 `username`（2–32 位字母、数字、`-`/`_`/`.` 且全局唯一）、非空 `display_name`、`password`（不少于 8 个字符）与 `role`（`admin` | `member`，默认 `member`），返回 HTTP `201` 及不含密码字段的用户 DTO。
  - `GET /api/v1/users` 按 `(created_at DESC, id DESC)` 一次性返回全量团队成员 `items`（空为 `[]`，绝不含 `password_hash`）与 `total`。
  - `PUT /api/v1/users/:id` 更新成员 `display_name`、`role`、`disabled` 或重置 `password`（非空时须 >= 8 字符），返回 HTTP `200` 及用户 DTO；禁止将最后一名活跃 `admin` 降级或禁用。
  - `DELETE /api/v1/users/:id` 删除指定成员，返回 HTTP `200`；禁止删除自身账号或最后一名活跃 `admin`。

## Errors

### 校验与入参错误（Validation）
- **E3**: 创建/更新 Workflow 时缺失必填字段（如 `name` 为空或全空白）、`key` 格式非法、`definition` 非合法 JSON 对象、引用不存在的 `default_project_id`、传入已废弃的模板级仓库绑定字段（如 `worker_id`/`workspace_path`/`workspace_mode`）、列表分页参数 `page <= 0` 或 `page_size` 不在 `1..100`；或登录/改密/创建更新用户时缺失必填字段、`username` 格式非法、`role` 非法、密码少于 8 位、`old_password` 不匹配时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: `GET /readyz` 在数据库连接不可用或启动恢复尚未就绪时返回 HTTP `503` 及业务错误码 `100503`（Service Unavailable）。
- **E2**: 调用受保护 `/api/v1/*` 接口未携带、携带非 `HS256` 算法、缺少/过期 `exp`、无效签名或对应用户已被禁用的 Bearer JWT 时，或 `POST /api/v1/auth/login` 账号不存在、密码不匹配或已禁用时，返回 HTTP `401` 及业务错误码 `100401`。
- **E4**: 查询、更新或删除不存在的 Workflow ID / User ID 时返回 HTTP `404`（`100404`）；创建重复 `key` / `username`、更新模板时 `expected_version` 与当前版本不一致、管理员尝试删除自身、或尝试降级/禁用/删除最后一名活跃 `admin` 时，返回 HTTP `409`（`100409`）。
- **E5**: 非 `admin` 角色的已登录用户调用 `/api/v1/users*` 成员管理接口时，返回 HTTP `403` 及业务错误码 `100403`（Forbidden）。

### 明确不支持 / Must Not
- 不得接受 `alg: none` 或非 `HS256` 签名的 JWT，不得接受缺少 `exp` 声明的永不过期 Token。
- 不得对全空白字符 `name` 做静默截断或放行；不得在列表空结果中返回 JSON `null`。
- 登录失败不得泄露“用户不存在”与“密码错误”的区分信息；任何响应与日志严禁暴露密码或 `password_hash`。
- 不再支持 `GET /api/v1/workflows` 的旧 `cursor` / `next_cursor` 分页与模板级 `worker_id`/`workspace_path` 字段。

## Examples
创建纯流程 Workflow 模板请求（`POST /api/v1/workflows`）：
```json
{
  "key": "spec-to-code-delivery",
  "name": "Spec 驱动研发交付流",
  "description": "Spec 评审 -> 方案设计 -> 人工审批 -> 编码与测试 -> 构建校验",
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
          "prompt": "严格评审 ${run.spec_path} 的完整性、边界与可测试性，输出 JSON {\"approved\": true/false, \"comments\": \"...\"}。"
        },
        "outputs": {
          "approved": { "from": "json", "path": "$.approved" },
          "comments": { "from": "json", "path": "$.comments" }
        }
      },
      {
        "key": "implement_code",
        "name": "编写业务代码与测试",
        "type": "agent",
        "depends_on": ["review_spec"],
        "with": {
          "agent_ref": "go-coder",
          "permission_mode": "write_paths",
          "write_paths": ["**/*.go", "conformance/**"],
          "input_files": ["${run.spec_path}"],
          "prompt": "严格依据 ${run.spec_path} 实现代码与黑盒测试。"
        },
        "outputs": {
          "changed_files": { "from": "builtin", "path": "changed_files" }
        }
      },
      {
        "key": "verify",
        "name": "构建与测试验证",
        "type": "command",
        "depends_on": ["implement_code"],
        "with": { "cmd": "make check && make test" }
      }
    ]
  }
}
```

## Conformance
- [workflow_api_test.go](../../conformance/spec001_workflow_api/workflow_api_test.go)

## Related Docs
- RFCs:
  - [RFC 001: Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦](../rfcs/001-project-and-agent-decoupling.md)
  - [RFC 004: 小团队轻量多用户体系与统一页码分页规范](../rfcs/004-team-users-and-pagination.md)
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
  - [007-project-management.md](007-project-management.md)
