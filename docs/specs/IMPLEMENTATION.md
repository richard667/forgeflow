# Spec Implementation Guide

## 什么时候需要 spec

外部能观察到的行为：CLI 参数 / 退出码 / 输出、API 字段 / 状态码、配置字段语义、
文件格式 / 目录布局 / 持久化数据、状态机的状态转移和生命周期。

纯内部重构、日志措辞、实现细节、不改变可观察行为的性能优化——不需要 spec。

## 目录与命名

```
docs/specs/
  README.md              # 索引表：编号 | 标题 | 状态
  IMPLEMENTATION.md      # 本文件
  NNN-slug.md

conformance/
  specNNN_slug/
    <test file>
    testdata/
```

- 编号三位 `NNN-slug.md`，只增不改。
- slug 用小写字母、数字、连字符；conformance 目录把连字符换成下划线。
- spec 与 conformance 目录一一对应；例外只有两种：

  - **测试在别处**：spec 的 `## Conformance` 写明测试的实际路径，自己的目录可以缺。
  - **还没有测试**：`Status` 写 `Not implemented`，`## Conformance` 写 `none yet`。

  其余情况报错。CI 映射校验要放行这两种例外，并校验 `## Conformance` 里的路径真实存在。

## spec 模板

```markdown
# Spec: <标题>

## Status
Implemented | Partially implemented | Not implemented

## Scope
本 spec 定义什么；明确列出**不定义**什么。

## Goal
为什么需要这个行为。

## Behavior
可观察的行为契约，每条用稳定编号 B1、B2…

## Errors
非法输入、运行时失败、超时、中止、清理，每条用稳定编号 E1、E2…

## Examples
最小可运行样例，能直接当黑盒测试的输入。

## Conformance（可选）
指向 `conformance/specNNN_slug/` 的测试文件。

## Related Specs
- 相关 spec 链接
```

规则：只写可观察行为，不写实现说明；写清楚不定义什么。

## 条目编号与覆盖追踪

- `Behavior` 和 `Errors` 的每一条用稳定编号：`B1`、`B2`… 和 `E1`、`E2`…，发布后不再改。
- conformance 用例要能看出对应哪一条：测试名带编号（`TestSpec012_B3_…`），
  或表驱动里加一列 `spec: B3`。
- CI 先做最简单的检查：每个编号至少被引用一次；反过来引用的编号必须存在。

## 五种场景的流程

### 新功能

1. 判定是否需要 spec
2. 写 spec → `Status: Not implemented`
3. 写 conformance → 确认是红的
4. 实现
5. 补单元测试
6. 改 spec Status → Implemented / Partially implemented
7. 本地验证：格式化 → lint → 包测试 → conformance
8. 提 PR

### bug fix

1. **先写一个会失败的回归测试**，确认它失败
2. 找 spec 归属：搜 `docs/specs/` 关键词 / 看失败测试包名 / 看代码注释
3. 三种情况：

| 情况 | 做法 |
|---|---|
| spec 定义了、实现偏离 | 改实现，补/改 conformance 用例 |
| spec 有歧义或写错 | **先改 spec**，再改行为 |
| spec 完全没提 | 见硬规则 |

4. 验证

### 行为变更

先改 spec → 再改 conformance（先红）→ 再改实现 → PR 写 `Compatibility` 段。

### 重构

不改可观察行为 → 不改 spec；跑 conformance 证明行为没变。

### 文档 / 示例

不强制跑测试；改了示例配置要校验。

## 硬规则

1. **行为与 spec 冲突时，spec 赢。**
2. **改行为之前先改 spec。**
3. **spec 可以领先实现**；部分实现必须在 `Status` 写清覆盖了什么，并补黑盒测试。
4. **声明符合 spec 的改动，必须同批提交对应的黑盒测试。**
5. **被替换的旧测试 / 旧代码要删**，不保留「验证已移除行为」的测试。
6. **不在代码里动态生成 fixture。**
7. **现有行为没被 spec 定义 → 不要为了兼容而保留**（但已上线的 API 与 DB schema 灰度兼容优先：废弃须先在 spec 标记废弃，经灰度过渡期后再删除）。
8. **实现中发现需要但没规定 → 不要默默不实现，去问或去改 spec。**
9. **故意不支持 → 在 spec 里写明白。**

## Status 怎么升级

- `Not implemented` → `Partially implemented` → `Implemented`，只升不降。
- 状态只有一处真相：`docs/specs/README.md` 的索引表由脚本从每份 spec 的
  `## Status` 生成，或反过来；不要两处手改。CI 校验两者一致。
- `Partially implemented` 必须写清覆盖了哪些行为、还没覆盖哪些。
- `Implemented` 的含义：`Behavior` 和 `Errors` 的每一条编号都有对应的 conformance 用例。
- 覆盖范围有限时可以带限定，如 `Implemented for local commands`。

## spec 的粒度

一份 spec = 一个**可以独立变更的契约面**。

合并成一份：

- 几个命令共享同一套错误模型、输出约定或存储格式
- 拆开后每份都在重复同样的「不定义」和交叉引用

拆成多份：

- 各自有独立的语义、独立的生命周期、可能被不同人/不同时间改
- 拆开后每份仍然能讲清自己的 Behavior 和 Errors

小项目不必按命令拆——一个 4 个命令的 CLI，1 份「命令契约」+ 1 份「存储格式」
通常就够了。
