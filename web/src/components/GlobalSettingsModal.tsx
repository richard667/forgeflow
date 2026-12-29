import { FolderGit2, Plus, Trash2, X } from 'lucide-react'
import { useState } from 'react'
import type { ProjectDTO } from '../types/workflow'

interface GlobalSettingsModalProps {
  open: boolean
  defaultProjectId: number | null
  projects: ProjectDTO[]
  params: Record<string, unknown>
  outputs: Record<string, string>
  onClose: () => void
  onSave: (next: {
    defaultProjectId: number | null
    params: Record<string, unknown>
    outputs: Record<string, string>
  }) => void
}

export function GlobalSettingsModal({
  open,
  defaultProjectId,
  projects,
  params,
  outputs,
  onClose,
  onSave,
}: GlobalSettingsModalProps) {
  const [selectedProjectId, setSelectedProjectId] = useState<number | null>(defaultProjectId)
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

  const parseParamValue = (item: {
    rawText: string
    origValue: unknown
    dirty: boolean
    wasNonString: boolean
  }): unknown => {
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
    const nextParams: Record<string, unknown> = {}
    for (const item of paramList) {
      if (item.key.trim()) nextParams[item.key.trim()] = parseParamValue(item)
    }
    const nextOutputs: Record<string, string> = {}
    for (const item of outputList) {
      if (item.key.trim()) nextOutputs[item.key.trim()] = item.value
    }
    onSave({
      defaultProjectId: selectedProjectId,
      params: nextParams,
      outputs: nextOutputs,
    })
    onClose()
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
      <div className="flex max-h-[88vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
        <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
          <h2 className="text-base font-bold text-slate-900">工作流全局配置（默认项目 / 参数 / 导出产物）</h2>
          <button type="button" onClick={onClose} className="text-slate-400 hover:text-slate-600">
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="flex-1 space-y-6 overflow-y-auto p-6 text-sm">
          {/* 默认项目仓库（纯流程模板解耦 Worker 与路径） */}
          <div className="space-y-2.5 rounded-xl border border-indigo-200 bg-indigo-50/40 p-4">
            <div className="flex items-center gap-1.5 text-xs font-bold uppercase tracking-wide text-indigo-800">
              <FolderGit2 className="h-4 w-4" />
              默认项目仓库 (default_project_id · 可选)
            </div>
            <p className="text-[11px] leading-relaxed text-slate-600">
              工作流模板本身不硬编码 Worker 节点或仓库路径；同一套流程可复用于团队的多个 Project。此处仅设定触发 Run 时的默认预选项目。
            </p>
            <select
              value={selectedProjectId ?? ''}
              onChange={(e) => setSelectedProjectId(e.target.value ? Number(e.target.value) : null)}
              className="w-full rounded-lg border border-indigo-200 bg-white px-3 py-2 text-xs"
            >
              <option value="">不设置默认项目（每次触发 Run 时自选）</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.key}) · {p.worker_name} · {p.workspace_mode}
                </option>
              ))}
            </select>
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
            {paramList.length === 0 ? (
              <div className="text-xs text-slate-400">暂无默认参数；可在步骤中通过 {'${params.xxx}'} 引用</div>
            ) : (
              paramList.map((p, idx) => (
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
              ))
            )}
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
            {outputList.length === 0 ? (
              <div className="text-xs text-slate-400">暂无顶层导出产物</div>
            ) : (
              outputList.map((o, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <input
                    value={o.key}
                    onChange={(e) =>
                      setOutputList((l) => l.map((x, i) => (i === idx ? { ...x, key: e.target.value } : x)))
                    }
                    placeholder="导出键 (如 dev_plan)"
                    className="w-1/3 rounded-md border border-slate-300 px-2.5 py-1.5 font-mono text-xs"
                  />
                  <input
                    value={o.value}
                    onChange={(e) =>
                      setOutputList((l) => l.map((x, i) => (i === idx ? { ...x, value: e.target.value } : x)))
                    }
                    placeholder="${steps.write_dev_plan.outputs.plan_path}"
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
              ))
            )}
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
