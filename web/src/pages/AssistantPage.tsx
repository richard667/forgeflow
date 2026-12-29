import {
  BookOpen,
  Brain,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  FilePlus2,
  FolderGit2,
  KeyRound,
  MessageSquare,
  MessageSquarePlus,
  Send,
  Server,
  Settings,
  Sparkles,
  Trash2,
  Wrench,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { api, ApiError } from '../api/client'
import type {
  AssistantDTO,
  AssistantMessageDTO,
  AssistantSessionDTO,
  AssistantSpecFileDTO,
  AssistantUpsertPayload,
  ModelProvider,
  SkillDTO,
  ToolCallDTO,
  WorkerDTO,
  WriteAssistantSpecResultDTO,
} from '../types/workflow'

const BUILTIN_GRILL_ME_SKILL: Pick<SkillDTO, 'key' | 'name'> = {
  key: 'grill-me',
  name: 'Grill-me 深度需求访谈与 Spec 对齐',
}

const EMPTY_FORM: AssistantUpsertPayload = {
  name: '',
  description: '',
  provider: 'openai_compatible',
  base_url: 'https://api.openai.com/v1',
  model: 'gpt-4o-mini',
  api_key: '',
  clear_api_key: false,
  api_key_env: '',
  system_prompt: '你是 forgeflow 研发小助手，善于先通过结构化追问对齐需求与边界，再编写标准 Markdown Spec 文档。',
  workspace_path: '',
  spec_dir: 'docs/specs',
  skill_keys: [BUILTIN_GRILL_ME_SKILL.key],
}

function ThinkingBlock({ thinking, streaming }: { thinking: string; streaming?: boolean }) {
  const [open, setOpen] = useState(Boolean(streaming))

  useEffect(() => {
    if (streaming) setOpen(true)
  }, [streaming])

  if (!thinking) return null

  return (
    <div className="mb-2.5 overflow-hidden rounded-xl border border-amber-200/80 bg-amber-50/60 text-xs">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left font-medium text-amber-900 hover:bg-amber-100/50"
      >
        <span className="inline-flex items-center gap-1.5">
          <Brain className={`h-3.5 w-3.5 text-amber-600 ${streaming ? 'animate-pulse' : ''}`} />
          {streaming ? '正在思考...' : '思考过程'}
          <span className="font-mono text-[10px] font-normal text-amber-700/80">({thinking.length} 字)</span>
        </span>
        {open ? <ChevronDown className="h-3.5 w-3.5 text-amber-700" /> : <ChevronRight className="h-3.5 w-3.5 text-amber-700" />}
      </button>
      {open && (
        <div className="max-h-64 overflow-y-auto border-t border-amber-200/60 px-3 py-2.5 font-mono text-[11px] leading-relaxed text-amber-950/80 whitespace-pre-wrap">
          {thinking}
        </div>
      )}
    </div>
  )
}

function ToolCallsBlock({ toolCalls }: { toolCalls?: ToolCallDTO[] }) {
  const [expandedIdx, setExpandedIdx] = useState<Record<number, boolean>>({})

  if (!toolCalls || toolCalls.length === 0) return null

  return (
    <div className="mb-2.5 space-y-1.5">
      {toolCalls.map((tc, idx) => {
        const isOpen = Boolean(expandedIdx[idx])
        let formattedArgs = tc.arguments || ''
        try {
          if (formattedArgs) {
            formattedArgs = JSON.stringify(JSON.parse(formattedArgs), null, 2)
          }
        } catch {
          // keep raw streaming json fragment
        }
        return (
          <div key={tc.id || `${tc.name}-${idx}`} className="overflow-hidden rounded-xl border border-sky-200 bg-sky-50/60 text-xs">
            <button
              type="button"
              onClick={() => setExpandedIdx((prev) => ({ ...prev, [idx]: !prev[idx] }))}
              className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left font-medium text-sky-900 hover:bg-sky-100/50"
            >
              <span className="inline-flex items-center gap-1.5 font-mono">
                <Wrench className="h-3.5 w-3.5 text-sky-600" />
                工具调用：{tc.name}
              </span>
              {isOpen ? <ChevronDown className="h-3.5 w-3.5 text-sky-700" /> : <ChevronRight className="h-3.5 w-3.5 text-sky-700" />}
            </button>
            {isOpen && (
              <div className="space-y-2 border-t border-sky-200/60 bg-white/70 px-3 py-2 font-mono text-[11px] text-slate-700">
                {formattedArgs && (
                  <div>
                    <div className="mb-0.5 text-[10px] font-semibold uppercase text-slate-400">Arguments</div>
                    <pre className="overflow-x-auto rounded bg-slate-900 p-2 text-[11px] text-sky-200">{formattedArgs}</pre>
                  </div>
                )}
                {tc.result && (
                  <div>
                    <div className="mb-0.5 text-[10px] font-semibold uppercase text-slate-400">Result</div>
                    <pre className="overflow-x-auto rounded bg-slate-100 p-2 text-[11px] text-slate-700">{tc.result}</pre>
                  </div>
                )}
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}

type SessionStreamState = {
  thinking: string
  toolCalls: ToolCallDTO[]
  reply: string
}

export function AssistantPage() {
  const [assistants, setAssistants] = useState<AssistantDTO[]>([])
  const [selectedAssistantId, setSelectedAssistantId] = useState<number | null>(null)
  const [skills, setSkills] = useState<SkillDTO[]>([])
  const [workers, setWorkers] = useState<WorkerDTO[]>([])
  const [sessions, setSessions] = useState<AssistantSessionDTO[]>([])
  const [activeSessionId, setActiveSessionId] = useState<number | null>(null)
  const [messages, setMessages] = useState<AssistantMessageDTO[]>([])

  // 当前会话绑定的节点与仓库目录
  const [sessionWorkerId, setSessionWorkerId] = useState<number | null>(null)
  const [sessionWorkspacePath, setSessionWorkspacePath] = useState('')
  const [sessionSpecDir, setSessionSpecDir] = useState('docs/specs')

  const [input, setInput] = useState('')
  const [useStream, setUseStream] = useState(true)
  // F13: 按 sessionId 隔离每个会话的流式状态，切换会话时零残影、不锁死其他会话。
  const [streamsBySession, setStreamsBySession] = useState<Record<number, SessionStreamState>>({})
  const [error, setError] = useState('')
  const activeSessionIdRef = useRef<number | null>(null)
  const sessionsRef = useRef<AssistantSessionDTO[]>([])
  const workersRef = useRef<WorkerDTO[]>([])
  const loadMsgSeqRef = useRef(0)
  const skipNextFetchSessionRef = useRef<number | null>(null)

  // 小助手配置弹窗
  const [modalOpen, setModalOpen] = useState(false)
  const [editingId, setEditingId] = useState<number | null>(null)
  const [editingKey, setEditingKey] = useState('')
  const [form, setForm] = useState<AssistantUpsertPayload>(EMPTY_FORM)
  const [saving, setSaving] = useState(false)
  const [modalError, setModalError] = useState('')

  // 「写入 Spec 到仓库」弹窗状态
  const [saveSpecOpen, setSaveSpecOpen] = useState(false)
  const [loadingSpecs, setLoadingSpecs] = useState(false)
  const [existingSpecs, setExistingSpecs] = useState<AssistantSpecFileDTO[]>([])
  const [specFilename, setSpecFilename] = useState('001-spec.md')
  const [specContent, setSpecContent] = useState('')
  const [writingSpec, setWritingSpec] = useState(false)
  const [saveSpecError, setSaveSpecError] = useState('')
  const [savedSpecResult, setSavedSpecResult] = useState<WriteAssistantSpecResultDTO | null>(null)

  const bottomRef = useRef<HTMLDivElement>(null)

  const selectedAssistant =
    assistants.find((a) => a.id === selectedAssistantId) ?? assistants[0] ?? null
  const selectedId = selectedAssistant?.id ?? null
  const defaultSpecDir = selectedAssistant?.spec_dir?.trim() || 'docs/specs'

  useEffect(() => {
    sessionsRef.current = sessions
  }, [sessions])

  useEffect(() => {
    workersRef.current = workers
  }, [workers])

  const loadAssistants = useCallback(async (preferId?: number) => {
    try {
      const [aRes, sRes, wRes] = await Promise.all([
        api.listAllAssistants(),
        api.listAllSkills().catch(() => ({ items: [], total: 0 })),
        api.listAllWorkers().catch(() => ({ items: [], total: 0 })),
      ])
      const list = aRes.items || []
      const workerList = wRes.items || []
      setAssistants(list)
      setSelectedAssistantId((prev) => {
        if (preferId && list.some((a) => a.id === preferId)) return preferId
        if (prev && list.some((a) => a.id === prev)) return prev
        return list[0]?.id ?? null
      })
      setSkills(sRes.items || [])
      setWorkers(workerList)
      // R26: 默认只选中本机内置节点，绝不隐式默认选中排在首位的远程节点。
      const builtinWorker = workerList.find((w) => w.is_builtin)
      setSessionWorkerId((prev) => prev ?? builtinWorker?.id ?? null)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载 AI 小助手失败')
    }
  }, [])

  useEffect(() => {
    void loadAssistants()
  }, [loadAssistants])

  const loadSessions = useCallback(async (assistantId: number) => {
    try {
      const res = await api.listAssistantSessions(assistantId)
      const list = res.items || []
      setSessions(list)
      setActiveSessionId((prev) => {
        if (prev && list.some((s) => s.id === prev)) return prev
        return list[0]?.id ?? null
      })
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载会话列表失败')
    }
  }, [])

  useEffect(() => {
    if (!selectedId) {
      setSessions([])
      setActiveSessionId(null)
      setMessages([])
      return
    }
    void loadSessions(selectedId)
  }, [selectedId, loadSessions])

  // F13/R25/R26: 仅在切换会话或切换小助手时同步会话目录配置，仅默认选本机内置节点，不把缺省 spec_dir 写死为 docs/specs。
  useEffect(() => {
    const sess = sessionsRef.current.find((s) => s.id === activeSessionId)
    const workerList = workersRef.current
    const builtinWorker = workerList.find((w) => w.is_builtin)
    if (sess) {
      setSessionWorkerId(sess.worker_id ?? builtinWorker?.id ?? null)
      setSessionWorkspacePath(sess.workspace_path || selectedAssistant?.workspace_path || '')
      setSessionSpecDir(sess.spec_dir || '')
    } else if (selectedAssistant) {
      setSessionWorkerId((prev) => prev ?? builtinWorker?.id ?? null)
      setSessionWorkspacePath(selectedAssistant.workspace_path || '')
      setSessionSpecDir('')
    }
  }, [activeSessionId, selectedAssistant?.id, selectedAssistant?.workspace_path, selectedAssistant?.spec_dir, sessions.length, workers.length])

  // F13: 拉取消息历史仅依赖 [selectedId, activeSessionId]，杜绝 persistSessionWorkspace/handleSend 更新 sessions 引发多余重拉。
  useEffect(() => {
    activeSessionIdRef.current = activeSessionId
    if (!selectedId || !activeSessionId) {
      setMessages([])
      return
    }
    if (skipNextFetchSessionRef.current === activeSessionId) {
      skipNextFetchSessionRef.current = null
      return
    }
    const reqSeq = ++loadMsgSeqRef.current
    const targetSid = activeSessionId
    api
      .listAssistantMessages(selectedId, targetSid)
      .then((res) => {
        if (loadMsgSeqRef.current === reqSeq && activeSessionIdRef.current === targetSid) {
          setMessages(res.items || [])
        }
      })
      .catch((err) => {
        if (loadMsgSeqRef.current === reqSeq && activeSessionIdRef.current === targetSid) {
          setError(err instanceof ApiError ? err.message : '加载消息历史失败')
        }
      })
  }, [selectedId, activeSessionId])

  const persistSessionWorkspace = async (
    nextWorkerId: number | null,
    nextPath: string,
    nextSpecDir: string,
  ): Promise<boolean> => {
    if (!selectedId || !activeSessionId) return true
    try {
      const updated = await api.updateAssistantSession(selectedId, activeSessionId, {
        worker_id: nextWorkerId,
        workspace_path: nextPath.trim(),
        spec_dir: nextSpecDir.trim(),
      })
      setSessions((prev) => prev.map((s) => (s.id === updated.id ? updated : s)))
      return true
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '保存会话绑定目录失败')
      return false
    }
  }

  const activeStream = activeSessionId !== null ? streamsBySession[activeSessionId] : undefined
  const isCurrentSessionSending = activeStream !== undefined
  const isLiveStreaming = Boolean(
    activeStream && (activeStream.thinking !== '' || activeStream.toolCalls.length > 0 || activeStream.reply !== ''),
  )

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [messages, activeStream?.thinking, activeStream?.toolCalls, activeStream?.reply])

  const handleCreateSession = async () => {
    if (!selectedId) return
    setError('')
    try {
      const created = await api.createAssistantSession(selectedId, {
        title: '新对话',
        worker_id: sessionWorkerId ?? workers.find((w) => w.is_builtin)?.id ?? null,
        workspace_path: sessionWorkspacePath.trim(),
        spec_dir: sessionSpecDir.trim(),
      })
      setSessions((prev) => [created, ...prev])
      setActiveSessionId(created.id)
      setMessages([])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '创建对话失败')
    }
  }

  const handleDeleteSession = async (sid: number) => {
    if (!selectedId) return
    try {
      await api.deleteAssistantSession(selectedId, sid)
      const next = sessions.filter((s) => s.id !== sid)
      setSessions(next)
      if (activeSessionId === sid) {
        setActiveSessionId(next[0]?.id ?? null)
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除会话失败')
    }
  }

  const handleSend = async () => {
    const content = input.trim()
    if (!content || !selectedId || isCurrentSessionSending) return
    setError('')

    let targetSessionId = activeSessionId
    try {
      if (!targetSessionId) {
        const created = await api.createAssistantSession(selectedId, {
          title: content.slice(0, 24),
          worker_id: sessionWorkerId ?? workers.find((w) => w.is_builtin)?.id ?? null,
          workspace_path: sessionWorkspacePath.trim(),
          spec_dir: sessionSpecDir.trim(),
        })
        skipNextFetchSessionRef.current = created.id
        setSessions((prev) => [created, ...prev])
        setActiveSessionId(created.id)
        activeSessionIdRef.current = created.id
        targetSessionId = created.id
      }
      const sid = targetSessionId
      setStreamsBySession((prev) => ({
        ...prev,
        [sid]: { thinking: '', toolCalls: [], reply: '' },
      }))

      const tempUserMsg: AssistantMessageDTO = {
        id: -Date.now(),
        session_id: sid,
        role: 'user',
        content,
        created_at: new Date().toISOString(),
      }
      setMessages((prev) => [...prev, tempUserMsg])
      setInput('')

      const res = await api.sendAssistantMessage(selectedId, sid, content, {
        stream: useStream,
        onThinking: (chunk) =>
          setStreamsBySession((prev) => {
            const cur = prev[sid] || { thinking: '', toolCalls: [], reply: '' }
            return { ...prev, [sid]: { ...cur, thinking: cur.thinking + chunk } }
          }),
        onToolCall: (tc) =>
          setStreamsBySession((prev) => {
            const cur = prev[sid] || { thinking: '', toolCalls: [], reply: '' }
            const idx = cur.toolCalls.findIndex((x) => (tc.id && x.id === tc.id) || (!tc.id && x.name === tc.name))
            const nextCalls =
              idx >= 0
                ? cur.toolCalls.map((x, i) => (i === idx ? { ...x, ...tc } : x))
                : [...cur.toolCalls, tc]
            return { ...prev, [sid]: { ...cur, toolCalls: nextCalls } }
          }),
        onDelta: (chunk) =>
          setStreamsBySession((prev) => {
            const cur = prev[sid] || { thinking: '', toolCalls: [], reply: '' }
            return { ...prev, [sid]: { ...cur, reply: cur.reply + chunk } }
          }),
      })

      setStreamsBySession((prev) => {
        const next = { ...prev }
        delete next[sid]
        return next
      })
      // R27/F13: 仅当当前仍停留在原会话时才更新消息列表，避免切换会话后串流覆盖。
      if (activeSessionIdRef.current === sid) {
        setMessages((prev) => [
          ...prev.filter((m) => m.id !== tempUserMsg.id),
          res.user_message,
          res.assistant_message,
        ])
      }
      setSessions((prev) => [res.session, ...prev.filter((s) => s.id !== res.session.id)])
    } catch (err) {
      if (targetSessionId !== null) {
        const sid = targetSessionId
        setStreamsBySession((prev) => {
          const next = { ...prev }
          delete next[sid]
          return next
        })
      }
      if (activeSessionIdRef.current === targetSessionId) {
        setMessages((prev) => prev.filter((m) => m.id > 0))
        setInput(content)
      }
      setError(err instanceof ApiError ? err.message : '发送消息失败')
    }
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      void handleSend()
    }
  }

  const suggestNextSpecFilename = (existing: AssistantSpecFileDTO[]): string => {
    let maxNum = 0
    for (const item of existing) {
      const m = item.name.match(/^(\d+)-/)
      if (m) {
        const n = Number(m[1])
        if (n > maxNum) maxNum = n
      }
    }
    const nextNum = String(maxNum + 1).padStart(3, '0')
    return `${nextNum}-feature.md`
  }

  const openSaveSpecModal = async (initialSpec?: string) => {
    if (!selectedAssistant) return
    setSaveSpecError('')
    setSavedSpecResult(null)
    const latestAI = [...messages].reverse().find((m) => m.role === 'assistant')?.content || ''
    setSpecContent(initialSpec ?? latestAI)
    setSaveSpecOpen(true)

    const targetPath = sessionWorkspacePath.trim()
    if (!targetPath) {
      setExistingSpecs([])
      return
    }
    setLoadingSpecs(true)
    try {
      const res = await api.listAssistantSpecs(selectedAssistant.id, {
        session_id: activeSessionId,
        worker_id: sessionWorkerId,
        workspace_path: targetPath,
        spec_dir: sessionSpecDir.trim(),
      })
      const list = res.items || []
      setExistingSpecs(list)
      setSpecFilename((cur) => (cur === '' || cur === '001-feature.md' ? suggestNextSpecFilename(list) : cur))
    } catch (err) {
      setSaveSpecError(err instanceof ApiError ? err.message : '读取仓库已有 Spec 列表失败')
    } finally {
      setLoadingSpecs(false)
    }
  }

  const handleConfirmWriteSpec = async () => {
    if (!selectedAssistant) return
    const targetPath = sessionWorkspacePath.trim()
    const targetSpecDir = sessionSpecDir.trim()
    if (!targetPath) {
      setSaveSpecError('请先填写目标代码仓库或目录路径')
      return
    }
    if (!specFilename.trim()) {
      setSaveSpecError('请填写 Spec 文件名（例如 001-feature.md）')
      return
    }
    if (!specContent.trim()) {
      setSaveSpecError('Spec 正文不能为空')
      return
    }
    setWritingSpec(true)
    setSaveSpecError('')
    setSavedSpecResult(null)
    try {
      if (activeSessionId) {
        const saved = await persistSessionWorkspace(sessionWorkerId, targetPath, targetSpecDir)
        if (!saved) {
          setSaveSpecError('保存会话绑定目录失败，已中止写入')
          return
        }
      }
      const res = await api.writeAssistantSpec(selectedAssistant.id, {
        session_id: activeSessionId,
        worker_id: sessionWorkerId,
        workspace_path: targetPath,
        spec_dir: targetSpecDir,
        filename: specFilename.trim(),
        content: specContent,
      })
      setSavedSpecResult(res)
      const refreshed = await api
        .listAssistantSpecs(selectedAssistant.id, {
          session_id: activeSessionId,
          workspace_path: targetPath,
          spec_dir: targetSpecDir,
        })
        .catch(() => null)
      if (refreshed) {
        setExistingSpecs(refreshed.items || [])
      }
    } catch (err) {
      setSaveSpecError(err instanceof ApiError ? err.message : '写入 Spec 文件失败')
    } finally {
      setWritingSpec(false)
    }
  }

  const openCreateModal = () => {
    setEditingId(null)
    setEditingKey('')
    setForm(structuredClone(EMPTY_FORM))
    setModalError('')
    setModalOpen(true)
  }

  const openEditModal = (a: AssistantDTO) => {
    setEditingId(a.id)
    setEditingKey(a.key)
    // R28: 完整保留原有 provider（含 huggingface）、api_key_env、temperature、max_tokens 等未在简版表单展示的字段。
    setForm({
      name: a.name,
      description: a.description,
      provider: a.provider,
      base_url: a.base_url || '',
      model: a.model,
      api_key: '',
      clear_api_key: false,
      api_key_env: a.api_key_env || '',
      temperature: a.temperature,
      max_tokens: a.max_tokens,
      system_prompt: a.system_prompt || '',
      workspace_path: a.workspace_path || '',
      spec_dir: a.spec_dir || 'docs/specs',
      skill_keys: a.skill_keys || [],
    })
    setModalError('')
    setModalOpen(true)
  }

  const toggleSkill = (key: string) => {
    setForm((prev) => {
      const has = prev.skill_keys.includes(key)
      return {
        ...prev,
        skill_keys: has ? prev.skill_keys.filter((k) => k !== key) : [...prev.skill_keys, key],
      }
    })
  }

  const handleSaveAssistant = async () => {
    if (!form.name.trim()) {
      setModalError('请填写 AI 小助手名称')
      return
    }
    if (!form.model.trim()) {
      setModalError('请填写 Model ID')
      return
    }
    setSaving(true)
    setModalError('')
    try {
      let saved: AssistantDTO
      if (editingId) {
        saved = await api.updateAssistant(editingId, {
          name: form.name.trim(),
          description: form.description,
          provider: form.provider,
          base_url: form.base_url,
          model: form.model,
          api_key: form.api_key || undefined,
          clear_api_key: form.clear_api_key,
          api_key_env: form.api_key_env,
          temperature: form.temperature,
          max_tokens: form.max_tokens,
          system_prompt: form.system_prompt,
          workspace_path: form.workspace_path?.trim() || '',
          spec_dir: form.spec_dir?.trim() || 'docs/specs',
          skill_keys: form.skill_keys,
        })
      } else {
        saved = await api.createAssistant({
          ...form,
          name: form.name.trim(),
          api_key_env: '',
          workspace_path: form.workspace_path?.trim() || '',
          spec_dir: form.spec_dir?.trim() || 'docs/specs',
        })
      }
      setModalOpen(false)
      await loadAssistants(saved.id)
    } catch (err) {
      setModalError(err instanceof ApiError ? err.message : '保存小助手失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="flex h-full min-h-0 bg-slate-50">
      {/* 左侧单栏：平台 AI 小助手摘要（多助手时支持切换） + 多会话列表 */}
      <aside className="flex w-64 shrink-0 flex-col border-r border-slate-200 bg-slate-50/70">
        <div className="border-b border-slate-200 bg-white p-3.5">
          <div className="flex items-center justify-between gap-2">
            <div className="flex min-w-0 items-center gap-1.5 text-sm font-bold text-slate-900">
              <Sparkles className="h-4 w-4 shrink-0 text-purple-600" />
              <span className="truncate">{selectedAssistant ? selectedAssistant.name : 'AI 小助手'}</span>
            </div>
            {selectedAssistant ? (
              <button
                type="button"
                onClick={() => openEditModal(selectedAssistant)}
                className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-slate-200 bg-white px-2 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50"
                title="配置小助手"
              >
                <Settings className="h-3.5 w-3.5" />
                配置
              </button>
            ) : (
              <button
                type="button"
                onClick={openCreateModal}
                className="inline-flex shrink-0 items-center gap-1 rounded-lg bg-indigo-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-indigo-700"
              >
                <Settings className="h-3.5 w-3.5" />
                去配置
              </button>
            )}
          </div>
          {assistants.length > 1 && selectedAssistant && (
            <div className="mt-2">
              <select
                aria-label="切换 AI 小助手"
                value={selectedAssistant.id}
                onChange={(e) => setSelectedAssistantId(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-200 bg-slate-50 px-2 py-1 text-xs text-slate-700 focus:border-indigo-500 focus:outline-none"
              >
                {assistants.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name} ({a.model})
                  </option>
                ))}
              </select>
            </div>
          )}
          {selectedAssistant && (
            <div className="mt-2 flex flex-wrap items-center gap-1.5 text-[10px]">
              <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-slate-600">
                {selectedAssistant.model}
              </span>
              {selectedAssistant.has_api_key && (
                <span className="inline-flex items-center gap-0.5 rounded bg-emerald-50 px-1.5 py-0.5 font-mono text-emerald-700">
                  <KeyRound className="h-2.5 w-2.5" />
                  {selectedAssistant.api_key_masked}
                </span>
              )}
              {selectedAssistant.skill_keys?.length > 0 && (
                <span className="rounded bg-purple-50 px-1.5 py-0.5 text-purple-700">
                  {selectedAssistant.skill_keys.length} Skills
                </span>
              )}
            </div>
          )}
        </div>

        <div className="flex items-center justify-between border-b border-slate-200 bg-white/80 px-3.5 py-2.5">
          <span className="text-xs font-semibold uppercase tracking-wide text-slate-500">对话会话</span>
          <button
            type="button"
            disabled={!selectedId}
            onClick={() => void handleCreateSession()}
            className="inline-flex items-center gap-1 rounded-md border border-indigo-200 bg-indigo-50 px-2 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100 disabled:opacity-40"
          >
            <MessageSquarePlus className="h-3.5 w-3.5" />
            新对话
          </button>
        </div>

        <div className="flex-1 space-y-1 overflow-y-auto p-2.5">
          {sessions.length === 0 ? (
            <div className="px-2 py-8 text-center text-xs text-slate-400">
              {selectedId ? '发送消息将自动创建新会话' : '请先配置平台 AI 小助手'}
            </div>
          ) : (
            sessions.map((s) => {
              const active = s.id === activeSessionId
              return (
                <div
                  key={s.id}
                  onClick={() => setActiveSessionId(s.id)}
                  className={`group flex cursor-pointer items-center justify-between rounded-lg px-2.5 py-2 text-xs transition ${
                    active ? 'bg-white font-medium text-indigo-700 shadow-2xs ring-1 ring-indigo-200' : 'text-slate-600 hover:bg-white/70'
                  }`}
                >
                  <div className="flex min-w-0 items-center gap-1.5">
                    <MessageSquare className="h-3.5 w-3.5 shrink-0 opacity-60" />
                    <span className="truncate">{s.title}</span>
                  </div>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation()
                      void handleDeleteSession(s.id)
                    }}
                    className="rounded p-0.5 text-slate-400 opacity-0 hover:text-rose-600 group-hover:opacity-100"
                    title="删除会话"
                  >
                    <Trash2 className="h-3 w-3" />
                  </button>
                </div>
              )
            })
          )}
        </div>
      </aside>

      {/* 右侧主区：独立聊天窗口 */}
      <section className="flex min-w-0 flex-1 flex-col bg-white">
        {selectedAssistant ? (
          <>
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 px-5 py-3">
              <div>
                <div className="flex items-center gap-2">
                  <span className="text-sm font-bold text-slate-900">{selectedAssistant.name}</span>
                  <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-600">
                    key: {selectedAssistant.key}
                  </span>
                </div>
                <div className="mt-0.5 flex flex-wrap items-center gap-2 text-xs text-slate-500">
                  <span>{selectedAssistant.provider} · {selectedAssistant.model}</span>
                  {selectedAssistant.skill_keys?.length > 0 && (
                    <span className="inline-flex items-center gap-1 text-purple-600">
                      <BookOpen className="h-3 w-3" />
                      已挂载 {selectedAssistant.skill_keys.join(', ')}
                    </span>
                  )}
                </div>
              </div>
              <div className="flex items-center gap-3">
                <label className="inline-flex cursor-pointer items-center gap-1.5 text-xs text-slate-600">
                  <input
                    type="checkbox"
                    checked={useStream}
                    onChange={(e) => setUseStream(e.target.checked)}
                    className="rounded border-slate-300 text-indigo-600"
                  />
                  实时流式 (SSE)
                </label>
                <button
                  type="button"
                  onClick={() => void openSaveSpecModal()}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-700"
                >
                  <FilePlus2 className="h-3.5 w-3.5" />
                  写入 Spec 到仓库
                </button>
              </div>
            </div>

            {/* 会话级节点与仓库目录绑定栏 */}
            <div className="flex flex-wrap items-center gap-2 border-b border-slate-200 bg-slate-50/80 px-5 py-2 text-xs">
              <span className="inline-flex shrink-0 items-center gap-1 font-medium text-slate-600">
                <Server className="h-3.5 w-3.5 text-indigo-500" />
                节点
              </span>
              <select
                aria-label="选择会话节点"
                value={sessionWorkerId ?? ''}
                onChange={(e) => {
                  const wid = e.target.value ? Number(e.target.value) : null
                  setSessionWorkerId(wid)
                  void persistSessionWorkspace(wid, sessionWorkspacePath, sessionSpecDir)
                }}
                className="rounded-lg border border-slate-200 bg-white px-2.5 py-1 text-xs text-slate-700 focus:border-indigo-500 focus:outline-none"
              >
                <option value="">选择节点...</option>
                {workers.map((w) => (
                  <option key={w.id} value={w.id} disabled={!w.is_builtin}>
                    {w.name} ({w.status}){!w.is_builtin ? ' · 远程节点暂不支持写 Spec' : ''}
                  </option>
                ))}
              </select>

              <span className="inline-flex shrink-0 items-center gap-1 font-medium text-slate-600">
                <FolderGit2 className="h-3.5 w-3.5 text-sky-600" />
                仓库目录
              </span>
              <input
                aria-label="会话仓库目录"
                value={sessionWorkspacePath}
                onChange={(e) => setSessionWorkspacePath(e.target.value)}
                onBlur={() => void persistSessionWorkspace(sessionWorkerId, sessionWorkspacePath, sessionSpecDir)}
                placeholder="例如 /Users/dev/code/my-project"
                className="min-w-[240px] flex-1 rounded-lg border border-slate-200 bg-white px-2.5 py-1 font-mono text-xs text-slate-800 focus:border-indigo-500 focus:outline-none"
              />

              <span className="shrink-0 text-slate-500">Spec 目录</span>
              <input
                aria-label="会话 Spec 子目录"
                value={sessionSpecDir}
                onChange={(e) => setSessionSpecDir(e.target.value)}
                onBlur={() => void persistSessionWorkspace(sessionWorkerId, sessionWorkspacePath, sessionSpecDir)}
                placeholder={defaultSpecDir}
                className="w-32 rounded-lg border border-slate-200 bg-white px-2.5 py-1 font-mono text-xs text-slate-800 focus:border-indigo-500 focus:outline-none"
              />
            </div>

            {error && (
              <div className="border-b border-rose-200 bg-rose-50 px-5 py-2 text-xs text-rose-700">{error}</div>
            )}

            <div className="flex-1 space-y-4 overflow-y-auto p-5">
              {messages.length === 0 && !isCurrentSessionSending ? (
                <div className="mx-auto mt-16 max-w-md text-center">
                  <div className="mx-auto flex h-12 w-12 items-center justify-center rounded-2xl bg-purple-100 text-purple-600">
                    <Sparkles className="h-6 w-6" />
                  </div>
                  <h2 className="mt-3 text-base font-bold text-slate-800">与「{selectedAssistant.name}」聊需求、写 Spec</h2>
                  <p className="mt-1 text-xs text-slate-500">
                    支持实时流式输出与思考过程 / 工具调用轨迹展示；通过 Grill-me 对齐需求并生成 Spec 后，点击「写入 Spec 到仓库」即可直接落盘到绑定的代码仓库目录，后续由 Workflow 独立读取执行。
                  </p>
                </div>
              ) : (
                <>
                  {messages.map((m) => (
                    <div key={m.id} className={`flex ${m.role === 'user' ? 'justify-end' : 'justify-start'}`}>
                      <div
                        className={`max-w-3xl rounded-2xl px-4 py-3 text-sm ${
                          m.role === 'user'
                            ? 'bg-indigo-600 text-white'
                            : 'border border-slate-200 bg-slate-50 text-slate-800'
                        }`}
                      >
                        {m.role === 'user' ? (
                          <div className="whitespace-pre-wrap">{m.content}</div>
                        ) : (
                          <div>
                            {m.thinking && <ThinkingBlock thinking={m.thinking} />}
                            <ToolCallsBlock toolCalls={m.tool_calls} />
                            <div className="markdown-body text-sm text-slate-800">
                              <ReactMarkdown remarkPlugins={[remarkGfm]}>{m.content}</ReactMarkdown>
                            </div>
                            <div className="mt-2.5 flex justify-end border-t border-slate-200/70 pt-2">
                              <button
                                type="button"
                                onClick={() => void openSaveSpecModal(m.content)}
                                className="inline-flex items-center gap-1 rounded-md border border-emerald-200 bg-emerald-50 px-2 py-1 text-[11px] font-medium text-emerald-700 hover:bg-emerald-100"
                              >
                                <FilePlus2 className="h-3 w-3" />
                                写入此 Spec 到仓库
                              </button>
                            </div>
                          </div>
                        )}
                      </div>
                    </div>
                  ))}
                  {isCurrentSessionSending && (
                    <div className="flex justify-start">
                      <div className="max-w-3xl rounded-2xl border border-indigo-200 bg-indigo-50/30 px-4 py-3 text-sm text-slate-800">
                        {isLiveStreaming && activeStream ? (
                          <div>
                            {activeStream.thinking && (
                              <ThinkingBlock thinking={activeStream.thinking} streaming={activeStream.reply === ''} />
                            )}
                            <ToolCallsBlock toolCalls={activeStream.toolCalls} />
                            {activeStream.reply && (
                              <div className="markdown-body text-sm text-slate-800">
                                <ReactMarkdown remarkPlugins={[remarkGfm]}>{activeStream.reply}</ReactMarkdown>
                              </div>
                            )}
                          </div>
                        ) : (
                          <div className="flex items-center gap-2 text-xs text-indigo-700">
                            <span className="h-2 w-2 animate-ping rounded-full bg-indigo-500" />
                            模型正在建立流式连接并开始思考...
                          </div>
                        )}
                      </div>
                    </div>
                  )}
                </>
              )}
              <div ref={bottomRef} />
            </div>

            <div className="border-t border-slate-200 bg-white p-4">
              <div className="mx-auto flex max-w-4xl items-end gap-2">
                <textarea
                  rows={2}
                  value={input}
                  onChange={(e) => setInput(e.target.value)}
                  onKeyDown={handleKeyDown}
                  placeholder="输入消息，Enter 发送，Shift+Enter 换行..."
                  className="flex-1 resize-none rounded-xl border border-slate-300 px-3.5 py-2.5 text-sm focus:border-indigo-500 focus:outline-none"
                />
                <button
                  type="button"
                  disabled={isCurrentSessionSending || !input.trim()}
                  onClick={() => void handleSend()}
                  className="inline-flex h-11 items-center gap-1.5 rounded-xl bg-indigo-600 px-4 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
                >
                  <Send className="h-4 w-4" />
                  {isCurrentSessionSending ? '生成中' : '发送'}
                </button>
              </div>
            </div>
          </>
        ) : (
          <div className="flex flex-1 flex-col items-center justify-center p-8 text-center">
            <Sparkles className="h-10 w-10 text-purple-300" />
            <div className="mt-3 text-sm font-semibold text-slate-700">配置平台 AI 小助手</div>
            <p className="mt-1 max-w-sm text-xs text-slate-500">
              配置模型 Endpoint 与 API Key，即可在会话中选择节点与仓库目录，通过 Grill-me 深度访谈产出 Spec 并直接写入仓库。
            </p>
            <button
              type="button"
              onClick={openCreateModal}
              className="mt-4 inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700"
            >
              <Settings className="h-4 w-4" />
              配置 AI 小助手
            </button>
          </div>
        )}
      </section>

      {/* 「写入 Spec 到仓库」弹窗 */}
      {saveSpecOpen && selectedAssistant && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[88vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <h2 className="flex items-center gap-2 text-base font-bold text-slate-900">
                <FilePlus2 className="h-4 w-4 text-emerald-600" />
                写入 Spec 到绑定代码仓库
              </h2>
              <button type="button" onClick={() => setSaveSpecOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>
            {saveSpecError && (
              <div
                role="alert"
                className="shrink-0 border-b border-rose-200 bg-rose-50 px-6 py-2.5 text-xs font-medium text-rose-700"
              >
                {saveSpecError}
              </div>
            )}
            {savedSpecResult && (
              <div className="shrink-0 flex items-center gap-2 border-b border-emerald-200 bg-emerald-50 px-6 py-2.5 text-xs font-medium text-emerald-800">
                <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-600" />
                <span>
                  已成功写入 <span className="font-mono font-bold">{savedSpecResult.relative_path}</span>（
                  {savedSpecResult.bytes_written} bytes）
                </span>
              </div>
            )}
            <div className="flex-1 space-y-4 overflow-y-auto p-6 text-sm">
              <div className="rounded-xl border border-sky-200 bg-sky-50/70 p-3.5 space-y-2.5 text-xs">
                <div className="font-semibold text-sky-900">目标节点与仓库目录：</div>
                <div className="grid gap-2.5 sm:grid-cols-3">
                  <div>
                    <label className="mb-1 block text-[11px] font-medium text-slate-600">节点</label>
                    <select
                      aria-label="写入 Spec 目标节点"
                      value={sessionWorkerId ?? ''}
                      onChange={(e) => setSessionWorkerId(e.target.value ? Number(e.target.value) : null)}
                      className="w-full rounded-lg border border-sky-200 bg-white px-2.5 py-1.5 text-xs"
                    >
                      <option value="">选择节点...</option>
                      {workers.map((w) => (
                        <option key={w.id} value={w.id} disabled={!w.is_builtin}>
                          {w.name} ({w.status}){!w.is_builtin ? ' · 远程节点暂不支持写 Spec' : ''}
                        </option>
                      ))}
                    </select>
                  </div>
                  <div className="sm:col-span-2">
                    <label className="mb-1 block text-[11px] font-medium text-slate-600">仓库/目录路径 *</label>
                    <input
                      value={sessionWorkspacePath}
                      onChange={(e) => setSessionWorkspacePath(e.target.value)}
                      placeholder="例如 /Users/dev/code/my-project"
                      className="w-full rounded-lg border border-sky-200 bg-white px-2.5 py-1.5 font-mono text-xs"
                    />
                  </div>
                </div>
                <div className="font-mono text-[11px] text-sky-800 break-all">
                  写入路径：{sessionWorkspacePath || '<请填写目录>'} / {sessionSpecDir || defaultSpecDir} / {specFilename || '...'}
                </div>
              </div>

              {loadingSpecs ? (
                <div className="text-xs text-slate-400">正在扫描仓库已有 Spec 文件...</div>
              ) : existingSpecs.length > 0 ? (
                <div>
                  <div className="mb-1 text-xs font-medium text-slate-600">仓库已有 Spec（点击可覆盖同名文件）：</div>
                  <div className="flex flex-wrap gap-1.5">
                    {existingSpecs.map((item) => (
                      <button
                        key={item.relative_path}
                        type="button"
                        onClick={() => setSpecFilename(item.name)}
                        className="rounded-md border border-slate-200 bg-slate-50 px-2 py-0.5 font-mono text-[11px] text-slate-700 hover:border-indigo-300 hover:bg-indigo-50"
                      >
                        {item.name}
                      </button>
                    ))}
                  </div>
                </div>
              ) : null}

              <div className="grid gap-3 sm:grid-cols-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">Spec 子目录</label>
                  <input
                    value={sessionSpecDir}
                    onChange={(e) => setSessionSpecDir(e.target.value)}
                    placeholder="docs/specs"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs focus:border-emerald-500 focus:outline-none"
                  />
                </div>
                <div className="sm:col-span-2">
                  <label className="mb-1 block text-xs font-medium text-slate-700">Spec 文件名 *</label>
                  <input
                    value={specFilename}
                    onChange={(e) => setSpecFilename(e.target.value)}
                    placeholder="例如 001-notifications.md"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs focus:border-emerald-500 focus:outline-none"
                  />
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Spec 内容（可微调后写入仓库）*</label>
                <textarea
                  rows={11}
                  value={specContent}
                  onChange={(e) => setSpecContent(e.target.value)}
                  placeholder="# Spec ..."
                  className="w-full rounded-lg border border-slate-300 p-3 font-mono text-xs focus:border-emerald-500 focus:outline-none"
                />
              </div>
            </div>
            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setSaveSpecOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600"
              >
                关闭
              </button>
              <button
                type="button"
                disabled={writingSpec || !sessionWorkspacePath.trim() || !specFilename.trim() || !specContent.trim()}
                onClick={() => void handleConfirmWriteSpec()}
                className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-4 py-2 text-sm font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
              >
                <FilePlus2 className="h-4 w-4" />
                {writingSpec ? '写入中...' : '确认写入仓库'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* 新建 / 编辑 AI 小助手弹窗 */}
      {modalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[90vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <div className="flex items-center gap-2">
                <h2 className="text-base font-bold text-slate-900">{editingId ? '编辑 AI 小助手' : '新建平台 AI 小助手'}</h2>
                {editingKey && (
                  <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-500">
                    ID: {editingKey}
                  </span>
                )}
              </div>
              <button type="button" onClick={() => setModalOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>

            {modalError && (
              <div
                role="alert"
                className="shrink-0 border-b border-rose-200 bg-rose-50 px-6 py-2.5 text-xs font-medium text-rose-700"
              >
                {modalError}
              </div>
            )}

            <div className="flex-1 space-y-4 overflow-y-auto p-6 text-sm">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">小助手名称 *</label>
                <input
                  value={form.name}
                  onChange={(e) => setForm((p) => ({ ...p, name: e.target.value }))}
                  placeholder="如 需求分析小助手"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs"
                />
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">协议类型 (Provider) *</label>
                  <select
                    value={form.provider}
                    onChange={(e) => setForm((p) => ({ ...p, provider: e.target.value as ModelProvider }))}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                  >
                    <option value="openai_compatible">openai_compatible (OpenAI/DeepSeek/vLLM)</option>
                    <option value="anthropic">anthropic (Claude API)</option>
                    {form.provider === 'huggingface' && <option value="huggingface">huggingface (已配置)</option>}
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-700">Model ID *</label>
                  <input
                    value={form.model}
                    onChange={(e) => setForm((p) => ({ ...p, model: e.target.value }))}
                    placeholder="如 gpt-4o-mini / deepseek-reasoner / claude-sonnet-4-20250514"
                    className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                  />
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Endpoint (Base URL)</label>
                <input
                  value={form.base_url || ''}
                  onChange={(e) => setForm((p) => ({ ...p, base_url: e.target.value }))}
                  placeholder="https://api.openai.com/v1"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                />
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <label className="text-xs font-medium text-slate-700">API Key</label>
                  {editingId && (
                    <label className="inline-flex items-center gap-1 text-[11px] text-rose-600">
                      <input
                        type="checkbox"
                        checked={Boolean(form.clear_api_key)}
                        onChange={(e) => setForm((p) => ({ ...p, clear_api_key: e.target.checked, api_key: '' }))}
                      />
                      清空已存密钥
                    </label>
                  )}
                </div>
                <input
                  type="password"
                  value={form.api_key || ''}
                  onChange={(e) => setForm((p) => ({ ...p, api_key: e.target.value, clear_api_key: false }))}
                  placeholder={editingId ? '留空保持原有密钥；输入新值则更新' : '输入 API Key（如 sk-...）'}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">
                  绑定平台 Skills（多选，默认已启用 Grill-me 深度需求访谈）
                </label>
                <div className="flex flex-wrap gap-2 rounded-lg border border-slate-200 p-2.5">
                  {[
                    BUILTIN_GRILL_ME_SKILL,
                    ...skills.filter((sk) => sk.key !== BUILTIN_GRILL_ME_SKILL.key),
                  ].map((sk) => {
                    const active = form.skill_keys.includes(sk.key)
                    return (
                      <button
                        key={sk.key}
                        type="button"
                        onClick={() => toggleSkill(sk.key)}
                        className={`rounded-lg border px-2.5 py-1 text-xs font-medium ${
                          active
                            ? 'border-purple-500 bg-purple-50 text-purple-700'
                            : 'border-slate-200 bg-white text-slate-600 hover:bg-slate-50'
                        }`}
                      >
                        {sk.name} ({sk.key})
                      </button>
                    )
                  })}
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">System Prompt</label>
                <textarea
                  rows={4}
                  value={form.system_prompt}
                  onChange={(e) => setForm((p) => ({ ...p, system_prompt: e.target.value }))}
                  className="w-full rounded-lg border border-slate-300 p-2.5 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </div>

            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setModalOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600"
              >
                取消
              </button>
              <button
                type="button"
                disabled={saving}
                onClick={() => void handleSaveAssistant()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {saving ? '保存中...' : '保存 AI 小助手'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
