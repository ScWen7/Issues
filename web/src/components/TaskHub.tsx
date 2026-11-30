import { useMemo, useState } from 'react'
import { Check, GitBranch, Kanban, Layers, List, Plus, Search, Trash2, X } from 'lucide-react'
import type { Project, Task } from '../types'
import { deriveMacroStatus, getStageLabel } from '../utils'

interface Props {
  project: Project | null
  tasks: Task[]
  onSelectTask: (id: string) => void
  onOpenNewTask: () => void
  onDeleteTask: (id: string) => Promise<void>
}

type StatusFilter =
  | 'all'
  | 'product_confirm'
  | 'dev_handoff'
  | 'needs_action'
  | 'accept_pending'
  | 'running'
  | 'check_failed'
  | 'accepted'
type KanbanColumnKey = 'clarify' | 'plan' | 'implement' | 'accept' | 'done'

function classifyTask(t: Task): {
  dot: string
  label: string
  distillSuffix?: string
  distillTone?: string
  group: Exclude<StatusFilter, 'all'> | 'cancelled'
} {
  const macro = deriveMacroStatus(t)
  const dot =
    macro.tone === 'danger'
      ? 'danger'
      : macro.tone === 'warning'
        ? 'warn'
        : macro.tone === 'running'
          ? 'running'
          : macro.tone === 'success'
            ? 'ok'
            : ''
  return {
    dot,
    label: macro.label,
    distillSuffix: macro.distillSuffix,
    distillTone: macro.distillTone,
    group: macro.group,
  }
}

function getKanbanColumn(t: Task): KanbanColumnKey {
  if (t.status === 'accepted' || t.status === 'cancelled') return 'done'
  const stage = t.activeStageKey as string | undefined
  if (stage === 'clarify') return 'clarify'
  if (stage === 'plan') return 'plan'
  if (stage === 'implement' || stage === 'check' || stage === 'review') return 'implement'
  if (stage === 'accept') return 'accept'
  if (t.status === 'planning') return 'plan'
  if (['implementing', 'checking', 'reviewing', 'rejected'].includes(t.status)) return 'implement'
  if (t.status === 'accept') return 'accept'
  return 'clarify'
}

function timeAgo(iso?: string): string {
  if (!iso) return ''
  const diff = Math.max(0, Date.now() - new Date(iso).getTime())
  const mins = Math.floor(diff / 60000)
  if (mins < 1) return '刚刚'
  if (mins < 60) return `${mins} 分钟前`
  const hrs = Math.floor(mins / 60)
  if (hrs < 24) return `${hrs} 小时前`
  return `${Math.floor(hrs / 24)} 天前`
}

export function TaskHub({ project, tasks, onSelectTask, onOpenNewTask, onDeleteTask }: Props) {
  const [filter, setFilter] = useState<StatusFilter>('all')
  const [query, setQuery] = useState('')
  const [viewMode, setViewMode] = useState<'list' | 'kanban'>(() => {
    try {
      return window.sessionStorage.getItem('ap_taskhub_view_mode') === 'kanban' ? 'kanban' : 'list'
    } catch {
      return 'list'
    }
  })
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  function handleViewModeChange(nextMode: 'list' | 'kanban') {
    setViewMode(nextMode)
    try {
      window.sessionStorage.setItem('ap_taskhub_view_mode', nextMode)
    } catch {
      // ignore storage quota/privacy errors
    }
  }

  const counts = useMemo(() => {
    const c = {
      all: tasks.length,
      product_confirm: 0,
      dev_handoff: 0,
      needs_action: 0,
      accept_pending: 0,
      running: 0,
      check_failed: 0,
      accepted: 0,
    }
    for (const t of tasks) {
      const g = classifyTask(t).group
      if (g !== 'cancelled') c[g]++
    }
    return c
  }, [tasks])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return tasks.filter((t) => {
      if (filter !== 'all' && classifyTask(t).group !== filter) return false
      if (!q) return true
      return (
        t.title.toLowerCase().includes(q) ||
        t.id.toLowerCase().includes(q) ||
        (t.flowName || t.workflowName || '').toLowerCase().includes(q) ||
        (t.activeStageName || (t.activeStageKey ? getStageLabel(t.activeStageKey) : ''))
          .toLowerCase()
          .includes(q) ||
        (t.worktreeBranch || '').toLowerCase().includes(q)
      )
    })
  }, [tasks, filter, query])

  const grouped = useMemo(() => {
    const order: { key: Exclude<StatusFilter, 'all'>; title: string; dot: string }[] = [
      { key: 'check_failed', title: '未通过', dot: 'danger' },
      { key: 'dev_handoff', title: '待研发接手', dot: 'accent' },
      { key: 'product_confirm', title: '待产品确认', dot: 'warn' },
      { key: 'needs_action', title: '其他待处理', dot: 'warn' },
      { key: 'accept_pending', title: '待人工验收', dot: 'warn' },
      { key: 'running', title: '运行中', dot: 'running' },
      { key: 'accepted', title: '已验收', dot: 'ok' },
    ]
    return order
      .map((g) => ({
        ...g,
        items: filtered.filter((t) => classifyTask(t).group === g.key),
      }))
      .filter((g) => g.items.length > 0)
  }, [filtered])

  const tabs: { key: StatusFilter; label: string; count: number }[] = [
    { key: 'all', label: '全部', count: counts.all },
    { key: 'product_confirm', label: '待产品确认', count: counts.product_confirm },
    { key: 'dev_handoff', label: '待研发接手', count: counts.dev_handoff },
    { key: 'needs_action', label: '其他待处理', count: counts.needs_action },
    { key: 'accept_pending', label: '待验收', count: counts.accept_pending },
    { key: 'running', label: '运行中', count: counts.running },
    { key: 'check_failed', label: '未通过', count: counts.check_failed },
    { key: 'accepted', label: '已验收', count: counts.accepted },
  ]

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>任务与执行</h1>
          <span className="page-header-sub">
            {project?.name || '未选择项目'} · 受控 SOP 需求与隔离 Worktree 交付
          </span>
        </div>
        <div className="page-header-actions">
          <button type="button" className="btn primary" onClick={onOpenNewTask}>
            <Plus size={14} />
            <span>新建需求</span>
          </button>
        </div>
      </header>

      <div className="page-body">
        <div className="page-container">
          {/* Linear-style Filter Strip */}
          <div className="filter-bar">
            <div className="seg-tabs task-filter-tabs" role="tablist">
              {tabs.map((tab) => (
                <button
                  key={tab.key}
                  type="button"
                  className={`seg-tab ${filter === tab.key ? 'active' : ''}`}
                  onClick={() => setFilter(tab.key)}
                >
                  <span>{tab.label}</span>
                  <span className="seg-tab-count tabular-nums">{tab.count}</span>
                </button>
              ))}
            </div>

            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <div className="search-box">
                <Search size={13} />
                <input
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder="搜索标题、流程、阶段或分支…"
                />
              </div>
              <div className="seg-tabs">
                <button
                  type="button"
                  className={`seg-tab ${viewMode === 'list' ? 'active' : ''}`}
                  title="列表视图"
                  onClick={() => handleViewModeChange('list')}
                >
                  <List size={13} />
                </button>
                <button
                  type="button"
                  className={`seg-tab ${viewMode === 'kanban' ? 'active' : ''}`}
                  title="看板视图"
                  onClick={() => handleViewModeChange('kanban')}
                >
                  <Kanban size={13} />
                </button>
              </div>
            </div>
          </div>

          {filtered.length === 0 ? (
            <div className="empty-state">
              <Layers size={28} />
              <h3>{tasks.length === 0 ? '当前项目还没有需求任务' : '没有符合条件的任务'}</h3>
              <p>
                可以直接点击新建需求启动 SOP，也可以在「研发助手」中讨论清晰后让助手直接为你建单。
              </p>
              <button type="button" className="btn secondary" onClick={onOpenNewTask}>
                <Plus size={14} />
                <span>新建 SOP 需求</span>
              </button>
            </div>
          ) : viewMode === 'list' ? (
            grouped.map((g) => (
              <section key={g.key} className="list-group">
                <div className="list-group-head">
                  <span className={`status-dot ${g.dot}`} />
                  <span>{g.title}</span>
                  <span className="tabular-nums">{g.items.length}</span>
                </div>
                <div className="list-table">
                  {g.items.map((t) => {
                    const st = classifyTask(t)
                    const isConfirm = confirmDeleteId === t.id
                    return (
                      <div key={t.id} className="list-row task-list-row" onClick={() => onSelectTask(t.id)}>
                        <span className={`status-dot ${st.dot}`} />
                        <div className="list-row-main">
                          <div className="task-row-title-line">
                            <span className="task-short-id mono tabular-nums">#{t.id.slice(0, 6)}</span>
                            <span className="list-row-title">{t.title}</span>
                          </div>
                        </div>
                        <div className="task-col-status">
                          <span
                            className={`task-row-status ${st.dot || 'neutral'}`}
                            title={st.distillSuffix ? `${st.label} · ${st.distillSuffix}` : st.label}
                          >
                            {st.label}
                            {st.distillSuffix && (
                              <span className="task-row-distill"> · {st.distillSuffix}</span>
                            )}
                          </span>
                        </div>
                        <div className="task-col-flow">
                          {(t.flowName || t.workflowName) ? (
                            <span className="task-flow-tag" title={t.flowName || t.workflowName}>{t.flowName || t.workflowName}</span>
                          ) : (
                            <span className="muted-3">—</span>
                          )}
                        </div>
                        <div className="task-col-branch">
                          {t.worktreeBranch ? (
                            <span
                              className="mono muted-3 task-branch-chip"
                              title={t.worktreeBranch}
                            >
                              <GitBranch size={11} style={{ flexShrink: 0 }} />
                              <span>{t.worktreeBranch}</span>
                            </span>
                          ) : (
                            <span className="muted-3" style={{ fontSize: 11.5 }}>—</span>
                          )}
                        </div>
                        <span className="task-col-time muted-3 tabular-nums">
                          {timeAgo(t.updatedAt)}
                        </span>
                        <div
                          className={`list-row-actions ${isConfirm ? 'visible' : ''}`}
                          onClick={(e) => e.stopPropagation()}
                        >
                          {isConfirm ? (
                            <>
                              <button
                                type="button"
                                className="btn danger xs"
                                onClick={() => {
                                  setConfirmDeleteId(null)
                                  void onDeleteTask(t.id)
                                }}
                              >
                                <Check size={12} />
                                删除
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                onClick={() => setConfirmDeleteId(null)}
                                aria-label="取消删除"
                              >
                                <X size={13} />
                              </button>
                            </>
                          ) : (
                            <button
                              type="button"
                              className="icon-btn danger"
                              title="删除任务"
                              onClick={() => setConfirmDeleteId(t.id)}
                            >
                              <Trash2 size={13} />
                            </button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </section>
            ))
          ) : (
            <div className="kanban-grid">
              {[
                { key: 'clarify' as KanbanColumnKey, title: '需求澄清', dot: '' },
                { key: 'plan' as KanbanColumnKey, title: '技术方案', dot: '' },
                { key: 'implement' as KanbanColumnKey, title: '开发实现', dot: 'running' },
                { key: 'accept' as KanbanColumnKey, title: '人工验收', dot: 'warn' },
                { key: 'done' as KanbanColumnKey, title: '已完成', dot: 'ok' },
              ].map((col) => {
                const colItems = filtered.filter((t) => getKanbanColumn(t) === col.key)
                return (
                  <div key={col.key} className="kanban-col">
                    <div className="kanban-col-head">
                      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                        <span className={`status-dot ${col.dot}`} />
                        {col.title}
                      </span>
                      <span className="muted-3 tabular-nums">{colItems.length}</span>
                    </div>
                    {colItems.map((t) => {
                      const st = classifyTask(t)
                      return (
                        <div key={t.id} className="kanban-card" onClick={() => onSelectTask(t.id)}>
                          <div className="kanban-card-title-row">
                            <span className="task-short-id mono tabular-nums">#{t.id.slice(0, 6)}</span>
                            <div className="list-row-title" style={{ whiteSpace: 'normal' }}>
                              {t.title}
                            </div>
                          </div>
                          <div className="kanban-card-status">
                            <span className={`status-dot ${st.dot}`} />
                            <span>{st.label}</span>
                            {st.distillSuffix && (
                              <span className="task-row-distill">· {st.distillSuffix}</span>
                            )}
                          </div>
                          <div className="kanban-card-foot">
                            <span className="kanban-card-flow">{t.flowName || t.workflowName || '标准交付'}</span>
                            <span className="kanban-card-time tabular-nums">{timeAgo(t.updatedAt)}</span>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
