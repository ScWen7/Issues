import { useEffect, useMemo, useState } from 'react'
import {
  AlertCircle,
  ArrowUpRight,
  Check,
  ChevronDown,
  ChevronRight,
  FolderPlus,
  Folders,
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
} from 'lucide-react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  ModelSpec,
  Project,
  RuntimeProvidersResponse,
  ThemeMode,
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
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

export type PlatformTab = 'cli' | 'aliases' | 'projects' | 'appearance'

interface Props {
  projects: Project[]
  selectedProjectId: string
  workflows: WorkflowTemplate[]
  agents: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  defaultProvider: string
  defaultModel: string
  defaultThinkingLevel: string
  initialTab?: PlatformTab | null
  onClearInitialTab?: () => void
  onChangeDefaultCli: (provider: string, model: string, thinkingLevel?: string) => void
  theme: ThemeMode
  onChangeTheme: (theme: ThemeMode) => void
  onRescanProviders: () => Promise<void>
  onAliasesSaved: (cfg: AliasConfig) => Promise<void>
  onOpenWorkflow: (wfId: string) => void
  onOpenAgents: () => void
  onSelectProject: (id: string) => void
  onOpenProjectSettings: (id: string, tab?: 'general' | 'aliases' | 'delivery') => void
  onProjectCreated: (id: string) => Promise<void>
  onNotify: (msg: string, isErr?: boolean) => void
}

export function PlatformSettingsView({
  projects,
  selectedProjectId,
  workflows,
  agents,
  globalAliases,
  runtimeProviders,
  defaultProvider,
  defaultModel,
  defaultThinkingLevel,
  initialTab,
  onClearInitialTab,
  onChangeDefaultCli,
  theme,
  onChangeTheme,
  onRescanProviders,
  onAliasesSaved,
  onOpenWorkflow,
  onOpenAgents,
  onSelectProject,
  onOpenProjectSettings,
  onProjectCreated,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<PlatformTab>(initialTab || 'cli')
  const [scanning, setScanning] = useState(false)
  const [showUninstalled, setShowUninstalled] = useState(false)
  const [creatingProj, setCreatingProj] = useState(false)
  const [newName, setNewName] = useState('')
  const [newRepo, setNewRepo] = useState('')
  const [newDesc, setNewDesc] = useState('')
  const [newWfId, setNewWfId] = useState(workflows[0]?.id || 'standard-delivery')

  // All workflows across all projects so platform-level alias mapping discovers every SOP slot
  const [allWorkflows, setAllWorkflows] = useState<WorkflowTemplate[]>(workflows)

  // Editable draft for global model aliases (slot -> local CLI + real model)
  const [draftDefaultAlias, setDraftDefaultAlias] = useState<string>('implementer')
  const [draftAliases, setDraftAliases] = useState<Record<string, ModelSpec>>({})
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
  const installedProviders = useMemo(() => providers.filter((p) => p.available), [providers])
  const missingProviders = useMemo(() => providers.filter((p) => !p.available), [providers])
  const installedProviderSet = useMemo(
    () => new Set(installedProviders.map((p) => p.provider)),
    [installedProviders],
  )

  const selectedProvObj = useMemo(
    () => providers.find((p) => p.provider === defaultProvider) ?? installedProviders[0] ?? null,
    [providers, installedProviders, defaultProvider],
  )

  const cliOptions: PopoverOption[] = installedProviders.map((p) => ({
    value: p.provider,
    label: p.label,
    meta: p.models?.length ? `${p.models.length} 模型` : undefined,
    dot: 'ok',
  }))

  const modelOptions: PopoverOption[] = useMemo(
    () => buildModelOptions(providers, selectedProvObj?.provider || '', defaultModel),
    [providers, selectedProvObj, defaultModel],
  )

  const defaultThinkingOptions = useMemo(
    () =>
      buildThinkingOptions(
        providers,
        selectedProvObj?.provider || defaultProvider,
        defaultModel,
        defaultThinkingLevel,
      ),
    [providers, selectedProvObj, defaultProvider, defaultModel, defaultThinkingLevel],
  )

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

  async function handleRescan() {
    setScanning(true)
    try {
      await onRescanProviders()
      onNotify('已重新扫描本机全部支持 CLI 与真实模型列表')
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
      onNotify('请输入别名槽位名称（例如 architect、reviewer）', true)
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
          ? `（注意：${projectsWithOverrides.map((x) => x.project.name).join('、')} 存在项目级覆写，将优先于全局生效）`
          : ''
      onNotify(
        unmappedSopCount > 0
          ? `已保存全局模型映射（仍有 ${unmappedSopCount} 个 SOP 槽位待映射）${overrideNote}`
          : `已保存全局模型别名映射，SOP 节点执行将立即生效${overrideNote}`,
      )
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSavingAliases(false)
    }
  }

  async function handleCreateProject(e: React.FormEvent) {
    e.preventDefault()
    if (!newName.trim() || !newRepo.trim()) {
      onNotify('请填写项目名称和本机仓库绝对路径', true)
      return
    }
    setCreatingProj(true)
    try {
      const created = await api.createProject({
        name: newName.trim(),
        repoPath: newRepo.trim(),
        description: newDesc.trim(),
        defaultWorkflowId: newWfId || undefined,
      })
      setNewName('')
      setNewRepo('')
      setNewDesc('')
      onNotify(`已注册新项目「${created.name}」`)
      await onProjectCreated(created.id)
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setCreatingProj(false)
    }
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>平台设置</h1>
          <span className="page-header-sub">
            本机 Coding CLI 扫描（支持 {providers.length} 种运行时）、SOP 模型别名到本机 CLI 的映射与项目总览
          </span>
        </div>
        <div className="page-header-actions">
          {tab === 'aliases' && (
            <button
              type="button"
              className="btn primary"
              disabled={savingAliases}
              onClick={() => void handleSaveAliases()}
            >
              <Save size={13} />
              <span>{savingAliases ? '保存中…' : aliasesDirty ? '保存全局映射 *' : '保存全局映射'}</span>
            </button>
          )}
          <button type="button" className="btn secondary" disabled={scanning} onClick={() => void handleRescan()}>
            <RefreshCw size={13} className={scanning ? 'spin' : ''} />
            <span>重新扫描本机 CLI</span>
          </button>
        </div>
      </header>

      <div className="settings-tabs-bar">
        <div className="underline-tabs">
          <button
            type="button"
            className={`underline-tab ${tab === 'cli' ? 'active' : ''}`}
            onClick={() => setTab('cli')}
          >
            <Terminal size={14} />
            <span>本机 CLI 与模型 ({installedProviders.length})</span>
          </button>
          <button
            type="button"
            className={`underline-tab ${tab === 'aliases' ? 'active' : ''}`}
            onClick={() => setTab('aliases')}
          >
            <Layers size={14} />
            <span>全局模型别名 ({allAliasKeys.length})</span>
            {unmappedSopCount > 0 && <span className="tag warn">{unmappedSopCount} 待映射</span>}
          </button>
          <button
            type="button"
            className={`underline-tab ${tab === 'projects' ? 'active' : ''}`}
            onClick={() => setTab('projects')}
          >
            <Folders size={14} />
            <span>全部项目 ({projects.length})</span>
          </button>
          <button
            type="button"
            className={`underline-tab ${tab === 'appearance' ? 'active' : ''}`}
            onClick={() => setTab('appearance')}
          >
            <SlidersHorizontal size={14} />
            <span>外观与系统</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container" style={{ maxWidth: 920 }}>
          {tab === 'cli' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">默认对话 CLI 与模型</div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
                  新建「研发助手」对话时的默认本机工具；团队共享 SOP 节点的抽象槽位映射请在「全局模型别名」页签中配置。
                </p>
                <div className="platform-cli-defaults">
                  <div>
                    <label className="field-label">默认 CLI 工具</label>
                    <PopoverSelect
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
                  {defaultThinkingOptions.length > 0 && (
                    <div>
                      <label className="field-label">默认思考等级</label>
                      <PopoverSelect
                        value={defaultThinkingLevel}
                        options={defaultThinkingOptions}
                        onChange={(lv) =>
                          onChangeDefaultCli(selectedProvObj?.provider || defaultProvider, defaultModel, lv)
                        }
                      />
                    </div>
                  )}
                </div>
              </section>

              <section>
                <div className="list-group-head">
                  <span>本机已安装且可用的 Coding CLI</span>
                  <span className="tabular-nums">{installedProviders.length} 个可用</span>
                </div>
                <div className="list-table">
                  {installedProviders.map((p) => (
                    <div
                      key={p.provider}
                      className="list-row"
                      style={{ alignItems: 'flex-start', padding: '12px 14px', cursor: 'default' }}
                    >
                      <span className="status-dot ok" style={{ marginTop: 6 }} />
                      <div className="list-row-main">
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          <span className="list-row-title">{p.label}</span>
                          <span className="tag mono">{p.binary}</span>
                          {p.version && <span className="tag mono">v{p.version}</span>}
                          <span className="tag ok">已就绪</span>
                          {p.models && p.models.length > 0 && (
                            <span className="muted-3 tabular-nums" style={{ fontSize: 11.5 }}>
                              {p.models.length} 个模型
                            </span>
                          )}
                        </div>
                        {p.binaryPath && (
                          <div className="mono muted-3" style={{ fontSize: 11.5, marginTop: 2 }}>
                            {p.binaryPath}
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
              </section>

              {missingProviders.length > 0 && (
                <section>
                  <button
                    type="button"
                    className="btn ghost sm"
                    style={{ paddingLeft: 4 }}
                    onClick={() => setShowUninstalled((v) => !v)}
                  >
                    {showUninstalled ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                    <span>支持但本机未安装的 CLI（{missingProviders.length} 个）</span>
                  </button>
                  {showUninstalled && (
                    <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginTop: 8 }}>
                      {missingProviders.map((p) => (
                        <span key={p.provider} className="tag" style={{ height: 26, padding: '0 9px' }}>
                          {p.label} <span className="mono muted-3">({p.binary})</span>
                        </span>
                      ))}
                    </div>
                  )}
                </section>
              )}
            </div>
          )}

          {tab === 'aliases' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 12 }}>
                  <div>
                    <div className="section-heading" style={{ marginBottom: 4 }}>
                      抽象模型槽位 → 本机 CLI 映射（供 Agent 与 SOP 共用）
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0, lineHeight: 1.55 }}>
                      团队共享的 Agent 角色与 SOP 模板只声明抽象模型类型/别名（如 <code className="mono">fast</code>、<code className="mono">strong</code>、<code className="mono">implementer</code>、<code className="mono">reviewer</code> 或自定义槽位）。
                      下面自动汇总了全部 Agent 与 SOP 节点引用的槽位，请在这里映射到<strong>你本机已安装的真实 CLI 与模型</strong>；单个项目如需差异化绑定，可在「项目设置 → 项目模型覆写」中单独覆盖。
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
                    <span>新增别名槽位</span>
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
                      以下项目配置了<strong>项目级模型覆写</strong>，执行 SOP 节点时将优先于此处的全局映射生效：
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
                  <div className="section-heading">新增全局模型别名槽位</div>
                  <div
                    style={{
                      display: 'grid',
                      gridTemplateColumns: newAliasThinkOpts.length > 0 ? '1fr 1fr 1fr 1fr' : '1fr 1fr 1fr',
                      gap: 10,
                      marginBottom: 12,
                    }}
                  >
                    <div>
                      <label className="field-label">别名槽位名</label>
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
                      <label className="field-label">真实模型</label>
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
                      <span>加入映射表</span>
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
                  <span>全部模型别名槽位（自动关联 Agent 与 SOP 引用）</span>
                  <span className="tabular-nums">共 {allAliasKeys.length} 个槽位</span>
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
                              <span className="tag warn">待映射到本机 CLI</span>
                            ) : !cliReady ? (
                              <span className="tag warn">本机未安装 {spec.provider}</span>
                            ) : (
                              <span className="tag ok">本机可用</span>
                            )}
                            {totalRefs > 0 ? (
                              <span className="muted-3" style={{ fontSize: 11.5 }}>
                                {[
                                  agentUsages.length > 0 ? `被 ${agentUsages.length} 个 Agent 引用` : '',
                                  usages.length > 0 ? `被 ${usages.length} 个 SOP 节点引用` : '',
                                ]
                                  .filter(Boolean)
                                  .join(' · ')}
                              </span>
                            ) : (
                              <span className="muted-3" style={{ fontSize: 11.5 }}>
                                备用槽位（当前 Agent / SOP 暂未直接引用）
                              </span>
                            )}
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
                                  className="tag warn"
                                  style={{ cursor: 'pointer', border: 'none' }}
                                  title={`以下项目的模型覆写将优先于全局映射：\n${tip}\n点击前往修改或恢复继承全局`}
                                  onClick={() => onOpenProjectSettings(projOverrides[0].projectId, 'aliases')}
                                >
                                  被 {names} 覆写
                                </button>
                              )
                            })()}
                          </div>

                          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
                            {!isDefault && mapped && (
                              <button
                                type="button"
                                className="btn ghost xs"
                                title="设为默认回退槽位"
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
                                title="删除未被引用的槽位"
                                onClick={() => removeAliasEntry(aliasKey)}
                              >
                                <Trash2 size={13} />
                              </button>
                            )}
                          </div>
                        </div>

                        {totalRefs > 0 && (
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 5 }}>
                            {agentUsages.map((ag) => (
                              <button
                                key={`ag-${ag.id}`}
                                type="button"
                                className="tag accent"
                                style={{ cursor: 'pointer', border: 'none' }}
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
                                className="tag"
                                style={{ cursor: 'pointer', border: 'none' }}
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
                            gridTemplateColumns: thinkOpts.length > 0 ? '1fr 1fr 1fr' : '1fr 1fr',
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
                            <label className="field-label">真实模型</label>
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
            <div style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
              <section>
                <div className="list-group-head">
                  <span>已注册项目</span>
                  <span className="tabular-nums">{projects.length}</span>
                </div>
                <div className="list-table">
                  {projects.map((p) => {
                    const active = p.id === selectedProjectId
                    const overrideCount = Object.keys(p.modelAliases ?? {}).length
                    return (
                      <div key={p.id} className="list-row" onClick={() => onSelectProject(p.id)}>
                        <span className={`status-dot ${active ? 'accent' : ''}`} />
                        <div className="list-row-main">
                          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                            <span className="list-row-title">{p.name}</span>
                            {active && <span className="tag accent">当前活跃</span>}
                            {(p.repos?.length ?? 0) > 1 && (
                              <span className="tag">{p.repos!.length} 个仓库</span>
                            )}
                            {overrideCount > 0 && (
                              <span className="tag">{overrideCount} 项模型覆写</span>
                            )}
                          </div>
                          <div className="mono muted-3" style={{ fontSize: 11.5 }}>{p.repoPath}</div>
                        </div>
                        <div onClick={(e) => e.stopPropagation()}>
                          <button
                            type="button"
                            className="btn secondary sm"
                            onClick={() => onOpenProjectSettings(p.id)}
                          >
                            项目设置
                          </button>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </section>

              <form className="surface-card" onSubmit={handleCreateProject}>
                <div className="section-heading" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <FolderPlus size={13} />
                  <span>注册新研发项目</span>
                </div>
                <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
                  <div className="field-group">
                    <label className="field-label">项目名称</label>
                    <input
                      className="input"
                      value={newName}
                      onChange={(e) => setNewName(e.target.value)}
                      placeholder="例如 PaymentService"
                    />
                  </div>
                  <div className="field-group">
                    <label className="field-label">默认 SOP 模板</label>
                    <PopoverSelect
                      value={newWfId}
                      options={workflows
                        .filter((w) => !w.projectId)
                        .map((w) => ({ value: w.id, label: w.name, meta: `${w.nodes.length} 步` }))}
                      onChange={setNewWfId}
                    />
                  </div>
                </div>
                <div className="field-group">
                  <label className="field-label">本机仓库或工作区根目录绝对路径</label>
                  <input
                    className="input mono"
                    value={newRepo}
                    onChange={(e) => setNewRepo(e.target.value)}
                    placeholder="/Users/.../your-workspace"
                  />
                </div>
                <div className="field-group">
                  <label className="field-label">项目简介（可选）</label>
                  <input
                    className="input"
                    value={newDesc}
                    onChange={(e) => setNewDesc(e.target.value)}
                    placeholder="业务定位或技术栈说明"
                  />
                </div>
                <button type="submit" className="btn primary sm" disabled={creatingProj}>
                  <Check size={13} />
                  <span>{creatingProj ? '注册中…' : '注册项目'}</span>
                </button>
              </form>
            </div>
          )}

          {tab === 'appearance' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">界面主题</div>
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, minmax(0, 1fr))', gap: 10 }}>
                  {[
                    { key: 'light' as ThemeMode, label: '浅色模式', desc: '纯白高亮编辑体验', Icon: Sun },
                    { key: 'dark' as ThemeMode, label: '深色模式', desc: '低眩光沉浸编码', Icon: Moon },
                    { key: 'system' as ThemeMode, label: '跟随系统', desc: '自动同步 macOS 外观', Icon: Monitor },
                  ].map(({ key, label, desc, Icon }) => (
                    <button
                      key={key}
                      type="button"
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
                <div className="section-heading">平台运行时信息</div>
                <div className="context-kv">
                  <span className="muted">运行模式</span>
                  <span>本地单二进制（Go + SQLite + Embedded SPA）</span>
                </div>
                <div className="context-kv">
                  <span className="muted">底层多 CLI 引擎</span>
                  <span>自研 LocalCLIBackend（Stream-JSON / Codex App-Server / ACP v1 · 支持 {providers.length} 种 Coding CLI）</span>
                </div>
                <div className="context-kv">
                  <span className="muted">Copilot 平台编排桥接</span>
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    <span className="status-dot ok" />
                    内置 agentplatform copilot-mcp（19 个工具 · 单 turn 临时令牌）
                  </span>
                </div>
              </section>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
