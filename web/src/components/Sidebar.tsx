import type { Project, Task } from '../types'
import { formatRelativeTime, getTaskDisplayStatus } from '../utils'
import { IconBook, IconFolder, IconPlus } from './Icons'

interface SidebarProps {
  projects: Project[]
  selectedProjectId: string
  onSelectProject: (id: string) => void
  onOpenNewProject: () => void
  tasks: Task[]
  activeView: 'compose' | 'task' | 'knowledge'
  activeTaskId: string
  activeRunStatus?: string
  onStartCompose: () => void
  onSelectTask: (task: Task) => void
  onOpenKnowledge: () => void
  activeKnowledgeCount: number
}

export function Sidebar({
  projects,
  selectedProjectId,
  onSelectProject,
  onOpenNewProject,
  tasks,
  activeView,
  activeTaskId,
  activeRunStatus,
  onStartCompose,
  onSelectTask,
  onOpenKnowledge,
  activeKnowledgeCount,
}: SidebarProps) {
  const scopedTasks = selectedProjectId
    ? tasks.filter((t) => t.projectId === selectedProjectId)
    : tasks

  return (
    <aside className="sidebar">
      <div className="sidebar-header">
        <div className="brand-row">
          <div className="brand-mark">
            <span className="brand-dot" />
            <span>AgentPlatform</span>
          </div>
          <span className="pill">Step 1</span>
        </div>

        <div className="project-row">
          <select
            className="project-select"
            aria-label="选择项目"
            value={selectedProjectId}
            onChange={(e) => onSelectProject(e.target.value)}
          >
            {projects.length === 0 && <option value="">暂无项目</option>}
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
          <button
            type="button"
            className="icon-btn"
            title="新建项目"
            onClick={onOpenNewProject}
          >
            <IconFolder size={14} />
          </button>
        </div>
      </div>

      <div className="sidebar-compose-wrap">
        <button
          type="button"
          className={`new-task-btn ${activeView === 'compose' ? 'active' : ''}`}
          onClick={onStartCompose}
        >
          <IconPlus size={15} />
          <span>新建需求</span>
        </button>
      </div>

      <div className="sidebar-section-label">任务列表 ({scopedTasks.length})</div>

      <div className="task-nav-list">
        {scopedTasks.length === 0 ? (
          <div className="task-nav-empty">
            暂无任务，点击上方「新建需求」直接发起澄清
          </div>
        ) : (
          scopedTasks.map((t) => {
            const isSelected = activeView === 'task' && activeTaskId === t.id
            let statusInfo = getTaskDisplayStatus(t)
            if (isSelected && activeRunStatus === 'running') {
              statusInfo = { label: 'AI 澄清中', tone: 'running' }
            } else if (isSelected && activeRunStatus === 'failed') {
              statusInfo = { label: '执行失败', tone: 'danger' }
            }
            return (
              <button
                key={t.id}
                type="button"
                className={`task-nav-item ${isSelected ? 'active' : ''}`}
                onClick={() => onSelectTask(t)}
              >
                <span className={`status-dot ${statusInfo.tone}`} />
                <div className="task-nav-body">
                  <div className="task-nav-title">{t.title}</div>
                  <div className="task-nav-meta">
                    <span>{statusInfo.label}</span>
                    <span>·</span>
                    <span>{formatRelativeTime(t.updatedAt || t.createdAt)}</span>
                  </div>
                </div>
              </button>
            )
          })
        )}
      </div>

      <div className="sidebar-footer">
        <button
          type="button"
          className={`footer-nav-btn ${activeView === 'knowledge' ? 'active' : ''}`}
          onClick={onOpenKnowledge}
        >
          <span className="footer-nav-left">
            <IconBook size={15} />
            <span>项目知识库</span>
          </span>
          <span className="count-pill">{activeKnowledgeCount}</span>
        </button>
      </div>
    </aside>
  )
}
