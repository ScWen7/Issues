import { useState } from 'react'
import type { HumanGate, NodeAttempt, Run } from '../types'
import { matchesRecommended, parsePlanPayload } from '../utils'
import {
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
  IconPlus,
  IconRefresh,
} from './Icons'

interface PlanApprovalCardProps {
  run: Run
  planAttempt: NodeAttempt
  pendingGate?: HumanGate
  gateAnswers: Record<string, string>
  readOnly?: boolean
  busy?: boolean
  onChangeGateAnswer: (qid: string, value: string) => void
  onResolveGate: (gate: HumanGate) => Promise<void>
  onApproveAndImplement: (input: { useWorktree: boolean; promptOverride?: string }) => Promise<void>
  onOpenRetry: () => void
}

export function PlanApprovalCard({
  run,
  planAttempt,
  pendingGate,
  gateAnswers,
  readOnly = false,
  busy = false,
  onChangeGateAnswer,
  onResolveGate,
  onApproveAndImplement,
  onOpenRetry,
}: PlanApprovalCardProps) {
  const payload = parsePlanPayload(planAttempt)
  const steps = payload?.steps ?? []
  const risks = payload?.adversarial_self_review ?? []
  const allFiles = Array.from(new Set(steps.flatMap((s) => s.files ?? [])))

  // Detect high-attention impact markers (DDL / Controller / Schema)
  const impactTags: string[] = []
  if (allFiles.some((f) => /\.sql$/i.test(f))) {
    impactTags.push('涉及 SQL/DDL ⚠')
  }
  if (allFiles.some((f) => /Controller\.(java|ts|go)$/i.test(f))) {
    impactTags.push('涉及接口契约 Controller ⚠')
  }

  const [showAllRisks, setShowAllRisks] = useState(false)
  const [stepsOpen, setStepsOpen] = useState(false)
  const [showExtraPrompt, setShowExtraPrompt] = useState(false)
  const [extraPrompt, setExtraPrompt] = useState('')
  const [useWorktree, setUseWorktree] = useState(Boolean(run.worktreeBranch))
  const [showWorkspaceToggle, setShowWorkspaceToggle] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  const unansweredRequired = pendingGate
    ? pendingGate.questions.some((q) => q.required && !(gateAnswers[q.id] ?? '').trim())
    : false

  async function handlePrimaryAction() {
    if (submitting || busy) return
    setSubmitting(true)
    try {
      if (pendingGate) {
        await onResolveGate(pendingGate)
      } else {
        await onApproveAndImplement({
          useWorktree,
          promptOverride: extraPrompt.trim() || undefined,
        })
        setExtraPrompt('')
        setShowExtraPrompt(false)
      }
    } finally {
      setSubmitting(false)
    }
  }

  const visibleRisks = showAllRisks ? risks : risks.slice(0, 3)

  return (
    <section className={`surface-card ${pendingGate ? 'hero-warning' : 'hero-success'}`}>
      <div className="hero-header">
        <h2 className="hero-title">
          <IconCheckCircle size={18} style={{ color: pendingGate ? 'var(--warning)' : 'var(--success)' }} />
          <span>{pendingGate ? '施工方案待你回答技术取舍' : '施工方案已就绪 · 待你批准动工'}</span>
        </h2>
        <span className={`pill ${pendingGate ? 'warning' : 'success'}`}>
          {pendingGate ? '需先答技术取舍' : `改 ${allFiles.length} 个文件 · ${steps.length} 步`}
        </span>
      </div>

      {/* 1. Pinned technical trade-off questions (must answer before approving) */}
      {pendingGate && pendingGate.questions.length > 0 && (
        <div style={{ marginBottom: 14 }}>
          <div className="section-title" style={{ color: 'var(--warning)' }}>
            待回答的技术取舍（答完后可批准动工）
          </div>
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
                            disabled={readOnly}
                            name={`plan-gate-${pendingGate.id}-${q.id}`}
                            checked={selected}
                            onChange={() => onChangeGateAnswer(q.id, opt)}
                          />
                          <span>{opt}</span>
                        </span>
                        {isRec && <span className="pill success">建议参考</span>}
                      </label>
                    )
                  })}
                  {!readOnly && (
                    <input
                      className="field-input"
                      value={q.options.includes(gateAnswers[q.id] ?? '') ? '' : (gateAnswers[q.id] ?? '')}
                      onChange={(e) => onChangeGateAnswer(q.id, e.target.value)}
                      placeholder="或输入你的自定义技术决定"
                    />
                  )}
                </div>
              ) : (
                <textarea
                  className="field-textarea"
                  disabled={readOnly}
                  value={gateAnswers[q.id] ?? ''}
                  onChange={(e) => onChangeGateAnswer(q.id, e.target.value)}
                  placeholder="请输入你的技术决定…"
                />
              )}
            </div>
          ))}
        </div>
      )}

      {/* 2. One-line summary + impact surface */}
      <div className="callout success">
        <strong>一句话方案：</strong>
        {payload?.summary || '方案已生成，点击下方查看步骤明细。'}
        <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 8 }}>
          <span className="pill">预计改动 {allFiles.length} 个文件</span>
          <span className="pill">共 {steps.length} 个施工步骤</span>
          {impactTags.map((tag) => (
            <span key={tag} className="pill warning">
              {tag}
            </span>
          ))}
        </div>
      </div>

      {/* 3. Adversarial self-review risks (top 3 shown, rest collapsible) */}
      {risks.length > 0 && (
        <div style={{ marginTop: 12 }}>
          <div className="section-title">对抗自审风险点 ({risks.length})</div>
          <ul className="compact-ul">
            {visibleRisks.map((r, idx) => (
              <li key={idx}>{r}</li>
            ))}
          </ul>
          {risks.length > 3 && (
            <button
              type="button"
              className="btn ghost sm"
              style={{ paddingLeft: 0 }}
              onClick={() => setShowAllRisks((v) => !v)}
            >
              {showAllRisks ? '收起其余风险点' : `展开其余 ${risks.length - 3} 条风险点`}
            </button>
          )}
        </div>
      )}

      {/* 4. Steps & files collapsed by default for 10-second scan */}
      {steps.length > 0 && (
        <div style={{ marginTop: 12 }}>
          <button
            type="button"
            className="btn ghost sm"
            style={{ paddingLeft: 0 }}
            onClick={() => setStepsOpen((v) => !v)}
          >
            {stepsOpen ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
            <span>
              {stepsOpen ? '收起施工步骤与文件清单' : `展开查看 ${steps.length} 个施工步骤与 ${allFiles.length} 个文件`}
            </span>
          </button>

          {stepsOpen && (
            <div className="plan-steps-list">
              {steps.map((st, idx) => (
                <div key={idx} className="plan-step-item">
                  <div style={{ fontWeight: 550 }}>
                    {idx + 1}. {st.title}
                  </div>
                  {st.files && st.files.length > 0 && (
                    <div className="file-chip-list" style={{ marginTop: 6 }}>
                      {st.files.map((f) => (
                        <code key={f} className="file-chip">
                          {f}
                        </code>
                      ))}
                    </div>
                  )}
                  {st.checkpoint && (
                    <div className="muted" style={{ marginTop: 5, fontSize: 12 }}>
                      验证点：{st.checkpoint}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 5. Footer actions (hidden in read-only history view except replay) */}
      {!readOnly && (
        <>
          {!pendingGate && (
            <div className="plan-workspace-row">
              <span className="muted">
                动工目录：<code>{run.workspacePath}</code>
                {run.worktreeBranch
                  ? `（独立 Worktree: ${run.worktreeBranch}）`
                  : useWorktree
                    ? '（动工时自动派生独立 Worktree）'
                    : '（直接在当前目录改动）'}
              </span>
              {!run.worktreeBranch && (
                <button
                  type="button"
                  className="link-btn"
                  style={{ fontSize: 12 }}
                  onClick={() => setShowWorkspaceToggle((v) => !v)}
                >
                  {showWorkspaceToggle ? '收起' : '更改'}
                </button>
              )}
            </div>
          )}

          {showWorkspaceToggle && !run.worktreeBranch && !pendingGate && (
            <label className="ac-item" style={{ marginTop: 8, cursor: 'pointer' }}>
              <span className="ac-item-left">
                <input
                  type="checkbox"
                  checked={useWorktree}
                  onChange={(e) => setUseWorktree(e.target.checked)}
                />
                <span>
                  自动派生外部独立 <code>git worktree</code>（隔离分支，不污染当前目录工作区）
                </span>
              </span>
            </label>
          )}

          {!pendingGate && (
            <div style={{ marginTop: 10 }}>
              {!showExtraPrompt ? (
                <button
                  type="button"
                  className="btn ghost sm"
                  style={{ paddingLeft: 0 }}
                  onClick={() => setShowExtraPrompt(true)}
                >
                  <IconPlus size={13} />
                  <span>给编码模型附一句补充要求（可选）</span>
                </button>
              ) : (
                <div>
                  <label className="field-label">补充施工要求（可选）</label>
                  <input
                    className="field-input"
                    value={extraPrompt}
                    onChange={(e) => setExtraPrompt(e.target.value)}
                    placeholder="例如：优先补齐单元测试，保持现有对外接口签名不变"
                  />
                </div>
              )}
            </div>
          )}

          <div className="hero-footer">
            <button type="button" className="btn secondary sm" disabled={busy} onClick={onOpenRetry}>
              <IconRefresh size={13} />
              <span>重跑方案</span>
            </button>

            <button
              type="button"
              className="btn primary"
              disabled={busy || submitting || unansweredRequired}
              onClick={handlePrimaryAction}
            >
              {submitting
                ? '正在提交…'
                : pendingGate
                  ? '提交技术取舍决定'
                  : '批准方案并开始编码自检'}
            </button>
          </div>
        </>
      )}
    </section>
  )
}
