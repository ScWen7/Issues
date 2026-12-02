package repo

import (
	"context"
	"errors"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ErrNotFound is returned when a requested entity does not exist.
var ErrNotFound = errors.New("not found")

// KnowledgeFilter scopes queries for reusable knowledge items.
type KnowledgeFilter struct {
	Scope     string
	ProjectID string
	Kinds     []domain.KnowledgeKind
	Query     string
	Tags      []string
	Statuses  []domain.KnowledgeStatus
}

type KnowledgeAccessLogFilter struct {
	ProjectID       string
	RunID           string
	TaskID          string
	KnowledgeItemID string
	Action          string
	Since           *time.Time
	Limit           int
}

// HarnessAssetFilter scopes queries for team-global or project-scoped Harness assets.
type HarnessAssetFilter struct {
	Scope           string // all | team | project
	ProjectID       string
	Kind            domain.HarnessKind
	IncludeArchived bool
}

// HarnessBindingFilter scopes queries for Harness deployment bindings.
type HarnessBindingFilter struct {
	ProjectID           string
	IncludeTeamDefaults bool
	AssetID             string
}

// RunProgressBatchData holds all lightweight run records needed to project BuildRunProgress in bulk.
type RunProgressBatchData struct {
	Activations []domain.NodeActivation
	Attempts    []domain.NodeAttempt
	HumanGates  []domain.HumanGate
	Receipts    []domain.DeliveryReceipt
	PlanNodes   []domain.StagePlanNode
}

// Store defines the persistence contract for AgentPlatform.
type Store interface {
	WithTransaction(context.Context, func(Store) error) error
	Close() error

	// Projects
	CreateProject(ctx context.Context, p domain.Project) error
	UpdateProject(ctx context.Context, p domain.Project) error
	GetProject(ctx context.Context, id string) (domain.Project, error)
	ListProjects(ctx context.Context) ([]domain.Project, error)

	// Workflow Templates (L1 DeliveryFlow definitions & legacy compat)
	UpsertWorkflowTemplate(ctx context.Context, tpl domain.WorkflowTemplate) error
	GetWorkflowTemplate(ctx context.Context, id string) (domain.WorkflowTemplate, error)
	ListWorkflowTemplates(ctx context.Context) ([]domain.WorkflowTemplate, error)
	DeleteWorkflowTemplate(ctx context.Context, id string) error

	// Stage SOPs (L2 intra-stage operational playbooks keyed by (projectId, stageKey, sopKey))
	UpsertStageSOP(ctx context.Context, sop domain.StageSOP) error
	GetStageSOP(ctx context.Context, projectID string, stageKey domain.StageKey) (domain.StageSOP, error)
	GetStageSOPByKey(ctx context.Context, projectID string, stageKey domain.StageKey, sopKey string) (domain.StageSOP, error)
	ListStageSOPs(ctx context.Context, projectID string) ([]domain.StageSOP, error)
	ListStageSOPsByStage(ctx context.Context, projectID string, stageKey domain.StageKey) ([]domain.StageSOP, error)
	DeleteStageSOP(ctx context.Context, projectID string, stageKey domain.StageKey) error
	DeleteStageSOPByKey(ctx context.Context, projectID string, stageKey domain.StageKey, sopKey string) error

	// Tasks & Breakpoints
	CreateTask(ctx context.Context, t domain.Task) error
	UpdateTask(ctx context.Context, t domain.Task) error
	UpdateTaskStatus(ctx context.Context, id string, status domain.TaskStatus, updatedAt time.Time) error
	GetTask(ctx context.Context, id string) (domain.Task, error)
	GetTaskForUpdate(ctx context.Context, id string) (domain.Task, error)
	ListTasks(ctx context.Context, projectID string) ([]domain.Task, error)
	DeleteTaskCascade(ctx context.Context, id string) error
	ListRunningRunIDs(context.Context) ([]string, error)
	ListLatestRunsByProject(ctx context.Context, projectID string) (map[string]domain.Run, error)
	AppendBreakpointEvent(ctx context.Context, ev domain.BreakpointEvent) error
	ListBreakpointEvents(ctx context.Context, taskID string) ([]domain.BreakpointEvent, error)

	// Runs, Activations, Attempts & Stream Events
	CreateRun(ctx context.Context, r domain.Run) error
	UpdateRun(ctx context.Context, r domain.Run) error
	GetRun(ctx context.Context, id string) (domain.Run, error)
	ListRunsByTask(ctx context.Context, taskID string) ([]domain.Run, error)

	CreateNodeActivation(ctx context.Context, a domain.NodeActivation) error
	UpdateNodeActivation(ctx context.Context, a domain.NodeActivation) error
	GetNodeActivation(ctx context.Context, id string) (domain.NodeActivation, error)
	ListNodeActivations(ctx context.Context, runID string) ([]domain.NodeActivation, error)
	DeleteNodeActivation(ctx context.Context, id string) error

	CreateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error
	UpdateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error
	GetNodeAttempt(ctx context.Context, id string) (domain.NodeAttempt, error)
	ListNodeAttempts(ctx context.Context, runID string) ([]domain.NodeAttempt, error)
	DeleteNodeAttempt(ctx context.Context, id string) error
	MarkOlderAttemptsStale(ctx context.Context, taskID string, version int, exceptID, reason string) (bool, error)
	ResetCompletedPlanNodes(ctx context.Context, runID, reason string) error
	MarkAttemptsStale(ctx context.Context, runID string, nodeKeys []string, reason string) error
	MarkAttemptsStaleByStages(ctx context.Context, runID string, stages []domain.StageKey, reason string) error
	MarkAttemptsStaleByActivation(ctx context.Context, activationID string, stepKeys []string, reason string) error
	MarkAttemptsStaleByPlanNode(ctx context.Context, activationID string, planNodeID string, reason string) error
	ListRunProgressInputs(ctx context.Context, runIDs []string) (map[string]RunProgressBatchData, error)

	// Stage Plan Nodes (R2/R3 dynamic implement DAG instances)
	CreateStagePlanNode(ctx context.Context, n domain.StagePlanNode) error
	UpdateStagePlanNode(ctx context.Context, n domain.StagePlanNode) error
	ListStagePlanNodes(ctx context.Context, activationID string) ([]domain.StagePlanNode, error)
	ListStagePlanNodesByRun(ctx context.Context, runID string) ([]domain.StagePlanNode, error)
	GetStagePlanNodeByKey(ctx context.Context, activationID, nodeKey string) (domain.StagePlanNode, error)

	DeleteStagePlanNode(context.Context, string) error
	AppendRunEvent(context.Context, domain.AttemptEvent) (int64, error)
	AppendAttemptEvent(ctx context.Context, ev domain.AttemptEvent) error
	GetAttemptExecutionAgentID(ctx context.Context, attemptID string) (string, error)
	ListAttemptEvents(ctx context.Context, attemptID string, afterSeq int64) ([]domain.AttemptEvent, error)
	LatestRunEventID(ctx context.Context, runID string) (string, error)
	ListRunEvents(ctx context.Context, runID string, afterSeq int64) ([]domain.AttemptEvent, error)
	ListRunEventsAfterID(ctx context.Context, runID, afterID string) ([]domain.AttemptEvent, error)

	// Human Gates, Delivery Receipts & Acceptance Decisions
	CreateHumanGate(ctx context.Context, g domain.HumanGate) error
	UpdateHumanGate(ctx context.Context, g domain.HumanGate) error
	GetHumanGate(ctx context.Context, id string) (domain.HumanGate, error)
	ListHumanGatesByRun(ctx context.Context, runID string) ([]domain.HumanGate, error)

	CreateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error
	UpdateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error
	GetDeliveryReceipt(ctx context.Context, id string) (domain.DeliveryReceipt, error)
	ListDeliveryReceiptsByTask(ctx context.Context, taskID string) ([]domain.DeliveryReceipt, error)
	MarkDeliveryReceiptsStale(ctx context.Context, taskID string, currentAgreementVersion int, currentHeadCommit string, reason string) error

	CreateAcceptanceDecision(ctx context.Context, d domain.AcceptanceDecision) error
	ListAcceptanceDecisionsByTask(ctx context.Context, taskID string) ([]domain.AcceptanceDecision, error)

	// Knowledge Flywheel & Context Receipts
	CreateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error
	UpdateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error
	GetKnowledgeItem(ctx context.Context, id string) (domain.KnowledgeItem, error)
	ListKnowledgeItems(ctx context.Context, filter KnowledgeFilter) ([]domain.KnowledgeItem, error)

	CreateKnowledgeAccessLogs(ctx context.Context, logs []domain.KnowledgeAccessLog) error
	ListKnowledgeAccessLogs(ctx context.Context, filter KnowledgeAccessLogFilter) ([]domain.KnowledgeAccessLog, error)
	CreateContextReceipt(ctx context.Context, cr domain.ContextReceipt) error
	ListContextReceiptsByRun(ctx context.Context, runID string) ([]domain.ContextReceipt, error)

	// Agents
	CreateAgent(ctx context.Context, a domain.Agent) error
	UpdateAgent(ctx context.Context, a domain.Agent) error
	GetAgent(ctx context.Context, id string) (domain.Agent, error)
	ListAgents(ctx context.Context, projectID string) ([]domain.Agent, error)
	DeleteAgent(ctx context.Context, id string) error

	// Platform Copilot Chat Sessions & Messages
	CreateChatSession(ctx context.Context, s domain.ChatSession) error
	UpdateChatSession(ctx context.Context, s domain.ChatSession) error
	UpdateChatSessionMeta(ctx context.Context, id string, title *string, pinned *bool, modelAlias *string, agentID *string) (domain.ChatSession, error)
	UpdateChatSessionCLI(ctx context.Context, id, provider, cliSessionID string) error
	GetChatSession(ctx context.Context, id string) (domain.ChatSession, error)
	ListChatSessions(ctx context.Context, projectID string) ([]domain.ChatSession, error)
	DeleteChatSession(ctx context.Context, id string) error

	CreateChatMessage(ctx context.Context, m domain.ChatMessage) error
	UpdateChatMessage(ctx context.Context, m domain.ChatMessage) error
	DeleteChatMessage(ctx context.Context, sessionID, messageID string) error
	ListChatMessages(ctx context.Context, sessionID string) ([]domain.ChatMessage, error)

	// Platform Settings (key-value JSON)
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, valueJSON string) error

	// Harness Assets, Immutable Versions, Bindings & Sync Files
	CreateHarnessAsset(ctx context.Context, a domain.HarnessAsset) error
	UpdateHarnessAsset(ctx context.Context, a domain.HarnessAsset) error
	GetHarnessAsset(ctx context.Context, id string) (domain.HarnessAsset, error)
	GetHarnessAssetBySlug(ctx context.Context, projectID string, kind domain.HarnessKind, slug string) (domain.HarnessAsset, error)
	ListHarnessAssets(ctx context.Context, filter HarnessAssetFilter) ([]domain.HarnessAsset, error)
	PublishHarnessAsset(ctx context.Context, assetID, releaseNote string, versionID string, publishedAt int64) (domain.HarnessAsset, domain.HarnessVersion, bool, error)

	GetHarnessVersion(ctx context.Context, id string) (domain.HarnessVersion, error)
	ListHarnessVersions(ctx context.Context, assetID string) ([]domain.HarnessVersion, error)

	CreateHarnessBinding(ctx context.Context, b domain.HarnessBinding) error
	GetHarnessBinding(ctx context.Context, id string) (domain.HarnessBinding, error)
	DeleteHarnessBinding(ctx context.Context, id string) error
	ListHarnessBindings(ctx context.Context, filter HarnessBindingFilter) ([]domain.HarnessBinding, error)

	// Users, Sessions, Task Assignments & In-App Notifications
	LockUsers(ctx context.Context) error
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, u domain.User) error
	UpdateUser(ctx context.Context, u domain.User) error
	GetUser(ctx context.Context, id string) (domain.User, error)
	GetUserByUsername(ctx context.Context, username string) (domain.User, error)
	ListUsers(ctx context.Context) ([]domain.User, error)

	CreateUserSession(ctx context.Context, sess domain.UserSession) error
	GetUserSession(ctx context.Context, tokenHash string) (domain.UserSession, error)
	TouchUserSession(ctx context.Context, tokenHash string, lastSeenAt time.Time) error
	DeleteUserSession(ctx context.Context, tokenHash string) error
	DeleteUserSessionsByUser(ctx context.Context, userID string) error

	CreateRunnerToken(ctx context.Context, tok domain.RunnerToken) error
	ListRunnerTokensByUser(ctx context.Context, userID string) ([]domain.RunnerToken, error)
	RevokeRunnerToken(ctx context.Context, userID, prefixOrDigest string) error
	AuthenticateRunnerToken(ctx context.Context, rawToken string) (domain.User, domain.RunnerToken, error)

	CreateTaskAssignmentEvent(ctx context.Context, ev domain.TaskAssignmentEvent) error
	ListTaskAssignmentEvents(ctx context.Context, taskID string) ([]domain.TaskAssignmentEvent, error)

	CreateNotification(ctx context.Context, n domain.Notification) error
	ListNotifications(ctx context.Context, userID string, unreadOnly bool, limit int) ([]domain.Notification, error)
	CountUnreadNotifications(ctx context.Context, userID string) (int, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID string, readAt time.Time) error
	MarkAllNotificationsRead(ctx context.Context, userID string, readAt time.Time) error
}
