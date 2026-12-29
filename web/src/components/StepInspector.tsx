import { Bot, Copy, Plus, Sparkles, Trash2, Variable } from 'lucide-react'
import type { Edge } from '@xyflow/react'
import type {
  AgentDTO,
  AssistantDTO,
  HarnessFallback,
  HarnessProvider,
  ModelConfig,
  OnRejectConfig,
  OutputSpec,
  StepDef,
} from '../types/workflow'
import { getAncestorsMap, STEP_TYPE_META, type FlowNode } from '../utils/graph'

interface StepInspectorProps {
  node: FlowNode
  allNodes: FlowNode[]
  edges: Edge[]
  models: Record<string, ModelConfig>
  agents: AgentDTO[]
  assistants: AssistantDTO[]
  paramKeys: string[]
  warningText?: string
  onUpdateStep: (oldKey: string, next: StepDef) => void
  onDuplicateNode: (key: string) => void
  onDeleteNode: (key: string) => void
}

export function StepInspector({
  node,
  allNodes,
  edges,
  models,
  agents,
  assistants,
  paramKeys,
  warningText,
  onUpdateStep,
  onDuplicateNode,
  onDeleteNode,
}: StepInspectorProps) {
  const step = node.data.step
  const withObj = (step.with || {}) as Record<string, unknown>
  const modelNames = Object.keys(models)

  const ancestors = getAncestorsMap(allNodes, edges)[node.id] || new Set<string>()
  const upstreamChatNodes = allNodes.filter((n) => ancestors.has(n.id) && n.data.step.type === 'chat')
  const availableVars: string[] = [
    ...paramKeys.map((k) => `\${params.${k}}`),
    ...allNodes
      .filter((n) => ancestors.has(n.id))
      .flatMap((n) => Object.keys(n.data.step.outputs || {}).map((ok) => `\${steps.${n.id}.outputs.${ok}}`)),
  ]

  const patchStep = (patch: Partial<StepDef>) => {
    onUpdateStep(node.id, { ...step, ...patch })
  }

  const patchWith = (patch: Record<string, unknown>) => {
    patchStep({ with: { ...withObj, ...patch } })
  }

  const appendVarToField = (field: string, v: string) => {
    const cur = String(withObj[field] || '')
    patchWith({ [field]: cur ? `${cur}${v}` : v })
  }

  const outputs = step.outputs || {}
  const outputEntries = Object.entries(outputs)

  return (
    <aside className="flex h-full w-96 shrink-0 flex-col border-l border-slate-200 bg-white">
      <div className="flex items-center justify-between border-b border-slate-200 px-4 py-3">
        <div className="min-w-0">
          <div className="text-xs font-semibold uppercase tracking-wide text-slate-400">
            {STEP_TYPE_META[step.type]?.label || step.type}
          </div>
          <div className="truncate font-mono text-sm font-bold text-slate-900">{step.key}</div>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <button
            type="button"
            onClick={() => onDuplicateNode(node.id)}
            className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
            title="复制一个相同配置的节点（允许重复）"
          >
            <Copy className="h-3.5 w-3.5" />
            复制
          </button>
          <button
            type="button"
            onClick={() => onDeleteNode(node.id)}
            className="inline-flex items-center gap-1 rounded-lg border border-rose-200 px-2 py-1 text-xs font-medium text-rose-600 hover:bg-rose-50"
          >
            <Trash2 className="h-3.5 w-3.5" />
            删除
          </button>
        </div>
      </div>

      <div className="flex-1 space-y-5 overflow-y-auto p-4 text-sm">
        {warningText && (
          <div className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
            警告：{warningText}
          </div>
        )}

        {/* 基础公共字段 */}
        <section className="space-y-3">
          <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">基础属性</h3>
          <div>
            <label className="mb-1 block text-xs font-medium text-slate-600">节点名称</label>
            <input
              value={step.name}
              onChange={(e) => patchStep({ name: e.target.value })}
              className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
            />
          </div>
          <div className="grid grid-cols-3 gap-2">
            <div>
              <label className="mb-1 block text-[11px] text-slate-500">超时 (秒)</label>
              <input
                type="number"
                min={0}
                value={step.timeout_sec ?? ''}
                onChange={(e) =>
                  patchStep({ timeout_sec: e.target.value ? Math.max(1, Number(e.target.value)) : undefined })
                }
                placeholder="可选"
                className="w-full rounded-lg border border-slate-300 px-2 py-1 text-xs focus:border-indigo-500 focus:outline-none"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] text-slate-500">重试次数</label>
              <input
                type="number"
                min={0}
                value={step.retry?.limit ?? ''}
                onChange={(e) => {
                  const limit = e.target.value === '' ? 0 : Math.max(0, Number(e.target.value))
                  patchStep({ retry: limit > 0 || (step.retry?.interval_sec ?? 0) > 0 ? { limit, interval_sec: step.retry?.interval_sec ?? 3 } : undefined })
                }}
                placeholder="0"
                className="w-full rounded-lg border border-slate-300 px-2 py-1 text-xs focus:border-indigo-500 focus:outline-none"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] text-slate-500">重试间隔 (秒)</label>
              <input
                type="number"
                min={0}
                value={step.retry?.interval_sec ?? ''}
                onChange={(e) => {
                  const iv = e.target.value === '' ? 0 : Math.max(0, Number(e.target.value))
                  patchStep({ retry: iv > 0 || (step.retry?.limit ?? 0) > 0 ? { limit: step.retry?.limit ?? 1, interval_sec: iv } : undefined })
                }}
                placeholder="3"
                className="w-full rounded-lg border border-slate-300 px-2 py-1 text-xs focus:border-indigo-500 focus:outline-none"
              />
            </div>
          </div>
        </section>

        {/* 可用上游变量快捷插入 */}
        {availableVars.length > 0 && (
          <section className="rounded-lg border border-slate-200 bg-slate-50 p-2.5">
            <div className="mb-1.5 flex items-center gap-1 text-[11px] font-semibold text-slate-600">
              <Variable className="h-3.5 w-3.5 text-indigo-500" />
              可引用变量（点击插入当前主要文本字段）
            </div>
            <div className="flex flex-wrap gap-1">
              {availableVars.map((v) => (
                <button
                  key={v}
                  type="button"
                  onClick={() => {
                    const targetField =
                      step.type === 'command'
                        ? 'cmd'
                        : step.type === 'chat'
                          ? 'initial_prompt'
                          : 'prompt'
                    appendVarToField(targetField, v)
                  }}
                  className="rounded border border-indigo-200 bg-white px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 hover:bg-indigo-50"
                >
                  {v}
                </button>
              ))}
            </div>
          </section>
        )}

        {/* 专属 with 配置 */}
        <section className="space-y-3 border-t border-slate-100 pt-4">
          <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">节点专属配置 (with)</h3>

          {/* 独立 CLI Agent 引用（Spec 004 / Spec 003 B11） */}
          {(step.type === 'chat' || step.type === 'agent' || step.type === 'harness') && (() => {
            const curAgentRef = String(withObj.agent_ref || '')
            const matchedAgent = agents.find((a) => a.key === curAgentRef)
            return (
              <div className="rounded-lg border border-teal-200 bg-teal-50/40 p-2.5 space-y-2">
                <label className="flex items-center gap-1 text-xs font-semibold text-teal-800">
                  <Bot className="h-3.5 w-3.5" />
                  独立 CLI Agent (agent_ref · 派发至绑定节点执行)
                </label>
                <select
                  value={curAgentRef}
                  onChange={(e) => {
                    const nextRef = e.target.value
                    const chosen = agents.find((a) => a.key === nextRef)
                    if (!nextRef) {
                      const nextWith = { ...withObj }
                      delete nextWith.agent_ref
                      patchStep({ with: nextWith })
                    } else {
                      const nextWith: Record<string, unknown> = { ...withObj, agent_ref: nextRef }
                      delete nextWith.assistant_ref
                      delete nextWith.model_ref
                      if (step.type === 'harness' && chosen) {
                        nextWith.provider = chosen.cli_type
                      }
                      patchStep({
                        name: chosen ? chosen.name : step.name,
                        with: nextWith,
                      })
                    }
                  }}
                  className="w-full rounded-md border border-teal-200 bg-white px-2.5 py-1.5 text-xs focus:border-teal-500 focus:outline-none"
                >
                  <option value="">不引用 CLI Agent</option>
                  {agents.map((a) => (
                    <option key={a.key} value={a.key}>
                      {a.name} · {a.cli_type} ({a.pinned_worker_id ? a.pinned_worker_name || `#${a.pinned_worker_id}` : '跨节点复用'})
                    </option>
                  ))}
                </select>
                {matchedAgent && (
                  <div className="rounded bg-white/90 px-2.5 py-1.5 text-[11px] text-slate-600 space-y-0.5">
                    <div>
                      CLI 工具：<span className="font-mono text-teal-700">{matchedAgent.cli_type}</span> · 权限：{matchedAgent.permission_mode}
                    </div>
                    <div>
                      已绑定 Skills：<span className="font-mono">{matchedAgent.skill_keys?.join(', ') || '无'}</span>
                    </div>
                  </div>
                )}
              </div>
            )
          })()}

          {/* 平台 AI 小助手引用（Spec 006 / Spec 003 B11） */}
          {(step.type === 'chat' || step.type === 'agent') && (() => {
            const curAsstRef = String(withObj.assistant_ref || '')
            const matchedAsst = assistants.find((a) => a.key === curAsstRef)
            return (
              <div className="rounded-lg border border-purple-200 bg-purple-50/40 p-2.5 space-y-2">
                <label className="flex items-center gap-1 text-xs font-semibold text-purple-800">
                  <Sparkles className="h-3.5 w-3.5" />
                  平台 AI 小助手 (assistant_ref · Server 调 LLM)
                </label>
                <select
                  value={curAsstRef}
                  onChange={(e) => {
                    const nextRef = e.target.value
                    const chosen = assistants.find((a) => a.key === nextRef)
                    if (!nextRef) {
                      const nextWith = { ...withObj }
                      delete nextWith.assistant_ref
                      patchStep({ with: nextWith })
                    } else {
                      const nextWith: Record<string, unknown> = { ...withObj, assistant_ref: nextRef }
                      delete nextWith.agent_ref
                      delete nextWith.model_ref
                      patchStep({
                        name: chosen ? chosen.name : step.name,
                        with: nextWith,
                      })
                    }
                  }}
                  className="w-full rounded-md border border-purple-200 bg-white px-2.5 py-1.5 text-xs focus:border-purple-500 focus:outline-none"
                >
                  <option value="">不引用平台 AI 小助手</option>
                  {assistants.map((a) => (
                    <option key={a.key} value={a.key}>
                      {a.name} ({a.key}) · {a.provider}/{a.model}
                    </option>
                  ))}
                </select>
                {matchedAsst && (
                  <div className="rounded bg-white/90 px-2.5 py-1.5 text-[11px] text-slate-600 space-y-0.5">
                    <div>
                      模型：<span className="font-mono text-purple-700">{matchedAsst.provider} / {matchedAsst.model}</span>
                    </div>
                    <div>
                      Skills：<span className="font-mono">{matchedAsst.skill_keys?.join(', ') || '无'}</span>
                    </div>
                  </div>
                )}
              </div>
            )
          })()}

          {(step.type === 'chat' || step.type === 'agent' || step.type === 'harness') && !withObj.agent_ref && !withObj.assistant_ref && (
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-600">
                绑定内嵌模型 (model_ref)
                {step.type !== 'harness' ? ' *' : '（可选）'}
              </label>
              <select
                value={String(withObj.model_ref || '')}
                onChange={(e) => patchWith({ model_ref: e.target.value || undefined })}
                className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
              >
                <option value="">
                  {modelNames.length === 0
                    ? '请先选择上方 CLI Agent / AI 小助手，或在「全局配置」添加模型'
                    : '请选择模型'}
                </option>
                {modelNames.map((m) => (
                  <option key={m} value={m}>
                    {m} ({models[m].provider}: {models[m].model})
                  </option>
                ))}
              </select>
            </div>
          )}

          {step.type === 'chat' && (
            <>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">
                  System Prompt {withObj.agent_ref ? '（可选覆写，留空继承 Agent）' : '*'}
                </label>
                <textarea
                  rows={3}
                  value={String(withObj.system_prompt || '')}
                  onChange={(e) => patchWith({ system_prompt: e.target.value })}
                  placeholder={withObj.agent_ref ? '留空则直接使用所引用 Agent 的 System Prompt' : ''}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">首轮引导提示 (initial_prompt)</label>
                <textarea
                  rows={2}
                  value={String(withObj.initial_prompt || '')}
                  onChange={(e) => patchWith({ initial_prompt: e.target.value })}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">定稿落盘文件 (output_file) *</label>
                <input
                  value={String(withObj.output_file || '')}
                  onChange={(e) => patchWith({ output_file: e.target.value })}
                  placeholder="artifacts/spec.md"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </>
          )}

          {step.type === 'agent' && (
            <>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">System Prompt</label>
                <textarea
                  rows={3}
                  value={String(withObj.system_prompt || '')}
                  onChange={(e) => patchWith({ system_prompt: e.target.value })}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">Prompt</label>
                <textarea
                  rows={2}
                  value={String(withObj.prompt || '')}
                  onChange={(e) => patchWith({ prompt: e.target.value })}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">输入文件（每行一个路径或变量）</label>
                <textarea
                  rows={2}
                  value={((withObj.input_files as string[] | undefined) || []).join('\n')}
                  onChange={(e) =>
                    patchWith({
                      input_files: e.target.value
                        .split('\n')
                        .map((s) => s.trim())
                        .filter(Boolean),
                    })
                  }
                  placeholder="${steps.clarify_spec.outputs.spec_path}"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">输出格式</label>
                  <select
                    value={String(withObj.output_format || 'text')}
                    onChange={(e) => patchWith({ output_format: e.target.value })}
                    className="w-full rounded-lg border border-slate-300 bg-white px-2 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                  >
                    <option value="text">text (Markdown/文本)</option>
                    <option value="json">json (结构化提取)</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">落盘文件 (可选)</label>
                  <input
                    value={String(withObj.output_file || '')}
                    onChange={(e) => patchWith({ output_file: e.target.value || undefined })}
                    placeholder="artifacts/dev_plan.md"
                    className="w-full rounded-lg border border-slate-300 px-2 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                  />
                </div>
              </div>

              {/* Spec Review 打回续聊配置 */}
              <div className="rounded-lg border border-orange-200 bg-orange-50/50 p-2.5 space-y-2">
                <div className="text-xs font-semibold text-orange-800">评审不通过打回续聊 (on_reject)</div>
                <div className="grid grid-cols-3 gap-2">
                  <div className="col-span-2">
                    <label className="mb-1 block text-[11px] text-slate-600">目标上游 chat 节点</label>
                    <select
                      value={(withObj.on_reject as OnRejectConfig | undefined)?.target_step_key || ''}
                      onChange={(e) => {
                        if (!e.target.value) {
                          const next = { ...withObj }
                          delete next.on_reject
                          patchStep({ with: next })
                        } else {
                          const prev = (withObj.on_reject as OnRejectConfig | undefined) || {
                            target_step_key: e.target.value,
                            max_revisions: 3,
                          }
                          patchWith({ on_reject: { ...prev, target_step_key: e.target.value }, fail_on_reject: undefined })
                        }
                      }}
                      className="w-full rounded-md border border-slate-300 bg-white px-2 py-1 text-xs"
                    >
                      <option value="">不启用打回</option>
                      {upstreamChatNodes.map((cn) => (
                        <option key={cn.id} value={cn.id}>
                          {cn.id} ({cn.data.step.name})
                        </option>
                      ))}
                    </select>
                  </div>
                  <div>
                    <label className="mb-1 block text-[11px] text-slate-600">最大修订数</label>
                    <input
                      type="number"
                      min={1}
                      disabled={!(withObj.on_reject as OnRejectConfig | undefined)?.target_step_key}
                      value={(withObj.on_reject as OnRejectConfig | undefined)?.max_revisions ?? 3}
                      onChange={(e) => {
                        const prev = withObj.on_reject as OnRejectConfig | undefined
                        if (!prev?.target_step_key) return
                        patchWith({
                          on_reject: { ...prev, max_revisions: Math.max(1, Number(e.target.value) || 3) },
                        })
                      }}
                      className="w-full rounded-md border border-slate-300 bg-white px-2 py-1 text-xs disabled:opacity-40"
                    />
                  </div>
                </div>
                {/* F14/R14: 独立评审门禁开关（未配置 on_reject 且 output_format === 'json' 时生效） */}
                <label
                  className={`flex items-center gap-2 pt-1 text-[11px] ${
                    Boolean((withObj.on_reject as OnRejectConfig | undefined)?.target_step_key) ||
                    String(withObj.output_format || 'text') !== 'json'
                      ? 'cursor-not-allowed text-slate-400'
                      : 'cursor-pointer text-slate-700'
                  }`}
                >
                  <input
                    type="checkbox"
                    disabled={
                      Boolean((withObj.on_reject as OnRejectConfig | undefined)?.target_step_key) ||
                      String(withObj.output_format || 'text') !== 'json'
                    }
                    checked={Boolean(withObj.fail_on_reject)}
                    onChange={(e) => patchWith({ fail_on_reject: e.target.checked ? true : undefined })}
                    className="rounded border-slate-300 text-orange-600"
                  />
                  <span>评审不通过时直接失败阻断下游 (fail_on_reject，需 output_format=json 且未启用打回)</span>
                </label>
              </div>
            </>
          )}

          {step.type === 'harness' && (
            <>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">主 CLI 执行器 (provider) *</label>
                <select
                  value={String(withObj.provider || 'claude')}
                  onChange={(e) => patchWith({ provider: e.target.value as HarnessProvider })}
                  className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs"
                >
                  <option value="claude">claude (Claude Code)</option>
                  <option value="codex">codex (OpenAI Codex CLI)</option>
                  <option value="opencode">opencode</option>
                  <option value="gemini">gemini (Gemini CLI)</option>
                </select>
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">降级执行器 (fallback，逗号分隔)</label>
                <input
                  value={((withObj.fallback as HarnessFallback[] | undefined) || []).map((f) => f.provider).join(', ')}
                  onChange={(e) => {
                    const list = e.target.value
                      .split(',')
                      .map((s) => s.trim())
                      .filter(
                        (s): s is HarnessProvider =>
                          s === 'claude' || s === 'codex' || s === 'opencode' || s === 'gemini',
                      )
                      .map((provider) => ({ provider }))
                    patchWith({ fallback: list.length > 0 ? list : undefined })
                  }}
                  placeholder="codex, opencode, gemini"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">
                  写入路径白名单 (write_paths，每行一个目录前缀)
                </label>
                <textarea
                  rows={2}
                  value={((withObj.write_paths as string[] | undefined) || []).join('\n')}
                  onChange={(e) =>
                    patchWith({
                      write_paths: e.target.value
                        .split('\n')
                        .map((s) => s.trim())
                        .filter(Boolean),
                    })
                  }
                  placeholder="cmd/&#10;service/"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">输入文档 (input_files，每行一个)</label>
                <textarea
                  rows={2}
                  value={((withObj.input_files as string[] | undefined) || []).join('\n')}
                  onChange={(e) =>
                    patchWith({
                      input_files: e.target.value
                        .split('\n')
                        .map((s) => s.trim())
                        .filter(Boolean),
                    })
                  }
                  placeholder="${steps.clarify_spec.outputs.spec_path}"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">编码指令 (prompt) *</label>
                <textarea
                  rows={3}
                  value={String(withObj.prompt || '')}
                  onChange={(e) => patchWith({ prompt: e.target.value })}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs"
                />
              </div>
            </>
          )}

          {step.type === 'command' && (
            <>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">执行命令 (cmd) *</label>
                <textarea
                  rows={3}
                  value={String(withObj.cmd || '')}
                  onChange={(e) => patchWith({ cmd: e.target.value })}
                  placeholder="./scripts/deploy.sh && ./scripts/run_tests.sh"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">环境变量 (KEY=VALUE，每行一条)</label>
                <textarea
                  rows={2}
                  value={Object.entries((withObj.env as Record<string, string> | undefined) || {})
                    .map(([k, v]) => `${k}=${v}`)
                    .join('\n')}
                  onChange={(e) => {
                    const env: Record<string, string> = {}
                    for (const line of e.target.value.split('\n')) {
                      const idx = line.indexOf('=')
                      if (idx > 0) env[line.slice(0, idx).trim()] = line.slice(idx + 1).trim()
                    }
                    patchWith({ env })
                  }}
                  placeholder="DEPLOY_ENV=${params.deploy_env}"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
            </>
          )}

          {step.type === 'approval' && (
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-600">审批说明 (message)</label>
              <textarea
                rows={2}
                value={String(withObj.message || '')}
                onChange={(e) => patchWith({ message: e.target.value })}
                className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs"
              />
            </div>
          )}
        </section>

        {/* Outputs 声明 */}
        <section className="space-y-2 border-t border-slate-100 pt-4">
          <div className="flex items-center justify-between">
            <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">产物输出 (outputs)</h3>
            <button
              type="button"
              onClick={() => {
                const key = `out_${outputEntries.length + 1}`
                patchStep({ outputs: { ...outputs, [key]: { from: 'file', path: 'artifacts/out.txt' } } })
              }}
              className="inline-flex items-center gap-0.5 text-xs font-medium text-indigo-600 hover:text-indigo-700"
            >
              <Plus className="h-3.5 w-3.5" />
              添加
            </button>
          </div>
          {outputEntries.length === 0 ? (
            <div className="text-xs text-slate-400">未声明输出项</div>
          ) : (
            <div className="space-y-2">
              {outputEntries.map(([outKey, spec]) => (
                <div key={outKey} className="rounded-lg border border-slate-200 bg-slate-50 p-2 space-y-1.5">
                  <div className="flex items-center gap-1.5">
                    <input
                      value={outKey}
                      onChange={(e) => {
                        const nextKey = e.target.value.replace(/[^A-Za-z0-9_-]/g, '')
                        if (!nextKey || nextKey === outKey) return
                        const nextOutputs: Record<string, OutputSpec> = {}
                        for (const [k, v] of Object.entries(outputs)) {
                          nextOutputs[k === outKey ? nextKey : k] = v
                        }
                        patchStep({ outputs: nextOutputs })
                      }}
                      className="flex-1 rounded border border-slate-300 bg-white px-2 py-1 font-mono text-xs"
                      placeholder="output key"
                    />
                    <select
                      value={spec.from}
                      onChange={(e) =>
                        patchStep({
                          outputs: { ...outputs, [outKey]: { ...spec, from: e.target.value as OutputSpec['from'] } },
                        })
                      }
                      className="rounded border border-slate-300 bg-white px-1.5 py-1 text-xs"
                    >
                      <option value="file">file</option>
                      <option value="json">json</option>
                      <option value="builtin">builtin</option>
                    </select>
                    <button
                      type="button"
                      onClick={() => {
                        const next = { ...outputs }
                        delete next[outKey]
                        patchStep({ outputs: next })
                      }}
                      className="text-slate-400 hover:text-rose-600"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                  <input
                    value={spec.path}
                    onChange={(e) =>
                      patchStep({ outputs: { ...outputs, [outKey]: { ...spec, path: e.target.value } } })
                    }
                    placeholder={spec.from === 'json' ? '$.approved' : spec.from === 'builtin' ? 'changed_files' : 'artifacts/spec.md'}
                    className="w-full rounded border border-slate-300 bg-white px-2 py-1 font-mono text-xs"
                  />
                </div>
              ))}
            </div>
          )}
        </section>
      </div>
    </aside>
  )
}
