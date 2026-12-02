package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// DefaultSOPExecutor implements StageExecutor for Layer-2 sequential StageSOP execution.
// It ONLY persists StepAttempts (node_attempts), AttemptEvents, ContextReceipts, and checker BreakpointEvents;
// all Run / Task / StageActivation / HumanGate / DeliveryReceipt state transitions stay in Layer-1.
type DefaultSOPExecutor struct {
	engine *Engine
}

var _ StageExecutor = (*DefaultSOPExecutor)(nil)

// ExecuteStage runs steps of inv.SOP sequentially according to inv.Action without mutating L1 state.
func (s *DefaultSOPExecutor) ExecuteStage(ctx context.Context, inv StageInvocation) (StageResult, error) {
	e := s.engine
	if len(inv.SOP.Steps) == 0 {
		return StageResult{}, fmt.Errorf("阶段 %s 的 SOP 没有可执行步骤", inv.StageKey)
	}

	targetIdx := 0
	if inv.TargetStepKey != "" {
		found := -1
		for i, st := range inv.SOP.Steps {
			if st.Key == inv.TargetStepKey {
				found = i
				break
			}
		}
		if found < 0 {
			return StageResult{}, fmt.Errorf("步骤 %q 不属于阶段 %s 的 SOP (%s)", inv.TargetStepKey, inv.StageKey, inv.SOP.Name)
		}
		targetIdx = found
	} else if inv.Action == StageActionResumeReply {
		if pk := inv.SOP.PrimaryAgentStepKey(); pk != "" {
			for i, st := range inv.SOP.Steps {
				if st.Key == pk {
					targetIdx = i
					break
				}
			}
		}
	}

	// Mark downstream steps stale whenever re-running a step inside the same StageActivation (scoped by PlanNodeID).
	if inv.Action == StageActionResumeReply || inv.Action == StageActionRetryStep || inv.Action == StageActionReplayFromStep {
		downstream := inv.SOP.DownstreamStepKeys(inv.SOP.Steps[targetIdx].Key)
		if len(downstream) > 0 {
			reason := fmt.Sprintf("前置步骤 %s 已重新执行，后续步骤证据已标为 stale", inv.SOP.Steps[targetIdx].Key)
			if inv.Action == StageActionResumeReply {
				reason = fmt.Sprintf("阶段 %s 草案已按人工反馈修订，后续步骤证据已标为 stale", inv.StageKey)
			}
			if inv.PlanNodeID != "" {
				downstreamSet := make(map[string]bool, len(downstream))
				for _, dk := range downstream {
					downstreamSet[dk] = true
				}
				if existingAtts, listErr := e.store.ListNodeAttempts(ctx, inv.Run.ID); listErr == nil {
					for i := range existingAtts {
						a := existingAtts[i]
						if a.ActivationID == inv.Activation.ID && a.PlanNodeID == inv.PlanNodeID && (!a.Stale || a.StaleReason != reason) && downstreamSet[a.EffectiveStepKey()] {
							a.Stale = true
							a.StaleReason = reason
							_ = e.store.UpdateNodeAttempt(ctx, a)
						}
					}
				}
			} else {
				_ = e.store.MarkAttemptsStaleByActivation(ctx, inv.Activation.ID, downstream, reason)
			}
		}
	}

	endIdx := len(inv.SOP.Steps) - 1
	if inv.Action == StageActionRetryStep {
		endIdx = targetIdx
	}

	allAttempts, err := e.store.ListNodeAttempts(ctx, inv.Run.ID)
	if err != nil {
		return StageResult{}, err
	}

	nextAttemptNumForStep := func(stepKey string) int {
		n := 1
		for _, a := range allAttempts {
			if a.ActivationID == inv.Activation.ID && a.PlanNodeID == inv.PlanNodeID && a.EffectiveStepKey() == stepKey && a.AttemptNumber >= n {
				n = a.AttemptNumber + 1
			}
		}
		return n
	}

	latestFreshForStep := func(stepKey string) *domain.NodeAttempt {
		for i := len(allAttempts) - 1; i >= 0; i-- {
			a := allAttempts[i]
			if a.ActivationID == inv.Activation.ID && a.PlanNodeID == inv.PlanNodeID && !a.Stale && a.EffectiveStepKey() == stepKey {
				return &allAttempts[i]
			}
		}
		return nil
	}

	latestHeadCommit := inv.Run.CurrentHeadCommit
	var (
		accumulatedReport *domain.CheckerReport
		latestDiffText    string
		latestChanged     []string
		draftPayload      json.RawMessage
		draftAttempt      *domain.NodeAttempt
		lastAttempt       domain.NodeAttempt
	)

	// Hydrate upstream evidence already completed in this same StageActivation (e.g. when retrying from check step #2).
	for i := 0; i < targetIdx; i++ {
		st := inv.SOP.Steps[i]
		prev := latestFreshForStep(st.Key)
		if prev == nil || prev.Status == domain.NodeStatusFailed {
			continue
		}
		if prev.HeadCommit != "" {
			latestHeadCommit = prev.HeadCommit
		}
		if st.Kind == domain.StepKindAgent && len(prev.GatePayloadJSON) > 0 {
			draftPayload = json.RawMessage(prev.GatePayloadJSON)
			cp := *prev
			draftAttempt = &cp
		}
		if st.Kind == domain.StepKindCheck && prev.ArtifactsJSON != "" {
			var parsed struct {
				CheckerReport *domain.CheckerReport `json:"checkerReport"`
				DiffPreview   string                `json:"diffPreview"`
			}
			if json.Unmarshal([]byte(prev.ArtifactsJSON), &parsed) == nil && parsed.CheckerReport != nil {
				accumulatedReport = mergeCheckerReports(accumulatedReport, *parsed.CheckerReport)
				if parsed.DiffPreview != "" {
					latestDiffText = parsed.DiffPreview
				}
				if len(parsed.CheckerReport.ChangedFiles) > 0 {
					latestChanged = parsed.CheckerReport.ChangedFiles
				}
			}
		}
	}

	overrideTargetIdx := targetIdx
	for i := targetIdx; i <= endIdx; i++ {
		step := inv.SOP.Steps[i]
		if inv.Action == StageActionStart {
			if inv.StageKey == domain.StageImplement {
				if existing := latestFreshForStep(step.Key); existing != nil && existing.Status == domain.NodeStatusWaitingHuman {
					return StageResult{
						Outcome:             StageOutcomeNeedsHuman,
						GatePayloadJSON:     json.RawMessage(existing.GatePayloadJSON),
						FinalAttempt:        *existing,
						FailedStepKey:       step.Key,
						LatestCheckerReport: accumulatedReport,
						HeadCommit:          latestHeadCommit,
						ChangedPaths:        latestChanged,
						DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
						ErrorMessage:        existing.ErrorMessage,
					}, nil
				}
			}
			if existing := latestFreshForStep(step.Key); existing != nil && existing.Status == domain.NodeStatusSucceeded {
				if existing.GateVerdict == "waived" && inv.StageKey == domain.StageImplement && inv.WorkspaceMode == WorkspaceModeWritable {
					drifted := existing.AgreementVersion != inv.Task.AgreementVersion
					if !drifted {
						curSnap, snapErr := e.workspace(inv.Run).Snapshot(ctx, inv.WorkDir())
						if snapErr != nil && inv.Run.RunnerID != "" {
							return StageResult{}, snapErr
						}
						if snapErr == nil && curSnap.IsGitRepo {
							if curSnap.Token == "" || strings.TrimSpace(existing.HeadCommit) == "" || !sameWorkspaceContent(ctx, inv.Run, inv.WorkDir(), curSnap.Token, existing.HeadCommit) {
								drifted = true
							}
						}
					}
					if drifted {
						existing.Stale = true
						existing.StaleReason = "代码快照或口径相对人工放行记录已发生变化，放行证据已失效"
						_ = e.store.UpdateNodeAttempt(ctx, *existing)
						existing = nil
					}
				}
			}
			if existing := latestFreshForStep(step.Key); existing != nil && existing.Status == domain.NodeStatusSucceeded {
				lastAttempt = *existing
				if existing.HeadCommit != "" {
					latestHeadCommit = existing.HeadCommit
				}
				if step.Kind == domain.StepKindAgent && len(existing.GatePayloadJSON) > 0 {
					draftPayload = json.RawMessage(existing.GatePayloadJSON)
					cp := *existing
					draftAttempt = &cp
				}
				if step.Kind == domain.StepKindCheck && existing.ArtifactsJSON != "" {
					var parsed struct {
						CheckerReport *domain.CheckerReport `json:"checkerReport"`
						DiffPreview   string                `json:"diffPreview"`
					}
					if json.Unmarshal([]byte(existing.ArtifactsJSON), &parsed) == nil && parsed.CheckerReport != nil {
						accumulatedReport = mergeCheckerReports(accumulatedReport, *parsed.CheckerReport)
						if parsed.DiffPreview != "" {
							latestDiffText = parsed.DiffPreview
						}
						if len(parsed.CheckerReport.ChangedFiles) > 0 {
							latestChanged = parsed.CheckerReport.ChangedFiles
						}
					}
				}
				continue
			}
		}

		applyOverrides := i == overrideTargetIdx
		if !applyOverrides && inv.Action == StageActionStart && i == targetIdx {
			applyOverrides = true
		}

		switch step.Kind {
		case domain.StepKindCheck:
			att, rep, diffText, err := s.executeCheckStep(ctx, inv, step, nextAttemptNumForStep(step.Key), latestHeadCommit)
			if err != nil {
				return StageResult{
					Outcome:       StageOutcomeBlocked,
					FinalAttempt:  att,
					FailedStepKey: step.Key,
					HeadCommit:    latestHeadCommit,
					ErrorMessage:  err.Error(),
				}, err
			}
			allAttempts = append(allAttempts, att)
			lastAttempt = att
			if att.HeadCommit != "" {
				latestHeadCommit = att.HeadCommit
			}
			if diffText != "" {
				latestDiffText = diffText
			}
			if len(rep.ChangedFiles) > 0 {
				latestChanged = rep.ChangedFiles
			}
			accumulatedReport = mergeCheckerReports(accumulatedReport, rep)
			if !rep.Passed {
				return StageResult{
					Outcome:             StageOutcomeBlocked,
					FinalAttempt:        att,
					FailedStepKey:       step.Key,
					LatestCheckerReport: accumulatedReport,
					HeadCommit:          latestHeadCommit,
					ChangedPaths:        latestChanged,
					DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
					ErrorMessage:        att.ErrorMessage,
				}, nil
			}

		case domain.StepKindReview:
			var planSummary string
			if inv.StageKey == domain.StageImplement {
				planSummary = inv.ApprovedPlanMD
				if inv.WorkspaceMode == WorkspaceModeWritable && accumulatedReport == nil {
					if rep, dText, snapTok, ok := s.collectReviewWorkspaceDiff(ctx, inv); ok {
						accumulatedReport = mergeCheckerReports(accumulatedReport, rep)
						latestDiffText = dText
						latestChanged = rep.ChangedFiles
						if snapTok != "" {
							latestHeadCommit = snapTok
						}
					}
				}
			} else if len(draftPayload) > 0 {
				planSummary = extractDraftMarkdownForReview(draftPayload)
			}

			var stepAlias, stepPrompt string
			var stepOverride *domain.ModelSpec
			if applyOverrides {
				stepAlias = inv.ModelAlias
				stepOverride = inv.ModelOverride
				stepPrompt = inv.PromptOverride
			}

			priorNum, priorIssues, priorHead := collectPriorReviewBlockingIssues(allAttempts, inv.Activation.ID, inv.PlanNodeID, step.Key, inv.Task.AgreementVersion)
			if inv.StageKey == domain.StageImplement && inv.WorkspaceMode == WorkspaceModeWritable && latestHeadCommit == "" {
				if curSnap, snapErr := e.workspace(inv.Run).Snapshot(ctx, inv.WorkDir()); snapErr == nil && curSnap.IsGitRepo && curSnap.Token != "" {
					latestHeadCommit = curSnap.Token
				}
			}
			reviewDiffMode, reviewDeltaPaths, promptReviewDiff := resolveReviewDiffView(e.workspace(inv.Run), ctx, inv, priorIssues, priorHead, latestHeadCommit, latestDiffText)
			reviewRound := countPriorValidReviewsForStep(allAttempts, inv.Activation.ID, inv.PlanNodeID, step.Key, inv.Task.AgreementVersion) + 1
			if len(priorIssues) > 0 && reviewRound < 2 {
				reviewRound = 2
			}
			att, resPayload, execErr := s.executeAgentOrReviewStep(ctx, inv, step, allAttempts, stepExecOpts{
				PriorReviewAttemptNum: priorNum,
				PriorReviewIssues:     priorIssues,
				PriorReviewHeadCommit: priorHead,
				ReviewRound:           reviewRound,
				AttemptNum:            nextAttemptNumForStep(step.Key),
				HeadCommit:            latestHeadCommit,
				ModelAlias:            stepAlias,
				ModelOverride:         stepOverride,
				Prompt:                stepPrompt,
				PlanSummary:           planSummary,
				ChangedPaths:          latestChanged,
				ReviewDiffMode:        reviewDiffMode,
				ReviewDeltaPaths:      reviewDeltaPaths,
				ReviewDiff:            promptReviewDiff,
				CheckerReport:         accumulatedReport,
				ReadOnly:              true,
				NoCodeAccess:          inv.WorkspaceMode == WorkspaceModeNoCode,
			})
			allAttempts = append(allAttempts, att)
			lastAttempt = att
			if execErr != nil {
				return StageResult{
					Outcome:             StageOutcomeBlocked,
					FinalAttempt:        att,
					FailedStepKey:       step.Key,
					LatestCheckerReport: accumulatedReport,
					HeadCommit:          latestHeadCommit,
					ErrorMessage:        execErr.Error(),
				}, execErr
			}
			if att.Status == domain.NodeStatusFailed && att.GateVerdict == "rework" && !isLoopMember(inv) {
				if reworkStreak := countEffectiveReviewReworksForStep(allAttempts, inv.Activation.ID, inv.PlanNodeID, step.Key, inv.Task.AgreementVersion); reworkStreak >= 2 {
					att.Status = domain.NodeStatusWaitingHuman
					att.ErrorMessage = fmt.Sprintf("步骤 %s 已连续 %d 轮要求返工，已自动熔断等待人工仲裁", step.Key, reworkStreak)
					allAttempts[len(allAttempts)-1] = att
					lastAttempt = att
					wCtx, wCancel := boundedWriteCtx(ctx)
					_ = e.store.UpdateNodeAttempt(wCtx, att)
					e.emitRunSystemEvent(wCtx, inv.Run.ID, att.ID, map[string]any{
						"event":        "review_circuit_broken",
						"stageKey":     inv.StageKey,
						"planNode":     inv.PlanNodeKey,
						"stepKey":      step.Key,
						"reworkStreak": reworkStreak,
						"message":      att.ErrorMessage,
					})
					wCancel()
				}
			}
			if att.Status == domain.NodeStatusWaitingHuman {
				return StageResult{
					Outcome:             StageOutcomeNeedsHuman,
					GatePayloadJSON:     resPayload,
					FinalAttempt:        att,
					FailedStepKey:       step.Key,
					LatestCheckerReport: accumulatedReport,
					HeadCommit:          latestHeadCommit,
					ChangedPaths:        latestChanged,
					DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
					ErrorMessage:        att.ErrorMessage,
				}, nil
			}
			if att.Status == domain.NodeStatusFailed {
				return StageResult{
					Outcome:             StageOutcomeBlocked,
					GatePayloadJSON:     resPayload,
					FinalAttempt:        att,
					FailedStepKey:       step.Key,
					LatestCheckerReport: accumulatedReport,
					HeadCommit:          latestHeadCommit,
					ChangedPaths:        latestChanged,
					DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
					ErrorMessage:        att.ErrorMessage,
				}, nil
			}

		default: // StepKindAgent
			var (
				stepAlias, stepPrompt, convCtx, resumeSess, planSummary string
				resumeProvider, resumeModel                             string
				stepOverride                                            *domain.ModelSpec
			)
			if inv.StageKey == domain.StageImplement {
				planSummary = inv.ApprovedPlanMD
			}
			if applyOverrides {
				stepAlias = inv.ModelAlias
				stepOverride = inv.ModelOverride
				stepPrompt = inv.PromptOverride
				convCtx = inv.ConversationContext
				resumeSess = inv.ResumeSessionID
				if resumeSess != "" {
					for j := len(allAttempts) - 1; j >= 0; j-- {
						if allAttempts[j].SessionID == resumeSess {
							resumeProvider = allAttempts[j].ResolvedProvider
							resumeModel = allAttempts[j].ResolvedModel
							break
						}
					}
				}
			}
			var source string
			var items []string
			if inv.StageKey == domain.StageImplement && step.Kind == domain.StepKindAgent {
				source, items = collectUnresolvedReworkItems(allAttempts, inv.Activation.ID, inv.PlanNodeID, inv.Task.AgreementVersion)
				if strings.TrimSpace(stepPrompt) == "" {
					stepPrompt = carryInterruptedPromptOverride(allAttempts, inv.Activation.ID, inv.PlanNodeID, step.Key, inv.Task.AgreementVersion)
				}
			}
			att, resPayload, execErr := s.executeAgentOrReviewStep(ctx, inv, step, allAttempts, stepExecOpts{
				UnresolvedReworkSource: source,
				UnresolvedReworkItems:  items,
				AttemptNum:             nextAttemptNumForStep(step.Key),
				HeadCommit:             latestHeadCommit,
				ModelAlias:             stepAlias,
				ModelOverride:          stepOverride,
				Prompt:                 stepPrompt,
				ConversationContext:    convCtx,
				ResumeSessionID:        resumeSess,
				ResumeProvider:         resumeProvider,
				ResumeModel:            resumeModel,
				PlanSummary:            planSummary,
				ReadOnly:               inv.WorkspaceMode != WorkspaceModeWritable,
				NoCodeAccess:           inv.WorkspaceMode == WorkspaceModeNoCode,
				KeepDraftWaiting:       (inv.StageKey == domain.StageClarify || inv.StageKey == domain.StagePlan) && len(inv.SOP.Steps) == 1,
			})
			if inv.StageKey == domain.StageImplement && execErr == nil && att.Status != domain.NodeStatusFailed && inv.WorkspaceMode == WorkspaceModeWritable {
				if afterSnap, snapErr := e.workspace(inv.Run).Snapshot(ctx, inv.WorkDir()); snapErr == nil && afterSnap.IsGitRepo && afterSnap.Token != "" {
					att.HeadCommit = afterSnap.Token
					latestHeadCommit = afterSnap.Token
					wCtx, cancel := boundedWriteCtx(ctx)
					err := e.store.UpdateNodeAttempt(wCtx, att)
					cancel()
					if err != nil {
						return StageResult{FinalAttempt: att}, err
					}
				}
			}
			allAttempts = append(allAttempts, att)
			lastAttempt = att
			if execErr != nil {
				return StageResult{
					Outcome:       StageOutcomeBlocked,
					FinalAttempt:  att,
					FailedStepKey: step.Key,
					HeadCommit:    latestHeadCommit,
					ErrorMessage:  execErr.Error(),
				}, execErr
			}
			if inv.StageKey == domain.StageImplement && att.Status == domain.NodeStatusWaitingHuman {
				return StageResult{
					Outcome:         StageOutcomeNeedsHuman,
					GatePayloadJSON: resPayload,
					FinalAttempt:    att,
					FailedStepKey:   step.Key,
					HeadCommit:      latestHeadCommit,
					ErrorMessage:    att.ErrorMessage,
				}, nil
			}
			if att.Status == domain.NodeStatusFailed {
				return StageResult{
					Outcome:         StageOutcomeBlocked,
					GatePayloadJSON: resPayload,
					FinalAttempt:    att,
					FailedStepKey:   step.Key,
					HeadCommit:      latestHeadCommit,
					ErrorMessage:    att.ErrorMessage,
				}, nil
			}
			if len(resPayload) > 0 {
				draftPayload = resPayload
				cp := att
				draftAttempt = &cp
			}
		}
	}

	// Verify whether every step in the frozen SOP now has a fresh, non-stale satisfied attempt.
	allSatisfied := true
	for _, st := range inv.SOP.Steps {
		att := latestFreshForStep(st.Key)
		if att == nil {
			allSatisfied = false
			break
		}
		if inv.StageKey == domain.StageClarify || inv.StageKey == domain.StagePlan {
			if att.Status != domain.NodeStatusSucceeded && att.Status != domain.NodeStatusWaitingHuman {
				allSatisfied = false
				break
			}
		} else if att.Status != domain.NodeStatusSucceeded {
			allSatisfied = false
			break
		}
	}

	if inv.StageKey == domain.StageClarify || inv.StageKey == domain.StagePlan {
		if len(draftPayload) == 0 && draftAttempt != nil {
			draftPayload = json.RawMessage(draftAttempt.GatePayloadJSON)
		}
		if !allSatisfied {
			return StageResult{
				Outcome:           StageOutcomeBlocked,
				GatePayloadJSON:   draftPayload,
				DraftAttempt:      draftAttempt,
				FinalAttempt:      lastAttempt,
				AllStepsSatisfied: false,
				HeadCommit:        latestHeadCommit,
				ErrorMessage:      "当前步骤已完成，阶段内仍有后续步骤未完成或已过期",
			}, nil
		}
		return StageResult{
			Outcome:           StageOutcomeNeedsHuman,
			GatePayloadJSON:   draftPayload,
			DraftAttempt:      draftAttempt,
			FinalAttempt:      lastAttempt,
			AllStepsSatisfied: true,
			HeadCommit:        latestHeadCommit,
		}, nil
	}

	if !allSatisfied {
		return StageResult{
			Outcome:             StageOutcomeBlocked,
			FinalAttempt:        lastAttempt,
			AllStepsSatisfied:   false,
			LatestCheckerReport: accumulatedReport,
			HeadCommit:          latestHeadCommit,
			ChangedPaths:        latestChanged,
			DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
			ErrorMessage:        "当前步骤已完成，阶段内仍有后续步骤未执行或已过期",
		}, nil
	}

	return StageResult{
		Outcome:             StageOutcomeCompleted,
		GatePayloadJSON:     draftPayload,
		FinalAttempt:        lastAttempt,
		AllStepsSatisfied:   true,
		LatestCheckerReport: accumulatedReport,
		HeadCommit:          latestHeadCommit,
		ChangedPaths:        latestChanged,
		DiffPreview:         clipFoldedReviewDiff(latestDiffText, maxReviewDiffBytes),
	}, nil
}

func carryInterruptedPromptOverride(allAttempts []domain.NodeAttempt, activationID, planNodeID, stepKey string, agreementVersion int) string {
	for _, a := range slices.Backward(allAttempts) {
		if a.ActivationID != activationID || a.PlanNodeID != planNodeID || a.EffectiveStepKey() != stepKey {
			continue
		}
		if a.Status == domain.NodeStatusSucceeded {
			break
		}
		if prompt := strings.TrimSpace(a.PromptOverride); a.AgreementVersion == agreementVersion && prompt != "" {
			return prompt
		}
	}
	return ""
}

func findReusableCodingSession(allAttempts []domain.NodeAttempt, activationID, planNodeID, stepKey string, agreementVersion int, provider, model string) (string, string, int) {
	for _, a := range slices.Backward(allAttempts) {
		if a.ActivationID == activationID && a.PlanNodeID == planNodeID && a.EffectiveStepKey() == stepKey &&
			(a.StepKind == "" || a.StepKind == domain.StepKindAgent) && a.Status == domain.NodeStatusSucceeded &&
			a.AgreementVersion == agreementVersion && strings.TrimSpace(a.SessionID) != "" &&
			strings.EqualFold(strings.TrimSpace(a.ResolvedProvider), strings.TrimSpace(provider)) && strings.TrimSpace(a.ResolvedModel) == strings.TrimSpace(model) {
			return strings.TrimSpace(a.SessionID), a.ID, a.AttemptNumber
		}
	}
	return "", "", 0
}

// Only the immediately preceding review can supply the thread for its blocker checklist.
func (s *DefaultSOPExecutor) previousReviewSession(ctx context.Context, attempts []domain.NodeAttempt, inv StageInvocation, stepKey string, priorNum int, model domain.ModelSpec, agentID string) *domain.NodeAttempt {
	for i := len(attempts) - 1; i >= 0; i-- {
		prev := &attempts[i]
		if prev.ActivationID != inv.Activation.ID || prev.PlanNodeID != inv.PlanNodeID || prev.EffectiveStepKey() != stepKey || prev.StepKind != domain.StepKindReview {
			continue
		}
		if prev.AgreementVersion != inv.Task.AgreementVersion || prev.AttemptNumber != priorNum || strings.TrimSpace(prev.SessionID) == "" ||
			!strings.EqualFold(prev.ResolvedProvider, model.Provider) || prev.ResolvedModel != model.Model {
			return nil
		}
		previousAgentID, err := s.engine.store.GetAttemptExecutionAgentID(ctx, prev.ID)
		if err != nil || previousAgentID != agentID {
			return nil
		}
		return prev
	}
	return nil
}

func countEffectiveReviewReworksForStep(allAttempts []domain.NodeAttempt, activationID, planNodeID, reviewStepKey string, agreementVersion int) int {
	var matching []domain.NodeAttempt
	for _, a := range allAttempts {
		if a.ActivationID == activationID && a.PlanNodeID == planNodeID && a.EffectiveStepKey() == reviewStepKey && a.StepKind == domain.StepKindReview {
			matching = append(matching, a)
		}
	}
	return countEffectiveReviewReworks(matching, agreementVersion)
}

func maxEffectiveReviewReworksForPlanNode(allAttempts []domain.NodeAttempt, activationID, planNodeID string, agreementVersion int) int {
	byStep := make(map[string][]domain.NodeAttempt)
	for _, a := range allAttempts {
		if a.ActivationID == activationID && a.PlanNodeID == planNodeID && a.StepKind == domain.StepKindReview {
			k := a.EffectiveStepKey()
			byStep[k] = append(byStep[k], a)
		}
	}
	maxStreak := 0
	for _, list := range byStep {
		if streak := countEffectiveReviewReworks(list, agreementVersion); streak > maxStreak {
			maxStreak = streak
		}
	}
	return maxStreak
}

func countPriorValidReviewsForStep(allAttempts []domain.NodeAttempt, activationID, planNodeID, reviewStepKey string, agreementVersion int) int {
	var ordered []domain.NodeAttempt
	for _, a := range allAttempts {
		if a.ActivationID == activationID && a.PlanNodeID == planNodeID && a.EffectiveStepKey() == reviewStepKey && a.StepKind == domain.StepKindReview {
			if agreementVersion > 0 && a.AgreementVersion > 0 && a.AgreementVersion != agreementVersion {
				continue
			}
			ordered = append(ordered, a)
		}
	}
	for i := 1; i < len(ordered); i++ {
		for j := i; j > 0; j-- {
			a, b := ordered[j-1], ordered[j]
			if b.AttemptNumber < a.AttemptNumber || (b.AttemptNumber == a.AttemptNumber && b.StartedAt.Before(a.StartedAt)) {
				ordered[j-1], ordered[j] = b, a
			} else {
				break
			}
		}
	}
	count := 0
	for i := len(ordered) - 1; i >= 0; i-- {
		a := ordered[i]
		if a.Status == domain.NodeStatusSucceeded {
			break
		}
		if (a.Status == domain.NodeStatusFailed || a.Status == domain.NodeStatusWaitingHuman) && (a.GateVerdict == "rework" || a.GateVerdict == "need_human") {
			count++
		}
	}
	return count
}

func collectPriorReviewBlockingIssues(allAttempts []domain.NodeAttempt, activationID, planNodeID, reviewStepKey string, agreementVersion int) (int, []string, string) {
	for _, a := range slices.Backward(allAttempts) {
		if a.ActivationID != activationID || a.PlanNodeID != planNodeID || a.EffectiveStepKey() != reviewStepKey || a.StepKind != domain.StepKindReview || a.AgreementVersion != agreementVersion {
			continue
		}
		switch a.Status {
		case domain.NodeStatusSucceeded:
			return 0, nil, ""
		case domain.NodeStatusFailed, domain.NodeStatusWaitingHuman:
			var issues []string
			if a.GateVerdict == "need_human" {
				issues = reviewBlockingIssuesRaw(a.GatePayloadJSON)
			} else {
				issues = reviewBlockingIssues(a.GatePayloadJSON)
			}
			if len(issues) > 0 {
				return a.AttemptNumber, issues, strings.TrimSpace(a.HeadCommit)
			}
		}
	}
	return 0, nil, ""
}

func clipFoldedReviewDiff(diff string, maxBytes int) string {
	return clipText(runtime.FoldLockfileDiff(diff), maxBytes)
}

func resolveReviewDiffView(
	ws runner.Workspace,
	ctx context.Context,
	inv StageInvocation,
	priorIssues []string,
	priorHead, curHead, cumulativeDiff string,
) (mode string, deltaPaths []string, diffPreview string) {
	if inv.StageKey != domain.StageImplement || inv.WorkspaceMode != WorkspaceModeWritable || len(priorIssues) == 0 {
		return "", nil, clipFoldedReviewDiff(cumulativeDiff, maxReviewDiffBytes)
	}
	if strings.TrimSpace(priorHead) == "" || strings.TrimSpace(curHead) == "" {
		return "fallback_cumulative", nil, clipFoldedReviewDiff(cumulativeDiff, maxReviewDiffBytes)
	}
	deltaDiff, files, err := ws.TreeDiff(ctx, inv.WorkDir(), priorHead, curHead)
	if err != nil {
		return "fallback_cumulative", nil, clipFoldedReviewDiff(cumulativeDiff, maxReviewDiffBytes)
	}
	if len(files) == 0 && deltaDiff == "" {
		return "same_tree", nil, ""
	}
	return "inter_round", files, clipFoldedReviewDiff(deltaDiff, maxReviewDiffBytes)
}

// A retry marks downstream evidence stale before this lookup. Review and check
// failures remain open until the corresponding verification step succeeds or
// produces a newer verdict; interrupted attempts with empty output do not erase them.
func collectUnresolvedReworkItems(allAttempts []domain.NodeAttempt, activationID, planNodeID string, agreementVersion int) (string, []string) {
	openReviews := make(map[string]*domain.NodeAttempt)
	openChecks := make(map[string]*domain.NodeAttempt)
	for i := range allAttempts {
		a := &allAttempts[i]
		if a.ActivationID != activationID || a.PlanNodeID != planNodeID || a.AgreementVersion != agreementVersion {
			continue
		}
		k := a.EffectiveStepKey()
		switch a.StepKind {
		case domain.StepKindReview:
			if a.Status == domain.NodeStatusSucceeded {
				delete(openReviews, k)
			} else if a.Status == domain.NodeStatusFailed || a.Status == domain.NodeStatusWaitingHuman {
				var issues []string
				if a.GateVerdict == "need_human" {
					issues = reviewBlockingIssuesRaw(a.GatePayloadJSON)
				} else {
					issues = reviewBlockingIssues(a.GatePayloadJSON)
				}
				if len(issues) > 0 {
					openReviews[k] = a
				}
			}
		case domain.StepKindCheck:
			if a.Status == domain.NodeStatusSucceeded {
				delete(openChecks, k)
			} else if a.Status == domain.NodeStatusFailed {
				openChecks[k] = a
			}
		}
	}
	var items []string
	var source string
	appendUnique := func(item string) {
		item = strings.TrimSpace(item)
		if item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	var latestReview *domain.NodeAttempt
	for _, r := range openReviews {
		if latestReview == nil || r.AttemptNumber > latestReview.AttemptNumber {
			latestReview = r
		}
	}
	if latestReview != nil {
		issues := reviewBlockingIssues(latestReview.GatePayloadJSON)
		if latestReview.GateVerdict == "need_human" {
			issues = reviewBlockingIssuesRaw(latestReview.GatePayloadJSON)
		}
		for _, issue := range issues {
			appendUnique(issue)
		}
		if len(items) > 0 {
			source = fmt.Sprintf("第 %d 次审查", latestReview.AttemptNumber)
		}
	}
	var latestCheck *domain.NodeAttempt
	for _, chk := range openChecks {
		if latestCheck == nil || chk.AttemptNumber > latestCheck.AttemptNumber {
			latestCheck = chk
		}
	}
	if latestCheck != nil {
		addedCheckItem := false
		var artifacts struct {
			Report domain.CheckerReport `json:"checkerReport"`
		}
		if json.Unmarshal([]byte(latestCheck.ArtifactsJSON), &artifacts) == nil {
			for _, cmd := range artifacts.Report.CommandResults {
				if !cmd.Passed {
					appendUnique(fmt.Sprintf("检查命令失败：%s（exit=%d）", cmd.Command, cmd.ExitCode))
					addedCheckItem = true
				}
			}
			if diffErr := strings.TrimSpace(artifacts.Report.DiffError); diffErr != "" {
				appendUnique(fmt.Sprintf("增量 Diff 扫描异常：%s", diffErr))
				addedCheckItem = true
			}
			for _, f := range artifacts.Report.DiffFindings {
				if f.Severity == domain.DiffSeverityBlock {
					appendUnique(fmt.Sprintf("增量红线阻断（%s:%d）：%s", f.File, f.Line, strings.TrimSpace(f.Message)))
					addedCheckItem = true
				}
			}
		}
		if !addedCheckItem {
			if msg := strings.TrimSpace(latestCheck.ErrorMessage); msg != "" {
				appendUnique(msg)
				addedCheckItem = true
			}
		}
		if addedCheckItem && source == "" {
			source = fmt.Sprintf("第 %d 次自检", latestCheck.AttemptNumber)
		}
	}
	return source, items
}

type stepExecOpts struct {
	UnresolvedReworkSource string
	UnresolvedReworkItems  []string
	PriorReviewAttemptNum  int
	PriorReviewIssues      []string
	PriorReviewHeadCommit  string
	ReviewRound            int
	AttemptNum             int
	HeadCommit             string
	ModelAlias             string
	ModelOverride          *domain.ModelSpec
	Prompt                 string
	ConversationContext    string
	ResumeSessionID        string
	ResumeProvider         string
	ResumeModel            string
	PlanSummary            string
	ChangedPaths           []string
	ReviewDiffMode         string
	ReviewDeltaPaths       []string
	ReviewDiff             string
	CheckerReport          *domain.CheckerReport
	ReadOnly               bool
	NoCodeAccess           bool
	KeepDraftWaiting       bool
}

func resolveStepAttemptTimeout(stageKey domain.StageKey, step domain.StepSpec) time.Duration {
	if step.TimeoutMinutes > 0 {
		return time.Duration(step.TimeoutMinutes) * time.Minute
	}
	if stageKey == domain.StageImplement && step.Kind == domain.StepKindAgent {
		return 45 * time.Minute
	}
	return 20 * time.Minute
}

func (s *DefaultSOPExecutor) executeAgentOrReviewStep(
	ctx context.Context,
	inv StageInvocation,
	step domain.StepSpec,
	allAttempts []domain.NodeAttempt,
	opts stepExecOpts,
) (domain.NodeAttempt, json.RawMessage, error) {
	e := s.engine
	proj := inv.Project
	task := inv.Task
	run := inv.Run
	act := inv.Activation

	resolved, boundAgent, err := s.resolveStepModel(ctx, proj, task, run, step, opts.ModelOverride, opts.ModelAlias)
	if err != nil {
		return domain.NodeAttempt{}, nil, err
	}
	knowledgeInput, knowledgeErr := e.freezeKnowledge(ctx, proj.ID)
	if knowledgeErr != nil {
		return domain.NodeAttempt{}, nil, knowledgeErr
	}
	agentSystemPrompt := ""
	if boundAgent != nil {
		agentSystemPrompt = strings.TrimSpace(boundAgent.SystemPrompt)
	}
	resumeSession := opts.ResumeSessionID
	if resumeSession != "" && (opts.ResumeProvider != "" || opts.ResumeModel != "") {
		if !strings.EqualFold(strings.TrimSpace(opts.ResumeProvider), strings.TrimSpace(resolved.Spec.Provider)) ||
			strings.TrimSpace(opts.ResumeModel) != strings.TrimSpace(resolved.Spec.Model) {
			resumeSession = ""
		}
	}
	if resumeSession != "" {
		for _, prev := range slices.Backward(allAttempts) {
			if strings.TrimSpace(prev.SessionID) == resumeSession {
				if prev.ActivationID != act.ID {
					prevAct, aErr := e.store.GetNodeActivation(ctx, prev.ActivationID)
					if aErr != nil || prevAct.HarnessSnapshot.VersionDigest() != act.HarnessSnapshot.VersionDigest() {
						resumeSession = ""
					}
				}
				break
			}
		}
	}

	now := time.Now().UTC()
	attempt := domain.NodeAttempt{
		ID:               uuid.NewString(),
		ActivationID:     act.ID,
		RunID:            run.ID,
		TaskID:           task.ID,
		NodeKey:          step.Key,
		StageKey:         inv.StageKey,
		PlanNodeID:       inv.PlanNodeID,
		StepKey:          step.Key,
		StepKind:         step.Kind,
		AttemptNumber:    opts.AttemptNum,
		AgreementVersion: task.AgreementVersion,
		HeadCommit:       opts.HeadCommit,
		ModelAlias:       resolved.Alias,
		ResolvedProvider: resolved.Spec.Provider,
		ResolvedModel:    resolved.Spec.Model,
		PromptOverride:   opts.Prompt,
		Status:           domain.NodeStatusRunning,
		GateTool:         step.GateTool,
		StartedAt:        now,
	}
	if err := e.store.CreateNodeAttempt(ctx, attempt); err != nil {
		return domain.NodeAttempt{}, nil, err
	}

	promptKind := string(inv.StageKey)
	if step.Kind == domain.StepKindReview {
		promptKind = "review"
	}
	promptSpec := domain.WorkflowNodeSpec{
		Key:            step.Key,
		Name:           step.Name,
		Kind:           promptKind,
		GateTool:       step.GateTool,
		PromptTemplate: step.PromptTemplate,
	}
	var (
		planCatalog     *domain.PlanCatalog
		planCatalogJSON []byte
	)
	if inv.StageKey == domain.StagePlan && step.Kind == domain.StepKindAgent {
		cat := e.buildPlanCatalog(ctx, proj, task)
		planCatalog = &cat
		if step.GateTool == "submit_plan_result" {
			planCatalogJSON, _ = json.Marshal(cat)
		}
	}

	nodeIn := ExecuteNodeInput{
		PriorReviewAttemptNum:  opts.PriorReviewAttemptNum,
		PriorReviewIssues:      opts.PriorReviewIssues,
		PriorReviewHeadCommit:  opts.PriorReviewHeadCommit,
		UnresolvedReworkSource: opts.UnresolvedReworkSource,
		UnresolvedReworkItems:  opts.UnresolvedReworkItems,
		PromptOverride:         opts.Prompt,
		ConversationContext:    opts.ConversationContext,
		PlanSummary:            opts.PlanSummary,
		PlanCatalog:            planCatalog,
		PlanNodeSpec:           inv.PlanNodeSpec,
		PlanNodeKey:            inv.PlanNodeKey,
		UpstreamOutputs:        inv.UpstreamOutputs,
		ItemPayloadJSON:        inv.ItemPayloadJSON,
		ItemIndex:              inv.ItemIndex,
		HeadCommit:             opts.HeadCommit,
		ChangedPaths:           opts.ChangedPaths,
		ReviewDiffMode:         opts.ReviewDiffMode,
		ReviewDeltaPaths:       opts.ReviewDeltaPaths,
		ReviewDiff:             opts.ReviewDiff,
		CheckerReport:          opts.CheckerReport,
	}
	isReReview := promptKind == "review" && len(opts.PriorReviewIssues) > 0
	if act.ExecutionPlan != nil {
		nodeIn.PlanNodeCount = len(act.ExecutionPlan.Nodes)
	}
	if isReReview {
		promptSpec.PromptTemplate = ""
	}
	prompt, breakdown := buildNodePromptWithBreakdown(task, promptSpec, "", nodeIn)
	effectiveSystemPrompt := agentSystemPrompt
	if isReReview {
		effectiveSystemPrompt = "你是严格只读的复审验证员：仅核销上轮阻塞清单与本轮轮间修复代码直接引入的 P0/P1 严重回归，严禁借复审重扫全仓、跨工作区翻查宿主机外部历史文档，严禁编写或运行临时内存探针脚本。"
	}
	if effectiveSystemPrompt != "" {
		roleBlock := "## 执行 Agent 角色设定\n" + effectiveSystemPrompt + "\n\n"
		breakdown.AgentPromptChars = utf8.RuneCountInString(roleBlock)
		prompt = roleBlock + prompt
	}

	sandboxKey := act.ID + ":" + step.Key
	if inv.PlanNodeID != "" {
		sandboxKey = act.ID + ":" + inv.PlanNodeID + ":" + step.Key
	}

	planNodeTitle := ""
	if inv.PlanNodeSpec != nil {
		planNodeTitle = strings.TrimSpace(inv.PlanNodeSpec.Title)
	}
	effectiveTemplate := step.PromptTemplate
	if isReReview {
		effectiveTemplate = ""
	}
	injMeta := &runtime.ExecutionInjectionMeta{
		CarriedReworkCount: len(opts.UnresolvedReworkItems),
		StageKey:           string(inv.StageKey),
		StepKey:            step.Key,
		StepName:           step.Name,
		SOPKey:             inv.SOP.EffectiveSOPKey(),
		SOPName:            inv.SOP.Name,
		PlanNodeKey:        inv.PlanNodeKey,
		PlanNodeTitle:      planNodeTitle,
		PromptTemplate:     effectiveTemplate,
		PromptOverride:     opts.Prompt,
	}
	if boundAgent != nil {
		injMeta.AgentID = boundAgent.ID
		injMeta.AgentName = boundAgent.Name
		injMeta.AgentRole = boundAgent.Role
		injMeta.AgentSystemPrompt = effectiveSystemPrompt
	}

	harnessExecIn, harnessLoadErr := e.buildStepHarnessExecutionInput(ctx, act, inv.PlanNodeKey, step.Key, opts.NoCodeAccess)
	if harnessLoadErr != nil {
		finished := time.Now().UTC()
		attempt.Status = domain.NodeStatusFailed
		attempt.ErrorMessage = harnessLoadErr.Error()
		attempt.FinishedAt = &finished
		_ = e.store.UpdateNodeAttempt(ctx, attempt)
		return attempt, nil, harnessLoadErr
	}

	var reviewContextJSON []byte
	if step.Kind == domain.StepKindReview && step.GateTool == "submit_review_result" {
		rRound := opts.ReviewRound
		if rRound <= 0 {
			rRound = 1
		}
		reviewContextJSON, _ = json.Marshal(runtime.ReviewGateContext{
			ReviewRound: rRound,
			DiffMode:    opts.ReviewDiffMode,
			PriorIssues: opts.PriorReviewIssues,
		})
	}

	var resumePrompt string
	var resumeBreakdown runtime.PromptBreakdown
	if isReReview && inv.StageKey == domain.StageImplement {
		if prev := s.previousReviewSession(ctx, allAttempts, inv, step.Key, opts.PriorReviewAttemptNum, resolved.Spec, injMeta.AgentID); prev != nil {
			resumeSession = strings.TrimSpace(prev.SessionID)
			resumePrompt, resumeBreakdown = buildReviewResumePromptWithBreakdown(task, promptSpec, nodeIn)
			injMeta.ResumedFromAttemptID = prev.ID
			injMeta.ResumedFromAttemptNum = prev.AttemptNumber
		}
	}
	if inv.StageKey == domain.StagePlan && inv.Action == StageActionResumeReply && resumeSession != "" {
		resumePrompt = opts.Prompt
		if strings.TrimSpace(resumePrompt) != "" {
			resumeBreakdown = runtime.PromptBreakdown{StageDisciplineChars: utf8.RuneCountInString(resumePrompt)}
		}
	}
	if inv.StageKey == domain.StageImplement && step.Kind == domain.StepKindAgent {
		effectiveReworks := maxEffectiveReviewReworksForPlanNode(allAttempts, act.ID, inv.PlanNodeID, task.AgreementVersion)
		if resumeSession == "" && effectiveReworks <= 1 {
			resumeSession, injMeta.ResumedFromAttemptID, injMeta.ResumedFromAttemptNum = findReusableCodingSession(allAttempts, act.ID, inv.PlanNodeID, step.Key, task.AgreementVersion, resolved.Spec.Provider, resolved.Spec.Model)
		} else if effectiveReworks >= 2 && opts.ResumeSessionID == "" {
			resumeSession = ""
		}
		if resumeSession != "" {
			resumePrompt, resumeBreakdown = buildImplementResumePrompt(task, promptSpec, nodeIn, injMeta.ResumedFromAttemptNum)
		}
	}
	var snapshot *runtime.TaskContextSnapshot
	if inv.StageKey == domain.StageImplement {
		snapshot = &runtime.TaskContextSnapshot{
			TaskID: task.ID, Title: task.Title, AgreementVersion: task.AgreementVersion,
			Summary: task.Agreement.Summary, BusinessSymptom: task.BusinessSymptom,
			SpecMarkdown: task.Agreement.SpecMarkdown, PlanMarkdown: opts.PlanSummary,
			UserStories: task.Agreement.UserStories, Scope: task.Agreement.Scope, OutOfScope: task.Agreement.OutOfScope,
			PlanNodeKey: inv.PlanNodeKey, ACs: task.Agreement.ACs, Decisions: task.Agreement.Decisions,
		}
		if inv.PlanNodeSpec != nil {
			snapshot.AssignedACIDs = inv.PlanNodeSpec.ACIDs
		}
	}
	runnerID, dir := inv.Run.RunnerID, inv.WorkDir()
	if opts.NoCodeAccess {
		runnerID, dir = "", ""
	}
	req := runtime.ExecuteRequest{
		TaskContext:       snapshot,
		AttemptTimeout:    resolveStepAttemptTimeout(inv.StageKey, step),
		PromptBreakdown:   &breakdown,
		ResumeBreakdown:   &resumeBreakdown,
		RunnerID:          runnerID,
		PreferredMemberID: preferredMemberID(ctx),
		Knowledge:         knowledgeInput,
		AttemptID:         attempt.ID,
		ProjectID:         proj.ID,
		WorkspacePath:     dir,
		Model:             resolved.Spec,
		Prompt:            prompt,
		GateTool:          step.GateTool,
		PlanCatalogJSON:   planCatalogJSON,
		ReviewContextJSON: reviewContextJSON,
		InjectionMeta:     injMeta,
		Harness:           harnessExecIn,
		ReadOnly:          opts.ReadOnly,
		NoCodeAccess:      opts.NoCodeAccess,
		SandboxKey:        sandboxKey,
		ResumeSession:     resumeSession,
		ResumePrompt:      resumePrompt,
		MaxGateRetries:    2,
		OnEvent: func(se runtime.StreamEvent) {
			e.emitAttemptEvent(ctx, run.ID, attempt.ID, se.Type, se.Payload)
		},
	}
	var before runtime.WorkspaceSnapshot
	var execRes runtime.ExecuteResult
	var execErr error
	checkWorkspace := opts.ReadOnly && !opts.NoCodeAccess && req.WorkspacePath != ""
	if checkWorkspace {
		before, execErr = e.workspace(inv.Run).Snapshot(ctx, req.WorkspacePath)
	}
	if execErr == nil {
		execRes, execErr = e.executor.Execute(ctx, req)
		if checkWorkspace {
			after, err := e.workspace(inv.Run).Snapshot(ctx, req.WorkspacePath)
			if err != nil {
				execErr = errors.Join(execErr, fmt.Errorf("读取只读步骤结束快照失败: %w", err))
			} else if after != before {
				reason := fmt.Sprintf("只读步骤 %s 执行期间工作区发生变更，请核查后重新执行", step.Key)
				execErr = errors.Join(execErr, errors.New(reason))
				if inv.PlanNodeSpec != nil {
					execErr = errors.Join(execErr, e.invalidateChangedReviewWorkspace(ctx, inv, reason))
				}
			}
		}
	}

	if receiptErr := e.recordKnowledgeAccess(ctx, task, run, attempt, execRes, knowledgeInput); receiptErr != nil {
		execErr = errors.Join(execErr, fmt.Errorf("persist knowledge access: %w", receiptErr))
	}

	finished := time.Now().UTC()
	attempt.SessionID = execRes.SessionID
	attempt.GateRetryCount = execRes.GateRetryCount
	if execRes.DurationMS > 0 {
		attempt.DurationMS = execRes.DurationMS
	} else {
		attempt.DurationMS = finished.Sub(now).Milliseconds()
	}
	attempt.Usage = execRes.Usage
	attempt.FinishedAt = &finished

	var rawPayload json.RawMessage
	if execErr != nil {
		attempt.Status = domain.NodeStatusFailed
		if errors.Is(execErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			attempt.ErrorMessage = cancelReasonMessage(ctx, execErr, "")
		} else {
			attempt.ErrorMessage = execErr.Error()
		}
	} else if execRes.GateSubmission != nil {
		rawPayload = execRes.GateSubmission.Payload
		attempt.GateVerdict = execRes.GateSubmission.Verdict
		attempt.GatePayloadJSON = string(rawPayload)
		switch attempt.GateVerdict {
		case "need_human":
			attempt.Status = domain.NodeStatusWaitingHuman
			attempt.ErrorMessage = extractAttemptEscalationReason(attempt)
			if strings.TrimSpace(attempt.ErrorMessage) == "" {
				attempt.ErrorMessage = fmt.Sprintf("步骤 %s 申请人工仲裁", step.Key)
			}
		case "rework":
			attempt.Status = domain.NodeStatusFailed
			attempt.ErrorMessage = fmt.Sprintf("步骤 %s 给出 rework 裁决，需要返工修复", step.Key)
		case "fail":
			attempt.Status = domain.NodeStatusFailed
			attempt.ErrorMessage = fmt.Sprintf("步骤 %s 给出 fail 裁决", step.Key)
		default:
			if step.Kind == domain.StepKindAgent && (inv.StageKey == domain.StageClarify || inv.StageKey == domain.StagePlan) && opts.KeepDraftWaiting {
				attempt.Status = domain.NodeStatusWaitingHuman
			} else {
				attempt.Status = domain.NodeStatusSucceeded
			}
		}
	} else {
		attempt.Status = domain.NodeStatusSucceeded
	}

	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()
	if err := e.store.UpdateNodeAttempt(wCtx, attempt); err != nil {
		return attempt, rawPayload, errors.Join(execErr, err)
	}

	e.emitRunSystemEvent(wCtx, run.ID, attempt.ID, map[string]any{
		"event":       "attempt_finished",
		"stageKey":    inv.StageKey,
		"stepKey":     step.Key,
		"nodeKey":     attempt.NodeKey,
		"attemptId":   attempt.ID,
		"status":      attempt.Status,
		"gateVerdict": attempt.GateVerdict,
		"durationMs":  attempt.DurationMS,
		"error":       attempt.ErrorMessage,
		"message":     fmt.Sprintf("步骤 %s（%s）执行结束：status=%s verdict=%s duration=%dms", step.Name, step.Key, attempt.Status, attempt.GateVerdict, attempt.DurationMS),
	})

	return attempt, rawPayload, execErr
}

func (s *DefaultSOPExecutor) resolveStepModel(
	ctx context.Context,
	proj domain.Project,
	task domain.Task,
	run domain.Run,
	step domain.StepSpec,
	overrideSpec *domain.ModelSpec,
	overrideAlias string,
) (runtime.ResolvedModel, *domain.Agent, error) {
	e := s.engine
	userAliases := e.loadUserAliases(ctx, e.resolveExecMemberID(ctx, run, task))
	if overrideSpec != nil || strings.TrimSpace(overrideAlias) != "" {
		res, err := runtime.ResolveModel(runtime.ModelResolutionInput{
			AttemptOverrideSpec:  overrideSpec,
			AttemptOverrideAlias: overrideAlias,
			NodeAlias:            step.ModelAlias,
			RunModelOverrides:    run.ModelOverrides,
			UserDefaultAlias:     userAliases.DefaultAlias,
			UserAliases:          userAliases.Aliases,
			ProjectDefaultAlias:  proj.DefaultModelAlias,
			ProjectAliases:       proj.ModelAliases,
			Global:               e.Aliases(),
		})
		return res, nil, err
	}
	if step.AgentID != "" {
		ag, agErr := e.store.GetAgent(ctx, step.AgentID)
		if agErr != nil {
			return runtime.ResolvedModel{}, nil, fmt.Errorf("SOP 步骤 %q 绑定的 Agent %q 不存在: %w", step.Key, step.AgentID, agErr)
		}
		if ag.ProjectID != "" && ag.ProjectID != proj.ID {
			return runtime.ResolvedModel{}, nil, fmt.Errorf("Agent %q 属于其他项目，无法在当前项目执行", ag.Name)
		}
		if alias := ag.EffectiveModelAlias(); alias != "" {
			res, resErr := runtime.ResolveModel(runtime.ModelResolutionInput{
				NodeAlias:           alias,
				RunModelOverrides:   run.ModelOverrides,
				UserDefaultAlias:    userAliases.DefaultAlias,
				UserAliases:         userAliases.Aliases,
				ProjectDefaultAlias: proj.DefaultModelAlias,
				ProjectAliases:      proj.ModelAliases,
				Global:              e.Aliases(),
			})
			if resErr != nil {
				return runtime.ResolvedModel{}, nil, fmt.Errorf("Agent %q 引用的模型别名 %q 尚未在本机映射: %w", ag.Name, alias, resErr)
			}
			res.Spec = ag.ApplyToModelSpec(res.Spec)
			return res, &ag, nil
		}
		return runtime.ResolvedModel{
			Alias: "agent:" + ag.ID,
			Spec:  ag.ToModelSpec(),
		}, &ag, nil
	}
	if strings.TrimSpace(step.Provider) != "" {
		prov := strings.TrimSpace(step.Provider)
		mod := strings.TrimSpace(step.Model)
		label := prov
		if mod != "" {
			label = prov + ":" + mod
		}
		return runtime.ResolvedModel{
			Alias: label,
			Spec: domain.ModelSpec{
				Provider: prov,
				Model:    mod,
			},
		}, nil, nil
	}
	res, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		NodeAlias:           step.ModelAlias,
		RunModelOverrides:   run.ModelOverrides,
		UserDefaultAlias:    userAliases.DefaultAlias,
		UserAliases:         userAliases.Aliases,
		ProjectDefaultAlias: proj.DefaultModelAlias,
		ProjectAliases:      proj.ModelAliases,
		Global:              e.Aliases(),
	})
	return res, nil, err
}

func (s *DefaultSOPExecutor) executeCheckStep(
	ctx context.Context,
	inv StageInvocation,
	step domain.StepSpec,
	attemptNum int,
	currentHead string,
) (domain.NodeAttempt, domain.CheckerReport, string, error) {
	e := s.engine
	spec := checker.Spec{ID: "sop:" + string(inv.StageKey) + ":" + step.Key, Name: step.Name}
	for i, cmdStr := range step.Commands {
		cmdStr = strings.TrimSpace(cmdStr)
		if cmdStr == "" {
			continue
		}
		cmdName := step.Name
		if len(step.Commands) > 1 {
			cmdName = fmt.Sprintf("%s #%d", step.Name, i+1)
		}
		spec.Commands = append(spec.Commands, domain.CheckerCommand{
			ID:       fmt.Sprintf("%s-cmd-%d", step.Key, i+1),
			Name:     cmdName,
			Command:  cmdStr,
			Required: true,
		})
	}

	now := time.Now().UTC()
	attempt := domain.NodeAttempt{
		ID:               uuid.NewString(),
		ActivationID:     inv.Activation.ID,
		RunID:            inv.Run.ID,
		TaskID:           inv.Task.ID,
		NodeKey:          step.Key,
		StageKey:         inv.StageKey,
		PlanNodeID:       inv.PlanNodeID,
		StepKey:          step.Key,
		StepKind:         domain.StepKindCheck,
		AttemptNumber:    attemptNum,
		AgreementVersion: inv.Task.AgreementVersion,
		HeadCommit:       currentHead,
		ModelAlias:       "deterministic",
		ResolvedProvider: "checker",
		ResolvedModel:    spec.ID,
		Status:           domain.NodeStatusRunning,
		StartedAt:        now,
	}
	if err := e.store.CreateNodeAttempt(ctx, attempt); err != nil {
		return domain.NodeAttempt{}, domain.CheckerReport{}, "", err
	}

	e.emitRunSystemEvent(ctx, inv.Run.ID, attempt.ID, map[string]any{
		"event":    "checker_started",
		"stageKey": inv.StageKey,
		"stepKey":  step.Key,
		"nodeKey":  step.Key,
		"message":  fmt.Sprintf("正在执行阶段检查步骤「%s」（%d 条命令）…", step.Name, len(spec.Commands)),
	})

	baseRef := inv.BaseCommitOverride
	if baseRef == "" {
		baseRef = inv.Run.BaseCommit
	}
	report, diffText, checkErr := e.workspace(inv.Run).Check(ctx, inv.WorkDir(), spec, baseRef, inv.Activation.Round-1)
	if checkErr != nil {
		report.Passed = false
		report.DiffError = checkErr.Error()
	}
	if ctx.Err() != nil {
		report.Passed = false
		if errors.Is(ctx.Err(), context.Canceled) {
			report.DiffError = cancelReasonMessage(ctx, checkErr, "check")
		} else {
			report.DiffError = ctx.Err().Error()
		}
		wCtx, wCancel := boundedWriteCtx(ctx)
		defer wCancel()

		finished := time.Now().UTC()
		attempt.DurationMS = finished.Sub(now).Milliseconds()
		attempt.FinishedAt = &finished
		attempt.Status = domain.NodeStatusFailed
		attempt.GateVerdict = "fail"
		attempt.ErrorMessage = report.DiffError
		_ = e.store.UpdateNodeAttempt(wCtx, attempt)

		e.emitRunSystemEvent(wCtx, inv.Run.ID, attempt.ID, map[string]any{
			"event":     "attempt_finished",
			"stageKey":  inv.StageKey,
			"stepKey":   step.Key,
			"nodeKey":   attempt.NodeKey,
			"attemptId": attempt.ID,
			"status":    attempt.Status,
			"error":     attempt.ErrorMessage,
			"message":   fmt.Sprintf("检查步骤「%s」已终止：%s", step.Name, attempt.ErrorMessage),
		})
		return attempt, report, diffText, ctx.Err()
	}

	wCtx, wCancel := boundedWriteCtx(ctx)
	defer wCancel()

	finished := time.Now().UTC()
	attempt.DurationMS = finished.Sub(now).Milliseconds()
	attempt.FinishedAt = &finished

	afterSnap, _ := e.workspace(inv.Run).Snapshot(wCtx, inv.WorkDir())
	checkedSnapshot := report.HeadCommit
	snapshotToken := checkedSnapshot
	if snapshotToken == "" && afterSnap.IsGitRepo {
		snapshotToken = afterSnap.Token
	}
	if snapshotToken != "" {
		attempt.HeadCommit = snapshotToken
		report.HeadCommit = snapshotToken
	}

	if step.BindToCommit {
		// report.HeadCommit was captured before running the commands.
		commit, _ := runtime.ParseSnapshotToken(checkedSnapshot)
		check := domain.CommitCheck{Step: step.Name, Commit: commit}
		report.CommitChecks = []domain.CommitCheck{check}
		if !check.Matches(afterSnap.Token) {
			report.Passed = false
			report.DiffError = check.DriftReason()
		}
	}

	artBytes, _ := json.Marshal(map[string]any{
		"checkerReport": report,
		"diffPreview":   clipFoldedReviewDiff(diffText, 12000),
	})
	attempt.ArtifactsJSON = string(artBytes)

	e.emitAttemptEvent(wCtx, inv.Run.ID, attempt.ID, domain.EventTypeChecker, map[string]any{
		"stageKey":      inv.StageKey,
		"stepKey":       step.Key,
		"nodeKey":       step.Key,
		"passed":        report.Passed,
		"profileId":     report.ProfileID,
		"changedFiles":  len(report.ChangedFiles),
		"findings":      len(report.DiffFindings),
		"skippedChecks": len(report.SkippedChecks),
		"message":       summarizeCheckerOneLine(report),
	})

	if !report.Passed {
		errSummary := summarizeCheckerOneLine(report)
		attempt.Status = domain.NodeStatusFailed
		attempt.GateVerdict = "fail"
		attempt.ErrorMessage = errSummary
		_ = e.store.UpdateNodeAttempt(wCtx, attempt)

		_ = e.store.AppendBreakpointEvent(wCtx, domain.BreakpointEvent{
			ID:        uuid.NewString(),
			TaskID:    inv.Task.ID,
			RunID:     inv.Run.ID,
			NodeKey:   step.Key,
			Kind:      domain.BreakpointCheckerFail,
			Summary:   fmt.Sprintf("阶段 %s 检查步骤「%s」未通过（第 %d 轮）", inv.StageKey, step.Name, inv.Activation.Round),
			Detail:    checker.FormatReceiptMarkdown(report),
			CreatedAt: finished,
		})

		e.emitRunSystemEvent(wCtx, inv.Run.ID, attempt.ID, map[string]any{
			"event":    "check_failed_awaiting_human",
			"stageKey": inv.StageKey,
			"stepKey":  step.Key,
			"nodeKey":  step.Key,
			"error":    errSummary,
			"message":  fmt.Sprintf("检查步骤「%s」未通过，已停留在当前步骤等待查看原因并决定重查或退回", step.Name),
		})
		return attempt, report, diffText, nil
	}

	attempt.Status = domain.NodeStatusSucceeded
	attempt.GateVerdict = "pass"
	_ = e.store.UpdateNodeAttempt(wCtx, attempt)
	return attempt, report, diffText, nil
}

func (s *DefaultSOPExecutor) collectReviewWorkspaceDiff(ctx context.Context, inv StageInvocation) (domain.CheckerReport, string, string, bool) {
	baseRef := inv.BaseCommitOverride
	if baseRef == "" {
		baseRef = inv.Run.BaseCommit
	}
	rep, diff, err := s.engine.collectWorkspaceDiff(ctx, inv.Run, inv.WorkDir(), baseRef)
	if rep.HeadCommit == "" {
		return domain.CheckerReport{}, "", "", false
	}
	rep.ProfileID, rep.Name = "workspace-diff", "工作区审查差异"
	if err != nil {
		rep.DiffError = err.Error()
	}
	return rep, diff, rep.HeadCommit, true
}

// distinctValues preserves the order in which evidence was reported.
func distinctValues[T comparable](groups ...[]T) []T {
	var values []T
	seen := make(map[T]bool)
	for _, group := range groups {
		for _, value := range group {
			if !seen[value] {
				seen[value] = true
				values = append(values, value)
			}
		}
	}
	return values
}

func mergeCheckerReports(prev *domain.CheckerReport, next domain.CheckerReport) *domain.CheckerReport {
	if prev == nil {
		next.ChangedFiles = distinctValues(next.ChangedFiles)
		next.DiffFindings = distinctValues(next.DiffFindings)
		return &next
	}
	merged := *prev
	merged.Passed = prev.Passed && next.Passed
	merged.CommitChecks = append(slices.Clone(prev.CommitChecks), next.CommitChecks...)
	if next.HeadCommit != "" {
		merged.HeadCommit = next.HeadCommit
	}
	merged.ChangedFiles = distinctValues(prev.ChangedFiles, next.ChangedFiles)
	merged.DiffFindings = distinctValues(prev.DiffFindings, next.DiffFindings)
	merged.CommandResults = append(append([]domain.CheckerCommandResult(nil), prev.CommandResults...), next.CommandResults...)
	merged.SkippedChecks = append(append([]string(nil), prev.SkippedChecks...), next.SkippedChecks...)
	merged.ManualConfirmItems = distinctValues(prev.ManualConfirmItems, next.ManualConfirmItems)
	if next.DiffError != "" {
		merged.DiffError = next.DiffError
	}
	return &merged
}

func extractDraftMarkdownForReview(raw json.RawMessage) string {
	var parsed struct {
		PlanMarkdown  string `json:"plan_markdown"`
		DraftMarkdown string `json:"draft_markdown"`
		Restatement   string `json:"restatement"`
		Summary       string `json:"summary"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return string(raw)
	}
	if s := strings.TrimSpace(parsed.PlanMarkdown); s != "" {
		return s
	}
	if s := strings.TrimSpace(parsed.DraftMarkdown); s != "" {
		return s
	}
	if s := strings.TrimSpace(parsed.Restatement); s != "" {
		return s
	}
	return strings.TrimSpace(parsed.Summary)
}

func boundedWriteCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, 5*time.Second)
}

func isLoopMember(inv StageInvocation) bool {
	if inv.Activation.ExecutionPlan == nil {
		return false
	}
	for _, node := range inv.Activation.ExecutionPlan.Nodes {
		if node.Loop != nil && computeLoopRangeInRuntime(inv.Activation.ExecutionPlan.Nodes, node.Loop.BackTo, node.ID)[inv.PlanNodeKey] {
			return true
		}
	}
	return false
}
