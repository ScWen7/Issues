package domain

import "time"

// PlanNodeKind defines the execution kind of a node inside an implement ExecutionPlan.
type PlanNodeKind string

const (
	PlanNodeKindSubSOP     PlanNodeKind = "sub_sop"
	PlanNodeKindCheckpoint PlanNodeKind = "checkpoint"
)

// PlanNodeStatus represents the lifecycle state of one dynamic StagePlanNode.
type PlanNodeStatus string

const (
	PlanNodeStatusPending       PlanNodeStatus = "pending"
	PlanNodeStatusRunning       PlanNodeStatus = "running"
	PlanNodeStatusWaitingHuman  PlanNodeStatus = "waiting_human"
	PlanNodeStatusSucceeded     PlanNodeStatus = "succeeded"
	PlanNodeStatusFailed        PlanNodeStatus = "failed"
	PlanNodeStatusSkipped       PlanNodeStatus = "skipped"
	PlanNodeStatusLoopExhausted PlanNodeStatus = "loop_exhausted"
)

// IsTerminalPlanNodeStatus reports whether a StagePlanNode has finished executing for the current pass.
func (s PlanNodeStatus) IsTerminal() bool {
	switch s {
	case PlanNodeStatusSucceeded, PlanNodeStatusFailed, PlanNodeStatusSkipped, PlanNodeStatusLoopExhausted:
		return true
	default:
		return false
	}
}

// ExecutionPlanSchemaVersion is the format version of an execution plan.
const ExecutionPlanSchemaVersion = 1

// ExecutionPlan is the structured work-package DAG emitted by the plan stage and frozen
// onto the implement StageActivation upon human confirmation.
type ExecutionPlan struct {
	Version     int            `json:"version"`
	Summary     string         `json:"summary,omitempty"`
	MaxParallel int            `json:"maxParallel,omitempty"`
	Nodes       []PlanNodeSpec `json:"nodes"`
}

// PlanForEachSpec expands a work package sequentially or as an intra-group DAG over list items.
type PlanForEachSpec struct {
	Items     []any  `json:"items,omitempty"`
	ItemsExpr string `json:"itemsExpr,omitempty"`
	MaxItems  int    `json:"maxItems,omitempty"`
}

// PlanLoopSpec defines a bounded backward cycle inside the implement DAG.
type PlanLoopSpec struct {
	BackTo        string `json:"backTo"`
	Until         string `json:"until"`
	MaxIterations int    `json:"maxIterations,omitempty"`
}

// PlanCheckpointSpec defines a mid-execution human gate paused inside the implement DAG.
type PlanCheckpointSpec struct {
	Prompt  string   `json:"prompt"`
	Options []string `json:"options,omitempty"`
}

// PlanNodeSpec describes one work package or checkpoint node in an ExecutionPlan.
type PlanNodeSpec struct {
	ID                string              `json:"id"`
	Title             string              `json:"title"`
	Kind              PlanNodeKind        `json:"kind,omitempty"`
	SOPKey            string              `json:"sopKey,omitempty"`
	RepoKey           string              `json:"repoKey,omitempty"`
	Objective         string              `json:"objective,omitempty"`
	ACIDs             []string            `json:"acIds,omitempty"`
	Needs             []string            `json:"needs,omitempty"`
	When              string              `json:"when,omitempty"`
	ContinueOnFailure bool                `json:"continueOnFailure,omitempty"`
	ForEach           *PlanForEachSpec    `json:"forEach,omitempty"`
	Loop              *PlanLoopSpec       `json:"loop,omitempty"`
	Checkpoint        *PlanCheckpointSpec `json:"checkpoint,omitempty"`
}

// EffectiveKind returns "sub_sop" when Kind is unset.
func (n PlanNodeSpec) EffectiveKind() PlanNodeKind {
	if n.Kind == "" {
		return PlanNodeKindSubSOP
	}
	return n.Kind
}

// EffectiveSOPKey returns "default" when SOPKey is unset for a sub_sop node.
func (n PlanNodeSpec) EffectiveSOPKey() string {
	if n.EffectiveKind() == PlanNodeKindCheckpoint {
		return ""
	}
	if n.SOPKey == "" {
		return SOPKeyDefault
	}
	return n.SOPKey
}

// NodePassRecord preserves the archived output/status of one completed loop pass before reset.
type NodePassRecord struct {
	Pass      int            `json:"pass"`
	Status    PlanNodeStatus `json:"status"`
	Output    map[string]any `json:"output,omitempty"`
	Summary   string         `json:"summary,omitempty"`
	Error     string         `json:"error,omitempty"`
	StartedAt time.Time      `json:"startedAt"`
	EndedAt   time.Time      `json:"endedAt"`
}

// StagePlanNode is the persisted runtime instance of a work package, checkpoint, forEach child,
// or automatic _final_gate inside an implement StageActivation.
type StagePlanNode struct {
	SourcePlanNodeID string           `json:"sourcePlanNodeId,omitempty"`
	ID               string           `json:"id"`
	ActivationID     string           `json:"activationId"`
	RunID            string           `json:"runId"`
	StageKey         StageKey         `json:"stageKey"`
	NodeKey          string           `json:"nodeKey"`
	ParentNodeKey    string           `json:"parentNodeKey,omitempty"`
	ItemIndex        int              `json:"itemIndex,omitempty"`
	ItemKey          string           `json:"itemKey,omitempty"`
	ItemPayloadJSON  string           `json:"itemPayloadJson,omitempty"`
	Spec             PlanNodeSpec     `json:"spec"`
	BatchIndex       int              `json:"batchIndex"`
	Status           PlanNodeStatus   `json:"status"`
	PassCount        int              `json:"passCount"`
	PassHistory      []NodePassRecord `json:"passHistory,omitempty"`
	OutputJSON       string           `json:"outputJson,omitempty"`
	HumanSignalJSON  string           `json:"humanSignalJson,omitempty"`
	ErrorMessage     string           `json:"errorMessage,omitempty"`
	StartedAt        *time.Time       `json:"startedAt,omitempty"`
	FinishedAt       *time.Time       `json:"finishedAt,omitempty"`
	CreatedAt        time.Time        `json:"createdAt"`
	UpdatedAt        time.Time        `json:"updatedAt"`
}

// PlanNodeProgress projects one StagePlanNode plus its L2 steps for frontend consumption.
type PlanNodeProgress struct {
	ID                string              `json:"id"`
	NodeKey           string              `json:"nodeKey"`
	ParentNodeKey     string              `json:"parentNodeKey,omitempty"`
	ItemIndex         int                 `json:"itemIndex,omitempty"`
	ItemKey           string              `json:"itemKey,omitempty"`
	Title             string              `json:"title"`
	Kind              PlanNodeKind        `json:"kind"`
	SOPKey            string              `json:"sopKey,omitempty"`
	SOPName           string              `json:"sopName,omitempty"`
	RepoKey           string              `json:"repoKey,omitempty"`
	Objective         string              `json:"objective,omitempty"`
	ACIDs             []string            `json:"acIds,omitempty"`
	Needs             []string            `json:"needs,omitempty"`
	BatchIndex        int                 `json:"batchIndex"`
	Status            PlanNodeStatus      `json:"status"`
	PassCount         int                 `json:"passCount"`
	MaxIterations     int                 `json:"maxIterations,omitempty"`
	ContinueOnFailure bool                `json:"continueOnFailure,omitempty"`
	IsForEachParent   bool                `json:"isForEachParent,omitempty"`
	IsFinalGate       bool                `json:"isFinalGate,omitempty"`
	Checkpoint        *PlanCheckpointSpec `json:"checkpoint,omitempty"`
	HumanSignal       map[string]any      `json:"humanSignal,omitempty"`
	ErrorMessage      string              `json:"errorMessage,omitempty"`
	Steps             []StepProgress      `json:"steps,omitempty"`
	StartedAt         *time.Time          `json:"startedAt,omitempty"`
	FinishedAt        *time.Time          `json:"finishedAt,omitempty"`
}
