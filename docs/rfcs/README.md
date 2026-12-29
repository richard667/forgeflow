# RFCs（架构与复杂特性设计提案）

> RFC 负责把**“为什么要做、选哪个方案、核心不变量和失败风险是什么、还有哪些未决问题”**在写代码前盘清楚。

## RFC 与 Spec 的分工（不要混淆）

| 维度 | RFC（`docs/rfcs/`） | Spec（`docs/specs/`） |
|---|---|---|
| 阶段 | **阶段 0：设计探索与拍板** | **阶段 1–2：正式行为契约与黑盒验收** |
| 回答什么 | Why / Tradeoffs / 架构不变量 / 失败模式 / 备选方案 | What：精确的外部可观察行为、校验规则与错误码 |
| 生命周期 | 提案 → 评审拍板 → 落成 Spec 后即**归档为历史设计记录** | **活文档，外部行为的唯一真相源**，随每次行为改动/修 bug 持续更新 |
| 冲突处理 | 若历史 RFC 与后续演进的 Spec 冲突，**以 Spec 为准**，不回头反复维护旧 RFC | 行为与 Spec 冲突时，**Spec 赢** |

## 什么时候需要写 RFC

满足以下**任一条件**时，先写 RFC 再写 Spec：
- 涉及跨多个领域/服务/组件边界（如 Server ↔ Worker 协议、异步队列、事件流）。
- 引入新的状态机、并发锁/租约、持久化核心表或文件存储布局。
- 存在多种可行设计方案，需要明确取舍理由（`Alternatives Considered`）。
- 破坏性变更、高风险安全边界或跨版本数据/协议变更。

**可以跳过 RFC 直接写 Spec 的场景**：
- 单一资源的常规 CRUD 接口。
- 边界清晰、无跨组件协议变化的小型能力或局部校验收紧。

## 需求改动时怎么处理（RFC 与 Spec 的对应关系）

| 需求改动类型 | RFC 怎么做 | Spec 怎么做 |
|---|---|---|
| **常规/局部改动**（增删字段、调校验、改错误码、修 bug） | **不新建、不改旧 RFC**（直接跳过） | **原地修改**归属 `docs/specs/NNN-slug.md` |
| **RFC 尚未落完（`Proposed` / `Accepted`）期间微调** | **原地修改当前 RFC**，不递增开新号 | 同步更新对应的 1 份或多份 `docs/specs/*.md` |
| **已落地功能做架构大改 / 推翻旧设计** | **递增新建新 RFC**（如 `005-xxx.md`），旧 RFC 标 `Superseded by RFC 005`（叠加能力标 `Builds on`） | 新 RFC `Accepted` 后，**原地修改受影响的既有 Spec**；仅在出现全新独立契约面时才递增建新 Spec |

> **多对多原则**：RFC 与 Spec 不是 1:1 对应——常见 0 份 RFC 对应 1 份 Spec，也常见 1 份大 RFC 同时修改多份已有 Spec。**严禁**为同一模块的多次需求变更拆分 `v1`/`v2` 重复 Spec；Spec 永远只保留当下生效的唯一真相。

## 目录、命名与状态

```text
docs/rfcs/
  README.md          # 本文件（规则与索引）
  TEMPLATE.md        # RFC 标准模板
  001-xxx.md         # 按三位编号递增（编号只增不复用、不重排）
```

状态枚举：
- `Proposed`：提案中，正在评审或仍有 `Open Questions`。
- `Accepted`：设计已拍板（所有阻塞性 `Open Questions` 已解决或明确移入 `Non-Goals`），可拆分为切片落 `docs/specs/` 并开始实现。
- `Implemented`：对应 Spec 与核心实现均已落地。
- `Rejected` / `Superseded`：未采纳或已被更新的 RFC 替代（注明替代链接）。

> **CI 约定**：仅改动 `docs/rfcs/` 的 PR 不触发编译、测试等重检查，鼓励尽早提交 RFC PR 讨论。

## RFC Index

| 编号 | 标题 | 状态 | 关联 Spec |
|---|---|---|---|
| [001](001-project-and-agent-decoupling.md) | Project 仓库抽象、Worker 目录安全边界与 Agent 跨节点解耦 | Implemented（部分由 RFC 005 替代） | [001](../specs/001-workflow-api.md), [004](../specs/004-agent-management.md), [007](../specs/007-project-management.md) |
| [002](002-cli-spec-assistant.md) | 基于 Worker CLI 的仓库级单实例 Spec 需求小助手 | Implemented（部分由 RFC 005 替代） | [005](../specs/005-skill-management.md), [006](../specs/006-ai-assistant.md), [007](../specs/007-project-management.md) |
| [003](003-workflow-simplification-and-git-delivery.md) | Workflow 三节点收敛、线性可写编排、事件流与 Git Worktree 交付闭环 | Implemented（部分由 RFC 005 替代） | [002](../specs/002-workflow-execution.md), [003](../specs/003-ai-dev-workflow.md) |
| [004](004-team-users-and-pagination.md) | 小团队轻量多用户体系与统一页码分页规范 | Implemented（部分由 RFC 005 替代） | [001](../specs/001-workflow-api.md), [002](../specs/002-workflow-execution.md), [006](../specs/006-ai-assistant.md) |
| [005](005-managed-git-repos-and-user-isolation.md) | 托管 Git 仓库、全资源个人隔离与一键 PR/MR 交付闭环 | Accepted | [001](../specs/001-workflow-api.md), [002](../specs/002-workflow-execution.md), [003](../specs/003-ai-dev-workflow.md), [004](../specs/004-agent-management.md), [006](../specs/006-ai-assistant.md), [007](../specs/007-project-management.md) |
