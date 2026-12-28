export type WorkflowStatus = 'draft' | 'active' | 'archived'
export type StepType = 'chat' | 'agent' | 'harness' | 'command' | 'approval'
export type ModelProvider = 'openai_compatible' | 'anthropic' | 'huggingface'
export type HarnessProvider = 'claude' | 'codex' | 'opencode'
export type AgentRoleType = 'agent' | 'chat' | 'both'

export interface AgentDTO {
  id: number
  key: string
  name: string
  description: string
  role_type: AgentRoleType
  provider: ModelProvider
  model: string
  base_url?: string
  api_key_env?: string
  temperature?: number
  max_tokens?: number
  system_prompt: string
  default_output_format: 'text' | 'json'
  created_by: string
  created_at: string
  updated_at: string
}

export interface AgentUpsertPayload {
  key?: string
  name: string
  description: string
  role_type: AgentRoleType
  provider: ModelProvider
  model: string
  base_url?: string
  api_key_env?: string
  temperature?: number
  max_tokens?: number
  system_prompt: string
  default_output_format: 'text' | 'json'
}

export interface ModelConfig {
  provider: ModelProvider
  model: string
  base_url?: string
  api_key_env?: string
  temperature?: number
  max_tokens?: number
}

export interface RetryPolicy {
  limit: number
  interval_sec: number
}

export interface OutputSpec {
  from: 'file' | 'json' | 'builtin'
  path: string
}

export interface OnRejectConfig {
  target_step_key: string
  max_revisions?: number
}

export interface HarnessFallback {
  provider: HarnessProvider
  model_ref?: string
}

export interface StepDef {
  key: string
  name: string
  type: StepType
  depends_on?: string[]
  timeout_sec?: number
  retry?: RetryPolicy
  outputs?: Record<string, OutputSpec>
  with?: Record<string, unknown>
}

export interface UILayout {
  nodes: Record<string, { x: number; y: number }>
}

export interface WorkflowDefinition {
  schema_version?: string
  workspace?: string
  params?: Record<string, unknown>
  models?: Record<string, ModelConfig>
  steps: StepDef[]
  outputs?: Record<string, string>
  ui_layout?: UILayout
}

export interface WorkflowDTO {
  id: number
  key: string
  name: string
  description: string
  status: WorkflowStatus
  definition: WorkflowDefinition
  version: number
  created_by: string
  created_at: string
  updated_at: string
}

export interface RunSummary {
  id: number
  workflow_id: number
  workflow_key: string
  workflow_name: string
  workflow_version: number
  status: string
  trigger_type: string
  triggered_by: string
  error_message?: string
  started_at?: string
  finished_at?: string
  created_at: string
}

export interface StepRunDetail {
  step_key: string
  type: StepType
  status: string
  revision: number
  attempt: number
  exit_code?: number
  outputs: Record<string, unknown>
  error_message?: string
  started_at?: string
  finished_at?: string
}

export interface RunDetail {
  id: number
  workflow_id: number
  workflow_version: number
  status: string
  trigger_type: string
  triggered_by: string
  params: Record<string, unknown>
  outputs: Record<string, unknown>
  error_message?: string
  started_at?: string
  finished_at?: string
  created_at: string
  steps: StepRunDetail[]
}

export interface StepLogsDetail {
  run_id: number
  step_key: string
  revision: number
  attempt: number
  status: string
  stdout: string
  stderr: string
  exit_code?: number
  artifacts: string[]
  outputs: Record<string, unknown>
  error_message?: string
  started_at?: string
  finished_at?: string
}

export interface ChatMessageDetail {
  revision: number
  turn: number
  role: 'assistant' | 'user' | 'review_feedback' | string
  content: string
  ready_to_complete?: boolean
  draft_spec?: string
  created_at: string
}

export interface ChatReplyDetail {
  turn: number
  revision: number
  assistant_message: string
  ready_to_complete: boolean
  draft_spec?: string
}

export interface ChatConfirmDetail {
  step_key: string
  revision: number
  status: string
  outputs: Record<string, unknown>
}
