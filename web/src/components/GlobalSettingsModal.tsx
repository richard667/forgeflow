import { Plus, Server, Trash2, X } from 'lucide-react'
import { useState } from 'react'
import type { ModelConfig, ModelProvider, WorkerDTO, WorkspaceMode } from '../types/workflow'

interface GlobalSettingsModalProps {
  open: boolean
  workerId: number | null
  workspacePath: string
  workspaceMode: WorkspaceMode
  workers: WorkerDTO[]
  workspace: string
  models: Record<string, ModelConfig>
  params: Record<string, unknown>
  outputs: Record<string, string>
  onClose: () => void
  onSave: (next: {
    workerId: number | null
    workspacePath: string
    workspaceMode: WorkspaceMode
    workspace: string
    models: Record<string, ModelConfig>
    params: Record<string, unknown>
    outputs: Record<string, string>
  }) => void
}

export function GlobalSettingsModal({
  open,
  workerId,
  workspacePath,
  workspaceMode,
  workers,
  workspace,
  models,
  params,
  outputs,
  onClose,
  onSave,
}: GlobalSettingsModalProps) {
  const [selectedWorkerId, setSelectedWorkerId] = useState<number | null>(workerId)
  const [wsPath, setWsPath] = useState(workspacePath || workspace)
  const [wsMode, setWsMode] = useState<WorkspaceMode>(workspaceMode || 'isolated_copy')
  const [modelList, setModelList] = useState<Array<{ alias: string; cfg: ModelConfig }>>(
    Object.entries(models).map(([alias, cfg]) => ({ alias, cfg: { ...cfg } })),
  )
  const [paramList, setParamList] = useState<
    Array<{ key: string; rawText: string; origValue: unknown; dirty: boolean; wasNonString: boolean }>
  >(
    Object.entries(params).map(([key, value]) => ({
      key,
      rawText: typeof value === 'string' ? value : JSON.stringify(value),
      origValue: value,
      dirty: false,
      wasNonString: typeof value !== 'string',
    })),
  )
  const [outputList, setOutputList] = useState<Array<{ key: string; value: string }>>(
    Object.entries(outputs).map(([key, value]) => ({ key, value })),
  )

  if (!open) return null

  const parseParamValue = (item: { rawText: string; origValue: unknown; dirty: boolean; wasNonString: boolean }): unknown => {
    // R32: 未编辑的参数原样保留原始类型（boolean/number/object/array/null），不强制字符串化。
    if (!item.dirty) return item.origValue
    const trimmed = item.rawText.trim()
    if (
      item.wasNonString ||
      trimmed === 'true' ||
      trimmed === 'false' ||
      trimmed === 'null' ||
      (trimmed.startsWith('{') && trimmed.endsWith('}')) ||
      (trimmed.startsWith('[') && trimmed.endsWith(']'))
    ) {
      try {
        return JSON.parse(trimmed)
      } catch {
        return item.rawText
      }
    }
    return item.rawText
  }

  const handleConfirm = () => {
    const nextModels: Record<string, ModelConfig> = {}
    for (const item of modelList) {
      if (item.alias.trim()) nextModels[item.alias.trim()] = item.cfg
    }
    const nextParams: Record<string, unknown> = {}
    for (const item of paramList) {
      if (item.key.trim()) nextParams[item.key.trim()] = parseParamValue(item)
    }
    const nextOutputs: Record<string, string> = {}
    for (const item of outputList) {
      if (item.key.trim()) nextOutputs[item.key.trim()] = item.value
    }
    onSave({
      workerId: selectedWorkerId,
      workspacePath: wsPath.trim(),
      workspaceMode: wsMode,
      workspace: wsPath.trim(),
      models: nextModels,
      params: nextParams,
      outputs: nextOutputs,
    })
    onClose()
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
      <div className="flex max-h-[88vh] w-full max-w-3xl flex-col rounded-2xl bg-white shadow-xl">
        <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
          <h2 className="text-base font-bold text-slate-900">工作流全局配置（执行节点绑定 / 工作区策略 / 模型与参数）</h2>
          <button type="button" onClick={onClose} className="text-slate-400 hover:text-slate-600">
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="flex-1 space-y-6 overflow-y-auto p-6 text-sm">
          {/* Worker 绑定与工作目录策略 */}
          <div className="rounded-xl border border-indigo-200 bg-indigo-50/40 p-4 space-y-3">
            <div className="flex items-center gap-1.5 text-xs font-bold uppercase tracking-wide text-indigo-800">
              <Server className="h-4 w-4" />
              执行节点绑定与工作目录策略（Run 级单 Worker 亲和）
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">绑定 Worker 节点（使用 CLI Agent 时必填）</label>
                <select
                  value={selectedWorkerId ?? ''}
                  onChange={(e) => setSelectedWorkerId(e.target.value ? Number(e.target.value) : null)}
                  className="w-full rounded-lg border border-indigo-200 bg-white px-3 py-2 text-xs"
                >
                  <option value="">不绑定（仅使用 AI 小助手 / Server 内置执行）</option>
                  {workers.map((w) => (
                    <option key={w.id} value={w.id}>
                      {w.name} (#{w.id} · {w.status} · CLIs: {w.runtimes.map((r) => r.cli_type).join(',') || '无'})
                    </option>
                  ))}
                </select>
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">目录并发隔离策略</label>
                <select
                  value={wsMode}
                  onChange={(e) => setWsMode(e.target.value as WorkspaceMode)}
                  className="w-full rounded-lg border border-indigo-200 bg-white px-3 py-2 text-xs"
                >
                  <option value="isolated_copy">隔离副本 (isolated_copy · 支持并发 Run)</option>
                  <option value="git_worktree">Git Worktree (git_worktree · 并发隔离分支)</option>
                  <option value="in_place">原地执行 (in_place · 同目录互斥防踩踏)</option>
                </select>
              </div>
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700">目标 Worker 基础工作目录路径（可选）</label>
              <input
                value={wsPath}
                onChange={(e) => setWsPath(e.target.value)}
                placeholder="例如 /Users/dev/code/my-project（留空则在 Worker work_root 下自动分配独立目录）"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs"
              />
            </div>
          </div>

          {/* Models */}
          <div className="space-y-2.5">
            <div className="flex items-center justify-between">
              <div>
                <h3 className="text-xs font-semibold uppercase text-slate-500">工作流内嵌模型声明 (models，可选)</h3>
                <p className="text-[11px] text-slate-400">推荐优先使用独立 CLI Agent 或 AI 小助手；如需内嵌模型仅允许环境变量名</p>
              </div>
              <button
                type="button"
                onClick={() =>
                  setModelList((prev) => [
                    ...prev,
                    {
                      alias: `model_${prev.length + 1}`,
                      cfg: {
                        provider: 'openai_compatible',
                        model: 'gpt-4o-mini',
                        base_url: 'https://api.openai.com/v1',
                        api_key_env: 'OPENAI_API_KEY',
                      },
                    },
                  ])
                }
                className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
              >
                <Plus className="h-3.5 w-3.5" />
                添加模型
              </button>
            </div>

            {modelList.map((item, idx) => (
              <div key={idx} className="rounded-xl border border-slate-200 bg-slate-50 p-3 space-y-2">
                <div className="grid grid-cols-3 gap-2">
                  <input
                    value={item.alias}
                    onChange={(e) =>
                      setModelList((list) => list.map((x, i) => (i === idx ? { ...x, alias: e.target.value } : x)))
                    }
                    placeholder="别名 (如 analyst_llm)"
                    className="rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs"
                  />
                  <select
                    value={item.cfg.provider}
                    onChange={(e) =>
                      setModelList((list) =>
                        list.map((x, i) =>
                          i === idx ? { ...x, cfg: { ...x.cfg, provider: e.target.value as ModelProvider } } : x,
                        ),
                      )
                    }
                    className="rounded-md border border-slate-300 bg-white px-2.5 py-1.5 text-xs"
                  >
                    <option value="anthropic">anthropic</option>
                    <option value="openai_compatible">openai_compatible</option>
                    <option value="huggingface">huggingface</option>
                  </select>
                  <div className="flex gap-1.5">
                    <input
                      value={item.cfg.api_key_env || ''}
                      onChange={(e) =>
                        setModelList((list) =>
                          list.map((x, i) => (i === idx ? { ...x, cfg: { ...x.cfg, api_key_env: e.target.value } } : x)),
                        )
                      }
                      placeholder="API Key 环境变量名"
                      className="flex-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs"
                    />
                    <button
                      type="button"
                      onClick={() => setModelList((list) => list.filter((_, i) => i !== idx))}
                      className="rounded-md border border-rose-200 px-2 text-rose-500 hover:bg-rose-50"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <input
                    value={item.cfg.model}
                    onChange={(e) =>
                      setModelList((list) =>
                        list.map((x, i) => (i === idx ? { ...x, cfg: { ...x.cfg, model: e.target.value } } : x)),
                      )
                    }
                    placeholder="模型 ID"
                    className="rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs"
                  />
                  <input
                    value={item.cfg.base_url || ''}
                    onChange={(e) =>
                      setModelList((list) =>
                        list.map((x, i) =>
                          i === idx ? { ...x, cfg: { ...x.cfg, base_url: e.target.value || undefined } } : x,
                        ),
                      )
                    }
                    placeholder="Base URL（可选）"
                    className="rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs"
                  />
                </div>
              </div>
            ))}
          </div>

          {/* Default Params */}
          <div className="space-y-2">
            <div className="flex items-center justify-between">
              <h3 className="text-xs font-semibold uppercase text-slate-500">默认运行参数 (params)</h3>
              <button
                type="button"
                onClick={() =>
                  setParamList((p) => [...p, { key: '', rawText: '', origValue: '', dirty: true, wasNonString: false }])
                }
                className="inline-flex items-center gap-1 text-xs font-medium text-indigo-600"
              >
                <Plus className="h-3.5 w-3.5" />
                添加参数
              </button>
            </div>
            {paramList.map((p, idx) => (
              <div key={idx} className="flex items-center gap-2">
                <input
                  value={p.key}
                  onChange={(e) => setParamList((l) => l.map((x, i) => (i === idx ? { ...x, key: e.target.value } : x)))}
                  placeholder="参数名 (如 deploy_env)"
                  className="w-1/3 rounded-md border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
                <input
                  value={p.rawText}
                  onChange={(e) =>
                    setParamList((l) =>
                      l.map((x, i) => (i === idx ? { ...x, rawText: e.target.value, dirty: true } : x)),
                    )
                  }
                  placeholder="默认值（支持字符串或 JSON：true/123/{}/[]）"
                  className="flex-1 rounded-md border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
                <button
                  type="button"
                  onClick={() => setParamList((l) => l.filter((_, i) => i !== idx))}
                  className="text-slate-400 hover:text-rose-600"
                >
                  <Trash2 className="h-4 w-4" />
                </button>
              </div>
            ))}
          </div>

          {/* Top-level Outputs */}
          <div className="space-y-2">
            <div className="flex items-center justify-between">
              <h3 className="text-xs font-semibold uppercase text-slate-500">顶层导出产物 (outputs)</h3>
              <button
                type="button"
                onClick={() => setOutputList((o) => [...o, { key: '', value: '' }])}
                className="inline-flex items-center gap-1 text-xs font-medium text-indigo-600"
              >
                <Plus className="h-3.5 w-3.5" />
                添加导出项
              </button>
            </div>
            {outputList.map((o, idx) => (
              <div key={idx} className="flex items-center gap-2">
                <input
                  value={o.key}
                  onChange={(e) =>
                    setOutputList((l) => l.map((x, i) => (i === idx ? { ...x, key: e.target.value } : x)))
                  }
                  placeholder="导出键 (如 spec)"
                  className="w-1/3 rounded-md border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
                <input
                  value={o.value}
                  onChange={(e) =>
                    setOutputList((l) => l.map((x, i) => (i === idx ? { ...x, value: e.target.value } : x)))
                  }
                  placeholder="${steps.clarify_spec.outputs.spec_path}"
                  className="flex-1 rounded-md border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                />
                <button
                  type="button"
                  onClick={() => setOutputList((l) => l.filter((_, i) => i !== idx))}
                  className="text-slate-400 hover:text-rose-600"
                >
                  <Trash2 className="h-4 w-4" />
                </button>
              </div>
            ))}
          </div>
        </div>

        <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600 hover:bg-slate-50"
          >
            取消
          </button>
          <button
            type="button"
            onClick={handleConfirm}
            className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            应用配置
          </button>
        </div>
      </div>
    </div>
  )
}
