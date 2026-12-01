import { useState } from 'react'
import { ChevronDown, UserRoundPlus, X } from 'lucide-react'
import { api } from '../api'
import type { AssignmentReason, StageOwners, Task, TaskAssignmentEvent, User } from '../types'
import { formatRelativeTime, getStageLabel } from '../utils'
import { MemberName, MemberSelect, ownerStages, StageOwnerFields } from './MemberSelect'
import { usePopoverDismiss } from './usePopoverDismiss'

const reasons: Record<AssignmentReason, string> = {
  task_created: '创建任务', manual: '手动转交', clarify_freeze: '需求定稿', plan_approve: '方案批准',
  ready_for_accept: '提交验收', acceptance_reject: '验收退回', stage_rework: '阶段返工',
}

interface Props {
  task: Task
  users: User[]
  events: TaskAssignmentEvent[]
  onAssigned: (result: { task: Task; assignmentEvents: TaskAssignmentEvent[] }) => void
}

function AssignmentEditor({ task, users, events, onAssigned, close }: Props & { close: () => void }) {
  const [assignee, setAssignee] = useState<string>()
  const [note, setNote] = useState('')
  const [edits, setEdits] = useState<StageOwners>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [feedback, setFeedback] = useState('')
  const selected = assignee ?? task.currentAssigneeId ?? ''
  const owners = { ...task.stageOwners, ...edits }
  const changes: StageOwners = {}
  for (const stage of ownerStages) {
    if ((owners[stage] || '') !== (task.stageOwners?.[stage] || '')) changes[stage] = owners[stage]
  }
  async function save(mode: 'transfer' | 'presets') {
    setBusy(true)
    setError('')
    setFeedback('')
    try {
      const result = await api.assignTask(task.id, mode === 'transfer'
        ? { assigneeId: selected, setAssignee: true, note: note.trim() || undefined }
        : { stageOwners: changes })
      onAssigned(result)
      if (mode === 'transfer') {
        setAssignee(undefined)
        setNote('')
      } else {
        setEdits({})
      }
      setFeedback(mode === 'transfer' ? '当前处理人已更新' : '阶段负责人已保存')
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }
  const member = (id?: string) => id ? users.find((u) => u.id === id)?.displayName || '团队成员' : '未指派'
  return (
    <section className="collab-popover assignment-panel" aria-label="任务派发与交接">
      <div className="collab-heading"><h2>转交当前处理人</h2><button type="button" className="icon-btn" aria-label="关闭派发" onClick={close}><X size={14} /></button></div>
      <form className="transfer-form" onSubmit={(e) => { e.preventDefault(); void save('transfer') }}>
        <MemberSelect label="转交给" value={selected} users={users} onChange={setAssignee} />
        <input className="input" aria-label="交接说明" value={note} onChange={(e) => setNote(e.target.value)} placeholder="交接说明（可选）" />
        <button className="btn primary sm" type="submit" disabled={busy || (selected === (task.currentAssigneeId || '') && !note.trim())}>确认转交</button>
      </form>
      <section className="assignment-section">
        <div className="collab-heading"><h3>四阶段负责人预设</h3>
          <button className="btn secondary xs" type="button" disabled={busy || !Object.keys(changes).length} onClick={() => void save('presets')}>保存预设</button></div>
        <StageOwnerFields users={users} owners={owners} emptyLabel="不指定" onChange={(stage, id) => setEdits((prev) => ({ ...prev, [stage]: id }))} />
      </section>
      {error ? <p className="form-error" role="alert">{error}</p> : feedback && <p className="collab-feedback" role="status">{feedback}</p>}
      <section className="assignment-section"><h3>最近交接记录</h3>
        {events.length === 0 ? <p className="collab-empty">暂无交接记录</p> : (
          <ol className="assignment-history">{events.slice(0, 10).map((event) => (
            <li key={event.id}>
              <div><strong>{reasons[event.reason]}</strong>
                <time dateTime={event.createdAt} title={new Date(event.createdAt).toLocaleString()}>{formatRelativeTime(event.createdAt)}</time></div>
              <p>{event.assignedById ? member(event.assignedById) : '系统'} · {event.stageKey && getStageLabel(event.stageKey) + ' · '}{member(event.fromAssigneeId)} → {member(event.toAssigneeId)}</p>
              {event.note && <p className="assignment-note">{event.note}</p>}
            </li>
          ))}</ol>
        )}
      </section>
    </section>
  )
}

export function AssignmentPopover({ open, setOpen, ...props }: Props & { open: boolean; setOpen: (open: boolean) => void }) {
  const root = usePopoverDismiss(open, setOpen)
  const user = props.users.find((member) => member.id === props.task.currentAssigneeId)
  return <div className="collab-anchor assignment-anchor" ref={root}>
    <button type="button" className="ws-meta-chip owner-trigger" aria-expanded={open}
      aria-label={user ? `当前处理人，${user.displayName}` : '指派负责人'} title="当前处理人和阶段交接" onClick={() => setOpen(!open)}>
      {user ? <MemberName user={user} /> : <><UserRoundPlus size={13} />指派负责人</>}<ChevronDown size={12} />
    </button>
    {open && <AssignmentEditor {...props} close={() => setOpen(false)} />}
  </div>
}
