import { type ComponentProps, KeyboardEvent, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertCircle,
  ArrowUpRight,
  Check,
  CheckCircle2,
  ChevronRight,
  FileText,
  FolderGit2,
  Link2,
  ListChecks,
  Pencil,
  RefreshCw,
  RotateCcw,
  Send,
  Sparkles,
  X,
} from 'lucide-react'
import type {
  AttemptEvent,
  ClarifyDraftPayload,
  DecisionQuestion,
  HumanGate,
  ExecutionPlan,
  NodeAttempt,
  PlanNodeSpec,
  PlanPayload,
  Project,
  Run,
  StageKey,
  StageSOP,
  Task,
  User,
  WorkspaceMode,
} from '../types'
import { WorkspaceModePicker } from './WorkspaceModePicker'
import { MemberSelect } from './MemberSelect'
import {
  formatDuration,
  formatModelLabel,
  formatUsage,
  isInvalidFallbackClarifyDraft,
  isInvalidFallbackPlanDraft,
  matchesRecommended,
  parseClarifyPayload,
  parsePlanPayload,
  resolveClarifyMarkdown,
  resolvePlanMarkdown,
} from '../utils'
import { useAttemptTimeline } from './useAttemptTimeline'
import { AgentActivityTimeline } from './AgentActivityTimeline'
import { MarkdownRenderer } from './MarkdownRenderer'

const IMPORT_CLEANSE_PROMPT =
  '请清洗梳理以上外部导入的需求草案：保留原有关键细节、表格与规则说明，按清晰易读的结构整理背景目标与本期做/不做边界，补全可验证的白话业务验收场景；仅在存在真正影响边界的模糊点时提出 1-3 个待拍板决策。'

interface AlignmentStageViewProps {
  stage: 'clarify' | 'plan'
  stageName?: string
  clarifySkipped?: boolean
  task: Task
  users: User[]
  run: Run
  project?: Project
  implementTemplates?: StageSOP[]
  attempts: NodeAttempt[]
  pendingGate?: HumanGate
  liveEvents: AttemptEvent[]
  onNotify?: (message: string, isError?: boolean) => void
  elapsedSec: number
  isRunning: boolean
  readOnly: boolean
  nextStage?: { key: StageKey; name: string }
  hasClarifyStage?: boolean
  onReturnToClarify?: (reason: string) => Promise<void>
  onSendReply: (input: {
    nodeKey: 'clarify' | 'plan'
    message: string
    expectedAttemptId?: string
    reopenClarify?: boolean
  }) => Promise<void>
  onConfirmDraft: (input: {
    nodeKey: 'clarify' | 'plan'
    expectedAttemptId: string
    nextAssigneeId?: string
    handoffNote?: string
    confirmedAcIds?: string[]
    addAcs?: { text: string; source?: string; confirmed?: boolean }[]
    addDecisions?: { questionId?: string; prompt: string; answer: string }[]
    executionPlan?: ExecutionPlan
    workspaceMode?: WorkspaceMode
    workspacePath?: string
    useWorktree?: boolean
    autoAdvance?: boolean
  }) => Promise<void>
  onAdvanceToPlan: (expectedAttemptId?: string) => Promise<void>
  onBindProjectRepo: (repoPath: string) => Promise<void>
  onOpenRetry: (nodeKey: string) => void
  onRegenerate?: () => Promise<void>
  onCopyTaskLink?: () => void
  copyLinkState?: 'idle' | 'copied' | 'failed'
  reviewStatus?: {
    stepKey: string
    stepName: string
    running: boolean
    failed: boolean
    blockingCount: number
  }
  onInspectExtraStep?: (stepKey: string) => void
}

function sameJSON(a: unknown, b: unknown): boolean {
  return JSON.stringify(a ?? null) === JSON.stringify(b ?? null)
}

function computePlanBatchesTS(nodes: PlanNodeSpec[]): Record<string, number> {
  const inDeg: Record<string, number> = {}
  const adj: Record<string, string[]> = {}
  const batch: Record<string, number> = {}
  const ids = new Set(nodes.map((n) => n.id))
  for (const n of nodes) {
    inDeg[n.id] = 0
    adj[n.id] = []
    batch[n.id] = 0
  }
  for (const n of nodes) {
    for (const dep of n.needs ?? []) {
      if (ids.has(dep)) {
        adj[dep].push(n.id)
        inDeg[n.id] += 1
      }
    }
  }
  const queue = nodes.filter((n) => inDeg[n.id] === 0).map((n) => n.id)
  while (queue.length > 0) {
    const cur = queue.shift()!
    for (const next of adj[cur] ?? []) {
      batch[next] = Math.max(batch[next] ?? 0, (batch[cur] ?? 0) + 1)
      inDeg[next] -= 1
      if (inDeg[next] === 0) queue.push(next)
    }
  }
  return batch
}

function resolveRecommended(q: DecisionQuestion): string {
  return (
    q.options?.find((opt) => matchesRecommended(opt, q.recommended)) ||
    q.recommended ||
    q.options?.[0] ||
    ''
  )
}

function AlignmentAttemptTimeline({ attemptId, liveEvents, onNotify, ...props }:
  Omit<ComponentProps<typeof AgentActivityTimeline>, 'steps'> & {
    attemptId: string
    liveEvents: AttemptEvent[]
    onNotify: AlignmentStageViewProps['onNotify']
  }) {
  const steps = useAttemptTimeline(attemptId, liveEvents, props.running, onNotify)
  return <AgentActivityTimeline {...props} steps={steps} />
}

export function AlignmentStageView({
  stage,
  stageName: _stageName,
  clarifySkipped = false,
  task,
  users,
  run,
  project,
  implementTemplates = [],
  attempts,
  pendingGate,
  liveEvents,
  onNotify,
  elapsedSec,
  isRunning,
  readOnly,
  nextStage,
  hasClarifyStage = true,
  onReturnToClarify,
  onSendReply,
  onConfirmDraft,
  onAdvanceToPlan,
  onBindProjectRepo,
  onOpenRetry,
  onRegenerate,
  onCopyTaskLink,
  copyLinkState = 'idle',
  reviewStatus,
  onInspectExtraStep,
}: AlignmentStageViewProps) {
  const targetStage = stage === 'clarify' ? 'plan' : 'implement'
  const presetOwner = task.stageOwners?.[targetStage] || project?.defaultStageOwners?.[targetStage] || ''
  const [chosenOwner, setChosenOwner] = useState<string>()
  const [handoffNote, setHandoffNote] = useState('')
  const [confirmError, setConfirmError] = useState('')
  const currentOwner = users.find((u) => u.id === task.currentAssigneeId)
  const presetMember = users.find((u) => u.id === presetOwner)
  const nextOwner = chosenOwner ?? presetOwner
  const stageAttempts = useMemo(
    () =>
      attempts.filter(
        (a) =>
          (a.stageKey || a.nodeKey) === stage &&
          (!a.stepKind || a.stepKind === 'agent'),
      ),
    [attempts, stage],
  )
  const latestAttempt = stageAttempts[stageAttempts.length - 1]
  const activeAttempts = useMemo(() => {
    if (!latestAttempt) return []
    return stageAttempts.filter((a) => a.activationId === latestAttempt.activationId)
  }, [stageAttempts, latestAttempt])

  const completedAttempts = useMemo(
    () => stageAttempts.filter((a) => Boolean(a.gatePayloadJson)),
    [stageAttempts],
  )
  const latestCompletedAttempt = completedAttempts[completedAttempts.length - 1]

  // Memoize parsed payloads by attempt ID so React state never resets on re-render!
  const parsedByAttemptId = useMemo(() => {
    const clarifyMap: Record<string, ClarifyDraftPayload | null> = {}
    const planMap: Record<string, PlanPayload | null> = {}
    for (const att of activeAttempts) {
      if (stage === 'clarify') {
        clarifyMap[att.id] = parseClarifyPayload(att)
      } else {
        planMap[att.id] = parsePlanPayload(att)
      }
    }
    return { clarifyMap, planMap }
  }, [activeAttempts, stage])

  const latestClarifyDraft = latestCompletedAttempt
    ? (parsedByAttemptId.clarifyMap[latestCompletedAttempt.id] ?? parseClarifyPayload(latestCompletedAttempt))
    : null
  const latestPlanDraft = latestCompletedAttempt
    ? (parsedByAttemptId.planMap[latestCompletedAttempt.id] ?? parsePlanPayload(latestCompletedAttempt))
    : null
  const latestDraftInvalid = stage === 'clarify'
    ? isInvalidFallbackClarifyDraft(latestClarifyDraft, latestCompletedAttempt)
    : isInvalidFallbackPlanDraft(latestPlanDraft)

  const latestQuestions = useMemo<DecisionQuestion[]>(() => {
    if (pendingGate?.attemptId === latestCompletedAttempt?.id && pendingGate?.questions?.length) return pendingGate.questions
    if (stage === 'clarify') return latestClarifyDraft?.questions ?? []
    return latestPlanDraft?.questions ?? []
  }, [stage, latestClarifyDraft, latestPlanDraft, pendingGate, latestCompletedAttempt?.id])

  // Interactive decision selections + AC confirmations keyed strictly on latestCompletedAttempt?.id!
  const [selectedAnswers, setSelectedAnswers] = useState<Record<string, string>>({})
  const [customModeByQ, setCustomModeByQ] = useState<Record<string, boolean>>({})
  const [confirmedACMap, setConfirmedACMap] = useState<Record<string, boolean>>({})
  const [expandedOldDraftIds, setExpandedOldDraftIds] = useState<Record<string, boolean>>({})
  const [editedPlan, setEditedPlan] = useState<ExecutionPlan | null>(() =>
    stage === 'plan' && latestPlanDraft?.execution_plan?.nodes?.length
      ? structuredClone(latestPlanDraft.execution_plan)
      : null,
  )

  const latestCompletedKey = `${run.id}:${stage}:${latestCompletedAttempt?.id ?? ''}`
  const lastInitializedKeyRef = useRef<string>('')

  useEffect(() => {
    if (lastInitializedKeyRef.current === latestCompletedKey) return
    lastInitializedKeyRef.current = latestCompletedKey

    setSelectedAnswers({})
    setCustomModeByQ({})

    const nextACs: Record<string, boolean> = {}
    const acList = latestClarifyDraft?.acs ?? []
    for (const ac of acList) {
      const key = ac.id || ac.text
      nextACs[key] = Boolean(ac.confirmed || ac.source !== 'inferred')
    }
    setConfirmedACMap(nextACs)
    if (stage === 'plan' && latestPlanDraft?.execution_plan?.nodes?.length) {
      setEditedPlan(structuredClone(latestPlanDraft.execution_plan))
    } else {
      setEditedPlan(null)
    }
  }, [latestCompletedKey, latestClarifyDraft, latestPlanDraft, stage])

  const [inputText, setInputText] = useState('')
  const [sending, setSending] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [regenerating, setRegenerating] = useState(false)
  const [workspaceMode, setWorkspaceMode] = useState<WorkspaceMode>(run.workspaceMode || 'local')
  const [existingWorktreePath, setExistingWorktreePath] = useState<string>(
    run.workspaceMode === 'existing_worktree' ? run.workspacePath : '',
  )
  const [bindRepoInput, setBindRepoInput] = useState(project?.repoPath ?? '')
  const [bindingRepo, setBindingRepo] = useState(false)
  const [showReturnClarify, setShowReturnClarify] = useState(false)
  const [returnReason, setReturnReason] = useState('')
  const [returning, setReturning] = useState(false)

  useEffect(() => {
    setShowReturnClarify(false)
    setReturnReason('')
    setWorkspaceMode(run.workspaceMode || 'local')
    setExistingWorktreePath(run.workspaceMode === 'existing_worktree' ? run.workspacePath : '')
  }, [run.id, run.workspaceMode, run.workspacePath, stage])

  const inputRef = useRef<HTMLTextAreaElement | null>(null)
  const chatBottomRef = useRef<HTMLDivElement | null>(null)

  const runningThisStage = Boolean(
    isRunning && latestAttempt?.status === 'running',
  )

  useEffect(() => {
    chatBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [activeAttempts.length, runningThisStage])

  const isStageFrozen =
    !runningThisStage &&
    Boolean(latestAttempt && latestAttempt.status === 'succeeded' && !latestAttempt.stale)

  const effectiveRepoPath = run.workspacePath || project?.repoPath || ''

  const selectedEntries = useMemo(() => {
    return latestQuestions
      .map((q, index) => ({
        index,
        question: q,
        answer: (selectedAnswers[q.id] ?? q.answer ?? '').trim(),
      }))
      .filter((item) => item.answer.length > 0)
  }, [latestQuestions, selectedAnswers])

  const unansweredQuestionsCount = useMemo(
    () => latestQuestions.filter((q) => !(selectedAnswers[q.id] ?? q.answer ?? '').trim()).length,
    [latestQuestions, selectedAnswers],
  )

  const unansweredRequiredCount = latestQuestions.filter(
    (q) => q.required && !(selectedAnswers[q.id] ?? q.answer ?? '').trim(),
  ).length

  const latestACs = latestClarifyDraft?.acs ?? []
  const frozenACConfirmedMap = useMemo(() => {
    const map: Record<string, boolean> = {}
    for (const ac of task.agreement?.acs ?? []) {
      if (ac.id) map[ac.id] = Boolean(ac.confirmed)
      if (ac.text) map[ac.text] = Boolean(ac.confirmed)
    }
    return map
  }, [task.agreement?.acs])
  const confirmedACCount = useMemo(() => {
    if (isStageFrozen) {
      return latestACs.filter((ac) => {
        if (ac.id && ac.id in frozenACConfirmedMap) return frozenACConfirmedMap[ac.id]
        if (ac.text && ac.text in frozenACConfirmedMap) return frozenACConfirmedMap[ac.text]
        return Boolean(ac.confirmed)
      }).length
    }
    return latestACs.filter((ac) => Boolean(confirmedACMap[ac.id || ac.text])).length
  }, [latestACs, confirmedACMap, isStageFrozen, frozenACConfirmedMap])
  const unconfirmedACCount = Math.max(0, latestACs.length - confirmedACCount)

  function selectOption(questionId: string, optionText: string) {
    setCustomModeByQ((prev) => ({ ...prev, [questionId]: false }))
    setSelectedAnswers((prev) => ({
      ...prev,
      [questionId]: prev[questionId] === optionText ? '' : optionText,
    }))
  }

  function setCustomAnswer(questionId: string, value: string) {
    setSelectedAnswers((prev) => ({ ...prev, [questionId]: value }))
  }

  function clearAnswer(questionId: string) {
    setSelectedAnswers((prev) => {
      const next = { ...prev }
      delete next[questionId]
      return next
    })
    setCustomModeByQ((prev) => ({ ...prev, [questionId]: false }))
  }

  function selectAllRecommended() {
    const next: Record<string, string> = { ...selectedAnswers }
    const nextCustom: Record<string, boolean> = { ...customModeByQ }
    for (const q of latestQuestions) {
      const rec = resolveRecommended(q)
      if (rec) {
        next[q.id] = rec
        nextCustom[q.id] = false
      }
    }
    setSelectedAnswers(next)
    setCustomModeByQ(nextCustom)
  }

  function clearAllSelections() {
    setSelectedAnswers({})
    setCustomModeByQ({})
  }

  function toggleACConfirmed(acKey: string) {
    if (readOnly || isStageFrozen) return
    setConfirmedACMap((prev) => ({ ...prev, [acKey]: !prev[acKey] }))
  }

  function confirmAllACs() {
    if (readOnly || isStageFrozen) return
    const next: Record<string, boolean> = {}
    for (const ac of latestACs) {
      next[ac.id || ac.text] = true
    }
    setConfirmedACMap(next)
  }

  function appendToInput(snippet: string) {
    setInputText((prev) => {
      const trimmed = prev.trim()
      return trimmed ? `${trimmed}\n${snippet}` : snippet
    })
    setTimeout(() => inputRef.current?.focus(), 20)
  }

  function buildCombinedReplyMessage(extraText: string): string {
    const parts: string[] = []
    if (selectedEntries.length > 0) {
      const lines = selectedEntries.map(
        (e) => `- ${e.question.prompt}：${e.answer}`,
      )
      parts.push(`请按以下已确认的业务决策更新草案，同步更新验收场景并移出已排除的旧备选方案：\n${lines.join('\n')}`)
    }
    const cleanExtra = extraText.trim()
    if (cleanExtra) {
      parts.push(cleanExtra)
    }
    return parts.join('\n\n')
  }

  async function handleSend(overrideMsg?: string) {
    const msg = overrideMsg ? overrideMsg.trim() : buildCombinedReplyMessage(inputText)
    if (!msg || sending || isRunning || readOnly) return
    setSending(true)
    try {
      await onSendReply({
        nodeKey: stage,
        message: msg,
        expectedAttemptId: latestAttempt?.id,
        reopenClarify: stage === 'clarify' && isStageFrozen,
      })
      if (!overrideMsg) {
        setInputText('')
        setSelectedAnswers({})
        setCustomModeByQ({})
      }
    } finally {
      setSending(false)
    }
  }

  function handleKeyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      void handleSend()
    }
  }

  async function handleConfirm() {
    if (!latestAttempt || confirming || isRunning || readOnly || unansweredRequiredCount > 0) return
    setConfirming(true)
    setConfirmError('')
    try {
      let confirmedAcIds: string[] | undefined
      if (stage === 'clarify' && latestACs.length > 0) {
        confirmedAcIds = latestACs
          .filter((ac) => confirmedACMap[ac.id || ac.text])
          .map((ac) => ac.id)
          .filter(Boolean)
      }
      const addDecisions =
        selectedEntries.length > 0
          ? selectedEntries.map((e) => ({
              questionId: e.question.id,
              prompt: e.question.prompt,
              answer: e.answer,
            }))
          : undefined
      await onConfirmDraft({
        nodeKey: stage,
        nextAssigneeId: nextOwner || presetOwner || (handoffNote.trim() ? currentOwner?.id : undefined),
        handoffNote: handoffNote.trim() || undefined,
        expectedAttemptId: latestAttempt.id,
        confirmedAcIds,
        addDecisions,
        executionPlan: stage === 'plan' && editedPlan ? editedPlan : undefined,
        workspaceMode: stage === 'plan' ? workspaceMode : undefined,
        workspacePath:
          stage === 'plan' && workspaceMode === 'existing_worktree'
            ? existingWorktreePath
            : undefined,
        autoAdvance: stage === 'plan',
      })
      setSelectedAnswers({})
      setCustomModeByQ({})
      setHandoffNote('')
    } catch (err) {
      setConfirmError(err instanceof Error ? err.message : '阶段确认失败，请重试')
    } finally {
      setConfirming(false)
    }
  }

  async function handleRegenerateInvalidDraft() {
    if (regenerating || isRunning || readOnly) return
    if (!onRegenerate) {
      onOpenRetry(stage)
      return
    }
    setRegenerating(true)
    try {
      await onRegenerate()
    } finally {
      setRegenerating(false)
    }
  }

  async function handleBindAndPlan() {
    if (!bindRepoInput.trim() || bindingRepo) return
    setBindingRepo(true)
    try {
      await onBindProjectRepo(bindRepoInput.trim())
      await onAdvanceToPlan(latestAttempt?.id)
    } finally {
      setBindingRepo(false)
    }
  }

  const canSendComposer = Boolean((inputText.trim() || selectedEntries.length > 0) && !sending && !isRunning)

  function renderVerticalQuestionOptions(q: DecisionQuestion) {
    const currentAns = selectedAnswers[q.id] ?? q.answer ?? ''
    const hasOptions = (q.options?.length ?? 0) > 0
    const isCustomMode =
      !hasOptions ||
      Boolean(customModeByQ[q.id]) ||
      (currentAns.length > 0 && !(q.options ?? []).includes(currentAns))

    return (
      <div className="decision-options">
        {(q.options ?? []).map((opt) => {
          const isRec = matchesRecommended(opt, q.recommended)
          const isSelected = currentAns === opt && !customModeByQ[q.id]
          return (
            <button
              key={opt}
              type="button"
              className={`decision-opt ${isSelected ? 'selected' : ''}`}
              disabled={sending || isRunning}
              onClick={() => selectOption(q.id, opt)}
            >
              <span className={`decision-radio ${isSelected ? 'checked' : ''}`} aria-hidden="true">
                {isSelected && <Check size={10} strokeWidth={3} />}
              </span>
              <span className="decision-opt-text">{opt}</span>
              {isRec && (
                <span className={`decision-rec-tag ${isSelected ? 'on-selected' : ''}`}>推荐</span>
              )}
            </button>
          )
        })}

        {hasOptions && !isCustomMode ? (
          <button
            type="button"
            className="decision-custom-trigger"
            disabled={sending || isRunning}
            onClick={() => {
              setCustomModeByQ((prev) => ({ ...prev, [q.id]: true }))
              if ((q.options ?? []).includes(currentAns)) {
                setCustomAnswer(q.id, '')
              }
            }}
          >
            <Pencil size={11} />
            <span>自定义其他方案…</span>
          </button>
        ) : (
          <div className="decision-custom-input-wrap">
            <input
              type="text"
              className="decision-custom-input"
              value={isCustomMode ? currentAns : ''}
              disabled={sending || isRunning}
              onChange={(e) => {
                setCustomModeByQ((prev) => ({ ...prev, [q.id]: true }))
                setCustomAnswer(q.id, e.target.value)
              }}
              placeholder="输入你的具体业务决定或补充要求…"
            />
            {hasOptions && (
              <button
                type="button"
                className="icon-btn"
                style={{ width: 24, height: 24 }}
                title="收起自定义输入"
                onClick={() => clearAnswer(q.id)}
              >
                <X size={12} />
              </button>
            )}
          </div>
        )}
      </div>
    )
  }

  function renderInlineDraftCard(
    att: NodeAttempt,
    idx: number,
    isActiveLatest: boolean,
    cDraft: ClarifyDraftPayload | null,
    prevCDraft: ClarifyDraftPayload | null,
    pDraft: PlanPayload | null,
    prevPDraft: PlanPayload | null,
  ) {
    const hasDraft = stage === 'clarify' ? Boolean(cDraft) : Boolean(pDraft)
    if (!hasDraft) return null

    const versionNum = idx + 1
    const isCollapsedOld = !isActiveLatest && !expandedOldDraftIds[att.id]
    const questions = isActiveLatest ? latestQuestions : (stage === 'clarify' ? cDraft?.questions : pDraft?.questions) ?? []
    const acs = cDraft?.acs ?? []
    const clarifyMd = stage === 'clarify' ? resolveClarifyMarkdown(cDraft, task.businessSymptom) : ''
    const prevClarifyMd =
      stage === 'clarify' && prevCDraft ? resolveClarifyMarkdown(prevCDraft, task.businessSymptom) : ''
    const planMd = stage === 'plan' ? resolvePlanMarkdown(pDraft) : ''
    const prevPlanMd = stage === 'plan' && prevPDraft ? resolvePlanMarkdown(prevPDraft) : ''

    const clarifyDiff = {
      body: Boolean(prevCDraft && clarifyMd !== prevClarifyMd),
      scenarios: Boolean(prevCDraft && !sameJSON(cDraft?.acs, prevCDraft.acs)),
    }
    const planDiff = {
      body: Boolean(prevPDraft && planMd !== prevPlanMd),
    }

    if (isCollapsedOld) {
      return (
        <button
          type="button"
          className="inline-draft-collapsed"
          onClick={() => setExpandedOldDraftIds((prev) => ({ ...prev, [att.id]: true }))}
        >
          <FileText size={13} style={{ color: 'var(--ink-3)', flexShrink: 0 }} />
          <span style={{ fontWeight: 600, color: 'var(--ink-2)' }}>
            {stage === 'clarify' ? '产品需求' : '技术方案'} · 历史草案 v{versionNum}
          </span>
          <span className="muted" style={{ fontSize: 12 }}>
            {stage === 'clarify'
              ? `${acs.length} 条验收场景`
              : pDraft?.steps?.length
                ? `${pDraft.steps.length} 个施工步骤`
                : 'Markdown 技术方案'}
          </span>
          <span style={{ marginLeft: 'auto', display: 'inline-flex', alignItems: 'center', gap: 3, fontSize: 12 }}>
            <span>展开查看</span>
            <ChevronRight size={13} />
          </span>
        </button>
      )
    }

    const badgeText =
      isActiveLatest && isStageFrozen
        ? stage === 'clarify'
          ? `已冻结 v${task.agreementVersion}`
          : '已批准'
        : `草案 v${versionNum}`

    const canInteract = isActiveLatest && !readOnly && !isStageFrozen
    const isInvalidFallback =
      stage === 'clarify'
        ? isInvalidFallbackClarifyDraft(cDraft, att)
        : isInvalidFallbackPlanDraft(pDraft)
    const invalidNoteText = (
      stage === 'clarify'
        ? cDraft?.draft_markdown || cDraft?.restatement
        : pDraft?.plan_markdown || pDraft?.summary
    )?.trim()

    return (
      <div className={`inline-draft-card ${isActiveLatest ? 'current' : 'historical'}`}>
        {/* Card Header */}
        <div className="inline-draft-head">
          <div className="inline-draft-head-left">
            <FileText size={14} style={{ color: 'var(--accent)', flexShrink: 0 }} />
            <span className="inline-draft-title">
              {stage === 'clarify' ? '产品需求草案' : '技术方案草案'}
            </span>
            <span className={`pill ${isActiveLatest && isStageFrozen ? 'success' : 'accent'}`}>
              {badgeText}
            </span>
            {stage === 'clarify' && cDraft?.imported && (
              <span className="tag" title="由外部 Markdown / PRD 直接导入，可直接冻结或交由 AI 清洗一轮">
                外部导入原文
              </span>
            )}
            {isInvalidFallback && (
              <span className="tag warn" title="模型只返回了执行说明，没有产出有效草案">
                未产出有效草案
              </span>
            )}
            {!isInvalidFallback &&
              ((stage === 'clarify' && cDraft?.fallback_parsed) ||
              (stage === 'plan' && pDraft?.fallback_parsed)) && (
              <span className="tag warn" title="模型直接输出了 Markdown 正文，平台已自动兼容承接为草案">
                兼容文本解析
              </span>
            )}
          </div>

          <div className="inline-draft-head-right">
            {canInteract && (
              <>
                {questions.length > 0 && (
                  <span
                    className={`decision-progress-pill tabular-nums ${
                      selectedEntries.length === questions.length ? 'complete' : ''
                    }`}
                  >
                    决策 {selectedEntries.length}/{questions.length}
                  </span>
                )}
                {stage === 'clarify' && acs.length > 0 && (
                  <span
                    className={`decision-progress-pill tabular-nums ${
                      unconfirmedACCount === 0 ? 'complete' : ''
                    }`}
                  >
                    场景 {confirmedACCount}/{acs.length}
                  </span>
                )}
              </>
            )}
            {!isActiveLatest && (
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setExpandedOldDraftIds((prev) => ({ ...prev, [att.id]: false }))}
              >
                收起旧版
              </button>
            )}
          </div>
        </div>

        {isInvalidFallback && (
          <div className="invalid-draft-alert" role="alert">
            <div className="invalid-draft-title">
              <AlertCircle size={14} />
              <span>{stage === 'clarify' ? '本轮未成功写入有效需求草案' : '本轮未成功写入有效技术方案'}</span>
            </div>
            <p className="invalid-draft-sub">以下仅是模型返回的执行说明，不能直接定稿：</p>
            {invalidNoteText && <pre className="invalid-draft-note">{invalidNoteText}</pre>}
          </div>
        )}

        {/* ================= PRODUCT REQUIREMENT BODY ================= */}
        {!isInvalidFallback && stage === 'clarify' && cDraft && (
          <div className="inline-draft-body">
            {/* 1. Free-form Markdown Requirement Body (compatible with both Markdown-first & legacy 4-block drafts) */}
            <div className={`inline-draft-block ${clarifyDiff.body ? 'updated' : ''}`}>
              <div className="inline-block-head">
                <span>需求正文</span>
                <div className="inline-block-actions">
                  {clarifyDiff.body && <span className="pill running">本轮更新</span>}
                  {canInteract && (
                    <button
                      type="button"
                      className="inline-revise-btn"
                      onClick={() => appendToInput('关于需求正文，请调整：')}
                    >
                      修订
                    </button>
                  )}
                </div>
              </div>
              {clarifyMd ? (
                <div className="inline-draft-markdown">
                  <MarkdownRenderer content={clarifyMd} />
                </div>
              ) : (
                <p className="draft-text muted">待补充需求说明</p>
              )}
            </div>

            {/* 2. Interactive Acceptance Scenarios (ALL rows clickable & persistent!) */}
            <div className={`inline-draft-block ${clarifyDiff.scenarios ? 'updated' : ''}`}>
              <div className="inline-block-head">
                <span>
                  验收场景 ({acs.length})
                  {canInteract && unconfirmedACCount > 0 && (
                    <span className="muted" style={{ fontWeight: 400, marginLeft: 6 }}>
                      点击条目勾选确认（还有 {unconfirmedACCount} 条待确认）
                    </span>
                  )}
                </span>
                <div className="inline-block-actions">
                  {clarifyDiff.scenarios && <span className="pill running">本轮更新</span>}
                  {canInteract && unconfirmedACCount > 0 && (
                    <button type="button" className="link-btn" onClick={confirmAllACs}>
                      全部确认
                    </button>
                  )}
                </div>
              </div>
              {acs.length > 0 ? (
                <div className="scenario-list">
                  {acs.map((ac, acIdx) => {
                    const acKey = ac.id || ac.text
                    const isInferred = ac.source === 'inferred'
                    const frozenChecked =
                      ac.id && ac.id in frozenACConfirmedMap
                        ? frozenACConfirmedMap[ac.id]
                        : ac.text in frozenACConfirmedMap
                          ? frozenACConfirmedMap[ac.text]
                          : Boolean(ac.confirmed)
                    const isChecked = isActiveLatest
                      ? isStageFrozen
                        ? frozenChecked
                        : Boolean(confirmedACMap[acKey])
                      : Boolean(ac.confirmed || !isInferred)
                    return (
                      <div
                        key={acKey || acIdx}
                        className={`scenario-row-interactive ${canInteract ? 'clickable' : ''} ${
                          isChecked ? 'checked' : 'pending'
                        }`}
                        onClick={() => canInteract && toggleACConfirmed(acKey)}
                      >
                        <button
                          type="button"
                          className={`scenario-check-btn ${isChecked ? 'checked' : ''}`}
                          disabled={!canInteract}
                          aria-pressed={isChecked}
                          aria-label={isChecked ? '已确认纳入验收' : '点击确认纳入验收'}
                          onClick={(e) => {
                            e.stopPropagation()
                            if (canInteract) toggleACConfirmed(acKey)
                          }}
                        >
                          {isChecked && <Check size={10} strokeWidth={3} />}
                        </button>
                        <div className="scenario-text-wrap">
                          <span className="scenario-text">{ac.text}</span>
                        </div>
                        <div className="scenario-item-right">
                          {isInferred && !isStageFrozen && (
                            <span className={`tag ${isChecked ? 'ok' : 'warn'}`}>
                              {isChecked ? '已确认' : 'AI 补充'}
                            </span>
                          )}
                          {canInteract && (
                            <button
                              type="button"
                              className="scenario-revise-btn"
                              title="引用此条验收场景到对话修改"
                              onClick={(e) => {
                                e.stopPropagation()
                                appendToInput(`关于验收场景「${ac.text}」，请调整为：`)
                              }}
                            >
                              修订
                            </button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              ) : (
                <div className="muted" style={{ fontSize: 12 }}>待补充业务验收表现</div>
              )}
            </div>

            {/* 4. Vertical Structured Pending Decisions RIGHT INSIDE the same Draft Card! */}
            {canInteract && questions.length > 0 && (
              <div className="inline-draft-block decision-zone">
                <div className="inline-block-head" style={{ marginBottom: 10 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                    <ListChecks size={13} style={{ color: 'var(--accent)' }} />
                    <span style={{ color: 'var(--ink)' }}>待拍板决策</span>
                    <span
                      className={`decision-progress-pill tabular-nums ${
                        selectedEntries.length === questions.length ? 'complete' : ''
                      }`}
                    >
                      已选 {selectedEntries.length}/{questions.length}
                    </span>
                  </div>
                  <div className="inline-block-actions">
                    {selectedEntries.length > 0 && (
                      <button
                        type="button"
                        className="btn ghost xs"
                        disabled={sending || isRunning}
                        onClick={clearAllSelections}
                      >
                        <RotateCcw size={11} />
                        <span>重置</span>
                      </button>
                    )}
                    {questions.some((q) => Boolean(resolveRecommended(q))) &&
                      selectedEntries.length < questions.length && (
                        <button
                          type="button"
                          className="link-btn"
                          disabled={sending || isRunning}
                          onClick={selectAllRecommended}
                        >
                          一键选推荐
                        </button>
                      )}
                  </div>
                </div>

                <div className="inline-decision-list">
                  {questions.map((q, qIdx) => {
                    const ans = (selectedAnswers[q.id] ?? q.answer ?? '').trim()
                    return (
                      <div
                        key={q.id}
                        className={`decision-q-card ${ans ? 'answered' : ''}`}
                      >
                        <div className="decision-q-head">
                          <span className="decision-q-num tabular-nums">
                            {String(qIdx + 1).padStart(2, '0')}
                          </span>
                          <div className="decision-q-prompt">{q.prompt}</div>
                          <div className="decision-q-badges">
                            {ans ? (
                              <span className="tag ok">
                                <Check size={10} />
                                已选
                              </span>
                            ) : q.required ? (
                              <span className="tag warn">必答</span>
                            ) : (
                              <span className="tag">可选</span>
                            )}
                          </div>
                        </div>
                        {renderVerticalQuestionOptions(q)}
                      </div>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        {/* ================= TECHNICAL PLAN BODY ================= */}
        {!isInvalidFallback && stage === 'plan' && pDraft && (
          <div className="inline-draft-body">
            {/* 1. Free-form Markdown Technical Plan Body (compatible with both plan_markdown & legacy fields) */}
            <div className={`inline-draft-block ${planDiff.body ? 'updated' : ''}`}>
              <div className="inline-block-head">
                <span>技术方案正文</span>
                <div className="inline-block-actions">
                  {planDiff.body && <span className="pill running">本轮更新</span>}
                  {canInteract && (
                    <button
                      type="button"
                      className="inline-revise-btn"
                      onClick={() => appendToInput('关于技术方案，请调整：')}
                    >
                      修订
                    </button>
                  )}
                </div>
              </div>
              {planMd ? (
                <div className="inline-draft-markdown">
                  <MarkdownRenderer content={planMd} />
                </div>
              ) : (
                <p className="draft-text muted">待补充技术方案内容</p>
              )}
            </div>

            {editedPlan && editedPlan.nodes.length > 0 && (() => {
              const nodes = editedPlan.nodes
              const selectableSOPs = implementTemplates.filter(
                (t) => (t.sopKey || 'default') !== '_final_gate',
              )
              const hasFinalGate = implementTemplates.some(
                (t) => (t.sopKey || 'default') === '_final_gate',
              )
              const repoList = project?.repos ?? []
              const primaryRepo = repoList.find((repo) => repo.primary)?.name || repoList[0]?.name
              const showSimple =
                nodes.length === 1 &&
                !nodes[0].forEach &&
                !nodes[0].loop &&
                nodes[0].kind !== 'checkpoint' &&
                repoList.length <= 1
              const editablePlan = canInteract && !isStageFrozen

              const updateNode = (idx: number, patch: Partial<PlanNodeSpec>) => {
                setEditedPlan((prev) => {
                  if (!prev) return prev
                  const next = prev.nodes.map((item, i) =>
                    i === idx ? { ...item, ...patch } : item,
                  )
                  return { ...prev, nodes: next }
                })
              }
              const removeNode = (id: string) => {
                setEditedPlan((prev) => {
                  if (!prev || prev.nodes.length <= 1) return prev
                  const next = prev.nodes
                    .filter((item) => item.id !== id)
                    .map((item) => ({
                      ...item,
                      needs: item.needs?.filter((d) => d !== id),
                    }))
                  return { ...prev, nodes: next }
                })
              }

              if (showSimple && selectableSOPs.length <= 1) {
                return null
              }

              if (showSimple) {
                const n0 = nodes[0]
                return (
                  <div className="inline-draft-block" style={{ padding: '10px 14px' }}>
                    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10, flexWrap: 'wrap' }}>
                      <span style={{ fontSize: 12.5, fontWeight: 550 }}>
                        开发实现模板
                        {hasFinalGate && <span className="tag" style={{ marginLeft: 8 }}>含最终门禁</span>}
                      </span>
                      <select
                        className="input"
                        style={{ width: 220, height: 30, fontSize: 12.5 }}
                        disabled={!editablePlan}
                        value={n0.sopKey || 'default'}
                        onChange={(e) => updateNode(0, { sopKey: e.target.value })}
                      >
                        {selectableSOPs.map((t) => {
                          const k = t.sopKey || 'default'
                          return (
                            <option key={k} value={k}>
                              {k === 'default' ? '默认模板 (default)' : `${t.name} (${k})`}
                            </option>
                          )
                        })}
                      </select>
                    </div>
                  </div>
                )
              }

              const batches = computePlanBatchesTS(nodes)
              const grouped = new Map<number, { node: PlanNodeSpec; idx: number }[]>()
              nodes.forEach((node, idx) => {
                const bIdx = batches[node.id] ?? 0
                if (!grouped.has(bIdx)) grouped.set(bIdx, [])
                grouped.get(bIdx)!.push({ node, idx })
              })
              const batchNums = Array.from(grouped.keys()).sort((a, b) => a - b)

              return (
                <div className="inline-draft-block">
                  {repoList.length > 1 && pDraft?.fallback_parsed && nodes.length === 1 && nodes[0].kind !== 'checkpoint' && (
                    <div className="callout warning" role="alert" style={{ marginBottom: 12 }}>
                      当前方案为纯文本兜底解析，仅生成了单个默认工作包，实际只会执行所选的单一仓库。跨仓协同请调整工作包及仓库，或让 AI 重新输出结构化分工。
                    </div>
                  )}
                  <div className="inline-block-head" style={{ marginBottom: 8 }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                      <span>分工计划（{nodes.length} 个工作包）</span>
                      {hasFinalGate && <span className="tag accent">末尾自动运行 _final_gate</span>}
                    </div>
                    {editedPlan.summary && (
                      <span className="muted" style={{ fontSize: 12 }}>{editedPlan.summary}</span>
                    )}
                  </div>
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                    {batchNums.map((bNum) => (
                      <div key={bNum} style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                        <div className="muted" style={{ fontSize: 11.5, fontWeight: 600 }}>
                          第 {bNum + 1} 批{grouped.get(bNum)!.length > 1 ? '（同批可并行）' : ''}
                        </div>
                        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: 8 }}>
                          {grouped.get(bNum)!.map(({ node, idx }) => {
                            const templateRepo = selectableSOPs.find(
                              (template) => (template.sopKey || 'default') === (node.sopKey || 'default'),
                            )?.targetRepo?.trim()
                            return (
                            <div
                              key={node.id}
                              className="surface-card"
                              style={{ padding: '10px 12px', display: 'flex', flexDirection: 'column', gap: 6 }}
                            >
                              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 6 }}>
                                <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                                  <strong style={{ fontSize: 13 }}>{node.title || node.id}</strong>
                                  <code className="mono muted-3" style={{ fontSize: 11 }}>{node.id}</code>
                                </div>
                                {editablePlan && nodes.length > 1 && (
                                  <button
                                    type="button"
                                    className="icon-btn"
                                    title="移除工作包"
                                    onClick={() => removeNode(node.id)}
                                  >
                                    <X size={12} />
                                  </button>
                                )}
                              </div>
                              {node.objective && (
                                <div className="muted" style={{ fontSize: 12, lineHeight: 1.4 }}>
                                  {node.objective}
                                </div>
                              )}
                              <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center' }}>
                                {node.kind === 'checkpoint' ? (
                                  <span className="pill warning">人工卡点</span>
                                ) : (
                                  <select
                                    className="input"
                                    style={{ width: 'auto', minWidth: 120, height: 26, fontSize: 11.5, padding: '2px 6px' }}
                                    disabled={!editablePlan || selectableSOPs.length === 0}
                                    value={node.sopKey || 'default'}
                                    onChange={(e) => updateNode(idx, { sopKey: e.target.value })}
                                  >
                                    {selectableSOPs.map((t) => {
                                      const k = t.sopKey || 'default'
                                      return (
                                        <option key={k} value={k}>
                                          {k === 'default' ? '默认模板' : `${t.name} (${k})`}
                                        </option>
                                      )
                                    })}
                                  </select>
                                )}
                                {node.kind !== 'checkpoint' && repoList.length > 1 && (
                                  <select
                                    className="input"
                                    style={{ width: 'auto', minWidth: 100, height: 26, fontSize: 11.5, padding: '2px 6px' }}
                                    disabled={!editablePlan}
                                    value={node.repoKey || ''}
                                    onChange={(e) => updateNode(idx, { repoKey: e.target.value })}
                                  >
                                    <option value="">{templateRepo ? `模板默认仓库: ${templateRepo}` : `默认主仓库: ${primaryRepo}`}</option>
                                    {repoList.map((r) => (
                                      <option key={r.name} value={r.name}>
                                        仓库: {r.name}
                                      </option>
                                    ))}
                                  </select>
                                )}
                                {node.forEach && <span className="tag">批处理</span>}
                                {node.loop && <span className="tag">循环≤{node.loop.maxIterations ?? 3}次</span>}
                                {node.when && <span className="tag">条件分支</span>}
                                {(node.needs?.length ?? 0) > 0 && (
                                  <span className="muted-3" style={{ fontSize: 11 }}>
                                    依赖: {node.needs!.join(', ')}
                                  </span>
                                )}
                              </div>
                            </div>
                            )
                          })}
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )
            })()}

            {canInteract && questions.length > 0 && (
              <div className="inline-draft-block decision-zone">
                <div className="inline-block-head" style={{ marginBottom: 10 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                    <ListChecks size={13} style={{ color: 'var(--accent)' }} />
                    <span style={{ color: 'var(--ink)' }}>待拍板技术取舍</span>
                    <span
                      className={`decision-progress-pill tabular-nums ${
                        selectedEntries.length === questions.length ? 'complete' : ''
                      }`}
                    >
                      已选 {selectedEntries.length}/{questions.length}
                    </span>
                  </div>
                  <div className="inline-block-actions">
                    {selectedEntries.length > 0 && (
                      <button type="button" className="btn ghost xs" onClick={clearAllSelections}>
                        <RotateCcw size={11} />
                        <span>重置</span>
                      </button>
                    )}
                    {questions.some((q) => Boolean(resolveRecommended(q))) &&
                      selectedEntries.length < questions.length && (
                        <button type="button" className="link-btn" onClick={selectAllRecommended}>
                          一键选推荐
                        </button>
                      )}
                  </div>
                </div>

                <div className="inline-decision-list">
                  {questions.map((q, qIdx) => {
                    const ans = (selectedAnswers[q.id] ?? q.answer ?? '').trim()
                    return (
                      <div key={q.id} className={`decision-q-card ${ans ? 'answered' : ''}`}>
                        <div className="decision-q-head">
                          <span className="decision-q-num tabular-nums">
                            {String(qIdx + 1).padStart(2, '0')}
                          </span>
                          <div className="decision-q-prompt">{q.prompt}</div>
                          <div className="decision-q-badges">
                            {ans ? (
                              <span className="tag ok">
                                <Check size={10} />
                                已选
                              </span>
                            ) : q.required ? (
                              <span className="tag warn">必答</span>
                            ) : (
                              <span className="tag">可选</span>
                            )}
                          </div>
                        </div>
                        {renderVerticalQuestionOptions(q)}
                      </div>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        {/* ================= INLINE CARD FOOTER CTA (LATEST ROUND ONLY) ================= */}
        {isActiveLatest && stage === 'clarify' && isStageFrozen && currentOwner && (
          <div className="frozen-owner"><CheckCircle2 size={14} />已派发给 {currentOwner.displayName}</div>
        )}
        {isActiveLatest && !readOnly && (
          <div className="inline-draft-foot">
            {!isInvalidFallback && !isStageFrozen && users.some((user) => !user.disabled) && (
              <div className="stage-handoff-row">
                <span>{stage === 'clarify' ? '定稿后派发给' : '批准后派发给'}</span>
                <MemberSelect label={stage === 'clarify' ? '定稿后派发给' : '批准后派发给'} users={users}
                  value={nextOwner} onChange={setChosenOwner} placement="top" disabled={confirming || isRunning}
                  emptyLabel={presetMember ? `沿用预设 · ${presetMember.displayName}` : currentOwner ? `保留当前处理人 · ${currentOwner.displayName}` : '未指派'} />
                <input className="input" aria-label="交接备注" value={handoffNote} onChange={(e) => setHandoffNote(e.target.value)}
                  disabled={confirming || isRunning} placeholder="交接备注（可选，例如重点关注边界或接口）" />
              </div>
            )}
            {!isStageFrozen && unansweredRequiredCount > 0 && <p role="status">还有 {unansweredRequiredCount} 项必答决策待回答</p>}
            {confirmError && <p className="form-error" role="alert">{confirmError}</p>}
            {isInvalidFallback && !isStageFrozen && (
              <div className="inline-foot-bar">
                <div className="inline-foot-status">需要重新生成一版有效草案后才能继续</div>
                <div className="inline-foot-actions">
                  <button
                    type="button"
                    className="btn secondary sm"
                    disabled={isRunning}
                    onClick={() => onOpenRetry(stage)}
                  >
                    <RefreshCw size={12} />
                    <span>换模型重跑</span>
                  </button>
                  <button
                    type="button"
                    className="btn primary sm"
                    disabled={regenerating || isRunning}
                    onClick={() => void handleRegenerateInvalidDraft()}
                  >
                    <Sparkles size={13} />
                    <span>{regenerating ? '正在重新生成…' : '重新生成'}</span>
                  </button>
                </div>
              </div>
            )}

            {!isInvalidFallback && stage === 'clarify' && !isStageFrozen && (
              selectedEntries.length > 0 ? (
                <>
                  <div className="inline-foot-bar">
                  <div className="inline-foot-status accent">
                    已选 {selectedEntries.length} 项决策，建议先融合生成新版草案
                  </div>
                  <div className="inline-foot-actions">
                    <button
                      type="button"
                      className="btn secondary sm"
                      disabled={unansweredRequiredCount > 0 || confirming || isRunning}
                      onClick={() => void handleConfirm()}
                    >
                      <span>{confirming ? '定稿冻结中…' : '附带决策定稿并交接'}</span>
                    </button>
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={sending || isRunning}
                      onClick={() => void handleSend()}
                    >
                      <Sparkles size={13} />
                      <span>{sending ? '正在更新草案…' : '按所选更新草案'}</span>
                    </button>
                  </div>
                </div>
              </>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div className="inline-foot-bar">
                    <div className="inline-foot-status">
                      {latestACs.length > 0
                        ? `已确认 ${confirmedACCount}/${latestACs.length} 条验收场景${confirmedACCount === 0 ? '（将按未确认状态交接）' : ''}`
                        : cDraft?.imported
                          ? '外部导入原文尚未拆分验收场景，建议先 AI 清洗一轮或直接冻结'
                          : '暂未列出验收场景'}
                      {unansweredRequiredCount === 0 && unansweredQuestionsCount > 0 ? ` · ${unansweredQuestionsCount} 项决策未选（不阻断冻结）` : ''}
                    </div>
                    <div className="inline-foot-actions">
                      {(cDraft?.imported || cDraft?.fallback_parsed) && (
                        <button
                          type="button"
                          className="btn secondary sm"
                          disabled={sending || isRunning}
                          onClick={() => void handleSend(IMPORT_CLEANSE_PROMPT)}
                        >
                          <Sparkles size={13} />
                          <span>{sending ? '正在清洗梳理…' : 'AI 清洗梳理一轮'}</span>
                        </button>
                      )}
                      {reviewStatus && !reviewStatus.running && (reviewStatus.failed || reviewStatus.blockingCount > 0) && (
                        <button
                          type="button"
                          className="btn secondary sm"
                          style={{ color: 'var(--danger)', borderColor: 'var(--danger)' }}
                          onClick={() => onInspectExtraStep?.(reviewStatus.stepKey)}
                        >
                          <AlertCircle size={12} />
                          <span>
                            {reviewStatus.blockingCount > 0
                              ? `${reviewStatus.blockingCount} 个阻塞项 · 查看`
                              : `${reviewStatus.stepName}未通过 · 查看`}
                          </span>
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={unansweredRequiredCount > 0 || confirming || isRunning || Boolean(reviewStatus?.running)}
                        onClick={() => void handleConfirm()}
                      >
                        <Check size={13} />
                        <span>
                          {reviewStatus?.running
                            ? `等待「${reviewStatus.stepName}」…`
                            : confirming
                              ? '正在定稿冻结…'
                              : `确认需求定稿 · 交接${nextStage?.name ?? '技术方案'}`}
                        </span>
                      </button>
                    </div>
                  </div>
                </div>
              )
            )}

            {stage === 'clarify' && isStageFrozen && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                <div className="inline-foot-bar">
                  <div className="draft-foot-frozen">
                    <CheckCircle2 size={14} style={{ color: 'var(--ok)', flexShrink: 0 }} />
                    <span>口径 v{task.agreementVersion} 已定稿，随时可在下方继续修订</span>
                  </div>
                  {onCopyTaskLink && (
                    <button type="button" className="btn secondary sm" onClick={onCopyTaskLink}>
                      {copyLinkState === 'copied' ? <Check size={13} /> : <Link2 size={13} />}
                      <span>
                        {copyLinkState === 'copied'
                          ? '已复制交接链接'
                          : copyLinkState === 'failed'
                            ? '复制失败'
                            : '复制交接链接'}
                      </span>
                    </button>
                  )}
                  {effectiveRepoPath && (
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isRunning}
                      onClick={() => void onAdvanceToPlan(latestAttempt?.id)}
                    >
                      <span>发起{nextStage?.name ?? '技术方案'}</span>
                      <ArrowUpRight size={13} />
                    </button>
                  )}
                </div>
                {!effectiveRepoPath && (
                  <div className="bind-repo-box">
                    <label className="field-label" style={{ marginTop: 0 }}>
                      该项目尚未绑定代码仓库，填完即可进入技术方案
                    </label>
                    <div style={{ display: 'flex', gap: 8 }}>
                      <input
                        className="field-input"
                        value={bindRepoInput}
                        onChange={(e) => setBindRepoInput(e.target.value)}
                        placeholder="/Users/.../your-repo"
                      />
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={!bindRepoInput.trim() || bindingRepo}
                        onClick={() => void handleBindAndPlan()}
                      >
                        <FolderGit2 size={13} />
                        <span>{bindingRepo ? '绑定中…' : '绑定并出方案'}</span>
                      </button>
                    </div>
                  </div>
                )}
              </div>
            )}

            {!isInvalidFallback && stage === 'plan' && !isStageFrozen && (
              selectedEntries.length > 0 ? (
                <>
                  <div className="inline-foot-bar">
                    <div className="inline-foot-status accent">
                      已选 {selectedEntries.length} 项技术确认决策
                    </div>
                    <div className="inline-foot-actions">
                      <button
                        type="button"
                        className="btn secondary sm"
                        disabled={unansweredRequiredCount > 0 || confirming || isRunning}
                        onClick={() => void handleConfirm()}
                      >
                        <span>{confirming ? '启动中…' : '直接批准当前方案'}</span>
                      </button>
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={sending || isRunning}
                        onClick={() => void handleSend()}
                      >
                        <Sparkles size={13} />
                        <span>{sending ? '更新中…' : '按所选更新方案'}</span>
                      </button>
                    </div>
                  </div>
                </>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div className="inline-foot-bar">
                    <div className="plan-workspace-row" style={{ marginBottom: 0, flex: 1, minWidth: 0 }}>
                      {run.worktreeBranch?.startsWith('ap/') ? (
                        <span className="plan-workspace-path" title={effectiveRepoPath}>
                          <FolderGit2 size={12} style={{ flexShrink: 0 }} />
                          <code className="mono">{effectiveRepoPath}</code>
                          {` (${run.worktreeBranch})`}
                        </span>
                      ) : (
                        <WorkspaceModePicker
                          size="sm"
                          placement="top"
                          projectId={project?.id}
                          repoPath={project?.repoPath || effectiveRepoPath}
                          mode={workspaceMode}
                          worktreePath={existingWorktreePath}
                          disabled={isRunning || confirming}
                          onChange={({ mode: nextMode, worktreePath: nextWt }) => {
                            setWorkspaceMode(nextMode)
                            setExistingWorktreePath(nextWt)
                          }}
                        />
                      )}
                    </div>
                    <div className="inline-foot-actions">
                      {hasClarifyStage && onReturnToClarify && !showReturnClarify && (
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={isRunning || confirming}
                          onClick={() => {
                            setShowReturnClarify(true)
                          }}
                        >
                          <RotateCcw size={12} />
                          <span>需求有冲突？退回澄清</span>
                        </button>
                      )}
                      {reviewStatus && !reviewStatus.running && (reviewStatus.failed || reviewStatus.blockingCount > 0) && (
                        <button
                          type="button"
                          className="btn secondary sm"
                          style={{ color: 'var(--danger)', borderColor: 'var(--danger)' }}
                          onClick={() => onInspectExtraStep?.(reviewStatus.stepKey)}
                        >
                          <AlertCircle size={12} />
                          <span>
                            {reviewStatus.blockingCount > 0
                              ? `${reviewStatus.blockingCount} 个阻塞项 · 查看`
                              : `${reviewStatus.stepName}未通过 · 查看`}
                          </span>
                        </button>
                      )}
                      <button
                        type="button"
                        className={showReturnClarify ? 'btn secondary sm' : 'btn primary sm'}
                        disabled={
                          unansweredRequiredCount > 0 ||
                          showReturnClarify ||
                          confirming ||
                          isRunning ||
                          Boolean(reviewStatus?.running) ||
                          (workspaceMode === 'existing_worktree' && !existingWorktreePath.trim())
                        }
                        onClick={() => void handleConfirm()}
                      >
                        <Check size={13} />
                        <span>
                          {reviewStatus?.running
                            ? `等待「${reviewStatus.stepName}」…`
                            : confirming
                              ? '正在启动编码…'
                              : `确认冻结并进入${nextStage?.name ?? '开发实现'}`}
                        </span>
                      </button>
                    </div>
                  </div>
                  {hasClarifyStage && onReturnToClarify && showReturnClarify && (
                    <div className="stage-inline-confirm return-clarify">
                      <div style={{ flex: 1, minWidth: 220, display: 'flex', flexDirection: 'column', gap: 6 }}>
                        <span style={{ fontWeight: 500 }}>
                          退回「需求澄清」重新对齐边界（技术方案当前轮次将标为已过期）：
                        </span>
                        <textarea
                          className="field-textarea"
                          style={{ minHeight: 60 }}
                          value={returnReason}
                          onChange={(e) => setReturnReason(e.target.value)}
                          placeholder="例如：读取源码后发现现有权限模型不支持按部门隔离，需要重新确认需求范围…"
                        />
                      </div>
                      <div className="inline-foot-actions">
                        <button
                          type="button"
                          className="btn secondary sm"
                          onClick={() => {
                            setShowReturnClarify(false)
                            setReturnReason('')
                          }}
                        >
                          取消
                        </button>
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={!returnReason.trim() || returning || isRunning}
                          onClick={async () => {
                            setReturning(true)
                            try {
                              await onReturnToClarify(returnReason.trim())
                              setShowReturnClarify(false)
                              setReturnReason('')
                            } finally {
                              setReturning(false)
                            }
                          }}
                        >
                          {returning ? '正在退回…' : '确认退回澄清'}
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              )
            )}
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="alignment-shell">
      {/* Unified Single-Column Conversational Alignment Canvas (Draft + ACs + Decisions inline!) */}
      <div className="align-single-pane">
        <div className="align-chat-scroll">
          <div className="align-chat-stream align-stream-wide">
            {activeAttempts.length === 0 && (
              <div className="align-user-row">
                <div className="align-user-eyebrow">你 · 初始需求</div>
                <div className="align-user-bubble">{task.businessSymptom}</div>
              </div>
            )}

            {activeAttempts.map((att, idx) => {
              const isTurnRunning = att.status === 'running'
              const isLatestCompleted = att.id === latestCompletedAttempt?.id

              const cPayload = stage === 'clarify' ? parsedByAttemptId.clarifyMap[att.id] ?? null : null
              const prevAtt = idx > 0 ? activeAttempts[idx - 1] : undefined
              const prevCPayload =
                stage === 'clarify' && prevAtt ? parsedByAttemptId.clarifyMap[prevAtt.id] ?? null : null
              const pPayload = stage === 'plan' ? parsedByAttemptId.planMap[att.id] ?? null : null
              const prevPPayload =
                stage === 'plan' && prevAtt ? parsedByAttemptId.planMap[prevAtt.id] ?? null : null

              const aiReplyText =
                cPayload?.assistant_reply ||
                pPayload?.assistant_reply ||
                cPayload?.restatement ||
                pPayload?.summary ||
                ''
              const isInvalidFallbackAtt =
                stage === 'clarify'
                  ? isInvalidFallbackClarifyDraft(cPayload, att)
                  : isInvalidFallbackPlanDraft(pPayload)
              const usageText = formatUsage(att)
              const hasKnownUsage = !usageText.includes('未知')

              const isImportedTurn = att.resolvedProvider === 'import' || Boolean(cPayload?.imported)
              const userPromptText =
                idx === 0
                  ? isImportedTurn
                    ? ''
                    : att.promptOverride ||
                      (stage === 'clarify'
                        ? task.businessSymptom
                        : !clarifySkipped && task.agreementVersion > 0
                          ? `请阅读仓库源码，基于已冻结的产品需求（口径 v${task.agreementVersion}）分析技术边界与施工方案。`
                          : task.agreement.specMarkdown
                            ? '请阅读仓库源码，基于已导入的需求文档分析技术边界与施工方案。'
                            : task.businessSymptom || '请阅读仓库源码，结合任务背景分析技术边界与施工方案。')
                  : att.promptOverride

              return (
                <div key={att.id} className="align-turn">
                  {userPromptText && (
                    <div className="align-user-row">
                      <div className="align-user-eyebrow">
                        {idx === 0
                          ? stage === 'clarify'
                            ? '你 · 原始需求'
                            : '研发起点'
                          : `你 · 第 ${idx + 1} 轮修订`}
                      </div>
                      <div className="align-user-bubble">{userPromptText}</div>
                    </div>
                  )}

                  <div className={`align-ai-turn ${att.status === 'failed' ? 'failed' : ''}`}>
                    <div className="align-ai-meta">
                      <span className={`align-ai-avatar ${isImportedTurn ? 'import' : stage}`}>
                        {isImportedTurn ? <FileText size={12} /> : <Sparkles size={12} />}
                      </span>
                      <span className="align-ai-name">
                        {isImportedTurn ? '外部需求导入' : stage === 'clarify' ? '产品需求助手' : '技术架构助手'}
                      </span>
                      {att.status === 'failed' ? (
                        <span className="align-ai-ver failed tabular-nums">尝试 #{idx + 1} · 失败</span>
                      ) : (
                        <span className="align-ai-ver tabular-nums">草案 v{idx + 1}</span>
                      )}
                      {isImportedTurn && task.externalRef?.url && (
                        <a
                          href={task.externalRef.url}
                          target="_blank"
                          rel="noreferrer"
                          className="align-ai-meta-right link-btn"
                          style={{ display: 'inline-flex', alignItems: 'center', gap: 3 }}
                        >
                          <span>查看原文档</span>
                          <ArrowUpRight size={11} />
                        </a>
                      )}
                      {!isImportedTurn && !isTurnRunning && (att.durationMs ?? 0) > 0 && (
                        <span className="align-ai-meta-right tabular-nums">
                          {formatModelLabel(att.resolvedProvider, att.resolvedModel)} · {formatDuration(att.durationMs)}
                        </span>
                      )}
                    </div>

                    <div className="align-ai-body">
                      {/* Antigravity/Codex progressive disclosure: live thinking & tool timeline ABOVE response/draft */}
                      {!isImportedTurn && (
                        <AlignmentAttemptTimeline
                          attemptId={att.id}
                          liveEvents={liveEvents}
                          onNotify={onNotify}
                          running={isTurnRunning}
                          elapsedSec={isTurnRunning ? elapsedSec : undefined}
                          totalDurationMs={att.durationMs}
                          modelLabel={formatModelLabel(att.resolvedProvider, att.resolvedModel)}
                          usageText={hasKnownUsage ? usageText : undefined}
                          emptyRunningLabel={
                            stage === 'clarify'
                              ? '正在思考产品需求、边界与验收场景…'
                              : '正在只读核对仓库源码与技术边界…'
                          }
                        />
                      )}

                      {att.status === 'failed' ? (
                        <div className="align-error-card">
                          <div className="align-error-row">
                            <AlertCircle size={15} />
                            <span>{att.errorMessage || '本轮执行失败'}</span>
                          </div>
                          {!readOnly && (
                            <div className="align-error-actions">
                              <button
                                type="button"
                                className="btn secondary sm"
                                onClick={() => onOpenRetry(stage)}
                              >
                                <RefreshCw size={12} />
                                <span>换模型或重跑本轮</span>
                              </button>
                              {idx === activeAttempts.length - 1 &&
                                !isRunning &&
                                stage === 'plan' &&
                                hasClarifyStage &&
                                onReturnToClarify &&
                                !showReturnClarify && (
                                  <button
                                    type="button"
                                    className="btn ghost sm"
                                    onClick={() => {
                                      setShowReturnClarify(true)
                                    }}
                                  >
                                    <RotateCcw size={12} />
                                    <span>退回澄清</span>
                                  </button>
                                )}
                            </div>
                          )}
                          {!readOnly &&
                            idx === activeAttempts.length - 1 &&
                            stage === 'plan' &&
                            hasClarifyStage &&
                            onReturnToClarify &&
                            showReturnClarify && (
                              <div className="stage-inline-confirm return-clarify" style={{ width: '100%' }}>
                                <div style={{ flex: 1, minWidth: 220, display: 'flex', flexDirection: 'column', gap: 6 }}>
                                  <span style={{ fontWeight: 500 }}>
                                    退回「需求澄清」重新对齐边界（技术方案当前轮次将标为已过期）：
                                  </span>
                                  <textarea
                                    className="field-textarea"
                                    style={{ minHeight: 60 }}
                                    value={returnReason}
                                    onChange={(e) => setReturnReason(e.target.value)}
                                    placeholder="例如：读取源码后发现现有权限模型不支持按部门隔离，需要重新确认需求范围…"
                                  />
                                </div>
                                <div className="inline-foot-actions">
                                  <button
                                    type="button"
                                    className="btn secondary sm"
                                    onClick={() => {
                                      setShowReturnClarify(false)
                                      setReturnReason('')
                                    }}
                                  >
                                    取消
                                  </button>
                                  <button
                                    type="button"
                                    className="btn danger sm"
                                    disabled={!returnReason.trim() || returning || isRunning}
                                    onClick={async () => {
                                      setReturning(true)
                                      try {
                                        await onReturnToClarify(returnReason.trim())
                                        setShowReturnClarify(false)
                                        setReturnReason('')
                                      } finally {
                                        setReturning(false)
                                      }
                                    }}
                                  >
                                    {returning ? '正在退回…' : '确认退回澄清'}
                                  </button>
                                </div>
                              </div>
                            )}
                        </div>
                      ) : !isTurnRunning ? (
                        <>
                          {aiReplyText && !isInvalidFallbackAtt && (
                            <div className="align-ai-prose">
                              <MarkdownRenderer content={aiReplyText} />
                            </div>
                          )}

                          {/* Unified Inline Draft + Interactive ACs + Vertical Decision Card */}
                          {renderInlineDraftCard(
                            att,
                            idx,
                            isLatestCompleted && !runningThisStage,
                            cPayload,
                            prevCPayload,
                            pPayload,
                            prevPPayload,
                          )}
                        </>
                      ) : null}
                    </div>
                  </div>
                </div>
              )
            })}
            <div ref={chatBottomRef} />
          </div>
        </div>

        {/* Docked Floating Composer Card + Linked Selection Shelf */}
        {!readOnly && (
          <div className="align-composer-wrap">
            <div className="align-composer align-composer-wide">
              {selectedEntries.length > 0 && (
                <div className="align-composer-shelf">
                  <span className="align-shelf-label">
                    <ListChecks size={12} />
                    <span>已选 {selectedEntries.length} 项决策</span>
                  </span>
                  <div className="align-shelf-chips">
                    {selectedEntries.map((entry) => (
                      <span
                        key={entry.question.id}
                        className="align-shelf-chip"
                        title={`${entry.question.prompt}：${entry.answer}`}
                      >
                        <span className="align-shelf-chip-idx">Q{entry.index + 1}</span>
                        <span className="align-shelf-chip-val">{entry.answer}</span>
                        <button
                          type="button"
                          className="align-shelf-chip-rm"
                          aria-label={`取消 Q${entry.index + 1} 选择`}
                          onClick={() => clearAnswer(entry.question.id)}
                        >
                          <X size={10} />
                        </button>
                      </span>
                    ))}
                  </div>
                </div>
              )}

              <textarea
                ref={inputRef}
                className="align-composer-input"
                rows={2}
                value={inputText}
                onChange={(e) => setInputText(e.target.value)}
                onKeyDown={handleKeyDown}
                disabled={sending || isRunning}
                placeholder={
                  selectedEntries.length > 0
                    ? '可继续补充额外说明，按 Enter 将以上已选决策一并融合更新草案…'
                    : stage === 'clarify'
                      ? isStageFrozen
                        ? '需要修订已冻结的产品需求？输入修改意见将自动开启新一轮修订…'
                        : '补充背景、纠偏理解，或点击上方草案中的「修订」补充意见…（Enter 发送，Shift+Enter 换行）'
                      : '对技术方案提意见、补充约束或回应冲突点…（Enter 发送，Shift+Enter 换行）'
                }
              />
              <div className="align-composer-bar">
                <span className="align-composer-hint">
                  {selectedEntries.length > 0
                    ? `发送后将合并 ${selectedEntries.length} 项已选决策生成新版草案`
                    : !latestCompletedAttempt && activeAttempts[activeAttempts.length - 1]?.status === 'failed'
                      ? '本轮执行失败：可点击上方重跑，或输入补充约束重新生成'
                      : latestDraftInvalid
                        ? '可重新生成草案，也可先补充背景再发送'
                        : stage === 'clarify'
                        ? '可直接在上方卡片勾选验收场景与拍板决策，满意后点击确认冻结'
                        : '可在上方卡片审阅边界与步骤，满意后点击确认进入编码'}
                </span>
                <button
                  type="button"
                  className="btn primary sm"
                  disabled={!canSendComposer}
                  onClick={() => void handleSend()}
                >
                  <Send size={12} />
                  <span>
                    {sending
                      ? '发送中…'
                      : selectedEntries.length > 0 && !inputText.trim()
                        ? '应用决策更新草案'
                        : '发送修订'}
                  </span>
                </button>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
