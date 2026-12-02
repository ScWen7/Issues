import { useEffect, useMemo, useRef, useState } from 'react'
import {
  BarChart3,
  BookOpen,
  Bot,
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
  ScrollText,
  Search,
  SlidersHorizontal,
  Sun,
  X,
} from 'lucide-react'
import type { Project, ThemeMode, User } from '../types'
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
  onOpenCommandPalette,
  theme,
  onChangeTheme,
  cliAvailable,
  mobileOpen,
  onCloseMobile,
}: Props) {
  const [accountOpen, setAccountOpen] = useState(false)
  const accountRoot = usePopoverDismiss(accountOpen, setAccountOpen)

  const mobileCloseButton = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (mobileOpen) mobileCloseButton.current?.focus()
  }, [mobileOpen])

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

      {/* Platform Settings Entry (Project-Independent) */}
      <div className="sb-platform-row">
        <button
          type="button"
          className={`sb-nav-item sb-platform-btn ${nav === 'platform-settings' ? 'active' : ''}`}
          aria-current={nav === 'platform-settings' ? 'page' : undefined}
          onClick={() => {
            onOpenPlatformSettings()
            onCloseMobile?.()
          }}
          title="平台设置（团队基线 / 全部项目 / 成员与权限）"
        >
          <SlidersHorizontal size={14} />
          <span className="sb-nav-label">平台设置</span>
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
          {cliAvailable === false && (
            <span
              className="status-dot warn"
              title="当前未检测到可用的本地 Coding CLI，点击管理个人开发机与 CLI"
            />
          )}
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
              <span>我的开发机与 CLI</span>
              {cliAvailable === false && <span className="status-dot warn" style={{ marginLeft: 'auto' }} />}
            </button>
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                onOpenPersonalSettings('aliases')
                onCloseMobile?.()
              }}
            >
              <Layers size={14} />
              <span>模型别名映射</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setAccountOpen(false)
                onOpenPersonalSettings('preferences')
                onCloseMobile?.()
              }}
            >
              <SlidersHorizontal size={14} />
              <span>客户端偏好</span>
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
