import { useState, type FormEvent } from 'react'
import { RotateCcw, X } from 'lucide-react'
import { PopoverSelect } from './PopoverSelect'

interface Props {
  stageName: string
  stepName: string
  hasDownstream: boolean
  aliases: string[]
  onClose: () => void
  onSubmit: (input: {
    cascade: boolean
    modelAlias?: string
    promptOverride?: string
  }) => Promise<void>
}

export function RetryModal({
  stageName,
  stepName,
  hasDownstream,
  aliases,
  onClose,
  onSubmit,
}: Props) {
  const [modelAlias, setModelAlias] = useState('')
  const [promptOverride, setPromptOverride] = useState('')
  const [cascade, setCascade] = useState(hasDownstream)
  const [busy, setBusy] = useState(false)

  const options = [
    { value: '', label: '沿用该步骤默认配置' },
    ...aliases.map((a) => ({ value: a, label: a })),
  ]

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    try {
      await onSubmit({
        cascade: hasDownstream ? cascade : false,
        modelAlias: modelAlias || undefined,
        promptOverride: promptOverride.trim() || undefined,
      })
      onClose()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="backdrop center" onClick={onClose}>
      <form className="modal-card" style={{ maxWidth: 480 }} onClick={(e) => e.stopPropagation()} onSubmit={handleSubmit}>
        <div className="drawer-head">
          <h2>重跑步骤 · {stageName} / {stepName}</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>

        <div className="drawer-body">
          <div className="field-group">
            <label className="field-label">临时切换模型别名</label>
            <PopoverSelect value={modelAlias} options={options} onChange={setModelAlias} />
          </div>

          <div className="field-group">
            <label className="field-label">追加指导意见（可选）</label>
            <textarea
              className="textarea"
              rows={3}
              value={promptOverride}
              onChange={(e) => setPromptOverride(e.target.value)}
              placeholder="例如：优先补齐边界单测，保持对外接口向后兼容"
            />
          </div>

          {hasDownstream && (
            <div className="field-group">
              <label className="field-label">重跑范围</label>
              <div className="radio-cards">
                <button
                  type="button"
                  className={`radio-card ${!cascade ? 'active' : ''}`}
                  onClick={() => setCascade(false)}
                >
                  <div className="radio-card-title">仅重试此步</div>
                  <div className="radio-card-desc">不触发本阶段后续步骤</div>
                </button>
                <button
                  type="button"
                  className={`radio-card ${cascade ? 'active' : ''}`}
                  onClick={() => setCascade(true)}
                >
                  <div className="radio-card-title">从此步向后继续</div>
                  <div className="radio-card-desc">作废本步之后结果并顺序流转</div>
                </button>
              </div>
            </div>
          )}
        </div>

        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn primary" disabled={busy}>
            <RotateCcw size={13} />
            <span>{busy ? '启动中…' : '立即执行'}</span>
          </button>
        </div>
      </form>
    </div>
  )
}
