import type { AttemptEvent, CheckerReport, ClarifyDraftPayload, NodeAttempt, PlanPayload, Task } from './types'

export type ToneKind = 'neutral' | 'running' | 'warning' | 'success' | 'danger'

export function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return '计算中'
  if (ms < 1000) return `${ms}ms`
  const sec = ms / 1000
  if (sec < 60) return `${sec.toFixed(1)}s`
  const mins = Math.floor(sec / 60)
  const rem = Math.round(sec % 60)
  return `${mins}m${rem}s`
}

export function formatRelativeTime(iso: string): string {
  const ts = new Date(iso).getTime()
  if (Number.isNaN(ts)) return ''
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000))
  if (diffSec < 45) return '刚刚'
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`
  return new Date(ts).toLocaleDateString()
}

export function formatUsage(attempt: NodeAttempt): string {
  const entries = Object.entries(attempt.usage ?? {})
  if (entries.length === 0) {
    return '用量：未知 · 费用：未知（CLI 未上报）'
  }
  let input = 0
  let output = 0
  let cacheRead = 0
  let costTicks = 0
  for (const [, u] of entries) {
    input += u.inputTokens || 0
    output += u.outputTokens || 0
    cacheRead += u.cacheReadTokens || 0
    costTicks += u.costUsdTicks || 0
  }
  const tokenPart =
    input === 0 && output === 0
      ? '用量：未知'
      : `Token：输入 ${input.toLocaleString()} / 输出 ${output.toLocaleString()}${cacheRead > 0 ? `（缓存 ${cacheRead.toLocaleString()}）` : ''}`
  const costPart =
    costTicks > 0 ? `费用：$${(costTicks / 1e10).toFixed(4)}` : '费用：未知（CLI 未上报）'
  return `${tokenPart} · ${costPart}`
}

export interface FormattedEventLine {
  label: string
  text: string
  kind: string
}

export function formatEventLine(ev: AttemptEvent): FormattedEventLine | null {
  try {
    const p = JSON.parse(ev.payloadJson) as Record<string, unknown>
    switch (ev.type) {
      case 'thinking': {
        const text = String(p.content ?? '').trim()
        return text ? { label: '思考', text, kind: 'thinking' } : null
      }
      case 'stdout': {
        const text = String(p.content ?? '').trim()
        return text ? { label: '输出', text, kind: 'stdout' } : null
      }
      case 'tool_call': {
        const toolName = String(p.tool ?? '工具')
        const inputStr = p.input ? JSON.stringify(p.input) : ''
        const clipped = inputStr.length > 220 ? inputStr.slice(0, 220) + '…' : inputStr
        return { label: toolName, text: clipped, kind: 'tool_call' }
      }
      case 'tool_result': {
        const out = String(p.output ?? '').trim()
        if (!out) return null
        const clipped = out.length > 220 ? out.slice(0, 220) + '…' : out
        return { label: `${String(p.tool ?? '工具')} 返回`, text: clipped, kind: 'tool_result' }
      }
      case 'gate_retry':
        return {
          label: '同会话追讨 Gate',
          text: `第 ${String(p.retry ?? 1)} 次续跑：${String(p.reason ?? '')}`,
          kind: 'gate_retry',
        }
      case 'gate_submit':
        return {
          label: 'Gate 已提交',
          text: `${String(p.tool ?? '')} · 裁决=${String(p.verdict ?? '')}${Number(p.retryCount ?? 0) > 0 ? `（续跑 ${String(p.retryCount)} 次）` : ''}`,
          kind: 'gate_submit',
        }
      case 'checker':
        return {
          label: p.passed ? '确定性自检通过' : '确定性自检失败',
          text: String(p.message ?? ''),
          kind: p.passed ? 'gate_submit' : 'stderr',
        }
      case 'stderr':
        return { label: '错误', text: String(p.content ?? ev.payloadJson), kind: 'stderr' }
      default: {
        const msg = String(p.message ?? p.content ?? '').trim()
        if (!msg) return null
        return { label: '系统', text: msg, kind: 'system' }
      }
    }
  } catch {
    return { label: ev.type, text: ev.payloadJson, kind: ev.type }
  }
}

export function matchesRecommended(opt: string, rec?: string): boolean {
  if (!rec) return false
  const r = rec.trim()
  if (!r) return false
  return (
    opt === r ||
    opt.startsWith(`${r}.`) ||
    opt.startsWith(`${r} `) ||
    opt.startsWith(`${r}、`) ||
    opt.startsWith(`${r}:`) ||
    opt.startsWith(`${r}：`)
  )
}

export function resolveRecommendedOption(options?: string[], rec?: string): string {
  if (!rec) return ''
  if (options && options.length > 0) {
    const matched = options.find((opt) => matchesRecommended(opt, rec))
    if (matched) return matched
  }
  return rec
}

export function getTaskDisplayStatus(task: Task): { label: string; tone: ToneKind } {
  switch (task.status) {
    case 'clarifying':
      return { label: 'AI 澄清中', tone: 'running' }
    case 'waiting_human':
      return { label: '待你拍板', tone: 'warning' }
    case 'planning':
      return { label: `已冻结 v${task.agreementVersion}`, tone: 'success' }
    case 'implementing':
      return { label: '编码自检中', tone: 'running' }
    case 'reviewing':
      return { label: '异构审查中', tone: 'running' }
    case 'accept':
      return { label: '待业务验收', tone: 'warning' }
    case 'accepted':
      return { label: '已验收通过', tone: 'success' }
    case 'rejected':
      return { label: '已退回返工', tone: 'danger' }
    case 'cancelled':
      return { label: '已取消', tone: 'neutral' }
    default:
      return { label: '草稿', tone: 'neutral' }
  }
}

export function getAttemptStatusLabel(status: string): { label: string; tone: ToneKind } {
  switch (status) {
    case 'running':
      return { label: '运行中', tone: 'running' }
    case 'waiting_human':
      return { label: '待拍板', tone: 'warning' }
    case 'succeeded':
      return { label: '已完成', tone: 'success' }
    case 'failed':
      return { label: '失败', tone: 'danger' }
    case 'skipped':
      return { label: '已跳过', tone: 'neutral' }
    default:
      return { label: '待开始', tone: 'neutral' }
  }
}

export function formatModelLabel(provider?: string, model?: string): string {
  if (!provider) return '默认模型'
  const p = provider === 'codebuddy' ? 'CodeBuddy' : provider === 'codex' ? 'Codex' : provider
  return model ? `${p} (${model})` : p
}

export function formatSnapshotShort(token?: string): string {
  if (!token) return '未知版本'
  const idx = token.indexOf(':')
  if (idx >= 0) {
    const head = token.slice(0, idx).slice(0, 8)
    const tree = token.slice(idx + 1).slice(0, 7)
    return `${head}+${tree}`
  }
  return token.length > 8 ? token.slice(0, 8) : token
}

export function parseCheckerReport(rawJson?: string): CheckerReport | null {
  if (!rawJson) return null
  try {
    const parsed = JSON.parse(rawJson) as CheckerReport | { checkerReport?: CheckerReport }
    if ('checkerReport' in parsed && parsed.checkerReport) {
      return parsed.checkerReport
    }
    if ('profileId' in parsed) {
      return parsed as CheckerReport
    }
    return null
  } catch {
    return null
  }
}

export function parseClarifyPayload(attempt?: NodeAttempt): ClarifyDraftPayload | null {
  if (!attempt?.gatePayloadJson) return null
  try {
    return JSON.parse(attempt.gatePayloadJson) as ClarifyDraftPayload
  } catch {
    return null
  }
}

export function parsePlanPayload(attempt?: NodeAttempt): PlanPayload | null {
  if (!attempt?.gatePayloadJson) return null
  try {
    return JSON.parse(attempt.gatePayloadJson) as PlanPayload
  } catch {
    return null
  }
}

export const STAGE_LABELS: Record<string, string> = {
  clarify: '产品需求',
  plan: '技术方案',
  implement: '编码自检',
  review: '异构审查',
  accept: '业务验收',
}

export function getStageLabel(key: string): string {
  return STAGE_LABELS[key] ?? key
}
