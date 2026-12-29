import {
  Check,
  Copy,
  Cpu,
  Plus,
  RefreshCw,
  Search,
  Server,
  ShieldOff,
  Terminal,
  Trash2,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, ApiError, getStoredUser } from '../api/client'
import { Pagination } from '../components/Pagination'
import type { EnrollTokenDTO, WorkerDTO } from '../types/workflow'

function workerStatusBadge(status: WorkerDTO['status']) {
  switch (status) {
    case 'online':
      return <span className="inline-flex items-center gap-1 rounded-full bg-emerald-100 px-2.5 py-0.5 text-xs font-medium text-emerald-700"><span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />在线</span>
    case 'offline':
      return <span className="inline-flex items-center gap-1 rounded-full bg-amber-100 px-2.5 py-0.5 text-xs font-medium text-amber-700"><span className="h-1.5 w-1.5 rounded-full bg-amber-500" />离线</span>
    case 'revoked':
      return <span className="inline-flex items-center gap-1 rounded-full bg-rose-100 px-2.5 py-0.5 text-xs font-medium text-rose-700">已吊销</span>
  }
}

export function WorkerListPage() {
  const navigate = useNavigate()
  const isAdmin = getStoredUser()?.role === 'admin'
  const [workers, setWorkers] = useState<WorkerDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [keyword, setKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  // 接入远程节点弹窗状态
  const [enrollOpen, setEnrollOpen] = useState(false)
  const [enrollNote, setEnrollNote] = useState('')
  const [enrollLabels, setEnrollLabels] = useState('remote,linux')
  const [generating, setGenerating] = useState(false)
  const [generated, setGenerated] = useState<EnrollTokenDTO | null>(null)
  const [copiedField, setCopiedField] = useState<'cmd' | 'token' | null>(null)
  const [enrollError, setEnrollError] = useState('')

  const loadWorkers = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const res = await api.listAllWorkers()
      setWorkers(res.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载节点列表失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void loadWorkers()
  }, [loadWorkers])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return workers.filter((w) => {
      if (statusFilter && w.status !== statusFilter) return false
      if (!kw) return true
      return (
        w.name.toLowerCase().includes(kw) ||
        w.labels.some((l) => l.toLowerCase().includes(kw)) ||
        w.runtimes.some((rt) => rt.cli_type.toLowerCase().includes(kw))
      )
    })
  }, [workers, keyword, statusFilter])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

  useEffect(() => {
    setPageNumber(1)
  }, [keyword, statusFilter, pageSize])

  const handleGenerateToken = async () => {
    setGenerating(true)
    setEnrollError('')
    try {
      const labels = enrollLabels
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
      const res = await api.createWorkerEnrollToken({ note: enrollNote.trim(), labels })
      setGenerated(res)
    } catch (err) {
      setEnrollError(err instanceof ApiError ? err.message : '生成接入命令失败')
    } finally {
      setGenerating(false)
    }
  }

  const copyText = async (text: string, field: 'cmd' | 'token') => {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedField(field)
      setTimeout(() => setCopiedField(null), 2000)
    } catch {
      // ignore clipboard errors
    }
  }

  const handleRevoke = async (w: WorkerDTO) => {
    if (!window.confirm(`确认吊销节点「${w.name}」的凭证吗？吊销后该节点将无法上报心跳或领取任务。`)) return
    try {
      await api.revokeWorker(w.id)
      await loadWorkers()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '吊销失败')
    }
  }

  const handleDelete = async (w: WorkerDTO) => {
    if (!window.confirm(`确认删除节点「${w.name}」吗？`)) return
    try {
      await api.deleteWorker(w.id)
      await loadWorkers()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除失败')
    }
  }

  return (
    <div className="mx-auto max-w-7xl p-6 space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold text-slate-900">
            <Server className="h-6 w-6 text-indigo-600" />
            节点管理（Workers & CLI 自动发现）
          </h1>
          <p className="mt-1 text-sm text-slate-500">
            管理本地内置节点与远程 Worker 节点，自动扫描发现宿主机已安装的 Claude / Codex / OpenCode / Gemini 等 CLI 工具。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void loadWorkers()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <RefreshCw className="h-4 w-4" />
            刷新
          </button>
          {isAdmin && (
            <button
              type="button"
              onClick={() => {
                setGenerated(null)
                setEnrollNote('')
                setEnrollError('')
                setEnrollOpen(true)
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
            >
              <Plus className="h-4 w-4" />
              接入远程节点
            </button>
          )}
        </div>
      </div>

      {error && <div className="rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>}

      {/* 过滤栏 */}
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 bg-white p-3.5 shadow-2xs">
        <div className="relative min-w-[240px] flex-1">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            placeholder="搜索节点名称、标签或 CLI 类型..."
            className="w-full rounded-lg border border-slate-200 py-2 pl-9 pr-3 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
        <select
          value={statusFilter}
          onChange={(e) => setStatusFilter(e.target.value)}
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700"
        >
          <option value="">全部状态</option>
          <option value="online">在线 (online)</option>
          <option value="offline">离线 (offline)</option>
          <option value="revoked">已吊销 (revoked)</option>
        </select>
      </div>

      {/* 节点卡片列表 */}
      {loading ? (
        <div className="rounded-xl border border-slate-200 bg-white p-12 text-center text-sm text-slate-500">
          正在加载节点与 CLI 发现信息...
        </div>
      ) : paged.length === 0 ? (
        <div className="rounded-xl border border-dashed border-slate-300 bg-white p-12 text-center">
          <Server className="mx-auto h-10 w-10 text-slate-300" />
          <div className="mt-2 text-sm font-medium text-slate-700">暂无匹配节点</div>
          <p className="mt-1 text-xs text-slate-500">点击右上角「接入远程节点」生成一次性接入命令即可注册新 Worker。</p>
        </div>
      ) : (
        <div className="space-y-4">
          {paged.map((w) => {
            const osName = String(w.host_info?.os || '-')
            const arch = String(w.host_info?.arch || '-')
            const hostname = String(w.host_info?.hostname || '-')
            return (
              <div key={w.id} className="rounded-xl border border-slate-200 bg-white p-5 shadow-2xs">
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-base font-bold text-slate-900">{w.name}</span>
                      <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-xs text-slate-500">#{w.id}</span>
                      {workerStatusBadge(w.status)}
                      {w.is_builtin && (
                        <span className="rounded-full bg-indigo-50 px-2.5 py-0.5 text-xs font-medium text-indigo-700">
                          内置本地节点
                        </span>
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-3 text-xs text-slate-500">
                      <span>系统：{osName} / {arch}</span>
                      <span>主机：{hostname}</span>
                      <span>并发槽位：{w.active_tasks ?? 0} / {w.max_concurrency ?? 4}</span>
                      <span className="font-mono">工作根目录：{w.work_root || '-'}</span>
                      <span>最近心跳：{new Date(w.last_heartbeat_at).toLocaleString()}</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-1.5 pt-1 text-xs">
                      <span className="text-slate-500">允许仓库根目录 (allowed_roots)：</span>
                      {w.allowed_roots?.length ? (
                        w.allowed_roots.map((root) => (
                          <span key={root} className="rounded-md bg-emerald-50 px-2 py-0.5 font-mono text-[11px] text-emerald-700">
                            {root}
                          </span>
                        ))
                      ) : (
                        <span className="rounded-md bg-amber-50 px-2 py-0.5 text-[11px] text-amber-700">
                          未配置（需配置 allowed_roots 后方可登记 Project）
                        </span>
                      )}
                    </div>
                    {w.labels.length > 0 && (
                      <div className="flex flex-wrap gap-1.5 pt-1">
                        {w.labels.map((lb) => (
                          <span key={lb} className="rounded-md bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-600">
                            {lb}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  {isAdmin && (
                    <div className="flex items-center gap-2">
                      {!w.revoked && !w.is_builtin && (
                        <button
                          type="button"
                          onClick={() => void handleRevoke(w)}
                          className="inline-flex items-center gap-1 rounded-lg border border-amber-200 bg-amber-50 px-2.5 py-1.5 text-xs font-medium text-amber-700 hover:bg-amber-100"
                        >
                          <ShieldOff className="h-3.5 w-3.5" />
                          吊销凭证
                        </button>
                      )}
                      {!w.is_builtin && (
                        <button
                          type="button"
                          onClick={() => void handleDelete(w)}
                          className="inline-flex items-center gap-1 rounded-lg border border-rose-200 px-2.5 py-1.5 text-xs font-medium text-rose-600 hover:bg-rose-50"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                          删除
                        </button>
                      )}
                    </div>
                  )}
                </div>

                {/* 发现的 CLI Runtime 清单 */}
                <div className="mt-4 border-t border-slate-100 pt-3.5">
                  <div className="mb-2 flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wide text-slate-500">
                    <Cpu className="h-3.5 w-3.5 text-indigo-500" />
                    自动发现的 CLI 工具（{w.runtimes.length}）
                  </div>
                  {w.runtimes.length === 0 ? (
                    <div className="rounded-lg bg-slate-50 px-3 py-2 text-xs text-slate-500">
                      未在该节点 PATH 中探测到 claude / codex / opencode / gemini 标准 CLI。
                    </div>
                  ) : (
                    <div className="grid gap-2.5 sm:grid-cols-2 lg:grid-cols-3">
                      {w.runtimes.map((rt, idx) => (
                        <div
                          key={`${rt.cli_type}-${idx}`}
                          className="flex flex-col justify-between rounded-lg border border-slate-200 bg-slate-50/70 p-3"
                        >
                          <div>
                            <div className="flex items-center justify-between gap-2">
                              <span className="inline-flex items-center gap-1.5 font-mono text-sm font-bold text-slate-900">
                                <Terminal className="h-3.5 w-3.5 text-teal-600" />
                                {rt.cli_type}
                              </span>
                              <span
                                className={`rounded-full px-2 py-0.5 text-[10px] font-medium ${
                                  rt.available ? 'bg-emerald-100 text-emerald-700' : 'bg-slate-200 text-slate-600'
                                }`}
                              >
                                {rt.available ? '可用' : '不可用'}
                              </span>
                            </div>
                            <div className="mt-1 truncate font-mono text-[11px] text-slate-500" title={rt.binary_path}>
                              {rt.binary_path || '-'}
                            </div>
                            <div className="mt-0.5 truncate text-[11px] text-slate-500">版本：{rt.version || '-'}</div>
                          </div>
                          {rt.available && !w.revoked && (
                            <button
                              type="button"
                              onClick={() => navigate(`/agents?pinned_worker_id=${w.id}&cli_type=${encodeURIComponent(rt.cli_type)}`)}
                              className="mt-2.5 w-full rounded-md border border-indigo-200 bg-white px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-50"
                            >
                              基于此 CLI 创建 Agent →
                            </button>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}

      <Pagination
        total={filtered.length}
        pageNumber={pageNumber}
        pageSize={pageSize}
        onPageChange={setPageNumber}
        onPageSizeChange={setPageSize}
      />

      {/* 接入远程节点弹窗 */}
      {enrollOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="w-full max-w-xl rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <h2 className="text-base font-bold text-slate-900">接入远程 Worker 节点</h2>
              <button type="button" onClick={() => setEnrollOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>
            <div className="space-y-4 p-6 text-sm">
              {enrollError && (
                <div role="alert" className="rounded-lg border border-rose-200 bg-rose-50 px-3.5 py-2.5 text-xs text-rose-700">
                  {enrollError}
                </div>
              )}
              {!generated ? (
                <>
                  <p className="text-xs text-slate-500">
                    生成一次性接入 Token（15 分钟有效，用完即焚）。在目标机器上执行生成的命令后，Worker 会自动扫描本机 CLI 并注册上线。
                  </p>
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">节点备注（可选）</label>
                    <input
                      value={enrollNote}
                      onChange={(e) => setEnrollNote(e.target.value)}
                      placeholder="例如：测试环境 GPU 构建机"
                      className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">预设节点标签（逗号分隔）</label>
                    <input
                      value={enrollLabels}
                      onChange={(e) => setEnrollLabels(e.target.value)}
                      placeholder="例如：mac,arm64,gpu"
                      className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-sm focus:border-indigo-500 focus:outline-none"
                    />
                  </div>
                  <div className="flex justify-end gap-2 pt-2">
                    <button
                      type="button"
                      onClick={() => setEnrollOpen(false)}
                      className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600"
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      disabled={generating}
                      onClick={() => void handleGenerateToken()}
                      className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
                    >
                      {generating ? '生成中...' : '生成一次性接入命令'}
                    </button>
                  </div>
                </>
              ) : (
                <>
                  <div className="rounded-lg border border-emerald-200 bg-emerald-50 p-3 text-xs text-emerald-800">
                    一次性接入 Token 已生成，有效期至 {new Date(generated.expires_at).toLocaleString()}。请立即复制，关闭后将不再显示明文。
                  </div>
                  <div>
                    <div className="mb-1 flex items-center justify-between text-xs font-medium text-slate-700">
                      <span>在目标机器运行以下启动命令：</span>
                      <button
                        type="button"
                        onClick={() => void copyText(generated.install_command, 'cmd')}
                        className="inline-flex items-center gap-1 text-indigo-600 hover:underline"
                      >
                        {copiedField === 'cmd' ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                        {copiedField === 'cmd' ? '已复制' : '复制命令'}
                      </button>
                    </div>
                    <pre className="overflow-x-auto rounded-lg bg-slate-900 p-3 font-mono text-xs text-emerald-300">
                      {generated.install_command}
                    </pre>
                  </div>
                  <div>
                    <div className="mb-1 flex items-center justify-between text-xs font-medium text-slate-700">
                      <span>一次性 Token：</span>
                      <button
                        type="button"
                        onClick={() => void copyText(generated.token, 'token')}
                        className="inline-flex items-center gap-1 text-indigo-600 hover:underline"
                      >
                        {copiedField === 'token' ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                        {copiedField === 'token' ? '已复制' : '复制 Token'}
                      </button>
                    </div>
                    <div className="rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 font-mono text-xs text-slate-700 break-all">
                      {generated.token}
                    </div>
                  </div>
                  <div className="flex justify-end gap-2 pt-2">
                    <button
                      type="button"
                      onClick={() => {
                        setEnrollOpen(false)
                        void loadWorkers()
                      }}
                      className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
                    >
                      完成并刷新列表
                    </button>
                  </div>
                </>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
