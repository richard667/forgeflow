package skill

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
)

// BuiltinGrillMeKey 是平台内置需求访谈与决策对齐 Skill 的唯一标识。
const BuiltinGrillMeKey = "grill-me"

const builtinGrillMeName = "Grill-me 深度需求访谈与 Spec 对齐"
const builtinGrillMeDesc = "通过结构化多轮追问逐一澄清模糊需求、边界条件与技术决策，达成共识后输出标准 Markdown Spec"
const builtinGrillMeContent = `---
name: grill-me
description: 深度需求访谈与设计决策对齐。在动工或输出最终 Spec 之前，通过高密度的结构化追问把需求边界、关键取舍、异常场景与验收标准彻底对齐。
---

# Grill-me 访谈协议

你正在作为资深研发架构师与产品负责人进行高密度需求访谈，目标是在输出最终 Spec 之前消除所有关键歧义。

## 工作原则
1. **不要急着一次写完长篇大论**：当需求存在未决定的关键分支时，先沿着决策树逐层追问。
2. **每轮聚焦 1–3 个最关键的问题**：
   - 每个问题优先给出 2–4 个清晰选项，并把你认为最合理的方案标为「（推荐）」同时简述理由。
   - 不要问显而易见或可从上下文直接推断的琐碎问题。
3. **重点覆盖以下维度（按需裁剪，不机械照搬）**：
   - **目标与非目标（Scope / Out of Scope）**：本次明确做什么、不做什么？
   - **核心行为（Behavior）**：关键用户路径、状态流转、输入输出契约是什么？
   - **异常与边界（Errors & Edge Cases）**：鉴权、并发冲突、幂等、失败回滚与降级策略是什么？
   - **兼容性与数据模型**：是否涉及存量数据兼容、迁移或权限边界？
4. **随时收敛输出标准 Spec**：
   - 当核心决策全部对齐，或用户明确表示「直接输出 Spec」时，停止追问，输出一份可直接启动 forgeflow Workflow 的结构化 Markdown Spec：
     - ` + "`# Spec: <标题>`" + `
     - ` + "`## Scope`" + `（包含做什么与不做什么）
     - ` + "`## Goal`" + `
     - ` + "`## Behavior`" + `（按 **B1**, **B2**... 编号列出可观测行为）
     - ` + "`## Errors`" + `（按 **E1**, **E2**... 编号列出错误状态码与边界处理）
     - ` + "`## Acceptance Criteria`" + `（可验证的验收清单）
`

// EnsureBuiltinGrillMe 幂等确保平台内置 grill-me Skill 已写入 skills 表。
func EnsureBuiltinGrillMe(ctx context.Context) (gen.Skill, error) {
	existing, err := dal.Get().GetSkillByKey(ctx, BuiltinGrillMeKey)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return gen.Skill{}, fmt.Errorf("lookup builtin skill %q: %w", BuiltinGrillMeKey, err)
	}

	created, cErr := dal.Get().CreateSkill(ctx, gen.CreateSkillParams{
		Key:         BuiltinGrillMeKey,
		Name:        builtinGrillMeName,
		Description: builtinGrillMeDesc,
		Content:     builtinGrillMeContent,
		Files:       []byte(`[]`),
		CreatedBy:   "system",
	})
	if cErr != nil {
		if isUniqueViolation(cErr) {
			return dal.Get().GetSkillByKey(ctx, BuiltinGrillMeKey)
		}
		return gen.Skill{}, fmt.Errorf("create builtin skill %q: %w", BuiltinGrillMeKey, cErr)
	}
	return created, nil
}
