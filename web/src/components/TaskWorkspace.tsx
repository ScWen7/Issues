import { useEffect, useMemo, useRef, useState } from 'react'
import type { AttemptEvent, HumanGate, NodeAttempt, Project, RunDetailResponse } from '../types'
import {
  formatDuration,
  formatEventLine,
  formatModelLabel,
  formatRelativeTime,
  formatUsage,
  getStageLabel,
  getTaskDisplayStatus,
  matchesRecommended,
  parseCheckerReport,
} from '../utils'
import { AcceptanceReceiptCard } from './AcceptanceReceiptCard'
import { CheckerReportPanel } from './CheckerReportPanel'
import {
  IconAlert,
  IconCheck,
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
  IconCopy,
  IconHistory,
  IconPlus,
  IconRefresh,
  IconTerminal,
} from './Icons'
import { PlanApprovalCard } from './PlanApprovalCard'

interface TaskWorkspaceProps {
  detail: RunDetailResponse
  project?: Project
  liveEvents: AttemptEvent[]
  elapsedSec: number
  gateAnswers: Record<string, string>
  onChangeGateAnswer: (questionID: string, value: string) => void
  onResolveGate: (gate: HumanGate, extraACText: string, confirmedAcIds: string[]) => Promise<void>
  onAddAC: (text: string) => Promise<void>
  onAdvanceRun: (input: {
    expectedAttemptId?: string
    useWorktree?: boolean
    promptOverride?: string
  }) => Promise<void>
  onDecideAcceptance: (input: {
    deliveryReceiptId: string
    outcome: 'accepted' | 'rejected'
    reason?: string
    targetReworkNode?: string
    autoStartRework?: boolean
  }) => Promise<void>
  onOpenRetry: (nodeKey: string) => void
  onOpenHistory: () => void
}

const ALL_PIPELINE_STEPS = [
  { key: 'clarify', label: '需求澄清' },
  { key: 'plan', label: '施工方案' },
  { key: 'implement', label: '编码自检' },
  { key: 'review', label: '异构审查' },
  { key: 'accept', label: '业务验收' },
]

export function TaskWorkspace({
  detail,
  project,
  liveEvents,
  elapsedSec,
  gateAnswers,
  onChangeGateAnswer,
  onResolveGate,
  onAddAC,
  onAdvanceRun,
  onDecideAcceptance,
  onOpenRetry,
  onOpenHistory,
}: TaskWorkspaceProps) {
  const {
    task,
    run,
    attempts,
    humanGates,
    deliveryReceipts,
    acceptanceDecisions = [],
    contextReceipts,
    workspaceState,
  } = detail

  const isRunning = run.status === 'running'
  const pendingGate = humanGates.find((g) => g.status === 'pending')
  const latestReceipt = deliveryReceipts[0]

  // Determine the template's visible stages (supports both standard-delivery and quick-fix).
  const pipelineSteps = useMemo(() => {
    const keys = new Set((run.templateSnapshot?.nodes ?? []).map((n) => n.key))
    if (keys.size === 0) return ALL_PIPELINE_STEPS
    return ALL_PIPELINE_STEPS.filter((s) => keys.has(s.key))
  }, [run.templateSnapshot])

  const latestAttemptByNode = useMemo(() => {
    const map: Record<string, NodeAttempt> = {}
    for (const a of attempts) {
      map[a.nodeKey] = a
    }
    return map
  }, [attempts])

  const attemptCountByNode = useMemo(() => {
    const counts: Record<string, number> = {}
    for (const a of attempts) {
      counts[a.nodeKey] = (counts[a.nodeKey] ?? 0) + 1
    }
    return counts
  }, [attempts])

  const latestRunningAttempt = useMemo(
    () => [...attempts].reverse().find((a) => a.status === 'running'),
    [attempts],
  )

  // Compute the system's current active stage.
  const activeStage = useMemo(() => {
    if (latestRunningAttempt) return latestRunningAttempt.nodeKey
    if (pendingGate) return pendingGate.nodeKey
    if (task.status === 'accepted' || task.status === 'accept' || run.status === 'ready_for_accept') {
      return 'accept'
    }
    const latestOverall = attempts[attempts.length - 1]
    if (latestOverall?.status === 'failed') {
      return latestOverall.nodeKey
    }
    if (latestReceipt && !latestReceipt.stale) {
      return 'accept'
    }
    if (latestAttemptByNode.review && !latestAttemptByNode.review.stale) {
      return 'accept'
    }
    if (latestAttemptByNode.implement && !latestAttemptByNode.implement.stale) {
      return 'implement'
    }
    if (latestAttemptByNode.plan && !latestAttemptByNode.plan.stale) {
      return 'plan'
    }
    return pipelineSteps[0]?.key ?? 'clarify'
  }, [
    latestRunningAttempt,
    pendingGate,
    task.status,
    run.status,
    attempts,
    latestReceipt,
    latestAttemptByNode,
    pipelineSteps,
  ])

  // Track which stage the user is inspecting (null = follow activeStage).
  const [selectedStage, setSelectedStage] = useState<string | null>(null)
  useEffect(() => {
    setSelectedStage(null)
  }, [run.id, activeStage])

  const viewingStage = selectedStage ?? activeStage
  const isViewingHistory = viewingStage !== activeStage

  const viewingAttempt = latestAttemptByNode[viewingStage]
  const clarifyAttempt = latestAttemptByNode.clarify
  const planAttempt = latestAttemptByNode.plan
  const implementAttempt = latestAttemptByNode.implement
  const reviewAttempt = latestAttemptByNode.review

  const clarifyGate = pendingGate?.nodeKey === 'clarify' ? pendingGate : undefined
  const planGate = pendingGate?.nodeKey === 'plan' ? pendingGate : undefined
  const latestResolvedClarifyGate = humanGates.find((g) => g.nodeKey === 'clarify' && g.status === 'resolved')

  const [traceOpen, setTraceOpen] = useState(isRunning)
  const [showAddACInGate, setShowAddACInGate] = useState(false)
  const [gateExtraAC, setGateExtraAC] = useState('')
  const [showAddACFrozen, setShowAddACFrozen] = useState(false)
  const [frozenExtraAC, setFrozenExtraAC] = useState('')
  const [showResolvedQA, setShowResolvedQA] = useState(false)
  const [copiedPath, setCopiedPath] = useState(false)
  const [submittingGate, setSubmittingGate] = useState(false)
  const [advancing, setAdvancing] = useState(false)
  const [addingAC, setAddingAC] = useState(false)
  const [checkedACs, setCheckedACs] = useState<Record<string, boolean>>({})

  // Explicit per-AC confirmation state: original/decision default checked, inferred default UNCHECKED.
  useEffect(() => {
    if (!clarifyGate) return
    setCheckedACs((prev) => {
      const next: Record<string, boolean> = {}
      for (const ac of task.agreement.acs ?? []) {
        if (ac.id in prev) {
          next[ac.id] = prev[ac.id]
        } else {
          next[ac.id] = ac.confirmed || ac.source !== 'inferred'
        }
      }
      return next
    })
  }, [clarifyGate?.id, task.agreement.acs?.length])

  const prevRunningRef = useRef(isRunning)
  const logBottomRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    if (isRunning && !prevRunningRef.current) {
      setTraceOpen(true)
    } else if (!isRunning && prevRunningRef.current) {
      setTraceOpen(false)
    }
    prevRunningRef.current = isRunning
  }, [isRunning])

  useEffect(() => {
    if (traceOpen && isRunning && !isViewingHistory) {
      logBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
    }
  }, [traceOpen, isRunning, isViewingHistory, liveEvents.length])

  // Dynamic header status derived from the actual active stage (never hardcoded to clarify!).
  let headerStatus = getTaskDisplayStatus(task)
  if (isRunning && latestRunningAttempt) {
    headerStatus = { label: `${getStageLabel(latestRunningAttempt.nodeKey)}中`, tone: 'running' }
  } else if (pendingGate) {
    headerStatus = {
      label: pendingGate.nodeKey === 'plan' ? '待答技术取舍' : '待你拍板',
      tone: 'warning',
    }
  } else if (run.status === 'failed') {
    headerStatus = { label: `${getStageLabel(activeStage)}失败`, tone: 'danger' }
  } else if (activeStage === 'plan' && planAttempt?.status === 'succeeded' && !planAttempt.stale) {
    headerStatus = { label: '待你审批方案', tone: 'warning' }
  } else if (task.status === 'accept' || run.status === 'ready_for_accept') {
    headerStatus = { label: '待业务验收', tone: 'warning' }
  } else if (task.status === 'accepted') {
    headerStatus = { label: '已验收通过', tone: 'success' }
  } else if (task.status === 'planning' && clarifyAttempt?.status === 'succeeded') {
    headerStatus = { label: `口径 v${task.agreementVersion} 已冻结`, tone: 'success' }
  }

  // Filter live stream events strictly to the attempt of the stage currently being viewed.
  const traceAttempt = viewingStage === 'accept' ? reviewAttempt : viewingAttempt
  const stageEvents = traceAttempt
    ? liveEvents.filter((ev) => ev.attemptId === traceAttempt.id)
    : []
  const formattedLines = stageEvents
    .map((ev) => ({ id: ev.id, line: formatEventLine(ev) }))
    .filter((x): x is { id: string; line: NonNullable<ReturnType<typeof formatEventLine>> } => x.line !== null)

  const toolCallCount = stageEvents.filter((ev) => ev.type === 'tool_call').length
  const stageContext = [...contextReceipts].reverse().find((c) => c.nodeKey === viewingStage)
  const injectedCount = stageContext?.injectedItems.length ?? 0

  const isLaterStageWithEvidence =
    Boolean(implementAttempt) || Boolean(reviewAttempt) || Boolean(latestReceipt)

  async function handleCopyPath() {
    try {
      await navigator.clipboard.writeText(run.workspacePath)
      setCopiedPath(true)
      setTimeout(() => setCopiedPath(false), 1500)
    } catch {
      // Ignore clipboard errors.
    }
  }

  async function handleSubmitClarifyGate() {
    if (!clarifyGate || submittingGate) return
    setSubmittingGate(true)
    try {
      const confirmedIds = Object.entries(checkedACs)
        .filter(([, checked]) => checked)
        .map(([id]) => id)
      await onResolveGate(clarifyGate, gateExtraAC, confirmedIds)
      setGateExtraAC('')
      setShowAddACInGate(false)
    } finally {
      setSubmittingGate(false)
    }
  }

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
    } finally {
      setAdvancing(false)
    }
  }

  const clarifyDone =
    !clarifyGate &&
    clarifyAttempt?.status === 'succeeded' &&
    !(isRunning && latestRunningAttempt?.nodeKey === 'clarify')

  const implementCheckerReport = parseCheckerReport(implementAttempt?.artifactsJson)

  function getStepVisualState(stepKey: string): {
    cls: string
    done: boolean
    stale: boolean
    clickable: boolean
    rounds: number
  } {
    const att = latestAttemptByNode[stepKey]
    const rounds = attemptCountByNode[stepKey] ?? 0
    const isActiveNow = stepKey === activeStage
    const isViewing = stepKey === viewingStage

    let done = false
    let stale = false
    if (stepKey === 'accept') {
      done = task.status === 'accepted'
      stale = Boolean(latestReceipt?.stale && !done)
    } else if (att) {
      stale = Boolean(att.stale)
      done = att.status === 'succeeded' && !stale && !(stepKey === 'plan' && activeStage === 'plan')
    }

    const clickable = isActiveNow || Boolean(att) || (stepKey === 'accept' && Boolean(latestReceipt))
    let cls = 'stage-step'
    if (clickable) cls += ' clickable'
    if (isViewing) cls += ' viewing'
    if (stale) cls += ' stale'
    else if (isActiveNow) cls += ' active'
    else if (done) cls += ' done'

    return { cls, done, stale, clickable, rounds }
  }

  return (
    <>
      <header className="workspace-header">
        <div className="workspace-header-inner">
          <div className="workspace-title-row">
            <div style={{ minWidth: 0, flex: 1 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                <h1 className="workspace-title">{task.title}</h1>
                <span className={`pill ${headerStatus.tone}`}>
                  <span className={`status-dot inline ${headerStatus.tone}`} />
                  {headerStatus.label}
                </span>
                <span className="pill">口径 v{task.agreementVersion}</span>
              </div>
            </div>

            {/* Header keeps ONLY History — per-stage retry lives in each stage card footer to prevent accidental downstream invalidation */}
            <div className="workspace-actions">
              {attempts.length > 0 && (
                <button
                  type="button"
                  className="btn secondary sm"
                  onClick={onOpenHistory}
                >
                  <IconHistory size={13} />
                  <span>历史 ({attempts.length})</span>
                </button>
              )}
            </div>
          </div>

          <div className="workspace-meta-row">
            <div className="stage-bar" aria-label="流程阶段">
              {pipelineSteps.map((step, idx) => {
                const st = getStepVisualState(step.key)
                return (
                  <span key={step.key} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    {idx > 0 && <span className="stage-sep">›</span>}
                    <button
                      type="button"
                      disabled={!st.clickable}
                      className={st.cls}
                      onClick={() => setSelectedStage(step.key === activeStage ? null : step.key)}
                    >
                      {st.done && !st.stale && <IconCheck size={12} />}
                      <span>{step.label}</span>
                      {st.rounds > 1 && <span className="stage-round-badge">×{st.rounds}</span>}
                      {st.stale && <span>(过期)</span>}
                    </button>
                  </span>
                )
              })}
            </div>

            <button
              type="button"
              className="path-chip"
              title="点击复制仓库目录路径"
              onClick={handleCopyPath}
            >
              {copiedPath ? <IconCheck size={12} /> : <IconCopy size={12} />}
              <span>
                {copiedPath
                  ? '已复制目录路径'
                  : run.worktreeBranch
                    ? `${run.worktreeBranch} · ${run.workspacePath}`
                    : run.workspacePath}
              </span>
            </button>
          </div>
        </div>
      </header>

      <div className="workspace-column">
        <div className="timeline">
          {/* Read-only History Inspection Banner */}
          {isViewingHistory && (
            <div className="history-banner">
              <div>
                <strong>正在回看 · {getStageLabel(viewingStage)}（只读）</strong>
                <span className="muted" style={{ marginLeft: 8 }}>
                  当前流程实际停留在「{getStageLabel(activeStage)}」
                </span>
              </div>
              <div style={{ display: 'flex', gap: 8 }}>
                {viewingStage !== 'accept' && (
                  <button
                    type="button"
                    className="btn secondary sm"
                    disabled={isRunning}
                    onClick={() => onOpenRetry(viewingStage)}
                  >
                    <IconRefresh size={13} />
                    <span>从这一步重跑</span>
                  </button>
                )}
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => setSelectedStage(null)}
                >
                  回到当前阶段
                </button>
              </div>
            </div>
          )}

          {/* 1. Compact Original Business Symptom Card */}
          <section className="surface-card">
            <div className="card-eyebrow">
              <span>{project?.name ?? '项目'} · 原始业务需求</span>
              <span>提出于 {formatRelativeTime(task.createdAt)}</span>
            </div>
            <p className="symptom-text">{task.businessSymptom}</p>
          </section>

          {/* 2. Collapsible Stage Execution Trace (for clarify / plan / implement / review) */}
          {viewingStage !== 'accept' && (traceAttempt || (isRunning && !isViewingHistory)) && (
            <section className="trace-card">
              <button
                type="button"
                className="trace-header"
                onClick={() => setTraceOpen((v) => !v)}
              >
                <div className="trace-header-left">
                  {isRunning && latestRunningAttempt?.nodeKey === viewingStage ? (
                    <span className="status-dot inline running" />
                  ) : (
                    <IconTerminal size={15} style={{ color: 'var(--text-muted)', flexShrink: 0 }} />
                  )}
                  <span className="trace-summary-text">
                    {isRunning && latestRunningAttempt?.nodeKey === viewingStage ? (
                      <>
                        <strong>
                          {formatModelLabel(traceAttempt?.resolvedProvider, traceAttempt?.resolvedModel)}
                        </strong>{' '}
                        正在执行「{getStageLabel(viewingStage)}」… · 已耗时 {elapsedSec}s
                      </>
                    ) : traceAttempt ? (
                      <>
                        「{getStageLabel(viewingStage)}」
                        {traceAttempt.status === 'failed' ? '执行未完成' : '已完成'} · 命中 {injectedCount}{' '}
                        条经验 · {toolCallCount} 次工具调用 · 耗时 {formatDuration(traceAttempt.durationMs)} ·{' '}
                        {formatModelLabel(traceAttempt.resolvedProvider, traceAttempt.resolvedModel)}
                      </>
                    ) : (
                      `等待启动「${getStageLabel(viewingStage)}」…`
                    )}
                  </span>
                </div>

                <div className="trace-header-right">
                  <span>{traceOpen ? '收起过程' : '展开过程'}</span>
                  {traceOpen ? <IconChevronDown size={14} /> : <IconChevronRight size={14} />}
                </div>
              </button>

              {traceOpen && (
                <div className="trace-body">
                  {stageContext && (
                    <div className="injected-row">
                      <span className="muted">按触发条件命中的项目经验：</span>
                      {stageContext.injectedItems.length === 0 ? (
                        <span className="pill">未命中特定经验（已静音，零多余上下文）</span>
                      ) : (
                        stageContext.injectedItems.map((it) => (
                          <span key={it.knowledgeItemId} className="pill">
                            {it.title} (v{it.version})
                          </span>
                        ))
                      )}
                    </div>
                  )}

                  <div className="trace-log-box">
                    {formattedLines.length === 0 ? (
                      <div className="muted">正在连接本机 CLI 实时输出流…</div>
                    ) : (
                      formattedLines.map(({ id, line }) => (
                        <div key={id} className={`trace-line ${line.kind}`}>
                          <span className="trace-line-label">[{line.label}]</span>
                          <span>{line.text}</span>
                        </div>
                      ))
                    )}
                    <div ref={logBottomRef} />
                  </div>

                  {traceAttempt && (
                    <div className="trace-footer">
                      <span>
                        耗时：
                        {isRunning && latestRunningAttempt?.id === traceAttempt.id
                          ? `${elapsedSec}s（进行中）`
                          : formatDuration(traceAttempt.durationMs)}
                        {traceAttempt.gateRetryCount > 0
                          ? ` · Gate 同会话续跑 ${traceAttempt.gateRetryCount} 次`
                          : ''}
                      </span>
                      <span>{formatUsage(traceAttempt)}</span>
                    </div>
                  )}
                </div>
              )}
            </section>
          )}

          {/* 3. Failed state recovery for the viewed stage */}
          {!isRunning &&
            !pendingGate &&
            viewingStage !== 'accept' &&
            viewingAttempt?.status === 'failed' && (
              <section className="surface-card hero-danger">
                <div className="hero-header">
                  <h2 className="hero-title" style={{ color: 'var(--danger)' }}>
                    <IconAlert size={17} />
                    <span>{getStageLabel(viewingStage)}执行失败</span>
                  </h2>
                  {!isViewingHistory && (
                    <button
                      type="button"
                      className="btn primary sm"
                      onClick={() => onOpenRetry(viewingStage)}
                    >
                      <IconRefresh size={13} />
                      <span>带意见或换模型重跑</span>
                    </button>
                  )}
                </div>
                <p style={{ margin: 0, fontSize: 13 }}>{viewingAttempt.errorMessage || '未知执行错误'}</p>
              </section>
            )}

          {/* ===================== STAGE: CLARIFY ===================== */}
          {viewingStage === 'clarify' && clarifyGate && !isViewingHistory && (
            <section className="surface-card hero-warning">
              <div className="hero-header">
                <h2 className="hero-title">
                  <span>待你拍板 · 冻结工作约定</span>
                </h2>
                <span className="pill warning">等待拍板</span>
              </div>

              {clarifyGate.summary && (
                <div className="callout">
                  <strong>AI 核心理解：</strong>
                  {clarifyGate.summary}
                </div>
              )}

              {(task.agreement.acs?.length ?? 0) > 0 && (
                <div>
                  <div className="section-title">逐条确认验收标准（推断项默认不勾选，避免误签）</div>
                  <div className="ac-list">
                    {task.agreement.acs!.map((ac) => {
                      const isChecked = Boolean(checkedACs[ac.id])
                      return (
                        <label key={ac.id} className="ac-item" style={{ cursor: 'pointer' }}>
                          <span className="ac-item-left">
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={(e) =>
                                setCheckedACs((prev) => ({ ...prev, [ac.id]: e.target.checked }))
                              }
                              style={{ marginTop: 3 }}
                            />
                            <span>
                              <strong style={{ color: 'var(--text-muted)', marginRight: 6 }}>{ac.id}</strong>
                              {ac.text}
                            </span>
                          </span>
                          <span className={`pill ${ac.source === 'inferred' ? 'warning' : 'success'}`}>
                            {ac.source === 'inferred' ? '推断待确认' : ac.source === 'decision' ? '拍板补充' : '原文依据'}
                          </span>
                        </label>
                      )
                    })}
                  </div>
                </div>
              )}

              {(task.agreement.upstreamSamples?.length ?? 0) > 0 && (
                <div>
                  <div className="section-title">建议核对的上游真实样例</div>
                  <ul className="compact-ul">
                    {task.agreement.upstreamSamples!.map((s, idx) => (
                      <li key={idx}>{s}</li>
                    ))}
                  </ul>
                </div>
              )}

              {clarifyGate.questions.map((q, idx) => (
                <div key={q.id} className="question-block">
                  <div className="question-prompt">
                    {idx + 1}. {q.prompt}
                    {q.required && <span style={{ color: 'var(--danger)', marginLeft: 4 }}>*</span>}
                  </div>

                  {q.kind === 'choice' && q.options && q.options.length > 0 ? (
                    <div className="choice-list">
                      {q.options.map((opt) => {
                        const selected = gateAnswers[q.id] === opt
                        const isRec = matchesRecommended(opt, q.recommended)
                        return (
                          <label key={opt} className={`choice-card ${selected ? 'selected' : ''}`}>
                            <span className="choice-card-left">
                              <input
                                type="radio"
                                name={`gate-${clarifyGate.id}-${q.id}`}
                                checked={selected}
                                onChange={() => onChangeGateAnswer(q.id, opt)}
                              />
                              <span>{opt}</span>
                            </span>
                            {isRec && <span className="pill success">建议参考</span>}
                          </label>
                        )
                      })}
                      <input
                        className="field-input"
                        value={q.options.includes(gateAnswers[q.id] ?? '') ? '' : (gateAnswers[q.id] ?? '')}
                        onChange={(e) => onChangeGateAnswer(q.id, e.target.value)}
                        placeholder="或直接输入你的自由回复 / 改写方案（留空则采用上方所选）"
                      />
                    </div>
                  ) : (
                    <textarea
                      className="field-textarea"
                      value={gateAnswers[q.id] ?? ''}
                      onChange={(e) => onChangeGateAnswer(q.id, e.target.value)}
                      placeholder="请输入你的决定、现场报错或上游响应样例（若暂缺可写「暂缺，先按既定口径处理」）"
                    />
                  )}
                </div>
              ))}

              <div style={{ marginTop: 14 }}>
                {!showAddACInGate ? (
                  <button
                    type="button"
                    className="btn ghost sm"
                    style={{ paddingLeft: 0 }}
                    onClick={() => setShowAddACInGate(true)}
                  >
                    <IconPlus size={13} />
                    <span>顺手补充一条新的验收标准（可选）</span>
                  </button>
                ) : (
                  <div>
                    <label className="field-label">补充新的 AC</label>
                    <input
                      className="field-input"
                      value={gateExtraAC}
                      onChange={(e) => setGateExtraAC(e.target.value)}
                      placeholder="例如：未知响应形态必须记录 traceId 并明确中断报错"
                    />
                  </div>
                )}
              </div>

              <div className="hero-footer">
                <button
                  type="button"
                  className="btn secondary sm"
                  disabled={isRunning}
                  onClick={() => onOpenRetry('clarify')}
                >
                  <IconRefresh size={13} />
                  <span>重跑澄清</span>
                </button>
                <button
                  type="button"
                  className="btn primary"
                  disabled={submittingGate}
                  onClick={handleSubmitClarifyGate}
                >
                  {submittingGate ? '正在冻结口径…' : `确认拍板并冻结口径 v${task.agreementVersion + 1}`}
                </button>
              </div>
            </section>
          )}

          {viewingStage === 'clarify' && clarifyDone && (
            <section className="surface-card hero-success">
              <div className="hero-header">
                <h2 className="hero-title">
                  <IconCheckCircle size={18} style={{ color: 'var(--success)' }} />
                  <span>工作约定已冻结 · 口径 v{task.agreementVersion}</span>
                </h2>
                <span className="pill success">口径已冻结</span>
              </div>

              {task.agreement.summary && (
                <div className="callout success">
                  <strong>核心目标：</strong>
                  {task.agreement.summary}
                </div>
              )}

              {(task.agreement.acs?.length ?? 0) > 0 && (
                <div>
                  <div className="section-title">验收标准清单 ({task.agreement.acs!.length})</div>
                  <div className="ac-list">
                    {task.agreement.acs!.map((ac) => (
                      <div key={ac.id} className="ac-item">
                        <div className="ac-item-left">
                          <IconCheckCircle
                            size={15}
                            className="ac-check"
                            style={{ color: ac.confirmed ? 'var(--success)' : 'var(--warning)' }}
                          />
                          <span>
                            <strong>{ac.id}</strong> {ac.text}
                          </span>
                        </div>
                        <div style={{ display: 'flex', gap: 6, flexShrink: 0 }}>
                          <span className={`pill ${ac.confirmed ? 'success' : 'warning'}`}>
                            {ac.confirmed ? '已确认' : '待确认/待取样'}
                          </span>
                          <span className="pill">v{ac.updatedInVersion}</span>
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {(task.agreement.decisions?.length ?? 0) > 0 && (
                <div>
                  <div className="section-title">人类拍板结论 ({task.agreement.decisions!.length})</div>
                  <div className="decision-summary-list">
                    {task.agreement.decisions!.map((d, idx) => (
                      <div key={idx} className="decision-summary-item">
                        <div className="muted">{d.prompt}</div>
                        <div className="decision-answer">→ {d.answer}</div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {latestResolvedClarifyGate && (
                <div className="review-qa-toggle">
                  <button
                    type="button"
                    className="btn ghost sm"
                    style={{ paddingLeft: 0 }}
                    onClick={() => setShowResolvedQA((v) => !v)}
                  >
                    {showResolvedQA ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                    <span>回看原决策卡完整问答（{latestResolvedClarifyGate.questions.length} 题）</span>
                  </button>

                  {showResolvedQA && (
                    <div style={{ marginTop: 8, display: 'flex', flexDirection: 'column', gap: 10 }}>
                      {latestResolvedClarifyGate.questions.map((q, idx) => (
                        <div key={q.id} className="decision-summary-item">
                          <div style={{ fontWeight: 550 }}>
                            {idx + 1}. {q.prompt}
                          </div>
                          {q.options && q.options.length > 0 ? (
                            <div style={{ marginTop: 4, display: 'flex', flexDirection: 'column', gap: 3 }}>
                              {q.options.map((opt) => {
                                const chosen = q.answer === opt
                                return (
                                  <div
                                    key={opt}
                                    style={{
                                      fontSize: 12,
                                      color: chosen ? 'var(--success)' : 'var(--text-muted)',
                                      fontWeight: chosen ? 600 : 400,
                                    }}
                                  >
                                    {chosen ? '● ' : '○ '}
                                    {opt}
                                  </div>
                                )
                              })}
                            </div>
                          ) : (
                            <div className="decision-answer">→ {q.answer || '未填写'}</div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {showAddACFrozen && (
                <div style={{ marginTop: 12 }}>
                  <label className="field-label">
                    补充或变更 AC（将自动升级为口径 v{task.agreementVersion + 1}
                    {isLaterStageWithEvidence ? '，并让当前编码与审查回执标为已过期' : ''}）
                  </label>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <input
                      className="field-input"
                      value={frozenExtraAC}
                      onChange={(e) => setFrozenExtraAC(e.target.value)}
                      placeholder="输入新增或调整后的验收标准…"
                    />
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={!frozenExtraAC.trim() || addingAC}
                      onClick={handleAddFrozenAC}
                    >
                      {addingAC ? '保存中…' : '升级口径'}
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

              {!isViewingHistory && (
                <div className="hero-footer">
                  <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                    <button
                      type="button"
                      className="btn secondary sm"
                      onClick={() => setShowAddACFrozen((v) => !v)}
                    >
                      <IconPlus size={13} />
                      <span>补充或变更 AC</span>
                    </button>
                    <button
                      type="button"
                      className="btn secondary sm"
                      disabled={isRunning}
                      onClick={() => onOpenRetry('clarify')}
                    >
                      <IconRefresh size={13} />
                      <span>重新澄清</span>
                    </button>
                  </div>

                  <button
                    type="button"
                    className="btn primary"
                    disabled={isRunning || advancing}
                    onClick={() => handleAdvanceClick({ expectedAttemptId: clarifyAttempt?.id })}
                  >
                    {advancing ? '正在启动方案…' : '下一步：生成施工方案'}
                  </button>
                </div>
              )}
            </section>
          )}

          {/* ===================== STAGE: PLAN ===================== */}
          {viewingStage === 'plan' && planAttempt && planAttempt.status !== 'running' && planAttempt.status !== 'failed' && (
            <PlanApprovalCard
              run={run}
              planAttempt={planAttempt}
              pendingGate={planGate}
              gateAnswers={gateAnswers}
              readOnly={isViewingHistory}
              busy={isRunning || advancing}
              onChangeGateAnswer={onChangeGateAnswer}
              onResolveGate={(gate) => onResolveGate(gate, '', [])}
              onApproveAndImplement={({ useWorktree, promptOverride }) =>
                handleAdvanceClick({
                  expectedAttemptId: planAttempt.id,
                  useWorktree,
                  promptOverride,
                })
              }
              onOpenRetry={() => onOpenRetry('plan')}
            />
          )}

          {/* ===================== STAGE: IMPLEMENT & CHECKER ===================== */}
          {viewingStage === 'implement' && (
            <section className="surface-card">
              <div className="hero-header">
                <h2 className="hero-title">
                  <span>编码实现与确定性自检</span>
                </h2>
                {implementAttempt && (
                  <span
                    className={`pill ${
                      implementAttempt.status === 'running'
                        ? 'running'
                        : implementCheckerReport?.passed
                          ? 'success'
                          : implementAttempt.status === 'failed'
                            ? 'danger'
                            : 'neutral'
                    }`}
                  >
                    {implementAttempt.status === 'running'
                      ? '编码自检中'
                      : implementCheckerReport?.passed
                        ? '自检已通过'
                        : implementAttempt.status === 'failed'
                          ? '需要介入'
                          : '待检查'}
                  </span>
                )}
              </div>

              {implementCheckerReport ? (
                <CheckerReportPanel report={implementCheckerReport} defaultExpanded />
              ) : (
                <div className="muted">
                  {isRunning
                    ? '编码完成后将自动执行仓库确定性检查与增量 Diff 红线扫描（失败将自动回灌模型修复，最多 2 轮）。'
                    : '尚未产出确定性自检报告。'}
                </div>
              )}

              {!isViewingHistory && !isRunning && (
                <div className="hero-footer">
                  <button
                    type="button"
                    className="btn secondary sm"
                    onClick={() => onOpenRetry('implement')}
                  >
                    <IconRefresh size={13} />
                    <span>带意见重跑编码自检</span>
                  </button>
                  {implementCheckerReport?.passed && (
                    <button
                      type="button"
                      className="btn primary sm"
                      disabled={advancing}
                      onClick={() => handleAdvanceClick()}
                    >
                      {advancing ? '正在启动审查…' : '进入异构审查'}
                    </button>
                  )}
                </div>
              )}
            </section>
          )}

          {/* ===================== STAGE: REVIEW ===================== */}
          {viewingStage === 'review' && (
            <section className="surface-card">
              <div className="hero-header">
                <h2 className="hero-title">
                  <span>异构模型交叉审查</span>
                </h2>
                <span className={`pill ${isRunning ? 'running' : reviewAttempt?.status === 'succeeded' ? 'success' : 'neutral'}`}>
                  {isRunning ? '正在审查真实 Diff' : reviewAttempt?.status === 'succeeded' ? '审查通过' : '等待审查'}
                </span>
              </div>
              <p className="muted" style={{ margin: 0 }}>
                异构审查模型基于真实增量 Git Diff 与确定性自检实测报告逐条核对 AC；发现阻塞项将自动回灌编码模型修复，通过后生成可验收交付回执。
              </p>
              {!isViewingHistory && !isRunning && (
                <div className="hero-footer">
                  <button
                    type="button"
                    className="btn secondary sm"
                    onClick={() => onOpenRetry('review')}
                  >
                    <IconRefresh size={13} />
                    <span>重跑异构审查</span>
                  </button>
                </div>
              )}
            </section>
          )}

          {/* ===================== STAGE: ACCEPT ===================== */}
          {viewingStage === 'accept' && latestReceipt && (
            <>
              <AcceptanceReceiptCard
                task={task}
                run={run}
                receipt={latestReceipt}
                workspaceState={workspaceState}
                decisions={acceptanceDecisions}
                busy={isRunning || advancing}
                onAccept={(receiptId) =>
                  onDecideAcceptance({
                    deliveryReceiptId: receiptId,
                    outcome: 'accepted',
                  })
                }
                onReject={({ receiptId, reason, targetReworkNode, autoStartRework }) =>
                  onDecideAcceptance({
                    deliveryReceiptId: receiptId,
                    outcome: 'rejected',
                    reason,
                    targetReworkNode,
                    autoStartRework,
                  })
                }
                onRerunReview={() => handleAdvanceClick()}
              />

              {/* Allow adding/amending AC right from acceptance to verify stale guard cleanly */}
              {task.status !== 'accepted' && !isViewingHistory && (
                <section className="surface-card">
                  {!showAddACFrozen ? (
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                      <span className="muted" style={{ fontSize: 12.5 }}>
                        发现遗漏需求口径？可补充新 AC（系统会自动升级口径并拦截旧回执）。
                      </span>
                      <button
                        type="button"
                        className="btn secondary sm"
                        onClick={() => setShowAddACFrozen(true)}
                      >
                        <IconPlus size={13} />
                        <span>补充或变更 AC</span>
                      </button>
                    </div>
                  ) : (
                    <div>
                      <label className="field-label" style={{ marginTop: 0, color: 'var(--warning)' }}>
                        注意：新增或变更 AC 将升级口径至 v{task.agreementVersion + 1}，并让当前编码与回执标为已过期
                      </label>
                      <div style={{ display: 'flex', gap: 8 }}>
                        <input
                          className="field-input"
                          value={frozenExtraAC}
                          onChange={(e) => setFrozenExtraAC(e.target.value)}
                          placeholder="输入新增或调整后的验收标准…"
                        />
                        <button
                          type="button"
                          className="btn primary sm"
                          disabled={!frozenExtraAC.trim() || addingAC}
                          onClick={handleAddFrozenAC}
                        >
                          {addingAC ? '保存中…' : '确认升级口径'}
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
          )}
        </div>
      </div>
    </>
  )
}
