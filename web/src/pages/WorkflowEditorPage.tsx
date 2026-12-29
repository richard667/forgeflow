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
  FolderGit2,
  LayoutGrid,
  Play,
  Save,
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
import { TriggerRunModal } from '../components/TriggerRunModal'
import { WorkflowStepNode } from '../components/WorkflowStepNode'
import type { AgentDTO, ProjectDTO, StepDef, StepType, WorkflowDTO, WorkflowStatus } from '../types/workflow'
import {
  autoLayoutNodes,
  buildAIDevWorkflowTemplate,
  buildRetryEdges,
  cloneStepForDuplicate,
  createDefaultStep,
  createStepFromAgent,
  definitionToGraph,
  detectWorkflowWarnings,
  graphToDefinition,
  STEP_TYPE_META,
  wouldCreateCycle,
  type FlowNode,
} from '../utils/graph'

const nodeTypes = { workflowStep: WorkflowStepNode }

const PALETTE: Array<{ type: StepType; icon: typeof Bot }> = [
  { type: 'agent', icon: Bot },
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

  const [defaultProjectId, setDefaultProjectId] = useState<number | null>(null)
  const [params, setParams] = useState<Record<string, unknown>>({})
  const [topOutputs, setTopOutputs] = useState<Record<string, string>>({})
  const [customAgents, setCustomAgents] = useState<AgentDTO[]>([])
  const [projects, setProjects] = useState<ProjectDTO[]>([])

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

  useEffect(() => {
    if (!id) return
    let active = true
    setLoading(true)
    Promise.all([
      api.getWorkflow(Number(id)),
      api.listAllAgents().catch(() => ({ items: [], total: 0 })),
      api.listProjects().catch(() => ({ items: [], total: 0 })),
    ])
      .then(([wf, agentRes, projRes]) => {
        if (!active) return
        setCustomAgents(agentRes.items || [])
        setProjects(projRes.items || [])
        setWorkflow(wf)
        setWfName(wf.name)
        setWfDesc(wf.description || '')
        setWfStatus(wf.status)
        setDefaultProjectId(wf.default_project_id ?? null)
        setParams(wf.definition?.params || {})
        setTopOutputs(wf.definition?.outputs || {})
        const g = definitionToGraph(wf.definition)
        setNodes(g.nodes)
        setEdges(g.edges)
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

  const warnings = useMemo(() => detectWorkflowWarnings(nodes, edges, customAgents), [nodes, edges, customAgents])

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

  const syncRetryEdges = useCallback(
    (nextNodes: FlowNode[]) => {
      setEdges((eds) => [...eds.filter((e) => !e.data?.isRetryEdge), ...buildRetryEdges(nextNodes)])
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
      let step = createDefaultStep(type, idx, customAgents[0])
      while (existingKeys.has(step.key)) {
        idx++
        step = createDefaultStep(type, idx, customAgents[0])
      }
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
    [nodes, customAgents, setNodes],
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

  const handleDuplicateNode = useCallback(
    (sourceKey: string) => {
      const source = nodes.find((n) => n.id === sourceKey)
      if (!source) return
      const existingKeys = new Set(nodes.map((n) => n.id))
      const clonedStep = cloneStepForDuplicate(source.data.step, existingKeys)
      const newNode: FlowNode = {
        id: clonedStep.key,
        type: 'workflowStep',
        position: { x: source.position.x + 50, y: source.position.y + 115 },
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
      const type = e.dataTransfer.getData('application/forgeflow-step') as StepType
      if (!type || !STEP_TYPE_META[type]) return
      addNodeAtPosition(type, pos)
    },
    [screenToFlowPosition, addNodeAtPosition, customAgents, addCustomAgentAtPosition],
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
            .filter((e) => !e.data?.isRetryEdge)
            .map((e) => ({
              ...e,
              id: `${e.source === oldKey ? nextStep.key : e.source}->${e.target === oldKey ? nextStep.key : e.target}`,
              source: e.source === oldKey ? nextStep.key : e.source,
              target: e.target === oldKey ? nextStep.key : e.target,
            }))
            .concat(buildRetryEdges(nextNodes)),
        )
        setSelectedId(nextStep.key)
      } else {
        syncRetryEdges(nextNodes)
      }
      setErrorStepKey(null)
    },
    [nodes, setNodes, setEdges, syncRetryEdges],
  )

  const handleDeleteNode = useCallback(
    (key: string) => {
      const nextNodes = nodes.filter((n) => n.id !== key)
      setNodes(nextNodes)
      setEdges((eds) =>
        eds
          .filter((e) => !e.data?.isRetryEdge && e.source !== key && e.target !== key)
          .concat(buildRetryEdges(nextNodes)),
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
    const writableAgent = customAgents.find((a) => a.permission_mode !== 'readonly') || customAgents[0]
    const tpl = buildAIDevWorkflowTemplate(writableAgent?.key || '')
    setParams(structuredClone(tpl.params || {}))
    setTopOutputs(structuredClone(tpl.outputs || {}))
    const g = definitionToGraph(tpl)
    setNodes(g.nodes)
    setEdges(g.edges)
    setSelectedId(null)
    setNotice({
      type: 'ok',
      text: writableAgent
        ? `已载入 6 节点 AI 研发交付流模板（自动绑定 CLI Agent: ${writableAgent.name}）`
        : '已载入 6 节点 AI 研发交付流模板（请先创建并绑定一个 CLI Agent 后再发布）',
    })
    setTimeout(() => void fitView({ padding: 0.15 }), 50)
  }

  const currentDefinition = useMemo(
    () =>
      graphToDefinition(nodes, edges, {
        schema_version: 'v1',
        params,
        outputs: topOutputs,
      }),
    [nodes, edges, params, topOutputs],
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
        default_project_id: defaultProjectId,
        expected_version: workflow.version,
      })
      setWorkflow(updated)
      setWfStatus(updated.status)
      setDefaultProjectId(updated.default_project_id ?? null)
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

  if (loading) {
    return <div className="flex h-full items-center justify-center text-sm text-slate-500">正在加载工作流画布...</div>
  }

  const defaultProj = defaultProjectId ? projects.find((p) => p.id === defaultProjectId) : undefined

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
            <FolderGit2 className="h-3.5 w-3.5" />
            {defaultProj ? `默认项目: ${defaultProj.name}` : '未设默认项目'}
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
        {/* 左侧拖拽节点库（独立 CLI Agents + 3 种基础节点） */}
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
                      addCustomAgentAtPosition(a, {
                        x: 80 + (nodes.length % 3) * 280,
                        y: 80 + Math.floor(nodes.length / 3) * 145,
                      })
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
                      {a.permission_mode} · {a.pinned_worker_id ? a.pinned_worker_name || `#${a.pinned_worker_id}` : '跨节点复用'}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="mb-2 border-t border-slate-100 pt-3">
            <h2 className="text-xs font-bold uppercase tracking-wide text-slate-500">基础流程节点（3 类）</h2>
            <p className="mt-0.5 text-[11px] text-slate-400">写步骤保持线性；只读 Agent 可自由并行</p>
          </div>
          <div className="space-y-2">
            {PALETTE.map(({ type, icon: Icon }) => {
              const meta = STEP_TYPE_META[type]
              return (
                <div
                  key={type}
                  draggable
                  onDragStart={(e) => onDragStart(e, type)}
                  onClick={() =>
                    addNodeAtPosition(type, {
                      x: 80 + (nodes.length % 3) * 280,
                      y: 80 + Math.floor(nodes.length / 3) * 145,
                    })
                  }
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
            agents={customAgents}
            paramKeys={Object.keys(params)}
            warningText={warnings[selectedNode.id]}
            onUpdateStep={handleUpdateStep}
            onDuplicateNode={handleDuplicateNode}
            onDeleteNode={handleDeleteNode}
          />
        ) : (
          <aside className="flex w-72 shrink-0 flex-col items-center justify-center border-l border-slate-200 bg-white p-6 text-center text-xs text-slate-400">
            <p className="font-medium text-slate-500">未选中节点</p>
            <p className="mt-1">点击画布中的节点可编辑 CLI Agent、权限收紧、Glob 白名单、审批打回与输出；或从左侧拖拽新节点。</p>
          </aside>
        )}
      </div>

      {/* 全局配置弹窗 */}
      <GlobalSettingsModal
        key={settingsOpen ? 'open' : 'closed'}
        open={settingsOpen}
        defaultProjectId={defaultProjectId}
        projects={projects}
        params={params}
        outputs={topOutputs}
        onClose={() => setSettingsOpen(false)}
        onSave={(next) => {
          setDefaultProjectId(next.defaultProjectId)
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

      {/* Project-bound 触发运行弹窗 */}
      <TriggerRunModal
        open={runModalOpen}
        workflow={workflow}
        projects={projects}
        onClose={() => setRunModalOpen(false)}
        onTriggered={(runId) => {
          setRunModalOpen(false)
          navigate(`/runs/${runId}`)
        }}
      />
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
