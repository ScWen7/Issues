import type {
  Agent,
  AliasConfig,
  Project,
  ProviderHealth,
  StageKey,
  StepKind,
  StepSpec,
} from '../../types'
import {
  formatSpecLabel,
  resolveAgentEffectiveSpec,
} from '../../utils'

export const FIXED_STAGES: { key: StageKey; name: string }[] = [
  { key: 'clarify', name: '需求澄清' },
  { key: 'plan', name: '技术方案' },
  { key: 'implement', name: '开发实现' },
  { key: 'accept', name: '人工验收' },
]

export const DEFAULT_COMMANDS = ['go test ./...', 'npm run build', 'npm test', 'pytest']

export const SOP_KEY_PATTERN = /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$/

export interface DraftStep extends StepSpec {
  _uid: string
}

export interface SOPDraft {
  name: string
  description: string
  whenToUse: string
  targetRepo: string
  steps: DraftStep[]
}

export type InspectorTab = 'step' | 'template'

export type PendingNav =
  | { kind: 'stage'; stageKey: StageKey }
  | { kind: 'template'; sopKey: string }
  | { kind: 'create-template' }

export interface StepBindingInfo {
  subtitle: string
  detail: string
  ready: boolean
  readyLabel: string
}

export interface SOPValidationResult {
  valid: boolean
  sopKeyError?: string
  stepErrors: Record<string, string>
  firstErrorMessage?: string
  firstErrorStepUid?: string
}

let uidCounter = 0

export function createUid(): string {
  uidCounter += 1
  return `step-${Date.now().toString(36)}-${uidCounter}`
}

export function stepKindLabel(kind: StepKind): string {
  switch (kind) {
    case 'check':
      return '检查'
    case 'review':
      return '审查'
    default:
      return 'Agent'
  }
}

export function toDraftSteps(steps: StepSpec[] | undefined): DraftStep[] {
  return (steps ?? []).map((st) => ({
    ...st,
    commands: st.commands ? [...st.commands] : undefined,
    _uid: createUid(),
  }))
}

export function stripDraftUids(steps: DraftStep[]): StepSpec[] {
  return steps.map((st) => {
    const { _uid: _ignored, ...rest } = st
    return rest
  })
}

export function normalizeStepForCompare(step: StepSpec) {
  return {
    key: step.key,
    name: step.name,
    kind: step.kind,
    agentId: step.agentId || '',
    provider: step.provider || '',
    model: step.model || '',
    modelAlias: step.modelAlias || '',
    gateTool: step.gateTool || '',
    promptTemplate: step.promptTemplate || '',
    timeoutMinutes: step.timeoutMinutes ?? 0,
    onFail: step.onFail || '',
    commands: step.commands ?? [],
    bindToCommit: step.bindToCommit ?? false,
  }
}

export function sanitizeStepsForSave(steps: DraftStep[]): StepSpec[] {
  return steps.map(({ _uid: _ignored, ...step }) => {
    const key = step.key.trim()
    const name = step.name.trim()
    if (step.kind === 'check') {
      const commands = (step.commands ?? []).map((c) => c.trim()).filter(Boolean)
      return {
        key,
        name,
        kind: 'check',
        commands,
        ...(step.bindToCommit ? { bindToCommit: true } : {}),
        ...(step.onFail ? { onFail: step.onFail } : {}),
      }
    }
    const agentId = step.agentId?.trim() || undefined
    const provider = step.provider?.trim() || undefined
    const model = step.model?.trim() || undefined
    const modelAlias = step.modelAlias?.trim() || undefined
    const gateTool = step.gateTool?.trim() || undefined
    const promptTemplate = step.promptTemplate?.trim() || undefined
    return {
      key,
      name,
      kind: step.kind,
      ...(agentId ? { agentId } : {}),
      ...(provider ? { provider } : {}),
      ...(model ? { model } : {}),
      ...(modelAlias ? { modelAlias } : {}),
      ...(gateTool ? { gateTool } : {}),
      ...(promptTemplate ? { promptTemplate } : {}),
      ...(step.timeoutMinutes !== undefined && Number.isInteger(step.timeoutMinutes) && step.timeoutMinutes > 0
        ? { timeoutMinutes: Math.trunc(step.timeoutMinutes) }
        : {}),
      ...(step.onFail ? { onFail: step.onFail } : {}),
    }
  })
}

export function defaultAliasForStep(
  stageKey: StageKey,
  kind: StepKind,
  projectDefaultAlias?: string,
): string {
  if (kind === 'review') return 'reviewer'
  if (stageKey === 'clarify') return 'fast'
  if (stageKey === 'plan') return 'strong'
  return projectDefaultAlias || 'implementer'
}

export function convertStepKind(
  step: DraftStep,
  nextKind: StepKind,
  stageKey: StageKey,
  projectDefaultAlias?: string,
): DraftStep {
  if (step.kind === nextKind) return step
  if (nextKind === 'check') {
    const existingCmds = (step.commands ?? []).map((c) => c.trim()).filter(Boolean)
    return {
      ...step,
      kind: 'check',
      agentId: undefined,
      modelAlias: undefined,
      promptTemplate: undefined,
      timeoutMinutes: undefined,
      commands: existingCmds.length > 0 ? [...(step.commands ?? [])] : ['go test ./...'],
    }
  }
  const nextAlias =
    step.kind === 'check'
      ? defaultAliasForStep(stageKey, nextKind, projectDefaultAlias)
      : step.modelAlias || defaultAliasForStep(stageKey, nextKind, projectDefaultAlias)
  return {
    ...step,
    kind: nextKind,
    bindToCommit: undefined,
    commands: undefined,
    modelAlias: step.agentId ? step.modelAlias : nextAlias,
  }
}

export function buildNewStep(
  existingSteps: StepSpec[],
  kind: StepKind,
  stageKey: StageKey,
  projectDefaultAlias?: string,
): DraftStep {
  const existing = new Set(existingSteps.map((s) => s.key.trim()))
  const prefix = kind === 'check' ? 'check' : kind === 'review' ? 'review' : 'step'
  let n = 1
  let key = prefix
  while (existing.has(key)) {
    n += 1
    key = `${prefix}-${n}`
  }
  const alias = defaultAliasForStep(stageKey, kind, projectDefaultAlias)

  if (kind === 'check') {
    return {
      _uid: createUid(),
      key,
      name: n > 1 ? `项目检查 ${n}` : '项目检查',
      kind: 'check',
      commands: ['go test ./...'],
      onFail: 'block',
    }
  }
  if (kind === 'review') {
    return {
      _uid: createUid(),
      key,
      name:
        stageKey === 'plan'
          ? '方案架构评审'
          : n > 1
            ? `异构审查 ${n}`
            : '异构审查',
      kind: 'review',
      modelAlias: alias,
      onFail: 'block',
    }
  }
  return {
    _uid: createUid(),
    key,
    name: n > 1 ? `Agent 步骤 ${n}` : '补充处理',
    kind: 'agent',
    modelAlias: alias,
    onFail: 'block',
  }
}

export function resolveStepBinding(
  step: StepSpec,
  agents: Agent[],
  project: Project | null,
  globalAliases: AliasConfig | null,
  providers: ProviderHealth[],
  installedProviderSet: Set<string>,
): StepBindingInfo {
  if (step.kind === 'check') {
    const cmds = (step.commands ?? []).map((c) => c.trim()).filter(Boolean)
    return {
      subtitle: cmds.length > 0 ? `${cmds.length} 条命令 · 隔离 Worktree` : '尚未配置命令 · 隔离 Worktree',
      detail: cmds.length > 0 ? `${cmds.length} 条确定性检查命令` : '至少需配置 1 条检查命令',
      ready: cmds.length > 0,
      readyLabel: cmds.length > 0 ? '失败即阻塞' : '缺少命令',
    }
  }

  if (step.agentId) {
    const agent = agents.find((a) => a.id === step.agentId)
    if (!agent) {
      return {
        subtitle: `Agent · ${step.agentId}`,
        detail: '未找到对应的 Agent 配置',
        ready: false,
        readyLabel: 'Agent 缺失',
      }
    }
    const eff = resolveAgentEffectiveSpec(
      agent,
      project,
      globalAliases,
      providers,
      installedProviderSet,
    )
    if (eff.alias) {
      const compactSpec = eff.spec
        ? eff.spec.model
          ? `${eff.spec.provider}/${eff.spec.model}`
          : eff.spec.provider
        : ''
      return {
        subtitle: compactSpec
          ? `${agent.name} · 模型 ${eff.alias} → ${compactSpec}`
          : `${agent.name} · 模型 ${eff.alias} · ${eff.statusLabel}`,
        detail: `${agent.role ? `${agent.role} · ` : ''}模型 ${eff.alias}（本机：${eff.specLabel}）`,
        ready: eff.ready,
        readyLabel: eff.statusLabel,
      }
    }
    const prov = (agent.provider || '').trim()
    const specText = agent.model ? `${prov}/${agent.model}` : prov || '未配置'
    const ready = Boolean(prov) && (prov === 'mock' || installedProviderSet.has(prov))
    return {
      subtitle: `${agent.name} · ${specText}`,
      detail: agent.role ? `${agent.role}（${specText}）` : specText,
      ready,
      readyLabel: ready ? '已就绪' : 'CLI 未就绪',
    }
  }

  const defaultAlias = project?.defaultModelAlias || globalAliases?.defaultAlias || 'implementer'
  const explicitAlias = (step.modelAlias || '').trim()
  const effectiveAlias = explicitAlias || defaultAlias
  const prefix = explicitAlias ? `模型 ${effectiveAlias}` : `默认模型 ${effectiveAlias}`
  const globSpec = globalAliases?.aliases?.[effectiveAlias]
  const projSpec = project?.modelAliases?.[effectiveAlias]
  const effSpec = globSpec?.provider ? globSpec : projSpec

  if (!effSpec?.provider) {
    return {
      subtitle: `${prefix} · 待配置模型`,
      detail: '尚未在「个人设置 → 模型别名映射」绑定本地 CLI',
      ready: false,
      readyLabel: '待配置模型',
    }
  }

  const compactSpec = effSpec.model ? `${effSpec.provider}/${effSpec.model}` : effSpec.provider
  const ready = effSpec.provider === 'mock' || installedProviderSet.has(effSpec.provider)
  return {
    subtitle: `${prefix} · ${compactSpec}`,
    detail: formatSpecLabel(effSpec, providers),
    ready,
    readyLabel: ready ? '已就绪' : 'CLI 未就绪',
  }
}

export function validateSOPDraft(
  draft: SOPDraft | null,
  opts: { creatingSubSOP: boolean; newSubSOPKey: string; isFinalGate: boolean },
): SOPValidationResult {
  const stepErrors: Record<string, string> = {}
  if (!draft) {
    return { valid: true, stepErrors }
  }

  let sopKeyError: string | undefined
  let firstErrorMessage: string | undefined
  let firstErrorStepUid: string | undefined

  if (opts.creatingSubSOP) {
    const trimmedKey = opts.newSubSOPKey.trim()
    if (!SOP_KEY_PATTERN.test(trimmedKey)) {
      sopKeyError = '模板标识须以字母或数字开头，仅允许字母、数字、_ 或 -，最长 48 字符'
      firstErrorMessage = sopKeyError
    }
  }

  const seenKeys = new Map<string, string>()
  for (const st of draft.steps) {
    const trimmedStepKey = st.key.trim()
    let err = ''

    if (!trimmedStepKey) {
      err = '步骤 Key 不能为空'
    } else if (seenKeys.has(trimmedStepKey)) {
      err = `步骤 Key「${trimmedStepKey}」与前面步骤重复`
    } else {
      seenKeys.set(trimmedStepKey, st._uid)
    }

    if (!err && opts.isFinalGate && st.kind === 'agent') {
      err = '最终门禁（_final_gate）仅支持「检查」或「审查」步骤'
    }

    if (!err && st.kind === 'check') {
      const validCmds = (st.commands ?? []).map((c) => c.trim()).filter(Boolean)
      if (validCmds.length === 0) {
        err = '检查步骤至少需要 1 条非空命令'
      }
    }

    const timeout = st.timeoutMinutes
    if (!err && st.kind !== 'check' && timeout !== undefined && timeout !== 0) {
      if (!Number.isInteger(timeout) || timeout < 1 || timeout > 240) {
        err = '单次尝试超时上限须为 1–240 的整数分钟'
      }
    }

    if (err) {
      stepErrors[st._uid] = err
      if (!firstErrorMessage) {
        firstErrorMessage = `步骤「${st.name || st.key || '未命名'}」：${err}`
      }
      if (!firstErrorStepUid) {
        firstErrorStepUid = st._uid
      }
    }
  }

  return {
    valid: !sopKeyError && Object.keys(stepErrors).length === 0,
    sopKeyError,
    stepErrors,
    firstErrorMessage,
    firstErrorStepUid,
  }
}
