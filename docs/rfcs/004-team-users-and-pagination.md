# RFC 004: 小团队轻量多用户体系与统一页码分页规范

- **Status:** Accepted
- **Date:** 2026-12-29
- **Related Specs:** [Spec 001](../specs/001-workflow-api.md), [Spec 002](../specs/002-workflow-execution.md), [Spec 006](../specs/006-ai-assistant.md)
- **Affected areas:** `consts/errcode`, `dal`, `middleware`, `service/user`, `service/workflow`, `service/run`, `service/assistant`, `handler/*`, `web/`, `docs/specs`, `conformance`

## Summary

针对 **≤10 人研发团队**协作场景，本提案引入**极简两级角色多用户体系**（`admin` / `member`）与强会话吊销机制（`token_version` + 实时查库角色），实现成员私密小助手会话隔离、操作人归属溯源；同时将平台列表查询统一为两档：**低频资产全量返回、持续增长流水表（Workflows / Runs）统一采用 `page` + `page_size` + `total` 服务端页码分页**。

## Problem Statement

1. **单一 `admin` 账号无法支撑小团队协作**：多人共用导致小助手会话混杂，Run 与人工审批缺少操作人归属。
2. **列表分页风格割裂**：`workflows` 用 cursor、`runs` 截断 1000 条全量返回，口径不统一且超过 1000 条 Run 后历史不可翻页。

## Goals

1. 落地轻量 `users` 表与 `/api/v1/users*`、`/api/v1/auth/password` 接口，新增标准 `403`（`100403`）权限码与 `429`（`100429`）登录限流契约。
2. 引入 `users.token_version`：密码修改、管理员重置密码、角色变更或账号禁用均令既有 JWT 立即失效（`401`），且中间件一律以数据库当前 `role` 为准。
3. 登录防枚举与防时序侧信道（未知用户执行哑 bcrypt 校验，密码限制 `8..72` 字节防 bcrypt 截断，错误响应完全一致）；跨用户小助手会话统一返回 `404`。
4. 在 `assistant_sessions`、`runs`、`step_runs`（审批）中记录真实操作人归属（含可空 `user_id` + 不可变 `username` 快照）。
5. 统一 `GET /api/v1/workflows` 与 `GET /api/v1/runs` 为 `page`（默认 1）+ `page_size`（默认 20，范围 `1..100`）+ `total`。

## Non-Goals

- 不做 SSO / OAuth / LDAP / 组织部门树 / 项目级细粒度 ACL（≤10 人信任团队共享 Project、Skill、Agent 与 Workflow；成员可触发含 `command` 节点的 Workflow 属于本团队信任模型内的显式能力）。
- 不做开放自助注册（仅 `admin` 创建账号）。
- 不保留旧 `cursor`/`next_cursor` 与旧 `runs` 无分页截断参数。

## Guarantees（硬不变量）

- **G1.** 密码仅以 `bcrypt` 强哈希存库（强制校验长度 `8..72` UTF-8 字节防静默截断），严禁明文落盘或在任何响应/日志中回显；`prod` 环境若未配置长度 `8..72` UTF-8 字节的 `FORGEFLOW_ADMIN_PASSWORD`，服务启动期直接 `panic` 拒绝启动。
- **G2.** 任意时刻系统中至少保留 1 名未禁用的 `admin` 账号：通过数据库事务锁禁止降级、禁用或删除最后一名活跃 `admin`（`409`）；管理员禁止删除自身（`409`）。
- **G3.** 账号被禁用（`disabled = true`）、自助改密、被管理员重置密码或角色被变更时，均递增 `token_version`，使该用户所有既有未过期 JWT 在后续受保护请求中立即返回 `401`；鉴权中间件一律以数据库实时 `role` 判定权限，绝不信任过期 JWT 内的旧角色声明。
- **G4.** 鉴权（`401`）、权限（`403`）、防枚举（`404`）语义清晰分离：未登录/无效或失效 JWT/已禁用返回 `401`（`100401`）；已登录但缺少 `admin` 权限返回 `403`（`100403`）；跨用户访问他人小助手会话统一返回 `404`（`100404`）防止 ID 枚举。
- **G5.** 页码分页接口返回一致结构 `{ "items": [], "total": <int>, "page": <int>, "page_size": <int> }`，空结果一律返回 `[]`，严格按 `(created_at DESC, id DESC)` 排序；删除用户前先取消其活跃 `assistant_turn` 并级联清理其会话（`ON DELETE CASCADE`），同时保留历史 Run 与审批记录中的不可变 `username` 快照（`user_id` 置空 `ON DELETE SET NULL`）。

## Design

### Terms（关键术语）

- **Role（角色）**：仅 `admin`（团队管理员）与 `member`（团队成员）。
- **Token Version（`token_version`）**：`users` 表上的单调递增整型版本号，写入 JWT `ver` 声明并在每次请求查库比对，实现零 Redis 依赖的即时 Token 吊销。

### Core Model & Flow

1. **权限矩阵（极简两级，显式信任边界）**：

| 能力范围 | `admin` | `member` |
|---|---|---|
| 成员管理（`/api/v1/users*` 增删改/重置密码） | 允许 | 拒绝（`403`） |
| Worker 运维（`enroll-tokens` / `revoke` / `delete`） | 允许 | 拒绝（`403`），可只读查看列表与节点状态 |
| 单例 Spec 小助手全局配置（`PUT /api/v1/assistant`） | 允许 | 拒绝（`403`），可只读查看配置 |
| 个人改密码（`PUT /api/v1/auth/password`）与个人小助手会话 | 仅限本人 | 仅限本人（跨用户统一 `404`） |
| Projects / Skills / Agents / Workflows / Runs（含 `command`）/ Approval / Git 收口 | 允许 | 允许（信任团队模型，全程记录操作人） |

2. **数据库与 JWT 校验链**：
   - `users` 表：`id`、`username TEXT NOT NULL UNIQUE`（存储为规范小写，2–32 位 `[a-z0-9._-]`，查询大小写不敏感）、`display_name TEXT NOT NULL`（去空白非空）、`password_hash TEXT NOT NULL`、`role TEXT NOT NULL`（`'admin'` | `'member'`）、`disabled BOOLEAN NOT NULL DEFAULT false`、`token_version BIGINT NOT NULL DEFAULT 1`、`created_at`、`updated_at`。
   - 登录防时序侧信道：查库未命中时同样对一个预生成的固定哑 bcrypt 哈希执行 `CompareHashAndPassword`，随后对“用户不存在 / 密码错误 / 已禁用”统一返回相同状态码 `401` 与相同错误文案；登录路由同时受全局与登录专项限流保护（超限返回 `429` / `100429`）。
   - JWT（`HS256`，必填 `iss`、`exp`、`sub`、`username`、`ver`）：中间件验签并校验 `iss`/`exp` → 按 `sub` 查 `users` 行 → 校验行存在、`!disabled` 且 `user.token_version == jwt.ver` → 将数据库实时 `AuthUser{ID, Username, DisplayName, Role}` 注入 `context`（JWT 不作为权限真相源）。
   - 接口清单：
     - `POST /api/v1/auth/login`（返回 `token`、`user: { id, username, display_name, role }`、`expires_in`）
     - `GET /api/v1/auth/me`（返回 `{ id, username, display_name, role }`）
     - `PUT /api/v1/auth/password`（校验 `old_password` + `new_password` 8..72 字节，更新哈希并递增 `token_version`，返回新 `token` 或要求重新登录——为前端体验顺滑，返回 HTTP `200` 及 `{ "token", "expires_in" }` 新令牌同时令其他端旧令牌立即失效！）
     - `POST /api/v1/users`、`GET /api/v1/users`、`PUT /api/v1/users/:id`、`DELETE /api/v1/users/:id`（均仅 `admin`；用户 DTO 字段固定为 `{ "id", "username", "display_name", "role", "disabled", "created_at", "updated_at" }`）。

3. **统一分页契约**：
   - `GET /api/v1/workflows` 与 `GET /api/v1/runs` 支持 `page`（正整数默认 `1`）、`page_size`（正整数默认 `20`，范围 `1..100`），返回 `{ "items": [...], "total": <int64>, "page": <int>, "page_size": <int> }`。
   - 小资产表（`workers`、`projects`、`skills`、`agents`、`users`、`assistant/sessions`）维持全量返回 `{ "items": [...], "total": <int> }`。

### Slicing Plan（增量切片计划）

1. **Slice 1（`403`/`429` 错误码 + `users` 表 + `token_version` 鉴权 + 成员 CRUD）**：引入 `golang.org/x/crypto/bcrypt`，落地迁移、Seed 校验、哑哈希登录、改密与成员管理 API。
2. **Slice 2（操作人归属与会话隔离）**：接入 `assistant_sessions.owner_user_id`（`ON DELETE CASCADE` + 统一 `404`）与 `runs`/`approval` 的 `user_id` + `username` 快照。
3. **Slice 3（统一 `page`/`page_size` 分页）**：切换 `GET /api/v1/workflows`、`GET /api/v1/runs` 与前端分页表格。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：非法 `username`、全空白 `display_name`、密码字节数不在 `8..72`、非法 `role`、改密 `old_password` 错误、`page <= 0` 或 `page_size` 不在 `1..100`。
- **鉴权与限流（401 / 403 / 429）**：凭据不匹配、禁用账号、无效/过期/旧 `token_version` JWT 返回 `401`；非 `admin` 调管理员接口返回 `403`；登录超限返回 `429`（`100429`）。
- **并发与竞态（409）**：重复 `username`（大小写不敏感冲突）；并发降级/禁用/删除最后一名活跃 `admin`；管理员删除自身。

## Performance

- `users` 表 ≤20 行，主键单行查询耗时 < 1ms；`workflows`/`runs` 在日均百级、总计万级规模下 `OFFSET/LIMIT` + `(created_at DESC, id DESC)` 索引响应 < 10ms。

## Compatibility & Rollout

- **破坏性变更（无线上存量，直接清理）**：移除旧静态单账号配置与 `cursor`/`next_cursor`、`runs` 旧 `limit` 参数；引入 `golang.org/x/crypto/bcrypt` 须在编码前确认 `go.mod` 变更。

## Security

- 登录防时序侧信道（哑 bcrypt）+ 统一模糊错误 + 专项 `429` 限流；`prod` 禁止弱默认密码并启动期 `panic` 拒起；所有成员管理写操作记录不含密码的结构化审计日志。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 使用 `argon2id` 替代 `bcrypt` | 内存硬抗 GPU | 对 ≤10 人小团队内网部署，`bcrypt`（配合显式 8..72 字节校验与限流）已足够安全且标准零调参 |
| 跨用户小助手会话返回 `403` | 区分无权与不存在 | 会泄露他人会话 ID 存在性；统一返回 `404` 更安全且实现更简 |
| `bcrypt`（限 72 字节）+ `token_version` 即时吊销 + 实时 DB 角色 + 跨用户 `404`（采纳） | 零外部依赖实现即刻吊销与权限同步、简洁稳健 | 每次请求多一次 <1ms 主键查表，完全可接受 |

## Open Questions

- 无阻塞性未决问题（已吸收首轮 Review 的 `token_version`、DB 实时角色、防时序侧信道、72 字节上限、`429` 契约与用户删除外键规则）。
