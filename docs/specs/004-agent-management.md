# Spec: 独立 Agent 管理与工作流引用契约

## Status
Implemented

## Scope
本 spec 定义 forgeflow 的独立 Agent 管理模块 HTTP API（`/api/v1/agents`）以及工作流节点（`agent` / `chat`）通过 `with.agent_ref` 复用自定义 Agent（支持同一 Agent 在同一工作流中被多个步骤重复引用）的可观察行为契约。

**不定义**：
- Workflow 模板基础 CRUD 与登录鉴权（见 [001-workflow-api.md](001-workflow-api.md)）。
- 通用 Run/StepRun 状态机与 DAG 调度（见 [002-workflow-execution.md](002-workflow-execution.md)）。
- LLM 底层调用、多轮对话与 Spec Review 打回协议（见 [003-ai-dev-workflow.md](003-ai-dev-workflow.md)）。
- 前端页面布局与视觉样式细节。

## Goal
将可复用的 AI Agent（人设、系统提示词、模型连接与默认输出格式）沉淀为独立管理资产；工作流编排时直接引用自定义 Agent，且允许同一 Agent 或同类步骤在单条工作流中重复使用多次，触发执行时锁定当时 Agent 配置快照确保历史可回溯。

## Behavior
- **B1**: `POST /api/v1/agents`（需 Bearer JWT）创建自定义 Agent，接收合法 JSON 请求体（必填唯一 `key`、非空 `name`、合法 `provider`（`openai_compatible` | `anthropic` | `huggingface`）、非空 `model`、非空 `system_prompt`；可选 `description`、`role_type` 默认 `"agent"` 支持 `agent` | `chat` | `both`、`base_url`、`api_key_env` 仅允许环境变量名、`temperature`、`max_tokens`、`default_output_format` 默认 `"text"` 支持 `text` | `json`），返回 HTTP `201` 及完整 Agent DTO。
- **B2**: `GET /api/v1/agents`（需 Bearer JWT）支持可选 `keyword` 与 `role_type` 过滤，按 `(created_at DESC, id DESC)` 一次性返回全部匹配 Agent 记录 `items`（空结果必须为 `[]` 而非 `null`）与 `total`。
- **B3**: `GET /api/v1/agents/:id` 与 `PUT /api/v1/agents/:id`（需 Bearer JWT）按 ID 查询或更新自定义 Agent，返回 HTTP `200` 及完整 Agent DTO；`DELETE /api/v1/agents/:id`（需 Bearer JWT）删除指定 Agent，返回 HTTP `200`。
- **B4**: 工作流中 `type = "agent"` 与 `type = "chat"` 节点支持在 `with` 中声明 `agent_ref`（引用已存在的 `agents.key`）：
  - 当声明 `agent_ref` 时，`with.model_ref` 与 `with.system_prompt` 可省略，自动继承所引用 Agent 的模型连接、`system_prompt` 与 `default_output_format`（若节点自身同时显式声明 `system_prompt` / `output_format` / `model_ref`，则节点级配置优先覆盖）。
  - 同一自定义 Agent 及同类/同名步骤允许在同一条工作流中被重复使用多次（各步骤拥有各自独立的 `key`、`depends_on` 与执行上下文）。
- **B5**: 将模板发布为 `active` 或触发 Run 时，校验所有 `with.agent_ref` 指向的 Agent 均已存在；触发 Run 时将引用的 Agent 配置物化锁定进本次 Run 的定义快照，后续修改或删除该 Agent 不影响已创建的执行实例。

## Errors
- **E1**: 调用 `/api/v1/agents*` 未携带或携带无效 Bearer JWT 时，返回 HTTP `401` 及业务错误码 `100401`。
- **E2**: 创建/更新 Agent 缺失必填字段、包含非法 `provider`/`role_type`/`default_output_format`/`api_key_env` 或出现明文 `api_key` 字段时，返回 HTTP `400` 及业务错误码 `100400`。
- **E3**: 查询、更新或删除不存在的 Agent ID 返回 HTTP `404`（`100404`）；创建重复 `key` 的 Agent 返回 HTTP `409`（`100409`）。
- **E4**: 发布为 `active` 或触发 Run 时，若步骤声明的 `with.agent_ref` 对应的 Agent 不存在，拒绝操作并返回 HTTP `400`（`100400`）。

## Examples
创建自定义 Agent 请求：
```json
{
  "key": "spec-reviewer",
  "name": "Spec 评审专家",
  "description": "负责检查需求 Spec 完整性与可测试性",
  "role_type": "agent",
  "provider": "anthropic",
  "model": "claude-sonnet-4-20250514",
  "api_key_env": "ANTHROPIC_API_KEY",
  "system_prompt": "你是资深 Spec Reviewer，返回 JSON 评审结论。",
  "default_output_format": "json"
}
```

## Conformance
- [agent_management_test.go](../../conformance/spec004_agent_management/agent_management_test.go)

## Related Specs
- [001-workflow-api.md](001-workflow-api.md)
- [002-workflow-execution.md](002-workflow-execution.md)
- [003-ai-dev-workflow.md](003-ai-dev-workflow.md)
