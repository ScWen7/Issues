import { useState } from 'react'
import type { FormEvent } from 'react'
import { IconX } from './Icons'

interface RetryModalProps {
  open: boolean
  nodeKey: string
  busy: boolean
  onClose: () => void
  onSubmit: (input: {
    mode: 'retry_single' | 'replay_from'
    modelAlias?: string
    promptOverride?: string
  }) => Promise<void>
}

export function RetryModal({ open, nodeKey, busy, onClose, onSubmit }: RetryModalProps) {
  const [modelAlias, setModelAlias] = useState('')
  const [promptOverride, setPromptOverride] = useState('')
  const [mode, setMode] = useState<'retry_single' | 'replay_from'>('retry_single')

  if (!open) return null

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    await onSubmit({
      mode,
      modelAlias: modelAlias || undefined,
      promptOverride: promptOverride.trim() || undefined,
    })
    setPromptOverride('')
    onClose()
  }

  return (
    <div className="overlay-backdrop" onClick={onClose}>
      <div className="modal-card" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <h3>单节点重试 · {nodeKey}</h3>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <IconX size={14} />
          </button>
        </div>

        <form onSubmit={handleSubmit}>
          <div className="modal-body">
            <label className="field-label" style={{ marginTop: 0 }}>临时切换模型档位</label>
            <select
              className="field-select"
              value={modelAlias}
              onChange={(e) => setModelAlias(e.target.value)}
            >
              <option value="">沿用节点默认模型</option>
              <option value="fast">CodeBuddy · glm-5.3-flash（快）</option>
              <option value="strong">CodeBuddy · glm-5.3（强）</option>
              <option value="codex-clarify">Codex · 只读沙箱</option>
            </select>

            <label className="field-label">追加一句话指令（可选，新会话会显式带入最新冻结口径）</label>
            <textarea
              className="field-textarea"
              value={promptOverride}
              onChange={(e) => setPromptOverride(e.target.value)}
              placeholder="例如：请聚焦 reportHub-api 分页接口，顺便确认 traceId 透传口径"
            />

            <label className="field-label">重试范围</label>
            <div className="choice-list">
              <label className={`choice-card ${mode === 'retry_single' ? 'selected' : ''}`}>
                <span className="choice-card-left">
                  <input
                    type="radio"
                    name="retry-mode"
                    checked={mode === 'retry_single'}
                    onChange={() => setMode('retry_single')}
                  />
                  <span>仅重跑本节点（保留其他节点历史）</span>
                </span>
              </label>
              <label className={`choice-card ${mode === 'replay_from' ? 'selected' : ''}`}>
                <span className="choice-card-left">
                  <input
                    type="radio"
                    name="retry-mode"
                    checked={mode === 'replay_from'}
                    onChange={() => setMode('replay_from')}
                  />
                  <span>从本节点起级联重跑下游</span>
                </span>
              </label>
            </div>
          </div>

          <div className="modal-footer">
            <button type="button" className="btn secondary" onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn primary" disabled={busy}>
              {busy ? '正在启动…' : '立即重跑'}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
