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
	NodeStatusBlocked      NodeStatus = "blocked"
	NodeStatusSucceeded    NodeStatus = "succeeded"
	NodeStatusFailed       NodeStatus = "failed"
	NodeStatusSkipped      NodeStatus = "skipped"
)

// IsConverged returns true if a node status satisfies downstream join convergence (M2 ready).
func (s NodeStatus) IsConverged() bool {
	return s == NodeStatusSucceeded || s == NodeStatusSkipped
}

// RepoWorkspace records the isolated execution workspace & commit baseline for one repository in a Run.
type RepoWorkspace struct {
	RepoKey       string `json:"repoKey"`
	RepoPath      string `json:"repoPath"`
	WorkspacePath string `json:"workspacePath"`
	Branch        string `json:"branch,omitempty"`
	BaseCommit    string `json:"baseCommit,omitempty"`
	HeadCommit    string `json:"headCommit,omitempty"`
}

// HumanTakeoverState records an active human takeover of an implement Run
// so engineers can safely edit the local worktree and hand back for re-verification.
type HumanTakeoverState struct {
	Active       bool              `json:"active"`
	TakenOverAt  time.Time         `json:"takenOverAt"`
	TakenOverBy  string            `json:"takenOverBy,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	StageKey     StageKey          `json:"stageKey"`
	ActivationID string            `json:"activationId,omitempty"`
	PlanNodeKey  string            `json:"planNodeKey,omitempty"`
	StepKey      string            `json:"stepKey,omitempty"`
	PreSnapshots map[string]string `json:"preSnapshots,omitempty"`
}

// WorkspaceMode controls which local directory a Run uses for implementation.
type WorkspaceMode string

const (
	WorkspaceModeLocal            WorkspaceMode = "local"
	WorkspaceModeNewWorktree      WorkspaceMode = "new_worktree"
	WorkspaceModeExistingWorktree WorkspaceMode = "existing_worktree"
)

// IsValid reports whether m is empty (legacy/unspecified) or one of the supported workspace modes.
func (m WorkspaceMode) IsValid() bool {
	return m == "" || m == WorkspaceModeLocal || m == WorkspaceModeNewWorktree || m == WorkspaceModeExistingWorktree
}

// Run is a managed execution of a Task using a frozen L1 DeliveryFlow snapshot (and legacy TemplateSnapshot fallback).
type Run struct {
	ID                 string                   `json:"id"`
	TaskID             string                   `json:"taskId"`
	ProjectID          string                   `json:"projectId"`
	LastEventSeq       int64                    `json:"lastEventSeq,omitempty"`
	RunnerID           string                   `json:"runnerId,omitempty"`
	WorkflowTemplateID string                   `json:"workflowTemplateId"`
	TemplateSnapshot   WorkflowTemplate         `json:"templateSnapshot"`
	FlowSnapshot       *DeliveryFlow            `json:"flowSnapshot,omitempty"`
	WorkspaceMode      WorkspaceMode            `json:"workspaceMode,omitempty"`
	WorkspacePath      string                   `json:"workspacePath"`
	RepoWorkspaces     map[string]RepoWorkspace `json:"repoWorkspaces,omitempty"`
	WorktreeBranch     string                   `json:"worktreeBranch,omitempty"`
	BaseCommit         string                   `json:"baseCommit,omitempty"`
	CurrentHeadCommit  string                   `json:"currentHeadCommit,omitempty"`
	ModelOverrides     map[string]ModelSpec     `json:"modelOverrides,omitempty"`
	HumanTakeover      *HumanTakeoverState      `json:"humanTakeover,omitempty"`
	Status             RunStatus                `json:"status"`
	CreatedAt          time.Time                `json:"createdAt"`
	UpdatedAt          time.Time                `json:"updatedAt"`
	CompletedAt        *time.Time               `json:"completedAt,omitempty"`
}

// IsHumanTakeoverActive reports whether a human currently holds takeover control of this Run.
func (r Run) IsHumanTakeoverActive() bool {
	return r.HumanTakeover != nil && r.HumanTakeover.Active
}

// EffectiveFlow returns the frozen L1 DeliveryFlow for this Run, falling back to
// projecting TemplateSnapshot for historical Runs created before FlowSnapshot existed.
func (r Run) EffectiveFlow() DeliveryFlow {
	if r.FlowSnapshot != nil && len(r.FlowSnapshot.Stages) > 0 {
		return *r.FlowSnapshot
	}
	return DeliveryFlowFromTemplate(r.TemplateSnapshot)
}

// NodeActivation is one logical activation of a Layer-1 macro stage in a Run.
// It freezes the resolved StageSOP snapshot (and any implement ExecutionPlan / sub-SOP snapshots)
// when the stage is entered or reworked.
type NodeActivation struct {
	ID              string              `json:"id"`
	RunID           string              `json:"runId"`
	NodeKey         string              `json:"nodeKey"`
	StageKey        StageKey            `json:"stageKey,omitempty"`
	SOPSnapshot     *StageSOP           `json:"sopSnapshot,omitempty"`
	ExecutionPlan   *ExecutionPlan      `json:"executionPlan,omitempty"`
	SubSOPSnapshots map[string]StageSOP `json:"subSopSnapshots,omitempty"`
	HarnessSnapshot *HarnessSnapshot    `json:"harnessSnapshot,omitempty"`
	BranchKey       string              `json:"branchKey"`
	WorkspacePath   string              `json:"workspacePath,omitempty"`
	Round           int                 `json:"round"`
	Status          NodeStatus          `json:"status"`
	TriggeredBy     string              `json:"triggeredBy"` // initial | edge | rework | retry_single | replay_from | acceptance_reject
	CreatedAt       time.Time           `json:"createdAt"`
	UpdatedAt       time.Time           `json:"updatedAt"`
}

// EffectiveStageKey returns the canonical L1 StageKey for this activation.
func (a NodeActivation) EffectiveStageKey() StageKey {
	if a.StageKey != "" {
		return a.StageKey
	}
	return inferStageKeyFromNodeKey(a.NodeKey)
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

// NodeAttempt records a concrete execution attempt of one Layer-2 SOP step under a StageActivation.
// It binds explicit (AgreementVersion, HeadCommit) for stale evidence detection.
type NodeAttempt struct {
	ID                string                `json:"id"`
	ActivationID      string                `json:"activationId"`
	RunID             string                `json:"runId"`
	TaskID            string                `json:"taskId"`
	NodeKey           string                `json:"nodeKey"`
	StageKey          StageKey              `json:"stageKey,omitempty"`
	PlanNodeID        string                `json:"planNodeId,omitempty"`
	StepKey           string                `json:"stepKey,omitempty"`
	StepKind          StepKind              `json:"stepKind,omitempty"`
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

// EffectiveStageKey returns the canonical L1 StageKey this step attempt belongs to.
func (a NodeAttempt) EffectiveStageKey() StageKey {
	if a.StageKey != "" {
		return a.StageKey
	}
	return inferStageKeyFromNodeKey(a.NodeKey)
}

// EffectiveStepKey returns the L2 step key within its StageSOP, falling back to NodeKey.
func (a NodeAttempt) EffectiveStepKey() string {
	if a.StepKey != "" {
		return a.StepKey
	}
	return a.NodeKey
}

func inferStageKeyFromNodeKey(nodeKey string) StageKey {
	switch nodeKey {
	case "clarify":
		return StageClarify
	case "plan":
		return StagePlan
	case "implement", "check", "review":
		return StageImplement
	case "accept":
		return StageAccept
	default:
		return ""
	}
}

// EvaluateStale checks whether this attempt's evidence is outdated relative to
// the current Task agreementVersion and workspace headCommit.
func (a NodeAttempt) EvaluateStale(currentAgreementVersion int, currentHeadCommit string) (bool, string) {
	if currentAgreementVersion > 0 && a.AgreementVersion > 0 && a.AgreementVersion < currentAgreementVersion {
		return true, fmt.Sprintf("基于旧口径 v%d（当前 v%d）", a.AgreementVersion, currentAgreementVersion)
	}
	if currentHeadCommit != "" && a.HeadCommit != "" && !SameSnapshotContent(a.HeadCommit, currentHeadCommit) {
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
