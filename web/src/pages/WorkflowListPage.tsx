import { Pencil, Play, Plus, RefreshCw, Search, Sparkles } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import { StatusBadge } from '../components/StatusBadge'
import type { WorkflowDTO } from '../types/workflow'
import { AI_DEV_WORKFLOW_TEMPLATE } from '../utils/graph'

export function WorkflowListPage() {
  const navigate = useNavigate()
  const [items, setItems] = useState<WorkflowDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [keyword, setKeyword] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const [createOpen, setCreateOpen] = useState(false)
  const [useAITemplate, setUseAITemplate] = useState(false)
  const [newKey, setNewKey] = useState('')
  const [newName, setNewName] = useState('')
  const [newDesc, setNewDesc] = useState('')
  const [creating, setCreating] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const list = await api.listAllWorkflows()
      setItems(list)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载工作流失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return items.filter((wf) => {
      if (statusFilter && wf.status !== statusFilter) return false
      if (kw && !wf.name.toLowerCase().includes(kw) && !wf.key.toLowerCase().includes(kw)) return false
      return true
    })
  }, [items, statusFilter, keyword])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

  const openCreateModal = (aiPreset: boolean) => {
    setUseAITemplate(aiPreset)
    const suffix = Math.floor(Date.now() / 1000) % 10000
    setNewKey(aiPreset ? `ai-delivery-${suffix}` : `workflow-${suffix}`)
    setNewName(aiPreset ? 'AI 端到端研发交付流' : '新建研发工作流')
    setNewDesc(aiPreset ? '需求对话写 Spec -> Spec Review -> 并行开发/测试方案 -> 双 Harness 并行编码 -> 部署测试' : '')
    setCreateOpen(true)
  }

  const handleCreate = async () => {
    if (!newKey.trim() || !newName.trim()) return
    setCreating(true)
    setError('')
    try {
      const wf = await api.createWorkflow({
        key: newKey.trim(),
        name: newName.trim(),
        description: newDesc.trim(),
        definition: useAITemplate ? AI_DEV_WORKFLOW_TEMPLATE : { schema_version: 'v1', steps: [] },
      })
      setCreateOpen(false)
      navigate(`/workflows/${wf.id}`)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '创建失败')
    } finally {
      setCreating(false)
    }
  }

  const handleQuickRun = async (wf: WorkflowDTO) => {
    try {
      const run = await api.createRun(wf.id, { trigger_type: 'manual', params: wf.definition?.params || {} })
      navigate(`/runs/${run.id}`)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '触发运行失败')
    }
  }

  return (
    <div className="mx-auto max-w-7xl p-6">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-bold text-slate-900">工作流模板</h1>
          <p className="mt-0.5 text-sm text-slate-500">通过拖拽画布构建多 Agent / Harness / 审批与部署流水线</p>
        </div>

        <div className="flex items-center gap-2.5">
          <button
            type="button"
            onClick={() => openCreateModal(true)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-200 bg-indigo-50 px-3.5 py-2 text-sm font-medium text-indigo-700 hover:bg-indigo-100"
          >
            <Sparkles className="h-4 w-4" />
            从 AI 三阶段模板创建
          </button>
          <button
            type="button"
            onClick={() => openCreateModal(false)}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-4 w-4" />
            新建空白工作流
          </button>
        </div>
      </div>

      <div className="mb-4 flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 bg-white p-3.5 shadow-2xs">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="pointer-events-none absolute top-2.5 left-3 h-4 w-4 text-slate-400" />
          <input
            type="text"
            value={keyword}
            onChange={(e) => {
              setKeyword(e.target.value)
              setPageNumber(1)
            }}
            placeholder="按名称或 Key 搜索..."
            className="w-full rounded-lg border border-slate-200 py-1.5 pr-3 pl-9 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
        <select
          value={statusFilter}
          onChange={(e) => {
            setStatusFilter(e.target.value)
            setPageNumber(1)
          }}
          className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-sm text-slate-700 focus:border-indigo-500 focus:outline-none"
        >
          <option value="">全部状态</option>
          <option value="draft">草稿 (draft)</option>
          <option value="active">已发布 (active)</option>
          <option value="archived">已归档 (archived)</option>
        </select>
        <button
          type="button"
          onClick={() => void load()}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 px-3 py-1.5 text-sm text-slate-600 hover:bg-slate-50"
        >
          <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
          刷新
        </button>
      </div>

      {error && (
        <div className="mb-4 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>
      )}

      <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-2xs">
        <table className="min-w-full divide-y divide-slate-200 text-left text-sm">
          <thead className="bg-slate-50 text-xs font-semibold uppercase text-slate-500">
            <tr>
              <th className="px-4 py-3">名称 / Key</th>
              <th className="px-4 py-3">状态</th>
              <th className="px-4 py-3">版本</th>
              <th className="px-4 py-3">步骤数</th>
              <th className="px-4 py-3">更新时间</th>
              <th className="px-4 py-3 text-right">操作</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100">
            {loading ? (
              <tr>
                <td colSpan={6} className="px-4 py-10 text-center text-slate-400">
                  正在加载工作流...
                </td>
              </tr>
            ) : paged.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-10 text-center text-slate-400">
                  暂无工作流，点击右上角创建一条新流水线
                </td>
              </tr>
            ) : (
              paged.map((wf) => (
                <tr key={wf.id} className="hover:bg-slate-50/70">
                  <td className="px-4 py-3">
                    <div className="font-semibold text-slate-900">{wf.name}</div>
                    <div className="font-mono text-xs text-slate-500">{wf.key}</div>
                  </td>
                  <td className="px-4 py-3">
                    <StatusBadge status={wf.status} />
                  </td>
                  <td className="px-4 py-3 font-mono text-xs text-slate-600">v{wf.version}</td>
                  <td className="px-4 py-3 text-slate-600">{wf.definition?.steps?.length ?? 0} 个节点</td>
                  <td className="px-4 py-3 text-xs text-slate-500">{new Date(wf.updated_at).toLocaleString()}</td>
                  <td className="px-4 py-3 text-right">
                    <div className="inline-flex items-center gap-2">
                      <button
                        type="button"
                        onClick={() => navigate(`/workflows/${wf.id}`)}
                        className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100"
                      >
                        <Pencil className="h-3.5 w-3.5" />
                        画布编排
                      </button>
                      {wf.status === 'active' && (
                        <button
                          type="button"
                          onClick={() => void handleQuickRun(wf)}
                          className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-emerald-700"
                        >
                          <Play className="h-3.5 w-3.5" />
                          运行
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>

        <Pagination
          total={filtered.length}
          pageNumber={pageNumber}
          pageSize={pageSize}
          onPageChange={setPageNumber}
          onPageSizeChange={setPageSize}
        />
      </div>

      {createOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="w-full max-w-md rounded-2xl bg-white p-6 shadow-xl">
            <h2 className="text-lg font-bold text-slate-900">
              {useAITemplate ? '从 AI 端到端交付模板新建' : '新建空白工作流'}
            </h2>
            <div className="mt-4 space-y-3">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">唯一 Key</label>
                <input
                  value={newKey}
                  onChange={(e) => setNewKey(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">名称</label>
                <input
                  value={newName}
                  onChange={(e) => setNewName(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">描述</label>
                <textarea
                  rows={2}
                  value={newDesc}
                  onChange={(e) => setNewDesc(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </div>
            <div className="mt-5 flex justify-end gap-2">
              <button
                type="button"
                onClick={() => setCreateOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600 hover:bg-slate-50"
              >
                取消
              </button>
              <button
                type="button"
                disabled={creating}
                onClick={() => void handleCreate()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {creating ? '创建中...' : '创建并进入画布'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
