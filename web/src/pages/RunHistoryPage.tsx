import { ExternalLink, RefreshCw, Search } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import { StatusBadge } from '../components/StatusBadge'
import type { RunSummary } from '../types/workflow'

export function RunHistoryPage() {
  const navigate = useNavigate()
  const [runs, setRuns] = useState<RunSummary[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const [statusFilter, setStatusFilter] = useState('')
  const [keyword, setKeyword] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      // 全量拉取运行历史，由前端按 pageSize 与 pageNumber 做本地分页
      const res = await api.listAllRuns()
      setRuns(res.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载运行历史失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return runs.filter((r) => {
      if (statusFilter && r.status !== statusFilter) return false
      if (
        kw &&
        !String(r.id).includes(kw) &&
        !r.workflow_name.toLowerCase().includes(kw) &&
        !r.workflow_key.toLowerCase().includes(kw) &&
        !r.triggered_by.toLowerCase().includes(kw)
      ) {
        return false
      }
      return true
    })
  }, [runs, statusFilter, keyword])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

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
            全量拉取所有工作流执行记录，支持前端按每页条数（pageSize）与页码（pageNumber）即时翻页与筛选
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
        <div className="relative flex-1 min-w-[220px]">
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
          <option value="waiting_input">待需求对话 (waiting_input)</option>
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
              <th className="px-4 py-3">工作流</th>
              <th className="px-4 py-3">状态</th>
              <th className="px-4 py-3">触发方式 / 触发人</th>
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
            ) : paged.length === 0 ? (
              <tr>
                <td colSpan={7} className="px-4 py-10 text-center text-slate-400">
                  暂无符合条件的运行记录
                </td>
              </tr>
            ) : (
              paged.map((r) => (
                <tr key={r.id} className="hover:bg-slate-50/70">
                  <td className="px-4 py-3 font-mono font-semibold text-indigo-700">#{r.id}</td>
                  <td className="px-4 py-3">
                    <div className="font-medium text-slate-900">{r.workflow_name}</div>
                    <div className="font-mono text-xs text-slate-500">
                      {r.workflow_key} · v{r.workflow_version}
                    </div>
                  </td>
                  <td className="px-4 py-3">
                    <StatusBadge status={r.status} />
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
          total={filtered.length}
          pageNumber={pageNumber}
          pageSize={pageSize}
          onPageChange={setPageNumber}
          onPageSizeChange={setPageSize}
        />
      </div>
    </div>
  )
}
