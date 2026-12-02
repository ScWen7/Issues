import { Menu, Search, X } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, onUnauthorized } from './api'
import { deriveMacroStatus, parseTaskIdFromLocation } from './utils'
import type {
  Agent,
  AliasConfig,
  AppEntityEvent,
  AttemptEvent,
  AuthStatusResponse,
  ChatSession,
  DeliveryFlow,
  HarnessAsset,
  HarnessBinding,
  KnowledgeItem,
  Notification,
  Project,
  ProjectStageSOPItem,
  RunDetailResponse,
  RuntimeProvidersResponse,
  StageKey,
  Task,
  TaskAssignmentEvent,
  ThemeMode,
  User,
  WorkflowTemplate,
} from './types'
import { AgentsView } from './components/AgentsView'
import { AuthGate } from './components/AuthGate'
import { ChatView } from './components/ChatView'
import { CommandPalette } from './components/CommandPalette'
import { HarnessView } from './components/HarnessView'
import { BrandMark } from './components/Icons'
import { KnowledgeView } from './components/KnowledgeView'
import { NewProjectModal } from './components/NewProjectModal'
import { NewTaskDrawer } from './components/NewTaskDrawer'
import { NotificationPopover } from './components/NotificationPopover'
import { PersonalSettingsView, type PersonalTab } from './components/PersonalSettingsView'
import {
  PlatformSettingsView,
  type PlatformBaselineKind,
  type PlatformTab,
} from './components/PlatformSettingsView'
import { ProjectSettingsView, type ProjectTab } from './components/ProjectSettingsView'
import { RetryModal } from './components/RetryModal'
import { Sidebar, type NavTab } from './components/Sidebar'
import { StatsView } from './components/StatsView'
import { TaskHub } from './components/TaskHub'
import { TaskWorkspace } from './components/TaskWorkspace'
import { WorkflowsView } from './components/WorkflowsView'

const THEME_STORAGE_KEY = 'agentplatform.theme'
const DEFAULT_CLI_KEY = 'agentplatform.defaultProvider'
const DEFAULT_MODEL_KEY = 'agentplatform.defaultModel'
const DEFAULT_THINKING_KEY = 'agentplatform.defaultThinkingLevel'

function resolveEffectiveTheme(mode: ThemeMode): 'light' | 'dark' {
  if (mode === 'light' || mode === 'dark') return mode
  if (typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: dark)').matches) {
    return 'dark'
  }
  return 'light'
}

export function App() {
  const [auth, setAuth] = useState<AuthStatusResponse | null>(null)
  const [authError, setAuthError] = useState('')
  const authVersion = useRef(0)
  const [theme, setTheme] = useState<ThemeMode>(() => {
    try {
      const saved = localStorage.getItem(THEME_STORAGE_KEY)
      if (saved === 'light' || saved === 'dark' || saved === 'system') return saved
    } catch {
      // ignore storage errors
    }
    return 'system'
  })
  useEffect(() => {
    try {
      localStorage.setItem(THEME_STORAGE_KEY, theme)
    } catch {
      // ignore storage errors
    }
    const meta = document.querySelector('meta[name="color-scheme"]')
    if (meta) {
      meta.setAttribute('content', theme === 'system' ? 'light dark' : theme)
    }
    const apply = () => document.documentElement.setAttribute('data-theme', resolveEffectiveTheme(theme))
    apply()
    const onStorage = (e: StorageEvent) => {
      if (e.key === THEME_STORAGE_KEY && (e.newValue === 'light' || e.newValue === 'dark' || e.newValue === 'system')) {
        setTheme(e.newValue)
      }
    }
    window.addEventListener('storage', onStorage)
    if (theme === 'system') {
      const mq = window.matchMedia('(prefers-color-scheme: dark)')
      mq.addEventListener('change', apply)
      return () => {
        window.removeEventListener('storage', onStorage)
        mq.removeEventListener('change', apply)
      }
    }
    return () => window.removeEventListener('storage', onStorage)
  }, [theme])

  const refreshAuth = useCallback(async () => {
    const version = ++authVersion.current
    try {
      const status = await api.getAuthStatus()
      if (version === authVersion.current) {
        setAuth(status)
        setAuthError('')
      }
    } catch (err) {
      if (version === authVersion.current) setAuthError(err instanceof Error ? err.message : '连接失败')
    }
  }, [])
  useEffect(() => {
    void refreshAuth()
    const unsubscribe = onUnauthorized(refreshAuth)
    window.addEventListener('focus', refreshAuth)
    return () => {
      unsubscribe()
      window.removeEventListener('focus', refreshAuth)
      authVersion.current++
    }
  }, [refreshAuth])

  function setSession(user: User | null) {
    authVersion.current++
    setAuthError('')
    setAuth({ authenticated: !!user, setupRequired: false, user })
  }
  if (!auth) return (
    <main className="auth-screen" role="status">
      <div className="auth-placeholder">
        <BrandMark size={22} />
        <span>{authError ? `读取账号状态失败 · ${authError}` : '正在连接工作台…'}</span>
        {authError && <button type="button" className="btn secondary sm" onClick={() => {
          setAuthError('')
          void refreshAuth()
        }}>重试</button>}
      </div>
    </main>
  )
  if (auth.setupRequired || !auth.authenticated || !auth.user) {
    return <AuthGate key={String(auth.setupRequired)} setupRequired={auth.setupRequired} onAuthenticated={setSession} onRefresh={refreshAuth} />
  }
  return <Workspace key={auth.user.id} currentUser={auth.user} onCurrentUserChanged={setSession}
    theme={theme} setTheme={setTheme} onLogout={async () => {
      await api.logout()
      window.history.replaceState(null, '', '/')
      setSession(null)
    }} />
}

function Workspace({ currentUser, onCurrentUserChanged, onLogout, theme, setTheme }: {
  currentUser: User
  onCurrentUserChanged: (user: User) => void
  onLogout: () => Promise<void>
  theme: ThemeMode
  setTheme: React.Dispatch<React.SetStateAction<ThemeMode>>
}) {
  const initialTaskIdRef = useRef(parseTaskIdFromLocation(window.location))
  const [nav, setNav] = useState<NavTab>(initialTaskIdRef.current ? 'tasks' : 'chat')
  const [users, setUsers] = useState<User[]>([])
  const [inbox, setInbox] = useState<{ notifications: Notification[]; unreadCount: number }>({ notifications: [], unreadCount: 0 })
  const inboxVersion = useRef(0)
  const [defaultProvider, setDefaultProvider] = useState<string>(
    () => localStorage.getItem(DEFAULT_CLI_KEY) || 'codebuddy',
  )
  const [defaultModel, setDefaultModel] = useState<string>(
    () => localStorage.getItem(DEFAULT_MODEL_KEY) || '',
  )
  const [defaultThinkingLevel, setDefaultThinkingLevel] = useState<string>(
    () => localStorage.getItem(DEFAULT_THINKING_KEY) || '',
  )

  const [projects, setProjects] = useState<Project[]>([])
  const [selectedProjectId, setSelectedProjectId] = useState<string>('')
  const [flows, setFlows] = useState<DeliveryFlow[]>([])
  const [stageSops, setStageSops] = useState<ProjectStageSOPItem[]>([])
  const [workflows, setWorkflows] = useState<WorkflowTemplate[]>([])
  const [agents, setAgents] = useState<Agent[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [sessions, setSessions] = useState<ChatSession[]>([])
  const [selectedSessionId, setSelectedSessionId] = useState<string>('')
  const [selectedTaskId, setSelectedTaskId] = useState<string>(initialTaskIdRef.current)
  const selectedTaskRef = useRef(selectedTaskId)
  useEffect(() => {
    selectedTaskRef.current = selectedTaskId
    return () => { selectedTaskRef.current = '' }
  }, [selectedTaskId])
  const detailVersion = useRef(0)
  const [assignmentEvents, setAssignmentEvents] = useState<TaskAssignmentEvent[]>([])
  const [taskLoading, setTaskLoading] = useState(false)
  const [taskLoadError, setTaskLoadError] = useState('')
  const [runDetail, setRunDetail] = useState<RunDetailResponse | null>(null)
  const runDetailRef = useRef(runDetail)
  runDetailRef.current = runDetail
  const appliedDetailVersion = useRef(0)
  const initialRunRequests = useRef(new Map<string, ReturnType<typeof api.getRunWorkbench>>())
  const [knowledgeItems, setKnowledgeItems] = useState<KnowledgeItem[]>([])
  const [knowledgeEntryTab, setKnowledgeEntryTab] = useState<'catalog' | 'pending'>('catalog')
  const [focusKnowledgeId, setFocusKnowledgeId] = useState<string | null>(null)
  const [focusHarnessId, setFocusHarnessId] = useState<string | null>(null)
  const [harnessAssets, setHarnessAssets] = useState<HarnessAsset[]>([])
  const [harnessBindings, setHarnessBindings] = useState<HarnessBinding[]>([])
  const [globalAliases, setGlobalAliases] = useState<AliasConfig | null>(null)
  const [cliInventory, setCLIInventory] = useState<RuntimeProvidersResponse['providers'] | null>(null)
  const [runtimeProviders, setRuntimeProviders] = useState<RuntimeProvidersResponse | null>(null)

  const [focusWorkflowId, setFocusWorkflowId] = useState<string | null>(null)
  const [focusStageKey, setFocusStageKey] = useState<StageKey | null>(null)
  const [focusSopKey, setFocusSopKey] = useState<string | null>(null)
  const [platformInitialTab, setPlatformInitialTab] = useState<PlatformTab | null>(null)
  const [platformBaselineKind, setPlatformBaselineKind] = useState<PlatformBaselineKind | null>(null)
  const [focusBaselineAssetId, setFocusBaselineAssetId] = useState<string | null>(null)
  const [focusBaselineKnowledgeId, setFocusBaselineKnowledgeId] = useState<string | null>(null)
  const [focusBaselineStageKey, setFocusBaselineStageKey] = useState<StageKey | null>(null)
  const [projectInitialTab, setProjectInitialTab] = useState<ProjectTab | null>(null)
  const [personalInitialTab, setPersonalInitialTab] = useState<PersonalTab | null>(null)
  const [newTaskOpen, setNewTaskOpen] = useState(false)
  const [newProjectOpen, setNewProjectOpen] = useState(false)
  const [unsavedDirty, setUnsavedDirty] = useState(false)
  const [pendingRouteAction, setPendingRouteAction] = useState<(() => void) | null>(null)
  const unsavedDialogRef = useRef<HTMLDialogElement>(null)
  const [mobileNavOpen, setMobileNavOpen] = useState(false)
  const mobileMenuButton = useRef<HTMLButtonElement>(null)
  const [cmdkOpen, setCmdkOpen] = useState(false)
  const [retryTarget, setRetryTarget] = useState<{
    stageKey: StageKey
    stageName: string
    planNodeKey?: string
    stepKey: string
    stepName: string
    hasDownstream: boolean
  } | null>(null)
  const [toast, setToast] = useState<{ msg: string; err: boolean; notification?: Notification; taskTitle?: string } | null>(null)

  const selectedProjectRef = useRef(selectedProjectId)
  selectedProjectRef.current = selectedProjectId
  const projectsRef = useRef(projects)
  projectsRef.current = projects

  useEffect(() => {
    const el = unsavedDialogRef.current
    if (!el) return
    if (pendingRouteAction) {
      if (!el.open) el.showModal()
    } else if (el.open) {
      el.close()
    }
  }, [pendingRouteAction])

  useEffect(() => {
    if (!unsavedDirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [unsavedDirty])

  const guardNavigation = useCallback(
    (action: () => void) => {
      if (unsavedDirty) {
        setPendingRouteAction(() => action)
        return
      }
      action()
    },
    [unsavedDirty],
  )

  const notify = useCallback((msg: string, err = false) => setToast({ msg, err }), [])
  useEffect(() => {
    if (!toast) return
    const timer = window.setTimeout(() => setToast(null), toast.notification ? 7000 : 3600)
    return () => window.clearTimeout(timer)
  }, [toast])

  const refreshInbox = useCallback(async () => {
    const version = ++inboxVersion.current
    try {
      const result = await api.listNotifications()
      if (version === inboxVersion.current) setInbox(result)
    } catch (err) {
      if (version === inboxVersion.current) notify(String(err), true)
    }
  }, [notify])
  const taskListRef = useRef(tasks)
  taskListRef.current = tasks
  const refreshTasks = useCallback(async (pid: string) => {
    const { tasks } = await api.listTasks(pid)
    if (pid === selectedProjectRef.current) setTasks(tasks ?? [])
  }, [])

  const handleChangeDefaultCli = useCallback((provider: string, model: string, thinkingLevel?: string) => {
    setDefaultProvider(provider)
    setDefaultModel(model)
    localStorage.setItem(DEFAULT_CLI_KEY, provider)
    localStorage.setItem(DEFAULT_MODEL_KEY, model)
    if (thinkingLevel !== undefined) {
      setDefaultThinkingLevel(thinkingLevel)
      localStorage.setItem(DEFAULT_THINKING_KEY, thinkingLevel)
    }
  }, [])

  // Global Cmd+K shortcut
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setCmdkOpen((v) => !v)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const loadGlobalProjects = useCallback(async () => {
    const [res, aliasRes, flowRes] = await Promise.all([
      api.listProjects(),
      api.getMyAliases().catch(() => null),
      api.listFlows(selectedProjectRef.current || undefined).catch(() => null),
    ])
    const list = res.projects ?? []
    setProjects(list)
    if (aliasRes) setGlobalAliases(aliasRes)
    if (flowRes?.flows) setFlows(flowRes.flows)
    setSelectedProjectId((cur) => {
      if (cur && list.some((p) => p.id === cur)) return cur
      return list[0]?.id || ''
    })
  }, [])

  const refreshKnowledge = useCallback(async (projectId = selectedProjectRef.current) => {
    const { items } = await api.listKnowledge({ scope: 'effective', projectId })
    if (projectId === selectedProjectRef.current) setKnowledgeItems(items ?? [])
  }, [])

  useEffect(() => {
    if (nav !== 'knowledge') {
      setFocusKnowledgeId(null)
      setKnowledgeEntryTab('catalog')
    }
    if (nav !== 'harness') setFocusHarnessId(null)
    if (nav !== 'platform-settings') {
      setPlatformBaselineKind(null)
      setFocusBaselineAssetId(null)
      setFocusBaselineKnowledgeId(null)
      setFocusBaselineStageKey(null)
    }
  }, [nav])

  useEffect(() => {
    void api.getCLIAvailability().then(({ providers }) => setCLIInventory(providers)).catch(() => {})
  }, [])

  const needsModelCatalog = nav === 'chat' || nav === 'agents' || nav === 'workflows' ||
    nav === 'platform-settings' || nav === 'personal-settings'
  useEffect(() => {
    if (!needsModelCatalog) return
    if (!selectedProjectId && nav !== 'personal-settings') return
    let disposed = false
    void api.getRuntimeProviders(selectedProjectId || undefined).then((providers) => {
      if (!disposed) setRuntimeProviders(providers)
    }).catch(() => {})
    return () => { disposed = true }
  }, [selectedProjectId, needsModelCatalog, nav])

  const loadProjectData = useCallback(async (projectId: string) => {
    if (!projectId) return
    const [wfRes, flowRes, sopRes, agRes, tRes, sRes, haRes, hbRes] = await Promise.all([
      api.listWorkflows(projectId),
      api.listFlows(projectId).catch(() => null),
      api.listProjectStageSOPs(projectId).catch(() => null),
      api.listAgents(projectId),
      api.listTasks(projectId),
      api.listChatSessions(projectId),
      api.listHarnessAssets({ scope: 'all', projectId }).catch(() => null),
      api.listHarnessBindings({ projectId, includeTeamDefaults: true }).catch(() => null),
      refreshKnowledge(projectId),
    ])
    if (projectId !== selectedProjectRef.current) return
    setWorkflows(wfRes.workflows ?? [])
    if (flowRes?.flows) setFlows(flowRes.flows)
    if (sopRes?.stageSops) setStageSops(sopRes.stageSops)
    setAgents(agRes.agents ?? [])
    setTasks(tRes.tasks ?? [])
    const sessList = sRes.sessions ?? []
    setSessions(sessList)
    setSelectedSessionId((cur) => (cur && sessList.some((s) => s.id === cur) ? cur : ''))
    if (haRes) setHarnessAssets(haRes.assets ?? [])
    if (hbRes) setHarnessBindings(hbRes.bindings ?? [])
  }, [refreshKnowledge])

  const loadTaskRunDetail = useCallback(async (taskId: string) => {
    if (!taskId || taskId !== selectedTaskRef.current) return
    const version = ++detailVersion.current
    const isCurrent = () => taskId === selectedTaskRef.current && version >= appliedDetailVersion.current
    setTaskLoading(true)
    try {
      const tRes = await api.getTask(taskId)
      if (!isCurrent()) return
      const ownerProject = tRes.task?.projectId
      if (ownerProject && ownerProject !== selectedProjectRef.current) {
        setSelectedProjectId(ownerProject)
        const ownerName = projectsRef.current.find((p) => p.id === ownerProject)?.name
        if (ownerName) notify(`已切换到项目「${ownerName}」`)
      }
      const latestRun = tRes.runs?.[0]
      if (latestRun) {
        const cached = runDetailRef.current?.run.id === latestRun.id ? runDetailRef.current : null
        let request = cached ? api.getRunWorkbench(latestRun.id) : initialRunRequests.current.get(latestRun.id)
        if (!request) {
          const initial = api.getRunWorkbench(latestRun.id).finally(() => initialRunRequests.current.delete(latestRun.id))
          initialRunRequests.current.set(latestRun.id, initial)
          request = initial
        }
        const rd = await request
        if (!isCurrent()) return
        appliedDetailVersion.current = version
        setRunDetail((prev) => {
          const current = prev?.run.id === rd.run.id ? prev : cached
          return {
            ...rd,
            // Keep the initial cursor until SSE subscribes, including across overlapping refreshes.
            eventCursor: current?.eventCursor ?? rd.eventCursor,
            events: current?.events ?? [],
          }
        })
        setAssignmentEvents(tRes.assignmentEvents ?? [])
        setTaskLoadError('')
      } else {
        setRunDetail(null)
        appliedDetailVersion.current = version
        setTaskLoadError('该任务还没有可展示的执行记录')
      }
    } catch {
      if (!isCurrent() || version !== detailVersion.current) return
      appliedDetailVersion.current = version
      setRunDetail(null)
      setTaskLoadError('未找到该任务，可能已被删除或链接无效')
    } finally {
      if (isCurrent() && version === detailVersion.current) setTaskLoading(false)
    }
  }, [notify])

  const syncTaskUrl = useCallback((taskId: string, replace = false) => {
    const target = taskId ? `/tasks/${encodeURIComponent(taskId)}` : '/'
    if (window.location.pathname + window.location.search === target) return
    if (replace) window.history.replaceState(null, '', target)
    else window.history.pushState(null, '', target)
  }, [])

  const openTask = useCallback(
    (taskId: string, options?: { replace?: boolean }) => {
      setSelectedTaskId(taskId)
      setTaskLoadError('')
      setNav('tasks')
      syncTaskUrl(taskId, options?.replace)
    },
    [syncTaskUrl],
  )

  const closeTask = useCallback(
    (options?: { replace?: boolean }) => {
      setSelectedTaskId('')
      setRunDetail(null)
      setTaskLoadError('')
      syncTaskUrl('', options?.replace)
    },
    [syncTaskUrl],
  )

  function handleSelectProject(nextId: string) {
    if (nextId === selectedProjectId) return
    guardNavigation(() => {
      setFocusKnowledgeId(null)
      setKnowledgeItems([])
      setSelectedProjectId(nextId)
      closeTask()
    })
  }

  // Normalize legacy ?task=<id> links to /tasks/<id> once on mount.
  useEffect(() => {
    if (initialTaskIdRef.current) syncTaskUrl(initialTaskIdRef.current, true)
  }, [syncTaskUrl])

  useEffect(() => {
    const onPop = () => {
      const id = parseTaskIdFromLocation(window.location)
      setSelectedTaskId(id)
      setTaskLoadError('')
      if (id) setNav('tasks')
      else setRunDetail(null)
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])

  useEffect(() => {
    const refreshUsers = () => {
      void api.listUsers().then((r) => setUsers(r.users)).catch((err) => notify(String(err), true))
    }
    refreshUsers()
    void loadGlobalProjects().catch((err) => notify(String(err), true))
    window.addEventListener('focus', refreshUsers)
    return () => window.removeEventListener('focus', refreshUsers)
  }, [loadGlobalProjects, notify])

  useEffect(() => {
    if (selectedProjectId) void loadProjectData(selectedProjectId).catch((err) => notify(String(err), true))
    else void refreshKnowledge('').catch((err) => notify(String(err), true))
  }, [selectedProjectId, loadProjectData, refreshKnowledge, notify])

  useEffect(() => {
    if (selectedTaskId) {
      void loadTaskRunDetail(selectedTaskId)
    } else {
      setRunDetail(null)
    }
  }, [selectedTaskId, loadTaskRunDetail])

  useEffect(() => {
    const detail = runDetailRef.current
    if (!detail || detail.task.id !== selectedTaskId) return
    const runId = detail.run.id
    const lastId = detail.events.at(-1)?.id ?? detail.eventCursor ?? ''
    const es = new EventSource(`/api/runs/${encodeURIComponent(runId)}/events?afterEventId=${encodeURIComponent(lastId)}`)
    const seenIds = new Set(detail.events.map((event) => event.id))
    const knownAttempts = new Set(detail.attempts.map((attempt) => attempt.id))
    let pending: AttemptEvent[] = []
    let appendTimer: number | undefined
    let refreshTimer: number | undefined

    const scheduleRefresh = () => {
      if (refreshTimer !== undefined) return
      refreshTimer = window.setTimeout(() => {
        refreshTimer = undefined
        void loadTaskRunDetail(selectedTaskId)
      }, 150)
    }
    const appendEvents = () => {
      appendTimer = undefined
      const batch = pending
      pending = []
      setRunDetail((prev) => prev?.run.id === runId
        ? { ...prev, events: prev.events.concat(batch) }
        : prev)
    }
    const onAttemptEvent = (rawEv: Event) => {
      let ev: AttemptEvent
      try {
        ev = JSON.parse((rawEv as MessageEvent).data) as AttemptEvent
      } catch {
        scheduleRefresh()
        return
      }
      if (!ev || seenIds.has(ev.id)) return
      seenIds.add(ev.id)
      pending.push(ev)
      if (appendTimer === undefined) appendTimer = window.setTimeout(appendEvents, 80)

      const newAttempt = ev.attemptId && !knownAttempts.has(ev.attemptId)
      if (ev.attemptId) knownAttempts.add(ev.attemptId)
      if (newAttempt || ev.type === 'gate_submit' || ev.type === 'checker' || ev.type === 'stderr') {
        scheduleRefresh()
      } else if (ev.type === 'system') {
        try {
          if (JSON.parse(ev.payloadJson)?.event) scheduleRefresh()
        } catch {
          // A plain system message has no workflow transition to refresh.
        }
      }
    }
    es.addEventListener('attempt_event', onAttemptEvent)
    return () => {
      window.clearTimeout(appendTimer)
      window.clearTimeout(refreshTimer)
      es.close()
    }
  }, [runDetail?.run.id, selectedTaskId, loadTaskRunDetail])

  // Subscribe to App-level SSE (/api/events) so Copilot MCP mutations immediately sync UI!
  useEffect(() => {
    const es = new EventSource('/api/events')
    let timer: number | null = null
    let changedTaskId = ''
    const pendingTypes = new Set<string>()
    const handleError = (err: unknown) => notify(err instanceof Error ? err.message : String(err), true)

    const flush = () => {
      timer = null
      const pid = selectedProjectRef.current
      const types = new Set(pendingTypes)
      pendingTypes.clear()
      if (types.has('notification')) void refreshInbox()
      if (changedTaskId) {
        void loadTaskRunDetail(changedTaskId)
        changedTaskId = ''
      }
      if (types.has('project')) void loadGlobalProjects().catch(handleError)
      if (types.has('aliases')) {
        void api.getMyAliases().then(setGlobalAliases).catch(() => {})
        void api.getRuntimeProviders(pid || undefined).then(setRuntimeProviders).catch(() => {})
      }
      if (types.has('harness')) {
        void api
          .listHarnessAssets({ scope: pid ? 'all' : 'team', projectId: pid || undefined })
          .then((r) => setHarnessAssets(r.assets ?? []))
          .catch(() => {})
        void api
          .listHarnessBindings({ projectId: pid || undefined, includeTeamDefaults: true })
          .then((r) => setHarnessBindings(r.bindings ?? []))
          .catch(() => {})
      }
      if (types.has('knowledge')) void refreshKnowledge(pid).catch((err) => notify(String(err), true))
      if (!pid) return
      if (types.has('workflow')) void api.listWorkflows(pid).then((r) => setWorkflows(r.workflows ?? [])).catch(handleError)
      if (types.has('flow')) {
        void api.listFlows(pid).then((r) => setFlows(r.flows ?? [])).catch(() => {})
      }
      if (types.has('stage_sop')) {
        void api.listProjectStageSOPs(pid).then((r) => setStageSops(r.stageSops ?? [])).catch(() => {})
      }
      if (types.has('agent')) void api.listAgents(pid).then((r) => setAgents(r.agents ?? [])).catch(handleError)
      if (types.has('task') || types.has('run')) {
        void refreshTasks(pid).catch(handleError)
      }
      if (types.has('chat_session')) void api.listChatSessions(pid).then((r) => setSessions(r.sessions ?? [])).catch(handleError)
    }

    const scheduleFlush = () => {
      if (timer === null) timer = window.setTimeout(flush, 150)
    }
    void refreshInbox()
    window.addEventListener('focus', refreshInbox)
    es.onopen = () => { void refreshInbox() }
    es.onerror = () => { void api.getMe().catch(() => {}) }
    es.addEventListener('notification.created', (ev) => {
      let n: Notification
      try { n = JSON.parse((ev as MessageEvent).data) } catch { return }
      if (!n.id || n.userId !== currentUser.id) return
      ++inboxVersion.current
      setInbox((prev) => prev.notifications.some((item) => item.id === n.id) ? prev : ({
        notifications: [n, ...prev.notifications].slice(0, 30),
        unreadCount: prev.unreadCount + (n.readAt ? 0 : 1),
      }))
      const title = taskListRef.current.find((t) => t.id === n.taskId)?.title
      setToast({ msg: n.title, taskTitle: title, err: false, notification: n })
      if (!title && n.taskId) {
        void api.getTask(n.taskId).then(({ task }) => {
          setToast((cur) => cur?.notification?.id === n.id ? { ...cur, taskTitle: task.title } : cur)
        }).catch(() => {})
      }
      pendingTypes.add('notification')
      pendingTypes.add('task')
      scheduleFlush()
    })
    es.addEventListener('entity.changed', (ev) => {
      try {
        const data = JSON.parse((ev as MessageEvent).data) as AppEntityEvent
        if (data.entityType) pendingTypes.add(data.entityType)
        if (data.entityType === 'task' && data.id === selectedTaskRef.current) changedTaskId = data.id
        scheduleFlush()
      } catch {
        // ignore
      }
    })
    return () => {
      window.removeEventListener('focus', refreshInbox)
      if (timer !== null) window.clearTimeout(timer)
      es.close()
    }
  }, [currentUser.id, loadGlobalProjects, loadTaskRunDetail, refreshInbox, refreshTasks, refreshKnowledge, notify])

  async function markRead(n?: Notification) {
    try {
      if (n) await api.readNotification(n.id)
      else await api.readAllNotifications()
      await refreshInbox()
    } catch (err) {
      notify(err instanceof Error ? err.message : '更新通知失败', true)
    }
  }

  function openNotification(n: Notification) {
    setToast(null)
    if (!n.readAt) void markRead(n)
    if (n.taskId) openTask(n.taskId)
  }

  function userSaved(user: User) {
    setUsers((prev) => prev.some((u) => u.id === user.id)
      ? prev.map((u) => u.id === user.id ? user : u)
      : [...prev, user])
    if (user.id === currentUser.id) onCurrentUserChanged(user)
  }

  const selectedProject = useMemo(
    () => projects.find((p) => p.id === selectedProjectId) ?? null,
    [projects, selectedProjectId],
  )

  const effectiveAliasKeys = useMemo(() => {
    const merged = {
      ...(globalAliases?.aliases ?? {}),
      ...(selectedProject?.modelAliases ?? {}),
    }
    const keys = Object.keys(merged)
    return keys.length > 0 ? keys.sort() : ['fast', 'strong', 'implementer', 'reviewer']
  }, [globalAliases, selectedProject?.modelAliases])

  const navigateTo = useCallback(
    (nextNav: NavTab, beforeSwitch?: () => void) => {
      if (nextNav === nav && !beforeSwitch) {
        if (nextNav === 'tasks' && selectedTaskId) closeTask()
        return
      }
      guardNavigation(() => {
        beforeSwitch?.()
        setNav(nextNav)
        if (nextNav === 'tasks') closeTask()
        else if (selectedTaskId && window.location.pathname.startsWith('/tasks/')) syncTaskUrl('')
      })
    },
    [nav, selectedTaskId, guardNavigation, closeTask, syncTaskUrl],
  )

  const openPlatformBaseline = useCallback(
    (
      kind: PlatformBaselineKind,
      focus?: { assetId?: string; knowledgeId?: string; stageKey?: StageKey },
    ) => {
      navigateTo('platform-settings', () => {
        setPlatformInitialTab('baselines')
        setPlatformBaselineKind(kind)
        setFocusBaselineAssetId(focus?.assetId ?? null)
        setFocusBaselineKnowledgeId(focus?.knowledgeId ?? null)
        setFocusBaselineStageKey(focus?.stageKey ?? null)
      })
    },
    [navigateTo],
  )

  function handleNavigateLink(linkTarget: string) {
    const parts = linkTarget.split(':')
    const [kind, id] = parts
    if (kind === 'stage-sop') {
      const stageKey = (parts[1] || 'implement') as StageKey
      const sopKey = parts[2] || 'default'
      navigateTo('workflows', () => {
        setFocusStageKey(stageKey)
        setFocusSopKey(sopKey)
      })
    } else if (kind === 'workflow') {
      navigateTo('workflows', () => setFocusWorkflowId(id || null))
    } else if (kind === 'agent') {
      navigateTo('agents')
    } else if (kind === 'task') {
      if (id) guardNavigation(() => openTask(id))
      else navigateTo('tasks')
    } else if (kind === 'project') {
      if (id) {
        guardNavigation(() => {
          setFocusKnowledgeId(null)
          setKnowledgeItems([])
          setSelectedProjectId(id)
          closeTask()
          setNav('project-settings')
        })
      } else {
        navigateTo('project-settings')
      }
    } else if (kind === 'knowledge') {
      navigateTo('knowledge', () => setFocusKnowledgeId(id || null))
    }
  }

  function handleNewChat() {
    guardNavigation(() => {
      closeTask()
      setSelectedSessionId('')
      setNav('chat')
    })
  }

  async function handleDeleteTask(id: string) {
    try {
      await api.deleteTask(id)
      if (selectedTaskId === id) {
        closeTask({ replace: true })
      }
      if (selectedProjectId) await loadProjectData(selectedProjectId)
      notify('已删除需求任务')
    } catch (err) {
      notify(String(err), true)
    }
  }

  const actionableTaskCount = useMemo(
    () =>
      tasks.filter((t) => {
        const g = deriveMacroStatus(t).group
        return (
          g === 'product_confirm' ||
          g === 'dev_handoff' ||
          g === 'needs_action' ||
          g === 'accept_pending' ||
          g === 'check_failed'
        )
      }).length,
    [tasks],
  )

  const pendingKnowledgeCount = useMemo(
    () =>
      knowledgeItems.filter(
        (item) =>
          item.projectId === selectedProjectId &&
          (item.status === 'candidate' || item.status === 'needs_review'),
      ).length,
    [knowledgeItems, selectedProjectId],
  )

  const inboxProps = {
    ...inbox,
    tasks,
    users,
    onOpenNotification: (n: Notification) => guardNavigation(() => openNotification(n)),
    onReadAll: () => markRead(),
    onRefresh: refreshInbox,
  }

  const refreshActiveProject = async () => {
    await loadGlobalProjects()
    if (selectedProjectId) await loadProjectData(selectedProjectId)
  }

  function closeMobileNav() {
    if (!mobileNavOpen) return
    setMobileNavOpen(false)
    mobileMenuButton.current?.focus()
  }

  return (
    <div className="app-shell">
      {mobileNavOpen && (
        <div
          className="mobile-sidebar-backdrop"
          aria-hidden="true"
          onClick={closeMobileNav}
        />
      )}
      <Sidebar
        currentUser={currentUser}
        inbox={inboxProps}
        onOpenPersonalSettings={(tab) =>
          navigateTo('personal-settings', () => setPersonalInitialTab(tab ?? 'account'))
        }
        onLogout={onLogout}
        onNotify={notify}
        projects={projects}
        selectedProjectId={selectedProjectId}
        onSelectProject={handleSelectProject}
        onOpenProjectSettings={() => navigateTo('project-settings')}
        onOpenPlatformSettings={() => navigateTo('platform-settings')}
        onOpenPlatformProjects={() =>
          navigateTo('platform-settings', () => setPlatformInitialTab('projects'))
        }
        onOpenNewProject={() => setNewProjectOpen(true)}
        nav={nav}
        onSelectNav={(nextNav) => navigateTo(nextNav)}
        actionableTaskCount={actionableTaskCount}
        pendingKnowledgeCount={pendingKnowledgeCount}
        onOpenCommandPalette={() => setCmdkOpen(true)}
        theme={theme}
        onChangeTheme={setTheme}
        cliAvailable={(runtimeProviders?.providers ?? cliInventory)?.some((p) => p.available) ?? null}
        mobileOpen={mobileNavOpen}
        onCloseMobile={closeMobileNav}
      />

      <main className="app-main">
        <header className="mobile-topbar">
          <button
            ref={mobileMenuButton}
            type="button"
            className="sb-icon-btn"
            aria-label="打开导航"
            aria-controls="app-sidebar"
            aria-expanded={mobileNavOpen}
            onClick={() => setMobileNavOpen(true)}
          >
            <Menu size={18} />
          </button>
          <BrandMark size={18} />
          <strong>AgentPlatform</strong>
          <span className="mobile-project-name" title={selectedProject?.name}>{selectedProject?.name}</span>
          <NotificationPopover {...inboxProps} />
          <button
            type="button"
            className="sb-icon-btn"
            aria-label="打开命令面板"
            onClick={() => setCmdkOpen(true)}
          >
            <Search size={17} />
          </button>
        </header>
        {nav === 'chat' && (
          <ChatView
            knowledgeItems={knowledgeItems}
            project={selectedProject}
            workflows={workflows}
            runtimeProviders={runtimeProviders}
            defaultProvider={defaultProvider}
            defaultModel={defaultModel}
            defaultThinkingLevel={defaultThinkingLevel}
            sessions={sessions}
            selectedSessionId={selectedSessionId}
            onSelectSession={setSelectedSessionId}
            onNewChat={handleNewChat}
            onRenameSession={async (id, title) => {
              await api.updateChatSession(id, { title })
              if (selectedProjectId) {
                const r = await api.listChatSessions(selectedProjectId)
                setSessions(r.sessions ?? [])
              }
            }}
            onTogglePinSession={async (s) => {
              await api.updateChatSession(s.id, { pinned: !s.pinned })
              if (selectedProjectId) {
                const r = await api.listChatSessions(selectedProjectId)
                setSessions(r.sessions ?? [])
              }
            }}
            onDeleteSession={async (id) => {
              await api.deleteChatSession(id)
              if (selectedSessionId === id) setSelectedSessionId('')
              if (selectedProjectId) {
                const r = await api.listChatSessions(selectedProjectId)
                setSessions(r.sessions ?? [])
              }
              notify('已删除对话')
            }}
            onSessionMutated={async () => {
              if (selectedProjectId) {
                const r = await api.listChatSessions(selectedProjectId)
                setSessions(r.sessions ?? [])
              }
            }}
            onOpenTask={(taskId) => {
              openTask(taskId)
              if (selectedProjectId) void loadProjectData(selectedProjectId)
            }}
            onOpenPersonalRuntime={() =>
              navigateTo('personal-settings', () => setPersonalInitialTab('runners'))
            }
            onChangeDefaultCli={handleChangeDefaultCli}
            onNavigateLink={handleNavigateLink}
            onNotify={notify}
          />
        )}

        {nav === 'tasks' &&
          (selectedTaskId && runDetail?.task.id !== selectedTaskId ? (
            <div className="page-shell">
              <div className="page-body">
                <div className="page-container">
                  <div className="empty-state">
                    <h3>{taskLoadError ? '无法打开该任务' : '正在加载任务…'}</h3>
                    {taskLoadError && <p>{taskLoadError}</p>}
                    {taskLoadError && !taskLoading && (
                      <button type="button" className="btn secondary" onClick={() => closeTask({ replace: true })}>
                        返回任务列表
                      </button>
                    )}
                  </div>
                </div>
              </div>
            </div>
          ) : selectedTaskId && runDetail ? (
            <TaskWorkspace
              key={selectedTaskId}
              users={users}
              assignmentEvents={assignmentEvents}
              onAssigned={({ task, assignmentEvents: events }) => {
                if (task.id !== selectedTaskRef.current) return
                setRunDetail((prev) => prev?.task.id === task.id ? { ...prev, task } : prev)
                setAssignmentEvents(events)
                setTasks((prev) => prev.map((t) => t.id === task.id ? { ...t, ...task } : t))
              }}
              detail={runDetail}
              knowledgeItems={knowledgeItems}
              onKnowledgeRefresh={() => refreshKnowledge().catch((err) => notify(String(err), true))}
              project={selectedProject ?? undefined}
              implementTemplates={stageSops.find((s) => s.stageKey === 'implement')?.templates}
              aliases={effectiveAliasKeys}
              liveEvents={runDetail.events ?? []}
              elapsedSec={0}
              onBackToHub={() => {
                closeTask()
                if (selectedProjectId) void loadProjectData(selectedProjectId)
              }}
              onAddAC={async (text) => {
                await api.updateAgreement(runDetail.task.id, { addAcs: [{ text }] })
                await loadTaskRunDetail(runDetail.task.id)
                notify('已新增验收标准 AC')
              }}
              onReplyStage={async (input) => {
                await api.replyStage(runDetail.run.id, input.nodeKey, {
                  message: input.message,
                  expectedAttemptId: input.expectedAttemptId,
                  reopenClarify: input.reopenClarify,
                  async: true,
                })
                await loadTaskRunDetail(runDetail.task.id)
              }}
              onConfirmStage={async (input) => {
                const shouldAutoAdvance = input.autoAdvance ?? input.nodeKey !== 'clarify'
                await api.confirmStage(runDetail.run.id, input.nodeKey, {
                  nextAssigneeId: input.nextAssigneeId,
                  handoffNote: input.handoffNote,
                  expectedAttemptId: input.expectedAttemptId,
                  confirmedAcIds: input.confirmedAcIds,
                  addAcs: input.addAcs,
                  addDecisions: input.addDecisions,
                  executionPlan: input.executionPlan,
                  workspaceMode: input.workspaceMode,
                  workspacePath: input.workspacePath,
                  useWorktree: input.useWorktree,
                  autoAdvance: shouldAutoAdvance,
                  async: true,
                })
                await loadTaskRunDetail(runDetail.task.id)
                if (selectedProjectId) {
                  void api.listTasks(selectedProjectId).then((r) => setTasks(r.tasks ?? [])).catch(() => {})
                }
                if (!shouldAutoAdvance && input.nodeKey === 'clarify') {
                  notify('需求已定稿冻结，等待技术负责人发起「技术方案」')
                } else if (input.nodeKey === 'plan') {
                  notify('已批准技术方案并启动开发实现')
                } else {
                  notify('已冻结确认并推进下一阶段')
                }
              }}
              onAdvanceRun={async (input) => {
                await api.advanceRun(runDetail.run.id, { ...input, async: true })
                await loadTaskRunDetail(runDetail.task.id)
                notify('已触发推进至下一阶段')
              }}
              onStopRun={async () => {
                try {
                  const res = await api.stopRun(runDetail.run.id)
                  await loadTaskRunDetail(runDetail.task.id)
                  if (selectedProjectId) void loadProjectData(selectedProjectId)
                  notify(res.stopped ? '已停止当前执行' : '当前阶段已不在运行，已同步最新状态')
                } catch (err) {
                  notify(err instanceof Error ? err.message : '停止执行失败', true)
                }
              }}
              onOpenTask={(taskId) => openTask(taskId)}
              onSwitchQueuedToWorktree={async () => {
                try {
                  await api.switchQueuedRunToWorktree(runDetail.run.id)
                  await loadTaskRunDetail(runDetail.task.id)
                  if (selectedProjectId) void loadProjectData(selectedProjectId)
                  notify('已退出目录排队，切换为独立 worktree 立即并行执行')
                } catch (err) {
                  notify(err instanceof Error ? err.message : '切换独立 worktree 失败', true)
                }
              }}
              onTakeoverRun={async (reason) => {
                try {
                  const res = await api.takeoverRun(runDetail.run.id, { reason })
                  await loadTaskRunDetail(runDetail.task.id)
                  if (selectedProjectId) void loadProjectData(selectedProjectId)
                  notify(
                    res.wasRunning
                      ? '已暂停 AI 并进入人工接手模式，可直接在本地编辑器修改代码'
                      : '已进入人工接手模式，修改完成后点击「交还并重审」即可',
                  )
                } catch (err) {
                  notify(err instanceof Error ? err.message : '进入人工接手失败', true)
                  throw err
                }
              }}
              onHandbackRun={async (input) => {
                const targetTaskId = runDetail.task.id
                try {
                  const res = await api.handbackRun(runDetail.run.id, { ...input, async: true })
                  await loadTaskRunDetail(targetTaskId)
                  window.setTimeout(() => {
                    void loadTaskRunDetail(targetTaskId)
                  }, 1500)
                  if (selectedProjectId) void loadProjectData(selectedProjectId)
                  if (res.action === 'refresh_receipt') {
                    notify('已刷新交付回执，可直接核对并验收')
                  } else if (res.action === 'continue_agent') {
                    notify('已交还 AI 继续编码，完成后将自动重跑验证')
                  } else {
                    notify('已交还工作区并启动自动检查与代码审查')
                  }
                } catch (err) {
                  notify(err instanceof Error ? err.message : '交还工作区失败', true)
                  throw err
                }
              }}
              onSteerRun={async (input) => {
                const targetTaskId = runDetail.task.id
                try {
                  await api.steerRun(runDetail.run.id, { ...input, async: true })
                  await loadTaskRunDetail(targetTaskId)
                  window.setTimeout(() => {
                    void loadTaskRunDetail(targetTaskId)
                  }, 1500)
                  notify('已发送中途纠偏指令，AI 正按新要求继续执行')
                } catch (err) {
                  notify(err instanceof Error ? err.message : '发送纠偏指令失败', true)
                  throw err
                }
              }}
              onNotify={notify}
              onRetryStageStep={async (input) => {
                const targetTaskId = runDetail.task.id
                try {
                  await api.retryStageStep(runDetail.run.id, input.stageKey, input.stepKey, {
                    planNodeKey: input.planNodeKey,
                    cascade: input.cascade,
                    modelAlias: input.modelAlias,
                    promptOverride: input.promptOverride,
                    latestCheckCommands: input.latestCheckCommands,
                    async: true,
                  })
                  await loadTaskRunDetail(targetTaskId)
                  window.setTimeout(() => {
                    void loadTaskRunDetail(targetTaskId)
                  }, 1500)
                  const stepLabel = input.stepName || input.stepKey
                  notify(
                    input.cascade
                      ? `已启动「${stepLabel}」，完成后将自动继续下游`
                      : `已启动仅重跑「${stepLabel}」`,
                  )
                } catch (e) {
                  const msg = e instanceof Error ? e.message : String(e)
                  notify(`启动重跑失败：${msg}`, true)
                  throw e
                }
              }}
              onWaiveStageStep={async (input) => {
                const targetTaskId = runDetail.task.id
                try {
                  const res = await api.waiveStageStep(runDetail.run.id, input.stageKey, input.stepKey, {
                    planNodeKey: input.planNodeKey,
                    expectedAttemptId: input.expectedAttemptId,
                    decisionMode: input.decisionMode,
                    reason: input.reason,
                    async: true,
                  })
                  await loadTaskRunDetail(targetTaskId)
                  window.setTimeout(() => {
                    void loadTaskRunDetail(targetTaskId)
                  }, 1500)
                  const modeLabel =
                    input.decisionMode === 'accept_non_blocking'
                      ? '裁定非阻断并转验收核对'
                      : '带理由人工放行'
                  notify(res.alreadyWaived ? `该审查记录已完成${modeLabel}` : `已记录${modeLabel}并继续后续流程`)
                } catch (e) {
                  const msg = e instanceof Error ? e.message : String(e)
                  notify(`人工放行失败：${msg}`, true)
                  throw e
                }
              }}
              onSignalPlanNode={async (input) => {
                try {
                  await api.signalPlanNode(runDetail.run.id, input.nodeKey, {
                    decision: input.decision,
                    comment: input.comment,
                    selectedOption: input.selectedOption,
                    autoAdvance: true,
                    async: true,
                  })
                  await loadTaskRunDetail(runDetail.task.id)
                  notify(input.decision === 'approve' ? '卡点已确认放行，继续执行下游工作包' : '已中止当前卡点')
                } catch (e) {
                  const msg = e instanceof Error ? e.message : String(e)
                  notify(`提交卡点决策失败：${msg}`, true)
                  throw e
                }
              }}
              onRetryPlanNode={async (input) => {
                try {
                  await api.retryPlanNode(runDetail.run.id, input.stageKey, input.nodeKey, {
                    promptOverride: input.promptOverride,
                    async: true,
                  })
                  await loadTaskRunDetail(runDetail.task.id)
                  notify(`已触发局部重跑工作包「${input.nodeKey}」`)
                } catch (e) {
                  const msg = e instanceof Error ? e.message : String(e)
                  notify(`重跑工作包失败：${msg}`, true)
                  throw e
                }
              }}
              onReworkStage={async (input) => {
                try {
                  await api.reworkStage(runDetail.run.id, input.stageKey, {
                    reason: input.reason,
                    async: true,
                  })
                  await loadTaskRunDetail(runDetail.task.id)
                  notify(`已开启「${input.stageKey}」阶段新一轮返工`)
                } catch (e) {
                  const msg = e instanceof Error ? e.message : String(e)
                  notify(`开启新一轮失败：${msg}`, true)
                  throw e
                }
              }}
              onBindProjectRepo={async (repoPath) => {
                if (!selectedProject) return
                await api.updateProject(selectedProject.id, { repoPath })
                await refreshActiveProject()
                notify('已更新仓库路径')
              }}
              onDecideAcceptance={async (input) => {
                await api.decideAcceptance(runDetail.task.id, input)
                await loadTaskRunDetail(runDetail.task.id)
                if (selectedProjectId) await loadProjectData(selectedProjectId)
                notify(input.outcome === 'accepted' ? '任务已通过最终验收' : '已退回返工')
              }}
              onOpenRetry={(stageKey, planNodeKey) => {
                const st = runDetail.progress?.stages.find((s) => s.key === stageKey)
                const matchedNode =
                  planNodeKey && st?.planNodes
                    ? st.planNodes.find((pn) => pn.nodeKey === planNodeKey)
                    : undefined
                const steps = matchedNode?.steps ?? st?.steps ?? []
                const primaryStep = steps.find((sp) => sp.kind === 'agent') ?? steps[0]
                setRetryTarget({
                  stageKey,
                  stageName: matchedNode?.title ? `${st?.name || stageKey} · ${matchedNode.title}` : st?.name || stageKey,
                  planNodeKey,
                  stepKey: primaryStep?.key || stageKey,
                  stepName: primaryStep?.name || stageKey,
                  hasDownstream: steps.length > 1,
                })
              }}
              onInspectStageSOP={(flowId, stageKey) => {
                setFocusWorkflowId(flowId)
                setFocusStageKey(stageKey ?? null)
                setNav('workflows')
              }}
              onOpenSourceChat={(sessionId) => {
                setSelectedSessionId(sessionId)
                setNav('chat')
              }}
              onTriggerDistill={async () => {
                const res = await api.triggerDistill(runDetail.run.id, { async: true })
                await loadTaskRunDetail(runDetail.task.id)
                if (selectedProjectId) await loadProjectData(selectedProjectId)
                notify(
                  res.status === 'succeeded'
                    ? `知识沉淀完成，生成 ${res.candidateCount ?? 0} 条候选经验`
                    : res.status === 'failed'
                      ? `知识沉淀未成功：${res.errorMessage || '请稍后重试'}`
                      : '已触发后台知识沉淀',
                  res.status === 'failed',
                )
              }}
              onOpenKnowledge={() => {
                setKnowledgeEntryTab('pending')
                syncTaskUrl('')
                setNav('knowledge')
              }}
            />
          ) : (
            <TaskHub
              users={users}
              currentUser={currentUser}
              project={selectedProject}
              tasks={tasks}
              onSelectTask={(id) => openTask(id)}
              onOpenNewTask={() => setNewTaskOpen(true)}
              onDeleteTask={handleDeleteTask}
            />
          ))}

        {nav === 'workflows' && (
          <WorkflowsView
            project={selectedProject}
            flows={flows}
            stageSops={stageSops}
            agents={agents}
            globalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            focusFlowId={focusWorkflowId}
            focusStageKey={focusStageKey}
            focusSopKey={focusSopKey}
            onClearFocus={() => {
              setFocusWorkflowId(null)
              setFocusStageKey(null)
              setFocusSopKey(null)
            }}
            onRefresh={refreshActiveProject}
            onDirtyChange={setUnsavedDirty}
            onOpenAgents={() => navigateTo('agents')}
            onOpenPlatformBaseline={(stageKey) => openPlatformBaseline('sop', { stageKey })}
            onOpenPersonalAliases={() =>
              navigateTo('personal-settings', () => setPersonalInitialTab('aliases'))
            }
            onOpenProjectGeneral={() =>
              navigateTo('project-settings', () => setProjectInitialTab('general'))
            }
            onNotify={notify}
          />
        )}

        {nav === 'stats' && (
          <StatsView project={selectedProject} onOpenTask={(taskId) => openTask(taskId)} onNotify={notify} />
        )}

        {nav === 'agents' && (
          <AgentsView
            project={selectedProject}
            agents={agents}
            workflows={workflows}
            stageSops={stageSops}
            globalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            onRefresh={refreshActiveProject}
            onOpenWorkflow={(wfId, stageKey, sopKey) => {
              navigateTo('workflows', () => {
                setFocusWorkflowId(wfId || null)
                setFocusStageKey(stageKey ?? null)
                setFocusSopKey(sopKey ?? null)
              })
            }}
            onOpenPlatformBaseline={() => openPlatformBaseline('agents')}
            onOpenPersonalAliases={() =>
              navigateTo('personal-settings', () => setPersonalInitialTab('aliases'))
            }
            onNotify={notify}
          />
        )}

        {nav === 'harness' && (
          <HarnessView
            initialAssetId={focusHarnessId}
            project={selectedProject}
            assets={harnessAssets}
            bindings={harnessBindings}
            onRefresh={refreshActiveProject}
            onOpenPlatformBaseline={(assetId) => openPlatformBaseline('harness', { assetId })}
            onNotify={notify}
          />
        )}

        {nav === 'knowledge' && (
          <KnowledgeView
            key={selectedProjectId}
            items={knowledgeItems}
            project={selectedProject}
            projects={projects}
            initialSelectedId={focusKnowledgeId}
            initialTab={knowledgeEntryTab}
            onRefresh={refreshKnowledge}
            onOpenTask={(taskId) => openTask(taskId)}
            onOpenChat={(sessionId) => navigateTo('chat', () => setSelectedSessionId(sessionId))}
            onOpenHarness={(id) => navigateTo('harness', () => setFocusHarnessId(id))}
            onOpenPlatformBaseline={(itemId) => openPlatformBaseline('knowledge', { knowledgeId: itemId })}
            onNotify={notify}
          />
        )}

        {nav === 'project-settings' && (
          <ProjectSettingsView
            users={users}
            project={selectedProject}
            workflows={workflows}
            flows={flows}
            initialTab={projectInitialTab}
            onClearInitialTab={() => setProjectInitialTab(null)}
            onDirtyChange={setUnsavedDirty}
            onSaved={refreshActiveProject}
            onOpenWorkflow={(wfId) => navigateTo('workflows', () => setFocusWorkflowId(wfId))}
            onOpenStageSOP={(flowId, stageKey) =>
              navigateTo('workflows', () => {
                setFocusWorkflowId(flowId ?? null)
                setFocusStageKey(stageKey ?? 'implement')
              })
            }
            onOpenPersonalAliases={() =>
              navigateTo('personal-settings', () => setPersonalInitialTab('aliases'))
            }
            onNotify={notify}
          />
        )}

        {nav === 'platform-settings' && (
          <PlatformSettingsView
            users={users}
            currentUser={currentUser}
            onUserSaved={userSaved}
            projects={projects}
            selectedProjectId={selectedProjectId}
            agents={agents}
            globalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            initialTab={platformInitialTab}
            onClearInitialTab={() => setPlatformInitialTab(null)}
            initialBaselineKind={platformBaselineKind}
            initialBaselineAssetId={focusBaselineAssetId}
            initialBaselineKnowledgeId={focusBaselineKnowledgeId}
            initialBaselineStageKey={focusBaselineStageKey}
            onClearInitialBaseline={() => {
              setPlatformBaselineKind(null)
              setFocusBaselineAssetId(null)
              setFocusBaselineKnowledgeId(null)
              setFocusBaselineStageKey(null)
            }}
            onBaselinesMutated={async () => {
              await refreshActiveProject()
              if (selectedProjectId) await refreshKnowledge(selectedProjectId)
            }}
            onDirtyChange={setUnsavedDirty}
            onSelectProject={(id) => {
              if (id === selectedProjectId) return
              guardNavigation(() => {
                setFocusKnowledgeId(null)
                setKnowledgeItems([])
                setSelectedProjectId(id)
                closeTask()
                notify('已切换当前活跃项目')
              })
            }}
            onOpenProjectSettings={(id, tab) =>
              guardNavigation(() => {
                setSelectedProjectId(id)
                if (tab) setProjectInitialTab(tab)
                setNav('project-settings')
              })
            }
            onOpenNewProject={() => setNewProjectOpen(true)}
            onOpenPersonalAliases={() =>
              navigateTo('personal-settings', () => setPersonalInitialTab('aliases'))
            }
            onNotify={notify}
          />
        )}

        {nav === 'personal-settings' && (
          <PersonalSettingsView
            currentUser={currentUser}
            theme={theme}
            onChangeTheme={setTheme}
            personalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            cliInventory={cliInventory}
            workflows={workflows}
            stageSops={stageSops}
            agents={agents}
            initialTab={personalInitialTab}
            onClearInitialTab={() => setPersonalInitialTab(null)}
            onRescanProviders={async () => {
              const pRes = await api.getRuntimeProviders(selectedProjectId || undefined, true)
              setRuntimeProviders(pRes)
              setCLIInventory(pRes.providers)
            }}
            onAliasesSaved={async (saved) => {
              setGlobalAliases(saved)
              const pRes = await api.getRuntimeProviders(selectedProjectId || undefined).catch(() => null)
              if (pRes) {
                setRuntimeProviders(pRes)
                setCLIInventory(pRes.providers)
              }
            }}
            onDirtyChange={setUnsavedDirty}
            onOpenWorkflow={(wfId) => navigateTo('workflows', () => setFocusWorkflowId(wfId))}
            onOpenStageSOP={(stageKey) =>
              navigateTo('workflows', () => setFocusStageKey(stageKey ?? 'implement'))
            }
            onOpenAgents={() => navigateTo('agents')}
            onNotify={notify}
          />
        )}
      </main>

      <NewProjectModal
        open={newProjectOpen}
        flows={flows}
        workflows={workflows}
        onClose={() => setNewProjectOpen(false)}
        onCreated={async (id) => {
          await loadGlobalProjects()
          setFocusKnowledgeId(null)
          setKnowledgeItems([])
          setSelectedProjectId(id)
          closeTask()
          await loadProjectData(id)
        }}
        onNotify={notify}
      />

      <NewTaskDrawer
        users={users}
        open={newTaskOpen}
        project={selectedProject}
        flows={flows}
        stageSops={stageSops}
        workflows={workflows}
        onClose={() => setNewTaskOpen(false)}
        onCreated={async (taskId) => {
          if (selectedProjectId) await loadProjectData(selectedProjectId)
          openTask(taskId)
        }}
        onNotify={notify}
      />

      <CommandPalette
        open={cmdkOpen}
        tasks={tasks}
        sessions={sessions}
        flows={flows}
        workflows={workflows}
        agents={agents}
        projects={projects}
        selectedProject={selectedProject}
        onClose={() => setCmdkOpen(false)}
        onNewChat={handleNewChat}
        onNewTask={() => setNewTaskOpen(true)}
        onNewProject={() => setNewProjectOpen(true)}
        onSelectSession={(id) => navigateTo('chat', () => setSelectedSessionId(id))}
        onSelectTask={(id) => guardNavigation(() => openTask(id))}
        onSelectWorkflow={(id) => navigateTo('workflows', () => setFocusWorkflowId(id))}
        onSelectProject={handleSelectProject}
        onSelectNav={(nextNav) => navigateTo(nextNav)}
        onOpenPersonalSettings={() =>
          navigateTo('personal-settings', () => setPersonalInitialTab('account'))
        }
        onOpenPlatformSettings={() =>
          navigateTo('platform-settings', () => setPlatformInitialTab('baselines'))
        }
        onSetTheme={setTheme}
      />

      <dialog
        ref={unsavedDialogRef}
        className="modal-dialog unsaved-leave-dialog"
        aria-labelledby="unsaved-leave-title"
        aria-describedby="unsaved-leave-desc"
        onCancel={(e) => {
          e.preventDefault()
          setPendingRouteAction(null)
        }}
      >
        <div className="drawer-head">
          <h1 id="unsaved-leave-title" className="dialog-heading">
            当前页面有未保存的更改
          </h1>
          <button
            type="button"
            className="icon-btn"
            aria-label="留在此页"
            onClick={() => setPendingRouteAction(null)}
          >
            <X size={15} />
          </button>
        </div>
        <div className="drawer-body">
          <p id="unsaved-leave-desc" className="muted" style={{ margin: 0 }}>
            离开当前页面将丢弃尚未保存的草稿配置。是否确认放弃更改并继续？
          </p>
        </div>
        <div className="drawer-foot">
          <button
            type="button"
            className="btn secondary"
            autoFocus
            onClick={() => setPendingRouteAction(null)}
          >
            留在此页
          </button>
          <button
            type="button"
            className="btn danger"
            onClick={() => {
              const action = pendingRouteAction
              setPendingRouteAction(null)
              setUnsavedDirty(false)
              action?.()
            }}
          >
            放弃更改并继续
          </button>
        </div>
      </dialog>

      {retryTarget && runDetail && (
        <RetryModal
          stageName={retryTarget.stageName}
          stepName={retryTarget.stepName}
          hasDownstream={retryTarget.hasDownstream}
          aliases={effectiveAliasKeys}
          onClose={() => setRetryTarget(null)}
          onSubmit={async (payload) => {
            try {
              await api.retryStageStep(runDetail.run.id, retryTarget.stageKey, retryTarget.stepKey, {
                planNodeKey: retryTarget.planNodeKey,
                ...payload,
                async: true,
              })
              setRetryTarget(null)
              notify(`已重新启动「${retryTarget.stepName}」`)
              await loadTaskRunDetail(runDetail.task.id)
            } catch (e) {
              const msg = e instanceof Error ? e.message : String(e)
              notify(`启动重跑失败：${msg}`, true)
              throw e
            }
          }}
        />
      )}

      {toast && (
        <div role="status" className={`toast-banner ${toast.err ? 'error' : ''}`}>
          <span>{toast.msg}{toast.taskTitle && <strong className="toast-task-title">{toast.taskTitle}</strong>}</span>
          {toast.notification?.taskId && <button type="button" className="btn ghost xs" onClick={() => openNotification(toast.notification!)}>查看任务</button>}
        </div>
      )}
    </div>
  )
}
export default App
