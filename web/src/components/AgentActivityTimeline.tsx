import { useEffect, useRef, useState } from 'react'
import {
  AlertCircle,
  ArrowDown,
  BookOpen,
  Brain,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Cpu,
  FileCode2,
  FileText,
  Layers,
  Loader2,
  Pencil,
  Plug,
  ScrollText,
  Search,
  ShieldAlert,
  SlidersHorizontal,
  Sparkles,
  Terminal,
  Wrench,
} from 'lucide-react'
import type { PromptBreakdown, TimelineStep, ToolCategory } from '../utils'
import { formatDuration, formatElapsedSeconds } from '../utils'
import { MarkdownRenderer } from './MarkdownRenderer'

interface Props {
  steps: TimelineStep[]
  running: boolean
  elapsedSec?: number
  totalDurationMs?: number
  modelLabel?: string
  usageText?: string
  emptyRunningLabel?: string
  defaultExpandedWhenDone?: boolean
  variant?: 'compact' | 'stage'
  forceOpen?: boolean
}

function categoryIcon(cat?: ToolCategory) {
  switch (cat) {
    case 'read':
      return <FileText size={12} />
    case 'search':
      return <Search size={12} />
    case 'edit':
      return <Pencil size={12} />
    case 'shell':
      return <Terminal size={12} />
    case 'knowledge':
      return <BookOpen size={12} />
    case 'gate':
      return <Sparkles size={12} />
    case 'platform':
      return <Layers size={12} />
    default:
      return <Wrench size={12} />
  }
}

function thinkingHeadline(content?: string): string {
  const first = (content ?? '')
    .split(/\r?\n/)
    .map((line) => line.trim().replace(/^[-*#>\s`]+/, '').replace(/\s+/g, ' '))
    .find(Boolean)
  if (!first) return ''
  return first.length > 120 ? `${first.slice(0, 120)}…` : first
}

function formatCharCount(n?: number): string {
  if (!n || n <= 0) return ''
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k 字`
  return `${n} 字`
}

export function buildPromptBreakdownChips(promptBreakdown?: PromptBreakdown) {
  if (!promptBreakdown) return []
  return [
    { label: '规范', chars: promptBreakdown.rulesChars },
    { label: '固定技能', chars: promptBreakdown.pinnedSkillsChars },
    { label: '技能目录', chars: promptBreakdown.skillCatalogChars },
    { label: '任务上下文', chars: promptBreakdown.taskContextChars },
    { label: '角色设定', chars: promptBreakdown.agentPromptChars },
    { label: '阶段纪律', chars: promptBreakdown.stageDisciplineChars },
    { label: '审查差异', chars: promptBreakdown.reviewEvidenceChars },
  ].filter((chip): chip is { label: string; chars: number } => chip.chars !== undefined && chip.chars > 0)
}

function formatByteSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

export function summarizeTimeline(
  steps: TimelineStep[],
  running: boolean,
  elapsedSec?: number,
  totalDurationMs?: number,
  emptyRunningLabel?: string,
): { label: string; meta: string } {
  const thinkSteps = steps.filter((s) => s.kind === 'thinking')
  const toolSteps = steps.filter((s) => s.kind === 'tool')
  const nonContextSteps = steps.filter((s) => s.kind !== 'context')
  const hasContext = steps.some((s) => s.kind === 'context')
  const totalThinkMs = thinkSteps.reduce((acc, s) => acc + (s.durationMs ?? 0), 0)

  if (running) {
    const active =
      [...nonContextSteps].reverse().find((s) => s.status === 'running') ??
      nonContextSteps[nonContextSteps.length - 1]
    let verb = emptyRunningLabel || '正在思考与分析…'
    if (active) {
      if (active.kind === 'thinking') {
        verb = '正在思考过程…'
      } else if (active.kind === 'tool') {
        verb = active.target ? `正在${active.title} · ${active.target}` : `正在${active.title}…`
      } else {
        verb = active.title
      }
    }
    const metaParts: string[] = []
    if (elapsedSec !== undefined && elapsedSec >= 0) metaParts.push(formatElapsedSeconds(elapsedSec))
    if (toolSteps.length > 0) metaParts.push(`${toolSteps.length} 步工具`)
    return { label: verb, meta: metaParts.join(' · ') }
  }

  const labelParts: string[] = []
  if (thinkSteps.length > 0) {
    labelParts.push(totalThinkMs > 300 ? `已思考 ${formatDuration(totalThinkMs)}` : '包含思考过程')
  }
  if (toolSteps.length > 0) {
    labelParts.push(`${toolSteps.length} 次工具调用`)
  }
  if (labelParts.length === 0) {
    const milestones = nonContextSteps.length
    labelParts.push(
      milestones > 0
        ? `执行过程 (${milestones} 条记录)`
        : hasContext
          ? '执行上下文'
          : '执行详情',
    )
  }
  const meta = totalDurationMs && totalDurationMs > 0 ? formatDuration(totalDurationMs) : ''
  return { label: labelParts.join(' · '), meta }
}

export function AgentActivityTimeline({
  steps,
  running,
  elapsedSec,
  totalDurationMs,
  modelLabel,
  usageText,
  emptyRunningLabel,
  defaultExpandedWhenDone = false,
  variant = 'compact',
  forceOpen = false,
}: Props) {
  // Progressive disclosure: open automatically while streaming live; auto-collapse when done unless expanded.
  const [userOverride, setUserOverride] = useState<boolean | null>(null)
  const prevRunningRef = useRef(running)

  useEffect(() => {
    if (running && !prevRunningRef.current) {
      setUserOverride(null)
    } else if (!running && prevRunningRef.current) {
      setUserOverride(null)
    }
    prevRunningRef.current = running
  }, [running])

  const isStage = variant === 'stage'
  const isOpen = forceOpen || (userOverride !== null ? userOverride : running || defaultExpandedWhenDone)
  const hideTrigger = forceOpen && isStage && running

  const [expandedToolIds, setExpandedToolIds] = useState<Record<string, boolean>>({})
  const [expandedThinkIds, setExpandedThinkIds] = useState<Record<string, boolean>>({})
  const [expandedContextIds, setExpandedContextIds] = useState<Record<string, boolean>>({})
  const [expandedMilestoneIds, setExpandedMilestoneIds] = useState<Record<string, boolean>>({})
  const [cliToolsOpenMap, setCliToolsOpenMap] = useState<Record<string, boolean>>({})
  const [copiedPromptId, setCopiedPromptId] = useState<string | null>(null)
  const [scrolledAway, setScrolledAway] = useState(false)
  const [unseenCount, setUnseenCount] = useState(0)
  const [scrollFade, setScrollFade] = useState({ top: false, bottom: false })

  const railRef = useRef<HTMLDivElement | null>(null)
  const atBottomRef = useRef(true)
  const prevStepCountRef = useRef(steps.length)

  function syncRailState() {
    const rail = railRef.current
    if (!rail) return
    const remaining = rail.scrollHeight - rail.scrollTop - rail.clientHeight
    const nearBottom = remaining <= 48
    atBottomRef.current = nearBottom
    setScrolledAway(!nearBottom)
    if (nearBottom) {
      setUnseenCount(0)
    }
    const top = rail.scrollTop > 8
    const bottom = remaining > 8
    setScrollFade((prev) => (prev.top === top && prev.bottom === bottom ? prev : { top, bottom }))
  }

  useEffect(() => {
    const added = Math.max(0, steps.length - prevStepCountRef.current)
    prevStepCountRef.current = steps.length
    if (!running || !isOpen) {
      setScrolledAway(false)
      setUnseenCount(0)
      atBottomRef.current = true
      return
    }
    const rail = railRef.current
    if (!rail) return
    if (atBottomRef.current) {
      rail.scrollTop = rail.scrollHeight
      setUnseenCount(0)
    } else if (added > 0) {
      setUnseenCount((c) => c + added)
    }
    requestAnimationFrame(syncRailState)
  }, [steps, running, isOpen])

  useEffect(() => {
    if (!isOpen) return
    const frame = requestAnimationFrame(syncRailState)
    return () => cancelAnimationFrame(frame)
  }, [steps, running, isOpen, expandedToolIds, expandedThinkIds, expandedContextIds, expandedMilestoneIds])

  function handleRailScroll() {
    syncRailState()
  }

  function jumpToLatest() {
    const rail = railRef.current
    if (!rail) return
    atBottomRef.current = true
    setScrolledAway(false)
    setUnseenCount(0)
    rail.scrollTo({ top: rail.scrollHeight, behavior: 'smooth' })
  }

  function handleCopyPrompt(stepId: string, promptText: string) {
    if (!promptText) return
    void navigator.clipboard?.writeText(promptText).then(() => {
      setCopiedPromptId(stepId)
      window.setTimeout(() => {
        setCopiedPromptId((cur) => (cur === stepId ? null : cur))
      }, 1500)
    })
  }

  if (steps.length === 0 && !running) {
    return null
  }

  const hasNonContextSteps = steps.some((s) => s.kind !== 'context')
  const summary = summarizeTimeline(steps, running, elapsedSec, totalDurationMs, emptyRunningLabel)

  return (
    <div
      className={`activity-tl ${isStage ? 'is-stage' : ''} ${running ? 'is-running' : 'is-done'} ${isOpen ? 'is-open' : ''}`}
    >
      {!hideTrigger && (
        <button
          type="button"
          className="activity-trigger"
          onClick={() => setUserOverride(!isOpen)}
          aria-expanded={isOpen}
        >
          <span className="activity-trigger-icon" aria-hidden="true">
            {running ? <span className="activity-pulse" /> : <Brain size={13} />}
          </span>
          <span className="activity-trigger-label">{summary.label}</span>
          {summary.meta && <span className="activity-trigger-meta tabular-nums">{summary.meta}</span>}
          <span className="activity-trigger-chev">
            {isOpen ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          </span>
        </button>
      )}

      {isOpen && (
        <div className="activity-rail-wrap">
          <div
            ref={railRef}
            className={`activity-rail ${scrollFade.top ? 'fade-top' : ''} ${scrollFade.bottom ? 'fade-bottom' : ''}`}
            onScroll={handleRailScroll}
          >
            {steps.map((st) => {
              if (st.kind === 'context' && st.contextDetail) {
                const ctx = st.contextDetail
                const ctxOpen = Boolean(expandedContextIds[st.id])
                const breakdownChips = ctxOpen ? buildPromptBreakdownChips(ctx.promptBreakdown) : []
                const cliToolsOpen = Boolean(cliToolsOpenMap[st.id])
                const promptLen = ctx.promptChars ?? ctx.prompt?.length ?? 0
                const totalMcpTools = ctx.mcpServers.reduce(
                  (acc, m) => acc + (m.tools?.length ?? 0),
                  0,
                )
                const harnessRulesCount = ctx.harnessItems.filter((h) => h.kind === 'rule').length
                const harnessSkillsCount = ctx.harnessItems.filter((h) => h.kind === 'skill').length
                const skillCount = ctx.skills.length
                const instrCount = ctx.instructionFiles.length
                const summaryChips: string[] = []
                if (promptLen > 0) summaryChips.push(`提示词 ${formatCharCount(promptLen)}`)
                if (harnessRulesCount > 0) summaryChips.push(`平台规范 ${harnessRulesCount}`)
                if (harnessSkillsCount > 0) summaryChips.push(`平台技能 ${harnessSkillsCount}`)
                if (ctx.mcpServers.length > 0) {
                  summaryChips.push(
                    totalMcpTools > 0
                      ? `MCP ${ctx.mcpServers.length} (${totalMcpTools} 工具)`
                      : `MCP ${ctx.mcpServers.length}`,
                  )
                }
                if (skillCount > 0) summaryChips.push(`技能 ${skillCount}`)
                if (instrCount > 0) summaryChips.push(`规范 ${instrCount}`)
                if (ctx.slashCommands.length > 0) {
                  summaryChips.push(`命令 ${ctx.slashCommands.length}`)
                }
                if (ctx.agent?.name) summaryChips.push(ctx.agent.name)
                if (ctx.resumedFromAttemptNum && ctx.resumedFromAttemptNum > 0) {
                  summaryChips.push(`续接 #${ctx.resumedFromAttemptNum}`)
                }
                if (ctx.carriedReworkCount && ctx.carriedReworkCount > 0) {
                  summaryChips.push(`带入 ${ctx.carriedReworkCount} 项返工`)
                }

                const modeText = ctx.noCodeAccess
                  ? '无代码纯业务沙箱'
                  : ctx.readOnly
                    ? '工作区只读'
                    : '工作区可写'

                return (
                  <div key={st.id} className="activity-ctx">
                    <button
                      type="button"
                      className="activity-tool-row clickable activity-ctx-row"
                      aria-expanded={ctxOpen}
                      onClick={() =>
                        setExpandedContextIds((prev) => ({ ...prev, [st.id]: !prev[st.id] }))
                      }
                    >
                      <span className="activity-tool-ic cat-platform">
                        <SlidersHorizontal size={12} />
                      </span>
                      <span className="activity-tool-title">执行上下文</span>
                      <span className="activity-ctx-chips">
                        {summaryChips.map((chip, idx) => (
                          <span key={idx} className="activity-ctx-chip">
                            {chip}
                          </span>
                        ))}
                      </span>
                      <span className="activity-tool-right">
                        <span className="activity-tool-chev">
                          {ctxOpen ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                        </span>
                      </span>
                    </button>

                    {ctxOpen && (
                      <div className="activity-ctx-detail">
                        {breakdownChips.length > 0 && (
                          <div className="activity-ctx-sec">
                            <div className="activity-detail-label">
                              <span>提示词构成占比</span>
                            </div>
                            <div className="activity-ctx-chips">
                              {breakdownChips.map((chip) => (
                                <span key={chip.label} className="activity-ctx-chip">
                                  {chip.label} {formatCharCount(chip.chars)}
                                </span>
                              ))}
                            </div>
                          </div>
                        )}
                        <div className="activity-ctx-sec">
                          <div className="activity-detail-label">
                            <Cpu size={10} />
                            <span>运行环境与角色</span>
                          </div>
                          <div className="activity-ctx-kv">
                            {(ctx.provider || ctx.model) && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">执行模型</span>
                                <code className="activity-ctx-v">
                                  {[ctx.provider, ctx.model].filter(Boolean).join(' · ')}
                                  {ctx.thinkingLevel ? ` · 思考:${ctx.thinkingLevel}` : ''}
                                </code>
                              </div>
                            )}
                            <div className="activity-ctx-kv-row">
                              <span className="activity-ctx-k">执行权限</span>
                              <span className="activity-ctx-v">
                                {modeText}
                                {ctx.permissionMode ? ` (CLI: ${ctx.permissionMode})` : ''}
                              </span>
                            </div>
                            {ctx.cwd && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">工作目录</span>
                                <code className="activity-ctx-v is-wrap">{ctx.cwd}</code>
                              </div>
                            )}
                            {ctx.agent?.name && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">专职角色</span>
                                <span className="activity-ctx-v">
                                  {ctx.agent.name}
                                  {ctx.agent.role ? `（${ctx.agent.role}）` : ''}
                                  {ctx.agent.hasSystemPrompt ? ' · 已注入角色系统设定' : ''}
                                </span>
                              </div>
                            )}
                            {(ctx.sopName || ctx.planNodeTitle || ctx.stepName) && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">流程来源</span>
                                <span className="activity-ctx-v">
                                  {[ctx.sopName, ctx.planNodeTitle, ctx.stepName]
                                    .filter(Boolean)
                                    .join(' / ')}
                                </span>
                              </div>
                            )}
                            {ctx.resumeSession && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">复用会话</span>
                                <span className="activity-ctx-v">
                                  <code>{ctx.resumeSession}</code>
                                  {ctx.resumedFromAttemptNum && ctx.resumedFromAttemptNum > 0
                                    ? `（来自同一步骤的第 ${ctx.resumedFromAttemptNum} 次执行）`
                                    : ''}
                                </span>
                              </div>
                            )}
                            {ctx.carriedReworkCount && ctx.carriedReworkCount > 0 ? (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">返工衔接</span>
                                <span className="activity-ctx-v">
                                  自动带入 {ctx.carriedReworkCount} 条未闭环阻塞项
                                </span>
                              </div>
                            ) : null}
                            {ctx.disallowedTools && ctx.disallowedTools.length > 0 && (
                              <div className="activity-ctx-kv-row">
                                <span className="activity-ctx-k">禁用工具</span>
                                <span className="activity-ctx-tags">
                                  {ctx.disallowedTools.map((t) => (
                                    <code key={t} className="activity-ctx-tag is-warn">
                                      <ShieldAlert size={9} />
                                      <span>{t}</span>
                                    </code>
                                  ))}
                                </span>
                              </div>
                            )}
                          </div>
                        </div>

                        <div className="activity-ctx-sec">
                          <div className="activity-detail-label">
                            <Plug size={10} />
                            <span>MCP 注入 ({ctx.mcpServers.length})</span>
                          </div>
                          {ctx.mcpServers.length === 0 ? (
                            <div className="activity-ctx-empty">本轮未挂载 MCP Server</div>
                          ) : (
                            <div className="activity-ctx-mcp-list">
                              {ctx.mcpServers.map((srv) => {
                                const isFailed =
                                  srv.status === 'failed' || srv.status === 'error'
                                const isConnected =
                                  srv.status === 'connected' || srv.status === 'ready'
                                const statusLabel = isFailed
                                  ? srv.status
                                  : isConnected
                                    ? '已连接'
                                    : srv.status || '已注入'
                                return (
                                  <div key={srv.name} className="activity-ctx-mcp-item">
                                    <div className="activity-ctx-mcp-head">
                                      <code className="activity-ctx-mcp-name">{srv.name}</code>
                                      {srv.transport && (
                                        <span className="activity-ctx-chip">{srv.transport}</span>
                                      )}
                                      {srv.autoApprove && (
                                        <span className="activity-ctx-chip">免审批</span>
                                      )}
                                      {srv.planCatalogEnabled && (
                                        <span className="activity-ctx-chip">含模板目录</span>
                                      )}
                                      <span
                                        className={`activity-ctx-status ${
                                          isFailed ? 'is-err' : isConnected ? 'is-ok' : ''
                                        }`}
                                      >
                                        {statusLabel}
                                      </span>
                                    </div>
                                    {srv.tools && srv.tools.length > 0 && (
                                      <div className="activity-ctx-tags">
                                        {srv.tools.map((t) => (
                                          <code key={t} className="activity-ctx-tag is-accent">
                                            {t}
                                          </code>
                                        ))}
                                      </div>
                                    )}
                                    {(srv.command || srv.url) && (
                                      <div className="activity-ctx-cmd">
                                        {srv.url
                                          ? srv.url
                                          : [srv.command, ...(srv.args ?? [])].join(' ')}
                                        {srv.envKeys && srv.envKeys.length > 0
                                          ? `  [env: ${srv.envKeys.join(', ')}]`
                                          : ''}
                                      </div>
                                    )}
                                  </div>
                                )
                              })}
                            </div>
                          )}
                        </div>

                        <div className="activity-ctx-sec">
                          <div className="activity-detail-label">
                            <ScrollText size={10} />
                            <span>平台规范与技能</span>
                          </div>
                          {ctx.harnessItems.length === 0 ? (
                            <div className="activity-ctx-empty">
                              本轮未命中已发布且启用的平台规范或技能
                            </div>
                          ) : (
                            <div className="activity-ctx-skill-list" style={{ marginBottom: 10 }}>
                              {ctx.harnessItems.map((hi) => {
                                const layers = [
                                  { key: 'selected', label: '已选', data: hi.selected },
                                  { key: 'prepared', label: '已备', data: hi.prepared },
                                  { key: 'delivered', label: '已投递', data: hi.delivered },
                                  { key: 'used', label: '使用回执', data: hi.used },
                                ] as const
                                const firstFailure = layers.find((l) => l.data?.status === 'failed')?.data?.detail
                                const shaShort = hi.contentSha256 ? hi.contentSha256.slice(0, 8) : ''
                                return (
                                  <div
                                    key={`${hi.assetId}-${hi.versionId ?? hi.versionNo}`}
                                    className="activity-ctx-skill-item activity-harness-item"
                                  >
                                    <div className="activity-ctx-skill-top">
                                      <code className="activity-ctx-tag is-accent">
                                        {hi.name || hi.slug}
                                      </code>
                                      <span className="activity-ctx-chip">
                                        {hi.kind === 'skill' ? '技能' : '规范'}
                                      </span>
                                      {hi.kind === 'skill' && (
                                        <span className="activity-ctx-chip">
                                          {hi.mode === 'pinned' ? 'Pinned 固定' : '按需读取'}
                                        </span>
                                      )}
                                      {hi.kind === 'rule' && (hi.delivered?.granularity ?? hi.prepared?.granularity) === 'mandatory_body' && (
                                        <span className="activity-ctx-chip">首轮强制条款</span>
                                      )}
                                      {hi.kind === 'rule' && hi.used?.granularity === 'on_demand_rule_read' && (
                                        <span className="activity-ctx-chip">已查阅参考说明</span>
                                      )}
                                      <span className="activity-ctx-chip">
                                        {hi.scopeProjectId ? '项目私有' : '团队共享'}
                                      </span>
                                      {hi.versionNo > 0 && (
                                        <code className="activity-ctx-tag">v{hi.versionNo}</code>
                                      )}
                                      {hi.fileCount && hi.fileCount > 1 && (
                                        <span className="activity-ctx-chip">{hi.fileCount} 文件</span>
                                      )}
                                      {shaShort && (
                                        <code className="activity-ctx-path">sha:{shaShort}</code>
                                      )}
                                      {hi.channel && (
                                        <code className="activity-ctx-path">{hi.channel}</code>
                                      )}
                                      {hi.bytes && hi.bytes > 0 && (
                                        <span className="activity-ctx-chip">
                                          {formatByteSize(hi.bytes)}
                                        </span>
                                      )}
                                    </div>
                                    <div className="activity-harness-layers">
                                      {layers.map((ly) => {
                                        const stVal = ly.data?.status
                                        const cls =
                                          stVal === 'ok'
                                            ? 'is-ok'
                                            : stVal === 'failed'
                                              ? 'is-err'
                                              : stVal === 'unknown_rule_compliance'
                                                ? 'is-pending'
                                                : stVal === 'not_read'
                                                  ? 'is-muted'
                                                  : 'is-none'
                                        const text =
                                          stVal === 'unknown_rule_compliance'
                                            ? `${ly.label} · 待检查核验`
                                            : stVal === 'not_read'
                                              ? `${ly.label} · 未读取`
                                              : stVal === 'failed'
                                                ? `${ly.label} · 失败`
                                                : stVal === 'ok'
                                                  ? `${ly.label} ✓`
                                                  : ly.label
                                        return (
                                          <span
                                            key={ly.key}
                                            className={`activity-harness-layer ${cls}`}
                                            title={ly.data?.detail || ''}
                                          >
                                            {text}
                                          </span>
                                        )
                                      })}
                                    </div>
                                    {hi.sourceLabels && hi.sourceLabels.length > 0 && (
                                      <div className="activity-ctx-desc">
                                        来源：{hi.sourceLabels.join('、')}
                                        {hi.replacedSlugs && hi.replacedSlugs.length > 0
                                          ? ` · 已替代：${hi.replacedSlugs.join('、')}`
                                          : ''}
                                      </div>
                                    )}
                                    {firstFailure && (
                                      <div className="activity-harness-err">{firstFailure}</div>
                                    )}
                                    {!firstFailure && hi.used?.detail && (
                                      <div className="activity-ctx-desc">{hi.used.detail}</div>
                                    )}
                                  </div>
                                )
                              })}
                            </div>
                          )}

                          <div className="activity-detail-label">
                            <BookOpen size={10} />
                            <span>仓库自带规范与技能</span>
                          </div>
                          {ctx.skills.length === 0 &&
                          ctx.instructionFiles.length === 0 &&
                          ctx.slashCommands.length === 0 &&
                          ctx.plugins.length === 0 ? (
                            <div className="activity-ctx-empty">
                              本轮未检测到技能或规范文件注入
                            </div>
                          ) : (
                            <div className="activity-ctx-kv">
                              {ctx.skills.length > 0 && (
                                <div className="activity-ctx-kv-row is-col">
                                  <span className="activity-ctx-k">
                                    技能 ({ctx.skills.length})
                                  </span>
                                  <div className="activity-ctx-skill-list">
                                    {ctx.skills.map((sk) => (
                                      <div
                                        key={`${sk.name}-${sk.path ?? ''}`}
                                        className="activity-ctx-skill-item"
                                      >
                                        <div className="activity-ctx-skill-top">
                                          <code className="activity-ctx-tag is-accent">
                                            {sk.name}
                                          </code>
                                          <span className="activity-ctx-chip">
                                            {sk.cliLoaded && sk.source !== 'cli'
                                              ? `${sk.source || 'workspace'} + cli`
                                              : sk.source || 'workspace'}
                                          </span>
                                          {sk.path && (
                                            <code className="activity-ctx-path">{sk.path}</code>
                                          )}
                                        </div>
                                        {sk.description && (
                                          <div className="activity-ctx-desc">{sk.description}</div>
                                        )}
                                      </div>
                                    ))}
                                  </div>
                                </div>
                              )}
                              {ctx.instructionFiles.length > 0 && (
                                <div className="activity-ctx-kv-row is-col">
                                  <span className="activity-ctx-k">
                                    规范 / 规则文件 ({ctx.instructionFiles.length})
                                  </span>
                                  <div className="activity-ctx-tags">
                                    {ctx.instructionFiles.map((f) => (
                                      <code key={f} className="activity-ctx-tag">
                                        {f}
                                      </code>
                                    ))}
                                  </div>
                                </div>
                              )}
                              {ctx.slashCommands.length > 0 && (
                                <div className="activity-ctx-kv-row is-col">
                                  <span className="activity-ctx-k">
                                    CLI 可用命令 ({ctx.slashCommands.length})
                                  </span>
                                  <div className="activity-ctx-tags">
                                    {ctx.slashCommands.map((c) => (
                                      <code key={c} className="activity-ctx-tag">
                                        {c}
                                      </code>
                                    ))}
                                  </div>
                                </div>
                              )}
                              {ctx.plugins.length > 0 && (
                                <div className="activity-ctx-kv-row is-col">
                                  <span className="activity-ctx-k">
                                    CLI 插件 ({ctx.plugins.length})
                                  </span>
                                  <div className="activity-ctx-tags">
                                    {ctx.plugins.map((pl) => (
                                      <code key={pl} className="activity-ctx-tag">
                                        {pl}
                                      </code>
                                    ))}
                                  </div>
                                </div>
                              )}
                            </div>
                          )}

                          {ctx.cliTools.length > 0 && (
                            <div className="activity-ctx-tools-sub">
                              <button
                                type="button"
                                className="link-btn"
                                onClick={() =>
                                  setCliToolsOpenMap((prev) => ({
                                    ...prev,
                                    [st.id]: !prev[st.id],
                                  }))
                                }
                              >
                                <Wrench size={10} />
                                <span>
                                  {cliToolsOpen
                                    ? `收起 CLI 可用工具 (${ctx.cliTools.length})`
                                    : `查看 CLI 可用工具 (${ctx.cliTools.length})`}
                                </span>
                              </button>
                              {cliToolsOpen && (
                                <div className="activity-ctx-tags" style={{ marginTop: 4 }}>
                                  {ctx.cliTools.map((t) => (
                                    <code key={t} className="activity-ctx-tag">
                                      {t}
                                    </code>
                                  ))}
                                </div>
                              )}
                            </div>
                          )}
                        </div>

                        {ctx.prompt !== undefined && ctx.prompt !== '' && (
                          <div className="activity-ctx-sec">
                            <div className="activity-ctx-prompt-head">
                              <div className="activity-detail-label">
                                <FileCode2 size={10} />
                                <span>
                                  原始提示词（{promptLen.toLocaleString()} 字符
                                  {ctx.promptTruncated ? '，已截断至 128KB' : ''}）
                                </span>
                              </div>
                              <div className="activity-ctx-prompt-meta">
                                {ctx.agent?.hasSystemPrompt && (
                                  <span className="activity-ctx-chip">含角色设定</span>
                                )}
                                {ctx.hasPromptTemplate && (
                                  <span className="activity-ctx-chip">含 SOP 指令</span>
                                )}
                                {ctx.hasPromptOverride && (
                                  <span className="activity-ctx-chip">含人工/返工指令</span>
                                )}
                                <button
                                  type="button"
                                  className="btn ghost xs"
                                  onClick={() => handleCopyPrompt(st.id, ctx.prompt || '')}
                                >
                                  {copiedPromptId === st.id ? (
                                    <>
                                      <Check size={11} />
                                      <span>已复制</span>
                                    </>
                                  ) : (
                                    <>
                                      <Copy size={11} />
                                      <span>复制</span>
                                    </>
                                  )}
                                </button>
                              </div>
                            </div>
                            <pre className="activity-detail-pre activity-ctx-prompt-pre">
                              {ctx.prompt}
                            </pre>
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )
              }

              if (st.kind === 'thinking') {
                const rawContent = (st.content ?? '').trim()
                const isLiveThink = st.status === 'running'
                const fullyOpen = Boolean(expandedThinkIds[st.id])
                const headline = thinkingHeadline(rawContent)
                const hasContent = Boolean(rawContent)

                if (!isLiveThink) {
                  return (
                    <div key={st.id} className="activity-think">
                      <button
                        type="button"
                        className={`activity-think-row ${hasContent ? 'clickable' : ''}`}
                        disabled={!hasContent}
                        onClick={() => {
                          if (!hasContent) return
                          setExpandedThinkIds((prev) => ({ ...prev, [st.id]: !prev[st.id] }))
                        }}
                      >
                        <Brain size={12} className="activity-think-ic" />
                        <span className="activity-think-label">思考过程</span>
                        {headline && (
                          <span className="activity-think-headline" title={headline}>
                            {headline}
                          </span>
                        )}
                        <span className="activity-tool-right">
                          {st.durationMs !== undefined && st.durationMs > 200 && (
                            <span className="activity-dur tabular-nums">{formatDuration(st.durationMs)}</span>
                          )}
                          {hasContent && (
                            <span className="activity-tool-chev">
                              {fullyOpen ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                            </span>
                          )}
                        </span>
                      </button>
                      {fullyOpen && hasContent && (
                        <div className="activity-think-detail">
                          <div className="activity-think-prose">
                            <MarkdownRenderer content={rawContent} />
                          </div>
                        </div>
                      )}
                    </div>
                  )
                }

                return (
                  <div key={st.id} className="activity-think live">
                    <div className="activity-think-head">
                      <Brain size={12} className="activity-think-ic" />
                      <span>正在思考</span>
                      {st.durationMs !== undefined && st.durationMs > 200 && (
                        <span className="activity-dur tabular-nums">{formatDuration(st.durationMs)}</span>
                      )}
                    </div>
                    {rawContent ? (
                      <div className="activity-think-detail is-live-detail">
                        <div className="activity-think-prose is-live-prose">
                          <MarkdownRenderer content={rawContent} />
                        </div>
                      </div>
                    ) : (
                      <div className="activity-think-placeholder">模型推理中…</div>
                    )}
                  </div>
                )
              }

              if (st.kind === 'tool') {
                const hasDetail = Boolean(st.inputDetail || st.outputDetail)
                const toolExpanded = Boolean(expandedToolIds[st.id])
                const isShell = isStage && st.category === 'shell'
                const isFile = st.category === 'read' || st.category === 'edit'
                return (
                  <div key={st.id} className="activity-tool">
                    <button
                      type="button"
                      className={`activity-tool-row ${hasDetail ? 'clickable' : ''}`}
                      disabled={!hasDetail}
                      onClick={() => {
                        if (!hasDetail) return
                        setExpandedToolIds((prev) => ({ ...prev, [st.id]: !prev[st.id] }))
                      }}
                    >
                      <span className={`activity-tool-ic cat-${st.category || 'other'}`}>
                        {categoryIcon(st.category)}
                      </span>
                      <span className="activity-tool-title">{st.title}</span>
                      {st.target && (
                        <code
                          className={`activity-tool-target ${isShell ? 'is-shell' : ''} ${isFile ? 'is-file' : ''}`}
                          title={st.target}
                        >
                          {isShell ? `$ ${st.target}` : st.target}
                        </code>
                      )}
                      <span className="activity-tool-right">
                        {st.durationMs !== undefined && st.durationMs > 0 && (
                          <span className="activity-dur tabular-nums">{formatDuration(st.durationMs)}</span>
                        )}
                        {st.status === 'running' ? (
                          <Loader2 size={11} className="spin" style={{ color: 'var(--accent)' }} />
                        ) : st.status === 'error' ? (
                          <AlertCircle size={12} style={{ color: 'var(--danger)' }} />
                        ) : (
                          <Check size={12} style={{ color: 'var(--ok)' }} />
                        )}
                        {hasDetail && (
                          <span className="activity-tool-chev">
                            {toolExpanded ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                          </span>
                        )}
                      </span>
                    </button>
                    {toolExpanded && hasDetail && (
                      <div className="activity-tool-detail">
                        {st.inputDetail && (
                          <div className="activity-detail-sec">
                            <div className="activity-detail-label">
                              <FileCode2 size={10} />
                              <span>参数</span>
                            </div>
                            <pre className="activity-detail-pre">{st.inputDetail}</pre>
                          </div>
                        )}
                        {st.outputDetail && (
                          <div className="activity-detail-sec">
                            <div className="activity-detail-label">
                              <Terminal size={10} />
                              <span>返回</span>
                            </div>
                            <pre className="activity-detail-pre">{st.outputDetail}</pre>
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )
              }

              const msExpanded = Boolean(expandedMilestoneIds[st.id])
              if (st.inputDetail) {
                return (
                  <div key={st.id} className="activity-tool">
                    <button
                      type="button"
                      className="activity-tool-row clickable"
                      onClick={() =>
                        setExpandedMilestoneIds((prev) => ({
                          ...prev,
                          [st.id]: !prev[st.id],
                        }))
                      }
                    >
                      <span className="activity-tool-ic">
                        <Sparkles size={12} />
                      </span>
                      <span className="activity-tool-title">{st.title}</span>
                      {st.target && <span className="activity-milestone-sub">{st.target}</span>}
                      <span className="activity-tool-right">
                        <span className="activity-tool-chev">
                          {msExpanded ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                        </span>
                      </span>
                    </button>
                    {msExpanded && (
                      <div className="activity-tool-detail">
                        <div className="activity-detail-sec">
                          <div className="activity-detail-label">
                            <FileCode2 size={10} />
                            <span>追讨提示词</span>
                          </div>
                          <pre className="activity-detail-pre">{st.inputDetail}</pre>
                        </div>
                      </div>
                    )}
                  </div>
                )
              }

              return (
                <div key={st.id} className={`activity-milestone ${st.status === 'error' ? 'err' : ''}`}>
                  {st.status === 'error' ? <AlertCircle size={12} /> : <Sparkles size={12} />}
                  <span className="activity-milestone-title">{st.title}</span>
                  {st.target && <span className="activity-milestone-sub">{st.target}</span>}
                </div>
              )
            })}

            {!hasNonContextSteps && running && (
              <div className="activity-waiting-row">
                <Loader2 size={12} className="spin" />
                <span>{emptyRunningLabel || '等待模型输出思考流与工具动作…'}</span>
              </div>
            )}

            {(modelLabel || usageText) && (
              <div className="activity-foot">
                {modelLabel && (
                  <span className="activity-foot-item">
                    <Cpu size={11} />
                    <span>{modelLabel}</span>
                  </span>
                )}
                {usageText && <span className="activity-foot-usage">{usageText}</span>}
              </div>
            )}
          </div>

          {isStage && running && scrolledAway && (
            <button
              type="button"
              className="activity-jump-latest"
              onClick={jumpToLatest}
            >
              <ArrowDown size={11} />
              <span>最新动态{unseenCount > 0 ? ` (${unseenCount})` : ''}</span>
            </button>
          )}
        </div>
      )}
    </div>
  )
}
