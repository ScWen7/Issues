import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import {
  AlertCircle,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  KeyRound,
  Laptop,
  RefreshCw,
  X,
} from 'lucide-react'
import { api } from '../api'
import type {
  RunnerSummary,
  RunnerTokenCreateResponse,
  RunnerTokenInfo,
  User,
} from '../types'
import { copyTextToClipboard, formatRelativeTime } from '../utils'

export const RUNNER_STALE_MS = 90_000

export function isRunnerHealthy(runner: RunnerSummary, nowMs = Date.now()): boolean {
  if (!runner.online) return false
  const ts = Date.parse(runner.lastSeen)
  if (Number.isNaN(ts)) return false
  return nowMs - ts < RUNNER_STALE_MS
}

export function RunnerMachineRow({
  runner,
  ownerName,
  isMine,
  showOwnerMeta,
}: {
  runner: RunnerSummary
  ownerName?: string
  isMine: boolean
  showOwnerMeta?: boolean
}) {
  const healthy = isRunnerHealthy(runner)
  const providers = runner.providers ?? []
  const repoEntries = Object.entries(runner.repos ?? {}).sort(([a], [b]) => a.localeCompare(b))
  const osArch = [runner.os, runner.arch].filter(Boolean).join('/')
  const heartbeat = formatRelativeTime(runner.lastSeen)

  return (
    <div
      className="list-row"
      style={{ alignItems: 'flex-start', padding: '12px 14px', cursor: 'default' }}
    >
      <span
        className={`status-dot ${healthy ? 'ok' : 'warn'}`}
        style={{ marginTop: 6 }}
        title={healthy ? '在线' : '心跳延迟'}
      />
      <div className="list-row-main">
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <span className="list-row-title">{runner.hostname || runner.runnerId}</span>
          {showOwnerMeta && isMine && <span className="tag accent">我</span>}
          {showOwnerMeta && !isMine && ownerName && (
            <span className="muted" style={{ fontSize: 12 }}>{ownerName}</span>
          )}
          {osArch && (
            <span className="mono muted-3" style={{ fontSize: 12 }}>{osArch}</span>
          )}
          {runner.shareNoCode && <span className="tag">仅无代码步骤</span>}
        </div>

        {providers.length > 0 && (
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 5, marginTop: 7 }}>
            {providers.slice(0, 4).map((prov) => (
              <span key={prov} className="tag mono">{prov}</span>
            ))}
            {providers.length > 4 && (
              <span className="tag">+{providers.length - 4}</span>
            )}
          </div>
        )}

        {repoEntries.length > 0 && (
          isMine ? (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 3, marginTop: 7 }}>
              {repoEntries.map(([key, localPath]) => (
                <div
                  key={key}
                  className="list-row-sub"
                  style={{ fontSize: 12 }}
                  title={localPath || key}
                >
                  <span className="mono">{key}</span>
                  {localPath && (
                    <span className="mono muted-3"> · {localPath}</span>
                  )}
                </div>
              ))}
            </div>
          ) : (
            <div className="list-row-sub" style={{ marginTop: 7, whiteSpace: 'normal' }}>
              <span>仓库 · {repoEntries.map(([key]) => key).join('、')}</span>
              <span className="muted-3"> · 同事本机路径已隐藏</span>
            </div>
          )
        )}
      </div>

      <div className="list-row-meta" style={{ alignItems: 'flex-end', gap: 4 }}>
        {runner.activeCalls > 0 ? (
          <span className="tag accent tabular-nums">运行中 {runner.activeCalls}</span>
        ) : (
          <span className="muted-3" style={{ fontSize: 12 }}>空闲</span>
        )}
        <span className="muted-3 tabular-nums" style={{ fontSize: 11.5 }}>
          {heartbeat ? `心跳 ${heartbeat}` : '在线'}
        </span>
      </div>
    </div>
  )
}

interface Props {
  currentUser: User
  disclosure: RunnerTokenCreateResponse | null
  disclosureCreatedAt: number | null
  onDisclosureChange: (next: RunnerTokenCreateResponse | null) => void
  onOpenPlatformRuntime?: () => void
  onRunnersRefreshed?: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function MyRunnersPanel({
  currentUser,
  disclosure,
  disclosureCreatedAt,
  onDisclosureChange,
  onRunnersRefreshed,
  onNotify,
}: Props) {
  const [tokens, setTokens] = useState<RunnerTokenInfo[] | null>(null)
  const [tokensError, setTokensError] = useState('')
  const [runners, setRunners] = useState<RunnerSummary[] | null>(null)
  const [runnersError, setRunnersError] = useState('')
  const [refreshingRunners, setRefreshingRunners] = useState(false)

  const [label, setLabel] = useState('')
  const [creating, setCreating] = useState(false)
  const [createError, setCreateError] = useState('')

  const [copiedField, setCopiedField] = useState<'command' | 'token' | null>(null)
  const [copiedEver, setCopiedEver] = useState(false)
  const [confirmClose, setConfirmClose] = useState(false)
  const copyTimerRef = useRef<number | null>(null)

  const [confirmRevokePrefix, setConfirmRevokePrefix] = useState<string | null>(null)
  const [revokingPrefix, setRevokingPrefix] = useState<string | null>(null)
  const [showRevoked, setShowRevoked] = useState(false)

  useEffect(() => {
    setCopiedField(null)
    setCopiedEver(false)
    setConfirmClose(false)
  }, [disclosure?.tokenPrefix])

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current)
    }
  }, [])

  const loadTokens = useCallback(async () => {
    try {
      const res = await api.listRunnerTokens()
      setTokens(res.tokens ?? [])
      setTokensError('')
    } catch (err) {
      setTokensError(err instanceof Error ? err.message : String(err))
    }
  }, [])

  const lastMyRunnerCountRef = useRef<number | null>(null)

  const loadRunners = useCallback(
    async (showSpinner = false) => {
      if (showSpinner) setRefreshingRunners(true)
      try {
        const res = await api.listRunners()
        const nextRunners = res.runners ?? []
        setRunners(nextRunners)
        setRunnersError('')
        const myOnlineCount = nextRunners.filter(
          (r) => r.memberId === currentUser.id && isRunnerHealthy(r),
        ).length
        const countChanged =
          lastMyRunnerCountRef.current !== null && lastMyRunnerCountRef.current !== myOnlineCount
        lastMyRunnerCountRef.current = myOnlineCount
        if (showSpinner || countChanged) {
          onRunnersRefreshed?.()
        }
      } catch (err) {
        setRunnersError(err instanceof Error ? err.message : String(err))
      } finally {
        if (showSpinner) setRefreshingRunners(false)
      }
    },
    [currentUser.id, onRunnersRefreshed],
  )

  useEffect(() => {
    void loadTokens()
  }, [loadTokens])

  useEffect(() => {
    void loadRunners(false)
    const intervalMs = disclosure ? 3000 : 15000
    const timer = window.setInterval(() => {
      void loadRunners(false)
    }, intervalMs)
    return () => window.clearInterval(timer)
  }, [disclosure, loadRunners])

  const { activeTokens, revokedTokens } = useMemo(() => {
    const active: RunnerTokenInfo[] = []
    const revoked: RunnerTokenInfo[] = []
    for (const tok of tokens ?? []) {
      if (tok.revokedAt) revoked.push(tok)
      else active.push(tok)
    }
    active.sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))
    revoked.sort((a, b) => Date.parse(b.revokedAt || b.createdAt) - Date.parse(a.revokedAt || a.createdAt))
    return { activeTokens: active, revokedTokens: revoked }
  }, [tokens])

  const myRunners = useMemo(() => {
    const list = (runners ?? []).filter((r) => r.memberId === currentUser.id)
    list.sort((a, b) => (a.hostname || a.runnerId).localeCompare(b.hostname || b.runnerId))
    return list
  }, [runners, currentUser.id])

  const connectedAfterDisclosure = useMemo(() => {
    if (!disclosure || !disclosureCreatedAt) return null
    return (
      myRunners.find((r) => {
        if (!r.online) return false
        const seenMs = Date.parse(r.lastSeen)
        return !Number.isNaN(seenMs) && seenMs >= disclosureCreatedAt - 5000
      }) ?? null
    )
  }, [disclosure, disclosureCreatedAt, myRunners])

  async function handleCreateToken(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (creating || disclosure !== null) return
    setCreating(true)
    setCreateError('')
    try {
      const created = await api.createRunnerToken(label.trim() || undefined)
      onDisclosureChange(created)
      setLabel('')
      await loadTokens()
    } catch (err) {
      setCreateError(err instanceof Error ? err.message : String(err))
    } finally {
      setCreating(false)
    }
  }

  async function handleCopy(text: string, field: 'command' | 'token') {
    const ok = await copyTextToClipboard(text)
    if (!ok) {
      onNotify('复制失败，请手动选中上方命令复制', true)
      return
    }
    setCopiedEver(true)
    setConfirmClose(false)
    setCopiedField(field)
    if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current)
    copyTimerRef.current = window.setTimeout(() => setCopiedField(null), 2000)
  }

  async function handleRevoke(prefix: string) {
    if (revokingPrefix) return
    setRevokingPrefix(prefix)
    try {
      await api.revokeRunnerToken(prefix)
      setConfirmRevokePrefix(null)
      if (disclosure?.tokenPrefix === prefix) {
        onDisclosureChange(null)
      }
      onNotify(`已吊销令牌 ${prefix}…`)
      await loadTokens()
    } catch (err) {
      setConfirmRevokePrefix(null)
      onNotify(err instanceof Error ? err.message : String(err), true)
    } finally {
      setRevokingPrefix(null)
    }
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      <section className="surface-card">
        <div className="section-heading">连接我的开发机</div>
        <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
          生成个人连接令牌后，在你的开发机终端执行连接命令，这台机器就能作为执行机领取你的任务。令牌和你的账号绑定，请勿分享。
        </p>

        <form
          style={{ display: 'flex', alignItems: 'flex-end', gap: 8, flexWrap: 'wrap' }}
          onSubmit={(e) => void handleCreateToken(e)}
        >
          <div style={{ flex: '1 1 240px', minWidth: 200 }}>
            <label className="field-label" htmlFor="runner-token-label">令牌备注（可选）</label>
            <input
              id="runner-token-label"
              className="input"
              maxLength={40}
              placeholder="例如：公司 MacBook / 家里台式机"
              value={label}
              disabled={creating || disclosure !== null}
              onChange={(e) => setLabel(e.target.value)}
            />
          </div>
          <button
            type="submit"
            className="btn primary sm"
            disabled={creating || disclosure !== null}
          >
            <KeyRound size={13} />
            <span>{creating ? '生成中…' : '生成连接令牌'}</span>
          </button>
        </form>

        {disclosure !== null && (
          <p className="muted-3" style={{ fontSize: 12, margin: '8px 0 0' }}>
            请先复制并关闭下方的令牌卡片，再生成新令牌
          </p>
        )}

        {createError && (
          <p className="form-error" role="alert" style={{ marginTop: 8, marginBottom: 0 }}>
            生成令牌失败：{createError}
          </p>
        )}

        {disclosure && (
          <div
            className="surface-card hero-warning"
            style={{ marginTop: 14, display: 'flex', flexDirection: 'column', gap: 10 }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <AlertCircle size={15} style={{ color: 'var(--warn)', flexShrink: 0 }} />
              <strong style={{ fontSize: 13 }}>新令牌已生成，只显示这一次</strong>
              <span className="tag warn mono">{disclosure.tokenPrefix}…</span>
              {disclosure.label && <span className="tag">{disclosure.label}</span>}
            </div>

            <div>
              <label className="field-label">在开发机终端执行以下命令</label>
              <pre className="code-block">{disclosure.command}</pre>
            </div>

            {disclosure.serverUrl && (
              <div className="context-kv">
                <span className="muted">平台地址</span>
                <span className="mono">{disclosure.serverUrl}</span>
              </div>
            )}

            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                flexWrap: 'wrap',
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => void handleCopy(disclosure.command, 'command')}
                >
                  {copiedField === 'command' ? <Check size={13} /> : <Copy size={13} />}
                  <span>{copiedField === 'command' ? '已复制' : '复制连接命令'}</span>
                </button>
                <button
                  type="button"
                  className="btn ghost sm"
                  onClick={() => void handleCopy(disclosure.token, 'token')}
                >
                  {copiedField === 'token' ? <Check size={13} /> : <Copy size={13} />}
                  <span>{copiedField === 'token' ? '已复制' : '仅复制令牌'}</span>
                </button>
              </div>

              {confirmClose ? (
                <div style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                  <span style={{ fontSize: 12, color: 'var(--danger)' }}>
                    关闭后无法再次查看此令牌
                  </span>
                  <button
                    type="button"
                    className="btn danger xs"
                    onClick={() => {
                      setConfirmClose(false)
                      onDisclosureChange(null)
                    }}
                  >
                    仍然关闭
                  </button>
                  <button
                    type="button"
                    className="icon-btn"
                    title="取消"
                    onClick={() => setConfirmClose(false)}
                  >
                    <X size={13} />
                  </button>
                </div>
              ) : (
                <button
                  type="button"
                  className="btn secondary sm"
                  onClick={() => {
                    if (copiedEver) onDisclosureChange(null)
                    else setConfirmClose(true)
                  }}
                >
                  我已保存，关闭
                </button>
              )}
            </div>

            <div style={{ display: 'flex', alignItems: 'center', gap: 7, fontSize: 12 }}>
              {connectedAfterDisclosure ? (
                <>
                  <span className="status-dot ok" />
                  <span>已连接：{connectedAfterDisclosure.hostname || connectedAfterDisclosure.runnerId}</span>
                </>
              ) : (
                <>
                  <span className="status-dot running" />
                  <span className="muted">等待开发机连接…</span>
                </>
              )}
            </div>
          </div>
        )}
      </section>

      <section className="surface-card">
        <div className="list-group-head" style={{ paddingTop: 0 }}>
          <span>连接令牌</span>
          <span className="tabular-nums">{activeTokens.length} 个有效</span>
        </div>

        {tokensError ? (
          <div className="step-inline-notice danger" style={{ borderRadius: 8, margin: 0 }}>
            <AlertCircle size={14} />
            <span>加载失败：{tokensError}</span>
            <button type="button" className="link-btn" onClick={() => void loadTokens()}>
              重试
            </button>
          </div>
        ) : tokens === null ? (
          <div className="muted-3" style={{ fontSize: 12.5, padding: '8px 0' }}>
            正在加载…
          </div>
        ) : activeTokens.length === 0 ? (
          <div className="empty-state" style={{ padding: '24px 16px' }}>
            <KeyRound size={24} />
            <h3>{revokedTokens.length > 0 ? '没有有效的连接令牌' : '还没有连接令牌'}</h3>
            <p>
              {revokedTokens.length > 0
                ? `已吊销的 ${revokedTokens.length} 个令牌不能再用于连接，请生成新令牌。`
                : '生成一个令牌，即可把你的开发机接入为执行机。'}
            </p>
          </div>
        ) : (
          <div className="list-table">
            {activeTokens.map((tok) => {
              const isConfirming = confirmRevokePrefix === tok.tokenPrefix
              const isRevoking = revokingPrefix === tok.tokenPrefix
              const createdLabel = formatRelativeTime(tok.createdAt)
              return (
                <div
                  key={tok.tokenPrefix}
                  className="list-row"
                  style={{ cursor: 'default' }}
                >
                  <span className="status-dot ok" />
                  <div className="list-row-main">
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                      <span className="list-row-title">{tok.label || '未命名令牌'}</span>
                      <span className="tag mono">{tok.tokenPrefix}…</span>
                    </div>
                    <div className="list-row-sub">
                      创建于 {createdLabel || tok.createdAt}
                    </div>
                  </div>
                  <div className="list-row-actions visible" style={{ gap: 8 }}>
                    {isConfirming ? (
                      <>
                        <span className="muted-3" style={{ fontSize: 12 }}>
                          吊销后该令牌立即失效
                        </span>
                        <button
                          type="button"
                          className="btn danger xs"
                          disabled={isRevoking}
                          onClick={() => void handleRevoke(tok.tokenPrefix)}
                        >
                          {isRevoking ? '吊销中…' : '确认吊销'}
                        </button>
                        <button
                          type="button"
                          className="icon-btn"
                          title="取消"
                          disabled={isRevoking}
                          onClick={() => setConfirmRevokePrefix(null)}
                        >
                          <X size={13} />
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        className="btn danger-outline xs"
                        disabled={Boolean(revokingPrefix)}
                        onClick={() => setConfirmRevokePrefix(tok.tokenPrefix)}
                      >
                        吊销
                      </button>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        )}

        {revokedTokens.length > 0 && (
          <div style={{ marginTop: 12 }}>
            <button
              type="button"
              className="btn ghost sm"
              style={{ paddingLeft: 4 }}
              onClick={() => setShowRevoked((v) => !v)}
            >
              {showRevoked ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
              <span>已吊销的令牌（{revokedTokens.length}）</span>
            </button>
            {showRevoked && (
              <div className="list-table" style={{ marginTop: 8 }}>
                {revokedTokens.map((tok) => (
                  <div
                    key={`revoked-${tok.tokenPrefix}`}
                    className="list-row muted-3"
                    style={{ cursor: 'default' }}
                  >
                    <span className="status-dot" />
                    <div className="list-row-main">
                      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                        <span className="list-row-title muted-3">{tok.label || '未命名令牌'}</span>
                        <span className="tag mono">{tok.tokenPrefix}…</span>
                      </div>
                    </div>
                    <span className="tag">
                      已吊销 · {tok.revokedAt ? formatRelativeTime(tok.revokedAt) : ''}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </section>

      <section className="surface-card">
        <div
          className="list-group-head"
          style={{ paddingTop: 0, display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}
        >
          <span>我名下的在线开发机</span>
          <div style={{ display: 'inline-flex', alignItems: 'center', gap: 10 }}>
            <button
              type="button"
              className="btn ghost xs"
              disabled={refreshingRunners}
              onClick={() => void loadRunners(true)}
            >
              <RefreshCw size={12} className={refreshingRunners ? 'spin' : ''} />
              <span>刷新</span>
            </button>
          </div>
        </div>

        {runnersError ? (
          <div className="step-inline-notice danger" style={{ borderRadius: 8, margin: 0 }}>
            <AlertCircle size={14} />
            <span>加载失败：{runnersError}</span>
            <button type="button" className="link-btn" onClick={() => void loadRunners(true)}>
              重试
            </button>
          </div>
        ) : runners === null ? (
          <div className="muted-3" style={{ fontSize: 12.5, padding: '8px 0' }}>
            正在加载…
          </div>
        ) : myRunners.length === 0 ? (
          <div className="empty-state" style={{ padding: '24px 16px' }}>
            <Laptop size={24} />
            <h3>暂无在线开发机</h3>
            <p>
              {activeTokens.length === 0
                ? '先在上方生成连接令牌，然后在开发机上执行连接命令。'
                : '你的开发机暂时不在线。执行连接命令后，这里会在几秒内出现；如果一直不出现，检查开发机能否访问当前平台地址。'}
            </p>
          </div>
        ) : (
          <div className="list-table">
            {myRunners.map((runner) => (
              <RunnerMachineRow key={runner.runnerId} runner={runner} isMine />
            ))}
          </div>
        )}
      </section>
    </div>
  )
}
