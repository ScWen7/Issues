import { AlertCircle, Check, Minus, ShieldCheck } from 'lucide-react'
import type { RunProgress, StageKey, StageProgress } from '../types'

interface StageBarProps {
  progress: RunProgress
  taskStatus: string
  hasReceipt: boolean
  isRunRunning: boolean
  viewingStageKey: StageKey
  onSelectStage: (stageKey: StageKey) => void
  onSelectDistill?: () => void
}

export function StageBar({
  progress,
  taskStatus,
  hasReceipt,
  isRunRunning,
  viewingStageKey,
  onSelectStage,
  onSelectDistill,
}: StageBarProps) {
  const showDistillChip =
    taskStatus === 'accepted' && (progress.distillAfterAccept || Boolean(progress.distill))

  function isStageClickable(stage: StageProgress): boolean {
    if (stage.key === progress.activeStageKey) return true
    if (stage.status !== 'pending') return true
    if (stage.steps.some((s) => s.attemptCount > 0)) return true
    if (stage.key === 'accept' && hasReceipt) return true
    return false
  }

  const distill = progress.distill
  const distillLabel =
    distill?.status === 'running'
      ? '知识沉淀中'
      : distill?.status === 'succeeded'
        ? distill.candidateCount && distill.candidateCount > 0
          ? `已沉淀 ${distill.candidateCount} 条`
          : '已沉淀'
        : distill?.status === 'failed'
          ? '沉淀未完成'
          : '沉淀'

  return (
    <div className="stage-bar" aria-label="研发阶段进度">
      {progress.stages.map((stage, idx) => {
        const isActiveStage = stage.key === progress.activeStageKey
        const isViewing = stage.key === viewingStageKey
        const isSkipped = stage.status === 'skipped'
        const isFailed = stage.status === 'failed' || stage.status === 'blocked'
        const isWaiting = stage.status === 'waiting_human'
        const isRunningStage = stage.status === 'running' || (isRunRunning && isActiveStage)
        const isDone = stage.status === 'succeeded' && !isRunningStage
        const clickable = isStageClickable(stage)

        const doneStepsCount = stage.steps.filter((s) => s.status === 'succeeded' && !s.stale).length
        const showStepRatio = stage.steps.length > 1 && !isSkipped
        const showRoundBadge = (stage.round ?? 0) > 1 && !isSkipped

        let cls = 'stage-step'
        if (clickable) cls += ' clickable'
        if (isViewing) cls += ' viewing'
        if (isSkipped) cls += ' skipped'
        else if (isFailed) cls += ' failed'
        else if (isRunningStage) cls += ' running'
        else if (isWaiting) cls += ' waiting'
        else if (isDone) cls += ' done'

        return (
          <span key={stage.key} className="stage-chain-item">
            {idx > 0 && (
              <span className="stage-sep" aria-hidden="true">
                →
              </span>
            )}
            <button
              type="button"
              disabled={!clickable}
              className={cls}
              onClick={() => onSelectStage(stage.key)}
            >
              {isSkipped ? (
                <Minus size={11} />
              ) : isFailed ? (
                <AlertCircle size={12} />
              ) : isRunningStage ? (
                <span className="status-dot inline running" />
              ) : isDone ? (
                <Check size={12} />
              ) : isWaiting && stage.key === 'accept' ? (
                <ShieldCheck size={12} />
              ) : isWaiting ? (
                <span className="status-dot inline warning" />
              ) : (
                <span className="stage-index-num tabular-nums">{idx + 1}</span>
              )}
              <span>{stage.name}</span>
              {isSkipped && <span className="stage-skipped-tag">已跳过</span>}
              {showStepRatio && (
                <span className="stage-step-progress tabular-nums">
                  {doneStepsCount}/{stage.steps.length}
                </span>
              )}
              {showRoundBadge && (
                <span className="stage-round-badge tabular-nums">×{stage.round}</span>
              )}
            </button>
          </span>
        )
      })}
      {showDistillChip && (
        <span className="stage-chain-item">
          <span className="stage-sep" aria-hidden="true">
            →
          </span>
          <button
            type="button"
            className={`stage-distill-chip ${distill?.status ?? 'not_started'}`}
            title={
              distill?.status === 'failed' && distill.errorMessage
                ? `沉淀未完成（不影响已验收）：${distill.errorMessage}`
                : '查看或触发验收后知识沉淀（可选）'
            }
            onClick={() => onSelectDistill?.()}
          >
            {distill?.status === 'running' && <span className="status-dot inline running" />}
            {distill?.status === 'succeeded' && <Check size={11} />}
            <span>{distillLabel}</span>
          </button>
        </span>
      )}
    </div>
  )
}
