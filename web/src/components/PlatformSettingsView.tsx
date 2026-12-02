import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  AlertCircle,
  ArrowUpRight,
  Check,
  ChevronDown,
  ChevronRight,
  Folders,
  Layers,
  Plus,
  RefreshCw,
  Save,
  Star,
  Terminal,
  Trash2,
  Users,
} from 'lucide-react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  ModelSpec,
  Project,
  RunnerSummary,
  RuntimeProvidersResponse,
  User,
  WorkflowTemplate,
} from '../types'
import {
  buildModelOptions,
  buildProviderOptions,
  buildThinkingOptions,
  collectAgentAliasUsages,
  collectWorkflowAliasUsages,
  formatSpecLabel,
  getThinkingCatalog,
} from '../utils'
import { MembersPanel } from './MembersPanel'
import { RunnerMachineRow } from './MyRunnersPanel'
import { PopoverSelect } from './PopoverSelect'

export type PlatformTab = 'aliases' | 'runtime' | 'projects' | 'members'

interface Props {
  users: User[]
  currentUser: User
  onUserSaved: (user: User) => void
  projects: Project[]
  selectedProjectId: string
  workflows: WorkflowTemplate[]
  agents: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  cliInventory: RuntimeProvidersResponse['providers'] | null
  initialTab?: PlatformTab | null
  onClearInitialTab?: () => void
  onRescanProviders: () => Promise<void>
  onAliasesSaved: (cfg: AliasConfig) => Promise<void>
  onDirtyChange?: (dirty: boolean) => void
  onOpenWorkflow: (wfId: string) => void
  onOpenAgents: () => void
  onSelectProject: (id: string) => void
  onOpenProjectSettings: (id: string, tab?: 'general' | 'delivery' | 'aliases') => void
  onOpenNewProject: () => void
  onOpenPersonalRunners?: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function PlatformSettingsView({
  users,
  currentUser,
  onUserSaved,
  projects,
  selectedProjectId,
  workflows,
  agents,
  globalAliases,
  runtimeProviders,
  cliInventory,
  initialTab,
  onClearInitialTab,
  onRescanProviders,
  onAliasesSaved,
  onDirtyChange,
  onOpenWorkflow,
  onOpenAgents,
  onSelectProject,
  onOpenProjectSettings,
  onOpenNewProject,
  onOpenPersonalRunners,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<PlatformTab>(initialTab || 'aliases')
  const [scanning, setScanning] = useState(false)
  const [showUninstalled, setShowUninstalled] = useState(false)
  const [runners, setRunners] = useState<RunnerSummary[] | null>(null)
  const [runnersError, setRunnersError] = useState('')
  const [refreshingRunners, setRefreshingRunners] = useState(false)

  // All workflows across all projects so platform-level alias mapping discovers every SOP slot
  const [allWorkflows, setAllWorkflows] = useState<WorkflowTemplate[]>(workflows)

  // Editable draft for global model aliases (slot -> local CLI + real model)
  const [draftDefaultAlias, setDraftDefaultAlias] = useState<string>(
    () => globalAliases?.defaultAlias || 'implementer',
  )
  const [draftAliases, setDraftAliases] = useState<Record<string, ModelSpec>>(
    () => structuredClone(globalAliases?.aliases ?? {}),
  )
  const [savingAliases, setSavingAliases] = useState(false)
  const [addingAlias, setAddingAlias] = useState(false)
  const [newAliasKey, setNewAliasKey] = useState('')
  const [newAliasProvider, setNewAliasProvider] = useState('')
  const [newAliasModel, setNewAliasModel] = useState('')
  const [newAliasThinking, setNewAliasThinking] = useState('')

  useEffect(() => {
    if (initialTab) {
      setTab(initialTab)
      onClearInitialTab?.()
    }
  }, [initialTab, onClearInitialTab])

  useEffect(() => {
    setAllWorkflows(workflows)
    void api
      .listWorkflows()
      .then((res) => {
        if (res.workflows?.length) setAllWorkflows(res.workflows)
      })
      .catch(() => {})
  }, [workflows])

  useEffect(() => {
    if (!globalAliases) return
    setDraftDefaultAlias(globalAliases.defaultAlias || 'implementer')
    setDraftAliases(structuredClone(globalAliases.aliases ?? {}))
  }, [globalAliases])

  const providers = runtimeProviders?.providers ?? []
  const localCLIs = runtimeProviders?.providers ?? cliInventory ?? []
  const installedProviders = useMemo(() => localCLIs.filter((p) => p.available), [localCLIs])
  const needsConfigProviders = useMemo(() => localCLIs.filter((p) => !p.available && Boolean(p.hint)), [localCLIs])
  const uninstalledProviders = useMemo(() => localCLIs.filter((p) => !p.available && !p.hint), [localCLIs])
  const installedProviderSet = useMemo(
    () => new Set(installedProviders.map((p) => p.provider)),
    [installedProviders],
  )

  const loadRunners = useCallback(async (showSpinner = false) => {
    if (showSpinner) setRefreshingRunners(true)
    try {
      const res = await api.listRunners()
      setRunners(res.runners ?? [])
      setRunnersError('')
    } catch (err) {
      setRunnersError(err instanceof Error ? err.message : String(err))
    } finally {
      if (showSpinner) setRefreshingRunners(false)
    }
  }, [])

  useEffect(() => {
    if (tab !== 'runtime') return
    void loadRunners(false)
    const timer = window.setInterval(() => {
      void loadRunners(false)
    }, 15000)
    return () => window.clearInterval(timer)
  }, [tab, loadRunners])

  const userDisplayNameById = useMemo(
    () => new Map(users.map((u) => [u.id, u.displayName])),
    [users],
  )
  const sortedRunners = useMemo(() => {
    const list = [...(runners ?? [])]
    list.sort((a, b) => {
      const aMine = a.memberId === currentUser.id
      const bMine = b.memberId === currentUser.id
      if (aMine !== bMine) return aMine ? -1 : 1
      const aOwner = userDisplayNameById.get(a.memberId) || a.memberName || a.memberId
      const bOwner = userDisplayNameById.get(b.memberId) || b.memberName || b.memberId
      const ownerCmp = aOwner.localeCompare(bOwner)
      if (ownerCmp !== 0) return ownerCmp
      return (a.hostname || a.runnerId).localeCompare(b.hostname || b.runnerId)
    })
    return list
  }, [runners, currentUser.id, userDisplayNameById])

  const sopAliasUsages = useMemo(() => collectWorkflowAliasUsages(allWorkflows), [allWorkflows])
  const agentAliasUsages = useMemo(() => collectAgentAliasUsages(agents), [agents])

  const allAliasKeys = useMemo(() => {
    const set = new Set<string>([
      ...Array.from(sopAliasUsages.keys()),
      ...Array.from(agentAliasUsages.keys()),
      ...Object.keys(draftAliases),
    ])
    return Array.from(set).sort((a, b) => {
      const aUsed = (sopAliasUsages.get(a)?.length ?? 0) > 0 || (agentAliasUsages.get(a)?.length ?? 0) > 0
      const bUsed = (sopAliasUsages.get(b)?.length ?? 0) > 0 || (agentAliasUsages.get(b)?.length ?? 0) > 0
      const aMapped = Boolean(draftAliases[a]?.provider)
      const bMapped = Boolean(draftAliases[b]?.provider)
      // Put unmapped Agent/SOP-referenced slots first so members notice them immediately
      if (aUsed && !aMapped && !(bUsed && !bMapped)) return -1
      if (bUsed && !bMapped && !(aUsed && !aMapped)) return 1
      if (aUsed !== bUsed) return aUsed ? -1 : 1
      return a.localeCompare(b)
    })
  }, [sopAliasUsages, agentAliasUsages, draftAliases])

  const unmappedSopCount = useMemo(() => {
    const referenced = new Set<string>([
      ...Array.from(sopAliasUsages.keys()),
      ...Array.from(agentAliasUsages.keys()),
    ])
    return Array.from(referenced).filter((k) => !draftAliases[k]?.provider).length
  }, [sopAliasUsages, agentAliasUsages, draftAliases])

  const projectsWithOverrides = useMemo(
    () =>
      projects
        .map((p) => {
          const entries = Object.entries(p.modelAliases ?? {}).filter(([, spec]) => Boolean(spec?.provider))
          return { project: p, count: entries.length, entries }
        })
        .filter((item) => item.count > 0),
    [projects],
  )

  const projectOverridesByAlias = useMemo(() => {
    const map = new Map<string, { projectId: string; projectName: string; spec: ModelSpec }[]>()
    for (const { project: p, entries } of projectsWithOverrides) {
      for (const [aliasKey, spec] of entries) {
        const list = map.get(aliasKey) ?? []
        list.push({ projectId: p.id, projectName: p.name, spec })
        map.set(aliasKey, list)
      }
    }
    return map
  }, [projectsWithOverrides])

  const aliasesDirty = useMemo(() => {
    if (!globalAliases) return false
    if ((globalAliases.defaultAlias || 'implementer') !== draftDefaultAlias) return true
    return JSON.stringify(globalAliases.aliases ?? {}) !== JSON.stringify(draftAliases)
  }, [globalAliases, draftDefaultAlias, draftAliases])

  useEffect(() => {
    onDirtyChange?.(aliasesDirty)
    return () => onDirtyChange?.(false)
  }, [aliasesDirty, onDirtyChange])

  async function handleRescan() {
    setScanning(true)
    try {
      await onRescanProviders()
      onNotify('已重新扫描本机 CLI 和模型')
    } finally {
      setScanning(false)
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
      onNotify('请先选择本机已安装的 CLI 工具', true)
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
    if (!globalAliases) return
    setDraftDefaultAlias(globalAliases.defaultAlias || 'implementer')
    setDraftAliases(structuredClone(globalAliases.aliases ?? {}))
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
      onNotify('请至少为一个模型别名指定本机 CLI 工具', true)
      return
    }
    setSavingAliases(true)
    try {
      const saved = await api.updateAliases({
        defaultAlias: draftDefaultAlias,
        aliases: payloadAliases,
      })
      await onAliasesSaved(saved)
      const overrideNote =
        projectsWithOverrides.length > 0
          ? `（${projectsWithOverrides.map((x) => x.project.name).join('、')} 中单独配置的别名优先使用项目配置）`
          : ''
      onNotify(
        unmappedSopCount > 0
          ? `已保存全局模型配置，仍有 ${unmappedSopCount} 个别名待配置${overrideNote}`
          : `已保存全局模型配置${overrideNote}`,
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
          <h1>平台管理</h1>
          <span className="page-header-sub">
            管理团队共享的模型别名、本机运行环境、全部项目与成员权限
          </span>
        </div>
        <div className="page-header-actions">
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
                <span>{savingAliases ? '保存中…' : '保存全局配置'}</span>
              </button>
            </>
          )}
          {tab === 'runtime' && (
            <button type="button" className="btn secondary" disabled={scanning} onClick={() => void handleRescan()}>
              <RefreshCw size={13} className={scanning ? 'spin' : ''} />
              <span>重新扫描本机 CLI</span>
            </button>
          )}
          {tab === 'projects' && (
            <button type="button" className="btn primary" onClick={onOpenNewProject}>
              <Plus size={14} />
              <span>注册新项目</span>
            </button>
          )}
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="平台管理分区">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'aliases'}
            className={`underline-tab ${tab === 'aliases' ? 'active' : ''}`}
            onClick={() => setTab('aliases')}
          >
            <Layers size={14} />
            <span>全局模型别名 ({allAliasKeys.length})</span>
            {aliasesDirty && <span className="page-tab-dirty-dot" title="有未保存更改" />}
            {unmappedSopCount > 0 && <span className="tag warn">{unmappedSopCount} 待配置</span>}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'runtime'}
            className={`underline-tab ${tab === 'runtime' ? 'active' : ''}`}
            onClick={() => setTab('runtime')}
          >
            <Terminal size={14} />
            <span>运行环境与 CLI ({installedProviders.length})</span>
            {localCLIs.length > 0 && installedProviders.length === 0 && (
              <span className="status-dot warn" title="未检测到可用 CLI" />
            )}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'projects'}
            className={`underline-tab ${tab === 'projects' ? 'active' : ''}`}
            onClick={() => setTab('projects')}
          >
            <Folders size={14} />
            <span>全部项目 ({projects.length})</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'members'}
            className={`underline-tab ${tab === 'members' ? 'active' : ''}`}
            onClick={() => setTab('members')}
          >
            <Users size={14} />
            <span>成员与权限 ({users.length})</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container" style={{ maxWidth: 920 }}>
          {tab === 'members' && (
            <MembersPanel users={users} currentUser={currentUser} onUserSaved={onUserSaved} onNotify={onNotify} />
          )}

          {tab === 'runtime' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section>
                <div className="list-group-head">
                  <span>平台服务所在宿主 · 已安装且可用的 Coding CLI</span>
                  <span className="tabular-nums">{installedProviders.length} 个可用</span>
                </div>
                {installedProviders.length === 0 ? (
                  <div className="empty-state">
                    <Terminal size={26} />
                    <h3>未检测到可用的本机 Coding CLI</h3>
                    <p>请确认已安装受支持的 Coding CLI 并加入 PATH，然后点击右上角「重新扫描本机 CLI」。</p>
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
              </section>

              {needsConfigProviders.length > 0 && (
                <section>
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
                </section>
              )}

              {uninstalledProviders.length > 0 && (
                <section>
                  <button
                    type="button"
                    className="btn ghost sm"
                    style={{ paddingLeft: 4 }}
                    onClick={() => setShowUninstalled((v) => !v)}
                  >
                    {showUninstalled ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                    <span>支持但本机未安装的 CLI（{uninstalledProviders.length} 个）</span>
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
                </section>
              )}

              <section>
                <div
                  className="list-group-head"
                  style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}
                >
                  <span>团队在线执行机（Runner）</span>
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: 10 }}>
                    {runners !== null && (
                      <span className="tabular-nums">
                        {sortedRunners.filter((r) => r.online).length} 台在线
                      </span>
                    )}
                    <button
                      type="button"
                      className="btn ghost xs"
                      disabled={refreshingRunners}
                      onClick={() => void loadRunners(true)}
                    >
                      <RefreshCw size={12} className={refreshingRunners ? 'spin' : ''} />
                      <span>刷新</span>
                    </button>
                    {onOpenPersonalRunners && (
                      <button
                        type="button"
                        className="link-btn"
                        style={{ fontSize: 12 }}
                        onClick={onOpenPersonalRunners}
                      >
                        <span>连接我的开发机</span>
                        <ArrowUpRight size={12} />
                      </button>
                    )}
                  </div>
                </div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 10 }}>
                  成员通过个人连接令牌接入的开发机，任务可调度到这些机器执行。同事机器只显示仓库名称，不显示本机路径。
                </p>

                {runnersError ? (
                  <div className="step-inline-notice danger" style={{ borderRadius: 8, margin: 0 }}>
                    <AlertCircle size={14} />
                    <span>加载失败：{runnersError}</span>
                    <button type="button" className="link-btn" onClick={() => void loadRunners(true)}>
                      重试
                    </button>
                  </div>
                ) : runners === null ? (
                  <div className="surface-card muted-3" style={{ fontSize: 12.5 }}>
                    正在加载…
                  </div>
                ) : sortedRunners.length === 0 ? (
                  <div className="empty-state" style={{ padding: '24px 16px' }}>
                    <Terminal size={24} />
                    <h3>当前没有成员接入开发机</h3>
                    <p>任务会在平台服务所在宿主上执行。</p>
                    {onOpenPersonalRunners && (
                      <button type="button" className="link-btn" onClick={onOpenPersonalRunners}>
                        <span>连接我的开发机 →</span>
                      </button>
                    )}
                  </div>
                ) : (
                  <div className="list-table">
                    {sortedRunners.map((r) => (
                      <RunnerMachineRow
                        key={r.runnerId}
                        runner={r}
                        isMine={r.memberId === currentUser.id}
                        ownerName={userDisplayNameById.get(r.memberId) || r.memberName || r.memberId}
                        showOwnerMeta
                      />
                    ))}
                  </div>
                )}
              </section>

              <section className="surface-card">
                <div className="section-heading">平台运行时信息</div>
                <div className="context-kv">
                  <span className="muted">运行架构</span>
                  <span>单二进制控制面（Go + PostgreSQL + Embedded SPA）</span>
                </div>
                <div className="context-kv">
                  <span className="muted">底层多 CLI 引擎</span>
                  <span>LocalCLIBackend（Stream-JSON / Codex App-Server / ACP v1 · 支持 {localCLIs.length} 种 Coding CLI）</span>
                </div>
                <div className="context-kv">
                  <span className="muted">平台内置 MCP 服务</span>
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    <span className="status-dot ok" />
                    内置 gate-mcp / copilot-mcp / context-mcp
                  </span>
                </div>
              </section>
            </div>
          )}

          {tab === 'aliases' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 12 }}>
                  <div>
                    <div className="section-heading" style={{ marginBottom: 4 }}>
                      团队默认模型别名映射
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0, lineHeight: 1.55 }}>
                      团队 Agent 与阶段 SOP 共用模型别名（如 <code className="mono">fast</code>、<code className="mono">implementer</code>、<code className="mono">reviewer</code>）。个别项目需要覆盖时，可在「项目设置 → 模型覆写」中单独配置。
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
                    <span>新增模型别名</span>
                  </button>
                </div>
              </section>

              {projectsWithOverrides.length > 0 && (
                <section
                  className="surface-card"
                  style={{
                    borderColor: 'var(--warn, #d97706)',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 12,
                    flexWrap: 'wrap',
                  }}
                >
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                    <AlertCircle size={15} style={{ color: 'var(--warn, #d97706)', flexShrink: 0 }} />
                    <span style={{ fontSize: 12.5, lineHeight: 1.5 }}>
                      以下项目存在单独的模型覆写，执行时将优先使用<strong>项目配置</strong>。
                    </span>
                  </div>
                  <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                    {projectsWithOverrides.map(({ project: p, count }) => (
                      <button
                        key={p.id}
                        type="button"
                        className="btn secondary xs"
                        onClick={() => onOpenProjectSettings(p.id, 'aliases')}
                      >
                        <span>
                          {p.name}（{count} 项覆写）
                        </span>
                        <ArrowUpRight size={12} />
                      </button>
                    ))}
                  </div>
                </section>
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
                    <div className="section-heading">新增模型别名</div>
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
                        <label className="field-label">本机 CLI 工具</label>
                        <PopoverSelect
                          value={newAliasProvider}
                          options={buildProviderOptions(providers, newAliasProvider)}
                          placeholder="选择本机 CLI"
                          onChange={(prov) => {
                            const p = providers.find((x) => x.provider === prov)
                            setNewAliasProvider(prov)
                            setNewAliasModel(p?.defaultModel || '')
                            setNewAliasThinking('')
                          }}
                        />
                      </div>
                      <div>
                        <label className="field-label">实际模型</label>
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
                        <span>添加别名</span>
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
                  <span>全部模型别名</span>
                  <span className="tabular-nums">共 {allAliasKeys.length} 个别名</span>
                </div>

                <div className="list-table">
                  {allAliasKeys.map((aliasKey) => {
                    const spec = draftAliases[aliasKey]
                    const usages = sopAliasUsages.get(aliasKey) ?? []
                    const agentUsages = agentAliasUsages.get(aliasKey) ?? []
                    const totalRefs = usages.length + agentUsages.length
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
                            {isDefault && <span className="tag accent">全局默认</span>}
                            {!mapped ? (
                              <span className="tag warn">待配置模型</span>
                            ) : !cliReady ? (
                              <span className="tag warn">本机未安装 {spec.provider}</span>
                            ) : null}
                            <span className="muted-3" style={{ fontSize: 12 }}>
                              {totalRefs > 0
                                ? [
                                    agentUsages.length > 0 ? `${agentUsages.length} 个 Agent` : '',
                                    usages.length > 0 ? `${usages.length} 个 SOP 节点` : '',
                                  ]
                                    .filter(Boolean)
                                    .join(' · ')
                                : isDefault
                                  ? '默认兜底别名'
                                  : '备用别名'}
                            </span>
                            {(() => {
                              const projOverrides = projectOverridesByAlias.get(aliasKey) ?? []
                              if (projOverrides.length === 0) return null
                              const names = projOverrides.map((o) => o.projectName).join('、')
                              const tip = projOverrides
                                .map((o) => `${o.projectName}: ${formatSpecLabel(o.spec, providers)}`)
                                .join('\n')
                              return (
                                <button
                                  type="button"
                                  className="link-btn"
                                  style={{ fontSize: 12, color: 'var(--warn)' }}
                                  title={`这些项目为此别名单独配置了模型\n${tip}\n点击查看项目模型覆写`}
                                  onClick={() => onOpenProjectSettings(projOverrides[0].projectId, 'aliases')}
                                >
                                  被 {names} 覆写 ↗
                                </button>
                              )
                            })()}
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
                            {totalRefs === 0 && mapped && (
                              <button
                                type="button"
                                className="icon-btn danger"
                                title="删除未被引用的别名"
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
                            {usages.map((u, idx) => (
                              <button
                                key={`${u.workflowId}-${u.nodeKey}-${idx}`}
                                type="button"
                                className="btn ghost xs"
                                title={`点击前往 SOP「${u.workflowName}」`}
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
                            <label className="field-label">本机 CLI 工具</label>
                            <PopoverSelect
                              value={spec?.provider || ''}
                              options={provOpts}
                              placeholder="选择本机已安装 CLI…"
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
                            <label className="field-label">实际模型</label>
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

          {tab === 'projects' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section>
                <div className="list-group-head">
                  <span>已注册项目</span>
                  <span className="tabular-nums">{projects.length}</span>
                </div>
                {projects.length === 0 ? (
                  <div className="empty-state">
                    <Folders size={28} />
                    <h3>还没有已注册的项目</h3>
                    <p>注册第一个项目后即可在侧边栏切换项目工作区、编排阶段 SOP 与分配交付任务。</p>
                    <button type="button" className="btn primary" onClick={onOpenNewProject}>
                      <Plus size={14} />
                      <span>注册新项目</span>
                    </button>
                  </div>
                ) : (
                  <div className="list-table">
                    {projects.map((p) => {
                      const active = p.id === selectedProjectId
                      const overrideCount = Object.keys(p.modelAliases ?? {}).length
                      return (
                        <div
                          key={p.id}
                          className="list-row"
                          onClick={() => onOpenProjectSettings(p.id)}
                        >
                          <span className={`status-dot ${active ? 'accent' : ''}`} />
                          <div className="list-row-main">
                            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                              <span className="list-row-title">{p.name}</span>
                              {(p.repos?.length ?? 0) > 1 && (
                                <span className="muted-3" style={{ fontSize: 12 }}>
                                  · {p.repos!.length} 个仓库
                                </span>
                              )}
                              {overrideCount > 0 && (
                                <span className="muted-3" style={{ fontSize: 12 }}>
                                  · {overrideCount} 项模型覆写
                                </span>
                              )}
                            </div>
                            <div className="mono muted-3" style={{ fontSize: 11.5 }}>
                              {p.repoPath || '未绑定本地代码目录'}
                            </div>
                          </div>
                          <div
                            style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}
                            onClick={(e) => e.stopPropagation()}
                          >
                            {active ? (
                              <span className="muted" style={{ fontSize: 12 }}>当前项目</span>
                            ) : (
                              <button
                                type="button"
                                className="btn ghost sm"
                                onClick={() => onSelectProject(p.id)}
                              >
                                切换项目
                              </button>
                            )}
                            <button
                              type="button"
                              className="btn secondary sm"
                              onClick={() => onOpenProjectSettings(p.id)}
                            >
                              设置
                            </button>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}
              </section>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
