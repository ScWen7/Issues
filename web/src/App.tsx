import { useEffect, useState } from 'react'
import { api } from './api'
import { ComposeView } from './components/ComposeView'
import { HistoryDrawer } from './components/HistoryDrawer'
import { IconX } from './components/Icons'
import { KnowledgeView } from './components/KnowledgeView'
import { NewProjectModal } from './components/NewProjectModal'
import { RetryModal } from './components/RetryModal'
import { Sidebar } from './components/Sidebar'
import { TaskWorkspace } from './components/TaskWorkspace'
import { getStageLabel } from './utils'
import type {
  AttemptEvent,
  KnowledgeItem,
  Project,
  RunDetailResponse,
  Task,
  WorkflowTemplate,
} from './types'

type ActiveView = 'compose' | 'task' | 'knowledge'

export function App() {
  const [activeView, setActiveView] = useState<ActiveView>('compose')
  const [projects, setProjects] = useState<Project[]>([])
  const [workflows, setWorkflows] = useState<WorkflowTemplate[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [knowledgeItems, setKnowledgeItems] = useState<KnowledgeItem[]>([])

  const [selectedProjectId, setSelectedProjectId] = useState<string>('')
  const [activeTaskId, setActiveTaskId] = useState<string>('')
  const [activeRunId, setActiveRunId] = useState<string>('')
  const [runDetail, setRunDetail] = useState<RunDetailResponse | null>(null)
  const [liveEvents, setLiveEvents] = useState<AttemptEvent[]>([])

  const [error, setError] = useState<string>('')
  const [submitting, setSubmitting] = useState(false)
  const [elapsedSec, setElapsedSec] = useState(0)

  const [retryModalOpen, setRetryModalOpen] = useState(false)
  const [retryNodeKey, setRetryNodeKey] = useState<string>('clarify')
  const [historyOpen, setHistoryOpen] = useState(false)
  const [newProjectOpen, setNewProjectOpen] = useState(false)

  async function refreshBase() {
    try {
      const [pRes, wRes, tRes, kRes] = await Promise.all([
        api.listProjects(),
        api.listWorkflows(),
        api.listTasks(),
        api.listKnowledge(),
      ])
      setProjects(pRes.projects)
      setWorkflows(wRes.workflows)
      setTasks(tRes.tasks)
      setKnowledgeItems(kRes.items)
      if (!selectedProjectId && pRes.projects.length > 0) {
        const rh = pRes.projects.find((p) => p.id === 'reporthub') ?? pRes.projects[0]
        setSelectedProjectId(rh.id)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function refreshRun(id: string) {
    if (!id) return
    try {
      const detail = await api.getRun(id)
      setRunDetail(detail)
      setLiveEvents(detail.events)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  useEffect(() => {
    void refreshBase()
  }, [])

  // Subscribe to SSE stream for the active Run
  useEffect(() => {
    if (!activeRunId) return
    void refreshRun(activeRunId)
    const es = new EventSource(`/api/runs/${encodeURIComponent(activeRunId)}/events`)
    es.addEventListener('attempt_event', (evt) => {
      const parsed = JSON.parse((evt as MessageEvent).data) as AttemptEvent
      setLiveEvents((prev) => (prev.some((x) => x.id === parsed.id) ? prev : [...prev, parsed]))
      if (parsed.type === 'system' || parsed.type === 'gate_submit' || parsed.type === 'checker') {
        void refreshRun(activeRunId)
        void refreshBase()
      }
    })
    return () => es.close()
  }, [activeRunId])

  // Safety polling + live elapsed timer while a node attempt is running
  const isRunning = runDetail?.run.status === 'running'
  useEffect(() => {
    if (!isRunning || !activeRunId) {
      setElapsedSec(0)
      return
    }
    const latestRunning = [...(runDetail?.attempts ?? [])].reverse().find((a) => a.status === 'running')
    const startMs = latestRunning ? new Date(latestRunning.startedAt).getTime() : Date.now()
    const tick = () => setElapsedSec(Math.max(0, Math.floor((Date.now() - startMs) / 1000)))
    tick()
    const secTimer = window.setInterval(tick, 1000)
    const pollTimer = window.setInterval(() => {
      void refreshRun(activeRunId)
      void refreshBase()
    }, 2500)
    return () => {
      window.clearInterval(secTimer)
      window.clearInterval(pollTimer)
    }
  }, [isRunning, activeRunId, runDetail?.attempts.length])

  async function handleCreateProject(input: { name: string; repoPath: string }) {
    setError('')
    try {
      const p = await api.createProject(input)
      setSelectedProjectId(p.id)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function handleCreateTask(input: {
    businessSymptom: string
    clarifyModelAlias: string
    title?: string
    workflowTemplateId?: string
    workspacePath?: string
  }) {
    if (!selectedProjectId) return
    setError('')
    setSubmitting(true)
    try {
      const res = await api.createTask({
        projectId: selectedProjectId,
        ...input,
        autoStart: true,
      })
      setActiveTaskId(res.task.id)
      setActiveRunId(res.run.id)
      setActiveView('task')
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSubmitting(false)
    }
  }

  async function handleSelectTask(task: Task) {
    setError('')
    try {
      const detail = await api.getTask(task.id)
      setActiveTaskId(task.id)
      if (detail.runs.length > 0) {
        setActiveRunId(detail.runs[0].id)
      }
      setActiveView('task')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  // Tell the user whose turn it is via browser tab title when waiting for human action.
  useEffect(() => {
    if (!runDetail) {
      document.title = 'AgentPlatform'
      return
    }
    const pendingGate = runDetail.humanGates.find((g) => g.status === 'pending')
    const latestPlan = [...runDetail.attempts].reverse().find((a) => a.nodeKey === 'plan')
    const latestImpl = [...runDetail.attempts].reverse().find((a) => a.nodeKey === 'implement')
    if (pendingGate) {
      document.title = `● ${pendingGate.nodeKey === 'plan' ? '待答技术取舍' : '待你拍板'} · ${runDetail.task.title}`
    } else if (runDetail.task.status === 'accept' || runDetail.run.status === 'ready_for_accept') {
      document.title = `● 待业务验收 · ${runDetail.task.title}`
    } else if (
      runDetail.run.status !== 'running' &&
      latestPlan?.status === 'succeeded' &&
      !latestPlan.stale &&
      !latestImpl
    ) {
      document.title = `● 待你审批方案 · ${runDetail.task.title}`
    } else if (runDetail.run.status === 'running') {
      document.title = `运行中 · ${runDetail.task.title}`
    } else {
      document.title = `${runDetail.task.title} · AgentPlatform`
    }
  }, [runDetail])

  async function handleRetryNode(input: {
    mode: 'retry_single' | 'replay_from'
    modelAlias?: string
    promptOverride?: string
  }) {
    if (!runDetail) return
    setError('')
    try {
      await api.retryNode(runDetail.run.id, retryNodeKey, {
        ...input,
        async: true,
      })
      setTimeout(() => {
        void refreshRun(runDetail.run.id)
        void refreshBase()
      }, 250)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function handleAdvanceRun(input: {
    expectedAttemptId?: string
    useWorktree?: boolean
    promptOverride?: string
  }) {
    if (!runDetail) return
    setError('')
    try {
      await api.advanceRun(runDetail.run.id, {
        ...input,
        async: true,
      })
      setTimeout(() => {
        void refreshRun(runDetail.run.id)
        void refreshBase()
      }, 250)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      throw err
    }
  }

  async function handleDecideAcceptance(input: {
    deliveryReceiptId: string
    outcome: 'accepted' | 'rejected'
    reason?: string
    targetReworkNode?: string
    autoStartRework?: boolean
  }) {
    if (!runDetail) return
    setError('')
    try {
      await api.decideAcceptance(runDetail.task.id, input)
      await refreshRun(runDetail.run.id)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      await refreshRun(runDetail.run.id)
      throw err
    }
  }

  async function handleReplyStage(input: {
    nodeKey: 'clarify' | 'plan'
    message: string
    expectedAttemptId?: string
    reopenClarify?: boolean
  }) {
    if (!runDetail) return
    setError('')
    try {
      await api.replyStage(runDetail.run.id, input.nodeKey, {
        message: input.message,
        expectedAttemptId: input.expectedAttemptId,
        reopenClarify: input.reopenClarify,
        async: true,
      })
      setTimeout(() => {
        void refreshRun(runDetail.run.id)
        void refreshBase()
      }, 250)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      throw err
    }
  }

  async function handleConfirmStage(input: {
    nodeKey: 'clarify' | 'plan'
    expectedAttemptId: string
    useWorktree?: boolean
    autoAdvance?: boolean
  }) {
    if (!runDetail) return
    setError('')
    try {
      await api.confirmStage(runDetail.run.id, input.nodeKey, {
        expectedAttemptId: input.expectedAttemptId,
        useWorktree: input.useWorktree,
        autoAdvance: input.autoAdvance,
        async: true,
      })
      setTimeout(() => {
        void refreshRun(runDetail.run.id)
        void refreshBase()
      }, 250)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      throw err
    }
  }

  async function handleBindProjectRepo(repoPath: string) {
    if (!runDetail) return
    setError('')
    try {
      await api.updateProject(runDetail.task.projectId, { repoPath })
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      throw err
    }
  }

  async function handleAddAgreementAC(text: string) {
    if (!runDetail) return
    setError('')
    try {
      await api.updateAgreement(runDetail.task.id, {
        addAcs: [{ text, source: 'decision', confirmed: true }],
      })
      await refreshRun(runDetail.run.id)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  const selectedProject = projects.find((p) => p.id === selectedProjectId)
  const scopedKnowledge = knowledgeItems.filter(
    (k) => !selectedProjectId || k.projectId === selectedProjectId,
  )
  const activeKnowledgeCount = scopedKnowledge.filter((k) => k.status === 'active').length

  return (
    <div className="app-shell">
      <Sidebar
        projects={projects}
        selectedProjectId={selectedProjectId}
        onSelectProject={(id) => {
          setSelectedProjectId(id)
          setActiveView('compose')
        }}
        onOpenNewProject={() => setNewProjectOpen(true)}
        tasks={tasks}
        activeView={activeView}
        activeTaskId={activeTaskId}
        activeRunStatus={runDetail?.run.status}
        onStartCompose={() => setActiveView('compose')}
        onSelectTask={handleSelectTask}
        onOpenKnowledge={() => setActiveView('knowledge')}
        activeKnowledgeCount={activeKnowledgeCount}
      />

      <main className="main-pane">
        {error && (
          <div className="error-banner" role="alert">
            <span>{error}</span>
            <button type="button" className="icon-btn" onClick={() => setError('')} aria-label="关闭提示">
              <IconX size={13} />
            </button>
          </div>
        )}

        {activeView === 'compose' && (
          <ComposeView
            project={selectedProject}
            workflows={workflows}
            activeKnowledgeCount={activeKnowledgeCount}
            submitting={submitting}
            onOpenKnowledge={() => setActiveView('knowledge')}
            onSubmit={handleCreateTask}
          />
        )}

        {activeView === 'task' && runDetail && (
          <TaskWorkspace
            detail={runDetail}
            project={projects.find((p) => p.id === runDetail.task.projectId) ?? selectedProject}
            liveEvents={liveEvents}
            elapsedSec={elapsedSec}
            onAddAC={handleAddAgreementAC}
            onReplyStage={handleReplyStage}
            onConfirmStage={handleConfirmStage}
            onAdvanceRun={handleAdvanceRun}
            onBindProjectRepo={handleBindProjectRepo}
            onDecideAcceptance={handleDecideAcceptance}
            onOpenRetry={(nodeKey) => {
              setRetryNodeKey(nodeKey)
              setRetryModalOpen(true)
            }}
            onOpenHistory={() => setHistoryOpen(true)}
          />
        )}

        {activeView === 'knowledge' && (
          <KnowledgeView
            items={scopedKnowledge}
            projectName={selectedProject?.name}
            onAdopt={async (id) => {
              await api.adoptKnowledge(id)
              await refreshBase()
            }}
            onDismiss={async (id) => {
              await api.dismissKnowledge(id)
              await refreshBase()
            }}
            onFlagOutdated={async (id) => {
              await api.flagKnowledgeFeedback(id, 'outdated', '用户手动标记待复核')
              await refreshBase()
            }}
          />
        )}
      </main>

      <RetryModal
        open={retryModalOpen}
        nodeKey={retryNodeKey}
        downstreamLabels={(() => {
          const nodes = runDetail?.run.templateSnapshot?.nodes ?? []
          const idx = nodes.findIndex((n) => n.key === retryNodeKey)
          if (idx < 0) return []
          return nodes.slice(idx + 1).map((n) => getStageLabel(n.key))
        })()}
        busy={Boolean(isRunning)}
        onClose={() => setRetryModalOpen(false)}
        onSubmit={handleRetryNode}
      />

      <HistoryDrawer
        open={historyOpen}
        attempts={runDetail?.attempts ?? []}
        onClose={() => setHistoryOpen(false)}
      />

      <NewProjectModal
        open={newProjectOpen}
        onClose={() => setNewProjectOpen(false)}
        onCreate={handleCreateProject}
      />
    </div>
  )
}
