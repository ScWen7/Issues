import { useState } from 'react'
import type { NodeAttempt } from '../types'
import {
  formatDuration,
  formatModelLabel,
  formatUsage,
  getAttemptStatusLabel,
} from '../utils'
import { IconChevronDown, IconChevronRight, IconX } from './Icons'

interface HistoryDrawerProps {
  open: boolean
  attempts: NodeAttempt[]
  onClose: () => void
}

export function HistoryDrawer({ open, attempts, onClose }: HistoryDrawerProps) {
  const [expandedID, setExpandedID] = useState<string>('')

  if (!open) return null

  const ordered = [...attempts].reverse()

  return (
    <div className="drawer-backdrop" onClick={onClose}>
      <aside className="drawer-panel" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <h3>执行历史与版本证据 ({attempts.length})</h3>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <IconX size={14} />
          </button>
        </div>

        <div className="drawer-body">
          {ordered.length === 0 ? (
            <div className="muted">暂无执行尝试记录。</div>
          ) : (
            ordered.map((a) => {
              const st = getAttemptStatusLabel(a.status)
              const isExpanded = expandedID === a.id
              return (
                <div key={a.id} className={`attempt-card ${a.stale ? 'stale' : ''}`}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
                    <strong>
                      {a.nodeKey} · 第 {a.attemptNumber} 次
                    </strong>
                    <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                      <span className="pill">{formatModelLabel(a.resolvedProvider, a.resolvedModel)}</span>
                      <span className="pill">口径 v{a.agreementVersion}</span>
                      <span className={`pill ${st.tone}`}>{st.label}</span>
                      {a.stale && <span className="pill warning">已过期</span>}
                    </div>
                  </div>

                  <div className="muted" style={{ marginTop: 6 }}>
                    耗时：{formatDuration(a.durationMs)} · Gate 裁决：{a.gateVerdict || '无'}
                    {a.gateRetryCount > 0 ? ` · 同会话追讨 ${a.gateRetryCount} 次` : ''}
                  </div>
                  <div className="muted" style={{ marginTop: 2 }}>{formatUsage(a)}</div>

                  {a.stale && a.staleReason && (
                    <div style={{ marginTop: 5, fontSize: 12, color: 'var(--warning)' }}>
                      过期原因：{a.staleReason}
                    </div>
                  )}
                  {a.promptOverride && (
                    <div className="muted" style={{ marginTop: 5 }}>
                      追加提示：{a.promptOverride}
                    </div>
                  )}
                  {a.errorMessage && (
                    <div style={{ marginTop: 5, fontSize: 12, color: 'var(--danger)' }}>
                      错误：{a.errorMessage}
                    </div>
                  )}

                  {a.gatePayloadJson && (
                    <div style={{ marginTop: 8 }}>
                      <button
                        type="button"
                        className="btn ghost sm"
                        style={{ paddingLeft: 0 }}
                        onClick={() => setExpandedID(isExpanded ? '' : a.id)}
                      >
                        {isExpanded ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
                        <span>{isExpanded ? '收起 Gate 原始输出' : '查看 Gate 原始输出'}</span>
                      </button>
                      {isExpanded && <pre className="code-block">{a.gatePayloadJson}</pre>}
                    </div>
                  )}
                </div>
              )
            })
          )}
        </div>
      </aside>
    </div>
  )
}
