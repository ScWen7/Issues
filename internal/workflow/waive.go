package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

var (
	// ErrWaiveInvalid indicates malformed or unsupported review waiver arguments (HTTP 400).
	ErrWaiveInvalid = errors.New("waive invalid")
	// ErrWaiveConflict indicates stale snapshot, missing/failed prerequisite check, or superseded attempt (HTTP 409).
	ErrWaiveConflict = errors.New("waive conflict")
)

// WaiveStageStepInput describes an auditable human waiver/arbitration request for a blocked or waiting_human review step.
type WaiveStageStepInput struct {
	RunID             string               `json:"runId"`
	StageKey          domain.StageKey      `json:"stageKey"`
	PlanNodeKey       string               `json:"planNodeKey,omitempty"`
	StepKey           string               `json:"stepKey"`
	ExpectedAttemptID string               `json:"expectedAttemptId"`
	DecisionMode      string               `json:"decisionMode,omitempty"` // accept_non_blocking | waive
	Reason            string               `json:"reason"`
	WaivedBy          string               `json:"waivedBy,omitempty"`
	Async             bool                 `json:"async,omitempty"`
	WorkspaceMode     domain.WorkspaceMode `json:"workspaceMode,omitempty"`
	DisableWorktree   bool                 `json:"disableWorktree,omitempty"`
}

// WaiveStageStepResult summarizes the persisted human waiver attempt and whether execution continued.
type WaiveStageStepResult struct {
	Attempt       domain.NodeAttempt `json:"attempt"`
	AlreadyWaived bool               `json:"alreadyWaived,omitempty"`
	Continued     bool               `json:"continued"`
}

type waivePrepResult struct {
	res         WaiveStageStepResult
	stageIn     RunStageInput
	needsResume bool
}

// WaiveStageStep records an auditable human waiver for a blocked review attempt under the Run lock
// and synchronously continues execution of the same implement StageActivation.
func (e *Engine) WaiveStageStep(ctx context.Context, in WaiveStageStepInput) (WaiveStageStepResult, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return WaiveStageStepResult{}, err
	}
	defer e.releaseRunLock(in.RunID)

	prep, err := e.prepareWaiveStageStepLocked(ctx, in)
	if err != nil {
		return WaiveStageStepResult{}, err
	}
	if !prep.needsResume {
		return prep.res, nil
	}
	if _, execErr := e.runStageLocked(ctx, prep.stageIn); execErr != nil {
		return prep.res, execErr
	}
	prep.res.Continued = true
	return prep.res, nil
}

// StartWaiveStageStepAsync validates and persists the human waiver under the Run lock, then continues
// the implement StageActivation asynchronously in a background goroutine.
func (e *Engine) StartWaiveStageStepAsync(ctx context.Context, in WaiveStageStepInput) (WaiveStageStepResult, error) {
	if err := e.acquireRunLock(in.RunID, &ctx); err != nil {
		return WaiveStageStepResult{}, err
	}
	prep, err := e.prepareWaiveStageStepLocked(ctx, in)
	if err != nil {
		e.releaseRunLock(in.RunID)
		return WaiveStageStepResult{}, err
	}
	if !prep.needsResume {
		e.releaseRunLock(in.RunID)
		return prep.res, nil
	}

	prep.res.Continued = true
	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(in.RunID, cancel)
	go func() {
		defer e.releaseRunLock(in.RunID)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in StartWaiveStageStepAsync", "runId", in.RunID, "stage", in.StageKey, "step", in.StepKey, "panic", r)
			}
		}()
		defer cancel(nil)
		if _, execErr := e.runStageLocked(bgCtx, prep.stageIn); execErr != nil {
			slog.Warn("async review waive continuation finished with error", "runId", in.RunID, "stage", in.StageKey, "step", in.StepKey, "err", execErr)
		}
	}()
	return prep.res, nil
}

func (e *Engine) prepareWaiveStageStepLocked(ctx context.Context, in WaiveStageStepInput) (waivePrepResult, error) {
	if in.StageKey != domain.StageImplement {
		return waivePrepResult{}, fmt.Errorf("%w: 仅支持对开发实现阶段的工作包审查步骤执行人工放行", ErrWaiveInvalid)
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return waivePrepResult{}, fmt.Errorf("%w: 人工放行必须填写明确理由", ErrWaiveInvalid)
	}
	expectedAttemptID := strings.TrimSpace(in.ExpectedAttemptID)
	if expectedAttemptID == "" {
		return waivePrepResult{}, fmt.Errorf("%w: 必须指定 expectedAttemptId 以确认放行的审查版本", ErrWaiveInvalid)
	}
	stepKey := strings.TrimSpace(in.StepKey)
	if stepKey == "" {
		return waivePrepResult{}, fmt.Errorf("%w: stepKey 不能为空", ErrWaiveInvalid)
	}
	decisionMode := strings.ToLower(strings.TrimSpace(in.DecisionMode))
	if decisionMode == "" {
		decisionMode = "waive"
	}
	if decisionMode != "waive" && decisionMode != "accept_non_blocking" {
		return waivePrepResult{}, fmt.Errorf("%w: 不支持的裁决模式 %q", ErrWaiveInvalid, in.DecisionMode)
	}

	run, err := e.store.GetRun(ctx, in.RunID)
	if err != nil {
		return waivePrepResult{}, err
	}
	if run.IsHumanTakeoverActive() {
		return waivePrepResult{}, fmt.Errorf("%w: %v", ErrWaiveConflict, ErrHumanTakeoverActive)
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return waivePrepResult{}, err
	}
	if task.Status == domain.TaskStatusAccepted {
		return waivePrepResult{}, fmt.Errorf("%w: 任务已验收通过，不能再修改审查状态", ErrWaiveConflict)
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return waivePrepResult{}, err
	}
	proj, err = e.boundRunnerProject(run, proj)
	if err != nil {
		return waivePrepResult{}, fmt.Errorf("%w: %w", ErrWaiveConflict, err)
	}
	if err := e.enforceStagePreconditionsLocked(ctx, run, task, domain.StageImplement); err != nil {
		return waivePrepResult{}, err
	}

	act, ok := e.latestStageActivation(ctx, run.ID, domain.StageImplement)
	if !ok {
		return waivePrepResult{}, fmt.Errorf("%w: 开发实现阶段尚未启动", ErrWaiveConflict)
	}

	targetPN, allPNs, sop, err := e.resolveStageStepRetryTargetLocked(ctx, run, act, in.StageKey, in.PlanNodeKey)
	if err != nil {
		return waivePrepResult{}, err
	}
	if targetPN != nil && targetPN.NodeKey == domain.SOPKeyFinalGate {
		return waivePrepResult{}, fmt.Errorf("%w: 暂不支持人工放行项目最终门禁，请按门禁要求修复或重新验证", ErrWaiveInvalid)
	}

	stepIdx := -1
	var step domain.StepSpec
	for i, st := range sop.Steps {
		if st.Key == stepKey {
			stepIdx = i
			step = st
			break
		}
	}
	if stepIdx < 0 || step.Kind != domain.StepKindReview {
		return waivePrepResult{}, fmt.Errorf("%w: 步骤 %q 不是可放行的审查步骤", ErrWaiveInvalid, stepKey)
	}

	planNodeID := ""
	planNodeKey := ""
	planNodeTitle := ""
	if targetPN != nil {
		planNodeID = targetPN.ID
		planNodeKey = targetPN.NodeKey
		planNodeTitle = targetPN.Spec.Title
	}

	allAttempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		return waivePrepResult{}, err
	}

	latest, hasLatest := latestAttemptForStep(allAttempts, act.ID, planNodeID, step.Key)
	if !hasLatest {
		return waivePrepResult{}, fmt.Errorf("%w: 当前审查步骤尚无执行记录", ErrWaiveConflict)
	}

	// Idempotent handling if this exact expectedAttemptId was already waived.
	if !latest.Stale && latest.Status == domain.NodeStatusSucceeded && latest.GateVerdict == "waived" {
		if waivedRec, ok := parseWaivedReviewRecord(latest, planNodeKey, planNodeTitle, step.Name); ok && waivedRec.WaivedAttemptID == expectedAttemptID {
			needsResume := targetPN == nil && act.Status != domain.NodeStatusSucceeded
			if targetPN != nil && targetPN.Status != domain.PlanNodeStatusSucceeded {
				staleReason := fmt.Sprintf("工作包 %s 审查已人工放行，恢复执行下游", targetPN.NodeKey)
				if err := e.resetPlanNodeAndDownstreamForStepRetryLocked(ctx, run, act, targetPN, allPNs, staleReason); err != nil {
					return waivePrepResult{}, err
				}
				needsResume = true
			}
			return waivePrepResult{
				res: WaiveStageStepResult{
					Attempt:       latest,
					AlreadyWaived: true,
				},
				stageIn: RunStageInput{
					RunID:           run.ID,
					StageKey:        domain.StageImplement,
					ActivationID:    act.ID,
					TriggeredBy:     "review_waived",
					DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
					Action:          StageActionStart,
				},
				needsResume: needsResume,
			}, nil
		}
	}

	if latest.ID != expectedAttemptID {
		return waivePrepResult{}, fmt.Errorf("%w: 当前审查记录已变更，请刷新后确认最新审查意见再放行", ErrWaiveConflict)
	}
	if latest.Stale {
		return waivePrepResult{}, fmt.Errorf("%w: 当前审查记录已过期，不能直接裁决放行", ErrWaiveConflict)
	}
	allowArbitration := (latest.Status == domain.NodeStatusFailed && latest.GateVerdict == "rework") ||
		(latest.Status == domain.NodeStatusWaitingHuman && (latest.GateVerdict == "rework" || latest.GateVerdict == "need_human"))
	if !allowArbitration {
		return waivePrepResult{}, fmt.Errorf("%w: 仅当审查步骤处于返工阻塞（rework）或待人工仲裁（need_human / 熔断）时才允许人工裁决（当前 status=%s verdict=%s）", ErrWaiveConflict, latest.Status, latest.GateVerdict)
	}
	if latest.AgreementVersion != task.AgreementVersion {
		return waivePrepResult{}, fmt.Errorf("%w: 当前审查记录基于旧口径 v%d（当前 v%d），请按最新口径重新审查", ErrWaiveConflict, latest.AgreementVersion, task.AgreementVersion)
	}

	var orig struct {
		VerifiableVersion  string                        `json:"verifiable_version"`
		ExperienceEntry    string                        `json:"experience_entry"`
		EscalationReason   string                        `json:"escalation_reason"`
		ReviewSummary      string                        `json:"review_summary"`
		ACCoverage         []domain.ACVerificationItem   `json:"ac_coverage"`
		SecurityChecks     []domain.SecurityRedlineCheck `json:"security_checks"`
		FoundButUntouched  []string                      `json:"found_but_untouched"`
		ManualConfirmItems []string                      `json:"manual_confirm_items"`
	}
	_ = json.Unmarshal([]byte(latest.GatePayloadJSON), &orig)

	blockingIssues := reviewBlockingIssuesRaw(latest.GatePayloadJSON)
	escalationReason := strings.TrimSpace(orig.EscalationReason)
	if len(blockingIssues) == 0 && latest.GateVerdict != "need_human" {
		if summary := strings.TrimSpace(orig.ReviewSummary); summary != "" {
			blockingIssues = []string{summary}
		}
	}
	if len(blockingIssues) == 0 && latest.GateVerdict == "need_human" {
		if escalationReason == "" && strings.TrimSpace(orig.ReviewSummary) == "" {
			return waivePrepResult{}, fmt.Errorf("%w: 目标审查记录缺少可展示的争议或阻塞说明，请刷新后重试", ErrWaiveConflict)
		}
	} else if len(blockingIssues) == 0 {
		return waivePrepResult{}, fmt.Errorf("%w: 目标审查记录缺少可展示的阻塞意见，请刷新后重试", ErrWaiveConflict)
	}

	// Verify live workspace snapshot matches the waived review snapshot.
	workDir := run.WorkspacePath
	repoKey := ""
	if targetPN != nil {
		repoKey = effectivePlanNodeRepoKey(proj, act, targetPN.Spec)
		wDir, _, wErr := e.resolvePlanNodeWorkspaceLocked(ctx, proj, &run, repoKey, resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false))
		if wErr != nil {
			return waivePrepResult{}, fmt.Errorf("%w: 无法定位工作包工作区: %v", ErrWaiveConflict, wErr)
		}
		workDir = wDir
	}
	curSnap, snapErr := e.workspace(run).Snapshot(ctx, workDir)
	if snapErr != nil {
		return waivePrepResult{}, fmt.Errorf("%w: 获取工作区快照失败: %v", ErrWaiveConflict, snapErr)
	}
	if curSnap.IsGitRepo || hasWorkspaceAnchor(run, repoKey, sop.TargetRepo) || latest.HeadCommit != "" {
		if curSnap.Token == "" || strings.TrimSpace(latest.HeadCommit) == "" || !sameWorkspaceContent(ctx, run, workDir, curSnap.Token, latest.HeadCommit) {
			return waivePrepResult{}, fmt.Errorf("%w: 工作区代码相对被放行的审查快照已发生变化，请重新检查并审查", ErrWaiveConflict)
		}
	}

	// Verify every preceding deterministic check step in this work package is fresh, passed, and bound to the same code snapshot.
	var checkAttemptIDs []string
	for _, prevStep := range sop.Steps[:stepIdx] {
		if prevStep.Kind != domain.StepKindCheck {
			continue
		}
		chkAtt, ok := latestAttemptForStep(allAttempts, act.ID, planNodeID, prevStep.Key)
		if !ok || chkAtt.Stale || chkAtt.Status != domain.NodeStatusSucceeded || chkAtt.AgreementVersion != task.AgreementVersion {
			return waivePrepResult{}, fmt.Errorf("%w: 前置检查步骤「%s」尚未通过或已过期，不能人工放行审查", ErrWaiveConflict, prevStep.Name)
		}
		var art struct {
			CheckerReport *domain.CheckerReport `json:"checkerReport"`
		}
		if json.Unmarshal([]byte(chkAtt.ArtifactsJSON), &art) != nil || art.CheckerReport == nil || !art.CheckerReport.Passed {
			return waivePrepResult{}, fmt.Errorf("%w: 前置检查步骤「%s」缺少有效的通过报告，不能人工放行审查", ErrWaiveConflict, prevStep.Name)
		}
		if len(prevStep.Commands) > 0 {
			if len(art.CheckerReport.CommandResults) < len(prevStep.Commands) {
				return waivePrepResult{}, fmt.Errorf("%w: 前置检查步骤「%s」命令结果不完整，不能人工放行审查", ErrWaiveConflict, prevStep.Name)
			}
			for _, cr := range art.CheckerReport.CommandResults {
				if !cr.Passed {
					return waivePrepResult{}, fmt.Errorf("%w: 前置检查步骤「%s」存在失败命令，不能人工放行审查", ErrWaiveConflict, prevStep.Name)
				}
			}
		}
		for _, check := range art.CheckerReport.CommitChecks {
			if !check.Matches(curSnap.Token) {
				return waivePrepResult{}, fmt.Errorf("%w: %s", ErrWaiveConflict, check.DriftReason())
			}
		}
		if curSnap.IsGitRepo && !sameWorkspaceContent(ctx, run, workDir, chkAtt.HeadCommit, curSnap.Token) {
			return waivePrepResult{}, fmt.Errorf("%w: 前置检查步骤「%s」的代码快照与当前工作区不一致，请重新检查", ErrWaiveConflict, prevStep.Name)
		}
		checkAttemptIDs = append(checkAttemptIDs, chkAtt.ID)
	}

	waivedBy := strings.TrimSpace(in.WaivedBy)
	if waivedBy == "" {
		waivedBy = "local-operator"
	}
	now := time.Now().UTC()
	if !now.After(latest.StartedAt) {
		now = latest.StartedAt.Add(time.Microsecond)
	}

	stepLabel := strings.TrimSpace(step.Name)
	if stepLabel == "" {
		stepLabel = step.Key
	}
	issueCount := len(blockingIssues)
	waivedSummary := fmt.Sprintf("人工带理由放行「%s」（遗留 %d 项）：%s", stepLabel, issueCount, reason)
	breakpointSummary := fmt.Sprintf("人工带理由放行审查「%s」（遗留 %d 项）", stepLabel, issueCount)
	if decisionMode == "accept_non_blocking" {
		if issueCount > 0 {
			waivedSummary = fmt.Sprintf("人工裁定「%s」争议项为非阻断并转验收核对（%d 项）：%s", stepLabel, issueCount, reason)
			breakpointSummary = fmt.Sprintf("人工裁定审查「%s」为非阻断项（%d 项）", stepLabel, issueCount)
		} else {
			waivedSummary = fmt.Sprintf("人工裁定「%s」上报争议并继续流程：%s", stepLabel, reason)
			breakpointSummary = fmt.Sprintf("人工裁定审查「%s」上报争议并继续", stepLabel)
		}
	}

	payloadMap := map[string]any{
		"verdict":                "waived",
		"decision_mode":          decisionMode,
		"review_summary":         waivedSummary,
		"plan_node_key":          planNodeKey,
		"plan_node_title":        planNodeTitle,
		"step_key":               step.Key,
		"step_name":              stepLabel,
		"waived_attempt_id":      latest.ID,
		"waived_attempt_number":  latest.AttemptNumber,
		"waiver_reason":          reason,
		"waived_by":              waivedBy,
		"waived_at":              now.Format(time.RFC3339Nano),
		"waived_blocking_issues": blockingIssues,
		"check_attempt_ids":      checkAttemptIDs,
		"verifiable_version":     orig.VerifiableVersion,
		"experience_entry":       orig.ExperienceEntry,
		"ac_coverage":            orig.ACCoverage,
		"security_checks":        orig.SecurityChecks,
		"found_but_untouched":    orig.FoundButUntouched,
		"manual_confirm_items":   orig.ManualConfirmItems,
	}
	if escalationReason != "" {
		payloadMap["escalation_reason"] = escalationReason
	}
	payloadBytes, err := json.Marshal(payloadMap)
	if err != nil {
		return waivePrepResult{}, err
	}

	waivedAttempt := domain.NodeAttempt{
		ID:               uuid.NewString(),
		ActivationID:     act.ID,
		RunID:            run.ID,
		TaskID:           task.ID,
		NodeKey:          step.Key,
		StageKey:         domain.StageImplement,
		PlanNodeID:       planNodeID,
		StepKey:          step.Key,
		StepKind:         domain.StepKindReview,
		AttemptNumber:    latest.AttemptNumber + 1,
		AgreementVersion: task.AgreementVersion,
		HeadCommit:       latest.HeadCommit,
		ModelAlias:       "human-waiver",
		ResolvedProvider: "human-waiver",
		ResolvedModel:    "operator",
		Status:           domain.NodeStatusSucceeded,
		GateTool:         step.GateTool,
		GateVerdict:      "waived",
		GatePayloadJSON:  string(payloadBytes),
		StartedAt:        now,
		FinishedAt:       &now,
	}
	if err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		fresh, err := tx.GetTask(ctx, task.ID)
		if err != nil {
			return err
		}
		if fresh.AgreementVersion != task.AgreementVersion {
			return ErrWaiveConflict
		}
		if err := tx.CreateNodeAttempt(ctx, waivedAttempt); err != nil {
			return err
		}

		nodeTarget := step.Key
		if planNodeKey != "" {
			nodeTarget = planNodeKey + ":" + step.Key
		}
		detailIssues := strings.Join(blockingIssues, "\n- ")
		if detailIssues == "" && escalationReason != "" {
			detailIssues = escalationReason
		}
		if err := tx.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    task.ID,
			RunID:     run.ID,
			NodeKey:   nodeTarget,
			Kind:      domain.BreakpointReviewWaived,
			Summary:   breakpointSummary,
			Detail:    fmt.Sprintf("裁决模式：%s\n说明理由：%s\n原审查尝试：#%d (%s)\n争议/阻塞项：\n- %s", decisionMode, reason, latest.AttemptNumber, latest.ID, detailIssues),
			CreatedAt: now,
		}); err != nil {
			return err
		}

		staleReason := fmt.Sprintf("工作包 %s 审查已人工放行，重置下游证据", planNodeKey)
		if targetPN != nil {
			if err := resetPlanNodeForStepRetry(ctx, tx, run, act, targetPN, allPNs, staleReason); err != nil {
				return err
			}
		} else {
			return markRunReceiptsStale(ctx, tx, run.ID, run.TaskID, "审查步骤已人工放行，旧回执已标为 stale")
		}
		return nil
	}); err != nil {
		return waivePrepResult{}, err
	}
	e.emitRunSystemEvent(ctx, run.ID, waivedAttempt.ID, map[string]any{
		"event":        "review_waived",
		"stageKey":     domain.StageImplement,
		"planNode":     planNodeKey,
		"stepKey":      step.Key,
		"attemptId":    waivedAttempt.ID,
		"decisionMode": decisionMode,
		"reason":       reason,
		"message":      waivedSummary,
	})

	e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")

	return waivePrepResult{
		res: WaiveStageStepResult{
			Attempt: waivedAttempt,
		},
		stageIn: RunStageInput{
			RunID:           run.ID,
			StageKey:        domain.StageImplement,
			ActivationID:    act.ID,
			TriggeredBy:     "review_waived",
			DisableWorktree: resolveDisableWorktree(run, in.WorkspaceMode, in.DisableWorktree, false),
			Action:          StageActionStart,
		},
		needsResume: true,
	}, nil
}

func latestAttemptForStep(all []domain.NodeAttempt, activationID, planNodeID, stepKey string) (domain.NodeAttempt, bool) {
	var best domain.NodeAttempt
	found := false
	for _, a := range all {
		if a.ActivationID != activationID || a.PlanNodeID != planNodeID || a.EffectiveStepKey() != stepKey {
			continue
		}
		if !found || a.AttemptNumber > best.AttemptNumber || (a.AttemptNumber == best.AttemptNumber && !a.StartedAt.Before(best.StartedAt)) {
			best = a
			found = true
		}
	}
	return best, found
}

func parseWaivedReviewRecord(att domain.NodeAttempt, fallbackPlanNodeKey, fallbackPlanNodeTitle, fallbackStepName string) (domain.WaivedReviewRecord, bool) {
	if att.GateVerdict != "waived" || strings.TrimSpace(att.GatePayloadJSON) == "" {
		return domain.WaivedReviewRecord{}, false
	}
	var p struct {
		PlanNodeKey          string   `json:"plan_node_key"`
		PlanNodeTitle        string   `json:"plan_node_title"`
		StepKey              string   `json:"step_key"`
		StepName             string   `json:"step_name"`
		DecisionMode         string   `json:"decision_mode"`
		WaivedAttemptID      string   `json:"waived_attempt_id"`
		WaivedAttemptNumber  int      `json:"waived_attempt_number"`
		WaiverReason         string   `json:"waiver_reason"`
		WaivedBy             string   `json:"waived_by"`
		WaivedAt             string   `json:"waived_at"`
		WaivedBlockingIssues []string `json:"waived_blocking_issues"`
		EscalationReason     string   `json:"escalation_reason"`
	}
	if json.Unmarshal([]byte(att.GatePayloadJSON), &p) != nil {
		return domain.WaivedReviewRecord{}, false
	}
	if strings.TrimSpace(p.WaiverReason) == "" {
		return domain.WaivedReviewRecord{}, false
	}
	decisionMode := strings.ToLower(strings.TrimSpace(p.DecisionMode))
	if decisionMode == "" {
		decisionMode = "waive"
	}
	blocking := p.WaivedBlockingIssues
	if len(blocking) == 0 && strings.TrimSpace(p.EscalationReason) != "" {
		blocking = []string{strings.TrimSpace(p.EscalationReason)}
	}
	rec := domain.WaivedReviewRecord{
		PlanNodeKey:         strings.TrimSpace(p.PlanNodeKey),
		PlanNodeTitle:       strings.TrimSpace(p.PlanNodeTitle),
		StepKey:             strings.TrimSpace(p.StepKey),
		StepName:            strings.TrimSpace(p.StepName),
		WaivedAttemptID:     strings.TrimSpace(p.WaivedAttemptID),
		WaivedAttemptNumber: p.WaivedAttemptNumber,
		DecisionMode:        decisionMode,
		Reason:              strings.TrimSpace(p.WaiverReason),
		WaivedBy:            strings.TrimSpace(p.WaivedBy),
		BlockingIssues:      blocking,
		HeadCommit:          att.HeadCommit,
		AgreementVersion:    att.AgreementVersion,
	}
	if rec.PlanNodeKey == "" {
		rec.PlanNodeKey = fallbackPlanNodeKey
	}
	if rec.PlanNodeTitle == "" {
		rec.PlanNodeTitle = fallbackPlanNodeTitle
	}
	if rec.StepKey == "" {
		rec.StepKey = att.EffectiveStepKey()
	}
	if rec.StepName == "" {
		rec.StepName = fallbackStepName
	}
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(p.WaivedAt)); err == nil {
		rec.WaivedAt = t
	} else if t, err := time.Parse(time.RFC3339, strings.TrimSpace(p.WaivedAt)); err == nil {
		rec.WaivedAt = t
	} else {
		rec.WaivedAt = att.StartedAt
	}
	return rec, true
}
