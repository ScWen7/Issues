import { useEffect, useMemo, useState } from 'react'
import { BarChart3, BookOpen, Bot, GitBranch, Layers, MessageSquare, Plus, ScrollText, Search } from 'lucide-react'
import type { Agent, ChatSession, DeliveryFlow, Task, WorkflowTemplate } from '../types'
import type { NavTab } from './Sidebar'

interface Props {
  open: boolean
  tasks: Task[]
  sessions: ChatSession[]
  flows?: DeliveryFlow[]
  workflows: WorkflowTemplate[]
  agents: Agent[]
  onClose: () => void
  onNewChat: () => void
  onNewTask: () => void
  onSelectSession: (id: string) => void
  onSelectTask: (id: string) => void
  onSelectWorkflow: (id: string) => void
  onSelectNav: (nav: NavTab) => void
}

interface CmdItem {
  id: string
  label: string
  meta: string
  icon: typeof Search
  run: () => void
}

export function CommandPalette({
  open,
  tasks,
  sessions,
  flows = [],
  workflows,
  agents,
  onClose,
  onNewChat,
  onNewTask,
  onSelectSession,
  onSelectTask,
  onSelectWorkflow,
  onSelectNav,
}: Props) {
  const [query, setQuery] = useState('')
  const [idx, setIdx] = useState(0)

  useEffect(() => {
    if (open) {
      setQuery('')
      setIdx(0)
    }
  }, [open])

  const items = useMemo<CmdItem[]>(() => {
    const flowItems: CmdItem[] =
      flows.length > 0
        ? flows.map((f) => ({
            id: `flow-${f.id}`,
            label: f.name,
            meta: '研发流程',
            icon: GitBranch,
            run: () => onSelectWorkflow(f.id),
          }))
        : workflows.map((w) => ({
            id: `wf-${w.id}`,
            label: w.name,
            meta: '研发流程',
            icon: GitBranch,
            run: () => onSelectWorkflow(w.id),
          }))

    const base: CmdItem[] = [
      { id: 'act-new-chat', label: '新建研发助手对话', meta: '动作', icon: Plus, run: onNewChat },
      { id: 'act-new-task', label: '新建需求任务', meta: '动作', icon: Plus, run: onNewTask },
      { id: 'nav-agents', label: '打开 Agents 角色管理', meta: '页面', icon: Bot, run: () => onSelectNav('agents') },
      { id: 'nav-workflows', label: '打开研发流程与阶段 SOP', meta: '页面', icon: GitBranch, run: () => onSelectNav('workflows') },
      { id: 'nav-harness', label: '打开规范与技能 (Harness)', meta: '页面', icon: ScrollText, run: () => onSelectNav('harness') },
      { id: 'nav-stats', label: '打开统计分析', meta: '页面', icon: BarChart3, run: () => onSelectNav('stats') },
      { id: 'nav-knowledge', label: '打开知识中心', meta: '页面', icon: BookOpen, run: () => onSelectNav('knowledge') },
      { id: 'nav-proj-settings', label: '打开当前项目设置', meta: '项目', icon: Layers, run: () => onSelectNav('project-settings') },
      { id: 'nav-plat-settings', label: '打开平台设置（本机 CLI / 全局配置）', meta: '平台', icon: Layers, run: () => onSelectNav('platform-settings') },
      ...sessions.slice(0, 6).map((s) => ({
        id: `sess-${s.id}`,
        label: s.title,
        meta: '对话',
        icon: MessageSquare,
        run: () => onSelectSession(s.id),
      })),
      ...tasks.slice(0, 8).map((t) => ({
        id: `task-${t.id}`,
        label: t.title,
        meta: '任务',
        icon: Layers,
        run: () => onSelectTask(t.id),
      })),
      ...flowItems,
      ...agents.map((a) => ({
        id: `ag-${a.id}`,
        label: a.name,
        meta: a.modelAlias ? `Agent · 槽位 ${a.modelAlias}` : `Agent · ${a.provider || '未配置'}`,
        icon: Bot,
        run: () => onSelectNav('agents'),
      })),
    ]
    const q = query.trim().toLowerCase()
    if (!q) return base.slice(0, 14)
    return base.filter((i) => i.label.toLowerCase().includes(q) || i.meta.toLowerCase().includes(q)).slice(0, 14)
  }, [query, tasks, sessions, flows, workflows, agents])

  if (!open) return null

  return (
    <div className="backdrop center" onClick={onClose}>
      <div className="cmdk-card" onClick={(e) => e.stopPropagation()}>
        <div className="cmdk-input-row">
          <Search size={15} />
          <input
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value)
              setIdx(0)
            }}
            placeholder="搜索对话、需求任务、研发流程、Agent 或执行快捷操作…"
            onKeyDown={(e) => {
              if (e.key === 'Escape') onClose()
              else if (e.key === 'ArrowDown') {
                e.preventDefault()
                setIdx((i) => (i + 1) % Math.max(1, items.length))
              } else if (e.key === 'ArrowUp') {
                e.preventDefault()
                setIdx((i) => (i - 1 + Math.max(1, items.length)) % Math.max(1, items.length))
              } else if (e.key === 'Enter' && items[idx]) {
                e.preventDefault()
                items[idx].run()
                onClose()
              }
            }}
          />
          <span className="tag mono">ESC</span>
        </div>
        <div className="cmdk-list">
          {items.length === 0 ? (
            <div className="sb-empty" style={{ textAlign: 'center', padding: 20 }}>
              无匹配项
            </div>
          ) : (
            items.map((item, i) => {
              const Icon = item.icon
              return (
                <button
                  key={item.id}
                  type="button"
                  className={`cmdk-item ${i === idx ? 'active' : ''}`}
                  onMouseEnter={() => setIdx(i)}
                  onClick={() => {
                    item.run()
                    onClose()
                  }}
                >
                  <Icon size={14} style={{ color: 'var(--ink-3)' }} />
                  <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                    {item.label}
                  </span>
                  <span className="cmdk-item-meta">{item.meta}</span>
                </button>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}
