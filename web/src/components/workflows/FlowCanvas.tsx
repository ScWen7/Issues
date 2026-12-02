import { useEffect, useRef, useState } from 'react'
import {
  AlertCircle,
  ArrowUpRight,
  Bot,
  Lock,
  Plus,
  RotateCcw,
  Save,
  Settings2,
  ShieldCheck,
  Terminal,
} from 'lucide-react'
import type {
  Agent,
  AliasConfig,
  Project,
  ProjectStageSOPItem,
  ProviderHealth,
  StageKey,
  StepKind,
} from '../../types'
import {
  resolveStepBinding,
  stepKindLabel,
  type DraftStep,
  type SOPDraft,
  type SOPValidationResult,
} from './types'

interface Props {
  project: Project | null
  scopeMode?: 'project' | 'platform'
  selectedStageKey: StageKey
  currentStageName: string
  currentStageItem?: ProjectStageSOPItem
  effectiveSOPKey: string
  isFinalGate: boolean
  creatingSubSOP: boolean
  customizing: boolean
  activeIsServerSaved: boolean
  hasFinalGateSaved: boolean
  draft: SOPDraft | null
  validation: SOPValidationResult
  isDirty: boolean
  saving: boolean
  saveError: string
  selectedStepUid: string | null
  justInsertedUid: string | null
  agents: Agent[]
  globalAliases: AliasConfig | null
  providers: ProviderHealth[]
  installedProviderSet: Set<string>
  undoDelete: { step: DraftStep; index: number } | null
  onStartCustomizing: () => void
  onEnableFinalGate: () => void
  onSave: () => void
  onDiscard: () => void
  onSelectStep: (stepUid: string) => void
  onOpenTemplateSettings: () => void
  onCanvasBlankClick: () => void
  onInsertStep: (insertAt: number, kind: StepKind) => void
  onMoveStep: (index: number, delta: -1 | 1) => void
  onRemoveStep: (index: number) => void
  onUndoDelete: () => void
  onOpenPlatformBaseline?: (stageKey?: StageKey) => void
}

interface InsertSlotProps {
  insertAt: number
  isFinalGate: boolean
  isOpen: boolean
  onToggle: () => void
  onClose: () => void
  onSelectKind: (kind: StepKind) => void
}

function InsertConnectorSlot({
  insertAt,
  isFinalGate,
  isOpen,
  onToggle,
  onClose,
  onSelectKind,
}: InsertSlotProps) {
  const wrapRef = useRef<HTMLDivElement>(null)
  const [placeUp, setPlaceUp] = useState(false)

  useEffect(() => {
    if (!isOpen) return
    if (wrapRef.current) {
      const rect = wrapRef.current.getBoundingClientRect()
      setPlaceUp(window.innerHeight - rect.bottom < 230 && rect.top > 230)
    }
    const onDown = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) {
        onClose()
      }
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        onClose()
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [isOpen, onClose])

  return (
    <div
      ref={wrapRef}
      className="sop-connector editable"
      onClick={(e) => e.stopPropagation()}
    >
      <span className="sop-connector-ring" aria-hidden="true" />
      <span className="sop-connector-line" aria-hidden="true" />
      <button
        type="button"
        className={`sop-insert-btn ${isOpen ? 'open' : ''}`}
        aria-label={`在第 ${insertAt + 1} 处插入步骤`}
        aria-expanded={isOpen}
        title="在此位置插入步骤"
        onClick={onToggle}
      >
        <Plus size={13} />
      </button>

      {isOpen && (
        <div
          className={`sop-insert-popover ${placeUp ? 'place-up' : 'place-down'}`}
          role="menu"
          aria-label="选择要插入的步骤类型"
        >
          <button
            type="button"
            role="menuitem"
            disabled={isFinalGate}
            className="sop-insert-option"
            title={isFinalGate ? '最终门禁仅支持检查或审查步骤' : '插入 Agent 执行步骤'}
            onClick={() => onSelectKind('agent')}
          >
            <span className="sop-insert-option-icon kind-agent">
              <Bot size={14} />
            </span>
            <span className="sop-insert-option-body">
              <span className="sop-insert-option-title">Agent 步骤</span>
              <span className="sop-insert-option-desc">
                {isFinalGate ? '最终门禁不支持 Agent 步骤' : '由 Agent 执行编码、分析或方案生成'}
              </span>
            </span>
          </button>

          <button
            type="button"
            role="menuitem"
            className="sop-insert-option"
            onClick={() => onSelectKind('check')}
          >
            <span className="sop-insert-option-icon kind-check">
              <Terminal size={14} />
            </span>
            <span className="sop-insert-option-body">
              <span className="sop-insert-option-title">确定性检查</span>
              <span className="sop-insert-option-desc">在隔离 Worktree 内运行校验命令</span>
            </span>
          </button>

          <button
            type="button"
            role="menuitem"
            className="sop-insert-option"
            onClick={() => onSelectKind('review')}
          >
            <span className="sop-insert-option-icon kind-review">
              <ShieldCheck size={14} />
            </span>
            <span className="sop-insert-option-body">
              <span className="sop-insert-option-title">独立审查</span>
              <span className="sop-insert-option-desc">用异构模型审查结果并可阻塞流转</span>
            </span>
          </button>
        </div>
      )}
    </div>
  )
}

export function FlowCanvas({
  project,
  scopeMode = 'project',
  selectedStageKey,
  currentStageName,
  currentStageItem,
  effectiveSOPKey,
  isFinalGate,
  creatingSubSOP,
  customizing,
  activeIsServerSaved,
  hasFinalGateSaved,
  draft,
  validation,
  isDirty,
  saving,
  saveError,
  selectedStepUid,
  justInsertedUid,
  agents,
  globalAliases,
  providers,
  installedProviderSet,
  undoDelete,
  onStartCustomizing,
  onEnableFinalGate,
  onSave,
  onDiscard,
  onSelectStep,
  onOpenTemplateSettings,
  onCanvasBlankClick,
  onInsertStep,
  onMoveStep,
  onRemoveStep,
  onUndoDelete,
  onOpenPlatformBaseline,
}: Props) {
  const isPlatformMode = scopeMode === 'platform'
  const [openInsertAt, setOpenInsertAt] = useState<number | null>(null)

  useEffect(() => {
    setOpenInsertAt(null)
  }, [selectedStageKey, effectiveSOPKey, creatingSubSOP])

  const isAccept = selectedStageKey === 'accept'
  const isUnenabledFinalGate = !isPlatformMode && isFinalGate && !hasFinalGateSaved && !customizing
  const isReadonlyDefault =
    !isPlatformMode && !isAccept && !isUnenabledFinalGate && !customizing && !activeIsServerSaved
  const canEdit = !isAccept && !isUnenabledFinalGate && Boolean(draft)

  const displaySteps: Array<{ step: DraftStep | (NonNullable<typeof currentStageItem>['sop']['steps'][number]); uid: string }> =
    draft
      ? draft.steps.map((s) => ({ step: s, uid: s._uid }))
      : (currentStageItem?.sop.steps ?? []).map((s, idx) => ({
          step: s,
          uid: `ro-${s.key}-${idx}`,
        }))

  const activeTitle = isAccept
    ? '人工验收阶段'
    : creatingSubSOP
      ? draft?.name || '新建开发模板'
      : isUnenabledFinalGate
        ? '项目最终门禁 (_final_gate)'
        : draft
          ? draft.name || '未命名模板'
          : currentStageItem?.sop.name || `${currentStageName} SOP`

  const activeRepo = draft ? draft.targetRepo : currentStageItem?.sop.targetRepo || ''

  const startAnchorLabel = isFinalGate
    ? '全部工作包完成'
    : selectedStageKey === 'implement'
      ? '工作包开始'
      : '阶段开始'

  const endAnchorLabel =
    selectedStageKey === 'clarify'
      ? '冻结需求 · 交接技术方案'
      : selectedStageKey === 'plan'
        ? '批准方案 · 进入开发实现'
        : isFinalGate
          ? '全部完成 · 进入人工验收'
          : '工作包完成'

  return (
    <div className="sop-canvas-pane">
      {/* Canvas Top Toolbar (44px) */}
      <div className="sop-canvas-toolbar">
        <div className="sop-toolbar-left">
          {!isAccept && !isUnenabledFinalGate ? (
            <button
              type="button"
              className="sop-toolbar-title-btn"
              title="查看或编辑模板元信息"
              onClick={onOpenTemplateSettings}
            >
              <span className="sop-toolbar-title">{activeTitle}</span>
              <span className="sop-toolbar-count tabular-nums">{displaySteps.length} 步</span>
              <Settings2 size={12} className="sop-toolbar-gear" />
            </button>
          ) : (
            <span className="sop-toolbar-title">{activeTitle}</span>
          )}

          {!isAccept && !isUnenabledFinalGate && (
            isDirty ? (
              <span className="tag warn">● 未保存</span>
            ) : isPlatformMode ? (
              <span className="tag accent">平台默认基线</span>
            ) : activeIsServerSaved ? (
              <span className="tag accent">
                {effectiveSOPKey === 'default' ? '项目已覆写' : '项目专属模板'}
              </span>
            ) : (
              <span className="tag">继承平台默认</span>
            )
          )}

          {!isAccept && !isUnenabledFinalGate && activeRepo && (
            <span className="tag mono">@{activeRepo}</span>
          )}
        </div>

        <div className="sop-toolbar-right">
          {isAccept ? (
            <span className="tag">
              <Lock size={10} />
              <span>人工把关</span>
            </span>
          ) : isUnenabledFinalGate ? (
            <button type="button" className="btn primary sm" onClick={onEnableFinalGate}>
              <span>启用最终门禁</span>
            </button>
          ) : isReadonlyDefault ? (
            <button type="button" className="btn primary sm" onClick={onStartCustomizing}>
              <span>定制此阶段 SOP</span>
            </button>
          ) : isDirty ? (
            <>
              <button type="button" className="btn ghost sm" onClick={onDiscard}>
                <span>放弃更改</span>
              </button>
              <button
                type="button"
                className="btn primary sm"
                disabled={saving}
                title="保存更改 (⌘S / Ctrl+S)"
                onClick={onSave}
              >
                <Save size={12} />
                <span>{saving ? '保存中…' : '保存'}</span>
              </button>
            </>
          ) : (
            <button type="button" className="btn secondary sm" disabled>
              <span>已保存</span>
            </button>
          )}
        </div>
      </div>

      {saveError && (
        <div className="sop-canvas-error-bar">
          <div className="step-inline-notice danger" style={{ margin: 0 }}>
            <AlertCircle size={14} />
            <span>{saveError}</span>
          </div>
        </div>
      )}

      {/* Dot-grid vertical connected flow canvas */}
      <div
        className="sop-flow-canvas"
        onClick={(e) => {
          if (e.target === e.currentTarget) {
            setOpenInsertAt(null)
            onCanvasBlankClick()
          }
        }}
      >
        <div
          className="sop-flow-column"
          onClick={(e) => {
            if (e.target === e.currentTarget) {
              setOpenInsertAt(null)
              onCanvasBlankClick()
            }
          }}
        >
          {isAccept ? (
            <div className="sop-notice-card">
              <div className="sop-notice-icon">
                <Lock size={18} />
              </div>
              <div className="sop-notice-body">
                <h3>人工验收 · 人工把关</h3>
                <p>
                  「人工验收」始终由验收人基于不可变代码快照、确定性检查证据与验收标准（AC）最终拍板通过或退回，不作为自动化 SOP 编排节点。
                </p>
              </div>
            </div>
          ) : isUnenabledFinalGate ? (
            <div className="sop-notice-card">
              <div className="sop-notice-icon gate">
                <ShieldCheck size={18} />
              </div>
              <div className="sop-notice-body">
                <h3>尚未启用项目最终门禁</h3>
                <p>
                  最终门禁（<code className="mono">_final_gate</code>）在所有开发工作包完成后自动运行，可用于跨包集成验证或全局架构审查。仅支持「检查」与「审查」步骤。
                </p>
                <div className="sop-notice-actions">
                  <button type="button" className="btn primary sm" onClick={onEnableFinalGate}>
                    <span>启用并编辑最终门禁</span>
                  </button>
                </div>
              </div>
            </div>
          ) : (
            <>
              {isReadonlyDefault && (
                <div
                  className="sop-readonly-banner"
                  onClick={(e) => e.stopPropagation()}
                >
                  <div className="sop-readonly-banner-left">
                    <Lock size={13} />
                    <span>当前继承平台默认 SOP（只读预览）</span>
                  </div>
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: 10 }}>
                    {onOpenPlatformBaseline && (
                      <button
                        type="button"
                        className="link-btn"
                        style={{ fontSize: 12 }}
                        onClick={() => onOpenPlatformBaseline(selectedStageKey)}
                      >
                        <span>维护平台默认</span>
                        <ArrowUpRight size={11} />
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn secondary xs"
                      onClick={onStartCustomizing}
                    >
                      <span>定制此阶段</span>
                    </button>
                  </div>
                </div>
              )}

              {/* Start Anchor */}
              <div className="sop-flow-anchor start">
                <span className="sop-flow-anchor-dot" />
                <span>{startAnchorLabel}</span>
              </div>

              {/* Leading connector (insert at 0) */}
              {canEdit ? (
                <InsertConnectorSlot
                  insertAt={0}
                  isFinalGate={isFinalGate}
                  isOpen={openInsertAt === 0}
                  onToggle={() => setOpenInsertAt((cur) => (cur === 0 ? null : 0))}
                  onClose={() => setOpenInsertAt(null)}
                  onSelectKind={(kind) => {
                    setOpenInsertAt(null)
                    onInsertStep(0, kind)
                  }}
                />
              ) : (
                <div className="sop-connector readonly">
                  <span className="sop-connector-line" />
                </div>
              )}

              {/* Step Cards + Connectors */}
              {displaySteps.map(({ step, uid }, idx) => {
                const isSelected = uid === selectedStepUid
                const isFresh = uid === justInsertedUid
                const stepError = validation.stepErrors[uid]
                const binding = resolveStepBinding(
                  step,
                  agents,
                  project,
                  globalAliases,
                  providers,
                  installedProviderSet,
                )
                const cmds = (step.commands ?? []).map((c) => c.trim()).filter(Boolean)
                const kindTagClass =
                  step.kind === 'review' ? 'ok' : step.kind === 'check' ? 'info' : 'accent'
                const promptPreview = (step.promptTemplate || '').trim()

                return (
                  <div
                    key={uid}
                    className="sop-flow-node-group"
                    onClick={(e) => e.stopPropagation()}
                  >
                    <div
                      role="button"
                      tabIndex={0}
                      className={`sop-step-card ${isSelected ? 'selected' : ''} ${
                        stepError ? 'invalid' : ''
                      } ${isFresh ? 'just-inserted' : ''}`}
                      onClick={() => {
                        setOpenInsertAt(null)
                        onSelectStep(uid)
                      }}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter' || e.key === ' ') {
                          e.preventDefault()
                          setOpenInsertAt(null)
                          onSelectStep(uid)
                          return
                        }
                        if (e.key === 'ArrowUp' && !e.altKey && idx > 0) {
                          e.preventDefault()
                          onSelectStep(displaySteps[idx - 1].uid)
                          return
                        }
                        if (
                          e.key === 'ArrowDown' &&
                          !e.altKey &&
                          idx < displaySteps.length - 1
                        ) {
                          e.preventDefault()
                          onSelectStep(displaySteps[idx + 1].uid)
                          return
                        }
                        if (canEdit && e.altKey && e.key === 'ArrowUp' && idx > 0) {
                          e.preventDefault()
                          onMoveStep(idx, -1)
                          return
                        }
                        if (
                          canEdit &&
                          e.altKey &&
                          e.key === 'ArrowDown' &&
                          idx < displaySteps.length - 1
                        ) {
                          e.preventDefault()
                          onMoveStep(idx, 1)
                          return
                        }
                        if (
                          canEdit &&
                          (e.key === 'Delete' || e.key === 'Backspace') &&
                          e.target === e.currentTarget &&
                          displaySteps.length > 1
                        ) {
                          e.preventDefault()
                          onRemoveStep(idx)
                        }
                      }}
                    >
                      <div className="sop-card-head">
                        <span className={`sop-card-icon kind-${step.kind}`}>
                          {step.kind === 'check' ? (
                            <Terminal size={15} />
                          ) : step.kind === 'review' ? (
                            <ShieldCheck size={15} />
                          ) : (
                            <Bot size={15} />
                          )}
                        </span>

                        <div className="sop-card-head-text">
                          <div className="sop-card-title-row">
                            {stepError && (
                              <AlertCircle
                                size={13}
                                className="sop-card-err-icon"
                                aria-label="步骤校验失败"
                              />
                            )}
                            <span
                              className="sop-card-title"
                              title={step.name || step.key || '未命名步骤'}
                            >
                              {step.name || step.key || '未命名步骤'}
                            </span>
                          </div>
                          <div className="sop-card-subtitle" title={binding.subtitle}>
                            {binding.subtitle}
                          </div>
                        </div>

                        <span className={`tag ${kindTagClass}`}>{stepKindLabel(step.kind)}</span>
                      </div>

                      {step.kind === 'check' ? (
                        cmds.length > 0 ? (
                          <div className="sop-card-cmd-preview mono">
                            {cmds.slice(0, 2).map((cmd, cmdIdx) => (
                              <div key={cmdIdx} className="sop-card-cmd-line" title={cmd}>
                                <span className="sop-card-cmd-prompt">$</span>
                                <span className="sop-card-cmd-text">{cmd}</span>
                              </div>
                            ))}
                            {cmds.length > 2 && (
                              <div className="sop-card-cmd-more">
                                +{cmds.length - 2} 条命令
                              </div>
                            )}
                          </div>
                        ) : (
                          <div className="sop-card-preview empty">尚未配置工作区检查命令</div>
                        )
                      ) : (
                        <div className={`sop-card-preview ${promptPreview ? '' : 'empty'}`}>
                          {promptPreview
                            ? promptPreview
                            : step.kind === 'review'
                              ? '沿用平台内置审查提示词（可在右侧补充重点要求）'
                              : '沿用阶段默认职责提示词（可在右侧补充附加指令）'}
                        </div>
                      )}

                      {stepError && <div className="sop-card-error-msg">{stepError}</div>}

                      <div className="sop-card-foot">
                        <span className="sop-card-foot-left tabular-nums">
                          <span>#{idx + 1}</span>
                          <code className={`mono ${step.key.trim() ? '' : 'missing'}`}>
                            {step.key.trim() || '缺少 Key'}
                          </code>
                        </span>
                        <span className={`sop-card-foot-status ${binding.ready ? 'ok' : 'warn'}`}>
                          <span className={`status-dot ${binding.ready ? 'ok' : 'warn'}`} />
                          <span>{binding.readyLabel}</span>
                        </span>
                      </div>
                    </div>

                    {canEdit ? (
                      <InsertConnectorSlot
                        insertAt={idx + 1}
                        isFinalGate={isFinalGate}
                        isOpen={openInsertAt === idx + 1}
                        onToggle={() =>
                          setOpenInsertAt((cur) => (cur === idx + 1 ? null : idx + 1))
                        }
                        onClose={() => setOpenInsertAt(null)}
                        onSelectKind={(kind) => {
                          setOpenInsertAt(null)
                          onInsertStep(idx + 1, kind)
                        }}
                      />
                    ) : (
                      <div className="sop-connector readonly">
                        <span className="sop-connector-line" />
                      </div>
                    )}
                  </div>
                )
              })}

              {/* End Anchor */}
              <div className="sop-flow-anchor end">
                <span>{endAnchorLabel}</span>
              </div>
            </>
          )}
        </div>
      </div>

      {/* 5s Undo Delete Pill */}
      {undoDelete && (
        <div className="sop-undo-toast" role="status" aria-live="polite">
          <span>已删除「{undoDelete.step.name || undoDelete.step.key || '步骤'}」</span>
          <button type="button" className="btn ghost xs" onClick={onUndoDelete}>
            <RotateCcw size={11} />
            <span>撤销</span>
          </button>
        </div>
      )}
    </div>
  )
}
