import { useMemo, useState } from 'react'
import { ArrowUpRight, Bot, Check, Pencil, Plus, Trash2, X } from 'lucide-react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  Project,
  ProjectStageSOPItem,
  RuntimeProvidersResponse,
  StageKey,
  WorkflowTemplate,
} from '../types'
import { MODEL_ALIAS_PRESETS, resolveAgentEffectiveSpec } from '../utils'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

interface Props {
  project: Project | null
  agents: Agent[]
  workflows: WorkflowTemplate[]
  stageSops?: ProjectStageSOPItem[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  scopeMode?: 'project' | 'platform'
  embedded?: boolean
  onOpenPlatformBaseline?: () => void
  onRefresh: () => Promise<void>
  onOpenWorkflow: (workflowId: string, stageKey?: StageKey, sopKey?: string) => void
  onOpenPersonalAliases: () => void
  onNotify: (msg: string, isErr?: boolean) => void
}

function avatarTone(name: string) {
  let hash = 0
  for (let i = 0; i < name.length; i++) hash = (hash * 31 + name.charCodeAt(i)) >>> 0
  return hash % 5
}

interface AgentDraft {
  id?: string
  builtIn?: boolean
  name: string
  role: string
  scope: 'project' | 'global'
  modelAlias: string
  legacyProvider?: string
  legacyModel?: string
  legacyThinkingLevel?: string
  systemPrompt: string
  sandboxMode: 'read-only' | 'workspace-write'
  allowPlatformTools: boolean
}

const EMPTY_DRAFT: AgentDraft = {
  name: '',
  role: '',
  scope: 'project',
  modelAlias: 'strong',
  systemPrompt: '',
  sandboxMode: 'read-only',
  allowPlatformTools: false,
}

export function AgentsView({
  project,
  agents,
  workflows,
  stageSops = [],
  globalAliases,
  runtimeProviders,
  scopeMode = 'project',
  embedded = false,
  onOpenPlatformBaseline,
  onRefresh,
  onOpenWorkflow,
  onOpenPersonalAliases,
  onNotify,
}: Props) {
  const isPlatformMode = scopeMode === 'platform'
  const [scope, setScope] = useState<'effective' | 'project' | 'team'>(() =>
    scopeMode === 'platform' ? 'team' : 'effective',
  )
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [draft, setDraft] = useState<AgentDraft>(EMPTY_DRAFT)
  const [customAliasMode, setCustomAliasMode] = useState(false)
  const [customAliasInput, setCustomAliasInput] = useState('')
  const [saving, setSaving] = useState(false)
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  const projectAgents = useMemo(() => agents.filter((a) => Boolean(a.projectId)), [agents])
  const globalAgents = useMemo(() => agents.filter((a) => !a.projectId), [agents])
  const isReadOnlyTeam = !isPlatformMode && Boolean(draft.id && draft.scope === 'global')

  const allProbedProviders = runtimeProviders?.providers ?? []
  const installedProviderSet = useMemo(
    () => new Set(allProbedProviders.filter((p) => p.available).map((p) => p.provider)),
    [allProbedProviders],
  )

  const knownAliasNames = useMemo(() => {
    const ordered: string[] = []
    const seen = new Set<string>()
    const add = (name: string) => {
      const k = name.trim()
      if (!k || seen.has(k)) return
      seen.add(k)
      ordered.push(k)
    }
    for (const p of MODEL_ALIAS_PRESETS) add(p.value)
    for (const k of Object.keys(globalAliases?.aliases ?? {})) add(k)
    for (const k of Object.keys(project?.modelAliases ?? {})) add(k)
    for (const a of agents) {
      if (a.modelAlias?.trim()) add(a.modelAlias)
    }
    if (draft.modelAlias.trim()) add(draft.modelAlias)
    return ordered
  }, [globalAliases, project?.modelAliases, agents, draft.modelAlias])

  const aliasOptions = useMemo<PopoverOption[]>(() => {
    const presetMap = new Map(MODEL_ALIAS_PRESETS.map((p) => [p.value, p]))
    return knownAliasNames.map((aliasKey) => {
      const preset = presetMap.get(aliasKey)
      const eff = resolveAgentEffectiveSpec(
        { modelAlias: aliasKey },
        project,
        globalAliases,
        allProbedProviders,
        installedProviderSet,
      )
      return {
        value: aliasKey,
        label: preset ? preset.label : aliasKey,
        meta: eff.spec ? eff.specLabel : '待配置模型',
        description: preset?.description || eff.sourceLabel,
        dot: eff.ready ? 'ok' : 'warn',
      }
    })
  }, [knownAliasNames, project, globalAliases, allProbedProviders, installedProviderSet])

  const draftResolution = useMemo(
    () =>
      resolveAgentEffectiveSpec(
        {
          modelAlias: draft.modelAlias,
          provider: draft.legacyProvider,
          model: draft.legacyModel,
          thinkingLevel: draft.legacyThinkingLevel,
        },
        project,
        globalAliases,
        allProbedProviders,
        installedProviderSet,
      ),
    [
      draft.modelAlias,
      draft.legacyProvider,
      draft.legacyModel,
      draft.legacyThinkingLevel,
      project,
      globalAliases,
      allProbedProviders,
      installedProviderSet,
    ],
  )

  const referencingStageSops = useMemo(() => {
    if (!draft.id) return []
    const refs: { stageKey: StageKey; stageName: string; sopKey: string; sopName: string }[] = []
    for (const item of stageSops) {
      const list = item.templates?.length ? item.templates : [item.sop]
      for (const tpl of list) {
        if (tpl.steps?.some((st) => st.agentId === draft.id)) {
          refs.push({
            stageKey: item.stageKey,
            stageName: item.stageName,
            sopKey: tpl.sopKey || 'default',
            sopName: tpl.name,
          })
        }
      }
    }
    return refs
  }, [draft.id, stageSops])

  const referencingWorkflows = useMemo(() => {
    if (!draft.id) return []
    return workflows.filter((w) => w.nodes.some((n) => n.agentId === draft.id))
  }, [draft.id, workflows])

  function openNew() {
    setDraft({
      ...EMPTY_DRAFT,
      scope: isPlatformMode ? 'global' : 'project',
      modelAlias: globalAliases?.defaultAlias || 'strong',
    })
    setCustomAliasMode(false)
    setCustomAliasInput('')
    setDrawerOpen(true)
  }

  function openEdit(ag: Agent) {
    setDraft({
      id: ag.id,
      builtIn: ag.builtIn,
      name: ag.name,
      role: ag.role || '',
      scope: ag.projectId ? 'project' : 'global',
      modelAlias: (ag.modelAlias || '').trim(),
      legacyProvider: ag.provider,
      legacyModel: ag.model,
      legacyThinkingLevel: ag.thinkingLevel,
      systemPrompt: ag.systemPrompt || '',
      sandboxMode: ag.sandboxMode === 'workspace-write' ? 'workspace-write' : 'read-only',
      allowPlatformTools: ag.allowPlatformTools,
    })
    setCustomAliasMode(false)
    setCustomAliasInput('')
    setDrawerOpen(true)
  }

  async function handleSave() {
    if (!draft.name.trim()) {
      onNotify('请填写 Agent 名称', true)
      return
    }
    if (!draft.modelAlias.trim()) {
      onNotify('请选择或填写模型别名（如 fast 或 reviewer）', true)
      return
    }
    setSaving(true)
    try {
      const payload: Partial<Agent> = {
        name: draft.name.trim(),
        role: draft.role.trim(),
        projectId: draft.scope === 'project' && project ? project.id : '',
        modelAlias: draft.modelAlias.trim(),
        systemPrompt: draft.systemPrompt,
        sandboxMode: draft.sandboxMode,
        allowPlatformTools: draft.allowPlatformTools,
      }
      if (draft.id) {
        await api.updateAgent(draft.id, payload)
        onNotify(`已更新 Agent「${draft.name.trim()}」`)
      } else {
        await api.createAgent(payload)
        onNotify(`已创建 Agent「${draft.name.trim()}」`)
      }
      setDrawerOpen(false)
      await onRefresh()
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSaving(false)
    }
  }

  async function handleDelete(id: string) {
    try {
      await api.deleteAgent(id)
      setConfirmDeleteId(null)
      onNotify('已删除 Agent')
      await onRefresh()
    } catch (err) {
      onNotify(String(err), true)
    }
  }

  function renderRows(list: Agent[]) {
    return (
      <div className="list-table">
        {list.map((ag) => {
          const toneIdx = avatarTone(ag.name)
          const isConfirmDel = confirmDeleteId === ag.id
          const eff = resolveAgentEffectiveSpec(
            ag,
            project,
            globalAliases,
            allProbedProviders,
            installedProviderSet,
          )
          return (
            <div key={ag.id} className="list-row agent-list-row" onClick={() => openEdit(ag)}>
              <div className={`agent-avatar tone-${toneIdx}`}>
                {ag.name.slice(0, 1).toUpperCase()}
              </div>
              <div className="list-row-main">
                <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                  <span className="list-row-title">{ag.name}</span>
                  {ag.builtIn && <span className="tag">内置</span>}
                </div>
                {ag.role && <div className="list-row-sub">{ag.role}</div>}
              </div>
              <div className="list-row-meta agent-row-meta">
                <div className="agent-col-slot">
                  {eff.alias ? (
                    <span className="tag accent mono" title={eff.alias}>模型 {eff.alias}</span>
                  ) : (
                    <span className="tag warn">未设别名</span>
                  )}
                </div>
                <div className="agent-col-mapping mono muted-3" title={`${eff.specLabel} · ${eff.sourceLabel}`}>
                  {eff.alias && <span className={`status-dot ${eff.ready ? 'ok' : 'warn'}`} />}
                  <span>{eff.alias ? '本机 → ' : ''}{eff.specLabel}</span>
                </div>
                <div className="agent-col-access">
                  {ag.allowPlatformTools ? (
                    <span className="tag accent">平台编排</span>
                  ) : ag.sandboxMode === 'workspace-write' ? (
                    <span className="tag ok">Worktree 可写</span>
                  ) : (
                    <span className="tag">仓库只读</span>
                  )}
                </div>
              </div>
              <div
                className={`list-row-actions ${isConfirmDel ? 'visible' : ''}`}
                onClick={(e) => e.stopPropagation()}
              >
                {isConfirmDel ? (
                  <>
                    <button
                      type="button"
                      className="btn danger xs"
                      onClick={() => void handleDelete(ag.id)}
                    >
                      确认删除
                    </button>
                    <button
                      type="button"
                      className="icon-btn"
                      onClick={() => setConfirmDeleteId(null)}
                    >
                      <X size={13} />
                    </button>
                  </>
                ) : (
                  <>
                    <button
                      type="button"
                      className="icon-btn"
                      title={!isPlatformMode && !ag.projectId ? '查看详情' : '编辑'}
                      onClick={() => openEdit(ag)}
                    >
                      <Pencil size={13} />
                    </button>
                    {!ag.builtIn && (isPlatformMode || Boolean(ag.projectId)) && (
                      <button
                        type="button"
                        className="icon-btn danger"
                        title="删除"
                        onClick={() => setConfirmDeleteId(ag.id)}
                      >
                        <Trash2 size={13} />
                      </button>
                    )}
                  </>
                )}
              </div>
            </div>
          )
        })}
      </div>
    )
  }

  const activeScope = isPlatformMode ? 'team' : scope

  const bodyContent = (
    <>
      {activeScope !== 'team' && projectAgents.length > 0 && (
        <section className="list-group">
          <div className="list-group-head">
            <span>{project?.name || '当前项目'} 专属 Agent</span>
            <span className="tabular-nums">{projectAgents.length}</span>
          </div>
          {renderRows(projectAgents)}
        </section>
      )}

      {activeScope === 'project' && projectAgents.length === 0 && (
        <div className="empty-state">
          <Bot size={26} />
          <h3>本项目暂无专属 Agent</h3>
          <p>当前项目正在使用继承自平台的团队 Agent；需要项目定制角色时点击右上角「新建 Agent」。</p>
        </div>
      )}

      {activeScope !== 'project' && (
        <section className="list-group">
          <div className="list-group-head">
            <span>{isPlatformMode ? '平台共享 Agent' : '继承自平台（只读）'}</span>
            <span className="tabular-nums">{globalAgents.length}</span>
          </div>
          {globalAgents.length === 0 ? (
            <div className="empty-state">
              <Bot size={26} />
              <h3>暂无团队共享 Agent 角色</h3>
              <p>
                {isPlatformMode
                  ? '点击右上角新建，创建面向全团队共享复用的专职 Agent。'
                  : '平台暂未配置团队共享 Agent，可前往「平台设置 → 团队基线」添加。'}
              </p>
            </div>
          ) : (
            renderRows(globalAgents)
          )}
        </section>
      )}
    </>
  )

  const drawerNode = drawerOpen && (
    <div className="backdrop" onClick={() => setDrawerOpen(false)}>
      <div className="drawer" style={{ width: 'min(480px, 100vw)' }} onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <h2>{draft.id ? `${isReadOnlyTeam ? '查看' : '编辑'} Agent · ${draft.name}` : '新建 Agent 角色'}</h2>
          <button type="button" className="icon-btn" onClick={() => setDrawerOpen(false)}>
            <X size={15} />
          </button>
        </div>

        <div className="drawer-body">
          {isReadOnlyTeam && (
            <div className="platform-readonly-banner">
              <span>此 Agent 继承自平台团队基线，项目视角仅支持只读查看。</span>
              {onOpenPlatformBaseline && (
                <button
                  type="button"
                  className="link-btn"
                  onClick={() => {
                    setDrawerOpen(false)
                    onOpenPlatformBaseline()
                  }}
                >
                  <span>前往平台设置维护</span>
                  <ArrowUpRight size={12} />
                </button>
              )}
            </div>
          )}

          <div className="field-group">
            <label className="field-label">角色名称</label>
            <input
              className="input"
              readOnly={isReadOnlyTeam}
              value={draft.name}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              placeholder="例如：ReportHub Java 接口架构师"
            />
          </div>

          <div className="field-group">
            <label className="field-label">职责说明</label>
            <input
              className="input"
              readOnly={isReadOnlyTeam}
              value={draft.role}
              onChange={(e) => setDraft({ ...draft, role: e.target.value })}
              placeholder="一句话说明这个 Agent 擅长处理什么任务"
            />
          </div>

          <div className="field-group">
            <label className="field-label">作用范围</label>
            <div className="harness-section-card" style={{ padding: '8px 12px', marginBottom: 0 }}>
              <div style={{ fontSize: 13, fontWeight: 500 }}>
                {draft.scope === 'global' || isPlatformMode
                  ? '平台团队基线（跨项目共享）'
                  : `本项目专属（${project?.name || '当前项目'}）`}
              </div>
              <div className="list-row-sub" style={{ marginTop: 2 }}>
                {draft.scope === 'global' || isPlatformMode
                  ? '所有研发项目与阶段 SOP 均可直接引用'
                  : `仅在 ${project?.name || '当前项目'} 中可见与复用`}
              </div>
            </div>
          </div>

          <div className="field-group">
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 6 }}>
              <label className="field-label" style={{ margin: 0 }}>模型别名</label>
              {!isReadOnlyTeam && (
                <button
                  type="button"
                  className="link-btn"
                  style={{ fontSize: 12 }}
                  onClick={() => {
                    if (!customAliasMode) {
                      setCustomAliasInput(draft.modelAlias)
                    }
                    setCustomAliasMode((v) => !v)
                  }}
                >
                  {customAliasMode ? '返回列表选择' : '自定义模型别名'}
                </button>
              )}
            </div>

            {!customAliasMode || isReadOnlyTeam ? (
              <PopoverSelect
                value={draft.modelAlias}
                disabled={isReadOnlyTeam}
                options={aliasOptions}
                placeholder="选择模型别名（如 fast 或 reviewer）"
                searchable={aliasOptions.length > 6}
                fullWidth
                onChange={(val) => setDraft({ ...draft, modelAlias: val })}
              />
            ) : (
              <div style={{ display: 'flex', gap: 6 }}>
                <input
                  className="input mono"
                  value={customAliasInput}
                  onChange={(e) => setCustomAliasInput(e.target.value)}
                  placeholder="例如：architect / java-expert / deep-reviewer"
                />
                <button
                  type="button"
                  className="btn primary sm"
                  onClick={() => {
                    const next = customAliasInput.trim()
                    if (next) {
                      setDraft({ ...draft, modelAlias: next })
                    }
                    setCustomAliasMode(false)
                  }}
                >
                  确认
                </button>
              </div>
            )}

            <div
              className="surface-card"
              style={{
                marginTop: 10,
                padding: '10px 12px',
                display: 'flex',
                flexDirection: 'column',
                gap: 6,
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <span style={{ fontSize: 12, fontWeight: 500 }}>我当前的本地解析</span>
                <span className={`tag ${draftResolution.ready ? 'ok' : 'warn'}`}>
                  {draftResolution.statusLabel}
                </span>
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                <span className={`status-dot ${draftResolution.ready ? 'ok' : 'warn'}`} />
                <span className="mono">{draftResolution.specLabel}</span>
              </div>
              <div className="muted-3" style={{ fontSize: 11.5, lineHeight: 1.5 }}>
                {draftResolution.sourceLabel}
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginTop: 2 }}>
                <button
                  type="button"
                  className="link-btn"
                  style={{ fontSize: 12 }}
                  onClick={() => {
                    setDrawerOpen(false)
                    onOpenPersonalAliases()
                  }}
                >
                  <span>配置我的模型映射</span>
                  <ArrowUpRight size={11} />
                </button>
              </div>
            </div>
          </div>

          <div className="field-group">
            <label className="field-label">仓库执行权限</label>
            <div className="radio-cards">
              <button
                type="button"
                disabled={isReadOnlyTeam}
                className={`radio-card ${draft.sandboxMode === 'read-only' ? 'active' : ''}`}
                onClick={() => setDraft({ ...draft, sandboxMode: 'read-only' })}
              >
                <div className="radio-card-title">仓库只读</div>
                <div className="radio-card-desc">适合澄清、方案设计、代码审查与 Copilot</div>
              </button>
              <button
                type="button"
                disabled={isReadOnlyTeam}
                className={`radio-card ${draft.sandboxMode === 'workspace-write' ? 'active' : ''}`}
                onClick={() => setDraft({ ...draft, sandboxMode: 'workspace-write' })}
              >
                <div className="radio-card-title">隔离 Worktree 可写</div>
                <div className="radio-card-desc">适合 SOP 编码与单测实施节点</div>
              </button>
            </div>
          </div>

          <div className="field-group">
            <label style={{ display: 'flex', alignItems: 'center', gap: 8, cursor: isReadOnlyTeam ? 'default' : 'pointer', fontSize: 13 }}>
              <input
                type="checkbox"
                disabled={isReadOnlyTeam}
                checked={draft.allowPlatformTools}
                onChange={(e) => setDraft({ ...draft, allowPlatformTools: e.target.checked })}
              />
              <span>允许在对话中调用 AgentPlatform 平台编排工具（创建 SOP / Agent / 需求与推进 Run）</span>
            </label>
          </div>

          <div className="field-group">
            <label className="field-label">系统提示词（System Prompt）</label>
            <textarea
              className="textarea mono"
              rows={8}
              readOnly={isReadOnlyTeam}
              value={draft.systemPrompt}
              onChange={(e) => setDraft({ ...draft, systemPrompt: e.target.value })}
              placeholder="定义该角色的思维框架、规范与技能按需调用要求及输出格式约束…"
            />
          </div>

          {!isPlatformMode && referencingStageSops.length > 0 && (
            <div className="field-group">
              <label className="field-label">引用此 Agent 的阶段 SOP</label>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                {referencingStageSops.map((ref) => (
                  <button
                    key={`${ref.stageKey}-${ref.sopKey}`}
                    type="button"
                    className="btn secondary xs"
                    onClick={() => {
                      setDrawerOpen(false)
                      onOpenWorkflow('', ref.stageKey, ref.sopKey)
                    }}
                  >
                    {ref.stageName} · {ref.sopName}
                  </button>
                ))}
              </div>
            </div>
          )}

          {!isPlatformMode && referencingWorkflows.length > 0 && (
            <div className="field-group">
              <label className="field-label">引用此 Agent 的完整交付流程</label>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                {referencingWorkflows.map((wf) => (
                  <button
                    key={wf.id}
                    type="button"
                    className="btn secondary xs"
                    onClick={() => {
                      setDrawerOpen(false)
                      onOpenWorkflow(wf.id)
                    }}
                  >
                    {wf.name}
                  </button>
                ))}
              </div>
            </div>
          )}
        </div>

        <div className="drawer-foot">
          {isReadOnlyTeam ? (
            <button type="button" className="btn secondary" onClick={() => setDrawerOpen(false)}>
              关闭
            </button>
          ) : (
            <>
              <button type="button" className="btn ghost" onClick={() => setDrawerOpen(false)}>
                取消
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={saving}
                onClick={() => void handleSave()}
              >
                <Check size={14} />
                <span>{saving ? '保存中…' : '保存 Agent'}</span>
              </button>
            </>
          )}
        </div>
      </div>
    </div>
  )

  if (embedded) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <div className="platform-baseline-toolbar">
          <div>
            <div className="section-heading" style={{ marginBottom: 2 }}>
              平台共享 Agents
            </div>
            <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
              团队共享的专职 Agent 角色与模型别名绑定，所有项目的阶段 SOP 均可直接引用。
            </p>
          </div>
          <button type="button" className="btn primary" onClick={openNew}>
            <Plus size={14} />
            <span>新建共享 Agent</span>
          </button>
        </div>
        {bodyContent}
        {drawerNode}
      </div>
    )
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>Agents</h1>
          <span className="page-header-sub">
            {project ? `${project.name} · ` : ''}管理本项目专属 Agent（继承平台共享 Agent 只读可见，项目可覆写模型映射）
          </span>
        </div>
        <div className="page-header-actions">
          <button type="button" className="btn primary" onClick={openNew}>
            <Plus size={14} />
            <span>新建 Agent</span>
          </button>
        </div>
      </header>

      <div className="page-tabs-bar">
        <div className="underline-tabs" role="tablist" aria-label="Agent 作用域筛选">
          <button
            type="button"
            role="tab"
            aria-selected={scope === 'effective'}
            className={`underline-tab ${scope === 'effective' ? 'active' : ''}`}
            onClick={() => setScope('effective')}
          >
            <span>生效全集</span>
            <span className="seg-tab-count tabular-nums">{agents.length}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={scope === 'project'}
            disabled={!project}
            className={`underline-tab ${scope === 'project' ? 'active' : ''}`}
            onClick={() => setScope('project')}
          >
            <span>本项目</span>
            <span className="seg-tab-count tabular-nums">{projectAgents.length}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={scope === 'team'}
            className={`underline-tab ${scope === 'team' ? 'active' : ''}`}
            onClick={() => setScope('team')}
          >
            <span>继承自平台</span>
            <span className="seg-tab-count tabular-nums">{globalAgents.length}</span>
          </button>
        </div>
      </div>

      <div className="page-body">
        <div className="page-container">{bodyContent}</div>
      </div>

      {drawerNode}
    </div>
  )
}
