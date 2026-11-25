export interface ModelSpec {
  provider: string
  model: string
  sandboxMode?: string
  permissionMode?: string
}

export interface Project {
  id: string
  name: string
  description?: string
  repoPath: string
  defaultWorkflowId: string
  defaultModelAlias: string
  modelAliases?: Record<string, ModelSpec>
  previewUrlTemplate?: string
  createdAt: string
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
  userStories?: string[]
  scope?: string[]
  outOfScope?: string[]
  acs?: AcceptanceCriterion[]
  openAssumptions?: string[]
  upstreamSamples?: string[]
  decisions?: DecisionRecord[]
}

export interface Task {
  id: string
  projectId: string
  title: string
  businessSymptom: string
  agreementVersion: number
  agreement: WorkAgreement
  status: string
  createdAt: string
  readyForAcceptAt?: string
  acceptedAt?: string
  updatedAt: string
}

export interface WorkflowNodeSpec {
  key: string
  name: string
  kind: string
  handoff: string
  modelAlias?: string
  gateTool?: string
}

export interface WorkflowTemplate {
  id: string
  name: string
  description?: string
  builtIn: boolean
  nodes: WorkflowNodeSpec[]
}

export interface Run {
  id: string
  taskId: string
  projectId: string
  workflowTemplateId: string
  templateSnapshot: WorkflowTemplate
  workspacePath: string
  worktreeBranch?: string
  currentHeadCommit?: string
  status: string
  createdAt: string
}

export interface NodeActivation {
  id: string
  runId: string
  nodeKey: string
  branchKey: string
  round: number
  status: string
  triggeredBy: string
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
  commandResults?: CheckerCommandResult[]
  diffFindings?: DiffFinding[]
  manualConfirmItems?: string[]
  skippedChecks?: string[]
  ranAt?: string
}

export interface ClarifyDraftPayload {
  verdict?: string
  assistant_reply?: string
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
  summary?: string
  technical_boundaries?: string[]
  product_conflicts?: ProductConflict[]
  upstream_samples?: string[]
  steps?: PlanStep[]
  adversarial_self_review?: string[]
  questions?: DecisionQuestion[]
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
}

export interface SecurityRedlineCheck {
  ruleId: string
  name: string
  passed: boolean
  details?: string
}

export interface DeliveryReceipt {
  id: string
  taskId: string
  runId: string
  attemptId?: string
  agreementVersion: number
  headCommit?: string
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
  stale: boolean
  staleReason?: string
  createdAt: string
}

export interface ContextReceipt {
  id: string
  nodeKey: string
  injectedItems: { knowledgeItemId: string; version: number; title: string; kind: string }[]
  createdAt: string
}

export interface KnowledgeItem {
  id: string
  projectId: string
  repo?: string
  kind: string
  title: string
  content: string
  evidenceAnchor: string
  confidence: number
  ttlDays: number
  status: string
  version: number
}

export interface RunDetailResponse {
  run: Run
  task: Task
  activations: NodeActivation[]
  attempts: NodeAttempt[]
  humanGates: HumanGate[]
  deliveryReceipts: DeliveryReceipt[]
  acceptanceDecisions?: AcceptanceDecision[]
  contextReceipts: ContextReceipt[]
  events: AttemptEvent[]
  workspaceState?: WorkspaceState
}
