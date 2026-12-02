import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  AlertCircle,
  BookOpen,
  Bot,
  Folders,
  GitBranch,
  Plus,
  ScrollText,
  Sparkles,
  Users,
} from 'lucide-react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  HarnessAsset,
  HarnessBinding,
  KnowledgeItem,
  Project,
  ProjectStageSOPItem,
  RuntimeProvidersResponse,
  StageKey,
  User,
} from '../types'
import { AgentsView } from './AgentsView'
import { HarnessView } from './HarnessView'
import { KnowledgeView } from './KnowledgeView'
import { MembersPanel } from './MembersPanel'
import { WorkflowsView } from './WorkflowsView'

export type PlatformTab = 'baselines' | 'projects' | 'members'
export type PlatformBaselineKind = 'sop' | 'harness' | 'agents' | 'knowledge'

interface Props {
  users: User[]
  currentUser: User
  onUserSaved: (user: User) => void
  projects: Project[]
  selectedProjectId: string
  agents: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  initialTab?: PlatformTab | null
  initialBaselineKind?: PlatformBaselineKind | null
  initialBaselineAssetId?: string | null
  initialBaselineKnowledgeId?: string | null
  initialBaselineStageKey?: StageKey | null
  onClearInitialTab?: () => void
  onClearInitialBaseline?: () => void
  onBaselinesMutated?: () => Promise<void>
  onDirtyChange?: (dirty: boolean) => void
  onSelectProject: (id: string) => void
  onOpenProjectSettings: (id: string, tab?: 'general' | 'delivery') => void
  onOpenNewProject: () => void
  onOpenPersonalAliases: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function PlatformSettingsView({
  users,
  currentUser,
  onUserSaved,
  projects,
  selectedProjectId,
  agents,
  globalAliases,
  runtimeProviders,
  initialTab,
  initialBaselineKind,
  initialBaselineAssetId,
  initialBaselineKnowledgeId,
  initialBaselineStageKey,
  onClearInitialTab,
  onClearInitialBaseline,
  onBaselinesMutated,
  onDirtyChange,
  onSelectProject,
  onOpenProjectSettings,
  onOpenNewProject,
  onOpenPersonalAliases,
  onNotify,
}: Props) {
  const [tab, setTab] = useState<PlatformTab>(initialTab || 'baselines')
  const [baselineKind, setBaselineKind] = useState<PlatformBaselineKind>(
    initialBaselineKind || 'sop',
  )
  const [focusedAssetId, setFocusedAssetId] = useState<string | null>(
    initialBaselineAssetId ?? null,
  )
  const [focusedKnowledgeId, setFocusedKnowledgeId] = useState<string | null>(
    initialBaselineKnowledgeId ?? null,
  )
  const [focusedStageKey, setFocusedStageKey] = useState<StageKey | null>(
    initialBaselineStageKey ?? null,
  )
  const [baselineStageSops, setBaselineStageSops] = useState<ProjectStageSOPItem[] | null>(null)
  const [baselineAssets, setBaselineAssets] = useState<HarnessAsset[] | null>(null)
  const [baselineBindings, setBaselineBindings] = useState<HarnessBinding[] | null>(null)
  const [baselineAgents, setBaselineAgents] = useState<Agent[] | null>(null)
  const [baselineKnowledge, setBaselineKnowledge] = useState<KnowledgeItem[] | null>(null)
  const [baselinesLoading, setBaselinesLoading] = useState(false)
  const [baselinesError, setBaselinesError] = useState('')
  const [sopBaselineDirty, setSopBaselineDirty] = useState(false)

  useEffect(() => {
    if (initialTab) {
      setTab(initialTab)
      onClearInitialTab?.()
    }
  }, [initialTab, onClearInitialTab])

  useEffect(() => {
    if (
      initialBaselineKind ||
      initialBaselineAssetId ||
      initialBaselineKnowledgeId ||
      initialBaselineStageKey
    ) {
      if (initialBaselineKind) setBaselineKind(initialBaselineKind)
      if (initialBaselineAssetId !== undefined) setFocusedAssetId(initialBaselineAssetId ?? null)
      if (initialBaselineKnowledgeId !== undefined) {
        setFocusedKnowledgeId(initialBaselineKnowledgeId ?? null)
      }
      if (initialBaselineStageKey !== undefined) setFocusedStageKey(initialBaselineStageKey ?? null)
      onClearInitialBaseline?.()
    }
  }, [
    initialBaselineKind,
    initialBaselineAssetId,
    initialBaselineKnowledgeId,
    initialBaselineStageKey,
    onClearInitialBaseline,
  ])

  const loadBaselines = useCallback(async (showSpinner = false) => {
    if (showSpinner) setBaselinesLoading(true)
    try {
      const [sopRes, assetRes, bindRes, agentRes, knRes] = await Promise.all([
        api.listPlatformStageSOPs(),
        api.listHarnessAssets({ scope: 'team' }),
        api.listHarnessBindings({ includeTeamDefaults: true }),
        api.listAgents(),
        api.listKnowledge({ scope: 'team' }),
      ])
      setBaselineStageSops(sopRes.stageSops ?? [])
      setBaselineAssets(assetRes.assets ?? [])
      setBaselineBindings((bindRes.bindings ?? []).filter((b) => !b.projectId))
      setBaselineAgents((agentRes.agents ?? []).filter((a) => !a.projectId))
      setBaselineKnowledge(knRes.items ?? [])
      setBaselinesError('')
    } catch (err) {
      setBaselinesError(err instanceof Error ? err.message : String(err))
    } finally {
      setBaselinesLoading(false)
    }
  }, [])

  useEffect(() => {
    if (tab !== 'baselines') return
    void loadBaselines(baselineStageSops === null)
  }, [tab, loadBaselines, baselineStageSops])

  const refreshBaselinesAndParent = useCallback(async () => {
    await loadBaselines(false)
    await onBaselinesMutated?.()
  }, [loadBaselines, onBaselinesMutated])

  const hasUnsaved = tab === 'baselines' && baselineKind === 'sop' && sopBaselineDirty

  useEffect(() => {
    onDirtyChange?.(hasUnsaved)
    return () => onDirtyChange?.(false)
  }, [hasUnsaved, onDirtyChange])

  const teamAgentsFallback = useMemo(() => agents.filter((a) => !a.projectId), [agents])

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>平台设置</h1>
          <span className="page-header-sub">
            管理团队研发基线、项目目录与成员权限
          </span>
        </div>
        <div className="page-header-actions">
          {tab === 'projects' && (
            <button type="button" className="btn primary" onClick={onOpenNewProject}>
              <Plus size={14} />
              <span>注册新项目</span>
            </button>
          )}
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="平台设置分区">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'baselines'}
            className={`underline-tab ${tab === 'baselines' ? 'active' : ''}`}
            onClick={() => setTab('baselines')}
          >
            <Sparkles size={14} />
            <span>团队基线</span>
            {sopBaselineDirty && baselineKind === 'sop' && (
              <span className="page-tab-dirty-dot" title="有未保存更改" />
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
        <div className="page-container" style={{ maxWidth: tab === 'baselines' ? 1240 : 920 }}>
          {tab === 'baselines' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <div className="platform-baseline-bar">
                <div className="seg-tabs" role="tablist" aria-label="团队基线类别">
                  {[
                    { key: 'sop' as PlatformBaselineKind, label: '默认阶段 SOP', Icon: GitBranch },
                    { key: 'harness' as PlatformBaselineKind, label: '规范与技能', Icon: ScrollText },
                    { key: 'agents' as PlatformBaselineKind, label: '共享 Agents', Icon: Bot },
                    { key: 'knowledge' as PlatformBaselineKind, label: '团队知识', Icon: BookOpen },
                  ].map(({ key, label, Icon }) => (
                    <button
                      key={key}
                      type="button"
                      role="tab"
                      aria-selected={baselineKind === key}
                      className={`seg-tab ${baselineKind === key ? 'active' : ''}`}
                      onClick={() => setBaselineKind(key)}
                    >
                      <Icon size={13} />
                      <span>{label}</span>
                    </button>
                  ))}
                </div>
                <span className="muted-3" style={{ fontSize: 12 }}>
                  此处维护的资产对全团队所有项目作为默认基线生效，项目内仅只读继承或私有覆写
                </span>
              </div>

              {baselinesError ? (
                <div className="step-inline-notice danger" style={{ margin: 0 }}>
                  <AlertCircle size={14} />
                  <span>加载团队基线失败：{baselinesError}</span>
                  <button type="button" className="link-btn" onClick={() => void loadBaselines(true)}>
                    重试
                  </button>
                </div>
              ) : baselinesLoading && baselineStageSops === null ? (
                <div className="surface-card muted-3" style={{ fontSize: 13 }}>
                  正在加载团队研发基线…
                </div>
              ) : (
                <>
                  {baselineKind === 'sop' && (
                    <WorkflowsView
                      project={null}
                      flows={[]}
                      stageSops={baselineStageSops ?? []}
                      agents={baselineAgents ?? teamAgentsFallback}
                      globalAliases={globalAliases}
                      runtimeProviders={runtimeProviders}
                      scopeMode="platform"
                      embedded
                      focusStageKey={focusedStageKey}
                      onClearFocus={() => setFocusedStageKey(null)}
                      onRefresh={refreshBaselinesAndParent}
                      onDirtyChange={setSopBaselineDirty}
                      onOpenAgents={() => setBaselineKind('agents')}
                      onOpenPersonalAliases={onOpenPersonalAliases}
                      onNotify={onNotify}
                    />
                  )}
                  {baselineKind === 'harness' && (
                    <HarnessView
                      project={null}
                      assets={baselineAssets ?? []}
                      bindings={baselineBindings ?? []}
                      initialAssetId={focusedAssetId}
                      scopeMode="platform"
                      embedded
                      onRefresh={refreshBaselinesAndParent}
                      onNotify={onNotify}
                    />
                  )}
                  {baselineKind === 'agents' && (
                    <AgentsView
                      project={null}
                      agents={baselineAgents ?? teamAgentsFallback}
                      workflows={[]}
                      globalAliases={globalAliases}
                      runtimeProviders={runtimeProviders}
                      scopeMode="platform"
                      embedded
                      onRefresh={refreshBaselinesAndParent}
                      onOpenWorkflow={(_, sk) => {
                        if (sk) setFocusedStageKey(sk)
                        setBaselineKind('sop')
                      }}
                      onOpenPersonalAliases={onOpenPersonalAliases}
                      onNotify={onNotify}
                    />
                  )}
                  {baselineKind === 'knowledge' && (
                    <KnowledgeView
                      project={null}
                      projects={projects}
                      items={baselineKnowledge ?? []}
                      initialSelectedId={focusedKnowledgeId}
                      scopeMode="platform"
                      embedded
                      onRefresh={refreshBaselinesAndParent}
                      onOpenTask={() => {}}
                      onOpenChat={() => {}}
                      onOpenHarness={(assetId) => {
                        setFocusedAssetId(assetId)
                        setBaselineKind('harness')
                      }}
                      onNotify={onNotify}
                    />
                  )}
                </>
              )}
            </div>
          )}

          {tab === 'members' && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              {currentUser.role !== 'admin' && (
                <div className="platform-readonly-banner">
                  <span>当前为普通团队成员视角，仅平台管理员可新增成员、重设密码或调整管理员权限。</span>
                </div>
              )}
              <MembersPanel users={users} currentUser={currentUser} onUserSaved={onUserSaved} onNotify={onNotify} />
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
