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

export interface PlanNodeTrackProps {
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

export type DagScaleTier = 'standard' | 'medium' | 'compact'
export type DagEdgeTone = 'pending' | 'active' | 'done'

export interface DagLayoutNode {
  node: PlanNodeProgress
  key: string
  colIdx: number
  rowIdx: number
  x: number
  y: number
  width: number
  height: number
}

export interface DagLayoutColumn {
  colIdx: number
  batchIndex: number | null
  isFinalGate: boolean
  label: string
  x: number
  width: number
  nodes: DagLayoutNode[]
}

export interface DagLayoutEdge {
  id: string
  fromKey: string
  toKey: string
  tone: DagEdgeTone
  path: string
  arrowPoints: string
}

export interface PlanDagLayout {
  tier: DagScaleTier
  nodeW: number
  nodeH: number
  rowGap: number
  colGap: number
  headerH: number
  canvasW: number
  canvasH: number
  maxRows: number
  hasParallel: boolean
  columns: DagLayoutColumn[]
  nodes: DagLayoutNode[]
  edges: DagLayoutEdge[]
  leafRegularKeys: string[]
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

function isPlanNodeDone(pn: PlanNodeProgress): boolean {
  return pn.status === 'succeeded' || pn.status === 'skipped'
}

export function computePlanDagLayout(topNodes: PlanNodeProgress[]): PlanDagLayout {
  const filteredTop = topNodes.filter((pn) => !pn.parentNodeKey)
  const finalGateNodes = filteredTop.filter((pn) => pn.isFinalGate)
  const regularNodes = filteredTop.filter((pn) => !pn.isFinalGate)
  const batchNums = Array.from(new Set(regularNodes.map((pn) => pn.batchIndex))).sort(
    (a, b) => a - b,
  )

  const tier: DagScaleTier =
    filteredTop.length <= 3 ? 'standard' : filteredTop.length <= 6 ? 'medium' : 'compact'
  const dims =
    tier === 'standard'
      ? { nodeW: 248, nodeH: 52, rowGap: 8, colGap: 44, headerH: 20 }
      : tier === 'medium'
        ? { nodeW: 208, nodeH: 48, rowGap: 6, colGap: 38, headerH: 18 }
        : { nodeW: 180, nodeH: 30, rowGap: 5, colGap: 32, headerH: 18 }

  const rowIndexByKey = new Map<string, number>()
  const rawColumns: {
    batchIndex: number | null
    isFinalGate: boolean
    label: string
    nodes: PlanNodeProgress[]
  }[] = []

  batchNums.forEach((bNum, colIdx) => {
    const bucket = regularNodes.filter((pn) => pn.batchIndex === bNum)
    const ordered =
      colIdx === 0
        ? bucket
        : bucket
            .map((pn, origIdx) => {
              const upstreamRows = (pn.needs ?? [])
                .map((depKey) => rowIndexByKey.get(depKey))
                .filter((r): r is number => r !== undefined)
              const score =
                upstreamRows.length > 0
                  ? upstreamRows.reduce((sum, r) => sum + r, 0) / upstreamRows.length
                  : origIdx
              return { pn, origIdx, score }
            })
            .sort((a, b) => a.score - b.score || a.origIdx - b.origIdx)
            .map((item) => item.pn)

    ordered.forEach((pn, rIdx) => rowIndexByKey.set(pn.nodeKey, rIdx))
    rawColumns.push({
      batchIndex: bNum,
      isFinalGate: false,
      label: `W${bNum + 1}${ordered.length > 1 ? ` ∥${ordered.length}` : ''}`,
      nodes: ordered,
    })
  })

  if (finalGateNodes.length > 0) {
    rawColumns.push({
      batchIndex: null,
      isFinalGate: true,
      label: '终审',
      nodes: finalGateNodes,
    })
  }

  const maxRows = Math.max(1, ...rawColumns.map((c) => c.nodes.length))
  const hasParallel = rawColumns.some((c) => c.nodes.length > 1)
  const padX = 4
  const padBottom = 10
  const maxColH = maxRows * dims.nodeH + Math.max(0, maxRows - 1) * dims.rowGap
  const canvasW =
    rawColumns.length > 0
      ? padX * 2 + rawColumns.length * dims.nodeW + Math.max(0, rawColumns.length - 1) * dims.colGap
      : 0
  const canvasH = rawColumns.length > 0 ? dims.headerH + maxColH + padBottom : 0

  const columns: DagLayoutColumn[] = []
  const layoutNodes: DagLayoutNode[] = []
  const nodeMap = new Map<string, DagLayoutNode>()

  rawColumns.forEach((col, colIdx) => {
    const x = padX + colIdx * (dims.nodeW + dims.colGap)
    const colH = col.nodes.length * dims.nodeH + Math.max(0, col.nodes.length - 1) * dims.rowGap
    const yStart = dims.headerH + Math.floor((maxColH - colH) / 2)
    const positioned: DagLayoutNode[] = col.nodes.map((pn, rowIdx) => {
      const item: DagLayoutNode = {
        node: pn,
        key: pn.nodeKey,
        colIdx,
        rowIdx,
        x,
        y: yStart + rowIdx * (dims.nodeH + dims.rowGap),
        width: dims.nodeW,
        height: dims.nodeH,
      }
      layoutNodes.push(item)
      nodeMap.set(item.key, item)
      return item
    })
    columns.push({
      colIdx,
      batchIndex: col.batchIndex,
      isFinalGate: col.isFinalGate,
      label: col.label,
      x,
      width: dims.nodeW,
      nodes: positioned,
    })
  })

  const edgeTone = (from: PlanNodeProgress, to: PlanNodeProgress): DagEdgeTone => {
    if (isPlanNodeDone(from) && to.status === 'running') return 'active'
    if (
      isPlanNodeDone(from) &&
      (isPlanNodeDone(to) ||
        to.status === 'failed' ||
        to.status === 'waiting_human' ||
        to.status === 'loop_exhausted')
    ) {
      return 'done'
    }
    return 'pending'
  }

  const buildEdgeGeo = (from: DagLayoutNode, to: DagLayoutNode) => {
    const x1 = from.x + from.width
    const y1 = from.y + from.height / 2
    const tipX = to.x
    const y2 = to.y + to.height / 2
    const x2 = tipX - 5
    const arrowPoints = `${tipX},${y2} ${tipX - 6},${y2 - 3.2} ${tipX - 6},${y2 + 3.2}`
    const colSpan = to.colIdx - from.colIdx
    if (colSpan > 1) {
      const yMid = (y1 + y2) / 2
      const mag = from.height * 0.55
      const offset = yMid - mag >= dims.headerH + 2 ? -mag : mag
      const cx1 = x1 + (x2 - x1) * 0.35
      const cy1 = y1 + offset
      const cx2 = x1 + (x2 - x1) * 0.65
      const cy2 = y2 + offset
      return {
        path: `M ${x1} ${y1} C ${cx1} ${cy1}, ${cx2} ${cy2}, ${x2} ${y2}`,
        arrowPoints,
      }
    }
    const dx = x2 - x1
    const c1x = x1 + dx * 0.5
    const c2x = x2 - dx * 0.5
    return {
      path: `M ${x1} ${y1} C ${c1x} ${y1}, ${c2x} ${y2}, ${x2} ${y2}`,
      arrowPoints,
    }
  }

  const referencedAsDep = new Set<string>()
  const edges: DagLayoutEdge[] = []

  for (const to of layoutNodes) {
    if (to.node.isFinalGate) continue
    for (const depKey of to.node.needs ?? []) {
      const from = nodeMap.get(depKey)
      if (!from) continue
      referencedAsDep.add(depKey)
      const geo = buildEdgeGeo(from, to)
      edges.push({
        id: `${depKey}->${to.key}`,
        fromKey: depKey,
        toKey: to.key,
        tone: edgeTone(from.node, to.node),
        path: geo.path,
        arrowPoints: geo.arrowPoints,
      })
    }
  }

  const leafRegularNodes = layoutNodes.filter(
    (n) => !n.node.isFinalGate && !referencedAsDep.has(n.key),
  )
  const leafRegularKeys = leafRegularNodes.map((n) => n.key)

  for (const fg of layoutNodes) {
    if (!fg.node.isFinalGate) continue
    for (const leaf of leafRegularNodes) {
      const geo = buildEdgeGeo(leaf, fg)
      edges.push({
        id: `${leaf.key}->${fg.key}`,
        fromKey: leaf.key,
        toKey: fg.key,
        tone: edgeTone(leaf.node, fg.node),
        path: geo.path,
        arrowPoints: geo.arrowPoints,
      })
    }
  }

  return {
    tier,
    nodeW: dims.nodeW,
    nodeH: dims.nodeH,
    rowGap: dims.rowGap,
    colGap: dims.colGap,
    headerH: dims.headerH,
    canvasW,
    canvasH,
    maxRows,
    hasParallel,
    columns,
    nodes: layoutNodes,
    edges,
    leafRegularKeys,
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
  const layout = useMemo(() => computePlanDagLayout(topNodes), [topNodes])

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
  const effectiveSelectedKey = activeNode?.parentNodeKey || selectedKey
  const focusKey = hoveredNodeKey || effectiveSelectedKey

  const { connectedNodeSet, highlightedEdgeIds, hasPartialHighlight } = useMemo(() => {
    if (!focusKey) {
      return {
        connectedNodeSet: new Set<string>(),
        highlightedEdgeIds: new Set<string>(),
        hasPartialHighlight: false,
      }
    }
    const outgoing = new Map<string, string[]>()
    const incoming = new Map<string, string[]>()
    for (const edge of layout.edges) {
      const outList = outgoing.get(edge.fromKey) ?? []
      outList.push(edge.toKey)
      outgoing.set(edge.fromKey, outList)
      const inList = incoming.get(edge.toKey) ?? []
      inList.push(edge.fromKey)
      incoming.set(edge.toKey, inList)
    }

    const upstream = new Set<string>()
    const upQueue = [focusKey]
    while (upQueue.length > 0) {
      const cur = upQueue.shift()!
      for (const prev of incoming.get(cur) ?? []) {
        if (!upstream.has(prev)) {
          upstream.add(prev)
          upQueue.push(prev)
        }
      }
    }

    const downstream = new Set<string>()
    const downQueue = [focusKey]
    while (downQueue.length > 0) {
      const cur = downQueue.shift()!
      for (const next of outgoing.get(cur) ?? []) {
        if (!downstream.has(next)) {
          downstream.add(next)
          downQueue.push(next)
        }
      }
    }

    const connected = new Set<string>([focusKey, ...upstream, ...downstream])
    const edgeIds = new Set<string>()
    for (const edge of layout.edges) {
      const onUpstreamChain =
        (upstream.has(edge.fromKey) || edge.fromKey === focusKey) &&
        (upstream.has(edge.toKey) || edge.toKey === focusKey) &&
        edge.fromKey !== focusKey
      const onDownstreamChain =
        (downstream.has(edge.fromKey) || edge.fromKey === focusKey) &&
        (downstream.has(edge.toKey) || edge.toKey === focusKey) &&
        edge.toKey !== focusKey
      if (onUpstreamChain || onDownstreamChain) {
        edgeIds.add(edge.id)
      }
    }

    return {
      connectedNodeSet: connected,
      highlightedEdgeIds: edgeIds,
      hasPartialHighlight: connected.size > 0 && connected.size < topNodes.length,
    }
  }, [focusKey, layout.edges, topNodes.length])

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
    () => topNodes.filter((pn) => isPlanNodeDone(pn)).length,
    [topNodes],
  )

  const runningNames = useMemo(
    () => topNodes.filter((pn) => pn.status === 'running').map((pn) => pn.title || pn.nodeKey),
    [topNodes],
  )
  const attentionNames = useMemo(
    () =>
      topNodes
        .filter(
          (pn) =>
            pn.status === 'failed' ||
            pn.status === 'loop_exhausted' ||
            pn.status === 'waiting_human',
        )
        .map((pn) => pn.title || pn.nodeKey),
    [topNodes],
  )

  function renderDagNode(item: DagLayoutNode) {
    const pn = item.node
    const selected = effectiveSelectedKey === pn.nodeKey
    const statusMeta = getPlanNodeStatusLabel(pn.status)
    const isRunning = pn.status === 'running'
    const isCheckpoint = pn.kind === 'checkpoint'
    const isWaitingHuman = pn.status === 'waiting_human'
    const isFailed = pn.status === 'failed' || pn.status === 'loop_exhausted'
    const isDimmed = hasPartialHighlight && !connectedNodeSet.has(pn.nodeKey)

    const children = pn.isForEachParent ? childrenByParent.get(pn.nodeKey) ?? [] : []
    const childDone = children.filter((c) => isPlanNodeDone(c)).length
    const steps = pn.steps ?? []
    const stepDone = steps.filter((st) => !st.stale && st.status === 'succeeded').length
    const hasWaitingUpstreamPackage = Boolean(
      pn.needs?.some((depKey) => {
        const dep = nodeByKey.get(depKey)
        return dep && !isPlanNodeDone(dep)
      }),
    )

    const sopLabel =
      pn.kind === 'sub_sop' ? resolvePlanNodeSopName(pn, implementTemplates) : undefined
    const needsText =
      pn.needs && pn.needs.length > 0
        ? `依赖前置：${pn.needs.map((k) => titleByKey.get(k) || k).join('、')}`
        : undefined
    const cardTooltip = [pn.title || pn.nodeKey, pn.repoKey, sopLabel, needsText]
      .filter(Boolean)
      .join(' · ')

    const showRetryBtn = Boolean(canRetry && onRetry && !pn.parentNodeKey && pn.kind === 'sub_sop')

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
        style={{
          left: item.x,
          top: item.y,
          width: item.width,
          height: item.height,
        }}
        className={[
          'pkg-dag-node',
          `tier-${layout.tier}`,
          selected ? 'selected' : '',
          `status-${pn.status}`,
          isCheckpoint ? 'is-checkpoint' : '',
          pn.isFinalGate ? 'is-final-gate' : '',
          pn.isForEachParent ? 'is-foreach' : '',
          isWaitingHuman ? 'is-waiting-human' : '',
          isDimmed ? 'is-dimmed' : '',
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

        <div className="pkg-dag-node-inner" aria-hidden="true">
          <div className="pkg-dag-node-top">
            <span
              className={`status-dot inline ${statusMeta.tone} ${isRunning ? 'status-halo' : ''}`}
            />
            <span className="pkg-dag-node-title">{pn.title || pn.nodeKey}</span>
            <div className="pkg-card-metrics">
              {isCheckpoint ? (
                <span className="pkg-kind-chip">
                  <Flag size={10} />
                  {layout.tier !== 'compact' && <span>卡点</span>}
                </span>
              ) : pn.isFinalGate ? (
                <span className="pkg-kind-chip">
                  <ShieldCheck size={10} />
                  {layout.tier !== 'compact' && <span>门禁</span>}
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

          {layout.tier !== 'compact' && (
            <>
              <div
                className={`pkg-dag-node-meta ${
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

              {pn.isForEachParent && children.length > 0 ? (
                <div className="pkg-seg-bar">
                  {children.map((ch) => (
                    <span key={ch.nodeKey} className={`pkg-seg ${stepSegmentTone(ch.status)}`} />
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
            </>
          )}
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
      className={isBand ? 'pkg-dag-shell is-band' : 'surface-card pkg-dag-shell'}
      aria-label="工作包执行拓扑"
    >
      {isCollapsed ? (
        <div className="pkg-dag-collapsed-bar">
          <div className="pkg-mini-dag" aria-label="工作包串并行缩略图">
            {layout.columns.map((col, idx) => (
              <div key={col.colIdx} className="pkg-mini-col-wrap">
                {idx > 0 && <ChevronRight size={11} className="pkg-mini-sep" aria-hidden="true" />}
                <div className="pkg-mini-col" title={col.label}>
                  {col.nodes.map((item) => {
                    const pn = item.node
                    const st = getPlanNodeStatusLabel(pn.status)
                    const isSel = effectiveSelectedKey === pn.nodeKey
                    const isDiamond = Boolean(pn.isFinalGate || pn.kind === 'checkpoint')
                    return (
                      <button
                        key={pn.nodeKey}
                        type="button"
                        className={[
                          'pkg-mini-dot',
                          `tone-${st.tone}`,
                          isSel ? 'selected' : '',
                          isDiamond ? 'is-diamond' : '',
                          pn.status === 'running' ? 'is-running' : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        title={`${pn.title || pn.nodeKey} · ${st.label}`}
                        aria-label={`选择工作包 ${pn.title || pn.nodeKey}（${st.label}）`}
                        aria-pressed={isSel}
                        onClick={() => onSelect(pn.nodeKey)}
                      />
                    )
                  })}
                </div>
              </div>
            ))}
          </div>

          <div className="pkg-dag-collapsed-summary tabular-nums">
            <span>
              已完成 {doneCount}/{topNodes.length}
            </span>
            {runningNames.length > 0 ? (
              <span className="pkg-dag-collapsed-live"> · 进行中：{runningNames.join('、')}</span>
            ) : attentionNames.length > 0 ? (
              <span className="pkg-dag-collapsed-warn"> · 需处理：{attentionNames.join('、')}</span>
            ) : null}
          </div>

          <button
            type="button"
            className="btn ghost xs pkg-track-collapse-btn"
            aria-expanded={false}
            onClick={toggleCollapsed}
          >
            <ChevronDown size={12} />
            <span>展开拓扑</span>
          </button>
        </div>
      ) : (
        <>
          <button
            type="button"
            className="btn ghost xs pkg-track-collapse-btn pkg-dag-collapse-float"
            aria-expanded={true}
            title="收起执行拓扑"
            onClick={toggleCollapsed}
          >
            <ChevronUp size={12} />
            <span>收起</span>
          </button>

          <div className={`pkg-dag-viewport ${layout.tier === 'compact' ? 'is-compact' : ''}`}>
            <div
              className="pkg-dag-stage"
              style={{ width: layout.canvasW, height: layout.canvasH }}
            >
              <svg
                className="pkg-dag-svg"
                width={layout.canvasW}
                height={layout.canvasH}
                viewBox={`0 0 ${layout.canvasW} ${layout.canvasH}`}
                aria-hidden="true"
              >
                {layout.edges.map((edge) => {
                  const isHighlighted =
                    (hasPartialHighlight || Boolean(hoveredNodeKey)) &&
                    highlightedEdgeIds.has(edge.id)
                  const isDimmed = hasPartialHighlight && !highlightedEdgeIds.has(edge.id)
                  const cls = [
                    'pkg-dag-edge',
                    `is-${edge.tone}`,
                    isHighlighted ? 'is-highlighted' : '',
                    isDimmed ? 'is-dimmed' : '',
                  ]
                    .filter(Boolean)
                    .join(' ')
                  return (
                    <g key={edge.id} className={cls}>
                      <path className="pkg-dag-edge-path" d={edge.path} />
                      <polygon className="pkg-dag-edge-arrow" points={edge.arrowPoints} />
                    </g>
                  )
                })}
              </svg>

              {layout.columns.map((col) => (
                <div
                  key={col.colIdx}
                  className="pkg-dag-col-head tabular-nums"
                  style={{ left: col.x, width: col.width, height: layout.headerH }}
                >
                  <span>{col.label}</span>
                </div>
              ))}

              {layout.nodes.map(renderDagNode)}
            </div>
          </div>
        </>
      )}

      {!isCollapsed && activeChildren.length > 0 && (
        <div className="pkg-foreach-tray" role="group" aria-label="子项列表">
          <span className="pkg-foreach-tray-label">
            子项明细 ({activeChildren.filter((c) => c.status === 'succeeded').length}/
            {activeChildren.length})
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
