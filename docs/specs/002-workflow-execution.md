# Spec: 研发流程执行实例与状态机编排

## Status
Not implemented

## Scope
本 spec 定义基于已发布（`active`）Workflow 模板触发执行实例（Run）、DAG 节点（StepRun）调度、人工审批门禁与取消/重试的可观察行为契约。

**不定义**：
- Workflow 模板本身的定义与 CRUD（见 [001-workflow-api.md](001-workflow-api.md)）。
- 外部 CI/CD 执行器的底层协议适配细节。

## Goal
提供可追踪、可审批、可回溯的研发生产流程执行引擎，确保每个阶段状态转移严格受控且幂等。

## Behavior
- **B1**: `POST /api/v1/workflows/:id/runs` 对 `active` 状态的模板创建执行实例，初始状态为 `pending`，锁定当前 `workflow_version` 快照，返回 HTTP `201`。
- **B2**: 执行实例状态机严格遵循 `pending -> running -> (waiting_approval -> running)* -> succeeded | failed | cancelled`，终态不可逆转。
- **B3**: 遇到 `type = approval` 节点时，实例挂起进入 `waiting_approval`；调用 `POST /api/v1/runs/:id/steps/:step_key/approve` 后继续调度下游依赖节点。
- **B4**: `POST /api/v1/runs/:id/cancel` 可取消处于 `pending`、`running` 或 `waiting_approval` 的执行实例，未完成节点转为 `cancelled`。

## Errors
- **E1**: 尝试触发 `draft` 或 `archived` 状态的 Workflow 模板时，返回 HTTP `400` 及业务错误码 `100400`。
- **E2**: 对终态（`succeeded`/`failed`/`cancelled`）实例执行审批或取消时，返回 HTTP `409` 及业务错误码 `100409`。
- **E3**: 非法 DAG（存在环依赖或引用不存在的 `depends_on` 节点）在触发时拒绝执行并返回 HTTP `400`。

## Examples
触发研发发布流程示例：
```json
{
  "trigger_type": "manual",
  "params": {
    "git_ref": "release/v1.2.0",
    "env": "prod"
  }
}
```

## Conformance
none yet

## Related Specs
- [001-workflow-api.md](001-workflow-api.md)
