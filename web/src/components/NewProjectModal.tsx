import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { FolderPlus, X } from 'lucide-react'
import { api } from '../api'
import type { DeliveryFlow, WorkflowTemplate } from '../types'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

interface NewProjectModalProps {
  open: boolean
  flows: DeliveryFlow[]
  workflows: WorkflowTemplate[]
  onClose: () => void
  onCreated: (projectId: string) => Promise<void>
  onNotify: (msg: string, isErr?: boolean) => void
}

export function NewProjectModal({
  open,
  flows,
  workflows,
  onClose,
  onCreated,
  onNotify,
}: NewProjectModalProps) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const pressedOutsideRef = useRef(false)
  const [name, setName] = useState('')
  const [repoPath, setRepoPath] = useState('')
  const [description, setDescription] = useState('')
  const [defaultWfId, setDefaultWfId] = useState('standard-delivery')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  const flowOptions = useMemo<PopoverOption[]>(() => {
    if (flows.length > 0) {
      return flows.map((f) => ({
        value: f.id,
        label: f.name,
        meta: `${f.stages.length} 阶段`,
        description: f.stages.map((s) => s.name).join(' → '),
      }))
    }
    const fourStageWorkflows = workflows.filter((w) => !w.projectId && w.nodes.length === 4)
    const fallbackList = fourStageWorkflows.length > 0 ? fourStageWorkflows : workflows.filter((w) => !w.projectId)
    if (fallbackList.length > 0) {
      return fallbackList.map((w) => ({
        value: w.id,
        label: w.name,
        meta: `${w.nodes.length} 步`,
        description: w.description,
      }))
    }
    return [{ value: 'standard-delivery', label: '标准研发交付流程', meta: '4 阶段' }]
  }, [flows, workflows])

  useEffect(() => {
    const el = dialogRef.current
    if (!el) return
    if (open) {
      setName('')
      setRepoPath('')
      setDescription('')
      setError('')
      setDefaultWfId(flowOptions[0]?.value || 'standard-delivery')
      if (!el.open) el.showModal()
    } else if (el.open) {
      el.close()
    }
  }, [open, flowOptions])

  if (!open) return null

  function isOutsideDialog(e: React.PointerEvent<HTMLDialogElement>): boolean {
    const el = dialogRef.current
    if (!el) return false
    const r = el.getBoundingClientRect()
    return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!name.trim()) {
      setError('请填写项目名称')
      return
    }
    setSaving(true)
    setError('')
    try {
      const created = await api.createProject({
        name: name.trim(),
        repoPath: repoPath.trim(),
        description: description.trim(),
        defaultWorkflowId: defaultWfId || undefined,
      })
      onNotify(`已注册新项目「${created.name}」`)
      await onCreated(created.id)
      onClose()
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err)
      setError(msg)
      onNotify(msg, true)
    } finally {
      setSaving(false)
    }
  }

  return (
    <dialog
      ref={dialogRef}
      className="modal-dialog"
      aria-labelledby="new-project-dialog-title"
      {...({ closedby: 'any' } as Record<string, string>)}
      onCancel={(e) => {
        e.preventDefault()
        if (!saving) onClose()
      }}
      onPointerDown={(e) => {
        pressedOutsideRef.current = isOutsideDialog(e)
      }}
      onPointerUp={(e) => {
        if (!saving && pressedOutsideRef.current && isOutsideDialog(e)) {
          onClose()
        }
        pressedOutsideRef.current = false
      }}
    >
      <form className="modal-dialog-form" onSubmit={(e) => void handleSubmit(e)}>
        <div className="drawer-head">
          <h1 id="new-project-dialog-title" className="dialog-heading">
            <FolderPlus size={16} />
            <span>注册新研发项目</span>
          </h1>
          <button
            type="button"
            className="icon-btn"
            aria-label="关闭弹窗"
            disabled={saving}
            onClick={onClose}
          >
            <X size={15} />
          </button>
        </div>

        <div className="drawer-body">
          <div className="field-group">
            <label className="field-label" htmlFor="new-proj-name">
              项目名称
            </label>
            <input
              id="new-proj-name"
              className="input"
              value={name}
              autoFocus
              required
              onChange={(e) => setName(e.target.value)}
              placeholder="例如 PaymentService 或 ReportHub"
            />
          </div>

          <div className="field-group">
            <label className="field-label" htmlFor="new-proj-repo">
              本机代码仓库或工作区根目录绝对路径（可选）
            </label>
            <input
              id="new-proj-repo"
              className="input mono"
              value={repoPath}
              onChange={(e) => setRepoPath(e.target.value)}
              placeholder="/Users/.../your-workspace（留空可先梳理需求，方案阶段再绑定）"
            />
          </div>

          <div className="field-group">
            <label className="field-label">默认研发流程</label>
            <PopoverSelect
              ariaLabel="选择默认研发流程"
              value={defaultWfId}
              options={flowOptions}
              fullWidth
              onChange={setDefaultWfId}
            />
          </div>

          <div className="field-group" style={{ marginBottom: 0 }}>
            <label className="field-label" htmlFor="new-proj-desc">
              项目简介（可选）
            </label>
            <input
              id="new-proj-desc"
              className="input"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="简述业务定位、多仓组成或技术栈"
            />
          </div>

          {error && (
            <p className="form-error" role="alert" style={{ marginTop: 12 }}>
              {error}
            </p>
          )}
        </div>

        <div className="drawer-foot">
          <button type="button" className="btn ghost" disabled={saving} onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn primary" disabled={saving || !name.trim()}>
            {saving ? '注册中…' : '注册项目'}
          </button>
        </div>
      </form>
    </dialog>
  )
}
