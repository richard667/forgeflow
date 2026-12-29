import dagre from '@dagrejs/dagre'
import { MarkerType, type Edge, type Node } from '@xyflow/react'
import type {
  AgentDTO,
  AgentPermissionMode,
  OnRejectRetryConfig,
  StepDef,
  StepRunDetail,
  StepType,
  WorkflowDefinition,
} from '../types/workflow'

export interface FlowNodeData extends Record<string, unknown> {
  step: StepDef
  runStep?: StepRunDetail
  hasWarning?: boolean
  warningText?: string
  hasError?: boolean
}

export type FlowNode = Node<FlowNodeData, 'workflowStep'>

const NODE_WIDTH = 240
const NODE_HEIGHT = 96

export const STEP_TYPE_META: Record<
  StepType,
  { label: string; desc: string; badgeBg: string; border: string; accent: string }
> = {
  agent: {
    label: 'CLI Agent (agent)',
    desc: '调度 Claude / Codex / OpenCode / Gemini 执行评审、方案与编码',
    badgeBg: 'bg-teal-100 text-teal-800',
    border: 'border-teal-400',
    accent: '#0d9488',
  },
  command: {
    label: '命令执行 (command)',
    desc: '在目标项目工作区执行构建、单测、校验或部署命令',
    badgeBg: 'bg-amber-100 text-amber-800',
    border: 'border-amber-400',
    accent: '#d97706',
  },
  approval: {
    label: '人工审批 (approval)',
    desc: '人工门禁暂停，支持查看 Diff/文件并放行、拒绝或打回重跑',
    badgeBg: 'bg-rose-100 text-rose-800',
    border: 'border-rose-400',
    accent: '#e11d48',
  },
}

const PERMISSION_RANK: Record<AgentPermissionMode, number> = {
  readonly: 0,
  write_paths: 1,
  full_auto: 2,
}

export function permissionRank(mode?: string): number {
  if (mode === 'readonly' || mode === 'write_paths' || mode === 'full_auto') {
    return PERMISSION_RANK[mode]
  }
  return -1
}

export function allocateUniqueStepKey(base: string, existingKeys: Set<string>): string {
  const sanitized = base.replace(/[^A-Za-z0-9_-]/g, '_') || 'step'
  if (!existingKeys.has(sanitized)) return sanitized
  const stripped = sanitized.replace(/_\d+$/, '')
  let n = 2
  while (existingKeys.has(`${stripped}_${n}`)) {
    n++
  }
  return `${stripped}_${n}`
}

export function createStepFromAgent(agent: AgentDTO, existingKeys: Set<string>): StepDef {
  const key = allocateUniqueStepKey(agent.key.replace(/-/g, '_'), existingKeys)
  const isReadonly = agent.permission_mode === 'readonly'
  const outFile = `artifacts/${key}.md`
  if (isReadonly) {
    return {
      key,
      name: agent.name,
      type: 'agent',
      with: {
        agent_ref: agent.key,
        permission_mode: 'readonly',
        prompt: '请依据工作区代码、Spec 与已绑定的 Skills/AGENTS.md 输出分析结果。',
        input_files: [],
        output_format: 'text',
        output_file: outFile,
      },
      outputs: { doc_path: { from: 'file', path: outFile } },
    }
  }
  return {
    key,
    name: agent.name,
    type: 'agent',
    timeout_sec: 900,
    with: {
      agent_ref: agent.key,
      permission_mode: agent.permission_mode === 'write_paths' ? 'write_paths' : undefined,
      write_paths: agent.permission_mode === 'write_paths' ? ['src/**'] : undefined,
      prompt: '请依据仓库 Spec 与上游方案完成代码变更并确保测试通过。',
      input_files: [],
      output_format: 'text',
    },
    outputs: { changed_files: { from: 'builtin', path: 'changed_files' } },
  }
}

export function cloneStepForDuplicate(source: StepDef, existingKeys: Set<string>): StepDef {
  const cloned = structuredClone(source)
  const newKey = allocateUniqueStepKey(source.key, existingKeys)
  cloned.key = newKey
  delete cloned.depends_on

  if (cloned.with && cloned.type === 'agent') {
    const oldOut = cloned.with.output_file
    if (typeof oldOut === 'string' && oldOut.startsWith('artifacts/')) {
      const nextOut = `artifacts/${newKey}.md`
      cloned.with.output_file = nextOut
      if (cloned.outputs) {
        for (const [k, spec] of Object.entries(cloned.outputs)) {
          if (spec.from === 'file' && spec.path === oldOut) {
            cloned.outputs[k] = { ...spec, path: nextOut }
          }
        }
      }
    }
  }
  return cloned
}

export function createDefaultStep(type: StepType, index: number, defaultAgent?: AgentDTO): StepDef {
  const key = `${type}_${index}`
  switch (type) {
    case 'agent': {
      const outFile = `artifacts/${key}.md`
      return {
        key,
        name: defaultAgent ? defaultAgent.name : 'CLI Agent 步骤',
        type,
        timeout_sec: 600,
        with: {
          agent_ref: defaultAgent?.key || '',
          permission_mode: 'readonly',
          prompt: '请基于 ${run.spec_path} 与项目代码执行分析或实现任务。',
          input_files: [],
          output_format: 'text',
          output_file: outFile,
        },
        outputs: { doc_path: { from: 'file', path: outFile } },
      }
    }
    case 'command':
      return {
        key,
        name: '命令执行',
        type,
        timeout_sec: 300,
        with: {
          cmd: 'echo "hello forgeflow"',
          env: {},
        },
        outputs: {},
      }
    case 'approval':
      return {
        key,
        name: '人工审批门禁',
        type,
        with: {
          message: '请审阅阶段产物与 Git Diff 后决定放行、拒绝或打回重跑。',
          show_git_diff: true,
          review_files: [],
        },
      }
  }
}

export function autoLayoutNodes(nodes: FlowNode[], edges: Edge[], direction: 'LR' | 'TB' = 'LR'): FlowNode[] {
  const g = new dagre.graphlib.Graph()
  g.setDefaultEdgeLabel(() => ({}))
  g.setGraph({ rankdir: direction, ranksep: 90, nodesep: 50 })

  for (const n of nodes) {
    g.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT })
  }
  for (const e of edges) {
    if (e.data?.isRetryEdge) continue
    g.setEdge(e.source, e.target)
  }
  dagre.layout(g)

  return nodes.map((n) => {
    const pos = g.node(n.id)
    if (!pos) return n
    return {
      ...n,
      position: {
        x: Math.round(pos.x - NODE_WIDTH / 2),
        y: Math.round(pos.y - NODE_HEIGHT / 2),
      },
    }
  })
}

export function buildRetryEdges(nodes: FlowNode[]): Edge[] {
  const keySet = new Set(nodes.map((n) => n.id))
  const retryEdges: Edge[] = []
  for (const n of nodes) {
    const st = n.data.step
    if (st.type !== 'approval' || !st.with) continue
    const cfg = st.with.on_reject_retry as OnRejectRetryConfig | undefined
    if (cfg?.target_step_key && keySet.has(cfg.target_step_key)) {
      retryEdges.push({
        id: `retry:${st.key}->${cfg.target_step_key}`,
        source: st.key,
        target: cfg.target_step_key,
        type: 'smoothstep',
        animated: true,
        label: `打回重跑 (max ${cfg.max_retries || 3})`,
        style: { stroke: '#f97316', strokeDasharray: '6 4', strokeWidth: 2 },
        labelStyle: { fill: '#c2410c', fontSize: 11, fontWeight: 600 },
        labelBgStyle: { fill: '#fff7ed', fillOpacity: 0.95 },
        markerEnd: { type: MarkerType.ArrowClosed, color: '#f97316' },
        data: { isRetryEdge: true },
        selectable: false,
      })
    }
  }
  return retryEdges
}

export function definitionToGraph(
  def: WorkflowDefinition | undefined,
  runStepMap?: Record<string, StepRunDetail>,
): { nodes: FlowNode[]; edges: Edge[] } {
  const steps = def?.steps || []
  const savedPositions = def?.ui_layout?.nodes || {}
  let hasSavedLayout = steps.length > 0

  const nodes: FlowNode[] = steps.map((step, idx) => {
    const pos = savedPositions[step.key]
    if (!pos) hasSavedLayout = false
    return {
      id: step.key,
      type: 'workflowStep',
      position: pos || { x: idx * 290, y: 120 },
      data: {
        step: structuredClone(step),
        runStep: runStepMap?.[step.key],
      },
    }
  })

  const edges: Edge[] = []
  const keySet = new Set(steps.map((s) => s.key))
  for (const step of steps) {
    for (const dep of step.depends_on || []) {
      if (!keySet.has(dep)) continue
      edges.push({
        id: `${dep}->${step.key}`,
        source: dep,
        target: step.key,
        type: 'smoothstep',
        markerEnd: { type: MarkerType.ArrowClosed, color: '#64748b' },
        style: { stroke: '#64748b', strokeWidth: 1.8 },
      })
    }
  }

  const layoutedNodes = hasSavedLayout ? nodes : autoLayoutNodes(nodes, edges, 'LR')
  return {
    nodes: layoutedNodes,
    edges: [...edges, ...buildRetryEdges(layoutedNodes)],
  }
}

export function graphToDefinition(
  nodes: FlowNode[],
  edges: Edge[],
  meta: {
    schema_version?: string
    params?: Record<string, unknown>
    outputs?: Record<string, string>
  },
): WorkflowDefinition {
  const depsByTarget: Record<string, string[]> = {}
  for (const e of edges) {
    if (e.data?.isRetryEdge) continue
    if (!depsByTarget[e.target]) depsByTarget[e.target] = []
    if (!depsByTarget[e.target].includes(e.source)) {
      depsByTarget[e.target].push(e.source)
    }
  }

  const uiNodes: Record<string, { x: number; y: number }> = {}
  const steps: StepDef[] = nodes.map((n) => {
    uiNodes[n.id] = { x: Math.round(n.position.x), y: Math.round(n.position.y) }
    const cloned = structuredClone(n.data.step)
    cloned.key = n.id
    const deps = depsByTarget[n.id] || []
    if (deps.length > 0) {
      cloned.depends_on = deps
    } else {
      delete cloned.depends_on
    }
    return cloned
  })

  const def: WorkflowDefinition = {
    schema_version: meta.schema_version || 'v1',
    steps,
    ui_layout: { nodes: uiNodes },
  }
  if (meta.params && Object.keys(meta.params).length > 0) def.params = meta.params
  if (meta.outputs && Object.keys(meta.outputs).length > 0) def.outputs = meta.outputs
  return def
}

// 实时检测添加 source -> target 是否成环
export function wouldCreateCycle(edges: Edge[], source: string, target: string): boolean {
  if (source === target) return true
  const adj: Record<string, string[]> = {}
  for (const e of edges) {
    if (e.data?.isRetryEdge) continue
    if (!adj[e.source]) adj[e.source] = []
    adj[e.source].push(e.target)
  }
  if (!adj[source]) adj[source] = []
  adj[source].push(target)

  const visited = new Set<string>()
  const stack = [target]
  while (stack.length > 0) {
    const cur = stack.pop()!
    if (cur === source) return true
    if (visited.has(cur)) continue
    visited.add(cur)
    for (const nxt of adj[cur] || []) {
      stack.push(nxt)
    }
  }
  return false
}

export function getAncestorsMap(nodes: FlowNode[], edges: Edge[]): Record<string, Set<string>> {
  const parents: Record<string, string[]> = {}
  for (const n of nodes) parents[n.id] = []
  for (const e of edges) {
    if (e.data?.isRetryEdge) continue
    if (!parents[e.target]) parents[e.target] = []
    parents[e.target].push(e.source)
  }
  const cache: Record<string, Set<string>> = {}
  const dfs = (id: string, visiting = new Set<string>()): Set<string> => {
    if (cache[id]) return cache[id]
    const res = new Set<string>()
    if (visiting.has(id)) return res
    visiting.add(id)
    for (const p of parents[id] || []) {
      res.add(p)
      for (const grand of dfs(p, visiting)) res.add(grand)
    }
    visiting.delete(id)
    cache[id] = res
    return res
  }
  for (const n of nodes) dfs(n.id)
  return cache
}

export function resolveEffectivePermissionMode(step: StepDef, agentsByKey: Map<string, AgentDTO>): AgentPermissionMode | null {
  if (step.type !== 'agent') return null
  const override = typeof step.with?.permission_mode === 'string' ? step.with.permission_mode : ''
  const agentRef = typeof step.with?.agent_ref === 'string' ? step.with.agent_ref : ''
  const base = agentsByKey.get(agentRef)?.permission_mode
  const eff = (override || base || 'write_paths') as AgentPermissionMode
  return eff
}

// 实时校验单 Run 写线性约束、权限单调收紧与并行 readonly output_file 唯一性（RFC 003 / Spec 002 B1 / Spec 003 B1）
export function detectWorkflowWarnings(
  nodes: FlowNode[],
  edges: Edge[],
  agents: AgentDTO[],
): Record<string, string> {
  const warnings: Record<string, string> = {}
  const agentsByKey = new Map(agents.map((a) => [a.key, a]))
  const ancestors = getAncestorsMap(nodes, edges)

  for (const n of nodes) {
    const st = n.data.step
    if (st.type === 'agent') {
      const ref = String(st.with?.agent_ref || '').trim()
      if (!ref) {
        warnings[n.id] = 'agent 节点必须绑定独立 CLI Agent (agent_ref)'
        continue
      }
      const ag = agentsByKey.get(ref)
      const override = String(st.with?.permission_mode || '').trim()
      if (ag && override && permissionRank(override) > permissionRank(ag.permission_mode)) {
        warnings[n.id] = `step.with.permission_mode (${override}) 不可放宽超过 Agent 默认权限 (${ag.permission_mode})`
        continue
      }
      const eff = resolveEffectivePermissionMode(st, agentsByKey)
      const wp = (st.with?.write_paths as string[] | undefined) || []
      if (eff === 'write_paths' && wp.length === 0) {
        warnings[n.id] = 'write_paths 权限模式下必须声明至少一条正向 Glob 规则'
      }
    }
  }

  for (let i = 0; i < nodes.length; i++) {
    for (let j = i + 1; j < nodes.length; j++) {
      const a = nodes[i]
      const b = nodes[j]
      if (ancestors[a.id]?.has(b.id) || ancestors[b.id]?.has(a.id)) continue

      const aStep = a.data.step
      const bStep = b.data.step
      const aWritable =
        aStep.type === 'command' ||
        (aStep.type === 'agent' && resolveEffectivePermissionMode(aStep, agentsByKey) !== 'readonly')
      const bWritable =
        bStep.type === 'command' ||
        (bStep.type === 'agent' && resolveEffectivePermissionMode(bStep, agentsByKey) !== 'readonly')

      if (aWritable || bWritable) {
        if (!warnings[a.id]) warnings[a.id] = `写节点 (${aWritable ? a.id : b.id}) 不可与 ${b.id} 并行，请补充依赖连线保持串行`
        if (!warnings[b.id]) warnings[b.id] = `写节点 (${bWritable ? b.id : a.id}) 不可与 ${a.id} 并行，请补充依赖连线保持串行`
        continue
      }

      if (aStep.type === 'agent' && bStep.type === 'agent') {
        const outA = String(aStep.with?.output_file || '').trim()
        const outB = String(bStep.with?.output_file || '').trim()
        if (outA && outB && outA === outB) {
          if (!warnings[a.id]) warnings[a.id] = `与并行 readonly 节点 ${b.id} 的 output_file (${outA}) 冲突`
          if (!warnings[b.id]) warnings[b.id] = `与并行 readonly 节点 ${a.id} 的 output_file (${outB}) 冲突`
        }
      }
    }
  }

  return warnings
}

export function buildAIDevWorkflowTemplate(defaultAgentKey = ''): WorkflowDefinition {
  return {
    schema_version: 'v1',
    params: {
      test_cmd: 'go test ./...',
    },
    steps: [
      {
        key: 'write_dev_plan',
        name: '并行编写开发方案',
        type: 'agent',
        timeout_sec: 600,
        with: {
          agent_ref: defaultAgentKey,
          permission_mode: 'readonly',
          input_files: ['${run.spec_path}'],
          output_file: 'artifacts/dev_plan.md',
          prompt: '读取 ${run.spec_path} 与当前代码库，在只读模式下编写详细模块与接口开发方案。',
        },
        outputs: { plan_path: { from: 'file', path: 'artifacts/dev_plan.md' } },
      },
      {
        key: 'write_test_plan',
        name: '并行编写测试方案',
        type: 'agent',
        timeout_sec: 600,
        with: {
          agent_ref: defaultAgentKey,
          permission_mode: 'readonly',
          input_files: ['${run.spec_path}'],
          output_file: 'artifacts/test_plan.md',
          prompt: '读取 ${run.spec_path} 与当前代码库，在只读模式下编写黑盒契约测试与边界验收方案。',
        },
        outputs: { plan_path: { from: 'file', path: 'artifacts/test_plan.md' } },
      },
      {
        key: 'approve_plans',
        name: '人工审批开发与测试方案',
        type: 'approval',
        depends_on: ['write_dev_plan', 'write_test_plan'],
        with: {
          message: '请审阅 dev_plan.md 与 test_plan.md，确认方案可行后放行编码，或填写修改意见打回重跑。',
          show_git_diff: false,
          review_files: ['artifacts/dev_plan.md', 'artifacts/test_plan.md'],
          on_reject_retry: {
            target_step_key: 'write_dev_plan',
            max_retries: 3,
          },
        },
      },
      {
        key: 'implement_code',
        name: '线性编写业务代码',
        type: 'agent',
        depends_on: ['approve_plans'],
        timeout_sec: 900,
        with: {
          agent_ref: defaultAgentKey,
          permission_mode: 'write_paths',
          write_paths: ['cmd/**', 'handler/**', 'service/**', 'dal/**', '!**/*_test.go'],
          fallback_cli_types: ['codex'],
          input_files: ['${run.spec_path}', '${steps.write_dev_plan.outputs.plan_path}'],
          prompt: '严格依据 Spec 与开发方案实现业务代码，完成后确保编译通过。',
        },
        outputs: { changed_files: { from: 'builtin', path: 'changed_files' } },
      },
      {
        key: 'implement_tests',
        name: '线性编写自动化测试',
        type: 'agent',
        depends_on: ['implement_code'],
        timeout_sec: 900,
        with: {
          agent_ref: defaultAgentKey,
          permission_mode: 'write_paths',
          write_paths: ['conformance/**', '**/*_test.go'],
          fallback_cli_types: ['codex'],
          input_files: ['${run.spec_path}', '${steps.write_test_plan.outputs.plan_path}'],
          prompt: '严格依据 Spec 与测试方案编写自动化测试与静态夹具。',
        },
        outputs: { test_files: { from: 'builtin', path: 'changed_files' } },
      },
      {
        key: 'verify_and_test',
        name: '执行构建与自动化测试',
        type: 'command',
        depends_on: ['implement_tests'],
        timeout_sec: 600,
        with: {
          cmd: '${params.test_cmd}',
        },
        outputs: {},
      },
    ],
    outputs: {
      dev_plan: '${steps.write_dev_plan.outputs.plan_path}',
      test_plan: '${steps.write_test_plan.outputs.plan_path}',
    },
  }
}

export const AI_DEV_WORKFLOW_TEMPLATE: WorkflowDefinition = buildAIDevWorkflowTemplate('')
