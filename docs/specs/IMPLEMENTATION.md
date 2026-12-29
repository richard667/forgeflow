# Spec Implementation Guide

> **核心不变量：Spec 是外部可观察行为的唯一真相源，Conformance 是它的黑盒证明。Spec 不能落后于行为。**

## 1. 什么时候需要 Spec（以及何时先写 RFC）

**需要 Spec**：任何外部能观察到的行为——
- HTTP API 路径、请求/响应字段、状态码、业务错误码、分页/排序规则
- CLI 参数、退出码、stdout / stderr
- 配置文件 / YAML / JSON 定义字段语义与校验时机
- 文件格式、目录布局、持久化数据契约
- 状态机的状态转移、并发规则与生命周期副作用

**不需要 Spec**：纯内部重构、日志措辞、代码分层调整、不改变外部可观察行为的性能优化。
判断标准：**外部能观察到 → 写 Spec；只有内部代码能观察到 → 不写 Spec。**

**与 RFC 的衔接**：跨模块、引入新状态机/并发锁/核心存储或存在方案权衡的复杂特性，**先在 [docs/rfcs/](../rfcs/README.md) 写 RFC 拍板不变量与失败模式**，再按切片落成 Spec；常规单资源接口或局部行为调整直接写 Spec。

---

## 2. 目录、命名与一一对应约束

```text
docs/specs/
  README.md              # 索引表：编号 | 标题 | 状态（脚本生成，禁手改）
  IMPLEMENTATION.md      # 本文件
  NNN-slug.md

conformance/
  harness/               # 共享黑盒测试脚手架（拉起独立进程/端口/测试库/临时目录）
  specNNN_slug/
    <test file>          # 黑盒测试
    testdata/            # 静态 fixture
```

- 编号三位 `NNN-slug.md`，只增不改；slug 使用小写字母、数字、连字符；`conformance` 目录把连字符换成下划线（`specNNN_slug`）。
- 默认 `docs/specs/NNN-slug.md` ↔ `conformance/specNNN_slug/` 严格一一对应，例外只有两种：
  1. **测试在别处**：spec 的 `## Conformance` 写明实际测试路径（如 `conformance/spec003_xxx/yyy_test.go`），自己的目录可以缺。
  2. **还没有测试**：`Status` 写 `Not implemented`，`## Conformance` 写 `none yet`。
- CI 校验脚本（`scripts/check_specs.sh`）必须做双向检查：
  - 每个 `conformance/specNNN_*` 必须有对应 spec；
  - 除上述两种例外，每个 spec 必须有对应 conformance 目录或有效显式路径；
  - 自动校验 `docs/specs/README.md` 与各 spec 标题/状态一致。

---

## 3. Spec 模板

```markdown
# Spec: <标题>

## Status
Not implemented | Partially implemented | Implemented

## Scope
本 spec 定义什么；明确列出**不定义**什么（交叉引用归属 spec）。

## Goal
为什么需要这个行为。

## Terms（可选，有专有概念/状态名词时必填）
- **<术语>**：精确定义。

## Invariants（可选，复杂状态机/并发/安全契约必填，可承接 RFC Guarantees）
- **I1**: <系统在任何条件下都必须成立的底线>

## Behavior
按子主题分小节（`### 一、...`），每条使用稳定编号 `B1`、`B2`…，只描述可观察行为，不写内部实现。
单条尽量聚焦一个独立规则，避免把多个复杂子分支塞进同一条编号。

- **B1**: ...
- **B2**: ...

## Errors
明确区分静态校验错误与运行时错误，每条使用稳定编号 `E1`、`E2`…

### 校验与入参错误（Validation）
- **E1**: ...

### 运行时、状态与并发错误（Runtime）
- **E2**: ...

### 明确不支持 / Must Not
- 明确列出禁止行为、不得静默降级的场景、以及绝不能泄露的信息（如密钥/路径）。

## Examples
最小可运行样例（请求/响应/YAML/CLI），能直接作为黑盒 `testdata/` 输入。

## Conformance
- 指向 `conformance/specNNN_slug/` 的测试文件（尚未实现写 `none yet`）。

## Related Docs
- RFC: [RFC NNN](../rfcs/NNN-slug.md)（如有）
- Related Specs: [NNN-other.md](NNN-other.md)
```

---

## 4. 写初版 Spec 的 5 问穷举 Checklist

写每一份新 Spec（或新切片）前，必须逐项过一遍以下 5 问，避免只写 Happy Path 和泛泛的 400/404：

1. **输入边界**：空值、全空格字符串、超长、非法字符集、未知字段/重复键、路径穿越（绝对路径 / `..` / 符号链接）分别怎么处理？
2. **校验 vs 运行期分离**：哪些错误必须在保存/发布/入参阶段静态拒收（400），哪些延迟到运行期才暴露（超时、依赖不可用 503/504、状态冲突 409）？
3. **并发与幂等**：并发写同一资源（唯一键冲突、乐观锁 `expected_version` 409）、重复提交、重试是否幂等？
4. **中断、超时与清理**：超时、取消、或进程中途崩溃重启后，资源/任务处于什么终态？已产生的子进程、锁或临时文件怎么清理或恢复？
5. **显式禁止（Must Not）**：哪些行为刻意不支持（拒绝而非静默忽略/隐式转换）？哪些敏感信息（明文密钥、宿主机路径、Token）绝不能出现在响应、快照或日志中？

---

## 5. 条目编号与覆盖追踪

- `Behavior` 和 `Errors` 的每一条使用稳定编号：`B1`、`B2`… 和 `E1`、`E2`…，发布后编号不再重排或复用；已移除的行为直接从 Spec 删除对应条目与旧测试，不保留“验证已移除行为”的死测试。
- Conformance 用例必须显式关联编号：测试函数名带编号（`TestSpec001_B1_...`）或表驱动中带 `spec: "B1"` 字段。
- `scripts/check_specs.sh` 强制执行双向编号校验：
  - 正向：Spec 中定义的每个 `B*/E*` 编号至少在真实执行的测试函数名或表驱动条目中出现一次；
  - 反向：Conformance 中引用的每个 `B*/E*` 编号必须在对应 Spec 中真实存在；
  - **禁止占位绕过**：禁止使用 `_ = ... spec:`、空注释行等无执行占位符糊弄脚本检查。

---

## 6. Conformance 黑盒测试约定

- 每个 spec 的黑盒测试放在 `conformance/specNNN_slug/`。
- 请求体/配置文件等 fixture 作为**静态文件**放在 `testdata/`；测试代码尽量做“文件名 → 期望结果”的表驱动，**禁止在测试代码里动态拼接复杂配置或 YAML/JSON**。
- 测试通过 `conformance/harness/` 编译并拉起真实二进制/服务进程，使用独立端口、独立临时目录/测试数据库并设置超时；CI 缺少测试依赖（如数据库）时必须**明确失败**，禁止静默 `t.Skip`。
- 单元测试覆盖内部解析、罕见错误分支和难以从黑盒触发的路径，但不替代黑盒 Conformance。

---

## 7. 五种场景的研发流程

### 场景 A：新功能（支持按切片增量推进）
1. 判定是否需要 Spec（以及复杂特性是否需先写 RFC）。
2. 按「5 问穷举 Checklist」写 Spec（先覆盖当前切片）→ `Status: Not implemented`（或增补已有 Spec）。
3. 写黑盒 Conformance 用例与静态 `testdata/` → **确认测试是红的**。
4. 编写实现代码与单元测试。
5. 更新 Spec `Status`（`Partially implemented` 须写清已覆盖与未覆盖范围，全部覆盖后升为 `Implemented`），运行 `make gen` 刷新 `docs/specs/README.md`。
6. 本地验证：`make fmt && make check && make test && make conformance`。
7. 按 PR 模板提 PR。

### 场景 B：Bug Fix（含防绕过纪律）
1. **先写一个会失败的回归测试**，确认它稳定复现。
2. 定位归属 Spec：搜 `docs/specs/README.md`、看失败测试包名 `specNNN_*`、或 `grep -ril "<关键词>" docs/specs/`。
3. 按三种情况处理：

| 情况 | 做法 |
|---|---|
| Spec 已明确定义，实现偏离 | 改实现，补/改 Conformance 回归用例 |
| Spec 有歧义、漏边界或写错 | **先改 Spec（补条款或新增 `B*/E*` 编号）**，再改行为与测试 |
| Spec 完全没提及该外部行为 | 见硬规则 7、8、10（若需保留/收紧该行为，必须先写入 Spec） |

4. **严禁只把新边界测试挂到旧 `B*/E*` 编号下而不更新 Spec 正文**（见硬规则 10）。
5. 本地全量验证并提 PR（PR `Testing` 段注明修之前失败的测试名）。

### 场景 C：行为变更
先改 Spec（直接删除不再保留的旧行为，或显式写明保留的过渡行为与警告规则）→ 改 Conformance（先红，同时删除验证已移除行为的旧测试）→ 改实现（同步删除旧代码，不留兜底）→ PR 必填 `Compatibility` 段说明升降级与跨版本影响。

### 场景 D：纯内部重构
不改外部可观察行为 → 不改 Spec；跑 `conformance` + 单测证明外部行为零变化。

### 场景 E：纯文档 / 示例修改
仅改 `docs/rfcs/` 或说明性文档不强制跑全量测试；若改了 Spec 中的示例配置，须校验示例合法且与 `testdata/` 一致。

---

## 8. 十条硬规则

1. **行为与 Spec 冲突时，Spec 赢。**
2. **改外部行为之前，必须先改 Spec。**
3. **Spec 可以领先实现**；部分实现必须在 `Status` 写清覆盖了哪些切片、尚未覆盖哪些，并为已覆盖部分补齐黑盒测试。
4. **声明符合 Spec 的改动，必须同批提交对应的黑盒 Conformance 测试。**
5. **被替换或移除的旧测试与旧代码必须直接删除**，不保留“验证已移除行为”的死测试，也不把旧兼容逻辑算进测试覆盖率。
6. **不在测试代码里动态拼接复杂 fixture**，使用 `testdata/` 静态文件。
7. **Spec 未定义的旧行为一律不为了兼容而保留**：禁止给旧字段、旧接口、旧语法或旧生命周期写隐式 fallback 或宽适配器（除非归属 Spec 明确要求保留）；未规定的行为必须明确报错拒绝。
8. **实现中发现需要但 Spec 没规定 → 不要默默猜或默默跳过**，先确认决策并补进 Spec。
9. **故意不支持的行为 → 在 Spec 的 `Must Not` / `Errors` 里写明白**，明确报错拒绝而不是静默忽略。
10. **反绕过与增量回写红线**：Bug Fix 或 Code Review 中新增/收紧任何可观察边界（如新参数、新校验规则、新冲突状态码），**禁止只把用例挂在旧 `B*/E*` 编号下而不回写 Spec 正文**；必须同步在 Spec 中落文字契约（新增编号或显式补充该条规则）。

---

## 9. Status 升级与单一真相源

- 状态只升不降：`Not implemented` → `Partially implemented` → `Implemented`（覆盖受限时可加限定，如 `Implemented for local commands`）。
- 状态只有一处真相：每份 Spec 文件的 `## Status`；`docs/specs/README.md` 必须由 `scripts/check_specs.sh --fix` 自动生成，CI 校验两者零差异。
- `Implemented` 的严格含义：Spec 中的每一条 `B*` 和 `E*` 都有真实执行的黑盒 Conformance 用例覆盖，且已验证通过。

---

## 10. Spec 粒度与常见反模式

### 粒度原则
一份 Spec = 一个**可以独立变更的契约面**。
- **合并成一份**：多个接口/命令共享同一套错误模型、数据模型或资源生命周期；拆开后会大量重复“不定义”和交叉引用。
- **拆成多份**：各自有独立语义、独立状态机或独立变更节奏，拆开后每份仍能独立讲清自己的 `Behavior` 与 `Errors`。

### 常见反模式（避坑）
- **改代码不改 Spec**：任何改动前先问“这行为外部能观察到吗？归属哪份 Spec？”。
- **写了 Spec 没写 Conformance**：没有黑盒证明的 Spec 等于纸上谈兵。
- **用 Spec 写内部实现说明**：不写函数名、包结构或索引实现，只写外部输入/输出/状态/错误。
- **把大坨逻辑塞进一条 `B*`**：看似编号全覆盖，实则子分支漏测、回写难追踪——复杂行为按主题拆多条 `B*`。
- **Review 修完边界只补测试不回写 Spec**：导致 Spec 停留在“初版摘要”，永远长不出完备的边界保护网。
