# RFC NNN: <标题>

- **Status:** Proposed <!-- Proposed | Accepted | Implemented | Rejected | Superseded -->
- **Date:** YYYY-MM-DD
- **Related Specs:** <!-- 落地后补充，如 `[Spec 002](../specs/002-xxx.md)`；尚未创建写 TBD -->
- **Affected areas:** <!-- 受影响的目录/模块，如 `dal`, `service/xxx`, `handler/xxx`, `docs/specs`, `conformance` -->

## Summary

<!-- 2-4 句话概括：这个方案要解决什么、核心机制是什么、最终用户/调用方获得什么能力。 -->

## Problem Statement

<!-- 当前系统缺少什么、现有做法的痛点或限制是什么（尽量用具体场景或数据说明）。 -->

## Goals

1.
2.

## Non-Goals

<!-- 明确写出本 RFC 刻意不解决的内容，防止范围蔓延。 -->

-
-

## Guarantees（硬不变量）

<!-- 在写具体接口之前，先锁定系统无论在任何异常下都必须守住的底线，用稳定编号 G1、G2… 标记；落地时承接到 Spec 的 Invariants / Behavior。 -->

- **G1.** <例如：同一资源并发写时绝不静默覆盖，必须通过版本号/乐观锁或分布式锁串行化>
- **G2.** <例如：任何密钥/Token 绝不落盘到明文快照、日志或错误响应中>

## Design

### Terms（关键术语）

<!-- 统一名词定义，避免后续 Spec 和代码里同一个词有歧义。 -->

- **<术语 A>**：定义。

### Core Model & Flow

<!-- 核心数据模型、表结构草案、协议/接口草案；涉及状态机或跨组件交互时画 Mermaid 图。 -->

```mermaid
flowchart LR
    A["输入"] --> B["核心处理"]
```

### Slicing Plan（增量切片计划）

<!-- 复杂特性拆成可独立验证的小 PR 切片：每个切片对应一次 Spec 更新 + 黑盒 Conformance 测试 + 实现。 -->

1. **Slice 1**：<最小闭环能力>
2. **Slice 2**：<扩展能力>

## Failure Behavior（失败、中断与并发边界）

<!-- 提前穷举坏情况：这是防止后续 Spec 漏边界的关键章节。 -->

- **入参/静态非法**：哪些必须在保存/发布/请求入口直接拒绝（400）？
- **并发与竞态**：重复提交、并发更新、多副本/多 Worker 同时抢占时怎么表现？
- **超时与取消**：上游超时或主动取消时，进行中的外部调用/子进程如何中止？
- **崩溃与重启恢复**：进程在中途崩掉后，滞留状态和临时资源（文件/锁/数据库记录）如何清理或恢复？
- **部分失败与回滚**：多步写操作中途失败是否原子回滚或具备幂等重试？

## Performance

<!-- 估算负载与瓶颈：高频路径的 DB 查询、索引/cursor 分页、内存上限、轮询/心跳频率、存储增长。 -->

## Compatibility & Rollout

<!-- 如实说明影响与取舍：存量数据/旧版本能否读取新数据、是否需要一次性迁移、降级是否安全、跨版本组件（如 Server/Worker）能否互通；不保留 Spec 未定义的隐式兼容兜底。 -->

## Security

<!-- 鉴权与权限校验、路径穿越/注入防护、密钥存储与脱敏边界、审计日志。 -->

## Alternatives Considered

| 方案 | 优点 | 缺点 / 未采纳原因 |
|---|---|---|
| 方案 A | | |
| 方案 B | | |

## Open Questions

<!-- 尚未拍板的问题；RFC 转为 Accepted 并落 Spec 前，必须全部得出结论或显式移入 Non-Goals。 -->

1.
