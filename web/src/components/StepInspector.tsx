import { Bot, Copy, Plus, RotateCcw, Trash2, Variable } from 'lucide-react'
import type { Edge } from '@xyflow/react'
import type {
  AgentDTO,
  AgentPermissionMode,
  OnRejectRetryConfig,
  OutputSpec,
  StandardCLIType,
  StepDef,
} from '../types/workflow'
import { getAncestorsMap, permissionRank, STEP_TYPE_META, type FlowNode } from '../utils/graph'

interface StepInspectorProps {
  node: FlowNode
  allNodes: FlowNode[]
  edges: Edge[]
  agents: AgentDTO[]
  paramKeys: string[]
  warningText?: string
  onUpdateStep: (oldKey: string, next: StepDef) => void
  onDuplicateNode: (key: string) => void
  onDeleteNode: (key: string) => void
}

const ALL_CLI_TYPES: StandardCLIType[] = ['claude', 'codex', 'opencode', 'gemini']
const PERMISSION_OPTIONS: Array<{ value: AgentPermissionMode; label: string }> = [
  { value: 'readonly', label: 'readonly（只读，允许并行）' },
  { value: 'write_paths', label: 'write_paths（Glob 白名单写入）' },
  { value: 'full_auto', label: 'full_auto（工作区内全量写入）' },
]

export function StepInspector({
  node,
  allNodes,
  edges,
  agents,
  paramKeys,
  warningText,
  onUpdateStep,
  onDuplicateNode,
  onDeleteNode,
}: StepInspectorProps) {
  const step = node.data.step
  const withObj = (step.with || {}) as Record<string, unknown>

  const ancestors = getAncestorsMap(allNodes, edges)[node.id] || new Set<string>()
  const upstreamAgentNodes = allNodes.filter((n) => ancestors.has(n.id) && n.data.step.type === 'agent')

  const availableVars: string[] = [
    '${run.spec_path}',
    '${run.branch}',
    ...paramKeys.map((k) => `\${params.${k}}`),
    ...allNodes
      .filter((n) => ancestors.has(n.id))
      .flatMap((n) => Object.keys(n.data.step.outputs || {}).map((ok) => `\${steps.${n.id}.outputs.${ok}}`)),
  ]

  const patchStep = (patch: Partial<StepDef>) => {
    onUpdateStep(node.id, { ...step, ...patch })
  }

  const patchWith = (patch: Record<string, unknown>) => {
    const nextWith: Record<string, unknown> = { ...withObj, ...patch }
    for (const [k, v] of Object.entries(nextWith)) {
      if (v === undefined) delete nextWith[k]
    }
    patchStep({ with: nextWith })
  }

  const appendVarToField = (field: string, v: string) => {
    const cur = String(withObj[field] || '')
    patchWith({ [field]: cur ? `${cur}${v}` : v })
  }

  const outputs = step.outputs || {}
  const outputEntries = Object.entries(outputs)

  const curAgentRef = String(withObj.agent_ref || '')
  const matchedAgent = agents.find((a) => a.key === curAgentRef)
  const effectivePerm: AgentPermissionMode = (String(withObj.permission_mode || '') ||
    matchedAgent?.permission_mode ||
    'write_paths') as AgentPermissionMode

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
                  patchStep({
                    retry:
                      limit > 0 || (step.retry?.interval_sec ?? 0) > 0
                        ? { limit, interval_sec: step.retry?.interval_sec ?? 3 }
                        : undefined,
                  })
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
                  patchStep({
                    retry:
                      iv > 0 || (step.retry?.limit ?? 0) > 0
                        ? { limit: step.retry?.limit ?? 1, interval_sec: iv }
                        : undefined,
                  })
                }}
                placeholder="3"
                className="w-full rounded-lg border border-slate-300 px-2 py-1 text-xs focus:border-indigo-500 focus:outline-none"
              />
            </div>
          </div>
        </section>

        {/* 可用变量快捷插入（含 ${run.spec_path} / ${run.branch} / params / 上游 outputs） */}
        {step.type !== 'approval' && availableVars.length > 0 && (
          <section className="rounded-lg border border-slate-200 bg-slate-50 p-2.5">
            <div className="mb-1.5 flex items-center gap-1 text-[11px] font-semibold text-slate-600">
              <Variable className="h-3.5 w-3.5 text-indigo-500" />
              可引用变量（点击插入 {step.type === 'command' ? 'cmd' : 'prompt'}）
            </div>
            <div className="flex flex-wrap gap-1">
              {availableVars.map((v) => (
                <button
                  key={v}
                  type="button"
                  onClick={() => appendVarToField(step.type === 'command' ? 'cmd' : 'prompt', v)}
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

          {step.type === 'agent' && (
            <>
              {/* 独立 CLI Agent 引用（必填） */}
              <div className="space-y-2 rounded-lg border border-teal-200 bg-teal-50/40 p-2.5">
                <label className="flex items-center gap-1 text-xs font-semibold text-teal-800">
                  <Bot className="h-3.5 w-3.5" />
                  独立 CLI Agent (agent_ref) *
                </label>
                <select
                  value={curAgentRef}
                  onChange={(e) => {
                    const nextRef = e.target.value
                    const chosen = agents.find((a) => a.key === nextRef)
                    const nextWith: Record<string, unknown> = { ...withObj, agent_ref: nextRef }
                    if (chosen) {
                      const curOverride = String(withObj.permission_mode || '')
                      if (curOverride && permissionRank(curOverride) > permissionRank(chosen.permission_mode)) {
                        nextWith.permission_mode = chosen.permission_mode
                      }
                    }
                    patchStep({
                      name: chosen && (!step.name || step.name === 'CLI Agent 步骤') ? chosen.name : step.name,
                      with: nextWith,
                    })
                  }}
                  className="w-full rounded-md border border-teal-200 bg-white px-2.5 py-1.5 text-xs focus:border-teal-500 focus:outline-none"
                >
                  <option value="">请选择已配置的 CLI Agent</option>
                  {agents.map((a) => (
                    <option key={a.key} value={a.key}>
                      {a.name} · {a.cli_type} ({a.permission_mode} ·{' '}
                      {a.pinned_worker_id ? a.pinned_worker_name || `#${a.pinned_worker_id}` : '跨节点复用'})
                    </option>
                  ))}
                </select>
                {matchedAgent && (
                  <div className="space-y-0.5 rounded bg-white/90 px-2.5 py-1.5 text-[11px] text-slate-600">
                    <div>
                      主 CLI：<span className="font-mono text-teal-700">{matchedAgent.cli_type}</span> · 默认权限：
                      <span className="font-mono">{matchedAgent.permission_mode}</span>
                    </div>
                    <div>
                      Skills：<span className="font-mono">{matchedAgent.skill_keys?.join(', ') || '无'}</span>
                    </div>
                  </div>
                )}
              </div>

              {/* 单调收紧权限模式 */}
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">
                  步骤权限收紧 (permission_mode，只可收紧不可放宽)
                </label>
                <select
                  value={String(withObj.permission_mode || '')}
                  onChange={(e) => patchWith({ permission_mode: e.target.value || undefined })}
                  className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                >
                  <option value="">
                    继承 Agent 默认 ({matchedAgent?.permission_mode || '未选择 Agent'})
                  </option>
                  {PERMISSION_OPTIONS.map((opt) => {
                    const disabled = Boolean(
                      matchedAgent && permissionRank(opt.value) > permissionRank(matchedAgent.permission_mode),
                    )
                    return (
                      <option key={opt.value} value={opt.value} disabled={disabled}>
                        {opt.label}
                        {disabled ? ' [超出 Agent 权限]' : ''}
                      </option>
                    )
                  })}
                </select>
              </div>

              {/* write_paths Glob 规则（仅在 write_paths 生效时显示） */}
              {effectivePerm === 'write_paths' && (
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">
                    写入路径 Glob 规则 (write_paths，每行一条，支持 ! 排除) *
                  </label>
                  <textarea
                    rows={3}
                    value={((withObj.write_paths as string[] | undefined) || []).join('\n')}
                    onChange={(e) => {
                      const lines = e.target.value
                        .split('\n')
                        .map((s) => s.trim())
                        .filter(Boolean)
                      patchWith({ write_paths: lines.length > 0 ? lines : undefined })
                    }}
                    placeholder={'service/**\ncmd/**\n!**/*_test.go'}
                    className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                  />
                </div>
              )}

              {/* fallback_cli_types */}
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">
                  降级 CLI 类型 (fallback_cli_types，仅主 CLI 非零退出时按序尝试)
                </label>
                <div className="flex flex-wrap gap-2">
                  {ALL_CLI_TYPES.filter((ct) => ct !== matchedAgent?.cli_type).map((ct) => {
                    const current = (withObj.fallback_cli_types as string[] | undefined) || []
                    const checked = current.includes(ct)
                    return (
                      <label
                        key={ct}
                        className="inline-flex cursor-pointer items-center gap-1.5 rounded-md border border-slate-200 bg-slate-50 px-2 py-1 text-xs text-slate-700"
                      >
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(e) => {
                            const next = e.target.checked
                              ? [...current, ct]
                              : current.filter((x) => x !== ct)
                            patchWith({ fallback_cli_types: next.length > 0 ? next : undefined })
                          }}
                          className="rounded border-slate-300 text-indigo-600"
                        />
                        <span className="font-mono">{ct}</span>
                      </label>
                    )
                  })}
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">任务指令 (prompt)</label>
                <textarea
                  rows={3}
                  value={String(withObj.prompt || '')}
                  onChange={(e) => patchWith({ prompt: e.target.value })}
                  placeholder="请依据 ${run.spec_path} 执行任务..."
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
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
                  placeholder="${run.spec_path}"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>

              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">输出格式</label>
                  <select
                    value={String(withObj.output_format || 'text')}
                    onChange={(e) =>
                      patchWith({
                        output_format: e.target.value,
                        fail_on_reject: e.target.value === 'json' ? withObj.fail_on_reject : undefined,
                      })
                    }
                    className="w-full rounded-lg border border-slate-300 bg-white px-2 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                  >
                    <option value="text">text (Markdown/文本)</option>
                    <option value="json">json (结构化提取)</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">落盘文件 (output_file)</label>
                  <input
                    value={String(withObj.output_file || '')}
                    onChange={(e) => patchWith({ output_file: e.target.value || undefined })}
                    placeholder="artifacts/dev_plan.md"
                    className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                  />
                </div>
              </div>

              <label
                className={`flex items-center gap-2 text-[11px] ${
                  String(withObj.output_format || 'text') !== 'json'
                    ? 'cursor-not-allowed text-slate-400'
                    : 'cursor-pointer text-slate-700'
                }`}
              >
                <input
                  type="checkbox"
                  disabled={String(withObj.output_format || 'text') !== 'json'}
                  checked={Boolean(withObj.fail_on_reject)}
                  onChange={(e) => patchWith({ fail_on_reject: e.target.checked ? true : undefined })}
                  className="rounded border-slate-300 text-indigo-600"
                />
                <span>评审不通过 (approved=false) 立即失败阻断下游 (fail_on_reject)</span>
              </label>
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
                  placeholder="go test ./..."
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
                  placeholder="SPEC_PATH=${run.spec_path}"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
            </>
          )}

          {step.type === 'approval' && (
            <>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">审批说明 (message)</label>
                <textarea
                  rows={2}
                  value={String(withObj.message || '')}
                  onChange={(e) => patchWith({ message: e.target.value })}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 text-xs"
                />
              </div>

              <label className="flex cursor-pointer items-center gap-2 text-xs text-slate-700">
                <input
                  type="checkbox"
                  checked={Boolean(withObj.show_git_diff)}
                  onChange={(e) => patchWith({ show_git_diff: e.target.checked })}
                  className="rounded border-slate-300 text-indigo-600"
                />
                <span>审批面板内嵌展示当前 Run Git Diff (show_git_diff)</span>
              </label>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">
                  重点审阅文件清单 (review_files，每行一个产物路径)
                </label>
                <textarea
                  rows={2}
                  value={((withObj.review_files as string[] | undefined) || []).join('\n')}
                  onChange={(e) => {
                    const list = e.target.value
                      .split('\n')
                      .map((s) => s.trim())
                      .filter(Boolean)
                    patchWith({ review_files: list.length > 0 ? list : undefined })
                  }}
                  placeholder={'artifacts/dev_plan.md\nartifacts/test_plan.md'}
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
              </div>

              {/* 审批打回重跑（on_reject_retry） */}
              <div className="space-y-2 rounded-lg border border-orange-200 bg-orange-50/50 p-2.5">
                <div className="flex items-center gap-1 text-xs font-semibold text-orange-800">
                  <RotateCcw className="h-3.5 w-3.5" />
                  审批打回重跑 (on_reject_retry)
                </div>
                <div className="grid grid-cols-3 gap-2">
                  <div className="col-span-2">
                    <label className="mb-1 block text-[11px] text-slate-600">回退目标上游 agent 节点</label>
                    <select
                      value={(withObj.on_reject_retry as OnRejectRetryConfig | undefined)?.target_step_key || ''}
                      onChange={(e) => {
                        if (!e.target.value) {
                          patchWith({ on_reject_retry: undefined })
                        } else {
                          const prev = (withObj.on_reject_retry as OnRejectRetryConfig | undefined) || {
                            target_step_key: e.target.value,
                            max_retries: 3,
                          }
                          patchWith({
                            on_reject_retry: { ...prev, target_step_key: e.target.value },
                          })
                        }
                      }}
                      className="w-full rounded-md border border-slate-300 bg-white px-2 py-1 text-xs"
                    >
                      <option value="">不启用打回重跑</option>
                      {upstreamAgentNodes.map((an) => (
                        <option key={an.id} value={an.id}>
                          {an.id} ({an.data.step.name})
                        </option>
                      ))}
                    </select>
                  </div>
                  <div>
                    <label className="mb-1 block text-[11px] text-slate-600">最大打回数</label>
                    <input
                      type="number"
                      min={1}
                      max={10}
                      disabled={!(withObj.on_reject_retry as OnRejectRetryConfig | undefined)?.target_step_key}
                      value={(withObj.on_reject_retry as OnRejectRetryConfig | undefined)?.max_retries ?? 3}
                      onChange={(e) => {
                        const prev = withObj.on_reject_retry as OnRejectRetryConfig | undefined
                        if (!prev?.target_step_key) return
                        const n = Math.min(10, Math.max(1, Number(e.target.value) || 3))
                        patchWith({ on_reject_retry: { ...prev, max_retries: n } })
                      }}
                      className="w-full rounded-md border border-slate-300 bg-white px-2 py-1 text-xs disabled:opacity-40"
                    />
                  </div>
                </div>
                <p className="text-[10px] leading-relaxed text-orange-700">
                  打回时将把审批意见注入目标节点下一轮 Prompt，并在 git_worktree 模式下自动回退 Git 分支到该节点执行前的基线提交。
                </p>
              </div>
            </>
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
                <div key={outKey} className="space-y-1.5 rounded-lg border border-slate-200 bg-slate-50 p-2">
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
                    placeholder={
                      spec.from === 'json'
                        ? '$.approved'
                        : spec.from === 'builtin'
                          ? 'changed_files'
                          : 'artifacts/dev_plan.md'
                    }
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
