import type {
  AcceptanceCriterion,
  AttemptEvent,
  Agent,
  AliasConfig,
  AuthStatusResponse,
  BundleImportDecision,
  BundleImportPreviewItem,
  ChatMessage,
  ChatSession,
  ChatSessionDetail,
  ContextTokenResponse,
  DeliveryFlow,
  ExecutionPlan,
  HarnessAsset,
  HarnessAssetDetailResponse,
  HarnessBinding,
  HarnessBindingMode,
  HarnessBundle,
  HarnessKind,
  HarnessPublishResponse,
  HarnessStepSnapshot,
  HumanTakeoverState,
  KnowledgeItem,
  KnowledgeKind,
  KnowledgeStatus,
  KnowledgeSearchResult,
  KnowledgeAccessLog,
  KnowledgeHealthSummary,
  MarkdownImportDecision,
  MarkdownImportItem,
  MarkdownImportPreviewItem,
  NodeAttempt,
  Notification,
  Project,
  ProjectGitInfo,
  ProjectWorktreesResponse,
  ProjectStageSOPItem,
  Run,
  WorkspaceMode,
  RunDetailResponse,
  RunDiffResponse,
  RunnerSummary,
  RunnerTokenCreateResponse,
  RunnerTokenInfo,
  RuntimeProvidersResponse,
  StageKey,
  StageOwners,
  StagePlanNode,
  StageSOP,
  StepSpec,
  Task,
  TaskAssignmentEvent,
  User,
  WorkflowNodeSpec,
  WorkflowTemplate,
  AnalyticsGrain,
  AnalyticsResponse,
} from './types'

export class ApiError extends Error {
  constructor(readonly status: number, message: string) {
    super(message)
  }
}

export function onUnauthorized(listener: () => void) {
  window.addEventListener('ap:unauthorized', listener)
  return () => window.removeEventListener('ap:unauthorized', listener)
}

async function req<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    ...init,
    headers: init?.body instanceof FormData ? init.headers : { 'Content-Type': 'application/json', ...init?.headers },
  })
  if (res.status === 204 && res.ok) {
    return undefined as T
  }
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    if (res.status === 401 && url !== '/api/auth/login' && url !== '/api/auth/status') {
      window.dispatchEvent(new Event('ap:unauthorized'))
    }
    throw new ApiError(res.status, data.error || `HTTP ${res.status}`)
  }
  return data as T
}

export type KnowledgePatch = Partial<Pick<KnowledgeItem, 'projectId' | 'kind' | 'title' | 'content' | 'tags' | 'evidenceAnchor' | 'ttlDays'>>

function knowledgeQuery(params: Record<string, string | number | string[] | undefined> = {}): string {
  const query = new URLSearchParams()
  Object.entries(params).forEach(([key, value]) => {
    if (Array.isArray(value)) value.forEach((item) => query.append(key, item))
    else if (value !== undefined && value !== '') query.set(key, String(value))
  })
  const suffix = query.toString()
  return suffix ? `?${suffix}` : ''
}

export const api = {
  getAuthStatus: () => req<AuthStatusResponse>('/api/auth/status'),
  setup: (body: { username: string; displayName: string; password: string }) =>
    req<{ user: User }>('/api/auth/setup', { method: 'POST', body: JSON.stringify(body) }),
  login: (body: { username: string; password: string }) =>
    req<{ user: User }>('/api/auth/login', { method: 'POST', body: JSON.stringify(body) }),
  logout: () => req<{ ok: boolean }>('/api/auth/logout', { method: 'POST' }),
  getMe: () => req<{ user: User }>('/api/auth/me'),
  changePassword: (body: { currentPassword: string; newPassword: string }) =>
    req<{ ok: boolean }>('/api/auth/password', { method: 'POST', body: JSON.stringify(body) }),
  listUsers: () => req<{ users: User[] }>('/api/users'),
  createUser: (body: Pick<User, 'username' | 'displayName' | 'email' | 'role' | 'title'> & { password: string }) =>
    req<{ user: User }>('/api/users', { method: 'POST', body: JSON.stringify(body) }),
  updateUser: (id: string, body: Partial<Pick<User, 'displayName' | 'email' | 'role' | 'title' | 'disabled'> & { password: string }>) =>
    req<{ user: User }>(`/api/users/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) }),
  listNotifications: (unreadOnly = false, limit = 30) =>
    req<{ notifications: Notification[]; unreadCount: number }>(`/api/notifications?unreadOnly=${unreadOnly}&limit=${limit}`),
  readNotification: (id: string) =>
    req<{ ok: boolean; unreadCount: number }>(`/api/notifications/${encodeURIComponent(id)}/read`, { method: 'POST' }),
  readAllNotifications: () => req<{ ok: boolean; unreadCount: number }>('/api/notifications/read-all', { method: 'POST' }),

  // Personal Runner Tokens & Online Run Machines
  listRunnerTokens: () => req<{ tokens: RunnerTokenInfo[] }>('/api/me/runner-tokens'),
  createRunnerToken: (label?: string) =>
    req<RunnerTokenCreateResponse>('/api/me/runner-tokens', {
      method: 'POST',
      body: JSON.stringify(label ? { label } : {}),
    }),
  revokeRunnerToken: (tokenPrefix: string) =>
    req<void>(`/api/me/runner-tokens/${encodeURIComponent(tokenPrefix)}`, { method: 'DELETE' }),
  listRunners: () => req<{ runners: RunnerSummary[] }>('/api/runners'),

  // Projects & Runtime Health
  listProjects: () => req<{ projects: Project[] }>('/api/projects'),
  createProject: (body: Partial<Project>) =>
    req<Project>('/api/projects', { method: 'POST', body: JSON.stringify(body) }),
  updateProject: (
    id: string,
    body: {
      name?: string
      description?: string
      repoPath?: string
      repos?: import('./types').ProjectRepo[]
      defaultWorkflowId?: string
      defaultModelAlias?: string
      previewUrlTemplate?: string
      implementMaxParallel?: number
      defaultStageOwners?: StageOwners
      modelAliases?: Record<string, import('./types').ModelSpec>
    },
  ) => req<Project>(`/api/projects/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) }),
  getAliases: () => req<AliasConfig>('/api/aliases'),
  updateAliases: (body: AliasConfig) =>
    req<AliasConfig>('/api/aliases', { method: 'PUT', body: JSON.stringify(body) }),
  getMyAliases: () => req<AliasConfig>('/api/me/aliases'),
  updateMyAliases: (body: AliasConfig) =>
    req<AliasConfig>('/api/me/aliases', { method: 'PUT', body: JSON.stringify(body) }),
  listProjectFiles: (projectId: string, q: string, limit = 25) =>
    req<{ files: string[] }>(
      `/api/projects/${encodeURIComponent(projectId)}/files?q=${encodeURIComponent(q)}&limit=${limit}`,
    ),
  getProjectGit: (projectId: string) =>
    req<ProjectGitInfo>(`/api/projects/${encodeURIComponent(projectId)}/git`),
  listProjectWorktrees: (projectId: string, repoPath?: string) => {
    const qs = repoPath ? `?repoPath=${encodeURIComponent(repoPath)}` : ''
    return req<ProjectWorktreesResponse>(`/api/projects/${encodeURIComponent(projectId)}/worktrees${qs}`)
  },
  getCLIAvailability: () => req<Pick<RuntimeProvidersResponse, 'providers'>>('/api/runtime/availability'),
  getRuntimeProviders: (projectId?: string, refresh = false) => {
    const qs = new URLSearchParams()
    if (projectId) qs.set('projectId', projectId)
    if (refresh) qs.set('refresh', 'true')
    const q = qs.toString()
    return req<RuntimeProvidersResponse>(q ? `/api/runtime/providers?${q}` : '/api/runtime/providers')
  },

  // Two-Layer DeliveryFlows (L1) & StageSOPs (L2)
  listFlows: (projectId?: string) =>
    req<{ flows: DeliveryFlow[] }>(
      projectId ? `/api/flows?projectId=${encodeURIComponent(projectId)}` : '/api/flows',
    ),
  createFlow: (body: Omit<DeliveryFlow, 'id' | 'builtIn'> & { id?: string; builtIn?: boolean }) =>
    req<DeliveryFlow>('/api/flows', { method: 'POST', body: JSON.stringify(body) }),
  updateFlow: (id: string, body: DeliveryFlow) =>
    req<DeliveryFlow>(`/api/flows/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteFlow: (id: string) =>
    req<{ deleted: boolean; id: string }>(`/api/flows/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  listProjectStageSOPs: (projectId: string) =>
    req<{ projectId: string; stageSops: ProjectStageSOPItem[] }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops`,
    ),
  getProjectStageSOP: (projectId: string, stageKey: StageKey) =>
    req<{ stageKey: StageKey; stageName: string; sop: StageSOP; isOverride: boolean }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}`,
    ),
  updateProjectStageSOP: (
    projectId: string,
    stageKey: StageKey,
    body: {
      name: string
      description?: string
      whenToUse?: string
      targetRepo?: string
      sopKey?: string
      steps: StepSpec[]
    },
  ) =>
    req<{ stageKey: StageKey; stageName: string; sop: StageSOP; isOverride: boolean }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}`,
      { method: 'PUT', body: JSON.stringify(body) },
    ),
  deleteProjectStageSOP: (projectId: string, stageKey: StageKey) =>
    req<{ deleted: boolean; stageKey: StageKey; sop: StageSOP; isOverride: boolean }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}`,
      { method: 'DELETE' },
    ),
  getProjectSubSOP: (projectId: string, stageKey: StageKey, sopKey: string) =>
    req<{ stageKey: StageKey; stageName: string; sopKey: string; sop: StageSOP; isOverride: boolean }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}/${encodeURIComponent(sopKey)}`,
    ),
  updateProjectSubSOP: (
    projectId: string,
    stageKey: StageKey,
    sopKey: string,
    body: {
      name: string
      description?: string
      whenToUse?: string
      targetRepo?: string
      steps: StepSpec[]
    },
  ) =>
    req<{ stageKey: StageKey; stageName: string; sopKey: string; sop: StageSOP; isOverride: boolean }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}/${encodeURIComponent(sopKey)}`,
      { method: 'PUT', body: JSON.stringify(body) },
    ),
  deleteProjectSubSOP: (projectId: string, stageKey: StageKey, sopKey: string) =>
    req<{ deleted: boolean; stageKey: StageKey; sopKey: string }>(
      `/api/projects/${encodeURIComponent(projectId)}/stage-sops/${encodeURIComponent(stageKey)}/${encodeURIComponent(sopKey)}`,
      { method: 'DELETE' },
    ),
  listPlatformStageSOPs: () =>
    req<{ stageSops: ProjectStageSOPItem[] }>('/api/stage-sops'),
  updatePlatformStageSOP: (
    stageKey: StageKey,
    body: { name: string; description?: string; steps: StepSpec[] },
  ) =>
    req<{ stageKey: StageKey; sop: StageSOP }>(
      `/api/stage-sops/${encodeURIComponent(stageKey)}`,
      { method: 'PUT', body: JSON.stringify(body) },
    ),

  // SOP Workflows CRUD (legacy compatibility)
  listWorkflows: (projectId?: string) =>
    req<{ workflows: WorkflowTemplate[] }>(
      projectId ? `/api/workflows?projectId=${encodeURIComponent(projectId)}` : '/api/workflows',
    ),
  createWorkflow: (body: { name: string; description?: string; nodes: WorkflowNodeSpec[] }) =>
    req<WorkflowTemplate>('/api/workflows', { method: 'POST', body: JSON.stringify(body) }),
  updateWorkflow: (id: string, body: { name: string; description?: string; nodes: WorkflowNodeSpec[] }) =>
    req<WorkflowTemplate>(`/api/workflows/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteWorkflow: (id: string) =>
    req<{ deleted: boolean }>(`/api/workflows/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  // Tasks & Runs
  listTasks: (projectId?: string) =>
    req<{ tasks: Task[] }>(projectId ? `/api/tasks?projectId=${encodeURIComponent(projectId)}` : '/api/tasks'),
  createTask: (body: {
    projectId: string
    assigneeId?: string
    stageOwners?: StageOwners
    title?: string
    businessSymptom: string
    specMarkdown?: string
    seedAsDraft?: boolean
    externalRef?: { adapter: string; externalId?: string; externalKey?: string; url?: string }
    clarifyModelAlias?: string
    workflowTemplateId?: string
    workspaceMode?: WorkspaceMode
    workspacePath?: string
    worktreeBranch?: string
    autoStart?: boolean
  }) => req<{ task: Task; run: Run }>('/api/tasks', { method: 'POST', body: JSON.stringify(body) }),
  getTask: (id: string) => req<{ task: Task; runs: Run[]; assignmentEvents: TaskAssignmentEvent[] }>(`/api/tasks/${encodeURIComponent(id)}`),
  assignTask: (id: string, body: { assigneeId?: string; setAssignee?: boolean; stageKey?: StageKey; stageOwners?: StageOwners; note?: string }) =>
    req<{ task: Task; assignmentEvents: TaskAssignmentEvent[] }>(`/api/tasks/${encodeURIComponent(id)}/assign`, {
      method: 'POST', body: JSON.stringify(body),
    }),
  deleteTask: (id: string) =>
    req<{ deleted: boolean }>(`/api/tasks/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  getRun: (id: string) => req<RunDetailResponse>(`/api/runs/${encodeURIComponent(id)}`),
  getRunWorkbench: (id: string) =>
    req<Omit<RunDetailResponse, 'events'> & { eventCursor: string }>(`/api/runs/${encodeURIComponent(id)}?view=workbench`),
  getAttemptEvents: (id: string, signal: AbortSignal) =>
    req<{ events: AttemptEvent[] }>(`/api/attempts/${encodeURIComponent(id)}/events`, { signal }),
  getWorkspaceState: (id: string, signal: AbortSignal) =>
    req<import('./types').WorkspaceState>(`/api/runs/${encodeURIComponent(id)}/workspace-state`, { signal }),
  getRunDiff: (id: string) => req<RunDiffResponse>(`/api/runs/${encodeURIComponent(id)}/diff`),
  stopRun: (runId: string) =>
    req<{ stopped: boolean }>(`/api/runs/${encodeURIComponent(runId)}/stop`, { method: 'POST' }),
  switchQueuedRunToWorktree: (runId: string) =>
    req<{ accepted: boolean; run: Run }>(
      `/api/runs/${encodeURIComponent(runId)}/switch-worktree`,
      { method: 'POST' },
    ),
  takeoverRun: (runId: string, body?: { reason?: string }) =>
    req<{ run: Run; takeover: HumanTakeoverState; wasRunning: boolean }>(
      `/api/runs/${encodeURIComponent(runId)}/takeover`,
      { method: 'POST', body: JSON.stringify(body ?? {}) },
    ),
  handbackRun: (
    runId: string,
    body?: { mode?: 'resubmit' | 'continue_agent'; note?: string; planNodeKey?: string; async?: boolean },
  ) =>
    req<{
      run: Run
      mode: string
      action: string
      changedRepos?: string[]
      targetStep?: string
      targetNode?: string
    }>(`/api/runs/${encodeURIComponent(runId)}/handback`, {
      method: 'POST',
      body: JSON.stringify({ async: true, ...(body ?? {}) }),
    }),
  steerRun: (
    runId: string,
    body: { instruction: string; planNodeKey?: string; stepKey?: string; async?: boolean },
  ) =>
    req<{
      run: Run
      wasRunning: boolean
      targetNode?: string
      targetStep?: string
    }>(`/api/runs/${encodeURIComponent(runId)}/steer`, {
      method: 'POST',
      body: JSON.stringify({ async: true, ...body }),
    }),
  openWorkspace: (
    runId: string,
    body: { tool: 'finder' | 'vscode' | 'cursor' | 'terminal'; repoKey?: string },
  ) =>
    req<{ opened: boolean; tool: string; path: string }>(
      `/api/runs/${encodeURIComponent(runId)}/open-workspace`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  mintContextToken: (runId: string) =>
    req<ContextTokenResponse>(`/api/runs/${encodeURIComponent(runId)}/context-token`, {
      method: 'POST',
      body: '{}',
    }),
  switchRunWorkflow: (runId: string, workflowTemplateId: string) =>
    req<Run>(`/api/runs/${encodeURIComponent(runId)}/workflow`, {
      method: 'PATCH',
      body: JSON.stringify({ workflowTemplateId }),
    }),
  skipStage: (
    runId: string,
    stageKey: StageKey,
    body?: { reason?: string; autoAdvance?: boolean; async?: boolean },
  ) =>
    req<{
      skipped: boolean
      stageKey: StageKey
      nextStageKey?: StageKey
      nextStarted: boolean
      reason?: string
    }>(`/api/runs/${encodeURIComponent(runId)}/stages/${encodeURIComponent(stageKey)}/skip`, {
      method: 'POST',
      body: JSON.stringify(body ?? {}),
    }),
  triggerDistill: (runId: string, body?: { async?: boolean }) =>
    req<{
      accepted?: boolean
      status: 'running' | 'succeeded' | 'failed'
      attemptId?: string
      candidateCount?: number
      errorMessage?: string
      alreadyRunning?: boolean
      alreadySucceeded?: boolean
    }>(`/api/runs/${encodeURIComponent(runId)}/distill`, {
      method: 'POST',
      body: JSON.stringify(body ?? {}),
    }),
  advanceRun: (
    runId: string,
    body: {
      expectedAttemptId?: string
      modelAlias?: string
      promptOverride?: string
      workspaceMode?: WorkspaceMode
      workspacePath?: string
      useWorktree?: boolean
      disableWorktree?: boolean
      async?: boolean
    },
  ) =>
    req<{ accepted?: boolean; targetNodeKey?: string; runDeliveryPipeline?: boolean }>(
      `/api/runs/${encodeURIComponent(runId)}/advance`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    ),
  returnCheckToImplement: (
    runId: string,
    checkNodeKey: string,
    body: { promptOverride?: string; modelAlias?: string; async?: boolean },
  ) =>
    req<{ accepted?: boolean; targetNodeKey?: string }>(
      `/api/runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(checkNodeKey)}/return-to-implement`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    ),
  replyStage: (
    runId: string,
    nodeKey: string,
    body: {
      message: string
      expectedAttemptId?: string
      modelAlias?: string
      reopenClarify?: boolean
      async?: boolean
    },
  ) =>
    req(`/api/runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeKey)}/reply`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  confirmStage: (
    runId: string,
    nodeKey: string,
    body: {
      expectedAttemptId?: string
      confirmedAcIds?: string[]
      nextAssigneeId?: string
      handoffNote?: string
      addAcs?: Partial<AcceptanceCriterion>[]
      addDecisions?: { questionId?: string; prompt: string; answer: string }[]
      executionPlan?: ExecutionPlan
      workspaceMode?: WorkspaceMode
      workspacePath?: string
      useWorktree?: boolean
      disableWorktree?: boolean
      promptOverride?: string
      modelAlias?: string
      autoAdvance?: boolean
      async?: boolean
    },
  ) =>
    req(`/api/runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeKey)}/confirm`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  retryNode: (
    runId: string,
    nodeKey: string,
    body: {
      mode: 'retry_single' | 'replay_from'
      modelAlias?: string
      promptOverride?: string
      async?: boolean
    },
  ) =>
    req(`/api/runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeKey)}/retry`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  retryStageStep: (
    runId: string,
    stageKey: StageKey,
    stepKey: string,
    body: {
      planNodeKey?: string
      cascade?: boolean
      modelAlias?: string
      promptOverride?: string
      latestCheckCommands?: string[]
      async?: boolean
    },
  ) => {
    const action = body.latestCheckCommands ? 'retry-latest-check' : 'retry'
    return req(
      `/api/runs/${encodeURIComponent(runId)}/stages/${encodeURIComponent(stageKey)}/steps/${encodeURIComponent(stepKey)}/${action}`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    )
  },
  waiveStageStep: (
    runId: string,
    stageKey: StageKey,
    stepKey: string,
    body: {
      planNodeKey?: string
      expectedAttemptId: string
      decisionMode?: 'accept_non_blocking' | 'waive'
      reason: string
      waivedBy?: string
      async?: boolean
    },
  ) =>
    req<{
      accepted?: boolean
      alreadyWaived?: boolean
      continued?: boolean
      attempt?: NodeAttempt
    }>(
      `/api/runs/${encodeURIComponent(runId)}/stages/${encodeURIComponent(stageKey)}/steps/${encodeURIComponent(stepKey)}/waive`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    ),
  reworkStage: (
    runId: string,
    stageKey: StageKey,
    body: {
      reason?: string
      modelAlias?: string
      promptOverride?: string
      async?: boolean
    },
  ) =>
    req(`/api/runs/${encodeURIComponent(runId)}/stages/${encodeURIComponent(stageKey)}/rework`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  signalPlanNode: (
    runId: string,
    nodeKey: string,
    body: {
      decision: 'approve' | 'reject'
      comment?: string
      selectedOption?: string
      autoAdvance?: boolean
      async?: boolean
    },
  ) =>
    req<StagePlanNode>(
      `/api/runs/${encodeURIComponent(runId)}/plan-nodes/${encodeURIComponent(nodeKey)}/signal`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    ),
  retryPlanNode: (
    runId: string,
    stageKey: StageKey,
    nodeKey: string,
    body: {
      cascade?: boolean
      modelAlias?: string
      promptOverride?: string
      async?: boolean
    },
  ) =>
    req(`/api/runs/${encodeURIComponent(runId)}/stages/${encodeURIComponent(stageKey)}/plan-nodes/${encodeURIComponent(nodeKey)}/retry`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  resolveHumanGate: (
    gateId: string,
    answers: Record<string, string>,
    addAcs?: Partial<AcceptanceCriterion>[],
    confirmedAcIds?: string[],
  ) =>
    req(`/api/human-gates/${encodeURIComponent(gateId)}/resolve`, {
      method: 'POST',
      body: JSON.stringify({ answers, addAcs, confirmedAcIds }),
    }),
  updateAgreement: (
    taskId: string,
    body: {
      summary?: string
      addAcs?: Partial<AcceptanceCriterion>[]
    },
  ) =>
    req<Task>(`/api/tasks/${encodeURIComponent(taskId)}/agreement`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  decideAcceptance: (
    taskId: string,
    body: {
      deliveryReceiptId: string
      outcome: 'accepted' | 'rejected'
      reason?: string
      targetReworkNode?: string
      reworkNodeKeys?: string[]
      confirmedAcIds?: string[]
      confirmAllAcs?: boolean
      confirmedManualItems?: string[]
      confirmAllManualItems?: boolean
      autoStartRework?: boolean
    },
  ) =>
    req(`/api/tasks/${encodeURIComponent(taskId)}/accept`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  // Statistics & Observability
  getAnalytics: (projectId?: string, grain: AnalyticsGrain = 'all', days?: number) => {
    const qs = new URLSearchParams()
    if (projectId) qs.set('projectId', projectId)
    if (grain) qs.set('grain', grain)
    if (days !== undefined && days > 0) qs.set('days', String(days))
    const q = qs.toString()
    return req<AnalyticsResponse>(q ? `/api/analytics?${q}` : '/api/analytics')
  },

  // Agents
  listAgents: (projectId?: string) =>
    req<{ agents: Agent[] }>(
      projectId ? `/api/agents?projectId=${encodeURIComponent(projectId)}` : '/api/agents',
    ),
  createAgent: (body: Partial<Agent>) =>
    req<Agent>('/api/agents', { method: 'POST', body: JSON.stringify(body) }),
  updateAgent: (id: string, body: Partial<Agent>) =>
    req<Agent>(`/api/agents/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteAgent: (id: string) =>
    req<{ deleted: boolean }>(`/api/agents/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  // Platform Copilot Chat
  listChatSessions: (projectId?: string) =>
    req<{ sessions: ChatSession[] }>(
      projectId ? `/api/chat/sessions?projectId=${encodeURIComponent(projectId)}` : '/api/chat/sessions',
    ),
  createChatSession: (body: { projectId: string; title?: string; modelAlias?: string; agentId?: string }) =>
    req<ChatSession>('/api/chat/sessions', { method: 'POST', body: JSON.stringify(body) }),
  getChatSession: (id: string) => req<ChatSessionDetail>(`/api/chat/sessions/${encodeURIComponent(id)}`),
  updateChatSession: (id: string, body: { title?: string; pinned?: boolean; modelAlias?: string; agentId?: string }) =>
    req<ChatSession>(`/api/chat/sessions/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  deleteChatSession: (id: string) =>
    req<{ deleted: boolean }>(`/api/chat/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  sendChatMessage: (
    sessionId: string,
    body: {
      content: string
      provider?: string
      model?: string
      thinkingLevel?: string
      workspacePath?: string
      allowPlatformTools?: boolean
      modelAlias?: string
      agentId?: string
      async?: boolean
    },
  ) =>
    req<{ session: ChatSession; userMessage: ChatMessage; assistantMessage: ChatMessage }>(
      `/api/chat/sessions/${encodeURIComponent(sessionId)}/messages`,
      { method: 'POST', body: JSON.stringify(body) },
    ),
  deleteChatMessage: (sessionId: string, msgId: string) =>
    req<{ deleted: boolean }>(
      `/api/chat/sessions/${encodeURIComponent(sessionId)}/messages/${encodeURIComponent(msgId)}`,
      { method: 'DELETE' },
    ),
  regenerateChatMessage: (
    sessionId: string,
    body: {
      messageId?: string
      provider?: string
      model?: string
      thinkingLevel?: string
      allowPlatformTools?: boolean
      modelAlias?: string
      agentId?: string
      async?: boolean
    },
  ) =>
    req<ChatMessage>(`/api/chat/sessions/${encodeURIComponent(sessionId)}/regenerate`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  stopChatSession: (sessionId: string) =>
    req<{ stopped: boolean }>(`/api/chat/sessions/${encodeURIComponent(sessionId)}/stop`, { method: 'POST' }),
  promoteChatSession: (
    sessionId: string,
    body?: { title?: string; workflowTemplateId?: string; autoStart?: boolean },
  ) =>
    req<{ task: Task; run: Run; session: ChatSession }>(
      `/api/chat/sessions/${encodeURIComponent(sessionId)}/promote`,
      { method: 'POST', body: JSON.stringify(body ?? { autoStart: true }) },
    ),

  // Knowledge Center
  listKnowledge: (params?: {
    scope?: 'all' | 'effective' | 'project' | 'team'
    projectId?: string
    status?: KnowledgeStatus | KnowledgeStatus[]
    kind?: KnowledgeKind | KnowledgeKind[]
    tag?: string | string[]
    q?: string
  }) => req<{ items: KnowledgeItem[] }>(`/api/knowledge${knowledgeQuery(params)}`),
  getKnowledge: (id: string) => req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}`),
  searchKnowledge: (params: { projectId?: string; q: string; kind?: KnowledgeKind; limit?: number }) =>
    req<{ items: KnowledgeSearchResult[] }>(`/api/knowledge/search${knowledgeQuery(params)}`),
  listKnowledgeAccessLogs: (params?: {
    projectId?: string; runId?: string; taskId?: string; itemId?: string; action?: string; limit?: number
  }) => req<{ logs: KnowledgeAccessLog[] }>(`/api/knowledge/access-logs${knowledgeQuery(params)}`),
  getKnowledgeHealth: (params?: { projectId?: string; days?: number }) =>
    req<KnowledgeHealthSummary>(`/api/knowledge/health${knowledgeQuery(params)}`),
  createKnowledge: (body: KnowledgePatch) =>
    req<KnowledgeItem>('/api/knowledge', { method: 'POST', body: JSON.stringify(body) }),
  updateKnowledge: (id: string, body: KnowledgePatch) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(body) }),
  adoptKnowledge: (id: string, patch?: KnowledgePatch) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/adopt`, { method: 'POST', body: JSON.stringify(patch ?? {}) }),
  rejectKnowledge: (id: string, reason?: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/reject`, { method: 'POST', body: JSON.stringify({ reason }) }),
  confirmKnowledge: (id: string, patch?: KnowledgePatch) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/confirm`, { method: 'POST', body: JSON.stringify(patch ?? {}) }),
  deprecateKnowledge: (id: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/deprecate`, { method: 'POST' }),
  reactivateKnowledge: (id: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/reactivate`, { method: 'POST' }),
  dismissKnowledge: (id: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/dismiss`, { method: 'POST' }),
  flagKnowledgeFeedback: (id: string, reason: 'outdated' | 'conflict' | 'irrelevant', detail = '') =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/feedback`, {
      method: 'POST', body: JSON.stringify({ reason, detail }),
    }),
  promoteKnowledgeToRule: (id: string, body: {
    projectId?: string; name?: string; slug?: string; description?: string; content?: string; deprecateSource?: boolean
  }) => req<{ item: KnowledgeItem; ruleAsset: HarnessAsset }>(`/api/knowledge/${encodeURIComponent(id)}/promote-rule`, {
    method: 'POST', body: JSON.stringify(body),
  }),

  // Harness Assets & Bindings (Rules & Skills)
  listHarnessAssets: (params?: {
    scope?: 'all' | 'team' | 'project'
    projectId?: string
    kind?: HarnessKind | ''
    includeArchived?: boolean
  }) => {
    const q = new URLSearchParams()
    if (params?.scope) q.set('scope', params.scope)
    if (params?.projectId) q.set('projectId', params.projectId)
    if (params?.kind) q.set('kind', params.kind)
    if (params?.includeArchived) q.set('includeArchived', '1')
    const qs = q.toString()
    return req<{ assets: HarnessAsset[] }>(qs ? `/api/harness/assets?${qs}` : '/api/harness/assets')
  },
  createHarnessAsset: (input: {
    projectId: string
    kind: HarnessKind
    slug?: string
    name: string
    description?: string
    bundle?: HarnessBundle
    content?: string
  }) =>
    req<HarnessAsset>('/api/harness/assets', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  getHarnessAsset: (id: string) =>
    req<HarnessAssetDetailResponse>(`/api/harness/assets/${encodeURIComponent(id)}`),
  updateHarnessDraft: (
    id: string,
    input: {
      name?: string
      description?: string
      slug?: string
      bundle?: HarnessBundle
      content?: string
    },
  ) =>
    req<HarnessAsset>(`/api/harness/assets/${encodeURIComponent(id)}/draft`, {
      method: 'PUT',
      body: JSON.stringify(input),
    }),
  publishHarnessAsset: (id: string, releaseNote?: string) =>
    req<HarnessPublishResponse>(`/api/harness/assets/${encodeURIComponent(id)}/publish`, {
      method: 'POST',
      body: JSON.stringify({ releaseNote: releaseNote ?? '' }),
    }),
  archiveHarnessAsset: (id: string) =>
    req<{ asset: HarnessAsset }>(`/api/harness/assets/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  previewHarnessImport: (projectId: string, items: MarkdownImportItem[]) =>
    req<{ items: MarkdownImportPreviewItem[] }>('/api/harness/import/preview', {
      method: 'POST',
      body: JSON.stringify({ projectId, items }),
    }),
  applyHarnessImport: (projectId: string, items: MarkdownImportDecision[]) =>
    req<{ assets: HarnessAsset[] }>('/api/harness/import/apply', {
      method: 'POST',
      body: JSON.stringify({ projectId, items }),
    }),
  previewHarnessZipImport: async (projectId: string, file: File) => {
    const form = new FormData()
    form.set('projectId', projectId)
    form.set('file', file)
    return req<{ items: BundleImportPreviewItem[] }>('/api/harness/import/zip/preview', {
      method: 'POST',
      body: form,
    })
  },
  previewHarnessDirImport: (projectId: string, dirPath: string) =>
    req<{ items: BundleImportPreviewItem[] }>('/api/harness/import/dir/preview', {
      method: 'POST',
      body: JSON.stringify({ projectId, dirPath }),
    }),
  applyHarnessBundleImport: (projectId: string, items: BundleImportDecision[]) =>
    req<{ assets: HarnessAsset[] }>('/api/harness/import/bundle/apply', {
      method: 'POST',
      body: JSON.stringify({ projectId, items }),
    }),
  listHarnessBindings: (params?: {
    projectId?: string
    includeTeamDefaults?: boolean
    assetId?: string
  }) => {
    const q = new URLSearchParams()
    if (params?.projectId) q.set('projectId', params.projectId)
    if (params?.includeTeamDefaults !== undefined) {
      q.set('includeTeamDefaults', params.includeTeamDefaults ? '1' : '0')
    }
    if (params?.assetId) q.set('assetId', params.assetId)
    const qs = q.toString()
    return req<{ bindings: HarnessBinding[] }>(qs ? `/api/harness/bindings?${qs}` : '/api/harness/bindings')
  },
  createHarnessBinding: (input: {
    projectId: string
    assetId: string
    repoKey?: string
    stageKey?: StageKey | ''
    sopKey?: string
    stepKey?: string
    mode?: HarnessBindingMode
    replacesAssetId?: string
  }) =>
    req<HarnessBinding>('/api/harness/bindings', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  deleteHarnessBinding: (id: string) =>
    req<{ deleted: boolean; id: string }>(`/api/harness/bindings/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  resolveHarness: (params: {
    projectId: string
    repoKey?: string
    stageKey?: StageKey | ''
    sopKey?: string
    stepKey?: string
    noCodeAccess?: boolean
  }) => {
    const q = new URLSearchParams()
    if (params.projectId) q.set('projectId', params.projectId)
    if (params.repoKey) q.set('repoKey', params.repoKey)
    if (params.stageKey) q.set('stageKey', params.stageKey)
    if (params.sopKey) q.set('sopKey', params.sopKey)
    if (params.stepKey) q.set('stepKey', params.stepKey)
    if (params.noCodeAccess) q.set('noCodeAccess', '1')
    return req<HarnessStepSnapshot>(`/api/harness/resolve?${q.toString()}`)
  },
}
