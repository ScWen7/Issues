import { useEffect, useRef, useState } from 'react'
import {
  BookOpen,
  Bot,
  BarChart3,
  Check,
  FolderCog,
  GitBranch,
  Layers,
  MessageSquare,
  Monitor,
  Moon,
  Pin,
  Plus,
  ScrollText,
  Search,
  SlidersHorizontal,
  Sun,
  Trash2,
  X,
} from 'lucide-react'
import type { ChatSession, Project, RuntimeProvidersResponse, ThemeMode } from '../types'
import { BrandMark } from './Icons'
import { PopoverSelect } from './PopoverSelect'

export type NavTab =
  | 'chat'
  | 'tasks'
  | 'workflows'
  | 'harness'
  | 'stats'
  | 'agents'
  | 'knowledge'
  | 'project-settings'
  | 'platform-settings'

interface Props {
  projects: Project[]
  selectedProjectId: string
  onSelectProject: (id: string) => void
  onOpenProjectSettings: () => void
  onOpenPlatformSettings: () => void
  onOpenNewProject: () => void
  nav: NavTab
  onSelectNav: (nav: NavTab) => void
  taskCount: number
  customizedStageCount?: number
  harnessCount?: number
  agentCount: number
  knowledgeCount: number
  sessions: ChatSession[]
  selectedSessionId: string
  onSelectSession: (id: string) => void
  onNewChat: () => void
  onRenameSession: (id: string, title: string) => Promise<void>
  onTogglePinSession: (s: ChatSession) => Promise<void>
  onDeleteSession: (id: string) => Promise<void>
  onOpenCommandPalette: () => void
  theme: ThemeMode
  onCycleTheme: () => void
  runtimeProviders: RuntimeProvidersResponse | null
  mobileOpen?: boolean
  onCloseMobile?: () => void
}

export function Sidebar({
  projects,
  selectedProjectId,
  onSelectProject,
  onOpenProjectSettings,
  onOpenPlatformSettings,
  onOpenNewProject,
  nav,
  onSelectNav,
  taskCount,
  customizedStageCount = 0,
  harnessCount = 0,
  agentCount,
  knowledgeCount,
  sessions,
  selectedSessionId,
  onSelectSession,
  onNewChat,
  onRenameSession,
  onTogglePinSession,
  onDeleteSession,
  onOpenCommandPalette,
  theme,
  onCycleTheme,
  runtimeProviders,
  mobileOpen,
  onCloseMobile,
}: Props) {
  const [searchOpen, setSearchOpen] = useState(false)
  const [sessionQuery, setSessionQuery] = useState('')
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  const mobileCloseButton = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (mobileOpen) mobileCloseButton.current?.focus()
  }, [mobileOpen])

  const availableCliCount = runtimeProviders?.providers.filter((p) => p.available).length ?? 0

  const filteredSessions = sessions.filter((s) =>
    !sessionQuery.trim() ? true : s.title.toLowerCase().includes(sessionQuery.trim().toLowerCase()),
  )

  const projectOptions = projects.map((p) => ({
    value: p.id,
    label: p.name,
    description: p.repoPath,
  }))

  async function commitRename(id: string) {
    const trimmed = renameDraft.trim()
    setRenamingId(null)
    if (!trimmed) return
    await onRenameSession(id, trimmed)
  }

  const themeTitle =
    theme === 'light'
      ? '浅色模式（点击切换深色）'
      : theme === 'dark'
        ? '深色模式（点击跟随系统）'
        : '跟随系统（点击切换浅色）'

  return (
    <aside
      id="app-sidebar"
      className={`app-sidebar ${mobileOpen ? 'mobile-open' : ''}`}
      onKeyDown={(event) => {
        if (mobileOpen && event.key === 'Escape' && !event.defaultPrevented) onCloseMobile?.()
      }}
    >
      {/* Top Brand + Command Palette */}
      <div className="sb-brand-row">
        <div className="sb-brand">
          <span className="sb-brand-mark" aria-hidden="true">
            <BrandMark size={16} />
          </span>
          <span className="sb-brand-name">AgentPlatform</span>
        </div>
        <button
          type="button"
          className="sb-icon-btn sb-command-btn"
          title="命令面板 (⌘K)"
          onClick={onOpenCommandPalette}
        >
          <Search size={14} />
        </button>
        <button
          ref={mobileCloseButton}
          type="button"
          className="sb-icon-btn mobile-sidebar-close"
          aria-label="关闭导航"
          onClick={onCloseMobile}
        >
          <X size={17} />
        </button>
      </div>

      {/* Project Switcher + Dedicated Current Project Settings Button */}
      <div className="sb-project-row">
        <PopoverSelect
          value={selectedProjectId}
          options={projectOptions}
          onChange={(id) => {
            onSelectProject(id)
            onCloseMobile?.()
          }}
          placeholder="选择项目"
          size="sm"
          className="sb-project-select"
          footerAction={{ label: '+ 注册新项目', onClick: () => {
            onOpenNewProject()
            onCloseMobile?.()
          } }}
        />
        <button
          type="button"
          className={`sb-icon-btn ${nav === 'project-settings' ? 'active' : ''}`}
          title="当前项目设置（仓库 / 默认流程 / 项目别名）"
          onClick={() => {
            onOpenProjectSettings()
            onCloseMobile?.()
          }}
        >
          <FolderCog size={14} />
        </button>
      </div>

      {/* Primary Monochrome Navigation */}
      <nav className="sb-nav" aria-label="主导航" onClick={() => onCloseMobile?.()}>
        <div className="sb-nav-group-label">工作</div>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'chat' && !selectedSessionId ? 'active' : ''}`}
          onClick={onNewChat}
          title="打开研发助手（发起新对话）"
        >
          <MessageSquare size={15} />
          <span className="sb-nav-label">研发助手</span>
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'tasks' ? 'active' : ''}`}
          onClick={() => onSelectNav('tasks')}
        >
          <Layers size={15} />
          <span className="sb-nav-label">任务与执行</span>
          {taskCount > 0 && <span className="sb-nav-count tabular-nums">{taskCount}</span>}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'stats' ? 'active' : ''}`}
          onClick={() => onSelectNav('stats')}
          title="项目执行、用量与交付统计"
        >
          <BarChart3 size={15} />
          <span className="sb-nav-label">统计分析</span>
        </button>

        <div className="sb-nav-group-label">团队与项目</div>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'workflows' ? 'active' : ''}`}
          onClick={() => onSelectNav('workflows')}
        >
          <GitBranch size={15} />
          <span className="sb-nav-label">研发流程</span>
          {customizedStageCount > 0 && (
            <span className="sb-nav-count tabular-nums">{customizedStageCount}</span>
          )}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'harness' ? 'active' : ''}`}
          onClick={() => onSelectNav('harness')}
          title="团队与项目共享的 Rule / Skill 资产中心"
        >
          <ScrollText size={15} />
          <span className="sb-nav-label">规范与技能</span>
          {harnessCount > 0 && <span className="sb-nav-count tabular-nums">{harnessCount}</span>}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'agents' ? 'active' : ''}`}
          onClick={() => onSelectNav('agents')}
        >
          <Bot size={15} />
          <span className="sb-nav-label">Agents</span>
          {agentCount > 0 && <span className="sb-nav-count tabular-nums">{agentCount}</span>}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'knowledge' ? 'active' : ''}`}
          onClick={() => onSelectNav('knowledge')}
        >
          <BookOpen size={15} />
          <span className="sb-nav-label">知识中心</span>
          {knowledgeCount > 0 && <span className="sb-nav-count tabular-nums">{knowledgeCount}</span>}
        </button>
      </nav>

      {/* Unified Conversations Section inside the SAME sidebar */}
      <div className="sb-sessions">
        <div className="sb-section-head">
          <span>最近对话</span>
          <div className="sb-section-actions">
            <button
              type="button"
              className={`sb-icon-btn xs ${searchOpen ? 'active' : ''}`}
              title="搜索对话"
              onClick={() => {
                setSearchOpen((v) => !v)
                setSessionQuery('')
              }}
            >
              <Search size={12} />
            </button>
            <button
              type="button"
              className="sb-icon-btn xs"
              title="新建对话"
              onClick={() => {
                onNewChat()
                onCloseMobile?.()
              }}
            >
              <Plus size={13} />
            </button>
          </div>
        </div>

        {searchOpen && (
          <div className="sb-session-search">
            <input
              type="text"
              value={sessionQuery}
              onChange={(e) => setSessionQuery(e.target.value)}
              placeholder="筛选对话…"
              autoFocus
            />
            {sessionQuery && (
              <button type="button" className="sb-icon-btn xs" onClick={() => setSessionQuery('')}>
                <X size={11} />
              </button>
            )}
          </div>
        )}

        <div className="sb-session-list">
          {filteredSessions.length === 0 ? (
            <div className="sb-empty">
              {sessionQuery ? '无匹配对话' : '暂无对话，点右上角 + 开始'}
            </div>
          ) : (
            filteredSessions.map((s) => {
              const active = nav === 'chat' && s.id === selectedSessionId
              const isRenaming = renamingId === s.id
              const isConfirmingDel = confirmDeleteId === s.id
              return (
                <div
                  key={s.id}
                  className={`sb-session-row ${active ? 'active' : ''}`}
                  onClick={() => {
                    if (!isRenaming) {
                      onSelectSession(s.id)
                      onSelectNav('chat')
                      onCloseMobile?.()
                    }
                  }}
                  onDoubleClick={() => {
                    setRenamingId(s.id)
                    setRenameDraft(s.title)
                  }}
                >
                  {isRenaming ? (
                    <input
                      className="sb-rename-input"
                      value={renameDraft}
                      autoFocus
                      onChange={(e) => setRenameDraft(e.target.value)}
                      onBlur={() => void commitRename(s.id)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter') void commitRename(s.id)
                        if (e.key === 'Escape') setRenamingId(null)
                      }}
                      onClick={(e) => e.stopPropagation()}
                    />
                  ) : (
                    <>
                      {s.pinned && <Pin size={11} className="sb-pin-mark" />}
                      <span className="sb-session-title" title={s.title}>
                        {s.title}
                      </span>
                      <div
                        className={`sb-session-hover ${isConfirmingDel ? 'visible' : ''}`}
                        onClick={(e) => e.stopPropagation()}
                      >
                        {isConfirmingDel ? (
                          <>
                            <button
                              type="button"
                              className="sb-icon-btn xs danger"
                              title="确认删除"
                              onClick={() => {
                                setConfirmDeleteId(null)
                                void onDeleteSession(s.id)
                              }}
                            >
                              <Check size={11} />
                            </button>
                            <button
                              type="button"
                              className="sb-icon-btn xs"
                              title="取消"
                              onClick={() => setConfirmDeleteId(null)}
                            >
                              <X size={11} />
                            </button>
                          </>
                        ) : (
                          <>
                            <button
                              type="button"
                              className={`sb-icon-btn xs ${s.pinned ? 'pinned' : ''}`}
                              title={s.pinned ? '取消置顶' : '置顶'}
                              onClick={() => void onTogglePinSession(s)}
                            >
                              <Pin size={11} />
                            </button>
                            <button
                              type="button"
                              className="sb-icon-btn xs"
                              title="删除对话"
                              onClick={() => setConfirmDeleteId(s.id)}
                            >
                              <Trash2 size={11} />
                            </button>
                          </>
                        )}
                      </div>
                    </>
                  )}
                </div>
              )
            })
          )}
        </div>
      </div>

      {/* Platform-Level Footer: Dedicated Platform Settings + Theme */}
      <div className="sb-footer">
        <button
          type="button"
          className={`sb-cli-status ${nav === 'platform-settings' ? 'active' : ''}`}
          onClick={() => {
            onOpenPlatformSettings()
            onCloseMobile?.()
          }}
          title="平台设置（本机 CLI 与模型扫描 / 全局别名 / 全部项目 / 外观）"
        >
          <SlidersHorizontal size={13} />
          <span>平台设置</span>
          <span className={`status-dot ${availableCliCount > 0 ? 'ok' : 'warn'}`} />
        </button>
        <button
          type="button"
          className="sb-icon-btn"
          title={themeTitle}
          onClick={onCycleTheme}
        >
          {theme === 'light' ? <Sun size={14} /> : theme === 'dark' ? <Moon size={14} /> : <Monitor size={14} />}
        </button>
      </div>
    </aside>
  )
}
