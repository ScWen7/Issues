import { useEffect, useMemo, useRef } from 'react'
import { Plus, ShieldCheck } from 'lucide-react'
import type { Project, StageSOP } from '../../types'

interface Props {
  project: Project
  templates: StageSOP[]
  effectiveSOPKey: string
  creatingSubSOP: boolean
  isDirty: boolean
  savingMaxParallel: boolean
  onSelectTemplate: (sopKey: string) => void
  onStartCreateTemplate: () => void
  onMaxParallelChange: (value: number) => void
}

export function TemplateStrip({
  project,
  templates,
  effectiveSOPKey,
  creatingSubSOP,
  isDirty,
  savingMaxParallel,
  onSelectTemplate,
  onStartCreateTemplate,
  onMaxParallelChange,
}: Props) {
  const activeTabRef = useRef<HTMLButtonElement | null>(null)

  const normalTemplates = useMemo(() => {
    const list = templates.filter((t) => (t.sopKey || 'default') !== '_final_gate')
    list.sort((a, b) => {
      const ka = a.sopKey || 'default'
      const kb = b.sopKey || 'default'
      if (ka === 'default') return -1
      if (kb === 'default') return 1
      return 0
    })
    return list
  }, [templates])

  const finalGateTemplate = useMemo(
    () => templates.find((t) => (t.sopKey || 'default') === '_final_gate'),
    [templates],
  )

  const isFinalGateSelected = !creatingSubSOP && effectiveSOPKey === '_final_gate'
  const showMaxParallel = (project.repos?.length ?? 0) > 1
  const currentMaxParallel = project.implementMaxParallel ?? 1

  useEffect(() => {
    activeTabRef.current?.scrollIntoView({
      behavior: 'smooth',
      inline: 'nearest',
      block: 'nearest',
    })
  }, [effectiveSOPKey, creatingSubSOP])

  return (
    <div className="wf-tpl-strip" role="region" aria-label="开发实现模板目录">
      <div className="wf-tpl-scroll-area">
        <span className="wf-tpl-strip-label">开发模板</span>
        <div className="wf-tpl-tabs" role="tablist" aria-label="开发子模板切换">
          {normalTemplates.map((tpl) => {
            const key = tpl.sopKey || 'default'
            const selected = !creatingSubSOP && effectiveSOPKey === key
            const titleText =
              key === 'default'
                ? '默认模板'
                : tpl.name || key
            const tooltip =
              key === 'default'
                ? `${tpl.name || '默认模板'} (default)`
                : `${tpl.name} (${key})${tpl.targetRepo ? ` @${tpl.targetRepo}` : ''}`

            return (
              <button
                key={key}
                ref={selected ? activeTabRef : undefined}
                type="button"
                role="tab"
                aria-selected={selected}
                title={tooltip}
                className={`wf-tpl-tab ${selected ? 'active' : ''}`}
                onClick={() => onSelectTemplate(key)}
              >
                <span className="wf-tpl-tab-label">{titleText}</span>
                {tpl.targetRepo && (
                  <span className="wf-tpl-tab-repo mono">@{tpl.targetRepo}</span>
                )}
                {selected && isDirty && (
                  <span className="wf-tpl-dirty-dot" title="当前模板有未保存更改" />
                )}
              </button>
            )
          })}

          {creatingSubSOP && (
            <button
              ref={activeTabRef}
              type="button"
              role="tab"
              aria-selected={true}
              className="wf-tpl-tab active creating"
              onClick={onStartCreateTemplate}
            >
              <span className="wf-tpl-tab-label">新模板</span>
              <span className="wf-tpl-dirty-dot" title="新建草稿尚未保存" />
            </button>
          )}
        </div>
      </div>

      <div className="wf-tpl-fixed-area">
        <span className="wf-tpl-divider" aria-hidden="true" />

        <button
          type="button"
          className={`wf-tpl-gate-btn ${isFinalGateSelected ? 'active' : ''} ${
            !finalGateTemplate ? 'unconfigured' : ''
          }`}
          title="所有工作包完成后自动执行的最终集成门禁 (_final_gate)"
          onClick={() => onSelectTemplate('_final_gate')}
        >
          <ShieldCheck size={12} />
          <span>最终门禁</span>
          {!finalGateTemplate && !isFinalGateSelected && (
            <span className="wf-tpl-gate-hint">未启用</span>
          )}
          {isFinalGateSelected && isDirty && (
            <span className="wf-tpl-dirty-dot" title="最终门禁有未保存更改" />
          )}
        </button>

        <button
          type="button"
          className={`btn ghost xs wf-tpl-new-btn ${creatingSubSOP ? 'active' : ''}`}
          title="新建开发阶段子 SOP 模板"
          onClick={onStartCreateTemplate}
        >
          <Plus size={12} />
          <span>新建</span>
        </button>

        {showMaxParallel && (
          <>
            <span className="wf-tpl-divider" aria-hidden="true" />
            <div
              className="wf-parallel-control"
              title="项目级设置：多仓并行开发最大并发数，修改后立即生效，不随模板保存"
            >
              <span className="wf-parallel-label">跨仓并发</span>
              <div className="wf-parallel-seg" role="group" aria-label="跨仓最大并发数">
                {[1, 2, 3, 4].map((num) => (
                  <button
                    key={num}
                    type="button"
                    disabled={savingMaxParallel}
                    aria-pressed={currentMaxParallel === num}
                    className={`wf-parallel-btn tabular-nums ${
                      currentMaxParallel === num ? 'active' : ''
                    }`}
                    onClick={() => {
                      if (currentMaxParallel !== num) onMaxParallelChange(num)
                    }}
                  >
                    {num}
                  </button>
                ))}
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  )
}
