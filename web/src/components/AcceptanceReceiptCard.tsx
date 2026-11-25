import { useEffect, useState } from 'react'
import type { AcceptanceDecision, DeliveryReceipt, Run, Task, WorkspaceState } from '../types'
import { formatRelativeTime, formatSnapshotShort, parseCheckerReport } from '../utils'
import { CheckerReportPanel } from './CheckerReportPanel'
import {
  IconAlert,
  IconCheck,
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
  IconCopy,
  IconRefresh,
} from './Icons'

interface AcceptanceReceiptCardProps {
  task: Task
  run: Run
  receipt: DeliveryReceipt
  workspaceState?: WorkspaceState
  decisions?: AcceptanceDecision[]
  busy?: boolean
  onAccept: (receiptId: string) => Promise<void>
  onReject: (input: {
    receiptId: string
    reason: string
    targetReworkNode: string
    autoStartRework: boolean
  }) => Promise<void>
  onRerunReview: () => Promise<void>
}

export function AcceptanceReceiptCard({
  task,
  run,
  receipt,
  workspaceState,
  decisions = [],
  busy = false,
  onAccept,
  onReject,
  onRerunReview,
}: AcceptanceReceiptCardProps) {
  const [checkedManual, setCheckedManual] = useState<Record<string, boolean>>({})
  const [showVerifiedACs, setShowVerifiedACs] = useState(false)
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectReason, setRejectReason] = useState('')
  const [rejectTarget, setRejectTarget] = useState<'implement' | 'plan'>('implement')
  const [copiedVersion, setCopiedVersion] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  const manualItems = receipt.manualConfirmItems ?? []
  useEffect(() => {
    setCheckedManual({})
  }, [receipt.id])

  const acCoverage = receipt.acCoverage ?? []
  const verifiedACs = acCoverage.filter((a) => a.status === 'verified')
  const unverifiedACs = acCoverage.filter((a) => a.status !== 'verified')

  const isAccepted = task.status === 'accepted'
  const drifted = workspaceState?.isGitRepo && workspaceState.matchesLatestReceipt === false
  const agreementMismatch = receipt.agreementVersion < task.agreementVersion
  const effectiveStale = receipt.stale || Boolean(drifted) || agreementMismatch

  const checkerReport = parseCheckerReport(receipt.checkerResultsJson)

  // Compute deterministic acceptance gate message (first thing user sees).
  const blockReasons: string[] = []
  if (receipt.stale && receipt.staleReason) {
    blockReasons.push(receipt.staleReason)
  } else if (drifted && workspaceState?.driftReason) {
    blockReasons.push(workspaceState.driftReason)
  } else if (agreementMismatch) {
    blockReasons.push(`回执基于旧口径 v${receipt.agreementVersion}（当前口径 v${task.agreementVersion}）`)
  }
  if (!receipt.checkerPassed) {
    blockReasons.push('确定性机器自检未通过')
  }
  if (unverifiedACs.length > 0) {
    blockReasons.push(`${unverifiedACs.map((a) => a.acId).join('、')} 尚未验证通过`)
  }

  const allManualChecked = manualItems.every((_, idx) => Boolean(checkedManual[String(idx)]))
  const canAcceptNow = !isAccepted && blockReasons.length === 0 && allManualChecked

  const shortSnap = formatSnapshotShort(receipt.headCommit || run.currentHeadCommit)

  async function handleCopy(text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedVersion(true)
      setTimeout(() => setCopiedVersion(false), 1500)
    } catch {
      // Ignore clipboard failure.
    }
  }

  async function handleAcceptClick() {
    if (!canAcceptNow || submitting || busy) return
    setSubmitting(true)
    try {
      await onAccept(receipt.id)
    } finally {
      setSubmitting(false)
    }
  }

  async function handleRejectSubmit() {
    if (!rejectReason.trim() || submitting || busy) return
    setSubmitting(true)
    try {
      await onReject({
        receiptId: receipt.id,
        reason: rejectReason.trim(),
        targetReworkNode: rejectTarget,
        autoStartRework: true,
      })
      setRejectReason('')
      setRejectOpen(false)
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <section
      className={`surface-card ${
        isAccepted
          ? 'hero-success'
          : blockReasons.length > 0
            ? 'hero-danger'
            : 'hero-warning'
      }`}
    >
      {/* 1. System-computed Verdict Bar (10-second scan priority #1) */}
      <div className="hero-header">
        <h2 className="hero-title">
          {isAccepted ? (
            <IconCheckCircle size={18} style={{ color: 'var(--success)' }} />
          ) : blockReasons.length > 0 ? (
            <IconAlert size={18} style={{ color: 'var(--danger)' }} />
          ) : (
            <IconCheckCircle size={18} style={{ color: 'var(--success)' }} />
          )}
          <span>
            {isAccepted
              ? `业务验收已通过 · 口径 v${receipt.agreementVersion}`
              : blockReasons.length > 0
                ? '暂不能通过验收'
                : '证据齐备 · 可以体验并验收通过'}
          </span>
        </h2>
        <span
          className={`pill ${
            isAccepted ? 'success' : blockReasons.length > 0 ? 'danger' : 'success'
          }`}
        >
          {isAccepted
            ? '已完成验收'
            : effectiveStale
              ? '回执已过期'
              : blockReasons.length > 0
                ? '证据不完整'
                : `口径 v${receipt.agreementVersion} @ ${shortSnap}`}
        </span>
      </div>

      {blockReasons.length > 0 && !isAccepted && (
        <div className="callout danger" style={{ marginBottom: 14 }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            <div>
              <strong>拦截原因：</strong>
              {blockReasons.join('；')}
            </div>
            <button
              type="button"
              className="btn secondary sm"
              disabled={busy}
              onClick={onRerunReview}
            >
              <IconRefresh size={13} />
              <span>重跑审查补齐最新证据</span>
            </button>
          </div>
        </div>
      )}

      {/* 2. Experience Entry & Verifiable Version (priority #2) */}
      <div className="receipt-entry-bar">
        <div style={{ minWidth: 0 }}>
          <div className="muted" style={{ fontSize: 11.5 }}>可验版本与工作区</div>
          <div style={{ fontFamily: 'var(--font-mono)', fontSize: 12.5, fontWeight: 550 }}>
            {receipt.verifiableVersion || `${run.worktreeBranch || 'workspace'} @ ${shortSnap}`}
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button
            type="button"
            className="btn secondary sm"
            onClick={() => handleCopy(run.workspacePath)}
          >
            {copiedVersion ? <IconCheck size={12} /> : <IconCopy size={12} />}
            <span>{copiedVersion ? '已复制目录' : '复制目录路径'}</span>
          </button>
          {receipt.experienceEntry && /^https?:\/\//i.test(receipt.experienceEntry) ? (
            <a
              href={receipt.experienceEntry}
              target="_blank"
              rel="noreferrer"
              className="btn secondary sm"
              style={{ textDecoration: 'none' }}
            >
              打开体验入口 ↗
            </a>
          ) : receipt.experienceEntry ? (
            <span className="pill">{receipt.experienceEntry}</span>
          ) : null}
        </div>
      </div>

      {receipt.reviewSummary && (
        <div className="callout" style={{ marginTop: 12 }}>
          <strong>异构审查结论：</strong>
          {receipt.reviewSummary}
        </div>
      )}

      {/* 3. AC Coverage (unverified expanded, verified collapsed to "✓ N/M 已验证") */}
      {acCoverage.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6 }}>
            <div className="section-title" style={{ margin: 0 }}>
              验收标准核对 ({verifiedACs.length}/{acCoverage.length} 已验证)
            </div>
            {verifiedACs.length > 0 && (
              <button
                type="button"
                className="btn ghost sm"
                onClick={() => setShowVerifiedACs((v) => !v)}
              >
                {showVerifiedACs ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                <span>
                  {showVerifiedACs ? '收起已验证项' : `✓ ${verifiedACs.length}/${acCoverage.length} 已验证（展开证据）`}
                </span>
              </button>
            )}
          </div>

          <div className="ac-list">
            {unverifiedACs.map((item) => (
              <div key={item.acId} className="ac-item ac-unverified">
                <div style={{ flex: 1 }}>
                  <div>
                    <strong>{item.acId}</strong> {item.text}
                  </div>
                  {item.evidence && (
                    <div className="muted" style={{ fontSize: 12, marginTop: 3 }}>
                      说明：{item.evidence}
                    </div>
                  )}
                </div>
                <span className="pill danger">
                  {item.status === 'failed'
                    ? '未通过'
                    : item.status === 'stale'
                      ? '已过期'
                      : '待验证'}
                </span>
              </div>
            ))}

            {showVerifiedACs &&
              verifiedACs.map((item) => (
                <div key={item.acId} className="ac-item">
                  <div style={{ flex: 1 }}>
                    <div>
                      <strong>{item.acId}</strong> {item.text}
                    </div>
                    {item.evidence && (
                      <div className="muted" style={{ fontSize: 12, marginTop: 3 }}>
                        证据：{item.evidence}
                      </div>
                    )}
                  </div>
                  <span className="pill success">已验证</span>
                </div>
              ))}
          </div>
        </div>
      )}

      {/* 4. Manual Confirmation Items (MUST be checked before Accept is enabled) */}
      {manualItems.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div className="section-title" style={{ color: 'var(--warning)' }}>
            需你亲手核对确认（全部勾选后方可点击通过验收）
          </div>
          <div className="ac-list">
            {manualItems.map((item, idx) => (
              <label key={idx} className="ac-item" style={{ cursor: isAccepted ? 'default' : 'pointer' }}>
                <span className="ac-item-left">
                  <input
                    type="checkbox"
                    disabled={isAccepted}
                    checked={isAccepted || Boolean(checkedManual[String(idx)])}
                    onChange={(e) =>
                      setCheckedManual((prev) => ({ ...prev, [String(idx)]: e.target.checked }))
                    }
                    style={{ marginTop: 3 }}
                  />
                  <span>{item}</span>
                </span>
                <span className="pill warning">人工核对</span>
              </label>
            ))}
          </div>
        </div>
      )}

      {/* 5. Deterministic Machine Evidence & Changed Files (compressed to 1 expandable line) */}
      <div style={{ marginTop: 14 }}>
        {checkerReport ? (
          <CheckerReportPanel report={checkerReport} compactSummary />
        ) : (
          <div className="checker-box passed" style={{ padding: '10px 12px' }}>
            <span className="muted">
              机器检查：{receipt.checkerPassed ? '通过' : '未通过'}
              {receipt.changeScope && receipt.changeScope.length > 0
                ? ` · 变更 ${receipt.changeScope.length} 个文件`
                : ''}
            </span>
          </div>
        )}
      </div>

      {(receipt.foundButUntouched?.length ?? 0) > 0 && (
        <div style={{ marginTop: 10 }}>
          <div className="section-title">发现但未顺手改动的历史问题（隔离记录）</div>
          <ul className="compact-ul">
            {receipt.foundButUntouched!.map((item, idx) => (
              <li key={idx}>{item}</li>
            ))}
          </ul>
        </div>
      )}

      {/* Historical acceptance / rejection records */}
      {decisions.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div className="section-title">验收裁决记录 ({decisions.length})</div>
          <div className="decision-summary-list">
            {decisions.map((d) => (
              <div key={d.id} className="decision-summary-item">
                <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8 }}>
                  <span className={`pill ${d.outcome === 'accepted' ? 'success' : 'danger'}`}>
                    {d.outcome === 'accepted' ? '验收通过' : `退回至 ${d.targetReworkNode || 'implement'}`}
                  </span>
                  <span className="muted">{formatRelativeTime(d.createdAt)}</span>
                </div>
                {d.reason && <div style={{ marginTop: 4 }}>{d.reason}</div>}
              </div>
            ))}
          </div>
        </div>
      )}

      {/* 6. Explicit Acceptance / Rework Action Area */}
      {!isAccepted && (
        <>
          {rejectOpen && (
            <div className="reject-box">
              <label className="field-label" style={{ marginTop: 0 }}>
                退回原因（将作为最高优先级指令带入返工）
              </label>
              <textarea
                className="field-textarea"
                value={rejectReason}
                onChange={(e) => setRejectReason(e.target.value)}
                placeholder="例如：空数组场景虽然不报错，但页面缺少空状态文案提示，请补上后再交验"
              />
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, marginTop: 10, flexWrap: 'wrap' }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
                  <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 12.5, cursor: 'pointer' }}>
                    <input
                      type="radio"
                      name="reject-target"
                      checked={rejectTarget === 'implement'}
                      onChange={() => setRejectTarget('implement')}
                    />
                    <span>退回编码自检（默认）</span>
                  </label>
                  <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 12.5, cursor: 'pointer' }}>
                    <input
                      type="radio"
                      name="reject-target"
                      checked={rejectTarget === 'plan'}
                      onChange={() => setRejectTarget('plan')}
                    />
                    <span>退回施工方案</span>
                  </label>
                </div>
                <div style={{ display: 'flex', gap: 8 }}>
                  <button
                    type="button"
                    className="btn secondary sm"
                    onClick={() => setRejectOpen(false)}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="btn danger sm"
                    disabled={!rejectReason.trim() || submitting || busy}
                    onClick={handleRejectSubmit}
                  >
                    {submitting ? '正在退回…' : '确认退回并立即返工'}
                  </button>
                </div>
              </div>
            </div>
          )}

          <div className="hero-footer">
            <button
              type="button"
              className="btn secondary"
              disabled={busy || receipt.stale}
              onClick={() => setRejectOpen((v) => !v)}
            >
              退回返工
            </button>

            <button
              type="button"
              className="btn primary"
              disabled={!canAcceptNow || submitting || busy}
              title={
                !allManualChecked
                  ? '请先逐条勾选上方所有人工核对项'
                  : blockReasons.length > 0
                    ? blockReasons.join('；')
                    : undefined
              }
              onClick={handleAcceptClick}
            >
              {submitting
                ? '正在提交验收…'
                : `通过验收 · 口径 v${receipt.agreementVersion} @ ${shortSnap}`}
            </button>
          </div>
        </>
      )}
    </section>
  )
}
