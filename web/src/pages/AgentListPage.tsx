import { Bot, Pencil, Plus, RefreshCw, Search, Sparkles, Trash2, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import type { AgentDTO, AgentRoleType, AgentUpsertPayload, ModelProvider } from '../types/workflow'

const PRESET_AGENTS: Array<AgentUpsertPayload & { key: string }> = [
  {
    key: 'requirement-analyst',
    name: '需求与架构分析师',
    description: '多轮对话澄清需求范围、接口契约与验收标准，产出 Markdown Spec',
    role_type: 'chat',
    provider: 'anthropic',
    model: 'claude-sonnet-4-20250514',
    api_key_env: 'ANTHROPIC_API_KEY',
    temperature: 0.3,
    system_prompt:
      '你是资深需求与架构分析师。通过多轮对话向用户澄清功能边界、接口契约、异常场景与验收标准；信息齐备时主动提出定稿建议并输出完整 Markdown Spec 草案。',
    default_output_format: 'text',
  },
  {
    key: 'spec-reviewer',
    name: 'Spec 评审专家',
    description: '独立检查 Spec 完整性、可测试性与边界条件，输出结构化 JSON 评审结论',
    role_type: 'agent',
    provider: 'anthropic',
    model: 'claude-sonnet-4-20250514',
    api_key_env: 'ANTHROPIC_API_KEY',
    temperature: 0.2,
    system_prompt:
      '你是 Spec Reviewer，严格检查需求完整性、可测试性与边界条件，返回合法 JSON：{"approved": true/false, "comments": "..."}。',
    default_output_format: 'json',
  },
  {
    key: 'backend-architect',
    name: '后端架构师',
    description: '基于已通过评审的 Spec 编写详细模块、数据库与接口开发方案',
    role_type: 'agent',
    provider: 'anthropic',
    model: 'claude-sonnet-4-20250514',
    api_key_env: 'ANTHROPIC_API_KEY',
    temperature: 0.2,
    system_prompt: '你是资深后端架构师，基于已通过评审的 Spec 编写清晰、可落地的模块分层、数据库迁移与接口开发方案。',
    default_output_format: 'text',
  },
  {
    key: 'qa-architect',
    name: 'QA 测试架构师',
    description: '基于 Spec 编写黑盒契约测试用例矩阵、边界用例与自动化验收方案',
    role_type: 'agent',
    provider: 'huggingface',
    model: 'Qwen/Qwen2.5-Coder-32B-Instruct',
    base_url: 'https://router.huggingface.co/v1',
    api_key_env: 'HF_TOKEN',
    temperature: 0.2,
    max_tokens: 8192,
    system_prompt: '你是 QA 架构师，基于已通过评审的 Spec 编写完整的黑盒契约测试用例与边界验收方案。',
    default_output_format: 'text',
  },
]

const ROLE_LABELS: Record<AgentRoleType, { text: string; cls: string }> = {
  agent: { text: 'AI 节点 (agent)', cls: 'bg-blue-50 text-blue-700 border-blue-200' },
  chat: { text: '需求对话 (chat)', cls: 'bg-purple-50 text-purple-700 border-purple-200' },
  both: { text: '通用 (agent + chat)', cls: 'bg-emerald-50 text-emerald-700 border-emerald-200' },
}

const emptyForm = (): AgentUpsertPayload & { key: string } => ({
  key: '',
  name: '',
  description: '',
  role_type: 'agent',
  provider: 'anthropic',
  model: 'claude-sonnet-4-20250514',
  base_url: '',
  api_key_env: 'ANTHROPIC_API_KEY',
  temperature: 0.3,
  max_tokens: undefined,
  system_prompt: '',
  default_output_format: 'text',
})

export function AgentListPage() {
  const [agents, setAgents] = useState<AgentDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const [keyword, setKeyword] = useState('')
  const [roleFilter, setRoleFilter] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<AgentDTO | null>(null)
  const [form, setForm] = useState<AgentUpsertPayload & { key: string }>(emptyForm())
  const [saving, setSaving] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const res = await api.listAllAgents()
      setAgents(res.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载 Agent 列表失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return agents.filter((a) => {
      if (roleFilter) {
        if (roleFilter === 'agent' && a.role_type !== 'agent' && a.role_type !== 'both') return false
        if (roleFilter === 'chat' && a.role_type !== 'chat' && a.role_type !== 'both') return false
        if (roleFilter === 'both' && a.role_type !== 'both') return false
      }
      if (
        kw &&
        !a.key.toLowerCase().includes(kw) &&
        !a.name.toLowerCase().includes(kw) &&
        !a.description.toLowerCase().includes(kw) &&
        !a.model.toLowerCase().includes(kw)
      ) {
        return false
      }
      return true
    })
  }, [agents, roleFilter, keyword])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

  const openCreate = () => {
    setEditing(null)
    setForm(emptyForm())
    setModalOpen(true)
  }

  const openEdit = (a: AgentDTO) => {
    setEditing(a)
    setForm({
      key: a.key,
      name: a.name,
      description: a.description || '',
      role_type: a.role_type,
      provider: a.provider,
      model: a.model,
      base_url: a.base_url || '',
      api_key_env: a.api_key_env || '',
      temperature: a.temperature,
      max_tokens: a.max_tokens,
      system_prompt: a.system_prompt,
      default_output_format: a.default_output_format,
    })
    setModalOpen(true)
  }

  const handleSave = async () => {
    setSaving(true)
    setError('')
    setNotice('')
    try {
      const payload: AgentUpsertPayload = {
        name: form.name.trim(),
        description: form.description.trim(),
        role_type: form.role_type,
        provider: form.provider,
        model: form.model.trim(),
        base_url: form.base_url?.trim() || '',
        api_key_env: form.api_key_env?.trim() || '',
        temperature: form.temperature,
        max_tokens: form.max_tokens,
        system_prompt: form.system_prompt.trim(),
        default_output_format: form.default_output_format,
      }
      if (editing) {
        await api.updateAgent(editing.id, payload)
        setNotice(`Agent "${payload.name}" 已更新`)
      } else {
        await api.createAgent({ ...payload, key: form.key.trim() })
        setNotice(`Agent "${payload.name}" 已创建，可在工作流画布中直接拖入使用`)
      }
      setModalOpen(false)
      await load()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '保存 Agent 失败')
    } finally {
      setSaving(false)
    }
  }

  const handleDelete = async (a: AgentDTO) => {
    if (!window.confirm(`确定删除自定义 Agent "${a.name}" (${a.key}) 吗？`)) return
    setError('')
    setNotice('')
    try {
      await api.deleteAgent(a.id)
      setNotice(`已删除 Agent "${a.name}"`)
      await load()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除失败')
    }
  }

  const handleImportPresets = async () => {
    setError('')
    setNotice('')
    const existing = new Set(agents.map((a) => a.key))
    let createdCount = 0
    for (const preset of PRESET_AGENTS) {
      if (existing.has(preset.key)) continue
      try {
        await api.createAgent(preset)
        createdCount++
      } catch {
        // skip duplicates
      }
    }
    await load()
    setNotice(createdCount > 0 ? `成功导入 ${createdCount} 个预设研发 Agent` : '所有预设 Agent 均已存在')
  }

  return (
    <div className="mx-auto max-w-7xl p-6">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-bold text-slate-900">Agent 管理</h1>
          <p className="mt-0.5 text-sm text-slate-500">
            统一定义并管理团队自建的 AI Agent（模型连接、系统提示词与输出规范），在流程编排中可随时重复拖入复用
          </p>
        </div>

        <div className="flex items-center gap-2.5">
          <button
            type="button"
            onClick={() => void handleImportPresets()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-indigo-200 bg-indigo-50 px-3.5 py-2 text-sm font-medium text-indigo-700 hover:bg-indigo-100"
          >
            <Sparkles className="h-4 w-4" />
            导入常用研发 Agent
          </button>
          <button
            type="button"
            onClick={openCreate}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-4 w-4" />
            新建 Agent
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
            placeholder="按名称、Key、描述或模型筛选..."
            className="w-full rounded-lg border border-slate-200 py-1.5 pr-3 pl-9 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
        <select
          value={roleFilter}
          onChange={(e) => {
            setRoleFilter(e.target.value)
            setPageNumber(1)
          }}
          className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-sm text-slate-700 focus:border-indigo-500 focus:outline-none"
        >
          <option value="">全部适用角色</option>
          <option value="agent">AI 节点 (agent)</option>
          <option value="chat">需求对话 (chat)</option>
          <option value="both">通用 (both)</option>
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

      {notice && (
        <div className="mb-4 rounded-xl border border-emerald-200 bg-emerald-50 px-4 py-3 text-sm text-emerald-800">
          {notice}
        </div>
      )}
      {error && (
        <div className="mb-4 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>
      )}

      <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-2xs">
        <table className="min-w-full divide-y divide-slate-200 text-left text-sm">
          <thead className="bg-slate-50 text-xs font-semibold uppercase text-slate-500">
            <tr>
              <th className="px-4 py-3">Agent 名称 / Key</th>
              <th className="px-4 py-3">适用角色</th>
              <th className="px-4 py-3">模型与凭据环境变量</th>
              <th className="px-4 py-3">默认输出</th>
              <th className="px-4 py-3">更新时间</th>
              <th className="px-4 py-3 text-right">操作</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100">
            {loading ? (
              <tr>
                <td colSpan={6} className="px-4 py-10 text-center text-slate-400">
                  正在加载自定义 Agent...
                </td>
              </tr>
            ) : paged.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-10 text-center text-slate-400">
                  暂无自定义 Agent，点击右上角「新建 Agent」或「导入常用研发 Agent」
                </td>
              </tr>
            ) : (
              paged.map((a) => {
                const roleMeta = ROLE_LABELS[a.role_type] || ROLE_LABELS.agent
                return (
                  <tr key={a.id} className="hover:bg-slate-50/70">
                    <td className="px-4 py-3">
                      <div className="flex items-center gap-2">
                        <Bot className="h-4 w-4 shrink-0 text-indigo-600" />
                        <span className="font-semibold text-slate-900">{a.name}</span>
                      </div>
                      <div className="mt-0.5 font-mono text-xs text-slate-500">{a.key}</div>
                      {a.description && <div className="mt-0.5 max-w-md truncate text-xs text-slate-400">{a.description}</div>}
                    </td>
                    <td className="px-4 py-3">
                      <span className={`inline-flex rounded-full border px-2.5 py-0.5 text-xs font-medium ${roleMeta.cls}`}>
                        {roleMeta.text}
                      </span>
                    </td>
                    <td className="px-4 py-3">
                      <div className="font-mono text-xs text-slate-800">
                        <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[11px] text-slate-600">{a.provider}</span>{' '}
                        {a.model}
                      </div>
                      {a.api_key_env && (
                        <div className="mt-0.5 font-mono text-[11px] text-slate-400">env: {a.api_key_env}</div>
                      )}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-600">{a.default_output_format}</td>
                    <td className="px-4 py-3 text-xs text-slate-500">{new Date(a.updated_at).toLocaleString()}</td>
                    <td className="px-4 py-3 text-right">
                      <div className="inline-flex items-center gap-2">
                        <button
                          type="button"
                          onClick={() => openEdit(a)}
                          className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-100"
                        >
                          <Pencil className="h-3.5 w-3.5" />
                          编辑
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleDelete(a)}
                          className="inline-flex items-center gap-1 rounded-lg border border-rose-200 px-2.5 py-1 text-xs font-medium text-rose-600 hover:bg-rose-50"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                          删除
                        </button>
                      </div>
                    </td>
                  </tr>
                )
              })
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

      {/* 新建 / 编辑 Agent 弹窗 */}
      {modalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[88vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <h2 className="text-base font-bold text-slate-900">
                {editing ? `编辑 Agent: ${editing.key}` : '新建自定义 Agent'}
              </h2>
              <button type="button" onClick={() => setModalOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>

            <div className="flex-1 space-y-4 overflow-y-auto p-6 text-sm">
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">唯一 Key *</label>
                  <input
                    disabled={Boolean(editing)}
                    value={form.key}
                    onChange={(e) => setForm({ ...form, key: e.target.value.replace(/[^A-Za-z0-9_-]/g, '') })}
                    placeholder="如 spec-reviewer"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs disabled:bg-slate-100"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">名称 *</label>
                  <input
                    value={form.name}
                    onChange={(e) => setForm({ ...form, name: e.target.value })}
                    placeholder="如 Spec 评审专家"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                  />
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">描述</label>
                <input
                  value={form.description}
                  onChange={(e) => setForm({ ...form, description: e.target.value })}
                  placeholder="说明该 Agent 的职责与适用场景"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              <div className="grid grid-cols-3 gap-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">适用节点角色</label>
                  <select
                    value={form.role_type}
                    onChange={(e) => setForm({ ...form, role_type: e.target.value as AgentRoleType })}
                    className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 text-xs"
                  >
                    <option value="agent">agent (自动推理/评审)</option>
                    <option value="chat">chat (多轮需求对话)</option>
                    <option value="both">both (两者通用)</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">模型 Provider *</label>
                  <select
                    value={form.provider}
                    onChange={(e) => setForm({ ...form, provider: e.target.value as ModelProvider })}
                    className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 text-xs"
                  >
                    <option value="anthropic">anthropic</option>
                    <option value="openai_compatible">openai_compatible</option>
                    <option value="huggingface">huggingface</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">默认输出格式</label>
                  <select
                    value={form.default_output_format}
                    onChange={(e) => setForm({ ...form, default_output_format: e.target.value as 'text' | 'json' })}
                    className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 text-xs"
                  >
                    <option value="text">text (Markdown/文本)</option>
                    <option value="json">json (结构化输出)</option>
                  </select>
                </div>
              </div>

              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">模型 ID *</label>
                  <input
                    value={form.model}
                    onChange={(e) => setForm({ ...form, model: e.target.value })}
                    placeholder="claude-sonnet-4-20250514 或 Qwen/Qwen2.5-Coder-32B-Instruct"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600">API Key 环境变量名（禁止明文）</label>
                  <input
                    value={form.api_key_env || ''}
                    onChange={(e) => setForm({ ...form, api_key_env: e.target.value })}
                    placeholder="ANTHROPIC_API_KEY / HF_TOKEN"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
              </div>

              <div className="grid grid-cols-3 gap-3">
                <div className="col-span-1">
                  <label className="mb-1 block text-xs font-medium text-slate-600">Temperature</label>
                  <input
                    type="number"
                    step="0.1"
                    min={0}
                    max={2}
                    value={form.temperature ?? ''}
                    onChange={(e) => setForm({ ...form, temperature: e.target.value === '' ? undefined : Number(e.target.value) })}
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                  />
                </div>
                <div className="col-span-1">
                  <label className="mb-1 block text-xs font-medium text-slate-600">Max Tokens</label>
                  <input
                    type="number"
                    min={1}
                    value={form.max_tokens ?? ''}
                    onChange={(e) => setForm({ ...form, max_tokens: e.target.value === '' ? undefined : Number(e.target.value) })}
                    placeholder="可选"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                  />
                </div>
                <div className="col-span-1">
                  <label className="mb-1 block text-xs font-medium text-slate-600">Base URL（可选）</label>
                  <input
                    value={form.base_url || ''}
                    onChange={(e) => setForm({ ...form, base_url: e.target.value })}
                    placeholder="https://router.huggingface.co/v1"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">System Prompt（核心人设与约束）*</label>
                <textarea
                  rows={5}
                  value={form.system_prompt}
                  onChange={(e) => setForm({ ...form, system_prompt: e.target.value })}
                  placeholder="定义该 Agent 的角色、任务目标与输出要求..."
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>
            </div>

            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setModalOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600 hover:bg-slate-50"
              >
                取消
              </button>
              <button
                type="button"
                disabled={saving}
                onClick={() => void handleSave()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {saving ? '保存中...' : '保存 Agent'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
