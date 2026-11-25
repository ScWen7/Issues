import { useState } from 'react'
import type { FormEvent } from 'react'
import { IconX } from './Icons'

interface NewProjectModalProps {
  open: boolean
  onClose: () => void
  onCreate: (input: { name: string; repoPath: string }) => Promise<void>
}

export function NewProjectModal({ open, onClose, onCreate }: NewProjectModalProps) {
  const [name, setName] = useState('')
  const [repoPath, setRepoPath] = useState('')
  const [saving, setSaving] = useState(false)

  if (!open) return null

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!name.trim() || !repoPath.trim()) return
    setSaving(true)
    try {
      await onCreate({ name: name.trim(), repoPath: repoPath.trim() })
      setName('')
      setRepoPath('')
      onClose()
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="overlay-backdrop" onClick={onClose}>
      <div className="modal-card" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <h3>注册本地项目</h3>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭">
            <IconX size={14} />
          </button>
        </div>

        <form onSubmit={handleSubmit}>
          <div className="modal-body">
            <label className="field-label" style={{ marginTop: 0 }}>项目名称</label>
            <input
              className="field-input"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="例如 ReportHub"
              required
            />
            <label className="field-label">本机代码仓库绝对路径</label>
            <input
              className="field-input"
              value={repoPath}
              onChange={(e) => setRepoPath(e.target.value)}
              placeholder="/Users/scwen/ReportExcel"
              required
            />
          </div>
          <div className="modal-footer">
            <button type="button" className="btn secondary" onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn primary" disabled={saving}>
              {saving ? '保存中…' : '保存项目'}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
