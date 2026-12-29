import {
  Background,
  Controls,
  ReactFlow,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
  useReactFlow,
  type Edge,
} from '@xyflow/react'
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  Brain,
  Check,
  FileCode2,
  FileText,
  FolderGit2,
  GitBranch,
  GitCommitHorizontal,
  GitMerge,
  RefreshCw,
  RotateCcw,
  StopCircle,
  Terminal,
  Trash2,
  Upload,
  Wrench,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import { useNavigate, useParams } from 'react-router-dom'
import remarkGfm from 'remark-gfm'
import { api, ApiError } from '../api/client'
import { DeliveryStatusBadge, StatusBadge } from '../components/StatusBadge'
import { WorkflowStepNode } from '../components/WorkflowStepNode'
import type {
  ApprovalDecision,
  MergeConflictData,
  OnRejectRetryConfig,
  RunDetail,
  RunDiffResult,
  StepEventDetail,
  StepLogsDetail,
  WorkflowDTO,
} from '../types/workflow'
import { definitionToGraph, type FlowNode } from '../utils/graph'

const nodeTypes = { workflowStep: WorkflowStepNode }

function RunDAGCanvas({
  graphNodes,
  graphEdges,
  selectedStepKey,
  onSelectStep,
}: {
  graphNodes: FlowNode[]
  graphEdges: Edge[]
  selectedStepKey: string | null
  onSelectStep: (stepKey: string) => void
}) {
  const [nodes, setNodes, onNodesChange] = useNodesState<FlowNode>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const { fitView } = useReactFlow()
  const fittedKeyRef = useRef('')

  useEffect(() => {
    setNodes((prev) => {
      const prevMap = new Map(prev.map((n) => [n.id, n]))
      return graphNodes.map((n) => {
        const existing = prevMap.get(n.id)
        return {
          ...n,
          measured: existing?.measured,
          selected: n.id === selectedStepKey,
        }
      })
    })
    setEdges(graphEdges)

    const layoutKey = graphNodes.map((n) => n.id).join(',')
    if (layoutKey && layoutKey !== fittedKeyRef.current) {
      fittedKeyRef.current = layoutKey
      setTimeout(() => void fitView({ padding: 0.25 }), 60)
    }
  }, [graphNodes, graphEdges, selectedStepKey, setNodes, setEdges, fitView])

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      nodeTypes={nodeTypes}
      onNodesChange={onNodesChange}
      onEdgesChange={onEdgesChange}
      nodesDraggable={false}
      nodesConnectable={false}
      onNodeClick={(_, n) => onSelectStep(n.id)}
      fitView
    >
      <Background gap={18} color="#cbd5e1" />
      <Controls showInteractive={false} />
    </ReactFlow>
  )
}

function DiffPatchView({ patch, truncated }: { patch: string; truncated?: boolean }) {
  if (!patch.trim()) {
    return <div className="rounded-lg bg-slate-900 p-3 font-mono text-xs text-slate-400">(无文件差异)</div>
  }
  const lines = patch.split('\n')
  return (
    <div className="overflow-hidden rounded-xl border border-slate-700 bg-slate-950">
      {truncated && (
        <div className="border-b border-amber-700/50 bg-amber-950/60 px-3 py-1.5 text-[11px] text-amber-300">
          Diff 超过 2 MiB 已截断展示，请在本地 Git 仓库查看完整差异。
        </div>
      )}
      <pre className="max-h-96 overflow-auto p-3 font-mono text-[11px] leading-relaxed">
        {lines.map((line, i) => {
          let cls = 'text-slate-300'
          if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('diff --git')) {
            cls = 'font-semibold text-sky-300'
          } else if (line.startsWith('@@')) {
            cls = 'text-purple-300'
          } else if (line.startsWith('+')) {
            cls = 'bg-emerald-950/50 text-emerald-300'
          } else if (line.startsWith('-')) {
            cls = 'bg-rose-950/50 text-rose-300'
          }
          return (
            <div key={i} className={`px-1 ${cls}`}>
              {line || ' '}
            </div>
          )
        })}
      </pre>
    </div>
  )
}

function StepEventCard({ ev }: { ev: StepEventDetail }) {
  const payload = ev.payload || {}
  const ts = new Date(ev.created_at).toLocaleTimeString()

  if (ev.event_type === 'thinking') {
    const text = String(payload.text ?? payload.content ?? JSON.stringify(payload))
    return (
      <div className="rounded-lg border border-purple-200 bg-purple-50/50 p-3 text-xs">
        <div className="mb-1 flex items-center justify-between text-[11px] font-semibold text-purple-800">
          <span className="inline-flex items-center gap-1">
            <Brain className="h-3.5 w-3.5" />
            思考过程 (thinking) · #{ev.seq}
          </span>
          <span className="font-mono font-normal text-purple-500">{ts}</span>
        </div>
        <div className="whitespace-pre-wrap text-slate-700">{text}</div>
      </div>
    )
  }

  if (ev.event_type === 'tool_call' || ev.event_type === 'tool_result') {
    const isCall = ev.event_type === 'tool_call'
    return (
      <div
        className={`rounded-lg border p-3 text-xs ${
          isCall ? 'border-sky-200 bg-sky-50/50' : 'border-emerald-200 bg-emerald-50/50'
        }`}
      >
        <div
          className={`mb-1 flex items-center justify-between text-[11px] font-semibold ${
            isCall ? 'text-sky-800' : 'text-emerald-800'
          }`}
        >
          <span className="inline-flex items-center gap-1 font-mono">
            <Wrench className="h-3.5 w-3.5" />
            {ev.event_type} · {String(payload.name || payload.tool || '')} (#{ev.seq})
          </span>
          <span className="font-mono font-normal opacity-70">{ts}</span>
        </div>
        <pre className="max-h-40 overflow-auto rounded bg-white/80 p-2 font-mono text-[11px] text-slate-700">
          {JSON.stringify(payload, null, 2)}
        </pre>
      </div>
    )
  }

  if (ev.event_type === 'file_change') {
    return (
      <div className="rounded-lg border border-teal-200 bg-teal-50/50 p-3 text-xs">
        <div className="mb-1 flex items-center justify-between text-[11px] font-semibold text-teal-800">
          <span className="inline-flex items-center gap-1 font-mono">
            <FileCode2 className="h-3.5 w-3.5" />
            文件变更 (file_change) · #{ev.seq}
          </span>
          <span className="font-mono font-normal text-teal-600">{ts}</span>
        </div>
        <pre className="overflow-auto font-mono text-[11px] text-slate-700">{JSON.stringify(payload, null, 2)}</pre>
      </div>
    )
  }

  return (
    <div className="rounded-lg border border-slate-200 bg-slate-50 px-3 py-2 text-xs">
      <div className="flex items-center justify-between text-[11px] text-slate-600">
        <span className="inline-flex items-center gap-1 font-mono font-semibold">
          <Activity className="h-3.5 w-3.5 text-indigo-500" />
          {ev.event_type} · #{ev.seq}
        </span>
        <span className="font-mono text-slate-400">{ts}</span>
      </div>
      <div className="mt-1 font-mono text-[11px] text-slate-700">{JSON.stringify(payload)}</div>
    </div>
  )
}

export function RunDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const runId = Number(id)

  const [run, setRun] = useState<RunDetail | null>(null)
  const [workflow, setWorkflow] = useState<WorkflowDTO | null>(null)
  const [selectedStepKey, setSelectedStepKey] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  // Approval 状态
  const [approveComment, setApproveComment] = useState('')
  const [approving, setApproving] = useState(false)
  const [approvalDiff, setApprovalDiff] = useState<RunDiffResult | null>(null)

  // Step 观测状态（Logs / Events 标签页）
  const [activeTab, setActiveTab] = useState<'logs' | 'events'>('logs')
  const [logs, setLogs] = useState<StepLogsDetail | null>(null)
  const [events, setEvents] = useState<StepEventDetail[]>([])
  const [artifactModal, setArtifactModal] = useState<{ path: string; text: string; contentType: string } | null>(null)

  // Git 交付状态
  const [diffOpen, setDiffOpen] = useState(false)
  const [diffData, setDiffData] = useState<RunDiffResult | null>(null)
  const [diffLoading, setDiffLoading] = useState(false)
  const [pushRemote, setPushRemote] = useState('origin')
  const [pushForce, setPushForce] = useState(false)
  const [mergeTarget, setMergeTarget] = useState('')
  const [mergeStrategy, setMergeStrategy] = useState<'merge' | 'ff_only'>('merge')
  const [gitBusy, setGitBusy] = useState(false)
  const [mergeConflict, setMergeConflict] = useState<MergeConflictData | null>(null)

  const refreshRun = useCallback(async () => {
    if (!runId) return
    try {
      const r = await api.getRun(runId)
      setRun(r)
      setMergeTarget((prev) => prev || r.base_branch || 'main')
      if (!selectedStepKey && r.steps.length > 0) {
        const waiting = r.steps.find((s) => s.status === 'waiting_approval')
        setSelectedStepKey(waiting?.step_key || r.steps[0].step_key)
      }
      if (!workflow) {
        try {
          const wf = await api.getWorkflow(r.workflow_id)
          setWorkflow(wf)
        } catch {
          // ignore
        }
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载运行详情失败')
    }
  }, [runId, selectedStepKey, workflow])

  useEffect(() => {
    void refreshRun()
  }, [refreshRun])

  useEffect(() => {
    if (!run) return
    const isTerminal = run.status === 'succeeded' || run.status === 'failed' || run.status === 'cancelled'
    if (isTerminal) return
    const timer = setInterval(() => void refreshRun(), 1500)
    return () => clearInterval(timer)
  }, [run, refreshRun])

  const selectedStep = useMemo(
    () => run?.steps.find((s) => s.step_key === selectedStepKey) || null,
    [run, selectedStepKey],
  )

  const selectedStepDef = useMemo(() => {
    if (!run || !selectedStepKey) return null
    return run.definition_snapshot?.steps?.find((s) => s.key === selectedStepKey) || null
  }, [run, selectedStepKey])

  const stepDetailSeqRef = useRef(0)
  const selectedStepKeyRef = useRef(selectedStepKey)
  selectedStepKeyRef.current = selectedStepKey

  const loadStepDetails = useCallback(async () => {
    if (!run || !selectedStep) return
    const reqSeq = ++stepDetailSeqRef.current
    const stepKeySnap = selectedStep.step_key
    try {
      const [l, ev] = await Promise.all([
        api.getStepLogs(run.id, selectedStep.step_key).catch(() => null),
        api.getStepEvents(run.id, selectedStep.step_key).catch(() => null),
      ])
      if (stepDetailSeqRef.current !== reqSeq || selectedStepKeyRef.current !== stepKeySnap) return
      if (l) setLogs(l)
      if (ev) setEvents(ev.items || [])
    } catch {
      // ignore transient
    }
  }, [run, selectedStep])

  useEffect(() => {
    void loadStepDetails()
  }, [loadStepDetails])

  // 当审批节点启用 show_git_diff 且当前处于 waiting_approval 时自动拉取实时 Git Diff
  useEffect(() => {
    if (
      !run ||
      !selectedStep ||
      selectedStep.type !== 'approval' ||
      selectedStep.status !== 'waiting_approval' ||
      !selectedStep.show_git_diff ||
      run.workspace_mode !== 'git_worktree'
    ) {
      setApprovalDiff(null)
      return
    }
    let active = true
    api
      .getRunDiff(run.id)
      .then((res) => {
        if (active) setApprovalDiff(res)
      })
      .catch(() => {})
    return () => {
      active = false
    }
  }, [run, selectedStep])

  const graph = useMemo(() => {
    if (!run) return { nodes: [], edges: [] }
    const stepMap = Object.fromEntries(run.steps.map((s) => [s.step_key, s]))
    if (run.definition_snapshot?.steps?.length) {
      return definitionToGraph(run.definition_snapshot, stepMap)
    }
    if (workflow?.definition?.steps?.length) {
      return definitionToGraph(workflow.definition, stepMap)
    }
    return definitionToGraph(
      {
        schema_version: 'v1',
        steps: run.steps.map((s) => ({ key: s.step_key, name: s.step_key, type: s.type })),
      },
      stepMap,
    )
  }, [run, workflow])

  const handleApprove = async (decision: ApprovalDecision) => {
    if (!run || !selectedStep) return
    if (decision === 'retry' && !approveComment.trim()) {
      setError('打回重跑必须填写修改意见（comment），将自动注入目标 Agent 下一轮 Prompt')
      return
    }
    setApproving(true)
    setError('')
    setNotice('')
    try {
      await api.approveStep(run.id, selectedStep.step_key, decision, approveComment.trim())
      setApproveComment('')
      setNotice(
        decision === 'approve'
          ? '审批已通过，工作流将继续执行下游步骤'
          : decision === 'retry'
            ? '已打回重跑：正在回退分支基线并重新调度目标 Agent 节点'
            : '已拒绝审批，下游步骤已跳过',
      )
      await refreshRun()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '审批操作失败')
    } finally {
      setApproving(false)
    }
  }

  const handleCancel = async () => {
    if (!run) return
    try {
      const updated = await api.cancelRun(run.id)
      setRun(updated)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '取消运行失败')
    }
  }

  const openArtifact = async (path: string) => {
    if (!run) return
    try {
      const art = await api.readArtifact(run.id, path)
      setArtifactModal({ path, text: art.text, contentType: art.contentType })
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '读取产物失败')
    }
  }

  const handleLoadDiff = async () => {
    if (!run) return
    setDiffOpen(true)
    setDiffLoading(true)
    setError('')
    try {
      const res = await api.getRunDiff(run.id)
      setDiffData(res)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '读取 Git Diff 失败')
    } finally {
      setDiffLoading(false)
    }
  }

  const handlePushBranch = async () => {
    if (!run) return
    setGitBusy(true)
    setError('')
    setNotice('')
    try {
      const res = await api.pushRunBranch(run.id, { remote: pushRemote.trim() || 'origin', force: pushForce })
      setNotice(`已推送分支 ${res.branch_name} 至远端 ${res.remote} (${res.head_commit.slice(0, 7)})`)
      await refreshRun()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Push 分支失败')
    } finally {
      setGitBusy(false)
    }
  }

  const handleMergeBranch = async (replaceIdenticalUntracked = false) => {
    if (!run) return
    setGitBusy(true)
    setError('')
    setNotice('')
    setMergeConflict(null)
    try {
      const res = await api.mergeRunBranch(run.id, {
        target_branch: mergeTarget.trim() || run.base_branch || 'main',
        strategy: mergeStrategy,
        replace_identical_untracked: replaceIdenticalUntracked,
      })
      setNotice(
        `已安全合并 ${res.branch_name} -> ${res.target_branch} (commit ${res.merge_commit_sha.slice(0, 7)})`,
      )
      await refreshRun()
    } catch (err) {
      if (err instanceof ApiError && err.status === 409 && err.data && typeof err.data === 'object') {
        setMergeConflict(err.data as MergeConflictData)
      }
      setError(err instanceof ApiError ? err.message : '安全合并失败')
    } finally {
      setGitBusy(false)
    }
  }

  const handleDiscardBranch = async () => {
    if (!run) return
    if (!window.confirm(`确认清理临时 Worktree 与本地分支 ${run.branch_name}？此操作不可撤销。`)) return
    setGitBusy(true)
    setError('')
    setNotice('')
    try {
      const res = await api.discardRunBranch(run.id)
      setNotice(`已清理分支与工作树 ${res.branch_name}`)
      setDiffOpen(false)
      await refreshRun()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '清理分支失败')
    } finally {
      setGitBusy(false)
    }
  }

  if (!run) {
    return <div className="flex h-full items-center justify-center text-sm text-slate-500">正在加载运行实例...</div>
  }

  const isTerminal = run.status === 'succeeded' || run.status === 'failed' || run.status === 'cancelled'
  const isGitWorktree = run.workspace_mode === 'git_worktree' && Boolean(run.branch_name)
  const retryCfg = (selectedStepDef?.with?.on_reject_retry as OnRejectRetryConfig | undefined) || null
  const approvalMessage = String(selectedStepDef?.with?.message || '')

  return (
    <div className="flex h-full flex-col">
      {/* 顶栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 bg-white px-5 py-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <button
            type="button"
            onClick={() => navigate('/runs')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-600 hover:bg-slate-50"
          >
            <ArrowLeft className="h-3.5 w-3.5" />
            运行历史
          </button>
          <span className="font-mono text-sm font-bold text-slate-900">Run #{run.id}</span>
          {workflow && <span className="text-sm text-slate-600">{workflow.name}</span>}
          <span className="font-mono text-xs text-slate-400">v{run.workflow_version}</span>
          <StatusBadge status={run.status} />
          {isGitWorktree && <DeliveryStatusBadge status={run.delivery_status} />}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {Object.entries(run.outputs || {}).map(([k, v]) => (
            <button
              key={k}
              type="button"
              onClick={() => void openArtifact(String(v))}
              className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
            >
              <FileText className="h-3.5 w-3.5" />
              {k}
            </button>
          ))}
          {isGitWorktree && run.delivery_status !== 'discarded' && (
            <button
              type="button"
              onClick={() => void handleLoadDiff()}
              className="inline-flex items-center gap-1 rounded-lg border border-slate-200 bg-slate-50 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100"
            >
              <GitBranch className="h-3.5 w-3.5 text-indigo-600" />
              查看 Diff
            </button>
          )}
          {!isTerminal && (
            <button
              type="button"
              onClick={() => void handleCancel()}
              className="inline-flex items-center gap-1 rounded-lg border border-rose-200 bg-rose-50 px-3 py-1.5 text-xs font-medium text-rose-700 hover:bg-rose-100"
            >
              <StopCircle className="h-3.5 w-3.5" />
              取消运行
            </button>
          )}
        </div>
      </div>

      {/* 项目 / Spec / Git 元信息条 */}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-slate-200 bg-slate-50 px-5 py-2 text-xs text-slate-600">
        {run.project_name && (
          <span className="inline-flex items-center gap-1 font-medium text-slate-800">
            <FolderGit2 className="h-3.5 w-3.5 text-indigo-600" />
            {run.project_name} <span className="font-mono text-slate-400">({run.project_key})</span>
          </span>
        )}
        <span className="rounded bg-white px-1.5 py-0.5 font-mono text-[11px] text-slate-500 border border-slate-200">
          {run.workspace_mode}
        </span>
        {run.spec_path && (
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-teal-700">
            <FileText className="h-3.5 w-3.5" />
            {run.spec_path}
          </span>
        )}
        {run.branch_name && (
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-indigo-700">
            <GitBranch className="h-3.5 w-3.5" />
            {run.branch_name}
            {run.base_branch ? ` ← ${run.base_branch}` : ''}
          </span>
        )}
        {run.base_commit && (
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-slate-500">
            <GitCommitHorizontal className="h-3.5 w-3.5" />
            {run.base_commit.slice(0, 7)}
            {run.head_commit && run.head_commit !== run.base_commit ? `..${run.head_commit.slice(0, 7)}` : ''}
          </span>
        )}
        {run.merged_target_branch && (
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-emerald-700">
            <GitMerge className="h-3.5 w-3.5" />
            已合并至 {run.merged_target_branch} ({run.merge_commit_sha?.slice(0, 7)}) by {run.merged_by}
          </span>
        )}
      </div>

      {error && (
        <div role="alert" className="border-b border-rose-200 bg-rose-50 px-5 py-2 text-xs text-rose-700">
          {error}
        </div>
      )}
      {notice && (
        <div className="border-b border-emerald-200 bg-emerald-50 px-5 py-2 text-xs text-emerald-800">{notice}</div>
      )}

      {/* 上半部：只读 DAG 监控画布 */}
      <div className="h-[34%] min-h-[210px] border-b border-slate-200 bg-slate-50">
        <ReactFlowProvider>
          <RunDAGCanvas
            graphNodes={graph.nodes}
            graphEdges={graph.edges}
            selectedStepKey={selectedStepKey}
            onSelectStep={setSelectedStepKey}
          />
        </ReactFlowProvider>
      </div>

      {/* 步骤快捷切换栏 */}
      {run.steps.length > 0 && (
        <div className="flex items-center gap-2 overflow-x-auto border-b border-slate-200 bg-slate-50/70 px-5 py-2">
          <span className="shrink-0 text-[11px] font-semibold uppercase tracking-wide text-slate-400">步骤列表:</span>
          {run.steps.map((s) => {
            const active = s.step_key === selectedStepKey
            return (
              <button
                key={s.step_key}
                type="button"
                onClick={() => setSelectedStepKey(s.step_key)}
                className={`inline-flex shrink-0 items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition ${
                  active
                    ? 'border-indigo-400 bg-indigo-50 text-indigo-800 shadow-2xs'
                    : 'border-slate-200 bg-white text-slate-700 hover:bg-slate-50'
                }`}
              >
                <span className="font-mono">{s.step_key}</span>
                {s.commit_sha && (
                  <span className="rounded bg-emerald-50 px-1 font-mono text-[10px] text-emerald-700">
                    {s.commit_sha.slice(0, 7)}
                  </span>
                )}
                <StatusBadge status={s.status} />
              </button>
            )
          })}
        </div>
      )}

      {/* 下半部：Git 交付面板 + 选中步骤详情 */}
      <div className="min-h-0 flex-1 overflow-auto bg-white p-5">
        <div className="mx-auto max-w-6xl space-y-5">
          {/* Git Worktree 分支交付闭环区 */}
          {isGitWorktree && isTerminal && run.delivery_status !== 'discarded' && (
            <div className="rounded-xl border border-indigo-200 bg-indigo-50/40 p-4 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <GitMerge className="h-4 w-4 text-indigo-700" />
                  <span className="text-sm font-bold text-indigo-950">Git 分支交付闭环</span>
                  <DeliveryStatusBadge status={run.delivery_status} />
                  {run.diff_stat && (
                    <span className="font-mono text-[11px] text-slate-600">{run.diff_stat.split('\n').pop()}</span>
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={diffLoading}
                    onClick={() => void handleLoadDiff()}
                    className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-white px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-50"
                  >
                    <RefreshCw className={`h-3.5 w-3.5 ${diffLoading ? 'animate-spin' : ''}`} />
                    {diffOpen ? '刷新 Diff' : '查看实时 Diff'}
                  </button>
                  <button
                    type="button"
                    disabled={gitBusy}
                    onClick={() => void handleDiscardBranch()}
                    className="inline-flex items-center gap-1 rounded-lg border border-rose-200 bg-white px-2.5 py-1 text-xs font-medium text-rose-700 hover:bg-rose-50 disabled:opacity-50"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                    清理分支 (Discard)
                  </button>
                </div>
              </div>

              {(run.delivery_status === 'pending' || run.delivery_status === 'pushed') && (
                <div className="grid gap-3 md:grid-cols-2">
                  {/* Push 卡片 */}
                  <div className="flex flex-wrap items-center gap-2 rounded-lg border border-slate-200 bg-white p-3">
                    <span className="text-xs font-semibold text-slate-700">Push 远端:</span>
                    <input
                      value={pushRemote}
                      onChange={(e) => setPushRemote(e.target.value)}
                      placeholder="origin"
                      className="w-24 rounded-md border border-slate-300 px-2 py-1 font-mono text-xs"
                    />
                    <label className="inline-flex cursor-pointer items-center gap-1 text-xs text-slate-600">
                      <input
                        type="checkbox"
                        checked={pushForce}
                        onChange={(e) => setPushForce(e.target.checked)}
                        className="rounded border-slate-300"
                      />
                      force
                    </label>
                    <button
                      type="button"
                      disabled={gitBusy}
                      onClick={() => void handlePushBranch()}
                      className="ml-auto inline-flex items-center gap-1 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-700 disabled:opacity-50"
                    >
                      <Upload className="h-3.5 w-3.5" />
                      Push 分支
                    </button>
                  </div>

                  {/* Merge 卡片（仅 succeeded Run 可合并） */}
                  {run.status === 'succeeded' && (
                    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-slate-200 bg-white p-3">
                      <span className="text-xs font-semibold text-slate-700">合并至:</span>
                      <input
                        value={mergeTarget}
                        onChange={(e) => setMergeTarget(e.target.value)}
                        placeholder="main"
                        className="w-28 rounded-md border border-slate-300 px-2 py-1 font-mono text-xs"
                      />
                      <select
                        value={mergeStrategy}
                        onChange={(e) => setMergeStrategy(e.target.value as 'merge' | 'ff_only')}
                        className="rounded-md border border-slate-300 bg-white px-2 py-1 text-xs"
                      >
                        <option value="merge">merge (--no-ff)</option>
                        <option value="ff_only">ff_only</option>
                      </select>
                      <button
                        type="button"
                        disabled={gitBusy}
                        onClick={() => void handleMergeBranch(false)}
                        className="ml-auto inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-50"
                      >
                        <GitMerge className="h-3.5 w-3.5" />
                        安全合并 Merge
                      </button>
                    </div>
                  )}
                </div>
              )}

              {/* 结构化 409 合并冲突详情卡片 */}
              {mergeConflict && (
                <div className="rounded-lg border border-amber-300 bg-amber-50 p-3 text-xs text-amber-950 space-y-2">
                  <div className="flex items-center gap-1.5 font-semibold">
                    <AlertTriangle className="h-4 w-4 text-amber-600" />
                    合并受阻：{mergeConflict.reason}
                  </div>
                  {mergeConflict.conflicted_files && mergeConflict.conflicted_files.length > 0 && (
                    <div>
                      <span className="font-medium">冲突文件：</span>
                      <span className="font-mono">{mergeConflict.conflicted_files.join(', ')}</span>
                    </div>
                  )}
                  {mergeConflict.dirty_files && mergeConflict.dirty_files.length > 0 && (
                    <div>
                      <span className="font-medium">主仓未提交修改：</span>
                      <span className="font-mono">{mergeConflict.dirty_files.join(', ')}</span>
                    </div>
                  )}
                  {mergeConflict.blocking_files && mergeConflict.blocking_files.length > 0 && (
                    <div>
                      <span className="font-medium">阻挡合并的未跟踪文件：</span>
                      <span className="font-mono">{mergeConflict.blocking_files.join(', ')}</span>
                    </div>
                  )}
                  {mergeConflict.checked_out_worktree && (
                    <div>
                      <span className="font-medium">目标分支被其他 Worktree 检出：</span>
                      <span className="font-mono">{mergeConflict.checked_out_worktree}</span>
                    </div>
                  )}
                  {mergeConflict.reason === 'untracked_blocking_files' && (
                    <button
                      type="button"
                      disabled={gitBusy}
                      onClick={() => void handleMergeBranch(true)}
                      className="inline-flex items-center gap-1 rounded-lg bg-amber-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-amber-700 disabled:opacity-50"
                    >
                      <GitMerge className="h-3.5 w-3.5" />
                      覆盖内容一致的未跟踪文件并重试合并
                    </button>
                  )}
                </div>
              )}
            </div>
          )}

          {/* 展开的实时 Git Diff 视图 */}
          {diffOpen && diffData && (
            <div className="space-y-2 rounded-xl border border-slate-200 bg-slate-50 p-4">
              <div className="flex items-center justify-between">
                <div className="font-mono text-xs font-semibold text-slate-800">
                  Git Diff: {diffData.base_commit.slice(0, 7)}..{diffData.head_commit.slice(0, 7)} ({diffData.branch_name})
                </div>
                <button
                  type="button"
                  onClick={() => setDiffOpen(false)}
                  className="text-xs text-slate-500 hover:text-slate-800"
                >
                  收起 Diff
                </button>
              </div>
              {diffData.diff_stat && (
                <pre className="rounded-lg border border-slate-200 bg-white p-2.5 font-mono text-[11px] text-slate-700">
                  {diffData.diff_stat}
                </pre>
              )}
              <DiffPatchView patch={diffData.diff_patch} truncated={diffData.truncated} />
            </div>
          )}

          {/* 选中步骤详情 */}
          {!selectedStep ? (
            <div className="text-sm text-slate-400">点击上方画布中的任意节点查看执行详情、结构化事件流或进行审批。</div>
          ) : (
            <div className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-100 pb-3">
                <div className="flex flex-wrap items-center gap-2.5">
                  <span className="font-mono text-sm font-bold text-slate-900">{selectedStep.step_key}</span>
                  <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-xs text-slate-600">
                    {selectedStep.type}
                  </span>
                  <StatusBadge status={selectedStep.status} />
                  <span className="font-mono text-xs text-slate-400">
                    revision {selectedStep.revision} · attempt {selectedStep.attempt}
                  </span>
                  {selectedStep.commit_sha && (
                    <span className="inline-flex items-center gap-1 rounded bg-emerald-50 px-2 py-0.5 font-mono text-xs text-emerald-700">
                      <GitCommitHorizontal className="h-3.5 w-3.5" />
                      {selectedStep.commit_sha.slice(0, 7)}
                    </span>
                  )}
                </div>
                {selectedStep.error_message && (
                  <div className="rounded-md bg-rose-50 px-2.5 py-1 text-xs text-rose-700">
                    错误：{selectedStep.error_message}
                  </div>
                )}
              </div>

              {selectedStep.approved_by && (
                <div className="rounded-lg border border-slate-200 bg-slate-50 px-3.5 py-2 text-xs text-slate-700">
                  审批人：<span className="font-semibold">{selectedStep.approved_by}</span>
                  {selectedStep.approval_comment && (
                    <span className="ml-3">意见：{selectedStep.approval_comment}</span>
                  )}
                </div>
              )}

              {/* 人工审批面板（approve / reject / retry + review_files + show_git_diff） */}
              {selectedStep.type === 'approval' && selectedStep.status === 'waiting_approval' && (
                <div className="space-y-3 rounded-xl border border-amber-200 bg-amber-50/50 p-4">
                  <div className="text-sm font-semibold text-amber-900">当前节点等待人工审批</div>
                  {approvalMessage && <p className="text-xs text-amber-900/90">{approvalMessage}</p>}

                  {selectedStep.review_files && selectedStep.review_files.length > 0 && (
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-xs font-medium text-amber-900">待审阅文件：</span>
                      {selectedStep.review_files.map((rf) => (
                        <button
                          key={rf}
                          type="button"
                          onClick={() => void openArtifact(rf)}
                          className="inline-flex items-center gap-1 rounded-md border border-amber-300 bg-white px-2.5 py-1 font-mono text-xs text-amber-900 hover:bg-amber-100"
                        >
                          <FileText className="h-3.5 w-3.5" />
                          {rf}
                        </button>
                      ))}
                    </div>
                  )}

                  {selectedStep.show_git_diff && approvalDiff && (
                    <div className="space-y-1.5">
                      <div className="text-xs font-semibold text-amber-900">当前分支变更预览：</div>
                      <DiffPatchView patch={approvalDiff.diff_patch} truncated={approvalDiff.truncated} />
                    </div>
                  )}

                  <textarea
                    rows={2}
                    value={approveComment}
                    onChange={(e) => setApproveComment(e.target.value)}
                    placeholder={
                      retryCfg?.target_step_key
                        ? '填写审批意见（通过/拒绝可选；打回重跑必填，将作为反馈注入目标 Agent Prompt）...'
                        : '填写审批意见（可选）...'
                    }
                    className="w-full rounded-lg border border-amber-200 bg-white px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                  />
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      disabled={approving}
                      onClick={() => void handleApprove('approve')}
                      className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-50"
                    >
                      <Check className="h-4 w-4" />
                      同意并继续
                    </button>
                    {retryCfg?.target_step_key && (
                      <button
                        type="button"
                        disabled={approving}
                        onClick={() => void handleApprove('retry')}
                        className="inline-flex items-center gap-1 rounded-lg bg-orange-600 px-4 py-2 text-xs font-semibold text-white hover:bg-orange-700 disabled:opacity-50"
                      >
                        <RotateCcw className="h-4 w-4" />
                        打回重跑 ({retryCfg.target_step_key})
                      </button>
                    )}
                    <button
                      type="button"
                      disabled={approving}
                      onClick={() => void handleApprove('reject')}
                      className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-4 py-2 text-xs font-semibold text-white hover:bg-rose-700 disabled:opacity-50"
                    >
                      <X className="h-4 w-4" />
                      拒绝并终止下游
                    </button>
                  </div>
                </div>
              )}

              {/* 日志 / 结构化事件流 标签切换 */}
              <div className="flex items-center justify-between border-b border-slate-200">
                <div className="flex items-center gap-4">
                  <button
                    type="button"
                    onClick={() => setActiveTab('logs')}
                    className={`border-b-2 pb-2 text-xs font-semibold transition ${
                      activeTab === 'logs'
                        ? 'border-indigo-600 text-indigo-700'
                        : 'border-transparent text-slate-500 hover:text-slate-700'
                    }`}
                  >
                    标准日志与产物
                  </button>
                  <button
                    type="button"
                    onClick={() => setActiveTab('events')}
                    className={`inline-flex items-center gap-1.5 border-b-2 pb-2 text-xs font-semibold transition ${
                      activeTab === 'events'
                        ? 'border-indigo-600 text-indigo-700'
                        : 'border-transparent text-slate-500 hover:text-slate-700'
                    }`}
                  >
                    结构化事件流
                    <span className="rounded-full bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600">
                      {events.length}
                    </span>
                  </button>
                </div>
                <button
                  type="button"
                  onClick={() => void loadStepDetails()}
                  className="mb-1.5 inline-flex items-center gap-1 text-xs text-slate-500 hover:text-indigo-600"
                >
                  <RefreshCw className="h-3.5 w-3.5" />
                  刷新
                </button>
              </div>

              {activeTab === 'logs' ? (
                logs ? (
                  <div className="space-y-3">
                    {logs.artifacts.length > 0 && (
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-xs font-semibold text-slate-500">产物文件：</span>
                        {logs.artifacts.map((art) => (
                          <button
                            key={art}
                            type="button"
                            onClick={() => void openArtifact(art)}
                            className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-slate-50 px-2.5 py-1 font-mono text-xs text-indigo-700 hover:bg-indigo-50"
                          >
                            <FileText className="h-3.5 w-3.5" />
                            {art}
                          </button>
                        ))}
                      </div>
                    )}

                    <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                      <div className="rounded-xl border border-slate-200 bg-slate-900 p-3">
                        <div className="mb-1.5 flex items-center gap-1.5 text-[11px] font-semibold text-slate-400">
                          <Terminal className="h-3.5 w-3.5" />
                          STDOUT
                        </div>
                        <pre className="max-h-60 overflow-auto text-xs text-emerald-300">
                          {logs.stdout || '(empty)'}
                        </pre>
                      </div>
                      <div className="rounded-xl border border-slate-200 bg-slate-900 p-3">
                        <div className="mb-1.5 text-[11px] font-semibold text-slate-400">STDERR</div>
                        <pre className="max-h-60 overflow-auto text-xs text-rose-300">
                          {logs.stderr || '(empty)'}
                        </pre>
                      </div>
                    </div>
                  </div>
                ) : (
                  <div className="text-xs text-slate-400">暂无日志记录。</div>
                )
              ) : events.length === 0 ? (
                <div className="rounded-xl border border-dashed border-slate-200 p-6 text-center text-xs text-slate-400">
                  当前步骤暂无结构化观测事件（CLI Agent 执行时将实时上报 thinking / tool_call / file_change / status）。
                </div>
              ) : (
                <div className="space-y-2.5">
                  {events.map((ev) => (
                    <StepEventCard key={ev.seq} ev={ev} />
                  ))}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {/* 产物预览弹窗 */}
      {artifactModal && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[82vh] w-full max-w-4xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-5 py-3.5">
              <div className="font-mono text-sm font-bold text-slate-900">{artifactModal.path}</div>
              <button
                type="button"
                onClick={() => setArtifactModal(null)}
                className="rounded-lg border border-slate-200 px-3 py-1 text-xs text-slate-600"
              >
                关闭
              </button>
            </div>
            <div className="flex-1 overflow-auto p-5">
              {artifactModal.contentType.includes('markdown') || artifactModal.path.endsWith('.md') ? (
                <div className="markdown-body text-sm">
                  <ReactMarkdown remarkPlugins={[remarkGfm]}>{artifactModal.text}</ReactMarkdown>
                </div>
              ) : (
                <pre className="rounded-lg bg-slate-900 p-4 text-xs text-slate-100">{artifactModal.text}</pre>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
