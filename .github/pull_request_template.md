## Summary
问题是什么、为什么重要（2-3 句）。

## Changes
改了哪些东西；用户可见行为 before / after。

## Core change
决定新行为的机制（2-4 句）+ 关键代码（≤30 行，带文件行号）。

## Testing
什么证明它有效；bug fix 要说出「哪个测试在修之前是失败的」。

## Compatibility
（涉及持久化数据 / API / YAML 配置时才写：旧版本能否读取新数据、能否降级、灰度过渡期方案）

## Performance
（不涉及则写 `N/A`；涉及分页查询、调度频率、持久化字段、连接池时写风险）
