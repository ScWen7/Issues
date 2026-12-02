import type {
  AcceptanceCriterion,
  Agent,
  AliasConfig,
  AttemptEvent,
  ChatStep,
  CheckerReport,
  ClarifyDraftPayload,
  DecisionRecord,
  ImplementPayload,
  ModelSpec,
  NodeAttempt,
  PlanNodeProgress,
  PlanPayload,
  Project,
  ProjectStageSOPItem,
  ProviderHealth,
  ReviewPayload,
  RunProgress,
  StageKey,
  StageSOP,
  StepProgress,
  Task,
  ThinkingLevelOption,
  WorkflowTemplate,
} from './types'
import type { PopoverOption } from './components/PopoverSelect'

export type ToneKind = 'neutral' | 'running' | 'warning' | 'success' | 'danger'

export function formatElapsedSeconds(seconds: number): string {
  const totalSeconds = Math.round(seconds)
  if (totalSeconds < 60) return `${totalSeconds}s`
  const minutes = Math.floor(totalSeconds / 60)
  const remainder = totalSeconds % 60
  if (minutes < 60) return `${minutes}m${remainder}s`
  return `${Math.floor(minutes / 60)}h${minutes % 60}m${remainder}s`
}

export function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return '计算中'
  if (ms < 1000) return `${ms}ms`
  const seconds = Math.round(ms / 100) / 10
  if (seconds < 60) return `${seconds.toFixed(1)}s`
  return formatElapsedSeconds(ms / 1000)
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

const TASK_CONTEXT_SECTION_LABELS = new Map([
  ['spec', '产品需求'],
  ['plan', '技术方案'],
  ['acs', '验收标准'],
  ['decisions', '已拍板决策'],
  ['all', '全部上下文'],
])

const READ_RULE_TOOL = /(?:^|__|[/:])read_rule$/

function formatTaskContextArgs(inputObj: Record<string, unknown> | null): string {
  const section = typeof inputObj?.section === 'string' ? inputObj.section.trim() : ''
  const label = TASK_CONTEXT_SECTION_LABELS.get(section) ?? (section || '任务上下文')
  return Array.isArray(inputObj?.acIds) && inputObj.acIds.length > 0
    ? `${label} · ${inputObj.acIds.length} 条 AC`
    : label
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
        const inputObj =
          p.input && typeof p.input === 'object' ? (p.input as Record<string, unknown>) : null
        // Humanize internal built-in MCP discovery & Gate submissions instead of dumping raw JSON.
        if (toolName === 'ToolSearch' || toolName === 'tool_search') {
          const rawNames = JSON.stringify(inputObj ?? '')
          if (rawNames.includes('agentplatform-gate')) {
            return { label: '加载门禁工具', text: '准备提交结构化阶段草案…', kind: 'system' }
          }
          return { label: '查找工具', text: rawNames.slice(0, 120), kind: 'tool_call' }
        }
        if (toolName.includes('submit_clarify_result')) {
          return { label: '更新产品草案', text: '提交最新需求理解、功能边界与验收场景', kind: 'gate_submit' }
        }
        if (toolName.includes('submit_plan_result')) {
          return { label: '更新技术方案', text: '提交最新施工步骤、边界与风险评估', kind: 'gate_submit' }
        }
        if (toolName.includes('submit_implement_result')) {
          return { label: '提交编码摘要', text: '提交本轮代码改动范围与说明', kind: 'gate_submit' }
        }
        if (toolName.includes('submit_review_result')) {
          return { label: '提交审查结论', text: '提交代码审查结论与验收核对', kind: 'gate_submit' }
        }
        if (toolName.includes('search_knowledge') || toolName.includes('read_knowledge')) {
          const q = String(inputObj?.query ?? inputObj?.id ?? '').trim()
          return { label: '查阅知识库', text: q || '按需检索团队经验条目', kind: 'tool_call' }
        }
        if (toolName.includes('list_skills')) {
          const q = String(inputObj?.query ?? '').trim()
          return { label: '查看平台技能目录', text: q || '列出本步骤可用受控技能', kind: 'tool_call' }
        }
        if (toolName.includes('read_skill')) {
          const slug = String(inputObj?.slug ?? '').trim()
          const relPath = String(inputObj?.path ?? '').trim() || 'SKILL.md'
          const tgt = slug ? `${slug} · ${relPath}` : relPath
          return { label: '读取平台技能', text: tgt, kind: 'tool_call' }
        }
        if (toolName.includes('read_task_context')) {
          return { label: '查阅任务上下文', text: formatTaskContextArgs(inputObj), kind: 'tool_call' }
        }
        if (READ_RULE_TOOL.test(toolName)) {
          return { label: '查阅平台规范参考', text: String(inputObj?.slug ?? '').trim() || 'RULE.md', kind: 'tool_call' }
        }
        // Extract concise human-readable argument for standard file/shell tools.
        let summary = ''
        if (inputObj) {
          const keyVal =
            inputObj.command ??
            inputObj.file_path ??
            inputObj.path ??
            inputObj.pattern ??
            inputObj.query ??
            inputObj.url
          if (typeof keyVal === 'string' && keyVal.trim()) {
            summary = keyVal.trim()
          } else {
            summary = JSON.stringify(inputObj)
          }
        }
        const clipped = summary.length > 180 ? summary.slice(0, 180) + '…' : summary
        return { label: toolName, text: clipped, kind: 'tool_call' }
      }
      case 'tool_result': {
        const out = String(p.output ?? '').trim()
        if (!out) return null
        const toolName = String(p.tool ?? '').trim()
        // Collapse noisy deferred-tool schema responses from ToolSearch / built-in gate MCP.
        if (
          out.includes('Use DeferExecuteTool') ||
          out.includes('mcp__agentplatform-gate__') ||
          toolName === 'ToolSearch'
        ) {
          return { label: '门禁就绪', text: '结构化提交工具已加载完成', kind: 'system' }
        }
        if (toolName.includes('submit_') && out.includes('recorded')) {
          return { label: '草案已保存', text: '结构化结果已校验入库', kind: 'gate_submit' }
        }
        const clipped = out.length > 180 ? out.slice(0, 180) + '…' : out
        return { label: toolName ? `${toolName} 返回` : '工具返回', text: clipped, kind: 'tool_result' }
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
        if (p.event === 'execution_context') {
          const chars = Number(p.promptChars ?? 0)
          const mcps = Array.isArray(p.mcpServers) ? p.mcpServers.length : 0
          return {
            label: '注入上下文',
            text: `提示词 ${chars.toLocaleString()} 字 · MCP ${mcps} 个`,
            kind: 'system',
          }
        }
        if (p.event === 'runtime_init') {
          return { label: 'CLI 初始化', text: '已上报运行时 MCP / 技能 / 工具清单', kind: 'system' }
        }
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

export type ToolCategory =
  | 'read'
  | 'search'
  | 'edit'
  | 'shell'
  | 'knowledge'
  | 'gate'
  | 'platform'
  | 'other'

export interface ExecutionMCPServerSummary {
  name: string
  source?: string
  transport?: string
  status?: string
  command?: string
  args?: string[]
  url?: string
  envKeys?: string[]
  tools?: string[]
  planCatalogEnabled?: boolean
  autoApprove?: boolean
}

export interface ExecutionSkillSummary {
  name: string
  source?: string
  path?: string
  description?: string
  cliLoaded?: boolean
}

export type HarnessEvidenceStatus = 'ok' | 'failed' | 'unknown_rule_compliance' | 'not_read'

export interface HarnessEvidenceLayer {
  status: HarnessEvidenceStatus
  detail?: string
  granularity?: string
}

export interface ExecutionHarnessItem {
  assetId: string
  versionId?: string
  versionNo: number
  kind: 'rule' | 'skill'
  slug: string
  name: string
  scopeProjectId?: string
  contentSha256?: string
  mode?: 'default' | 'pinned'
  fileCount?: number
  channel?: string
  bytes?: number
  sourceLabels?: string[]
  replacedSlugs?: string[]
  selected?: HarnessEvidenceLayer
  prepared?: HarnessEvidenceLayer
  delivered?: HarnessEvidenceLayer
  used?: HarnessEvidenceLayer
}

export interface PromptBreakdown {
  rulesChars?: number
  pinnedSkillsChars?: number
  skillCatalogChars?: number
  taskContextChars?: number
  agentPromptChars?: number
  stageDisciplineChars?: number
  reviewEvidenceChars?: number
  totalChars?: number
  totalBytes?: number
}

export interface ExecutionContextDetail {
  provider?: string
  model?: string
  thinkingLevel?: string
  cwd?: string
  readOnly?: boolean
  noCodeAccess?: boolean
  permissionMode?: string
  resumeSession?: string
  resumedFromAttemptId?: string
  resumedFromAttemptNum?: number
  carriedReworkCount?: number
  disallowedTools?: string[]
  extraArgs?: string[]
  stageKey?: string
  stepKey?: string
  stepName?: string
  sopKey?: string
  sopName?: string
  planNodeKey?: string
  planNodeTitle?: string
  agent?: {
    id?: string
    name?: string
    role?: string
    hasSystemPrompt?: boolean
  }
  mcpServers: ExecutionMCPServerSummary[]
  skills: ExecutionSkillSummary[]
  harnessItems: ExecutionHarnessItem[]
  slashCommands: string[]
  plugins: string[]
  instructionFiles: string[]
  cliTools: string[]
  prompt?: string
  promptChars?: number
  promptBreakdown?: PromptBreakdown
  promptTruncated?: boolean
  hasPromptTemplate?: boolean
  hasPromptOverride?: boolean
}

export interface TimelineStep {
  id: string
  kind: 'context' | 'thinking' | 'tool' | 'milestone'
  title: string
  target?: string
  category?: ToolCategory
  status: 'running' | 'done' | 'error'
  content?: string
  inputDetail?: string
  outputDetail?: string
  durationMs?: number
  contextDetail?: ExecutionContextDetail
}

interface HumanizedTool {
  hidden?: boolean
  category: ToolCategory
  title: string
  target?: string
  inputDetail?: string
}

function shortTargetPath(p: string): string {
  const s = p.trim()
  if (!s) return ''
  const parts = s.split('/').filter(Boolean)
  if (parts.length <= 3) return s
  return `…/${parts.slice(-3).join('/')}`
}

const PLATFORM_TOOL_TITLES: Record<string, string> = {
  project_list: '列出平台项目',
  project_git_status: '查看仓库 Git 状态',
  project_create: '创建项目',
  project_update: '更新项目配置',
  runtime_providers: '探测本机 CLI 工具',
  agent_list: '查看 Agent 列表',
  agent_create: '创建专职 Agent',
  agent_update: '更新 Agent 配置',
  workflow_list: '查看 SOP 模板列表',
  workflow_get: '读取 SOP 模板详情',
  workflow_create: '创建项目专属 SOP',
  workflow_update: '更新 SOP 流程',
  task_list: '查看需求任务列表',
  task_create: '创建 SOP 需求任务',
  run_advance: '推进 SOP 节点',
  run_return_to_implement: '退回编码修复',
  run_diff: '查看代码变更 Diff',
  knowledge_list: '检索知识飞轮',
  knowledge_create: '沉淀经验到知识库',
}

export function cleanToolOutputText(raw: string): string {
  const trimmed = (raw || '').trim()
  if (!trimmed) return ''
  // Unwrap standard MCP array result: [{"type":"text","text":"..."}]
  if (trimmed.startsWith('[') && trimmed.endsWith(']')) {
    try {
      const arr = JSON.parse(trimmed) as Array<{ type?: string; text?: string }>
      if (Array.isArray(arr) && arr.length > 0 && typeof arr[0]?.text === 'string') {
        const joined = arr
          .map((item) => item?.text ?? '')
          .filter(Boolean)
          .join('\n')
        if (joined) return cleanToolOutputText(joined)
      }
    } catch {
      // ignore non-JSON array
    }
  }
  // Unwrap plain JSON string literal
  if (trimmed.startsWith('"') && trimmed.endsWith('"')) {
    try {
      const s = JSON.parse(trimmed)
      if (typeof s === 'string') return s.trim()
    } catch {
      // ignore
    }
  }
  // Strip internal __PLATFORM_ACTION__ trailer if still attached
  const markerIdx = trimmed.indexOf('__PLATFORM_ACTION__:')
  const withoutMarker = markerIdx >= 0 ? trimmed.slice(0, markerIdx) : trimmed
  return withoutMarker
    .replace(/<system-reminder\b[\s\S]*?<\/system-reminder>/gi, '')
    .trim()
}

function displayShellCommand(raw: string): string {
  const cmd = raw.trim()
  const wrapped = cmd.match(/^(?:\/bin\/)?(?:zsh|bash|sh)\s+-l?c\s+(["'])([\s\S]*)\1$/i)
  return (wrapped?.[2] || cmd).trim()
}

const EMBEDDED_TOOL_NAMES: Record<string, string> = {
  read: 'Read',
  view: 'View',
  edit: 'Edit',
  write: 'Write',
  multiedit: 'MultiEdit',
  notebookedit: 'NotebookEdit',
  bash: 'Bash',
  powershell: 'PowerShell',
  grep: 'Grep',
  glob: 'Glob',
  ls: 'LS',
}

function stripEmbeddedTarget(raw: string): string {
  let target = (raw || '').trim()
  if (!target) return ''
  target = target.replace(/^[:：\-\s]+/, '')
  target = target.replace(/`/g, '')
  target = target.replace(/\s*\(\s*\d+\s*-\s*\d+\s*\)\s*$/, '')
  target = target.replace(/\s+lines?\s+\d+\s*-\s*\d+\s*$/i, '')
  return target.replace(/\s+/g, ' ').trim()
}

function deriveEmbeddedToolCall(rawTool: string): { toolName: string; target?: string } | null {
  const trimmed = (rawTool || '').trim()
  if (!trimmed) return null

  const verbMatch = trimmed.match(
    /^(read|view|edit|write|multiedit|notebookedit|bash|powershell|grep|glob|ls)\b\s*[:：-]?\s*(.+)$/is,
  )
  if (verbMatch) {
    const toolName = EMBEDDED_TOOL_NAMES[verbMatch[1].toLowerCase()]
    const target = stripEmbeddedTarget(verbMatch[2] ?? '')
    return { toolName, target: target || undefined }
  }

  const unwrapped = trimmed.replace(/^`+|`+$/g, '').trim()
  if (
    /^(mvn|gradle|pnpm|npm|npx|yarn|bun|go|git|python3?|pytest|node|deno|cargo|dotnet|make|cmake|docker|kubectl|curl|cd|ls|cat|sed|awk|rg|grep|find|sh|bash|zsh)\b/i.test(
      unwrapped,
    )
  ) {
    return { toolName: 'Bash', target: stripEmbeddedTarget(unwrapped) || undefined }
  }
  return null
}

function withEmbeddedToolInput(
  toolName: string,
  target: string | undefined,
  inputObj: Record<string, unknown> | null,
): Record<string, unknown> | null {
  if (!target) return inputObj
  const next: Record<string, unknown> = { ...(inputObj ?? {}) }
  if (toolName === 'Bash' || toolName === 'PowerShell') {
    if (!next.command && !next.CommandLine) next.command = target
    return next
  }
  if (
    toolName === 'Read' ||
    toolName === 'View' ||
    toolName === 'Edit' ||
    toolName === 'Write' ||
    toolName === 'MultiEdit' ||
    toolName === 'NotebookEdit'
  ) {
    if (!next.file_path && !next.path && !next.AbsolutePath && !next.TargetFile) {
      next.file_path = target
    }
    return next
  }
  if (toolName === 'Grep' || toolName === 'Glob' || toolName === 'LS') {
    if (!next.pattern && !next.path && !next.Query && !next.glob && !next.Pattern) {
      next.pattern = target
    }
  }
  return next
}

function objectOrNull(value: unknown): Record<string, unknown> | null {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null
}

export function unwrapAndHumanizeTool(rawTool: string, rawInput: unknown): HumanizedTool {
  let toolName = (rawTool || '').trim() || 'tool'
  let inputObj = objectOrNull(rawInput)

  // Unwrap CodeBuddy / Claude deferred-execution wrapper so users see the real tool!
  if (toolName === 'DeferExecuteTool' && inputObj) {
    const innerTool =
      (typeof inputObj.toolName === 'string' && inputObj.toolName) ||
      (typeof inputObj.tool_name === 'string' && inputObj.tool_name) ||
      ''
    if (innerTool) {
      toolName = innerTool.trim()
      const innerParams = inputObj.params ?? inputObj.arguments ?? inputObj.input
      if (innerParams && typeof innerParams === 'object') {
        inputObj = innerParams as Record<string, unknown>
      } else {
        inputObj = null
      }
    }
  }

  if (inputObj) {
    const nestedToolName =
      (typeof inputObj.toolName === 'string' && inputObj.toolName) ||
      (typeof inputObj.tool_name === 'string' && inputObj.tool_name) ||
      ''
    if (nestedToolName && nestedToolName.trim() === toolName) {
      const nested = objectOrNull(inputObj.params ?? inputObj.arguments ?? inputObj.input)
      if (nested) inputObj = nested
    } else {
      const keys = Object.keys(inputObj)
      const nested = objectOrNull(inputObj.arguments ?? inputObj.params)
      if (
        nested &&
        keys.length > 0 &&
        keys.every((key) => key === 'server' || key === 'arguments' || key === 'params')
      ) {
        inputObj = nested
      }
    }
  }

  // Some ACP providers put the effective command/path into the tool label itself
  // (for example `Edit `/abs/file.ts`` or `Read /abs/file.ts (10 - 80)`).
  // Recover the canonical verb before display so the row never falls back to a
  // 150-character title that squeezes the target into a one-character column.
  const embedded = deriveEmbeddedToolCall(toolName)
  if (embedded) {
    toolName = embedded.toolName
    inputObj = withEmbeddedToolInput(toolName, embedded.target, inputObj)
  }

  // Strip mcp__server__ prefix cleanly
  const lower = toolName.toLowerCase()
  const baseName = toolName.includes('__') ? toolName.split('__').pop() || toolName : toolName

  if (baseName === 'ToolSearch' || baseName === 'tool_search') {
    const serialized = JSON.stringify(inputObj ?? '')
    if (serialized.includes('agentplatform-gate')) {
      return { hidden: true, category: 'gate', title: '加载门禁工具' }
    }
    return {
      category: 'search',
      title: '按需加载工具',
      target: String(inputObj?.query ?? '').trim() || undefined,
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }

  if (baseName === 'submit_clarify_result') {
    return { category: 'gate', title: '更新产品需求草案' }
  }
  if (baseName === 'submit_plan_result') {
    return { category: 'gate', title: '提交技术施工方案' }
  }
  if (baseName === 'submit_implement_result') {
    return { category: 'gate', title: '提交编码改动摘要' }
  }
  if (baseName === 'submit_review_result') {
    return { category: 'gate', title: '提交代码审查结论' }
  }
  if (baseName === 'submit_distill_result') {
    return { category: 'gate', title: '沉淀交付经验候选' }
  }
  if (baseName === 'search_knowledge' || baseName === 'read_knowledge') {
    const q = String(inputObj?.query ?? inputObj?.id ?? '').trim()
    return {
      category: 'knowledge',
      title: baseName === 'search_knowledge' ? '检索项目知识库' : '展开知识条目详情',
      target: q || undefined,
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }
  if (baseName === 'list_skills') {
    const q = String(inputObj?.query ?? '').trim()
    return {
      category: 'knowledge',
      title: '查看平台技能目录',
      target: q || undefined,
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }
  if (baseName === 'read_skill') {
    const slug = String(inputObj?.slug ?? '').trim()
    const relPath = String(inputObj?.path ?? '').trim() || 'SKILL.md'
    return {
      category: 'knowledge',
      title: '读取平台技能',
      target: slug ? `${slug} · ${relPath}` : relPath,
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }
  if (baseName === 'read_task_context') {
    return {
      category: 'knowledge',
      title: '查阅任务上下文',
      target: formatTaskContextArgs(inputObj),
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }
  if (READ_RULE_TOOL.test(toolName)) {
    return {
      category: 'knowledge',
      title: '查阅平台规范参考',
      target: String(inputObj?.slug ?? '').trim() || 'RULE.md',
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }

  if (lower.includes('agentplatform-copilot') || PLATFORM_TOOL_TITLES[baseName]) {
    const tgt = String(
      inputObj?.name ?? inputObj?.title ?? inputObj?.id ?? inputObj?.projectId ?? '',
    ).trim()
    return {
      category: 'platform',
      title: PLATFORM_TOOL_TITLES[baseName] ?? `平台操作：${baseName}`,
      target: tgt || undefined,
      inputDetail: inputObj ? JSON.stringify(inputObj, null, 2) : undefined,
    }
  }

  const inputDetail =
    inputObj && Object.keys(inputObj).length > 0 ? JSON.stringify(inputObj, null, 2) : undefined

  if (
    baseName === 'Read' ||
    baseName === 'View' ||
    baseName === 'read_file' ||
    baseName === 'view_file'
  ) {
    const fp = String(inputObj?.file_path ?? inputObj?.path ?? inputObj?.AbsolutePath ?? '')
    return {
      category: 'read',
      title: '读取文件',
      target: shortTargetPath(fp) || undefined,
      inputDetail,
    }
  }

  if (
    baseName === 'Grep' ||
    baseName === 'Glob' ||
    baseName === 'LS' ||
    baseName === 'find_by_name' ||
    baseName === 'grep_search' ||
    baseName === 'list_dir'
  ) {
    const q = String(
      inputObj?.pattern ??
        inputObj?.Query ??
        inputObj?.glob ??
        inputObj?.Pattern ??
        inputObj?.path ??
        inputObj?.DirectoryPath ??
        '',
    )
    return {
      category: 'search',
      title: baseName === 'LS' || baseName === 'list_dir' ? '浏览目录' : '检索代码',
      target: q.trim() || undefined,
      inputDetail,
    }
  }

  if (
    baseName === 'Edit' ||
    baseName === 'Write' ||
    baseName === 'MultiEdit' ||
    baseName === 'NotebookEdit' ||
    baseName === 'patch_apply' ||
    baseName === 'write_to_file' ||
    baseName === 'replace_file_content'
  ) {
    const fp = String(inputObj?.file_path ?? inputObj?.path ?? inputObj?.TargetFile ?? '')
    return {
      category: 'edit',
      title: baseName === 'Write' || baseName === 'write_to_file' ? '写入文件' : '编辑文件',
      target: shortTargetPath(fp) || undefined,
      inputDetail,
    }
  }

  if (baseName === 'TaskCreate' || baseName === 'TaskUpdate' || baseName === 'TaskList' || baseName === 'TaskGet') {
    const target = String(
      inputObj?.subject ?? inputObj?.activeForm ?? inputObj?.taskId ?? inputObj?.status ?? '',
    ).trim()
    const title =
      baseName === 'TaskCreate'
        ? '创建执行待办'
        : baseName === 'TaskUpdate'
          ? '更新执行待办'
          : baseName === 'TaskGet'
            ? '查看待办详情'
            : '查看执行待办'
    return { category: 'other', title, target: target || undefined, inputDetail }
  }

  if (
    baseName === 'Bash' ||
    baseName === 'PowerShell' ||
    baseName === 'shell' ||
    baseName === 'Shell' ||
    baseName === 'bash' ||
    baseName === 'exec_command' ||
    baseName === 'run_command'
  ) {
    const cmd = displayShellCommand(String(inputObj?.command ?? inputObj?.CommandLine ?? ''))
    return {
      category: 'shell',
      title: '执行命令',
      target: cmd ? (cmd.length > 90 ? cmd.slice(0, 90) + '…' : cmd) : undefined,
      inputDetail,
    }
  }

  let fallbackTarget = ''
  if (inputObj) {
    const scalar =
      inputObj.command ??
      inputObj.file_path ??
      inputObj.path ??
      inputObj.pattern ??
      inputObj.query ??
      inputObj.url ??
      inputObj.id ??
      inputObj.name
    if (typeof scalar === 'string' && scalar.trim()) {
      fallbackTarget = scalar.trim()
    }
  }
  return {
    category: 'other',
    title: baseName,
    target: fallbackTarget || undefined,
    inputDetail,
  }
}

function parseTimestampMs(iso?: string): number {
  if (!iso) return 0
  const t = new Date(iso).getTime()
  return Number.isNaN(t) ? 0 : t
}

export function buildTimelineFromAttemptEvents(
  events: AttemptEvent[],
  isRunning: boolean,
): TimelineStep[] {
  const steps: TimelineStep[] = []
  const hiddenCallIds = new Set<string>()
  const toolIdxByCallId = new Map<string, number>()
  const thinkStartByStepId = new Map<string, number>()
  const toolStartByCallId = new Map<string, number>()
  let lastThinkSeqEnd = 0

  const closeOpenThinking = (endMs: number) => {
    for (let i = steps.length - 1; i >= 0; i--) {
      if (steps[i].kind === 'thinking' && steps[i].status === 'running') {
        steps[i].status = 'done'
        const t0 = thinkStartByStepId.get(steps[i].id) ?? lastThinkSeqEnd
        if (t0 > 0 && endMs >= t0) {
          steps[i].durationMs = endMs - t0
        }
      }
    }
  }

  let contextStep: TimelineStep | null = null
  const ensureContextStep = (): ExecutionContextDetail => {
    if (!contextStep) {
      contextStep = {
        id: 'execution-context',
        kind: 'context',
        title: '执行上下文',
        status: 'done',
        contextDetail: {
          mcpServers: [],
          skills: [],
          harnessItems: [],
          slashCommands: [],
          plugins: [],
          instructionFiles: [],
          cliTools: [],
        },
      }
      steps.unshift(contextStep)
      // Keep tool call index references aligned if contextStep was inserted after tools existed.
      for (const [cid, idx] of toolIdxByCallId.entries()) {
        toolIdxByCallId.set(cid, idx + 1)
      }
    }
    return contextStep.contextDetail!
  }

  const pushUniqueStr = (arr: string[], val: unknown) => {
    if (typeof val !== 'string') return
    const trimmed = val.trim()
    if (trimmed && !arr.includes(trimmed)) {
      arr.push(trimmed)
    }
  }

  const mergeMCPServer = (
    detail: ExecutionContextDetail,
    incoming: Record<string, unknown>,
  ) => {
    const name = typeof incoming.name === 'string' ? incoming.name.trim() : ''
    if (!name) return
    const existing = detail.mcpServers.find((m) => m.name === name)
    const strArr = (v: unknown): string[] | undefined =>
      Array.isArray(v)
        ? v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
        : undefined
    if (existing) {
      if (typeof incoming.status === 'string' && incoming.status.trim()) {
        existing.status = incoming.status.trim()
      }
      if (!existing.source && typeof incoming.source === 'string') {
        existing.source = incoming.source
      }
      if (!existing.transport && typeof incoming.transport === 'string') {
        existing.transport = incoming.transport
      }
      if (!existing.command && typeof incoming.command === 'string') {
        existing.command = incoming.command
      }
      if (!existing.args && Array.isArray(incoming.args)) {
        existing.args = strArr(incoming.args)
      }
      if (!existing.tools && Array.isArray(incoming.tools)) {
        existing.tools = strArr(incoming.tools)
      }
      if (!existing.envKeys && Array.isArray(incoming.envKeys)) {
        existing.envKeys = strArr(incoming.envKeys)
      }
      if (incoming.autoApprove) existing.autoApprove = true
      if (incoming.planCatalogEnabled) existing.planCatalogEnabled = true
      return
    }
    detail.mcpServers.push({
      name,
      source: typeof incoming.source === 'string' ? incoming.source : undefined,
      transport: typeof incoming.transport === 'string' ? incoming.transport : undefined,
      status: typeof incoming.status === 'string' ? incoming.status : undefined,
      command: typeof incoming.command === 'string' ? incoming.command : undefined,
      args: strArr(incoming.args),
      url: typeof incoming.url === 'string' ? incoming.url : undefined,
      envKeys: strArr(incoming.envKeys),
      tools: strArr(incoming.tools),
      planCatalogEnabled: Boolean(incoming.planCatalogEnabled),
      autoApprove: Boolean(incoming.autoApprove),
    })
  }

  const mergeSkill = (detail: ExecutionContextDetail, incoming: Record<string, unknown>) => {
    const name = typeof incoming.name === 'string' ? incoming.name.trim() : ''
    if (!name) return
    const path = typeof incoming.path === 'string' ? incoming.path.trim() : undefined
    const source = typeof incoming.source === 'string' ? incoming.source.trim() : undefined
    const description =
      typeof incoming.description === 'string' ? incoming.description.trim() : undefined
    const existing = detail.skills.find(
      (s) => s.name === name && (!path || !s.path || s.path === path),
    )
    if (existing) {
      if (source === 'cli') existing.cliLoaded = true
      if (!existing.path && path) existing.path = path
      if (!existing.description && description) existing.description = description
      if (source && source !== 'cli') existing.source = source
      return
    }
    detail.skills.push({
      name,
      source: source || 'workspace',
      path,
      description,
      cliLoaded: source === 'cli',
    })
  }

  const mergeHarnessItem = (
    detail: ExecutionContextDetail,
    incoming: Record<string, unknown>,
    evidenceLayer?: string,
  ) => {
    const assetId = typeof incoming.assetId === 'string' ? incoming.assetId.trim() : ''
    const slug = typeof incoming.slug === 'string' ? incoming.slug.trim() : ''
    const versionId =
      typeof incoming.versionId === 'string' && incoming.versionId.trim()
        ? incoming.versionId.trim()
        : undefined
    if (!assetId && !slug) return
    const strList = (v: unknown): string[] | undefined => {
      if (!Array.isArray(v)) return undefined
      const arr = v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
      return arr.length > 0 ? arr : undefined
    }
    const existing = detail.harnessItems.find(
      (h) =>
        (assetId &&
          h.assetId === assetId &&
          (!versionId || !h.versionId || h.versionId === versionId)) ||
        (!assetId && slug && h.slug === slug),
    )
    const kind = incoming.kind === 'skill' ? 'skill' : 'rule'
    const versionNo = typeof incoming.versionNo === 'number' ? incoming.versionNo : 0
    const mode = incoming.mode === 'pinned' ? 'pinned' : 'default'
    const scopeProjectId =
      typeof incoming.scopeProjectId === 'string' ? incoming.scopeProjectId.trim() : undefined
    const contentSha256 =
      typeof incoming.contentSha256 === 'string' ? incoming.contentSha256.trim() : undefined
    const fileCount =
      typeof incoming.fileCount === 'number' && incoming.fileCount > 0
        ? incoming.fileCount
        : undefined
    const channel = typeof incoming.channel === 'string' ? incoming.channel.trim() : undefined
    const bytes = typeof incoming.bytes === 'number' ? incoming.bytes : undefined
    const sourceLabels = strList(incoming.sourceLabels)
    const replacedSlugs = strList(incoming.replacedSlugs)

    let target = existing
    if (!target) {
      target = {
        assetId: assetId || slug,
        versionId,
        versionNo,
        kind,
        slug: slug || assetId,
        name:
          (typeof incoming.name === 'string' && incoming.name.trim()) ||
          slug ||
          assetId,
        scopeProjectId,
        contentSha256,
        mode,
        fileCount,
        channel,
        bytes,
        sourceLabels,
        replacedSlugs,
      }
      detail.harnessItems.push(target)
    } else {
      if (versionId && !target.versionId) target.versionId = versionId
      if (versionNo > 0) target.versionNo = versionNo
      if (typeof incoming.name === 'string' && incoming.name.trim()) target.name = incoming.name.trim()
      if (scopeProjectId !== undefined && !target.scopeProjectId) target.scopeProjectId = scopeProjectId
      if (contentSha256 && !target.contentSha256) target.contentSha256 = contentSha256
      if (incoming.mode === 'pinned' || incoming.mode === 'default') target.mode = mode
      if (fileCount !== undefined) target.fileCount = fileCount
      if (channel) target.channel = channel
      if (bytes !== undefined && bytes > 0) target.bytes = bytes
      if (sourceLabels) target.sourceLabels = sourceLabels
      if (replacedSlugs) target.replacedSlugs = replacedSlugs
    }

    if (
      evidenceLayer === 'selected' ||
      evidenceLayer === 'prepared' ||
      evidenceLayer === 'delivered' ||
      evidenceLayer === 'used'
    ) {
      const rawStatus = typeof incoming.status === 'string' ? incoming.status.trim() : 'ok'
      const status: HarnessEvidenceStatus =
        rawStatus === 'failed'
          ? 'failed'
          : rawStatus === 'unknown_rule_compliance'
            ? 'unknown_rule_compliance'
            : rawStatus === 'not_read'
              ? 'not_read'
              : 'ok'
      const layerDetail = typeof incoming.detail === 'string' ? incoming.detail.trim() : undefined
      const granularity = typeof incoming.granularity === 'string' ? incoming.granularity.trim() : undefined
      target[evidenceLayer] = { status, detail: layerDetail, granularity }
    }
  }

  for (const ev of events) {
    let p: Record<string, unknown> = {}
    try {
      p = JSON.parse(ev.payloadJson) as Record<string, unknown>
    } catch {
      continue
    }
    const evMs = parseTimestampMs(ev.createdAt)

    switch (ev.type) {
      case 'thinking': {
        const chunk = String(p.content ?? '')
        if (!chunk) break
        const last = steps[steps.length - 1]
        if (last && last.kind === 'thinking' && last.status === 'running') {
          last.content = (last.content ?? '') + chunk
          lastThinkSeqEnd = evMs || lastThinkSeqEnd
        } else {
          const initial = chunk.replace(/^[\r\n]+/, '')
          if (!initial.trim()) break
          const id = ev.id || `think-${steps.length}`
          thinkStartByStepId.set(id, evMs)
          lastThinkSeqEnd = evMs
          steps.push({
            id,
            kind: 'thinking',
            title: '思考过程',
            status: 'running',
            content: initial,
          })
        }
        break
      }
      case 'stdout': {
        // Close an open thinking phase once model begins generating output.
        closeOpenThinking(evMs)
        break
      }
      case 'tool_call': {
        closeOpenThinking(evMs)
        const rawTool = String(p.tool ?? '工具')
        const callId = String(p.callId ?? ev.id)
        const hum = unwrapAndHumanizeTool(rawTool, p.input)
        if (hum.hidden) {
          hiddenCallIds.add(callId)
          break
        }
        const idx = steps.length
        toolIdxByCallId.set(callId, idx)
        if (evMs > 0) toolStartByCallId.set(callId, evMs)
        steps.push({
          id: callId,
          kind: 'tool',
          title: hum.title,
          target: hum.target,
          category: hum.category,
          status: 'running',
          inputDetail: hum.inputDetail,
        })
        break
      }
      case 'tool_result': {
        const callId = String(p.callId ?? '')
        if (callId && hiddenCallIds.has(callId)) break
        const rawOut = String(p.output ?? '')
        const cleaned = cleanToolOutputText(rawOut)
        // Also suppress ToolSearch deferred schema payload if unmatched.
        if (cleaned.includes('Use DeferExecuteTool') && cleaned.includes('mcp__agentplatform-gate__')) {
          break
        }
        let targetIdx = callId ? toolIdxByCallId.get(callId) : undefined
        if (targetIdx === undefined) {
          for (let i = steps.length - 1; i >= 0; i--) {
            if (steps[i].kind === 'tool' && steps[i].status === 'running') {
              targetIdx = i
              break
            }
          }
        }
        if (targetIdx !== undefined) {
          const st = steps[targetIdx]
          st.status = 'done'
          if (cleaned) st.outputDetail = cleaned
          const t0 = callId ? toolStartByCallId.get(callId) : 0
          if (t0 && evMs >= t0) {
            st.durationMs = evMs - t0
          }
        }
        break
      }
      case 'gate_retry': {
        closeOpenThinking(evMs)
        steps.push({
          id: ev.id,
          kind: 'milestone',
          title: `自动同会话续跑（第 ${String(p.retry ?? 1)} 次）`,
          target: String(p.reason ?? '').trim() || undefined,
          inputDetail: typeof p.prompt === 'string' && p.prompt.trim() ? p.prompt : undefined,
          status: 'done',
        })
        break
      }
      case 'checker': {
        closeOpenThinking(evMs)
        steps.push({
          id: ev.id,
          kind: 'milestone',
          title: p.passed ? '确定性检查通过' : '确定性检查未通过',
          target: String(p.message ?? '').trim() || undefined,
          status: p.passed ? 'done' : 'error',
        })
        break
      }
      case 'stderr': {
        closeOpenThinking(evMs)
        const errText = String(p.content ?? ev.payloadJson).trim()
        if (errText) {
          steps.push({
            id: ev.id,
            kind: 'milestone',
            title: '执行异常',
            target: errText.length > 160 ? errText.slice(0, 160) + '…' : errText,
            status: 'error',
          })
        }
        break
      }
      case 'system': {
        // Execution injection context MUST be checked BEFORE the generic p.provider/p.status filter!
        if (p.event === 'execution_context') {
          const detail = ensureContextStep()
          if (typeof p.provider === 'string') detail.provider = p.provider
          if (typeof p.model === 'string') detail.model = p.model
          if (typeof p.thinkingLevel === 'string') detail.thinkingLevel = p.thinkingLevel
          if (typeof p.cwd === 'string') detail.cwd = p.cwd
          if (typeof p.readOnly === 'boolean') detail.readOnly = p.readOnly
          if (typeof p.noCodeAccess === 'boolean') detail.noCodeAccess = p.noCodeAccess
          if (typeof p.resumeSession === 'string') detail.resumeSession = p.resumeSession
          if (typeof p.resumedFromAttemptId === 'string') {
            detail.resumedFromAttemptId = p.resumedFromAttemptId
          }
          if (typeof p.resumedFromAttemptNum === 'number') {
            detail.resumedFromAttemptNum = p.resumedFromAttemptNum
          }
          if (typeof p.carriedReworkCount === 'number') {
            detail.carriedReworkCount = p.carriedReworkCount
          }
          if (typeof p.stageKey === 'string') detail.stageKey = p.stageKey
          if (typeof p.stepKey === 'string') detail.stepKey = p.stepKey
          if (typeof p.stepName === 'string') detail.stepName = p.stepName
          if (typeof p.sopKey === 'string') detail.sopKey = p.sopKey
          if (typeof p.sopName === 'string') detail.sopName = p.sopName
          if (typeof p.planNodeKey === 'string') detail.planNodeKey = p.planNodeKey
          if (typeof p.planNodeTitle === 'string') detail.planNodeTitle = p.planNodeTitle
          if (p.agent && typeof p.agent === 'object') {
            const ag = p.agent as Record<string, unknown>
            detail.agent = {
              id: typeof ag.id === 'string' ? ag.id : undefined,
              name: typeof ag.name === 'string' ? ag.name : undefined,
              role: typeof ag.role === 'string' ? ag.role : undefined,
              hasSystemPrompt: Boolean(ag.hasSystemPrompt),
            }
          }
          if (typeof p.hasPromptTemplate === 'boolean') detail.hasPromptTemplate = p.hasPromptTemplate
          if (typeof p.hasPromptOverride === 'boolean') detail.hasPromptOverride = p.hasPromptOverride
          if (typeof p.prompt === 'string') detail.prompt = p.prompt
          if (typeof p.promptChars === 'number') detail.promptChars = p.promptChars
          if (p.promptBreakdown && typeof p.promptBreakdown === 'object') {
            const raw = p.promptBreakdown as Record<string, unknown>
            const breakdown: PromptBreakdown = {}
            for (const key of [
              'rulesChars', 'pinnedSkillsChars', 'skillCatalogChars', 'taskContextChars',
              'agentPromptChars', 'stageDisciplineChars', 'reviewEvidenceChars', 'totalChars', 'totalBytes',
            ] as const) {
              const value = raw[key]
              if (typeof value === 'number' && value > 0) breakdown[key] = value
            }
            detail.promptBreakdown = breakdown
          }
          if (typeof p.promptTruncated === 'boolean') detail.promptTruncated = p.promptTruncated
          if (Array.isArray(p.disallowedTools)) {
            detail.disallowedTools = p.disallowedTools.filter(
              (x): x is string => typeof x === 'string' && x.trim().length > 0,
            )
          }
          if (Array.isArray(p.extraArgs)) {
            detail.extraArgs = p.extraArgs.filter(
              (x): x is string => typeof x === 'string' && x.trim().length > 0,
            )
          }
          if (Array.isArray(p.instructionFiles)) {
            for (const f of p.instructionFiles) pushUniqueStr(detail.instructionFiles, f)
          }
          if (Array.isArray(p.mcpServers)) {
            for (const m of p.mcpServers) {
              if (m && typeof m === 'object') mergeMCPServer(detail, m as Record<string, unknown>)
            }
          }
          if (Array.isArray(p.skills)) {
            for (const s of p.skills) {
              if (s && typeof s === 'object') mergeSkill(detail, s as Record<string, unknown>)
            }
          }
          if (Array.isArray(p.harness)) {
            for (const h of p.harness) {
              if (h && typeof h === 'object') mergeHarnessItem(detail, h as Record<string, unknown>)
            }
          }
          break
        }
        if (p.event === 'runtime_init' && p.runtime && typeof p.runtime === 'object') {
          const rt = p.runtime as Record<string, unknown>
          const detail = ensureContextStep()
          if (
            typeof rt.model === 'string' &&
            rt.model.trim() &&
            (!detail.model || detail.model === '(CLI 默认)')
          ) {
            detail.model = rt.model.trim()
          }
          if (typeof rt.permissionMode === 'string' && rt.permissionMode.trim()) {
            detail.permissionMode = rt.permissionMode.trim()
          }
          if (Array.isArray(rt.tools)) {
            for (const t of rt.tools) pushUniqueStr(detail.cliTools, t)
          }
          if (Array.isArray(rt.slashCommands)) {
            for (const c of rt.slashCommands) pushUniqueStr(detail.slashCommands, c)
          }
          if (Array.isArray(rt.plugins)) {
            for (const pl of rt.plugins) pushUniqueStr(detail.plugins, pl)
          }
          if (Array.isArray(rt.mcpServers)) {
            for (const m of rt.mcpServers) {
              if (m && typeof m === 'object') {
                mergeMCPServer(detail, { ...(m as Record<string, unknown>), source: 'cli' })
              }
            }
          }
          if (Array.isArray(rt.skills)) {
            for (const s of rt.skills) {
              if (s && typeof s === 'object') {
                mergeSkill(detail, { ...(s as Record<string, unknown>), source: 'cli' })
              }
            }
          }
          break
        }
        if (p.event === 'harness_evidence') {
          const detail = ensureContextStep()
          const layer = typeof p.layer === 'string' ? p.layer.trim() : ''
          mergeHarnessItem(detail, p, layer)
          break
        }
        // Keep only high-signal system milestones (knowledge injection hits, fallback notices);
        // drop repetitive status pings and startup boilerplate.
        if (p.event === 'human_takeover_started') {
          const reason = String(p.reason ?? '').trim()
          steps.push({
            id: ev.id,
            kind: 'milestone',
            title: reason ? `人工接手工作区：${reason}` : '人工接手工作区（暂停 AI 执行）',
            status: 'done',
          })
          break
        }
        if (p.event === 'human_handback_submitted') {
          const note = String(p.note ?? '').trim()
          const action = String(p.action ?? '')
          const actionLabel =
            action === 'continue_agent'
              ? '交还让 AI 继续'
              : action === 'refresh_receipt'
                ? '交还并刷新回执'
                : '交还并重审'
          steps.push({
            id: ev.id,
            kind: 'milestone',
            title: note ? `人工${actionLabel}：${note}` : `人工${actionLabel}`,
            status: 'done',
          })
          break
        }
        if (p.event === 'human_steer_submitted') {
          const instruction = String(p.instruction ?? '').trim()
          steps.push({
            id: ev.id,
            kind: 'milestone',
            title: instruction ? `人工中途纠偏：${instruction}` : '人工发送中途纠偏指令',
            status: 'done',
          })
          break
        }
        if (p.event === 'knowledge_injected') {
          const count = Number(p.injectedCount ?? 0)
          if (count > 0) {
            steps.push({
              id: ev.id,
              kind: 'milestone',
              title: `命中并注入 ${count} 条项目经验`,
              status: 'done',
            })
          }
          break
        }
        if (p.event === 'attempt_finished' || p.provider || p.status) {
          break
        }
        const msg = String(p.message ?? '').trim()
        if (msg && !msg.startsWith('正在启动本机')) {
          steps.push({
            id: ev.id,
            kind: 'milestone',
            title: msg,
            status: 'done',
          })
        }
        break
      }
    }
  }

  if (!isRunning) {
    for (const st of steps) {
      if (st.status === 'running') {
        st.status = 'done'
        if (st.kind === 'thinking' && st.durationMs === undefined) {
          const t0 = thinkStartByStepId.get(st.id) ?? 0
          if (t0 > 0 && lastThinkSeqEnd >= t0) {
            st.durationMs = lastThinkSeqEnd - t0
          }
        }
      }
    }
  }
  return steps
}

export function buildTimelineFromChatSteps(
  chatSteps: ChatStep[],
  isRunning: boolean,
): TimelineStep[] {
  const out: TimelineStep[] = []
  for (const cs of chatSteps) {
    if (cs.action) continue
    if (cs.kind === 'thinking') {
      const content = (cs.outputSummary ?? '').trim()
      if (!content && cs.status !== 'running') continue
      out.push({
        id: cs.id,
        kind: 'thinking',
        title: '思考过程',
        status: !isRunning && cs.status === 'running' ? 'done' : (cs.status as TimelineStep['status']),
        content: cs.outputSummary,
        durationMs: cs.durationMs,
      })
      continue
    }

    let parsedInput: unknown = cs.inputSummary
    if (cs.inputSummary && cs.inputSummary.trim().startsWith('{')) {
      try {
        parsedInput = JSON.parse(cs.inputSummary)
      } catch {
        parsedInput = cs.inputSummary
      }
    }
    const hum = unwrapAndHumanizeTool(cs.tool || 'tool', parsedInput)
    if (hum.hidden) continue

    const targetFromInput =
      hum.target ||
      (cs.inputSummary && !cs.inputSummary.trim().startsWith('{')
        ? cs.inputSummary.replace(/^(file_path|path|pattern|command|query|glob):\s*/, '').trim()
        : undefined)

    const outClean = cs.outputSummary ? cleanToolOutputText(cs.outputSummary) : undefined
    out.push({
      id: cs.id,
      kind: 'tool',
      title: hum.title,
      target: targetFromInput,
      category: hum.category,
      status: !isRunning && cs.status === 'running' ? 'done' : (cs.status as TimelineStep['status']),
      inputDetail: hum.inputDetail ?? (cs.inputSummary || undefined),
      outputDetail: outClean || undefined,
      durationMs: cs.durationMs,
    })
  }
  return out
}

export function resolveRecommendedOption(options?: string[], rec?: string): string {
  if (!rec) return ''
  if (options && options.length > 0) {
    const matched = options.find((opt) => matchesRecommended(opt, rec))
    if (matched) return matched
  }
  return rec
}

export type MacroStatusGroup =
  | 'product_confirm'
  | 'dev_handoff'
  | 'needs_action'
  | 'accept_pending'
  | 'running'
  | 'check_failed'
  | 'accepted'
  | 'cancelled'

export interface MacroStatusDisplay {
  label: string
  tone: ToneKind
  group: MacroStatusGroup
  distillSuffix?: string
  distillTone?: ToneKind
}

export function deriveMacroStatus(task: Task, progress?: RunProgress): MacroStatusDisplay {
  const activeStageKey = progress?.activeStageKey ?? task.activeStageKey
  const activeStage = progress?.stages.find((s) => s.key === activeStageKey)
  const activeStageName = activeStage?.name ?? task.activeStageName
  const activeStageStatus = activeStage?.status ?? task.activeStageStatus
  const failedStep =
    activeStage?.steps.find((st) => st.status === 'failed' || st.status === 'blocked') ??
    (activeStage?.activeStepKey
      ? activeStage.steps.find((st) => st.key === activeStage.activeStepKey)
      : undefined)
  const blockedStepName = activeStage
    ? activeStage.steps.length > 1 &&
      failedStep &&
      (failedStep.status === 'failed' || failedStep.status === 'blocked')
      ? failedStep.name
      : undefined
    : task.blockedStepName

  const distillStatus = progress?.distill?.status ?? task.distillStatus
  const distillCandidateCount = progress?.distill?.candidateCount ?? task.distillCandidateCount

  if (task.status === 'cancelled') {
    return { label: '已取消', tone: 'neutral', group: 'cancelled' }
  }

  if (task.status === 'accepted') {
    let distillSuffix: string | undefined
    let distillTone: ToneKind | undefined
    if (distillStatus === 'running') {
      distillSuffix = '知识沉淀中'
      distillTone = 'running'
    } else if (distillStatus === 'failed') {
      distillSuffix = '沉淀失败'
      distillTone = 'neutral'
    } else if (distillStatus === 'succeeded') {
      distillSuffix =
        distillCandidateCount && distillCandidateCount > 0
          ? `已沉淀 ${distillCandidateCount} 条`
          : '已沉淀'
      distillTone = 'success'
    }
    return { label: '已验收通过', tone: 'success', group: 'accepted', distillSuffix, distillTone }
  }

  const stageLabel = activeStageName || (activeStageKey ? getStageLabel(activeStageKey) : '')

  if (activeStageStatus === 'blocked' || activeStageStatus === 'failed') {
    const label =
      blockedStepName && blockedStepName !== stageLabel
        ? `${stageLabel || '当前阶段'} · ${blockedStepName}失败`
        : stageLabel
          ? `${stageLabel}失败`
          : '检查失败'
    return { label, tone: 'danger', group: 'check_failed' }
  }

  if (activeStageStatus === 'waiting_human') {
    if (activeStageKey === 'clarify') {
      return { label: '澄清待拍板', tone: 'warning', group: 'product_confirm' }
    }
    if (activeStageKey === 'plan') {
      return { label: '方案待确认', tone: 'warning', group: 'needs_action' }
    }
    if (activeStageKey === 'implement') {
      return { label: '开发待仲裁', tone: 'warning', group: 'needs_action' }
    }
    if (activeStageKey === 'accept') {
      return { label: '待人工验收', tone: 'warning', group: 'accept_pending' }
    }
    return { label: stageLabel ? `${stageLabel}待确认` : '待你拍板', tone: 'warning', group: 'needs_action' }
  }

  if (activeStageStatus === 'running') {
    if (activeStageKey === 'clarify') {
      return { label: 'AI 澄清中', tone: 'running', group: 'running' }
    }
    if (activeStageKey === 'plan') {
      return { label: '方案生成中', tone: 'running', group: 'running' }
    }
    if (activeStageKey === 'implement') {
      return { label: '开发实现中', tone: 'running', group: 'running' }
    }
    return { label: stageLabel ? `${stageLabel}中` : '运行中', tone: 'running', group: 'running' }
  }

  if (activeStageStatus === 'pending') {
    if (task.status === 'rejected') {
      const rejectGroup = activeStageKey === 'accept' ? 'accept_pending' : 'needs_action'
      return {
        label: stageLabel ? `待返工 · ${stageLabel}` : '已退回返工',
        tone: 'danger',
        group: rejectGroup,
      }
    }
    if ((task.attemptCount ?? 0) === 0 && task.status === 'draft') {
      const draftGroup = activeStageKey === 'accept' ? 'accept_pending' : 'needs_action'
      return { label: '待启动', tone: 'neutral', group: draftGroup }
    }
    if (activeStageKey === 'plan' && task.agreementVersion > 0) {
      return { label: '待发起技术方案', tone: 'warning', group: 'dev_handoff' }
    }
    if (activeStageKey === 'accept') {
      return { label: '待人工验收', tone: 'warning', group: 'accept_pending' }
    }
    if (stageLabel) {
      return {
        label: `待启动 · ${stageLabel}`,
        tone: task.agreementVersion > 0 ? 'warning' : 'neutral',
        group: 'needs_action',
      }
    }
  }

  switch (task.status) {
    case 'clarifying':
      return { label: 'AI 澄清中', tone: 'running', group: 'running' }
    case 'waiting_human':
      return {
        label: '待你拍板',
        tone: 'warning',
        group:
          activeStageKey === 'clarify'
            ? 'product_confirm'
            : activeStageKey === 'accept'
              ? 'accept_pending'
              : 'needs_action',
      }
    case 'planning':
      return { label: `已冻结 v${task.agreementVersion}`, tone: 'success', group: 'dev_handoff' }
    case 'implementing':
      return { label: '开发实现中', tone: 'running', group: 'running' }
    case 'checking':
      return { label: '确定性检查', tone: 'running', group: 'running' }
    case 'reviewing':
      return { label: 'AI 审查中', tone: 'running', group: 'running' }
    case 'accept':
      return { label: '待人工验收', tone: 'warning', group: 'accept_pending' }
    case 'rejected':
      return {
        label: '已退回返工',
        tone: 'danger',
        group: 'needs_action',
      }
    default:
      return {
        label: '待启动',
        tone: 'neutral',
        group: 'needs_action',
      }
  }
}

export function getTaskDisplayStatus(task: Task): { label: string; tone: ToneKind } {
  const { label, tone } = deriveMacroStatus(task)
  return { label, tone }
}

export function getAttemptStatusLabel(status: string): { label: string; tone: ToneKind } {
  switch (status) {
    case 'running':
      return { label: '运行中', tone: 'running' }
    case 'waiting_human':
      return { label: '待拍板', tone: 'warning' }
    case 'succeeded':
      return { label: '已完成', tone: 'success' }
    case 'blocked':
      return { label: '已阻塞', tone: 'danger' }
    case 'failed':
      return { label: '失败', tone: 'danger' }
    case 'skipped':
      return { label: '已跳过', tone: 'neutral' }
    default:
      return { label: '待开始', tone: 'neutral' }
  }
}

export function getPlanNodeStatusLabel(status: string): { label: string; tone: ToneKind } {
  switch (status) {
    case 'running':
      return { label: '执行中', tone: 'running' }
    case 'waiting_human':
      return { label: '待确认', tone: 'warning' }
    case 'succeeded':
      return { label: '已完成', tone: 'success' }
    case 'failed':
      return { label: '失败', tone: 'danger' }
    case 'loop_exhausted':
      return { label: '轮次耗尽', tone: 'danger' }
    case 'skipped':
      return { label: '已跳过', tone: 'neutral' }
    default:
      return { label: '待开始', tone: 'neutral' }
  }
}

export function resolvePlanNodeSopName(
  pn: PlanNodeProgress,
  templates?: StageSOP[],
): string {
  if (pn.sopName?.trim()) return pn.sopName.trim()
  const key = (pn.sopKey || '').trim() || 'default'
  const matched = templates?.find((t) => (t.sopKey || 'default') === key)
  if (matched?.name?.trim()) return matched.name.trim()
  if (pn.isFinalGate || key === '_final_gate') return '项目最终门禁'
  if (pn.sopKey?.trim()) return pn.sopKey.trim()
  return '默认开发实现 SOP'
}

export function formatModelLabel(provider?: string, model?: string): string {
  if (!provider) return '默认模型'
  if (provider === 'import') return '外部导入 (Markdown)'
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
    const raw = JSON.parse(attempt.gatePayloadJson) as Omit<ClarifyDraftPayload, 'acs'> & {
      acs?: Array<string | Partial<import('./types').AcceptanceCriterion>>
    }
    const normalizedAcs = Array.isArray(raw.acs)
      ? raw.acs
          .map((item, idx) => {
            if (typeof item === 'string') {
              const text = item.trim()
              if (!text) return null
              return {
                id: `AC-${idx + 1}`,
                text,
                source: 'inferred',
                confirmed: false,
                addedInVersion: 1,
                updatedInVersion: 1,
              }
            }
            if (!item || !item.text?.trim()) return null
            return {
              id: item.id?.trim() || `AC-${idx + 1}`,
              text: item.text.trim(),
              source: item.source?.trim() || 'original',
              confirmed: Boolean(item.confirmed),
              addedInVersion: item.addedInVersion ?? 1,
              updatedInVersion: item.updatedInVersion ?? 1,
            }
          })
          .filter((x): x is import('./types').AcceptanceCriterion => x !== null)
      : undefined
    return { ...raw, acs: normalizedAcs }
  } catch {
    return null
  }
}

export function resolveClarifyMarkdown(
  draft: ClarifyDraftPayload | null,
  fallbackSymptom?: string,
): string {
  if (draft?.draft_markdown?.trim()) {
    return draft.draft_markdown.trim()
  }
  const sections: string[] = []
  const goal = (draft?.restatement || fallbackSymptom || '').trim()
  if (goal) {
    sections.push(`### 核心目标\n${goal}`)
  }
  const inScope = (draft?.in_scope ?? []).map((s) => s.trim()).filter(Boolean)
  const outScope = (draft?.out_of_scope ?? []).map((s) => s.trim()).filter(Boolean)
  if (inScope.length > 0 || outScope.length > 0) {
    const parts: string[] = ['### 功能边界']
    if (inScope.length > 0) {
      parts.push('**本期要做**\n' + inScope.map((s) => `- ${s}`).join('\n'))
    }
    if (outScope.length > 0) {
      parts.push('**明确不做**\n' + outScope.map((s) => `- ${s}`).join('\n'))
    }
    sections.push(parts.join('\n\n'))
  }
  const stories = (draft?.user_stories ?? []).map((s) => s.trim()).filter(Boolean)
  if (stories.length > 0) {
    sections.push(`### 用户故事\n${stories.map((s) => `- ${s}`).join('\n')}`)
  }
  return sections.join('\n\n')
}

export function resolvePlanMarkdown(draft: PlanPayload | null): string {
  if (!draft) return ''
  if (draft.plan_markdown?.trim()) {
    return draft.plan_markdown.trim()
  }
  const sections: string[] = []
  if (draft.summary?.trim()) {
    sections.push(`### 方案概述\n${draft.summary.trim()}`)
  }
  const conflicts = draft.product_conflicts ?? []
  const boundaries = (draft.technical_boundaries ?? []).map((s) => s.trim()).filter(Boolean)
  if (conflicts.length > 0 || boundaries.length > 0) {
    const lines: string[] = ['### 技术边界与需求冲突']
    for (const c of conflicts) {
      if (!c.product_item && !c.technical_reality) continue
      const suffix = c.tradeoff_suggestion ? `（折中建议：${c.tradeoff_suggestion}）` : ''
      lines.push(`- **需求「${c.product_item}」** ↔ ${c.technical_reality}${suffix}`)
    }
    for (const b of boundaries) {
      lines.push(`- ${b}`)
    }
    sections.push(lines.join('\n'))
  }
  const steps = draft.steps ?? []
  if (steps.length > 0) {
    const lines: string[] = ['### 施工步骤与涉及文件']
    steps.forEach((st, idx) => {
      lines.push(`${idx + 1}. **${st.title}**`)
      if (st.files && st.files.length > 0) {
        lines.push(`   - 涉及文件：${st.files.map((f) => `\`${f}\``).join('、')}`)
      }
      if (st.checkpoint) {
        lines.push(`   - 验证点：${st.checkpoint}`)
      }
    })
    sections.push(lines.join('\n'))
  }
  const upstream = (draft.upstream_samples ?? []).map((s) => s.trim()).filter(Boolean)
  if (upstream.length > 0) {
    sections.push(`### 建议核对的上游/接口样例\n${upstream.map((s) => `- ${s}`).join('\n')}`)
  }
  const risks = (draft.adversarial_self_review ?? []).map((s) => s.trim()).filter(Boolean)
  if (risks.length > 0) {
    sections.push(`### 风险点与自审\n${risks.map((s) => `- ${s}`).join('\n')}`)
  }
  return sections.join('\n\n')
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
  clarify: '需求澄清',
  plan: '技术方案',
  implement: '开发实现',
  check: '确定性检查',
  review: 'AI 审查',
  accept: '人工验收',
  distill: '知识蒸馏',
  custom: '自定义节点',
}

export function getStageLabel(key: string): string {
  return STAGE_LABELS[key] ?? key
}

export function parseImplementPayload(attempt?: NodeAttempt): ImplementPayload | null {
  if (!attempt?.gatePayloadJson) return null
  try {
    return JSON.parse(attempt.gatePayloadJson) as ImplementPayload
  } catch {
    return null
  }
}

export function parseReviewPayload(attempt?: NodeAttempt): ReviewPayload | null {
  if (!attempt?.gatePayloadJson) return null
  try {
    return JSON.parse(attempt.gatePayloadJson) as ReviewPayload
  } catch {
    return null
  }
}

const ANSI_CSI_RE = /\x1b\[[0-9;]*[A-Za-z]/g
const EXCERPT_NOISE_RE =
  /^(WARNING: |OpenJDK .*VM warning|Java HotSpot|.*Mockito is currently self-attaching|\s*-javaagent|\[INFO\] (Download|Progress)|\[ERROR\] (-> \[Help|To see the full|Re-run Maven|For more information|\[Help \d)|\[ERROR\]\s*$)/i
const EXCERPT_SIGNAL_RE =
  /(\[ERROR\]|BUILD FAILURE|<<< (FAILURE|ERROR)!|Tests run:.*(Failures|Errors): [1-9]|^\s*(--- )?FAIL\b|panic:|npm ERR!|error TS\d+|\berror(\[E\d+\])?:|Caused by:|AssertionError|Exception:)/i

export function extractFailureExcerpt(
  stdout = '',
  stderr = '',
  maxLines = 40,
): string {
  const combined = [stdout.trim(), stderr.trim()].filter(Boolean).join('\n')
  if (!combined) return ''

  const lines: string[] = []
  let inSpringReport = false
  for (const raw of combined.split(/\r?\n/)) {
    const clean = raw.replace(ANSI_CSI_RE, '').trimEnd()
    if (/CONDITIONS EVALUATION REPORT/.test(clean)) {
      inSpringReport = true
      continue
    }
    if (
      inSpringReport &&
      /^(\[(INFO|ERROR|WARN)\]|\d{4}-\d{2}-\d{2}|Tests run:)/.test(clean)
    ) {
      inSpringReport = false
    }
    if (inSpringReport || EXCERPT_NOISE_RE.test(clean)) continue
    if (clean !== lines[lines.length - 1]) lines.push(clean)
  }

  const keep = new Set<number>()
  lines.forEach((line, idx) => {
    if (EXCERPT_SIGNAL_RE.test(line)) {
      for (let j = idx - 1; j <= idx + 2; j++) {
        if (lines[j]?.trim()) keep.add(j)
      }
    }
  })

  const picked =
    keep.size > 0
      ? [...keep].sort((a, b) => a - b).map((i) => lines[i])
      : lines.filter((l) => l.trim() !== '').slice(-30)

  if (picked.length <= maxLines) return picked.join('\n')
  if (maxLines < 15) return picked.slice(0, maxLines).join('\n')
  const headLen = 10
  const tailLen = maxLines - headLen - 1
  return [...picked.slice(0, headLen), '…', ...picked.slice(-tailLen)].join('\n')
}

export function formatCheckerFailureForPrompt(report: CheckerReport | null, extraNote?: string): string {
  const sections: string[] = []
  if (extraNote?.trim()) {
    sections.push(extraNote.trim())
  }
  if (report) {
    const failedCmds = (report.commandResults ?? []).filter((c) => !c.passed)
    const cmdBlocks: string[] = []
    for (const cmd of failedCmds) {
      const rawExcerpt = (cmd.excerpt || extractFailureExcerpt(cmd.stdout, cmd.stderr, 35)).trim()
      const capped =
        rawExcerpt.length > 1500 ? `...\n${rawExcerpt.slice(-1500)}` : rawExcerpt
      cmdBlocks.push(
        `- 命令「${cmd.name || cmd.command}」(\`${cmd.command}\`, exit=${cmd.exitCode})${capped ? `:\n${capped}` : ''}`,
      )
    }

    const blockingFindings = (report.diffFindings ?? []).filter((f) => f.severity === 'block')
    const findingBlocks: string[] = blockingFindings.map(
      (f) => `- ${f.file}${f.line ? `:${f.line}` : ''} [${f.ruleName}]: ${f.message}`,
    )

    const TOTAL_BUDGET = 6000
    let used = sections.join('\n').length
    if (cmdBlocks.length > 0) {
      const header = '请优先修复以下失败的项目检查命令：'
      sections.push(header)
      used += header.length + 1
      let omitted = 0
      for (let i = 0; i < cmdBlocks.length; i++) {
        const blk = cmdBlocks[i]
        if (i === 0 || used + blk.length + 120 <= TOTAL_BUDGET) {
          sections.push(blk)
          used += blk.length + 1
        } else {
          omitted = cmdBlocks.length - i
          break
        }
      }
      if (omitted > 0) {
        sections.push(`- （另有 ${omitted} 条失败命令已省略）`)
      }
    }

    if (findingBlocks.length > 0) {
      sections.push('同时修复以下 Diff 红线扫描问题：')
      for (const fb of findingBlocks) {
        if (used + fb.length + 40 > TOTAL_BUDGET && sections.length > 0) {
          sections.push('- （其余红线问题请查看检查报告面板）')
          break
        }
        sections.push(fb)
        used += fb.length + 1
      }
    }
  }
  return sections.join('\n').trim()
}

export function formatReviewIssuesForPrompt(review: ReviewPayload | null, extraNote?: string): string {
  const parts: string[] = []
  if (extraNote?.trim()) {
    parts.push(extraNote.trim())
  }
  if (review) {
    const issues = review.blocking_issues ?? []
    if (issues.length > 0) {
      parts.push('请修复以下异构审查阻塞问题：')
      for (const issue of issues) {
        parts.push(`- ${issue}`)
      }
    } else if (review.review_summary?.trim()) {
      parts.push(`审查结论：${review.review_summary.trim()}`)
    }
  }
  return parts.join('\n').trim()
}

export interface StageSOPAliasUsage {
  stageKey: StageKey
  stageName: string
  stepKey: string
  stepName: string
  stepKind: string
  isOverride: boolean
}

export function collectStageSOPAliasUsages(
  stageSops: ProjectStageSOPItem[],
): Map<string, StageSOPAliasUsage[]> {
  const map = new Map<string, StageSOPAliasUsage[]>()
  for (const item of stageSops) {
    for (const step of item.sop.steps ?? []) {
      if (step.kind === 'check' || step.agentId) continue
      const alias = (step.modelAlias || '').trim()
      if (!alias) continue
      const list = map.get(alias) ?? []
      list.push({
        stageKey: item.stageKey,
        stageName: item.stageName,
        stepKey: step.key,
        stepName: step.name || step.key,
        stepKind: step.kind,
        isOverride: item.isOverride,
      })
      map.set(alias, list)
    }
  }
  return map
}

export function parseDiffPreview(rawJson?: string): string {
  if (!rawJson) return ''
  try {
    const parsed = JSON.parse(rawJson) as { diffPreview?: string }
    return parsed.diffPreview ?? ''
  } catch {
    return ''
  }
}

export interface AliasUsage {
  workflowId: string
  workflowName: string
  projectId?: string
  nodeKey: string
  nodeName: string
  nodeKind: string
}

export function collectWorkflowAliasUsages(workflows: WorkflowTemplate[]): Map<string, AliasUsage[]> {
  const map = new Map<string, AliasUsage[]>()
  for (const wf of workflows) {
    for (const node of wf.nodes ?? []) {
      if (node.kind === 'check' || node.kind === 'accept' || node.agentId) continue
      const alias = (node.modelAlias || '').trim()
      if (!alias) continue
      const list = map.get(alias) ?? []
      list.push({
        workflowId: wf.id,
        workflowName: wf.name,
        projectId: wf.projectId,
        nodeKey: node.key,
        nodeName: node.name,
        nodeKind: node.kind,
      })
      map.set(alias, list)
    }
  }
  return map
}

export function buildProviderOptions(
  providers: ProviderHealth[],
  currentProvider?: string,
): PopoverOption[] {
  const installed = providers.filter((p) => p.available)
  const opts: PopoverOption[] = installed.map((p) => ({
    value: p.provider,
    label: p.label,
    meta: p.models?.length ? `${p.models.length} 模型` : undefined,
    dot: 'ok',
  }))
  const cur = (currentProvider || '').trim()
  if (cur && !installed.some((p) => p.provider === cur)) {
    const known = providers.find((p) => p.provider === cur)
    opts.push({
      value: cur,
      label: known ? known.label : cur,
      meta: '本机未安装',
      dot: 'warn',
    })
  }
  return opts
}

export function buildModelOptions(
  providers: ProviderHealth[],
  providerId: string,
  currentModel?: string,
): PopoverOption[] {
  const prov = providers.find((p) => p.provider === providerId)
  const scanned = prov?.models ?? []
  const opts: PopoverOption[] = [
    {
      value: '',
      label: prov?.defaultModel ? `CLI 默认（${prov.defaultModel}）` : 'CLI 默认模型',
    },
    ...scanned.map((m) => ({
      value: m.id,
      label: m.label || m.id,
      meta: m.isDefault ? 'CLI 默认' : undefined,
    })),
  ]
  const cur = (currentModel || '').trim()
  if (cur && !scanned.some((m) => m.id === cur)) {
    opts.push({
      value: cur,
      label: cur,
      meta: '当前已配',
    })
  }
  return opts
}

export function getThinkingCatalog(
  providers: ProviderHealth[],
  providerId: string,
  modelId?: string,
): { levels: ThinkingLevelOption[]; defaultLevel: string } {
  const prov = providers.find((p) => p.provider === providerId)
  if (!prov) return { levels: [], defaultLevel: '' }
  const targetModel = (modelId || '').trim() || prov.defaultModel || ''
  if (targetModel && prov.models?.length) {
    const matched = prov.models.find((m) => m.id === targetModel)
    if (matched?.thinking?.supportedLevels?.length) {
      return {
        levels: matched.thinking.supportedLevels,
        defaultLevel: matched.thinking.defaultLevel || '',
      }
    }
  }
  if (prov.thinkingLevels?.length) {
    return {
      levels: prov.thinkingLevels,
      defaultLevel: '',
    }
  }
  return { levels: [], defaultLevel: '' }
}

export function buildThinkingOptions(
  providers: ProviderHealth[],
  providerId: string,
  modelId?: string,
  currentLevel?: string,
): PopoverOption[] {
  const { levels, defaultLevel } = getThinkingCatalog(providers, providerId, modelId)
  const cur = (currentLevel || '').trim()
  if (levels.length === 0 && !cur) return []
  const defaultObj = defaultLevel ? levels.find((l) => l.value === defaultLevel) : null
  const opts: PopoverOption[] = [
    {
      value: '',
      label: defaultObj ? `默认（${defaultObj.label}）` : 'CLI 默认',
    },
    ...levels.map((lv) => ({
      value: lv.value,
      label: lv.label || lv.value,
      description: lv.description,
      meta: defaultLevel && lv.value === defaultLevel ? '默认' : undefined,
    })),
  ]
  if (cur && !levels.some((lv) => lv.value === cur)) {
    opts.push({
      value: cur,
      label: cur,
      meta: '当前已配',
    })
  }
  return opts
}

export const MODEL_ALIAS_PRESETS: { value: string; label: string; description: string }[] = [
  {
    value: 'fast',
    label: 'fast · 快速轻量模型',
    description: '适合需求澄清、编排助手、高频问答与轻任务',
  },
  {
    value: 'strong',
    label: 'strong · 深度推理模型',
    description: '适合架构调研、技术方案、复杂排障与实证验证',
  },
  {
    value: 'implementer',
    label: 'implementer · 编码实现模型',
    description: '适合隔离 Worktree 编码、红→绿测试与重构',
  },
  {
    value: 'reviewer',
    label: 'reviewer · 异构审查模型',
    description: '适合双轴代码审查、安全与 DDL 风险核查',
  },
]

export interface AgentEffectiveResolution {
  alias: string
  isLegacyDirect: boolean
  spec?: ModelSpec
  specLabel: string
  ready: boolean
  statusLabel: string
  sourceLabel: string
}

export function resolveAgentEffectiveSpec(
  agent: {
    modelAlias?: string
    provider?: string
    model?: string
    thinkingLevel?: string
  },
  project: Project | null | undefined,
  globalAliases: AliasConfig | null | undefined,
  providers: ProviderHealth[],
  installedProviderSet: Set<string>,
): AgentEffectiveResolution {
  const alias = (agent.modelAlias || '').trim()
  if (!alias && (agent.provider || '').trim()) {
    const legacySpec: ModelSpec = {
      provider: (agent.provider || '').trim(),
      model: (agent.model || '').trim(),
      thinkingLevel: (agent.thinkingLevel || '').trim() || undefined,
    }
    const ready = legacySpec.provider === 'mock' || installedProviderSet.has(legacySpec.provider)
    return {
      alias: '',
      isLegacyDirect: true,
      spec: legacySpec,
      specLabel: formatSpecLabel(legacySpec, providers),
      ready,
      statusLabel: ready ? '已就绪' : 'CLI 未就绪',
      sourceLabel: '此 Agent 直接指定本机 CLI，可改用模型别名',
    }
  }
  if (!alias) {
    return {
      alias: '',
      isLegacyDirect: false,
      specLabel: '未配置',
      ready: false,
      statusLabel: '待配置模型',
      sourceLabel: '尚未选择模型别名',
    }
  }
  const globSpec = globalAliases?.aliases?.[alias]
  const projSpec = project?.modelAliases?.[alias]
  const effSpec = globSpec?.provider ? globSpec : projSpec
  const sourceLabel = globSpec?.provider
    ? '来自「个人设置 → 模型别名映射」'
    : projSpec?.provider
      ? `来自「${project?.name || project?.id}」的历史项目覆盖`
      : '尚未在「个人设置 → 模型别名映射」绑定本地 CLI'

  if (!effSpec?.provider) {
    return {
      alias,
      isLegacyDirect: false,
      specLabel: '未配置',
      ready: false,
      statusLabel: '待配置模型',
      sourceLabel,
    }
  }
  const ready = effSpec.provider === 'mock' || installedProviderSet.has(effSpec.provider)
  return {
    alias,
    isLegacyDirect: false,
    spec: effSpec,
    specLabel: formatSpecLabel(effSpec, providers),
    ready,
    statusLabel: ready ? '已就绪' : 'CLI 未就绪',
    sourceLabel,
  }
}

export function collectAgentAliasUsages(agents: Agent[]): Map<string, Agent[]> {
  const map = new Map<string, Agent[]>()
  for (const ag of agents) {
    const alias = (ag.modelAlias || '').trim()
    if (!alias) continue
    const list = map.get(alias) ?? []
    list.push(ag)
    map.set(alias, list)
  }
  return map
}

export function formatSpecLabel(spec: ModelSpec | undefined, providers: ProviderHealth[]): string {
  if (!spec || !spec.provider) return '未配置'
  const prov = providers.find((p) => p.provider === spec.provider)
  const pLabel = prov?.label || spec.provider
  const base = spec.model ? `${pLabel} · ${spec.model}` : `${pLabel} · 默认模型`
  return spec.thinkingLevel ? `${base} · 思考:${spec.thinkingLevel}` : base
}

export function isStepWaitingForRerun(
  steps: StepProgress[],
  stepIndex: number,
  options?: {
    isRunRunning?: boolean
    parentStatus?: string
    hasWaitingUpstreamPackage?: boolean
  },
): boolean {
  const step = steps[stepIndex]
  if (!step || !step.stale) return false

  // 1. Upstream step inside the same SOP is actively running, blocked/failed, waiting human, or not yet succeeded.
  for (let i = 0; i < stepIndex; i++) {
    const prev = steps[i]
    if (!prev.stale && prev.status !== 'succeeded') {
      return true
    }
  }

  // 2. Owning work package or stage itself is actively running.
  if (options?.parentStatus === 'running') {
    return true
  }

  // 3. Whole package/stage was reset (no fresh progress yet), while run is active or waiting on upstream packages.
  const hasAnyFreshStep = steps.some((s) => !s.stale && s.attemptCount > 0)
  if (!hasAnyFreshStep) {
    if (
      options?.isRunRunning &&
      options?.parentStatus !== 'failed' &&
      options?.parentStatus !== 'blocked' &&
      options?.parentStatus !== 'waiting_human'
    ) {
      return true
    }
    if (options?.hasWaitingUpstreamPackage) {
      return true
    }
  }

  return false
}

const HEADING_LINE_RE = /^\s{0,3}#{1,6}\s+.+/m
const EXPLICIT_GATE_FAILURE_RE =
  /(未写入\s*gate|写入\s*gate\s*失败|未能写入\s*gate|工具要求审批|禁止发起审批|requires approval|approval policy|permission denied|tool is disabled|工具调用失败|无法调用.{0,12}工具|gate.{0,12}(失败|未成功|拒绝|未写入)|mcp.{0,12}(失败|不可用|拒绝|审批))/i
const INTERNAL_GATE_TOOL_NAMES = [
  'submit_clarify_result',
  'submit_plan_result',
  'submit_implement_result',
  'submit_review_result',
  'agentplatform-gate',
  'deferexecutetool',
  'toolsearch',
]
const EXECUTION_STATUS_VERBS = [
  '调用',
  '传入',
  '审批',
  '禁止',
  '失败',
  '未写入',
  '未成功',
  '报错',
  '拒绝',
  'blocked',
  'failed',
  'error',
  'denied',
  'approval',
  'called',
  'invoked',
  'submit',
  'gate',
]

export function isExecutionStatusNote(raw?: string): boolean {
  const trimmed = (raw || '').trim()
  if (!trimmed) return true
  if (HEADING_LINE_RE.test(trimmed)) return false
  const lower = trimmed.toLowerCase()
  if (EXPLICIT_GATE_FAILURE_RE.test(lower)) return true
  const hasInternalTool = INTERNAL_GATE_TOOL_NAMES.some((name) => lower.includes(name))
  if (!hasInternalTool) return false
  return EXECUTION_STATUS_VERBS.some((verb) => lower.includes(verb))
}

export function isInvalidFallbackClarifyDraft(
  draft: ClarifyDraftPayload | null | undefined,
  attempt?: Pick<NodeAttempt, 'resolvedProvider'>,
): boolean {
  if (!draft) return false
  if (attempt?.resolvedProvider === 'import' || draft.imported) return false
  if (!draft.fallback_parsed) return false
  if (
    (draft.acs?.length ?? 0) > 0 ||
    (draft.questions?.length ?? 0) > 0 ||
    (draft.user_stories?.length ?? 0) > 0 ||
    (draft.in_scope?.length ?? 0) > 0 ||
    (draft.out_of_scope?.length ?? 0) > 0
  ) {
    return false
  }
  const text = (draft.draft_markdown || draft.restatement || '').trim()
  return isExecutionStatusNote(text)
}

export function isInvalidFallbackPlanDraft(draft: PlanPayload | null | undefined): boolean {
  if (!draft || !draft.fallback_parsed) return false
  if ((draft.steps?.length ?? 0) > 0 || (draft.questions?.length ?? 0) > 0) {
    return false
  }
  const text = (draft.plan_markdown || draft.summary || '').trim()
  return isExecutionStatusNote(text)
}

export type DecisionBucket = 'decided' | 'dev_to_decide' | 'missing'

export interface ClassifiedDecision {
  record: DecisionRecord
  bucket: DecisionBucket
  badgeLabel: string
  topic: string
}

const MISSING_ANSWER_RE =
  /^(暂缺|待补充|待定|暂无|未知|未提供|缺|待确认|tbd|n\/a|none|null|-|—)$/i
const MISSING_PREFIX_RE = /^(暂缺|待补充|暂无数据|待业务补充)/
const DEV_TO_DECIDE_RE =
  /(后续方案|方案阶段|技术方案|研发决定|研发定夺|开发决定|本轮不定|由技术|交由技术|交由方案|待方案|方案中定|方案时定|方案调研|待技术)/

export function classifyDecisionStatus(decision: DecisionRecord): DecisionBucket {
  const ans = (decision.answer || '').trim()
  if (!ans || MISSING_ANSWER_RE.test(ans) || MISSING_PREFIX_RE.test(ans)) {
    return 'missing'
  }
  if (DEV_TO_DECIDE_RE.test(ans)) {
    return 'dev_to_decide'
  }
  return 'decided'
}

export function getDecisionBucketLabel(bucket: DecisionBucket): string {
  switch (bucket) {
    case 'decided':
      return '产品已选'
    case 'dev_to_decide':
      return '交由方案定夺'
    default:
      return '待补充'
  }
}

export function compactDecisionTopic(prompt: string): string {
  let text = (prompt || '').trim().replace(/[？?]+$/, '')
  if (!text) return ''
  const firstBreak = text.search(/[？?。！!]/)
  if (firstBreak > 0) {
    text = text.slice(0, firstBreak).trim()
  }
  text = text.replace(/（[^）]{14,}）$/g, '').trim()
  if (text.length > 34) {
    return `${text.slice(0, 33)}…`
  }
  return text
}

const TOKEN_STOPWORDS = new Set([
  '的是', '的在', '的和', '的与', '采用', '用哪', '哪种', '种交', '模式', '如何', '何界', '界定',
  '是否', '一并', '并处', '处理', '什么', '请提', '提供', '本次', '本轮', '工作', '方案', '阶段',
  '问题', '情况', '需要', '明确', '以及', '或者', '可以', '进行', '完成', '之后', '然后', '因此',
  '这个', '那个', '怎么', '怎样', '哪些', '如果', '已经', '现在', '目前', '关于', '对于', '相关',
  '业务', '功能', '系统', '用户', '实现', '支持', '处理', '方式', '规则', '边界', '依据', '当前',
  '现状', '策略', '标准', '场景', '提示', '报错', '异常', '返回', '结果',
])

function extractMatchTokens(raw: string): Set<string> {
  const tokens = new Set<string>()
  const text = (raw || '').toLowerCase()
  const asciiMatches = text.match(/[a-z0-9][a-z0-9._-]{1,}/g) ?? []
  for (const tok of asciiMatches) {
    if (tok.length >= 2 && !/^\d+$/.test(tok)) {
      tokens.add(tok)
    }
  }
  const cjkRuns = text.match(/[\u4e00-\u9fff]+/g) ?? []
  for (const run of cjkRuns) {
    if (run.length === 1) continue
    for (let i = 0; i < run.length - 1; i++) {
      const bi = run.slice(i, i + 2)
      if (!TOKEN_STOPWORDS.has(bi)) {
        tokens.add(bi)
      }
    }
  }
  return tokens
}

function scoreExclusiveHits(text: string, exclusiveTokens: string[]): number {
  let hits = 0
  for (const tok of exclusiveTokens) {
    if (text.includes(tok)) hits++
  }
  return hits
}

export function reconcileScenarioWithDecisions(
  acText: string,
  decisions: DecisionRecord[],
): { text: string; superseded?: string; matchedDecisionIndex?: number } {
  const match = acText.match(/要么([^，,、；;。]+)[，,、\s]+要么([^，,、；;。]+)/)
  if (!match || match.index === undefined) {
    return { text: acText }
  }
  const branchA = match[1].trim()
  const branchB = match[2].trim()
  if (!branchA || !branchB) {
    return { text: acText }
  }
  const tokensA = extractMatchTokens(branchA)
  const tokensB = extractMatchTokens(branchB)
  const exclA = [...tokensA].filter((t) => !tokensB.has(t))
  const exclB = [...tokensB].filter((t) => !tokensA.has(t))
  if (exclA.length === 0 || exclB.length === 0) {
    return { text: acText }
  }

  let scoreA = 0
  let scoreB = 0
  let directAnswerHitsA = 0
  let directAnswerHitsB = 0
  let bestDecisionA = -1
  let bestDecisionB = -1
  let bestContribA = 0
  let bestContribB = 0
  let prioritizedA: number | undefined
  let prioritizedB: number | undefined

  decisions.forEach((d, idx) => {
    if (classifyDecisionStatus(d) !== 'decided') return
    const ansLower = (d.answer || '').toLowerCase()
    const promptLower = (d.prompt || '').toLowerCase()
    // A decision can prioritize one option and still mention a separate timeout or gateway action.
    const priority = ansLower.match(/^([^，,；;。]+?)为主(?:[，,；;。]|$)/)?.[1]
    if (priority && !/^(?:不|无需|避免|排除|放弃)/.test(priority)) {
      const priorityHitsA = scoreExclusiveHits(priority, exclA)
      const priorityHitsB = scoreExclusiveHits(priority, exclB)
      if (priorityHitsA >= 2 && priorityHitsB === 0) prioritizedA = idx
      if (priorityHitsB >= 2 && priorityHitsA === 0) prioritizedB = idx
    }
    const ansHitsA = scoreExclusiveHits(ansLower, exclA)
    const ansHitsB = scoreExclusiveHits(ansLower, exclB)
    const promptHitsA = scoreExclusiveHits(promptLower, exclA)
    const promptHitsB = scoreExclusiveHits(promptLower, exclB)

    const contribA = ansHitsA * 2 + promptHitsA
    const contribB = ansHitsB * 2 + promptHitsB
    scoreA += contribA
    scoreB += contribB
    directAnswerHitsA += ansHitsA
    directAnswerHitsB += ansHitsB
    if (contribA > bestContribA) {
      bestContribA = contribA
      bestDecisionA = idx
    }
    if (contribB > bestContribB) {
      bestContribB = contribB
      bestDecisionB = idx
    }
  })

  let chosenBranch = ''
  let superseded = ''
  let matchedDecisionIndex: number | undefined
  if (prioritizedA !== undefined && prioritizedB !== undefined) {
    return { text: acText }
  }
  if (prioritizedA !== undefined || (prioritizedB === undefined && scoreA >= 2 && scoreA >= scoreB * 2 && directAnswerHitsA > 0 && directAnswerHitsB === 0)) {
    chosenBranch = branchA
    superseded = branchB
    matchedDecisionIndex = prioritizedA ?? (bestDecisionA >= 0 ? bestDecisionA : undefined)
  } else if (prioritizedB !== undefined || (scoreB >= 2 && scoreB >= scoreA * 2 && directAnswerHitsB > 0 && directAnswerHitsA === 0)) {
    chosenBranch = branchB
    superseded = branchA
    matchedDecisionIndex = prioritizedB ?? (bestDecisionB >= 0 ? bestDecisionB : undefined)
  } else {
    return { text: acText }
  }

  const replaced =
    acText.slice(0, match.index) +
    chosenBranch +
    acText.slice(match.index + match[0].length)

  return {
    text: replaced.replace(/\s{2,}/g, ' ').trim(),
    superseded,
    matchedDecisionIndex,
  }
}

export interface HandoffDecisionMapping {
  byAcId: Record<string, ClassifiedDecision[]>
  unmatched: ClassifiedDecision[]
  reconciledByAcId: Record<string, { text: string; superseded?: string }>
  summary: {
    decided: number
    devToDecide: number
    missing: number
  }
}

export function mapDecisionsToACs(
  acs: AcceptanceCriterion[],
  decisions: DecisionRecord[],
): HandoffDecisionMapping {
  const byAcId: Record<string, ClassifiedDecision[]> = {}
  const unmatched: ClassifiedDecision[] = []
  const reconciledByAcId: Record<string, { text: string; superseded?: string }> = {}
  const summary = { decided: 0, devToDecide: 0, missing: 0 }

  if (!decisions || decisions.length === 0) {
    return { byAcId, unmatched, reconciledByAcId, summary }
  }

  const resolvedDecisionAcBonus = new Map<number, string>()
  acs.forEach((ac) => {
    const rec = reconcileScenarioWithDecisions(ac.text, decisions)
    if (rec.superseded || rec.text !== ac.text) {
      reconciledByAcId[ac.id] = { text: rec.text, superseded: rec.superseded }
      if (rec.matchedDecisionIndex !== undefined && !resolvedDecisionAcBonus.has(rec.matchedDecisionIndex)) {
        resolvedDecisionAcBonus.set(rec.matchedDecisionIndex, ac.id)
      }
    }
  })

  // Compute IDF across AC tokens so domain-specific terms (e.g. 存储, nginx, 轮询) outweigh generic ones (e.g. 导出).
  const acTokenSets = acs.map((ac) => extractMatchTokens(ac.text))
  const docFreq = new Map<string, number>()
  for (const tokSet of acTokenSets) {
    for (const tok of tokSet) {
      docFreq.set(tok, (docFreq.get(tok) ?? 0) + 1)
    }
  }
  const idf = (tok: string): number => {
    const df = docFreq.get(tok) ?? 0
    return Math.log((acs.length + 1) / (df + 1)) + 0.5
  }

  decisions.forEach((record, dIdx) => {
    const bucket = classifyDecisionStatus(record)
    if (bucket === 'decided') summary.decided++
    else if (bucket === 'dev_to_decide') summary.devToDecide++
    else summary.missing++

    const item: ClassifiedDecision = {
      record,
      bucket,
      badgeLabel: getDecisionBucketLabel(bucket),
      topic: compactDecisionTopic(record.prompt),
    }

    if (acs.length === 0) {
      unmatched.push(item)
      return
    }

    const promptTokens = extractMatchTokens(record.prompt)
    const answerTokens = bucket === 'decided' ? extractMatchTokens(record.answer) : new Set<string>()
    const combinedTokens = new Set([...promptTokens, ...answerTokens])

    let bestAcId = ''
    let bestScore = 0
    let bestOverlapCount = 0

    acs.forEach((ac, acIdx) => {
      const acTokens = acTokenSets[acIdx]
      let score = 0
      let overlapCount = 0
      for (const tok of combinedTokens) {
        if (!acTokens.has(tok)) continue
        overlapCount++
        const weight = answerTokens.has(tok) ? 1.25 : 1
        score += idf(tok) * weight
      }
      if (resolvedDecisionAcBonus.get(dIdx) === ac.id) {
        score += 0.8
      }
      if (score > bestScore) {
        bestScore = score
        bestAcId = ac.id
        bestOverlapCount = overlapCount
      }
    })

    const resolvedThisAc = bestAcId !== '' && resolvedDecisionAcBonus.get(dIdx) === bestAcId
    if (bestAcId && (resolvedThisAc || (bestOverlapCount >= 2 && bestScore >= 1.5))) {
      ;(byAcId[bestAcId] ??= []).push(item)
    } else {
      unmatched.push(item)
    }
  })

  return { byAcId, unmatched, reconciledByAcId, summary }
}

export function parseTaskIdFromLocation(loc: { pathname: string; search: string }): string {
  const pathMatch = loc.pathname.match(/^\/tasks\/([^/?#]+)\/?$/)
  if (pathMatch?.[1]) {
    try {
      return decodeURIComponent(pathMatch[1]).trim()
    } catch {
      return pathMatch[1].trim()
    }
  }
  const params = new URLSearchParams(loc.search || '')
  return (params.get('task') || '').trim()
}

export function buildTaskUrl(taskId: string, origin?: string): string {
  const base =
    origin ?? (typeof window !== 'undefined' ? window.location.origin : '')
  return `${base}/tasks/${encodeURIComponent(taskId)}`
}

function legacyCopyToClipboard(text: string): boolean {
  if (typeof document === 'undefined') return false
  const previousFocus = document.activeElement as HTMLElement | null
  const field = document.createElement('textarea')
  field.value = text
  field.setAttribute('readonly', '')
  field.style.cssText = 'position:fixed;inset-block-start:0;opacity:0;pointer-events:none'
  document.body.append(field)
  field.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    field.remove()
    previousFocus?.focus?.({ preventScroll: true })
  }
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (!text) return false
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // Fall back to execCommand when clipboard permissions or HTTPS context are unavailable.
  }
  return legacyCopyToClipboard(text)
}

export function resolveSteerTargetStep(
  steps: StepProgress[],
  liveStepKey?: string,
): StepProgress | undefined {
  const key = liveStepKey?.trim()
  if (key) {
    const idx = steps.findIndex((s) => s.key === key)
    if (idx >= 0) {
      if (steps[idx].kind === 'agent') return steps[idx]
      for (let i = idx - 1; i >= 0; i--) {
        if (steps[i].kind === 'agent') return steps[i]
      }
    }
  }
  return steps.find((s) => s.kind === 'agent')
}
