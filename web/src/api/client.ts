import type {
  AgentDTO,
  AgentUpsertPayload,
  ApprovalDecision,
  AssistantDTO,
  AssistantMessageDTO,
  AssistantSessionDTO,
  AssistantSpecListDTO,
  AssistantUpsertPayload,
  AuthUserDTO,
  DiscardRunResult,
  EnrollTokenDTO,
  MergeRunResult,
  PaginatedResult,
  ProjectDTO,
  ProjectGitInfoDTO,
  ProjectSpecListDTO,
  ProjectUpsertPayload,
  ProjectWriteSpecResultDTO,
  PushRunResult,
  RunDetail,
  RunDiffResult,
  RunSummary,
  SkillDTO,
  SkillUpsertPayload,
  StepEventsResult,
  StepLogsDetail,
  StepRunDetail,
  ToolCallDTO,
  UserCreatePayload,
  UserDTO,
  UserUpdatePayload,
  WorkerDTO,
  WorkflowDefinition,
  WorkflowDTO,
  WorkflowStatus,
  WorkspaceMode,
  WriteAssistantSpecResultDTO,
} from '../types/workflow'

const TOKEN_KEY = 'forgeflow_token'
const USER_KEY = 'forgeflow_username'
const USER_PROFILE_KEY = 'forgeflow_user_profile'

interface ApiEnvelope<T> {
  code: number
  message: string
  request_id: string
  data: T
}

export class ApiError extends Error {
  status: number
  code: number
  data?: unknown
  constructor(status: number, code: number, message: string, data?: unknown) {
    super(message)
    this.status = status
    this.code = code
    this.data = data
  }
}

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || ''
}

export function getStoredUser(): AuthUserDTO | null {
  const raw = localStorage.getItem(USER_PROFILE_KEY)
  if (!raw) return null
  try {
    return JSON.parse(raw) as AuthUserDTO
  } catch {
    return null
  }
}

export function getStoredUsername(): string {
  const u = getStoredUser()
  if (u) return u.display_name || u.username
  return localStorage.getItem(USER_KEY) || ''
}

export function saveAuth(token: string, user: AuthUserDTO) {
  localStorage.setItem(TOKEN_KEY, token)
  localStorage.setItem(USER_KEY, user.username)
  localStorage.setItem(USER_PROFILE_KEY, JSON.stringify(user))
}

export function saveStoredUser(user: AuthUserDTO) {
  localStorage.setItem(USER_KEY, user.username)
  localStorage.setItem(USER_PROFILE_KEY, JSON.stringify(user))
}

export function clearAuth() {
  localStorage.removeItem(TOKEN_KEY)
  localStorage.removeItem(USER_KEY)
  localStorage.removeItem(USER_PROFILE_KEY)
}

async function request<T>(path: string, init: RequestInit = {}, skipAuthRedirect = false): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  const token = getToken()
  if (token) {
    headers.set('Authorization', `Bearer ${token}`)
  }

  const resp = await fetch(path, { ...init, headers })
  const text = await resp.text()
  let parsed: ApiEnvelope<T> | null = null
  try {
    parsed = JSON.parse(text) as ApiEnvelope<T>
  } catch {
    // non-json response
  }

  if (!resp.ok) {
    if (resp.status === 401 && !skipAuthRedirect) {
      clearAuth()
      if (window.location.pathname !== '/login') {
        window.location.href = '/login'
      }
    }
    throw new ApiError(
      resp.status,
      parsed?.code ?? resp.status,
      parsed?.message ?? (text || resp.statusText),
      parsed?.data,
    )
  }

  if (!parsed) {
    throw new ApiError(resp.status, resp.status, 'Invalid JSON response from server')
  }
  return parsed.data
}

export const api = {
  async login(username: string, password: string) {
    const data = await request<{ token: string; user: AuthUserDTO; expires_in: number }>(
      '/api/v1/auth/login',
      { method: 'POST', body: JSON.stringify({ username, password }) },
      true,
    )
    saveAuth(data.token, data.user)
    return data
  },

  async me(): Promise<AuthUserDTO> {
    const u = await request<AuthUserDTO>('/api/v1/auth/me', {}, true)
    saveStoredUser(u)
    return u
  },

  async changePassword(oldPassword: string, newPassword: string): Promise<{ token: string; expires_in: number }> {
    const data = await request<{ token: string; expires_in: number }>('/api/v1/auth/password', {
      method: 'PUT',
      body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
    })
    localStorage.setItem(TOKEN_KEY, data.token)
    return data
  },

  // === Team Users（RFC 004 / Spec 001 B9） ===
  async listUsers(): Promise<{ items: UserDTO[]; total: number }> {
    return request<{ items: UserDTO[]; total: number }>('/api/v1/users')
  },

  async createUser(body: UserCreatePayload): Promise<UserDTO> {
    return request<UserDTO>('/api/v1/users', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateUser(id: number, body: UserUpdatePayload): Promise<UserDTO> {
    return request<UserDTO>(`/api/v1/users/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteUser(id: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/users/${id}`, {
      method: 'DELETE',
    })
  },

  // === Workflows（纯流程模板，统一服务端页码分页） ===
  async listWorkflows(filters?: {
    status?: string
    keyword?: string
    project_id?: number
    page?: number
    page_size?: number
  }): Promise<PaginatedResult<WorkflowDTO>> {
    const qs = new URLSearchParams()
    if (filters?.status) qs.set('status', filters.status)
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    if (filters?.project_id) qs.set('project_id', String(filters.project_id))
    if (filters?.page) qs.set('page', String(filters.page))
    if (filters?.page_size) qs.set('page_size', String(filters.page_size))
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<PaginatedResult<WorkflowDTO>>(`/api/v1/workflows${suffix}`)
  },

  async listAllWorkflows(filters?: { status?: string; keyword?: string; project_id?: number }): Promise<WorkflowDTO[]> {
    const all: WorkflowDTO[] = []
    let page = 1
    const pageSize = 100
    for (let i = 0; i < 100; i++) {
      const data = await this.listWorkflows({ ...filters, page, page_size: pageSize })
      all.push(...(data.items || []))
      if (all.length >= data.total || (data.items || []).length < pageSize) {
        break
      }
      page++
    }
    return all
  },

  async getWorkflow(id: number): Promise<WorkflowDTO> {
    return request<WorkflowDTO>(`/api/v1/workflows/${id}`)
  },

  async createWorkflow(body: {
    key?: string
    name: string
    description: string
    definition: WorkflowDefinition | Record<string, unknown>
    default_project_id?: number | null
  }): Promise<WorkflowDTO> {
    return request<WorkflowDTO>('/api/v1/workflows', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateWorkflow(
    id: number,
    body: {
      name: string
      description: string
      status: WorkflowStatus
      definition: WorkflowDefinition
      default_project_id?: number | null
      expected_version?: number
    },
  ): Promise<WorkflowDTO> {
    return request<WorkflowDTO>(`/api/v1/workflows/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  // === Runs（Project-bound + Step Events + Git 交付闭环） ===
  async createRun(
    workflowId: number,
    body: {
      project_id?: number | null
      spec_path?: string
      base_branch?: string
      workspace_mode?: WorkspaceMode
      trigger_type?: string
      params?: Record<string, unknown>
      expected_version?: number
    },
  ): Promise<RunDetail> {
    const payload: Record<string, unknown> = {
      trigger_type: body.trigger_type || 'manual',
    }
    if (body.project_id) payload.project_id = body.project_id
    if (body.spec_path?.trim()) payload.spec_path = body.spec_path.trim()
    if (body.base_branch?.trim()) payload.base_branch = body.base_branch.trim()
    if (body.workspace_mode) payload.workspace_mode = body.workspace_mode
    if (body.params && Object.keys(body.params).length > 0) payload.params = body.params
    if (body.expected_version !== undefined) payload.expected_version = body.expected_version

    return request<RunDetail>(`/api/v1/workflows/${workflowId}/runs`, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  },

  async listRuns(filters?: {
    workflow_id?: number
    project_id?: number
    spec_path?: string
    status?: string
    triggered_by?: string
    keyword?: string
    page?: number
    page_size?: number
  }): Promise<PaginatedResult<RunSummary>> {
    const qs = new URLSearchParams()
    if (filters?.workflow_id) qs.set('workflow_id', String(filters.workflow_id))
    if (filters?.project_id) qs.set('project_id', String(filters.project_id))
    if (filters?.spec_path) qs.set('spec_path', filters.spec_path)
    if (filters?.status) qs.set('status', filters.status)
    if (filters?.triggered_by) qs.set('triggered_by', filters.triggered_by)
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    if (filters?.page) qs.set('page', String(filters.page))
    if (filters?.page_size) qs.set('page_size', String(filters.page_size))
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<PaginatedResult<RunSummary>>(`/api/v1/runs${suffix}`)
  },

  async listAllRuns(filters?: { workflow_id?: number; project_id?: number; status?: string }): Promise<PaginatedResult<RunSummary>> {
    return this.listRuns({ ...filters, page: 1, page_size: 100 })
  },

  async getRun(runId: number): Promise<RunDetail> {
    return request<RunDetail>(`/api/v1/runs/${runId}`)
  },

  async getStepLogs(runId: number, stepKey: string, revision?: number, attempt?: number): Promise<StepLogsDetail> {
    const qs = new URLSearchParams()
    if (revision) qs.set('revision', String(revision))
    if (attempt) qs.set('attempt', String(attempt))
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<StepLogsDetail>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/logs${suffix}`)
  },

  async getStepEvents(
    runId: number,
    stepKey: string,
    opts?: { revision?: number; attempt?: number; after_seq?: number },
  ): Promise<StepEventsResult> {
    const qs = new URLSearchParams()
    if (opts?.revision) qs.set('revision', String(opts.revision))
    if (opts?.attempt) qs.set('attempt', String(opts.attempt))
    if (opts?.after_seq && opts.after_seq > 0) qs.set('after_seq', String(opts.after_seq))
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<StepEventsResult>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/events${suffix}`)
  },

  async readArtifact(runId: number, relPath: string): Promise<{ contentType: string; text: string }> {
    const token = getToken()
    const clean = relPath.replace(/^\/+/, '')
    const resp = await fetch(`/api/v1/runs/${runId}/artifacts/${clean}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (resp.status === 401) {
      clearAuth()
      if (window.location.pathname !== '/login') {
        window.location.href = '/login'
      }
      throw new ApiError(401, 100401, '登录已过期，请重新登录')
    }
    const text = await resp.text()
    if (!resp.ok) {
      let msg = text || resp.statusText
      let code = resp.status
      try {
        const parsed = JSON.parse(text) as { code?: number; message?: string }
        if (parsed?.message) msg = parsed.message
        if (typeof parsed?.code === 'number') code = parsed.code
      } catch {
        // non-JSON error body
      }
      throw new ApiError(resp.status, code, msg)
    }
    return { contentType: resp.headers.get('Content-Type') || 'text/plain', text }
  },

  async approveStep(
    runId: number,
    stepKey: string,
    decision: ApprovalDecision,
    comment: string,
  ): Promise<StepRunDetail> {
    return request<StepRunDetail>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/approve`, {
      method: 'POST',
      body: JSON.stringify({ decision, comment }),
    })
  },

  async cancelRun(runId: number): Promise<RunDetail> {
    return request<RunDetail>(`/api/v1/runs/${runId}/cancel`, { method: 'POST' })
  },

  async getRunDiff(runId: number): Promise<RunDiffResult> {
    return request<RunDiffResult>(`/api/v1/runs/${runId}/diff`)
  },

  async pushRunBranch(runId: number, body?: { remote?: string; force?: boolean }): Promise<PushRunResult> {
    return request<PushRunResult>(`/api/v1/runs/${runId}/git/push`, {
      method: 'POST',
      body: JSON.stringify(body || {}),
    })
  },

  async mergeRunBranch(
    runId: number,
    body?: {
      target_branch?: string
      strategy?: 'merge' | 'ff_only'
      replace_identical_untracked?: boolean
    },
  ): Promise<MergeRunResult> {
    return request<MergeRunResult>(`/api/v1/runs/${runId}/git/merge`, {
      method: 'POST',
      body: JSON.stringify(body || {}),
    })
  },

  async discardRunBranch(runId: number): Promise<DiscardRunResult> {
    return request<DiscardRunResult>(`/api/v1/runs/${runId}/git/discard`, {
      method: 'POST',
    })
  },

  // === Workers / Nodes（Spec 004） ===
  async listAllWorkers(filters?: { status?: string; keyword?: string }): Promise<{ items: WorkerDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.status) qs.set('status', filters.status)
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: WorkerDTO[]; total: number }>(`/api/v1/workers${suffix}`)
  },

  async createWorkerEnrollToken(body: { note?: string; labels?: string[] }): Promise<EnrollTokenDTO> {
    return request<EnrollTokenDTO>('/api/v1/workers/enroll-tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async revokeWorker(id: number): Promise<WorkerDTO> {
    return request<WorkerDTO>(`/api/v1/workers/${id}/revoke`, { method: 'POST' })
  },

  async deleteWorker(id: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/workers/${id}`, { method: 'DELETE' })
  },

  // === Skills（Spec 005） ===
  async listAllSkills(filters?: { keyword?: string }): Promise<{ items: SkillDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: SkillDTO[]; total: number }>(`/api/v1/skills${suffix}`)
  },

  async createSkill(body: SkillUpsertPayload & { key?: string }): Promise<SkillDTO> {
    return request<SkillDTO>('/api/v1/skills', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateSkill(id: number, body: SkillUpsertPayload): Promise<SkillDTO> {
    return request<SkillDTO>(`/api/v1/skills/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteSkill(id: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/skills/${id}`, { method: 'DELETE' })
  },

  // === Projects 代码仓库资产与代理 Spec/Git 访问（Spec 007） ===
  async listProjects(filters?: {
    worker_id?: number
    keyword?: string
  }): Promise<{ items: ProjectDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.worker_id) qs.set('worker_id', String(filters.worker_id))
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: ProjectDTO[]; total: number }>(`/api/v1/projects${suffix}`)
  },

  async getProject(id: number): Promise<ProjectDTO> {
    return request<ProjectDTO>(`/api/v1/projects/${id}`)
  },

  async createProject(body: ProjectUpsertPayload): Promise<ProjectDTO> {
    return request<ProjectDTO>('/api/v1/projects', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateProject(id: number, body: ProjectUpsertPayload): Promise<ProjectDTO> {
    return request<ProjectDTO>(`/api/v1/projects/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteProject(id: number): Promise<{ deleted: boolean; id: number }> {
    return request<{ deleted: boolean; id: number }>(`/api/v1/projects/${id}`, { method: 'DELETE' })
  },

  async listProjectSpecs(projectId: number, specDir?: string): Promise<ProjectSpecListDTO> {
    const qs = new URLSearchParams()
    if (specDir) qs.set('spec_dir', specDir)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<ProjectSpecListDTO>(`/api/v1/projects/${projectId}/specs${suffix}`)
  },

  async readProjectSpec(projectId: number, relPath: string, specDir?: string): Promise<string> {
    const token = getToken()
    const clean = relPath.replace(/^\/+/, '')
    const qs = new URLSearchParams()
    if (specDir) qs.set('spec_dir', specDir)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    const resp = await fetch(`/api/v1/projects/${projectId}/specs/${clean}${suffix}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (resp.status === 401) {
      clearAuth()
      if (window.location.pathname !== '/login') {
        window.location.href = '/login'
      }
      throw new ApiError(401, 100401, '登录已过期，请重新登录')
    }
    const text = await resp.text()
    if (!resp.ok) {
      let msg = text || resp.statusText
      let code = resp.status
      try {
        const parsed = JSON.parse(text) as { code?: number; message?: string }
        if (parsed?.message) msg = parsed.message
        if (typeof parsed?.code === 'number') code = parsed.code
      } catch {
        // non-json error
      }
      throw new ApiError(resp.status, code, msg)
    }
    return text
  },

  async writeProjectSpec(
    projectId: number,
    body: { path: string; content: string; spec_dir?: string },
  ): Promise<ProjectWriteSpecResultDTO> {
    return request<ProjectWriteSpecResultDTO>(`/api/v1/projects/${projectId}/specs`, {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async getProjectGitInfo(projectId: number): Promise<ProjectGitInfoDTO> {
    return request<ProjectGitInfoDTO>(`/api/v1/projects/${projectId}/git-info`)
  },

  // === Independent CLI Agents（Spec 004 / RFC 001） ===
  async listAllAgents(filters?: {
    keyword?: string
    cli_type?: string
    pinned_worker_id?: number
  }): Promise<{ items: AgentDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    if (filters?.cli_type) qs.set('cli_type', filters.cli_type)
    if (filters?.pinned_worker_id) qs.set('pinned_worker_id', String(filters.pinned_worker_id))
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: AgentDTO[]; total: number }>(`/api/v1/agents${suffix}`)
  },

  async createAgent(body: AgentUpsertPayload & { key?: string }): Promise<AgentDTO> {
    return request<AgentDTO>('/api/v1/agents', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateAgent(id: number, body: AgentUpsertPayload): Promise<AgentDTO> {
    return request<AgentDTO>(`/api/v1/agents/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteAgent(id: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/agents/${id}`, { method: 'DELETE' })
  },

  // === Independent AI Assistants & Standalone Chat（Spec 006） ===
  async listAllAssistants(filters?: { keyword?: string }): Promise<{ items: AssistantDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: AssistantDTO[]; total: number }>(`/api/v1/assistants${suffix}`)
  },

  async createAssistant(body: AssistantUpsertPayload & { key?: string }): Promise<AssistantDTO> {
    return request<AssistantDTO>('/api/v1/assistants', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  async updateAssistant(id: number, body: AssistantUpsertPayload): Promise<AssistantDTO> {
    return request<AssistantDTO>(`/api/v1/assistants/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteAssistant(id: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/assistants/${id}`, { method: 'DELETE' })
  },

  async listAssistantSessions(assistantId: number): Promise<{ items: AssistantSessionDTO[]; total: number }> {
    return request<{ items: AssistantSessionDTO[]; total: number }>(`/api/v1/assistants/${assistantId}/sessions`)
  },

  async createAssistantSession(
    assistantId: number,
    body?: string | { title?: string; worker_id?: number | null; workspace_path?: string; spec_dir?: string },
  ): Promise<AssistantSessionDTO> {
    const payload = typeof body === 'string' ? { title: body } : body || {}
    return request<AssistantSessionDTO>(`/api/v1/assistants/${assistantId}/sessions`, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  },

  async updateAssistantSession(
    assistantId: number,
    sessionId: number,
    body: { title?: string; worker_id?: number | null; workspace_path?: string; spec_dir?: string },
  ): Promise<AssistantSessionDTO> {
    return request<AssistantSessionDTO>(`/api/v1/assistants/${assistantId}/sessions/${sessionId}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async deleteAssistantSession(assistantId: number, sessionId: number): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/api/v1/assistants/${assistantId}/sessions/${sessionId}`, {
      method: 'DELETE',
    })
  },

  async listAssistantMessages(assistantId: number, sessionId: number): Promise<{ items: AssistantMessageDTO[]; total: number }> {
    return request<{ items: AssistantMessageDTO[]; total: number }>(
      `/api/v1/assistants/${assistantId}/sessions/${sessionId}/messages`,
    )
  },

  async listAssistantSpecs(
    assistantId: number,
    opts?: { session_id?: number | null; worker_id?: number | null; workspace_path?: string; spec_dir?: string },
  ): Promise<AssistantSpecListDTO> {
    const qs = new URLSearchParams()
    if (opts?.session_id) qs.set('session_id', String(opts.session_id))
    if (opts?.worker_id) qs.set('worker_id', String(opts.worker_id))
    if (opts?.workspace_path) qs.set('workspace_path', opts.workspace_path)
    if (opts?.spec_dir) qs.set('spec_dir', opts.spec_dir)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<AssistantSpecListDTO>(`/api/v1/assistants/${assistantId}/specs${suffix}`)
  },

  async writeAssistantSpec(
    assistantId: number,
    payload: {
      filename: string
      content: string
      session_id?: number | null
      worker_id?: number | null
      workspace_path?: string
      spec_dir?: string
    },
  ): Promise<WriteAssistantSpecResultDTO> {
    return request<WriteAssistantSpecResultDTO>(`/api/v1/assistants/${assistantId}/specs`, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  },

  async sendAssistantMessage(
    assistantId: number,
    sessionId: number,
    content: string,
    opts?: {
      stream?: boolean
      onThinking?: (chunk: string) => void
      onToolCall?: (tc: ToolCallDTO) => void
      onDelta?: (chunk: string) => void
    },
  ): Promise<{
    user_message: AssistantMessageDTO
    assistant_message: AssistantMessageDTO
    session: AssistantSessionDTO
  }> {
    if (!opts?.stream) {
      return request(`/api/v1/assistants/${assistantId}/sessions/${sessionId}/messages`, {
        method: 'POST',
        body: JSON.stringify({ content, stream: false }),
      })
    }

    const token = getToken()
    const resp = await fetch(`/api/v1/assistants/${assistantId}/sessions/${sessionId}/messages`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Accept: 'text/event-stream',
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify({ content, stream: true }),
    })

    if (!resp.ok) {
      if (resp.status === 401) {
        clearAuth()
        if (window.location.pathname !== '/login') {
          window.location.href = '/login'
        }
      }
      const text = await resp.text()
      let msg = text || resp.statusText
      try {
        const j = JSON.parse(text) as { message?: string }
        if (j.message) msg = j.message
      } catch {
        // ignore
      }
      throw new ApiError(resp.status, resp.status, msg)
    }

    const reader = resp.body?.getReader()
    if (!reader) {
      throw new ApiError(500, 500, 'ReadableStream not supported')
    }
    const decoder = new TextDecoder()
    let buffer = ''
    let currentEvent = ''
    let streamError: string | null = null
    let finalResult: {
      user_message: AssistantMessageDTO
      assistant_message: AssistantMessageDTO
      session: AssistantSessionDTO
    } | null = null

    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      const lines = buffer.split('\n')
      buffer = lines.pop() || ''
      for (const rawLine of lines) {
        const line = rawLine.trimEnd()
        if (line === '') {
          currentEvent = ''
          continue
        }
        if (line.startsWith('event:')) {
          currentEvent = line.slice(6).trim()
        } else if (line.startsWith('data:')) {
          const dataStr = line.slice(5).trim()
          if (!dataStr) continue
          try {
            const payload = JSON.parse(dataStr) as Record<string, unknown>
            if (currentEvent === 'thinking' && typeof payload.content === 'string') {
              opts.onThinking?.(payload.content)
            } else if (currentEvent === 'tool_call' && typeof payload.name === 'string') {
              opts.onToolCall?.(payload as unknown as ToolCallDTO)
            } else if (currentEvent === 'delta' && typeof payload.content === 'string') {
              opts.onDelta?.(payload.content)
            } else if (currentEvent === 'error') {
              streamError = typeof payload.message === 'string' ? payload.message : '流式生成失败'
            } else if (currentEvent === 'done') {
              finalResult = payload as unknown as {
                user_message: AssistantMessageDTO
                assistant_message: AssistantMessageDTO
                session: AssistantSessionDTO
              }
            }
          } catch {
            // ignore malformed sse chunk
          }
        }
      }
    }

    if (streamError) {
      throw new ApiError(503, 100503, streamError)
    }
    if (!finalResult) {
      throw new ApiError(500, 500, 'SSE stream ended without completion payload')
    }
    return finalResult
  },
}
