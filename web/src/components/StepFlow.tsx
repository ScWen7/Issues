import { useEffect, useRef, useState } from 'react'
import { AlertCircle, Bot, Check, ChevronRight, Circle, ShieldCheck, Terminal } from 'lucide-react'
import type { NodeAttempt, StageProgress, StepProgress } from '../types'
import {
  formatDuration,
  isStepWaitingForRerun,
  parseCheckerReport,
  parseClarifyPayload,
  parseImplementPayload,
  parsePlanPayload,
  parseReviewPayload,
} from '../utils'

interface StepFlowProps {
  stage: StageProgress
  attempts: NodeAttempt[]
  planNodeId?: string
  planNodeTitle?: string
  planNodeTooltip?: string
  planNodeStatus?: string
  hasWaitingUpstreamPackage?: boolean
  selectedStepKey: string
  isRunRunning: boolean
  elapsedSec: number
  onSelectStep: (stepKey: string) => void
}

function firstLine(text?: string): string {
  if (!text) return ''
  const line = text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .find(Boolean)
  if (!line) return ''
  return line.replace(/^#+\s*/, '')
}

function resolveStepAttempt(
  step: StepProgress,
  stage: StageProgress,
  attempts: NodeAttempt[],
  planNodeId?: string,
): NodeAttempt | undefined {
  if (step.latestAttemptId) {
    const byId = attempts.find((a) => a.id === step.latestAttemptId)
    if (byId) return byId
  }
  const filtered = attempts.filter(
    (a) =>
      (!stage.activationId || a.activationId === stage.activationId) &&
      (!planNodeId || !a.planNodeId || a.planNodeId === planNodeId) &&
      (a.stepKey || a.nodeKey) === step.key,
  )
  return filtered[filtered.length - 1]
}

function buildStepSummary(
  step: StepProgress,
  attempt: NodeAttempt | undefined,
  isStepRunning: boolean,
  isWaitingRerun: boolean,
  hasUpstreamFailed: boolean,
): string {
  if (isWaitingRerun) {
    return hasUpstreamFailed ? '等待前置完成' : '待重新执行'
  }
  if (step.stale) {
    return step.staleReason || '前置步骤已重跑，结果已过期'
  }
  if (step.status === 'waiting_human') {
    if (step.kind === 'review') {
      const rev = parseReviewPayload(attempt)
      if (rev) {
        const cnt = rev.blocking_issues?.length ?? 0
        if (cnt > 0) {
          return `待人工仲裁 · ${cnt} 项阻塞争议`
        }
        return step.escalationReason || firstLine(rev.escalation_reason) || '待人工仲裁'
      }
      return step.escalationReason || '待人工仲裁'
    }
    return step.escalationReason || step.errorMessage || '遇阻待人工裁决'
  }
  if ((step.status === 'failed' || step.status === 'blocked') && step.errorMessage) {
    return step.errorMessage
  }
  if (step.kind === 'check') {
    const rep = parseCheckerReport(attempt?.artifactsJson)
    if (rep) {
      const cmds = rep.commandResults ?? []
      if (cmds.length > 0) {
        const passed = cmds.filter((c) => c.passed).length
        const firstFailed = cmds.find((c) => !c.passed)
        if (firstFailed) {
          return `${passed}/${cmds.length} 通过 · ${firstFailed.name || firstFailed.command} 失败`
        }
        return `${passed}/${cmds.length} 命令全部通过`
      }
      const changed = rep.changedFiles?.length ?? 0
      return changed > 0 ? `改动 ${changed} 个文件 · 已扫描` : '检查已完成'
    }
    return isStepRunning ? '正在执行检查命令…' : '待执行'
  }
  if (step.kind === 'review') {
    const rev = parseReviewPayload(attempt)
    if (rev) {
      if (rev.verdict === 'waived') {
        const cnt = rev.waived_blocking_issues?.length ?? 0
        if (rev.decision_mode === 'accept_non_blocking') {
          return cnt > 0 ? `已裁定非阻断 · ${cnt} 项转验收` : '已裁定非阻断'
        }
        return cnt > 0 ? `人工放行 · 遗留 ${cnt} 项` : '人工放行'
      }
      if (rev.verdict === 'need_human') {
        return firstLine(rev.escalation_reason) || firstLine(rev.review_summary) || '待人工仲裁'
      }
      const blockingCount = rev.blocking_issues?.length ?? 0
      if (rev.verdict === 'pass') {
        return firstLine(rev.review_summary) || '审查通过'
      }
      if (blockingCount > 0) {
        return `需返工 · ${blockingCount} 个阻塞问题`
      }
      return firstLine(rev.review_summary) || '未通过审查'
    }
    return isStepRunning ? '正在交叉审查…' : '待执行'
  }

  const impl = parseImplementPayload(attempt)
  if (impl) {
    if ((impl.changed_files?.length ?? 0) > 0) {
      return `改动 ${impl.changed_files!.length} 个文件`
    }
    return firstLine(impl.summary) || '已完成'
  }
  const plan = parsePlanPayload(attempt)
  if (plan) {
    return firstLine(plan.summary) || '方案已生成'
  }
  const clarify = parseClarifyPayload(attempt)
  if (clarify) {
    return firstLine(clarify.restatement) || '草案已生成'
  }
  return isStepRunning ? '正在执行…' : step.attemptCount > 0 ? '已完成' : '待执行'
}

function stepKindIcon(kind: string) {
  if (kind === 'check') return <Terminal size={13} />
  if (kind === 'review') return <ShieldCheck size={13} />
  return <Bot size={13} />
}

export function StepFlow({
  stage,
  attempts,
  planNodeId,
  planNodeTitle,
  planNodeTooltip,
  planNodeStatus,
  hasWaitingUpstreamPackage,
  selectedStepKey,
  isRunRunning,
  elapsedSec,
  onSelectStep,
}: StepFlowProps) {
  const prevStatusRef = useRef<Record<string, string>>({})
  const selectedCardRef = useRef<HTMLButtonElement | null>(null)
  const [justDoneMap, setJustDoneMap] = useState<Record<string, boolean>>({})

  const scope = planNodeId || stage.activationId || stage.key

  useEffect(() => {
    selectedCardRef.current?.scrollIntoView({ inline: 'nearest', block: 'nearest' })
  }, [selectedStepKey, scope])

  const stepStates = stage.steps.map((step, idx) => {
    const attempt = resolveStepAttempt(step, stage, attempts, planNodeId)
    const parentStatus = planNodeStatus || stage.status
    const isRunning =
      !step.stale &&
      (step.status === 'running' ||
        (isRunRunning && stage.activeStepKey === step.key && attempt?.status === 'running'))
    const isWaitingRerun =
      !isRunning &&
      isStepWaitingForRerun(stage.steps, idx, {
        isRunRunning,
        parentStatus,
        hasWaitingUpstreamPackage,
      })
    const isStale = !isRunning && step.stale && !isWaitingRerun
    const hasUpstreamFailed = stage.steps
      .slice(0, idx)
      .some((prev) => !prev.stale && (prev.status === 'failed' || prev.status === 'blocked' || prev.status === 'waiting_human'))
    const isWaiting = !step.stale && step.status === 'waiting_human'
    const isFailed = !step.stale && (step.status === 'failed' || step.status === 'blocked')
    const isDone = !step.stale && step.status === 'succeeded' && !isRunning
    const stateKey = isRunning
      ? 'running'
      : isStale
        ? 'stale'
        : isWaiting
          ? 'waiting'
          : isFailed
            ? 'failed'
            : isDone
              ? 'done'
              : 'pending'
    return {
      step,
      attempt,
      isRunning,
      isWaitingRerun,
      hasUpstreamFailed,
      isWaiting,
      isFailed,
      isDone,
      stateKey,
    }
  })

  // Trigger one-shot completion animation ONLY when observing running -> done live in this component.
  useEffect(() => {
    const scope = planNodeId || stage.activationId || stage.key
    const newlyDone: string[] = []
    for (const item of stepStates) {
      const id = `${scope}:${item.step.key}`
      const prev = prevStatusRef.current[id]
      if (prev === 'running' && item.stateKey === 'done') {
        newlyDone.push(id)
      }
      prevStatusRef.current[id] = item.stateKey
    }
    if (newlyDone.length === 0) return

    setJustDoneMap((cur) => {
      const next = { ...cur }
      for (const id of newlyDone) next[id] = true
      return next
    })
    const timer = window.setTimeout(() => {
      setJustDoneMap((cur) => {
        const next = { ...cur }
        for (const id of newlyDone) delete next[id]
        return next
      })
    }, 650)
    return () => window.clearTimeout(timer)
  })

  return (
    <div className="step-flow-strip">
      <nav className="step-flow" aria-label={`${stage.name}执行步骤流水线`}>
        {planNodeTitle && (
          <div className="step-flow-crumb" title={planNodeTooltip || planNodeTitle}>
            <span className="step-flow-crumb-text">{planNodeTitle}</span>
            <ChevronRight size={12} className="step-flow-crumb-sep" />
          </div>
        )}

        <div className="step-flow-track">
          {stepStates.map(
            (
              {
                step,
                attempt,
                isRunning,
                isWaitingRerun,
                hasUpstreamFailed,
                isWaiting,
                isFailed,
                isDone,
                stateKey,
              },
              idx,
            ) => {
              const isSelected = step.key === selectedStepKey
              const summary = buildStepSummary(
                step,
                attempt,
                isRunning,
                isWaitingRerun,
                hasUpstreamFailed,
              )
              const id = `${scope}:${step.key}`
              const isJustDone = Boolean(justDoneMap[id])

              let durationLabel = ''
              if (isRunning) {
                durationLabel = elapsedSec > 0 ? formatDuration(elapsedSec * 1000) : '进行中'
              } else if (!isWaitingRerun && step.durationMs && step.durationMs > 0) {
                durationLabel = formatDuration(step.durationMs)
              }

            const prevItem = idx > 0 ? stepStates[idx - 1] : undefined
            const connClass =
              isRunning && (prevItem?.isDone || idx > 0)
                ? 'is-active'
                : prevItem?.isDone
                  ? 'is-done'
                  : 'is-pending'

            return (
              <div key={step.key} className="step-flow-node-wrap">
                {idx > 0 && (
                  <div
                    className={`step-flow-conn ${connClass} ${
                      prevItem && justDoneMap[`${scope}:${prevItem.step.key}`] ? 'just-done' : ''
                    }`}
                    aria-hidden="true"
                  >
                    <span className="step-flow-conn-track" />
                  </div>
                )}

                <button
                  ref={isSelected ? selectedCardRef : undefined}
                  type="button"
                  className={[
                    'step-flow-card',
                    `is-${stateKey}`,
                    isSelected ? 'selected' : '',
                    isJustDone ? 'just-done' : '',
                  ]
                    .filter(Boolean)
                    .join(' ')}
                  aria-current={isSelected ? 'step' : undefined}
                  onClick={() => onSelectStep(step.key)}
                >
                  <div className="step-flow-card-ic-wrap">
                    <span className={`sop-card-icon sm kind-${step.kind}`}>
                      {stepKindIcon(step.kind)}
                    </span>
                    <span
                      className={`step-flow-dot is-${stateKey} ${isRunning ? 'status-halo' : ''}`}
                      aria-hidden="true"
                    >
                      {isDone ? (
                        <Check size={8} strokeWidth={3} />
                      ) : isFailed || isWaiting ? (
                        <AlertCircle size={8} />
                      ) : isRunning ? (
                        <span className="step-flow-dot-core" />
                      ) : (
                        <Circle size={5} />
                      )}
                    </span>
                  </div>

                  <div className="step-flow-card-body">
                    <div className="step-flow-card-top">
                      <span className="step-flow-name">
                        {step.name}
                        {step.attemptCount > 1 && (
                          <span className="step-flow-attempts tabular-nums">
                            ×{step.attemptCount}
                          </span>
                        )}
                      </span>
                      {durationLabel && (
                        <span className="step-flow-dur tabular-nums">{durationLabel}</span>
                      )}
                    </div>
                    <div className="step-flow-summary" title={summary}>
                      {summary}
                    </div>
                  </div>
                </button>
              </div>
            )
          })}
        </div>
      </nav>
    </div>
  )
}
