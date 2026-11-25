package repo

import (
	"context"
	"errors"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ErrNotFound is returned when a requested entity does not exist.
var ErrNotFound = errors.New("not found")

// KnowledgeFilter scopes queries for reusable knowledge items.
type KnowledgeFilter struct {
	ProjectID string
	Repo      string
	Tags      []string
	Statuses  []domain.KnowledgeStatus
}

// Store defines the persistence contract for AgentPlatform.
// M1 uses SQLite (internal/repo/sqlite); M3 swaps in PostgreSQL (internal/repo/postgres)
// without modifying core domain, workflow, knowledge, or HTTP layers.
type Store interface {
	Close() error

	// Projects
	CreateProject(ctx context.Context, p domain.Project) error
	UpdateProject(ctx context.Context, p domain.Project) error
	GetProject(ctx context.Context, id string) (domain.Project, error)
	ListProjects(ctx context.Context) ([]domain.Project, error)

	// Workflow Templates
	UpsertWorkflowTemplate(ctx context.Context, tpl domain.WorkflowTemplate) error
	GetWorkflowTemplate(ctx context.Context, id string) (domain.WorkflowTemplate, error)
	ListWorkflowTemplates(ctx context.Context) ([]domain.WorkflowTemplate, error)

	// Tasks & Breakpoints
	CreateTask(ctx context.Context, t domain.Task) error
	UpdateTask(ctx context.Context, t domain.Task) error
	GetTask(ctx context.Context, id string) (domain.Task, error)
	ListTasks(ctx context.Context, projectID string) ([]domain.Task, error)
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

	CreateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error
	UpdateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error
	GetNodeAttempt(ctx context.Context, id string) (domain.NodeAttempt, error)
	ListNodeAttempts(ctx context.Context, runID string) ([]domain.NodeAttempt, error)
	MarkAttemptsStale(ctx context.Context, runID string, nodeKeys []string, reason string) error

	AppendAttemptEvent(ctx context.Context, ev domain.AttemptEvent) error
	ListAttemptEvents(ctx context.Context, attemptID string, afterSeq int64) ([]domain.AttemptEvent, error)
	ListRunEvents(ctx context.Context, runID string, afterSeq int64) ([]domain.AttemptEvent, error)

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

	CreateContextReceipt(ctx context.Context, cr domain.ContextReceipt) error
	ListContextReceiptsByRun(ctx context.Context, runID string) ([]domain.ContextReceipt, error)
}
