import { FolderGit2, Pencil, Play, Plus, RefreshCw, Search, Sparkles } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import { StatusBadge } from '../components/StatusBadge'
import { TriggerRunModal } from '../components/TriggerRunModal'
import type { AgentDTO, ProjectDTO, WorkflowDTO } from '../types/workflow'
import { buildAIDevWorkflowTemplate } from '../utils/graph'

export function WorkflowListPage() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const prefillProjectId = searchParams.get('project_id') ? Number(searchParams.get('project_id')) : null
  const prefillSpecPath = searchParams.get('spec_path') || ''
  const [items, setItems] = useState<WorkflowDTO[]>([])
  const [projects, setProjects] = useState<ProjectDTO[]>([])
  const [agents, setAgents] = useState<AgentDTO[]>([])
  const [total, setTotal] = useState(0)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [projectFilter, setProjectFilter] = useState('')
  const [keyword, setKeyword] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const [createOpen, setCreateOpen] = useState(false)
  const [useAITemplate, setUseAITemplate] = useState(false)
  const [newName, setNewName] = useState('')
  const [newDesc, setNewDesc] = useState('')
  const [newDefaultProjectId, setNewDefaultProjectId] = useState<number | null>(null)
  const [creating, setCreating] = useState(false)
  const [createError, setCreateError] = useState('')

  const [triggerWorkflow, setTriggerWorkflow] = useState<WorkflowDTO | null>(null)

  const projectMap = useMemo(() => new Map(projects.map((p) => [p.id, p])), [projects])

  const loadMeta = useCallback(async () => {
    const [projRes, agentRes] = await Promise.all([
      api.listProjects().catch(() => ({ items: [], total: 0 })),
      api.listAllAgents().catch(() => ({ items: [], total: 0 })),
    ])
    setProjects(projRes.items || [])
    setAgents(agentRes.items || [])
  }, [])

  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const res = await api.listWorkflows({
        status: statusFilter || undefined,
        project_id: projectFilter ? Number(projectFilter) : undefined,
        keyword: keyword.trim() || undefined,
        page: pageNumber,
        page_size: pageSize,
      })
      setItems(res.items || [])
      setTotal(res.total || 0)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载工作流失败')
    } finally {
      setLoading(false)
    }
  }, [statusFilter, projectFilter, keyword, pageNumber, pageSize])

  useEffect(() => {
    void loadMeta()
  }, [loadMeta])

  useEffect(() => {
    void load()
  }, [load])

  const openCreateModal = (aiPreset: boolean) => {
    setUseAITemplate(aiPreset)
    setNewName(aiPreset ? 'AI 端到端研发交付流' : '新建研发工作流')
    setNewDesc(
      aiPreset
        ? '纯 3 节点模板：并行只读设计方案 -> 人工审批（支持打回重跑）-> 线性编码与写测试 -> 命令验证'
        : '',
    )
    setNewDefaultProjectId(projects[0]?.id ?? null)
    setCreateError('')
    setCreateOpen(true)
  }

  const handleCreate = async () => {
    if (!newName.trim()) {
      setCreateError('请填写工作流名称')
      return
    }
    setCreating(true)
    setCreateError('')
    try {
      const writableAgent = agents.find((a) => a.permission_mode !== 'readonly') || agents[0]
      const wf = await api.createWorkflow({
        name: newName.trim(),
        description: newDesc.trim(),
        default_project_id: newDefaultProjectId,
        definition: useAITemplate
          ? buildAIDevWorkflowTemplate(writableAgent?.key || '')
          : { schema_version: 'v1', steps: [] },
      })
      setCreateOpen(false)
      navigate(`/workflows/${wf.id}`)
    } catch (err) {
      setCreateError(err instanceof ApiError ? err.message : '创建失败')
    } finally {
      setCreating(false)
    }
  }

  return (
    <div className="mx-auto max-w-7xl p-6">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-bold text-slate-900">工作流模板</h1>
          <p className="mt-0.5 text-sm text-slate-500">
            纯流程 3 节点编排（CLI Agent / Command / Approval），触发 Run 时按需绑定任意项目仓库与 Spec
          </p>
        </div>

        <div className="flex items-center gap-2.5">
          <button
            type="button"
            onClick={() => openCreateModal(true)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-200 bg-indigo-50 px-3.5 py-2 text-sm font-medium text-indigo-700 hover:bg-indigo-100"
          >
            <Sparkles className="h-4 w-4" />
            从 AI 交付模板创建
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
        <div className="relative min-w-[220px] flex-1">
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
          value={projectFilter}
          onChange={(e) => {
            setProjectFilter(e.target.value)
            setPageNumber(1)
          }}
          className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-sm text-slate-700 focus:border-indigo-500 focus:outline-none"
        >
          <option value="">全部默认项目</option>
          {projects.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>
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

      {prefillSpecPath && (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2 rounded-xl border border-teal-200 bg-teal-50 px-4 py-2.5 text-xs text-teal-900">
          <span>
            已从需求小助手带入 Spec：<span className="font-mono font-semibold">{prefillSpecPath}</span>
            {prefillProjectId && projectMap.get(prefillProjectId)
              ? ` · 项目：${projectMap.get(prefillProjectId)!.name}`
              : ''}
            （点击下方任意已发布工作流的「运行」将自动预填）
          </span>
          <button
            type="button"
            onClick={() => setSearchParams({})}
            className="text-teal-700 underline hover:text-teal-900"
          >
            清除预填
          </button>
        </div>
      )}

      {error && (
        <div className="mb-4 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>
      )}

      <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-2xs">
        <table className="min-w-full divide-y divide-slate-200 text-left text-sm">
          <thead className="bg-slate-50 text-xs font-semibold uppercase text-slate-500">
            <tr>
              <th className="px-4 py-3">名称 / Key</th>
              <th className="px-4 py-3">默认项目</th>
              <th className="px-4 py-3">状态</th>
              <th className="px-4 py-3">版本 / 节点</th>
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
            ) : items.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-10 text-center text-slate-400">
                  暂无工作流，点击右上角创建一条新流水线
                </td>
              </tr>
            ) : (
              items.map((wf) => {
                const defProj = wf.default_project_id ? projectMap.get(wf.default_project_id) : undefined
                return (
                  <tr key={wf.id} className="hover:bg-slate-50/70">
                    <td className="px-4 py-3">
                      <div className="font-semibold text-slate-900">{wf.name}</div>
                      <div className="font-mono text-xs text-slate-500">{wf.key}</div>
                    </td>
                    <td className="px-4 py-3 text-xs">
                      {defProj ? (
                        <span className="inline-flex items-center gap-1 rounded-md border border-indigo-100 bg-indigo-50 px-2 py-0.5 text-indigo-700">
                          <FolderGit2 className="h-3 w-3" />
                          {defProj.name}
                        </span>
                      ) : wf.default_project_id ? (
                        <span className="font-mono text-slate-500">Project #{wf.default_project_id}</span>
                      ) : (
                        <span className="text-slate-400">通用模板（运行时自选）</span>
                      )}
                    </td>
                    <td className="px-4 py-3">
                      <StatusBadge status={wf.status} />
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-600">
                      v{wf.version} · {wf.definition?.steps?.length ?? 0} 节点
                    </td>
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
                            onClick={() => setTriggerWorkflow(wf)}
                            className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-emerald-700"
                          >
                            <Play className="h-3.5 w-3.5" />
                            运行
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                )
              })
            )}
          </tbody>
        </table>

        <Pagination
          total={total}
          pageNumber={pageNumber}
          pageSize={pageSize}
          onPageChange={setPageNumber}
          onPageSizeChange={(nextSize) => {
            setPageSize(nextSize)
            setPageNumber(1)
          }}
        />
      </div>

      {/* 新建工作流弹窗 */}
      {createOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="w-full max-w-md rounded-2xl bg-white p-6 shadow-xl">
            <h2 className="text-lg font-bold text-slate-900">
              {useAITemplate ? '从 AI 端到端交付模板新建' : '新建空白工作流'}
            </h2>
            {createError && (
              <div role="alert" className="mt-3 rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700">
                {createError}
              </div>
            )}
            <div className="mt-4 space-y-3">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">工作流名称 *</label>
                <input
                  value={newName}
                  onChange={(e) => setNewName(e.target.value)}
                  placeholder="输入工作流名称（唯一 ID 自动生成）"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">默认项目仓库（可选）</label>
                <select
                  value={newDefaultProjectId ?? ''}
                  onChange={(e) => setNewDefaultProjectId(e.target.value ? Number(e.target.value) : null)}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs focus:border-indigo-500 focus:outline-none"
                >
                  <option value="">不设置（运行时自选项目仓库）</option>
                  {projects.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name} ({p.key})
                    </option>
                  ))}
                </select>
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

      {/* Project-bound 触发运行弹窗 */}
      <TriggerRunModal
        open={Boolean(triggerWorkflow)}
        workflow={triggerWorkflow}
        projects={projects}
        initialProjectId={prefillProjectId}
        initialSpecPath={prefillSpecPath}
        onClose={() => setTriggerWorkflow(null)}
        onTriggered={(runId) => {
          setTriggerWorkflow(null)
          navigate(`/runs/${runId}`)
        }}
      />
    </div>
  )
}
