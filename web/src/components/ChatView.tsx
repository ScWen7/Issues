import { useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  BookOpen,
  Bot,
  Brain,
  Check,
  Copy,
  Cpu,
  FileCode2,
  GitBranch,
  Layers,
  Loader2,
  PanelLeft,
  PanelLeftClose,
  Pin,
  Plus,
  RefreshCw,
  Search,
  Square,
  Terminal,
  Trash2,
  X,
} from 'lucide-react'
import { api } from '../api'
import type {
  ChatMessage,
  ChatSession,
  ChatStreamEvent,
  PlatformAction,
  KnowledgeItem,
  Project,
  RuntimeProvidersResponse,
  WorkflowTemplate,
} from '../types'
import {
  buildThinkingOptions,
  buildTimelineFromChatSteps,
  getThinkingCatalog,
} from '../utils'
import { AgentActivityTimeline } from './AgentActivityTimeline'
import { BrandMark } from './Icons'
import { MarkdownRenderer } from './MarkdownRenderer'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

interface Props {
  project: Project | null
  knowledgeItems?: KnowledgeItem[]
  workflows: WorkflowTemplate[]
  runtimeProviders: RuntimeProvidersResponse | null
  defaultProvider: string
  defaultModel: string
  defaultThinkingLevel: string
  sessions?: ChatSession[]
  selectedSessionId: string
  onSelectSession: (id: string) => void
  onNewChat?: () => void
  onRenameSession?: (id: string, title: string) => Promise<void>
  onTogglePinSession?: (s: ChatSession) => Promise<void>
  onDeleteSession?: (id: string) => Promise<void>
  onSessionMutated: () => Promise<void>
  onOpenTask: (taskId: string) => void
  onOpenPersonalRuntime: () => void
  onChangeDefaultCli?: (provider: string, model: string, thinkingLevel?: string) => void
  onNavigateLink: (linkTarget: string) => void
  onNotify: (msg: string, isErr?: boolean) => void
}

const SLASH_COMMANDS = [
  { cmd: '/sop', label: '定制开发子 SOP / 阶段模板', insert: '请先查看当前项目仓库结构和已有阶段子 SOP（stage_sop_list），然后通过 stage_sop_upsert 为我创建或更新开发子 SOP（例如 backend-dev / frontend-dev）：' },
  { cmd: '/agent', label: '创建专职 Agent', insert: '请帮我为当前项目创建一个专职 Agent，并选择合适的模型别名（如 fast 或 reviewer）。这个 Agent 的职责是' },
  { cmd: '/task', label: '创建 SOP 需求并启动', insert: '请结合以下诉求为当前项目创建一条 SOP 需求任务并启动首节点：\n' },
  { cmd: '/status', label: '查看项目与运行态', insert: '请帮我查询当前项目的 Git 状态、可用 SOP 模板、Agent 列表以及当前所有任务和 Run 状态。' },
  { cmd: '/knowledge', label: '沉淀经验到知识中心', insert: '请将以下排障经验/架构规范沉淀到当前项目的知识中心中：\n' },
]

const STARTERS = [
  {
    icon: GitBranch,
    title: '定制项目专属 SOP',
    desc: '读取项目结构，直接创建贴合团队流程的确定性 SOP',
    prompt: '请先查看当前项目的仓库结构和已有 SOP，然后为当前项目设计并创建一条项目专属的后端交付 SOP（包含技术方案、编码、自动检查与人工验收）。',
  },
  {
    icon: Bot,
    title: '创建专职 Agent',
    desc: '探测本机可用 CLI，创建可复用于 SOP 节点的专职角色',
    prompt: '请先探测本机可用的 Coding CLI，帮我为当前项目创建一个负责「接口设计与代码评审」的专职 Agent。',
  },
  {
    icon: Layers,
    title: '分析问题并建单交付',
    desc: '先只读定位代码根因，再一键建单启动隔离 Worktree 交付',
    prompt: '请帮我梳理当前项目的核心目录与接口入口，列出主要模块职责。',
  },
  {
    icon: Terminal,
    title: '巡检项目与运行态',
    desc: '查看 Git 分支、自动检查规则、Agent 列表和进行中的任务',
    prompt: '请帮我全面检查当前项目的 Git 状态、现有 Agent、可用 SOP 模板以及当前任务列表。',
  },
]

function actionEntityLabel(entityType: string): string {
  switch (entityType) {
    case 'stage_sop':
      return '阶段子 SOP'
    case 'workflow':
      return 'SOP 流程'
    case 'agent':
      return 'Agent 角色'
    case 'task':
      return '需求任务'
    case 'run':
      return 'SOP 执行'
    case 'project':
      return '项目配置'
    case 'knowledge':
      return '知识候选'
    default:
      return '平台操作'
  }
}

function PlatformActionCards({
  actions,
  knowledgeItems,
  onNavigateLink,
  onNotify,
}: {
  actions: PlatformAction[]
  knowledgeItems: KnowledgeItem[]
  onNavigateLink: (target: string) => void
  onNotify: (msg: string, isErr?: boolean) => void
}) {
  const [adopted, setAdopted] = useState<Record<string, boolean>>({})
  const [adopting, setAdopting] = useState<Record<string, boolean>>({})
  async function adopt(id: string) {
    setAdopting((current) => ({ ...current, [id]: true }))
    try {
      await api.adoptKnowledge(id)
      setAdopted((current) => ({ ...current, [id]: true }))
    } catch (error) {
      onNotify(error instanceof Error ? error.message : String(error), true)
    } finally {
      setAdopting((current) => ({ ...current, [id]: false }))
    }
  }
  if (actions.length === 0) return null
  return (
    <div className="platform-action-list">
      {actions.map((act) => {
        const item = knowledgeItems.find((item) => item.id === act.entityId)
        const knowledgeStatus = item?.status === 'candidate' && adopted[item.id] ? 'active' : item?.status
        return (
        <div key={act.actionId} className="platform-action-card">
          <div className="platform-action-left">
            <div className="platform-action-icon">
              <Check size={14} />
            </div>
            <div style={{ minWidth: 0 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <span className="tag accent">{actionEntityLabel(act.entityType)}</span>
                <span className="platform-action-title">{act.title}</span>
              </div>
              {act.summary && <div className="platform-action-sub">{act.summary}</div>}
            </div>
          </div>
          <div className="list-row-actions visible">
          {act.entityType === 'knowledge' && act.action === 'create' && act.entityId && (
            knowledgeStatus === 'active' ? <span className="muted">已采纳</span> : knowledgeStatus === 'candidate' ? (
              <button type="button" className="btn secondary sm" disabled={adopting[act.entityId]} onClick={() => void adopt(act.entityId!)}>直接采纳</button>
            ) : null
          )}
          {act.linkTarget && (
            <button
              type="button"
              className="btn secondary sm"
              onClick={() => onNavigateLink(act.linkTarget!)}
            >
              <span>打开查看</span>
              <ArrowUpRight size={13} />
            </button>
          )}
          </div>
        </div>
        )
      })}
    </div>
  )
}

type SequencedChatEvent = ChatStreamEvent & { seq?: number }

export function isNewChatEvent(event: SequencedChatEvent, snapshotSeq: number) {
  return event.seq === undefined || event.seq > snapshotSeq
}

export function applyChatEvent(messages: ChatMessage[], event: ChatStreamEvent, backup?: ChatMessage | null) {
  const index = messages.findIndex((m) => m.id === event.messageId)
  const current = messages[index]
  if (event.version !== undefined && (current?.version ?? 0) > event.version) return messages
  let reply: ChatMessage = current ? { ...current } : {
    id: event.messageId, sessionId: event.sessionId, role: 'assistant',
    content: '', status: 'running', createdAt: '',
  }
  if (event.type === 'delta') {
    reply.content += event.content ?? ''
    reply.status = 'running'
  } else if (event.type === 'step' && event.step) {
    const step = event.step
    const steps = [...(reply.steps ?? [])]
    const stepIndex = steps.findIndex((s) => s.id === step.id || (step.callId && s.callId === step.callId))
    if (stepIndex < 0) steps.push(step)
    else steps[stepIndex] = step
    reply.steps = steps
    reply.status = 'running'
  } else if (event.type === 'done') {
    reply.content = event.content ?? reply.content
    reply.status = 'completed'
  } else if (event.type === 'error') {
    // The server preserves a nonempty original answer on regeneration failure.
    reply = backup?.id === event.messageId && backup.content
      ? { ...backup }
      : { ...reply, status: 'failed', errorMessage: event.error }
  }
  reply.version = event.version ?? reply.version
  const next = [...messages]
  next[index < 0 ? next.length : index] = reply
  return next
}

// The async POST returns the initial assistant row, even if SSE has already completed it.
export function mergeChatStart(messages: ChatMessage[], assistant: ChatMessage, user?: ChatMessage) {
  const next = messages.filter((m) => m.id !== user?.id)
  const index = next.findIndex((m) => m.id === assistant.id)
  const current = next[index]
  const reply = current && (current.version === undefined || current.version >= (assistant.version ?? 0))
    ? { ...assistant, ...current, createdAt: assistant.createdAt }
    : assistant
  const turn = user ? [user, reply] : [reply]
  if (index < 0) next.push(...turn)
  else next.splice(index, 1, ...turn)
  return next
}

export async function recoverFailedChatSend(
  sessionId: string, selectedSession: { current: string }, error: unknown,
  setRunning: (running: boolean) => void, notify: Props['onNotify'], refresh: Props['onSessionMutated'],
) {
  if (selectedSession.current !== sessionId) return
  setRunning(false)
  notify(String(error), true)
  try {
    await refresh()
  } catch (refreshError) {
    if (selectedSession.current === sessionId) notify(String(refreshError), true)
  }
}

export async function waitForChatStop(sessionId: string, isSelected: () => boolean) {
  const { stopped } = await api.stopChatSession(sessionId)
  // A successful cancellation signals the turn. Its lock is released after final persistence.
  while (stopped && isSelected()) {
    const detail = await api.getChatSession(sessionId)
    if (!detail.running) return detail
    await new Promise<void>((resolve) => window.setTimeout(resolve, 250))
  }
}

export function ChatView({
  project,
  knowledgeItems = [],
  workflows,
  runtimeProviders,
  defaultProvider,
  defaultModel,
  defaultThinkingLevel,
  sessions = [],
  selectedSessionId,
  onSelectSession,
  onNewChat,
  onRenameSession,
  onTogglePinSession,
  onDeleteSession,
  onSessionMutated,
  onOpenTask,
  onOpenPersonalRuntime,
  onChangeDefaultCli,
  onNavigateLink,
  onNotify,
}: Props) {
  const [session, setSession] = useState<ChatSession | null>(null)
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [sessionRunning, setRunning] = useState(false)
  const [stoppingSession, setStoppingSession] = useState<string | null>(null)
  const running = sessionRunning || stoppingSession === selectedSessionId
  const selectedSessionRef = useRef(selectedSessionId)
  const snapshotSession = useRef('')
  const regenerateBackup = useRef<ChatMessage | null>(null)
  const [input, setInput] = useState('')
  const [selectedProvider, setSelectedProvider] = useState<string>(defaultProvider)
  const [selectedModel, setSelectedModel] = useState<string>(defaultModel)
  const [selectedThinkingLevel, setSelectedThinkingLevel] = useState<string>(defaultThinkingLevel)
  const [selectedRepoPath, setSelectedRepoPath] = useState<string>('')
  const [copiedId, setCopiedId] = useState<string | null>(null)
  const [showScrollBottom, setShowScrollBottom] = useState(false)
  const [plusMenuOpen, setPlusMenuOpen] = useState(false)

  // Collapsible conversation history rail
  const [historyOpen, setHistoryOpen] = useState<boolean>(() => {
    if (typeof window === 'undefined') return true
    if (window.innerWidth <= 1080) return false
    return window.localStorage.getItem('ap.chat.historyOpen') !== '0'
  })
  const [sessionQuery, setSessionQuery] = useState('')
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  function toggleHistory(next: boolean) {
    setHistoryOpen(next)
    if (typeof window !== 'undefined' && window.innerWidth > 1080) {
      window.localStorage.setItem('ap.chat.historyOpen', next ? '1' : '0')
    }
  }

  function closeHistoryIfNarrow() {
    if (typeof window !== 'undefined' && window.innerWidth <= 1080) {
      setHistoryOpen(false)
    }
  }

  useEffect(() => {
    if (!historyOpen || typeof window === 'undefined') return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && window.innerWidth <= 1080) {
        setHistoryOpen(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [historyOpen])

  const filteredSessions = useMemo(() => {
    const q = sessionQuery.trim().toLowerCase()
    const list = q ? sessions.filter((s) => s.title.toLowerCase().includes(q)) : sessions
    return [...list].sort((a, b) => {
      if (Boolean(a.pinned) !== Boolean(b.pinned)) return a.pinned ? -1 : 1
      return 0
    })
  }, [sessions, sessionQuery])

  async function commitRename(id: string) {
    const trimmed = renameDraft.trim()
    setRenamingId(null)
    if (!trimmed || !onRenameSession) return
    await onRenameSession(id, trimmed)
  }

  function handleNewChatClick() {
    if (onNewChat) onNewChat()
    else onSelectSession('')
    closeHistoryIfNarrow()
  }

  function handleSelectHistorySession(id: string) {
    onSelectSession(id)
    closeHistoryIfNarrow()
  }

  // @file & /command composer popups
  const [fileQuery, setFileQuery] = useState<string | null>(null)
  const [fileMatches, setFileMatches] = useState<string[]>([])
  const [slashQuery, setSlashQuery] = useState<string | null>(null)
  const [popupIndex, setPopupIndex] = useState(0)

  // Promote modal
  const [promoteOpen, setPromoteOpen] = useState(false)
  const [promoteTitle, setPromoteTitle] = useState('')
  const [promoteWfId, setPromoteWfId] = useState('')
  const [promoting, setPromoting] = useState(false)

  const scrollRef = useRef<HTMLDivElement>(null)
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const stickToBottomRef = useRef(true)

  const providersList = runtimeProviders?.providers ?? []
  const providersListRef = useRef(providersList)
  providersListRef.current = providersList
  const currentProviderObj = useMemo(
    () => providersList.find((p) => p.provider === selectedProvider) ?? providersList.find((p) => p.available) ?? null,
    [providersList, selectedProvider],
  )

  // Initialize & sync default CLI/model/thinking when in a blank new chat
  useEffect(() => {
    if (selectedSessionId || messages.length > 0) return
    if (providersList.length === 0) {
      setSelectedProvider(defaultProvider)
      setSelectedModel(defaultModel)
      setSelectedThinkingLevel(defaultThinkingLevel)
      return
    }
    const targetProvObj =
      providersList.find((p) => p.provider === defaultProvider && p.available) ??
      providersList.find((p) => p.available) ??
      null
    if (!targetProvObj) return
    const nextProv = targetProvObj.provider
    const modelMatches = defaultModel && targetProvObj.models?.some((m) => m.id === defaultModel)
    const nextMod = modelMatches
      ? defaultModel
      : targetProvObj.defaultModel || targetProvObj.models?.[0]?.id || ''
    const { levels } = getThinkingCatalog(providersList, nextProv, nextMod)
    const nextThink =
      defaultThinkingLevel && levels.some((l) => l.value === defaultThinkingLevel)
        ? defaultThinkingLevel
        : ''
    setSelectedProvider(nextProv)
    setSelectedModel(nextMod)
    setSelectedThinkingLevel(nextThink)
  }, [providersList, defaultProvider, defaultModel, defaultThinkingLevel, selectedSessionId, messages.length])

  // Load session detail or reset cleanly when switching to New Chat
  useEffect(() => {
    selectedSessionRef.current = selectedSessionId
    regenerateBackup.current = null
    if (!selectedSessionId) {
      setSession(null)
      setMessages([])
      setRunning(false)
      const list = providersListRef.current
      const targetProvObj =
        list.find((p) => p.provider === defaultProvider && p.available) ??
        list.find((p) => p.available) ??
        null
      const nextProv = targetProvObj?.provider || defaultProvider
      const modelMatches = defaultModel && targetProvObj?.models?.some((m) => m.id === defaultModel)
      const nextMod = targetProvObj
        ? modelMatches
          ? defaultModel
          : targetProvObj.defaultModel || targetProvObj.models?.[0]?.id || ''
        : defaultModel
      const { levels } = getThinkingCatalog(list, nextProv, nextMod)
      const nextThink =
        defaultThinkingLevel && levels.some((l) => l.value === defaultThinkingLevel)
          ? defaultThinkingLevel
          : ''
      setSelectedProvider(nextProv)
      setSelectedModel(nextMod)
      setSelectedThinkingLevel(nextThink)
      textareaRef.current?.focus()
      return
    }
    let alive = true
    api
      .getChatSession(selectedSessionId)
      .then((detail) => {
        if (!alive) return
        setSession(detail.session)
        if (snapshotSession.current !== selectedSessionId) {
          setMessages(detail.messages ?? [])
          setRunning(detail.running)
        }
        // Restore last used local CLI/model on this session if available
        const list = providersListRef.current
        const lastAssistant = [...(detail.messages ?? [])].reverse().find((m) => m.role === 'assistant' && m.provider)
        const matchedProv = lastAssistant?.provider
          ? list.find((p) => p.provider === lastAssistant.provider && p.available)
          : undefined
        if (matchedProv) {
          const nextMod = lastAssistant?.model || ''
          setSelectedProvider(matchedProv.provider)
          setSelectedModel(nextMod)
          const { levels } = getThinkingCatalog(list, matchedProv.provider, nextMod)
          setSelectedThinkingLevel((cur) => (cur && levels.some((l) => l.value === cur) ? cur : ''))
        }
      })
      .catch((err) => {
        if (!alive) return
        onNotify(String(err), true)
      })
    return () => {
      alive = false
      selectedSessionRef.current = ''
    }
  }, [selectedSessionId])

  // Subscribe to session SSE stream
  useEffect(() => {
    if (!selectedSessionId) return
    let snapshotSeq = 0
    const es = new EventSource(`/api/chat/sessions/${encodeURIComponent(selectedSessionId)}/events`)
    es.addEventListener('chat_snapshot', (ev) => {
      try {
        const snap = JSON.parse((ev as MessageEvent).data)
        snapshotSeq = snap.snapshotSeq ?? 0
        snapshotSession.current = selectedSessionId
        if (snap.session) setSession(snap.session)
        if (Array.isArray(snap.messages)) setMessages(snap.messages)
        setRunning(Boolean(snap.running))
      } catch {
        // ignore
      }
    })
    es.addEventListener('chat_event', (ev) => {
      try {
        const data = JSON.parse((ev as MessageEvent).data) as SequencedChatEvent
        if (!isNewChatEvent(data, snapshotSeq)) return
        const backup = regenerateBackup.current
        setMessages((prev) => applyChatEvent(prev, data, backup))
        const terminal = data.type === 'done' || data.type === 'error'
        setRunning(!terminal)
        if (terminal && backup?.id === data.messageId) regenerateBackup.current = null
        if (data.type === 'done') void onSessionMutated()
        if (data.type === 'error' && backup?.id === data.messageId && backup.content && data.error) {
          onNotify(data.error, true)
        }
        if (data.type === 'error' && backup?.id !== data.messageId) {
          // A session opened mid-regeneration has no local copy of the previous answer.
          void api.getChatSession(selectedSessionId).then((detail) => {
            if (selectedSessionRef.current !== selectedSessionId) return
            const stored = detail.messages.find((m) => m.id === data.messageId)
            if (!stored) return
            setMessages((prev) => prev.map((m) =>
              m.id === stored.id && m.status === 'failed' && (m.version ?? 0) <= (stored.version ?? 0) ? stored : m,
            ))
          }).catch((err) => onNotify(String(err), true))
        }
      } catch {
        // ignore
      }
    })
    return () => {
      es.close()
      snapshotSession.current = ''
    }
  }, [selectedSessionId])

  // Smart auto-scroll
  useEffect(() => {
    const el = scrollRef.current
    if (!el || !stickToBottomRef.current) return
    el.scrollTop = el.scrollHeight
  }, [messages, running])

  // Esc cancels running generation
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && running && selectedSessionId) {
        void handleStop()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [running, selectedSessionId, stoppingSession])

  // Query project files for @file autocomplete
  useEffect(() => {
    if (fileQuery === null || !project) {
      setFileMatches([])
      return
    }
    let alive = true
    const timer = setTimeout(() => {
      api
        .listProjectFiles(project.id, fileQuery, 10)
        .then((res) => {
          if (alive) {
            setFileMatches(res.files ?? [])
            setPopupIndex(0)
          }
        })
        .catch(() => {
          if (alive) setFileMatches([])
        })
    }, 100)
    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [fileQuery, project?.id])

  // Local scanned CLI tool options: strictly list currently available CLIs only
  const cliToolOptions = useMemo<PopoverOption[]>(() => {
    const installed = providersList.filter((p) => p.available)
    return installed.map((p) => ({
      value: p.provider,
      label: p.label,
      meta: p.models?.length ? `${p.models.length} 模型` : 'CLI 默认',
      description: p.binaryPath,
      dot: 'ok' as const,
    }))
  }, [providersList])

  // Real scanned models for the selected local CLI tool
  const modelOptions = useMemo<PopoverOption[]>(() => {
    const list = currentProviderObj?.models ?? []
    const opts: PopoverOption[] = list.map((m) => ({
      value: m.id,
      label: m.label || m.id,
      meta: m.isDefault ? '默认' : undefined,
      description: m.label !== m.id ? m.id : undefined,
    }))
    if (opts.length === 0) {
      opts.push({ value: '', label: 'CLI 默认模型' })
    }
    return opts
  }, [currentProviderObj])

  // Runtime-native thinking/reasoning effort levels for the selected CLI + model
  const activeProviderId = currentProviderObj?.provider || selectedProvider
  const thinkingOptions = useMemo<PopoverOption[]>(
    () => buildThinkingOptions(providersList, activeProviderId, selectedModel, selectedThinkingLevel),
    [providersList, activeProviderId, selectedModel, selectedThinkingLevel],
  )
  const isCurrentDefault =
    activeProviderId === defaultProvider &&
    selectedModel === defaultModel &&
    selectedThinkingLevel === defaultThinkingLevel
  const defaultFooterActions =
    onChangeDefaultCli && activeProviderId && !isCurrentDefault
      ? [
          {
            label: '设为新对话默认模型',
            onClick: () => {
              onChangeDefaultCli(activeProviderId, selectedModel, selectedThinkingLevel)
              onNotify('已将当前 CLI 与模型设为新对话默认')
            },
          },
        ]
      : []

  // Reset repo focus when switching projects
  useEffect(() => {
    setSelectedRepoPath('')
  }, [project?.id])

  const repoScopeOptions = useMemo<PopoverOption[]>(() => {
    if (!project) return []
    const repos = project.repos ?? []
    if (repos.length === 0) {
      return [{ value: '', label: project.repoPath.split('/').pop() || project.repoPath, description: project.repoPath }]
    }
    return [
      {
        value: '',
        label: `全部 ${repos.length} 个仓库`,
        description: project.repoPath,
        group: '工作区全局',
      },
      ...repos.map((r) => ({
        value: r.path,
        label: r.name,
        meta: r.primary ? '主仓' : r.role || undefined,
        description: r.path,
        group: '聚焦单仓',
      })),
    ]
  }, [project])

  function handleSelectProvider(nextProv: string) {
    setSelectedProvider(nextProv)
    const pObj = providersList.find((p) => p.provider === nextProv)
    const nextModel = pObj?.defaultModel || pObj?.models?.[0]?.id || ''
    setSelectedModel(nextModel)
    const { levels } = getThinkingCatalog(providersList, nextProv, nextModel)
    const nextThinking = levels.some((l) => l.value === selectedThinkingLevel) ? selectedThinkingLevel : ''
    setSelectedThinkingLevel(nextThinking)
  }

  function handleSelectModel(nextModel: string) {
    setSelectedModel(nextModel)
    const { levels } = getThinkingCatalog(providersList, activeProviderId, nextModel)
    const nextThinking = levels.some((l) => l.value === selectedThinkingLevel) ? selectedThinkingLevel : ''
    setSelectedThinkingLevel(nextThinking)
  }

  function handleSelectThinking(nextLevel: string) {
    setSelectedThinkingLevel(nextLevel)
  }

  function handleScroll() {
    const el = scrollRef.current
    if (!el) return
    const dist = el.scrollHeight - el.scrollTop - el.clientHeight
    const nearBottom = dist < 80
    stickToBottomRef.current = nearBottom
    setShowScrollBottom(!nearBottom)
  }

  function handleInputChange(val: string) {
    setInput(val)
    const ta = textareaRef.current
    if (ta) {
      ta.style.height = 'auto'
      ta.style.height = `${Math.min(ta.scrollHeight, 200)}px`
    }
    if (val.startsWith('/') && !val.includes(' ') && !val.includes('\n')) {
      setSlashQuery(val.slice(1).toLowerCase())
      setFileQuery(null)
      setPopupIndex(0)
      return
    }
    setSlashQuery(null)
    const m = val.match(/(?:^|\s)@([^\s@]*)$/)
    if (m) {
      setFileQuery(m[1])
    } else {
      setFileQuery(null)
    }
  }

  const matchingSlash = useMemo(() => {
    if (slashQuery === null) return []
    return SLASH_COMMANDS.filter(
      (c) => c.cmd.slice(1).includes(slashQuery) || c.label.toLowerCase().includes(slashQuery),
    )
  }, [slashQuery])

  function insertFileRef(filePath: string) {
    setInput((prev) => prev.replace(/@[^\s@]*$/, `@${filePath} `))
    setFileQuery(null)
    textareaRef.current?.focus()
  }

  function insertSlash(insertText: string) {
    setInput(insertText)
    setSlashQuery(null)
    textareaRef.current?.focus()
  }

  async function handleSend(overrideText?: string) {
    const text = (overrideText ?? input).trim()
    if (!text || !project || running) return
    const prov = currentProviderObj?.provider || selectedProvider
    const mod = selectedModel
    setInput('')
    setFileQuery(null)
    setSlashQuery(null)
    setPlusMenuOpen(false)
    if (textareaRef.current) textareaRef.current.style.height = 'auto'

    let sid = selectedSessionId
    try {
      if (!sid) {
        const created = await api.createChatSession({
          projectId: project.id,
          modelAlias: prov ? `${prov}:${mod}` : 'fast',
        })
        if (selectedSessionRef.current !== sid) return
        sid = created.id
        selectedSessionRef.current = sid
        setSession(created)
        onSelectSession(created.id)
        await onSessionMutated()
      }
      if (selectedSessionRef.current === sid) {
        stickToBottomRef.current = true
        setRunning(true)
      }
      const res = await api.sendChatMessage(sid, {
        content: text,
        provider: prov,
        model: mod,
        thinkingLevel: selectedThinkingLevel || undefined,
        workspacePath: selectedRepoPath || undefined,
        allowPlatformTools: true,
        async: true,
      })
      if (selectedSessionRef.current !== sid) return
      setSession(res.session)
      setMessages((prev) => mergeChatStart(prev, res.assistantMessage, res.userMessage))
      await onSessionMutated()
    } catch (err) {
      await recoverFailedChatSend(sid, selectedSessionRef, err, setRunning, onNotify, onSessionMutated)
    }
  }

  async function handleStop() {
    if (!selectedSessionId || stoppingSession === selectedSessionId) return
    setStoppingSession(selectedSessionId)
    const isSelected = () => selectedSessionRef.current === selectedSessionId
    try {
      const detail = await waitForChatStop(selectedSessionId, isSelected)
      if (!isSelected()) return
      if (detail) setMessages(detail.messages)
      setRunning(false)
    } catch (err) {
      onNotify(String(err), true)
    }
  }

  async function handleRegenerate(msgId: string) {
    if (!selectedSessionId || running) return
    const original = messages.find((m) => m.id === msgId)
    if (!original) return
    const prov = currentProviderObj?.provider || selectedProvider
    regenerateBackup.current = original
    // The next turn reuses this ID. Start its content and steps before the first SSE event.
    setMessages((prev) => prev.map((m) => m.id === msgId ? {
      id: msgId, sessionId: selectedSessionId, role: 'assistant', createdAt: original.createdAt,
      content: '', status: 'running', version: (original.version ?? 0) + 1,
    } : m))
    try {
      setRunning(true)
      const updated = await api.regenerateChatMessage(selectedSessionId, {
        messageId: msgId,
        provider: prov,
        model: selectedModel,
        thinkingLevel: selectedThinkingLevel || undefined,
        allowPlatformTools: true,
        async: true,
      })
      if (selectedSessionRef.current !== selectedSessionId) return
      setMessages((prev) => mergeChatStart(prev, updated))
    } catch (err) {
      if (selectedSessionRef.current !== selectedSessionId) return
      if (regenerateBackup.current === original) {
        regenerateBackup.current = null
        setMessages((prev) => prev.map((m) => m.id === msgId ? original : m))
      }
      setRunning(false)
      onNotify(String(err), true)
    } finally {
      setStoppingSession((id) => id === selectedSessionId ? null : id)
    }
  }

  async function handleDeleteMsg(msgId: string) {
    if (!selectedSessionId || running) return
    try {
      await api.deleteChatMessage(selectedSessionId, msgId)
      setMessages((prev) => prev.filter((m) => m.id !== msgId))
    } catch (err) {
      onNotify(String(err), true)
    }
  }

  function handleCopy(id: string, text: string) {
    void navigator.clipboard.writeText(text)
    setCopiedId(id)
    setTimeout(() => setCopiedId((cur) => (cur === id ? null : cur)), 1500)
  }

  async function handlePromoteSubmit() {
    if (!selectedSessionId) return
    setPromoting(true)
    try {
      const res = await api.promoteChatSession(selectedSessionId, {
        title: promoteTitle.trim() || undefined,
        workflowTemplateId: promoteWfId || undefined,
        autoStart: true,
      })
      setSession(res.session)
      setPromoteOpen(false)
      await onSessionMutated()
      onNotify(`已转为 SOP 需求「${res.task.title}」并启动执行`)
      onOpenTask(res.task.id)
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setPromoting(false)
    }
  }

  const lastAssistantId = useMemo(() => {
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i].role === 'assistant') return messages[i].id
    }
    return ''
  }, [messages])

  const wfOptions = useMemo<PopoverOption[]>(
    () =>
      workflows.map((w) => ({
        value: w.id,
        label: w.name,
        meta: `${w.nodes.length} 步`,
        description: w.description,
        group: w.projectId ? '项目专属 SOP' : '全局 SOP',
      })),
    [workflows],
  )

  const selectedCliAvailable = Boolean(currentProviderObj?.available) && cliToolOptions.length > 0

  return (
    <div className="copilot-shell">
      {historyOpen && (
        <div
          className="copilot-history-backdrop"
          aria-hidden="true"
          onClick={() => toggleHistory(false)}
        />
      )}

      <aside
        className={`copilot-history ${historyOpen ? 'open' : 'collapsed'}`}
        aria-label="研发助手历史对话"
      >
        <div className="copilot-history-head">
          <span className="copilot-history-title">最近对话</span>
          <div className="copilot-history-actions">
            <button
              type="button"
              className="sb-icon-btn xs"
              title="新建对话"
              aria-label="新建对话"
              onClick={handleNewChatClick}
            >
              <Plus size={14} />
            </button>
            <button
              type="button"
              className="sb-icon-btn xs"
              title="收起对话列表"
              aria-label="收起对话列表"
              onClick={() => toggleHistory(false)}
            >
              <PanelLeftClose size={14} />
            </button>
          </div>
        </div>

        {sessions.length > 0 && (
          <div className="copilot-history-search">
            <Search size={12} />
            <input
              type="text"
              value={sessionQuery}
              onChange={(e) => setSessionQuery(e.target.value)}
              placeholder="筛选对话…"
              aria-label="筛选对话"
            />
            {sessionQuery && (
              <button
                type="button"
                className="sb-icon-btn xs"
                aria-label="清空筛选"
                onClick={() => setSessionQuery('')}
              >
                <X size={11} />
              </button>
            )}
          </div>
        )}

        <div className="copilot-history-list">
          {filteredSessions.length === 0 ? (
            <div className="copilot-history-empty">
              {sessionQuery ? '无匹配对话' : '暂无历史对话'}
            </div>
          ) : (
            filteredSessions.map((s) => {
              const active = s.id === selectedSessionId
              const isRenaming = renamingId === s.id
              const isConfirmingDel = confirmDeleteId === s.id
              return (
                <div
                  key={s.id}
                  className={`copilot-history-row ${active ? 'active' : ''}`}
                  onClick={() => {
                    if (!isRenaming) handleSelectHistorySession(s.id)
                  }}
                  onDoubleClick={() => {
                    if (!onRenameSession) return
                    setRenamingId(s.id)
                    setRenameDraft(s.title)
                  }}
                >
                  {isRenaming ? (
                    <input
                      className="copilot-rename-input"
                      value={renameDraft}
                      autoFocus
                      onChange={(e) => setRenameDraft(e.target.value)}
                      onBlur={() => void commitRename(s.id)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter') void commitRename(s.id)
                        if (e.key === 'Escape') setRenamingId(null)
                      }}
                      onClick={(e) => e.stopPropagation()}
                    />
                  ) : (
                    <>
                      {s.pinned && <Pin size={11} className="copilot-pin-mark" />}
                      <span className="copilot-history-title-text" title={s.title}>
                        {s.title}
                      </span>
                      {(onTogglePinSession || onDeleteSession) && (
                        <div
                          className={`copilot-history-hover ${isConfirmingDel ? 'visible' : ''}`}
                          onClick={(e) => e.stopPropagation()}
                        >
                          {isConfirmingDel ? (
                            <>
                              <button
                                type="button"
                                className="sb-icon-btn xs danger"
                                title="确认删除"
                                onClick={() => {
                                  setConfirmDeleteId(null)
                                  if (onDeleteSession) void onDeleteSession(s.id)
                                }}
                              >
                                <Check size={11} />
                              </button>
                              <button
                                type="button"
                                className="sb-icon-btn xs"
                                title="取消"
                                onClick={() => setConfirmDeleteId(null)}
                              >
                                <X size={11} />
                              </button>
                            </>
                          ) : (
                            <>
                              {onTogglePinSession && (
                                <button
                                  type="button"
                                  className={`sb-icon-btn xs ${s.pinned ? 'pinned' : ''}`}
                                  title={s.pinned ? '取消置顶' : '置顶'}
                                  onClick={() => void onTogglePinSession(s)}
                                >
                                  <Pin size={11} />
                                </button>
                              )}
                              {onDeleteSession && (
                                <button
                                  type="button"
                                  className="sb-icon-btn xs"
                                  title="删除对话"
                                  onClick={() => setConfirmDeleteId(s.id)}
                                >
                                  <Trash2 size={11} />
                                </button>
                              )}
                            </>
                          )}
                        </div>
                      )}
                    </>
                  )}
                </div>
              )
            })
          )}
        </div>
      </aside>

      <div className="copilot-page">
        {/* Minimalist 48px Header */}
        <header className="copilot-header">
          <div className="copilot-header-left">
            {!historyOpen && (
              <button
                type="button"
                className="sb-icon-btn"
                title="展开对话列表"
                aria-label="展开对话列表"
                onClick={() => toggleHistory(true)}
              >
                <PanelLeft size={16} />
              </button>
            )}
            {project && (
              <>
                <span className="copilot-project-crumb">{project.name}</span>
                <span className="copilot-crumb-sep" aria-hidden="true">/</span>
              </>
            )}
            <span className="copilot-title">{session?.title || '新对话'}</span>
          </div>
          <div className="copilot-header-actions">
            {!historyOpen && (
              <button
                type="button"
                className="btn ghost sm"
                onClick={handleNewChatClick}
              >
                <Plus size={13} />
                <span>新对话</span>
              </button>
            )}
            {session?.promotedTaskId ? (
              <button
                type="button"
                className="btn secondary sm"
                onClick={() => onOpenTask(session.promotedTaskId!)}
              >
                <span>查看关联任务</span>
                <ArrowUpRight size={13} />
              </button>
            ) : (
              messages.length > 0 && (
                <button
                  type="button"
                  className="btn secondary sm"
                  onClick={() => {
                    setPromoteTitle(session?.title || '')
                    setPromoteWfId(project?.defaultWorkflowId || workflows[0]?.id || '')
                    setPromoteOpen(true)
                  }}
                >
                  <Layers size={13} />
                  <span>转为 SOP 需求</span>
                </button>
              )
            )}
          </div>
        </header>

      {/* Main Message Stream or LoopForge-style Centered Welcome */}
      <div ref={scrollRef} className="copilot-scroll" onScroll={handleScroll}>
        {messages.length === 0 ? (
          <div className="copilot-welcome">
            <div className="copilot-brand-hero">
              <div className="copilot-emblem">
                <BrandMark size={26} />
              </div>
              <div style={{ textAlign: 'left' }}>
                <h1>AgentPlatform</h1>
                <p className="copilot-welcome-tagline">把想法，变成受控交付的下一步。</p>
              </div>
            </div>

            <div className="copilot-starter-grid" style={{ marginTop: 28 }}>
              {STARTERS.map((st) => {
                const Icon = st.icon
                return (
                  <button
                    key={st.title}
                    type="button"
                    className="copilot-starter-card"
                    onClick={() => void handleSend(st.prompt)}
                  >
                    <div className="copilot-starter-head">
                      <Icon size={15} />
                      <span>{st.title}</span>
                    </div>
                    <div className="copilot-starter-desc">{st.desc}</div>
                  </button>
                )
              })}
            </div>
          </div>
        ) : (
          <div className="copilot-messages">
            {messages.map((m) => {
              if (m.role === 'user') {
                return (
                  <div key={m.id} className="msg-row user">
                    <div className="msg-user-bubble">{m.content}</div>
                  </div>
                )
              }
              const isStreamingThis = m.status === 'running'
              const actions = (m.steps ?? [])
                .map((s) => s.action)
                .filter((a): a is PlatformAction => Boolean(a))
              const provLabel =
                providersList.find((p) => p.provider === m.provider)?.label || m.provider || 'Copilot'

              return (
                <div key={m.id} className="msg-row assistant">
                  <div className="msg-assistant">
                    <div className="msg-assistant-meta">
                      <span className="msg-assistant-name">{provLabel}</span>
                      {m.model && <span className="mono">{m.model}</span>}
                      {m.durationMs ? (
                        <span className="tabular-nums">{(m.durationMs / 1000).toFixed(1)}s</span>
                      ) : null}
                      {isStreamingThis && (
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4, color: 'var(--accent)' }}>
                          <Loader2 size={12} className="spin" />
                          思考与执行中
                        </span>
                      )}
                    </div>

                    {(() => {
                      const timelineSteps = buildTimelineFromChatSteps(m.steps ?? [], isStreamingThis)
                      if (timelineSteps.length === 0 && !isStreamingThis) return null
                      const hasUnknownUsage = !m.usage || Object.keys(m.usage).length === 0
                      const usageEntries = Object.entries(m.usage ?? {})
                      let chatUsageStr: string | undefined
                      if (!hasUnknownUsage && usageEntries.length > 0) {
                        const totalIn = usageEntries.reduce((a, [, u]) => a + (u.inputTokens || 0), 0)
                        const totalOut = usageEntries.reduce((a, [, u]) => a + (u.outputTokens || 0), 0)
                        if (totalIn > 0 || totalOut > 0) {
                          chatUsageStr = `Token：输入 ${totalIn.toLocaleString()} / 输出 ${totalOut.toLocaleString()}`
                        }
                      }
                      return (
                        <AgentActivityTimeline
                          steps={timelineSteps}
                          running={isStreamingThis}
                          totalDurationMs={m.durationMs}
                          modelLabel={m.model ? `${provLabel} (${m.model})` : provLabel}
                          usageText={chatUsageStr}
                          emptyRunningLabel="正在连接模型并梳理思路…"
                        />
                      )
                    })()}

                    {actions.length > 0 && (
                      <PlatformActionCards actions={actions} knowledgeItems={knowledgeItems} onNavigateLink={onNavigateLink} onNotify={onNotify} />
                    )}

                    {m.content && <MarkdownRenderer content={m.content} />}

                    {m.status === 'failed' && m.errorMessage && (
                      <div className="msg-error-box">{m.errorMessage}</div>
                    )}

                    {!isStreamingThis && (
                      <div className="msg-hover-actions">
                        <button
                          type="button"
                          className="msg-action-btn"
                          onClick={() => handleCopy(m.id, m.content)}
                        >
                          {copiedId === m.id ? <Check size={12} /> : <Copy size={12} />}
                          <span>{copiedId === m.id ? '已复制' : '复制'}</span>
                        </button>
                        {m.id === lastAssistantId && (
                          <button
                            type="button"
                            className="msg-action-btn"
                            onClick={() => void handleRegenerate(m.id)}
                          >
                            <RefreshCw size={12} />
                            <span>重新生成</span>
                          </button>
                        )}
                        <button
                          type="button"
                          className="msg-action-btn"
                          onClick={() => void handleDeleteMsg(m.id)}
                        >
                          <Trash2 size={12} />
                          <span>删除</span>
                        </button>
                      </div>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        )}

        {showScrollBottom && (
          <button
            type="button"
            className="scroll-bottom-btn"
            onClick={() => {
              stickToBottomRef.current = true
              scrollRef.current?.scrollTo({ top: scrollRef.current.scrollHeight, behavior: 'smooth' })
              setShowScrollBottom(false)
            }}
          >
            <ArrowDown size={13} />
            <span>回到底部</span>
          </button>
        )}
      </div>

      {/* LoopForge-Style Context Shelf + Floating Composer */}
      <div className="copilot-composer-wrap">
        <div className="copilot-composer-inner">
          {slashQuery !== null && matchingSlash.length > 0 && (
            <div className="composer-popup">
              {matchingSlash.map((item, idx) => (
                <button
                  key={item.cmd}
                  type="button"
                  className={`composer-popup-item ${idx === popupIndex ? 'active' : ''}`}
                  onClick={() => insertSlash(item.insert)}
                >
                  <BookOpen size={13} />
                  <span className="mono">{item.cmd}</span>
                  <span className="composer-popup-desc">{item.label}</span>
                </button>
              ))}
            </div>
          )}

          {fileQuery !== null && fileMatches.length > 0 && (
            <div className="composer-popup">
              {fileMatches.map((fp, idx) => (
                <button
                  key={fp}
                  type="button"
                  className={`composer-popup-item ${idx === popupIndex ? 'active' : ''}`}
                  onClick={() => insertFileRef(fp)}
                >
                  <FileCode2 size={13} />
                  <span className="mono">{fp}</span>
                </button>
              ))}
            </div>
          )}

          {plusMenuOpen && (
            <div className="composer-popup" style={{ maxWidth: 260, right: 'auto' }}>
              <button
                type="button"
                className="composer-popup-item"
                onClick={() => {
                  setPlusMenuOpen(false)
                  handleInputChange(input + (input && !input.endsWith(' ') ? ' @' : '@'))
                  textareaRef.current?.focus()
                }}
              >
                <FileCode2 size={13} />
                <span>引用仓库文件</span>
                <span className="composer-popup-desc">@</span>
              </button>
              <button
                type="button"
                className="composer-popup-item"
                onClick={() => {
                  setPlusMenuOpen(false)
                  handleInputChange('/')
                  textareaRef.current?.focus()
                }}
              >
                <Terminal size={13} />
                <span>平台快捷指令</span>
                <span className="composer-popup-desc">/</span>
              </button>
            </div>
          )}

          {/* Multi-repo Scope Selector (shown only when project has > 1 repo) */}
          {(project?.repos?.length ?? 0) > 1 && (
            <div className="composer-context-shelf">
              <PopoverSelect
                ariaLabel="对话仓库范围"
                value={selectedRepoPath}
                options={repoScopeOptions}
                onChange={setSelectedRepoPath}
                variant="ghost"
                size="sm"
                placement="top"
                icon={<GitBranch size={12} />}
                placeholder="仓库范围"
              />
            </div>
          )}

          <div className="copilot-composer">
            <textarea
              ref={textareaRef}
              className="copilot-textarea"
              rows={2}
              value={input}
              placeholder="聊聊你的想法，或交给我一件事（如定制项目专属 SOP、创建 Agent、排查代码并建单）…"
              onChange={(e) => handleInputChange(e.target.value)}
              onKeyDown={(e) => {
                if (slashQuery !== null && matchingSlash.length > 0) {
                  if (e.key === 'ArrowDown') {
                    e.preventDefault()
                    setPopupIndex((i) => (i + 1) % matchingSlash.length)
                    return
                  }
                  if (e.key === 'ArrowUp') {
                    e.preventDefault()
                    setPopupIndex((i) => (i - 1 + matchingSlash.length) % matchingSlash.length)
                    return
                  }
                  if (e.key === 'Enter' || e.key === 'Tab') {
                    e.preventDefault()
                    insertSlash(matchingSlash[popupIndex]?.insert || matchingSlash[0].insert)
                    return
                  }
                }
                if (fileQuery !== null && fileMatches.length > 0) {
                  if (e.key === 'ArrowDown') {
                    e.preventDefault()
                    setPopupIndex((i) => (i + 1) % fileMatches.length)
                    return
                  }
                  if (e.key === 'ArrowUp') {
                    e.preventDefault()
                    setPopupIndex((i) => (i - 1 + fileMatches.length) % fileMatches.length)
                    return
                  }
                  if (e.key === 'Enter' || e.key === 'Tab') {
                    e.preventDefault()
                    insertFileRef(fileMatches[popupIndex] || fileMatches[0])
                    return
                  }
                }
                if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                  e.preventDefault()
                  void handleSend()
                }
              }}
            />

            {/* LoopForge-Style Bottom Control Bar: [+] [Local CLI Tool ▾] [Local Model ▾] [Permission ▾]  [↑] */}
            <div className="copilot-composer-bar">
              <div className="copilot-composer-left">
                <button
                  type="button"
                  className="icon-btn"
                  title="引用文件 (@) 或快捷指令 (/)"
                  onClick={() => setPlusMenuOpen((v) => !v)}
                >
                  <Plus size={15} />
                </button>

                {/* 1. Scanned Local CLI Tool */}
                <PopoverSelect
                  ariaLabel="选择当前对话 CLI"
                  value={currentProviderObj?.provider || selectedProvider}
                  options={cliToolOptions}
                  onChange={handleSelectProvider}
                  variant="ghost"
                  placement="top"
                  size="sm"
                  icon={<Terminal size={13} />}
                  triggerDot={providersList.length > 0 && !selectedCliAvailable ? 'warn' : undefined}
                  placeholder="选择本机 CLI"
                  footerActions={[
                    ...defaultFooterActions,
                    { label: '管理我的开发机与本地 CLI（个人设置）', onClick: onOpenPersonalRuntime },
                  ]}
                />

                {/* 2. Real Scanned Model for that Local CLI Tool */}
                <PopoverSelect
                  value={selectedModel}
                  options={modelOptions}
                  onChange={handleSelectModel}
                  variant="ghost"
                  placement="top"
                  size="sm"
                  searchable={modelOptions.length > 6}
                  searchPlaceholder="筛选模型…"
                  icon={<Cpu size={13} />}
                  placeholder="CLI 默认模型"
                  footerActions={defaultFooterActions.length > 0 ? defaultFooterActions : undefined}
                />

                {/* 3. Runtime-native Thinking / Reasoning Effort Level */}
                {thinkingOptions.length > 0 && (
                  <PopoverSelect
                    value={selectedThinkingLevel}
                    options={thinkingOptions}
                    onChange={handleSelectThinking}
                    variant="ghost"
                    placement="top"
                    size="sm"
                    icon={<Brain size={13} />}
                    placeholder="思考等级"
                  />
                )}
              </div>

              <div className="copilot-composer-right">
                {running ? (
                  <button
                    type="button"
                    className="composer-send-btn stop"
                    title="停止生成 (Esc)"
                    onClick={() => void handleStop()}
                  >
                    <Square size={12} fill="currentColor" />
                  </button>
                ) : (
                  <button
                    type="button"
                    className="composer-send-btn"
                    disabled={!input.trim() || !project}
                    title="发送 (Enter)"
                    onClick={() => void handleSend()}
                  >
                    <ArrowUp size={15} />
                  </button>
                )}
              </div>
            </div>
          </div>
        </div>
      </div>

      {/* Promote Session to SOP Task Modal */}
      {promoteOpen && (
        <div className="backdrop center" onClick={() => setPromoteOpen(false)}>
          <div className="modal-card" style={{ maxWidth: 480 }} onClick={(e) => e.stopPropagation()}>
            <div className="drawer-head">
              <h2>将当前对话转为 SOP 需求任务</h2>
              <button type="button" className="icon-btn" onClick={() => setPromoteOpen(false)}>
                <X size={15} />
              </button>
            </div>
            <div className="drawer-body">
              <div className="field-group">
                <label className="field-label">需求标题</label>
                <input
                  className="input"
                  value={promoteTitle}
                  onChange={(e) => setPromoteTitle(e.target.value)}
                  placeholder="输入清晰的需求标题"
                />
              </div>
              <div className="field-group">
                <label className="field-label">选用 SOP 编排流程</label>
                <PopoverSelect
                  value={promoteWfId}
                  options={wfOptions}
                  onChange={setPromoteWfId}
                  placeholder="选择 SOP 流程"
                />
              </div>
              <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
                当前会话的完整上下文将自动注入任务背景，并在独立 Git Worktree 中按所选 SOP 推进执行。
              </p>
            </div>
            <div className="drawer-foot">
              <button type="button" className="btn ghost" onClick={() => setPromoteOpen(false)}>
                取消
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={promoting}
                onClick={() => void handlePromoteSubmit()}
              >
                {promoting ? '创建中…' : '创建并启动 SOP'}
              </button>
            </div>
          </div>
        </div>
      )}
      </div>
    </div>
  )
}
