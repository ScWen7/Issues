import { useEffect, useState } from 'react'
import { api } from '../api'
import type {
  AcceptanceDecision,
  ACVerificationItem,
  DeliveryReceipt,
  DistillProgress,
  KnowledgeItem,
  PlanNodeProgress,
  Run,
  StageKey,
  Task,
  WorkspaceState,
} from '../types'
import { formatRelativeTime, formatSnapshotShort, getStageLabel, parseCheckerReport } from '../utils'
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

export interface RejectTargetOption {
  key: StageKey
  name: string
  skipped?: boolean
  nextRound: number
}

interface AcceptanceReceiptCardProps {
  task: Task
  run: Run
  receipt: DeliveryReceipt
  workspaceState?: WorkspaceState
  decisions?: AcceptanceDecision[]
  rejectTargets?: RejectTargetOption[]
  planNodes?: PlanNodeProgress[]
  distill?: DistillProgress
  distillAfterAccept?: boolean
  busy?: boolean
  onAccept: (input: { receiptId: string; confirmedAcIds?: string[]; confirmAllAcs?: boolean; confirmedManualItems?: string[]; confirmAllManualItems?: boolean }) => Promise<void>
  onReject: (input: {
    receiptId: string
    reason: string
    targetReworkNode: string
    reworkNodeKeys?: string[]
    autoStartRework: boolean
  }) => Promise<void>
  onRerunCheck: () => Promise<void>
  onTriggerDistill?: () => Promise<void>
  onOpenKnowledge?: () => void
  knowledgeItems?: KnowledgeItem[]
  onKnowledgeRefresh?: () => void
}

export function receiptConfirmations(pendingACs: ACVerificationItem[], manualItems: string[], checkedACs: Record<string, boolean>, checkedManual: Record<string, boolean>) {
  const confirmedAcIds = pendingACs.filter((ac) => checkedACs[ac.acId]).map((ac) => ac.acId)
  const confirmedManualItems = manualItems.filter((_, idx) => checkedManual[String(idx)])
  return {
    confirmedAcIds, confirmedManualItems,
    confirmAllAcs: pendingACs.length > 0 && confirmedAcIds.length === pendingACs.length,
    confirmAllManualItems: manualItems.length > 0 && confirmedManualItems.length === manualItems.length,
  }
}

export function AcceptanceReceiptCard({
  task,
  run,
  receipt,
  workspaceState,
  decisions = [],
  rejectTargets,
  planNodes = [],
  distill,
  distillAfterAccept = false,
  busy = false,
  onAccept,
  onReject,
  onRerunCheck,
  onTriggerDistill,
  onOpenKnowledge,
  knowledgeItems = [],
  onKnowledgeRefresh,
}: AcceptanceReceiptCardProps) {
  const effectiveRejectTargets: RejectTargetOption[] =
    rejectTargets && rejectTargets.length > 0
      ? rejectTargets
      : [{ key: 'implement', name: getStageLabel('implement'), nextRound: 2 }]

  const reworkCandidates = planNodes.filter(
    (pn) => !pn.parentNodeKey && !pn.isFinalGate && pn.kind !== 'checkpoint',
  )

  const [checkedManual, setCheckedManual] = useState<Record<string, boolean>>({})
  const [checkedACs, setCheckedACs] = useState<Record<string, boolean>>({})
  const [showVerifiedACs, setShowVerifiedACs] = useState(false)
  const [showWaivedDetails, setShowWaivedDetails] = useState(false)
  const [rejectOpen, setRejectOpen] = useState(false)
  const [rejectReason, setRejectReason] = useState('')
  const [rejectNodeKeys, setRejectNodeKeys] = useState<Record<string, boolean>>({})
  const [rejectTarget, setRejectTarget] = useState<StageKey>(
    () => effectiveRejectTargets[effectiveRejectTargets.length - 1]?.key ?? 'implement',
  )
  const [copiedVersion, setCopiedVersion] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [distilling, setDistilling] = useState(false)
  const [knowledgeActions, setKnowledgeActions] = useState<Record<string, 'adopted' | 'ignored'>>({})
  const [knowledgeBusy, setKnowledgeBusy] = useState<Record<string, boolean>>({})
  const [knowledgeError, setKnowledgeError] = useState('')
  const candidates = knowledgeItems.filter((item) => item.sourceRunId === run.id && (item.status === 'candidate' || knowledgeActions[item.id]))

  async function handleKnowledgeAction(id: string, action: 'adopted' | 'ignored') {
    setKnowledgeBusy((current) => ({ ...current, [id]: true }))
    setKnowledgeError('')
    try {
      if (action === 'adopted') await api.adoptKnowledge(id)
      else await api.rejectKnowledge(id)
      setKnowledgeActions((current) => ({ ...current, [id]: action }))
      onKnowledgeRefresh?.()
    } catch (error) {
      setKnowledgeError(error instanceof Error ? error.message : String(error))
    } finally {
      setKnowledgeBusy((current) => ({ ...current, [id]: false }))
    }
  }

  const manualItems = (receipt.manualConfirmItems ?? []).map((item) => item.trim()).filter(Boolean)
  useEffect(() => {
    setCheckedManual({})
    setCheckedACs({})
  }, [receipt.id])

  useEffect(() => {
    if (!effectiveRejectTargets.some((t) => t.key === rejectTarget)) {
      setRejectTarget(effectiveRejectTargets[effectiveRejectTargets.length - 1]?.key ?? 'implement')
    }
  }, [effectiveRejectTargets, rejectTarget])

  const selectedRejectTarget =
    effectiveRejectTargets.find((t) => t.key === rejectTarget) ?? effectiveRejectTargets[effectiveRejectTargets.length - 1]

  const acCoverage = receipt.acCoverage ?? []
  const verifiedACs = acCoverage.filter((a) => a.status === 'verified')
  const pendingACs = acCoverage.filter((a) => a.status === 'pending_verification')
  const failedACs = acCoverage.filter((a) => a.status === 'failed' || a.status === 'stale')

  const acceptedDecision = decisions.find((d) => d.deliveryReceiptId === receipt.id && d.outcome === 'accepted')
  const isAccepted = Boolean(acceptedDecision) || (task.status === 'accepted' && decisions.length === 0)
  const drifted = workspaceState?.matchesLatestReceipt === false
  const agreementMismatch = receipt.agreementVersion < task.agreementVersion
  const effectiveStale = receipt.stale || Boolean(drifted) || agreementMismatch

  const checkerReport = parseCheckerReport(receipt.checkerResultsJson)

  // Hard deterministic blockers (cannot be ticked past without re-running check).
  const blockReasons: string[] = []
  if (receipt.stale && receipt.staleReason) {
    blockReasons.push(receipt.staleReason)
  } else if (drifted && workspaceState?.driftReason) {
    blockReasons.push(workspaceState.driftReason)
  } else if (agreementMismatch) {
    blockReasons.push(`回执基于旧口径 v${receipt.agreementVersion}（当前口径 v${task.agreementVersion}）`)
  }
  if (!receipt.checkerPassed) {
    blockReasons.push('确定性检查未通过')
  }
  if (failedACs.length > 0) {
    blockReasons.push(`${failedACs.map((a) => a.acId).join('、')} 检查失败或已过期`)
  }

  const confirmations = receiptConfirmations(pendingACs, manualItems, checkedACs, checkedManual)
  const allPendingACsChecked = !pendingACs.length || confirmations.confirmAllAcs
  const allManualChecked = !manualItems.length || confirmations.confirmAllManualItems
  const taskClosed = task.status === 'accepted' || isAccepted
  const canAcceptNow = !!workspaceState && !taskClosed && blockReasons.length === 0 && allPendingACsChecked && allManualChecked

  const waivedReviews = receipt.waivedReviews ?? []
  const nonBlockingDecisions = waivedReviews.filter(
    (w) => w.decisionMode === 'accept_non_blocking',
  )
  const riskWaivers = waivedReviews.filter(
    (w) => w.decisionMode !== 'accept_non_blocking',
  )
  const totalNonBlockingIssues = nonBlockingDecisions.reduce(
    (sum, w) => sum + (w.blockingIssues?.length ?? 0),
    0,
  )
  const totalRiskWaivedIssues = riskWaivers.reduce(
    (sum, w) => sum + (w.blockingIssues?.length ?? 0),
    0,
  )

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

  function handleCheckAllPending() {
    const nextAC: Record<string, boolean> = {}
    for (const a of pendingACs) nextAC[a.acId] = true
    setCheckedACs(nextAC)
  }

  async function handleAcceptClick() {
    if (!canAcceptNow || submitting || busy) return
    setSubmitting(true)
    try {
      await onAccept({ receiptId: receipt.id, ...confirmations })
    } finally {
      setSubmitting(false)
    }
  }

  async function handleRejectSubmit() {
    if (!rejectReason.trim() || submitting || busy) return
    setSubmitting(true)
    try {
      const selectedKeys = Object.entries(rejectNodeKeys)
        .filter(([, checked]) => checked)
        .map(([k]) => k)
      await onReject({
        receiptId: receipt.id,
        reason: rejectReason.trim(),
        targetReworkNode: rejectTarget,
        reworkNodeKeys:
          rejectTarget === 'implement' && selectedKeys.length > 0 ? selectedKeys : undefined,
        autoStartRework: true,
      })
      setRejectReason('')
      setRejectNodeKeys({})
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
      {/* 1. System-computed Verdict Bar */}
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
              ? `人工验收已通过 · 口径 v${receipt.agreementVersion}`
              : blockReasons.length > 0
                ? '暂不能通过验收'
                : '确定性检查已全绿 · 请核对体验后拍板'}
          </span>
        </h2>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          {waivedReviews.length > 0 && (
            <span className="pill warning">含人工放行意见</span>
          )}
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
              onClick={onRerunCheck}
            >
              <IconRefresh size={13} />
              <span>重新检查补齐最新证据</span>
            </button>
          </div>
        </div>
      )}

      {/* 2. Experience Entry & Verifiable Version */}
      <div className="receipt-entry-bar">
        <div style={{ minWidth: 0 }}>
          <div className="muted" style={{ fontSize: 11.5 }}>可验版本与隔离工作区</div>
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
            <span>{copiedVersion ? '已复制目录' : '复制 Worktree 路径'}</span>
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
          <strong>交付摘要：</strong>
          {receipt.reviewSummary}
        </div>
      )}

      {nonBlockingDecisions.length > 0 && (
        <div className="callout info" style={{ marginTop: 12 }}>
          <div>
            <strong>
              含 {totalNonBlockingIssues > 0 ? `${totalNonBlockingIssues} 项` : `${nonBlockingDecisions.length} 处`}已裁定非阻断的审查意见（转人工验收核对）
            </strong>
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginTop: 6 }}>
            {nonBlockingDecisions.map((w, idx) => {
              const scopeLabel = [w.planNodeTitle || w.planNodeKey, w.stepName || w.stepKey]
                .filter(Boolean)
                .join(' / ')
              return (
                <div key={`nb-${w.waivedAttemptId}-${idx}`} className="waived-receipt-item">
                  <div>
                    {scopeLabel && <strong style={{ marginRight: 6 }}>[{scopeLabel}]</strong>}
                    <span>裁定说明：{w.reason}</span>
                  </div>
                  <div className="muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                    {w.waivedBy || 'local-operator'} · {formatRelativeTime(w.waivedAt)}
                    {w.waivedAttemptNumber ? ` · 对应审查 #${w.waivedAttemptNumber}` : ''}
                  </div>
                  {(w.blockingIssues?.length ?? 0) > 0 && (
                    <details style={{ marginTop: 4 }}>
                      <summary style={{ cursor: 'pointer', fontSize: 12, color: 'var(--accent-ink)' }}>
                        查看转验收核对的 {w.blockingIssues!.length} 条争议项
                      </summary>
                      <ul className="compact-ul" style={{ marginTop: 6 }}>
                        {w.blockingIssues!.map((issue, iIdx) => (
                          <li key={iIdx}>{issue}</li>
                        ))}
                      </ul>
                    </details>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      )}

      {riskWaivers.length > 0 && (
        <div className="callout warning" style={{ marginTop: 12 }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            <div>
              <strong>
                含 {totalRiskWaivedIssues > 0 ? `${totalRiskWaivedIssues} 项` : `${riskWaivers.length} 处`}人工放行的遗留风险
              </strong>
            </div>
            {totalRiskWaivedIssues > 0 && (
              <button
                type="button"
                className="btn ghost sm"
                onClick={() => setShowWaivedDetails((v) => !v)}
              >
                {showWaivedDetails ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                <span>{showWaivedDetails ? '收起遗留项' : '展开遗留项'}</span>
              </button>
            )}
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginTop: 6 }}>
            {riskWaivers.map((w, idx) => {
              const scopeLabel = [w.planNodeTitle || w.planNodeKey, w.stepName || w.stepKey]
                .filter(Boolean)
                .join(' / ')
              return (
                <div key={`${w.waivedAttemptId}-${idx}`} className="waived-receipt-item">
                  <div>
                    {scopeLabel && <strong style={{ marginRight: 6 }}>[{scopeLabel}]</strong>}
                    <span>放行理由：{w.reason}</span>
                  </div>
                  <div className="muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                    {w.waivedBy || 'local-operator'} · {formatRelativeTime(w.waivedAt)}
                    {w.waivedAttemptNumber ? ` · 对应审查 #${w.waivedAttemptNumber}` : ''}
                  </div>
                  {showWaivedDetails && (w.blockingIssues?.length ?? 0) > 0 && (
                    <ul className="compact-ul" style={{ marginTop: 6 }}>
                      {w.blockingIssues!.map((issue, iIdx) => (
                        <li key={iIdx}>{issue}</li>
                      ))}
                    </ul>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      )}

      {/* 3. AC Coverage & Interactive Human Confirmation Checklist */}
      {acCoverage.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6, gap: 8, flexWrap: 'wrap' }}>
            <div className="section-title" style={{ margin: 0 }}>
              {isAccepted ? '研发原始验证状态' : '验收标准核对'} ({verifiedACs.length}/{acCoverage.length} 已验证
              {!isAccepted && pendingACs.length > 0 ? ` · ${pendingACs.length} 项待你勾选确认` : ''})
            </div>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              {pendingACs.length > 0 && !isAccepted && blockReasons.length === 0 && !allPendingACsChecked && (
                <button type="button" className="link-btn" style={{ fontSize: 12 }} onClick={handleCheckAllPending}>
                  全部勾选确认
                </button>
              )}
              {verifiedACs.length > 0 && (
                <button
                  type="button"
                  className="btn ghost sm"
                  onClick={() => setShowVerifiedACs((v) => !v)}
                >
                  {showVerifiedACs ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                  <span>
                    {showVerifiedACs ? '收起已验证项' : `✓ ${verifiedACs.length} 项已验证`}
                  </span>
                </button>
              )}
            </div>
          </div>

          <div className="ac-list">
            {failedACs.map((item) => (
              <div key={item.acId} className="ac-item ac-unverified">
                <div style={{ flex: 1 }}>
                  <div>
                    <strong>{item.acId}</strong> {item.text}
                  </div>
                  {(item.packageResults?.length ?? 0) > 1 ? <PackageVerificationDetails item={item} /> : item.evidence && (
                    <div className="muted" style={{ fontSize: 12, marginTop: 3 }}>
                      说明：{item.evidence}
                    </div>
                  )}
                </div>
                <span className="pill danger">{item.status === 'failed' ? '未通过' : '已过期'}</span>
              </div>
            ))}

            {pendingACs.map((item) => {
              const checked = isAccepted ? !!acceptedDecision?.confirmedAcIds?.includes(item.acId) : Boolean(checkedACs[item.acId])
              return (
                <label
                  key={item.acId}
                  className="ac-item"
                  style={{ cursor: isAccepted || blockReasons.length > 0 ? 'default' : 'pointer' }}
                >
                  <span className="ac-item-left">
                    <input
                      type="checkbox"
                      disabled={isAccepted || blockReasons.length > 0}
                      checked={checked}
                      onChange={(e) =>
                        setCheckedACs((prev) => ({ ...prev, [item.acId]: e.target.checked }))
                      }
                      style={{ marginTop: 3 }}
                    />
                    <span>
                      <strong>{item.acId}</strong> {item.text}
                      {(item.packageResults?.length ?? 0) > 1 ? <PackageVerificationDetails item={item} /> : item.evidence && (
                        <div className="muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                          {item.evidence}
                        </div>
                      )}
                    </span>
                  </span>
                  <span className={`pill ${checked ? 'success' : 'warning'}`}>
                    {isAccepted ? '研发待验证' : checked ? '已确认' : '待核对'}
                  </span>
                </label>
              )
            })}

            {showVerifiedACs &&
              verifiedACs.map((item) => (
                <div key={item.acId} className="ac-item">
                  <div style={{ flex: 1 }}>
                    <div>
                      <strong>{item.acId}</strong> {item.text}
                    </div>
                    {(item.packageResults?.length ?? 0) > 1 ? <PackageVerificationDetails item={item} /> : item.evidence && (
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

      {/* 4. Manual Confirmation Items */}
      {manualItems.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div className="section-title" style={{ color: 'var(--warning)' }}>
            {isAccepted ? '人工核对项' : '红线触发人工核对项（全部勾选后方可点击通过）'}
          </div>
          <div className="ac-list">
            {manualItems.map((item, idx) => (
              <label key={idx} className="ac-item" style={{ cursor: isAccepted ? 'default' : 'pointer' }}>
                <span className="ac-item-left">
                  <input
                    type="checkbox"
                    disabled={isAccepted}
                    checked={isAccepted ? !!acceptedDecision?.confirmedManualItems?.includes(item) : Boolean(checkedManual[String(idx)])}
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

      {/* 5. Deterministic Machine Evidence & Changed Files */}
      <div style={{ marginTop: 14 }}>
        {checkerReport ? (
          <CheckerReportPanel report={checkerReport} compactSummary />
        ) : (
          <div className="checker-box passed" style={{ padding: '10px 12px' }}>
            <span className="muted">
              确定性检查：{receipt.checkerPassed ? '通过' : '未通过'}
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

      {decisions.length > 0 && (
        <div style={{ marginTop: 14 }}>
          <div className="section-title">验收裁决记录 ({decisions.length})</div>
          <div className="decision-summary-list">
            {decisions.map((d) => (
              <div key={d.id} className="decision-summary-item">
                <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8 }}>
                  <span className={`pill ${d.outcome === 'accepted' ? 'success' : 'danger'}`}>
                    {d.outcome === 'accepted'
                      ? '验收通过'
                      : `退回至 ${getStageLabel(d.targetReworkNode || 'implement')}`}
                  </span>
                  <span className="muted">{formatRelativeTime(d.createdAt)}</span>
                </div>
                {d.outcome === 'accepted' && (
                  <div>
                    <strong>验收人 · {d.decidedBy || '本地操作人'}</strong>
                    {!!d.confirmedAcIds?.length && <div>人工确认的 AC · {d.confirmedAcIds.join('、')}</div>}
                    {!!d.confirmedManualItems?.length && <div>人工确认的核对项 · {d.confirmedManualItems.join('、')}</div>}
                  </div>
                )}
                {d.reason && <div style={{ marginTop: 4 }}>{d.reason}</div>}
              </div>
            ))}
          </div>
        </div>
      )}

      {/* 6. Fixed Single-Primary-CTA Acceptance Action Bar */}
      {!taskClosed ? (
        <>
          {rejectOpen && (
            <div className="reject-box">
              <label className="field-label" style={{ marginTop: 0 }}>
                打回原因（将作为最高优先级指令带入返工）
              </label>
              <textarea
                className="field-textarea"
                value={rejectReason}
                onChange={(e) => setRejectReason(e.target.value)}
                placeholder="例如：空数组场景虽然不报错，但页面缺少空状态文案提示，请补上后再交验"
              />
              {rejectTarget === 'implement' && reworkCandidates.length > 1 && (
                <div style={{ marginTop: 8 }}>
                  <div className="muted" style={{ fontSize: 12, marginBottom: 4 }}>
                    指定需返工的工作包（不选则整体进入新一轮，未勾选的无关工作包会保留已完成产物）：
                  </div>
                  <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                    {reworkCandidates.map((pn) => {
                      const checked = Boolean(rejectNodeKeys[pn.nodeKey])
                      return (
                        <label
                          key={pn.nodeKey}
                          className={`btn xs ${checked ? 'primary' : 'secondary'}`}
                          style={{ cursor: 'pointer' }}
                        >
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={(e) =>
                              setRejectNodeKeys((prev) => ({
                                ...prev,
                                [pn.nodeKey]: e.target.checked,
                              }))
                            }
                            style={{ marginRight: 4 }}
                          />
                          <span>{pn.title || pn.nodeKey}</span>
                        </label>
                      )
                    })}
                  </div>
                </div>
              )}
              <div style={{ display: 'flex', flexDirection: 'column', gap: 10, marginTop: 10 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                  <div className="reject-target-group" role="radiogroup" aria-label="退回目标阶段">
                    {effectiveRejectTargets.map((target) => (
                      <button
                        key={target.key}
                        type="button"
                        className={`reject-target-btn ${rejectTarget === target.key ? 'active' : ''}`}
                        onClick={() => setRejectTarget(target.key)}
                      >
                        <span>{target.name}</span>
                        {target.skipped && <span className="reject-target-skipped">曾跳过</span>}
                      </button>
                    ))}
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
                      {submitting ? '正在退回…' : '确认打回并立即返工'}
                    </button>
                  </div>
                </div>
                {selectedRejectTarget && (
                  <div className="reject-consequence-hint">
                    退回「{selectedRejectTarget.name}」第 {selectedRejectTarget.nextRound} 轮；当前交验回执及下游阶段旧轮次将标为已过期。
                  </div>
                )}
              </div>
            </div>
          )}

          <div className="hero-footer">
            {!rejectOpen && (
              <button
                type="button"
                className="btn secondary"
                disabled={busy || receipt.stale}
                onClick={() => setRejectOpen(true)}
              >
                打回返工
              </button>
            )}

            <button
              type="button"
              className="btn primary"
              disabled={!canAcceptNow || submitting || busy}
              title={
                !allPendingACsChecked
                  ? '请先勾选确认上方所有待核对 AC 项'
                  : !allManualChecked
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
      ) : (
        <div className="distill-post-accept" id="distill-section">
          <div className="distill-post-head">
            <span className="distill-post-title">后续 · 知识沉淀</span>
            {distill?.status === 'running' ? (
              <span className="pill running">
                <span className="status-dot inline running" />
                正在提炼经验
              </span>
            ) : distill?.status === 'succeeded' ? (
              <span className="pill success">
                已生成 {distill.candidateCount ?? 0} 条候选经验
              </span>
            ) : distill?.status === 'failed' ? (
              <span className="pill neutral">沉淀未成功（不影响验收结果）</span>
            ) : (
              <span className="pill neutral">
                {distillAfterAccept ? '等待触发' : '未自动开启'}
              </span>
            )}
          </div>
          <div className="distill-post-body">
            <div className="distill-post-desc">
              {distill?.status === 'running'
                ? '正在整理本次需求澄清、方案设计与返工记录，生成可复用的候选经验。'
                : distill?.status === 'succeeded'
                  ? `已提取 ${distill.candidateCount ?? 0} 条待审核经验并进入项目知识库，采纳后生效，供后续 Agent 执行时按需自主检索。`
                  : distill?.status === 'failed'
                    ? `${distill.errorMessage ? `原因：${distill.errorMessage}。` : ''}任务已验收通过，可按需重试知识沉淀。`
                    : '将本次交验过程提炼为可复用规范与避坑经验，经人工采纳后生效。'}
            </div>
            {distill?.status === 'succeeded' && candidates.length > 0 && (
              <div className="list-table" style={{ width: '100%' }}>
                {candidates.slice(0, 3).map((item) => (
                  <div className="list-row" key={item.id}>
                    <span className="list-row-main">{item.title}</span>
                    {knowledgeActions[item.id] ? (
                      <span className="muted">{knowledgeActions[item.id] === 'adopted' ? '已采纳' : '已忽略'}</span>
                    ) : (
                      <div className="distill-post-actions">
                        <button type="button" className="btn secondary sm" disabled={knowledgeBusy[item.id]} onClick={() => void handleKnowledgeAction(item.id, 'adopted')}>采纳</button>
                        <button type="button" className="btn ghost sm" disabled={knowledgeBusy[item.id]} onClick={() => void handleKnowledgeAction(item.id, 'ignored')}>忽略</button>
                      </div>
                    )}
                  </div>
                ))}
                {candidates.length > 3 && onOpenKnowledge && (
                  <button type="button" className="btn ghost sm" onClick={onOpenKnowledge}>还有 {candidates.length - 3} 条 → 打开知识中心</button>
                )}
              </div>
            )}
            {knowledgeError && <div className="muted" role="alert">{knowledgeError}</div>}
            <div className="distill-post-actions">
              {distill?.status === 'succeeded' && candidates.length <= 3 && onOpenKnowledge && (
                <button type="button" className="btn secondary sm" onClick={onOpenKnowledge}>
                  打开知识中心
                </button>
              )}
              {onTriggerDistill && distill?.status !== 'running' && (
                <button
                  type="button"
                  className="btn secondary sm"
                  disabled={distilling || busy}
                  onClick={async () => {
                    setDistilling(true)
                    try {
                      await onTriggerDistill()
                    } finally {
                      setDistilling(false)
                    }
                  }}
                >
                  {distilling
                    ? '正在沉淀…'
                    : distill?.status === 'failed'
                      ? '重试知识沉淀'
                      : distill?.status === 'succeeded'
                        ? '再次检查状态'
                        : '立即沉淀经验'}
                </button>
              )}
            </div>
          </div>
        </div>
      )}
    </section>
  )
}

function PackageVerificationDetails({ item }: { item: ACVerificationItem }) {
  const labels = { verified: '已验证', pending_verification: '待核对', failed: '未通过', stale: '已过期' }
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 5, fontSize: 12 }}>
      {item.packageResults?.map((result, index) => (
        <div key={`${result.planNodeKey}-${result.repoKey}-${index}`}>
          <strong>{result.planNodeTitle || result.planNodeKey || '工作包'}{result.repoKey ? ` / ${result.repoKey}` : ''}</strong>
          <span className={`pill ${result.status === 'verified' ? 'success' : result.status === 'failed' || result.status === 'stale' ? 'danger' : 'warning'}`} style={{ marginLeft: 6 }}>
            {result.status ? labels[result.status] : '待核对'}
          </span>
          {result.evidence && <div className="muted" style={{ marginTop: 2 }}>{result.evidence}</div>}
        </div>
      ))}
    </div>
  )
}
