import { useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertCircle,
  AlertTriangle,
  Bot,
  CheckCircle2,
  Clock,
  FileDiff,
  History,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  SlidersHorizontal,
  Terminal,
  X,
} from 'lucide-react'
import type {
  NodeAttempt,
  PlanNodeProgress,
  StageKey,
  StageProgress,
  StepProgress,
} from '../types'
import {
  formatDuration,
  formatModelLabel,
  formatRelativeTime,
  formatUsage,
  getAttemptStatusLabel,
  getPlanNodeStatusLabel,
  isStepWaitingForRerun,
  parseCheckerReport,
  parseClarifyPayload,
  parseImplementPayload,
  parsePlanPayload,
  parseReviewPayload,
  resolveClarifyMarkdown,
  resolvePlanMarkdown,
  type TimelineStep,
} from '../utils'
import { AgentActivityTimeline, summarizeTimeline } from './AgentActivityTimeline'
import { CheckerReportPanel } from './CheckerReportPanel'
import { MarkdownRenderer } from './MarkdownRenderer'
import { PopoverSelect } from './PopoverSelect'

export interface StepUpstreamHint {
  waitingStepName?: string
  waitingStepStatus?: string
  waitingPackages?: { title: string; status: string }[]
}

interface StepDetailCardProps {
  stage: StageProgress
  step: StepProgress
  attempt?: NodeAttempt
  attemptsForStep: NodeAttempt[]
  selectedAttemptId: string | null
  onSelectAttempt: (attemptId: string | null) => void
  timelineSteps: TimelineStep[]
  timelineRunning: boolean
  latestIsRunning?: boolean
  upstreamHint?: StepUpstreamHint
  planNode?: PlanNodeProgress
  hasWaitingUpstreamPackage?: boolean
  precedingAgentStep?: StepProgress
  downstreamStepNames: string[]
  aliases: string[]
  isRunRunning: boolean
  canRetryWhileRunning?: boolean
  frozenCheckCommands?: string[]
  latestCheckCommands?: string[]
  isTakeover?: boolean
  elapsedSec: number
  changedFileCount: number
  compactHeader?: boolean
  onOpenDiff: () => void
  onStartStage?: () => Promise<void>
  onNavigateStep?: (stepKey: string) => void
  onRetryStep: (input: {
    stageKey: StageKey
    stepKey: string
    stepName?: string
    planNodeKey?: string
    cascade: boolean
    modelAlias?: string
    promptOverride?: string
    latestCheckCommands?: string[]
  }) => Promise<void>
  onWaiveStep?: (input: {
    stageKey: StageKey
    stepKey: string
    planNodeKey?: string
    expectedAttemptId: string
    decisionMode?: 'accept_non_blocking' | 'waive'
    reason: string
  }) => Promise<void>
}

function stepKindLabel(kind: string): string {
  switch (kind) {
    case 'check':
      return '确定性检查'
    case 'review':
      return '异构审查'
    default:
      return 'Agent 执行'
  }
}

export function StepDetailCard({
  stage,
  step,
  attempt,
  attemptsForStep,
  selectedAttemptId,
  onSelectAttempt,
  timelineSteps,
  timelineRunning,
  latestIsRunning = false,
  upstreamHint,
  planNode,
  hasWaitingUpstreamPackage,
  precedingAgentStep,
  downstreamStepNames,
  aliases,
  isRunRunning,
  canRetryWhileRunning = false,
  frozenCheckCommands,
  latestCheckCommands,
  isTakeover = false,
  elapsedSec,
  changedFileCount,
  compactHeader = false,
  onOpenDiff,
  onStartStage,
  onNavigateStep,
  onRetryStep,
  onWaiveStep,
}: StepDetailCardProps) {
  const [composerOpen, setComposerOpen] = useState(false)
  const [waiveOpen, setWaiveOpen] = useState(false)
  const [waiveMode, setWaiveMode] = useState<'accept_non_blocking' | 'waive'>('waive')
  const [waiveReason, setWaiveReason] = useState('')
  const [targetUpstream, setTargetUpstream] = useState(false)
  const [cascadeInComposer, setCascadeInComposer] = useState(true)
  const [modelAlias, setModelAlias] = useState('')
  const [promptOverride, setPromptOverride] = useState('')
  const [busyAction, setBusyAction] = useState<string | null>(null)
  const [pendingStart, setPendingStart] = useState<{
    label: string
    at: number
    baselineSignature: string
  } | null>(null)
  const [startStalled, setStartStalled] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)
  const bodyRef = useRef<HTMLDivElement | null>(null)
  const waiveInputRef = useRef<HTMLTextAreaElement | null>(null)

  useEffect(() => {
    setComposerOpen(false)
    setWaiveOpen(false)
    setWaiveMode('waive')
    setWaiveReason('')
    setTargetUpstream(false)
    setCascadeInComposer(true)
    setModelAlias('')
    setPromptOverride('')
    setActionError(null)
  }, [stage.key, stage.activationId, planNode?.id, step.key])

  useEffect(() => {
    if (waiveOpen) {
      window.setTimeout(() => waiveInputRef.current?.focus(), 0)
    }
  }, [waiveOpen])

  useEffect(() => {
    setPendingStart(null)
    setStartStalled(false)
  }, [stage.key, stage.activationId, planNode?.id])

  const displayedAttempt = useMemo(() => {
    if (selectedAttemptId) {
      const found = attemptsForStep.find((a) => a.id === selectedAttemptId)
      if (found) return found
    }
    return attempt ?? attemptsForStep[attemptsForStep.length - 1]
  }, [selectedAttemptId, attemptsForStep, attempt])

  const displayedAttemptIndex = useMemo(() => {
    if (!displayedAttempt) return 0
    const idx = attemptsForStep.findIndex((a) => a.id === displayedAttempt.id)
    return idx >= 0 ? idx + 1 : attemptsForStep.length
  }, [displayedAttempt, attemptsForStep])

  const latestAttemptId = attempt?.id ?? attemptsForStep[attemptsForStep.length - 1]?.id
  const isLatestAttemptSelected = !displayedAttempt || displayedAttempt.id === latestAttemptId

  const checkReport = useMemo(
    () => (step.kind === 'check' ? parseCheckerReport(displayedAttempt?.artifactsJson) : null),
    [step.kind, displayedAttempt?.artifactsJson],
  )
  const implPayload = useMemo(
    () => (step.kind === 'agent' ? parseImplementPayload(displayedAttempt) : null),
    [step.kind, displayedAttempt],
  )
  const reviewPayload = useMemo(
    () => (step.kind === 'review' ? parseReviewPayload(displayedAttempt) : null),
    [step.kind, displayedAttempt],
  )
  const planPayload = useMemo(
    () => (step.kind === 'agent' && !implPayload ? parsePlanPayload(displayedAttempt) : null),
    [step.kind, implPayload, displayedAttempt],
  )
  const clarifyPayload = useMemo(
    () =>
      step.kind === 'agent' && !implPayload && !planPayload
        ? parseClarifyPayload(displayedAttempt)
        : null,
    [step.kind, implPayload, planPayload, displayedAttempt],
  )

  const stepsSignature = useMemo(
    () =>
      [
        stage.activationId || '',
        planNode?.id || '',
        planNode?.status || stage.status || '',
        ...stage.steps.map(
          (s) =>
            `${s.key}:${s.attemptCount}:${s.latestAttemptId ?? ''}:${s.status}:${s.stale ? '1' : '0'}`,
        ),
      ].join('|'),
    [stage.activationId, stage.status, stage.steps, planNode?.id, planNode?.status],
  )
  const stepsSignatureRef = useRef(stepsSignature)
  stepsSignatureRef.current = stepsSignature

  const isStepRunning = Boolean(
    !(isLatestAttemptSelected && step.stale) &&
      (timelineRunning ||
        (isLatestAttemptSelected &&
          (step.status === 'running' ||
            (isRunRunning && stage.activeStepKey === step.key && displayedAttempt?.status === 'running')))),
  )

  useEffect(() => {
    if (isStepRunning) {
      setPendingStart(null)
      setStartStalled(false)
      return
    }
    if (!pendingStart) return
    if (stepsSignature !== pendingStart.baselineSignature) {
      setPendingStart(null)
      setStartStalled(false)
      return
    }
    const timer = window.setTimeout(() => {
      setPendingStart(null)
      setStartStalled(true)
    }, 8000)
    return () => window.clearTimeout(timer)
  }, [pendingStart, isStepRunning, stepsSignature])

  const prevRunningRef = useRef(isStepRunning)
  useEffect(() => {
    if (prevRunningRef.current && !isStepRunning) {
      bodyRef.current?.scrollTo({ top: 0 })
    }
    prevRunningRef.current = isStepRunning
  }, [isStepRunning])

  useEffect(() => {
    bodyRef.current?.scrollTo({ top: 0 })
  }, [stage.key, stage.activationId, planNode?.id, step.key, selectedAttemptId])

  const currentStepIndex = stage.steps.findIndex((s) => s.key === step.key)
  const isWaitingRerun =
    !isStepRunning &&
    isLatestAttemptSelected &&
    currentStepIndex >= 0 &&
    isStepWaitingForRerun(stage.steps, currentStepIndex, {
      isRunRunning,
      parentStatus: planNode?.status || stage.status,
      hasWaitingUpstreamPackage,
    })
  const isEffectiveStale =
    !isStepRunning && isLatestAttemptSelected && step.stale && !isWaitingRerun

  const effectiveStatus = isStepRunning
    ? 'running'
    : displayedAttempt?.status || step.status
  const isBlockedOrFailed =
    !isStepRunning &&
    !(isLatestAttemptSelected && step.stale) &&
    (effectiveStatus === 'failed' || effectiveStatus === 'blocked')
  const isWaitingHuman =
    !isStepRunning &&
    !(isLatestAttemptSelected && step.stale) &&
    effectiveStatus === 'waiting_human'
  const isActionableBlocked = isBlockedOrFailed || isWaitingHuman
  const canRetryDuringRun = canRetryWhileRunning && isBlockedOrFailed && isLatestAttemptSelected
  const currentStageCheckCommands =
    frozenCheckCommands ?? checkReport?.commandResults?.map((result) => result.command)
  const hasUpdatedCheckCommands =
    stage.key === 'implement' &&
    planNode?.kind === 'sub_sop' &&
    !planNode.parentNodeKey &&
    !planNode.isForEachParent &&
    !planNode.isFinalGate &&
    !planNode.maxIterations &&
    step.kind === 'check' &&
    isBlockedOrFailed &&
    isLatestAttemptSelected &&
    Boolean(latestCheckCommands?.length) &&
    Boolean(currentStageCheckCommands?.length) &&
    JSON.stringify(currentStageCheckCommands) !== JSON.stringify(latestCheckCommands)
  const hasDownstream = downstreamStepNames.length > 0
  const isWaivedAttempt =
    !isStepRunning &&
    !isWaitingRerun &&
    !isEffectiveStale &&
    displayedAttempt?.gateVerdict === 'waived'
  const statusInfo = getAttemptStatusLabel(
    isEffectiveStale ? 'blocked' : effectiveStatus,
  )

  const reworkCount = step.effectiveReworkCount ?? 0
  const priorTotal = step.priorTotalCount ?? 0
  const priorResolved = step.priorResolvedCount ?? 0
  const allPriorResolved = priorTotal > 0 && priorResolved === priorTotal
  const currentBlockingCount =
    step.blockingIssueCount ?? reviewPayload?.blocking_issues?.length ?? 0
  const isArbitrationReview = Boolean(
    step.kind === 'review' &&
      isActionableBlocked &&
      (isWaitingHuman ||
        reworkCount >= 2 ||
        displayedAttempt?.gateVerdict === 'need_human' ||
        Boolean(step.needsArbitration)),
  )
  const isImplementBlockedOnHuman = Boolean(step.kind === 'agent' && isWaitingHuman)
  const isMultiRoundOrArbitration = Boolean(
    reworkCount >= 2 || isWaitingHuman || Boolean(step.needsArbitration),
  )
  const defaultWaiveMode: 'accept_non_blocking' | 'waive' = useMemo(() => {
    if (displayedAttempt?.gateVerdict === 'need_human' || Boolean(reviewPayload?.auto_escalated_from)) {
      return 'accept_non_blocking'
    }
    const items = reviewPayload?.blocking_items ?? []
    if (items.length > 0) {
      const hasP0OrP1 = items.some((it) => it.severity === 'P0' || it.severity === 'P1')
      return hasP0OrP1 ? 'waive' : 'accept_non_blocking'
    }
    const issues = reviewPayload?.blocking_issues ?? []
    if (issues.length === 0) return 'accept_non_blocking'
    const hasP0OrP1Prefix = issues.some((issue) => /\[?P[01]\]?/i.test(issue))
    return hasP0OrP1Prefix ? 'waive' : 'accept_non_blocking'
  }, [displayedAttempt?.gateVerdict, reviewPayload])
  const showMultiRoundAlert = Boolean(
    !isStepRunning &&
      !isWaitingRerun &&
      isLatestAttemptSelected &&
      step.kind === 'review' &&
      isActionableBlocked &&
      (isWaitingHuman || reworkCount >= 2 || allPriorResolved),
  )
  const isPrecedingLightModel = Boolean(
    precedingAgentStep &&
      (precedingAgentStep.modelAlias === 'fast' ||
        /flash/i.test(precedingAgentStep.resolvedModel || '')),
  )
  const showWaiveEntry = Boolean(
    stage.key === 'implement' &&
      step.kind === 'review' &&
      isActionableBlocked &&
      !isStepRunning &&
      !isWaitingRerun &&
      isLatestAttemptSelected &&
      onWaiveStep &&
      (displayedAttempt?.gateVerdict === 'rework' ||
        displayedAttempt?.gateVerdict === 'need_human') &&
      (step.canWaive || step.waiveDisabledReason),
  )
  const waivePreviewIssues = reviewPayload?.blocking_issues ?? []
  const failedACsInReview = (reviewPayload?.ac_coverage ?? []).filter((a) => a.status === 'failed')

  const canFixUpstream = Boolean(
    isActionableBlocked && (step.kind === 'check' || step.kind === 'review') && precedingAgentStep,
  )

  const activeTargetStep = targetUpstream && precedingAgentStep ? precedingAgentStep : step
  const activeTargetDownstream = useMemo(() => {
    if (targetUpstream && precedingAgentStep) {
      const idx = stage.steps.findIndex((s) => s.key === precedingAgentStep.key)
      return idx >= 0 ? stage.steps.slice(idx + 1).map((s) => s.name) : downstreamStepNames
    }
    return downstreamStepNames
  }, [targetUpstream, precedingAgentStep, stage.steps, downstreamStepNames])

  const activeSucceededDownstream = useMemo(() => {
    const idx = stage.steps.findIndex((s) => s.key === activeTargetStep.key)
    if (idx < 0) return []
    return stage.steps
      .slice(idx + 1)
      .filter((s) => s.attemptCount > 0 && s.status === 'succeeded' && !s.stale)
      .map((s) => s.name)
  }, [stage.steps, activeTargetStep.key])

  const aliasOptions = useMemo(
    () => [
      { value: '', label: `沿用步骤配置（${activeTargetStep.modelAlias || '默认'}）` },
      ...aliases.map((a) => ({ value: a, label: a })),
    ],
    [aliases, activeTargetStep.modelAlias],
  )

  const forEachChildBlocked = Boolean(planNode?.parentNodeKey)
  const isSubmitting = Boolean(busyAction || pendingStart)
  const activeSubmitLabel = busyAction || pendingStart?.label || ''
  const actionDisabledReason = forEachChildBlocked
    ? 'forEach 扇出子项请从上方工作包轨道重试父工作包'
    : pendingStart
      ? '已提交启动请求，正在等待任务进入执行状态'
      : busyAction
        ? '正在提交请求，请稍候'
        : undefined

  async function runRetry(input: {
    stepKey: string
    stepName: string
    cascade: boolean
    alias?: string
    prompt?: string
    latestCheckCommands?: string[]
    label: string
  }) {
    if (busyAction || pendingStart || (isRunRunning && (!canRetryDuringRun || !input.cascade)) || forEachChildBlocked) return
    const baselineSignature = stepsSignatureRef.current
    setActionError(null)
    setStartStalled(false)
    setBusyAction(input.label)
    try {
      await onRetryStep({
        stageKey: stage.key,
        stepKey: input.stepKey,
        stepName: input.stepName,
        planNodeKey: planNode?.nodeKey,
        cascade: input.cascade,
        modelAlias: input.alias || undefined,
        promptOverride: input.prompt?.trim() || undefined,
        latestCheckCommands: input.latestCheckCommands,
      })
      setComposerOpen(false)
      if (stepsSignatureRef.current === baselineSignature) {
        setPendingStart({ label: input.label, at: Date.now(), baselineSignature })
      }
      if (!input.cascade && input.stepKey !== step.key) {
        onNavigateStep?.(input.stepKey)
      }
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusyAction(null)
    }
  }

  async function submitWaive() {
    if (!onWaiveStep || !displayedAttempt?.id || !waiveReason.trim() || isSubmitting || forEachChildBlocked) {
      return
    }
    const baselineSignature = stepsSignatureRef.current
    setActionError(null)
    setStartStalled(false)
    setBusyAction('waive_review')
    try {
      await onWaiveStep({
        stageKey: stage.key,
        stepKey: step.key,
        planNodeKey: planNode?.nodeKey,
        expectedAttemptId: displayedAttempt.id,
        decisionMode: waiveMode,
        reason: waiveReason.trim(),
      })
      setWaiveOpen(false)
      setWaiveReason('')
      if (stepsSignatureRef.current === baselineSignature) {
        setPendingStart({ label: 'waive_review', at: Date.now(), baselineSignature })
      }
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusyAction(null)
    }
  }

  function openArbitrationDrawer() {
    setComposerOpen(false)
    setActionError(null)
    setWaiveMode(defaultWaiveMode)
    setWaiveOpen(true)
  }

  function openCustomComposer(preferUpstream: boolean) {
    setWaiveOpen(false)
    setComposerOpen(true)
    setActionError(null)
    setCascadeInComposer(true)
    if (preferUpstream && precedingAgentStep) {
      setTargetUpstream(true)
    } else {
      setTargetUpstream(false)
    }
  }

  function handleInjectIssueIntoComposer(issue: string) {
    setComposerOpen(true)
    setActionError(null)
    setCascadeInComposer(true)
    if (precedingAgentStep) {
      setTargetUpstream(true)
    }
    setPromptOverride((prev) => {
      const bullet = `- ${issue.trim()}`
      if (!prev.trim()) return `请修复以下阻塞问题：\n${bullet}`
      if (prev.includes(issue.trim())) return prev
      return `${prev.trimEnd()}\n${bullet}`
    })
  }

  const durationText = isStepRunning
    ? elapsedSec > 0
      ? formatDuration(elapsedSec * 1000)
      : '运行中'
    : displayedAttempt?.durationMs
      ? formatDuration(displayedAttempt.durationMs)
      : step.durationMs
        ? formatDuration(step.durationMs)
        : undefined

  const modelAliasText = displayedAttempt?.modelAlias || step.modelAlias
  const resolvedText =
    displayedAttempt?.resolvedProvider || step.resolvedProvider
      ? formatModelLabel(
          displayedAttempt?.resolvedProvider || step.resolvedProvider,
          displayedAttempt?.resolvedModel || step.resolvedModel,
        )
      : undefined
  const modelLine =
    step.kind === 'check'
      ? '工作区确定性检查命令'
      : modelAliasText && resolvedText
        ? `${modelAliasText} → ${resolvedText}`
        : resolvedText || (modelAliasText ? `模型：${modelAliasText}` : '默认模型配置')

  const usageText = displayedAttempt ? formatUsage(displayedAttempt) : undefined
  const showUsage = Boolean(usageText && !usageText.includes('未知'))

  const displayFiles =
    implPayload?.changed_files?.length
      ? implPayload.changed_files
      : checkReport?.changedFiles ?? []

  const liveSummary = useMemo(
    () =>
      summarizeTimeline(
        timelineSteps,
        true,
        elapsedSec,
        undefined,
        `正在执行「${step.name}」…`,
      ),
    [timelineSteps, elapsedSec, step.name],
  )

  return (
    <section className={`step-detail-card ${isStepRunning ? 'is-running' : ''} ${compactHeader ? 'is-compact-head' : ''}`}>
      {/* Header */}
      {compactHeader ? (
        <div className="step-compact-bar">
          {isStepRunning ? (
            <>
              <div className="step-compact-left">
                <span className="status-halo step-live-halo" aria-hidden="true" />
                <span className="step-compact-live-label" title={liveSummary.label}>
                  {liveSummary.label}
                </span>
              </div>
              <div className="step-compact-right">
                {liveSummary.meta && (
                  <>
                    <span className="step-compact-meta tabular-nums">{liveSummary.meta}</span>
                    <span className="meta-dot">·</span>
                  </>
                )}
                <span className="step-compact-model" title={modelLine}>
                  {modelLine}
                </span>
                {attemptsForStep.length > 1 && (
                  <div className="attempt-pills" title="切换查看历史尝试记录">
                    {attemptsForStep.map((a, idx) => (
                      <button
                        key={a.id}
                        type="button"
                        className={`attempt-pill-btn tabular-nums ${(displayedAttempt?.id ?? '') === a.id ? 'active' : ''}`}
                        onClick={() => onSelectAttempt(a.id === latestAttemptId ? null : a.id)}
                      >
                        #{idx + 1}
                      </button>
                    ))}
                  </div>
                )}
              </div>
            </>
          ) : (
            <>
              <div className="step-compact-left">
                <span className="step-compact-model" title={modelLine}>
                  {modelLine}
                </span>
                {durationText && (
                  <>
                    <span className="meta-dot">·</span>
                    <span className="step-compact-meta tabular-nums">{durationText}</span>
                  </>
                )}
                {showUsage && (
                  <>
                    <span className="meta-dot">·</span>
                    <span className="step-compact-meta tabular-nums">{usageText}</span>
                  </>
                )}
                {(isWaitingRerun || isEffectiveStale || isWaivedAttempt) && (
                  <span className={`pill ${isWaitingRerun ? 'neutral' : 'warning'}`}>
                    {isWaitingRerun ? '待重新执行' : isEffectiveStale ? '已过期' : '人工放行'}
                  </span>
                )}
              </div>
              <div className="step-compact-right">
                {attemptsForStep.length > 1 ? (
                  <div className="attempt-pills" title="切换查看历史尝试记录">
                    {attemptsForStep.map((a, idx) => (
                      <button
                        key={a.id}
                        type="button"
                        className={`attempt-pill-btn tabular-nums ${(displayedAttempt?.id ?? '') === a.id ? 'active' : ''}`}
                        onClick={() => onSelectAttempt(a.id === latestAttemptId ? null : a.id)}
                      >
                        #{idx + 1}
                      </button>
                    ))}
                  </div>
                ) : attemptsForStep.length > 0 ? (
                  <span className="step-compact-meta tabular-nums">
                    尝试 {displayedAttemptIndex}/{attemptsForStep.length}
                  </span>
                ) : null}
              </div>
            </>
          )}
        </div>
      ) : (
        <div className="step-detail-head">
          <div className="step-detail-title-wrap">
            <div className="step-detail-title-row">
              <span className={`sop-card-icon sm kind-${step.kind}`}>
                {step.kind === 'check' ? (
                  <Terminal size={13} />
                ) : step.kind === 'review' ? (
                  <ShieldCheck size={13} />
                ) : (
                  <Bot size={13} />
                )}
              </span>
              <h2 className="step-detail-title">{step.name}</h2>
              <span className="tag">{stepKindLabel(step.kind)}</span>
              <span
                className={`pill ${
                  isWaitingRerun
                    ? 'neutral'
                    : isEffectiveStale
                      ? 'warning'
                      : isWaivedAttempt
                        ? 'warning'
                        : statusInfo.tone
                }`}
              >
                {isStepRunning && <span className="status-halo step-head-halo" />}
                <span>
                  {isWaitingRerun
                    ? '待重新执行'
                    : isEffectiveStale
                      ? '已过期'
                      : isWaivedAttempt
                        ? '人工放行'
                        : statusInfo.label}
                </span>
              </span>
            </div>

            <div className="step-detail-meta">
              <span>{modelLine}</span>
              {durationText && (
                <>
                  <span className="meta-dot">·</span>
                  <span className="tabular-nums">{durationText}</span>
                </>
              )}
              {attemptsForStep.length > 0 && (
                <>
                  <span className="meta-dot">·</span>
                  <span className="tabular-nums">
                    尝试 {displayedAttemptIndex}/{attemptsForStep.length}
                  </span>
                </>
              )}
              {showUsage && (
                <>
                  <span className="meta-dot">·</span>
                  <span className="tabular-nums">{usageText}</span>
                </>
              )}
            </div>
          </div>

          <div className="step-detail-head-actions">
            {attemptsForStep.length > 1 && (
              <div className="attempt-pills" title="切换查看历史尝试记录">
                {attemptsForStep.map((a, idx) => (
                  <button
                    key={a.id}
                    type="button"
                    className={`attempt-pill-btn tabular-nums ${(displayedAttempt?.id ?? '') === a.id ? 'active' : ''}`}
                    onClick={() => onSelectAttempt(a.id === latestAttemptId ? null : a.id)}
                  >
                    #{idx + 1}
                  </button>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {/* Historical Attempt Viewing Banner */}
      {!isLatestAttemptSelected && (
        <div className="step-history-bar">
          <div className="step-history-bar-left">
            <History size={13} />
            <span>正在查看第 {displayedAttemptIndex} 次尝试（历史记录）</span>
          </div>
          <div className="step-history-bar-right">
            {latestIsRunning && (
              <button
                type="button"
                className="btn secondary xs"
                onClick={() => onSelectAttempt(null)}
              >
                <span className="status-halo step-head-halo" />
                <span>#{attemptsForStep.length} 执行中 →</span>
              </button>
            )}
            <button
              type="button"
              className="link-btn"
              onClick={() => onSelectAttempt(null)}
            >
              回到最新
            </button>
          </div>
        </div>
      )}

      {/* Stage Body: Running / Pending / Settled (sole vertical scroll area) */}
      <div ref={bodyRef} className={`step-detail-body ${isStepRunning ? 'is-live' : ''}`}>
        {isWaitingRerun ? (
          <div className="step-inline-notice neutral">
            <Clock size={14} />
            <span>
              {isRunRunning || planNode?.status === 'running' || stage.status === 'running'
                ? '当前轮次正在执行前置步骤，完成后将自动重新执行本步骤；下方展示为上一轮历史记录（已失效）。'
                : '前置步骤尚未完成，通过后将重新执行本步骤；下方展示为上一轮历史记录（已失效）。'}
            </span>
          </div>
        ) : (
          isEffectiveStale && (
            <div className="step-inline-notice warn">
              <AlertTriangle size={14} />
              <span>
                {step.staleReason || '前置步骤已重新执行，当前步骤结果已标为过期（stale），建议重跑确认'}
              </span>
            </div>
          )
        )}

        {!isStepRunning &&
          !isWaitingRerun &&
          !(step.kind === 'check' && checkReport && !checkReport.passed) &&
          (displayedAttempt?.errorMessage || (isBlockedOrFailed && step.errorMessage)) && (
            <div className="step-inline-notice danger">
              <AlertCircle size={14} />
              <span>
                {displayedAttempt?.errorMessage || step.errorMessage}
                {!isLatestAttemptSelected ? '（历史尝试记录）' : ''}
              </span>
            </div>
          )}

        {isStepRunning ? (
          <div className="step-stage-live">
            {!compactHeader && (
              <div className="step-live-action-bar">
                <span className="status-halo step-live-halo" aria-hidden="true" />
                <span className="step-live-label" title={liveSummary.label}>
                  {liveSummary.label}
                </span>
                {liveSummary.meta && (
                  <span className="step-live-meta tabular-nums">{liveSummary.meta}</span>
                )}
              </div>
            )}

            {step.kind === 'check' && timelineSteps.length === 0 ? (
              <div className="step-check-running-card">
                <div className="step-check-running-bar" aria-hidden="true" />
                <div className="step-empty-hint" style={{ padding: 0 }}>
                  <Terminal size={14} />
                  <span>正在工作区内顺序执行项目检查命令并扫描 Diff…</span>
                </div>
              </div>
            ) : (
              <AgentActivityTimeline
                steps={timelineSteps}
                running={true}
                elapsedSec={elapsedSec}
                totalDurationMs={displayedAttempt?.durationMs}
                modelLabel={resolvedText}
                usageText={showUsage ? usageText : undefined}
                emptyRunningLabel={
                  step.kind === 'review'
                    ? '异构模型正在只读审查本轮产出，等待推理流与工具调用…'
                    : `正在执行「${step.name}」，等待思考流与工具动作…`
                }
                variant="stage"
                forceOpen
              />
            )}
          </div>
        ) : step.attemptCount === 0 && !displayedAttempt ? (
          <div className="step-pending-stage">
            <div className="step-pending-head">
              <Clock size={14} />
              <span>等待上游就绪后自动执行</span>
            </div>

            {upstreamHint?.waitingStepName && (
              <div className="step-pending-row">
                <span className="step-pending-key">前置步骤</span>
                <span className="step-pending-val">
                  「{upstreamHint.waitingStepName}」·{' '}
                  {getAttemptStatusLabel(upstreamHint.waitingStepStatus || 'pending').label}
                </span>
              </div>
            )}

            {upstreamHint?.waitingPackages && upstreamHint.waitingPackages.length > 0 && (
              <div className="step-pending-row">
                <span className="step-pending-key">依赖工作包</span>
                <div className="step-pending-deps">
                  {upstreamHint.waitingPackages.map((dep, idx) => {
                    const st = getPlanNodeStatusLabel(dep.status)
                    return (
                      <span key={idx} className={`pill ${st.tone}`}>
                        {dep.title} · {st.label}
                      </span>
                    )
                  })}
                </div>
              </div>
            )}

            <div className="step-pending-row">
              <span className="step-pending-key">执行配置</span>
              <span className="step-pending-val">
                {step.kind === 'check'
                  ? '将在隔离 Worktree 内自动执行项目配置的确定性检查命令。'
                  : step.kind === 'review'
                    ? `将使用「${modelLine}」对本工作包改动进行独立只读审查。`
                    : `将使用「${modelLine}」执行本步骤目标。`}
              </span>
            </div>
          </div>
        ) : (
          <>
            {step.kind === 'agent' && (
              <>
                {implPayload ? (
                  <div className="step-agent-output">
                    {(implPayload.escalation_reason || (isImplementBlockedOnHuman && step.escalationReason)) && (
                      <div className="step-inline-notice warn">
                        <AlertTriangle size={14} />
                        <span>
                          <strong>编码遇阻上报（需人工裁决）：</strong>
                          {implPayload.escalation_reason || step.escalationReason}
                        </span>
                      </div>
                    )}

                    {implPayload.summary ? (
                      <div className="inline-draft-markdown">
                        <MarkdownRenderer content={implPayload.summary} />
                      </div>
                    ) : (
                      <p className="muted">编码步骤已提交结果。</p>
                    )}

                    {displayFiles.length > 0 && (
                      <div className="step-files-box">
                        <div className="step-files-head">
                          <span>改动文件 ({displayFiles.length})</span>
                          <button type="button" className="link-btn" onClick={onOpenDiff}>
                            <FileDiff size={12} />
                            <span>查看代码变更 ({changedFileCount || displayFiles.length})</span>
                          </button>
                        </div>
                        <div className="step-files-list">
                          {displayFiles.slice(0, 10).map((f) => (
                            <code key={f} className="step-file-chip">
                              {f}
                            </code>
                          ))}
                          {displayFiles.length > 10 && (
                            <span className="muted" style={{ fontSize: 11.5 }}>
                              等共 {displayFiles.length} 个文件
                            </span>
                          )}
                        </div>
                      </div>
                    )}

                    {(implPayload.found_but_untouched?.length ?? 0) > 0 && (
                      <div className="step-notes-box">
                        <div className="step-notes-title">顺带发现但未改（保持手术刀范围）</div>
                        <ul>
                          {implPayload.found_but_untouched!.map((item, idx) => (
                            <li key={idx}>{item}</li>
                          ))}
                        </ul>
                      </div>
                    )}
                  </div>
                ) : planPayload ? (
                  <div className="inline-draft-markdown">
                    <MarkdownRenderer
                      content={
                        resolvePlanMarkdown(planPayload) ||
                        planPayload.assistant_reply ||
                        '方案已产出'
                      }
                    />
                  </div>
                ) : clarifyPayload ? (
                  <div className="inline-draft-markdown">
                    <MarkdownRenderer
                      content={
                        resolveClarifyMarkdown(clarifyPayload) ||
                        clarifyPayload.assistant_reply ||
                        '澄清草案已产出'
                      }
                    />
                  </div>
                ) : (
                  <div className="step-empty-hint">
                    <span>
                      已完成执行（{displayedAttempt?.gateVerdict || effectiveStatus}），可在下方展开执行过程或查看代码变更。
                    </span>
                  </div>
                )}
              </>
            )}

            {step.kind === 'check' && (
              <>
                {checkReport ? (
                  <CheckerReportPanel report={checkReport} defaultExpanded={!checkReport.passed} />
                ) : (
                  <div className="step-empty-hint">
                    <span>已完成检查（{displayedAttempt?.gateVerdict || effectiveStatus}）。</span>
                  </div>
                )}
              </>
            )}

            {step.kind === 'review' && (
              <>
                {reviewPayload ? (
                  <div className="step-review-output">
                    {reviewPayload.verdict === 'waived' ? (() => {
                      const isNonBlocking = reviewPayload.decision_mode === 'accept_non_blocking'
                      return (
                        <div className={`step-verdict-banner ${isNonBlocking ? 'info' : 'waived'}`}>
                          {isNonBlocking ? <CheckCircle2 size={15} /> : <AlertTriangle size={15} />}
                          <div className="step-verdict-copy">
                            <strong>
                              {isNonBlocking
                                ? '人工裁定为非阻断（已转验收核对）'
                                : '人工带理由放行审查'}
                              {(reviewPayload.waived_blocking_issues?.length ?? 0) > 0
                                ? isNonBlocking
                                  ? `（${reviewPayload.waived_blocking_issues!.length} 项争议已转验收核对）`
                                  : `（保留 ${reviewPayload.waived_blocking_issues!.length} 项遗留意见）`
                                : ''}
                            </strong>
                            {reviewPayload.waiver_reason && (
                              <div style={{ marginTop: 4 }}>
                                {isNonBlocking ? '裁定说明：' : '放行理由：'}
                                {reviewPayload.waiver_reason}
                              </div>
                            )}
                            <div className="muted" style={{ fontSize: 11.5, marginTop: 4 }}>
                              {reviewPayload.waived_by || 'local-operator'}
                              {reviewPayload.waived_at ? ` · ${formatRelativeTime(reviewPayload.waived_at)}` : ''}
                              {reviewPayload.waived_attempt_number
                                ? ` · 对应原审查 #${reviewPayload.waived_attempt_number}`
                                : ''}
                            </div>
                            {(reviewPayload.waived_blocking_issues?.length ?? 0) > 0 && (
                              <details style={{ marginTop: 6 }}>
                                <summary style={{ cursor: 'pointer', fontSize: 12 }}>
                                  {isNonBlocking
                                    ? `查看转验收核对的原始争议项 (${reviewPayload.waived_blocking_issues!.length})`
                                    : `查看被放行的原始阻塞意见 (${reviewPayload.waived_blocking_issues!.length})`}
                                </summary>
                                <ul className="compact-ul" style={{ marginTop: 6 }}>
                                  {reviewPayload.waived_blocking_issues!.map((issue, iIdx) => (
                                    <li key={iIdx}>{issue}</li>
                                  ))}
                                </ul>
                              </details>
                            )}
                          </div>
                        </div>
                      )
                    })() : (() => {
                      const needsHumanBanner =
                        reviewPayload.verdict === 'need_human' || isWaitingHuman
                      const bannerTone =
                        reviewPayload.verdict === 'pass'
                          ? 'pass'
                          : needsHumanBanner
                            ? 'waived'
                            : 'fail'
                      const arbitrationReason =
                        reviewPayload.escalation_reason ||
                        (isWaitingHuman ? step.escalationReason : undefined)
                      return (
                        <div className={`step-verdict-banner ${bannerTone}`}>
                          {reviewPayload.verdict === 'pass' ? (
                            <CheckCircle2 size={15} />
                          ) : needsHumanBanner ? (
                            <AlertTriangle size={15} />
                          ) : (
                            <AlertCircle size={15} />
                          )}
                          <div className="step-verdict-copy">
                            <strong>
                              {reviewPayload.verdict === 'pass'
                                ? '异构审查通过'
                                : needsHumanBanner
                                  ? reviewPayload.auto_escalated_from
                                    ? '审查意见已自动升级为人工仲裁'
                                    : '审查申请人工仲裁'
                                  : reviewPayload.verdict === 'fail'
                                    ? '审查失败（建议修正）'
                                    : '审查要求返工'}
                            </strong>
                            {arbitrationReason && (
                              <div style={{ marginTop: 4, fontSize: 12.5 }}>
                                <strong>仲裁说明：</strong>
                                {arbitrationReason}
                              </div>
                            )}
                            {reviewPayload.review_summary && (
                              <div className="inline-draft-markdown" style={{ marginTop: 4 }}>
                                <MarkdownRenderer content={reviewPayload.review_summary} />
                              </div>
                            )}
                          </div>
                        </div>
                      )
                    })()}

                    {(reviewPayload.prior_issues_check?.length ?? 0) > 0 && (() => {
                      const items = reviewPayload.prior_issues_check!
                      const activeItems = isMultiRoundOrArbitration
                        ? items.filter((item) => item.status !== 'resolved')
                        : items
                      const resolvedItems = isMultiRoundOrArbitration
                        ? items.filter((item) => item.status === 'resolved')
                        : []
                      const renderPriorItem = (
                        item: NonNullable<typeof reviewPayload.prior_issues_check>[number],
                        idx: number,
                      ) => {
                        const statusLabel =
                          item.status === 'resolved'
                            ? '已修复'
                            : item.status === 'regressed'
                              ? '回归'
                              : '未修复'
                        return (
                          <div key={idx} className="review-prior-item">
                            <div className="review-ac-item">
                              <span
                                className={`tag ${
                                  item.status === 'resolved' ? 'ok' : 'danger'
                                }`}
                              >
                                {statusLabel}
                              </span>
                              <span>{item.issue}</span>
                            </div>
                            {item.evidence && (
                              <div className="review-prior-evidence">{item.evidence}</div>
                            )}
                          </div>
                        )
                      }
                      return (
                        <div className="step-notes-box">
                          <div className="step-notes-title">
                            上轮阻塞项复核 ({items.length})
                          </div>
                          {activeItems.length > 0 && (
                            <div className="review-ac-list">
                              {activeItems.map(renderPriorItem)}
                            </div>
                          )}
                          {resolvedItems.length > 0 && (
                            <details style={{ marginTop: activeItems.length > 0 ? 8 : 0 }}>
                              <summary style={{ cursor: 'pointer', fontSize: 12, color: 'var(--ink-2)' }}>
                                展开查看已修复的 {resolvedItems.length} 项上轮问题
                              </summary>
                              <div className="review-ac-list" style={{ marginTop: 6 }}>
                                {resolvedItems.map(renderPriorItem)}
                              </div>
                            </details>
                          )}
                        </div>
                      )
                    })()}

                    {(reviewPayload.blocking_issues?.length ?? 0) > 0 && (
                      <div className="review-issues-section">
                        <div className="step-notes-title" style={{ color: 'var(--danger)' }}>
                          阻塞问题 ({reviewPayload.blocking_issues!.length})
                        </div>
                        <div className="review-issues-list">
                          {reviewPayload.blocking_issues!.map((issue, idx) => (
                            <div key={idx} className="review-issue-row">
                              <span className="review-issue-text">{issue}</span>
                              {!isRunRunning && !isTakeover && isLatestAttemptSelected && (
                                <button
                                  type="button"
                                  className="btn ghost xs review-issue-inject-btn"
                                  onClick={() => handleInjectIssueIntoComposer(issue)}
                                >
                                  <span>+ 带入修复意见</span>
                                </button>
                              )}
                            </div>
                          ))}
                        </div>
                      </div>
                    )}

                    {(reviewPayload.non_blocking_notes?.length ?? 0) > 0 &&
                      (isMultiRoundOrArbitration ? (
                        <details className="step-notes-box">
                          <summary
                            className="step-notes-title"
                            style={{ cursor: 'pointer', marginBottom: 0 }}
                          >
                            展开非阻塞建议 ({reviewPayload.non_blocking_notes!.length})
                          </summary>
                          <ul style={{ marginTop: 6 }}>
                            {reviewPayload.non_blocking_notes!.map((n, idx) => (
                              <li key={idx}>{n}</li>
                            ))}
                          </ul>
                        </details>
                      ) : (
                        <div className="step-notes-box">
                          <div className="step-notes-title">
                            非阻塞建议 ({reviewPayload.non_blocking_notes!.length})
                          </div>
                          <ul>
                            {reviewPayload.non_blocking_notes!.map((n, idx) => (
                              <li key={idx}>{n}</li>
                            ))}
                          </ul>
                        </div>
                      ))}

                    {(reviewPayload.ac_coverage?.length ?? 0) > 0 && (
                      <div className="step-notes-box">
                        <div className="step-notes-title">AC 核对情况</div>
                        <div className="review-ac-list">
                          {reviewPayload.ac_coverage!.map((item, idx) => (
                            <div key={idx} className="review-ac-item">
                              <code className="mono">{item.acId}</code>
                              <span
                                className={`tag ${
                                  item.status === 'verified'
                                    ? 'ok'
                                    : item.status === 'failed'
                                      ? 'danger'
                                      : ''
                                }`}
                              >
                                {item.status}
                              </span>
                              <span>{item.evidence || item.text}</span>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>
                ) : (
                  <div className="step-empty-hint">
                    <span>已完成审查（{displayedAttempt?.gateVerdict || effectiveStatus}）。</span>
                  </div>
                )}
              </>
            )}

            {timelineSteps.length > 0 && !(step.kind === 'check' && checkReport) && (
              <div className="step-embedded-process">
                <AgentActivityTimeline
                  steps={timelineSteps}
                  running={false}
                  totalDurationMs={displayedAttempt?.durationMs}
                  modelLabel={resolvedText}
                  usageText={showUsage ? usageText : undefined}
                  defaultExpandedWhenDone={isBlockedOrFailed && step.kind === 'agent'}
                  variant="stage"
                />
              </div>
            )}
          </>
        )}
      </div>

      {/* Sticky Footer Actions: unified minimal surface */}
      {(!isRunRunning || canRetryDuringRun) &&
        !isTakeover &&
        isLatestAttemptSelected &&
        (step.attemptCount > 0 || (stage.status === 'pending' && Boolean(onStartStage))) && (
          <div className="step-detail-footer-wrap">
            {hasUpdatedCheckCommands && (
              <div className="step-command-update">
                <strong>构建命令已更新</strong>
                <span>本阶段命令（重新检查）</span>
                <pre>{currentStageCheckCommands?.join('\n')}</pre>
                <span>最新命令</span>
                <pre>{latestCheckCommands?.join('\n')}</pre>
                <button
                  type="button"
                  className="btn primary sm"
                  disabled={isSubmitting}
                  onClick={() => void runRetry({
                    stepKey: step.key,
                    stepName: step.name,
                    cascade: true,
                    latestCheckCommands,
                    label: 'latest_check',
                  })}
                >
                  {activeSubmitLabel === 'latest_check' ? '正在启动…' : '按最新命令重新检查'}
                </button>
              </div>
            )}
            {actionError && (
              <div className="step-inline-notice danger" role="alert">
                <AlertCircle size={14} />
                <span style={{ flex: 1 }}>启动重跑失败：{actionError}</span>
                <button
                  type="button"
                  className="icon-btn"
                  aria-label="关闭错误提示"
                  onClick={() => setActionError(null)}
                >
                  <X size={13} />
                </button>
              </div>
            )}

            {!actionError && startStalled && (
              <div className="step-inline-notice warn">
                <AlertTriangle size={14} />
                <span>已提交启动请求，但暂未检测到执行开始，请稍候刷新或检查服务端日志。</span>
              </div>
            )}

            {!isRunRunning && showMultiRoundAlert && !waiveOpen && (
              <div className="step-inline-notice warn">
                <AlertTriangle size={14} />
                <span>
                  {isWaitingHuman
                    ? '已暂停等待人工仲裁（为防止循环震荡，继续退回修复时系统会自动重置编码会话上下文）'
                    : reworkCount >= 2
                      ? `已连续 ${reworkCount} 次要求返工`
                      : '复审意见变化提醒'}
                  {priorTotal > 0 ? ` · 上轮关闭 ${priorResolved}/${priorTotal}，本轮阻塞 ${currentBlockingCount} 项` : ''}
                  {!isWaitingHuman &&
                    (allPriorResolved
                      ? ' · 上轮问题已全部关闭，本轮又提出新阻塞意见，建议评估人工裁决（非阻断/放行）或切换模型定向处理。'
                      : ' · 建议优先人工裁决（裁定非阻断 / 带理由放行），或补充人工裁决后再重修。')}
                  {isPrecedingLightModel && precedingAgentStep
                    ? `（最近编码使用轻模型 ${precedingAgentStep.resolvedModel || precedingAgentStep.modelAlias}，可在「自定义重跑」切换强模型）`
                    : ''}
                </span>
              </div>
            )}

            {isRunRunning ? (
              <div className="step-detail-footer">
                <div className="step-detail-footer-left">
                  {canFixUpstream && precedingAgentStep && (
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isSubmitting}
                      onClick={() => void runRetry({
                        stepKey: precedingAgentStep.key,
                        stepName: precedingAgentStep.name,
                        cascade: true,
                        label: 'fix_upstream',
                      })}
                    >
                      {activeSubmitLabel === 'fix_upstream'
                        ? '正在提交…'
                        : step.kind === 'review'
                          ? `按审查意见修复「${precedingAgentStep.name}」`
                          : `带报告修复「${precedingAgentStep.name}」`}
                    </button>
                  )}
                  <button
                    type="button"
                    className="btn secondary sm"
                    disabled={isSubmitting}
                    onClick={() => void runRetry({
                      stepKey: step.key,
                      stepName: step.name,
                      cascade: true,
                      label: 'retry_cascade',
                    })}
                  >
                    {activeSubmitLabel === 'retry_cascade'
                      ? '正在提交…'
                      : step.kind === 'check'
                        ? '重新检查'
                        : step.kind === 'review'
                          ? '重新审查'
                          : `重试「${step.name}」`}
                  </button>
                </div>
              </div>
            ) : waiveOpen ? (
              <div className="step-retry-composer">
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                  <strong style={{ fontSize: 13 }}>人工仲裁处理</strong>
                  <span className="pill success">前置确定性检查：已通过</span>
                </div>

                {failedACsInReview.length > 0 && (
                  <div className="step-inline-notice danger" style={{ borderRadius: 8 }}>
                    <AlertCircle size={14} />
                    <span>
                      注意：当前仍有 {failedACsInReview.length} 条 AC 标记为 failed（
                      {failedACsInReview.map((a) => a.acId).join('、')}
                      ），裁决继续后最终业务验收阶段仍会按 AC 状态核验。
                    </span>
                  </div>
                )}

                <div className="step-retry-target-row" style={{ flexDirection: 'column', alignItems: 'stretch', gap: 6 }}>
                  <span className="muted" style={{ fontSize: 12 }}>
                    裁决方式
                  </span>
                  <div className="seg-tabs" role="tablist">
                    <button
                      type="button"
                      role="tab"
                      aria-selected={waiveMode === 'accept_non_blocking'}
                      className={`seg-tab ${waiveMode === 'accept_non_blocking' ? 'active' : ''}`}
                      onClick={() => setWaiveMode('accept_non_blocking')}
                    >
                      裁定为非阻断（转验收核对）
                    </button>
                    <button
                      type="button"
                      role="tab"
                      aria-selected={waiveMode === 'waive'}
                      className={`seg-tab ${waiveMode === 'waive' ? 'active' : ''}`}
                      onClick={() => setWaiveMode('waive')}
                    >
                      带理由放行遗留风险
                    </button>
                  </div>
                </div>

                {waivePreviewIssues.length > 0 && (
                  <div className="step-notes-box" style={{ marginTop: 0 }}>
                    <div className="step-notes-title">
                      {waiveMode === 'accept_non_blocking'
                        ? `将转入人工验收核对的争议项 (${waivePreviewIssues.length})`
                        : `将带入交付回执的遗留审查意见 (${waivePreviewIssues.length})`}
                    </div>
                    {waivePreviewIssues.length <= 3 ? (
                      <ul>
                        {waivePreviewIssues.map((issue, idx) => (
                          <li key={idx}>{issue}</li>
                        ))}
                      </ul>
                    ) : (
                      <details>
                        <summary style={{ cursor: 'pointer' }}>
                          展开查看 {waivePreviewIssues.length} 项意见
                        </summary>
                        <ul>
                          {waivePreviewIssues.map((issue, idx) => (
                            <li key={idx}>{issue}</li>
                          ))}
                        </ul>
                      </details>
                    )}
                  </div>
                )}

                <div>
                  <label className="field-label" style={{ marginTop: 0 }}>
                    {waiveMode === 'accept_non_blocking'
                      ? '裁定说明（必填，将随交付回执呈报验收人）'
                      : '放行理由（必填，将完整留痕并展示给业务验收人）'}
                  </label>
                  <textarea
                    ref={waiveInputRef}
                    className="textarea"
                    rows={3}
                    value={waiveReason}
                    onChange={(e) => setWaiveReason(e.target.value)}
                    placeholder={
                      waiveMode === 'accept_non_blocking'
                        ? '说明为何认为上述争议不构成阻断（例如：属可选风格建议、已有合理边界或后续单另排期）…'
                        : '说明为何本轮接受这些审查遗留意见、影响边界或后续跟进安排…'
                    }
                  />
                </div>

                <div className="step-retry-composer-foot">
                  <span className="muted" style={{ fontSize: 12 }}>
                    确认后：
                    {downstreamStepNames.length > 0
                      ? `继续执行 ${downstreamStepNames.join(' → ')}`
                      : '标记本工作包完成并推进下游工作包 / 交付验收'}
                  </span>
                  <div className="step-retry-actions">
                    <button
                      type="button"
                      className="btn ghost sm"
                      disabled={isSubmitting}
                      onClick={() => setWaiveOpen(false)}
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={!waiveReason.trim() || isSubmitting || forEachChildBlocked}
                      onClick={() => void submitWaive()}
                    >
                      {activeSubmitLabel === 'waive_review' ? (
                        <Loader2 size={12} className="spin" />
                      ) : (
                        <ShieldCheck size={12} />
                      )}
                      <span>
                        {activeSubmitLabel === 'waive_review'
                          ? '正在提交…'
                          : waiveMode === 'accept_non_blocking'
                            ? '确认裁定非阻断并继续'
                            : '确认放行并继续'}
                      </span>
                    </button>
                  </div>
                </div>
              </div>
            ) : !composerOpen ? (
              <div className="step-detail-footer">
                <div className="step-detail-footer-left">
                  {step.attemptCount === 0 && stage.status === 'pending' && onStartStage ? (
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isSubmitting}
                      onClick={() => {
                        const baselineSignature = stepsSignatureRef.current
                        setActionError(null)
                        setStartStalled(false)
                        setBusyAction('start_stage')
                        void onStartStage()
                          .then(() => {
                            if (stepsSignatureRef.current === baselineSignature) {
                              setPendingStart({
                                label: 'start_stage',
                                at: Date.now(),
                                baselineSignature,
                              })
                            }
                          })
                          .catch((e) => setActionError(e instanceof Error ? e.message : String(e)))
                          .finally(() => setBusyAction(null))
                      }}
                    >
                      {activeSubmitLabel === 'start_stage' ? (
                        <Loader2 size={12} className="spin" />
                      ) : (
                        <Play size={12} />
                      )}
                      <span>
                        {activeSubmitLabel === 'start_stage' ? '正在启动…' : `执行「${stage.name}」`}
                      </span>
                    </button>
                  ) : isImplementBlockedOnHuman ? (
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isSubmitting || forEachChildBlocked}
                      title={
                        actionDisabledReason ||
                        `补充人工裁决意见并重新执行「${step.name}」`
                      }
                      onClick={() => openCustomComposer(false)}
                    >
                      <SlidersHorizontal size={12} />
                      <span>补充人工裁决并重跑编码</span>
                    </button>
                  ) : isArbitrationReview && showWaiveEntry ? (
                    <>
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={!step.canWaive || isSubmitting || forEachChildBlocked}
                        title={
                          step.waiveDisabledReason ||
                          actionDisabledReason ||
                          '前置确定性检查已通过，打开人工裁决抽屉选择「裁定非阻断」或「带理由放行」'
                        }
                        onClick={openArbitrationDrawer}
                      >
                        <ShieldCheck size={12} />
                        <span>处理争议（人工裁决）</span>
                      </button>

                      {canFixUpstream && precedingAgentStep && (
                        <button
                          type="button"
                          className="btn secondary sm"
                          disabled={isSubmitting || forEachChildBlocked}
                          title={
                            actionDisabledReason ||
                            `补充人工裁决意见退回「${precedingAgentStep.name}」重修（系统将自动重置旧编码会话）`
                          }
                          onClick={() => openCustomComposer(true)}
                        >
                          <RotateCcw size={12} />
                          <span>补充裁决后再修</span>
                        </button>
                      )}

                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={isSubmitting || forEachChildBlocked}
                        title={
                          actionDisabledReason ||
                          (hasDownstream
                            ? `重新执行「${step.name}」并自动继续：${downstreamStepNames.join(' → ')}`
                            : `重新执行「${step.name}」`)
                        }
                        onClick={() =>
                          void runRetry({
                            stepKey: step.key,
                            stepName: step.name,
                            cascade: hasDownstream,
                            label: 'retry_cascade',
                          })
                        }
                      >
                        {activeSubmitLabel === 'retry_cascade' ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <RefreshCw size={12} />
                        )}
                        <span>
                          {activeSubmitLabel === 'retry_cascade' ? '正在启动…' : '重新审查'}
                        </span>
                      </button>
                    </>
                  ) : isActionableBlocked && canFixUpstream && precedingAgentStep ? (
                    <>
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={isSubmitting || forEachChildBlocked}
                        title={
                          actionDisabledReason ||
                          `退回修复「${precedingAgentStep.name}」并在通过后自动继续下游`
                        }
                        onClick={() =>
                          void runRetry({
                            stepKey: precedingAgentStep.key,
                            stepName: precedingAgentStep.name,
                            cascade: true,
                            label: 'fix_upstream',
                          })
                        }
                      >
                        {activeSubmitLabel === 'fix_upstream' ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <RotateCcw size={12} />
                        )}
                        <span>
                          {activeSubmitLabel === 'fix_upstream'
                            ? '正在启动…'
                            : step.kind === 'review'
                              ? `按审查意见修复「${precedingAgentStep.name}」`
                              : `带报告修复「${precedingAgentStep.name}」`}
                        </span>
                      </button>

                      <button
                        type="button"
                        className="btn secondary sm"
                        disabled={isSubmitting || forEachChildBlocked}
                        title={
                          actionDisabledReason ||
                          (hasDownstream
                            ? `重新执行「${step.name}」并自动继续：${downstreamStepNames.join(' → ')}`
                            : `重新执行「${step.name}」`)
                        }
                        onClick={() =>
                          void runRetry({
                            stepKey: step.key,
                            stepName: step.name,
                            cascade: hasDownstream,
                            label: 'retry_cascade',
                          })
                        }
                      >
                        {activeSubmitLabel === 'retry_cascade' ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <RefreshCw size={12} />
                        )}
                        <span>
                          {activeSubmitLabel === 'retry_cascade'
                            ? '正在启动…'
                            : step.kind === 'review'
                              ? '重新审查'
                              : '重新检查'}
                        </span>
                      </button>

                      {showWaiveEntry && (
                        <button
                          type="button"
                          className={showMultiRoundAlert ? 'btn secondary sm' : 'btn ghost sm'}
                          disabled={!step.canWaive || isSubmitting || forEachChildBlocked}
                          title={
                            step.waiveDisabledReason ||
                            actionDisabledReason ||
                            '前置确定性检查已通过，打开人工裁决抽屉处理争议并继续'
                          }
                          onClick={openArbitrationDrawer}
                        >
                          <ShieldCheck size={12} />
                          <span>人工裁决…</span>
                        </button>
                      )}
                    </>
                  ) : isWaitingRerun ? (
                    <span className="step-cascade-hint">等待前置步骤完成后重新执行</span>
                  ) : isActionableBlocked || isEffectiveStale ? (
                    <>
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={isSubmitting || forEachChildBlocked}
                        title={
                          actionDisabledReason ||
                          (hasDownstream
                            ? `重新执行「${step.name}」并自动继续：${downstreamStepNames.join(' → ')}`
                            : `重新执行「${step.name}」`)
                        }
                        onClick={() =>
                          void runRetry({
                            stepKey: step.key,
                            stepName: step.name,
                            cascade: hasDownstream,
                            label: 'retry_primary',
                          })
                        }
                      >
                        {activeSubmitLabel === 'retry_primary' ? (
                          <Loader2 size={12} className="spin" />
                        ) : (
                          <RefreshCw size={12} />
                        )}
                        <span>
                          {activeSubmitLabel === 'retry_primary'
                            ? '正在启动…'
                            : step.kind === 'check'
                              ? '重新检查'
                              : step.kind === 'review'
                                ? '重新审查'
                                : isEffectiveStale
                                  ? `重新执行「${step.name}」`
                                  : `重试「${step.name}」`}
                        </span>
                      </button>
                      {hasDownstream && (
                        <span className="step-cascade-hint">
                          成功后自动继续：{downstreamStepNames.join(' → ')}
                        </span>
                      )}
                    </>
                  ) : (
                    <span className="step-cascade-hint">本步骤已通过</span>
                  )}
                </div>

                {step.attemptCount > 0 && !isWaitingRerun && !isImplementBlockedOnHuman && (
                  <button
                    type="button"
                    className="btn ghost sm"
                    disabled={isSubmitting || forEachChildBlocked}
                    title={actionDisabledReason}
                    onClick={() => openCustomComposer(canFixUpstream)}
                  >
                    <SlidersHorizontal size={12} />
                    <span>
                      {isActionableBlocked || isEffectiveStale ? '自定义重跑…' : '重跑此步…'}
                    </span>
                  </button>
                )}
              </div>
            ) : (
              <div className="step-retry-composer">
                {canFixUpstream && precedingAgentStep && (
                  <div className="step-retry-target-row">
                    <span className="muted" style={{ fontSize: 12 }}>
                      重跑目标
                    </span>
                    <div className="seg-tabs" role="tablist">
                      <button
                        type="button"
                        role="tab"
                        aria-selected={targetUpstream}
                        className={`seg-tab ${targetUpstream ? 'active' : ''}`}
                        onClick={() => setTargetUpstream(true)}
                      >
                        退回修复「{precedingAgentStep.name}」
                      </button>
                      <button
                        type="button"
                        role="tab"
                        aria-selected={!targetUpstream}
                        className={`seg-tab ${!targetUpstream ? 'active' : ''}`}
                        onClick={() => setTargetUpstream(false)}
                      >
                        重跑「{step.name}」
                      </button>
                    </div>
                  </div>
                )}

                <div className="step-retry-fields">
                  {activeTargetStep.kind !== 'check' && (
                    <div style={{ minWidth: 200 }}>
                      <label className="field-label" style={{ marginTop: 0 }}>
                        临时切换模型
                      </label>
                      <PopoverSelect
                        value={modelAlias}
                        options={aliasOptions}
                        size="sm"
                        onChange={setModelAlias}
                      />
                    </div>
                  )}
                  <div style={{ flex: 1, minWidth: 240 }}>
                    <label className="field-label" style={{ marginTop: 0 }}>
                      人工裁决 / 补充修复指令（可选，留空仅按上轮报告重跑）
                    </label>
                    <textarea
                      className="textarea"
                      rows={4}
                      value={promptOverride}
                      onChange={(e) => setPromptOverride(e.target.value)}
                      placeholder="输入针对性人工裁决、设计约束或修复方向（留空将自动沿用结构化阻塞报告，不会误注入 AI 审查原话）…"
                    />
                  </div>
                </div>

                <div className="step-retry-composer-foot">
                  <div className="step-retry-composer-options">
                    {activeTargetDownstream.length > 0 && (
                      <label className="step-retry-cascade-check">
                        <input
                          type="checkbox"
                          checked={cascadeInComposer}
                          onChange={(e) => setCascadeInComposer(e.target.checked)}
                        />
                        <span>
                          完成后继续执行下游（{activeTargetDownstream.join(' → ')}）
                        </span>
                      </label>
                    )}
                    {activeTargetDownstream.length > 0 &&
                      cascadeInComposer &&
                      activeSucceededDownstream.length > 0 && (
                        <span className="step-cascade-warn">
                          将作废已通过步骤：{activeSucceededDownstream.join('、')}
                        </span>
                      )}
                  </div>

                  <div className="step-retry-actions">
                    <button
                      type="button"
                      className="btn ghost sm"
                      disabled={isSubmitting}
                      onClick={() => setComposerOpen(false)}
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={isSubmitting || forEachChildBlocked}
                      title={actionDisabledReason}
                      onClick={() =>
                        void runRetry({
                          stepKey: activeTargetStep.key,
                          stepName: activeTargetStep.name,
                          cascade: activeTargetDownstream.length > 0 ? cascadeInComposer : false,
                          alias: activeTargetStep.kind !== 'check' ? modelAlias : undefined,
                          prompt: promptOverride,
                          label: 'composer_submit',
                        })
                      }
                    >
                      {activeSubmitLabel === 'composer_submit' ? (
                        <Loader2 size={12} className="spin" />
                      ) : (
                        <RotateCcw size={12} />
                      )}
                      <span>
                        {activeSubmitLabel === 'composer_submit'
                          ? '正在启动…'
                          : targetUpstream
                            ? '开始修复'
                            : '开始重跑'}
                      </span>
                    </button>
                  </div>
                </div>
              </div>
            )}
          </div>
        )}
    </section>
  )
}
