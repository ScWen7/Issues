package domain

import (
	"fmt"
	"time"
)

// RunStatus represents the execution state of a workflow Run.
type RunStatus string

const (
	RunStatusPending        RunStatus = "pending"
	RunStatusRunning        RunStatus = "running"
	RunStatusWaitingHuman   RunStatus = "waiting_human"
	RunStatusReadyForAccept RunStatus = "ready_for_accept"
	RunStatusCompleted      RunStatus = "completed"
	RunStatusFailed         RunStatus = "failed"
	RunStatusCancelled      RunStatus = "cancelled"
)

// NodeStatus represents the state of a NodeActivation or NodeAttempt.
type NodeStatus string

const (
	NodeStatusPending      NodeStatus = "pending"
	NodeStatusRunning      NodeStatus = "running"
	NodeStatusWaitingHuman NodeStatus = "waiting_human"
	NodeStatusSucceeded    NodeStatus = "succeeded"
	NodeStatusFailed       NodeStatus = "failed"
	NodeStatusSkipped      NodeStatus = "skipped"
)

// IsConverged returns true if a node status satisfies downstream join convergence (M2 ready).
func (s NodeStatus) IsConverged() bool {
	return s == NodeStatusSucceeded || s == NodeStatusSkipped
}

// Run is a managed execution of a Task using a frozen WorkflowTemplate snapshot.
type Run struct {
	ID                 string               `json:"id"`
	TaskID             string               `json:"taskId"`
	ProjectID          string               `json:"projectId"`
	WorkflowTemplateID string               `json:"workflowTemplateId"`
	TemplateSnapshot   WorkflowTemplate     `json:"templateSnapshot"`
	WorkspacePath      string               `json:"workspacePath"`
	WorktreeBranch     string               `json:"worktreeBranch,omitempty"`
	BaseCommit         string               `json:"baseCommit,omitempty"`
	CurrentHeadCommit  string               `json:"currentHeadCommit,omitempty"`
	ModelOverrides     map[string]ModelSpec `json:"modelOverrides,omitempty"`
	Status             RunStatus            `json:"status"`
	CreatedAt          time.Time            `json:"createdAt"`
	UpdatedAt          time.Time            `json:"updatedAt"`
	CompletedAt        *time.Time           `json:"completedAt,omitempty"`
}

// NodeActivation is one logical activation of a node in a Run.
// BranchKey and WorkspacePath natively support M2 multi-worktree dynamic fan-out.
type NodeActivation struct {
	ID            string     `json:"id"`
	RunID         string     `json:"runId"`
	NodeKey       string     `json:"nodeKey"`
	BranchKey     string     `json:"branchKey"`
	WorkspacePath string     `json:"workspacePath,omitempty"`
	Round         int        `json:"round"`
	Status        NodeStatus `json:"status"`
	TriggeredBy   string     `json:"triggeredBy"` // initial | edge | rework | retry_single | replay_from | acceptance_reject
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// TokenUsage records provider-reported token and cost metrics for one model.
// Absent/empty usage must be displayed as "未知" (unknown), never fabricated as $0.
type TokenUsage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
	CostUSDTicks     int64 `json:"costUsdTicks,omitempty"`
}

// NodeAttempt records a concrete execution attempt under a NodeActivation.
// It binds explicit (AgreementVersion, HeadCommit) for stale evidence detection.
type NodeAttempt struct {
	ID                string                `json:"id"`
	ActivationID      string                `json:"activationId"`
	RunID             string                `json:"runId"`
	TaskID            string                `json:"taskId"`
	NodeKey           string                `json:"nodeKey"`
	AttemptNumber     int                   `json:"attemptNumber"`
	AgreementVersion  int                   `json:"agreementVersion"`
	HeadCommit        string                `json:"headCommit,omitempty"`
	ModelAlias        string                `json:"modelAlias,omitempty"`
	ResolvedProvider  string                `json:"resolvedProvider,omitempty"`
	ResolvedModel     string                `json:"resolvedModel,omitempty"`
	PromptOverride    string                `json:"promptOverride,omitempty"`
	InputOverrideJSON string                `json:"inputOverrideJson,omitempty"`
	SessionID         string                `json:"sessionId,omitempty"`
	Status            NodeStatus            `json:"status"`
	GateTool          string                `json:"gateTool,omitempty"`
	GateVerdict       string                `json:"gateVerdict,omitempty"` // pass | rework | fail | need_human
	GatePayloadJSON   string                `json:"gatePayloadJson,omitempty"`
	ArtifactsJSON     string                `json:"artifactsJson,omitempty"`
	ErrorMessage      string                `json:"errorMessage,omitempty"`
	GateRetryCount    int                   `json:"gateRetryCount"`
	DurationMS        int64                 `json:"durationMs,omitempty"`
	Usage             map[string]TokenUsage `json:"usage,omitempty"`
	Stale             bool                  `json:"stale"`
	StaleReason       string                `json:"staleReason,omitempty"`
	StartedAt         time.Time             `json:"startedAt"`
	FinishedAt        *time.Time            `json:"finishedAt,omitempty"`
}

// EvaluateStale checks whether this attempt's evidence is outdated relative to
// the current Task agreementVersion and workspace headCommit.
func (a NodeAttempt) EvaluateStale(currentAgreementVersion int, currentHeadCommit string) (bool, string) {
	if currentAgreementVersion > 0 && a.AgreementVersion > 0 && a.AgreementVersion < currentAgreementVersion {
		return true, fmt.Sprintf("基于旧口径 v%d（当前 v%d）", a.AgreementVersion, currentAgreementVersion)
	}
	if currentHeadCommit != "" && a.HeadCommit != "" && a.HeadCommit != currentHeadCommit {
		oldShort := a.HeadCommit
		if len(oldShort) > 8 {
			oldShort = oldShort[:8]
		}
		curShort := currentHeadCommit
		if len(curShort) > 8 {
			curShort = curShort[:8]
		}
		return true, fmt.Sprintf("基于旧提交 %s（当前 %s）", oldShort, curShort)
	}
	return false, ""
}

// AttemptEventType classifies streaming execution events for UI observability.
type AttemptEventType string

const (
	EventTypeStdout     AttemptEventType = "stdout"
	EventTypeStderr     AttemptEventType = "stderr"
	EventTypeThinking   AttemptEventType = "thinking"
	EventTypeToolCall   AttemptEventType = "tool_call"
	EventTypeToolResult AttemptEventType = "tool_result"
	EventTypeGateSubmit AttemptEventType = "gate_submit"
	EventTypeGateRetry  AttemptEventType = "gate_retry"
	EventTypeChecker    AttemptEventType = "checker"
	EventTypeSystem     AttemptEventType = "system"
)

// AttemptEvent is an append-only streaming log/trace event for a NodeAttempt.
type AttemptEvent struct {
	ID          string           `json:"id"`
	AttemptID   string           `json:"attemptId"`
	RunID       string           `json:"runId"`
	Seq         int64            `json:"seq"`
	Type        AttemptEventType `json:"type"`
	PayloadJSON string           `json:"payloadJson"`
	CreatedAt   time.Time        `json:"createdAt"`
}
