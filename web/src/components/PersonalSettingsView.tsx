import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import {
  AlertCircle,
  ArrowRight,
  Check,
  ChevronDown,
  ChevronRight,
  KeyRound,
  Laptop,
  Layers,
  Monitor,
  Moon,
  Plus,
  RefreshCw,
  Save,
  SlidersHorizontal,
  Star,
  Sun,
  Terminal,
  Trash2,
  UserRound,
} from 'lucide-react'
import { api, ApiError } from '../api'
import type {
  Agent,
  AliasConfig,
  ModelSpec,
  ProjectStageSOPItem,
  RunnerTokenCreateResponse,
  RuntimeProvidersResponse,
  StageKey,
  ThemeMode,
  User,
  WorkflowTemplate,
} from '../types'
import {
  buildModelOptions,
  buildProviderOptions,
  buildThinkingOptions,
  collectAgentAliasUsages,
  collectStageSOPAliasUsages,
  collectWorkflowAliasUsages,
  getThinkingCatalog,
} from '../utils'
import { MemberAvatar } from './MemberSelect'
import { MyRunnersPanel } from './MyRunnersPanel'
import { PopoverSelect } from './PopoverSelect'

export type PersonalTab = 'account' | 'runners' | 'aliases' | 'preferences'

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
  personalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  cliInventory: RuntimeProvidersResponse['providers'] | null
  workflows: WorkflowTemplate[]
  stageSops: ProjectStageSOPItem[]
  agents: Agent[]
  initialTab?: PersonalTab | null
  onClearInitialTab?: () => void
  onRescanProviders: () => Promise<void>
  onAliasesSaved: (cfg: AliasConfig) => Promise<void>
  onDirtyChange?: (dirty: boolean) => void
  onOpenWorkflow: (wfId: string) => void
  onOpenStageSOP?: (stageKey?: StageKey) => void
  onOpenAgents: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function PersonalSettingsView({
  currentUser,
  theme,
  onChangeTheme,
  personalAliases,
  runtimeProviders,
  cliInventory,
  workflows,
  stageSops,
  agents,
  initialTab,
  onClearInitialTab,
  onRescanProviders,
  onAliasesSaved,
  onDirtyChange,
  onOpenWorkflow,
  onOpenStageSOP,
  onOpenAgents,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<PersonalTab>(initialTab || 'account')
  const [openTool, setOpenTool] = useState<LocalOpenTool>(readStoredOpenTool)
  const [systemDark, setSystemDark] = useState<boolean>(readSystemDark)

  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [pwError, setPwError] = useState('')
  const [pwBusy, setPwBusy] = useState(false)
  const [runnerDisclosure, setRunnerDisclosure] = useState<RunnerTokenCreateResponse | null>(null)
  const [runnerDisclosureAt, setRunnerDisclosureAt] = useState<number | null>(null)

  const [scanning, setScanning] = useState(false)
  const [showUninstalled, setShowUninstalled] = useState(false)

  const [allWorkflows, setAllWorkflows] = useState<WorkflowTemplate[]>(workflows)
  const [platformStageSops, setPlatformStageSops] = useState<ProjectStageSOPItem[]>([])
  const [draftDefaultAlias, setDraftDefaultAlias] = useState<string>(
    () => personalAliases?.defaultAlias || 'implementer',
  )
  const [draftAliases, setDraftAliases] = useState<Record<string, ModelSpec>>(
    () => structuredClone(personalAliases?.aliases ?? {}),
  )
  const [savingAliases, setSavingAliases] = useState(false)
  const [addingAlias, setAddingAlias] = useState(false)
  const [newAliasKey, setNewAliasKey] = useState('')
  const [newAliasProvider, setNewAliasProvider] = useState('')
  const [newAliasModel, setNewAliasModel] = useState('')
  const [newAliasThinking, setNewAliasThinking] = useState('')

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

  useEffect(() => {
    setAllWorkflows(workflows)
    if (tab !== 'aliases') return
    void api
      .listWorkflows()
      .then((res) => {
        if (res.workflows?.length) setAllWorkflows(res.workflows)
      })
      .catch(() => {})
    void api
      .listPlatformStageSOPs()
      .then((res) => {
        if (res.stageSops?.length) setPlatformStageSops(res.stageSops)
      })
      .catch(() => {})
  }, [tab, workflows])

  useEffect(() => {
    if (!personalAliases) return
    setDraftDefaultAlias(personalAliases.defaultAlias || 'implementer')
    setDraftAliases(structuredClone(personalAliases.aliases ?? {}))
  }, [personalAliases])

  const localCLIs = runtimeProviders?.providers ?? cliInventory ?? []
  const providers = runtimeProviders?.providers ?? localCLIs
  const installedProviders = useMemo(() => localCLIs.filter((p) => p.available), [localCLIs])
  const needsConfigProviders = useMemo(
    () => localCLIs.filter((p) => !p.available && Boolean(p.hint)),
    [localCLIs],
  )
  const uninstalledProviders = useMemo(
    () => localCLIs.filter((p) => !p.available && !p.hint),
    [localCLIs],
  )
  const installedProviderSet = useMemo(
    () => new Set(installedProviders.map((p) => p.provider)),
    [installedProviders],
  )

  const mergedStageSops = useMemo(() => {
    const byStage = new Map<string, ProjectStageSOPItem>()
    for (const s of platformStageSops) byStage.set(`plat:${s.stageKey}`, s)
    for (const s of stageSops) byStage.set(`proj:${s.stageKey}`, s)
    return Array.from(byStage.values())
  }, [platformStageSops, stageSops])

  const sopStageUsages = useMemo(() => collectStageSOPAliasUsages(mergedStageSops), [mergedStageSops])
  const wfAliasUsages = useMemo(() => collectWorkflowAliasUsages(allWorkflows), [allWorkflows])
  const agentAliasUsages = useMemo(() => collectAgentAliasUsages(agents), [agents])

  const allAliasKeys = useMemo(() => {
    const set = new Set<string>([
      'implementer',
      'strong',
      'fast',
      'reviewer',
      'codex-clarify',
      ...Array.from(sopStageUsages.keys()),
      ...Array.from(wfAliasUsages.keys()),
      ...Array.from(agentAliasUsages.keys()),
      ...Object.keys(draftAliases),
    ])
    return Array.from(set).sort((a, b) => {
      const aUsed =
        (sopStageUsages.get(a)?.length ?? 0) > 0 ||
        (wfAliasUsages.get(a)?.length ?? 0) > 0 ||
        (agentAliasUsages.get(a)?.length ?? 0) > 0
      const bUsed =
        (sopStageUsages.get(b)?.length ?? 0) > 0 ||
        (wfAliasUsages.get(b)?.length ?? 0) > 0 ||
        (agentAliasUsages.get(b)?.length ?? 0) > 0
      const aMapped = Boolean(draftAliases[a]?.provider)
      const bMapped = Boolean(draftAliases[b]?.provider)
      if (aUsed && !aMapped && !(bUsed && !bMapped)) return -1
      if (bUsed && !bMapped && !(aUsed && !aMapped)) return 1
      if (aUsed !== bUsed) return aUsed ? -1 : 1
      return a.localeCompare(b)
    })
  }, [sopStageUsages, wfAliasUsages, agentAliasUsages, draftAliases])

  const unmappedRequiredCount = useMemo(() => {
    const referenced = new Set<string>([
      ...Array.from(sopStageUsages.keys()),
      ...Array.from(wfAliasUsages.keys()),
      ...Array.from(agentAliasUsages.keys()),
    ])
    return Array.from(referenced).filter((k) => !draftAliases[k]?.provider).length
  }, [sopStageUsages, wfAliasUsages, agentAliasUsages, draftAliases])

  const aliasesDirty = useMemo(() => {
    if (!personalAliases) return false
    if ((personalAliases.defaultAlias || 'implementer') !== draftDefaultAlias) return true
    return JSON.stringify(personalAliases.aliases ?? {}) !== JSON.stringify(draftAliases)
  }, [personalAliases, draftDefaultAlias, draftAliases])

  useEffect(() => {
    onDirtyChange?.(aliasesDirty)
    return () => onDirtyChange?.(false)
  }, [aliasesDirty, onDirtyChange])

  const handleRescan = useCallback(async () => {
    setScanning(true)
    try {
      await onRescanProviders()
      onNotify('已重新扫描本地 CLI 与可用模型')
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setScanning(false)
    }
  }, [onRescanProviders, onNotify])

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

  function updateAliasSpec(alias: string, patch: Partial<ModelSpec>) {
    setDraftAliases((prev) => {
      const cur = prev[alias] ?? { provider: '', model: '' }
      return {
        ...prev,
        [alias]: {
          ...cur,
          ...patch,
        },
      }
    })
  }

  function removeAliasEntry(alias: string) {
    setDraftAliases((prev) => {
      const next = { ...prev }
      delete next[alias]
      return next
    })
  }

  function handleAddAliasRow() {
    const key = newAliasKey.trim()
    if (!key) {
      onNotify('请输入模型别名（如 architect 或 reviewer）', true)
      return
    }
    const prov = newAliasProvider || installedProviders[0]?.provider || ''
    if (!prov) {
      onNotify('请先在「我的开发机与 CLI」接入并扫描可用 CLI', true)
      return
    }
    const provObj = providers.find((p) => p.provider === prov)
    const mod = newAliasModel || provObj?.defaultModel || ''
    setDraftAliases((prev) => ({
      ...prev,
      [key]: { provider: prov, model: mod, thinkingLevel: newAliasThinking || undefined },
    }))
    setNewAliasKey('')
    setNewAliasProvider('')
    setNewAliasModel('')
    setNewAliasThinking('')
    setAddingAlias(false)
  }

  function handleDiscardAliases() {
    if (!personalAliases) return
    setDraftDefaultAlias(personalAliases.defaultAlias || 'implementer')
    setDraftAliases(structuredClone(personalAliases.aliases ?? {}))
    setAddingAlias(false)
  }

  async function handleSaveAliases() {
    const payloadAliases: Record<string, ModelSpec> = {}
    for (const [k, spec] of Object.entries(draftAliases)) {
      const key = k.trim()
      if (!key || !spec.provider?.trim()) continue
      payloadAliases[key] = {
        ...spec,
        provider: spec.provider.trim(),
        model: (spec.model || '').trim(),
        thinkingLevel: (spec.thinkingLevel || '').trim() || undefined,
      }
    }
    if (Object.keys(payloadAliases).length === 0) {
      onNotify('请至少为一个模型别名指定本地 CLI 工具', true)
      return
    }
    setSavingAliases(true)
    try {
      const saved = await api.updateMyAliases({
        defaultAlias: draftDefaultAlias,
        aliases: payloadAliases,
      })
      await onAliasesSaved(saved)
      onNotify(
        unmappedRequiredCount > 0
          ? `已保存我的模型映射，仍有 ${unmappedRequiredCount} 个 SOP 常用别名待绑定`
          : '已保存我的个人模型映射',
      )
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSavingAliases(false)
    }
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>个人设置</h1>
          <span className="page-header-sub">
            仅归属「{currentUser.displayName}」本人账号、开发机 CLI 运行时与别名映射，不影响其他成员或项目规则
          </span>
        </div>
        <div className="page-header-actions">
          {tab === 'runners' && (
            <button type="button" className="btn secondary" disabled={scanning} onClick={() => void handleRescan()}>
              <RefreshCw size={13} className={scanning ? 'spin' : ''} />
              <span>重新扫描本地 CLI</span>
            </button>
          )}
          {tab === 'aliases' && (
            <>
              {aliasesDirty && (
                <button type="button" className="btn ghost" disabled={savingAliases} onClick={handleDiscardAliases}>
                  放弃更改
                </button>
              )}
              <button
                type="button"
                className="btn primary"
                disabled={!aliasesDirty || savingAliases}
                onClick={() => void handleSaveAliases()}
              >
                <Save size={13} />
                <span>{savingAliases ? '保存中…' : '保存模型映射'}</span>
              </button>
            </>
          )}
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="个人设置分区">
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
            <span>我的开发机与 CLI ({installedProviders.length})</span>
            {localCLIs.length > 0 && installedProviders.length === 0 && (
              <span className="status-dot warn" title="未检测到可用 CLI" />
            )}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'aliases'}
            className={`underline-tab ${tab === 'aliases' ? 'active' : ''}`}
            onClick={() => setTab('aliases')}
          >
            <Layers size={14} />
            <span>模型别名映射 ({allAliasKeys.length})</span>
            {aliasesDirty && <span className="page-tab-dirty-dot" title="有未保存更改" />}
            {unmappedRequiredCount > 0 && <span className="tag warn">{unmappedRequiredCount} 待配置</span>}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'preferences'}
            className={`underline-tab ${tab === 'preferences' ? 'active' : ''}`}
            onClick={() => setTab('preferences')}
          >
            <SlidersHorizontal size={14} />
            <span>客户端偏好</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container" style={{ maxWidth: 880 }}>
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
            </div>
          )}

          {tab === 'runners' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
              <section>
                <div
                  className="list-group-head"
                  style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}
                >
                  <span>我当前扫描到的本地 Coding CLI</span>
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                    <span className="tag">
                      {runtimeProviders?.source === 'runner'
                        ? `来自我的开发机：${runtimeProviders.runnerHostnames?.join('、') || 'Runner'}`
                        : '来自本机服务宿主（单机模式）'}
                    </span>
                    <span className="tabular-nums">{installedProviders.length} 个可用</span>
                  </div>
                </div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 10 }}>
                  接入本人开发机后优先读取开发机本地扫描结果；这些 CLI 与模型仅归你本人可见，并在「模型别名映射」中供你个人绑定。
                </p>

                {installedProviders.length === 0 ? (
                  <div className="empty-state">
                    <Terminal size={26} />
                    <h3>未检测到可用的本地 Coding CLI</h3>
                    <p>
                      在你的开发机安装 Claude Code、Codex、CodeBuddy 等 CLI 后接入下方连接命令，或点击右上角「重新扫描本地 CLI」。
                    </p>
                  </div>
                ) : (
                  <div className="list-table">
                    {installedProviders.map((p) => (
                      <div
                        key={p.provider}
                        className="list-row"
                        style={{ alignItems: 'flex-start', padding: '12px 14px', cursor: 'default' }}
                      >
                        <span className="status-dot ok" style={{ marginTop: 6 }} />
                        <div className="list-row-main">
                          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                            <span className="list-row-title">{p.label}</span>
                            {(p.binary || p.version) && (
                              <span className="mono muted-3" style={{ fontSize: 12 }}>
                                {p.binary}
                                {p.version ? ` v${p.version}` : ''}
                              </span>
                            )}
                            {p.models && p.models.length > 0 && (
                              <span className="muted-3 tabular-nums" style={{ fontSize: 12 }}>
                                · {p.models.length} 个模型
                              </span>
                            )}
                          </div>
                          {p.binaryPath && (
                            <div className="mono muted-3" style={{ fontSize: 11.5, marginTop: 2 }}>
                              {p.binaryPath}
                            </div>
                          )}
                          {p.hint && (
                            <div
                              className="list-row-sub"
                              style={{ display: 'flex', alignItems: 'center', gap: 5, marginTop: 4, whiteSpace: 'normal' }}
                            >
                              <AlertCircle size={12} style={{ color: 'var(--warn)', flexShrink: 0 }} />
                              <span>{p.hint}</span>
                            </div>
                          )}
                          {p.models && p.models.length > 0 && (
                            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 5, marginTop: 8 }}>
                              {p.models.slice(0, 12).map((m) => (
                                <span
                                  key={m.id}
                                  className={`tag mono ${m.isDefault ? 'accent' : ''}`}
                                  title={m.id}
                                >
                                  {m.label || m.id}
                                  {m.isDefault ? ' · 默认' : ''}
                                </span>
                              ))}
                              {p.models.length > 12 && (
                                <span className="tag">+{p.models.length - 12} 更多</span>
                              )}
                            </div>
                          )}
                        </div>
                      </div>
                    ))}
                  </div>
                )}

                {needsConfigProviders.length > 0 && (
                  <div style={{ marginTop: 14 }}>
                    <div className="list-group-head">
                      <span>需要配置后才能使用</span>
                      <span className="tabular-nums">{needsConfigProviders.length} 项待配置</span>
                    </div>
                    <div className="list-table">
                      {needsConfigProviders.map((p) => (
                        <div
                          key={p.provider}
                          className="list-row"
                          style={{ alignItems: 'flex-start', padding: '12px 14px', cursor: 'default' }}
                        >
                          <span className="status-dot warn" style={{ marginTop: 6 }} />
                          <div className="list-row-main">
                            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                              <span className="list-row-title">{p.label}</span>
                              {p.binary && (
                                <span className="mono muted-3" style={{ fontSize: 12 }}>{p.binary}</span>
                              )}
                            </div>
                            {p.hint && (
                              <div
                                className="list-row-sub"
                                style={{ display: 'flex', alignItems: 'center', gap: 5, marginTop: 4, whiteSpace: 'normal' }}
                              >
                                <AlertCircle size={12} style={{ color: 'var(--warn)', flexShrink: 0 }} />
                                <span>{p.hint}</span>
                              </div>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {uninstalledProviders.length > 0 && (
                  <div style={{ marginTop: 10 }}>
                    <button
                      type="button"
                      className="btn ghost sm"
                      style={{ paddingLeft: 4 }}
                      onClick={() => setShowUninstalled((v) => !v)}
                    >
                      {showUninstalled ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      <span>支持但本地未安装的 CLI（{uninstalledProviders.length} 个）</span>
                    </button>
                    {showUninstalled && (
                      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginTop: 8 }}>
                        {uninstalledProviders.map((p) => (
                          <span key={p.provider} className="tag" style={{ height: 26, padding: '0 9px' }}>
                            {p.label}
                            {p.binary && <span className="mono muted-3"> ({p.binary})</span>}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </section>

              <MyRunnersPanel
                currentUser={currentUser}
                disclosure={runnerDisclosure}
                disclosureCreatedAt={runnerDisclosureAt}
                onDisclosureChange={handleRunnerDisclosureChange}
                onRunnersRefreshed={() => void onRescanProviders()}
                onNotify={onNotify}
              />
            </div>
          )}

          {tab === 'aliases' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 12, flexWrap: 'wrap' }}>
                  <div style={{ flex: '1 1 320px', minWidth: 0 }}>
                    <div className="section-heading" style={{ marginBottom: 4 }}>
                      个人模型别名映射
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0, lineHeight: 1.55 }}>
                      SOP 与 Agent 仅引用模型别名（如 <code className="mono">fast</code>、<code className="mono">implementer</code>、<code className="mono">reviewer</code>）。此处映射仅属「{currentUser.displayName}」本人，执行时自动绑定到你本地扫描出的 CLI 与具体模型。
                    </p>
                  </div>
                  <button
                    type="button"
                    className="btn secondary sm"
                    style={{ flexShrink: 0 }}
                    onClick={() => {
                      if (!addingAlias && !newAliasProvider && installedProviders[0]) {
                        setNewAliasProvider(installedProviders[0].provider)
                        setNewAliasModel(installedProviders[0].defaultModel || '')
                      }
                      setAddingAlias((v) => !v)
                    }}
                  >
                    <Plus size={13} />
                    <span>新增别名映射</span>
                  </button>
                </div>
              </section>

              {localCLIs.length > 0 && installedProviders.length === 0 && (
                <div className="platform-readonly-banner">
                  <span>当前尚未检测到可用 Coding CLI，请先连接你的开发机或检查本地 CLI PATH。</span>
                  <button type="button" className="link-btn" onClick={() => setTab('runners')}>
                    <span>前往「我的开发机与 CLI」</span>
                    <ArrowRight size={12} />
                  </button>
                </div>
              )}

              {addingAlias && (() => {
                const newAliasThinkOpts = buildThinkingOptions(
                  providers,
                  newAliasProvider,
                  newAliasModel,
                  newAliasThinking,
                )
                return (
                  <section className="surface-card">
                    <div className="section-heading">新增别名映射</div>
                    <div
                      style={{
                        display: 'grid',
                        gridTemplateColumns: 'repeat(auto-fit, minmax(150px, 1fr))',
                        gap: 10,
                        marginBottom: 12,
                      }}
                    >
                      <div>
                        <label className="field-label">模型别名</label>
                        <input
                          className="input mono"
                          value={newAliasKey}
                          onChange={(e) => setNewAliasKey(e.target.value)}
                          placeholder="例如 architect / qa-review"
                        />
                      </div>
                      <div>
                        <label className="field-label">本地 CLI 工具</label>
                        <PopoverSelect
                          value={newAliasProvider}
                          options={buildProviderOptions(providers, newAliasProvider)}
                          placeholder="选择本地 CLI"
                          onChange={(prov) => {
                            const p = providers.find((x) => x.provider === prov)
                            setNewAliasProvider(prov)
                            setNewAliasModel(p?.defaultModel || '')
                            setNewAliasThinking('')
                          }}
                        />
                      </div>
                      <div>
                        <label className="field-label">具体模型</label>
                        <PopoverSelect
                          value={newAliasModel}
                          disabled={!newAliasProvider}
                          options={buildModelOptions(providers, newAliasProvider, newAliasModel)}
                          searchable={(providers.find((x) => x.provider === newAliasProvider)?.models?.length ?? 0) > 6}
                          onChange={(mod) => {
                            setNewAliasModel(mod)
                            setNewAliasThinking('')
                          }}
                        />
                      </div>
                      {newAliasThinkOpts.length > 0 && (
                        <div>
                          <label className="field-label">思考等级</label>
                          <PopoverSelect
                            value={newAliasThinking}
                            options={newAliasThinkOpts}
                            onChange={setNewAliasThinking}
                          />
                        </div>
                      )}
                    </div>
                    <div style={{ display: 'flex', gap: 8 }}>
                      <button type="button" className="btn primary sm" onClick={handleAddAliasRow}>
                        <Check size={13} />
                        <span>添加到映射表</span>
                      </button>
                      <button type="button" className="btn ghost sm" onClick={() => setAddingAlias(false)}>
                        取消
                      </button>
                    </div>
                  </section>
                )
              })()}

              <section>
                <div className="list-group-head">
                  <span>别名映射清单</span>
                  <span className="tabular-nums">共 {allAliasKeys.length} 个别名</span>
                </div>

                <div className="list-table">
                  {allAliasKeys.map((aliasKey) => {
                    const spec = draftAliases[aliasKey]
                    const stageUsages = sopStageUsages.get(aliasKey) ?? []
                    const wfUsages = wfAliasUsages.get(aliasKey) ?? []
                    const agentUsages = agentAliasUsages.get(aliasKey) ?? []
                    const totalRefs = stageUsages.length + wfUsages.length + agentUsages.length
                    const isDefault = draftDefaultAlias === aliasKey
                    const mapped = Boolean(spec?.provider)
                    const cliReady = mapped && (spec.provider === 'mock' || installedProviderSet.has(spec.provider))
                    const provOpts = buildProviderOptions(providers, spec?.provider)
                    const modOpts = buildModelOptions(providers, spec?.provider || '', spec?.model)
                    const thinkOpts = buildThinkingOptions(
                      providers,
                      spec?.provider || '',
                      spec?.model,
                      spec?.thinkingLevel,
                    )

                    return (
                      <div
                        key={aliasKey}
                        className="list-row"
                        style={{
                          flexDirection: 'column',
                          alignItems: 'stretch',
                          gap: 10,
                          padding: '13px 14px',
                          cursor: 'default',
                        }}
                      >
                        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', minWidth: 0 }}>
                            <span className={`status-dot ${cliReady ? 'ok' : 'warn'}`} />
                            <span className="list-row-title mono">{aliasKey}</span>
                            {isDefault && <span className="tag accent">个人默认</span>}
                            {!mapped ? (
                              <span className="tag warn">待绑定本地 CLI</span>
                            ) : !cliReady ? (
                              <span className="tag warn">未检测到 {spec.provider}</span>
                            ) : null}
                            <span className="muted-3" style={{ fontSize: 12 }}>
                              {totalRefs > 0
                                ? [
                                    agentUsages.length > 0 ? `${agentUsages.length} 个 Agent` : '',
                                    stageUsages.length > 0 ? `${stageUsages.length} 个阶段 SOP` : '',
                                    wfUsages.length > 0 ? `${wfUsages.length} 个流程步骤` : '',
                                  ]
                                    .filter(Boolean)
                                    .join(' · ')
                                : isDefault
                                  ? '默认兜底别名'
                                  : '备用别名'}
                            </span>
                          </div>

                          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
                            {!isDefault && mapped && (
                              <button
                                type="button"
                                className="btn ghost xs"
                                title="设为默认模型别名"
                                onClick={() => setDraftDefaultAlias(aliasKey)}
                              >
                                <Star size={12} />
                                <span>设为默认</span>
                              </button>
                            )}
                            {totalRefs === 0 && mapped && !isDefault && (
                              <button
                                type="button"
                                className="icon-btn danger"
                                title="移除未被引用的别名映射"
                                onClick={() => removeAliasEntry(aliasKey)}
                              >
                                <Trash2 size={13} />
                              </button>
                            )}
                          </div>
                        </div>

                        {totalRefs > 0 && (
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                            {agentUsages.map((ag) => (
                              <button
                                key={`ag-${ag.id}`}
                                type="button"
                                className="btn ghost xs"
                                title={`点击前往 Agent「${ag.name}」`}
                                onClick={onOpenAgents}
                              >
                                Agent · {ag.name}
                              </button>
                            ))}
                            {stageUsages.map((u, idx) => (
                              <button
                                key={`sop-${u.stageKey}-${u.stepKey}-${idx}`}
                                type="button"
                                className="btn ghost xs"
                                onClick={() => onOpenStageSOP?.(u.stageKey)}
                              >
                                {u.stageName} · {u.stepName}
                              </button>
                            ))}
                            {wfUsages.map((u, idx) => (
                              <button
                                key={`wf-${u.workflowId}-${u.nodeKey}-${idx}`}
                                type="button"
                                className="btn ghost xs"
                                title={`点击前往流程「${u.workflowName}」`}
                                onClick={() => onOpenWorkflow(u.workflowId)}
                              >
                                {u.workflowName} · {u.nodeName}
                              </button>
                            ))}
                          </div>
                        )}

                        <div
                          style={{
                            display: 'grid',
                            gridTemplateColumns: 'repeat(auto-fit, minmax(150px, 1fr))',
                            gap: 10,
                          }}
                        >
                          <div>
                            <label className="field-label">本地 CLI 工具</label>
                            <PopoverSelect
                              value={spec?.provider || ''}
                              options={provOpts}
                              placeholder="选择本地已安装 CLI…"
                              size="sm"
                              onChange={(prov) => {
                                const p = providers.find((x) => x.provider === prov)
                                const nextMod = p?.defaultModel || ''
                                const { levels } = getThinkingCatalog(providers, prov, nextMod)
                                const nextThink = levels.some((l) => l.value === spec?.thinkingLevel)
                                  ? spec?.thinkingLevel || ''
                                  : ''
                                updateAliasSpec(aliasKey, {
                                  provider: prov,
                                  model: nextMod,
                                  thinkingLevel: nextThink,
                                })
                              }}
                            />
                          </div>
                          <div>
                            <label className="field-label">具体模型</label>
                            <PopoverSelect
                              value={spec?.model || ''}
                              disabled={!spec?.provider}
                              options={modOpts}
                              searchable={modOpts.length > 6}
                              size="sm"
                              onChange={(mod) => {
                                const { levels } = getThinkingCatalog(providers, spec?.provider || '', mod)
                                const nextThink = levels.some((l) => l.value === spec?.thinkingLevel)
                                  ? spec?.thinkingLevel || ''
                                  : ''
                                updateAliasSpec(aliasKey, { model: mod, thinkingLevel: nextThink })
                              }}
                            />
                          </div>
                          {thinkOpts.length > 0 && (
                            <div>
                              <label className="field-label">思考等级</label>
                              <PopoverSelect
                                value={spec?.thinkingLevel || ''}
                                disabled={!spec?.provider}
                                options={thinkOpts}
                                size="sm"
                                onChange={(lv) => updateAliasSpec(aliasKey, { thinkingLevel: lv })}
                              />
                            </div>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </section>
            </div>
          )}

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
        </div>
      </div>
    </div>
  )
}
