import {
  addEdge,
  Background,
  Controls,
  MarkerType,
  MiniMap,
  ReactFlow,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
  useReactFlow,
  type Connection,
  type Edge,
} from '@xyflow/react'
import {
  ArrowLeft,
  Bot,
  CheckCircle2,
  CheckSquare,
  Code2,
  Cpu,
  LayoutGrid,
  MessageSquare,
  Play,
  Save,
  Server,
  Settings2,
  Sparkles,
  Terminal,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { api, ApiError } from '../api/client'
import { GlobalSettingsModal } from '../components/GlobalSettingsModal'
import { StatusBadge } from '../components/StatusBadge'
import { StepInspector } from '../components/StepInspector'
import { WorkflowStepNode } from '../components/WorkflowStepNode'
import type {
  AgentDTO,
  AssistantDTO,
  ModelConfig,
  StepDef,
  StepType,
  WorkerDTO,
  WorkflowDTO,
  WorkflowStatus,
  WorkspaceMode,
} from '../types/workflow'
import {
  AI_DEV_WORKFLOW_TEMPLATE,
  autoLayoutNodes,
  buildRejectEdges,
  cloneStepForDuplicate,
  createDefaultStep,
  createStepFromAgent,
  createStepFromAssistant,
  definitionToGraph,
  detectParallelHarnessWarnings,
  graphToDefinition,
  STEP_TYPE_META,
  wouldCreateCycle,
  type FlowNode,
} from '../utils/graph'

const nodeTypes = { workflowStep: WorkflowStepNode }

const PALETTE: Array<{ type: StepType; icon: typeof MessageSquare }> = [
  { type: 'chat', icon: MessageSquare },
  { type: 'agent', icon: Bot },
  { type: 'harness', icon: Cpu },
  { type: 'command', icon: Terminal },
  { type: 'approval', icon: CheckSquare },
]

function EditorCanvas() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const { screenToFlowPosition, fitView } = useReactFlow()
  const wrapperRef = useRef<HTMLDivElement>(null)

  const [workflow, setWorkflow] = useState<WorkflowDTO | null>(null)
  const [wfName, setWfName] = useState('')
  const [wfDesc, setWfDesc] = useState('')
  const [wfStatus, setWfStatus] = useState<WorkflowStatus>('draft')

  const [workspace, setWorkspace] = useState('')
  const [workerId, setWorkerId] = useState<number | null>(null)
  const [workspacePath, setWorkspacePath] = useState('')
  const [workspaceMode, setWorkspaceMode] = useState<WorkspaceMode>('isolated_copy')
  const [models, setModels] = useState<Record<string, ModelConfig>>({})
  const [params, setParams] = useState<Record<string, unknown>>({})
  const [topOutputs, setTopOutputs] = useState<Record<string, string>>({})
  const [customAgents, setCustomAgents] = useState<AgentDTO[]>([])
  const [assistants, setAssistants] = useState<AssistantDTO[]>([])
  const [workers, setWorkers] = useState<WorkerDTO[]>([])

  const [nodes, setNodes, onNodesChange] = useNodesState<FlowNode>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const [selectedId, setSelectedId] = useState<string | null>(null)

  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [notice, setNotice] = useState<{ type: 'ok' | 'err'; text: string } | null>(null)
  const [errorStepKey, setErrorStepKey] = useState<string | null>(null)

  const [settingsOpen, setSettingsOpen] = useState(false)
  const [jsonModalOpen, setJsonModalOpen] = useState(false)
  const [runModalOpen, setRunModalOpen] = useState(false)
  const [runParamsText, setRunParamsText] = useState('{}')

  useEffect(() => {
    if (!id) return
    let active = true
    setLoading(true)
    Promise.all([
      api.getWorkflow(Number(id)),
      api.listAllAgents().catch(() => ({ items: [], total: 0 })),
      api.listAllAssistants().catch(() => ({ items: [], total: 0 })),
      api.listAllWorkers().catch(() => ({ items: [], total: 0 })),
    ])
      .then(([wf, agentRes, assistantRes, workerRes]) => {
        if (!active) return
        setCustomAgents(agentRes.items || [])
        setAssistants(assistantRes.items || [])
        setWorkers(workerRes.items || [])
        setWorkflow(wf)
        setWfName(wf.name)
        setWfDesc(wf.description || '')
        setWfStatus(wf.status)
        setWorkerId(wf.worker_id ?? null)
        setWorkspacePath(wf.workspace_path || wf.definition?.workspace || '')
        setWorkspaceMode(wf.workspace_mode || 'isolated_copy')
        setWorkspace(wf.definition?.workspace || '')
        setModels(wf.definition?.models || {})
        setParams(wf.definition?.params || {})
        setTopOutputs(wf.definition?.outputs || {})
        const g = definitionToGraph(wf.definition)
        setNodes(g.nodes)
        setEdges(g.edges)
        setRunParamsText(JSON.stringify(wf.definition?.params || {}, null, 2))
        setTimeout(() => void fitView({ padding: 0.2 }), 50)
      })
      .catch((err) => {
        if (!active) return
        setNotice({ type: 'err', text: err instanceof ApiError ? err.message : '加载工作流失败' })
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
    }
  }, [id, setNodes, setEdges, fitView])

  const warnings = useMemo(() => detectParallelHarnessWarnings(nodes, edges), [nodes, edges])

  const decoratedNodes = useMemo(
    () =>
      nodes.map((n) => ({
        ...n,
        data: {
          ...n.data,
          hasWarning: Boolean(warnings[n.id]),
          warningText: warnings[n.id],
          hasError: errorStepKey === n.id,
        },
      })),
    [nodes, warnings, errorStepKey],
  )

  const selectedNode = useMemo(
    () => decoratedNodes.find((n) => n.id === selectedId) || null,
    [decoratedNodes, selectedId],
  )

  const syncRejectEdges = useCallback(
    (nextNodes: FlowNode[]) => {
      setEdges((eds) => [...eds.filter((e) => !e.data?.isRejectEdge), ...buildRejectEdges(nextNodes)])
    },
    [setEdges],
  )

  const onConnect = useCallback(
    (conn: Connection) => {
      if (!conn.source || !conn.target) return
      if (wouldCreateCycle(edges, conn.source, conn.target)) {
        setNotice({ type: 'err', text: `禁止成环：不能将 ${conn.source} 连接到 ${conn.target}` })
        return
      }
      setNotice(null)
      setEdges((eds) =>
        addEdge(
          {
            ...conn,
            id: `${conn.source}->${conn.target}`,
            type: 'smoothstep',
            markerEnd: { type: MarkerType.ArrowClosed, color: '#64748b' },
            style: { stroke: '#64748b', strokeWidth: 1.8 },
          },
          eds,
        ),
      )
    },
    [edges, setEdges],
  )

  const addNodeAtPosition = useCallback(
    (type: StepType, position: { x: number; y: number }) => {
      const existingKeys = new Set(nodes.map((n) => n.id))
      let idx = nodes.length + 1
      let step = createDefaultStep(type, idx, Object.keys(models)[0])
      while (existingKeys.has(step.key)) {
        idx++
        step = createDefaultStep(type, idx, Object.keys(models)[0])
      }
      const newNode: FlowNode = {
        id: step.key,
        type: 'workflowStep',
        position,
        data: { step },
      }
      const nextNodes = [...nodes, newNode]
      setNodes(nextNodes)
      setSelectedId(newNode.id)
      setNotice(null)
    },
    [nodes, models, setNodes],
  )

  const addCustomAgentAtPosition = useCallback(
    (agent: AgentDTO, position: { x: number; y: number }) => {
      const existingKeys = new Set(nodes.map((n) => n.id))
      const step = createStepFromAgent(agent, existingKeys)
      const newNode: FlowNode = {
        id: step.key,
        type: 'workflowStep',
        position,
        data: { step },
      }
      setNodes((prev) => [...prev, newNode])
      setSelectedId(newNode.id)
      setNotice(null)
    },
    [nodes, setNodes],
  )

  const addAssistantAtPosition = useCallback(
    (assistant: AssistantDTO, position: { x: number; y: number }) => {
      const existingKeys = new Set(nodes.map((n) => n.id))
      const step = createStepFromAssistant(assistant, existingKeys)
      const newNode: FlowNode = {
        id: step.key,
        type: 'workflowStep',
        position,
        data: { step },
      }
      setNodes((prev) => [...prev, newNode])
      setSelectedId(newNode.id)
      setNotice(null)
    },
    [nodes, setNodes],
  )

  const handleDuplicateNode = useCallback(
    (sourceKey: string) => {
      const source = nodes.find((n) => n.id === sourceKey)
      if (!source) return
      const existingKeys = new Set(nodes.map((n) => n.id))
      const clonedStep = cloneStepForDuplicate(source.data.step, existingKeys)
      const newNode: FlowNode = {
        id: clonedStep.key,
        type: 'workflowStep',
        position: { x: source.position.x + 50, y: source.position.y + 110 },
        data: { step: clonedStep },
      }
      setNodes((prev) => [...prev, newNode])
      setSelectedId(newNode.id)
      setNotice({ type: 'ok', text: `已复制节点 "${source.data.step.name}" 为新实例 ${clonedStep.key}` })
    },
    [nodes, setNodes],
  )

  const onDragStart = (e: DragEvent, type: StepType) => {
    e.dataTransfer.setData('application/forgeflow-step', type)
    e.dataTransfer.effectAllowed = 'move'
  }

  const onDragStartAgent = (e: DragEvent, agentKey: string) => {
    e.dataTransfer.setData('application/forgeflow-agent', agentKey)
    e.dataTransfer.effectAllowed = 'move'
  }

  const onDragStartAssistant = (e: DragEvent, assistantKey: string) => {
    e.dataTransfer.setData('application/forgeflow-assistant', assistantKey)
    e.dataTransfer.effectAllowed = 'move'
  }

  const onDragOver = useCallback((e: DragEvent) => {
    e.preventDefault()
    e.dataTransfer.dropEffect = 'move'
  }, [])

  const onDrop = useCallback(
    (e: DragEvent) => {
      e.preventDefault()
      const pos = screenToFlowPosition({ x: e.clientX, y: e.clientY })
      const agentKey = e.dataTransfer.getData('application/forgeflow-agent')
      if (agentKey) {
        const agent = customAgents.find((a) => a.key === agentKey)
        if (agent) addCustomAgentAtPosition(agent, pos)
        return
      }
      const asstKey = e.dataTransfer.getData('application/forgeflow-assistant')
      if (asstKey) {
        const asst = assistants.find((a) => a.key === asstKey)
        if (asst) addAssistantAtPosition(asst, pos)
        return
      }
      const type = e.dataTransfer.getData('application/forgeflow-step') as StepType
      if (!type || !STEP_TYPE_META[type]) return
      addNodeAtPosition(type, pos)
    },
    [screenToFlowPosition, addNodeAtPosition, customAgents, addCustomAgentAtPosition, assistants, addAssistantAtPosition],
  )

  const handleUpdateStep = useCallback(
    (oldKey: string, nextStep: StepDef) => {
      if (nextStep.key !== oldKey && nodes.some((n) => n.id === nextStep.key)) {
        setNotice({ type: 'err', text: `节点 Key "${nextStep.key}" 已存在` })
        return
      }
      const nextNodes = nodes.map((n) =>
        n.id === oldKey ? { ...n, id: nextStep.key, data: { ...n.data, step: nextStep } } : n,
      )
      setNodes(nextNodes)
      if (nextStep.key !== oldKey) {
        setEdges((eds) =>
          eds
            .filter((e) => !e.data?.isRejectEdge)
            .map((e) => ({
              ...e,
              id: `${e.source === oldKey ? nextStep.key : e.source}->${e.target === oldKey ? nextStep.key : e.target}`,
              source: e.source === oldKey ? nextStep.key : e.source,
              target: e.target === oldKey ? nextStep.key : e.target,
            }))
            .concat(buildRejectEdges(nextNodes)),
        )
        setSelectedId(nextStep.key)
      } else {
        syncRejectEdges(nextNodes)
      }
      setErrorStepKey(null)
    },
    [nodes, setNodes, setEdges, syncRejectEdges],
  )

  const handleDeleteNode = useCallback(
    (key: string) => {
      const nextNodes = nodes.filter((n) => n.id !== key)
      setNodes(nextNodes)
      setEdges((eds) =>
        eds
          .filter((e) => !e.data?.isRejectEdge && e.source !== key && e.target !== key)
          .concat(buildRejectEdges(nextNodes)),
      )
      if (selectedId === key) setSelectedId(null)
    },
    [nodes, selectedId, setNodes, setEdges],
  )

  const handleAutoLayout = (dir: 'LR' | 'TB') => {
    const next = autoLayoutNodes(nodes, edges, dir)
    setNodes(next)
    setTimeout(() => void fitView({ padding: 0.2 }), 50)
  }

  const handleLoadAITemplate = () => {
    setModels(structuredClone(AI_DEV_WORKFLOW_TEMPLATE.models || {}))
    setParams(structuredClone(AI_DEV_WORKFLOW_TEMPLATE.params || {}))
    setTopOutputs(structuredClone(AI_DEV_WORKFLOW_TEMPLATE.outputs || {}))
    const g = definitionToGraph(AI_DEV_WORKFLOW_TEMPLATE)
    setNodes(g.nodes)
    setEdges(g.edges)
    setSelectedId(null)
    setNotice({ type: 'ok', text: '已载入完整 6 节点 AI 研发交付流模板（直接读取仓库 Spec，可继续拖拽修改）' })
    setTimeout(() => void fitView({ padding: 0.15 }), 50)
  }

  const currentDefinition = useMemo(
    () =>
      graphToDefinition(nodes, edges, {
        schema_version: 'v1',
        workspace,
        params,
        models,
        outputs: topOutputs,
      }),
    [nodes, edges, workspace, params, models, topOutputs],
  )

  const handleSave = async (targetStatus: WorkflowStatus) => {
    if (!workflow) return
    setSaving(true)
    setNotice(null)
    setErrorStepKey(null)
    try {
      const updated = await api.updateWorkflow(workflow.id, {
        name: wfName.trim() || workflow.name,
        description: wfDesc.trim(),
        status: targetStatus,
        definition: currentDefinition,
        worker_id: workerId,
        workspace_path: workspacePath.trim(),
        workspace_mode: workspaceMode,
        expected_version: workflow.version,
      })
      setWorkflow(updated)
      setWfStatus(updated.status)
      setRunParamsText(JSON.stringify(updated.definition?.params || {}, null, 2))
      setNotice({
        type: 'ok',
        text: targetStatus === 'active' ? `已发布上线（v${updated.version}）` : `草稿已保存（v${updated.version}）`,
      })
    } catch (err) {
      const msg =
        err instanceof ApiError && err.status === 409
          ? `工作流已被其他窗口更新（${err.message}），请刷新页面获取最新版本后再保存。`
          : err instanceof ApiError
            ? err.message
            : '保存失败'
      setNotice({ type: 'err', text: msg })
      // 若后端报错指出 steps[i]，自动定位并高亮对应节点
      const m = msg.match(/definition\.steps\[(\d+)\]/)
      if (m) {
        const idx = Number(m[1])
        if (nodes[idx]) {
          setErrorStepKey(nodes[idx].id)
          setSelectedId(nodes[idx].id)
        }
      }
    } finally {
      setSaving(false)
    }
  }

  const handleTriggerRun = async () => {
    if (!workflow) return
    try {
      const parsedParams = runParamsText.trim() ? (JSON.parse(runParamsText) as Record<string, unknown>) : {}
      const run = await api.createRun(workflow.id, {
        trigger_type: 'manual',
        params: parsedParams,
        expected_version: workflow.version,
      })
      setRunModalOpen(false)
      navigate(`/runs/${run.id}`)
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setRunModalOpen(false)
        setNotice({
          type: 'err',
          text: `工作流版本已变更（${err.message}），请刷新页面确认最新版本号后再触发。`,
        })
        return
      }
      setNotice({ type: 'err', text: err instanceof Error ? err.message : '触发运行失败' })
    }
  }

  if (loading) {
    return <div className="flex h-full items-center justify-center text-sm text-slate-500">正在加载工作流画布...</div>
  }

  return (
    <div className="flex h-full flex-col">
      {/* 顶部工具栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 bg-white px-4 py-2.5">
        <div className="flex items-center gap-3">
          <button
            type="button"
            onClick={() => navigate('/workflows')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-600 hover:bg-slate-50"
          >
            <ArrowLeft className="h-3.5 w-3.5" />
            返回
          </button>
          <input
            value={wfName}
            onChange={(e) => setWfName(e.target.value)}
            className="rounded-md border border-transparent px-2 py-1 text-sm font-bold text-slate-900 hover:border-slate-200 focus:border-indigo-500 focus:outline-none"
          />
          <StatusBadge status={wfStatus} />
          {workflow && <span className="font-mono text-xs text-slate-400">v{workflow.version}</span>}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={handleLoadAITemplate}
            className="inline-flex items-center gap-1 rounded-lg border border-purple-200 bg-purple-50 px-2.5 py-1.5 text-xs font-medium text-purple-700 hover:bg-purple-100"
          >
            <Sparkles className="h-3.5 w-3.5" />
            载入 AI 模板
          </button>
          <button
            type="button"
            onClick={() => handleAutoLayout('LR')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50"
          >
            <LayoutGrid className="h-3.5 w-3.5" />
            自动排版
          </button>
          <button
            type="button"
            onClick={() => setSettingsOpen(true)}
            className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50/70 px-2.5 py-1.5 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
          >
            <Server className="h-3.5 w-3.5" />
            {workerId ? `节点: ${workers.find((w) => w.id === workerId)?.name || `#${workerId}`}` : '未绑定执行节点'}
          </button>
          <button
            type="button"
            onClick={() => setSettingsOpen(true)}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50"
          >
            <Settings2 className="h-3.5 w-3.5" />
            全局配置
          </button>
          <button
            type="button"
            onClick={() => setJsonModalOpen(true)}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50"
          >
            <Code2 className="h-3.5 w-3.5" />
            JSON
          </button>
          <button
            type="button"
            disabled={saving}
            onClick={() => void handleSave('draft')}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-xs font-medium text-slate-800 hover:bg-slate-50 disabled:opacity-50"
          >
            <Save className="h-3.5 w-3.5" />
            保存草稿
          </button>
          <button
            type="button"
            disabled={saving}
            onClick={() => void handleSave('active')}
            className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
          >
            <CheckCircle2 className="h-3.5 w-3.5" />
            校验并发布
          </button>
          {wfStatus === 'active' && (
            <button
              type="button"
              onClick={() => setRunModalOpen(true)}
              className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-700"
            >
              <Play className="h-3.5 w-3.5" />
              触发运行
            </button>
          )}
        </div>
      </div>

      {notice && (
        <div
          className={`border-b px-4 py-2 text-xs font-medium ${
            notice.type === 'ok'
              ? 'border-emerald-200 bg-emerald-50 text-emerald-800'
              : 'border-rose-200 bg-rose-50 text-rose-700'
          }`}
        >
          {notice.text}
        </div>
      )}

      {/* 三栏主编辑区 */}
      <div className="flex min-h-0 flex-1">
        {/* 左侧拖拽节点库（自定义 Agent + 基础节点，均支持重复拖入） */}
        <aside className="flex w-64 shrink-0 flex-col overflow-y-auto border-r border-slate-200 bg-white p-3.5">
          <div className="mb-4">
            <div className="mb-2 flex items-center justify-between">
              <h2 className="text-xs font-bold uppercase tracking-wide text-teal-700">独立 CLI Agents</h2>
              <Link to="/agents" className="text-[11px] font-medium text-teal-700 hover:underline">
                管理
              </Link>
            </div>
            {customAgents.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-300 bg-slate-50 p-2.5 text-center text-[11px] text-slate-500">
                暂无 CLI Agent
                <div className="mt-1">
                  <Link to="/agents" className="font-medium text-teal-700 hover:underline">
                    前往 Agent 管理创建 →
                  </Link>
                </div>
              </div>
            ) : (
              <div className="space-y-2">
                {customAgents.map((a) => (
                  <div
                    key={a.key}
                    draggable
                    onDragStart={(e) => onDragStartAgent(e, a.key)}
                    onClick={() =>
                      addCustomAgentAtPosition(a, { x: 120 + nodes.length * 40, y: 100 + (nodes.length % 3) * 110 })
                    }
                    className="cursor-grab rounded-xl border border-teal-200 bg-teal-50/40 p-2.5 transition hover:border-teal-400 hover:bg-teal-50 active:cursor-grabbing"
                  >
                    <div className="flex items-center justify-between gap-1.5">
                      <div className="flex min-w-0 items-center gap-1.5">
                        <Bot className="h-3.5 w-3.5 shrink-0 text-teal-600" />
                        <span className="truncate text-xs font-semibold text-slate-900">{a.name}</span>
                      </div>
                      <span className="shrink-0 rounded bg-white px-1.5 py-0.5 font-mono text-[10px] text-teal-700">
                        {a.cli_type}
                      </span>
                    </div>
                    <div className="mt-1 truncate text-[10px] text-slate-500">
                      {a.pinned_worker_id ? `限定节点: ${a.pinned_worker_name || `#${a.pinned_worker_id}`}` : '跨节点复用'} · {a.skill_keys?.length || 0} Skills
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="mb-4 border-t border-slate-100 pt-3">
            <div className="mb-2 flex items-center justify-between">
              <h2 className="text-xs font-bold uppercase tracking-wide text-purple-700">平台 AI 小助手</h2>
              <Link to="/assistants" className="text-[11px] font-medium text-purple-700 hover:underline">
                管理
              </Link>
            </div>
            {assistants.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-300 bg-slate-50 p-2.5 text-center text-[11px] text-slate-500">
                暂无 AI 小助手
                <div className="mt-1">
                  <Link to="/assistants" className="font-medium text-purple-700 hover:underline">
                    前往 AI 小助手创建 →
                  </Link>
                </div>
              </div>
            ) : (
              <div className="space-y-2">
                {assistants.map((asst) => (
                  <div
                    key={asst.key}
                    draggable
                    onDragStart={(e) => onDragStartAssistant(e, asst.key)}
                    onClick={() =>
                      addAssistantAtPosition(asst, { x: 120 + nodes.length * 40, y: 120 + (nodes.length % 3) * 110 })
                    }
                    className="cursor-grab rounded-xl border border-purple-200 bg-purple-50/40 p-2.5 transition hover:border-purple-400 hover:bg-purple-50 active:cursor-grabbing"
                  >
                    <div className="flex items-center justify-between gap-1.5">
                      <div className="flex min-w-0 items-center gap-1.5">
                        <Sparkles className="h-3.5 w-3.5 shrink-0 text-purple-600" />
                        <span className="truncate text-xs font-semibold text-slate-900">{asst.name}</span>
                      </div>
                      <span className="shrink-0 rounded bg-white px-1.5 py-0.5 font-mono text-[10px] text-purple-700">
                        chat
                      </span>
                    </div>
                    <div className="mt-1 truncate font-mono text-[10px] text-slate-500">
                      {asst.provider}/{asst.model}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="mb-2 border-t border-slate-100 pt-3">
            <h2 className="text-xs font-bold uppercase tracking-wide text-slate-500">基础流程节点</h2>
            <p className="mt-0.5 text-[11px] text-slate-400">同类/同名节点与 Agent 均可重复拖入任意多次</p>
          </div>
          <div className="space-y-2">
            {PALETTE.map(({ type, icon: Icon }) => {
              const meta = STEP_TYPE_META[type]
              return (
                <div
                  key={type}
                  draggable
                  onDragStart={(e) => onDragStart(e, type)}
                  onClick={() => addNodeAtPosition(type, { x: 120 + nodes.length * 40, y: 120 + (nodes.length % 3) * 110 })}
                  className="cursor-grab rounded-xl border border-slate-200 bg-slate-50/80 p-2.5 transition hover:border-indigo-300 hover:bg-indigo-50/40 active:cursor-grabbing"
                >
                  <div className="flex items-center gap-2">
                    <Icon className="h-4 w-4 text-slate-700" />
                    <span className="text-xs font-semibold text-slate-900">{meta.label}</span>
                  </div>
                  <div className="mt-0.5 text-[11px] leading-snug text-slate-500">{meta.desc}</div>
                </div>
              )
            })}
          </div>
          <div className="mt-4 rounded-lg bg-slate-50 p-2.5 text-[11px] text-slate-500">
            提示：选中连线后按 <kbd className="rounded bg-white px-1 py-0.5 font-mono text-[10px] shadow-2xs">Backspace</kbd> 可删除；选中节点后可在右侧点击「复制」重复添加。
          </div>
        </aside>

        {/* 中间 React Flow 画布 */}
        <div ref={wrapperRef} className="relative min-w-0 flex-1 bg-slate-50" onDrop={onDrop} onDragOver={onDragOver}>
          <ReactFlow
            nodes={decoratedNodes}
            edges={edges}
            nodeTypes={nodeTypes}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onConnect={onConnect}
            onNodeClick={(_, n) => setSelectedId(n.id)}
            onPaneClick={() => setSelectedId(null)}
            fitView
            deleteKeyCode={['Backspace', 'Delete']}
          >
            <Background gap={18} color="#cbd5e1" />
            <Controls />
            <MiniMap zoomable pannable />
          </ReactFlow>
        </div>

        {/* 右侧节点属性抽屉 */}
        {selectedNode ? (
          <StepInspector
            node={selectedNode}
            allNodes={decoratedNodes}
            edges={edges}
            models={models}
            agents={customAgents}
            assistants={assistants}
            paramKeys={Object.keys(params)}
            warningText={warnings[selectedNode.id]}
            onUpdateStep={handleUpdateStep}
            onDuplicateNode={handleDuplicateNode}
            onDeleteNode={handleDeleteNode}
          />
        ) : (
          <aside className="flex w-72 shrink-0 flex-col items-center justify-center border-l border-slate-200 bg-white p-6 text-center text-xs text-slate-400">
            <p className="font-medium text-slate-500">未选中节点</p>
            <p className="mt-1">点击画布中的节点可编辑提示词、模型、输入输出与打回规则；或从左侧拖拽新节点至画布。</p>
          </aside>
        )}
      </div>

      {/* 全局配置弹窗 */}
      <GlobalSettingsModal
        key={settingsOpen ? 'open' : 'closed'}
        open={settingsOpen}
        workerId={workerId}
        workspacePath={workspacePath}
        workspaceMode={workspaceMode}
        workers={workers}
        workspace={workspace}
        models={models}
        params={params}
        outputs={topOutputs}
        onClose={() => setSettingsOpen(false)}
        onSave={(next) => {
          setWorkerId(next.workerId)
          setWorkspacePath(next.workspacePath)
          setWorkspaceMode(next.workspaceMode)
          setWorkspace(next.workspace)
          setModels(next.models)
          setParams(next.params)
          setTopOutputs(next.outputs)
        }}
      />

      {/* JSON 预览弹窗 */}
      {jsonModalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[80vh] w-full max-w-3xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-5 py-3.5">
              <h3 className="text-sm font-bold text-slate-900">实时生成的 Workflow IR JSON</h3>
              <button
                type="button"
                onClick={() => setJsonModalOpen(false)}
                className="rounded-lg border border-slate-200 px-3 py-1 text-xs text-slate-600"
              >
                关闭
              </button>
            </div>
            <pre className="flex-1 overflow-auto bg-slate-900 p-4 text-xs text-slate-100">
              {JSON.stringify(currentDefinition, null, 2)}
            </pre>
          </div>
        </div>
      )}

      {/* 触发运行弹窗 */}
      {runModalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="w-full max-w-md rounded-2xl bg-white p-6 shadow-xl">
            <h3 className="text-base font-bold text-slate-900">触发执行实例</h3>
            {workflow && (
              <div className="mt-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-[11px] text-amber-800">
                本次将按已发布版本 <span className="font-mono font-semibold">v{workflow.version}</span> 运行；若画布刚有修改，请先点击「发布上线」保存后再触发。
              </div>
            )}
            <p className="mt-2 text-xs text-slate-500">输入 JSON 格式运行参数（将覆盖 definition.params 同名默认值）</p>
            <textarea
              rows={6}
              value={runParamsText}
              onChange={(e) => setRunParamsText(e.target.value)}
              className="mt-3 w-full rounded-lg border border-slate-300 p-2.5 font-mono text-xs focus:border-indigo-500 focus:outline-none"
            />
            <div className="mt-4 flex justify-end gap-2">
              <button
                type="button"
                onClick={() => setRunModalOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-xs text-slate-600"
              >
                取消
              </button>
              <button
                type="button"
                onClick={() => void handleTriggerRun()}
                className="rounded-lg bg-emerald-600 px-4 py-2 text-xs font-medium text-white hover:bg-emerald-700"
              >
                立即触发
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

export function WorkflowEditorPage() {
  return (
    <ReactFlowProvider>
      <EditorCanvas />
    </ReactFlowProvider>
  )
}
