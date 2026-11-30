import { AlertCircle, Save, X } from 'lucide-react'
import type { PendingNav } from './types'

interface Props {
  pendingNav: PendingNav | null
  currentLabel: string
  targetLabel: string
  saving: boolean
  error: string
  onCancel: () => void
  onDiscard: () => void
  onSaveAndContinue: () => void
}

export function UnsavedDialog({
  pendingNav,
  currentLabel,
  targetLabel,
  saving,
  error,
  onCancel,
  onDiscard,
  onSaveAndContinue,
}: Props) {
  if (!pendingNav) return null

  return (
    <div
      className="backdrop center"
      role="dialog"
      aria-modal="true"
      aria-labelledby="sop-unsaved-title"
      onClick={onCancel}
    >
      <div
        className="modal-card sop-unsaved-modal"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="drawer-head">
          <h2 id="sop-unsaved-title">有未保存的 SOP 更改</h2>
          <button
            type="button"
            className="icon-btn"
            aria-label="关闭"
            onClick={onCancel}
          >
            <X size={15} />
          </button>
        </div>

        <div className="sop-unsaved-body">
          <p className="sop-unsaved-msg">
            当前「<strong>{currentLabel}</strong>」存在尚未保存的修改。切换到「
            <strong>{targetLabel}</strong>」前是否先保存？
          </p>

          {error && (
            <div className="step-inline-notice danger" style={{ margin: '12px 0 0' }}>
              <AlertCircle size={14} />
              <span>{error}</span>
            </div>
          )}
        </div>

        <div className="drawer-foot">
          <button
            type="button"
            className="btn ghost sm"
            disabled={saving}
            onClick={onCancel}
          >
            取消
          </button>
          <button
            type="button"
            className="btn secondary sm"
            disabled={saving}
            onClick={onDiscard}
          >
            放弃更改
          </button>
          <button
            type="button"
            className="btn primary sm"
            disabled={saving}
            onClick={onSaveAndContinue}
          >
            <Save size={12} />
            <span>{saving ? '保存中…' : '保存并切换'}</span>
          </button>
        </div>
      </div>
    </div>
  )
}
