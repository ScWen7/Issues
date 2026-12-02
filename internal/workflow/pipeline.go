package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

const (
	// maxReviewDiffBytes caps the unified diff injected into an optional review prompt or stored preview.
	maxReviewDiffBytes = 24 * 1024
)

var (
	// ErrRunBusy indicates another execution is already running for this Run.
	ErrRunBusy = errors.New("该任务当前已有节点正在执行，请等待本轮结束")
	// ErrWorkspaceBusy is kept for compatibility; shared directories now queue instead of failing.
	ErrWorkspaceBusy = errors.New("目标工作目录正被另一条运行中的任务占用")
	// ErrInvalidAdvance indicates the Run cannot advance from its current state.
	ErrInvalidAdvance = errors.New("当前状态无法直接推进到下一阶段")
	// ErrCheckFailedNeedsAction indicates the deterministic check node failed and awaits explicit human action
	// ("return to implement" or "re-check"), never silently auto-restarting coding.
	ErrCheckFailedNeedsAction = errors.New("确定性检查未通过，请查看失败原因后手动点击「退回编码修复」或「重新检查」")
	// ErrHumanTakeoverActive indicates a human currently owns the implement workspace and must hand back first.
	ErrHumanTakeoverActive = errors.New("当前任务正处于人工接手状态，请先交还后再继续")
)

// AdvanceRunInput drives the Run forward to its next stage along its SOP template.
type AdvanceRunInput struct {
	RunID             string               `json:"runId"`
	ExpectedAttemptID string               `json:"expectedAttemptId,omitempty"`
	ModelAlias        string               `json:"modelAlias,omitempty"`
	PromptOverride    string               `json:"promptOverride,omitempty"`
	WorkspaceMode     domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	WorkspacePath     string               `json:"workspacePath,omitempty"`
	UseWorktree       bool                 `json:"useWorktree,omitempty"`
	DisableWorktree   bool                 `json:"disableWorktree,omitempty"`
	Async             bool                 `json:"async,omitempty"`
}

// ReturnToImplementInput explicitly bounces a failed deterministic check node back to implement -> check.
type ReturnToImplementInput struct {
	RunID           string               `json:"runId"`
	PlanNodeKey     string               `json:"planNodeKey,omitempty"`
	CheckNodeKey    string               `json:"checkNodeKey,omitempty"`
	PromptOverride  string               `json:"promptOverride,omitempty"`
	ModelAlias      string               `json:"modelAlias,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
}

// AdvancePlan describes the validated next Layer-1 stage step computed while holding the Run lock.
type AdvancePlan struct {
	TargetStageKey      domain.StageKey
	TargetNodeKey       string
	TargetNodeKind      string
	Action              StageActionKind
	PlanNodeKey         string `json:"planNodeKey,omitempty"`
	TargetStepKey       string
	RunDeliveryPipeline bool
	RefreshReceiptOnly  bool
	ClaimedActivationID string
	PromptOverride      string
	ModelAlias          string
	DisableWorktree     bool
}

// RunStageInput invokes a Layer-1 macro stage through StageExecutor and reconciles L1 state.
type RunStageInput struct {
	PreferredMemberID   string
	RunID               string
	StageKey            domain.StageKey
	ActivationID        string
	ForceNewActivation  bool
	TriggeredBy         string
	Action              StageActionKind
	PlanNodeKey         string
	TargetStepKey       string
	LatestCheckCommands []string
	PlanNodeTargetSteps map[string]string
	ModelAlias          string
	ModelOverride       *domain.ModelSpec
	PromptOverride      string
	ConversationContext string
	ResumeSessionID     string
	DisableWorktree     bool
}

// RetryStageStepInput retries a single L2 step (or cascades from it) within an existing StageActivation.
type RetryStageStepInput struct {
	RunID               string               `json:"runId"`
	StageKey            domain.StageKey      `json:"stageKey"`
	PlanNodeKey         string               `json:"planNodeKey,omitempty"`
	StepKey             string               `json:"stepKey"`
	LatestCheckCommands []string             `json:"latestCheckCommands,omitempty"`
	Cascade             bool                 `json:"cascade,omitempty"`
	ModelAlias          string               `json:"modelAlias,omitempty"`
	ModelOverride       *domain.ModelSpec    `json:"modelOverride,omitempty"`
	PromptOverride      string               `json:"promptOverride,omitempty"`
	Async               bool                 `json:"async,omitempty"`
	WorkspaceMode       domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree     bool                 `json:"disableWorktree,omitempty"`
}

// ReworkStageInput initiates a brand new L1 StageActivation (round+1) with the latest StageSOP snapshot.
type ReworkStageInput struct {
	RunID           string               `json:"runId"`
	StageKey        domain.StageKey      `json:"stageKey"`
	Reason          string               `json:"reason,omitempty"`
	ModelAlias      string               `json:"modelAlias,omitempty"`
	PromptOverride  string               `json:"promptOverride,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
}

// RepoWorkspaceState reports real-time git snapshot info for one repository workspace.
type RepoWorkspaceState struct {
	RepoKey              string `json:"repoKey"`
	WorkspacePath        string `json:"workspacePath"`
	Branch               string `json:"branch,omitempty"`
	CurrentSnapshot      string `json:"currentSnapshot,omitempty"`
	CurrentSnapshotShort string `json:"currentSnapshotShort,omitempty"`
	Dirty                bool   `json:"dirty"`
	MatchesLatestReceipt bool   `json:"matchesLatestReceipt"`
	DriftReason          string `json:"driftReason,omitempty"`
}

// WorkspaceState reports real-time git snapshot info for UI drift detection and acceptance verification.
type WorkspaceState struct {
	IsGitRepo            bool                 `json:"isGitRepo"`
	WorkspacePath        string               `json:"workspacePath"`
	Branch               string               `json:"branch,omitempty"`
	CurrentSnapshot      string               `json:"currentSnapshot,omitempty"`
	CurrentSnapshotShort string               `json:"currentSnapshotShort,omitempty"`
	Dirty                bool                 `json:"dirty"`
	MatchesLatestReceipt bool                 `json:"matchesLatestReceipt"`
	DriftReason          string               `json:"driftReason,omitempty"`
	RepoStates           []RepoWorkspaceState `json:"repoStates,omitempty"`
}

// InspectWorkspaceState captures the real-time git working tree snapshot (including untracked files)
// and checks whether it still matches the latest non-stale DeliveryReceipt.
func (e *Engine) InspectWorkspaceState(ctx context.Context, run domain.Run, receipts []domain.DeliveryReceipt) WorkspaceState {
	ws := WorkspaceState{
		WorkspacePath:        run.WorkspacePath,
		Branch:               run.WorktreeBranch,
		MatchesLatestReceipt: true,
	}
	var latestReceipt *domain.DeliveryReceipt
	for i := range receipts {
		if receipts[i].RunID != run.ID || receipts[i].Stale {
			continue
		}
		r := receiptForComparison(ctx, run, receipts[i])
		latestReceipt = &r
		break
	}

	if run.WorkspacePath != "" {
		if snap, err := e.workspace(run).Snapshot(ctx, run.WorkspacePath); err == nil && snap.IsGitRepo {
			ws.IsGitRepo = true
			if snap.Branch != "" {
				ws.Branch = snap.Branch
			}
			ws.CurrentSnapshot = snap.Token
			ws.CurrentSnapshotShort = runtime.FormatSnapshotShort(snap.Token)
			ws.Dirty = snap.Dirty
			if latestReceipt != nil {
				if stale, reason := latestReceipt.EvaluateStale(0, snap.Token); stale {
					ws.MatchesLatestReceipt, ws.DriftReason = false, reason
				}
			}
		}
	}

	if latestReceipt != nil && latestReceipt.HeadCommit != "" && run.WorkspacePath != "" && ws.CurrentSnapshot == "" {
		container := false
		if len(latestReceipt.RepoSnapshots) > 0 {
			proj, err := e.store.GetProject(ctx, run.ProjectID)
			container = err == nil && projectContainer(proj, run)
		}
		if !container {
			ws.MatchesLatestReceipt = false
			ws.DriftReason = "当前代码快照无法读取或工作区不可用，请检查工作区并重新验证后再验收"
		}
	}

	liveByRepo := make(map[string]string)
	var commitChecks []domain.CommitCheck
	if latestReceipt != nil {
		commitChecks = latestReceipt.CommitChecks()
	}

	if len(run.RepoWorkspaces) > 0 {
		keys := make([]string, 0, len(run.RepoWorkspaces))
		primaryKey := ""
		for k := range run.RepoWorkspaces {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if run.RepoWorkspaces[k].WorkspacePath == run.WorkspacePath && run.WorkspacePath != "" {
				primaryKey = k
				break
			}
		}

		ordered := make([]string, 0, len(keys)+1)
		seen := make(map[string]bool, len(keys)+1)
		if primaryKey != "" {
			ordered = append(ordered, primaryKey)
			seen[primaryKey] = true
		} else if ws.IsGitRepo && run.WorkspacePath != "" {
			ordered = append(ordered, "primary")
			seen["primary"] = true
		}
		for _, k := range keys {
			if !seen[k] {
				ordered = append(ordered, k)
				seen[k] = true
			}
		}

		ws.RepoStates = make([]RepoWorkspaceState, 0, len(ordered))
		for _, k := range ordered {
			rw, hasRW := run.RepoWorkspaces[k]
			rs := RepoWorkspaceState{
				RepoKey:              k,
				WorkspacePath:        run.WorkspacePath,
				Branch:               run.WorktreeBranch,
				MatchesLatestReceipt: true,
			}
			isPrimary := (k == primaryKey) || (!hasRW && k == "primary")
			if hasRW {
				rs.WorkspacePath = rw.WorkspacePath
				if rw.Branch != "" {
					rs.Branch = rw.Branch
				}
			}
			if isPrimary && ws.IsGitRepo {
				rs.Branch = ws.Branch
				rs.CurrentSnapshot = ws.CurrentSnapshot
				rs.CurrentSnapshotShort = ws.CurrentSnapshotShort
				rs.Dirty = ws.Dirty
			} else if rs.WorkspacePath != "" {
				if subSnap, sErr := e.workspace(run).Snapshot(ctx, rs.WorkspacePath); sErr == nil && subSnap.IsGitRepo {
					ws.IsGitRepo = true
					if subSnap.Branch != "" {
						rs.Branch = subSnap.Branch
					}
					rs.CurrentSnapshot = subSnap.Token
					rs.CurrentSnapshotShort = runtime.FormatSnapshotShort(subSnap.Token)
					rs.Dirty = subSnap.Dirty
					if subSnap.Dirty {
						ws.Dirty = true
					}
					if ws.Branch == "" {
						ws.Branch = rs.Branch
					}
					if ws.CurrentSnapshot == "" {
						ws.CurrentSnapshot = rs.CurrentSnapshot
						ws.CurrentSnapshotShort = rs.CurrentSnapshotShort
					}
				}
			}

			liveByRepo[k] = rs.CurrentSnapshot
			if latestReceipt != nil {
				expected := ""
				if latestReceipt.RepoSnapshots != nil {
					expected = latestReceipt.RepoSnapshots[k]
				}
				if expected == "" && isPrimary {
					expected = latestReceipt.HeadCommit
				}
				if expected != "" && !domain.SameSnapshotContent(rs.CurrentSnapshot, expected) {
					rs.MatchesLatestReceipt = false
					rs.DriftReason = fmt.Sprintf(
						"检测到仓库「%s」代码已变更（检查回执快照 %s，当前工作区 %s），请重新执行检查补齐最新证据后再验收",
						k,
						runtime.FormatSnapshotShort(expected),
						runtime.FormatSnapshotShort(rs.CurrentSnapshot),
					)
					if rs.CurrentSnapshot == "" {
						rs.DriftReason = fmt.Sprintf("仓库 %s 当前代码快照无法读取或工作区不可用，请检查工作区并重新验证后再验收", k)
					}
				}
				for _, check := range commitChecks {
					if (check.RepoKey == k || check.RepoKey == "" && isPrimary) && !check.Matches(rs.CurrentSnapshot) {
						rs.MatchesLatestReceipt, rs.DriftReason = false, check.DriftReason()
						break
					}
				}
				if !rs.MatchesLatestReceipt {
					ws.MatchesLatestReceipt = false
					if ws.DriftReason == "" {
						ws.DriftReason = rs.DriftReason
					}
				}
			}
			ws.RepoStates = append(ws.RepoStates, rs)
		}
	}
	if latestReceipt != nil && ws.MatchesLatestReceipt {
		if stale, reason := latestReceipt.EvaluateRepoSnapshotsStale(liveByRepo); stale {
			ws.MatchesLatestReceipt, ws.DriftReason = false, reason
		}
	}
	return ws
}

// planAdvanceLocked validates current Run state and determines the exact next L1 stage or verification step
// along run.EffectiveFlow() while the caller holds the Run lock.
func (e *Engine) planAdvanceLocked(ctx context.Context, in AdvanceRunInput) (AdvancePlan, domain.Run, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return AdvancePlan{}, domain.Run{}, err
	}
	if run.IsHumanTakeoverActive() {
		return AdvancePlan{}, run, ErrHumanTakeoverActive
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return AdvancePlan{}, domain.Run{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return AdvancePlan{}, run, fmt.Errorf("%w: 任务已验收通过", ErrInvalidAdvance)
	}
	gates, _ := e.store.ListHumanGatesByRun(ctx, run.ID)
	for _, g := range gates {
		if g.Status == domain.HumanGatePending {
			return AdvancePlan{}, run, fmt.Errorf("%w: 存在待确认决策卡（%s），请先完成拍板", ErrInvalidAdvance, g.Title)
		}
	}

	proj, _ := e.store.GetProject(ctx, run.ProjectID)
	hasOverride := in.WorkspaceMode != "" || strings.TrimSpace(in.WorkspacePath) != ""
	deferOverride := hasOverride && run.RunnerID == "" && e.runnerHub != nil
	if hasOverride && !deferOverride {
		if err := e.applyRunWorkspaceOverrideLocked(ctx, &run, proj, in.WorkspaceMode, in.WorkspacePath); err != nil {
			return AdvancePlan{}, run, err
		}
	}
	disableWT := resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, in.UseWorktree)

	activations, _ := e.store.ListNodeActivations(ctx, run.ID)
	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)

	latestActByStage := make(map[domain.StageKey]*domain.NodeActivation)
	for i := range activations {
		a := &activations[i]
		if sk := a.EffectiveStageKey(); sk != "" {
			latestActByStage[sk] = a
		}
	}

	// 1. Check if there is a pending acceptance_reject activation waiting to be claimed.
	for i := len(activations) - 1; i >= 0; i-- {
		act := activations[i]
		if act.Status == domain.NodeStatusPending && act.TriggeredBy == "acceptance_reject" {
			prompt := strings.TrimSpace(in.PromptOverride)
			if prompt == "" {
				if decisions, err := e.store.ListAcceptanceDecisionsByTask(ctx, task.ID); err == nil {
					for _, d := range decisions {
						if d.Outcome == domain.AcceptanceOutcomeRejected && d.Reason != "" {
							prompt = fmt.Sprintf("业务验收退回返工意见：%s", d.Reason)
							break
						}
					}
				}
			}
			sk := act.EffectiveStageKey()
			if sk == "" {
				sk = domain.StageImplement
			}
			return AdvancePlan{
				TargetStageKey:      sk,
				TargetNodeKey:       string(sk),
				TargetNodeKind:      string(sk),
				Action:              StageActionStart,
				RunDeliveryPipeline: sk == domain.StageImplement,
				ClaimedActivationID: act.ID,
				PromptOverride:      prompt,
				ModelAlias:          in.ModelAlias,
				DisableWorktree:     disableWT,
			}, run, nil
		}
	}

	flow := run.EffectiveFlow()
	var lastSucceeded *domain.NodeAttempt

	// 2. Walk the frozen L1 DeliveryFlow stages in deterministic order.
	for _, stage := range flow.Stages {
		if stage.Key == domain.StageAccept {
			receipts, _ := e.store.ListDeliveryReceiptsByTask(ctx, task.ID)
			var runReceipts []domain.DeliveryReceipt
			for _, r := range receipts {
				if r.RunID == run.ID {
					runReceipts = append(runReceipts, r)
				}
			}
			ws := e.InspectWorkspaceState(ctx, run, runReceipts)
			if len(runReceipts) == 0 || !ws.MatchesLatestReceipt || runReceipts[0].Stale {
				implAct := latestActByStage[domain.StageImplement]
				if implAct != nil && implAct.Status != domain.NodeStatusSkipped {
					if implAct.ExecutionPlan != nil && len(implAct.ExecutionPlan.Nodes) > 0 {
						defaultSOP := e.effectiveActivationSOP(ctx, run, domain.StageImplement, implAct)
						single := len(implAct.ExecutionPlan.Nodes) == 1 &&
							implAct.ExecutionPlan.Nodes[0].EffectiveKind() == domain.PlanNodeKindSubSOP &&
							implAct.ExecutionPlan.Nodes[0].ForEach == nil
						if single {
							nodeSpec := implAct.ExecutionPlan.Nodes[0]
							nodeSOP := resolvePlanNodeSOP(*implAct, domain.StagePlanNode{Spec: nodeSpec}, defaultSOP)
							if verifyKey := nodeSOP.FirstVerificationStepKey(); verifyKey != "" {
								return AdvancePlan{
									TargetStageKey:      domain.StageImplement,
									TargetNodeKey:       verifyKey,
									TargetNodeKind:      string(domain.StageImplement),
									Action:              StageActionReplayFromStep,
									PlanNodeKey:         nodeSpec.ID,
									TargetStepKey:       verifyKey,
									ClaimedActivationID: implAct.ID,
									PromptOverride:      in.PromptOverride,
									ModelAlias:          in.ModelAlias,
									DisableWorktree:     disableWT,
								}, run, nil
							}
						}
						if fgSOP, hasFG := implAct.SubSOPSnapshots[domain.SOPKeyFinalGate]; hasFG && len(fgSOP.Steps) > 0 {
							if verifyKey := fgSOP.FirstVerificationStepKey(); verifyKey != "" {
								return AdvancePlan{
									TargetStageKey:      domain.StageImplement,
									TargetNodeKey:       verifyKey,
									TargetNodeKind:      string(domain.StageImplement),
									Action:              StageActionReplayFromStep,
									PlanNodeKey:         domain.SOPKeyFinalGate,
									TargetStepKey:       verifyKey,
									ClaimedActivationID: implAct.ID,
									PromptOverride:      in.PromptOverride,
									ModelAlias:          in.ModelAlias,
									DisableWorktree:     disableWT,
								}, run, nil
							}
						} else if !single {
							return AdvancePlan{}, run, fmt.Errorf("%w: 工作区在多工作包交付后发生变动，请进入对应工作包手动重跑验证步骤", ErrInvalidAdvance)
						}
					} else {
						implSOP := e.effectiveActivationSOP(ctx, run, domain.StageImplement, implAct)
						if verifyKey := implSOP.FirstVerificationStepKey(); verifyKey != "" {
							return AdvancePlan{
								TargetStageKey:      domain.StageImplement,
								TargetNodeKey:       verifyKey,
								TargetNodeKind:      string(domain.StageImplement),
								Action:              StageActionReplayFromStep,
								TargetStepKey:       verifyKey,
								ClaimedActivationID: implAct.ID,
								PromptOverride:      in.PromptOverride,
								ModelAlias:          in.ModelAlias,
								DisableWorktree:     disableWT,
							}, run, nil
						}
					}
				}
				return AdvancePlan{
					TargetStageKey:     domain.StageAccept,
					TargetNodeKey:      string(domain.StageAccept),
					TargetNodeKind:     string(domain.StageAccept),
					RefreshReceiptOnly: true,
				}, run, nil
			}
			return AdvancePlan{}, run, fmt.Errorf("%w: 当前已到达人工验收节点，请在验收卡片完成通过或退回操作", ErrInvalidAdvance)
		}

		act := latestActByStage[stage.Key]
		if act != nil && act.Status == domain.NodeStatusSkipped {
			continue
		}
		sop := e.effectiveActivationSOP(ctx, run, stage.Key, act)

		// When a deterministic check step failed or a step is waiting for human arbitration inside this stage,
		// regular Advance MUST stop and require explicit human action.
		if stageHasBlockedCheck(act, sop, attempts) {
			return AdvancePlan{}, run, ErrCheckFailedNeedsAction
		}
		if stageHasWaitingHumanStep(stage.Key, act, sop, attempts) {
			return AdvancePlan{}, run, fmt.Errorf("%w: 当前实现阶段存在待人工仲裁的步骤，请在步骤卡片完成裁决或补充指令后继续", ErrInvalidAdvance)
		}

		if lastAtt, completed := stageCompletedFresh(act, sop, attempts); completed {
			lastSucceeded = lastAtt
			continue
		}

		if in.ExpectedAttemptID != "" && lastSucceeded != nil && in.ExpectedAttemptID != lastSucceeded.ID {
			return AdvancePlan{}, run, fmt.Errorf("%w: 上游阶段产出已更新，请刷新页面后重试", ErrInvalidAdvance)
		}

		if stage.Key == domain.StagePlan || stage.Key == domain.StageImplement {
			if bindErr := e.ensureRunWorkspaceBound(ctx, &run, &proj); bindErr != nil {
				return AdvancePlan{}, run, bindErr
			}
		}

		if deferOverride {
			if stage.Key == domain.StagePlan || stage.Key == domain.StageImplement {
				if err := e.applyRunWorkspaceOverrideLocked(ctx, &run, proj, in.WorkspaceMode, in.WorkspacePath); err != nil {
					return AdvancePlan{}, run, err
				}
			} else {
				if !in.WorkspaceMode.IsValid() {
					return AdvancePlan{}, run, fmt.Errorf("invalid workspaceMode %q", in.WorkspaceMode)
				}
				if in.WorkspaceMode != "" {
					run.WorkspaceMode = in.WorkspaceMode
				}
				run.WorkspacePath = strings.TrimSpace(in.WorkspacePath)
				run.UpdatedAt = time.Now().UTC()
				if err := e.store.UpdateRun(ctx, run); err != nil {
					return AdvancePlan{}, run, err
				}
			}
		}
		var claimedActID string
		if act != nil && act.Status != domain.NodeStatusSucceeded {
			claimedActID = act.ID
		}
		return AdvancePlan{
			TargetStageKey:      stage.Key,
			TargetNodeKey:       string(stage.Key),
			TargetNodeKind:      string(stage.Key),
			Action:              StageActionStart,
			RunDeliveryPipeline: stage.Key == domain.StageImplement,
			ClaimedActivationID: claimedActID,
			PromptOverride:      in.PromptOverride,
			ModelAlias:          in.ModelAlias,
			DisableWorktree:     disableWT,
		}, run, nil
	}

	return AdvancePlan{}, run, fmt.Errorf("%w: 无可推进的下游阶段", ErrInvalidAdvance)
}

func stageHasBlockedCheck(act *domain.NodeActivation, sop domain.StageSOP, attempts []domain.NodeAttempt) bool {
	if act == nil {
		return false
	}
	for _, st := range sop.Steps {
		if st.Kind != domain.StepKindCheck {
			continue
		}
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID == act.ID && a.EffectiveStepKey() == st.Key && !a.Stale {
				if a.Status == domain.NodeStatusFailed {
					return true
				}
				break
			}
		}
	}
	return false
}

func stageHasWaitingHumanStep(stageKey domain.StageKey, act *domain.NodeActivation, sop domain.StageSOP, attempts []domain.NodeAttempt) bool {
	if stageKey != domain.StageImplement || act == nil {
		return false
	}
	if act.Status == domain.NodeStatusWaitingHuman {
		return true
	}
	for _, st := range sop.Steps {
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID == act.ID && a.EffectiveStepKey() == st.Key && !a.Stale {
				if a.Status == domain.NodeStatusWaitingHuman {
					return true
				}
				break
			}
		}
	}
	return false
}

func stageCompletedFresh(act *domain.NodeActivation, sop domain.StageSOP, attempts []domain.NodeAttempt) (*domain.NodeAttempt, bool) {
	if act == nil || act.Status != domain.NodeStatusSucceeded || len(sop.Steps) == 0 {
		return nil, false
	}
	useFallback := act.SOPSnapshot == nil
	var lastSucceeded *domain.NodeAttempt
	for _, st := range sop.Steps {
		var found *domain.NodeAttempt
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID == act.ID && a.EffectiveStepKey() == st.Key && !a.Stale {
				found = &attempts[i]
				break
			}
		}
		if found == nil && useFallback {
			for i := len(attempts) - 1; i >= 0; i-- {
				a := attempts[i]
				if a.EffectiveStageKey() == sop.StageKey && a.EffectiveStepKey() == st.Key && !a.Stale {
					found = &attempts[i]
					break
				}
			}
		}
		if found == nil || found.Status != domain.NodeStatusSucceeded {
			return nil, false
		}
		lastSucceeded = found
	}
	return lastSucceeded, true
}

// AdvanceRun acquires the Run lock first, validates the next SOP step inside the lock, and executes it synchronously.
func (e *Engine) AdvanceRun(ctx context.Context, in AdvanceRunInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)

	plan, run, err := e.planAdvanceLocked(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	return e.executeAdvancePlanLocked(ctx, run.ID, plan)
}

// StartAdvanceAsync acquires the Run lock first, validates the next SOP step inside the lock,
// and launches execution asynchronously without releasing the lock in between.
func (e *Engine) StartAdvanceAsync(ctx context.Context, in AdvanceRunInput) (AdvancePlan, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return AdvancePlan{}, err
	}
	plan, run, err := e.planAdvanceLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return AdvancePlan{}, err
	}

	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(run.ID, cancel)
	go func() {
		defer e.releaseRunLock(run.ID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartAdvanceAsync", "runId", run.ID, "target", plan.TargetNodeKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.executeAdvancePlanLocked(bgCtx, run.ID, plan); execErr != nil {
			slog.Warn("async advance finished with error", "runId", run.ID, "target", plan.TargetNodeKey, "err", execErr)
		}
	}()
	return plan, nil
}

// ReturnCheckToImplement explicitly returns a failed deterministic check step back to implement -> check.
func (e *Engine) ReturnCheckToImplement(ctx context.Context, in ReturnToImplementInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)

	stageIn, err := e.prepareReturnToImplementLocked(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	return e.runStageLocked(ctx, stageIn)
}

// StartReturnCheckToImplementAsync validates and starts an explicit return-to-implement rework asynchronously.
func (e *Engine) StartReturnCheckToImplementAsync(ctx context.Context, in ReturnToImplementInput) (AdvancePlan, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return AdvancePlan{}, err
	}
	stageIn, err := e.prepareReturnToImplementLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return AdvancePlan{}, err
	}

	plan := AdvancePlan{
		TargetStageKey:      stageIn.StageKey,
		TargetNodeKey:       stageIn.TargetStepKey,
		TargetNodeKind:      string(stageIn.StageKey),
		Action:              stageIn.Action,
		TargetStepKey:       stageIn.TargetStepKey,
		ClaimedActivationID: stageIn.ActivationID,
		RunDeliveryPipeline: true,
		PromptOverride:      stageIn.PromptOverride,
		ModelAlias:          stageIn.ModelAlias,
	}

	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartReturnCheckToImplementAsync", "runId", in.RunID, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, stageIn); execErr != nil {
			slog.Warn("async return-to-implement finished with error", "runId", in.RunID, "err", execErr)
		}
	}()
	return plan, nil
}

func (e *Engine) prepareReturnToImplementLocked(ctx context.Context, in ReturnToImplementInput) (RunStageInput, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return RunStageInput{}, err
	}
	flow := run.EffectiveFlow()
	if run.IsHumanTakeoverActive() {
		return RunStageInput{}, ErrHumanTakeoverActive
	}
	if !flow.HasStage(domain.StageImplement) {
		return RunStageInput{}, fmt.Errorf("%w: 当前研发流程不包含开发实现阶段", ErrInvalidAdvance)
	}
	implAct, hasAct := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !hasAct {
		return RunStageInput{}, fmt.Errorf("%w: 开发实现阶段尚未启动", ErrInvalidAdvance)
	}

	rawCheckKey := strings.TrimSpace(in.CheckNodeKey)
	if implAct.ExecutionPlan != nil && len(implAct.ExecutionPlan.Nodes) > 0 {
		targetPN, allPNs, sop, err := e.resolveStageStepRetryTargetLocked(ctx, run, implAct, domain.StageImplement, in.PlanNodeKey)
		if err != nil {
			return RunStageInput{}, err
		}
		primaryKey := sop.PrimaryAgentStepKey()
		if primaryKey == "" {
			return RunStageInput{}, fmt.Errorf("%w: 工作包 %q 的冻结 SOP 不包含编码步骤，无法退回修复", ErrInvalidAdvance, targetPN.NodeKey)
		}
		checkKey := rawCheckKey
		if checkKey == "" {
			checkKey = sop.FirstVerificationStepKey()
			if checkKey == "" {
				checkKey = "check"
			}
		}

		attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
		if err != nil {
			return RunStageInput{}, err
		}
		var latestCheckReport *domain.CheckerReport
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID != implAct.ID || a.PlanNodeID != targetPN.ID || a.Stale {
				continue
			}
			matchesStep := a.EffectiveStepKey() == checkKey || (rawCheckKey == "" && a.StepKind == domain.StepKindCheck)
			if matchesStep && a.ArtifactsJSON != "" {
				var parsed struct {
					CheckerReport *domain.CheckerReport `json:"checkerReport"`
				}
				if json.Unmarshal([]byte(a.ArtifactsJSON), &parsed) == nil && parsed.CheckerReport != nil {
					latestCheckReport = parsed.CheckerReport
					break
				}
			}
		}

		staleReason := fmt.Sprintf("工作包 %s 从确定性检查人工退回编码修复，重置其及下游证据", targetPN.NodeKey)
		if err := e.resetPlanNodeAndDownstreamForStepRetryLocked(ctx, run, implAct, targetPN, allPNs, staleReason); err != nil {
			return RunStageInput{}, err
		}

		if err := recordRework(ctx, e.store, run, primaryKey, in.PromptOverride); err != nil {
			return RunStageInput{}, err
		}
		instruction := buildCheckReturnInstruction(latestCheckReport, in.PromptOverride)
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":       "check_returned_to_implement",
			"stageKey":    domain.StageImplement,
			"planNodeKey": targetPN.NodeKey,
			"stepKey":     primaryKey,
			"nodeKey":     primaryKey,
			"message":     fmt.Sprintf("人工确认退回工作包「%s」编码修复，已将确定性检查失败细节带入编码步骤…", targetPN.NodeKey),
		})
		return RunStageInput{
			RunID:           run.ID,
			StageKey:        domain.StageImplement,
			ActivationID:    implAct.ID,
			TriggeredBy:     "check_return",
			DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
			Action:          StageActionReplayFromStep,
			PlanNodeKey:     targetPN.NodeKey,
			TargetStepKey:   primaryKey,
			PromptOverride:  instruction,
			ModelAlias:      in.ModelAlias,
		}, nil
	}

	if strings.TrimSpace(in.PlanNodeKey) != "" {
		return RunStageInput{}, fmt.Errorf("%w: 当前阶段未启用工作包编排，不能指定 planNodeKey", ErrInvalidAdvance)
	}
	sop := e.effectiveActivationSOP(ctx, run, domain.StageImplement, &implAct)
	checkKey := rawCheckKey
	if checkKey == "" {
		checkKey = sop.FirstVerificationStepKey()
		if checkKey == "" {
			checkKey = "check"
		}
	}

	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
	var latestCheckReport *domain.CheckerReport
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ActivationID != implAct.ID || a.Stale {
			continue
		}
		if (a.EffectiveStepKey() == checkKey || (rawCheckKey == "" && a.StepKind == domain.StepKindCheck)) && a.ArtifactsJSON != "" {
			var parsed struct {
				CheckerReport *domain.CheckerReport `json:"checkerReport"`
			}
			if json.Unmarshal([]byte(a.ArtifactsJSON), &parsed) == nil && parsed.CheckerReport != nil {
				latestCheckReport = parsed.CheckerReport
				break
			}
		}
	}

	instruction := buildCheckReturnInstruction(latestCheckReport, in.PromptOverride)
	primaryKey := sop.PrimaryAgentStepKey()
	if err := recordRework(ctx, e.store, run, primaryKey, in.PromptOverride); err != nil {
		return RunStageInput{}, err
	}
	if downstream := sop.DownstreamStepKeys(primaryKey); len(downstream) > 0 {
		_ = e.store.MarkAttemptsStaleByActivation(ctx, implAct.ID, downstream, "已从确定性检查人工退回编码修复")
	}

	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":    "check_returned_to_implement",
		"stageKey": domain.StageImplement,
		"stepKey":  primaryKey,
		"nodeKey":  primaryKey,
		"message":  "人工确认退回编码修复，已将确定性检查失败细节带入本轮编码步骤…",
	})

	return RunStageInput{
		RunID:           run.ID,
		StageKey:        domain.StageImplement,
		ActivationID:    implAct.ID,
		TriggeredBy:     "check_return",
		DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
		Action:          StageActionReplayFromStep,
		TargetStepKey:   primaryKey,
		PromptOverride:  instruction,
		ModelAlias:      in.ModelAlias,
	}, nil
}

func (e *Engine) executeAdvancePlanLocked(ctx context.Context, runID string, plan AdvancePlan) (domain.NodeAttempt, error) {
	if plan.RefreshReceiptOnly {
		return e.refreshDeliveryReceiptLocked(ctx, runID)
	}
	sk := plan.TargetStageKey
	if sk == "" {
		sk = domain.StageKey(plan.TargetNodeKind)
	}
	if !domain.IsValidStageKey(sk) {
		sk = domain.StageKey(plan.TargetNodeKey)
	}
	action := plan.Action
	if action == "" {
		action = StageActionStart
	}
	return e.runStageLocked(ctx, RunStageInput{
		RunID:           runID,
		StageKey:        sk,
		ActivationID:    plan.ClaimedActivationID,
		TriggeredBy:     "edge",
		Action:          action,
		PlanNodeKey:     plan.PlanNodeKey,
		TargetStepKey:   plan.TargetStepKey,
		ModelAlias:      plan.ModelAlias,
		PromptOverride:  plan.PromptOverride,
		DisableWorktree: plan.DisableWorktree,
	})
}

// RetryStageStep retries a single L2 step (or cascades to downstream steps) inside the existing StageActivation.
func (e *Engine) RetryStageStep(ctx context.Context, in RetryStageStepInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)

	stageIn, err := e.prepareRetryStageStepLocked(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	return e.runStageLocked(ctx, stageIn)
}

// StartRetryStageStepAsync validates a step retry under lock and executes asynchronously.
func (e *Engine) StartRetryStageStepAsync(ctx context.Context, in RetryStageStepInput) error {
	var retryKey string
	if in.StageKey == domain.StageImplement {
		retryKey = in.PlanNodeKey
	}
	if err := e.acquireRunLockForRetry(in.RunID, &ctx, retryKey); err != nil {
		if errors.Is(err, ErrRunBusy) && in.StageKey == domain.StageImplement && in.Cascade && in.PlanNodeKey != "" {
			return e.submitParallelStepRetry(ctx, in)
		}
		return err
	}
	stageIn, err := e.prepareRetryStageStepLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return err
	}
	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartRetryStageStepAsync", "runId", in.RunID, "stage", in.StageKey, "step", in.StepKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, stageIn); execErr != nil {
			slog.Warn("async stage step retry finished with error", "runId", in.RunID, "stage", in.StageKey, "step", in.StepKey, "err", execErr)
		}
	}()
	return nil
}

func (e *Engine) prepareRetryStageStepLocked(ctx context.Context, in RetryStageStepInput) (RunStageInput, error) {
	if !domain.IsValidStageKey(in.StageKey) {
		return RunStageInput{}, fmt.Errorf("阶段标识 %q 不合法", in.StageKey)
	}
	if !domain.SupportsStageSOP(in.StageKey) {
		return RunStageInput{}, fmt.Errorf("人工验收阶段不支持 SOP 步骤重试")
	}
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return RunStageInput{}, err
	}
	if run.IsHumanTakeoverActive() {
		return RunStageInput{}, ErrHumanTakeoverActive
	}
	if !run.EffectiveFlow().HasStage(in.StageKey) {
		return RunStageInput{}, fmt.Errorf("当前研发流程不包含阶段 %s", in.StageKey)
	}
	if task, tErr := e.store.GetTask(ctx, run.TaskID); tErr == nil {
		if err := e.enforceStagePreconditionsLocked(ctx, run, task, in.StageKey); err != nil {
			return RunStageInput{}, err
		}
	}
	act, ok := e.latestStageActivation(ctx, run.ID, in.StageKey)
	if !ok {
		return RunStageInput{}, fmt.Errorf("%w: 阶段 %s 尚未启动，请先推进到该阶段", ErrInvalidAdvance, domain.StageDisplayName(in.StageKey))
	}
	targetPN, allPNs, sop, err := e.resolveStageStepRetryTargetLocked(ctx, run, act, in.StageKey, in.PlanNodeKey)
	if err != nil {
		return RunStageInput{}, err
	}
	if targetPN != nil && targetPN.ParentNodeKey != "" && targetPN.Status != domain.PlanNodeStatusWaitingHuman && targetPN.Status != domain.PlanNodeStatusFailed && targetPN.Status != domain.PlanNodeStatusPending {
		return RunStageInput{}, fmt.Errorf("%w: 子工作包已结束", ErrInvalidAdvance)
	}
	step, found := sop.StepByKey(strings.TrimSpace(in.StepKey))
	if !found {
		if targetPN != nil {
			return RunStageInput{}, fmt.Errorf("%w: 步骤 %q 不存在于工作包 %q 的冻结 SOP (%s) 中", ErrInvalidAdvance, in.StepKey, targetPN.NodeKey, sop.Name)
		}
		return RunStageInput{}, fmt.Errorf("步骤 %q 不存在于阶段 %s 当前冻结的 SOP 中", in.StepKey, in.StageKey)
	}
	if in.LatestCheckCommands != nil {
		if in.StageKey != domain.StageImplement || targetPN == nil || targetPN.ParentNodeKey != "" ||
			targetPN.Spec.ForEach != nil || targetPN.Spec.Loop != nil || targetPN.NodeKey == domain.SOPKeyFinalGate ||
			targetPN.Status != domain.PlanNodeStatusFailed || step.Kind != domain.StepKindCheck {
			return RunStageInput{}, fmt.Errorf("%w: 仅失败工作包的构建检查支持采用最新命令", ErrInvalidAdvance)
		}
		attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
		if err != nil {
			return RunStageInput{}, err
		}
		var latest *domain.NodeAttempt
		for i := range attempts {
			attempt := &attempts[i]
			if attempt.ActivationID == act.ID && attempt.PlanNodeID == targetPN.ID && attempt.EffectiveStepKey() == step.Key {
				latest = attempt
			}
		}
		if latest == nil || latest.Status != domain.NodeStatusFailed || latest.Stale {
			return RunStageInput{}, fmt.Errorf("%w: 当前检查已变更，请刷新后重试", ErrInvalidAdvance)
		}
		sopKey := targetPN.Spec.EffectiveSOPKey()
		currentSOP, err := e.store.GetStageSOPByKey(ctx, run.ProjectID, in.StageKey, sopKey)
		if errors.Is(err, repo.ErrNotFound) && sopKey == domain.SOPKeyDefault {
			currentSOP, err = e.store.GetStageSOPByKey(ctx, "", in.StageKey, sopKey)
		}
		if err != nil {
			return RunStageInput{}, err
		}
		currentStep, exists := currentSOP.StepByKey(step.Key)
		if !exists || currentStep.Kind != domain.StepKindCheck || len(in.LatestCheckCommands) == 0 ||
			!slices.Equal(currentStep.Commands, in.LatestCheckCommands) {
			return RunStageInput{}, fmt.Errorf("%w: 最新构建命令已变更，请刷新后重试", ErrInvalidAdvance)
		}
	}

	action := StageActionRetryStep
	trig := "retry_step"
	if in.Cascade {
		action = StageActionReplayFromStep
		trig = "replay_step"
	}

	var planNodeKey string
	if targetPN != nil {
		planNodeKey = targetPN.NodeKey
		staleReason := fmt.Sprintf("工作包 %s 重试步骤 %s，重置其下游及关联工作包证据", targetPN.NodeKey, step.Key)
		if err := e.resetPlanNodeAndDownstreamForStepRetryLocked(ctx, run, act, targetPN, allPNs, staleReason); err != nil {
			return RunStageInput{}, err
		}
	} else if in.StageKey == domain.StageImplement {
		markRunReceiptsStale(ctx, e.store, run.ID, run.TaskID, fmt.Sprintf("阶段 %s 的步骤 %s 已重新执行，旧回执已标为 stale", in.StageKey, step.Key))
	}

	return RunStageInput{
		RunID:               run.ID,
		StageKey:            in.StageKey,
		ActivationID:        act.ID,
		TriggeredBy:         trig,
		Action:              action,
		PlanNodeKey:         planNodeKey,
		TargetStepKey:       step.Key,
		LatestCheckCommands: slices.Clone(in.LatestCheckCommands),
		ModelAlias:          in.ModelAlias,
		ModelOverride:       in.ModelOverride,
		PromptOverride:      in.PromptOverride,
		DisableWorktree:     resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
	}, nil
}

// ReworkStage starts a fresh round+1 L1 StageActivation (freezing latest Project StageSOP) and runs it from step 0.
func (e *Engine) ReworkStage(ctx context.Context, in ReworkStageInput) (domain.NodeAttempt, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(in.RunID)

	stageIn, err := e.prepareReworkStageLocked(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	return e.runStageLocked(ctx, stageIn)
}

// StartReworkStageAsync validates stage rework under lock and launches asynchronously.
func (e *Engine) StartReworkStageAsync(ctx context.Context, in ReworkStageInput) error {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return err
	}
	stageIn, err := e.prepareReworkStageLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return err
	}
	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartReworkStageAsync", "runId", in.RunID, "stage", in.StageKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, stageIn); execErr != nil {
			slog.Warn("async stage rework finished with error", "runId", in.RunID, "stage", in.StageKey, "err", execErr)
		}
	}()
	return nil
}

func (e *Engine) prepareReworkStageLocked(ctx context.Context, in ReworkStageInput) (RunStageInput, error) {
	if !domain.IsValidStageKey(in.StageKey) || !domain.SupportsStageSOP(in.StageKey) {
		return RunStageInput{}, fmt.Errorf("阶段 %q 不支持发起阶段返工", in.StageKey)
	}
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return RunStageInput{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return RunStageInput{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return RunStageInput{}, fmt.Errorf("%w: 任务已验收通过，不能直接退回主线返工", ErrInvalidAdvance)
	}
	if run.IsHumanTakeoverActive() {
		return RunStageInput{}, ErrHumanTakeoverActive
	}
	flow := run.EffectiveFlow()
	if !flow.HasStage(in.StageKey) {
		return RunStageInput{}, fmt.Errorf("当前研发流程不包含阶段 %s", in.StageKey)
	}
	if err := e.enforceStagePreconditionsLocked(ctx, run, task, in.StageKey); err != nil {
		return RunStageInput{}, err
	}

	var convContext string
	if in.StageKey == domain.StageClarify || in.StageKey == domain.StagePlan {
		attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
		var priorAgent []domain.NodeAttempt
		for _, a := range attempts {
			if a.EffectiveStageKey() == in.StageKey && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && a.Status != domain.NodeStatusFailed {
				priorAgent = append(priorAgent, a)
			}
		}
		convContext = buildConversationContext(priorAgent, string(in.StageKey))
	}

	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = fmt.Sprintf("阶段 %s 已主动发起新一轮返工，下游产物与回执已标为 stale", domain.StageDisplayName(in.StageKey))
	}
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := invalidateDownstreamLocked(ctx, tx, run, in.StageKey, reason, true); err != nil {
			return err
		}
		return recordRework(ctx, tx, run, string(in.StageKey), reason)
	}); err != nil {
		return RunStageInput{}, err
	}

	prompt := strings.TrimSpace(in.PromptOverride)
	if strings.TrimSpace(in.Reason) != "" {
		if prompt != "" {
			prompt = fmt.Sprintf("本轮返工原因：%s\n\n%s", strings.TrimSpace(in.Reason), prompt)
		} else {
			prompt = fmt.Sprintf("本轮返工原因：%s", strings.TrimSpace(in.Reason))
		}
	}
	return RunStageInput{
		RunID:               run.ID,
		StageKey:            in.StageKey,
		ForceNewActivation:  true,
		TriggeredBy:         "rework",
		Action:              StageActionStart,
		PromptOverride:      prompt,
		ConversationContext: convContext,
		ModelAlias:          in.ModelAlias,
		DisableWorktree:     resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
	}, nil
}

// SkipStageInput explicitly skips an optional macro stage (clarify or plan) when CanSkip is enabled.
type SkipStageInput struct {
	RunID       string          `json:"runId"`
	StageKey    domain.StageKey `json:"stageKey"`
	Reason      string          `json:"reason,omitempty"`
	AutoAdvance *bool           `json:"autoAdvance,omitempty"`
	Async       bool            `json:"async,omitempty"`
}

// SkipStageResult reports the outcome of skipping an optional macro stage and optional auto-advance.
type SkipStageResult struct {
	Skipped      bool            `json:"skipped"`
	StageKey     domain.StageKey `json:"stageKey"`
	NextStageKey domain.StageKey `json:"nextStageKey,omitempty"`
	NextStarted  bool            `json:"nextStarted"`
	Reason       string          `json:"reason,omitempty"`
}

// SkipStage is disabled under the mandatory 4-stage lifecycle (clarify & plan cannot be skipped).
func (e *Engine) SkipStage(ctx context.Context, in SkipStageInput) (SkipStageResult, error) {
	return SkipStageResult{}, fmt.Errorf("%w: 需求澄清与技术方案阶段为必经阶段，不支持跳过", ErrInvalidAdvance)
}

// validateStageVerificationStepsLocked guarantees that any configured check/review steps in a stage SOP
// succeeded after the latest draft agent attempt and are non-stale before human approval is granted.
func (e *Engine) validateStageVerificationStepsLocked(
	ctx context.Context,
	run domain.Run,
	act domain.NodeActivation,
	attempts []domain.NodeAttempt,
	draftAttempt domain.NodeAttempt,
	stageLabel string,
) error {
	if act.Status == domain.NodeStatusRunning {
		return fmt.Errorf("%w: %s阶段仍有步骤正在执行，请等待完成后再确认", ErrInvalidAdvance, stageLabel)
	}
	sop := e.effectiveActivationSOP(ctx, run, act.EffectiveStageKey(), &act)
	draftIdx := -1
	for i := range attempts {
		if attempts[i].ID == draftAttempt.ID {
			draftIdx = i
			break
		}
	}
	for _, st := range sop.Steps {
		if st.Kind != domain.StepKindCheck && st.Kind != domain.StepKindReview {
			continue
		}
		var latestStepAtt *domain.NodeAttempt
		latestIdx := -1
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.ActivationID == act.ID && a.EffectiveStepKey() == st.Key {
				latestStepAtt = &attempts[i]
				latestIdx = i
				break
			}
		}
		if latestStepAtt == nil || latestStepAtt.Stale || (draftIdx >= 0 && latestIdx <= draftIdx) {
			return fmt.Errorf("%w: %s尚未完成已配置的检查/审查步骤「%s」，请先执行完成再批准", ErrInvalidAdvance, stageLabel, st.Name)
		}
		if latestStepAtt.Status != domain.NodeStatusSucceeded {
			return fmt.Errorf("%w: %s检查/审查步骤「%s」未通过（状态：%s），不能批准进入下一阶段", ErrInvalidAdvance, stageLabel, st.Name, latestStepAtt.Status)
		}
		if st.Kind == domain.StepKindCheck && st.BindToCommit {
			head, _ := runtime.ParseSnapshotToken(latestStepAtt.HeadCommit)
			check := domain.CommitCheck{Step: st.Name, Commit: head}
			live, err := e.workspace(run).Snapshot(ctx, act.WorkspacePath)
			if err != nil || !check.Matches(live.Token) {
				return fmt.Errorf("%w: %s", ErrInvalidAdvance, check.DriftReason())
			}
		}
	}
	return nil
}

// enforceStagePreconditionsLocked closes direct execution bypasses (e.g. calling ExecuteNode/ReworkStage on
// implement before clarify/plan are approved and frozen for the active AgreementVersion).
func (e *Engine) enforceStagePreconditionsLocked(
	ctx context.Context,
	run domain.Run,
	task domain.Task,
	targetStage domain.StageKey,
) error {
	flow := run.EffectiveFlow()
	if !flow.HasStage(targetStage) {
		return fmt.Errorf("%w: 当前研发流程不包含阶段 %s", ErrInvalidAdvance, domain.StageDisplayName(targetStage))
	}
	if task.ID == "" {
		if loaded, err := e.store.GetTask(ctx, run.TaskID); err == nil {
			task = loaded
		}
	}
	activations, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return err
	}
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return err
	}
	gates, _ := e.store.ListHumanGatesByRun(ctx, run.ID)

	latestByStage := make(map[domain.StageKey]*domain.NodeActivation, 4)
	for i := range activations {
		a := &activations[i]
		if sk := a.EffectiveStageKey(); sk != "" {
			latestByStage[sk] = a
		}
	}
	hasPendingGate := func(sk domain.StageKey) bool {
		for _, g := range gates {
			if g.Status == domain.HumanGatePending && g.NodeKey == string(sk) {
				return true
			}
		}
		return false
	}

	if targetStage == domain.StagePlan || targetStage == domain.StageImplement {
		if flow.HasStage(domain.StageClarify) {
			clarifyAct := latestByStage[domain.StageClarify]
			if clarifyAct == nil {
				return fmt.Errorf("%w: 请先完成并冻结「需求澄清」阶段后再进入「%s」", ErrInvalidAdvance, domain.StageDisplayName(targetStage))
			}
			// Historical Runs that already recorded clarify=skipped prior to R1 may finish cleanly;
			// all active/new Runs require clarify=succeeded with no pending clarify gate.
			if clarifyAct.Status != domain.NodeStatusSkipped {
				if clarifyAct.Status != domain.NodeStatusSucceeded || hasPendingGate(domain.StageClarify) {
					return fmt.Errorf("%w: 「需求澄清」尚未确认冻结，不能直接进入「%s」", ErrInvalidAdvance, domain.StageDisplayName(targetStage))
				}
			}
		}
	}

	if targetStage == domain.StageImplement && flow.HasStage(domain.StagePlan) {
		planAct := latestByStage[domain.StagePlan]
		if planAct == nil {
			return fmt.Errorf("%w: 请先完成并批准「技术方案」后再开始开发实现", ErrInvalidAdvance)
		}
		if planAct.Status != domain.NodeStatusSkipped {
			if planAct.Status != domain.NodeStatusSucceeded || hasPendingGate(domain.StagePlan) {
				return fmt.Errorf("%w: 「技术方案」尚未批准，不能直接进入「开发实现」", ErrInvalidAdvance)
			}
			var latestPlanDraft *domain.NodeAttempt
			for i := len(attempts) - 1; i >= 0; i-- {
				a := attempts[i]
				if a.ActivationID == planAct.ID && (a.StepKind == "" || a.StepKind == domain.StepKindAgent) && !a.Stale && a.Status == domain.NodeStatusSucceeded {
					latestPlanDraft = &attempts[i]
					break
				}
			}
			if latestPlanDraft == nil {
				return fmt.Errorf("%w: 缺少有效已批准的技术方案草案，不能进入「开发实现」", ErrInvalidAdvance)
			}
			if task.AgreementVersion > 0 && latestPlanDraft.AgreementVersion > 0 && latestPlanDraft.AgreementVersion != task.AgreementVersion {
				return fmt.Errorf("%w: 已批准技术方案基于旧口径 v%d（当前口径 v%d），请先更新并批准技术方案", ErrInvalidAdvance, latestPlanDraft.AgreementVersion, task.AgreementVersion)
			}
			if err := e.validateStageVerificationStepsLocked(ctx, run, *planAct, attempts, *latestPlanDraft, "技术方案"); err != nil {
				return err
			}
		}
	}
	return nil
}

// runStageLocked is the single Layer-1 stage coordinator that claims/creates a StageActivation,
// freezes the StageSOP snapshot, delegates execution to StageExecutor, and commits L1 state/gates/receipts.
func (e *Engine) runStageLocked(ctx context.Context, in RunStageInput) (domain.NodeAttempt, error) {
	if in.PreferredMemberID != "" {
		ctx = WithPreferredMemberID(ctx, in.PreferredMemberID)
	}
	if !domain.SupportsStageSOP(in.StageKey) {
		return domain.NodeAttempt{}, fmt.Errorf("阶段 %q 不支持 SOP 执行", in.StageKey)
	}
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	if err := e.enforceStagePreconditionsLocked(ctx, run, task, in.StageKey); err != nil {
		return domain.NodeAttempt{}, err
	}

	if in.StageKey == domain.StagePlan || in.StageKey == domain.StageImplement {
		if bindErr := e.ensureRunWorkspaceBound(ctx, &run, &proj); bindErr != nil {
			return domain.NodeAttempt{}, bindErr
		}
	}
	in.DisableWorktree = run.WorkspaceMode != domain.WorkspaceModeNewWorktree && resolveDisableWorktree(run, "", in.DisableWorktree, false)
	if in.StageKey == domain.StageImplement && in.DisableWorktree && run.WorkspaceMode == "" {
		run.WorkspaceMode = domain.WorkspaceModeLocal
	}
	if in.StageKey == domain.StageImplement && !in.DisableWorktree {
		if wtErr := e.ensureImplementWorktreeLocked(ctx, &run, proj, in.DisableWorktree); wtErr != nil {
			return domain.NodeAttempt{}, wtErr
		}
	}

	action := in.Action
	if action == "" {
		action = StageActionStart
	}
	triggeredBy := in.TriggeredBy
	if triggeredBy == "" {
		triggeredBy = "edge"
	}

	activations, err := e.store.ListNodeActivations(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	allAttempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	var act domain.NodeActivation
	round := 1
	foundExisting := false
	for _, a := range activations {
		if a.EffectiveStageKey() == in.StageKey && a.BranchKey == "main" {
			if a.Round >= round {
				round = a.Round + 1
			}
			if !in.ForceNewActivation {
				if in.ActivationID != "" && a.ID == in.ActivationID {
					act = a
					foundExisting = true
				} else if in.ActivationID == "" {
					if action == StageActionRetryStep || action == StageActionReplayFromStep || action == StageActionResumeReply {
						act = a
						foundExisting = true
					} else if a.Status != domain.NodeStatusSucceeded {
						act = a
						foundExisting = true
					}
				}
			}
		}
	}

	now := time.Now().UTC()
	if !foundExisting {
		resolvedSOP := e.ResolveStageSOP(ctx, proj.ID, in.StageKey, run.TemplateSnapshot)
		act = domain.NodeActivation{
			ID:            uuid.NewString(),
			RunID:         run.ID,
			NodeKey:       string(in.StageKey),
			StageKey:      in.StageKey,
			SOPSnapshot:   &resolvedSOP,
			BranchKey:     "main",
			WorkspacePath: run.WorkspacePath,
			Round:         round,
			Status:        domain.NodeStatusRunning,
			TriggeredBy:   triggeredBy,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if in.StageKey == domain.StageImplement && in.ForceNewActivation {
			for i := len(activations) - 1; i >= 0; i-- {
				prev := activations[i]
				if prev.EffectiveStageKey() == domain.StageImplement && prev.ExecutionPlan != nil {
					act.ExecutionPlan, act.SubSOPSnapshots = prev.ExecutionPlan, prev.SubSOPSnapshots
					if prev.SOPSnapshot != nil {
						act.SOPSnapshot = prev.SOPSnapshot
					}
					break
				}
			}
		}
		act.HarnessSnapshot, err = e.freezeStageHarnessSnapshot(ctx, proj, in.StageKey, *act.SOPSnapshot, act.ExecutionPlan, act.SubSOPSnapshots)
		if err != nil {
			return domain.NodeAttempt{}, err
		}
		if err := e.store.CreateNodeActivation(ctx, act); err != nil {
			return domain.NodeAttempt{}, err
		}
	} else {
		if act.SOPSnapshot == nil || len(act.SOPSnapshot.Steps) == 0 {
			resolvedSOP := e.ResolveStageSOP(ctx, proj.ID, in.StageKey, run.TemplateSnapshot)
			act.SOPSnapshot = &resolvedSOP
			if act.ExecutionPlan != nil {
				sops, err := e.store.ListStageSOPsByStage(ctx, proj.ID, in.StageKey)
				if err != nil {
					return domain.NodeAttempt{}, err
				}
				if act.SubSOPSnapshots == nil {
					act.SubSOPSnapshots = make(map[string]domain.StageSOP)
				}
				for _, sop := range sops {
					act.SubSOPSnapshots[sop.EffectiveSOPKey()] = sop
				}
				act.SubSOPSnapshots[domain.SOPKeyDefault] = resolvedSOP
				act.HarnessSnapshot = nil
			}
		}
		if act.HarnessSnapshot == nil && act.Status == domain.NodeStatusPending && !hasAttemptsForActivation(allAttempts, act.ID) {
			harnessSnap, hErr := e.freezeStageHarnessSnapshot(ctx, proj, in.StageKey, *act.SOPSnapshot, act.ExecutionPlan, act.SubSOPSnapshots)
			if hErr != nil {
				return domain.NodeAttempt{}, hErr
			}
			act.HarnessSnapshot = harnessSnap
		}
		act.StageKey = in.StageKey
		act.WorkspacePath = run.WorkspacePath
		act.Status = domain.NodeStatusRunning
		act.UpdatedAt = now
	}

	run.Status = domain.RunStatusRunning
	run.UpdatedAt = now
	task.Status = stageTaskStatus(in.StageKey)
	task.UpdatedAt = now
	if err := e.persistStageState(ctx, act, run, task.Status); err != nil {
		return domain.NodeAttempt{}, err
	}

	// A restart resumes this activation, including when a rework created a new round.
	in.ActivationID, in.ForceNewActivation = act.ID, false
	in.PreferredMemberID = preferredMemberID(ctx)
	untrack := e.trackStageInput(in)
	defer untrack()
	defer func() {
		if !errors.Is(context.Cause(ctx), errSwitchToWorktree) {
			return
		}
		// Leave a retryable state even if the switch request disconnects or times out.
		wCtx, cancel := boundedWriteCtx(ctx)
		defer cancel()
		if fresh, err := e.store.GetRun(wCtx, run.ID); err == nil {
			fresh.Status, fresh.UpdatedAt = domain.RunStatusPending, time.Now().UTC()
			_ = e.store.UpdateRun(wCtx, fresh)
		}
		act.Status, act.UpdatedAt = domain.NodeStatusPending, time.Now().UTC()
		_ = e.store.UpdateNodeActivation(wCtx, act)
	}()

	if in.StageKey == domain.StageImplement && act.ExecutionPlan != nil && len(act.ExecutionPlan.Nodes) > 0 {
		if in.DisableWorktree {
			// Bind the selected existing worktree to its repo, without reserving the primary repo.
			if err := e.ensureImplementWorktreeLocked(ctx, &run, proj, true); err != nil {
				return domain.NodeAttempt{}, err
			}
		}
		return e.executeImplementDAGLocked(ctx, proj, task, run, act, in, allAttempts)
	}
	var execRes StageResult
	var execErr error
	queueCancelled := false
	var approvedPlan string
	if in.StageKey == domain.StageImplement {
		if in.DisableWorktree {
			hasPrior := slices.ContainsFunc(allAttempts, func(a domain.NodeAttempt) bool {
				return a.EffectiveStageKey() == domain.StageImplement
			})
			release, waited, err := e.acquireSharedWorkspace(ctx, run, task, run.WorkspacePath, "", "")
			if err == nil {
				defer release()
				err = e.prepareSharedWorkspaceLocked(ctx, proj, &run, waited || !hasPrior)
			}
			if errors.Is(context.Cause(ctx), errSwitchToWorktree) {
				return domain.NodeAttempt{}, ctx.Err()
			}
			execErr = err
			queueCancelled = release == nil && ctx.Err() != nil
		}
		approvedPlan = e.latestApprovedPlanMarkdown(ctx, run.ID, task.AgreementVersion)
	}

	if execErr == nil {
		execRes, execErr = e.stageExecutor.ExecuteStage(ctx, StageInvocation{
			Project:             proj,
			Task:                task,
			Run:                 run,
			Activation:          act,
			StageKey:            in.StageKey,
			SOP:                 *act.SOPSnapshot,
			WorkspaceMode:       WorkspaceModeForStage(in.StageKey),
			WorkspacePath:       act.WorkspacePath,
			Action:              action,
			TargetStepKey:       in.TargetStepKey,
			PromptOverride:      in.PromptOverride,
			ConversationContext: in.ConversationContext,
			ResumeSessionID:     in.ResumeSessionID,
			ApprovedPlanMD:      approvedPlan,
			ModelAlias:          in.ModelAlias,
			ModelOverride:       in.ModelOverride,
			TriggeredBy:         triggeredBy,
		})
	}

	finished := time.Now().UTC()
	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()
	if freshRun, getRunErr := e.store.GetRun(wCtx, run.ID); getRunErr == nil {
		run = freshRun
	}
	if freshTask, getTaskErr := e.store.GetTask(wCtx, run.TaskID); getTaskErr == nil {
		task = freshTask
	}

	if execRes.HeadCommit != "" && execRes.HeadCommit != run.CurrentHeadCommit {
		run.CurrentHeadCommit = execRes.HeadCommit
	}

	if execErr != nil || ctx.Err() != nil {
		isCanceled := queueCancelled || errors.Is(execErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		errMsg := ""
		if execErr != nil {
			errMsg = execErr.Error()
		} else if ctx.Err() != nil {
			errMsg = ctx.Err().Error()
		}
		if isCanceled {
			act.Status = domain.NodeStatusBlocked
			run.Status = domain.RunStatusCancelled
			errMsg = cancelReasonMessage(ctx, execErr, string(in.StageKey))
			if queueCancelled {
				errMsg = "已取消目录排队等待"
			}
		} else {
			act.Status = domain.NodeStatusFailed
			run.Status = domain.RunStatusFailed
		}
		act.UpdatedAt = finished
		run.UpdatedAt = finished
		if isCanceled {
			task.Status = domain.TaskStatusCancelled
		}
		if err := e.persistStageState(wCtx, act, run, task.Status); err != nil {
			return execRes.FinalAttempt, err
		}
		evName := "stage_failed"
		if isCanceled {
			evName = "stage_stopped"
		}
		e.emitRunSystemEvent(wCtx, run.ID, execRes.FinalAttempt.ID, map[string]any{
			"event":    evName,
			"stageKey": in.StageKey,
			"stepKey":  execRes.FailedStepKey,
			"message":  errMsg,
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		if execErr != nil {
			return execRes.FinalAttempt, execErr
		}
		return execRes.FinalAttempt, ctx.Err()
	}

	switch execRes.Outcome {
	case StageOutcomeNeedsHuman:
		act.Status = domain.NodeStatusWaitingHuman
		act.UpdatedAt = finished
		run.Status = domain.RunStatusWaitingHuman
		run.UpdatedAt = finished
		task.Status = domain.TaskStatusWaitingHuman
		task.UpdatedAt = finished
		if err := e.persistStageState(wCtx, act, run, task.Status); err != nil {
			return execRes.FinalAttempt, err
		}
		anchor := execRes.FinalAttempt
		if execRes.DraftAttempt != nil {
			anchor = *execRes.DraftAttempt
		}
		if in.StageKey == domain.StageImplement {
			msg := strings.TrimSpace(execRes.ErrorMessage)
			if msg == "" {
				msg = fmt.Sprintf("步骤 %s 等待人工仲裁", execRes.FailedStepKey)
			}
			e.emitRunSystemEvent(wCtx, run.ID, anchor.ID, map[string]any{
				"event":    "stage_waiting_human",
				"stageKey": in.StageKey,
				"stepKey":  execRes.FailedStepKey,
				"message":  msg,
			})
		} else {
			_ = upsertStageHumanGate(wCtx, e.store, in.StageKey, task, run, anchor, execRes.GatePayloadJSON)
		}
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		return execRes.FinalAttempt, nil

	case StageOutcomeBlocked:
		act.Status = domain.NodeStatusBlocked
		act.UpdatedAt = finished
		if execRes.FinalAttempt.Status == domain.NodeStatusFailed {
			run.Status = domain.RunStatusFailed
		} else {
			run.Status = domain.RunStatusPending
		}
		run.UpdatedAt = finished
		task.Status = stageTaskStatus(in.StageKey)
		task.UpdatedAt = finished
		if err := e.persistStageState(wCtx, act, run, task.Status); err != nil {
			return execRes.FinalAttempt, err
		}
		e.emitRunSystemEvent(wCtx, run.ID, execRes.FinalAttempt.ID, map[string]any{
			"event":      "stage_blocked",
			"stageKey":   in.StageKey,
			"failedStep": execRes.FailedStepKey,
			"message":    execRes.ErrorMessage,
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
		return execRes.FinalAttempt, nil

	default: // StageOutcomeCompleted
		if in.StageKey == domain.StageImplement {
			if execRes.HeadCommit != "" || run.RunnerID != "" {
				verifySnap, vErr := e.workspace(run).Snapshot(ctx, run.WorkspacePath)
				driftMsg := ""
				if vErr != nil || (execRes.HeadCommit != "" || verifySnap.IsGitRepo) && (!verifySnap.IsGitRepo || !sameWorkspaceContent(ctx, run, run.WorkspacePath, verifySnap.Token, execRes.HeadCommit)) {
					driftMsg = "验证期间工作区内容变化或快照不可读，请重新执行验证"
				}
				if report := execRes.LatestCheckerReport; report != nil {
					for _, check := range report.CommitChecks {
						if !check.Matches(verifySnap.Token) {
							driftMsg = check.DriftReason()
							break
						}
					}
				}
				if driftMsg != "" {
					act.Status = domain.NodeStatusBlocked
					act.UpdatedAt = finished
					run.Status = domain.RunStatusFailed
					run.UpdatedAt = finished
					if err := e.store.UpdateNodeActivation(ctx, act); err != nil {
						return execRes.FinalAttempt, err
					}
					if err := e.store.UpdateRun(ctx, run); err != nil {
						return execRes.FinalAttempt, err
					}
					e.emitRunSystemEvent(ctx, run.ID, execRes.FinalAttempt.ID, map[string]any{
						"event":    "workspace_drifted",
						"stageKey": in.StageKey,
						"message":  driftMsg,
					})
					return execRes.FinalAttempt, errors.New(driftMsg)
				}
			}
			report := execRes.LatestCheckerReport
			if report == nil {
				rep := e.collectWorkspaceSnapshotReport(ctx, run, proj)
				report = &rep
			}
			act.Status = domain.NodeStatusSucceeded
			act.UpdatedAt = finished
			if err := e.store.UpdateNodeActivation(ctx, act); err != nil {
				return execRes.FinalAttempt, err
			}

			anchor := execRes.FinalAttempt
			if anchor.HeadCommit == "" && report.HeadCommit != "" {
				anchor.HeadCommit = report.HeadCommit
			}
			if pubErr := e.publishStrictDeliveryReceipt(ctx, proj, task, run, anchor, report, nil); pubErr != nil {
				e.failAttemptAndRun(ctx, anchor, "发布交付回执失败："+pubErr.Error())
				return anchor, pubErr
			}
			return execRes.FinalAttempt, nil
		}

		act.Status = domain.NodeStatusSucceeded
		act.UpdatedAt = finished
		run.Status = domain.RunStatusPending
		run.UpdatedAt = finished
		if err := e.store.UpdateNodeActivation(wCtx, act); err != nil {
			return execRes.FinalAttempt, err
		}
		if err := e.store.UpdateRun(wCtx, run); err != nil {
			return execRes.FinalAttempt, err
		}
		return execRes.FinalAttempt, nil
	}
}

func (e *Engine) ensureImplementWorktreeLocked(ctx context.Context, run *domain.Run, proj domain.Project, disableWorktree bool) error {
	origPath := run.WorkspacePath
	if !disableWorktree {
		baseSnap, snapErr := e.workspace(*run).Snapshot(ctx, origPath)
		if snapErr != nil && run.RunnerID != "" {
			return snapErr
		}
		if snapErr != nil || !baseSnap.IsGitRepo {
			// A multi-repo project's root may just be a container; its nodes bind independently.
			if run.WorkspaceMode == domain.WorkspaceModeNewWorktree && (snapErr != nil || len(proj.Repos) == 0) {
				return fmt.Errorf("无法在目标目录创建独立 Git Worktree：%s", origPath)
			}
			return nil
		}
		if run.BaseCommit == "" && baseSnap.HeadCommit != "" {
			run.BaseCommit = baseSnap.HeadCommit
			run.UpdatedAt = time.Now().UTC()
			if err := e.store.UpdateRun(ctx, *run); err != nil {
				return err
			}
		}
	}
	if !disableWorktree && run.WorktreeBranch == "" {
		wtPath, branch, wtErr := e.workspace(*run).EnsureWorktree(ctx, origPath, run.ID, "", run.BaseCommit)
		if wtErr != nil {
			return fmt.Errorf("create isolated worktree: %w", wtErr)
		}
		run.WorkspacePath = wtPath
		run.WorktreeBranch = branch
		if run.BaseCommit == "" {
			if wtSnap, wtSnapErr := e.workspace(*run).Snapshot(ctx, wtPath); wtSnapErr == nil && wtSnap.IsGitRepo {
				run.BaseCommit = wtSnap.HeadCommit
			}
		}
		run.UpdatedAt = time.Now().UTC()
		if err := e.store.UpdateRun(ctx, *run); err != nil {
			return err
		}
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":         "worktree_created",
			"workspacePath": wtPath,
			"branch":        branch,
			"message":       fmt.Sprintf("已创建任务独立 Git Worktree：%s（分支 %s）", wtPath, branch),
		})
	}
	if len(proj.Repos) > 0 && origPath != "" {
		cleanOrig := filepath.Clean(origPath)
		origCommon, _ := e.workspace(*run).GitCommonDir(ctx, origPath)
		for _, r := range proj.Repos {
			if strings.TrimSpace(r.Path) == "" {
				continue
			}
			matched := filepath.Clean(r.Path) == cleanOrig
			if !matched && origCommon != "" {
				if repoCommon, err := e.workspace(*run).GitCommonDir(ctx, r.Path); err == nil && repoCommon == origCommon {
					matched = true
				}
			}
			if matched {
				if run.RepoWorkspaces == nil {
					run.RepoWorkspaces = make(map[string]domain.RepoWorkspace)
				}
				run.RepoWorkspaces[r.Name] = domain.RepoWorkspace{
					RepoKey:       r.Name,
					RepoPath:      r.Path,
					WorkspacePath: run.WorkspacePath,
					Branch:        run.WorktreeBranch,
					BaseCommit:    run.BaseCommit,
				}
				if err := e.store.UpdateRun(ctx, *run); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (e *Engine) latestStageActivation(ctx context.Context, runID string, stageKey domain.StageKey) (domain.NodeActivation, bool) {
	activations, err := e.store.ListNodeActivations(ctx, runID)
	if err != nil {
		return domain.NodeActivation{}, false
	}
	for i := len(activations) - 1; i >= 0; i-- {
		if activations[i].EffectiveStageKey() == stageKey {
			return activations[i], true
		}
	}
	return domain.NodeActivation{}, false
}

func markRunReceiptsStale(ctx context.Context, store repo.Store, runID, taskID, reason string) error {
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, taskID)
	if err != nil {
		return err
	}
	for _, rc := range receipts {
		if rc.RunID == runID && !rc.Stale {
			rc.Stale, rc.StaleReason = true, reason
			if err := store.UpdateDeliveryReceipt(ctx, rc); err != nil {
				return err
			}
		}
	}
	return nil
}

func cancelPendingGatesForStages(ctx context.Context, store repo.Store, runID string, stages []domain.StageKey, now time.Time) error {
	if len(stages) == 0 {
		return nil
	}
	gates, err := store.ListHumanGatesByRun(ctx, runID)
	if err != nil {
		return err
	}
	targets := make(map[string]bool, len(stages)+2)
	for _, sk := range stages {
		targets[string(sk)] = true
		if sk == domain.StageImplement {
			targets["check"], targets["review"] = true, true
		}
	}
	for _, g := range gates {
		if g.Status == domain.HumanGatePending && targets[g.NodeKey] {
			g.Status, g.ResolvedAt = domain.HumanGateCancelled, &now
			if err := store.UpdateHumanGate(ctx, g); err != nil {
				return err
			}
		}
	}
	return nil
}

func invalidateDownstreamLocked(
	ctx context.Context, store repo.Store,
	run domain.Run,
	targetStage domain.StageKey,
	reason string,
	cancelTargetGate bool,
) error {
	flow := run.EffectiveFlow()
	downstream := flow.DownstreamStages(targetStage)
	gateStages := make([]domain.StageKey, 0, len(downstream)+1)
	if cancelTargetGate {
		gateStages = append(gateStages, targetStage)
	}
	gateStages = append(gateStages, downstream...)
	if err := cancelPendingGatesForStages(ctx, store, run.ID, gateStages, time.Now().UTC()); err != nil {
		return err
	}
	if len(downstream) > 0 {
		if err := store.MarkAttemptsStaleByStages(ctx, run.ID, downstream, reason); err != nil {
			return err
		}
	}
	if slices.Contains(downstream, domain.StageImplement) {
		if err := store.ResetCompletedPlanNodes(ctx, run.ID, reason); err != nil {
			return err
		}
	}
	return markRunReceiptsStale(ctx, store, run.ID, run.TaskID, reason)
}

func skippedStageSet(activations []domain.NodeActivation) map[domain.StageKey]bool {
	latest := make(map[domain.StageKey]domain.NodeStatus)
	for _, a := range activations {
		if sk := a.EffectiveStageKey(); sk != "" {
			latest[sk] = a.Status
		}
	}
	out := make(map[domain.StageKey]bool)
	for sk, st := range latest {
		if st == domain.NodeStatusSkipped {
			out[sk] = true
		}
	}
	return out
}

func nextActiveStageInFlow(flow domain.DeliveryFlow, current domain.StageKey, skipped map[domain.StageKey]bool) (domain.StageSpec, bool) {
	foundCur := false
	for _, st := range flow.Stages {
		if !foundCur {
			if st.Key == current {
				foundCur = true
			}
			continue
		}
		if skipped != nil && skipped[st.Key] {
			continue
		}
		return st, true
	}
	return domain.StageSpec{}, false
}

func stageTaskStatus(sk domain.StageKey) domain.TaskStatus {
	switch sk {
	case domain.StageClarify:
		return domain.TaskStatusClarifying
	case domain.StagePlan:
		return domain.TaskStatusPlanning
	case domain.StageImplement:
		return domain.TaskStatusImplementing
	case domain.StageAccept:
		return domain.TaskStatusAccept
	default:
		return domain.TaskStatusDraft
	}
}

// publishStrictDeliveryReceipt creates a tamper-evident DeliveryReceipt strictly backed by
// deterministic CheckerReport data, and only transitions Task/Run to ready_for_accept after persistence succeeds.
func (e *Engine) publishStrictDeliveryReceipt(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	attempt domain.NodeAttempt,
	report *domain.CheckerReport,
	verifiedSnapshots *receiptVerifiedSnapshots,
) error {
	if report != nil && !report.Passed {
		return fmt.Errorf("checker report did not pass")
	}
	var notification *domain.Notification
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		current, err := tx.GetTaskForUpdate(ctx, task.ID)
		if err != nil {
			return err
		}
		if current.AgreementVersion != task.AgreementVersion || (attempt.AgreementVersion > 0 && attempt.AgreementVersion != current.AgreementVersion) {
			return fmt.Errorf("%w: 交付期间工作约定已更新，请重新验证", ErrStaleReceipt)
		}
		task = current
		owner := firstOwner(task.StageOwners[domain.StageAccept], proj.DefaultStageOwners[domain.StageAccept], task.StageOwners[domain.StageClarify], task.CreatedBy)
		if err := validateAssignee(ctx, tx, owner); err != nil {
			return err
		}
		// Recheck persisted packages on every publication path, including receipt refresh.
		acts, err := tx.ListNodeActivations(ctx, run.ID)
		if err != nil {
			return err
		}
		for i := len(acts) - 1; i >= 0; i-- {
			if acts[i].EffectiveStageKey() == domain.StageImplement {
				if err := verifyRequiredPlanNodes(ctx, tx, acts[i]); err != nil {
					return err
				}
				break
			}
		}
		if err := e.publishDeliveryReceiptWithReport(ctx, tx, proj, task, run, attempt, json.RawMessage(attempt.GatePayloadJSON), report, verifiedSnapshots); err != nil {
			return err
		}
		finished := time.Now().UTC()
		run.Status = domain.RunStatusReadyForAccept
		run.UpdatedAt = finished
		task.Status = domain.TaskStatusAccept
		task.ReadyForAcceptAt = &finished
		task.UpdatedAt = finished
		from := task.CurrentAssigneeID
		if owner != "" {
			task.CurrentAssigneeID = owner
		}
		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}
		if err := tx.UpdateTask(ctx, task); err != nil {
			return err
		}
		if owner != "" {
			notification, err = persistAssignment(ctx, tx, task, from, "", domain.StageAccept, domain.AssignReasonReadyForAccept, task.HandoffNote)
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	e.assignmentCommitted(task, notification)

	readyMsg := fmt.Sprintf("已生成可验收交付回执（口径 v%d @ %s）", task.AgreementVersion, runtime.FormatSnapshotShort(attempt.HeadCommit))
	if report != nil && len(report.CommandResults) > 0 {
		readyMsg = fmt.Sprintf("项目检查通过，已生成可验收交付回执（口径 v%d @ %s）", task.AgreementVersion, runtime.FormatSnapshotShort(attempt.HeadCommit))
	}
	e.emitRunSystemEvent(ctx, run.ID, attempt.ID, map[string]any{
		"event":   "delivery_receipt_ready",
		"nodeKey": "accept",
		"message": readyMsg,
	})
	return nil
}

// collectWorkspaceSnapshotReport captures real git changed files and HeadCommit snapshot without running
// hidden checker rules (used when the SOP does not include a dedicated `check` node).
func (e *Engine) collectWorkspaceSnapshotReport(ctx context.Context, run domain.Run, _ domain.Project) domain.CheckerReport {
	if len(run.RepoWorkspaces) > 0 {
		if snap, err := e.workspace(run).Snapshot(ctx, run.WorkspacePath); err != nil || !snap.IsGitRepo {
			keys := make([]string, 0, len(run.RepoWorkspaces))
			for k := range run.RepoWorkspaces {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var merged *domain.CheckerReport
			for _, k := range keys {
				rw := run.RepoWorkspaces[k]
				if rw.WorkspacePath == "" {
					continue
				}
				sub, _, subErr := e.collectWorkspaceDiff(ctx, run, rw.WorkspacePath, rw.BaseCommit)
				if subErr != nil {
					sub.DiffError = subErr.Error()
				}
				merged = mergeCheckerReports(merged, sub)
			}
			if merged != nil {
				return *merged
			}
		}
	}
	rep, _, err := e.collectWorkspaceDiff(ctx, run, run.WorkspacePath, run.BaseCommit)
	if err != nil {
		rep.DiffError = err.Error()
	}
	return rep
}

// refreshDeliveryReceiptLocked refreshes workspace snapshot evidence and publishes a fresh DeliveryReceipt
// for SOPs without a `check` or `review` node (e.g., after manual IDE edits or AgreementVersion bump).
func (e *Engine) refreshDeliveryReceiptLocked(ctx context.Context, runID string) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	// On handback, a snapshot-only refresh would discard the checked commit of
	// a reused package. Rebuild that receipt from its frozen step evidence.
	if act, ok := e.latestStageActivation(ctx, runID, domain.StageImplement); ok && act.ExecutionPlan != nil {
		for _, sop := range act.SubSOPSnapshots {
			for _, step := range sop.Steps {
				if step.Kind == domain.StepKindCheck && step.BindToCommit {
					return e.finalizeImplementDAGReceiptLocked(ctx, proj, task, run, act, domain.NodeAttempt{})
				}
			}
		}
	}

	report := e.collectWorkspaceSnapshotReport(ctx, run, proj)
	snapToken := report.HeadCommit
	if snapToken == "" {
		if snap, snapErr := e.workspace(run).Snapshot(ctx, run.WorkspacePath); snapErr == nil && snap.IsGitRepo {
			snapToken = snap.Token
		}
	}
	if snapToken != "" && snapToken != run.CurrentHeadCommit {
		run.CurrentHeadCommit = snapToken
		run.UpdatedAt = time.Now().UTC()

	}

	// Find the latest non-stale attempt (preferring implement agent/review/check step) to anchor the refreshed receipt.
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	var anchor domain.NodeAttempt
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.Status == domain.NodeStatusSucceeded && !a.Stale {
			anchor = a
			break
		}
	}
	if anchor.ID == "" && len(attempts) > 0 {
		anchor = attempts[len(attempts)-1]
	}
	anchor.AgreementVersion = task.AgreementVersion
	if snapToken != "" {
		anchor.HeadCommit = snapToken
	}

	if err := e.publishStrictDeliveryReceipt(ctx, proj, task, run, anchor, &report, nil); err != nil {
		return anchor, err
	}
	return anchor, nil
}

func (e *Engine) failAttemptAndRun(ctx context.Context, att domain.NodeAttempt, errMsg string) {
	now := time.Now().UTC()
	att.Status = domain.NodeStatusFailed
	att.ErrorMessage = errMsg
	att.FinishedAt = &now
	_ = e.store.UpdateNodeAttempt(ctx, att)
	if act, err := e.store.GetNodeActivation(ctx, att.ActivationID); err == nil {
		act.Status = domain.NodeStatusFailed
		act.UpdatedAt = now
		_ = e.store.UpdateNodeActivation(ctx, act)
	}
	if run, err := e.store.GetRun(ctx, att.RunID); err == nil {
		run.Status = domain.RunStatusFailed
		run.UpdatedAt = now
		_ = e.store.UpdateRun(ctx, run)
	}
	e.emitRunSystemEvent(ctx, att.RunID, att.ID, map[string]any{
		"event":   "attempt_failed",
		"nodeKey": att.NodeKey,
		"error":   errMsg,
		"message": errMsg,
	})
}

func (e *Engine) emitRunSystemEvent(ctx context.Context, runID, attemptID string, payload map[string]any) {
	e.emitAttemptEvent(ctx, runID, attemptID, domain.EventTypeSystem, payload)
}

func (e *Engine) emitAttemptEvent(ctx context.Context, runID, attemptID string, evType domain.AttemptEventType, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	ev := domain.AttemptEvent{
		ID:        uuid.NewString(),
		AttemptID: attemptID,
		RunID:     runID,

		Type:        evType,
		PayloadJSON: string(raw),
		CreatedAt:   time.Now().UTC(),
	}
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	seq, err := e.store.AppendRunEvent(ctx, ev)
	if err != nil {
		slog.Warn("persist run event", "runId", runID, "err", err)
		return
	}
	ev.Seq = seq
	e.hub.Publish(ev)
}

func (e *Engine) latestApprovedPlanMarkdown(ctx context.Context, runID string, agreementVersion int) string {
	planAct, ok := e.latestStageActivation(ctx, runID, domain.StagePlan)
	if !ok || planAct.Status != domain.NodeStatusSucceeded {
		return ""
	}
	attempts, err := e.store.ListNodeAttempts(ctx, runID)
	if err != nil {
		return ""
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		isPlanAgent := a.ActivationID == planAct.ID && (a.StepKind == "" || a.StepKind == domain.StepKindAgent)
		if !isPlanAgent || a.Stale || a.Status != domain.NodeStatusSucceeded || a.GatePayloadJSON == "" {
			continue
		}
		if agreementVersion > 0 && a.AgreementVersion > 0 && a.AgreementVersion != agreementVersion {
			continue
		}
		var parsed struct {
			PlanMarkdown          string                          `json:"plan_markdown"`
			Summary               string                          `json:"summary"`
			TechnicalBoundaries   []string                        `json:"technical_boundaries"`
			ProductConflicts      []runtime.LegacyProductConflict `json:"product_conflicts"`
			UpstreamSamples       []string                        `json:"upstream_samples"`
			Steps                 []runtime.LegacyPlanStep        `json:"steps"`
			AdversarialSelfReview []string                        `json:"adversarial_self_review"`
		}
		if err := json.Unmarshal([]byte(a.GatePayloadJSON), &parsed); err != nil {
			return ""
		}
		if md := strings.TrimSpace(parsed.PlanMarkdown); md != "" {
			return md
		}
		return runtime.ComposePlanMarkdown(
			parsed.Summary,
			parsed.TechnicalBoundaries,
			parsed.ProductConflicts,
			parsed.UpstreamSamples,
			parsed.Steps,
			parsed.AdversarialSelfReview,
		)
	}
	return ""
}

func summarizeCheckerOneLine(r domain.CheckerReport) string {
	passCmd := 0
	failCmd := 0
	for _, c := range r.CommandResults {
		if c.Passed {
			passCmd++
		} else {
			failCmd++
		}
	}
	blockFindings := 0
	for _, f := range r.DiffFindings {
		if f.Severity == domain.DiffSeverityBlock {
			blockFindings++
		}
	}
	verdict := "通过"
	if !r.Passed {
		verdict = "未通过"
	}
	if len(r.CommandResults) == 0 && blockFindings == 0 && r.Passed {
		return fmt.Sprintf("工作区快照已更新 · 变更 %d 个文件", len(r.ChangedFiles))
	}
	if blockFindings > 0 {
		return fmt.Sprintf("检查%s · 命令 %d 通过 / %d 失败 · 阻断项 %d 条 · 变更 %d 个文件",
			verdict, passCmd, failCmd, blockFindings, len(r.ChangedFiles))
	}
	return fmt.Sprintf("检查%s · 命令 %d 通过 / %d 失败 · 变更 %d 个文件",
		verdict, passCmd, failCmd, len(r.ChangedFiles))
}

func buildCheckReturnInstruction(r *domain.CheckerReport, userNote string) string {
	var b strings.Builder
	b.WriteString("上一轮编码在「确定性检查」节点未通过，人工已确认退回编码修复，请针对以下失败项做最小精确修复：\n\n")
	if strings.TrimSpace(userNote) != "" {
		fmt.Fprintf(&b, "### 人工补充说明（最高优先级）\n%s\n\n", strings.TrimSpace(userNote))
	}
	if r == nil {
		return b.String()
	}
	if r.DiffError != "" {
		fmt.Fprintf(&b, "- 增量 Diff 扫描异常：%s\n", r.DiffError)
	}
	for _, c := range r.CommandResults {
		if !c.Passed {
			fmt.Fprintf(&b, "### 命令失败：%s (`%s`, exit=%d)\n", c.Name, c.Command, c.ExitCode)
			errOut := strings.TrimSpace(c.Excerpt)
			if errOut == "" {
				errOut = strings.TrimSpace(checker.ExtractFailureExcerpt(c.Stdout, c.Stderr, 40))
			}
			if errOut == "" {
				errOut = strings.TrimSpace(c.Stderr)
				if errOut == "" {
					errOut = strings.TrimSpace(c.Stdout)
				}
			}
			fmt.Fprintf(&b, "```\n%s\n```\n\n", clipText(errOut, 2500))
		}
	}
	for _, f := range r.DiffFindings {
		if f.Severity == domain.DiffSeverityBlock {
			fmt.Fprintf(&b, "- [红线阻断][%s] %s (%s:%d): `%s` — %s\n", f.RuleID, f.RuleName, f.File, f.Line, f.Snippet, f.Message)
		}
	}
	return b.String()
}

func reviewBlockingIssuesRaw(rawJSON string) []string {
	var parsed struct {
		BlockingIssues []string `json:"blocking_issues"`
	}
	if json.Unmarshal([]byte(rawJSON), &parsed) != nil {
		return nil
	}
	var issues []string
	for _, issue := range parsed.BlockingIssues {
		if item := strings.TrimSpace(issue); item != "" && !slices.Contains(issues, item) {
			issues = append(issues, item)
		}
	}
	return issues
}

func reviewBlockingIssues(rawJSON string) []string {
	issues := reviewBlockingIssuesRaw(rawJSON)
	if len(issues) > 0 {
		return issues
	}
	var parsed struct {
		ReviewSummary string `json:"review_summary"`
	}
	if json.Unmarshal([]byte(rawJSON), &parsed) != nil {
		return nil
	}
	if summary := strings.TrimSpace(parsed.ReviewSummary); summary != "" {
		return []string{summary}
	}
	return nil
}

func clipText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "\n... [已按预算截断，请按需在工作区查看完整文件] ..."
}

func (e *Engine) acquireRunLock(runID string, caller *context.Context) error {
	return e.acquireRunLockForRetry(runID, caller, "")
}

func (e *Engine) acquireRunLockForRetry(runID string, caller *context.Context, retryPlanNodeKey string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.shuttingDown {
		return ErrEngineShuttingDown
	}
	if e.activeRuns == nil {
		e.activeRuns = make(map[string]context.Context)
	}
	if e.activeRunDone == nil {
		e.activeRunDone = make(map[string]chan struct{})
	}
	if _, exists := e.activeRuns[runID]; exists {
		return ErrRunBusy
	}
	lease, stop := context.WithCancelCause(context.Background())
	ctx, cancel := context.WithCancelCause(*caller)
	*caller = ctx
	context.AfterFunc(lease, func() { cancel(context.Cause(lease)) })
	if e.activeCancels == nil {
		e.activeCancels = make(map[string]context.CancelCauseFunc)
	}
	e.activeRuns[runID], e.activeCancels[runID] = lease, stop
	e.activeRunDone[runID] = make(chan struct{})
	if retryPlanNodeKey != "" && retryPlanNodeKey != domain.SOPKeyFinalGate {
		e.openDAGStepRetriesLocked(runID)
	}
	return nil
}

func (e *Engine) releaseRunLock(runID string) {
	e.closeDAGStepRetries(runID)
	e.mu.Lock()
	delete(e.activeRuns, runID)
	e.activeCancels[runID](nil)
	delete(e.activeCancels, runID)
	doneCh := e.activeRunDone[runID]
	delete(e.activeRunDone, runID)
	e.mu.Unlock()
	if doneCh != nil {
		close(doneCh)
	}
}

// persistStageState commits lifecycle changes without overwriting a concurrent agreement or handoff.
func (e *Engine) persistStageState(ctx context.Context, act domain.NodeActivation, run domain.Run, status domain.TaskStatus) error {
	return e.store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := tx.UpdateNodeActivation(ctx, act); err != nil {
			return err
		}
		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}
		return tx.UpdateTaskStatus(ctx, run.TaskID, status, run.UpdatedAt)
	})
}

func recordRework(ctx context.Context, store repo.Store, run domain.Run, node, reason string) error {
	return store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{ID: uuid.NewString(), TaskID: run.TaskID, RunID: run.ID, NodeKey: node, Kind: domain.BreakpointRework, Summary: "退回返工", Detail: reason, CreatedAt: time.Now().UTC()})
}
