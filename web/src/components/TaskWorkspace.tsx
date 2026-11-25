import { useEffect, useMemo, useRef, useState } from 'react'
import type { AttemptEvent, NodeAttempt, Project, RunDetailResponse } from '../types'
import {
  formatDuration,
  formatEventLine,
  formatModelLabel,
  formatRelativeTime,
  formatUsage,
  getStageLabel,
  getTaskDisplayStatus,
  parseCheckerReport,
} from '../utils'
import { AcceptanceReceiptCard } from './AcceptanceReceiptCard'
import { AlignmentStageView } from './AlignmentStageView'
import { CheckerReportPanel } from './CheckerReportPanel'
import {
  IconAlert,
  IconCheck,
  IconChevronDown,
  IconChevronRight,
  IconCopy,
  IconHistory,
  IconPlus,
  IconRefresh,
  IconTerminal,
} from './Icons'

interface TaskWorkspaceProps {
  detail: RunDetailResponse
  project?: Project
  liveEvents: AttemptEvent[]
  elapsedSec: number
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
    useWorktree?: boolean
    autoAdvance?: boolean
  }) => Promise<void>
  onAdvanceRun: (input: {
    expectedAttemptId?: string
    useWorktree?: boolean
    promptOverride?: string
  }) => Promise<void>
  onBindProjectRepo: (repoPath: string) => Promise<void>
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
  { key: 'clarify', label: '产品需求' },
  { key: 'plan', label: '技术方案' },
  { key: 'implement', label: '编码自检' },
  { key: 'review', label: '异构审查' },
  { key: 'accept', label: '业务验收' },
]

export function TaskWorkspace({
  detail,
  project,
  liveEvents,
  elapsedSec,
  onAddAC,
  onReplyStage,
  onConfirmStage,
  onAdvanceRun,
  onBindProjectRepo,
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

  const [selectedStage, setSelectedStage] = useState<string | null>(null)
  useEffect(() => {
    setSelectedStage(null)
  }, [run.id, activeStage])

  const viewingStage = selectedStage ?? activeStage
  const isViewingHistory = viewingStage !== activeStage
  const isAlignmentStage = viewingStage === 'clarify' || viewingStage === 'plan'
  const isProductView = viewingStage === 'clarify'

  const viewingAttempt = latestAttemptByNode[viewingStage]
  const implementAttempt = latestAttemptByNode.implement
  const reviewAttempt = latestAttemptByNode.review

  const [traceOpen, setTraceOpen] = useState(isRunning)
  const [showAddACFrozen, setShowAddACFrozen] = useState(false)
  const [frozenExtraAC, setFrozenExtraAC] = useState('')
  const [copiedPath, setCopiedPath] = useState(false)
  const [advancing, setAdvancing] = useState(false)
  const [addingAC, setAddingAC] = useState(false)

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

  let headerStatus = getTaskDisplayStatus(task)
  if (isRunning && latestRunningAttempt) {
    headerStatus = { label: `${getStageLabel(latestRunningAttempt.nodeKey)}中`, tone: 'running' }
  } else if (pendingGate) {
    headerStatus = {
      label: pendingGate.nodeKey === 'plan' ? '技术方案待确认' : '需求对话中',
      tone: 'warning',
    }
  } else if (run.status === 'failed') {
    headerStatus = { label: `${getStageLabel(activeStage)}失败`, tone: 'danger' }
  } else if (task.status === 'accept' || run.status === 'ready_for_accept') {
    headerStatus = { label: '待业务验收', tone: 'warning' }
  } else if (task.status === 'accepted') {
    headerStatus = { label: '已验收通过', tone: 'success' }
  } else if (task.status === 'planning' && latestAttemptByNode.clarify?.status === 'succeeded') {
    headerStatus = { label: `需求 v${task.agreementVersion} 已定稿`, tone: 'success' }
  }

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

  async function handleCopyPath() {
    try {
      await navigator.clipboard.writeText(run.workspacePath)
      setCopiedPath(true)
      setTimeout(() => setCopiedPath(false), 1500)
    } catch {
      // Ignore clipboard errors.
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
      done = att.status === 'succeeded' && !stale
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
        <div className={`workspace-header-inner ${isAlignmentStage ? 'wide' : ''}`}>
          <div className="workspace-title-row">
            <div style={{ minWidth: 0, flex: 1 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                <h1 className="workspace-title">{task.title}</h1>
                <span className={`pill ${headerStatus.tone}`}>
                  <span className={`status-dot inline ${headerStatus.tone}`} />
                  {headerStatus.label}
                </span>
                {!isProductView && <span className="pill">口径 v{task.agreementVersion}</span>}
              </div>
            </div>

            <div className="workspace-actions">
              {attempts.length > 0 && (
                <button type="button" className="btn secondary sm" onClick={onOpenHistory}>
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
                      {st.rounds > 1 && (step.key === 'implement' || step.key === 'review') && (
                        <span className="stage-round-badge">×{st.rounds}</span>
                      )}
                      {st.stale && <span>(过期)</span>}
                    </button>
                  </span>
                )
              })}
            </div>

            {/* Hide repository path chip in product clarify stage to keep business view code-free! */}
            {!isProductView && run.workspacePath && (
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
            )}
          </div>
        </div>
      </header>

      <div className={`workspace-column ${isAlignmentStage ? 'wide' : ''}`}>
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

          {/* ===================== STAGE 1 & 2: MULTI-TURN SPLIT-PANE ALIGNMENT ===================== */}
          {isAlignmentStage && (
            <AlignmentStageView
              stage={viewingStage as 'clarify' | 'plan'}
              task={task}
              run={run}
              project={project}
              attempts={attempts}
              liveEvents={liveEvents}
              elapsedSec={elapsedSec}
              isRunning={isRunning}
              readOnly={isViewingHistory}
              onSendReply={onReplyStage}
              onConfirmDraft={onConfirmStage}
              onAdvanceToPlan={(expectedAttemptId) => handleAdvanceClick({ expectedAttemptId })}
              onBindProjectRepo={onBindProjectRepo}
              onOpenRetry={onOpenRetry}
            />
          )}

          {/* ===================== STAGES 3-5: IMPLEMENT / REVIEW / ACCEPT ===================== */}
          {!isAlignmentStage && (
            <>
              <section className="surface-card">
                <div className="card-eyebrow">
                  <span>{project?.name ?? '项目'} · 冻结需求摘要</span>
                  <span>提出于 {formatRelativeTime(task.createdAt)}</span>
                </div>
                <p className="symptom-text">{task.agreement.summary || task.businessSymptom}</p>
              </section>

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
                            <span className="pill">未命中特定经验（已静音）</span>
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
                          </span>
                          <span>{formatUsage(traceAttempt)}</span>
                        </div>
                      )}
                    </div>
                  )}
                </section>
              )}

              {!isRunning &&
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
                        ? '编码完成后将自动执行仓库确定性检查与增量 Diff 红线扫描（失败自动回灌模型修复，最多 2 轮）。'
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

              {viewingStage === 'review' && (
                <section className="surface-card">
                  <div className="hero-header">
                    <h2 className="hero-title">
                      <span>异构模型交叉审查</span>
                    </h2>
                    <span
                      className={`pill ${
                        isRunning ? 'running' : reviewAttempt?.status === 'succeeded' ? 'success' : 'neutral'
                      }`}
                    >
                      {isRunning ? '正在审查真实 Diff' : reviewAttempt?.status === 'succeeded' ? '审查通过' : '等待审查'}
                    </span>
                  </div>
                  <p className="muted" style={{ margin: 0 }}>
                    异构审查模型基于真实增量 Git Diff 与确定性自检实测报告逐条核对验收场景；发现阻塞项将自动回灌编码模型修复，通过后生成可验收交付回执。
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

                  {task.status !== 'accepted' && !isViewingHistory && (
                    <section className="surface-card">
                      {!showAddACFrozen ? (
                        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                          <span className="muted" style={{ fontSize: 12.5 }}>
                            发现遗漏验收场景？可补充新条目（系统会自动升级口径并拦截旧回执）。
                          </span>
                          <button
                            type="button"
                            className="btn secondary sm"
                            onClick={() => setShowAddACFrozen(true)}
                          >
                            <IconPlus size={13} />
                            <span>补充或变更验收场景</span>
                          </button>
                        </div>
                      ) : (
                        <div>
                          <label className="field-label" style={{ marginTop: 0, color: 'var(--warning)' }}>
                            注意：新增或变更验收场景将升级口径至 v{task.agreementVersion + 1}，并让当前编码与回执标为已过期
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
            </>
          )}
        </div>
      </div>
    </>
  )
}
