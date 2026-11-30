package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// StageOutcome is the structured StageExecutor verdict returned from Layer-2 back to Layer-1.
type StageOutcome string

const (
	StageOutcomeCompleted  StageOutcome = "completed"
	StageOutcomeNeedsHuman StageOutcome = "needs_human"
	StageOutcomeBlocked    StageOutcome = "blocked"
)

// StageActionKind identifies how a StageActivation is being executed.
type StageActionKind string

const (
	StageActionStart          StageActionKind = "start"
	StageActionResumeReply    StageActionKind = "resume_reply"
	StageActionRetryStep      StageActionKind = "retry_step"
	StageActionReplayFromStep StageActionKind = "replay_from_step"
)

// WorkspaceMode enforces repository access isolation per macro L1 stage.
type WorkspaceMode string

const (
	WorkspaceModeNoCode   WorkspaceMode = "no_code"
	WorkspaceModeReadOnly WorkspaceMode = "read_only"
	WorkspaceModeWritable WorkspaceMode = "writable"
)

// WorkspaceModeForStage returns the canonical repository isolation level for stageKey.
func WorkspaceModeForStage(stageKey domain.StageKey) WorkspaceMode {
	switch stageKey {
	case domain.StageClarify:
		return WorkspaceModeNoCode
	case domain.StagePlan:
		return WorkspaceModeReadOnly
	case domain.StageImplement:
		return WorkspaceModeWritable
	default:
		return WorkspaceModeReadOnly
	}
}

// StageInvocation is the thin L1 -> L2 execution request carrying frozen stage context.
type StageInvocation struct {
	Project                domain.Project
	Task                   domain.Task
	Run                    domain.Run
	Activation             domain.NodeActivation
	StageKey               domain.StageKey
	SOP                    domain.StageSOP
	WorkspaceMode          WorkspaceMode
	WorkspacePath          string
	EffectiveWorkspacePath string
	BaseCommitOverride     string
	PlanNodeID             string
	PlanNodeKey            string
	PlanNodeSpec           *domain.PlanNodeSpec
	UpstreamOutputs        map[string]map[string]any
	ItemPayloadJSON        string
	ItemIndex              int
	Action                 StageActionKind
	TargetStepKey          string
	PromptOverride         string
	ConversationContext    string
	ResumeSessionID        string
	ApprovedPlanMD         string
	ModelAlias             string
	ModelOverride          *domain.ModelSpec
	TriggeredBy            string
}

// WorkDir returns the effective repository workspace path for this invocation.
func (inv StageInvocation) WorkDir() string {
	if inv.EffectiveWorkspacePath != "" {
		return inv.EffectiveWorkspacePath
	}
	return inv.WorkspacePath
}

// StageResult is the thin L2 -> L1 handoff result; only L1 may mutate Run/Task/Gate/Receipt state.
type StageResult struct {
	Outcome             StageOutcome
	GatePayloadJSON     json.RawMessage
	DraftAttempt        *domain.NodeAttempt
	FinalAttempt        domain.NodeAttempt
	AllStepsSatisfied   bool
	LatestCheckerReport *domain.CheckerReport
	HeadCommit          string
	ChangedPaths        []string
	DiffPreview         string
	FailedStepKey       string
	ErrorMessage        string
}

// StageExecutor defines the clean boundary between Layer-1 DeliveryFlow and Layer-2 StageSOP execution.
type StageExecutor interface {
	ExecuteStage(ctx context.Context, inv StageInvocation) (StageResult, error)
}

// ResolveStageSOP resolves the StageSOP to freeze for (projectID, stageKey):
// project override -> legacy custom WorkflowTemplate projection -> platform default -> built-in default.
func (e *Engine) ResolveStageSOP(
	ctx context.Context,
	projectID string,
	stageKey domain.StageKey,
	fallbackTpl domain.WorkflowTemplate,
) domain.StageSOP {
	if !domain.SupportsStageSOP(stageKey) {
		return domain.StageSOP{}
	}
	if projectID != "" {
		if sop, err := e.store.GetStageSOP(ctx, projectID, stageKey); err == nil && len(sop.Steps) > 0 {
			return sop
		}
	}
	if sop, ok := domain.StageSOPFromLegacyTemplate(fallbackTpl, stageKey); ok {
		return sop
	}
	if sop, err := e.store.GetStageSOP(ctx, "", stageKey); err == nil && len(sop.Steps) > 0 {
		return sop
	}
	return domain.DefaultStageSOP(stageKey)
}

func isStageNotFoundErr(err error) bool {
	return err != nil && errors.Is(err, ErrInvalidAdvance)
}
