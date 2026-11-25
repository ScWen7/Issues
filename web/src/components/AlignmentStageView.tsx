import { KeyboardEvent, useEffect, useMemo, useRef, useState } from 'react'
import type {
  AttemptEvent,
  ClarifyDraftPayload,
  NodeAttempt,
  PlanPayload,
  ProductConflict,
  Project,
  Run,
  Task,
} from '../types'
import {
  formatDuration,
  formatEventLine,
  formatUsage,
  matchesRecommended,
  parseClarifyPayload,
  parsePlanPayload,
} from '../utils'
import {
  IconAlert,
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
  IconRefresh,
  IconSend,
  IconTerminal,
} from './Icons'

interface AlignmentStageViewProps {
  stage: 'clarify' | 'plan'
  task: Task
  run: Run
  project?: Project
  attempts: NodeAttempt[]
  liveEvents: AttemptEvent[]
  elapsedSec: number
  isRunning: boolean
  readOnly: boolean
  onSendReply: (input: {
    nodeKey: 'clarify' | 'plan'
    message: string
    expectedAttemptId?: string
    reopenClarify?: boolean
  }) => Promise<void>
  onConfirmDraft: (input: {
    nodeKey: 'clarify' | 'plan'
    expectedAttemptId: string
    useWorktree?: boolean
    autoAdvance?: boolean
  }) => Promise<void>
  onAdvanceToPlan: (expectedAttemptId?: string) => Promise<void>
  onBindProjectRepo: (repoPath: string) => Promise<void>
  onOpenRetry: (nodeKey: string) => void
}

function sameJSON(a: unknown, b: unknown): boolean {
  return JSON.stringify(a ?? null) === JSON.stringify(b ?? null)
}

export function AlignmentStageView({
  stage,
  task,
  run,
  project,
  attempts,
  liveEvents,
  elapsedSec,
  isRunning,
  readOnly,
  onSendReply,
  onConfirmDraft,
  onAdvanceToPlan,
  onBindProjectRepo,
  onOpenRetry,
}: AlignmentStageViewProps) {
  const stageAttempts = useMemo(
    () => attempts.filter((a) => a.nodeKey === stage),
    [attempts, stage],
  )
  // Prefer attempts from the latest activation so reopened rounds stay clean, while older rounds remain in version dropdown.
  const latestAttempt = stageAttempts[stageAttempts.length - 1]
  const activeAttempts = useMemo(() => {
    if (!latestAttempt) return []
    return stageAttempts.filter((a) => a.activationId === latestAttempt.activationId)
  }, [stageAttempts, latestAttempt])

  const [selectedDraftIdx, setSelectedDraftIdx] = useState<number>(-1)
  useEffect(() => {
    setSelectedDraftIdx(-1)
  }, [run.id, stage, stageAttempts.length])

  const completedAttempts = useMemo(
    () => stageAttempts.filter((a) => Boolean(a.gatePayloadJson)),
    [stageAttempts],
  )
  const draftIdx =
    selectedDraftIdx >= 0 && selectedDraftIdx < completedAttempts.length
      ? selectedDraftIdx
      : completedAttempts.length - 1
  const inspectedAttempt = draftIdx >= 0 ? completedAttempts[draftIdx] : undefined
  const prevInspectedAttempt = draftIdx > 0 ? completedAttempts[draftIdx - 1] : undefined
  const isViewingLatestDraft = draftIdx === completedAttempts.length - 1

  const clarifyDraft: ClarifyDraftPayload | null =
    stage === 'clarify' ? parseClarifyPayload(inspectedAttempt) : null
  const prevClarifyDraft: ClarifyDraftPayload | null =
    stage === 'clarify' ? parseClarifyPayload(prevInspectedAttempt) : null
  const planDraft: PlanPayload | null =
    stage === 'plan' ? parsePlanPayload(inspectedAttempt) : null
  const prevPlanDraft: PlanPayload | null =
    stage === 'plan' ? parsePlanPayload(prevInspectedAttempt) : null

  const [inputText, setInputText] = useState('')
  const [sending, setSending] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [expandedTraceId, setExpandedTraceId] = useState<string>('')
  const [mobileDraftOpen, setMobileDraftOpen] = useState(false)
  const [stepsOpen, setStepsOpen] = useState(false)
  const [showAllRisks, setShowAllRisks] = useState(false)
  const [useWorktree, setUseWorktree] = useState(Boolean(run.worktreeBranch))
  const [showWorktreeToggle, setShowWorktreeToggle] = useState(false)
  const [bindRepoInput, setBindRepoInput] = useState(project?.repoPath ?? '')
  const [bindingRepo, setBindingRepo] = useState(false)

  const inputRef = useRef<HTMLTextAreaElement | null>(null)
  const chatBottomRef = useRef<HTMLDivElement | null>(null)

  const runningThisStage = Boolean(
    isRunning && latestAttempt?.status === 'running',
  )

  useEffect(() => {
    if (runningThisStage && latestAttempt) {
      setExpandedTraceId(latestAttempt.id)
    }
  }, [runningThisStage, latestAttempt?.id])

  useEffect(() => {
    chatBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [activeAttempts.length, runningThisStage])

  const isStageFrozen =
    !runningThisStage &&
    Boolean(latestAttempt && latestAttempt.status === 'succeeded' && !latestAttempt.stale)

  const effectiveRepoPath = run.workspacePath || project?.repoPath || ''

  function appendToInput(snippet: string) {
    setInputText((prev) => {
      const trimmed = prev.trim()
      return trimmed ? `${trimmed}\n${snippet}` : snippet
    })
    setTimeout(() => inputRef.current?.focus(), 20)
  }

  async function handleSend(overrideMsg?: string) {
    const msg = (overrideMsg ?? inputText).trim()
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

  async function handleAcceptAllRecommended(questions: NonNullable<ClarifyDraftPayload['questions']>) {
    const lines = questions
      .map((q) => {
        const rec =
          q.options?.find((opt) => matchesRecommended(opt, q.recommended)) ||
          q.recommended ||
          q.options?.[0]
        return rec ? `- 关于「${q.prompt}」：采纳建议（${rec}）` : ''
      })
      .filter(Boolean)
    if (lines.length === 0) return
    await handleSend(`请按以下建议更新草案：\n${lines.join('\n')}`)
  }

  async function handleConfirm() {
    if (!latestAttempt || confirming || isRunning || readOnly) return
    setConfirming(true)
    try {
      await onConfirmDraft({
        nodeKey: stage,
        expectedAttemptId: latestAttempt.id,
        useWorktree: stage === 'plan' ? useWorktree : undefined,
        autoAdvance: false,
      })
    } finally {
      setConfirming(false)
    }
  }

  async function handleReopenClarify(conflict: ProductConflict) {
    if (sending || isRunning || readOnly) return
    setSending(true)
    try {
      const msg = `技术看源码发现边界冲突，请协助调整产品需求：\n- 原需求：${conflict.product_item}\n- 技术现状：${conflict.technical_reality}${
        conflict.tradeoff_suggestion ? `\n- 可选折中建议：${conflict.tradeoff_suggestion}` : ''
      }`
      await onSendReply({
        nodeKey: 'clarify',
        message: msg,
        reopenClarify: true,
      })
    } finally {
      setSending(false)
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

  // Count pending/unsettled items for concise badges (never blocks confirming!).
  const pendingItemsCount = useMemo(() => {
    if (stage === 'clarify' && clarifyDraft) {
      const inferredACs = (clarifyDraft.acs ?? []).filter((a) => a.source === 'inferred' && !a.confirmed).length
      const qs = clarifyDraft.questions?.length ?? 0
      return inferredACs + qs
    }
    if (stage === 'plan' && planDraft) {
      return (planDraft.product_conflicts?.length ?? 0) + (planDraft.questions?.length ?? 0)
    }
    return 0
  }, [stage, clarifyDraft, planDraft])

  // Section-level diff detection against previous draft round.
  const clarifyUpdated = {
    goal: Boolean(prevClarifyDraft && !sameJSON(clarifyDraft?.restatement, prevClarifyDraft.restatement)),
    stories: Boolean(prevClarifyDraft && !sameJSON(clarifyDraft?.user_stories, prevClarifyDraft.user_stories)),
    scope: Boolean(
      prevClarifyDraft &&
        (!sameJSON(clarifyDraft?.in_scope, prevClarifyDraft.in_scope) ||
          !sameJSON(clarifyDraft?.out_of_scope, prevClarifyDraft.out_of_scope)),
    ),
    scenarios: Boolean(prevClarifyDraft && !sameJSON(clarifyDraft?.acs, prevClarifyDraft.acs)),
  }

  const planUpdated = {
    summary: Boolean(prevPlanDraft && !sameJSON(planDraft?.summary, prevPlanDraft.summary)),
    boundaries: Boolean(
      prevPlanDraft &&
        (!sameJSON(planDraft?.technical_boundaries, prevPlanDraft.technical_boundaries) ||
          !sameJSON(planDraft?.product_conflicts, prevPlanDraft.product_conflicts)),
    ),
    steps: Boolean(prevPlanDraft && !sameJSON(planDraft?.steps, prevPlanDraft.steps)),
    risks: Boolean(
      prevPlanDraft && !sameJSON(planDraft?.adversarial_self_review, prevPlanDraft.adversarial_self_review),
    ),
  }

  function renderDraftCard() {
    const versionNum = draftIdx + 1
    return (
      <aside className="draft-pane">
        <div className="draft-card">
          <div className="draft-card-header">
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
              <h2 className="draft-card-title">
                {stage === 'clarify' ? '产品需求' : '技术方案'} ·{' '}
                {isStageFrozen && isViewingLatestDraft
                  ? stage === 'clarify'
                    ? `已冻结 v${task.agreementVersion}`
                    : '已批准'
                  : `草案 v${Math.max(1, versionNum)}`}
              </h2>
            </div>

            {completedAttempts.length > 1 && (
              <select
                className="select-pill"
                aria-label="切换草案历史版本"
                value={draftIdx}
                onChange={(e) => setSelectedDraftIdx(Number(e.target.value))}
              >
                {completedAttempts.map((a, idx) => (
                  <option key={a.id} value={idx}>
                    v{idx + 1}
                    {idx === completedAttempts.length - 1 ? '（最新）' : ''}
                  </option>
                ))}
              </select>
            )}
          </div>

          {!inspectedAttempt && (
            <div className="draft-empty">
              {runningThisStage
                ? stage === 'clarify'
                  ? 'AI 正在结合你的描述整理第一版产品需求草案…'
                  : 'AI 正在只读分析仓库源码，整理技术边界与施工方案…'
                : '发送消息开始整理草案。'}
            </div>
          )}

          {/* ================= PRODUCT REQUIREMENT DRAFT (NO CODE) ================= */}
          {stage === 'clarify' && clarifyDraft && (
            <div className="draft-sections">
              {/* 1. One-line goal */}
              <div
                className={`draft-section ${clarifyUpdated.goal ? 'updated' : ''}`}
                onClick={() => !readOnly && appendToInput('关于「一句话目标」，请调整为：')}
                title="点击引用到对话输入框"
              >
                <div className="draft-section-head">
                  <span>一句话目标</span>
                  {clarifyUpdated.goal && <span className="pill running">本轮更新</span>}
                </div>
                <p className="draft-text">{clarifyDraft.restatement || task.businessSymptom}</p>
              </div>

              {/* 2. User stories */}
              <div
                className={`draft-section ${clarifyUpdated.stories ? 'updated' : ''}`}
                onClick={() => !readOnly && appendToInput('关于「用户故事」，补充或调整：')}
                title="点击引用到对话输入框"
              >
                <div className="draft-section-head">
                  <span>用户故事</span>
                  {clarifyUpdated.stories && <span className="pill running">本轮更新</span>}
                </div>
                {(clarifyDraft.user_stories?.length ?? 0) > 0 ? (
                  <ul className="compact-ul">
                    {clarifyDraft.user_stories!.map((s, i) => (
                      <li key={i}>{s}</li>
                    ))}
                  </ul>
                ) : (
                  <div className="muted" style={{ fontSize: 12 }}>
                    可在左侧对话中补充目标角色和使用场景
                  </div>
                )}
              </div>

              {/* 3. Scope boundaries: Do / Don't two columns */}
              <div
                className={`draft-section ${clarifyUpdated.scope ? 'updated' : ''}`}
                onClick={() => !readOnly && appendToInput('关于「功能边界（做/不做）」，请调整：')}
                title="点击引用到对话输入框"
              >
                <div className="draft-section-head">
                  <span>功能边界</span>
                  {clarifyUpdated.scope && <span className="pill running">本轮更新</span>}
                </div>
                <div className="scope-grid">
                  <div className="scope-col">
                    <div className="scope-col-title do">本期要做</div>
                    {(clarifyDraft.in_scope?.length ?? 0) > 0 ? (
                      <ul className="compact-ul">
                        {clarifyDraft.in_scope!.map((s, i) => (
                          <li key={i}>{s}</li>
                        ))}
                      </ul>
                    ) : (
                      <div className="muted" style={{ fontSize: 12 }}>待补充</div>
                    )}
                  </div>
                  <div className="scope-col">
                    <div className="scope-col-title dont">明确不做</div>
                    {(clarifyDraft.out_of_scope?.length ?? 0) > 0 ? (
                      <ul className="compact-ul">
                        {clarifyDraft.out_of_scope!.map((s, i) => (
                          <li key={i}>{s}</li>
                        ))}
                      </ul>
                    ) : (
                      <div className="muted" style={{ fontSize: 12 }}>暂无排除项</div>
                    )}
                  </div>
                </div>
              </div>

              {/* 4. Business acceptance scenarios (plain language, no AC-1 codes!) */}
              <div
                className={`draft-section ${clarifyUpdated.scenarios ? 'updated' : ''}`}
                onClick={() => !readOnly && appendToInput('关于「验收场景」，请修改或新增：')}
                title="点击引用到对话输入框"
              >
                <div className="draft-section-head">
                  <span>验收场景 ({clarifyDraft.acs?.length ?? 0})</span>
                  {clarifyUpdated.scenarios && <span className="pill running">本轮更新</span>}
                </div>
                {(clarifyDraft.acs?.length ?? 0) > 0 ? (
                  <div className="scenario-list">
                    {clarifyDraft.acs!.map((ac, idx) => (
                      <div key={ac.id || idx} className="scenario-item">
                        <span>{ac.text}</span>
                        {ac.source === 'inferred' && !ac.confirmed && !isStageFrozen && (
                          <span className="pill warning">待定</span>
                        )}
                      </div>
                    ))}
                  </div>
                ) : (
                  <div className="muted" style={{ fontSize: 12 }}>待补充业务验收表现</div>
                )}
              </div>
            </div>
          )}

          {/* ================= TECHNICAL PLAN DRAFT (READS SOURCE CODE) ================= */}
          {stage === 'plan' && planDraft && (
            <div className="draft-sections">
              {/* 1. One-line technical plan */}
              <div
                className={`draft-section ${planUpdated.summary ? 'updated' : ''}`}
                onClick={() => !readOnly && appendToInput('关于「一句话方案」，请调整：')}
                title="点击引用到对话输入框"
              >
                <div className="draft-section-head">
                  <span>一句话方案</span>
                  {planUpdated.summary && <span className="pill running">本轮更新</span>}
                </div>
                <p className="draft-text">{planDraft.summary}</p>
              </div>

              {/* 2. Technical boundaries & product conflicts (pinned high with warning tone!) */}
              {((planDraft.product_conflicts?.length ?? 0) > 0 ||
                (planDraft.technical_boundaries?.length ?? 0) > 0 ||
                (planDraft.upstream_samples?.length ?? 0) > 0) && (
                <div
                  className={`draft-section conflict-section ${planUpdated.boundaries ? 'updated' : ''}`}
                >
                  <div className="draft-section-head">
                    <span style={{ color: 'var(--warning)' }}>技术边界与需求冲突</span>
                    {planUpdated.boundaries && <span className="pill running">本轮更新</span>}
                  </div>

                  {(planDraft.product_conflicts?.length ?? 0) > 0 && (
                    <div className="conflict-list">
                      {planDraft.product_conflicts!.map((c, idx) => (
                        <div key={idx} className="conflict-item">
                          <div className="conflict-text">
                            <strong>需求「{c.product_item}」</strong>
                            <span style={{ margin: '0 5px', color: 'var(--warning)' }}>↔</span>
                            <span>{c.technical_reality}</span>
                          </div>
                          {c.tradeoff_suggestion && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                              折中建议：{c.tradeoff_suggestion}
                            </div>
                          )}
                          {!readOnly && (
                            <div style={{ display: 'flex', gap: 6, marginTop: 8 }}>
                              <button
                                type="button"
                                className="btn secondary sm"
                                disabled={sending || isRunning}
                                onClick={() => void handleReopenClarify(c)}
                              >
                                回改需求
                              </button>
                              <button
                                type="button"
                                className="btn ghost sm"
                                onClick={() =>
                                  appendToInput(
                                    `接受折中方案：关于「${c.product_item}」，按「${c.tradeoff_suggestion || c.technical_reality}」落地，请更新施工方案。`,
                                  )
                                }
                              >
                                接受折中
                              </button>
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}

                  {(planDraft.technical_boundaries?.length ?? 0) > 0 && (
                    <ul className="compact-ul" style={{ marginTop: 6 }}>
                      {planDraft.technical_boundaries!.map((tb, i) => (
                        <li key={i}>{tb}</li>
                      ))}
                    </ul>
                  )}

                  {(planDraft.upstream_samples?.length ?? 0) > 0 && (
                    <div style={{ marginTop: 8 }}>
                      <div className="muted" style={{ fontSize: 11.5, marginBottom: 3 }}>
                        建议核对的上游/接口样例：
                      </div>
                      <ul className="compact-ul">
                        {planDraft.upstream_samples!.map((s, i) => (
                          <li key={i}>{s}</li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              )}

              {/* 3. Steps & files (collapsed by default) */}
              <div className={`draft-section ${planUpdated.steps ? 'updated' : ''}`}>
                <div className="draft-section-head">
                  <span>
                    施工步骤与文件 ({planDraft.steps?.length ?? 0} 步 ·{' '}
                    {Array.from(new Set((planDraft.steps ?? []).flatMap((s) => s.files ?? []))).length} 文件)
                  </span>
                  {planUpdated.steps && <span className="pill running">本轮更新</span>}
                </div>
                <button
                  type="button"
                  className="btn ghost sm"
                  style={{ paddingLeft: 0 }}
                  onClick={() => setStepsOpen((v) => !v)}
                >
                  {stepsOpen ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                  <span>{stepsOpen ? '收起步骤明细' : '展开查看步骤与改动文件'}</span>
                </button>
                {stepsOpen && (planDraft.steps?.length ?? 0) > 0 && (
                  <div className="plan-steps-list">
                    {planDraft.steps!.map((st, idx) => (
                      <div key={idx} className="plan-step-item">
                        <div style={{ fontWeight: 550 }}>
                          {idx + 1}. {st.title}
                        </div>
                        {(st.files?.length ?? 0) > 0 && (
                          <div className="file-chip-list" style={{ marginTop: 5 }}>
                            {st.files!.map((f) => (
                              <code key={f} className="file-chip">
                                {f}
                              </code>
                            ))}
                          </div>
                        )}
                        {st.checkpoint && (
                          <div className="muted" style={{ fontSize: 11.5, marginTop: 4 }}>
                            验证点：{st.checkpoint}
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {/* 4. Risks (top 3 shown) */}
              {(planDraft.adversarial_self_review?.length ?? 0) > 0 && (
                <div
                  className={`draft-section ${planUpdated.risks ? 'updated' : ''}`}
                  onClick={() => !readOnly && appendToInput('关于技术风险点，请补充应对方案：')}
                  title="点击引用到对话输入框"
                >
                  <div className="draft-section-head">
                    <span>风险点 ({planDraft.adversarial_self_review!.length})</span>
                    {planUpdated.risks && <span className="pill running">本轮更新</span>}
                  </div>
                  <ul className="compact-ul">
                    {(showAllRisks
                      ? planDraft.adversarial_self_review!
                      : planDraft.adversarial_self_review!.slice(0, 3)
                    ).map((r, i) => (
                      <li key={i}>{r}</li>
                    ))}
                  </ul>
                  {planDraft.adversarial_self_review!.length > 3 && (
                    <button
                      type="button"
                      className="btn ghost sm"
                      style={{ paddingLeft: 0 }}
                      onClick={(e) => {
                        e.stopPropagation()
                        setShowAllRisks((v) => !v)
                      }}
                    >
                      {showAllRisks
                        ? '收起风险点'
                        : `展开其余 ${planDraft.adversarial_self_review!.length - 3} 条`}
                    </button>
                  )}
                </div>
              )}
            </div>
          )}

          {/* ================= DRAFT FOOTER CTA ================= */}
          {!readOnly && inspectedAttempt && isViewingLatestDraft && (
            <div className="draft-footer">
              {stage === 'clarify' && !isStageFrozen && (
                <>
                  {pendingItemsCount > 0 && (
                    <div className="muted" style={{ fontSize: 12, marginBottom: 8 }}>
                      当前还有 {pendingItemsCount} 项待定，定稿时将作为待确认假设带入技术阶段。
                    </div>
                  )}
                  <button
                    type="button"
                    className="btn primary"
                    style={{ width: '100%' }}
                    disabled={confirming || isRunning}
                    onClick={() => void handleConfirm()}
                  >
                    {confirming ? '正在冻结定稿…' : `冻结产品需求 v${task.agreementVersion + 1}`}
                  </button>
                </>
              )}

              {stage === 'clarify' && isStageFrozen && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div className="muted" style={{ fontSize: 12 }}>
                    <IconCheckCircle size={13} style={{ color: 'var(--success)', verticalAlign: -2, marginRight: 4 }} />
                    产品需求口径 v{task.agreementVersion} 已定稿，随时可在左侧发消息继续修订。
                  </div>
                  {effectiveRepoPath ? (
                    <button
                      type="button"
                      className="btn primary"
                      style={{ width: '100%' }}
                      disabled={isRunning}
                      onClick={() => void onAdvanceToPlan(latestAttempt?.id)}
                    >
                      下一步：读源码出技术方案
                    </button>
                  ) : (
                    <div className="bind-repo-box">
                      <label className="field-label" style={{ marginTop: 0 }}>
                        该项目尚未绑定代码仓库，填完即可进入技术方案
                      </label>
                      <input
                        className="field-input"
                        value={bindRepoInput}
                        onChange={(e) => setBindRepoInput(e.target.value)}
                        placeholder="/Users/.../your-repo"
                      />
                      <button
                        type="button"
                        className="btn primary sm"
                        style={{ width: '100%', marginTop: 8 }}
                        disabled={!bindRepoInput.trim() || bindingRepo}
                        onClick={() => void handleBindAndPlan()}
                      >
                        {bindingRepo ? '绑定并启动中…' : '绑定仓库并读源码出方案'}
                      </button>
                    </div>
                  )}
                </div>
              )}

              {stage === 'plan' && !isStageFrozen && (
                <>
                  <div className="plan-workspace-row" style={{ marginTop: 0, paddingTop: 0, borderTop: 'none', marginBottom: 8 }}>
                    <span className="muted" style={{ fontSize: 11.5 }}>
                      动工目录：<code>{effectiveRepoPath}</code>
                      {run.worktreeBranch
                        ? ` (${run.worktreeBranch})`
                        : useWorktree
                          ? '（将派生独立 Worktree）'
                          : ''}
                    </span>
                    {!run.worktreeBranch && (
                      <button
                        type="button"
                        className="link-btn"
                        style={{ fontSize: 11.5 }}
                        onClick={() => setShowWorktreeToggle((v) => !v)}
                      >
                        {showWorktreeToggle ? '收起' : '更改'}
                      </button>
                    )}
                  </div>
                  {showWorktreeToggle && !run.worktreeBranch && (
                    <label className="ac-item" style={{ marginBottom: 8, cursor: 'pointer', fontSize: 12 }}>
                      <span className="ac-item-left">
                        <input
                          type="checkbox"
                          checked={useWorktree}
                          onChange={(e) => setUseWorktree(e.target.checked)}
                        />
                        <span>自动派生外部独立 git worktree 隔离开发</span>
                      </span>
                    </label>
                  )}
                  <button
                    type="button"
                    className="btn primary"
                    style={{ width: '100%' }}
                    disabled={confirming || isRunning}
                    onClick={() => void handleConfirm()}
                  >
                    {confirming ? '正在启动编码自检…' : '批准方案并开始编码自检'}
                  </button>
                </>
              )}
            </div>
          )}
        </div>
      </aside>
    )
  }

  return (
    <div className="alignment-shell">
      {/* Mobile / narrow viewport collapsed draft bar */}
      <div className="mobile-draft-bar">
        <button
          type="button"
          className="mobile-draft-toggle"
          onClick={() => setMobileDraftOpen((v) => !v)}
        >
          <span>
            <strong>{stage === 'clarify' ? '产品需求' : '技术方案'}</strong> · 草案 v
            {Math.max(1, completedAttempts.length)}
            {pendingItemsCount > 0 ? ` · ${pendingItemsCount} 项待定` : ' · 可随时定稿'}
          </span>
          {mobileDraftOpen ? <IconChevronDown size={14} /> : <IconChevronRight size={14} />}
        </button>
        {mobileDraftOpen && <div style={{ marginTop: 10 }}>{renderDraftCard()}</div>}
      </div>

      <div className="alignment-grid">
        {/* ================= LEFT PANE: MULTI-TURN CONVERSATION ================= */}
        <section className="chat-pane">
          <div className="chat-stream">
            {activeAttempts.length === 0 && (
              <div className="chat-bubble user">
                <div className="chat-role">你 · 初始需求</div>
                <div className="chat-content">{task.businessSymptom}</div>
              </div>
            )}

            {activeAttempts.map((att, idx) => {
              const isLast = idx === activeAttempts.length - 1
              const isTurnRunning = att.status === 'running'
              const attEvents = liveEvents.filter((ev) => ev.attemptId === att.id)
              const toolCalls = attEvents.filter((ev) => ev.type === 'tool_call').length
              const formattedLines = attEvents
                .map((ev) => ({ id: ev.id, line: formatEventLine(ev) }))
                .filter((x): x is { id: string; line: NonNullable<ReturnType<typeof formatEventLine>> } => x.line !== null)

              const cPayload = stage === 'clarify' ? parseClarifyPayload(att) : null
              const pPayload = stage === 'plan' ? parsePlanPayload(att) : null
              const aiReplyText =
                cPayload?.assistant_reply ||
                pPayload?.assistant_reply ||
                cPayload?.restatement ||
                pPayload?.summary ||
                ''
              const questions = (stage === 'clarify' ? cPayload?.questions : pPayload?.questions) ?? []
              const traceShown = expandedTraceId === att.id

              const userPromptText =
                idx === 0
                  ? att.promptOverride ||
                    (stage === 'clarify'
                      ? task.businessSymptom
                      : `请阅读仓库源码，基于已冻结的产品需求（口径 v${task.agreementVersion}）分析技术边界与施工方案。`)
                  : att.promptOverride

              return (
                <div key={att.id} className="chat-turn">
                  {userPromptText && (
                    <div className="chat-bubble user">
                      <div className="chat-role">
                        {idx === 0 ? (stage === 'clarify' ? '你 · 原始需求' : '研发起点') : `你 · 第 ${idx + 1} 轮补充`}
                      </div>
                      <div className="chat-content">{userPromptText}</div>
                    </div>
                  )}

                  <div className={`chat-bubble assistant ${att.status === 'failed' ? 'failed' : ''}`}>
                    <div className="chat-role">
                      {stage === 'clarify' ? '产品需求助手（纯业务视角）' : '技术架构助手（源码只读分析）'}
                      <span className="muted" style={{ fontWeight: 400, marginLeft: 8 }}>
                        草案 v{idx + 1}
                      </span>
                    </div>

                    {isTurnRunning ? (
                      <div className="chat-thinking">
                        <span className="status-dot inline running" />
                        <span>
                          {stage === 'clarify'
                            ? `正在梳理产品需求与功能边界…（已耗时 ${elapsedSec}s）`
                            : `正在只读核对仓库源码与技术边界…（已耗时 ${elapsedSec}s）`}
                        </span>
                      </div>
                    ) : att.status === 'failed' ? (
                      <div style={{ color: 'var(--danger)', fontSize: 13 }}>
                        <IconAlert size={14} style={{ verticalAlign: -2, marginRight: 5 }} />
                        {att.errorMessage || '本轮执行失败'}
                        {!readOnly && (
                          <div style={{ marginTop: 8 }}>
                            <button
                              type="button"
                              className="btn secondary sm"
                              onClick={() => onOpenRetry(stage)}
                            >
                              <IconRefresh size={12} />
                              <span>换模型或重跑本轮</span>
                            </button>
                          </div>
                        )}
                      </div>
                    ) : (
                      <div className="chat-content">
                        {aiReplyText || '已更新右侧草案，请查看并随时提出调整意见。'}
                      </div>
                    )}

                    {/* Lightweight inline pending points with clickable suggestion chips (NO radio forms!) */}
                    {isLast && !isTurnRunning && !readOnly && questions.length > 0 && !isStageFrozen && (
                      <div className="chat-suggestions">
                        <div className="chat-suggestions-head">
                          <span>待你确认（{questions.length} · 点击标签填入输入框，未答也不阻断定稿）</span>
                          {questions.some((q) => q.recommended || (q.options && q.options.length > 0)) && (
                            <button
                              type="button"
                              className="link-btn"
                              style={{ fontSize: 12 }}
                              disabled={sending || isRunning}
                              onClick={() => void handleAcceptAllRecommended(questions)}
                            >
                              按建议全部采纳
                            </button>
                          )}
                        </div>
                        <div className="suggestion-list">
                          {questions.map((q) => (
                            <div key={q.id} className="suggestion-row">
                              <span className="suggestion-prompt">{q.prompt}</span>
                              <div className="suggestion-chips">
                                {(q.options ?? []).map((opt) => {
                                  const isRec = matchesRecommended(opt, q.recommended)
                                  return (
                                    <button
                                      key={opt}
                                      type="button"
                                      className={`suggestion-chip ${isRec ? 'recommended' : ''}`}
                                      onClick={() => appendToInput(`关于「${q.prompt}」：${opt}`)}
                                    >
                                      {opt}
                                      {isRec ? ' · 建议' : ''}
                                    </button>
                                  )
                                })}
                                {(!q.options || q.options.length === 0) && (
                                  <button
                                    type="button"
                                    className="suggestion-chip"
                                    onClick={() => appendToInput(`关于「${q.prompt}」：`)}
                                  >
                                    回复此项 ↵
                                  </button>
                                )}
                              </div>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}

                    {/* Compact 1-line collapsible process trace under each AI turn */}
                    <div className="inline-trace">
                      <button
                        type="button"
                        className="inline-trace-toggle"
                        onClick={() => setExpandedTraceId(traceShown ? '' : att.id)}
                      >
                        <IconTerminal size={12} />
                        <span>
                          过程 · {toolCalls} 次工具调用 ·{' '}
                          {isTurnRunning ? `${elapsedSec}s` : formatDuration(att.durationMs)}
                        </span>
                        {traceShown ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}
                      </button>

                      {traceShown && (
                        <div className="inline-trace-box">
                          {formattedLines.length === 0 ? (
                            <div className="muted">等待本机 CLI 流式输出…</div>
                          ) : (
                            formattedLines.map(({ id, line }) => (
                              <div key={id} className={`trace-line ${line.kind}`}>
                                <span className="trace-line-label">[{line.label}]</span>
                                <span>{line.text}</span>
                              </div>
                            ))
                          )}
                          <div className="muted" style={{ marginTop: 6, fontSize: 11 }}>
                            {formatUsage(att)}
                          </div>
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              )
            })}
            <div ref={chatBottomRef} />
          </div>

          {/* Single unified reply composer at bottom */}
          {!readOnly && (
            <div className="chat-composer">
              <textarea
                ref={inputRef}
                className="chat-input"
                rows={2}
                value={inputText}
                onChange={(e) => setInputText(e.target.value)}
                onKeyDown={handleKeyDown}
                disabled={sending || isRunning}
                placeholder={
                  stage === 'clarify'
                    ? isStageFrozen
                      ? '需要修订已冻结的产品需求？直接输入修改意见，将自动开启新一轮修订…（Enter 发送）'
                      : '补充背景、纠偏理解、点击右侧草案块引用或直接回复上方待确认项…（Enter 发送，Shift+Enter 换行）'
                    : '对技术方案提意见、补充约束或回应上方冲突点…（Enter 发送，Shift+Enter 换行）'
                }
              />
              <div className="chat-composer-bar">
                <span className="muted" style={{ fontSize: 11.5 }}>
                  {stage === 'clarify'
                    ? '多轮对话实时更新右侧产品草案，满意后点击右侧「冻结产品需求」'
                    : '可多轮调整施工方案，满意后点击右侧「批准方案并开始编码自检」'}
                </span>
                <button
                  type="button"
                  className="btn primary sm"
                  disabled={!inputText.trim() || sending || isRunning}
                  onClick={() => void handleSend()}
                >
                  <IconSend size={13} />
                  <span>{sending ? '发送中…' : '发送修订'}</span>
                </button>
              </div>
            </div>
          )}
        </section>

        {/* ================= RIGHT PANE: STICKY LIVE DRAFT (DESKTOP) ================= */}
        <div className="desktop-draft-pane">{renderDraftCard()}</div>
      </div>
    </div>
  )
}
