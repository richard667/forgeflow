import dagre from '@dagrejs/dagre'
import { MarkerType, type Edge, type Node } from '@xyflow/react'
import type {
  AgentDTO,
  ModelConfig,
  OnRejectConfig,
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

const NODE_WIDTH = 230
const NODE_HEIGHT = 86

export const STEP_TYPE_META: Record<
  StepType,
  { label: string; desc: string; badgeBg: string; border: string; accent: string }
> = {
  chat: {
    label: '需求对话 (chat)',
    desc: '多轮需求澄清与 Spec 双向定稿',
    badgeBg: 'bg-purple-100 text-purple-800',
    border: 'border-purple-400',
    accent: '#9333ea',
  },
  agent: {
    label: 'AI 智能体 (agent)',
    desc: '独立 Spec 评审 / 并行方案设计',
    badgeBg: 'bg-blue-100 text-blue-800',
    border: 'border-blue-400',
    accent: '#2563eb',
  },
  harness: {
    label: 'Coding Harness',
    desc: '外部 Claude / Codex 并行写代码与测试',
    badgeBg: 'bg-teal-100 text-teal-800',
    border: 'border-teal-400',
    accent: '#0d9488',
  },
  command: {
    label: '命令执行 (command)',
    desc: '构建 / 部署 / 自动化测试脚本',
    badgeBg: 'bg-amber-100 text-amber-800',
    border: 'border-amber-400',
    accent: '#d97706',
  },
  approval: {
    label: '人工审批 (approval)',
    desc: '人工门禁暂停与放行/拒绝',
    badgeBg: 'bg-rose-100 text-rose-800',
    border: 'border-rose-400',
    accent: '#e11d48',
  },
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
  const stepType: StepType = agent.role_type === 'chat' ? 'chat' : 'agent'
  if (stepType === 'chat') {
    const outFile = `artifacts/${key}.md`
    return {
      key,
      name: agent.name,
      type: 'chat',
      with: {
        agent_ref: agent.key,
        initial_prompt: '请描述本次需求目标与验收标准。',
        output_file: outFile,
      },
      outputs: { spec_path: { from: 'file', path: outFile } },
    }
  }
  if (agent.default_output_format === 'json') {
    return {
      key,
      name: agent.name,
      type: 'agent',
      with: {
        agent_ref: agent.key,
        input_files: [],
        output_format: 'json',
      },
      outputs: {
        approved: { from: 'json', path: '$.approved' },
        comments: { from: 'json', path: '$.comments' },
      },
    }
  }
  const outFile = `artifacts/${key}.md`
  return {
    key,
    name: agent.name,
    type: 'agent',
    with: {
      agent_ref: agent.key,
      input_files: [],
      output_format: 'text',
      output_file: outFile,
    },
    outputs: { doc_path: { from: 'file', path: outFile } },
  }
}

export function cloneStepForDuplicate(source: StepDef, existingKeys: Set<string>): StepDef {
  const cloned = structuredClone(source)
  const newKey = allocateUniqueStepKey(source.key, existingKeys)
  cloned.key = newKey
  delete cloned.depends_on

  // 避免重复节点默认产出文件路径或并行 harness write_paths 冲突
  if (cloned.with) {
    if (cloned.type === 'chat' || cloned.type === 'agent') {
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
    if (cloned.type === 'harness') {
      cloned.with.write_paths = [`${newKey}/`]
    }
  }
  return cloned
}

export function createDefaultStep(type: StepType, index: number, firstModelRef?: string): StepDef {
  const key = `${type}_${index}`
  switch (type) {
    case 'chat': {
      const outFile = index === 1 ? 'artifacts/spec.md' : `artifacts/${key}.md`
      return {
        key,
        name: '需求对话与 Spec 生成',
        type,
        with: {
          model_ref: firstModelRef || '',
          system_prompt: '你是需求与架构分析师，请通过多轮对话澄清需求并生成 Spec。',
          initial_prompt: '请描述本次需求目标与核心验收标准。',
          output_file: outFile,
        },
        outputs: { spec_path: { from: 'file', path: outFile } },
      }
    }
    case 'agent':
      return {
        key,
        name: 'AI 评审 / 方案设计',
        type,
        with: {
          model_ref: firstModelRef || '',
          system_prompt: '请基于输入文档输出详细方案或评审结论。',
          input_files: [],
          output_format: 'text',
          output_file: `artifacts/${key}.md`,
        },
        outputs: { doc_path: { from: 'file', path: `artifacts/${key}.md` } },
      }
    case 'harness':
      return {
        key,
        name: 'Harness 编码节点',
        type,
        timeout_sec: 900,
        retry: { limit: 1, interval_sec: 5 },
        with: {
          provider: 'claude',
          fallback: [{ provider: 'codex' }],
          model_ref: firstModelRef || '',
          input_files: [],
          write_paths: [`work_${index}/`],
          prompt: '严格依据 Spec 与开发方案实现代码。',
        },
        outputs: { changed_files: { from: 'builtin', path: 'changed_files' } },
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
        with: { message: '请确认上述阶段产出并审批放行。' },
      }
  }
}

export function autoLayoutNodes(nodes: FlowNode[], edges: Edge[], direction: 'LR' | 'TB' = 'LR'): FlowNode[] {
  const g = new dagre.graphlib.Graph()
  g.setDefaultEdgeLabel(() => ({}))
  g.setGraph({ rankdir: direction, ranksep: 85, nodesep: 45 })

  for (const n of nodes) {
    g.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT })
  }
  for (const e of edges) {
    if (e.data?.isRejectEdge) continue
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

export function buildRejectEdges(nodes: FlowNode[]): Edge[] {
  const keySet = new Set(nodes.map((n) => n.id))
  const rejectEdges: Edge[] = []
  for (const n of nodes) {
    const st = n.data.step
    if (st.type !== 'agent' || !st.with) continue
    const onReject = st.with.on_reject as OnRejectConfig | undefined
    if (onReject?.target_step_key && keySet.has(onReject.target_step_key)) {
      rejectEdges.push({
        id: `reject:${st.key}->${onReject.target_step_key}`,
        source: st.key,
        target: onReject.target_step_key,
        type: 'smoothstep',
        animated: true,
        label: `打回续聊 (max ${onReject.max_revisions || 3})`,
        style: { stroke: '#f97316', strokeDasharray: '6 4', strokeWidth: 2 },
        labelStyle: { fill: '#c2410c', fontSize: 11, fontWeight: 600 },
        labelBgStyle: { fill: '#fff7ed', fillOpacity: 0.95 },
        markerEnd: { type: MarkerType.ArrowClosed, color: '#f97316' },
        data: { isRejectEdge: true },
        selectable: false,
      })
    }
  }
  return rejectEdges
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
      position: pos || { x: idx * 280, y: 120 },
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
    edges: [...edges, ...buildRejectEdges(layoutedNodes)],
  }
}

export function graphToDefinition(
  nodes: FlowNode[],
  edges: Edge[],
  meta: {
    schema_version?: string
    workspace?: string
    params?: Record<string, unknown>
    models?: Record<string, ModelConfig>
    outputs?: Record<string, string>
  },
): WorkflowDefinition {
  const depsByTarget: Record<string, string[]> = {}
  for (const e of edges) {
    if (e.data?.isRejectEdge) continue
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
  if (meta.workspace?.trim()) def.workspace = meta.workspace.trim()
  if (meta.params && Object.keys(meta.params).length > 0) def.params = meta.params
  if (meta.models && Object.keys(meta.models).length > 0) def.models = meta.models
  if (meta.outputs && Object.keys(meta.outputs).length > 0) def.outputs = meta.outputs
  return def
}

// 实时检测添加 source -> target 是否成环
export function wouldCreateCycle(edges: Edge[], source: string, target: string): boolean {
  if (source === target) return true
  const adj: Record<string, string[]> = {}
  for (const e of edges) {
    if (e.data?.isRejectEdge) continue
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
    if (e.data?.isRejectEdge) continue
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

function normalizePathPrefix(p: string): string {
  return p.trim().replace(/\/+$/, '')
}

function pathsOverlap(a: string, b: string): boolean {
  const na = normalizePathPrefix(a)
  const nb = normalizePathPrefix(b)
  if (!na || !nb || na === nb) return true
  return `${na}/`.startsWith(`${nb}/`) || `${nb}/`.startsWith(`${na}/`)
}

export function detectParallelHarnessWarnings(nodes: FlowNode[], edges: Edge[]): Record<string, string> {
  const warnings: Record<string, string> = {}
  const ancestors = getAncestorsMap(nodes, edges)
  const harnesses = nodes.filter((n) => n.data.step.type === 'harness')
  for (let i = 0; i < harnesses.length; i++) {
    for (let j = i + 1; j < harnesses.length; j++) {
      const a = harnesses[i]
      const b = harnesses[j]
      if (ancestors[a.id]?.has(b.id) || ancestors[b.id]?.has(a.id)) continue
      const wpA = (a.data.step.with?.write_paths as string[] | undefined) || []
      const wpB = (b.data.step.with?.write_paths as string[] | undefined) || []
      if (wpA.length === 0 || wpB.length === 0) {
        const msg = `与并行节点 ${b.id} 必须各自声明互不重叠的 write_paths`
        warnings[a.id] = msg
        warnings[b.id] = `与并行节点 ${a.id} 必须各自声明互不重叠的 write_paths`
        continue
      }
      for (const pa of wpA) {
        for (const pb of wpB) {
          if (pathsOverlap(pa, pb)) {
            warnings[a.id] = `write_paths "${pa}" 与并行节点 ${b.id} 的 "${pb}" 重叠`
            warnings[b.id] = `write_paths "${pb}" 与并行节点 ${a.id} 的 "${pa}" 重叠`
          }
        }
      }
    }
  }
  return warnings
}

export const AI_DEV_WORKFLOW_TEMPLATE: WorkflowDefinition = {
  schema_version: 'v1',
  params: {
    service_name: 'demo-service',
    deploy_env: 'staging',
  },
  models: {
    analyst_llm: {
      provider: 'anthropic',
      model: 'claude-sonnet-4-20250514',
      api_key_env: 'ANTHROPIC_API_KEY',
      temperature: 0.3,
    },
    hf_coder: {
      provider: 'huggingface',
      model: 'Qwen/Qwen2.5-Coder-32B-Instruct',
      base_url: 'https://router.huggingface.co/v1',
      api_key_env: 'HF_TOKEN',
      temperature: 0.2,
      max_tokens: 8192,
    },
  },
  steps: [
    {
      key: 'clarify_spec',
      name: '需求对话与 Spec 生成',
      type: 'chat',
      with: {
        model_ref: 'analyst_llm',
        system_prompt:
          '你是需求与架构分析师。通过多轮对话向用户澄清功能范围、接口契约、异常场景与验收标准；信息齐备时提出定稿建议并输出 Markdown Spec 草案。',
        initial_prompt: '请描述你想为 ${params.service_name} 实现的新需求。',
        output_file: 'artifacts/spec.md',
      },
      outputs: { spec_path: { from: 'file', path: 'artifacts/spec.md' } },
    },
    {
      key: 'review_spec',
      name: 'Spec 评审',
      type: 'agent',
      depends_on: ['clarify_spec'],
      with: {
        model_ref: 'analyst_llm',
        system_prompt:
          '你是 Spec Reviewer，严格检查完整性、可测试性与边界条件，返回 JSON：{"approved": true/false, "comments": "..."}。',
        input_files: ['${steps.clarify_spec.outputs.spec_path}'],
        output_format: 'json',
        on_reject: { target_step_key: 'clarify_spec', max_revisions: 3 },
      },
      outputs: {
        approved: { from: 'json', path: '$.approved' },
        comments: { from: 'json', path: '$.comments' },
      },
    },
    {
      key: 'write_dev_plan',
      name: '编写开发方案',
      type: 'agent',
      depends_on: ['review_spec'],
      with: {
        model_ref: 'analyst_llm',
        system_prompt: '你是后端架构师，基于已通过评审的 Spec 编写详细模块与接口开发方案。',
        input_files: ['${steps.clarify_spec.outputs.spec_path}'],
        output_file: 'artifacts/dev_plan.md',
      },
      outputs: { plan_path: { from: 'file', path: 'artifacts/dev_plan.md' } },
    },
    {
      key: 'write_test_plan',
      name: '编写测试方案',
      type: 'agent',
      depends_on: ['review_spec'],
      with: {
        model_ref: 'analyst_llm',
        system_prompt: '你是 QA 架构师，基于已通过评审的 Spec 编写黑盒契约测试用例与验收方案。',
        input_files: ['${steps.clarify_spec.outputs.spec_path}'],
        output_file: 'artifacts/test_plan.md',
      },
      outputs: { plan_path: { from: 'file', path: 'artifacts/test_plan.md' } },
    },
    {
      key: 'implement_code',
      name: 'Harness 编写业务代码',
      type: 'harness',
      depends_on: ['write_dev_plan'],
      timeout_sec: 900,
      retry: { limit: 1, interval_sec: 5 },
      with: {
        provider: 'claude',
        fallback: [{ provider: 'codex' }, { provider: 'opencode' }],
        model_ref: 'hf_coder',
        input_files: [
          '${steps.clarify_spec.outputs.spec_path}',
          '${steps.write_dev_plan.outputs.plan_path}',
        ],
        write_paths: ['cmd/', 'handler/', 'service/', 'dal/'],
        prompt: '严格依据 Spec 与开发方案实现业务代码并确保本地编译通过。',
      },
      outputs: { changed_files: { from: 'builtin', path: 'changed_files' } },
    },
    {
      key: 'implement_tests',
      name: 'Harness 编写测试代码',
      type: 'harness',
      depends_on: ['write_test_plan'],
      timeout_sec: 900,
      retry: { limit: 1, interval_sec: 5 },
      with: {
        provider: 'claude',
        fallback: [{ provider: 'codex' }, { provider: 'opencode' }],
        model_ref: 'hf_coder',
        input_files: [
          '${steps.clarify_spec.outputs.spec_path}',
          '${steps.write_test_plan.outputs.plan_path}',
        ],
        write_paths: ['conformance/', 'tests/'],
        prompt: '严格依据 Spec 与测试方案编写自动化测试用例与静态 testdata。',
      },
      outputs: { test_files: { from: 'builtin', path: 'changed_files' } },
    },
    {
      key: 'deploy_and_test',
      name: '部署并执行自动化测试',
      type: 'command',
      depends_on: ['implement_code', 'implement_tests'],
      timeout_sec: 600,
      with: {
        env: { DEPLOY_ENV: '${params.deploy_env}' },
        cmd: './scripts/deploy.sh "$DEPLOY_ENV" && ./scripts/run_tests.sh --report artifacts/test_report.json',
      },
      outputs: { report_path: { from: 'file', path: 'artifacts/test_report.json' } },
    },
  ],
  outputs: {
    spec: '${steps.clarify_spec.outputs.spec_path}',
    dev_plan: '${steps.write_dev_plan.outputs.plan_path}',
    test_plan: '${steps.write_test_plan.outputs.plan_path}',
    test_report: '${steps.deploy_and_test.outputs.report_path}',
  },
}
