import { Handle, Position, type NodeProps } from '@xyflow/react'
import { AlertTriangle, Bot, CheckSquare, GitCommitHorizontal, Terminal } from 'lucide-react'
import type { StepType } from '../types/workflow'
import { STEP_TYPE_META, type FlowNode } from '../utils/graph'
import { StatusBadge } from './StatusBadge'

function StepIcon({ type }: { type: StepType }) {
  switch (type) {
    case 'agent':
      return <Bot className="h-4 w-4 text-teal-600" />
    case 'command':
      return <Terminal className="h-4 w-4 text-amber-600" />
    case 'approval':
      return <CheckSquare className="h-4 w-4 text-rose-600" />
  }
}

export function WorkflowStepNode({ data, selected }: NodeProps<FlowNode>) {
  const { step, runStep, hasWarning, warningText, hasError } = data
  const meta = STEP_TYPE_META[step.type] || STEP_TYPE_META.command

  const borderClass = hasError
    ? 'border-rose-500 ring-2 ring-rose-200'
    : selected
      ? 'border-indigo-500 ring-2 ring-indigo-200'
      : hasWarning
        ? 'border-amber-500 ring-2 ring-amber-100'
        : meta.border

  const permMode = typeof step.with?.permission_mode === 'string' ? step.with.permission_mode : ''

  return (
    <div
      className={`w-[240px] rounded-xl border-2 bg-white px-3.5 py-2.5 shadow-sm transition ${borderClass}`}
      title={warningText || step.name}
    >
      <Handle type="target" position={Position.Left} className="!h-2.5 !w-2.5 !border-2 !border-white !bg-slate-400" />

      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5">
          <StepIcon type={step.type} />
          <span className={`rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide ${meta.badgeBg}`}>
            {step.type}
          </span>
          {step.type === 'agent' && permMode && (
            <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600">
              {permMode}
            </span>
          )}
        </div>
        {runStep ? (
          <StatusBadge status={runStep.status} />
        ) : hasWarning ? (
          <AlertTriangle className="h-4 w-4 shrink-0 text-amber-500" />
        ) : null}
      </div>

      <div className="mt-1.5 truncate text-sm font-semibold text-slate-900">{step.name || step.key}</div>

      {typeof step.with?.agent_ref === 'string' && step.with.agent_ref && (
        <div className="mt-1 truncate rounded bg-teal-50 px-1.5 py-0.5 font-mono text-[10px] font-medium text-teal-700">
          Agent: {step.with.agent_ref}
        </div>
      )}

      <div className="mt-1 flex items-center justify-between gap-1 text-[11px] text-slate-500">
        <span className="truncate font-mono">{step.key}</span>
        <div className="flex shrink-0 items-center gap-1.5 font-mono text-[10px] text-slate-400">
          {runStep?.commit_sha && (
            <span className="inline-flex items-center gap-0.5 rounded bg-emerald-50 px-1 py-0.5 text-emerald-700">
              <GitCommitHorizontal className="h-3 w-3" />
              {runStep.commit_sha.slice(0, 7)}
            </span>
          )}
          {runStep && (
            <span>
              r{runStep.revision}/a{runStep.attempt}
            </span>
          )}
        </div>
      </div>

      <Handle type="source" position={Position.Right} className="!h-2.5 !w-2.5 !border-2 !border-white !bg-indigo-500" />
    </div>
  )
}
