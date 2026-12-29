import { BookOpen, Eye, FileCode2, Pencil, Plus, Search, Sparkles, Trash2, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { api, ApiError } from '../api/client'
import { Pagination } from '../components/Pagination'
import type { SkillDTO, SkillFileDTO, SkillUpsertPayload } from '../types/workflow'

const PRESET_SKILLS: Array<SkillUpsertPayload & { key: string }> = [
  {
    key: 'grill-me',
    name: 'Grill-me 深度需求访谈与 Spec 对齐',
    description: '通过结构化多轮追问逐一澄清模糊需求、边界条件与技术决策，达成共识后输出标准 Markdown Spec',
    // F18/R37: 与服务端 service/skill/builtin.go (builtinGrillMeContent) 保持严格逐字一致。
    content: `---
name: grill-me
description: 深度需求访谈与设计决策对齐。在动工或输出最终 Spec 之前，通过高密度的结构化追问把需求边界、关键取舍、异常场景与验收标准彻底对齐。
---

# Grill-me 访谈协议

你正在作为资深研发架构师与产品负责人进行高密度需求访谈，目标是在输出最终 Spec 之前消除所有关键歧义。

## 工作原则
1. **不要急着一次写完长篇大论**：当需求存在未决定的关键分支时，先沿着决策树逐层追问。
2. **每轮聚焦 1–3 个最关键的问题**：
   - 每个问题优先给出 2–4 个清晰选项，并把你认为最合理的方案标为「（推荐）」同时简述理由。
   - 不要问显而易见或可从上下文直接推断的琐碎问题。
3. **重点覆盖以下维度（按需裁剪，不机械照搬）**：
   - **目标与非目标（Scope / Out of Scope）**：本次明确做什么、不做什么？
   - **核心行为（Behavior）**：关键用户路径、状态流转、输入输出契约是什么？
   - **异常与边界（Errors & Edge Cases）**：鉴权、并发冲突、幂等、失败回滚与降级策略是什么？
   - **兼容性与数据模型**：是否涉及存量数据兼容、迁移或权限边界？
4. **随时收敛输出标准 Spec**：
   - 当核心决策全部对齐，或用户明确表示「直接输出 Spec」时，停止追问，输出一份可直接启动 forgeflow Workflow 的结构化 Markdown Spec：
     - \`# Spec: <标题>\`
     - \`## Scope\`（包含做什么与不做什么）
     - \`## Goal\`
     - \`## Behavior\`（按 **B1**, **B2**... 编号列出可观测行为）
     - \`## Errors\`（按 **E1**, **E2**... 编号列出错误状态码与边界处理）
     - \`## Acceptance Criteria\`（可验证的验收清单）
`,
    files: [],
  },
  {
    key: 'go-backend-standards',
    name: 'Go 后端分层与单测规范',
    description: '强制 handler -> service -> dal 单向依赖、错误处理与 -race 单测要求',
    content: `---
name: go-backend-standards
description: Go 后端分层与单测规范
---

# Go 编码规范
1. 依赖方向严格单向：\`handler -> service -> dal\`，严禁 handler 直连 dal。
2. 所有持久化错误需做业务语义转换，严禁向客户端泄露内部 SQL 或敏感密钥。
3. 修改业务逻辑后必须运行 \`go test -race ./...\` 验证通过。`,
    files: [
      {
        path: 'references/checklist.md',
        content: '- 无静态检查告警 (go vet / golangci-lint)\n- 并发代码无数据竞争\n- 错误边界覆盖 400/401/404/409',
      },
    ],
  },
  {
    key: 'spec-driven-review',
    name: 'Spec 契约评审规范',
    description: '检查需求 Spec 的可观测行为、错误码、边界条件与可测试性',
    content: `---
name: spec-driven-review
description: Spec 契约评审规范
---

# Spec 评审要点
1. 必须清晰列出每条可观察行为（B1..Bn）与错误契约（E1..En）。
2. 不在 Spec 中耦合内部实现细节，只约束外部输入输出与状态转移。
3. 确保每条需求都可编写黑盒契约测试验证。`,
    files: [],
  },
]

const EMPTY_FORM: SkillUpsertPayload = {
  name: '',
  description: '',
  content: '---\nname: my-skill\ndescription: 简要说明该 Skill 的触发场景\n---\n\n# 执行指令\n1. ',
  files: [],
}

export function SkillListPage() {
  const [skills, setSkills] = useState<SkillDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [keyword, setKeyword] = useState('')
  const [pageNumber, setPageNumber] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const [modalOpen, setModalOpen] = useState(false)
  const [editingId, setEditingId] = useState<number | null>(null)
  const [editingKey, setEditingKey] = useState('')
  const [form, setForm] = useState<SkillUpsertPayload>(EMPTY_FORM)
  const [previewMD, setPreviewMD] = useState(false)
  const [saving, setSaving] = useState(false)
  const [modalError, setModalError] = useState('')

  const loadSkills = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const res = await api.listAllSkills()
      setSkills(res.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载 Skill 列表失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void loadSkills()
  }, [loadSkills])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    if (!kw) return skills
    return skills.filter(
      (s) =>
        s.key.toLowerCase().includes(kw) ||
        s.name.toLowerCase().includes(kw) ||
        s.description.toLowerCase().includes(kw),
    )
  }, [skills, keyword])

  const paged = useMemo(() => {
    const start = (pageNumber - 1) * pageSize
    return filtered.slice(start, start + pageSize)
  }, [filtered, pageNumber, pageSize])

  useEffect(() => {
    setPageNumber(1)
  }, [keyword, pageSize])

  const openCreate = () => {
    setEditingId(null)
    setEditingKey('')
    setForm(structuredClone(EMPTY_FORM))
    setPreviewMD(false)
    setModalError('')
    setModalOpen(true)
  }

  const openEdit = (sk: SkillDTO) => {
    setEditingId(sk.id)
    setEditingKey(sk.key)
    setForm({
      name: sk.name,
      description: sk.description,
      content: sk.content,
      files: (sk.files || []).map((f) => ({ ...f })),
    })
    setPreviewMD(false)
    setModalError('')
    setModalOpen(true)
  }

  const handleSave = async () => {
    if (!form.name.trim()) {
      setModalError('请填写 Skill 名称')
      return
    }
    if (!form.content.trim()) {
      setModalError('请填写 SKILL.md 正文内容')
      return
    }
    setSaving(true)
    setModalError('')
    try {
      if (editingId) {
        await api.updateSkill(editingId, {
          name: form.name.trim(),
          description: form.description,
          content: form.content,
          files: form.files.filter((f) => f.path.trim() !== ''),
        })
      } else {
        await api.createSkill({
          name: form.name.trim(),
          description: form.description,
          content: form.content,
          files: form.files.filter((f) => f.path.trim() !== ''),
        })
      }
      setModalOpen(false)
      await loadSkills()
    } catch (err) {
      setModalError(err instanceof ApiError ? err.message : '保存 Skill 失败')
    } finally {
      setSaving(false)
    }
  }

  const handleDelete = async (sk: SkillDTO) => {
    if (!window.confirm(`确认删除 Skill「${sk.name}」吗？删除后将自动解除其与所有 Agent 及小助手的绑定。`)) return
    try {
      await api.deleteSkill(sk.id)
      await loadSkills()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除 Skill 失败')
    }
  }

  const handleImportPresets = async () => {
    setError('')
    const failed: string[] = []
    for (const preset of PRESET_SKILLS) {
      if (skills.some((s) => s.key === preset.key)) continue
      try {
        await api.createSkill(preset)
      } catch (err) {
        // R37: 仅忽略已存在冲突（409），其他错误明确汇总展示给用户。
        if (err instanceof ApiError && err.status === 409) continue
        failed.push(`${preset.name}: ${err instanceof ApiError ? err.message : '导入失败'}`)
      }
    }
    await loadSkills()
    if (failed.length > 0) {
      setError(`部分预置 Skill 导入失败：${failed.join('；')}`)
    }
  }

  const updateFile = (idx: number, patch: Partial<SkillFileDTO>) => {
    setForm((prev) => ({
      ...prev,
      files: prev.files.map((f, i) => (i === idx ? { ...f, ...patch } : f)),
    }))
  }

  return (
    <div className="mx-auto max-w-7xl p-6 space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold text-slate-900">
            <BookOpen className="h-6 w-6 text-indigo-600" />
            Skill 管理（SKILL.md 技能库）
          </h1>
          <p className="mt-1 text-sm text-slate-500">
            统一管理可复用的 SKILL.md 技能及附属脚本/参考文档；绑定给 CLI Agent 后会在执行时自动按次隔离注入工作区。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void handleImportPresets()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-purple-200 bg-purple-50 px-3 py-2 text-sm font-medium text-purple-700 hover:bg-purple-100"
          >
            <Sparkles className="h-4 w-4" />
            导入预置 Skill
          </button>
          <button
            type="button"
            onClick={openCreate}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-4 w-4" />
            新建 Skill
          </button>
        </div>
      </div>

      {error && <div className="rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">{error}</div>}

      <div className="flex items-center gap-3 rounded-xl border border-slate-200 bg-white p-3.5 shadow-2xs">
        <div className="relative flex-1">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            placeholder="搜索 Skill 名称、Key 或描述..."
            className="w-full rounded-lg border border-slate-200 py-2 pl-9 pr-3 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
      </div>

      {loading ? (
        <div className="rounded-xl border border-slate-200 bg-white p-12 text-center text-sm text-slate-500">加载中...</div>
      ) : paged.length === 0 ? (
        <div className="rounded-xl border border-dashed border-slate-300 bg-white p-12 text-center">
          <BookOpen className="mx-auto h-10 w-10 text-slate-300" />
          <div className="mt-2 text-sm font-medium text-slate-700">暂无 Skill</div>
          <p className="mt-1 text-xs text-slate-500">点击「新建 Skill」或「导入预置 Skill」快速创建你的技能库。</p>
        </div>
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {paged.map((sk) => (
            <div key={sk.id} className="flex flex-col justify-between rounded-xl border border-slate-200 bg-white p-5 shadow-2xs">
              <div>
                <div className="flex items-start justify-between gap-3">
                  <div>
                    <div className="text-base font-bold text-slate-900">{sk.name}</div>
                    <div className="mt-0.5 font-mono text-xs text-indigo-600">{sk.key}</div>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => openEdit(sk)}
                      className="rounded-lg border border-slate-200 p-1.5 text-slate-600 hover:bg-slate-50"
                      title="编辑"
                    >
                      <Pencil className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDelete(sk)}
                      className="rounded-lg border border-rose-200 p-1.5 text-rose-600 hover:bg-rose-50"
                      title="删除"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
                {sk.description && <p className="mt-2 text-xs text-slate-600">{sk.description}</p>}
                <pre className="mt-3 max-h-28 overflow-hidden rounded-lg bg-slate-50 p-2.5 font-mono text-[11px] text-slate-600 whitespace-pre-wrap">
                  {sk.content}
                </pre>
              </div>
              <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] text-slate-500">
                <span className="inline-flex items-center gap-1">
                  <FileCode2 className="h-3.5 w-3.5 text-slate-400" />
                  附属文件：{sk.files?.length || 0} 个
                </span>
                <span>更新于 {new Date(sk.updated_at).toLocaleString()}</span>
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

      {modalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[90vh] w-full max-w-3xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <div className="flex items-center gap-2">
                <h2 className="text-base font-bold text-slate-900">{editingId ? '编辑 Skill' : '新建 Skill'}</h2>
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
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Skill 名称 *</label>
                <input
                  value={form.name}
                  onChange={(e) => setForm((p) => ({ ...p, name: e.target.value }))}
                  placeholder="如 Go 代码评审规范（唯一 ID 将由系统自动随机生成）"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">描述</label>
                <input
                  value={form.description}
                  onChange={(e) => setForm((p) => ({ ...p, description: e.target.value }))}
                  placeholder="简要说明该 Skill 的适用场景与目标"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              <div>
                <div className="mb-1 flex items-center justify-between">
                  <label className="text-xs font-medium text-slate-700">SKILL.md 正文 *</label>
                  <button
                    type="button"
                    onClick={() => setPreviewMD((v) => !v)}
                    className="inline-flex items-center gap-1 text-xs font-medium text-indigo-600 hover:underline"
                  >
                    <Eye className="h-3.5 w-3.5" />
                    {previewMD ? '返回编辑' : '预览 Markdown'}
                  </button>
                </div>
                {previewMD ? (
                  <div className="markdown-body max-w-none rounded-lg border border-slate-200 bg-slate-50 p-4 text-xs text-slate-800">
                    <ReactMarkdown remarkPlugins={[remarkGfm]}>{form.content}</ReactMarkdown>
                  </div>
                ) : (
                  <textarea
                    rows={10}
                    value={form.content}
                    onChange={(e) => setForm((p) => ({ ...p, content: e.target.value }))}
                    className="w-full rounded-lg border border-slate-300 p-3 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                  />
                )}
              </div>

              {/* 附属文件列表 */}
              <div className="space-y-2 border-t border-slate-100 pt-3">
                <div className="flex items-center justify-between">
                  <div>
                    <div className="text-xs font-semibold text-slate-700">附属文件（scripts/、references/ 等）</div>
                    <div className="text-[11px] text-slate-400">相对路径禁止包含 .. 或绝对路径；执行时随 SKILL.md 一起注入工作区</div>
                  </div>
                  <button
                    type="button"
                    onClick={() =>
                      setForm((p) => ({
                        ...p,
                        files: [...p.files, { path: `references/doc_${p.files.length + 1}.md`, content: '' }],
                      }))
                    }
                    className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    添加附属文件
                  </button>
                </div>
                {form.files.map((f, idx) => (
                  <div key={idx} className="rounded-lg border border-slate-200 bg-slate-50 p-3 space-y-2">
                    <div className="flex items-center gap-2">
                      <input
                        value={f.path}
                        onChange={(e) => updateFile(idx, { path: e.target.value })}
                        placeholder="如 references/checklist.md 或 scripts/check.sh"
                        className="flex-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs"
                      />
                      <button
                        type="button"
                        onClick={() => setForm((p) => ({ ...p, files: p.files.filter((_, i) => i !== idx) }))}
                        className="rounded-md border border-rose-200 p-1.5 text-rose-600 hover:bg-rose-50"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                    <textarea
                      rows={3}
                      value={f.content}
                      onChange={(e) => updateFile(idx, { content: e.target.value })}
                      placeholder="文件内容..."
                      className="w-full rounded-md border border-slate-300 bg-white p-2 font-mono text-xs"
                    />
                  </div>
                ))}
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
                {saving ? '保存中...' : '保存 Skill'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
