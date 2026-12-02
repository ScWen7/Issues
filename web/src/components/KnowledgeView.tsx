import { useEffect, useState } from 'react'
import { ArrowUpRight, BookOpen, MoreHorizontal, Plus, Search, X } from 'lucide-react'
import { api } from '../api'
import type {
  KnowledgeAccessLog,
  KnowledgeHealthSummary,
  KnowledgeItem,
  KnowledgeKind,
  KnowledgeStatus,
  Project,
} from '../types'
import { formatRelativeTime } from '../utils'
import { PopoverSelect } from './PopoverSelect'

interface Props {
  project: Project | null
  projects: Project[]
  items: KnowledgeItem[]
  initialTab?: 'catalog' | 'pending'
  initialSelectedId?: string | null
  scopeMode?: 'project' | 'platform'
  embedded?: boolean
  onOpenPlatformBaseline?: (itemId?: string) => void
  onRefresh: () => Promise<void> | void
  onOpenTask: (taskId: string) => void
  onOpenChat: (sessionId: string) => void
  onOpenHarness: (assetId: string) => void
  onNotify: (message: string, isError?: boolean) => void
}

const kinds = [
  { value: 'product', label: '产品知识' },
  { value: 'solution', label: '解决方案' },
  { value: 'technical', label: '技术相关' },
  { value: 'convention', label: '工程约定' },
  { value: 'pitfall', label: '踩坑经验' },
  { value: 'reference', label: '参考资料' },
]
const statuses: Record<string, string> = {
  active: '生效中',
  candidate: '待采纳',
  needs_review: '待复核',
  deprecated: '已停用',
  rejected: '已拒绝',
}
const sources: Record<string, string> = {
  human: '人工创建',
  seed: '初始知识',
  task_feedback: '任务反馈',
  distill: '交付蒸馏',
  copilot: '对话助手',
}
const actors: Record<string, string> = {
  workflow: '工作流 MCP',
  workflow_gate: '工作流 Gate',
  copilot: '对话助手',
}
const reasons: Record<string, string> = {
  outdated: '内容过期',
  conflict: '内容冲突',
  irrelevant: '内容不相关',
  expired: '已过期',
}
const matchedLabels: Record<string, string> = { title: '标题', content: '正文', tags: '标签' }
const newForm = (projectId = '') => ({
  projectId,
  kind: 'technical' as KnowledgeKind,
  title: '',
  content: '',
  tags: '',
  evidenceAnchor: '',
  ttlDays: 90,
})
type Form = ReturnType<typeof newForm>

export function KnowledgeView({
  project,
  projects,
  items,
  initialSelectedId,
  initialTab = 'catalog',
  scopeMode = 'project',
  embedded = false,
  onOpenPlatformBaseline,
  onRefresh,
  onOpenHarness,
  onOpenTask,
  onOpenChat,
  onNotify,
}: Props) {
  const isPlatformMode = scopeMode === 'platform'
  const [tab, setTab] = useState<'catalog' | 'pending' | 'activity'>(initialTab)
  const [scope, setScope] = useState<'effective' | 'project' | 'team'>(() =>
    scopeMode === 'platform' ? 'team' : 'effective',
  )
  const [kind, setKind] = useState<KnowledgeKind | ''>('')
  const [status, setStatus] = useState<KnowledgeStatus | ''>('active')
  const [query, setQuery] = useState('')
  const [rows, setRows] = useState<KnowledgeItem[]>([])
  const [matches, setMatches] = useState<Record<string, string[]>>({})
  const [health, setHealth] = useState<KnowledgeHealthSummary | null>(null)
  const [logs, setLogs] = useState<KnowledgeAccessLog[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [selected, setSelected] = useState<KnowledgeItem | null>(null)
  const [editing, setEditing] = useState(false)
  const [form, setForm] = useState<Form>(newForm())
  const [more, setMore] = useState(false)
  const [busy, setBusy] = useState(false)
  const [promotion, setPromotion] = useState<{
    projectId: string
    name: string
    content: string
    deprecateSource: boolean
  } | null>(null)
  const [revision, setRevision] = useState(0)
  const readOnlyTeam = !isPlatformMode && Boolean(selected && !selected.projectId)
  const hasUnsavedChanges =
    !readOnlyTeam &&
    selected &&
    (form.projectId !== selected.projectId ||
      form.kind !== selected.kind ||
      form.title !== selected.title ||
      form.content !== selected.content ||
      form.tags !== (selected.tags || []).join(', ') ||
      form.evidenceAnchor !== selected.evidenceAnchor ||
      form.ttlDays !== selected.ttlDays)
  const pending = items.filter((item) => {
    const actionable = item.status === 'candidate' || item.status === 'needs_review'
    if (!actionable) return false
    return isPlatformMode ? !item.projectId : Boolean(project && item.projectId === project.id)
  })
  const teamPendingCount = isPlatformMode
    ? 0
    : items.filter((item) => !item.projectId && (item.status === 'candidate' || item.status === 'needs_review')).length

  function openItem(item: KnowledgeItem) {
    setSelected(item)
    setForm({
      projectId: item.projectId,
      kind: item.kind,
      title: item.title,
      content: item.content,
      tags: (item.tags || []).join(', '),
      evidenceAnchor: item.evidenceAnchor,
      ttlDays: item.ttlDays,
    })
    setMore(false)
    setEditing(true)
  }

  useEffect(() => {
    if (!project && scope === 'project') setScope('effective')
  }, [project, scope])

  useEffect(() => {
    if (!initialSelectedId) return
    let cancelled = false
    api
      .getKnowledge(initialSelectedId)
      .then((item) => {
        if (!cancelled) openItem(item)
      })
      .catch((e) => {
        if (!cancelled) onNotify(String(e), true)
      })
    return () => {
      cancelled = true
    }
  }, [initialSelectedId])

  useEffect(() => {
    let cancelled = false
    const timer = window.setTimeout(
      async () => {
        setLoading(true)
        setError('')
        try {
          const activeScope = isPlatformMode ? 'team' : scope
          const activeProjectId = isPlatformMode ? undefined : project?.id
          if (tab === 'catalog') {
            const params = {
              projectId: activeProjectId,
              scope: activeScope,
              kind: kind || undefined,
              status: status || undefined,
              q: query.trim() || undefined,
            }
            if (!isPlatformMode && query.trim() && status === 'active' && activeScope === 'effective') {
              const result = await api.searchKnowledge({
                projectId: activeProjectId,
                q: query.trim(),
                kind: kind || undefined,
                limit: 100,
              })
              const byId = new Map(items.map((item) => [item.id, item]))
              if (!cancelled) {
                setRows(
                  result.items.flatMap((item) => (byId.has(item.id) ? [byId.get(item.id)!] : [])),
                )
                setMatches(
                  Object.fromEntries(result.items.map((item) => [item.id, item.matchedFields])),
                )
              }
            } else {
              const result = await api.listKnowledge(params)
              if (!cancelled) {
                setRows(result.items)
                setMatches({})
              }
            }
          } else if (tab === 'activity') {
            const [summary, access] = await Promise.all([
              api.getKnowledgeHealth({ projectId: activeProjectId, days: 30 }),
              api.listKnowledgeAccessLogs({ projectId: activeProjectId, limit: 100 }),
            ])
            if (!cancelled) {
              setHealth(summary)
              setLogs(access.logs)
              // Health evaluation moves expired items to review in PostgreSQL.
              if (summary.actionable.needsReview.some((entry) =>
                items.some((item) => item.id === entry.id && item.status === 'active'),
              )) await onRefresh()
            }
          }
        } catch (e) {
          if (!cancelled) setError(e instanceof Error ? e.message : String(e))
        } finally {
          if (!cancelled) setLoading(false)
        }
      },
      query ? 250 : 0,
    )
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [tab, scope, kind, status, query, project?.id, isPlatformMode, items, revision])

  useEffect(() => {
    if (!editing) return
    const handleKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || busy) return
      if (promotion) setPromotion(null)
      else if (more) setMore(false)
      else setEditing(false)
    }
    document.addEventListener('keydown', handleKey)
    return () => document.removeEventListener('keydown', handleKey)
  }, [editing, busy, promotion, more])

  async function perform(action: () => Promise<unknown>, message: string, close = false) {
    setBusy(true)
    try {
      await action()
      if (close) {
        setEditing(false)
        setMore(false)
      }
      onNotify(message)
      setRevision((value) => value + 1)
      await onRefresh()
    } catch (e) {
      onNotify(e instanceof Error ? e.message : String(e), true)
    } finally {
      setBusy(false)
    }
  }

  function save() {
    if (readOnlyTeam) return
    if (!form.title.trim() || !form.content.trim()) {
      onNotify('请填写标题和正文', true)
      return
    }
    const patch = {
      ...form,
      projectId: isPlatformMode ? '' : selected ? selected.projectId : project?.id || '',
      title: form.title.trim(),
      tags: form.tags
        .split(/[,，]/)
        .map((tag) => tag.trim())
        .filter(Boolean),
    }
    void perform(
      () => {
        if (!selected) return api.createKnowledge(patch)
        if (selected.status === 'candidate') return api.adoptKnowledge(selected.id, patch)
        if (selected.status === 'needs_review') return api.confirmKnowledge(selected.id, patch)
        return api.updateKnowledge(selected.id, patch)
      },
      selected ? '知识已保存' : '知识已创建',
      true,
    )
  }

  function row(item: KnowledgeItem, processing = false) {
    const abnormal = ['needs_review', 'deprecated', 'rejected'].includes(item.status)
    const scopeName = item.projectId
      ? projects.find((p) => p.id === item.projectId)?.name || '项目知识'
      : isPlatformMode
        ? '平台团队基线'
        : '继承自平台（只读）'
    return (
      <div
        key={item.id}
        className="list-row knowledge-row"
        role="button"
        tabIndex={0}
        onClick={() => openItem(item)}
        onKeyDown={(event) => {
          if (
            event.target === event.currentTarget &&
            (event.key === 'Enter' || event.key === ' ')
          ) {
            event.preventDefault()
            openItem(item)
          }
        }}
      >
        <span
          className={`status-dot ${item.status === 'active' ? 'ok' : ['candidate', 'needs_review'].includes(item.status) ? 'warn' : ''}`}
        />
        <div className="list-row-main">
          <div className="knowledge-heading">
            <span className="list-row-title">{item.title}</span>
            {abnormal && <span className="tag">{statuses[item.status]}</span>}
          </div>
          <div className="knowledge-meta">
            {[
              kinds.find((k) => k.value === item.kind)?.label || item.kind,
              scopeName,
              `v${item.version}`,
              sources[item.sourceType] || item.sourceType,
              !processing && matches[item.id]?.length
                ? `命中：${matches[item.id].map((field) => matchedLabels[field] || field).join('、')}`
                : '',
            ]
              .filter(Boolean)
              .join(' · ')}
          </div>
          <div className="knowledge-content">{item.content.slice(0, 240)}</div>
          <div className="knowledge-meta">
            {[
              item.evidenceAnchor && `证据锚点：${item.evidenceAnchor}`,
              item.expiresAt
                ? `有效期至 ${new Date(item.expiresAt).toLocaleDateString()}`
                : `TTL ${item.ttlDays} 天`,
              item.promotedRuleAssetId && '已提升规范',
              processing &&
                item.flagReason &&
                `标记原因：${reasons[item.flagReason] || item.flagReason}`,
            ]
              .filter(Boolean)
              .join(' · ')}
          </div>
        </div>
        {processing && (
          <div className="knowledge-actions" onClick={(event) => event.stopPropagation()}>
            <button
              className="btn secondary sm"
              disabled={busy}
              onClick={() =>
                void perform(
                  () =>
                    item.status === 'candidate'
                      ? api.adoptKnowledge(item.id)
                      : api.confirmKnowledge(item.id),
                  item.status === 'candidate' ? '已采纳' : '已确认生效',
                )
              }
            >
              {item.status === 'candidate' ? '采纳' : '确认生效'}
            </button>
            <button
              className="btn ghost sm"
              disabled={busy}
              onClick={() =>
                void perform(
                  () =>
                    item.status === 'candidate'
                      ? api.rejectKnowledge(item.id)
                      : api.deprecateKnowledge(item.id),
                  item.status === 'candidate' ? '已拒绝' : '已停用',
                )
              }
            >
              {item.status === 'candidate' ? '拒绝' : '停用'}
            </button>
          </div>
        )}
      </div>
    )
  }
  const empty = (message: string) => (
    <div className="empty-state">
      <BookOpen size={26} />
      <h3>{message}</h3>
    </div>
  )

  const newButton = (
    <button
      type="button"
      className="btn primary"
      onClick={() => {
        setSelected(null)
        setForm(newForm(isPlatformMode ? '' : project?.id))
        setMore(false)
        setEditing(true)
      }}
    >
      <Plus size={14} />
      <span>{isPlatformMode ? '新建团队知识' : '新建知识'}</span>
    </button>
  )

  const sectionTabs = (
    <div className={embedded ? 'seg-tabs' : 'underline-tabs'} role="tablist" aria-label="知识中心分区">
      {[
        { value: 'catalog', label: '知识目录' },
        { value: 'pending', label: '待处理' },
        { value: 'activity', label: '调用动态' },
      ].map((item) => (
        <button
          key={item.value}
          type="button"
          role="tab"
          aria-selected={tab === item.value}
          className={`${embedded ? 'seg-tab' : 'underline-tab'} ${tab === item.value ? 'active' : ''}`}
          onClick={() => setTab(item.value as typeof tab)}
        >
          <span>{item.label}</span>
          {item.value === 'pending' && pending.length > 0 && (
            <span className="seg-tab-count tabular-nums">{pending.length}</span>
          )}
        </button>
      ))}
    </div>
  )

  const bodyContent = (
    <>
      {tab === 'catalog' && (
        <div className="filter-bar">
          {!isPlatformMode && (
            <div className="seg-tabs" role="tablist" aria-label="知识作用域筛选">
              {[
                { value: 'effective', label: '生效全集' },
                { value: 'project', label: '本项目' },
                { value: 'team', label: '继承自平台' },
              ].map((item) => (
                <button
                  key={item.value}
                  type="button"
                  role="tab"
                  aria-selected={scope === item.value}
                  disabled={item.value === 'project' && !project}
                  className={`seg-tab ${scope === item.value ? 'active' : ''}`}
                  onClick={() => setScope(item.value as 'effective' | 'project' | 'team')}
                >
                  {item.label}
                </button>
              ))}
            </div>
          )}
          <PopoverSelect
            value={kind}
            options={[{ value: '', label: '全部分类' }, ...kinds]}
            onChange={(value) => setKind(value as KnowledgeKind | '')}
            size="sm"
          />
          <PopoverSelect
            value={status}
            options={[
              { value: 'active', label: '生效中' },
              { value: 'deprecated', label: '已停用' },
              { value: 'rejected', label: '已拒绝' },
              { value: '', label: '全部状态' },
            ]}
            onChange={(value) => setStatus(value as KnowledgeStatus | '')}
            size="sm"
          />
          <div className="search-box">
            <Search size={14} />
            <input
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="搜索知识（生效视图按 Agent 检索排序）"
              aria-label="搜索知识"
            />
          </div>
        </div>
      )}
      {error && (
        <div className="empty-state">
          <p>{error}</p>
          <button
            className="btn secondary sm"
            onClick={() => setRevision((value) => value + 1)}
          >
            重试
          </button>
        </div>
      )}
      {!error &&
        tab === 'catalog' &&
        (loading ? (
          empty('正在加载知识…')
        ) : rows.length ? (
          <div className="list-table">{rows.map((item) => row(item))}</div>
        ) : (
          empty('暂无符合条件的知识')
        ))}
      {tab === 'pending' && (
        <>
          {!isPlatformMode && teamPendingCount > 0 && (
            <div className="platform-readonly-banner" style={{ marginBottom: 14 }}>
              <span>另有 {teamPendingCount} 条团队级待处理知识，归属平台团队基线统一采纳与复核。</span>
              {onOpenPlatformBaseline && (
                <button type="button" className="link-btn" onClick={() => onOpenPlatformBaseline()}>
                  <span>前往平台设置处理</span>
                  <ArrowUpRight size={12} />
                </button>
              )}
            </div>
          )}
          {pending.length ? (
            <>
              {[
                { status: 'candidate', title: '待采纳候选（来自交付蒸馏 / 对话助手）' },
                { status: 'needs_review', title: '待复核（已过期 / Agent 或人工标记）' },
              ].map((section) => (
                <section key={section.status}>
                  <h3 className="knowledge-section-title">{section.title}</h3>
                  {pending.some((item) => item.status === section.status) ? (
                    <div className="list-table">
                      {pending
                        .filter((item) => item.status === section.status)
                        .map((item) => row(item, true))}
                    </div>
                  ) : (
                    <p className="knowledge-meta">暂无待处理条目</p>
                  )}
                </section>
              ))}
            </>
          ) : (
            empty(isPlatformMode ? '团队知识已全部处理' : '本项目知识已全部处理')
          )}
        </>
      )}
      {!error &&
        tab === 'activity' &&
        (loading ? (
          empty('正在加载调用动态…')
        ) : (
          <>
            {health && (
              <div className="knowledge-health-strip">
                <div>
                  生效条目 <strong>{health.counts.active}</strong>
                </div>
                <button onClick={() => setTab('pending')}>
                  待处理 <strong>{health.counts.candidate + health.counts.needsReview}</strong>
                </button>
                <div>
                  30天展开 <strong>{health.usage.readCount}</strong>
                </div>
                <div>
                  零命中{' '}
                  <strong>
                    {health.usage.searchCount === 0
                      ? '暂无检索'
                      : `${health.usage.zeroHitSearchCount} / ${health.usage.searchCount}（${Math.round(health.usage.zeroHitRate * 100)}%）`}
                  </strong>
                </div>
              </div>
            )}
            <h3 className="knowledge-section-title">高频零命中检索词</h3>
            <div className="list-table">
              {health?.topZeroHitQueries?.length ? (
                health.topZeroHitQueries.slice(0, 5).map((item) => (
                  <div className="list-row" key={item.query}>
                    <span className="list-row-main">{item.query}</span>
                    <span className="knowledge-meta">{item.count} 次</span>
                  </div>
                ))
              ) : (
                <div className="list-row knowledge-meta">暂无零命中检索词</div>
              )}
            </div>
            <h3 className="knowledge-section-title">最近 Agent 调用</h3>
            {logs.length ? (
              <div className="list-table">
                {logs.map((log) => (
                  <div className="list-row" key={log.id}>
                    <div className="list-row-main">
                      <div>
                        {log.knowledgeItemId ? (
                          <button
                            className="btn ghost sm"
                            onClick={() => {
                              const item = items.find((entry) => entry.id === log.knowledgeItemId)
                              if (item) openItem(item)
                              else
                                void api
                                  .getKnowledge(log.knowledgeItemId!)
                                  .then(openItem)
                                  .catch((error) => onNotify(error.message, true))
                            }}
                          >
                            {items.find((item) => item.id === log.knowledgeItemId)?.title ||
                              log.knowledgeItemId}
                          </button>
                        ) : (
                          log.query || '知识检索'
                        )}
                      </div>
                      <div className="knowledge-meta">
                        {[
                          actors[log.actor] || log.actor,
                          log.nodeKey,
                          (
                            { search: '搜索', read: '展开', flag: '标记' } as Record<
                              string,
                              string
                            >
                          )[log.action] || log.action,
                          log.action === 'search'
                            ? `${log.hitCount} 条命中`
                            : reasons[log.reason || ''] || log.reason,
                        ]
                          .filter(Boolean)
                          .join(' · ')}
                      </div>
                    </div>
                    <span className="knowledge-meta">{formatRelativeTime(log.createdAt)}</span>
                    {log.taskId ? (
                      <button className="btn ghost sm" onClick={() => onOpenTask(log.taskId!)}>
                        查看任务
                      </button>
                    ) : log.sessionId ? (
                      <button className="btn ghost sm" onClick={() => onOpenChat(log.sessionId!)}>
                        查看对话
                      </button>
                    ) : null}
                  </div>
                ))}
              </div>
            ) : (
              empty('暂无 Agent 调用记录')
            )}
          </>
        ))}
    </>
  )

  const overlays = (
    <>
      {editing && !promotion && (
        <div
          className="backdrop"
          onClick={() => {
            if (!busy) setEditing(false)
          }}
        >
          <aside
            className="drawer harness-drawer"
            role="dialog"
            aria-modal="true"
            aria-label={selected ? '知识详情' : '新建知识'}
            onClick={(event) => event.stopPropagation()}
          >
            <div className="drawer-head">
              <h2>{selected ? (readOnlyTeam ? '知识详情（只读）' : '知识详情') : isPlatformMode ? '新建团队知识' : '新建知识'}</h2>
              <div className="knowledge-actions">
                {!readOnlyTeam &&
                  selected &&
                  (['active', 'needs_review', 'deprecated', 'rejected'].includes(selected.status) ||
                    selected.promotedRuleAssetId) && (
                    <div className="knowledge-menu">
                      <button
                        className="btn ghost sm"
                        onClick={() => setMore((value) => !value)}
                        aria-expanded={more}
                      >
                        <MoreHorizontal size={16} />
                        更多
                      </button>
                      {more && (
                        <div className="knowledge-menu-list">
                          {selected.status === 'active' && (
                            <button
                              className="btn ghost sm"
                              disabled={busy}
                              onClick={() =>
                                void perform(
                                  () =>
                                    api.flagKnowledgeFeedback(
                                      selected.id,
                                      'outdated',
                                      '人工标记待复核',
                                    ),
                                  '已标为待复核',
                                  true,
                                )
                              }
                            >
                              标为待复核
                            </button>
                          )}
                          {['active', 'needs_review'].includes(selected.status) && (
                            <button
                              className="btn ghost sm"
                              disabled={busy}
                              onClick={() =>
                                void perform(
                                  () => api.deprecateKnowledge(selected.id),
                                  '已停用',
                                  true,
                                )
                              }
                            >
                              停用
                            </button>
                          )}
                          {['deprecated', 'rejected'].includes(selected.status) && (
                            <button
                              className="btn ghost sm"
                              disabled={busy}
                              onClick={() =>
                                void perform(
                                  () => api.reactivateKnowledge(selected.id),
                                  selected.status === 'rejected' ? '已重新采纳并立即生效' : '已重新启用',
                                  true,
                                )
                              }
                            >
                              {selected.status === 'rejected' ? '重新采纳（立即生效）' : '重新启用'}
                            </button>
                          )}
                          {selected.promotedRuleAssetId ? (
                            <button
                              className="btn ghost sm"
                              onClick={() => onOpenHarness(selected.promotedRuleAssetId!)}
                            >
                              打开规范与技能
                            </button>
                          ) : (
                            selected.status === 'active' && (
                              <button
                                className="btn ghost sm"
                                onClick={() => {
                                  setPromotion({
                                    projectId: isPlatformMode ? '' : project?.id || form.projectId,
                                    name: form.title.trim() || selected.title,
                                    content: form.content,
                                    deprecateSource: false,
                                  })
                                  setMore(false)
                                }}
                              >
                                提升为规范草稿
                              </button>
                            )
                          )}
                        </div>
                      )}
                    </div>
                  )}
                <button
                  className="icon-btn"
                  aria-label="关闭"
                  disabled={busy}
                  onClick={() => setEditing(false)}
                >
                  <X size={16} />
                </button>
              </div>
            </div>
            <div className="drawer-body">
              {readOnlyTeam && selected && (
                <div className="platform-readonly-banner">
                  <span>此知识继承自平台团队基线，项目视角仅支持只读查阅。</span>
                  {onOpenPlatformBaseline && (
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => {
                        setEditing(false)
                        onOpenPlatformBaseline(selected.id)
                      }}
                    >
                      <span>前往平台设置维护</span>
                      <ArrowUpRight size={12} />
                    </button>
                  )}
                </div>
              )}
              <div className="harness-section-card">
                <div className="field-group">
                  <label className="field-label">归属作用域</label>
                  <div className="harness-section-card" style={{ padding: '8px 12px', marginBottom: 0 }}>
                    <div style={{ fontSize: 13, fontWeight: 500 }}>
                      {isPlatformMode
                        ? '平台团队基线（跨项目共享）'
                        : form.projectId
                          ? `本项目私有（${projects.find((p) => p.id === form.projectId)?.name || project?.name || '当前项目'}）`
                          : '平台团队基线（继承只读）'}
                    </div>
                  </div>
                </div>
                <div className="field-group">
                  <label className="field-label">分类</label>
                  <PopoverSelect
                    value={form.kind}
                    disabled={readOnlyTeam}
                    options={kinds}
                    onChange={(value) => setForm({ ...form, kind: value as KnowledgeKind })}
                    fullWidth
                  />
                </div>
                <div className="field-group">
                  <label className="field-label" htmlFor="knowledge-title">
                    标题
                  </label>
                  <input
                    id="knowledge-title"
                    className="input"
                    readOnly={readOnlyTeam}
                    value={form.title}
                    onChange={(event) => setForm({ ...form, title: event.target.value })}
                  />
                </div>
                <div className="field-group">
                  <label className="field-label" htmlFor="knowledge-content">
                    正文 Markdown
                  </label>
                  <textarea
                    id="knowledge-content"
                    className="textarea"
                    rows={12}
                    readOnly={readOnlyTeam}
                    value={form.content}
                    onChange={(event) => setForm({ ...form, content: event.target.value })}
                  />
                </div>
                <div className="field-group">
                  <label className="field-label" htmlFor="knowledge-tags">
                    标签（逗号分隔）
                  </label>
                  <input
                    id="knowledge-tags"
                    className="input"
                    readOnly={readOnlyTeam}
                    value={form.tags}
                    onChange={(event) => setForm({ ...form, tags: event.target.value })}
                  />
                </div>
                <div className="field-group">
                  <label className="field-label" htmlFor="knowledge-anchor">
                    证据锚点
                  </label>
                  <input
                    id="knowledge-anchor"
                    className="input"
                    readOnly={readOnlyTeam}
                    value={form.evidenceAnchor}
                    onChange={(event) => setForm({ ...form, evidenceAnchor: event.target.value })}
                  />
                </div>
                <div className="field-group">
                  <label className="field-label" htmlFor="knowledge-ttl">
                    有效期天数（TTL）
                  </label>
                  <input
                    id="knowledge-ttl"
                    className="input"
                    type="number"
                    min={0}
                    readOnly={readOnlyTeam}
                    value={form.ttlDays}
                    onChange={(event) => setForm({ ...form, ttlDays: Number(event.target.value) })}
                  />
                </div>
              </div>
              {selected && (
                <div className="harness-section-card knowledge-meta">
                  <p>
                    来源 {sources[selected.sourceType] || selected.sourceType} · v{selected.version}{' '}
                    · {statuses[selected.status]}
                  </p>
                  {selected.status === 'rejected' && (
                    <p>状态：已拒绝（可在「更多」中重新采纳并立即生效）</p>
                  )}
                  {selected.sourceTaskId && (
                    <button className="btn ghost sm" onClick={() => onOpenTask(selected.sourceTaskId!)}>
                      查看来源任务
                    </button>
                  )}
                  <p>
                    最近复核{' '}
                    {selected.reviewedAt
                      ? new Date(selected.reviewedAt).toLocaleString()
                      : '尚无记录'}
                  </p>
                  {selected.flagReason && (
                    <p>标记原因 {reasons[selected.flagReason] || selected.flagReason}</p>
                  )}
                </div>
              )}
            </div>
            <div className="drawer-foot">
              {readOnlyTeam ? (
                <button className="btn secondary" onClick={() => setEditing(false)}>
                  关闭
                </button>
              ) : (
                <>
                  <button className="btn ghost" disabled={busy} onClick={() => setEditing(false)}>
                    取消
                  </button>
                  <button className="btn primary" disabled={busy} onClick={save}>
                    {busy
                      ? '保存中…'
                      : !selected
                        ? '创建'
                        : selected.status === 'candidate'
                          ? '保存并采纳'
                          : selected.status === 'needs_review'
                            ? '确认生效'
                            : '保存'}
                  </button>
                </>
              )}
            </div>
          </aside>
        </div>
      )}
      {promotion && selected && (
        <div
          className="backdrop center"
          onClick={() => {
            if (!busy) setPromotion(null)
          }}
        >
          <div
            className="modal-card"
            role="dialog"
            aria-modal="true"
            aria-label="提升为规范草稿"
            onClick={(event) => event.stopPropagation()}
          >
            <div className="drawer-head">
              <h2>提升为规范草稿</h2>
            </div>
            <div className="drawer-body">
              <p className="knowledge-meta">
                知识是可参考经验，规范（Rule）是执行时强制遵守的约束；确认后将生成一条规范草稿，供你在「规范与技能」审查绑定后发布。
              </p>
              {hasUnsavedChanges && (
                <p className="knowledge-meta">当前预览已带入抽屉中未保存的修改；生成规范草稿不会自动保存原知识。</p>
              )}
              <div className="field-group">
                <label className="field-label">归属作用域</label>
                <div className="harness-section-card" style={{ padding: '8px 12px', marginBottom: 0 }}>
                  <div style={{ fontSize: 13, fontWeight: 500 }}>
                    {promotion.projectId
                      ? `本项目私有（${projects.find((p) => p.id === promotion.projectId)?.name || project?.name || '当前项目'}）`
                      : '平台团队基线（跨项目共享）'}
                  </div>
                </div>
              </div>
              <div className="field-group">
                <label className="field-label" htmlFor="knowledge-rule-name">
                  规范名称
                </label>
                <input
                  id="knowledge-rule-name"
                  className="input"
                  value={promotion.name}
                  onChange={(event) => setPromotion({ ...promotion, name: event.target.value })}
                />
              </div>
              <div className="field-group">
                <label className="field-label" htmlFor="knowledge-rule-content">
                  规范正文 Markdown
                </label>
                <textarea
                  id="knowledge-rule-content"
                  className="textarea"
                  rows={10}
                  value={promotion.content}
                  onChange={(event) => setPromotion({ ...promotion, content: event.target.value })}
                />
              </div>
              <label>
                <input
                  type="checkbox"
                  checked={promotion.deprecateSource}
                  onChange={(event) =>
                    setPromotion({ ...promotion, deprecateSource: event.target.checked })
                  }
                />{' '}
                提升后同时停用原知识
              </label>
            </div>
            <div className="drawer-foot">
              <button className="btn ghost" disabled={busy} onClick={() => setPromotion(null)}>
                取消
              </button>
              <button
                className="btn primary"
                disabled={busy || !promotion.name.trim() || !promotion.content.trim()}
                onClick={() =>
                  void perform(
                    async () => {
                      const result = await api.promoteKnowledgeToRule(selected.id, promotion)
                      setPromotion(null)
                      onOpenHarness(result.ruleAsset.id)
                    },
                    '规范草稿已生成，可在「规范与技能」审查绑定后发布',
                    true,
                  )
                }
              >
                {busy ? '生成中…' : '生成规范草稿'}
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  )

  if (embedded) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <div className="platform-baseline-toolbar">
          <div>
            <div className="section-heading" style={{ marginBottom: 2 }}>
              团队共享知识库
            </div>
            <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
              面向全团队共享的架构背景、工程约定与踩坑经验，各项目通过内置 MCP 按需检索调用。
            </p>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            {sectionTabs}
            {newButton}
          </div>
        </div>
        {bodyContent}
        {overlays}
      </div>
    )
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>知识中心</h1>
          <span className="page-header-sub">
            {project ? `${project.name} · ` : ''}本项目知识沉淀与管理（平台团队知识只读可见，Agent 按需检索不前置注入）
          </span>
        </div>
        <div className="page-header-actions">{newButton}</div>
      </header>

      <div className="page-tabs-bar">{sectionTabs}</div>

      <div className="page-body">
        <div className="page-container">{bodyContent}</div>
      </div>

      {overlays}
    </div>
  )
}
