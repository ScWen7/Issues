import { Fragment, useState, type FormEvent } from 'react'
import { Plus } from 'lucide-react'
import { api } from '../api'
import type { User, UserRole } from '../types'
import { MemberAvatar } from './MemberSelect'

function MemberForm({ user, onCancel, onSaved }: { user?: User; onCancel: () => void; onSaved: (user: User) => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const password = String(data.get('password'))
    const role: UserRole = data.get('role') === 'admin' ? 'admin' : 'member'
    const fields = {
      displayName: String(data.get('displayName')).trim(),
      title: String(data.get('title')).trim(),
      email: String(data.get('email')).trim(),
      role,
    }
    setBusy(true)
    setError('')
    try {
      const result = user
        ? await api.updateUser(user.id, { ...fields, password: password || undefined })
        : await api.createUser({ ...fields, username: String(data.get('username')).trim(), password })
      onSaved(result.user)
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="member-form" onSubmit={submit}>
      <div className="member-form-grid">
        {!user && <label className="account-field">用户名<input className="input" name="username" minLength={2} required autoFocus autoComplete="off" /></label>}
        <label className="account-field">显示姓名<input className="input" name="displayName" defaultValue={user?.displayName} autoFocus={!!user} required /></label>
        <label className="account-field">职位<input className="input" name="title" defaultValue={user?.title} placeholder="例如 产品、后端、测试" /></label>
        <label className="account-field">邮箱（可选）<input className="input" name="email" type="email" defaultValue={user?.email} /></label>
        <label className="account-field">系统角色<select className="select" name="role" defaultValue={user?.role || 'member'}><option value="member">成员</option><option value="admin">管理员</option></select></label>
        <label className="account-field">{user ? '重设密码' : '初始密码'}<input className="input" name="password" type="password" required={!user} minLength={6}
          autoComplete="new-password" placeholder={user ? '留空保留现有密码' : '至少 6 个字符'} /></label>
      </div>
      {error && <p className="form-error" role="alert">{error}</p>}
      <div className="collab-actions"><button className="btn ghost sm" type="button" onClick={onCancel}>取消</button>
        <button type="submit" className="btn primary sm" disabled={busy}>{busy ? '正在保存…' : user ? '保存修改' : '创建成员'}</button></div>
    </form>
  )
}

export function MembersPanel({ users, currentUser, onUserSaved, onNotify }: {
  users: User[]
  currentUser: User
  onUserSaved: (user: User) => void
  onNotify: (message: string, error?: boolean) => void
}) {
  const [editing, setEditing] = useState<string | null>(null)
  const [updating, setUpdating] = useState<string | null>(null)
  const admin = currentUser.role === 'admin'
  function saved(user: User) {
    onUserSaved(user)
    setEditing(null)
    onNotify('成员信息已保存')
  }
  async function toggle(user: User) {
    setUpdating(user.id)
    try {
      const result = await api.updateUser(user.id, { disabled: !user.disabled })
      onUserSaved(result.user)
      onNotify(user.disabled ? '成员已启用' : '成员已停用')
    } catch (err) {
      onNotify(err instanceof Error ? err.message : '更新失败', true)
    } finally {
      setUpdating(null)
    }
  }
  return (
    <section className="members-panel" aria-label="团队成员">
      <div className="collab-heading"><h2>团队成员 <span className="muted-3 tabular-nums">{users.length}</span></h2>
        {admin && <button type="button" className="btn secondary sm" onClick={() => setEditing('new')}><Plus size={14} />新增成员</button>}
      </div>
      <div className="member-list">
        {admin && editing === 'new' && <MemberForm onSaved={saved} onCancel={() => setEditing(null)} />}
        {users.map((user) => (
          <Fragment key={user.id}>
            <div className="team-member-row">
              <MemberAvatar user={user} />
              <div className="team-member-identity"><strong>{user.displayName}</strong><small>@{user.username}</small></div>
              <span className="team-member-title">{user.title || '—'}</span>
              <span>{user.role === 'admin' ? '管理员' : '成员'}</span>
              <span className="member-status"><span className={`status-dot ${user.disabled ? '' : 'ok'}`} />{user.disabled ? '已停用' : '启用'}</span>
              {admin && <div className="member-row-actions">
                <button type="button" className="btn ghost xs" onClick={() => setEditing(editing === user.id ? null : user.id)}>编辑</button>
                <button type="button" className="btn ghost xs" disabled={updating === user.id || currentUser.id === user.id}
                  title={currentUser.id === user.id ? '当前登录账号' : undefined} onClick={() => void toggle(user)}>{user.disabled ? '启用' : '停用'}</button>
              </div>}
            </div>
            {admin && editing === user.id && <MemberForm user={user} onSaved={saved} onCancel={() => setEditing(null)} />}
          </Fragment>
        ))}
      </div>
    </section>
  )
}
