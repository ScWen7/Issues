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
  StageOwners,
  User,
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
import { StageOwnerFields, ownerStages } from './MemberSelect'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

export type ProjectTab = 'general' | 'delivery' | 'aliases'

interface Props {
  project: Project | null
  users: User[]
  workflows: WorkflowTemplate[]
  flows: DeliveryFlow[]
  stageSops: ProjectStageSOPItem[]
  agents?: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  initialTab?: ProjectTab | null
  onClearInitialTab?: () => void
  onDirtyChange?: (dirty: boolean) => void
  onSaved: () => Promise<void>
  onOpenWorkflow: (wfId: string) => void
  onOpenStageSOP?: (flowId?: string, stageKey?: StageKey) => void
  onOpenPlatformAliases: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function ProjectSettingsView({
  project,
  users,
  workflows,
  flows,
  stageSops,
  agents = [],
  globalAliases,
  runtimeProviders,
  initialTab,
  onClearInitialTab,
  onDirtyChange,
  onSaved,
  onOpenWorkflow,
  onOpenStageSOP,
  onOpenPlatformAliases,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<ProjectTab>(initialTab || 'general')
  const [name, setName] = useState(() => project?.name ?? '')
  const [description, setDescription] = useState(() => project?.description || '')
  const [repoPath, setRepoPath] = useState(() => project?.repoPath ?? '')
  const [repos, setRepos] = useState<ProjectRepo[]>(() => structuredClone(project?.repos ?? []))
  const [implementMaxParallel, setImplementMaxParallel] = useState<number>(
    () => project?.implementMaxParallel ?? 1,
  )
  const [addingRepo, setAddingRepo] = useState(false)
  const [newRepoName, setNewRepoName] = useState('')
  const [newRepoPath, setNewRepoPath] = useState('')
  const [newRepoRole, setNewRepoRole] = useState('')

  const [defaultWfId, setDefaultWfId] = useState(() => project?.defaultWorkflowId ?? '')
  const [owners, setOwners] = useState<StageOwners>(() => project?.defaultStageOwners || {})
  const [previewUrl, setPreviewUrl] = useState(() => project?.previewUrlTemplate || '')
  const [modelAliases, setModelAliases] = useState<Record<string, ModelSpec>>(
    () => structuredClone(project?.modelAliases ?? {}),
  )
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
    setOwners(project.defaultStageOwners || {})
    setDescription(project.description || '')
    setRepoPath(project.repoPath)
    setRepos(structuredClone(project.repos ?? []))
    setImplementMaxParallel(project.implementMaxParallel ?? 1)
    setDefaultWfId(project.defaultWorkflowId)
    setPreviewUrl(project.previewUrlTemplate || '')
    setModelAliases(structuredClone(project.modelAliases ?? {}))
    setAddingRepo(false)
    setAddingOverride(false)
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

  const ownersDirty = useMemo(
    () => ownerStages.some((stage) => (owners[stage] || '') !== (project?.defaultStageOwners?.[stage] || '')),
    [owners, project?.defaultStageOwners],
  )

  const generalDirty = useMemo(() => {
    if (!project) return false
    if (name !== project.name) return true
    if (description !== (project.description || '')) return true
    if (repoPath !== (project.repoPath || '')) return true
    if (JSON.stringify(repos) !== JSON.stringify(project.repos ?? [])) return true
    if (repos.length > 1 && implementMaxParallel !== (project.implementMaxParallel ?? 1)) return true
    return false
  }, [project, name, description, repoPath, repos, implementMaxParallel])

  const deliveryDirty = useMemo(() => {
    if (!project) return false
    if (defaultWfId !== (project.defaultWorkflowId || '')) return true
    if (previewUrl !== (project.previewUrlTemplate || '')) return true
    if (ownersDirty) return true
    return false
  }, [project, defaultWfId, previewUrl, ownersDirty])

  const aliasesDirty = useMemo(() => {
    if (!project) return false
    return JSON.stringify(project.modelAliases ?? {}) !== JSON.stringify(modelAliases)
  }, [project, modelAliases])

  const isDirty = Boolean(project) && (generalDirty || deliveryDirty || aliasesDirty)

  useEffect(() => {
    onDirtyChange?.(isDirty)
    return () => onDirtyChange?.(false)
  }, [isDirty, onDirtyChange])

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

  function handleDiscard() {
    if (!project) return
    setName(project.name)
    setOwners(project.defaultStageOwners || {})
    setDescription(project.description || '')
    setRepoPath(project.repoPath)
    setRepos(structuredClone(project.repos ?? []))
    setImplementMaxParallel(project.implementMaxParallel ?? 1)
    setDefaultWfId(project.defaultWorkflowId)
    setPreviewUrl(project.previewUrlTemplate || '')
    setModelAliases(structuredClone(project.modelAliases ?? {}))
    setAddingRepo(false)
    setAddingOverride(false)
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
      onNotify('请输入模型别名', true)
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
    if (!name.trim() || (project.repoPath && !repoPath.trim())) {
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
        defaultStageOwners: ownersDirty ? Object.fromEntries(Object.entries(owners).filter(([, id]) => id)) : undefined,
        name: name.trim(),
        description: description.trim(),
        repoPath: repoPath.trim(),
        repos,
        implementMaxParallel: repos.length > 1 ? implementMaxParallel : undefined,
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
          <span className="page-header-sub">
            {project.name} · 管理仓库绑定、交付流程与默认分工、项目级模型覆写
          </span>
        </div>
        <div className="page-header-actions">
          {isDirty && (
            <button type="button" className="btn ghost" disabled={saving} onClick={handleDiscard}>
              放弃更改
            </button>
          )}
          <button type="button" className="btn primary" disabled={!isDirty || saving} onClick={() => void handleSave()}>
            <Check size={14} />
            <span>{saving ? '保存中…' : '保存项目设置'}</span>
          </button>
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="项目设置分区">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'general'}
            className={`underline-tab ${tab === 'general' ? 'active' : ''}`}
            onClick={() => setTab('general')}
          >
            <FolderCog size={14} />
            <span>基本与多仓 ({repos.length || 1})</span>
            {generalDirty && <span className="page-tab-dirty-dot" title="有未保存更改" />}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'delivery'}
            className={`underline-tab ${tab === 'delivery' ? 'active' : ''}`}
            onClick={() => setTab('delivery')}
          >
            <ShieldCheck size={14} />
            <span>交付与分工</span>
            {deliveryDirty && <span className="page-tab-dirty-dot" title="有未保存更改" />}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'aliases'}
            className={`underline-tab ${tab === 'aliases' ? 'active' : ''}`}
            onClick={() => setTab('aliases')}
          >
            <Layers size={14} />
            <span>模型覆写 ({overrideCount})</span>
            {aliasesDirty && <span className="page-tab-dirty-dot" title="有未保存更改" />}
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
                        placeholder="/Users/.../your-subrepo"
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
                        <div className="list-row-title">{repoPath ? repoPath.split('/').pop() || repoPath : '未绑定本地代码目录'}</div>
                        {repoPath && <div className="mono muted-3" style={{ fontSize: 11.5 }}>{repoPath}</div>}
                      </div>
                      <div className="list-row-meta">
                        <span className="mono">{repoPath ? (gitInfo?.branch || '非 Git 仓') : '待绑定'}</span>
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
                              {r.role && <span className="muted-3" style={{ fontSize: 12 }}>· {r.role}</span>}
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

              {repos.length > 1 && (
                <section className="surface-card">
                  <div className="section-heading">多仓并行开发上限</div>
                  <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
                    当需求在「技术方案」阶段拆分为多个独立工作包时，允许同时并发开发的仓库数量上限。
                  </p>
                  <div className="seg-tabs" role="radiogroup" aria-label="跨仓最大并发数">
                    {[1, 2, 3, 4].map((num) => (
                      <button
                        key={num}
                        type="button"
                        role="radio"
                        aria-checked={implementMaxParallel === num}
                        className={`seg-tab tabular-nums ${implementMaxParallel === num ? 'active' : ''}`}
                        onClick={() => setImplementMaxParallel(num)}
                      >
                        {num} 仓并发
                      </button>
                    ))}
                  </div>
                </section>
              )}
            </div>
          )}

          {tab === 'delivery' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div className="section-heading">默认研发流程与预览</div>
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
                  项目的自动检查与异构审查步骤直接配置在「阶段 SOP」中，按需添加，无需额外配置文件。
                </p>
              </section>

              <section className="surface-card">
                <div className="section-heading">默认阶段负责人</div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 0, marginBottom: 12 }}>
                  新建任务或推进阶段未单独指定负责人时，自动指派给这里配置的默认成员。
                </p>
                <StageOwnerFields
                  users={users}
                  owners={owners}
                  emptyLabel="不指定"
                  onChange={(stage, id) => setOwners((prev) => ({ ...prev, [stage]: id }))}
                />
              </section>
            </div>
          )}

          {tab === 'aliases' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 12, flexWrap: 'wrap' }}>
                  <div>
                    <div className="section-heading" style={{ marginBottom: 4 }}>
                      项目级模型别名覆写
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0, lineHeight: 1.55 }}>
                      未覆写的别名自动继承团队默认映射。
                      <button
                        type="button"
                        className="link-btn"
                        style={{ marginLeft: 6, fontSize: 12.5 }}
                        onClick={onOpenPlatformAliases}
                      >
                        <span>管理平台全局模型</span>
                        <ArrowUpRight size={12} />
                      </button>
                    </p>
                  </div>
                  <div style={{ display: 'flex', gap: 6, flexShrink: 0 }}>
                    {overrideCount > 0 && (
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={() => setModelAliases({})}
                      >
                        <RotateCcw size={13} />
                        <span>全部恢复全局</span>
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
                      <span>新增项目覆写</span>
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
                    <div className="section-heading">新增项目模型覆写</div>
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
                          value={newOverrideKey}
                          onChange={(e) => setNewOverrideKey(e.target.value)}
                          placeholder="例如 implementer / qa-review"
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
                        <label className="field-label">实际模型</label>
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
                        <span>添加到项目配置</span>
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
                  <span>本项目模型配置状态</span>
                  <span className="tabular-nums">
                    已覆写 {overrideCount} / 共 {allAliasKeys.length} 个别名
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
                            {!effectiveSpec?.provider ? (
                              <span className="tag warn">待配置模型</span>
                            ) : isOverridden ? (
                              <span className="muted" style={{ fontSize: 12 }}>
                                本项目覆写 · 全局为 {formatSpecLabel(globalSpec, providers)}
                              </span>
                            ) : (
                              <span className="muted-3" style={{ fontSize: 12 }}>
                                继承全局 · {formatSpecLabel(globalSpec, providers)}
                              </span>
                            )}
                          </div>

                          <div style={{ flexShrink: 0 }}>
                            {isOverridden ? (
                              <button
                                type="button"
                                className="btn ghost xs"
                                onClick={() => clearOverride(aliasKey)}
                              >
                                <RotateCcw size={12} />
                                <span>恢复全局</span>
                              </button>
                            ) : (
                              <button
                                type="button"
                                className="btn secondary xs"
                                onClick={() => enableOverride(aliasKey)}
                              >
                                <span>覆写此别名</span>
                              </button>
                            )}
                          </div>
                        </div>

                        {(usages.length > 0 || agentUsages.length > 0) && (
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                            {agentUsages.map((ag) => (
                              <span key={`ag-${ag.id}`} className="muted-3" style={{ fontSize: 12 }}>
                                Agent · {ag.name}
                              </span>
                            ))}
                            {usages.map((u, idx) => (
                              <button
                                key={`${u.stageKey}-${u.stepKey}-${idx}`}
                                type="button"
                                className="btn ghost xs"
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
                              gridTemplateColumns: 'repeat(auto-fit, minmax(150px, 1fr))',
                              gap: 10,
                            }}
                          >
                            <div>
                              <label className="field-label">本机 CLI 工具</label>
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
                              <label className="field-label">实际模型</label>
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
        </div>
      </div>
    </div>
  )
}
