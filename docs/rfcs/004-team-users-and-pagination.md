# RFC 004: 小团队轻量多用户体系与统一页码分页规范

- **Status:** Proposed
- **Date:** 2026-12-29
- **Related Specs:** [Spec 001](../specs/001-workflow-api.md), [Spec 002](../specs/002-workflow-execution.md), [Spec 006](../specs/006-ai-assistant.md)
- **Affected areas:** `consts/errcode`, `dal`, `middleware`, `service/user`, `service/workflow`, `service/run`, `service/assistant`, `handler/*`, `web/`, `docs/specs`, `conformance`

## Summary

针对 **≤10 人研发团队**的实际协作场景，本提案引入**极简多用户体系**（仅 `admin` / `member` 两级角色，无复杂 RBAC），用于隔离团队成员各自的需求小助手会话并记录 Run 触发人、Approval 审批人与 Git 操作人归属；同时将平台列表接口的查询风格统一为两档：**低频资产列表全量返回、持续增长的流水列表（Workflows / Runs）统一采用直观的 `page` + `page_size` + `total` 服务端页码分页**。

## Problem Statement

1. **单一 `admin` 账号无法支撑小团队协作**：多人共用一个账号时，每个人的需求小助手聊天记录混在一起，且 Run 历史和人工审批记录里无法分辨是谁触发、谁审批的。
2. **列表分页风格割裂**：目前 `GET /api/v1/workflows` 使用 keyset cursor 分页，`GET /api/v1/runs` 硬截断 1000 条全量返回（超过 1000 条后前端翻页会丢历史数据），其余资产列表又走无分页全量返回，前后端口径不统一。

## Goals

1. 落地轻量 `users` 表与成员管理 API（`/api/v1/users*`），支持 `admin` 添加/禁用/删除团队成员、重置密码，支持成员自助修改密码。
2. 建立清晰的最小权限边界（仅 `admin` 与 `member` 两级，新增标准 `403` / `100403` 权限拒绝错误码），既保障基础治理又避免复杂权限系统拖累开发。
3. 在 `assistant_sessions`、`runs`、`step_approvals` 中准确记录真实操作人 `user_id` / `username`。
4. 统一平台列表接口规范：`GET /api/v1/workflows` 与 `GET /api/v1/runs` 统一为 `page`（从 1 起）+ `page_size`（默认 20，最大 100）+ `total`（真实总数）；资产表（Workers / Projects / Skills / Agents / Users）保持全量返回 + `total`。

## Non-Goals

- 不做 SSO / OAuth / LDAP / 组织部门树 / 细粒度项目级 ACL（≤10 人信任团队共享项目、Skill、Agent 与 Workflow 资产即可）。
- 不做开放自助注册（账号仅由 `admin` 创建，防止未授权外部人员注册）。
- 不保留 `GET /api/v1/workflows` 的旧 keyset `cursor` / `next_cursor` 分页字段。

## Guarantees（硬不变量）

- **G1.** 密码在数据库中仅以强抗暴力哈希（`bcrypt` 或 `argon2id`）存储，严禁明文落盘或在任何响应/日志中出现。
- **G2.** 任意时刻系统中至少保留 1 名未禁用的 `admin` 账号：禁止降级、禁用或删除最后一个活跃管理员（返回 `409`）。
- **G3.** 账号被设为 `disabled = true` 后，登录立即失败（`401`），且其既有未过期 JWT 在后续任意受保护 API 请求中立即失效（`401`）。
- **G4.** 鉴权（`401`）与权限（`403`）语义严格分离：未登录/无效 Token/已禁用账号返回 `401`（`100401`）；已登录但缺少 `admin` 权限或越权访问他人私密资源（如他人小助手会话）返回 `403`（`100403`）。
- **G5.** 页码分页接口返回一致的分页元信息 `{ "items": [], "total": <int>, "page": <int>, "page_size": <int> }`，空结果一律返回 `[]` 而非 `null`，且按稳定主键次序 `(created_at DESC, id DESC)` 排序确保翻页不重复不遗漏。

## Design

### Terms（关键术语）

- **Role（角色）**：仅两个枚举值：`admin`（团队管理员）与 `member`（团队成员）。
- **Seed Admin（初始管理员）**：服务启动时若 `users` 表为空，依据配置/环境变量自动创建的首个 `admin` 账号（非 `prod` 环境默认 `admin`/`admin123`；`prod` 环境强制要求显式配置强密码）。

### Core Model & Flow

1. **权限矩阵（极简两级）**：

| 能力范围 | `admin` | `member` |
|---|---|---|
| 成员管理（`/api/v1/users*` 增删改/重置密码） | 允许 | 拒绝（`403`） |
| Worker 运维（生成接入 Token / 吊销 / 删除） | 允许 | 拒绝（`403`），可只读查看列表 |
| 单例 Spec 小助手全局配置（`PUT /api/v1/assistant`） | 允许 | 拒绝（`403`），可只读查看配置 |
| 个人改密码（`PUT /api/v1/auth/password`）与个人小助手会话 | 仅限本人 | 仅限本人（跨用户 `403`） |
| Projects / Skills / Agents / Workflows / Runs / Approval / Git 收口 | 允许 | 允许（全部记录操作人归属） |

2. **数据库与 JWT 变更**：
   - 新增 `users` 表：`id`, `username` (UNIQUE, 2–32 位字母数字及 `-`/`_`/`.`), `display_name`, `password_hash`, `role` (`'admin'` | `'member'`), `disabled` (BOOL DEFAULT false), `created_at`, `updated_at`。
   - JWT（严格 `HS256` + 必填 `exp`）载荷包含 `sub`（user ID 字符串）、`username`、`role`、`iss`、`exp`；认证中间件验签后查库确认用户存在且 `!disabled`（单副本 ≤10 人场景，毫秒级查询换取立即吊销安全性），并将完整 `AuthUser{ID, Username, Role}` 写入请求 `context`。
   - `GET /api/v1/auth/me` 返回 `{ "id", "username", "display_name", "role" }`。
   - 团队成员接口：
     - `POST /api/v1/users`（admin）：创建成员（`username`, `display_name`, `password`, `role`）。
     - `GET /api/v1/users`（admin）：返回全量成员列表 `items`（绝不含 `password_hash`）与 `total`。
     - `PUT /api/v1/users/:id`（admin）：更新 `display_name`、`role`、`disabled` 或重置 `password`。
     - `DELETE /api/v1/users/:id`（admin）：删除指定成员（不可删除自己或最后一名活跃管理员）。
     - `PUT /api/v1/auth/password`（已登录本人）：校验 `old_password` 后修改自身 `new_password`。

3. **统一分页契约**：
   - `GET /api/v1/workflows` 与 `GET /api/v1/runs` 接收可选查询参数：
     - `page`（正整数，默认 `1`）
     - `page_size`（正整数，默认 `20`，允许范围 `1..100`；超出范围或非正整数返回 `400`）
   - 统一响应 `data` 结构：`{ "items": [...], "total": <int64>, "page": <int>, "page_size": <int> }`。
   - 其余资产列表（`workers`、`projects`、`skills`、`agents`、`users`、`assistant/sessions`）维持全量返回 `{ "items": [...], "total": <int> }`。

### Slicing Plan（增量切片计划）

1. **Slice 1（错误码 `403` + `users` 表 + 启动 Seed + 认证中间件升级）**：落地 `users` 迁移、密码哈希、登录/改密/成员管理 API 与中间件活跃用户校验。
2. **Slice 2（操作人溯源与会话归属）**：在 `assistant_sessions` 接入 `owner_user_id` 强隔离，在 `runs` / `approval` / Git 操作中记录真实 `username`/`user_id`。
3. **Slice 3（统一 `page`/`page_size` 分页）**：将 `GET /api/v1/workflows` 与 `GET /api/v1/runs` 切为服务端页码分页并更新前端表格分页组件。

## Failure Behavior（失败、中断与并发边界）

- **入参/静态非法（400）**：`username` 格式不合法、`password` 过短（< 8 字符）、非法 `role`、改密码时 `old_password` 错误、`page <= 0` 或 `page_size` 不在 `1..100`。
- **鉴权与权限（401 / 403）**：账号密码错误或账号已 `disabled` 返回 `401`；`member` 调用管理员接口或访问其他成员的小助手会话返回 `403`（`100403`）。
- **并发与竞态（409）**：创建重复 `username` 返回 `409`；并发降级/禁用/删除最后一名活跃管理员通过数据库事务锁校验并拒绝（`409`）；管理员尝试删除自己返回 `409`。

## Performance

- `users` 表规模 ≤10~20 行，认证中间件按主键单行查询耗时 < 1ms；`workflows` 与 `runs` 采用 `OFFSET/LIMIT` 分页在日均百级、总计万级记录规模下配合 `(created_at DESC, id DESC)` 索引可轻松保持 < 10ms 响应。

## Compatibility & Rollout

- **破坏性变更（已确认）**：移除 `GET /api/v1/workflows` 的 `cursor`/`next_cursor` 字段与 `GET /api/v1/runs` 的旧 `limit` 全量参数，统一切换为 `page` + `page_size`；前端登录页与顶栏同步适配用户角色显示与成员管理弹窗。
- 密码哈希优先使用 `golang.org/x/crypto/bcrypt`（需在实现前按仓库规范确认 `go.mod` 新增 `golang.org/x/crypto` 依赖）。

## Security

- 登录接口继续受全局及登录专项限流保护；登录失败统一返回模糊错误信息，不区分“用户不存在”还是“密码错误”。
- 初始 `prod` 环境拒绝默认弱密码 `admin123`，启动期强校验 `FORGEFLOW_ADMIN_PASSWORD` 长度 >= 8。
- 成员管理所有写操作记录结构化审计日志（操作人、目标用户、动作，绝不记录密码）。

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 维持单一静态 `admin` 账号 | 零开发成本 | ≤10 人团队共用时小助手聊天记录互相混杂，Run 与审批无法追溯到人 |
| 引入完整项目级 RBAC + 组织架构 | 适配百人以上大团队 | 过度设计，大幅拖慢小团队开发与日常使用体验 |
| 轻量 `admin`/`member` 两级用户 + 统一 `page`/`page_size`（采纳） | 精准匹配 ≤10 人团队协作诉求，简单安全无冗余 | 若未来扩展到百人以上需补项目级权限，可在表结构上平滑演进 |

## Open Questions

- 无阻塞性未决问题（已拍板：本轮同步纳入轻量多用户与统一页码分页；注：实现密码哈希时将使用 `golang.org/x/crypto/bcrypt`，落码前确认 `go.mod` 引入）。
