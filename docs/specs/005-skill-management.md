# Spec: Skill 管理库（SKILL.md 标准）契约

## Status
Implemented

## Scope
本 spec 定义 forgeflow 平台统一托管的 Skill 管理模块 HTTP API（`/api/v1/skills`），遵循 `SKILL.md` 目录规范（包含主指令正文与可选附属文本文件，如 `scripts/`、`references/`），供独立 CLI Agent 与 AI 小助手多对多绑定复用。

**不定义**：
- Worker 节点与独立 CLI Agent 的注册与发现契约（见 [004-agent-management.md](004-agent-management.md)）。
- AI 小助手的配置与独立聊天契约（见 [006-ai-assistant.md](006-ai-assistant.md)）。
- 执行期 Worker 将 Skill 物化到工作区目录的具体运行调度（见 [002-workflow-execution.md](002-workflow-execution.md) 与 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。

## Goal
将可复用的研发技能（`SKILL.md` 与附属脚本/参考文档）沉淀为平台一等资产，支持统一维护、导入编辑，并被多个 CLI Agent 和 AI 小助手复用。

## Behavior
- **B1**: `POST /api/v1/skills`（需 Bearer JWT）创建 Skill，接收合法 JSON 请求体：必填非空 `name`、非空 `content`（`SKILL.md` 正文）；`key` 为可选字段（留空时由服务端自动生成全局唯一随机 key，如 `skill-xxxxxxxxxxxx`；显式传入时仅允许字母、数字、`-`、`_`，禁止路径分隔符）；可选 `description` 与 `files` 数组（每项为 `{ "path": "<相对路径>", "content": "<文本内容>" }`，路径必须为规范相对路径且禁止包含 `..`、绝对路径、重复路径或文件/目录路径树冲突如同时存在 `a` 与 `a/b`），返回 HTTP `201` 及完整 Skill DTO（含 `id`、`key`、`name`、`description`、`content`、`files`、`created_at`、`updated_at`）。
- **B2**: `GET /api/v1/skills`（需 Bearer JWT）支持可选 `keyword`（按 `key`、`name`、`description` 模糊匹配）过滤，按 `(created_at DESC, id DESC)` 一次性返回全部匹配 Skill 列表 `items`（空结果必须为 `[]` 而非 `null`）与 `total`。
- **B3**: `GET /api/v1/skills/:id` 与 `PUT /api/v1/skills/:id`（需 Bearer JWT）按 ID 查询或更新 Skill 的 `name`、`description`、`content` 与 `files`（更新时对 `files` 同样校验路径安全与无路径树冲突），返回 HTTP `200` 及完整 Skill DTO。
- **B4**: `DELETE /api/v1/skills/:id`（需 Bearer JWT）删除指定 Skill 并自动解除其与所有 CLI Agent 及 AI 小助手的关联关系，返回 HTTP `200`。

## Errors

### 校验与入参错误（Validation）
- **E2**: 创建/更新 Skill 缺失必填字段、`key` 格式非法、或 `files` 包含绝对路径/`..` 路径穿越/空路径/重复路径/文件与目录路径树冲突时，返回 HTTP `400` 及业务错误码 `100400`。

### 运行时、状态与并发错误（Runtime）
- **E1**: 调用 `/api/v1/skills*` 未携带或携带无效 Bearer JWT 时，返回 HTTP `401` 及业务错误码 `100401`。
- **E3**: 查询、更新或删除不存在的 Skill ID 返回 HTTP `404`（`100404`）；创建重复 `key` 的 Skill 返回 HTTP `409`（`100409`）。

### 明确不支持 / Must Not
- 禁止 `key` 包含路径分隔符或逃逸字符；禁止 `files` 出现会导致落盘失败的文件/目录同名路径树冲突。
- 空列表或空 `files` 不得序列化为 `null`。

## Examples
创建标准 Skill 请求：
```json
{
  "key": "go-code-review",
  "name": "Go 代码评审规范",
  "description": "检查 Go 并发安全、错误处理与分层约束",
  "content": "---\nname: go-code-review\ndescription: Go 代码评审规范\n---\n\n# 评审要点\n1. 检查 error 处理与 context 透传。\n2. 严禁 handler 直连 dal。",
  "files": [
    {
      "path": "references/checklist.md",
      "content": "- go vet 零告警\n- 无竞态条件"
    }
  ]
}
```

## Conformance
- [skill_management_test.go](../../conformance/spec005_skill_management/skill_management_test.go)

## Related Docs
- Related Specs:
  - [004-agent-management.md](004-agent-management.md)
  - [006-ai-assistant.md](006-ai-assistant.md)
