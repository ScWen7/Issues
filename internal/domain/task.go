package domain

import "time"

// TaskStatus represents the lifecycle state of a Task.
type TaskStatus string

const (
	TaskStatusDraft        TaskStatus = "draft"
	TaskStatusClarifying   TaskStatus = "clarifying"
	TaskStatusPlanning     TaskStatus = "planning"
	TaskStatusImplementing TaskStatus = "implementing"
	TaskStatusChecking     TaskStatus = "checking"
	TaskStatusReviewing    TaskStatus = "reviewing"
	TaskStatusWaitingHuman TaskStatus = "waiting_human"
	TaskStatusAccept       TaskStatus = "accept"
	TaskStatusAccepted     TaskStatus = "accepted"
	TaskStatusRejected     TaskStatus = "rejected"
	TaskStatusCancelled    TaskStatus = "cancelled"
)

// AcceptanceCriterion is a versioned acceptance condition in a Task's WorkAgreement.
type AcceptanceCriterion struct {
	ID               string `json:"id"`
	Text             string `json:"text"`
	Source           string `json:"source"` // original | inferred | decision
	Confirmed        bool   `json:"confirmed"`
	AddedInVersion   int    `json:"addedInVersion"`
	UpdatedInVersion int    `json:"updatedInVersion"`
}

// DecisionRecord captures one resolved human decision frozen into WorkAgreement.
type DecisionRecord struct {
	GateID     string    `json:"gateId,omitempty"`
	QuestionID string    `json:"questionId"`
	Prompt     string    `json:"prompt"`
	Answer     string    `json:"answer"`
	DecidedAt  time.Time `json:"decidedAt"`
	DecidedBy  string    `json:"decidedBy,omitempty"`
}

// WorkAgreement captures the frozen product goals, user stories, scope boundaries,
// business acceptance scenarios, assumptions, human decisions, and upstream samples at a version.
type WorkAgreement struct {
	Version         int                   `json:"version"`
	Summary         string                `json:"summary"`
	SpecMarkdown    string                `json:"specMarkdown,omitempty"`
	UserStories     []string              `json:"userStories,omitempty"`
	Scope           []string              `json:"scope,omitempty"`
	OutOfScope      []string              `json:"outOfScope,omitempty"`
	ACs             []AcceptanceCriterion `json:"acs,omitempty"`
	OpenAssumptions []string              `json:"openAssumptions,omitempty"`
	UpstreamSamples []string              `json:"upstreamSamples,omitempty"`
	Decisions       []DecisionRecord      `json:"decisions,omitempty"`
	UpdatedAt       time.Time             `json:"updatedAt"`
	UpdatedBy       string                `json:"updatedBy,omitempty"`
}

// ExternalRef optionally links a native Task to an external tracker or document source.
// Core domain never depends on external CLI schemas.
type ExternalRef struct {
	Adapter     string `json:"adapter"`
	ExternalID  string `json:"externalId,omitempty"`
	ExternalKey string `json:"externalKey,omitempty"`
	URL         string `json:"url,omitempty"`
}

// Task is the single business home for a unit of engineering work.
type Task struct {
	ID                    string              `json:"id"`
	ProjectID             string              `json:"projectId"`
	Title                 string              `json:"title"`
	BusinessSymptom       string              `json:"businessSymptom"`
	AgreementVersion      int                 `json:"agreementVersion"`
	Agreement             WorkAgreement       `json:"agreement"`
	Status                TaskStatus          `json:"status"`
	CreatedBy             string              `json:"createdBy"`
	CurrentAssigneeID     string              `json:"currentAssigneeId"`
	StageOwners           map[StageKey]string `json:"stageOwners"`
	HandoffNote           string              `json:"handoffNote"`
	ExternalRef           *ExternalRef        `json:"externalRef,omitempty"`
	CreatedAt             time.Time           `json:"createdAt"`
	FirstReadyForAcceptAt *time.Time          `json:"firstReadyForAcceptAt,omitempty"`
	ReadyForAcceptAt      *time.Time          `json:"readyForAcceptAt,omitempty"`
	AcceptedAt            *time.Time          `json:"acceptedAt,omitempty"`
	UpdatedAt             time.Time           `json:"updatedAt"`
}

// BreakpointKind classifies lightweight friction/waiting/rework telemetry on a Task.
type BreakpointKind string

const (
	BreakpointWaitingHuman     BreakpointKind = "waiting_human"
	BreakpointManualHandoff    BreakpointKind = "manual_handoff"
	BreakpointRework           BreakpointKind = "rework"
	BreakpointStaleEvidence    BreakpointKind = "stale_evidence"
	BreakpointGateRetry        BreakpointKind = "gate_retry"
	BreakpointCheckerFail      BreakpointKind = "checker_fail"
	BreakpointReviewWaived     BreakpointKind = "review_waived"
	BreakpointAcceptanceReject BreakpointKind = "acceptance_reject"
)

// BreakpointEvent records lightweight waiting, handoff, or rework friction points
// used to prioritize M2 evolution from empirical evidence.
type BreakpointEvent struct {
	ID         string         `json:"id"`
	TaskID     string         `json:"taskId"`
	RunID      string         `json:"runId,omitempty"`
	NodeKey    string         `json:"nodeKey,omitempty"`
	Kind       BreakpointKind `json:"kind"`
	Summary    string         `json:"summary"`
	Detail     string         `json:"detail,omitempty"`
	DurationMS int64          `json:"durationMs,omitempty"`
	CreatedAt  time.Time      `json:"createdAt"`
}
