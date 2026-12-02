import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

const webDir = resolve(dirname(fileURLToPath(import.meta.url)), '..')
let server
let Sidebar
let PlatformSettingsView
let PersonalSettingsView
let ProjectSettingsView
let TaskHub
let HarnessView
let AgentsView
let KnowledgeView
let StatsView
let ChatView
let TemplateStrip

before(async () => {
  server = await createServer({
    root: webDir,
    server: { middlewareMode: true, hmr: false },
    appType: 'custom',
  })
  Sidebar = (await server.ssrLoadModule('/src/components/Sidebar.tsx')).Sidebar
  PlatformSettingsView = (await server.ssrLoadModule('/src/components/PlatformSettingsView.tsx')).PlatformSettingsView
  PersonalSettingsView = (await server.ssrLoadModule('/src/components/PersonalSettingsView.tsx')).PersonalSettingsView
  ProjectSettingsView = (await server.ssrLoadModule('/src/components/ProjectSettingsView.tsx')).ProjectSettingsView
  TaskHub = (await server.ssrLoadModule('/src/components/TaskHub.tsx')).TaskHub
  HarnessView = (await server.ssrLoadModule('/src/components/HarnessView.tsx')).HarnessView
  AgentsView = (await server.ssrLoadModule('/src/components/AgentsView.tsx')).AgentsView
  KnowledgeView = (await server.ssrLoadModule('/src/components/KnowledgeView.tsx')).KnowledgeView
  StatsView = (await server.ssrLoadModule('/src/components/StatsView.tsx')).StatsView
  ChatView = (await server.ssrLoadModule('/src/components/ChatView.tsx')).ChatView
  TemplateStrip = (await server.ssrLoadModule('/src/components/workflows/TemplateStrip.tsx')).TemplateStrip
})

after(async () => {
  await server?.close()
})

const user = {
  id: 'u-1',
  username: 'alice',
  displayName: 'Alice',
  role: 'admin',
  title: '前端架构师',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const projectSingle = {
  id: 'p-1',
  name: 'AlphaWeb',
  repoPath: '/workspace/alpha',
  defaultWorkflowId: 'standard-delivery',
  defaultModelAlias: 'implementer',
  createdAt: '2026-01-01T00:00:00Z',
}

const projectMulti = {
  ...projectSingle,
  id: 'p-2',
  name: 'MultiRepo',
  implementMaxParallel: 2,
  repos: [
    { name: 'api', path: '/workspace/api', primary: true },
    { name: 'web', path: '/workspace/web' },
  ],
}

const runtimeProviders = {
  providers: [
    {
      provider: 'codex',
      label: 'Codex CLI',
      binary: 'codex',
      available: true,
      defaultModel: 'gpt-6.2',
      models: [{ id: 'gpt-6.2', label: 'GPT 6.2', isDefault: true }],
    },
  ],
  aliases: [],
}

const globalAliases = {
  defaultAlias: 'implementer',
  aliases: {
    implementer: { provider: 'codex', model: 'gpt-6.2' },
    reviewer: { provider: 'codex', model: 'gpt-6.2' },
  },
}

test('Sidebar separates project, platform, and personal layers with actionable badges only', () => {
  const html = renderToStaticMarkup(createElement(Sidebar, {
    currentUser: user,
    inbox: {
      notifications: [],
      unreadCount: 0,
      users: [user],
      tasks: [],
      onRefresh: () => {},
      onOpenNotification: () => {},
      onReadAll: async () => {},
    },
    onOpenPersonalSettings: () => {},
    onLogout: async () => {},
    onNotify: () => {},
    projects: [projectSingle],
    selectedProjectId: projectSingle.id,
    onSelectProject: () => {},
    onOpenProjectSettings: () => {},
    onOpenPlatformSettings: () => {},
    onOpenPlatformProjects: () => {},
    onOpenNewProject: () => {},
    nav: 'tasks',
    onSelectNav: () => {},
    actionableTaskCount: 3,
    pendingKnowledgeCount: 2,
    sessions: [],
    selectedSessionId: '',
    onSelectSession: () => {},
    onNewChat: () => {},
    onRenameSession: async () => {},
    onTogglePinSession: async () => {},
    onDeleteSession: async () => {},
    onOpenCommandPalette: () => {},
    theme: 'system',
    onChangeTheme: () => {},
    cliAvailable: false,
  }))

  assert.match(html, /在 AlphaWeb 中搜索…/)
  assert.match(html, />阶段 SOP</)
  assert.match(html, />项目设置</)
  assert.match(html, />研发助手 · 最近对话</)
  assert.match(html, />平台管理</)
  assert.match(html, /class="status-dot warn"/)
  assert.match(html, /class="sb-nav-count tabular-nums"[^>]*>3</)
  assert.match(html, /class="sb-nav-count tabular-nums"[^>]*>2</)
  assert.doesNotMatch(html, /浅色模式（点击切换深色）/)
  assert.doesNotMatch(html, /当前项目设置（仓库/)
})

test('PlatformSettingsView exposes pure platform tabs and scopes rescan button to runtime tab', () => {
  const commonProps = {
    users: [user],
    currentUser: user,
    onUserSaved: () => {},
    projects: [projectSingle],
    selectedProjectId: projectSingle.id,
    workflows: [],
    agents: [],
    globalAliases,
    runtimeProviders,
    cliInventory: runtimeProviders.providers,
    onRescanProviders: async () => {},
    onAliasesSaved: async () => {},
    onOpenWorkflow: () => {},
    onOpenAgents: () => {},
    onSelectProject: () => {},
    onOpenProjectSettings: () => {},
    onOpenNewProject: () => {},
    onNotify: () => {},
  }

  const aliasesHtml = renderToStaticMarkup(createElement(PlatformSettingsView, commonProps))
  assert.match(aliasesHtml, />平台管理</)
  assert.match(aliasesHtml, />全局模型别名/)
  assert.match(aliasesHtml, />运行环境与 CLI/)
  assert.match(aliasesHtml, />全部项目/)
  assert.match(aliasesHtml, />成员与权限/)
  assert.doesNotMatch(aliasesHtml, /外观与系统/)
  assert.doesNotMatch(aliasesHtml, /默认对话 CLI 与模型/)
  assert.doesNotMatch(aliasesHtml, /重新扫描本机 CLI/)
  assert.match(aliasesHtml, /<button[^>]*disabled=""[^>]*>.*保存全局配置/)

  const runtimeHtml = renderToStaticMarkup(createElement(PlatformSettingsView, {
    ...commonProps,
    initialTab: 'runtime',
  }))
  assert.match(runtimeHtml, /重新扫描本机 CLI/)
  assert.match(runtimeHtml, /PostgreSQL/)

  const hintProviders = {
    ...runtimeProviders,
    providers: [
      ...runtimeProviders.providers,
      {
        provider: 'http-llm',
        label: 'HTTP LLM API',
        binary: '',
        available: false,
        hint: '设置 AGENTPLATFORM_LLM_BASE_URL 后可用',
      },
    ],
  }
  const runtimeHintHtml = renderToStaticMarkup(createElement(PlatformSettingsView, {
    ...commonProps,
    runtimeProviders: hintProviders,
    cliInventory: hintProviders.providers,
    initialTab: 'runtime',
  }))
  assert.match(runtimeHintHtml, /平台服务所在宿主/)
  assert.match(runtimeHintHtml, /团队在线执行机/)
  assert.match(runtimeHintHtml, /设置 AGENTPLATFORM_LLM_BASE_URL 后可用/)
  assert.doesNotMatch(aliasesHtml, /团队在线执行机/)

  const projectsHtml = renderToStaticMarkup(createElement(PlatformSettingsView, {
    ...commonProps,
    initialTab: 'projects',
  }))
  assert.match(projectsHtml, />注册新项目</)
  assert.doesNotMatch(projectsHtml, /注册新研发项目/)
})

test('PersonalSettingsView renders user preferences and account security panels', () => {
  const prefHtml = renderToStaticMarkup(createElement(PersonalSettingsView, {
    currentUser: user,
    theme: 'system',
    onChangeTheme: () => {},
    runtimeProviders,
    defaultProvider: 'codex',
    defaultModel: 'gpt-6.2',
    defaultThinkingLevel: '',
    onChangeDefaultCli: () => {},
    initialTab: 'preferences',
    onOpenPlatformRuntime: () => {},
    onLogout: async () => {},
    onNotify: () => {},
  }))
  assert.match(prefHtml, />个人设置</)
  assert.match(prefHtml, /浅色模式/)
  assert.match(prefHtml, /深色模式/)
  assert.match(prefHtml, /跟随系统/)
  assert.match(prefHtml, /新建对话默认 CLI 与模型/)
  assert.match(prefHtml, /本地开发工具偏好/)
  assert.match(prefHtml, /VS Code/)

  const accountHtml = renderToStaticMarkup(createElement(PersonalSettingsView, {
    currentUser: user,
    theme: 'light',
    onChangeTheme: () => {},
    runtimeProviders,
    defaultProvider: 'codex',
    defaultModel: 'gpt-6.2',
    defaultThinkingLevel: '',
    onChangeDefaultCli: () => {},
    initialTab: 'account',
    onOpenPlatformRuntime: () => {},
    onLogout: async () => {},
    onNotify: () => {},
  }))
  assert.match(accountHtml, /@alice/)
  assert.match(accountHtml, /修改登录密码/)
  assert.match(accountHtml, /退出登录/)
  assert.doesNotMatch(accountHtml, /连接令牌/)

  const runnersHtml = renderToStaticMarkup(createElement(PersonalSettingsView, {
    currentUser: user,
    theme: 'light',
    onChangeTheme: () => {},
    runtimeProviders,
    defaultProvider: 'codex',
    defaultModel: 'gpt-6.2',
    defaultThinkingLevel: '',
    onChangeDefaultCli: () => {},
    initialTab: 'runners',
    onOpenPlatformRuntime: () => {},
    onLogout: async () => {},
    onNotify: () => {},
  }))
  assert.match(prefHtml, />我的开发机</)
  assert.match(runnersHtml, />我的开发机</)
  assert.match(runnersHtml, /连接我的开发机/)
  assert.match(runnersHtml, />生成连接令牌</)
  assert.doesNotMatch(runnersHtml, /修改登录密码/)
})

test('ProjectSettingsView organizes into 3 cohesive tabs with multi-repo concurrency and delivery owners', () => {
  const generalHtml = renderToStaticMarkup(createElement(ProjectSettingsView, {
    project: projectMulti,
    users: [user],
    workflows: [],
    flows: [],
    stageSops: [],
    globalAliases,
    runtimeProviders,
    initialTab: 'general',
    onSaved: async () => {},
    onOpenWorkflow: () => {},
    onOpenPlatformAliases: () => {},
    onNotify: () => {},
  }))
  assert.match(generalHtml, />基本与多仓/)
  assert.match(generalHtml, />交付与分工</)
  assert.match(generalHtml, />模型覆写/)
  assert.match(generalHtml, /多仓并行开发上限/)
  assert.match(generalHtml, /2 仓并发/)
  assert.match(generalHtml, /<button[^>]*disabled=""[^>]*>.*保存项目设置/)

  const deliveryHtml = renderToStaticMarkup(createElement(ProjectSettingsView, {
    project: projectMulti,
    users: [user],
    workflows: [],
    flows: [],
    stageSops: [],
    globalAliases,
    runtimeProviders,
    initialTab: 'delivery',
    onSaved: async () => {},
    onOpenWorkflow: () => {},
    onOpenPlatformAliases: () => {},
    onNotify: () => {},
  }))
  assert.match(deliveryHtml, /默认阶段负责人/)
  assert.match(deliveryHtml, /验收体验预览 URL 模板/)
})

test('TaskHub collapses 8 tabs into 5 buckets and merges owner filters', () => {
  const html = renderToStaticMarkup(createElement(TaskHub, {
    users: [user],
    currentUser: user,
    project: projectSingle,
    tasks: [
      {
        id: 't-1',
        projectId: projectSingle.id,
        title: '修复登录跳转',
        businessSymptom: 'test',
        agreementVersion: 1,
        agreement: { version: 1, summary: '' },
        status: 'waiting_human',
        activeStageKey: 'clarify',
        activeStageStatus: 'waiting_human',
        createdBy: user.id,
        currentAssigneeId: user.id,
        handoffNote: '',
        createdAt: '2026-01-01T00:00:00Z',
        updatedAt: '2026-01-01T00:00:00Z',
      },
    ],
    onSelectTask: () => {},
    onOpenNewTask: () => {},
    onDeleteTask: async () => {},
  }))

  const tablistMatch = html.match(/<div class="seg-tabs task-filter-tabs"[\s\S]*?<\/div><div class="task-filter-tools">/)
  assert.ok(tablistMatch, 'task-filter-tabs should be rendered')
  const tablistHtml = tablistMatch[0]
  assert.match(tablistHtml, />全部</)
  assert.match(tablistHtml, />待处理</)
  assert.match(tablistHtml, />未通过</)
  assert.match(tablistHtml, />运行中</)
  assert.match(tablistHtml, />已验收</)
  assert.doesNotMatch(tablistHtml, />待产品确认</)
  assert.match(html, /<div class="list-group-head">.*?<span>待产品确认<\/span>/)
  assert.doesNotMatch(html, /class="btn secondary sm mine-filter/)
  assert.match(html, /aria-label="筛选负责人"/)
})

test('HarnessView, AgentsView, KnowledgeView, and StatsView share unified .page-tabs-bar and restrained header actions', () => {
  const harnessHtml = renderToStaticMarkup(createElement(HarnessView, {
    project: projectSingle,
    assets: [],
    bindings: [],
    onRefresh: async () => {},
    onNotify: () => {},
  }))
  assert.match(harnessHtml, /class="page-tabs-bar"/)
  assert.match(harnessHtml, />生效全集</)
  assert.match(harnessHtml, />本项目</)
  assert.match(harnessHtml, />团队共享</)
  assert.match(harnessHtml, />批量导入</)
  assert.match(harnessHtml, />新建</)
  assert.doesNotMatch(harnessHtml, />新建技能</)

  const agentsHtml = renderToStaticMarkup(createElement(AgentsView, {
    project: projectSingle,
    agents: [],
    workflows: [],
    globalAliases,
    runtimeProviders,
    onRefresh: async () => {},
    onOpenWorkflow: () => {},
    onOpenPlatformAliases: () => {},
    onNotify: () => {},
  }))
  assert.match(agentsHtml, /class="page-tabs-bar"/)
  assert.match(agentsHtml, />生效全集</)
  assert.doesNotMatch(agentsHtml, />配置本机模型</)

  const knowledgeHtml = renderToStaticMarkup(createElement(KnowledgeView, {
    project: projectSingle,
    projects: [projectSingle],
    items: [],
    onRefresh: async () => {},
    onOpenTask: () => {},
    onOpenChat: () => {},
    onOpenHarness: () => {},
    onNotify: () => {},
  }))
  assert.match(knowledgeHtml, /class="page-tabs-bar"/)
  assert.match(knowledgeHtml, />知识目录</)

  const statsHtml = renderToStaticMarkup(createElement(StatsView, {
    project: projectSingle,
    onOpenTask: () => {},
    onNotify: () => {},
  }))
  assert.match(statsHtml, /class="page-tabs-bar"/)
  assert.doesNotMatch(statsHtml, /class="stats-live"/)
})

test('ChatView removes duplicate project switcher and fake local dot; TemplateStrip links to project settings', () => {
  const singleChatHtml = renderToStaticMarkup(createElement(ChatView, {
    project: projectSingle,
    workflows: [],
    runtimeProviders,
    defaultProvider: 'codex',
    defaultModel: 'gpt-6.2',
    defaultThinkingLevel: '',
    selectedSessionId: '',
    onSelectSession: () => {},
    onSessionMutated: async () => {},
    onOpenTask: () => {},
    onOpenPlatformSettings: () => {},
    onOpenPersonalSettings: () => {},
    onNavigateLink: () => {},
    onNotify: () => {},
  }))
  assert.doesNotMatch(singleChatHtml, /class="composer-context-shelf"/)
  assert.doesNotMatch(singleChatHtml, /class="shelf-chip"/)

  const multiChatHtml = renderToStaticMarkup(createElement(ChatView, {
    project: projectMulti,
    workflows: [],
    runtimeProviders,
    defaultProvider: 'codex',
    defaultModel: 'gpt-6.2',
    defaultThinkingLevel: '',
    selectedSessionId: '',
    onSelectSession: () => {},
    onSessionMutated: async () => {},
    onOpenTask: () => {},
    onOpenPlatformSettings: () => {},
    onOpenPersonalSettings: () => {},
    onNavigateLink: () => {},
    onNotify: () => {},
  }))
  assert.match(multiChatHtml, /class="composer-context-shelf"/)
  assert.match(multiChatHtml, /aria-label="对话仓库范围"/)

  const stripHtml = renderToStaticMarkup(createElement(TemplateStrip, {
    project: projectMulti,
    templates: [{ sopKey: 'default', name: '默认', steps: [] }],
    effectiveSOPKey: 'default',
    creatingSubSOP: false,
    isDirty: false,
    onSelectTemplate: () => {},
    onStartCreateTemplate: () => {},
    onOpenProjectParallel: () => {},
  }))
  assert.match(stripHtml, /跨仓并发: 2/)
  assert.doesNotMatch(stripHtml, /aria-label="跨仓最大并发数"/)
})
