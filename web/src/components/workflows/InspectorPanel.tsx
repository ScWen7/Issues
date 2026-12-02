import { type RefObject, useEffect, useMemo, useState } from 'react'
import {
  AlertCircle,
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  Bot,
  Lock,
  Plus,
  RotateCcw,
  ShieldCheck,
  Terminal,
  Trash2,
  X,
} from 'lucide-react'
import type {
  Agent,
  AliasConfig,
  DeliveryFlow,
  Project,
  ProjectStageSOPItem,
  ProviderHealth,
  StageKey,
  StepKind,
  StepSpec,
} from '../../types'
import { PopoverSelect, type PopoverOption } from '../PopoverSelect'
import {
  DEFAULT_COMMANDS,
  resolveStepBinding,
  stepKindLabel,
  type DraftStep,
  type InspectorTab,
  type SOPDraft,
  type SOPValidationResult,
} from './types'

interface Props {
  project: Project
  selectedFlow?: DeliveryFlow
  selectedStageKey: StageKey
  currentStageName: string
  currentStageItem?: ProjectStageSOPItem
  effectiveSOPKey: string
  isFinalGate: boolean
  creatingSubSOP: boolean
  newSubSOPKey: string
  customizing: boolean
  activeIsServerSaved: boolean
  hasFinalGateSaved: boolean
  draft: SOPDraft | null
  selectedStepUid: string | null
  inspectorTab: InspectorTab
  validation: SOPValidationResult
  confirmReset: boolean
  saving: boolean
  agents: Agent[]
  globalAliases: AliasConfig | null
  providers: ProviderHealth[]
  installedProviderSet: Set<string>
  agentOptions: PopoverOption[]
  aliasSlotOptions: PopoverOption[]
  stepNameInputRef: RefObject<HTMLInputElement | null>
  sopKeyInputRef: RefObject<HTMLInputElement | null>
  isOpenNarrow: boolean
  onCloseNarrow: () => void
  onChangeTab: (tab: InspectorTab) => void
  onChangeNewSubSOPKey: (key: string) => void
  onUpdateDraft: (patch: Partial<SOPDraft>) => void
  onUpdateStep: (stepUid: string, patch: Partial<DraftStep>) => void
  onChangeStepKind: (stepUid: string, nextKind: StepKind) => void
  onMoveStep: (index: number, delta: -1 | 1) => void
  onRemoveStep: (index: number) => void
  onStartCustomizing: () => void
  onEnableFinalGate: () => void
  onSetConfirmReset: (open: boolean) => void
  onConfirmResetDefault: () => void
  onOpenAgents: () => void
  onOpenProjectAliases: () => void
  onOpenPlatformAliases: () => void
}

export function InspectorPanel({
  project,
  selectedFlow,
  selectedStageKey,
  currentStageName,
  currentStageItem,
  effectiveSOPKey,
  isFinalGate,
  creatingSubSOP,
  newSubSOPKey,
  customizing,
  activeIsServerSaved,
  hasFinalGateSaved,
  draft,
  selectedStepUid,
  inspectorTab,
  validation,
  confirmReset,
  saving,
  agents,
  globalAliases,
  providers,
  installedProviderSet,
  agentOptions,
  aliasSlotOptions,
  stepNameInputRef,
  sopKeyInputRef,
  isOpenNarrow,
  onCloseNarrow,
  onChangeTab,
  onChangeNewSubSOPKey,
  onUpdateDraft,
  onUpdateStep,
  onChangeStepKind,
  onMoveStep,
  onRemoveStep,
  onStartCustomizing,
  onEnableFinalGate,
  onSetConfirmReset,
  onConfirmResetDefault,
  onOpenAgents,
  onOpenProjectAliases,
  onOpenPlatformAliases,
}: Props) {
  const [customAliasMode, setCustomAliasMode] = useState(false)
  const [customAliasInput, setCustomAliasInput] = useState('')

  useEffect(() => {
    setCustomAliasMode(false)
  }, [selectedStepUid, effectiveSOPKey, selectedStageKey])

  const isAccept = selectedStageKey === 'accept'
  const isUnenabledFinalGate = isFinalGate && !hasFinalGateSaved && !customizing
  const canEdit = !isAccept && !isUnenabledFinalGate && Boolean(draft)

  const stepIndex = useMemo(() => {
    if (!draft || !selectedStepUid) return 0
    const found = draft.steps.findIndex((s) => s._uid === selectedStepUid)
    return found >= 0 ? found : 0
  }, [draft, selectedStepUid])

  const activeDraftStep = draft?.steps[stepIndex]

  const readonlySteps: StepSpec[] = currentStageItem?.sop.steps ?? []
  const readonlyIndex = useMemo(() => {
    if (!selectedStepUid) return 0
    const idx = readonlySteps.findIndex((s, i) => `ro-${s.key}-${i}` === selectedStepUid)
    return idx >= 0 ? idx : 0
  }, [readonlySteps, selectedStepUid])
  const readonlyStep = readonlySteps[readonlyIndex]

  const repoOptions = useMemo<PopoverOption[]>(() => {
    const opts: PopoverOption[] = [{ value: '', label: '不限定仓库' }]
    for (const r of project.repos ?? []) {
      opts.push({
        value: r.name,
        label: r.name,
        description: r.path,
      })
    }
    return opts
  }, [project.repos])

  const activeStepErr = activeDraftStep ? validation.stepErrors[activeDraftStep._uid] : undefined

  const renderReadonlyStep = (step: StepSpec, idx: number) => {
    const binding = resolveStepBinding(
      step,
      agents,
      project,
      globalAliases,
      providers,
      installedProviderSet,
    )
    const cmds = (step.commands ?? []).map((c) => c.trim()).filter(Boolean)
    const kindClass = step.kind === 'review' ? 'ok' : step.kind === 'check' ? 'info' : 'accent'

    return (
      <div className="sop-inspector-section">
        <div className="sop-inspector-step-head">
          <div className="sop-inspector-step-title-wrap">
            <span className={`sop-card-icon sm kind-${step.kind}`}>
              {step.kind === 'check' ? (
                <Terminal size={13} />
              ) : step.kind === 'review' ? (
                <ShieldCheck size={13} />
              ) : (
                <Bot size={13} />
              )}
            </span>
            <div>
              <div className="sop-inspector-step-title">{step.name || step.key}</div>
              <div className="sop-inspector-step-sub">
                步骤 #{idx + 1} · <code className="mono">{step.key}</code>
              </div>
            </div>
          </div>
          <span className={`tag ${kindClass}`}>{stepKindLabel(step.kind)}</span>
        </div>

        <div className="sop-ro-block">
          <div className="sop-ro-label">执行方式</div>
          <div className="sop-ro-value">
            <span className={`status-dot ${binding.ready ? 'ok' : 'warn'}`} />
            <span>{binding.detail}</span>
          </div>
        </div>

        {step.kind === 'check' ? (
          <div className="sop-ro-block">
            <div className="sop-ro-label">工作区检查命令</div>
            {cmds.length > 0 ? (
              <div className="sop-card-cmd-preview mono">
                {cmds.map((c, cIdx) => (
                  <div key={cIdx} className="sop-card-cmd-line">
                    <span className="sop-card-cmd-prompt">$</span>
                    <span className="sop-card-cmd-text">{c}</span>
                  </div>
                ))}
              </div>
            ) : (
              <div className="muted" style={{ fontSize: 12.5 }}>
                未配置命令
              </div>
            )}
          </div>
        ) : (
          <div className="sop-ro-block">
            <div className="sop-ro-label">
              {step.kind === 'review' ? '审查重点指令' : '步骤附加 Prompt 指令'}
            </div>
            <div className="sop-ro-prompt">
              {(step.promptTemplate || '').trim() || '未额外追加，执行时沿用阶段默认提示词'}
            </div>
          </div>
        )}

        {step.kind !== 'check' && step.timeoutMinutes !== undefined && step.timeoutMinutes > 0 && (
          <div className="sop-ro-block">
            <div className="sop-ro-label">单次尝试超时上限</div>
            <div>
              <span className="tag mono">超时上限 {step.timeoutMinutes}m</span>
            </div>
          </div>
        )}

        <div className="sop-ro-block">
          <div className="sop-ro-label">失败策略</div>
          <div className="muted" style={{ fontSize: 12.5 }}>
            失败即阻塞当前阶段，等待人工排查与处理
          </div>
        </div>

        <div className="sop-inspector-ro-cta">
          <button type="button" className="btn primary sm" onClick={onStartCustomizing}>
            <span>定制此阶段 SOP，开启编辑</span>
          </button>
        </div>
      </div>
    )
  }

  return (
    <aside
      className={`sop-inspector-pane ${isOpenNarrow ? 'drawer-open' : ''}`}
      aria-label="步骤与模板配置面板"
    >
      <div className="sop-inspector-head">
        {isAccept ? (
          <div className="sop-inspector-head-title">
            <Lock size={13} />
            <span>验收机制说明</span>
          </div>
        ) : isUnenabledFinalGate ? (
          <div className="sop-inspector-head-title">
            <ShieldCheck size={13} />
            <span>最终门禁说明</span>
          </div>
        ) : (
          <div className="drawer-mode-tabs sop-inspector-tabs" role="tablist">
            <button
              type="button"
              role="tab"
              aria-selected={inspectorTab === 'step'}
              className={`drawer-mode-tab ${inspectorTab === 'step' ? 'active' : ''}`}
              onClick={() => onChangeTab('step')}
            >
              <span>步骤配置</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={inspectorTab === 'template'}
              className={`drawer-mode-tab ${inspectorTab === 'template' ? 'active' : ''}`}
              onClick={() => onChangeTab('template')}
            >
              <span>模板设置</span>
              {validation.sopKeyError && (
                <span className="sop-tab-err-dot" title={validation.sopKeyError} />
              )}
            </button>
          </div>
        )}

        <button
          type="button"
          className="icon-btn sop-inspector-close"
          title="收起配置面板"
          aria-label="收起配置面板"
          onClick={onCloseNarrow}
        >
          <X size={15} />
        </button>
      </div>

      <div className="sop-inspector-body">
        {isAccept ? (
          <div className="sop-inspector-section">
            <div className="sop-ro-block">
              <div className="sop-ro-label">验收客观依据</div>
              <ul className="sop-accept-list">
                <li>不可变代码快照（Commit SHA 与多仓变更 Diff）</li>
                <li>确定性检查门禁记录（单测 / 构建 / 红线检查）</li>
                <li>已冻结的验收标准（AC）与异构审查结论</li>
              </ul>
            </div>
            {selectedFlow && (
              <div className="sop-ro-block">
                <div className="sop-ro-label">验收后知识沉淀</div>
                <div className="sop-ro-value">
                  <span
                    className={`status-dot ${selectedFlow.distillAfterAccept ? 'ok' : ''}`}
                  />
                  <span>
                    {selectedFlow.distillAfterAccept
                      ? '已开启（验收通过后在独立会话提炼 0–2 条经验候选）'
                      : '未开启'}
                  </span>
                </div>
              </div>
            )}
          </div>
        ) : isUnenabledFinalGate ? (
          <div className="sop-inspector-section">
            <div className="sop-ro-block">
              <div className="sop-ro-label">触发时机</div>
              <p className="muted" style={{ margin: 0, fontSize: 12.5, lineHeight: 1.6 }}>
                当技术方案拆解的所有开发工作包均完成后，平台自动串联执行一次最终门禁，通过后再进入人工验收阶段。
              </p>
            </div>
            <div className="sop-ro-block">
              <div className="sop-ro-label">可用步骤类型</div>
              <p className="muted" style={{ margin: 0, fontSize: 12.5, lineHeight: 1.6 }}>
                仅支持「确定性检查」与「独立审查」，禁止放编码 Agent 修改代码。
              </p>
            </div>
            <div className="sop-inspector-ro-cta">
              <button type="button" className="btn primary sm" onClick={onEnableFinalGate}>
                <span>启用最终门禁</span>
              </button>
            </div>
          </div>
        ) : inspectorTab === 'step' ? (
          !canEdit ? (
            readonlyStep ? (
              renderReadonlyStep(readonlyStep, readonlyIndex)
            ) : (
              <div className="empty-state">请选择左侧流程步骤卡片查看详情</div>
            )
          ) : activeDraftStep && draft ? (
            <div className="sop-inspector-section">
              <div className="sop-inspector-step-head">
                <div className="sop-inspector-step-title-wrap">
                  <span className={`sop-card-icon sm kind-${activeDraftStep.kind}`}>
                    {activeDraftStep.kind === 'check' ? (
                      <Terminal size={13} />
                    ) : activeDraftStep.kind === 'review' ? (
                      <ShieldCheck size={13} />
                    ) : (
                      <Bot size={13} />
                    )}
                  </span>
                  <div className="sop-inspector-step-title">
                    {activeDraftStep.name || activeDraftStep.key || '未命名步骤'}
                  </div>
                </div>

                <div className="sop-step-order-actions">
                  <button
                    type="button"
                    className="icon-btn"
                    disabled={stepIndex === 0}
                    title="上移步骤 (Alt+↑)"
                    onClick={() => onMoveStep(stepIndex, -1)}
                  >
                    <ArrowUp size={13} />
                  </button>
                  <button
                    type="button"
                    className="icon-btn"
                    disabled={stepIndex === draft.steps.length - 1}
                    title="下移步骤 (Alt+↓)"
                    onClick={() => onMoveStep(stepIndex, 1)}
                  >
                    <ArrowDown size={13} />
                  </button>
                  <span className="sop-action-sep" aria-hidden="true" />
                  <button
                    type="button"
                    className="icon-btn danger"
                    disabled={draft.steps.length <= 1}
                    title={draft.steps.length <= 1 ? '至少保留 1 个步骤' : '删除此步骤 (Delete)'}
                    onClick={() => onRemoveStep(stepIndex)}
                  >
                    <Trash2 size={13} />
                  </button>
                </div>
              </div>

              {activeStepErr && (
                <div className="step-inline-notice danger" style={{ margin: 0 }}>
                  <AlertCircle size={13} />
                  <span>{activeStepErr}</span>
                </div>
              )}

              {/* Step Kind Segmented Control */}
              <div className="field-group" style={{ marginBottom: 0 }}>
                <label className="field-label">步骤类型</label>
                <div className="seg-tabs sop-kind-seg" role="radiogroup" aria-label="步骤类型">
                  {(['agent', 'check', 'review'] as StepKind[]).map((kind) => {
                    const disabled = isFinalGate && kind === 'agent'
                    const active = activeDraftStep.kind === kind
                    return (
                      <button
                        key={kind}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        disabled={disabled}
                        title={
                          disabled
                            ? '最终门禁不支持 Agent 步骤'
                            : `切换为${stepKindLabel(kind)}步骤`
                        }
                        className={`seg-tab sop-kind-seg-btn ${active ? 'active' : ''}`}
                        onClick={() => {
                          setCustomAliasMode(false)
                          onChangeStepKind(activeDraftStep._uid, kind)
                        }}
                      >
                        {kind === 'check' ? (
                          <Terminal size={12} />
                        ) : kind === 'review' ? (
                          <ShieldCheck size={12} />
                        ) : (
                          <Bot size={12} />
                        )}
                        <span>{stepKindLabel(kind)}</span>
                      </button>
                    )
                  })}
                </div>
              </div>

              <div className="field-group" style={{ marginBottom: 0 }}>
                <label className="field-label" htmlFor="sop-step-name-input">
                  步骤名称
                </label>
                <input
                  id="sop-step-name-input"
                  ref={stepNameInputRef}
                  className="input"
                  value={activeDraftStep.name}
                  onChange={(e) =>
                    onUpdateStep(activeDraftStep._uid, { name: e.target.value })
                  }
                  placeholder="例如：编码实现 / 单元检查 / 异构审查"
                />
              </div>

              <div className="field-group" style={{ marginBottom: 0 }}>
                <label className="field-label" htmlFor="sop-step-key-input">
                  步骤 Key（模板内唯一）
                </label>
                <input
                  id="sop-step-key-input"
                  className="input mono"
                  value={activeDraftStep.key}
                  onChange={(e) =>
                    onUpdateStep(activeDraftStep._uid, { key: e.target.value })
                  }
                  placeholder="例如：implement / check / review"
                />
              </div>

              {activeDraftStep.kind === 'check' ? (
                <div className="sop-check-editor">
                  <label className="field-label">
                    <input type="checkbox" checked={!!activeDraftStep.bindToCommit}
                      onChange={(e) => onUpdateStep(activeDraftStep._uid, { bindToCommit: e.target.checked })} />
                    提交号变化时重新检查（适用于将提交号写入产物的构建）
                  </label>
                  <div className="field-label-row">
                    <label className="field-label" style={{ margin: 0 }}>
                      工作区检查命令
                    </label>
                    <button
                      type="button"
                      className="btn secondary xs"
                      onClick={() =>
                        onUpdateStep(activeDraftStep._uid, {
                          commands: [...(activeDraftStep.commands ?? []), ''],
                        })
                      }
                    >
                      <Plus size={11} />
                      <span>添加命令</span>
                    </button>
                  </div>

                  <div className="sop-cmd-list">
                    {(activeDraftStep.commands ?? []).map((cmd, cmdIdx) => (
                      <div key={cmdIdx} className="sop-cmd-row">
                        <span className="sop-cmd-idx tabular-nums">{cmdIdx + 1}</span>
                        <input
                          className="input mono"
                          value={cmd}
                          onChange={(e) => {
                            const nextCmds = [...(activeDraftStep.commands ?? [])]
                            nextCmds[cmdIdx] = e.target.value
                            onUpdateStep(activeDraftStep._uid, { commands: nextCmds })
                          }}
                          placeholder="例如：go test ./..."
                        />
                        <button
                          type="button"
                          className="icon-btn danger"
                          disabled={(activeDraftStep.commands?.length ?? 0) <= 1}
                          title="移除命令"
                          onClick={() => {
                            const nextCmds = (activeDraftStep.commands ?? []).filter(
                              (_, i) => i !== cmdIdx,
                            )
                            onUpdateStep(activeDraftStep._uid, { commands: nextCmds })
                          }}
                        >
                          <Trash2 size={13} />
                        </button>
                      </div>
                    ))}
                  </div>

                  <div className="field-hint">
                    每条命令会在仓库根目录通过独立的 <code>sh -c</code> 执行，不会跨行保留目录状态；若需进入子目录构建（如{' '}
                    <code>cd reporthub-table &amp;&amp; pnpm build</code>），请合并在同一行内，保存后对新启动的阶段生效。
                  </div>

                  {(() => {
                    const existingSet = new Set(
                      (activeDraftStep.commands ?? []).map((c) => c.trim()),
                    )
                    const remainingPresets = DEFAULT_COMMANDS.filter((p) => !existingSet.has(p))
                    if (remainingPresets.length === 0) return null
                    return (
                      <div className="sop-cmd-presets">
                        <span className="muted-3" style={{ fontSize: 11 }}>
                          常用预设：
                        </span>
                        {remainingPresets.map((preset) => (
                          <button
                            key={preset}
                            type="button"
                            className="btn ghost xs mono"
                            onClick={() => {
                              const current = (activeDraftStep.commands ?? []).filter((c) =>
                                c.trim(),
                              )
                              onUpdateStep(activeDraftStep._uid, {
                                commands: [...current, preset],
                              })
                            }}
                          >
                            + {preset}
                          </button>
                        ))}
                      </div>
                    )
                  })()}
                </div>
              ) : (
                <>
                  <div className="sop-binding-block">
                    <label className="field-label" style={{ margin: 0 }}>
                      执行方式
                    </label>

                    <div className="seg-tabs sop-kind-seg" role="group" aria-label="执行方式">
                      <button
                        type="button"
                        className={`seg-tab sop-kind-seg-btn ${!activeDraftStep.agentId ? 'active' : ''}`}
                        aria-pressed={!activeDraftStep.agentId}
                        onClick={() => {
                          setCustomAliasMode(false)
                          onUpdateStep(activeDraftStep._uid, { agentId: '' })
                        }}
                      >
                        指定模型
                      </button>
                      <button
                        type="button"
                        className={`seg-tab sop-kind-seg-btn ${activeDraftStep.agentId ? 'active' : ''}`}
                        aria-pressed={Boolean(activeDraftStep.agentId)}
                        disabled={agents.length === 0}
                        title={agents.length === 0 ? '暂无专职 Agent，可在「管理 Agent」中创建' : undefined}
                        onClick={() => {
                          setCustomAliasMode(false)
                          const firstAgent = agents[0]?.id || ''
                          onUpdateStep(activeDraftStep._uid, {
                            agentId: activeDraftStep.agentId || firstAgent,
                          })
                        }}
                      >
                        专职 Agent
                      </button>
                    </div>

                    {activeDraftStep.agentId ? (
                      <PopoverSelect
                        value={activeDraftStep.agentId}
                        options={agentOptions}
                        size="sm"
                        fullWidth
                        searchable={agentOptions.length > 6}
                        onChange={(val) =>
                          onUpdateStep(activeDraftStep._uid, { agentId: val })
                        }
                      />
                    ) : !customAliasMode ? (
                      <div className="sop-alias-select-stack">
                        <PopoverSelect
                          value={activeDraftStep.modelAlias || ''}
                          options={aliasSlotOptions}
                          size="sm"
                          fullWidth
                          onChange={(val) =>
                            onUpdateStep(activeDraftStep._uid, { modelAlias: val })
                          }
                        />
                        <div className="sop-alias-custom-trigger">
                          <button
                            type="button"
                            className="link-btn"
                            onClick={() => {
                              setCustomAliasInput(activeDraftStep.modelAlias || '')
                              setCustomAliasMode(true)
                            }}
                          >
                            自定义模型别名
                          </button>
                        </div>
                      </div>
                    ) : (
                      <div className="sop-alias-custom-row">
                        <input
                          className="input mono"
                          value={customAliasInput}
                          onChange={(e) => setCustomAliasInput(e.target.value)}
                          placeholder="例如 security-reviewer"
                        />
                        <button
                          type="button"
                          className="btn primary xs"
                          onClick={() => {
                            onUpdateStep(activeDraftStep._uid, {
                              modelAlias: customAliasInput.trim(),
                            })
                            setCustomAliasMode(false)
                          }}
                        >
                          确认
                        </button>
                        <button
                          type="button"
                          className="btn ghost xs"
                          onClick={() => setCustomAliasMode(false)}
                        >
                          取消
                        </button>
                      </div>
                    )}

                    {!activeDraftStep.agentId && (
                      <div className="sop-field-hint">
                        团队共用 fast 等模型别名，各自选择本机 CLI 和模型。
                      </div>
                    )}

                    <div className="sop-related-links">
                      <span className="muted-3">相关设置：</span>
                      <button type="button" className="link-btn" onClick={onOpenAgents}>
                        <span>管理 Agent</span>
                        <ArrowUpRight size={10} />
                      </button>
                      <span className="muted-3">·</span>
                      <button type="button" className="link-btn" onClick={onOpenProjectAliases}>
                        <span>项目模型配置</span>
                        <ArrowUpRight size={10} />
                      </button>
                      <span className="muted-3">·</span>
                      <button type="button" className="link-btn" onClick={onOpenPlatformAliases}>
                        <span>全局模型配置</span>
                        <ArrowUpRight size={10} />
                      </button>
                    </div>
                  </div>

                  <div className="field-group">
                    <label className="field-label" htmlFor="sop-step-timeout-input">
                      单次尝试超时上限（分钟，可选）
                    </label>
                    <input
                      id="sop-step-timeout-input"
                      type="number"
                      className="input"
                      min={0}
                      max={240}
                      step={1}
                      placeholder="留空走默认（编码 45 / 其余 20）"
                      value={activeDraftStep.timeoutMinutes && activeDraftStep.timeoutMinutes > 0 ? activeDraftStep.timeoutMinutes : ''}
                      onChange={(e) => {
                        const raw = e.target.value.trim()
                        if (!raw) {
                          onUpdateStep(activeDraftStep._uid, { timeoutMinutes: undefined })
                          return
                        }
                        const parsed = Number(raw)
                        onUpdateStep(activeDraftStep._uid, {
                          timeoutMinutes: Number.isFinite(parsed) && parsed > 0 ? Math.trunc(parsed) : undefined,
                        })
                      }}
                    />
                  </div>

                  <div className="field-group" style={{ marginBottom: 0 }}>
                    <label className="field-label" htmlFor="sop-step-prompt-input">
                      {activeDraftStep.kind === 'review'
                        ? '审查重点与红线指令（可选）'
                        : '步骤附加 Prompt 指令（可选）'}
                    </label>
                    <textarea
                      id="sop-step-prompt-input"
                      className="textarea"
                      rows={6}
                      value={activeDraftStep.promptTemplate || ''}
                      onChange={(e) =>
                        onUpdateStep(activeDraftStep._uid, { promptTemplate: e.target.value })
                      }
                      placeholder={
                        activeDraftStep.kind === 'review'
                          ? '例如：重点核查并发锁释放、事务边界，以及是否遗漏异常分支单测；留空则沿用内置审查提示词。'
                          : '例如：修改完成后同步补充关键边界测试并保持公开 API 向后兼容；留空则沿用阶段默认职责。'
                      }
                    />
                  </div>
                </>
              )}

              <div className="sop-fail-policy-note">
                失败策略：当前阶段遇到检查或审查阻塞时，将暂停流转并等待人工介入修复或重跑。
              </div>
            </div>
          ) : (
            <div className="empty-state">请从左侧画布选择一个步骤卡片</div>
          )
        ) : (
          /* ================= 模板设置页签（全部整行竖排） ================= */
          <div className="sop-inspector-section">
            {isFinalGate && (
              <div className="step-inline-notice">
                <ShieldCheck size={14} />
                <span>
                  最终门禁（<code className="mono">_final_gate</code>）在所有开发工作包完成后自动执行，仅支持「检查」或「审查」步骤。
                </span>
              </div>
            )}

            {!canEdit && currentStageItem ? (
              <>
                <div className="sop-ro-block">
                  <div className="sop-ro-label">模板名称</div>
                  <div className="sop-ro-value">{currentStageItem.sop.name}</div>
                </div>
                <div className="sop-ro-block">
                  <div className="sop-ro-label">模板状态</div>
                  <div className="sop-ro-value">
                    <span className="tag">继承平台默认</span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      只读，定制后可独立维护本项目的「{currentStageName}」SOP
                    </span>
                  </div>
                </div>
                {currentStageItem.sop.description && (
                  <div className="sop-ro-block">
                    <div className="sop-ro-label">说明</div>
                    <div className="sop-ro-prompt">{currentStageItem.sop.description}</div>
                  </div>
                )}
                <div className="sop-inspector-ro-cta">
                  <button type="button" className="btn primary sm" onClick={onStartCustomizing}>
                    <span>定制此阶段 SOP</span>
                  </button>
                </div>
              </>
            ) : draft ? (
              <>
                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label" htmlFor="sop-meta-key-input">
                    模板标识 (sopKey)
                  </label>
                  {creatingSubSOP ? (
                    <>
                      <input
                        id="sop-meta-key-input"
                        ref={sopKeyInputRef}
                        autoFocus
                        className={`input mono ${validation.sopKeyError ? 'invalid' : ''}`}
                        value={newSubSOPKey}
                        onChange={(e) => onChangeNewSubSOPKey(e.target.value)}
                        placeholder="例如：backend-dev / frontend-dev"
                      />
                      {validation.sopKeyError ? (
                        <div className="sop-field-error">{validation.sopKeyError}</div>
                      ) : (
                        <div className="sop-field-hint">
                          以字母/数字开头，仅允许字母、数字、_ 或 -，保存后不可修改
                        </div>
                      )}
                    </>
                  ) : (
                    <div className="sop-ro-key-box mono">{effectiveSOPKey}</div>
                  )}
                </div>

                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label" htmlFor="sop-meta-name-input">
                    模板名称
                  </label>
                  <input
                    id="sop-meta-name-input"
                    className="input"
                    value={draft.name}
                    onChange={(e) => onUpdateDraft({ name: e.target.value })}
                    placeholder={`例如：${project.name} ${currentStageName} SOP`}
                  />
                </div>

                {selectedStageKey === 'implement' && !isFinalGate && (
                  <div className="field-group" style={{ marginBottom: 0 }}>
                    <label className="field-label" htmlFor="sop-meta-when-input">
                      适用场景
                    </label>
                    <textarea
                      id="sop-meta-when-input"
                      className="textarea"
                      rows={3}
                      value={draft.whenToUse}
                      onChange={(e) => onUpdateDraft({ whenToUse: e.target.value })}
                      placeholder="例如：涉及 Java 后端接口、数据库 Schema 或服务层逻辑时选用"
                    />
                    <div className="sop-field-hint">
                      「技术方案」阶段将依据此描述自动为各工作包匹配对应子 SOP
                    </div>
                  </div>
                )}

                {selectedStageKey === 'implement' &&
                  !isFinalGate &&
                  (project.repos?.length ?? 0) > 0 && (
                    <div className="field-group" style={{ marginBottom: 0 }}>
                      <label className="field-label">绑定目标仓库</label>
                      <PopoverSelect
                        value={draft.targetRepo}
                        options={repoOptions}
                        size="sm"
                        fullWidth
                        onChange={(val) => onUpdateDraft({ targetRepo: val })}
                      />
                    </div>
                  )}

                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label" htmlFor="sop-meta-desc-input">
                    说明（可选）
                  </label>
                  <textarea
                    id="sop-meta-desc-input"
                    className="textarea"
                    rows={3}
                    value={draft.description}
                    onChange={(e) => onUpdateDraft({ description: e.target.value })}
                    placeholder="简述该模板在本项目中的执行约定、门禁标准与注意事项"
                  />
                </div>

                {activeIsServerSaved && !creatingSubSOP && (
                  <div className="sop-danger-zone">
                    <div className="sop-danger-zone-label">
                      {effectiveSOPKey === 'default' ? '恢复平台默认' : '删除模板'}
                    </div>
                    {!confirmReset ? (
                      <div className="sop-danger-row">
                        <span className="muted" style={{ fontSize: 12 }}>
                          {effectiveSOPKey === 'default'
                            ? '移除本项目定制，重新继承平台默认步骤'
                            : `永久删除子模板「${effectiveSOPKey}」`}
                        </span>
                        <button
                          type="button"
                          className="btn danger-outline xs"
                          onClick={() => onSetConfirmReset(true)}
                        >
                          {effectiveSOPKey === 'default' ? (
                            <RotateCcw size={11} />
                          ) : (
                            <Trash2 size={11} />
                          )}
                          <span>
                            {effectiveSOPKey === 'default' ? '恢复默认' : '删除模板'}
                          </span>
                        </button>
                      </div>
                    ) : (
                      <div className="sop-confirm-reset-box">
                        <div className="sop-confirm-reset-text">
                          {effectiveSOPKey === 'default'
                            ? `将丢弃当前 ${draft.steps.length} 个自定义步骤并恢复为平台默认 SOP，此操作不可撤销。`
                            : `确认删除模板「${effectiveSOPKey}」（含 ${draft.steps.length} 个步骤）？已创建的运行实例快照不受影响。`}
                        </div>
                        <div className="sop-confirm-reset-actions">
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => onSetConfirmReset(false)}
                          >
                            取消
                          </button>
                          <button
                            type="button"
                            className="btn danger xs"
                            disabled={saving}
                            onClick={onConfirmResetDefault}
                          >
                            {saving
                              ? '处理中…'
                              : effectiveSOPKey === 'default'
                                ? '确认恢复默认'
                                : '确认删除'}
                          </button>
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </>
            ) : null}
          </div>
        )}
      </div>
    </aside>
  )
}
