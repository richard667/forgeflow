import { FolderGit2, GitBranch, FileText, Play, X } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { api, ApiError } from '../api/client'
import type {
  ProjectDTO,
  ProjectGitInfoDTO,
  ProjectSpecItemDTO,
  WorkflowDTO,
  WorkspaceMode,
} from '../types/workflow'

interface TriggerRunModalProps {
  open: boolean
  workflow: WorkflowDTO | null
  projects: ProjectDTO[]
  initialProjectId?: number | null
  initialSpecPath?: string
  onClose: () => void
  onTriggered: (runId: number) => void
}

export function TriggerRunModal({
  open,
  workflow,
  projects,
  initialProjectId,
  initialSpecPath,
  onClose,
  onTriggered,
}: TriggerRunModalProps) {
  const [projectId, setProjectId] = useState<number | null>(null)
  const [specPath, setSpecPath] = useState('')
  const [baseBranch, setBaseBranch] = useState('')
  const [workspaceMode, setWorkspaceMode] = useState<WorkspaceMode>('git_worktree')
  const [paramsText, setParamsText] = useState('{}')

  const [specs, setSpecs] = useState<ProjectSpecItemDTO[]>([])
  const [gitInfo, setGitInfo] = useState<ProjectGitInfoDTO | null>(null)
  const [loadingMeta, setLoadingMeta] = useState(false)
  const [metaHint, setMetaHint] = useState('')

  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState('')

  const requiresSpecPath = useMemo(() => {
    if (!workflow?.definition) return false
    return JSON.stringify(workflow.definition).includes('${run.spec_path}')
  }, [workflow])

  // 初始化默认值（支持从 Spec 小助手带入 initialProjectId / initialSpecPath）
  useEffect(() => {
    if (!open || !workflow) return
    const initialProj =
      projects.find((p) => p.id === initialProjectId) ||
      projects.find((p) => p.id === workflow.default_project_id) ||
      (projects.length > 0 ? projects[0] : null)
    setProjectId(initialProj ? initialProj.id : null)
    setWorkspaceMode(initialProj?.workspace_mode || 'git_worktree')
    setBaseBranch(initialProj?.default_branch || '')
    setSpecPath(initialSpecPath || '')
    setParamsText(JSON.stringify(workflow.definition?.params || {}, null, 2))
    setError('')
    setMetaHint('')
  }, [open, workflow, projects, initialProjectId, initialSpecPath])

  // 切换 Project 时动态拉取 Specs 列表与 Git 分支
  useEffect(() => {
    if (!open || !projectId) {
      setSpecs([])
      setGitInfo(null)
      return
    }
    const proj = projects.find((p) => p.id === projectId)
    if (proj) {
      setWorkspaceMode(proj.workspace_mode || 'git_worktree')
      setBaseBranch(proj.default_branch || '')
    }
    let active = true
    setLoadingMeta(true)
    setMetaHint('')
    Promise.all([
      api.listProjectSpecs(projectId).catch(() => null),
      api.getProjectGitInfo(projectId).catch(() => null),
    ])
      .then(([specRes, gitRes]) => {
        if (!active) return
        const list = specRes?.items || []
        setSpecs(list)
        setGitInfo(gitRes)
        if (gitRes?.current_branch && !proj?.default_branch) {
          setBaseBranch(gitRes.current_branch)
        }
        if (requiresSpecPath && list.length > 0) {
          setSpecPath((prev) => prev || list[0].path)
        }
        if (!specRes && !gitRes) {
          setMetaHint('目标项目所属 Worker 当前离线或不可达，无法自动拉取 Spec 列表与 Git 分支。')
        }
      })
      .finally(() => {
        if (active) setLoadingMeta(false)
      })
    return () => {
      active = false
    }
  }, [open, projectId, projects, requiresSpecPath])

  if (!open || !workflow) return null

  const selectedProject = projects.find((p) => p.id === projectId) || null

  const handleTrigger = async () => {
    setError('')
    if (!projectId) {
      setError('请选择要绑定的目标项目仓库 (Project)')
      return
    }
    if (requiresSpecPath && !specPath.trim()) {
      setError('当前工作流引用了 ${run.spec_path}，请选择或填写 Spec 文档路径')
      return
    }
    let parsedParams: Record<string, unknown> = {}
    if (paramsText.trim()) {
      try {
        const obj = JSON.parse(paramsText) as unknown
        if (!obj || typeof obj !== 'object' || Array.isArray(obj)) {
          setError('运行参数必须是合法的 JSON 对象')
          return
        }
        parsedParams = obj as Record<string, unknown>
      } catch {
        setError('运行参数 JSON 格式错误，请检查语法')
        return
      }
    }

    setSubmitting(true)
    try {
      const run = await api.createRun(workflow.id, {
        project_id: projectId,
        spec_path: specPath.trim() || undefined,
        base_branch: workspaceMode === 'git_worktree' ? baseBranch.trim() || undefined : undefined,
        workspace_mode: workspaceMode,
        trigger_type: 'manual',
        params: parsedParams,
        expected_version: workflow.version,
      })
      onTriggered(run.id)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '触发运行失败')
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
      <div className="flex max-h-[88vh] w-full max-w-lg flex-col rounded-2xl bg-white shadow-xl">
        <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
          <div>
            <h3 className="text-base font-bold text-slate-900">触发执行实例</h3>
            <p className="mt-0.5 text-xs text-slate-500">
              {workflow.name} · <span className="font-mono">v{workflow.version}</span>
            </p>
          </div>
          <button type="button" onClick={onClose} className="text-slate-400 hover:text-slate-600">
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="flex-1 space-y-4 overflow-y-auto px-6 py-4 text-sm">
          {error && (
            <div role="alert" className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700">
              {error}
            </div>
          )}

          {/* 选择目标项目 */}
          <div>
            <label className="mb-1 flex items-center gap-1 text-xs font-semibold text-slate-700">
              <FolderGit2 className="h-3.5 w-3.5 text-indigo-600" />
              目标项目仓库 (Project) *
            </label>
            {projects.length === 0 ? (
              <div className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
                暂无已登记的项目仓库，请先前往「项目仓库」页面登记一个仓库。
              </div>
            ) : (
              <select
                value={projectId ?? ''}
                onChange={(e) => setProjectId(e.target.value ? Number(e.target.value) : null)}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs focus:border-indigo-500 focus:outline-none"
              >
                <option value="">请选择项目仓库</option>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.key}) · {p.worker_name} ({p.worker_status})
                  </option>
                ))}
              </select>
            )}
            {selectedProject && (
              <div className="mt-1 truncate font-mono text-[11px] text-slate-500">
                路径：{selectedProject.repo_path} · Spec 目录：{selectedProject.spec_dir}
              </div>
            )}
          </div>

          {metaHint && (
            <div className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-[11px] text-amber-800">
              {metaHint}
            </div>
          )}

          {/* 绑定 Spec 文件 */}
          <div>
            <label className="mb-1 flex items-center gap-1 text-xs font-semibold text-slate-700">
              <FileText className="h-3.5 w-3.5 text-teal-600" />
              绑定 Spec 文档 (spec_path){requiresSpecPath ? ' *' : '（可选）'}
            </label>
            {specs.length > 0 && (
              <select
                value={specs.some((s) => s.path === specPath) ? specPath : ''}
                onChange={(e) => setSpecPath(e.target.value)}
                className="mb-2 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs focus:border-indigo-500 focus:outline-none"
              >
                <option value="">{requiresSpecPath ? '请选择项目中的 Spec 文件' : '不选择（或下方手动输入）'}</option>
                {specs.map((s) => (
                  <option key={s.path} value={s.path}>
                    {s.path}
                  </option>
                ))}
              </select>
            )}
            <input
              value={specPath}
              onChange={(e) => setSpecPath(e.target.value)}
              placeholder={
                loadingMeta
                  ? '正在拉取项目 Spec 列表...'
                  : `${selectedProject?.spec_dir || 'docs/specs'}/001-feature.md`
              }
              className="w-full rounded-lg border border-slate-300 px-3 py-1.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
            />
          </div>

          {/* 工作区隔离策略与基线分支 */}
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs font-semibold text-slate-700">工作区隔离策略</label>
              <select
                value={workspaceMode}
                onChange={(e) => setWorkspaceMode(e.target.value as WorkspaceMode)}
                className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 text-xs focus:border-indigo-500 focus:outline-none"
              >
                <option value="git_worktree">git_worktree（独立分支 · 推荐）</option>
                <option value="isolated_copy">isolated_copy（隔离目录副本）</option>
                <option value="in_place">in_place（原地互斥执行）</option>
              </select>
            </div>
            <div>
              <label className="mb-1 flex items-center gap-1 text-xs font-semibold text-slate-700">
                <GitBranch className="h-3.5 w-3.5 text-slate-500" />
                基线分支 (base_branch)
              </label>
              {gitInfo?.branches && gitInfo.branches.length > 0 ? (
                <select
                  disabled={workspaceMode !== 'git_worktree'}
                  value={baseBranch}
                  onChange={(e) => setBaseBranch(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-2 font-mono text-xs disabled:opacity-50"
                >
                  {gitInfo.branches.map((br) => (
                    <option key={br} value={br}>
                      {br}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  disabled={workspaceMode !== 'git_worktree'}
                  value={baseBranch}
                  onChange={(e) => setBaseBranch(e.target.value)}
                  placeholder="main"
                  className="w-full rounded-lg border border-slate-300 px-2.5 py-2 font-mono text-xs disabled:opacity-50"
                />
              )}
            </div>
          </div>

          {/* 运行参数 */}
          <div>
            <label className="mb-1 block text-xs font-semibold text-slate-700">运行参数 (JSON，覆盖默认 params)</label>
            <textarea
              rows={4}
              value={paramsText}
              onChange={(e) => setParamsText(e.target.value)}
              className="w-full rounded-lg border border-slate-300 p-2.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
            />
          </div>
        </div>

        <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-slate-200 px-4 py-2 text-xs text-slate-600 hover:bg-slate-50"
          >
            取消
          </button>
          <button
            type="button"
            disabled={submitting || !projectId}
            onClick={() => void handleTrigger()}
            className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" />
            {submitting ? '正在触发...' : '立即触发运行'}
          </button>
        </div>
      </div>
    </div>
  )
}
