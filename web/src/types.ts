export type ThemeMode = 'system' | 'light' | 'dark'

export interface ModelSpec {
  provider: string
  model: string
  thinkingLevel?: string
  sandboxMode?: string
  permissionMode?: string
}

export interface ThinkingLevelOption {
  value: string
  label: string
  description?: string
}

export interface ModelThinkingCatalog {
  supportedLevels: ThinkingLevelOption[]
  defaultLevel?: string
}

export interface ProviderModelOption {
  id: string
  label: string
  isDefault?: boolean
  thinking?: ModelThinkingCatalog
}

export interface ProviderHealth {
  readOnlySupported?: boolean
  executable?: boolean
  hint?: string
  provider: string
  label: string
  binary: string
  available: boolean
  binaryPath?: string
  version?: string
  defaultModel?: string
  models?: ProviderModelOption[]
  thinkingLevels?: ThinkingLevelOption[]
}

export interface RunnerTokenInfo {
  tokenPrefix: string
  userId?: string
  label: string
  createdAt: string
  revokedAt?: string | null
}

export interface RunnerTokenCreateResponse {
  token: string
  tokenPrefix: string
  label: string
  serverUrl?: string
  command: string
}

export interface RunnerSummary {
  runnerId: string
  memberId: string
  memberName?: string
  hostname: string
  os?: string
  arch?: string
  providers: string[] | null
  providerDetails?: ProviderHealth[]
  repos: Record<string, string> | null
  shareNoCode: boolean
  online: boolean
  lastSeen: string
  activeCalls: number
}

export interface AliasOption {
  alias: string
  label: string
  spec: ModelSpec
  available: boolean
}

export interface AliasConfig {
  defaultAlias: string
  aliases: Record<string, ModelSpec>
}

export interface RuntimeProvidersResponse {
  providers: ProviderHealth[]
  aliases: AliasOption[]
  source?: 'runner' | 'local'
  runnerHostnames?: string[]
}

export interface ProjectRepo {
  name: string
  path: string
  role?: string
  primary?: boolean
}

export interface RepoGitStatus {
  name: string
  path: string
  role?: string
  primary?: boolean
  isGitRepo: boolean
  branch?: string
  headCommit?: string
  dirty: boolean
}

export type WorkspaceMode = 'local' | 'new_worktree' | 'existing_worktree'

export interface GitWorktreeInfo {
  path: string
  branch?: string
  headCommit?: string
  isMain: boolean
  bare?: boolean
  detached?: boolean
  locked?: boolean
  prunable?: boolean
}

export interface ProjectWorktreesResponse {
  repoPath: string
  isGitRepo: boolean
  worktrees: GitWorktreeInfo[]
}

export interface ProjectGitInfo {
  repoPath: string
  primaryRepo?: string
  isGitRepo: boolean
  branch?: string
  headCommit?: string
  dirty: boolean
  repos?: RepoGitStatus[]
}

export type UserRole = 'admin' | 'member'

export interface User {
  id: string
  username: string
  displayName: string
  email?: string
  role: UserRole
  title?: string
  disabled?: boolean
  createdAt: string
  updatedAt: string
}

export interface AuthStatusResponse {
  setupRequired: boolean
  authenticated: boolean
  user: User | null
}

export type StageOwners = Partial<Record<StageKey, string>>
export type AssignmentReason = 'task_created' | 'manual' | 'clarify_freeze' | 'plan_approve' | 'ready_for_accept' | 'acceptance_reject' | 'stage_rework'

export interface TaskAssignmentEvent {
  id: string
  taskId: string
  projectId: string
  stageKey?: StageKey
  fromAssigneeId?: string
  toAssigneeId?: string
  assignedById?: string
  reason: AssignmentReason
  note?: string
  createdAt: string
}

export type NotificationKind = 'task_assigned' | 'stage_handoff' | 'ready_for_accept' | 'acceptance_rejected'

export interface Notification {
  id: string
  userId: string
  taskId?: string
  projectId?: string
  kind: NotificationKind
  title: string
  body?: string
  actorId?: string
  readAt?: string
  createdAt: string
}

export interface Project {
  id: string
  name: string
  description?: string
  repoPath: string
  repos?: ProjectRepo[]
  defaultWorkflowId: string
  defaultModelAlias: string
  modelAliases?: Record<string, ModelSpec>
  previewUrlTemplate?: string
  implementMaxParallel?: number
  defaultStageOwners?: StageOwners
  createdAt: string
  updatedAt?: string
}

export interface AcceptanceCriterion {
  id: string
  text: string
  source: string
  confirmed: boolean
  addedInVersion: number
  updatedInVersion: number
}

export interface DecisionRecord {
  gateId?: string
  questionId: string
  prompt: string
  answer: string
  decidedAt: string
}

export interface WorkAgreement {
  version: number
  summary: string
  specMarkdown?: string
  userStories?: string[]
  scope?: string[]
  outOfScope?: string[]
  acs?: AcceptanceCriterion[]
  openAssumptions?: string[]
  upstreamSamples?: string[]
  decisions?: DecisionRecord[]
}

export interface ExternalRef {
  adapter: string
  externalId?: string
  externalKey?: string
  url?: string
}

export interface Task {
  id: string
  projectId: string
  title: string
  businessSymptom: string
  agreementVersion: number
  agreement: WorkAgreement
  status: string
  createdBy: string
  currentAssigneeId: string
  stageOwners?: StageOwners
  handoffNote: string
  externalRef?: ExternalRef
  createdAt: string
  readyForAcceptAt?: string
  acceptedAt?: string
  updatedAt: string
  // Enriched single-query fields from GET /api/tasks
  latestRunId?: string
  latestRunStatus?: string
  workflowTemplateId?: string
  workflowName?: string
  worktreeBranch?: string
  activeNodeKey?: string
  flowId?: string
  flowName?: string
  activeStageKey?: StageKey
  activeStageName?: string
  activeStageStatus?: string
  blockedStepName?: string
  distillStatus?: string
  distillCandidateCount?: number
  attemptCount?: number
}

export interface Agent {
  id: string
  projectId?: string
  name: string
  role?: string
  modelAlias?: string
  provider?: string
  model?: string
  thinkingLevel?: string
  systemPrompt?: string
  sandboxMode: 'read-only' | 'workspace-write' | string
  allowPlatformTools: boolean
  extraArgs?: string[]
  builtIn: boolean
  createdAt: string
  updatedAt: string
}

export interface WorkflowNodeSpec {
  key: string
  name: string
  kind: 'clarify' | 'plan' | 'implement' | 'check' | 'review' | 'accept' | 'distill' | 'custom' | string
  handoff: 'human' | 'agent' | 'checker' | 'sop' | 'parallel' | string
  agentId?: string
  provider?: string
  model?: string
  modelAlias?: string
  gateTool?: string
  promptTemplate?: string
  commands?: string[]
  canSkip?: boolean
  nextNodeKey?: string
  backNodeKey?: string
}

export interface WorkflowEdgeSpec {
  from: string
  to: string
  when?: string
}

export interface WorkflowTemplate {
  id: string
  projectId?: string
  name: string
  description?: string
  builtIn: boolean
  nodes: WorkflowNodeSpec[]
  edges?: WorkflowEdgeSpec[]
  createdAt?: string
  updatedAt?: string
}

export type StageKey = 'clarify' | 'plan' | 'implement' | 'accept'

export interface StageSpec {
  key: StageKey
  name: string
  requiresHumanGate?: boolean
  canSkip?: boolean
  backStageKey?: StageKey
}

export interface DeliveryFlow {
  id: string
  projectId?: string
  name: string
  description?: string
  builtIn: boolean
  stages: StageSpec[]
  distillAfterAccept: boolean
}

export type StepKind = 'agent' | 'check' | 'review'
export type StepOnFail = 'block'

export interface StepSpec {
  bindToCommit?: boolean
  key: string
  name: string
  kind: StepKind
  agentId?: string
  provider?: string
  model?: string
  modelAlias?: string
  gateTool?: string
  promptTemplate?: string
  timeoutMinutes?: number
  commands?: string[]
  onFail?: StepOnFail
}

export type PlanNodeKind = 'sub_sop' | 'checkpoint'
export type PlanNodeStatus =
  | 'pending'
  | 'running'
  | 'waiting_human'
  | 'succeeded'
  | 'failed'
  | 'skipped'
  | 'loop_exhausted'

export interface PlanForEachSpec {
  items?: unknown[]
  itemsExpr?: string
  maxItems?: number
}

export interface PlanLoopSpec {
  backTo: string
  until: string
  maxIterations?: number
}

export interface PlanCheckpointSpec {
  prompt: string
  options?: string[]
}

export interface PlanNodeSpec {
  id: string
  title: string
  kind?: PlanNodeKind
  sopKey?: string
  repoKey?: string
  objective?: string
  acIds?: string[]
  needs?: string[]
  when?: string
  continueOnFailure?: boolean
  forEach?: PlanForEachSpec
  loop?: PlanLoopSpec
  checkpoint?: PlanCheckpointSpec
}

export interface ExecutionPlan {
  version: number
  summary?: string
  maxParallel?: number
  nodes: PlanNodeSpec[]
}

export interface NodePassRecord {
  pass: number
  status: PlanNodeStatus
  output?: Record<string, unknown>
  summary?: string
  error?: string
  startedAt: string
  endedAt: string
}

export interface StagePlanNode {
  sourcePlanNodeId?: string
  id: string
  activationId: string
  runId: string
  stageKey: StageKey
  nodeKey: string
  parentNodeKey?: string
  itemIndex?: number
  itemKey?: string
  itemPayloadJson?: string
  spec: PlanNodeSpec
  batchIndex: number
  status: PlanNodeStatus
  passCount: number
  passHistory?: NodePassRecord[]
  outputJson?: string
  humanSignalJson?: string
  errorMessage?: string
  startedAt?: string
  finishedAt?: string
  createdAt: string
  updatedAt: string
}

export interface PlanNodeProgress {
  id: string
  nodeKey: string
  parentNodeKey?: string
  itemIndex?: number
  itemKey?: string
  title: string
  kind: PlanNodeKind
  sopKey?: string
  sopName?: string
  repoKey?: string
  objective?: string
  acIds?: string[]
  needs?: string[]
  batchIndex: number
  status: PlanNodeStatus
  passCount: number
  maxIterations?: number
  continueOnFailure?: boolean
  isForEachParent?: boolean
  isFinalGate?: boolean
  checkpoint?: PlanCheckpointSpec
  humanSignal?: Record<string, unknown>
  errorMessage?: string
  steps?: StepProgress[]
  startedAt?: string
  finishedAt?: string
}

export interface StageSOP {
  id: string
  projectId?: string
  stageKey: StageKey
  sopKey?: string
  whenToUse?: string
  targetRepo?: string
  name: string
  description?: string
  builtIn: boolean
  steps: StepSpec[]
  createdAt?: string
  updatedAt?: string
}

export interface ProjectStageSOPItem {
  stageKey: StageKey
  stageName: string
  sop: StageSOP
  isOverride: boolean
  defaultSop: StageSOP
  templates?: StageSOP[]
}

export interface StepWaiverSummary {
  decisionMode?: 'accept_non_blocking' | 'waive' | string
  reason: string
  waivedBy?: string
  waivedAt: string
  waivedAttemptId?: string
  waivedAttemptNumber?: number
  blockingIssues?: string[]
}

export interface StepProgress {
  key: string
  name: string
  kind: StepKind
  status: string
  gateVerdict?: string
  attemptCount: number
  latestAttemptId?: string
  modelAlias?: string
  resolvedProvider?: string
  resolvedModel?: string
  durationMs?: number
  errorMessage?: string
  stale?: boolean
  staleReason?: string
  effectiveReworkCount?: number
  priorResolvedCount?: number
  priorTotalCount?: number
  blockingIssueCount?: number
  needsArbitration?: boolean
  escalationReason?: string
  canWaive?: boolean
  waiveDisabledReason?: string
  waived?: boolean
  waiver?: StepWaiverSummary
}

export interface DistillProgress {
  status: 'not_started' | 'running' | 'succeeded' | 'failed' | string
  attemptId?: string
  candidateCount?: number
  errorMessage?: string
  durationMs?: number
}

export interface StageProgress {
  key: StageKey
  name: string
  status: string
  canSkip?: boolean
  activationId?: string
  round?: number
  triggeredBy?: string
  supportsSop: boolean
  sopId?: string
  sopName?: string
  activeStepKey?: string
  steps: StepProgress[]
  planNodes?: PlanNodeProgress[]
}

export interface RunProgress {
  flowId: string
  flowName: string
  distillAfterAccept: boolean
  activeStageKey?: StageKey
  activeStepKey?: string
  stages: StageProgress[]
  distill?: DistillProgress
}

export interface ImplementPayload {
  verdict?: string
  summary?: string
  escalation_reason?: string
  changed_files?: string[]
  found_but_untouched?: string[]
  verifiable_version?: string
  experience_entry?: string
}

export interface PriorIssueCheckItem {
  issue: string
  status: 'resolved' | 'unresolved' | 'regressed' | string
  evidence?: string
}

export interface ReviewBlockingItem {
  severity?: 'P0' | 'P1' | 'P2' | string
  origin?: 'plan_ac' | 'prior_unresolved' | 'inter_round_regression' | string
  file_line?: string
  summary?: string
  why_blocking?: string
}

export interface ReviewPayload {
  verdict?: string
  review_summary?: string
  escalation_reason?: string
  auto_escalated_from?: string
  decision_mode?: 'accept_non_blocking' | 'waive' | string
  ac_coverage?: ACVerificationItem[]
  security_checks?: SecurityRedlineCheck[]
  prior_issues_check?: PriorIssueCheckItem[]
  blocking_items?: ReviewBlockingItem[]
  blocking_issues?: string[]
  non_blocking_notes?: string[]
  found_but_untouched?: string[]
  waiver_reason?: string
  waived_by?: string
  waived_at?: string
  waived_attempt_id?: string
  waived_attempt_number?: number
  waived_blocking_issues?: string[]
}

export interface HumanTakeoverState {
  active: boolean
  takenOverAt: string
  takenOverBy?: string
  reason?: string
  prevStatus?: string
  preSnapshots?: Record<string, string>
}

export interface ContextTokenResponse {
  runId: string
  taskId: string
  projectId: string
  token: string
  maskedToken: string
  expiresAt: string
  apiBaseUrl: string
  command: string
  args: string[]
  mcpConfigJson: string
  claudeAddCmd: string
}

export interface Run {
  id: string
  taskId: string
  projectId: string
  runnerId?: string
  lastEventSeq?: number
  workflowTemplateId: string
  templateSnapshot: WorkflowTemplate
  flowSnapshot?: DeliveryFlow
  workspaceMode?: WorkspaceMode
  workspacePath: string
  worktreeBranch?: string
  baseCommit?: string
  currentHeadCommit?: string
  repoWorkspaces?: Record<string, { repoKey: string; repoPath: string; workspacePath: string; branch?: string; baseCommit?: string; headCommit?: string }>
  humanTakeover?: HumanTakeoverState
  status: string
  updatedAt?: string
  createdAt: string
}

export interface NodeActivation {
  id: string
  runId: string
  nodeKey: string
  stageKey?: StageKey
  branchKey: string
  round: number
  status: string
  triggeredBy: string
  sopSnapshot?: StageSOP
  subSopSnapshots?: Record<string, StageSOP>
}

export interface TokenUsage {
  inputTokens: number
  outputTokens: number
  cacheReadTokens?: number
  cacheWriteTokens?: number
  costUsdTicks?: number
}

export interface NodeAttempt {
  id: string
  activationId: string
  nodeKey: string
  stageKey?: StageKey
  planNodeId?: string
  stepKey?: string
  stepKind?: StepKind
  attemptNumber: number
  agreementVersion: number
  headCommit?: string
  modelAlias?: string
  resolvedProvider?: string
  resolvedModel?: string
  promptOverride?: string
  sessionId?: string
  status: string
  gateVerdict?: string
  gatePayloadJson?: string
  artifactsJson?: string
  errorMessage?: string
  gateRetryCount: number
  durationMs?: number
  usage?: Record<string, TokenUsage>
  stale: boolean
  staleReason?: string
  startedAt: string
  finishedAt?: string
}

export interface CheckerCommandResult {
  id: string
  name: string
  command: string
  exitCode: number
  passed: boolean
  required: boolean
  durationMs: number
  excerpt?: string
  stdout?: string
  stderr?: string
}

export interface DiffFinding {
  ruleId: string
  ruleName: string
  severity: 'block' | 'warn' | 'manual_confirm' | string
  file: string
  line?: number
  snippet?: string
  message: string
}

export interface CheckerReport {
  profileId: string
  baseRef?: string
  baseCommit?: string
  headCommit?: string
  diffScanned: boolean
  diffError?: string
  passed: boolean
  fixRound?: number
  changedFiles?: string[]
  repoChangedFiles?: Record<string, string[]>
  commandResults?: CheckerCommandResult[]
  diffFindings?: DiffFinding[]
  manualConfirmItems?: string[]
  skippedChecks?: string[]
  ranAt?: string
}

export interface DiffFileDetail {
  path: string
  status: 'added' | 'modified' | 'deleted' | 'renamed' | string
  additions: number
  deletions: number
  patch: string
  truncated?: boolean
}

export interface RepoDiffDetail {
  repoKey: string
  workspacePath: string
  branch?: string
  baseCommit?: string
  headCommit?: string
  isGitRepo: boolean
  reason?: string
  files: DiffFileDetail[]
}

export interface RunDiffResponse {
  isGitRepo: boolean
  reason?: string
  workspacePath: string
  branch?: string
  baseCommit?: string
  headCommit?: string
  files: DiffFileDetail[]
  repos?: RepoDiffDetail[]
}

export interface ClarifyDraftPayload {
  verdict?: string
  assistant_reply?: string
  draft_markdown?: string
  imported?: boolean
  fallback_parsed?: boolean
  restatement?: string
  user_stories?: string[]
  in_scope?: string[]
  out_of_scope?: string[]
  acs?: AcceptanceCriterion[]
  inferred_assumptions?: string[]
  questions?: DecisionQuestion[]
}

export interface ProductConflict {
  product_item: string
  technical_reality: string
  tradeoff_suggestion?: string
}

export interface PlanStep {
  title: string
  files?: string[]
  checkpoint?: string
}

export interface PlanPayload {
  verdict?: string
  assistant_reply?: string
  plan_markdown?: string
  fallback_parsed?: boolean
  summary?: string
  technical_boundaries?: string[]
  product_conflicts?: ProductConflict[]
  upstream_samples?: string[]
  steps?: PlanStep[]
  adversarial_self_review?: string[]
  execution_plan?: ExecutionPlan
  questions?: DecisionQuestion[]
}

export interface RepoWorkspaceState {
  repoKey: string
  workspacePath: string
  branch?: string
  currentSnapshot?: string
  currentSnapshotShort?: string
  dirty: boolean
  matchesLatestReceipt: boolean
  driftReason?: string
}

export interface WorkspaceState {
  isGitRepo: boolean
  workspacePath: string
  branch?: string
  currentSnapshot?: string
  currentSnapshotShort?: string
  dirty: boolean
  matchesLatestReceipt: boolean
  driftReason?: string
  repoStates?: RepoWorkspaceState[]
}

export interface AcceptanceDecision {
  id: string
  taskId: string
  runId: string
  deliveryReceiptId: string
  agreementVersion: number
  headCommit?: string
  outcome: 'accepted' | 'rejected'
  reason?: string
  targetReworkNode?: string
  decidedBy?: string
  decidedByUserId?: string
  confirmedAcIds?: string[]
  confirmedManualItems?: string[]
  createdAt: string
}

export interface AttemptEvent {
  id: string
  attemptId: string
  runId: string
  seq: number
  type: string
  payloadJson: string
  createdAt: string
}

export interface DecisionQuestion {
  id: string
  kind: 'choice' | 'open'
  prompt: string
  required: boolean
  options?: string[]
  recommended?: string
  answer?: string
}

export interface HumanGate {
  attemptId?: string
  id: string
  taskId: string
  runId: string
  nodeKey: string
  title: string
  summary?: string
  questions: DecisionQuestion[]
  status: string
  resolvedAt?: string
}

export interface ACVerificationItem {
  acId: string
  text: string
  status: 'verified' | 'pending_verification' | 'failed' | 'stale'
  evidence?: string
  verifiedInVersion?: number
  packageResults?: {
    planNodeKey?: string
    planNodeTitle?: string
    repoKey?: string
    status?: ACVerificationItem['status']
    evidence?: string
  }[]
}

export interface SecurityRedlineCheck {
  ruleId: string
  name: string
  passed: boolean
  details?: string
}

export interface WaivedReviewRecord {
  planNodeKey?: string
  planNodeTitle?: string
  stepKey: string
  stepName?: string
  decisionMode?: 'accept_non_blocking' | 'waive' | string
  waivedAttemptId: string
  waivedAttemptNumber?: number
  reason: string
  waivedBy?: string
  waivedAt: string
  blockingIssues?: string[]
  headCommit?: string
  agreementVersion?: number
}

export interface DeliveryReceipt {
  id: string
  taskId: string
  runId: string
  attemptId?: string
  agreementVersion: number
  headCommit?: string
  repoSnapshots?: Record<string, string>
  verifiableVersion: string
  experienceEntry: string
  reviewSummary: string
  changeScope?: string[]
  checkerResultsJson?: string
  checkerPassed: boolean
  acCoverage?: ACVerificationItem[]
  securityChecks?: SecurityRedlineCheck[]
  foundButUntouched?: string[]
  manualConfirmItems?: string[]
  waivedReviews?: WaivedReviewRecord[]
  stale: boolean
  staleReason?: string
  createdAt: string
}

export interface ContextReceipt {
  id: string
  attemptId?: string
  nodeKey: string
  injectedItems?: { knowledgeItemId: string; version: number; title: string; kind: string }[]
  searchedQueries?: { query: string; hitCount: number }[]
  readItems?: { knowledgeItemId: string; version: number; title: string; kind: string; scope: string }[]
  flaggedItems?: { knowledgeItemId: string; reason: string; detail?: string; source?: 'mcp_flag' | 'gate_feedback' | string }[]
  createdAt: string
}

export type KnowledgeKind = 'product' | 'solution' | 'technical' | 'convention' | 'pitfall' | 'reference'
export type KnowledgeStatus = 'candidate' | 'active' | 'needs_review' | 'deprecated' | 'rejected'

export interface KnowledgeItem {
  id: string
  projectId: string
  kind: KnowledgeKind
  title: string
  content: string
  evidenceAnchor: string
  confidence: number
  ttlDays: number
  status: KnowledgeStatus
  version: number
  tags?: string[]
  sourceType: string
  sourceTaskId?: string
  sourceRunId?: string
  promotedRuleAssetId?: string
  flagReason?: string
  reviewedAt?: string
  negativeFeedbackCount?: number
  expiresAt?: string
  createdAt?: string
  updatedAt?: string
}

export interface KnowledgeSearchResult {
  id: string
  title: string
  kind: KnowledgeKind
  scope: string
  tags: string[]
  evidenceAnchor: string
  version: number
  matchedFields: string[]
}

export interface KnowledgeAccessLog {
  id: string
  projectId: string
  taskId?: string
  runId?: string
  attemptId?: string
  sessionId?: string
  nodeKey?: string
  actor: string
  action: string
  query?: string
  knowledgeItemId?: string
  knowledgeVersion?: number
  hitCount: number
  reason?: string
  createdAt: string
}

export interface KnowledgeHealthSummary {
  windowDays: number
  counts: {
    total: number
    teamCount: number
    projectCount: number
    active: number
    candidate: number
    needsReview: number
    deprecated: number
    rejected: number
    expiringSoon: number
    promotedToRuleCount: number
  }
  usage: {
    searchCount: number
    zeroHitSearchCount: number
    zeroHitRate: number
    readCount: number
    flagCount: number
    distinctItemsRead: number
    unusedActiveCount: number
  }
  topReadItems: { knowledgeItemId: string; title: string; count: number }[]
  topZeroHitQueries: { query: string; count: number }[]
  actionable: {
    pendingCandidates: KnowledgeItem[]
    needsReview: KnowledgeItem[]
    expiringSoon: KnowledgeItem[]
    unusedActive: KnowledgeItem[]
  }
}

export interface WorkspaceWaitState {
  waiting: boolean
  workspacePath: string
  canonicalPath?: string
  position: number
  holderRunId: string
  holderTaskId?: string
  holderTaskTitle?: string
  queuedAt: string
}

export interface RunDetailResponse {
  run: Run
  task: Task
  progress?: RunProgress
  activations: NodeActivation[]
  attempts: NodeAttempt[]
  planNodes?: StagePlanNode[]
  humanGates: HumanGate[]
  deliveryReceipts: DeliveryReceipt[]
  acceptanceDecisions?: AcceptanceDecision[]
  contextReceipts: ContextReceipt[]
  events: AttemptEvent[]
  workspaceState?: WorkspaceState
  eventCursor?: string
  workspaceWait?: WorkspaceWaitState | null
}

export interface PlatformAction {
  actionId: string
  status: 'completed' | 'failed' | 'pending_confirmation' | string
  entityType: 'project' | 'agent' | 'workflow' | 'task' | 'run' | 'knowledge' | string
  entityId?: string
  title: string
  action: string
  summary?: string
  linkTarget?: string
}

export interface AppEntityEvent {
  entityType: string
  id?: string
  projectId?: string
  action: string
  at?: string
}

export interface ChatSession {
  id: string
  projectId: string
  title: string
  pinned: boolean
  agentId?: string
  modelAlias: string
  cliProvider?: string
  cliSessionId?: string
  promotedTaskId?: string
  createdAt: string
  updatedAt: string
}

export interface ChatStep {
  id: string
  kind: 'thinking' | 'tool' | string
  tool?: string
  callId?: string
  inputSummary?: string
  outputSummary?: string
  status: 'running' | 'done' | 'error' | string
  durationMs?: number
  startedAt?: string
  action?: PlatformAction
}

export interface ChatMessage {
  id: string
  sessionId: string
  role: 'user' | 'assistant' | 'system' | string
  content: string
  steps?: ChatStep[]
  usage?: Record<string, TokenUsage>
  modelAlias?: string
  provider?: string
  model?: string
  status: 'running' | 'completed' | 'failed' | string
  errorMessage?: string
  durationMs?: number
  version?: number
  createdAt: string
}

export interface ChatSessionDetail {
  session: ChatSession
  messages: ChatMessage[]
  running: boolean
}

export interface ChatStreamEvent {
  sessionId: string
  messageId: string
  version?: number
  type: 'delta' | 'step' | 'done' | 'error'
  content?: string
  step?: ChatStep
  error?: string
}

export interface AnalyticsSummary {
  totalRuns: number
  activeRuns: number
  waitingRuns: number
  completedRuns: number
  failedRuns: number
  cancelledRuns: number
  uniqueTasks: number
  reworkedRuns: number
  totalTokens: number
  sopTokens: number
  chatTokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costUnknownRuns: number
  runsPerTask: number
  averageTokensPerRun: number
  toolCallsObserved: number
  toolCallsSucceeded: number
  toolCallsFailed: number
  toolSuccessRate: number
  humanInterventions: number
  coveredRuns: number
  coveredSucceededRuns: number
  automatedSucceededRuns: number
  averageHumanInterventions: number
  automationRate: number
  averageExecutionDurationMs: number
  p50ExecutionDurationMs: number
  p95ExecutionDurationMs: number
}

export interface AnalyticsTrendPoint {
  date: string
  runs: number
  tasks: number
  succeeded: number
  failed: number
  cancelled: number
  tokens: number
  sopTokens: number
  chatTokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costUnknownRuns: number
  chatSessions: number
  chatMessages: number
}

export interface AnalyticsBreakdown {
  key: string
  name: string
  runs: number
  tasks: number
  succeeded: number
  failed: number
  tokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costUnknownRuns: number
  durationMs: number
}

export interface AnalyticsFailureGroup {
  code: string
  nodeKeys: string[]
  count: number
  latestAt: string
}

export interface AnalyticsRunTrace {
  runId: string
  taskId: string
  taskTitle: string
  workflowTemplateId: string
  workflowName: string
  status: string
  createdAt: string
  completedAt?: string
  durationMs: number
  executionDurationMs: number
  tokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costKnown: boolean
  attemptCount: number
  staleAttempts: number
  reworkCount: number
  humanInterventions: number
  toolCallsSucceeded: number
  toolCallsFailed: number
  errorNodeKey?: string
  errorMessage?: string
}

export interface AnalyticsChatTrace {
  sessionId: string
  sessionTitle: string
  messageId: string
  promotedTaskId?: string
  provider?: string
  model?: string
  status: string
  createdAt: string
  durationMs: number
  tokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costKnown: boolean
  errorMessage?: string
}

export interface AnalyticsChatStats {
  sessions: number
  promotedTasks: number
  messages: number
  assistantMessages: number
  failedMessages: number
  tokens: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  costUsdTicks: number
  costUnknownMessages: number
  averageDurationMs: number
  models: AnalyticsBreakdown[]
  recent: AnalyticsChatTrace[]
}

export interface AnalyticsDeliveryItem {
  timeToReadyForAcceptMs?: number
  acceptanceWaitMs?: number
  taskId: string
  title: string
  status: string
  createdAt: string
  updatedAt: string
  readyForAcceptAt?: string
  acceptedAt?: string
  runCount: number
  latestRunId?: string
  latestRunStatus?: string
  workflowName?: string
  tokens: number
  costUsdTicks: number
  costKnown: boolean
  endToEndMs: number
  executionDurationMs: number
  reworkCount: number
  receiptCount: number
  staleReceiptCount: number
  decisionCount: number
  lastDecisionOutcome?: string
  lastDecisionAt?: string
  lastDecisionReason?: string
  accepted: boolean
}

export interface AnalyticsDeliveryStats {
  avgTimeToReadyForAcceptMs?: number
  p50TimeToReadyForAcceptMs?: number
  p95TimeToReadyForAcceptMs?: number
  avgAcceptanceWaitMs?: number
  p50AcceptanceWaitMs?: number
  p95AcceptanceWaitMs?: number
  breakpointBreakdown?: Record<string, number>
  breakpointCount?: number
  waiverCount?: number
  takeoverCount?: number
  totalTasks: number
  tasksWithRuns: number
  tasksWithReceipts: number
  tasksWithDecisions: number
  acceptedTasks: number
  readyForAcceptTasks: number
  rejectedTasks: number
  activeTasks: number
  receipts: number
  staleReceipts: number
  acceptanceDecisions: number
  acceptedDecisions: number
  rejectedDecisions: number
  averageEndToEndMs: number
  p50EndToEndMs: number
  p95EndToEndMs: number
  averageExecutionMs: number
  p50ExecutionMs: number
  p95ExecutionMs: number
  items: AnalyticsDeliveryItem[]
}

export type AnalyticsGrain = 'all' | 'day' | 'week' | 'month'

export interface AnalyticsCoverage {
  runsTotal: number
  runsWithUsage: number
  runsMissingUsage: number
  attemptsTotal: number
  attemptsWithUsage: number
  chatAssistantMessages: number
  chatMessagesWithUsage: number
  chatMessagesMissingUsage: number
  toolResultEvents: number
  humanGates: number
  costReportedRuns: number
}

export interface AnalyticsResponse {
  projectId: string
  grain: string
  generatedAt: string
  summary: AnalyticsSummary
  trend: AnalyticsTrendPoint[]
  workflows: AnalyticsBreakdown[]
  models: AnalyticsBreakdown[]
  nodes: AnalyticsBreakdown[]
  channels: AnalyticsBreakdown[]
  failures: AnalyticsFailureGroup[]
  runTraces: AnalyticsRunTrace[]
  chat: AnalyticsChatStats
  delivery: AnalyticsDeliveryStats
  coverage: AnalyticsCoverage
}

// ==========================================================================
// Team & Project Harness (Rules & Skills)
// ==========================================================================

export type HarnessKind = 'rule' | 'skill'
export type HarnessBindingMode = 'default' | 'pinned'

export interface HarnessFile {
  path: string
  content?: string
  base64Content?: string
  executable?: boolean
}

export interface HarnessBundle {
  files: HarnessFile[]
}

export interface HarnessAsset {
  id: string
  projectId: string
  kind: HarnessKind
  slug: string
  name: string
  description?: string
  draftBundle: HarnessBundle
  draftSha256: string
  publishedVersionId?: string
  publishedVersionNo?: number
  publishedSha256?: string
  hasUnpublishedChanges: boolean
  archivedAt?: string
  createdAt: string
  updatedAt: string
}

export interface HarnessVersion {
  id: string
  assetId: string
  versionNo: number
  contentSha256: string
  bundle: HarnessBundle
  releaseNote?: string
  publishedAt: string
}

export interface HarnessBinding {
  id: string
  projectId: string
  assetId: string
  repoKey?: string
  stageKey?: StageKey
  sopKey?: string
  stepKey?: string
  mode: HarnessBindingMode
  replacesAssetId?: string
  createdAt: string
  updatedAt: string
}

export interface HarnessAssetDetailResponse {
  asset: HarnessAsset
  versions: HarnessVersion[]
  bindings: HarnessBinding[]
}

export interface HarnessPublishResponse {
  asset: HarnessAsset
  version: HarnessVersion
  createdVersion: boolean
}

export interface HarnessResolvedItem {
  assetId: string
  versionId: string
  versionNo: number
  kind: HarnessKind
  slug: string
  name: string
  description?: string
  scopeProjectId?: string
  contentSha256: string
  mode: HarnessBindingMode
  bindingIds?: string[]
  sourceLabels?: string[]
  replacedAssetIds?: string[]
}

export interface HarnessConflict {
  kind: HarnessKind
  slug: string
  reason: string
  assetIds?: string[]
  sourceLabels?: string[]
}

export interface HarnessStepSnapshot {
  planNodeKey?: string
  stepKey: string
  repoKey?: string
  items?: HarnessResolvedItem[]
  conflicts?: HarnessConflict[]
}

export interface MarkdownImportItem {
  filename: string
  content: string
  kind?: HarnessKind
  slug?: string
  name?: string
  description?: string
}

export interface MarkdownImportPreviewItem {
  index: number
  filename: string
  kind: HarnessKind
  slug: string
  name: string
  description?: string
  content: string
  sha256?: string
  conflict: boolean
  existingAssetId?: string
  existingAssetName?: string
  validationError?: string
}

export interface MarkdownImportDecision extends MarkdownImportItem {
  action?: 'create' | 'update_draft' | 'copy' | 'skip'
}

export interface BundleImportPreviewItem {
  index: number
  sourceLabel: string
  kind: HarnessKind
  slug: string
  name: string
  description?: string
  bundle: HarnessBundle
  fileCount: number
  totalBytes: number
  sha256?: string
  conflict: boolean
  existingAssetId?: string
  existingAssetName?: string
  validationError?: string
}

export interface BundleImportDecision {
  sourceLabel?: string
  kind: HarnessKind
  slug: string
  name: string
  description?: string
  bundle: HarnessBundle
  action?: 'create' | 'update_draft' | 'copy' | 'skip'
}
