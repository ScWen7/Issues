import { Menu, Search } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api } from './api'
import { parseTaskIdFromLocation } from './utils'
import type {
  Agent,
  AliasConfig,
  AppEntityEvent,
  AttemptEvent,
  ChatSession,
  DeliveryFlow,
  HarnessAsset,
  HarnessBinding,
  KnowledgeItem,
  Project,
  ProjectStageSOPItem,
  RunDetailResponse,
  RuntimeProvidersResponse,
  StageKey,
  Task,
  ThemeMode,
  WorkflowTemplate,
} from './types'
import { AgentsView } from './components/AgentsView'
import { ChatView } from './components/ChatView'
import { CommandPalette } from './components/CommandPalette'
import { HarnessView } from './components/HarnessView'
import { BrandMark } from './components/Icons'
import { KnowledgeView } from './components/KnowledgeView'
import { StatsView } from './components/StatsView'
import { NewTaskDrawer } from './components/NewTaskDrawer'
import { PlatformSettingsView, type PlatformTab } from './components/PlatformSettingsView'
import { ProjectSettingsView, type ProjectTab } from './components/ProjectSettingsView'
import { RetryModal } from './components/RetryModal'
import { Sidebar, type NavTab } from './components/Sidebar'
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
  const initialTaskIdRef = useRef(
    typeof window !== 'undefined' ? parseTaskIdFromLocation(window.location) : '',
  )
  const [nav, setNav] = useState<NavTab>(initialTaskIdRef.current ? 'tasks' : 'chat')
  const [theme, setTheme] = useState<ThemeMode>(() => {
    const saved = localStorage.getItem(THEME_STORAGE_KEY)
    if (saved === 'light' || saved === 'dark' || saved === 'system') return saved
    return 'light'
  })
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
  const [taskLoading, setTaskLoading] = useState(false)
  const [taskLoadError, setTaskLoadError] = useState('')
  const [runDetail, setRunDetail] = useState<RunDetailResponse | null>(null)
  const [knowledgeItems, setKnowledgeItems] = useState<KnowledgeItem[]>([])
  const [knowledgeEntryTab, setKnowledgeEntryTab] = useState<'catalog' | 'pending'>('catalog')
  const [focusKnowledgeId, setFocusKnowledgeId] = useState<string | null>(null)
  const [focusHarnessId, setFocusHarnessId] = useState<string | null>(null)
  const [harnessAssets, setHarnessAssets] = useState<HarnessAsset[]>([])
  const [harnessBindings, setHarnessBindings] = useState<HarnessBinding[]>([])
  const [globalAliases, setGlobalAliases] = useState<AliasConfig | null>(null)
  const [runtimeProviders, setRuntimeProviders] = useState<RuntimeProvidersResponse | null>(null)

  const [focusWorkflowId, setFocusWorkflowId] = useState<string | null>(null)
  const [focusStageKey, setFocusStageKey] = useState<StageKey | null>(null)
  const [focusSopKey, setFocusSopKey] = useState<string | null>(null)
  const [platformInitialTab, setPlatformInitialTab] = useState<PlatformTab | null>(null)
  const [projectInitialTab, setProjectInitialTab] = useState<ProjectTab | null>(null)
  const [newTaskOpen, setNewTaskOpen] = useState(false)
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
  const [toast, setToast] = useState<{ msg: string; err: boolean } | null>(null)

  const selectedProjectRef = useRef(selectedProjectId)
  selectedProjectRef.current = selectedProjectId

  const notify = useCallback((msg: string, err = false) => {
    setToast({ msg, err })
    window.setTimeout(() => {
      setToast((cur) => (cur?.msg === msg ? null : cur))
    }, 3600)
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

  // Apply explicit data-theme attribute
  useEffect(() => {
    localStorage.setItem(THEME_STORAGE_KEY, theme)
    const apply = () => {
      document.documentElement.setAttribute('data-theme', resolveEffectiveTheme(theme))
    }
    apply()
    if (theme === 'system') {
      const mq = window.matchMedia('(prefers-color-scheme: dark)')
      mq.addEventListener('change', apply)
      return () => mq.removeEventListener('change', apply)
    }
  }, [theme])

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
      api.getAliases().catch(() => null),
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
  }, [nav])

  const loadProjectData = useCallback(async (projectId: string) => {
    if (!projectId) return
    void api.getRuntimeProviders(projectId).then((providers) => {
      if (selectedProjectRef.current === projectId) setRuntimeProviders(providers)
    }).catch(() => {})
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
    if (!taskId) {
      setRunDetail(null)
      return
    }
    setTaskLoading(true)
    try {
      const tRes = await api.getTask(taskId)
      const ownerProject = tRes.task?.projectId
      if (ownerProject && ownerProject !== selectedProjectRef.current) {
        setSelectedProjectId(ownerProject)
      }
      const latestRun = tRes.runs?.[0]
      if (latestRun) {
        const rd = await api.getRun(latestRun.id)
        setRunDetail(rd)
        setTaskLoadError('')
      } else {
        setRunDetail(null)
        setTaskLoadError('该任务还没有可展示的执行记录')
      }
    } catch {
      setRunDetail(null)
      setTaskLoadError('未找到该任务，可能已被删除或链接无效')
    } finally {
      setTaskLoading(false)
    }
  }, [])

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
    setFocusKnowledgeId(null)
    setKnowledgeItems([])
    setSelectedProjectId(nextId)
    closeTask()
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
    void loadGlobalProjects()
  }, [loadGlobalProjects])

  useEffect(() => {
    if (selectedProjectId) void loadProjectData(selectedProjectId)
    else void refreshKnowledge('').catch((err) => notify(String(err), true))
  }, [selectedProjectId, loadProjectData, refreshKnowledge, notify])

  useEffect(() => {
    if (selectedTaskId) {
      void loadTaskRunDetail(selectedTaskId)
    } else {
      setRunDetail(null)
    }
  }, [selectedTaskId, loadTaskRunDetail])

  const latestEventsRef = useRef<AttemptEvent[]>([])
  latestEventsRef.current = runDetail?.events ?? []
  const knownAttemptIdsRef = useRef<Set<string>>(new Set())
  knownAttemptIdsRef.current = new Set((runDetail?.attempts ?? []).map((a) => a.id))

  useEffect(() => {
    const runId = runDetail?.run.id
    if (!runId) return
    const es = new EventSource(`/api/runs/${encodeURIComponent(runId)}/events`)
    const seenIds = new Set(latestEventsRef.current.map((x) => x.id))
    let refreshTimer: number | null = null
    const scheduleRefresh = () => {
      if (!selectedTaskId) return
      if (refreshTimer !== null) window.clearTimeout(refreshTimer)
      refreshTimer = window.setTimeout(() => {
        refreshTimer = null
        void loadTaskRunDetail(selectedTaskId)
      }, 220)
    }

    const onAttemptEvent = (rawEv: Event) => {
      let ev: AttemptEvent | null = null
      try {
        ev = JSON.parse((rawEv as MessageEvent).data) as AttemptEvent
      } catch {
        // fallback to full refresh if payload unparseable
      }
      if (!ev) {
        scheduleRefresh()
        return
      }

      const alreadySeen = seenIds.has(ev.id)
      seenIds.add(ev.id)

      const isNewAttempt = Boolean(ev.attemptId && !knownAttemptIdsRef.current.has(ev.attemptId))
      if (ev.attemptId) {
        knownAttemptIdsRef.current.add(ev.attemptId)
      }
      setRunDetail((prev) => {
        if (!prev || prev.run.id !== runId) return prev
        if (prev.events.some((x) => x.id === ev!.id)) return prev
        return { ...prev, events: [...prev.events, ev!] }
      })

      if (alreadySeen) return

      let hasLifecycleField = false
      if (ev.type === 'system') {
        try {
          const p = JSON.parse(ev.payloadJson) as { event?: string }
          hasLifecycleField = Boolean(p.event)
        } catch {
          hasLifecycleField = false
        }
      }
      if (
        isNewAttempt ||
        ev.type === 'gate_submit' ||
        ev.type === 'checker' ||
        ev.type === 'stderr' ||
        hasLifecycleField
      ) {
        scheduleRefresh()
      }
    }
    es.addEventListener('attempt_event', onAttemptEvent)
    return () => {
      if (refreshTimer !== null) window.clearTimeout(refreshTimer)
      es.close()
    }
  }, [runDetail?.run.id, selectedTaskId, loadTaskRunDetail])

  // Subscribe to App-level SSE (/api/events) so Copilot MCP mutations immediately sync UI!
  useEffect(() => {
    const es = new EventSource('/api/events')
    let timer: number | null = null
    const pendingTypes = new Set<string>()

    const flush = () => {
      timer = null
      const pid = selectedProjectRef.current
      const types = new Set(pendingTypes)
      pendingTypes.clear()
      if (types.has('project')) void loadGlobalProjects()
      if (types.has('aliases')) {
        void api.getAliases().then(setGlobalAliases).catch(() => {})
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
      if (types.has('workflow')) void api.listWorkflows(pid).then((r) => setWorkflows(r.workflows ?? []))
      if (types.has('flow')) {
        void api.listFlows(pid).then((r) => setFlows(r.flows ?? [])).catch(() => {})
      }
      if (types.has('stage_sop')) {
        void api.listProjectStageSOPs(pid).then((r) => setStageSops(r.stageSops ?? [])).catch(() => {})
      }
      if (types.has('agent')) void api.listAgents(pid).then((r) => setAgents(r.agents ?? []))
      if (types.has('task') || types.has('run')) {
        void api.listTasks(pid).then((r) => setTasks(r.tasks ?? []))
      }
      if (types.has('chat_session')) void api.listChatSessions(pid).then((r) => setSessions(r.sessions ?? []))
    }

    es.addEventListener('entity.changed', (ev) => {
      try {
        const data = JSON.parse((ev as MessageEvent).data) as AppEntityEvent
        if (data.entityType) pendingTypes.add(data.entityType)
        if (timer === null) {
          timer = window.setTimeout(flush, 150)
        }
      } catch {
        // ignore
      }
    })
    return () => {
      if (timer !== null) window.clearTimeout(timer)
      es.close()
    }
  }, [loadGlobalProjects, refreshKnowledge, notify])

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

  function handleNavigateLink(linkTarget: string) {
    const parts = linkTarget.split(':')
    const [kind, id] = parts
    if (kind === 'stage-sop') {
      const stageKey = (parts[1] || 'implement') as StageKey
      const sopKey = parts[2] || 'default'
      setFocusStageKey(stageKey)
      setFocusSopKey(sopKey)
      setNav('workflows')
    } else if (kind === 'workflow') {
      setFocusWorkflowId(id || null)
      setNav('workflows')
    } else if (kind === 'agent') {
      setNav('agents')
    } else if (kind === 'task') {
      if (id) openTask(id)
      else setNav('tasks')
    } else if (kind === 'project') {
      if (id) handleSelectProject(id)
      setNav('project-settings')
    } else if (kind === 'knowledge') {
      setFocusKnowledgeId(id || null)
      setNav('knowledge')
    }
  }

  function handleNewChat() {
    closeTask()
    setSelectedSessionId('')
    setNav('chat')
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

  function cycleTheme() {
    setTheme((cur) => (cur === 'light' ? 'dark' : cur === 'dark' ? 'system' : 'light'))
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
        projects={projects}
        selectedProjectId={selectedProjectId}
        onSelectProject={handleSelectProject}
        onOpenProjectSettings={() => setNav('project-settings')}
        onOpenPlatformSettings={() => setNav('platform-settings')}
        onOpenNewProject={() => setNav('platform-settings')}
        nav={nav}
        onSelectNav={(nextNav) => {
          setNav(nextNav)
          if (nextNav === 'tasks') closeTask()
          else if (selectedTaskId && window.location.pathname.startsWith('/tasks/')) syncTaskUrl('')
        }}
        taskCount={tasks.length}
        customizedStageCount={stageSops.filter((s) => s.isOverride).length}
        harnessCount={harnessAssets.length}
        agentCount={agents.length}
        knowledgeCount={knowledgeItems.filter((item) => item.status === 'candidate' || item.status === 'needs_review').length}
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
        onOpenCommandPalette={() => setCmdkOpen(true)}
        theme={theme}
        onCycleTheme={cycleTheme}
        runtimeProviders={runtimeProviders}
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
            projects={projects}
            onSelectProject={handleSelectProject}
            workflows={workflows}
            runtimeProviders={runtimeProviders}
            defaultProvider={defaultProvider}
            defaultModel={defaultModel}
            defaultThinkingLevel={defaultThinkingLevel}
            onChangeDefaultCli={handleChangeDefaultCli}
            selectedSessionId={selectedSessionId}
            onSelectSession={setSelectedSessionId}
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
            onOpenPlatformSettings={() => setNav('platform-settings')}
            onNavigateLink={handleNavigateLink}
            onNotify={notify}
          />
        )}

        {nav === 'tasks' &&
          (selectedTaskId && !runDetail ? (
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
            onOpenAgents={() => setNav('agents')}
            onOpenPlatformAliases={() => {
              setPlatformInitialTab('aliases')
              setNav('platform-settings')
            }}
            onOpenProjectAliases={() => {
              setProjectInitialTab('aliases')
              setNav('project-settings')
            }}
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
              setFocusWorkflowId(wfId || null)
              setFocusStageKey(stageKey ?? null)
              setFocusSopKey(sopKey ?? null)
              setNav('workflows')
            }}
            onOpenPlatformAliases={() => {
              setPlatformInitialTab('aliases')
              setNav('platform-settings')
            }}
            onOpenProjectAliases={() => {
              setProjectInitialTab('aliases')
              setNav('project-settings')
            }}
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
            onOpenChat={(sessionId) => {
              setSelectedSessionId(sessionId)
              setNav('chat')
            }}
            onOpenHarness={(id) => {
              setFocusHarnessId(id)
              setNav('harness')
            }}
            onNotify={notify}
          />
        )}

        {nav === 'project-settings' && (
          <ProjectSettingsView
            project={selectedProject}
            workflows={workflows}
            flows={flows}
            stageSops={stageSops}
            agents={agents}
            globalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            initialTab={projectInitialTab}
            onClearInitialTab={() => setProjectInitialTab(null)}
            onSaved={refreshActiveProject}
            onOpenWorkflow={(wfId) => {
              setFocusWorkflowId(wfId)
              setNav('workflows')
            }}
            onOpenStageSOP={(flowId, stageKey) => {
              setFocusWorkflowId(flowId ?? null)
              setFocusStageKey(stageKey ?? 'implement')
              setNav('workflows')
            }}
            onOpenPlatformAliases={() => {
              setPlatformInitialTab('aliases')
              setNav('platform-settings')
            }}
            onNotify={notify}
          />
        )}

        {nav === 'platform-settings' && (
          <PlatformSettingsView
            projects={projects}
            selectedProjectId={selectedProjectId}
            workflows={workflows}
            agents={agents}
            globalAliases={globalAliases}
            runtimeProviders={runtimeProviders}
            defaultProvider={defaultProvider}
            defaultModel={defaultModel}
            defaultThinkingLevel={defaultThinkingLevel}
            initialTab={platformInitialTab}
            onClearInitialTab={() => setPlatformInitialTab(null)}
            onChangeDefaultCli={handleChangeDefaultCli}
            theme={theme}
            onChangeTheme={setTheme}
            onRescanProviders={async () => {
              const pRes = await api.getRuntimeProviders(selectedProjectId || undefined, true)
              setRuntimeProviders(pRes)
            }}
            onAliasesSaved={async (saved) => {
              setGlobalAliases(saved)
              const pRes = await api.getRuntimeProviders(selectedProjectId || undefined).catch(() => null)
              if (pRes) setRuntimeProviders(pRes)
            }}
            onOpenWorkflow={(wfId) => {
              setFocusWorkflowId(wfId)
              setNav('workflows')
            }}
            onOpenAgents={() => setNav('agents')}
            onSelectProject={(id) => {
              handleSelectProject(id)
              notify('已切换当前活跃项目')
            }}
            onOpenProjectSettings={(id, initialTab) => {
              setSelectedProjectId(id)
              if (initialTab) setProjectInitialTab(initialTab)
              setNav('project-settings')
            }}
            onProjectCreated={async (id) => {
              await loadGlobalProjects()
              setSelectedProjectId(id)
              await loadProjectData(id)
            }}
            onNotify={notify}
          />
        )}
      </main>

      <NewTaskDrawer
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
        onClose={() => setCmdkOpen(false)}
        onNewChat={handleNewChat}
        onNewTask={() => setNewTaskOpen(true)}
        onSelectSession={(id) => {
          setSelectedSessionId(id)
          setNav('chat')
        }}
        onSelectTask={(id) => {
          openTask(id)
        }}
        onSelectWorkflow={(id) => {
          setFocusWorkflowId(id)
          setNav('workflows')
        }}
        onSelectNav={setNav}
      />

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
        <div className={`toast-banner ${toast.err ? 'error' : ''}`}>
          <span>{toast.msg}</span>
        </div>
      )}
    </div>
  )
}
export default App
