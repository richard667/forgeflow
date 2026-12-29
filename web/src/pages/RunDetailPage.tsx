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
  ArrowLeft,
  Check,
  FileText,
  MessageSquare,
  Send,
  StopCircle,
  Terminal,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import { useNavigate, useParams } from 'react-router-dom'
import remarkGfm from 'remark-gfm'
import { api, ApiError } from '../api/client'
import { StatusBadge } from '../components/StatusBadge'
import { WorkflowStepNode } from '../components/WorkflowStepNode'
import type {
  ChatMessageDetail,
  RunDetail,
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

export function RunDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const runId = Number(id)

  const [run, setRun] = useState<RunDetail | null>(null)
  const [workflow, setWorkflow] = useState<WorkflowDTO | null>(null)
  const [selectedStepKey, setSelectedStepKey] = useState<string | null>(null)
  const [error, setError] = useState('')

  // Chat 面板状态
  const [chatMsgs, setChatMsgs] = useState<ChatMessageDetail[]>([])
  const [chatInput, setChatInput] = useState('')
  const [chatSending, setChatSending] = useState(false)
  const [draftByKey, setDraftByKey] = useState<Record<string, { text: string; edited: boolean }>>({})
  const [specPreview, setSpecPreview] = useState(false)
  const [confirming, setConfirming] = useState(false)

  // Approval 状态
  const [approveComment, setApproveComment] = useState('')
  const [approving, setApproving] = useState(false)

  // Logs & Artifact 预览状态
  const [logs, setLogs] = useState<StepLogsDetail | null>(null)
  const [artifactModal, setArtifactModal] = useState<{ path: string; text: string; contentType: string } | null>(null)

  const refreshRun = useCallback(async () => {
    if (!runId) return
    try {
      const r = await api.getRun(runId)
      setRun(r)
      if (!selectedStepKey && r.steps.length > 0) {
        const waiting = r.steps.find((s) => s.status === 'waiting_input' || s.status === 'waiting_approval')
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

  // R34/F14: 按 run + step + revision 隔离 Spec 草案与人工编辑状态，并用请求序号防止切换步骤时乱序覆盖。
  const draftStateKey = run && selectedStep ? `${run.id}:${selectedStep.step_key}:${selectedStep.revision}` : ''
  const currentDraftEntry = draftStateKey ? draftByKey[draftStateKey] : undefined
  const draftSpec = currentDraftEntry?.text ?? ''
  const stepDetailSeqRef = useRef(0)
  const selectedStepKeyRef = useRef(selectedStepKey)
  selectedStepKeyRef.current = selectedStepKey

  const loadStepDetails = useCallback(async () => {
    if (!run || !selectedStep) return
    const reqSeq = ++stepDetailSeqRef.current
    const stepKeySnap = selectedStep.step_key
    const targetKey = `${run.id}:${selectedStep.step_key}:${selectedStep.revision}`
    try {
      if (selectedStep.type === 'chat') {
        const msgs = await api.listChatMessages(run.id, selectedStep.step_key)
        if (stepDetailSeqRef.current !== reqSeq || selectedStepKeyRef.current !== stepKeySnap) {
          return
        }
        setChatMsgs(msgs)
        const latestInRev = [...msgs].reverse().find((m) => m.revision === selectedStep.revision && m.role === 'assistant')
        const latestDraft = latestInRev?.draft_spec || ''
        if (latestDraft) {
          setDraftByKey((prev) => {
            if (prev[targetKey]?.edited) return prev
            return { ...prev, [targetKey]: { text: latestDraft, edited: false } }
          })
        }
      }
      const l = await api.getStepLogs(run.id, selectedStep.step_key)
      if (stepDetailSeqRef.current !== reqSeq || selectedStepKeyRef.current !== stepKeySnap) {
        return
      }
      setLogs(l)
    } catch {
      // ignore transient
    }
  }, [run, selectedStep])

  useEffect(() => {
    void loadStepDetails()
  }, [loadStepDetails])

  const graph = useMemo(() => {
    if (!run) return { nodes: [], edges: [] }
    const stepMap = Object.fromEntries(run.steps.map((s) => [s.step_key, s]))
    // R33: 优先使用该 Run 冻结的 definition_snapshot 构图，避免修改模板后历史 Run 图与真实步骤错位。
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

  const handleSendChat = async () => {
    if (!run || !selectedStep || !chatInput.trim()) return
    setChatSending(true)
    setError('')
    try {
      const reply = await api.sendChatMessage(run.id, selectedStep.step_key, chatInput.trim())
      setChatInput('')
      if (draftStateKey) {
        setDraftByKey((prev) => ({
          ...prev,
          [draftStateKey]: { text: reply.draft_spec || '', edited: false },
        }))
      }
      await loadStepDetails()
      await refreshRun()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '发送消息失败')
    } finally {
      setChatSending(false)
    }
  }

  const handleConfirmSpec = async () => {
    if (!run || !selectedStep) return
    setConfirming(true)
    setError('')
    try {
      // R34: 仅当用户明确手工编辑过草案内容时才传 spec_content，否则交给服务端按最新轮次/全历史汇总。
      const explicitSpec = currentDraftEntry?.edited ? currentDraftEntry.text.trim() || undefined : undefined
      await api.confirmChatStep(run.id, selectedStep.step_key, explicitSpec)
      await refreshRun()
      await loadStepDetails()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '定稿失败')
    } finally {
      setConfirming(false)
    }
  }

  const handleApprove = async (approved: boolean) => {
    if (!run || !selectedStep) return
    setApproving(true)
    setError('')
    try {
      await api.approveStep(run.id, selectedStep.step_key, approved, approveComment)
      setApproveComment('')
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

  if (!run) {
    return <div className="flex h-full items-center justify-center text-sm text-slate-500">正在加载运行实例...</div>
  }

  const isTerminal = run.status === 'succeeded' || run.status === 'failed' || run.status === 'cancelled'

  return (
    <div className="flex h-full flex-col">
      {/* 顶栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 bg-white px-5 py-3">
        <div className="flex items-center gap-3">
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
        </div>

        <div className="flex items-center gap-2">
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

      {error && (
        <div className="border-b border-rose-200 bg-rose-50 px-5 py-2 text-xs text-rose-700">{error}</div>
      )}

      {/* 上半部：只读 DAG 监控画布 */}
      <div className="h-[38%] min-h-[240px] border-b border-slate-200 bg-slate-50">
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
                <StatusBadge status={s.status} />
              </button>
            )
          })}
        </div>
      )}

      {/* 下半部：节点交互与观测面板 */}
      <div className="min-h-0 flex-1 overflow-auto bg-white p-5">
        {!selectedStep ? (
          <div className="text-sm text-slate-400">点击上方画布中的任意节点查看执行详情或进行交互。</div>
        ) : (
          <div className="mx-auto max-w-6xl space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-100 pb-3">
              <div className="flex items-center gap-2.5">
                <span className="font-mono text-sm font-bold text-slate-900">{selectedStep.step_key}</span>
                <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-xs text-slate-600">
                  {selectedStep.type}
                </span>
                <StatusBadge status={selectedStep.status} />
                <span className="font-mono text-xs text-slate-400">
                  revision {selectedStep.revision} · attempt {selectedStep.attempt}
                </span>
              </div>
              {selectedStep.error_message && (
                <div className="rounded-md bg-rose-50 px-2.5 py-1 text-xs text-rose-700">
                  错误：{selectedStep.error_message}
                </div>
              )}
            </div>

            {/* 人工审批面板 */}
            {selectedStep.type === 'approval' && selectedStep.status === 'waiting_approval' && (
              <div className="rounded-xl border border-amber-200 bg-amber-50/50 p-4 space-y-3">
                <div className="text-sm font-semibold text-amber-900">当前节点等待人工审批</div>
                <textarea
                  rows={2}
                  value={approveComment}
                  onChange={(e) => setApproveComment(e.target.value)}
                  placeholder="填写审批意见（可选）..."
                  className="w-full rounded-lg border border-amber-200 bg-white px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={approving}
                    onClick={() => void handleApprove(true)}
                    className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-4 py-2 text-xs font-semibold text-white hover:bg-emerald-700"
                  >
                    <Check className="h-4 w-4" />
                    同意并继续
                  </button>
                  <button
                    type="button"
                    disabled={approving}
                    onClick={() => void handleApprove(false)}
                    className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-4 py-2 text-xs font-semibold text-white hover:bg-rose-700"
                  >
                    <X className="h-4 w-4" />
                    拒绝并终止下游
                  </button>
                </div>
              </div>
            )}

            {/* Chat 需求对话与双向定稿工作台 */}
            {selectedStep.type === 'chat' && (
              <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
                <div className="flex h-[380px] flex-col rounded-xl border border-slate-200">
                  <div className="flex items-center gap-1.5 border-b border-slate-200 bg-slate-50 px-3.5 py-2 text-xs font-semibold text-slate-700">
                    <MessageSquare className="h-4 w-4 text-purple-600" />
                    多轮需求对话历史（保留全部修订轮次与评审反馈）
                  </div>
                  <div className="flex-1 space-y-3 overflow-y-auto p-3.5 text-sm">
                    {chatMsgs.map((m, idx) => (
                      <div
                        key={idx}
                        className={`rounded-xl px-3.5 py-2.5 text-xs leading-relaxed ${
                          m.role === 'user'
                            ? 'ml-8 bg-indigo-600 text-white'
                            : m.role === 'review_feedback'
                              ? 'border border-orange-300 bg-orange-50 text-orange-900'
                              : 'mr-8 border border-slate-200 bg-slate-50 text-slate-800'
                        }`}
                      >
                        <div className="mb-1 flex items-center justify-between text-[10px] opacity-75">
                          <span className="font-semibold uppercase">
                            {m.role === 'review_feedback' ? 'Spec Review 打回意见' : m.role}
                          </span>
                          <span>
                            rev {m.revision} · turn {m.turn}
                          </span>
                        </div>
                        <div className="whitespace-pre-wrap">{m.content}</div>
                      </div>
                    ))}
                  </div>
                  {selectedStep.status === 'waiting_input' && (
                    <div className="flex items-center gap-2 border-t border-slate-200 p-2.5">
                      <input
                        value={chatInput}
                        onChange={(e) => setChatInput(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                            e.preventDefault()
                            void handleSendChat()
                          }
                        }}
                        placeholder="输入需求补充内容，回车发送..."
                        className="flex-1 rounded-lg border border-slate-300 px-3 py-1.5 text-xs focus:border-indigo-500 focus:outline-none"
                      />
                      <button
                        type="button"
                        disabled={chatSending}
                        onClick={() => void handleSendChat()}
                        className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
                      >
                        <Send className="h-3.5 w-3.5" />
                        发送
                      </button>
                    </div>
                  )}
                </div>

                {/* Spec 草案与确认定稿 */}
                <div className="flex h-[380px] flex-col rounded-xl border border-slate-200">
                  <div className="flex items-center justify-between border-b border-slate-200 bg-slate-50 px-3.5 py-2">
                    <span className="text-xs font-semibold text-slate-700">Spec 草案 / 双向定稿</span>
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        onClick={() => setSpecPreview((v) => !v)}
                        className="text-xs font-medium text-indigo-600 hover:underline"
                      >
                        {specPreview ? '切换编辑' : 'Markdown 预览'}
                      </button>
                      {selectedStep.status === 'waiting_input' && (
                        <button
                          type="button"
                          disabled={confirming}
                          onClick={() => void handleConfirmSpec()}
                          className="rounded-lg bg-emerald-600 px-3 py-1 text-xs font-semibold text-white hover:bg-emerald-700 disabled:opacity-50"
                        >
                          {confirming ? '定稿中...' : '确认定稿'}
                        </button>
                      )}
                    </div>
                  </div>
                  {specPreview ? (
                    <div className="markdown-body flex-1 overflow-y-auto p-4 text-xs text-slate-800">
                      <ReactMarkdown remarkPlugins={[remarkGfm]}>
                        {draftSpec || '_暂未生成草案；留空直接点击「确认定稿」将由 AI 基于对话自动汇总生成 Spec。_'}
                      </ReactMarkdown>
                    </div>
                  ) : (
                    <textarea
                      value={draftSpec}
                      onChange={(e) => {
                        if (!draftStateKey) return
                        const val = e.target.value
                        setDraftByKey((prev) => ({ ...prev, [draftStateKey]: { text: val, edited: true } }))
                      }}
                      placeholder="AI 提议定稿时会自动填充草案；也可手工编辑或留空后直接点击「确认定稿」由模型汇总生成。"
                      className="flex-1 resize-none p-3.5 font-mono text-xs text-slate-800 focus:outline-none"
                    />
                  )}
                </div>
              </div>
            )}

            {/* 通用日志与产物区 */}
            {logs && (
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
                    <pre className="max-h-52 overflow-auto text-xs text-emerald-300">
                      {logs.stdout || '(empty)'}
                    </pre>
                  </div>
                  <div className="rounded-xl border border-slate-200 bg-slate-900 p-3">
                    <div className="mb-1.5 text-[11px] font-semibold text-slate-400">STDERR</div>
                    <pre className="max-h-52 overflow-auto text-xs text-rose-300">
                      {logs.stderr || '(empty)'}
                    </pre>
                  </div>
                </div>
              </div>
            )}
          </div>
        )}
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
              {artifactModal.contentType.includes('markdown') ? (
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
