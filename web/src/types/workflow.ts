export type WorkflowStatus = 'draft' | 'active' | 'archived'
export type StepType = 'chat' | 'agent' | 'harness' | 'command' | 'approval'
export type ModelProvider = 'openai_compatible' | 'anthropic' | 'huggingface'
export type HarnessProvider = 'claude' | 'codex' | 'opencode' | 'gemini'
export type StandardCLIType = 'claude' | 'codex' | 'opencode' | 'gemini'
export type WorkspaceMode = 'in_place' | 'isolated_copy' | 'git_worktree'
export type AgentPermissionMode = 'readonly' | 'write_paths' | 'full_auto'
export type UserRole = 'admin' | 'member'

// === 团队成员与认证（RFC 004 / Spec 001） ===
export interface AuthUserDTO {
  id: number
  username: string
  display_name: string
  role: UserRole
}

export interface UserDTO {
  id: number
  username: string
  display_name: string
  role: UserRole
  disabled: boolean
  created_at: string
  updated_at: string
}

export interface UserCreatePayload {
  username: string
  display_name: string
  password: string
  role: UserRole
}

export interface UserUpdatePayload {
  display_name: string
  role: UserRole
  disabled: boolean
  password?: string
}

export interface PaginatedResult<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

// === Skill 管理（Spec 005） ===
export interface SkillFileDTO {
  path: string
  content: string
}

export interface SkillDTO {
  id: number
  key: string
  name: string
  description: string
  content: string
  files: SkillFileDTO[]
  created_by: string
  created_at: string
  updated_at: string
}

export interface SkillUpsertPayload {
  key?: string
  name: string
  description: string
  content: string
  files: SkillFileDTO[]
}

// === Worker 节点与 CLI 发现（Spec 004 / RFC 001） ===
export interface WorkerRuntimeDTO {
  cli_type: StandardCLIType
  binary_path: string
  version: string
  available: boolean
}

export interface WorkerDTO {
  id: number
  name: string
  status: 'online' | 'offline' | 'revoked'
  is_builtin: boolean
  revoked: boolean
  labels: string[]
  host_info: Record<string, unknown>
  work_root: string
  allowed_roots: string[]
  max_concurrency: number
  active_tasks: number
  runtimes: WorkerRuntimeDTO[]
  last_heartbeat_at: string
  created_by: string
  created_at: string
  updated_at: string
}

export interface EnrollTokenDTO {
  id: number
  token: string
  note: string
  labels: string[]
  expires_at: string
  install_command: string
}

// === Project 代码仓库资产（Spec 007 / RFC 001） ===
export interface ProjectDTO {
  id: number
  key: string
  name: string
  description: string
  worker_id: number
  worker_name: string
  worker_status: string
  repo_path: string
  normalized_repo_path: string
  default_branch: string
  spec_dir: string
  workspace_mode: WorkspaceMode
  in_bounds: boolean
  created_by: string
  created_at: string
  updated_at: string
}

export interface ProjectUpsertPayload {
  key?: string
  name: string
  description?: string
  worker_id: number
  repo_path: string
  default_branch?: string
  spec_dir?: string
  workspace_mode?: WorkspaceMode
}

export interface ProjectSpecItemDTO {
  path: string
  size_bytes: number
  updated_at: string
}

export interface ProjectSpecListDTO {
  spec_dir: string
  items: ProjectSpecItemDTO[]
}

export interface ProjectWriteSpecResultDTO {
  relative_path: string
  bytes_written: number
}

export interface ProjectGitInfoDTO {
  is_git_repo: boolean
  detached: boolean
  current_branch: string
  branches: string[]
  is_clean: boolean
  head_commit: string
}

// === 跨节点可复用 CLI Agent（Spec 004 / RFC 001） ===
export interface AgentDTO {
  id: number
  key: string
  name: string
  description: string
  pinned_worker_id?: number | null
  pinned_worker_name?: string
  cli_type: StandardCLIType
  skill_keys: string[]
  agents_md: string
  system_prompt: string
  permission_mode: AgentPermissionMode
  extra_args: string[]
  created_by: string
  created_at: string
  updated_at: string
}

export interface AgentUpsertPayload {
  key?: string
  name: string
  description: string
  pinned_worker_id?: number | null
  cli_type: StandardCLIType
  skill_keys: string[]
  agents_md: string
  system_prompt: string
  permission_mode: AgentPermissionMode
  extra_args: string[]
}

// === 独立 AI 小助手（Spec 006） ===
export interface AssistantDTO {
  id: number
  key: string
  name: string
  description: string
  provider: ModelProvider
  model: string
  base_url?: string
  has_api_key: boolean
  api_key_masked: string
  api_key_env?: string
  temperature?: number
  max_tokens?: number
  system_prompt: string
  workspace_path?: string
  spec_dir?: string
  skill_keys: string[]
  created_by: string
  created_at: string
  updated_at: string
}

export interface AssistantUpsertPayload {
  key?: string
  name: string
  description: string
  provider: ModelProvider
  model: string
  base_url?: string
  api_key?: string
  clear_api_key?: boolean
  api_key_env?: string
  temperature?: number
  max_tokens?: number
  system_prompt: string
  workspace_path?: string
  spec_dir?: string
  skill_keys: string[]
}

export interface AssistantSpecFileDTO {
  name: string
  relative_path: string
  size: number
  updated_at: string
}

export interface AssistantSpecListDTO {
  workspace_path: string
  spec_dir: string
  items: AssistantSpecFileDTO[]
}

export interface WriteAssistantSpecResultDTO {
  relative_path: string
  absolute_path: string
  bytes_written: number
}

export interface AssistantSessionDTO {
  id: number
  assistant_id: number
  title: string
  worker_id?: number | null
  workspace_path?: string
  spec_dir?: string
  created_by: string
  created_at: string
  updated_at: string
}

export interface ToolCallDTO {
  id?: string
  name: string
  arguments?: string
  result?: string
}

export interface AssistantMessageDTO {
  id: number
  session_id: number
  role: 'user' | 'assistant' | string
  content: string
  thinking?: string
  tool_calls?: ToolCallDTO[]
  created_at: string
}

// === Workflow & Run ===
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
  worker_id?: number | null
  workspace_path?: string
  workspace_mode?: WorkspaceMode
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
  definition_snapshot?: WorkflowDefinition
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
