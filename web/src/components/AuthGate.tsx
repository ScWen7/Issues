import { useEffect, useRef, useState, type FormEvent } from 'react'
import { ArrowRight, X } from 'lucide-react'
import { api, ApiError } from '../api'
import type { User } from '../types'
import { BrandMark } from './Icons'

export function AuthGate({ setupRequired, onAuthenticated, onRefresh }: {
  setupRequired: boolean
  onAuthenticated: (user: User) => void
  onRefresh: () => void
}) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const username = String(data.get('username')).trim()
    const password = String(data.get('password'))
    setError('')
    if (setupRequired && password !== data.get('confirmation')) {
      setError('两次输入的密码不一致')
      return
    }
    setBusy(true)
    try {
      const result = setupRequired
        ? await api.setup({ username, displayName: String(data.get('displayName')).trim(), password })
        : await api.login({ username, password })
      onAuthenticated(result.user)
    } catch (err) {
      setError(err instanceof Error ? err.message : '连接失败，请重试')
      if (setupRequired && err instanceof ApiError && err.status === 409) onRefresh()
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="auth-screen">
      <form className="auth-card" onSubmit={submit}>
        <div className="auth-brand"><span className="sb-brand-mark"><BrandMark size={18} /></span>AgentPlatform</div>
        <h1>{setupRequired ? '初始化管理员账号' : '登录 AgentPlatform'}</h1>
        <label className="account-field">用户名
          <input className="input" name="username" required autoFocus autoComplete="username" autoCapitalize="none"
            spellCheck={false} minLength={setupRequired ? 2 : undefined} />
        </label>
        {setupRequired && <label className="account-field">显示姓名<input className="input" name="displayName" required autoComplete="name" /></label>}
        <label className="account-field">密码
          <input className="input" name="password" type="password" required autoComplete={setupRequired ? 'new-password' : 'current-password'}
            minLength={setupRequired ? 6 : undefined} placeholder={setupRequired ? '至少 6 个字符' : undefined} />
        </label>
        {setupRequired && <label className="account-field">确认密码<input className="input" name="confirmation" type="password" required autoComplete="new-password" /></label>}
        {error && <p className="form-error" role="alert">{error}</p>}
        <button className="btn primary auth-submit" type="submit" disabled={busy}>
          {busy ? '正在提交…' : setupRequired ? '创建并进入工作台' : '登录'}<ArrowRight size={14} />
        </button>
      </form>
    </main>
  )
}

export function PasswordDialog({ onClose, onSaved }: { onClose: () => void; onSaved: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    const el = dialog.current!
    el.showModal()
    return () => el.close()
  }, [])
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const newPassword = String(data.get('newPassword'))
    if (newPassword !== data.get('confirmation')) {
      setError('两次输入的新密码不一致')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api.changePassword({ currentPassword: String(data.get('currentPassword')), newPassword })
      onSaved()
    } catch (err) {
      setError(err instanceof ApiError && err.status === 401 ? '当前密码错误，请重新输入' : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <dialog className="account-dialog" ref={dialog} aria-labelledby="password-title" onCancel={onClose}>
      <form onSubmit={submit}>
        <div className="collab-heading"><h2 id="password-title">修改密码</h2>
          <button type="button" className="icon-btn" aria-label="关闭修改密码" onClick={onClose}><X size={15} /></button>
        </div>
        <label className="account-field">当前密码<input className="input" name="currentPassword" type="password" required autoComplete="current-password" /></label>
        <label className="account-field">新密码<input className="input" name="newPassword" type="password" required minLength={6} autoComplete="new-password" placeholder="至少 6 个字符" /></label>
        <label className="account-field">确认新密码<input className="input" name="confirmation" type="password" required autoComplete="new-password" /></label>
        {error && <p className="form-error" role="alert">{error}</p>}
        <div className="collab-actions"><button type="button" className="btn ghost" onClick={onClose}>取消</button>
          <button className="btn primary" type="submit" disabled={busy}>{busy ? '保存中…' : '保存密码'}</button></div>
      </form>
    </dialog>
  )
}
