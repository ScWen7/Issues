import { useEffect, useMemo, useState } from 'react'
import {
  ArrowUpRight,
  Check,
  FolderCog,
  GitBranch,
  Layers,
  Plus,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  Star,
  Trash2,
} from 'lucide-react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  DeliveryFlow,
  ModelSpec,
  Project,
  ProjectGitInfo,
  ProjectRepo,
  ProjectStageSOPItem,
  RuntimeProvidersResponse,
  StageKey,
  WorkflowTemplate,
} from '../types'
import {
  buildModelOptions,
  buildProviderOptions,
  buildThinkingOptions,
  collectAgentAliasUsages,
  collectStageSOPAliasUsages,
  formatSpecLabel,
  getThinkingCatalog,
} from '../utils'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

export type ProjectTab = 'general' | 'aliases' | 'delivery'

interface Props {
  project: Project | null
  workflows: WorkflowTemplate[]
  flows: DeliveryFlow[]
  stageSops: ProjectStageSOPItem[]
  agents?: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  initialTab?: ProjectTab | null
  onClearInitialTab?: () => void
  onSaved: () => Promise<void>
  onOpenWorkflow: (wfId: string) => void
  onOpenStageSOP?: (flowId?: string, stageKey?: StageKey) => void
  onOpenPlatformAliases: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function ProjectSettingsView({
  project,
  workflows,
  flows,
  stageSops,
  agents = [],
  globalAliases,
  runtimeProviders,
  initialTab,
  onClearInitialTab,
  onSaved,
  onOpenWorkflow,
  onOpenStageSOP,
  onOpenPlatformAliases,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<ProjectTab>(initialTab || 'general')
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [repoPath, setRepoPath] = useState('')
  const [repos, setRepos] = useState<ProjectRepo[]>([])
  const [addingRepo, setAddingRepo] = useState(false)
  const [newRepoName, setNewRepoName] = useState('')
  const [newRepoPath, setNewRepoPath] = useState('')
  const [newRepoRole, setNewRepoRole] = useState('')

  const [defaultWfId, setDefaultWfId] = useState('')
  const [previewUrl, setPreviewUrl] = useState('')
  const [modelAliases, setModelAliases] = useState<Record<string, ModelSpec>>({})
  const [addingOverride, setAddingOverride] = useState(false)
  const [newOverrideKey, setNewOverrideKey] = useState('')
  const [newOverrideProvider, setNewOverrideProvider] = useState('')
  const [newOverrideModel, setNewOverrideModel] = useState('')
  const [newOverrideThinking, setNewOverrideThinking] = useState('')

  const [gitInfo, setGitInfo] = useState<ProjectGitInfo | null>(null)
  const [loadingGit, setLoadingGit] = useState(false)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (initialTab) {
      setTab(initialTab)
      onClearInitialTab?.()
    }
  }, [initialTab, onClearInitialTab])

  useEffect(() => {
    if (!project) return
    setName(project.name)
    setDescription(project.description || '')
    setRepoPath(project.repoPath)
    setRepos(structuredClone(project.repos ?? []))
    setDefaultWfId(project.defaultWorkflowId)
    setPreviewUrl(project.previewUrlTemplate || '')
    setModelAliases(structuredClone(project.modelAliases ?? {}))
    void refreshGit(project.id)
  }, [project?.id, project?.updatedAt])

  async function refreshGit(projectId: string) {
    setLoadingGit(true)
    try {
      const info = await api.getProjectGit(projectId)
      setGitInfo(info)
    } catch {
      setGitInfo(null)
    } finally {
      setLoadingGit(false)
    }
  }

  const providers = runtimeProviders?.providers ?? []
  const installedProviders = useMemo(() => providers.filter((p) => p.available), [providers])
  const installedProviderSet = useMemo(
    () => new Set(installedProviders.map((p) => p.provider)),
    [installedProviders],
  )

  const flowOptions = useMemo<PopoverOption[]>(() => {
    if (flows.length > 0) {
      return flows.map((f) => ({
        value: f.id,
        label: f.name,
        meta: `${f.stages.length} 阶段`,
        description: f.stages.map((s) => s.name).join(' → '),
      }))
    }
    return workflows.map((w) => ({
      value: w.id,
      label: w.name,
      meta: `${w.nodes.length} 步`,
      description: w.description,
    }))
  }, [flows, workflows])

  const gitByPath = useMemo(() => {
    const m = new Map<string, NonNullable<ProjectGitInfo['repos']>[number]>()
    for (const r of gitInfo?.repos ?? []) m.set(r.path, r)
    return m
  }, [gitInfo])

  const sopAliasUsages = useMemo(() => collectStageSOPAliasUsages(stageSops), [stageSops])
  const agentAliasUsages = useMemo(() => collectAgentAliasUsages(agents), [agents])

  const allAliasKeys = useMemo(() => {
    const set = new Set<string>([
      ...Array.from(sopAliasUsages.keys()),
      ...Array.from(agentAliasUsages.keys()),
      ...Object.keys(globalAliases?.aliases ?? {}),
      ...Object.keys(modelAliases),
    ])
    return Array.from(set).sort((a, b) => {
      const aOver = Boolean(modelAliases[a]?.provider)
      const bOver = Boolean(modelAliases[b]?.provider)
      if (aOver !== bOver) return aOver ? -1 : 1
      const aUsed = (sopAliasUsages.get(a)?.length ?? 0) > 0 || (agentAliasUsages.get(a)?.length ?? 0) > 0
      const bUsed = (sopAliasUsages.get(b)?.length ?? 0) > 0 || (agentAliasUsages.get(b)?.length ?? 0) > 0
      if (aUsed !== bUsed) return aUsed ? -1 : 1
      return a.localeCompare(b)
    })
  }, [sopAliasUsages, agentAliasUsages, globalAliases, modelAliases])

  const overrideCount = useMemo(
    () => Object.values(modelAliases).filter((s) => Boolean(s?.provider)).length,
    [modelAliases],
  )

  const aliasesDirty = useMemo(() => {
    if (!project) return false
    return JSON.stringify(project.modelAliases ?? {}) !== JSON.stringify(modelAliases)
  }, [project, modelAliases])

  if (!project) {
    return (
      <div className="page-shell">
        <div className="empty-state">
          <FolderCog size={28} />
          <h3>尚未选择项目</h3>
          <p>请先在左上角切换或注册一个研发项目。</p>
        </div>
      </div>
    )
  }

  function handleAddRepoRow() {
    const p = newRepoPath.trim()
    if (!p) return
    const n = newRepoName.trim() || p.split('/').filter(Boolean).pop() || 'repo'
    setRepos((prev) => [...prev, { name: n, path: p, role: newRepoRole.trim(), primary: prev.length === 0 }])
    setNewRepoName('')
    setNewRepoPath('')
    setNewRepoRole('')
    setAddingRepo(false)
  }

  function enableOverride(aliasKey: string) {
    const fallback = globalAliases?.aliases?.[aliasKey]
    const defaultProv =
      (fallback?.provider && installedProviderSet.has(fallback.provider) ? fallback.provider : '') ||
      installedProviders[0]?.provider ||
      fallback?.provider ||
      ''
    const provObj = providers.find((p) => p.provider === defaultProv)
    setModelAliases((prev) => ({
      ...prev,
      [aliasKey]: {
        provider: defaultProv,
        model: fallback?.provider === defaultProv ? fallback.model || '' : provObj?.defaultModel || '',
        thinkingLevel: fallback?.provider === defaultProv ? fallback.thinkingLevel || undefined : undefined,
      },
    }))
  }

  function updateOverride(aliasKey: string, patch: Partial<ModelSpec>) {
    setModelAliases((prev) => {
      const cur = prev[aliasKey] ?? { provider: '', model: '' }
      return {
        ...prev,
        [aliasKey]: { ...cur, ...patch },
      }
    })
  }

  function clearOverride(aliasKey: string) {
    setModelAliases((prev) => {
      const next = { ...prev }
      delete next[aliasKey]
      return next
    })
  }

  function handleAddCustomOverride() {
    const key = newOverrideKey.trim()
    if (!key) {
      onNotify('请输入别名槽位名称', true)
      return
    }
    const prov = newOverrideProvider || installedProviders[0]?.provider || ''
    if (!prov) {
      onNotify('请选择本机已安装的 CLI 工具', true)
      return
    }
    const provObj = providers.find((p) => p.provider === prov)
    setModelAliases((prev) => ({
      ...prev,
      [key]: {
        provider: prov,
        model: newOverrideModel || provObj?.defaultModel || '',
        thinkingLevel: newOverrideThinking || undefined,
      },
    }))
    setNewOverrideKey('')
    setNewOverrideProvider('')
    setNewOverrideModel('')
    setNewOverrideThinking('')
    setAddingOverride(false)
  }

  async function handleSave() {
    if (!project) return
    if (!name.trim() || !repoPath.trim()) {
      onNotify('项目名称和工作区路径不能为空', true)
      return
    }
    const cleanedOverrides: Record<string, ModelSpec> = {}
    for (const [k, spec] of Object.entries(modelAliases)) {
      const key = k.trim()
      if (!key || !spec?.provider?.trim()) continue
      cleanedOverrides[key] = {
        ...spec,
        provider: spec.provider.trim(),
        model: (spec.model || '').trim(),
        thinkingLevel: (spec.thinkingLevel || '').trim() || undefined,
      }
    }
    setSaving(true)
    try {
      await api.updateProject(project.id, {
        name: name.trim(),
        description: description.trim(),
        repoPath: repoPath.trim(),
        repos,
        defaultWorkflowId: defaultWfId || undefined,
        previewUrlTemplate: previewUrl.trim(),
        modelAliases: cleanedOverrides,
      })
      await onSaved()
      await refreshGit(project.id)
      onNotify(`已保存项目「${name.trim()}」设置`)
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>项目设置</h1>
          <span className="tag">{project.name}</span>
          <span className="page-header-sub">
            管理当前项目的多仓绑定、SOP 模型别名覆写、默认流程与自动检查规则
          </span>
        </div>
        <div className="page-header-actions">
          <button type="button" className="btn primary" disabled={saving} onClick={() => void handleSave()}>
            <Check size={14} />
            <span>{saving ? '保存中…' : aliasesDirty ? '保存项目设置 *' : '保存项目设置'}</span>
          </button>
        </div>
      </header>

      <div className="settings-tabs-bar">
        <div className="underline-tabs">
          <button
            type="button"
            className={`underline-tab ${tab === 'general' ? 'active' : ''}`}
            onClick={() => setTab('general')}
          >
            <FolderCog size={14} />
            <span>项目与多仓管理 ({repos.length || 1})</span>
          </button>
          <button
            type="button"
            className={`underline-tab ${tab === 'aliases' ? 'active' : ''}`}
            onClick={() => setTab('aliases')}
          >
            <Layers size={14} />
            <span>项目模型覆写 ({overrideCount})</span>
          </button>
          <button
            type="button"
            className={`underline-tab ${tab === 'delivery' ? 'active' : ''}`}
            onClick={() => setTab('delivery')}
          >
            <ShieldCheck size={14} />
            <span>默认 SOP 与自动检查</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container" style={{ maxWidth: 880 }}>
          {tab === 'general' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">项目基本信息</div>
                <div className="field-group">
                  <label className="field-label">项目名称</label>
                  <input className="input" value={name} onChange={(e) => setName(e.target.value)} />
                </div>
                <div className="field-group">
                  <label className="field-label">项目说明</label>
                  <textarea
                    className="textarea"
                    rows={2}
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                    placeholder="简述项目业务背景与多仓架构"
                  />
                </div>
                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label">工作区根目录（跨仓对话检索根路径）</label>
                  <input
                    className="input mono"
                    value={repoPath}
                    onChange={(e) => setRepoPath(e.target.value)}
                    placeholder="/Users/.../workspace"
                  />
                </div>
              </section>

              <section>
                <div className="list-group-head" style={{ justifyContent: 'space-between' }}>
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    <GitBranch size={12} />
                    <span>关联 Git 仓库列表（共 {repos.length} 个）</span>
                  </span>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <button
                      type="button"
                      className="btn ghost xs"
                      disabled={loadingGit}
                      onClick={() => void refreshGit(project.id)}
                    >
                      <RefreshCw size={11} className={loadingGit ? 'spin' : ''} />
                      <span>刷新 Git 状态</span>
                    </button>
                    <button
                      type="button"
                      className="btn secondary xs"
                      onClick={() => setAddingRepo((v) => !v)}
                    >
                      <Plus size={12} />
                      <span>添加子仓</span>
                    </button>
                  </div>
                </div>

                {addingRepo && (
                  <div className="surface-card" style={{ marginBottom: 10 }}>
                    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10, marginBottom: 10 }}>
                      <div>
                        <label className="field-label">仓库名</label>
                        <input
                          className="input"
                          value={newRepoName}
                          onChange={(e) => setNewRepoName(e.target.value)}
                          placeholder="例如 reportHub-manage"
                        />
                      </div>
                      <div>
                        <label className="field-label">角色说明（可选）</label>
                        <input
                          className="input"
                          value={newRepoRole}
                          onChange={(e) => setNewRepoRole(e.target.value)}
                          placeholder="例如 管理后台前端"
                        />
                      </div>
                    </div>
                    <div className="field-group">
                      <label className="field-label">本机绝对路径</label>
                      <input
                        className="input mono"
                        value={newRepoPath}
                        onChange={(e) => setNewRepoPath(e.target.value)}
                        placeholder="/Users/scwen/ReportExcel/reportHub-manage"
                      />
                    </div>
                    <div style={{ display: 'flex', gap: 8 }}>
                      <button type="button" className="btn primary sm" onClick={handleAddRepoRow}>
                        加入列表
                      </button>
                      <button type="button" className="btn ghost sm" onClick={() => setAddingRepo(false)}>
                        取消
                      </button>
                    </div>
                  </div>
                )}

                <div className="list-table">
                  {repos.length === 0 ? (
                    <div className="list-row" style={{ cursor: 'default' }}>
                      <span className={`status-dot ${gitInfo?.isGitRepo ? (gitInfo.dirty ? 'warn' : 'ok') : ''}`} />
                      <div className="list-row-main">
                        <div className="list-row-title">{repoPath.split('/').pop() || repoPath}</div>
                        <div className="mono muted-3" style={{ fontSize: 11.5 }}>{repoPath}</div>
                      </div>
                      <div className="list-row-meta">
                        <span className="mono">{gitInfo?.branch || '非 Git 仓'}</span>
                      </div>
                    </div>
                  ) : (
                    repos.map((r, idx) => {
                      const st = gitByPath.get(r.path)
                      return (
                        <div key={r.path} className="list-row" style={{ cursor: 'default' }}>
                          <span className={`status-dot ${st?.isGitRepo ? (st.dirty ? 'warn' : 'ok') : ''}`} />
                          <div className="list-row-main">
                            <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                              <span className="list-row-title">{r.name}</span>
                              {r.primary && <span className="tag accent">主交付仓</span>}
                              {r.role && <span className="tag">{r.role}</span>}
                            </div>
                            <div className="mono muted-3" style={{ fontSize: 11.5 }}>{r.path}</div>
                          </div>
                          <div className="list-row-meta">
                            {st?.isGitRepo && (
                              <>
                                <span className="mono">{st.branch || 'HEAD'}</span>
                                <span className="muted-3">{st.dirty ? '有改动' : '干净'}</span>
                              </>
                            )}
                          </div>
                          <div className="list-row-actions">
                            {!r.primary && (
                              <button
                                type="button"
                                className="icon-btn"
                                title="设为主交付仓"
                                onClick={() =>
                                  setRepos((prev) => prev.map((it, i) => ({ ...it, primary: i === idx })))
                                }
                              >
                                <Star size={13} />
                              </button>
                            )}
                            <button
                              type="button"
                              className="icon-btn danger"
                              title="移除此仓库"
                              onClick={() => setRepos((prev) => prev.filter((_, i) => i !== idx))}
                            >
                              <Trash2 size={13} />
                            </button>
                          </div>
                        </div>
                      )
                    })
                  )}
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
                      项目级 SOP 模型别名覆写（优先于全局映射）
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0, lineHeight: 1.55 }}>
                      未覆写的槽位默认继承「平台设置 → 全局模型别名」；当「{project.name}」的 SOP 阶段需要针对性使用特定本机 CLI 或模型时，在此开启覆写并点击右上角「保存项目设置」即可。
                    </p>
                  </div>
                  <div style={{ display: 'flex', gap: 6, flexShrink: 0 }}>
                    <button type="button" className="btn ghost sm" onClick={onOpenPlatformAliases}>
                      <span>全局映射</span>
                      <ArrowUpRight size={13} />
                    </button>
                    {overrideCount > 0 && (
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={() => setModelAliases({})}
                      >
                        <RotateCcw size={13} />
                        <span>全部恢复继承全局</span>
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn secondary sm"
                      onClick={() => {
                        if (!addingOverride && !newOverrideProvider && installedProviders[0]) {
                          setNewOverrideProvider(installedProviders[0].provider)
                          setNewOverrideModel(installedProviders[0].defaultModel || '')
                        }
                        setAddingOverride((v) => !v)
                      }}
                    >
                      <Plus size={13} />
                      <span>新增覆写</span>
                    </button>
                  </div>
                </div>
              </section>

              {addingOverride && (() => {
                const newOverThinkOpts = buildThinkingOptions(
                  providers,
                  newOverrideProvider,
                  newOverrideModel,
                  newOverrideThinking,
                )
                return (
                <section className="surface-card">
                  <div className="section-heading">新增项目级槽位覆写</div>
                  <div
                    style={{
                      display: 'grid',
                      gridTemplateColumns: newOverThinkOpts.length > 0 ? '1fr 1fr 1fr 1fr' : '1fr 1fr 1fr',
                      gap: 10,
                      marginBottom: 12,
                    }}
                  >
                    <div>
                      <label className="field-label">别名槽位名</label>
                      <input
                        className="input mono"
                        value={newOverrideKey}
                        onChange={(e) => setNewOverrideKey(e.target.value)}
                        placeholder="例如 implementer / custom-slot"
                      />
                    </div>
                    <div>
                      <label className="field-label">本机 CLI 工具</label>
                      <PopoverSelect
                        value={newOverrideProvider}
                        options={buildProviderOptions(providers, newOverrideProvider)}
                        placeholder="选择本机 CLI"
                        onChange={(prov) => {
                          const p = providers.find((x) => x.provider === prov)
                          setNewOverrideProvider(prov)
                          setNewOverrideModel(p?.defaultModel || '')
                          setNewOverrideThinking('')
                        }}
                      />
                    </div>
                    <div>
                      <label className="field-label">真实模型</label>
                      <PopoverSelect
                        value={newOverrideModel}
                        disabled={!newOverrideProvider}
                        options={buildModelOptions(providers, newOverrideProvider, newOverrideModel)}
                        searchable={(providers.find((x) => x.provider === newOverrideProvider)?.models?.length ?? 0) > 6}
                        onChange={(mod) => {
                          setNewOverrideModel(mod)
                          setNewOverrideThinking('')
                        }}
                      />
                    </div>
                    {newOverThinkOpts.length > 0 && (
                      <div>
                        <label className="field-label">思考等级</label>
                        <PopoverSelect
                          value={newOverrideThinking}
                          options={newOverThinkOpts}
                          onChange={setNewOverrideThinking}
                        />
                      </div>
                    )}
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button type="button" className="btn primary sm" onClick={handleAddCustomOverride}>
                      <Check size={13} />
                      <span>加入覆写</span>
                    </button>
                    <button type="button" className="btn ghost sm" onClick={() => setAddingOverride(false)}>
                      取消
                    </button>
                  </div>
                </section>
                )
              })()}

              <section>
                <div className="list-group-head">
                  <span>本项目 SOP 槽位映射状态</span>
                  <span className="tabular-nums">
                    已覆写 {overrideCount} / 共 {allAliasKeys.length} 个槽位
                  </span>
                </div>

                <div className="list-table">
                  {allAliasKeys.map((aliasKey) => {
                    const overrideSpec = modelAliases[aliasKey]
                    const isOverridden = Boolean(overrideSpec?.provider)
                    const globalSpec = globalAliases?.aliases?.[aliasKey]
                    const effectiveSpec = isOverridden ? overrideSpec : globalSpec
                    const cliReady =
                      Boolean(effectiveSpec?.provider) &&
                      (effectiveSpec!.provider === 'mock' || installedProviderSet.has(effectiveSpec!.provider))
                    const usages = sopAliasUsages.get(aliasKey) ?? []
                    const agentUsages = agentAliasUsages.get(aliasKey) ?? []
                    const provOpts = buildProviderOptions(providers, overrideSpec?.provider)
                    const modOpts = buildModelOptions(providers, overrideSpec?.provider || '', overrideSpec?.model)
                    const thinkOpts = buildThinkingOptions(
                      providers,
                      overrideSpec?.provider || '',
                      overrideSpec?.model,
                      overrideSpec?.thinkingLevel,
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
                            {isOverridden ? (
                              <span className="tag accent">本项目覆写</span>
                            ) : (
                              <span className="tag">继承全局</span>
                            )}
                            {!effectiveSpec?.provider && <span className="tag warn">尚未映射</span>}
                            <span className="muted-3" style={{ fontSize: 12 }}>
                              {isOverridden
                                ? `全局原值：${formatSpecLabel(globalSpec, providers)}`
                                : `当前生效：${formatSpecLabel(globalSpec, providers)}`}
                            </span>
                          </div>

                          <div style={{ flexShrink: 0 }}>
                            {isOverridden ? (
                              <button
                                type="button"
                                className="btn ghost xs"
                                onClick={() => clearOverride(aliasKey)}
                              >
                                <RotateCcw size={12} />
                                <span>恢复继承全局</span>
                              </button>
                            ) : (
                              <button
                                type="button"
                                className="btn secondary xs"
                                onClick={() => enableOverride(aliasKey)}
                              >
                                <span>覆写此槽位</span>
                              </button>
                            )}
                          </div>
                        </div>

                        {(usages.length > 0 || agentUsages.length > 0) && (
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 5 }}>
                            {agentUsages.map((ag) => (
                              <span key={`ag-${ag.id}`} className="tag accent">
                                Agent · {ag.name}
                              </span>
                            ))}
                            {usages.map((u, idx) => (
                              <button
                                key={`${u.stageKey}-${u.stepKey}-${idx}`}
                                type="button"
                                className="tag"
                                style={{ cursor: 'pointer', border: 'none' }}
                                onClick={() =>
                                  onOpenStageSOP
                                    ? onOpenStageSOP(undefined, u.stageKey)
                                    : onOpenWorkflow(defaultWfId)
                                }
                              >
                                {u.stageName} · {u.stepName}
                              </button>
                            ))}
                          </div>
                        )}

                        {isOverridden && (
                          <div
                            style={{
                              display: 'grid',
                              gridTemplateColumns: thinkOpts.length > 0 ? '1fr 1fr 1fr' : '1fr 1fr',
                              gap: 10,
                            }}
                          >
                            <div>
                              <label className="field-label">本项目本机 CLI 工具</label>
                              <PopoverSelect
                                value={overrideSpec?.provider || ''}
                                options={provOpts}
                                size="sm"
                                onChange={(prov) => {
                                  const p = providers.find((x) => x.provider === prov)
                                  const nextMod = p?.defaultModel || ''
                                  const { levels } = getThinkingCatalog(providers, prov, nextMod)
                                  const nextThink = levels.some((l) => l.value === overrideSpec?.thinkingLevel)
                                    ? overrideSpec?.thinkingLevel || ''
                                    : ''
                                  updateOverride(aliasKey, {
                                    provider: prov,
                                    model: nextMod,
                                    thinkingLevel: nextThink,
                                  })
                                }}
                              />
                            </div>
                            <div>
                              <label className="field-label">本项目真实模型</label>
                              <PopoverSelect
                                value={overrideSpec?.model || ''}
                                disabled={!overrideSpec?.provider}
                                options={modOpts}
                                searchable={modOpts.length > 6}
                                size="sm"
                                onChange={(mod) => {
                                  const { levels } = getThinkingCatalog(
                                    providers,
                                    overrideSpec?.provider || '',
                                    mod,
                                  )
                                  const nextThink = levels.some((l) => l.value === overrideSpec?.thinkingLevel)
                                    ? overrideSpec?.thinkingLevel || ''
                                    : ''
                                  updateOverride(aliasKey, { model: mod, thinkingLevel: nextThink })
                                }}
                              />
                            </div>
                            {thinkOpts.length > 0 && (
                              <div>
                                <label className="field-label">思考等级</label>
                                <PopoverSelect
                                  value={overrideSpec?.thinkingLevel || ''}
                                  disabled={!overrideSpec?.provider}
                                  options={thinkOpts}
                                  size="sm"
                                  onChange={(lv) => updateOverride(aliasKey, { thinkingLevel: lv })}
                                />
                              </div>
                            )}
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              </section>
            </div>
          )}

          {tab === 'delivery' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">默认研发流程</div>
                <div className="field-group">
                  <label className="field-label">新建需求时默认选用的交付流程（各阶段具体步骤由「阶段 SOP」定义）</label>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <div style={{ flex: 1 }}>
                      <PopoverSelect value={defaultWfId} options={flowOptions} onChange={setDefaultWfId} />
                    </div>
                    <button
                      type="button"
                      className="btn secondary sm"
                      onClick={() =>
                        onOpenStageSOP
                          ? onOpenStageSOP(defaultWfId, 'implement')
                          : onOpenWorkflow(defaultWfId)
                      }
                    >
                      定制阶段 SOP →
                    </button>
                  </div>
                </div>
                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label">验收体验预览 URL 模板（可选）</label>
                  <input
                    className="input mono"
                    value={previewUrl}
                    onChange={(e) => setPreviewUrl(e.target.value)}
                    placeholder="例如 http://127.0.0.1:3000"
                  />
                </div>
                <p className="muted" style={{ margin: '12px 0 0', fontSize: 12 }}>
                  项目的自动检查与异构审查步骤直接配置在「开发实现」等阶段的 SOP 中，按需添加，无需额外配置文件。
                </p>
              </section>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
