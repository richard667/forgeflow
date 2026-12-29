import {
  AlertTriangle,
  CheckCircle2,
  FileText,
  FolderGit2,
  GitBranch,
  Pencil,
  Plus,
  RefreshCw,
  Save,
  Search,
  Server,
  Trash2,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, ApiError } from '../api/client'
import type {
  ProjectDTO,
  ProjectGitInfoDTO,
  ProjectSpecItemDTO,
  ProjectUpsertPayload,
  WorkerDTO,
  WorkspaceMode,
} from '../types/workflow'

const WS_MODE_LABELS: Record<WorkspaceMode, string> = {
  git_worktree: 'Git Worktree 隔离分支',
  isolated_copy: '隔离目录副本',
  in_place: '原目录直改（互斥）',
}

const EMPTY_FORM: ProjectUpsertPayload = {
  name: '',
  description: '',
  worker_id: 0,
  repo_path: '',
  default_branch: '',
  spec_dir: 'docs/specs',
  workspace_mode: 'git_worktree',
}

export function ProjectsPage() {
  const [projects, setProjects] = useState<ProjectDTO[]>([])
  const [workers, setWorkers] = useState<WorkerDTO[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const [keyword, setKeyword] = useState('')
  const [workerFilter, setWorkerFilter] = useState('')

  // 创建 / 编辑弹窗
  const [modalOpen, setModalOpen] = useState(false)
  const [editingId, setEditingId] = useState<number | null>(null)
  const [editingKey, setEditingKey] = useState('')
  const [form, setForm] = useState<ProjectUpsertPayload>(EMPTY_FORM)
  const [saving, setSaving] = useState(false)
  const [modalError, setModalError] = useState('')

  // Spec & Git 浏览器弹窗
  const [inspecting, setInspecting] = useState<ProjectDTO | null>(null)
  const [gitInfo, setGitInfo] = useState<ProjectGitInfoDTO | null>(null)
  const [specs, setSpecs] = useState<ProjectSpecItemDTO[]>([])
  const [inspectLoading, setInspectLoading] = useState(false)
  const [inspectError, setInspectError] = useState('')
  const [selectedSpecPath, setSelectedSpecPath] = useState('')
  const [selectedSpecContent, setSelectedSpecContent] = useState('')
  const [loadingSpecContent, setLoadingSpecContent] = useState(false)

  // 快速新建/写入 Spec
  const [newSpecPath, setNewSpecPath] = useState('')
  const [newSpecContent, setNewSpecContent] = useState('')
  const [writingSpec, setWritingSpec] = useState(false)
  const [writeSpecMsg, setWriteSpecMsg] = useState('')

  const loadAll = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const [pRes, wRes] = await Promise.all([
        api.listProjects(),
        api.listAllWorkers().catch(() => ({ items: [], total: 0 })),
      ])
      setProjects(pRes.items || [])
      setWorkers(wRes.items || [])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载项目仓库列表失败')
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void loadAll()
  }, [loadAll])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return projects.filter((p) => {
      if (workerFilter && String(p.worker_id) !== workerFilter) return false
      if (!kw) return true
      return (
        p.key.toLowerCase().includes(kw) ||
        p.name.toLowerCase().includes(kw) ||
        p.repo_path.toLowerCase().includes(kw) ||
        p.worker_name.toLowerCase().includes(kw)
      )
    })
  }, [projects, keyword, workerFilter])

  const selectedWorker = workers.find((w) => w.id === form.worker_id) || null

  const openCreate = () => {
    const preferredWorker =
      workers.find((w) => w.status === 'online' && (w.allowed_roots?.length || 0) > 0) ||
      workers.find((w) => w.status === 'online') ||
      workers[0]
    setEditingId(null)
    setEditingKey('')
    setForm({
      ...EMPTY_FORM,
      worker_id: preferredWorker ? preferredWorker.id : 0,
    })
    setModalError('')
    setModalOpen(true)
  }

  const openEdit = (p: ProjectDTO) => {
    setEditingId(p.id)
    setEditingKey(p.key)
    setForm({
      name: p.name,
      description: p.description,
      worker_id: p.worker_id,
      repo_path: p.repo_path,
      default_branch: p.default_branch,
      spec_dir: p.spec_dir,
      workspace_mode: p.workspace_mode,
    })
    setModalError('')
    setModalOpen(true)
  }

  const handleSave = async () => {
    if (!form.name.trim()) {
      setModalError('请填写项目名称')
      return
    }
    if (!form.worker_id) {
      setModalError('请选择代码仓库所在的 Worker 节点')
      return
    }
    if (!form.repo_path.trim()) {
      setModalError('请填写宿主机上的规范绝对路径 repo_path')
      return
    }
    setSaving(true)
    setModalError('')
    try {
      if (editingId) {
        await api.updateProject(editingId, {
          name: form.name.trim(),
          description: (form.description || '').trim(),
          worker_id: form.worker_id,
          repo_path: form.repo_path.trim(),
          default_branch: (form.default_branch || '').trim(),
          spec_dir: (form.spec_dir || 'docs/specs').trim(),
          workspace_mode: form.workspace_mode || 'git_worktree',
        })
        setNotice('项目仓库已更新')
      } else {
        await api.createProject({
          name: form.name.trim(),
          description: (form.description || '').trim(),
          worker_id: form.worker_id,
          repo_path: form.repo_path.trim(),
          default_branch: (form.default_branch || '').trim(),
          spec_dir: (form.spec_dir || 'docs/specs').trim(),
          workspace_mode: form.workspace_mode || 'git_worktree',
        })
        setNotice('项目仓库已登记并通过 Worker 目录围栏校验')
      }
      setModalOpen(false)
      await loadAll()
    } catch (err) {
      setModalError(err instanceof ApiError ? err.message : '保存项目失败')
    } finally {
      setSaving(false)
    }
  }

  const handleDelete = async (p: ProjectDTO) => {
    if (!window.confirm(`确认删除项目仓库「${p.name}」吗？（不会删除磁盘上的实际代码目录）`)) return
    setError('')
    setNotice('')
    try {
      await api.deleteProject(p.id)
      setNotice(`已删除项目 ${p.name}`)
      await loadAll()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除项目失败')
    }
  }

  const openInspector = async (p: ProjectDTO) => {
    setInspecting(p)
    setGitInfo(null)
    setSpecs([])
    setSelectedSpecPath('')
    setSelectedSpecContent('')
    setNewSpecPath('')
    setNewSpecContent('')
    setWriteSpecMsg('')
    setInspectError('')
    setInspectLoading(true)
    try {
      const [gi, sp] = await Promise.all([api.getProjectGitInfo(p.id), api.listProjectSpecs(p.id)])
      setGitInfo(gi)
      setSpecs(sp.items || [])
    } catch (err) {
      setInspectError(err instanceof ApiError ? err.message : '经 Worker 查询仓库状态失败')
    } finally {
      setInspectLoading(false)
    }
  }

  const handleSelectSpec = async (relPath: string) => {
    if (!inspecting) return
    setSelectedSpecPath(relPath)
    setLoadingSpecContent(true)
    setInspectError('')
    try {
      const text = await api.readProjectSpec(inspecting.id, relPath)
      setSelectedSpecContent(text)
    } catch (err) {
      setInspectError(err instanceof ApiError ? err.message : '读取 Spec 文件失败')
    } finally {
      setLoadingSpecContent(false)
    }
  }

  const handleWriteSpec = async () => {
    if (!inspecting) return
    if (!newSpecPath.trim()) {
      setInspectError('请填写相对 .md 文件名（如 008-feature.md）')
      return
    }
    setWritingSpec(true)
    setInspectError('')
    setWriteSpecMsg('')
    try {
      const res = await api.writeProjectSpec(inspecting.id, {
        path: newSpecPath.trim(),
        content: newSpecContent,
      })
      setWriteSpecMsg(`已原子写入 ${res.relative_path}（${res.bytes_written} bytes）`)
      const sp = await api.listProjectSpecs(inspecting.id)
      setSpecs(sp.items || [])
      await handleSelectSpec(newSpecPath.trim())
    } catch (err) {
      setInspectError(err instanceof ApiError ? err.message : '写入 Spec 失败')
    } finally {
      setWritingSpec(false)
    }
  }

  return (
    <div className="mx-auto max-w-7xl space-y-6 p-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold text-slate-900">
            <FolderGit2 className="h-6 w-6 text-indigo-600" />
            项目仓库（Projects）
          </h1>
          <p className="mt-1 text-sm text-slate-500">
            统一登记团队在本地或远程 Worker 节点上的代码仓库，供 AI 小助手与工作流共享访问 Spec 与 Git 状态（强约束在 Worker allowed_roots 围栏内）。
          </p>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void loadAll()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
            刷新
          </button>
          <button
            type="button"
            onClick={openCreate}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-4 w-4" />
            登记项目仓库
          </button>
        </div>
      </div>

      {error && (
        <div role="alert" className="rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700">
          {error}
        </div>
      )}
      {notice && (
        <div className="rounded-xl border border-emerald-200 bg-emerald-50 px-4 py-3 text-sm text-emerald-700">
          {notice}
        </div>
      )}

      {/* 过滤栏 */}
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-200 bg-white p-3.5 shadow-2xs">
        <div className="relative min-w-[220px] flex-1">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            placeholder="搜索项目名称、Key、路径或节点..."
            className="w-full rounded-lg border border-slate-200 py-2 pl-9 pr-3 text-sm focus:border-indigo-500 focus:outline-none"
          />
        </div>
        <select
          aria-label="按节点筛选项目"
          value={workerFilter}
          onChange={(e) => setWorkerFilter(e.target.value)}
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700"
        >
          <option value="">全部 Worker 节点</option>
          {workers.map((w) => (
            <option key={w.id} value={String(w.id)}>
              {w.name} (#{w.id})
            </option>
          ))}
        </select>
      </div>

      {/* 项目卡片 */}
      {loading ? (
        <div className="rounded-xl border border-slate-200 bg-white p-12 text-center text-sm text-slate-500">
          正在加载项目仓库...
        </div>
      ) : filtered.length === 0 ? (
        <div className="rounded-xl border border-dashed border-slate-300 bg-white p-12 text-center">
          <FolderGit2 className="mx-auto h-10 w-10 text-slate-300" />
          <div className="mt-2 text-sm font-medium text-slate-700">暂无已登记的项目仓库</div>
          <p className="mt-1 text-xs text-slate-500">
            先确保目标 Worker 配置了 allowed_roots（如通过 FORGEFLOW_ALLOWED_ROOTS），再点击「登记项目仓库」。
          </p>
        </div>
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {filtered.map((p) => (
            <div key={p.id} className="flex flex-col justify-between rounded-xl border border-slate-200 bg-white p-5 shadow-2xs">
              <div>
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-base font-bold text-slate-900">{p.name}</span>
                      {p.in_bounds ? (
                        <span className="inline-flex items-center gap-1 rounded-full bg-emerald-50 px-2 py-0.5 text-[11px] font-medium text-emerald-700">
                          <CheckCircle2 className="h-3 w-3" />
                          边界内
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1 rounded-full bg-rose-50 px-2 py-0.5 text-[11px] font-medium text-rose-700">
                          <AlertTriangle className="h-3 w-3" />
                          已越出 allowed_roots
                        </span>
                      )}
                    </div>
                    <div className="mt-0.5 font-mono text-xs text-slate-500">{p.key}</div>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => void openInspector(p)}
                      className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
                    >
                      <FileText className="h-3.5 w-3.5" />
                      Specs / Git
                    </button>
                    <button
                      type="button"
                      onClick={() => openEdit(p)}
                      className="rounded-lg border border-slate-200 p-1.5 text-slate-600 hover:bg-slate-50"
                      title="编辑项目"
                    >
                      <Pencil className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDelete(p)}
                      className="rounded-lg border border-rose-200 p-1.5 text-rose-600 hover:bg-rose-50"
                      title="删除项目"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>

                {p.description && <p className="mt-2 text-xs text-slate-600">{p.description}</p>}

                <div className="mt-3 space-y-1.5 rounded-lg bg-slate-50 p-3 text-xs text-slate-600">
                  <div className="flex items-center gap-1.5">
                    <Server className="h-3.5 w-3.5 shrink-0 text-indigo-500" />
                    <span>
                      节点：<strong>{p.worker_name || `#${p.worker_id}`}</strong> ({p.worker_status || 'unknown'})
                    </span>
                  </div>
                  <div className="truncate font-mono text-[11px] text-slate-700" title={p.normalized_repo_path}>
                    路径：{p.normalized_repo_path}
                  </div>
                  <div className="flex flex-wrap gap-3 text-[11px] text-slate-500">
                    <span>Spec 目录：<code className="font-mono text-slate-700">{p.spec_dir}</code></span>
                    {p.default_branch && (
                      <span className="inline-flex items-center gap-1">
                        <GitBranch className="h-3 w-3" />
                        {p.default_branch}
                      </span>
                    )}
                    <span>{WS_MODE_LABELS[p.workspace_mode] || p.workspace_mode}</span>
                  </div>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* 创建 / 编辑项目弹窗 */}
      {modalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[90vh] w-full max-w-xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <div className="flex items-center gap-2">
                <h2 className="text-base font-bold text-slate-900">{editingId ? '编辑项目仓库' : '登记项目仓库'}</h2>
                {editingKey && (
                  <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-500">
                    {editingKey}
                  </span>
                )}
              </div>
              <button type="button" onClick={() => setModalOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>

            {modalError && (
              <div role="alert" className="shrink-0 border-b border-rose-200 bg-rose-50 px-6 py-2.5 text-xs font-medium text-rose-700">
                {modalError}
              </div>
            )}

            <div className="flex-1 space-y-3.5 overflow-y-auto p-6 text-sm">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">项目名称 *</label>
                <input
                  value={form.name}
                  onChange={(e) => setForm((p) => ({ ...p, name: e.target.value }))}
                  placeholder="如 Forgeflow 后端主仓库"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">描述（可选）</label>
                <input
                  value={form.description || ''}
                  onChange={(e) => setForm((p) => ({ ...p, description: e.target.value }))}
                  placeholder="简要说明仓库职责"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">所属 Worker 节点 *</label>
                <select
                  aria-label="项目所属 Worker 节点"
                  value={form.worker_id || ''}
                  onChange={(e) => setForm((p) => ({ ...p, worker_id: Number(e.target.value) || 0 }))}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                >
                  <option value="">请选择节点...</option>
                  {workers.map((w) => (
                    <option key={w.id} value={w.id}>
                      {w.name} (#{w.id} · {w.status})
                    </option>
                  ))}
                </select>
                {selectedWorker && (
                  <div className="mt-1.5 rounded-lg bg-slate-50 px-3 py-2 text-[11px] text-slate-600">
                    该节点允许的根目录（allowed_roots）：
                    {selectedWorker.allowed_roots?.length ? (
                      <span className="ml-1 font-mono text-indigo-700">{selectedWorker.allowed_roots.join(', ')}</span>
                    ) : (
                      <span className="ml-1 text-amber-700">未配置（需通过 FORGEFLOW_ALLOWED_ROOTS 或 --allowed-roots 配置后方可登记项目）</span>
                    )}
                  </div>
                )}
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">宿主机仓库绝对路径 (repo_path) *</label>
                <input
                  value={form.repo_path}
                  onChange={(e) => setForm((p) => ({ ...p, repo_path: e.target.value }))}
                  placeholder="/Users/dev/code/my-service"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                />
              </div>
              <div className="grid gap-3 sm:grid-cols-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">默认分支（可选）</label>
                  <input
                    value={form.default_branch || ''}
                    onChange={(e) => setForm((p) => ({ ...p, default_branch: e.target.value }))}
                    placeholder="main"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">Spec 相对目录</label>
                  <input
                    value={form.spec_dir || ''}
                    onChange={(e) => setForm((p) => ({ ...p, spec_dir: e.target.value }))}
                    placeholder="docs/specs"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">默认工作区模式</label>
                  <select
                    value={form.workspace_mode || 'git_worktree'}
                    onChange={(e) => setForm((p) => ({ ...p, workspace_mode: e.target.value as WorkspaceMode }))}
                    className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 text-xs"
                  >
                    <option value="git_worktree">git_worktree</option>
                    <option value="isolated_copy">isolated_copy</option>
                    <option value="in_place">in_place</option>
                  </select>
                </div>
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
                {saving ? '经 Worker 校验保存中...' : '保存项目'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Specs & Git 代理浏览器弹窗 */}
      {inspecting && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[90vh] w-full max-w-5xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <div>
                <h2 className="text-base font-bold text-slate-900">
                  {inspecting.name} · Specs 与 Git 状态（经 Worker 代理）
                </h2>
                <div className="font-mono text-[11px] text-slate-500">{inspecting.normalized_repo_path}</div>
              </div>
              <button type="button" onClick={() => setInspecting(null)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>

            {inspectError && (
              <div role="alert" className="shrink-0 border-b border-rose-200 bg-rose-50 px-6 py-2.5 text-xs text-rose-700">
                {inspectError}
              </div>
            )}

            <div className="flex-1 space-y-4 overflow-y-auto p-6">
              {inspectLoading ? (
                <div className="py-10 text-center text-sm text-slate-400">正在通过目标 Worker 控制通道探测仓库...</div>
              ) : (
                <>
                  {/* Git 状态条 */}
                  {gitInfo && (
                    <div className="rounded-xl border border-slate-200 bg-slate-50 p-3.5 text-xs">
                      <div className="flex flex-wrap items-center gap-3">
                        <span className="inline-flex items-center gap-1 font-semibold text-slate-800">
                          <GitBranch className="h-4 w-4 text-indigo-600" />
                          {gitInfo.is_git_repo
                            ? gitInfo.detached
                              ? 'Detached HEAD'
                              : `当前分支：${gitInfo.current_branch}`
                            : '非 Git 仓库目录'}
                        </span>
                        {gitInfo.is_git_repo && (
                          <>
                            <span
                              className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
                                gitInfo.is_clean ? 'bg-emerald-100 text-emerald-700' : 'bg-amber-100 text-amber-700'
                              }`}
                            >
                              {gitInfo.is_clean ? '工作区干净' : '存在未提交改动'}
                            </span>
                            {gitInfo.head_commit && (
                              <span className="font-mono text-slate-500">HEAD: {gitInfo.head_commit.slice(0, 10)}</span>
                            )}
                            {gitInfo.branches.length > 0 && (
                              <span className="text-slate-500">分支：{gitInfo.branches.join(', ')}</span>
                            )}
                          </>
                        )}
                      </div>
                    </div>
                  )}

                  {/* Spec 列表 + 预览 */}
                  <div className="grid gap-4 md:grid-cols-3">
                    <div className="space-y-2 rounded-xl border border-slate-200 p-3">
                      <div className="text-xs font-semibold text-slate-700">
                        Spec 文件（{inspecting.spec_dir}，共 {specs.length} 份）
                      </div>
                      {specs.length === 0 ? (
                        <div className="py-6 text-center text-xs text-slate-400">暂无 .md Spec 文档</div>
                      ) : (
                        <div className="max-h-72 space-y-1 overflow-y-auto">
                          {specs.map((item) => (
                            <button
                              key={item.path}
                              type="button"
                              onClick={() => void handleSelectSpec(item.path)}
                              className={`w-full rounded-lg px-2.5 py-2 text-left text-xs transition ${
                                selectedSpecPath === item.path
                                  ? 'bg-indigo-50 font-semibold text-indigo-700'
                                  : 'hover:bg-slate-100 text-slate-700'
                              }`}
                            >
                              <div className="truncate font-mono">{item.path}</div>
                              <div className="text-[10px] text-slate-400">{item.size_bytes} bytes</div>
                            </button>
                          ))}
                        </div>
                      )}
                    </div>

                    <div className="md:col-span-2 rounded-xl border border-slate-200 bg-slate-50/50 p-3">
                      <div className="mb-2 text-xs font-semibold text-slate-700">
                        {selectedSpecPath ? `预览：${selectedSpecPath}` : '点击左侧文件预览内容'}
                      </div>
                      {loadingSpecContent ? (
                        <div className="py-10 text-center text-xs text-slate-400">读取中...</div>
                      ) : selectedSpecPath ? (
                        <pre className="max-h-72 overflow-auto whitespace-pre-wrap rounded-lg bg-white p-3 font-mono text-xs text-slate-800 border border-slate-200">
                          {selectedSpecContent}
                        </pre>
                      ) : (
                        <div className="py-10 text-center text-xs text-slate-400">尚未选择 Spec 文件</div>
                      )}
                    </div>
                  </div>

                  {/* 快速写入 Spec */}
                  <div className="rounded-xl border border-slate-200 p-4 space-y-2.5">
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-semibold text-slate-800">新建 / 原子覆盖写入 Spec（仅允许 .md）</span>
                      {writeSpecMsg && <span className="text-xs text-emerald-700">{writeSpecMsg}</span>}
                    </div>
                    <div className="flex gap-2">
                      <input
                        value={newSpecPath}
                        onChange={(e) => setNewSpecPath(e.target.value)}
                        placeholder="如 008-new-feature.md"
                        className="flex-1 rounded-lg border border-slate-300 px-3 py-1.5 font-mono text-xs"
                      />
                      <button
                        type="button"
                        disabled={writingSpec}
                        onClick={() => void handleWriteSpec()}
                        className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
                      >
                        <Save className="h-3.5 w-3.5" />
                        {writingSpec ? '写入中...' : '原子写入'}
                      </button>
                    </div>
                    <textarea
                      rows={4}
                      value={newSpecContent}
                      onChange={(e) => setNewSpecContent(e.target.value)}
                      placeholder="# Spec Title&#10;&#10;## Goal&#10;..."
                      className="w-full rounded-lg border border-slate-300 p-2.5 font-mono text-xs"
                    />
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
