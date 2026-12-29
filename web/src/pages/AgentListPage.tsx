import { BookOpen, Bot, Cpu, Pencil, Plus, Search, Server, ShieldCheck, Terminal, Trash2, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import type {
  AgentDTO,
  AgentPermissionMode,
  AgentUpsertPayload,
  SkillDTO,
  WorkerDTO,
} from '../types/workflow'

const PERM_LABELS: Record<AgentPermissionMode, string> = {
  readonly: '只读分析 (readonly)',
  write_paths: '限定目录写入 (write_paths)',
  full_auto: '全自动执行 (full_auto)',
}

// R35: 使用与 JSON 兼容的双引号转义序列化，确保含空格、反斜线（如 C:\work\repo）、引号或换行符的参数编辑前后完全互逆。
function formatShellArgs(args: string[]): string {
  return args
    .map((arg) => (/[\s"'\\\n\r\t]/.test(arg) ? JSON.stringify(arg) : arg))
    .join(' ')
}

function parseShellArgs(raw: string): string[] {
  const result: string[] = []
  let cur = ''
  let inToken = false
  let quote: '"' | "'" | null = null
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i]
    if (quote === '"') {
      if (ch === '\\' && i + 1 < raw.length) {
        const next = raw[i + 1]
        if (next === 'n') {
          cur += '\n'
          i++
          continue
        }
        if (next === 'r') {
          cur += '\r'
          i++
          continue
        }
        if (next === 't') {
          cur += '\t'
          i++
          continue
        }
        if (next === 'b') {
          cur += '\b'
          i++
          continue
        }
        if (next === 'f') {
          cur += '\f'
          i++
          continue
        }
        if (next === '\\' || next === '"' || next === '/') {
          cur += next
          i++
          continue
        }
        if (next === 'u' && i + 5 < raw.length && /^[0-9a-fA-F]{4}$/.test(raw.slice(i + 2, i + 6))) {
          cur += String.fromCharCode(parseInt(raw.slice(i + 2, i + 6), 16))
          i += 5
          continue
        }
        cur += next
        i++
        continue
      }
      if (ch === '"') {
        quote = null
        continue
      }
      cur += ch
      continue
    }
    if (quote === "'") {
      if (ch === "'") {
        quote = null
        continue
      }
      cur += ch
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      inToken = true
      continue
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        result.push(cur)
        cur = ''
        inToken = false
      }
      continue
    }
    cur += ch
    inToken = true
  }
  if (inToken) result.push(cur)
  return result
}

const EMPTY_FORM: AgentUpsertPayload = {
  name: '',
  description: '',
  binding_mode: 'pinned',
  worker_id: null,
  cli_type: '',
  node_labels: [],
  skill_keys: [],
  agents_md: '',
  system_prompt: '',
  permission_mode: 'write_paths',
  extra_args: [],
}

export function AgentListPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const [agents, setAgents] = useState<AgentDTO[]>([])
  const [workers, setWorkers] = useState<WorkerDTO[]>([])
  const [skills, setSkills] = useState<SkillDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const [keyword, setKeyword] = useState('')
  const [cliFilter, setCliFilter] = useState('')
  const [workerFilter, setWorkerFilter] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const [modalOpen, setModalOpen] = useState(false)
  const [editingId, setEditingId] = useState<number | null>(null)
  const [editingKey, setEditingKey] = useState('')
  const [editingOriginalBinding, setEditingOriginalBinding] = useState<{ worker_id: number | null; cli_type: string } | null>(null)
  const [form, setForm] = useState<AgentUpsertPayload>(EMPTY_FORM)
  const [extraArgsInput, setExtraArgsInput] = useState('')
  const [extraArgsDirty, setExtraArgsDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const [modalError, setModalError] = useState('')

  const loadAll = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const [aRes, wRes, sRes] = await Promise.all([
        api.listAllAgents(),
        api.listAllWorkers().catch(() => ({ items: [], total: 0 })),
        api.listAllSkills().catch(() => ({ items: [], total: 0 })),
      ])
      setAgents(aRes.items || [])
      setWorkers(wRes.items || [])
      setSkills(sRes.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载 CLI Agent 失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void loadAll()
  }, [loadAll])

  // 支持从「节点管理」点击「基于此 CLI 创建 Agent →」携带 worker_id & cli_type 预填弹窗
  useEffect(() => {
    const qWorker = searchParams.get('worker_id')
    const qCLI = searchParams.get('cli_type')
    if (qWorker || qCLI) {
      const wid = qWorker ? Number(qWorker) : null
      setEditingId(null)
      setEditingKey('')
      setEditingOriginalBinding(null)
      setForm({
        ...structuredClone(EMPTY_FORM),
        binding_mode: 'pinned',
        worker_id: wid,
        cli_type: qCLI || '',
        name: `${(qCLI || 'CLI').toUpperCase()} 研发 Agent`,
      })
      setExtraArgsInput('')
      setExtraArgsDirty(false)
      setModalError('')
      setModalOpen(true)
      setSearchParams({}, { replace: true })
    }
  }, [searchParams, setSearchParams])

  const allDiscoveredCLIs = useMemo(() => {
    const set = new Set<string>()
    for (const w of workers) {
      for (const rt of w.runtimes || []) {
        if (rt.cli_type) set.add(rt.cli_type)
      }
    }
    for (const a of agents) {
      if (a.cli_type) set.add(a.cli_type)
    }
    return Array.from(set).sort()
  }, [workers, agents])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return agents.filter((a) => {
      if (cliFilter && a.cli_type !== cliFilter) return false
      if (workerFilter && String(a.worker_id ?? '') !== workerFilter) return false
      if (!kw) return true
      return (
        a.key.toLowerCase().includes(kw) ||
        a.name.toLowerCase().includes(kw) ||
        a.description.toLowerCase().includes(kw) ||
        a.cli_type.toLowerCase().includes(kw) ||
        (a.worker_name || '').toLowerCase().includes(kw)
      )
    })
  }, [agents, keyword, cliFilter, workerFilter])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

  useEffect(() => {
    setPageNumber(1)
  }, [keyword, cliFilter, workerFilter, pageSize])

  const pickPreferredWorker = useCallback(() => {
    return (
      workers.find((w) => w.status === 'online' && w.runtimes.some((r) => r.available)) ||
      workers.find((w) => w.runtimes.some((r) => r.available)) ||
      workers[0] ||
      null
    )
  }, [workers])

  const openCreate = () => {
    setEditingId(null)
    setEditingKey('')
    setEditingOriginalBinding(null)
    const preferredWorker = pickPreferredWorker()
    const firstCLI = preferredWorker?.runtimes.find((r) => r.available)?.cli_type || ''
    setForm({
      ...structuredClone(EMPTY_FORM),
      binding_mode: 'pinned',
      worker_id: preferredWorker ? preferredWorker.id : null,
      cli_type: firstCLI,
    })
    setExtraArgsInput('')
    setExtraArgsDirty(false)
    setModalError('')
    setModalOpen(true)
  }

  const openEdit = (a: AgentDTO) => {
    setEditingId(a.id)
    setEditingKey(a.key)
    setEditingOriginalBinding({ worker_id: a.worker_id ?? null, cli_type: a.cli_type })
    // R35: 原样保留已绑定的 worker_id、cli_type 与 extra_args，不在原 CLI 暂时不可用时静默切换或破坏原数组。
    setForm({
      name: a.name,
      description: a.description,
      binding_mode: 'pinned',
      worker_id: a.worker_id ?? null,
      cli_type: a.cli_type,
      node_labels: [],
      skill_keys: a.skill_keys || [],
      agents_md: a.agents_md || '',
      system_prompt: a.system_prompt || '',
      permission_mode: a.permission_mode,
      extra_args: a.extra_args || [],
    })
    setExtraArgsInput(formatShellArgs(a.extra_args || []))
    setExtraArgsDirty(false)
    setModalError('')
    setModalOpen(true)
  }

  const toggleSkill = (key: string) => {
    setForm((prev) => {
      const exists = prev.skill_keys.includes(key)
      return {
        ...prev,
        skill_keys: exists ? prev.skill_keys.filter((k) => k !== key) : [...prev.skill_keys, key],
      }
    })
  }

  const selectedWorker = workers.find((w) => w.id === form.worker_id) || null
  const availableRuntimes = useMemo(
    () => (selectedWorker?.runtimes || []).filter((rt) => rt.available),
    [selectedWorker],
  )

  const handleWorkerChange = (nextWid: number | null) => {
    const w = workers.find((x) => x.id === nextWid)
    const avail = (w?.runtimes || []).filter((r) => r.available)
    const keepCurrent = avail.some((r) => r.cli_type === form.cli_type)
    setForm((p) => ({
      ...p,
      worker_id: nextWid,
      cli_type: keepCurrent ? p.cli_type : avail[0]?.cli_type || '',
    }))
  }

  const handleSave = async () => {
    if (!form.name.trim()) {
      setModalError('请填写 Agent 名称')
      return
    }
    if (!form.worker_id) {
      setModalError('请先选择目标 Worker 节点')
      return
    }
    const keepingOriginalBinding =
      editingId !== null &&
      editingOriginalBinding !== null &&
      form.worker_id === editingOriginalBinding.worker_id &&
      form.cli_type === editingOriginalBinding.cli_type
    if (!form.cli_type.trim() || (!keepingOriginalBinding && !availableRuntimes.some((r) => r.cli_type === form.cli_type))) {
      setModalError('请选择该节点上已发现且可用的 CLI 工具')
      return
    }
    setSaving(true)
    setModalError('')
    // R35: 编辑时若未修改 extra_args 输入框，原样提交后端已有数组，避免任何不必要的解析改动。
    const extraArgs = editingId !== null && !extraArgsDirty ? form.extra_args : parseShellArgs(extraArgsInput)

    const payload: AgentUpsertPayload = {
      name: form.name.trim(),
      description: form.description,
      binding_mode: 'pinned',
      worker_id: form.worker_id,
      cli_type: form.cli_type,
      node_labels: [],
      skill_keys: form.skill_keys,
      agents_md: form.agents_md,
      system_prompt: form.system_prompt,
      permission_mode: form.permission_mode,
      extra_args: extraArgs,
    }
    try {
      if (editingId) {
        await api.updateAgent(editingId, payload)
      } else {
        await api.createAgent(payload)
      }
      setModalOpen(false)
      await loadAll()
    } catch (err) {
      setModalError(err instanceof ApiError ? err.message : '保存 CLI Agent 失败')
    } finally {
      setSaving(false)
    }
  }

  const handleDelete = async (a: AgentDTO) => {
    if (!window.confirm(`确认删除 CLI Agent「${a.name}」(${a.key}) 吗？`)) return
    try {
      await api.deleteAgent(a.id)
      await loadAll()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除失败')
    }
  }

  return (
    <div className="mx-auto max-w-7xl p-6 space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold text-slate-900">
            <Bot className="h-6 w-6 text-indigo-600" />
            Agent 管理（独立 CLI Agent）
          </h1>
          <p className="mt-1 text-sm text-slate-500">
            选择目标 Worker 节点及其已发现的 CLI 工具创建逻辑 Agent，绑定 Skills、AGENTS.md 与 System Prompt（直接复用宿主机 CLI 登录态，平台不托管 CLI 密钥）。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Link
            to="/workers"
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <Server className="h-4 w-4 text-slate-500" />
            查看发现的节点
          </Link>
          <button
            type="button"
            onClick={openCreate}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-4 w-4" />
            新建 CLI Agent
          </button>
        </div>
      </div>

      {error && <div className="rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>}

      {/* 过滤栏 */}
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 bg-white p-3.5 shadow-2xs">
        <div className="relative min-w-[220px] flex-1">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            placeholder="搜索 Agent 名称、节点或描述..."
            className="w-full rounded-lg border border-slate-200 py-2 pl-9 pr-3 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
        <select
          aria-label="按节点筛选"
          value={workerFilter}
          onChange={(e) => setWorkerFilter(e.target.value)}
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700"
        >
          <option value="">全部节点</option>
          {workers.map((w) => (
            <option key={w.id} value={String(w.id)}>
              {w.name} (#{w.id})
            </option>
          ))}
        </select>
        <select
          aria-label="按 CLI 工具筛选"
          value={cliFilter}
          onChange={(e) => setCliFilter(e.target.value)}
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700"
        >
          <option value="">全部 CLI 工具</option>
          {allDiscoveredCLIs.map((ct) => (
            <option key={ct} value={ct}>
              {ct}
            </option>
          ))}
        </select>
      </div>

      {/* CLI Agent 卡片列表 */}
      {loading ? (
        <div className="rounded-xl border border-slate-200 bg-white p-12 text-center text-sm text-slate-500">加载中...</div>
      ) : paged.length === 0 ? (
        <div className="rounded-xl border border-dashed border-slate-300 bg-white p-12 text-center">
          <Bot className="mx-auto h-10 w-10 text-slate-300" />
          <div className="mt-2 text-sm font-medium text-slate-700">暂无独立 CLI Agent</div>
          <p className="mt-1 text-xs text-slate-500">
            先在「节点管理」确认已发现本机/远程 CLI 工具，然后选择节点与 CLI 创建可复用的 Agent。
          </p>
        </div>
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {paged.map((a) => (
            <div key={a.id} className="flex flex-col justify-between rounded-xl border border-slate-200 bg-white p-5 shadow-2xs">
              <div>
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-base font-bold text-slate-900">{a.name}</span>
                      <span className="inline-flex items-center gap-1 rounded-full bg-teal-50 px-2.5 py-0.5 font-mono text-xs font-semibold text-teal-700">
                        <Terminal className="h-3 w-3" />
                        {a.cli_type}
                      </span>
                      <span className="inline-flex items-center gap-1 rounded-full bg-indigo-50 px-2 py-0.5 text-[11px] font-medium text-indigo-700">
                        <Server className="h-3 w-3" />
                        节点: {a.worker_name || `#${a.worker_id}`}
                      </span>
                    </div>
                    <div className="mt-0.5 font-mono text-xs text-slate-500">{a.key}</div>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => openEdit(a)}
                      className="rounded-lg border border-slate-200 p-1.5 text-slate-600 hover:bg-slate-50"
                      title="编辑"
                    >
                      <Pencil className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDelete(a)}
                      className="rounded-lg border border-rose-200 p-1.5 text-rose-600 hover:bg-rose-50"
                      title="删除"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>

                {a.description && <p className="mt-2 text-xs text-slate-600">{a.description}</p>}

                {/* 绑定的 Skills */}
                <div className="mt-3 flex flex-wrap items-center gap-1.5">
                  <span className="inline-flex items-center gap-1 text-[11px] font-medium text-slate-500">
                    <BookOpen className="h-3.5 w-3.5 text-indigo-400" />
                    Skills:
                  </span>
                  {a.skill_keys?.length ? (
                    a.skill_keys.map((sk) => (
                      <span key={sk} className="rounded bg-indigo-50 px-2 py-0.5 font-mono text-[11px] text-indigo-700">
                        {sk}
                      </span>
                    ))
                  ) : (
                    <span className="text-[11px] text-slate-400">未绑定</span>
                  )}
                </div>

                {(a.agents_md || a.system_prompt) && (
                  <div className="mt-3 space-y-1.5 rounded-lg bg-slate-50 p-2.5 text-[11px] text-slate-600">
                    {a.agents_md && (
                      <div className="line-clamp-2">
                        <span className="font-semibold text-slate-700">AGENTS.md: </span>
                        {a.agents_md}
                      </div>
                    )}
                    {a.system_prompt && (
                      <div className="line-clamp-2">
                        <span className="font-semibold text-slate-700">System Prompt: </span>
                        {a.system_prompt}
                      </div>
                    )}
                  </div>
                )}
              </div>

              <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] text-slate-500">
                <span className="inline-flex items-center gap-1">
                  <ShieldCheck className="h-3.5 w-3.5 text-emerald-500" />
                  {PERM_LABELS[a.permission_mode] || a.permission_mode}
                </span>
                {a.extra_args?.length > 0 && (
                  <span className="truncate font-mono text-slate-400">args: {a.extra_args.join(' ')}</span>
                )}
              </div>
            </div>
          ))}
        </div>
      )}

      <Pagination
        total={filtered.length}
        pageNumber={pageNumber}
        pageSize={pageSize}
        onPageChange={setPageNumber}
        onPageSizeChange={setPageSize}
      />

      {/* 新建 / 编辑 CLI Agent 弹窗 */}
      {modalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[90vh] w-full max-w-3xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <div className="flex items-center gap-2">
                <h2 className="text-base font-bold text-slate-900">{editingId ? '编辑 CLI Agent' : '新建独立 CLI Agent'}</h2>
                {editingKey && (
                  <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-500">
                    ID: {editingKey}
                  </span>
                )}
              </div>
              <button type="button" onClick={() => setModalOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>

            {modalError && (
              <div
                role="alert"
                className="shrink-0 border-b border-rose-200 bg-rose-50 px-6 py-2.5 text-xs font-medium text-rose-700"
              >
                {modalError}
              </div>
            )}

            <div className="flex-1 space-y-4 overflow-y-auto p-6 text-sm">
              <div className="rounded-lg border border-teal-200 bg-teal-50/70 px-3.5 py-2.5 text-xs text-teal-900">
                独立 CLI Agent 直接驱动所选节点上已安装的命令行工具并复用宿主机登录态，无需在此配置外部 API Key。执行工作流时，其绑定的 Skills、AGENTS.md 与 System Prompt 将按次隔离注入工作区并在结束后无痕清理。
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Agent 名称 *</label>
                <input
                  value={form.name}
                  onChange={(e) => setForm((p) => ({ ...p, name: e.target.value }))}
                  placeholder="如 Go 后端编码 Claude（唯一 ID 将由系统自动随机生成）"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">描述</label>
                <input
                  value={form.description}
                  onChange={(e) => setForm((p) => ({ ...p, description: e.target.value }))}
                  placeholder="说明该 Agent 的职责与分工（同一个 CLI 可派生多个不同职责的 Agent）"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              {/* 固定节点与 CLI 选择（先选节点，再选节点上的 CLI 工具） */}
              <div className="rounded-xl border border-slate-200 bg-slate-50/70 p-4 space-y-3">
                <div>
                  <label className="mb-1 block text-xs font-semibold text-slate-700">1. 选择目标 Worker 节点 *</label>
                  <select
                    aria-label="目标 Worker 节点"
                    value={form.worker_id ?? ''}
                    onChange={(e) => handleWorkerChange(e.target.value ? Number(e.target.value) : null)}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                  >
                    <option value="">请选择节点...</option>
                    {workers.map((w) => (
                      <option key={w.id} value={w.id}>
                        {w.name} (#{w.id} · {w.status} · {w.runtimes.filter((r) => r.available).length} 个可用 CLI)
                      </option>
                    ))}
                  </select>
                </div>

                <div>
                  <label className="mb-1.5 block text-xs font-semibold text-slate-700">
                    2. 选择该节点上的 CLI 工具 *
                    {selectedWorker ? `（已发现 ${availableRuntimes.length} 个可用）` : ''}
                  </label>
                  {selectedWorker && selectedWorker.runtimes.length > 0 ? (
                    <div className="grid gap-2 sm:grid-cols-3">
                      {selectedWorker.runtimes.map((rt, idx) => {
                        const active = form.cli_type === rt.cli_type
                        return (
                          <button
                            key={`${rt.cli_type}-${idx}`}
                            type="button"
                            disabled={!rt.available}
                            onClick={() => setForm((p) => ({ ...p, cli_type: rt.cli_type }))}
                            className={`rounded-lg border p-2.5 text-left transition ${
                              !rt.available
                                ? 'cursor-not-allowed border-slate-200 bg-slate-100 opacity-60'
                                : active
                                  ? 'border-teal-500 bg-teal-50 ring-1 ring-teal-300'
                                  : 'border-slate-200 bg-white hover:border-teal-300 hover:bg-slate-50'
                            }`}
                          >
                            <div className="flex items-center justify-between gap-1">
                              <span className="inline-flex items-center gap-1 font-mono text-xs font-bold text-slate-900">
                                <Terminal className="h-3.5 w-3.5 text-teal-600" />
                                {rt.cli_type}
                              </span>
                              <span
                                className={`rounded-full px-1.5 py-0.5 text-[10px] font-medium ${
                                  rt.available ? 'bg-emerald-100 text-emerald-700' : 'bg-slate-200 text-slate-600'
                                }`}
                              >
                                {rt.available ? '可用' : '不可用'}
                              </span>
                            </div>
                            <div className="mt-1 truncate text-[10px] text-slate-500" title={rt.version}>
                              {rt.version || '-'}
                            </div>
                            <div className="truncate font-mono text-[10px] text-slate-400" title={rt.binary_path}>
                              {rt.binary_path || '-'}
                            </div>
                          </button>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="rounded-lg border border-dashed border-slate-300 bg-white px-3 py-2.5 text-xs text-slate-500">
                      {selectedWorker
                        ? '该节点暂未发现可用 CLI 工具，请先在目标节点安装 CLI 工具并确保节点在线上报。'
                        : '请先选择目标 Worker 节点。'}
                    </div>
                  )}
                </div>
              </div>

              {/* 绑定 Skills */}
              <div>
                <div className="mb-1.5 flex items-center justify-between">
                  <label className="text-xs font-medium text-slate-700">绑定平台 Skills（多选）</label>
                  <Link to="/skills" className="text-[11px] text-indigo-600 hover:underline">
                    去管理 Skill 库 →
                  </Link>
                </div>
                {skills.length === 0 ? (
                  <div className="rounded-lg border border-dashed border-slate-300 bg-slate-50 px-3 py-2 text-xs text-slate-500">
                    暂无可用 Skill，可先前往「Skill 管理」创建或导入。
                  </div>
                ) : (
                  <div className="flex flex-wrap gap-2 rounded-lg border border-slate-200 p-2.5">
                    {skills.map((sk) => {
                      const active = form.skill_keys.includes(sk.key)
                      return (
                        <button
                          key={sk.key}
                          type="button"
                          onClick={() => toggleSkill(sk.key)}
                          className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs font-medium transition ${
                            active
                              ? 'border-indigo-500 bg-indigo-50 text-indigo-700'
                              : 'border-slate-200 bg-white text-slate-600 hover:bg-slate-50'
                          }`}
                        >
                          <Cpu className="h-3 w-3" />
                          {sk.name}
                          <span className="font-mono text-[10px] opacity-70">({sk.key})</span>
                        </button>
                      )
                    })}
                  </div>
                )}
              </div>

              {/* AGENTS.md & System Prompt */}
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">AGENTS.md 仓库规则（执行时临时注入工作区）</label>
                <textarea
                  rows={4}
                  value={form.agents_md}
                  onChange={(e) => setForm((p) => ({ ...p, agents_md: e.target.value }))}
                  placeholder="# Project Rules&#10;严格遵循单向分层架构，所有改动先写测试..."
                  className="w-full rounded-lg border border-slate-300 p-2.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">System Prompt（通过 CLI 原生参数传入）</label>
                <textarea
                  rows={3}
                  value={form.system_prompt}
                  onChange={(e) => setForm((p) => ({ ...p, system_prompt: e.target.value }))}
                  placeholder="你是资深研发工程师，回答简洁准确..."
                  className="w-full rounded-lg border border-slate-300 p-2.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">非交互权限模式</label>
                  <select
                    value={form.permission_mode}
                    onChange={(e) => setForm((p) => ({ ...p, permission_mode: e.target.value as AgentPermissionMode }))}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                  >
                    <option value="readonly">只读分析 (readonly)</option>
                    <option value="write_paths">限定 write_paths 编码 (write_paths)</option>
                    <option value="full_auto">全自动执行 (full_auto)</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">额外 CLI 启动参数（空格分隔，可选）</label>
                  <input
                    value={extraArgsInput}
                    onChange={(e) => {
                      setExtraArgsInput(e.target.value)
                      setExtraArgsDirty(true)
                    }}
                    placeholder="如 --model sonnet --max-turns 10"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
              </div>
            </div>

            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setModalOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600"
              >
                取消
              </button>
              <button
                type="button"
                disabled={saving}
                onClick={() => void handleSave()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {saving ? '保存中...' : '保存 CLI Agent'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
