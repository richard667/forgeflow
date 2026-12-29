import { ExternalLink, FileText, FolderGit2, GitBranch, RefreshCw, Search } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import { DeliveryStatusBadge, StatusBadge } from '../components/StatusBadge'
import type { ProjectDTO, RunSummary } from '../types/workflow'

export function RunHistoryPage() {
  const navigate = useNavigate()
  const [runs, setRuns] = useState<RunSummary[]>([])
  const [projects, setProjects] = useState<ProjectDTO[]>([])
  const [total, setTotal] = useState(0)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const [projectFilter, setProjectFilter] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [keyword, setKeyword] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  useEffect(() => {
    api
      .listProjects()
      .then((res) => setProjects(res.items || []))
      .catch(() => {})
  }, [])

  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const res = await api.listRuns({
        project_id: projectFilter ? Number(projectFilter) : undefined,
        status: statusFilter || undefined,
        keyword: keyword.trim() || undefined,
        page: pageNumber,
        page_size: pageSize,
      })
      setRuns(res.items || [])
      setTotal(res.total || 0)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载运行历史失败')
    } finally {
      setLoading(false)
    }
  }, [projectFilter, statusFilter, keyword, pageNumber, pageSize])

  useEffect(() => {
    void load()
  }, [load])

  const formatDuration = (start?: string, end?: string) => {
    if (!start) return '-'
    const s = new Date(start).getTime()
    const e = end ? new Date(end).getTime() : Date.now()
    const sec = Math.max(0, Math.round((e - s) / 1000))
    if (sec < 60) return `${sec}s`
    return `${Math.floor(sec / 60)}m ${sec % 60}s`
  }

  return (
    <div className="mx-auto max-w-7xl p-6">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-bold text-slate-900">运行历史</h1>
          <p className="mt-0.5 text-sm text-slate-500">
            查看各项目仓库与 Spec 的并行执行实例、审批状态与 Git 分支交付进度
          </p>
        </div>

        <button
          type="button"
          onClick={() => void load()}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3.5 py-2 text-sm font-medium text-slate-700 shadow-2xs hover:bg-slate-50"
        >
          <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
          刷新记录
        </button>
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
            placeholder="按 Run ID、工作流名称、Key 或触发人筛选..."
            className="w-full rounded-lg border border-slate-200 py-1.5 pr-3 pl-9 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>

        <select
          aria-label="按项目筛选"
          value={projectFilter}
          onChange={(e) => {
            setProjectFilter(e.target.value)
            setPageNumber(1)
          }}
          className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-sm text-slate-700 focus:border-indigo-500 focus:outline-none"
        >
          <option value="">全部项目</option>
          {projects.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>

        <select
          aria-label="按状态筛选"
          value={statusFilter}
          onChange={(e) => {
            setStatusFilter(e.target.value)
            setPageNumber(1)
          }}
          className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-sm text-slate-700 focus:border-indigo-500 focus:outline-none"
        >
          <option value="">全部状态</option>
          <option value="pending">待执行 (pending)</option>
          <option value="running">运行中 (running)</option>
          <option value="waiting_approval">待人工审批 (waiting_approval)</option>
          <option value="succeeded">已成功 (succeeded)</option>
          <option value="failed">已失败 (failed)</option>
          <option value="cancelled">已取消 (cancelled)</option>
        </select>
      </div>

      {error && (
        <div className="mb-4 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>
      )}

      <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-2xs">
        <table className="min-w-full divide-y divide-slate-200 text-left text-sm">
          <thead className="bg-slate-50 text-xs font-semibold uppercase text-slate-500">
            <tr>
              <th className="px-4 py-3">Run ID</th>
              <th className="px-4 py-3">工作流 / 项目 / Spec</th>
              <th className="px-4 py-3">状态 / 交付</th>
              <th className="px-4 py-3">触发人</th>
              <th className="px-4 py-3">耗时</th>
              <th className="px-4 py-3">创建时间</th>
              <th className="px-4 py-3 text-right">操作</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100">
            {loading ? (
              <tr>
                <td colSpan={7} className="px-4 py-10 text-center text-slate-400">
                  正在加载运行历史...
                </td>
              </tr>
            ) : runs.length === 0 ? (
              <tr>
                <td colSpan={7} className="px-4 py-10 text-center text-slate-400">
                  暂无符合条件的运行记录
                </td>
              </tr>
            ) : (
              runs.map((r) => (
                <tr key={r.id} className="hover:bg-slate-50/70">
                  <td className="px-4 py-3 font-mono font-semibold text-indigo-700">#{r.id}</td>
                  <td className="px-4 py-3">
                    <div className="font-medium text-slate-900">
                      {r.workflow_name}{' '}
                      <span className="font-mono text-xs font-normal text-slate-400">
                        ({r.workflow_key} · v{r.workflow_version})
                      </span>
                    </div>
                    <div className="mt-1 flex flex-wrap items-center gap-2 text-xs text-slate-500">
                      {r.project_name && (
                        <span className="inline-flex items-center gap-1 rounded bg-slate-100 px-1.5 py-0.5 text-slate-700">
                          <FolderGit2 className="h-3 w-3 text-indigo-600" />
                          {r.project_name}
                        </span>
                      )}
                      {r.spec_path && (
                        <span className="inline-flex items-center gap-1 font-mono text-[11px] text-teal-700">
                          <FileText className="h-3 w-3" />
                          {r.spec_path}
                        </span>
                      )}
                      {r.branch_name && (
                        <span className="inline-flex items-center gap-1 font-mono text-[11px] text-slate-500">
                          <GitBranch className="h-3 w-3" />
                          {r.branch_name}
                        </span>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-3">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge status={r.status} />
                      {r.workspace_mode === 'git_worktree' && <DeliveryStatusBadge status={r.delivery_status} />}
                    </div>
                    {r.error_message && (
                      <div className="mt-1 max-w-[260px] truncate text-xs text-rose-600" title={r.error_message}>
                        {r.error_message}
                      </div>
                    )}
                  </td>
                  <td className="px-4 py-3 text-xs text-slate-600">
                    <div>{r.trigger_type}</div>
                    <div className="text-slate-400">{r.triggered_by}</div>
                  </td>
                  <td className="px-4 py-3 font-mono text-xs text-slate-600">
                    {formatDuration(r.started_at, r.finished_at)}
                  </td>
                  <td className="px-4 py-3 text-xs text-slate-500">{new Date(r.created_at).toLocaleString()}</td>
                  <td className="px-4 py-3 text-right">
                    <button
                      type="button"
                      onClick={() => navigate(`/runs/${r.id}`)}
                      className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-indigo-50 hover:text-indigo-700"
                    >
                      查看详情
                      <ExternalLink className="h-3.5 w-3.5" />
                    </button>
                  </td>
                </tr>
              ))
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
    </div>
  )
}
