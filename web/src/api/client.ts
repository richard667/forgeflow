import type {
  AgentDTO,
  AgentUpsertPayload,
  ChatConfirmDetail,
  ChatMessageDetail,
  ChatReplyDetail,
  RunDetail,
  RunSummary,
  StepLogsDetail,
  StepRunDetail,
  WorkflowDefinition,
  WorkflowDTO,
  WorkflowStatus,
} from '../types/workflow'

const TOKEN_KEY = 'forgeflow_token'
const USER_KEY = 'forgeflow_username'

interface ApiEnvelope<T> {
  code: number
  message: string
  request_id: string
  data: T
}

export class ApiError extends Error {
  status: number
  code: number
  constructor(status: number, code: number, message: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || ''
}

export function getStoredUsername(): string {
  return localStorage.getItem(USER_KEY) || ''
}

export function saveAuth(token: string, username: string) {
  localStorage.setItem(TOKEN_KEY, token)
  localStorage.setItem(USER_KEY, username)
}

export function clearAuth() {
  localStorage.removeItem(TOKEN_KEY)
  localStorage.removeItem(USER_KEY)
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
    throw new ApiError(resp.status, parsed?.code ?? resp.status, parsed?.message ?? (text || resp.statusText))
  }

  if (!parsed) {
    throw new ApiError(resp.status, resp.status, 'Invalid JSON response from server')
  }
  return parsed.data
}

export const api = {
  async login(username: string, password: string) {
    const data = await request<{ token: string; username: string; expires_in: number }>(
      '/api/v1/auth/login',
      { method: 'POST', body: JSON.stringify({ username, password }) },
      true,
    )
    saveAuth(data.token, data.username)
    return data
  },

  async me() {
    return request<{ username: string }>('/api/v1/auth/me', {}, true)
  },

  // 一次性拉取全部工作流供前端 pageSize / pageNumber 本地分页
  async listAllWorkflows(filters?: { status?: string; keyword?: string }): Promise<WorkflowDTO[]> {
    const all: WorkflowDTO[] = []
    let cursor = ''
    for (let i = 0; i < 50; i++) {
      const qs = new URLSearchParams({ limit: '100' })
      if (filters?.status) qs.set('status', filters.status)
      if (filters?.keyword) qs.set('keyword', filters.keyword)
      if (cursor) qs.set('cursor', cursor)
      const data = await request<{ items: WorkflowDTO[]; next_cursor?: string }>(`/api/v1/workflows?${qs.toString()}`)
      all.push(...(data.items || []))
      if (!data.next_cursor) break
      cursor = data.next_cursor
    }
    return all
  },

  async getWorkflow(id: number): Promise<WorkflowDTO> {
    return request<WorkflowDTO>(`/api/v1/workflows/${id}`)
  },

  async createWorkflow(body: {
    key: string
    name: string
    description: string
    definition: WorkflowDefinition | Record<string, unknown>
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
    },
  ): Promise<WorkflowDTO> {
    return request<WorkflowDTO>(`/api/v1/workflows/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    })
  },

  async createRun(
    workflowId: number,
    body: { trigger_type?: string; params?: Record<string, unknown> },
  ): Promise<RunDetail> {
    return request<RunDetail>(`/api/v1/workflows/${workflowId}/runs`, {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  // 全量获取运行历史，前端按 pageSize / pageNumber 本地分页
  async listAllRuns(filters?: { workflow_id?: number; status?: string }): Promise<{ items: RunSummary[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.workflow_id) qs.set('workflow_id', String(filters.workflow_id))
    if (filters?.status) qs.set('status', filters.status)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: RunSummary[]; total: number }>(`/api/v1/runs${suffix}`)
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

  async readArtifact(runId: number, relPath: string): Promise<{ contentType: string; text: string }> {
    const token = getToken()
    const clean = relPath.replace(/^\/+/, '')
    const resp = await fetch(`/api/v1/runs/${runId}/artifacts/${clean}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    const text = await resp.text()
    if (!resp.ok) {
      throw new ApiError(resp.status, resp.status, text || resp.statusText)
    }
    return { contentType: resp.headers.get('Content-Type') || 'text/plain', text }
  },

  async approveStep(runId: number, stepKey: string, approved: boolean, comment: string): Promise<StepRunDetail> {
    return request<StepRunDetail>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/approve`, {
      method: 'POST',
      body: JSON.stringify({ approved, comment }),
    })
  },

  async cancelRun(runId: number): Promise<RunDetail> {
    return request<RunDetail>(`/api/v1/runs/${runId}/cancel`, { method: 'POST' })
  },

  async listChatMessages(runId: number, stepKey: string): Promise<ChatMessageDetail[]> {
    const data = await request<{ items: ChatMessageDetail[] }>(
      `/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/messages`,
    )
    return data.items || []
  },

  async sendChatMessage(runId: number, stepKey: string, content: string): Promise<ChatReplyDetail> {
    return request<ChatReplyDetail>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/messages`, {
      method: 'POST',
      body: JSON.stringify({ content }),
    })
  },

  async confirmChatStep(runId: number, stepKey: string, specContent?: string): Promise<ChatConfirmDetail> {
    return request<ChatConfirmDetail>(`/api/v1/runs/${runId}/steps/${encodeURIComponent(stepKey)}/confirm`, {
      method: 'POST',
      body: JSON.stringify(specContent ? { spec_content: specContent } : {}),
    })
  },

  // 独立 Agent 管理模块 API（Spec 004）
  async listAllAgents(filters?: { keyword?: string; role_type?: string }): Promise<{ items: AgentDTO[]; total: number }> {
    const qs = new URLSearchParams()
    if (filters?.keyword) qs.set('keyword', filters.keyword)
    if (filters?.role_type) qs.set('role_type', filters.role_type)
    const suffix = qs.toString() ? `?${qs.toString()}` : ''
    return request<{ items: AgentDTO[]; total: number }>(`/api/v1/agents${suffix}`)
  },

  async createAgent(body: AgentUpsertPayload & { key: string }): Promise<AgentDTO> {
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
    return request<{ deleted: boolean }>(`/api/v1/agents/${id}`, {
      method: 'DELETE',
    })
  },
}
