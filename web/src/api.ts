import type {
  AcceptanceCriterion,
  KnowledgeItem,
  Project,
  Run,
  RunDetailResponse,
  Task,
  WorkflowTemplate,
} from './types'

async function req<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json', ...(init?.headers ?? {}) },
    ...init,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    throw new Error(data.error || `HTTP ${res.status}`)
  }
  return data as T
}

export const api = {
  listProjects: () => req<{ projects: Project[] }>('/api/projects'),
  createProject: (body: Partial<Project>) =>
    req<Project>('/api/projects', { method: 'POST', body: JSON.stringify(body) }),
  updateProject: (id: string, body: { name?: string; description?: string; repoPath?: string; previewUrlTemplate?: string }) =>
    req<Project>(`/api/projects/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) }),
  listWorkflows: () => req<{ workflows: WorkflowTemplate[] }>('/api/workflows'),
  listTasks: (projectId?: string) =>
    req<{ tasks: Task[] }>(projectId ? `/api/tasks?projectId=${encodeURIComponent(projectId)}` : '/api/tasks'),
  createTask: (body: {
    projectId: string
    title?: string
    businessSymptom: string
    clarifyModelAlias?: string
    workflowTemplateId?: string
    workspacePath?: string
    worktreeBranch?: string
    autoStart?: boolean
  }) => req<{ task: Task; run: Run }>('/api/tasks', { method: 'POST', body: JSON.stringify(body) }),
  getTask: (id: string) =>
    req<{ task: Task; runs: Run[] }>(`/api/tasks/${encodeURIComponent(id)}`),
  getRun: (id: string) => req<RunDetailResponse>(`/api/runs/${encodeURIComponent(id)}`),
  advanceRun: (
    runId: string,
    body: {
      expectedAttemptId?: string
      modelAlias?: string
      promptOverride?: string
      useWorktree?: boolean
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
      addAcs?: Partial<AcceptanceCriterion>[]
      useWorktree?: boolean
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
      autoStartRework?: boolean
    },
  ) =>
    req(`/api/tasks/${encodeURIComponent(taskId)}/accept`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  listKnowledge: (projectId?: string) =>
    req<{ items: KnowledgeItem[] }>(
      projectId ? `/api/knowledge?projectId=${encodeURIComponent(projectId)}` : '/api/knowledge',
    ),
  adoptKnowledge: (id: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/adopt`, { method: 'POST' }),
  dismissKnowledge: (id: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/dismiss`, { method: 'POST' }),
  flagKnowledgeFeedback: (id: string, reason: 'outdated' | 'conflict' | 'irrelevant', detail: string) =>
    req<KnowledgeItem>(`/api/knowledge/${encodeURIComponent(id)}/feedback`, {
      method: 'POST',
      body: JSON.stringify({ reason, detail }),
    }),
}
