import { useEffect, useRef, useState } from 'react'
import type { AttemptEvent, HumanGate, Project, RunDetailResponse } from '../types'
import {
  formatDuration,
  formatEventLine,
  formatModelLabel,
  formatRelativeTime,
  formatUsage,
  getTaskDisplayStatus,
  matchesRecommended,
} from '../utils'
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

interface TaskWorkspaceProps {
  detail: RunDetailResponse
  project?: Project
  liveEvents: AttemptEvent[]
  elapsedSec: number
  gateAnswers: Record<string, string>
  onChangeGateAnswer: (questionID: string, value: string) => void
  onResolveGate: (gate: HumanGate, extraACText: string, confirmedAcIds: string[]) => Promise<void>
  onAddAC: (text: string) => Promise<void>
  onOpenRetry: () => void
  onOpenHistory: () => void
}

const PIPELINE_STEPS = [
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
  onOpenRetry,
  onOpenHistory,
}: TaskWorkspaceProps) {
  const { task, run, attempts, humanGates, contextReceipts } = detail
  const isRunning = run.status === 'running'
  const pendingGate = humanGates.find((g) => g.status === 'pending')
  const latestResolvedGate = humanGates.find((g) => g.status === 'resolved')
  const clarifyAttempts = attempts.filter((a) => a.nodeKey === 'clarify')
  const latestClarify = clarifyAttempts[clarifyAttempts.length - 1]

  const [traceOpen, setTraceOpen] = useState(isRunning)
  const [showAddACInGate, setShowAddACInGate] = useState(false)
  const [gateExtraAC, setGateExtraAC] = useState('')
  const [showAddACFrozen, setShowAddACFrozen] = useState(false)
  const [frozenExtraAC, setFrozenExtraAC] = useState('')
  const [showResolvedQA, setShowResolvedQA] = useState(false)
  const [copiedPath, setCopiedPath] = useState(false)
  const [submittingGate, setSubmittingGate] = useState(false)
  const [addingAC, setAddingAC] = useState(false)
  const [checkedACs, setCheckedACs] = useState<Record<string, boolean>>({})

  // Initialize explicit per-AC confirmation state: original/decision default checked, inferred default UNCHECKED!
  useEffect(() => {
    if (!pendingGate) return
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
  }, [pendingGate?.id, task.agreement.acs?.length])

  const prevRunningRef = useRef(isRunning)
  const logBottomRef = useRef<HTMLDivElement | null>(null)

  // Auto-expand trace while running; auto-collapse as soon as it finishes.
  useEffect(() => {
    if (isRunning && !prevRunningRef.current) {
      setTraceOpen(true)
    } else if (!isRunning && prevRunningRef.current) {
      setTraceOpen(false)
    }
    prevRunningRef.current = isRunning
  }, [isRunning])

  useEffect(() => {
    if (traceOpen && isRunning) {
      logBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
    }
  }, [traceOpen, isRunning, liveEvents.length])

  let headerStatus = getTaskDisplayStatus(task)
  if (isRunning) {
    headerStatus = { label: 'AI 澄清中', tone: 'running' }
  } else if (pendingGate) {
    headerStatus = { label: '待你拍板', tone: 'warning' }
  } else if (run.status === 'failed') {
    headerStatus = { label: '执行失败', tone: 'danger' }
  } else if (task.status === 'planning') {
    headerStatus = { label: `口径 v${task.agreementVersion} 已冻结`, tone: 'success' }
  }

  const latestClarifyEvents = latestClarify
    ? liveEvents.filter((ev) => ev.attemptId === latestClarify.id)
    : liveEvents
  const formattedLines = latestClarifyEvents
    .map((ev) => ({ id: ev.id, line: formatEventLine(ev) }))
    .filter((x): x is { id: string; line: NonNullable<ReturnType<typeof formatEventLine>> } => x.line !== null)

  const toolCallCount = latestClarifyEvents.filter((ev) => ev.type === 'tool_call').length
  const latestContext = contextReceipts[contextReceipts.length - 1]
  const injectedCount = latestContext?.injectedItems.length ?? 0

  async function handleCopyPath() {
    try {
      await navigator.clipboard.writeText(run.workspacePath)
      setCopiedPath(true)
      setTimeout(() => setCopiedPath(false), 1500)
    } catch {
      // Ignore clipboard errors in non-HTTPS browsers.
    }
  }

  async function handleSubmitGate() {
    if (!pendingGate || submittingGate) return
    setSubmittingGate(true)
    try {
      const confirmedIds = Object.entries(checkedACs)
        .filter(([, checked]) => checked)
        .map(([id]) => id)
      await onResolveGate(pendingGate, gateExtraAC, confirmedIds)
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

  const clarifyDone = !isRunning && !pendingGate && (latestClarify?.status === 'succeeded' || task.status === 'planning' || task.status === 'accepted')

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

            <div className="workspace-actions">
              <button
                type="button"
                className="btn secondary sm"
                disabled={isRunning}
                onClick={onOpenRetry}
              >
                <IconRefresh size={13} />
                <span>重试澄清</span>
              </button>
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
              {PIPELINE_STEPS.map((step, idx) => {
                let stepClass = 'stage-step'
                let stale = false
                if (step.key === 'clarify') {
                  if (latestClarify?.stale) {
                    stepClass += ' stale'
                    stale = true
                  } else if (isRunning || pendingGate) {
                    stepClass += ' active'
                  } else if (clarifyDone) {
                    stepClass += ' done'
                  }
                } else if (step.key === 'plan' && clarifyDone) {
                  stepClass += ' active'
                }
                return (
                  <span key={step.key} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    {idx > 0 && <span className="stage-sep">›</span>}
                    <span className={stepClass}>
                      {step.key === 'clarify' && clarifyDone && !stale && <IconCheck size={12} />}
                      <span>{step.label}</span>
                      {stale && <span>(已过期)</span>}
                    </span>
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
              <span>{copiedPath ? '已复制目录路径' : run.workspacePath}</span>
            </button>
          </div>
        </div>
      </header>

      <div className="workspace-column">
        <div className="timeline">
          {/* 1. Original Business Symptom */}
          <section className="surface-card">
            <div className="card-eyebrow">
              <span>{project?.name ?? '项目'} · 原始业务需求</span>
              <span>提出于 {formatRelativeTime(task.createdAt)}</span>
            </div>
            <p className="symptom-text">{task.businessSymptom}</p>
          </section>

          {/* 2. Collapsible AI Clarify Trace */}
          <section className="trace-card">
            <button
              type="button"
              className="trace-header"
              onClick={() => setTraceOpen((v) => !v)}
            >
              <div className="trace-header-left">
                {isRunning ? (
                  <span className="status-dot inline running" />
                ) : (
                  <IconTerminal size={15} style={{ color: 'var(--text-muted)', flexShrink: 0 }} />
                )}
                <span className="trace-summary-text">
                  {isRunning ? (
                    <>
                      <strong>{formatModelLabel(latestClarify?.resolvedProvider, latestClarify?.resolvedModel)}</strong> 正在只读分析仓库… · 已耗时 {elapsedSec}s
                    </>
                  ) : latestClarify ? (
                    <>
                      {latestClarify.status === 'failed' ? '只读澄清未完成' : '已完成只读澄清'} · 已注入 {injectedCount} 条知识 · {toolCallCount} 次工具调用 · 耗时 {formatDuration(latestClarify.durationMs)} · {formatModelLabel(latestClarify.resolvedProvider, latestClarify.resolvedModel)}
                    </>
                  ) : (
                    '等待启动只读澄清…'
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
                {latestContext && (
                  <div className="injected-row">
                    <span className="muted">按触发条件命中的项目经验：</span>
                    {latestContext.injectedItems.length === 0 ? (
                      <span className="pill">未命中特定经验（已静音，零多余上下文）</span>
                    ) : (
                      latestContext.injectedItems.map((it) => (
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

                {latestClarify && (
                  <div className="trace-footer">
                    <span>
                      耗时：{isRunning ? `${elapsedSec}s（进行中）` : formatDuration(latestClarify.durationMs)}
                      {latestClarify.gateRetryCount > 0 ? ` · Gate 同会话续跑 ${latestClarify.gateRetryCount} 次` : ''}
                    </span>
                    <span>{formatUsage(latestClarify)}</span>
                  </div>
                )}
              </div>
            )}
          </section>

          {/* 3. Failed state recovery */}
          {!isRunning && !pendingGate && latestClarify?.status === 'failed' && (
            <section className="surface-card hero-danger">
              <div className="hero-header">
                <h2 className="hero-title" style={{ color: 'var(--danger)' }}>
                  <IconAlert size={17} />
                  <span>澄清执行失败</span>
                </h2>
                <button type="button" className="btn primary sm" onClick={onOpenRetry}>
                  <IconRefresh size={13} />
                  <span>切换模型或补提示重试</span>
                </button>
              </div>
              <p style={{ margin: 0, fontSize: 13 }}>{latestClarify.errorMessage || '未知执行错误'}</p>
            </section>
          )}

          {/* 4A. Pending HumanGate Decision Card */}
          {pendingGate && (
            <section className="surface-card hero-warning">
              <div className="hero-header">
                <h2 className="hero-title">
                  <span>待你拍板 · 冻结工作约定</span>
                </h2>
                <span className="pill warning">等待拍板</span>
              </div>

              {pendingGate.summary && (
                <div className="callout">
                  <strong>AI 核心理解：</strong>
                  {pendingGate.summary}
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
                  <ul style={{ margin: '0 0 0 18px', padding: 0, fontSize: 13, color: 'var(--text-secondary)' }}>
                    {task.agreement.upstreamSamples!.map((s, idx) => (
                      <li key={idx} style={{ marginBottom: 4 }}>{s}</li>
                    ))}
                  </ul>
                </div>
              )}

              {pendingGate.questions.map((q, idx) => (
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
                                name={`gate-${pendingGate.id}-${q.id}`}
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
                <span className="muted">提交后将冻结为工作约定口径 v{task.agreementVersion + 1}</span>
                <button
                  type="button"
                  className="btn primary"
                  disabled={submittingGate}
                  onClick={handleSubmitGate}
                >
                  {submittingGate ? '正在冻结口径…' : `确认拍板并冻结口径 v${task.agreementVersion + 1}`}
                </button>
              </div>
            </section>
          )}

          {/* 4B. Frozen Agreement Hero Card (after拍板) */}
          {clarifyDone && (
            <section className="surface-card hero-success">
              <div className="hero-header">
                <h2 className="hero-title">
                  <IconCheckCircle size={18} style={{ color: 'var(--success)' }} />
                  <span>工作约定已冻结 · 口径 v{task.agreementVersion}</span>
                </h2>
                <span className="pill success">已定稿，待进入方案</span>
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

              {latestResolvedGate && (
                <div className="review-qa-toggle">
                  <button
                    type="button"
                    className="btn ghost sm"
                    style={{ paddingLeft: 0 }}
                    onClick={() => setShowResolvedQA((v) => !v)}
                  >
                    {showResolvedQA ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                    <span>回看原决策卡完整问答（{latestResolvedGate.questions.length} 题）</span>
                  </button>

                  {showResolvedQA && (
                    <div style={{ marginTop: 8, display: 'flex', flexDirection: 'column', gap: 10 }}>
                      {latestResolvedGate.questions.map((q, idx) => (
                        <div key={q.id} className="decision-summary-item">
                          <div style={{ fontWeight: 550 }}>
                            {idx + 1}. {q.prompt}
                          </div>
                          {q.options && q.options.length > 0 && (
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
                          )}
                          {(!q.options || q.options.length === 0) && (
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
                  <label className="field-label">补充或变更 AC（将自动升级为口径 v{task.agreementVersion + 1}）</label>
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
                  <button type="button" className="btn secondary sm" onClick={onOpenRetry}>
                    <IconRefresh size={13} />
                    <span>重新澄清</span>
                  </button>
                </div>

                <button
                  type="button"
                  className="btn primary"
                  disabled
                  title="当前处于 Step 1 验证阶段，Step 2 将在此处直接接通施工方案与编码交付"
                >
                  下一步：生成施工方案（Step 2 开放）
                </button>
              </div>
            </section>
          )}
        </div>
      </div>
    </>
  )
}
