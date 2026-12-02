package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/google/uuid"
)

// TakeoverRunInput transfers active control of an implement Run to a human engineer.
type TakeoverRunInput struct {
	RunID       string `json:"runId"`
	PlanNodeKey string `json:"planNodeKey,omitempty"`
	Reason      string `json:"reason,omitempty"`
	TakenOverBy string `json:"takenOverBy,omitempty"`
}

// TakeoverRunResult reports the persisted takeover state and pre-takeover workspace snapshots.
type TakeoverRunResult struct {
	Run        domain.Run                `json:"run"`
	Takeover   domain.HumanTakeoverState `json:"takeover"`
	WasRunning bool                      `json:"wasRunning"`
}

// HandbackMode controls what happens after a human finishes local edits and hands the Run back.
type HandbackMode string

const (
	HandbackModeResubmit      HandbackMode = "resubmit"
	HandbackModeContinueAgent HandbackMode = "continue_agent"
)

// HandbackRunInput returns control from human takeover back to the platform workflow engine.
type HandbackRunInput struct {
	RunID           string               `json:"runId"`
	Mode            HandbackMode         `json:"mode,omitempty"` // resubmit (default) | continue_agent
	Note            string               `json:"note,omitempty"`
	PlanNodeKey     string               `json:"planNodeKey,omitempty"`
	ModelAlias      string               `json:"modelAlias,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
}

// HandbackRunResult describes the post-handback snapshot comparison and next scheduled action.
type HandbackRunResult struct {
	Run          domain.Run   `json:"run"`
	Mode         HandbackMode `json:"mode"`
	ChangedRepos []string     `json:"changedRepos,omitempty"`
	Action       string       `json:"action"` // rerun_verify | refresh_receipt | continue_agent | resume_dag
	TargetNode   string       `json:"targetNode,omitempty"`
	TargetStep   string       `json:"targetStep,omitempty"`
}

// SteerRunInput injects a mid-flight correction instruction into an implement Run,
// stopping any active agent turn while preserving worktree edits and re-running the target step.
type SteerRunInput struct {
	RunID           string               `json:"runId"`
	Instruction     string               `json:"instruction"`
	PlanNodeKey     string               `json:"planNodeKey,omitempty"`
	StepKey         string               `json:"stepKey,omitempty"`
	ModelAlias      string               `json:"modelAlias,omitempty"`
	Async           bool                 `json:"async,omitempty"`
	WorkspaceMode   domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree bool                 `json:"disableWorktree,omitempty"`
}

// SteerRunResult reports the targeted step/package that received the mid-flight correction.
type SteerRunResult struct {
	Run        domain.Run `json:"run"`
	WasRunning bool       `json:"wasRunning"`
	TargetNode string     `json:"targetNode,omitempty"`
	TargetStep string     `json:"targetStep,omitempty"`
}

// stopAndAcquireRunLock cancels any active execution for runID and waits until the Run lock
// is cleanly acquired by this caller. If stopping times out, it returns an error rather than
// proceeding without holding the lock.
func (e *Engine) stopAndAcquireRunLock(caller *context.Context, runID string, waitTimeout time.Duration) (wasRunning bool, err error) {
	if waitTimeout <= 0 {
		waitTimeout = 6 * time.Second
	}
	ctx := *caller
	deadline := time.Now().Add(waitTimeout)
	for {
		lockErr := e.acquireRunLock(runID, caller)
		if lockErr == nil {
			return wasRunning, nil
		}
		if !errors.Is(lockErr, ErrRunBusy) {
			return wasRunning, lockErr
		}
		wasRunning = true

		e.mu.Lock()
		cancel := e.activeCancels[runID]
		doneCh := e.activeRunDone[runID]
		e.mu.Unlock()

		if cancel != nil {
			cancel(errManualStop)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true, fmt.Errorf("停止当前执行超时，请稍后重试")
		}
		if doneCh != nil {
			timer := time.NewTimer(remaining)
			select {
			case <-doneCh:
				timer.Stop()
			case <-timer.C:
				return true, fmt.Errorf("停止当前执行超时，请稍后重试")
			case <-ctx.Done():
				timer.Stop()
				return true, ctx.Err()
			}
		} else {
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return true, ctx.Err()
			}
		}
	}
}

func primaryRepoKeyForRun(proj domain.Project, run domain.Run) string {
	if len(run.RepoWorkspaces) > 0 && run.WorkspacePath != "" {
		cleanPrimary := filepath.Clean(run.WorkspacePath)
		keys := make([]string, 0, len(run.RepoWorkspaces))
		for k := range run.RepoWorkspaces {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if rw := run.RepoWorkspaces[k]; rw.WorkspacePath != "" && filepath.Clean(rw.WorkspacePath) == cleanPrimary {
				return k
			}
		}
	}
	if pk := strings.TrimSpace(proj.PrimaryRepoName()); pk != "" {
		return pk
	}
	return "primary"
}

// captureStrictRepoSnapshots captures live git working-tree snapshots (including uncommitted/untracked files)
// across all repositories attached to run. Missing directories or git snapshot read errors fail closed.
func (e *Engine) captureStrictRepoSnapshots(ctx context.Context, proj domain.Project, run domain.Run) (map[string]string, error) {
	snaps := make(map[string]string)
	primaryKey := primaryRepoKeyForRun(proj, run)

	captureOne := func(repoKey, dir string) error {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return fmt.Errorf("仓库 %q 尚未初始化工作目录", repoKey)
		}
		if run.RunnerID == "" {
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				return fmt.Errorf("仓库 %q 工作目录不可访问（%s）", repoKey, dir)
			}
		}
		snap, err := e.workspace(run).Snapshot(ctx, dir)
		if err != nil {
			return fmt.Errorf("采集仓库 %q 快照失败: %w", repoKey, err)
		}
		if snap.IsGitRepo {
			if snap.Token == "" {
				return fmt.Errorf("仓库 %q 快照标识为空", repoKey)
			}
			snaps[repoKey] = snap.Token
		}
		return nil
	}

	if len(run.RepoWorkspaces) > 0 {
		keys := make([]string, 0, len(run.RepoWorkspaces))
		for k := range run.RepoWorkspaces {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		primaryCovered := false
		for _, k := range keys {
			rw := run.RepoWorkspaces[k]
			if err := captureOne(k, rw.WorkspacePath); err != nil {
				return nil, err
			}
			if run.WorkspacePath != "" && filepath.Clean(rw.WorkspacePath) == filepath.Clean(run.WorkspacePath) {
				primaryCovered = true
			}
		}
		if run.WorkspacePath != "" && !primaryCovered {
			if err := captureOne(primaryKey, run.WorkspacePath); err != nil {
				return nil, err
			}
		}
		return snaps, nil
	}

	if run.WorkspacePath != "" {
		if err := captureOne(primaryKey, run.WorkspacePath); err != nil {
			return nil, err
		}
	}
	return snaps, nil
}

func diffRepoSnapshots(ctx context.Context, run domain.Run, before, after map[string]string) []string {
	keysSet := make(map[string]struct{}, len(before)+len(after))
	for k := range before {
		keysSet[k] = struct{}{}
	}
	for k := range after {
		keysSet[k] = struct{}{}
	}
	var changed []string
	for k := range keysSet {
		dir := run.WorkspacePath
		if rw, ok := run.RepoWorkspaces[k]; ok {
			dir = rw.WorkspacePath
		}
		if !sameWorkspaceContent(ctx, run, dir, before[k], after[k]) {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	return changed
}

// inferActiveImplementTarget inspects live attempts & planNodes to locate the active/blocked/latest
// implement work package and step key before/after stopping a Run.
func (e *Engine) inferActiveImplementTarget(
	ctx context.Context,
	runID string,
	implAct domain.NodeActivation,
	explicitPlanNodeKey string,
) (planNodeKey string, stepKey string, ambiguous bool) {
	allPNs, _ := e.store.ListStagePlanNodes(ctx, implAct.ID)
	attempts, _ := e.store.ListNodeAttempts(ctx, runID)

	if len(allPNs) > 0 {
		if key := strings.TrimSpace(explicitPlanNodeKey); key != "" {
			for _, pn := range allPNs {
				if pn.NodeKey == key {
					return pn.NodeKey, latestStepKeyForPlanNode(attempts, implAct.ID, pn.ID), false
				}
			}
		}
		var runningPNs, issuePNs []domain.StagePlanNode
		for _, pn := range allPNs {
			if pn.Spec.EffectiveKind() != domain.PlanNodeKindSubSOP && pn.NodeKey != domain.SOPKeyFinalGate {
				continue
			}
			switch pn.Status {
			case domain.PlanNodeStatusRunning:
				runningPNs = append(runningPNs, pn)
			case domain.PlanNodeStatusFailed, domain.PlanNodeStatusWaitingHuman:
				issuePNs = append(issuePNs, pn)
			}
		}
		if len(runningPNs) == 1 {
			return runningPNs[0].NodeKey, latestStepKeyForPlanNode(attempts, implAct.ID, runningPNs[0].ID), false
		}
		if len(runningPNs) > 1 {
			return "", "", true
		}
		if len(issuePNs) == 1 {
			return issuePNs[0].NodeKey, latestStepKeyForPlanNode(attempts, implAct.ID, issuePNs[0].ID), false
		}
		if len(issuePNs) > 1 {
			return "", "", true
		}
		// Single sub_sop plan: unambiguous fallback.
		var subSOPs []domain.StagePlanNode
		for _, pn := range allPNs {
			if pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP {
				subSOPs = append(subSOPs, pn)
			}
		}
		if len(subSOPs) == 1 {
			return subSOPs[0].NodeKey, latestStepKeyForPlanNode(attempts, implAct.ID, subSOPs[0].ID), false
		}
		return "", "", false
	}

	// Non-DAG implement activation: locate running/failed/latest attempt stepKey.
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ActivationID != implAct.ID || a.Stale {
			continue
		}
		if a.Status == domain.NodeStatusRunning || a.Status == domain.NodeStatusFailed || a.Status == domain.NodeStatusBlocked || a.Status == domain.NodeStatusWaitingHuman {
			return "", a.EffectiveStepKey(), false
		}
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ActivationID == implAct.ID && !a.Stale {
			return "", a.EffectiveStepKey(), false
		}
	}
	return "", "", false
}

func latestStepKeyForPlanNode(attempts []domain.NodeAttempt, actID, planNodeID string) string {
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ActivationID != actID || a.PlanNodeID != planNodeID || a.Stale {
			continue
		}
		if a.Status == domain.NodeStatusRunning || a.Status == domain.NodeStatusFailed || a.Status == domain.NodeStatusBlocked || a.Status == domain.NodeStatusWaitingHuman {
			return a.EffectiveStepKey()
		}
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ActivationID == actID && a.PlanNodeID == planNodeID && !a.Stale {
			return a.EffectiveStepKey()
		}
	}
	return ""
}

// TakeoverRun pauses any running implement execution, snapshots all attached repositories,
// and marks the Run as actively held by a human engineer until HandbackRun is called.
func (e *Engine) TakeoverRun(ctx context.Context, in TakeoverRunInput) (TakeoverRunResult, error) {
	if strings.TrimSpace(in.RunID) == "" {
		return TakeoverRunResult{}, fmt.Errorf("%w: runId 不能为空", ErrInvalidAdvance)
	}

	// Snapshot active target before cancellation resets running statuses.
	var prePlanNodeKey, preStepKey string
	if preAct, ok := e.latestStageActivation(ctx, in.RunID, domain.StageImplement); ok {
		prePlanNodeKey, preStepKey, _ = e.inferActiveImplementTarget(ctx, in.RunID, preAct, in.PlanNodeKey)
	}

	wasRunning, err := e.stopAndAcquireRunLock(&ctx, in.RunID, 6*time.Second)
	if err != nil {
		return TakeoverRunResult{}, err
	}
	defer e.releaseRunLock(in.RunID)

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return TakeoverRunResult{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return TakeoverRunResult{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return TakeoverRunResult{}, fmt.Errorf("%w: 任务已验收通过，不能再接手", ErrInvalidAdvance)
	}
	if run.IsHumanTakeoverActive() {
		return TakeoverRunResult{}, ErrHumanTakeoverActive
	}
	implAct, hasImpl := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !hasImpl {
		return TakeoverRunResult{}, fmt.Errorf("%w: 仅进入开发实现阶段后支持人工接手", ErrInvalidAdvance)
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return TakeoverRunResult{}, err
	}

	// Re-infer target under lock if pre-stop inference was empty.
	targetPlanNodeKey := strings.TrimSpace(in.PlanNodeKey)
	if targetPlanNodeKey == "" {
		targetPlanNodeKey = prePlanNodeKey
	}
	targetStepKey := preStepKey
	if targetPlanNodeKey == "" && targetStepKey == "" {
		inferredNode, inferredStep, _ := e.inferActiveImplementTarget(ctx, run.ID, implAct, targetPlanNodeKey)
		targetPlanNodeKey = inferredNode
		targetStepKey = inferredStep
	}
	if targetPlanNodeKey != "" {
		if allPNs, err := e.store.ListStagePlanNodes(ctx, implAct.ID); err == nil && len(allPNs) > 0 {
			found := false
			for _, pn := range allPNs {
				if pn.NodeKey == targetPlanNodeKey {
					found = true
					break
				}
			}
			if !found {
				return TakeoverRunResult{}, fmt.Errorf("%w: 工作包 %q 不存在", ErrInvalidAdvance, targetPlanNodeKey)
			}
		}
	}

	preSnapshots, err := e.captureStrictRepoSnapshots(ctx, proj, run)
	if err != nil {
		return TakeoverRunResult{}, err
	}

	now := time.Now().UTC()
	state := domain.HumanTakeoverState{
		Active:       true,
		TakenOverAt:  now,
		TakenOverBy:  strings.TrimSpace(in.TakenOverBy),
		Reason:       strings.TrimSpace(in.Reason),
		StageKey:     domain.StageImplement,
		ActivationID: implAct.ID,
		PlanNodeKey:  targetPlanNodeKey,
		StepKey:      targetStepKey,
		PreSnapshots: preSnapshots,
	}

	err = e.store.WithTransaction(ctx, func(tx repo.Store) error {
		task, err := tx.GetTask(ctx, run.TaskID)
		if err != nil {
			return err
		}
		task.Status, task.UpdatedAt = domain.TaskStatusWaitingHuman, now
		if err := tx.UpdateTask(ctx, task); err != nil {
			return err
		}
		if err := tx.AppendBreakpointEvent(ctx, domain.BreakpointEvent{ID: uuid.NewString(), TaskID: task.ID, RunID: run.ID, NodeKey: targetPlanNodeKey, Kind: domain.BreakpointManualHandoff, Summary: "人工接手开发实现", Detail: state.Reason, CreatedAt: now}); err != nil {
			return err
		}
		run.HumanTakeover = &state
		run.Status = domain.RunStatusWaitingHuman
		run.UpdatedAt = now
		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}
		implAct.Status = domain.NodeStatusWaitingHuman
		implAct.UpdatedAt = now
		return tx.UpdateNodeActivation(ctx, implAct)
	})
	if err != nil {
		return TakeoverRunResult{}, err
	}

	msg := "已进入人工接手状态：你可以在本地工具直接修改工作区代码，完成后点击「交还并重审」"
	if state.Reason != "" {
		msg = fmt.Sprintf("已进入人工接手状态（%s）", state.Reason)
	}
	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":       "human_takeover_started",
		"stageKey":    domain.StageImplement,
		"planNodeKey": state.PlanNodeKey,
		"stepKey":     state.StepKey,
		"wasRunning":  wasRunning,
		"reason":      state.Reason,
		"message":     msg,
	})

	return TakeoverRunResult{
		Run:        run,
		Takeover:   state,
		WasRunning: wasRunning,
	}, nil
}

type handbackPlan struct {
	res             HandbackRunResult
	runStage        *RunStageInput
	refreshReceipt  bool
	staleReason     string
	resetPlanNodes  []domain.StagePlanNode
	stalePlanNodeID []string
	liveSnapshots   map[string]string
	primarySnap     string
}

// HandbackRun completes human takeover synchronously (or prepares and runs the next verification/coding step).
func (e *Engine) HandbackRun(ctx context.Context, in HandbackRunInput) (HandbackRunResult, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return HandbackRunResult{}, err
	}
	defer e.releaseRunLock(in.RunID)

	plan, err := e.prepareHandbackLocked(ctx, in)
	if err != nil {
		return HandbackRunResult{}, err
	}
	if plan.refreshReceipt {
		if _, err := e.refreshHandbackReceipt(ctx, plan.res.Run); err != nil {
			return plan.res, err
		}
		if refreshed, err := e.store.GetRun(ctx, in.RunID); err == nil {
			plan.res.Run = refreshed
		}
		return plan.res, nil
	}
	if plan.runStage != nil {
		if _, err := e.runStageLocked(ctx, *plan.runStage); err != nil {
			return plan.res, err
		}
		if refreshed, err := e.store.GetRun(ctx, in.RunID); err == nil {
			plan.res.Run = refreshed
		}
	}
	return plan.res, nil
}

// StartHandbackRunAsync atomically clears takeover state under the Run lock and executes
// re-verification / receipt refresh / continued coding asynchronously.
func (e *Engine) StartHandbackRunAsync(ctx context.Context, in HandbackRunInput) (HandbackRunResult, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return HandbackRunResult{}, err
	}
	plan, err := e.prepareHandbackLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return HandbackRunResult{}, err
	}

	if plan.refreshReceipt {
		_, err := e.refreshHandbackReceipt(ctx, plan.res.Run)
		if refreshed, rErr := e.store.GetRun(ctx, in.RunID); rErr == nil {
			plan.res.Run = refreshed
		}
		e.releaseRunLock(in.RunID)
		if err != nil {
			return plan.res, err
		}
		return plan.res, nil
	}
	if plan.runStage == nil {
		e.releaseRunLock(in.RunID)
		return plan.res, nil
	}

	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	stageIn := *plan.runStage
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartHandbackRunAsync", "runId", in.RunID, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, stageIn); execErr != nil && !errors.Is(execErr, context.Canceled) {
			slog.Warn("async handback execution finished with error", "runId", in.RunID, "err", execErr)
		}
	}()
	return plan.res, nil
}

func (e *Engine) prepareHandbackLocked(ctx context.Context, in HandbackRunInput) (handbackPlan, error) {
	mode := HandbackMode(strings.ToLower(strings.TrimSpace(string(in.Mode))))
	if mode == "" {
		mode = HandbackModeResubmit
	}
	if mode != HandbackModeResubmit && mode != HandbackModeContinueAgent {
		return handbackPlan{}, fmt.Errorf("%w: 不支持的交还模式 %q（仅支持 resubmit 或 continue_agent）", ErrInvalidAdvance, mode)
	}

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return handbackPlan{}, err
	}
	if !run.IsHumanTakeoverActive() {
		return handbackPlan{}, fmt.Errorf("%w: 当前任务并未处于人工接手状态", ErrInvalidAdvance)
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return handbackPlan{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return handbackPlan{}, fmt.Errorf("%w: 任务已验收通过", ErrInvalidAdvance)
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return handbackPlan{}, err
	}
	implAct, hasImpl := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !hasImpl {
		return handbackPlan{}, fmt.Errorf("%w: 当前尚未激活开发实现阶段", ErrInvalidAdvance)
	}

	liveSnaps, err := e.captureStrictRepoSnapshots(ctx, proj, run)
	if err != nil {
		return handbackPlan{}, err
	}
	takeover := *run.HumanTakeover
	changedRepos := diffRepoSnapshots(ctx, run, takeover.PreSnapshots, liveSnaps)

	// Also detect drift against the latest non-stale DeliveryReceipt if any.
	receipts, _ := e.store.ListDeliveryReceiptsByTask(ctx, task.ID)
	var latestFreshReceipt *domain.DeliveryReceipt
	for i := range receipts {
		if receipts[i].RunID == run.ID && !receipts[i].Stale {
			r := receiptForComparison(ctx, run, receipts[i])
			latestFreshReceipt = &r
			break
		}
	}
	primaryKey := primaryRepoKeyForRun(proj, run)
	primarySnap := liveSnaps[primaryKey]
	// A HEAD-only change affects just the repositories with commit-bound checks.
	verifyRepos := slices.Clone(changedRepos)
	receiptDrifted := false
	if latestFreshReceipt != nil {
		for _, check := range latestFreshReceipt.CommitChecks() {
			key := check.RepoKey
			if key == "" {
				key = primaryKey
			}
			if !check.Matches(liveSnaps[key]) && !slices.Contains(verifyRepos, key) {
				verifyRepos = append(verifyRepos, key)
			}
		}
		if stale, _ := latestFreshReceipt.EvaluateStale(task.AgreementVersion, primarySnap); stale {
			receiptDrifted = true
		}
		if stale, _ := latestFreshReceipt.EvaluateRepoSnapshotsStale(liveSnaps); stale {
			receiptDrifted = true
		}
	}

	note := strings.TrimSpace(in.Note)
	promptOverride := ""
	if note != "" {
		promptOverride = fmt.Sprintf("[人工接手修改说明] %s", note)
	}

	allPNs, _ := e.store.ListStagePlanNodes(ctx, implAct.ID)
	isDAG := implAct.ExecutionPlan != nil && len(implAct.ExecutionPlan.Nodes) > 0 && len(allPNs) > 0
	defaultSOP := e.effectiveActivationSOP(ctx, run, domain.StageImplement, &implAct)
	staleReason := "人工接手修改并交还工作区，受影响验证与旧回执已标为 stale"
	if len(changedRepos) > 0 {
		staleReason = fmt.Sprintf("人工接手修改了仓库（%s）并交还，受影响验证与旧回执已标为 stale", strings.Join(changedRepos, "、"))
	}

	plan := handbackPlan{
		liveSnapshots: liveSnaps,
		primarySnap:   primarySnap,
		staleReason:   staleReason,
		res: HandbackRunResult{
			Mode:         mode,
			ChangedRepos: changedRepos,
		},
	}

	if !isDAG {
		if err := e.planSingleSOPHandback(ctx, run, implAct, defaultSOP, mode, promptOverride, strings.TrimSpace(in.ModelAlias), len(changedRepos) > 0 || receiptDrifted, &plan); err != nil {
			return handbackPlan{}, err
		}
	} else {
		if err := e.planDAGHandback(ctx, proj, run, implAct, defaultSOP, allPNs, takeover, mode, strings.TrimSpace(in.PlanNodeKey), promptOverride, strings.TrimSpace(in.ModelAlias), verifyRepos, receiptDrifted, &plan); err != nil {
			return handbackPlan{}, err
		}
	}

	if plan.runStage != nil {
		plan.runStage.DisableWorktree = resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false)
	}
	// Commit takeover clearance, snapshot refresh, receipt invalidation, and any PlanNode resets atomically.
	now := time.Now().UTC()
	err = e.store.WithTransaction(ctx, func(tx repo.Store) error {
		run.HumanTakeover = nil
		if primarySnap != "" {
			run.CurrentHeadCommit = primarySnap
		}
		if len(run.RepoWorkspaces) > 0 {
			for k, rw := range run.RepoWorkspaces {
				if tok, ok := liveSnaps[k]; ok && tok != "" {
					rw.HeadCommit = tok
					run.RepoWorkspaces[k] = rw
				}
			}
		}
		run.Status = domain.RunStatusRunning
		if plan.refreshReceipt {
			run.Status = domain.RunStatusPending
		}
		run.UpdatedAt = now
		if err := tx.UpdateRun(ctx, run); err != nil {
			return err
		}

		if plan.refreshReceipt {
			implAct.Status = domain.NodeStatusSucceeded
		} else {
			implAct.Status = domain.NodeStatusRunning
		}
		implAct.UpdatedAt = now
		if err := tx.UpdateNodeActivation(ctx, implAct); err != nil {
			return err
		}

		// Mark non-stale receipts stale whenever code drifted or we're re-running steps.
		if len(changedRepos) > 0 || receiptDrifted || plan.runStage != nil {
			rcs, rErr := tx.ListDeliveryReceiptsByTask(ctx, task.ID)
			if rErr != nil {
				return rErr
			}
			for _, rc := range rcs {
				if rc.RunID == run.ID && !rc.Stale {
					rc.Stale = true
					rc.StaleReason = staleReason
					if err := tx.UpdateDeliveryReceipt(ctx, rc); err != nil {
						return err
					}
				}
			}
		}

		// Reset affected PlanNodes & mark their stale attempts inside the same transaction.
		for _, pnID := range plan.stalePlanNodeID {
			if err := tx.MarkAttemptsStaleByPlanNode(ctx, implAct.ID, pnID, staleReason); err != nil {
				return err
			}
		}
		for _, pn := range plan.resetPlanNodes {
			pn.UpdatedAt = now
			if err := tx.UpdateStagePlanNode(ctx, pn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return handbackPlan{}, err
	}

	plan.res.Run = run
	msg := "已交还控制权并开始重新送审"
	if mode == HandbackModeContinueAgent {
		msg = "已交还控制权，交由 AI 基于当前工作区继续编码"
	} else if plan.refreshReceipt {
		msg = "已交还控制权并按最新工作区快照刷新交付回执"
	}
	if note != "" {
		msg += " · 说明：" + note
	}
	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":        "human_takeover_handed_back",
		"stageKey":     domain.StageImplement,
		"mode":         mode,
		"action":       plan.res.Action,
		"targetNode":   plan.res.TargetNode,
		"targetStep":   plan.res.TargetStep,
		"changedRepos": changedRepos,
		"note":         note,
		"message":      msg,
	})
	return plan, nil
}

func (e *Engine) planSingleSOPHandback(
	ctx context.Context,
	run domain.Run,
	implAct domain.NodeActivation,
	sop domain.StageSOP,
	mode HandbackMode,
	promptOverride string,
	modelAlias string,
	hasDrift bool,
	plan *handbackPlan,
) error {
	if mode == HandbackModeContinueAgent {
		agentKey := sop.PrimaryAgentStepKey()
		if agentKey == "" {
			return fmt.Errorf("%w: 当前冻结 SOP 不包含编码步骤，无法交还给 AI 继续编码", ErrInvalidAdvance)
		}
		plan.res.Action = "continue_agent"
		plan.res.TargetStep = agentKey
		plan.runStage = &RunStageInput{
			RunID:          run.ID,
			StageKey:       domain.StageImplement,
			ActivationID:   implAct.ID,
			TriggeredBy:    "handback_continue",
			Action:         StageActionReplayFromStep,
			TargetStepKey:  agentKey,
			PromptOverride: promptOverride,
			ModelAlias:     modelAlias,
		}
		return nil
	}

	// mode == HandbackModeResubmit
	verifyKey := sop.FirstVerificationStepKey()
	if verifyKey != "" {
		// Note: check steps do not read PromptOverride, but downstream review steps may still see context.
		plan.res.Action = "rerun_verify"
		plan.res.TargetStep = verifyKey
		plan.runStage = &RunStageInput{
			RunID:          run.ID,
			StageKey:       domain.StageImplement,
			ActivationID:   implAct.ID,
			TriggeredBy:    "handback_resubmit",
			Action:         StageActionReplayFromStep,
			TargetStepKey:  verifyKey,
			PromptOverride: promptOverride,
			ModelAlias:     modelAlias,
		}
		return nil
	}

	// SOP has no verification steps: ensure either coding already succeeded or human made real changes.
	attempts, _ := e.store.ListNodeAttempts(ctx, run.ID)
	hasSucceededCode := false
	for _, a := range attempts {
		if a.ActivationID == implAct.ID && !a.Stale && a.Status == domain.NodeStatusSucceeded {
			hasSucceededCode = true
			break
		}
	}
	if !hasSucceededCode && !hasDrift {
		return fmt.Errorf("%w: 当前实现阶段尚未完成编码且未检测到人工代码改动，请选择「交还让 AI 继续」或先在本地修改代码", ErrInvalidAdvance)
	}
	plan.res.Action = "refresh_receipt"
	plan.refreshReceipt = true
	return nil
}

func (e *Engine) planDAGHandback(
	ctx context.Context,
	proj domain.Project,
	run domain.Run,
	implAct domain.NodeActivation,
	defaultSOP domain.StageSOP,
	allPNs []domain.StagePlanNode,
	takeover domain.HumanTakeoverState,
	mode HandbackMode,
	explicitPlanNodeKey string,
	promptOverride string,
	modelAlias string,
	changedRepos []string,
	receiptDrifted bool,
	plan *handbackPlan,
) error {
	primaryKey := primaryRepoKeyForRun(proj, run)
	pnByKey := make(map[string]domain.StagePlanNode, len(allPNs))
	for _, pn := range allPNs {
		pnByKey[pn.NodeKey] = pn
	}
	changedRepoSet := make(map[string]bool, len(changedRepos))
	for _, r := range changedRepos {
		changedRepoSet[r] = true
	}

	effectiveRepoForPN := func(pn domain.StagePlanNode) string {
		if rk := strings.TrimSpace(pn.Spec.RepoKey); rk != "" {
			return rk
		}
		if sop := resolvePlanNodeSOP(implAct, pn, defaultSOP); strings.TrimSpace(sop.TargetRepo) != "" {
			return strings.TrimSpace(sop.TargetRepo)
		}
		return primaryKey
	}

	// Helper: resolve unambiguous single target sub_sop package.
	resolveContinueTarget := func() (domain.StagePlanNode, error) {
		if explicitPlanNodeKey != "" {
			pn, ok := pnByKey[explicitPlanNodeKey]
			if !ok {
				return domain.StagePlanNode{}, fmt.Errorf("%w: 工作包 %q 不存在", ErrInvalidAdvance, explicitPlanNodeKey)
			}
			if pn.Spec.EffectiveKind() != domain.PlanNodeKindSubSOP {
				return domain.StagePlanNode{}, fmt.Errorf("%w: 工作包 %q 不是开发工作包，无法交给 AI 编码", ErrInvalidAdvance, explicitPlanNodeKey)
			}
			return pn, nil
		}
		if takeover.PlanNodeKey != "" {
			if pn, ok := pnByKey[takeover.PlanNodeKey]; ok && pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP {
				return pn, nil
			}
		}
		var candidates []domain.StagePlanNode
		for _, pn := range allPNs {
			if pn.Spec.EffectiveKind() != domain.PlanNodeKindSubSOP || pn.NodeKey == domain.SOPKeyFinalGate {
				continue
			}
			if pn.Status != domain.PlanNodeStatusSucceeded && pn.Status != domain.PlanNodeStatusSkipped {
				candidates = append(candidates, pn)
			}
		}
		if len(candidates) == 1 {
			return candidates[0], nil
		}
		if len(candidates) > 1 {
			return domain.StagePlanNode{}, fmt.Errorf("%w: 当前存在多个未完成工作包，请显式指定要继续编码的 planNodeKey", ErrInvalidAdvance)
		}
		// All converged: check if changedRepos uniquely identifies one sub_sop.
		if len(changedRepoSet) > 0 {
			for _, pn := range allPNs {
				if pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP && pn.NodeKey != domain.SOPKeyFinalGate && changedRepoSet[effectiveRepoForPN(pn)] {
					candidates = append(candidates, pn)
				}
			}
			if len(candidates) == 1 {
				return candidates[0], nil
			}
		}
		var subSOPs []domain.StagePlanNode
		for _, pn := range allPNs {
			if pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP && pn.NodeKey != domain.SOPKeyFinalGate {
				subSOPs = append(subSOPs, pn)
			}
		}
		if len(subSOPs) == 1 {
			return subSOPs[0], nil
		}
		return domain.StagePlanNode{}, fmt.Errorf("%w: 多工作包任务交还给 AI 继续编码时请明确选择目标工作包", ErrInvalidAdvance)
	}

	if mode == HandbackModeContinueAgent {
		targetPN, err := resolveContinueTarget()
		if err != nil {
			return err
		}
		sop := resolvePlanNodeSOP(implAct, targetPN, defaultSOP)
		agentKey := sop.PrimaryAgentStepKey()
		if agentKey == "" {
			return fmt.Errorf("%w: 工作包 %q 的冻结 SOP 不包含编码步骤", ErrInvalidAdvance, targetPN.NodeKey)
		}
		affected := computeAffectedPlanNodeKeys(allPNs, []string{targetPN.NodeKey}, true)
		for _, pn := range allPNs {
			if !affected[pn.NodeKey] {
				continue
			}
			if pn.NodeKey != targetPN.NodeKey {
				plan.stalePlanNodeID = append(plan.stalePlanNodeID, pn.ID)
			}
			plan.resetPlanNodes = append(plan.resetPlanNodes, resetPlanNodeStruct(pn))
		}
		plan.res.Action = "continue_agent"
		plan.res.TargetNode = targetPN.NodeKey
		plan.res.TargetStep = agentKey
		plan.runStage = &RunStageInput{
			RunID:          run.ID,
			StageKey:       domain.StageImplement,
			ActivationID:   implAct.ID,
			TriggeredBy:    "handback_continue",
			Action:         StageActionReplayFromStep,
			PlanNodeKey:    targetPN.NodeKey,
			TargetStepKey:  agentKey,
			PromptOverride: promptOverride,
			ModelAlias:     modelAlias,
		}
		return nil
	}

	// mode == HandbackModeResubmit for DAG
	seedSet := make(map[string]bool)
	if explicitPlanNodeKey != "" {
		if _, ok := pnByKey[explicitPlanNodeKey]; !ok {
			return fmt.Errorf("%w: 工作包 %q 不存在", ErrInvalidAdvance, explicitPlanNodeKey)
		}
		seedSet[explicitPlanNodeKey] = true
	}

	// Include all non-converged sub_sop/checkpoint/final_gate nodes and all sub_sop nodes whose repo changed.
	for _, pn := range allPNs {
		if pn.NodeKey == domain.SOPKeyFinalGate {
			continue
		}
		kind := pn.Spec.EffectiveKind()
		if kind == domain.PlanNodeKindSubSOP && changedRepoSet[effectiveRepoForPN(pn)] {
			seedSet[pn.NodeKey] = true
		}
		if pn.Status != domain.PlanNodeStatusSucceeded && pn.Status != domain.PlanNodeStatusSkipped {
			seedSet[pn.NodeKey] = true
		}
	}

	// Also if takeover targeted a specific package that wasn't already included and no other seeds exist.
	if len(seedSet) == 0 && takeover.PlanNodeKey != "" {
		if _, ok := pnByKey[takeover.PlanNodeKey]; ok {
			seedSet[takeover.PlanNodeKey] = true
		}
	}

	if len(seedSet) == 0 {
		// All business work packages converged and no repo drifted since takeover.
		if fg, hasFG := pnByKey[domain.SOPKeyFinalGate]; hasFG {
			if receiptDrifted || fg.Status != domain.PlanNodeStatusSucceeded {
				plan.stalePlanNodeID = append(plan.stalePlanNodeID, fg.ID)
				plan.resetPlanNodes = append(plan.resetPlanNodes, resetPlanNodeStruct(fg))
				plan.res.Action = "rerun_verify"
				plan.res.TargetNode = domain.SOPKeyFinalGate
				plan.runStage = &RunStageInput{
					RunID:        run.ID,
					StageKey:     domain.StageImplement,
					ActivationID: implAct.ID,
					TriggeredBy:  "handback_resubmit",
					Action:       StageActionStart,
					ModelAlias:   modelAlias,
				}
				return nil
			}
		}
		plan.res.Action = "refresh_receipt"
		plan.refreshReceipt = true
		return nil
	}

	seeds := make([]string, 0, len(seedSet))
	for k := range seedSet {
		seeds = append(seeds, k)
	}
	sort.Strings(seeds)

	affected := computeAffectedPlanNodeKeys(allPNs, seeds, true)
	targetSteps := make(map[string]string)

	for _, pn := range allPNs {
		if !affected[pn.NodeKey] {
			continue
		}
		if seedSet[pn.NodeKey] && pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP {
			sop := resolvePlanNodeSOP(implAct, pn, defaultSOP)
			if vKey := sop.FirstVerificationStepKey(); vKey != "" {
				// Seed package with verification step: replay from first verification step (preserving manual edits).
				targetSteps[pn.NodeKey] = vKey
				plan.resetPlanNodes = append(plan.resetPlanNodes, resetPlanNodeStruct(pn))
				continue
			}
			// Seed package has no verification step of its own: if repo changed or already converged, keep it converged
			// so only downstream + _final_gate re-verify; if it never succeeded and wasn't changed, reject resubmit.
			if pn.Status != domain.PlanNodeStatusSucceeded && !changedRepoSet[effectiveRepoForPN(pn)] {
				return fmt.Errorf("%w: 工作包 %q 尚未完成编码且无人工代码改动，请选择「交还让 AI 继续」", ErrInvalidAdvance, pn.NodeKey)
			}
			if len(run.RepoWorkspaces) > 1 && changedRepoSet[effectiveRepoForPN(pn)] {
				plan.stalePlanNodeID = append(plan.stalePlanNodeID, pn.ID)
				plan.resetPlanNodes = append(plan.resetPlanNodes, resetPlanNodeStruct(pn))
				continue
			}
			// Preserve previously completed unchanged packages.
			if pn.Status != domain.PlanNodeStatusSucceeded {
				now := time.Now().UTC()
				cp := pn
				cp.Status = domain.PlanNodeStatusSucceeded
				cp.ErrorMessage = ""
				cp.FinishedAt = &now
				plan.resetPlanNodes = append(plan.resetPlanNodes, cp)
			}
			continue
		}
		// Downstream impacted package or _final_gate: full reset & mark attempts stale.
		plan.stalePlanNodeID = append(plan.stalePlanNodeID, pn.ID)
		plan.resetPlanNodes = append(plan.resetPlanNodes, resetPlanNodeStruct(pn))
	}

	// If no PlanNodes actually remain pending to run (e.g., single sub_sop without check/review and no _final_gate),
	// refresh the unified receipt directly.
	hasWorkToRun := len(targetSteps) > 0
	if !hasWorkToRun {
		for _, rn := range plan.resetPlanNodes {
			if rn.Status == domain.PlanNodeStatusPending {
				hasWorkToRun = true
				break
			}
		}
	}
	if !hasWorkToRun {
		plan.res.Action = "refresh_receipt"
		plan.refreshReceipt = true
		return nil
	}

	plan.res.Action = "rerun_verify"
	if len(seeds) == 1 {
		plan.res.TargetNode = seeds[0]
		plan.res.TargetStep = targetSteps[seeds[0]]
	} else {
		plan.res.Action = "resume_dag"
	}
	stageIn := &RunStageInput{
		RunID:               run.ID,
		StageKey:            domain.StageImplement,
		ActivationID:        implAct.ID,
		TriggeredBy:         "handback_resubmit",
		Action:              StageActionStart,
		PlanNodeTargetSteps: targetSteps,
		ModelAlias:          modelAlias,
	}
	// Only attach PromptOverride if a single package is being re-run (never broadcast a note to unrelated parallel nodes).
	if len(seeds) == 1 && promptOverride != "" {
		stageIn.PromptOverride = promptOverride
	}
	plan.runStage = stageIn
	return nil
}

func resetPlanNodeStruct(pn domain.StagePlanNode) domain.StagePlanNode {
	pn.Status = domain.PlanNodeStatusPending
	pn.ErrorMessage = ""
	pn.OutputJSON = ""
	pn.HumanSignalJSON = ""
	pn.StartedAt = nil
	pn.FinishedAt = nil
	return pn
}

// SteerRun injects a mid-flight correction instruction into an implement Run, stopping any active
// agent turn while preserving worktree code and re-running the targeted step synchronously.
func (e *Engine) SteerRun(ctx context.Context, in SteerRunInput) (SteerRunResult, error) {
	instruction := strings.TrimSpace(in.Instruction)
	if instruction == "" {
		return SteerRunResult{}, fmt.Errorf("%w: 纠偏指令不能为空", ErrInvalidAdvance)
	}
	var prePlanNodeKey, preStepKey string
	var preAmbiguous bool
	if preAct, ok := e.latestStageActivation(ctx, in.RunID, domain.StageImplement); ok {
		prePlanNodeKey, preStepKey, preAmbiguous = e.inferActiveImplementTarget(ctx, in.RunID, preAct, in.PlanNodeKey)
	}
	if strings.TrimSpace(in.PlanNodeKey) == "" && preAmbiguous {
		return SteerRunResult{}, fmt.Errorf("%w: 当前有多个工作包并行执行，请先选中要纠偏的具体工作包", ErrInvalidAdvance)
	}

	wasRunning, err := e.stopAndAcquireRunLock(&ctx, in.RunID, 6*time.Second)
	if err != nil {
		return SteerRunResult{}, err
	}
	defer e.releaseRunLock(in.RunID)

	res, stageIn, err := e.prepareSteerLocked(ctx, in, prePlanNodeKey, preStepKey, wasRunning)
	if err != nil {
		return SteerRunResult{}, err
	}
	if _, err := e.runStageLocked(ctx, stageIn); err != nil {
		return res, err
	}
	if refreshed, err := e.store.GetRun(ctx, in.RunID); err == nil {
		res.Run = refreshed
	}
	return res, nil
}

// StartSteerRunAsync stops any running implement turn, logs the steer instruction, and re-runs
// the targeted step asynchronously while holding the Run lock.
func (e *Engine) StartSteerRunAsync(ctx context.Context, in SteerRunInput) (SteerRunResult, error) {
	instruction := strings.TrimSpace(in.Instruction)
	if instruction == "" {
		return SteerRunResult{}, fmt.Errorf("%w: 纠偏指令不能为空", ErrInvalidAdvance)
	}
	var prePlanNodeKey, preStepKey string
	var preAmbiguous bool
	if preAct, ok := e.latestStageActivation(ctx, in.RunID, domain.StageImplement); ok {
		prePlanNodeKey, preStepKey, preAmbiguous = e.inferActiveImplementTarget(ctx, in.RunID, preAct, in.PlanNodeKey)
	}
	if strings.TrimSpace(in.PlanNodeKey) == "" && preAmbiguous {
		return SteerRunResult{}, fmt.Errorf("%w: 当前有多个工作包并行执行，请先选中要纠偏的具体工作包", ErrInvalidAdvance)
	}

	wasRunning, err := e.stopAndAcquireRunLock(&ctx, in.RunID, 6*time.Second)
	if err != nil {
		return SteerRunResult{}, err
	}

	res, stageIn, err := e.prepareSteerLocked(ctx, in, prePlanNodeKey, preStepKey, wasRunning)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return SteerRunResult{}, err
	}

	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartSteerRunAsync", "runId", in.RunID, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, stageIn); execErr != nil && !errors.Is(execErr, context.Canceled) {
			slog.Warn("async steer execution finished with error", "runId", in.RunID, "err", execErr)
		}
	}()
	return res, nil
}

func (e *Engine) prepareSteerLocked(
	ctx context.Context,
	in SteerRunInput,
	prePlanNodeKey string,
	preStepKey string,
	wasRunning bool,
) (SteerRunResult, RunStageInput, error) {
	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return SteerRunResult{}, RunStageInput{}, err
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return SteerRunResult{}, RunStageInput{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return SteerRunResult{}, RunStageInput{}, fmt.Errorf("%w: 任务已验收通过，不能再纠偏", ErrInvalidAdvance)
	}
	if run.IsHumanTakeoverActive() {
		return SteerRunResult{}, RunStageInput{}, ErrHumanTakeoverActive
	}
	implAct, ok := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !ok {
		return SteerRunResult{}, RunStageInput{}, fmt.Errorf("%w: 仅开发实现阶段支持中途纠偏", ErrInvalidAdvance)
	}

	targetPlanNodeKey := strings.TrimSpace(in.PlanNodeKey)
	if targetPlanNodeKey == "" {
		targetPlanNodeKey = prePlanNodeKey
	}
	targetStepKey := strings.TrimSpace(in.StepKey)
	if targetStepKey == "" {
		targetStepKey = preStepKey
	}
	if targetPlanNodeKey == "" && targetStepKey == "" {
		inferredNode, inferredStep, ambiguous := e.inferActiveImplementTarget(ctx, run.ID, implAct, targetPlanNodeKey)
		if ambiguous {
			return SteerRunResult{}, RunStageInput{}, fmt.Errorf("%w: 当前存在多个活跃工作包，请显式指定 planNodeKey", ErrInvalidAdvance)
		}
		targetPlanNodeKey = inferredNode
		targetStepKey = inferredStep
	}

	targetPN, _, sop, err := e.resolveStageStepRetryTargetLocked(ctx, run, implAct, domain.StageImplement, targetPlanNodeKey)
	if err != nil {
		return SteerRunResult{}, RunStageInput{}, err
	}

	// Ensure steering targets an executable coding agent step (never check or read-only review):
	// if currently at check/review or unset, resolve the nearest preceding agent step.
	resolvedStepKey := sop.SteerAgentStepKey(targetStepKey)
	if resolvedStepKey == "" {
		return SteerRunResult{}, RunStageInput{}, fmt.Errorf("%w: 当前冻结 SOP 中没有可接收纠偏指令的 AI 编码步骤", ErrInvalidAdvance)
	}
	targetStepKey = resolvedStepKey

	instruction := strings.TrimSpace(in.Instruction)
	retryIn := RetryStageStepInput{
		WorkspaceMode: in.WorkspaceMode, DisableWorktree: in.DisableWorktree,
		RunID:          run.ID,
		StageKey:       domain.StageImplement,
		PlanNodeKey:    targetPlanNodeKey,
		StepKey:        targetStepKey,
		Cascade:        true,
		ModelAlias:     strings.TrimSpace(in.ModelAlias),
		PromptOverride: fmt.Sprintf("[人工中途纠偏] %s", instruction),
	}
	if targetPN != nil {
		retryIn.PlanNodeKey = targetPN.NodeKey
	}

	stageIn, err := e.prepareRetryStageStepLocked(ctx, retryIn)
	if err != nil {
		return SteerRunResult{}, RunStageInput{}, err
	}
	stageIn.TriggeredBy = "human_steer"

	e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
		"event":       "human_steer_submitted",
		"stageKey":    domain.StageImplement,
		"planNodeKey": stageIn.PlanNodeKey,
		"stepKey":     stageIn.TargetStepKey,
		"instruction": instruction,
		"wasRunning":  wasRunning,
		"message":     fmt.Sprintf("已发出中途纠偏：%s", instruction),
	})

	return SteerRunResult{
		Run:        run,
		WasRunning: wasRunning,
		TargetNode: stageIn.PlanNodeKey,
		TargetStep: stageIn.TargetStepKey,
	}, stageIn, nil
}

func (e *Engine) refreshHandbackReceipt(ctx context.Context, run domain.Run) (domain.NodeAttempt, error) {
	attempt, err := e.refreshDeliveryReceiptLocked(ctx, run.ID)
	if err == nil {
		return attempt, nil
	}
	writeCtx, cancel := boundedWriteCtx(ctx)
	defer cancel()
	act, ok := e.latestStageActivation(writeCtx, run.ID, domain.StageImplement)
	if !ok {
		return attempt, errors.Join(err, repo.ErrNotFound)
	}
	now := time.Now().UTC()
	run.Status, run.UpdatedAt = domain.RunStatusFailed, now
	act.Status, act.UpdatedAt = domain.NodeStatusBlocked, now
	return attempt, errors.Join(err, e.persistStageState(writeCtx, act, run, domain.TaskStatusWaitingHuman))
}
