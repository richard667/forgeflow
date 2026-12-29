## Summary

<!-- 问题是什么、为什么重要（2-3 句） -->

## Changes

<!-- 列出改了哪些东西；若涉及用户可见行为，给出 before / after（API 字段、状态码、CLI 输出、配置等） -->
-

## Core change

<!-- 决定新行为的核心机制（2-4 句）+ 关键代码（≤30 行，带文件路径与行号） -->

## Testing

<!-- 什么证明本次改动有效；Bug Fix 必须写出「哪个测试在修复前是失败的」 -->

## Performance

<!-- 不涉及风险写「无风险：<一句理由>」（不要只写 N/A）；涉及分页、轮询、定时器、大字段读写、连接池、心跳/SSE 时写清频率、乘数、停止条件与存储增长 -->

<!--
以下小节仅在适用时保留，不适用请删除：

## Spec & RFC
- 关联 RFC：`docs/rfcs/NNN-slug.md`（如有）
- 关联 Spec：`docs/specs/NNN-slug.md`（列出新增/修改的 B*/E* 条目；纯内部重构请写「不涉及外部可观察行为变更」）

## Compatibility
（涉及持久化数据、API、CLI、YAML/配置时必填）
- 旧版本能否读取新数据 / 是否需要迁移 / 能否安全降级
- 跨版本组件（如 Server 与 Worker）能否互通（Spec 未定义的旧行为直接删除不兜底）

## Review guide
（diff > 300 行，或改动状态机转移、跨组件流程、锁/租约/事件顺序时必填）
- 哪些文件是机械改动或生成物，哪些决策需要评审者重点判断
- 仅画改动部分的 Mermaid 状态图/流程图（约 10 个节点内），并保留文字说明

## Security
（涉及鉴权、权限、路径边界、密钥/日志脱敏时必填）

## Out of scope
（刻意留给后续 PR 的内容）

## Agent
（可选：参与本次改动的 Agent 工具与模型）
-->

## Checklist

- [ ] 遵循 [AGENTS.md](../AGENTS.md) 的分层与编码红线（`handler -> service -> dal`、错误只 wrap 边界打日志、无裸 `go func()`）
- [ ] 涉及外部可观察行为（含 Bug Fix / Review 收紧的边界）已先更新 `docs/specs/`，未仅挂旧 `B*/E*` 编号绕过更新
- [ ] 对应 `conformance/` 黑盒测试与静态 `testdata/` 已同步补充并通过
- [ ] 被替换/移除的旧代码与旧测试已直接删除，未留 Spec 外的隐式兼容兜底
- [ ] 生成物（`dal/gen/`、`docs/specs/README.md`）已通过 `make gen` 刷新，无手改
- [ ] 本地已通过 `make fmt && make check && make test`
