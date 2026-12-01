import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  ChevronLeft,
  ChevronRight,
  Download,
  Info,
  RefreshCw,
  Search,
} from 'lucide-react'
import { api } from '../api'
import type {
  AnalyticsBreakdown,
  AnalyticsFailureGroup,
  AnalyticsResponse,
  Project,
} from '../types'
import { formatDuration, formatRelativeTime } from '../utils'
import { PopoverSelect } from './PopoverSelect'

type Grain = 'all' | 'day' | 'week' | 'month'
type TabKey = 'overview' | 'delivery'
type TrendMetric = 'tokens' | 'comp' | 'cost' | 'runs' | 'tasks' | 'rate'
type BreakdownDim = 'sop' | 'model' | 'node' | 'channel'
type DetailKey = 'runs' | 'workflows' | 'models' | 'nodes' | 'chat' | 'failures'

interface Props {
  project: Project | null
  onOpenTask: (taskId: string) => void
  onNotify: (message: string, isError?: boolean) => void
}

const COST_TICKS_PER_USD = 10_000_000_000
const COLORS = ['var(--stats-c1)', 'var(--stats-c2)', 'var(--stats-c3)', 'var(--stats-c4)', 'var(--stats-c5)', 'var(--stats-c6)']

function formatTokens(value?: number): string {
  const n = Number(value || 0)
  if (!n) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(n >= 10_000 ? 0 : 1)}K`
  return String(Math.round(n))
}

function formatCost(ticks?: number, known = true): string {
  if (!ticks || ticks <= 0) return known ? '$0' : '未知'
  const usd = ticks / COST_TICKS_PER_USD
  return `$${usd >= 1 ? usd.toFixed(2) : usd.toFixed(4)}`
}

function percent(value?: number, digits = 0): string {
  if (value == null || !Number.isFinite(value)) return '—'
  return `${value.toFixed(digits)}%`
}

function sum(values: number[]): number {
  return values.reduce((a, b) => a + b, 0)
}

function percentile(values: number[], pct: number): number {
  const list = values.filter((v) => v > 0).sort((a, b) => a - b)
  if (!list.length) return 0
  return list[Math.min(list.length - 1, Math.round((list.length - 1) * pct))]
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

function dayKey(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

function weekKey(date: Date): string {
  const d = new Date(Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()))
  const day = d.getUTCDay() || 7
  d.setUTCDate(d.getUTCDate() + 4 - day)
  const year = d.getUTCFullYear()
  const jan4 = new Date(Date.UTC(year, 0, 4))
  const week = 1 + Math.round((d.getTime() - jan4.getTime()) / 604800000)
  return `${year}-W${pad2(week)}`
}

function monthKey(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}`
}

function keyForDate(iso: string, grain: Exclude<Grain, 'all'>): string {
  const d = new Date(iso)
  if (grain === 'day') return dayKey(d)
  if (grain === 'week') return weekKey(d)
  return monthKey(d)
}

function defaultPeriodKey(grain: Exclude<Grain, 'all'>): string {
  return keyForDate(new Date().toISOString(), grain)
}

function mondayOfWeekKey(key: string): Date | null {
  const m = key.match(/^(\d{4})-W(\d{2})$/)
  if (!m) return null
  const year = Number(m[1])
  const week = Number(m[2])
  const jan4 = new Date(Date.UTC(year, 0, 4))
  const day = jan4.getUTCDay() || 7
  const monday = new Date(jan4)
  monday.setUTCDate(jan4.getUTCDate() - (day - 1) + (week - 1) * 7)
  return monday
}

function periodRange(key: string, grain: Grain): { from: Date; to: Date; label: string; short: string } | null {
  if (!key || grain === 'all') return null
  if (grain === 'month' && /^\d{4}-\d{2}$/.test(key)) {
    const y = Number(key.slice(0, 4))
    const m = Number(key.slice(5, 7))
    return {
      from: new Date(Date.UTC(y, m - 1, 1)),
      to: new Date(Date.UTC(y, m, 1)),
      label: `${y}年${m}月`,
      short: `${m}月`,
    }
  }
  if (grain === 'week') {
    const monday = mondayOfWeekKey(key)
    if (!monday) return null
    const to = new Date(monday)
    to.setUTCDate(monday.getUTCDate() + 7)
    const sunday = new Date(monday)
    sunday.setUTCDate(monday.getUTCDate() + 6)
    const fmt = (d: Date) => `${d.getUTCMonth() + 1}/${d.getUTCDate()}`
    return { from: monday, to, label: `${fmt(monday)}–${fmt(sunday)}`, short: `${fmt(monday)}–${fmt(sunday)}` }
  }
  if (grain === 'day' && /^\d{4}-\d{2}-\d{2}$/.test(key)) {
    const from = new Date(`${key}T00:00:00Z`)
    const to = new Date(from)
    to.setUTCDate(from.getUTCDate() + 1)
    return { from, to, label: key, short: `${Number(key.slice(5, 7))}/${Number(key.slice(8, 10))}` }
  }
  return null
}

function localDateForPeriodKey(key: string, grain: Exclude<Grain, 'all'>): Date | null {
  if (grain === 'day' && /^\d{4}-\d{2}-\d{2}$/.test(key)) {
    return new Date(Number(key.slice(0, 4)), Number(key.slice(5, 7)) - 1, Number(key.slice(8, 10)))
  }
  if (grain === 'month' && /^\d{4}-\d{2}$/.test(key)) {
    return new Date(Number(key.slice(0, 4)), Number(key.slice(5, 7)) - 1, 1)
  }
  if (grain === 'week') {
    const monday = mondayOfWeekKey(key)
    return monday ? new Date(monday.getUTCFullYear(), monday.getUTCMonth(), monday.getUTCDate()) : null
  }
  return null
}

function stepPeriod(key: string, grain: Exclude<Grain, 'all'>, delta: number): string {
  const d = localDateForPeriodKey(key, grain)
  if (!d) return key
  if (grain === 'month') d.setMonth(d.getMonth() + delta)
  else if (grain === 'week') d.setDate(d.getDate() + delta * 7)
  else d.setDate(d.getDate() + delta)
  return keyForDate(d.toISOString(), grain)
}

function runStatusLabel(status: string): string {
  return ({
    pending: '待开始',
    running: '运行中',
    waiting_human: '待人工',
    ready_for_accept: '待验收',
    completed: '已完成',
    failed: '失败',
    cancelled: '已取消',
  } as Record<string, string>)[status] || status || '—'
}

function fmtDur(ms?: number): string {
  return ms && ms > 0 ? formatDuration(ms) : '—'
}

function inGrainPeriod(iso: string, grain: Grain, key: string): boolean {
  if (grain === 'all' || !key) return true
  return keyForDate(iso, grain) === key
}

function taskStatusLabel(status: string): string {
  return ({
    draft: '草稿', clarifying: 'AI 澄清中', waiting_human: '待你拍板', planning: '规划中', implementing: '编码实现中',
    checking: '确定性检查', reviewing: 'AI 审查中', accept: '待人工验收', accepted: '已验收通过', rejected: '已退回', cancelled: '已取消',
  } as Record<string, string>)[status] || status || '—'
}

function mergeBreakdowns(a: AnalyticsBreakdown[], b: AnalyticsBreakdown[]): AnalyticsBreakdown[] {
  const bag = new Map<string, AnalyticsBreakdown>()
  for (const list of [a, b]) {
    for (const item of list) {
      const cur = bag.get(item.key) || { ...item, runs: 0, tasks: 0, succeeded: 0, failed: 0, tokens: 0, inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, costUsdTicks: 0, costUnknownRuns: 0, durationMs: 0 }
      cur.runs += item.runs
      cur.tasks += item.tasks
      cur.succeeded += item.succeeded
      cur.failed += item.failed
      cur.tokens += item.tokens
      cur.inputTokens += item.inputTokens
      cur.outputTokens += item.outputTokens
      cur.cacheReadTokens += item.cacheReadTokens
      cur.cacheWriteTokens += item.cacheWriteTokens
      cur.costUsdTicks += item.costUsdTicks
      cur.costUnknownRuns += item.costUnknownRuns
      cur.durationMs += item.durationMs
      bag.set(item.key, cur)
    }
  }
  return [...bag.values()].sort((x, y) => y.tokens - x.tokens)
}

function Segmented({ value, onChange, options, small }: {
  value: string
  onChange: (value: string) => void
  options: { value: string; label: string; disabled?: boolean; title?: string }[]
  small?: boolean
}) {
  return (
    <div className={`stats-seg ${small ? 'sm' : ''}`}>
      {options.map((opt) => (
        <button
          key={opt.value}
          type="button"
          disabled={opt.disabled}
          title={opt.title}
          className={value === opt.value ? 'active' : ''}
          onClick={() => onChange(opt.value)}
        >
          {opt.label}
        </button>
      ))}
    </div>
  )
}

function Meter({ value }: { value: number }) {
  return <div className="stats-meter"><i style={{ width: `${Math.max(0, Math.min(100, value))}%` }} /></div>
}

function Sparkline({ values }: { values: number[] }) {
  if (values.length < 2 || Math.max(...values) === Math.min(...values)) return <div className="stats-spark empty" />
  const w = 100
  const h = 24
  const min = Math.min(...values)
  const max = Math.max(...values)
  const d = values.map((v, i) => `${i ? 'L' : 'M'}${(i * w / (values.length - 1)).toFixed(1)},${(h - 2 - (h - 5) * (v - min) / ((max - min) || 1)).toFixed(1)}`).join(' ')
  return <svg className="stats-spark" viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none"><path d={d} /></svg>
}

function Kpi({ label, value, unit, foot, meter, spark, tip }: {
  label: string
  value: string
  unit?: string
  foot?: string
  meter?: number
  spark?: number[]
  tip?: ReactNode
}) {
  return (
    <div className={`stats-kpi ${tip ? 'has-tip' : ''}`} tabIndex={tip ? 0 : undefined}>
      <div className="stats-kpi-label">{label}</div>
      <div className="stats-kpi-value"><span className="num">{value}</span>{unit && <u>{unit}</u>}</div>
      {spark && <Sparkline values={spark} />}
      {meter != null && <Meter value={meter} />}
      {foot && <div className="stats-kpi-foot" title={foot}>{foot}</div>}
      {tip && <div className="stats-tip stats-kpi-tip">{tip}</div>}
    </div>
  )
}

function KpiGroup({ title, aside, children }: { title: ReactNode; aside?: ReactNode; children: ReactNode }) {
  return (
    <section className="stats-kg">
      <h4><span className="stats-kg-title">{title}</span>{aside && <span className="stats-kg-aside">{aside}</span>}</h4>
      <div className="stats-ks">{children}</div>
    </section>
  )
}

function trendValue(point: AnalyticsResponse['trend'][number], metric: TrendMetric): number {
  switch (metric) {
    case 'cost': return point.costUsdTicks / COST_TICKS_PER_USD
    case 'runs': return point.runs
    case 'tasks': return point.tasks
    case 'rate': {
      const done = point.succeeded + point.failed
      return done ? point.succeeded * 100 / done : 0
    }
    default: return point.tokens
  }
}

function formatTrendValue(value: number, metric: TrendMetric): string {
  if (metric === 'cost') return `$${value >= 1 ? value.toFixed(2) : value.toFixed(4)}`
  if (metric === 'rate') return percent(value)
  if (metric === 'runs' || metric === 'tasks') return String(Math.round(value))
  return formatTokens(value)
}

function TrendChart({ points, metric, selectedKey, onSelect }: {
  points: AnalyticsResponse['trend']
  metric: TrendMetric
  selectedKey: string
  onSelect: (key: string) => void
}) {
  const chartRef = useRef<SVGSVGElement>(null)
  const [w, setWidth] = useState(760)
  const h = 238
  const pad = { l: 44, r: 16, t: 21, b: 34 }
  const missingCost = metric === 'cost' && !points.some((p) => p.costUsdTicks > 0)
  const hasChart = points.length > 0 && !missingCost
  useEffect(() => {
    const chart = chartRef.current
    if (!chart) return
    const observer = new ResizeObserver(([entry]) => {
      const next = Math.round(entry.contentRect.width)
      if (next > 0) setWidth(next)
    })
    observer.observe(chart)
    return () => observer.disconnect()
  }, [hasChart])

  if (!points.length) return <div className="stats-chart-empty">暂无趋势数据</div>
  if (missingCost) return <div className="stats-chart-empty">CLI 未上报成本，无法绘制成本趋势</div>
  const iw = w - pad.l - pad.r
  const ih = h - pad.t - pad.b
  const x = (i: number) => points.length === 1 ? pad.l + iw / 2 : pad.l + i * iw / (points.length - 1)
  const barW = points.length === 1 ? 44 : Math.max(8, Math.min(34, iw / Math.max(points.length, 8) * 0.58))

  if (metric === 'comp') {
    const max = Math.max(1, ...points.map((p) => p.inputTokens + p.outputTokens + p.cacheReadTokens + p.cacheWriteTokens))
    return (
      <svg ref={chartRef} className="stats-chart" viewBox={`0 0 ${w} ${h}`} role="img" aria-label="Token 构成趋势">
        {[0, 0.5, 1].map((v) => <line key={v} x1={pad.l} x2={w - pad.r} y1={pad.t + ih * (1 - v)} y2={pad.t + ih * (1 - v)} className="grid" />)}
        {points.map((p, i) => {
          const parts = [p.inputTokens, p.outputTokens, p.cacheReadTokens, p.cacheWriteTokens]
          let y = pad.t + ih
          return (
            <g key={p.date} className={p.date === selectedKey ? 'selected' : ''} onClick={() => onSelect(p.date)}>
              <title>{`${p.date}\n输入 ${formatTokens(parts[0])} · 输出 ${formatTokens(parts[1])} · 缓存读 ${formatTokens(parts[2])} · 缓存写 ${formatTokens(parts[3])}`}</title>
              {parts.map((part, pi) => {
                const hh = ih * part / max
                y -= hh
                return <rect key={pi} x={x(i) - barW / 2} y={y} width={barW} height={Math.max(0, hh)} fill={COLORS[pi]} rx={pi === 0 ? 3 : 0} />
              })}
              {points.length === 1 && <text x={x(i)} y={Math.max(12, y - 6)} textAnchor="middle">{formatTokens(parts.reduce((total, part) => total + part, 0))}</text>}
              {(i % Math.ceil(points.length / 6) === 0 || i === points.length - 1) && <text x={x(i)} y={h - 10} textAnchor="middle">{p.date.replace(/^\d{4}-/, '')}</text>}
            </g>
          )
        })}
      </svg>
    )
  }

  const values = points.map((p) => trendValue(p, metric))
  const max = Math.max(1, ...values)
  const coords = values.map((v, i) => [x(i), pad.t + ih * (1 - v / max)] as const)
  const line = coords.map(([xx, yy], i) => `${i ? 'L' : 'M'}${xx.toFixed(1)},${yy.toFixed(1)}`).join(' ')
  const area = `${line} L${coords[coords.length - 1][0]},${pad.t + ih} L${coords[0][0]},${pad.t + ih} Z`
  return (
    <svg ref={chartRef} className="stats-chart" viewBox={`0 0 ${w} ${h}`} role="img" aria-label="统计趋势">
      {[0, 0.5, 1].map((v) => (
        <g key={v}>
          <line x1={pad.l} x2={w - pad.r} y1={pad.t + ih * (1 - v)} y2={pad.t + ih * (1 - v)} className="grid" />
          <text x={8} y={pad.t + ih * (1 - v) + 4} className="axis">{formatTrendValue(max * v, metric)}</text>
        </g>
      ))}
      {points.length > 1 && (
        <>
          <path d={area} className="area" />
          <path d={line} className="line" />
        </>
      )}
      {points.map((p, i) => (
        <g key={p.date} onClick={() => onSelect(p.date)} className={p.date === selectedKey ? 'selected' : ''}>
          <title>{`${p.date} · ${formatTrendValue(values[i], metric)}`}</title>
          {points.length === 1 ? (
            <>
              <rect
                x={coords[i][0] - 22}
                y={Math.min(coords[i][1], pad.t + ih - 2)}
                width={44}
                height={Math.max(2, pad.t + ih - coords[i][1])}
                rx={6}
                fill="var(--stats-c1)"
              />
              <text x={coords[i][0]} y={coords[i][1] - 6} textAnchor="middle">{formatTrendValue(values[i], metric)}</text>
            </>
          ) : (
            <circle cx={coords[i][0]} cy={coords[i][1]} r={p.date === selectedKey ? 4.5 : 3.2} />
          )}
          {(i % Math.ceil(points.length / 6) === 0 || i === points.length - 1) && <text x={coords[i][0]} y={h - 10} textAnchor="middle">{p.date.replace(/^\d{4}-/, '')}</text>}
        </g>
      ))}
    </svg>
  )
}

function Donut({ rows, metric }: { rows: AnalyticsBreakdown[]; metric: 'tokens' | 'cost' }) {
  const value = (r: AnalyticsBreakdown) => metric === 'cost' ? r.costUsdTicks / COST_TICKS_PER_USD : r.tokens
  const total = sum(rows.map(value))
  if (!rows.length || total <= 0) return <div className="stats-chart-empty">暂无用量</div>
  const C = 2 * Math.PI * 70
  let acc = 0
  return (
    <div className="stats-donut-wrap">
      <svg className="stats-donut" viewBox="0 0 180 180">
        <circle cx="90" cy="90" r="70" className="donut-base" />
        {rows.map((row, i) => {
          const len = C * value(row) / total
          const el = (
            <circle
              key={row.key}
              cx="90"
              cy="90"
              r="70"
              className="donut-seg"
              stroke={COLORS[Math.min(i, COLORS.length - 1)]}
              strokeDasharray={`${len} ${C - len}`}
              strokeDashoffset={-acc}
            >
              <title>{`${row.name} · ${metric === 'cost' ? formatCost(row.costUsdTicks, row.costUsdTicks > 0) : formatTokens(row.tokens)}`}</title>
            </circle>
          )
          acc += len
          return el
        })}
      </svg>
      <div className="stats-donut-center">
        <b>{metric === 'cost' ? formatCost(sum(rows.map((r) => r.costUsdTicks)), sum(rows.map((r) => r.costUsdTicks)) > 0) : formatTokens(sum(rows.map((r) => r.tokens)))}</b>
        <span>{metric === 'cost' ? '成本' : 'Token'}</span>
      </div>
    </div>
  )
}

function Table({ headers, rows, onRowClick }: { headers: string[]; rows: string[][]; onRowClick?: (index: number) => void }) {
  if (!rows.length) return <div className="stats-chart-empty tall">暂无匹配明细</div>
  return (
    <div className="stats-tw">
      <table className="stats-table">
        <thead><tr>{headers.map((h) => <th key={h}>{h}</th>)}</tr></thead>
        <tbody>
          {rows.map((row, i) => (
            <tr key={i} className={onRowClick ? 'clickable' : ''} onClick={() => onRowClick?.(i)}>
              {row.map((cell, j) => <td key={j}>{cell || '—'}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function csvEscape(v: string): string {
  return /[",\n]/.test(v) ? `"${v.replace(/"/g, '""')}"` : v
}

export function StatsView({ project, onOpenTask, onNotify }: Props) {
  const [tab, setTab] = useState<TabKey>('overview')
  const [grain, setGrainState] = useState<Grain>('all')
  const [periodKey, setPeriodKey] = useState('')
  const [data, setData] = useState<AnalyticsResponse | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [trendMetric, setTrendMetric] = useState<TrendMetric>('tokens')
  const [bdDim, setBdDim] = useState<BreakdownDim>('sop')
  const [bdMetric, setBdMetric] = useState<'tokens' | 'cost'>('tokens')
  const [heatMetric, setHeatMetric] = useState<'tokens' | 'runs'>('tokens')
  const [detailKey, setDetailKey] = useState<DetailKey>('runs')
  const [detailQuery, setDetailQuery] = useState('')
  const [deliveryFilter, setDeliveryFilter] = useState('all')

  const load = useCallback(async (showSpinner = true) => {
    if (!project?.id) {
      setData(null)
      return
    }
    if (showSpinner) setLoading(true)
    setError('')
    try {
      const resp = await api.getAnalytics(project.id, grain)
      setData(resp)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      if (showSpinner) setLoading(false)
    }
  }, [project?.id, grain])

  useEffect(() => {
    void load()
  }, [load])

  const trend = data?.trend ?? []
  const effectivePeriodKey = useMemo(() => {
    if (grain === 'all') return ''
    if (periodKey) return periodKey
    return trend[trend.length - 1]?.date || defaultPeriodKey(grain)
  }, [grain, periodKey, trend])
  const range = useMemo(() => periodRange(effectivePeriodKey, grain), [effectivePeriodKey, grain])

  const runs = useMemo(() => (data?.runTraces ?? []).filter((r) => inGrainPeriod(r.createdAt, grain, effectivePeriodKey)), [data, grain, effectivePeriodKey])
  const chatTraces = useMemo(() => (data?.chat.recent ?? []).filter((m) => inGrainPeriod(m.createdAt, grain, effectivePeriodKey)), [data, grain, effectivePeriodKey])
  const deliveryItems = useMemo(() => (data?.delivery.items ?? []).filter((it) => inGrainPeriod(it.createdAt, grain, effectivePeriodKey)), [data, grain, effectivePeriodKey])

  const totals = useMemo(() => {
    const acc = {
      tokens: 0, sopTokens: 0, chatTokens: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0,
      cost: 0, unknownCost: 0, completed: 0, failed: 0, cancelled: 0, active: 0, waiting: 0,
      duration: [] as number[], exec: [] as number[], reworked: 0,
    }
    const taskSet = new Set<string>()
    for (const r of runs) {
      acc.sopTokens += r.tokens
      acc.input += r.inputTokens
      acc.output += r.outputTokens
      acc.cacheRead += r.cacheReadTokens
      acc.cacheWrite += r.cacheWriteTokens
      acc.cost += r.costUsdTicks
      if (r.tokens > 0 && !r.costKnown) acc.unknownCost++
      taskSet.add(r.taskId)
      if (r.status === 'completed') acc.completed++
      if (r.status === 'failed') acc.failed++
      if (r.status === 'cancelled') acc.cancelled++
      if (['pending', 'running', 'waiting_human', 'ready_for_accept'].includes(r.status)) acc.active++
      if (['waiting_human', 'ready_for_accept'].includes(r.status)) acc.waiting++
      if (r.durationMs) acc.duration.push(r.durationMs)
      if (r.executionDurationMs) acc.exec.push(r.executionDurationMs)
      if (r.reworkCount > 0) acc.reworked++
    }
    for (const m of chatTraces) {
      acc.chatTokens += m.tokens
      acc.input += m.inputTokens
      acc.output += m.outputTokens
      acc.cacheRead += m.cacheReadTokens
      acc.cacheWrite += m.cacheWriteTokens
      acc.cost += m.costUsdTicks
    }
    acc.tokens = acc.sopTokens + acc.chatTokens
    return { ...acc, uniqueTasks: taskSet.size }
  }, [runs, chatTraces])

  const periodFailures = useMemo<AnalyticsFailureGroup[]>(() => {
    const groups = new Map<string, { code: string; nodes: Set<string>; count: number; latestAt: string }>()
    for (const run of runs) {
      if (!run.errorMessage) continue
      const code = run.errorMessage
      const cur = groups.get(code) || { code, nodes: new Set<string>(), count: 0, latestAt: '' }
      cur.count++
      if (run.errorNodeKey) cur.nodes.add(run.errorNodeKey)
      const at = run.completedAt || run.createdAt
      if (at > cur.latestAt) cur.latestAt = at
      groups.set(code, cur)
    }
    return [...groups.values()]
      .map((g) => ({ code: g.code, nodeKeys: [...g.nodes].sort(), count: g.count, latestAt: g.latestAt }))
      .sort((a, b) => b.count - a.count || b.latestAt.localeCompare(a.latestAt))
  }, [runs])

  const successRate = totals.completed + totals.failed ? totals.completed * 100 / (totals.completed + totals.failed) : 0
  const cacheHit = totals.input + totals.cacheRead ? totals.cacheRead * 100 / (totals.input + totals.cacheRead) : 0
  const p95 = percentile(totals.exec, 0.95)
  const avgExec = sum(totals.exec) / Math.max(1, totals.exec.length)

  const setGrain = (next: string) => {
    setGrainState(next as Grain)
    setPeriodKey('')
  }

  const selectTrendPeriod = (key: string) => {
    if (!key) return
    if (grain === 'all') {
      setGrainState('month')
      setPeriodKey(key)
    } else {
      setPeriodKey(key)
    }
  }

  const periodOptions = useMemo(() => trend.slice().reverse().map((p) => ({ value: p.date, label: periodRange(p.date, grain)?.label || p.date })), [trend, grain])

  const insights = useMemo(() => {
    const list: ReactNode[] = []
    if (!data) return list
    if (totals.active > 0) list.push(<><b>{totals.active}</b> 个运行仍在进行，其中 <b>{totals.waiting}</b> 个等待人工处理</>)
    const topWorkflow = data.workflows[0]
    if (topWorkflow && data.summary.sopTokens > 0) {
      list.push(<><b>{topWorkflow.name}</b> 消耗最多 SOP Token，占 <b>{Math.round(topWorkflow.tokens * 100 / data.summary.sopTokens)}%</b></>)
    }
    if (periodFailures[0]) list.push(<>最高频失败：<b>{periodFailures[0].code}</b>（{periodFailures[0].count} 次）</>)
    if (!list.length) list.push(<>当前项目还没有足够的执行样本，完成一次任务交付后这里会给出趋势判断</>)
    return list.slice(0, 3)
  }, [data, totals.active, totals.waiting, periodFailures])

  const mergedModels = useMemo(() => mergeBreakdowns(data?.models ?? [], data?.chat.models ?? []), [data])
  const breakdownRows = useMemo(() => {
    const source = bdDim === 'model' ? mergedModels : bdDim === 'node' ? (data?.nodes ?? []) : bdDim === 'channel' ? (data?.channels ?? []) : (data?.workflows ?? [])
    const val = (r: AnalyticsBreakdown) => bdMetric === 'cost' ? r.costUsdTicks : r.tokens
    const rows = source.filter((r) => val(r) > 0).sort((a, b) => val(b) - val(a))
    if (rows.length <= 6) return rows
    const rest = rows.slice(5)
    return [...rows.slice(0, 5), {
      ...rest[0], key: '__other', name: `其他 ${rest.length} 项`,
      runs: sum(rest.map((r) => r.runs)), tasks: sum(rest.map((r) => r.tasks)),
      succeeded: sum(rest.map((r) => r.succeeded)), failed: sum(rest.map((r) => r.failed)),
      tokens: sum(rest.map((r) => r.tokens)), costUsdTicks: sum(rest.map((r) => r.costUsdTicks)),
    }]
  }, [bdDim, bdMetric, data, mergedModels])

  const heat = useMemo(() => {
    const grid = Array.from({ length: 7 }, () => Array.from({ length: 24 }, () => ({ runs: 0, tokens: 0 })))
    for (const r of runs) {
      const d = new Date(r.createdAt)
      if (Number.isNaN(d.getTime())) continue
      const day = (d.getDay() + 6) % 7
      grid[day][d.getHours()].runs++
      grid[day][d.getHours()].tokens += r.tokens
    }
    const flat = grid.flatMap((row, day) => row.map((cell, hour) => ({ ...cell, day, hour })))
    const max = Math.max(1, ...flat.map((c) => heatMetric === 'runs' ? c.runs : c.tokens))
    const peak = flat.reduce((best, cur) => (heatMetric === 'runs' ? cur.runs : cur.tokens) > (heatMetric === 'runs' ? best.runs : best.tokens) ? cur : best, flat[0])
    return { grid, max, peak }
  }, [runs, heatMetric])

  const detail = useMemo(() => {
    const empty = { headers: [] as string[], rows: [] as string[][], taskIds: [] as (string | undefined)[] }
    if (!data) return empty
    if (detailKey === 'runs') {
      const rows = runs.map((r) => [
        r.taskTitle, r.workflowName, runStatusLabel(r.status), fmtDur(r.durationMs), formatTokens(r.tokens),
        formatCost(r.costUsdTicks, r.costKnown), `${r.toolCallsSucceeded}/${r.toolCallsSucceeded + r.toolCallsFailed}`, String(r.humanInterventions), r.errorMessage || '',
      ])
      return { headers: ['任务', 'SOP', '状态', '耗时', 'Tokens', '成本', '工具成功', '人工', '错误'], rows, taskIds: runs.map((r) => r.taskId) }
    }
    const breakdownTable = (list: AnalyticsBreakdown[], first: string) => ({
      headers: [first, '运行/消息', '任务/会话', '成功', '失败', 'Tokens', '成本', '耗时'],
      rows: list.map((r) => [r.name, String(r.runs), String(r.tasks), String(r.succeeded), String(r.failed), formatTokens(r.tokens), formatCost(r.costUsdTicks, r.costUsdTicks > 0), fmtDur(r.durationMs)]),
      taskIds: list.map(() => undefined as string | undefined),
    })
    if (detailKey === 'workflows') return breakdownTable(data.workflows, 'SOP')
    if (detailKey === 'models') return breakdownTable(mergedModels, '模型')
    if (detailKey === 'nodes') return breakdownTable(data.nodes, '节点')
    if (detailKey === 'chat') {
      const rows = chatTraces.map((m) => [
        m.sessionTitle, m.model || '未上报模型', new Date(m.createdAt).toLocaleString(), fmtDur(m.durationMs), formatTokens(m.tokens),
        formatCost(m.costUsdTicks, m.costKnown), m.status === 'completed' ? '已完成' : m.status, m.errorMessage || '',
      ])
      return { headers: ['会话', '模型', '时间', '耗时', 'Tokens', '成本', '状态', '错误'], rows, taskIds: chatTraces.map((m) => m.promotedTaskId || undefined) }
    }
    const rows = periodFailures.map((f) => [f.code, f.nodeKeys.join('、'), String(f.count), f.latestAt ? new Date(f.latestAt).toLocaleString() : '—'])
    return { headers: ['失败原因', '节点', '次数', '最近发生'], rows, taskIds: rows.map(() => undefined as string | undefined) }
  }, [data, detailKey, runs, chatTraces, mergedModels, periodFailures])

  const filteredDetailRows = useMemo(() => {
    const q = detailQuery.trim().toLowerCase()
    if (!q) return detail.rows.slice(0, 100)
    return detail.rows.filter((row) => row.join(' ').toLowerCase().includes(q)).slice(0, 100)
  }, [detail, detailQuery])

  const exportCsv = () => {
    const rows = [detail.headers, ...filteredDetailRows]
    const blob = new Blob(['\ufeff' + rows.map((r) => r.map(csvEscape).join(',')).join('\n')], { type: 'text/csv;charset=utf-8' })
    const a = document.createElement('a')
    a.href = URL.createObjectURL(blob)
    a.download = `AgentPlatform统计-${project?.name || '项目'}-${detailKey}-${dayKey(new Date())}.csv`
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
    onNotify('已导出当前明细 CSV')
  }

  const deliveryStages = useMemo(() => {
    const items = deliveryItems
    return [
      { key: 'all', name: '创建任务', value: items.length },
      { key: 'runs', name: '有执行', value: items.filter((i) => i.runCount > 0).length },
      { key: 'receipts', name: '生成回执', value: items.filter((i) => i.receiptCount > 0).length },
      { key: 'decisions', name: '有验收决策', value: items.filter((i) => i.decisionCount > 0).length },
      { key: 'accepted', name: '已验收', value: items.filter((i) => i.accepted).length },
    ]
  }, [deliveryItems])

  const deliveryVisible = useMemo(() => deliveryItems.filter((it) => {
    if (deliveryFilter === 'runs') return it.runCount > 0
    if (deliveryFilter === 'receipts') return it.receiptCount > 0
    if (deliveryFilter === 'decisions') return it.decisionCount > 0
    if (deliveryFilter === 'accepted') return it.accepted
    if (deliveryFilter === 'rejected') return it.lastDecisionOutcome === 'rejected' || it.status === 'rejected'
    return true
  }), [deliveryItems, deliveryFilter])

  if (!project) {
    return <div className="page-shell"><div className="page-body"><div className="empty-state"><h3>请先选择项目</h3><p>统计分析按当前项目统计 SOP 执行、对话助手与交付验收。</p></div></div></div>
  }

  const coverageText = data ? `用量覆盖：Run ${data.coverage.runsWithUsage}/${data.coverage.runsTotal} · 对话 ${data.coverage.chatMessagesWithUsage}/${Math.max(1, data.coverage.chatAssistantMessages)}` : ''

  return (
    <div className="page-shell stats-page">
      <header className="page-header">
        <div className="page-header-title">
          <h1>统计分析</h1>
          <span className="page-header-sub">
            {project.name} · 执行用量、效率与交付验收
          </span>
        </div>
        <div className="page-header-actions">
          <button type="button" className="btn secondary sm" onClick={() => void load()} disabled={loading}>
            <RefreshCw size={13} className={loading ? 'spin' : ''} />
            <span>刷新</span>
          </button>
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="统计分析分区">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'overview'}
            className={`underline-tab ${tab === 'overview' ? 'active' : ''}`}
            onClick={() => setTab('overview')}
          >
            <span>总览</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'delivery'}
            className={`underline-tab ${tab === 'delivery' ? 'active' : ''}`}
            onClick={() => setTab('delivery')}
          >
            <span>交付验收</span>
            {data?.delivery.totalTasks ? (
              <span className="seg-tab-count tabular-nums">{data.delivery.totalTasks}</span>
            ) : null}
          </button>
        </div>
      </div>

      <div className="page-body stats-body">
        <div className="stats-content">
          <div className="stats-fbar">
            <div className="stats-fbar-row">
              <Segmented
                value={grain}
                onChange={setGrain}
                options={[{ value: 'all', label: '全部' }, { value: 'day', label: '日' }, { value: 'week', label: '周' }, { value: 'month', label: '月' }]}
              />
              {grain !== 'all' && (
                <div className="stats-period-picker">
                  <button type="button" onClick={() => setPeriodKey(stepPeriod(effectivePeriodKey, grain, -1))}><ChevronLeft size={14} /></button>
                  <PopoverSelect size="sm" value={effectivePeriodKey} options={periodOptions} onChange={setPeriodKey} placeholder="选择周期" />
                  <button type="button" onClick={() => setPeriodKey(stepPeriod(effectivePeriodKey, grain, 1))}><ChevronRight size={14} /></button>
                </div>
              )}
              <span className="stats-sp" />
              <span className="stats-coverage">{coverageText}</span>
            </div>
            <div className="stats-scopeline">
              <span>统计范围</span>
              <span className="muted">项目「{project.name}」</span>
              {range && <span className="stats-chip">{range.label}<button type="button" onClick={() => setGrain('all')} title="回到全部">×</button></span>}
              <span className="stats-info" tabIndex={0}>
                <Info size={12} />口径说明
                <span className="stats-tip">仅统计当前项目的原生 SOP Run、节点尝试、对话助手消息与验收记录；不包含外部工作流、外部需求源、成员维度或 PR/MR 状态。Token 缺失时显示为 0 并在覆盖口径中标注；成本只有 CLI 上报时才展示，绝不把未知成本伪造为 $0。</span>
              </span>
            </div>
          </div>

          {error && <div className="stats-error">{error}<button type="button" className="btn sm" onClick={() => void load()}>重试</button></div>}
          {loading && !data && <div className="stats-chart-empty tall">正在加载统计数据…</div>}

          {data && tab === 'overview' && (
            <>
              <div className={`stats-insights cols-${insights.length}`}>
                {insights.map((text, i) => <div className="stats-ins" key={i}><p>{text}</p></div>)}
              </div>

              <div className="stats-kgroups">
                <KpiGroup title="SOP 产出与质量" aside={range?.label || '全部历史'}>
                  <Kpi label={`${range?.short || '累计'}运行`} value={String(runs.length)} foot={`${totals.active} 进行中 · 累计 ${data.summary.totalRuns}`} spark={trend.map((p) => p.runs)} />
                  <Kpi label={`${range?.short || '累计'}任务`} value={String(totals.uniqueTasks)} foot={`每任务 ${totals.uniqueTasks ? (runs.length / totals.uniqueTasks).toFixed(1) : '—'} 次运行`} spark={trend.map((p) => p.tasks)} />
                  <Kpi label="成功率" value={totals.completed + totals.failed ? percent(successRate) : '—'} meter={successRate} foot={`${totals.completed} 完成 / ${totals.failed} 失败 · 不含取消与进行中`} />
                  <Kpi label="P95 执行" value={p95 ? formatDuration(p95) : '—'} foot={`平均 ${avgExec ? formatDuration(avgExec) : '—'} · 节点执行耗时求和`} />
                </KpiGroup>
                <KpiGroup title="投入 · SOP + 对话助手" aside="成本未知不估算">
                  <Kpi label={`${range?.short || '累计'} Token`} value={formatTokens(totals.tokens)} foot={`输入 ${formatTokens(totals.input)} / 输出 ${formatTokens(totals.output)} · 对话 ${formatTokens(totals.chatTokens)}`} spark={trend.map((p) => p.tokens)} tip={<><div><span>SOP</span><b>{formatTokens(totals.sopTokens)}</b></div><div><span>缓存读</span><b>{formatTokens(totals.cacheRead)}</b></div><div><span>缓存写</span><b>{formatTokens(totals.cacheWrite)}</b></div></>} />
                  <Kpi label={`${range?.short || '累计'}成本`} value={formatCost(totals.cost, totals.cost > 0)} foot={totals.cost > 0 ? 'CLI 原生上报 USD' : 'CLI 未上报成本，显示未知'} spark={trend.map((p) => p.costUsdTicks / COST_TICKS_PER_USD)} />
                  <Kpi label="缓存命中" value={cacheHit ? percent(cacheHit) : '—'} meter={cacheHit} foot={`缓存读 ${formatTokens(totals.cacheRead)}`} tip="缓存命中 = 缓存读 ÷（输入 + 缓存读）。不同 CLI 对 input 是否含缓存的口径可能不同，此处按原上报值计算。" />
                </KpiGroup>
              </div>

              <div className="stats-kgroups is-loop">
                <KpiGroup title="Loop 自动化" aside="只统计 SOP 执行">
                  <Kpi label="平均 Token / Run" value={runs.length ? formatTokens(totals.sopTokens / runs.length) : '—'} foot={`SOP ${formatTokens(totals.sopTokens)} ÷ ${runs.length} 次运行`} />
                  <Kpi label="工具调用成功率" value={data.summary.toolCallsObserved ? percent(data.summary.toolSuccessRate, 1) : '—'} meter={data.summary.toolSuccessRate} foot={`${data.summary.toolCallsSucceeded} 成功 / ${data.summary.toolCallsFailed} 失败 · 基于已观测 tool_result`} />
                  <Kpi label="平均人工干预" value={data.summary.coveredRuns ? data.summary.averageHumanInterventions.toFixed(2) : '—'} foot={`${data.summary.humanInterventions} 次人工决策 ÷ ${data.summary.coveredRuns} 个有轨迹 Run`} />
                  <Kpi label="自动完成率" value={data.summary.coveredSucceededRuns ? percent(data.summary.automationRate) : '—'} meter={data.summary.automationRate} foot={`${data.summary.automatedSucceededRuns} 个全自动完成 / ${data.summary.coveredSucceededRuns} 个完成`} />
                </KpiGroup>
              </div>

              <section className="stats-card">
                <div className="stats-card-head">
                  <div><h3>趋势变化</h3><p>按{grain === 'day' ? '日' : grain === 'week' ? '周' : '月'}对比；点击一个周期下钻查看该时段指标</p></div>
                  <Segmented small value={trendMetric} onChange={(v) => setTrendMetric(v as TrendMetric)} options={[{ value: 'tokens', label: 'Token' }, { value: 'comp', label: '构成' }, { value: 'cost', label: '成本' }, { value: 'runs', label: '运行' }, { value: 'tasks', label: '任务' }, { value: 'rate', label: '成功率' }]} />
                </div>
                <TrendChart points={trend} metric={trendMetric} selectedKey={effectivePeriodKey} onSelect={selectTrendPeriod} />
                {trendMetric === 'comp' && <div className="stats-legend"><span><i style={{ background: COLORS[0] }} />输入</span><span><i style={{ background: COLORS[1] }} />输出</span><span><i style={{ background: COLORS[2] }} />缓存读</span><span><i style={{ background: COLORS[3] }} />缓存写</span></div>}
              </section>

              <div className="stats-grid2">
                <section className="stats-card">
                  <div className="stats-card-head">
                    <div><h3>{bdMetric === 'cost' ? '成本去向' : 'Token 去向'}</h3><p>按全部历史呈现结构分布；仅保留当前项目适用维度，点一项可跳到对应明细</p></div>
                    <Segmented small value={bdMetric} onChange={(v) => setBdMetric(v as 'tokens' | 'cost')} options={[{ value: 'tokens', label: 'Token' }, { value: 'cost', label: '成本' }]} />
                  </div>
                  <div className="stats-bd-dims"><Segmented small value={bdDim} onChange={(v) => setBdDim(v as BreakdownDim)} options={[{ value: 'sop', label: 'SOP' }, { value: 'model', label: '模型' }, { value: 'node', label: '节点' }, { value: 'channel', label: '通道' }]} /></div>
                  <div className="stats-bd">
                    <Donut rows={breakdownRows} metric={bdMetric} />
                    <div className="stats-bd-legend">
                      {breakdownRows.map((row, i) => {
                        const value = bdMetric === 'cost' ? row.costUsdTicks : row.tokens
                        const total = sum(breakdownRows.map((r) => bdMetric === 'cost' ? r.costUsdTicks : r.tokens))
                        return (
                          <button type="button" key={row.key} onClick={() => { setDetailKey(bdDim === 'sop' ? 'workflows' : bdDim === 'model' ? 'models' : bdDim === 'node' ? 'nodes' : 'chat'); setDetailQuery(row.key === '__other' ? '' : row.name) }}>
                            <i style={{ background: COLORS[Math.min(i, COLORS.length - 1)] }} />
                            <span>{row.name}</span><b>{bdMetric === 'cost' ? formatCost(row.costUsdTicks, row.costUsdTicks > 0) : formatTokens(row.tokens)}</b><em>{total ? Math.round(value * 100 / total) : 0}%</em>
                          </button>
                        )
                      })}
                    </div>
                  </div>
                </section>

                <section className="stats-card">
                  <div className="stats-card-head"><div><h3>质量信号</h3><p>失败优先处理；返工来自断点与验收退回记录</p></div><button type="button" className="stats-link" onClick={() => setDetailKey('failures')}>失败明细</button></div>
                  <div className="stats-signal-row">
                    <div><b>{totals.failed}</b><span>失败</span></div>
                    <div><b>{totals.reworked}</b><span>返工 Run</span></div>
                    <div><b>{totals.cancelled}</b><span>取消</span></div>
                    <div><b>{totals.completed + totals.failed ? percent(successRate) : '—'}</b><span>成功率</span></div>
                  </div>
                  {periodFailures.length ? (
                    <div className="stats-fails">
                      {periodFailures.slice(0, 4).map((f) => (
                        <button type="button" key={f.code} onClick={() => { setDetailKey('failures'); setDetailQuery(f.code.slice(0, 40)) }}>
                          <span title={f.code}>{f.code}</span><b>{f.count}</b>
                          <div><Meter value={f.count * 100 / Math.max(1, periodFailures[0]?.count || 1)} /><em>{f.nodeKeys.slice(0, 2).join('、') || 'Run'} · {f.latestAt ? formatRelativeTime(f.latestAt) : ''}</em></div>
                        </button>
                      ))}
                    </div>
                  ) : <div className="stats-ok">没有失败运行</div>}
                </section>
              </div>

              <section className="stats-card">
                <div className="stats-card-head">
                  <div><h3>执行时段</h3><p>星期 × 小时 · 高峰{heat.peak ? ` 周${'一二三四五六日'[heat.peak.day]} ${pad2(heat.peak.hour)}:00` : ''}</p></div>
                  <Segmented small value={heatMetric} onChange={(v) => setHeatMetric(v as 'tokens' | 'runs')} options={[{ value: 'tokens', label: 'Token' }, { value: 'runs', label: '运行' }]} />
                </div>
                <div className="stats-heat">
                  {['一', '二', '三', '四', '五', '六', '日'].map((name, day) => (
                    <div key={name} className="stats-heat-row">
                      <span>周{name}</span>
                      {heat.grid[day].map((cell, hour) => {
                        const v = heatMetric === 'runs' ? cell.runs : cell.tokens
                        return <i key={hour} title={`周${name} ${hour}:00 · ${heatMetric === 'runs' ? `${v} 次` : formatTokens(v)}`} style={{ opacity: v ? 0.16 + 0.84 * v / heat.max : 0.055 }} />
                      })}
                    </div>
                  ))}
                  <div className="stats-heat-hours">{[0, 3, 6, 9, 12, 15, 18, 21].map((h) => <span key={h}>{h}:00</span>)}</div>
                </div>
              </section>

              <section className="stats-detail">
                <aside>
                  <h6>执行</h6>
                  {([['runs', '最近运行', runs.length], ['workflows', 'SOP', data.workflows.length], ['models', '模型', mergedModels.length], ['nodes', '节点', data.nodes.length]] as const).map(([key, label, count]) => <button key={key} type="button" className={detailKey === key ? 'active' : ''} onClick={() => { setDetailKey(key); setDetailQuery('') }}>{label}<i>{count}</i></button>)}
                  <h6>对话</h6>
                  <button type="button" className={detailKey === 'chat' ? 'active' : ''} onClick={() => { setDetailKey('chat'); setDetailQuery('') }}>会话用量<i>{chatTraces.length}</i></button>
                  <h6>质量</h6>
                  <button type="button" className={detailKey === 'failures' ? 'active' : ''} onClick={() => { setDetailKey('failures'); setDetailQuery('') }}>失败记录<i>{periodFailures.length}</i></button>
                </aside>
                <div className="stats-detail-main">
                  <div className="stats-detail-tool">
                    <div><h3>{{ runs: '最近运行', workflows: 'SOP 统计', models: '模型统计', nodes: '节点统计', chat: '对话助手用量', failures: '失败记录' }[detailKey]}</h3><p>可搜索、导出 CSV；运行与已提升会话可点击回到任务</p></div>
                    <label className="stats-dsearch"><Search size={12} /><input value={detailQuery} onChange={(e) => setDetailQuery(e.target.value)} placeholder="搜索明细…" /></label>
                    <button type="button" className="btn secondary sm" onClick={exportCsv}><Download size={13} />CSV</button>
                  </div>
                  <Table headers={detail.headers} rows={filteredDetailRows} onRowClick={(i) => {
                    const rowText = filteredDetailRows[i]
                    const originalIndex = detail.rows.indexOf(rowText)
                    const taskId = detail.taskIds[originalIndex]
                    if (taskId) onOpenTask(taskId)
                  }} />
                </div>
              </section>
            </>
          )}

          {data && tab === 'delivery' && (
            <>
              <div className="stats-kgroups">
                <KpiGroup title="交付结果" aside={range?.label || '全部历史'}>
                  <Kpi label="已验收" value={String(deliveryItems.filter((i) => i.accepted).length)} meter={deliveryItems.length ? deliveryItems.filter((i) => i.accepted).length * 100 / deliveryItems.length : 0} foot={`${deliveryItems.length} 个任务 · ${data.delivery.rejectedDecisions} 次退回决策`} />
                  <Kpi label="待验收" value={String(deliveryItems.filter((i) => i.readyForAcceptAt || i.status === 'accept').length)} foot={`${data.delivery.receipts} 份交付回执 · ${data.delivery.staleReceipts} 份已过期`} />
                  <Kpi label="有执行" value={String(deliveryItems.filter((i) => i.runCount > 0).length)} foot={`累计 ${data.delivery.tasksWithRuns}/${data.delivery.totalTasks} 个任务有 Run`} />
                  <Kpi label="验收通过率" value={data.delivery.acceptanceDecisions ? percent(data.delivery.acceptedDecisions * 100 / data.delivery.acceptanceDecisions) : '—'} meter={data.delivery.acceptanceDecisions ? data.delivery.acceptedDecisions * 100 / data.delivery.acceptanceDecisions : 0} foot={`${data.delivery.acceptedDecisions} 通过 / ${data.delivery.rejectedDecisions} 退回`} />
                </KpiGroup>
                <KpiGroup title="耗时与返工" aside="端到端按任务创建到验收">
                  <Kpi label="平均端到端" value={fmtDur(data.delivery.averageEndToEndMs)} foot={`P50 ${fmtDur(data.delivery.p50EndToEndMs)} · P95 ${fmtDur(data.delivery.p95EndToEndMs)}`} />
                  <Kpi label="平均执行耗时" value={fmtDur(data.delivery.averageExecutionMs)} foot={`P50 ${fmtDur(data.delivery.p50ExecutionMs)} · P95 ${fmtDur(data.delivery.p95ExecutionMs)}`} />
                  <Kpi label="每任务执行次数" value={data.summary.uniqueTasks ? data.summary.runsPerTask.toFixed(2) : '—'} foot={`返工 Run ${data.summary.reworkedRuns} 个`} />
                </KpiGroup>
              </div>

              <section className="stats-card">
                <div className="stats-card-head"><div><h3>交付漏斗</h3><p>基于 AgentPlatform 原生「任务 → 执行 → 回执 → 验收决策 → 验收通过」链路；不包含 PR/MR 状态</p></div>{deliveryFilter !== 'all' && <button type="button" className="stats-link" onClick={() => setDeliveryFilter('all')}>清除筛选</button>}</div>
                <div className="stats-funnel">
                  {deliveryStages.map((stage, idx) => {
                    const max = Math.max(1, deliveryStages[0].value)
                    const prev = idx ? deliveryStages[idx - 1].value : 0
                    const drop = idx && prev ? (prev - stage.value) * 100 / prev : 0
                    return (
                      <button type="button" key={stage.key} className={deliveryFilter === stage.key ? 'active' : ''} onClick={() => setDeliveryFilter(stage.key)}>
                        <span>{stage.name}</span><Meter value={stage.value * 100 / max} /><b>{stage.value}</b><em className={drop > 35 ? 'bad' : ''}>{idx ? `↓ ${Math.round(drop)}%` : ''}</em>
                      </button>
                    )
                  })}
                </div>
              </section>

              <section className="stats-card">
                <div className="stats-card-head"><div><h3>任务交付明细</h3><p>点击行进入任务工作台；外部数据源、负责人和 PR/MR 维度已按当前项目能力移除</p></div></div>
                <div className="stats-chips">
                  {[{ id: 'all', label: '全部' }, { id: 'runs', label: '有执行' }, { id: 'receipts', label: '有回执' }, { id: 'decisions', label: '有决策' }, { id: 'accepted', label: '已验收' }, { id: 'rejected', label: '被退回' }].map((chip) => (
                    <button type="button" key={chip.id} className={deliveryFilter === chip.id ? 'active' : ''} onClick={() => setDeliveryFilter(chip.id)}>{chip.label}<i>{deliveryItems.filter((it) => {
                      if (chip.id === 'runs') return it.runCount > 0
                      if (chip.id === 'receipts') return it.receiptCount > 0
                      if (chip.id === 'decisions') return it.decisionCount > 0
                      if (chip.id === 'accepted') return it.accepted
                      if (chip.id === 'rejected') return it.lastDecisionOutcome === 'rejected' || it.status === 'rejected'
                      return true
                    }).length}</i></button>
                  ))}
                </div>
                <Table
                  headers={['标题', '状态', 'SOP', '运行', '端到端', '执行耗时', 'Tokens', '成本', '最近决策']}
                  rows={deliveryVisible.slice(0, 120).map((it) => [
                    it.title,
                    taskStatusLabel(it.status),
                    it.workflowName || '—',
                    `${it.runCount} 次`,
                    fmtDur(it.endToEndMs),
                    fmtDur(it.executionDurationMs),
                    formatTokens(it.tokens),
                    formatCost(it.costUsdTicks, it.costKnown),
                    it.lastDecisionOutcome ? `${it.lastDecisionOutcome === 'accepted' ? '通过' : '退回'}${it.lastDecisionAt ? ` · ${formatRelativeTime(it.lastDecisionAt)}` : ''}` : '—',
                  ])}
                  onRowClick={(i) => onOpenTask(deliveryVisible[i].taskId)}
                />
              </section>
            </>
          )}
        </div>
      </div>
    </div>
  )
}
