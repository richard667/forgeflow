import { BookOpen, Bot, Cpu, Globe, Pencil, Plus, Search, Server, ShieldCheck, Terminal, Trash2, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import type {
  AgentDTO,
  AgentPermissionMode,
  AgentUpsertPayload,
  SkillDTO,
  StandardCLIType,
  WorkerDTO,
} from '../types/workflow'

const STANDARD_CLIS: Array<{ type: StandardCLIType; label: string; desc: string }> = [
  { type: 'claude', label: 'claude', desc: 'Claude Code CLI' },
  { type: 'codex', label: 'codex', desc: 'OpenAI Codex CLI' },
  { type: 'opencode', label: 'opencode', desc: 'OpenCode CLI' },
  { type: 'gemini', label: 'gemini', desc: 'Gemini CLI' },
]

const PERM_LABELS: Record<AgentPermissionMode, string> = {
  readonly: '只读分析 (readonly)',
  write_paths: '限定目录写入 (write_paths)',
  full_auto: '全自动执行 (full_auto)',
}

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
        if (next === '\\' || next === '"' || next === '/') {
          cur += next
          i++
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
  pinned_worker_id: null,
  cli_type: 'claude',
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
  const [editingOriginalBinding, setEditingOriginalBinding] = useState<{ pinned_worker_id: number | null; cli_type: StandardCLIType } | null>(null)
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

  // 支持从「节点管理」点击「基于此 CLI 创建 Agent →」携带 pinned_worker_id & cli_type 预填弹窗
  useEffect(() => {
    const qWorker = searchParams.get('pinned_worker_id') || searchParams.get('worker_id')
    const qCLI = searchParams.get('cli_type') as StandardCLIType | null
    if (qWorker || qCLI) {
      const wid = qWorker ? Number(qWorker) : null
      const cli = qCLI && STANDARD_CLIS.some((c) => c.type === qCLI) ? qCLI : 'claude'
      setEditingId(null)
      setEditingKey('')
      setEditingOriginalBinding(null)
      setForm({
        ...structuredClone(EMPTY_FORM),
        pinned_worker_id: wid,
        cli_type: cli,
        name: `${cli.toUpperCase()} 研发 Agent`,
      })
      setExtraArgsInput('')
      setExtraArgsDirty(false)
      setModalError('')
      setModalOpen(true)
      setSearchParams({}, { replace: true })
    }
  }, [searchParams, setSearchParams])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return agents.filter((a) => {
      if (cliFilter && a.cli_type !== cliFilter) return false
      if (workerFilter === 'reusable' && a.pinned_worker_id) return false
      if (workerFilter && workerFilter !== 'reusable' && String(a.pinned_worker_id ?? '') !== workerFilter) return false
      if (!kw) return true
      return (
        a.key.toLowerCase().includes(kw) ||
        a.name.toLowerCase().includes(kw) ||
        a.description.toLowerCase().includes(kw) ||
        a.cli_type.toLowerCase().includes(kw) ||
        (a.pinned_worker_name || '').toLowerCase().includes(kw)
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

  const openCreate = () => {
    setEditingId(null)
    setEditingKey('')
    setEditingOriginalBinding(null)
    setForm(structuredClone(EMPTY_FORM))
    setExtraArgsInput('')
    setExtraArgsDirty(false)
    setModalError('')
    setModalOpen(true)
  }

  const openEdit = (a: AgentDTO) => {
    setEditingId(a.id)
    setEditingKey(a.key)
    setEditingOriginalBinding({ pinned_worker_id: a.pinned_worker_id ?? null, cli_type: a.cli_type })
    setForm({
      name: a.name,
      description: a.description,
      pinned_worker_id: a.pinned_worker_id ?? null,
      cli_type: a.cli_type,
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

  const pinnedWorker = form.pinned_worker_id ? workers.find((w) => w.id === form.pinned_worker_id) || null : null
  const pinnedAvailableCLIs = useMemo(
    () => new Set((pinnedWorker?.runtimes || []).filter((rt) => rt.available).map((rt) => rt.cli_type)),
    [pinnedWorker],
  )

  const handlePinnedWorkerChange = (nextWid: number | null) => {
    if (!nextWid) {
      setForm((p) => ({ ...p, pinned_worker_id: null }))
      return
    }
    const w = workers.find((x) => x.id === nextWid)
    const avail = (w?.runtimes || []).filter((r) => r.available)
    const keepCurrent = avail.some((r) => r.cli_type === form.cli_type)
    setForm((p) => ({
      ...p,
      pinned_worker_id: nextWid,
      cli_type: keepCurrent ? p.cli_type : (avail[0]?.cli_type || p.cli_type),
    }))
  }

  const handleSave = async () => {
    if (!form.name.trim()) {
      setModalError('请填写 Agent 名称')
      return
    }
    const keepingOriginalBinding =
      editingId !== null &&
      editingOriginalBinding !== null &&
      form.pinned_worker_id === editingOriginalBinding.pinned_worker_id &&
      form.cli_type === editingOriginalBinding.cli_type
    if (form.pinned_worker_id && !keepingOriginalBinding && !pinnedAvailableCLIs.has(form.cli_type)) {
      setModalError('所选限定节点上暂未发现该 CLI 工具，请改选其他 CLI 或取消节点限定以跨节点复用')
      return
    }

    setSaving(true)
    setModalError('')
    const extraArgs = editingId !== null && !extraArgsDirty ? form.extra_args : parseShellArgs(extraArgsInput)

    const payload: AgentUpsertPayload = {
      name: form.name.trim(),
      description: form.description,
      pinned_worker_id: form.pinned_worker_id ?? null,
      cli_type: form.cli_type,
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

  const countOnlineWorkersWithCLI = (cliType: StandardCLIType) =>
    workers.filter((w) => w.status === 'online' && w.runtimes.some((rt) => rt.cli_type === cliType && rt.available)).length

  return (
    <div className="mx-auto max-w-7xl space-y-6 p-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold text-slate-900">
            <Bot className="h-6 w-6 text-indigo-600" />
            Agent 管理（跨节点 CLI Agent）
          </h1>
          <p className="mt-1 text-sm text-slate-500">
            以标准 CLI 工具（claude / codex / opencode / gemini）为核心定义逻辑研发角色，默认跨任意装有该 CLI 的节点复用，也可按需限定特定 Worker 节点。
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
          aria-label="按节点范围筛选"
          value={workerFilter}
          onChange={(e) => setWorkerFilter(e.target.value)}
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700"
        >
          <option value="">全部范围</option>
          <option value="reusable">仅跨节点复用</option>
          {workers.map((w) => (
            <option key={w.id} value={String(w.id)}>
              限定节点：{w.name} (#{w.id})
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
          {STANDARD_CLIS.map((c) => (
            <option key={c.type} value={c.type}>
              {c.type}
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
            选择标准 CLI 工具并绑定 Skills、AGENTS.md 与 System Prompt，即可在任意已安装对应 CLI 的节点复用。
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
                      {a.pinned_worker_id ? (
                        <span className="inline-flex items-center gap-1 rounded-full bg-indigo-50 px-2 py-0.5 text-[11px] font-medium text-indigo-700">
                          <Server className="h-3 w-3" />
                          限定节点: {a.pinned_worker_name || `#${a.pinned_worker_id}`}
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1 rounded-full bg-emerald-50 px-2 py-0.5 text-[11px] font-medium text-emerald-700">
                          <Globe className="h-3 w-3" />
                          跨节点复用
                        </span>
                      )}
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
                独立 CLI Agent 默认跨任意安装了对应标准 CLI 的节点复用，复用宿主机登录态，平台不托管 CLI 密钥；禁止在 extra_args 中传入权限绕过参数。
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

              {/* 标准 CLI 选择与可选限定 Worker */}
              <div className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-4">
                <div>
                  <label className="mb-1.5 block text-xs font-semibold text-slate-700">1. 选择标准 CLI 工具类型 *</label>
                  <div className="grid gap-2 sm:grid-cols-4">
                    {STANDARD_CLIS.map((item) => {
                      const active = form.cli_type === item.type
                      const disabled = Boolean(pinnedWorker && !pinnedAvailableCLIs.has(item.type))
                      const onlineCount = countOnlineWorkersWithCLI(item.type)
                      return (
                        <button
                          key={item.type}
                          type="button"
                          disabled={disabled}
                          onClick={() => setForm((p) => ({ ...p, cli_type: item.type }))}
                          className={`rounded-lg border p-2.5 text-left transition ${
                            disabled
                              ? 'cursor-not-allowed border-slate-200 bg-slate-100 opacity-50'
                              : active
                                ? 'border-teal-500 bg-teal-50 ring-1 ring-teal-300'
                                : 'border-slate-200 bg-white hover:border-teal-300 hover:bg-slate-50'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-1">
                            <span className="inline-flex items-center gap-1 font-mono text-xs font-bold text-slate-900">
                              <Terminal className="h-3.5 w-3.5 text-teal-600" />
                              {item.label}
                            </span>
                          </div>
                          <div className="mt-1 text-[10px] text-slate-500">{item.desc}</div>
                          <div className="mt-0.5 text-[10px] text-emerald-700">{onlineCount} 个在线节点可用</div>
                        </button>
                      )
                    })}
                  </div>
                </div>

                <div>
                  <label className="mb-1 block text-xs font-semibold text-slate-700">2. 限定执行节点（可选，留空表示跨节点复用）</label>
                  <select
                    aria-label="限定 Worker 节点（可选）"
                    value={form.pinned_worker_id ?? ''}
                    onChange={(e) => handlePinnedWorkerChange(e.target.value ? Number(e.target.value) : null)}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                  >
                    <option value="">不限定节点（跨任意装有该 CLI 的节点复用）</option>
                    {workers.map((w) => (
                      <option key={w.id} value={w.id}>
                        限定在 {w.name} (#{w.id} · {w.status} · {w.runtimes.filter((r) => r.available).length} 个可用 CLI)
                      </option>
                    ))}
                  </select>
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
