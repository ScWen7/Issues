import { useEffect, useMemo, useRef, useState } from 'react'
import {
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Flag,
  Layers,
  RotateCcw,
  ShieldCheck,
} from 'lucide-react'
import type { PlanNodeProgress, StageSOP } from '../types'
import {
  getPlanNodeStatusLabel,
  isStepWaitingForRerun,
  resolvePlanNodeSopName,
} from '../utils'

interface PlanNodeTrackProps {
  planNodes: PlanNodeProgress[]
  selectedKey: string
  userPinnedSelection?: boolean
  implementTemplates?: StageSOP[]
  canRetry: boolean
  retryingNodeKey: string
  isRunRunning?: boolean
  variant?: 'card' | 'band'
  collapsed?: boolean
  onToggleCollapsed?: () => void
  onSelect: (nodeKey: string) => void
  onRetry?: (nodeKey: string) => void
}

export function summarizePlanNodes(planNodes: PlanNodeProgress[]): {
  total: number
  done: number
  waveCount: number
} {
  const topNodes = planNodes.filter((pn) => !pn.parentNodeKey)
  const finalGateCount = topNodes.some((pn) => pn.isFinalGate) ? 1 : 0
  const regularNodes = topNodes.filter((pn) => !pn.isFinalGate)
  const batchCount = new Set(regularNodes.map((pn) => pn.batchIndex)).size
  const done = topNodes.filter((pn) => pn.status === 'succeeded' || pn.status === 'skipped').length
  return {
    total: topNodes.length,
    done,
    waveCount: batchCount + finalGateCount,
  }
}

function stepSegmentTone(status: string, stale?: boolean): string {
  if (stale) return 'stale'
  if (status === 'running') return 'running'
  if (status === 'waiting_human') return 'waiting'
  if (status === 'succeeded') return 'done'
  if (status === 'failed' || status === 'blocked') return 'failed'
  return 'pending'
}

export function PlanNodeTrack({
  planNodes,
  selectedKey,
  userPinnedSelection = false,
  implementTemplates,
  canRetry,
  retryingNodeKey,
  isRunRunning = false,
  variant = 'card',
  collapsed,
  onToggleCollapsed,
  onSelect,
  onRetry,
}: PlanNodeTrackProps) {
  const [internalCollapsed, setInternalCollapsed] = useState(false)
  const isCollapsed = collapsed ?? internalCollapsed
  const toggleCollapsed = onToggleCollapsed ?? (() => setInternalCollapsed((v) => !v))
  const isBand = variant === 'band'
  const [hoveredNodeKey, setHoveredNodeKey] = useState('')
  const cardRefs = useRef<Record<string, HTMLDivElement | null>>({})
  const prevRunningKeysRef = useRef<Set<string>>(new Set())

  const topNodes = useMemo(
    () => planNodes.filter((pn) => !pn.parentNodeKey),
    [planNodes],
  )
  const finalGateNodes = useMemo(
    () => topNodes.filter((pn) => pn.isFinalGate),
    [topNodes],
  )
  const regularNodes = useMemo(
    () => topNodes.filter((pn) => !pn.isFinalGate),
    [topNodes],
  )
  const batchNums = useMemo(
    () => Array.from(new Set(regularNodes.map((pn) => pn.batchIndex))).sort((a, b) => a - b),
    [regularNodes],
  )

  const { titleByKey, nodeByKey } = useMemo(() => {
    const titles = new Map<string, string>()
    const nodes = new Map<string, PlanNodeProgress>()
    for (const pn of planNodes) {
      titles.set(pn.nodeKey, pn.title || pn.itemKey || pn.nodeKey)
      nodes.set(pn.nodeKey, pn)
    }
    return { titleByKey: titles, nodeByKey: nodes }
  }, [planNodes])

  const childrenByParent = useMemo(() => {
    const map = new Map<string, PlanNodeProgress[]>()
    for (const pn of planNodes) {
      if (!pn.parentNodeKey) continue
      const list = map.get(pn.parentNodeKey) ?? []
      list.push(pn)
      map.set(pn.parentNodeKey, list)
    }
    return map
  }, [planNodes])

  const activeNode = useMemo(
    () => planNodes.find((pn) => pn.nodeKey === selectedKey),
    [planNodes, selectedKey],
  )
  const activeParentKey = activeNode?.isForEachParent
    ? activeNode.nodeKey
    : activeNode?.parentNodeKey
  const activeChildren = activeParentKey ? childrenByParent.get(activeParentKey) ?? [] : []

  const hoveredNeedsSet = useMemo(() => {
    if (!hoveredNodeKey) return new Set<string>()
    const hov = topNodes.find((pn) => pn.nodeKey === hoveredNodeKey)
    return new Set(hov?.needs ?? [])
  }, [hoveredNodeKey, topNodes])

  // Auto-scroll newly started running package into view unless user manually pinned a card.
  useEffect(() => {
    const nowRunning = new Set(
      topNodes.filter((pn) => pn.status === 'running').map((pn) => pn.nodeKey),
    )
    let newlyStartedKey: string | undefined
    for (const k of nowRunning) {
      if (!prevRunningKeysRef.current.has(k)) {
        newlyStartedKey = k
        break
      }
    }
    prevRunningKeysRef.current = nowRunning

    if (newlyStartedKey && !userPinnedSelection && !isCollapsed) {
      const el = cardRefs.current[newlyStartedKey]
      el?.scrollIntoView({ behavior: 'smooth', inline: 'nearest', block: 'nearest' })
    }
  }, [topNodes, userPinnedSelection, isCollapsed])

  const doneCount = useMemo(
    () => topNodes.filter((pn) => pn.status === 'succeeded' || pn.status === 'skipped').length,
    [topNodes],
  )
  const waveCount = batchNums.length + (finalGateNodes.length > 0 ? 1 : 0)

  const densityClass =
    regularNodes.length <= 3
      ? 'density-fill'
      : regularNodes.length <= 6
        ? 'density-scroll'
        : 'density-compact'

  function renderCard(pn: PlanNodeProgress) {
    const isChildSelected = Boolean(activeNode?.parentNodeKey && activeNode.parentNodeKey === pn.nodeKey)
    const selected = selectedKey === pn.nodeKey || isChildSelected
    const statusMeta = getPlanNodeStatusLabel(pn.status)
    const isRunning = pn.status === 'running'
    const isCheckpoint = pn.kind === 'checkpoint'
    const isWaitingHuman = pn.status === 'waiting_human'
    const isFailed = pn.status === 'failed' || pn.status === 'loop_exhausted'
    const isUpstreamDep = hoveredNeedsSet.has(pn.nodeKey)

    const children = pn.isForEachParent ? childrenByParent.get(pn.nodeKey) ?? [] : []
    const childDone = children.filter((c) => c.status === 'succeeded' || c.status === 'skipped').length
    const steps = pn.steps ?? []
    const stepDone = steps.filter((st) => !st.stale && st.status === 'succeeded').length
    const hasWaitingUpstreamPackage = Boolean(
      pn.needs?.some((depKey) => {
        const dep = nodeByKey.get(depKey)
        return dep && dep.status !== 'succeeded' && dep.status !== 'skipped'
      }),
    )

    const sopLabel =
      pn.kind === 'sub_sop' ? resolvePlanNodeSopName(pn, implementTemplates) : undefined

    const needsText =
      pn.needs && pn.needs.length > 0
        ? `依赖前置：${pn.needs.map((k) => titleByKey.get(k) || k).join('、')}`
        : undefined
    const cardTooltip = [pn.title || pn.nodeKey, sopLabel, needsText].filter(Boolean).join(' · ')

    const showRetryBtn = Boolean(
      canRetry &&
        onRetry &&
        !pn.parentNodeKey &&
        pn.kind === 'sub_sop',
    )

    const metaParts: string[] = []
    if (pn.repoKey) metaParts.push(pn.repoKey)
    if (sopLabel) metaParts.push(sopLabel)
    if ((pn.maxIterations ?? 0) > 0) metaParts.push(`第 ${pn.passCount}/${pn.maxIterations} 轮`)

    return (
      <div
        key={pn.nodeKey}
        ref={(el) => {
          cardRefs.current[pn.nodeKey] = el
        }}
        className={[
          'pkg-card',
          selected ? 'selected' : '',
          `status-${pn.status}`,
          isCheckpoint ? 'is-checkpoint' : '',
          pn.isFinalGate ? 'is-final-gate' : '',
          pn.isForEachParent ? 'is-foreach' : '',
          isWaitingHuman ? 'is-waiting-human' : '',
          isUpstreamDep ? 'is-upstream-dep' : '',
        ]
          .filter(Boolean)
          .join(' ')}
        onMouseEnter={() => setHoveredNodeKey(pn.nodeKey)}
        onMouseLeave={() => setHoveredNodeKey('')}
      >
        <button
          type="button"
          className="pkg-card-hit"
          aria-pressed={selected}
          title={cardTooltip}
          onClick={() => onSelect(pn.nodeKey)}
        />

        <div className="pkg-card-inner" aria-hidden="true">
          {isBand ? (
            <>
              <div className="pkg-card-top">
                <span
                  className={`status-dot inline ${statusMeta.tone} ${isRunning ? 'status-halo' : ''}`}
                />
                <span className="pkg-card-title">{pn.title || pn.nodeKey}</span>
                <div className="pkg-card-metrics">
                  {isCheckpoint ? (
                    <span className="pkg-kind-chip">
                      <Flag size={10} />
                      <span>卡点</span>
                    </span>
                  ) : pn.isFinalGate ? (
                    <span className="pkg-kind-chip">
                      <ShieldCheck size={10} />
                      <span>门禁</span>
                    </span>
                  ) : pn.isForEachParent ? (
                    <span className="pkg-step-count tabular-nums">
                      <Layers size={10} />
                      <span>
                        {childDone}/{children.length}
                      </span>
                    </span>
                  ) : steps.length > 0 ? (
                    <span className="pkg-step-count tabular-nums">
                      {stepDone}/{steps.length}
                    </span>
                  ) : null}
                </div>
              </div>

              <div
                className={`pkg-card-meta ${
                  isWaitingHuman ? 'tone-warning' : isFailed ? 'tone-danger' : ''
                }`}
              >
                {isWaitingHuman
                  ? `待确认${pn.checkpoint?.prompt ? ` · ${pn.checkpoint.prompt}` : ''}`
                  : isFailed
                    ? `${statusMeta.label}${pn.errorMessage ? ` · ${pn.errorMessage}` : ''}`
                    : metaParts.length > 0
                      ? metaParts.join(' · ')
                      : '\u00A0'}
              </div>
            </>
          ) : (
            <>
              <div className="pkg-card-top">
                <span className={`pill pkg-status-pill ${statusMeta.tone}`}>
                  {isRunning && <span className="status-halo pkg-halo-dot" />}
                  <span>{statusMeta.label}</span>
                </span>

                <div className="pkg-card-metrics">
                  {isCheckpoint ? (
                    <span className="pkg-kind-chip">
                      <Flag size={10} />
                      <span>人工卡点</span>
                    </span>
                  ) : pn.isFinalGate ? (
                    <span className="pkg-kind-chip">
                      <ShieldCheck size={10} />
                      <span>最终门禁</span>
                    </span>
                  ) : pn.isForEachParent ? (
                    <span className="pkg-step-count tabular-nums">
                      <Layers size={10} />
                      <span>
                        {childDone}/{children.length}
                      </span>
                    </span>
                  ) : steps.length > 0 ? (
                    <span className="pkg-step-count tabular-nums">
                      {stepDone}/{steps.length}
                    </span>
                  ) : null}
                </div>
              </div>

              <div className="pkg-card-title">{pn.title || pn.nodeKey}</div>

              {metaParts.length > 0 ? (
                <div className="pkg-card-meta">{metaParts.join(' · ')}</div>
              ) : isCheckpoint && pn.checkpoint?.prompt ? (
                <div className="pkg-card-meta">{pn.checkpoint.prompt}</div>
              ) : (
                <div className="pkg-card-meta">&nbsp;</div>
              )}
            </>
          )}

          {pn.isForEachParent && children.length > 0 ? (
            <div className="pkg-seg-bar">
              {children.map((ch) => (
                <span
                  key={ch.nodeKey}
                  className={`pkg-seg ${stepSegmentTone(ch.status)}`}
                />
              ))}
            </div>
          ) : !isCheckpoint && steps.length > 0 ? (
            <div className="pkg-seg-bar">
              {steps.map((st, stIdx) => {
                const waitingRerun = isStepWaitingForRerun(steps, stIdx, {
                  isRunRunning,
                  parentStatus: pn.status,
                  hasWaitingUpstreamPackage,
                })
                return (
                  <span
                    key={st.key}
                    className={`pkg-seg ${stepSegmentTone(
                      waitingRerun ? 'pending' : st.status,
                      st.stale && !waitingRerun,
                    )}`}
                  />
                )
              })}
            </div>
          ) : null}
        </div>

        {showRetryBtn && (
          <button
            type="button"
            className={`btn ghost xs pkg-card-retry ${isFailed ? 'always-visible' : ''}`}
            disabled={retryingNodeKey === pn.nodeKey}
            title="保留无关工作包，仅局部重跑此工作包及其下游"
            onClick={(e) => {
              e.stopPropagation()
              onRetry?.(pn.nodeKey)
            }}
          >
            <RotateCcw size={10} />
            <span>{retryingNodeKey === pn.nodeKey ? '…' : '重跑'}</span>
          </button>
        )}
      </div>
    )
  }

  return (
    <section
      className={isBand ? 'pkg-track-shell is-band' : 'surface-card pkg-track-shell'}
      aria-label="工作包执行轨道"
    >
      {!isBand && (
        <div className="pkg-track-head">
          <div className="pkg-track-head-left">
            <span className="pkg-track-title">工作包执行轨道</span>
            <span className="pkg-track-summary tabular-nums">
              {topNodes.length} 个工作包 · {waveCount} 波次
            </span>
          </div>

          <div className="pkg-track-head-right">
            <span className="pkg-track-done tabular-nums">
              已完成 {doneCount}/{topNodes.length}
            </span>
            <button
              type="button"
              className="btn ghost xs pkg-track-collapse-btn"
              aria-expanded={!isCollapsed}
              onClick={toggleCollapsed}
            >
              {isCollapsed ? <ChevronDown size={12} /> : <ChevronUp size={12} />}
              <span>{isCollapsed ? '展开' : '收起'}</span>
            </button>
          </div>
        </div>
      )}

      {isCollapsed ? (
        <div className="pkg-collapsed-strip">
          {topNodes.map((pn) => {
            const selected =
              selectedKey === pn.nodeKey ||
              Boolean(activeNode?.parentNodeKey && activeNode.parentNodeKey === pn.nodeKey)
            const st = getPlanNodeStatusLabel(pn.status)
            return (
              <button
                key={pn.nodeKey}
                type="button"
                className={`pkg-collapsed-dot-btn ${selected ? 'selected' : ''}`}
                title={`${pn.title || pn.nodeKey} · ${st.label}`}
                onClick={() => onSelect(pn.nodeKey)}
              >
                <span
                  className={`status-dot inline ${st.tone} ${pn.status === 'running' ? 'status-halo' : ''}`}
                />
                <span className="pkg-collapsed-name">{pn.title || pn.nodeKey}</span>
              </button>
            )
          })}
        </div>
      ) : (
        <div className={`pkg-track-scroll ${densityClass}`}>
          <div className="pkg-waves-row">
            {batchNums.map((bNum, idx) => {
              const batchNodes = regularNodes.filter((pn) => pn.batchIndex === bNum)
              const prevBatchNodes =
                idx > 0
                  ? regularNodes.filter((pn) => pn.batchIndex === batchNums[idx - 1])
                  : []
              const prevAllDone =
                prevBatchNodes.length > 0 &&
                prevBatchNodes.every((n) => n.status === 'succeeded' || n.status === 'skipped')
              const curAnyRunning = batchNodes.some((n) => n.status === 'running')
              const connTone =
                prevAllDone && curAnyRunning
                  ? 'is-active'
                  : prevAllDone
                    ? 'is-done'
                    : 'is-pending'

              const waveLabel =
                regularNodes.length >= 7
                  ? `W${bNum + 1}${batchNodes.length > 1 ? ` ×${batchNodes.length}` : ''}`
                  : batchNodes.length > 1
                    ? `第 ${bNum + 1} 波 · 并行 ×${batchNodes.length}`
                    : `第 ${bNum + 1} 波`
              const inlineTag = `W${bNum + 1}${batchNodes.length > 1 ? ` ∥${batchNodes.length}` : ''}`

              return (
                <div key={bNum} className="pkg-wave-item">
                  {idx > 0 && (
                    <div className={`pkg-wave-conn ${connTone}`} aria-hidden="true">
                      <span className="pkg-wave-conn-line" />
                      <ChevronRight size={12} className="pkg-wave-conn-chev" />
                    </div>
                  )}

                  <div className="pkg-wave-group">
                    {isBand ? (
                      <span
                        className="pkg-wave-tag tabular-nums"
                        title={waveLabel}
                      >
                        {inlineTag}
                      </span>
                    ) : (
                      <div className="pkg-wave-label">{waveLabel}</div>
                    )}
                    <div className="pkg-wave-cards">{batchNodes.map(renderCard)}</div>
                  </div>
                </div>
              )
            })}

            {finalGateNodes.length > 0 && (
              <div className="pkg-final-gate-dock">
                {isBand ? (
                  <span className="pkg-wave-tag">终审</span>
                ) : (
                  <div className="pkg-wave-label">最终门禁</div>
                )}
                <div className="pkg-wave-cards">{finalGateNodes.map(renderCard)}</div>
              </div>
            )}
          </div>
        </div>
      )}

      {!isCollapsed && activeChildren.length > 0 && (
        <div className="pkg-foreach-tray" role="group" aria-label="子项列表">
          <span className="pkg-foreach-tray-label">
            子项明细 ({activeChildren.filter((c) => c.status === 'succeeded').length}/{activeChildren.length})
          </span>
          <div className="pkg-foreach-tray-items">
            {activeChildren.map((ch) => {
              const isChildSel = selectedKey === ch.nodeKey
              const st = getPlanNodeStatusLabel(ch.status)
              return (
                <button
                  key={ch.nodeKey}
                  type="button"
                  className={`pkg-foreach-chip ${isChildSel ? 'selected' : ''}`}
                  onClick={() => onSelect(ch.nodeKey)}
                >
                  <span
                    className={`status-dot inline ${st.tone} ${ch.status === 'running' ? 'status-halo' : ''}`}
                  />
                  <span>{ch.title || ch.itemKey || ch.nodeKey}</span>
                  <span className="pkg-foreach-chip-state">{st.label}</span>
                </button>
              )
            })}
          </div>
        </div>
      )}
    </section>
  )
}
