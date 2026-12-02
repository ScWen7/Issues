import { useEffect, useMemo, useState } from 'react'
import {
  BarChart3,
  BookOpen,
  Bot,
  FolderCog,
  FolderPlus,
  Folders,
  GitBranch,
  Layers,
  MessageSquare,
  Monitor,
  Moon,
  Plus,
  ScrollText,
  Search,
  SlidersHorizontal,
  Sun,
  UserRound,
} from 'lucide-react'
import type { Agent, ChatSession, DeliveryFlow, Project, Task, ThemeMode, WorkflowTemplate } from '../types'
import type { NavTab } from './Sidebar'

interface Props {
  open: boolean
  tasks: Task[]
  sessions: ChatSession[]
  flows?: DeliveryFlow[]
  workflows: WorkflowTemplate[]
  agents: Agent[]
  projects: Project[]
  selectedProject: Project | null
  onClose: () => void
  onNewChat: () => void
  onNewTask: () => void
  onNewProject: () => void
  onSelectSession: (id: string) => void
  onSelectTask: (id: string) => void
  onSelectWorkflow: (id: string) => void
  onSelectProject: (id: string) => void
  onSelectNav: (nav: NavTab) => void
  onOpenPersonalSettings: () => void
  onOpenPlatformSettings: () => void
  onSetTheme: (theme: ThemeMode) => void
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
  projects,
  selectedProject,
  onClose,
  onNewChat,
  onNewTask,
  onNewProject,
  onSelectSession,
  onSelectTask,
  onSelectWorkflow,
  onSelectProject,
  onSelectNav,
  onOpenPersonalSettings,
  onOpenPlatformSettings,
  onSetTheme,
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
            meta: '阶段 SOP',
            icon: GitBranch,
            run: () => onSelectWorkflow(f.id),
          }))
        : workflows.map((w) => ({
            id: `wf-${w.id}`,
            label: w.name,
            meta: '阶段 SOP',
            icon: GitBranch,
            run: () => onSelectWorkflow(w.id),
          }))

    const switchProjectItems: CmdItem[] = projects
      .filter((p) => p.id !== selectedProject?.id)
      .map((p) => ({
        id: `proj-${p.id}`,
        label: `切换到项目：${p.name}`,
        meta: '切换项目',
        icon: Folders,
        run: () => onSelectProject(p.id),
      }))

    const base: CmdItem[] = [
      { id: 'act-new-chat', label: '新建研发助手对话', meta: '动作', icon: Plus, run: onNewChat },
      { id: 'act-new-task', label: '新建需求任务', meta: '动作', icon: Plus, run: onNewTask },
      { id: 'act-new-project', label: '注册新研发项目', meta: '平台', icon: FolderPlus, run: onNewProject },
      { id: 'nav-tasks', label: '打开任务与执行', meta: '项目', icon: Layers, run: () => onSelectNav('tasks') },
      { id: 'nav-stats', label: '打开统计分析', meta: '项目', icon: BarChart3, run: () => onSelectNav('stats') },
      { id: 'nav-workflows', label: '打开阶段 SOP', meta: '项目', icon: GitBranch, run: () => onSelectNav('workflows') },
      { id: 'nav-harness', label: '打开规范与技能 (Harness)', meta: '项目', icon: ScrollText, run: () => onSelectNav('harness') },
      { id: 'nav-agents', label: '打开 Agents 角色管理', meta: '项目', icon: Bot, run: () => onSelectNav('agents') },
      { id: 'nav-knowledge', label: '打开知识中心', meta: '项目', icon: BookOpen, run: () => onSelectNav('knowledge') },
      { id: 'nav-proj-settings', label: '打开当前项目设置', meta: '项目', icon: FolderCog, run: () => onSelectNav('project-settings') },
      { id: 'nav-plat-settings', label: '打开平台设置（团队基线 / 全部项目 / 成员）', meta: '平台', icon: SlidersHorizontal, run: onOpenPlatformSettings },
      { id: 'nav-personal-settings', label: '打开个人设置（账号安全 / 开发机与 CLI / 模型别名 / 偏好）', meta: '个人', icon: UserRound, run: onOpenPersonalSettings },
      { id: 'theme-light', label: '切换外观：浅色模式', meta: '个人', icon: Sun, run: () => onSetTheme('light') },
      { id: 'theme-dark', label: '切换外观：深色模式', meta: '个人', icon: Moon, run: () => onSetTheme('dark') },
      { id: 'theme-system', label: '切换外观：跟随系统', meta: '个人', icon: Monitor, run: () => onSetTheme('system') },
      ...switchProjectItems,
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
        meta: a.modelAlias ? `Agent · 模型 ${a.modelAlias}` : `Agent · ${a.provider || '未配置'}`,
        icon: Bot,
        run: () => onSelectNav('agents'),
      })),
    ]
    const q = query.trim().toLowerCase()
    if (!q) return base.slice(0, 14)
    return base.filter((i) => i.label.toLowerCase().includes(q) || i.meta.toLowerCase().includes(q)).slice(0, 14)
  }, [
    query,
    tasks,
    sessions,
    flows,
    workflows,
    agents,
    projects,
    selectedProject?.id,
    onNewChat,
    onNewTask,
    onNewProject,
    onSelectNav,
    onOpenPlatformSettings,
    onOpenPersonalSettings,
    onSetTheme,
    onSelectProject,
    onSelectSession,
    onSelectTask,
    onSelectWorkflow,
  ])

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
            placeholder={
              selectedProject
                ? `在 ${selectedProject.name} 中搜索任务、对话或执行命令…`
                : '搜索任务、对话或执行快捷命令…'
            }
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
