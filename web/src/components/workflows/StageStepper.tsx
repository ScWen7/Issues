import { ChevronRight, Lock } from 'lucide-react'
import type { ProjectStageSOPItem, StageKey } from '../../types'
import { FIXED_STAGES } from './types'

interface Props {
  selectedStageKey: StageKey
  stageSops: ProjectStageSOPItem[]
  onSelectStage: (stageKey: StageKey) => void
}

export function StageStepper({ selectedStageKey, stageSops, onSelectStage }: Props) {
  return (
    <nav className="wf-stage-stepper" aria-label="四阶段主干导航">
      {FIXED_STAGES.map((st, idx) => {
        const sopItem = stageSops.find((item) => item.stageKey === st.key)
        const isAccept = st.key === 'accept'
        const isSelected = st.key === selectedStageKey
        const stepCount = sopItem?.sop.steps.length ?? 0
        const tplCount = sopItem?.templates?.length ?? 0
        const isMultiTpl = st.key === 'implement' && tplCount > 1
        const hasCustom = Boolean(sopItem?.isOverride || isMultiTpl)

        const metaText = isAccept
          ? '人工把关'
          : isMultiTpl
            ? `${tplCount} 模板`
            : sopItem
              ? sopItem.isOverride
                ? `已定制 ${stepCount} 步`
                : `默认 ${stepCount} 步`
              : ''

        return (
          <div key={st.key} className="wf-stage-stepper-cell">
            <button
              type="button"
              className={`wf-stage-tab ${isSelected ? 'selected' : ''} ${isAccept ? 'locked' : ''}`}
              title={
                isAccept
                  ? '人工验收由验收人完成，不可配置自动化 SOP'
                  : `查看或定制「${st.name}」阶段 SOP`
              }
              onClick={() => onSelectStage(st.key)}
            >
              <span className="wf-stage-num tabular-nums">{idx + 1}</span>
              <span className="wf-stage-name">{st.name}</span>
              {metaText && (
                <span className={`wf-stage-meta tabular-nums ${hasCustom ? 'custom' : ''}`}>
                  {isAccept && <Lock size={10} />}
                  <span>{metaText}</span>
                </span>
              )}
            </button>
            {idx < FIXED_STAGES.length - 1 && (
              <ChevronRight size={13} className="wf-stage-chevron" aria-hidden="true" />
            )}
          </div>
        )
      })}
    </nav>
  )
}
