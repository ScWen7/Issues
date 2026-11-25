import { useState } from 'react'
import type { FormEvent } from 'react'
import { getStageLabel } from '../utils'
import { IconX } from './Icons'

interface RetryModalProps {
  open: boolean
  nodeKey: string
  downstreamLabels?: string[]
  busy: boolean
  onClose: () => void
  onSubmit: (input: {
    mode: 'retry_single' | 'replay_from'
    modelAlias?: string
    promptOverride?: string
  }) => Promise<void>
}

export function RetryModal({
  open,
  nodeKey,
  downstreamLabels = [],
  busy,
  onClose,
  onSubmit,
}: RetryModalProps) {
  const [modelAlias, setModelAlias] = useState('')
  const [promptOverride, setPromptOverride] = useState('')
  const [mode, setMode] = useState<'retry_single' | 'replay_from'>('retry_single')

  if (!open) return null

  const stageName = getStageLabel(nodeKey)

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
          <h3>重跑阶段 · {stageName}</h3>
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
              <option value="">沿用该阶段默认模型</option>
              <option value="fast">CodeBuddy · glm-5.3-flash（快）</option>
              <option value="strong">CodeBuddy · glm-5.3（强）</option>
              <option value="implementer">CodeBuddy · 编码默认</option>
              <option value="reviewer">Codex · 异构审查（只读沙箱）</option>
              <option value="codex-clarify">Codex · 只读澄清</option>
            </select>

            <label className="field-label">追加一句话指令（可选，新会话会显式带入最新冻结口径）</label>
            <textarea
              className="field-textarea"
              value={promptOverride}
              onChange={(e) => setPromptOverride(e.target.value)}
              placeholder="例如：请优先补齐边界场景单测，保持对外接口签名兼容"
            />

            <label className="field-label">重跑范围</label>
            <div className="choice-list">
              <label className={`choice-card ${mode === 'retry_single' ? 'selected' : ''}`}>
                <span className="choice-card-left">
                  <input
                    type="radio"
                    name="retry-mode"
                    checked={mode === 'retry_single'}
                    onChange={() => setMode('retry_single')}
                  />
                  <span>只重跑这一步（保留其他阶段已有记录）</span>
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
                  <span>
                    从这步往后全部重跑
                    {downstreamLabels.length > 0 && (
                      <div className="muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                        将作废后续产物：{downstreamLabels.join('、')}
                      </div>
                    )}
                  </span>
                </span>
              </label>
            </div>
          </div>

          <div className="modal-footer">
            <button type="button" className="btn secondary" onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn primary" disabled={busy}>
              {busy ? '正在启动…' : `立即重跑「${stageName}」`}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
