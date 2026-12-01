import { useState } from 'react'
import { Bell, CheckCheck } from 'lucide-react'
import type { Notification, Task, User } from '../types'
import { formatRelativeTime } from '../utils'
import { usePopoverDismiss } from './usePopoverDismiss'

export interface NotificationPopoverProps {
  notifications: Notification[]
  unreadCount: number
  users: User[]
  tasks: Task[]
  onRefresh: () => void
  onOpenNotification: (notification: Notification) => void
  onReadAll: () => Promise<void>
}

export function NotificationPopover({ notifications, unreadCount, users, tasks, onRefresh, onOpenNotification, onReadAll }: NotificationPopoverProps) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const root = usePopoverDismiss(open, setOpen)

  async function readAll() {
    setBusy(true)
    try {
      await onReadAll()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="collab-anchor bell-anchor" ref={root}>
      <button type="button" className={`sb-icon-btn bell-trigger ${open ? 'active' : ''}`}
        aria-label={`站内通知，${unreadCount} 条未读`} title="站内通知" aria-expanded={open}
        onClick={() => {
          if (!open) onRefresh()
          setOpen(!open)
        }}>
        <Bell size={16} />
        {unreadCount > 0 && <span className="bell-count tabular-nums">{unreadCount > 99 ? '99+' : unreadCount}</span>}
      </button>
      {open && (
        <section className="collab-popover notifications-panel" aria-label="站内通知">
          <div className="collab-heading"><h2>站内通知</h2>
            <button type="button" className="btn ghost xs" disabled={!unreadCount || busy}
              onClick={() => void readAll()}>
              <CheckCheck size={13} />全部标为已读
            </button>
          </div>
          <div className="notification-list">
            {notifications.length === 0 && <p className="collab-empty">暂无通知</p>}
            {notifications.map((n) => {
              const actor = users.find((u) => u.id === n.actorId)
              const task = tasks.find((t) => t.id === n.taskId)
              return <button type="button" key={n.id} className={`notification-row ${n.readAt ? '' : 'unread'}`}
                onClick={() => {
                  setOpen(false)
                  onOpenNotification(n)
                }}>
                <span className="notification-dot" aria-label={n.readAt ? '已读' : '未读'} />
                <span className="notification-copy">
                  <strong>{n.title}</strong>
                  {task && <span>{task.title}</span>}
                  {n.body && <span className="notification-note">{n.body}</span>}
                  <small>{actor?.displayName || (n.actorId ? '团队成员' : '系统')} · <time dateTime={n.createdAt} title={new Date(n.createdAt).toLocaleString()}>{formatRelativeTime(n.createdAt)}</time></small>
                </span>
              </button>
            })}
          </div>
        </section>
      )}
    </div>
  )
}
