import { Plus, Trash2, X } from 'lucide-react'
import { useState } from 'react'
import type { ModelConfig, ModelProvider } from '../types/workflow'

interface GlobalSettingsModalProps {
  open: boolean
  workspace: string
  models: Record<string, ModelConfig>
  params: Record<string, unknown>
  outputs: Record<string, string>
  onClose: () => void
  onSave: (next: {
    workspace: string
    models: Record<string, ModelConfig>
    params: Record<string, unknown>
    outputs: Record<string, string>
  }) => void
}

export function GlobalSettingsModal({
  open,
  workspace,
  models,
  params,
  outputs,
  onClose,
  onSave,
}: GlobalSettingsModalProps) {
  const [ws, setWs] = useState(workspace)
  const [modelList, setModelList] = useState<Array<{ alias: string; cfg: ModelConfig }>>(
    Object.entries(models).map(([alias, cfg]) => ({ alias, cfg: { ...cfg } })),
  )
  const [paramList, setParamList] = useState<Array<{ key: string; value: string }>>(
    Object.entries(params).map(([key, value]) => ({ key, value: String(value ?? '') })),
  )
  const [outputList, setOutputList] = useState<Array<{ key: string; value: string }>>(
    Object.entries(outputs).map(([key, value]) => ({ key, value })),
  )

  if (!open) return null

  const handleConfirm = () => {
    const nextModels: Record<string, ModelConfig> = {}
    for (const item of modelList) {
      if (item.alias.trim()) nextModels[item.alias.trim()] = item.cfg
    }
    const nextParams: Record<string, unknown> = {}
    for (const item of paramList) {
      if (item.key.trim()) nextParams[item.key.trim()] = item.value
    }
    const nextOutputs: Record<string, string> = {}
    for (const item of outputList) {
      if (item.key.trim()) nextOutputs[item.key.trim()] = item.value
    }
    onSave({ workspace: ws.trim(), models: nextModels, params: nextParams, outputs: nextOutputs })
    onClose()
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
      <div className="flex max-h-[85vh] w-full max-w-3xl flex-col rounded-2xl bg-white shadow-xl">
        <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
          <h2 className="text-base font-bold text-slate-900">工作流全局配置（模型连接 / 默认参数 / 顶层产物）</h2>
          <button type="button" onClick={onClose} className="text-slate-400 hover:text-slate-600">
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="flex-1 space-y-6 overflow-y-auto p-6 text-sm">
          {/* Workspace */}
          <div>
            <label className="mb-1 block text-xs font-semibold uppercase text-slate-500">工作区路径（可选）</label>
            <input
              value={ws}
              onChange={(e) => setWs(e.target.value)}
              placeholder="留空则每次 Run 自动分配独立隔离工作目录"
              className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
            />
          </div>

          {/* Models */}
          <div className="space-y-2.5">
            <div className="flex items-center justify-between">
              <div>
                <h3 className="text-xs font-semibold uppercase text-slate-500">模型连接声明 (models)</h3>
                <p className="text-[11px] text-slate-400">仅允许填写 api_key_env 环境变量名，禁止明文密钥</p>
              </div>
              <button
                type="button"
                onClick={() =>
                  setModelList((prev) => [
                    ...prev,
                    {
                      alias: `model_${prev.length + 1}`,
                      cfg: {
                        provider: 'huggingface',
                        model: 'Qwen/Qwen2.5-Coder-32B-Instruct',
                        base_url: 'https://router.huggingface.co/v1',
                        api_key_env: 'HF_TOKEN',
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
                    placeholder="模型 ID (如 claude-sonnet-4-20250514)"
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
                onClick={() => setParamList((p) => [...p, { key: '', value: '' }])}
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
                  value={p.value}
                  onChange={(e) =>
                    setParamList((l) => l.map((x, i) => (i === idx ? { ...x, value: e.target.value } : x)))
                  }
                  placeholder="默认值"
                  className="flex-1 rounded-md border border-slate-300 px-2.5 py-1.5 text-xs"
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
