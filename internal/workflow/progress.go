package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// BuildRunProgress computes the authoritative 2-layer L1 (DeliveryFlow stages) x L2 (StageSOP / PlanNodes)
// progress summary for a Run from pre-fetched persistence records plus live StagePlanNodes.
func (e *Engine) BuildRunProgress(
	ctx context.Context,
	task domain.Task,
	run domain.Run,
	activations []domain.NodeActivation,
	attempts []domain.NodeAttempt,
	gates []domain.HumanGate,
	receipts []domain.DeliveryReceipt,
) domain.RunProgress {
	var planNodes []domain.StagePlanNode
	if e != nil && e.store != nil {
		planNodes, _ = e.store.ListStagePlanNodesByRun(ctx, run.ID)
	}
	return BuildRunProgressWithPlanNodes(
		task,
		run,
		activations,
		attempts,
		gates,
		receipts,
		planNodes,
		func(sk domain.StageKey, act *domain.NodeActivation) domain.StageSOP {
			return e.effectiveActivationSOP(ctx, run, sk, act)
		},
	)
}

// BuildRunProgressWithPlanNodes computes the authoritative 2-layer RunProgress including dynamic StagePlanNodes.
func BuildRunProgressWithPlanNodes(
	task domain.Task,
	run domain.Run,
	activations []domain.NodeActivation,
	attempts []domain.NodeAttempt,
	gates []domain.HumanGate,
	receipts []domain.DeliveryReceipt,
	planNodes []domain.StagePlanNode,
	resolveSOP func(domain.StageKey, *domain.NodeActivation) domain.StageSOP,
) domain.RunProgress {
	flow := run.EffectiveFlow()
	prog := domain.RunProgress{
		FlowID:             flow.ID,
		FlowName:           flow.Name,
		DistillAfterAccept: flow.DistillAfterAccept,
		Stages:             make([]domain.StageProgress, 0, len(flow.Stages)),
	}

	latestActByStage := make(map[domain.StageKey]*domain.NodeActivation, len(flow.Stages))
	for i := range activations {
		a := &activations[i]
		if sk := a.EffectiveStageKey(); sk != "" {
			latestActByStage[sk] = a
		}
	}

	planNodesByAct := make(map[string][]domain.StagePlanNode)
	for _, pn := range planNodes {
		planNodesByAct[pn.ActivationID] = append(planNodesByAct[pn.ActivationID], pn)
	}

	pendingGateByStage := make(map[domain.StageKey]bool)
	for _, g := range gates {
		if g.Status == domain.HumanGatePending {
			pendingGateByStage[domain.StageKey(g.NodeKey)] = true
		}
	}

	var latestFreshReceipt *domain.DeliveryReceipt
	for i := range receipts {
		r := &receipts[i]
		if r.RunID == run.ID && !r.Stale {
			latestFreshReceipt = r
			break
		}
	}

	for _, stage := range flow.Stages {
		act := latestActByStage[stage.Key]
		sp := domain.StageProgress{
			Key:         stage.Key,
			Name:        domain.StageDisplayName(stage.Key),
			Status:      domain.NodeStatusPending,
			CanSkip:     false,
			SupportsSOP: domain.SupportsStageSOP(stage.Key),
			Steps:       []domain.StepProgress{},
		}
		if sp.Name == "" {
			sp.Name = stage.Name
		}
		if act != nil {
			sp.ActivationID = act.ID
			sp.Round = act.Round
			sp.TriggeredBy = act.TriggeredBy
			sp.Status = act.Status
		}

		if stage.Key == domain.StageAccept {
			if task.Status == domain.TaskStatusAccepted {
				sp.Status = domain.NodeStatusSucceeded
			} else if task.Status == domain.TaskStatusAccept || run.Status == domain.RunStatusReadyForAccept || latestFreshReceipt != nil {
				sp.Status = domain.NodeStatusWaitingHuman
			} else {
				sp.Status = domain.NodeStatusPending
			}
			prog.Stages = append(prog.Stages, sp)
			continue
		}

		sop := resolveSOP(stage.Key, act)
		sp.SOPID = sop.ID
		sp.SOPName = sop.Name

		if act != nil && act.Status == domain.NodeStatusSkipped {
			sp.Status = domain.NodeStatusSkipped
			for _, step := range sop.Steps {
				name := step.Name
				if name == "" {
					name = step.Key
				}
				sp.Steps = append(sp.Steps, domain.StepProgress{
					Key:    step.Key,
					Name:   name,
					Kind:   step.Kind,
					Status: domain.NodeStatusSkipped,
				})
			}
			prog.Stages = append(prog.Stages, sp)
			continue
		}

		// Project dynamic DAG StagePlanNodes when present on implement activation.
		var actPlanNodes []domain.StagePlanNode
		if act != nil {
			actPlanNodes = planNodesByAct[act.ID]
		}
		if act != nil && len(actPlanNodes) > 0 && stage.Key == domain.StageImplement {
			sp.PlanNodes = make([]domain.PlanNodeProgress, 0, len(actPlanNodes))
			for _, pn := range actPlanNodes {
				nodeSOP := sop
				if pn.NodeKey == domain.SOPKeyFinalGate {
					if fg, ok := act.SubSOPSnapshots[domain.SOPKeyFinalGate]; ok && len(fg.Steps) > 0 {
						nodeSOP = fg
					}
				} else if sub, ok := act.SubSOPSnapshots[pn.Spec.EffectiveSOPKey()]; ok && len(sub.Steps) > 0 {
					nodeSOP = sub
				}

				var nodeSOPName string
				if pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP {
					nodeSOPName = nodeSOP.Name
				}

				var nodeSteps []domain.StepProgress
				if pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP && pn.Spec.ForEach == nil {
					nodeSteps, _ = projectStepsProgress(nodeSOP, act, pn.ID, attempts, false, stage.Key, task.AgreementVersion, pn.NodeKey == domain.SOPKeyFinalGate, hasWorkspaceAnchor(run, pn.Spec.RepoKey, nodeSOP.TargetRepo))
				}

				if pn.Status == domain.PlanNodeStatusSucceeded {
					for _, step := range nodeSteps {
						if step.Stale {
							pn.Status = domain.PlanNodeStatusPending
							break
						}
					}
				}
				var sigMap map[string]any
				if pn.HumanSignalJSON != "" {
					_ = json.Unmarshal([]byte(pn.HumanSignalJSON), &sigMap)
				}
				maxIter := 0
				if pn.Spec.Loop != nil {
					maxIter = pn.Spec.Loop.MaxIterations
				}
				sp.PlanNodes = append(sp.PlanNodes, domain.PlanNodeProgress{
					ID:                pn.ID,
					NodeKey:           pn.NodeKey,
					ParentNodeKey:     pn.ParentNodeKey,
					ItemIndex:         pn.ItemIndex,
					ItemKey:           pn.ItemKey,
					Title:             pn.Spec.Title,
					Kind:              pn.Spec.EffectiveKind(),
					SOPKey:            pn.Spec.EffectiveSOPKey(),
					SOPName:           nodeSOPName,
					RepoKey:           pn.Spec.RepoKey,
					Objective:         pn.Spec.Objective,
					ACIDs:             pn.Spec.ACIDs,
					Needs:             pn.Spec.Needs,
					BatchIndex:        pn.BatchIndex,
					Status:            pn.Status,
					PassCount:         pn.PassCount,
					MaxIterations:     maxIter,
					ContinueOnFailure: pn.Spec.ContinueOnFailure,
					IsForEachParent:   pn.Spec.ForEach != nil,
					IsFinalGate:       pn.NodeKey == domain.SOPKeyFinalGate,
					Checkpoint:        pn.Spec.Checkpoint,
					HumanSignal:       sigMap,
					ErrorMessage:      pn.ErrorMessage,
					Steps:             nodeSteps,
					StartedAt:         pn.StartedAt,
					FinishedAt:        pn.FinishedAt,
				})
			}

			// Single sub_sop node with no special orchestration mirrors Steps identically to pre-R2 UI/tests.
			if len(sp.PlanNodes) == 1 && sp.PlanNodes[0].Kind == domain.PlanNodeKindSubSOP && !sp.PlanNodes[0].IsForEachParent {
				nodeSOP := sop
				if sub, ok := act.SubSOPSnapshots[sp.PlanNodes[0].SOPKey]; ok && len(sub.Steps) > 0 {
					nodeSOP = sub
				}
				sp.SOPID = nodeSOP.ID
				sp.SOPName = nodeSOP.Name
				steps, meta := projectStepsProgress(nodeSOP, act, sp.PlanNodes[0].ID, attempts, false, stage.Key, task.AgreementVersion, sp.PlanNodes[0].NodeKey == domain.SOPKeyFinalGate, hasWorkspaceAnchor(run, sp.PlanNodes[0].RepoKey, nodeSOP.TargetRepo))
				sp.Steps = steps
				sp.ActiveStepKey = meta.activeStepKey
				sp.Status = deriveStageStatus(stage.Key, act, sp.Steps, pendingGateByStage[stage.Key], meta)
				if sp.Status == domain.NodeStatusPending && sp.PlanNodes[0].Status == domain.PlanNodeStatusRunning {
					sp.Status = domain.NodeStatusRunning
				}
			} else {
				// Multi-node DAG progress rollup across PlanNodes.
				var runningPN, waitPN, failPN, pendingPN *domain.PlanNodeProgress
				for i := range sp.PlanNodes {
					pn := &sp.PlanNodes[i]
					switch pn.Status {
					case domain.PlanNodeStatusRunning:
						if runningPN == nil {
							runningPN = pn
						}
					case domain.PlanNodeStatusWaitingHuman:
						if waitPN == nil {
							waitPN = pn
						}
					case domain.PlanNodeStatusFailed:
						if !pn.ContinueOnFailure && failPN == nil {
							failPN = pn
						}
					case domain.PlanNodeStatusLoopExhausted:
						if failPN == nil {
							failPN = pn
						}
					case domain.PlanNodeStatusPending:
						if pendingPN == nil {
							pendingPN = pn
						}
					}
				}
				var activePN *domain.PlanNodeProgress
				switch {
				case runningPN != nil:
					activePN = runningPN
				case failPN != nil:
					activePN = failPN
				case waitPN != nil:
					activePN = waitPN
				case pendingPN != nil:
					activePN = pendingPN
				case len(sp.PlanNodes) > 0:
					activePN = &sp.PlanNodes[len(sp.PlanNodes)-1]
				}
				switch {
				case act.Status == domain.NodeStatusRunning || runningPN != nil:
					sp.Status = domain.NodeStatusRunning
				case failPN != nil:
					if act.Status == domain.NodeStatusFailed {
						sp.Status = domain.NodeStatusFailed
					} else {
						sp.Status = domain.NodeStatusBlocked
					}
				case act.Status == domain.NodeStatusWaitingHuman || waitPN != nil:
					sp.Status = domain.NodeStatusWaitingHuman
				case act.Status == domain.NodeStatusBlocked || act.Status == domain.NodeStatusFailed:
					if act.Status == domain.NodeStatusFailed {
						sp.Status = domain.NodeStatusFailed
					} else {
						sp.Status = domain.NodeStatusBlocked
					}
				case act.Status == domain.NodeStatusSucceeded && pendingPN == nil:
					sp.Status = domain.NodeStatusSucceeded
				case pendingPN != nil:
					sp.Status = domain.NodeStatusPending
				default:
					sp.Status = domain.NodeStatusSucceeded
				}
				if activePN != nil {
					sp.Steps = activePN.Steps
					sp.ActiveStepKey = pickActiveStepKeyFromProgress(activePN.Steps)
				}
			}

			prog.Stages = append(prog.Stages, sp)
			continue
		}

		// Standard non-DAG stage step projection.
		useRunFallback := act == nil || act.SOPSnapshot == nil
		steps, meta := projectStepsProgress(sop, act, "", attempts, useRunFallback, stage.Key, task.AgreementVersion, false, hasWorkspaceAnchor(run, "", sop.TargetRepo))
		sp.Steps = steps
		sp.ActiveStepKey = meta.activeStepKey
		sp.Status = deriveStageStatus(stage.Key, act, sp.Steps, pendingGateByStage[stage.Key], meta)
		prog.Stages = append(prog.Stages, sp)
	}

	prog.Distill = deriveDistillProgress(task, attempts)

	// Authoritative active stage selection matching planAdvanceLocked 1:1:
	for _, st := range prog.Stages {
		if st.Status == domain.NodeStatusRunning {
			prog.ActiveStageKey = st.Key
			prog.ActiveStepKey = st.ActiveStepKey
			return prog
		}
	}
	for _, st := range prog.Stages {
		if st.Status != domain.NodeStatusSucceeded && st.Status != domain.NodeStatusSkipped {
			prog.ActiveStageKey = st.Key
			prog.ActiveStepKey = st.ActiveStepKey
			return prog
		}
	}
	if len(prog.Stages) > 0 {
		last := prog.Stages[len(prog.Stages)-1]
		prog.ActiveStageKey = last.Key
		prog.ActiveStepKey = last.ActiveStepKey
	}
	return prog
}

type stepScanMeta struct {
	hasRunningStep        bool
	hasFreshBlockedOrFail bool
	hasFreshWaitingHuman  bool
	hasAnyAttempt         bool
	hasAnyFreshAttempt    bool
	allSatisfied          bool
	activeStepKey         string
}

func projectStepsProgress(
	sop domain.StageSOP,
	act *domain.NodeActivation,
	planNodeID string,
	attempts []domain.NodeAttempt,
	useRunFallback bool,
	stageKey domain.StageKey,
	agreementVersion int,
	isFinalGate, gitBound bool,
) ([]domain.StepProgress, stepScanMeta) {
	meta := stepScanMeta{
		allSatisfied: len(sop.Steps) > 0,
	}
	out := make([]domain.StepProgress, 0, len(sop.Steps))
	latestByStep := make(map[string]domain.NodeAttempt, len(sop.Steps))
	for _, step := range sop.Steps {
		var stepAttempts []domain.NodeAttempt
		if act != nil {
			for _, att := range attempts {
				if att.ActivationID == act.ID && att.PlanNodeID == planNodeID && att.EffectiveStepKey() == step.Key {
					stepAttempts = append(stepAttempts, att)
				}
			}
		}
		if len(stepAttempts) == 0 && useRunFallback && planNodeID == "" {
			for _, att := range attempts {
				if att.EffectiveStageKey() == stageKey && att.EffectiveStepKey() == step.Key {
					stepAttempts = append(stepAttempts, att)
				}
			}
		}

		stepProg := domain.StepProgress{
			Key:    step.Key,
			Name:   step.Name,
			Kind:   step.Kind,
			Status: domain.NodeStatusPending,
		}
		if stepProg.Name == "" {
			stepProg.Name = step.Key
		}
		if len(stepAttempts) > 0 {
			meta.hasAnyAttempt = true
			latest := pickLatestAttempt(stepAttempts)
			latestByStep[step.Key] = latest
			stepProg.AttemptCount = len(stepAttempts)
			stepProg.LatestAttemptID = latest.ID
			stepProg.Status = latest.Status
			stepProg.GateVerdict = latest.GateVerdict
			stepProg.ModelAlias = latest.ModelAlias
			stepProg.ResolvedProvider = latest.ResolvedProvider
			stepProg.ResolvedModel = latest.ResolvedModel
			stepProg.DurationMS = latest.DurationMS
			stepProg.ErrorMessage = latest.ErrorMessage
			stepProg.Stale = latest.Stale || (stageKey == domain.StageImplement && latest.AgreementVersion > 0 && latest.AgreementVersion < agreementVersion)
			stepProg.StaleReason = latest.StaleReason
			if !latest.Stale {
				meta.hasAnyFreshAttempt = true
			}

			if step.Kind == domain.StepKindReview {
				stepProg.EffectiveReworkCount = countEffectiveReviewReworks(stepAttempts, agreementVersion)
				stepProg.PriorResolvedCount, stepProg.PriorTotalCount = countPriorIssuesCheck(latest.GatePayloadJSON)
				if latest.GateVerdict == "rework" {
					stepProg.BlockingIssueCount = len(reviewBlockingIssues(latest.GatePayloadJSON))
				} else if latest.GateVerdict == "need_human" {
					stepProg.BlockingIssueCount = len(reviewBlockingIssuesRaw(latest.GatePayloadJSON))
				}
				if !latest.Stale && (latest.Status == domain.NodeStatusWaitingHuman ||
					(latest.Status == domain.NodeStatusFailed && latest.GateVerdict == "rework" && stepProg.EffectiveReworkCount >= 2)) {
					stepProg.NeedsArbitration = true
					stepProg.EscalationReason = extractAttemptEscalationReason(latest)
				}
				if !latest.Stale && latest.Status == domain.NodeStatusSucceeded && latest.GateVerdict == "waived" {
					if wRec, ok := parseWaivedReviewRecord(latest, "", "", stepProg.Name); ok {
						stepProg.Waived = true
						stepProg.Waiver = &domain.StepWaiverSummary{
							Reason:              wRec.Reason,
							DecisionMode:        wRec.DecisionMode,
							WaivedBy:            wRec.WaivedBy,
							WaivedAt:            wRec.WaivedAt,
							WaivedAttemptID:     wRec.WaivedAttemptID,
							WaivedAttemptNumber: wRec.WaivedAttemptNumber,
							BlockingIssues:      wRec.BlockingIssues,
						}
					}
				}
				canArbitrate := !latest.Stale && ((latest.Status == domain.NodeStatusFailed && latest.GateVerdict == "rework") ||
					(latest.Status == domain.NodeStatusWaitingHuman && (latest.GateVerdict == "rework" || latest.GateVerdict == "need_human")))
				if stageKey == domain.StageImplement && !isFinalGate && canArbitrate {
					canWaive, disabledReason := evaluateReviewWaiveEligibility(latest, stepProg.BlockingIssueCount, agreementVersion, out, latestByStep, gitBound)
					stepProg.CanWaive = canWaive
					stepProg.WaiveDisabledReason = disabledReason
				}
			} else if stageKey == domain.StageImplement && step.Kind == domain.StepKindAgent && !latest.Stale && latest.Status == domain.NodeStatusWaitingHuman {
				stepProg.NeedsArbitration = true
				stepProg.EscalationReason = extractAttemptEscalationReason(latest)
			}
		}

		switch {
		case stepProg.Status == domain.NodeStatusRunning && !stepProg.Stale:
			meta.hasRunningStep = true
			meta.activeStepKey = step.Key
			meta.allSatisfied = false
		case !stepProg.Stale && (stepProg.Status == domain.NodeStatusFailed || stepProg.Status == domain.NodeStatusBlocked):
			meta.hasFreshBlockedOrFail = true
			if meta.activeStepKey == "" {
				meta.activeStepKey = step.Key
			}
			meta.allSatisfied = false
		case stepProg.Status == domain.NodeStatusPending || stepProg.Stale:
			if meta.activeStepKey == "" {
				meta.activeStepKey = step.Key
			}
			meta.allSatisfied = false
		case stepProg.Status == domain.NodeStatusWaitingHuman && !stepProg.Stale:
			meta.hasFreshWaitingHuman = true
			if meta.activeStepKey == "" {
				meta.activeStepKey = step.Key
			}
			meta.allSatisfied = false
		}

		out = append(out, stepProg)
	}
	if meta.activeStepKey == "" && len(out) > 0 {
		for i := len(out) - 1; i >= 0; i-- {
			if out[i].AttemptCount > 0 && !out[i].Stale {
				meta.activeStepKey = out[i].Key
				break
			}
		}
		if meta.activeStepKey == "" {
			meta.activeStepKey = out[0].Key
		}
	}
	return out, meta
}

func pickLatestAttempt(stepAttempts []domain.NodeAttempt) domain.NodeAttempt {
	best := stepAttempts[0]
	for _, a := range stepAttempts[1:] {
		if a.AttemptNumber > best.AttemptNumber || (a.AttemptNumber == best.AttemptNumber && !a.StartedAt.Before(best.StartedAt)) {
			best = a
		}
	}
	return best
}

func countEffectiveReviewReworks(stepAttempts []domain.NodeAttempt, agreementVersion int) int {
	// Walk chronologically sorted attempts backwards by AttemptNumber so waived/pass resets the streak.
	ordered := make([]domain.NodeAttempt, len(stepAttempts))
	copy(ordered, stepAttempts)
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
		if agreementVersion > 0 && a.AgreementVersion > 0 && a.AgreementVersion != agreementVersion {
			continue
		}
		if a.Status == domain.NodeStatusSucceeded {
			break
		}
		if (a.Status == domain.NodeStatusFailed || a.Status == domain.NodeStatusWaitingHuman) && a.GateVerdict == "rework" && len(reviewBlockingIssues(a.GatePayloadJSON)) > 0 {
			count++
		}
	}
	return count
}

func extractAttemptEscalationReason(att domain.NodeAttempt) string {
	if strings.TrimSpace(att.GatePayloadJSON) != "" {
		var p struct {
			EscalationReason string `json:"escalation_reason"`
		}
		if json.Unmarshal([]byte(att.GatePayloadJSON), &p) == nil {
			if r := strings.TrimSpace(p.EscalationReason); r != "" {
				return r
			}
		}
	}
	return strings.TrimSpace(att.ErrorMessage)
}

func countPriorIssuesCheck(rawJSON string) (resolved int, total int) {
	if strings.TrimSpace(rawJSON) == "" {
		return 0, 0
	}
	var p struct {
		PriorIssuesCheck []struct {
			Status string `json:"status"`
		} `json:"prior_issues_check"`
	}
	if json.Unmarshal([]byte(rawJSON), &p) != nil {
		return 0, 0
	}
	total = len(p.PriorIssuesCheck)
	for _, item := range p.PriorIssuesCheck {
		if strings.EqualFold(strings.TrimSpace(item.Status), "resolved") {
			resolved++
		}
	}
	return resolved, total
}

func evaluateReviewWaiveEligibility(
	latest domain.NodeAttempt,
	blockingCount int,
	agreementVersion int,
	priorSteps []domain.StepProgress,
	latestByStep map[string]domain.NodeAttempt,
	gitBound bool,
) (bool, string) {
	if gitBound && strings.TrimSpace(latest.HeadCommit) == "" {
		return false, "审查记录缺少代码快照，请重新审查"
	}
	if blockingCount == 0 && latest.GateVerdict != "need_human" {
		return false, "当前审查记录缺少结构化阻塞意见"
	}
	if agreementVersion > 0 && latest.AgreementVersion > 0 && latest.AgreementVersion != agreementVersion {
		return false, "当前审查记录基于旧口径，请先按最新口径重新审查"
	}
	for _, prev := range priorSteps {
		if prev.Kind != domain.StepKindCheck {
			continue
		}
		if prev.AttemptCount == 0 || prev.Stale || prev.Status != domain.NodeStatusSucceeded {
			return false, fmt.Sprintf("前置确定性检查「%s」未通过或已过期，请先确保检查绿灯", prev.Name)
		}
		chkAtt, ok := latestByStep[prev.Key]
		if ok {
			var art struct {
				CheckerReport *domain.CheckerReport `json:"checkerReport"`
			}
			if json.Unmarshal([]byte(chkAtt.ArtifactsJSON), &art) != nil || art.CheckerReport == nil || !art.CheckerReport.Passed {
				return false, fmt.Sprintf("前置确定性检查「%s」缺少有效通过报告", prev.Name)
			}
			for _, check := range art.CheckerReport.CommitChecks {
				if !check.Matches(latest.HeadCommit) {
					return false, check.DriftReason()
				}
			}
			// Legacy bare commits need the repository to resolve their tree;
			// the waiver action checks them against the live workspace.
			if strings.Contains(chkAtt.HeadCommit, ":") && strings.Contains(latest.HeadCommit, ":") && !domain.SameSnapshotContent(chkAtt.HeadCommit, latest.HeadCommit) {
				return false, fmt.Sprintf("前置确定性检查「%s」与审查快照不一致，请重新检查", prev.Name)
			}
		}
	}
	return true, ""
}

func pickActiveStepKeyFromProgress(steps []domain.StepProgress) string {
	for _, st := range steps {
		if st.Status == domain.NodeStatusRunning && !st.Stale {
			return st.Key
		}
	}
	for _, st := range steps {
		if st.Status == domain.NodeStatusRunning {
			return st.Key
		}
	}
	for _, st := range steps {
		if st.Status != domain.NodeStatusSucceeded || st.Stale {
			return st.Key
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].AttemptCount > 0 && !steps[i].Stale {
			return steps[i].Key
		}
	}
	if len(steps) > 0 {
		return steps[0].Key
	}
	return ""
}

func deriveStageStatus(
	stageKey domain.StageKey,
	act *domain.NodeActivation,
	steps []domain.StepProgress,
	hasPendingGate bool,
	meta stepScanMeta,
) domain.NodeStatus {
	hasFreshOutcome := meta.hasAnyFreshAttempt || !meta.hasAnyAttempt
	switch {
	case meta.hasRunningStep || (act != nil && act.Status == domain.NodeStatusRunning):
		return domain.NodeStatusRunning
	case hasPendingGate || meta.hasFreshWaitingHuman || (act != nil && act.Status == domain.NodeStatusWaitingHuman && meta.hasAnyFreshAttempt):
		return domain.NodeStatusWaitingHuman
	case meta.hasFreshBlockedOrFail:
		if act != nil && act.Status == domain.NodeStatusFailed && len(steps) <= 1 {
			return domain.NodeStatusFailed
		}
		return domain.NodeStatusBlocked
	case act != nil && (act.Status == domain.NodeStatusBlocked || act.Status == domain.NodeStatusFailed) && hasFreshOutcome:
		return act.Status
	case act != nil && act.Status == domain.NodeStatusSucceeded && meta.allSatisfied:
		return domain.NodeStatusSucceeded
	case act != nil && act.Status == domain.NodeStatusPending && act.TriggeredBy == "acceptance_reject":
		return domain.NodeStatusPending
	case act != nil && meta.hasAnyFreshAttempt && !meta.allSatisfied:
		return domain.NodeStatusBlocked
	default:
		_ = stageKey
		return domain.NodeStatusPending
	}
}

func deriveDistillProgress(task domain.Task, attempts []domain.NodeAttempt) *domain.DistillProgress {
	var latest *domain.NodeAttempt
	for i := len(attempts) - 1; i >= 0; i-- {
		a := &attempts[i]
		if a.NodeKey == "distill" || a.EffectiveStepKey() == "distill" {
			latest = a
			break
		}
	}
	if latest == nil {
		if task.Status == domain.TaskStatusAccepted {
			return &domain.DistillProgress{Status: "not_started"}
		}
		return nil
	}
	dp := &domain.DistillProgress{
		AttemptID:    latest.ID,
		ErrorMessage: latest.ErrorMessage,
		DurationMS:   latest.DurationMS,
	}
	switch latest.Status {
	case domain.NodeStatusRunning:
		dp.Status = "running"
	case domain.NodeStatusSucceeded:
		dp.Status = "succeeded"
		dp.CandidateCount = parseDistillCandidateCount(*latest)
	default:
		dp.Status = "failed"
	}
	return dp
}

func parseDistillCandidateCount(att domain.NodeAttempt) int {
	if att.ArtifactsJSON != "" {
		var art struct {
			CandidateCount *int `json:"candidateCount"`
		}
		if json.Unmarshal([]byte(att.ArtifactsJSON), &art) == nil && art.CandidateCount != nil {
			return *art.CandidateCount
		}
	}
	if att.GatePayloadJSON != "" {
		var payload struct {
			Candidates []json.RawMessage `json:"candidates"`
		}
		if json.Unmarshal([]byte(att.GatePayloadJSON), &payload) == nil {
			return len(payload.Candidates)
		}
	}
	return 0
}

func (e *Engine) effectiveActivationSOP(
	ctx context.Context,
	run domain.Run,
	stageKey domain.StageKey,
	act *domain.NodeActivation,
) domain.StageSOP {
	if act != nil && act.SOPSnapshot != nil && len(act.SOPSnapshot.Steps) > 0 {
		return *act.SOPSnapshot
	}
	return e.ResolveStageSOP(ctx, run.ProjectID, stageKey, run.TemplateSnapshot)
}

func hasWorkspaceAnchor(run domain.Run, repoKey, sopRepo string) bool {
	if repoKey == "" {
		repoKey = sopRepo
	}
	if rw, ok := run.RepoWorkspaces[repoKey]; ok {
		return rw.HeadCommit != "" || rw.BaseCommit != ""
	}
	return run.BaseCommit != "" || run.CurrentHeadCommit != ""
}
