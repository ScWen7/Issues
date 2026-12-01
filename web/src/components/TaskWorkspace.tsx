import { type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertCircle,
  ArrowLeft,
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Clock,
  Copy,
  ExternalLink,
  FileDiff,
  FolderGit2,
  GitBranch,
  Hand,
  History,
  Link2,
  MessageSquare,
  MoreHorizontal,
  PanelRight,
  Play,
  RotateCcw,
  Send,
  ShieldCheck,
  Square,
  Terminal,
  Workflow,
  X,
} from 'lucide-react'
import { api } from '../api'
import type {
  AttemptEvent,
  ContextReceipt,
  ExecutionPlan,
  KnowledgeItem,
  PlanNodeProgress,
  Project,
  RunDetailResponse,
  RunDiffResponse,
  RunProgress,
  StageKey,
  StageProgress,
  StageSOP,
  StepProgress,
  Task,
  TaskAssignmentEvent,
  User,
} from '../types'
import {
  buildTaskUrl,
  compactDecisionTopic,
  copyTextToClipboard,
  deriveMacroStatus,
  formatDuration,
  formatModelLabel,
  formatRelativeTime,
  getAttemptStatusLabel,
  getPlanNodeStatusLabel,
  getStageLabel,
  mapDecisionsToACs,
  parseCheckerReport,
  parseImplementPayload,
  parseReviewPayload,
  resolvePlanNodeSopName,
  resolveSteerTargetStep,
} from '../utils'
import { AcceptanceReceiptCard } from './AcceptanceReceiptCard'
import { AlignmentStageView } from './AlignmentStageView'
import { AssignmentPopover } from './AssignmentPopover'
import { DiffViewer } from './DiffViewer'
import { MarkdownRenderer } from './MarkdownRenderer'
import { PlanNodeTrack } from './PlanNodeTrack'
import { StageBar } from './StageBar'
import { StepDetailCard, type StepUpstreamHint } from './StepDetailCard'
import { useAttemptTimeline } from './useAttemptTimeline'
import { StepFlow } from './StepFlow'
import { usePopoverDismiss } from './usePopoverDismiss'

interface TaskWorkspaceProps {
  detail: RunDetailResponse
  users: User[]
  assignmentEvents: TaskAssignmentEvent[]
  onAssigned: (result: { task: Task; assignmentEvents: TaskAssignmentEvent[] }) => void
  project?: Project
  implementTemplates?: StageSOP[]
  aliases: string[]
  liveEvents: AttemptEvent[]
  elapsedSec: number
  onBackToHub: () => void
  onAddAC: (text: string) => Promise<void>
  onReplyStage: (input: {
    nodeKey: 'clarify' | 'plan'
    message: string
    expectedAttemptId?: string
    reopenClarify?: boolean
  }) => Promise<void>
  onConfirmStage: (input: {
    nodeKey: 'clarify' | 'plan'
    expectedAttemptId: string
    nextAssigneeId?: string
    handoffNote?: string
    confirmedAcIds?: string[]
    addAcs?: { text: string; source?: string; confirmed?: boolean }[]
    addDecisions?: { questionId?: string; prompt: string; answer: string }[]
    executionPlan?: ExecutionPlan
    workspaceMode?: 'local' | 'new_worktree' | 'existing_worktree'
    workspacePath?: string
    useWorktree?: boolean
    autoAdvance?: boolean
  }) => Promise<void>
  onAdvanceRun: (input: {
    expectedAttemptId?: string
    workspaceMode?: 'local' | 'new_worktree' | 'existing_worktree'
    workspacePath?: string
    useWorktree?: boolean
    promptOverride?: string
  }) => Promise<void>
  onStopRun: () => Promise<void>
  onOpenTask?: (taskId: string) => void
  onSwitchQueuedToWorktree?: () => Promise<void>
  onTakeoverRun?: (reason?: string) => Promise<void>
  onHandbackRun?: (input: {
    mode: 'resubmit' | 'continue_agent'
    note?: string
    planNodeKey?: string
  }) => Promise<void>
  onSteerRun?: (input: {
    instruction: string
    planNodeKey?: string
    stepKey?: string
  }) => Promise<void>
  onNotify?: (msg: string, isError?: boolean) => void
  onRetryStageStep: (input: {
    stageKey: StageKey
    stepKey: string
    stepName?: string
    planNodeKey?: string
    cascade: boolean
    modelAlias?: string
    promptOverride?: string
    latestCheckCommands?: string[]
  }) => Promise<void>
  onWaiveStageStep?: (input: {
    stageKey: StageKey
    stepKey: string
    planNodeKey?: string
    expectedAttemptId: string
    decisionMode?: 'accept_non_blocking' | 'waive'
    reason: string
  }) => Promise<void>
  onSignalPlanNode?: (input: {
    nodeKey: string
    decision: 'approve' | 'reject'
    comment?: string
    selectedOption?: string
  }) => Promise<void>
  onRetryPlanNode?: (input: {
    stageKey: StageKey
    nodeKey: string
    promptOverride?: string
  }) => Promise<void>
  onReworkStage: (input: { stageKey: StageKey; reason: string }) => Promise<void>
  onBindProjectRepo: (repoPath: string) => Promise<void>
  onDecideAcceptance: (input: {
    deliveryReceiptId: string
    outcome: 'accepted' | 'rejected'
    reason?: string
    targetReworkNode?: string
    reworkNodeKeys?: string[]
    confirmedAcIds?: string[]
    confirmAllAcs?: boolean
    confirmedManualItems?: string[]
    confirmAllManualItems?: boolean
    autoStartRework?: boolean
  }) => Promise<void>
  onOpenRetry: (stageKey: StageKey, planNodeKey?: string) => void
  onOpenHistory?: () => void
  onInspectStageSOP: (flowId: string, stageKey?: StageKey) => void
  onOpenSourceChat?: (sessionId: string) => void
  onTriggerDistill: () => Promise<void>
  onOpenKnowledge: () => void
  knowledgeItems?: KnowledgeItem[]
  onKnowledgeRefresh?: () => void
}

type WorkspaceTab = 'flow' | 'diff' | 'verify'

const CTX_ASIDE_STORAGE_KEY = 'ap.ws.ctxAside'
const PKG_TRACK_PREF_KEY = 'ap.exec.pkg_dag_pref.v2'
const INSP_TAB_STORAGE_KEY = 'ap.ws.insp.tab'
const INSP_WIDTH_STORAGE_KEY = 'ap.ws.insp.width'
const OPEN_TOOL_STORAGE_KEY = 'ap.ws.openTool'
const DEFAULT_INSP_WIDTH = 400

type PkgTrackPref = 'expanded' | 'collapsed' | null

function readStoredPkgTrackPref(): PkgTrackPref {
  try {
    const raw = window.localStorage.getItem(PKG_TRACK_PREF_KEY)
    if (raw === 'expanded' || raw === 'collapsed') return raw
  } catch {
    // Ignore storage errors
  }
  return null
}

function writeStoredPkgTrackPref(pref: 'expanded' | 'collapsed') {
  try {
    window.localStorage.setItem(PKG_TRACK_PREF_KEY, pref)
  } catch {
    // Ignore storage errors
  }
}

type LocalOpenTool = 'finder' | 'vscode' | 'cursor' | 'terminal'

const LOCAL_OPEN_TOOLS: { id: LocalOpenTool; label: string }[] = [
  { id: 'vscode', label: 'VS Code' },
  { id: 'cursor', label: 'Cursor' },
  { id: 'finder', label: 'Finder' },
  { id: 'terminal', label: 'Terminal' },
]

function readStoredOpenTool(): LocalOpenTool {
  try {
    const raw = window.localStorage.getItem(OPEN_TOOL_STORAGE_KEY)
    if (raw === 'finder' || raw === 'vscode' || raw === 'cursor' || raw === 'terminal') {
      return raw
    }
  } catch {
    // Ignore storage errors
  }
  return 'vscode'
}

type InspectorTab = 'overview' | 'spec' | 'workspace'

function inspectorWidthMax(): number {
  const viewportWidth = typeof window === 'undefined' ? 1440 : window.innerWidth
  return Math.max(360, Math.min(520, Math.floor(viewportWidth * 0.42)))
}

function clampInspectorWidth(width: number): number {
  return Math.round(Math.min(Math.max(width, 340), inspectorWidthMax()))
}

function readStoredInspectorWidth(): number {
  try {
    const raw = window.localStorage.getItem(INSP_WIDTH_STORAGE_KEY)
    const parsed = raw ? Number.parseInt(raw, 10) : Number.NaN
    return clampInspectorWidth(Number.isFinite(parsed) ? parsed : DEFAULT_INSP_WIDTH)
  } catch {
    return DEFAULT_INSP_WIDTH
  }
}

function writeStoredInspectorWidth(width: number) {
  try {
    window.localStorage.setItem(INSP_WIDTH_STORAGE_KEY, String(clampInspectorWidth(width)))
  } catch {
    // Ignore storage errors
  }
}

function readStoredInspectorTab(): InspectorTab {
  try {
    const raw = window.localStorage.getItem(INSP_TAB_STORAGE_KEY)
    return raw === 'spec' || raw === 'workspace' ? raw : 'overview'
  } catch {
    return 'overview'
  }
}

function buildFallbackProgress(detail: RunDetailResponse): RunProgress {
  const flow = detail.run.flowSnapshot
  const stages: StageProgress[] =
    flow?.stages?.map((st) => ({
      key: st.key,
      name: st.name || getStageLabel(st.key),
      status: 'pending',
      supportsSop: st.key !== 'accept',
      steps: [],
    })) ?? [
      { key: 'clarify', name: '需求澄清', status: 'pending', supportsSop: true, steps: [] },
      { key: 'plan', name: '技术方案', status: 'pending', supportsSop: true, steps: [] },
      { key: 'implement', name: '开发实现', status: 'pending', supportsSop: true, steps: [] },
      { key: 'accept', name: '人工验收', status: 'pending', supportsSop: false, steps: [] },
    ]
  return {
    flowId: flow?.id || detail.run.workflowTemplateId,
    flowName: flow?.name || detail.run.templateSnapshot?.name || detail.run.workflowTemplateId,
    distillAfterAccept: Boolean(flow?.distillAfterAccept),
    activeStageKey: stages[0]?.key ?? 'clarify',
    stages,
  }
}

function pickLivePlanNode(nodes: PlanNodeProgress[]): PlanNodeProgress | undefined {
  if (nodes.length === 0) return undefined
  return (
    nodes.find((pn) => pn.status === 'running') ??
    nodes.find((pn) => pn.status === 'waiting_human') ??
    nodes.find(
      (pn) =>
        (pn.status === 'failed' && !pn.continueOnFailure) || pn.status === 'loop_exhausted',
    ) ??
    nodes.find((pn) => pn.status === 'failed') ??
    nodes.find((pn) => pn.status === 'pending') ??
    nodes[nodes.length - 1]
  )
}

function pickActiveStepKey(steps: StepProgress[], preferredKey?: string): string {
  if (steps.length === 0) return ''
  const liveFreshRunning = steps.find((st) => !st.stale && st.status === 'running')
  if (liveFreshRunning) return liveFreshRunning.key
  const anyRunning = steps.find((st) => st.status === 'running')
  if (anyRunning) return anyRunning.key
  if (preferredKey) {
    const preferred = steps.find((st) => st.key === preferredKey)
    if (preferred && (preferred.status !== 'succeeded' || preferred.stale)) {
      return preferred.key
    }
  }
  const nextPendingOrFail = steps.find((st) => st.status !== 'succeeded' || st.stale)
  if (nextPendingOrFail) return nextPendingOrFail.key
  for (let i = steps.length - 1; i >= 0; i--) {
    if (steps[i].attemptCount > 0 && !steps[i].stale) {
      return steps[i].key
    }
  }
  return steps[0].key
}

export function TaskWorkspace({
  detail,
  users,
  assignmentEvents,
  onAssigned,
  project,
  implementTemplates = [],
  aliases,
  liveEvents,
  elapsedSec,
  onBackToHub,
  onAddAC,
  onReplyStage,
  onConfirmStage,
  onAdvanceRun,
  onStopRun,
  onOpenTask,
  onSwitchQueuedToWorktree,
  onTakeoverRun,
  onHandbackRun,
  onSteerRun,
  onNotify,
  onRetryStageStep,
  onWaiveStageStep,
  onSignalPlanNode,
  onRetryPlanNode,
  onReworkStage,
  onBindProjectRepo,
  onDecideAcceptance,
  onOpenRetry,
  onOpenHistory,
  onInspectStageSOP,
  onOpenSourceChat,
  onTriggerDistill,
  onOpenKnowledge,
  knowledgeItems = [],
  onKnowledgeRefresh,
}: TaskWorkspaceProps) {
  const {
    task,
    run,
    attempts,
    humanGates,
    deliveryReceipts,
    acceptanceDecisions = [],
    contextReceipts,
    workspaceWait,
  } = detail

  const progress = useMemo<RunProgress>(
    () => detail.progress ?? buildFallbackProgress(detail),
    [detail],
  )

  const isRunning = run.status === 'running'
  const isWorkspaceQueued = Boolean(workspaceWait?.waiting)
  const isTakeover = Boolean(run.humanTakeover?.active)
  const isLocalClient =
    typeof window !== 'undefined' &&
    ['localhost', '127.0.0.1', '::1', '[::1]'].includes(window.location.hostname)
  const canStopRun =
    isRunning ||
    isWorkspaceQueued ||
    progress.stages.some((s) => s.status === 'running') ||
    attempts.some((a) => a.status === 'running') ||
    progress.distill?.status === 'running'
  const pendingGate = humanGates.find((g) => g.status === 'pending')
  const latestReceipt = deliveryReceipts[0]

  const latestRunningAttempt = useMemo(
    () => [...attempts].reverse().find((a) => a.status === 'running'),
    [attempts],
  )

  // User navigation selection: null means auto-follow live progress without yanking once user clicks around.
  const [selection, setSelection] = useState<{ stageKey: StageKey; stepKey?: string } | null>(null)
  const [selectedAttemptId, setSelectedAttemptId] = useState<string | null>(null)
  const [activeTab, setActiveTab] = useState<WorkspaceTab>(() =>
    progress.activeStageKey === 'accept' ? 'verify' : 'flow',
  )
  const [ctxCollapsed, setCtxCollapsed] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(CTX_ASIDE_STORAGE_KEY) === 'collapsed'
    } catch {
      return false
    }
  })
  const [ctxDrawerOpen, setCtxDrawerOpen] = useState(false)
  const [pkgTrackPref, setPkgTrackPref] = useState<PkgTrackPref>(() => readStoredPkgTrackPref())
  const [inspTab, setInspTab] = useState<InspectorTab>(() => readStoredInspectorTab())
  const [inspectorWidth, setInspectorWidth] = useState(() => readStoredInspectorWidth())
  const [inspectorResizing, setInspectorResizing] = useState(false)
  const inspectorResizeRef = useRef<{
    pointerId: number
    startX: number
    startWidth: number
    width: number
  } | null>(null)
  const [showAllACs, setShowAllACs] = useState(false)

  const [reworkOpen, setReworkOpen] = useState(false)
  const [reworkReason, setReworkReason] = useState('')
  const [reworking, setReworking] = useState(false)

  const [takingOver, setTakingOver] = useState(false)
  const [switchingToWorktree, setSwitchingToWorktree] = useState(false)
  const [handingBack, setHandingBack] = useState(false)
  const [handbackExpanded, setHandbackExpanded] = useState(false)
  const [handbackNote, setHandbackNote] = useState('')
  const [handbackPlanNodeKey, setHandbackPlanNodeKey] = useState('')
  const [steerText, setSteerText] = useState('')
  const [steering, setSteering] = useState(false)
  const [moreMenuOpen, setMoreMenuOpen] = useState(false)
  const moreMenuRef = usePopoverDismiss(moreMenuOpen, setMoreMenuOpen)
  const [preferredOpenTool, setPreferredOpenTool] = useState<LocalOpenTool>(() => readStoredOpenTool())
  const [openToolMenuOpen, setOpenToolMenuOpen] = useState(false)
  const [openingWorkspace, setOpeningWorkspace] = useState(false)
  const [mcpCopying, setMcpCopying] = useState(false)
  const [mcpCopiedMask, setMcpCopiedMask] = useState('')

  const [planKickoffNote, setPlanKickoffNote] = useState('')
  const [planBindRepoInput, setPlanBindRepoInput] = useState('')
  const [planBindingRepo, setPlanBindingRepo] = useState(false)
  const [planReturnOpen, setPlanReturnOpen] = useState(false)
  const [planReturnReason, setPlanReturnReason] = useState('')
  const [planReturning, setPlanReturning] = useState(false)

  const [diffData, setDiffData] = useState<RunDiffResponse | null>(null)
  const [diffLoading, setDiffLoading] = useState(false)
  const [diffError, setDiffError] = useState('')

  const [showAddACFrozen, setShowAddACFrozen] = useState(false)
  const [frozenExtraAC, setFrozenExtraAC] = useState('')
  const [copiedPath, setCopiedPath] = useState(false)
  const [advancing, setAdvancing] = useState(false)
  const [stopping, setStopping] = useState(false)
  const [addingAC, setAddingAC] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [preStartSpecOpen, setPreStartSpecOpen] = useState(false)
  const [reenterOpen, setReenterOpen] = useState(false)
  const [reenterReason, setReenterReason] = useState('')
  const [reentering, setReentering] = useState(false)
  const [showAllKnowledgeAttempts, setShowAllKnowledgeAttempts] = useState(false)
  const [selectedPlanNodeKey, setSelectedPlanNodeKey] = useState<string>('')
  const [userPinnedPlanNode, setUserPinnedPlanNode] = useState(false)
  const [signalComment, setSignalComment] = useState('')
  const [signalOption, setSignalOption] = useState('')
  const [signalBusy, setSignalBusy] = useState(false)
  const [retryingNodeKey, setRetryingNodeKey] = useState('')
  const [selectedDiffRepo, setSelectedDiffRepo] = useState('all')

  useEffect(() => {
    const handleResize = () => setInspectorWidth((width) => clampInspectorWidth(width))
    window.addEventListener('resize', handleResize)
    return () => window.removeEventListener('resize', handleResize)
  }, [])

  const loadDiff = useCallback(async () => {
    setDiffLoading(true)
    setDiffError('')
    try {
      const res = await api.getRunDiff(run.id)
      setDiffData(res)
    } catch (err) {
      setDiffError(err instanceof Error ? err.message : String(err))
    } finally {
      setDiffLoading(false)
    }
  }, [run.id])

  useEffect(() => {
    if (activeTab === 'diff') {
      void loadDiff()
    }
  }, [activeTab, loadDiff, run.currentHeadCommit])

  const activeStageKey: StageKey =
    progress.activeStageKey || progress.stages[0]?.key || 'clarify'
  const activeStageObj = useMemo(
    () => progress.stages.find((s) => s.key === activeStageKey) ?? progress.stages[0],
    [progress.stages, activeStageKey],
  )
  const activePlanNodes = useMemo<PlanNodeProgress[]>(
    () => (activeStageObj?.key === 'implement' ? activeStageObj.planNodes ?? [] : []),
    [activeStageObj],
  )
  const activeStageHasPlanRail = useMemo(
    () =>
      activePlanNodes.length > 1 ||
      activePlanNodes.some(
        (pn) => pn.kind === 'checkpoint' || pn.isForEachParent || (pn.maxIterations ?? 0) > 0,
      ),
    [activePlanNodes],
  )
  const livePlanNode = useMemo<PlanNodeProgress | undefined>(
    () => (activeStageHasPlanRail ? pickLivePlanNode(activePlanNodes) : undefined),
    [activeStageHasPlanRail, activePlanNodes],
  )
  const liveStepKey = useMemo(() => {
    if (livePlanNode) {
      return pickActiveStepKey(livePlanNode.steps ?? [])
    }
    return pickActiveStepKey(
      activeStageObj?.steps ?? [],
      progress.activeStepKey || activeStageObj?.activeStepKey,
    )
  }, [livePlanNode, activeStageObj, progress.activeStepKey])

  const viewingStageKey: StageKey = selection?.stageKey ?? activeStageKey
  const viewingStage = useMemo(
    () => progress.stages.find((s) => s.key === viewingStageKey) ?? progress.stages[0],
    [progress.stages, viewingStageKey],
  )

  const viewingPlanNodes = useMemo<PlanNodeProgress[]>(() => {
    if (!viewingStage || viewingStage.key !== 'implement') return []
    return viewingStage.planNodes ?? []
  }, [viewingStage])

  const showPlanNodeRail = useMemo(
    () =>
      viewingPlanNodes.length > 1 ||
      viewingPlanNodes.some(
        (pn) => pn.kind === 'checkpoint' || pn.isForEachParent || (pn.maxIterations ?? 0) > 0,
      ),
    [viewingPlanNodes],
  )

  const activePlanNode = useMemo<PlanNodeProgress | undefined>(() => {
    if (!showPlanNodeRail || viewingPlanNodes.length === 0) return undefined
    if (selectedPlanNodeKey) {
      const hit = viewingPlanNodes.find((pn) => pn.nodeKey === selectedPlanNodeKey)
      if (hit) return hit
    }
    return pickLivePlanNode(viewingPlanNodes)
  }, [showPlanNodeRail, viewingPlanNodes, selectedPlanNodeKey])

  const effectiveViewingStage = useMemo<StageProgress | undefined>(() => {
    if (!viewingStage) return undefined
    if (!showPlanNodeRail || !activePlanNode) {
      return {
        ...viewingStage,
        activeStepKey: pickActiveStepKey(viewingStage.steps, viewingStage.activeStepKey),
      }
    }
    const nodeSteps = activePlanNode.steps ?? []
    return {
      ...viewingStage,
      steps: nodeSteps,
      activeStepKey: pickActiveStepKey(nodeSteps),
    }
  }, [viewingStage, showPlanNodeRail, activePlanNode])

  const viewingStepKey = useMemo(() => {
    if (!effectiveViewingStage || effectiveViewingStage.steps.length === 0) return ''
    if (
      selection?.stageKey === effectiveViewingStage.key &&
      selection.stepKey &&
      effectiveViewingStage.steps.some((st) => st.key === selection.stepKey)
    ) {
      return selection.stepKey
    }
    return pickActiveStepKey(effectiveViewingStage.steps, effectiveViewingStage.activeStepKey)
  }, [effectiveViewingStage, selection])

  const viewingStep = useMemo(
    () =>
      effectiveViewingStage?.steps.find((st) => st.key === viewingStepKey) ??
      effectiveViewingStage?.steps[0],
    [effectiveViewingStage, viewingStepKey],
  )

  const viewingStepIdx = useMemo(() => {
    if (!effectiveViewingStage || !viewingStep) return -1
    return effectiveViewingStage.steps.findIndex((st) => st.key === viewingStep.key)
  }, [effectiveViewingStage, viewingStep])

  const precedingAgentStep = useMemo(() => {
    if (!effectiveViewingStage || viewingStepIdx <= 0) return undefined
    for (let i = viewingStepIdx - 1; i >= 0; i--) {
      if (effectiveViewingStage.steps[i].kind === 'agent') {
        return effectiveViewingStage.steps[i]
      }
    }
    return undefined
  }, [effectiveViewingStage, viewingStepIdx])

  const downstreamStepNames = useMemo(() => {
    if (!effectiveViewingStage || viewingStepIdx < 0) return []
    return effectiveViewingStage.steps.slice(viewingStepIdx + 1).map((st) => st.name)
  }, [effectiveViewingStage, viewingStepIdx])

  const isViewingHistoryStage = Boolean(viewingStage && viewingStage.key !== activeStageKey)
  const isViewingDifferentPlanNode = Boolean(
    showPlanNodeRail &&
      livePlanNode &&
      activePlanNode &&
      activePlanNode.nodeKey !== livePlanNode.nodeKey,
  )
  const isViewingOther = Boolean(
    (viewingStage && viewingStage.key !== activeStageKey) ||
      isViewingDifferentPlanNode ||
      (viewingStage?.key === activeStageKey &&
        viewingStep &&
        liveStepKey &&
        viewingStep.key !== liveStepKey),
  )

  const prevRunIdRef = useRef<string>(run.id)
  const prevLiveCursorRef = useRef({
    stageKey: activeStageKey,
    activationId: activeStageObj?.activationId || '',
    planNodeKey: livePlanNode?.nodeKey || '',
    stepKey: liveStepKey,
  })
  const prevPinnedNodeStepRef = useRef({
    planNodeKey: activePlanNode?.nodeKey || '',
    activeStepKey: effectiveViewingStage?.activeStepKey || '',
  })

  useEffect(() => {
    const liveActivationId = activeStageObj?.activationId || ''
    const livePlanNodeKey = livePlanNode?.nodeKey || ''
    const pinnedPlanNodeKey = activePlanNode?.nodeKey || ''
    const pinnedActiveStepKey = effectiveViewingStage?.activeStepKey || ''

    if (prevRunIdRef.current !== run.id) {
      prevRunIdRef.current = run.id
      prevLiveCursorRef.current = {
        stageKey: activeStageKey,
        activationId: liveActivationId,
        planNodeKey: livePlanNodeKey,
        stepKey: liveStepKey,
      }
      prevPinnedNodeStepRef.current = {
        planNodeKey: pinnedPlanNodeKey,
        activeStepKey: pinnedActiveStepKey,
      }
      setSelection(null)
      setSelectedAttemptId(null)
      setReworkOpen(false)
      setReworkReason('')
      setReenterOpen(false)
      setReenterReason('')
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
      setCtxDrawerOpen(false)
      setSignalComment('')
      setSignalOption('')
      setSelectedDiffRepo('all')
      setDiffData(null)
      setStopping(false)
      setActiveTab(activeStageKey === 'accept' ? 'verify' : 'flow')
      return
    }

    const prevLive = prevLiveCursorRef.current
    const liveCursorChanged =
      prevLive.stageKey !== activeStageKey ||
      prevLive.activationId !== liveActivationId ||
      prevLive.planNodeKey !== livePlanNodeKey ||
      prevLive.stepKey !== liveStepKey

    if (liveCursorChanged) {
      const watchingLiveStage =
        viewingStageKey === prevLive.stageKey || viewingStageKey === activeStageKey
      const notPinnedElsewhere =
        !userPinnedPlanNode ||
        !selectedPlanNodeKey ||
        selectedPlanNodeKey === prevLive.planNodeKey ||
        selectedPlanNodeKey === livePlanNodeKey ||
        prevLive.planNodeKey !== livePlanNodeKey

      if (activeTab === 'flow' && watchingLiveStage && notPinnedElsewhere) {
        setSelection(null)
        setSelectedPlanNodeKey('')
        setUserPinnedPlanNode(false)
        setSelectedAttemptId(null)
        if (activeStageKey === 'accept' && !isTakeover) {
          setActiveTab('verify')
        }
      }
      prevLiveCursorRef.current = {
        stageKey: activeStageKey,
        activationId: liveActivationId,
        planNodeKey: livePlanNodeKey,
        stepKey: liveStepKey,
      }
    }

    const prevPinned = prevPinnedNodeStepRef.current
    if (
      activeTab === 'flow' &&
      userPinnedPlanNode &&
      pinnedPlanNodeKey &&
      prevPinned.planNodeKey === pinnedPlanNodeKey &&
      prevPinned.activeStepKey !== pinnedActiveStepKey
    ) {
      setSelection({ stageKey: viewingStageKey })
      setSelectedAttemptId(null)
    }
    prevPinnedNodeStepRef.current = {
      planNodeKey: pinnedPlanNodeKey,
      activeStepKey: pinnedActiveStepKey,
    }
  }, [
    run.id,
    activeTab,
    activeStageKey,
    activeStageObj?.activationId,
    livePlanNode?.nodeKey,
    liveStepKey,
    viewingStageKey,
    userPinnedPlanNode,
    selectedPlanNodeKey,
    activePlanNode?.nodeKey,
    effectiveViewingStage?.activeStepKey,
  ])

  const attemptsForStep = useMemo(() => {
    if (!viewingStage || !viewingStep) return []
    return attempts.filter((a) => {
      if (showPlanNodeRail && activePlanNode && a.planNodeId && a.planNodeId !== activePlanNode.id) {
        return false
      }
      if (viewingStage.activationId) {
        return (
          a.activationId === viewingStage.activationId &&
          (a.stepKey || a.nodeKey) === viewingStep.key
        )
      }
      return (
        (a.stageKey || a.nodeKey) === viewingStage.key &&
        (a.stepKey || a.nodeKey) === viewingStep.key
      )
    })
  }, [attempts, viewingStage, viewingStep, showPlanNodeRail, activePlanNode])

  const viewingAttempt = useMemo(() => {
    if (viewingStep?.latestAttemptId) {
      const byId = attempts.find((a) => a.id === viewingStep.latestAttemptId)
      if (byId) return byId
    }
    return attemptsForStep[attemptsForStep.length - 1]
  }, [viewingStep?.latestAttemptId, attempts, attemptsForStep])

  // Reset selected historical attempt whenever stage, activation, plan node, or step changes.
  useEffect(() => {
    setSelectedAttemptId(null)
    setShowAllKnowledgeAttempts(false)
  }, [viewingStage?.key, viewingStage?.activationId, activePlanNode?.id, viewingStep?.key])

  const displayedAttempt = useMemo(() => {
    if (selectedAttemptId) {
      const found = attemptsForStep.find((a) => a.id === selectedAttemptId)
      if (found) return found
    }
    return viewingAttempt
  }, [selectedAttemptId, attemptsForStep, viewingAttempt])

  const isDisplayedStepRunning = Boolean(
    displayedAttempt?.status === 'running' ||
      (!selectedAttemptId && viewingStep?.status === 'running'),
  )
  const latestIsRunning = Boolean(
    viewingAttempt?.status === 'running' || viewingStep?.status === 'running',
  )

  const clockTargetAttempt =
    displayedAttempt?.status === 'running' ? displayedAttempt : latestRunningAttempt

  const [liveClockSec, setLiveClockSec] = useState(0)
  useEffect(() => {
    if (!isRunning || !clockTargetAttempt?.startedAt) {
      setLiveClockSec(0)
      return
    }
    const compute = () => {
      const startedMs = Date.parse(clockTargetAttempt.startedAt)
      if (Number.isNaN(startedMs)) return elapsedSec
      return Math.max(elapsedSec, Math.floor((Date.now() - startedMs) / 1000))
    }
    setLiveClockSec(compute())
    const timer = window.setInterval(() => setLiveClockSec(compute()), 1000)
    return () => window.clearInterval(timer)
  }, [isRunning, clockTargetAttempt?.id, clockTargetAttempt?.startedAt, elapsedSec])

  const effectiveElapsedSec = Math.max(elapsedSec, liveClockSec)

  const upstreamHint = useMemo<StepUpstreamHint | undefined>(() => {
    if (!effectiveViewingStage || !viewingStep) return undefined
    const idx = effectiveViewingStage.steps.findIndex((s) => s.key === viewingStep.key)
    const prevStep = idx > 0 ? effectiveViewingStage.steps[idx - 1] : undefined
    const waitingPackages =
      showPlanNodeRail && activePlanNode?.needs?.length
        ? activePlanNode.needs.map((needKey) => {
            const dep = viewingPlanNodes.find((n) => n.nodeKey === needKey)
            return {
              title: dep?.title || needKey,
              status: dep?.status || 'pending',
            }
          })
        : undefined
    const hasPrevWait = Boolean(prevStep && prevStep.status !== 'succeeded')
    if (!hasPrevWait && (!waitingPackages || waitingPackages.length === 0)) return undefined
    return {
      waitingStepName: hasPrevWait ? prevStep?.name : undefined,
      waitingStepStatus: hasPrevWait ? prevStep?.status : undefined,
      waitingPackages,
    }
  }, [effectiveViewingStage, viewingStep, showPlanNodeRail, activePlanNode, viewingPlanNodes])

  const hasWaitingUpstreamPackage = useMemo(() => {
    if (!showPlanNodeRail || !activePlanNode?.needs?.length) return false
    return activePlanNode.needs.some((needKey) => {
      const dep = viewingPlanNodes.find((n) => n.nodeKey === needKey)
      return Boolean(dep && dep.status !== 'succeeded' && dep.status !== 'skipped')
    })
  }, [showPlanNodeRail, activePlanNode, viewingPlanNodes])

  // Header status derived cleanly via unified macro status logic.
  let headerStatus = deriveMacroStatus(task, progress)
  if (isRunning && activeStageObj) {
    headerStatus = {
      ...headerStatus,
      label: `${activeStageObj.name}中`,
      tone: 'running',
    }
  } else if (task.status === 'accepted') {
    headerStatus = {
      ...headerStatus,
      label: '已验收通过',
      tone: 'success',
    }
  } else if (pendingGate) {
    headerStatus = {
      ...headerStatus,
      label: pendingGate.nodeKey === 'plan' ? '方案待确认' : '澄清待拍板',
      tone: 'warning',
    }
  }

  const isZeroAttemptPreStart = Boolean(
    activeTab === 'flow' &&
      !isRunning &&
      task.status !== 'accepted' &&
      viewingStage?.key === activeStageKey &&
      viewingStage?.status === 'pending' &&
      viewingStage.steps.every((s) => s.attemptCount === 0),
  )

  const nextStageAfterViewing = useMemo(() => {
    if (!viewingStage) return undefined
    const idx = progress.stages.findIndex((s) => s.key === viewingStage.key)
    if (idx < 0) return undefined
    return progress.stages.slice(idx + 1).find((s) => s.status !== 'skipped')
  }, [progress.stages, viewingStage])

  const rejectTargets = useMemo(() => {
    const acceptIdx = progress.stages.findIndex((s) => s.key === 'accept')
    const candidates = acceptIdx >= 0 ? progress.stages.slice(0, acceptIdx) : progress.stages
    return candidates.map((s) => ({
      key: s.key,
      name: s.name,
      skipped: s.status === 'skipped',
      nextRound: (s.round ?? 0) + 1,
    }))
  }, [progress.stages])

  useEffect(() => {
    setReenterOpen(false)
    setReenterReason('')
  }, [viewingStageKey])

  // Alignment extra-step support (e.g. plan + plan-review inside plan stage).
  const isAlignmentStage = viewingStage?.key === 'clarify' || viewingStage?.key === 'plan'
  const primaryAlignmentStep = useMemo(() => {
    if (!viewingStage || !isAlignmentStage) return undefined
    return viewingStage.steps.find((st) => st.kind === 'agent') ?? viewingStage.steps[0]
  }, [viewingStage, isAlignmentStage])
  const showAlignmentChat = Boolean(
    isAlignmentStage && (!viewingStep || viewingStep.key === primaryAlignmentStep?.key),
  )
  const alignmentReviewStep = useMemo(() => {
    if (!viewingStage || !isAlignmentStage) return undefined
    return viewingStage.steps.find((st) => st.kind === 'review')
  }, [viewingStage, isAlignmentStage])
  const alignmentReviewStatus = useMemo(() => {
    if (!alignmentReviewStep) return undefined
    const revAtt = alignmentReviewStep.latestAttemptId
      ? attempts.find((a) => a.id === alignmentReviewStep.latestAttemptId)
      : undefined
    const revPayload = parseReviewPayload(revAtt)
    const blockingCount = revPayload?.blocking_issues?.length ?? 0
    return {
      stepKey: alignmentReviewStep.key,
      stepName: alignmentReviewStep.name,
      running: alignmentReviewStep.status === 'running',
      failed:
        alignmentReviewStep.status === 'failed' ||
        alignmentReviewStep.status === 'blocked' ||
        revPayload?.verdict === 'rework' ||
        revPayload?.verdict === 'fail',
      blockingCount,
    }
  }, [alignmentReviewStep, attempts])

  const stageTimelineSteps = useAttemptTimeline(
    activeTab === 'flow' && !showAlignmentChat && viewingStep ? displayedAttempt?.id : undefined,
    liveEvents, isDisplayedStepRunning, onNotify,
  )

  // File change badge from diff, latest check/implement attempt, or receipt.
  const implementStage = useMemo(
    () => progress.stages.find((s) => s.key === 'implement'),
    [progress.stages],
  )
  const changedFileCount = useMemo(() => {
    if (diffData?.repos && diffData.repos.length > 0) {
      return diffData.repos.reduce((n, r) => n + (r.files?.length ?? 0), 0)
    }
    if (diffData?.files?.length !== undefined) return diffData.files.length
    for (let i = attempts.length - 1; i >= 0; i--) {
      const a = attempts[i]
      if (a.stale) continue
      const rep = parseCheckerReport(a.artifactsJson)
      if (rep?.changedFiles?.length) return rep.changedFiles.length
      const impl = parseImplementPayload(a)
      if (impl?.changed_files?.length) return impl.changed_files.length
    }
    return latestReceipt?.changeScope?.length ?? 0
  }, [diffData?.files, diffData?.repos, attempts, latestReceipt?.changeScope])

  const sourceChatId =
    task.externalRef?.adapter === 'chat_session' ? task.externalRef.externalId : undefined

  async function handleCopyPath(customPath?: string) {
    const target = customPath || run.workspacePath
    if (!target) return
    try {
      await navigator.clipboard.writeText(target)
      setCopiedPath(true)
      setTimeout(() => setCopiedPath(false), 1500)
    } catch {
      // Ignore clipboard failures
    }
  }

  const implementPlanNodes = useMemo(
    () => (implementStage?.planNodes ?? []).filter((n) => !n.isFinalGate && !n.isForEachParent),
    [implementStage?.planNodes],
  )
  const hasWorkspaceDir = Boolean(
    run.workspacePath || (run.repoWorkspaces && Object.keys(run.repoWorkspaces).length > 0),
  )
  const canTakeover =
    !isTakeover &&
    Boolean(onTakeoverRun) &&
    task.status !== 'accepted' &&
    hasWorkspaceDir &&
    (Boolean(implementStage?.activationId) ||
      run.status === 'ready_for_accept' ||
      activeStageKey === 'implement' ||
      activeStageKey === 'accept')

  const focusedNodeLiveStep = useMemo(() => {
    const steps = effectiveViewingStage?.steps ?? []
    return (
      steps.find((st) => !st.stale && st.status === 'running') ??
      steps.find((st) => st.key === effectiveViewingStage?.activeStepKey) ??
      viewingStep
    )
  }, [effectiveViewingStage, viewingStep])

  const steerTargetStep = useMemo(
    () =>
      effectiveViewingStage
        ? resolveSteerTargetStep(effectiveViewingStage.steps, focusedNodeLiveStep?.key)
        : undefined,
    [effectiveViewingStage, focusedNodeLiveStep?.key],
  )

  const steerCascadeStepNames = useMemo(() => {
    if (!effectiveViewingStage || !steerTargetStep) return []
    const idx = effectiveViewingStage.steps.findIndex((st) => st.key === steerTargetStep.key)
    if (idx < 0) return []
    return effectiveViewingStage.steps.slice(idx + 1).map((st) => st.name)
  }, [effectiveViewingStage, steerTargetStep])

  const isFocusedPackageRunning = showPlanNodeRail
    ? Boolean(
        activePlanNode &&
          activePlanNode.status === 'running' &&
          activePlanNode.kind === 'sub_sop' &&
          !activePlanNode.isFinalGate &&
          !activePlanNode.isForEachParent,
      )
    : viewingStage?.status === 'running'

  const showSteerDock = Boolean(
    !isTakeover &&
      onSteerRun &&
      task.status !== 'accepted' &&
      viewingStage?.key === 'implement' &&
      viewingStage.activationId === activeStageObj?.activationId &&
      isRunning &&
      isFocusedPackageRunning &&
      steerTargetStep,
  )

  const steerChangedCount = useMemo(() => {
    if (activePlanNode?.repoKey && diffData?.repos && diffData.repos.length > 0) {
      const repoDiff = diffData.repos.find((r) => r.repoKey === activePlanNode.repoKey)
      if (repoDiff) return repoDiff.files?.length ?? 0
    }
    return changedFileCount
  }, [activePlanNode?.repoKey, diffData?.repos, changedFileCount])

  const otherRunningCount = useMemo(() => {
    if (!showPlanNodeRail) return 0
    return viewingPlanNodes.filter(
      (n) => !n.parentNodeKey && n.nodeKey !== activePlanNode?.nodeKey && n.status === 'running',
    ).length
  }, [showPlanNodeRail, viewingPlanNodes, activePlanNode?.nodeKey])

  async function handleTakeoverClick() {
    if (!onTakeoverRun || takingOver) return
    if (isRunning) {
      const ok = window.confirm('当前 AI 正在运行，接手将立即暂停 AI 执行并保留当前工作区，确认接手？')
      if (!ok) return
    }
    setTakingOver(true)
    try {
      await onTakeoverRun()
      setReworkOpen(false)
    } finally {
      setTakingOver(false)
    }
  }

  async function handleHandbackSubmit(mode: 'resubmit' | 'continue_agent') {
    if (!onHandbackRun || handingBack) return
    if (mode === 'continue_agent' && implementPlanNodes.length > 1 && !handbackPlanNodeKey) {
      onNotify?.('当前包含多个并行工作包，请先在下拉框中选择要让 AI 继续的工作包', true)
      return
    }
    setHandingBack(true)
    try {
      await onHandbackRun({
        mode,
        note: handbackNote.trim() || undefined,
        planNodeKey: handbackPlanNodeKey || undefined,
      })
      setHandbackNote('')
      setHandbackExpanded(false)
      setHandbackPlanNodeKey('')
    } finally {
      setHandingBack(false)
    }
  }

  async function handleSteerSubmit() {
    const instruction = steerText.trim()
    if (!onSteerRun || !instruction || steering || !steerTargetStep || !viewingStage) return
    const targetPlanNodeKey =
      activePlanNode && !activePlanNode.isFinalGate && !activePlanNode.isForEachParent
        ? activePlanNode.nodeKey
        : implementPlanNodes.length === 1
          ? implementPlanNodes[0].nodeKey
          : undefined
    setSteering(true)
    try {
      await onSteerRun({
        instruction,
        planNodeKey: targetPlanNodeKey,
        stepKey: steerTargetStep.key,
      })
      setSteerText('')
      setSelectedAttemptId(null)
      if (!showPlanNodeRail || !livePlanNode || activePlanNode?.nodeKey === livePlanNode.nodeKey) {
        setSelection(null)
      } else {
        setSelection({ stageKey: viewingStage.key, stepKey: steerTargetStep.key })
      }
    } finally {
      setSteering(false)
    }
  }

  async function handleOpenWorkspaceWith(tool: LocalOpenTool, repoKey?: string) {
    if (openingWorkspace) return
    setPreferredOpenTool(tool)
    try {
      window.localStorage.setItem(OPEN_TOOL_STORAGE_KEY, tool)
    } catch {
      // Ignore storage errors
    }
    setOpenToolMenuOpen(false)
    setOpeningWorkspace(true)
    try {
      const res = await api.openWorkspace(run.id, { tool, repoKey })
      const label = LOCAL_OPEN_TOOLS.find((t) => t.id === tool)?.label || tool
      onNotify?.(`已在 ${label} 中打开 ${res.path}`)
    } catch (err) {
      onNotify?.(err instanceof Error ? err.message : '打开本地工作区失败', true)
    } finally {
      setOpeningWorkspace(false)
    }
  }

  async function handleCopyContextMCP() {
    if (mcpCopying) return
    setMcpCopying(true)
    try {
      const res = await api.mintContextToken(run.id)
      const ok = await copyTextToClipboard(res.mcpConfigJson)
      setMcpCopiedMask(res.maskedToken)
      setTimeout(() => setMcpCopiedMask(''), 4000)
      if (ok) {
        onNotify?.(`已复制只读 MCP 配置（凭证 ${res.maskedToken}，8 小时内有效，验收后自动撤销）`)
      } else {
        onNotify?.('复制失败，请检查浏览器剪贴板权限', true)
      }
    } catch (err) {
      onNotify?.(err instanceof Error ? err.message : '生成只读 MCP 凭证失败', true)
    } finally {
      setMcpCopying(false)
    }
  }

  const [copyLinkState, setCopyLinkState] = useState<'idle' | 'copied' | 'failed'>('idle')
  const [copyAnnouncement, setCopyAnnouncement] = useState('')
  const [assignmentOpen, setAssignmentOpen] = useState(false)
  const currentOwner = users.find((u) => u.id === task.currentAssigneeId)
  const copyLinkTimerRef = useRef<number | null>(null)
  const lastAnnouncementRef = useRef('')

  async function copyTaskLink() {
    const ok = await copyTextToClipboard(buildTaskUrl(task.id))
    if (copyLinkTimerRef.current !== null) window.clearTimeout(copyLinkTimerRef.current)
    setCopyLinkState(ok ? 'copied' : 'failed')
    let msg = ok ? '任务链接已复制' : '复制失败，请手动复制地址栏链接'
    if (msg === lastAnnouncementRef.current) msg += '\u00A0'
    lastAnnouncementRef.current = msg
    setCopyAnnouncement('')
    requestAnimationFrame(() => setCopyAnnouncement(msg))
    copyLinkTimerRef.current = window.setTimeout(() => {
      setCopyLinkState('idle')
      setCopyAnnouncement('')
    }, 2000)
  }

  const copyLinkLabel =
    copyLinkState === 'copied' ? '已复制链接' : copyLinkState === 'failed' ? '复制失败' : '复制链接'

  async function handleAddFrozenAC() {
    if (!frozenExtraAC.trim() || addingAC) return
    setAddingAC(true)
    try {
      await onAddAC(frozenExtraAC.trim())
      setFrozenExtraAC('')
      setShowAddACFrozen(false)
    } finally {
      setAddingAC(false)
    }
  }

  async function handleAdvanceClick(opts?: {
    expectedAttemptId?: string
    useWorktree?: boolean
    promptOverride?: string
  }) {
    if (advancing || isRunning) return
    setAdvancing(true)
    try {
      await onAdvanceRun(opts ?? {})
      setSelection(null)
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
      setSelectedAttemptId(null)
    } finally {
      setAdvancing(false)
    }
  }

  async function handleConfirmRework() {
    if (!viewingStage || !reworkReason.trim() || reworking || isRunning) return
    setReworking(true)
    try {
      await onReworkStage({
        stageKey: viewingStage.key,
        reason: reworkReason.trim(),
      })
      setReworkOpen(false)
      setReworkReason('')
      setSelection(null)
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
    } finally {
      setReworking(false)
    }
  }

  function handleSelectStageChip(stageKey: StageKey) {
    if (stageKey === activeStageKey) {
      setSelection(null)
    } else {
      setSelection({ stageKey })
    }
    setSelectedPlanNodeKey('')
    setUserPinnedPlanNode(false)
    setSelectedAttemptId(null)
    if (stageKey === 'accept') {
      setActiveTab('verify')
    } else {
      setActiveTab('flow')
    }
  }

  function handleSelectStep(stageKey: StageKey, stepKey: string) {
    const isLiveTarget =
      stageKey === activeStageKey &&
      (!showPlanNodeRail || !livePlanNode || activePlanNode?.nodeKey === livePlanNode.nodeKey) &&
      stepKey === liveStepKey
    if (isLiveTarget) {
      setSelection(null)
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
    } else {
      setSelection({ stageKey, stepKey })
    }
    setSelectedAttemptId(null)
    setActiveTab('flow')
  }

  async function handleRetryStageStep(input: {
    stageKey: StageKey
    stepKey: string
    stepName?: string
    planNodeKey?: string
    cascade: boolean
    modelAlias?: string
    promptOverride?: string
    latestCheckCommands?: string[]
  }) {
    await onRetryStageStep(input)
    setSelectedAttemptId(null)
    setActiveTab('flow')
    if (input.cascade) {
      setSelection(null)
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
      return
    }
    const isLiveTarget =
      input.stageKey === activeStageKey &&
      (!showPlanNodeRail ||
        !livePlanNode ||
        (input.planNodeKey || activePlanNode?.nodeKey) === livePlanNode.nodeKey) &&
      input.stepKey === liveStepKey
    if (isLiveTarget) {
      setSelection(null)
      setSelectedPlanNodeKey('')
      setUserPinnedPlanNode(false)
    } else {
      setSelection({ stageKey: input.stageKey, stepKey: input.stepKey })
    }
  }

  async function handleWaiveStageStep(input: {
    stageKey: StageKey
    stepKey: string
    planNodeKey?: string
    expectedAttemptId: string
    decisionMode?: 'accept_non_blocking' | 'waive'
    reason: string
  }) {
    if (!onWaiveStageStep) return
    await onWaiveStageStep(input)
    setSelectedAttemptId(null)
    setActiveTab('flow')
    setSelection(null)
    setSelectedPlanNodeKey('')
    setUserPinnedPlanNode(false)
  }

  function handleReturnToCurrent() {
    setSelection(null)
    setSelectedPlanNodeKey('')
    setUserPinnedPlanNode(false)
    setSelectedAttemptId(null)
    setActiveTab(activeStageKey === 'accept' ? 'verify' : 'flow')
  }

  function toggleContextAside() {
    if (window.innerWidth < 1200) {
      setCtxDrawerOpen((v) => !v)
      return
    }
    setCtxCollapsed((prev) => {
      const next = !prev
      try {
        window.localStorage.setItem(CTX_ASIDE_STORAGE_KEY, next ? 'collapsed' : 'open')
      } catch {
        // Ignore storage errors
      }
      return next
    })
  }

  const implementVerifySummary = useMemo(() => {
    if (!implementStage) return null
    const verifySteps = implementStage.steps.filter(
      (s) => s.kind === 'check' || s.kind === 'review',
    )
    if (verifySteps.length === 0) return null
    const parts: string[] = []
    let targetStepKey = verifySteps[0].key
    let hasIssue = false
    for (const vs of verifySteps) {
      if (vs.status === 'failed' || vs.status === 'blocked' || vs.status === 'waiting_human') {
        hasIssue = true
        targetStepKey = vs.key
      }
      const att = vs.latestAttemptId ? attempts.find((a) => a.id === vs.latestAttemptId) : undefined
      if (vs.kind === 'check') {
        const rep = parseCheckerReport(att?.artifactsJson)
        if (rep && (rep.commandResults?.length ?? 0) > 0) {
          const passed = rep.commandResults!.filter((c) => c.passed).length
          parts.push(`${vs.name} ${rep.passed ? '✓' : '✗'} ${passed}/${rep.commandResults!.length}`)
        } else {
          parts.push(`${vs.name} ${vs.status === 'succeeded' ? '✓' : '·'}`)
        }
      } else {
        const rev = parseReviewPayload(att)
        parts.push(
          `${vs.name} ${rev?.verdict === 'pass' ? '通过' : rev?.verdict === 'waived' ? '已裁决' : vs.status === 'waiting_human' ? '待仲裁' : vs.status === 'succeeded' ? '✓' : '待处理'}`,
        )
      }
    }
    return {
      text: `开发实现 · ${parts.join(' · ')}`,
      targetStepKey,
      hasIssue,
    }
  }, [implementStage, attempts])

  const blockedImplementStep = useMemo(() => {
    if (!implementStage) return undefined
    return implementStage.steps.find(
      (s) => !s.stale && (s.status === 'failed' || s.status === 'blocked' || s.status === 'waiting_human'),
    )
  }, [implementStage])

  const shortWorkspaceLabel = useMemo(() => {
    if (run.worktreeBranch) return run.worktreeBranch
    if (!run.workspacePath) return ''
    const parts = run.workspacePath.replace(/\/+$/, '').split('/')
    return parts[parts.length - 1] || run.workspacePath
  }, [run.worktreeBranch, run.workspacePath])

  const topViewingPlanNodes = useMemo(
    () => viewingPlanNodes.filter((pn) => !pn.parentNodeKey),
    [viewingPlanNodes],
  )
  const hasAttentionPlanNode = useMemo(
    () =>
      topViewingPlanNodes.some(
        (pn) =>
          pn.status === 'failed' ||
          pn.status === 'loop_exhausted' ||
          pn.status === 'waiting_human',
      ),
    [topViewingPlanNodes],
  )
  const autoPkgTrackCollapsed = !(topViewingPlanNodes.length <= 6 || hasAttentionPlanNode)
  const effectivePkgTrackCollapsed =
    pkgTrackPref === null ? autoPkgTrackCollapsed : pkgTrackPref === 'collapsed'

  const activePlanNodeTooltip = useMemo(() => {
    if (!showPlanNodeRail || !activePlanNode) return undefined
    const title = activePlanNode.title || activePlanNode.nodeKey
    const repo = activePlanNode.repoKey ? `@${activePlanNode.repoKey}` : undefined
    const sop =
      activePlanNode.kind === 'sub_sop'
        ? resolvePlanNodeSopName(activePlanNode, implementTemplates)
        : undefined
    const upstream = (activePlanNode.needs ?? []).map((k) => {
      const dep = viewingPlanNodes.find((p) => p.nodeKey === k)
      return dep?.title || k
    })
    const downstream = viewingPlanNodes
      .filter((p) => !p.parentNodeKey && (p.needs ?? []).includes(activePlanNode.nodeKey))
      .map((p) => p.title || p.nodeKey)
    return [
      title,
      repo,
      sop,
      upstream.length > 0 ? `依赖：${upstream.join('、')}` : '',
      downstream.length > 0 ? `完成后解锁：${downstream.join('、')}` : '',
    ]
      .filter(Boolean)
      .join(' · ')
  }, [showPlanNodeRail, activePlanNode, implementTemplates, viewingPlanNodes])

  function togglePkgTrack() {
    const nextPref = effectivePkgTrackCollapsed ? 'expanded' : 'collapsed'
    setPkgTrackPref(nextPref)
    writeStoredPkgTrackPref(nextPref)
  }

  function closeOrCollapseInspector() {
    if (ctxDrawerOpen) {
      setCtxDrawerOpen(false)
      return
    }
    toggleContextAside()
  }

  const isFlushAlignmentBody =
    activeTab === 'flow' &&
    !isZeroAttemptPreStart &&
    viewingStage?.status !== 'skipped' &&
    isAlignmentStage &&
    showAlignmentChat

  const isExecBody = Boolean(
    activeTab === 'flow' &&
      !isZeroAttemptPreStart &&
      viewingStage?.status !== 'skipped' &&
      viewingStage &&
      viewingStage.key !== 'accept' &&
      (!isAlignmentStage || (!showAlignmentChat && Boolean(viewingStep))),
  )

  const needsSnapshot = (activeTab === 'verify' && !!latestReceipt) ||
    (isExecBody && inspTab === 'workspace' && (!ctxCollapsed || ctxDrawerOpen))
  const [workspaceState, setWorkspaceState] = useState<RunDetailResponse['workspaceState']>()
  const [snapshotError, setSnapshotError] = useState('')
  const [snapshotRetry, setSnapshotRetry] = useState(0)
  useEffect(() => {
    setWorkspaceState(undefined)
    setSnapshotError('')
    if (!needsSnapshot) return
    const controller = new AbortController()
    void api.getWorkspaceState(run.id, controller.signal).then((state) => {
      if (!controller.signal.aborted) setWorkspaceState(state)
    }).catch(() => {
      if (!controller.signal.aborted) setSnapshotError('读取工作区快照失败')
    })
    return () => controller.abort()
  }, [run.id, run.updatedAt, latestReceipt?.id, needsSnapshot, snapshotRetry])

  const snapshotStatus = needsSnapshot && !workspaceState && (
    <div className="muted" role="status">
      {snapshotError || '正在核对工作区快照…'}
      {snapshotError && <button type="button" className="link-btn" onClick={() => setSnapshotRetry((n) => n + 1)}>重试</button>}
    </div>
  )

  function handleSelectDistill() {
    setSelection({ stageKey: 'accept' })
    setActiveTab('verify')
    window.setTimeout(() => {
      document.getElementById('distill-section')?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
    }, 60)
  }

  function updateInspectorWidth(width: number, persist = false) {
    const next = clampInspectorWidth(width)
    setInspectorWidth(next)
    if (persist) writeStoredInspectorWidth(next)
  }

  function handleInspectorSashPointerDown(event: ReactPointerEvent<HTMLDivElement>) {
    if (event.button !== 0) return
    event.preventDefault()
    inspectorResizeRef.current = {
      pointerId: event.pointerId,
      startX: event.clientX,
      startWidth: inspectorWidth,
      width: inspectorWidth,
    }
    event.currentTarget.setPointerCapture(event.pointerId)
    setInspectorResizing(true)
  }

  function handleInspectorSashPointerMove(event: ReactPointerEvent<HTMLDivElement>) {
    const drag = inspectorResizeRef.current
    if (!drag || drag.pointerId !== event.pointerId) return
    const next = clampInspectorWidth(drag.startWidth + (drag.startX - event.clientX))
    drag.width = next
    setInspectorWidth(next)
  }

  function finishInspectorSashDrag(event: ReactPointerEvent<HTMLDivElement>) {
    const drag = inspectorResizeRef.current
    if (!drag || drag.pointerId !== event.pointerId) return
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId)
    }
    inspectorResizeRef.current = null
    setInspectorResizing(false)
    writeStoredInspectorWidth(drag.width)
  }

  function handleInspectorSashKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      event.preventDefault()
      const delta = event.key === 'ArrowLeft' ? 24 : -24
      updateInspectorWidth(inspectorWidth + delta, true)
      return
    }
    if (event.key === 'Enter') {
      event.preventDefault()
      updateInspectorWidth(DEFAULT_INSP_WIDTH, true)
    }
  }

  function renderInspectorSash() {
    return (
      <div
        className="exec-panel-sash"
        role="separator"
        aria-orientation="vertical"
        aria-label="调整上下文面板宽度"
        aria-valuemin={340}
        aria-valuemax={inspectorWidthMax()}
        aria-valuenow={inspectorWidth}
        tabIndex={ctxCollapsed ? -1 : 0}
        title="拖拽调整宽度，双击或按 Enter 重置"
        onPointerDown={handleInspectorSashPointerDown}
        onPointerMove={handleInspectorSashPointerMove}
        onPointerUp={finishInspectorSashDrag}
        onPointerCancel={finishInspectorSashDrag}
        onKeyDown={handleInspectorSashKeyDown}
        onDoubleClick={() => updateInspectorWidth(DEFAULT_INSP_WIDTH, true)}
      />
    )
  }

  function selectInspectorTab(tab: InspectorTab) {
    setInspTab(tab)
    try {
      window.localStorage.setItem(INSP_TAB_STORAGE_KEY, tab)
    } catch {
      // Ignore storage errors
    }
  }

  function renderContextSidebar() {
    const activeNodeMeta =
      showPlanNodeRail && activePlanNode ? getPlanNodeStatusLabel(activePlanNode.status) : null
    const viewingStageMeta = getAttemptStatusLabel(viewingStage?.status || 'pending')
    const activeNodeSop =
      showPlanNodeRail && activePlanNode
        ? resolvePlanNodeSopName(activePlanNode, implementTemplates)
        : ''
    const activeNodeNeeds =
      showPlanNodeRail && activePlanNode?.needs?.length
        ? activePlanNode.needs.map((k) => {
            const dep = viewingPlanNodes.find((n) => n.nodeKey === k)
            return dep?.title || k
          })
        : []

    const rawACs = task.agreement.acs ?? []
    const focusedACSet = new Set(showPlanNodeRail ? (activePlanNode?.acIds ?? []) : [])
    const sortedACs =
      focusedACSet.size > 0
        ? [
            ...rawACs.filter((ac) => focusedACSet.has(ac.id)),
            ...rawACs.filter((ac) => !focusedACSet.has(ac.id)),
          ]
        : rawACs
    const visibleACs = sortedACs.length > 6 && !showAllACs ? sortedACs.slice(0, 4) : sortedACs
    const receiptGroups = new Map<string, ContextReceipt[]>()
    for (const receipt of contextReceipts) {
      const key = receipt.attemptId || receipt.nodeKey
      const group = receiptGroups.get(key) ?? []
      group.push(receipt)
      receiptGroups.set(key, group)
    }
    const knowledgeGroups = [...receiptGroups.entries()].map(([key, receipts]) => {
      const receipt = receipts[0]
      const attempt = attempts.find((item) => item.id === receipt.attemptId)
      const stage = attempt && progress.stages.find((item) =>
        attempt.activationId ? item.activationId === attempt.activationId : item.key === attempt.stageKey,
      )
      const planNode = stage?.planNodes?.find((item) => item.id === attempt?.planNodeId)
      const step = (planNode?.steps ?? stage?.steps)?.find((item) => item.key === (attempt?.stepKey || attempt?.nodeKey))
      const stepLabel = [planNode?.title, step?.name].filter(Boolean).join(' / ') || receipt.nodeKey
      const label = attempt ? `${stepLabel} · 第 ${attempt.attemptNumber} 次尝试` : stepLabel
      const isCurrent = attempt
        ? attemptsForStep.some((item) => item.id === attempt.id)
        : attemptsForStep.some((item) => item.nodeKey === receipt.nodeKey) || receipt.nodeKey === viewingStep?.key
      const searchedQueries = receipts.flatMap((item) => item.searchedQueries ?? [])
      const readItems = [...new Map(receipts.flatMap((item) => item.readItems ?? [])
        .map((item) => [`${item.knowledgeItemId}:${item.version}`, item])).values()]
      const historicalItems = [...new Map(receipts.flatMap((item) => {
        const hasMcpActivity = (item.readItems?.length ?? 0) > 0 || (item.searchedQueries?.length ?? 0) > 0 || (item.flaggedItems?.length ?? 0) > 0
        return hasMcpActivity ? [] : (item.injectedItems ?? [])
      }).map((item) => [`${item.knowledgeItemId}:${item.version}`, item])).values()]
      const flaggedItems = [...new Map(receipts.flatMap((item) => item.flaggedItems ?? [])
        .map((item) => [`${item.knowledgeItemId}:${item.reason}:${item.source || ''}`, item])).values()]
      return { key, label, isCurrent, searchedQueries, readItems, historicalItems, flaggedItems }
    })
    const hasCurrentKnowledge = knowledgeGroups.some((group) => group.isCurrent)
    const visibleKnowledgeGroups = hasCurrentKnowledge && !showAllKnowledgeAttempts
      ? knowledgeGroups.filter((group) => group.isCurrent)
      : knowledgeGroups
    const knowledgeCount = visibleKnowledgeGroups.reduce((total, group) => total + group.readItems.length + group.historicalItems.length, 0)

    return (
      <>
        {ctxDrawerOpen && (
          <div
            className="ctx-drawer-backdrop"
            aria-hidden="true"
            onClick={() => setCtxDrawerOpen(false)}
          />
        )}
        <aside
          className={`exec-inspector ${ctxDrawerOpen ? 'drawer-open' : ''}`}
          aria-label="任务上下文"
        >
          <div className="insp-head">
            <div className="insp-tabs" role="tablist" aria-label="任务上下文内容">
              <button
                type="button"
                role="tab"
                aria-selected={inspTab === 'overview'}
                className={`insp-tab ${inspTab === 'overview' ? 'active' : ''}`}
                onClick={() => selectInspectorTab('overview')}
              >
                <span>概览</span>
                {rawACs.length > 0 && <span className="insp-tab-count">{rawACs.length}</span>}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={inspTab === 'spec'}
                className={`insp-tab ${inspTab === 'spec' ? 'active' : ''}`}
                onClick={() => selectInspectorTab('spec')}
              >
                <span>需求</span>
                <span className="insp-tab-count">v{task.agreementVersion}</span>
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={inspTab === 'workspace'}
                className={`insp-tab ${inspTab === 'workspace' ? 'active' : ''}`}
                onClick={() => selectInspectorTab('workspace')}
              >
                <span>工作区</span>
                {changedFileCount > 0 && <span className="insp-tab-count">{changedFileCount}</span>}
              </button>
            </div>
            <button
              type="button"
              className="icon-btn insp-close"
              title="收起任务上下文栏"
              aria-label="收起上下文"
              onClick={closeOrCollapseInspector}
            >
              <X size={14} />
            </button>
          </div>

          <div className="insp-scroll" key={inspTab}>
            {inspTab === 'overview' && (
              <>
                {showPlanNodeRail && activePlanNode && activeNodeMeta ? (
                  <section className="insp-card">
                    <div className="insp-card-head">
                      <span className="insp-card-kicker">当前工作包</span>
                      <span className={`pill ${activeNodeMeta.tone}`}>{activeNodeMeta.label}</span>
                    </div>
                    <div className="insp-pkg-title">{activePlanNode.title || activePlanNode.nodeKey}</div>
                    {activePlanNode.objective && (
                      <p className="insp-card-copy" title={activePlanNode.objective}>
                        {activePlanNode.objective}
                      </p>
                    )}
                    {(activePlanNode.repoKey ||
                      (activeNodeSop && activePlanNode.kind === 'sub_sop') ||
                      activeNodeNeeds.length > 0) && (
                      <div className="insp-fact-grid">
                        {activePlanNode.repoKey && (
                          <div className="insp-fact">
                            <span>目标仓库</span>
                            <code title={activePlanNode.repoKey}>{activePlanNode.repoKey}</code>
                          </div>
                        )}
                        {activeNodeSop && activePlanNode.kind === 'sub_sop' && (
                          <div className="insp-fact">
                            <span>执行 SOP</span>
                            <span title={activeNodeSop}>{activeNodeSop}</span>
                          </div>
                        )}
                        {activeNodeNeeds.length > 0 && (
                          <div className="insp-fact is-wide">
                            <span>依赖</span>
                            <span title={activeNodeNeeds.join('、')}>{activeNodeNeeds.join('、')}</span>
                          </div>
                        )}
                      </div>
                    )}
                  </section>
                ) : (
                  <section className="insp-card">
                    <div className="insp-card-head">
                      <span className="insp-card-kicker">当前阶段</span>
                      <span className={`pill ${viewingStageMeta.tone}`}>{viewingStageMeta.label}</span>
                    </div>
                    <div className="insp-pkg-title">{viewingStage?.name || progress.flowName}</div>
                    <p className="insp-card-copy">
                      当前流程按单节点顺序执行，右侧集中展示需求口径、验收标准与工作区状态。
                    </p>
                  </section>
                )}

                <section className="insp-group">
                  <div className="insp-group-head">
                    <span>验收标准</span>
                    <span className="insp-group-count tabular-nums">{rawACs.length}</span>
                  </div>
                  {rawACs.length === 0 ? (
                    <div className="insp-empty">尚未定义结构化 AC 条目</div>
                  ) : (
                    <>
                      <div className="insp-ac-list">
                        {visibleACs.map((ac) => {
                          const isFocusedAC = focusedACSet.has(ac.id)
                          return (
                            <div key={ac.id} className={`insp-ac-row ${isFocusedAC ? 'is-focused-ac' : ''}`}>
                              <code>{ac.id}</code>
                              <span>{ac.text}</span>
                              {!ac.confirmed && <em>未确认</em>}
                              {isFocusedAC && <em>本包</em>}
                            </div>
                          )
                        })}
                      </div>
                      {sortedACs.length > 6 && (
                        <button
                          type="button"
                          className="link-btn insp-more-link"
                          onClick={() => setShowAllACs((v) => !v)}
                        >
                          {showAllACs ? '收起部分' : `展开其余 ${sortedACs.length - 4} 条`}
                        </button>
                      )}
                    </>
                  )}
                </section>
              </>
            )}

            {inspTab === 'spec' && (
              <>
                <section className="insp-group">
                  <div className="insp-group-head">
                    <span>需求摘要 · 口径 v{task.agreementVersion}</span>
                  </div>
                  {(task.agreement.decisions?.length ?? 0) > 0 && (
                    <div className="insp-ac-list" style={{ marginBottom: 10 }}>
                      {task.agreement.decisions!.map((d, i) => (
                        <div key={`${d.questionId}-${i}`} className="insp-ac-row" title={d.prompt}>
                          <code>已拍板</code>
                          <span>{compactDecisionTopic(d.prompt)}：{d.answer}</span>
                        </div>
                      ))}
                    </div>
                  )}
                  {task.agreement.specMarkdown ? (
                    <div className="insp-spec-prose inline-draft-markdown">
                      <MarkdownRenderer content={task.agreement.specMarkdown} />
                    </div>
                  ) : (
                    <p className="insp-spec-prose">
                      {task.agreement.summary || task.businessSymptom || '暂无需求摘要'}
                    </p>
                  )}
                  <div className="insp-meta-line">创建于 {formatRelativeTime(task.createdAt)}</div>
                </section>

                <section className="insp-group">
                  <div className="insp-group-head">
                    <span>知识使用</span>
                    <span className="insp-group-count tabular-nums">{knowledgeCount}</span>
                  </div>
                  {knowledgeGroups.length > 1 && hasCurrentKnowledge && (
                    <div className="insp-meta-line">
                      <button type="button" className={`btn xs ${showAllKnowledgeAttempts ? 'ghost' : 'secondary'}`} aria-pressed={!showAllKnowledgeAttempts} onClick={() => setShowAllKnowledgeAttempts(false)}>当前步骤</button>
                      <button type="button" className={`btn xs ${showAllKnowledgeAttempts ? 'secondary' : 'ghost'}`} aria-pressed={showAllKnowledgeAttempts} onClick={() => setShowAllKnowledgeAttempts(true)}>全部尝试</button>
                    </div>
                  )}
                  {visibleKnowledgeGroups.length === 0 && <div className="insp-empty">本轮 Agent 未主动检索知识</div>}
                  {visibleKnowledgeGroups.map((group) => (
                    <div key={group.key}>
                      <div className="insp-meta-line">{group.label}</div>
                      {group.searchedQueries.length === 0 && <div className="insp-empty">本次尝试未主动检索知识</div>}
                      <div className="insp-kn-list">
                        {group.searchedQueries.map((query, index) => (
                          <div key={`${index}:${query.query}`} className="insp-kn-item">
                            <span>检索 · {query.query}</span>
                            <span className="muted-3">{query.hitCount} 条命中</span>
                          </div>
                        ))}
                        {group.readItems.map((item) => (
                          <div key={`${item.knowledgeItemId}:${item.version}`} className="insp-kn-item">
                            <span>展开 · {item.title}</span>
                            <span className="muted-3">v{item.version}</span>
                          </div>
                        ))}
                        {group.historicalItems.map((item) => (
                          <div key={`historical:${item.knowledgeItemId}:${item.version}`} className="insp-kn-item">
                            <span>历史注入 · {item.title}</span>
                            <span className="muted-3">v{item.version}</span>
                          </div>
                        ))}
                        {group.flaggedItems.map((item) => {
                          const knowledge = knowledgeItems.find((entry) => entry.id === item.knowledgeItemId)
                          const title = knowledge?.title || group.readItems.find((entry) => entry.knowledgeItemId === item.knowledgeItemId)?.title || item.knowledgeItemId
                          const reason = ({ outdated: '内容过期', conflict: '内容冲突', irrelevant: '内容不相关' } as Record<string, string>)[item.reason] || item.reason
                          const source = item.source === 'gate_feedback' ? 'Gate 提交' : 'MCP 标记'
                          const status = knowledge && ({ candidate: '待采纳', active: '生效中', needs_review: '待复核', deprecated: '已停用', rejected: '已拒绝' } as Record<string, string>)[knowledge.status]
                          return (
                            <div key={`${item.knowledgeItemId}:${item.reason}:${item.source || ''}`} className="insp-kn-item" title={item.detail}>
                              <span>反馈（{reason} · {source}）· {title}</span>
                              {status && <span className="muted-3">当前：{status}</span>}
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  ))}
                </section>
              </>
            )}

            {inspTab === 'workspace' && (
              <>
                <section className="insp-card">
                  <div className="insp-card-head">
                    <span className="insp-card-kicker">工作区状态</span>
                    <span className="pill">{changedFileCount} 个文件</span>
                  </div>
                  {snapshotStatus}
                  {workspaceState?.repoStates && workspaceState.repoStates.length > 1 ? (
                    <div className="insp-file-list">
                      {workspaceState.repoStates.map((rs) => (
                        <div key={rs.repoKey} className="insp-file-row">
                          <span>{rs.repoKey}</span>
                          <code title={`${rs.branch || 'HEAD'} · ${rs.currentSnapshotShort || '-'}`}>
                            {rs.branch || 'HEAD'} · {rs.currentSnapshotShort || '-'}
                          </code>
                        </div>
                      ))}
                    </div>
                  ) : (
                    <div className="insp-fact-grid">
                      <div className="insp-fact">
                        <span>模式</span>
                        <code>
                          {run.workspaceMode === 'new_worktree'
                            ? '新建 worktree'
                            : run.workspaceMode === 'existing_worktree'
                              ? '已有 worktree'
                              : run.workspaceMode === 'local'
                                ? '项目目录'
                                : run.worktreeBranch?.startsWith('ap/')
                                  ? '独立 worktree'
                                  : '项目目录'}
                        </code>
                      </div>
                      <div className="insp-fact">
                        <span>分支</span>
                        <code>
                          {run.worktreeBranch ||
                            workspaceState?.branch ||
                            (workspaceState && !workspaceState.isGitRepo ? '按需创建' : 'HEAD')}
                        </code>
                      </div>
                      <div className="insp-fact">
                        <span>基线</span>
                        <code>{(run.baseCommit || '-').slice(0, 10)}</code>
                      </div>
                      <div className="insp-fact">
                        <span>快照</span>
                        <code>{workspaceState?.currentSnapshotShort || '-'}</code>
                      </div>
                      {run.workspacePath && (
                        <div className="insp-fact">
                          <span>目录</span>
                          <code title={run.workspacePath}>{shortWorkspaceLabel}</code>
                        </div>
                      )}
                    </div>
                  )}
                  {run.workspacePath && (
                    <div className="insp-ws-actions">
                      <button
                        type="button"
                        className="btn secondary xs"
                        onClick={() => void handleCopyPath(run.workspacePath)}
                        title={run.workspacePath}
                      >
                        {copiedPath ? <Check size={11} /> : <Copy size={11} />}
                        <span>{copiedPath ? '已复制路径' : '复制路径'}</span>
                      </button>
                      {isLocalClient && (
                        <button
                          type="button"
                          className="btn secondary xs"
                          disabled={openingWorkspace}
                          onClick={() => void handleOpenWorkspaceWith(preferredOpenTool)}
                        >
                          <ExternalLink size={11} />
                          <span>
                            在 {LOCAL_OPEN_TOOLS.find((t) => t.id === preferredOpenTool)?.label ?? 'VS Code'} 打开
                          </span>
                        </button>
                      )}
                    </div>
                  )}
                  <button
                    type="button"
                    className="link-btn insp-diff-link"
                    onClick={() => {
                      setCtxDrawerOpen(false)
                      setActiveTab('diff')
                    }}
                  >
                    <FileDiff size={12} />
                    <span>查看代码变更 ({changedFileCount}) →</span>
                  </button>
                </section>

                <section className="insp-group">
                  <div className="insp-group-head">
                    <span>执行口径</span>
                  </div>
                  <div className="insp-fact-grid">
                    <div className="insp-fact">
                      <span>流程</span>
                      <span title={progress.flowName}>{progress.flowName}</span>
                    </div>
                    <div className="insp-fact">
                      <span>阶段</span>
                      <span>{viewingStage?.name || '-'}</span>
                    </div>
                  </div>
                </section>
              </>
            )}
          </div>
        </aside>
      </>
    )
  }

  const reworkAvailable = Boolean(
    !isRunning &&
      !isTakeover &&
      task.status !== 'accepted' &&
      viewingStage?.activationId &&
      !isAlignmentStage &&
      viewingStage.key !== 'accept',
  )

  const workspaceShellStyle = {
    '--exec-inspector-width': `${inspectorWidth}px`,
  } as CSSProperties
  const execSplitStateClass = `${ctxCollapsed ? 'inspector-collapsed' : ''} ${inspectorResizing ? 'is-resizing' : ''}`

  return (
    <div className="run-workbench-shell" style={workspaceShellStyle}>
      {/* Compact 2-Row Precision Sticky Header */}
      <header className="run-header">
        <div className="run-header-top">
          <div className="run-header-title-group">
            <button type="button" className="btn ghost sm ws-back-btn" onClick={onBackToHub} title="返回任务总览">
              <ArrowLeft size={14} />
              <span>任务</span>
            </button>
            <span className="header-divider" />
            <h1 className="workspace-title" title={task.title}>
              {task.title}
            </h1>
            <span className={`pill ws-status-pill ${headerStatus.tone}`}>
              <span className={`status-dot inline ${headerStatus.tone}`} />
              <span>{headerStatus.label}</span>
            </span>
          </div>

          <div className="workspace-actions">
            <AssignmentPopover open={assignmentOpen} setOpen={setAssignmentOpen} task={task} users={users}
              events={assignmentEvents} onAssigned={onAssigned} />
            <span className="sr-only" role="status">
              {copyAnnouncement}
            </span>
            {canTakeover && (
              <button
                type="button"
                className="btn secondary sm"
                disabled={takingOver}
                onClick={() => void handleTakeoverClick()}
                title="暂停或锁定当前工作区，由人工在本地编辑器修改后交还重审"
              >
                <Hand size={12} />
                <span>{takingOver ? '接手中…' : '我来接手'}</span>
              </button>
            )}
            {canStopRun && (
              <button
                type="button"
                className="btn danger sm"
                disabled={stopping}
                onClick={async () => {
                  if (stopping) return
                  setStopping(true)
                  try {
                    await onStopRun()
                  } finally {
                    setStopping(false)
                  }
                }}
              >
                <Square size={11} />
                <span>{stopping ? '停止中…' : '停止'}</span>
              </button>
            )}

            <div className="ws-more-wrap" ref={moreMenuRef}>
              <button
                type="button"
                className={`icon-btn ws-more-btn ${moreMenuOpen ? 'active' : ''}`}
                aria-label="更多操作"
                aria-haspopup="menu"
                aria-expanded={moreMenuOpen}
                title="更多操作（流程 SOP、链接、目录、历史与重开轮次）"
                onClick={() => setMoreMenuOpen((v) => !v)}
              >
                <MoreHorizontal size={15} />
              </button>

              {moreMenuOpen && (
                <div className="ws-more-menu" role="menu" aria-label="任务更多操作">
                  {progress.flowName && (
                    <button
                      type="button"
                      role="menuitem"
                      className="ws-more-item"
                      onClick={() => {
                        setMoreMenuOpen(false)
                        onInspectStageSOP(progress.flowId, viewingStage?.key)
                      }}
                    >
                      <Workflow size={13} />
                      <span>查看研发流程 SOP</span>
                      <span className="ws-more-sub">{progress.flowName}</span>
                    </button>
                  )}
                  {sourceChatId && onOpenSourceChat && (
                    <button
                      type="button"
                      role="menuitem"
                      className="ws-more-item"
                      onClick={() => {
                        setMoreMenuOpen(false)
                        onOpenSourceChat(sourceChatId)
                      }}
                    >
                      <MessageSquare size={13} />
                      <span>返回来源会话</span>
                    </button>
                  )}
                  <button
                    type="button"
                    role="menuitem"
                    className="ws-more-item"
                    onClick={() => {
                      setMoreMenuOpen(false)
                      void copyTaskLink()
                    }}
                  >
                    {copyLinkState === 'copied' ? (
                      <Check size={13} />
                    ) : copyLinkState === 'failed' ? (
                      <AlertCircle size={13} />
                    ) : (
                      <Link2 size={13} />
                    )}
                    <span>{copyLinkLabel}</span>
                  </button>
                  {run.workspacePath && (
                    <button
                      type="button"
                      role="menuitem"
                      className="ws-more-item"
                      title={run.workspacePath}
                      onClick={() => {
                        setMoreMenuOpen(false)
                        void handleCopyPath()
                        onNotify?.(`已复制工作目录：${run.workspacePath}`)
                      }}
                    >
                      {copiedPath ? <Check size={13} /> : <Copy size={13} />}
                      <span>复制工作目录</span>
                      <span className="ws-more-sub mono">{shortWorkspaceLabel}</span>
                    </button>
                  )}
                  {attempts.length > 0 && (
                    <button
                      type="button"
                      role="menuitem"
                      className="ws-more-item"
                      onClick={() => {
                        setMoreMenuOpen(false)
                        setHistoryOpen(true)
                        onOpenHistory?.()
                      }}
                    >
                      <History size={13} />
                      <span>执行历史</span>
                      <span className="ws-more-sub tabular-nums">{attempts.length}</span>
                    </button>
                  )}
                  {reworkAvailable && viewingStage && (
                    <>
                      <div className="ws-more-divider" role="separator" />
                      <button
                        type="button"
                        role="menuitem"
                        className="ws-more-item"
                        onClick={() => {
                          setMoreMenuOpen(false)
                          setReworkOpen(true)
                        }}
                      >
                        <RotateCcw size={13} />
                        <span>重新进入「{viewingStage.name}」…</span>
                      </button>
                    </>
                  )}
                </div>
              )}
            </div>
          </div>
        </div>

        {/* Row 2: L1 Macro Stage Bar (left) + Live Return + 3 View Tabs + Context Toggle (right) */}
        <div className="run-header-bar">
          <StageBar
            progress={progress}
            taskStatus={task.status}
            hasReceipt={Boolean(latestReceipt)}
            isRunRunning={isRunning}
            viewingStageKey={viewingStage?.key ?? activeStageKey}
            onSelectStage={handleSelectStageChip}
            onSelectDistill={handleSelectDistill}
          />

          <div className="run-header-bar-right">
            {isViewingOther && activeTab === 'flow' && !isFlushAlignmentBody && (
              <button
                type="button"
                className="btn secondary xs ws-return-live-btn"
                onClick={handleReturnToCurrent}
              >
                <span className="status-dot inline running" />
                <span>回到当前</span>
              </button>
            )}

            <div className="run-view-tabs" role="tablist">
              <button
                type="button"
                role="tab"
                aria-selected={activeTab === 'flow'}
                className={`run-view-tab ${activeTab === 'flow' ? 'active' : ''}`}
                onClick={() => setActiveTab('flow')}
              >
                <Terminal size={13} />
                <span>执行与对齐</span>
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={activeTab === 'diff'}
                className={`run-view-tab ${activeTab === 'diff' ? 'active' : ''}`}
                onClick={() => setActiveTab('diff')}
              >
                <FileDiff size={13} />
                <span>代码变更</span>
                {changedFileCount > 0 && <span className="count-pill tabular-nums">{changedFileCount}</span>}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={activeTab === 'verify'}
                className={`run-view-tab ${activeTab === 'verify' ? 'active' : ''}`}
                onClick={() => setActiveTab('verify')}
              >
                <ShieldCheck size={13} />
                <span>交付验收</span>
              </button>
            </div>

            {isExecBody && (
              <button
                type="button"
                className={`icon-btn ws-ctx-toggle ${!ctxCollapsed ? 'active' : ''}`}
                aria-pressed={!ctxCollapsed}
                aria-label={ctxCollapsed ? '展开任务上下文栏' : '收起任务上下文栏'}
                title={ctxCollapsed ? '展开任务上下文栏' : '收起任务上下文栏'}
                onClick={toggleContextAside}
              >
                <PanelRight size={14} />
              </button>
            )}
          </div>
        </div>
      </header>

      {/* Main Full-Width Body */}
      <div
        className={`run-body ${isFlushAlignmentBody || isExecBody ? 'run-body-flush' : ''} ${
          isExecBody ? 'is-exec' : ''
        }`}
      >
        {isWorkspaceQueued && workspaceWait && (
          <div className="workspace-queue-banner" role="status" aria-live="polite" aria-label="本地目录排队等待">
            <div className="workspace-queue-row">
              <span className="workspace-queue-badge">
                <Clock size={12} />
                <span className="tabular-nums">目录排队中 · 第 {workspaceWait.position} 位</span>
              </span>
              <span className="workspace-queue-desc">
                目录 <code className="workspace-queue-path" title={workspaceWait.workspacePath}>{workspaceWait.workspacePath.split('/').slice(-2).join('/') || workspaceWait.workspacePath}</code> 正被
                {workspaceWait.holderTaskId && onOpenTask ? (
                  <button
                    type="button"
                    className="workspace-queue-holder-link"
                    onClick={() => onOpenTask(workspaceWait.holderTaskId!)}
                    title={`点击查看占用中的任务：${workspaceWait.holderTaskTitle || workspaceWait.holderTaskId}`}
                  >
                    「{workspaceWait.holderTaskTitle || workspaceWait.holderTaskId}」
                  </button>
                ) : (
                  <strong>「{workspaceWait.holderTaskTitle || workspaceWait.holderRunId.slice(0, 8)}」</strong>
                )}
                占用，释放后将自动开始执行
              </span>

              <div className="workspace-queue-spacer" />

              <div className="workspace-queue-actions">
                <button
                  type="button"
                  className="btn ghost xs"
                  disabled={stopping || switchingToWorktree}
                  onClick={async () => {
                    if (stopping) return
                    setStopping(true)
                    try {
                      await onStopRun()
                    } finally {
                      setStopping(false)
                    }
                  }}
                >
                  <Square size={11} />
                  <span>{stopping ? '取消中…' : '取消等待'}</span>
                </button>
                {onSwitchQueuedToWorktree && (
                  <button
                    type="button"
                    className="btn primary xs"
                    disabled={switchingToWorktree || stopping}
                    onClick={async () => {
                      if (switchingToWorktree) return
                      setSwitchingToWorktree(true)
                      try {
                        await onSwitchQueuedToWorktree()
                      } finally {
                        setSwitchingToWorktree(false)
                      }
                    }}
                    title="退出当前目录排队，立即新建独立 Git worktree 并行执行"
                  >
                    <GitBranch size={12} />
                    <span>{switchingToWorktree ? '切换中…' : '改用新建 worktree 立即并行'}</span>
                  </button>
                )}
              </div>
            </div>
          </div>
        )}
        {isTakeover && (
          <div className="takeover-banner" role="region" aria-label="人工接手控制条">
            <div className="takeover-banner-row">
              <span className="takeover-banner-badge">
                <span className="takeover-banner-dot" />
                <span>人工接手中</span>
              </span>
              {run.workspacePath && (
                <button
                  type="button"
                  className="takeover-banner-path"
                  onClick={() => void handleCopyPath(run.workspacePath)}
                  title={`点击复制工作区路径：${run.workspacePath}`}
                >
                  {copiedPath ? <Check size={11} /> : <Copy size={11} />}
                  <span>{copiedPath ? '已复制路径' : shortWorkspaceLabel}</span>
                </button>
              )}
              {isLocalClient && hasWorkspaceDir && (
                <div className="open-tool-menu-wrap">
                  <button
                    type="button"
                    className="btn secondary xs"
                    disabled={openingWorkspace}
                    onClick={() => void handleOpenWorkspaceWith(preferredOpenTool)}
                  >
                    <ExternalLink size={11} />
                    <span>
                      打开于 {LOCAL_OPEN_TOOLS.find((t) => t.id === preferredOpenTool)?.label ?? 'VS Code'}
                    </span>
                  </button>
                  <button
                    type="button"
                    className="btn secondary xs"
                    aria-label="切换本地打开工具"
                    style={{ marginLeft: 2, padding: '0 5px' }}
                    onClick={() => setOpenToolMenuOpen((v) => !v)}
                  >
                    <ChevronDown size={11} />
                  </button>
                  {openToolMenuOpen && (
                    <div className="open-tool-dropdown">
                      {LOCAL_OPEN_TOOLS.map((tool) => (
                        <button
                          key={tool.id}
                          type="button"
                          className={`open-tool-option ${preferredOpenTool === tool.id ? 'active' : ''}`}
                          onClick={() => void handleOpenWorkspaceWith(tool.id)}
                        >
                          <span>{tool.label}</span>
                          {preferredOpenTool === tool.id && <Check size={11} />}
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}
              {isLocalClient && (
                <button
                  type="button"
                  className="btn secondary xs"
                  disabled={mcpCopying}
                  onClick={() => void handleCopyContextMCP()}
                  title="复制只读 Context MCP 配置到外部工具（Claude Code / Codex / Cursor），包含 8 小时可撤销凭证"
                >
                  {mcpCopiedMask ? <Check size={11} /> : <Terminal size={11} />}
                  <span>{mcpCopying ? '签发中…' : mcpCopiedMask ? `已复制 (${mcpCopiedMask})` : '复制 MCP'}</span>
                </button>
              )}
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setActiveTab('diff')}
                title="查看本地代码变更"
              >
                <FileDiff size={11} />
                <span className="tabular-nums">变更 {changedFileCount} 文件</span>
              </button>

              <div className="takeover-banner-spacer" />

              <div className="takeover-banner-actions">
                <button
                  type="button"
                  className="btn ghost xs"
                  aria-expanded={handbackExpanded}
                  onClick={() => setHandbackExpanded((v) => !v)}
                >
                  {handbackExpanded ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
                  <span>附言 / 让 AI 继续</span>
                </button>
                <button
                  type="button"
                  className="btn primary xs"
                  disabled={handingBack}
                  onClick={() => void handleHandbackSubmit('resubmit')}
                >
                  <ShieldCheck size={12} />
                  <span>{handingBack ? '交还中…' : '交还并重审'}</span>
                </button>
              </div>
            </div>

            {handbackExpanded && (
              <div className="takeover-subrow">
                <input
                  className="field-input"
                  value={handbackNote}
                  onChange={(e) => setHandbackNote(e.target.value)}
                  placeholder="可选：说明你的手动修改点，或给 AI 继续编码的补充要求…"
                />
                {implementPlanNodes.length > 1 && (
                  <select
                    className="field-select"
                    value={handbackPlanNodeKey}
                    onChange={(e) => setHandbackPlanNodeKey(e.target.value)}
                    aria-label="选择交还目标工作包"
                  >
                    <option value="">（重审自动按改动的仓库识别）</option>
                    {implementPlanNodes.map((pn) => (
                      <option key={pn.nodeKey} value={pn.nodeKey}>
                        工作包：{pn.title || pn.nodeKey}
                        {pn.repoKey ? ` (${pn.repoKey})` : ''}
                      </option>
                    ))}
                  </select>
                )}
                <button
                  type="button"
                  className="btn secondary xs"
                  disabled={handingBack}
                  onClick={() => void handleHandbackSubmit('continue_agent')}
                >
                  <Play size={11} />
                  <span>{handingBack ? '提交中…' : '交还让 AI 继续'}</span>
                </button>
              </div>
            )}
          </div>
        )}

        {/* Multi-step inline strip for clarify/plan when extra SOP steps exist */}
        {activeTab === 'flow' && isAlignmentStage && viewingStage && viewingStage.steps.length > 1 && (
          <div className="align-step-strip">
            <div className="align-step-strip-left">
              <span className="muted" style={{ fontSize: 11.5 }}>{viewingStage.name}</span>
              {viewingStage.steps.map((st, idx) => {
                const isSel = st.key === viewingStep?.key
                const isFailed = !st.stale && (st.status === 'failed' || st.status === 'blocked')
                const isDone = !st.stale && st.status === 'succeeded'
                return (
                  <span key={st.key} className="align-step-strip-item">
                    {idx > 0 && <span className="stage-sep">→</span>}
                    <button
                      type="button"
                      className={`align-step-chip ${isSel ? 'selected' : ''} ${isFailed ? 'failed' : isDone ? 'done' : ''}`}
                      onClick={() => handleSelectStep(viewingStage.key, st.key)}
                    >
                      <span>{st.name}</span>
                      {st.status === 'running' && <span className="status-dot inline running" />}
                      {isDone && <Check size={11} />}
                      {isFailed && <AlertCircle size={11} />}
                    </button>
                  </span>
                )
              })}
            </div>
            {showAlignmentChat && isViewingOther && (
              <div className="align-step-strip-right">
                <button type="button" className="btn secondary xs" onClick={handleReturnToCurrent}>
                  <span className="status-dot inline running" />
                  <span>回到当前进度</span>
                </button>
              </div>
            )}
          </div>
        )}

        {isViewingOther && isFlushAlignmentBody && viewingStage && viewingStage.steps.length <= 1 && (
          <div className="history-banner history-banner-flush">
            <div>
              <strong>正在回看 · {viewingStage.name}（只读）</strong>
              <span className="muted" style={{ marginLeft: 8 }}>
                当前停留在「{activeStageObj?.name ?? activeStageKey}」
              </span>
            </div>
            <button type="button" className="btn primary sm" onClick={handleReturnToCurrent}>
              回到当前进度
            </button>
          </div>
        )}

        {/* ==================== TAB 1: 执行与对齐 ==================== */}
        {isZeroAttemptPreStart && viewingStage && (
          <div className="prestart-wrap">
            {viewingStage.key === 'plan' ? (() => {
              const effectivePlanRepo = (run.workspacePath || project?.repoPath || '').trim()
              const isMultiRepoRoot =
                (project?.repos?.length ?? 0) > 1 &&
                effectivePlanRepo !== '' &&
                effectivePlanRepo === (project?.repoPath ?? '').trim()
              const frozenSpec =
                task.agreement?.specMarkdown?.trim() ||
                task.agreement?.summary?.trim() ||
                task.businessSymptom?.trim() ||
                ''
              const frozenACs = task.agreement?.acs ?? []
              const frozenDecisions = task.agreement?.decisions ?? []
              const decisionMapping = mapDecisionsToACs(frozenACs, frozenDecisions)
              const confirmedACTotal = frozenACs.filter((ac) => ac.confirmed).length
              const unconfirmedACTotal = frozenACs.length - confirmedACTotal
              const acHeading =
                unconfirmedACTotal === 0
                  ? `已确认验收场景（${frozenACs.length} 条）`
                  : confirmedACTotal === 0
                    ? `验收场景（0/${frozenACs.length} 条已确认 · 均待确认）`
                    : `验收场景（已确认 ${confirmedACTotal}/${frozenACs.length} 条 · ${unconfirmedACTotal} 条未确认）`
              const renderDecisionChip = (d: (typeof frozenDecisions extends never ? never : ReturnType<typeof mapDecisionsToACs>['unmatched'][number]), key: string) => (
                <div
                  key={key}
                  className={`handoff-decision-row is-${d.bucket}`}
                  title={d.record.prompt}
                >
                  <span className={`handoff-decision-chip is-${d.bucket}`}>{d.badgeLabel}</span>
                  <span>
                    {d.bucket === 'decided' ? d.record.answer : `${d.topic}：${d.record.answer}`}
                  </span>
                </div>
              )
              return (
                <section className="surface-card prestart-card">
                  {task.agreementVersion > 0 && (
                    <div className="handoff-link-banner">
                      <div className="handoff-owner-copy">
                        <strong>{currentOwner ? `已派发给 ${currentOwner.displayName}` : '待指派技术负责人'}</strong>
                        {task.handoffNote && <p>{task.handoffNote}</p>}
                        {copyLinkState === 'failed' && <code className="mono handoff-link-url">{buildTaskUrl(task.id)}</code>}
                      </div>
                      <div className="collab-actions">
                      <button type="button" className="btn ghost sm" onClick={() => setAssignmentOpen(true)}>改派</button>
                      <button type="button" className="btn secondary sm" onClick={() => void copyTaskLink()}>
                        {copyLinkState === 'copied' ? <Check size={13} /> : <Link2 size={13} />}
                        <span>{copyLinkState === 'copied' ? '已复制' : copyLinkState === 'failed' ? '复制失败' : '复制直达链接'}</span>
                      </button>
                      </div>
                    </div>
                  )}
                  <div className="prestart-eyebrow">
                    {task.agreementVersion > 0
                      ? `需求已定稿（口径 v${task.agreementVersion}）· 待技术负责人接手`
                      : `准备启动 · ${viewingStage.name}`}
                  </div>
                  <h2 className="prestart-title">{task.title}</h2>

                  {frozenSpec && (
                    <div className="prestart-spec-wrap" style={{ marginTop: 8 }}>
                      <div className="prestart-spec-preview">
                        <MarkdownRenderer content={frozenSpec} />
                      </div>
                    </div>
                  )}

                  {frozenDecisions.length > 0 && (
                    <div className="handoff-decision-summary">
                      <span>产品拍板</span>
                      {decisionMapping.summary.decided > 0 && (
                        <span className="handoff-decision-chip is-decided">已定 {decisionMapping.summary.decided}</span>
                      )}
                      {decisionMapping.summary.devToDecide > 0 && (
                        <span className="handoff-decision-chip is-dev_to_decide">
                          交由方案定夺 {decisionMapping.summary.devToDecide}
                        </span>
                      )}
                      {decisionMapping.summary.missing > 0 && (
                        <span className="handoff-decision-chip is-missing">待补充 {decisionMapping.summary.missing}</span>
                      )}
                    </div>
                  )}

                  {frozenACs.length > 0 && (
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 10 }}>
                      <div className="muted" style={{ fontSize: 12, fontWeight: 500 }}>
                        {acHeading}
                      </div>
                      {frozenACs.map((ac) => {
                        const rec = decisionMapping.reconciledByAcId[ac.id]
                        const linked = decisionMapping.byAcId[ac.id] ?? []
                        return (
                          <div
                            key={ac.id}
                            className={`context-ac-row handoff-ac-item ${!ac.confirmed ? 'is-unconfirmed-ac' : ''}`}
                          >
                            <code style={{ fontSize: 11, color: 'var(--accent)' }}>{ac.id}</code>
                            <div style={{ flex: 1, minWidth: 0 }}>
                              <span style={{ fontSize: 12.5 }}>{rec?.text ?? ac.text}</span>
                              {unconfirmedACTotal > 0 && (
                                <span className={`tag ${ac.confirmed ? 'ok' : 'warn'}`} style={{ marginLeft: 6 }}>
                                  {ac.confirmed ? '已确认' : '未确认'}
                                </span>
                              )}
                              {rec?.superseded && (
                                <span className="tag" style={{ marginLeft: 6 }} title={`已移出旧备选：${rec.superseded}`}>
                                  已按拍板收口
                                </span>
                              )}
                              {linked.length > 0 && (
                                <div className="handoff-ac-decisions">
                                  {linked.map((d, i) => renderDecisionChip(d, `${ac.id}-${i}`))}
                                </div>
                              )}
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  )}

                  {decisionMapping.unmatched.length > 0 && (
                    <div className="handoff-unmatched-decisions">
                      <div className="muted" style={{ fontSize: 12, fontWeight: 500 }}>
                        其他已拍板与待定边界（{decisionMapping.unmatched.length} 项）
                      </div>
                      {decisionMapping.unmatched.map((d, i) => renderDecisionChip(d, `u-${i}`))}
                    </div>
                  )}

                  {effectivePlanRepo ? (
                    <div className="muted-3" style={{ fontSize: 12, marginTop: 12, display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                      <FolderGit2 size={13} />
                      <span>工作目录：<code className="mono">{effectivePlanRepo}</code></span>
                      {isMultiRepoRoot && (
                        <span className="tag">跨仓只读扫描 · 开发时按需建 Worktree</span>
                      )}
                    </div>
                  ) : (
                    <div className="bind-repo-box" style={{ marginTop: 12 }}>
                      <label className="field-label" style={{ marginTop: 0 }}>
                        当前项目尚未绑定代码仓库，请填写本地仓库或工作区根目录后再发起技术方案
                      </label>
                      <div style={{ display: 'flex', gap: 8 }}>
                        <input
                          className="field-input"
                          value={planBindRepoInput}
                          onChange={(e) => setPlanBindRepoInput(e.target.value)}
                          placeholder="/Users/.../your-repo-or-workspace"
                        />
                        <button
                          type="button"
                          className="btn primary sm"
                          disabled={!planBindRepoInput.trim() || planBindingRepo || advancing}
                          onClick={async () => {
                            if (!planBindRepoInput.trim() || planBindingRepo) return
                            setPlanBindingRepo(true)
                            try {
                              await onBindProjectRepo(planBindRepoInput.trim())
                              await handleAdvanceClick({ promptOverride: planKickoffNote.trim() || undefined })
                              setPlanKickoffNote('')
                            } finally {
                              setPlanBindingRepo(false)
                            }
                          }}
                        >
                          <FolderGit2 size={13} />
                          <span>{planBindingRepo || advancing ? '绑定并启动中…' : '绑定仓库并启动「技术方案」'}</span>
                        </button>
                      </div>
                    </div>
                  )}

                  <div className="field-group" style={{ marginTop: 12 }}>
                    <label className="field-label" style={{ fontSize: 12 }}>
                      技术负责人补充说明 / 架构约束（可选）
                    </label>
                    <textarea
                      className="field-textarea"
                      rows={2}
                      value={planKickoffNote}
                      onChange={(e) => setPlanKickoffNote(e.target.value)}
                      placeholder="例如：优先复用 reportHub-base 现有分页工具、限制变更范围或指定重点排查仓库…"
                    />
                  </div>

                  <div className="prestart-actions" style={{ justifyContent: 'space-between', flexWrap: 'wrap' }}>
                    <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={() => handleSelectStageChip('clarify')}
                      >
                        <span>回看需求澄清</span>
                      </button>
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={isRunning || advancing}
                        onClick={() => setPlanReturnOpen((v) => !v)}
                      >
                        <RotateCcw size={12} />
                        <span>退回补充需求</span>
                      </button>
                    </div>
                    {effectivePlanRepo && (
                      <button
                        type="button"
                        className="btn primary"
                        disabled={advancing || isRunning}
                        onClick={async () => {
                          await handleAdvanceClick({ promptOverride: planKickoffNote.trim() || undefined })
                          setPlanKickoffNote('')
                        }}
                      >
                        <Play size={14} />
                        <span>{advancing ? '正在启动「技术方案」…' : '接手并启动「技术方案」'}</span>
                      </button>
                    )}
                  </div>

                  {planReturnOpen && (
                    <div className="rework-inline-bar" style={{ marginTop: 12 }}>
                      <input
                        className="field-input"
                        value={planReturnReason}
                        onChange={(e) => setPlanReturnReason(e.target.value)}
                        placeholder="写明需要产品方补充确认的业务问题…"
                      />
                      <button
                        type="button"
                        className="btn secondary sm"
                        onClick={() => {
                          setPlanReturnOpen(false)
                          setPlanReturnReason('')
                        }}
                      >
                        取消
                      </button>
                      <button
                        type="button"
                        className="btn danger sm"
                        disabled={!planReturnReason.trim() || planReturning || isRunning}
                        onClick={async () => {
                          if (!planReturnReason.trim()) return
                          setPlanReturning(true)
                          try {
                            await onReworkStage({ stageKey: 'clarify', reason: planReturnReason.trim() })
                            setPlanReturnOpen(false)
                            setPlanReturnReason('')
                            setSelection(null)
                          } finally {
                            setPlanReturning(false)
                          }
                        }}
                      >
                        {planReturning ? '退回中…' : '确认退回澄清'}
                      </button>
                    </div>
                  )}
                </section>
              )
            })() : (
              <section className="surface-card prestart-card">
                <div className="prestart-eyebrow">准备启动 · {viewingStage.name}</div>
                <h2 className="prestart-title">{task.title}</h2>
                {task.businessSymptom && (
                  <p className="prestart-symptom">{task.businessSymptom}</p>
                )}

                <div className="prestart-flow-summary">
                  <span>
                    共 {progress.stages.length} 个阶段（{progress.stages.map((st) => st.name).join(' → ')}）
                  </span>
                  {progress.distillAfterAccept && <span className="tag">验收后沉淀</span>}
                </div>

                {task.agreement?.specMarkdown && (
                  <div className="prestart-spec-wrap">
                    <button
                      type="button"
                      className="link-btn"
                      style={{ fontSize: 12.5 }}
                      onClick={() => setPreStartSpecOpen((v) => !v)}
                    >
                      {preStartSpecOpen ? '收起需求原文' : '展开查看完整需求原文'}
                    </button>
                    {preStartSpecOpen && (
                      <div className="prestart-spec-preview">
                        <MarkdownRenderer content={task.agreement.specMarkdown} />
                      </div>
                    )}
                  </div>
                )}

                {run.workspacePath && (
                  <div className="muted-3" style={{ fontSize: 12 }}>
                    工作目录：<code className="mono">{run.workspacePath}</code>
                  </div>
                )}

                <div className="prestart-actions">
                  <button
                    type="button"
                    className="btn primary"
                    disabled={advancing}
                    onClick={() => void handleAdvanceClick()}
                  >
                    <Play size={14} />
                    <span>{advancing ? `正在启动「${viewingStage.name}」…` : `启动「${viewingStage.name}」`}</span>
                  </button>
                </div>
              </section>
            )}
          </div>
        )}

        {!isZeroAttemptPreStart && activeTab === 'flow' && viewingStage?.status === 'skipped' && (
          <div className="skipped-stage-wrap">
            <section className="surface-card skipped-stage-card">
              <div className="skipped-stage-head">
                <div>
                  <div className="skipped-stage-title">
                    「{viewingStage.name}」在本任务中已跳过
                  </div>
                  <div className="muted" style={{ fontSize: 12.5, marginTop: 4 }}>
                    当前主线阶段为「{activeStageObj?.name ?? activeStageKey}」。如需求发生变化，可补跑本阶段。
                  </div>
                </div>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  {isViewingOther && (
                    <button type="button" className="btn secondary sm" onClick={handleReturnToCurrent}>
                      回到当前进度
                    </button>
                  )}
                  {!isRunning && task.status !== 'accepted' && (
                    <button
                      type="button"
                      className="btn primary sm"
                      onClick={() => setReenterOpen((v) => !v)}
                    >
                      <RotateCcw size={13} />
                      <span>重新进入此阶段</span>
                    </button>
                  )}
                </div>
              </div>

              {reenterOpen && !isRunning && task.status !== 'accepted' && (
                <div className="rework-inline-bar" style={{ marginTop: 14 }}>
                  <input
                    className="field-input"
                    value={reenterReason}
                    onChange={(e) => setReenterReason(e.target.value)}
                    placeholder={`说明重新进入「${viewingStage.name}」的原因（将把下游已产出的轮次标为过期）…`}
                  />
                  <button
                    type="button"
                    className="btn ghost sm"
                    onClick={() => {
                      setReenterOpen(false)
                      setReenterReason('')
                    }}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="btn primary sm"
                    disabled={!reenterReason.trim() || reentering}
                    onClick={async () => {
                      setReentering(true)
                      try {
                        await onReworkStage({
                          stageKey: viewingStage.key,
                          reason: reenterReason.trim(),
                        })
                        setReenterOpen(false)
                        setReenterReason('')
                        setSelection(null)
                      } finally {
                        setReentering(false)
                      }
                    }}
                  >
                    {reentering ? '开启中…' : '确认重新进入'}
                  </button>
                </div>
              )}
            </section>
          </div>
        )}

        {!isZeroAttemptPreStart &&
          activeTab === 'flow' &&
          viewingStage?.status !== 'skipped' &&
          isAlignmentStage &&
          showAlignmentChat && (
            <>
              <AlignmentStageView
                key={viewingStage!.key}
                users={users}
                stage={viewingStage!.key as 'clarify' | 'plan'}
                stageName={viewingStage!.name}
                clarifySkipped={
                  progress.stages.find((s) => s.key === 'clarify')?.status === 'skipped' ||
                  !progress.stages.some((s) => s.key === 'clarify')
                }
                task={task}
                run={run}
                project={project}
                implementTemplates={implementTemplates}
                pendingGate={pendingGate}
                attempts={attempts}
                liveEvents={liveEvents}
                onNotify={onNotify}
                elapsedSec={effectiveElapsedSec}
                isRunning={isRunning}
                readOnly={isViewingHistoryStage}
                nextStage={
                  nextStageAfterViewing
                    ? { key: nextStageAfterViewing.key, name: nextStageAfterViewing.name }
                    : undefined
                }
                hasClarifyStage={progress.stages.some((s) => s.key === 'clarify')}
                onReturnToClarify={
                  viewingStage?.key === 'plan' && !isViewingHistoryStage && task.status !== 'accepted'
                    ? (reason) => onReworkStage({ stageKey: 'clarify', reason })
                    : undefined
                }
                onSendReply={onReplyStage}
                onConfirmDraft={onConfirmStage}
                onRegenerate={() =>
                  handleRetryStageStep({
                    stageKey: viewingStage!.key,
                    stepKey: primaryAlignmentStep?.key || viewingStage!.key,
                    stepName: primaryAlignmentStep?.name || viewingStage!.name,
                    cascade: false,
                  })
                }
                onCopyTaskLink={() => void copyTaskLink()}
                copyLinkState={copyLinkState}
                onAdvanceToPlan={(expectedAttemptId) => handleAdvanceClick({ expectedAttemptId })}
                onBindProjectRepo={onBindProjectRepo}
                onOpenRetry={(nodeKey) => onOpenRetry(nodeKey as StageKey)}
                reviewStatus={alignmentReviewStatus}
                onInspectExtraStep={(stepKey) => handleSelectStep(viewingStage!.key, stepKey)}
              />
            </>
          )}

        {!isZeroAttemptPreStart &&
          activeTab === 'flow' &&
          viewingStage?.status !== 'skipped' &&
          isAlignmentStage &&
          !showAlignmentChat &&
          viewingStage &&
          viewingStep && (
            <div className="exec-shell">
              <div className={`exec-split ${execSplitStateClass}`}>
                <main className="exec-main">
                  <StepDetailCard
                    stage={viewingStage}
                    step={viewingStep}
                    attempt={viewingAttempt}
                    attemptsForStep={attemptsForStep}
                    selectedAttemptId={selectedAttemptId}
                    onSelectAttempt={setSelectedAttemptId}
                    timelineSteps={stageTimelineSteps}
                    timelineRunning={isDisplayedStepRunning}
                    latestIsRunning={latestIsRunning}
                    upstreamHint={upstreamHint}
                    precedingAgentStep={precedingAgentStep}
                    downstreamStepNames={downstreamStepNames}
                    aliases={aliases}
                    isRunRunning={isRunning}
                    elapsedSec={effectiveElapsedSec}
                    changedFileCount={changedFileCount}
                    onOpenDiff={() => setActiveTab('diff')}
                    onNavigateStep={(targetStepKey) => handleSelectStep(viewingStage.key, targetStepKey)}
                    onRetryStep={handleRetryStageStep}
                  />
                </main>
                {renderInspectorSash()}
                {renderContextSidebar()}
              </div>
            </div>
          )}

        {!isZeroAttemptPreStart &&
          activeTab === 'flow' &&
          viewingStage?.status !== 'skipped' &&
          !isAlignmentStage &&
          viewingStage &&
          viewingStage.key !== 'accept' && (() => {
            const showStepFlowStrip = Boolean(
              effectiveViewingStage &&
                effectiveViewingStage.steps.length > 1 &&
                viewingStep &&
                activePlanNode?.kind !== 'checkpoint' &&
                !activePlanNode?.isForEachParent,
            )
            const activeForEachChildren =
              showPlanNodeRail && activePlanNode?.isForEachParent
                ? viewingPlanNodes.filter((pn) => pn.parentNodeKey === activePlanNode.nodeKey)
                : []

            return (
              <div className="exec-shell">
                {/* Controlled Work Package DAG */}
                {showPlanNodeRail && (
                  <PlanNodeTrack
                    variant="band"
                    collapsed={effectivePkgTrackCollapsed}
                    onToggleCollapsed={togglePkgTrack}
                    planNodes={viewingPlanNodes}
                    selectedKey={activePlanNode?.nodeKey || ''}
                    userPinnedSelection={userPinnedPlanNode}
                    implementTemplates={implementTemplates}
                    canRetry={!isRunning && !isTakeover && task.status !== 'accepted' && Boolean(onRetryPlanNode)}
                    retryingNodeKey={retryingNodeKey}
                    isRunRunning={isRunning}
                    onSelect={(nodeKey) => {
                      if (
                        viewingStage.key === activeStageKey &&
                        livePlanNode &&
                        nodeKey === livePlanNode.nodeKey
                      ) {
                        setUserPinnedPlanNode(false)
                        setSelectedPlanNodeKey('')
                        setSelection(null)
                      } else {
                        setUserPinnedPlanNode(true)
                        setSelectedPlanNodeKey(nodeKey)
                        setSelection({ stageKey: viewingStage.key })
                      }
                      setSelectedAttemptId(null)
                    }}
                    onRetry={
                      onRetryPlanNode
                        ? (nodeKey) => {
                            setRetryingNodeKey(nodeKey)
                            void onRetryPlanNode({
                              stageKey: 'implement',
                              nodeKey,
                            })
                              .then(() => {
                                setSelection(null)
                                setSelectedPlanNodeKey('')
                                setUserPinnedPlanNode(false)
                                setSelectedAttemptId(null)
                              })
                              .finally(() => setRetryingNodeKey(''))
                          }
                        : undefined
                    }
                  />
                )}

                {/* Viewport-Locked 2-Col Split: Independent Main Execution + Collapsible Inspector */}
                <div className={`exec-split ${execSplitStateClass}`}>
                  <main className="exec-main">
                    {showStepFlowStrip && effectiveViewingStage && viewingStep && (
                      <StepFlow
                        stage={effectiveViewingStage}
                        attempts={attempts}
                        planNodeId={activePlanNode?.id}
                        planNodeTitle={
                          showPlanNodeRail && activePlanNode
                            ? activePlanNode.title || activePlanNode.nodeKey
                            : undefined
                        }
                        planNodeTooltip={activePlanNodeTooltip}
                        planNodeStatus={activePlanNode?.status}
                        hasWaitingUpstreamPackage={hasWaitingUpstreamPackage}
                        selectedStepKey={viewingStep.key}
                        isRunRunning={isRunning}
                        elapsedSec={effectiveElapsedSec}
                        onSelectStep={(k) => handleSelectStep(viewingStage.key, k)}
                      />
                    )}

                    {showPlanNodeRail && activePlanNode?.kind === 'checkpoint' ? (
                      <div className="exec-main-scroll">
                        <section className="surface-card hero-warning" style={{ padding: 18 }}>
                          <div className="hero-header" style={{ marginBottom: 8 }}>
                            <strong style={{ fontSize: 15 }}>
                              阶段确认卡点：{activePlanNode.title || activePlanNode.nodeKey}
                            </strong>
                            <span className={`pill ${getPlanNodeStatusLabel(activePlanNode.status).tone}`}>
                              {getPlanNodeStatusLabel(activePlanNode.status).label}
                            </span>
                          </div>
                          {activePlanNode.checkpoint?.prompt && (
                            <p style={{ margin: '0 0 12px', fontSize: 13 }}>
                              {activePlanNode.checkpoint.prompt}
                            </p>
                          )}
                          {activePlanNode.status === 'waiting_human' && onSignalPlanNode && (
                            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                              {(activePlanNode.checkpoint?.options?.length ?? 0) > 0 && (
                                <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                                  {activePlanNode.checkpoint!.options!.map((opt) => (
                                    <button
                                      key={opt}
                                      type="button"
                                      className={`btn xs ${signalOption === opt ? 'primary' : 'secondary'}`}
                                      onClick={() => setSignalOption(opt)}
                                    >
                                      {opt}
                                    </button>
                                  ))}
                                </div>
                              )}
                              <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                                <input
                                  className="field-input"
                                  style={{ flex: 1, minWidth: 200 }}
                                  value={signalComment}
                                  onChange={(e) => setSignalComment(e.target.value)}
                                  placeholder="输入确认意见或退回原因（将传入下游工作包）…"
                                />
                                <button
                                  type="button"
                                  className="btn secondary sm"
                                  disabled={signalBusy}
                                  onClick={() => {
                                    setSignalBusy(true)
                                    void onSignalPlanNode({
                                      nodeKey: activePlanNode.nodeKey,
                                      decision: 'reject',
                                      comment: signalComment.trim() || '人工中止并要求调整',
                                      selectedOption: signalOption || undefined,
                                    }).finally(() => {
                                      setSignalBusy(false)
                                      setSignalComment('')
                                    })
                                  }}
                                >
                                  退回中止
                                </button>
                                <button
                                  type="button"
                                  className="btn primary sm"
                                  disabled={signalBusy}
                                  onClick={() => {
                                    setSignalBusy(true)
                                    void onSignalPlanNode({
                                      nodeKey: activePlanNode.nodeKey,
                                      decision: 'approve',
                                      comment: signalComment.trim() || undefined,
                                      selectedOption: signalOption || undefined,
                                    })
                                      .then(() => {
                                        setSelection(null)
                                        setSelectedPlanNodeKey('')
                                        setUserPinnedPlanNode(false)
                                        setSelectedAttemptId(null)
                                      })
                                      .finally(() => {
                                        setSignalBusy(false)
                                        setSignalComment('')
                                      })
                                  }}
                                >
                                  {signalBusy ? '提交中…' : '批准并继续后续工作包'}
                                </button>
                              </div>
                            </div>
                          )}
                        </section>
                      </div>
                    ) : viewingStep && effectiveViewingStage ? (
                      <StepDetailCard
                        stage={effectiveViewingStage}
                        step={viewingStep}
                        attempt={viewingAttempt}
                        attemptsForStep={attemptsForStep}
                        selectedAttemptId={selectedAttemptId}
                        onSelectAttempt={setSelectedAttemptId}
                        timelineSteps={stageTimelineSteps}
                        timelineRunning={isDisplayedStepRunning}
                        latestIsRunning={latestIsRunning}
                        upstreamHint={upstreamHint}
                        planNode={activePlanNode}
                        canRetryWhileRunning={
                          viewingStage.key === 'implement' &&
                          viewingStage.activationId === activeStageObj?.activationId &&
                          activePlanNode?.status === 'failed' &&
                          activePlanNode.kind === 'sub_sop' &&
                          !activePlanNode.parentNodeKey &&
                          !activePlanNode.isForEachParent &&
                          !activePlanNode.isFinalGate &&
                          !activePlanNode.maxIterations &&
                          viewingPlanNodes.some((node) => node.nodeKey !== activePlanNode.nodeKey && node.status === 'running')
                        }
                        frozenCheckCommands={
                          detail.activations.find((activation) => activation.id === viewingStage.activationId)
                            ?.subSopSnapshots?.[activePlanNode?.sopKey || 'default']
                            ?.steps.find((item) => item.key === viewingStep.key && item.kind === 'check')?.commands
                        }
                        latestCheckCommands={
                          viewingStage.activationId === activeStageObj?.activationId
                            ? implementTemplates.find((template) => template.sopKey === (activePlanNode?.sopKey || 'default'))
                              ?.steps.find((item) => item.key === viewingStep.key && item.kind === 'check')?.commands
                            : undefined
                        }
                        hasWaitingUpstreamPackage={hasWaitingUpstreamPackage}
                        precedingAgentStep={precedingAgentStep}
                        downstreamStepNames={downstreamStepNames}
                        aliases={aliases}
                        isRunRunning={isRunning}
                        isTakeover={isTakeover}
                        elapsedSec={effectiveElapsedSec}
                        changedFileCount={changedFileCount}
                        compactHeader={showStepFlowStrip}
                        onOpenDiff={() => setActiveTab('diff')}
                        onStartStage={
                          !isTakeover && viewingStage.status === 'pending' && viewingStage.key === activeStageKey
                            ? () => handleAdvanceClick()
                            : undefined
                        }
                        onNavigateStep={(targetStepKey) => handleSelectStep(viewingStage.key, targetStepKey)}
                        onRetryStep={handleRetryStageStep}
                        onWaiveStep={onWaiveStageStep ? handleWaiveStageStep : undefined}
                      />
                    ) : activePlanNode?.isForEachParent ? (
                      <div className="exec-main-scroll">
                        <section className="surface-card foreach-stage-summary">
                          <div className="hero-header" style={{ marginBottom: 10 }}>
                            <h3 className="hero-title" style={{ fontSize: 15 }}>
                              {activePlanNode.title || activePlanNode.nodeKey} · 扇出子项总览
                            </h3>
                            <span className="tag tabular-nums">
                              {activeForEachChildren.filter((c) => c.status === 'succeeded').length}/
                              {activeForEachChildren.length} 完成
                            </span>
                          </div>
                          {activeForEachChildren.length === 0 ? (
                            <p className="muted" style={{ margin: 0 }}>
                              子项尚未实例化。
                            </p>
                          ) : (
                            <div className="foreach-stage-list">
                              {activeForEachChildren.map((ch) => {
                                const st = getPlanNodeStatusLabel(ch.status)
                                const sopText = resolvePlanNodeSopName(ch, implementTemplates)
                                return (
                                  <button
                                    key={ch.nodeKey}
                                    type="button"
                                    className="foreach-stage-item"
                                    onClick={() => {
                                      if (
                                        viewingStage.key === activeStageKey &&
                                        livePlanNode &&
                                        ch.nodeKey === livePlanNode.nodeKey
                                      ) {
                                        setUserPinnedPlanNode(false)
                                        setSelectedPlanNodeKey('')
                                        setSelection(null)
                                      } else {
                                        setUserPinnedPlanNode(true)
                                        setSelectedPlanNodeKey(ch.nodeKey)
                                        setSelection({ stageKey: viewingStage.key })
                                      }
                                      setSelectedAttemptId(null)
                                    }}
                                  >
                                    <span className={`pill ${st.tone}`}>{st.label}</span>
                                    <span className="foreach-stage-item-title">
                                      {ch.title || ch.itemKey || ch.nodeKey}
                                    </span>
                                    {ch.repoKey && <span className="tag mono">{ch.repoKey}</span>}
                                    <span className="muted" style={{ fontSize: 12 }}>
                                      {sopText}
                                    </span>
                                    <ChevronRight size={13} className="muted-3" style={{ marginLeft: 'auto' }} />
                                  </button>
                                )
                              })}
                            </div>
                          )}
                        </section>
                      </div>
                    ) : (
                      <div className="exec-main-scroll">
                        <section className="surface-card">
                          <p className="muted" style={{ margin: 0 }}>
                            该阶段当前暂无已配置的 SOP 步骤。
                          </p>
                        </section>
                      </div>
                    )}

                    {showSteerDock && steerTargetStep && (
                      <section className="exec-steer-dock" aria-label="中途纠偏">
                        <div className="exec-steer-scope">
                          <span className="exec-steer-target">
                            {showPlanNodeRail && activePlanNode
                              ? `纠偏「${activePlanNode.title || activePlanNode.nodeKey}」`
                              : '中途纠偏'}
                          </span>
                          <span className="meta-dot">·</span>
                          <span>
                            {focusedNodeLiveStep && focusedNodeLiveStep.key !== steerTargetStep.key
                              ? `将中断「${focusedNodeLiveStep.name}」并回到「${steerTargetStep.name}」继续`
                              : `回到「${steerTargetStep.name}」继续`}
                          </span>
                          <span className="meta-dot">·</span>
                          <span>
                            {steerChangedCount > 0
                              ? `保留 ${steerChangedCount} 个文件改动`
                              : '保留当前工作区改动'}
                          </span>
                          {steerCascadeStepNames.length > 0 && (
                            <>
                              <span className="meta-dot">·</span>
                              <span>随后重跑 {steerCascadeStepNames.join(' → ')}</span>
                            </>
                          )}
                          {otherRunningCount > 0 && (
                            <>
                              <span className="meta-dot">·</span>
                              <span className="exec-steer-parallel-note">并行包将短暂暂停后自动续跑</span>
                            </>
                          )}
                        </div>

                        <div className="exec-steer-box">
                          <textarea
                            className="exec-steer-input"
                            rows={1}
                            value={steerText}
                            onChange={(e) => setSteerText(e.target.value)}
                            onKeyDown={(e) => {
                              if (
                                e.key === 'Enter' &&
                                !e.shiftKey &&
                                steerText.trim() &&
                                !steering
                              ) {
                                e.preventDefault()
                                void handleSteerSubmit()
                              }
                            }}
                            placeholder="输入要调整的实现方向、边界约束或修正点…（Enter 发送，Shift+Enter 换行）"
                          />
                          <button
                            type="button"
                            className="btn primary sm exec-steer-submit"
                            disabled={!steerText.trim() || steering}
                            onClick={() => void handleSteerSubmit()}
                          >
                            <Send size={12} />
                            <span>{steering ? '提交中…' : '暂停并按此继续'}</span>
                          </button>
                        </div>
                      </section>
                    )}
                  </main>
                  {renderInspectorSash()}
                  {renderContextSidebar()}
                </div>
              </div>
            )
          })()}

        {/* Fallback when user clicked 'accept' while on flow tab */}
        {!isZeroAttemptPreStart && activeTab === 'flow' && viewingStage?.key === 'accept' && (
          <div className="run-verify-col">
            <section className="surface-card">
              <div className="hero-header">
                <h2 className="hero-title">
                  <ShieldCheck size={17} />
                  <span>人工验收在「交付验收」页签中进行</span>
                </h2>
                <button type="button" className="btn primary sm" onClick={() => setActiveTab('verify')}>
                  <span>前往交付验收</span>
                  <ArrowRight size={13} />
                </button>
              </div>
            </section>
          </div>
        )}

        {/* ==================== TAB 2: 代码变更 (Unified Diff Viewer) ==================== */}
        {activeTab === 'diff' && (() => {
          const repos = diffData?.repos ?? []
          const activeRepo = repos.find((r) => r.repoKey === selectedDiffRepo)
          const diffFiles =
            repos.length > 1
              ? selectedDiffRepo === 'all'
                ? repos.flatMap((r) =>
                    (r.files ?? []).map((f) => ({ ...f, path: `[${r.repoKey}] ${f.path}` })),
                  )
                : activeRepo?.files ?? []
              : diffData?.files ?? []
          const activeBase = activeRepo?.baseCommit ?? diffData?.baseCommit
          const activeHead = activeRepo?.headCommit ?? diffData?.headCommit
          return (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {repos.length > 1 && (
                <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center' }}>
                  <button
                    type="button"
                    className={`btn xs ${selectedDiffRepo === 'all' ? 'primary' : 'secondary'}`}
                    onClick={() => setSelectedDiffRepo('all')}
                  >
                    全部仓库 ({repos.reduce((n, r) => n + (r.files?.length ?? 0), 0)})
                  </button>
                  {repos.map((r) => (
                    <button
                      key={r.repoKey}
                      type="button"
                      className={`btn xs ${selectedDiffRepo === r.repoKey ? 'primary' : 'secondary'}`}
                      onClick={() => setSelectedDiffRepo(r.repoKey)}
                    >
                      {r.repoKey} ({r.files?.length ?? 0})
                    </button>
                  ))}
                </div>
              )}
              <DiffViewer
                files={diffFiles}
                baseCommit={activeBase}
                headCommit={activeHead}
                loading={diffLoading}
                error={diffError || (!diffData?.isGitRepo && diffData?.reason ? diffData.reason : undefined)}
                onRefresh={() => void loadDiff()}
              />
            </div>
          )
        })()}

        {/* ==================== TAB 3: 交付验收 (Deduplicated from intra-stage checks) ==================== */}
        {activeTab === 'verify' && (
          <div className="run-verify-col">
            {latestReceipt && implementVerifySummary && (
              <div className={`verify-summary-strip ${implementVerifySummary.hasIssue ? 'warn' : ''}`}>
                <span>{implementVerifySummary.text}</span>
                <button
                  type="button"
                  className="link-btn"
                  onClick={() => handleSelectStep('implement', implementVerifySummary.targetStepKey)}
                >
                  <span>查看步骤详情 →</span>
                </button>
              </div>
            )}

            {latestReceipt ? (
              <>
                {snapshotStatus}
                <AcceptanceReceiptCard
                  task={task}
                  run={run}
                  receipt={latestReceipt}
                  workspaceState={workspaceState}
                  decisions={acceptanceDecisions}
                  rejectTargets={rejectTargets}
                  planNodes={implementStage?.planNodes}
                  distill={progress.distill}
                  distillAfterAccept={progress.distillAfterAccept}
                  busy={isRunning || advancing || isTakeover}
                  onAccept={({ receiptId, confirmedAcIds, confirmAllAcs, confirmedManualItems, confirmAllManualItems }) =>
                    onDecideAcceptance({
                      deliveryReceiptId: receiptId,
                      outcome: 'accepted',
                      confirmedAcIds,
                      confirmAllAcs,
                      confirmedManualItems,
                      confirmAllManualItems,
                    })
                  }
                  onReject={({ receiptId, reason, targetReworkNode, reworkNodeKeys, autoStartRework }) =>
                    onDecideAcceptance({
                      deliveryReceiptId: receiptId,
                      outcome: 'rejected',
                      reason,
                      targetReworkNode,
                      reworkNodeKeys,
                      autoStartRework,
                    })
                  }
                  onTriggerDistill={onTriggerDistill}
                  onOpenKnowledge={onOpenKnowledge}
                  knowledgeItems={knowledgeItems}
                  onKnowledgeRefresh={onKnowledgeRefresh}
                  onRerunCheck={async () => {
                    const verifyStep = implementStage?.steps.find(
                      (s) => s.kind === 'check' || s.kind === 'review',
                    )
                    if (verifyStep) {
                      await onRetryStageStep({
                        stageKey: 'implement',
                        stepKey: verifyStep.key,
                        cascade: true,
                      })
                    } else {
                      await handleAdvanceClick()
                    }
                  }}
                />

                {task.status !== 'accepted' && (
                  <section className="surface-card">
                    {!showAddACFrozen ? (
                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                        <span className="muted" style={{ fontSize: 12.5 }}>
                          发现遗漏验收场景？补充后将自动升级口径并拦截旧回执。
                        </span>
                        <button
                          type="button"
                          className="btn secondary sm"
                          onClick={() => setShowAddACFrozen(true)}
                        >
                          <span>+ 补充验收场景</span>
                        </button>
                      </div>
                    ) : (
                      <div>
                        <label className="field-label" style={{ marginTop: 0, color: 'var(--warning)' }}>
                          新增验收场景将升级口径至 v{task.agreementVersion + 1}，当前回执会标为过期
                        </label>
                        <div style={{ display: 'flex', gap: 8 }}>
                          <input
                            className="field-input"
                            value={frozenExtraAC}
                            onChange={(e) => setFrozenExtraAC(e.target.value)}
                            placeholder="输入新增或调整后的验收场景…"
                          />
                          <button
                            type="button"
                            className="btn primary sm"
                            disabled={!frozenExtraAC.trim() || addingAC}
                            onClick={handleAddFrozenAC}
                          >
                            {addingAC ? '保存中…' : '确认升级'}
                          </button>
                          <button
                            type="button"
                            className="btn secondary sm"
                            onClick={() => setShowAddACFrozen(false)}
                          >
                            取消
                          </button>
                        </div>
                      </div>
                    )}
                  </section>
                )}
              </>
            ) : blockedImplementStep ? (
              <section className="surface-card hero-danger">
                <div className="hero-header">
                  <h2 className="hero-title" style={{ color: 'var(--danger)' }}>
                    <AlertCircle size={17} />
                    <span>开发实现阶段「{blockedImplementStep.name}」未通过，暂未生成交付回执</span>
                  </h2>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    {canTakeover && (
                      <button
                        type="button"
                        className="btn secondary sm"
                        disabled={takingOver}
                        onClick={() => void handleTakeoverClick()}
                      >
                        <Hand size={13} />
                        <span>{takingOver ? '接手中…' : '我来接手修复'}</span>
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn primary sm"
                      onClick={() => handleSelectStep('implement', blockedImplementStep.key)}
                    >
                      <span>前往处理「{blockedImplementStep.name}」</span>
                      <ArrowRight size={13} />
                    </button>
                  </div>
                </div>
                <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                  {blockedImplementStep.errorMessage || '请在「开发实现」阶段查看失败详情、重跑检查或退回编码步骤修复。'}
                </p>
              </section>
            ) : (
              <section className="surface-card">
                <div className="hero-header">
                  <h2 className="hero-title">
                    <CheckCircle2 size={17} />
                    <span>交付验收</span>
                  </h2>
                  <span className="pill neutral">待开发实现完成</span>
                </div>
                <p className="muted" style={{ margin: 0 }}>
                  「开发实现」阶段全部 SOP 步骤通过后，将自动生成绑定最新代码快照的交付回执，届时可在此核对验收标准并拍板。
                </p>
              </section>
            )}
          </div>
        )}
      </div>

      {historyOpen && (
        <div className="history-drawer-backdrop" onClick={() => setHistoryOpen(false)}>
          <aside
            className="history-drawer"
            aria-label="执行历史"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="history-drawer-head">
              <div>
                <strong>执行历史</strong>
                <span className="muted" style={{ fontSize: 12, marginLeft: 8 }}>
                  共 {attempts.length} 次尝试
                </span>
              </div>
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setHistoryOpen(false)}
                aria-label="关闭执行历史"
              >
                <X size={14} />
              </button>
            </div>
            <div className="history-drawer-body">
              {[...attempts].reverse().map((att) => {
                const stepKey = att.stepKey || att.nodeKey
                const stageKey = (att.stageKey ||
                  progress.stages.find((st) => st.steps.some((sp) => sp.key === stepKey))?.key ||
                  (stepKey === 'check' || stepKey === 'review' ? 'implement' : stepKey)) as StageKey
                const stageObj = progress.stages.find((st) => st.key === stageKey)
                const stepObj = stageObj?.steps.find((sp) => sp.key === stepKey)
                const stBadge = getAttemptStatusLabel(att.status)
                return (
                  <button
                    key={att.id}
                    type="button"
                    className={`history-item ${att.stale ? 'stale' : ''}`}
                    onClick={() => {
                      handleSelectStep(stageKey, stepKey)
                      setHistoryOpen(false)
                    }}
                  >
                    <div className="history-item-top">
                      <span className="history-item-title">
                        {stageObj?.name || getStageLabel(stageKey)}
                        {stepObj?.name && stepObj.name !== (stageObj?.name || getStageLabel(stageKey))
                          ? ` · ${stepObj.name}`
                          : ''}
                      </span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                        {att.stale && <span className="tag">已过期</span>}
                        <span className={`task-row-status ${stBadge.tone === 'neutral' ? '' : stBadge.tone}`}>
                          {stBadge.label}
                        </span>
                      </div>
                    </div>
                    <div className="history-item-meta">
                      <span>{formatModelLabel(att.resolvedProvider, att.resolvedModel)}</span>
                      <span>·</span>
                      <span className="tabular-nums">{formatDuration(att.durationMs)}</span>
                      {att.startedAt && (
                        <>
                          <span>·</span>
                          <span>{formatRelativeTime(att.startedAt)}</span>
                        </>
                      )}
                    </div>
                  </button>
                )
              })}
            </div>
          </aside>
        </div>
      )}

      {reworkOpen && !isRunning && !isTakeover && viewingStage && (
        <div
          className="backdrop center"
          onClick={() => {
            if (!reworking) {
              setReworkOpen(false)
              setReworkReason('')
            }
          }}
        >
          <form
            className="modal-card"
            style={{ maxWidth: 480 }}
            onClick={(e) => e.stopPropagation()}
            onSubmit={(e) => {
              e.preventDefault()
              void handleConfirmRework()
            }}
          >
            <div className="drawer-head">
              <h2>重新进入「{viewingStage.name}」</h2>
              <button
                type="button"
                className="icon-btn"
                aria-label="关闭弹窗"
                disabled={reworking}
                onClick={() => {
                  setReworkOpen(false)
                  setReworkReason('')
                }}
              >
                <X size={15} />
              </button>
            </div>
            <div className="drawer-body">
              <p className="muted" style={{ margin: '0 0 10px', fontSize: 12.5 }}>
                将开启第 {(viewingStage.round ?? 1) + 1} 轮并固化最新阶段 SOP。
              </p>
              <div className="field-group">
                <label className="field-label">重开原因</label>
                <textarea
                  className="textarea"
                  rows={3}
                  autoFocus
                  value={reworkReason}
                  onChange={(e) => setReworkReason(e.target.value)}
                  placeholder={`说明重新进入「${viewingStage.name}」的原因或新的技术要求…`}
                />
              </div>
            </div>
            <div className="drawer-foot">
              <button
                type="button"
                className="btn ghost"
                disabled={reworking}
                onClick={() => {
                  setReworkOpen(false)
                  setReworkReason('')
                }}
              >
                取消
              </button>
              <button
                type="submit"
                className="btn primary"
                disabled={!reworkReason.trim() || reworking}
              >
                <RotateCcw size={13} />
                <span>{reworking ? '开启中…' : '确认开启新一轮'}</span>
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  )
}
