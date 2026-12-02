import { useEffect, useMemo, useState } from 'react'
import {
  ArrowUpRight,
  Check,
  FolderCog,
  GitBranch,
  Plus,
  RefreshCw,
  ShieldCheck,
  Star,
  Trash2,
} from 'lucide-react'
import { api } from '../api'
import type {
  DeliveryFlow,
  Project,
  ProjectGitInfo,
  ProjectRepo,
  StageKey,
  StageOwners,
  User,
  WorkflowTemplate,
} from '../types'
import { StageOwnerFields, ownerStages } from './MemberSelect'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

export type ProjectTab = 'general' | 'delivery'

interface Props {
  project: Project | null
  users: User[]
  workflows: WorkflowTemplate[]
  flows: DeliveryFlow[]
  initialTab?: ProjectTab | null
  onClearInitialTab?: () => void
  onDirtyChange?: (dirty: boolean) => void
  onSaved: () => Promise<void>
  onOpenWorkflow: (wfId: string) => void
  onOpenStageSOP?: (flowId?: string, stageKey?: StageKey) => void
  onOpenPersonalAliases?: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function ProjectSettingsView({
  project,
  users,
  workflows,
  flows,
  initialTab,
  onClearInitialTab,
  onDirtyChange,
  onSaved,
  onOpenWorkflow,
  onOpenStageSOP,
  onOpenPersonalAliases,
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
    setAddingRepo(false)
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

  const isDirty = Boolean(project) && (generalDirty || deliveryDirty)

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
    setAddingRepo(false)
  }

  function handleAddRepoRow() {
    const p = newRepoPath.trim()
    const n = newRepoName.trim() || (p ? p.split('/').filter(Boolean).pop() || '' : '')
    if (!n) {
      onNotify('请填写逻辑仓库名称', true)
      return
    }
    setRepos((prev) => [...prev, { name: n, path: p, role: newRepoRole.trim(), primary: prev.length === 0 }])
    setNewRepoName('')
    setNewRepoPath('')
    setNewRepoRole('')
    setAddingRepo(false)
  }

  async function handleSave() {
    if (!project) return
    if (!name.trim()) {
      onNotify('项目名称不能为空', true)
      return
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
            {project.name} · 维护本项目的逻辑仓库清单、交付流程与默认分工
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
            <span>基本与仓库 ({repos.length || 1})</span>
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
                <div className="field-group" style={{ marginBottom: 0 }}>
                  <label className="field-label">项目说明</label>
                  <textarea
                    className="textarea"
                    rows={2}
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                    placeholder="简述项目业务背景与多仓架构"
                  />
                </div>
              </section>

              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 12, marginBottom: 12 }}>
                  <div>
                    <div className="section-heading" style={{ marginBottom: 2 }}>
                      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                        <GitBranch size={13} />
                        <span>逻辑仓库清单（团队共享 · 共 {repos.length || 1} 个）</span>
                      </span>
                    </div>
                    <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
                      定义项目包含的逻辑仓库名称、主交付仓与角色分工；各成员开发机（Runner）按仓库名自动匹配本机路径。
                    </p>
                  </div>
                  <button
                    type="button"
                    className="btn secondary xs"
                    style={{ flexShrink: 0 }}
                    onClick={() => setAddingRepo((v) => !v)}
                  >
                    <Plus size={12} />
                    <span>添加子仓</span>
                  </button>
                </div>

                {addingRepo && (
                  <div className="harness-section-card" style={{ marginBottom: 12 }}>
                    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10, marginBottom: 10 }}>
                      <div>
                        <label className="field-label">逻辑仓库名</label>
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
                      <label className="field-label">
                        控制面本机目录（可选 · 仅单机或控制面本地执行兜底，Runner 模式以各成员开发机为准）
                      </label>
                      <input
                        className="input mono"
                        value={newRepoPath}
                        onChange={(e) => setNewRepoPath(e.target.value)}
                        placeholder="可选 · 例如 /Users/.../your-subrepo"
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
                      <div className="list-row-main">
                        <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                          <span className="list-row-title">{project.name}</span>
                          <span className="tag accent">默认单仓</span>
                        </div>
                        <div className="list-row-sub">
                          尚未拆分子仓；若需前端/后端多仓协同，可点击右上角「添加子仓」定义逻辑仓库。
                        </div>
                      </div>
                    </div>
                  ) : (
                    repos.map((r, idx) => {
                      const st = r.path ? gitByPath.get(r.path) : undefined
                      return (
                        <div key={`${r.name}-${idx}`} className="list-row" style={{ cursor: 'default' }}>
                          <span className={`status-dot ${st?.isGitRepo ? (st.dirty ? 'warn' : 'ok') : ''}`} />
                          <div className="list-row-main">
                            <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                              <span className="list-row-title">{r.name}</span>
                              {r.primary && <span className="tag accent">主交付仓</span>}
                              {r.role && <span className="muted-3" style={{ fontSize: 12 }}>· {r.role}</span>}
                            </div>
                            <div className={`${r.path ? 'mono ' : ''}muted-3`} style={{ fontSize: 11.5 }}>
                              {r.path ? `控制面目录 · ${r.path}` : '由成员开发机 Runner 按仓库名映射本机路径'}
                            </div>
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

              <section className="surface-card">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, marginBottom: 4 }}>
                  <div className="section-heading" style={{ margin: 0 }}>控制面本机执行目录（单机 / 集中执行兜底）</div>
                  <button
                    type="button"
                    className="btn ghost xs"
                    disabled={loadingGit}
                    onClick={() => void refreshGit(project.id)}
                  >
                    <RefreshCw size={11} className={loadingGit ? 'spin' : ''} />
                    <span>刷新控制面 Git 状态</span>
                  </button>
                </div>
                <p className="muted" style={{ fontSize: 12.5, marginTop: 4, marginBottom: 12 }}>
                  仅当任务在控制面宿主机本地执行或进行跨仓对话检索时使用；若任务调度至成员个人开发机（Runner），将自动使用该成员开发机上报的本地仓库路径。
                </p>
                <div className="field-group" style={{ marginBottom: 8 }}>
                  <label className="field-label">工作区根目录</label>
                  <input
                    className="input mono"
                    value={repoPath}
                    onChange={(e) => setRepoPath(e.target.value)}
                    placeholder="可选 · 例如 /Users/.../workspace"
                  />
                </div>
                <div className="list-row-sub" style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                  <span className={`status-dot ${gitInfo?.isGitRepo ? (gitInfo.dirty ? 'warn' : 'ok') : ''}`} />
                  <span>
                    {gitInfo?.isGitRepo
                      ? `控制面宿主机 Git 分支 ${gitInfo.branch || 'HEAD'}（${gitInfo.dirty ? '有未提交改动' : '工作区干净'}）`
                      : repoPath
                        ? '控制面本机未检测到有效 Git 仓库（纯 Runner 协作可忽略）'
                        : '未配置控制面兜底目录（任务将仅通过成员开发机 Runner 执行）'}
                  </span>
                </div>
              </section>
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
                <p className="muted" style={{ margin: '12px 0 0', fontSize: 12, lineHeight: 1.55 }}>
                  项目的自动检查、审查与模型别名均在「阶段 SOP」中声明；执行时按开发者个人扫描到的本地 CLI 解析。
                  {onOpenPersonalAliases && (
                    <button
                      type="button"
                      className="link-btn"
                      style={{ marginLeft: 6, fontSize: 12 }}
                      onClick={onOpenPersonalAliases}
                    >
                      <span>配置我的模型映射</span>
                      <ArrowUpRight size={11} />
                    </button>
                  )}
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
        </div>
      </div>
    </div>
  )
}
