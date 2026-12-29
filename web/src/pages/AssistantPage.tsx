import {
  ArrowRight,
  BookOpen,
  Brain,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  FileCode2,
  FilePlus2,
  FolderGit2,
  KeyRound,
  MessageSquare,
  MessageSquarePlus,
  PanelRightClose,
  PanelRightOpen,
  RefreshCw,
  Send,
  Settings,
  Sparkles,
  Square,
  Terminal,
  Trash2,
  Wrench,
  X,
} from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from 'react'
import ReactMarkdown from 'react-markdown'
import { useNavigate } from 'react-router-dom'
import remarkGfm from 'remark-gfm'
import { api, ApiError, getStoredUser } from '../api/client'
import type {
  AssistantConfigDTO,
  AssistantConfigUpdatePayload,
  AssistantMessageDTO,
  AssistantMode,
  AssistantSessionDTO,
  ModelProvider,
  ProjectDTO,
  ProjectSpecItemDTO,
  SkillDTO,
  StandardCLIType,
  ToolCallDTO,
} from '../types/workflow'

const BUILTIN_GRILL_ME_SKILL: Pick<SkillDTO, 'key' | 'name'> = {
  key: 'grill-me',
  name: 'Grill-me 深度需求访谈与 Spec 对齐',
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
        {open ? (
          <ChevronDown className="h-3.5 w-3.5 text-amber-700" />
        ) : (
          <ChevronRight className="h-3.5 w-3.5 text-amber-700" />
        )}
      </button>
      {open && (
        <div className="max-h-64 overflow-y-auto whitespace-pre-wrap border-t border-amber-200/60 px-3 py-2.5 font-mono text-[11px] leading-relaxed text-amber-950/80">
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
          // keep raw fragment
        }
        return (
          <div
            key={tc.id || `${tc.name}-${idx}`}
            className="overflow-hidden rounded-xl border border-sky-200 bg-sky-50/60 text-xs"
          >
            <button
              type="button"
              onClick={() => setExpandedIdx((prev) => ({ ...prev, [idx]: !prev[idx] }))}
              className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left font-medium text-sky-900 hover:bg-sky-100/50"
            >
              <span className="inline-flex items-center gap-1.5 font-mono">
                <Wrench className="h-3.5 w-3.5 text-sky-600" />
                工具调用：{tc.name}
                {tc.result && (
                  <span className="rounded bg-emerald-100 px-1.5 py-0.5 text-[10px] font-normal text-emerald-700">
                    已返回
                  </span>
                )}
              </span>
              {isOpen ? (
                <ChevronDown className="h-3.5 w-3.5 text-sky-700" />
              ) : (
                <ChevronRight className="h-3.5 w-3.5 text-sky-700" />
              )}
            </button>
            {isOpen && (
              <div className="space-y-2 border-t border-sky-200/60 bg-white/70 px-3 py-2 font-mono text-[11px] text-slate-700">
                {formattedArgs && (
                  <div>
                    <div className="mb-0.5 text-[10px] font-semibold uppercase text-slate-400">Arguments</div>
                    <pre className="max-h-40 overflow-auto rounded bg-slate-900 p-2 text-[11px] text-sky-200">
                      {formattedArgs}
                    </pre>
                  </div>
                )}
                {tc.result && (
                  <div>
                    <div className="mb-0.5 text-[10px] font-semibold uppercase text-slate-400">Result</div>
                    <pre className="max-h-40 overflow-auto rounded bg-slate-100 p-2 text-[11px] text-slate-700">
                      {tc.result}
                    </pre>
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
  const navigate = useNavigate()
  const currentUser = getStoredUser()
  const isAdmin = currentUser?.role === 'admin'

  const [config, setConfig] = useState<AssistantConfigDTO | null>(null)
  const [skills, setSkills] = useState<SkillDTO[]>([])
  const [projects, setProjects] = useState<ProjectDTO[]>([])
  const [sessions, setSessions] = useState<AssistantSessionDTO[]>([])
  const [activeSessionId, setActiveSessionId] = useState<number | null>(null)
  const [messages, setMessages] = useState<AssistantMessageDTO[]>([])

  // 当前会话绑定的项目与可选 Spec 子目录
  const [sessionProjectId, setSessionProjectId] = useState<number | null>(null)
  const [sessionSpecDir, setSessionSpecDir] = useState('')

  const [input, setInput] = useState('')
  const [useStream, setUseStream] = useState(true)
  const [streamsBySession, setStreamsBySession] = useState<Record<number, SessionStreamState>>({})
  const abortControllersRef = useRef<Record<number, AbortController>>({})
  const [error, setError] = useState('')

  const activeSessionIdRef = useRef<number | null>(null)
  const sessionsRef = useRef<AssistantSessionDTO[]>([])
  const loadMsgSeqRef = useRef(0)
  const skipNextFetchSessionRef = useRef<number | null>(null)
  const bottomRef = useRef<HTMLDivElement>(null)

  // 全局单实例配置弹窗（仅 admin 可写）
  const [configModalOpen, setConfigModalOpen] = useState(false)
  const [formMode, setFormMode] = useState<AssistantMode>('cli')
  const [formName, setFormName] = useState('')
  const [formCLIType, setFormCLIType] = useState<StandardCLIType>('claude')
  const [formExtraArgsText, setFormExtraArgsText] = useState('')
  const [formProvider, setFormProvider] = useState<ModelProvider>('openai_compatible')
  const [formModel, setFormModel] = useState('')
  const [formBaseURL, setFormBaseURL] = useState('')
  const [formAPIKey, setFormAPIKey] = useState('')
  const [formClearAPIKey, setFormClearAPIKey] = useState(false)
  const [formAPIKeyEnv, setFormAPIKeyEnv] = useState('')
  const [formSystemPrompt, setFormSystemPrompt] = useState('')
  const [formSkillKeys, setFormSkillKeys] = useState<string[]>([BUILTIN_GRILL_ME_SKILL.key])
  const [savingConfig, setSavingConfig] = useState(false)
  const [modalError, setModalError] = useState('')

  // 右侧项目 Spec 浏览抽屉（经 Spec 007 代理本地/远程 Worker）
  const [specsDrawerOpen, setSpecsDrawerOpen] = useState(false)
  const [projectSpecs, setProjectSpecs] = useState<ProjectSpecItemDTO[]>([])
  const [loadingSpecs, setLoadingSpecs] = useState(false)
  const [previewSpec, setPreviewSpec] = useState<{ path: string; content: string } | null>(null)

  // 保存 Spec 到绑定项目仓库弹窗（Spec 007）
  const [saveSpecOpen, setSaveSpecOpen] = useState(false)
  const [specFilename, setSpecFilename] = useState('001-spec.md')
  const [specContent, setSpecContent] = useState('')
  const [writingSpec, setWritingSpec] = useState(false)
  const [saveSpecError, setSaveSpecError] = useState('')
  const [savedSpecPath, setSavedSpecPath] = useState('')

  useEffect(() => {
    sessionsRef.current = sessions
  }, [sessions])

  const loadBootstrap = useCallback(async () => {
    try {
      const [cfg, sessRes, skillRes, projRes] = await Promise.all([
        api.getAssistantConfig(),
        api.listAssistantSessions(),
        api.listAllSkills().catch(() => ({ items: [], total: 0 })),
        api.listProjects().catch(() => ({ items: [], total: 0 })),
      ])
      setConfig(cfg)
      setSkills(skillRes.items || [])
      setProjects(projRes.items || [])
      const sessList = sessRes.items || []
      setSessions(sessList)
      setActiveSessionId((prev) => {
        if (prev && sessList.some((s) => s.id === prev)) return prev
        return sessList[0]?.id ?? null
      })
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '加载需求小助手失败')
    }
  }, [])

  useEffect(() => {
    void loadBootstrap()
  }, [loadBootstrap])

  // 切换会话时同步绑定的 Project 与 spec_dir
  useEffect(() => {
    const sess = sessionsRef.current.find((s) => s.id === activeSessionId)
    if (sess) {
      setSessionProjectId(sess.project_id ?? null)
      setSessionSpecDir(sess.spec_dir || '')
    } else {
      setSessionProjectId((prev) => prev ?? projects[0]?.id ?? null)
      setSessionSpecDir('')
    }
  }, [activeSessionId, sessions.length, projects])

  // 加载当前会话消息历史
  useEffect(() => {
    activeSessionIdRef.current = activeSessionId
    if (!activeSessionId) {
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
      .listAssistantMessages(targetSid)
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
  }, [activeSessionId])

  const activeSession = sessions.find((s) => s.id === activeSessionId) || null
  const boundProject = sessionProjectId ? projects.find((p) => p.id === sessionProjectId) || null : null
  const activeStream = activeSessionId ? streamsBySession[activeSessionId] : undefined
  const activeSending = Boolean(activeStream)

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [messages.length, activeStream?.reply, activeStream?.thinking, activeStream?.toolCalls.length])

  const refreshProjectSpecs = useCallback(async (projectId: number | null, overrideSpecDir?: string) => {
    if (!projectId) {
      setProjectSpecs([])
      return
    }
    setLoadingSpecs(true)
    try {
      const res = await api.listProjectSpecs(projectId, overrideSpecDir?.trim() || undefined)
      setProjectSpecs(res.items || [])
    } catch {
      setProjectSpecs([])
    } finally {
      setLoadingSpecs(false)
    }
  }, [])

  useEffect(() => {
    if (specsDrawerOpen && sessionProjectId) {
      void refreshProjectSpecs(sessionProjectId, sessionSpecDir)
    }
  }, [specsDrawerOpen, sessionProjectId, sessionSpecDir, refreshProjectSpecs])

  const openConfigModal = () => {
    if (!config) return
    setFormMode(config.mode)
    setFormName(config.name)
    setFormCLIType(config.cli_type || 'claude')
    setFormExtraArgsText((config.extra_args || []).join(' '))
    setFormProvider(config.provider || 'openai_compatible')
    setFormModel(config.model || 'gpt-4o-mini')
    setFormBaseURL(config.base_url || 'https://api.openai.com/v1')
    setFormAPIKey('')
    setFormClearAPIKey(false)
    setFormAPIKeyEnv(config.api_key_env || '')
    setFormSystemPrompt(config.system_prompt || '')
    setFormSkillKeys(config.skill_keys || [BUILTIN_GRILL_ME_SKILL.key])
    setModalError('')
    setConfigModalOpen(true)
  }

  const handleSaveConfig = async () => {
    setModalError('')
    if (!formName.trim()) {
      setModalError('请填写需求小助手名称')
      return
    }
    if (formMode === 'llm_api' && !formModel.trim()) {
      setModalError('LLM API 模式下请填写模型 ID')
      return
    }
    setSavingConfig(true)
    try {
      const extraArgs = formExtraArgsText
        .split(/[\s\n]+/)
        .map((s) => s.trim())
        .filter(Boolean)
      const payload: AssistantConfigUpdatePayload = {
        mode: formMode,
        name: formName.trim(),
        system_prompt: formSystemPrompt,
        skill_keys: formSkillKeys,
      }
      if (formMode === 'cli') {
        payload.cli_type = formCLIType
        payload.extra_args = extraArgs
      } else {
        payload.provider = formProvider
        payload.model = formModel.trim()
        payload.base_url = formBaseURL.trim()
        payload.api_key_env = formAPIKeyEnv.trim()
        payload.clear_api_key = formClearAPIKey
        if (!formClearAPIKey && formAPIKey.trim()) {
          payload.api_key = formAPIKey.trim()
        }
      }
      const updated = await api.updateAssistantConfig(payload)
      setConfig(updated)
      setConfigModalOpen(false)
    } catch (err) {
      setModalError(err instanceof ApiError ? err.message : '保存配置失败')
    } finally {
      setSavingConfig(false)
    }
  }

  const toggleSkillKey = (key: string) => {
    setFormSkillKeys((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]))
  }

  const handleCreateSession = async () => {
    setError('')
    try {
      const created = await api.createAssistantSession({
        title: '新对话',
        project_id: sessionProjectId,
        spec_dir: sessionProjectId ? sessionSpecDir.trim() || undefined : undefined,
      })
      setSessions((prev) => [created, ...prev])
      setActiveSessionId(created.id)
      setMessages([])
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '新建会话失败')
    }
  }

  const handleDeleteSession = async (sessionId: number) => {
    setError('')
    abortControllersRef.current[sessionId]?.abort()
    try {
      await api.deleteAssistantSession(sessionId)
      const next = sessions.filter((s) => s.id !== sessionId)
      setSessions(next)
      if (activeSessionId === sessionId) {
        setActiveSessionId(next[0]?.id ?? null)
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '删除会话失败')
    }
  }

  const persistSessionBinding = async (nextProjectId: number | null, nextSpecDir: string) => {
    setSessionProjectId(nextProjectId)
    const effectiveSD = nextProjectId ? nextSpecDir.trim() : ''
    setSessionSpecDir(effectiveSD)
    if (!activeSessionId) return
    setError('')
    try {
      const updated = await api.updateAssistantSession(activeSessionId, {
        project_id: nextProjectId,
        spec_dir: effectiveSD,
      })
      setSessions((prev) => prev.map((s) => (s.id === updated.id ? updated : s)))
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '更新会话项目绑定失败')
    }
  }

  const handleStopStreaming = (sessionId: number) => {
    abortControllersRef.current[sessionId]?.abort()
  }

  const handleSend = async () => {
    if (!input.trim() || activeSending) return
    const text = input.trim()
    setInput('')
    setError('')

    let sid = activeSessionId
    if (!sid) {
      try {
        const created = await api.createAssistantSession({
          title: '新对话',
          project_id: sessionProjectId,
          spec_dir: sessionProjectId ? sessionSpecDir.trim() || undefined : undefined,
        })
        sid = created.id
        skipNextFetchSessionRef.current = created.id
        activeSessionIdRef.current = created.id
        setSessions((prev) => [created, ...prev])
        setActiveSessionId(created.id)
      } catch (err) {
        setError(err instanceof ApiError ? err.message : '创建会话失败')
        return
      }
    }

    const targetSid = sid
    const optimisticUser: AssistantMessageDTO = {
      id: -Date.now(),
      session_id: targetSid,
      role: 'user',
      content: text,
      written_specs: [],
      created_at: new Date().toISOString(),
    }
    setMessages((prev) => [...prev, optimisticUser])

    const ctrl = new AbortController()
    abortControllersRef.current[targetSid] = ctrl
    setStreamsBySession((prev) => ({
      ...prev,
      [targetSid]: { thinking: '', toolCalls: [], reply: '' },
    }))

    try {
      const res = await api.sendAssistantMessage(targetSid, text, {
        stream: useStream,
        signal: ctrl.signal,
        onThinking: (chunk) =>
          setStreamsBySession((prev) => {
            const cur = prev[targetSid]
            if (!cur) return prev
            return { ...prev, [targetSid]: { ...cur, thinking: cur.thinking + chunk } }
          }),
        onToolCall: (tc) =>
          setStreamsBySession((prev) => {
            const cur = prev[targetSid]
            if (!cur) return prev
            return { ...prev, [targetSid]: { ...cur, toolCalls: [...cur.toolCalls, tc] } }
          }),
        onToolResult: (tr) =>
          setStreamsBySession((prev) => {
            const cur = prev[targetSid]
            if (!cur) return prev
            const updatedCalls = cur.toolCalls.map((c) =>
              (tr.id && c.id === tr.id) || (!tr.id && c.name === tr.name && !c.result)
                ? { ...c, result: tr.result }
                : c,
            )
            return { ...prev, [targetSid]: { ...cur, toolCalls: updatedCalls } }
          }),
        onDelta: (chunk) =>
          setStreamsBySession((prev) => {
            const cur = prev[targetSid]
            if (!cur) return prev
            return { ...prev, [targetSid]: { ...cur, reply: cur.reply + chunk } }
          }),
      })

      if (activeSessionIdRef.current === targetSid) {
        setMessages((prev) => {
          const withoutOptimistic = prev.filter((m) => m.id !== optimisticUser.id)
          return [...withoutOptimistic, res.user_message, res.assistant_message]
        })
      }
      setSessions((prev) => [res.session, ...prev.filter((s) => s.id !== res.session.id)])
      if (res.written_specs?.length > 0 && sessionProjectId) {
        void refreshProjectSpecs(sessionProjectId, sessionSpecDir)
      }
    } catch (err) {
      if (activeSessionIdRef.current === targetSid) {
        setMessages((prev) => prev.filter((m) => m.id !== optimisticUser.id))
      }
      if (err instanceof DOMException && err.name === 'AbortError') {
        setError('已停止生成，本轮未提交的文件改动已回滚。')
      } else {
        setError(err instanceof ApiError ? err.message : '发送消息失败')
      }
    } finally {
      delete abortControllersRef.current[targetSid]
      setStreamsBySession((prev) => {
        const next = { ...prev }
        delete next[targetSid]
        return next
      })
    }
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      void handleSend()
    }
  }

  const openSaveSpecModal = (content: string) => {
    setSpecContent(content)
    setSavedSpecPath('')
    setSaveSpecError('')
    setSaveSpecOpen(true)
    if (sessionProjectId) {
      void refreshProjectSpecs(sessionProjectId, sessionSpecDir)
    }
  }

  const handleWriteProjectSpec = async () => {
    if (!sessionProjectId) {
      setSaveSpecError('请先在顶部会话栏绑定一个项目仓库 (Project)')
      return
    }
    const cleanName = specFilename.trim()
    if (!cleanName) {
      setSaveSpecError('请填写 Spec 文件名（如 001-feature.md）')
      return
    }
    const mdName = cleanName.toLowerCase().endsWith('.md') ? cleanName : `${cleanName}.md`
    setWritingSpec(true)
    setSaveSpecError('')
    try {
      const res = await api.writeProjectSpec(sessionProjectId, {
        path: mdName,
        content: specContent,
        spec_dir: sessionSpecDir.trim() || undefined,
      })
      setSavedSpecPath(res.relative_path)
      void refreshProjectSpecs(sessionProjectId, sessionSpecDir)
    } catch (err) {
      setSaveSpecError(err instanceof ApiError ? err.message : '写入项目 Spec 失败')
    } finally {
      setWritingSpec(false)
    }
  }

  const openSpecPreview = async (relSpecPath: string) => {
    if (!sessionProjectId || !boundProject) return
    setSpecsDrawerOpen(true)
    const effectiveSD = sessionSpecDir.trim() || boundProject.spec_dir || 'docs/specs'
    const prefix = `${effectiveSD}/`
    const fileRel = relSpecPath.startsWith(prefix) ? relSpecPath.slice(prefix.length) : relSpecPath
    try {
      const content = await api.readProjectSpec(sessionProjectId, fileRel, effectiveSD)
      setPreviewSpec({ path: relSpecPath, content })
    } catch (err) {
      setError(err instanceof ApiError ? err.message : '读取 Spec 文件失败')
    }
  }

  const launchWorkflowWithSpec = (specPath: string) => {
    const qs = new URLSearchParams()
    if (sessionProjectId) qs.set('project_id', String(sessionProjectId))
    qs.set('spec_path', specPath)
    navigate(`/workflows?${qs.toString()}`)
  }

  const allSkillChoices: Array<{ key: string; name: string }> = [
    BUILTIN_GRILL_ME_SKILL,
    ...skills
      .filter((s) => s.key !== BUILTIN_GRILL_ME_SKILL.key)
      .map((s) => ({ key: s.key, name: s.name })),
  ]

  return (
    <div className="flex h-full min-h-0 overflow-hidden bg-slate-50">
      {/* 左侧边栏：全局单实例小助手信息 + 个人隔离会话列表 */}
      <aside className="flex w-72 shrink-0 flex-col border-r border-slate-200 bg-white">
        <div className="border-b border-slate-200 p-4">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="flex items-center gap-1.5 text-sm font-bold text-slate-900">
                <Sparkles className="h-4 w-4 shrink-0 text-indigo-600" />
                <span className="truncate">{config?.name || '需求小助手'}</span>
              </div>
              {config && (
                <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-[11px]">
                  {config.mode === 'cli' ? (
                    <span className="inline-flex items-center gap-1 rounded-full border border-teal-200 bg-teal-50 px-2 py-0.5 font-mono text-teal-800">
                      <Terminal className="h-3 w-3" />
                      CLI · {config.cli_type}
                    </span>
                  ) : (
                    <span className="inline-flex items-center gap-1 rounded-full border border-indigo-200 bg-indigo-50 px-2 py-0.5 font-mono text-indigo-800">
                      LLM · {config.model}
                    </span>
                  )}
                  {config.mode === 'llm_api' && config.api_key_masked && (
                    <span className="inline-flex items-center gap-1 rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600">
                      <KeyRound className="h-2.5 w-2.5" />
                      {config.api_key_masked}
                    </span>
                  )}
                </div>
              )}
            </div>
            {isAdmin && (
              <button
                type="button"
                onClick={openConfigModal}
                className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50"
              >
                <Settings className="h-3.5 w-3.5" />
                配置
              </button>
            )}
          </div>

          {config && config.skill_keys.length > 0 && (
            <div className="mt-2 truncate text-[11px] text-slate-500">
              已挂载 Skills：<span className="font-mono text-slate-700">{config.skill_keys.join(', ')}</span>
            </div>
          )}
        </div>

        <div className="flex items-center justify-between border-b border-slate-100 px-4 py-2.5">
          <span className="text-xs font-semibold uppercase tracking-wide text-slate-400">我的会话</span>
          <button
            type="button"
            onClick={() => void handleCreateSession()}
            className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-indigo-700"
          >
            <MessageSquarePlus className="h-3.5 w-3.5" />
            新对话
          </button>
        </div>

        <div className="flex-1 space-y-1 overflow-y-auto p-2">
          {sessions.length === 0 ? (
            <div className="p-4 text-center text-xs text-slate-400">暂无个人对话，点击上方「新对话」开始</div>
          ) : (
            sessions.map((s) => {
              const active = s.id === activeSessionId
              const proj = s.project_id ? projects.find((p) => p.id === s.project_id) : undefined
              return (
                <div
                  key={s.id}
                  onClick={() => setActiveSessionId(s.id)}
                  className={`group flex cursor-pointer items-center justify-between gap-2 rounded-xl px-3 py-2 text-xs transition ${
                    active ? 'bg-indigo-50 font-semibold text-indigo-900' : 'text-slate-700 hover:bg-slate-100'
                  }`}
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <MessageSquare className="h-3.5 w-3.5 shrink-0 opacity-60" />
                      <span className="truncate">{s.title}</span>
                    </div>
                    {proj && (
                      <div className="mt-0.5 truncate pl-5 text-[10px] font-normal text-slate-500">
                        {proj.name}
                      </div>
                    )}
                  </div>
                  <button
                    type="button"
                    title="删除会话"
                    onClick={(e) => {
                      e.stopPropagation()
                      void handleDeleteSession(s.id)
                    }}
                    className="rounded p-1 text-slate-400 opacity-0 hover:bg-rose-50 hover:text-rose-600 group-hover:opacity-100"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              )
            })
          )}
        </div>
      </aside>

      {/* 中间对话区 */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* 会话级项目仓库绑定条 */}
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 bg-white px-5 py-2.5">
          <div className="flex flex-wrap items-center gap-2.5">
            <label className="inline-flex items-center gap-1.5 text-xs font-medium text-slate-600">
              <FolderGit2 className="h-4 w-4 text-indigo-600" />
              <span>项目仓库：</span>
              <select
                aria-label="绑定项目仓库"
                value={sessionProjectId ?? ''}
                onChange={(e) => {
                  const nextPid = e.target.value ? Number(e.target.value) : null
                  void persistSessionBinding(nextPid, '')
                }}
                className="rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-xs text-slate-800 focus:border-indigo-500 focus:outline-none"
              >
                <option value="">
                  {config?.mode === 'cli' ? '请选择项目仓库（CLI 模式必选）' : '不绑定项目（仅纯对话）'}
                </option>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.worker_name} · {p.worker_status})
                  </option>
                ))}
              </select>
            </label>

            {boundProject && (
              <label className="inline-flex items-center gap-1 text-xs text-slate-600">
                <span>Spec 目录：</span>
                <input
                  aria-label="会话 Spec 子目录"
                  value={sessionSpecDir}
                  onChange={(e) => setSessionSpecDir(e.target.value)}
                  onBlur={() => void persistSessionBinding(sessionProjectId, sessionSpecDir)}
                  placeholder={boundProject.spec_dir || 'docs/specs'}
                  className="w-40 rounded-lg border border-slate-200 px-2 py-1 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </label>
            )}

            {activeSession?.cli_session_id && config?.mode === 'cli' && (
              <span
                className="rounded bg-teal-50 px-2 py-0.5 font-mono text-[10px] text-teal-700"
                title={`CLI 续接会话：${activeSession.cli_session_id}`}
              >
                resume:{activeSession.cli_session_id.slice(0, 10)}
              </span>
            )}
          </div>

          <div className="flex items-center gap-2">
            {boundProject && (
              <button
                type="button"
                onClick={() => setSpecsDrawerOpen((v) => !v)}
                className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50"
              >
                {specsDrawerOpen ? (
                  <PanelRightClose className="h-3.5 w-3.5" />
                ) : (
                  <PanelRightOpen className="h-3.5 w-3.5" />
                )}
                仓库 Specs
              </button>
            )}
          </div>
        </div>

        {error && (
          <div role="alert" className="border-b border-rose-200 bg-rose-50 px-5 py-2 text-xs text-rose-700">
            {error}
          </div>
        )}

        {/* 消息流 */}
        <div className="flex-1 overflow-y-auto px-6 py-5">
          {messages.length === 0 && !activeStream ? (
            <div className="mx-auto mt-16 max-w-xl rounded-2xl border border-dashed border-slate-300 bg-white p-8 text-center">
              <Sparkles className="mx-auto h-8 w-8 text-indigo-500" />
              <h2 className="mt-3 text-base font-bold text-slate-900">聊需求、读代码、写 Spec</h2>
              <p className="mt-1.5 text-xs leading-relaxed text-slate-500">
                {config?.mode === 'cli'
                  ? '当前运行于 Worker CLI 仓库级 spec_only 护栏模式：绑定顶部项目仓库后，小助手将直接阅读真实代码库、用 grill-me 追问对齐边界，并将定稿 Spec 写入仓库 spec_dir。'
                  : '当前运行于 LLM API 轻量模式：支持流式思考与多轮访谈，定稿后可一键经由项目仓库（本地或远程 Worker）原子落盘为 Spec 文档。'}
              </p>
            </div>
          ) : (
            <div className="mx-auto max-w-4xl space-y-4">
              {messages.map((m) => (
                <div key={m.id} className={`flex ${m.role === 'user' ? 'justify-end' : 'justify-start'}`}>
                  <div
                    className={`max-w-[85%] rounded-2xl px-4 py-3 text-sm shadow-2xs ${
                      m.role === 'user'
                        ? 'bg-indigo-600 text-white'
                        : 'border border-slate-200 bg-white text-slate-800'
                    }`}
                  >
                    {m.role !== 'user' && (
                      <>
                        <ThinkingBlock thinking={m.thinking || ''} />
                        <ToolCallsBlock toolCalls={m.tool_calls} />
                      </>
                    )}
                    {m.role === 'user' ? (
                      <div className="whitespace-pre-wrap leading-relaxed">{m.content}</div>
                    ) : (
                      <div className="markdown-body text-sm leading-relaxed">
                        <ReactMarkdown remarkPlugins={[remarkGfm]}>{m.content}</ReactMarkdown>
                      </div>
                    )}

                    {/* CLI 模式自动写入的 Spec 提示与快捷启动 Workflow 入口 */}
                    {m.role !== 'user' && m.written_specs && m.written_specs.length > 0 && (
                      <div className="mt-3 space-y-1.5 rounded-xl border border-emerald-200 bg-emerald-50/70 p-2.5 text-xs">
                        <div className="flex items-center gap-1.5 font-semibold text-emerald-800">
                          <CheckCircle2 className="h-3.5 w-3.5" />
                          本轮已通过 spec_only 护栏审计并写入仓库：
                        </div>
                        <div className="flex flex-wrap items-center gap-2">
                          {m.written_specs.map((sp) => (
                            <div key={sp} className="inline-flex items-center gap-1">
                              <button
                                type="button"
                                onClick={() => void openSpecPreview(sp)}
                                className="inline-flex items-center gap-1 rounded-md border border-emerald-300 bg-white px-2 py-0.5 font-mono text-[11px] text-emerald-800 hover:bg-emerald-50"
                              >
                                <FileCode2 className="h-3 w-3" />
                                {sp}
                              </button>
                              <button
                                type="button"
                                onClick={() => launchWorkflowWithSpec(sp)}
                                className="inline-flex items-center gap-0.5 rounded-md bg-emerald-600 px-2 py-0.5 text-[11px] font-medium text-white hover:bg-emerald-700"
                              >
                                去启动 Workflow
                                <ArrowRight className="h-3 w-3" />
                              </button>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}

                    {/* 手动保存此回复为项目 Spec（支持本地及远程 Worker，Spec 007） */}
                    {m.role !== 'user' && boundProject && (
                      <div className="mt-3 flex items-center justify-end border-t border-slate-100 pt-2">
                        <button
                          type="button"
                          onClick={() => openSaveSpecModal(m.content)}
                          className="inline-flex items-center gap-1 rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100"
                        >
                          <FilePlus2 className="h-3.5 w-3.5" />
                          保存此 Spec 到项目仓库
                        </button>
                      </div>
                    )}
                  </div>
                </div>
              ))}

              {/* 实时流式输出气泡（仅属于当前 activeSessionId） */}
              {activeStream && (
                <div className="flex justify-start">
                  <div className="max-w-[85%] rounded-2xl border border-indigo-200 bg-white px-4 py-3 text-sm text-slate-800 shadow-2xs">
                    <ThinkingBlock thinking={activeStream.thinking} streaming />
                    <ToolCallsBlock toolCalls={activeStream.toolCalls} />
                    {activeStream.reply ? (
                      <div className="markdown-body text-sm leading-relaxed">
                        <ReactMarkdown remarkPlugins={[remarkGfm]}>{activeStream.reply}</ReactMarkdown>
                      </div>
                    ) : (
                      !activeStream.thinking &&
                      activeStream.toolCalls.length === 0 && (
                        <div className="flex items-center gap-2 text-xs text-slate-500">
                          <span className="h-2 w-2 animate-ping rounded-full bg-indigo-500" />
                          正在建立流式连接并分析仓库上下文...
                        </div>
                      )
                    )}
                  </div>
                </div>
              )}
              <div ref={bottomRef} />
            </div>
          )}
        </div>

        {/* 底部输入栏 */}
        <div className="border-t border-slate-200 bg-white px-5 py-3">
          <div className="mx-auto max-w-4xl space-y-2">
            <div className="flex items-center justify-between text-xs text-slate-500">
              <label className="inline-flex cursor-pointer items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={useStream}
                  onChange={(e) => setUseStream(e.target.checked)}
                  className="rounded border-slate-300 text-indigo-600"
                />
                <span>实时流式 (SSE)</span>
              </label>
              {config?.mode === 'cli' && !boundProject && (
                <span className="text-amber-700">提示：请先在顶部选择一个项目仓库再发送消息</span>
              )}
            </div>
            <div className="flex items-end gap-2">
              <textarea
                rows={2}
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={handleKeyDown}
                placeholder="输入需求描述或问题，Enter 发送，Shift+Enter 换行..."
                className="flex-1 resize-none rounded-xl border border-slate-300 px-3.5 py-2 text-sm focus:border-indigo-500 focus:outline-none"
              />
              {activeSending && activeSessionId ? (
                <button
                  type="button"
                  onClick={() => handleStopStreaming(activeSessionId)}
                  className="inline-flex h-10 items-center gap-1.5 rounded-xl bg-rose-600 px-4 text-xs font-semibold text-white hover:bg-rose-700"
                >
                  <Square className="h-3.5 w-3.5" />
                  停止生成
                </button>
              ) : (
                <button
                  type="button"
                  disabled={!input.trim()}
                  onClick={() => void handleSend()}
                  className="inline-flex h-10 items-center gap-1.5 rounded-xl bg-indigo-600 px-4 text-xs font-semibold text-white hover:bg-indigo-700 disabled:opacity-50"
                >
                  <Send className="h-3.5 w-3.5" />
                  发送
                </button>
              )}
            </div>
          </div>
        </div>
      </div>

      {/* 右侧可折叠仓库 Specs 浏览与快捷发起面板（Spec 007） */}
      {specsDrawerOpen && boundProject && (
        <aside className="flex w-80 shrink-0 flex-col border-l border-slate-200 bg-white">
          <div className="flex items-center justify-between border-b border-slate-200 px-4 py-3">
            <div className="min-w-0">
              <div className="flex items-center gap-1.5 text-xs font-bold text-slate-900">
                <BookOpen className="h-4 w-4 text-teal-600" />
                仓库 Spec 文档
              </div>
              <div className="truncate font-mono text-[10px] text-slate-500">
                {boundProject.name} · {sessionSpecDir || boundProject.spec_dir}
              </div>
            </div>
            <button
              type="button"
              onClick={() => void refreshProjectSpecs(sessionProjectId, sessionSpecDir)}
              className="rounded p-1 text-slate-500 hover:bg-slate-100"
              title="刷新 Spec 列表"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${loadingSpecs ? 'animate-spin' : ''}`} />
            </button>
          </div>
          <div className="flex-1 overflow-y-auto p-3 space-y-2">
            {projectSpecs.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-200 p-4 text-center text-xs text-slate-400">
                目录中暂无 .md Spec 文档
              </div>
            ) : (
              projectSpecs.map((sp) => {
                const effDir = sessionSpecDir.trim() || boundProject.spec_dir || 'docs/specs'
                const fullRel = sp.path.startsWith(`${effDir}/`) ? sp.path : `${effDir}/${sp.path}`
                return (
                  <div
                    key={sp.path}
                    className="rounded-xl border border-slate-200 bg-slate-50/70 p-2.5 text-xs space-y-1.5"
                  >
                    <button
                      type="button"
                      onClick={() => void openSpecPreview(fullRel)}
                      className="block w-full truncate text-left font-mono font-medium text-indigo-700 hover:underline"
                    >
                      {sp.path}
                    </button>
                    <div className="flex items-center justify-between text-[10px] text-slate-400">
                      <span>{sp.size_bytes} B</span>
                      <button
                        type="button"
                        onClick={() => launchWorkflowWithSpec(fullRel)}
                        className="inline-flex items-center gap-0.5 font-medium text-emerald-700 hover:underline"
                      >
                        启动 Workflow
                        <ArrowRight className="h-3 w-3" />
                      </button>
                    </div>
                  </div>
                )
              })
            )}

            {previewSpec && (
              <div className="mt-3 rounded-xl border border-indigo-200 bg-white p-3 space-y-2">
                <div className="flex items-center justify-between border-b border-slate-100 pb-1.5">
                  <span className="truncate font-mono text-[11px] font-semibold text-slate-800">
                    {previewSpec.path}
                  </span>
                  <button
                    type="button"
                    onClick={() => setPreviewSpec(null)}
                    className="text-slate-400 hover:text-slate-600"
                  >
                    <X className="h-3.5 w-3.5" />
                  </button>
                </div>
                <pre className="max-h-72 overflow-auto whitespace-pre-wrap font-mono text-[11px] text-slate-700">
                  {previewSpec.content}
                </pre>
              </div>
            )}
          </div>
        </aside>
      )}

      {/* 全局单实例小助手配置弹窗（仅 admin 可写） */}
      {configModalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[88vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <h2 className="text-base font-bold text-slate-900">配置平台需求小助手（全局单实例）</h2>
              <button
                type="button"
                onClick={() => setConfigModalOpen(false)}
                className="text-slate-400 hover:text-slate-600"
              >
                <X className="h-5 w-5" />
              </button>
            </div>

            {modalError && (
              <div
                role="alert"
                className="mx-6 mt-4 rounded-lg border border-rose-200 bg-rose-50 px-3.5 py-2 text-xs text-rose-700"
              >
                {modalError}
              </div>
            )}

            <div className="flex-1 space-y-4 overflow-y-auto px-6 py-4 text-sm">
              {/* 模式切换 */}
              <div>
                <label className="mb-1.5 block text-xs font-semibold text-slate-700">运行模式 *</label>
                <div className="grid grid-cols-2 gap-2.5">
                  <button
                    type="button"
                    onClick={() => setFormMode('cli')}
                    className={`rounded-xl border p-3 text-left transition ${
                      formMode === 'cli'
                        ? 'border-teal-500 bg-teal-50/70 ring-1 ring-teal-500'
                        : 'border-slate-200 hover:bg-slate-50'
                    }`}
                  >
                    <div className="text-xs font-bold text-slate-900">Worker CLI 模式（推荐）</div>
                    <div className="mt-0.5 text-[11px] text-slate-500">
                      驱动项目节点上的 Claude/Codex 读代码库，spec_only 护栏落盘
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => setFormMode('llm_api')}
                    className={`rounded-xl border p-3 text-left transition ${
                      formMode === 'llm_api'
                        ? 'border-indigo-500 bg-indigo-50/70 ring-1 ring-indigo-500'
                        : 'border-slate-200 hover:bg-slate-50'
                    }`}
                  >
                    <div className="text-xs font-bold text-slate-900">LLM API 轻量模式</div>
                    <div className="mt-0.5 text-[11px] text-slate-500">
                      直连 OpenAI 兼容或 Anthropic 接口，手动保存 Spec 到项目仓库
                    </div>
                  </button>
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">小助手名称 *</label>
                <input
                  value={formName}
                  onChange={(e) => setFormName(e.target.value)}
                  placeholder="如 forgeflow 需求小助手"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>

              {formMode === 'cli' ? (
                <div className="grid gap-3 sm:grid-cols-2">
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">CLI 类型 *</label>
                    <select
                      value={formCLIType}
                      onChange={(e) => setFormCLIType(e.target.value as StandardCLIType)}
                      className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                    >
                      <option value="claude">claude (Claude Code)</option>
                      <option value="codex">codex (OpenAI Codex)</option>
                      <option value="opencode">opencode</option>
                      <option value="gemini">gemini (Gemini CLI)</option>
                    </select>
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">附加安全参数 (extra_args)</label>
                    <input
                      value={formExtraArgsText}
                      onChange={(e) => setFormExtraArgsText(e.target.value)}
                      placeholder="如 --model sonnet（禁止危险绕过参数）"
                      className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
                    />
                  </div>
                </div>
              ) : (
                <div className="space-y-3 rounded-xl border border-indigo-100 bg-indigo-50/30 p-3.5">
                  <div className="grid gap-3 sm:grid-cols-2">
                    <div>
                      <label className="mb-1 block text-xs font-medium text-slate-700">模型协议 (provider) *</label>
                      <select
                        value={formProvider}
                        onChange={(e) => setFormProvider(e.target.value as ModelProvider)}
                        className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs"
                      >
                        <option value="openai_compatible">openai_compatible</option>
                        <option value="anthropic">anthropic</option>
                      </select>
                    </div>
                    <div>
                      <label className="mb-1 block text-xs font-medium text-slate-700">模型 ID (model) *</label>
                      <input
                        value={formModel}
                        onChange={(e) => setFormModel(e.target.value)}
                        placeholder="如 gpt-4o-mini / claude-sonnet-4-20250514"
                        className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs"
                      />
                    </div>
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">Base URL（可选）</label>
                    <input
                      value={formBaseURL}
                      onChange={(e) => setFormBaseURL(e.target.value)}
                      placeholder="https://api.openai.com/v1"
                      className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium text-slate-700">
                      API Key {config?.has_api_key ? `（已保存 ${config.api_key_masked}，留空保留原值）` : ''}
                    </label>
                    <input
                      type="password"
                      disabled={formClearAPIKey}
                      value={formAPIKey}
                      onChange={(e) => setFormAPIKey(e.target.value)}
                      placeholder="输入 API Key（留空保留已有密钥）"
                      className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs disabled:opacity-50"
                    />
                    {config?.has_api_key && (
                      <label className="mt-1.5 inline-flex cursor-pointer items-center gap-1.5 text-[11px] text-rose-700">
                        <input
                          type="checkbox"
                          checked={formClearAPIKey}
                          onChange={(e) => setFormClearAPIKey(e.target.checked)}
                          className="rounded border-slate-300"
                        />
                        <span>清空已保存的 API Key</span>
                      </label>
                    )}
                  </div>
                </div>
              )}

              {/* 挂载 Skills */}
              <div>
                <label className="mb-1.5 block text-xs font-medium text-slate-700">绑定 Skills（默认挂载 grill-me）</label>
                <div className="flex flex-wrap gap-2">
                  {allSkillChoices.map((sk) => {
                    const active = formSkillKeys.includes(sk.key)
                    return (
                      <button
                        key={sk.key}
                        type="button"
                        onClick={() => toggleSkillKey(sk.key)}
                        className={`rounded-lg border px-2.5 py-1 text-xs font-medium transition ${
                          active
                            ? 'border-indigo-500 bg-indigo-50 text-indigo-800'
                            : 'border-slate-200 bg-white text-slate-600 hover:bg-slate-50'
                        }`}
                      >
                        {sk.key}
                      </button>
                    )
                  })}
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">System Prompt</label>
                <textarea
                  rows={3}
                  value={formSystemPrompt}
                  onChange={(e) => setFormSystemPrompt(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </div>

            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setConfigModalOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-xs text-slate-600 hover:bg-slate-50"
              >
                取消
              </button>
              <button
                type="button"
                disabled={savingConfig}
                onClick={() => void handleSaveConfig()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-xs font-semibold text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {savingConfig ? '保存中...' : '保存配置'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* 保存 Spec 到绑定项目仓库弹窗（Spec 007） */}
      {saveSpecOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="flex max-h-[85vh] w-full max-w-2xl flex-col rounded-2xl bg-white shadow-xl">
            <div className="flex items-center justify-between border-b border-slate-200 px-6 py-4">
              <h3 className="text-base font-bold text-slate-900">保存 Spec 到绑定项目仓库</h3>
              <button
                type="button"
                onClick={() => setSaveSpecOpen(false)}
                className="text-slate-400 hover:text-slate-600"
              >
                <X className="h-5 w-5" />
              </button>
            </div>
            <div className="flex-1 space-y-3 overflow-y-auto px-6 py-4 text-sm">
              {saveSpecError && (
                <div role="alert" className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700">
                  {saveSpecError}
                </div>
              )}
              {savedSpecPath && (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs text-emerald-800">
                  <span>
                    已原子写入：<span className="font-mono font-semibold">{savedSpecPath}</span>
                  </span>
                  <button
                    type="button"
                    onClick={() => {
                      setSaveSpecOpen(false)
                      launchWorkflowWithSpec(savedSpecPath)
                    }}
                    className="inline-flex items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 font-medium text-white hover:bg-emerald-700"
                  >
                    基于此 Spec 启动 Workflow
                    <ArrowRight className="h-3.5 w-3.5" />
                  </button>
                </div>
              )}

              <div className="rounded-lg bg-slate-50 px-3 py-2 text-xs text-slate-600">
                目标项目：<span className="font-semibold text-slate-900">{boundProject?.name || '未绑定'}</span> · 目录：
                <span className="font-mono">{sessionSpecDir || boundProject?.spec_dir || 'docs/specs'}</span>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Spec 文件名 *</label>
                <input
                  value={specFilename}
                  onChange={(e) => setSpecFilename(e.target.value)}
                  placeholder="例如 001-notifications.md"
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700">Spec 内容 (Markdown)</label>
                <textarea
                  rows={12}
                  value={specContent}
                  onChange={(e) => setSpecContent(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 p-3 font-mono text-xs focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </div>
            <div className="flex justify-end gap-2 border-t border-slate-200 px-6 py-3.5">
              <button
                type="button"
                onClick={() => setSaveSpecOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-xs text-slate-600"
              >
                关闭
              </button>
              <button
                type="button"
                disabled={writingSpec}
                onClick={() => void handleWriteProjectSpec()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-xs font-semibold text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {writingSpec ? '写入中...' : '确认写入仓库'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
