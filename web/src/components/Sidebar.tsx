import { useEffect, useMemo, useRef, useState } from 'react'
import {
  BarChart3,
  BookOpen,
  Bot,
  Check,
  ChevronsUpDown,
  FolderCog,
  GitBranch,
  KeyRound,
  Laptop,
  Layers,
  LogOut,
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
import type { ChatSession, Project, ThemeMode, User } from '../types'
import { MemberAvatar } from './MemberSelect'
import { NotificationPopover, type NotificationPopoverProps } from './NotificationPopover'
import type { PersonalTab } from './PersonalSettingsView'
import { PopoverSelect } from './PopoverSelect'
import { BrandMark } from './Icons'
import { usePopoverDismiss } from './usePopoverDismiss'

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
  | 'personal-settings'

interface Props {
  currentUser: User
  inbox: NotificationPopoverProps
  onOpenPersonalSettings: (tab?: PersonalTab) => void
  onLogout: () => Promise<void>
  onNotify: (message: string, error?: boolean) => void
  projects: Project[]
  selectedProjectId: string
  onSelectProject: (id: string) => void
  onOpenProjectSettings: () => void
  onOpenPlatformSettings: () => void
  onOpenPlatformProjects: () => void
  onOpenNewProject: () => void
  nav: NavTab
  onSelectNav: (nav: NavTab) => void
  actionableTaskCount: number
  pendingKnowledgeCount: number
  sessions: ChatSession[]
  selectedSessionId: string
  onSelectSession: (id: string) => void
  onNewChat: () => void
  onRenameSession: (id: string, title: string) => Promise<void>
  onTogglePinSession: (s: ChatSession) => Promise<void>
  onDeleteSession: (id: string) => Promise<void>
  onOpenCommandPalette: () => void
  theme: ThemeMode
  onChangeTheme: (theme: ThemeMode) => void
  cliAvailable: boolean | null
  mobileOpen?: boolean
  onCloseMobile?: () => void
}

export function Sidebar({
  currentUser,
  inbox,
  onOpenPersonalSettings,
  onLogout,
  onNotify,
  projects,
  selectedProjectId,
  onSelectProject,
  onOpenProjectSettings,
  onOpenPlatformSettings,
  onOpenPlatformProjects,
  onOpenNewProject,
  nav,
  onSelectNav,
  actionableTaskCount,
  pendingKnowledgeCount,
  sessions,
  selectedSessionId,
  onSelectSession,
  onNewChat,
  onRenameSession,
  onTogglePinSession,
  onDeleteSession,
  onOpenCommandPalette,
  theme,
  onChangeTheme,
  cliAvailable,
  mobileOpen,
  onCloseMobile,
}: Props) {
  const [searchOpen, setSearchOpen] = useState(false)
  const [accountOpen, setAccountOpen] = useState(false)
  const accountRoot = usePopoverDismiss(accountOpen, setAccountOpen)
  const [sessionQuery, setSessionQuery] = useState('')
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null)

  const mobileCloseButton = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (mobileOpen) mobileCloseButton.current?.focus()
  }, [mobileOpen])

  const filteredSessions = useMemo(() => {
    const q = sessionQuery.trim().toLowerCase()
    const list = q
      ? sessions.filter((s) => s.title.toLowerCase().includes(q))
      : sessions
    return [...list].sort((a, b) => {
      if (Boolean(a.pinned) !== Boolean(b.pinned)) return a.pinned ? -1 : 1
      return 0
    })
  }, [sessions, sessionQuery])

  const activeProject = useMemo(
    () => projects.find((p) => p.id === selectedProjectId) ?? null,
    [projects, selectedProjectId],
  )

  const projectOptions = useMemo(
    () =>
      projects.map((p) => ({
        value: p.id,
        label: p.name,
        description: p.repoPath || '未绑定仓库目录',
      })),
    [projects],
  )

  async function commitRename(id: string) {
    const trimmed = renameDraft.trim()
    setRenamingId(null)
    if (!trimmed) return
    await onRenameSession(id, trimmed)
  }

  return (
    <aside
      id="app-sidebar"
      className={`app-sidebar ${mobileOpen ? 'mobile-open' : ''}`}
      onKeyDown={(event) => {
        if (
          mobileOpen &&
          event.key === 'Escape' &&
          !event.defaultPrevented &&
          !event.currentTarget.querySelector('.collab-popover, .pop-select.open, dialog[open]')
        ) {
          onCloseMobile?.()
        }
      }}
    >
      {/* Top Brand + Cross-Project Personal Notifications */}
      <div className="sb-brand-row">
        <div className="sb-brand">
          <span className="sb-brand-mark" aria-hidden="true">
            <BrandMark size={16} />
          </span>
          <span className="sb-brand-name">AgentPlatform</span>
        </div>
        <NotificationPopover
          {...inbox}
          onOpenNotification={(n) => {
            inbox.onOpenNotification(n)
            onCloseMobile?.()
          }}
        />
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

      {/* Project Switcher */}
      <div className="sb-project-row">
        <PopoverSelect
          ariaLabel="切换当前项目"
          value={selectedProjectId}
          options={projectOptions}
          onChange={(id) => {
            onSelectProject(id)
            onCloseMobile?.()
          }}
          placeholder="选择项目"
          size="sm"
          fullWidth
          className="sb-project-select"
          footerActions={[
            {
              label: '+ 注册新项目',
              onClick: () => {
                onOpenNewProject()
                onCloseMobile?.()
              },
            },
            {
              label: '管理全部项目',
              onClick: () => {
                onOpenPlatformProjects()
                onCloseMobile?.()
              },
            },
          ]}
        />
      </div>

      {/* Project-Scoped Quick Search & Command Trigger */}
      <button
        type="button"
        className="sb-cmd-trigger"
        onClick={() => {
          onOpenCommandPalette()
          onCloseMobile?.()
        }}
        title="搜索或快速跳转 (⌘K)"
      >
        <Search size={13} />
        <span className="sb-cmd-label">
          {activeProject ? `在 ${activeProject.name} 中搜索…` : '搜索或快速跳转…'}
        </span>
        <kbd className="sb-cmd-kbd">⌘K</kbd>
      </button>

      {/* Project-Scoped Primary Navigation */}
      <nav className="sb-nav" aria-label="当前项目导航" onClick={() => onCloseMobile?.()}>
        <div className="sb-nav-group-label">工作</div>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'chat' ? 'active' : ''}`}
          aria-current={nav === 'chat' ? 'page' : undefined}
          onClick={() => onSelectNav('chat')}
          title="回到当前研发助手对话"
        >
          <MessageSquare size={15} />
          <span className="sb-nav-label">研发助手</span>
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'tasks' ? 'active' : ''}`}
          aria-current={nav === 'tasks' ? 'page' : undefined}
          onClick={() => onSelectNav('tasks')}
        >
          <Layers size={15} />
          <span className="sb-nav-label">任务与执行</span>
          {actionableTaskCount > 0 && (
            <span
              className="sb-nav-count tabular-nums"
              title={`当前项目有 ${actionableTaskCount} 条待处理或未通过任务`}
            >
              {actionableTaskCount}
            </span>
          )}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'stats' ? 'active' : ''}`}
          aria-current={nav === 'stats' ? 'page' : undefined}
          onClick={() => onSelectNav('stats')}
          title="项目执行、用量与交付统计"
        >
          <BarChart3 size={15} />
          <span className="sb-nav-label">统计分析</span>
        </button>

        <div className="sb-nav-group-label">项目能力与配置</div>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'workflows' ? 'active' : ''}`}
          aria-current={nav === 'workflows' ? 'page' : undefined}
          onClick={() => onSelectNav('workflows')}
        >
          <GitBranch size={15} />
          <span className="sb-nav-label">阶段 SOP</span>
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'harness' ? 'active' : ''}`}
          aria-current={nav === 'harness' ? 'page' : undefined}
          onClick={() => onSelectNav('harness')}
          title="团队与项目共享的 Rule / Skill 资产中心"
        >
          <ScrollText size={15} />
          <span className="sb-nav-label">规范与技能</span>
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'agents' ? 'active' : ''}`}
          aria-current={nav === 'agents' ? 'page' : undefined}
          onClick={() => onSelectNav('agents')}
        >
          <Bot size={15} />
          <span className="sb-nav-label">Agents</span>
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'knowledge' ? 'active' : ''}`}
          aria-current={nav === 'knowledge' ? 'page' : undefined}
          onClick={() => onSelectNav('knowledge')}
        >
          <BookOpen size={15} />
          <span className="sb-nav-label">知识中心</span>
          {pendingKnowledgeCount > 0 && (
            <span
              className="sb-nav-count tabular-nums"
              title={`${pendingKnowledgeCount} 条知识待采纳或待复核`}
            >
              {pendingKnowledgeCount}
            </span>
          )}
        </button>
        <button
          type="button"
          className={`sb-nav-item ${nav === 'project-settings' ? 'active' : ''}`}
          aria-current={nav === 'project-settings' ? 'page' : undefined}
          onClick={onOpenProjectSettings}
        >
          <FolderCog size={15} />
          <span className="sb-nav-label">项目设置</span>
        </button>
      </nav>

      {/* Project Recent Conversations (flex-1 scrollable area) */}
      <div className="sb-sessions">
        <div className="sb-section-head">
          <span>研发助手 · 最近对话</span>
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

      {/* Platform Management Entry (Project-Independent) */}
      <div className="sb-platform-row">
        <button
          type="button"
          className={`sb-nav-item sb-platform-btn ${nav === 'platform-settings' ? 'active' : ''}`}
          aria-current={nav === 'platform-settings' ? 'page' : undefined}
          onClick={() => {
            onOpenPlatformSettings()
            onCloseMobile?.()
          }}
          title="平台管理（全局模型别名 / 运行环境与 CLI / 全部项目 / 成员与权限）"
        >
          <SlidersHorizontal size={14} />
          <span className="sb-nav-label">平台管理</span>
          {cliAvailable === false && (
            <span
              className="status-dot warn"
              title="未检测到本机可用 Coding CLI，点击检查运行环境"
            />
          )}
        </button>
      </div>

      {/* Personal Account Entry & Pure Personal Menu */}
      <div className="sb-account collab-anchor" ref={accountRoot}>
        <button
          className={`sb-account-trigger ${nav === 'personal-settings' ? 'active' : ''}`}
          type="button"
          aria-label={`个人账号菜单，${currentUser.displayName}`}
          aria-expanded={accountOpen}
          onClick={() => setAccountOpen(!accountOpen)}
        >
          <MemberAvatar user={currentUser} />
          <span className="sb-account-info">
            <strong>{currentUser.displayName}</strong>
            <small>{currentUser.title || (currentUser.role === 'admin' ? '管理员' : '成员')}</small>
          </span>
          <ChevronsUpDown size={13} />
        </button>
        {accountOpen && (
          <div className="collab-popover account-menu">
            <div className="account-theme-seg" role="radiogroup" aria-label="界面主题">
              {[
                { key: 'light' as ThemeMode, label: '浅色', Icon: Sun },
                { key: 'dark' as ThemeMode, label: '深色', Icon: Moon },
                { key: 'system' as ThemeMode, label: '系统', Icon: Monitor },
              ].map(({ key, label, Icon }) => (
                <button
                  key={key}
                  type="button"
                  role="radio"
                  aria-checked={theme === key}
                  className={theme === key ? 'active' : ''}
                  onClick={() => onChangeTheme(key)}
                >
                  <Icon size={12} />
                  <span>{label}</span>
                </button>
              ))}
            </div>
            <hr className="menu-sep" />
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                onOpenPersonalSettings('preferences')
                onCloseMobile?.()
              }}
            >
              <SlidersHorizontal size={14} />
              <span>个人偏好设置</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                onOpenPersonalSettings('account')
                onCloseMobile?.()
              }}
            >
              <KeyRound size={14} />
              <span>账号与安全</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                onOpenPersonalSettings('runners')
                onCloseMobile?.()
              }}
            >
              <Laptop size={14} />
              <span>我的开发机</span>
            </button>
            <hr className="menu-sep" />
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                void onLogout().catch((err) => onNotify(String(err), true))
              }}
            >
              <LogOut size={14} />
              <span>退出登录</span>
            </button>
          </div>
        )}
      </div>
    </aside>
  )
}
