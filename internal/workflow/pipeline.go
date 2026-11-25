package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

const (
	// maxAutoFixRounds is the shared auto-repair budget per human-triggered delivery run
	// (covering both Checker failures and heterogenous Review rework cycles).
	maxAutoFixRounds = 2
	// maxReviewDiffBytes caps the unified diff injected into the review prompt to keep context bounded.
	maxReviewDiffBytes = 24 * 1024
)

var (
	// ErrRunBusy indicates another execution is already running for this Run.
	ErrRunBusy = errors.New("该任务当前已有节点正在执行，请等待本轮结束")
	// ErrWorkspaceBusy indicates another active Run is mutating the same non-worktree directory.
	ErrWorkspaceBusy = errors.New("目标工作目录正被另一条运行中的任务占用")
	// ErrInvalidAdvance indicates the Run cannot advance from its current state.
	ErrInvalidAdvance = errors.New("当前状态无法直接推进到下一阶段")
)

// AdvanceRunInput drives the Run forward to its next stage (clarify->plan, plan->implement..accept, or pending rework).
type AdvanceRunInput struct {
	RunID             string `json:"runId"`
	ExpectedAttemptID string `json:"expectedAttemptId,omitempty"`
	ModelAlias        string `json:"modelAlias,omitempty"`
	PromptOverride    string `json:"promptOverride,omitempty"`
	UseWorktree       bool   `json:"useWorktree,omitempty"`
	Async             bool   `json:"async,omitempty"`
}

// AdvancePlan describes the validated next step before acquiring locks or launching async work.
type AdvancePlan struct {
	TargetNodeKey       string
	RunDeliveryPipeline bool
	ClaimedActivationID string
	PromptOverride      string
	ModelAlias          string
	UseWorktree         bool
}

// WorkspaceState reports real-time git snapshot info for UI drift detection and acceptance verification.
type WorkspaceState struct {
	IsGitRepo            bool   `json:"isGitRepo"`
	WorkspacePath        string `json:"workspacePath"`
	Branch               string `json:"branch,omitempty"`
	CurrentSnapshot      string `json:"currentSnapshot,omitempty"`
	CurrentSnapshotShort string `json:"currentSnapshotShort,omitempty"`
	Dirty                bool   `json:"dirty"`
	MatchesLatestReceipt bool   `json:"matchesLatestReceipt"`
	DriftReason          string `json:"driftReason,omitempty"`
}

// InspectWorkspaceState captures the real-time git working tree snapshot (including untracked files)
// and checks whether it still matches the latest non-stale DeliveryReceipt.
func (e *Engine) InspectWorkspaceState(ctx context.Context, run domain.Run, receipts []domain.DeliveryReceipt) WorkspaceState {
	ws := WorkspaceState{
		WorkspacePath:        run.WorkspacePath,
		Branch:               run.WorktreeBranch,
		MatchesLatestReceipt: true,
	}
	if run.WorkspacePath == "" {
		return ws
	}
	snap, err := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
	if err != nil || !snap.IsGitRepo {
		return ws
	}
	ws.IsGitRepo = true
	if snap.Branch != "" {
		ws.Branch = snap.Branch
	}
	ws.CurrentSnapshot = snap.Token
	ws.CurrentSnapshotShort = runtime.FormatSnapshotShort(snap.Token)
	ws.Dirty = snap.Dirty

	for _, r := range receipts {
		if r.RunID != run.ID || r.Stale {
			continue
		}
		if r.HeadCommit != "" && snap.Token != "" && r.HeadCommit != snap.Token {
			ws.MatchesLatestReceipt = false
			ws.DriftReason = fmt.Sprintf(
				"检测到工作区代码已变更（审查回执快照 %s，当前工作区 %s），请重跑审查补齐最新证据后再验收",
				runtime.FormatSnapshotShort(r.HeadCommit),
				runtime.FormatSnapshotShort(snap.Token),
			)
		}
		break
	}
	return ws
}

// PlanAdvance validates current Run state and determines the exact next stage to run.
func (e *Engine) PlanAdvance(ctx context.Context, in AdvanceRunInput) (AdvancePlan, domain.Run, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return AdvancePlan{}, domain.Run{}, err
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

	activations, _ := e.store.ListNodeActivations(ctx, run.ID)
	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)

	// 1. Check if there is a pending acceptance_reject rework activation waiting to be claimed.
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
			return AdvancePlan{
				TargetNodeKey:       act.NodeKey,
				RunDeliveryPipeline: act.NodeKey == "implement",
				ClaimedActivationID: act.ID,
				PromptOverride:      prompt,
				ModelAlias:          in.ModelAlias,
				UseWorktree:         in.UseWorktree,
			}, run, nil
		}
	}

	// Helper to find the latest non-stale succeeded attempt for a node key.
	latestFreshSuccess := func(key string) *domain.NodeAttempt {
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.NodeKey == key && !a.Stale && a.Status == domain.NodeStatusSucceeded {
				return &attempts[i]
			}
		}
		return nil
	}

	hasNode := func(key string) bool {
		_, ok := run.TemplateSnapshot.NodeByKey(key)
		return ok
	}

	// 2. Standard / TechPlan / QuickFix progression based on template nodes.
	proj, _ := e.store.GetProject(ctx, run.ProjectID)
	if hasNode("clarify") {
		clarifyOK := latestFreshSuccess("clarify")
		if clarifyOK == nil {
			return AdvancePlan{
				TargetNodeKey:  "clarify",
				PromptOverride: in.PromptOverride,
				ModelAlias:     in.ModelAlias,
			}, run, nil
		}
		if hasNode("plan") {
			planOK := latestFreshSuccess("plan")
			if planOK == nil {
				if in.ExpectedAttemptID != "" && in.ExpectedAttemptID != clarifyOK.ID {
					return AdvancePlan{}, run, fmt.Errorf("%w: 澄清版本已更新，请刷新页面后重试", ErrInvalidAdvance)
				}
				if bindErr := e.ensureRunWorkspaceBound(ctx, &run, proj); bindErr != nil {
					return AdvancePlan{}, run, bindErr
				}
				return AdvancePlan{
					TargetNodeKey:  "plan",
					PromptOverride: in.PromptOverride,
					ModelAlias:     in.ModelAlias,
				}, run, nil
			}
			// Plan is approved -> verify expectedAttemptId if provided, then start implement->checker->review.
			if in.ExpectedAttemptID != "" && in.ExpectedAttemptID != planOK.ID {
				return AdvancePlan{}, run, fmt.Errorf("%w: 施工方案已更新，请刷新后批准最新版本", ErrInvalidAdvance)
			}
			implOK := latestFreshSuccess("implement")
			if implOK == nil || !attemptCheckerPassed(*implOK) {
				return AdvancePlan{
					TargetNodeKey:       "implement",
					RunDeliveryPipeline: true,
					PromptOverride:      in.PromptOverride,
					ModelAlias:          in.ModelAlias,
					UseWorktree:         in.UseWorktree,
				}, run, nil
			}
			// Implement + Checker already fresh and passed -> run review directly.
			if hasNode("review") {
				return AdvancePlan{
					TargetNodeKey:       "review",
					RunDeliveryPipeline: false,
					PromptOverride:      in.PromptOverride,
					ModelAlias:          in.ModelAlias,
				}, run, nil
			}
		}
	}

	// TechPlan template (starts at plan, skipping product clarify).
	if hasNode("plan") && !hasNode("clarify") {
		planOK := latestFreshSuccess("plan")
		if planOK == nil {
			if bindErr := e.ensureRunWorkspaceBound(ctx, &run, proj); bindErr != nil {
				return AdvancePlan{}, run, bindErr
			}
			return AdvancePlan{
				TargetNodeKey:  "plan",
				PromptOverride: in.PromptOverride,
				ModelAlias:     in.ModelAlias,
			}, run, nil
		}
		implOK := latestFreshSuccess("implement")
		if implOK == nil || !attemptCheckerPassed(*implOK) {
			return AdvancePlan{
				TargetNodeKey:       "implement",
				RunDeliveryPipeline: true,
				PromptOverride:      in.PromptOverride,
				ModelAlias:          in.ModelAlias,
				UseWorktree:         in.UseWorktree,
			}, run, nil
		}
		if hasNode("review") {
			return AdvancePlan{
				TargetNodeKey:  "review",
				PromptOverride: in.PromptOverride,
				ModelAlias:     in.ModelAlias,
			}, run, nil
		}
	}

	// QuickFix or template starting at implement.
	if hasNode("implement") {
		implOK := latestFreshSuccess("implement")
		if implOK == nil || !attemptCheckerPassed(*implOK) {
			return AdvancePlan{
				TargetNodeKey:       "implement",
				RunDeliveryPipeline: true,
				PromptOverride:      in.PromptOverride,
				ModelAlias:          in.ModelAlias,
				UseWorktree:         in.UseWorktree,
			}, run, nil
		}
		if hasNode("review") {
			return AdvancePlan{
				TargetNodeKey:  "review",
				PromptOverride: in.PromptOverride,
				ModelAlias:     in.ModelAlias,
			}, run, nil
		}
	}

	return AdvancePlan{}, run, fmt.Errorf("%w: 无可推进的下游节点", ErrInvalidAdvance)
}

// AdvanceRun synchronously advances the Run to its next stage (plan, implement->checker->review, or review).
func (e *Engine) AdvanceRun(ctx context.Context, in AdvanceRunInput) (domain.NodeAttempt, error) {
	plan, run, err := e.PlanAdvance(ctx, in)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	lockDir := ""
	if plan.TargetNodeKey == "implement" && !plan.UseWorktree {
		lockDir = run.WorkspacePath
	}
	if err := e.acquireRunLock(run.ID, lockDir); err != nil {
		return domain.NodeAttempt{}, err
	}
	defer e.releaseRunLock(run.ID)

	return e.executeAdvancePlan(ctx, run.ID, plan)
}

// StartAdvanceAsync validates the advance, acquires the per-Run lock synchronously BEFORE returning,
// and executes the stage(s) in a background goroutine.
func (e *Engine) StartAdvanceAsync(ctx context.Context, in AdvanceRunInput) (AdvancePlan, error) {
	plan, run, err := e.PlanAdvance(ctx, in)
	if err != nil {
		return AdvancePlan{}, err
	}
	lockDir := ""
	if plan.TargetNodeKey == "implement" && !plan.UseWorktree {
		lockDir = run.WorkspacePath
	}
	if err := e.acquireRunLock(run.ID, lockDir); err != nil {
		return AdvancePlan{}, err
	}

	go func() {
		defer e.releaseRunLock(run.ID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartAdvanceAsync", "runId", run.ID, "target", plan.TargetNodeKey, "panic", r)
			}
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		if _, execErr := e.executeAdvancePlan(bgCtx, run.ID, plan); execErr != nil {
			slog.Warn("async advance finished with error", "runId", run.ID, "target", plan.TargetNodeKey, "err", execErr)
		}
	}()
	return plan, nil
}

func (e *Engine) executeAdvancePlan(ctx context.Context, runID string, plan AdvancePlan) (domain.NodeAttempt, error) {
	if plan.RunDeliveryPipeline {
		return e.runDeliveryPipeline(ctx, runID, plan)
	}
	if plan.TargetNodeKey == "review" {
		return e.runReviewWithRealEvidence(ctx, runID, plan.ModelAlias, plan.PromptOverride)
	}
	return e.executeNodeLocked(ctx, ExecuteNodeInput{
		RunID:          runID,
		NodeKey:        plan.TargetNodeKey,
		ActivationID:   plan.ClaimedActivationID,
		TriggeredBy:    "edge",
		ModelAlias:     plan.ModelAlias,
		PromptOverride: plan.PromptOverride,
	})
}

// runDeliveryPipeline orchestrates:
// [optional worktree] -> base snapshot & frozen checker profile -> implement -> deterministic checker
// -> auto-fix loop (shared max 2 retries) -> heterogeneous review -> strict DeliveryReceipt.
func (e *Engine) runDeliveryPipeline(ctx context.Context, runID string, plan AdvancePlan) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	// Optional isolated git worktree outside the target repo.
	if plan.UseWorktree && run.WorktreeBranch == "" {
		wtPath, branch, wtErr := runtime.EnsureWorktree(ctx, run.WorkspacePath, run.ID, e.WorktreeRoot)
		if wtErr != nil {
			return domain.NodeAttempt{}, fmt.Errorf("create isolated worktree: %w", wtErr)
		}
		run.WorkspacePath = wtPath
		run.WorktreeBranch = branch
		run.UpdatedAt = time.Now().UTC()
		if err := e.store.UpdateRun(ctx, run); err != nil {
			return domain.NodeAttempt{}, err
		}
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event":         "worktree_created",
			"workspacePath": wtPath,
			"branch":        branch,
			"message":       fmt.Sprintf("已派生独立 Git Worktree：%s（分支 %s）", wtPath, branch),
		})
	}

	// Capture baseline snapshot before first implementation if not recorded yet.
	baseSnap, snapErr := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
	if snapErr == nil && baseSnap.IsGitRepo {
		updated := false
		if run.BaseCommit == "" {
			run.BaseCommit = baseSnap.Token
			updated = true
		}
		if run.WorktreeBranch == "" && baseSnap.Branch != "" {
			run.WorktreeBranch = baseSnap.Branch
			updated = true
		}
		if updated {
			run.UpdatedAt = time.Now().UTC()
			_ = e.store.UpdateRun(ctx, run)
		}
	}

	// Freeze effective CheckerProfile BEFORE implement runs so coding cannot weaken checker.yaml.
	frozenProfile := checker.ResolveEffectiveProfile(run.WorkspacePath, proj)
	approvedPlanText := e.latestApprovedPlanMarkdown(ctx, run.ID)

	feedbackOverride := strings.TrimSpace(plan.PromptOverride)
	activationID := plan.ClaimedActivationID
	var lastAttempt domain.NodeAttempt

	for fixRound := 0; fixRound <= maxAutoFixRounds; fixRound++ {
		trig := "edge"
		if fixRound > 0 {
			trig = "rework"
			activationID = ""
		}

		// 1. Run implement node.
		implAtt, implErr := e.executeNodeLocked(ctx, ExecuteNodeInput{
			RunID:          run.ID,
			NodeKey:        "implement",
			ActivationID:   activationID,
			TriggeredBy:    trig,
			ModelAlias:     plan.ModelAlias,
			PromptOverride: feedbackOverride,
			PlanSummary:    approvedPlanText,
		})
		lastAttempt = implAtt
		if implErr != nil || implAtt.Status == domain.NodeStatusFailed {
			return implAtt, implErr
		}
		if implAtt.GateVerdict == "rework" || implAtt.GateVerdict == "fail" {
			return implAtt, fmt.Errorf("implement finished with verdict %q", implAtt.GateVerdict)
		}

		// 2. Run deterministic Checker against the real start..end working tree snapshot.
		run, _ = e.store.GetRun(ctx, run.ID)
		baseRef := run.BaseCommit
		if baseRef == "" {
			baseRef = frozenProfile.BaseRef
		}
		e.emitRunSystemEvent(ctx, run.ID, implAtt.ID, map[string]any{
			"event":   "checker_started",
			"nodeKey": "implement",
			"round":   fixRound,
			"message": fmt.Sprintf("编码完成，正在运行确定性自检与增量红线扫描（Profile: %s）…", frozenProfile.ID),
		})

		report, diffText, checkErr := checker.RunProfileWithDiff(ctx, run.WorkspacePath, frozenProfile, baseRef, fixRound)
		if checkErr != nil {
			report.Passed = false
			report.DiffError = checkErr.Error()
		}

		// Persist checker report into implement attempt's ArtifactsJSON and bind HeadCommit snapshot.
		afterSnap, _ := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
		snapshotToken := report.HeadCommit
		if snapshotToken == "" && afterSnap.IsGitRepo {
			snapshotToken = afterSnap.Token
		}
		if snapshotToken != "" {
			implAtt.HeadCommit = snapshotToken
			run.CurrentHeadCommit = snapshotToken
			run.UpdatedAt = time.Now().UTC()
			_ = e.store.UpdateRun(ctx, run)
		}
		artBytes, _ := json.Marshal(map[string]any{"checkerReport": report})
		implAtt.ArtifactsJSON = string(artBytes)
		_ = e.store.UpdateNodeAttempt(ctx, implAtt)

		e.emitAttemptEvent(ctx, run.ID, implAtt.ID, domain.EventTypeChecker, map[string]any{
			"passed":        report.Passed,
			"profileId":     report.ProfileID,
			"fixRound":      fixRound,
			"changedFiles":  len(report.ChangedFiles),
			"findings":      len(report.DiffFindings),
			"skippedChecks": len(report.SkippedChecks),
			"message":       summarizeCheckerOneLine(report),
		})

		if !report.Passed {
			_ = e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
				ID:        uuid.NewString(),
				TaskID:    run.TaskID,
				RunID:     run.ID,
				NodeKey:   "implement",
				Kind:      domain.BreakpointCheckerFail,
				Summary:   fmt.Sprintf("确定性自检未通过（第 %d 轮）", fixRound+1),
				Detail:    checker.FormatReceiptMarkdown(report),
				CreatedAt: time.Now().UTC(),
			})
			if fixRound < maxAutoFixRounds {
				feedbackOverride = buildCheckerFixInstruction(report, fixRound+1)
				e.emitRunSystemEvent(ctx, run.ID, implAtt.ID, map[string]any{
					"event":   "checker_autofix",
					"round":   fixRound + 1,
					"message": fmt.Sprintf("确定性自检未通过，自动回灌失败细节给编码模型修复（第 %d/%d 次自动修复）…", fixRound+1, maxAutoFixRounds),
				})
				continue
			}
			// Exhausted auto-fix budget -> fail implement cleanly for human intervention.
			e.failAttemptAndRun(ctx, implAtt, fmt.Sprintf("确定性自检连续未通过（已达自动修复上限 %d 次）：%s", maxAutoFixRounds, summarizeCheckerOneLine(report)))
			return implAtt, fmt.Errorf("checker failed after %d auto-fix rounds", maxAutoFixRounds)
		}

		// 3. Checker passed -> run heterogeneous Review with real diff + real CheckerReport + changed paths.
		if _, hasReview := run.TemplateSnapshot.NodeByKey("review"); !hasReview {
			return implAtt, nil
		}

		reviewAtt, reviewErr := e.executeNodeLocked(ctx, ExecuteNodeInput{
			RunID:           run.ID,
			NodeKey:         "review",
			TriggeredBy:     trig,
			HeadCommit:      snapshotToken,
			ChangedPaths:    report.ChangedFiles,
			PlanSummary:     approvedPlanText,
			ReviewDiff:      clipText(diffText, maxReviewDiffBytes),
			CheckerReport:   &report,
			SkipAutoReceipt: true,
		})
		lastAttempt = reviewAtt
		if reviewErr != nil {
			return reviewAtt, reviewErr
		}

		// Explicitly handle rework verdict from Review BEFORE checking NodeStatusFailed!
		if reviewAtt.GateVerdict == "rework" {
			blocking := extractBlockingIssues(reviewAtt.GatePayloadJSON)
			_ = e.store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
				ID:        uuid.NewString(),
				TaskID:    run.TaskID,
				RunID:     run.ID,
				NodeKey:   "review",
				Kind:      domain.BreakpointRework,
				Summary:   fmt.Sprintf("异构审查要求返工（第 %d 轮）", fixRound+1),
				Detail:    blocking,
				CreatedAt: time.Now().UTC(),
			})
			if fixRound < maxAutoFixRounds {
				feedbackOverride = fmt.Sprintf("异构审查模型发现以下阻塞问题，请针对性修复并确保所有单测与红线继续通过：\n%s", blocking)
				e.emitRunSystemEvent(ctx, run.ID, reviewAtt.ID, map[string]any{
					"event":   "review_rework",
					"round":   fixRound + 1,
					"message": fmt.Sprintf("异构审查退回修改，自动回灌阻塞项给编码模型修复（第 %d/%d 次自动修复）…", fixRound+1, maxAutoFixRounds),
				})
				continue
			}
			e.failAttemptAndRun(ctx, reviewAtt, fmt.Sprintf("异构审查要求返工，但已用完本轮自动修复额度（%d 次），请人工介入查看阻塞项", maxAutoFixRounds))
			return reviewAtt, fmt.Errorf("review requested rework after exhausting auto-fix budget")
		}
		if reviewAtt.Status == domain.NodeStatusFailed {
			return reviewAtt, nil
		}

		// 4. Review passed -> verify workspace snapshot hasn't drifted during review, then publish strict DeliveryReceipt!
		if afterSnap.IsGitRepo {
			verifySnap, vErr := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
			if vErr == nil && verifySnap.IsGitRepo && verifySnap.Token != snapshotToken {
				e.failAttemptAndRun(ctx, reviewAtt, "审查期间检测到工作区代码发生变化，为防止旧证据假绿已中止发布回执，请重跑审查")
				return reviewAtt, fmt.Errorf("workspace drifted during review")
			}
		}

		task, err := e.store.GetTask(ctx, run.TaskID)
		if err != nil {
			return reviewAtt, err
		}
		if err := e.publishStrictDeliveryReceipt(ctx, proj, task, run, reviewAtt, &report); err != nil {
			e.failAttemptAndRun(ctx, reviewAtt, "发布交付回执失败："+err.Error())
			return reviewAtt, err
		}
		return reviewAtt, nil
	}

	return lastAttempt, nil
}

// runReviewWithRealEvidence runs a standalone review attempt (e.g., after manual edits or AC bump)
// by re-running the deterministic Checker first so DeliveryReceipt is always backed by fresh evidence.
func (e *Engine) runReviewWithRealEvidence(ctx context.Context, runID, modelAlias, promptOverride string) (domain.NodeAttempt, error) {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.NodeAttempt{}, err
	}

	snap, snapErr := runtime.SnapshotWorkspace(ctx, run.WorkspacePath)
	var reportPtr *domain.CheckerReport
	var diffText string
	var snapshotToken string
	var changedFiles []string

	if snapErr == nil && snap.IsGitRepo {
		profile := checker.ResolveEffectiveProfile(run.WorkspacePath, proj)
		baseRef := run.BaseCommit
		if baseRef == "" {
			baseRef = profile.BaseRef
		}
		rep, dText, checkErr := checker.RunProfileWithDiff(ctx, run.WorkspacePath, profile, baseRef, 0)
		if checkErr != nil {
			rep.Passed = false
			rep.DiffError = checkErr.Error()
		}
		reportPtr = &rep
		diffText = dText
		changedFiles = rep.ChangedFiles
		snapshotToken = rep.HeadCommit
		if snapshotToken == "" {
			snapshotToken = snap.Token
		}
		if snapshotToken != "" && snapshotToken != run.CurrentHeadCommit {
			run.CurrentHeadCommit = snapshotToken
			run.UpdatedAt = time.Now().UTC()
			_ = e.store.UpdateRun(ctx, run)
		}
		if !rep.Passed {
			return domain.NodeAttempt{}, fmt.Errorf("确定性自检未通过（%s），请先修复后再审查", summarizeCheckerOneLine(rep))
		}
	}

	att, err := e.executeNodeLocked(ctx, ExecuteNodeInput{
		RunID:           run.ID,
		NodeKey:         "review",
		TriggeredBy:     "retry_single",
		ModelAlias:      modelAlias,
		PromptOverride:  promptOverride,
		HeadCommit:      snapshotToken,
		ChangedPaths:    changedFiles,
		PlanSummary:     e.latestApprovedPlanMarkdown(ctx, run.ID),
		ReviewDiff:      clipText(diffText, maxReviewDiffBytes),
		CheckerReport:   reportPtr,
		SkipAutoReceipt: reportPtr != nil,
	})
	if err != nil || att.Status == domain.NodeStatusFailed {
		return att, err
	}
	if reportPtr != nil && att.GateVerdict == "pass" {
		task, tErr := e.store.GetTask(ctx, run.TaskID)
		if tErr != nil {
			return att, tErr
		}
		run, _ = e.store.GetRun(ctx, run.ID)
		if pubErr := e.publishStrictDeliveryReceipt(ctx, proj, task, run, att, reportPtr); pubErr != nil {
			e.failAttemptAndRun(ctx, att, "发布交付回执失败："+pubErr.Error())
			return att, pubErr
		}
	}
	return att, nil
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
) error {
	if report != nil && !report.Passed {
		return fmt.Errorf("checker report did not pass")
	}
	if err := e.publishDeliveryReceiptWithReport(ctx, proj, task, run, attempt, json.RawMessage(attempt.GatePayloadJSON), report); err != nil {
		return err
	}
	finished := time.Now().UTC()
	run.Status = domain.RunStatusReadyForAccept
	run.UpdatedAt = finished
	task.Status = domain.TaskStatusAccept
	task.ReadyForAcceptAt = &finished
	task.UpdatedAt = finished
	if err := e.store.UpdateRun(ctx, run); err != nil {
		return err
	}
	if err := e.store.UpdateTask(ctx, task); err != nil {
		return err
	}
	e.emitRunSystemEvent(ctx, run.ID, attempt.ID, map[string]any{
		"event":   "delivery_receipt_ready",
		"nodeKey": "accept",
		"message": fmt.Sprintf("异构审查通过，已生成可验收交付回执（口径 v%d @ %s）", task.AgreementVersion, runtime.FormatSnapshotShort(attempt.HeadCommit)),
	})
	return nil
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
		ID:          uuid.NewString(),
		AttemptID:   attemptID,
		RunID:       runID,
		Seq:         e.eventSeq.Add(1),
		Type:        evType,
		PayloadJSON: string(raw),
		CreatedAt:   time.Now().UTC(),
	}
	if attemptID != "" {
		_ = e.store.AppendAttemptEvent(ctx, ev)
	}
	e.hub.Publish(ev)
}

func (e *Engine) latestApprovedPlanMarkdown(ctx context.Context, runID string) string {
	attempts, err := e.store.ListNodeAttempts(ctx, runID)
	if err != nil {
		return ""
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.NodeKey != "plan" || a.Status != domain.NodeStatusSucceeded || a.GatePayloadJSON == "" {
			continue
		}
		var parsed struct {
			Summary string `json:"summary"`
			Steps   []struct {
				Title      string   `json:"title"`
				Files      []string `json:"files"`
				Checkpoint string   `json:"checkpoint"`
			} `json:"steps"`
			AdversarialSelfReview []string `json:"adversarial_self_review"`
		}
		if err := json.Unmarshal([]byte(a.GatePayloadJSON), &parsed); err != nil {
			return ""
		}
		var b strings.Builder
		if parsed.Summary != "" {
			fmt.Fprintf(&b, "方案摘要：%s\n", parsed.Summary)
		}
		for idx, st := range parsed.Steps {
			fmt.Fprintf(&b, "%d. %s", idx+1, st.Title)
			if len(st.Files) > 0 {
				fmt.Fprintf(&b, "（文件：%s）", strings.Join(st.Files, ", "))
			}
			if st.Checkpoint != "" {
				fmt.Fprintf(&b, " — 验证点：%s", st.Checkpoint)
			}
			b.WriteString("\n")
		}
		if len(parsed.AdversarialSelfReview) > 0 {
			b.WriteString("需警惕风险点：\n")
			for _, risk := range parsed.AdversarialSelfReview {
				fmt.Fprintf(&b, "- %s\n", risk)
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

func attemptCheckerPassed(a domain.NodeAttempt) bool {
	if a.ArtifactsJSON == "" {
		return false
	}
	var parsed struct {
		CheckerReport *domain.CheckerReport `json:"checkerReport"`
	}
	if err := json.Unmarshal([]byte(a.ArtifactsJSON), &parsed); err != nil || parsed.CheckerReport == nil {
		return false
	}
	return parsed.CheckerReport.Passed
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
	return fmt.Sprintf("自检%s · 命令 %d 通过 / %d 失败 · 阻断红线 %d 条 · 变更 %d 个文件",
		verdict, passCmd, failCmd, blockFindings, len(r.ChangedFiles))
}

func buildCheckerFixInstruction(r domain.CheckerReport, round int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "上一轮编码未能通过确定性机器自检（自动修复第 %d/%d 轮），请只针对以下失败项进行最小修复：\n\n", round, maxAutoFixRounds)
	if r.DiffError != "" {
		fmt.Fprintf(&b, "- 增量 Diff 扫描异常：%s\n", r.DiffError)
	}
	for _, c := range r.CommandResults {
		if !c.Passed {
			fmt.Fprintf(&b, "### 命令失败：%s (`%s`, exit=%d)\n", c.Name, c.Command, c.ExitCode)
			errOut := strings.TrimSpace(c.Stderr)
			if errOut == "" {
				errOut = strings.TrimSpace(c.Stdout)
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

func extractBlockingIssues(rawJSON string) string {
	var parsed struct {
		ReviewSummary  string   `json:"review_summary"`
		BlockingIssues []string `json:"blocking_issues"`
	}
	_ = json.Unmarshal([]byte(rawJSON), &parsed)
	var lines []string
	for _, item := range parsed.BlockingIssues {
		if t := strings.TrimSpace(item); t != "" {
			lines = append(lines, "- "+t)
		}
	}
	if len(lines) == 0 && strings.TrimSpace(parsed.ReviewSummary) != "" {
		lines = append(lines, "- "+strings.TrimSpace(parsed.ReviewSummary))
	}
	if len(lines) == 0 {
		return "- 异构审查模型给出了 rework 裁决，请核对最新审查记录并修复"
	}
	return strings.Join(lines, "\n")
}

func clipText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "\n... [已按预算截断，请按需在工作区查看完整文件] ..."
}

func (e *Engine) acquireRunLock(runID, workspacePath string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeRuns == nil {
		e.activeRuns = make(map[string]struct{})
	}
	if e.activeWorkspaces == nil {
		e.activeWorkspaces = make(map[string]string)
	}
	if _, exists := e.activeRuns[runID]; exists {
		return ErrRunBusy
	}
	if workspacePath != "" {
		clean := filepath.Clean(workspacePath)
		if owner, busy := e.activeWorkspaces[clean]; busy && owner != runID {
			return ErrWorkspaceBusy
		}
		e.activeWorkspaces[clean] = runID
	}
	e.activeRuns[runID] = struct{}{}
	return nil
}

func (e *Engine) releaseRunLock(runID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.activeRuns, runID)
	for path, owner := range e.activeWorkspaces {
		if owner == runID {
			delete(e.activeWorkspaces, path)
		}
	}
}
