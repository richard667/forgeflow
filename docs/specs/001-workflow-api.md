# Spec: Workflow 模板管理与健康检查 HTTP API

## Status
Implemented

## Scope
本 spec 定义 forgeflow 的服务探针接口、认证登录接口与 Workflow 模板（定义）管理 HTTP API 的可观察契约，包括路由、鉴权、请求校验、乐观锁、响应壳、cursor 分页与错误码语义。

**不定义**：
- Workflow 发布为 `active` 或触发执行时的完整 `definition.steps` / DAG 静态校验、执行实例调度与状态机流转（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- 内部数据库索引实现、日志措辞与代码组织细节。
- 多副本分布式限流与跨节点缓存失效机制（当前为单副本架构）。

## Goal
为研发团队提供稳定、类型明确、防并发覆盖且向后兼容的 Workflow 模板管理接口，以及可被部署平台可靠探活的 liveness/readiness 探针。

## Invariants
- **I1**: 所有 `/api/v1/workflows*` 与 `/api/v1/auth/me` 响应头（`X-Request-ID`）与响应体 `request_id` 保持一致，列表空结果必须序列化为 `[]` 而非 `null`。
- **I2**: 探活接口（`/healthz`、`/readyz`）不受全局限流中间件阻断；启动期若数据库暂不可用，进程仍可启动对外提供探针（`/healthz` 返回 `200`，`/readyz` 返回 `503`）。
- **I3**: 模板 `version` 在每次成功更新时单调递增；传入 `expected_version` 时绝不静默覆盖并发修改。

## Behavior
- **B1**: `GET /healthz` 无需鉴权且豁免全局限流，服务进程存活时（即使数据库暂不可用）返回 HTTP `200` 及 `{ "code": 0, "message": "ok", "request_id": "...", "data": { "status": "alive" } }`。
- **B2**: `GET /readyz` 无需鉴权且豁免全局限流，数据库连接可用（且完成启动恢复）时返回 HTTP `200` 及 `data.status = "ready"`。
- **B3**: `POST /api/v1/workflows` 携带有效 Bearer JWT 与合法 JSON 请求体（必填去空白后非空 `name`、`definition` 为合法 JSON 对象，草稿阶段允许空对象 `{}`；`key` 为可选字段，留空时由服务端自动生成全局唯一随机 key，如 `wf-xxxxxxxxxxxx`）时，创建初始状态为 `draft`、版本为 `1` 的 Workflow 模板，返回 HTTP `201` 及包含 `id`、`key`、`status`、`version`、`created_at` 的 DTO。
- **B4**: `GET /api/v1/workflows/:id` 携带有效 Bearer JWT 查询已存在模板时，返回 HTTP `200` 及完整模板 DTO（响应头 `X-Request-ID` 与响应体 `request_id` 一致）。
- **B5**: `GET /api/v1/workflows` 支持可选过滤（`status`、`keyword`）与 keyset cursor 分页（`cursor`、`limit`），按 `(created_at DESC, id DESC)` 严格排序，返回 `items`（空结果必须为 `[]` 而非 `null`）与 `next_cursor`。
- **B6**: `PUT /api/v1/workflows/:id` 更新模板名称（去空白后非空）、描述、状态或 `definition` 时，`version` 自增 1 并返回 HTTP `200` 与更新后的 DTO：
  - 支持可选乐观锁字段 `expected_version`：当传入时仅在当前 `version == expected_version` 时允许更新，不匹配则拒绝静默覆盖并按 E4 返回 HTTP `409`（`100409`）；省略 `expected_version` 时保持向后兼容直接更新。
  - 当目标状态为 `active`（含保持 `active` 状态更新 `definition`）时，其 `definition` 须同时满足 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md) 的静态定义与 DAG 校验规则。
- **B7**: `POST /api/v1/auth/login` 无需鉴权，接收 `{ "username": "...", "password": "..." }`，凭据匹配服务端配置（非 `prod` 环境默认支持 `admin`/`admin123`）时签发 `HS256` 算法且含必填 `exp` 声明的 Bearer JWT，返回 HTTP `200` 及 `{ "token": "...", "username": "...", "expires_in": <seconds> }`。
- **B8**: `GET /api/v1/auth/me` 携带有效 `HS256` Bearer JWT（含未过期 `exp` 声明）时，返回 HTTP `200` 及 `{ "username": "..." }`。
- **B9**: Workflow 模板支持可选绑定执行节点与工作目录配置：`worker_id`（指向已存在的 Worker）、`workspace_path`（目标 Worker 上的基础工作目录）与 `workspace_mode`（`"in_place"` | `"isolated_copy"` | `"git_worktree"`，默认 `"isolated_copy"`），在创建、更新、查询及列表 DTO 中持久化并返回；传入不存在的 `worker_id` 或非法 `workspace_mode` 时按 E3 返回 `400`。

## Errors

### 校验与入参错误（Validation）
- **E3**: 创建/更新 Workflow 时缺失必填字段（如 `name` 为空或全空白字符）、`key` 格式非法、`definition` 非合法 JSON 对象、引用不存在的 `worker_id` 或非法 `workspace_mode` 时，或登录缺失必填凭据字段时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: `GET /readyz` 在数据库连接不可用或启动恢复尚未就绪时返回 HTTP `503` 及业务错误码 `100503`（Service Unavailable）。
- **E2**: 调用 `/api/v1/workflows*` 或 `/api/v1/auth/me` 未携带、携带非 `HS256` 算法、缺少/过期 `exp` 或无效签名 Bearer JWT 时，或 `POST /api/v1/auth/login` 凭据不匹配时，返回 HTTP `401` 及业务错误码 `100401`。
- **E4**: 查询或更新不存在的 Workflow ID 时（即使携带 `expected_version`），返回 HTTP `404` 及业务错误码 `100404`；创建重复 `key` 或更新时传入的 `expected_version` 与当前模板版本不一致时，返回 HTTP `409` 及业务错误码 `100409`。

### 明确不支持 / Must Not
- 不得接受 `alg: none` 或非 `HS256` 签名的 JWT，不得接受缺少 `exp` 声明的永不过期 Token。
- 不得对全空白字符 `name` 做静默截断或放行。
- 不得在列表空结果中返回 JSON `null`。

## Examples
创建 Workflow 模板请求（静态样例见 `conformance/spec001_workflow_api/testdata/create_valid.json`）：
```json
{
  "key": "backend-release",
  "name": "后端服务发布流程",
  "description": "代码检查 -> 单测 -> 人工审批 -> 生产发布",
  "definition": {
    "schema_version": "v1",
    "steps": [
      {
        "key": "ci",
        "name": "CI 检查",
        "type": "command",
        "with": { "cmd": "make check && make test" }
      },
      {
        "key": "approve",
        "name": "发布审批",
        "type": "approval",
        "depends_on": ["ci"]
      },
      {
        "key": "deploy",
        "name": "生产部署",
        "type": "command",
        "depends_on": ["approve"],
        "with": { "cmd": "./scripts/deploy.sh prod" }
      }
    ]
  }
}
```

## Conformance
- [workflow_api_test.go](../../conformance/spec001_workflow_api/workflow_api_test.go)

## Related Docs
- Related Specs:
  - [002-workflow-execution.md](002-workflow-execution.md)
  - [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
