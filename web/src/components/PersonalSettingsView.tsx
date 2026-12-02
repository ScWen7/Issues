import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { ArrowUpRight, KeyRound, Laptop, LogOut, Monitor, Moon, SlidersHorizontal, Sun, Terminal, UserRound } from 'lucide-react'
import { api, ApiError } from '../api'
import type { RunnerTokenCreateResponse, RuntimeProvidersResponse, ThemeMode, User } from '../types'
import { buildModelOptions, buildThinkingOptions, getThinkingCatalog } from '../utils'
import { MemberAvatar } from './MemberSelect'
import { MyRunnersPanel } from './MyRunnersPanel'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

export type PersonalTab = 'preferences' | 'account' | 'runners'

type LocalOpenTool = 'vscode' | 'cursor' | 'finder' | 'terminal'

const OPEN_TOOL_STORAGE_KEY = 'ap.ws.openTool'
const LOCAL_TOOLS: { id: LocalOpenTool; label: string }[] = [
  { id: 'vscode', label: 'VS Code' },
  { id: 'cursor', label: 'Cursor' },
  { id: 'finder', label: 'Finder' },
  { id: 'terminal', label: 'Terminal' },
]

function readStoredOpenTool(): LocalOpenTool {
  try {
    if (typeof window === 'undefined') return 'vscode'
    const raw = window.localStorage.getItem(OPEN_TOOL_STORAGE_KEY)
    if (raw === 'vscode' || raw === 'cursor' || raw === 'finder' || raw === 'terminal') return raw
  } catch {
    // ignore storage errors
  }
  return 'vscode'
}

function readSystemDark(): boolean {
  if (typeof window === 'undefined') return false
  return Boolean(window.matchMedia?.('(prefers-color-scheme: dark)').matches)
}

interface Props {
  currentUser: User
  theme: ThemeMode
  onChangeTheme: (theme: ThemeMode) => void
  runtimeProviders: RuntimeProvidersResponse | null
  defaultProvider: string
  defaultModel: string
  defaultThinkingLevel: string
  onChangeDefaultCli: (provider: string, model: string, thinkingLevel?: string) => void
  initialTab?: PersonalTab | null
  onClearInitialTab?: () => void
  onOpenPlatformRuntime: () => void
  onLogout: () => Promise<void>
  onNotify: (msg: string, isErr?: boolean) => void
}

export function PersonalSettingsView({
  currentUser,
  theme,
  onChangeTheme,
  runtimeProviders,
  defaultProvider,
  defaultModel,
  defaultThinkingLevel,
  onChangeDefaultCli,
  initialTab,
  onClearInitialTab,
  onOpenPlatformRuntime,
  onLogout,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<PersonalTab>(initialTab || 'preferences')
  const [openTool, setOpenTool] = useState<LocalOpenTool>(readStoredOpenTool)
  const [systemDark, setSystemDark] = useState<boolean>(readSystemDark)

  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [pwError, setPwError] = useState('')
  const [pwBusy, setPwBusy] = useState(false)
  const [runnerDisclosure, setRunnerDisclosure] = useState<RunnerTokenCreateResponse | null>(null)
  const [runnerDisclosureAt, setRunnerDisclosureAt] = useState<number | null>(null)

  function handleRunnerDisclosureChange(next: RunnerTokenCreateResponse | null) {
    setRunnerDisclosure(next)
    setRunnerDisclosureAt(next ? Date.now() : null)
  }

  useEffect(() => {
    if (initialTab) {
      setTab(initialTab)
      onClearInitialTab?.()
    }
  }, [initialTab, onClearInitialTab])

  useEffect(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    setSystemDark(mq.matches)
    const onChange = (e: MediaQueryListEvent) => setSystemDark(e.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])

  const providers = runtimeProviders?.providers ?? []
  const installedProviders = useMemo(() => providers.filter((p) => p.available), [providers])
  const selectedProvObj = useMemo(
    () => providers.find((p) => p.provider === defaultProvider) ?? installedProviders[0] ?? null,
    [providers, installedProviders, defaultProvider],
  )

  const cliOptions: PopoverOption[] = useMemo(
    () =>
      installedProviders.map((p) => ({
        value: p.provider,
        label: p.label,
        meta: p.models?.length ? `${p.models.length} 模型` : undefined,
        dot: 'ok' as const,
      })),
    [installedProviders],
  )

  const modelOptions: PopoverOption[] = useMemo(
    () => buildModelOptions(providers, selectedProvObj?.provider || '', defaultModel),
    [providers, selectedProvObj, defaultModel],
  )

  const thinkingOptions = useMemo(
    () =>
      buildThinkingOptions(
        providers,
        selectedProvObj?.provider || defaultProvider,
        defaultModel,
        defaultThinkingLevel,
      ),
    [providers, selectedProvObj, defaultProvider, defaultModel, defaultThinkingLevel],
  )

  function handleSelectOpenTool(tool: LocalOpenTool) {
    setOpenTool(tool)
    try {
      window.localStorage.setItem(OPEN_TOOL_STORAGE_KEY, tool)
    } catch {
      // ignore storage errors
    }
    onNotify(`已将默认打开工具设为 ${LOCAL_TOOLS.find((t) => t.id === tool)?.label ?? tool}`)
  }

  async function handlePasswordSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (newPassword !== confirmPassword) {
      setPwError('两次输入的新密码不一致')
      return
    }
    setPwBusy(true)
    setPwError('')
    try {
      await api.changePassword({ currentPassword, newPassword })
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      onNotify('密码已更新')
    } catch (err) {
      setPwError(err instanceof ApiError && err.status === 401 ? '当前密码错误，请重新输入' : String(err))
    } finally {
      setPwBusy(false)
    }
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>个人设置</h1>
          <span className="page-header-sub">
            仅影响当前浏览器与「{currentUser.displayName}」个人账号，不改变团队与项目配置
          </span>
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="个人设置分区">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'preferences'}
            className={`underline-tab ${tab === 'preferences' ? 'active' : ''}`}
            onClick={() => setTab('preferences')}
          >
            <SlidersHorizontal size={14} />
            <span>通用偏好</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'account'}
            className={`underline-tab ${tab === 'account' ? 'active' : ''}`}
            onClick={() => setTab('account')}
          >
            <UserRound size={14} />
            <span>账号与安全</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'runners'}
            className={`underline-tab ${tab === 'runners' ? 'active' : ''}`}
            onClick={() => setTab('runners')}
          >
            <Laptop size={14} />
            <span>我的开发机</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container" style={{ maxWidth: 820 }}>
          {tab === 'preferences' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">界面主题</div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
                  选择界面外观偏好，变更会立即保存并在当前浏览器的所有标签页同步生效。
                </p>
                <div className="personal-theme-grid" role="radiogroup" aria-label="界面主题">
                  {[
                    { key: 'light' as ThemeMode, label: '浅色模式', desc: '纯白高亮阅读与编码体验', Icon: Sun },
                    { key: 'dark' as ThemeMode, label: '深色模式', desc: '低眩光暗色工作环境', Icon: Moon },
                    {
                      key: 'system' as ThemeMode,
                      label: `跟随系统（当前${systemDark ? '深色' : '浅色'}）`,
                      desc: '自动同步系统外观设置',
                      Icon: Monitor,
                    },
                  ].map(({ key, label, desc, Icon }) => (
                    <button
                      key={key}
                      type="button"
                      role="radio"
                      aria-checked={theme === key}
                      className={`radio-card ${theme === key ? 'active' : ''}`}
                      onClick={() => onChangeTheme(key)}
                    >
                      <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                        <Icon size={14} />
                        <span className="radio-card-title">{label}</span>
                      </div>
                      <div className="radio-card-desc">{desc}</div>
                    </button>
                  ))}
                </div>
              </section>

              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, marginBottom: 4 }}>
                  <div className="section-heading" style={{ margin: 0 }}>新建对话默认 CLI 与模型</div>
                  <button
                    type="button"
                    className="link-btn"
                    style={{ fontSize: 12 }}
                    onClick={onOpenPlatformRuntime}
                  >
                    <span>查看本机已安装 CLI</span>
                    <ArrowUpRight size={12} />
                  </button>
                </div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 4, marginBottom: 12 }}>
                  仅用于新建「研发助手」对话时的初始默认值；你在单个对话输入框中临时切换模型不会覆写这里的配置。
                </p>

                {runtimeProviders && installedProviders.length === 0 ? (
                  <div className="step-inline-notice warn" style={{ margin: 0 }}>
                    <Terminal size={14} />
                    <span>当前本机未检测到可用 Coding CLI，请前往「平台管理 → 运行环境与 CLI」检查路径或重新扫描。</span>
                  </div>
                ) : (
                  <div className="platform-cli-defaults">
                    <div>
                      <label className="field-label">默认 CLI 工具</label>
                      <PopoverSelect
                        ariaLabel="默认对话 CLI 工具"
                        disabled={!runtimeProviders}
                        value={selectedProvObj?.provider || ''}
                        options={cliOptions}
                        onChange={(prov) => {
                          const p = providers.find((x) => x.provider === prov)
                          const nextMod = p?.defaultModel || p?.models?.[0]?.id || ''
                          const { levels } = getThinkingCatalog(providers, prov, nextMod)
                          const nextThink = levels.some((l) => l.value === defaultThinkingLevel) ? defaultThinkingLevel : ''
                          onChangeDefaultCli(prov, nextMod, nextThink)
                        }}
                      />
                    </div>
                    <div>
                      <label className="field-label">默认模型</label>
                      <PopoverSelect
                        ariaLabel="默认对话模型"
                        disabled={!runtimeProviders}
                        value={defaultModel}
                        options={modelOptions}
                        searchable={modelOptions.length > 6}
                        onChange={(mod) => {
                          const prov = selectedProvObj?.provider || defaultProvider
                          const { levels } = getThinkingCatalog(providers, prov, mod)
                          const nextThink = levels.some((l) => l.value === defaultThinkingLevel) ? defaultThinkingLevel : ''
                          onChangeDefaultCli(prov, mod, nextThink)
                        }}
                      />
                    </div>
                    {thinkingOptions.length > 0 && (
                      <div>
                        <label className="field-label">默认思考等级</label>
                        <PopoverSelect
                          ariaLabel="默认思考等级"
                          value={defaultThinkingLevel}
                          options={thinkingOptions}
                          onChange={(lv) =>
                            onChangeDefaultCli(selectedProvObj?.provider || defaultProvider, defaultModel, lv)
                          }
                        />
                      </div>
                    )}
                  </div>
                )}
              </section>

              <section className="surface-card">
                <div className="section-heading">本地开发工具偏好</div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
                  在任务工作台点击「打开工作区」时默认使用的本机工具，在任务页修改也会同步更新此偏好。
                </p>
                <div className="seg-tabs" role="radiogroup" aria-label="本地开发工具偏好">
                  {LOCAL_TOOLS.map((tool) => (
                    <button
                      key={tool.id}
                      type="button"
                      role="radio"
                      aria-checked={openTool === tool.id}
                      className={`seg-tab ${openTool === tool.id ? 'active' : ''}`}
                      onClick={() => handleSelectOpenTool(tool.id)}
                    >
                      {tool.label}
                    </button>
                  ))}
                </div>
              </section>
            </div>
          )}

          {tab === 'account' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card personal-profile-card">
                <div className="personal-profile-head">
                  <MemberAvatar user={currentUser} />
                  <div className="personal-profile-info">
                    <strong>{currentUser.displayName}</strong>
                    <span className="mono muted-3">@{currentUser.username}</span>
                  </div>
                  <span className="muted" style={{ fontSize: 12.5 }}>
                    {currentUser.role === 'admin' ? '管理员' : '团队成员'}
                  </span>
                </div>
                <div className="context-kv">
                  <span className="muted">职位分工</span>
                  <span>{currentUser.title || '未填写'}</span>
                </div>
                <div className="context-kv">
                  <span className="muted">联系邮箱</span>
                  <span>{currentUser.email || '未填写'}</span>
                </div>
              </section>

              <section className="surface-card">
                <div className="section-heading" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <KeyRound size={13} />
                  <span>修改登录密码</span>
                </div>
                <form className="personal-password-form" onSubmit={(e) => void handlePasswordSubmit(e)}>
                  <div className="field-group">
                    <label className="field-label" htmlFor="personal-cur-pw">当前密码</label>
                    <input
                      id="personal-cur-pw"
                      className="input"
                      type="password"
                      required
                      autoComplete="current-password"
                      value={currentPassword}
                      onChange={(e) => setCurrentPassword(e.target.value)}
                    />
                  </div>
                  <div className="personal-pw-grid">
                    <div className="field-group">
                      <label className="field-label" htmlFor="personal-new-pw">新密码</label>
                      <input
                        id="personal-new-pw"
                        className="input"
                        type="password"
                        required
                        minLength={6}
                        autoComplete="new-password"
                        placeholder="至少 6 个字符"
                        value={newPassword}
                        onChange={(e) => setNewPassword(e.target.value)}
                      />
                    </div>
                    <div className="field-group">
                      <label className="field-label" htmlFor="personal-confirm-pw">确认新密码</label>
                      <input
                        id="personal-confirm-pw"
                        className="input"
                        type="password"
                        required
                        autoComplete="new-password"
                        value={confirmPassword}
                        onChange={(e) => setConfirmPassword(e.target.value)}
                      />
                    </div>
                  </div>
                  {pwError && <p className="form-error" role="alert">{pwError}</p>}
                  <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
                    <button type="submit" className="btn primary sm" disabled={pwBusy}>
                      {pwBusy ? '保存中…' : '更新密码'}
                    </button>
                  </div>
                </form>
              </section>

              <section className="surface-card personal-logout-row">
                <div>
                  <div className="section-heading" style={{ marginBottom: 2 }}>当前登录会话</div>
                  <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
                    退出当前账号会话并返回登录页面。
                  </p>
                </div>
                <button
                  type="button"
                  className="btn danger-outline sm"
                  onClick={() => void onLogout().catch((err) => onNotify(String(err), true))}
                >
                  <LogOut size={13} />
                  <span>退出登录</span>
                </button>
              </section>
            </div>
          )}

          {tab === 'runners' && (
            <MyRunnersPanel
              currentUser={currentUser}
              disclosure={runnerDisclosure}
              disclosureCreatedAt={runnerDisclosureAt}
              onDisclosureChange={handleRunnerDisclosureChange}
              onOpenPlatformRuntime={onOpenPlatformRuntime}
              onNotify={onNotify}
            />
          )}
        </div>
      </div>
    </div>
  )
}
